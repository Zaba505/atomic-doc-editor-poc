//! The sidecar, served in-process on a socket in a temporary directory and
//! called with the generated clients from `libatomic::proto`
//! (docs/sidecar.md §3.8).
//!
//! `ATOMIC_CONFIG_DIR` is process-wide and libatomic reads it, so every test
//! that makes a repository sets it to its own temporary directory and runs
//! serialised, as Atomic's own tests do.

// tonic's Status is the error of every call; boxing it would only add noise.
#![allow(clippy::result_large_err)]

use std::collections::HashMap;
use std::ffi::OsString;
use std::os::unix::fs::{FileTypeExt, PermissionsExt};
use std::path::{Path, PathBuf};

use atomic_repository::Repository;
use atomicd::config::{self, ConfigError, ServeSettings, CONFIG_DIR_VAR};
use atomicd::daemon::OTHER_REPOSITORY_MESSAGE;
use atomicd::health::{connect, healthcheck, HEALTHCHECK_TIMEOUT};
use atomicd::panic::PANIC_MESSAGE;
use atomicd::server::{self, StartError, SOCKET_MODE};
use libatomic::proto::daemon_service_client::DaemonServiceClient;
use libatomic::proto::repository_query_service_client::RepositoryQueryServiceClient;
use libatomic::proto::view_service_client::ViewServiceClient;
use libatomic::proto::{
    HealthRequest, ListRepositoriesRequest, ListViewsRequest, RepositoryRef,
    ResolveRepositoryRequest, ServingStatus, StatusRequest,
};
use serial_test::serial;
use tempfile::TempDir;
use tokio::sync::oneshot;
use tokio::task::JoinHandle;
use tonic::transport::Channel;
use tonic::Code;

/// A temporary directory holding a fresh repository, a configuration
/// directory, and room for a socket.
struct Fixture {
    dir: TempDir,
    repository: PathBuf,
    socket: PathBuf,
}

impl Fixture {
    fn new() -> Self {
        let dir = TempDir::new().unwrap();
        let config_dir = dir.path().join("config");
        std::fs::create_dir(&config_dir).unwrap();
        std::env::set_var(CONFIG_DIR_VAR, &config_dir);

        let repository = dir.path().join("repo");
        init_repository(&repository);
        let repository = repository.canonicalize().unwrap();
        let socket = dir.path().join("atomicd.sock");
        Fixture {
            dir,
            repository,
            socket,
        }
    }

    fn settings(&self) -> ServeSettings {
        ServeSettings {
            socket: self.socket.clone(),
            repository: self.repository.clone(),
        }
    }

    fn settings_for(&self, repository: &Path) -> ServeSettings {
        ServeSettings {
            socket: self.socket.clone(),
            repository: repository.to_path_buf(),
        }
    }

    async fn start(&self) -> Running {
        Running::start(&self.settings()).await
    }
}

fn init_repository(path: &Path) {
    // Repository::init leaves the database open; drop it, because redb allows
    // one handle per database file.
    drop(Repository::init(path).unwrap());
}

/// A sidecar served on a task of the test's runtime.
struct Running {
    stop: oneshot::Sender<()>,
    task: JoinHandle<Result<(), tonic::transport::Error>>,
    channel: Channel,
}

impl Running {
    async fn start(settings: &ServeSettings) -> Running {
        let sidecar = server::bind(settings).unwrap();
        let (stop, stopped) = oneshot::channel::<()>();
        let task = tokio::spawn(sidecar.serve(async {
            let _ = stopped.await;
        }));
        let channel = connect(&settings.socket).await.unwrap();
        Running {
            stop,
            task,
            channel,
        }
    }

    fn daemon(&self) -> DaemonServiceClient<Channel> {
        DaemonServiceClient::new(self.channel.clone())
    }

    async fn resolve(&self, path: &Path) -> Result<RepositoryRef, tonic::Status> {
        let response = self
            .daemon()
            .resolve_repository(ResolveRepositoryRequest {
                path: path.to_string_lossy().into_owned(),
            })
            .await?;
        Ok(response.into_inner().repository.unwrap())
    }

    async fn stop(self) {
        drop(self.channel);
        self.stop.send(()).unwrap();
        self.task.await.unwrap().unwrap();
    }
}

fn root_id(root: &Path) -> Vec<u8> {
    blake3::hash(root.to_string_lossy().as_bytes())
        .as_bytes()
        .to_vec()
}

