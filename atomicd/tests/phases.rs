//! atomicd's three phases, `UNCONFIGURED`, `CLONING` and `READY`
//! (docs/sidecar.md SD17, §12.3, §12.5, §12.6), served in-process on a socket
//! in a temporary directory.
//!
//! The clone itself is a fake [`Cloner`]: these tests cover everything around
//! it (the startup inspection, the phase check, StartClone, the marker, the
//! cleanup, the timeout and the shutdown). The fake makes a working copy with
//! `Repository::init` and an `origin`, as the real cloner, `HostClone`, does.
//!
//! `ATOMIC_CONFIG_DIR` is process-wide, so every test runs serialised.

// tonic's Status is the error of every call; boxing it would only add noise.
#![allow(clippy::result_large_err)]

mod common;

use std::io::Write;
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use atomic_repository::Repository;
use atomicd::check::{
    effective_uid, ALLOWED_METHODS, CONTRACT_VERSION, CONTRACT_VERSION_KEY, NOT_CONFIGURED,
    PHASELESS_METHODS,
};
use atomicd::clone::{marker_path, CloneFailure, CloneJob, Cloner, MARKER_CREATED, MARKER_EXISTED};
use atomicd::config::{ServeSettings, CONFIG_DIR_VAR, DEFAULT_CLONE_TIMEOUT};
use atomicd::health::{connect, healthcheck, HEALTHCHECK_TIMEOUT};
use atomicd::server::{self, StartError, INTERRUPTED_AT_START};
use atomicd::setup::proto::setup_service_client::SetupServiceClient;
use atomicd::setup::proto::{
    GetSetupStateRequest, ListProjectsRequest, ListRemoteViewsRequest, ListWorkspacesRequest,
    Phase, Progress, Reason, SetupState, StartCloneRequest,
};
use atomicd::setup::{ALREADY_CONFIGURED, SETUP_IN_PROGRESS};
use libatomic::proto::daemon_service_client::DaemonServiceClient;
use libatomic::proto::maintenance_service_client::MaintenanceServiceClient;
use libatomic::proto::repository_mutation_service_client::RepositoryMutationServiceClient;
use libatomic::proto::repository_query_service_client::RepositoryQueryServiceClient;
use libatomic::proto::sync_service_client::SyncServiceClient;
use libatomic::proto::view_service_client::ViewServiceClient;
use libatomic::proto::{
    CompactDatabaseRequest, CreateViewRequest, GetCapabilitiesRequest, GetChangeRequest,
    HealthRequest, ListRemotesRequest, ListViewsRequest, PushChangesRequest, RecordRequest,
    RepositoryRef, ResolveRepositoryRequest, ServingStatus, ShutdownRequest, StatusRequest,
    SwitchViewRequest,
};
use serial_test::serial;
use tempfile::TempDir;
use tokio::sync::{oneshot, Notify};
use tokio::task::JoinHandle;
use tonic::metadata::MetadataValue;
use tonic::transport::Channel;
use tonic::{Code, Request, Status};

use common::{add_identity, SIDECAR_IDENTITY};

/// The origin the fake cloner gives the working copies it makes.
const ORIGIN_URL: &str = "https://acme.atomic.example/workspaces/docs/projects/handbook/code";

/// How long a test waits for a phase it expects before failing.
const PHASE_WAIT: Duration = Duration::from_secs(20);

/// Compose's `stop_grace_period` for the sidecar (docs/sidecar.md §3.7).
const STOP_GRACE_PERIOD: Duration = Duration::from_secs(40);

// The fake cloner.

/// What the fake cloner does once it is called.
#[derive(Clone)]
enum Behaviour {
    /// Makes a working copy with an origin, and succeeds.
    Succeed,
    /// Reports progress, waits for the notify, then makes a working copy.
    WaitThenSucceed(Arc<Notify>),
    /// Fills the path with files, directories and links out to `outside`,
    /// then fails with the reason and the message.
    Fail {
        reason: Reason,
        message: String,
        outside: PathBuf,
    },
    /// Fills the path, then never finishes.
    Never,
}

/// What the fake saw when it was called.
#[derive(Debug, Clone)]
struct Called {
    /// The marker's content, read before the fake touched anything.
    marker: Option<String>,
    workspace: String,
    project: String,
    view: String,
}

/// Raises its flag when dropped: a dropped clone future was cancelled.
struct DropFlag(Arc<AtomicBool>);

impl Drop for DropFlag {
    fn drop(&mut self) {
        self.0.store(true, Ordering::SeqCst);
    }
}

#[derive(Clone)]
struct Fake {
    behaviour: Behaviour,
    called: Arc<Mutex<Vec<Called>>>,
    dropped: Arc<AtomicBool>,
}

impl Fake {
    fn new(behaviour: Behaviour) -> Self {
        Self {
            behaviour,
            called: Arc::default(),
            dropped: Arc::default(),
        }
    }

