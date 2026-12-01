// Package atomicrpc is the editor's client for the atomicd sidecar (sidecar
// design §4). It talks to the sidecar over Atomic's own gRPC contract, through
// the Go types and clients generated into internal/atomicpb from the .proto
// files vendored in third_party/atomic.
//
// For now the package holds only the test that the generated contract carries
// every method the sidecar allows (sidecar design §3.3). The client itself
// comes later.
package atomicrpc
