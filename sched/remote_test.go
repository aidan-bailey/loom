package sched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// remoteJob is r made remote-eligible.
func remoteJob(r Record) Record {
	r.Placement = PlaceRemote
	return r
}

// remoteQueued is a queued, remote-eligible job with ID id, in the queue at
// the place its ID gives it.
func remoteQueued(id JobID) Record {
	return remoteJob(queuedJob(id, admitSmall, time.Minute))
}

// ranOn is a finished job that ran on worker, the prerequisite of a
// dependent.
func ranOn(id JobID, worker string) Record {
	return Record{ID: id, Order: int64(id), State: Done, Worker: worker, Placement: PlaceRemote}
}

// dependent is r made a job that runs after the job id.
func dependent(r Record, id JobID) Record {
	r.After = id
	return r
}

func TestPickRemote_GivesIdleWorkersToJobsInQueueOrder(t *testing.T) {
	jobs := []Record{
		remoteQueued(3),
		remoteQueued(1),
		withOrder(remoteQueued(2), 0), // moved to the front
	}
	picks, local := PickRemote(jobs, []string{"w-a", "w-b"})
	assert.Equal(t, []RemotePick{{Job: 2, Worker: "w-a"}, {Job: 1, Worker: "w-b"}}, picks, "queue order, workers in the order given")
	assert.Equal(t, []JobID{3}, local, "the job left over, when no worker is")
}

func TestPickRemote_NoIdleWorkerSendsEveryJobLocal(t *testing.T) {
	jobs := []Record{remoteQueued(2), remoteQueued(1)}
	picks, local := PickRemote(jobs, nil)
	assert.Empty(t, picks)
	assert.Equal(t, []JobID{1, 2}, local, "in queue order")

	picks, local = PickRemote(jobs, []string{"w-a"})
	assert.Equal(t, []RemotePick{{Job: 1, Worker: "w-a"}}, picks)
	assert.Equal(t, []JobID{2}, local, "the second job finds no worker left")
}

func TestPickRemote_LeavesOutWhatIsNotRemoteEligibleAndQueued(t *testing.T) {
	local := queuedJob(1, admitSmall, time.Minute) // Placement ""
	named := queuedJob(2, admitSmall, time.Minute)
	named.Placement = PlaceLocal
	running := remoteJob(runningJob(3, admitSmall))
	running.Worker = "w-z"
	held := remoteQueued(4)
	held.State = Held
	done := remoteQueued(5)
	done.State = Done
	eligible := remoteQueued(6)

	picks, left := PickRemote([]Record{local, named, running, held, done, eligible}, []string{"w-a", "w-b"})
	assert.Equal(t, []RemotePick{{Job: 6, Worker: "w-a"}}, picks, "only the queued, remote-eligible job")
	assert.Empty(t, left)
}

func TestPickRemote_AParkedOrSizingJobIsInNeitherList(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Record)
	}{
		{"a parked job", func(r *Record) { r.Parked = true }},
		{"a job being sized", func(r *Record) { r.Sizing = SizingAsking }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			skipped := remoteQueued(1)
			tc.edit(&skipped)
			picks, local := PickRemote([]Record{skipped, remoteQueued(2)}, []string{"w-a", "w-b"})
			assert.Equal(t, []RemotePick{{Job: 2, Worker: "w-a"}}, picks, "it takes no worker, and the next job gets the first")
			assert.Empty(t, local, "and it is not sent local either: it keeps waiting")

			picks, local = PickRemote([]Record{skipped}, nil)
			assert.Empty(t, picks)
			assert.Empty(t, local, "with no worker idle, too")
		})
	}
}

func TestPickRemote_AForcedJobIsPickedLikeAnyOther(t *testing.T) {
	forced := remoteQueued(2)
	forced.Forced = true
	picks, local := PickRemote([]Record{remoteQueued(1), forced}, []string{"w-a", "w-b"})
	assert.Equal(t, []RemotePick{{Job: 1, Worker: "w-a"}, {Job: 2, Worker: "w-b"}}, picks, "in queue order, not first")
	assert.Empty(t, local)
}