#[tokio::test]
#[serial]
async fn health_is_serving() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let response = running.daemon().health(HealthRequest {}).await.unwrap();
    assert_eq!(response.into_inner().status, ServingStatus::Serving as i32);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn resolve_repository_on_the_root_returns_the_registered_ref() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let reference = running.resolve(&fixture.repository).await.unwrap();
    assert_eq!(reference.authority, "local");
    assert_eq!(reference.repository_id, root_id(&fixture.repository));

    // The registry holds the one repository, registered before the first
    // call, and resolving it again does not add a second.
    let listed = running
        .daemon()
        .list_repositories(ListRepositoriesRequest {})
        .await
        .unwrap()
        .into_inner();
    assert_eq!(listed.repositories.len(), 1);

    running.stop().await;

    // The ID is a hash of the canonical root, so a restarted sidecar hands
    // out the same reference.
    let running = fixture.start().await;
    let again = running.resolve(&fixture.repository).await.unwrap();
    assert_eq!(again, reference);
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn resolve_repository_on_a_second_repository_is_permission_denied() {
    let fixture = Fixture::new();
    let second = fixture.dir.path().join("second");
    init_repository(&second);
    let running = fixture.start().await;

    let status = running.resolve(&second).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied);
    assert!(
        status.message().contains(OTHER_REPOSITORY_MESSAGE),
        "{}",
        status.message()
    );

    // DaemonImpl never saw it: the registry still holds one repository.
    let listed = running
        .daemon()
        .list_repositories(ListRepositoriesRequest {})
        .await
        .unwrap()
        .into_inner();
    assert_eq!(listed.repositories.len(), 1);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn resolve_repository_on_a_subdirectory_is_permission_denied() {
    let fixture = Fixture::new();
    let subdirectory = fixture.repository.join("docs");
    std::fs::create_dir(&subdirectory).unwrap();
    let running = fixture.start().await;

    let status = running.resolve(&subdirectory).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied);

    let listed = running
        .daemon()
        .list_repositories(ListRepositoriesRequest {})
        .await
        .unwrap()
        .into_inner();
    assert_eq!(listed.repositories.len(), 1);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn status_and_list_views_name_the_same_current_view() {
    let fixture = Fixture::new();
    let running = fixture.start().await;
    let reference = running.resolve(&fixture.repository).await.unwrap();

    let status = RepositoryQueryServiceClient::new(running.channel.clone())
        .status(StatusRequest {
            repository: Some(reference.clone()),
            options: None,
        })
        .await
        .unwrap()
        .into_inner();
    let views = ViewServiceClient::new(running.channel.clone())
        .list_views(ListViewsRequest {
            repository: Some(reference),
            include_details: false,
        })
        .await
        .unwrap()
        .into_inner();

    let current: Vec<_> = views.views.iter().filter(|view| view.current).collect();
    assert_eq!(current.len(), 1, "{views:?}");
    assert!(!status.view.is_empty());
    assert_eq!(current[0].name, status.view);

    running.stop().await;
}

/// B2 (docs/sidecar.md §7): ListViews without a repository panics the
/// handler. The panic layer answers INTERNAL, and the connection carries on.
/// SC2's wrappers change this expectation to INVALID_ARGUMENT.
#[tokio::test]
#[serial]
async fn list_views_without_a_repository_is_internal_and_the_channel_survives() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let status = ViewServiceClient::new(running.channel.clone())
        .list_views(ListViewsRequest {
            repository: None,
            include_details: false,
        })
        .await
        .unwrap_err();
    assert_eq!(status.code(), Code::Internal);
    assert_eq!(status.message(), PANIC_MESSAGE);

    let health = running.daemon().health(HealthRequest {}).await.unwrap();
    assert_eq!(health.into_inner().status, ServingStatus::Serving as i32);

    running.stop().await;
}

fn assert_no_socket(socket: &Path) {
    assert!(
        std::fs::symlink_metadata(socket).is_err(),
        "a socket file was left at {}",
        socket.display()
    );
}

fn serve_args(socket: &Path, repository: &str) -> Vec<OsString> {
    vec![
        "atomicd".into(),
        "serve".into(),
        "--socket".into(),
        socket.into(),
        "--repository".into(),
        repository.into(),
    ]
}

