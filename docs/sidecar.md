# atomic-doc-editor-poc: the sidecar design

- **Status:** the design the sidecar stories are cut from. Nothing here is implemented yet.
- **Date:** 2026-11-30.
- **Targets:** libatomic and the `atomic` CLI 0.22.1 (rev `bf9893a`, tag `v0.22.1`), Rust 1.98.0,
  tonic 0.12, and the Go toolchain and humus versions in [`go.mod`](../go.mod).
- **Relation to [docs/design.md](design.md):** this design replaces the atomic CLI adapter
  (design.md §3) and the clone half of startup (design.md §4.1). Everything else in design.md
  still holds unless a section here says otherwise: the working copy's file access (§4.2–§4.5),
  the hypermedia UI and the dirty model (§5), the session and request guards (§8.1), and the
  editor's gates (D2–D5, D8–D10, D13, D14, D17, D19, D20).
- **Location:** this file is `docs/sidecar.md`. Stories cite it by section number and heading,
  for example "docs/sidecar.md §3.5 Signing records". The numbering of sections 1 to 11 is
  stable.

**How the claims were established.** The statements about Atomic were established by reading
Atomic's source at commit `bf9893adb57dccbaa8f7e14277e02d060d74bf53`, and by one experiment with
atomic 0.22.1 in a throwaway repository with a throwaway identity, with no network access. Each
statement carries a provenance tag:

| Tag | Provenance |
|---|---|
| **[src]** | Read in Atomic's source at the pinned commit. Paths are relative to the root of [atomicdotdev/atomic](https://github.com/atomicdotdev/atomic/tree/bf9893adb57dccbaa8f7e14277e02d060d74bf53). |
| **[lab]** | A targeted experiment with atomic 0.22.1, run to settle one question. |
| **[host]** | This repository's own code, or Go's, tonic's or Docker Compose's documented behaviour. |
| **UNVERIFIED** | Not confirmed. Each one names the story (section 10) that confirms it. |

---

## 1. Overview

### 1.1 The question this design answers

> "My understanding is that its meant to basically be a gRPC API on top of the atomic cli. If
> I'm correct, then I believe a better architecture for this application would be a sidecar
> approach where the UI service reads/writes files directly and then calls the atomic gRPC API
> only when it needs to do atomic repo operations."

The premise turned out reversed, and the conclusion still holds:

- **The gRPC contract is Atomic's canonical service layer, not a wrapper around the CLI.**
  `libatomic` owns the contract (`libatomic/proto/`) and its implementation: about 17,600 lines
  of handlers under `libatomic/src/daemon/` (`QueryImpl`, `MutationImpl`, `ViewImpl`,
  `SyncImpl`, …) [src]. The CLI is a client of those handlers. By default it runs them in its own
  process; with `ATOMIC_SERVICE=reactor` it calls them in `atomicd` over a Unix socket
  (`atomic-cli/src/service/mod.rs`) [src].
- **`atomicd` isn't published.** libatomic "carries no transport. A host process serves the
  handlers and decides how a caller is authenticated" (`libatomic/src/daemon/sandbox_grants.rs`)
  [src]. The transport lives in an unpublished "reactor" crate: it is not in Atomic's workspace,
  its git history, the v0.22.1 release assets or any public atomicdotdev repository.
- **So this PoC hosts libatomic itself.** A small Rust executable, `atomicd`, serves libatomic's
  handlers on a Unix socket. The editor reads and writes files directly, as it already does, and
  calls the sidecar for every Atomic operation.

### 1.2 Goal

> "This PoC isn't really a PoC for a doc editor but of interacting with atomic in this sidecar or
> auxilliary process fashion. My ultimate goal is building a dedicated agent farm with custom
> harness per task type that would leverage a atomic sidecar for performing all the atomic
> operation while the agent loop is dedicated to file edits/bug triaging/etc. and invoking
> harness registered tools that invoke the atomic api."

The goal is to prove that pattern end to end with the existing editor as its first client: a
process that owns the working copy's files, a sidecar that owns every Atomic operation and the
signing identity, and a socket between them that carries only the official contract.

### 1.3 In scope

- A Rust sidecar, `atomicd`, that serves libatomic's handlers for the editor's operations, checks
  its caller, signs records and resolves push credentials itself.
- A Go client for the contract, generated from Atomic's own `.proto` files.
- Moving the editor from the CLI adapter to the sidecar, with the same user-facing behaviour.
- A Docker Compose stack that builds and runs the clone job, the sidecar and the editor.
- Two manual checklists: acceptance against atomic.storage, and the upstream discussion.

### 1.4 Out of scope

- Sandbox grants, agent identities, remote sandboxes and the other agent-farm features. Section 7
  lists what the PoC learns about them for the discussion.
- More than one repository per sidecar, and any transport except a Unix socket.
- Pull, merge and everything else design.md §1.4 already excludes.
- Publishing images to a registry.

### 1.5 Decisions the user already made

- **Sidecar on libatomic:** "I'm totally fine with wrapping it up into a gRPC main executable
  myself."
- **Compose:** "it should also leverage compose to build a main executable for `libatomic`." The
  editor runs in Compose too, beside the sidecar (answered "Both in compose").
- **Clone:** "a workaround for clone would be a container that runs the atomic cli or a required
  volume mount that already has an atomic project in it. This is just a PoC so workarounds are
  totally fine." The chosen workaround is a one-shot CLI container (answered "One-shot CLI
  container").
- **Workarounds feed the discussion:** "Any workarounds should be noted in the manual story for
  raising the discussion post so they can be included as feedback." Section 7 is that list.
- **The discussion:** "a manual story planned for raising a discussion post using this PoC as a
  reference for why it would be really nice to have Atomic publish an official
  executable/container image for `libatomic` which could just be `atomicd`."
- **This document:** a new design document that the stories cite; design.md stays as the record
  of the CLI design (answered "New docs/sidecar.md first").
- **#35 and #36:** both are superseded. A new manual acceptance checklist replaces #35, and #36
  is closed as not planned once the CLI adapter is removed (answered "Supersede both").

### 1.6 Decisions this design makes

