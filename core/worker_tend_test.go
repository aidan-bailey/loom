package core

import (
	"errors"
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
	m.queue.bootAt = workerT0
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

func TestTendWorkers_AWorkerAwayPastTheGraceLosesItsJobAndIsRetired(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	m.WorkerDisconnected("w-00000001", 1)

	m.tendWorkers(workerT0.Add(WorkerGrace - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote(), "inside the grace period the job stays on its worker")
	assert.NotNil(t, m.remote.worker("w-00000001"))

	m.tendWorkers(workerT0.Add(WorkerGrace))
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Equal(t, "worker w-00000001 was lost", rec.RemoteNote)
	assert.Equal(t, 1, rec.Attempt, "requeued as the next attempt")
	assert.Nil(t, m.remote.worker("w-00000001"), "a lost worker's credential is revoked")
	assert.NotContains(t, m.workers, "w-00000001")
}

func TestTendWorkers_AConnectedWorkerIsNeverLostForSilence(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)

	m.tendWorkers(workerT0.Add(RemoteJobCap))

	assert.True(t, wqRecord(t, m, id).Remote(), "nothing but its connection's loss counts: a quiet job is a long one")
	assert.NotNil(t, m.remote.worker("w-00000001"))
}

func TestTendWorkers_AJobWhoseWorkerIsLostBeforeAnyOfferWentOutGoesBackToLocalForFree(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*sched.Record)
	}{
		{"a plain job", func(*sched.Record) {}},
		{"--no-requeue", func(r *sched.Record) { r.NoRequeue = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := tendModel(t)
			enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
			id := seedRemote(t, m, repo, "w-00000001", tc.edit) // no RemoteCommit: the snapshot is in flight
			connectWorker(t, m, "w-00000001", 1, helloOf(m))
			m.WorkerDisconnected("w-00000001", 1)

			m.tendWorkers(workerT0.Add(WorkerGrace))

			rec := wqRecord(t, m, id)
			assert.NotEqual(t, sched.Lost, rec.State, "it never ran: it is not lost, whatever --no-requeue says")
			assert.False(t, rec.Remote())
			assert.Empty(t, rec.Placement)
			assert.Equal(t, "worker w-00000001 was lost", rec.RemoteNote)
			assert.Equal(t, 0, rec.Attempt, "no attempt was run")
			assert.Equal(t, 0, rec.Requeues, "and no requeue is counted")
			assert.Nil(t, m.remote.worker("w-00000001"), "the worker is still retired")
		})
	}
}

func TestTendWorkers_AJobPastTheCapPlusTheGraceIsLostFromItsStart(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	started := workerT0.Add(20 * time.Minute)
	m.queue.store.Jobs[m.queue.index(id)].RemoteStarted = started

	m.tendWorkers(workerT0.Add(RemoteJobCap + WorkerGrace))
	assert.True(t, wqRecord(t, m, id).Remote(), "the cap runs from started, not from the pick, so 20 minutes of prepare don't count")

	m.tendWorkers(started.Add(RemoteJobCap + WorkerGrace - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote(), "and the grace period is added")

	m.tendWorkers(started.Add(RemoteJobCap + WorkerGrace))
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Equal(t, "worker w-00000001 passed the 90m cap", rec.RemoteNote)
	assert.NotNil(t, m.remote.worker("w-00000001"), "a worker that ran long is told to stop, not revoked")
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, cancelFrame(id, 0), orders[0].Frame, "the worker is told to cancel it")
}

// startBy is how long after its pick a job a worker holds may go without a
// started.
var startBy = snapshotTimeout + OfferAcceptWait + RemotePrepareCap + WorkerGrace

