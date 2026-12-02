//! atomicd's own setup service, `atomicd.setup.v1.SetupService`
//! (docs/sidecar.md SD16, §12.2).
//!
//! Atomic's contract has no RPC that lists workspaces, projects or a remote's
//! views (W3, W17). [`HostSetup`] lists them itself, from atomic.storage, as
//! the sidecar's own identity (SD4). The caller sends slugs, never a URL
//! (SD18): for every listing, atomicd resolves the server, the org and the
//! URLs from `$ATOMIC_CONFIG_DIR/config.toml` exactly as the CLI's
//! `build_client_with_org` does (§12.4), so a token it mints can only go to
//! the server the owner configured.
//!
//! The phase lives in a [`Setup`] this service shares with the check layer
//! (§12.6). GetSetupState reports it; StartClone moves `UNCONFIGURED` to
//! `CLONING` and hands the clone to [`Clones`], which runs it in a task of
//! its own (§12.5).
//!
//! # The copied code
//!
//! [`resolve`] repeats `build_client_with_org` and
//! `resolve_org_with_server` from `atomic-cli/src/commands/client.rs` at
//! commit `bf9893adb57dccbaa8f7e14277e02d060d74bf53`, which live only in the
//! CLI's binary crate (W17). It differs in three places, each from §12.4:
//!
//! - there is no `--org` or `--server` override;
//! - the identity is always the sidecar's own, instead of
//!   `resolve_identity_for_server`'s choice. A profile bound to another
//!   identity is refused, naming both, rather than answered with a 401 that
//!   names neither;
//! - a profile URL carrying a user name or a password is refused, because the
//!   URL is shown to the user.
//!
//! # Errors
//!
//! Every status this service returns has a message starting
//! `atomicd:<REASON>: ` (§12.2's table), and goes through [`redact`] on its
//! way out. Nothing here logs: the log layer records the method, the duration
//! and the code, and never a slug, a URL, a message or a token (§12.10).

use std::sync::Arc;
use std::time::Duration;

use atomic_config::GlobalConfig;
use atomic_remote::http::{HttpRemote, HttpRemoteConfig};
use atomic_remote::{RemoteError, StorageClient};
use atomic_repository::RepositoryError;
use libatomic::daemon::state::repository_error;
use tonic::{Request, Response, Status};

use crate::clone::Clones;
use crate::identity::SidecarIdentity;
use crate::phase::{Busy, Setup};

/// The generated messages, server and client of
/// `atomicd/proto/atomicd/setup/v1/setup.proto`.
pub mod proto {
    #![allow(missing_docs, clippy::all)]
    tonic::include_proto!("atomicd.setup.v1");
}

use proto::setup_service_server::SetupService;
use proto::{
    Choice, GetSetupStateRequest, ListProjectsRequest, ListProjectsResponse,
    ListRemoteViewsRequest, ListRemoteViewsResponse, ListWorkspacesRequest, ListWorkspacesResponse,
    Phase, Project, RemoteView, Server, SetupState, StartCloneRequest, Workspace,
};

/// How long one listing call may take, from resolving the server to the last
/// byte of the answer (docs/sidecar.md §12.4). `StorageClient` sets no request
/// timeout of its own.
pub const LISTING_TIMEOUT: Duration = Duration::from_secs(30);

/// The longest workspace or project slug accepted, in bytes (§12.10).
pub const MAX_SLUG_BYTES: usize = 100;

/// The most of atomic.storage's own text a `REMOTE` message carries, in bytes
/// (§12.10).
pub const MAX_REMOTE_TEXT_BYTES: usize = 500;

/// The longest view name accepted, in bytes (§12.10).
pub const MAX_VIEW_BYTES: usize = 255;

/// The remote whose URL GetSetupState reports as the project's.
pub const ORIGIN: &str = "origin";

/// The hint a server profile without a URL is refused with: the CLI's own.
pub const NO_SERVER_URL: &str =
    "the server profile has no url; Run 'atomic identity register <server-url>' first";

/// The text of the `ALREADY_CONFIGURED` StartClone gets while the sidecar is
/// `READY`.
pub const ALREADY_CONFIGURED: &str =
    "the working copy already exists; to choose another project, stop atomicd and remove it";