| # | Decision | Why |
|---|---|---|
| SD1 | The sidecar is a separate Cargo workspace in `atomicd/`. It depends on `libatomic`, `atomic-repository`, `atomic-remote`, `atomic-identity`, `atomic-canonical` and `atomic-core` as git dependencies pinned to `rev = "bf9893a…"`. Its `Cargo.lock` is seeded from Atomic's, and every build uses `--locked`. | libatomic isn't on crates.io (`libatomic/README.md`). A git dependency works: Atomic has no `[patch]` sections, no `.cargo/` config and no `links` [src]. Without Atomic's lockfile about 550 crates would resolve fresh, and atomic-core implements a redb trait against an exact redb version [src]. |
| SD2 | The release profile **never** uses `panic = "abort"`, and a panic-catching layer turns a handler panic into `INTERNAL`. | About 57 handler sites `unwrap()` the request's `repository`; ViewImpl and SyncImpl don't guard it [src]. With abort, one malformed request would stop the process. |
| SD3 | One sidecar serves **one** repository. It registers that repository at startup and refuses `ResolveRepository` for any other path. | The repository registry is in memory and fails closed on IDs it hasn't seen [src]. Registering at startup keeps the client's `RepositoryRef` valid across sidecar restarts (IDs are blake3 of the canonical root) [src]. One working copy per sidecar is also the agent-farm shape. |
| SD4 | **The sidecar owns the identity.** It loads one identity at startup (`--identity`, else the store's default) and refuses to start without a usable secret key. Clients never name, choose or see an identity. | There is no identity RPC [src]. The agent-farm goal wants the harness unable to choose who signs. |
| SD5 | **The sidecar signs records itself**, with its own `Record` handler: libatomic's `MutationImpl::record` plus `RecordOptions::with_signing_identity`. A request that sets `author`, or an `identity_name` other than the sidecar's, is refused. | libatomic's Record handler never signs (§3.5) [src][lab]. |
| SD6 | **The sidecar resolves push credentials itself**, as `LocalService` does in-process, and refuses caller-supplied `auth_headers`, `remote_url`, URL-shaped `remote` values and `insecure`. | Over a socket, `PushChangesRequest` expects the caller to mint EdDSA JWTs from the identity's private key [src]. Rejecting `remote_url` matters: the handler sends the minted token wherever that URL points [src]. |
| SD7 | A tower layer checks every call before dispatch: the peer's UID equals the sidecar's, the method is on an allowlist, `x-atomic-contract-version: 2` is present (except Health and GetCapabilities), and no `authorization` or sandbox-token metadata is sent. | libatomic enforces none of CONTRACT.md's transport rules [src]. Anyone who can open the socket could otherwise call `Shutdown` or `CompactDatabase`. |
| SD8 | The editor talks to the sidecar through a generated Go client, behind the existing `editor.Repo` and `bootstrap` interfaces. The CLI adapter (`internal/atomiccli`, and the argv, parsing and golden parts of `internal/repo`) is removed. | The editor's domain and web packages keep their tests. The swap happens in one place, as design.md §2.2 intended. |
| SD9 | `.proto` files are vendored verbatim from the pinned commit into `third_party/atomic/proto/`, and Go code is generated with `buf` into `internal/atomicpb`, all run as `go tool` dependencies. The generated code is committed, and a verify command checks it is current. | The protos have no `go_package` option [src]. `go tool` keeps the generator versions in `go.mod`, with no system installs. |
| SD10 | The editor dials the socket through a new one-method `Dialer` that the host provides. Only `app.OSHost` wires the OS implementation. Tests use `grpc/test/bufconn`. | `bedrock/host.IPNetwork` refuses Unix sockets by design (`bedrock/host` doc.go) [host]. CLAUDE.md requires the network to come in as an argument. |
| SD11 | Clone runs in a **one-shot Compose service** built from the atomic 0.22.1 release CLI. It clones only when the working copy is missing, and removes a partial clone on failure (D15). The editor never clones. It verifies the working copy through the sidecar. | There is no Clone RPC [src]. Decided by the user (§1.5). |
| SD12 | The working copy is a **subdirectory** of a mounted host folder, `/workspace/<name>`, at the same path in every container. | atomic refuses to clone into an existing empty directory, and the old bootstrap removed it first (`internal/bootstrap`) [host]; a bind-mount point can't be removed. `ResolveRepository` resolves paths in the sidecar's own filesystem view, so the paths must match [src]. |
| SD13 | Every container runs as the host user's UID and GID, given as `DOCEDIT_UID` and `DOCEDIT_GID`. | The sidecar's caller check compares UIDs. Atomic's lock files are opened read-write, so a different UID gets EACCES [src]. Files in the working copy stay owned by the user. |
| SD14 | The editor listens on the unspecified address inside its container only when `DOCEDIT_ALLOW_UNSPECIFIED_ADDR=true`, and Compose publishes the port on the host's `127.0.0.1` only, with the same number on both sides. | A container can't be reached on its own loopback. The session token (D19), the host check and the certificate's names are unchanged; the host check needs the published and listening ports to match. |
| SD15 | Each Record carries an `expected` fence: the `view_merkle` the editor read from Status in the same critical section. | The handler checks the fence when it's present [src]. A view switched outside the editor then fails with `VIEW_STALE` instead of recording onto the wrong view. |

---

## 2. Architecture

### 2.1 Components

```
 browser (htmx, app.js)
   │  HTTPS on 127.0.0.1:<port>, published by Compose; session cookie (unchanged)
   ▼
 ┌─ container: editor ─────────────────────────────┐
 │ humus App: web → editor → {atomicrpc, workspace} │
 │ reads and writes /workspace/<name> through os.Root│
 └───────────────┬─────────────────────────────────┘
                 │ gRPC over a Unix socket (volume: atomicd-socket)
                 │ x-atomic-contract-version: 2
                 ▼
 ┌─ container: atomicd ────────────────────────────┐
 │ tower layer: peer UID, allowlist, contract version│
 │ libatomic handlers + HostRecord + HostSync       │
 │ identity: /atomic-config (read-only)             │
 └───────────────┬─────────────────────────────────┘
                 │ HTTPS: push to <tenant>.atomic.storage
 ┌─ container: clone (runs once, then exits) ──────┐
 │ atomic 0.22.1 CLI: clone into /workspace/<name>  │
 │ when it doesn't exist                            │
 └──────────────────────────────────────────────────┘

 bind mounts: ${DOCEDIT_HOST_WORKSPACE} → /workspace   (clone, atomicd, editor)
              ${ATOMIC_HOST_CONFIG}     → /atomic-config, read-only   (clone, atomicd)
```

The editor never sees the identity directory, and has no Atomic binary and no Atomic library.

### 2.2 Repository layout

| Path | What it holds |
|---|---|
| `atomicd/` | The sidecar: `Cargo.toml`, `Cargo.lock`, `rust-toolchain.toml`, `src/`, `tests/`, `Dockerfile`. |
| `third_party/atomic/proto/` | The contract's `.proto` files, copied verbatim from `libatomic/proto/atomic/` at the pinned commit, with a `README.md` that names the commit. |
| `buf.yaml`, `buf.gen.yaml` | Code generation for the Go client. |
| `internal/atomicpb/` | Generated Go types and gRPC clients. Never edited by hand. |
| `internal/atomicrpc/` | The Go client: dialing, per-call metadata, the operations behind `editor.Repo` and `bootstrap`, and error decoding. |
| `deploy/clone/` | The clone job's `Dockerfile` and `clone.sh`. |
| `Dockerfile` | The editor's image. |
| `compose.yaml`, `compose.e2e.yaml`, `deploy/compose.env.example` | The stack, its end-to-end variant, and an example `.env`. |

### 2.3 What changes in the Go module

| Package | Change |
|---|---|
| `internal/atomiccli` | **Removed**, with `atomicclitest`. |
| `internal/repo` | Keeps its vocabulary: `ProjectURL`, `ValidNewViewName`, `Status`, `ViewList`, `Change`, `PushResult`, `Error` and `Kind`. **Loses** `Runner`, `Repo`, `Clone`, the JSON and text decoders, the stderr classifier, `testdata/` and the interop suite. `Kind` gains `Unavailable` and `Stale` (§4.4). |
| `internal/atomicrpc` | **New.** It implements the operations `editor.Repo` and `bootstrap` need, over `internal/atomicpb`. |
| `internal/bootstrap` | Becomes verify-only (§4.5). Its `FS` and `Atomic` interfaces go. |
| `internal/editor` | `Repo` loses `Whoami` and `IdentityByName` (§4.6). Everything else is unchanged. |
| `internal/web` | Shows the identity from the recorded change instead of from `whoami` (§4.6). |
| `internal/app` | Settings change (section 6). `Host.Programs` is replaced by `Host.Sockets`, an `atomicrpc.Dialer`. |
| `internal/workspace`, `internal/selfsigned` | Unchanged. |

---

## 3. The sidecar (`atomicd`)

### 3.1 The crate and the pin

- **Toolchain:** `atomicd/rust-toolchain.toml` pins `1.98.0`, Atomic's own (its `rust-version`
  floor is 1.90) [src].
