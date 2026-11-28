package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/aidan-bailey/loom/log"
)

// remoteSecretBytes is the size of a token's or a credential's random bytes
// before encoding.
const remoteSecretBytes = 32

// WorkerEnrollment is what EnrollWorker answers with (Reply.Enrollment): the
// single-use token, when it stops working, and the web origin the worker dials
// (the configured origin, verbatim).
type WorkerEnrollment struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
	Origin  string    `json:"origin"`
}

// The errors a redeem answers with, and the one EnrollWorker shares with it.
// ErrEnrollmentInvalid also answers a token that expired or was spent.
var (
	ErrEnrollmentInvalid = errors.New("the enrollment token is not valid")
	ErrTooManyWorkers    = fmt.Errorf("%d workers are already enrolled", MaxWorkers)
)

// errOriginFirst refuses an enrollment while the web has no origin, which the
// worker needs to dial.
var errOriginFirst = errors.New("set the web origin first: loom web enable --listen <addr> --origin <url>")

// workerArchError is ErrWorkerArch's type: its text names this daemon's own
// platform, which a worker of another one could not run the binary of.
type workerArchError struct{}

func (workerArchError) Error() string { return "this daemon serves " + daemonArch() + " workers" }

// ErrWorkerArch refuses a join from a worker whose platform is not the
// daemon's. It matches itself through errors.Is.
var ErrWorkerArch error = workerArchError{}

// daemonArch is the platform this daemon serves workers for, GOOS/GOARCH, as
// a worker reports its own.
func daemonArch() string { return runtime.GOOS + "/" + runtime.GOARCH }

// newRemoteSecret makes a token or a credential: 32 bytes from crypto/rand,
// as the text a person copies (unpadded base64url) and the hash the model
// keeps (the SHA-256 of the 32 raw bytes, as the web layer's tokenHash hashes
// a device's cookie).
func newRemoteSecret() (text string, hash [32]byte, err error) {
	raw := make([]byte, remoteSecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", hash, fmt.Errorf("make a secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), sha256.Sum256(raw), nil
}

// newRemoteID makes an ID of prefix and 8 lower-case hex digits from
// crypto/rand that taken doesn't claim.
func newRemoteID(prefix string, taken func(id string) bool) (string, error) {
	for i := 0; i < 16; i++ {
		var b [4]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", fmt.Errorf("make an ID: %w", err)
		}
		if id := prefix + hex.EncodeToString(b[:]); !taken(id) {
			return id, nil
		}
	}
	return "", errors.New("make an ID: every try was taken")
}

// hasEnrollment reports whether an enrollment has the ID.
func (r *remoteState) hasEnrollment(id string) bool {
	for _, e := range r.enrollments {
		if e.id == id {
			return true
		}
	}
	return false
}

// EnrollWorker makes a single-use enrollment token (Core.EnrollWorker) and
// answers with it in the Reply's Enrollment. It is good for EnrollmentTTL and
// kept only as its hash, in remote.json. Refused, matching ErrRefused: while
// remote.json is left alone, while the web has no origin, while
// MaxPendingEnrollments unexpired tokens wait, while MaxWorkers workers are
// enrolled, and when the write fails (the token is then not kept). A request
// with no ReqID is refused: nobody could receive the token. Loop goroutine
// only.
func (m *Model) EnrollWorker(req ReqID) {
	r := &m.remote
	switch {
	case req == 0:
		m.refuse(0, 0, errors.New("enroll a worker: no request ID, so nobody would receive the token"))
		return
	case r.loadErr != "":
		m.refuse(req, 0, r.leftAlone())
		return
	case m.web.origin == "":
		m.refuse(req, 0, errOriginFirst)
		return
	}
	r.prune()
	switch {
	case len(r.enrollments) >= MaxPendingEnrollments:
		m.refuse(req, 0, fmt.Errorf("%d enrollments are already pending", MaxPendingEnrollments))
		return
	case len(r.workers) >= MaxWorkers:
		m.refuse(req, 0, ErrTooManyWorkers)
		return
	}
	token, hash, err := newRemoteSecret()
	if err != nil {
		m.refuse(req, 0, fmt.Errorf("enroll a worker: %w", err))
		return
	}
	id, err := newRemoteID("e-", r.hasEnrollment)
	if err != nil {
		m.refuse(req, 0, fmt.Errorf("enroll a worker: %w", err))
		return
	}
	now := r.clock()
	e := &enrollment{id: id, tokenHash: hash, created: now, expires: now.Add(EnrollmentTTL)}
	prev := r.enrollments
	r.enrollments = append(prev[:len(prev):len(prev)], e)
	if err := m.saveRemote(); err != nil {
		r.enrollments = prev
		m.refuse(req, 0, fmt.Errorf("enroll a worker: %w", err))
		return
	}
	log.For("remote").Info("remote.enrollment_made", "enrollment", id, "expires", e.expires)
	m.reply(req, Reply{Enrollment: WorkerEnrollment{Token: token, Expires: e.expires, Origin: m.web.origin}})
}
