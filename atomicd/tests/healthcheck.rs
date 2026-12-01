//! `atomicd healthcheck` against things that are not a serving sidecar
//! (docs/sidecar.md §3.7). None of these makes a repository, so none needs
//! `ATOMIC_CONFIG_DIR`.

use std::path::{Path, PathBuf};

use atomicd::health::{healthcheck, HealthError, HEALTHCHECK_TIMEOUT};
use libatomic::proto::daemon_service_server::{DaemonService, DaemonServiceServer};
use libatomic::proto::{
    GetCapabilitiesRequest, GetCapabilitiesResponse, HealthRequest, HealthResponse,
    ListRepositoriesRequest, ListRepositoriesResponse, RegisterRepositoryRequest,
    RegisterRepositoryResponse, ResolveRepositoryRequest, ResolveRepositoryResponse, ServingStatus,
    ShutdownRequest, ShutdownResponse,
};
use tempfile::TempDir;
use tokio_stream::wrappers::UnixListenerStream;
use tonic::{Request, Response, Status};

fn socket_in(dir: &TempDir) -> PathBuf {
    dir.path().join("atomicd.sock")
}

#[tokio::test]
async fn fails_when_the_socket_is_missing() {
    let dir = TempDir::new().unwrap();
    let error = healthcheck(&socket_in(&dir), HEALTHCHECK_TIMEOUT)
        .await
        .unwrap_err();
    assert!(matches!(error, HealthError::Missing), "{error}");
}

/// A socket whose listener never accepts: the connection sits in the backlog
/// and nothing ever answers. The clock is paused, so the 2 s timeout passes
/// without the test waiting for it.
#[tokio::test(start_paused = true)]
async fn fails_when_nothing_answers_within_the_timeout() {
    let dir = TempDir::new().unwrap();
    let socket = socket_in(&dir);
    let _listener = std::os::unix::net::UnixListener::bind(&socket).unwrap();

    let error = healthcheck(&socket, HEALTHCHECK_TIMEOUT).await.unwrap_err();
    assert!(matches!(error, HealthError::TimedOut(_)), "{error}");
}

#[tokio::test]
async fn fails_when_the_status_is_not_serving() {
    let dir = TempDir::new().unwrap();
    let socket = socket_in(&dir);
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let server = serve_fake(&socket, ServingStatus::NotServing, async {
        let _ = stopped.await;
    });

    let error = healthcheck(&socket, HEALTHCHECK_TIMEOUT).await.unwrap_err();
    assert!(
        matches!(error, HealthError::NotServing(status) if status == ServingStatus::NotServing as i32),
        "{error}"
    );

    stop.send(()).unwrap();
    server.await.unwrap().unwrap();
}

#[test]
fn the_timeout_is_two_seconds() {
    assert_eq!(HEALTHCHECK_TIMEOUT, std::time::Duration::from_secs(2));
}

fn serve_fake(
    socket: &Path,
    status: ServingStatus,
    shutdown: impl std::future::Future<Output = ()> + Send + 'static,
) -> tokio::task::JoinHandle<Result<(), tonic::transport::Error>> {
    let listener = tokio::net::UnixListener::bind(socket).unwrap();
    tokio::spawn(
        tonic::transport::Server::builder()
            .add_service(DaemonServiceServer::new(FakeDaemon { status }))
            .serve_with_incoming_shutdown(UnixListenerStream::new(listener), shutdown),
    )
}

/// A DaemonService that answers Health with a fixed status.
struct FakeDaemon {
    status: ServingStatus,
}

#[tonic::async_trait]
impl DaemonService for FakeDaemon {
    async fn health(&self, _: Request<HealthRequest>) -> Result<Response<HealthResponse>, Status> {
        Ok(Response::new(HealthResponse {
            status: self.status as i32,
            pid: 0,
            features: Vec::new(),
        }))
    }

    async fn get_capabilities(
        &self,
        _: Request<GetCapabilitiesRequest>,
    ) -> Result<Response<GetCapabilitiesResponse>, Status> {
        Err(Status::unimplemented("fake"))
    }

    async fn resolve_repository(
        &self,
        _: Request<ResolveRepositoryRequest>,
    ) -> Result<Response<ResolveRepositoryResponse>, Status> {
        Err(Status::unimplemented("fake"))
    }

    async fn register_repository(
        &self,
        _: Request<RegisterRepositoryRequest>,
    ) -> Result<Response<RegisterRepositoryResponse>, Status> {
        Err(Status::unimplemented("fake"))
    }

    async fn list_repositories(
        &self,
        _: Request<ListRepositoriesRequest>,
    ) -> Result<Response<ListRepositoriesResponse>, Status> {
        Err(Status::unimplemented("fake"))
    }

    async fn shutdown(
        &self,
        _: Request<ShutdownRequest>,
    ) -> Result<Response<ShutdownResponse>, Status> {
        Err(Status::unimplemented("fake"))
    }
}
