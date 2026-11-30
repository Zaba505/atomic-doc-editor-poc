package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
)

// The op of each read, as it appears in an [Error] and in an ErrSchema error.
const (
	opStatus         = "status"
	opViewList       = "view list"
	opLog            = "log"
	opIdentityWhoami = "identity whoami"
	opIdentityShow   = "identity show"
	opRemote         = "remote"
)

// noDefaultIdentity is what `identity whoami` prints, exiting 0, when no
// default identity is set (design §3.5).
const noDefaultIdentity = "No default identity set"

// noRemotes starts what `remote --verbose` prints, exiting 0, when no remote
// is configured (design §3.7).
const noRemotes = "No remotes configured."

// remoteLine is one line of `remote --verbose`: <name>\t<url>[ (default)].
var remoteLine = regexp.MustCompile(`^([^\s]+)\t([^\s]+)( \(default\))?$`)

// Status runs `status --json` and returns the working copy's status.
func (r *Repo) Status(ctx context.Context) (Status, error) {
	res, err := r.run(ctx, opStatus, atomiccli.Command{
		Sub:   []string{"status"},
		Flags: []string{"--json"},
	})
	if err != nil {
		return Status{}, err
	}
	return decodeStatus(opStatus, res.Stdout)
}

// Views runs `view list --json` and returns the working copy's views. A list
// whose source is not "local" is ErrSchema.
func (r *Repo) Views(ctx context.Context) (ViewList, error) {
	res, err := r.run(ctx, opViewList, atomiccli.Command{
		Sub:   []string{"view", "list"},
		Flags: []string{"--json"},
	})
	if err != nil {
		return ViewList{}, err
	}
	l, err := decodeViewList(opViewList, res.Stdout)
	if err != nil {
		return ViewList{}, err
	}
	if l.Source != "local" {
		return ViewList{}, schemaError(opViewList, reasonNotLocal)
	}
	return l, nil
}

// Tracked reports whether path, relative to the working-copy root, has any
// change in the current view's chain. It runs
// `log --format=json --all --path=<path>`.
//
// A path that [fs.ValidPath] refuses, or ".", is an error, and atomic is not
// run. The error never repeats path.
func (r *Repo) Tracked(ctx context.Context, path string) (bool, error) {
	if !fs.ValidPath(path) || path == "." || strings.IndexByte(path, 0) >= 0 {
		return false, errors.New("repo: log: path must be a slash-separated path inside the working copy, other than \".\"")
	}
	res, err := r.run(ctx, opLog, atomiccli.Command{
		Sub:   []string{"log"},
		Flags: []string{"--format=json", "--all", "--path=" + path},
	})
	if err != nil {
		return false, err
	}
	entries, err := decodeLog(opLog, res.Stdout)
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}

// Whoami runs `identity whoami --format=json` and returns the default
// identity. When none is set, the error wraps [ErrNoIdentity].
func (r *Repo) Whoami(ctx context.Context) (Identity, error) {
	res, err := r.run(ctx, opIdentityWhoami, atomiccli.Command{
		Sub:   []string{"identity", "whoami"},
		Flags: []string{"--format=json"},
	})
	if err != nil {
		return Identity{}, err
	}
	// An identity document on stdout wins, whatever else was printed. Only
	// stdout that is no JSON object is read for the warning, which design
	// §3.5 places on stdout and atomic 0.22.1 prints on stderr, as the
	// identity-whoami-none sample shows; either stream counts.
	if _, reason := decodeObject(res.Stdout); reason != "" &&
		(bytes.Contains(res.Stdout, []byte(noDefaultIdentity)) || bytes.Contains(res.Stderr, []byte(noDefaultIdentity))) {
		return Identity{}, ErrNoIdentity
	}
	d, err := decodeIdentity(opIdentityWhoami, res.Stdout)
	if err != nil {
		return Identity{}, err
	}
	return d.identity(), nil
}

// IdentityByName runs `identity show --format=json -- <name>` and returns the
// identity called name. An empty name is an error, and atomic is not run.
//
// When atomic reports that no identity has that name, the error wraps both
// [ErrIdentityNotFound] and the [*Error] whose Kind is [IdentityMissing]. No
// error repeats name.
func (r *Repo) IdentityByName(ctx context.Context, name string) (Identity, error) {
	if name == "" {
		return Identity{}, errors.New("repo: identity show: name is empty")
	}
	res, err := r.run(ctx, opIdentityShow, atomiccli.Command{
		Sub:      []string{"identity", "show"},
		Flags:    []string{"--format=json"},
		Operands: []string{name},
	})
	if err != nil {
		var re *Error
		if errors.As(err, &re) && re.Kind == IdentityMissing {
			return Identity{}, fmt.Errorf("%w: %w", ErrIdentityNotFound, err)
		}
		return Identity{}, err
	}
	d, err := decodeIdentity(opIdentityShow, res.Stdout)
	if err != nil {
		return Identity{}, err
	}
	return d.identity(), nil
}

func (d IdentityDoc) identity() Identity {
	return Identity{Name: d.Name, Email: d.Email, ID: d.ID, Type: d.Type, Usage: d.Usage}
}

// Remotes runs `remote --verbose` and returns the configured remotes, in the
// order atomic lists them, or an empty list when none is configured.
//
// Each URL goes through [ParseRemoteURL]; a remote whose URL it refuses has a
// zero URL. A line of any other shape is ErrSchema. Neither the raw line nor
// the raw URL, which can hold credentials, is kept, returned or put into an
// error.
func (r *Repo) Remotes(ctx context.Context) ([]Remote, error) {
	res, err := r.run(ctx, opRemote, atomiccli.Command{
		Sub:   []string{"remote"},
		Flags: []string{"--verbose"},
	})
	if err != nil {
		return nil, err
	}
	return parseRemotes(res.Stdout)
}

// parseRemotes parses the stdout of `remote --verbose` (design §3.7).
func parseRemotes(stdout []byte) ([]Remote, error) {
	text := strings.ReplaceAll(string(stdout), "\r\n", "\n")
	text = strings.TrimRight(text, "\n")
	remotes := []Remote{}
	if text == "" {
		return remotes, nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) == 1 && strings.HasPrefix(lines[0], noRemotes) {
		return remotes, nil
	}
	for _, line := range lines {
		m := remoteLine.FindStringSubmatch(line)
		if m == nil {
			return nil, schemaError(opRemote, reasonLineShape)
		}
		u, err := ParseRemoteURL(m[2])
		if err != nil {
			u = ProjectURL{}
		}
		remotes = append(remotes, Remote{Name: m[1], URL: u, Default: m[3] != ""})
	}
	return remotes, nil
}