/// The text of the `SETUP_IN_PROGRESS` StartClone gets while a clone is
/// running.
pub const SETUP_IN_PROGRESS: &str =
    "a clone is already running; wait for GetSetupState to leave CLONING";

/// What an error is, which decides its gRPC code and its message's prefix
/// (docs/sidecar.md §12.2's table).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    /// A slug that breaks §12.10's rules.
    InvalidArgument,
    /// StartClone while the sidecar is `READY`.
    AlreadyConfigured,
    /// StartClone while a clone is running.
    SetupInProgress,
    /// A repository method before the sidecar is `READY` (§3.4, check 6).
    NotConfigured,
    /// `config.toml`, the server profile or the identity can't be used.
    Config,
    /// atomic.storage refused the identity, or there is no usable key.
    Auth,
    /// atomic.storage could not be reached, or did not answer in time.
    Offline,
    /// The org, workspace or project isn't on the remote.
    NotFound,
    /// Any other refusal from atomic.storage.
    Remote,
}

impl Kind {
    /// The reason in the message's `atomicd:<REASON>: ` prefix.
    pub fn reason(self) -> &'static str {
        match self {
            Kind::InvalidArgument => "INVALID_ARGUMENT",
            Kind::AlreadyConfigured => "ALREADY_CONFIGURED",
            Kind::SetupInProgress => "SETUP_IN_PROGRESS",
            Kind::NotConfigured => "NOT_CONFIGURED",
            Kind::Config => "CONFIG",
            Kind::Auth => "AUTH",
            Kind::Offline => "OFFLINE",
            Kind::NotFound => "NOT_FOUND",
            Kind::Remote => "REMOTE",
        }
    }

    /// The gRPC code the caller gets.
    pub fn code(self) -> tonic::Code {
        match self {
            Kind::InvalidArgument => tonic::Code::InvalidArgument,
            Kind::AlreadyConfigured
            | Kind::SetupInProgress
            | Kind::NotConfigured
            | Kind::Config => tonic::Code::FailedPrecondition,
            Kind::Auth => tonic::Code::Unauthenticated,
            Kind::Offline => tonic::Code::Unavailable,
            Kind::NotFound => tonic::Code::NotFound,
            Kind::Remote => tonic::Code::Unknown,
        }
    }
}

/// A refused setup call: its kind and atomicd's own sentence about it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SetupError {
    kind: Kind,
    message: String,
}

impl SetupError {
    /// An error of `kind`, saying `message`.
    pub fn new(kind: Kind, message: impl Into<String>) -> Self {
        Self {
            kind,
            message: message.into(),
        }
    }

    /// What the error is.
    pub fn kind(&self) -> Kind {
        self.kind
    }

    /// atomicd's own sentence about it, without the prefix.
    pub fn message(&self) -> &str {
        &self.message
    }
}

impl From<SetupError> for Status {
    fn from(error: SetupError) -> Self {
        Status::new(
            error.kind.code(),
            redact(&format!(
                "atomicd:{}: {}",
                error.kind.reason(),
                error.message
            )),
        )
    }
}

/// Removes the user name and password from every URL in `text`: the one
/// function every message this service returns goes through (§12.10).
///
/// A URL is anything following `://`; its userinfo is everything in its
/// authority up to the last `@`.
pub fn redact(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(at) = rest.find("://") {
        let (head, tail) = rest.split_at(at + 3);
        out.push_str(head);
        let end = tail
            .find(|c: char| {
                matches!(c, '/' | '?' | '#' | '"' | '\'' | '<' | '>') || c.is_whitespace()
            })
            .unwrap_or(tail.len());
        let authority = &tail[..end];
        out.push_str(match authority.rfind('@') {
            Some(userinfo) => &authority[userinfo + 1..],
            None => authority,
        });
        rest = &tail[end..];
    }
    out.push_str(rest);
    out
}

/// `text` cut to at most `max` bytes, at a character boundary.
pub fn truncate(text: &str, max: usize) -> &str {
    if text.len() <= max {
        return text;
    }
    let mut end = max;
    while !text.is_char_boundary(end) {
        end -= 1;
    }
    &text[..end]
}

