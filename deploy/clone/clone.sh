#!/bin/sh
# clone.sh: the clone job's entrypoint (docs/sidecar.md §5.2, SD11).
#
# It clones the Atomic project into /workspace/$DOCEDIT_WORKCOPY when that
# working copy doesn't exist yet, and does nothing when it does: the editor
# verifies an existing working copy through the sidecar. A clone that fails,
# is interrupted, times out or finds no such view on the remote leaves nothing
# behind (docs/design.md D15).
#
# It reads, from its environment:
#
#   DOCEDIT_PROJECT_URL    the project to clone
#   DOCEDIT_VIEW           the view to clone
#   DOCEDIT_CLONE_TIMEOUT  atomic's request timeout, in seconds
#   DOCEDIT_WORKCOPY       the working copy's folder name under /workspace
#
# Nothing it prints holds the project URL's userinfo, and neither does
# anything of atomic's that it passes on.

set -eu

workspace=/workspace

fail() {
	printf 'clone: %s\n' "$*" >&2
	exit 1
}

# redact removes the userinfo from every URL in its input, and every
# occurrence of the project URL's own userinfo, or of its password alone,
# whatever surrounds it.
redact() {
	CLONE_USERINFO=$userinfo CLONE_PASSWORD=$password awk '
		function hide(line, secret,    out, i) {
			if (secret == "")
				return line
			out = ""
			while ((i = index(line, secret)) > 0) {
				out = out substr(line, 1, i - 1) "***"
				line = substr(line, i + length(secret))
			}
			return out line
		}
		{
			line = hide($0, ENVIRON["CLONE_USERINFO"])
			line = hide(line, ENVIRON["CLONE_PASSWORD"])
			while (match(line, /[A-Za-z][A-Za-z0-9+.-]*:\/\/[^\/@ \t]*@/)) {
				head = substr(line, 1, RSTART - 1)
				url = substr(line, RSTART, RLENGTH)
				line = head substr(url, 1, index(url, "://") + 2) substr(line, RSTART + RLENGTH)
			}
			print line
		}
	'
}

url=${DOCEDIT_PROJECT_URL:-}
view=${DOCEDIT_VIEW:-}
timeout=${DOCEDIT_CLONE_TIMEOUT:-}
workcopy=${DOCEDIT_WORKCOPY:-}

# The userinfo is whatever sits between the scheme's // and the last @
# before the next /. It is known before anything is printed, so that even
# the checks below can't show it.
userinfo=
password=
case $url in
*://*@*)
	rest=${url#*://}
	authority=${rest%%/*}
	case $authority in
	*@*) userinfo=${authority%@*} ;;
	esac
	case $userinfo in
	*:*) password=${userinfo#*:} ;;
	esac
	;;
esac

[ -n "$url" ] || fail "DOCEDIT_PROJECT_URL must be set"
[ -n "$view" ] || fail "DOCEDIT_VIEW must be set"
case $timeout in
'' | *[!0-9]* | 0 | 0*) fail "DOCEDIT_CLONE_TIMEOUT must be a whole number of seconds above 0, not '$timeout'" ;;
esac
case $workcopy in
'') fail "DOCEDIT_WORKCOPY must be set" ;;
*/*) fail "DOCEDIT_WORKCOPY must be a folder name, not a path: '$workcopy' contains '/'" ;;
. | ..) fail "DOCEDIT_WORKCOPY must be a folder name, not '$workcopy'" ;;
esac

path=$workspace/$workcopy

# 1. An existing working copy is the editor's to verify.
if [ -e "$path" ] || [ -L "$path" ]; then
	if [ ! -d "$path" ]; then
		echo "working copy exists; the editor verifies it"
		exit 0
	fi
	if ! entries=$(ls -A -- "$path"); then
		fail "can't read $path as user $(id -u):$(id -g); check DOCEDIT_UID, DOCEDIT_GID and the folder's owner"
	fi
	if [ -n "$entries" ]; then
		echo "working copy exists; the editor verifies it"
		exit 0
	fi
	# 2. atomic refuses to clone into an existing empty directory
	# (docs/design.md §4.1), so it goes.
	rmdir "$path"
