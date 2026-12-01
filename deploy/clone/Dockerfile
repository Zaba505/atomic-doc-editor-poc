# syntax=docker/dockerfile:1

# The clone job (docs/sidecar.md §5.2): the atomic 0.22.1 release CLI, run once
# by Compose to clone the project into /workspace/<name> when it isn't there
# yet. clone.sh says what it does.

# The download stage fetches and checks the release archive, so that curl
# never reaches the image the job runs in.
FROM debian:bookworm-slim AS download

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*

ARG ATOMIC_VERSION=0.22.1
# Set by BuildKit to the architecture being built for.
ARG TARGETARCH

# The checksums file names each archive as ./<name>. Exactly one line must
# match, and sha256sum fails the build on a mismatch. The whole archive then
# goes into one directory on PATH, as Atomic's README says: the atomic binary
# loads libatomic.so from beside itself.
WORKDIR /download
RUN set -eu; \
    case "$TARGETARCH" in \
        amd64) triple=x86_64-unknown-linux-gnu ;; \
        arm64) triple=aarch64-unknown-linux-gnu ;; \
        *) echo "atomic $ATOMIC_VERSION has no Linux release for the architecture '$TARGETARCH'" >&2; exit 1 ;; \
    esac; \
    archive="atomic-$triple.tar.gz"; \
    base="https://github.com/atomicdotdev/atomic/releases/download/v$ATOMIC_VERSION"; \
    curl -fsSLO "$base/$archive"; \
    curl -fsSLO "$base/checksums-sha256.txt"; \
    grep -E "^[0-9a-f]{64}  \./$archive\$" checksums-sha256.txt > archive.sha256; \
    test "$(wc -l < archive.sha256)" -eq 1; \
    sha256sum --check --strict archive.sha256; \
    mkdir -p /opt/atomic; \
    tar -xzf "$archive" -C /opt/atomic; \
    test -x /opt/atomic/atomic

FROM debian:bookworm-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates jq \
    && rm -rf /var/lib/apt/lists/*

COPY --from=download /opt/atomic/ /opt/atomic/
ENV PATH="/opt/atomic:$PATH"

COPY --chmod=0755 clone.sh /usr/local/bin/clone.sh

ENTRYPOINT ["/usr/local/bin/clone.sh"]