    fn calls(&self) -> Vec<Called> {
        self.called.lock().unwrap().clone()
    }
}

fn make_working_copy(path: &Path) {
    let repo = Repository::init(path).unwrap();
    repo.add_remote("origin", ORIGIN_URL).unwrap();
}

fn fill(path: &Path, outside: &Path) {
    std::fs::create_dir_all(path.join("nested/deeper")).unwrap();
    std::fs::write(path.join("file"), "x").unwrap();
    std::fs::write(path.join("nested/deeper/file"), "x").unwrap();
    symlink(outside, path.join("link-to-dir")).unwrap();
    symlink(outside.join("keep"), path.join("nested/link-to-file")).unwrap();
}

#[tonic::async_trait]
impl Cloner for Fake {
    async fn clone_working_copy(&self, job: CloneJob) -> Result<(), CloneFailure> {
        let marker = std::fs::read_to_string(marker_path(&job.path).unwrap()).ok();
        self.called.lock().unwrap().push(Called {
            marker,
            workspace: job.choice.workspace.clone(),
            project: job.choice.project.clone(),
            view: job.choice.view.clone(),
        });
        let _flag = DropFlag(self.dropped.clone());
        match &self.behaviour {
            Behaviour::Succeed => {
                make_working_copy(&job.path);
                Ok(())
            }
            Behaviour::WaitThenSucceed(release) => {
                job.progress.report("fetching", 1, 3);
                release.notified().await;
                make_working_copy(&job.path);
                Ok(())
            }
            Behaviour::Fail {
                reason,
                message,
                outside,
            } => {
                fill(&job.path, outside);
                Err(CloneFailure::new(*reason, message.clone()))
            }
            Behaviour::Never => {
                std::fs::create_dir_all(&job.path).unwrap();
                std::fs::write(job.path.join("partial"), "x").unwrap();
                std::future::pending::<()>().await;
                Ok(())
            }
        }
    }
}

// The fixture.

/// A temporary directory holding a configuration directory whose identity
/// store's default identity is [`SIDECAR_IDENTITY`], the folder the working
/// copy goes in, a directory outside it that cleanup must never reach, and
/// room for a socket.
struct Fixture {
    dir: TempDir,
    /// Where the working copy goes: `<dir>/workspace/project`, absent.
    path: PathBuf,
    socket: PathBuf,
    /// A directory with a file `keep` in it, outside the working copy.
    outside: PathBuf,
}

impl Fixture {
    fn new() -> Self {
        let dir = TempDir::new().unwrap();
        let config_dir = dir.path().join("config");
        std::fs::create_dir(&config_dir).unwrap();
        std::env::set_var(CONFIG_DIR_VAR, &config_dir);
        add_identity(&config_dir, SIDECAR_IDENTITY, true);

        let workspace = dir.path().join("workspace");
        std::fs::create_dir(&workspace).unwrap();
        let workspace = workspace.canonicalize().unwrap();
        std::fs::create_dir(dir.path().join("outside")).unwrap();
        let outside = dir.path().join("outside").canonicalize().unwrap();
        std::fs::write(outside.join("keep"), "keep").unwrap();
        Fixture {
            path: workspace.join("project"),
            socket: dir.path().join("atomicd.sock"),
            outside,
            dir,
        }
    }

    fn marker(&self) -> PathBuf {
        marker_path(&self.path).unwrap()
    }

    fn settings(&self, clone_timeout: Duration) -> ServeSettings {
        ServeSettings {
            socket: self.socket.clone(),
            repository: self.path.clone(),
            identity: None,
            clone_timeout,
        }
    }

    fn bind(&self) -> Result<server::Sidecar, StartError> {
        server::bind(&self.settings(DEFAULT_CLONE_TIMEOUT))
    }

    async fn start(&self, cloner: Fake) -> Running {
        self.start_with(cloner, DEFAULT_CLONE_TIMEOUT).await
    }

    async fn start_with(&self, cloner: Fake, clone_timeout: Duration) -> Running {
        let settings = self.settings(clone_timeout);
        let sidecar = server::bind(&settings)
            .unwrap()
            .with_cloner(Arc::new(cloner));
        let (stop, stopped) = oneshot::channel::<()>();
        let task = tokio::spawn(sidecar.serve(effective_uid(), async {
            let _ = stopped.await;
        }));
        let channel = connect(&settings.socket).await.unwrap();
        Running {
            stop,
            task,
            channel,
        }
    }

    fn assert_outside_untouched(&self) {
        assert_eq!(
            std::fs::read_to_string(self.outside.join("keep")).unwrap(),
            "keep"
        );
    }
}

/// A sidecar served on a task of the test's runtime.
struct Running {
    stop: oneshot::Sender<()>,
    task: JoinHandle<Result<(), tonic::transport::Error>>,
    channel: Channel,
}

impl Running {
    fn setup(&self) -> SetupServiceClient<Channel> {
        SetupServiceClient::new(self.channel.clone())
    }

