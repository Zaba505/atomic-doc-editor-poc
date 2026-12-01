//! RepositoryQueryService over [`QueryImpl`], with `GetChange` guarded against
//! a missing `repository` (docs/sidecar.md §3.4, check 5).
//!
//! `GetChange` is the one allowlisted query whose handler `unwrap()`s the
//! request's `repository`; `Status` falls back to a default reference instead.
//! So `GetChange` checks it first, and every method delegates to [`QueryImpl`]
//! unchanged.

use std::sync::Arc;

use libatomic::daemon::services::QueryImpl;
use libatomic::daemon::state::DaemonState;
use libatomic::proto::repository_query_service_server::RepositoryQueryService;
use libatomic::proto::{
    DiffRequest, DiffWorkingCopyRequest, GetChangeRequest, GetChangeResponse, ListConflictsRequest,
    ListConflictsResponse, LogRequest, LogResponse, PreviewMutationRequest,
    PreviewMutationResponse, PreviewRestoreRequest, StatusRequest, StatusResponse,
};
use tonic::{Request, Response, Status};

use crate::repository::require_repository;

/// RepositoryQueryService over [`QueryImpl`], refusing a `GetChange` without a
/// `repository` before the handler can `unwrap()` it.
pub struct HostQuery {
    inner: QueryImpl,
}

impl HostQuery {
    /// Serves RepositoryQueryService over `state`.
    pub fn new(state: Arc<DaemonState>) -> Self {
        Self {
            inner: QueryImpl { state },
        }
    }
}

#[tonic::async_trait]
impl RepositoryQueryService for HostQuery {
    async fn status(
        &self,
        request: Request<StatusRequest>,
    ) -> Result<Response<StatusResponse>, Status> {
        self.inner.status(request).await
    }

    async fn log(&self, request: Request<LogRequest>) -> Result<Response<LogResponse>, Status> {
        self.inner.log(request).await
    }

    async fn get_change(
        &self,
        request: Request<GetChangeRequest>,
    ) -> Result<Response<GetChangeResponse>, Status> {
        require_repository(request.get_ref().repository.as_ref())?;
        self.inner.get_change(request).await
    }

    type DiffStream = <QueryImpl as RepositoryQueryService>::DiffStream;

    async fn diff(
        &self,
        request: Request<DiffRequest>,
    ) -> Result<Response<Self::DiffStream>, Status> {
        self.inner.diff(request).await
    }

    type DiffWorkingCopyStream = <QueryImpl as RepositoryQueryService>::DiffWorkingCopyStream;

    async fn diff_working_copy(
        &self,
        request: Request<DiffWorkingCopyRequest>,
    ) -> Result<Response<Self::DiffWorkingCopyStream>, Status> {
        self.inner.diff_working_copy(request).await
    }

    async fn preview_mutation(
        &self,
        request: Request<PreviewMutationRequest>,
    ) -> Result<Response<PreviewMutationResponse>, Status> {
        self.inner.preview_mutation(request).await
    }

    async fn preview_restore(
        &self,
        request: Request<PreviewRestoreRequest>,
    ) -> Result<Response<PreviewMutationResponse>, Status> {
        self.inner.preview_restore(request).await
    }

    async fn list_conflicts(
        &self,
        request: Request<ListConflictsRequest>,
    ) -> Result<Response<ListConflictsResponse>, Status> {
        self.inner.list_conflicts(request).await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::repository::REPOSITORY_REQUIRED;

    // QueryImpl would panic on this request; the guard answers first.
    #[tokio::test]
    async fn get_change_refuses_a_missing_repository() {
        let host = HostQuery::new(Arc::new(DaemonState::new()));
        let status = host
            .get_change(Request::new(GetChangeRequest::default()))
            .await
            .unwrap_err();
        assert_eq!(status.code(), tonic::Code::InvalidArgument);
        assert_eq!(
            status.message(),
            format!("atomic:INVALID_ARGUMENT: {REPOSITORY_REQUIRED}")
        );
    }
}
