package web

import (
	"net/http"
	"strings"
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
// flagged spec.integration at its method and path, behind integrationAuthed,
// and nothing else, so any other path is the mux's 404. It needs no bound
// listener.
func (l *Layer) integrationMux() *http.ServeMux {
	m := http.NewServeMux()
	for _, rt := range l.routes() {
		if rt.spec.integration {
			m.Handle(rt.spec.method+" "+rt.spec.path, l.integrationAuthed(rt.serve))
		}
	}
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
