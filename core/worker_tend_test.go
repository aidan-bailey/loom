package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tendModel is Story 7's dispatchModel with the remote store's clock fixed at
// workerT0.
func tendModel(t *testing.T) (*Model, string) {
	t.Helper()
	m, repo := dispatchModel(t)
	m.remote.now = func() time.Time { return workerT0 }
	return m, repo
}

// workerJob enrolls worker (at workerT0, for WorkerMaxAge), seeds a remote job
// running on it whose snapshot is done, and connects the worker: it holds the
// job, and the job has started, when started says so; otherwise the job's
// offer went out at workerT0 and no answer came. It returns the job's ID.
func workerJob(t *testing.T, m *Model, repo, worker string, started bool) sched.JobID {
	t.Helper()
	enrollWorker(m, worker, workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, worker, func(r *sched.Record) {
		r.RemoteCommit = "abc"
		if started {
			r.RemoteStarted = workerT0
		}
	})
	hello := helloOf(m)
	if started {
		hello.Held = &wire.Held{Job: int64(id), Attempt: 0}
	}
	connectWorker(t, m, worker, 1, hello)
	return id
}

func TestLoseRemote_RequeuesLocallyAsTheNextAttemptAndCancelsTheOldOne(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)

	m.loseRemote(m.queue.index(id), "worker w-00000001 was lost")

	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Empty(t, rec.Worker)
	assert.Empty(t, rec.Placement, "the next attempt runs here, not on a worker again")
	assert.Equal(t, "worker w-00000001 was lost", rec.RemoteNote)
	assert.Equal(t, 1, rec.Attempt)
	assert.Equal(t, 1, rec.Requeues)
	assert.Empty(t, rec.RemoteCommit, "the old attempt's snapshot is not this one's")
	assert.Equal(t, []string{"FOO"}, rec.RemoteEnv)
	assert.NotNil(t, m.remote.worker("w-00000001"), "a lost job does not revoke its worker's credential")
	e := m.workers["w-00000001"]
	assert.Zero(t, e.Job, "the worker holds nothing")
	assert.False(t, e.Idle, "and is not idle until it says so: it may still be stopping the old attempt")
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, "w-00000001", orders[0].Worker)
	assert.Equal(t, cancelFrame(id, 0), orders[0].Frame, "for the attempt that was taken away")
}

func TestLoseRemote_TheQueuesRuleDecidesBetweenARequeueAndLost(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edit     func(*sched.Record)
		requeued bool
	}{
		{"a requeue is left", func(r *sched.Record) { r.Requeues = sched.MaxRequeues - 1 }, true},
		{"the requeues are used up", func(r *sched.Record) { r.Requeues = sched.MaxRequeues }, false},
		{"--no-requeue", func(r *sched.Record) { r.NoRequeue = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := tendModel(t)
			enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
			id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
				r.RemoteCommit, r.RemoteStarted = "abc", workerT0
				tc.edit(r)
			})

			m.loseRemote(m.queue.index(id), "worker w-00000001 was lost")

			rec := wqRecord(t, m, id)
			if tc.requeued {
				assert.NotEqual(t, sched.Lost, rec.State)
				assert.Equal(t, sched.MaxRequeues, rec.Requeues)
				assert.Equal(t, 1, rec.Attempt)
				return
			}
			assert.Equal(t, sched.Lost, rec.State)
			assert.Equal(t, "worker w-00000001 was lost", rec.Failure, "the note is the reason it was lost")
			assert.Equal(t, 0, rec.Attempt, "not run again")
			assert.Equal(t, "w-00000001", rec.Worker, "the worker that ran it stays on its record")
		})
	}
}

func TestLoseRemote_ACancelledJobEndsCancelledAndIsNotRunAgain(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
		r.RemoteCommit, r.RemoteStarted, r.CancelReason = "abc", workerT0, "with loom job cancel"
	})

	m.loseRemote(m.queue.index(id), "worker w-00000001 was lost")

	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Cancelled, rec.State)
	assert.Equal(t, "worker w-00000001 was lost", rec.Failure)
	assert.Equal(t, 0, rec.Attempt)
	assert.Equal(t, 0, rec.Requeues)
}

func TestRetireWorker_RevokesTheCredentialDropsTheEntryAndDrainsAConnectedWorker(t *testing.T) {
	m, _ := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	enrollWorker(m, "w-00000002", workerT0, WorkerMaxAge)
	connectWorker(t, m, "w-00000001", 1, helloOf(m))

	m.retireWorker("w-00000001", "its credential expired")

	assert.Nil(t, m.remote.worker("w-00000001"))
	assert.NotNil(t, m.remote.worker("w-00000002"), "only that worker's")
	assert.NotContains(t, m.workers, "w-00000001")
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, "w-00000001", orders[0].Worker)
	assert.Equal(t, wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: "its credential expired"}}, orders[0].Frame)
}

func TestRetireWorker_ADisconnectedOrUnknownWorkerIsOrderedNothing(t *testing.T) {
	m, _ := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	connectWorker(t, m, "w-00000001", 1, helloOf(m))
	m.WorkerDisconnected("w-00000001", 1)

	m.retireWorker("w-00000001", "it was lost")
	m.retireWorker("w-deadbeef", "nobody")

	assert.Nil(t, m.remote.worker("w-00000001"), "a worker nobody can reach is still revoked")
	assert.NotContains(t, m.workers, "w-00000001")
	assert.Empty(t, ordersIn(m.Drain().Events), "and nothing is sent to a worker with no connection")
}
