//! `HostClone`, the sidecar's port of the CLI's clone (docs/sidecar.md SD19,
//! §12.5), served in-process and driven through the setup service.
//!
//! Each test writes a `config.toml` into its own temporary
//! `ATOMIC_CONFIG_DIR`, whose server profile is a stub on 127.0.0.1 with
//! `single_tenant = true` (§12.11). The stub serves `refs/views` and the
//! `/code` sync pull with a hand-built `SyncPack`, as Atomic's own
//! `atomic-cli/tests/it/clone_sidecar_integration_test.rs` does; the pack's
//! changes are recorded in a local source repository first, so they carry
//! real files. Nothing here contacts anything but 127.0.0.1.
//!
//! `ATOMIC_CONFIG_DIR` is process-wide, so every test runs serialised.

// tonic's Status is the error of every call; boxing it would only add noise.
#![allow(clippy::result_large_err)]

mod common;

use std::collections::HashSet;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Duration;

use atomic_core::types::{Base32, SetId};
use atomic_identity::Identity;
use atomic_objects::{
    ObjectFamily, ObjectRecord, RefRecord, SyncPack, ViewScopeLabel, ViewSnapshot,
};
use atomic_repository::{RecordOptions, Repository, TrackingOptions, ViewManifest};
use atomicd::check::{effective_uid, CONTRACT_VERSION, CONTRACT_VERSION_KEY};
use atomicd::clone::marker_path;
use atomicd::config::{ServeSettings, CONFIG_DIR_VAR, DEFAULT_CLONE_TIMEOUT};
use atomicd::health::connect;
use atomicd::host_clone::{
    STEP_APPLYING, STEP_CONFIGURING, STEP_CONNECTING, STEP_FETCHING, STEP_MATERIALIZING,
    STEP_SAVING,
};
use atomicd::server;
use atomicd::setup::proto::setup_service_client::SetupServiceClient;
use atomicd::setup::proto::{GetSetupStateRequest, Phase, Reason, SetupState, StartCloneRequest};
use data_encoding::BASE64URL_NOPAD;
use libatomic::proto::daemon_service_client::DaemonServiceClient;
use libatomic::proto::repository_query_service_client::RepositoryQueryServiceClient;
use libatomic::proto::view_service_client::ViewServiceClient;
use libatomic::proto::{
    ListViewsRequest, RepositoryRef, ResolveRepositoryRequest, StatusRequest, ViewInfo, ViewScope,
};
use serial_test::serial;
use tempfile::TempDir;
use tokio::io::{AsyncBufReadExt, AsyncReadExt, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::{oneshot, Semaphore};
use tokio::task::JoinHandle;
use tonic::metadata::MetadataValue;
use tonic::transport::Channel;
use tonic::Request;

use common::{add_identity, SIDECAR_IDENTITY};

/// The workspace, project and org every test clones from.
const WORKSPACE: &str = "docs";
const PROJECT: &str = "handbook";
const ORG: &str = "acme";

/// How long a test waits for a phase or a progress step.
const WAIT: Duration = Duration::from_secs(30);

// The remote.

/// The files of `main`, each added by its own change.
const MAIN_FILES: [(&str, &str); 2] = [("a.md", "# Alpha\n"), ("b.md", "# Beta\n")];

/// The file the `dev` draft adds on top of `main`.
const DEV_FILE: (&str, &str) = ("c.md", "# Gamma\n");

/// What the stub serves: the `/code` pack and the `refs/views` inventory.
struct Remote {
    pack: Vec<u8>,
    inventory: String,
}

/// Records `main` (two changes, two files) in a source repository under
/// `dir`, and, `with_dev`, a `dev` draft of `main` adding a third file; then
/// exports every view as a push would: its change objects, its snapshot and
/// its ref.
fn remote(dir: &Path, with_dev: bool) -> Remote {
    remote_with_draft(dir, with_dev.then_some("dev"))
}

/// [`remote`], with the draft of `main` named `draft`.
fn remote_with_draft(dir: &Path, draft: Option<&str>) -> Remote {
    let source = dir.join("source");
    let mut repo = Repository::init_with_view(&source, "main").unwrap();
    let working_copy = repo.require_working_copy_id().unwrap();
    let record = |repo: &Repository, (name, content): (&str, &str)| {
        std::fs::write(source.join(name), content).unwrap();
        repo.add(working_copy, name, TrackingOptions::default())
            .unwrap();
        repo.record_with_message(
            working_copy,
            format!("add {name}"),
            RecordOptions::default(),
        )
        .unwrap();
    };
    for file in MAIN_FILES {
        record(&repo, file);
    }
    let mut views = vec!["main"];
    if let Some(draft) = draft {
        repo.create_draft_view(draft, "main").unwrap();
        repo.align_to_view(working_copy, draft).unwrap();
        record(&repo, DEV_FILE);
        views.push(draft);
    }

    let mut objects = Vec::new();
    let mut refs = Vec::new();
    let mut inventory = String::new();
    let mut seen = HashSet::new();
    for name in views {
        let manifest = repo.view_manifest(name).unwrap();
        for hash in &manifest.changes {
            if seen.insert(*hash) {
                let bytes = std::fs::read(repo.change_store().change_path(hash)).unwrap();
                objects.push(ObjectRecord::new(
                    ObjectFamily::Change,
                    hash.to_base32(),
                    bytes,
                ));
            }
        }
        let snapshot = snapshot(&manifest);
        let key = snapshot.content_key();
        objects.push(ObjectRecord::new(
            ObjectFamily::View,
            key.clone(),
            snapshot.to_canonical_bytes(),
        ));
        refs.push(RefRecord {
            name: name.to_owned(),
            expect_old: None,
            new_target: key,
        });
        let info = repo.get_view_info(name).unwrap();
        inventory.push_str(&format!(
            "{name}\t{}\t{}\t{}\t-\t{}\n",
            if manifest.scope.is_draft() {
                "draft"
            } else {
                "shared"
            },
            manifest.parent.as_deref().unwrap_or("-"),
            info.change_count,
            repo.view_set_id(name).unwrap().to_base32(),
        ));
    }
    Remote {
        pack: SyncPack { objects, refs }.encode().unwrap(),
        inventory,
    }
}

/// A view's snapshot, minted as libatomic's push mints it
/// (`mint_view_snapshot` in `libatomic/src/daemon/services_sync_remote.rs`).
fn snapshot(manifest: &ViewManifest) -> ViewSnapshot {
    let mut set_id = SetId::ZERO;
    for hash in &manifest.changes {
        set_id = set_id.add(hash);
    }
    ViewSnapshot::new(
        if manifest.scope.is_draft() {
            ViewScopeLabel::Draft
        } else {
            ViewScopeLabel::Shared
        },
        manifest.parent.clone(),
        Vec::new(),
        manifest
            .changes
            .iter()
            .map(|hash| hash.to_base32())
            .collect(),
        set_id.to_base32(),
        (!manifest.changes.is_empty()).then(|| manifest.state.to_base32()),
    )
}

// The stub.

/// What the stub answers one request with.
enum Reply {
    /// A status and a body.
    Answer(u16, Vec<u8>),
    /// A status and a body, once a permit is added to the semaphore.
    After(Arc<Semaphore>, u16, Vec<u8>),
    /// Nothing, ever: the connection stays open and silent.
    Stall,
}

/// One request the stub received.
#[derive(Debug, Clone)]
struct Received {
    path: String,
    authorization: Option<String>,
}

/// An HTTP server on 127.0.0.1, on an ephemeral port, that records each
/// request's path and `Authorization` header and answers as its route says.
struct Stub {
    port: u16,
    received: Arc<Mutex<Vec<Received>>>,
    task: JoinHandle<()>,
}

/// Answers a request for a path, given its `Authorization` header.
type Route = dyn Fn(&str, Option<&str>) -> Reply + Send + Sync;

impl Stub {
    async fn start(route: impl Fn(&str, Option<&str>) -> Reply + Send + Sync + 'static) -> Stub {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let received = Arc::new(Mutex::new(Vec::new()));
        let recorded = received.clone();
        let route: Arc<Route> = Arc::new(route);
        let task = tokio::spawn(async move {
            while let Ok((stream, _)) = listener.accept().await {
                let recorded = recorded.clone();
                let route = route.clone();
                tokio::spawn(async move {
                    let _ = answer(stream, &recorded, &*route).await;
                });
            }
        });
        Stub {
            port,
            received,
            task,
        }
    }

    /// A stub serving `remote` at the project's `refs/views` and `/code`, and
    /// answering `/code` with `code` instead when it is given.
    async fn serving(remote: Remote, code: Option<(u16, Vec<u8>)>) -> Stub {
        Stub::start(move |path, _| match path {
            p if p == views_path() => Reply::Answer(200, remote.inventory.clone().into_bytes()),
            p if p == code_path() => match &code {
                Some((status, body)) => Reply::Answer(*status, body.clone()),
                None => Reply::Answer(200, remote.pack.clone()),
            },
            _ => Reply::Answer(404, b"not found".to_vec()),
        })
        .await
    }

    fn url(&self) -> String {
        format!("http://127.0.0.1:{}", self.port)
    }

    fn project_url(&self) -> String {
        format!("{}{}", self.url(), code_path())
    }

    fn received(&self) -> Vec<Received> {
        self.received.lock().unwrap().clone()
    }
}

impl Drop for Stub {
    fn drop(&mut self) {
        self.task.abort();
    }
}

fn views_path() -> String {
    format!("/workspaces/{WORKSPACE}/projects/{PROJECT}/refs/views")
}

fn code_path() -> String {
    format!("/workspaces/{WORKSPACE}/projects/{PROJECT}/code")
}

/// Reads one HTTP/1.1 request, its body included, from `stream`, records
/// it, and answers as `route` says.
async fn answer(
    mut stream: TcpStream,
    recorded: &Mutex<Vec<Received>>,
    route: &Route,
) -> std::io::Result<()> {
    let (read, mut write) = stream.split();
    let mut read = BufReader::new(read);
    let mut line = String::new();
    if read.read_line(&mut line).await? == 0 {
        return Ok(());
    }
    let path = line.split(' ').nth(1).unwrap_or_default().to_owned();
    let mut authorization = None;
    let mut length = 0usize;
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
            if name.eq_ignore_ascii_case("authorization") {
                authorization = Some(value.trim().to_owned());
            } else if name.eq_ignore_ascii_case("content-length") {
                length = value.trim().parse().unwrap_or(0);
            }
        }
    }
    let mut body = vec![0; length];
    read.read_exact(&mut body).await?;
    let reply = route(&path, authorization.as_deref());
    recorded.lock().unwrap().push(Received {
        path,
        authorization,
    });
    let (status, body) = match reply {
        Reply::Answer(status, body) => (status, body),
        Reply::After(gate, status, body) => {
            gate.acquire().await.unwrap().forget();
            (status, body)
        }
        Reply::Stall => {
            std::future::pending::<()>().await;
            return Ok(());
        }
    };
    write
        .write_all(
            format!(
                "HTTP/1.1 {status} X\r\ncontent-type: application/octet-stream\r\n\
                 x-atomic-min-version: 0.16.2\r\ncontent-length: {}\r\nconnection: close\r\n\r\n",
                body.len()
            )
            .as_bytes(),
        )
        .await?;
    write.write_all(&body).await?;
    write.shutdown().await
}

