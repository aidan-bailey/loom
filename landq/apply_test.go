package landq

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func only(t *testing.T, q Queue) Entry {
	t.Helper()
	require.Len(t, q.Entries, 1)
	return q.Entries[0]
}

func lastNote(e Entry) string {
	if len(e.Notes) == 0 {
		return ""
	}
	return e.Notes[len(e.Notes)-1].Text
}

func TestObserve_RecordsAFinishedRunOnce(t *testing.T) {
	e := checking(1, baseA, mergeM, checkRun("a", Run{Job: 5, Merge: mergeM, State: RunRunning, Started: t0}))
	q := entryQueue(e)
	ended := t0.Add(3 * time.Minute)

	got := Observe(q, map[int64]JobObs{5: {State: RunPassed, Exit: 0, Started: t0, Ended: ended}}, t0.Add(5*time.Minute))
	r := only(t, got).Checks[0].Runs[0]
	assert.Equal(t, RunPassed, r.State)
	assert.Equal(t, ended, r.Ended)
	assert.Equal(t, 0, r.Exit)
	assert.Equal(t, RunRunning, q.Entries[0].Checks[0].Runs[0].State, "the queue it was given is unchanged")

	again := Observe(got, nil, t0.Add(time.Hour))
	r = only(t, again).Checks[0].Runs[0]
	assert.Equal(t, RunPassed, r.State, "a finished run is not looked at again")
	assert.Equal(t, ended, r.Ended)
}

func TestObserve_AFailedJobCarriesItsExitAndWhy(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning))))
	got := Observe(q, map[int64]JobObs{5: {State: RunFailed, Exit: 2, Why: "failed (exit 2)", Ended: t0}}, t0)
	r := only(t, got).Checks[0].Runs[0]
	assert.Equal(t, RunFailed, r.State)
	assert.Equal(t, 2, r.Exit)
	assert.Equal(t, "failed (exit 2)", r.Why)
	assert.Equal(t, t0, r.Ended)
}

func TestObserve_CopiesStartedWhenTheJobStarts(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunWaiting))))
	got := Observe(q, map[int64]JobObs{5: {State: RunWaiting}}, t0)
	r := only(t, got).Checks[0].Runs[0]
	assert.Equal(t, RunWaiting, r.State)
	assert.True(t, r.Started.IsZero())

	got = Observe(got, map[int64]JobObs{5: {State: RunRunning, Started: t0}}, t0)
	r = only(t, got).Checks[0].Runs[0]
	assert.Equal(t, RunRunning, r.State)
	assert.Equal(t, t0, r.Started)
}

func TestObserve_ARunWhoseJobIsGoneIsAFailedRun(t *testing.T) {
	for _, st := range []RunState{RunWaiting, RunRunning} {
		t.Run(string(st), func(t *testing.T) {
			q := entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, st))))
			now := t0.Add(time.Minute)
			got := Observe(q, map[int64]JobObs{}, now)
			r := only(t, got).Checks[0].Runs[0]
			assert.Equal(t, RunFailed, r.State)
			assert.Equal(t, "the job's record is gone", r.Why)
			assert.Equal(t, now, r.Ended)
		})
	}
}

func TestObserve_ATimedOutRunEndsFailedWhateverItsJobSays(t *testing.T) {
	for _, job := range []JobObs{
		{State: RunFailed, Exit: -1, Why: "cancelled", Ended: t0},
		{State: RunPassed, Exit: 0, Ended: t0},
	} {
		t.Run(string(job.State), func(t *testing.T) {
			q := entryQueue(checking(1, baseA, mergeM, checkRun("a", Run{Job: 5, Merge: mergeM, State: RunRunning, TimedOut: true})))
			got := Observe(q, map[int64]JobObs{5: job}, t0)
			r := only(t, got).Checks[0].Runs[0]
			assert.Equal(t, RunFailed, r.State)
			assert.Equal(t, "timed out", r.Why)
			assert.True(t, r.TimedOut)
		})
	}
}

