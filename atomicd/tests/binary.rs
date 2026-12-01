//! The atomicd executable itself: its exit codes, its signal handling and
//! what it writes to stderr. The child gets its environment explicitly, so
//! these tests set no process variable to exercise the binary; they set
//! `ATOMIC_CONFIG_DIR` only so that `Repository::init` in the test process
//! reads a temporary directory, and run serialised for it.

use std::path::Path;
use std::process::{Command, Output, Stdio};
use std::time::Duration;

use atomic_repository::Repository;
use serial_test::serial;
use tempfile::TempDir;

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
fn serve_with_a_repository_that_does_not_exist_exits_non_zero_and_leaves_no_socket() {
    let fixture = Fixture::new();
    let (socket, missing) = (fixture.path("atomicd.sock"), fixture.path("missing"));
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
    let mut child = atomicd(&["serve", "--repository", &repo], Some(&config_dir))
        // The variable stands in for --socket.
        .env("ATOMICD_SOCKET", &socket)
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();

    // Wait, bounded, for the sidecar to answer its health check.
    let mut healthy = false;
    for _ in 0..200 {
        let output = atomicd(&["healthcheck", "--socket", &socket], None)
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
    }
    assert!(healthy, "the sidecar never reported SERVING");

    let killed = Command::new("kill")
        .args([signal, &child.id().to_string()])
        .status()
        .unwrap();
    assert!(killed.success());

    let output = child.wait_with_output().unwrap();
    let log = stderr(&output);
    assert!(output.status.success(), "{:?}\n{log}", output.status);
    assert!(!Path::new(&socket).exists(), "the socket was not removed");
    assert!(log.contains("/atomic.DaemonService/Health"), "{log}");
    assert!(log.contains("code=\"OK\""), "{log}");
    assert!(log.contains("duration_ms="), "{log}");
    assert!(!log.contains(&repo), "a path was logged:\n{log}");
}
