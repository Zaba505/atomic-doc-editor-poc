package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/z5labs/bedrock"
	"github.com/z5labs/bedrock/config"
	"github.com/z5labs/humus/http/httpserver"

	"github.com/Zaba505/atomic-doc-editor-poc/internal/atomiccli"
	"github.com/Zaba505/atomic-doc-editor-poc/internal/repo"
)

// Settings are the editor's settings, read from the DOCEDIT_* environment
// variables by [ReadSettings] (design §6).
type Settings struct {
	Project        repo.ProjectURL     // DOCEDIT_PROJECT_URL
	WorkDir        string              // DOCEDIT_WORKDIR: absolute and clean
	View           string              // DOCEDIT_VIEW
	Atomic         string              // DOCEDIT_ATOMIC, or atomic found on PATH
	Identity       string              // DOCEDIT_IDENTITY; "" when unset
	Home           string              // HOME
	MaxFileBytes   int64               // DOCEDIT_MAX_FILE_BYTES
	CLITimeout     time.Duration       // DOCEDIT_CLI_TIMEOUT
	PushTimeout    time.Duration       // DOCEDIT_PUSH_TIMEOUT
	CloneTimeout   time.Duration       // DOCEDIT_CLONE_TIMEOUT
	RequestTimeout time.Duration       // DOCEDIT_REQUEST_TIMEOUT
	Port           string              // DOCEDIT_ADDR's port
	CertHosts      []string            // the certificate's names (D12)
	HTTP           httpserver.Settings // Addr and the server limits; TLS stays nil until Init (#31)
}

// SettingsFiles is what ReadSettings needs of a filesystem: the working
// directory, for a relative DOCEDIT_WORKDIR, and Stat, for the atomic
// binary.
type SettingsFiles interface {
	Getwd() (string, error)
	Stat(name string) (fs.FileInfo, error)
}

const (
	defaultAddr = "127.0.0.1:8443"

	minFileBytes = 1 << 10
	maxFileBytes = 10 << 20
)

