package atomicrpc

import (
	"context"
	"errors"
	"net"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// target is the gRPC target of every connection to the sidecar. The
// passthrough resolver hands the name to the context dialer unchanged, and
// the dialer ignores it: the socket path is what is dialled.
const target = "passthrough:///atomicd"

// maxMessageSize is the largest message sent to or received from the sidecar,
// in bytes.
const maxMessageSize = 64 << 20

// Dialer opens a connection to a Unix socket (sidecar design §4.2, SD10).
// app.OSHost wires one backed by a net.Dialer; tests use bufconn.
type Dialer interface {
	DialUnix(ctx context.Context, path string) (net.Conn, error)
}

// Dial returns a connection to the sidecar listening on socket, which every
// call reaches through d. It dials nothing itself: gRPC connects on the first
// call, and a dial failure surfaces from that call as [repo.Unavailable].
//
// The connection uses insecure transport credentials, because the socket is
// local and the sidecar checks the peer's UID, and allows messages of up to
// 64 MiB in each direction.
//
// A nil d, or a socket path that is not absolute, is an error. Nothing falls
// back to a real dialer.
func Dial(d Dialer, socket string) (*grpc.ClientConn, error) {
	if d == nil {
		return nil, errors.New("atomicrpc: dial: the dialer is nil")
	}
	if !filepath.IsAbs(socket) {
		return nil, errors.New("atomicrpc: dial: the socket path is not absolute")
	}
	dialer := func(ctx context.Context, _ string) (net.Conn, error) {
		return d.DialUnix(ctx, socket)
	}
	return grpc.NewClient(target,
		grpc.WithContextDialer(dialer),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(maxMessageSize),
			grpc.MaxCallRecvMsgSize(maxMessageSize),
		),
	)
}
