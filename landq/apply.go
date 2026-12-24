package landq

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// maxErrors is how many errors in a row an entry's action may have before the
// entry stops (or, for an after-step, records the error and is left).
const maxErrors = 3

// Observe folds the work-queue jobs a tick saw into the active entry's runs
// and returns the new queue. A finished run is recorded the first tick it is
// seen finished, because the job leaves the work queue's list once enough
// others have ended, and jobs holds none of the results kept after that; a run
// whose job is not there is a failed run (fail closed); a timed-out run ends
// failed whatever its job says. Only the active entry is looked at.
// Observe does no I/O and changes nothing it is given.
func Observe(q Queue, jobs map[int64]JobObs, now time.Time) Queue {
	q = q.Clone()
	active, ok := q.Active()
	if !ok {
		return q
	}
	e := &q.Entries[q.index(active.ID)]
	for ci := range e.Checks {
		c := &e.Checks[ci]
		for ri := range c.Runs {
			r := &c.Runs[ri]
			if r.State != RunWaiting && r.State != RunRunning {
				continue
			}
			job, found := jobs[r.Job]
			was := r.State
			switch {
			case r.TimedOut && (!found || job.State == RunPassed || job.State == RunFailed):
				// The cancel took, or the job slipped out with exit 0 as it
				// was signalled: either way the run timed out.
				r.State, r.Why = RunFailed, "timed out"
				r.Ended = endedOr(job, found, now)
				if found {
					r.Exit = job.Exit
				}
			case r.TimedOut:
				// Still running: the cancel has not taken yet.
			case !found:
				r.State, r.Why, r.Ended = RunFailed, "the job's record is gone", now
			default:
				switch job.State {
				case RunPassed:
					r.State, r.Exit, r.Ended = RunPassed, job.Exit, endedOr(job, true, now)
				case RunFailed:
					r.State, r.Exit, r.Ended = RunFailed, job.Exit, endedOr(job, true, now)
					r.Why = job.Why
					if r.Why == "" {
						r.Why = fmt.Sprintf("failed (exit %d)", job.Exit)
					}
				default:
					r.State = job.State
				}
				if !job.Started.IsZero() {
					r.Started = job.Started
				}
			}
			if r.State != was && (r.State == RunPassed || r.State == RunFailed) {
				note := fmt.Sprintf("check %s run %d %s", c.Name, ri+1, r.State)
				if r.Why != "" {
					note += ": " + r.Why
				}
				e.AddNote(now, note)
			}
		}
	}
	return q
}

// endedOr is when a job ended, or now for a job with no recorded end.
func endedOr(job JobObs, found bool, now time.Time) time.Time {
	if found && !job.Ended.IsZero() {
		return job.Ended
	}
	return now
}

// Begin marks, before the action runs, the two states a crash must find: an
// ActMerge sets the entry merging on the action's base, an ActPush sets it
// pushing. Any other kind changes nothing. Begin changes nothing it is given.
func Begin(q Queue, a Action, now time.Time) Queue {
	q = q.Clone()
	i := q.index(a.Entry)
	if i < 0 {
		return q
	}
	e := &q.Entries[i]
	switch a.Kind {
	case ActMerge:
		e.State, e.Base = Merging, a.Base
		e.AddNote(now, "merging onto "+short(a.Base))
	case ActPush:
		e.State = Pushing
		e.AddNote(now, "pushing "+short(e.Merge))
	}
	return q
}

