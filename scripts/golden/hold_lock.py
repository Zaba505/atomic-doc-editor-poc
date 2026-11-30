"""Hold an exclusive flock on a file until killed.

Used only by scripts/capture-golden.sh, and run as `python3 -I`:

    python3 -I hold_lock.py <file> <ready-file>

It opens <file>, which must already exist, takes an exclusive flock(2) on it,
writes <ready-file> once the lock is held, and then waits for a signal. The
lock is released when the process ends.
"""

import fcntl
import os
import signal
import sys


def main(argv):
    if len(argv) != 3:
        sys.stderr.write("usage: hold_lock.py <file> <ready-file>\n")
        return 2
    fd = os.open(argv[1], os.O_RDWR)
    fcntl.flock(fd, fcntl.LOCK_EX)
    tmp = argv[2] + ".tmp"
    with open(tmp, "w", encoding="ascii") as f:
        f.write("%d\n" % os.getpid())
    os.replace(tmp, argv[2])
    while True:
        signal.pause()


if __name__ == "__main__":
    sys.exit(main(sys.argv))