func TestTendWorkers_AnAcceptedJobThatNeverStartsIsLostPastItsPickPlusTheStartDeadline(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", false) // picked at workerT0, as seedRemote does
	reportFrom(t, m, "w-00000001", acceptedFrame(id, 0))

	m.tendWorkers(workerT0.Add(OfferAcceptWait))
	assert.True(t, wqRecord(t, m, id).Remote(), "accepted, so the acceptance wait is over")

	m.tendWorkers(workerT0.Add(RemotePrepareCap + WorkerGrace))
	assert.True(t, wqRecord(t, m, id).Remote(), "the worker's own cap and the grace are not the whole path: the snapshot and the acceptance wait come first")

	m.tendWorkers(workerT0.Add(startBy - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote())

	m.tendWorkers(workerT0.Add(startBy))
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Equal(t, "worker w-00000001 did not start it in time", rec.RemoteNote)
	assert.Equal(t, 1, rec.Attempt, "a lost attempt counts as one")
}

func TestTendWorkers_TheStartDeadlineSurvivesAReconnectThatHoldsTheAcceptedJob(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", false)
	reportFrom(t, m, "w-00000001", acceptedFrame(id, 0))
	m.WorkerDisconnected("w-00000001", 1)
	hello := helloOf(m)
	hello.Held = &wire.Held{Job: int64(id), Attempt: 0}
	connectWorker(t, m, "w-00000001", 2, hello)
	e := m.workers["w-00000001"]
	require.True(t, e.Accepted)
	require.True(t, e.OfferedAt.IsZero(), "the hello that holds the job leaves no offer time: only the pick's is left")

	m.tendWorkers(workerT0.Add(startBy - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote())

	m.tendWorkers(workerT0.Add(startBy))
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote(), "a worker that holds the job but never starts it is not trusted for ever")
	assert.Equal(t, "worker w-00000001 did not start it in time", rec.RemoteNote)
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, cancelFrame(id, 0), orders[0].Frame)
}

func TestTendWorkers_AnOfferNotAcceptedInTimeGoesBackToLocalWithoutARequeue(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", false)

	m.tendWorkers(workerT0.Add(OfferAcceptWait - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote(), "the worker has 30 seconds")

	m.tendWorkers(workerT0.Add(OfferAcceptWait))
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Empty(t, rec.Placement)
	assert.Equal(t, "worker w-00000001 did not take it within 30s", rec.RemoteNote)
	assert.Equal(t, 0, rec.Attempt, "no requeue was counted: it never ran")
	assert.Equal(t, 0, rec.Requeues)
	assert.NotNil(t, m.remote.worker("w-00000001"), "and the worker keeps its credential")
	e := m.workers["w-00000001"]
	assert.Zero(t, e.Job, "it holds nothing")
	assert.False(t, e.Idle, "and is not idle until it says so: its accepted may be in flight, and it may hold the job")
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, cancelFrame(id, 0), orders[0].Frame, "an offer it answers late is cancelled")
}

func TestTendWorkers_ADisconnectedWorkersUnansweredOfferIsKeptUntilTheGraceThenLostAsARequeue(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", false)
	m.WorkerDisconnected("w-00000001", 1)

	m.tendWorkers(workerT0.Add(OfferAcceptWait))
	rec := wqRecord(t, m, id)
	assert.True(t, rec.Remote(), "a worker that is not connected has the grace period, not the acceptance wait")
	assert.Equal(t, 0, rec.Attempt)

	m.tendWorkers(workerT0.Add(WorkerGrace))
	rec = wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Equal(t, "worker w-00000001 was lost", rec.RemoteNote)
	assert.Equal(t, 1, rec.Attempt, "its offer went out, so the worker may have run it: a requeue is counted")
	assert.Nil(t, m.remote.worker("w-00000001"))
}

func TestTendWorkers_AnOfferWhoseSnapshotIsStillBeingTakenHasNoAcceptanceWait(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", nil) // no RemoteCommit: the snapshot is in flight
	connectWorker(t, m, "w-00000001", 1, helloOf(m))

	m.tendWorkers(workerT0.Add(OfferAcceptWait + time.Minute))

	assert.True(t, wqRecord(t, m, id).Remote(), "no offer has gone out, so no worker has been slow to answer")
}

