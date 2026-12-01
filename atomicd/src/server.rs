//! Binding the socket and serving it (docs/sidecar.md §3.3 and §3.7).
//!
//! [`bind`] checks the repository, registers it, clears a stale socket, binds
//! and sets the socket's mode, in that order, so that a refused start never
//! leaves a socket file behind. [`Sidecar::serve`] serves until the shutdown
//! future completes, lets in-flight calls finish, and removes the socket.

use std::fmt;
use std::future::Future;
use std::io;
use std::os::unix::fs::{FileTypeExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use atomic_repository::Repository;
use libatomic::daemon::services::{MutationImpl, QueryImpl};
use libatomic::daemon::services_query::ViewImpl;
use libatomic::daemon::services_sync::SyncImpl;
use libatomic::daemon::state::DaemonState;
use libatomic::proto::daemon_service_server::DaemonServiceServer;
use libatomic::proto::repository_mutation_service_server::RepositoryMutationServiceServer;
use libatomic::proto::repository_query_service_server::RepositoryQueryServiceServer;
use libatomic::proto::sync_service_server::SyncServiceServer;
use libatomic::proto::view_service_server::ViewServiceServer;
use tokio::net::UnixListener;
use tokio_stream::wrappers::UnixListenerStream;
use tower::ServiceBuilder;

use crate::config::{ServeSettings, REPOSITORY_VAR, SOCKET_VAR};
use crate::daemon::HostDaemon;
use crate::log::LogLayer;
use crate::panic::CatchPanicLayer;
use crate::MAX_MESSAGE_BYTES;

/// The socket file's mode once bound: the sidecar's user and group only.
pub const SOCKET_MODE: u32 = 0o660;

/// Why the sidecar would not start.
#[derive(Debug)]
pub enum StartError {
    /// `--repository` names nothing.
    RepositoryMissing,
    /// `--repository` could not be read.
    RepositoryUnreadable(io::Error),
    /// `--repository` is not an absolute path.
    RepositoryRelative,
    /// `--repository` is not the root of an Atomic working copy.
    NotARepositoryRoot(String),
    /// `--socket` names an existing file that is not a socket.
    SocketNotASocket,
    /// The socket could not be cleared, bound or given its mode.
    Socket(io::Error),
}

impl fmt::Display for StartError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let repository = format!("--repository ({REPOSITORY_VAR})");
        let socket = format!("--socket ({SOCKET_VAR})");
        match self {
            StartError::RepositoryMissing => write!(f, "{repository} does not exist"),
            StartError::RepositoryUnreadable(error) => {
                write!(f, "{repository} could not be read: {error}")
            }
            StartError::RepositoryRelative => write!(f, "{repository} must be an absolute path"),
            StartError::NotARepositoryRoot(why) => {
                write!(
                    f,
                    "{repository} is not the root of an Atomic working copy: {why}"
                )
            }
            StartError::SocketNotASocket => write!(
                f,
                "{socket} names an existing file that is not a socket; atomicd leaves it alone"
            ),
            StartError::Socket(error) => write!(f, "{socket} could not be bound: {error}"),
        }
    }
}

impl std::error::Error for StartError {}

/// A sidecar whose repository is registered and whose socket is bound, but
/// which is not serving yet.
pub struct Sidecar {
    listener: UnixListener,
    socket: PathBuf,
    state: Arc<DaemonState>,
    root: PathBuf,
}