/// Checks a workspace or project slug against §12.10's rules, before any
/// network call: 1 to [`MAX_SLUG_BYTES`] bytes of ASCII letters, digits, `-`,
/// `_` and `.`, and not `.` or `..`. Such a slug can't add a path segment, a
/// query, a fragment, userinfo or a percent escape to a URL. The message names
/// the field, never the value.
pub fn check_slug(field: &str, slug: &str) -> Result<(), SetupError> {
    let allowed = |c: char| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.');
    if slug.is_empty()
        || slug.len() > MAX_SLUG_BYTES
        || slug == "."
        || slug == ".."
        || !slug.chars().all(allowed)
    {
        return Err(SetupError::new(
            Kind::InvalidArgument,
            format!(
                "{field} must be 1 to {MAX_SLUG_BYTES} ASCII letters, digits, '-', '_' or '.', \
                 and not '.' or '..'"
            ),
        ));
    }
    Ok(())
}

/// Checks a view name against §12.10's rule: 1 to [`MAX_VIEW_BYTES`] bytes
/// of UTF-8 with no control characters. The message never echoes the value.
pub fn check_view(view: &str) -> Result<(), SetupError> {
    if view.is_empty() || view.len() > MAX_VIEW_BYTES || view.chars().any(char::is_control) {
        return Err(SetupError::new(
            Kind::InvalidArgument,
            format!("view must be 1 to {MAX_VIEW_BYTES} bytes with no control characters"),
        ));
    }
    Ok(())
}

/// The URL as GetSetupState shows it: without a user name, a password, a
/// query or a fragment, any of which could carry a credential. A URL that
/// does not parse is shown as nothing.
pub fn display_url(raw: &str) -> String {
    let Ok(mut url) = url::Url::parse(raw) else {
        return String::new();
    };
    let _ = url.set_username("");
    let _ = url.set_password(None);
    url.set_query(None);
    url.set_fragment(None);
    url.into()
}

/// Splits `<scheme>://<host>/workspaces/<ws>/projects/<p>/code` into its
/// workspace and project, or `None` for a URL of any other shape, including
/// one with a query or a fragment.
pub fn parse_project_url(project_url: &str) -> Option<(String, String)> {
    let url = url::Url::parse(project_url).ok()?;
    if url.query().is_some() || url.fragment().is_some() {
        return None;
    }
    let segments: Vec<&str> = url.path_segments()?.collect();
    match segments.as_slice() {
        ["workspaces", workspace, "projects", project, "code"]
        | ["workspaces", workspace, "projects", project, "code", ""]
            if !workspace.is_empty() && !project.is_empty() =>
        {
            Some(((*workspace).to_owned(), (*project).to_owned()))
        }
        _ => None,
    }
}

/// The server a listing call or a clone talks to, resolved from
/// `config.toml` for that call alone (§12.4), with the token that
/// authenticates the sidecar's identity to it.
pub(crate) struct Target {
    /// The server profile's URL.
    pub(crate) server_url: String,
    /// The org slug.
    pub(crate) org: String,
    /// `<scheme>://<org>.<host>[:port]`, or the server URL for a
    /// single-tenant profile.
    pub(crate) org_url: String,
    /// A self-signed EdDSA JWT for the sidecar's identity. Never logged and
    /// never put in a message.
    pub(crate) token: String,
}

impl Target {
    /// The project's URL, `<org url>/workspaces/<ws>/projects/<p>/code`
    /// (§12.4). The slugs must have passed [`check_slug`].
    pub(crate) fn project_url(&self, workspace: &str, project: &str) -> String {
        format!(
            "{}/workspaces/{workspace}/projects/{project}/code",
            self.org_url
        )
    }

