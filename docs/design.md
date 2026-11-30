# atomic-doc-editor-poc: design

- **Status:** the design the stories are cut from. Nothing here is implemented yet.
- **Date:** 2026-11-28.
- **Targets:** the `atomic` CLI 0.22.1 (rev `bf9893a`), `github.com/z5labs/humus` v0.19.0, and Go 1.27.0.
- **Location:** this file is `docs/design.md`. Stories cite it by section number and heading, for
  example "docs/design.md §3.8 Exit codes, stderr and typed errors". The numbering of sections 1
  to 11 is stable.

**How the claims were established.** The statements about atomic were established by running
atomic 0.22.1 in a sandbox, and by reading atomic's source
([github.com/atomicdotdev/atomic](https://github.com/atomicdotdev/atomic/tree/bf9893adb57dccbaa8f7e14277e02d060d74bf53))
at commit `bf9893adb57dccbaa8f7e14277e02d060d74bf53`, the revision the 0.22.1 binary was built
from. The sandbox ran every command under `env -i`, with `HOME`, `ATOMIC_CONFIG_DIR` and `XDG_*`
in temporary directories, `ATOMIC_LOG=off` and throwaway identities. Its only network traffic was
to 127.0.0.1: a closed port, and local HTTP stubs that answer like a server or never answer.
Nothing contacted atomic.storage. Each statement carries a provenance tag:

| Tag | Provenance |
|---|---|
| **[cli]** | The CLI's observable behaviour (output, exit codes, `--help`), observed by running atomic 0.22.1 in the sandbox, and explained from its source where needed. |
| **[lab]** | A targeted experiment with atomic 0.22.1 in the sandbox, run to settle one design question. |
| **[sem]** | Atomic's semantics (views, record, push, switch, ignore rules), read in atomic's source and documentation at the pinned commit, and checked by running it where the text says so. |
| **[src]** | Read in atomic's source at the pinned commit. Where a file and line are named, the citation links to them. |
| **[host]** | Go 1.27's standard library and `github.com/z5labs/bedrock/host` v0.28.0, read in their source and documentation and checked with a small compiled prototype. |
| **[humus]** | Read in `github.com/z5labs/humus` v0.19.0 and `github.com/z5labs/bedrock` v0.28.0, and checked with a compiled sketch where it matters. |
| **UNVERIFIED** | Not confirmed. Each one names the story, or the step of the manual checklist (S31, section 10), that confirms it. |

---

## 1. Overview

### 1.1 The question this design answers

> "Would the better solution be use hypermedia from humus with atomic installed and have the
> application write to disk and call atomic via os.Exec?"

Yes, and this design is built that way. The pieces:
- **The service.** A Go service built on humus's HTTP server and hypermedia Site, htmx flavour.
- **The files.** It keeps a local Atomic working copy on disk and edits files there directly.
- **Version control.** For every version-control operation it runs the installed `atomic` CLI
  through `os/exec`, behind a narrow `Runner` interface.

**Why it is the better option:**
- Every graph, view, signing and authentication rule is the real Atomic implementation. Nothing is
  re-implemented or ported.
- The user's own identity under `$HOME/.atomic` signs and authenticates, exactly as at a terminal.
- No in-process alternative was found that covers clone, push and identity as well.
- The CLI has versioned JSON for most reads: `status --json`, `view list --json` and `diff --json`
  carry `schema_version: 1` [cli].

**What it costs:**
- **Some text parsing.** `record`, `push`, `clone`, `remote` and `conflicts` have no JSON output. The
  adapter parses a few text lines and relies on exit codes [cli].
- **Coupling to 0.22.1.** The adapter depends on CLI 0.22.1's messages and argv rules. Sections
  3.1 and 3.8 keep that coupling in one package, pinned by golden samples.
- **Process start-up cost** on every operation. That is fine for a single user.
- **Data-loss behaviours.** Several CLI behaviours lose data, and the editor gates against them
  (section 5.3).

### 1.2 Goal

A proof-of-concept, web-based, plain-text editor for one Atomic project hosted on
https://atomic.storage. The user will test it against their own open source projects.

### 1.3 In scope

- Plain-text editing, with no syntax highlighting.
- Opening an existing file in the project.
- Recording a change by hand from the UI.
- Selecting a view and creating a view by hand from the UI.
- Pushing by hand (part of the user's decisions).

### 1.4 Out of scope

- Text highlighting.
- Distributed or multi-user editing sessions.
- Autosave and automatic change recording.
- Automatic view selection or creation.
- By consequence of the above:
  - creating, renaming or deleting files;
  - pull and merge;
  - conflict-resolution tooling beyond editing the markers by hand;
  - binary files.
- Network checks of the remote's state. Remote state is tracked locally only (D20, decided by the
  user).

### 1.5 Decisions the user already made (quoted from the product brief)

- **Architecture:** "a Go service built on github.com/z5labs/humus (HTTP + its hypermedia support,
  htmx flavour) that keeps a LOCAL working copy on disk and drives the installed "atomic" CLI via
  os/exec (behind a narrow interface, per CLAUDE.md). NOT the atomic-go library, NOT the atomicd gRPC
  daemon, NOT a Go port of Atomic's graph engine."
- **Run model:** "single user, the server runs on the user's own machine and uses the user's
  existing Atomic CLI identity (it lives under their HOME) for signing records and authenticating
  pushes."
- **Working copy:** "clone on startup. The user passes an atomic.storage project URL and a working
  directory; the app runs "atomic clone" if the directory is not already a clone of that project,
  then serves it."
- **Push:** "a separate, manual "Push" action in the UI that pushes the current view (atomic push
  --to-view <current view>). Recording never pushes by itself."
- **UI:** "htmx flavour of humus hypermedia (humus's example/http/inlineedit has an htmxui
  variant)."
- **Later decisions.** After reviewing this design, the user settled the four questions it had
  left open: TLS (D12), identity (D6), the session token (D19) and remote state (D20). Section 11
  records them.

### 1.6 Decisions this design makes

| # | Decision | Why |
|---|---|---|
| D1 | Pin **humus v0.19.0**, **bedrock v0.28.0**, **bedrock/host v0.28.0**, and `go 1.27.0`. | v0.19.0 is the latest release (2026-11-25, `go list -m` [host]) and has `Host`, `MainOn`, `Init[H]` and `http/httpserver`, which match CLAUDE.md's wording. |
| D2 | The editor opens, saves and records **tracked files only**. It never runs `atomic add` or `record -a`. | `record -a` stages every untracked file, and a failed `record -a` leaves them all staged [cli]. The routed and local bodies disagree on how `-a` scopes paths [sem]. |
| D3 | Record names its paths explicitly: `record --identity=<id> --message=<m> -- <p>...`. The open file is pre-selected. | Verified [lab]: a multi-path record records exactly those paths and leaves other modified files alone. |
| D4 | Never `view switch --force` or `--stash`. The switch gate is **stricter than the CLI's**: any `status --json` entry blocks a switch. | `--force` discards edits, and `--stash` doesn't re-apply them. An untracked file whose path is tracked in the target view is overwritten silently [cli][sem]. |
| D5 | View creation always passes `--from=<current>` and **never `--switch`**. Switching is a separate, gated step. | Without `--from`, a draft anchors on the nearest shared view and drops the current draft's changes [sem]. `view create --switch` with unrecorded edits creates the view and then fails [lab]. |
| D6 | **One effective identity** signs records and authenticates pushes. It is `DOCEDIT_IDENTITY` when set, otherwise the default from `identity whoami`. It is passed as `--identity=<name>` to both `record` and `push`. | A `[servers.*]` profile's `agent_identity` wins over the default for push when no `--identity` is given [sem]. Record otherwise always uses the default [sem]. Verified [lab]: `record --identity=<name>` signs as that identity; an unknown name fails with exit 128 `Identity not found`; `--identity` takes a **name**, not an id. **Confirmed by the user** (Q2, section 11). |
| D7 | Record and Push are refused when no effective identity resolves. | With no identity, `record` succeeds **unsigned and with no warning** [cli][sem]. The run model expects the user's identity. |
| D8 | `.vault/` at the root is hidden and refused, like `.atomic/`. | Atomic manages it [sem]. |
| D9 | Zero-byte files may be saved but **may not be recorded**. | Emptying a one-line tracked file records a `FileDel` [cli]. `status`, `diff` and `record --dry-run` can't tell this case apart beforehand [lab]. |
| D10 | Files with mixed line endings, or any lone `\r`, open **read-only**. | The textarea can't round-trip them. Pure-LF and pure-CRLF files are preserved exactly. |
| D11 | Settings come from environment variables prefixed `DOCEDIT_`. | This is the humus/bedrock `config` way: every problem is reported at once, with exit 78. The prefix keeps the app's settings out of atomic's `ATOMIC_*` names. |
| D12 | HTTPS only, with a **self-signed certificate generated in memory at every startup** by `internal/selfsigned` (section 2.3). The key is ECDSA P-256. The serial number comes from `Host.Random` and the validity window from `Host.Now`. The names are `localhost` and `127.0.0.1`, plus the listen host when it is another loopback IP, such as `::1`. Nothing is read from or written to disk, and there is no TLS setting. **Decided by the user** (Q1, section 11). | humus `httpserver` serves only HTTPS: `Settings.TLS` is required, and `httpserver.CheckTLS` refuses a config without `Certificates`, `GetCertificate` or `GetConfigForClient` [humus]. A certificate made in memory needs no setup, and keeps `httpserver`, `httpservertest`, otelhttp, panic recording and the `Secure`, `__Host-` session cookie. ECDSA P-256, because browsers don't accept Ed25519 server certificates. The cost: a new certificate every run, so the browser warns once per run. The startup line says so and prints the certificate's SHA-256 fingerprint to compare (sections 6 and 8.1). |
| D13 | Mutations run under a **service-lifetime context** with a timeout, not under the request's context. | Closing a tab must not kill `atomic record` halfway: the CLI has no signal handling [host][src]. |
| D14 | One semaphore serialises every operation on the working copy, whether file I/O or CLI. A request waits at most `LockWait` (5 s), then gets 503 "busy". | Every command takes an exclusive lock on `.atomic/atomic.redb` [cli]. |
| D15 | If the app created the working directory, **it deletes it whenever the clone fails**: an error, a timeout, Ctrl-C, or a remote that lacks the view. | atomic's own cleanup is a `Drop` guard [src]. Verified [lab]: SIGINT during a clone leaves `.atomic/atomic.redb` behind, with no remote configured. A missing remote view gives exit 0 and an empty repository [cli][sem]. |
| D16 | The error UI shows atomic's own last `✗` line and its `Hint:`, HTML-escaped. **Logs never** contain them (section 8.2). | It is a single-user local tool, and atomic's messages are the most actionable thing to show. |
| D17 | htmx's history cache is off (`historyCacheSize: 0`). File links use **`hx-replace-url`**, never `hx-push-url`. State-changing requests must carry `HX-Request: true`. | File contents must not reach `localStorage`. With no in-app history entries, Back and Forward leave the page, so `beforeunload` guards unsaved edits (section 5.3). |
| D18 | **`atomiccli.Client` builds every argv** as `--no-color <sub…> <--flag=value…> [-- <operands…>]`. Callers can't place arguments themselves. | Verified [lab]: a `--no-color` after `--` is a positional. It made `view create`, `view switch` and `clone` exit 2, and `record` took it as a path. A leading global `--no-color` works for every command used. |
| D19 | A **per-run session token** gates every request (section 8.1). **Confirmed by the user** (Q3, section 11). | Loopback, TLS and origin checks stop browsers, not other local accounts or scripts. `CrossOriginProtection` passes requests that have neither `Origin` nor `Sec-Fetch-Site` [humus]. |
| D20 | Remote state is **local and in memory**: it is known only from this run's clone and pushes (section 5.3). There is no network status check. **Confirmed by the user** (Q4, section 11). | The product brief asks for "recorded but unpushed" in the dirty model. A network check rests on unverified `view list --remote` output and would hold the semaphore across the network. |
| D21 | Push pins both ends: `push --from-view=<cur> --to-view=<cur> … -- origin`. | `--to-view` names only the remote leaf. Without `--from-view`, atomic resolves the local view from the working copy at push time, so a view switch from outside could push the wrong view [src]. Passing both keeps the user's quoted `--to-view` too. |

---

## 2. Architecture

### 2.1 Components

```
 browser (htmx 2.0.11, app.js)
   │  HTTPS (self-signed certificate, new each run), loopback only, session cookie
   ▼
 ┌──────────────────────────── process: atomic-doc-editor ─────────────────────────────┐
 │ humus App (MainOn, app.Host)                                                        │
 │  httpserver.Service ─ onlyHost ─ session ─ CrossOriginProtection ─ MaxBytes ─       │
 │                       headers ─ Site                                                │
 │                                         internal/web (routes, templates)            │
 │                                                  │ web.Editor                       │
 │                                         internal/editor (dirty model, gates,        │
 │                                           one semaphore, push baselines)            │
 │                            editor.Repo │                  │ editor.Files            │
 │              internal/repo (typed atomic ops,    internal/workspace                 │
 │                JSON docs, error kinds)             (os.Root, text codec)            │
 │                            │ repo.Runner                  │ workspace.Tree          │
 │              internal/atomiccli (Client builds argv,   *os.Root (app.Roots)         │
 │                ChildEnv, LookPath)                                                  │
 │                            │ atomiccli.Runner                                       │
 │              OSRunner (os/exec): wired only by app.OSHost                           │
 │ internal/bootstrap: clone-or-verify, run once in Init before listening              │
 │ internal/selfsigned: the per-run TLS certificate, made once in Init                 │
 └──────────────────────────────────────┬──────────────────────────────────────────────┘
                                        ▼
         /…/atomic  (cwd = working copy, explicit env, stdin = /dev/null)
                                        ▼
               $HOME/.atomic (identity), https://<tenant>.atomic.storage
```

### 2.2 Package layout (module `github.com/Zaba505/atomic-doc-editor-poc`)

| Package | Single responsibility |
|---|---|
| `cmd/atomic-doc-editor` | The program's edge. Its one line is `humus.MainOn(app.Acquire, app.Init, …)`. |
| `internal/app` | The host type, `OSHost`/`Acquire`, settings, and `Init`, which wires the packages together. It is the only package that knows about all the others. |
| `internal/atomiccli` | The process boundary. It runs one program with an explicit argv, directory and environment, builds atomic's argv shape, and builds the child environment. `os.go` is the only non-test file in the module that imports `os/exec`. |
| `internal/atomiccli/atomicclitest` | A scripted fake `Runner` for other packages' tests. |
| `internal/repo` | Typed Atomic operations on one working copy: building `atomiccli.Command` values, decoding JSON, parsing text, classifying errors, validating view names and project URLs. It knows atomic 0.22.1 and nothing about HTTP. |
| `internal/workspace` | Confined, text-only file access in the working copy: path parsing, listing, reading, atomic writes, line-ending and BOM handling. It knows nothing about atomic. |
| `internal/bootstrap` | The startup flow: clone if needed, then verify that the directory is a clone of the configured project. |
| `internal/selfsigned` | The per-run TLS certificate: a self-signed ECDSA P-256 server certificate for the loopback names, made in memory from a random source and a time (D12). It knows nothing about HTTP, atomic or the rest of the module, and never imports `crypto/rand`. |
| `internal/editor` | The domain service: the dirty model, the gates before each action, serialisation, and the push baselines. |
| `internal/web` | The hypermedia Site: typed paths, routes, handlers, `html/template` templates, embedded static files (htmx, app.js, css), the ErrorPage, and the security middleware, including the session. |

