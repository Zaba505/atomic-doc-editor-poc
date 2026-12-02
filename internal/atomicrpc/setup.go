package atomicrpc

import (
	"context"
	"errors"
	"regexp"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomicpb/setuppb"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/setup"
)

// reasonedMessage is the setup service's error message:
// "atomicd:<REASON>: <text>" (sidecar design §12.2).
var reasonedMessage = regexp.MustCompile(`(?s)\Aatomicd:([A-Z_]+):[ ]?(.*)\z`)

// prefixReasons is the <REASON> of each prefix the setup service sends, or
// could send: the rows of §12.2's tables.
var prefixReasons = map[string]setup.Reason{
	"NOT_CONFIGURED":     setup.NotConfigured,
	"SETUP_IN_PROGRESS":  setup.SetupInProgress,
	"ALREADY_CONFIGURED": setup.AlreadyConfigured,
	"INVALID_ARGUMENT":   setup.InvalidArgument,
	"CONFIG":             setup.Config,
	"AUTH":               setup.Auth,
	"OFFLINE":            setup.Offline,
	"NOT_FOUND":          setup.NotFound,
	"REMOTE":             setup.Remote,
	"TIMEOUT":            setup.Timeout,
	"CLONE":              setup.Clone,
	"INTERRUPTED":        setup.Interrupted,
}

// SetupState calls GetSetupState and returns the sidecar's setup state.
func (c *Client) SetupState(ctx context.Context) (setup.State, error) {
	res, err := c.setup.GetSetupState(ctx, &setuppb.GetSetupStateRequest{})
	if err != nil {
		return setup.State{}, decodeSetup(opSetupState, err)
	}
	return setupState(opSetupState, res)
}

// Workspaces calls ListWorkspaces and returns the server the sidecar lists
// from and the workspaces its identity can see there, in the sidecar's
// order (by slug), or an empty, non-nil list when there are none.
func (c *Client) Workspaces(ctx context.Context) (setup.Server, []setup.Workspace, error) {
	res, err := c.setup.ListWorkspaces(ctx, &setuppb.ListWorkspacesRequest{})
	if err != nil {
		return setup.Server{}, nil, decodeSetup(opWorkspaces, err)
	}
	server := setup.Server{
		URL:      res.GetServer().GetUrl(),
		Org:      res.GetServer().GetOrg(),
		Identity: res.GetServer().GetIdentity(),
	}
	workspaces := make([]setup.Workspace, 0, len(res.GetWorkspaces()))
	for _, w := range res.GetWorkspaces() {
		workspaces = append(workspaces, setup.Workspace{
			Slug:       w.GetSlug(),
			Name:       w.GetName(),
			Visibility: w.GetVisibility(),
		})
	}
	return server, workspaces, nil
}

// Projects calls ListProjects for the workspace ws, sent unchanged, and
// returns its projects in the sidecar's order (by slug), or an empty,
// non-nil list when there are none.
func (c *Client) Projects(ctx context.Context, ws string) ([]setup.Project, error) {
	res, err := c.setup.ListProjects(ctx, &setuppb.ListProjectsRequest{Workspace: ws})
	if err != nil {
		return nil, decodeSetup(opProjects, err)
	}
	projects := make([]setup.Project, 0, len(res.GetProjects()))
	for _, p := range res.GetProjects() {
		projects = append(projects, setup.Project{
			Slug:        p.GetSlug(),
			Name:        p.GetName(),
			DefaultView: p.GetDefaultView(),
			Visibility:  p.GetVisibility(),
			Description: p.GetDescription(),
		})
	}
	return projects, nil
}

// RemoteViews calls ListRemoteViews for the project p of the workspace ws,
// both sent unchanged, and returns the project's URL and its views on the
// remote, in the sidecar's order (by name), or an empty, non-nil list when
// there are none.
//
// The URL goes through [repo.ParseRemoteURL]; one it refuses is
// [setup.Internal].
func (c *Client) RemoteViews(ctx context.Context, ws, p string) (repo.ProjectURL, []setup.RemoteView, error) {
	res, err := c.setup.ListRemoteViews(ctx, &setuppb.ListRemoteViewsRequest{Workspace: ws, Project: p})
	if err != nil {
		return repo.ProjectURL{}, nil, decodeSetup(opRemoteViews, err)
	}
	u, err := projectURL(opRemoteViews, res.GetProjectUrl())
	if err != nil {
		return repo.ProjectURL{}, nil, err
	}
	views := make([]setup.RemoteView, 0, len(res.GetViews()))
	for _, v := range res.GetViews() {
		views = append(views, setup.RemoteView{
			Name:        v.GetName(),
			Scope:       v.GetScope(),
			Parent:      v.GetParent(),
			ChangeCount: v.GetChangeCount(),
		})
	}
	return u, views, nil
}

// StartClone calls StartClone for the view view of the project p of the
// workspace ws, all sent unchanged, and returns the state the sidecar
// answered with: Cloning when it accepted the clone. The clone runs on in
// the sidecar, and its outcome arrives through [Client.SetupState].
func (c *Client) StartClone(ctx context.Context, ws, p, view string) (setup.State, error) {
	res, err := c.setup.StartClone(ctx, &setuppb.StartCloneRequest{Workspace: ws, Project: p, View: view})
	if err != nil {
		return setup.State{}, decodeSetup(opStartClone, err)
	}
	return setupState(opStartClone, res)
}

