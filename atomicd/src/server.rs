//! Binding the socket and serving it (docs/sidecar.md §3.3 and §3.7).
//!
//! [`bind`] inspects the working copy's path, clears a stale socket, binds and
//! sets the socket's mode, loads the identity and registers the repository,
//! in that order (§3.7, as §12.3 changes it). A working copy starts the
//! sidecar `READY`; nothing at the path, or an empty directory, starts it
//! `UNCONFIGURED`, after removing what an interrupted clone left. A refused
//! start never leaves a socket file behind: a refusal after the bind removes
//! the socket it bound. [`Sidecar::serve`] serves until the shutdown future
//! completes, cancels a clone in progress and waits for its cleanup, lets
//! in-flight calls finish, and removes the socket.

use std::fmt;
use std::future::Future;
use std::io;
use std::os::unix::fs::{DirBuilderExt, FileTypeExt, MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

use atomic_repository::Repository;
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
use crate::clone::{
    marker_path, read_marker, register, remove_leftovers, working_copy_root, Cancel, Cloner, Clones,
};
use crate::config::{ServeSettings, REPOSITORY_VAR, SOCKET_VAR};
use crate::daemon::HostDaemon;
use crate::host_clone::HostClone;
use crate::identity::{IdentityLoadError, SidecarIdentity};
use crate::log::LogLayer;
use crate::mutation::HostMutation;
use crate::panic::CatchPanicLayer;
use crate::phase::Setup;
use crate::query::HostQuery;
use crate::setup::proto::setup_service_server::SetupServiceServer;
use crate::setup::proto::{Failure, Phase, Reason, SetupState};
use crate::setup::{HostSetup, LISTING_TIMEOUT};
use crate::sync::HostSync;
use crate::view::HostView;
use crate::MAX_MESSAGE_BYTES;

/// The socket file's mode once bound: the sidecar's user and group only.
pub const SOCKET_MODE: u32 = 0o660;

/// The message `last_failure` carries after startup removed an interrupted
/// clone's leftovers.
pub const INTERRUPTED_AT_START: &str =
    "atomicd stopped during the last clone; what it made has been removed";

/// Why the sidecar would not start.
#[derive(Debug)]
pub enum StartError {
    /// `--repository`'s parent directory does not exist, or it has none.
    RepositoryParentMissing,
    /// `--repository` could not be read.
    RepositoryUnreadable(io::Error),
    /// `--repository` is not an absolute path.
    RepositoryRelative,
    /// `--repository` is neither nothing, an empty directory, nor the root
    /// of an Atomic working copy.
    NotARepositoryRoot(String),
    /// What an interrupted clone left at `--repository` could not be removed.
    Leftovers(io::Error),
    /// `--socket` names an existing file that is not a socket.
    SocketNotASocket,
    /// The socket could not be cleared, bound or given its mode.
    Socket(io::Error),
    /// The identity to sign records with could not be loaded (SD4).
    Identity(IdentityLoadError),
}

impl fmt::Display for StartError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let repository = format!("--repository ({REPOSITORY_VAR})");
        let socket = format!("--socket ({SOCKET_VAR})");
        match self {
            StartError::RepositoryParentMissing => write!(
                f,
                "{repository}'s parent directory does not exist; atomicd never creates it"
            ),
            StartError::RepositoryUnreadable(error) => {
                write!(f, "{repository} could not be read: {error}")
            }
            StartError::RepositoryRelative => write!(f, "{repository} must be an absolute path"),
            StartError::NotARepositoryRoot(why) => {
                write!(
                    f,
                    "{repository} is not the root of an Atomic working copy, \
                     an empty directory or nothing: {why}"
                )
            }
            StartError::Leftovers(error) => write!(
                f,
                "{repository}: what an interrupted clone left could not be removed: {error}"
            ),
            StartError::SocketNotASocket => write!(
                f,
                "{socket} names an existing file that is not a socket; atomicd leaves it alone"
            ),
            StartError::Socket(error) => write!(f, "{socket} could not be bound: {error}"),
            StartError::Identity(error) => write!(f, "{error}"),
        }
    }
}

impl std::error::Error for StartError {}

