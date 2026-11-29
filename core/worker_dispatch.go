package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

// errWorkerNotBuilt is what the stubs refuse with until Tasks 7.3 and 7.5
// replace them.
var errWorkerNotBuilt = errors.New("remote worker requests are not built yet")

// The timings of a remote worker (remote job workers spec, "Timings"):
// how long a disconnected worker may be away before it is lost (Story 8 keeps
// it), the longest a remote job runs (the daemon's own deadline is this plus
// the grace), how long an idle worker waits for work before it leaves, and the
// two waits between a pick and the job's start.
const (
	// WorkerGrace is how long a disconnected worker may be away before it is
	// lost.
	WorkerGrace = 3 * time.Minute
	// RemoteJobCap is the longest a remote job runs.
	RemoteJobCap = 90 * time.Minute
	// WorkerIdleTimeout is how long an idle worker waits for work before it
	// leaves.
	WorkerIdleTimeout = 15 * time.Minute
	// OfferAcceptWait is how long a worker has to answer an offer with
	// accepted; Story 8's timer sends the job back to local after it.
	OfferAcceptWait = 30 * time.Second
	// RemotePrepareCap is the worker's own cap on preparing a job (downloads,
	// checkout, direnv allow); the daemon waits it plus the grace period for a
	// started (Story 8). Both count in the credential a worker needs to be
	// picked (idleWorkers).
	RemotePrepareCap = 15 * time.Minute
)

// The files of a job's snapshot, under <job dir>/source/<attempt>/: the
// names remote.TakeSnapshot writes.
const (
	remoteSourceDir  = "source"
	remoteBundleName = "head.bundle"
	remotePatchName  = "changes.patch"
)

// ErrWorkerSource refuses a worker's request for a part of a job's source:
// the job is not running on that worker at that attempt, its snapshot is not
// done, or the part does not exist.
var ErrWorkerSource = errors.New("no such source for this worker")

// snapshotRun is a snapshot in flight: the attempt it is for and the cancel of
// its context, which the model calls when the job stops running on that
// worker.
type snapshotRun struct {
	attempt int
	cancel  context.CancelFunc
}

// workerEntry is one remote worker as the model knows it: which connection is
// its current one, whether it takes work, and the job it was given. The job
// is a cache of the queue's records (remoteJobOf rebuilds it at every hello),
// never the truth. Loop-goroutine only.
type workerEntry struct {
	// ID is the worker's ID, the key of Model.workers.
	ID string
	// Conn is the web layer's serial of the worker's current connection.
	Conn uint64
	// Connected says Conn is open.
	Connected bool
	// Since is the last connect or disconnect: the start of a disconnected
	// worker's grace period.
	Since time.Time
	// Idle says the worker said so and holds no job: it may be offered one.
	Idle bool
	// IdleSince is when it last became idle, which orders the idle workers.
	IdleSince time.Time
	// Job and Attempt are the job the worker was given, 0 for none.
	Job     sched.JobID
	Attempt int
	// OfferedAt is when its offer went out, zero before; Accepted and Started
	// say it answered accepted, and started, for it.
	OfferedAt time.Time
	Accepted  bool
	Started   bool
	// Build is the build its hello named.
	Build string
	// Heads maps a repo key to the commit the hello says the worker holds.
	Heads map[string]string
	// Left says the worker sent leaving: it takes no more work.
	Left bool
	// Draining says the worker sent state draining: it takes no more work
	// until it reconnects.
	Draining bool
}

// entryFor is the registry entry of worker, made when there is none.
func (m *Model) entryFor(worker string) *workerEntry {
	if m.workers == nil {
		m.workers = map[string]*workerEntry{}
	}
	e := m.workers[worker]
	if e == nil {
		e = &workerEntry{ID: worker}
		m.workers[worker] = e
	}
	return e
}

// headsOf is a hello's heads as a map from repo key to commit.
func headsOf(heads []wire.RepoHead) map[string]string {
	out := make(map[string]string, len(heads))
	for _, h := range heads {
		out[h.Repo] = h.Commit
	}
	return out
}

// remoteJobOf is the index of the record running on worker, -1 when none: a
// worker holds one job at a time.
func (m *Model) remoteJobOf(worker string) int {
	q := m.queue
	if !q.ready() {
		return -1
	}
	for i := range q.store.Jobs {
		if r := &q.store.Jobs[i]; r.State == sched.Running && r.Worker == worker {
			return i
		}
	}
	return -1
}

