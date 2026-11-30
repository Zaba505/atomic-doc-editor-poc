#!/usr/bin/env bash
# capture-golden.sh records what atomic 0.22.1 prints, as the golden samples
# that internal/repo's tests run against.
#
# What it does: it runs the real atomic CLI offline, in a throwaway sandbox,
# through every case listed in internal/repo/testdata/v0.22.1/README.md, and
# keeps each run's stdout, stderr, exit code and argv.
#
# What it needs: atomic 0.22.1 on PATH, and python3. Nothing else is read from
# the machine: every atomic call runs under `env -i` with HOME and
# ATOMIC_CONFIG_DIR inside one `mktemp -d` sandbox and stdin from /dev/null,
# and the invoking user's ~/.atomic is never read or written. The only network
# it touches is 127.0.0.1: a closed port, and a plain-HTTP stub
# (scripts/golden/stub_server.py) answering a fixed status.
#
# What it writes: internal/repo/testdata/v0.22.1/<name>.stdout and
# <name>.stderr for every captured sample, and exit-codes.json, the index of
# every sample, captured and synthetic. Before writing, the sandbox root is
# replaced by the literal /tmp/golden, and it aborts, writing nothing, if any
# output still holds the invoking user's $HOME, $USER or hostname. It never
# touches synthetic/ or README.md, which are written by hand.
#
# Unless `atomic --version` prints `atomic 0.22.1`, it exits non-zero and
# writes nothing.
#
# `go test` never runs this script. Run it by hand from anywhere:
#
#     scripts/capture-golden.sh
set -euo pipefail

want_version='atomic 0.22.1'

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
repo_root=$(cd "$script_dir/.." && pwd -P)
dest="$repo_root/internal/repo/testdata/v0.22.1"

die() {
	printf 'capture-golden: %s\n' "$*" >&2
	exit 1
}

command -v python3 >/dev/null 2>&1 || die "python3 not found on PATH"
atomic_found=$(command -v atomic) || die "atomic not found on PATH; install atomic 0.22.1"
atomic_dir=$(cd "$(dirname "$atomic_found")" && pwd -P)
atomic_bin="$atomic_dir/$(basename "$atomic_found")"

# --- sandbox and cleanup ----------------------------------------------------

sandbox=''
sandbox_logical=''
helper_pids=()