    async fn state(&self) -> SetupState {
        self.setup()
            .get_setup_state(versioned(GetSetupStateRequest {}))
            .await
            .unwrap()
            .into_inner()
    }

    async fn start_clone(&self) -> Result<SetupState, Status> {
        start_clone(self.setup(), "docs", "handbook", "main").await
    }

    /// Polls GetSetupState until the phase is `phase`, and returns that
    /// state.
    async fn wait_for(&self, phase: Phase) -> SetupState {
        let polled = tokio::time::timeout(PHASE_WAIT, async {
            loop {
                let state = self.state().await;
                if state.phase == phase as i32 {
                    return state;
                }
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
        })
        .await;
        polled.unwrap_or_else(|_| panic!("the sidecar never reached {phase:?}"))
    }

    async fn resolve(&self, path: &Path) -> Result<RepositoryRef, Status> {
        let response = DaemonServiceClient::new(self.channel.clone())
            .resolve_repository(versioned(ResolveRepositoryRequest {
                path: path.to_string_lossy().into_owned(),
            }))
            .await?;
        Ok(response.into_inner().repository.unwrap())
    }

    async fn stop(self) {
        drop(self.channel);
        self.stop.send(()).unwrap();
        tokio::time::timeout(STOP_GRACE_PERIOD, self.task)
            .await
            .expect("the sidecar did not stop within stop_grace_period")
            .unwrap()
            .unwrap();
    }
}

/// `message` with the contract version header the check layer requires.
fn versioned<T>(message: T) -> Request<T> {
    let mut request = Request::new(message);
    request.metadata_mut().insert(
        CONTRACT_VERSION_KEY,
        MetadataValue::from_static(CONTRACT_VERSION),
    );
    request
}

async fn start_clone(
    mut client: SetupServiceClient<Channel>,
    workspace: &str,
    project: &str,
    view: &str,
) -> Result<SetupState, Status> {
    client
        .start_clone(versioned(StartCloneRequest {
            workspace: workspace.into(),
            project: project.into(),
            view: view.into(),
        }))
        .await
        .map(|response| response.into_inner())
}

/// Asserts `status` has `code` and the message `prefix` followed by `text`.
fn expect(status: &Status, code: Code, prefix: &str, text: &str) {
    assert_eq!(status.code(), code, "{status:?}");
    assert_eq!(status.message(), format!("{prefix}{text}"), "{status:?}");
}

fn reason(state: &SetupState) -> Option<Reason> {
    state
        .last_failure
        .as_ref()
        .map(|failure| Reason::try_from(failure.reason).unwrap())
}

fn assert_absent(path: &Path) {
    assert!(
        std::fs::symlink_metadata(path).is_err(),
        "{} was left behind",
        path.display()
    );
}

fn assert_empty_dir(path: &Path) {
    assert!(path.is_dir(), "{} is gone", path.display());
    let entries: Vec<_> = std::fs::read_dir(path).unwrap().collect();
    assert!(entries.is_empty(), "{entries:?}");
}

// Startup inspection (§12.3's table).

#[tokio::test]
#[serial]
async fn nothing_at_the_path_starts_unconfigured_without_creating_it() {
    let fixture = Fixture::new();
    let sidecar = fixture.bind().unwrap();

    assert_eq!(sidecar.phase(), Phase::Unconfigured);
    let state = sidecar.setup_state();
    assert_eq!(state.working_copy, fixture.path.to_string_lossy());
    assert!(state.last_failure.is_none());
    assert_absent(&fixture.path);
}

#[tokio::test]
#[serial]
async fn an_empty_directory_starts_unconfigured_and_is_kept() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    let sidecar = fixture.bind().unwrap();

    assert_eq!(sidecar.phase(), Phase::Unconfigured);
    assert!(sidecar.setup_state().last_failure.is_none());
    assert_empty_dir(&fixture.path);
}

#[tokio::test]
#[serial]
async fn a_working_copys_root_starts_ready() {
    let fixture = Fixture::new();
    make_working_copy(&fixture.path);
    let sidecar = fixture.bind().unwrap();
    assert_eq!(sidecar.phase(), Phase::Ready);
    assert_eq!(sidecar.root(), fixture.path);
}

fn assert_refused(fixture: &Fixture) {
    let error = fixture.bind().err().unwrap();
    assert!(
        matches!(error, StartError::NotARepositoryRoot(_)),
        "{error}"
    );
    assert!(error.to_string().contains("--repository"), "{error}");
    assert_absent(&fixture.socket);
}

#[tokio::test]
#[serial]
async fn a_file_at_the_path_stops_the_sidecar() {
    let fixture = Fixture::new();
    std::fs::write(&fixture.path, "not a directory").unwrap();
    assert_refused(&fixture);
}

