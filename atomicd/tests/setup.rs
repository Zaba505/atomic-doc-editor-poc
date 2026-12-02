//! atomicd's setup service, served in-process on a socket in a temporary
//! directory and called with its generated client (docs/sidecar.md §12.2,
//! §12.11).
//!
//! Each test writes a `config.toml` into its own temporary
//! `ATOMIC_CONFIG_DIR`, whose server profile is a stub on 127.0.0.1 with
//! `single_tenant = true`, so the org URL is the stub's own address. Nothing
//! here contacts atomic.storage.
//!
//! `ATOMIC_CONFIG_DIR` is process-wide, so every test runs serialised.

// tonic's Status is the error of every call; boxing it would only add noise.
#![allow(clippy::result_large_err)]

mod common;

use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use atomic_identity::Identity;
use atomic_repository::Repository;
use atomicd::check::{effective_uid, CONTRACT_VERSION, CONTRACT_VERSION_KEY};
use atomicd::config::{ServeSettings, CONFIG_DIR_VAR, DEFAULT_CLONE_TIMEOUT};
use atomicd::health::connect;
use atomicd::server;
use atomicd::setup::proto::setup_service_client::SetupServiceClient;
use atomicd::setup::proto::{
    GetSetupStateRequest, ListProjectsRequest, ListRemoteViewsRequest, ListWorkspacesRequest,
    Phase, StartCloneRequest,
};
use atomicd::setup::{ALREADY_CONFIGURED, MAX_REMOTE_TEXT_BYTES};
use data_encoding::BASE64URL_NOPAD;
use serial_test::serial;
use tempfile::TempDir;
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::oneshot;
use tokio::task::JoinHandle;
use tonic::metadata::MetadataValue;
use tonic::transport::Channel;
use tonic::{Code, Request, Status};

use common::{add_identity, SIDECAR_IDENTITY};

/// The org every profile here names.
const ORG: &str = "acme";

/// A password a profile URL carries, which no message may repeat.
const PASSWORD: &str = "hunter2";

// The stub.

/// What the stub answers one request with.
enum Reply {
    /// A status, a content type and a body.
    Answer(u16, &'static str, String),
    /// Nothing, ever: the connection stays open and silent.
    Stall,
}

/// Answers a request for a path, given the request's `Authorization` header.
type Route = dyn Fn(&str, Option<&str>) -> Reply + Send + Sync;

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

    /// The stub answering atomic.storage's three listing calls.
    async fn storage() -> Stub {
        Stub::start(|path, _| match path {
            "/workspaces" => ok_json(
                r#"[{"id":"00000000-0000-0000-0000-000000000002","tenantId":"00000000-0000-0000-0000-000000000009","name":"Zeta","slug":"zeta","description":null,"ownerId":"00000000-0000-0000-0000-000000000009","visibility":"private","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"},
                    {"id":"00000000-0000-0000-0000-000000000001","tenantId":"00000000-0000-0000-0000-000000000009","name":"Docs","slug":"docs","description":"the docs","ownerId":"00000000-0000-0000-0000-000000000009","visibility":"public","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"}]"#,
            ),
            "/workspaces/docs/projects" => ok_json(
                r#"[{"id":"00000000-0000-0000-0000-000000000004","workspaceId":"00000000-0000-0000-0000-000000000001","name":"Manual","slug":"manual","description":null,"defaultView":"main","visibility":"private","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"},
                    {"id":"00000000-0000-0000-0000-000000000003","workspaceId":"00000000-0000-0000-0000-000000000001","name":"Handbook","slug":"handbook","description":"how we work","defaultView":"dev","visibility":"public","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-01T00:00:00Z"}]"#,
            ),
            "/workspaces/docs/projects/handbook/refs/views" => Reply::Answer(
                200,
                "text/plain",
                "main\tshared\t-\t7\t-\ndev\tdraft\tmain\t9\t-\n".to_owned(),
            ),
            _ => Reply::Answer(404, "application/json", not_found()),
        })
        .await
    }

    /// A stub that answers every request with `status` and `body`.
    async fn always(status: u16, content_type: &'static str, body: String) -> Stub {
        Stub::start(move |_, _| Reply::Answer(status, content_type, body.clone())).await
    }

    fn url(&self) -> String {
        format!("http://127.0.0.1:{}", self.port)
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

fn ok_json(data: &str) -> Reply {
    Reply::Answer(
        200,
        "application/json",
        format!(r#"{{"success":true,"data":{data}}}"#),
    )
}

fn not_found() -> String {
    r#"{"success":false,"error":{"code":"NOT_FOUND","message":"no such thing"}}"#.to_owned()
}

/// Reads one HTTP/1.1 request without a body from `stream`, records it, and
/// answers as `route` says.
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
            }
        }
    }
    let reply = route(&path, authorization.as_deref());
    recorded.lock().unwrap().push(Received {
        path: path.clone(),
        authorization,
    });
    match reply {
        Reply::Answer(status, content_type, body) => {
            write
                .write_all(
                    format!(
                        "HTTP/1.1 {status} X\r\ncontent-type: {content_type}\r\n\
                         content-length: {}\r\nconnection: close\r\n\r\n{body}",
                        body.len()
                    )
                    .as_bytes(),
                )
                .await?;
            write.shutdown().await
        }
        Reply::Stall => {
            std::future::pending::<()>().await;
            Ok(())
        }
    }
}

