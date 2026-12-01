# syntax=docker/dockerfile:1

# The editor's image (docs/sidecar.md §5.5). Its build context is the
# repository root.

# GO_VERSION is go.mod's go line. The golang images set GOTOOLCHAIN=local, so
# when go.mod moves past it the build fails rather than downloading another
# toolchain: change both together.
ARG GO_VERSION=1.27.0

FROM golang:${GO_VERSION}-bookworm AS build

WORKDIR /src
COPY . .

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/atomic-doc-editor ./cmd/atomic-doc-editor

FROM gcr.io/distroless/static-debian12

COPY --from=build /out/atomic-doc-editor /usr/local/bin/atomic-doc-editor

ENTRYPOINT ["/usr/local/bin/atomic-doc-editor"]