#[tokio::test]
#[serial]
async fn a_non_empty_directory_that_is_not_a_working_copy_stops_the_sidecar() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    std::fs::write(fixture.path.join("notes.txt"), "hello").unwrap();
    assert_refused(&fixture);
    // Nothing was removed.
    assert!(fixture.path.join("notes.txt").exists());
}

#[tokio::test]
#[serial]
async fn a_directory_inside_a_working_copy_stops_the_sidecar() {
    let fixture = Fixture::new();
    let outer = fixture.path.parent().unwrap();
    make_working_copy(outer);
    // Both an empty directory and nothing at all, inside the working copy.
    assert_refused(&fixture);
    std::fs::create_dir(&fixture.path).unwrap();
    assert_refused(&fixture);
}

#[tokio::test]
#[serial]
async fn a_link_to_an_empty_directory_or_to_nothing_stops_the_sidecar() {
    let fixture = Fixture::new();
    let elsewhere = fixture.dir.path().join("elsewhere");
    symlink(&elsewhere, &fixture.path).unwrap();
    assert_refused(&fixture);
    std::fs::create_dir(&elsewhere).unwrap();
    assert_refused(&fixture);
    // Nothing was created or removed through the link.
    assert_empty_dir(&elsewhere);
}

#[tokio::test]
#[serial]
async fn a_link_to_a_working_copy_starts_ready_as_before() {
    let fixture = Fixture::new();
    let elsewhere = fixture.dir.path().join("elsewhere");
    make_working_copy(&elsewhere);
    symlink(&elsewhere, &fixture.path).unwrap();
    let sidecar = fixture.bind().unwrap();
    assert_eq!(sidecar.phase(), Phase::Ready);
    assert_eq!(sidecar.root(), elsewhere.canonicalize().unwrap());
}

#[tokio::test]
#[serial]
async fn a_marker_left_by_an_earlier_clone_is_never_overwritten() {
    let fixture = Fixture::new();
    let fake = Fake::new(Behaviour::Succeed);
    let running = fixture.start(fake.clone()).await;
    // A marker that appears after startup: the clone refuses to run rather
    // than overwrite it, and leaves it for the next start.
    std::fs::write(fixture.marker(), MARKER_CREATED).unwrap();

    running.start_clone().await.unwrap();
    let state = running.wait_for(Phase::Unconfigured).await;

    assert_eq!(reason(&state), Some(Reason::Clone));
    assert!(fake.calls().is_empty(), "the cloner ran");
    assert_eq!(
        std::fs::read_to_string(fixture.marker()).unwrap(),
        MARKER_CREATED
    );
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_marker_for_a_path_the_clone_made_removes_the_path() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    fill(&fixture.path, &fixture.outside);
    std::fs::write(fixture.marker(), MARKER_CREATED).unwrap();

    let sidecar = fixture.bind().unwrap();

    assert_eq!(sidecar.phase(), Phase::Unconfigured);
    let state = sidecar.setup_state();
    assert_eq!(reason(&state), Some(Reason::Interrupted));
    assert_eq!(state.last_failure.unwrap().message, INTERRUPTED_AT_START);
    assert_absent(&fixture.path);
    assert_absent(&fixture.marker());
    fixture.assert_outside_untouched();
}

#[tokio::test]
#[serial]
async fn a_marker_for_a_directory_that_existed_removes_only_its_entries() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    fill(&fixture.path, &fixture.outside);
    std::fs::write(fixture.marker(), MARKER_EXISTED).unwrap();

    let sidecar = fixture.bind().unwrap();

    assert_eq!(sidecar.phase(), Phase::Unconfigured);
    assert_eq!(reason(&sidecar.setup_state()), Some(Reason::Interrupted));
    assert_empty_dir(&fixture.path);
    assert_absent(&fixture.marker());
    fixture.assert_outside_untouched();
}

// Health and the phase check (§3.4, check 6).

#[tokio::test]
#[serial]
async fn health_is_serving_in_every_phase() {
    let fixture = Fixture::new();
    let release = Arc::new(Notify::new());
    let running = fixture
        .start(Fake::new(Behaviour::WaitThenSucceed(release.clone())))
        .await;

    let serving = |running: &Running| {
        let mut daemon = DaemonServiceClient::new(running.channel.clone());
        async move {
            let health = daemon.health(HealthRequest {}).await.unwrap().into_inner();
            assert_eq!(health.status, ServingStatus::Serving as i32);
        }
    };

    serving(&running).await;
    healthcheck(&fixture.socket, HEALTHCHECK_TIMEOUT)
        .await
        .unwrap();

    running.start_clone().await.unwrap();
    running.wait_for(Phase::Cloning).await;
    serving(&running).await;
    healthcheck(&fixture.socket, HEALTHCHECK_TIMEOUT)
        .await
        .unwrap();

    release.notify_one();
    running.wait_for(Phase::Ready).await;
    serving(&running).await;
    healthcheck(&fixture.socket, HEALTHCHECK_TIMEOUT)
        .await
        .unwrap();

    running.stop().await;
}