func TestObserve_ATimedOutRunWhoseJobStillRunsWaitsForTheCancel(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM, checkRun("a", Run{Job: 5, Merge: mergeM, State: RunRunning, TimedOut: true})))
	got := Observe(q, map[int64]JobObs{5: {State: RunRunning, Started: t0}}, t0)
	assert.Equal(t, RunRunning, only(t, got).Checks[0].Runs[0].State)
}

func TestObserve_LooksOnlyAtTheActiveEntry(t *testing.T) {
	stopped := checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning)))
	stopped.State = Failed
	active := checking(2, baseA, mergeM, checkRun("a", run(6, mergeM, RunRunning)))
	q := entryQueue(stopped, active)

	got := Observe(q, nil, t0)
	assert.Equal(t, RunRunning, got.Entries[0].Checks[0].Runs[0].State, "a stopped entry is left alone")
	assert.Equal(t, RunFailed, got.Entries[1].Checks[0].Runs[0].State)
}

func TestWantsFetch(t *testing.T) {
	passed := checkRun("a", run(5, mergeM, RunPassed))
	running := checkRun("b", run(6, mergeM, RunRunning))
	landed := Entry{ID: 1, State: Landed}
	pushing := checking(1, baseA, mergeM)
	pushing.State = Pushing
	pushingCancelAsked := pushing
	pushingCancelAsked.CancelAsked = true
	merging := queued(1)
	merging.State = Merging

	tests := []struct {
		name string
		q    Queue
		last time.Time
		want bool
	}{
		{"no entry", entryQueue(), time.Time{}, false},
		{"only stopped entries", entryQueue(Entry{ID: 1, State: Failed}), time.Time{}, false},
		{"landed with after-steps pending", entryQueue(landed), time.Time{}, false},
		{"queued", entryQueue(queued(1)), t0, true},
		{"merging", entryQueue(merging), t0, true},
		{"pushing", entryQueue(pushing), t0, true},
		{"pushing, a cancel asked, fetched a moment ago", entryQueue(pushingCancelAsked), t0, true},
		{"checking, all passed, fetched a moment ago", entryQueue(checking(1, baseA, mergeM, passed)), t0, true},
		{"checking, no checks selected", entryQueue(checking(1, baseA, mergeM)), t0, true},
		{"checking, one still running, fetched 30 s ago", entryQueue(checking(1, baseA, mergeM, passed, running)), t0.Add(-30 * time.Second), false},
		{"checking, one still running, fetched a minute ago", entryQueue(checking(1, baseA, mergeM, passed, running)), t0.Add(-time.Minute), true},
		{"checking, one failed, fetched 30 s ago", entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed)))), t0.Add(-30 * time.Second), false},
		{"checking, never fetched", entryQueue(checking(1, baseA, mergeM, running)), time.Time{}, true},
		{"the next entry when none is active", entryQueue(Entry{ID: 1, State: Conflict}, queued(2)), t0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, WantsFetch(tc.q, tc.last, t0))
		})
	}
}

func TestBegin_MarksTheStatesThatMustSurviveACrash(t *testing.T) {
	q := entryQueue(queued(1))
	got := Begin(q, Action{Kind: ActMerge, Entry: 1, Base: baseA}, t0)
	e := only(t, got)
	assert.Equal(t, Merging, e.State)
	assert.Equal(t, baseA, e.Base)
	assert.Equal(t, Queued, q.Entries[0].State, "the queue it was given is unchanged")

	ck := entryQueue(checking(1, baseA, mergeM))
	assert.Equal(t, Pushing, only(t, Begin(ck, Action{Kind: ActPush, Entry: 1, Merge: mergeM}, t0)).State)
}

func TestBegin_ChangesNothingForAnyOtherKind(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM, checkRun("a")))
	for _, k := range []ActionKind{ActWait, ActSelect, ActRun, ActTimeout, ActLanded, ActRestart, ActStop, ActCancel, ActFastForward, ActDeleteBranch} {
		assert.Equal(t, q, Begin(q, Action{Kind: k, Entry: 1}, t0), string(k))
	}
	assert.Equal(t, q, Begin(q, Action{Kind: ActMerge, Entry: 99, Base: baseB}, t0), "an entry the queue lacks")
}

