# atomic-doc-editor-poc: the sidecar design

- **Status:** the design the sidecar stories are cut from. Nothing here is implemented yet.
- **Date:** 2026-11-30. Amended 2026-12-01 with section 12, runtime setup, after the owner's
  feedback from the manual acceptance run (#83). Amended 2026-12-14 with section 13: public
  projects, a read-only editor, and no identity.
- **Targets:** libatomic and the `atomic` CLI 0.22.1 (rev `bf9893a`, tag `v0.22.1`), Rust 1.98.0,
  tonic 0.12, and the Go toolchain and humus versions in [`go.mod`](../go.mod).
- **Relation to [docs/design.md](design.md):** this design replaces the atomic CLI adapter
  (design.md §3) and the clone half of startup (design.md §4.1). Everything else in design.md
  still holds unless a section here says otherwise: the working copy's file access (§4.2–§4.5),
  the hypermedia UI and the dirty model (§5), the session and request guards (§8.1), and the
  editor's gates (D2–D5, D8–D10, D13, D14, D17, D19, D20).
- **Location:** this file is `docs/sidecar.md`. Stories cite it by section number and heading,
  for example "docs/sidecar.md §3.5 Signing records". The numbering of sections 1 to 13 is
  stable. Section 12 supersedes parts of sections 1 to 9, and section 13 parts of sections 1 to
  12; each superseded passage carries a note that names the replacing subsection, and the text
  below the note stays as the record.

**How the claims were established.** The statements about Atomic were established by reading
Atomic's source at commit `bf9893adb57dccbaa8f7e14277e02d060d74bf53`, and by one experiment with
atomic 0.22.1 in a throwaway repository with a throwaway identity, with no network access. Each
statement carries a provenance tag:

| Tag | Provenance |
|---|---|
| **[src]** | Read in Atomic's source at the pinned commit. Paths are relative to the root of [atomicdotdev/atomic](https://github.com/atomicdotdev/atomic/tree/bf9893adb57dccbaa8f7e14277e02d060d74bf53). |
| **[lab]** | A targeted experiment with atomic 0.22.1, run to settle one question. §13.4's ran on 2026-12-14 with the 0.23.2 CLI and `curl`, against atomic.storage. |
| **[host]** | This repository's own code, or Go's, tonic's or Docker Compose's documented behaviour, or podman-compose 1.6.0's source (`podman_compose.py`). |
| **[owner]** | Reported by the owner from their own machine (Fedora, SELinux enforcing, Podman 5.8, podman-compose 1.6.0). |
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

> **Changed by §13.** The sidecar now holds no identity and only reads; the editor only shows
> files. Section 13 keeps the pattern and drops the signing and the writes.

### 1.3 In scope

- A Rust sidecar, `atomicd`, that serves libatomic's handlers for the editor's operations, checks
  its caller, signs records and resolves push credentials itself.
- A Go client for the contract, generated from Atomic's own `.proto` files.
- Moving the editor from the CLI adapter to the sidecar, with the same user-facing behaviour.
- A Docker Compose stack that builds and runs the clone job, the sidecar and the editor.
  (Section 12 removes the clone job: the stack is the sidecar and the editor, and the user picks
  the project and view in the editor.)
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

**Decisions after the manual acceptance run (#83).** The owner ran the stack against a real
project and asked for three changes, quoted verbatim:

- "It should just be a single compose invocation"
- "the project should be selectable at runtime to setup from the user so they don't have to set a
  url env var"
- "the view should be selected instead of a default env var value"

The owner then decided how (section 12 is the design):

- **The setup lives in atomicd.** atomicd adds its own small setup service, beside libatomic's
  handlers and outside libatomic's vendored contract, which has no clone RPC. It lists
  workspaces, projects and a project's remote views, and clones a chosen project and view into
  the working copy. The identity and credentials stay inside the sidecar; the editor never sees
  them. atomicd starts with no working copy and serves only the setup calls, plus health, until a
  clone succeeds; then it serves the repository handlers as before. An existing working copy on
  restart skips setup.
- **The picker uses lists**, chosen in order: workspace, then project, then view, all from
  atomic.storage, as `atomic workspace list`, `atomic project list -w <ws> --format json` and
  `atomic view list --remote` do. All three work on the owner's machine [owner].
- **The goals:** a single Compose invocation, no `DOCEDIT_PROJECT_URL` and no default
  `DOCEDIT_VIEW`. The user picks both in the editor at runtime.

This reverses the clone decision above ("One-shot CLI container"): the one-shot job is what kept
the stack from starting with one command under podman-compose (§12.9).

**Decisions of 2026-12-14** (section 13 is the design). After learning that atomic.storage serves
public projects without credentials, the owner asked, verbatim:

- "lets plan stories to refactor this project to remove identity integration and support cloning
  for only public projects"
- "instead of a `clone` init container, lets define a custom gRPC service and attach it to the
  `atomicd` server so I can achieve the desired architecture which is just having the UX container
  communicate with the the Atomic sidecar"

Section 12's setup service already is that custom service, and SC23 (#107) removes the clone job.
The owner then decided:

- **Push:** removed (answered "Remove push").
- **Recording:** none. "Lets make it read only for now and I'll return to adding edit support
  later". The editor stops saving, recording, pushing, creating views and switching views.
- **The org:** typed on the setup page (answered "Typed on the setup page"), with the server URL
  as an atomicd setting defaulting to `https://atomic.storage`.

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
| SD16 | **atomicd serves its own setup service**, `atomicd.setup.v1.SetupService`, defined in `atomicd/proto/` and never in `third_party/atomic/proto/`. It has five methods: GetSetupState, ListWorkspaces, ListProjects, ListRemoteViews and StartClone (§12.2). | There is no clone RPC and no listing RPC in Atomic's contract [src]. The vendored contract stays verbatim (SD9), so the sidecar's own calls live in their own package. Decided by the owner (§1.5). |
| SD17 | **atomicd has three phases:** `UNCONFIGURED`, `CLONING` and `READY`. It starts `READY` when the working copy exists, and `UNCONFIGURED` when the path is missing or an empty directory. Before `READY`, only Health, GetCapabilities and the setup methods are served; every other allowlisted method gets `FAILED_PRECONDITION` (§12.3). | Decided by the owner (§1.5). The repository handlers need a registered repository (SD3), which only exists once a clone has succeeded. |
| SD18 | **The caller never sends a URL.** It names a workspace slug, a project slug and a view name. atomicd builds every atomic.storage URL itself, from `$ATOMIC_CONFIG_DIR/config.toml`'s server profile, exactly as the CLI's `build_client_with_org` does (§12.4). | A credential the sidecar mints must never go to a host the caller chose (SD6). Slugs can't redirect a token; a URL can. |
| SD19 | **atomicd clones with its own port of the CLI's clone**, `HostClone`: the atomic-api path of `atomic-cli/src/commands/clone/command.rs`, without the Git bootstrap, `--all-views`, `--download-only` and `--into-existing`. It refuses a view the remote doesn't list, so it never makes an empty view (§12.5). | `atomic-cli` has no library target [src], so its clone can't be called. The CLI is a separate crate, so everything its clone calls in Atomic's library crates is public; only the CLI's own helpers need copying [src]. The CLI's "view not found on remote — starting empty" path is what silently made an empty `dev` view [owner]. |
| SD20 | **The working copy stays at a path fixed by configuration**, `ATOMICD_REPOSITORY` in atomicd and `DOCEDIT_WORKDIR` in the editor, both `/workspace/${DOCEDIT_WORKCOPY:-project}`. The user picks what goes there, never where (§12.7). | The two containers must agree on the path without talking about it (SD12), and "an existing working copy skips setup" needs one place to look. |
| SD21 | **The editor starts before setup.** It serves the setup pages until the sidecar reports `READY`, then verifies the working copy and switches to the editor, without a restart (§12.8). | The editor is the only UI. The link with the session token is printed once, at start, so the editor can't wait for setup before listening. |
| SD22 | **Compose runs two long-running services and no one-shot job.** `clone`, `DOCEDIT_PROJECT_URL` and `DOCEDIT_VIEW` are removed (§12.9). | podman-compose gives a service `--requires` on every service it depends on, transitively [host]. A one-shot dependency leaves the editor in `Created` with "internal libpod error" [owner]. |

**Earlier decisions that section 12 changes.** Their rows above stay as the record:

- **SD3** still holds once the sidecar is `READY`. Before that no repository is registered, and
  ResolveRepository is refused like every other repository method (SD17).
- **SD4** still holds, and now covers setup too: the listings and the clone authenticate as the
  sidecar's identity, and nothing else.
- **SD11** is superseded by SD16 to SD19 and SD22: there is no clone job, and the editor still
  never clones; it asks the sidecar to.
- **SD12** still holds for the path. Its reason changes: atomicd clones into an existing empty
  directory itself (§12.7), so the working copy no longer has to be removable.

**Section 13 adds SD24 to SD26** (§13.2), and supersedes SD4, SD5, SD6 and SD15 there.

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

> **Superseded in part by §12.** There is no `clone` container. `atomicd` also serves its own
> setup service, and clones the project the user picks in the editor. Only `atomicd` mounts
> `/atomic-config`.

> **Superseded in part by §13.1.** No container mounts `/atomic-config` or holds an identity,
> atomicd reaches atomic.storage anonymously, and the editor mounts `/workspace` read-only.

### 2.2 Repository layout

| Path | What it holds |
|---|---|
| `atomicd/` | The sidecar: `Cargo.toml`, `Cargo.lock`, `rust-toolchain.toml`, `src/`, `tests/`, `Dockerfile`. |
| `third_party/atomic/proto/` | The contract's `.proto` files, copied verbatim from `libatomic/proto/atomic/` at the pinned commit, with a `README.md` that names the commit. |
| `buf.yaml`, `buf.gen.yaml` | Code generation for the Go client. |
| `internal/atomicpb/` | Generated Go types and gRPC clients. Never edited by hand. |
| `internal/atomicrpc/` | The Go client: dialing, per-call metadata, the operations behind `editor.Repo` and `bootstrap`, and error decoding. |
| `deploy/clone/` | The clone job's `Dockerfile` and `clone.sh`. Section 12 removes `clone.sh` and renames the directory `deploy/atomic-cli/`: the release CLI image stays only as the end-to-end variant's init job (§12.9). |
| `atomicd/proto/` | The sidecar's own setup service, `atomicd/setup/v1/setup.proto` (§12.2). |
| `internal/atomicpb/setuppb/` | Generated Go types and client for the setup service. Never edited by hand. |
| `internal/setup/` | The setup vocabulary: workspaces, projects, remote views, the sidecar's phase and its errors (§12.8). |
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

Section 12 changes the module again: a new `internal/setup`, the setup calls in
`internal/atomicrpc`, setup pages in `internal/web`, and two startup modes in `internal/app`
(§12.8).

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

> **Changed by §12.3.** `--repository` names where the working copy is or will be. It must be
> absolute and its parent must exist. A missing path, or an empty directory, starts the sidecar
> `UNCONFIGURED` instead of stopping it. A new `--clone-timeout <seconds>` (`ATOMICD_CLONE_TIMEOUT`,
> default 900) bounds a clone.

> **Changed by §13.3.** `--identity` and `ATOMICD_IDENTITY` are removed, and `--server-url`
> (`ATOMICD_SERVER_URL`) and `--single-tenant` (`ATOMICD_SINGLE_TENANT`) are added.
> `ATOMIC_CONFIG_DIR` names a directory private to atomicd's container.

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

> **Extended by §12.2.** The allowlist also holds the five setup methods,
> `/atomicd.setup.v1.SetupService/GetSetupState`, `…/ListWorkspaces`, `…/ListProjects`,
> `…/ListRemoteViews` and `…/StartClone`. Before the sidecar is `READY`, only Health,
> GetCapabilities and those five are served (§3.4, check 6).

> **Superseded by §13.3.** The allowlist is read-only: GetChange, Record, CreateView,
> SwitchView and PushChanges leave it, RepositoryMutationService isn't registered, and
> SyncService is `SyncImpl` behind check 5's guard.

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
6. **Phase (added by §12.3).** Until the sidecar is `READY`, every allowlisted method except
   Health, GetCapabilities and the setup methods gets `FAILED_PRECONDITION` with the message
   `atomicd:NOT_CONFIGURED: …`. The check runs after the allowlist and the contract version, so a
   denied method is still `PERMISSION_DENIED` in every phase.

### 3.5 Signing records

> **Superseded by §13.3.** atomicd records nothing and holds no identity, so `HostMutation` is
> deleted. The findings below stay as the record, and B1 still stands.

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

> **Superseded by §13.3.** There is no push. `HostSync` is deleted.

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

> **Superseded in part by §12.3.** Startup step 4 becomes "inspect the working copy's path": a
> working copy is registered and the sidecar starts `READY`; a missing path or an empty directory
> starts it `UNCONFIGURED`; a path left by an interrupted clone is removed first. Shutdown also
> cancels a clone in progress. The identity is still loaded at step 3, and a missing identity
> still stops the sidecar.

> **Changed by §13.3.** Step 3, loading the identity, is gone.

### 3.8 Testing

> **Changed by §13.9.** No test creates an identity. The signature and push tests go with what
> they tested.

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

> **Changed by §13.7.** There is no push, so no `DOCEDIT_PUSH_TIMEOUT`, and no Record or Push to
> carry a request ID.

### 4.3 Operation mapping

> **Changed by §13.7.** `Remotes`, `Record`, `CreateView`, `SwitchView` and `Push` leave
> `editor.Repo`, and the push results below no longer apply. Startup verification still reads
> `origin` through ListRemotes.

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

> **Changed by §13.7.** The rows that only Record, the view mutations and Push produce go, with
> the unsigned-change check.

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

> **Changed by §12.8.** `DOCEDIT_PROJECT_URL` is gone. Verification runs when the sidecar is
> `READY`, at startup or after setup. Step 3 requires an `origin` that `repo.ParseRemoteURL`
> accepts, and that URL is the project the editor shows. Step 2 also requires that `DOCEDIT_WORKDIR`
> is the sidecar's working copy (GetSetupState's `working_copy`).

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

> **Superseded by §13.7.** The editor names no identity anywhere.

- `editor.Repo` drops `Whoami` and `IdentityByName`, and the editor no longer has an identity
  setting.
- The record flash and the push dialog name the identity from the authors of the last recorded
  change. Before the first record of a run, the UI says "signed by the sidecar's identity".
- The no-identity banner goes away: the sidecar refuses to start without an identity (SD4), so
  the stack doesn't start.

---

## 5. Compose

> **Superseded in part by §12.9.** The `clone` service and §5.2 are gone; `atomicd` starts
> first and the editor after it is healthy. §5.3 to §5.5 still hold, except that `/atomic-config`
> is mounted in `atomicd` only, and the clone image is now the end-to-end variant's init image.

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

> **Changed by §13.8.** Nothing mounts `${ATOMIC_HOST_CONFIG}`, and the editor mounts
> `/workspace` read-only.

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

> **Changed by §12.9.** `DOCEDIT_PROJECT_URL` and `DOCEDIT_VIEW` are removed from the `.env` file
> and from every service. `DOCEDIT_CLONE_TIMEOUT` becomes atomicd's `ATOMICD_CLONE_TIMEOUT`
> (default 900). The editor gains `DOCEDIT_SIDECAR_WAIT` (default 60 s). The tables below are the
> record of the clone-job design.

> **Changed by §13.3 and §13.8.** `ATOMIC_HOST_CONFIG`, `ATOMICD_IDENTITY` and
> `DOCEDIT_PUSH_TIMEOUT` are removed. atomicd gains `ATOMICD_SERVER_URL` and
> `ATOMICD_SINGLE_TENANT`, and its `ATOMIC_CONFIG_DIR` names a private directory.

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
| W2 | No Clone RPC. | Was: a one-shot container running the release CLI (§5.2). Now: atomicd's own setup service, with a port of the CLI's clone (§12.5). |
| W3 | No RPC lists a remote's views. ListViews can't: its `RepositoryRef.authority` must be `"local"`, and it needs a registered repository (`DaemonState::resolve`) [src]. | Was: the clone job ran `atomic view list --remote` (§5.2). Now: atomicd calls `HttpRemote::list_view_refs` itself (§12.4). |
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
| W17 | No RPC lists workspaces or projects. The management client, `StorageClient`, is public in `atomic-remote`, but resolving which server, org and identity to use (`build_client_with_org`) lives only in the CLI [src]. | atomicd repeats the CLI's resolution, about 60 lines, over `atomic-config` and `atomic-remote` (§12.4). |
| W18 | The CLI's clone is about 1,400 lines in a binary-only crate, and its library pieces aren't composed anywhere else; when the requested view is missing it makes an empty view and succeeds. | atomicd ports the atomic-api path, and refuses a view the remote doesn't list (§12.5). |

> **Changed by §13.** The code behind W5 and W6 is deleted, because nothing records or pushes.
> W10 and W16 no longer affect the PoC. W17's workaround becomes atomicd's own anonymous GETs
> (§13.4). The rows stay as findings for the discussion.

**Findings to report as issues upstream**, separately from the discussion:

| # | Finding | Evidence |
|---|---|---|
| B1 | `atomic record --identity=<name>` in 0.22.1 records an **unsigned** change in the default service mode, with no warning; a comment in `atomic-cli/src/commands/rpc.rs` says the handler adds signing credentials, and it doesn't. | §3.5 [src][lab] |
| B2 | A request without `repository` panics ViewService and SyncService handlers. | §3.4, SD2 [src] |
| B3 | `atomic sandbox open` in the default local mode mints a grant into the CLI process's in-memory store, which is gone when the command exits, so remote sandboxes need a host Atomic doesn't ship. | `libatomic/src/daemon/state.rs`, `sandbox_grants.rs` [src]; not run |

---

## 8. Security

> **Extended by §12.10** for the setup service: the same socket boundary, the caller never sends a
> URL, and every message is redacted.

> **Changed by §13.6.** No container holds a secret key or a token.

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
- **Runtime setup** adds its own tests (§12.11) and an end-to-end variant with no working copy
  (SC24). It changes the verify list only if SC20 needs a second generated-code path (§12.2).
- **Section 13** changes the tests as §13.9 says. The verify list doesn't change.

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

**Runtime setup (section 12)** adds eight stories, SC17 to SC24. Each is also blocked by SC13
(#81), which was in flight when they were planned. SC14 (#82) is now blocked by SC23 too, so the
README describes the single-invocation flow, and SC15 (#83) re-checks the stack after both.

| Key | Issue | Story | Blocked by | Size | Notes |
|---|---|---|---|---|---|
| SC17 | [#101](https://github.com/Zaba505/atomic-doc-editor-poc/issues/101) | **atomicd**: serve a setup service that lists workspaces, projects and remote views | SC13 | L | Adds `atomicd/proto/` and `build.rs` |
| SC18 | [#102](https://github.com/Zaba505/atomic-doc-editor-poc/issues/102) | **atomicd**: start without a working copy and serve only setup until one exists | SC13, SC17 | M | Phases, the phase check, the marker; a `Cloner` seam that SC19 fills |
| SC19 | [#103](https://github.com/Zaba505/atomic-doc-editor-poc/issues/103) | **atomicd**: clone the chosen project and view into the working copy | SC13, SC18 | L | The CLI clone port; the `/code` stub |
| SC20 | [#104](https://github.com/Zaba505/atomic-doc-editor-poc/issues/104) | **atomicrpc**: generate the go client for the setup service and call it | SC13, SC17 | M | `internal/atomicpb/setuppb`, `internal/setup` |
| SC21 | [#105](https://github.com/Zaba505/atomic-doc-editor-poc/issues/105) | **web**: pick the workspace, project and view on a setup page | SC13, SC20 | L |  |
| SC22 | [#106](https://github.com/Zaba505/atomic-doc-editor-poc/issues/106) | **app**: start the editor before setup and switch to editing once the working copy is ready | SC13, SC21 | M | Removes `DOCEDIT_PROJECT_URL` |
| SC23 | [#107](https://github.com/Zaba505/atomic-doc-editor-poc/issues/107) | **compose**: start the sidecar and the editor with one compose invocation and no project settings | SC13, SC19, SC22 | M | **Requires Docker or Podman**; removes the clone job |
| SC24 | [#108](https://github.com/Zaba505/atomic-doc-editor-poc/issues/108) | **e2e**: exercise the setup service against the real sidecar with no working copy | SC13, SC23 | M | **Requires Docker** |

**Public projects, read-only, no identity (section 13)** adds seven stories, SC26 to SC32. SC25 is
#115's. SC26 and SC29 wait for #115, which rewrites `internal/atomicrpc`, and SC26 also for SC23
(#107), which changes the end-to-end tests. They change three open stories:

- **SC24 (#108)** is blocked by SC32 too. It drops its throwaway identity and `config.toml`, and
  passes an org in every setup call (§13.9).
- **SC14 (#82)** is blocked by SC32 too. The README describes public projects, a read-only editor
  and no identity.
- **SC15 (#83)** checks a public project anonymously, with no identity on the host.

| Key | Issue | Story | Blocked by | Size | Notes |
|---|---|---|---|---|---|
| SC26 | [#118](https://github.com/Zaba505/atomic-doc-editor-poc/issues/118) | **editor**: show files read-only, without save or record | SC23, #115 | M | Removes the changes page |
| SC27 | [#119](https://github.com/Zaba505/atomic-doc-editor-poc/issues/119) | **editor**: remove push and view creation and switching | SC26 | M | Removes `DOCEDIT_PUSH_TIMEOUT` |
| SC28 | [#120](https://github.com/Zaba505/atomic-doc-editor-poc/issues/120) | **atomicd**: serve atomic's methods read-only | SC27 | M | Deletes `HostMutation` and `HostSync` |
| SC29 | [#121](https://github.com/Zaba505/atomic-doc-editor-poc/issues/121) | **setup**: ask for the org on the setup page | #115 | M | Adds `org` to the setup messages; atomicd ignores it until SC30 |
| SC30 | [#122](https://github.com/Zaba505/atomic-doc-editor-poc/issues/122) | **atomicd**: list and clone public projects anonymously | SC29 | L | Adds `ATOMICD_SERVER_URL` and `ATOMICD_SINGLE_TENANT` |
| SC31 | [#123](https://github.com/Zaba505/atomic-doc-editor-poc/issues/123) | **atomicd**: drop the identity | SC28, SC30 | M | Reserves `Server.identity`; removes the setup page's identity rows |
| SC32 | [#124](https://github.com/Zaba505/atomic-doc-editor-poc/issues/124) | **compose**: run the stack without an identity | SC23, SC27, SC31 | S | **Requires Docker or Podman** |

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
| R9 | **The clone port** (§12.5) drifts from the CLI's clone when the pin moves, or behaves differently from it on atomic.storage. | Its header names the upstream file and commit, as the Record copy does (R2). SC19 tests it against a stub; SC15 (#83) runs it against atomic.storage. Section 7 (W18) asks upstream for a clone in the contract. |
| R10 | **The scaffold view:** `Repository::init` makes a shared root view (`dev`), and a remote view of the same name with another scope or parent fails to apply unless the scaffold goes first [src]. | The port keeps the CLI's `reconcile_scaffold_view` and `remove_park_view`, and initializes with `Repository::init_with_view(<path>, <chosen view>)`, so the scaffold is the chosen view rather than `dev`. SC19 tests a remote `dev` draft, and a remote with only `main`, which leaves no local `dev` view. |
| R11 | **A single `up` still fails under podman-compose** for a reason this design didn't see, for example the health condition or the named socket volume. | §12.9 relies on podman-compose's own source [host], and the editor waits for the sidecar itself (`DOCEDIT_SIDECAR_WAIT`). UNVERIFIED on the owner's machine; SC23 runs the single invocation on a Podman host, and SC15 (#83) checks it again. |
| R12 | **The server profile** in the owner's `config.toml` isn't what §12.4 assumes: no `default_org`, a `single_tenant` server, or a profile bound to another identity. | The resolution is the CLI's own [src], and `atomic workspace list` works on the owner's machine [owner]. A profile bound to another identity is refused with a message that names both (§12.4). |
| R13 | **Listing and cloning need the network** inside the sidecar's container, which until now only pushed. | Nothing in the stack limits egress today. SC23 lists workspaces from inside the container on a real host. |
| R14 | **An org with more than 20 public workspaces, or a workspace with more than 20 public projects,** shows only the first 20, as the CLI does (§13.4). | Accepted for the PoC. The query parameter for the next page is UNVERIFIED; reading `metadata.totalPages` and asking for more is a later story if it matters. |
| R15 | **atomic.storage answers anonymous requests differently** from §13.4: a private project's status code, a rate limit, or a minimum client version that refuses 0.22.1 without a token. | §13.4's checks used the 0.23.2 CLI and `curl`. SC30 runs the real listing and clone when its machine has network access, and SC15 (#83) by hand. |
| R16 | **Something atomicd calls writes to `ATOMIC_CONFIG_DIR`** during a clone, as the CLI's anonymous clone wrote `identities/config.toml` and `logs/` into its empty one [lab]. | The directory is private to the container and writable (§13.3), so a write fails nothing and leaks nothing. SC31 checks what lands there. |

**Open questions for the owner:**

- **Q1. An empty project.** A project with no views on atomic.storage can't be cloned, because
  there is nothing to clone (§12.8). Should setup instead offer to start an empty working copy
  with a new view, and push it later? This design says no: the PoC proves the sidecar, not
  project creation.
- **Q2. More than one org or server profile.** Setup lists the workspaces of the default org on
  the default server profile only, as the CLI does without `--org` or `--server` (§12.4). Should
  the picker start with the org instead? *Answered by SD26 (§13.2): the page asks for the org
  first, and the server is a setting.*
- **Q3. Changing the project later.** `READY` is final until the stack stops (§12.3); switching
  projects means removing the working copy. Is that enough for the PoC, or should setup offer
  "start over"?
- **Q4. Editing again** (§13.7). When editing comes back, who authors a recorded change: a name
  and email set on atomicd, the user in the record form, or an identity again? And does push
  come back, which needs an identity? Section 13 leaves both open.

---

## 12. Runtime setup

This section designs the owner's decisions from after the acceptance run (§1.5): one Compose
command, and the project and view picked in the editor. It supersedes the clone job (SD11, §5.2)
and amends §3, §4.5, §5, §6 and §8, which carry notes pointing here.

### 12.1 The flow

```
 browser                editor                       atomicd                   atomic.storage
   │ open the link        │ GetSetupState ─────────────▶ UNCONFIGURED
   │◀── setup page ───────│ ListWorkspaces ────────────▶ ─────────────────────▶ GET /workspaces
   │ pick a workspace ───▶│ ListProjects(ws) ──────────▶ ─────────────────────▶ GET /workspaces/<ws>/projects
   │ pick a project ─────▶│ ListRemoteViews(ws, p) ────▶ ─────────────────────▶ GET …/projects/<p>/refs/views
   │ pick a view, Clone ─▶│ StartClone(ws, p, view) ───▶ CLONING (its own task)
   │ polls every 2 s ────▶│ GetSetupState ─────────────▶ CLONING, progress   ─▶ GET …/projects/<p>/code
   │                      │ GetSetupState ─────────────▶ READY (repository registered)
   │                      │ Verify (§4.5), open the working copy, build the editor
   │◀── HX-Redirect: / ───│
```

The editor sends slugs and a view name, never a URL (SD18). The identity, the token and the
project's URL are made and used inside the sidecar.

> **Changed by §13.5.** The page asks for the org first, and every call carries it. There is no
> identity and no token.

### 12.2 The setup service

**Where it lives.** `atomicd/proto/atomicd/setup/v1/setup.proto`, proto package
`atomicd.setup.v1` (SD16). It imports nothing from Atomic's contract, so the vendored files stay
verbatim (SD9).

- **Rust:** `atomicd/build.rs` compiles it with `protox` and `tonic-build`, as libatomic compiles
  its own contract (`libatomic/build.rs`) [src], at the versions in Atomic's lockfile.
- **Go:** `buf.yaml` gains the module `atomicd/proto`. `buf.gen.yaml` gains a managed override for
  that module's files only, which sets `go_package` to
  `github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb`. The existing plugins, with
  their `module=` option and `clean: true`, then write it to `internal/atomicpb/setuppb/`, so the
  verify list's generated-code check covers it unchanged. SC20 confirmed it with one template. The
  override is restricted with `path: atomicd`, not `module:`: buf v2's `module` key takes a BSR
  name (`registry/owner/name`), which neither local module has, while every file of the setup
  module has a path starting `atomicd/` and every file of Atomic's contract one starting `atomic/`.

```proto
syntax = "proto3";
package atomicd.setup.v1;

service SetupService {
  rpc GetSetupState(GetSetupStateRequest) returns (SetupState);
  rpc ListWorkspaces(ListWorkspacesRequest) returns (ListWorkspacesResponse);
  rpc ListProjects(ListProjectsRequest) returns (ListProjectsResponse);
  rpc ListRemoteViews(ListRemoteViewsRequest) returns (ListRemoteViewsResponse);
  rpc StartClone(StartCloneRequest) returns (SetupState);
}

enum Phase {
  PHASE_UNSPECIFIED = 0;
  PHASE_UNCONFIGURED = 1;
  PHASE_CLONING = 2;
  PHASE_READY = 3;
}

enum Reason {
  REASON_UNSPECIFIED = 0;
  REASON_CONFIG = 1;       // config.toml, the server profile or the identity can't be used
  REASON_AUTH = 2;         // atomic.storage refused the identity (401, 403), or no usable key
  REASON_OFFLINE = 3;      // connect, DNS or TLS failure, or a request timeout
  REASON_NOT_FOUND = 4;    // the workspace, project or view isn't on the remote
  REASON_REMOTE = 5;       // any other refusal from atomic.storage
  REASON_TIMEOUT = 6;      // the clone took longer than ATOMICD_CLONE_TIMEOUT
  REASON_CLONE = 7;        // the clone failed locally: init, apply or materialize
  REASON_INTERRUPTED = 8;  // the sidecar stopped during a clone; found at the next start
}

message SetupState {
  Phase phase = 1;
  string working_copy = 2;           // ATOMICD_REPOSITORY, absolute
  optional Choice choice = 3;        // CLONING and READY
  optional Failure last_failure = 4; // UNCONFIGURED after a failed clone; cleared by StartClone
  optional Progress progress = 5;    // CLONING only
}
message Choice {
  string workspace = 1;
  string project = 2;
  string view = 3;
  string project_url = 4;            // https://<org>.<host>/workspaces/<ws>/projects/<p>/code
}
message Failure { Reason reason = 1; string message = 2; }
message Progress { string step = 1; uint64 changes_done = 2; uint64 changes_total = 3; }

message GetSetupStateRequest {}
message ListWorkspacesRequest {}
message ListWorkspacesResponse {
  Server server = 1;
  repeated Workspace workspaces = 2; // sorted by slug
}
message Server {
  string url = 1;                    // the server profile's URL
  string org = 2;                    // the org slug
  string identity = 3;               // the sidecar's identity's name
}
message Workspace { string slug = 1; string name = 2; string visibility = 3; }
message ListProjectsRequest { string workspace = 1; }
message ListProjectsResponse { repeated Project projects = 1; } // sorted by slug
message Project {
  string slug = 1;
  string name = 2;
  string default_view = 3;
  string visibility = 4;
  optional string description = 5;
}
message ListRemoteViewsRequest { string workspace = 1; string project = 2; }
message ListRemoteViewsResponse {
  string project_url = 1;
  repeated RemoteView views = 2;     // sorted by name
}
message RemoteView {
  string name = 1;
  string scope = 2;                  // "shared" or "draft"
  optional string parent = 3;
  uint64 change_count = 4;
}
message StartCloneRequest { string workspace = 1; string project = 2; string view = 3; }
```

These names are the design. SC17 may rename a field for the generators, and says so in its pull
request.

> **Changed by §13.5.** The requests and `Choice` gain `org`, `Server.identity` is reserved, and
> `REASON_CONFIG` and `REASON_AUTH` are no longer sent.

**Phases per method:**

| Method | `UNCONFIGURED` | `CLONING` | `READY` |
|---|---|---|---|
| GetSetupState | served | served, with `progress` | served; `choice` comes from `origin` and the current view |
| ListWorkspaces, ListProjects, ListRemoteViews | served | served | served |
| StartClone | accepted: the phase becomes `CLONING` and the call returns at once | `atomicd:SETUP_IN_PROGRESS` | `atomicd:ALREADY_CONFIGURED` |

**Errors.** The service returns a gRPC status whose message starts `atomicd:<REASON>: `, the same
shape as libatomic's `atomic:<CODE>: ` (§4.4). A client decodes the prefix first:

| Condition | Code | Prefix |
|---|---|---|
| A repository method before `READY` (§3.4, check 6) | `FAILED_PRECONDITION` | `atomicd:NOT_CONFIGURED` |
| StartClone while `CLONING` | `FAILED_PRECONDITION` | `atomicd:SETUP_IN_PROGRESS` |
| StartClone when `READY` | `FAILED_PRECONDITION` | `atomicd:ALREADY_CONFIGURED` |
| A slug or view name that breaks §12.10's rules | `INVALID_ARGUMENT` | `atomicd:INVALID_ARGUMENT` |
| `REASON_CONFIG` | `FAILED_PRECONDITION` | `atomicd:CONFIG` |
| `REASON_AUTH` | `UNAUTHENTICATED` | `atomicd:AUTH` |
| `REASON_OFFLINE` | `UNAVAILABLE` | `atomicd:OFFLINE` |
| `REASON_NOT_FOUND` | `NOT_FOUND` | `atomicd:NOT_FOUND` |
| `REASON_REMOTE` | `UNKNOWN` | `atomicd:REMOTE` |

The prefix matters most for `UNAVAILABLE`: without one, it means the sidecar itself is down
(§4.4). A failed clone is never an RPC error, because StartClone has already returned; it arrives
as the state's `last_failure`.

### 12.3 atomicd's lifecycle

> **Changed by §13.3.** There is no identity to load at startup, and the configuration gains
> `--server-url` and `--single-tenant`.

**Startup** keeps §3.7's steps 1 to 3: the socket, its mode and the identity. A missing identity
still stops the sidecar. Step 4 now inspects `ATOMICD_REPOSITORY`:

| What is there | What happens |
|---|---|
| The path isn't absolute, or its parent is missing | The sidecar stops, naming `--repository`, as today. |
| The clone marker `<parent>/.<name>.atomicd-clone` exists (§12.5) | A clone was interrupted. The sidecar removes what that clone made (the path, or only its entries when the marker says the directory existed before), removes the marker, then applies the rows below. `last_failure` becomes `REASON_INTERRUPTED`. |
| Nothing | `UNCONFIGURED`. |
| An empty directory | `UNCONFIGURED`. |
| The root of an Atomic working copy | Registered (SD3), and `READY`. Setup is skipped. |
| Anything else: a file, a non-empty directory that isn't a working copy, or a directory inside one | The sidecar stops, naming `--repository`, as today. |

**Transitions:**

- `UNCONFIGURED` → `CLONING`: StartClone is accepted.
- `CLONING` → `READY`: the clone succeeded and the repository is registered. The phase changes only
  after registration finishes, so no call sees a half-made repository.
- `CLONING` → `UNCONFIGURED`: the clone failed or timed out. What it made is removed first, and
  `last_failure` says why.
- `READY` lasts for the life of the process. Choosing another project means stopping the stack and
  removing the working copy (§12.7).

**Health.** `Health` returns `SERVING` in every phase. The Compose health check asks whether the
socket is served, not whether there is a repository. Otherwise the editor, which hosts the setup
page, could never start.

**Shutdown.** SIGTERM or SIGINT during `CLONING` cancels the clone. The clone's task removes what
it made and the marker, and `serve` waits for it within `stop_grace_period` (40 s). A process
killed before then leaves the marker, and the next start cleans up.

**Configuration:**

- `--repository` / `ATOMICD_REPOSITORY`: as §3.2, except that the path may be missing or an empty
  directory.
- `--clone-timeout <seconds>` / `ATOMICD_CLONE_TIMEOUT`: positive; default 900, the old
  `DOCEDIT_CLONE_TIMEOUT` default.
- `ATOMIC_CONFIG_DIR`: as §3.2. Setup also reads its `config.toml` (§12.4).

### 12.4 Listing: reaching atomic.storage

> **Superseded by §13.4.** No `config.toml`, no identity and no token: the server is
> `ATOMICD_SERVER_URL`, the org comes from the request, and every call is anonymous.

atomicd resolves the server exactly as the CLI's `build_client_with_org` and
`resolve_org_with_server` do (`atomic-cli/src/commands/client.rs`) [src], without the `--org` and
`--server` overrides. It resolves again on every call, so an edited `config.toml` takes effect
without a restart:

1. **Config.** `atomic_config::GlobalConfig::load()` reads `$ATOMIC_CONFIG_DIR/config.toml`. It
   only reads, and a missing file is an empty config [src].
2. **Server profile.** `resolve_server(None)`: the `[servers.<default_server>]` profile, else the
   legacy `[server]` block [src].
   - A profile without `url` is `REASON_CONFIG`, with the CLI's hint "Run 'atomic identity
     register <server-url>' first" [src].
   - A `url` with a user name or a password is `REASON_CONFIG`, because the URL is shown to the
     user.
3. **Org.** The profile's `default_org`, else the identity's name [src].
4. **Identity.** The sidecar's own (SD4). When the profile names an `identity` other than the
   sidecar's, the call is `REASON_CONFIG`, naming both. Otherwise atomic.storage would answer with
   a 401 that names neither, as a comment in the CLI warns [src].
5. **Org URL.** `ServerConfig::org_base_url(org)`: `<scheme>://<org>.<host>[:port]`, or the URL
   unchanged when the profile is `single_tenant` [src].
6. **Token.** `atomic_remote::auth::token::get_token(<server url>, <identity>)` mints a
   self-signed EdDSA JWT locally, with no network call [src]. It opens the store with
   `open_default`, so the read-only mount needs the store's files to exist already, as push does
   (W10).
7. **Client.** `atomic_remote::StorageClient::new(<org url>, <org>, <token>)` [src].

The calls:

| Method | atomic.storage call | The CLI command that does the same [src] |
|---|---|---|
| ListWorkspaces | `StorageClient::list_workspaces`: `GET <org url>/workspaces` | `atomic workspace list` |
| ListProjects | `StorageClient::list_projects(ws)`: `GET <org url>/workspaces/<ws>/projects` | `atomic project list -w <ws>` |
| ListRemoteViews | `HttpRemote::with_config(<project url>, attach_identity(<config>, <project url>, Some(<identity>)))`, then `list_view_refs()`: `GET <org url>/workspaces/<ws>/projects/<p>/refs/views` | `atomic view list --remote` |

- **ListRemoteViews' token (SC17).** atomicd puts the token step 6 minted into
  `HttpRemoteConfig` as `Authorization: Bearer <token>` itself, instead of calling
  `attach_identity`. The header is the same one, but `attach_identity` mints for the apex it
  guesses by removing the URL's first host label, which is wrong for a single-tenant profile, and
  sends no header at all when minting fails. A token that can't be minted is `REASON_AUTH`
  instead.
- **The project URL** is `<org url>/workspaces/<ws>/projects/<p>/code`, the "VCS URL" that
  `atomic project show` prints [src]. `repo.ParseProjectURL` accepts it [host].
- **ListViews can't list a remote.** `DaemonState::resolve` refuses any `RepositoryRef.authority`
  other than `"local"`, and a reference needs a registered repository [src] (W3).
- **Timeouts.** `StorageClient` sets no request timeout [src], so atomicd bounds each listing call
  at 30 s itself, and gives `HttpRemoteConfig` the same 30 s. A call that runs out is
  `REASON_OFFLINE`. The caller's own deadline also ends it.
- **Agent identities** are out of scope. The CLI adds a delegation certificate for them [src];
  atomicd doesn't.

### 12.5 Cloning

> **Changed by §13.4.** The clone sends no token, and builds the project URL from
> `ATOMICD_SERVER_URL` and the request's org.

`HostClone` is a port of the atomic-api path of `atomic-cli/src/commands/clone/command.rs`
(SD19). Its header names the file and the pinned commit, as `HostMutation`'s does (§3.5).

**StartClone** checks its fields (§12.10). Then, under the phase lock, it moves `UNCONFIGURED` to
`CLONING`, records the choice, clears `last_failure`, and returns. The rest runs in a task the
sidecar owns, not the call, so a client that disconnects or times out doesn't stop it:

1. **Marker.** Write `<parent>/.<name>.atomicd-clone`, recording whether the path already existed
   as an empty directory.
2. **Resolve** the server, org, identity and project URL (§12.4).
3. **Check the view.** `list_view_refs()` must list the chosen view. Otherwise the clone fails with
   `REASON_NOT_FOUND`, and its message names the views the project has. This replaces the CLI's
   "not found on remote — starting empty" path, which made the empty `dev` view [owner][src].
4. **Directory.** Create the path, or use the existing empty directory. The CLI itself creates the
   directory, then calls `Repository::init` on it [src], so an empty directory works.
5. **The port,** in the CLI's order [src]:
   1. `Repository::init_with_view` with the chosen view, so a remote without `dev` leaves no local
      `dev` (R10), then `begin_workspace_txn(Reconcile)`;
   2. `HttpRemote::with_config`, with the sidecar's identity attached and the clone timeout;
   3. `sync_pull` for the view, then `libatomic::identity_transport::reconcile_after_fetch`;
   4. the view's manifest chain from the pack. No chain is `REASON_NOT_FOUND`, never an empty view;
   5. saving the missing changes;
   6. `reconcile_scaffold_view`, `apply_view_manifest` from root to leaf, and `remove_park_view`
      (R10);
   7. importing the pack's sidecar objects;
   8. `align_to_view` and `materialize`;
   9. `add_remote_default("origin", <project url>)`;
   10. the set-ID convergence check, and the content index, whose failure is only a warning, as in
       the CLI.
6. **Register** the repository (SD3), with the function startup uses.
7. **Finish.** Remove the marker. The phase becomes `READY`.

**Left out** of the port: the Git bootstrap, `--all-views`, `--download-only`, `--into-existing`,
`--insecure`, and all printing.

- Every Atomic function the port calls is public, because the CLI is another crate [src]. What it
  copies is the CLI's own helpers. SC19 settled the size: `atomicd/src/host_clone.rs` is 492 lines
  of code, 673 with its comments, before its tests.
- New dependencies: `atomic-config` and `atomic-objects`, at the pinned `rev`. Both are already in
  the lockfile through `atomic-remote` [src].

**Progress.** The task updates `progress.step` (`connecting`, `fetching`, `saving`, `applying`,
`materializing`, `configuring`) and the change counts as it goes.

**Failure.** On an error, the timeout or a shutdown, the task removes what it made: the path, if
it created it, or only the path's entries, if the directory existed before. It never follows a
symbolic link out of the path. Then it removes the marker and sets `last_failure`. This is
design.md D15's rule, now in the sidecar.

**Timeout.** `ATOMICD_CLONE_TIMEOUT` bounds the whole task, and is also `HttpRemoteConfig`'s
per-request timeout. Network steps are cancelled when it passes. Blocking steps (apply,
materialize) run on `spawn_blocking` and can't be interrupted, so the task checks the deadline
between steps, and reports `REASON_TIMEOUT` once the current step returns.

### 12.6 Concurrency

- **One phase.** The phase, the choice, `last_failure` and `progress` live behind one mutex, in a
  `Setup` value that the setup service and the check layer share. No lock is held across I/O.
- **Two StartClone calls at once.** The move from `UNCONFIGURED` to `CLONING` is a compare and set
  under that mutex. Exactly one call is accepted; the other gets `atomicd:SETUP_IN_PROGRESS`. Two
  editor tabs, or the editor and another client, can't start two clones.
- **A clone in progress.** GetSetupState and the listings are served. StartClone gets
  `SETUP_IN_PROGRESS`. Every repository method gets `NOT_CONFIGURED`, because nothing is
  registered until the clone has finished.
- **Listings** don't touch the working copy and take no lock, so they run alongside each other
  and alongside a clone.
- **After `READY`,** libatomic's per-repository mutex and the editor's semaphore apply as before
  (§3.7).
- **In the editor,** every tab polls the same sidecar state, and the switch from setup to editing
  runs once, under a mutex (§12.8).

### 12.7 Where the working copy goes

- **Fixed by configuration** (SD20). `ATOMICD_REPOSITORY` and `DOCEDIT_WORKDIR` are both
  `/workspace/${DOCEDIT_WORKCOPY:-project}` (SD12). The user picks what is cloned, not where.
- **Not one folder per project,** such as `/workspace/<project>`. The editor and the sidecar would
  have to agree on a path chosen at runtime, and "an existing working copy skips setup" would need
  a search, and a rule for several candidates.
- **The editor checks** that `DOCEDIT_WORKDIR` equals GetSetupState's `working_copy` at startup.
  When it doesn't, the editor stops with exit status 78, naming `DOCEDIT_WORKDIR`.
- **An existing working copy** is used as it is, whatever project it holds, and the editor shows
  the project from `origin`. To pick another project, stop the stack, then remove or rename the
  folder.
- **The parent,** `/workspace`, is the host folder `DOCEDIT_HOST_WORKSPACE`. It must exist; the
  sidecar never creates it. The clone marker sits there, beside the working copy, while a clone
  runs.
- **An empty directory** is used in place, and kept on failure, so a user can make the folder in
  advance, or mount it.

### 12.8 The editor

> **Changed by §13.5 and §13.7.** The setup page asks for the org first, the identity and the
> `REASON_AUTH` and `REASON_CONFIG` rows go, and the editor it switches to is read-only.

**Packages:**

| Package | Change |
|---|---|
| `internal/setup` | **New.** The vocabulary: `Phase`, `State`, `Choice`, `Failure`, `Progress`, `Server`, `Workspace`, `Project`, `RemoteView`, and `Error{Op, Reason, Message}`. Its reasons are §12.2's, plus `Unavailable` (the sidecar is down) and `Timeout` (the call's deadline passed). |
| `internal/atomicrpc` | Gains the setup calls over `setuppb`: `SetupState`, `Workspaces`, `Projects`, `RemoteViews` and `StartClone`. It decodes the `atomicd:<REASON>:` prefix into a `*setup.Error`. Like the existing calls, they set no deadline of their own and send the contract version header; their callers in `web` and `app` give each one the `DOCEDIT_RPC_TIMEOUT` deadline. |
| `internal/web` | Gains the setup pages, over an interface it declares, with exactly those five calls. |
| `internal/bootstrap` | `Want.Project` goes. Step 3 requires an `origin` that `repo.ParseRemoteURL` accepts, and returns it as `Outcome.Project`. |
| `internal/app` | Starts in setup mode or editing mode, and switches once (below). `DOCEDIT_PROJECT_URL` goes; `DOCEDIT_SIDECAR_WAIT` is added. |

**Startup** (`app.Init`):

1. The host check and the settings, as before, without `DOCEDIT_PROJECT_URL`. New:
   `DOCEDIT_SIDECAR_WAIT`, a positive duration, default 60 s.
2. Dial, as before.
3. **Wait for the sidecar.** Call GetSetupState until it answers, retrying every second until
   `DOCEDIT_SIDECAR_WAIT` has passed. The pause comes from the host: `app.Host` gains a
   `Sleep(ctx, d) error`, and tests pass one that returns at once. Compose already starts the
   editor after the sidecar is healthy; the wait covers an orchestrator that doesn't.
4. `working_copy` must equal `DOCEDIT_WORKDIR` (§12.7).
5. The session token and the certificate, as before.
6. **`READY`:** run Verify (§4.5, as changed), open the working copy and build the editor, as
   today. This is editing mode. **Otherwise,** setup mode, and nothing under `DOCEDIT_WORKDIR` is
   opened.
7. Listen, and print the link. In setup mode the line ends `(setup: pick a project)` instead of
   naming the project and the view.

**The switch.** `app` serves one handler, which holds either the setup handler or the editor's,
behind a mutex. When the status poll sees `READY`, it asks the switch to finish. The first caller,
under the mutex:

1. runs Verify;
2. opens the working copy and sweeps the editor's leftover temporary files;
3. builds the editor and its web handler;
4. swaps the handler.

Later callers find the switch done. On a failure, the setup page shows it (escaped, D16), nothing
is swapped, and the next poll tries again. Whatever the switch opens is closed by an `OnStop` that
`Init` registers up front, because nothing can register one after startup.

**Routes in setup mode.** Every one sits behind the session token (D19) and design.md §8.1's
guards, and every POST needs `HX-Request: true` (D17):

| Method | Path | Response |
|---|---|---|
| GET | `/setup[?workspace=<ws>[&project=<p>]]` | The full page. `UNCONFIGURED`: `last_failure`, if any, then the workspaces, plus the projects and views of the ones in the query, so the page works without JavaScript. `CLONING`: the progress panel. `READY`: 303 to `/`. |
| GET | `/setup/projects?workspace=<ws>` | Fragment: the workspace's projects. |
| GET | `/setup/views?workspace=<ws>&project=<p>` | Fragment: the project's remote views as radio buttons, and a Clone button. |
| POST | `/setup/clone` | Fields `workspace`, `project` and `view`. Calls StartClone and returns the progress fragment. 409 with the progress fragment on `SETUP_IN_PROGRESS`; `HX-Redirect: /` on `ALREADY_CONFIGURED`; 422 on `INVALID_ARGUMENT`. |
| GET | `/setup/status` | Fragment, polled with `hx-trigger="every 2s"`. `CLONING`: the progress. `READY`: the switch, then `HX-Redirect: /`. `UNCONFIGURED`: the failure, and the picker again, with the last choice selected. |
| any | every editor route | GET: 303 to `/setup`. Any other method: 409, "setup isn't finished". |

In editing mode, `/setup` and its fragments answer with a 303 to `/`.

**Picking.** Workspaces, then projects, then views, each a list from the sidecar. No view is
selected in advance: the project's `default_view` is labelled "(project default)", and the user
picks one (§1.5). After a failed clone, the user's own last choice is selected.

**What the page says:**

| Case | Message, and what's offered |
|---|---|
| No workspaces | "No workspaces in org `<org>` on `<server>` for identity `<name>`." The CLI command that creates one, and Reload. |
| A workspace with no projects | "No projects in workspace `<ws>`." The CLI command that creates one, and Back. |
| A project with no views | "Project `<p>` has no views on atomic.storage yet, so there is nothing to clone. Push a view to it with the atomic CLI first." No Clone button (Q1). |
| `REASON_AUTH` | "atomic.storage refused identity `<name>`." How to register it (`atomic identity register https://atomic.storage`), and Retry. |
| `REASON_OFFLINE` | "Couldn't reach `<server>`." Retry. |
| `REASON_CONFIG` | The sidecar's message, then "Fix `~/.atomic/config.toml`, then Retry." |
| The sidecar is unavailable | "The sidecar isn't answering." A 503, and Retry. |
| A clone that failed (`REASON_CLONE`, `REASON_REMOTE`, `REASON_NOT_FOUND`) | The failure's message, above the picker. |
| `REASON_TIMEOUT` | "The clone took longer than `ATOMICD_CLONE_TIMEOUT` allows, and was removed." |
| `REASON_INTERRUPTED` | "The last clone was interrupted, and its partial working copy was removed." |
| Verify fails after `READY` | Verify's message, and Retry. |

### 12.9 Compose

> **Changed by §13.8.** `/atomic-config`, `ATOMIC_HOST_CONFIG` and `ATOMICD_IDENTITY` go, and the
> editor mounts `/workspace` read-only.

**Services:**

| Service | Starts after | Mounts |
|---|---|---|
| `atomicd` | — | `/workspace` (rw), `/atomic-config` (ro), `atomicd-socket` at `/run/atomicd` |
| `editor` | `atomicd` healthy | `/workspace` (rw), `atomicd-socket` at `/run/atomicd` |

- **Removed:** the `clone` service, `deploy/clone/clone.sh`, and `DOCEDIT_PROJECT_URL` and
  `DOCEDIT_VIEW` from `compose.yaml`, `deploy/compose.env.example` and the editor's settings.
- **Renamed:** `DOCEDIT_CLONE_TIMEOUT` becomes `ATOMICD_CLONE_TIMEOUT`, passed to `atomicd`.
- **Kept:** §5.3 to §5.5, except that `ATOMIC_HOST_CONFIG` is mounted in `atomicd` only.
- **`compose.podman.yaml`** keeps `userns_mode: keep-id` and `security_opt: [label=disable]` on
  `atomicd` and `editor`, and drops its `clone` entry. An override for a service that the base
  file no longer has would define a service with no image.
- **The release CLI image** moves from `deploy/clone/` to `deploy/atomic-cli/`, with `atomic` as
  its entrypoint. Only `compose.e2e.yaml` uses it, for its `init` job. That file now declares
  `atomicd`'s dependency on `init` itself, because `compose.yaml` no longer has `clone`. The
  `images` CI job builds it and checks `atomic --version`, as before.

**One invocation:** `docker compose up --build`, or
`podman compose -f compose.yaml -f compose.podman.yaml up --build`.

- **Why podman-compose failed before.** It gives each container `--requires=` every service it
  depends on, transitively (`flat_deps` and `rec_deps` in `podman_compose.py`) [host]. So the
  editor required the one-shot `clone` container, which had exited, and stayed in `Created` with
  "internal libpod error" [owner].
- **Why it works now.** The editor's only dependency is `atomicd`, which keeps running.
  podman-compose 1.6 enforces `condition: service_healthy` with `podman wait
  --condition=healthy`, on Podman 4.6 or later [host]. The editor's own wait (§12.8) covers the
  rest.
- **UNVERIFIED** on the owner's machine (R11). SC23 runs the single invocation on a Podman host,
  and SC15 (#83) checks it again with a real project.

**The `.env` file:** `DOCEDIT_HOST_WORKSPACE`, `DOCEDIT_WORKCOPY`, `ATOMIC_HOST_CONFIG`,
`ATOMICD_IDENTITY`, `DOCEDIT_UID`, `DOCEDIT_GID`, `DOCEDIT_PORT` and `ATOMICD_CLONE_TIMEOUT`, with
§6's meanings. No variable names a project or a view.

### 12.10 Security

> **Changed by §13.6.** There is no identity and no token, and an org has its own input rule.

- **The same boundary.** The setup service is on the same socket, behind the same checks (§3.4):
  the peer UID, the allowlist (now with the five setup methods), the contract version header
  (the Go client sends it on every call), and no credential metadata.
- **The caller never sends a URL** (SD18). atomicd builds every URL from `config.toml` and the
  slugs, so no caller can send a token the sidecar mints to another host.
- **Input rules,** checked before any network call:
  - A workspace or project slug is 1 to 100 bytes of ASCII letters, digits, `-`, `_` and `.`, and
    isn't `.` or `..`. It can't add a path segment, a query, a fragment, userinfo or a percent
    escape.
  - A view name is 1 to 255 bytes of UTF-8 with no control characters. StartClone also needs it in
    the remote's list (§12.5).
- **Redaction.** Every message the service returns or logs goes through one function, which:
  - removes the userinfo from any URL in it;
  - never includes a header value or a token: tokens are minted only after the checks pass, and no
    message is built from request headers;
  - for `REASON_AUTH` and `REASON_OFFLINE`, uses atomicd's own sentence, naming the server, the org
    and the identity, never `RemoteError`'s text;
  - for `REASON_REMOTE`, redacts `RemoteError`'s text and cuts it to 500 bytes.
- **Logs:** method names, durations, outcomes, phase changes and reasons. Never slugs, URLs,
  messages or bodies (§8).
- **The filesystem.** A clone writes only under `ATOMICD_REPOSITORY` and to its marker, and cleanup
  removes only what the clone made (§12.5).
- **The editor** shows messages HTML-escaped (D16) and never logs them. The setup POST has every
  guard the editor's other mutations have.
- **The identity** is still loaded once, at startup (SD4). Setup authenticates as that identity
  and no other, and refuses a server profile bound to another identity (§12.4).

### 12.11 Testing

> **Changed by §13.9.** The server is `ATOMICD_SERVER_URL`, no test creates an identity, and the
> stub checks that no request carries `Authorization`.

**Rust,** in-process, with §3.8's fixtures and nothing beyond loopback:

- **The server:** a `config.toml` in the temporary `ATOMIC_CONFIG_DIR`, whose profile has
  `url = "http://127.0.0.1:<port>"`, a `default_org` and `single_tenant = true`. The org URL is
  then the stub's own address, with no subdomain [src].
- **The stub:** an HTTP server on 127.0.0.1, as the push tests use, answering:
  - `GET /workspaces`;
  - `GET /workspaces/<ws>/projects`;
  - `GET /workspaces/<ws>/projects/<p>/refs/views`;
  - the `/code` sync pull, with a hand-built `SyncPack`, as Atomic's own
    `atomic-cli/tests/it/clone_sidecar_integration_test.rs` does [src].

  It records each request's `Authorization` header, so a test can check that the token was minted
  for the sidecar's identity.
- **What they cover:**
  - each phase against every allowlisted method;
  - concurrent StartClone calls, with exactly one accepted;
  - a clone that reaches `READY`, with `origin`, the current view, the files, and a working
    ResolveRepository;
  - a view the remote doesn't list;
  - a remote with only `main`, which leaves no local `dev` (R10);
  - a 401, giving `AUTH`; a closed port, giving `OFFLINE`;
  - a stalled stub with a 1 s clone timeout, giving `TIMEOUT` and leaving nothing behind;
  - a marker at startup;
  - an empty directory, kept on failure;
  - a URL with userinfo, and a profile bound to another identity, both giving `CONFIG`;
  - no returned or logged string containing the token or a password.

**Go:**

- `atomicrpc`: a fake `SetupService` over `bufconn`; each prefix decoded; deadlines.
- `web`: the setup pages over a fake of the interface: each phase, each row of §12.8's message
  table, the guards on POST, the poll's redirect, and the editor's routes in setup mode.
- `app`: startup against a fake sidecar in each phase; the wait, with a fake `Sleep`; a
  `DOCEDIT_WORKDIR` mismatch, giving exit status 78; concurrent polls that run the switch once,
  under `-race`.

**End to end** (SC24): a variant that starts `atomicd` with no working copy, and a `config.toml`
pointing at a closed port. From another container, it checks that:

- Health is `SERVING`, and the phase is `UNCONFIGURED`;
- ResolveRepository is `NOT_CONFIGURED`;
- ListWorkspaces is `OFFLINE`;
- StartClone ends `UNCONFIGURED`, with `REASON_OFFLINE`, and leaves no directory and no marker.

A successful clone needs atomic.storage, so SC15 (#83) covers it by hand.

**The verify list** doesn't change, unless SC20 finds that the per-module override doesn't work
(§12.2).

---

## 13. Public projects, read-only, no identity

This section designs the owner's decisions of 2026-12-14 (§1.5): no Atomic identity anywhere,
only public projects, and an editor that only reads. It supersedes the identity, signing and push
parts of sections 3 to 8 and 12, which carry notes pointing here. SD23 and SC25 belong to #115,
which was planned before this section, so this one starts at SD24 and SC26.

### 13.1 What the stack is now

```
 browser (htmx, app.js)
   │  HTTPS on 127.0.0.1:<port>, published by Compose; session cookie (unchanged)
   ▼
 ┌─ container: editor ──────────────────────────────┐
 │ setup pages, then the read-only editor            │
 │ reads /workspace/<name> (mounted read-only)       │
 └───────────────┬──────────────────────────────────┘
                 │ gRPC over a Unix socket (volume: atomicd-socket)
                 ▼
 ┌─ container: atomicd ─────────────────────────────┐
 │ tower layer: peer UID, read-only allowlist,       │
 │ contract version, phase                           │
 │ libatomic's read handlers + SetupService          │
 │ no identity, no Atomic config from the host       │
 └───────────────┬──────────────────────────────────┘
                 │ HTTPS, anonymous: list and clone public projects
                 ▼
          <org>.atomic.storage

 bind mount: ${DOCEDIT_HOST_WORKSPACE} → /workspace   (atomicd rw, editor ro)
```

- **The editor talks only to atomicd.** It has no Atomic code, never calls atomic.storage, and
  has no way to change the working copy.
- **atomicd is the only process with Atomic code,** and the only one that reaches atomic.storage.
  Its one write is the clone (§12.5).
- **Nothing holds a secret.** No container mounts `~/.atomic`, and no request carries a token.

### 13.2 Decisions

| # | Decision | Why |
|---|---|---|
| SD24 | **No identity, public projects only.** atomicd loads no identity, mints no token and sends no `Authorization` header. It lists and clones anonymously, which atomic.storage allows for public projects only. | Decided by the owner (§1.5). Anonymous reads work: atomic.storage answers the listing calls and `refs/views` without credentials, with public entries only, and the release CLI clones a public project with an empty config directory [lab, §13.4]. |
| SD25 | **The sidecar is read-only.** atomicd serves no Atomic method that writes. Its only write is StartClone's (§12.5). The editor shows files, the tree and the views, and changes nothing: no save, record, push, view creation or view switch. | Decided by the owner: "make it read only for now", with editing to come back later (§1.5). Push can't work without an identity anyway: anonymous access is read-only. Switching views rewrites the working copy, and a clone brings one view. |
| SD26 | **The user types the org; the server is a setting.** The setup page asks for the org first. atomicd's `ATOMICD_SERVER_URL` names the server, default `https://atomic.storage`, and `ATOMICD_SINGLE_TENANT` marks a server whose URL is already the org's. | Decided by the owner (§1.5). The org came from the identity's `config.toml` profile, or from the identity's name (§12.4), and neither exists now. It answers Q2 (§11). |

**Earlier decisions that this section changes.** Their rows in §1.6 stay as the record:

- **SD4, SD5 and SD6** are superseded by SD24 and SD25: there is no identity, no Record handler
  and no push.
- **SD15** no longer applies: nothing records.
- **SD16 and SD17** still hold. The five setup methods keep their names, and their requests gain
  an `org` (§13.5).
- **SD18** still holds, for a new reason: there is no credential to send anywhere, but a URL from
  the caller would let anyone who can open the socket make atomicd fetch any URL. An org can only
  pick a subdomain of the configured server.
- **SD19** still holds, without the token (§13.4).

### 13.3 The read-only sidecar (SD25)

**Services.** atomicd registers DaemonService (`DaemonImpl`), RepositoryQueryService
(`QueryImpl`), ViewService (`ViewImpl`), SyncService (`SyncImpl`, behind §3.4's missing-repository
guard) and its own SetupService. It no longer registers RepositoryMutationService. `HostMutation`
(§3.5) and `HostSync` (§3.6) are deleted, with the code copied from libatomic for them (W5, W6).

**The allowlist:**

| Method | Used for |
|---|---|
| `/atomic.DaemonService/Health` | the healthcheck |
| `/atomic.DaemonService/GetCapabilities` | the version check (§4.5) |
| `/atomic.DaemonService/ResolveRepository` | the `RepositoryRef` (§4.5) |
| `/atomic.RepositoryQueryService/Status` | file states, and the tracked check (§4.3) |
| `/atomic.ViewService/ListViews` | views |
| `/atomic.SyncService/ListRemotes` | the project, from `origin` (§4.5) |
| the five setup methods | setup (§12.2) |

GetChange, Record, CreateView, SwitchView and PushChanges leave it, and get `PERMISSION_DENIED`
in every phase, like any other method off the list (§3.4, check 2).

**Lifecycle.** §3.7's startup loses step 3, loading the identity. A missing identity no longer
stops atomicd, because none is looked for.

**Configuration:**

- **Removed:** `--identity` and `ATOMICD_IDENTITY`.
- **Added:**
  - `--server-url <url>` / `ATOMICD_SERVER_URL`: the server, default `https://atomic.storage`.
    It must be an absolute `http` or `https` URL with a host, no userinfo, no query, no fragment,
    and an empty path or `/`. Anything else stops atomicd at startup, naming the flag, like
    `--repository`.
  - `--single-tenant` / `ATOMICD_SINGLE_TENANT`: a boolean, default false. With it, the server URL
    is used unchanged as every org's URL, as a `single_tenant` profile is [src]. Tests use it to
    reach a stub on 127.0.0.1, which has no subdomains.
- **`ATOMIC_CONFIG_DIR`** is still required, because libatomic falls back to `$HOME/.atomic`
  without it [src]. It now names a directory private to atomicd's container, never the host's
  `~/.atomic`: the atomicd image creates `/atomicd-config` the way it creates `/run/atomicd`, and
  Compose sets `ATOMIC_CONFIG_DIR=/atomicd-config` without mounting anything there. atomicd itself
  never reads it. UNVERIFIED whether anything atomicd calls writes there during a clone; SC31
  checks.

### 13.4 Reaching atomic.storage anonymously (SD24, SD26)

This replaces §12.4's resolution. Every call resolves from scratch:

1. **Server:** `ATOMICD_SERVER_URL`.
2. **Org:** the request's `org`, checked against §13.6's rules before anything else.
3. **Org URL:** `<scheme>://<org>.<host>[:port]`, or the server URL unchanged with
   `ATOMICD_SINGLE_TENANT`, as `ServerConfig::org_base_url` builds it [src].
4. **No credentials.** No identity store is opened, no token is minted, and no request carries an
   `Authorization` header.

**The calls:**

| Method | atomic.storage call |
|---|---|
| ListWorkspaces | `GET <org url>/workspaces` |
| ListProjects | `GET <org url>/workspaces/<ws>/projects` |
| ListRemoteViews | `HttpRemote::with_config(<project url>, <config>)`, then `list_view_refs()`: `GET <org url>/workspaces/<ws>/projects/<p>/refs/views` |
| StartClone | `HostClone` (§12.5), over an `HttpRemote` built the same way |

- **Not `StorageClient`.** Its constructor takes a bearer token and sends it on every request
  [src], and atomic.storage answers an empty bearer with 401 [lab]. atomicd sends the two listing
  GETs itself with `reqwest`, at the version Atomic's lockfile pins (0.12.28, already in
  `atomicd/Cargo.lock` through `atomic-remote`). It decodes the response into `atomic-remote`'s
  public `ApiResponse<Vec<WorkspaceInfo>>` and `ApiResponse<Vec<ProjectInfo>>` [src].
- **The `HttpRemoteConfig`** has the 30 s timeout of §12.4 and no headers.
- **Public only.** atomicd drops any workspace or project whose `visibility` isn't `public`.
  Anonymously, atomic.storage returns only public ones anyway [lab], so this is a second check.
- **One page,** as before: `StorageClient` reads one page and so does the CLI [src], and a page is
  20 entries [lab] (R14).
- **Errors.** An HTTP 401, 403 or 404 on any of the four calls is `REASON_NOT_FOUND`, with
  atomicd's own sentence, for example "project `oss/atomic-skills` in org `atomic` isn't public,
  or doesn't exist". UNVERIFIED which of the three a private project answers; SC30 records what a
  project that doesn't exist answers. `REASON_AUTH` and `REASON_CONFIG` are no longer sent. Their
  values stay in the enum, which only grows.
- **The project URL** is still `<org url>/workspaces/<ws>/projects/<p>/code` (§12.4).

**What was checked** [lab], on 2026-12-14, with `curl` and the 0.23.2 release CLI rather than
0.22.1, against the `atomic` org's public `oss` workspace:

- `GET https://atomic.atomic.storage/workspaces` answered 200 with one workspace, `oss`, while its
  `metadata.total` was 4: the other three aren't public.
- `GET …/workspaces/oss/projects` answered 200 with 17 projects, all public.
- `GET …/workspaces/oss/projects/atomic-skills` and `…/refs/views` answered 200. The project's
  `default_view` is `dev`, which isn't one of its views, so the picker must keep not choosing a
  view in advance (§12.8).
- With an empty `ATOMIC_CONFIG_DIR` and `HOME`, `atomic clone --view release
  https://atomic.atomic.storage/workspaces/oss/projects/atomic-skills/code` cloned 21 changes and
  32 files and passed its convergence check.
- With the default view, `dev`, the CLI printed "View 'dev' not found on remote — starting empty"
  and exited 0, leaving an empty repository. `HostClone` already refuses a view the remote doesn't
  list (SD19).

UNVERIFIED that `HostClone`, ported from 0.22.1, clones anonymously the same way, and that
atomic.storage accepts a 0.22.1 client without a token (R15). SC30 checks both when it has
network access, and SC15 (#83) again by hand.

### 13.5 The setup service (SD26)

The service keeps its five methods and its phases (§12.2). Its messages change, add-only:

```proto
message ListWorkspacesRequest { string org = 1; }
message ListProjectsRequest { string workspace = 1; string org = 2; }
message ListRemoteViewsRequest { string workspace = 1; string project = 2; string org = 3; }
message StartCloneRequest { string workspace = 1; string project = 2; string view = 3; string org = 4; }
message Choice {
  string workspace = 1;
  string project = 2;
  string view = 3;
  string project_url = 4;
  string org = 5;                    // READY: the first label of origin's host; "" when single-tenant
}
message Server {
  reserved 3;
  reserved "identity";
  string url = 1;                    // ATOMICD_SERVER_URL
  string org = 2;                    // the request's org
}
```

- **Every method that reaches atomic.storage** needs `org`. An empty or invalid one is
  `atomicd:INVALID_ARGUMENT`, before any request.
- **Errors:** §12.2's table without the `REASON_CONFIG` and `REASON_AUTH` rows.
- **The order of the stories:** SC29 adds the fields and the page's org step while atomicd still
  resolves the org from `config.toml`, so it ignores them until SC30. `main` works after each
  merge. SC31 reserves `Server.identity`.

**The editor's setup pages** (amends §12.8):

| Method | Path | Change |
|---|---|---|
| GET | `/setup[?org=<org>[&workspace=<ws>[&project=<p>]]]` | Without `org`, the page is a form with one field, the org. With it, the workspaces of that org, then as before. |
| GET | `/setup/projects?org=<org>&workspace=<ws>` | Gains `org`. |
| GET | `/setup/views?org=<org>&workspace=<ws>&project=<p>` | Gains `org`. |
| POST | `/setup/clone` | Gains the field `org`. |

- **The org field** trims spaces and lowercases what the user typed, and the page shows the org it
  lists, with a link back to the org form.
- **Messages:** the "No workspaces" row says "No public workspaces in org `<org>` on `<server>`."
  The `REASON_AUTH` and `REASON_CONFIG` rows go: a current atomicd never sends them. A
  `REASON_NOT_FOUND` from a listing shows its message, with a link back to the org form.

### 13.6 Security (amends §8 and §12.10)

- **The socket boundary** is unchanged (§3.4), with the shorter allowlist (§13.3).
- **No secrets.** There is no identity, secret key or token in any container. §8's bullet on the
  secret key, §12.10's on the identity, and the token parts of §12.10's redaction no longer apply.
- **Input rules,** added to §12.10's: an org is 1 to 63 bytes of `a`–`z`, `0`–`9` and `-`, and
  doesn't start or end with `-`: one DNS label. It can't add a host label, a port, a path or
  userinfo.
- **Redaction** still applies to every message. `ATOMICD_SERVER_URL` can't hold userinfo, so no
  URL atomicd builds has one.
- **The working copy** can only be changed by atomicd, through StartClone. The editor's mount is
  read-only (§13.8), and the editor has no route that writes (§13.7).

### 13.7 The editor, read-only (SD25)

**Routes:**

| Kept | Removed |
|---|---|
| `GET /`, `GET /files/<path>`, `GET /tree`, `GET /views`, `GET /static/<file>`, the setup routes | `PUT /files/<path>` (save), `GET` and `POST /changes` (record), `GET /views/new` and `POST /views` (create a view), `PUT /views/current` (switch), `GET` and `POST /push` |

A removed route answers as any unknown path or method does.

**Packages:**

| Package | Change |
|---|---|
| `internal/editor` | `Repo` keeps `Status`, `Views` and `Tracked`, and loses `Record`, `CreateView`, `SwitchView`, `Push` and `Remotes`. `Files` loses `Write`. `Save`, `Record`, `Changes`, `CreateView`, `SwitchView`, `PushPlan` and `Push` go, with the authors of the last record and the push state P(V). |
| `internal/web` | The file page shows the text with no editing control. The overview lists the local views and marks the current one, with no switch, create or push controls. File state badges from Status stay. Nothing offers an action on them. |
| `internal/atomicrpc` | Loses Record, CreateView, SwitchView and Push, and the §4.4 rows only they produce: `NothingToRecord`, `ConflictMarkers`, `Stale`, `UnrecordedChanges`, `ViewExists`, `ViewNotFound`, every `REMOTE` row, `RemoteNotConfigured`, `Unauthenticated` as `Auth`, and the unsigned-change check. `repo.Kind` values nothing produces go too. |
| `internal/app` | `DOCEDIT_PUSH_TIMEOUT` goes, with its bound on the write timeout. The switch from setup to editing (§12.8) no longer sweeps temporary files: nothing writes them, and the mount is read-only. |
| `internal/bootstrap` | Unchanged: it still reads `origin` through ListRemotes. |

§4.6 no longer applies: the editor names no identity anywhere.

**Adding edits back** is out of scope. It reopens SD5's question, who authors a change, and push
needs an identity again (Q4).

### 13.8 Compose (amends §12.9)

| Service | Starts after | Mounts |
|---|---|---|
| `atomicd` | — | `/workspace` (rw), `atomicd-socket` at `/run/atomicd` |
| `editor` | `atomicd` healthy | `/workspace` (ro), `atomicd-socket` at `/run/atomicd` |

- **Removed:** the `/atomic-config` mount, `ATOMIC_HOST_CONFIG` and `ATOMICD_IDENTITY`.
- **Added to `atomicd`:** `ATOMIC_CONFIG_DIR=/atomicd-config` (§13.3), and
  `ATOMICD_SERVER_URL=${ATOMICD_SERVER_URL:-https://atomic.storage}`.
- **The `.env` file:** `DOCEDIT_HOST_WORKSPACE`, `DOCEDIT_WORKCOPY`, `DOCEDIT_UID`, `DOCEDIT_GID`,
  `DOCEDIT_PORT`, `ATOMICD_CLONE_TIMEOUT` and the optional `ATOMICD_SERVER_URL`.
- **`compose.podman.yaml`** keeps `userns_mode: keep-id` and `security_opt: [label=disable]`: the
  working copy is still a bind mount.
- **`compose.e2e.yaml`'s `init` job** makes only the working copy. If `atomic record` needs an
  identity to seed it, the throwaway identity stays in `init`'s own volume, which `atomicd` doesn't
  mount. `atomicd` gets the same private `ATOMIC_CONFIG_DIR` as in `compose.yaml`.
- **The release CLI image** (`deploy/atomic-cli/`) stays, for that `init` job only.

### 13.9 Testing (amends §12.11)

**Rust:**

- **The server:** `ATOMICD_SERVER_URL=http://127.0.0.1:<port>` and `ATOMICD_SINGLE_TENANT=true`,
  instead of a `config.toml`. No test creates an identity.
- **The stub** from §12.11 records every request's headers, and every test that reaches it checks
  that no request had an `Authorization` header.
- **What they cover,** beyond §12.11's list without its `AUTH` and `CONFIG` cases:
  - listings that drop a non-public entry;
  - a 401, a 403 and a 404 on each of the four calls, each giving `NOT_FOUND`;
  - an invalid org, giving `INVALID_ARGUMENT` with no request made;
  - the server settings: each rule of §13.3, and the default;
  - GetChange, Record, CreateView, SwitchView and PushChanges, each `PERMISSION_DENIED` in every
    phase;
  - startup with an empty `ATOMIC_CONFIG_DIR`, and no identity anywhere.

**Go:** §12.11's tests, with an org in every setup call; the org form; the kept routes; and a
request to each removed route, answered as an unknown route.

**End to end:**

- SC13's tests (`internal/atomicrpc/e2e_test.go`) lose the record, fence, view and push tests. A
  new test checks, from the other container, that Record, CreateView, SwitchView and PushChanges
  are `PERMISSION_DENIED`.
- SC24 (#108) drops its throwaway identity and `config.toml`, starts `atomicd` with
  `ATOMICD_SERVER_URL=https://127.0.0.1:1`, and passes an org in every setup call.
- **Network.** Stories must merge on fakes and local builds alone (§10). SC30's pull request also
  shows a real anonymous listing and clone of a public project when its machine has network access,
  and says so when it doesn't. SC15 (#83) checks it by hand.

**The verify list** doesn't change.
