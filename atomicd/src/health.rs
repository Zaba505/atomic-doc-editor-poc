//! `atomicd healthcheck` (docs/sidecar.md §3.7).
//!
//! It calls `DaemonService/Health` over the socket. There is no
//! `grpc.health.v1` service: libatomic doesn't implement one.

use std::fmt;
use std::path::Path;
use std::time::Duration;

use libatomic::proto::daemon_service_client::DaemonServiceClient;
use libatomic::proto::{HealthRequest, ServingStatus};
use tonic::transport::{Channel, Endpoint, Uri};

/// How long `atomicd healthcheck` waits for an answer.
pub const HEALTHCHECK_TIMEOUT: Duration = Duration::from_secs(2);

/// Why the health check failed.
#[derive(Debug)]
pub enum HealthError {
    /// Nothing exists at the socket path.
    Missing,
    /// The socket could not be connected to.
    Connect(tonic::transport::Error),
    /// The Health call failed.
    Call(tonic::Status),
    /// The sidecar answered with a status other than `SERVING`.
    NotServing(i32),
    /// Nothing answered within the timeout.
    TimedOut(Duration),
}

impl fmt::Display for HealthError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            HealthError::Missing => write!(f, "--socket: nothing exists at the socket path"),
            HealthError::Connect(error) => write!(f, "connecting to the socket: {error}"),
            HealthError::Call(status) => write!(f, "Health failed: {:?}", status.code()),
            HealthError::NotServing(status) => {
                let name = ServingStatus::try_from(*status)
                    .map(|s| s.as_str_name().to_owned())
                    .unwrap_or_else(|_| status.to_string());
                write!(f, "the sidecar is not serving: its status is {name}")
            }
            HealthError::TimedOut(timeout) => {
                write!(f, "nothing answered within {} ms", timeout.as_millis())
            }
        }
    }
}

impl std::error::Error for HealthError {}

/// Calls `DaemonService/Health` on the sidecar at `socket`, and succeeds only
/// when it answers `SERVING` within `timeout`.
pub async fn healthcheck(socket: &Path, timeout: Duration) -> Result<(), HealthError> {
    if std::fs::symlink_metadata(socket).is_err() {
        return Err(HealthError::Missing);
    }
    let check = async {
        let channel = connect(socket).await.map_err(HealthError::Connect)?;
        let response = DaemonServiceClient::new(channel)
            .health(HealthRequest {})
            .await
            .map_err(HealthError::Call)?
            .into_inner();
        if response.status == ServingStatus::Serving as i32 {
            Ok(())
        } else {
            Err(HealthError::NotServing(response.status))
        }
    };
    tokio::time::timeout(timeout, check)
        .await
        .unwrap_or(Err(HealthError::TimedOut(timeout)))
}

/// Opens a gRPC channel to the Unix socket at `socket`.
pub async fn connect(socket: &Path) -> Result<Channel, tonic::transport::Error> {
    let socket = socket.to_path_buf();
    // The URI is required by the API and ignored: the connector dials the
    // socket.
    Endpoint::from_static("http://atomicd.invalid")
        .connect_with_connector(tower::service_fn(move |_: Uri| {
            let socket = socket.clone();
            async move {
                let stream = tokio::net::UnixStream::connect(socket).await?;
                Ok::<_, std::io::Error>(hyper_util::rt::TokioIo::new(stream))
            }
        }))
        .await
}
