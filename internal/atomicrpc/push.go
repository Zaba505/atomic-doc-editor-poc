package atomicrpc

import (
	"context"
	"fmt"
	"time"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// Push calls PushChanges to push req.View to req.Remote (sidecar design
// §4.3): from_view and to_view are both req.View (D21), timeout_secs is
// req.RequestTimeout in whole seconds, rounded up, and meta.request_id is a
// fresh request ID.
//
// The sidecar resolves the remote's URL and the push credentials itself, and
// refuses them from a caller (SD6). So auth_headers, remote_url, insecure,
// all and identity are never set, and req.Identity is ignored: the sidecar
// owns the identity (SD4).
//
// It sets no deadline of its own. The caller's context carries the push's
// deadline, DOCEDIT_PUSH_TIMEOUT (§4.2), and a push still running when it
// passes fails with [repo.Timeout]. timeout_secs is the sidecar's own bound
// on the network I/O, and is no substitute for it.
//
// It refuses, sending nothing, with [repo.InvalidArgument]: an empty Remote
// or View, and a RequestTimeout that is not positive.
//
// UpToDate is true only when the response's report lists at least one view
// and every one of them was a noop. A response that carries a conflict is a
// [repo.Diverged] error with the conflict's description as its Message, or a
// message naming the conflict's view when the description is empty, although
// the call succeeded: the sidecar reports a plan-phase divergence that way,
// having changed nothing.
func (r *Repo) Push(ctx context.Context, req repo.PushRequest) (repo.PushResult, error) {
	switch {
	case req.Remote == "":
		return repo.PushResult{}, invalidArgument(opPush, "there is no remote to push to")
	case req.View == "":
		return repo.PushResult{}, invalidArgument(opPush, "there is no view to push")
	case req.RequestTimeout <= 0:
		return repo.PushResult{}, invalidArgument(opPush, "the push timeout is not positive")
	}
	id, err := r.client.requestID()
	if err != nil {
		return repo.PushResult{}, &repo.Error{Op: opPush, Kind: repo.Internal, Message: "the editor could not make a request ID", Err: err}
	}
	// req.Identity is deliberately not sent: the sidecar signs with its own
	// identity and resolves the credentials itself (SD4, SD6).
	res, err := r.client.sync.PushChanges(ctx, &atomicpb.PushChangesRequest{
		Repository:  r.repository(),
		Meta:        &atomicpb.RequestMeta{RequestId: id},
		Remote:      req.Remote,
		FromView:    &req.View,
		ToView:      &req.View,
		TimeoutSecs: ceilSeconds(req.RequestTimeout),
	})
	if err != nil {
		return repo.PushResult{}, decode(opPush, err)
	}
	if c := res.GetConflict(); c != nil {
		msg := c.GetDescription()
		if msg == "" {
			msg = fmt.Sprintf("view %q has diverged from the remote", c.GetView())
		}
		return repo.PushResult{}, &repo.Error{Op: opPush, Kind: repo.Diverged, Message: msg}
	}
	report := res.GetReport()
	if report == nil {
		return repo.PushResult{
			Summary: fmt.Sprintf("Push complete: %d changes stored", res.GetPushedChanges()),
		}, nil
	}
	upToDate := len(report.GetViews()) > 0
	for _, v := range report.GetViews() {
		upToDate = upToDate && v.GetNoop()
	}
	return repo.PushResult{
		UpToDate: upToDate,
		Summary:  fmt.Sprintf("Push complete: %d changes stored, %d views declared", report.GetTotalStored(), report.GetViewsDeclared()),
	}, nil
}

// ceilSeconds is d, which is positive, in whole seconds, rounded up.
func ceilSeconds(d time.Duration) uint64 {
	secs := uint64(d / time.Second)
	if d%time.Second != 0 {
		secs++
	}
	return secs
}