cleanup() {
	local pid
	for pid in ${helper_pids[@]+"${helper_pids[@]}"}; do
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	done
	cd /
	if [ -n "$sandbox" ] && [ -d "$sandbox" ]; then
		rm -rf -- "$sandbox"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

sandbox_logical=$(mktemp -d "${TMPDIR:-/tmp}/golden.XXXXXX")
sandbox=$(cd "$sandbox_logical" && pwd -P)

home="$sandbox/home"
config="$sandbox/config"
config_none="$sandbox/config-none"
out="$sandbox/out"
run="$sandbox/run"
work="$sandbox/work"
clones="$sandbox/clones"
mkdir -p "$home" "$config" "$config_none" "$out/.exit" "$out/.args" "$run" "$work" "$clones"

# The panic sample aborts atomic; keep it from leaving a core file behind.
ulimit -c 0

# --- running atomic -----------------------------------------------------------

# Every atomic call goes through run_atomic: env -i, stdin from /dev/null, and
# only the variables below. lock_wait and config_dir change per sample.
#
# run_atomic execs, so call it in a subshell: `( run_atomic … )`. That keeps
# the shell's own report of a child killed by a signal (the panic sample) out of
# the captured stderr.
lock_wait=10000
config_dir="$config"

run_atomic() {
	exec env -i \
		HOME="$home" \
		ATOMIC_CONFIG_DIR="$config_dir" \
		PATH="$atomic_dir:/usr/bin:/bin" \
		ATOMIC_LOG=off \
		ATOMIC_NONINTERACTIVE=1 \
		NO_COLOR=1 \
		ATOMIC_SERVICE=local \
		TERM=dumb \
		ATOMIC_DB_LOCK_WAIT_MS="$lock_wait" \
		"$atomic_bin" --no-color "$@" </dev/null
}

# setup runs a command that is not a sample and must succeed.
setup() {
	local status=0
	(run_atomic "$@") >"$run/setup.out" 2>&1 || status=$?
	if [ "$status" -ne 0 ]; then
		cat "$run/setup.out" >&2
		die "setup step exited $status: atomic --no-color $1 ${2:-}"
	fi
}

# sample <name> <args…> runs `atomic --no-color <args…>` in the current
# directory and keeps its stdout, stderr, exit code and argv.
sample() {
	local name=$1
	shift
	local status=0
	(run_atomic "$@") >"$out/$name.stdout" 2>"$out/$name.stderr" || status=$?
	printf '%s\n' "$status" >"$out/.exit/$name"
	printf '%s\0' --no-color "$@" >"$out/.args/$name"
	printf '  %-30s exit %s\n' "$name" "$status" >&2
}

# require_clean fails unless the working copy in the current directory is clean.
require_clean() {
	(run_atomic status --json) >"$run/status.json" 2>&1 || die "status failed in $PWD"
	python3 -I -c 'import json, sys; sys.exit(0 if json.load(open(sys.argv[1]))["clean"] else 1)' \
		"$run/status.json" || die "working copy in $PWD is not clean: $(cat "$run/status.json")"
}

# require_sample <name> <python expression> fails unless the expression, with
# d bound to sample <name>'s stdout decoded as JSON, is true.
require_sample() {
	python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
sys.exit(0 if eval(sys.argv[2], {"d": d}) else 1)
' "$out/$1.stdout" "$2" || die "sample $1 does not hold what it is for: $2"
}

# require_codes <name> <code…> fails unless sample <name>'s status entries
# hold every code given.
require_codes() {
	local name=$1
	shift
	python3 -I -c '
import json, sys
doc = json.load(open(sys.argv[1]))
codes = {e["code"] for e in doc["entries"]}
missing = [c for c in sys.argv[2:] if c not in codes]
sys.exit("missing status codes %s, got %s" % (missing, sorted(codes)) if missing else 0)
' "$out/$name.stdout" "$@" || die "sample $name does not hold the status codes it needs"
}

# --- helpers on 127.0.0.1 -----------------------------------------------------

# wait_for <file> waits up to ten seconds for a helper's ready file.
wait_for() {
	local i
	for i in $(seq 100); do
		[ -s "$1" ] && return 0
		sleep 0.1
	done
	die "helper never wrote $1"
}

# start_stub <status> starts stub_server.py and sets stub_pid and stub_port.
start_stub() {
	rm -f "$run/stub.port"
	python3 -I "$script_dir/golden/stub_server.py" "$1" "$run/stub.port" &
	stub_pid=$!
	helper_pids+=("$stub_pid")
	wait_for "$run/stub.port"
	stub_port=$(cat "$run/stub.port")
	[[ $stub_port =~ ^[0-9]+$ ]] || die "stub server wrote '$stub_port', not a port"
}

# start_lock <file> starts hold_lock.py on <file> and sets lock_pid.
start_lock() {
	rm -f "$run/lock.ready"
	python3 -I "$script_dir/golden/hold_lock.py" "$1" "$run/lock.ready" &
	lock_pid=$!
	helper_pids+=("$lock_pid")
	wait_for "$run/lock.ready"
}

# stop_helper <pid> stops a helper and drops it from helper_pids, so the exit
# trap never signals a PID that has since been reused.
stop_helper() {
	local pid kept=()
	kill "$1" 2>/dev/null || true
	wait "$1" 2>/dev/null || true
	for pid in ${helper_pids[@]+"${helper_pids[@]}"}; do
		[ "$pid" = "$1" ] || kept+=("$pid")
	done
	helper_pids=(${kept[@]+"${kept[@]}"})
}

# require_closed <port> fails unless connecting to 127.0.0.1:<port> is
# refused. Anything else, a connection or a probe that cannot tell, stops the
# capture.
require_closed() {
	local status=0
	[[ $1 =~ ^[0-9]+$ ]] || die "'$1' is not a port"
	python3 -I -c '
import socket, sys
s = socket.socket()
s.settimeout(2)
try:
    s.connect(("127.0.0.1", int(sys.argv[1])))
except ConnectionRefusedError:
    sys.exit(1)
except OSError as e:
    print("probe of port %s failed: %s" % (sys.argv[1], e), file=sys.stderr)
    sys.exit(2)
sys.exit(0)
' "$1" || status=$?
	case $status in
	1) return 0 ;;
	0) die "port $1 accepts connections; it cannot stand in for a closed port" ;;
	*) die "could not tell whether port $1 is closed" ;;
	esac
}