// viewName is the shape of DOCEDIT_VIEW.
var viewName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ReadSettings reads the editor's settings from env, and from files only to
// resolve a relative DOCEDIT_WORKDIR and to check the atomic binary.
//
// Every problem is reported at once: the error is the errors.Join of one
// *config.Error per failing variable, named after it, so it renders one
// "config NAME: ..." line each and humus exits 78. A check that spans two
// variables runs only when both read cleanly, so no variable is named twice.
func ReadSettings(ctx context.Context, env bedrock.Environment, files SettingsFiles) (Settings, error) {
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

		http := httpserver.DefaultSettings()
		http.Addr = r.Get(config.Env(env, "DOCEDIT_ADDR").Default(defaultAddr).Validate(checkAddr))
		http.ReadHeaderTimeout = r.Get(duration("DOCEDIT_READ_HEADER_TIMEOUT").Default(2 * time.Second).Validate(httpserver.CheckReadHeaderTimeout))
		http.ReadTimeout = r.Get(duration("DOCEDIT_READ_TIMEOUT").Default(30 * time.Second).Validate(httpserver.CheckReadTimeout))
		http.WriteTimeout = writeTimeout
		http.IdleTimeout = r.Get(duration("DOCEDIT_IDLE_TIMEOUT").Default(120 * time.Second).Validate(httpserver.CheckIdleTimeout))
		http.MaxHeaderBytes = r.Get(config.Env(env, "DOCEDIT_MAX_HEADER_BYTES").Parse(strconv.Atoi).Default(1 << 20).Validate(httpserver.CheckMaxHeaderBytes))

		return Settings{
			Project:        r.Get(config.Env(env, "DOCEDIT_PROJECT_URL").Parse(repo.ParseProjectURL)),
			WorkDir:        r.Get(config.Env(env, "DOCEDIT_WORKDIR").Parse(workDir(files))),
			View:           r.Get(config.Env(env, "DOCEDIT_VIEW").Default("dev").Validate(checkView)),
			Atomic:         r.Get(atomicBinary(env, files)),
			Identity:       r.Get(config.Env(env, "DOCEDIT_IDENTITY").Validate(checkIdentity).Default("")),
			Home:           r.Get(config.Env(env, "HOME").Validate(checkAbsolute)),
			MaxFileBytes:   r.Get(config.Env(env, "DOCEDIT_MAX_FILE_BYTES").Parse(config.ParseInt64).Default(1 << 20).Validate(checkFileBytes)),
			CLITimeout:     r.Get(positive("DOCEDIT_CLI_TIMEOUT", 60*time.Second)),
			PushTimeout:    push.v,
			CloneTimeout:   r.Get(positive("DOCEDIT_CLONE_TIMEOUT", 15*time.Minute)),
			RequestTimeout: r.Get(duration("DOCEDIT_REQUEST_TIMEOUT").Default(60 * time.Second).Validate(checkRequestTimeout)),
			HTTP:           http,
		}
	}).Read(ctx)
	if err != nil {
		return Settings{}, err
	}

	// DOCEDIT_ADDR passed checkAddr, so it splits and its host is
	// localhost or a loopback IP.
	host, port, _ := net.SplitHostPort(s.HTTP.Addr)
	s.Port = port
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
func workDir(files SettingsFiles) func(string) (string, error) {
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

// atomicBinary is DOCEDIT_ATOMIC, which must be absolute and exist, or when
// it is unset, atomic found on PATH. Every error is named DOCEDIT_ATOMIC.
func atomicBinary(env bedrock.Environment, files SettingsFiles) config.Value[string] {
	return config.Env(env, "PATH").Default("").FlatMap(func(path string) config.Value[string] {
		return config.Env(env, "DOCEDIT_ATOMIC").
			Validate(func(bin string) error {
				if err := checkAbsolute(bin); err != nil {
					return err
				}
				if _, err := files.Stat(bin); err != nil {
					return err
				}
				return nil
			}).
			// An empty DOCEDIT_ATOMIC fails the check above, so "" here
			// means it is unset.
			Default("").
			Parse(func(bin string) (string, error) {
				if bin != "" {
					return bin, nil
				}
				found, err := atomiccli.LookPath(path, "atomic", files.Stat)
				if errors.Is(err, atomiccli.ErrNotFound) {
					return "", notOnPath{path: path, err: err}
				}
				return found, err
			})
	})
}

// notOnPath is the §3.3 error for an atomic that LookPath could not find. It
// still matches atomiccli.ErrNotFound.
type notOnPath struct {
	path string
	err  error
}

func (e notOnPath) Error() string {
	return "atomic not found on PATH (" + e.path + "); install atomic 0.22.x or set DOCEDIT_ATOMIC"
}

func (e notOnPath) Unwrap() error { return e.err }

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

func checkView(v string) error {
	if !viewName.MatchString(v) {
		return errors.New("must be 1 to 100 of A-Z, a-z, 0-9, '.', '_' and '-', starting with a letter or digit")
	}
	return nil
}

func checkIdentity(v string) error {
	switch {
	case v == "":
		return errors.New("must not be empty when set")
	case strings.HasPrefix(v, "-"):
		return errors.New("must not start with '-'")
	case strings.ContainsFunc(v, unicode.IsControl):
		return errors.New("must not contain control characters")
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

// checkAddr accepts a host:port that httpserver can listen on, whose host is
// localhost or a loopback IP literal, and whose port is not 0.
func checkAddr(addr string) error {
	if err := httpserver.CheckAddr(addr); err != nil {
		return err
	}
	host, port, _ := net.SplitHostPort(addr)
	if !isLoopbackHost(host) {
		return fmt.Errorf("%q is not a loopback address: the host must be localhost or a loopback IP", addr)
	}
	if n, _ := strconv.ParseUint(port, 10, 16); n == 0 {
		return fmt.Errorf("%q has port 0: name the port to listen on", addr)
	}
	return nil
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

// certHosts is the certificate's names for a listen host that passed
// checkAddr: localhost and 127.0.0.1, plus the host when it is another
// loopback IP.
func certHosts(host string) []string {
	hosts := []string{"localhost", "127.0.0.1"}
	ip, err := netip.ParseAddr(host)
	if err != nil {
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
