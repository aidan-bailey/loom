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
