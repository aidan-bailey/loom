package landq

import (
	"fmt"
	"time"
)

// Snapshot is what one tick found out, for one workspace, before Decide
// runs. The model builds it; Decide reads it and nothing else but the queue.
type Snapshot struct {
	Now           time.Time
	Enabled       bool   // the workspace's switch
	QueueErr      string // why the queue file did not load
	InFlight      bool   // an action is out
	FetchErr      string // this tick's fetch failed
	OriginBase    string // origin's base as fetched this tick; "" when no fetch ran
	ConfigErr     string // loom-land.json is missing or invalid at the last fetched base
	MergeOnOrigin bool   // the active entry's Merge is OriginBase or behind it
}

// JobObs is one work-queue job as a tick saw it. State is RunWaiting,
// RunRunning, RunPassed (exit 0) or RunFailed (any other end).
type JobObs struct {
	State   RunState
	Exit    int
	Why     string
	Started time.Time
	Ended   time.Time
}

// ActionKind is what an Action asks the model to do.
type ActionKind string

// The kinds of action. ActWait does nothing but say why the queue waits.
const (
	ActWait         ActionKind = "wait"
	ActMerge        ActionKind = "merge"
	ActSelect       ActionKind = "select"
	ActRun          ActionKind = "run"
	ActTimeout      ActionKind = "timeout"
	ActPush         ActionKind = "push"
	ActLanded       ActionKind = "landed"
	ActRestart      ActionKind = "restart"
	ActStop         ActionKind = "stop"
	ActCancel       ActionKind = "cancel"
	ActFastForward  ActionKind = "fast_forward"
	ActDeleteBranch ActionKind = "delete_branch"
)

// Action is one step Decide asks for. Entry names the entry by ID; the other
// fields are the ones the kind documents.
type Action struct {
	Kind    ActionKind `json:"kind"`
	Entry   int64      `json:"entry,omitempty"`
	Base    string     `json:"base,omitempty"`    // ActMerge
	Merge   string     `json:"merge,omitempty"`   // ActSelect, ActRun, ActPush
	Check   string     `json:"check,omitempty"`   // ActRun, ActTimeout
	Attempt int        `json:"attempt,omitempty"` // ActRun: 1 or 2
	Job     int64      `json:"job,omitempty"`     // ActTimeout
	State   State      `json:"state,omitempty"`   // ActStop: conflict or failed
	Reason  string     `json:"reason,omitempty"`  // ActWait, ActStop, ActLanded
}

// Result is what running an Action found, for Apply.
type Result struct {
	Action Action
	Err    string // a timeout or network error: counted, three in a row stop the entry
	Busy   bool   // ActSelect: a job still runs in a check's checkout; nothing changes

	Merge     string   // ActMerge: the merge commit
	Already   bool     // ActMerge: the commit is already on origin's base
	Conflicts []string // ActMerge
	Refused   string   // ActMerge, ActPush: git's output for a refusal that is no conflict and no moved base

	Checks        []Check  // ActSelect
	Skipped       []string // ActSelect
	InvalidConfig string   // ActSelect: the merged tree's loom-land.json is invalid

	Job         int64    // ActRun
	FirstTail   []string // ActRun, attempt 2
	FailedTests []string // ActRun, attempt 2

	Moved    bool            // ActPush: rejected because origin's base moved
	Checkout *CheckoutResult // ActFastForward
	Branch   *BranchResult   // ActDeleteBranch
}

// maxRestarts is how many times an entry goes back to the merge on a moved
// base before it stops as failed (rule 8).
const maxRestarts = 5

// WantsFetch reports whether this tick needs origin's base fetched: for an
// entry about to merge or push, always (a pushing entry's cancel included,
// which Decide makes only on a fetched base); while its checks run, at most once a
// minute, and at once when every check has passed (the push needs the base as
// it is). A landed entry's after-steps and an empty queue never fetch.
func WantsFetch(q Queue, lastFetch, now time.Time) bool {
	e, ok := q.Active()
	if !ok {
		e, ok = q.Next()
	}
	if !ok {
		return false
	}
	switch e.State {
	case Landed:
		return false
	case Checking:
		if e.Selected && allPassed(e) {
			return true
		}
		return now.Sub(lastFetch) >= time.Minute
	}
	return true
}

