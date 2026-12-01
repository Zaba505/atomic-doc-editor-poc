# syntax=docker/dockerfile:1

# The clone job (docs/sidecar.md §5.2): the atomic 0.22.1 release CLI, run once
# by Compose to clone the project into /workspace/<name> when it isn't there
# yet. clone.sh says what it does. The e2e-init target is the end-to-end
# tests' init job, on the same atomic; e2e-init.sh says what it does.

# The download stage fetches and checks the release archive, so that curl
# never reaches the image the job runs in.
FROM debian:bookworm-slim AS download

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*

ARG ATOMIC_VERSION=0.22.1
# The archives' SHA-256 sums, from the release's checksums-sha256.txt, pinned
# here so that an archive replaced on the release, along with its checksums
# file, still fails the build. Change them with ATOMIC_VERSION.
ARG ATOMIC_SHA256_AMD64=859230daeb4e6c6558c78d7b87d721bc0a1ccc38c2dba83f179518d6ca17e34f
ARG ATOMIC_SHA256_ARM64=069febed158694abf647d4a657fb98ace414393f60bad10fec84b19714eaffe0
# Set by BuildKit to the architecture being built for.
ARG TARGETARCH

# The checksums file names each archive as ./<name>. Exactly one line must
# match, it must hold the pinned sum, and sha256sum fails the build when the
# archive doesn't match it. The whole archive then goes into one directory on
# PATH, as Atomic's README says: the atomic binary loads libatomic.so from
# beside itself.
WORKDIR /download
RUN set -eu; \
    case "$TARGETARCH" in \
        amd64) triple=x86_64-unknown-linux-gnu; pinned=$ATOMIC_SHA256_AMD64 ;; \
        arm64) triple=aarch64-unknown-linux-gnu; pinned=$ATOMIC_SHA256_ARM64 ;; \
        *) echo "atomic $ATOMIC_VERSION has no Linux release for the architecture '$TARGETARCH'" >&2; exit 1 ;; \
    esac; \
    archive="atomic-$triple.tar.gz"; \
    base="https://github.com/atomicdotdev/atomic/releases/download/v$ATOMIC_VERSION"; \
    curl -fsSLO "$base/$archive"; \
    curl -fsSLO "$base/checksums-sha256.txt"; \
    grep -E "^[0-9a-f]{64}  \./$archive\$" checksums-sha256.txt > archive.sha256; \
    test "$(wc -l < archive.sha256)" -eq 1; \
    test "$(cut -d' ' -f1 archive.sha256)" = "$pinned"; \
    sha256sum --check --strict archive.sha256; \
    mkdir -p /opt/atomic; \
    tar -xzf "$archive" -C /opt/atomic; \
    test -x /opt/atomic/atomic

# The atomic stage is the image both jobs run in: atomic and jq, and nothing
# else.
FROM debian:bookworm-slim AS atomic

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates jq \
    && rm -rf /var/lib/apt/lists/*

COPY --from=download /opt/atomic/ /opt/atomic/
ENV PATH="/opt/atomic:$PATH"

# The end-to-end tests' init job (compose.e2e.yaml, docs/sidecar.md §9): the
# same atomic, with e2e-init.sh as its entrypoint. Only compose.e2e.yaml
# builds it, by naming this target.
FROM atomic AS e2e-init

COPY --chmod=0755 e2e-init.sh /usr/local/bin/e2e-init.sh

ENTRYPOINT ["/usr/local/bin/e2e-init.sh"]

# The clone job. It is the last stage, so it is what a build that names no
# target, such as compose.yaml's, gets.
FROM atomic AS clone

COPY --chmod=0755 clone.sh /usr/local/bin/clone.sh

ENTRYPOINT ["/usr/local/bin/clone.sh"]
