//! Binding the socket and serving it (docs/sidecar.md §3.3 and §3.7).
//!
//! [`bind`] checks the repository, registers it, clears a stale socket, binds
//! and sets the socket's mode, in that order, so that a refused start never
//! leaves a socket file behind. [`Sidecar::serve`] serves until the shutdown
//! future completes, lets in-flight calls finish, and removes the socket.

use std::fmt;
use std::future::Future;
use std::io;
use std::os::unix::fs::{DirBuilderExt, FileTypeExt, MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::Arc;

use atomic_repository::Repository;
use libatomic::daemon::services::{MutationImpl, QueryImpl};
use libatomic::daemon::state::DaemonState;
use libatomic::proto::daemon_service_server::DaemonServiceServer;
use libatomic::proto::repository_mutation_service_server::RepositoryMutationServiceServer;
use libatomic::proto::repository_query_service_server::RepositoryQueryServiceServer;
use libatomic::proto::sync_service_server::SyncServiceServer;
use libatomic::proto::view_service_server::ViewServiceServer;
use tokio::net::UnixListener;
use tokio_stream::wrappers::UnixListenerStream;
use tower::ServiceBuilder;

use crate::check::CheckLayer;
use crate::config::{ServeSettings, REPOSITORY_VAR, SOCKET_VAR};
use crate::daemon::HostDaemon;
use crate::log::LogLayer;
use crate::panic::CatchPanicLayer;
use crate::sync::HostSync;
use crate::view::HostView;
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
    socket: OwnSocket,
    state: Arc<DaemonState>,
    root: PathBuf,
}

/// The socket file a sidecar bound, told apart from any later file at the
/// same path by its device and inode. A sidecar that starts while an old one
/// is still stopping replaces the old one's socket, and the old one must not
/// then remove the new one's.
#[derive(Debug, Clone)]
pub struct OwnSocket {
    path: PathBuf,
    dev: u64,
    ino: u64,
}

impl OwnSocket {
    /// Where the socket is bound.
    pub fn path(&self) -> &Path {
        &self.path
    }

    /// Removes the socket file, if the file at the path is still this one.
    pub fn remove(&self) -> io::Result<()> {
        match std::fs::symlink_metadata(&self.path) {
            Ok(metadata) if metadata.dev() == self.dev && metadata.ino() == self.ino => {
                std::fs::remove_file(&self.path)
            }
            Ok(_) => Ok(()),
            Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
            Err(error) => Err(error),
        }
    }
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
    let (listener, socket) = bind_socket(&settings.socket).map_err(StartError::Socket)?;

    Ok(Sidecar {
        listener,
        socket,
        state,
        root,
    })
}

/// Binds a socket at `socket` that is mode [`SOCKET_MODE`] from the moment it
/// can be reached there.
///
/// Binding in place would leave the socket at the umask's mode, and taking
/// connections into its backlog, until it is chmodded. So the socket is bound
/// in a fresh directory beside `socket` that only this user can enter, given
/// its mode there, and renamed into place.
fn bind_socket(socket: &Path) -> io::Result<(UnixListener, OwnSocket)> {
    let parent = socket
        .parent()
        .filter(|parent| !parent.as_os_str().is_empty())
        .unwrap_or(Path::new("."));
    // In a container the sidecar is PID 1 on every start, so a directory left
    // by a crash has this name; clear it rather than refuse to start.
    let staging = parent.join(format!(".atomicd-{}", std::process::id()));
    let staged = staging.join("s");
    remove_if_present(std::fs::remove_file(&staged))?;
    remove_if_present(std::fs::remove_dir(&staging))?;
    std::fs::DirBuilder::new().mode(0o700).create(&staging)?;

    let bound = UnixListener::bind(&staged).and_then(|listener| {
        std::fs::set_permissions(&staged, std::fs::Permissions::from_mode(SOCKET_MODE))?;
        std::fs::rename(&staged, socket)?;
        Ok(listener)
    });
    let _ = std::fs::remove_file(&staged);
    let _ = std::fs::remove_dir(&staging);
    let listener = bound?;

    let metadata = match std::fs::symlink_metadata(socket) {
        Ok(metadata) => metadata,
        Err(error) => {
            let _ = std::fs::remove_file(socket);
            return Err(error);
        }
    };
    let own = OwnSocket {
        path: socket.to_path_buf(),
        dev: metadata.dev(),
        ino: metadata.ino(),
    };
    Ok((listener, own))
}

fn remove_if_present(result: io::Result<()>) -> io::Result<()> {
    match result {
        Err(error) if error.kind() != io::ErrorKind::NotFound => Err(error),
        _ => Ok(()),
    }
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
        self.socket.path()
    }

    /// The socket file this sidecar bound. [`Sidecar::serve`] removes it on
    /// shutdown; a caller that abandons `serve` can remove it with this.
    pub fn own_socket(&self) -> OwnSocket {
        self.socket.clone()
    }

    /// The canonical root of the repository served.
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// Serves until `shutdown` completes, then stops accepting, lets in-flight
    /// calls finish and removes the socket file.
    ///
    /// Only a peer running as `own_uid` is served (docs/sidecar.md §3.4). The
    /// program's edge passes the sidecar's own effective UID,
    /// [`crate::check::effective_uid`].
    pub async fn serve<F>(self, own_uid: u32, shutdown: F) -> Result<(), tonic::transport::Error>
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
        let view = ViewServiceServer::new(HostView::new(state.clone()))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let sync = SyncServiceServer::new(HostSync::new(state))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);

        let result = tonic::transport::Server::builder()
            // The log layer is outermost, so a refusal and a panic are both
            // logged as the code the caller got. The checks come before the
            // panic layer and the router, so a refused call reaches neither.
            .layer(
                ServiceBuilder::new()
                    .layer(LogLayer)
                    .layer(CheckLayer::new(own_uid))
                    .layer(CatchPanicLayer),
            )
            .add_service(daemon)
            .add_service(query)
            .add_service(mutation)
            .add_service(view)
            .add_service(sync)
            .serve_with_incoming_shutdown(UnixListenerStream::new(listener), shutdown)
            .await;

        if let Err(error) = socket.remove() {
            tracing::warn!(%error, "the socket file could not be removed");
        }
        result
    }
}
