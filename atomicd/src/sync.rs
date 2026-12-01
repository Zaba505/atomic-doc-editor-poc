//! SyncService over [`SyncImpl`], guarded against a missing `repository`
//! (docs/sidecar.md §3.4, check 5).
//!
//! Every method checks the request's `repository` and then delegates to
//! [`SyncImpl`] unchanged. Push credentials (§3.6) come later.

use std::sync::Arc;

use libatomic::daemon::services_sync::SyncImpl;
use libatomic::daemon::state::DaemonState;
use libatomic::proto::sync_service_server::SyncService;
use libatomic::proto::{
    BindRemoteProjectRequest, BindRemoteProjectResponse, ListRemotesRequest, ListRemotesResponse,
    ManageRemotesRequest, ManageRemotesResponse, PullChangesRequest, PullChangesResponse,
    PushChangesRequest, PushChangesResponse,
};
use tonic::{Request, Response, Status};

use crate::repository::require_repository;

/// SyncService over [`SyncImpl`], refusing a request without a `repository`
/// before the handler can `unwrap()` it.
pub struct HostSync {
    inner: SyncImpl,
}

impl HostSync {
    /// Serves SyncService over `state`.
    pub fn new(state: Arc<DaemonState>) -> Self {
        Self {
            inner: SyncImpl { state },
        }
    }
}

#[tonic::async_trait]
impl SyncService for HostSync {
    async fn push_changes(
        &self,
        request: Request<PushChangesRequest>,
    ) -> Result<Response<PushChangesResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.push_changes(request).await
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

    fn host() -> HostSync {
        HostSync::new(Arc::new(DaemonState::new()))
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
        let host = host();
        assert_repository_required(host.push_changes(Request::new(Default::default())).await);
        assert_repository_required(host.pull_changes(Request::new(Default::default())).await);
        assert_repository_required(host.list_remotes(Request::new(Default::default())).await);
        assert_repository_required(host.manage_remotes(Request::new(Default::default())).await);
        assert_repository_required(
            host.bind_remote_project(Request::new(Default::default()))
                .await,
        );
    }
}