- **Dependency direction:** `web → editor → {repo, workspace}`, `repo → atomiccli`,
  `bootstrap → repo`, `selfsigned` → nothing in the module, and `app → all`.
- **Interfaces** are declared in the package that uses them.
- **Interfaces grow by story.** Each story declares only the methods it uses, and later stories
  widen the interface (section 10).
- **No package-level mutable state.** Templates are parsed in `web.New`. The package-level `var`s
  are sentinel errors and compiled regular expressions only.

### 2.3 Key types and interfaces

#### `internal/atomiccli`

```go
// Cmd is one run of a program. Nothing is inherited from the server's process.
type Cmd struct {
	Path string   // absolute program path; never resolved against the real PATH
	Args []string // argv after the program name
	Dir  string   // absolute working directory
	Env  []string // the child's whole environment; nil is invalid (never "inherit")
}
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Runner runs a program to completion. A non-zero exit is a Result, not an error.
// Errors: ErrInvalidCmd; start failures (wrapping fs.ErrNotExist for a missing binary);
// context.Cause(ctx) when ctx ends first; ErrOutputLimit.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}
type RunnerFunc func(ctx context.Context, c Cmd) (Result, error)

var (
	ErrInvalidCmd  = errors.New("atomiccli: invalid command")
	ErrOutputLimit = errors.New("atomiccli: output limit exceeded")
	ErrNotFound    = errors.New("atomiccli: atomic not found on PATH")
)

// OSRunner (os.go) is the OS edge. Both fields are required (> 0).
type OSRunner struct {
	WaitDelay time.Duration // after the interrupt sent on cancel, before kill
	MaxOutput int           // bytes kept per stream
}
func (r OSRunner) Run(ctx context.Context, c Cmd) (Result, error)

func ChildEnv(env bedrock.Environment) ([]string, error) // section 3.2
func LookPath(pathList, name string, stat func(string) (fs.FileInfo, error)) (string, error)

// Command is one atomic invocation, in the only shape Client accepts (D18).
type Command struct {
	Sub      []string // subcommand words, e.g. {"view", "create"}; each matches ^[a-z][a-z-]*$
	Flags    []string // each "--name" or "--name=value"; never "--" and never a bare value
	Operands []string // positionals; always placed after "--"
}

// Client runs atomic. The argv is always: --no-color <Sub...> <Flags...> [-- <Operands...>].
// A Command that breaks the shape is ErrInvalidCmd. A non-zero exit returns the Result plus *ExitError.
type Client struct{ /* runner Runner; bin string; env []string */ }
func NewClient(r Runner, bin string, env []string) (*Client, error) // all required
func (c *Client) Run(ctx context.Context, dir string, cmd Command) (Result, error)

type ExitError struct {
	Sub            []string
	Code           int
	Stdout, Stderr string
}
// Error returns only "atomic <sub>: exit status <code>": never flags, operands or output (section 8.2).
func (e *ExitError) Error() string
```

`atomicclitest.Script` is a fake `Runner`:
- It holds ordered `Step{Args []string; Result atomiccli.Result; Err error; Do func(atomiccli.Cmd) error}`.
- It records every `Cmd` under a mutex.
- An unexpected argv returns an error. It never calls `t.Fatal`, because it runs on server
  goroutines.
- Tests assert on `Calls()` from the test goroutine.

#### `internal/repo`

```go
// Runner is what repo needs from atomiccli. *atomiccli.Client implements it.
type Runner interface {
	Run(ctx context.Context, dir string, cmd atomiccli.Command) (atomiccli.Result, error)
}

type ProjectURL struct{ /* normalised: https, lower-case host, no userinfo/query/fragment, path …/code */ }
func ParseProjectURL(s string) (ProjectURL, error) // strict, for DOCEDIT_PROJECT_URL: refuses userinfo, query, fragment
func ParseRemoteURL(s string) (ProjectURL, error)  // for `remote --verbose` output: strips userinfo, query, fragment, then normalises
func (u ProjectURL) String() string
func (u ProjectURL) Equal(o ProjectURL) bool

func ValidNewViewName(name string) error // ErrInvalidViewName; section 8.2

type Version struct{ Major, Minor, Patch int }
func (v Version) Tested() bool // 0.22.x
func ReadVersion(ctx context.Context, r Runner, dir string) (Version, error)

type CloneRequest struct {
	Project        ProjectURL
	View           string        // DOCEDIT_VIEW
	Parent, Dir    string        // absolute; Dir must not exist; the command runs in Parent
	RequestTimeout time.Duration // atomic --timeout, in whole seconds
}
func Clone(ctx context.Context, r Runner, req CloneRequest) error

// Repo is one working copy. Its methods run one command at a time behind an internal mutex.
// Atomicity across several steps is the editor's job.
type Repo struct{ /* r Runner; dir string; mu sync.Mutex */ }
func Open(r Runner, dir string) (*Repo, error) // no I/O; dir must be absolute and clean
func (r *Repo) Status(ctx context.Context) (Status, error)
func (r *Repo) Views(ctx context.Context) (ViewList, error)
func (r *Repo) RemoteViews(ctx context.Context, remote string) (ViewList, error) // startup error path only
func (r *Repo) Remotes(ctx context.Context) ([]Remote, error)                    // [] when none are configured
func (r *Repo) Whoami(ctx context.Context) (Identity, error)                     // ErrNoIdentity
func (r *Repo) IdentityByName(ctx context.Context, name string) (Identity, error) // ErrIdentityNotFound
func (r *Repo) Tracked(ctx context.Context, path string) (bool, error)
func (r *Repo) Record(ctx context.Context, req RecordRequest) (Change, error)
func (r *Repo) CreateView(ctx context.Context, name, from string) error
func (r *Repo) SwitchView(ctx context.Context, name string) error
func (r *Repo) Push(ctx context.Context, req PushRequest) (PushResult, error)

type RecordRequest struct {
	Identity, Message string
	Paths             []string
}
type PushRequest struct {
	Remote, View, Identity string // Remote is "origin"; View goes to --from-view and --to-view (D21)
	RequestTimeout         time.Duration
}
type PushResult struct {
	UpToDate bool
	Summary  string // the "Push complete: …" line from stdout, for display only
}
type Remote struct {
	Name    string
	URL     ProjectURL // from ParseRemoteURL; the raw line is never kept
	Default bool
}
type Change struct {
	Hash, Message string
	Authors       []Author
}
type Identity struct{ Name, Email, ID, Type, Usage string }

// Error is every non-zero exit, classified (section 3.8).
type Error struct {
	Op      string   // "record", "push", ...
	Kind    Kind
	Code    string   // e.g. "CHANGE_REJECTED", from "atomic:<CODE>:" in Message
	Message string   // the LAST ✗ line, without the glyph; for the UI only
	Stages  []string // earlier ✗ lines, e.g. "Failed to fetch remote metadata"
	Hint    string   // the "Hint:" text, if any
	Exit    int
	Err     error // the *atomiccli.ExitError, or the runner's error
}
// Error returns "repo: <op>: <kind> (<code>, exit <n>)". It never contains Message, Hint, paths or argv.
func (e *Error) Error() string
func (e *Error) Unwrap() error

var (
	ErrNoIdentity       = errors.New("repo: no default Atomic identity")
	ErrIdentityNotFound = errors.New("repo: Atomic identity not found")
	ErrInvalidViewName  = errors.New("repo: invalid view name")
	ErrSchema           = errors.New("repo: unexpected atomic output") // schema_version != 1, missing fields, unparsable header
)
```

`Status`, `StatusEntry`, `ViewList`, `View`, `LogEntry`, `Author` and the identity document are
the JSON types of section 3.6.

#### `internal/workspace`

```go
type Path struct{ /* slash, os string */ }
func ParsePath(s string) (Path, error) // ErrInvalidPath, ErrHidden (section 4.2)
func (p Path) String() string

// Tree is the working copy's files, confined to it. *os.Root implements it.
type Tree interface {
	Lstat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
	OpenFile(name string, flag int, perm fs.FileMode) (*os.File, error)
	Chmod(name string, mode fs.FileMode) error
	Rename(oldname, newname string) error
	Remove(name string) error
	FS() fs.FS
}

type EOL int // LF or CRLF
type Document struct {
	Path     Path
	Text     string // LF-normalised, BOM removed
	EOL      EOL
	BOM      bool
	Base     string // lower-case hex SHA-256 of the bytes on disk
	Size     int64
	ReadOnly string // "" when editable, otherwise the reason (mixed line endings)
}
type Entry struct {
	Path Path
	Dir  bool
}
type Listing struct {
	Entries   []Entry
	Truncated bool
}

func New(tree Tree, maxFileBytes int64, maxEntries int) (*Workspace, error)
func (w *Workspace) List() (Listing, error)
func (w *Workspace) Read(p Path) (Document, error)                    // ErrNotRegular, ErrTooLarge, ErrNotText, fs.ErrNotExist
func (w *Workspace) Write(p Path, base, text string) (Document, error) // ErrStale, ErrTooLarge, ErrNotRegular
func (w *Workspace) Stat(p Path) (fs.FileInfo, error)                  // regular files only (Lstat chain); for the zero-byte check
func (w *Workspace) SweepTemps() ([]Path, error)                       // removes leftover "*.atomic-doc-editor~" files

// codec.go: pure functions, table-tested.
func Decode(raw []byte) (Document, error)
func Encode(text string, eol EOL, bom bool) []byte
```

#### `internal/bootstrap`

```go
// FS is satisfied by host.OSFilesystem and by hosttest's *Filesystem; tests use the latter (section 9).
type FS interface {
	Stat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
}
type Repo interface {
	Status(ctx context.Context) (repo.Status, error)
	Views(ctx context.Context) (repo.ViewList, error)
	RemoteViews(ctx context.Context, remote string) (repo.ViewList, error)
	Remotes(ctx context.Context) ([]repo.Remote, error)
}
type Atomic interface {
	Clone(ctx context.Context, req repo.CloneRequest) error
	Open(dir string) (Repo, error)
}
type Want struct {
	Project        repo.ProjectURL
	Dir, View      string
	RequestTimeout time.Duration
}
type Outcome struct {
	Cloned   bool
	View     string
	Views    repo.ViewList // when Cloned: the views right after the clone (the push baselines, D20)
	Warnings []string
}
func EnsureWorkingCopy(ctx context.Context, fsys FS, a Atomic, w Want) (Outcome, error)
```

#### `internal/editor`

```go
// Repo is implemented by *repo.Repo. Each story adds only the methods it uses: S11 declares
// Status and Tracked; S12 adds Views, Whoami and IdentityByName; S13 adds Record; S14 adds
// CreateView and SwitchView; S15 adds Push and Remotes.
type Repo interface {
	Status(ctx context.Context) (repo.Status, error)
	Views(ctx context.Context) (repo.ViewList, error)
	Whoami(ctx context.Context) (repo.Identity, error)
	IdentityByName(ctx context.Context, name string) (repo.Identity, error)
	Tracked(ctx context.Context, path string) (bool, error)
	Record(ctx context.Context, req repo.RecordRequest) (repo.Change, error)            // S13
	CreateView(ctx context.Context, name, from string) error                            // S14
	SwitchView(ctx context.Context, name string) error                                  // S14
	Push(ctx context.Context, req repo.PushRequest) (repo.PushResult, error)            // S15
	Remotes(ctx context.Context) ([]repo.Remote, error)                                // S15: PushPlan needs origin
}
type Files interface { // implemented by *workspace.Workspace
	List() (workspace.Listing, error)
	Read(p workspace.Path) (workspace.Document, error)
	Write(p workspace.Path, base, text string) (workspace.Document, error)
	Stat(p workspace.Path) (fs.FileInfo, error)
}
type Config struct {
	Repo     Repo
	Files    Files
	Now      func() time.Time
	Lifetime context.Context // done at shutdown; mutations derive from it (D13)
	Identity string          // optional DOCEDIT_IDENTITY (D6)
	Cloned   *repo.ViewList  // optional: the views right after a clone in this run (D20)

	LockWait, CLITimeout, PushTimeout, RequestTimeout time.Duration
}
func New(c Config) (*Service, error) // every field is required except Identity and Cloned

func (s *Service) Overview(ctx context.Context, allViews bool) (Overview, error) // views, identity, push state
func (s *Service) Tree(ctx context.Context) (TreeView, error)
func (s *Service) Open(ctx context.Context, p workspace.Path) (OpenFile, error)
func (s *Service) Save(ctx context.Context, req SaveRequest) (OpenFile, error)
func (s *Service) Changes(ctx context.Context) (ChangesView, error)
func (s *Service) Record(ctx context.Context, req RecordRequest) (Recorded, error)
func (s *Service) SwitchView(ctx context.Context, req SwitchRequest) (Switched, error)
func (s *Service) CreateView(ctx context.Context, req CreateViewRequest) (CreatedView, error)
func (s *Service) PushPlan(ctx context.Context) (PushPlan, error)
func (s *Service) Push(ctx context.Context, req PushRequest) (Pushed, error)

type SaveRequest struct {
	Path             workspace.Path
	View, Base, Text string
}
type RecordRequest struct {
	View, Message string
	Paths         []workspace.Path
}
type SwitchRequest struct{ From, To string }
type CreateViewRequest struct {
	From, Name string
	Switch     bool
}
type PushRequest struct{ View string }

type PushState int // PushStateUnknown, PushStatePushed, PushStateUnpushed, PushStateLocalOnly (section 5.3)

// FileState is D(F): FileRecorded, FileUnrecorded, FileConflicted, FileUntracked, FileDeleted, FileOther.
// The prefixes avoid clashing with the Recorded and Pushed result types.
type FileState int

// Refusal is an expected "no" that the UI re-renders. Any other error is a failure for the ErrorPage.
type Refusal struct {
	Reason  Reason
	Message string
	Entries []Blocker   // the status entries behind a Dirty or NotRecordable refusal, each with advice
	Atomic  *repo.Error // when atomic itself refused
}
type Blocker struct{ Path, Code, Advice string }
type Reason int // Busy, ViewChanged, Stale, Dirty, NotEditable, NotRecordable, NothingSelected,
//               EmptyFile, ConflictMarkers, NothingToRecord, NoIdentity, InvalidViewName,
//               ViewExists, ViewNotFound, Diverged, RemoteRejected, Auth, RemoteNotFound, Offline, Locked,
//               PushFailed (a push that atomic could not verify or that conflicted)
```

#### `internal/web`

```go
type Editor interface { /* exactly the *editor.Service methods above that handlers call */ }
type Options struct {
	Editor       Editor
	Port         string   // the configured listen port: the Host allowlist and the cookie name
	Token        []byte   // the per-run session secret, 32 bytes, required (section 8.1)
	MaxFileBytes int64
	Project      string   // display label: the normalised project URL
	WorkDir      string
	Warnings     []string // startup warnings (atomic version, no identity, ...)
}
func New(s *humus.Setup, o Options) (http.Handler, error) // the Site wrapped in section 8's middleware
func ErrorPage(w http.ResponseWriter, r *http.Request, err error) error
func StaticFiles() fs.FS
```

#### `internal/selfsigned`

