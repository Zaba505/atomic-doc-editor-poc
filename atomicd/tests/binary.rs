//! The atomicd executable itself: its exit codes, its signal handling and
//! what it writes to stderr. The child gets its environment explicitly, so
//! these tests set no process variable to exercise the binary; they set
//! `ATOMIC_CONFIG_DIR` only so that `Repository::init` in the test process
//! reads a temporary directory, and run serialised for it.

mod common;

use std::os::unix::fs::PermissionsExt;
use std::path::Path;
use std::process::{Command, Output, Stdio};
use std::time::Duration;

use atomic_repository::Repository;
use serial_test::serial;
use tempfile::TempDir;

use common::{add_identity, SIDECAR_IDENTITY};

const ATOMICD: &str = env!("CARGO_BIN_EXE_atomicd");

fn atomicd(args: &[&str], config_dir: Option<&Path>) -> Command {
    let mut command = Command::new(ATOMICD);
    command.args(args).env_clear();
    if let Some(config_dir) = config_dir {
        command.env("ATOMIC_CONFIG_DIR", config_dir);
    }
    command
}

fn stderr(output: &Output) -> String {
    String::from_utf8_lossy(&output.stderr).into_owned()
}

struct Fixture {
    dir: TempDir,
}

impl Fixture {
    fn new() -> Self {
        let dir = TempDir::new().unwrap();
        std::fs::create_dir(dir.path().join("config")).unwrap();
        std::env::set_var("ATOMIC_CONFIG_DIR", dir.path().join("config"));
        add_identity(&dir.path().join("config"), SIDECAR_IDENTITY, true);
        drop(Repository::init(dir.path().join("repo")).unwrap());
        Fixture { dir }
    }

    fn path(&self, name: &str) -> String {
        self.dir.path().join(name).to_str().unwrap().to_owned()
    }

    fn config_dir(&self) -> std::path::PathBuf {
        self.dir.path().join("config")
    }
}

#[test]
#[serial]
fn serve_without_the_config_dir_exits_non_zero_and_leaves_no_socket() {
    let fixture = Fixture::new();
    let (socket, repo) = (fixture.path("atomicd.sock"), fixture.path("repo"));
    let output = atomicd(&["serve", "--socket", &socket, "--repository", &repo], None)
        .output()
        .unwrap();

    assert!(!output.status.success());
    assert!(
        stderr(&output).contains("ATOMIC_CONFIG_DIR"),
        "{}",
        stderr(&output)
    );
    assert!(!Path::new(&socket).exists());
}

#[test]
#[serial]
fn serve_with_a_repository_whose_parent_does_not_exist_exits_non_zero_and_leaves_no_socket() {
    let fixture = Fixture::new();
    let (socket, missing) = (fixture.path("atomicd.sock"), fixture.path("missing/repo"));
    let config_dir = fixture.config_dir();
    let output = atomicd(
        &["serve", "--socket", &socket, "--repository", &missing],
        Some(&config_dir),
    )
    .output()
    .unwrap();

    assert!(!output.status.success());
    assert!(
        stderr(&output).contains("--repository"),
        "{}",
        stderr(&output)
    );
    assert!(!Path::new(&socket).exists());
}

#[test]
fn healthcheck_without_a_sidecar_exits_non_zero() {
    let dir = TempDir::new().unwrap();
    let socket = dir.path().join("atomicd.sock");
    let output = atomicd(&["healthcheck", "--socket", socket.to_str().unwrap()], None)
        .output()
        .unwrap();
    assert!(!output.status.success());
}

#[test]
#[serial]
fn serve_logs_calls_without_paths_and_exits_zero_on_sigterm() {
    serve_then_stop_with("-TERM");
}

#[test]
#[serial]
fn serve_exits_zero_on_sigint() {
    serve_then_stop_with("-INT");
}

fn serve_then_stop_with(signal: &str) {
    let fixture = Fixture::new();
    let (socket, repo) = (fixture.path("atomicd.sock"), fixture.path("repo"));
    let config_dir = fixture.config_dir();
    let child = atomicd(&["serve", "--repository", &repo], Some(&config_dir))
        // The variable stands in for --socket.
        .env("ATOMICD_SOCKET", &socket)
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    let log = wait_healthy_then_stop(child, &socket, signal);
    assert!(log.contains("/atomic.DaemonService/Health"), "{log}");
    assert!(log.contains("code=\"OK\""), "{log}");
    assert!(log.contains("duration_ms="), "{log}");
    assert!(!log.contains(&repo), "a path was logged:\n{log}");
}

