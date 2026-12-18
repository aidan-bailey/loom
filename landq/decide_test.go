package landq

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	baseA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	baseB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mergeM = "1111111111111111111111111111111111111111"
	mergeN = "2222222222222222222222222222222222222222"
)

// ready is a snapshot of a tick with nothing wrong: the switch on, origin's
// main fetched at baseA.
func ready() Snapshot {
	return Snapshot{Now: t0, Enabled: true, OriginBase: baseA}
}

func queued(id int64) Entry {
	return Entry{ID: id, Order: id, State: Queued}
}

func entryQueue(es ...Entry) Queue {
	return Queue{Version: queueVersion, NextID: 100, Entries: append([]Entry{}, es...)}
}

// checkRun is a selected check with a 10-minute timeout.
func checkRun(name string, runs ...Run) CheckRun {
	return CheckRun{Check: Check{Name: name, Timeout: Duration(10 * time.Minute)}, Runs: runs}
}

func run(job int64, merge string, st RunState) Run {
	return Run{Job: job, Merge: merge, State: st}
}

// checking is an entry merged on base as merge, with its checks selected.
func checking(id int64, base, merge string, checks ...CheckRun) Entry {
	return Entry{ID: id, Order: id, State: Checking, Base: base, Merge: merge, Selected: true, Checks: checks}
}

func wait(reason string) []Action { return []Action{{Kind: ActWait, Reason: reason}} }