    /// An [`HttpRemote`] for `project_url`, bounding each request at
    /// `timeout` and carrying the token as `Authorization: Bearer`.
    ///
    /// This is the header `attach_identity(<config>, <project url>,
    /// Some(<identity>))` would attach, minted for the server the profile
    /// names. `attach_identity` itself mints for the apex it guesses by
    /// removing the URL's first host label, which is wrong for a
    /// single-tenant profile, and sends no header at all when minting fails
    /// (§12.4, ListRemoteViews' token).
    pub(crate) fn remote(
        &self,
        project_url: &str,
        timeout: Duration,
    ) -> Result<HttpRemote, SetupError> {
        let config = HttpRemoteConfig::new()
            .with_timeout(timeout)
            .with_connect_timeout(timeout)
            .with_header("Authorization", format!("Bearer {}", self.token));
        HttpRemote::with_config(project_url, config).map_err(|_| {
            SetupError::new(
                Kind::Config,
                format!(
                    "a client for org '{}' on {} could not be built",
                    self.org, self.server_url
                ),
            )
        })
    }

    /// Puts a failed atomic.storage call into atomicd's own words (§12.10):
    /// `what` names what was looked up, for `NOT_FOUND`, and `identity` is the
    /// sidecar's identity's name.
    pub(crate) fn describe(
        &self,
        identity: &str,
        what: &str,
        failure: RemoteFailure,
    ) -> SetupError {
        let Target {
            server_url, org, ..
        } = self;
        match failure {
            RemoteFailure::Auth => SetupError::new(
                Kind::Auth,
                format!(
                    "atomic.storage at {server_url} refused identity '{identity}' for org '{org}'"
                ),
            ),
            RemoteFailure::Offline => SetupError::new(
                Kind::Offline,
                format!(
                    "atomic.storage at {server_url} could not be reached, for org '{org}' \
                     as identity '{identity}'"
                ),
            ),
            RemoteFailure::NotFound => SetupError::new(
                Kind::NotFound,
                format!("{what} was not found on {server_url}"),
            ),
            RemoteFailure::Other(text) => SetupError::new(
                Kind::Remote,
                format!(
                    "atomic.storage at {server_url} refused the request: {}",
                    self.scrub(&text)
                ),
            ),
        }
    }

    /// `text` from atomic.storage or atomic-remote, made fit for a message:
    /// the token scrubbed, every URL's userinfo removed, and cut to
    /// [`MAX_REMOTE_TEXT_BYTES`] (§12.10).
    pub(crate) fn scrub(&self, text: &str) -> String {
        truncate(
            &redact(&scrub_token(text, &self.token)),
            MAX_REMOTE_TEXT_BYTES,
        )
        .to_owned()
    }
}

/// Resolves the server, the org and the org URL from `config.toml`, and mints
/// a token for `identity`, as the CLI's `build_client_with_org` does (see the
/// module header). `config.toml` is only read. The listings and the clone
/// both resolve through here (§12.4, §12.5).
pub(crate) async fn resolve(identity: &SidecarIdentity) -> Result<Target, SetupError> {
    let config_error = |message: String| SetupError::new(Kind::Config, message);
    let config = GlobalConfig::load()
        .map_err(|error| config_error(format!("config.toml could not be read: {error}")))?;
    let (server, _) = config.resolve_server(None).map_err(config_error)?;
    let server_url = server
        .url
        .clone()
        .filter(|url| !url.is_empty())
        .ok_or_else(|| config_error(NO_SERVER_URL.to_owned()))?;
    check_server_url(&server_url)?;

    let name = identity.name();
    if let Some(bound) = server.identity.as_deref() {
        if bound != name {
            return Err(config_error(format!(
                "the server profile is bound to identity '{bound}', but atomicd \
                 authenticates as identity '{name}'; bind the profile to \
                 '{name}', or start atomicd with --identity {bound}"
            )));
        }
    }

    let org = server
        .default_org
        .clone()
        .filter(|org| !org.is_empty())
        .unwrap_or_else(|| name.to_owned());
    let org_url = server.org_base_url(&org).ok_or_else(|| {
        config_error(format!(
            "the URL of org '{org}' could not be built from the server profile's url"
        ))
    })?;

    let token = atomic_remote::auth::token::get_token(&server_url, identity.identity())
        .await
        .map_err(|_| {
            SetupError::new(
                Kind::Auth,
                format!("identity '{name}' has no usable key to authenticate to {server_url}"),
            )
        })?;
    Ok(Target {
        server_url,
        org,
        org_url,
        token,
    })
}

