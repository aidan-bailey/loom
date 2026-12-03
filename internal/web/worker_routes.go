package web

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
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
		worker, ok, err := l.host.WorkerByCredential(hash)
		if err != nil {
			// remote.json is left alone: no credential could be checked, which
			// a worker must not read as its revocation (it deletes its own).
			log.For("web").Error("web.worker_auth_unavailable", "err", err)
			writeError(w, http.StatusServiceUnavailable, msgRemoteLeftAlone)
			return
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, msgWorkerNotEnrolled)
			return
		}
		h(w, r, worker)
	})
}

// maxJoinField bounds each field of a join request: a token is 43
// characters, a build and a platform a few more.
const maxJoinField = 256

// msgRemoteLeftAlone answers a join refused while remote.json is left alone.
// The store's own text names the file's absolute path and the route is open,
// so a caller gets this and the log gets the cause.
const msgRemoteLeftAlone = "remote.json is left alone; the daemon's log says why"

// joinRefusals are the host's refusals of a join with the status each earns,
// tried in order with errors.Is. A refusal answers its sentinel's own text,
// since the model's errors can carry paths, except one with hostText, whose
// error names the daemon's own platform and nothing else.
var joinRefusals = []struct {
	err      error
	status   int
	hostText bool
}{
	{core.ErrEnrollmentInvalid, http.StatusUnauthorized, false},
	{core.ErrTooManyWorkers, http.StatusConflict, false},
	{core.ErrWorkerArch, http.StatusBadRequest, true},
	{core.ErrUnavailable, http.StatusServiceUnavailable, false},
}

// joinWorker answers POST /api/v1/worker/join: a worker's single-use
// enrollment token for its ID and its credential. The model decides whether
// the token is right (it spends it and makes the worker);
// this bounds the fields and maps the answer, and no refusal text carries the
// token. An error in joinRefusals answers as that row says, the store's
// left-alone refusal (core.ErrRemoteLeftAlone) answers 503 with fixed text and
// its cause in the log, and any other error is a fixed 500 whose cause is in
// the log.
func (l *Layer) joinWorker(c *call, in wire.JoinRequest) (wire.JoinResponse, error) {
	if len(in.Token) > maxJoinField || len(in.Build) > maxJoinField || len(in.Arch) > maxJoinField {
		return wire.JoinResponse{}, &statusError{http.StatusBadRequest, "the join request is too long"}
	}
	worker, credential, err := l.host.RedeemEnrollment(in.Token, in.Build, in.Arch)
	if err == nil {
		c.a.worker = worker
		return wire.JoinResponse{Worker: worker, Credential: credential}, nil
	}
	if errors.Is(err, core.ErrRemoteLeftAlone) {
		log.For("web").Error("web.worker_join_refused", "err", err)
		return wire.JoinResponse{}, &statusError{http.StatusServiceUnavailable, msgRemoteLeftAlone}
	}
	for _, refusal := range joinRefusals {
		if errors.Is(err, refusal.err) {
			msg := refusal.err.Error()
			if refusal.hostText {
				msg = err.Error()
			}
			return wire.JoinResponse{}, &statusError{refusal.status, msg}
		}
	}
	log.For("web").Error("web.worker_join_failed", "err", err)
	return wire.JoinResponse{}, &statusError{http.StatusInternalServerError, "joining failed; the daemon's log says why"}
}

// workerExe is the file the binary route serves: the running build, even
// when the file on disk has been replaced, since Linux's /proc/self/exe names
// the inode the process runs. workerGOOS is the platform the daemon runs on.
// Both are package variables only as the tests' seams.
var (
	workerExe  = "/proc/self/exe"
	workerGOOS = runtime.GOOS
)

// statusCapture remembers the status a handler wrote, which ServeContent
// chooses (200, 206 for a range, 416 for one it cannot satisfy).
type statusCapture struct {
	http.ResponseWriter
	status int
}

func (s *statusCapture) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusCapture) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// serveFile streams f as a download named name, of contentType, with
// http.ServeContent, which
// sets the length and answers ranges, and then records the action with the
// status ServeContent wrote: a Range it cannot satisfy is a 416, not a 200.
func (l *Layer) serveFile(w http.ResponseWriter, r *http.Request, a actionLog, name, contentType string, f *os.File) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	sc := &statusCapture{ResponseWriter: w}
	http.ServeContent(sc, r, name, time.Time{}, f)
	if sc.status == 0 {
		sc.status = http.StatusOK
	}
	l.record(a, sc.status, strings.ToLower(http.StatusText(sc.status)))
}

