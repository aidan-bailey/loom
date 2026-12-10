package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
)

// The integration listener serves server-to-server callers (Weaver): the routes
// flagged spec.integration, behind a bearer token the owner minted with
// `loom integration token add`. A browser never attaches a bearer on its own,
// so the listener checks no Host and no Origin; a device cookie on it is a 400.

const (
	msgIntegrationCookie = "an integration route takes no cookie"
	msgIntegrationToken  = "this token is not valid"

	// integrationCallerPrefix starts the key an integration caller carries as the
	// handler's device. A device name holds no control character, so no device
	// can share a key that starts with a NUL byte.
	integrationCallerPrefix = "\x00integration:"
)

// integrationCaller is the key a handler sees as its device for the
// integration token called name.
func integrationCaller(name string) string { return integrationCallerPrefix + name }

// callerToken is the token name an integration caller's key holds, and false
// for a device name and for "".
func callerToken(device string) (string, bool) {
	name, ok := strings.CutPrefix(device, integrationCallerPrefix)
	if !ok || name == "" {
		return "", false
	}
	return name, true
}

// integrationGuard is the integration listener's door: it sets the security
// headers and caps the body at maxBody. It reads no origin rule and checks no
// Host and no Origin, and refuses nothing.
func (l *Layer) integrationGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w.Header())
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// integrationMux is the integration listener's routes: each route of the table
// flagged spec.integration at its method and path and the integration stream
// (integration_stream.go), behind integrationAuthed, and nothing else, so any
// other path is the mux's 404. It needs no bound
// listener.
func (l *Layer) integrationMux() *http.ServeMux {
	m := http.NewServeMux()
	for _, rt := range l.routes() {
		if rt.spec.integration {
			m.Handle(rt.spec.method+" "+rt.spec.path, l.integrationAuthed(rt.serve))
		}
	}
	m.Handle(http.MethodGet+" "+integrationStreamPath, l.integrationAuthed(l.serveIntegrationStream))
	return m
}

// integrationAuthed is h for an integration token only. A request with the
// device cookie is a 400; one without exactly one well-formed bearer, or whose
// token the host does not know, is a 401 (a malformed one is never asked of
// the host). A found token is touched. A route with {id} runs only for a
// session that token's name created: any other (unknown, malformed, a phone's,
// another token's) is the same 404, so a caller learns nothing of the rest.
func (l *Layer) integrationAuthed(h deviceHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie(cookieName); err == nil {
			writeError(w, http.StatusBadRequest, msgIntegrationCookie)
			return
		}
		hash, ok := workerBearerHash(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, msgIntegrationToken)
			return
		}
		name, ok := l.host.IntegrationTokenByHash(hash)
		if !ok {
			writeError(w, http.StatusUnauthorized, msgIntegrationToken)
			return
		}
		l.host.TouchIntegrationToken(name)
		caller := integrationCaller(name)
		if r.PathValue("id") != "" {
			id, found := l.pathSession(r)
			if found {
				if v, ok := l.client.View(id); !ok || v.CreatedBy != name {
					found = false
				}
			}
			if !found {
				a := actionLog{device: caller, name: "integration_owner", sessionID: id}
				l.refuse(w, a, http.StatusNotFound, "no such session")
				return
			}
		}
		h(w, r, caller)
	})
}

// integrationRetry is how long a failed bind waits before the drain tries it
// again (a Docker bridge address that is not there yet, the daemon having
// started first).
const integrationRetry = 30 * time.Second

// errIntegrationRefused marks an address core.ValidateIntegrationListen refuses:
// it can never bind, so it is reported once and not retried.
var errIntegrationRefused = errors.New("the integration address is refused")

// integrationDown is a serve that stopped by itself: its server, to tell a
// stale one from the current, and why.
type integrationDown struct {
	srv *http.Server
	err error
}

// integrationState is the integration listener's bind state. mu guards srv, ln
// and closed. rev is the IntegrationView.Rev the layer last acted on: the
// drain stores it and the layer's stop reads it. The rest is the drain's own,
// touched by no other goroutine: whether it has acted on a view, the address
// it was asked for, whether it told the host anything that turning the
// listener off must undo, and the pending retry (nil when none).
type integrationState struct {
	mu     sync.Mutex
	srv    *http.Server
	ln     net.Listener
	closed bool

	rev atomic.Uint64

	applied  bool
	listen   string
	reported bool
	retry    *time.Timer
	retryC   <-chan time.Time

	// down carries a serve that stopped by itself to the drain.
	down chan integrationDown

	// retryEvery is the retry wait in nanoseconds, 0 meaning integrationRetry:
	// a test seam.
	retryEvery atomic.Int64
}

// applyIntegration makes the listener match the published settings whenever
// v.Rev differs from the Rev it last acted on (the first view always counts),
// as applyWeb does for the phone's. It runs only on the drain. A new Rev drops
// any pending retry before anything else, so a retry never binds for a Rev the
// layer has left. The host hears only what the layer did (integrationOutcome).
func (l *Layer) applyIntegration(v core.IntegrationView) {
	i := &l.integ
	if i.applied && i.rev.Load() == v.Rev {
		return
	}
	i.applied, i.listen = true, v.Listen
	i.rev.Store(v.Rev)
	l.stopIntegrationRetry()
	addr, err := l.bindIntegration(v.Listen)
	l.integrationOutcome(addr, err)
}