func TestApply_RecordsWhatTheActionFound(t *testing.T) {
	merging := queued(1)
	merging.State, merging.Base = Merging, baseA
	pushing := checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunPassed)))
	pushing.State = Pushing
	landed := Entry{ID: 1, State: Landed, Base: baseA, Merge: mergeM, LandedAt: t0}
	twentyFive := make([]string, 25)
	for i := range twentyFive {
		twentyFive[i] = "TestX" + strconv.Itoa(i)
	}
	chk := func(name string) Check { return Check{Name: name, Timeout: Duration(time.Minute)} }
	runningChecks := func() Entry {
		return checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning)), checkRun("b", run(6, mergeM, RunPassed)))
	}

	tests := []struct {
		name  string
		start Entry
		res   Result
		check func(t *testing.T, e Entry)
	}{
		{"merge", merging, Result{Action: Action{Kind: ActMerge, Entry: 1, Base: baseA}, Merge: mergeM}, func(t *testing.T, e Entry) {
			assert.Equal(t, Checking, e.State)
			assert.Equal(t, mergeM, e.Merge)
			assert.Equal(t, baseA, e.Base)
			assert.Zero(t, e.Errors)
		}},
		{"rule 9 already on main", merging, Result{Action: Action{Kind: ActMerge, Entry: 1, Base: baseA}, Already: true}, func(t *testing.T, e Entry) {
			assert.Equal(t, Landed, e.State)
			assert.Equal(t, t0, e.LandedAt)
			assert.Empty(t, e.Merge)
			assert.Equal(t, baseA, e.Tip())
			assert.Equal(t, "already on main", lastNote(e))
		}},
		{"rule 10 conflict", merging, Result{Action: Action{Kind: ActMerge, Entry: 1, Base: baseA}, Conflicts: []string{"a.go"}}, func(t *testing.T, e Entry) {
			assert.Equal(t, Conflict, e.State)
			assert.Equal(t, "the merge conflicted", e.StopReason)
			assert.Equal(t, "a.go", e.StopDetail)
			assert.True(t, e.EndedAt.IsZero())
		}},
		{"rule 10 conflicts are all named", merging, Result{Action: Action{Kind: ActMerge, Entry: 1, Base: baseA}, Conflicts: []string{"a.go", "b.go"}}, func(t *testing.T, e Entry) {
			assert.Equal(t, "a.go, b.go", e.StopDetail)
		}},
		{"rule 11 refused", merging, Result{Action: Action{Kind: ActMerge, Entry: 1, Base: baseA}, Refused: "hook says no"}, func(t *testing.T, e Entry) {
			assert.Equal(t, Failed, e.State)
			assert.Contains(t, e.StopDetail, "hook says no")
		}},
		{"select busy", checking(1, baseA, mergeM), Result{Action: Action{Kind: ActSelect, Entry: 1, Merge: mergeM}, Busy: true}, func(t *testing.T, e Entry) {
			want := checking(1, baseA, mergeM)
			assert.Equal(t, want, e)
		}},
		{"rule 12 invalid config", func() Entry { e := checking(1, baseA, mergeM); e.Selected = false; return e }(),
			Result{Action: Action{Kind: ActSelect, Entry: 1, Merge: mergeM}, InvalidConfig: "checks[0].mem: required"}, func(t *testing.T, e Entry) {
				assert.Equal(t, Failed, e.State)
				assert.Equal(t, "the land leaves loom-land.json invalid", e.StopReason)
				assert.Contains(t, e.StopDetail, "checks[0].mem")
			}},
		{"select", func() Entry { e := checking(1, baseA, mergeM); e.Selected = false; return e }(),
			Result{Action: Action{Kind: ActSelect, Entry: 1, Merge: mergeM}, Checks: []Check{chk("a"), chk("b")}, Skipped: []string{"c"}}, func(t *testing.T, e Entry) {
				assert.True(t, e.Selected)
				require.Len(t, e.Checks, 2)
				assert.Equal(t, "a", e.Checks[0].Name)
				assert.Equal(t, "b", e.Checks[1].Name)
				assert.Empty(t, e.Checks[0].Runs)
				assert.Equal(t, []string{"c"}, e.Skipped)
			}},
		{"select none", func() Entry { e := checking(1, baseA, mergeM); e.Selected = false; return e }(),
			Result{Action: Action{Kind: ActSelect, Entry: 1, Merge: mergeM}}, func(t *testing.T, e Entry) {
				assert.True(t, e.Selected)
				assert.Empty(t, e.Checks)
				assert.Equal(t, "no checks selected", lastNote(e))
			}},
		{"run attempt 1", checking(1, baseA, mergeM, CheckRun{Check: chk("a")}),
			Result{Action: Action{Kind: ActRun, Entry: 1, Check: "a", Attempt: 1, Merge: mergeM}, Job: 7}, func(t *testing.T, e Entry) {
				assert.Equal(t, []Run{{Job: 7, Merge: mergeM, State: RunWaiting}}, e.Checks[0].Runs)
			}},
		{"run attempt 2", checking(1, baseA, mergeM, checkRun("a", run(7, mergeM, RunFailed))),
			Result{Action: Action{Kind: ActRun, Entry: 1, Check: "a", Attempt: 2, Merge: mergeM}, Job: 9, FirstTail: []string{"boom"}, FailedTests: twentyFive}, func(t *testing.T, e Entry) {
				c := e.Checks[0]
				require.Len(t, c.Runs, 2)
				assert.Equal(t, Run{Job: 9, Merge: mergeM, State: RunWaiting}, c.Runs[1])
				assert.Equal(t, []string{"boom"}, c.FirstTail)
				assert.Equal(t, twentyFive[:20], c.FailedTests)
			}},
		{"run for a check the entry lacks", checking(1, baseA, mergeM, checkRun("a")),
			Result{Action: Action{Kind: ActRun, Entry: 1, Check: "zzz", Attempt: 1, Merge: mergeM}, Job: 7}, func(t *testing.T, e Entry) {
				assert.Empty(t, e.Checks[0].Runs)
			}},
		{"run attempt 1 twice records one run", checking(1, baseA, mergeM, checkRun("a", run(7, mergeM, RunWaiting))),
			Result{Action: Action{Kind: ActRun, Entry: 1, Check: "a", Attempt: 1, Merge: mergeM}, Job: 8}, func(t *testing.T, e Entry) {
				assert.Len(t, e.Checks[0].Runs, 1)
				assert.EqualValues(t, 7, e.Checks[0].Runs[0].Job)
			}},
		{"timeout", checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunRunning)), checkRun("b", run(6, mergeM, RunRunning))),
			Result{Action: Action{Kind: ActTimeout, Entry: 1, Check: "b", Job: 6}}, func(t *testing.T, e Entry) {
				assert.False(t, e.Checks[0].Runs[0].TimedOut)
				assert.True(t, e.Checks[1].Runs[0].TimedOut)
			}},
		{"push", pushing, Result{Action: Action{Kind: ActPush, Entry: 1, Merge: mergeM}}, func(t *testing.T, e Entry) {
			assert.Equal(t, Landed, e.State)
			assert.Equal(t, t0, e.LandedAt)
			assert.Equal(t, mergeM, e.Tip())
		}},
		{"rule 17 push moved", pushing, Result{Action: Action{Kind: ActPush, Entry: 1, Merge: mergeM}, Moved: true}, func(t *testing.T, e Entry) {
			assertRestarted(t, e, 1)
		}},
		{"rule 18 push refused", pushing, Result{Action: Action{Kind: ActPush, Entry: 1, Merge: mergeM}, Refused: "remote: protected branch"}, func(t *testing.T, e Entry) {
			assert.Equal(t, Failed, e.State)
			assert.Contains(t, e.StopDetail, "remote: protected branch")
		}},
		{"landed", checking(1, baseA, mergeM), Result{Action: Action{Kind: ActLanded, Entry: 1, Reason: "the push had already landed"}}, func(t *testing.T, e Entry) {
			assert.Equal(t, Landed, e.State)
			assert.Equal(t, t0, e.LandedAt)
			assert.Contains(t, lastNote(e), "the push had already landed")
		}},
		{"restart", func() Entry {
			e := runningChecks()
			e.Skipped = []string{"c"}
			e.Restarts = 2
			return e
		}(), Result{Action: Action{Kind: ActRestart, Entry: 1}}, func(t *testing.T, e Entry) { assertRestarted(t, e, 3) }},
		{"stop", runningChecks(), Result{Action: Action{Kind: ActStop, Entry: 1, State: Failed, Reason: "check a failed twice"}}, func(t *testing.T, e Entry) {
			assert.Equal(t, Failed, e.State)
			assert.Equal(t, "check a failed twice", e.StopReason)
			assert.True(t, e.EndedAt.IsZero(), "a stop is not finished")
			assertUnfinishedRunsCancelled(t, e)
		}},
		{"cancel", runningChecks(), Result{Action: Action{Kind: ActCancel, Entry: 1}}, func(t *testing.T, e Entry) {
			assert.Equal(t, Cancelled, e.State)
			assert.Equal(t, t0, e.EndedAt)
			assertUnfinishedRunsCancelled(t, e)
		}},
		{"fast-forward", landed, Result{Action: Action{Kind: ActFastForward, Entry: 1}, Checkout: &CheckoutResult{Outcome: "fast_forwarded"}}, func(t *testing.T, e Entry) {
			assert.Equal(t, &CheckoutResult{Outcome: "fast_forwarded"}, e.OwnerCheckout)
			assert.True(t, e.EndedAt.IsZero(), "the branch step is still owed")
		}},
		{"delete branch", func() Entry { e := landed; e.OwnerCheckout = &CheckoutResult{Outcome: "behind", N: 2}; return e }(),
			Result{Action: Action{Kind: ActDeleteBranch, Entry: 1}, Branch: &BranchResult{Deleted: true}}, func(t *testing.T, e Entry) {
				assert.Equal(t, &BranchResult{Deleted: true}, e.BranchResult)
				assert.Equal(t, t0, e.EndedAt)
				assert.True(t, e.Finished())
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := entryQueue(tc.start)
			before := q.Clone()
			got := Apply(q, tc.res, t0)
			tc.check(t, only(t, got))
			assert.Equal(t, before, q, "the queue it was given is unchanged")
		})
	}
}