/// Checks `settings.repository`, registers it, and binds `settings.socket`.
///
/// Call it inside a Tokio runtime. Every refusal comes before anything is
/// done to the socket path, except the refusal of a socket path that names a
/// file that is not a socket, which leaves that file alone.
pub fn bind(settings: &ServeSettings) -> Result<Sidecar, StartError> {
    let root = repository_root(&settings.repository)?;

    // Register before the socket accepts a call (SD3).
    let state = Arc::new(DaemonState::new());
    state.register(root.clone());

    clear_stale_socket(&settings.socket)?;
    let listener = UnixListener::bind(&settings.socket).map_err(StartError::Socket)?;
    let mode = std::fs::Permissions::from_mode(SOCKET_MODE);
    if let Err(error) = std::fs::set_permissions(&settings.socket, mode) {
        drop(listener);
        let _ = std::fs::remove_file(&settings.socket);
        return Err(StartError::Socket(error));
    }

    Ok(Sidecar {
        listener,
        socket: settings.socket.clone(),
        state,
        root,
    })
}

/// Checks that `repository` is the canonical root of a working copy, and
/// returns that root.
fn repository_root(repository: &Path) -> Result<PathBuf, StartError> {
    if !repository.is_absolute() {
        return Err(StartError::RepositoryRelative);
    }
    let canonical = match repository.canonicalize() {
        Ok(canonical) => canonical,
        Err(error) if error.kind() == io::ErrorKind::NotFound => {
            return Err(StartError::RepositoryMissing)
        }
        Err(error) => return Err(StartError::RepositoryUnreadable(error)),
    };
    let found = Repository::find_root(&canonical)
        .map_err(|error| StartError::NotARepositoryRoot(error.to_string()))?;
    let found = found.canonicalize().unwrap_or(found);
    if found != canonical {
        return Err(StartError::NotARepositoryRoot(
            "it is inside a working copy, not its root".to_owned(),
        ));
    }
    Ok(canonical)
}

/// Removes a socket left behind at `socket`. Anything else there is refused
/// and left alone.
fn clear_stale_socket(socket: &Path) -> Result<(), StartError> {
    match std::fs::symlink_metadata(socket) {
        Ok(metadata) if metadata.file_type().is_socket() => {
            std::fs::remove_file(socket).map_err(StartError::Socket)
        }
        Ok(_) => Err(StartError::SocketNotASocket),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(error) => Err(StartError::Socket(error)),
    }
}

impl Sidecar {
    /// Where the socket is bound.
    pub fn socket(&self) -> &Path {
        &self.socket
    }

    /// The canonical root of the repository served.
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// Serves until `shutdown` completes, then stops accepting, lets in-flight
    /// calls finish and removes the socket file.
    pub async fn serve<F>(self, shutdown: F) -> Result<(), tonic::transport::Error>
    where
        F: Future<Output = ()>,
    {
        let Sidecar {
            listener,
            socket,
            state,
            root,
        } = self;

        let daemon = DaemonServiceServer::new(HostDaemon::new(state.clone(), root))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let query = RepositoryQueryServiceServer::new(QueryImpl {
            state: state.clone(),
        })
        .max_decoding_message_size(MAX_MESSAGE_BYTES)
        .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let mutation = RepositoryMutationServiceServer::new(MutationImpl {
            state: state.clone(),
        })
        .max_decoding_message_size(MAX_MESSAGE_BYTES)
        .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let view = ViewServiceServer::new(ViewImpl {
            state: state.clone(),
        })
        .max_decoding_message_size(MAX_MESSAGE_BYTES)
        .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let sync = SyncServiceServer::new(SyncImpl { state })
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);

        let result = tonic::transport::Server::builder()
            // The log layer is outside the panic layer, so a panic is logged
            // as the INTERNAL it became.
            .layer(ServiceBuilder::new().layer(LogLayer).layer(CatchPanicLayer))
            .add_service(daemon)
            .add_service(query)
            .add_service(mutation)
            .add_service(view)
            .add_service(sync)
            .serve_with_incoming_shutdown(UnixListenerStream::new(listener), shutdown)
            .await;

        match std::fs::remove_file(&socket) {
            Ok(()) => {}
            Err(error) if error.kind() == io::ErrorKind::NotFound => {}
            Err(error) => tracing::warn!(%error, "the socket file could not be removed"),
        }
        result
    }
}
