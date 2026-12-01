//! SyncService over [`SyncImpl`], guarded against a missing `repository`
//! (docs/sidecar.md §3.4, check 5), with PushChanges credentials resolved
//! inside the sidecar (docs/sidecar.md SD6, §3.6).
//!
//! Over a socket, libatomic's PushChanges expects the caller to sign its own
//! EdDSA tokens with the identity's secret key and send them as
//! `auth_headers`, with a `remote_url` saying where to send them. Only the
//! in-process `LocalService` resolves credentials itself. [`HostSync`] does
//! what `LocalService` does, as the sidecar's own identity: the caller never
//! sees a key or a token, and can't choose where a token is sent, because
//! caller-supplied credentials and targets are refused. Every other method
//! checks the request's `repository` and then delegates to [`SyncImpl`]
//! unchanged; the allowlist keeps PullChanges, ManageRemotes and
//! BindRemoteProject off the socket (§3.3).
//!
//! # The copied code
//!
//! Copied from atomicdotdev/atomic at commit
//! `bf9893adb57dccbaa8f7e14277e02d060d74bf53` (docs/sidecar.md R2), all from
//! `libatomic/src/local.rs`, where each is private. Moving the pin means
//! diffing each of these against its upstream again:
//!
//! - [`refuse_caller_credentials`] is `reject_transport_credentials`, which
//!   refuses `auth_headers` and `remote_url` with `INVALID_ARGUMENT`. Here each
//!   is `PERMISSION_DENIED`, with its own message, and so are a URL-shaped
//!   `remote`, `insecure`, `all`, and an `identity` other than the sidecar's
//!   (SD4, SD6).
//! - [`HostSync::push_credentials`] is `LocalService::sync_credentials` with
//!   `push` true, minus the branch that takes a URL-shaped `remote` as the URL
//!   (it is refused first), and with the sidecar's identity name always passed
//!   as the explicit identity, so `atomic_remote::auth` never falls back to
//!   another one.
//! - [`auth_status`] is `auth_status`, unchanged.
//!
//! The request is then rewritten as `LocalService::call` rewrites it for
//! `/atomic.SyncService/PushChanges`, and handed to [`SyncImpl`].
//!
//! Nothing here logs, or puts in a status message, a header value or a token.

use std::sync::Arc;

use atomic_remote::{auth, HttpRemoteConfig};
use libatomic::daemon::services_sync::SyncImpl;
use libatomic::daemon::state::{domain_status, repository_error, DaemonState};
use libatomic::proto::sync_service_server::SyncService;
use libatomic::proto::{
    BindRemoteProjectRequest, BindRemoteProjectResponse, ErrorCode, ListRemotesRequest,
    ListRemotesResponse, ManageRemotesRequest, ManageRemotesResponse, PullChangesRequest,
    PullChangesResponse, PushChangesRequest, PushChangesResponse, RepositoryRef,
};
use tonic::{Request, Response, Status};

use crate::identity::SidecarIdentity;
use crate::repository::require_repository;

/// The text of the `PERMISSION_DENIED` a PushChanges with `auth_headers` gets.
pub const AUTH_HEADERS_REFUSED: &str =
    "atomicd resolves push credentials itself; a PushChanges cannot set auth_headers";

/// The text of the `PERMISSION_DENIED` a PushChanges with `remote_url` gets.
pub const REMOTE_URL_REFUSED: &str =
    "atomicd pushes only to a configured remote; a PushChanges cannot set remote_url";

/// The text of the `PERMISSION_DENIED` a PushChanges whose `remote` is a URL
/// gets.
pub const REMOTE_IS_URL_REFUSED: &str =
    "atomicd pushes only to a configured remote; a PushChanges remote must be a remote's name, not a URL";

/// The text of the `PERMISSION_DENIED` a PushChanges with `insecure` gets.
pub const INSECURE_REFUSED: &str =
    "atomicd never skips certificate checks; a PushChanges cannot set insecure";

/// The text of the `PERMISSION_DENIED` a PushChanges with `all` gets.
pub const ALL_REFUSED: &str = "atomicd pushes one view chain; a PushChanges cannot set all";

/// The text of the `PERMISSION_DENIED` a PushChanges that names an identity
/// other than the sidecar's gets.
pub const PUSH_IDENTITY_REFUSED: &str =
    "atomicd pushes as its own identity; a PushChanges cannot name another identity";

/// The remote a PushChanges uses when it names none and the repository has no
/// default remote: libatomic's `DEFAULT_REMOTE`.
const DEFAULT_REMOTE: &str = "origin";

/// SyncService over [`SyncImpl`], refusing a request without a `repository`
/// before the handler can `unwrap()` it, and pushing with credentials it
/// resolves itself, as the sidecar's identity.
pub struct HostSync {
    inner: SyncImpl,
    state: Arc<DaemonState>,
    identity: Arc<SidecarIdentity>,
}