func assertRestarted(t *testing.T, e Entry, restarts int) {
	t.Helper()
	assert.Equal(t, Merging, e.State)
	assert.Equal(t, restarts, e.Restarts)
	assert.Empty(t, e.Base)
	assert.Empty(t, e.Merge)
	assert.Empty(t, e.Checks)
	assert.False(t, e.Selected)
	assert.Empty(t, e.Skipped)
}

func assertUnfinishedRunsCancelled(t *testing.T, e Entry) {
	t.Helper()
	require.Len(t, e.Checks, 2)
	r := e.Checks[0].Runs[0]
	assert.Equal(t, RunFailed, r.State)
	assert.Equal(t, "cancelled", r.Why)
	assert.Equal(t, RunPassed, e.Checks[1].Runs[0].State, "a finished run is left as it was")
}

func TestApply_EveryTransitionAppendsANote(t *testing.T) {
	e := queued(1)
	e.State, e.Base = Merging, baseA
	q := entryQueue(e)
	got := Apply(q, Result{Action: Action{Kind: ActMerge, Entry: 1, Base: baseA}, Merge: mergeM}, t0)
	assert.Len(t, only(t, got).Notes, 1)
	assert.Equal(t, t0, only(t, got).Notes[0].At)
}

func TestApply_ThreeErrorsInARowStopTheEntry(t *testing.T) {
	merging := queued(1)
	merging.State, merging.Base = Merging, baseA
	act := Action{Kind: ActMerge, Entry: 1, Base: baseA}

	q := entryQueue(merging)
	q = Apply(q, Result{Action: act, Err: "timeout one"}, t0)
	q = Apply(q, Result{Action: act, Err: "timeout two"}, t0)
	e := only(t, q)
	assert.Equal(t, Merging, e.State)
	assert.Equal(t, 2, e.Errors)
	assert.Equal(t, "timeout two", e.LastError)

	q = Apply(q, Result{Action: act, Err: "timeout three"}, t0)
	e = only(t, q)
	assert.Equal(t, Failed, e.State)
	assert.Equal(t, "merge failed three times", e.StopReason)
	assert.Equal(t, "timeout three", e.StopDetail)
	assert.True(t, e.EndedAt.IsZero())
}