// outputLen is the bytes of output the daemon holds for job id: the length of
// its output.log, 0 when it has none.
func (m *Model) outputLen(id sched.JobID) int64 {
	info, err := os.Stat(filepath.Join(m.queue.jobDir(id), sched.LogFile))
	if err != nil {
		return 0
	}
	return info.Size()
}

// remoteTarget is what an offer says of where a remote job runs, found from
// the job's folder and spec with no git run: its checkout (the job's own
// worktree top, where the snapshot is taken), the repo key (RepoKey of the
// main worktree's top: the parent of the common dir, so every worktree of a
// repo shares one checkout on the worker), the folder under the checkout ("" for
// its top) and the offer's environment.
type remoteTarget struct {
	checkout string
	repo     string
	folder   string
	env      []string
}

// remoteTargetOf finds where rec runs. It reads the repository's .git files
// and the job's spec.json, and fails for a folder that is gone, a repository
// git's files can't name, and a spec that can't be read.
func remoteTargetOf(rec sched.Record, jobDir string) (remoteTarget, error) {
	common, folder, checkout, err := sched.FindRepo(rec.Cwd)
	if err != nil {
		return remoteTarget{}, fmt.Errorf("its repository can't be found: %w", err)
	}
	spec, err := sched.ReadSpec(jobDir)
	if err != nil {
		return remoteTarget{}, fmt.Errorf("its spec could not be read: %w", err)
	}
	root := checkout
	if filepath.Base(common) == ".git" {
		root = filepath.Dir(common)
	}
	if folder == "." {
		folder = ""
	}
	return remoteTarget{checkout: checkout, repo: remote.RepoKey(root), folder: folder, env: remote.Env(spec.Env, rec.RemoteEnv)}, nil
}

// offerFor is the offer frame for rec, whose snapshot is done (RemoteCommit
// set).
func (m *Model) offerFor(rec sched.Record) (wire.Frame, error) {
	t, err := remoteTargetOf(rec, m.queue.jobDir(rec.ID))
	if err != nil {
		return wire.Frame{}, err
	}
	offer := wire.Offer{
		Job: int64(rec.ID), Attempt: rec.Attempt, Repo: t.repo, Commit: rec.RemoteCommit,
		Folder: t.folder, Argv: slices.Clone(rec.Argv), Env: t.env, Bundle: rec.RemoteBundle,
	}
	return wire.Frame{Type: wire.TypeOffer, Offer: &offer}, nil
}

// assignmentFrames is what a worker that just said hello should be told again
// of its job, and brings e into line with the queue: for the job running on it
// that the hello holds, an ack at the daemon's output length; for one it has not
// started and whose snapshot is done, the offer again (the acceptance wait
// starts over); and a cancel for what the hello holds that is not running on
// it at that attempt. A job that has started and that the hello does not hold,
// and a job whose snapshot is not done, are left for Story 8's loseRemote and
// the snapshot's own delivery.
func (m *Model) assignmentFrames(e *workerEntry, held *wire.Held, now time.Time) []wire.Frame {
	i := m.remoteJobOf(e.ID)
	e.Job, e.Attempt, e.OfferedAt, e.Accepted, e.Started = 0, 0, time.Time{}, false, false
	var frames []wire.Frame
	holds := false
	if i >= 0 {
		rec := m.queue.store.Jobs[i]
		e.Job, e.Attempt, e.Started = rec.ID, rec.Attempt, !rec.RemoteStarted.IsZero()
		holds = held != nil && held.Job == int64(rec.ID) && held.Attempt == rec.Attempt
		switch {
		case holds:
			e.Accepted = true
			ack := wire.Ack{Job: held.Job, Attempt: held.Attempt, Offset: m.outputLen(rec.ID)}
			frames = append(frames, wire.Frame{Type: wire.TypeAck, Ack: &ack})
		case !e.Started && rec.RemoteCommit != "":
			offer, err := m.offerFor(rec)
			if err != nil {
				log.For("remote").Warn("worker.offer_failed", "worker", e.ID, "job", int64(rec.ID), "err", err)
				break
			}
			e.OfferedAt = now
			frames = append(frames, offer)
		}
	}
	if held != nil && !holds {
		frames = append(frames, wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: held.Job, Attempt: held.Attempt}})
	}
	return frames
}

