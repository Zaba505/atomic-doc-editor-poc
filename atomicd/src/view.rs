//! ViewService over [`ViewImpl`], guarded against a missing `repository`
//! (docs/sidecar.md §3.4, check 5).
//!
//! Every method checks the request's `repository` and then delegates to
//! [`ViewImpl`] unchanged.

use std::sync::Arc;

use libatomic::daemon::services_query::ViewImpl;
use libatomic::daemon::state::DaemonState;
use libatomic::proto::view_service_server::ViewService;
use libatomic::proto::{
    CreateViewRequest, CreateViewResponse, DeleteViewRequest, DeleteViewResponse, ListViewsRequest,
    ListViewsResponse, SetViewScopeRequest, SetViewScopeResponse, SplitViewRequest,
    SplitViewResponse, SwitchViewRequest, SwitchViewResponse,
};
use tonic::{Request, Response, Status};

use crate::repository::require_repository;

/// ViewService over [`ViewImpl`], refusing a request without a `repository`
/// before the handler can `unwrap()` it.
pub struct HostView {
    inner: ViewImpl,
}

impl HostView {
    /// Serves ViewService over `state`.
    pub fn new(state: Arc<DaemonState>) -> Self {
        Self {
            inner: ViewImpl { state },
        }
    }
}

#[tonic::async_trait]
impl ViewService for HostView {
    async fn list_views(
        &self,
        request: Request<ListViewsRequest>,
    ) -> Result<Response<ListViewsResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.list_views(request).await
    }

    async fn create_view(
        &self,
        request: Request<CreateViewRequest>,
    ) -> Result<Response<CreateViewResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.create_view(request).await
    }

    async fn switch_view(
        &self,
        request: Request<SwitchViewRequest>,
    ) -> Result<Response<SwitchViewResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.switch_view(request).await
    }

    async fn delete_view(
        &self,
        request: Request<DeleteViewRequest>,
    ) -> Result<Response<DeleteViewResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.delete_view(request).await
    }

    async fn set_view_scope(
        &self,
        request: Request<SetViewScopeRequest>,
    ) -> Result<Response<SetViewScopeResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.set_view_scope(request).await
    }

    async fn split_view(
        &self,
        request: Request<SplitViewRequest>,
    ) -> Result<Response<SplitViewResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.split_view(request).await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::repository::REPOSITORY_REQUIRED;

    fn host() -> HostView {
        HostView::new(Arc::new(DaemonState::new()))
    }

    fn assert_repository_required<T: std::fmt::Debug>(result: Result<T, Status>) {
        let status = result.unwrap_err();
        assert_eq!(status.code(), tonic::Code::InvalidArgument);
        assert_eq!(
            status.message(),
            format!("atomic:INVALID_ARGUMENT: {REPOSITORY_REQUIRED}")
        );
    }

    // Each call would panic in ViewImpl, which unwraps the repository; the
    // guard answers first.
    #[tokio::test]
    async fn every_method_refuses_a_missing_repository() {
        let host = host();
        assert_repository_required(host.list_views(Request::new(Default::default())).await);
        assert_repository_required(host.create_view(Request::new(Default::default())).await);
        assert_repository_required(host.switch_view(Request::new(Default::default())).await);
        assert_repository_required(host.delete_view(Request::new(Default::default())).await);
        assert_repository_required(host.set_view_scope(Request::new(Default::default())).await);
        assert_repository_required(host.split_view(Request::new(Default::default())).await);
    }
}