/// What a failed call to atomic.storage was, before it is put into words.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RemoteFailure {
    /// 401 or 403.
    Auth,
    /// No connection, or no answer.
    Offline,
    /// 404.
    NotFound,
    /// Anything else, with atomic-remote's text for it.
    Other(String),
}

/// The prefix of `StorageClient`'s error when a request could not be sent at
/// all: a refused connection, DNS, TLS or a dropped connection. atomic-remote
/// makes it a [`RemoteError::Other`], so this prefix is the only way to tell.
const STORAGE_REQUEST_FAILED: &str = "request failed: ";

/// Sorts a failed atomic.storage call into §12.2's reasons.
pub fn classify(error: &RemoteError) -> RemoteFailure {
    match error {
        RemoteError::AuthenticationFailed { .. }
        | RemoteError::HttpError {
            status: 401 | 403, ..
        } => RemoteFailure::Auth,
        RemoteError::HttpError { status: 404, .. }
        | RemoteError::RepositoryNotFound { .. }
        | RemoteError::ViewNotFound { .. } => RemoteFailure::NotFound,
        RemoteError::ConnectionFailed { .. } | RemoteError::Timeout { .. } | RemoteError::Io(_) => {
            RemoteFailure::Offline
        }
        RemoteError::Other(message) if message.starts_with(STORAGE_REQUEST_FAILED) => {
            RemoteFailure::Offline
        }
        other => RemoteFailure::Other(other.to_string()),
    }
}

/// SetupService for the sidecar whose phase is `setup`.
pub struct HostSetup {
    identity: Arc<SidecarIdentity>,
    setup: Arc<Setup>,
    clones: Arc<Clones>,
    timeout: Duration,
}

impl HostSetup {
    /// Serves SetupService for the sidecar whose phase is `setup`, listing as
    /// `identity` and starting clones with `clones`. Each listing call is
    /// bounded at `timeout`; the sidecar passes [`LISTING_TIMEOUT`].
    pub fn new(
        identity: Arc<SidecarIdentity>,
        setup: Arc<Setup>,
        clones: Arc<Clones>,
        timeout: Duration,
    ) -> Self {
        Self {
            identity,
            setup,
            clones,
            timeout,
        }
    }

    /// Runs `call`, bounded at the listing timeout, and puts a failure into
    /// atomicd's own words: `what` names what was looked up, for `NOT_FOUND`.
    async fn bounded<T, F>(&self, target: &Target, what: &str, call: F) -> Result<T, SetupError>
    where
        F: std::future::Future<Output = Result<T, RemoteError>>,
    {
        let outcome = tokio::time::timeout(self.timeout, call).await;
        let identity = self.identity.name();
        match outcome {
            Ok(Ok(value)) => Ok(value),
            Ok(Err(error)) => Err(target.describe(identity, what, classify(&error))),
            Err(_) => Err(SetupError::new(
                Kind::Offline,
                format!(
                    "atomic.storage at {} did not answer within {} s, \
                     for org '{}' as identity '{identity}'",
                    target.server_url,
                    self.timeout.as_secs_f64(),
                    target.org
                ),
            )),
        }
    }

    /// The `StorageClient` for `target`'s org.
    fn storage(target: &Target) -> Result<StorageClient, SetupError> {
        StorageClient::new(&target.org_url, &target.org, &target.token).map_err(|_| {
            SetupError::new(
                Kind::Config,
                format!(
                    "a client for org '{}' on {} could not be built",
                    target.org, target.server_url
                ),
            )
        })
    }
}

/// `text` with every copy of `token`, and of its signed claims and its
/// signature, replaced: a server that echoes the request's `Authorization`
/// header in an error body must not hand the token on to the caller.
fn scrub_token(text: &str, token: &str) -> String {
    let mut scrubbed = text.replace(token, "<token>");
    for segment in token
        .split('.')
        .skip(1)
        .filter(|segment| !segment.is_empty())
    {
        scrubbed = scrubbed.replace(segment, "<token>");
    }
    scrubbed
}