func TestTickQueue_TendsWorkersWhileNothingIsQueued(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	m.queue.store.Jobs[m.queue.index(id)].RemoteStarted = time.Now()
	m.WorkerDisconnected("w-00000001", 1)
	m.workers["w-00000001"].Since = time.Now().Add(-WorkerGrace - time.Second)
	require.False(t, m.queue.hasQueued(), "the job a worker holds is running, so tickQueue's queued branch is not taken")

	m.tickQueue()

	assert.False(t, wqRecord(t, m, id).Remote())
}

func TestTendWorkersForTest_RunsTheTendOnTheLoop(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	m.WorkerDisconnected("w-00000001", 1)
	l := StartForTest(m)
	t.Cleanup(l.Stop)

	l.TendWorkersForTest(workerT0.Add(WorkerGrace))

	assert.False(t, wqRecord(t, l.ModelForTest(), id).Remote())
}

// restartedOver seeds a remote job on worker w-00000001 in a model over a
// fresh global dir, lets beforeRestart touch it (write an exit, say), and
// returns a second model over the same dir: a restarted daemon, its remote
// store's clock and its queue's boot fixed at workerT0, the worker still
// enrolled.
func restartedOver(t *testing.T, edit func(*sched.Record), beforeRestart func(old *Model, id sched.JobID)) (*Model, sched.JobID) {
	t.Helper()
	dir := t.TempDir()
	old := wqModelAt(t, dir)
	id := seedRemote(t, old, t.TempDir(), "w-00000001", edit)
	if beforeRestart != nil {
		beforeRestart(old, id)
	}
	require.NoError(t, old.saveQueue())

	m := wqModelAt(t, dir)
	m.initRemote()
	m.build = workerBuild
	m.remote.now = func() time.Time { return workerT0 }
	m.queue.bootAt = workerT0
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	return m, id
}

func TestLoadQueue_StartsTheRestartGraceFromBoot(t *testing.T) {
	m := wqModel(t)

	assert.WithinDuration(t, time.Now(), m.queue.bootAt, time.Minute)
}

func TestAdoptRemote_AJobWhoseExitWasWrittenSettlesFromIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  int
		state sched.State
	}{
		{"exit 0", 0, sched.Done},
		{"a failure", 3, sched.Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, id := restartedOver(t, func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 },
				func(old *Model, id sched.JobID) {
					require.NoError(t, sched.WriteExit(old.queue.jobDir(id), sched.Exit{Code: tc.code, Ended: workerT0}))
				})

			rec := wqRecord(t, m, id)
			assert.Equal(t, tc.state, rec.State)
			require.NotNil(t, rec.Exit)
			assert.Equal(t, tc.code, rec.Exit.Code)
			assert.Equal(t, "w-00000001", rec.Worker, "the worker that ran it stays on its record")
		})
	}
}

func TestAdoptRemote_AJobWithNoFinishedSnapshotGoesBackToLocal(t *testing.T) {
	m, id := restartedOver(t, nil, nil) // no RemoteCommit

	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Empty(t, rec.Placement)
	assert.Empty(t, rec.Worker)
	assert.Equal(t, "the daemon restarted before its snapshot was finished", rec.RemoteNote)
	assert.Equal(t, 0, rec.Attempt, "it never ran, so no attempt is counted")
	assert.Equal(t, 0, rec.Requeues)
}

func TestAdoptRemote_AStartedJobWithNoExitStaysOnItsWorker(t *testing.T) {
	m, id := restartedOver(t, func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 }, nil)

	assert.True(t, wqRecord(t, m, id).Remote(), "its worker may still be running it")
}

