// Package atomicrpc is the editor's client for the atomicd sidecar (sidecar
// design §4). It talks to the sidecar over Atomic's own gRPC contract, through
// the Go types and clients generated into internal/atomicpb from the .proto
// files vendored in third_party/atomic.
//
// [Dial] connects to the sidecar's Unix socket through a [Dialer] the host
// provides; nothing here opens a socket itself. [New] builds a [Client] on
// that connection, and [Client.Resolve] names the repository that every
// other call, on [Repo], is about: the reads, the three local writes
// [Repo.Record], [Repo.CreateView] and [Repo.SwitchView], and [Repo.Push].
// Failures come back as the editor's existing [repo.Error] vocabulary (§4.4),
// so the packages that consume internal/repo's errors keep working when the
// adapter is swapped.
package atomicrpc
