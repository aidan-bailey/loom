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