/// A sidecar whose socket is bound and whose working copy's path is
/// inspected, with its repository registered if there is one, but which is
/// not serving yet.
pub struct Sidecar {
    listener: UnixListener,
    socket: OwnSocket,
    state: Arc<DaemonState>,
    setup: Arc<Setup>,
    root: PathBuf,
    identity: Arc<SidecarIdentity>,
    listing_timeout: Duration,
    clone_timeout: Duration,
    cloner: Arc<dyn Cloner>,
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

/// Inspects `settings.repository`, binds `settings.socket`, loads
/// `settings.identity` and registers the repository if there is one, in the
/// order of docs/sidecar.md §3.7 as §12.3 changes it.
///
/// Call it inside a Tokio runtime. A refused repository or socket path is
/// refused before anything is done to the socket path, and a socket path that
/// names a file that is not a socket leaves that file alone. An identity that
/// cannot be loaded is refused after the bind, and the socket bound is
/// removed. The identity store is only read, never written.
///
/// The sidecar clones with [`HostClone`], as its identity (§12.5);
/// [`Sidecar::with_cloner`] replaces it.
pub fn bind(settings: &ServeSettings) -> Result<Sidecar, StartError> {
    let found = inspect(&settings.repository)?;

    clear_stale_socket(&settings.socket)?;
    let (listener, socket) = bind_socket(&settings.socket).map_err(StartError::Socket)?;

    let identity = match SidecarIdentity::load(settings.identity.as_deref()) {
        Ok(identity) => Arc::new(identity),
        Err(error) => {
            drop(listener);
            if let Err(error) = socket.remove() {
                tracing::warn!(%error, "the socket file could not be removed");
            }
            return Err(StartError::Identity(error));
        }
    };

    // Register before the socket accepts a call (SD3).
    let state = Arc::new(DaemonState::new());
    let (root, setup) = match found {
        Found::WorkingCopy(root) => {
            let repository = register(&state, root.clone());
            (root.clone(), Setup::ready(root, repository))
        }
        Found::Nothing { root, interrupted } => {
            let last_failure = interrupted.then(|| Failure {
                reason: Reason::Interrupted as i32,
                message: INTERRUPTED_AT_START.to_owned(),
            });
            (root.clone(), Setup::unconfigured(root, last_failure))
        }
    };

    let cloner: Arc<dyn Cloner> = Arc::new(HostClone::new(identity.clone()));
    Ok(Sidecar {
        listener,
        socket,
        state,
        setup: Arc::new(setup),
        root,
        identity,
        listing_timeout: LISTING_TIMEOUT,
        clone_timeout: settings.clone_timeout,
        cloner,
    })
}

/// What [`inspect`] found at the working copy's path.
#[derive(Debug)]
enum Found {
    /// The root of a working copy, canonical.
    WorkingCopy(PathBuf),
    /// Nothing, or an empty directory, at `root`: the canonical path a clone
    /// will make the working copy at. `interrupted` when an interrupted
    /// clone's leftovers were removed first.
    Nothing { root: PathBuf, interrupted: bool },
}

/// Inspects the working copy's path, as docs/sidecar.md §12.3's table says:
/// removes what an interrupted clone left there, then finds a working copy's
/// root, nothing, or an empty directory there, and refuses anything else.
fn inspect(repository: &Path) -> Result<Found, StartError> {
    if !repository.is_absolute() {
        return Err(StartError::RepositoryRelative);
    }
    let (Some(parent), Some(name)) = (repository.parent(), repository.file_name()) else {
        return Err(StartError::RepositoryParentMissing);
    };
    let parent = match parent.canonicalize() {
        Ok(parent) if parent.is_dir() => parent,
        Ok(_) => return Err(StartError::RepositoryParentMissing),
        Err(error) if error.kind() == io::ErrorKind::NotFound => {
            return Err(StartError::RepositoryParentMissing)
        }
        Err(error) => return Err(StartError::RepositoryUnreadable(error)),
    };
    let path = parent.join(name);

    // An interrupted clone: remove what it made, then the marker (§12.5).
    let mut interrupted = false;
    if let Some(marker) = marker_path(&path) {
        match std::fs::symlink_metadata(&marker) {
            Ok(_) => {
                let existed = read_marker(&marker).map_err(StartError::Leftovers)?;
                remove_leftovers(&path, existed).map_err(StartError::Leftovers)?;
                std::fs::remove_file(&marker).map_err(StartError::Leftovers)?;
                interrupted = true;
            }
            Err(error) if error.kind() == io::ErrorKind::NotFound => {}
            Err(error) => return Err(StartError::RepositoryUnreadable(error)),
        }
    }

    // A link is followed only to a working copy, as before. A clone through
    // one would write outside the configured path, and its marker would sit
    // beside the link's target rather than beside the path.
    let link = std::fs::symlink_metadata(&path).is_ok_and(|m| m.file_type().is_symlink());
    let refuse_link = || {
        StartError::NotARepositoryRoot(
            "it is a symbolic link to something other than a working copy; \
             name the directory itself"
                .to_owned(),
        )
    };

    let metadata = match std::fs::metadata(&path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == io::ErrorKind::NotFound => {
            if link {
                return Err(refuse_link());
            }
            refuse_inside_a_working_copy(&parent)?;
            return Ok(Found::Nothing {
                root: path,
                interrupted,
            });
        }
        Err(error) => return Err(StartError::RepositoryUnreadable(error)),
    };
    if !metadata.is_dir() {
        return Err(StartError::NotARepositoryRoot("it is a file".to_owned()));
    }
    let canonical = path
        .canonicalize()
        .map_err(StartError::RepositoryUnreadable)?;
    let empty = std::fs::read_dir(&canonical)
        .map_err(StartError::RepositoryUnreadable)?
        .next()
        .is_none();
    if empty {
        if link {
            return Err(refuse_link());
        }
        refuse_inside_a_working_copy(&canonical)?;
        return Ok(Found::Nothing {
            root: canonical,
            interrupted,
        });
    }
    let root = working_copy_root(&canonical).map_err(StartError::NotARepositoryRoot)?;
    Ok(Found::WorkingCopy(root))
}

/// Refuses a path inside a working copy: a clone there would make a working
/// copy inside another one.
fn refuse_inside_a_working_copy(path: &Path) -> Result<(), StartError> {
    match Repository::find_root(path) {
        Ok(_) => Err(StartError::NotARepositoryRoot(
            "it is inside a working copy, not its root".to_owned(),
        )),
        Err(_) => Ok(()),
    }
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

    /// The canonical path of the working copy served, whether or not it
    /// exists yet.
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// The phase the sidecar starts in.
    pub fn phase(&self) -> Phase {
        self.setup.phase()
    }

    /// The setup state the sidecar starts with, as GetSetupState reports it
    /// before `READY`.
    pub fn setup_state(&self) -> SetupState {
        self.setup.state()
    }

    /// Clones with `cloner` instead of [`HostClone`].
    pub fn with_cloner(mut self, cloner: Arc<dyn Cloner>) -> Self {
        self.cloner = cloner;
        self
    }

    /// Bounds each setup listing call at `timeout` instead of
    /// [`LISTING_TIMEOUT`] (docs/sidecar.md §12.4).
    pub fn with_listing_timeout(mut self, timeout: Duration) -> Self {
        self.listing_timeout = timeout;
        self
    }

    /// Serves until `shutdown` completes, then cancels a clone in progress,
    /// stops accepting, lets in-flight calls finish, waits for the clone's
    /// cleanup and removes the socket file.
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
            setup,
            root,
            identity,
            listing_timeout,
            clone_timeout,
            cloner,
        } = self;