func TestDecide_TheFirstRuleThatMatchesDecides(t *testing.T) {
	timedOut := checkRun("a", Run{Job: 5, Merge: mergeM, State: RunRunning, TimedOut: true, Started: t0.Add(-time.Hour)})
	overdue := checkRun("a", Run{Job: 5, Merge: mergeM, State: RunRunning, Started: t0.Add(-11 * time.Minute)})
	withinTimeout := checkRun("a", Run{Job: 5, Merge: mergeM, State: RunRunning, Started: t0.Add(-9 * time.Minute)})

	unselected := checking(1, baseA, mergeM)
	unselected.Selected = false

	noChecks := checking(1, baseA, mergeM)

	cancelAsked := checking(1, baseA, mergeM, checkRun("a"))
	cancelAsked.CancelAsked = true

	pushing := checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)))
	pushing.State = Pushing
	pushingCancelAsked := pushing
	pushingCancelAsked.CancelAsked = true

	exhausted := queued(1)
	exhausted.Restarts = 5
	mergedAfterRestart := queued(1)
	mergedAfterRestart.Restarts = 4

	merging := queued(1)
	merging.State = Merging

	landedNoCheckout := Entry{ID: 1, State: Landed, Base: baseA, Merge: mergeM}
	landedNoBranch := landedNoCheckout
	landedNoBranch.OwnerCheckout = &CheckoutResult{Outcome: "fast_forwarded"}

	withMergeOnOrigin := func(s Snapshot) Snapshot { s.MergeOnOrigin = true; return s }
	noFetch := func(s Snapshot) Snapshot { s.OriginBase = ""; return s }
	with := func(f func(*Snapshot)) Snapshot { s := ready(); f(&s); return s }

	tests := []struct {
		name string
		snap Snapshot
		q    Queue
		want []Action
	}{
		{"1 the switch is off", with(func(s *Snapshot) { s.Enabled = false }), entryQueue(queued(1)), wait("the land queue is off")},
		{"1 the queue file did not load", with(func(s *Snapshot) { s.QueueErr = "land-queue.json has version 9" }), entryQueue(queued(1)), wait("land-queue.json has version 9")},
		{"1 the queue error wins over a landed entry", with(func(s *Snapshot) { s.QueueErr = "bad" }), entryQueue(landedNoCheckout), wait("bad")},
		{"2 an action is in flight", with(func(s *Snapshot) { s.InFlight = true }), entryQueue(queued(1)), nil},
		{"2 an action in flight holds a landed entry's after-steps", with(func(s *Snapshot) { s.InFlight = true }), entryQueue(landedNoCheckout), nil},
		{"3 no entry", ready(), entryQueue(), nil},
		{"3 only stopped and finished entries", ready(), entryQueue(Entry{ID: 1, State: Conflict}, Entry{ID: 2, State: Failed}, Entry{ID: 3, State: Cancelled}), nil},
		{"19 landed, the owner's checkout not done", ready(), entryQueue(landedNoCheckout), []Action{{Kind: ActFastForward, Entry: 1}}},
		{"19 landed, the branch not deleted", ready(), entryQueue(landedNoBranch), []Action{{Kind: ActDeleteBranch, Entry: 1}}},
		{"19 a failed fetch and a bad checks file do not hold up the after-steps", with(func(s *Snapshot) { s.FetchErr = "no network"; s.ConfigErr = "bad file" }), entryQueue(landedNoCheckout), []Action{{Kind: ActFastForward, Entry: 1}}},
		{"19 the same for the branch", with(func(s *Snapshot) { s.FetchErr = "no network"; s.ConfigErr = "bad file" }), entryQueue(landedNoBranch), []Action{{Kind: ActDeleteBranch, Entry: 1}}},
		{"4 the fetch failed", with(func(s *Snapshot) { s.FetchErr = "no network" }), entryQueue(queued(1)), wait("the fetch of origin's main failed: no network")},
		{"5 the checks file is invalid", with(func(s *Snapshot) { s.ConfigErr = "checks[0].mem: required" }), entryQueue(queued(1)), wait("loom-land.json is not usable on origin's main: checks[0].mem: required")},
		{"4 beats 5", with(func(s *Snapshot) { s.FetchErr = "no network"; s.ConfigErr = "x" }), entryQueue(queued(1)), wait("the fetch of origin's main failed: no network")},
		{"6 a cancel was asked", ready(), entryQueue(cancelAsked), []Action{{Kind: ActCancel, Entry: 1}}},
		{"6 a checking entry's cancel needs no fetch", noFetch(ready()), entryQueue(cancelAsked), []Action{{Kind: ActCancel, Entry: 1}}},
		{"6 a pushing entry's cancel, its merge not on origin", ready(), entryQueue(pushingCancelAsked), []Action{{Kind: ActCancel, Entry: 1}}},
		{"6 a pushing entry's cancel, its merge not on origin, origin moved", with(func(s *Snapshot) { s.OriginBase = baseB }), entryQueue(pushingCancelAsked), []Action{{Kind: ActCancel, Entry: 1}}},
		{"6 a pushing entry's cancel waits for a fetch", noFetch(ready()), entryQueue(pushingCancelAsked), wait("the cancel waits for a fetch of origin's main: the push may have landed")},
		{"4 beats a pushing entry's cancel", with(func(s *Snapshot) { s.FetchErr = "no network" }), entryQueue(pushingCancelAsked), wait("the fetch of origin's main failed: no network")},
		{"restart beats 6: pushing, a cancel asked, and the merge already on origin", withMergeOnOrigin(ready()), entryQueue(pushingCancelAsked), []Action{{Kind: ActLanded, Entry: 1, Reason: "the push had already landed"}}},
		{"restart beats 6: checking, a cancel asked, and the merge already on origin", withMergeOnOrigin(ready()), entryQueue(cancelAsked), []Action{{Kind: ActLanded, Entry: 1, Reason: "the push had already landed"}}},
		{"restart: the merge is already on origin", withMergeOnOrigin(ready()), entryQueue(checking(1, baseA, mergeM, checkRun("a"))), []Action{{Kind: ActLanded, Entry: 1, Reason: "the push had already landed"}}},
		{"restart: pushing, and the merge is already on origin", withMergeOnOrigin(ready()), entryQueue(pushing), []Action{{Kind: ActLanded, Entry: 1, Reason: "the push had already landed"}}},
		{"restart: no merge, nothing to have landed", withMergeOnOrigin(ready()), entryQueue(queued(1)), []Action{{Kind: ActMerge, Entry: 1, Base: baseA}}},
		{"7 origin's main moved while checking", with(func(s *Snapshot) { s.OriginBase = baseB }), entryQueue(checking(1, baseA, mergeM, checkRun("a"))), []Action{{Kind: ActRestart, Entry: 1}}},
		{"7 origin's main moved while pushing", with(func(s *Snapshot) { s.OriginBase = baseB }), entryQueue(pushing), []Action{{Kind: ActRestart, Entry: 1}}},
		{"7 no fetch this tick is not a move", noFetch(ready()), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning)))), nil},
		{"7 the base is unchanged", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning)))), nil},
		{"8 restarts reached 5", ready(), entryQueue(exhausted), []Action{{Kind: ActStop, Entry: 1, State: Failed, Reason: "origin's main kept moving"}}},
		{"8 four restarts still merge", ready(), entryQueue(mergedAfterRestart), []Action{{Kind: ActMerge, Entry: 1, Base: baseA}}},
		{"9 a queued entry is merged on the fetched base", ready(), entryQueue(queued(1)), []Action{{Kind: ActMerge, Entry: 1, Base: baseA}}},
		{"9 a merging entry with no merge is merged again", ready(), entryQueue(merging), []Action{{Kind: ActMerge, Entry: 1, Base: baseA}}},
		{"9 no fetch this tick", noFetch(ready()), entryQueue(queued(1)), wait("origin's main has not been fetched")},
		{"12 checks not selected", ready(), entryQueue(unselected), []Action{{Kind: ActSelect, Entry: 1, Merge: mergeM}}},
		{"12 the first check with no run is submitted, in order", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)), checkRun("b"), checkRun("c"))), []Action{{Kind: ActRun, Entry: 1, Check: "b", Attempt: 1, Merge: mergeM}}},
		{"13 a run past its timeout", ready(), entryQueue(checking(1, baseA, mergeM, overdue)), []Action{{Kind: ActTimeout, Entry: 1, Check: "a", Job: 5}}},
		{"13 a run within its timeout", ready(), entryQueue(checking(1, baseA, mergeM, withinTimeout)), nil},
		{"13 a run already timed out is not timed out twice", ready(), entryQueue(checking(1, baseA, mergeM, timedOut)), nil},
		{"13 a waiting run has not started its clock", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", Run{Job: 5, Merge: mergeM, State: RunWaiting}))), nil},
		{"14 a failed first run is retried", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed)))), []Action{{Kind: ActRun, Entry: 1, Check: "a", Attempt: 2, Merge: mergeM}}},
		{"15 a failed retry stops the entry", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed), run(6, mergeM, RunFailed)))), []Action{{Kind: ActStop, Entry: 1, State: Failed, Reason: "check a failed twice"}}},
		{"15 beats another check's owed retry", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed)), checkRun("b", run(6, mergeM, RunFailed), run(7, mergeM, RunFailed)))), []Action{{Kind: ActStop, Entry: 1, State: Failed, Reason: "check b failed twice"}}},
		{"15 beats a check not yet submitted", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a"), checkRun("b", run(6, mergeM, RunFailed), run(7, mergeM, RunFailed)))), []Action{{Kind: ActStop, Entry: 1, State: Failed, Reason: "check b failed twice"}}},
		{"13 beats 15 and 14", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed), run(6, mergeM, RunFailed)), checkRun("b", run(7, mergeM, RunFailed)), overdue2("c"))), []Action{{Kind: ActTimeout, Entry: 1, Check: "c", Job: 9}}},
		{"15 a retry that passes needs no stop", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed), run(6, mergeM, RunPassed)))), []Action{{Kind: ActPush, Entry: 1, Merge: mergeM}}},
		{"16 every check passed", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)), checkRun("b", run(6, mergeM, RunPassed)))), []Action{{Kind: ActPush, Entry: 1, Merge: mergeM}}},
		{"16 no checks selected", ready(), entryQueue(noChecks), []Action{{Kind: ActPush, Entry: 1, Merge: mergeM}}},
		{"16 pushing again after a restart of the process", ready(), entryQueue(pushing), []Action{{Kind: ActPush, Entry: 1, Merge: mergeM}}},
		{"16 every check passed, no fetch this tick", noFetch(ready()), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)))), wait("origin's main has not been fetched")},
		{"- a passed run on another merge commit is no pass", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeN, RunPassed)))), wait("check a passed on another merge commit than the entry's")},
		{"- a check still waiting, the others passed", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)), checkRun("b", run(6, mergeM, RunWaiting)))), nil},
		{"- a check still running, the others passed", ready(), entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)), checkRun("b", run(6, mergeM, RunRunning)))), nil},
		{"the active entry is decided before the queued ones", ready(), entryQueue(queued(1), checking(2, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning)))), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.q.Clone()
			got := Decide(tc.snap, tc.q)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, before, tc.q, "Decide changes nothing it is given")
		})
	}
}

