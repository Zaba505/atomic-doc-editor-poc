//! The sidecar, served in-process on a socket in a temporary directory and
//! called with the generated clients from `libatomic::proto`
//! (docs/sidecar.md §3.8).
//!
//! Every call to a method other than Health and GetCapabilities carries the
//! contract version header, as the check layer requires (docs/sidecar.md
//! §3.4); the tests of that layer add or omit metadata per call.
//!
//! `ATOMIC_CONFIG_DIR` is process-wide and libatomic reads it, so every test
//! that makes a repository sets it to its own temporary directory and runs
//! serialised, as Atomic's own tests do.

// tonic's Status is the error of every call; boxing it would only add noise.
#![allow(clippy::result_large_err)]

mod common;

use std::collections::HashMap;
use std::ffi::OsString;
use std::os::unix::fs::{FileTypeExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};

use atomic_canonical::did::did_for_public_key;
use atomic_core::change::signing::verify_change_signature;
use atomic_core::change::Change;
use atomic_identity::{Identity, IdentityStore, KeyPair};
use atomic_repository::{Repository, TrackingOptions};
use atomicd::check::{
    effective_uid, CONTRACT_VERSION, CONTRACT_VERSION_KEY, VERSION_MISMATCH_PREFIX,
};
use atomicd::config::{self, ConfigError, ServeSettings, CONFIG_DIR_VAR, DEFAULT_CLONE_TIMEOUT};
use atomicd::daemon::OTHER_REPOSITORY_MESSAGE;
use atomicd::health::{connect, healthcheck, HEALTHCHECK_TIMEOUT};
use atomicd::mutation::{AUTHOR_REFUSED, IDENTITY_REFUSED};
use atomicd::repository::REPOSITORY_REQUIRED;
use atomicd::server::{self, StartError, SOCKET_MODE};
use atomicd::sync::{
    ALL_REFUSED, AUTH_HEADERS_REFUSED, INSECURE_REFUSED, REMOTE_IS_URL_REFUSED, REMOTE_URL_REFUSED,
};
use data_encoding::BASE64URL_NOPAD;
use libatomic::daemon::services::MutationImpl;
use libatomic::daemon::state::DaemonState;
use libatomic::proto::daemon_service_client::DaemonServiceClient;
use libatomic::proto::maintenance_service_client::MaintenanceServiceClient;
use libatomic::proto::repository_mutation_service_client::RepositoryMutationServiceClient;
use libatomic::proto::repository_mutation_service_server::RepositoryMutationService;
use libatomic::proto::repository_query_service_client::RepositoryQueryServiceClient;
use libatomic::proto::sandbox_service_client::SandboxServiceClient;
use libatomic::proto::sync_service_client::SyncServiceClient;
use libatomic::proto::view_service_client::ViewServiceClient;
use libatomic::proto::{
    change_ref, expected_state, Author, ChangeIncludes, ChangeInfo, ChangeRef,
    CompactDatabaseRequest, ExpectedState, GetCapabilitiesRequest, GetChangeRequest, Hash,
    HealthRequest, ListRemotesRequest, ListViewsRequest, ManageRemotesRequest, OpenSandboxRequest,
    PullChangesRequest, PushChangesRequest, PushChangesResponse, RecordRequest, RepositoryRef,
    ResolveRepositoryRequest, ServingStatus, ShutdownRequest, StatusRequest,
};
use serial_test::serial;
use tempfile::TempDir;
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::oneshot;
use tokio::task::JoinHandle;
use tonic::metadata::MetadataValue;
use tonic::transport::Channel;
use tonic::{Code, Request};

use common::{add_identity, SIDECAR_IDENTITY};

/// A temporary directory holding a fresh repository, a configuration
/// directory whose identity store's default identity is
/// [`SIDECAR_IDENTITY`], and room for a socket.
struct Fixture {
    dir: TempDir,
    config_dir: PathBuf,
    repository: PathBuf,
    socket: PathBuf,
    /// The identity the sidecar signs with: the store's default.
    identity: Identity,
}

impl Fixture {
    fn new() -> Self {
        let dir = TempDir::new().unwrap();
        let config_dir = dir.path().join("config");
        std::fs::create_dir(&config_dir).unwrap();
        std::env::set_var(CONFIG_DIR_VAR, &config_dir);
        let identity = add_identity(&config_dir, SIDECAR_IDENTITY, true);

        let repository = dir.path().join("repo");
        init_repository(&repository);
        let repository = repository.canonicalize().unwrap();
        let socket = dir.path().join("atomicd.sock");
        Fixture {
            dir,
            config_dir,
            repository,
            socket,
            identity,
        }
    }

    fn settings(&self) -> ServeSettings {
        self.settings_for(&self.repository)
    }

    fn settings_for(&self, repository: &Path) -> ServeSettings {
        ServeSettings {
            socket: self.socket.clone(),
            repository: repository.to_path_buf(),
            identity: None,
            clone_timeout: DEFAULT_CLONE_TIMEOUT,
        }
    }