# closed_port sets port to a 127.0.0.1 port that nothing accepts connections on.
closed_port() {
	port=$(python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()') ||
		die "could not pick a port"
	require_closed "$port"
}

project_url() {
	printf 'http://127.0.0.1:%s/workspaces/w/projects/p/code\n' "$1"
}

push_args() {
	printf '%s\n' push --from-view=dev --to-view=dev --timeout=5 "--identity=$1"
}

# --- version: checked before anything else ----------------------------------

echo "capture-golden: capturing atomic samples in a sandbox" >&2
cd "$home"
sample version --version
version_out=$(cat "$out/version.stdout")
if [ "$(cat "$out/.exit/version")" != 0 ] || [ "$version_out" != "$want_version" ]; then
	die "atomic --version printed '$version_out', want '$want_version'; nothing written"
fi

# --- identities ---------------------------------------------------------------

setup identity new --email=golden@example.invalid --set-default -- golden

config_dir="$config_none"
sample identity-whoami-none identity whoami --format=json
config_dir="$config"

sample identity-whoami identity whoami --format=json
sample identity-show identity show --format=json -- golden
sample identity-show-missing identity show --format=json -- nosuch

# --- no repository ----------------------------------------------------------

mkdir "$work/norepo"
dir="$work/norepo"
while :; do
	[ -e "$dir/.atomic" ] && die "$dir/.atomic exists above the sandbox; status-not-repository needs no repository above it"
	[ "$dir" = / ] && break
	dir=$(dirname "$dir")
done
cd "$work/norepo"
sample status-not-repository status --json

# --- the main working copy --------------------------------------------------

mkdir "$work/main"
cd "$work/main"
setup init --no-vault
printf 'alpha\n' >a.txt
printf 'bravo\n' >b.txt
setup add -- a.txt b.txt

record_message=$'golden sample\n[dev 1/AAAAAAAAAAAA] not a header'
sample record record --identity=golden "--message=$record_message" -- a.txt b.txt
prefix=$(sed -n '1s/^\[[^]]* [0-9][0-9]*\/\([A-Z2-7][A-Z2-7]*\)\] .*$/\1/p' "$out/record.stdout")
[ -n "$prefix" ] || die "record printed no header on its first line"
sample change change --format=json -- "$prefix"

sample status-clean status --json
sample record-nothing record --identity=golden --message=x -- a.txt
sample log-tracked log --format=json --all --path=a.txt
require_sample log-tracked 'len(d) > 0'
printf 'charlie\n' >c.txt
sample log-untracked log --format=json --all --path=c.txt
require_sample log-untracked 'd == []'
rm c.txt

# a.txt is modified, so a missing identity is the only thing record can refuse.
printf 'alpha, edited\n' >a.txt
sample record-identity-missing record --identity=nosuch --message=x -- a.txt
printf 'alpha\n' >a.txt
require_clean

sample log-view-not-found log --format=json --view=nosuch
sample view-switch-not-found view switch -- nosuch

setup view create --from=dev -- feature
setup view switch -- feature
sample view-list view list --json
require_sample view-list '(
	d["current_view"] == "feature"
	and {(v["name"], v["scope"], v["current"]) for v in d["views"]} == {("dev", "shared", False), ("feature", "draft", True)}
)'
sample view-create-exists view create --from=dev -- feature
sample view-create-too-long view create --from=dev -- "$(printf 'a%.0s' $(seq 101))"
sample view-create-invalid view create --from=dev -- a/b
sample parse-unknown-arg view create --bogus --from=dev -- x

printf 'alpha, edited\n' >a.txt
sample view-switch-unrecorded view switch -- dev
printf 'alpha\n' >a.txt
require_clean

