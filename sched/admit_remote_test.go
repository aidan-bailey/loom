package sched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// heldByWorker is running job r as a worker holds it: placed remote, on
// worker w-1.
func heldByWorker(r Record) Record {
	r.Worker, r.Placement = "w-1", PlaceRemote
	return r
}

func TestAdmit_AJobAWorkerHoldsTakesNothingFromTheCaps(t *testing.T) {
	next := queuedJob(2, admitDefault, time.Minute)
	for _, tc := range []struct {
		name  string
		claim Claim
	}{
		{"a claim that fills every cap", Claim{CPUs: 14, MemoryGB: 22}},
		{"an exclusive claim", Claim{Exclusive: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := Admit([]Record{runningJob(1, tc.claim), next}, admitPolicy(), admitNow, nil, nil)
			assert.Empty(t, local.Start, "a local job with that claim holds the next one back")
			assert.NotEmpty(t, local.Waiting[2], "and says why")

			remote := Admit([]Record{heldByWorker(runningJob(1, tc.claim)), next}, admitPolicy(), admitNow, nil, nil)
			assert.Equal(t, []JobID{2}, remote.Start, "the same job on a worker takes nothing from this host's caps")
			assert.Empty(t, remote.Waiting)
		})
	}
}

func TestAdmitGreedy_AJobAWorkerHoldsIsNotInTheForecast(t *testing.T) {
	g := Greedy{BudgetKB: gb(12), Running: map[JobID]Prediction{1: Flat(gb(9), t0, t0.Add(10*time.Minute))}, Predict: flatPredict(nil)}
	next := queued(2, Claim{CPUs: 4, MemoryGB: 9})
	claim := Claim{CPUs: 4, MemoryGB: 9}

	local := AdmitGreedy([]Record{running(1, claim), next}, greedyPolicy(), t0, g)
	assert.Empty(t, local.Start)
	assert.Equal(t, "needs ~9 GB at its peak (forecast leaves 3)", local.Waiting[2], "a local job's 9 GB forecast leaves 3 of the 12 GB budget")

	remote := AdmitGreedy([]Record{heldByWorker(running(1, claim)), next}, greedyPolicy(), t0, g)
	assert.Equal(t, []JobID{2}, remote.Start, "a job on a worker is in no forecast, though g carries a prediction for it")

	exclusive := Claim{Exclusive: true}
	small := queued(2, Claim{CPUs: 1, MemoryGB: 1})
	g = Greedy{BudgetKB: gb(12), Running: map[JobID]Prediction{}, Predict: flatPredict(nil)}
	assert.Equal(t, "waits for exclusive job 1", AdmitGreedy([]Record{running(1, exclusive), small}, greedyPolicy(), t0, g).Waiting[2])
	assert.Equal(t, []JobID{2}, AdmitGreedy([]Record{heldByWorker(running(1, exclusive)), small}, greedyPolicy(), t0, g).Start,
		"an exclusive job on a worker holds nothing back here")
}

func TestGrant_AJobAWorkerHoldsTakesNoCores(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	p := szPolicy // 14 cores and 22 GB; the reserve is the default claim, 4 cores and 6 GB
	p.StarveAfter = 10 * time.Minute
	wide := belief(at(4, 3.9)) // efficient up to 8 cores, twice the 4 it had
	next := Record{ID: 1, Order: 1, State: Queued, Submitted: now, Claim: Claim{CPUs: 4, MemoryGB: 2},
		Sources: ClaimSources{SourceLearned, SourceLearned, SourceDefault}}
	held := Record{ID: 9, State: Running, Claim: Claim{CPUs: 6, MemoryGB: 2}, Started: now}
	grant := func(jobs ...Record) map[JobID]Claim {
		return Grant(Admit(jobs, p, now, nil, nil), jobs, p, nil, func(Record) *Belief { return wide }, HostIdle{}).Spare
	}

	assert.Nil(t, grant(held, next), "a local job's 6 cores leave only the reserve")
	assert.Equal(t, map[JobID]Claim{1: {CPUs: 4, MemoryGB: 2}}, grant(heldByWorker(held), next),
		"on a worker it takes none of this host's cores: the grant is the idle host's")
}

func TestBorrow_AJobAWorkerHoldsIsCountedNowhere(t *testing.T) {
	t.Run("not in the firm fit's forecast", func(t *testing.T) {
		jobs := []Record{borrowed(1, Claim{CPUs: 4, MemoryGB: 6}), running(2, Claim{CPUs: 4, MemoryGB: 12})}
		g := borrowGreedy(jobs, nil)
		assert.Empty(t, Borrow(jobs, Decision{}, borrowPolicy(), t0, g).Firm, "6 + 12 GB of forecasts pass the 14 GB budget")

		jobs[1] = heldByWorker(jobs[1])
		assert.Equal(t, []JobID{1}, Borrow(jobs, Decision{}, borrowPolicy(), t0, g).Firm, "the borrower is firm once the 12 GB is a worker's")
	})
	t.Run("its measured memory is no firm load", func(t *testing.T) {
		jobs := []Record{running(1, Claim{CPUs: 4, MemoryGB: 10}), queued(2, Claim{CPUs: 4, MemoryGB: 6})}
		g := borrowGreedy(jobs, map[JobID]int64{1: gb(12)})
		dec := Decision{OnMemory: []JobID{2}}
		assert.Empty(t, Borrow(jobs, dec, borrowPolicy(), t0, g).Start, "12 GB used × 1.15 + 6 GB pass the 14 GB budget")

		jobs[0] = heldByWorker(jobs[0])
		assert.Equal(t, []JobID{2}, Borrow(jobs, dec, borrowPolicy(), t0, g).Start)
	})
	t.Run("its cores are no CPU gate's", func(t *testing.T) {
		jobs := []Record{running(1, Claim{CPUs: 30, MemoryGB: 1}), queued(2, Claim{CPUs: 4, MemoryGB: 6})}
		g := borrowGreedy(jobs, nil)
		dec := Decision{OnMemory: []JobID{2}}
		assert.Empty(t, Borrow(jobs, dec, borrowPolicy(), t0, g).Start, "30 + 4 claimed cores pass the 28 the overcommit allows")

		jobs[0] = heldByWorker(jobs[0])
		assert.Equal(t, []JobID{2}, Borrow(jobs, dec, borrowPolicy(), t0, g).Start)
	})
}
