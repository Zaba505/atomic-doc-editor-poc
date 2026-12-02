package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"time"

	"github.com/z5labs/bedrock"
	"github.com/z5labs/bedrock/config"
	"github.com/z5labs/humus/http/httpserver"
)

// Settings are the editor's settings, read from the DOCEDIT_* environment
// variables by [ReadSettings] (design §6, sidecar design §6 and §12.8).
//
// No setting names the project: the sidecar's working copy holds it, and
// its origin is the project the editor shows. DOCEDIT_PROJECT_URL is no
// longer read, so a stack that still sets it starts all the same.
type Settings struct {
	WorkDir        string              // DOCEDIT_WORKDIR: absolute and clean
	Socket         string              // DOCEDIT_ATOMICD_SOCKET: absolute
	SidecarWait    time.Duration       // DOCEDIT_SIDECAR_WAIT: how long startup waits for the sidecar to answer
	MaxFileBytes   int64               // DOCEDIT_MAX_FILE_BYTES
	RPCTimeout     time.Duration       // DOCEDIT_RPC_TIMEOUT
	PushTimeout    time.Duration       // DOCEDIT_PUSH_TIMEOUT
	RequestTimeout time.Duration       // DOCEDIT_REQUEST_TIMEOUT
	Port           string              // DOCEDIT_ADDR's port
	LinkAddr       string              // the host:port the startup link names: DOCEDIT_ADDR, or 127.0.0.1:<port> when its host is unspecified
	CertHosts      []string            // the certificate's names (D12)
	HTTP           httpserver.Settings // Addr and the server limits; TLS stays nil until Init (#31)
}

const (
	defaultAddr = "127.0.0.1:8443"

	minFileBytes = 1 << 10
	maxFileBytes = 10 << 20
)

// ReadSettings reads the editor's settings from env, and from files only to
// resolve a relative DOCEDIT_WORKDIR.
//
// Every problem is reported at once: the error is the errors.Join of one
// *config.Error per failing variable, named after it, so it renders one
// "config NAME: ..." line each and humus exits 78. A check that spans two
// variables runs only when both read cleanly, so no variable is named twice.
func ReadSettings(ctx context.Context, env bedrock.Environment, files Files) (Settings, error) {
	duration := func(name string) config.Value[time.Duration] {
		return config.Env(env, name).Parse(time.ParseDuration)
	}
	positive := func(name string, d time.Duration) config.Value[time.Duration] {
		return duration(name).Default(d).Validate(checkPositive)
	}

	s, err := config.Struct(func(r *config.Resolver) Settings {
		// The bound keeps the derived write timeout, push + 1m, from
		// overflowing.
		push := r.Get(succeeded(positive("DOCEDIT_PUSH_TIMEOUT", 5*time.Minute).Validate(checkPushBound)))

		write := duration("DOCEDIT_WRITE_TIMEOUT").Validate(httpserver.CheckWriteTimeout)
		var writeTimeout time.Duration
		if push.ok {
			// Both inputs of the derived default and of the comparison
			// read cleanly.
			writeTimeout = r.Get(write.Default(push.v + time.Minute).Validate(longerThanPush(push.v)))
		} else {
			// DOCEDIT_PUSH_TIMEOUT is already reported: check only what
			// DOCEDIT_WRITE_TIMEOUT can say about itself.
			r.Get(write.Default(0))
		}

		// DOCEDIT_ADDR's host may be unspecified only when
		// DOCEDIT_ALLOW_UNSPECIFIED_ADDR says so (sidecar design SD14).
		allow := r.Get(succeeded(config.Env(env, "DOCEDIT_ALLOW_UNSPECIFIED_ADDR").Parse(strconv.ParseBool).Default(false)))
		addr := config.Env(env, "DOCEDIT_ADDR").Default(defaultAddr)
		http := httpserver.DefaultSettings()
		if allow.ok {
			http.Addr = r.Get(addr.Validate(checkAddr(allow.v)))
		} else {
			// DOCEDIT_ALLOW_UNSPECIFIED_ADDR is already reported: check
			// only what DOCEDIT_ADDR can say about itself.
			http.Addr = r.Get(addr.Validate(checkAddr(true)))
		}
		http.ReadHeaderTimeout = r.Get(duration("DOCEDIT_READ_HEADER_TIMEOUT").Default(2 * time.Second).Validate(httpserver.CheckReadHeaderTimeout))
		http.ReadTimeout = r.Get(duration("DOCEDIT_READ_TIMEOUT").Default(30 * time.Second).Validate(httpserver.CheckReadTimeout))
		http.WriteTimeout = writeTimeout
		http.IdleTimeout = r.Get(duration("DOCEDIT_IDLE_TIMEOUT").Default(120 * time.Second).Validate(httpserver.CheckIdleTimeout))
		http.MaxHeaderBytes = r.Get(config.Env(env, "DOCEDIT_MAX_HEADER_BYTES").Parse(strconv.Atoi).Default(1 << 20).Validate(httpserver.CheckMaxHeaderBytes))

		return Settings{
			WorkDir:        r.Get(config.Env(env, "DOCEDIT_WORKDIR").Parse(workDir(files))),
			Socket:         r.Get(config.Env(env, "DOCEDIT_ATOMICD_SOCKET").Validate(checkAbsolute)),
			SidecarWait:    r.Get(positive("DOCEDIT_SIDECAR_WAIT", 60*time.Second)),
			MaxFileBytes:   r.Get(config.Env(env, "DOCEDIT_MAX_FILE_BYTES").Parse(config.ParseInt64).Default(1 << 20).Validate(checkFileBytes)),
			RPCTimeout:     r.Get(positive("DOCEDIT_RPC_TIMEOUT", 60*time.Second)),
			PushTimeout:    push.v,
			RequestTimeout: r.Get(duration("DOCEDIT_REQUEST_TIMEOUT").Default(60 * time.Second).Validate(checkRequestTimeout)),
			HTTP:           http,
		}
	}).Read(ctx)
	if err != nil {
		return Settings{}, err
	}

	// DOCEDIT_ADDR passed checkAddr, so it splits and its host is
	// localhost, a loopback IP or, when allowed, the unspecified address.
	host, port, _ := net.SplitHostPort(s.HTTP.Addr)
	s.Port = port
	s.LinkAddr = s.HTTP.Addr
	if isUnspecifiedHost(host) {
		s.LinkAddr = net.JoinHostPort("127.0.0.1", port)
	}
	s.CertHosts = certHosts(host)
	return s, nil
}

