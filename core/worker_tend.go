package core

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

// startDeadline is how long after its pick (Started) a job a worker holds may
// go without a started: the snapshot's deadline, the wait for its acceptance,
// the worker's own cap on preparing it and the grace period. It counts from the
// pick because nothing else survives a reconnect, whose hello zeroes
// OfferedAt, and a restart, which forgets the registry. The constants are Story
// 7's.
func startDeadline() time.Duration {
	return snapshotTimeout + OfferAcceptWait + RemotePrepareCap + WorkerGrace
}

// The notes a remote job takes when a timer sends it back or ends it.
func workerCapNote(id string) string {
	return fmt.Sprintf("worker %s passed the %dm cap", id, int(RemoteJobCap/time.Minute))
}

func workerStartNote(id string) string {
	return "worker " + id + " did not start it in time"
}

func workerOfferNote(id string) string {
	return fmt.Sprintf("worker %s did not take it within %s", id, OfferAcceptWait)
}

func workerCancelNote(id string) string {
	return "worker " + id + " was unreachable when the job was cancelled"
}

// workerLostNote is the note of a job whose worker was lost: its
// RemoteNote when the job is requeued to run here, its Failure when it ends
// Lost.
func workerLostNote(id string) string { return "worker " + id + " was lost" }

// cancelOrder is the cancel frame for job at attempt.
func cancelOrder(job sched.JobID, attempt int) wire.Frame {
	return wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: int64(job), Attempt: attempt}}
}

// letGo takes job off worker's entry, as freeWorker does, but leaves the
// worker out of the idle pool: a worker whose job was taken away may still be
// stopping it, and says state idle when it is done.
func (m *Model) letGo(worker string, job sched.JobID, now time.Time) {
	e := m.workers[worker]
	held := e != nil && e.Job == job
	m.freeWorker(worker, job, now)
	if held {
		e.Idle = false
	}
}

// loseRemote takes job i, which a worker holds, off it for good, with note as
// the reason (remote job workers spec, "Failures"): the worker is told to
// cancel the old attempt, and the job is requeued locally as the next attempt
// under the queue's rule (not NoRequeue, and Requeues below MaxRequeues), with
// Placement cleared so it runs here and note as its RemoteNote. Otherwise it
// ends Lost with note as its Failure. A cancelled job is never run again: it
// ends Cancelled. The worker's credential is left alone. Loop goroutine only.
func (m *Model) loseRemote(i int, note string) { m.loseRemoteFor(i, note, true) }

// loseRemoteFor is loseRemote, with the cancel order sent only when order is
// true: a hello's reply (Task 8.6) carries the frames itself.
func (m *Model) loseRemoteFor(i int, note string, order bool) {
	q := m.queue
	rec := &q.store.Jobs[i]
	now := m.remote.clock()
	worker, id := rec.Worker, rec.ID
	log.For("remote").Warn("worker.job_lost", "job", int64(id), "worker", worker, "attempt", rec.Attempt, "note", note)
	if order {
		m.orderWorker(worker, cancelOrder(id, rec.Attempt))
	}
	m.stopSnapshot(id)
	m.letGo(worker, id, now)
	switch {
	case rec.CancelReason != "":
		rec.Failure = note
		m.finishJob(i, sched.Cancelled, now)
	case !rec.NoRequeue && rec.Requeues < sched.MaxRequeues:
		m.requeueJob(i, note, now)
		if rec.State == sched.Queued {
			rec.Placement, rec.RemoteNote = "", note
		}
	default:
		rec.Failure = note
		m.finishJob(i, sched.Lost, now)
	}
	m.afterSettle()
}

// retireWorker ends a worker for good, why being what it is told: its
// credential is revoked (revokeWorker), and once that has saved a connected
// worker is ordered to drain and its registry entry is dropped. A revoke that
// fails leaves the entry, and the next tick tries again. The web layer ends the
// worker's connection when its credential no longer answers. Loop goroutine
// only.
func (m *Model) retireWorker(id string, why string) {
	if err := m.revokeWorker(id); err != nil {
		log.For("remote").Warn("worker.retire_failed", "worker", id, "err", err)
		return
	}
	m.orderWorker(id, wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: why}})
	delete(m.workers, id)
	log.For("remote").Info("worker.retired", "worker", id, "why", why)
}

// tendWorkers is the timers of the jobs workers hold, on the queue's tick
// (remote job workers spec, "Failures"). Each remote job is looked at once,
// found by ID so a settle that trims the store can't move one still to be
// visited. A queue whose jobs.json failed to load is left alone: its store is
// empty though the file holds jobs, so no worker would look busy and every one
// would be retired. Loop goroutine only.
func (m *Model) tendWorkers(now time.Time) {
	q := m.queue
	if !q.ready() || q.loadErr != nil {
		return
	}
	var ids []sched.JobID
	for _, r := range q.store.Jobs {
		if r.Remote() {
			ids = append(ids, r.ID)
		}
	}
	for _, id := range ids {
		m.tendJob(id, now)
	}
	m.tendPool(now)
}