// overdue2 is a check named name whose running job 9 started an hour ago.
func overdue2(name string) CheckRun {
	return checkRun(name, Run{Job: 9, Merge: mergeM, State: RunRunning, Started: t0.Add(-time.Hour)})
}

func TestDecide_AStoppedEntryIsOutOfTheLine(t *testing.T) {
	q := entryQueue(Entry{ID: 1, Order: 1, State: Conflict}, Entry{ID: 2, Order: 2, State: Failed}, queued(3))
	assert.Equal(t, []Action{{Kind: ActMerge, Entry: 3, Base: baseA}}, Decide(ready(), q))
}

func TestDecide_OneEntryAtATime(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning))), queued(2))
	assert.Nil(t, Decide(ready(), q))
}

func TestDecide_TheNextEntryIsTheLowestOrder(t *testing.T) {
	late, early := queued(1), queued(2)
	late.Order, early.Order = 9, 3
	assert.Equal(t, []Action{{Kind: ActMerge, Entry: 2, Base: baseA}}, Decide(ready(), entryQueue(late, early)))
}

func TestDecide_ReturnsAtMostOneActionBesidesWaits(t *testing.T) {
	for _, q := range []Queue{
		entryQueue(queued(1)),
		entryQueue(checking(1, baseA, mergeM, checkRun("a"), checkRun("b"))),
		entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed)), checkRun("b", run(6, mergeM, RunFailed)))),
		entryQueue(Entry{ID: 1, State: Landed}),
	} {
		var acts int
		for _, a := range Decide(ready(), q) {
			if a.Kind != ActWait {
				acts++
			}
		}
		assert.LessOrEqual(t, acts, 1)
	}
}

