//! Compiles atomicd's own setup service, `atomicd/proto/atomicd/setup/v1/
//! setup.proto` (docs/sidecar.md SD16, §12.2), into Rust.
//!
//! It is the same build libatomic uses for its contract (`libatomic/build.rs`
//! at the pinned commit): `protox` parses the file in pure Rust, so no system
//! `protoc` is needed, and `tonic-build` generates the messages, the server
//! and the client. The file imports nothing from Atomic's contract, so the
//! include root is atomicd's own `proto/` alone.

use std::path::PathBuf;

fn main() -> Result<(), Box<dyn std::error::Error>> {
    let proto_root = PathBuf::from(std::env::var("CARGO_MANIFEST_DIR")?).join("proto");
    let setup = proto_root.join("atomicd/setup/v1/setup.proto");
    println!("cargo:rerun-if-changed={}", proto_root.display());

    let descriptors = protox::compile([&setup], [&proto_root])?;
    tonic_build::configure()
        .build_client(true)
        .build_server(true)
        .compile_fds(descriptors)?;
    Ok(())
}