func TestTendWorkers_ARestartGivesAWorkerTheGraceFromBootToReconnect(t *testing.T) {
	m, id := restartedOver(t, func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 }, nil)

	m.tendWorkers(workerT0.Add(WorkerGrace - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote(), "no hello yet, but the grace period isn't over")

	m.tendWorkers(workerT0.Add(WorkerGrace))
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Equal(t, "worker w-00000001 was lost", rec.RemoteNote)
	assert.Nil(t, m.remote.worker("w-00000001"), "a worker that never came back is retired, though the registry never held it")
}

func TestTendWorkers_AWorkerThatReconnectsAfterARestartKeepsItsJob(t *testing.T) {
	m, id := restartedOver(t, func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 }, nil)
	hello := helloOf(m)
	hello.Held = &wire.Held{Job: int64(id), Attempt: 0}
	connectWorker(t, m, "w-00000001", 1, hello)

	m.tendWorkers(workerT0.Add(WorkerGrace + time.Hour))

	assert.True(t, wqRecord(t, m, id).Remote(), "a worker that is back is not lost for the time it was away")
}

func TestCancelJob_AStartedRemoteJobIsToldToStopAndSettlesOnItsExit(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)

	require.NoError(t, m.cancelJob(id, "with loom job cancel"))

	rec := wqRecord(t, m, id)
	assert.True(t, rec.Remote(), "the worker still has it: it ends with the worker's exit")
	assert.Equal(t, "with loom job cancel", rec.CancelReason)
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, cancelFrame(id, 0), orders[0].Frame)

	reportFrom(t, m, "w-00000001", exitFrame(id, 0, -1))

	assert.Equal(t, sched.Cancelled, wqRecord(t, m, id).State)
}

func TestCancelJob_ARemoteJobThatHasNotStartedIsCancelledAtOnce(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", false)

	require.NoError(t, m.cancelJob(id, "with loom job cancel"))

	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Cancelled, rec.State)
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1)
	assert.Equal(t, cancelFrame(id, 0), orders[0].Frame, "the worker is told, in case it has the offer")
	assert.Zero(t, m.workers["w-00000001"].Job)
	assert.False(t, m.workers["w-00000001"].Idle, "and is not idle until it says so")

	reply, _ := reportFrom(t, m, "w-00000001", refusedFrame(id, 0, "busy"))

	assert.Equal(t, []wire.Frame{cancelFrame(id, 0)}, reply.WorkerFrames, "its late answer is fenced off, not taken as a return to local")
	assert.Equal(t, sched.Cancelled, wqRecord(t, m, id).State)
}

func TestCancelJob_ARemoteJobWhoseSnapshotIsStillBeingTakenFreesItsWorkerAtOnce(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", nil) // no RemoteCommit: the snapshot is in flight, no offer has gone out
	connectWorker(t, m, "w-00000001", 1, helloOf(m))

	require.NoError(t, m.cancelJob(id, "with loom job cancel"))

	assert.Equal(t, sched.Cancelled, wqRecord(t, m, id).State)
	e := m.workers["w-00000001"]
	assert.Zero(t, e.Job)
	assert.True(t, e.Idle, "the worker never heard of the job, so it will never say state idle: it is free now")
}

func TestCancelJob_ALocalJobStillGoesThroughTheQueuesGate(t *testing.T) {
	m := wqLiveModel(t)
	id := wqLaunch(t, m, "sleep", "30")

	require.NoError(t, m.cancelJob(id, "with loom job cancel"))

	rec := wqRecord(t, m, id)
	assert.Equal(t, "with loom job cancel", rec.CancelReason, "recorded as before")
	assert.Equal(t, sched.Running, rec.State, "and it ends only when its shim's group is signalled and gone")
	// Not m.Drain(): that would also take the queue pass cancelJob dispatched,
	// and the test's cleanup would wait on it for good.
	assert.Empty(t, ordersIn(m.out.Events), "and no worker is told anything")
}

