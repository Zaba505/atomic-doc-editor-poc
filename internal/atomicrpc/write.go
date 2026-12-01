package atomicrpc

import (
	"context"
	"encoding/hex"
	"io"
	"slices"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// Record calls Record with req's paths, exactly as given, its message, a
// fresh request ID and, when req.Expected is set, the fence of SD15 (sidecar
// design §4.3). It returns the change the sidecar recorded.
//
// req.Identity is ignored, and author, identity_name and ai_authorship are
// never set: the sidecar owns the identity and signs every record itself
// (SD4, SD5).
//
// req.Expected is the [repo.Status.State] the caller read before recording:
// base32, RFC 4648, without padding, exactly as [Repo.Status] renders it. It
// is sent as expected.merkle_root, and an empty one sends no fence.
//
// It refuses, sending nothing, with [repo.InvalidArgument]: an empty Paths,
// which the contract reads as "snapshot every tracked file", and an Expected
// that is not the base32 of a 32-byte hash. A record the sidecar reports as
// unsigned, or whose change has no 32-byte hash, is [repo.Internal], although
// the call succeeded: the change exists.
func (r *Repo) Record(ctx context.Context, req repo.RecordRequest) (repo.Change, error) {
	if len(req.Paths) == 0 {
		return repo.Change{}, invalidArgument(opRecord, "there are no paths to record")
	}
	pb := &atomicpb.RecordRequest{
		Repository: r.repository(),
		Message:    req.Message,
		Paths:      slices.Clone(req.Paths),
	}
	if req.Expected != "" {
		// Go's decoder accepts some lengths no encoding produces, such as a
		// single character, so a value is taken only when it round-trips.
		root, err := stateEncoding.DecodeString(req.Expected)
		if err != nil || stateEncoding.EncodeToString(root) != req.Expected || len(root) != hashSize {
			return repo.Change{}, invalidArgument(opRecord, "the expected view state is not a base32 hash of 32 bytes")
		}
		// BLAKE3 is the only algorithm the sidecar accepts in a fence:
		// libatomic's hash_from_proto refuses any other but unspecified, and
		// a view's merkle root is always a 32-byte BLAKE3 hash.
		pb.Expected = &atomicpb.ExpectedState{Kind: &atomicpb.ExpectedState_MerkleRoot{
			MerkleRoot: &atomicpb.Hash{Value: root, Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3},
		}}
	}
	id, err := r.client.requestID()
	if err != nil {
		return repo.Change{}, &repo.Error{Op: opRecord, Kind: repo.Internal, Message: "the editor could not make a request ID", Err: err}
	}
	pb.Meta = &atomicpb.RequestMeta{RequestId: id}

	res, err := r.client.mutation.Record(ctx, pb)
	if err != nil {
		return repo.Change{}, decode(opRecord, err)
	}
	ch := res.GetChange()
	switch {
	case ch == nil:
		return repo.Change{}, internalError(opRecord, "the sidecar recorded no change")
	case !ch.GetHasSignature():
		return repo.Change{}, internalError(opRecord, "the sidecar recorded an unsigned change")
	case len(ch.GetHash().GetValue()) != hashSize:
		return repo.Change{}, internalError(opRecord, "the sidecar recorded a change without a 32-byte hash")
	}
	authors := make([]repo.Author, 0, len(ch.GetAuthors()))
	for _, a := range ch.GetAuthors() {
		authors = append(authors, repo.Author{Name: a.GetName(), Email: a.GetEmail()})
	}
	return repo.Change{
		Hash:    stateEncoding.EncodeToString(ch.GetHash().GetValue()),
		Message: ch.GetMessage(),
		Authors: authors,
	}, nil
}

// CreateView calls CreateView for a view called name, created from the view
// from (§4.3). It never switches to the new view.
func (r *Repo) CreateView(ctx context.Context, name, from string) error {
	_, err := r.client.views.CreateView(ctx, &atomicpb.CreateViewRequest{
		Repository: r.repository(),
		Name:       name,
		Base:       &atomicpb.CreateViewRequest_FromView{FromView: from},
	})
	if err != nil {
		return decode(opCreateView, err)
	}
	return nil
}

// SwitchView calls SwitchView to the view called name (§4.3). It never sets
// bypass_dirty_check, so the sidecar refuses to switch away from unrecorded
// changes.
func (r *Repo) SwitchView(ctx context.Context, name string) error {
	_, err := r.client.views.SwitchView(ctx, &atomicpb.SwitchViewRequest{
		Repository: r.repository(),
		View:       name,
	})
	if err != nil {
		return decode(opSwitchView, err)
	}
	return nil
}

// hashSize is the size of every hash the sidecar sends or accepts: a BLAKE3
// hash, 32 bytes, which is 52 characters of base32.
const hashSize = 32

// requestID returns a UUIDv4 (RFC 9562 §5.4) read from the client's random
// source, in its lower-case string form.
func (c *Client) requestID() (string, error) {
	var b [16]byte
	c.randomMu.Lock()
	_, err := io.ReadFull(c.random, b[:])
	c.randomMu.Unlock()
	if err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // variant 10
	var s [36]byte
	hex.Encode(s[0:8], b[0:4])
	s[8] = '-'
	hex.Encode(s[9:13], b[4:6])
	s[13] = '-'
	hex.Encode(s[14:18], b[6:8])
	s[18] = '-'
	hex.Encode(s[19:23], b[8:10])
	s[23] = '-'
	hex.Encode(s[24:36], b[10:16])
	return string(s[:]), nil
}

// invalidArgument is a request the client refuses before sending anything.
// Its message says why, for the UI.
func invalidArgument(op, message string) *repo.Error {
	return &repo.Error{Op: op, Kind: repo.InvalidArgument, Message: message}
}