// Apply records what an action found in the entry it named and returns the new
// queue (spec rules 9 to 12 and 15 to 19, and the error count). A result for an
// entry the queue no longer holds, or for a select, run or push of a merge
// commit the entry no longer has (a late result after a restart), changes
// nothing; so does a busy select. Three errors in a row stop the entry as
// failed, and an after-step that fails three times is recorded as an error and
// the entry stays landed. Apply does no I/O, changes nothing it is given, and
// ends with Prune.
func Apply(q Queue, r Result, now time.Time) Queue {
	q = q.Clone()
	a := r.Action
	i := q.index(a.Entry)
	if i < 0 || a.Kind == ActWait {
		return q
	}
	e := &q.Entries[i]
	switch a.Kind {
	case ActSelect, ActRun, ActPush:
		if a.Merge != e.Merge {
			return q
		}
	}
	if a.Kind == ActSelect && r.Busy {
		return q
	}
	if (a.Kind == ActFastForward || a.Kind == ActDeleteBranch) && e.State != Landed {
		return q
	}
	r.Err = noResultIsAnError(r)

	if r.Err != "" {
		applyError(e, a.Kind, r.Err, now)
	} else {
		e.Errors, e.LastError = 0, ""
		applyResult(e, r, now)
	}
	if e.State == Landed && e.Finished() && e.EndedAt.IsZero() {
		e.EndedAt = now
	}
	q.Prune(now)
	return q
}

// noResultIsAnError turns an after-step that came back with neither a result
// nor an error into an error: left alone it would run again every tick with
// nothing counted.
func noResultIsAnError(r Result) string {
	switch {
	case r.Err != "":
		return r.Err
	case r.Action.Kind == ActFastForward && r.Checkout == nil:
		return "the fast-forward returned no result"
	case r.Action.Kind == ActDeleteBranch && r.Branch == nil:
		return "the branch deletion returned no result"
	}
	return ""
}

// applyError counts an error against the entry. The third in a row stops it as
// failed, except for an after-step, which is recorded in the entry's own
// result field and leaves the entry landed.
func applyError(e *Entry, kind ActionKind, err string, now time.Time) {
	e.Errors++
	e.LastError = err
	e.AddNote(now, fmt.Sprintf("%s failed (%d of %d): %s", kind, e.Errors, maxErrors, err))
	if e.Errors < maxErrors {
		return
	}
	switch kind {
	case ActFastForward:
		e.OwnerCheckout = &CheckoutResult{Outcome: "error", Detail: err}
		e.Errors, e.LastError = 0, ""
	case ActDeleteBranch:
		e.BranchResult = &BranchResult{Deleted: false, Why: err}
		e.Errors, e.LastError = 0, ""
	default:
		stop(e, Failed, string(kind)+" failed three times", err, now)
	}
}