/// Refuses a server profile URL that does not parse, or that carries a user
/// name or a password. The message never contains the URL.
fn check_server_url(server_url: &str) -> Result<(), SetupError> {
    let url = url::Url::parse(server_url).map_err(|_| {
        SetupError::new(Kind::Config, "the server profile's url is not a valid URL")
    })?;
    if !url.username().is_empty() || url.password().is_some() {
        return Err(SetupError::new(
            Kind::Config,
            "the server profile's url carries a user name or a password; atomicd shows \
             the URL to the user, so remove them from config.toml",
        ));
    }
    Ok(())
}

#[tonic::async_trait]
impl SetupService for HostSetup {
    async fn get_setup_state(
        &self,
        _request: Request<GetSetupStateRequest>,
    ) -> Result<Response<SetupState>, Status> {
        // Before READY the state is all in memory. Once READY, the choice
        // comes from the working copy's origin and current view (§12.2).
        let Some(handle) = self.setup.repository() else {
            return Ok(Response::new(self.setup.state()));
        };
        let (view, origin) = tokio::task::spawn_blocking(move || {
            let view = handle.current_view();
            let repo = handle.repository_readonly()?;
            let origin = match repo.get_remote(ORIGIN) {
                Ok(entry) => Some(entry.url),
                Err(RepositoryError::RemoteNotFound { .. }) => None,
                Err(error) => return Err(repository_error(error)),
            };
            Ok::<_, Status>((view, origin))
        })
        .await
        .map_err(|_| Status::internal("atomicd: the setup state could not be read"))?
        // A local repository failure keeps libatomic's `atomic:<CODE>: `
        // format (§4.4), which §12.2's table has no setup reason for; its
        // message still goes through the one redaction function.
        .map_err(|status| Status::new(status.code(), redact(status.message())))?;

        let project_url = origin.as_deref().map(display_url).unwrap_or_default();
        let (workspace, project) = parse_project_url(&project_url).unwrap_or_default();
        Ok(Response::new(SetupState {
            phase: Phase::Ready as i32,
            working_copy: self.setup.working_copy().to_string_lossy().into_owned(),
            choice: Some(Choice {
                workspace,
                project,
                view,
                project_url,
            }),
            last_failure: None,
            progress: None,
        }))
    }

    async fn list_workspaces(
        &self,
        _request: Request<ListWorkspacesRequest>,
    ) -> Result<Response<ListWorkspacesResponse>, Status> {
        let target = resolve(&self.identity).await?;
        let client = Self::storage(&target)?;
        let what = format!("org '{}'", target.org);
        let mut workspaces: Vec<Workspace> = self
            .bounded(&target, &what, client.list_workspaces())
            .await?
            .into_iter()
            .map(|workspace| Workspace {
                slug: workspace.slug,
                name: workspace.name,
                visibility: workspace.visibility.to_string(),
            })
            .collect();
        workspaces.sort_by(|a, b| a.slug.cmp(&b.slug));
        Ok(Response::new(ListWorkspacesResponse {
            server: Some(Server {
                url: target.server_url,
                org: target.org,
                identity: self.identity.name().to_owned(),
            }),
            workspaces,
        }))
    }

    async fn list_projects(
        &self,
        request: Request<ListProjectsRequest>,
    ) -> Result<Response<ListProjectsResponse>, Status> {
        let workspace = request.into_inner().workspace;
        check_slug("workspace", &workspace)?;
        let target = resolve(&self.identity).await?;
        let client = Self::storage(&target)?;
        let what = format!("workspace '{workspace}' in org '{}'", target.org);
        let mut projects: Vec<Project> = self
            .bounded(&target, &what, client.list_projects(&workspace))
            .await?
            .into_iter()
            .map(|project| Project {
                slug: project.slug,
                name: project.name,
                default_view: project.default_view,
                visibility: project.visibility.to_string(),
                description: project.description,
            })
            .collect();
        projects.sort_by(|a, b| a.slug.cmp(&b.slug));
        Ok(Response::new(ListProjectsResponse { projects }))
    }

