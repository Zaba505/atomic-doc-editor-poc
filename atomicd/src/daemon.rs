//! DaemonService for one repository (docs/sidecar.md SD3).
//!
//! libatomic's repository registry lives in memory and registers whatever
//! path `ResolveRepository` is given. [`HostDaemon`] keeps the registry at the
//! one repository the sidecar was started with: it answers `ResolveRepository`
//! for that repository's root and refuses every other path before
//! [`DaemonImpl`] sees it. Every other method delegates to [`DaemonImpl`]
//! unchanged.

use std::path::{Path, PathBuf};
use std::sync::Arc;

use libatomic::daemon::services::DaemonImpl;
use libatomic::daemon::state::{domain_status, DaemonState};
use libatomic::proto::daemon_service_server::DaemonService;
use libatomic::proto::{
    ErrorCode, GetCapabilitiesRequest, GetCapabilitiesResponse, HealthRequest, HealthResponse,
    ListRepositoriesRequest, ListRepositoriesResponse, RegisterRepositoryRequest,
    RegisterRepositoryResponse, ResolveRepositoryRequest, ResolveRepositoryResponse,
    ShutdownRequest, ShutdownResponse,
};
use tonic::{Request, Response, Status};

/// The message `ResolveRepository` refuses every other path with.
pub const OTHER_REPOSITORY_MESSAGE: &str = "atomicd serves only the repository it was started with";

/// DaemonService over [`DaemonImpl`], confined to one repository.
pub struct HostDaemon {
    inner: DaemonImpl,
    root: PathBuf,
}

impl HostDaemon {
    /// Serves DaemonService over `state`, answering `ResolveRepository` only
    /// for `root`. `root` must be canonical and already registered with
    /// `state`.
    pub fn new(state: Arc<DaemonState>, root: PathBuf) -> Self {
        Self {
            inner: DaemonImpl { state },
            root,
        }
    }

    /// Whether `path` names the served repository's root.
    async fn is_root(&self, path: &str) -> bool {
        let path = Path::new(path);
        if !path.is_absolute() {
            return false;
        }
        match tokio::fs::canonicalize(path).await {
            Ok(canonical) => canonical == self.root,
            Err(_) => false,
        }
    }
}

#[tonic::async_trait]
impl DaemonService for HostDaemon {
    async fn health(
        &self,
        request: Request<HealthRequest>,
    ) -> Result<Response<HealthResponse>, Status> {
        self.inner.health(request).await
    }

    async fn get_capabilities(
        &self,
        request: Request<GetCapabilitiesRequest>,
    ) -> Result<Response<GetCapabilitiesResponse>, Status> {
        self.inner.get_capabilities(request).await
    }

    async fn resolve_repository(
        &self,
        request: Request<ResolveRepositoryRequest>,
    ) -> Result<Response<ResolveRepositoryResponse>, Status> {
        if !self.is_root(&request.get_ref().path).await {
            return Err(domain_status(
                ErrorCode::Forbidden,
                OTHER_REPOSITORY_MESSAGE,
            ));
        }
        // Hand DaemonImpl the canonical root, so that an alias of the root
        // (a trailing slash, a symlink) resolves exactly as the root does.
        let (metadata, extensions, mut message) = request.into_parts();
        message.path = self.root.to_string_lossy().into_owned();
        self.inner
            .resolve_repository(Request::from_parts(metadata, extensions, message))
            .await
    }

    async fn register_repository(
        &self,
        request: Request<RegisterRepositoryRequest>,
    ) -> Result<Response<RegisterRepositoryResponse>, Status> {
        self.inner.register_repository(request).await
    }

    async fn list_repositories(
        &self,
        request: Request<ListRepositoriesRequest>,
    ) -> Result<Response<ListRepositoriesResponse>, Status> {
        self.inner.list_repositories(request).await
    }

    async fn shutdown(
        &self,
        request: Request<ShutdownRequest>,
    ) -> Result<Response<ShutdownResponse>, Status> {
        self.inner.shutdown(request).await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::TempDir;
    use tonic::Code;

    /// A HostDaemon whose root is a fresh directory, registered as `bind`
    /// registers it. Refusals happen before `DaemonImpl`, so the root needs
    /// no repository in it.
    fn host() -> (TempDir, PathBuf, Arc<DaemonState>, HostDaemon) {
        let dir = TempDir::new().unwrap();
        let root = dir.path().join("root");
        std::fs::create_dir(&root).unwrap();
        let root = root.canonicalize().unwrap();
        let state = Arc::new(DaemonState::new());
        state.register(root.clone());
        let host = HostDaemon::new(state.clone(), root.clone());
        (dir, root, state, host)
    }

    async fn resolve(host: &HostDaemon, path: &Path) -> Result<(), Status> {
        host.resolve_repository(Request::new(ResolveRepositoryRequest {
            path: path.to_string_lossy().into_owned(),
        }))
        .await
        .map(|_| ())
    }

    // ListRepositories is off the socket's allowlist, so these registry checks
    // live here rather than in the integration tests.

    #[tokio::test]
    async fn another_path_is_refused_before_daemon_impl_registers_it() {
        let (dir, _root, state, host) = host();
        let second = dir.path().join("second");
        std::fs::create_dir(&second).unwrap();

        let status = resolve(&host, &second).await.unwrap_err();
        assert_eq!(status.code(), Code::PermissionDenied);
        assert!(
            status.message().contains(OTHER_REPOSITORY_MESSAGE),
            "{}",
            status.message()
        );
        assert_eq!(state.list().len(), 1);
    }

    #[tokio::test]
    async fn a_subdirectory_is_refused_before_daemon_impl_registers_it() {
        let (_dir, root, state, host) = host();
        let subdirectory = root.join("docs");
        std::fs::create_dir(&subdirectory).unwrap();

        let status = resolve(&host, &subdirectory).await.unwrap_err();
        assert_eq!(status.code(), Code::PermissionDenied);
        assert_eq!(state.list().len(), 1);
    }

    #[tokio::test]
    async fn a_relative_path_is_refused() {
        let (_dir, _root, state, host) = host();
        let status = resolve(&host, Path::new("root")).await.unwrap_err();
        assert_eq!(status.code(), Code::PermissionDenied);
        assert_eq!(state.list().len(), 1);
    }
}