// workerBinary answers GET /api/v1/worker/binary: the daemon's own binary,
// for a worker to install. The route is open, since a worker fetches it
// before it has a credential, so this authenticates itself as workerAuthed
// does (no cookie, one usable bearer) and then accepts a credential an
// enrolled worker holds or an enrollment token still pending (which spends
// nothing: join takes it next). Authentication comes before
// the platform check, so a stranger learns nothing. A binary that cannot be
// opened is a fixed 500, logged with its cause.
func (l *Layer) workerBinary(w http.ResponseWriter, r *http.Request, _ string) {
	a := actionLog{name: "worker_binary"}
	hash, status, msg := workerCaller(r)
	if status != 0 {
		l.refuse(w, a, status, msg)
		return
	}
	worker, ok, err := l.host.WorkerByCredential(hash)
	if err != nil {
		log.For("web").Error("web.worker_auth_unavailable", "err", err)
		l.refuse(w, a, http.StatusServiceUnavailable, msgRemoteLeftAlone)
		return
	}
	if ok {
		a.device, a.worker = worker, worker
	} else if l.host.EnrollmentPending(hash) {
		a.device = "enrolling"
	} else {
		l.refuse(w, a, http.StatusUnauthorized, msgWorkerNotEnrolled)
		return
	}
	if workerGOOS != "linux" {
		l.refuse(w, a, http.StatusNotImplemented, "workers need a Linux daemon")
		return
	}
	f, err := os.Open(workerExe)
	if err != nil {
		log.For("web").Error("web.worker_binary_failed", "err", err)
		l.refuse(w, a, http.StatusInternalServerError, "the daemon's binary could not be read")
		return
	}
	defer f.Close()
	l.serveFile(w, r, a, "loom", "application/octet-stream", f)
}

// workerSource answers GET /api/v1/worker/jobs/{job}/source?attempt=<n>&part=
// bundle|patch: one part of the source of a job the model offered this worker,
// streamed. It runs behind workerAuthed, so worker is an enrolled worker's ID.
// The job, the attempt and the part are checked before the model is asked
// (400); the model alone decides whether this worker may have that part
// (core.ErrWorkerSource, a 404 with the sentinel's text), and what it hands
// back is a path of its own, never one the request names. A part that vanished
// since is the same 404, a stopping daemon (core.ErrUnavailable) a 503 with
// its text; any other failure is a fixed 500, logged with its cause.
func (l *Layer) workerSource(w http.ResponseWriter, r *http.Request, worker string) {
	a := actionLog{device: worker, worker: worker, name: "worker_source"}
	job, err := strconv.ParseInt(r.PathValue("job"), 10, 64)
	if err != nil || job <= 0 {
		l.refuse(w, a, http.StatusBadRequest, "the job is not a number")
		return
	}
	query := r.URL.Query()
	attempt, err := strconv.Atoi(query.Get("attempt"))
	if err != nil || attempt < 0 {
		l.refuse(w, a, http.StatusBadRequest, "attempt must be a number from 0")
		return
	}
	part := query.Get("part")
	if part != "bundle" && part != "patch" {
		l.refuse(w, a, http.StatusBadRequest, "part must be bundle or patch")
		return
	}
	file, err := l.host.WorkerSource(worker, sched.JobID(job), attempt, part)
	if err != nil {
		if errors.Is(err, core.ErrWorkerSource) {
			l.refuse(w, a, http.StatusNotFound, core.ErrWorkerSource.Error())
			return
		}
		if errors.Is(err, core.ErrUnavailable) {
			l.refuse(w, a, http.StatusServiceUnavailable, core.ErrUnavailable.Error())
			return
		}
		log.For("web").Error("web.worker_source_failed", "worker", worker, "job", job, "err", err)
		l.refuse(w, a, http.StatusInternalServerError, "the source could not be read")
		return
	}
	f, err := os.Open(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			l.refuse(w, a, http.StatusNotFound, core.ErrWorkerSource.Error())
			return
		}
		log.For("web").Error("web.worker_source_failed", "worker", worker, "job", job, "err", err)
		l.refuse(w, a, http.StatusInternalServerError, "the source could not be read")
		return
	}
	defer f.Close()
	l.serveFile(w, r, a, part, "application/octet-stream", f)
}