    async fn list_remote_views(
        &self,
        request: Request<ListRemoteViewsRequest>,
    ) -> Result<Response<ListRemoteViewsResponse>, Status> {
        let ListRemoteViewsRequest { workspace, project } = request.into_inner();
        check_slug("workspace", &workspace)?;
        check_slug("project", &project)?;
        let target = resolve(&self.identity).await?;
        let project_url = target.project_url(&workspace, &project);
        // The token minted for the server, as for the other listings. The
        // CLI's `view list --remote` gets the same header from
        // attach_identity, which falls back silently to sending none.
        let remote = target.remote(&project_url, self.timeout)?;
        let what = format!(
            "project '{project}' in workspace '{workspace}' of org '{}'",
            target.org
        );
        let mut views: Vec<RemoteView> = self
            .bounded(&target, &what, remote.list_view_refs())
            .await?
            .into_iter()
            .map(|view| RemoteView {
                name: view.name,
                scope: view.scope,
                parent: view.parent,
                change_count: view.change_count,
            })
            .collect();
        views.sort_by(|a, b| a.name.cmp(&b.name));
        Ok(Response::new(ListRemoteViewsResponse {
            project_url: redact(&project_url),
            views,
        }))
    }

    async fn start_clone(
        &self,
        request: Request<StartCloneRequest>,
    ) -> Result<Response<SetupState>, Status> {
        // The fields are checked before the phase (§12.5).
        let StartCloneRequest {
            workspace,
            project,
            view,
        } = request.into_inner();
        check_slug("workspace", &workspace)?;
        check_slug("project", &project)?;
        check_view(&view)?;
        let choice = Choice {
            workspace,
            project,
            view,
            project_url: String::new(),
        };
        match self.clones.start(choice) {
            Ok(state) => Ok(Response::new(state)),
            Err(Busy::Cloning) => {
                Err(SetupError::new(Kind::SetupInProgress, SETUP_IN_PROGRESS).into())
            }
            Err(Busy::Ready) => {
                Err(SetupError::new(Kind::AlreadyConfigured, ALREADY_CONFIGURED).into())
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn redact_removes_userinfo_from_every_url() {
        assert_eq!(
            redact("see https://alice:hunter2@example.com/x and http://bob@h:8080?q"),
            "see https://example.com/x and http://h:8080?q"
        );
        assert_eq!(redact("no url here"), "no url here");
        assert_eq!(redact("http://h/a@b"), "http://h/a@b");
        assert_eq!(redact("http://"), "http://");
    }

    #[test]
    fn truncate_cuts_at_a_character_boundary() {
        assert_eq!(truncate("abc", 5), "abc");
        assert_eq!(truncate("abcdef", 3), "abc");
        assert_eq!(truncate("aé", 2), "a");
    }

    #[test]
    fn a_good_slug_passes() {
        for slug in [
            "a",
            "my-project",
            "v1.2_x",
            &"a".repeat(MAX_SLUG_BYTES),
            "...",
        ] {
            assert_eq!(check_slug("workspace", slug), Ok(()), "{slug}");
        }
    }

    #[test]
    fn a_bad_slug_is_invalid_argument_and_never_echoed() {
        let long = "a".repeat(MAX_SLUG_BYTES + 1);
        for slug in [
            "", ".", "..", "a/b", "a?b", "a#b", "a@b", "a%2f", "a b", "é", &long,
        ] {
            let error = check_slug("workspace", slug).unwrap_err();
            assert_eq!(error.kind(), Kind::InvalidArgument, "{slug}");
            let status = Status::from(error);
            assert_eq!(status.code(), tonic::Code::InvalidArgument);
            assert!(
                status
                    .message()
                    .starts_with("atomicd:INVALID_ARGUMENT: workspace "),
                "{}",
                status.message()
            );
        }
    }

    #[test]
    fn a_view_name_is_utf8_without_control_characters() {
        for view in ["dev", "feature/x y", "é", &"v".repeat(MAX_VIEW_BYTES)] {
            assert_eq!(check_view(view), Ok(()), "{view}");
        }
        let long = "v".repeat(MAX_VIEW_BYTES + 1);
        for view in ["", "a\nb", "a\u{7f}", &long] {
            let error = check_view(view).unwrap_err();
            assert_eq!(error.kind(), Kind::InvalidArgument, "{view:?}");
        }
    }

    #[test]
    fn a_displayed_url_has_no_userinfo_query_or_fragment() {
        assert_eq!(
            display_url("https://a:b@h/workspaces/w/projects/p/code?token=t#f"),
            "https://h/workspaces/w/projects/p/code"
        );
        assert_eq!(display_url("not a url"), "");
    }

    #[test]
    fn a_token_echoed_in_a_body_is_scrubbed() {
        let token = "aGVhZGVy.Y2xhaW1z.c2lnbmF0dXJl";
        let text = format!("you sent Bearer {token}; sig c2lnbmF0dXJl, claims Y2xhaW1z");
        let scrubbed = scrub_token(&text, token);
        assert!(!scrubbed.contains("c2lnbmF0dXJl"), "{scrubbed}");
        assert!(!scrubbed.contains("Y2xhaW1z"), "{scrubbed}");
    }

    #[test]
    fn a_project_url_names_its_workspace_and_project() {
        assert_eq!(
            parse_project_url("https://o.atomic.storage/workspaces/w/projects/p/code"),
            Some(("w".to_owned(), "p".to_owned()))
        );
        assert_eq!(
            parse_project_url("http://127.0.0.1:1/workspaces/w/projects/p/code/"),
            Some(("w".to_owned(), "p".to_owned()))
        );
        for other in [
            "",
            "not a url",
            "https://h/workspaces/w/projects/p",
            "https://h/x/workspaces/w/projects/p/code",
            "https://h/workspaces//projects/p/code",
            "https://h/workspaces/w/projects/p/code?token=t",
            "https://h/workspaces/w/projects/p/code#f",
        ] {
            assert_eq!(parse_project_url(other), None, "{other}");
        }
    }

    #[test]
    fn remote_errors_sort_into_reasons() {
        assert_eq!(
            classify(&RemoteError::unauthorized("no")),
            RemoteFailure::Auth
        );
        assert_eq!(classify(&RemoteError::forbidden("no")), RemoteFailure::Auth);
        assert_eq!(
            classify(&RemoteError::auth_failed("u", "no")),
            RemoteFailure::Auth
        );
        assert_eq!(
            classify(&RemoteError::not_found("no")),
            RemoteFailure::NotFound
        );
        assert_eq!(
            classify(&RemoteError::repo_not_found("u")),
            RemoteFailure::NotFound
        );
        assert_eq!(classify(&RemoteError::timeout(30)), RemoteFailure::Offline);
        assert_eq!(
            classify(&RemoteError::other("request failed: connection refused")),
            RemoteFailure::Offline
        );
        assert_eq!(
            classify(&RemoteError::server_error(500, "boom")),
            RemoteFailure::Other("HTTP error 500: boom".to_owned())
        );
        assert_eq!(
            classify(&RemoteError::other("invalid response JSON")),
            RemoteFailure::Other("invalid response JSON".to_owned())
        );
    }

    #[test]
    fn each_kind_has_its_code_and_prefix() {
        for (kind, code, prefix) in [
            (
                Kind::InvalidArgument,
                tonic::Code::InvalidArgument,
                "atomicd:INVALID_ARGUMENT: ",
            ),
            (
                Kind::AlreadyConfigured,
                tonic::Code::FailedPrecondition,
                "atomicd:ALREADY_CONFIGURED: ",
            ),
            (
                Kind::SetupInProgress,
                tonic::Code::FailedPrecondition,
                "atomicd:SETUP_IN_PROGRESS: ",
            ),
            (
                Kind::NotConfigured,
                tonic::Code::FailedPrecondition,
                "atomicd:NOT_CONFIGURED: ",
            ),
            (
                Kind::Config,
                tonic::Code::FailedPrecondition,
                "atomicd:CONFIG: ",
            ),
            (Kind::Auth, tonic::Code::Unauthenticated, "atomicd:AUTH: "),
            (Kind::Offline, tonic::Code::Unavailable, "atomicd:OFFLINE: "),
            (Kind::NotFound, tonic::Code::NotFound, "atomicd:NOT_FOUND: "),
            (Kind::Remote, tonic::Code::Unknown, "atomicd:REMOTE: "),
        ] {
            let status = Status::from(SetupError::new(kind, "x://u:p@h y"));
            assert_eq!(status.code(), code, "{kind:?}");
            assert_eq!(status.message(), format!("{prefix}x://h y"), "{kind:?}");
        }
    }
}