func TestPickRemote_ADependentPrefersItsPrerequisitesWorker(t *testing.T) {
	tests := []struct {
		name  string
		jobs  []Record
		idle  []string
		picks []RemotePick
		local []JobID
	}{
		{
			name:  "the prerequisite's worker, though it is not first",
			jobs:  []Record{ranOn(1, "w-b"), dependent(remoteQueued(2), 1)},
			idle:  []string{"w-a", "w-b"},
			picks: []RemotePick{{Job: 2, Worker: "w-b"}},
		},
		{
			name:  "the first idle worker when the prerequisite's is busy or gone",
			jobs:  []Record{ranOn(1, "w-b"), dependent(remoteQueued(2), 1)},
			idle:  []string{"w-a", "w-c"},
			picks: []RemotePick{{Job: 2, Worker: "w-a"}},
		},
		{
			name:  "local when the prerequisite ran locally, though workers are idle",
			jobs:  []Record{ranOn(1, ""), dependent(remoteQueued(2), 1)},
			idle:  []string{"w-a", "w-b"},
			local: []JobID{2},
		},
		{
			name:  "the first idle worker when the prerequisite's record is gone",
			jobs:  []Record{dependent(remoteQueued(2), 9)},
			idle:  []string{"w-a", "w-b"},
			picks: []RemotePick{{Job: 2, Worker: "w-a"}},
		},
		{
			name:  "two dependents: the second finds the worker taken",
			jobs:  []Record{ranOn(1, "w-b"), dependent(remoteQueued(2), 1), dependent(remoteQueued(3), 1)},
			idle:  []string{"w-a", "w-b"},
			picks: []RemotePick{{Job: 2, Worker: "w-b"}, {Job: 3, Worker: "w-a"}},
		},
		{
			name:  "an earlier job does not take the dependent's worker when it is the only idle one",
			jobs:  []Record{ranOn(1, "w-b"), remoteQueued(2), dependent(remoteQueued(3), 1)},
			idle:  []string{"w-b"},
			picks: []RemotePick{{Job: 3, Worker: "w-b"}},
			local: []JobID{2},
		},
		{
			name:  "an earlier job takes the first worker left, not the dependent's, though that is first",
			jobs:  []Record{ranOn(1, "w-b"), remoteQueued(2), dependent(remoteQueued(3), 1)},
			idle:  []string{"w-b", "w-a"},
			picks: []RemotePick{{Job: 2, Worker: "w-a"}, {Job: 3, Worker: "w-b"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			picks, local := PickRemote(tc.jobs, tc.idle)
			assert.Equal(t, tc.picks, picks)
			assert.Equal(t, tc.local, local)
		})
	}
}

func TestPickRemote_Locks(t *testing.T) {
	tests := []struct {
		name  string
		jobs  []Record
		idle  []string
		picks []RemotePick
		local []JobID
	}{
		{
			name: "two jobs on one lock take turns: the second is in neither list",
			jobs: []Record{
				locked(remoteQueued(1), "port:4300"),
				locked(remoteQueued(2), "port:4300"),
				remoteQueued(3),
			},
			idle:  []string{"w-a", "w-b", "w-c"},
			picks: []RemotePick{{Job: 1, Worker: "w-a"}, {Job: 3, Worker: "w-b"}},
		},
		{
			name: "a running job's lock holds a queued one back",
			jobs: []Record{
				locked(runningJob(1, admitSmall), "port:4300"),
				locked(remoteQueued(2), "port:4300"),
				remoteQueued(3),
			},
			idle:  []string{"w-a"},
			picks: []RemotePick{{Job: 3, Worker: "w-a"}},
		},
		{
			name: "a dependent blocked by a running job's lock on its prerequisite's worker is in neither list",
			jobs: []Record{
				ranOn(1, "w-b"),
				locked(runningJob(9, admitSmall), "port:4300"),
				locked(dependent(remoteQueued(2), 1), "port:4300"),
				remoteQueued(3),
			},
			idle:  []string{"w-a", "w-b"},
			picks: []RemotePick{{Job: 3, Worker: "w-a"}},
		},
		{
			name: "a dependent's first-pass pick takes the lock ahead of an earlier job, which is in neither list",
			jobs: []Record{
				ranOn(1, "w-b"),
				locked(remoteQueued(2), "port:4300"),
				locked(dependent(remoteQueued(3), 1), "port:4300"),
			},
			idle:  []string{"w-a", "w-b"},
			picks: []RemotePick{{Job: 3, Worker: "w-b"}},
		},
		{
			name: "jobs on different locks are both picked",
			jobs: []Record{
				locked(remoteQueued(1), "port:4300"),
				locked(remoteQueued(2), "port:4400"),
			},
			idle:  []string{"w-a", "w-b"},
			picks: []RemotePick{{Job: 1, Worker: "w-a"}, {Job: 2, Worker: "w-b"}},
		},
		{
			name: "a lock is freed when its job is no longer running",
			jobs: []Record{
				locked(Record{ID: 1, Order: 1, State: Failed}, "port:4300"),
				locked(remoteQueued(2), "port:4300"),
			},
			idle:  []string{"w-a"},
			picks: []RemotePick{{Job: 2, Worker: "w-a"}},
		},
		{
			name: "a job sent local takes no lock",
			jobs: []Record{
				locked(remoteQueued(1), "port:4300"),
				locked(remoteQueued(2), "port:4300"),
			},
			idle:  nil,
			local: []JobID{1, 2},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			picks, local := PickRemote(tc.jobs, tc.idle)
			assert.Equal(t, tc.picks, picks)
			assert.Equal(t, tc.local, local)
		})
	}
}

func TestPickRemote_ChangesNothing(t *testing.T) {
	build := func() []Record {
		return []Record{
			ranOn(1, "w-b"),
			locked(remoteQueued(3), "port:4300"),
			dependent(remoteQueued(2), 1),
			locked(remoteQueued(4), "port:4300"),
			queuedJob(5, admitSmall, time.Minute),
		}
	}
	jobs, idle := build(), []string{"w-a", "w-b"}
	PickRemote(jobs, idle)
	assert.Equal(t, build(), jobs, "the jobs, in their order")
	assert.Equal(t, []string{"w-a", "w-b"}, idle, "the workers")
}
