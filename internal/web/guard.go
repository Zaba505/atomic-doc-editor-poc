package web

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/z5labs/humus/hypermedia"
)

// errNoSession is wrapped in the session's 403 RequestError, so ErrorPage
// can tell the user how to get a session.
var errNoSession = errors.New("web: the request has no session")

// errNotHTMX is wrapped in the 400 RequestError of a change that htmx
// didn't send (D17).
var errNotHTMX = errors.New("web: a request that changes something must come from htmx")

// errCrossOrigin is wrapped in the cross-origin check's 403 RequestError.
var errCrossOrigin = errors.New("web: cross-origin request refused")

// errSetupNotFinished is wrapped in the 409 RequestError setup mode answers
// to a change sent to an editor route (sidecar design §12.8).
var errSetupNotFinished = errors.New("web: setup isn't finished")

// setupNotFinishedMessage is what that 409 tells the user.
const setupNotFinishedMessage = "setup isn't finished"

// noSessionMessage is what the session's 403 tells the user to do.
const noSessionMessage = "open the link printed in the terminal where atomic-doc-editor is running"

// contentSecurityPolicy is the policy of every response inside the session
// check (design §8.1).
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// tokenParam is the query parameter of the session exchange.
const tokenParam = "token"

// tokenLen is the length of Options.Token in bytes.
const tokenLen = 32

// TokenText is token as it appears in ?token= and in the session cookie:
// lower-case hex.
func TokenText(token []byte) string {
	return hex.EncodeToString(token)
}

// cookieName is the session cookie's name for port.
func cookieName(port string) string {
	return "__Host-docedit-" + port
}

// validPort reports whether port is a decimal number from 1 to 65535,
// written without a sign or leading zeros, so that it compares equal to the
// port of a Host header naming the same port.
func validPort(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

// bodyLimit is the request body limit for maxFileBytes: twice it, for a
// multipart form's CRLFs, plus 64 KiB for the rest of the form (§8.1). It
// saturates rather than overflow.
func bodyLimit(maxFileBytes int64) int64 {
	const slack = 64 << 10
	if maxFileBytes > (math.MaxInt64-slack)/2 {
		return math.MaxInt64
	}
	return 2*maxFileBytes + slack
}

// guard wraps site in design §8.1's middleware, outermost first: onlyHost,
// session, cross-origin protection, the body limit, the security headers
// and the htmx check. o must already be valid.
func guard(o Options, site http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(denyCrossOrigin))

	var h http.Handler = htmxOnly{next: site}
	h = securityHeaders{next: h}
	h = http.MaxBytesHandler(h, bodyLimit(o.MaxFileBytes))
	h = cop.Handler(h)
	h = session{cookie: cookieName(o.Port), token: []byte(TokenText(o.Token)), next: h}
	return onlyHost{port: o.Port, next: h}
}

// onlyHost answers 421 to a request whose Host isn't localhost or a
// loopback IP literal on port, so a DNS-rebinding page never reaches the
// editor.
type onlyHost struct {
	port string
	next http.Handler
}

func (o onlyHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !o.allowed(r.Host) {
		http.Error(w, http.StatusText(http.StatusMisdirectedRequest), http.StatusMisdirectedRequest)
		return
	}
	o.next.ServeHTTP(w, r)
}

// allowed reports whether hostport names this editor: localhost, in any
// ASCII case, or a loopback IP literal, bracketed exactly when it is IPv6,
// on port.
func (o onlyHost) allowed(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port != o.port {
		return false
	}
	bracketed := strings.HasPrefix(hostport, "[")
	if !bracketed && asciiEqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" && addr.Is6() == bracketed && addr.IsLoopback()
}

// asciiEqualFold reports whether s and t are equal under ASCII case
// folding alone. strings.EqualFold folds Unicode too, so it would take
// "localhoſt" for "localhost".
func asciiEqualFold(s, t string) bool {
	if len(s) != len(t) {
		return false
	}
	for i := range len(s) {
		if lower(s[i]) != lower(t[i]) {
			return false
		}
	}
	return true
}

func lower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// session is D19's check. A GET whose query carries the token once sets
// the session cookie and is redirected to the same URL without it; every
// other request needs that cookie.
type session struct {
	cookie string
	token  []byte // TokenText of the run's token
	next   http.Handler
}