// The sidecar.

/// A temporary directory holding a configuration directory whose identity
/// store's default identity is [`SIDECAR_IDENTITY`], a parent for the working
/// copy, and room for a socket.
struct Fixture {
    dir: TempDir,
    config_dir: PathBuf,
    path: PathBuf,
    socket: PathBuf,
    identity: Identity,
}

impl Fixture {
    fn new() -> Self {
        let dir = TempDir::new().unwrap();
        let root = dir.path().canonicalize().unwrap();
        let config_dir = root.join("config");
        std::fs::create_dir(&config_dir).unwrap();
        std::env::set_var(CONFIG_DIR_VAR, &config_dir);
        let identity = add_identity(&config_dir, SIDECAR_IDENTITY, true);
        std::fs::create_dir(root.join("workspace")).unwrap();
        Fixture {
            path: root.join("workspace").join("project"),
            socket: root.join("atomicd.sock"),
            config_dir,
            identity,
            dir,
        }
    }

    /// Writes `config.toml` with one single-tenant default profile at `url`.
    fn server(&self, url: &str) {
        std::fs::write(
            self.config_dir.join("config.toml"),
            format!(
                "default_server = \"stub\"\n\n[servers.stub]\nurl = \"{url}\"\n\
                 default_org = \"{ORG}\"\nsingle_tenant = true\n"
            ),
        )
        .unwrap();
    }

