# syntax=docker/dockerfile:1

# The sidecar's image (docs/sidecar.md §5.5). Its build context is atomicd/.

# rust-toolchain.toml pins the toolchain; rustup installs it, with its
# components, if the image's own differs. The vendored OpenSSL in git2 needs
# perl and make, which the full bookworm image has (docs/sidecar.md §3.1).
FROM rust:1.98-bookworm AS build

WORKDIR /src
COPY . .

# The cache mounts keep the Cargo registry, git checkouts and target/ between
# builds. target/ is a cache mount, so the binary is copied out of it in the
# same step.
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/usr/local/cargo/git \
    --mount=type=cache,target=/src/target \
    cargo build --locked --release \
    && cp target/release/atomicd /usr/local/bin/atomicd

FROM debian:bookworm-slim

# ldd on the built binary shows libz.so.1 beside glibc and libgcc_s, so
# zlib1g is installed by name rather than left to whatever the base image
# happens to carry. CI's images job runs ldd in this image and fails on a
# library that isn't found.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates zlib1g \
    && rm -rf /var/lib/apt/lists/*

COPY --from=build /usr/local/bin/atomicd /usr/local/bin/atomicd

# The socket's directory. Compose mounts the empty named volume atomicd-socket
# here, and an empty volume takes this directory's mode, so the sidecar can
# bind its socket whichever user Compose runs it as (DOCEDIT_UID).
RUN mkdir -p /run/atomicd && chmod 1777 /run/atomicd

# Exec form, with no shell and no CMD: the sidecar is PID 1 and receives
# SIGTERM itself (docs/sidecar.md §3.7). Its settings come from ATOMICD_* and
# ATOMIC_CONFIG_DIR.
ENTRYPOINT ["atomicd", "serve"]