// stopIntegrationRetry stops a pending retry and forgets its channel. Drain only.
func (l *Layer) stopIntegrationRetry() {
	i := &l.integ
	if i.retry != nil {
		i.retry.Stop()
	}
	i.retry, i.retryC = nil, nil
}

// bindIntegration makes the listener match listen and returns the address it
// listens on, "" when listen turns it off. The old listener closes first. An
// address the model's validator refuses (errIntegrationRefused) and a listen
// that fails leave nothing listening; a loopback or any other IP literal is
// accepted. After the layer has closed it binds nothing (errLayerClosed). It
// touches neither the terminals' nor the workers' slots, which belong to the
// phone listener.
func (l *Layer) bindIntegration(listen string) (string, error) {
	i := &l.integ
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return "", errLayerClosed
	}
	l.closeIntegrationLocked()
	if listen == "" {
		return "", nil
	}
	if err := core.ValidateIntegrationListen(listen); err != nil {
		return "", fmt.Errorf("%w: %w", errIntegrationRefused, err)
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return "", fmt.Errorf("the integration listener cannot listen on %s: %w", listen, err)
	}
	srv := &http.Server{
		Handler:           l.integrationGuard(l.integrationMux()),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.For("web").Handler(), slog.LevelWarn),
	}
	i.srv, i.ln = srv, ln
	go l.serveIntegration(srv, ln)
	return ln.Addr().String(), nil
}

// closeIntegrationLocked closes the integration listener and its server.
// integ.mu is held.
func (l *Layer) closeIntegrationLocked() {
	i := &l.integ
	if i.srv != nil {
		_ = i.srv.Close()
		i.srv = nil
	}
	if i.ln != nil {
		_ = i.ln.Close()
		i.ln = nil
	}
}

// closeIntegration closes the listener for good: bindIntegration binds nothing
// after it.
func (l *Layer) closeIntegration() {
	l.integ.mu.Lock()
	defer l.integ.mu.Unlock()
	l.integ.closed = true
	l.closeIntegrationLocked()
}

// serveIntegration serves ln until it closes. A listener that stops on its own
// is told to the drain, which reports it and retries; it never stops the layer,
// and it never blocks the layer's stop.
func (l *Layer) serveIntegration(srv *http.Server, ln net.Listener) {
	defer l.recoverPanic("integration listener")
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		select {
		case l.integ.down <- integrationDown{srv: srv, err: err}:
		case <-l.done:
		}
	}
}

// integrationOutcome tells the host what bindIntegration did, for the Rev last
// applied, and arms a retry after a failure that can pass. Drain only. A bound
// address and a failure are always reported; "off" only when the layer had
// reported something to undo, so a web.json the model left alone keeps its
// reason. A failure of net.Listen (or of a serve) is retried; an address the
// validator refuses can never bind, so it is reported once. err is reported as
// given: bindIntegration names a bind failure, and integrationStopped a serve
// that stopped by itself. errLayerClosed reports nothing.
func (l *Layer) integrationOutcome(addr string, err error) {
	i := &l.integ
	rev := i.rev.Load()
	switch {
	case errors.Is(err, errLayerClosed):
		return
	case err != nil:
		log.For("web").Warn("web.integration_listen_failed", "listen", i.listen, "err", err)
		i.reported = true
		l.reportIntegration(rev, "", err)
		if !errors.Is(err, errIntegrationRefused) {
			l.armIntegrationRetry()
		}
	case addr != "":
		log.For("web").Info("web.integration_serving", "addr", addr)
		i.reported = true
		l.reportIntegration(rev, addr, nil)
	case i.reported:
		log.For("web").Info("web.integration_off")
		i.reported = false
		l.reportIntegration(rev, "", nil)
	}
}

// armIntegrationRetry starts the retry timer. Drain only.
func (l *Layer) armIntegrationRetry() {
	wait := time.Duration(l.integ.retryEvery.Load())
	if wait <= 0 {
		wait = integrationRetry
	}
	l.stopIntegrationRetry()
	t := time.NewTimer(wait)
	l.integ.retry, l.integ.retryC = t, t.C
}

// retryIntegration is the drain's retry case: it binds the address the Rev last
// applied asked for, and reports and re-arms as the first attempt did.
func (l *Layer) retryIntegration() {
	l.integ.retry, l.integ.retryC = nil, nil
	addr, err := l.bindIntegration(l.integ.listen)
	l.integrationOutcome(addr, err)
}

// integrationStopped is the drain's case for a serve that stopped by itself. A
// serve of a server that is no longer the current one is stale and dropped;
// otherwise the listener is cleared, the stop reported and a retry armed. The
// phone listener is untouched.
func (l *Layer) integrationStopped(d integrationDown) {
	i := &l.integ
	i.mu.Lock()
	if i.srv != d.srv {
		i.mu.Unlock()
		return
	}
	l.closeIntegrationLocked()
	i.mu.Unlock()
	l.integrationOutcome("", fmt.Errorf("the integration listener stopped: %w", d.err))
}
