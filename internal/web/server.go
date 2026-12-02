package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
)

// maxBody caps a request's body, as the mod socket's own cap does.
const maxBody = 1 << 20

// contentSecurityPolicy lets the page load only its own files and images
// from itself or data: URLs, and forbids framing, a base tag and any form
// post elsewhere. The markup has no inline script and no style attribute,
// so nothing needs 'unsafe-inline'.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// originRule is the origin a listener serves, as guard enforces it: the
// scheme and the host with the scheme's default port dropped, in lower case,
// so https://loom.example.com and https://loom.example.com:443 are one.
type originRule struct {
	scheme string
	host   string
}

// parseOrigin reads the configured origin: scheme://host[:port] with no
// user, path, query or fragment. The model validates the same shape before it
// stores one; a value that fails here serves nothing rather than anything.
func parseOrigin(raw string) (originRule, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return originRule{}, fmt.Errorf("the origin %q is not scheme://host[:port]", raw)
	}
	return originRule{scheme: u.Scheme, host: hostKey(u.Scheme, u.Host)}, nil
}

// hostKey is hostport in lower case with scheme's default port dropped.
func hostKey(scheme, hostport string) string {
	hostport = strings.ToLower(hostport)
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port != defaultPort(scheme) {
		return hostport
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// defaultPort is the port a URL of scheme names when it names none.
func defaultPort(scheme string) string {
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// allowsHost reports whether a request's Host header names the origin's
// host. The tunnel passes the Host the phone asked for, and a rebound DNS
// name arrives with its own.
func (o originRule) allowsHost(host string) bool {
	return host != "" && hostKey(o.scheme, host) == o.host
}

// allowsOrigin reports whether an Origin header is the origin itself:
// browsers send the scheme, host and port alone, so a path, a user or a
// query means it is not one.
func (o originRule) allowsOrigin(header string) bool {
	u, err := url.Parse(header)
	if err != nil || u.Scheme != o.scheme || u.Host == "" ||
		u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return hostKey(u.Scheme, u.Host) == o.host
}

// originSet is the origins a listener serves: the configured one and, when the
// listener's address has one, its local origin (core.LocalOrigin). A Host or
// an Origin header is accepted when any member accepts it and refused
// otherwise, so a member added here is a name every route answers to.
type originSet []originRule

// originsFor is the set for a listener bound to addr: configured, and the
// local origin http://loom.localhost:<port> when addr is 127.0.0.1:<port> or
// [::1]:<port>, which is not added twice when configured is it. Another
// address has no local origin, and its set is the configured origin alone;
// bind has checked the address by then.
func originsFor(configured originRule, addr string) originSet {
	set := originSet{configured}
	local, err := core.LocalOrigin(addr)
	if err != nil {
		return set
	}
	if rule, err := parseOrigin(local); err == nil && rule != configured {
		set = append(set, rule)
	}
	return set
}

// allowsHost reports whether a request's Host header names a member's host.
func (s originSet) allowsHost(host string) bool {
	for _, rule := range s {
		if rule.allowsHost(host) {
			return true
		}
	}
	return false
}

// allowsOrigin reports whether an Origin header is a member itself.
func (s originSet) allowsOrigin(header string) bool {
	for _, rule := range s {
		if rule.allowsOrigin(header) {
			return true
		}
	}
	return false
}

// setSecurityHeaders sets the headers every answer of either listener carries:
// the Content-Security-Policy, nosniff and no referrer.
func setSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

// guard is the door every route stands behind. It sets the security headers
// on every answer, refuses a Host that is not a member of the origin set's
// (421: DNS rebinding), refuses any request but a GET or HEAD without exactly
// one Origin header that is a member (403: a cross-site post; a path under
// /api/v1/worker/ is exempt, a worker being no browser: isWorkerPath), and
// caps the body at maxBody. With no origin set (no listener runs) it refuses
// everything. It hands next the ResponseWriter it was given, unwrapped, so a
// stream flushes through http.NewResponseController.
func (l *Layer) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w.Header())
		rule := l.rule.Load()
		if rule == nil || !rule.allowsHost(r.Host) {
			writeError(w, http.StatusMisdirectedRequest, "this is not the host loom serves")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !isWorkerPath(r.URL.EscapedPath()) {
			if origins := r.Header.Values("Origin"); len(origins) != 1 || !rule.allowsOrigin(origins[0]) {
				writeError(w, http.StatusForbidden, "the request does not come from loom's origin")
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// workerPathPrefix is the path every worker route lives under. A worker sends
// no cookie and no Origin, and its routes authenticate by bearer token
// (workerAuthed, or the join and binary handlers themselves), which a
// cross-site page cannot set and a cross-site form cannot carry.
const workerPathPrefix = "/api/v1/worker/"

// isWorkerPath reports whether p, a request's escaped path, is under
// workerPathPrefix once cleaned, as the mux cleans the escaped path before it
// routes: "/api/v1/worker/../pair" is the pair route and keeps its Origin
// check, and so does an encoded climb ("/api/v1/sessions/..%2Fworker%2Fx"),
// which the mux does not clean and routes as the route it names.
func isWorkerPath(p string) bool {
	return strings.HasPrefix(path.Clean(p), workerPathPrefix)
}

const (
	// readHeaderTimeout and idleTimeout bound a connection that is slow to
	// ask or idle after an answer. There is no read or write timeout: a
	// stream stays open for hours and pings instead.
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
)

// webKey is the settings a listener is bound for: bind's argument. When to
// bind is the view's Rev (applyWeb), not a comparison of keys.
type webKey struct{ listen, origin string }

// errLayerClosed is bind's answer once the layer has closed or failed: it
// binds nothing after that.
var errLayerClosed = errors.New("the web layer is closed")

// bind makes the listener match key and returns the address it listens on,
// "" when key turns the web off. The old listener closes first, which ends
// every stream. An address that is not a loopback IP literal and port, an
// origin guard cannot enforce, and a listen that fails all leave nothing
// listening and are errors: the layer falls back to no address.
func (l *Layer) bind(key webKey) (string, error) {
	l.bindMu.Lock()
	defer l.bindMu.Unlock()
	if l.closed {
		return "", errLayerClosed
	}
	l.unbindLocked()
	if key.listen == "" {
		return "", nil
	}
	// The model's own rule: a loopback IP literal and a port from 1 to 65535.
	if err := core.ValidateWebListen(key.listen); err != nil {
		return "", err
	}
	rule, err := parseOrigin(key.origin)
	if err != nil {
		return "", err
	}
	ln, err := net.Listen("tcp", key.listen)
	if err != nil {
		return "", err
	}
	origins := originsFor(rule, ln.Addr().String())
	l.ln = ln
	l.srv = &http.Server{
		Handler:           l.guard(l.mux()),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.For("web").Handler(), slog.LevelWarn),
	}
	l.rule.Store(&origins)
	go l.serve(l.srv, ln)
	return ln.Addr().String(), nil
}

// unbindLocked closes the running listener and every connection on it. The
// rule goes first, so a request on a connection about to close is refused
// (and a terminal slot is no longer reserved: reserve reads the rule), then
// the terminals' part ends every slot as the listener stopping, since
// http.Server.Close does not track a hijacked connection. l.bindMu is held;
// endAll never blocks.
func (l *Layer) unbindLocked() {
	l.rule.Store(nil)
	l.terms.endAll(termEndStopping)
	l.workerConns.endAll(workerEndStopping)
	if l.srv != nil {
		_ = l.srv.Close()
		l.srv = nil
	}
	l.ln = nil
}

// shutListener closes the listener for good: bind binds nothing after it.
func (l *Layer) shutListener() {
	l.bindMu.Lock()
	defer l.bindMu.Unlock()
	l.closed = true
	l.unbindLocked()
	l.closeIntegration()
}

// phoneDown is a phone listener's serve that stopped by itself: its server, to
// tell a stale one from the current, and why.
type phoneDown struct {
	srv *http.Server
	err error
}

// serve serves ln until it closes. A listener that stops on its own is told
// to the drain (phoneDown), which unbinds and reports it; serve reports
// nothing itself, so its report is ordered with every bind's, and it never
// blocks the layer's stop.
func (l *Layer) serve(srv *http.Server, ln net.Listener) {
	defer l.recoverPanic("listener")
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		select {
		case l.phoneDown <- phoneDown{srv: srv, err: err}:
		case <-l.done:
		}
	}
}

// applyPhoneDown is the drain's case for a phone listener that stopped by
// itself. A serve of a server that is no longer the current one is stale and
// does nothing; otherwise the listener is unbound as a rebind would (the rule
// goes, the terminals and workers end) and the stop reported, here on the
// drain and in turn with applyWeb, so it cannot land after a later bind's
// WebServing. The layer, the hub and the integration listener go on, and a
// later ConfigureWeb binds again.
func (l *Layer) applyPhoneDown(d phoneDown) {
	l.bindMu.Lock()
	if l.srv != d.srv {
		l.bindMu.Unlock()
		return
	}
	l.unbindLocked()
	l.bindMu.Unlock()
	l.report("", fmt.Errorf("the listener stopped: %w", d.err))
	l.reported = true
}
