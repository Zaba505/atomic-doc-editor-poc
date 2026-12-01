package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// The op of each mutation, and of the lookup a record makes, as it appears in
// an [Error] and in an ErrSchema error.
const (
	opRecord     = "record"
	opChange     = "change"
	opViewCreate = "view create"
	opViewSwitch = "view switch"
)

// The reasons a record's output can be ErrSchema, beside the decoders' own.
// None repeats any part of atomic's output.
const (
	reasonNoOutput     = "stdout is empty"
	reasonHeader       = "the first line is not a record header"
	reasonHashShape    = "the hash is not 52 base32 characters"
	reasonHashMismatch = "the hash does not start with the header's prefix"
)

// recordHeader is line 1 of a successful record's stdout (design §3.5).
var recordHeader = regexp.MustCompile(`^\[(?P<view>.+) \d+/(?P<prefix>[A-Z2-7]{8,52})\] `)

// changeHash is a full change hash: 52 base32 characters.
var changeHash = regexp.MustCompile(`^[A-Z2-7]{52}$`)

// Record runs `record [--identity=<req.Identity>] --message=<req.Message> --
// <req.Paths...>` and then `change --format=json -- <prefix>` for the prefix
// the record printed, and returns the recorded change.
//
// req.Identity is an identity name (D6) and is passed unchanged, as is
// req.Message, newlines included. An empty req.Identity leaves out
// --identity, so atomic signs with its default identity: the editor no
// longer names one (sidecar design SD4, §4.6). The paths keep their order.
// Record refuses, running nothing, a request with no paths or with an empty
// path, or whose message has no non-space character: without paths atomic
// would record every tracked change (D3). req.Expected is ignored: the CLI
// has no fence to carry it.
//
// Each command holds the Repo's mutex for that command only, so another call
// can run between the record and the lookup. Output that is not a record
// header followed by a matching change document is ErrSchema. No error repeats
// the message, a path, the identity or atomic's output.
//
// Only a refusal, or an [*Error] whose Op is "record", means nothing was
// recorded. Any other error, an ErrSchema or an [*Error] whose Op is "change",
// comes after atomic reported a successful record: the change exists, and the
// caller re-reads the working copy rather than recording again.
func (r *Repo) Record(ctx context.Context, req RecordRequest) (Change, error) {
	switch {
	case len(req.Paths) == 0:
		return Change{}, errors.New("repo: record: no paths to record")
	case slices.Contains(req.Paths, ""):
		return Change{}, errors.New("repo: record: a path is empty")
	case strings.TrimSpace(req.Message) == "":
		return Change{}, errors.New("repo: record: message is empty")
	}
	var flags []string
	if req.Identity != "" {
		flags = append(flags, "--identity="+req.Identity)
	}
	res, err := r.run(ctx, opRecord, atomiccli.Command{
		Sub:      []string{"record"},
		Flags:    append(flags, "--message="+req.Message),
		Operands: req.Paths,
	})
	if err != nil {
		return Change{}, err
	}
	prefix, err := parseRecordHeader(res.Stdout)
	if err != nil {
		return Change{}, err
	}

	res, err = r.run(ctx, opChange, atomiccli.Command{
		Sub:      []string{"change"},
		Flags:    []string{"--format=json"},
		Operands: []string{prefix},
	})
	if err != nil {
		return Change{}, err
	}
	d, err := decodeChange(opChange, res.Stdout)
	if err != nil {
		return Change{}, err
	}
	switch {
	case !changeHash.MatchString(d.Hash):
		return Change{}, schemaError(opChange, reasonHashShape)
	case !strings.HasPrefix(d.Hash, prefix):
		return Change{}, schemaError(opChange, reasonHashMismatch)
	}
	return Change{Hash: d.Hash, Message: d.Message, Authors: d.Authors}, nil
}

// parseRecordHeader returns the change-hash prefix from line 1 of a record's
// stdout. Later lines are never read, because they can repeat a multi-line
// message.
func parseRecordHeader(stdout []byte) (string, error) {
	if len(stdout) == 0 {
		return "", schemaError(opRecord, reasonNoOutput)
	}
	line, _, _ := bytes.Cut(stdout, []byte("\n"))
	m := recordHeader.FindSubmatch(line)
	if m == nil {
		return "", schemaError(opRecord, reasonHeader)
	}
	return string(m[recordHeader.SubexpIndex("prefix")]), nil
}

// CreateView runs exactly `view create --from=<from> -- <name>` (D5). It
// never switches to the new view; the caller reads [Repo.Views] itself.
//
// An invalid name is an error wrapping [ErrInvalidViewName], and an empty from
// is an error; in either case atomic is not run. No error repeats either name.
func (r *Repo) CreateView(ctx context.Context, name, from string) error {
	if err := ValidNewViewName(name); err != nil {
		return fmt.Errorf("repo: %s: %w", opViewCreate, err)
	}
	if from == "" {
		return errors.New("repo: view create: from is empty")
	}
	_, err := r.run(ctx, opViewCreate, atomiccli.Command{
		Sub:      []string{"view", "create"},
		Flags:    []string{"--from=" + from},
		Operands: []string{name},
	})
	return err
}

// SwitchView runs exactly `view switch -- <name>` (D4), never with --force or
// --stash. Only an empty name is refused, without running atomic: an existing
// view is matched exactly (design §5.4), so a listed name that
// [ValidNewViewName] would refuse, such as "stash/1", is passed unchanged.
func (r *Repo) SwitchView(ctx context.Context, name string) error {
	if name == "" {
		return errors.New("repo: view switch: name is empty")
	}
	_, err := r.run(ctx, opViewSwitch, atomiccli.Command{
		Sub:      []string{"view", "switch"},
		Operands: []string{name},
	})
	return err
}
