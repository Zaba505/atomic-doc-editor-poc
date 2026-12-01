# atomic-doc-editor-poc

A proof of concept for a browser-based, plain-text editor that works directly on
one [Atomic](https://atomic.storage) project. You run it on your own machine. It
clones your atomic.storage project into a local working copy, or reuses one it
cloned before, and serves an editor for that copy's files over HTTPS on a
loopback address. It drives the `atomic` CLI you already have installed, and it
signs and pushes with your existing Atomic identity.

Recording a change never pushes it. Push is a separate button, and nothing
leaves your machine until you click it.

**What it does:**

- plain-text editing, with no syntax highlighting;
- opening existing files in the project;
- recording a change by hand;
- selecting a view, and creating a view, by hand;
- pushing by hand.

**What it doesn't do:**

- no highlighting;
- no multi-user editing;
- no autosave or automatic recording;
- no automatic view selection;
- no creating, renaming or deleting files;
- no pull or merge;
- no binary files;
- no network check of the remote's state.

The design is in [docs/design.md](docs/design.md). Contributors should read
[CLAUDE.md](CLAUDE.md) for the repository's standards.

## Requirements

- **Linux or macOS.** Windows isn't supported.
- **Go**, the version named in [`go.mod`](go.mod).
- **The atomic CLI 0.22.x**, either on your `PATH` or at the absolute path in
  `DOCEDIT_ATOMIC`. Check it with:

  ```sh
  atomic --version
  ```

  The editor is tested with 0.22.x. Any other version still starts, with a
  warning on stderr and on the page.
- **An Atomic identity.** If you don't have one yet, make one and register it:

  ```sh
  atomic identity new <name> --email <email> --set-default
  atomic identity register https://atomic.storage
  ```

  Without an identity the editor still runs and you can open and save files,
  but recording and pushing are disabled. It says so on stderr and in a banner:

  > No Atomic identity: recording and pushing are disabled. Create one with
  > `atomic identity new <name> --email <email> --set-default` and register it
  > with `atomic identity register https://atomic.storage`.

## Running

From a checkout of this repository:

```sh
DOCEDIT_PROJECT_URL='https://<tenant>.atomic.storage/workspaces/<workspace>/projects/<project>' \
DOCEDIT_WORKDIR="$HOME/atomic/<project>" \
go run ./cmd/atomic-doc-editor
```

Or build a binary once and run that:

```sh
go build -o atomic-doc-editor ./cmd/atomic-doc-editor
DOCEDIT_PROJECT_URL='https://<tenant>.atomic.storage/workspaces/<workspace>/projects/<project>' \
DOCEDIT_WORKDIR="$HOME/atomic/<project>" \
./atomic-doc-editor
```

Press **Ctrl-C** to stop the editor.

**The project URL.** `DOCEDIT_PROJECT_URL` must have exactly this shape:

```
https://<tenant>.atomic.storage/workspaces/<workspace>/projects/<project>[/code]
```

- The scheme must be `https`.
- The path is `/workspaces/<workspace>/projects/<project>`, either bare or with
  a final `/code`. Both name the same project. The editor shows it with `/code`.
- No userinfo (`<name>@` before the host), no query (`?`), no fragment (`#`), no
  `%` and no trailing slash.

**The working directory.** `DOCEDIT_WORKDIR` is where the working copy lives.
It must be outside every Git checkout, this repository included, so use an
absolute path such as `$HOME/atomic/<project>`. A relative path is taken from
the directory you start the editor in, which with `go run` is this checkout.

- **First start.** When the directory doesn't exist, or is empty, the editor
  clones the project into it, on the view `DOCEDIT_VIEW` (`dev` unless you set
  it). Missing parent directories are created. The directory can't be inside a
  Git checkout. If the clone fails, times out or you press Ctrl-C, the editor
  removes the partial clone. If the remote has no such view, it lists the views
  it has and stops.
- **Later starts.** The editor checks that the directory is an Atomic working
  copy of exactly that project, rooted at the directory itself, with a remote
  named `origin` that points at the project. It then opens whichever view the
  working copy is on; `DOCEDIT_VIEW` is used only when cloning. A directory
  that isn't empty and fails these checks is never changed or removed. The
  editor stops and says why; when a setting is at fault, such as a directory
  that isn't a working copy or is a clone of another project, the line names
  `DOCEDIT_WORKDIR` or `DOCEDIT_PROJECT_URL` and the exit status is 78.

## The startup lines

Once the working copy is ready and the editor is listening, it prints two lines
to stderr:

```
atomic-doc-editor: open https://127.0.0.1:8443/?token=<token>  (project https://<tenant>.atomic.storage/workspaces/<workspace>/projects/<project>/code, view <view>)
atomic-doc-editor: the certificate is self-signed and new each run, so your browser warns once; check that it shows SHA-256 <AB:CD:...:EF>, then proceed
```

- **Open the printed link** in your browser. It carries a session token, which
  the editor swaps for a cookie and then drops from the address bar.
- **The token is new each run.** The cookie is named after the port,
  `__Host-docedit-<port>`, so two editors on different ports don't overwrite
  each other's sessions.
- **After a restart, an old tab shows a 403 page** telling you to "open the link
  printed in the terminal where atomic-doc-editor is running". Open the new
  link.

The editor prints the link only once it holds the port. If something else is
listening there, the editor exits instead.

## The certificate

There is nothing to install or configure. On every run the editor makes a new
self-signed certificate in memory, for `localhost` and `127.0.0.1` (plus the
listen address, when it is another loopback IP such as `::1`). It is never
written to disk.

So your browser warns about the certificate **once per run**. That warning on
its own can't tell the editor apart from any other program on that port, so
check it before you proceed:

1. Open the browser's certificate viewer from the warning page.
2. Compare the certificate's SHA-256 fingerprint with the one on the second
   startup line. Browsers write it differently, with colons, spaces or none, in
   upper or lower case; only the hex digits have to match.
3. If they match, proceed.

The editor never sends HSTS (`Strict-Transport-Security`), so the browser lets
you proceed past the warning again on every run.

The editor listens only on loopback addresses: `DOCEDIT_ADDR` must be
`localhost` or a loopback IP. Nothing outside your machine can reach it.

## Settings

Every setting is an environment variable. Problems with the values are all
reported at once, one `atomic-doc-editor: config <NAME>: ...` line each, and
the editor exits with status 78. Checks that need atomic or the working copy
come later and stop startup one at a time, with the same kind of line: a
`DOCEDIT_IDENTITY` naming a missing identity, or a `DOCEDIT_WORKDIR` that isn't
a clone of the project.

| Variable | Default | Allowed values |
|---|---|---|
| `DOCEDIT_PROJECT_URL` | required | an atomic.storage project URL, as in [Running](#running) |
| `DOCEDIT_WORKDIR` | required | a non-empty path; a relative one is taken from the current directory |
| `DOCEDIT_VIEW` | `dev` | 1 to 100 characters from `A-Z`, `a-z`, `0-9`, `.`, `_` and `-`, starting with a letter or digit. Used only when cloning |
| `DOCEDIT_ATOMIC` | `atomic`, found on `PATH` | an absolute path to a file that exists |
| `DOCEDIT_IDENTITY` | the default identity | an identity name: non-empty, not starting with `-`, no control characters. It must exist, see [Identity](#identity) |
| `DOCEDIT_ADDR` | `127.0.0.1:8443` | `host:port`, where the host is `localhost` or a loopback IP; an IPv6 host goes in brackets, as in `[::1]:8443`. Port 0 is refused |
| `DOCEDIT_MAX_FILE_BYTES` | `1048576` (1 MiB) | from `1024` (1 KiB) to `10485760` (10 MiB). A larger file opens read-only, with no text |
| `DOCEDIT_CLI_TIMEOUT` | `60s` | a Go duration, greater than 0 |
| `DOCEDIT_PUSH_TIMEOUT` | `5m` | a Go duration, greater than 0 |
| `DOCEDIT_CLONE_TIMEOUT` | `15m` | a Go duration, greater than 0 |
| `DOCEDIT_REQUEST_TIMEOUT` | `60s` | a Go duration that is a whole number of seconds, at least `1s`: `90s` or `2m`, not `1500ms` or `60`. Passed to atomic as its network request timeout |
| `DOCEDIT_READ_HEADER_TIMEOUT` | `2s` | a Go duration, not negative |
| `DOCEDIT_READ_TIMEOUT` | `30s` | a Go duration, not negative |
| `DOCEDIT_WRITE_TIMEOUT` | the push timeout plus `1m` | a Go duration, longer than `DOCEDIT_PUSH_TIMEOUT` |
| `DOCEDIT_IDLE_TIMEOUT` | `120s` | a Go duration, not negative |
| `DOCEDIT_MAX_HEADER_BYTES` | `1048576` (1 MiB) | greater than 0 |

A Go duration is a number with a unit, such as `90s`, `5m` or `1h30m`. For the
read, read-header and idle timeouts, `0` means what it means to Go's
`http.Server`: no read timeout, and read-header and idle fall back to the read
timeout.

Three more variables matter:

- **`HOME`** is required and must be an absolute path. atomic finds your
  identity under it.
- **`HUMUS_SHUTDOWN_GRACE_PERIOD`** (default `10s`) and
  **`HUMUS_SHUTDOWN_DRAIN_DELAY`** (default: no drain) belong to
  [humus](https://github.com/z5labs/humus), the framework the editor is built
  on, and take Go durations; see humus's package documentation. With no drain,
  Ctrl-C starts shutting down at once, and the grace period is the longest that
  shutdown may take.

## Identity

The editor doesn't choose an identity or name one to atomic: records are
signed, and pushes authenticated, by atomic's own identity. On the way to the
sidecar ([docs/sidecar.md](docs/sidecar.md) §4.6) that is your default identity;
the sidecar will sign with its own, which `ATOMICD_IDENTITY` picks, and which
must be registered with atomic.storage. The page names the authors of the last
change you recorded in this run, or "the sidecar's identity" before the first.

Startup still checks `DOCEDIT_IDENTITY` until the editor runs on the sidecar:
if it names an identity that doesn't exist, startup stops with exit 78.

## Using it

- **Open and save.** Click a file in the tree to open it. Save with the Save
  button, or Ctrl+S (Cmd+S on macOS). If the file changed on disk since you
  opened it, the editor says so and lets you reload it or overwrite it.
- **Record.** The changes panel lists every changed file. Tick the files to
  record (the open file is ticked for you, once its edits are saved), write a
  message and click Record. Only the ticked files are recorded, and nothing is
  pushed.
- **Create a view.** "New view…" creates a draft view seeded with every change
  in the current view, and can switch to it straight away.
- **Switch views.** Pick a view and click Switch. A switch is refused while the
  changes panel lists any file, untracked files included, so a switch can never
  overwrite or lose your work. Record your changes first. The editor records
  tracked files only and can't delete files, so move, delete or ignore an
  untracked file from a terminal.
- **Push.** "Push…" opens a confirmation that lists what will be sent: Atomic
  pushes the whole chain of the current view, root first, so unpushed changes
  in its parent views go too. Confirm sends it to `origin`.

## Known limitations

- **Ignored files look clean** in the tree, and open read-only.
- **Push state is per run.** The editor knows what was pushed only from this
  run's clone and pushes. After a restart it is unknown, and pushes made
  elsewhere, from a terminal or by someone else, don't show.
- **Use a dedicated working copy.** A terminal or an agent hook working in the
  same directory can switch views, record or push behind the editor's back. The
  editor checks the view before each change it makes, but a dedicated copy avoids
  the surprise.
- **A first start that was killed mid-clone** (for example with `kill -9`)
  can't clean up after itself. Delete the working directory, then start again.
- **Empty files can't be recorded.** Atomic 0.22 can record emptying a file as
  deleting it, so the editor saves a zero-byte file but refuses to record it.
- **Files with mixed line endings**, or any lone carriage return, open
  read-only. Files with only LF or only CRLF line endings are kept exactly.
- **Linux and macOS only.**

## Exit codes

| Code | Meaning |
|---|---|
| 78 | A setting is wrong. The stderr line names it: `atomic-doc-editor: config <NAME>: ...` |
| 1 | Any other startup failure, such as a failed clone or a port already in use |