func TestTendWorkers_ACancelWithNoExitWithinTheGraceIsMarkedCancelled(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	require.NoError(t, m.cancelJob(id, "with loom job cancel"))

	m.tendWorkers(workerT0.Add(WorkerGrace - time.Second))
	assert.True(t, wqRecord(t, m, id).Remote(), "inside the grace period it waits for the exit")

	m.tendWorkers(workerT0.Add(WorkerGrace))
	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Cancelled, rec.State)
	assert.Equal(t, "worker w-00000001 was unreachable when the job was cancelled", rec.Failure)
	assert.Equal(t, 0, rec.Attempt, "a cancelled job is never requeued")

	reply, _ := reportFrom(t, m, "w-00000001", chunkFrame(id, 0, 0, "late"))
	assert.Equal(t, []wire.Frame{cancelFrame(id, 0)}, reply.WorkerFrames, "its later reports fail the fence and are answered with a cancel")
}

func TestTendWorkers_ACancelAskedBeforeARestartStartsItsGraceAtTheFirstTick(t *testing.T) {
	m, id := restartedOver(t, func(r *sched.Record) {
		r.RemoteCommit, r.RemoteStarted, r.CancelReason = "abc", workerT0, "with loom job cancel"
	}, nil)

	m.tendWorkers(workerT0.Add(time.Hour))
	assert.True(t, wqRecord(t, m, id).Remote(), "the first tick that finds it starts the clock")

	m.tendWorkers(workerT0.Add(time.Hour + WorkerGrace))
	assert.Equal(t, sched.Cancelled, wqRecord(t, m, id).State)
}

func TestTendWorkers_ACancelledJobIsNeverLostOrSentBackToLocal(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	require.NoError(t, m.cancelJob(id, "with loom job cancel"))
	m.WorkerDisconnected("w-00000001", 1)
	m.queue.remoteCancels[id] = workerT0.Add(24 * time.Hour) // far in the future: only the other timers could act

	m.tendWorkers(workerT0.Add(RemoteJobCap + WorkerGrace))

	rec := wqRecord(t, m, id)
	assert.True(t, rec.Remote(), "neither the cap nor the lost worker's loss requeues a job the owner cancelled")
	assert.Equal(t, 0, rec.Attempt)
}

func TestTendWorkers_ADisconnectedWorkerWithNoJobIsRetiredAfterTheGrace(t *testing.T) {
	m, _ := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	enrollWorker(m, "w-00000002", workerT0, WorkerMaxAge)
	connectWorker(t, m, "w-00000001", 1, helloOf(m))
	connectWorker(t, m, "w-00000002", 1, helloOf(m))
	m.WorkerDisconnected("w-00000001", 1)

	m.tendWorkers(workerT0.Add(WorkerGrace - time.Second))
	assert.NotNil(t, m.remote.worker("w-00000001"), "inside the grace period it may come back")

	m.tendWorkers(workerT0.Add(WorkerGrace))
	assert.Nil(t, m.remote.worker("w-00000001"), "past it the worker has killed its job and gone: its slot is freed")
	assert.NotContains(t, m.workers, "w-00000001")
	assert.NotNil(t, m.remote.worker("w-00000002"), "a connected worker is not")
	assert.Contains(t, m.workers, "w-00000002")
}

func TestTendWorkers_AFailedQueueLoadRetiresNoWorker(t *testing.T) {
	m, repo := tendModel(t)
	workerJob(t, m, repo, "w-00000001", true)
	m.WorkerDisconnected("w-00000001", 1)
	// A jobs.json that failed to load leaves the store empty, though the file
	// still holds the job the worker is running.
	m.queue.store.Jobs = nil
	m.queue.loadErr = errors.New("disk on fire")

	m.tendWorkers(workerT0.Add(WorkerGrace))

	assert.NotNil(t, m.remote.worker("w-00000001"), "its credential stays: the file's job may still run on it")
	assert.Contains(t, m.workers, "w-00000001")
}