        let (raise, cancel) = Cancel::new();
        let clones = Arc::new(Clones::new(
            setup.clone(),
            state.clone(),
            cloner,
            clone_timeout,
            cancel,
        ));
        let setup_service = SetupServiceServer::new(HostSetup::new(
            identity.clone(),
            setup.clone(),
            clones.clone(),
            listing_timeout,
        ))
        .max_decoding_message_size(MAX_MESSAGE_BYTES)
        .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let daemon = DaemonServiceServer::new(HostDaemon::new(state.clone(), root))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let query = RepositoryQueryServiceServer::new(HostQuery::new(state.clone()))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let mutation = RepositoryMutationServiceServer::new(HostMutation::new(
            state.clone(),
            identity.clone(),
        ))
        .max_decoding_message_size(MAX_MESSAGE_BYTES)
        .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let view = ViewServiceServer::new(HostView::new(state.clone()))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);
        let sync = SyncServiceServer::new(HostSync::new(state, identity))
            .max_decoding_message_size(MAX_MESSAGE_BYTES)
            .max_encoding_message_size(MAX_MESSAGE_BYTES);

        let result = tonic::transport::Server::builder()
            // The log layer is outermost, so a refusal and a panic are both
            // logged as the code the caller got. The checks come before the
            // panic layer and the router, so a refused call reaches neither.
            .layer(
                ServiceBuilder::new()
                    .layer(LogLayer)
                    .layer(CheckLayer::new(own_uid, setup))
                    .layer(CatchPanicLayer),
            )
            .add_service(daemon)
            .add_service(query)
            .add_service(mutation)
            .add_service(view)
            .add_service(sync)
            .add_service(setup_service)
            .serve_with_incoming_shutdown(UnixListenerStream::new(listener), async move {
                shutdown.await;
                // Cancel a clone in progress first: its cleanup then runs
                // while the calls in flight drain (§12.3, Shutdown).
                let _ = raise.send(true);
            })
            .await;
        // The server is gone, so no StartClone can start another clone; the
        // cancel signal reads as raised once its sender is dropped.
        clones.wait().await;

        if let Err(error) = socket.remove() {
            tracing::warn!(%error, "the socket file could not be removed");
        }
        result
    }
}
