package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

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
	frames = append(frames, m.reconnectFrames(e, hello.Held)...)
	// The hello's host facts are logged, not acted on: admission by a worker's
	// size is part 3's, and until then they are only evidence for a log reader.
	log.For("remote").Info("worker.connected", "worker", worker, "conn", conn, "build", hello.Build, "arch", hello.Arch,
		"cpus", hello.CPUs, "mem_bytes", hello.MemBytes, "disk_free_bytes", hello.DiskFreeBytes, "frames", len(frames))
	m.reply(req, Reply{WorkerFrames: frames})
}

// WorkerReport handles a frame a worker sent after its hello, on connection
// conn (Core.WorkerReport), and answers with the frames to send back. A frame
// from any connection but the worker's current one (an older one a newer
// replaced, or one the model has no hello of) changes nothing and is refused,
// which ends that connection. A frame that names a job is fenced
// (fenced): a stale one is answered with a cancel and changes nothing. Refused
// for a worker that said no hello, a frame that is invalid or is no report (a
// hello, or one of the daemon's own types), and an unknown state. A chunk is
// appended to the job's log and acknowledged; an exit is recorded and settles
// the job. Loop goroutine only.
func (m *Model) WorkerReport(worker string, conn uint64, frame wire.Frame, req ReqID) {
	e := m.workers[worker]
	if e == nil {
		m.refuse(req, 0, fmt.Errorf("worker %s has said no hello", worker))
		return
	}
	if conn != e.Conn {
		m.refuse(req, 0, fmt.Errorf("worker %s: connection %d is not its current connection %d", worker, conn, e.Conn))
		return
	}
	if err := frame.Validate(); err != nil {
		m.refuse(req, 0, err)
		return
	}
	now := m.remote.clock()
	var frames []wire.Frame
	switch frame.Type {
	case wire.TypeState:
		if err := m.reportState(e, *frame.State, now); err != nil {
			m.refuse(req, 0, err)
			return
		}
	case wire.TypeAccepted:
		frames = m.reportAccepted(e, *frame.Accepted)
	case wire.TypeStarted:
		frames = m.reportStarted(e, *frame.Started, now)
	case wire.TypeRefused:
		frames = m.reportRefused(e, *frame.Refused, now)
	case wire.TypeChunk:
		frames = m.reportChunk(e, *frame.Chunk)
	case wire.TypeExit:
		var err error
		if frames, err = m.reportExit(e, *frame.Exit, now); err != nil {
			m.refuse(req, 0, err)
			return
		}
	case wire.TypeLeaving:
		e.Left, e.Idle = true, false
		log.For("remote").Info("worker.leaving", "worker", worker, "reason", frame.Leaving.Reason)
	default:
		m.refuse(req, 0, fmt.Errorf("a %q frame is not a report", frame.Type))
		return
	}
	m.reply(req, Reply{WorkerFrames: frames})
}

// fenced is the store index of the job a report names, when it is Running on
// worker at that attempt; otherwise -1 and the frames that answer the report:
// a cancel for that attempt, which makes the worker drop it.
func (m *Model) fenced(worker string, job int64, attempt int) (int, []wire.Frame) {
	if i, ok := m.currentAttempt(worker, job, attempt); ok {
		return i, nil
	}
	log.For("remote").Info("worker.stale_report", "worker", worker, "job", job, "attempt", attempt)
	return -1, []wire.Frame{{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: job, Attempt: attempt}}}
}

// reportState applies a worker's state frame: idle takes it into the pool
// (when it is connected and holds no job and has neither left nor started
// draining: a late frame of a connection that ended makes it no candidate) and
// runs an admission pass, since a queued job may be waiting for it;
// bootstrapping takes no offer; draining takes none until the worker
// reconnects.
func (m *Model) reportState(e *workerEntry, s wire.State, now time.Time) error {
	switch s.State {
	case wire.StateIdle:
		if e.Job == 0 && e.Connected && !e.Left && !e.Draining {
			if !e.Idle {
				e.IdleSince = now
			}
			e.Idle = true
		}
	case wire.StateBootstrapping:
		e.Idle = false
	case wire.StateDraining:
		e.Idle, e.Draining = false, true
	default:
		return fmt.Errorf("unknown worker state %q", s.State)
	}
	log.For("remote").Info("worker.state", "worker", e.ID, "state", s.State, "reason", s.Reason)
	if s.State == wire.StateIdle {
		m.admitJobs()
	}
	return nil
}