func TestApply_ASuccessBetweenErrorsResetsTheCount(t *testing.T) {
	merging := queued(1)
	merging.State, merging.Base = Merging, baseA
	act := Action{Kind: ActMerge, Entry: 1, Base: baseA}

	q := entryQueue(merging)
	q = Apply(q, Result{Action: act, Err: "e1"}, t0)
	q = Apply(q, Result{Action: act, Err: "e2"}, t0)
	q = Apply(q, Result{Action: act, Merge: mergeM}, t0)
	e := only(t, q)
	assert.Equal(t, Checking, e.State)
	assert.Zero(t, e.Errors)
	assert.Empty(t, e.LastError)

	sel := Action{Kind: ActSelect, Entry: 1, Merge: mergeM}
	q = Apply(q, Result{Action: sel, Err: "e3"}, t0)
	q = Apply(q, Result{Action: sel, Err: "e4"}, t0)
	assert.Equal(t, Checking, only(t, q).State, "the count started again from zero")
}

func TestApply_ABusySelectCountsNoError(t *testing.T) {
	e := checking(1, baseA, mergeM)
	e.Selected, e.Errors, e.LastError = false, 2, "earlier"
	q := entryQueue(e)
	got := Apply(q, Result{Action: Action{Kind: ActSelect, Entry: 1, Merge: mergeM}, Busy: true}, t0)
	assert.Equal(t, q, got)
}

