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
// Failures come back as the editor's [repo.Error] vocabulary (§4.4), which
// the editor and the web UI already speak.
//
// The setup calls, [Client.SetupState], [Client.Workspaces],
// [Client.Projects], [Client.RemoteViews] and [Client.StartClone], speak to
// atomicd's own setup service instead (§12.2), through the client generated
// into internal/atomicpb/setuppb. They need no resolved repository, answer
// in internal/setup's terms, and fail with a [setup.Error].
package atomicrpc