fi

# atomic's output is streamed through redact as it arrives, by one reader per
# stream on a FIFO. A copy of stdout is kept for step 5.
tmp=$(mktemp -d)
out=$tmp/stdout
mkfifo "$tmp/stdout.fifo" "$tmp/stderr.fifo"
child=
readers=

# remove_partial removes what the clone left at the working copy's path.
# Nothing else creates that path, because step 1 has just made sure it
# didn't exist.
remove_partial() {
	rm -rf "$path"
}

# drain waits for the readers to pass on the last of atomic's output. They
# finish when atomic, the only writer, closes the FIFOs.
drain() {
	for reader in $readers; do
		wait "$reader" 2>/dev/null || :
	done
	readers=
}

# on_signal stops the clone, removes the partial working copy and exits with
# the shell's usual status for the signal. The clone runs in the background
# and the script waits for it, so that a signal sent to this script, which
# runs as PID 1, interrupts the wait at once rather than after atomic exits.
on_signal() {
	trap - HUP INT TERM
	if [ -n "$child" ]; then
		kill -TERM "$child" 2>/dev/null || :
		wait "$child" 2>/dev/null || :
	fi
	# A reader still waiting for atomic to open its FIFO would wait forever.
	for reader in $readers; do
		kill -TERM "$reader" 2>/dev/null || :
	done
	drain
	remove_partial
	rm -rf "$tmp"
	printf 'clone: stopped by SIG%s; the partial clone at %s was removed\n' "$1" "$path" >&2
	exit "$2"
}
trap 'on_signal HUP 129' HUP
trap 'on_signal INT 130' INT
trap 'on_signal TERM 143' TERM

printf 'clone: cloning view %s into %s\n' "$view" "$path"

# 3. The clone itself.
tee "$out" <"$tmp/stdout.fifo" | redact &
readers="$!"
redact <"$tmp/stderr.fifo" >&2 &
readers="$readers $!"
status=0
atomic --no-color clone --view="$view" --timeout="$timeout" -- "$url" "$path" >"$tmp/stdout.fifo" 2>"$tmp/stderr.fifo" &
child=$!
wait "$child" || status=$?
child=
drain

# 4. A failed clone, including one that timed out, leaves nothing behind.
# The traps stay until the clone is known to be good, so that a signal
# arriving now still removes it.
if [ "$status" -ne 0 ]; then
	trap - HUP INT TERM
	rm -rf "$tmp"
	remove_partial
	fail "atomic clone exited with status $status; the partial clone at $path was removed"
fi

# 5. A view the remote doesn't have: atomic made an empty repository and
# exited 0 (docs/design.md §3.7).
if grep -q 'not found on remote' "$out"; then
	trap - HUP INT TERM
	remove_partial
	printf 'clone: the remote has no view named %s; the empty repository at %s was removed\n' "$view" "$path" >&2

	# Listing a remote's views needs a repository to run in. It is a
	# throwaway one, not the working copy. What went wrong is kept, so that
	# a failed listing says why.
	mkdir "$tmp/scratch"
	if (cd "$tmp/scratch" && atomic --no-color init --no-vault >/dev/null &&
		atomic --no-color view list --remote="$url" --json) >"$tmp/views.json" 2>"$tmp/views.err" &&
		jq -r '.views[].name' <"$tmp/views.json" >"$tmp/views.names" 2>>"$tmp/views.err"; then
		echo "clone: the remote's views are:" >&2
		redact <"$tmp/views.names" | sed 's/^/  /' >&2
		echo "clone: set DOCEDIT_VIEW to one of them" >&2
	else
		echo "clone: listing the remote's views failed too:" >&2
		redact <"$tmp/views.err" | sed 's/^/  /' >&2
	fi
	rm -rf "$tmp"
	exit 1
fi

trap - HUP INT TERM
rm -rf "$tmp"
printf 'clone: cloned view %s into %s\n' "$view" "$path"
