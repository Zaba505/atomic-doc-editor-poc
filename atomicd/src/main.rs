//! The atomicd executable. It is the program's edge: the only place that
//! reads the process's arguments, environment and signals, and installs the
//! tracing subscriber.

use std::collections::HashMap;
use std::ffi::OsString;
use std::process::ExitCode;

use atomicd::check::effective_uid;
use atomicd::config::{self, Command, ConfigError};
use atomicd::health::{healthcheck, HEALTHCHECK_TIMEOUT};
use atomicd::server;
use tokio::signal::unix::{signal, SignalKind};
use tokio::sync::watch;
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
            install_panic_hook();
            runtime.block_on(async {
                let signals = match count_signals() {
                    Ok(signals) => signals,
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
                let socket = sidecar.own_socket();
                // The first signal drains calls in flight; a second one stops
                // without waiting for them.
                tokio::select! {
                    result = sidecar.serve(effective_uid(), nth_signal(signals.clone(), 1)) => match result {
                        Ok(()) => {
                            tracing::info!("stopped");
                            ExitCode::SUCCESS
                        }
                        Err(error) => {
                            eprintln!("atomicd: serving: {error}");
                            ExitCode::FAILURE
                        }
                    },
                    () = nth_signal(signals, 2) => {
                        tracing::warn!("a second signal: stopping without waiting for calls in flight");
                        if let Err(error) = socket.remove() {
                            tracing::warn!(%error, "the socket file could not be removed");
                        }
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

/// Replaces the default panic hook, which prints a panic's message and
/// location. A handler panic's message can carry a path or request data, which
/// the sidecar never logs (docs/sidecar.md §8); the panic layer answers the
/// call with INTERNAL either way.
fn install_panic_hook() {
    std::panic::set_hook(Box::new(|_| {
        tracing::error!("a thread panicked; atomicd does not log a panic's message");
    }));
}

/// Counts the SIGTERM and SIGINT signals received. The handlers are installed
/// before this returns, so a signal that arrives while the sidecar starts is
/// not lost. Call it inside the runtime.
fn count_signals() -> std::io::Result<watch::Receiver<u32>> {
    let mut terminate = signal(SignalKind::terminate())?;
    let mut interrupt = signal(SignalKind::interrupt())?;
    let (count, signals) = watch::channel(0u32);
    tokio::spawn(async move {
        loop {
            let received = tokio::select! {
                received = terminate.recv() => received,
                received = interrupt.recv() => received,
            };
            if received.is_none() {
                return;
            }
            count.send_modify(|count| *count += 1);
        }
    });
    Ok(signals)
}

/// Completes once `n` signals have been received.
async fn nth_signal(mut signals: watch::Receiver<u32>, n: u32) {
    if signals.wait_for(|count| *count >= n).await.is_err() {
        // The counter is gone, so no signal will ever be counted.
        std::future::pending::<()>().await;
    }
}