printf 'outside\n' >"$sandbox/outside.txt"
sample add-panic add -- "$sandbox/outside.txt"

# --- a held lock ------------------------------------------------------------

start_lock "$work/main/.atomic/atomic.redb"
lock_wait=500
sample status-locked status --json
sample log-locked log --format=json --all --path=a.txt
lock_wait=10000
stop_helper "$lock_pid"

# --- a moved copy -------------------------------------------------------------

cp -a "$work/main" "$work/moved"
cd "$work/moved"
sample status-moved status --json
sample log-moved log --format=json --all --path=a.txt

# --- a dirty working copy ---------------------------------------------------

mkdir "$work/dirty"
cd "$work/dirty"
setup init --no-vault
printf 'alpha\n' >a.txt
printf 'bravo\n' >b.txt
setup add -- a.txt b.txt
setup record --identity=golden --message=base -- a.txt b.txt
printf 'alpha, edited\n' >a.txt
printf 'delta\n' >d.txt
setup add -- d.txt
printf 'untracked\n' >u.txt
rm b.txt
sample status-dirty status --json
require_codes status-dirty M A '?' D

# --- a conflicted working copy ----------------------------------------------

# Another view's change that edits the same line, inserted into dev.
mkdir "$work/conflict"
cd "$work/conflict"
setup init --no-vault
printf 'one\ntwo\n' >a.txt
setup add -- a.txt
setup record --identity=golden --message=base -- a.txt
setup view create --from=dev -- other
setup view switch -- other
printf 'one, from other\ntwo\n' >a.txt
setup record --identity=golden --message=other -- a.txt
other_hash=$( (run_atomic log --format=json --view=other) | python3 -I -c 'import json, sys; print(json.load(sys.stdin)[0]["hash"])')
setup view switch -- dev
printf 'one, from dev\ntwo\n' >a.txt
setup record --identity=golden --message=dev -- a.txt
setup insert change -- "$other_hash"
sample status-conflicted status --json
require_sample status-conflicted 'any(e["code"] == "C" and e["details"] for e in d["entries"])'
sample record-conflict-markers record --identity=golden --message=x -- a.txt

# --- remotes ----------------------------------------------------------------

# remote add makes no connection, so these URLs are never contacted.
mkdir "$work/remotes"
cd "$work/remotes"
setup init --no-vault
sample remote-v-none remote --verbose
sample push-no-origin $(push_args golden) -- origin
setup remote add --default -- origin https://tenant.atomic.storage/workspaces/w/projects/p/code
setup remote add -- mirror https://bob:secret@Tenant.Atomic.Storage/workspaces/w/projects/p
sample remote-v remote --verbose
grep -q $'^origin\thttps://tenant.atomic.storage/workspaces/w/projects/p/code (default)$' "$out/remote-v.stdout" ||
	die "remote-v does not mark origin as the default"
grep -q $'^mirror\t' "$out/remote-v.stdout" || die "remote-v does not list mirror"

# --- a closed port ----------------------------------------------------------

closed_port
closed_url=$(project_url "$port")
cd "$work/main"
setup remote add --default -- origin "$closed_url"
require_closed "$port"
sample push-closed-port $(push_args golden) -- origin
require_closed "$port"
sample push-bad-identity $(push_args nosuch) -- origin
require_closed "$port"
sample view-list-remote-closed-port view list --remote=origin --json
cd "$clones"
require_closed "$port"
sample clone-closed-port clone --view=dev --timeout=5 -- "$closed_url" "$clones/closed-port"
cd "$work"
require_closed "$port"
sample clone-target-exists clone --view=dev --timeout=5 -- "$closed_url" "$work/main"

# --- a stub answering one status ------------------------------------------

for status in 401 404 409 413; do
	start_stub "$status"
	stub_url=$(project_url "$stub_port")
	cd "$work/main"
	setup remote remove -- origin
	setup remote add --default -- origin "$stub_url"
	sample "push-http-$status" $(push_args golden) -- origin
	if [ "$status" = 404 ]; then
		sample view-list-remote-http-404 view list --remote=origin --json
	fi
	if [ "$status" = 401 ] || [ "$status" = 404 ]; then
		cd "$clones"
		sample "clone-http-$status" clone --view=dev --timeout=5 -- "$stub_url" "$clones/http-$status"
	fi
	stop_helper "$stub_pid"