// applyResult records a result that carries no error.
func applyResult(e *Entry, r Result, now time.Time) {
	a := r.Action
	switch a.Kind {
	case ActMerge:
		switch {
		case r.Already:
			// rule 9
			e.State, e.LandedAt, e.Merge = Landed, now, ""
			if a.Base != "" {
				e.Base = a.Base
			}
			e.AddNote(now, "already on main")
		case len(r.Conflicts) > 0:
			// rule 10
			stop(e, Conflict, "the merge conflicted", strings.Join(r.Conflicts, ", "), now)
		case r.Refused != "":
			// rule 11
			stop(e, Failed, "the merge was refused", r.Refused, now)
		case r.Merge == "":
			stop(e, Failed, "the merge was refused", "git reported no merge commit", now)
		default:
			e.State, e.Merge = Checking, r.Merge
			if a.Base != "" {
				e.Base = a.Base
			}
			e.Selected, e.Checks, e.Skipped = false, nil, nil
			e.AddNote(now, "merged as "+short(r.Merge))
		}

	case ActSelect:
		if r.InvalidConfig != "" {
			// rule 12
			stop(e, Failed, "the land leaves loom-land.json invalid", r.InvalidConfig, now)
			return
		}
		e.Selected = true
		e.Checks = make([]CheckRun, len(r.Checks))
		names := make([]string, len(r.Checks))
		for i, c := range r.Checks {
			e.Checks[i] = CheckRun{Check: c}
			names[i] = c.Name
		}
		e.Skipped = slices.Clone(r.Skipped)
		if len(r.Checks) == 0 {
			e.AddNote(now, "no checks selected")
		} else {
			e.AddNote(now, "selected "+strings.Join(names, ", "))
		}

	case ActRun:
		c := findCheck(e, a.Check)
		if c == nil || len(c.Runs) >= a.Attempt {
			return // a check the entry lacks, or an attempt already recorded
		}
		c.Runs = append(c.Runs, Run{Job: r.Job, Merge: a.Merge, State: RunWaiting})
		if a.Attempt >= 2 {
			c.FirstTail = slices.Clone(r.FirstTail)
			c.FailedTests = slices.Clone(r.FailedTests[:min(len(r.FailedTests), maxFailedTests)])
		}
		e.AddNote(now, fmt.Sprintf("check %s attempt %d submitted as job %d", c.Name, a.Attempt, r.Job))

	case ActTimeout:
		c := findCheck(e, a.Check)
		if c == nil || len(c.Runs) == 0 {
			return
		}
		c.Runs[len(c.Runs)-1].TimedOut = true
		e.AddNote(now, fmt.Sprintf("check %s ran past its timeout of %s", c.Name, time.Duration(c.Timeout)))

	case ActPush:
		switch {
		case r.Moved:
			// rule 17
			restart(e, now, "the push was rejected: origin's main moved")
		case r.Refused != "":
			// rule 18
			stop(e, Failed, "the push was refused", r.Refused, now)
		default:
			cancelUnfinishedRuns(e, now)
			e.State, e.LandedAt = Landed, now
			e.AddNote(now, "pushed "+short(e.Merge))
		}

	case ActLanded:
		cancelUnfinishedRuns(e, now)
		e.State, e.LandedAt = Landed, now
		e.AddNote(now, "landed: "+a.Reason)

	case ActRestart:
		restart(e, now, "origin's main moved")

	case ActStop:
		state := a.State
		if state != Conflict {
			state = Failed
		}
		stop(e, state, a.Reason, "", now)

	case ActCancel:
		cancelUnfinishedRuns(e, now)
		e.State, e.EndedAt = Cancelled, now
		e.AddNote(now, "cancelled")

	case ActFastForward:
		e.OwnerCheckout = &CheckoutResult{Outcome: r.Checkout.Outcome, N: r.Checkout.N, Detail: r.Checkout.Detail}
		e.AddNote(now, "owner's checkout: "+r.Checkout.Outcome)

	case ActDeleteBranch:
		e.BranchResult = &BranchResult{Deleted: r.Branch.Deleted, Why: r.Branch.Why}
		if r.Branch.Deleted {
			e.AddNote(now, "branch deleted")
		} else {
			e.AddNote(now, "branch kept: "+r.Branch.Why)
		}
	}
}

// stop puts the entry in a stop state (conflict or failed). A stop is not an
// end: the entry waits for a retry or a cancel, so EndedAt stays unset.
func stop(e *Entry, state State, reason, detail string, now time.Time) {
	cancelUnfinishedRuns(e, now)
	e.State, e.StopReason, e.StopDetail = state, reason, detail
	note := string(state) + ": " + reason
	if detail != "" {
		note += ": " + detail
	}
	e.AddNote(now, note)
}

// restart sends the entry back to the merge on whatever origin's base is next
// (rules 7 and 17), with its merge, checks and selection forgotten.
func restart(e *Entry, now time.Time, why string) {
	cancelUnfinishedRuns(e, now)
	e.State = Merging
	e.Restarts++
	e.Base, e.Merge = "", ""
	e.Selected, e.Checks, e.Skipped = false, nil, nil
	e.AddNote(now, fmt.Sprintf("%s: restart %d", why, e.Restarts))
}

// cancelUnfinishedRuns marks every run still waiting or running as failed with
// the reason "cancelled": its job is being cancelled with the entry's move.
func cancelUnfinishedRuns(e *Entry, now time.Time) {
	for ci := range e.Checks {
		for ri := range e.Checks[ci].Runs {
			r := &e.Checks[ci].Runs[ri]
			if r.State == RunWaiting || r.State == RunRunning {
				r.State, r.Why, r.Ended = RunFailed, "cancelled", now
			}
		}
	}
}

func findCheck(e *Entry, name string) *CheckRun {
	for i := range e.Checks {
		if e.Checks[i].Name == name {
			return &e.Checks[i]
		}
	}
	return nil
}

// short is the first 8 characters of a SHA, for a note.
func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
