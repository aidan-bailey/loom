package core

import (
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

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