    /// Writes `content` to `name` in the working copy and tracks it, as
    /// `atomic add` would. Call it while no sidecar is serving.
    fn track(&self, name: &str, content: &str) {
        std::fs::write(self.repository.join(name), content).unwrap();
        let repo = Repository::open(&self.repository).unwrap();
        let working_copy = repo.require_working_copy_id().unwrap();
        repo.add(working_copy, name, TrackingOptions::default())
            .unwrap();
    }

    async fn start(&self) -> Running {
        Running::start(&self.settings()).await
    }

    /// Serves letting in only `own_uid`, as a sidecar running as that user
    /// would.
    async fn start_as(&self, own_uid: u32) -> Running {
        Running::start_as(&self.settings(), own_uid).await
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
        Running::start_as(settings, effective_uid()).await
    }

    async fn start_as(settings: &ServeSettings, own_uid: u32) -> Running {
        let sidecar = server::bind(settings).unwrap();
        let (stop, stopped) = oneshot::channel::<()>();
        let task = tokio::spawn(sidecar.serve(own_uid, async {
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
            .resolve_repository(versioned(ResolveRepositoryRequest {
                path: path.to_string_lossy().into_owned(),
            }))
            .await?;
        Ok(response.into_inner().repository.unwrap())
    }

    async fn assert_serving(&self) {
        let health = self.daemon().health(HealthRequest {}).await.unwrap();
        assert_eq!(health.into_inner().status, ServingStatus::Serving as i32);
    }

    async fn status(&self, request: Request<StatusRequest>) -> Result<(), tonic::Status> {
        RepositoryQueryServiceClient::new(self.channel.clone())
            .status(request)
            .await
            .map(|_| ())
    }

    async fn stop(self) {
        drop(self.channel);
        self.stop.send(()).unwrap();
        self.task.await.unwrap().unwrap();
    }
}

/// `message` with the contract version header the check layer requires.
fn versioned<T>(message: T) -> Request<T> {
    with_version(message, CONTRACT_VERSION)
}

/// `message` with `version` as its contract version header.
fn with_version<T>(message: T, version: &'static str) -> Request<T> {
    let mut request = Request::new(message);
    request
        .metadata_mut()
        .insert(CONTRACT_VERSION_KEY, MetadataValue::from_static(version));
    request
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

    // Resolving it again hands out the same reference.
    let again = running.resolve(&fixture.repository).await.unwrap();
    assert_eq!(again, reference);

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

    // That DaemonImpl never saw it, and the registry still holds one
    // repository, is a unit test of HostDaemon: ListRepositories is off the
    // allowlist.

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

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn status_and_list_views_name_the_same_current_view() {
    let fixture = Fixture::new();
    let running = fixture.start().await;
    let reference = running.resolve(&fixture.repository).await.unwrap();

    let status = RepositoryQueryServiceClient::new(running.channel.clone())
        .status(versioned(StatusRequest {
            repository: Some(reference.clone()),
            options: None,
        }))
        .await
        .unwrap()
        .into_inner();
    let views = ViewServiceClient::new(running.channel.clone())
        .list_views(versioned(ListViewsRequest {
            repository: Some(reference),
            include_details: false,
        }))
        .await
        .unwrap()
        .into_inner();

    let current: Vec<_> = views.views.iter().filter(|view| view.current).collect();
    assert_eq!(current.len(), 1, "{views:?}");
    assert!(!status.view.is_empty());
    assert_eq!(current[0].name, status.view);

    running.stop().await;
}

/// B2 (docs/sidecar.md §7): ListViews, ListRemotes and GetChange without a
/// repository would panic the handler. HostView, HostSync and HostQuery refuse
/// them first with
/// INVALID_ARGUMENT, and the connection carries on. The panic layer still
/// catches any other panic; its own test is in `src/panic.rs`.
#[tokio::test]
#[serial]
async fn a_request_without_a_repository_is_invalid_argument_and_the_channel_survives() {
    let fixture = Fixture::new();
    let running = fixture.start().await;
    let required = format!("atomic:INVALID_ARGUMENT: {REPOSITORY_REQUIRED}");

    let status = ViewServiceClient::new(running.channel.clone())
        .list_views(versioned(ListViewsRequest {
            repository: None,
            include_details: false,
        }))
        .await
        .unwrap_err();
    assert_eq!(status.code(), Code::InvalidArgument);
    assert_eq!(status.message(), required);

    let status = SyncServiceClient::new(running.channel.clone())
        .list_remotes(versioned(ListRemotesRequest { repository: None }))
        .await
        .unwrap_err();
    assert_eq!(status.code(), Code::InvalidArgument);
    assert_eq!(status.message(), required);

    let status = RepositoryQueryServiceClient::new(running.channel.clone())
        .get_change(versioned(GetChangeRequest::default()))
        .await
        .unwrap_err();
    assert_eq!(status.code(), Code::InvalidArgument);
    assert_eq!(status.message(), required);

    running.assert_serving().await;
    running.stop().await;
}

/// A status request for the served repository.
async fn status_request(running: &Running, fixture: &Fixture) -> StatusRequest {
    StatusRequest {
        repository: Some(running.resolve(&fixture.repository).await.unwrap()),
        options: None,
    }
}

#[tokio::test]
#[serial]
async fn a_caller_with_the_sidecars_uid_is_served() {
    let fixture = Fixture::new();
    let running = fixture.start_as(effective_uid()).await;

    running.assert_serving().await;
    let request = status_request(&running, &fixture).await;
    running.status(versioned(request)).await.unwrap();

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_caller_with_another_uid_is_permission_denied() {
    let fixture = Fixture::new();
    // A sidecar running as another user: this test's process is then the
    // other user, as far as the sidecar can tell.
    let running = fixture.start_as(effective_uid().wrapping_add(1)).await;

    let status = running.daemon().health(HealthRequest {}).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied);

    let status = running.resolve(&fixture.repository).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_method_off_the_allowlist_is_permission_denied() {
    let fixture = Fixture::new();
    let running = fixture.start().await;
    let reference = running.resolve(&fixture.repository).await.unwrap();
    let channel = running.channel.clone();

    // Each call carries the version header and a repository, so the only
    // thing wrong with it is its method.
    let shutdown = DaemonServiceClient::new(channel.clone())
        .shutdown(versioned(ShutdownRequest::default()))
        .await
        .unwrap_err();
    let compact = MaintenanceServiceClient::new(channel.clone())
        .compact_database(versioned(CompactDatabaseRequest {
            repository: Some(reference.clone()),
            ..Default::default()
        }))
        .await
        .unwrap_err();
    let manage = SyncServiceClient::new(channel.clone())
        .manage_remotes(versioned(ManageRemotesRequest {
            repository: Some(reference.clone()),
            ..Default::default()
        }))
        .await
        .unwrap_err();
    let pull = SyncServiceClient::new(channel.clone())
        .pull_changes(versioned(PullChangesRequest {
            repository: Some(reference.clone()),
            ..Default::default()
        }))
        .await
        .unwrap_err();
    let sandbox = SandboxServiceClient::new(channel.clone())
        .open_sandbox(versioned(OpenSandboxRequest {
            repository: Some(reference.clone()),
            ..Default::default()
        }))
        .await
        .unwrap_err();
    for (method, status) in [
        ("Shutdown", shutdown),
        ("CompactDatabase", compact),
        ("ManageRemotes", manage),
        ("PullChanges", pull),
        ("OpenSandbox", sandbox),
    ] {
        assert_eq!(
            status.code(),
            Code::PermissionDenied,
            "{method}: {status:?}"
        );
    }

    // The denied Shutdown never reached DaemonImpl: the sidecar still serves.
    running.assert_serving().await;
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn status_without_the_contract_version_is_failed_precondition() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let request = status_request(&running, &fixture).await;
    let status = running.status(Request::new(request)).await.unwrap_err();
    assert_eq!(status.code(), Code::FailedPrecondition);
    assert!(
        status.message().starts_with(VERSION_MISMATCH_PREFIX),
        "{}",
        status.message()
    );

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn status_with_contract_version_1_is_failed_precondition() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let request = status_request(&running, &fixture).await;
    let status = running
        .status(with_version(request, "1"))
        .await
        .unwrap_err();
    assert_eq!(status.code(), Code::FailedPrecondition);
    assert!(
        status.message().starts_with(VERSION_MISMATCH_PREFIX),
        "{}",
        status.message()
    );

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn status_with_contract_version_2_is_served() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let request = status_request(&running, &fixture).await;
    running.status(with_version(request, "2")).await.unwrap();

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn health_and_get_capabilities_need_no_contract_version() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    // Request::new adds no metadata.
    let health = running
        .daemon()
        .health(Request::new(HealthRequest {}))
        .await
        .unwrap();
    assert_eq!(health.into_inner().status, ServingStatus::Serving as i32);
    running
        .daemon()
        .get_capabilities(Request::new(GetCapabilitiesRequest {}))
        .await
        .unwrap();

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn an_authorization_header_is_permission_denied() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let mut request = versioned(status_request(&running, &fixture).await);
    request.metadata_mut().insert(
        "authorization",
        MetadataValue::from_static("Bearer not-for-the-sidecar"),
    );
    let status = running.status(request).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_sandbox_token_is_permission_denied() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let mut request = versioned(status_request(&running, &fixture).await);
    request.metadata_mut().insert_bin(
        "x-atomic-sandbox-token-bin",
        MetadataValue::from_bytes(b"not-for-the-sidecar"),
    );
    let status = running.status(request).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied);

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
async fn serve_refuses_a_repository_whose_parent_does_not_exist() {
    let fixture = Fixture::new();
    let missing = fixture.dir.path().join("missing").join("repo");
    let error = server::bind(&fixture.settings_for(&missing)).err().unwrap();
    assert!(matches!(error, StartError::RepositoryParentMissing));
    assert!(error.to_string().contains("--repository"), "{error}");
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_directory_that_is_not_a_working_copy() {
    let fixture = Fixture::new();
    let plain = fixture.dir.path().join("plain");
    std::fs::create_dir(&plain).unwrap();
    // Not empty: an empty directory starts the sidecar UNCONFIGURED.
    std::fs::write(plain.join("notes.txt"), "hello\n").unwrap();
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
    running.assert_serving().await;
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

// Records (docs/sidecar.md §3.5, SD5): HostMutation signs every change with
// the sidecar's identity, and refuses a caller-chosen author.

fn mutation(running: &Running) -> RepositoryMutationServiceClient<Channel> {
    RepositoryMutationServiceClient::new(running.channel.clone())
}

fn record_request(repository: &RepositoryRef) -> RecordRequest {
    RecordRequest {
        repository: Some(repository.clone()),
        message: "a change".into(),
        ..Default::default()
    }
}

async fn record(running: &Running, request: RecordRequest) -> Result<ChangeInfo, tonic::Status> {
    let response = mutation(running).record(versioned(request)).await?;
    Ok(response.into_inner().change.unwrap())
}

/// The view's merkle root, as Status reports it: what the editor reads to
/// fence its next Record (SD15).
async fn view_merkle(running: &Running, repository: &RepositoryRef) -> Option<Hash> {
    RepositoryQueryServiceClient::new(running.channel.clone())
        .status(versioned(StatusRequest {
            repository: Some(repository.clone()),
            options: None,
        }))
        .await
        .unwrap()
        .into_inner()
        .view_merkle
}

fn fence(merkle_root: Hash) -> ExpectedState {
    ExpectedState {
        kind: Some(expected_state::Kind::MerkleRoot(merkle_root)),
    }
}

#[tokio::test]
#[serial]
async fn a_record_is_signed_by_the_sidecars_identity() {
    let fixture = Fixture::new();
    fixture.track("notes.txt", "hello\n");
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    let change = record(&running, record_request(&repository)).await.unwrap();
    assert!(change.has_signature, "{change:?}");
    let authors: Vec<_> = change.authors.iter().map(|a| a.name.as_str()).collect();
    assert_eq!(authors, [SIDECAR_IDENTITY]);

    let response = RepositoryQueryServiceClient::new(running.channel.clone())
        .get_change(versioned(GetChangeRequest {
            repository: Some(repository),
            r#ref: Some(ChangeRef {
                kind: Some(change_ref::Kind::Hash(change.hash.clone().unwrap())),
            }),
            // GetChange in libatomic 0.22.1 leaves `signatures` empty whatever
            // `includes.signatures` says (docs/sidecar.md W16), so the
            // signature is read from the change itself, which `metadata`
            // returns as `change_bundle`.
            includes: Some(ChangeIncludes {
                signatures: true,
                metadata: true,
                ..Default::default()
            }),
            ..Default::default()
        }))
        .await
        .unwrap()
        .into_inner();
    let info = response.change.unwrap();
    assert!(info.has_signature);
    let authors: Vec<_> = info.authors.iter().map(|a| a.name.as_str()).collect();
    assert_eq!(authors, [SIDECAR_IDENTITY]);

    let bundle = response.change_bundle.unwrap();
    assert_eq!(bundle.schema, "atomic.change.v3");
    let (stored, content_hash) = Change::deserialize(&mut bundle.payload.as_slice()).unwrap();
    let signature = stored.signature.unwrap();
    assert_eq!(
        signature.signer_did,
        did_for_public_key(&fixture.identity.public_key)
    );
    // Signed by the sidecar identity's key, not merely labelled with its DID.
    verify_change_signature(
        &signature,
        fixture.identity.public_key.as_bytes(),
        &content_hash,
    )
    .unwrap();

    running.stop().await;
}

/// B1 (docs/sidecar.md §7): libatomic's own Record handler records the same
/// kind of edit unsigned. If upstream starts signing, this test fails, and
/// HostMutation's copy of the handler may no longer be needed.
#[tokio::test]
#[serial]
async fn libatomics_own_record_handler_does_not_sign() {
    let fixture = Fixture::new();
    fixture.track("notes.txt", "hello\n");
    let state = std::sync::Arc::new(DaemonState::new());
    let repository = state.register(fixture.repository.clone()).repository_ref();
    let upstream = MutationImpl { state };

    let change = upstream
        .record(Request::new(record_request(&repository)))
        .await
        .unwrap()
        .into_inner()
        .change
        .unwrap();
    assert!(!change.has_signature, "B1 is fixed upstream: {change:?}");
    let authors: Vec<_> = change.authors.iter().map(|a| a.name.as_str()).collect();
    assert_eq!(authors, [SIDECAR_IDENTITY]);
}

/// W15, SD15: a Record fenced on the view's current merkle root records.
#[tokio::test]
#[serial]
async fn a_record_fenced_on_the_current_view_merkle_records() {
    let fixture = Fixture::new();
    fixture.track("notes.txt", "hello\n");
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();
    record(&running, record_request(&repository)).await.unwrap();

    std::fs::write(fixture.repository.join("notes.txt"), "hello again\n").unwrap();
    let current = view_merkle(&running, &repository).await.unwrap();
    let request = RecordRequest {
        expected: Some(fence(current.clone())),
        ..record_request(&repository)
    };
    let change = record(&running, request).await.unwrap();
    assert!(change.has_signature);
    assert_ne!(view_merkle(&running, &repository).await.unwrap(), current);

    running.stop().await;
}

/// W15, SD15: a Record fenced on a view merkle root that is no longer
/// current is VIEW_STALE, and records nothing.
#[tokio::test]
#[serial]
async fn a_record_fenced_on_a_stale_view_merkle_is_view_stale_and_records_nothing() {
    let fixture = Fixture::new();
    fixture.track("notes.txt", "hello\n");
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();
    record(&running, record_request(&repository)).await.unwrap();
    let stale = view_merkle(&running, &repository).await.unwrap();
    std::fs::write(fixture.repository.join("notes.txt"), "second\n").unwrap();
    record(&running, record_request(&repository)).await.unwrap();
    let current = view_merkle(&running, &repository).await.unwrap();
    assert_ne!(stale, current);

    std::fs::write(fixture.repository.join("notes.txt"), "third\n").unwrap();
    let request = RecordRequest {
        expected: Some(fence(stale)),
        ..record_request(&repository)
    };
    let status = record(&running, request).await.unwrap_err();
    assert_eq!(status.code(), Code::FailedPrecondition);
    assert!(
        status.message().starts_with("atomic:VIEW_STALE:"),
        "{}",
        status.message()
    );
    assert_eq!(view_merkle(&running, &repository).await.unwrap(), current);

    running.stop().await;
}

fn assert_refused(status: tonic::Status, text: &str) {
    assert_eq!(status.code(), Code::PermissionDenied);
    assert!(status.message().contains(text), "{}", status.message());
}

#[tokio::test]
#[serial]
async fn a_record_that_sets_an_author_is_permission_denied() {
    let fixture = Fixture::new();
    fixture.track("notes.txt", "hello\n");
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();
    let before = view_merkle(&running, &repository).await;

    // Even an author naming the sidecar's own identity: authorship is never
    // the caller's to set.
    let request = RecordRequest {
        author: Some(Author {
            name: SIDECAR_IDENTITY.into(),
            email: None,
        }),
        ..record_request(&repository)
    };
    assert_refused(record(&running, request).await.unwrap_err(), AUTHOR_REFUSED);
    assert_eq!(view_merkle(&running, &repository).await, before);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_record_that_names_another_identity_is_permission_denied() {
    let fixture = Fixture::new();
    // An identity the store holds, with a secret key: the sidecar still
    // refuses to record as it.
    add_identity(&fixture.config_dir, "someone-else", false);
    fixture.track("notes.txt", "hello\n");
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();
    let before = view_merkle(&running, &repository).await;

    let request = RecordRequest {
        identity_name: Some("someone-else".into()),
        ..record_request(&repository)
    };
    assert_refused(
        record(&running, request).await.unwrap_err(),
        IDENTITY_REFUSED,
    );
    assert_eq!(view_merkle(&running, &repository).await, before);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_record_that_names_the_sidecars_identity_records_as_it() {
    let fixture = Fixture::new();
    fixture.track("notes.txt", "hello\n");
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    let request = RecordRequest {
        identity_name: Some(SIDECAR_IDENTITY.into()),
        ..record_request(&repository)
    };
    let change = record(&running, request).await.unwrap();
    assert!(change.has_signature);
    let authors: Vec<_> = change.authors.iter().map(|a| a.name.as_str()).collect();
    assert_eq!(authors, [SIDECAR_IDENTITY]);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn identity_names_an_identity_other_than_the_default() {
    let fixture = Fixture::new();
    add_identity(&fixture.config_dir, "agent", false);
    fixture.track("notes.txt", "hello\n");
    let settings = ServeSettings {
        identity: Some("agent".into()),
        ..fixture.settings()
    };
    let running = Running::start(&settings).await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    let change = record(&running, record_request(&repository)).await.unwrap();
    assert!(change.has_signature);
    let authors: Vec<_> = change.authors.iter().map(|a| a.name.as_str()).collect();
    assert_eq!(authors, ["agent"]);

    // The store's default is now "another identity" to this sidecar.
    let request = RecordRequest {
        identity_name: Some(SIDECAR_IDENTITY.into()),
        ..record_request(&repository)
    };
    assert_refused(
        record(&running, request).await.unwrap_err(),
        IDENTITY_REFUSED,
    );

    running.stop().await;
}

// Startup refusals for the identity (SD4, §3.7). Each one comes after the bind,
// and removes the socket it bound. The binary's exit codes for them are in
// tests/binary.rs.

fn assert_identity_refused(fixture: &Fixture, settings: &ServeSettings, names: &str) {
    let error = server::bind(settings).err().unwrap();
    assert!(matches!(error, StartError::Identity(_)), "{error}");
    assert!(error.to_string().contains(names), "{error}");
    assert_no_socket(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn serve_refuses_an_identity_store_that_does_not_exist() {
    let fixture = Fixture::new();
    std::fs::remove_dir_all(fixture.config_dir.join("identities")).unwrap();
    assert_identity_refused(&fixture, &fixture.settings(), "the default identity");
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_named_identity_that_does_not_exist() {
    let fixture = Fixture::new();
    let settings = ServeSettings {
        identity: Some("ghost".into()),
        ..fixture.settings()
    };
    assert_identity_refused(&fixture, &settings, "'ghost'");
}

#[tokio::test]
#[serial]
async fn serve_refuses_a_store_without_a_default_identity() {
    let fixture = Fixture::new();
    let mut store = IdentityStore::open(&fixture.config_dir.join("identities")).unwrap();
    store.clear_default().unwrap();
    assert_identity_refused(&fixture, &fixture.settings(), "no default identity");
}

#[tokio::test]
#[serial]
async fn serve_refuses_an_identity_without_a_secret_key() {
    let fixture = Fixture::new();
    let store = IdentityStore::open(&fixture.config_dir.join("identities")).unwrap();
    let keypair = KeyPair::generate();
    let public_only = Identity::new("public-only", &keypair);
    store.save(&public_only).unwrap();
    let settings = ServeSettings {
        identity: Some("public-only".into()),
        ..fixture.settings()
    };
    assert_identity_refused(&fixture, &settings, "'public-only'");
}

// Push (SD6, §3.6, §3.8): HostSync resolves the remote and the credentials
// itself, as its own identity, and refuses any the caller brings. The remote
// is a stub on 127.0.0.1 that answers every request 401; nothing here
// contacts atomic.storage.

/// An HTTP server on 127.0.0.1, on an ephemeral port, that records each
/// request's `Authorization` header and answers 401.
struct Stub {
    port: u16,
    authorizations: Arc<Mutex<Vec<Option<String>>>>,
    task: JoinHandle<()>,
}

impl Stub {
    async fn start() -> Stub {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let authorizations = Arc::new(Mutex::new(Vec::new()));
        let recorded = authorizations.clone();
        let task = tokio::spawn(async move {
            while let Ok((stream, _)) = listener.accept().await {
                let recorded = recorded.clone();
                tokio::spawn(async move {
                    let _ = answer_unauthorized(stream, &recorded).await;
                });
            }
        });
        Stub {
            port,
            authorizations,
            task,
        }
    }

    /// A remote URL on this stub. Plain HTTP, so `insecure` isn't needed.
    fn url(&self) -> String {
        format!(
            "http://127.0.0.1:{}/workspaces/w/projects/p/code",
            self.port
        )
    }

    /// The `Authorization` header of each request received so far, in order.
    fn authorizations(&self) -> Vec<Option<String>> {
        self.authorizations.lock().unwrap().clone()
    }
}

impl Drop for Stub {
    fn drop(&mut self) {
        self.task.abort();
    }
}

/// Reads one HTTP/1.1 request from `stream`, records its `Authorization`
/// header, and answers 401 and closes.
async fn answer_unauthorized(
    mut stream: TcpStream,
    recorded: &Mutex<Vec<Option<String>>>,
) -> std::io::Result<()> {
    let (read, mut write) = stream.split();
    let mut read = BufReader::new(read);
    let mut line = String::new();
    if read.read_line(&mut line).await? == 0 {
        return Ok(());
    }
    let mut authorization = None;
    let mut length = 0;
    let mut chunked = false;
    loop {
        line.clear();
        if read.read_line(&mut line).await? == 0 {
            break;
        }
        let header = line.trim_end();
        if header.is_empty() {
            break;
        }
        if let Some((name, value)) = header.split_once(':') {
            let value = value.trim();
            if name.eq_ignore_ascii_case("authorization") {
                authorization = Some(value.to_owned());
            } else if name.eq_ignore_ascii_case("content-length") {
                length = value.parse().unwrap();
            } else if name.eq_ignore_ascii_case("transfer-encoding") {
                chunked = value.eq_ignore_ascii_case("chunked");
            }
        }
    }
    recorded.lock().unwrap().push(authorization);
    // Read the whole body before answering: closing with unread data would
    // reset the connection, and the client would see that instead of the 401.
    if chunked {
        loop {
            line.clear();
            read.read_line(&mut line).await?;
            let size = line.trim_end().split(';').next().unwrap_or_default();
            let size = usize::from_str_radix(size, 16).unwrap();
            if size == 0 {
                // The trailer section, ending at a blank line.
                loop {
                    line.clear();
                    if read.read_line(&mut line).await? == 0 || line.trim_end().is_empty() {
                        break;
                    }
                }
                break;
            }
            let mut chunk = vec![0; size + 2];
            read.read_exact(&mut chunk).await?;
        }
    } else {
        let mut body = vec![0; length];
        read.read_exact(&mut body).await?;
    }
    write
        .write_all(b"HTTP/1.1 401 Unauthorized\r\ncontent-length: 0\r\nconnection: close\r\n\r\n")
        .await?;
    write.shutdown().await
}

impl Fixture {
    /// Configures a remote named `name` at `url`; with `default`, it becomes
    /// the repository's default remote. Call it while no sidecar is serving.
    fn add_remote(&self, name: &str, url: &str, default: bool) {
        let repo = Repository::open(&self.repository).unwrap();
        if default {
            repo.add_remote_default(name, url).unwrap();
        } else {
            repo.add_remote(name, url).unwrap();
        }
    }
}

fn push_request(repository: &RepositoryRef) -> PushChangesRequest {
    PushChangesRequest {
        repository: Some(repository.clone()),
        ..Default::default()
    }
}

async fn push(
    running: &Running,
    request: PushChangesRequest,
) -> Result<PushChangesResponse, tonic::Status> {
    SyncServiceClient::new(running.channel.clone())
        .push_changes(versioned(request))
        .await
        .map(|response| response.into_inner())
}

/// The bearer token of an `Authorization` header.
fn bearer(authorization: &Option<String>) -> &str {
    authorization
        .as_deref()
        .and_then(|value| value.strip_prefix("Bearer "))
        .unwrap_or_else(|| panic!("not a bearer token: {authorization:?}"))
}

#[tokio::test]
#[serial]
async fn a_push_sends_a_token_signed_by_the_sidecars_identity() {
    let fixture = Fixture::new();
    let stub = Stub::start().await;
    fixture.add_remote("origin", &stub.url(), false);
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    let status = push(&running, push_request(&repository)).await.unwrap_err();

    // The stub's 401, reported in libatomic's REMOTE format (§4.4).
    let json = status
        .message()
        .strip_prefix("atomic:REMOTE: ")
        .unwrap_or_else(|| panic!("{}", status.message()));
    let remote: serde_json::Value = serde_json::from_str(json).unwrap();
    assert_eq!(remote["variant"], "authentication_failed", "{remote}");
    assert_eq!(remote["url"], stub.url().as_str(), "{remote}");

    let authorizations = stub.authorizations();
    assert!(!authorizations.is_empty());
    for authorization in &authorizations {
        let token = bearer(authorization);
        let segments: Vec<&str> = token.split('.').collect();
        assert_eq!(segments.len(), 3, "{token}");
        let header: serde_json::Value =
            serde_json::from_slice(&BASE64URL_NOPAD.decode(segments[0].as_bytes()).unwrap())
                .unwrap();
        assert_eq!(header["alg"], "EdDSA", "{header}");
        let signature: [u8; 64] = BASE64URL_NOPAD
            .decode(segments[2].as_bytes())
            .unwrap()
            .try_into()
            .unwrap();
        let signed = format!("{}.{}", segments[0], segments[1]);
        fixture
            .identity
            .public_key
            .verify(signed.as_bytes(), &signature)
            .unwrap();

        // The credentials stay inside the sidecar.
        assert!(!status.message().contains(token), "{}", status.message());
        assert!(
            !status.message().contains(segments[2]),
            "{}",
            status.message()
        );
    }
    assert!(!status.message().contains("Bearer"), "{}", status.message());
    // Nor anywhere else in the status: its details or its metadata.
    let details = String::from_utf8_lossy(status.details()).into_owned();
    let metadata = format!("{:?}", status.metadata());
    for authorization in &authorizations {
        let token = bearer(authorization);
        assert!(!details.contains(token), "{details}");
        assert!(!metadata.contains(token), "{metadata}");
    }
    assert!(!details.contains("Bearer"), "{details}");
    assert!(!metadata.contains("Bearer"), "{metadata}");

    running.stop().await;
}

/// The sidecar passes its own identity explicitly, so a push signs as the
/// identity `--identity` names, never the store's default.
#[tokio::test]
#[serial]
async fn a_push_signs_as_the_identity_the_sidecar_was_started_with() {
    let fixture = Fixture::new();
    let agent = add_identity(&fixture.config_dir, "agent", false);
    let stub = Stub::start().await;
    fixture.add_remote("origin", &stub.url(), false);
    let settings = ServeSettings {
        identity: Some("agent".into()),
        ..fixture.settings()
    };
    let running = Running::start(&settings).await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    push(&running, push_request(&repository)).await.unwrap_err();

    let authorizations = stub.authorizations();
    assert!(!authorizations.is_empty());
    for authorization in &authorizations {
        let segments: Vec<&str> = bearer(authorization).split('.').collect();
        let signature: [u8; 64] = BASE64URL_NOPAD
            .decode(segments[2].as_bytes())
            .unwrap()
            .try_into()
            .unwrap();
        let signed = format!("{}.{}", segments[0], segments[1]);
        agent
            .public_key
            .verify(signed.as_bytes(), &signature)
            .unwrap();
        assert!(fixture
            .identity
            .public_key
            .verify(signed.as_bytes(), &signature)
            .is_err());
    }

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_push_goes_to_the_named_remote_else_the_default_remote() {
    let fixture = Fixture::new();
    let origin = Stub::start().await;
    let primary = Stub::start().await;
    fixture.add_remote("origin", &origin.url(), false);
    fixture.add_remote("primary", &primary.url(), true);
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    // No name: the repository's default remote, which isn't origin here.
    push(&running, push_request(&repository)).await.unwrap_err();
    assert!(!primary.authorizations().is_empty());
    assert!(origin.authorizations().is_empty());

    let seen = primary.authorizations().len();
    let request = PushChangesRequest {
        remote: "origin".into(),
        ..push_request(&repository)
    };
    push(&running, request).await.unwrap_err();
    assert!(!origin.authorizations().is_empty());
    assert_eq!(primary.authorizations().len(), seen);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_push_to_a_remote_that_is_not_configured_is_not_found() {
    let fixture = Fixture::new();
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    // No name and no remotes at all: origin.
    let status = push(&running, push_request(&repository)).await.unwrap_err();
    assert_eq!(status.code(), Code::NotFound);
    assert_eq!(
        status.message(),
        "atomic:NOT_FOUND: remote 'origin' not found"
    );

    let request = PushChangesRequest {
        remote: "ghost".into(),
        ..push_request(&repository)
    };
    let status = push(&running, request).await.unwrap_err();
    assert_eq!(status.code(), Code::NotFound);
    assert_eq!(
        status.message(),
        "atomic:NOT_FOUND: remote 'ghost' not found"
    );

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_push_that_brings_credentials_or_a_target_is_permission_denied_offline() {
    let fixture = Fixture::new();
    let stub = Stub::start().await;
    fixture.add_remote("origin", &stub.url(), false);
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    let cases = [
        (
            PushChangesRequest {
                auth_headers: HashMap::from([("Authorization".into(), "Bearer x".into())]),
                ..push_request(&repository)
            },
            AUTH_HEADERS_REFUSED,
        ),
        (
            PushChangesRequest {
                remote_url: Some(stub.url()),
                ..push_request(&repository)
            },
            REMOTE_URL_REFUSED,
        ),
        (
            PushChangesRequest {
                remote: stub.url(),
                ..push_request(&repository)
            },
            REMOTE_IS_URL_REFUSED,
        ),
        (
            PushChangesRequest {
                insecure: true,
                ..push_request(&repository)
            },
            INSECURE_REFUSED,
        ),
        (
            PushChangesRequest {
                all: true,
                ..push_request(&repository)
            },
            ALL_REFUSED,
        ),
    ];
    for (request, refused) in cases {
        assert_refused(push(&running, request).await.unwrap_err(), refused);
    }
    assert!(
        stub.authorizations().is_empty(),
        "{:?}",
        stub.authorizations()
    );

    // Naming the sidecar's own identity is not a refusal: the push goes out.
    let request = PushChangesRequest {
        identity: Some(SIDECAR_IDENTITY.into()),
        ..push_request(&repository)
    };
    let status = push(&running, request).await.unwrap_err();
    assert!(
        status.message().starts_with("atomic:REMOTE: "),
        "{}",
        status.message()
    );
    assert!(!stub.authorizations().is_empty());

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_push_as_an_identity_without_a_secret_key_is_unauthenticated_offline() {
    let fixture = Fixture::new();
    let stub = Stub::start().await;
    fixture.add_remote("origin", &stub.url(), false);
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    // The sidecar refuses to start without a secret key, so take it away
    // after the start: the store now holds the identity public-only.
    let mut store = IdentityStore::open(&fixture.config_dir.join("identities")).unwrap();
    store.delete(&fixture.identity.id).unwrap();
    store.save(&fixture.identity).unwrap();

    let status = push(&running, push_request(&repository)).await.unwrap_err();
    assert_eq!(status.code(), Code::Unauthenticated, "{}", status.message());
    assert!(
        stub.authorizations().is_empty(),
        "{:?}",
        stub.authorizations()
    );

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn list_remotes_lists_the_configured_remotes() {
    let fixture = Fixture::new();
    fixture.add_remote("origin", "http://127.0.0.1:1/p", false);
    let running = fixture.start().await;
    let repository = running.resolve(&fixture.repository).await.unwrap();

    let remotes = SyncServiceClient::new(running.channel.clone())
        .list_remotes(versioned(ListRemotesRequest {
            repository: Some(repository),
        }))
        .await
        .unwrap()
        .into_inner()
        .remotes;
    let remotes: Vec<_> = remotes
        .iter()
        .map(|remote| (remote.name.as_str(), remote.url.as_str()))
        .collect();
    assert_eq!(remotes, [("origin", "http://127.0.0.1:1/p")]);

    running.stop().await;
}
