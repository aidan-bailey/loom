package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wqRunningOn seeds a running record with no shim behind it and no run.lock,
// held by worker (a remote job: a worker holds no shim of this host's), or by
// this host when worker is "". The test's end settles it so a live model's
// wqStop, which waits for every running record, doesn't wait for a job no pass
// will ever settle.
func wqRunningOn(t *testing.T, m *Model, worker string) sched.JobID {
	t.Helper()
	id := m.queue.store.NextID
	rec := sched.Record{
		ID: id, Order: int64(id), Description: "seeded", Argv: []string{"cargo", "test"}, Cwd: "/work",
		Claim: sched.Claim{CPUs: 4, MemoryGB: 6}, Tail: 20, State: sched.Running,
		Submitted: time.Now(), Started: time.Now(), Worker: worker,
	}
	if worker != "" {
		rec.Placement = sched.PlaceRemote
	}
	wqSeed(t, m, rec)
	t.Cleanup(func() {
		if i := m.queue.index(id); i >= 0 && m.queue.store.Jobs[i].State == sched.Running {
			m.queue.store.Jobs[i].State = sched.Cancelled
		}
	})
	return id
}

// wqPassIDs is the IDs of the jobs a pass looks at, in order.
func wqPassIDs(p queuePass) []sched.JobID {
	var ids []sched.JobID
	for _, j := range p.jobs {
		ids = append(ids, j.id)
	}
	return ids
}

func TestQueuePassFor_LeavesOutAJobAWorkerHolds(t *testing.T) {
	m := wqModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")
	queued := wqQueuedRecord(t, m.queue.store.NextID)
	wqSeed(t, m, queued)

	running := wqPassIDs(m.queuePassFor(false))
	assert.Equal(t, []sched.JobID{local}, running, "a pass tests the lock of the job this host runs")
	assert.NotContains(t, running, remote)

	adopting := wqPassIDs(m.queuePassFor(true))
	assert.Equal(t, []sched.JobID{local, queued.ID}, adopting, "boot's adoption pass takes the queued records too, and still not the worker's")
	assert.NotContains(t, adopting, remote)
}

func TestQueuePass_AJobAWorkerHoldsIsNotSettledAsLost(t *testing.T) {
	m := wqModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")

	wqPass(t, m)

	assert.Equal(t, sched.Lost, wqRecord(t, m, local).State, "a local job with no lock and no result is gone")
	rec := wqRecord(t, m, remote)
	assert.Equal(t, sched.Running, rec.State, "a worker's job has no lock to find free")
	assert.True(t, rec.Ended.IsZero())
	assert.Empty(t, rec.Failure)
	assert.Nil(t, rec.Exit)
}

func TestRefreshHolds_LeavesOutAJobAWorkerHolds(t *testing.T) {
	m := wqModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")

	m.refreshHolds(m.queue.policy, time.Now())

	assert.Contains(t, m.queue.holding, local, "admission counts a running local job at its hold or claim")
	assert.NotContains(t, m.queue.holding, remote, "and counts no job a worker holds")
}

func TestGreedyInputs_CountNoJobAWorkerHolds(t *testing.T) {
	m, a := wqGreedyModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")
	m.queue.usage[local] = jobUsage{RSSKB: 2 << 20}
	m.queue.usage[remote] = jobUsage{RSSKB: 8 << 20}

	g, ok := m.greedyInputs(m.queue.policy, time.Now())

	require.True(t, ok)
	for _, id := range []sched.JobID{a, local} {
		assert.Contains(t, g.Running, id, "job %d runs here: its forecast counts", id)
	}
	assert.NotContains(t, g.Running, remote, "a job on a worker is in no forecast")
	assert.Contains(t, g.Used, local)
	assert.NotContains(t, g.Used, remote, "and its memory, which is not this host's, is no room either")
}

func TestRecordRun_LearnsNothingFromARunOnAWorker(t *testing.T) {
	m := wqModel(t)
	sub := wqJob(t, "cargo", "test")
	sig := wqSigOf(t, sub.Argv, sub.Cwd)
	m.queue.beliefs.Ensure(sig, time.Now())
	runs := func() int { return len(m.queue.beliefs.Find(sig.ID()).Runs) }
	now := time.Now()
	ended := func(state sched.State, worker string) sched.Record {
		rec := sched.Record{
			ID: 1, Signature: sig.ID(), Argv: sub.Argv, Cwd: sub.Cwd, Claim: sched.Claim{CPUs: 4, MemoryGB: 6},
			State: state, Worker: worker, Started: now.Add(-time.Minute), Ended: now, Exit: &sched.Exit{Code: 0, Ended: now},
		}
		if worker != "" {
			rec.Placement = sched.PlaceRemote
		}
		return rec
	}

	m.recordRun(ended(sched.Done, "w-1"), nil)
	assert.Zero(t, runs(), "a run that finished on a worker taught fresco's belief nothing")
	m.recordRun(ended(sched.Cancelled, "w-1"), nil)
	assert.Zero(t, runs(), "nor did the floor of an attempt a worker lost")

	m.recordRun(ended(sched.Done, ""), nil)
	assert.Equal(t, 1, runs(), "the same run on this host is recorded")
}

func TestControlJob_AJobOnAWorkerCantBePaused(t *testing.T) {
	m := wqModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")

	err := m.controlJob(JobControl{Job: remote, Action: JobPause})
	require.Error(t, err)
	assert.Equal(t, "job 2: a job on a worker can't be paused", err.Error())
	assert.Empty(t, wqRecord(t, m, remote).Control, "no pause is left asked for")

	err = m.controlJob(JobControl{Job: local, Action: JobPause})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "runs uncontained", "a local job gets the ordinary refusal, not the worker's")
	assert.NotContains(t, err.Error(), "on a worker")
}

func TestAdoptJobs_MarksNoJobAWorkerHoldsAdopted(t *testing.T) {
	m := wqModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")
	m.queue.store.Jobs[m.queue.index(remote)].PeakRSSKB = 4 << 20

	m.adoptJobs()

	assert.True(t, wqRecord(t, m, local).Adopted, "a local running job is adopted at boot")
	rec := wqRecord(t, m, remote)
	assert.False(t, rec.Adopted, "a job a worker holds is not this host's to adopt")
	assert.Equal(t, int64(4<<20), rec.PeakRSSKB, "and its peak is not reset")
	assert.Equal(t, sched.Running, rec.State, "the adoption pass leaves it running")
}

func TestQueueView_TotalsLeaveOutAJobAWorkerHolds(t *testing.T) {
	m := wqModel(t)
	local := wqRunningOn(t, m, "")
	remote := wqRunningOn(t, m, "w-1")
	m.queue.usage[local] = jobUsage{RSSKB: 1 << 20, CPU: 1.5}
	m.queue.usage[remote] = jobUsage{RSSKB: 8 << 20, CPU: 3}

	v := m.queueView()

	l, r := jobOf(t, v, local), jobOf(t, v, remote)
	require.NotZero(t, l.Need.CPUs, "fixture: a running job's claim is not nothing")
	assert.Equal(t, l.Need, r.Need, "fixture: both claim the same")
	assert.Equal(t, l.Need, v.Claimed, "what the job this host runs claims, and no more")
	assert.Equal(t, l.Need, v.Held)
	assert.InDelta(t, 1.5, v.UsedCPU, 0.001, "its cores, not the worker's")
	assert.Equal(t, sched.Running, r.State, "the worker's job is still listed")
}