done

# --- sanitise, check and write ----------------------------------------------

user_name=${USER:-$(id -un)}
host_name=$(hostname 2>/dev/null || uname -n)

python3 -I - "$out" "$dest" "$sandbox" "$sandbox_logical" "$HOME" "$user_name" "$host_name" "${want_version#atomic }" <<'PY'
import json
import os
import sys

out, dest, sandbox, sandbox_logical, home, user, host, version = sys.argv[1:9]
placeholder = b"/tmp/golden"
roots = sorted({sandbox.encode(), sandbox_logical.encode()}, key=len, reverse=True)

def sanitise(data):
    for root in roots:
        data = data.replace(root, placeholder)
    return data

forbidden = []
if home and home != "/":
    forbidden.append(("$HOME", home.encode()))
if len(user) >= 3:
    forbidden.append(("$USER", user.encode()))
if host:
    forbidden.append(("hostname", host.encode()))
forbidden += [("sandbox", r) for r in roots]

samples = {}
leaks = []
for name in sorted(os.listdir(os.path.join(out, ".exit"))):
    with open(os.path.join(out, ".exit", name), encoding="ascii") as f:
        exit_code = int(f.read())
    with open(os.path.join(out, ".args", name), "rb") as f:
        args = [sanitise(a) for a in f.read().split(b"\0")[:-1]]
    files = {}
    for ext in ("stdout", "stderr"):
        with open(os.path.join(out, name + "." + ext), "rb") as f:
            files[ext] = sanitise(f.read())
    for label, value in forbidden:
        for where, data in [("stdout", files["stdout"]), ("stderr", files["stderr"])] + [("args", a) for a in args]:
            if value in data:
                leaks.append("%s %s holds %s" % (name, where, label))
    samples[name] = (exit_code, [a.decode("utf-8") for a in args], files)

if leaks:
    sys.exit("capture-golden: refusing to write; outputs hold host details:\n  " + "\n  ".join(sorted(set(leaks))))

# Synthetic samples are written by hand under synthetic/. Their args are the
# argv the editor would send.
synthetic_url = "http://127.0.0.1:41234/workspaces/w/projects/p/code"

def push(view):
    return ["--no-color", "push", "--from-view=" + view, "--to-view=" + view,
            "--timeout=60", "--identity=golden", "--", "origin"]

synthetic = {
    "push-success": (0, push("feature")),
    "push-up-to-date": (0, push("feature")),
    "push-diverged": (3, push("dev")),
    "push-identity-mismatch": (3, push("feature")),
    "push-missing-patch": (3, push("feature")),
    "push-verify-failed": (4, push("feature")),
    "clone-success": (0, ["--no-color", "clone", "--view=dev", "--timeout=60", "--",
                          synthetic_url, "/tmp/golden/clones/success"]),
}
for name in synthetic:
    for ext in ("stdout", "stderr"):
        path = os.path.join(dest, "synthetic", name + "." + ext)
        if not os.path.isfile(path):
            sys.exit("capture-golden: %s is missing; synthetic samples are written by hand" % path)

os.makedirs(dest, exist_ok=True)
for entry in os.listdir(dest):
    if entry.endswith(".stdout") or entry.endswith(".stderr"):
        os.remove(os.path.join(dest, entry))

index = {"atomic": version, "samples": {}}
for name, (exit_code, args, files) in samples.items():
    for ext, data in files.items():
        with open(os.path.join(dest, name + "." + ext), "wb") as f:
            f.write(data)
    index["samples"][name] = {"exit": exit_code, "args": args, "synthetic": False}
for name, (exit_code, args) in synthetic.items():
    index["samples"]["synthetic/" + name] = {"exit": exit_code, "args": args, "synthetic": True}

with open(os.path.join(dest, "exit-codes.json"), "w", encoding="utf-8") as f:
    json.dump(index, f, indent=2, sort_keys=True, ensure_ascii=False)
    f.write("\n")
print("capture-golden: wrote %d captured samples to %s" % (len(samples), dest), file=sys.stderr)
PY