// Decide is the land queue's rule table (spec, "The rule table"): for one
// workspace, the first rule that matches decides, and the actions come back in
// order. It returns at most one action besides waits. Decide does no I/O and
// changes nothing it is given. Rules 10, 11, 17 and 18 are what Apply does
// with a result.
func Decide(s Snapshot, q Queue) []Action {
	// rule 1
	if !s.Enabled {
		return waitFor("the land queue is off")
	}
	if s.QueueErr != "" {
		return waitFor(s.QueueErr)
	}
	// rule 2
	if s.InFlight {
		return nil
	}
	// rule 3
	e, ok := q.Active()
	if !ok {
		e, ok = q.Next()
	}
	if !ok {
		return nil
	}
	// rule 19: before rules 4 and 5, so a failed fetch or a bad checks file
	// never holds up a landed entry's after-steps.
	if e.State == Landed {
		if e.OwnerCheckout == nil {
			return []Action{{Kind: ActFastForward, Entry: e.ID}}
		}
		if e.BranchResult == nil {
			return []Action{{Kind: ActDeleteBranch, Entry: e.ID}}
		}
		return nil
	}
	// rule 4
	if s.FetchErr != "" {
		return waitFor("the fetch of origin's main failed: " + s.FetchErr)
	}
	// rule 5
	if s.ConfigErr != "" {
		return waitFor("loom-land.json is not usable on origin's main: " + s.ConfigErr)
	}
	// A crash between the push and its record: origin's main already holds
	// the merge. Before rule 6, so a cancel never records a push that landed
	// as cancelled.
	if e.Merge != "" && s.MergeOnOrigin && (e.State == Checking || e.State == Pushing) {
		return []Action{{Kind: ActLanded, Entry: e.ID, Reason: "the push had already landed"}}
	}
	// rule 6: a pushing entry's push may have reached origin, so its cancel
	// waits for a tick whose fetch found the merge not on origin's main.
	if e.CancelAsked {
		if e.State == Pushing && s.OriginBase == "" {
			return waitFor("the cancel waits for a fetch of origin's main: the push may have landed")
		}
		return []Action{{Kind: ActCancel, Entry: e.ID}}
	}
	// rule 7
	if (e.State == Checking || e.State == Pushing) && s.OriginBase != "" && s.OriginBase != e.Base {
		return []Action{{Kind: ActRestart, Entry: e.ID}}
	}
	if e.Merge == "" {
		// rule 8
		if e.Restarts >= maxRestarts {
			return []Action{{Kind: ActStop, Entry: e.ID, State: Failed, Reason: "origin's main kept moving"}}
		}
		// rule 9
		if s.OriginBase == "" {
			return waitFor("origin's main has not been fetched")
		}
		return []Action{{Kind: ActMerge, Entry: e.ID, Base: s.OriginBase}}
	}
	// rule 12: select the checks
	if !e.Selected {
		return []Action{{Kind: ActSelect, Entry: e.ID, Merge: e.Merge}}
	}
	// rule 13, across every check before rules 15 and 14, so a check past
	// its timeout is cancelled whatever the others owe.
	for _, c := range e.Checks {
		if r, ok := lastRun(c); ok && r.State == RunRunning && !r.TimedOut && !r.Started.IsZero() &&
			c.Timeout > 0 && s.Now.Sub(r.Started) > time.Duration(c.Timeout) {
			return []Action{{Kind: ActTimeout, Entry: e.ID, Check: c.Name, Job: r.Job}}
		}
	}
	// rule 15, across every check before rule 14 and before more checks are
	// submitted: one check's second failure stops the entry while another's
	// retry is still owed.
	for _, c := range e.Checks {
		if r, ok := lastRun(c); ok && len(c.Runs) >= 2 && r.State == RunFailed {
			return []Action{{Kind: ActStop, Entry: e.ID, State: Failed, Reason: fmt.Sprintf("check %s failed twice", c.Name)}}
		}
	}
	// rule 12: submit the first selected check that has no run
	for _, c := range e.Checks {
		if len(c.Runs) == 0 {
			return []Action{{Kind: ActRun, Entry: e.ID, Check: c.Name, Attempt: 1, Merge: e.Merge}}
		}
	}
	// rule 14
	for _, c := range e.Checks {
		if r, ok := lastRun(c); ok && len(c.Runs) == 1 && r.State == RunFailed {
			return []Action{{Kind: ActRun, Entry: e.ID, Check: c.Name, Attempt: 2, Merge: e.Merge}}
		}
	}
	// rule 16: a push only for a selected set of checks whose last runs all
	// passed on this very merge commit.
	if allPassed(e) {
		if s.OriginBase == "" {
			return waitFor("origin's main has not been fetched")
		}
		return []Action{{Kind: ActPush, Entry: e.ID, Merge: e.Merge}}
	}
	// A run that passed on some other merge commit is no pass; it can't
	// happen (a restart clears the checks), and a land that can't go on says
	// so instead of waiting in silence.
	for _, c := range e.Checks {
		if r, ok := lastRun(c); ok && r.State == RunPassed && r.Merge != e.Merge {
			return waitFor(fmt.Sprintf("check %s passed on another merge commit than the entry's", c.Name))
		}
	}
	return nil
}

func waitFor(reason string) []Action {
	return []Action{{Kind: ActWait, Reason: reason}}
}

// lastRun is the check's latest run, if it has one.
func lastRun(c CheckRun) (Run, bool) {
	if len(c.Runs) == 0 {
		return Run{}, false
	}
	return c.Runs[len(c.Runs)-1], true
}

// allPassed reports whether every check of e has a last run that passed on e's
// merge commit. No checks is vacuously true.
func allPassed(e Entry) bool {
	for _, c := range e.Checks {
		if r, ok := lastRun(c); !ok || r.State != RunPassed || r.Merge != e.Merge {
			return false
		}
	}
	return true
}