```go
// New returns a self-signed TLS server certificate for hosts, made in memory (D12).
//   - hosts are DNS names or IP literals, at least one. Each IP goes in IPAddresses and each
//     name in DNSNames. Anything else is ErrInvalidHost.
//   - The serial number is read first: 16 bytes from random with io.ReadFull, as an unsigned
//     big-endian integer. Zero is ErrZeroSerial, because RFC 5280 requires a positive serial.
//   - The key is ecdsa.GenerateKey(elliptic.P256(), random), and x509.CreateCertificate(random, …)
//     signs the template with itself (ECDSA with SHA-256). In Go 1.27 both ignore random and use
//     the system's secure source unless GODEBUG=cryptocustomrand=1 is set [host], so the key
//     and the signature never depend on random. Only the serial number does.
//   - Valid from now − 1h to now + 397 days. Key usage: digital signature. Extended key usage:
//     server auth only. Not a CA. Subject CN: "atomic-doc-editor".
//   - The result has Certificate (the one DER), PrivateKey and Leaf set. Nothing is written
//     anywhere.
func New(random io.Reader, now time.Time, hosts []string) (tls.Certificate, error)

// Fingerprint is the SHA-256 of c.Certificate[0] as colon-separated upper-case hex pairs, the
// form browsers show in their certificate viewers.
func Fingerprint(c tls.Certificate) string

var (
	ErrNoHosts     = errors.New("selfsigned: no hosts")
	ErrInvalidHost = errors.New("selfsigned: host is neither an IP address nor a DNS name")
	ErrZeroSerial  = errors.New("selfsigned: zero serial number")
)
```

#### `internal/app`

```go
type Files interface { // host.OSFilesystem{} or hosttest's *Filesystem
	Getwd() (string, error)
	Stat(name string) (fs.FileInfo, error)
	ReadDir(name string) ([]fs.DirEntry, error)
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
}
type Roots interface{ OpenRoot(dir string) (*os.Root, error) }

// Host embeds humus.IPNetwork on purpose (as humus.Host does), so it is a humus.Network and an
// httpserver.Network. Every field is required; Acquire and the tests call check().
type Host struct {
	humus.IPNetwork
	Files    Files
	Roots    Roots
	Programs atomiccli.Runner
	Random   io.Reader        // the session token and the certificate's serial; crypto/rand.Reader only in OSHost
	Now      func() time.Time // the certificate's validity window and the editor's clock; time.Now only in OSHost
}
type OSRoots struct{}
func (OSRoots) OpenRoot(dir string) (*os.Root, error)
func OSHost() Host // host.IPNetwork{}, host.OSFilesystem{}, OSRoots{}, atomiccli.OSRunner{10s, 16 MiB}, crypto/rand.Reader, time.Now
func Acquire() (Host, error) // OSHost() plus check()
func Init(ctx context.Context, s *humus.Setup, h Host) ([]humus.Service, error)
```

---

## 3. Atomic CLI adapter

### 3.1 Process boundary and argv shape

**`OSRunner.Run`** is the only `exec.Cmd` in the module. Its contract:
- `Path` is absolute.
- `Dir` is the working-copy root, or the clone's parent for `clone`.
- `Env` is the explicit list.
- `Stdin` is nil (`/dev/null`), so atomic can never prompt. `record` without a message hangs on an
  open pipe [cli].
- stdout and stderr go to bounded buffers (16 MiB each).
- Cancel sends `os.Interrupt`, and a kill follows after `WaitDelay` (10 s).
- The context is checked before the exit status is interpreted [host].

**`Client.Run` builds the argv** (D18): `--no-color`, then `Sub`, then `Flags`, then `--` and
`Operands` when there are any.
- Every flag that takes a value uses `--name=value`.
- Verified [lab]: `--no-color` placed first works with `--version`, `status`, `view list`
  (local and `--remote=`), `view create --from=`, `view switch`, `log --format= --path=`,
  `change --format= -- <prefix>`, `record --identity= --message=`,
  `identity whoami --format=`, `identity show --format= -- <name>`, `remote --verbose`,
  `push --from-view= --to-view= --timeout= --identity= -- origin` and
  `clone --view= --timeout= -- <url> <dir>`.
- A trailing `--no-color` after `--` gives exit 2 `unknown-arg … got: --no-color` [lab].

### 3.2 Child environment (`atomiccli.ChildEnv`)

It is built from `s.Process.Environment`, never by inheritance [host][humus].

| Key | Treatment |
|---|---|
| `HOME` | **Required** and absolute. A missing HOME makes atomic fall back to the passwd entry's home [host]. |
| `PATH`, `ATOMIC_CONFIG_DIR`, `ATOMIC_LOG`, `ATOMIC_LOG_DIR`, `RUST_LOG`, `TMPDIR`, `LANG`, `LC_ALL`, `XDG_STATE_HOME`, `HTTPS_PROXY`, `HTTP_PROXY`, `ALL_PROXY`, `NO_PROXY` (and lower-case forms) | Copied when set. |
| `ATOMIC_NONINTERACTIVE=1`, `NO_COLOR=1`, `ATOMIC_SERVICE=local`, `ATOMIC_DB_LOCK_WAIT_MS=10000`, `TERM=dumb` | Always set. |
| `ATOMIC_AGENT_IDENTITY`, `ATOMIC_DELEGATION`, `ATOMIC_AI_*`, `ATOMIC_SESSION_ID`, `ATOMIC_RPC`, `ATOMIC_DAEMON_*`, `XDG_RUNTIME_DIR`, `COMPLETE`, `CI`, `EDITOR`, `VISUAL`, and everything else | Never passed. An inherited `COMPLETE` hijacks every command, and the others change identity, provenance or daemon mode [cli][sem]. |

### 3.3 Locating the binary and checking its version

- **Binary:** `DOCEDIT_ATOMIC` (an absolute path) when set. Otherwise
  `atomiccli.LookPath(PATH, "atomic", Files.Stat)`. If that fails, startup exits 78 with
  `config DOCEDIT_ATOMIC: atomic not found on PATH (…); install atomic 0.22.x or set DOCEDIT_ATOMIC`.
- **Version:** `--no-color --version`, run in `$HOME`. It prints `atomic 0.22.1` [lab].
  - It is parsed with `^atomic (\d+)\.(\d+)\.(\d+)`.
  - Any version other than 0.22.x is allowed, with a stderr warning and a page banner.
  - The `schema_version` guards (section 3.6) are the hard check.

### 3.4 Serialisation and timeouts

- **Serialisation.** `editor.Service` owns `sem chan struct{}` with capacity 1.
  - Every service method takes it before its first file or CLI access and releases it after its
    last.
  - Waiting is bounded by `min(ctx, LockWait=5s)`. When the wait runs out, the method returns
    `Refusal{Reason: Busy}` (503).
  - `repo.Repo` also serialises single commands with a `sync.Mutex`. This is defence in depth, and
    it never nests inside another lock.
- **Timeouts:**
  - **Read-only commands** (status, view list, log, identity, change, remote):
    `context.WithTimeout(r.Context(), CLITimeout=60s)`.
  - **Mutations** (record, view create, view switch, file write):
    `context.WithTimeout(cfg.Lifetime, CLITimeout)`. `Lifetime` is cancelled in `s.OnStop` (D13).
  - **Push:** `context.WithTimeout(cfg.Lifetime, PushTimeout=5m)`, plus `--timeout=<RequestTimeout=60>`
    for each HTTP request atomic makes.
  - **Clone and the startup `RemoteViews`:** Init's context (Ctrl-C cancels it), with
    `CloneTimeout=15m`, plus `--timeout=60`.
  - **httpserver `WriteTimeout`** defaults to `PushTimeout + 1m`. Validation requires
    `WriteTimeout > PushTimeout`.

### 3.5 Operations

`dir` is the working-copy root unless noted. The argv column leaves out the leading
`atomic --no-color`.

| Operation | argv | Parse | Verified |
|---|---|---|---|
| version | `--version` (dir `$HOME`) | `atomic X.Y.Z` | [lab] |
| clone | `clone --view=<v> --timeout=<s> -- <url> <dir>`, run in `<parent>` | exit code; then verify (section 4.1) | argv shape and the closed-port failure (exit 4; the partial directory is removed) [lab]. SIGINT leaves a partial directory [lab]. **UNVERIFIED:** success against atomic.storage; the manual checklist (S31, step 2) confirms it. |
| verify an existing clone | `Stat <dir>/.atomic/atomic.redb`; `status --json`; `remote --verbose` | `repository_root`; the `origin` line | [cli][lab] |
| current view | `status --json` → `.view`. Never cached; re-read in every mutation | Status | [cli][lab] |
| list views | `view list --json` | ViewList; lists every view whatever `--all` says | [cli][lab] |
| create view | `view create --from=<cur> -- <name>` (never `--switch`, D5) | exit code; then `view list --json` | [lab] |
| switch view | `view switch -- <name>` (never `--force`/`--stash`) | exit code; then `status --json` | [lab] |
| list files | none; atomic has no such command [sem]. A workspace walk plus a `status --json` overlay (section 4.3) | — | [sem] |
| tracked check (no status entry) | `log --format=json --all --path=<rel>` | array length > 0 = tracked in the current view's chain | [lab]: tracked 2 entries, untracked 0, ignored 0 |
| read and write a file | workspace (sections 4.4 and 4.5) | — | [lab]: a rename-replaced file shows `modified` |
| record | `record --identity=<id> --message=<msg> -- <p1> [<p2>…]` | stdout line 1 header; then `change --format=json -- <prefix>` → `.hash` | [lab] |
| status / dirty / conflicts | `status --json`. Conflicts are entries with `status: "conflicted"` and `details`, e.g. `order conflict at line 1`. `conflicts -s` isn't used: no JSON, and it exits 0 either way [cli]. | Status | [cli][lab]. A conflicted file stays `C` while any marker line remains and becomes `M` once they are gone [lab]. |
| identity | `identity whoami --format=json` (default); `identity show --format=json -- <name>` (override) | JSON object. `whoami` with no default prints `⚠ No default identity set` on stdout, exit 0 → `ErrNoIdentity`. `show` of a missing name exits 3, `✗ Identity not found: '<n>'` → `ErrIdentityNotFound` | [lab] |
| push current view | `push --from-view=<cur> --to-view=<cur> --timeout=<s> --identity=<name> -- origin` | exit code; `PushResult` from stdout only | argv, the closed-port failure, an unknown identity [lab]. **UNVERIFIED:** success output and server behaviour on atomic.storage; the manual checklist (S31, steps 5 and 6) confirms them. |
| remotes | `remote --verbose` | section 3.7 | [cli][lab]; with none configured, `No remotes configured. …`, exit 0 [lab] |
| remote views (startup error path only) | `view list --remote=origin --json` | ViewList (`source: "remote"`) | closed-port failure [lab]; row format from a stub [cli]. **UNVERIFIED** on atomic.storage; the manual checklist (S31, step 1) confirms it. |

**Record header.**
- Line 1 of stdout matches `^\[(?P<view>.+) \d+/(?P<prefix>[A-Z2-7]{8,52})\] `. The `1/` is a
  constant [cli].
- Only line 1 is parsed, because later lines can repeat a multi-line message.
- The prefix is resolved with `change --format=json -- <prefix>`. The `hash` it returns must be 52
  base32 characters starting with the prefix; otherwise the result is `ErrSchema`.

### 3.6 JSON documents relied on

Each decode checks `schema_version == 1` where the document has one, and checks that the fields used
are present. A mismatch is `repo.ErrSchema`, which fails loudly rather than misreading state.

```go
// status --json   (schema_version 1)
type Status struct {
	SchemaVersion   int           `json:"schema_version"`
	RepositoryRoot  string        `json:"repository_root"`
	View            string        `json:"view"`
	State           string        `json:"state"`
	Clean           bool          `json:"clean"` // == len(Entries) == 0; untracked files make it false
	NeedsReindex    bool          `json:"needs_reindex"`
	StaleIndexCount int           `json:"stale_index_count"`
	Entries         []StatusEntry `json:"entries"` // sorted by path
}
type StatusEntry struct {
	Path    string  `json:"path"`
	Status  string  `json:"status"` // clean|modified|deleted|untracked|added|pending_untrack|conflicted|type_changed|permissions_changed
	Code    string  `json:"code"`   // M ? A D C …
	Details *string `json:"details"`
}

// view list [--remote=<name>] --json   (schema_version 1)
type ViewList struct {
	SchemaVersion  int     `json:"schema_version"`
	Source         string  `json:"source"` // "local" | "remote"
	RepositoryRoot *string `json:"repository_root"`
	Remote         *string `json:"remote"`
	CurrentView    *string `json:"current_view"` // null for remote
	Views          []View  `json:"views"`        // sorted by name
}
type View struct {
	Name                 string  `json:"name"`
	Current              bool    `json:"current"`
	Scope                string  `json:"scope"` // "draft" | "shared"
	Parent               *string `json:"parent"`
	ChangeCount          int     `json:"change_count"`
	OwnChangeCount       *int    `json:"own_change_count"`       // null for remote
	InheritedChangeCount *int    `json:"inherited_change_count"` // null for remote
	State                *string `json:"state"`
	SetID                *string `json:"set_id"`
}

// log --format=json : a bare array, newest first, [] when empty (no schema_version)
type LogEntry struct {
	Sequence  int      `json:"sequence"`
	Hash      string   `json:"hash"`
	State     string   `json:"state"`
	Message   *string  `json:"message"`
	Authors   []Author `json:"authors"`
	Timestamp *string  `json:"timestamp"`
	IsTagged  bool     `json:"is_tagged"`
}

// change --format=json -- <h> (no schema_version; no trailing newline)
type ChangeDoc struct {
	Hash      string   `json:"hash"`
	Message   string   `json:"message"`
	Authors   []Author `json:"authors"`
	Timestamp string   `json:"timestamp"`
	// also: dependencies, hunks, has_provenance (ignored)
}
type Author struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// identity whoami --format=json and identity show --format=json -- <n> (no schema_version) [lab]
type IdentityDoc struct {
	Name      string `json:"name"`
	Email     string `json:"email"`
	ID        string `json:"id"`
	PublicKey string `json:"public_key"`
	Type      string `json:"type"`
	Usage     string `json:"usage"`
	// show also has: created_at, is_default, is_expired (ignored)
}
```

Golden samples live in `internal/repo/testdata/v0.22.1/` (section 9).

### 3.7 Text outputs parsed

- **`remote --verbose`:**
  - Each line is `<name>\t<url>[ (default)]` [cli].
  - `No remotes configured. …` means an empty list [lab].
  - Each URL goes through `ParseRemoteURL`, which strips userinfo.
  - The raw line is never logged or shown, because credentials are printed as stored [cli].
  - Bootstrap and push use only the remote **named `origin`** (D21, section 4.1).
