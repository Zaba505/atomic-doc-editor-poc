# atomic 0.22.1 golden samples

What atomic 0.22.1 prints, kept so that `internal/repo`'s parsers and error
rules are tested against the real CLI rather than guesses (design §9, "Golden
samples"). Every test reads these files through the `embed.FS` in
`internal/repo/golden_test.go`, so `go test` never needs atomic.

## Layout

- `<name>.stdout` and `<name>.stderr`: what one run of atomic printed on each
  stream, byte for byte. Both files always exist; either may be empty.
- `synthetic/<name>.stdout` and `synthetic/<name>.stderr`: outcomes only a real
  server produces (a push that succeeds, diverges or fails verification, and a
  clone that succeeds), built by hand from atomic's source. See below.
- `exit-codes.json`: the index of every sample.

In tests, `golden(t, "status-clean")` returns the sample as the
`atomiccli.Result` a runner would have produced, and
`golden(t, "synthetic/push-success")` does the same for a synthetic one.

## The index

```json
{
  "atomic": "0.22.1",
  "samples": {
    "<name>": {"exit": 0, "args": ["--no-color", "status", "--json"], "synthetic": false}
  }
}
```

- `exit` is the exit code. For a captured sample it is the one atomic exited
  with.
- `args` is the argv after the program name, sanitised as below. For a
  synthetic sample it is the argv the editor would send.
- `synthetic` is true exactly when the name starts with `synthetic/`.

## Placeholders

- The capture runs in a `mktemp -d` sandbox. Every occurrence of the sandbox's
  path is replaced by the literal `/tmp/golden`, in outputs and in `args`.
  Working copies live at `/tmp/golden/work/<name>`, clones at
  `/tmp/golden/clones/<name>`.
- Remotes that are contacted are `http://127.0.0.1:<port>/workspaces/w/projects/p/code`.
  In captured samples `<port>` is whatever port the run used: a closed port, or
  the stub server's. Synthetic samples use port 41234.
- Hashes, states, identity IDs, keys and timestamps are whatever the run
  produced. Synthetic samples use fixed 52-character base32 hashes.

## Synthetic samples

Each synthetic file starts with header lines that begin with `# `. They say what
the sample is and cite every source line it was built from, as permalinks at the
commit 0.22.1 was built from:

```
# https://github.com/atomicdotdev/atomic/blob/bf9893adb57dccbaa8f7e14277e02d060d74bf53/atomic-cli/src/commands/rpc.rs#L5374-L5379
```

Everything after the header is exactly what those lines print with
`NO_COLOR=1` and the progress UI hidden, using the same placeholders as the
captured samples. `golden` drops the header lines. `TestGoldenCorpus` checks
that every synthetic file cites at least one line at that commit, and none at
any other.

Synthetic samples are written by hand and are never touched by the capture
script. Story S32 (#36) replaces them with sanitised real samples.

## Capturing again

You need atomic 0.22.1 on `PATH`, and `python3`. Then run, from anywhere:

```sh
scripts/capture-golden.sh
```

It refuses to run unless `atomic --version` prints `atomic 0.22.1`. It runs
offline: every atomic call is under `env -i` with `HOME` and
`ATOMIC_CONFIG_DIR` in the sandbox, so your own `~/.atomic` is never read or
written, and nothing but 127.0.0.1 is contacted. It rewrites every
`<name>.stdout`, `<name>.stderr` and `exit-codes.json` here, and leaves
`synthetic/` and this file alone. Before writing, it aborts if any output still
holds your `$HOME`, your `$USER` or your hostname.

Then run `go test ./internal/repo/` and review the diff. Hashes, timestamps and
ports change on every capture; anything else that changes is a change in what
atomic prints.

For a new atomic version, change `want_version` and `dest` at the top of the
script, capture into a new `testdata/v<version>/` directory, and compare it
with this one.