- **Dependencies:** the five Atomic crates of SD1 at the pinned `rev`; tonic 0.12, prost 0.13,
  tower 0.4 (`util`), hyper-util 0.1, http 1, tokio and tokio-stream (`net`). The gRPC crates
  must match libatomic's, or the generated traits don't line up [src].
- **The lockfile:** start from a copy of Atomic's `Cargo.lock` at the pinned commit, then let
  Cargo add the sidecar's own entries. UNVERIFIED that Cargo keeps every seeded pin; SC1 checks
  with `cargo tree`.
- **Build requirements:** no `protoc` (libatomic uses `protox`) [src]. The vendored OpenSSL in
  git2 needs `perl` and `make`; the full `rust:1.98-bookworm` image has both [src]. UNVERIFIED
  that the image tag exists; SC1 checks it.
- **Release profile:** `lto = true` is allowed; `panic = "abort"` is not (SD2).

### 3.2 Command line and configuration

```
atomicd serve --socket <path> --repository <dir> [--identity <name>]
atomicd healthcheck --socket <path>
```

- Each flag can also come from `ATOMICD_SOCKET`, `ATOMICD_REPOSITORY` and `ATOMICD_IDENTITY`.
- `--repository` must be an absolute path to an existing working copy. It is canonicalised and
  registered at startup (SD3). A path that isn't a working copy stops the sidecar with a
  message naming the flag.
- `ATOMIC_CONFIG_DIR` must be set; the sidecar never falls back to `$HOME/.atomic` [src].
- Logs go to stderr through a `tracing` subscriber the sidecar installs. libatomic logs through
  `tracing`, and `ATOMIC_LOG` only affects the CLI [src].

### 3.3 Services served, and the method allowlist

The sidecar registers the generated servers for DaemonService (`DaemonImpl`),
RepositoryQueryService (`QueryImpl`), RepositoryMutationService (`HostMutation`, §3.5),
ViewService (`ViewImpl`) and SyncService (`HostSync`, §3.6), all sharing one
`Arc<DaemonState>`. The encode and decode limits are 64 MiB, the value GetCapabilities
advertises [src].

Only these methods are allowed. Everything else gets `PERMISSION_DENIED` before dispatch:

| Method | Used for |
|---|---|
| `/atomic.DaemonService/Health` | the healthcheck |
| `/atomic.DaemonService/GetCapabilities` | the version check (§4.5) |
| `/atomic.DaemonService/ResolveRepository` | the `RepositoryRef` (§4.5) |
| `/atomic.RepositoryQueryService/Status` | status, and the tracked check (§4.3) |
| `/atomic.RepositoryQueryService/GetChange` | reading a change's signature (tests and diagnostics) |
| `/atomic.RepositoryMutationService/Record` | record |
| `/atomic.ViewService/ListViews` | views |
| `/atomic.ViewService/CreateView` | create a view |
| `/atomic.ViewService/SwitchView` | switch views |
| `/atomic.SyncService/ListRemotes` | the origin check (§4.5) |
| `/atomic.SyncService/PushChanges` | push |

`Shutdown`, `CompactDatabase`, `ManageRemotes`, every SandboxService method and everything else
stay denied. The allowlist is a constant in the sidecar, not a setting.

### 3.4 Caller and contract checks

A tower layer wraps the router (`Server::builder().layer(…)`). An interceptor can't see the
method path, because tonic strips it before interceptors run [src]. For each request:

