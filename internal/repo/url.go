package repo

import (
	"errors"
	"net/url"
	"strings"
)

// projectURLShape is the shape every ParseProjectURL error shows.
const projectURLShape = "https://<tenant>.atomic.storage/workspaces/<workspace>/projects/<project>[/code]"

// ProjectURL is a normalised Atomic project URL: https, a lower-case host
// (with its port, if it has one), no userinfo, query or fragment, and the
// path /workspaces/<w>/projects/<p>/code with the case of <w> and <p> kept.
//
// The zero value is not a project; its String is "".
type ProjectURL struct {
	host      string // lower case, with any port
	workspace string
	project   string
}

// ParseProjectURL parses s strictly, for DOCEDIT_PROJECT_URL. It accepts
// exactly https://<host>/workspaces/<w>/projects/<p>, with or without a final
// /code: the scheme in any case, a non-empty host (a port is kept), and <w>
// and <p> each one non-empty path segment. It refuses userinfo, a query, a
// fragment (even a bare '?' or '#'), a '%' anywhere in the path, a path
// segment holding a character a URL path would have to percent-encode, a
// trailing slash, and any other path.
//
// Every error says what is wrong and shows the expected shape. No error
// repeats any part of s.
//
// The accepted shape is UNVERIFIED against URLs copied from atomic.storage
// (design §6, risk R2). Step 2 of the manual checklist (#35) confirms it.
func ParseProjectURL(s string) (ProjectURL, error) {
	u, err := parseURL(s, true)
	if err != nil {
		return ProjectURL{}, errors.New("repo: project URL " + err.Error() + "; want " + projectURLShape)
	}
	return u, nil
}

// ParseRemoteURL parses a URL from `remote --verbose` output. It removes any
// userinfo, query and fragment, then applies the rules and normalisation of
// [ParseProjectURL]. Neither its result nor its error ever holds the userinfo.
func ParseRemoteURL(s string) (ProjectURL, error) {
	u, err := parseURL(s, false)
	if err != nil {
		return ProjectURL{}, errors.New("repo: remote URL " + err.Error() + "; want " + projectURLShape)
	}
	return u, nil
}

// String returns https://<host>/workspaces/<w>/projects/<p>/code, or "" for
// the zero value.
func (u ProjectURL) String() string {
	if u == (ProjectURL{}) {
		return ""
	}
	return "https://" + u.host + "/workspaces/" + u.workspace + "/projects/" + u.project + "/code"
}

// Equal reports whether u and o name the same project: whether their String
// values are equal.
func (u ProjectURL) Equal(o ProjectURL) bool {
	return u.String() == o.String()
}

// parseURL holds the rules both parsers share. strict refuses userinfo, a
// query and a fragment; otherwise they are removed.
//
// Its errors are fragments of a sentence and never contain s. In particular
// url.Parse's error, which echoes its whole input, is never returned.
func parseURL(s string, strict bool) (ProjectURL, error) {
	if s == "" {
		return ProjectURL{}, errors.New("is empty")
	}

	// The fragment is found in the raw string: url.Parse drops a bare '#'.
	if i := strings.IndexByte(s, '#'); i >= 0 {
		if strict {
			return ProjectURL{}, errors.New("has a fragment ('#')")
		}
		s = s[:i]
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		if strict {
			return ProjectURL{}, errors.New("has a query ('?')")
		}
		s = s[:i]
	}

	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return ProjectURL{}, errors.New("does not start with https://")
	}
	if !strings.EqualFold(scheme, "https") {
		return ProjectURL{}, errors.New("has a scheme other than https")
	}

	authority, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		authority, path = rest[:i], rest[i:]
	}
	// Userinfo is cut off here, before url.Parse sees it, so that no error
	// can carry a password, however badly it is escaped.
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		if strict {
			return ProjectURL{}, errors.New("has userinfo (a name or password before '@')")
		}
		authority = authority[i+1:]
	}
	if authority == "" {
		return ProjectURL{}, errors.New("has no host")
	}
	if strings.ContainsRune(authority, '%') {
		return ProjectURL{}, errors.New("has a '%' in its host")
	}
	if strings.ContainsRune(path, '%') {
		return ProjectURL{}, errors.New("has a '%' in its path")
	}

	u, err := url.Parse("https://" + authority + path)
	if err != nil {
		return ProjectURL{}, errors.New("is not a valid URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ProjectURL{}, errors.New("is not a valid URL")
	}
	// u.Host holds the port too, so ":8443" alone is not a host.
	if u.Hostname() == "" {
		return ProjectURL{}, errors.New("has no host")
	}
	// An empty port ("host:") names the default port; drop the colon so
	// that it normalises to the same project as the bare host.
	host := strings.TrimSuffix(u.Host, ":")

	w, p, err := parseProjectPath(u.Path)
	if err != nil {
		return ProjectURL{}, err
	}
	return ProjectURL{host: strings.ToLower(host), workspace: w, project: p}, nil
}

// parseProjectPath splits /workspaces/<w>/projects/<p>[/code].
func parseProjectPath(path string) (workspace, project string, err error) {
	errPath := errors.New("has a path other than /workspaces/<workspace>/projects/<project>[/code]")

	rest, ok := strings.CutPrefix(path, "/")
	if !ok {
		return "", "", errPath
	}
	segs := strings.Split(rest, "/")
	switch {
	case len(segs) == 4:
	case len(segs) == 5 && segs[4] == "code":
	default:
		return "", "", errPath
	}
	if segs[0] != "workspaces" || segs[2] != "projects" {
		return "", "", errPath
	}
	workspace, project = segs[1], segs[3]
	if workspace == "" || project == "" {
		return "", "", errors.New("has an empty workspace or project")
	}
	if url.PathEscape(workspace) != workspace || url.PathEscape(project) != project {
		return "", "", errors.New("has a workspace or project holding a character a URL path must percent-encode")
	}
	return workspace, project, nil
}