func TestApply_ARunErrorCountsLikeAnyOther(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM, checkRun("a", run(5, mergeM, RunFailed)), checkRun("b", run(6, mergeM, RunRunning))))
	act := Action{Kind: ActRun, Entry: 1, Check: "a", Attempt: 2, Merge: mergeM}
	for range 3 {
		q = Apply(q, Result{Action: act, Err: "daemon unreachable"}, t0)
	}
	e := only(t, q)
	assert.Equal(t, Failed, e.State)
	assert.Equal(t, "run failed three times", e.StopReason)
	assert.Equal(t, "daemon unreachable", e.StopDetail)
	assert.Equal(t, RunFailed, e.Checks[1].Runs[0].State, "its other run is cancelled with it")
	assert.Equal(t, "cancelled", e.Checks[1].Runs[0].Why)
}

func TestApply_AnAfterStepThatFailsThreeTimesIsRecordedAndTheEntryStaysLanded(t *testing.T) {
	landed := Entry{ID: 1, State: Landed, Base: baseA, Merge: mergeM, LandedAt: t0}

	q := entryQueue(landed)
	act := Action{Kind: ActFastForward, Entry: 1}
	for range 2 {
		q = Apply(q, Result{Action: act, Err: "git: index.lock"}, t0)
		assert.Nil(t, only(t, q).OwnerCheckout)
	}
	q = Apply(q, Result{Action: act, Err: "git: index.lock"}, t0)
	e := only(t, q)
	assert.Equal(t, Landed, e.State)
	assert.Equal(t, &CheckoutResult{Outcome: "error", Detail: "git: index.lock"}, e.OwnerCheckout)
	assert.False(t, e.Finished())
	assert.Zero(t, e.Errors, "the branch step starts its own count")

	del := Action{Kind: ActDeleteBranch, Entry: 1}
	for range 3 {
		q = Apply(q, Result{Action: del, Err: "network down"}, t0)
	}
	e = only(t, q)
	assert.Equal(t, Landed, e.State)
	assert.Equal(t, &BranchResult{Deleted: false, Why: "network down"}, e.BranchResult)
	assert.True(t, e.Finished())
	assert.Equal(t, t0, e.EndedAt)
}

