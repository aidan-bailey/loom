package core

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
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

// maxWorkerBuild is the longest build string kept for a worker.
const maxWorkerBuild = 128

// capBuild is build cut to maxWorkerBuild bytes and to valid UTF-8, since a
// joining worker names it and the file keeps it.
func capBuild(build string) string {
	if len(build) > maxWorkerBuild {
		build = build[:maxWorkerBuild]
	}
	return strings.ToValidUTF8(build, "")
}

// remoteSecretHash is the hash the model keeps for text, the unpadded base64url
// of a token or a credential: the SHA-256 of its 32 decoded bytes, as the web
// layer's tokenHash computes it. It reports false unless text decodes to
// exactly 32 bytes.
func remoteSecretHash(text string) ([32]byte, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(raw) != remoteSecretBytes {
		return [32]byte{}, false
	}
	return sha256.Sum256(raw), true
}

// RedeemEnrollment trades an enrollment token for a worker and its credential
// (WebHost). A token that matches no unexpired enrollment, a malformed one
// included, is refused with ErrEnrollmentInvalid and logged; it voids nothing,
// and no number of them locks redeeming. A match is checked against the daemon's platform (ErrWorkerArch)
// and the worker cap (ErrTooManyWorkers) before it is spent, so a refusal
// there costs nothing; a failed write puts the enrollment back and enrolls
// nobody. The matching compares each pending hash in constant time. Loop
// goroutine only.
func (m *Model) RedeemEnrollment(token, build, arch string) (worker, credential string, err error) {
	r := &m.remote
	if r.loadErr != "" {
		return "", "", r.leftAlone()
	}
	r.prune()
	at := -1
	if hash, ok := remoteSecretHash(token); ok {
		for i, e := range r.enrollments {
			if subtle.ConstantTimeCompare(e.tokenHash[:], hash[:]) == 1 {
				at = i
			}
		}
	}
	if at < 0 {
		log.For("remote").Warn("remote.enrollment_refused")
		return "", "", ErrEnrollmentInvalid
	}
	if arch != daemonArch() {
		return "", "", ErrWorkerArch
	}
	if len(r.workers) >= MaxWorkers {
		return "", "", ErrTooManyWorkers
	}
	credential, credHash, err := newRemoteSecret()
	if err != nil {
		return "", "", fmt.Errorf("enrollment: %w", err)
	}
	worker, err = newRemoteID("w-", func(id string) bool { return r.worker(id) != nil })
	if err != nil {
		return "", "", fmt.Errorf("enrollment: %w", err)
	}
	now := r.clock()
	prevEnrollments, prevWorkers := r.enrollments, r.workers
	r.enrollments = slices.Delete(slices.Clone(prevEnrollments), at, at+1)
	r.workers = append(prevWorkers[:len(prevWorkers):len(prevWorkers)], &enrolledWorker{
		id:       worker,
		credHash: credHash,
		enrolled: now,
		expires:  now.Add(WorkerMaxAge),
		build:    capBuild(build),
		arch:     arch,
	})
	if err := m.saveRemote(); err != nil {
		r.enrollments, r.workers = prevEnrollments, prevWorkers
		return "", "", fmt.Errorf("enrollment: %w", err)
	}
	log.For("remote").Info("remote.worker_enrolled", "worker", worker)
	return worker, credential, nil
}

// WorkerByCredential finds the worker whose credential hashes to hash, the
// SHA-256 of the credential's 32 raw bytes (WebHost). A credential is good
// until its expiry, not at it; a revoked, expired or unknown one, and the zero
// hash, find nobody. While remote.json is left alone no record was read, so
// the answer is ErrRemoteLeftAlone, never "nobody": a caller must not take a
// store it could not read for a revocation. Every record is compared in
// constant time. Loop goroutine only.
func (m *Model) WorkerByCredential(hash [32]byte) (string, bool, error) {
	if m.remote.loadErr != "" {
		return "", false, m.remote.leftAlone()
	}
	if hash == ([32]byte{}) {
		return "", false, nil
	}
	now := m.remote.clock()
	found := ""
	for _, w := range m.remote.workers {
		if subtle.ConstantTimeCompare(w.credHash[:], hash[:]) == 1 && now.Before(w.expires) {
			found = w.id
		}
	}
	return found, found != "", nil
}

// EnrollmentPending reports whether an unexpired enrollment hashes to hash
// (WebHost). It spends nothing: the binary route asks it
// before a worker has joined. The zero hash matches nothing. Loop goroutine
// only.
func (m *Model) EnrollmentPending(hash [32]byte) bool {
	if hash == ([32]byte{}) {
		return false
	}
	now := m.remote.clock()
	found := false
	for _, e := range m.remote.enrollments {
		if subtle.ConstantTimeCompare(e.tokenHash[:], hash[:]) == 1 && now.Before(e.expires) {
			found = true
		}
	}
	return found
}

// revokeWorker drops the worker's record and saves, so its credential stops
// working at once (WorkerByCredential). A save that fails puts the record
// back, in its place, and returns the error: the caller (a worker that left
// or expired) tries again. An ID no worker has is nothing to do and writes
// nothing. Loop goroutine only.
func (m *Model) revokeWorker(id string) error {
	r := &m.remote
	i := slices.IndexFunc(r.workers, func(w *enrolledWorker) bool { return w.id == id })
	if i < 0 {
		return nil
	}
	prev := r.workers
	r.workers = slices.Delete(slices.Clone(prev), i, i+1)
	if err := m.saveRemote(); err != nil {
		r.workers = prev
		return fmt.Errorf("revoke worker %s: %w", id, err)
	}
	log.For("remote").Info("remote.worker_revoked", "worker", id)
	return nil
}