func TestDecide_PushesOnlyWhenEverySelectedChecksLastRunPassedOnThatMerge(t *testing.T) {
	states := []RunState{RunWaiting, RunRunning, RunPassed, RunFailed}
	type variant struct {
		name string
		runs []Run
	}
	variants := []variant{{"no run", nil}}
	for _, st := range states {
		variants = append(variants, variant{"one " + string(st), []Run{run(1, mergeM, st)}})
	}
	for _, st := range states {
		variants = append(variants, variant{"two, the second " + string(st), []Run{run(1, mergeM, RunFailed), run(2, mergeM, st)}})
	}
	variants = append(variants, variant{"passed on another merge", []Run{run(1, mergeN, RunPassed)}})

	cases := 0
	for _, state := range []State{Checking, Pushing} {
		for _, selected := range []bool{true, false} {
			for _, va := range variants {
				for _, vb := range variants {
					cases++
					e := checking(1, baseA, mergeM, checkRun("a", va.runs...), checkRun("b", vb.runs...))
					e.State, e.Selected = state, selected

					wantPush := selected && lastPassedOnMerge(va.runs, mergeM) && lastPassedOnMerge(vb.runs, mergeM)
					name := fmt.Sprintf("%s selected=%v a=%s b=%s", state, selected, va.name, vb.name)
					var pushes int
					for _, a := range Decide(ready(), entryQueue(e)) {
						if a.Kind == ActPush {
							pushes++
							assert.Equal(t, mergeM, a.Merge, name)
						}
					}
					assert.Equal(t, wantPush, pushes == 1, name)
					assert.LessOrEqual(t, pushes, 1, name)
				}
			}
		}
	}
	require.Equal(t, 2*2*10*10, cases)
}

func lastPassedOnMerge(runs []Run, merge string) bool {
	if len(runs) == 0 {
		return false
	}
	last := runs[len(runs)-1]
	return last.State == RunPassed && last.Merge == merge
}