/// Waits, bounded, for the sidecar `child` to answer its health check on
/// `socket`, stops it with `signal`, checks that it exited zero and removed
/// its socket, and returns its stderr.
fn wait_healthy_then_stop(mut child: std::process::Child, socket: &str, signal: &str) -> String {
    let mut healthy = false;
    for _ in 0..200 {
        let output = atomicd(&["healthcheck", "--socket", socket], None)
            .output()
            .unwrap();
        if output.status.success() {
            healthy = true;
            break;
        }
        std::thread::sleep(Duration::from_millis(50));
    }
    if !healthy {
        child.kill().unwrap();
        let output = child.wait_with_output().unwrap();
        panic!("the sidecar never reported SERVING:\n{}", stderr(&output));
    }

    let killed = Command::new("kill")
        .args([signal, &child.id().to_string()])
        .status()
        .unwrap();
    assert!(killed.success());

    let output = child.wait_with_output().unwrap();
    let log = stderr(&output);
    assert!(output.status.success(), "{:?}\n{log}", output.status);
    assert!(!Path::new(socket).exists(), "the socket was not removed");
    log
}

// The identity at startup (docs/sidecar.md SD4, §3.7): each refusal exits
// non-zero, names the identity (or says there is no default), and leaves no
// socket; and the store is never written.

/// Runs `atomicd serve` against the fixture's repository with `extra`
/// arguments and `config_dir`, and asserts that it refuses to start with a
/// message containing `names`.
fn assert_serve_refused(fixture: &Fixture, extra: &[&str], config_dir: &Path, names: &str) {
    let (socket, repo) = (fixture.path("atomicd.sock"), fixture.path("repo"));
    let mut args = vec!["serve", "--socket", &socket, "--repository", &repo];
    args.extend_from_slice(extra);
    let output = atomicd(&args, Some(config_dir)).output().unwrap();

    assert!(!output.status.success());
    assert!(stderr(&output).contains(names), "{}", stderr(&output));
    assert!(!Path::new(&socket).exists(), "a socket was left behind");
}

#[test]
#[serial]
fn serve_without_an_identity_store_exits_non_zero() {
    let fixture = Fixture::new();
    std::fs::remove_dir_all(fixture.config_dir().join("identities")).unwrap();
    assert_serve_refused(&fixture, &[], &fixture.config_dir(), "the default identity");
    assert_serve_refused(
        &fixture,
        &["--identity", "agent"],
        &fixture.config_dir(),
        "'agent'",
    );
}

#[test]
#[serial]
fn serve_with_an_identity_that_does_not_exist_exits_non_zero() {
    let fixture = Fixture::new();
    assert_serve_refused(
        &fixture,
        &["--identity", "ghost"],
        &fixture.config_dir(),
        "'ghost'",
    );
}

#[test]
#[serial]
fn serve_without_a_default_identity_exits_non_zero() {
    let fixture = Fixture::new();
    let mut store =
        atomic_identity::IdentityStore::open(&fixture.config_dir().join("identities")).unwrap();
    store.clear_default().unwrap();
    assert_serve_refused(&fixture, &[], &fixture.config_dir(), "no default identity");
}

#[test]
#[serial]
fn serve_with_an_identity_without_a_secret_key_exits_non_zero() {
    let fixture = Fixture::new();
    let store =
        atomic_identity::IdentityStore::open(&fixture.config_dir().join("identities")).unwrap();
    let keypair = atomic_identity::KeyPair::generate();
    store
        .save(&atomic_identity::Identity::new("public-only", &keypair))
        .unwrap();
    assert_serve_refused(
        &fixture,
        &["--identity", "public-only"],
        &fixture.config_dir(),
        "'public-only'",
    );
}

#[test]
#[serial]
fn serve_with_an_empty_config_dir_exits_non_zero_and_leaves_it_empty() {
    let fixture = Fixture::new();
    let empty = fixture.dir.path().join("empty-config");
    std::fs::create_dir(&empty).unwrap();
    assert_serve_refused(&fixture, &[], &empty, "the default identity");
    let entries: Vec<_> = std::fs::read_dir(&empty).unwrap().collect();
    assert!(entries.is_empty(), "the store was written: {entries:?}");
}

fn set_mode(path: &Path, mode: u32) {
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode)).unwrap();
}