impl HostSync {
    /// Serves SyncService over `state`, pushing as `identity`.
    pub fn new(state: Arc<DaemonState>, identity: Arc<SidecarIdentity>) -> Self {
        Self {
            inner: SyncImpl {
                state: state.clone(),
            },
            state,
            identity,
        }
    }

    /// The remote's name and URL, and the headers that authenticate a push to
    /// it as the sidecar's identity. Copied from libatomic's private
    /// `LocalService::sync_credentials` (see the module header).
    ///
    /// The name is `remote`, else the repository's default remote, else
    /// `origin`. A name that isn't configured is `NOT_FOUND`. An identity
    /// whose secret key can't be loaded fails here, before any network access.
    async fn push_credentials(
        &self,
        repository: &RepositoryRef,
        remote: &str,
    ) -> Result<(String, String, HttpRemoteConfig), Status> {
        let handle = self.state.resolve(repository)?;
        let remote = (!remote.is_empty()).then(|| remote.to_owned());
        let identity = self.identity.name().to_owned();
        let runtime = tokio::runtime::Handle::current();
        tokio::task::spawn_blocking(move || {
            let repo = handle.repository_readonly()?;
            // As upstream: any failure to read a default remote, not only
            // "none configured", falls back to origin. libatomic's own
            // PushChanges handler resolves an empty name the same way.
            let name = remote.unwrap_or_else(|| {
                repo.get_default_remote()
                    .map(|(name, _)| name)
                    .unwrap_or_else(|_| DEFAULT_REMOTE.to_owned())
            });
            let url = repo
                .get_remote(&name)
                .map_err(|error| match error {
                    atomic_repository::RepositoryError::RemoteNotFound { .. } => {
                        domain_status(ErrorCode::NotFound, format!("remote '{name}' not found"))
                    }
                    other => repository_error(other),
                })?
                .url;
            auth::check_push_credentials(&url, Some(&identity)).map_err(auth_status)?;
            drop(repo);
            let config = runtime.block_on(auth::attach_identity(
                HttpRemoteConfig::new(),
                &url,
                Some(&identity),
            ));
            Ok::<_, Status>((name, url, config))
        })
        .await
        .map_err(|error| Status::internal(format!("credentials task failed: {error}")))?
    }
}

/// Refuses a PushChanges that brings its own credentials or target, or asks
/// for something the sidecar never does (SD6). Adapted from libatomic's
/// private `reject_transport_credentials` (see the module header).
fn refuse_caller_credentials(
    request: &PushChangesRequest,
    identity: &SidecarIdentity,
) -> Result<(), Status> {
    let refused = if !request.auth_headers.is_empty() {
        AUTH_HEADERS_REFUSED
    } else if request.remote_url.is_some() {
        REMOTE_URL_REFUSED
    } else if request.remote.contains("://") {
        REMOTE_IS_URL_REFUSED
    } else if request.insecure {
        INSECURE_REFUSED
    } else if request.all {
        ALL_REFUSED
    } else if request
        .identity
        .as_deref()
        .is_some_and(|name| name != identity.name())
    {
        PUSH_IDENTITY_REFUSED
    } else {
        return Ok(());
    };
    Err(domain_status(ErrorCode::Forbidden, refused))
}

/// A failed credential check as a status. Copied unchanged from libatomic's
/// private `auth_status` (see the module header). None of the messages carries
/// a header value or a token: a token is minted only after the check passes.
fn auth_status(error: auth::AuthError) -> Status {
    match error {
        auth::AuthError::Internal(error) => Status::internal(error.to_string()),
        auth::AuthError::AuthenticationFailed { remote } => {
            Status::unauthenticated(format!("authentication failed for {remote}"))
        }
        auth::AuthError::DelegationError { message } => Status::permission_denied(message),
    }
}

#[tonic::async_trait]
impl SyncService for HostSync {
    async fn push_changes(
        &self,
        request: Request<PushChangesRequest>,
    ) -> Result<Response<PushChangesResponse>, Status> {
        let (metadata, extensions, mut message) = request.into_parts();
        require_repository(message.repository.as_ref())?;
        refuse_caller_credentials(&message, &self.identity)?;
        // Present: require_repository checked it.
        let repository = message.repository.clone().unwrap_or_default();
        let (name, url, config) = self.push_credentials(&repository, &message.remote).await?;
        message.remote = name;
        message.remote_url = Some(url);
        message.auth_headers = config.extra_headers.into_iter().collect();
        self.inner
            .push_changes(Request::from_parts(metadata, extensions, message))
            .await
    }

