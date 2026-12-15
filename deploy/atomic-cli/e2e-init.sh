#!/bin/sh
# e2e-init.sh: the init job of compose.e2e.yaml (docs/sidecar.md §9, SC13).
#
# Instead of a cloned project, it makes a throwaway identity and a local
# repository for the end-to-end tests, inside the two named volumes
# compose.e2e.yaml mounts: /workspace, which holds the working copy, and
# $ATOMIC_CONFIG_DIR, which holds the identity. The sidecar starts on that
# working copy already READY, so setup is skipped. It never sees the host's
# ~/.atomic or a host folder, and needs no network.
#
# Each run starts from empty volumes, so the tests always meet the same
# repository:
#
#   - an identity called e2e, the store's default;
#   - a repository at /workspace/$DOCEDIT_WORKCOPY whose one recorded change
#     holds .atomicignore (the single line "ignored.txt"), seed.txt and
#     gone.txt;
#   - ignored.txt, created after that record, so it is ignored, not untracked;
#   - the remote origin, at a closed port on the loopback address, so that a
#     push fails to connect.
#
# It reads, from its environment:
#
#   DOCEDIT_UID, DOCEDIT_GID  the user the sidecar and the tests run as
#   DOCEDIT_WORKCOPY          the working copy's folder name under /workspace
#   ATOMIC_CONFIG_DIR         where the identity is made
#
# It starts as root only to empty the volumes and give them to that user, and
# runs everything else as that user.

set -eu

workspace=/workspace
origin=https://127.0.0.1:1/workspaces/w/projects/p

fail() {
	printf 'e2e-init: %s\n' "$*" >&2
	exit 1
}

uid=${DOCEDIT_UID:-}
gid=${DOCEDIT_GID:-}
workcopy=${DOCEDIT_WORKCOPY:-}
config=${ATOMIC_CONFIG_DIR:-}

case $uid in
'' | *[!0-9]*) fail "DOCEDIT_UID must be a user ID, not '$uid'" ;;
esac
case $gid in
'' | *[!0-9]*) fail "DOCEDIT_GID must be a group ID, not '$gid'" ;;
esac
[ "$uid" -ne 0 ] || fail "DOCEDIT_UID must not be 0: the tests run as the host user, never as root"
case $workcopy in
'') fail "DOCEDIT_WORKCOPY must be set" ;;
*/*) fail "DOCEDIT_WORKCOPY must be a folder name, not a path: '$workcopy' contains '/'" ;;
. | ..) fail "DOCEDIT_WORKCOPY must be a folder name, not '$workcopy'" ;;
esac
# Both folders are emptied as root below, so each must be exactly the volume
# compose.e2e.yaml mounts.
[ "$config" = /atomic-config ] || fail "ATOMIC_CONFIG_DIR must be /atomic-config, the volume compose.e2e.yaml mounts, not '$config'"

# 1. As root: empty both volumes, left over from an earlier run, and give
# them to the user. Then run this script again as that user.
if [ "$(id -u)" -eq 0 ]; then
	find "$workspace" "$config" -mindepth 1 -delete
	chown "$uid:$gid" "$workspace" "$config"
	exec setpriv --reuid="$uid" --regid="$gid" --clear-groups -- "$0" "$@"
fi
[ "$(id -u)" -eq "$uid" ] || fail "running as user $(id -u), not DOCEDIT_UID $uid"

path=$workspace/$workcopy

# 2. The identity, in the fresh config folder.
atomic --no-color identity new e2e --email e2e@example.invalid --set-default

# 3. The repository, and its one recorded change. atomic init writes an
# .atomicignore of its own; it is replaced with the single line.
mkdir "$path"
cd "$path"
atomic --no-color init --no-vault
printf 'ignored.txt\n' >.atomicignore
printf 'seed\n' >seed.txt
printf 'gone\n' >gone.txt
atomic --no-color add .atomicignore seed.txt gone.txt
atomic --no-color record -m 'e2e: seed the repository' .atomicignore seed.txt gone.txt

# 4. Ignored after the record, never recorded.
printf 'ignored\n' >ignored.txt

# 5. A remote nothing listens on.
atomic --no-color remote add origin "$origin"

printf 'e2e-init: made the repository at %s\n' "$path"