#[tokio::test]
#[serial]
async fn serve_refuses_an_unset_or_empty_config_dir() {
    let fixture = Fixture::new();
    let args = serve_args(&fixture.socket, fixture.repository.to_str().unwrap());
    let unset = HashMap::new();
    let empty = HashMap::from([(OsString::from(CONFIG_DIR_VAR), OsString::new())]);
    for env in [unset, empty] {
        let error = config::parse(args.clone(), &env).unwrap_err();
        assert!(matches!(error, ConfigError::ConfigDirUnset));
        assert!(error.to_string().contains(CONFIG_DIR_VAR), "{error}");
        assert_no_socket(&fixture.socket);
    }
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_relative_repository() {
    let fixture = Fixture::new();
    let env = HashMap::from([(OsString::from(CONFIG_DIR_VAR), OsString::from("/c"))]);
    let error = config::parse(serve_args(&fixture.socket, "repo"), &env).unwrap_err();
    assert!(matches!(error, ConfigError::RepositoryRelative));
    assert!(error.to_string().contains("--repository"), "{error}");

    // bind checks it too, for a caller that builds its own settings.
    let error = server::bind(&fixture.settings_for(Path::new("repo")))
        .err()
        .unwrap();
    assert!(matches!(error, StartError::RepositoryRelative));
    assert!(error.to_string().contains("--repository"), "{error}");
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_repository_that_does_not_exist() {
    let fixture = Fixture::new();
    let missing = fixture.dir.path().join("missing");
    let error = server::bind(&fixture.settings_for(&missing)).err().unwrap();
    assert!(matches!(error, StartError::RepositoryMissing));
    assert!(error.to_string().contains("--repository"), "{error}");
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_directory_that_is_not_a_working_copy() {
    let fixture = Fixture::new();
    let plain = fixture.dir.path().join("plain");
    std::fs::create_dir(&plain).unwrap();
    let error = server::bind(&fixture.settings_for(&plain)).err().unwrap();
    assert!(matches!(error, StartError::NotARepositoryRoot(_)));
    assert!(error.to_string().contains("--repository"), "{error}");
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_subdirectory_of_a_working_copy() {
    let fixture = Fixture::new();
    let subdirectory = fixture.repository.join("docs");
    std::fs::create_dir(&subdirectory).unwrap();
    let error = server::bind(&fixture.settings_for(&subdirectory))
        .err()
        .unwrap();
    assert!(matches!(error, StartError::NotARepositoryRoot(_)));
    assert!(error.to_string().contains("--repository"), "{error}");
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn a_stale_socket_is_replaced() {
    let fixture = Fixture::new();
    // A socket left behind by a sidecar that is gone.
    drop(std::os::unix::net::UnixListener::bind(&fixture.socket).unwrap());
    assert!(std::fs::symlink_metadata(&fixture.socket)
        .unwrap()
        .file_type()
        .is_socket());

    let running = fixture.start().await;
    let response = running.daemon().health(HealthRequest {}).await.unwrap();
    assert_eq!(response.into_inner().status, ServingStatus::Serving as i32);
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_file_that_is_not_a_socket_is_refused_and_left_alone() {
    let fixture = Fixture::new();
    std::fs::write(&fixture.socket, b"not a socket").unwrap();

    let error = server::bind(&fixture.settings()).err().unwrap();
    assert!(matches!(error, StartError::SocketNotASocket));
    assert!(error.to_string().contains("--socket"), "{error}");
    assert_eq!(std::fs::read(&fixture.socket).unwrap(), b"not a socket");
}

#[tokio::test]
#[serial]
async fn the_socket_is_mode_0660() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let mode = std::fs::metadata(&fixture.socket)
        .unwrap()
        .permissions()
        .mode();
    assert_eq!(mode & 0o777, SOCKET_MODE);
    assert_eq!(SOCKET_MODE, 0o660);

    // The socket was bound in a private directory and renamed into place;
    // that directory is gone.
    let leftovers: Vec<_> = std::fs::read_dir(fixture.dir.path())
        .unwrap()
        .map(|entry| entry.unwrap().file_name())
        .filter(|name| name.to_string_lossy().starts_with(".atomicd-"))
        .collect();
    assert!(leftovers.is_empty(), "{leftovers:?}");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn shutdown_removes_the_socket() {
    let fixture = Fixture::new();
    let running = fixture.start().await;
    assert!(fixture.socket.exists());

    running.stop().await;
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn healthcheck_passes_against_a_serving_sidecar() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    healthcheck(&fixture.socket, HEALTHCHECK_TIMEOUT)
        .await
        .unwrap();

    running.stop().await;
}

/// A sidecar that starts while an old one is still stopping replaces the old
/// one's socket. The old one, once it stops, leaves the new socket alone.
#[tokio::test]
#[serial]
async fn shutdown_leaves_a_newer_sidecars_socket_alone() {
    let fixture = Fixture::new();
    let old = fixture.start().await;
    let new = fixture.start().await;

    old.stop().await;
    assert!(
        fixture.socket.exists(),
        "the old sidecar removed the new socket"
    );
    healthcheck(&fixture.socket, HEALTHCHECK_TIMEOUT)
        .await
        .unwrap();

    new.stop().await;
    assert_no_socket(&fixture.socket);
}