1. **Peer UID.** `UdsConnectInfo.peer_cred.uid()` must equal the sidecar's effective UID, else
   `PERMISSION_DENIED` [src]. Only the UID is compared: across containers the PID can read as 0
   (UNVERIFIED; SC13's end-to-end tests pass the check from another container with the same UID).
2. **Allowlist.** The path must be in §3.3's table.
3. **Contract version.** Every method except Health and GetCapabilities needs
   `x-atomic-contract-version: 2`, else `FAILED_PRECONDITION` with message
   `atomic:PROTOCOL_VERSION_MISMATCH: …`, in libatomic's message format (§4.4). The `atomic`
   CLI sends this header only for CompactDatabase [src], so the CLI's reactor mode can't use
   this sidecar. Nothing here needs it to.
4. **No credentials.** A request carrying `authorization` or `x-atomic-sandbox-token-bin`
   metadata is refused. libatomic treats a request without a sandbox grant as a trusted local
   caller [src], and this sidecar has no other kind.
5. **Missing repository.** Wrappers around ViewImpl and SyncImpl return `INVALID_ARGUMENT` when
   `repository` is unset, before the handler can `unwrap()` it (SD2).

### 3.5 Signing records

**libatomic's Record handler never signs.** `MutationImpl::record` builds `RecordOptions` without
`with_signing_identity`; `Repository::record` signs only when that option is set; and nothing in
libatomic sets it. With `identity_name`, only the author's name and public key are filled in
(`libatomic/src/daemon/services.rs`, `atomic-repository/src/repository/record.rs`) [src].

**The default `atomic record` is unsigned too.** The CLI's `record` calls that same handler first
and falls back to its own signing code only for `--allow-conflict-markers`,
`--resolve-name-conflicts`, or outside a repository (`atomic-cli/src/commands/record/command.rs`,
`rpc.rs`) [src]. An experiment recorded the same one-line edit both ways: through the default path
the change file was 491 bytes, and through `--allow-conflict-markers` it was 680 bytes [lab].
The difference is the size of a signature section. Nothing printed a warning. This contradicts
design.md D6's "[lab] `record --identity=<name>` signs as that identity", which checked the
author, not a signature. Section 7 lists it as a finding to report upstream.

**The sidecar's own handler.** `HostMutation` implements RepositoryMutationService:

- `Record` is a copy of `MutationImpl::record` that adds
  `with_signing_identity(SigningIdentity { signer_did, secret_key })` from the identity loaded at
  startup, in the same way the CLI's `record/builder.rs` does [src]. The copy includes the
  crate-private `check_record_fence` and the private author resolution, about 250 lines in all.
  Its header comment names the upstream function and commit it was copied from.
- `author` set, or `identity_name` set to anything other than the sidecar's identity, gives
  `PERMISSION_DENIED`. Without either, the author is the sidecar's identity.
- Every other RepositoryMutationService method delegates to `MutationImpl` (and stays denied by
  the allowlist).
- **At startup** the sidecar opens the store with `IdentityStore::open_default_existing()`, which
  never writes [src], loads the identity and its keypair, and stops with a clear message when the
  identity is missing or has no secret key.

### 3.6 Push credentials

`HostSync` implements SyncService by wrapping `SyncImpl`:

- **PushChanges:**
  1. Refuse `auth_headers`, `remote_url`, a `remote` containing `://`, `insecure`, `all`, and
     an `identity` other than the sidecar's (SD4), each with `PERMISSION_DENIED`.
  2. Resolve the remote's URL: the request's name, else the repository's default, else `origin`.
  3. Run `atomic_remote::auth::check_push_credentials` and `attach_identity` with the sidecar's
     identity.
  4. Set `remote_url` and `auth_headers` on the request, then delegate to `SyncImpl`.

  Steps 1 to 3 are copied from libatomic's private `LocalService::sync_credentials`,
  `reject_transport_credentials` and `auth_status`, about 70 lines (`libatomic/src/local.rs`)
  [src]. All the functions they call are public [src].
- **ListRemotes** delegates unchanged. **PullChanges**, **ManageRemotes** and
  **BindRemoteProject** stay denied.

Delegating to `LocalService::call` instead was rejected: it owns a private `DaemonState`, so the
same repository would have two separate gates in one process [src].

### 3.7 Lifecycle

- **Startup:**
  1. Remove a stale socket file.
  2. Bind the socket and set it to mode 0660.
  3. Load the identity (§3.5).
  4. Register the repository (SD3).
  5. Serve.
- **Health:** `atomicd healthcheck` connects to the socket and calls `DaemonService/Health`. It
  exits 0 only on `SERVING`, within a 2 s timeout. There is no `grpc.health.v1` service [src].
- **Shutdown:**
  1. On SIGTERM or SIGINT, stop accepting with `serve_with_incoming_shutdown`, wait for in-flight
     calls, and remove the socket file.
  2. The handlers hold no database open between calls, so nothing else needs releasing [src].
  3. The sidecar runs as PID 1, so it handles the signals itself.
  4. Compose gives it `stop_grace_period: 40s`, because a database lock wait lasts up to 30 s
     (`ATOMIC_DB_LOCK_WAIT_MS`) [src].
- **Concurrency:** libatomic serialises every call on one repository behind a per-repository
  mutex, and PushChanges holds it for all of its network I/O [src]. The editor's semaphore and
  `LockWait` (design.md D14) still apply on top.

### 3.8 Testing

- **Fixtures:**
  - Integration tests create a repository with `atomic_repository::Repository::init` in a
    temporary directory.
  - They create an identity with `atomic_identity::{KeyPair, Identity, IdentityStore}` under a
    temporary `ATOMIC_CONFIG_DIR` [src].
  - They serve the sidecar on a temporary socket and call it with the generated Rust clients.
- **Isolation:** `ATOMIC_CONFIG_DIR` is process-wide, so tests that set it run one per test
  binary, or serialised, as Atomic's own tests do [src].
- **Signatures:** a recorded change's signature is checked with `GetChange` and
  `includes.signatures = true`. Its `signatures` comes back empty (W16), so the signer and
  the signature are checked on the `change_bundle` that `includes.metadata` returns.
- **Push:** push tests use a local HTTP stub that records the `Authorization` header it receives.
  They never contact atomic.storage.

---

## 4. The Go client (`internal/atomicrpc`)

### 4.1 The contract and code generation

- `third_party/atomic/proto/` holds `libatomic/proto/atomic/**` from the pinned commit, unchanged.
- `buf.gen.yaml` uses managed mode to set every file's `go_package` to
  `github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb`, and runs `protoc-gen-go` and
  `protoc-gen-go-grpc` through `go tool`. UNVERIFIED that all files of proto package `atomic`
  generate cleanly into one Go package; SC5 confirms it.
- Updating the pin means: copy the new protos, regenerate, and bump the sidecar's `rev` in the
  same pull request.

### 4.2 Dialing and per-call metadata

```go
// Dialer opens a connection to a Unix socket. app.OSHost wires a net.Dialer;
// tests use bufconn.
type Dialer interface {
	DialUnix(ctx context.Context, path string) (net.Conn, error)
}
```

- `atomicrpc.New(conn grpc.ClientConnInterface, …)` takes a connection, never a path. `app`
  builds the `*grpc.ClientConn` with `grpc.NewClient("passthrough:///atomicd", …)` and a context
  dialer that calls `Host.Sockets.DialUnix(ctx, settings.Socket)`, with insecure transport
  credentials (the socket is local and the sidecar checks the peer UID).
- A unary interceptor adds `x-atomic-contract-version: 2` to every call.
- Every call has a deadline: `DOCEDIT_RPC_TIMEOUT` (default 60 s), or `DOCEDIT_PUSH_TIMEOUT` for
  push.
- Record and Push carry `RequestMeta.request_id`, a UUIDv4 read from `Host.Random`. libatomic
  doesn't check it [src]; it is sent because the contract requires it.

### 4.3 Operation mapping

| `editor.Repo` / bootstrap | RPC | Request | Result |
|---|---|---|---|
| `Resolve` (startup) | ResolveRepository | `path` = `DOCEDIT_WORKDIR` | `RepositoryRef`; `workspace.root_path`; `workspace.current_view.name` |
| `Version` (startup) | GetCapabilities | — | `implementation_version` (e.g. `0.22.1`), `protocol_version` (2) [src] |
| `Status` | Status | `repository` | `repo.Status`: `View` = `view`; `State` = base32 (RFC 4648, no padding) of `view_merkle`; `Entries` from `files` (below); `Clean` = no entries; `NeedsReindex`, `StaleIndexCount` |
| `Tracked(p)` | Status | `options{path_filters:[p], include_untracked:true, include_ignored:true}` | An exact-path `UNTRACKED` entry means not tracked; any other entry, or none, means tracked [src]. With `include_ignored`, an ignored file also comes back as `UNTRACKED`, so it is not tracked either. SC13 confirmed both on a real repository, for a tracked, a deleted, an untracked and an ignored file. |
| `Views` | ListViews | `repository` | `repo.ViewList` with `Source = "local"`: `name`, `scope`, `parent`, `change_count`, `own_change_count`, `inherited_change_count`, `current`; `State` = base32 of `head`; `SetID` nil |
| `Remotes` | ListRemotes | `repository` | `[]repo.Remote` from `{name, url, default}`, with the URL parsed by `ParseRemoteURL` |
| `Record` | Record | `paths`, `message`, `meta.request_id`, `expected.merkle_root` = the `view_merkle` of the Status read in the same critical section (SD15) | `repo.Change` from `change{hash, message, authors}`. `has_signature = false` is an error (§4.4) |
| `CreateView(name, from)` | CreateView | `name`, `from_view` = `from` | — (never switches, CONTRACT.md and [src]) |
| `SwitchView(name)` | SwitchView | `view`; `bypass_dirty_check` never set | — |
| `Push` | PushChanges | `remote = "origin"`, `from_view` = `to_view` = the view (D21), `timeout_secs` | `repo.PushResult` (below) |

**Status entries.** `FileStatus` maps to the CLI's status and code: MODIFIED → `modified`/`M`,
except that details "file type changed" → `type_changed`/`T` and "file permissions changed" →
`permissions_changed`/`P`; DELETED → `D`; UNTRACKED → `?`; ADDED → `A`; CONFLICTED → `C`;
PENDING_UNTRACK → `pending_untrack`/`U` [src]. Entries are sorted by path. The dirty model
(design.md §5.3) is unchanged.

**Push results.**

- **Up to date:** `UpToDate` is true when every `report.views[].noop` is true [src].
- **Summary:** `Summary` is composed as `Push complete: <total_stored> changes stored, <views_declared> views declared`.
- **Conflict:** a response with `conflict` set is a failure even though the call succeeded
  [src]. It becomes `Diverged`, with `conflict.description` as the message.

**Paths** sent in Record are working-copy-relative with forward slashes, exactly as
`workspace.Path.String()` gives them. The handler doesn't normalise them [src].

### 4.4 Errors

libatomic sends no error details. Every handler error is a gRPC code plus a message
`atomic:<CODE>: <text>`, where `<CODE>` is an `ErrorCode` name [src]. `atomicrpc` parses the
prefix into `repo.Error{Op, Kind, Code, Message}`. `Stages`, `Hint` and `Exit` stay empty.

| Condition | `repo.Kind` |
|---|---|
| dial failure, or gRPC `Unavailable` | `Unavailable` (new; replaces `CLIMissing`) |
| `DeadlineExceeded` | `Timeout` |
| `REPOSITORY_NOT_FOUND` | `NotRepository` |
| `REPOSITORY` whose text mentions a lock | `Locked` (UNVERIFIED text; no story produces a lock, so a different text shows as `Internal`) |
| `CHANGE_REJECTED` "Nothing to record" | `NothingToRecord` |
| `CHANGE_REJECTED` naming conflict markers | `ConflictMarkers` |
| `VIEW_STALE` | `Stale` (new): the view changed outside the editor, shown as design.md §5.3's 409 |
| `PRECONDITION_FAILED` "unrecorded changes" | `UnrecordedChanges` |
| `VIEW` "already exists" / "not found" | `ViewExists` / `ViewNotFound` (`VIEW` arrives as `PermissionDenied`) [src] |
| `INVALID_ARGUMENT` | `InvalidArgument` |
| `REMOTE` | by the JSON after the prefix, `{"stage","variant","url","message"}` [src]: variant `authentication_failed` → `Auth`; stage `connect`, or a `remote_error` at stage `advertise` whose message begins "Failed to connect" → `Offline` (libatomic's connect stage only builds the HTTP client, so a refused connection fails at advertise; SC13 observed it); variant `conflict` → `Diverged`; stages `verify`, `verify-union`, `verify-patch` → `PushUnverified`; a `remote_error` whose message says not found → `RemoteNotFound`; otherwise `RemoteRejected` |
| `NOT_FOUND` "remote 'origin' not found" | `RemoteNotConfigured` |
| gRPC `Unauthenticated`: the sidecar's own push-credential check found no usable key (`auth_status` in `libatomic/src/local.rs`) [src] | `Auth` |
| Record succeeded with `has_signature = false` | `Internal`, message "the sidecar recorded an unsigned change" |
| the sidecar's own refusals (`PERMISSION_DENIED`, `FAILED_PRECONDITION` without a prefix) | `Internal`, with the message shown |
| anything else | `Internal` |

A `REMOTE` error's `url` field is never kept. Its `message` can hold the same URL, as the
connect failure's does, so every occurrence of the `url`'s userinfo, and of its password, is
replaced in the message, and every URL in it loses its userinfo, query and fragment, before it
becomes `Message`; the cause keeps only that redacted text. Every other `Message` has its URLs
redacted the same way.

The UI shows `Message` HTML-escaped, as design.md D16 does. Logs never contain it.

### 4.5 Startup verification

Startup no longer clones (SD11). `bootstrap.Verify` replaces `bootstrap.EnsureWorkingCopy`:

1. **Version:** GetCapabilities. When `implementation_version` isn't `0.22.x` or
   `protocol_version` isn't 2, the editor starts with the same warning as design.md §3.3.
2. **Repository:** ResolveRepository on `DOCEDIT_WORKDIR`. `NotRepository`, or a `root_path`
   other than `DOCEDIT_WORKDIR` itself, stops the editor with exit status 78, naming
   `DOCEDIT_WORKDIR`.
3. **Remote:** ListRemotes. A missing `origin`, or an `origin` URL that isn't
   `DOCEDIT_PROJECT_URL`, stops the editor with exit status 78, naming `DOCEDIT_PROJECT_URL`.
4. **Views:** ListViews, for the current view and the summary.

`Outcome.Cloned` is always false. So P(V) starts as `Unknown` on every start (design.md §5.3,
D20) until the first push in that run.

### 4.6 Identity in the editor

- `editor.Repo` drops `Whoami` and `IdentityByName`, and the editor no longer has an identity
  setting.
- The record flash and the push dialog name the identity from the authors of the last recorded
  change. Before the first record of a run, the UI says "signed by the sidecar's identity".
- The no-identity banner goes away: the sidecar refuses to start without an identity (SD4), so
  the stack doesn't start.

---

## 5. Compose

### 5.1 Services and order

| Service | Image | Starts after | Mounts |
|---|---|---|---|
| `clone` | `deploy/clone` | — | `/workspace` (rw), `/atomic-config` (ro) |
| `atomicd` | `atomicd/` | `clone` completed successfully | `/workspace` (rw), `/atomic-config` (ro), `atomicd-socket` at `/run/atomicd` |
| `editor` | `.` | `atomicd` healthy | `/workspace` (rw), `atomicd-socket` at `/run/atomicd` |

- `atomicd-socket` is a named volume.
- `atomicd`'s healthcheck runs `atomicd healthcheck --socket /run/atomicd/atomicd.sock`.
- `docker compose up` starts all three. Ctrl-C stops them, the sidecar within its grace period.

### 5.2 The clone job

`deploy/clone/Dockerfile`:

- installs the atomic 0.22.1 release archive for the build architecture,
  `atomic-x86_64-unknown-linux-gnu.tar.gz` or `atomic-aarch64-unknown-linux-gnu.tar.gz`, after
  checking it against the release's `checksums-sha256.txt`;
- installs `jq` and `ca-certificates`, on `debian:bookworm-slim`, which meets the CLI's glibc
  2.28 floor [src].

`clone.sh` (POSIX `sh`, `set -eu`), given `DOCEDIT_PROJECT_URL`, `DOCEDIT_VIEW`, the working copy's
path and `DOCEDIT_CLONE_TIMEOUT`:

1. **Existing working copy:** if the path exists and isn't empty, print "working copy exists; the
   editor verifies it" and exit 0.
2. **Empty directory:** if it's an empty directory, remove it, because atomic refuses one
   (design.md §4.1).
3. **Clone:** run `atomic --no-color clone --view=<view> --timeout=<s> -- <url> <path>`.
4. **Failure:** on a non-zero exit, a signal or a timeout, remove the path and exit non-zero
   (D15).
5. **Missing view:** if stdout contains `not found on remote`, atomic made an empty repository
   and exited 0 (design.md §3.7).
   - Remove it.
   - Print the remote's views: `atomic view list --remote=<url> --json`, run inside a temporary
     `atomic init --no-vault` directory, piped through `jq -r '.views[].name'`.
   - Exit non-zero.

UNVERIFIED that the CLI never writes to `ATOMIC_CONFIG_DIR` during a clone. SC15 confirms it against
atomic.storage with the read-only mount; if the CLI must write, the fix is a read-write mount for
`clone` only.

### 5.3 Volumes, users and mounts

- `${DOCEDIT_HOST_WORKSPACE}` is a host folder that holds the working copy, mounted at
  `/workspace`. It must exist and must not be inside a Git checkout (design.md §6).
- The working copy is `/workspace/${DOCEDIT_WORKCOPY:-project}` in all three containers (SD12).
- `${ATOMIC_HOST_CONFIG}`, normally `~/.atomic`, is mounted read-only at `/atomic-config`, with
  `ATOMIC_CONFIG_DIR=/atomic-config`, in `clone` and `atomicd` only.
  - Read-only works only when `identities/` and `identities/config.toml` already exist:
    `IdentityStore::open_default` writes them when they're missing [src].
  - Any identity made with `atomic identity new` has them.
- Every service sets `user: "${DOCEDIT_UID:?}:${DOCEDIT_GID:?}"` (SD13). The identity's
  `secret.key` is mode 0600 [src], so it must belong to that user.
- With rootless Podman, container UIDs are remapped. `compose.podman.yaml` adds
  `userns_mode: keep-id` to each service. UNVERIFIED; SC15 checks it on a Podman host, if the owner
  has one.
- On a host that enforces SELinux, a container can't read a bind mount that keeps its host labels:
  the working copy and `/atomic-config` both fail with "Permission denied" (seen with rootless
  Podman 5.8 on Fedora 44). `compose.podman.yaml` therefore also sets `security_opt: [label=disable]`
  on each service. Relabelling the mounts with `z` would work too, but it would permanently relabel
  the host's `~/.atomic` and the whole working copy on every start.

### 5.4 Ports and the loopback rule

- The editor runs with `DOCEDIT_ADDR=0.0.0.0:${DOCEDIT_PORT:-8443}` and
  `DOCEDIT_ALLOW_UNSPECIFIED_ADDR=true` (SD14).
- Compose publishes `127.0.0.1:${DOCEDIT_PORT:-8443}:${DOCEDIT_PORT:-8443}`. Nothing is published
  on another interface.
- The startup lines are printed in `docker compose up`'s output, or by
  `docker compose logs editor`. The link still uses `127.0.0.1`.

### 5.5 Images

| Image | Builder | Runtime |
|---|---|---|
| `atomicd` | `rust:1.98-bookworm`, `cargo build --locked --release`, with BuildKit cache mounts for the registry and `target/` | `debian:bookworm-slim` plus `ca-certificates`. `ldd` decides whether `zlib1g` is needed (UNVERIFIED; SC12). |
| `clone` | — | `debian:bookworm-slim` plus the release CLI, `jq` and `ca-certificates` |
| `editor` | `golang` at `go.mod`'s version, `CGO_ENABLED=0 go build ./cmd/atomic-doc-editor` | `gcr.io/distroless/static-debian12` |

---

## 6. Configuration

**The `.env` file Compose reads** (`deploy/compose.env.example` documents each value):

| Variable | Used by | Meaning |
|---|---|---|
| `DOCEDIT_PROJECT_URL` | clone, editor | As design.md §6. |
| `DOCEDIT_VIEW` | clone | The view to clone; default `dev`. |
| `DOCEDIT_HOST_WORKSPACE` | all | The host folder that holds the working copy. |
| `DOCEDIT_WORKCOPY` | all | The working copy's folder name; default `project`. |
| `ATOMIC_HOST_CONFIG` | clone, atomicd | The host's Atomic config folder, normally `~/.atomic`. |
| `ATOMICD_IDENTITY` | atomicd | The signing identity's name; default the store's default identity. |
| `DOCEDIT_UID`, `DOCEDIT_GID` | all | The host user's IDs (`id -u`, `id -g`). |
| `DOCEDIT_PORT` | editor | The port, on the host's 127.0.0.1 and in the container; default 8443. |
| `DOCEDIT_CLONE_TIMEOUT` | clone | Seconds; default 900. |

**The editor's settings:**

- **Removed:** `DOCEDIT_ATOMIC`, `DOCEDIT_IDENTITY`, `DOCEDIT_VIEW` (now the clone job's),
  `DOCEDIT_CLONE_TIMEOUT` (now the clone job's) and `DOCEDIT_CLI_TIMEOUT`.
- **Added:**
  - `DOCEDIT_ATOMICD_SOCKET`: an absolute path, required.
  - `DOCEDIT_RPC_TIMEOUT`: positive; default 60 s.
  - `DOCEDIT_ALLOW_UNSPECIFIED_ADDR`: a boolean; default false.
- **Unchanged:** everything else in design.md §6, including exit status 78 for every settings
  problem.

**The sidecar's settings:** `ATOMICD_SOCKET`, `ATOMICD_REPOSITORY`, `ATOMICD_IDENTITY` and
`ATOMIC_CONFIG_DIR` (§3.2), plus `ATOMIC_DB_LOCK_WAIT_MS`, which libatomic reads itself [src].

---

## 7. Workarounds and findings for upstream

This section is the input to the discussion checklist (SC16). Each row is something this PoC
had to build or work around, because Atomic doesn't provide it.

| # | Gap | Workaround here |
|---|---|---|
| W1 | No published `atomicd`, container image or transport crate. | Build our own host from libatomic at a git `rev` (SD1). libatomic isn't on crates.io; its handler API isn't promised stable; the lockfile is seeded by hand. |
| W2 | No Clone RPC. | A one-shot container running the release CLI (§5.2). |
| W3 | No RPC lists a remote's views. | The clone job runs `atomic view list --remote` (§5.2). |
| W4 | No identity RPC (whoami, show). | The sidecar owns the identity; clients learn it from recorded changes (SD4, §4.6). |
| W5 | The Record handler never signs; with it, the default `atomic record --identity` records unsigned changes without a warning. | The sidecar's own Record handler: about 250 lines copied from libatomic, including crate-private helpers, plus signing (§3.5). |
| W6 | Over a socket, push needs client-minted EdDSA JWTs; only the in-process `LocalService` resolves credentials, in private functions. | About 70 lines copied from `LocalService` into `HostSync` (§3.6). |
| W7 | libatomic enforces none of CONTRACT.md's transport rules (contract version, caller, request ID, method eligibility), and the CLI itself sends the version header only for CompactDatabase. | Our own tower layer (§3.4). Enforcing the header shuts out the CLI's reactor mode. |
| W8 | ViewService and SyncService handlers `unwrap()` a missing `repository`. | Wrappers that check it, and a panic-catching layer (SD2). |
| W9 | The repository registry is in memory; references fail closed after a restart. | Register the repository at startup (SD3). |
| W10 | `IdentityStore::open_default` writes to the store when files are missing, even on read paths. | Read-only mounts need a pre-populated store (§5.3); the sidecar uses `open_default_existing` itself. |
| W11 | No `grpc.health.v1` service. | `atomicd healthcheck` calls `DaemonService/Health` (§3.7). |
| W12 | Errors carry no `ErrorInfo` details; codes arrive only as message prefixes, `VIEW` maps to `PermissionDenied`, and `REMOTE` to `InvalidArgument` with JSON in the text. | The client parses messages (§4.4). |
| W13 | `GetCapabilities.methods` omits every SyncService method and GetChange. | Clients can't use it for discovery; the client hard-codes the method list. |
| W14 | The protos have no `go_package`, and there are no Go bindings. | Vendor and generate with managed mode (SD9). |
| W15 | The contract says Record's `expected`, Push's `expected` and CreateView's `base_snapshot` are required, but the handlers ignore all three (Record checks `expected` only when present). | The editor sends Record's fence itself (SD15); the other two are documented as unchecked. |
| W16 | `GetChange` leaves `signatures` empty, even with `includes.signatures = true`; only `has_signature` says a change is signed. | The sidecar's tests read the signature from the change itself, which `includes.metadata` returns as `change_bundle` (§3.8). The end-to-end tests (SC13) take `has_signature = true` as the signature, and don't decode the bundle. |

**Findings to report as issues upstream**, separately from the discussion:

| # | Finding | Evidence |
|---|---|---|
| B1 | `atomic record --identity=<name>` in 0.22.1 records an **unsigned** change in the default service mode, with no warning; a comment in `atomic-cli/src/commands/rpc.rs` says the handler adds signing credentials, and it doesn't. | §3.5 [src][lab] |
| B2 | A request without `repository` panics ViewService and SyncService handlers. | §3.4, SD2 [src] |
| B3 | `atomic sandbox open` in the default local mode mints a grant into the CLI process's in-memory store, which is gone when the command exits, so remote sandboxes need a host Atomic doesn't ship. | `libatomic/src/daemon/state.rs`, `sandbox_grants.rs` [src]; not run |

---

## 8. Security

- **The socket is the boundary:**
  - It lives on a named volume that only `atomicd` and `editor` mount, with mode 0660.
  - The sidecar accepts only its own UID (§3.4) and only the allowlisted methods (§3.3).
- **The identity's secret key** is reachable only by `clone` and `atomicd`, read-only, and never
  leaves the sidecar.
  - Push credentials are minted inside the sidecar and never appear in a response [src].
  - A caller can't redirect them, because the sidecar refuses `remote_url` (SD6).
- **The editor keeps every guard of design.md §8.1:** the session token, the host and origin
  checks, request limits and HTTPS with a per-run certificate. Compose publishes it only on the
  host's 127.0.0.1 (SD14).
- **Logs:** the sidecar logs method names, durations and outcomes, never request bodies, paths,
  messages or credentials. The editor's logging rules (design.md §8.2) are unchanged.

---

## 9. Testing and CI

- **Go unit tests** use `bufconn` and fake servers that implement the generated server
  interfaces. They never need the sidecar, Docker or the network.
- **Rust tests** follow §3.8. They never need the `atomic` CLI or the network.
- **End to end** (`e2e` build tag, SC13):
  - `compose.e2e.yaml` replaces the clone job with an init job that makes a local repository and
    a throwaway identity.
  - It runs `go test -tags e2e ./...` in a container that shares the socket.
  - It needs Docker or Podman, and no network.
  - The images CI job runs it after building the images.
- **The verify list** changes as the stories land, in all four copies (CLAUDE.md), in this order:
  1. SC1 appends, at the end of the list,
     `cargo fmt --manifest-path atomicd/Cargo.toml --check`,
     `cargo clippy --manifest-path atomicd/Cargo.toml --locked --all-targets -- -D warnings` and
     `cargo test --manifest-path atomicd/Cargo.toml --locked`.
  2. SC5 adds the generated-code check, first in the list:
     `go tool buf generate && test -z "$(git status --porcelain -- internal/atomicpb)"`. It uses
     `git status`, not `git diff`, so that a newly generated, untracked file also fails it.
  3. SC11 removes `go vet -tags interop ./...`.
  4. SC13 adds `go vet -tags e2e ./...`, right after `go vet ./...`.
- **CI:**
  - `verify` keeps running the Go commands.
  - A second job, `atomicd`, runs the Rust commands with a Rust build cache. The owner adds it as
    a required check after SC1 merges.
  - A third job builds the three images on pull requests that touch `atomicd/`, `deploy/`,
    `Dockerfile` or `compose*.yaml`. It isn't part of the verify list: an uncached libatomic
    build takes minutes.

---

## 10. Implementation order

The backlog has 16 issues, one pull request each. The issues hold the acceptance criteria; this
section gives only the order and the dependencies.

**How stories are scoped.**

- **Labels:**
  - Every item labelled `story` is worked by the backlog agent and must merge on fakes and local
    builds alone.
  - SC13 is marked **Requires Docker**.
  - SC15 and SC16 are human checklists, labelled `manual`.
- **Rust:** stories that touch `atomicd/` need Rust 1.98.0 through `rustup`, which the pinned
  toolchain file installs.
- **Order:** the list is in topological order, so filing in this order gives every story a higher
  issue number than each of its dependencies.
- **Sizes:** S is up to about 200 lines of non-test code (or docs, CI and Compose only), M about
  200 to 450, and L about 450 to 600 or with unusually heavy tests.

| Key | Issue | Story | Blocked by | Size | Notes |
|---|---|---|---|---|---|
| SC1 | [#69](https://github.com/Zaba505/atomic-doc-editor-poc/issues/69) | **atomicd**: create the crate and serve libatomic's handlers on a unix socket | — | L | Adds the Rust verify commands and the `atomicd` CI job |
| SC2 | [#70](https://github.com/Zaba505/atomic-doc-editor-poc/issues/70) | **atomicd**: check the caller, the method and the contract version on every call | SC1 | M |  |
| SC3 | [#71](https://github.com/Zaba505/atomic-doc-editor-poc/issues/71) | **atomicd**: sign every record with the sidecar's identity | SC1 | M |  |
| SC4 | [#72](https://github.com/Zaba505/atomic-doc-editor-poc/issues/72) | **atomicd**: push with credentials resolved inside the sidecar | SC1, SC2 | M | Builds on SC2's `HostSync` |
| SC5 | [#73](https://github.com/Zaba505/atomic-doc-editor-poc/issues/73) | **proto**: vendor atomic's 0.22.1 contract and generate the go client | — | M | Adds the generated-code check |
| SC6 | [#74](https://github.com/Zaba505/atomic-doc-editor-poc/issues/74) | **atomicrpc**: dial the sidecar and read status, views, remotes and the version | SC5 | L |  |
| SC7 | [#75](https://github.com/Zaba505/atomic-doc-editor-poc/issues/75) | **atomicrpc**: record and create and switch views | SC6 | M |  |
| SC8 | [#76](https://github.com/Zaba505/atomic-doc-editor-poc/issues/76) | **atomicrpc**: push the current view | SC6 | M |  |
| SC9 | [#77](https://github.com/Zaba505/atomic-doc-editor-poc/issues/77) | **bootstrap**: verify the working copy through the sidecar | SC6 | M |  |
| SC10 | [#78](https://github.com/Zaba505/atomic-doc-editor-poc/issues/78) | **editor**: take the identity from recorded changes instead of whoami | SC7 | M |  |
| SC11 | [#79](https://github.com/Zaba505/atomic-doc-editor-poc/issues/79) | **app**: run the editor on the sidecar and remove the atomic cli adapter | SC8, SC9, SC10 | L | Removes the interop vet command |
| SC12 | [#80](https://github.com/Zaba505/atomic-doc-editor-poc/issues/80) | **compose**: build and run the clone job, the sidecar and the editor together | SC2, SC3, SC4, SC11 | L | Adds the image CI job |
| SC13 | [#81](https://github.com/Zaba505/atomic-doc-editor-poc/issues/81) | **e2e**: exercise the editor's operations against the real sidecar | SC12 | M | **Requires Docker**; adds the e2e vet command and the e2e run in the images job |
| SC14 | [#82](https://github.com/Zaba505/atomic-doc-editor-poc/issues/82) | **docs**: explain how to run the stack with compose | SC12 | S | Also marks design.md §3 and §4.1 as superseded |
| SC15 | [#83](https://github.com/Zaba505/atomic-doc-editor-poc/issues/83) | **acceptance**: check the compose stack against a real atomic.storage project | SC13, SC14 | M | `manual`; replaces #35 |
| SC16 | [#84](https://github.com/Zaba505/atomic-doc-editor-poc/issues/84) | **discussion**: ask atomic to publish atomicd, with this poc as the reference | SC15 | S | `manual`; carries section 7 |

---

## 11. Risks and open questions

| # | Risk | Recommendation |
|---|---|---|
| R1 | **Dependency drift:** Cargo doesn't keep a seeded pin, and libatomic fails to build. | SC1 checks `cargo tree` against Atomic's lockfile. If it drifts, pin the crates that matter (redb, tonic, prost) with exact `=` versions in `atomicd/Cargo.toml`. |
| R2 | **Copied handler code** (§3.5, §3.6) drifts from upstream when the pin moves. | Each copy names its source function and commit; moving the pin means diffing them. Section 7 asks upstream to make the copies unnecessary. |
| R3 | **Build time:** an uncached libatomic build takes minutes, in CI and in the backlog loop. | Cache the Rust build in CI (§9); keep image builds out of the verify list. |
| R4 | **UIDs differ** between containers, for example under rootless Podman, or the host user doesn't own `~/.atomic`. | SD13 and `compose.podman.yaml`; SC15 checks a real host. |
| R5 | **Concurrent CLI use:** a terminal running `atomic` against the same working copy while the sidecar runs. Atomic coordinates through kernel file locks, and expects waits or lock errors rather than corruption, but its own design assumes no concurrent daemon [src]. | Document "use the editor or the CLI, not both at once" (SC14). UNVERIFIED; SC15 runs one concurrent record to see. |
| R6 | **The tracked check by Status** (§4.3) disagrees with design.md's `log`-based check for some path. | SC13 checks a tracked, a deleted, an untracked and an ignored file on a real repository. |
| R7 | **Push over the sidecar behaves differently on atomic.storage** from the CLI the old design was checked against. | SC15. |
| R8 | **design.md D6 is wrong** about signing (§3.5): the CLI-based editor on `main` records unsigned changes. | SC14 marks D6 as contradicted. The sidecar fixes it for this PoC; B1 reports it upstream. |