func TestTendWorkers_AnExpiredCredentialIsRetiredOnlyWhenNoJobRunsOnIt(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, 10*time.Minute)
	enrollWorker(m, "w-00000002", workerT0, 10*time.Minute)
	connectWorker(t, m, "w-00000001", 1, helloOf(m))
	id := seedRemote(t, m, repo, "w-00000002", func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 })
	hello := helloOf(m)
	hello.Held = &wire.Held{Job: int64(id), Attempt: 0}
	connectWorker(t, m, "w-00000002", 1, hello)

	m.tendWorkers(workerT0.Add(10*time.Minute - time.Second))
	assert.NotNil(t, m.remote.worker("w-00000001"), "not expired yet")

	m.tendWorkers(workerT0.Add(10 * time.Minute))
	assert.Nil(t, m.remote.worker("w-00000001"), "expired, and idle")
	// Dispatch's margin (Story 7) keeps a job from outliving its worker's
	// credential, so this is the model's guard alone: a worker with a job is
	// never retired from under it.
	assert.NotNil(t, m.remote.worker("w-00000002"), "expired, but its job is still running on it")
	assert.True(t, wqRecord(t, m, id).Remote())
	orders := ordersIn(m.Drain().Events)
	require.Len(t, orders, 1, "only the retired worker is told")
	assert.Equal(t, "w-00000001", orders[0].Worker)
	assert.Equal(t, wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: "its credential expired"}}, orders[0].Frame)
}

func TestTendWorkers_AStoredWorkerThatNeverConnectsIsRetiredOnceTheGraceHasPassedSinceItsEnrolmentOrTheBoot(t *testing.T) {
	for _, tc := range []struct {
		name           string
		enrolled, boot time.Time
	}{
		{"enrolled after the boot", workerT0, workerT0.Add(-time.Hour)},
		{"booted after the enrolment", workerT0.Add(-time.Hour), workerT0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := tendModel(t)
			m.queue.bootAt = tc.boot
			enrollWorker(m, "w-00000001", tc.enrolled, WorkerMaxAge) // a join answer that never arrived: no hello has come
			enrollWorker(m, "w-00000002", workerT0, WorkerMaxAge)
			connectWorker(t, m, "w-00000002", 1, helloOf(m))

			m.tendWorkers(workerT0.Add(WorkerGrace - time.Second))
			assert.NotNil(t, m.remote.worker("w-00000001"), "the grace counts from the later of the two")

			m.tendWorkers(workerT0.Add(WorkerGrace))
			assert.Nil(t, m.remote.worker("w-00000001"), "past it the worker is not coming: its slot is freed")
			assert.NotNil(t, m.remote.worker("w-00000002"), "a worker that connected is not")
			assert.Empty(t, ordersIn(m.Drain().Events), "and nothing is sent to one with no connection")
		})
	}
}

func TestTendWorkers_AWorkerThatLeftIsRetiredOnceItHoldsNoJob(t *testing.T) {
	m, repo := tendModel(t)
	idle := "w-00000001"
	enrollWorker(m, idle, workerT0, WorkerMaxAge)
	connectWorker(t, m, idle, 1, helloOf(m))
	reportFrom(t, m, idle, wire.Frame{Type: wire.TypeLeaving, Leaving: &wire.Reason{Reason: "idle timeout"}})
	busy := "w-00000002"
	id := workerJob(t, m, repo, busy, true)
	reportFrom(t, m, busy, wire.Frame{Type: wire.TypeLeaving, Leaving: &wire.Reason{Reason: "max age"}})

	m.tendWorkers(workerT0.Add(time.Minute))
	assert.Nil(t, m.remote.worker(idle), "it left and holds nothing")
	assert.NotNil(t, m.remote.worker(busy), "it left but is still running a job, which it finishes first")

	reportFrom(t, m, busy, exitFrame(id, 0, 0))
	m.tendWorkers(workerT0.Add(2 * time.Minute))
	assert.Nil(t, m.remote.worker(busy), "retired once the job is done")
}