// awayPast says the worker of a remote job, e, has been away from the daemon
// for WorkerGrace: disconnected that long, or, with no entry (the daemon
// restarted and the worker has not yet reconnected), since the queue was
// loaded.
func (m *Model) awayPast(e *workerEntry, now time.Time) bool {
	switch {
	case e == nil:
		return now.Sub(m.queue.bootAt) >= WorkerGrace
	case !e.Connected:
		return now.Sub(e.Since) >= WorkerGrace
	}
	return false
}

// offerMayHaveGone says rec's worker may have been given the job: it started,
// or an offer went out (OfferedAt), or the worker holds it (Accepted, which a
// hello that holds the job sets while it clears OfferedAt), or, for a worker
// with no entry (the daemon restarted), the snapshot had finished, so an offer
// may have. It is false for a job whose snapshot is still being taken, which no
// worker has heard of.
func offerMayHaveGone(rec sched.Record, e *workerEntry) bool {
	switch {
	case !rec.RemoteStarted.IsZero():
		return true
	case e == nil:
		return rec.RemoteCommit != ""
	}
	return !e.OfferedAt.IsZero() || e.Accepted
}

// dropRemote takes job i off a worker that can't be expected to finish it,
// with note: through loseRemote when the worker may have been given it (a
// requeue counted, or Lost under --no-requeue), and through returnLocal, which
// counts nothing, when no offer ever went out and the job never ran.
func (m *Model) dropRemote(i int, note string, now time.Time) {
	rec := m.queue.store.Jobs[i]
	if offerMayHaveGone(rec, m.workers[rec.Worker]) {
		m.loseRemote(i, note)
		return
	}
	m.returnLocal(i, note, now)
}

// tendJob applies the timers to job id, when a worker still holds it. In
// order: past the job's cap from its start; its worker away past the grace
// period (the worker is retired too); an offer waiting for its answer, which
// goes back to local once it is not answered in OfferAcceptWait; a job that has
// not started within startDeadline of its pick. Only the first that holds acts.
func (m *Model) tendJob(id sched.JobID, now time.Time) {
	q := m.queue
	i := q.index(id)
	if i < 0 || !q.store.Jobs[i].Remote() {
		return
	}
	rec := q.store.Jobs[i]
	if rec.CancelReason != "" {
		m.tendCancel(i, now) // a cancelled job is never lost or sent back
		return
	}
	worker := rec.Worker
	e := m.workers[worker]
	started := !rec.RemoteStarted.IsZero()
	switch {
	case started && now.Sub(rec.RemoteStarted) >= RemoteJobCap+WorkerGrace:
		m.loseRemote(i, workerCapNote(worker))
	case m.awayPast(e, now):
		note := workerLostNote(worker)
		m.dropRemote(i, note, now)
		m.retireWorker(worker, note)
	case e == nil:
		// A restart: the worker has until the grace period ends to reconnect.
	case !started && !e.Accepted && !e.OfferedAt.IsZero():
		// An offer waiting for its answer. A worker that is not connected has
		// the grace period to come back, and its hello offers the job again.
		if e.Connected && now.Sub(e.OfferedAt) >= OfferAcceptWait {
			m.orderWorker(worker, cancelOrder(id, rec.Attempt))
			m.letGo(worker, id, now) // its accepted may be in flight: not idle until it says so
			m.returnLocal(i, workerOfferNote(worker), now)
		}
	case !started && now.Sub(rec.Started) >= startDeadline():
		m.dropRemote(i, workerStartNote(worker), now)
	}
}

// adoptRemote settles, at boot, what a dead daemon left of the jobs workers
// held (remote job workers spec, "Failures"), in the two cases the daemon can
// prove from its own files. A remote record whose exit.json is in its folder
// (written through sched.WriteExit before the daemon died, and not yet
// settled) settles from it as a local end does. One with no RemoteCommit, whose
// snapshot never finished, goes back to local, since no offer for it can be
// rebuilt and its source may be half written. Every other remote record waits
// for its worker to reconnect, or for tendWorkers to lose it. It runs by ID,
// since a settle may trim the store.
func (m *Model) adoptRemote(now time.Time) {
	q := m.queue
	var ids []sched.JobID
	for _, r := range q.store.Jobs {
		if r.Remote() {
			ids = append(ids, r.ID)
		}
	}
	for _, id := range ids {
		i := q.index(id)
		if i < 0 || !q.store.Jobs[i].Remote() {
			continue
		}
		exit, err := sched.ReadExit(q.jobDir(id))
		if err == nil {
			m.settleGone(i, jobObs{id: id, gone: true, exit: &exit}, now)
			m.afterSettle()
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			log.For("remote").Warn("worker.exit_unreadable", "job", int64(id), "err", err)
		}
		if q.store.Jobs[i].RemoteCommit == "" {
			m.returnLocal(i, "the daemon restarted before its snapshot was finished", now)
		}
	}
}