// reportAccepted notes that the worker accepted its offer.
func (m *Model) reportAccepted(e *workerEntry, ref wire.JobRef) []wire.Frame {
	if _, stale := m.fenced(e.ID, ref.Job, ref.Attempt); stale != nil {
		return stale
	}
	e.Accepted = true
	return nil
}

// reportStarted notes that the job's process started on the worker: when, in
// the record, which is saved, and the job's own output.log is made empty, as a
// shim makes its own, so a follower finds it, and the worker's head for the
// job's repo becomes the job's commit. A second started moves nothing.
func (m *Model) reportStarted(e *workerEntry, ref wire.JobRef, now time.Time) []wire.Frame {
	i, stale := m.fenced(e.ID, ref.Job, ref.Attempt)
	if stale != nil {
		return stale
	}
	q := m.queue
	rec := &q.store.Jobs[i]
	e.Accepted, e.Started = true, true
	if !rec.RemoteStarted.IsZero() {
		return nil
	}
	rec.RemoteStarted = now
	// The worker has the job's commit checked out now: the next job of this
	// repo is snapshotted against it, so it ships what changed since rather
	// than the whole history.
	if t, err := remoteTargetOf(*rec, q.jobDir(rec.ID)); err != nil {
		log.For("remote").Warn("worker.head_unknown", "worker", e.ID, "job", int64(rec.ID), "err", err)
	} else if rec.RemoteCommit != "" {
		if e.Heads == nil {
			e.Heads = map[string]string{}
		}
		e.Heads[t.repo] = rec.RemoteCommit
	}
	path := filepath.Join(q.jobDir(rec.ID), sched.LogFile)
	if f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err != nil {
		log.For("remote").Warn("worker.log_create_failed", "job", int64(rec.ID), "err", err)
	} else if err := f.Close(); err != nil {
		log.For("remote").Warn("worker.log_close_failed", "job", int64(rec.ID), "err", err)
	}
	q.moved()
	m.saveQueueQuiet("started")
	return nil
}

// reportRefused takes the job off the worker and sends it back to local, with
// the worker's reason in its note. The worker is left not idle (sendLocal): it
// refused because it is short of disk or still preparing, and says state idle
// itself when it can take a job, so the pass that follows doesn't hand it the
// next one at once. A refusal after the job started is not believed and
// changes nothing: the job may be running there, and a second run here would
// run it twice; the worker's own failures end it through its exit or Story 8's
// timers.
func (m *Model) reportRefused(e *workerEntry, r wire.Refused, now time.Time) []wire.Frame {
	i, stale := m.fenced(e.ID, r.Job, r.Attempt)
	if stale != nil {
		return stale
	}
	if !m.queue.store.Jobs[i].RemoteStarted.IsZero() {
		log.For("remote").Warn("worker.refusal_after_start", "worker", e.ID, "job", r.Job, "reason", r.Reason)
		return nil
	}
	note := "worker " + e.ID + " refused it"
	if r.Reason != "" {
		note += ": " + r.Reason
	}
	m.sendLocal(i, note, now, false)
	return nil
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

// snapshotTimeout bounds one snapshot (remote job workers spec, "Snapshot"); a
// variable only so a test can shorten it.
var snapshotTimeout = 5 * time.Minute

// The RemoteNote of a remote-eligible job that runs locally because no idle
// worker could take it, and of a dependent whose prerequisite ran locally (the
// owner, 2026-11-28: it stays with its prerequisite's machine).
const (
	noWorkerIdle   = "no worker was idle"
	afterLocalNote = "its prerequisite ran locally"
	// workspaceOffNote is the note of a job sent local at dispatch because its
	// workspace no longer has remote jobs on.
	workspaceOffNote = "its workspace no longer has remote jobs on"
)

// afterLocalJob reports whether r has an After prerequisite among jobs that
// ended with no Worker: it ran on this host, as sched.PickRemote reads it.
func afterLocalJob(jobs []sched.Record, r sched.Record) bool {
	return r.After != 0 && slices.ContainsFunc(jobs, func(p sched.Record) bool {
		return p.ID == r.After && p.Worker == ""
	})
}

// workerSnapshot is a snapshot job's result: the job and attempt it was taken
// for, the worker it was for, and the snapshot or why there is none.
type workerSnapshot struct {
	job     sched.JobID
	attempt int
	worker  string
	snap    remote.Snapshot
	err     error
}

// runWorkerSnapshot is the snapshot job: it finds the job's repository and
// takes its snapshot into <jobDir>/source/<attempt>, against the commit the
// worker holds for the repo (heads). Everything it reads was copied first: a
// job reads no model state. ctx bounds it, and the model cancels it when the job
// stops running on the worker.
func runWorkerSnapshot(ctx context.Context, rec sched.Record, jobDir, worker string, heads map[string]string, patterns []string) Job {
	return func() any {
		res := workerSnapshot{job: rec.ID, attempt: rec.Attempt, worker: worker}
		t, err := remoteTargetOf(rec, jobDir)
		if err != nil {
			res.err = err
			return res
		}
		outDir := filepath.Join(jobDir, remoteSourceDir, strconv.Itoa(rec.Attempt))
		res.snap, res.err = remote.TakeSnapshot(ctx, t.checkout, heads[t.repo], patterns, outDir)
		return res
	}
}

// snapshotNote is the RemoteNote of a job whose snapshot failed: the error's
// text, with a timeout said as one.
func snapshotNote(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("the snapshot took longer than %s", snapshotTimeout)
	}
	return err.Error()
}

