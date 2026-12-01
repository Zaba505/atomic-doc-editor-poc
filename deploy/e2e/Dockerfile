# syntax=docker/dockerfile:1

# The end-to-end tests' image (compose.e2e.yaml, docs/sidecar.md §9): the Go
# module, tests included, on the Go toolchain go.mod names. Its build context
# is the repository root, filtered by Dockerfile.dockerignore beside this
# file rather than by the root .dockerignore, which leaves the tests out.
#
# Everything the tests need from the network is fetched here, at build time.
# The container runs with no network and GOPROXY=off.

# GO_VERSION is go.mod's go line, as in the editor's Dockerfile. The golang
# images set GOTOOLCHAIN=local, so when go.mod moves past it the build fails
# rather than downloading another toolchain: change both together.
ARG GO_VERSION=1.27.0

FROM golang:${GO_VERSION}-bookworm

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# The build cache lives outside any home folder, so the tests can use it
# whichever user Compose runs them as (DOCEDIT_UID). Building the tests here
# fills it, and the run only links them.
ENV GOCACHE=/var/cache/go-build \
    GOFLAGS=-mod=readonly \
    GOPROXY=off
RUN go test -race -tags e2e -count=1 -run '^$' ./... \
    && chmod -R a+rwX "$GOCACHE"

ENTRYPOINT ["go", "test", "-race", "-tags", "e2e", "-count=1", "./..."]