// cancelRemote carries out the cancel of job i, which a worker holds and whose
// CancelReason cancelJob has recorded and saved: the worker is ordered to
// cancel it. A job whose process never started (RemoteStarted zero: its
// snapshot is still being taken, or its offer is out) has nothing to wait for
// and is cancelled at once, as a waiting job is (its worker idle again when no
// offer went out, and otherwise when it says so): a later answer from the worker
// fails the fence and is answered with a cancel. Otherwise the job ends with
// the worker's exit (settleGone ends it Cancelled), or tendCancel gives up on
// it after the grace period. Loop goroutine only.
func (m *Model) cancelRemote(i int) {
	q := m.queue
	rec := q.store.Jobs[i]
	now := m.remote.clock()
	m.orderWorker(rec.Worker, cancelOrder(rec.ID, rec.Attempt))
	if rec.RemoteStarted.IsZero() {
		m.stopSnapshot(rec.ID)
		if offerMayHaveGone(rec, m.workers[rec.Worker]) {
			m.letGo(rec.Worker, rec.ID, now) // it may hold the job: idle when it says so
		} else {
			m.freeWorker(rec.Worker, rec.ID, now) // it never heard of it, so it never will
		}
		m.finishJob(i, sched.Cancelled, now)
		m.afterSettle()
		return
	}
	if q.remoteCancels == nil {
		q.remoteCancels = map[sched.JobID]time.Time{}
	}
	q.remoteCancels[rec.ID] = now
}

// tendCancel marks cancelled job i, which a worker still holds, once WorkerGrace
// has passed since its cancel was asked for and no exit has come: its worker is
// unreachable or dead. A cancel with no recorded time (asked before a restart)
// starts its clock now. Its worker's later reports fail the fence.
func (m *Model) tendCancel(i int, now time.Time) {
	q := m.queue
	rec := &q.store.Jobs[i]
	at, ok := q.remoteCancels[rec.ID]
	if !ok {
		if q.remoteCancels == nil {
			q.remoteCancels = map[sched.JobID]time.Time{}
		}
		q.remoteCancels[rec.ID] = now
		return
	}
	if now.Sub(at) < WorkerGrace {
		return
	}
	worker := rec.Worker
	log.For("remote").Warn("worker.cancel_unanswered", "job", int64(rec.ID), "worker", worker)
	m.stopSnapshot(rec.ID)
	m.letGo(worker, rec.ID, now)
	rec.Failure = workerCancelNote(worker)
	m.finishJob(i, sched.Cancelled, now)
	m.afterSettle()
}

// tendPool retires the workers that hold no job and are gone: a registry
// entry disconnected for WorkerGrace (the worker has killed its job and
// exited by then, so its slot is freed rather than held until its credential's
// maximum age), one that sent leaving, and a stored worker whose credential
// has expired, or that has no entry at all (a join answer that was lost, or a
// restart the worker did not come back from) once WorkerGrace has passed since
// its enrolment or the daemon's boot, whichever is later. A worker with a job
// running on it is left to the job's own end or loss. Loop goroutine only.
func (m *Model) tendPool(now time.Time) {
	for _, id := range slices.Sorted(maps.Keys(m.workers)) {
		e := m.workers[id]
		if e == nil || m.remoteJobOf(id) >= 0 {
			continue
		}
		switch {
		case !e.Connected && now.Sub(e.Since) >= WorkerGrace:
			m.retireWorker(id, workerLostNote(id))
		case e.Left:
			m.retireWorker(id, "the worker left")
		}
	}
	for _, w := range slices.Clone(m.remote.workers) {
		if m.remoteJobOf(w.id) >= 0 {
			continue
		}
		_, known := m.workers[w.id]
		since := w.enrolled
		if boot := m.queue.bootAt; boot.After(since) {
			since = boot
		}
		switch {
		case !now.Before(w.expires):
			m.retireWorker(w.id, "its credential expired")
		case !known && now.Sub(since) >= WorkerGrace:
			m.retireWorker(w.id, "it never connected")
		}
	}
}

// reconnectFrames is what Story 8 adds to the answer to a worker's hello, for
// the job running on it, after Story 7's assignmentFrames. A job that has
// started and that the hello's Held doesn't name is lost at once: it can't be
// offered again, since a second run at the same attempt would splice two runs
// in one output.log, and the worker holds nothing to cancel, so no order goes
// out (the reply is the worker's next frame, and an order event could pass
// it). A job with a cancel pending that the hello does hold gets the cancel
// again in the reply, since the order may have been lost while the worker was
// disconnected. A job that has not started is Story 7's: offered again.
func (m *Model) reconnectFrames(e *workerEntry, held *wire.Held) []wire.Frame {
	i := m.remoteJobOf(e.ID)
	if i < 0 {
		return nil
	}
	rec := m.queue.store.Jobs[i]
	holds := held != nil && held.Job == int64(rec.ID) && held.Attempt == rec.Attempt
	switch {
	case holds && rec.CancelReason != "":
		return []wire.Frame{cancelOrder(rec.ID, rec.Attempt)}
	case !holds && !rec.RemoteStarted.IsZero():
		m.loseRemoteFor(i, workerLostNote(e.ID), false)
	}
	return nil
}