func (s session) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, tokens, found := splitToken(r.URL.RawQuery)
	if r.Method == http.MethodGet && len(tokens) == 1 && subtle.ConstantTimeCompare(tokens[0], s.token) == 1 {
		s.redirect(w, r, rest)
		return
	}
	if !s.hasCookie(r) {
		setSecurityHeaders(w.Header())
		errorPage(w, r, &hypermedia.RequestError{Status: http.StatusForbidden, Err: errNoSession})
		return
	}
	if found {
		// A token the exchange declined goes no further, so nothing inside
		// can record it with the URL.
		r = withQuery(r, rest)
	}
	s.next.ServeHTTP(w, r)
}

// splitToken returns query without its token keys, the decoded values of
// those keys, and whether it had any. A value that doesn't unescape counts
// as a key with no value that matches.
func splitToken(query string) (rest string, tokens [][]byte, found bool) {
	var kept []string
	for piece := range strings.SplitSeq(query, "&") {
		if piece == "" {
			continue
		}
		key, value, _ := strings.Cut(piece, "=")
		if k, err := url.QueryUnescape(key); err != nil || k != tokenParam {
			kept = append(kept, piece)
			continue
		}
		found = true
		v, err := url.QueryUnescape(value)
		if err != nil {
			v = ""
		}
		tokens = append(tokens, []byte(v))
	}
	return strings.Join(kept, "&"), tokens, found
}

// withQuery is a shallow copy of r whose URL and RequestURI carry query.
func withQuery(r *http.Request, query string) *http.Request {
	r2 := new(http.Request)
	*r2 = *r
	u := *r.URL
	u.RawQuery = query
	u.ForceQuery = false
	r2.URL = &u
	if r.RequestURI != "" {
		r2.RequestURI = u.RequestURI()
	}
	return r2
}

// redirect sets the session cookie and answers 303 to r's path with query.
// It writes no body, and so no HTML.
func (s session) redirect(w http.ResponseWriter, r *http.Request, query string) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookie,
		Value:    string(s.token),
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	loc := r.URL.EscapedPath()
	// A path of "//host" would be a redirect to another host.
	loc = "/" + strings.TrimLeft(loc, "/")
	if query != "" {
		loc += "?" + query
	}
	h := w.Header()
	h.Set("Location", loc)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusSeeOther)
}

// hasCookie reports whether r carries the session cookie with the token.
func (s session) hasCookie(r *http.Request) bool {
	for _, c := range r.CookiesNamed(s.cookie) {
		if subtle.ConstantTimeCompare([]byte(c.Value), s.token) == 1 {
			return true
		}
	}
	return false
}

// denyCrossOrigin answers a request the cross-origin check refused. It runs
// outside securityHeaders, so it sets them itself.
func denyCrossOrigin(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	errorPage(w, r, &hypermedia.RequestError{Status: http.StatusForbidden, Err: errCrossOrigin})
}

// securityHeaders sets §8.1's security headers on every response.
type securityHeaders struct {
	next http.Handler
}

func (s securityHeaders) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	s.next.ServeHTTP(w, r)
}

// setSecurityHeaders sets the content security policy, nosniff and the
// referrer policy on h. It never sets Strict-Transport-Security (§8.1).
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

// htmxOnly answers 400 to a request that isn't a GET or HEAD and whose
// HX-Request header isn't "true" (D17).
type htmxOnly struct {
	next http.Handler
}

func (x htmxOnly) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("HX-Request") != "true" {
		errorPage(w, r, &hypermedia.RequestError{Status: http.StatusBadRequest, Err: errNotHTMX})
		return
	}
	x.next.ServeHTTP(w, r)
}

// errorPage answers err with ErrorPage for a layer outside the Site. If
// ErrorPage fails before writing anything, the answer is a bare 500.
func errorPage(w http.ResponseWriter, r *http.Request, err error) {
	sw := &statusWatcher{w: w}
	if ErrorPage(sw, r, err) != nil && !sw.wrote {
		w.WriteHeader(http.StatusInternalServerError)
	}
}

// statusWatcher records whether a response has started.
type statusWatcher struct {
	w     http.ResponseWriter
	wrote bool
}

func (s *statusWatcher) Header() http.Header { return s.w.Header() }

func (s *statusWatcher) WriteHeader(status int) {
	s.wrote = true
	s.w.WriteHeader(status)
}

func (s *statusWatcher) Write(b []byte) (int, error) {
	s.wrote = true
	return s.w.Write(b)
}