    async fn pull_changes(
        &self,
        request: Request<PullChangesRequest>,
    ) -> Result<Response<PullChangesResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.pull_changes(request).await
    }

    async fn list_remotes(
        &self,
        request: Request<ListRemotesRequest>,
    ) -> Result<Response<ListRemotesResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.list_remotes(request).await
    }

    async fn manage_remotes(
        &self,
        request: Request<ManageRemotesRequest>,
    ) -> Result<Response<ManageRemotesResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.manage_remotes(request).await
    }

    async fn bind_remote_project(
        &self,
        request: Request<BindRemoteProjectRequest>,
    ) -> Result<Response<BindRemoteProjectResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.bind_remote_project(request).await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::repository::REPOSITORY_REQUIRED;
    use atomic_identity::{Identity, IdentityStore, KeyPair};
    use std::collections::HashMap;
    use tempfile::TempDir;

    /// A HostSync over an empty state, pushing as an identity named "sidecar"
    /// from a store in a fresh directory.
    fn host() -> (TempDir, HostSync) {
        let dir = TempDir::new().unwrap();
        let mut store = IdentityStore::open(&dir.path().join("identities")).unwrap();
        let keypair = KeyPair::generate();
        let identity = Identity::new("sidecar", &keypair);
        store.save_with_keypair(&identity, &keypair, None).unwrap();
        store.set_default(&identity.id).unwrap();
        let identity = SidecarIdentity::from_store(&store, None).unwrap();
        let host = HostSync::new(Arc::new(DaemonState::new()), Arc::new(identity));
        (dir, host)
    }

    fn assert_repository_required<T: std::fmt::Debug>(result: Result<T, Status>) {
        let status = result.unwrap_err();
        assert_eq!(status.code(), tonic::Code::InvalidArgument);
        assert_eq!(
            status.message(),
            format!("atomic:INVALID_ARGUMENT: {REPOSITORY_REQUIRED}")
        );
    }

    #[tokio::test]
    async fn every_method_refuses_a_missing_repository() {
        let (_dir, host) = host();
        assert_repository_required(host.push_changes(Request::new(Default::default())).await);
        assert_repository_required(host.pull_changes(Request::new(Default::default())).await);
        assert_repository_required(host.list_remotes(Request::new(Default::default())).await);
        assert_repository_required(host.manage_remotes(Request::new(Default::default())).await);
        assert_repository_required(
            host.bind_remote_project(Request::new(Default::default()))
                .await,
        );
    }

    fn push(edit: impl FnOnce(&mut PushChangesRequest)) -> PushChangesRequest {
        let mut request = PushChangesRequest {
            repository: Some(RepositoryRef::default()),
            ..Default::default()
        };
        edit(&mut request);
        request
    }

    /// Each refusal comes before the repository is even resolved: the state
    /// here has no repository registered, so anything that got past the
    /// refusals would fail differently.
    #[tokio::test]
    async fn caller_credentials_and_targets_are_permission_denied() {
        let (_dir, host) = host();
        let cases = [
            (
                push(|r| r.auth_headers = HashMap::from([("Authorization".into(), "x".into())])),
                AUTH_HEADERS_REFUSED,
            ),
            (
                push(|r| r.remote_url = Some("http://127.0.0.1:1/".into())),
                REMOTE_URL_REFUSED,
            ),
            (
                push(|r| r.remote_url = Some(String::new())),
                REMOTE_URL_REFUSED,
            ),
            (
                push(|r| r.remote = "http://127.0.0.1:1/".into()),
                REMOTE_IS_URL_REFUSED,
            ),
            (push(|r| r.insecure = true), INSECURE_REFUSED),
            (push(|r| r.all = true), ALL_REFUSED),
            (
                push(|r| r.identity = Some("someone-else".into())),
                PUSH_IDENTITY_REFUSED,
            ),
        ];
        for (request, refused) in cases {
            let status = host.push_changes(Request::new(request)).await.unwrap_err();
            assert_eq!(status.code(), tonic::Code::PermissionDenied, "{refused}");
            assert_eq!(status.message(), format!("atomic:FORBIDDEN: {refused}"));
        }
    }

    #[test]
    fn auth_errors_map_as_local_service_maps_them() {
        let status = auth_status(auth::AuthError::AuthenticationFailed {
            remote: "http://127.0.0.1:1/: no key".into(),
        });
        assert_eq!(status.code(), tonic::Code::Unauthenticated);
        assert_eq!(
            status.message(),
            "authentication failed for http://127.0.0.1:1/: no key"
        );

        let status = auth_status(auth::AuthError::DelegationError {
            message: "no certificate".into(),
        });
        assert_eq!(status.code(), tonic::Code::PermissionDenied);
        assert_eq!(status.message(), "no certificate");

        let status = auth_status(auth::AuthError::Internal(anyhow::anyhow!(
            "store unreadable"
        )));
        assert_eq!(status.code(), tonic::Code::Internal);
        assert_eq!(status.message(), "store unreadable");
    }
}
