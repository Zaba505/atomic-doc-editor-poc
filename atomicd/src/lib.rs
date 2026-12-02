//! atomicd serves libatomic's handlers on a Unix socket for one Atomic
//! repository (docs/sidecar.md, section 3).
//!
//! libatomic owns the contract and every handler but carries no transport.
//! This crate is that transport: it validates its settings, binds the socket,
//! loads the one identity it signs records with, registers the one repository
//! it serves, or starts without one and serves only setup until a clone has
//! made it, and serves the generated tonic servers behind a logging layer, a
//! layer of caller, contract and phase checks, and a panic layer.
//!
//! Everything the binary takes from the process (its arguments, its
//! environment, its shutdown signal) comes into this library as an argument,
//! so tests drive it in-process without touching the process's state.

#![allow(clippy::result_large_err)]

pub mod check;
pub mod clone;
pub mod config;
pub mod daemon;
pub mod health;
pub mod host_clone;
pub mod identity;
pub mod log;
pub mod mutation;
pub mod panic;
pub mod phase;
pub mod query;
pub mod repository;
pub mod server;
pub mod setup;
pub mod sync;
pub mod view;

/// The largest message, in bytes, any served service encodes or decodes:
/// 64 MiB, the value `GetCapabilities` advertises.
pub const MAX_MESSAGE_BYTES: usize = 64 * 1024 * 1024;