// idleWorkers is the workers a job may be given now, longest idle first (then
// by ID): connected, idle, not left or draining, of the model's own build, still
// enrolled, and with at least the whole path of a job of their credential left:
// its snapshot, the wait for its acceptance, the worker's own preparing, the
// job's cap and the grace after it (remote job workers spec, "Timings"), so the
// job's last moment is inside the credential's life.
func (m *Model) idleWorkers(now time.Time) []string {
	path := snapshotTimeout + OfferAcceptWait + RemotePrepareCap + RemoteJobCap + WorkerGrace
	var ids []string
	for id, e := range m.workers {
		w := m.remote.worker(id)
		if !e.Connected || !e.Idle || e.Left || e.Draining || e.Build != m.build ||
			w == nil || w.expires.Sub(now) < path {
			continue
		}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if c := m.workers[a].IdleSince.Compare(m.workers[b].IdleSince); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return ids
}

// dispatchRemote hands the queued remote-eligible jobs to the idle workers
// (sched.PickRemote), in queue order, before local admission looks at them:
// each pick is set Running on its worker with its snapshot started, and each
// job PickRemote leaves in local is sent local at once (Placement ""): its note
// is "no worker was idle", or "its prerequisite ran locally" for a dependent of
// a job that ran here. It works over the records local admission would
// consider: a queued record whose lock could not be tested is left out, since
// a shim may be behind it. Loop goroutine only.
func (m *Model) dispatchRemote(now time.Time) {
	q := m.queue
	if !slices.ContainsFunc(q.store.Jobs, func(r sched.Record) bool {
		return r.State == sched.Queued && r.Placement == sched.PlaceRemote
	}) {
		return
	}
	considered := slices.DeleteFunc(slices.Clone(q.store.Jobs), func(r sched.Record) bool {
		_, untested := q.unprobed[r.ID]
		return untested
	})
	picks, local := sched.PickRemote(considered, m.idleWorkers(now))
	for _, id := range local {
		if i := q.index(id); i >= 0 {
			note := noWorkerIdle
			if afterLocalJob(considered, q.store.Jobs[i]) {
				note = afterLocalNote
			}
			q.store.Jobs[i].Placement, q.store.Jobs[i].RemoteNote = "", note
		}
	}
	for _, p := range picks {
		i := q.index(p.Job)
		if i < 0 {
			continue
		}
		if !m.stillShips(q.store.Jobs[i]) {
			// Judged here, before the worker is touched or anything is
			// snapshotted: the worker stays idle and the job runs locally.
			q.store.Jobs[i].Placement, q.store.Jobs[i].RemoteNote = "", workspaceOffNote
			log.For("remote").Info("worker.job_local", "job", int64(p.Job), "worker", "", "note", workspaceOffNote)
			continue
		}
		m.startRemote(i, p.Worker, now)
	}
	if len(picks)+len(local) > 0 {
		q.moved()
		m.saveQueueQuiet("dispatch")
	}
}

// stillShips reports whether a picked job may be shipped now: one a submission
// forced (--remote) always may, and any other only while its workspace still
// has remote jobs on (an unregistered or switched-off workspace no longer
// does). Only opted-in workspaces' and forced jobs' files leave the host.
func (m *Model) stillShips(rec sched.Record) bool {
	if rec.RemoteForced {
		return true
	}
	ws, ok := m.workspaceRemoteFor(rec.Cwd)
	return ok && ws.On
}

// startRemote sets job i Running on worker and starts its snapshot: a
// background job with a deadline of snapshotTimeout whose cancel the model
// keeps (stopSnapshot). The offer waits for the snapshot. The worker is busy
// from now.
func (m *Model) startRemote(i int, worker string, now time.Time) {
	q := m.queue
	rec := &q.store.Jobs[i]
	log.For("remote").Info("worker.job_picked", "job", int64(rec.ID), "worker", worker, "attempt", rec.Attempt)
	rec.State, rec.Started, rec.PID, rec.Worker = sched.Running, now, 0, worker
	rec.RemoteCommit, rec.RemoteBundle, rec.RemoteStarted = "", false, time.Time{}
	delete(q.waiting, rec.ID)
	e := m.workers[worker]
	e.Idle, e.Job, e.Attempt = false, rec.ID, rec.Attempt
	e.OfferedAt, e.Accepted, e.Started = time.Time{}, false, false
	// A forced job's workspace may have no entry, or one that is off: its own
	// patterns apply when an entry exists, the defaults otherwise.
	setting, _ := m.workspaceRemoteFor(rec.Cwd)
	ctx, cancel := context.WithTimeout(context.Background(), snapshotTimeout)
	m.stopSnapshot(rec.ID)
	if m.snapshots == nil {
		m.snapshots = map[sched.JobID]snapshotRun{}
	}
	m.snapshots[rec.ID] = snapshotRun{attempt: rec.Attempt, cancel: cancel}
	m.spawnBackground(runWorkerSnapshot(ctx, *rec, q.jobDir(rec.ID), worker, maps.Clone(e.Heads), setting.SecretPatterns))
}

// stopSnapshot cancels job id's snapshot, if one is in flight, and forgets it.
// It is called wherever a job stops running on its worker; a snapshot that
// finishes for a job that moved on is dropped by the fence anyway, so this only
// saves its work.
func (m *Model) stopSnapshot(id sched.JobID) {
	if run, ok := m.snapshots[id]; ok {
		run.cancel()
		delete(m.snapshots, id)
	}
}

// deliverWorkerSnapshot takes a snapshot job's result. One for a job that is no
// longer running on that worker at that attempt is dropped. A failed one sends
// the job back to local with the error's text as its note; a good one records
// the commit and whether a bundle goes with it, saves, and only then sends the
// offer. A save that fails sends the job back to local too, with the save's
// error as its note: an offer for a job jobs.json does not hold the commit of
// would be one a restart sends local while the worker runs it.
func (m *Model) deliverWorkerSnapshot(r workerSnapshot) {
	if run, ok := m.snapshots[r.job]; ok && run.attempt == r.attempt {
		run.cancel()
		delete(m.snapshots, r.job)
	}
	i, ok := m.currentAttempt(r.worker, int64(r.job), r.attempt)
	if !ok {
		log.For("remote").Info("worker.snapshot_stale", "job", int64(r.job), "worker", r.worker, "attempt", r.attempt)
		return
	}
	now := m.remote.clock()
	if r.err == nil && r.snap.Commit == "" {
		r.err = errors.New("the snapshot named no commit")
	}
	if r.err != nil {
		m.returnLocal(i, snapshotNote(r.err), now)
		return
	}
	q := m.queue
	rec := &q.store.Jobs[i]
	rec.RemoteCommit, rec.RemoteBundle = r.snap.Commit, r.snap.Bundle != ""
	q.moved()
	if err := m.saveQueue(); err != nil {
		log.For("remote").Warn("worker.snapshot_save_failed", "job", int64(r.job), "worker", r.worker, "err", err)
		m.returnLocal(i, err.Error(), now)
		return
	}
	offer, err := m.offerFor(*rec)
	if err != nil {
		m.returnLocal(i, err.Error(), now)
		return
	}
	if e := m.workers[r.worker]; e != nil {
		e.OfferedAt = now
	}
	m.orderWorker(r.worker, offer)
}

// returnLocal sends job i, running on a worker, back to queued as a local
// job: its worker and placement cleared, note as its RemoteNote, its snapshot
// stopped, and no requeue counted (its attempt and its place in line are
// unchanged). The worker is freed (idle again), and the admission pass that
// follows starts the job locally if it fits.
func (m *Model) returnLocal(i int, note string, now time.Time) {
	m.sendLocal(i, note, now, true)
}

// sendLocal is returnLocal, with idle saying whether the worker that held the
// job is idle once it is off it: a worker that refused an offer is not, until
// it says state idle itself (reportRefused), and the pass that follows must not
// hand it the next job at once.
func (m *Model) sendLocal(i int, note string, now time.Time, idle bool) {
	q := m.queue
	rec := &q.store.Jobs[i]
	log.For("remote").Info("worker.job_local", "job", int64(rec.ID), "worker", rec.Worker, "note", note)
	worker, id := rec.Worker, rec.ID
	m.stopSnapshot(id)
	rec.State, rec.Started = sched.Queued, time.Time{}
	rec.Worker, rec.Placement, rec.RemoteNote = "", "", note
	rec.RemoteCommit, rec.RemoteBundle, rec.RemoteStarted = "", false, time.Time{}
	e := m.workers[worker]
	held := e != nil && e.Job == id
	m.freeWorker(worker, id, now)
	if held && !idle {
		e.Idle = false
	}
	q.moved()
	m.saveQueueQuiet("remote")
	m.admitJobs()
}

// freeWorker takes job off worker's entry: it holds nothing now, and it is
// idle again unless it is not connected, has left or is draining. IdleSince is
// now. An entry that holds another job is left as it is.
func (m *Model) freeWorker(worker string, job sched.JobID, now time.Time) {
	e := m.workers[worker]
	if e == nil || e.Job != job {
		return
	}
	e.Job, e.Attempt, e.OfferedAt, e.Accepted, e.Started = 0, 0, time.Time{}, false, false
	if e.Connected && !e.Draining && !e.Left {
		e.Idle, e.IdleSince = true, now
	}
}

// appendOutput appends data, which starts at byte offset of the job's output,
// to the log at path, which it makes (mode 0600, as a shim's is) when it is
// absent, and returns the length the log has after. What the log already holds
// is not written again: a chunk wholly inside it adds nothing and an
// overlapping one only its new bytes. A chunk that starts past the end of the
// log is not written: the gap would put the output in the wrong place.
func appendOutput(path string, offset int64, data []byte) (have int64, err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	have = info.Size()
	if offset > have || offset+int64(len(data)) <= have {
		return have, nil
	}
	n, err := f.Write(data[have-offset:])
	return have + int64(n), err
}

// reportChunk appends a chunk of the job's output to its output.log at the
// chunk's offset and answers with an ack at the length the daemon holds. A
// write that fails is logged and answered with the length the daemon still
// holds, so the worker sends it again.
func (m *Model) reportChunk(e *workerEntry, c wire.Chunk) []wire.Frame {
	i, stale := m.fenced(e.ID, c.Job, c.Attempt)
	if stale != nil {
		return stale
	}
	id := m.queue.store.Jobs[i].ID
	have, err := appendOutput(filepath.Join(m.queue.jobDir(id), sched.LogFile), c.Offset, c.Data)
	if err != nil {
		log.For("remote").Warn("worker.chunk_failed", "worker", e.ID, "job", int64(id), "offset", c.Offset, "err", err)
	}
	return []wire.Frame{{Type: wire.TypeAck, Ack: &wire.Ack{Job: c.Job, Attempt: c.Attempt, Offset: have}}}
}

// reportExit records a worker's report that the job ended. exit.json is
// written first, through sched.WriteExit as the shim writes it: when that fails
// nothing else changes and the request is refused, so the worker, which keeps
// its exit until it is acknowledged, sends it again. Then the worker is freed,
// before the job settles, so the dependents the settle releases find it idle
// and, with its prerequisite's affinity, go to it; and the job settles as a
// local end does (settleGone, with the exit as what its pass observed), which
// ends it cancelled when a cancel was asked for, failed for a non-zero code, a
// signal or the worker's own error, and done otherwise. The worker's Error is
// exit.json's and the exit record's Error only for a job that never reported
// started (it could not start); for one that did it is the record's Failure,
// so a job stopped at the cap or for a full spool does not read as one that
// could not start. The ack carries the output the daemon holds, measured
// before the settle, and Exit.
func (m *Model) reportExit(e *workerEntry, x wire.Exit, now time.Time) ([]wire.Frame, error) {
	i, stale := m.fenced(e.ID, x.Job, x.Attempt)
	if stale != nil {
		return stale, nil
	}
	q := m.queue
	id := q.store.Jobs[i].ID
	exit := sched.Exit{Code: x.Code, Signal: x.Signal, Ended: now, MaxRSSKB: x.MaxRSSKB, Error: x.Error, CPUSeconds: x.CPUSeconds}
	started := !q.store.Jobs[i].RemoteStarted.IsZero()
	if started {
		// The worker's error for a job that ran (the cap, a full spool) is why
		// it was stopped, not a failure to start: an exit's Error reads as the
		// second (startFailed), so it goes to the record's Failure instead.
		exit.Error = ""
	}
	if err := sched.WriteExit(q.jobDir(id), exit); err != nil {
		return nil, fmt.Errorf("record job %d's exit: %w", id, err)
	}
	// The wall time is logged, not kept: the record's own start and end give it.
	log.For("remote").Info("worker.exit", "worker", e.ID, "job", int64(id), "code", x.Code, "signal", x.Signal, "wall_seconds", x.WallSeconds)
	offset := m.outputLen(id)
	m.freeWorker(e.ID, id, now)
	m.stopSnapshot(id)
	if started {
		q.store.Jobs[i].Failure = x.Error
	}
	m.settleGone(i, jobObs{id: id, gone: true, exit: &exit}, now)
	m.afterSettle()
	return []wire.Frame{{Type: wire.TypeAck, Ack: &wire.Ack{Job: x.Job, Attempt: x.Attempt, Offset: offset, Exit: true}}}, nil
}

// WorkerSource is the file of part ("bundle" or "patch") of the snapshot of
// job at attempt that the web layer serves to worker (WebHost.WorkerSource):
// <job dir>/source/<attempt>/<name>. It is ErrWorkerSource unless the job is
// running on that worker at that attempt (currentAttempt), its snapshot is
// done (RemoteCommit is set), the part is one the job has (a job whose worker
// already held the commit has no bundle) and the file is a regular file. The
// path is built from the job's own directory, never from anything the worker
// sent. Loop goroutine only.
func (m *Model) WorkerSource(worker string, job sched.JobID, attempt int, part string) (string, error) {
	i, ok := m.currentAttempt(worker, int64(job), attempt)
	if !ok {
		return "", ErrWorkerSource
	}
	rec := m.queue.store.Jobs[i]
	var name string
	switch {
	case rec.RemoteCommit == "":
		return "", ErrWorkerSource
	case part == "bundle" && rec.RemoteBundle:
		name = remoteBundleName
	case part == "patch":
		name = remotePatchName
	default:
		return "", ErrWorkerSource
	}
	path := filepath.Join(m.queue.jobDir(rec.ID), remoteSourceDir, strconv.Itoa(rec.Attempt), name)
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return "", ErrWorkerSource
	}
	return path, nil
}
