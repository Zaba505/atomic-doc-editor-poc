//! The atomicd executable. It is the program's edge: the only place that
//! reads the process's arguments, environment and signals, and installs the
//! tracing subscriber.

use std::collections::HashMap;
use std::ffi::OsString;
use std::process::ExitCode;

use atomicd::config::{self, Command, ConfigError};
use atomicd::health::{healthcheck, HEALTHCHECK_TIMEOUT};
use atomicd::server;
use tokio::signal::unix::{signal, SignalKind};
use tracing_subscriber::filter::{LevelFilter, Targets};
use tracing_subscriber::layer::SubscriberExt;
use tracing_subscriber::util::SubscriberInitExt;

fn main() -> ExitCode {
    let env: HashMap<OsString, OsString> = std::env::vars_os().collect();
    let command = match config::parse(std::env::args_os(), &env) {
        Ok(command) => command,
        Err(ConfigError::Usage(error)) => {
            let _ = error.print();
            return ExitCode::from(u8::try_from(error.exit_code()).unwrap_or(2));
        }
        Err(error) => {
            eprintln!("atomicd: {error}");
            return ExitCode::from(2);
        }
    };

    let runtime = match tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
    {
        Ok(runtime) => runtime,
        Err(error) => {
            eprintln!("atomicd: starting the async runtime: {error}");
            return ExitCode::FAILURE;
        }
    };

    match command {
        Command::Serve(settings) => {
            install_logging();
            runtime.block_on(async {
                let shutdown = match shutdown_signal() {
                    Ok(shutdown) => shutdown,
                    Err(error) => {
                        eprintln!("atomicd: installing the signal handlers: {error}");
                        return ExitCode::FAILURE;
                    }
                };
                let sidecar = match server::bind(&settings) {
                    Ok(sidecar) => sidecar,
                    Err(error) => {
                        eprintln!("atomicd: {error}");
                        return ExitCode::FAILURE;
                    }
                };
                tracing::info!("serving");
                match sidecar.serve(shutdown).await {
                    Ok(()) => {
                        tracing::info!("stopped");
                        ExitCode::SUCCESS
                    }
                    Err(error) => {
                        eprintln!("atomicd: serving: {error}");
                        ExitCode::FAILURE
                    }
                }
            })
        }
        Command::Healthcheck(settings) => {
            match runtime.block_on(healthcheck(&settings.socket, HEALTHCHECK_TIMEOUT)) {
                Ok(()) => ExitCode::SUCCESS,
                Err(error) => {
                    eprintln!("atomicd: healthcheck: {error}");
                    ExitCode::FAILURE
                }
            }
        }
    }
}

/// Logs go to stderr, and only atomicd's own: libatomic's events can carry
/// paths and messages, which the sidecar never logs (docs/sidecar.md §8).
fn install_logging() {
    tracing_subscriber::registry()
        .with(tracing_subscriber::fmt::layer().with_writer(std::io::stderr))
        .with(Targets::new().with_target("atomicd", LevelFilter::INFO))
        .init();
}

/// Completes on the first SIGTERM or SIGINT. The handlers are installed
/// before this returns, so a signal that arrives while the sidecar starts is
/// not lost.
fn shutdown_signal() -> std::io::Result<impl std::future::Future<Output = ()>> {
    let mut terminate = signal(SignalKind::terminate())?;
    let mut interrupt = signal(SignalKind::interrupt())?;
    Ok(async move {
        tokio::select! {
            _ = terminate.recv() => {}
            _ = interrupt.recv() => {}
        }
    })
}