#[test]
#[serial]
fn serve_starts_with_a_read_only_identity_store() {
    let fixture = Fixture::new();
    let (socket, repo) = (fixture.path("atomicd.sock"), fixture.path("repo"));
    let config_dir = fixture.config_dir();
    let identities = config_dir.join("identities");
    let store_config = identities.join("config.toml");
    // The modes stop a write for any user but root; the snapshot catches one
    // under any user.
    let before = snapshot(&config_dir);
    set_mode(&store_config, 0o400);
    set_mode(&identities, 0o500);
    set_mode(&config_dir, 0o500);

    let child = atomicd(
        &["serve", "--socket", &socket, "--repository", &repo],
        Some(&config_dir),
    )
    .stderr(Stdio::piped())
    .spawn()
    .unwrap();
    let log = std::panic::catch_unwind(|| wait_healthy_then_stop(child, &socket, "-TERM"));

    // Give the temporary directory back its write bits, so it can be removed.
    set_mode(&config_dir, 0o700);
    set_mode(&identities, 0o700);
    set_mode(&store_config, 0o600);
    if let Err(panic) = log {
        std::panic::resume_unwind(panic);
    }
    assert_eq!(snapshot(&config_dir), before, "the store was written");
}

/// A file's bytes and modification time.
type FileState = (Vec<u8>, std::time::SystemTime);

/// Every file and directory under `dir`, with each file's bytes and
/// modification time, in a stable order.
fn snapshot(dir: &Path) -> Vec<(std::path::PathBuf, Option<FileState>)> {
    let mut entries = Vec::new();
    let mut pending = vec![dir.to_path_buf()];
    while let Some(path) = pending.pop() {
        let metadata = std::fs::symlink_metadata(&path).unwrap();
        if metadata.is_dir() {
            for entry in std::fs::read_dir(&path).unwrap() {
                pending.push(entry.unwrap().path());
            }
            entries.push((path, None));
        } else {
            let contents = std::fs::read(&path).unwrap();
            entries.push((path, Some((contents, metadata.modified().unwrap()))));
        }
    }
    entries.sort_by(|a, b| a.0.cmp(&b.0));
    entries
}

/// Records one change through the sidecar on `socket`, as a caller would.
fn record_through(socket: &str, repo: &str, message: &str) {
    use atomicd::check::{CONTRACT_VERSION, CONTRACT_VERSION_KEY};
    use libatomic::proto::daemon_service_client::DaemonServiceClient;
    use libatomic::proto::repository_mutation_service_client::RepositoryMutationServiceClient;
    use libatomic::proto::{RecordRequest, ResolveRepositoryRequest};
    use tonic::metadata::MetadataValue;

    fn versioned<T>(message: T) -> tonic::Request<T> {
        let mut request = tonic::Request::new(message);
        request.metadata_mut().insert(
            CONTRACT_VERSION_KEY,
            MetadataValue::from_static(CONTRACT_VERSION),
        );
        request
    }

    let runtime = tokio::runtime::Runtime::new().unwrap();
    runtime.block_on(async {
        let channel = atomicd::health::connect(Path::new(socket)).await.unwrap();
        let repository = DaemonServiceClient::new(channel.clone())
            .resolve_repository(versioned(ResolveRepositoryRequest {
                path: repo.to_owned(),
            }))
            .await
            .unwrap()
            .into_inner()
            .repository;
        let change = RepositoryMutationServiceClient::new(channel)
            .record(versioned(RecordRequest {
                repository,
                message: message.to_owned(),
                ..Default::default()
            }))
            .await
            .unwrap()
            .into_inner()
            .change
            .unwrap();
        assert!(change.has_signature);
    });
}