func TestApply_ALateResultChangesNothing(t *testing.T) {
	e := checking(1, baseA, mergeM, checkRun("a"))
	q := entryQueue(e)

	tests := []struct {
		name string
		res  Result
	}{
		{"the queue no longer holds the entry", Result{Action: Action{Kind: ActPush, Entry: 99, Merge: mergeM}}},
		{"a run for a merge from before a restart", Result{Action: Action{Kind: ActRun, Entry: 1, Check: "a", Attempt: 1, Merge: mergeN}, Job: 3}},
		{"a select for another merge", Result{Action: Action{Kind: ActSelect, Entry: 1, Merge: mergeN}, Checks: []Check{{Name: "x"}}}},
		{"a push for another merge", Result{Action: Action{Kind: ActPush, Entry: 1, Merge: mergeN}}},
		{"an error on a push for another merge", Result{Action: Action{Kind: ActPush, Entry: 1, Merge: mergeN}, Err: "late"}},
		{"a cancel for an entry the queue lacks", Result{Action: Action{Kind: ActCancel, Entry: 99}}},
		{"a fast-forward for an entry the queue lacks", Result{Action: Action{Kind: ActFastForward, Entry: 99}, Checkout: &CheckoutResult{Outcome: "up_to_date"}}},
		{"a wait", Result{Action: Action{Kind: ActWait, Reason: "x"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, q, Apply(q, tc.res, t0))
		})
	}
}

func TestApply_AMergeFreeKindIsNotDroppedForANonMatchingMerge(t *testing.T) {
	landed := Entry{ID: 1, State: Landed, Base: baseA, Merge: mergeM}
	got := Apply(entryQueue(landed), Result{Action: Action{Kind: ActFastForward, Entry: 1, Merge: mergeN}, Checkout: &CheckoutResult{Outcome: "up_to_date"}}, t0)
	assert.NotNil(t, only(t, got).OwnerCheckout)
}

func TestApply_AnAfterStepResultOnAnEntryThatIsNotLandedChangesNothing(t *testing.T) {
	q := entryQueue(checking(1, baseA, mergeM))
	assert.Equal(t, q, Apply(q, Result{Action: Action{Kind: ActFastForward, Entry: 1}, Checkout: &CheckoutResult{Outcome: "up_to_date"}}, t0))
}

func TestApply_EndsWithPrune(t *testing.T) {
	old := Entry{ID: 1, State: Cancelled, EndedAt: t0.Add(-15 * 24 * time.Hour)}
	active := checking(2, baseA, mergeM, checkRun("a"))
	q := entryQueue(old, active)
	got := Apply(q, Result{Action: Action{Kind: ActCancel, Entry: 2}}, t0)
	require.Len(t, got.Entries, 1)
	assert.EqualValues(t, 2, got.Entries[0].ID)
	assert.Len(t, q.Entries, 2, "the queue it was given is unchanged")
}

func TestApply_AnEntryThatLandsKeepsItsNotesBounded(t *testing.T) {
	e := checking(1, baseA, mergeM)
	e.State = Pushing
	for range 60 {
		e.AddNote(t0, "x")
	}
	got := Apply(entryQueue(e), Result{Action: Action{Kind: ActPush, Entry: 1, Merge: mergeM}}, t0)
	assert.Len(t, only(t, got).Notes, maxNotes)
}