/// A port on 127.0.0.1 that nothing listens on.
async fn closed_port() -> u16 {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    listener.local_addr().unwrap().port()
}

// The sidecar.

/// A temporary directory holding a fresh repository, a configuration
/// directory whose identity store's default identity is
/// [`SIDECAR_IDENTITY`], and room for a socket.
struct Fixture {
    _dir: TempDir,
    config_dir: PathBuf,
    repository: PathBuf,
    socket: PathBuf,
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
        drop(Repository::init(&repository).unwrap());
        let repository = repository.canonicalize().unwrap();
        let socket = dir.path().join("atomicd.sock");
        Fixture {
            _dir: dir,
            config_dir,
            repository,
            socket,
            identity,
        }
    }

    /// Writes `config.toml` with one named, default server profile whose
    /// body is `profile`.
    fn profile(&self, profile: &str) {
        std::fs::write(
            self.config_dir.join("config.toml"),
            format!("default_server = \"stub\"\n\n[servers.stub]\n{profile}\n"),
        )
        .unwrap();
    }

    /// A single-tenant profile at `url`, in [`ORG`].
    fn server(&self, url: &str) {
        self.profile(&format!(
            "url = \"{url}\"\ndefault_org = \"{ORG}\"\nsingle_tenant = true"
        ));
    }

    async fn start(&self) -> Running {
        self.start_with(None).await
    }

    async fn start_with(&self, listing_timeout: Option<Duration>) -> Running {
        let settings = ServeSettings {
            socket: self.socket.clone(),
            repository: self.repository.clone(),
            identity: None,
            clone_timeout: DEFAULT_CLONE_TIMEOUT,
        };
        let mut sidecar = server::bind(&settings).unwrap();
        if let Some(timeout) = listing_timeout {
            sidecar = sidecar.with_listing_timeout(timeout);
        }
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

    async fn workspaces(&self) -> Result<atomicd::setup::proto::ListWorkspacesResponse, Status> {
        self.setup()
            .list_workspaces(versioned(ListWorkspacesRequest {}))
            .await
            .map(|response| response.into_inner())
    }

    async fn projects(
        &self,
        workspace: &str,
    ) -> Result<atomicd::setup::proto::ListProjectsResponse, Status> {
        self.setup()
            .list_projects(versioned(ListProjectsRequest {
                workspace: workspace.to_owned(),
            }))
            .await
            .map(|response| response.into_inner())
    }

    async fn views(
        &self,
        workspace: &str,
        project: &str,
    ) -> Result<atomicd::setup::proto::ListRemoteViewsResponse, Status> {
        self.setup()
            .list_remote_views(versioned(ListRemoteViewsRequest {
                workspace: workspace.to_owned(),
                project: project.to_owned(),
            }))
            .await
            .map(|response| response.into_inner())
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

/// Asserts `status` has `code` and a message starting `prefix`, and returns
/// the message.
fn expect(status: &Status, code: Code, prefix: &str) -> String {
    assert_eq!(status.code(), code, "{status:?}");
    assert!(
        status.message().starts_with(prefix),
        "want {prefix}: {}",
        status.message()
    );
    status.message().to_owned()
}

// The checks (§3.3, §3.4).

#[tokio::test]
#[serial]
async fn a_setup_call_without_the_contract_version_is_failed_precondition() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let status = running
        .setup()
        .list_workspaces(Request::new(ListWorkspacesRequest {}))
        .await
        .unwrap_err();
    expect(
        &status,
        Code::FailedPrecondition,
        "atomic:PROTOCOL_VERSION_MISMATCH: ",
    );
    assert!(stub.received().is_empty(), "{:?}", stub.received());

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_setup_call_carrying_credentials_is_permission_denied() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let mut request = versioned(ListWorkspacesRequest {});
    request
        .metadata_mut()
        .insert("authorization", MetadataValue::from_static("Bearer x"));
    let status = running.setup().list_workspaces(request).await.unwrap_err();
    assert_eq!(status.code(), Code::PermissionDenied, "{status:?}");
    assert!(stub.received().is_empty(), "{:?}", stub.received());

    running.stop().await;
}

// The listings (§12.2, §12.4).

#[tokio::test]
#[serial]
async fn list_workspaces_names_the_server_and_sorts_by_slug() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let response = running.workspaces().await.unwrap();

    let server = response.server.unwrap();
    assert_eq!(server.url, stub.url());
    assert_eq!(server.org, ORG);
    assert_eq!(server.identity, SIDECAR_IDENTITY);
    let workspaces: Vec<_> = response
        .workspaces
        .iter()
        .map(|w| (w.slug.as_str(), w.name.as_str(), w.visibility.as_str()))
        .collect();
    assert_eq!(
        workspaces,
        [("docs", "Docs", "public"), ("zeta", "Zeta", "private")]
    );
    let paths: Vec<_> = stub.received().into_iter().map(|r| r.path).collect();
    assert_eq!(paths, ["/workspaces"]);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn the_org_falls_back_to_the_identitys_name() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.profile(&format!("url = \"{}\"\nsingle_tenant = true", stub.url()));
    let running = fixture.start().await;

    let response = running.workspaces().await.unwrap();

    assert_eq!(response.server.unwrap().org, SIDECAR_IDENTITY);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn list_projects_sorts_by_slug_with_the_default_view() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let response = running.projects("docs").await.unwrap();

    let projects: Vec<_> = response
        .projects
        .iter()
        .map(|p| {
            (
                p.slug.as_str(),
                p.name.as_str(),
                p.default_view.as_str(),
                p.visibility.as_str(),
                p.description.as_deref(),
            )
        })
        .collect();
    assert_eq!(
        projects,
        [
            ("handbook", "Handbook", "dev", "public", Some("how we work")),
            ("manual", "Manual", "main", "private", None),
        ]
    );
    let paths: Vec<_> = stub.received().into_iter().map(|r| r.path).collect();
    assert_eq!(paths, ["/workspaces/docs/projects"]);

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn list_remote_views_names_the_project_url_and_sorts_by_name() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let response = running.views("docs", "handbook").await.unwrap();

    assert_eq!(
        response.project_url,
        format!("{}/workspaces/docs/projects/handbook/code", stub.url())
    );
    let views: Vec<_> = response
        .views
        .iter()
        .map(|v| {
            (
                v.name.as_str(),
                v.scope.as_str(),
                v.parent.as_deref(),
                v.change_count,
            )
        })
        .collect();
    assert_eq!(
        views,
        [
            ("dev", "draft", Some("main"), 9),
            ("main", "shared", None, 7)
        ]
    );
    let paths: Vec<_> = stub.received().into_iter().map(|r| r.path).collect();
    assert_eq!(paths, ["/workspaces/docs/projects/handbook/refs/views"]);

    running.stop().await;
}