// setupState maps a SetupState response. A phase the editor does not know,
// or a choice whose project URL [repo.ParseRemoteURL] refuses, is
// [setup.Internal].
//
// A choice with an empty project URL is not refused: atomicd sends one
// while Cloning, because it learns the URL only from the cloned working
// copy's origin, and once Ready when that origin is missing. Its ProjectURL
// is then the zero value.
func setupState(op string, res *setuppb.SetupState) (setup.State, error) {
	var s setup.State
	switch res.GetPhase() {
	case setuppb.Phase_PHASE_UNCONFIGURED:
		s.Phase = setup.Unconfigured
	case setuppb.Phase_PHASE_CLONING:
		s.Phase = setup.Cloning
	case setuppb.Phase_PHASE_READY:
		s.Phase = setup.Ready
	default:
		return setup.State{}, setupInternal(op, "the sidecar sent a phase the editor does not know: "+res.GetPhase().String())
	}
	s.WorkingCopy = res.GetWorkingCopy()
	if res.Choice != nil {
		ch := res.GetChoice()
		var u repo.ProjectURL
		if ch.GetProjectUrl() != "" {
			var err error
			if u, err = projectURL(op, ch.GetProjectUrl()); err != nil {
				return setup.State{}, err
			}
		}
		s.Choice = &setup.Choice{
			Workspace:  ch.GetWorkspace(),
			Project:    ch.GetProject(),
			View:       ch.GetView(),
			ProjectURL: u,
		}
	}
	if res.LastFailure != nil {
		s.LastFailure = &setup.Failure{
			Reason:  failureReason(res.GetLastFailure().GetReason()),
			Message: redactURLs(res.GetLastFailure().GetMessage()),
		}
	}
	if res.Progress != nil {
		p := res.GetProgress()
		s.Progress = &setup.Progress{
			Step:         p.GetStep(),
			ChangesDone:  p.GetChangesDone(),
			ChangesTotal: p.GetChangesTotal(),
		}
	}
	return s, nil
}

// failureReason maps a failed clone's reason. One the editor does not know,
// REASON_UNSPECIFIED included, is [setup.Internal].
func failureReason(r setuppb.Reason) setup.Reason {
	switch r {
	case setuppb.Reason_REASON_CONFIG:
		return setup.Config
	case setuppb.Reason_REASON_AUTH:
		return setup.Auth
	case setuppb.Reason_REASON_OFFLINE:
		return setup.Offline
	case setuppb.Reason_REASON_NOT_FOUND:
		return setup.NotFound
	case setuppb.Reason_REASON_REMOTE:
		return setup.Remote
	case setuppb.Reason_REASON_TIMEOUT:
		return setup.Timeout
	case setuppb.Reason_REASON_CLONE:
		return setup.Clone
	case setuppb.Reason_REASON_INTERRUPTED:
		return setup.Interrupted
	}
	return setup.Internal
}

// projectURL parses a project URL the sidecar sent with
// [repo.ParseRemoteURL]. One it refuses is [setup.Internal]; the error never
// repeats the URL.
func projectURL(op, raw string) (repo.ProjectURL, error) {
	u, err := repo.ParseRemoteURL(raw)
	if err != nil {
		return repo.ProjectURL{}, &setup.Error{
			Op:      op,
			Reason:  setup.Internal,
			Message: "the sidecar sent a project URL the editor can't use",
			Err:     err,
		}
	}
	return u, nil
}

// decodeSetup turns a failed setup call's error into a classified
// [*setup.Error] with the given op (sidecar design §12.2, §12.8). It never
// panics and logs nothing.
//
// A status whose message starts "atomicd:<REASON>: " has that reason, and
// its Message is the text after the prefix, whatever the status's code: the
// sidecar answered, so UNAVAILABLE with "atomicd:OFFLINE: " is
// [setup.Offline], not [setup.Unavailable]. A prefix whose reason the editor
// does not know is [setup.Internal]. Without a prefix, gRPC's Unavailable,
// which a dial failure also surfaces as, is [setup.Unavailable],
// DeadlineExceeded is [setup.Timeout], and anything else is
// [setup.Internal], with the whole status message as Message. An error that
// is not a status is [setup.Timeout] when it is the context's deadline, and
// [setup.Internal] otherwise.
//
// Every URL in Message is redacted, as [decode] does.
func decodeSetup(op string, err error) *setup.Error {
	e := &setup.Error{Op: op, Reason: setup.Internal, Err: err}
	if err == nil {
		return e
	}
	st, ok := status.FromError(err)
	if !ok {
		e.Message = redactURLs(err.Error())
		if errors.Is(err, context.DeadlineExceeded) {
			e.Reason = setup.Timeout
		}
		return e
	}
	e.Message = st.Message()
	if m := reasonedMessage.FindStringSubmatch(st.Message()); m != nil {
		e.Message = m[2]
		if r, ok := prefixReasons[m[1]]; ok {
			e.Reason = r
		}
	} else {
		switch st.Code() {
		case codes.Unavailable:
			e.Reason = setup.Unavailable
		case codes.DeadlineExceeded:
			e.Reason = setup.Timeout
		}
	}
	e.Message = redactURLs(e.Message)
	return e
}

// setupInternal is a setup call that succeeded with a response the client
// cannot use. Its message says why, for the UI.
func setupInternal(op, message string) *setup.Error {
	return &setup.Error{Op: op, Reason: setup.Internal, Message: message}
}
