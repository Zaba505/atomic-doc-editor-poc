# Atomic's gRPC contract, vendored

`proto/atomic/` is a verbatim copy of the `.proto` files Atomic publishes for
its gRPC contract. Nothing in it is edited here.

- **Repository:** https://github.com/atomicdotdev/atomic
- **Commit:** `bf9893adb57dccbaa8f7e14277e02d060d74bf53`, the commit Atomic's
  `v0.22.1` tag points at
- **Source path:** `libatomic/proto/atomic/`, copied to `proto/atomic/` at the
  same relative paths

`LICENSE` is Atomic's `LICENSE` at the same commit. Atomic is licensed under
Apache-2.0.

The files carry no `go_package` option, so `buf.gen.yaml` at the repository
root sets one with managed mode, and `go tool buf generate` writes every file's
Go types and gRPC clients into `internal/atomicpb`. That generated code is
committed and never edited by hand.

## Moving the pin

The sidecar in `atomicd/` is built from the same commit, so the contract and
the sidecar move together, in one pull request:

1. Replace `proto/atomic/` with `libatomic/proto/atomic/` from the new commit,
   and `LICENSE` with the new commit's `LICENSE`. Update the commit above.
2. From the repository root, run `go tool buf generate` and commit what changes
   in `internal/atomicpb`.
3. Bump `rev` on every Atomic dependency in `atomicd/Cargo.toml` to the new
   commit.