// WorkerConnected records a worker's connection and answers its hello
// (Core.WorkerConnected): the welcome, a drain when its build is not the
// model's own, and its assignment again. The worker is not idle until it says
// so (state idle), and keeps its Left. Refused for a worker the store does not
// know, one whose credential has expired (or has under a second left), and a
// conn older than the worker's current connection, which changes nothing. Loop
// goroutine only.
func (m *Model) WorkerConnected(worker string, conn uint64, hello wire.Hello, req ReqID) {
	enrolled := m.remote.worker(worker)
	if enrolled == nil {
		m.refuse(req, 0, fmt.Errorf("worker %s is not enrolled", worker))
		return
	}
	now := m.remote.clock()
	if enrolled.expires.Sub(now) < time.Second {
		// An expired credential, and one with under a second left, whose
		// MaxAgeSecs would be 0: the worker reads that as no limit.
		m.refuse(req, 0, fmt.Errorf("worker %s's credential has expired", worker))
		return
	}
	if cur := m.workers[worker]; cur != nil && conn < cur.Conn {
		// A slow older connection: the worker has reconnected since, and
		// this hello must not replace the live connection.
		m.refuse(req, 0, fmt.Errorf("worker %s: connection %d is older than its current connection %d", worker, conn, cur.Conn))
		return
	}
	e := m.entryFor(worker)
	e.Conn, e.Connected, e.Since = conn, true, now
	e.Idle, e.Draining = false, false
	e.Build, e.Heads = hello.Build, headsOf(hello.Heads)
	welcome := wire.Welcome{
		Worker:          worker,
		IdleTimeoutSecs: int(WorkerIdleTimeout / time.Second),
		MaxAgeSecs:      int(enrolled.expires.Sub(now) / time.Second),
		JobCapSecs:      int(RemoteJobCap / time.Second),
	}
	frames := []wire.Frame{{Type: wire.TypeWelcome, Welcome: &welcome}}
	if hello.Build != m.build {
		frames = append(frames, wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: "the daemon was upgraded"}})
	}
	frames = append(frames, m.assignmentFrames(e, hello.Held, now)...)
	log.For("remote").Info("worker.connected", "worker", worker, "conn", conn, "build", hello.Build, "frames", len(frames))
	m.reply(req, Reply{WorkerFrames: frames})
}

// WorkerReport is a stub: Task 7.5 replaces it.
func (m *Model) WorkerReport(worker string, conn uint64, frame wire.Frame, req ReqID) {
	m.refuse(req, 0, errWorkerNotBuilt)
}

// WorkerDisconnected ends a worker's connection (Core.WorkerDisconnected): it
// is no longer connected or idle, and its grace period starts now. A
// disconnect of any connection but the worker's current one is ignored: a
// newer connection replaced it, and the late cleanup of the old must not mark
// the live worker gone. A second end of the same connection starts nothing
// again. Loop goroutine only.
func (m *Model) WorkerDisconnected(worker string, conn uint64) {
	e := m.workers[worker]
	if e == nil || e.Conn != conn || !e.Connected {
		return
	}
	e.Connected, e.Idle, e.Since = false, false, m.remote.clock()
	log.For("remote").Info("worker.disconnected", "worker", worker, "conn", conn)
}

// orderWorker publishes frame f as an order for worker's connection
// (WorkerOrder): nothing for a worker with no entry or one not connected, whose
// next hello gets its assignment again. Loop goroutine only.
func (m *Model) orderWorker(worker string, f wire.Frame) {
	if e := m.workers[worker]; e == nil || !e.Connected {
		return
	}
	m.emit(WorkerOrder{Worker: worker, Frame: f})
}

// currentAttempt is the store index of job when it is Running with Worker
// worker at attempt: the fence every report that names a job, and WorkerSource,
// goes through. A report that fails it comes from a worker that was
// given the job again, lost it or has been told it ended.
func (m *Model) currentAttempt(worker string, job int64, attempt int) (i int, ok bool) {
	q := m.queue
	if !q.ready() {
		return -1, false
	}
	i = q.index(sched.JobID(job))
	if i < 0 {
		return -1, false
	}
	rec := q.store.Jobs[i]
	if rec.State != sched.Running || rec.Worker != worker || rec.Attempt != attempt {
		return -1, false
	}
	return i, true
}