/// A tracing subscriber's output, collected.
#[derive(Clone, Default)]
struct Captured(Arc<Mutex<Vec<u8>>>);

impl std::io::Write for Captured {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(buf);
        Ok(buf.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

impl Captured {
    fn text(&self) -> String {
        String::from_utf8(self.0.lock().unwrap().clone()).unwrap()
    }
}

/// Every listing authenticates with a token the sidecar's identity signed,
/// and the token appears in no response, no error and no log line (§12.10).
#[tokio::test]
#[serial]
async fn every_listing_sends_a_token_signed_by_the_sidecars_identity() {
    let captured = Captured::default();
    let writer = captured.clone();
    let _guard = tracing::subscriber::set_default(
        tracing_subscriber::fmt()
            .with_writer(move || writer.clone())
            .with_ansi(false)
            .finish(),
    );

    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let mut answers = vec![
        format!("{:?}", running.workspaces().await.unwrap()),
        format!("{:?}", running.projects("docs").await.unwrap()),
        format!("{:?}", running.views("docs", "handbook").await.unwrap()),
        format!("{:?}", running.projects("missing").await.unwrap_err()),
    ];
    let unauthorized = Stub::always(401, "application/json", String::new()).await;
    fixture.server(&unauthorized.url());
    answers.push(format!("{:?}", running.workspaces().await.unwrap_err()));
    answers.push(format!(
        "{:?}",
        running.views("docs", "handbook").await.unwrap_err()
    ));
    running.stop().await;

    let received: Vec<_> = stub
        .received()
        .into_iter()
        .chain(unauthorized.received())
        .collect();
    assert_eq!(received.len(), 6, "{received:?}");
    let logs = captured.text();
    assert!(
        logs.contains("/atomicd.setup.v1.SetupService/ListWorkspaces"),
        "{logs}"
    );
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

        for text in answers.iter().chain([&logs]) {
            assert!(!text.contains(token), "{text}");
            assert!(!text.contains(segments[2]), "{text}");
        }
    }
    for text in answers.iter().chain([&logs]) {
        assert!(!text.contains("Bearer"), "{text}");
    }
}

// Configuration errors (§12.4).

#[tokio::test]
#[serial]
async fn a_profile_without_a_url_is_config_with_the_clis_hint() {
    let fixture = Fixture::new();
    fixture.profile(&format!("default_org = \"{ORG}\""));
    let running = fixture.start().await;

    let status = running.workspaces().await.unwrap_err();

    let message = expect(&status, Code::FailedPrecondition, "atomicd:CONFIG: ");
    assert!(message.contains("atomic identity register"), "{message}");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_missing_config_toml_is_config_with_the_clis_hint() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let status = running.workspaces().await.unwrap_err();

    let message = expect(&status, Code::FailedPrecondition, "atomicd:CONFIG: ");
    assert!(message.contains("atomic identity register"), "{message}");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_url_with_a_user_name_or_password_is_config_without_the_password() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    let running = fixture.start().await;

    for userinfo in [format!("alice:{PASSWORD}@"), "alice@".to_owned()] {
        fixture.server(&format!("http://{userinfo}127.0.0.1:{}", stub.port));
        let status = running.workspaces().await.unwrap_err();
        let message = expect(&status, Code::FailedPrecondition, "atomicd:CONFIG: ");
        assert!(message.contains("user name or a password"), "{message}");
        assert!(!message.contains(PASSWORD), "{message}");
        assert!(!message.contains("alice"), "{message}");
    }
    assert!(stub.received().is_empty(), "{:?}", stub.received());

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_profile_bound_to_another_identity_is_config_naming_both() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.profile(&format!(
        "url = \"{}\"\ndefault_org = \"{ORG}\"\nsingle_tenant = true\nidentity = \"someone-else\"",
        stub.url()
    ));
    let running = fixture.start().await;

    let status = running.workspaces().await.unwrap_err();

    let message = expect(&status, Code::FailedPrecondition, "atomicd:CONFIG: ");
    assert!(message.contains("'someone-else'"), "{message}");
    assert!(
        message.contains(&format!("'{SIDECAR_IDENTITY}'")),
        "{message}"
    );
    assert!(stub.received().is_empty(), "{:?}", stub.received());

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_profile_bound_to_the_sidecars_identity_is_served() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.profile(&format!(
        "url = \"{}\"\ndefault_org = \"{ORG}\"\nsingle_tenant = true\nidentity = \"{SIDECAR_IDENTITY}\"",
        stub.url()
    ));
    let running = fixture.start().await;

    running.workspaces().await.unwrap();

    running.stop().await;
}

// Input rules (§12.10).

#[tokio::test]
#[serial]
async fn a_bad_slug_is_invalid_argument_before_any_network_call() {
    let fixture = Fixture::new();
    let stub = Stub::storage().await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let long = "a".repeat(101);
    for slug in [
        "", ".", "..", "a/b", "a?b", "a#b", "a@b", "a%2f", "a b", &long,
    ] {
        let status = running.projects(slug).await.unwrap_err();
        expect(
            &status,
            Code::InvalidArgument,
            "atomicd:INVALID_ARGUMENT: workspace ",
        );
        let status = running.views(slug, "handbook").await.unwrap_err();
        expect(
            &status,
            Code::InvalidArgument,
            "atomicd:INVALID_ARGUMENT: workspace ",
        );
        let status = running.views("docs", slug).await.unwrap_err();
        expect(
            &status,
            Code::InvalidArgument,
            "atomicd:INVALID_ARGUMENT: project ",
        );
    }
    assert!(stub.received().is_empty(), "{:?}", stub.received());

    running.stop().await;
}

// Remote errors (§12.2's table).

#[tokio::test]
#[serial]
async fn a_401_or_403_is_auth_naming_the_server_and_the_identity() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    for status in [401, 403] {
        let stub = Stub::always(
            status,
            "application/json",
            r#"{"success":false,"error":{"code":"AUTH","message":"remote words"}}"#.to_owned(),
        )
        .await;
        fixture.server(&stub.url());
        for result in [
            running.workspaces().await.map(|_| ()),
            running.projects("docs").await.map(|_| ()),
            running.views("docs", "handbook").await.map(|_| ()),
        ] {
            let status = result.unwrap_err();
            let message = expect(&status, Code::Unauthenticated, "atomicd:AUTH: ");
            assert!(message.contains(&stub.url()), "{message}");
            assert!(message.contains(SIDECAR_IDENTITY), "{message}");
            assert!(!message.contains("remote words"), "{message}");
        }
    }

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_closed_port_is_offline() {
    let fixture = Fixture::new();
    fixture.server(&format!("http://127.0.0.1:{}", closed_port().await));
    let running = fixture.start().await;

    for result in [
        running.workspaces().await.map(|_| ()),
        running.projects("docs").await.map(|_| ()),
        running.views("docs", "handbook").await.map(|_| ()),
    ] {
        expect(&result.unwrap_err(), Code::Unavailable, "atomicd:OFFLINE: ");
    }

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_stub_that_never_answers_is_offline_within_the_bound() {
    let fixture = Fixture::new();
    let stub = Stub::start(|_, _| Reply::Stall).await;
    fixture.server(&stub.url());
    let bound = Duration::from_millis(500);
    let running = fixture.start_with(Some(bound)).await;

    for call in 0..3 {
        let started = Instant::now();
        let result = match call {
            0 => running.workspaces().await.map(|_| ()),
            1 => running.projects("docs").await.map(|_| ()),
            _ => running.views("docs", "handbook").await.map(|_| ()),
        };
        let elapsed = started.elapsed();
        expect(&result.unwrap_err(), Code::Unavailable, "atomicd:OFFLINE: ");
        assert!(elapsed >= bound, "{call}: {elapsed:?}");
        assert!(elapsed < bound * 10, "{call}: {elapsed:?}");
    }
    assert_eq!(stub.received().len(), 3, "{:?}", stub.received());

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_404_is_not_found() {
    let fixture = Fixture::new();
    let stub = Stub::always(404, "application/json", not_found()).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    for result in [
        running.workspaces().await.map(|_| ()),
        running.projects("docs").await.map(|_| ()),
        running.views("docs", "handbook").await.map(|_| ()),
    ] {
        expect(&result.unwrap_err(), Code::NotFound, "atomicd:NOT_FOUND: ");
    }

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn another_status_is_remote_redacted_and_cut_to_500_bytes() {
    let fixture = Fixture::new();
    let leak = format!("see http://alice:{PASSWORD}@elsewhere.example/x ");
    let body = format!("{leak}{}", "y".repeat(2000));
    let stub = Stub::always(500, "text/plain", body).await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let status = running.views("docs", "handbook").await.unwrap_err();

    let message = expect(&status, Code::Unknown, "atomicd:REMOTE: ");
    assert!(!message.contains(PASSWORD), "{message}");
    assert!(!message.contains("alice"), "{message}");
    assert!(message.contains("http://elsewhere.example/x"), "{message}");
    let remote_text = &message[message.find("HTTP error 500").unwrap()..];
    assert!(
        remote_text.len() <= MAX_REMOTE_TEXT_BYTES,
        "{} bytes",
        remote_text.len()
    );
    assert!(message.len() < MAX_REMOTE_TEXT_BYTES + 200, "{message}");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn a_token_the_remote_echoes_never_reaches_the_caller() {
    let fixture = Fixture::new();
    let stub = Stub::start(|_, authorization| {
        let echoed = authorization.unwrap_or_default();
        Reply::Answer(
            500,
            "text/plain",
            format!("you sent {echoed}; again: {echoed}"),
        )
    })
    .await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let status = running.views("docs", "handbook").await.unwrap_err();

    let message = expect(&status, Code::Unknown, "atomicd:REMOTE: ");
    let received = stub.received();
    let token = received[0]
        .authorization
        .as_deref()
        .and_then(|value| value.strip_prefix("Bearer "))
        .unwrap();
    for part in std::iter::once(token).chain(token.split('.').skip(1)) {
        assert!(!message.contains(part), "{message}");
    }

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn another_status_from_storage_is_remote_with_its_message() {
    let fixture = Fixture::new();
    let stub = Stub::always(
        418,
        "application/json",
        r#"{"success":false,"error":{"code":"TEAPOT","message":"short and stout"}}"#.to_owned(),
    )
    .await;
    fixture.server(&stub.url());
    let running = fixture.start().await;

    let status = running.workspaces().await.unwrap_err();

    let message = expect(&status, Code::Unknown, "atomicd:REMOTE: ");
    assert!(message.contains("short and stout"), "{message}");

    running.stop().await;
}

// GetSetupState and StartClone (§12.2: always READY in this story).

fn add_origin(repository: &Path, url: &str) {
    let repo = Repository::open(repository).unwrap();
    repo.add_remote("origin", url).unwrap();
}

fn current_view(repository: &Path) -> String {
    Repository::open(repository)
        .unwrap()
        .current_view()
        .to_owned()
}

#[tokio::test]
#[serial]
async fn get_setup_state_is_ready_with_the_choice_from_origin() {
    let fixture = Fixture::new();
    add_origin(
        &fixture.repository,
        "https://acme.atomic.example/workspaces/docs/projects/handbook/code",
    );
    let view = current_view(&fixture.repository);
    let running = fixture.start().await;

    let state = running
        .setup()
        .get_setup_state(versioned(GetSetupStateRequest {}))
        .await
        .unwrap()
        .into_inner();

    assert_eq!(state.phase, Phase::Ready as i32);
    assert_eq!(
        state.working_copy,
        fixture.repository.to_string_lossy().as_ref()
    );
    let choice = state.choice.unwrap();
    assert_eq!(choice.workspace, "docs");
    assert_eq!(choice.project, "handbook");
    assert_eq!(choice.view, view);
    assert_eq!(
        choice.project_url,
        "https://acme.atomic.example/workspaces/docs/projects/handbook/code"
    );
    assert!(state.last_failure.is_none());
    assert!(state.progress.is_none());

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn get_setup_state_never_shows_an_origins_userinfo() {
    let fixture = Fixture::new();
    add_origin(
        &fixture.repository,
        &format!(
            "https://alice:{PASSWORD}@acme.atomic.example/workspaces/docs/projects/handbook/code"
        ),
    );
    let running = fixture.start().await;

    let state = running
        .setup()
        .get_setup_state(versioned(GetSetupStateRequest {}))
        .await
        .unwrap()
        .into_inner();

    let choice = state.choice.unwrap();
    assert_eq!(
        choice.project_url,
        "https://acme.atomic.example/workspaces/docs/projects/handbook/code"
    );
    assert_eq!(choice.workspace, "docs");
    assert_eq!(choice.project, "handbook");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn get_setup_state_never_shows_an_origins_query_or_fragment() {
    let fixture = Fixture::new();
    add_origin(
        &fixture.repository,
        "https://acme.atomic.example/workspaces/docs/projects/handbook/code?token=secret#frag",
    );
    let running = fixture.start().await;

    let state = running
        .setup()
        .get_setup_state(versioned(GetSetupStateRequest {}))
        .await
        .unwrap()
        .into_inner();

    let choice = state.choice.unwrap();
    assert_eq!(
        choice.project_url,
        "https://acme.atomic.example/workspaces/docs/projects/handbook/code"
    );
    assert!(!format!("{choice:?}").contains("secret"), "{choice:?}");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn get_setup_state_without_an_origin_has_only_the_view() {
    let fixture = Fixture::new();
    let view = current_view(&fixture.repository);
    let running = fixture.start().await;

    let state = running
        .setup()
        .get_setup_state(versioned(GetSetupStateRequest {}))
        .await
        .unwrap()
        .into_inner();

    assert_eq!(state.phase, Phase::Ready as i32);
    let choice = state.choice.unwrap();
    assert_eq!(choice.view, view);
    assert_eq!(choice.project_url, "");
    assert_eq!(choice.workspace, "");
    assert_eq!(choice.project, "");

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn start_clone_checks_its_fields_before_the_phase() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let long_view = "v".repeat(256);
    for (workspace, project, view, field) in [
        ("", "handbook", "main", "workspace "),
        ("a/b", "handbook", "main", "workspace "),
        ("docs", "..", "main", "project "),
        ("docs", "a b", "main", "project "),
        ("docs", "handbook", "", "view "),
        ("docs", "handbook", "a\nb", "view "),
        ("docs", "handbook", long_view.as_str(), "view "),
    ] {
        let status = running
            .setup()
            .start_clone(versioned(StartCloneRequest {
                workspace: workspace.into(),
                project: project.into(),
                view: view.into(),
            }))
            .await
            .unwrap_err();
        expect(
            &status,
            Code::InvalidArgument,
            &format!("atomicd:INVALID_ARGUMENT: {field}"),
        );
    }

    running.stop().await;
}

#[tokio::test]
#[serial]
async fn start_clone_is_already_configured() {
    let fixture = Fixture::new();
    let running = fixture.start().await;

    let status = running
        .setup()
        .start_clone(versioned(StartCloneRequest {
            workspace: "docs".into(),
            project: "handbook".into(),
            view: "main".into(),
        }))
        .await
        .unwrap_err();

    assert_eq!(status.code(), Code::FailedPrecondition);
    assert_eq!(
        status.message(),
        format!("atomicd:ALREADY_CONFIGURED: {ALREADY_CONFIGURED}")
    );

    running.stop().await;
}