// read is a value and whether it was read cleanly. A failed Resolver.Get
// returns the zero read, whose ok is false, so a Struct's build can tell a
// failed value from a zero one.
type read[T any] struct {
	v  T
	ok bool
}

// succeeded returns a Value that reads v and marks it as read cleanly.
func succeeded[T any](v config.Value[T]) config.Value[read[T]] {
	return v.Parse(func(t T) (read[T], error) { return read[T]{v: t, ok: true}, nil })
}

// workDir makes a DOCEDIT_WORKDIR value absolute and clean. Getwd is called
// only for a relative value.
func workDir(files Files) func(string) (string, error) {
	return func(v string) (string, error) {
		if v == "" {
			return "", errors.New("must not be empty")
		}
		if !filepath.IsAbs(v) {
			wd, err := files.Getwd()
			if err != nil {
				return "", fmt.Errorf("%q is relative and the working directory is unknown: %w", v, err)
			}
			v = filepath.Join(wd, v)
		}
		return filepath.Clean(v), nil
	}
}

func checkPositive(d time.Duration) error {
	if d <= 0 {
		return errors.New("must be greater than 0")
	}
	return nil
}

// maxPushTimeout is the longest push timeout whose derived write timeout,
// one minute longer, is still a time.Duration.
const maxPushTimeout = time.Duration(math.MaxInt64) - time.Minute

func checkPushBound(d time.Duration) error {
	if d > maxPushTimeout {
		return fmt.Errorf("must be at most %s", maxPushTimeout)
	}
	return nil
}

func checkAbsolute(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%q is not an absolute path", p)
	}
	return nil
}

func checkFileBytes(n int64) error {
	if n < minFileBytes || n > maxFileBytes {
		return fmt.Errorf("must be from %d to %d bytes", minFileBytes, maxFileBytes)
	}
	return nil
}

func checkRequestTimeout(d time.Duration) error {
	if d < time.Second || d%time.Second != 0 {
		return errors.New("must be a whole number of seconds, at least 1s")
	}
	return nil
}

// checkAddr returns the check of DOCEDIT_ADDR. It accepts a host:port that
// httpserver can listen on, whose host is localhost or a loopback IP literal,
// or, when allowUnspecified is true, the unspecified address 0.0.0.0 or ::,
// and whose port is not 0.
func checkAddr(allowUnspecified bool) func(string) error {
	return func(addr string) error {
		if err := httpserver.CheckAddr(addr); err != nil {
			return err
		}
		host, port, _ := net.SplitHostPort(addr)
		switch {
		case isLoopbackHost(host):
		case allowUnspecified && isUnspecifiedHost(host):
		case isUnspecifiedHost(host):
			return fmt.Errorf("%q is the unspecified address: the host must be localhost or a loopback IP unless DOCEDIT_ALLOW_UNSPECIFIED_ADDR is true", addr)
		default:
			return fmt.Errorf("%q is not a loopback address: the host must be localhost or a loopback IP", addr)
		}
		if n, _ := strconv.ParseUint(port, 10, 16); n == 0 {
			return fmt.Errorf("%q has port 0: name the port to listen on", addr)
		}
		return nil
	}
}

// isLoopbackHost reports whether host is exactly localhost, or an IP literal
// without a zone that is a loopback address.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.IsLoopback()
}

// isUnspecifiedHost reports whether host is an IP literal without a zone
// that is the unspecified address, 0.0.0.0 or ::.
func isUnspecifiedHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.IsUnspecified()
}

// certHosts is the certificate's names for a listen host that passed
// checkAddr: localhost and 127.0.0.1, plus the host when it is another
// loopback IP. The unspecified address is never a name: the link uses
// 127.0.0.1 instead.
func certHosts(host string) []string {
	hosts := []string{"localhost", "127.0.0.1"}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.IsUnspecified() {
		return hosts
	}
	if s := ip.String(); s != "127.0.0.1" {
		hosts = append(hosts, s)
	}
	return hosts
}

// longerThanPush checks that a write timeout outlasts the push timeout, so
// that a push's response can still be written.
func longerThanPush(push time.Duration) func(time.Duration) error {
	return func(write time.Duration) error {
		if write <= push {
			return fmt.Errorf("%s must be longer than DOCEDIT_PUSH_TIMEOUT (%s)", write, push)
		}
		return nil
	}
}