#[test]
#[serial]
fn a_record_logs_neither_its_request_nor_the_identity() {
    let fixture = Fixture::new();
    let (socket, repo) = (fixture.path("atomicd.sock"), fixture.path("repo"));
    let config_dir = fixture.config_dir();
    let store =
        atomic_identity::IdentityStore::open_existing(&config_dir.join("identities")).unwrap();
    let identity = store.get_default().unwrap().unwrap();
    let secret = *store
        .load_keypair(&identity.id, None)
        .unwrap()
        .secret
        .as_bytes();
    std::fs::write(fixture.dir.path().join("repo/notes.txt"), "hello\n").unwrap();
    {
        let repository = Repository::open(fixture.dir.path().join("repo")).unwrap();
        let working_copy = repository.require_working_copy_id().unwrap();
        repository
            .add(
                working_copy,
                "notes.txt",
                atomic_repository::TrackingOptions::default(),
            )
            .unwrap();
    }

    let child = atomicd(
        &["serve", "--socket", &socket, "--repository", &repo],
        Some(&config_dir),
    )
    .stderr(Stdio::piped())
    .spawn()
    .unwrap();
    let message = "a message only the request carries";
    let recorded = std::panic::catch_unwind(|| {
        // Wait for the socket before recording; the health check below
        // waits again, and stops the sidecar.
        for _ in 0..200 {
            if Path::new(&socket).exists() {
                break;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
        record_through(&socket, &repo, message);
    });
    let log = wait_healthy_then_stop(child, &socket, "-TERM");
    if let Err(panic) = recorded {
        std::panic::resume_unwind(panic);
    }

    assert!(
        log.contains("/atomic.RepositoryMutationService/Record"),
        "{log}"
    );
    assert!(!log.contains(message), "the request was logged:\n{log}");
    assert!(
        !log.contains(&atomic_canonical::did::did_for_public_key(
            &identity.public_key
        )),
        "the DID was logged:\n{log}"
    );
    assert!(
        !log.contains(&identity.public_key_base32()),
        "the public key was logged:\n{log}"
    );
    // The secret key, in the encodings a log line could carry it in: the
    // store's base64, hex, and the byte array Debug prints.
    let hex: String = secret.iter().map(|byte| format!("{byte:02x}")).collect();
    let bytes = format!("{secret:?}");
    let base64 = std::fs::read_dir(config_dir.join("identities"))
        .unwrap()
        .map(|entry| entry.unwrap().path().join("secret.key"))
        .find(|path| path.exists())
        .map(|path| std::fs::read_to_string(path).unwrap())
        .unwrap();
    let base64 = base64
        .lines()
        .find_map(|line| line.strip_prefix("data = "))
        .unwrap()
        .trim_matches('"')
        .to_owned();
    for encoded in [hex, bytes, base64] {
        assert!(!log.contains(&encoded), "the secret key was logged:\n{log}");
    }
}

// Without a working copy (docs/sidecar.md §12.3).

#[test]
#[serial]
fn serve_without_a_working_copy_is_healthy_and_creates_nothing() {
    let fixture = Fixture::new();
    let (socket, missing) = (fixture.path("atomicd.sock"), fixture.path("project"));
    let config_dir = fixture.config_dir();
    let child = atomicd(
        &["serve", "--socket", &socket, "--repository", &missing],
        Some(&config_dir),
    )
    .stderr(Stdio::piped())
    .spawn()
    .unwrap();
    // `atomicd healthcheck` exits 0 while the sidecar is UNCONFIGURED.
    let log = wait_healthy_then_stop(child, &socket, "-TERM");
    assert!(log.contains("phase=\"PHASE_UNCONFIGURED\""), "{log}");
    assert!(!log.contains(&missing), "a path was logged:\n{log}");
    assert!(
        std::fs::symlink_metadata(&missing).is_err(),
        "the working copy's path was created"
    );
}

#[test]
#[serial]
fn serve_with_a_bad_clone_timeout_exits_non_zero_naming_the_flag_and_the_variable() {
    let fixture = Fixture::new();
    let (socket, repo) = (fixture.path("atomicd.sock"), fixture.path("repo"));
    let config_dir = fixture.config_dir();
    for bad in ["0", "-1", "soon"] {
        let output = atomicd(
            &[
                "serve",
                "--socket",
                &socket,
                "--repository",
                &repo,
                "--clone-timeout",
                bad,
            ],
            Some(&config_dir),
        )
        .output()
        .unwrap();
        assert!(!output.status.success(), "{bad}");
        let text = stderr(&output);
        assert!(text.contains("--clone-timeout"), "{bad}: {text}");
        assert!(text.contains("ATOMICD_CLONE_TIMEOUT"), "{bad}: {text}");
        assert!(!Path::new(&socket).exists(), "a socket was left behind");

        let output = atomicd(
            &["serve", "--socket", &socket, "--repository", &repo],
            Some(&config_dir),
        )
        .env("ATOMICD_CLONE_TIMEOUT", bad)
        .output()
        .unwrap();
        assert!(!output.status.success(), "{bad}");
        let text = stderr(&output);
        assert!(text.contains("--clone-timeout"), "{bad}: {text}");
        assert!(text.contains("ATOMICD_CLONE_TIMEOUT"), "{bad}: {text}");
    }
}