- **`record`:** the line 1 header (section 3.5).
- **`push`:** parsed from **stdout only**.
  - The stage lines (`✓ Connected`, `✓ Push complete; remote union …`) go to stderr [src][lab].
  - `✓ Connected` is printed even when the connection then fails [lab], so it never means success.
  - `UpToDate` is set when a stdout line ends with `Already up to date`
    [src: [`atomic-cli/src/commands/rpc.rs` L5518](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/commands/rpc.rs#L5518), printed to stdout by
    [`print_success`](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/output/mod.rs#L109)].
  - `Summary` is the stdout line starting `Push complete:`
    [src: [`atomic-cli/src/commands/rpc.rs` L5621-L5626](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/commands/rpc.rs#L5621-L5626)].
  - Success means exit 0.
  - **UNVERIFIED** against atomic.storage; the manual checklist (S31, steps 5 and 6) confirms it.
- **`clone`:** stdout and stderr are classified on failure only. A missing view is detected after
  the clone (section 4.1), not from the `View 'dev' not found on remote — starting empty` line.

### 3.8 Exit codes, stderr and typed errors

**Parsing stderr.**
- A **`✗` line** is a stderr line whose text, after leading whitespace, starts with `✗`. Its text
  is what follows the glyph, trimmed. `✓` and `⚠` lines are neither. The `✗` lines are collected
  in order.
  - **`Message` is the last one.** It is the error main's renderer prints, and it comes after any
    stage lines [lab]. `sync_error_map` prints the stage line to stderr, then returns the error that
    main renders last [src: [`atomic-cli/src/commands/rpc.rs` L5281-L5336](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/commands/rpc.rs#L5281-L5336)].
  - **`Stages`** are the earlier ones. For example, a push to a closed port prints `✗ Failed to
    fetch remote metadata`, then `✗ Remote operation failed: Failed to connect: …` [lab].
- **`Code`** is the first `atomic:([A-Z_]+):` in `Message`. That includes
  `Internal error: atomic:REPOSITORY: …`.
- **`Hint`** is the text after `Hint:` on the first line that starts with `Hint:` after leading
  whitespace, trimmed, or `""` when there is none.
- **Exit 2 with no `✗` line:** the argument-parser block (`error: … / got: … / usage:`) becomes
  the message: stderr trimmed, its lines kept in order and joined with `\n`.
- **Substring rules** match against `Message` and every `Stages` line.

**Classification.** The rules run in order, and the first match wins. Rules 1 and 2 look at the
runner's error; rules 3 to 23 apply only when it is an `*atomiccli.ExitError`, and any other runner
error (`context.Canceled`, `atomiccli.ErrOutputLimit`, `atomiccli.ErrInvalidCmd`, …) is `Internal`
with `Exit` −1. Rules 3 to 5 deliberately ignore the exit code, because the same condition exits
differently depending on the command [lab]. "A line" is `Message` or any `Stages` line. `A + B`
means one line contains both; `A, B` means some line contains either. A rule that names an atomic
code (`CHANGE_REJECTED`, `VIEW`, …) compares it with `Code`, not as a substring. The substrings are
atomic 0.22.1 texts.

| # | Exit | Match | `repo.Kind` | Editor/UI meaning | Evidence |
|---|---|---|---|---|---|
| 1 | — | runner error wraps `fs.ErrNotExist` | `CLIMissing` | startup: exit 78; at runtime: 500 | [host] |
| 2 | — | runner error wraps `context.DeadlineExceeded` | `Timeout` | flash: "atomic took longer than N" | [host] |
| 3 | any | `different canonical location` | `MovedWorkingCopy` | startup: exit 1 with advice | [lab]: `status` exit 3; `log`, `remote --verbose` exit 128 |
| 4 | any | `Database already open` | `Locked` | 503 "another atomic process holds the repository" | [lab]: `status`, `view list` exit 3; `log`, `record` exit 128 |
| 5 | any | `Identity not found`, or `does not match any identity` | `IdentityMissing` | "identity `<n>` doesn't exist on this machine" | [lab]: `record` exit 128; `identity show` exit 3; `push` exit 4 |
| 6 | 1 | Code `CHANGE_REJECTED` + `Nothing to record` | `NothingToRecord` | 422 | [cli] |
| 7 | 1 | Code `CHANGE_REJECTED` + `conflict markers` | `ConflictMarkers` | 422 | [cli] |
| 8 | 1 | Code `PRECONDITION_FAILED` + `unrecorded changes` | `UnrecordedChanges` | 409 | [cli][lab] |
| 9 | 1 | Code `VIEW` + `already exists` | `ViewExists` | 422 | [cli] |
| 10 | 1 | Code `VIEW` + `not found` | `ViewNotFound` | 422 | [cli] |
| 11 | 1, 2 | Code `INVALID_ARGUMENT` at exit 1; anything at exit 2 | `InvalidArgument` | 422; 500 when the editor built the argv (a bug) | [cli][lab] |
| 12 | 3 | `Not in an Atomic repository` | `NotRepository` | startup: exit 78 | [cli] |
| 13 | 3 | `Repository already exists` | `TargetExists` | startup: exit 78 | [cli] |
| 14 | 3 | `exists on the remote with a different identity`, `has diverged`, `is not a prefix of local log`, `is longer than local log`, `differs: local '` | `Diverged` | push: 502 with guidance | [cli][sem]; 0.22.1 never prints the `has diverged` line [src: [`rpc.rs` L5437-L5439](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/commands/rpc.rs#L5437-L5439), [`services_sync_remote.rs` L276-L298](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/src/daemon/services_sync_remote.rs#L276-L298)] |
| 15 | 3, 4 | `does not contain proposed patch`, `remote verification failed`, `remote union is incomplete` | `PushUnverified` | push: 502 | [src: [`rpc.rs` L5307-L5308](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/commands/rpc.rs#L5307-L5308), [`services_sync_remote.rs` L896](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/src/daemon/services_sync_remote.rs#L896)]; a failed `verify` stage exits 4 [src: [`services_sync_remote.rs` L871-L874](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/src/daemon/services_sync_remote.rs#L871-L874)] [sem] |
| 16 | 3 | anything else | `Conflict` | push: 502 with atomic's text; elsewhere 500 | [cli] (exit 3 = repository or conflict) |
| 17 | 4 | the regexp `Remote '[^']*' not found` | `RemoteNotConfigured` | 500: "no remote named origin" (bootstrap should have prevented it) | [lab] |
| 18 | 4 | `Authentication failed` | `Auth` | push and clone guidance | [cli][lab] |
| 19 | 4 | `HTTP error 404`, `Repository not found`, `Remote returned 'not found'` | `RemoteNotFound` | "not found, or not visible to your identity" | [cli][lab]; [src: [`services_sync_remote.rs` L117-L123](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/src/daemon/services_sync_remote.rs#L117-L123)] |
| 20 | 4 | `Failed to connect` | `Offline` | retry later | [lab] |
| 21 | 4 | anything else (409, 413, …) | `RemoteRejected` | 502 with atomic's text | [cli][sem] |
| 22 | 128 | anything else | `Internal` | 500 | [cli] |
| 23 | 134 | any | `Panic` | 500. A bug in the editor's argv, since the editor never passes absolute paths. | [cli] |
| 24 | other | any | `Internal` | 500 | — |

An exit 1 that no rule from 6 to 11 matches is `Internal` too, as rule 24 is.

`Kind`, plus atomic's `Message`, `Stages` and `Hint`, flow into `editor.Refusal` or onto the
ErrorPage (D16). They are never logged (section 8.2).

---

## 4. Working copy

### 4.1 Startup: clone or verify (`bootstrap.EnsureWorkingCopy`, called by `Init` before listening)

1. **`Stat(Dir)`.**
   - **Missing:**
     1. Run the `.git` ancestor walk. Starting at `Dir`'s parent and moving up to `/`, `Stat(<a>/.git)`
        on each ancestor:
        - nil error (a file or a directory): a config error, "Dir is inside a Git checkout at
          `<a>`; Atomic binds the working copy's location to Git admin paths" [sem];
        - `fs.ErrNotExist`: go on to the next ancestor;
        - **any other error:** stop the walk without failing, and add the warning "couldn't check
          above `<a>` for .git". This covers permission errors, and hosttest's "path escapes from
          parent" outside the test directory.
     2. `MkdirAll(parent, 0o755)`.
     3. `Clone{Project, View, Parent, Dir}`.
     4. **If the clone returns any error,** including a cancelled or timed-out context, and its kind
        isn't `TargetExists`: `RemoveAll(Dir)` (D15), then return the mapped error with "the
        partial clone was removed". If `RemoveAll` fails, the message names `Dir` and says to delete
        it.
     5. Go on to step 2 with `created = true`.
   - **An empty directory:** `Remove(Dir)`, then treat it as missing. atomic refuses an existing
     empty directory with exit 3 [cli].
   - **Not a directory:** config error.
   - **Not empty:** go to step 2 with `created = false`.
2. **`Stat(Dir/.atomic/atomic.redb)`** must be a regular file. Otherwise config error: "`<Dir>`
   exists but isn't an Atomic working copy; atomic clone needs a directory that doesn't exist".
3. **`status --json` in `Dir`.**
   - `MovedWorkingCopy` → error: "this working copy was moved or copied; Atomic binds a working copy
     to its path; clone again into a new directory" [sem][lab].
   - `NotRepository` → config error.
   - `Locked` → error: "another atomic process is using `<Dir>`".
4. **`os.SameFile(Stat(status.repository_root), Stat(Dir))` must hold.** Otherwise config error:
   "Dir is inside another Atomic repository rooted at X". Discovery walks up the tree [cli].
   - `os.SameFile` only compares two `FileInfo` values from `FS.Stat`.
   - It needs real `os` FileInfos, which `host.OSFilesystem` and hosttest both return (section 9).
   - Paths are never compared as strings, because atomic canonicalises `repository_root`.
5. **`Remotes()`:**
   - **No remotes at all:** config error, "`<Dir>` looks like an incomplete clone (no remote
     configured); delete it and restart". This is what an interrupted clone leaves behind [lab].
   - **No remote named `origin`:** config error, "`<Dir>` has no remote named origin; the editor
     pushes to origin".
   - **`origin`'s URL** (through `ParseRemoteURL`) must `Equal` `DOCEDIT_PROJECT_URL`. Otherwise
     config error: "Dir is a clone of `<other>`, not `<configured>`". Userinfo is already removed.
6. **`Views()`:** the current view's `change_count == 0`?
   - **If `created`:** call `RemoteViews("origin")`.
     - The view is absent from the list → `RemoveAll(Dir)` (D15), then config error: "the remote
       has no view 'dev'; available: main, …; set DOCEDIT_VIEW".
     - It is present (an empty project) → a warning.
     - The call fails → keep the clone, with the warning "couldn't confirm that view 'dev' exists
       on the remote; it is empty here".
   - **Otherwise:** the warning "current view X has no changes".
7. **Return `Outcome`.** When `created`, it includes `Views()` (D20).

**Failure reporting.**
- A config error is a `*config.Error` naming the setting, so it exits 78. Anything else exits 1.
- `Init` also writes one plain line to `s.Process.Stderr`, because humus logs Init failures only
  through telemetry [humus].
- **Residual risk:** if the editor process itself is killed with SIGKILL mid-clone, step 1.4 never
  runs. The next start then reaches step 5 or 6: either "incomplete clone", or a clone that passes
  but is possibly unfinished (R12).

**After the check, `Init`:**
- opens `Roots.OpenRoot(Dir)` and registers `s.OnStop(root.Close)`;
- runs `workspace.SweepTemps()`.

### 4.2 Path confinement for browser-supplied paths

`workspace.ParsePath` owns the checks, so every caller is covered [host]. A path is accepted only
when all of these hold:
- `fs.ValidPath(s) && s != "."`: no leading `/`, no `.` or `..` elements, no empty elements.
- No element starts with `-`. Paths also always follow `--`.
- `filepath.Localize(s)` succeeds (no NUL).
- `len(s) <= 4096`. The route parameter also has `.MaxLength(4096)`.
- **No element, at any depth,** matches `.atomic`, `.git`, `.atomic-sandbox` or `.atomic-sandbox.d`
  under `strings.EqualFold`. Atomic ignores these names at every depth
  [src: [`atomic-repository/src/status.rs` L92-L95](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-repository/src/status.rs#L92-L95),
  [L871-L880](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-repository/src/status.rs#L871-L880)]. The case-folded compare also covers case-insensitive macOS
  volumes. The error is `ErrHidden`.
- The **first** element isn't `.vault` (EqualFold; D8). That one is managed only at the root.
- The base name doesn't end in `.atomic-doc-editor~`, the editor's own temp suffix.

**Kernel backstop.** All I/O goes through `*os.Root` on the working copy. It refuses `..`, absolute
symlinks, and symlinks that leave the root, including directory symlinks in the middle of a path
[host].

**Regular files only.** `Read`, `Write` and `Stat` `Lstat` every element:
- each intermediate element must be a real directory, not a symlink;
- the final element must be a regular file;
- symlinks, FIFOs and devices give `ErrNotRegular`. Atomic records a link, not its target [host].

**HTTP mapping.** `ErrInvalidPath`, `ErrHidden`, `ErrNotRegular` and `fs.ErrNotExist` all become a
404 `RequestError`, so no distinction leaks.

### 4.3 The file browser

- **The walk:** `fs.WalkDir(root.FS(), ".")`. It doesn't follow symlinks, lists directories and
  regular files, and stops at `maxEntries = 20000` (`Truncated` shows a notice). It skips:
  - **every directory named in the hidden set**, at any depth and case-folded, with `SkipDir`;
  - root `.vault`;
  - temp-suffix files;
  - **nested repositories:** any directory below the root that contains a `.git` or `.atomic`
    entry. atomic prunes nested Git worktrees and submodules too
    [src: [`atomic-repository/src/status.rs` L1046-L1068](https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-repository/src/status.rs#L1046-L1068)]. The editor's
    rule is broader on purpose: it hides an empty `.git` marker directory that atomic would not
    prune.
- **The overlay:** `status --json` entries give badges: `M`, `A`, `?`, `C`, `T`/`P`. Deleted (`D`)
  entries aren't on disk, so they appear only in the changes panel.
- **Known limitation:** ignored files look like clean files in the tree. Atomic has no list-files
  command, and the editor doesn't parse ignore rules [sem]. Opening one runs the tracked check, which
  shows "not tracked: read-only".
- **`.atomicignore`** is a normal tracked text file: listed and editable.

### 4.4 Read semantics (`workspace.Read`, `workspace.Decode`)

1. The `Lstat` chain (section 4.2). `Size > maxFileBytes` → `ErrTooLarge`. The default limit is
   1 MiB, at most 10 MiB, which is Atomic's record limit [sem].
2. `ReadFile`. Then `utf8.Valid(raw)` must hold, with no NUL byte. Otherwise `ErrNotText`: "binary
   or not UTF-8; not editable".
3. A leading UTF-8 BOM (`EF BB BF`) is stripped and recorded in `BOM`.
4. Line endings: count `\r\n`, bare `\n` and bare `\r`.
   - Only `\n`, or none at all → `LF`.
   - Only `\r\n` → `CRLF`.
   - Anything else → `ReadOnly = "mixed line endings"` (D10).
5. `Text` is the content with `\r\n` turned into `\n`.
6. `Base` is `hex(sha256(raw))`, over the raw bytes on disk.

### 4.5 Write semantics (`workspace.Write`)

`Write` runs under the editor's semaphore:

1. Validate the path. The file must exist and be regular; the editor never creates files.
2. Read the current bytes. If `sha256(current) != base`, return `ErrStale`.
3. Re-derive `EOL` and `BOM` from the current disk content. After the base check this is exactly
   what the browser loaded, so no hidden fields are trusted.
4. Normalise the submitted text: `\r\n` → `\n`, then bare `\r` → `\n`. Browsers submit textarea
   line breaks as CRLF [humus]. Then `Encode(text, eol, bom)`.
5. If `len(encoded) > maxFileBytes`, return `ErrTooLarge`. If `encoded` equals the current bytes,
   return without writing.
6. The atomic replace:
   - `OpenFile(".<base>.atomic-doc-editor~", O_WRONLY|O_CREATE|O_EXCL, mode)`, removing a stale one
     first;
   - write, `Sync`, `Close`;
   - `Chmod(tmp, original mode)`;
   - `Rename(tmp, name)`;
   - on any failure, `Remove(tmp)`.

   Verified: the mode is kept and no temp file is left behind [host]; atomic reports the replaced
   file as `modified` [lab].
7. The trailing newline, or its absence, is kept as submitted. The template emits a newline right
   after `<textarea>` so that a leading blank line survives [humus].

---

## 5. HTTP and hypermedia

### 5.1 Route table

Typed paths and query parameters:

```go
FilePath    = hypermedia.PathParam[string]("path").MinLength(1).MaxLength(4096)
Home        = hypermedia.Root()
File        = hypermedia.Root().Lit("files").Rest(FilePath)
TreePath    = hypermedia.Root().Lit("tree")
Changes     = hypermedia.Root().Lit("changes")
Views       = hypermedia.Root().Lit("views")
CurrentView = Views.Lit("current")
Push        = hypermedia.Root().Lit("push")
Asset       = hypermedia.PathParam[string]("file")
Static      = hypermedia.Root().Lit("static").Rest(Asset)
AllViews    = hypermedia.QueryParam[bool]("all")
Switched    = hypermedia.QueryParam[string]("switched") // set by the switch redirect
Closed      = hypermedia.QueryParam[string]("closed")   // set by the switch redirect; ParsePath before display
```

**Building the switch redirects.** They use `File.URL(...).With(Switched, from)` and
`Home.URL().With(Switched, from).With(Closed, p)`.
- `switched` is shown only if it exactly matches a name from `Views()`.
- `closed` is shown only if `ParsePath` accepts it.
- Both are rendered escaped by `html/template`.

**Fragments and pages.**
- A request with `HX-Request: true` and no `HX-History-Restore-Request: true` gets a fragment.
- Every other request gets the full page.
- Responses set `Vary: HX-Request`.

**Events.**
- Each panel listens for its own event with `hx-trigger="<event> from:body"`, so no response makes
  the panel it replaces reload itself.
- The events are `tree-changed`, `changes-changed`, `file-changed` and `views-changed`.
- `#viewbar` also shows the push state, so `views-changed` refreshes it.
- **Success messages** arrive as an out-of-band `<div id="flash" hx-swap-oob="true">`.

**The session middleware** handles a `?token=` on any GET before the Site sees it (section 8.1).

| Method | Path | Sent by (htmx) | Target / swap | Response | Status |
|---|---|---|---|---|---|
| GET | `/` | navigation | — | the full `page`, with no file open | 200 |
| GET | `/files/{path...}` | tree link: `href`, plus `hx-get`, `hx-target="#editor"`, `hx-swap="innerHTML"`, **`hx-replace-url="true"`** (D17). `#file-state` has `hx-trigger="file-changed from:body"`, `hx-select="#file-state"`, `hx-swap="outerHTML"` | `#editor` | the `editor` fragment, or a full page with the file open | 200; 404; 503 busy |
| PUT | `/files/{path...}` | editor form: `hx-put`, `hx-encoding="multipart/form-data"`, `hx-disabled-elt="find button"`. Fields: `content` (not Required), `base` (Required, `^[0-9a-f]{64}$`), `view` (Required) | `#editor` innerHTML | `editor` with the new base; `HX-Trigger: tree-changed, changes-changed` | 200; 409 stale or view changed (`editor-stale`); 422 too large or not editable; 503 |
| GET | `/tree` | `#tree`: `hx-trigger="tree-changed from:body"` | `#tree` outerHTML | `tree` | 200 |
| GET | `/changes` | `#changes`: `hx-trigger="changes-changed from:body"` | `#changes` outerHTML | `changes` | 200 |
| POST | `/changes` | record form: `hx-post`. Fields: `message` (Required, `\S`, MaxLength 1000), `view` (Required), and one `path` per box, read from `r.PostForm` after `ReadForm`, because hypermedia fields reject repeats | `#changes` outerHTML | a fresh `changes`; the OOB flash "Recorded XH5475WV6QIV …"; `HX-Trigger: tree-changed, file-changed, views-changed` | 200; 409; 422; 503 |
| GET | `/views[?all=true]` | `#viewbar`: `hx-trigger="views-changed from:body"` | `#viewbar` outerHTML | `viewbar`: view select, New view…, the push state (section 5.3), Push… | 200 |
| POST | `/views` | new-view form. Fields: `name` (Required, MaxLength 100), `from` (Required), `switch` (bool) | `#viewbar` outerHTML | `viewbar` plus an OOB flash; or `HX-Redirect` when it switched | 200; 409; 422; 503 |
| PUT | `/views/current` | switch form: `<select name="to">` with a Switch button and a hidden `from` | none on success | `HX-Redirect` to `/files/<p>?switched=<from>` or `/?switched=<from>&closed=<p>`; 200 with an empty body | 200; 409 dirty or view changed (retargeted to `#flash`); 422 unknown view; 503 |
| GET | `/push` | Push… button: `hx-get`, `hx-target="#dialog"` | `#dialog` innerHTML | `push-confirm`: the chain, the identity, origin's URL, what isn't included | 200 |
| POST | `/push` | confirm form: `hx-post`, field `view`, `hx-disabled-elt="find button"`, `hx-indicator` | `#dialog` innerHTML | `push-result`; `HX-Trigger: views-changed` | 200; 409 view changed; 502 remote failure (`push-result` with guidance); 503 |
| GET | `/static/{file...}` | `<script>`, `<link>` | — | `htmx.min.js` (2.0.11), `app.js` and `app.css` from `embed.FS`, with `Cache-Control: no-cache` | 200; 404 |

**Methods and JavaScript.**
- hypermedia answers wrong methods with 405 and `Allow` [humus].
- GET routes never change state.
- Every PUT and POST requires `HX-Request: true` (400 otherwise, D17), so mutations need JavaScript.
  GET pages work without it.

### 5.2 Single-page layout

```
+------------------------------------------------------------------------------------------+
| atomic-doc-editor  tenant/ws/project  [#viewbar: view [feature ▾] (draft ← dev) [Switch]  |
|    [New view…]   push: 2 changes recorded since the last push in this run   [Push…]]     |
| identity: alice <alice@example.com>  (signs records and pushes)                          |
+------------------------------------------------------------------------------------------+
| #banner  (untested atomic version / no identity / needs reindex / view changed outside)  |
| #flash   (results and errors; aria-live)                                                 |
+-------------------------+----------------------------------------------------------------+
| #tree                   | #editor                                                        |
|  .atomicignore          |  docs/guide.md   #file-state [M unrecorded]   LF · UTF-8       |
|  README.md          M   |  ⚠ conflicted: resolve >>>>>>> … ======= N [HASH] … <<<<<<<    |
|  docs/                  |  +----------------------------------------------------------+  |
|    guide.md         M   |  | <textarea name="content">                                |  |
|    notes.md         ?   |  |                                                          |  |
|  LICENSE                |  +----------------------------------------------------------+  |
|                         |  ● unsaved changes                     [Reload]  [Save ⌃S]     |
|                         +----------------------------------------------------------------+
|                         | #changes   Unrecorded on view "feature"                        |
|                         |   [ ] docs/guide.md   M   save first  (unsaved buffer)         |
|                         |   [x] README.md       M                                        |
|                         |       docs/notes.md   ?   untracked: not recordable here       |
|                         |       empty.txt       M   empty file: add a line to record     |
|                         |       .vault/x.md     M   managed by Atomic: use the CLI       |
|                         |   Message [________________________________]  [Record]         |
+-------------------------+----------------------------------------------------------------+
| #dialog (push confirmation / result, view-creation form)                                 |
+------------------------------------------------------------------------------------------+
```

**`<head>`.**
- `<meta name="htmx-config">` holds:
  `{"allowEval":false,"includeIndicatorStyles":false,"historyCacheSize":0,"responseHandling":[{"code":"204","swap":false},{"code":"[23]..","swap":true},{"code":"409","swap":true},{"code":"422","swap":true},{"code":"[45]..","swap":true,"error":true}]}`.
- `<body hx-history="false">`.

**`app.js`** is the editor's own script, same-origin, with no eval. It:
- tracks the buffer state B (section 5.3);
- confirms `htmx:confirm` navigations and sets `beforeunload` while B is unsaved;
- while B is unsaved:
  - disables F's checkbox in `#changes` ("save first");
  - disables the Switch button;
  - unchecks and disables "switch to it" in the new-view form;
- binds Ctrl+S.

### 5.3 The dirty model

There are four independent states, and each has exactly one owner.

| State | Values | Owner and source |
|---|---|---|
| **B(F)**: the buffer of the open file F | `saved`, `unsaved` | **The browser only.** app.js sets `unsaved` on the textarea's `input` event, and resets it when an `editor` fragment is swapped in. The server never sees B. |
| **D(F)**: F on disk against its recorded version (written but unrecorded) | `recorded` (no status entry, tracked); `unrecorded` (`M`, `A`, `T`, `P`); `conflicted` (`C`); `untracked` (`?`, or no entry with the tracked check false, i.e. ignored); `deleted` (`D`, not on disk) | The server: `status --json` plus `Tracked`, read fresh under the semaphore on every request. |
| **W**: the working copy | `clean` (no status entries; untracked files count); `dirty` | The server: `status --json` (`.clean`). |
| **P(V)**: the current view V's recorded changes against the remote (recorded but unpushed) | `Unknown`: neither cloned nor pushed in this run. `Pushed`: V's local `state` equals its baseline. `Unpushed`: it differs, so changes were recorded since the last clone or push in this run; N = `change_count` minus the baseline's. `LocalOnly`: created by the editor in this run and not pushed yet. | **The server, in memory** (D20). `baseline[view] = {state, changeCount}` is set for every view in the chain from `Outcome.Views` after a clone in this run, and for every view in the pushed chain from `Views()` after a successful push. P is computed from the current `Views()`. It is lost on restart and doesn't see pushes made outside the editor. |

- **Editable:** F is editable iff D(F) ∈ {recorded, unrecorded, conflicted} and the document has no
  read-only reason (the text, size and line-ending rules).
- **Recordable:** F is recordable iff all of these hold:
  - D(F) = unrecorded;
  - ParsePath accepts F's path (it isn't hidden);
  - F isn't a zero-byte file (D9);
  - no line of F starts with `>>>>>>>` [sem]. That would be status `C` anyway [lab]; the editor
    re-checks the selected files at record time.
- **View check:** every mutating form carries `view`, the current view when the form was rendered.
  The server compares it with `status.view`, and a mismatch gives 409 "the current view changed
  outside the editor (now X); reload". Agent hooks or a terminal can switch views [sem].

**What each action does in each state:**

| Action | B = unsaved | D(F) = unrecorded / conflicted | W = dirty (any entry) | P(V) |
|---|---|---|---|---|
| Open another file | app.js confirms "discard unsaved changes to F?" | no effect | no effect | — |
| Back, Forward, reload, close tab | `beforeunload` asks the browser. File opens use `hx-replace-url`, so there are no in-app history entries and Back always leaves the document (D17). A page restored from the browser's back-forward cache keeps its old base, so its Save gets 409 stale. | — | — | — |
| Save F | writes the buffer (base check) | stays or becomes unrecorded. **A `C` file becomes `M` as soon as no marker line remains, and is then recordable** [lab]. | — | — |
| Reload F | discards the buffer (GET F again) | — | — | — |
| Record | F's checkbox is disabled ("save first"); other recordable files stay selectable | only recordable files can be selected; `C`, zero-byte and hidden paths are refused (422) | other entries are untouched. Exception: atomic 0.22.1 un-stages unselected `A` entries [cli], and the panel warns about it. | `Pushed` → `Unpushed`; `Unknown` and `LocalOnly` stay as they are |
| Switch view | the Switch button is disabled ("save or reload first") | blocked by the server (409, lists the paths) | **blocked** by the server (409, lists every entry with advice) (D4) | — (the target view's P is shown after the redirect) |
| Create view (no switch) | allowed | allowed: the working copy isn't touched [lab] | allowed | the new view is `LocalOnly` |
| Create view + switch | app.js sends `switch=false`, so the view is created and the user is told to save first | the view is created; the switch is refused and the flash lists the reasons | the view is created; the switch is refused | `LocalOnly` |
| Push | allowed, with the warning "unsaved edits aren't pushed" | allowed, with the warning "N files have unrecorded edits; only recorded changes are pushed" | as before | → `Pushed` for every view in the pushed chain |

**Switching while dirty, spelled out.**
- The CLI refuses only dirty *tracked* files; `--force` discards them and `--stash` hides them.
  Untracked files never block, and a colliding one is **silently overwritten** [cli][sem].
- The editor therefore refuses a switch while `status --json` has **any** entry, and lists each one
  with advice:
  - **unrecorded and recordable:** "record it first";
  - **zero-byte:** "add at least one line, then record" (D9);
  - **under a hidden path** (for example `.vault/…`, edited by a terminal or a hook): "managed by
    Atomic: record or restore it with the CLI";
  - **untracked:** "move it out of the working copy, or add it to .atomicignore";
  - **conflicted:** "resolve the markers and record";
  - **deleted:** "record or restore it with the CLI".
- It never offers `--force` or `--stash`.

### 5.4 User flows

**Open a file**
1. The user clicks `docs/guide.md` in `#tree`. If B is unsaved, app.js confirms the discard.
2. The browser sends `GET /files/docs/guide.md`. `ParsePath` runs (404 on any rule), then
   `editor.Open`:
   1. take the semaphore;
   2. `Status`, for F's entry;
   3. with no entry, `Tracked(F)`;
   4. `Files.Read`;
   5. work out editability and the banner (conflicted, read-only reason, untracked).
3. The response renders `editor`:
   - the header: the path, `#file-state`, and the line-ending and BOM indicators;
   - the banner, if any;
   - the form, with a `readonly` textarea when the file isn't editable;
   - hidden `base` and `view` fields.

   htmx **replaces** the URL, so a reload reopens the file.

**Edit and save**
1. Typing marks B unsaved ("● unsaved changes").
2. Save (the button or Ctrl+S) sends `PUT /files/{p}` with `content`, `base` and `view`.
3. `editor.Save`:
   1. take the semaphore; `Status`; the view check;
   2. D(F) must be editable;
   3. `Files.Write(p, base, text)`;
   4. `Status` again, for the new D(F).
4. **200:** a new `editor` with the new base, plus `HX-Trigger: tree-changed, changes-changed`.
   app.js resets B.
5. **409 stale:** `editor-stale` keeps the user's text and loads the current disk base. It says:
   "`docs/guide.md` changed on disk since you opened it."
   - **Reload** discards the user's text.
   - **Save** overwrites the file with it. Overwriting is always an explicit second save.

**Record a change**
1. **`#changes`** lists the status entries:
   - recordable files get checkboxes, and the open file is pre-checked unless B is unsaved;
   - every other entry shows its advice (section 5.3);
   - when there are unselected `A` entries, a warning reads "unselected added files will be
     un-staged";
   - with no effective identity, the form is replaced by instructions (D7).
2. The user enters a message and clicks Record. `POST /changes` sends `message`, `view`, and one
   `path` per checked box.
3. The handler runs `ReadForm(Message, View)`. Problems give 422, with a re-render that keeps the
   message. Each `path` goes through `ParsePath`. No selection gives 422.
4. `editor.Record`:
   1. take the semaphore; `Status`; the view check;
   2. resolve the effective identity (D6): `IdentityByName(DOCEDIT_IDENTITY)`, or `Whoami`. None →
      422 NoIdentity;
   3. each path must be recordable. A zero-byte file → EmptyFile; markers → ConflictMarkers. Each
      refusal lists its paths;
   4. `Repo.Record({Identity, Message, Paths})` under `Lifetime + CLITimeout`. atomic's
      `NothingToRecord` and `ConflictMarkers` become 422, and `IdentityMissing` becomes 422
      NoIdentity.
5. **200:**
   - a fresh `changes`;
   - the OOB flash "Recorded `XH5475WV6QIV` “msg” on view feature (2 files) as alice";
   - `HX-Trigger: tree-changed, file-changed, views-changed`.

   P moves per section 5.3. Nothing is pushed.

**Push**
1. "Push…" sends `GET /push`. `editor.PushPlan`, under the semaphore, gathers:
   - the current view and its root→leaf chain, from `Views()` and the `parent` links;
   - the scopes;
   - each chain view's P;
   - the unrecorded count, from `Status`;
   - the effective identity;
   - `origin`'s URL, from `Remotes()`.

   The confirmation reads, for example: "Push view `feature` to origin (`https://…/code`) as
   `alice`. Atomic pushes the whole chain, root first: `dev` (shared, 3 changes recorded since the
   last push) → `feature` (draft, not pushed yet). `feature` arrives as a draft. Not included: 2
   files with unrecorded edits." Confirm is disabled when there is no identity or no origin.
2. Confirm sends `POST /push` with `view=feature`.
3. `editor.Push`:
   1. Take the semaphore and hold it for the whole push. Other requests get 503 "busy: pushing"
      after `LockWait`.
   2. `Status`: the current view must equal `view`, else 409.
   3. Resolve the effective identity. None → 422.
   4. `Repo.Push({Remote: "origin", View, Identity, RequestTimeout})`, which runs
      `push --from-view=<view> --to-view=<view> …` (D21) under `Lifetime + PushTimeout`.
4. **Success:** `Views()` sets the baselines for every view in the chain, so P becomes `Pushed`.
   `push-result` shows the stdout summary.
5. **Failure:** 502 with the mapped guidance from section 7, plus atomic's last `✗` line, its stage
   lines and its hint.

**Select a view (switch)**
1. `#viewbar` has a `<select>` of the visible views, with the current one selected. Each shows a
   scope and parent hint, and its P.
   - `stash/*` and `atomic-clone-scaffold-park` are hidden by default [sem]; "Show all views" sets
     `?all=true`.
   - The current view is always shown.
2. If B is unsaved, the Switch button is disabled.
3. Switch sends `PUT /views/current` with `from` and `to`.
4. `editor.SwitchView`:
   1. Take the semaphore.
   2. `Views()`: `to` must be listed, else 422. Names are compared exactly, so names atomic accepts
      but the editor wouldn't create still work. `to == from` is a no-op.
   3. `Status`: `view == from`, else 409. Any entries → 409 Dirty, with the advice list.
   4. `Repo.SwitchView(to)` under `Lifetime + CLITimeout`.
   5. `UnrecordedChanges` (a race) → 409.
   6. Exit 128 or any other failure: re-read `Status` and report "still on `from`" with atomic's
      message [sem].
5. **Success:** re-read `Status`.
   - If the open file still exists, redirect to `/files/<p>?switched=<from>`.
   - Otherwise, redirect to `/?switched=<from>&closed=<p>`.

   The page shows "Switched from X to Y", or "`<p>` isn't in view Y". The full navigation reloads
   every panel and buffer.

**Create a view**
1. "New view…" opens a form in `#dialog` with `name`, a "switch to it" box (checked by default, and
   unchecked and disabled while B is unsaved) and a hidden `from` (the current view). The help text
   says: "Creates a draft view seeded with every change in `<from>`."
2. `POST /views`. `ReadForm`, then `repo.ValidNewViewName`. Problems give 422.
3. `editor.CreateView`:
   1. take the semaphore; `Status` and the view check;
   2. `Views()`: if the name exists → 422 ViewExists;
   3. `Repo.CreateView(name, from)`. A `ViewExists` from a race → 422;
   4. mark the view `LocalOnly`.
4. **Without switch:** 200 `viewbar` and the flash "Created draft view N from F (seeded with K
   changes)". K comes from `Views()`.
5. **With switch:** apply the switch gate.
   - **Blocked:** 200 `viewbar` and the flash "Created view N; not switched because …", with the
     list.
   - **Clear:** `Repo.SwitchView(N)`, then `HX-Redirect`.

---

## 6. Configuration

All settings come from `s.Process.Environment` through bedrock `config`. Every problem is reported
at once, and a `*config.Error` exits 78 [humus].

| Variable | Default | Validation |
|---|---|---|
| `DOCEDIT_PROJECT_URL` | required | `repo.ParseProjectURL`: `https`, a host, and no userinfo, query or fragment. The path is `/workspaces/<w>/projects/<p>`, optionally with `/code`; the normalised form ends in `/code` [cli]. **UNVERIFIED:** that a URL copied from atomic.storage has this shape. The error message shows the expected shape; the manual checklist (S31, step 2) confirms it. |
| `DOCEDIT_WORKDIR` | required | `if !filepath.IsAbs(v) { v = filepath.Join(Files.Getwd(), v) }`, then `filepath.Clean`. `Getwd` is called only for relative values, and `filepath.Abs` never [host]. (An unconditional `Join` would turn `/srv/x` into `<cwd>/srv/x`.) |
| `DOCEDIT_VIEW` | `dev` | `^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`. Used only when cloning [cli]. |
| `DOCEDIT_ATOMIC` | `LookPath(PATH)` | absolute; must exist (`Stat`) |
| `DOCEDIT_IDENTITY` | the default identity | non-empty, no leading `-`, no control characters. Checked in Init with `IdentityByName`, and a missing identity is a config error (D6). |
| `DOCEDIT_ADDR` | `127.0.0.1:8443` | `httpserver.CheckAddr`; loopback only (`localhost` or `IsLoopback`) [humus]; **port 0 is refused**, because the Host allowlist, the cookie name and the printed URL need the real port. The host also decides the certificate's names (below). |
| `DOCEDIT_MAX_FILE_BYTES` | `1048576` | 1 KiB to 10 MiB |
| `DOCEDIT_CLI_TIMEOUT` | `60s` | > 0 |
| `DOCEDIT_PUSH_TIMEOUT` | `5m` | > 0 |
| `DOCEDIT_CLONE_TIMEOUT` | `15m` | > 0 |
| `DOCEDIT_REQUEST_TIMEOUT` | `60s` | whole seconds, ≥ 1 (atomic `--timeout`) |
| `DOCEDIT_READ_HEADER_TIMEOUT`, `DOCEDIT_READ_TIMEOUT` (`30s`), `DOCEDIT_WRITE_TIMEOUT` (the push timeout + 1m), `DOCEDIT_IDLE_TIMEOUT`, `DOCEDIT_MAX_HEADER_BYTES` | httpserver's defaults unless noted | the httpserver `Check*` functions; `WRITE_TIMEOUT > PUSH_TIMEOUT` |
| `HOME` | required | absolute. It is the child's HOME (section 3.2). |
| `HUMUS_SHUTDOWN_GRACE_PERIOD`, `HUMUS_SHUTDOWN_DRAIN_DELAY` | humus's own | humus's own |

**The certificate (D12).** There is no TLS setting and no certificate file. At every startup,
`Init` calls `selfsigned.New(h.Random, h.Now(), hosts)`:
- **`hosts`** is `localhost` and `127.0.0.1`, plus `DOCEDIT_ADDR`'s host when it is another
  loopback IP literal, such as `::1` or `127.0.0.2`. A `localhost` listen address adds nothing,
  because the certificate already names it.
- **The key** is a new ECDSA P-256 key, kept only in memory. **The serial number** is 16 bytes read
  from `h.Random`.
- **The validity** runs from one hour before `h.Now()` to 397 days after it. No run outlives it,
  and it stays under the 398-day maximum that browsers enforce for publicly trusted server
  certificates.
- **Into httpserver.** `Init` sets `settings.HTTP.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}`
  and checks it with `httpserver.CheckTLS`. A failure in either is a plain error (exit 1), not a
  config error, because no setting can fix it.
- **The startup line** prints the certificate's SHA-256 fingerprint (`selfsigned.Fingerprint`)
  and says that the browser will warn once for this run (section 8.1).

**Wiring.**

```go
// cmd/atomic-doc-editor/main.go: the program's edge
func main() {
	humus.MainOn(app.Acquire, app.Init, append(httpserver.Defaults(), humus.WithDrain(nil))...)
}
```

- **`WithDrain(nil)`** removes `httpserver.Defaults()`'s 5 s Kubernetes drain. Ctrl-C then stops at
  once; the 10 s grace period remains.
- **`app.OSHost()`** is the only place OS-backed parts are built: `host.IPNetwork{}`,
  `host.OSFilesystem{}`, `OSRoots{}` (`os.OpenRoot`),
  `atomiccli.OSRunner{WaitDelay: 10s, MaxOutput: 16 MiB}`, `crypto/rand.Reader` and `time.Now`.

**`app.Init(ctx, s, h)`** runs in this order:
1. `h.check()`.
2. Read the settings.
3. Resolve the binary.
4. `ChildEnv`.
5. `NewClient`.
6. `ReadVersion` (a warning only).
7. `bootstrap.EnsureWorkingCopy`, before listening, so a failed clone never holds the port [humus].
8. `OpenRoot`, with `OnStop(root.Close)`.
9. `workspace.New`, then `SweepTemps`.
10. `repo.Open`.
11. The identity check:
    - `DOCEDIT_IDENTITY` set → `IdentityByName`; not found is a config error;
    - otherwise → `Whoami`; none adds a warning and the banner, and record and push are disabled.
12. The session token: `io.ReadFull(h.Random, token[:32])`.
13. The certificate: `selfsigned.New(h.Random, h.Now(), hosts)`, set as `settings.HTTP.TLS`, then
    `httpserver.CheckTLS` (above).
14. Create the lifetime context, with `OnStop(cancel)`.
15. `editor.New`, with `Cloned` from the Outcome.
16. `web.New`, with the port and the token.
17. `httpserver.NewService(ctx, s, h, settings.HTTP, handler)`.
18. Print two lines to `s.Process.Stderr`:

    ```
    atomic-doc-editor: open https://127.0.0.1:8443/?token=<t>  (project …, view …)
    atomic-doc-editor: the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 <AB:CD:…:EF>, then proceed
    ```

On any error, Init writes one plain line to `s.Process.Stderr` before returning it.

---

## 7. Errors and UX for failures

| Failure | Detected by | What the user sees |
|---|---|---|
| CLI missing from PATH | `LookPath` fails; at runtime, the runner error wraps `fs.ErrNotExist` | Startup exit 78: "atomic not found on PATH (`<PATH>`); install atomic 0.22.x or set DOCEDIT_ATOMIC". At runtime: a 500 page saying the same. |
| Untested atomic version | `--version` | A warning on stderr and a page banner |
| The browser's certificate warning | the browser, on the first visit of each run | Expected, not a failure (D12). The startup line says so and prints the fingerprint; the README explains how to compare it and proceed. |
| The certificate can't be made | `selfsigned.New` or `httpserver.CheckTLS` fails | Startup exit 1, with one plain line on stderr |
| Clone failure: auth | exit 4 `Authentication failed` | Exit 1: "atomic.storage refused your identity. Run `atomic identity whoami`, then `atomic identity register https://atomic.storage`. The partial clone was removed." |
| Clone failure: not found | exit 4 `HTTP error 404` | Exit 1: "project not found, or not visible to your identity (atomic.storage answers 404 for private projects). Check DOCEDIT_PROJECT_URL; register your identity" [cli]. **UNVERIFIED:** whether public projects need a registered identity; the manual checklist (S31, step 2) confirms it. |
| Clone failure: offline | exit 4 `Failed to connect` | Exit 1: "couldn't reach `<host>`; check the network or proxy settings" |
| Clone interrupted or timed out | the runner returns a context error | Exit 1: "clone cancelled; the partial clone at `<Dir>` was removed" (D15) |
| Clone: the remote view is missing | `change_count == 0` and absent from `RemoteViews` | Exit 78: lists the remote's views; "set DOCEDIT_VIEW" (D15) |
| An incomplete earlier clone | no remotes configured (section 4.1 step 5) | Exit 78: "`<Dir>` looks like an incomplete clone; delete it and restart" |
| The directory isn't a clone, or is a clone of another project, or has no `origin` | section 4.1 checks | Exit 78, naming the setting |
| Moved working copy | `MovedWorkingCopy` (`status` exits 3 [lab]) | Exit 1: "this working copy was moved or copied; clone again into a new directory" |
| Missing identity | `whoami` prints `⚠ No default identity set`, or `IdentityMissing` | Banner: "No Atomic identity: recording and pushing are disabled. Create one with `atomic identity new <name> --email <email> --set-default` and register it with `atomic identity register https://atomic.storage`." Record → 422; Push → the button is disabled. `DOCEDIT_IDENTITY` naming a missing identity → startup exit 78. |
| Record with nothing to record | exit 1 `Nothing to record` | 422: "the selected files match their recorded versions" |
| Record of a zero-byte file | editor check | 422: "Atomic 0.22.1 can record emptying a file as deleting it; keep at least one line" (D9) |
| Conflicted file | status `C` | An editor banner with marker help: "lines between `>>>>>>> N` and `<<<<<<< N` are the alternatives; `======= N [HASH]` separates them" [sem]. It becomes recordable once no marker line remains [lab]. Never `--allow-conflict-markers`. |
| Push rejected: diverged (scope or parent mismatch) | `Diverged` | 502: "the remote already has a view named `<v>` with a different scope or parent. Create a new view from this one and push that instead." |
| Push rejected: the remote changed (409) | `RemoteRejected` | 502: "the remote refused the update, probably because it changed. Pull is out of scope here. **First save and record every edit here (the changes panel must be empty; pull re-materializes the view and has no dirty-copy guard [sem])**, then run `atomic pull` in a terminal, resolve, record, and Push again." While the changes panel isn't empty, the message lists its entries instead of the pull step. |
| Push: auth or wrong identity | `Auth` or `IdentityMissing` | 502: names the identity used, plus the register command |
| Push: not found | `RemoteNotFound` | 502: as for clone |
| Push: offline or timeout | `Offline`, `Timeout` | 502: "retry later". The working copy is unchanged; only recorded changes were involved. |
| Push: post-push verification | `PushUnverified` | 502: atomic's text verbatim |
| Busy | the semaphore wait exceeds LockWait | 503 into `#flash`: "busy with `<op>`; try again" |
| Another atomic process holds the database | `Locked` (exit 3 or 128 [lab]) | 503: "another atomic command is using this working copy (a terminal or an agent hook?)" |
| View changed outside the editor | the view check | 409: banner "now on view X"; Reload |
| Stale file | the base check | 409: `editor-stale` (section 5.4) |
| No or invalid session cookie | the session middleware | 403 page: "open the link printed in the terminal where atomic-doc-editor is running" |
| Unexpected (`Internal`, `Panic`, `Conflict` outside push, `ErrSchema`) | — | 500 ErrorPage: the title, atomic's last `✗` line and hint, and "this is likely an editor bug; see the server log". The log line has only `repo.Error.Error()` (section 8.2). |

**Failure rendering.**
- **Expected refusals** are rendered by the handler: 409 or 422 in place, or retargeted into
  `#flash`.
- **Everything else** returns an error to the hypermedia ErrorPage.
  - For htmx it sets `HX-Retarget: #flash` and `HX-Reswap: innerHTML`, plus its own `Vary`,
    because headers the handler set are dropped [humus].
  - For a plain browser it renders a full error page.
- A `*hypermedia.RequestError` keeps its status.

---

## 8. Security

### 8.1 Network exposure, the session, origin checks and request limits

**Binding.**
- `DOCEDIT_ADDR` must be a loopback address with a fixed port.
- TLS is always on, with the per-run self-signed certificate (D12). It names only `localhost` and
  loopback addresses, so a DNS-rebinding hostname also fails the browser's certificate check.

**The self-signed certificate (D12).**
- **What it keeps.** The traffic is encrypted, the page is served over `https`, and the session
  cookie keeps `Secure` and the `__Host-` prefix. `localhost` and loopback IPs are potentially
  trustworthy origins in any case. **UNVERIFIED:** that each browser the user uses keeps the
  `__Host-` cookie on a loopback origin whose certificate warning was accepted; the manual
  checklist (S31, step 3) confirms it.
- **What it gives up.** No CA vouches for the server. The browser warns on the first visit of every
  run, so the warning alone can't tell the editor from another program on the port. Three things
  make up for it:
  - the startup line prints the fingerprint, to compare in the browser's certificate viewer;
  - the editor exits when its port is taken: `httpserver.NewService` listens inside `Init` and
    fails it on `EADDRINUSE` [humus], before the startup line is printed, so the editor never
    prints a token link for a port it doesn't hold;
  - the token comes only from the editor's own stderr, so a program on the port gets no session.
- **No HSTS.** The editor never sends `Strict-Transport-Security`. Under HSTS a browser lets no one
  proceed past a certificate warning for that host (RFC 6797 §12.1), so each run's new certificate
  would lock the user out.
- **The key** is generated in memory at startup, and never written to disk, logged or reused. In
  Go 1.27 `ecdsa.GenerateKey` draws from the system's secure source whatever reader it is given, so
  the key never depends on `Host.Random` [host].

**Middleware**, outermost first:
1. **`onlyHost`.** The `Host` header must be the configured address, `localhost:<port>`,
   `127.0.0.1:<port>` or `[::1]:<port>`. Anything else gets 421 [humus], so DNS-rebinding requests
   never reach a handler, GETs included.
2. **`session` (D19).** It holds the 32-byte token from `Host.Random`.
   - **The exchange.** A GET with `?token=<t>` matching under `subtle.ConstantTimeCompare` sets the
     cookie `__Host-docedit-<port>=<t>` (`Path=/; Secure; HttpOnly; SameSite=Strict`). It then
     answers 303 to the same URL without `token`.
   - **Every other request, GETs and static files included,** needs that cookie with the same
     constant-time check, or it gets 403.
   - **Why the port is in the cookie's name:** two editors on different ports don't overwrite each
     other's cookie.
   - **What it stops:**
     - other OS accounts on the machine, who can reach loopback but can't read this user's
       terminal;
     - scripts that skip TLS checks (`curl -k`).
   - **SameSite=Strict also stops cross-site GETs** from a hostile page in the user's browser.
     Without it, such a page could hold the semaphore and keep Save and Record returning 503.
   - **Out of scope:** a process running as the same user. It could run `atomic` directly anyway.
3. **`http.NewCrossOriginProtection()`.** Its deny handler renders the ErrorPage (403). It rejects
   cross-origin non-GET requests by `Sec-Fetch-Site` or `Origin` [humus]. It lets requests through
   that carry neither header, which is why the session exists.
4. **`http.MaxBytesHandler(site, 2*MaxFileBytes + 64 KiB)`.**
   - The editor form is multipart, so there is no percent-encoding blow-up; CRLF at most doubles
     the size.
   - An overflow is a 413 `RequestError` [humus].
   - The decoded `content` is checked against `MaxFileBytes` (422).
5. **Security headers:**
   - `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'`
   - `X-Content-Type-Options: nosniff`
   - `Referrer-Policy: no-referrer` (so the token can't leak through a referrer)
   - `Cache-Control: no-store` on HTML
   - never `Strict-Transport-Security` (see above)

**CSRF in depth.**
- Every mutation is PUT or POST, and no GET changes state or reaches the network. There is no
  network check of the remote at all (D20).
- Mutation handlers require `HX-Request: true`, and a cross-site form can't set it without a CORS
  preflight, which the server never answers.
- The SameSite=Strict session cookie covers the rest.

**Privacy.** htmx's `historyCacheSize: 0` and `hx-history="false"` keep file contents out of
`localStorage` (D17).

### 8.2 Argument injection, paths, process isolation, secrets and logs

**Argument injection into the CLI.**
- **argv only.** There is never a shell.
- **One argv shape**, enforced by `atomiccli.Command` (D18):
  - flags are `--name` or `--name=value`;
  - every positional (paths, view names, the prefix, an identity name for `show`, `origin`, the
    clone URL and directory) comes after `--`;
  - nothing but operands comes after `--`.
- **Paths:**
  - `ParsePath` refuses elements that start with `-`;
  - the tracked check passes the path as the value of `--path=<p>` [cli].
- **Record messages:** required, non-blank, at most 1000 runes, no NUL. Passed as
  `--message=<m>`, so a leading `-` is safe.
- **New view names:** the Go allowlist `^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,98}[A-Za-z0-9_-])?$`, with
  no `..`. It is a strict subset of atomic's local rules (no space, `/ \ NUL : * ? " < > |`; no
  leading or trailing dot; at most 255 bytes) and its service rules (at most 100 bytes; no `..`)
  [cli].
- **Existing view names**, for switch, `--from=`, `--from-view=` and `--to-view=`: accepted only if
  they exactly match a name from `view list --json`.
- **The remote** is always the literal `origin`.

**Paths.** See section 4.2. A browser path never reaches the CLI or the disk without passing
`ParsePath` and the `os.Root` checks. The hidden set covers `.atomic/` at any depth (its
`config.toml` holds the remote URL), and root `.vault/`.

**Process isolation.** The explicit child environment (section 3.2) means an inherited
`ATOMIC_AGENT_IDENTITY`, `COMPLETE` or `ATOMIC_SERVICE` can't change who signs, what runs, or
whether the daemon starts.

**Secrets.**
- `DOCEDIT_PROJECT_URL` refuses userinfo.
- `remote --verbose` lines go through `ParseRemoteURL`, which strips userinfo; the raw lines are dropped.
- The TLS key and the session token stay in memory; neither is written to disk or logged. The
  token is printed only to the terminal's stderr. The certificate's fingerprint is printed there
  too; it is public.

**Logs.** humus hypermedia logs `err.Error()` for every handler error that isn't a `RequestError`
[humus]. So:
- `atomiccli.ExitError.Error()` is `atomic <sub words>: exit status <n>`;
- `repo.Error.Error()` is `repo: <op>: <kind> (<code>, exit <n>)`;
- neither ever includes flags, operands, stdout, stderr, the message or the hint;
- no other code logs argv;
- logs never contain file contents, record messages, paths, the token, the TLS key or remote URLs
  with userinfo.

A test asserts that a failed record's `Error()` contains neither the message nor the paths.

---

## 9. Testing strategy

**Rules.**
- Assert only with `testify/require`, and only on the test goroutine (CLAUDE.md).
- Fakes record their calls under a mutex; tests read them after the response.
- No real network, and no files outside `t.TempDir()`. hosttest and `os.OpenRoot` on temp
  directories are fine.
- **`go test -race ./...` never needs atomic.**

| Package | What is tested | How |
|---|---|---|
| `atomiccli` | `OSRunner`: exact argv (including odd names after `--`); env isolation (the child doesn't see the parent's HOME); a non-zero exit as a Result; cancellation wrapping the cause; the output limit; `ErrInvalidCmd`; a missing binary | The helper-process pattern: re-run the test binary, choosing the mode with a **test flag**, not an env var [host]. Outside synctest, with `GORACE=atexit_sleep_ms=0` in the child's env. |
| `atomiccli` | `Client`: the argv is exactly `--no-color`, Sub, Flags, `--`, Operands; `--` only when there are operands; invalid Sub words, flags without `--`, a bare value or a `--` flag → `ErrInvalidCmd`; `ExitError.Error()` contains no flag, operand or output | A recording `RunnerFunc` |
| `atomiccli` | The `ChildEnv` allowlist (drops `ATOMIC_AGENT_IDENTITY`, `CI`, `COMPLETE`; requires HOME); `LookPath` | Table tests with a map-backed `bedrock.Environment` and a fake `stat` |
| `repo` | Every operation's `Command` (asserting that `Operands` holds only the paths, names, prefix, `origin`, URL or directory), and decoding of every document | `atomicclitest.Script` fed **golden** stdout, stderr and exit codes from `testdata/v0.22.1/*` |
| `repo` | Error classification: each rule of section 3.8, including the last-`✗`-line choice, `Stages`, and the rules that ignore exit codes (lock at 3 and 128, moved copy at 3 and 128) | One golden per row: captured samples where they can be made offline, and source-quoted `synthetic/` samples otherwise (see below) |
| `repo` | `repo.Error.Error()` redaction | A failed record whose message and paths must not appear in `Error()` |
| `repo` | `ParseProjectURL` (refuses userinfo); `ParseRemoteURL` (strips it, e.g. `https://user@tenant.atomic.storage/workspaces/w/projects/p/code`); `Equal`; `ValidNewViewName`; the record header regex; `schema_version` guards | Table tests, including names atomic accepts but the editor refuses (tab, `é`, leading `-`) |
| `workspace` | The `ParsePath` table, with hidden names at depth and case-folded (`sub/.git/config`, `a/.atomic/config.toml`, `x/.atomic-sandbox`, `.ATOMIC/config.toml`, `.Vault/x`) and nested `docs/.vault/x` allowed; symlink cases; nested-repository skipping in `List`; write keeps the mode and leaves no temp file; `ErrStale`; `SweepTemps` | `os.OpenRoot(t.TempDir())`, opened by the test as its own edge |
| `workspace` | `Decode`/`Encode`: LF, CRLF, mixed, bare CR, BOM, no trailing newline, an empty file, invalid UTF-8, NUL | Pure table tests |
| `bootstrap` | Every branch of section 4.1, with `RemoveAll` on every clone failure only when `created`, and never on `TargetExists`; a cancelled clone; incomplete clone (no remotes); no `origin`; `SameFile`; the config-error versus plain-error split; the `.git` walk (a `.git` inside the hosttest root above `Dir` refuses; the walk leaving the root stops with a warning) | **`hosttest.New(t).Filesystem()`** as the `FS`. It returns real `os` FileInfos, so `os.SameFile` works, and it is confined to the test directory. A fake `Atomic` whose `Clone` step creates `<dir>/.atomic/atomic.redb` through the same filesystem. **No map-backed FS**, because `os.SameFile` is always false on foreign FileInfos. |
| `editor` | The full action-by-state matrix of section 5.3, including: a C file saved without markers becomes recordable; zero-byte and hidden-path entries block a switch with advice; the P transitions (clone baseline, record → Unpushed, push → Pushed for the chain, a created view → LocalOnly); the effective identity reaching both Record and Push; view-check mismatches; Busy (a fake Repo blocks on a channel while a second call times out under `synctest`) | A fake `Repo` and `Files` (in-memory); `Now` is a fixed clock |
| `web` | Each route's status, `HX-*` headers, `Vary`, fragment versus page; 405 with `Allow`; 404 for hidden paths; 422 re-renders keep input; ErrorPage retargeting; the switch redirect's `switched`/`closed` parameters (an invalid `closed` isn't rendered); `hx-replace-url` on tree links; the textarea's leading-newline rendering | `hypermedia.NewSite(&humus.Setup{Telemetry: telemetry.Noop()}, …)` plus `httptest.NewRecorder`, with a fake `web.Editor` [humus] |
| `web` | Middleware: 421 for a foreign Host; the session exchange (good token → cookie and 303 without `token`; wrong token → 403); a missing or wrong cookie → 403 on GET, POST and static; 403 cross-site; 400 without `HX-Request`; 413 for an oversized body | The same, with a fixed token |
| `web` | The vendored htmx is the pinned release | An offline SHA-512 of the embedded `htmx.min.js` against a pinned constant, plus `version:"2.0.11"` [humus] |
| `selfsigned` | The parsed certificate's properties, never its bytes: a P-256 ECDSA public key that matches `PrivateKey`; `ECDSAWithSHA256`; the DNS names and IP addresses from `hosts` (`::1` among them when given); `NotBefore` and `NotAfter` exactly `now − 1h` and `now + 397 days`, with a `now` in whole seconds; `ServerAuth` only, and not a CA; the serial equal to the first 16 bytes of an identically seeded reader; `Leaf` set; `Verify` against a pool holding only the certificate succeeds for `localhost` and `127.0.0.1` at `now`, and fails at `now + 398 days` and for `example.com`; a TLS handshake over `net.Pipe` with that pool, and with `tls.Config.Time` returning `now`, completes (the server side reports back over a channel); `ErrNoHosts`, `ErrInvalidHost`, a failing reader (`iotest.ErrReader`) and `ErrZeroSerial` (16 zero bytes); `Fingerprint`'s value and its `^([0-9A-F]{2}:){31}[0-9A-F]{2}$` form | Table tests with a seeded `math/rand/v2` `ChaCha8` as `random` and a fixed `now`. In Go 1.27 `ecdsa.GenerateKey` and ECDSA signing ignore the reader unless `GODEBUG=cryptocustomrand=1` is set, so the key and the signature differ on every run, and no test compares bytes. `testing/cryptotest.SetGlobalRandom(t, seed)` would make them reproducible, but it changes the whole process, can't be used in parallel tests, and Go warns that its outputs may change between releases. No test needs it [host]. |
| `app` | The whole service: settings errors → exit 78 with every `config NAME:` line (including an absolute, a relative and a `..` `DOCEDIT_WORKDIR`, and port 0); the certificate's hosts for `127.0.0.1:8443`, `localhost:8443` and `[::1]:8443`; clone on startup; verify; the token URL and the fingerprint on stderr; serving over TLS with the cookie; open → save → record through HTTP; SIGTERM → exit 0 | `httpservertest.Start(t, app.Host{IPNetwork: th, Files: th.Filesystem(), Roots: app.OSRoots{}, Programs: script, Random: rand.NewChaCha8(seed), Now: func() time.Time { return start }}, app.Init, humustest.WithEnv(…))` inside `synctest.Test`. `start` is the bubble's clock, read when the test begins, so the certificate is valid at the time the client checks it. The test supplies no certificate and no CA: it reads the fingerprint from stderr, makes a first request through `th.HTTPClient()` with a `VerifyConnection` that pins it, puts `resp.TLS.PeerCertificates[0]` in an `x509.CertPool`, and from then on uses `httpservertest.NewClient(th, pool)` [humus][host] |

**Golden samples.** `internal/repo/testdata/v0.22.1/` holds stdout and stderr files with an
`exit-codes.json` index, captured by `scripts/capture-golden.sh` (story S22).
- **How the script runs:**
  - It runs the real CLI under `env -i`, with `HOME` and `ATOMIC_CONFIG_DIR` in a `mktemp -d`
    directory, `ATOMIC_LOG=off`, and throwaway identities. It never reads the user's `~/.atomic`.
  - It contacts nothing but 127.0.0.1.
  - It is documented, not run by `go test`.
- **Captured offline:**
  - every local document: status, view list, log, change, identity whoami/show, version, remote --verbose,
    and no remotes;
  - local refusals: nothing to record, conflict markers, unrecorded changes on switch, view exists,
    view not found, invalid argument, exit-2 parse errors;
  - `IdentityMissing` for record (128) and identity show (3);
  - a lock, held by a small `flock` helper, on status (3) and log (128);
  - a moved copy (`cp -a`) on status (3) and log (128);
  - against a closed 127.0.0.1 port: push, clone and `view list --remote`, each with stage lines;
  - push with a bad `--identity`;
  - `Remote 'origin' not found`;
  - HTTP 401, 404, 409 and 413 from a local plain-HTTP stub on 127.0.0.1, the same way this
    design observed them [cli].
- **Synthetic** (`testdata/v0.22.1/synthetic/`): server-only outcomes that no offline stub can
  produce: diverged (exit 3), `does not contain proposed patch`, the verification stages, and push
  or clone success output.
  - Each file starts with a comment that cites, as a permalink at the pinned commit, the lines of
    `atomic-cli/src/commands/rpc.rs`, `atomic-cli/src/commands/push/helpers.rs` or
    `atomic-cli/src/commands/clone/helpers.rs` it was built from.
  - The tests name them `synthetic`.
  - Story S32 replaces them with sanitised real samples after the manual checklist (S31).

**Real-CLI integration** (`//go:build interop`, `internal/repo/interop_test.go`):
- It resolves `atomic` from the test's own `PATH` at its edge. It **fails**, rather than skips, when
  the binary is missing.
- HOME and `ATOMIC_CONFIG_DIR` are `t.TempDir()`.
- It runs everything **through the real `atomiccli.Client`**, so the argv shape is exercised.
- It covers, offline: `identity new`, `init`, `add`, `Status`, `Views`, `CreateView`, `SwitchView`
  and its dirty refusal, `Record` with several paths and `--identity=`, `Tracked`, `Whoami`,
  `IdentityByName`, `Remotes` (none, and one after `remote add`), and a workspace write followed by
  `Status`.
- It checks that every non-synthetic golden still decodes against the installed binary.
- Run it with `go test -race -tags interop -run '^TestInterop_' ./internal/repo/`.
- Recommendation: add `go vet -tags interop ./...` to the verify list in `CLAUDE.md`,
  `.github/copilot-instructions.md` and `.claude/backlog.json`, all in one PR [host].

---

## 10. Implementation order

The backlog has 32 issues, one pull request each. The issues hold the acceptance
criteria; this section gives only the order and the dependencies. Story keys (S1, S2, …) are used
throughout this document; the Issue column maps each key to its GitHub issue.

**How stories are scoped.**
- **The `story` label.** Every item labelled `story` is worked by the autonomous backlog agent and
  must merge on fakes alone, except the two marked **Requires the atomic CLI** (S22 and S30). Those
  need a machine with atomic 0.22.1 on `PATH`, and neither needs the network. Run each with
  `/backlog:next-issue --issue <n>` on such a machine, then restart the loop.
- **The S31 exception.** S31 is a human checklist, labelled `manual` (not `story`), which the
  backlog selector skips. The owner runs it against one of their atomic.storage projects; it
  confirms every UNVERIFIED item marked S31.
- **The golden capture comes late on purpose.** The types other packages program against live in
  S5, so bootstrap, editor and web build on fakes without S22's samples. A run without atomic
  works S1 to S21, stops at S22, and then works S23 to S29 once S22 is done.
- **Interfaces.** A story's interfaces hold only the methods that story uses (section 2.2).
- **Dependencies.** The ones listed are complete. The backlog uses native GitHub dependencies, so
  any story whose dependencies have merged can start.
- **Order.** The list is in topological order. Filed in this order, every story gets a higher issue
  number than each of its dependencies, so the backlog's lowest-number-first rule never picks a
  story before what it depends on.
- **Sizes.** S is up to about 200 lines of non-test Go (or docs and CI only), M about 200 to 450,
  and L about 450 to 600 or with unusually heavy tests.

| Key | Issue | Story | Blocked by | Size | Notes |
|---|---|---|---|---|---|
| S1 | [#5](https://github.com/Zaba505/atomic-doc-editor-poc/issues/5) | **atomiccli**: create the module and run programs with an explicit environment | — | M |  |
| S2 | [#6](https://github.com/Zaba505/atomic-doc-editor-poc/issues/6) | **ci**: run the verify commands on every pull request | S1 | S |  |
| S3 | [#7](https://github.com/Zaba505/atomic-doc-editor-poc/issues/7) | **atomiccli**: build atomic's child environment and find the binary on path | S1 | S |  |
| S4 | [#8](https://github.com/Zaba505/atomic-doc-editor-poc/issues/8) | **atomiccli**: build atomic's argv in one shape and script it in tests | S1 | M |  |
| S5 | [#9](https://github.com/Zaba505/atomic-doc-editor-poc/issues/9) | **repo**: define project urls, view names, documents and typed errors | S1 | M |  |
| S6 | [#10](https://github.com/Zaba505/atomic-doc-editor-poc/issues/10) | **workspace**: confine browser paths and decode and encode text files | S1 | M |  |
| S7 | [#11](https://github.com/Zaba505/atomic-doc-editor-poc/issues/11) | **workspace**: read, write and list files inside the working copy | S6 | M |  |
| S8 | [#12](https://github.com/Zaba505/atomic-doc-editor-poc/issues/12) | **selfsigned**: make the per-run tls certificate in memory | S1 | M |  |
| S9 | [#13](https://github.com/Zaba505/atomic-doc-editor-poc/issues/13) | **app**: read the docedit settings and define the host | S3, S5 | M |  |
| S10 | [#14](https://github.com/Zaba505/atomic-doc-editor-poc/issues/14) | **bootstrap**: clone or verify the working copy at startup | S3, S5, S9 | L |  |
| S11 | [#15](https://github.com/Zaba505/atomic-doc-editor-poc/issues/15) | **editor**: serialise working-copy access and open and save files | S5, S7 | L |  |
| S12 | [#16](https://github.com/Zaba505/atomic-doc-editor-poc/issues/16) | **editor**: summarise views, identity, push state and unrecorded changes | S11 | M |  |
| S13 | [#17](https://github.com/Zaba505/atomic-doc-editor-poc/issues/17) | **editor**: record the selected files behind the record gates | S12 | M |  |
| S14 | [#18](https://github.com/Zaba505/atomic-doc-editor-poc/issues/18) | **editor**: switch and create views behind the switch gate | S12 | M |  |
| S15 | [#19](https://github.com/Zaba505/atomic-doc-editor-poc/issues/19) | **editor**: plan and push the current view and track push baselines | S12 | M |  |
| S16 | [#20](https://github.com/Zaba505/atomic-doc-editor-poc/issues/20) | **web**: serve the page shell, file tree, static assets and error page | S9, S11 | L |  |
| S17 | [#21](https://github.com/Zaba505/atomic-doc-editor-poc/issues/21) | **web**: guard every request with host, session, origin, size and header checks | S16 | M |  |
| S18 | [#22](https://github.com/Zaba505/atomic-doc-editor-poc/issues/22) | **web**: open and save files in the editor panel | S11, S17 | M |  |
| S19 | [#23](https://github.com/Zaba505/atomic-doc-editor-poc/issues/23) | **web**: list unrecorded changes and record them | S13, S18 | M |  |
| S20 | [#24](https://github.com/Zaba505/atomic-doc-editor-poc/issues/24) | **web**: show, switch and create views in the viewbar | S14, S18, S19 | L |  |
| S21 | [#25](https://github.com/Zaba505/atomic-doc-editor-poc/issues/25) | **web**: confirm a push and show its result | S15, S20 | M |  |
| S22 | [#26](https://github.com/Zaba505/atomic-doc-editor-poc/issues/26) | **repo**: capture atomic 0.22.1 golden samples | S5 | L | **Requires the atomic CLI** (0.22.1, offline) |
| S23 | [#27](https://github.com/Zaba505/atomic-doc-editor-poc/issues/27) | **repo**: classify atomic failures into typed errors | S4, S22 | M |  |
| S24 | [#28](https://github.com/Zaba505/atomic-doc-editor-poc/issues/28) | **repo**: read status, views, identities, remotes and the version | S4, S23 | L |  |
| S25 | [#29](https://github.com/Zaba505/atomic-doc-editor-poc/issues/29) | **repo**: record changes and create and switch views | S24 | M |  |
| S26 | [#30](https://github.com/Zaba505/atomic-doc-editor-poc/issues/30) | **repo**: clone, push and list remote views | S24 | M |  |
| S27 | [#31](https://github.com/Zaba505/atomic-doc-editor-poc/issues/31) | **app**: wire the service together and start it from main | S3, S4, S7, S8, S9, S10, S19, S21, S25, S26 | L |  |
| S28 | [#32](https://github.com/Zaba505/atomic-doc-editor-poc/issues/32) | **app**: serve the wired editor over tls end to end | S27 | M |  |
| S29 | [#33](https://github.com/Zaba505/atomic-doc-editor-poc/issues/33) | **docs**: explain how to run the editor in the readme | S28 | S |  |
| S30 | [#34](https://github.com/Zaba505/atomic-doc-editor-poc/issues/34) | **repo**: exercise the operations against the real atomic cli | S2, S3, S7, S25, S26 | M | **Requires the atomic CLI** (0.22.1, offline) |
| S31 | [#35](https://github.com/Zaba505/atomic-doc-editor-poc/issues/35) | **acceptance**: check the editor against a real atomic.storage project | S29, S30 | M | `manual`: the owner runs it; the agent never does |
| S32 | [#36](https://github.com/Zaba505/atomic-doc-editor-poc/issues/36) | **repo**: replace synthetic goldens with sanitised remote samples | S31 | M |  |

---

## 11. Risks and resolved questions

| # | Risk | Recommendation |
|---|---|---|
| R1 | Clone, push and `view list --remote` were not run against atomic.storage while this design was prepared: every remote experiment used local stubs on 127.0.0.1 [cli]. Unconfirmed: the success outputs, whether draft views and their parent chain are accepted, server-side view-name rules, 404 masking for public projects, and how a 409 race behaves. | They are marked UNVERIFIED. The design relies on exit codes and on text matched against stderr's last `✗` line, so a wrong guess about output degrades the display, not correctness. The manual checklist (S31) confirms them, and S32 replaces the synthetic goldens. |
| R2 | The project URL shape: a copied URL may not be the `/workspaces/<w>/projects/<p>/code` endpoint. | Accept both the bare and the `/code` forms, and show the expected shape in the error. The manual checklist (S31, step 2) confirms it, for example from `atomic remote --verbose` in any existing clone. |
| R3 | Push sends the **whole parent chain**, e.g. unpushed local `dev` changes along with `feature` [cli][sem]. | The confirmation shows the chain, the scopes and each view's P before every push. No `--force`. |
| R4 | CLI bugs the editor works around: emptying a one-line file records a FileDel; a scoped record un-stages other adds; a switch overwrites colliding untracked files; `log -n` truncates before `--path`; `add` of an absolute path panics. Two more: an unknown `--identity` on `record`, and a lock on `log`/`record`, report "Internal error … appears to be a bug" (exit 128) [lab]. | Each is handled: D9; the warning and no `add`; D4; no `-n` with `--path`; no `add` at all; classification by substring. Reporting them upstream to atomicdotdev/atomic is the user's call, and nothing here depends on it. |
| R5 | Coupling to 0.22.1's messages and argv rules. | All of it lives in `atomiccli.Client` (argv) and `repo` (section 3.8), pinned by goldens, with `schema_version` guards and a version banner. A new atomic version means re-capturing the goldens and running interop. |
| R6 | Agent hooks or a terminal using the same working copy can switch views, record or push behind the editor's back [sem]. | The view check on every mutation, the base check on every save, `--from-view` on push, and no caching of state. P can be stale after an outside push. The README recommends a dedicated working copy. |
| R7 | The DB lock may be held for the whole network phase of a push (not measured) [cli]. | The semaphore already serialises everything, and the UI says "busy: pushing". |
| R8 | The switch gate is stricter than the CLI: any untracked file blocks it (D4). | Accepted for the PoC, because it prevents silent data loss. A later refinement could block only untracked paths for which `log --view=<target> --all --path=<p>` is non-empty. |
| R9 | Ignored files look clean in the tree (section 4.3). | Accepted. They open read-only after the tracked check. |
| R10 | P(V) is local and per run (D20). It is `Unknown` after a restart, and it can't see pushes made elsewhere or changes others pushed. | Accepted by the user (Q4 below). A network check can be added later. |
| R11 | Linux and macOS only (`os.Root` semantics, path rules, signals). | Say so in the README. |
| R12 | If the editor itself is SIGKILLed mid-clone, D15's cleanup can't run. A clone killed after its remote is written can pass verification while incomplete (for example, indexes not built). | Rare for a single user. Step 5 catches early kills. The `needs_reindex` banner shows some late ones. The README says to delete the directory after a killed first start. |
| R13 | The session token appears in the browser's history as `?token=…` until the 303 strips it, and anyone who can read the terminal can use it. | Accepted. The token is per run, `Referrer-Policy: no-referrer` stops leaks, and the terminal belongs to the same user. |

**Resolved questions.** The design left four questions open, and the user decided each one. The
decisions are applied throughout this document; none is open any more.

| # | Question | Decision |
|---|---|---|
| Q1 | **TLS.** humus `httpserver` serves only HTTPS [humus][host], so the editor needs a certificate. The options were a certificate file the user makes once, a small plain-HTTP `humus.Service`, or a certificate generated in memory at startup. | **A self-signed certificate generated in memory at every startup** (D12; sections 2.3, 6 and 8.1). There is no certificate setting and nothing to install. The key is ECDSA P-256; the serial number comes from `Host.Random` and the validity window from `Host.Now`. The browser warns once per run; the startup line and the README explain why, and the startup line prints the fingerprint to compare. It keeps `httpserver`, `httpservertest`, otelhttp, panic recording, and the `Secure`, `__Host-` session cookie. |
| Q2 | **Identity.** Without `--identity`, record uses the default identity while push may authenticate as a `[servers.*]` profile's `agent_identity` [sem]. | **The recommendation is adopted (D6).** One effective identity, `DOCEDIT_IDENTITY` or else the default, is passed as `--identity=<name>` to both record and push, so the signer is the pusher. |
| Q3 | **Session token (D19).** The user must open the link printed in the terminal at each start. | **Kept (D19).** It is the only control against other local accounts and non-browser clients, and it costs one click per start. |
| Q4 | **Remote state.** A network check of the remote (`view list --remote`) would let P(V) see pushes made elsewhere and changes others pushed. | **The recommendation is adopted (D20).** This proof of concept has no network remote check, and P(V) stays local and per run. If one is wanted later, add it after the manual checklist (S31, step 1) confirms the `view list --remote` output on atomic.storage, as a `POST /remote/check`, never a GET. |
