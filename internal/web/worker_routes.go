package web

import (
	"net/http"
	"strings"
)

// The worker routes live under /api/v1/worker/ and are called by a loom
// worker, never a browser: a worker sends no cookie and no Origin, and
// proves itself with the credential it was given when it joined, as
// "Authorization: Bearer <credential>". A browser route takes the device
// cookie through authed and refuses a bearer; a worker route takes the
// bearer through workerAuthed and refuses the cookie, so neither credential
// opens the other's routes.

const (
	bearerScheme         = "Bearer"
	msgWorkerNotEnrolled = "this worker is not enrolled"
	msgWorkerCookie      = "a worker route takes no cookie"
)

// hasBearerHeader reports whether r carries any Authorization value under
// the Bearer scheme (matched case-insensitively), well-formed or not. authed
// refuses such a request outright.
func hasBearerHeader(r *http.Request) bool {
	for _, v := range r.Header.Values("Authorization") {
		scheme, _, _ := strings.Cut(strings.TrimSpace(v), " ")
		if strings.EqualFold(scheme, bearerScheme) {
			return true
		}
	}
	return false
}

// workerBearerHash is the hash of the token in r's one "Authorization:
// Bearer <token>" header, as tokenHash hashes a device cookie: the SHA-256 of
// the 32 bytes the unpadded base64url text decodes to. It is false for no
// header, two headers, another scheme and text that is no token, none of
// which is ever asked of the host.
func workerBearerHash(r *http.Request) ([32]byte, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return [32]byte{}, false
	}
	scheme, token, found := strings.Cut(strings.TrimSpace(values[0]), " ")
	if !found || !strings.EqualFold(scheme, bearerScheme) {
		return [32]byte{}, false
	}
	return tokenHash(strings.TrimSpace(token))
}

// workerCaller is the check every worker route makes first: r carries no
// device cookie (refused 400) and one usable bearer (refused 401), whose hash
// it returns. status is 0 when the request may go on.
func workerCaller(r *http.Request) (hash [32]byte, status int, msg string) {
	if _, err := r.Cookie(cookieName); err == nil {
		return hash, http.StatusBadRequest, msgWorkerCookie
	}
	hash, ok := workerBearerHash(r)
	if !ok {
		return hash, http.StatusUnauthorized, msgWorkerNotEnrolled
	}
	return hash, 0, ""
}

// workerAuthed is h for an enrolled worker only: it passes the worker's ID as
// the handler's device. A request with the device cookie is a 400, and one
// whose bearer names no worker (unknown, revoked or expired, as the host
// says) is a 401 before the route runs. It touches no device.
func (l *Layer) workerAuthed(h deviceHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hash, status, msg := workerCaller(r)
		if status != 0 {
			writeError(w, status, msg)
			return
		}
		worker, ok := l.host.WorkerByCredential(hash)
		if !ok {
			writeError(w, http.StatusUnauthorized, msgWorkerNotEnrolled)
			return
		}
		h(w, r, worker)
	})
}