    fn marker(&self) -> PathBuf {
        marker_path(&self.path).unwrap()
    }

    async fn start(&self) -> Running {
        self.start_with(DEFAULT_CLONE_TIMEOUT).await
    }

    async fn start_with(&self, clone_timeout: Duration) -> Running {
        let settings = ServeSettings {
            socket: self.socket.clone(),
            repository: self.path.clone(),
            identity: None,
            clone_timeout,
        };
        let sidecar = server::bind(&settings).unwrap();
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

    /// Asserts nothing is left at the working copy's path or the marker's.
    fn assert_nothing_left(&self) {
        assert!(
            std::fs::symlink_metadata(&self.path).is_err(),
            "the working copy's path is still there"
        );
        assert!(
            std::fs::symlink_metadata(self.marker()).is_err(),
            "the marker is still there"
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

    async fn start_clone(&self, view: &str) {
        let state = self
            .setup()
            .start_clone(versioned(StartCloneRequest {
                workspace: WORKSPACE.into(),
                project: PROJECT.into(),
                view: view.into(),
            }))
            .await
            .unwrap()
            .into_inner();
        assert_eq!(state.phase, Phase::Cloning as i32, "{state:?}");
    }

    /// Polls GetSetupState until `done` says the state is the one wanted.
    async fn poll(&self, what: &str, done: impl Fn(&SetupState) -> bool) -> SetupState {
        let polled = tokio::time::timeout(WAIT, async {
            loop {
                let state = self.state().await;
                if done(&state) {
                    return state;
                }
                tokio::time::sleep(Duration::from_millis(5)).await;
            }
        })
        .await;
        polled.unwrap_or_else(|_| panic!("the sidecar never reached {what}"))
    }

    async fn wait_for(&self, phase: Phase) -> SetupState {
        self.poll(&format!("{phase:?}"), |state| state.phase == phase as i32)
            .await
    }

    /// Clones `view` and waits for the clone to end, in either phase.
    async fn clone_view(&self, view: &str) -> SetupState {
        self.start_clone(view).await;
        self.poll("the end of the clone", |state| {
            state.phase != Phase::Cloning as i32
        })
        .await
    }

    async fn resolve(&self, path: &Path) -> RepositoryRef {
        DaemonServiceClient::new(self.channel.clone())
            .resolve_repository(versioned(ResolveRepositoryRequest {
                path: path.to_string_lossy().into_owned(),
            }))
            .await
            .unwrap()
            .into_inner()
            .repository
            .unwrap()
    }

    async fn views(&self, repository: &RepositoryRef) -> Vec<ViewInfo> {
        ViewServiceClient::new(self.channel.clone())
            .list_views(versioned(ListViewsRequest {
                repository: Some(repository.clone()),
                include_details: true,
            }))
            .await
            .unwrap()
            .into_inner()
            .views
    }

    async fn stop(self) {
        drop(self.channel);
        self.stop.send(()).unwrap();
        self.task.await.unwrap().unwrap();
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

/// The reason and message of a failed clone.
fn failure(state: &SetupState) -> (Reason, String) {
    assert_eq!(state.phase, Phase::Unconfigured as i32, "{state:?}");
    let failure = state.last_failure.clone().expect("a last_failure");
    (Reason::try_from(failure.reason).unwrap(), failure.message)
}

/// Asserts the working copy at `path` holds exactly `files`.
fn assert_files(path: &Path, files: &[(&str, &str)]) {
    for (name, content) in files {
        assert_eq!(
            std::fs::read_to_string(path.join(name)).unwrap(),
            *content,
            "{name}"
        );
    }
    let mut on_disk: Vec<String> = std::fs::read_dir(path)
        .unwrap()
        .map(|entry| entry.unwrap().file_name().to_string_lossy().into_owned())
        .filter(|name| name != ".atomic")
        .collect();
    on_disk.sort();
    let mut wanted: Vec<String> = files.iter().map(|(name, _)| (*name).to_owned()).collect();
    wanted.sort();
    assert_eq!(on_disk, wanted);
}

/// The view named `name` in `views`.
fn view<'a>(views: &'a [ViewInfo], name: &str) -> Option<&'a ViewInfo> {
    views.iter().find(|view| view.name == name)
}

// Logs. Clones run on the blocking pool, outside any subscriber a test sets
// for its own thread, so this binary's logs go to one global subscriber.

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

impl Captured {
    fn take(&self) -> String {
        String::from_utf8(std::mem::take(&mut *self.0.lock().unwrap())).unwrap()
    }
}

fn logs() -> &'static Captured {
    static LOGS: OnceLock<Captured> = OnceLock::new();
    LOGS.get_or_init(|| {
        let captured = Captured::default();
        let writer = captured.clone();
        tracing::subscriber::set_global_default(
            tracing_subscriber::fmt()
                .with_writer(move || writer.clone())
                .with_ansi(false)
                .finish(),
        )
        .unwrap();
        captured
    })
}

// Success (§12.5, §12.11).

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_clone_of_main_is_ready_with_its_files_origin_and_view() {
    let fixture = Fixture::new();
    let stub = Stub::serving(remote(fixture.dir.path(), false), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let state = running.clone_view("main").await;
    assert_eq!(state.phase, Phase::Ready as i32, "{state:?}");
    let choice = state.choice.unwrap();
    assert_eq!(choice.workspace, WORKSPACE);
    assert_eq!(choice.project, PROJECT);
    assert_eq!(choice.view, "main");
    assert_eq!(choice.project_url, stub.project_url());

    assert_files(&fixture.path, &MAIN_FILES);
    assert!(std::fs::symlink_metadata(fixture.marker()).is_err());
    let repo = Repository::open(&fixture.path).unwrap();
    assert_eq!(repo.get_remote("origin").unwrap().url, stub.project_url());
    drop(repo);

    let repository = running.resolve(&fixture.path).await;
    let status = RepositoryQueryServiceClient::new(running.channel.clone())
        .status(versioned(StatusRequest {
            repository: Some(repository.clone()),
            options: None,
        }))
        .await
        .unwrap()
        .into_inner();
    assert_eq!(status.view, "main");
    assert!(status.files.is_empty(), "{status:?}");
    assert_eq!(
        (
            status.modified_count,
            status.deleted_count,
            status.untracked_count,
            status.added_count,
            status.conflicted_count
        ),
        (0, 0, 0, 0, 0),
        "{status:?}"
    );
    let views = running.views(&repository).await;
    let main = view(&views, "main").unwrap();
    assert!(main.current, "{views:?}");
    assert_eq!(main.scope, ViewScope::Shared as i32);
    assert_eq!(main.change_count, 2, "{views:?}");

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn every_request_carries_a_token_signed_by_the_sidecars_identity() {
    let fixture = Fixture::new();
    let stub = Stub::serving(remote(fixture.dir.path(), false), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;
    assert_eq!(running.clone_view("main").await.phase, Phase::Ready as i32);
    running.stop().await;

    let received = stub.received();
    let paths: Vec<&str> = received.iter().map(|r| r.path.as_str()).collect();
    assert!(paths.contains(&views_path().as_str()), "{paths:?}");
    assert!(paths.contains(&code_path().as_str()), "{paths:?}");
    for request in &received {
        let authorization = request.authorization.as_deref().unwrap_or_else(|| {
            panic!("{} was sent without a token", request.path);
        });
        let token = authorization
            .strip_prefix("Bearer ")
            .unwrap_or_else(|| panic!("not a bearer token: {authorization}"));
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
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn progress_names_each_step_and_the_change_counts() {
    let fixture = Fixture::new();
    let remote = remote(fixture.dir.path(), false);
    let gates: [Arc<Semaphore>; 3] = std::array::from_fn(|_| Arc::new(Semaphore::new(0)));
    let inventories = AtomicUsize::new(0);
    let stub = {
        let gates = gates.clone();
        Stub::start(move |path, _| {
            if path == views_path() {
                // The first is the view check, the second the convergence
                // check.
                let gate = match inventories.fetch_add(1, Ordering::SeqCst) {
                    0 => gates[0].clone(),
                    _ => gates[2].clone(),
                };
                Reply::After(gate, 200, remote.inventory.clone().into_bytes())
            } else if path == code_path() {
                Reply::After(gates[1].clone(), 200, remote.pack.clone())
            } else {
                Reply::Answer(404, Vec::new())
            }
        })
        .await
    };
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let seen = Arc::new(Mutex::new(Vec::<String>::new()));
    let step = |name: &'static str| {
        let seen = seen.clone();
        move |state: &SetupState| {
            if let Some(progress) = &state.progress {
                let mut seen = seen.lock().unwrap();
                if seen.last() != Some(&progress.step) {
                    seen.push(progress.step.clone());
                }
            }
            state.progress.as_ref().is_some_and(|p| p.step == name)
        }
    };

    running.start_clone("main").await;
    let connecting = running.poll(STEP_CONNECTING, step(STEP_CONNECTING)).await;
    assert_eq!(connecting.phase, Phase::Cloning as i32);
    gates[0].add_permits(1);
    running.poll(STEP_FETCHING, step(STEP_FETCHING)).await;
    gates[1].add_permits(1);
    let configuring = running.poll(STEP_CONFIGURING, step(STEP_CONFIGURING)).await;
    let progress = configuring.progress.unwrap();
    assert_eq!((progress.changes_done, progress.changes_total), (2, 2));
    gates[2].add_permits(1);
    running.wait_for(Phase::Ready).await;
    running.stop().await;

    // Whatever was seen between the gates came in the documented order.
    let order = [
        STEP_CONNECTING,
        STEP_FETCHING,
        STEP_SAVING,
        STEP_APPLYING,
        STEP_MATERIALIZING,
        STEP_CONFIGURING,
    ];
    let seen = seen.lock().unwrap().clone();
    let positions: Vec<usize> = seen
        .iter()
        .map(|step| order.iter().position(|known| known == step).unwrap())
        .collect();
    assert!(positions.windows(2).all(|w| w[0] < w[1]), "{seen:?}");
}

// The scaffold view (R10).

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_remote_with_only_main_leaves_no_local_dev() {
    let fixture = Fixture::new();
    let stub = Stub::serving(remote(fixture.dir.path(), false), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    assert_eq!(running.clone_view("main").await.phase, Phase::Ready as i32);
    let repository = running.resolve(&fixture.path).await;
    let views = running.views(&repository).await;
    assert!(view(&views, "dev").is_none(), "{views:?}");
    assert!(
        view(&views, "atomic-clone-scaffold-park").is_none(),
        "{views:?}"
    );

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_remote_dev_that_is_a_draft_of_main_is_cloned_as_one() {
    let fixture = Fixture::new();
    let stub = Stub::serving(remote(fixture.dir.path(), true), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let state = running.clone_view("dev").await;
    assert_eq!(state.phase, Phase::Ready as i32, "{state:?}");
    assert_eq!(state.choice.unwrap().view, "dev");
    let mut files = MAIN_FILES.to_vec();
    files.push(DEV_FILE);
    assert_files(&fixture.path, &files);

    let repository = running.resolve(&fixture.path).await;
    let views = running.views(&repository).await;
    let dev = view(&views, "dev").unwrap();
    assert!(dev.current, "{views:?}");
    assert_eq!(dev.scope, ViewScope::Draft as i32, "{views:?}");
    assert_eq!(dev.parent.as_deref(), Some("main"), "{views:?}");
    let main = view(&views, "main").unwrap();
    assert_eq!(main.scope, ViewScope::Shared as i32, "{views:?}");
    assert!(
        view(&views, "atomic-clone-scaffold-park").is_none(),
        "{views:?}"
    );

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_draft_named_like_the_parking_view_is_cloned() {
    const PARK: &str = "atomic-clone-scaffold-park";
    let fixture = Fixture::new();
    let stub = Stub::serving(remote_with_draft(fixture.dir.path(), Some(PARK)), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let state = running.clone_view(PARK).await;
    assert_eq!(state.phase, Phase::Ready as i32, "{state:?}");
    let repository = running.resolve(&fixture.path).await;
    let views = running.views(&repository).await;
    let draft = view(&views, PARK).unwrap();
    assert!(draft.current, "{views:?}");
    assert_eq!(draft.scope, ViewScope::Draft as i32, "{views:?}");
    assert_eq!(draft.parent.as_deref(), Some("main"), "{views:?}");
    assert!(
        !views
            .iter()
            .any(|view| view.name.starts_with(&format!("{PARK}-"))),
        "{views:?}"
    );

    running.stop().await;
}

// Failures (§12.2, §12.5).

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn an_unlisted_view_is_not_found_naming_the_views_and_leaves_nothing() {
    let fixture = Fixture::new();
    let stub = Stub::serving(remote(fixture.dir.path(), true), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let (reason, message) = failure(&running.clone_view("feature").await);
    assert_eq!(reason, Reason::NotFound, "{message}");
    assert!(message.contains("'feature'"), "{message}");
    assert!(message.contains("dev, main"), "{message}");
    fixture.assert_nothing_left();
    let paths: Vec<String> = stub.received().into_iter().map(|r| r.path).collect();
    assert!(!paths.contains(&code_path()), "{paths:?}");

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_401_on_code_is_auth_and_leaves_nothing() {
    let fixture = Fixture::new();
    let stub = Stub::serving(
        remote(fixture.dir.path(), false),
        Some((401, b"unauthorized".to_vec())),
    )
    .await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let (reason, message) = failure(&running.clone_view("main").await);
    assert_eq!(reason, Reason::Auth, "{message}");
    assert!(message.contains(SIDECAR_IDENTITY), "{message}");
    fixture.assert_nothing_left();

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_closed_port_is_offline_and_leaves_nothing() {
    let fixture = Fixture::new();
    let port = {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        listener.local_addr().unwrap().port()
    };
    fixture.server(&format!("http://127.0.0.1:{port}"));
    let running = fixture.start().await;

    let (reason, message) = failure(&running.clone_view("main").await);
    assert_eq!(reason, Reason::Offline, "{message}");
    fixture.assert_nothing_left();

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_stub_that_stalls_on_code_is_timeout_and_leaves_nothing() {
    let fixture = Fixture::new();
    let remote = remote(fixture.dir.path(), false);
    let stub = Stub::start(move |path, _| {
        if path == views_path() {
            Reply::Answer(200, remote.inventory.clone().into_bytes())
        } else if path == code_path() {
            Reply::Stall
        } else {
            Reply::Answer(404, Vec::new())
        }
    })
    .await;
    fixture.server(&stub.url());
    let running = fixture.start_with(Duration::from_secs(1)).await;

    let (reason, message) = failure(&running.clone_view("main").await);
    assert_eq!(reason, Reason::Timeout, "{message}");
    fixture.assert_nothing_left();

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_change_that_fails_to_save_is_clone_and_leaves_nothing() {
    let fixture = Fixture::new();
    let mut remote = remote(fixture.dir.path(), false);
    // Corrupt every change object: its bytes no longer hash to its key.
    let mut pack = SyncPack::decode(&remote.pack).unwrap();
    for object in &mut pack.objects {
        if object.family == ObjectFamily::Change {
            object.bytes = b"not a change".to_vec();
        }
    }
    remote.pack = pack.encode().unwrap();
    let stub = Stub::serving(remote, None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let (reason, message) = failure(&running.clone_view("main").await);
    assert_eq!(reason, Reason::Clone, "{message}");
    fixture.assert_nothing_left();

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn an_existing_empty_directory_is_cloned_into() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    let stub = Stub::serving(remote(fixture.dir.path(), false), None).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    assert_eq!(running.clone_view("main").await.phase, Phase::Ready as i32);
    assert_files(&fixture.path, &MAIN_FILES);

    running.stop().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn an_existing_empty_directory_is_kept_and_emptied_on_a_failure() {
    let fixture = Fixture::new();
    std::fs::create_dir(&fixture.path).unwrap();
    let stub = Stub::serving(remote(fixture.dir.path(), false), Some((401, Vec::new()))).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let (reason, _) = failure(&running.clone_view("main").await);
    assert_eq!(reason, Reason::Auth);
    assert!(fixture.path.is_dir());
    assert_eq!(std::fs::read_dir(&fixture.path).unwrap().count(), 0);
    assert!(std::fs::symlink_metadata(fixture.marker()).is_err());

    running.stop().await;
}

// Secrets (§12.10).

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn no_failure_message_or_log_line_carries_the_token() {
    let logs = logs();
    logs.take();
    let fixture = Fixture::new();
    let remote = remote(fixture.dir.path(), false);
    // Every refusal echoes the request's Authorization header back.
    let stub = Stub::start(move |path, authorization| {
        if path == views_path() {
            Reply::Answer(200, remote.inventory.clone().into_bytes())
        } else {
            let echoed = format!("you sent {}", authorization.unwrap_or_default());
            Reply::Answer(500, echoed.into_bytes())
        }
    })
    .await;
    fixture.server(&stub.url());
    let running = fixture.start().await;
    let (reason, message) = failure(&running.clone_view("main").await);
    running.stop().await;
    assert_eq!(reason, Reason::Remote, "{message}");
    let received = stub.received();
    let code = received.iter().find(|r| r.path == code_path()).unwrap();
    let token = code
        .authorization
        .as_deref()
        .and_then(|header| header.strip_prefix("Bearer "))
        .unwrap()
        .to_owned();

    let logged = logs.take();
    assert!(logged.contains("REASON_REMOTE"), "{logged}");
    let signature = token.rsplit('.').next().unwrap();
    for text in [&message, &logged] {
        assert!(!text.contains(&token), "{text}");
        assert!(!text.contains(signature), "{text}");
        assert!(!text.contains("Bearer ey"), "{text}");
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[serial]
async fn a_remote_view_name_carrying_the_token_is_scrubbed_from_not_found() {
    let fixture = Fixture::new();
    // The inventory names a view after the request's own token.
    let stub = Stub::start(move |path, authorization| {
        if path == views_path() {
            let token = authorization.unwrap_or_default().replace("Bearer ", "");
            Reply::Answer(
                200,
                format!("main\tshared\t-\t2\t-\n{token}\tshared\t-\t0\t-\n").into_bytes(),
            )
        } else {
            Reply::Answer(404, Vec::new())
        }
    })
    .await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let (reason, message) = failure(&running.clone_view("feature").await);
    running.stop().await;
    assert_eq!(reason, Reason::NotFound, "{message}");
    let token = stub.received()[0]
        .authorization
        .as_deref()
        .and_then(|header| header.strip_prefix("Bearer "))
        .unwrap()
        .to_owned();
    let signature = token.rsplit('.').next().unwrap();
    assert!(message.contains("main"), "{message}");
    assert!(!message.contains(&token), "{message}");
    assert!(!message.contains(signature), "{message}");
}