/// Calls every allowlisted method once, with an empty request, and returns
/// each method's path with its outcome.
async fn call_every_allowed_method(channel: &Channel) -> Vec<(&'static str, Result<(), Status>)> {
    let daemon = || DaemonServiceClient::new(channel.clone());
    let query = || RepositoryQueryServiceClient::new(channel.clone());
    let view = || ViewServiceClient::new(channel.clone());
    let sync = || SyncServiceClient::new(channel.clone());
    let setup = || SetupServiceClient::new(channel.clone());
    fn done<T>(result: Result<tonic::Response<T>, Status>) -> Result<(), Status> {
        result.map(|_| ())
    }
    vec![
        (
            "/atomic.DaemonService/Health",
            done(daemon().health(versioned(HealthRequest {})).await),
        ),
        (
            "/atomic.DaemonService/GetCapabilities",
            done(
                daemon()
                    .get_capabilities(versioned(GetCapabilitiesRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.DaemonService/ResolveRepository",
            done(
                daemon()
                    .resolve_repository(versioned(ResolveRepositoryRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.RepositoryQueryService/Status",
            done(query().status(versioned(StatusRequest::default())).await),
        ),
        (
            "/atomic.RepositoryQueryService/GetChange",
            done(
                query()
                    .get_change(versioned(GetChangeRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.RepositoryMutationService/Record",
            done(
                RepositoryMutationServiceClient::new(channel.clone())
                    .record(versioned(RecordRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.ViewService/ListViews",
            done(
                view()
                    .list_views(versioned(ListViewsRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.ViewService/CreateView",
            done(
                view()
                    .create_view(versioned(CreateViewRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.ViewService/SwitchView",
            done(
                view()
                    .switch_view(versioned(SwitchViewRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.SyncService/ListRemotes",
            done(
                sync()
                    .list_remotes(versioned(ListRemotesRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomic.SyncService/PushChanges",
            done(
                sync()
                    .push_changes(versioned(PushChangesRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomicd.setup.v1.SetupService/GetSetupState",
            done(
                setup()
                    .get_setup_state(versioned(GetSetupStateRequest {}))
                    .await,
            ),
        ),
        (
            "/atomicd.setup.v1.SetupService/ListWorkspaces",
            done(
                setup()
                    .list_workspaces(versioned(ListWorkspacesRequest {}))
                    .await,
            ),
        ),
        (
            "/atomicd.setup.v1.SetupService/ListProjects",
            done(
                setup()
                    .list_projects(versioned(ListProjectsRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomicd.setup.v1.SetupService/ListRemoteViews",
            done(
                setup()
                    .list_remote_views(versioned(ListRemoteViewsRequest::default()))
                    .await,
            ),
        ),
        (
            "/atomicd.setup.v1.SetupService/StartClone",
            // Empty fields: refused before the phase, so no clone starts.
            done(
                setup()
                    .start_clone(versioned(StartCloneRequest::default()))
                    .await,
            ),
        ),
    ]
}

fn is_not_configured(outcome: &Result<(), Status>) -> bool {
    match outcome {
        Ok(()) => false,
        Err(status) => {
            status.code() == Code::FailedPrecondition
                && status.message() == format!("atomicd:NOT_CONFIGURED: {NOT_CONFIGURED}")
        }
    }
}

/// Calls every allowlisted method, and checks that only the repository
/// methods are refused `NOT_CONFIGURED`, and only when `ready` is false.
async fn assert_phase_check(running: &Running, ready: bool, phase: &str) {
    let outcomes = call_every_allowed_method(&running.channel).await;
    let called: Vec<&str> = outcomes.iter().map(|(method, _)| *method).collect();
    assert_eq!(
        called, ALLOWED_METHODS,
        "every allowlisted method is called"
    );
    for (method, outcome) in &outcomes {
        let refused = is_not_configured(outcome);
        let expected = !ready && !PHASELESS_METHODS.contains(method);
        assert_eq!(refused, expected, "{phase}: {method}: {outcome:?}");
    }

    // A method off the allowlist is PERMISSION_DENIED in every phase.
    let shutdown = DaemonServiceClient::new(running.channel.clone())
        .shutdown(versioned(ShutdownRequest::default()))
        .await
        .unwrap_err();
    assert_eq!(shutdown.code(), Code::PermissionDenied, "{phase}");
    let compact = MaintenanceServiceClient::new(running.channel.clone())
        .compact_database(versioned(CompactDatabaseRequest::default()))
        .await
        .unwrap_err();
    assert_eq!(compact.code(), Code::PermissionDenied, "{phase}");
}

#[tokio::test]
#[serial]
async fn each_allowlisted_method_is_checked_in_each_phase() {
    let fixture = Fixture::new();
    let release = Arc::new(Notify::new());
    let running = fixture
        .start(Fake::new(Behaviour::WaitThenSucceed(release.clone())))
        .await;

    assert_phase_check(&running, false, "UNCONFIGURED").await;
    assert_eq!(running.state().await.phase, Phase::Unconfigured as i32);

    running.start_clone().await.unwrap();
    running.wait_for(Phase::Cloning).await;
    assert_phase_check(&running, false, "CLONING").await;

    release.notify_one();
    running.wait_for(Phase::Ready).await;
    assert_phase_check(&running, true, "READY").await;

    running.stop().await;
}

// GetSetupState and StartClone (§12.2, §12.5).

#[tokio::test]
#[serial]
async fn start_clone_moves_to_cloning_and_returns_at_once() {
    let fixture = Fixture::new();
    let release = Arc::new(Notify::new());
    let fake = Fake::new(Behaviour::WaitThenSucceed(release.clone()));
    let running = fixture.start(fake.clone()).await;

    let before = running.state().await;
    assert_eq!(before.phase, Phase::Unconfigured as i32);
    assert_eq!(before.working_copy, fixture.path.to_string_lossy());
    assert!(before.choice.is_none());
    assert!(before.progress.is_none());

    // The fake is still waiting, so StartClone returned without the clone.
    let returned = running.start_clone().await.unwrap();
    assert_eq!(returned.phase, Phase::Cloning as i32);
    assert_eq!(returned.working_copy, fixture.path.to_string_lossy());
    let choice = returned.choice.unwrap();
    assert_eq!(
        (
            choice.workspace.as_str(),
            choice.project.as_str(),
            choice.view.as_str()
        ),
        ("docs", "handbook", "main")
    );
    assert!(returned.last_failure.is_none());

    // GetSetupState while cloning: the choice and the fake's progress.
    let progress = tokio::time::timeout(PHASE_WAIT, async {
        loop {
            let state = running.state().await;
            if state.progress.as_ref().is_some_and(|p| !p.step.is_empty()) {
                return state;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .unwrap();
    assert_eq!(progress.phase, Phase::Cloning as i32);
    assert_eq!(
        progress.progress,
        Some(Progress {
            step: "fetching".into(),
            changes_done: 1,
            changes_total: 3,
        })
    );
    assert_eq!(progress.choice.unwrap().view, "main");
    let calls = fake.calls();
    assert_eq!(calls.len(), 1);
    assert_eq!(
        (
            calls[0].workspace.as_str(),
            calls[0].project.as_str(),
            calls[0].view.as_str()
        ),
        ("docs", "handbook", "main")
    );

    release.notify_one();
    running.wait_for(Phase::Ready).await;
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn start_clone_checks_its_fields_before_starting_anything() {
    let fixture = Fixture::new();
    let fake = Fake::new(Behaviour::Succeed);
    let running = fixture.start(fake.clone()).await;

    for (workspace, project, view) in [
        ("", "handbook", "main"),
        ("docs", "..", "main"),
        ("docs", "handbook", "a\nb"),
    ] {
        let status = start_clone(running.setup(), workspace, project, view)
            .await
            .unwrap_err();
        assert_eq!(status.code(), Code::InvalidArgument, "{status:?}");
        assert!(
            status.message().starts_with("atomicd:INVALID_ARGUMENT: "),
            "{status:?}"
        );
    }
    assert_eq!(running.state().await.phase, Phase::Unconfigured as i32);
    assert!(fake.calls().is_empty());
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn start_clone_is_setup_in_progress_while_cloning_and_already_configured_when_ready() {
    let fixture = Fixture::new();
    let release = Arc::new(Notify::new());
    let running = fixture
        .start(Fake::new(Behaviour::WaitThenSucceed(release.clone())))
        .await;

    running.start_clone().await.unwrap();
    let status = running.start_clone().await.unwrap_err();
    expect(
        &status,
        Code::FailedPrecondition,
        "atomicd:SETUP_IN_PROGRESS: ",
        SETUP_IN_PROGRESS,
    );

    release.notify_one();
    running.wait_for(Phase::Ready).await;
    let status = running.start_clone().await.unwrap_err();
    expect(
        &status,
        Code::FailedPrecondition,
        "atomicd:ALREADY_CONFIGURED: ",
        ALREADY_CONFIGURED,
    );

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn the_clone_carries_on_after_the_caller_disconnects_and_its_deadline_passes() {
    let fixture = Fixture::new();
    let release = Arc::new(Notify::new());
    let running = fixture
        .start(Fake::new(Behaviour::WaitThenSucceed(release.clone())))
        .await;

    // A caller on its own connection, with a short deadline, that goes away.
    let caller = connect(&fixture.socket).await.unwrap();
    let mut request = versioned(StartCloneRequest {
        workspace: "docs".into(),
        project: "handbook".into(),
        view: "main".into(),
    });
    request.set_timeout(Duration::from_millis(500));
    let state = SetupServiceClient::new(caller.clone())
        .start_clone(request)
        .await
        .unwrap()
        .into_inner();
    assert_eq!(state.phase, Phase::Cloning as i32);
    drop(caller);
    tokio::time::sleep(Duration::from_millis(700)).await;

    assert_eq!(running.state().await.phase, Phase::Cloning as i32);
    release.notify_one();
    running.wait_for(Phase::Ready).await;
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn of_16_concurrent_start_clones_exactly_one_is_accepted() {
    let fixture = Fixture::new();
    let release = Arc::new(Notify::new());
    let fake = Fake::new(Behaviour::WaitThenSucceed(release.clone()));
    let running = fixture.start(fake.clone()).await;

    let barrier = Arc::new(tokio::sync::Barrier::new(16));
    let calls: Vec<_> = (0..16)
        .map(|_| {
            let client = running.setup();
            let barrier = barrier.clone();
            tokio::spawn(async move {
                barrier.wait().await;
                start_clone(client, "docs", "handbook", "main").await
            })
        })
        .collect();
    let mut accepted = 0;
    for call in calls {
        match call.await.unwrap() {
            Ok(state) => {
                assert_eq!(state.phase, Phase::Cloning as i32);
                accepted += 1;
            }
            Err(status) => expect(
                &status,
                Code::FailedPrecondition,
                "atomicd:SETUP_IN_PROGRESS: ",
                SETUP_IN_PROGRESS,
            ),
        }
    }
    assert_eq!(accepted, 1);

    release.notify_one();
    running.wait_for(Phase::Ready).await;
    assert_eq!(fake.calls().len(), 1, "one clone ran");
    running.stop().await;
}

// The marker, success and failure (§12.5).

#[tokio::test]
#[serial]
async fn the_marker_is_written_before_the_cloner_runs_and_removed_after_success() {
    for existed in [false, true] {
        let fixture = Fixture::new();
        if existed {
            std::fs::create_dir(&fixture.path).unwrap();
        }
        let fake = Fake::new(Behaviour::Succeed);
        let running = fixture.start(fake.clone()).await;

        running.start_clone().await.unwrap();
        running.wait_for(Phase::Ready).await;

        let calls = fake.calls();
        let expected = if existed {
            MARKER_EXISTED
        } else {
            MARKER_CREATED
        };
        assert_eq!(
            calls[0].marker.as_deref(),
            Some(expected),
            "existed: {existed}"
        );
        assert_absent(&fixture.marker());
        running.stop().await;
    }
}

#[tokio::test]
#[serial]
async fn a_clone_that_succeeds_is_registered_and_ready() {
    for existed in [false, true] {
        let fixture = Fixture::new();
        if existed {
            std::fs::create_dir(&fixture.path).unwrap();
        }
        let running = fixture.start(Fake::new(Behaviour::Succeed)).await;

        running.start_clone().await.unwrap();
        let state = running.wait_for(Phase::Ready).await;

        // GetSetupState's choice now comes from origin and the current view.
        let view = Repository::open(&fixture.path)
            .unwrap()
            .current_view()
            .to_owned();
        assert_eq!(state.working_copy, fixture.path.to_string_lossy());
        let choice = state.choice.unwrap();
        assert_eq!(choice.project_url, ORIGIN_URL);
        assert_eq!(
            (choice.workspace.as_str(), choice.project.as_str()),
            ("docs", "handbook")
        );
        assert_eq!(choice.view, view);
        assert!(state.last_failure.is_none());
        assert!(state.progress.is_none());

        // ResolveRepository, Status and ListViews work.
        let reference = running.resolve(&fixture.path).await.unwrap();
        let status = RepositoryQueryServiceClient::new(running.channel.clone())
            .status(versioned(StatusRequest {
                repository: Some(reference.clone()),
                options: None,
            }))
            .await
            .unwrap()
            .into_inner();
        assert_eq!(status.view, view);
        let views = ViewServiceClient::new(running.channel.clone())
            .list_views(versioned(ListViewsRequest {
                repository: Some(reference),
                include_details: false,
            }))
            .await
            .unwrap()
            .into_inner();
        assert!(
            views.views.iter().any(|v| v.current && v.name == view),
            "{views:?}"
        );
        running.stop().await;
    }
}

#[tokio::test]
#[serial]
async fn a_failed_clone_removes_the_path_it_created() {
    let fixture = Fixture::new();
    let running = fixture
        .start(Fake::new(Behaviour::Fail {
            reason: Reason::Remote,
            message: "atomic.storage refused".into(),
            outside: fixture.outside.clone(),
        }))
        .await;

    running.start_clone().await.unwrap();
    let state = running.wait_for(Phase::Unconfigured).await;

    assert_eq!(reason(&state), Some(Reason::Remote));
    assert_eq!(
        state.last_failure.unwrap().message,
        "atomic.storage refused"
    );
    assert!(state.choice.is_none());
    assert!(state.progress.is_none());
    assert_absent(&fixture.path);
    assert_absent(&fixture.marker());
    fixture.assert_outside_untouched();

    // A failed clone can be retried: StartClone clears last_failure.
    let retried = running.start_clone().await.unwrap();
    assert!(retried.last_failure.is_none());
    running.wait_for(Phase::Unconfigured).await;
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_failed_clone_empties_a_directory_that_existed_and_keeps_it() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    let running = fixture
        .start(Fake::new(Behaviour::Fail {
            reason: Reason::NotFound,
            message: "view 'main' isn't on the remote".into(),
            outside: fixture.outside.clone(),
        }))
        .await;

    running.start_clone().await.unwrap();
    let state = running.wait_for(Phase::Unconfigured).await;

    assert_eq!(reason(&state), Some(Reason::NotFound));
    assert_empty_dir(&fixture.path);
    assert_absent(&fixture.marker());
    fixture.assert_outside_untouched();
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn the_production_cloner_without_a_server_profile_fails_with_reason_config() {
    let fixture = Fixture::new();
    let settings = fixture.settings(DEFAULT_CLONE_TIMEOUT);
    let sidecar = server::bind(&settings).unwrap();
    let (stop, stopped) = oneshot::channel::<()>();
    let task = tokio::spawn(sidecar.serve(effective_uid(), async {
        let _ = stopped.await;
    }));
    let running = Running {
        stop,
        task,
        channel: connect(&settings.socket).await.unwrap(),
    };

    running.start_clone().await.unwrap();
    let state = running.wait_for(Phase::Unconfigured).await;
    // The fixture's configuration directory has no config.toml, so there is
    // no server profile to clone from.
    assert_eq!(reason(&state), Some(Reason::Config));
    assert_absent(&fixture.path);
    assert_absent(&fixture.marker());
    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_clone_past_its_timeout_is_timeout_and_leaves_nothing() {
    let fixture = Fixture::new();
    let fake = Fake::new(Behaviour::Never);
    let running = fixture
        .start_with(fake.clone(), Duration::from_secs(1))
        .await;

    running.start_clone().await.unwrap();
    let state = running.wait_for(Phase::Unconfigured).await;

    assert_eq!(reason(&state), Some(Reason::Timeout));
    assert_absent(&fixture.path);
    assert_absent(&fixture.marker());
    assert!(
        fake.dropped.load(Ordering::SeqCst),
        "the cloner was not cancelled"
    );
    running.stop().await;
}

// Shutdown (§12.3).

#[tokio::test]
#[serial]
async fn a_shutdown_during_a_clone_cancels_it_and_cleans_up() {
    let fixture = Fixture::new();
    let fake = Fake::new(Behaviour::Never);
    let running = fixture.start(fake.clone()).await;

    running.start_clone().await.unwrap();
    // Wait until the fake has made the path, so there is something to remove.
    tokio::time::timeout(PHASE_WAIT, async {
        while !fixture.path.join("partial").exists() {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .unwrap();

    // stop() fails the test unless serve returns within stop_grace_period.
    running.stop().await;

    assert!(
        fake.dropped.load(Ordering::SeqCst),
        "the cloner was not cancelled"
    );
    assert_absent(&fixture.path);
    assert_absent(&fixture.marker());
    assert_absent(&fixture.socket);
}

// Logs (§12.10).

/// Collects what a tracing subscriber writes.
#[derive(Clone, Default)]
struct Captured(Arc<Mutex<Vec<u8>>>);

impl Write for Captured {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(buf);
        Ok(buf.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

#[tokio::test]
#[serial]
async fn the_logs_name_phase_changes_and_reasons_but_no_slug_url_or_message() {
    let captured = Captured::default();
    let writer = captured.clone();
    let subscriber = tracing_subscriber::fmt()
        .with_writer(move || writer.clone())
        .with_ansi(false)
        .finish();
    let _guard = tracing::subscriber::set_default(subscriber);

    let fixture = Fixture::new();
    let running = fixture
        .start(Fake::new(Behaviour::Fail {
            reason: Reason::Remote,
            message: "secret-message from https://user:pw@secret-host.example/x".into(),
            outside: fixture.outside.clone(),
        }))
        .await;
    start_clone(
        running.setup(),
        "secret-workspace",
        "secret-project",
        "secret-view",
    )
    .await
    .unwrap();
    running.wait_for(Phase::Unconfigured).await;
    running.stop().await;

    let text = String::from_utf8(captured.0.lock().unwrap().clone()).unwrap();
    for wanted in [
        "phase=\"PHASE_UNCONFIGURED\"",
        "phase=\"PHASE_CLONING\"",
        "reason=\"REASON_REMOTE\"",
    ] {
        assert!(text.contains(wanted), "{wanted} missing from:\n{text}");
    }
    for secret in [
        "secret",
        "https://",
        "pw@",
        fixture.dir.path().to_str().unwrap(),
    ] {
        assert!(!text.contains(secret), "{secret} was logged:\n{text}");
    }
}