// helloAs connects worker as connection conn with hello and returns the one
// reply's frames and the order events the request produced.
func helloAs(t *testing.T, m *Model, worker string, conn uint64, hello wire.Hello) ([]wire.Frame, []WorkerOrder) {
	t.Helper()
	m.WorkerConnected(worker, conn, hello, 11)
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	return rs[0].WorkerFrames, ordersIn(out.Events)
}

func TestWorkerConnected_AStartedJobTheHelloDoesNotHoldIsLostAtOnce(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 })

	frames, orders := helloAs(t, m, "w-00000001", 1, helloOf(m))

	require.Len(t, frames, 1, "only the welcome: it holds nothing to cancel, and the job is not offered again")
	assert.Empty(t, orders)
	rec := wqRecord(t, m, id)
	assert.False(t, rec.Remote())
	assert.Equal(t, "worker w-00000001 was lost", rec.RemoteNote)
	assert.Equal(t, 1, rec.Attempt, "the next attempt, so its output never splices with the old one's")
	assert.NotNil(t, m.remote.worker("w-00000001"), "the worker is not revoked: it is back")
	assert.False(t, m.workers["w-00000001"].Idle, "and is idle only when it says so")
}

func TestWorkerConnected_AStartedJobTheHelloHoldsIsKept(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.RemoteCommit, r.RemoteStarted = "abc", workerT0 })
	hello := helloOf(m)
	hello.Held = &wire.Held{Job: int64(id), Attempt: 0}

	frames, _ := helloAs(t, m, "w-00000001", 1, hello)

	require.Len(t, frames, 2, "the welcome and the ack Story 7 sends")
	assert.True(t, wqRecord(t, m, id).Remote())
}

func TestWorkerConnected_AJobThatHasNotStartedIsOfferedAgainNotLost(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) { r.RemoteCommit = "abc" })

	frames, _ := helloAs(t, m, "w-00000001", 1, helloOf(m))

	require.Len(t, frames, 2, "the welcome, then the offer")
	assert.Equal(t, wire.TypeOffer, frames[1].Type)
	assert.True(t, wqRecord(t, m, id).Remote(), "a job that never ran has nothing to splice")
}

func TestWorkerConnected_AWorkerHoldingAJobWithAPendingCancelIsToldAgain(t *testing.T) {
	m, repo := tendModel(t)
	id := workerJob(t, m, repo, "w-00000001", true)
	require.NoError(t, m.cancelJob(id, "with loom job cancel"))
	m.Drain() // the cancel order the request itself sent, while the worker was still connected
	m.WorkerDisconnected("w-00000001", 1)
	hello := helloOf(m)
	hello.Held = &wire.Held{Job: int64(id), Attempt: 0}

	frames, orders := helloAs(t, m, "w-00000001", 2, hello)

	require.Len(t, frames, 3, "the welcome, Story 7's ack, then the cancel the worker may have missed")
	assert.Equal(t, cancelFrame(id, 0), frames[2])
	assert.Empty(t, orders, "in the reply, so it can't reach the worker ahead of its welcome")
	assert.True(t, wqRecord(t, m, id).Remote(), "it still ends with the worker's exit")
}

func TestWorkerConnected_ACancelledStartedJobTheHelloDoesNotHoldEndsCancelled(t *testing.T) {
	m, repo := tendModel(t)
	enrollWorker(m, "w-00000001", workerT0, WorkerMaxAge)
	id := seedRemote(t, m, repo, "w-00000001", func(r *sched.Record) {
		r.RemoteCommit, r.RemoteStarted, r.CancelReason = "abc", workerT0, "with loom job cancel"
	})

	helloAs(t, m, "w-00000001", 1, helloOf(m))

	rec := wqRecord(t, m, id)
	assert.Equal(t, sched.Cancelled, rec.State, "the owner asked for it to stop: it is not run again")
	assert.Equal(t, 0, rec.Attempt)
}
