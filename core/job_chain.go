package core

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/aidan-bailey/loom/sched"
)

// chainListed is how many jobs ChainLines lists, as many as retention keeps
// before a job (chainKept).
const chainListed = 20

// JobViewOf is the part of a job's view that its record alone gives; dir is
// the jobs directory. What the queue, its beliefs or the sessions add (Need,
// the owner's names, the durations, the usage, the wait) is left zero:
// queueJobView fills it in. The view shares nothing with r.
func JobViewOf(dir string, r sched.Record) JobView {
	jv := JobView{
		ID:           r.ID,
		State:        r.State,
		Description:  r.Description,
		Argv:         slices.Clone(r.Argv),
		Cwd:          r.Cwd,
		Owner:        InstanceID(r.Owner),
		Agent:        r.Agent,
		Claim:        r.Claim,
		Submitted:    r.Submitted,
		Started:      r.Started,
		Ended:        r.Ended,
		Failure:      r.Failure,
		CancelReason: r.CancelReason,
		PeakRSSKB:    r.PeakRSSKB,
		LogPath:      filepath.Join(sched.JobDir(dir, r.ID), sched.LogFile),
		Kind:         r.Kind,
		Notice:       r.Notice,
		NoticeWhy:    r.NoticeWhy,
		Signature:    r.Signature,
		Sizing:       r.Sizing,
		Sources:      r.Sources,
		Learned:      r.Learned,
		FamilyRuns:   r.FamilyRuns,
		AboveCap:     r.AboveCap,
		BelowKB:      r.BelowKB,
		Unsized:      r.Unsized,
		AgentWhy:     r.AgentWhy,
		Spare:        r.Spare,
		Explored:     r.Explored,
		After:        r.After,
		Ready:        r.Ready,
		Unit:         r.Unit,
		Uncontained:  r.Uncontained,
		Attempt:      r.Attempt,
		Rung:         r.Rung,
		Requeues:     r.Requeues,
		LastRequeue:  r.LastRequeue,
		Requeued:     r.Requeued,
		NoRequeue:    r.NoRequeue,
		Borrower:     r.Borrower,
		LentAt:       r.LentAt,
		GaveBack:     r.GaveBack,
		Locks:        slices.Clone(r.Locks),

		Forced:         r.Forced,
		Parked:         r.Parked,
		Unparked:       r.Unparked,
		PausedAt:       r.PausedAt,
		PauseReclaimed: r.PauseReclaimed,
		Control:        r.Control,
		ControlErr:     r.ControlErr,
	}
	if r.Exit != nil {
		e := *r.Exit
		jv.Exit = &e
	}
	return jv
}

// ChainLines is one line for each job that ran before v in its chain, nearest
// first: how long it took and where its log is. job finds a job by ID. A job
// ran before the next one when that one was held after it and then released
// (its Ready is after its Submitted); one that had ended before the next was
// submitted held nothing up, so the walk ends there. Its result may come with
// v's message alone, or its submitter may have been told of it already, when
// no later job's message goes to the same agent (settleChain): it gets its
// line either way. A job no longer listed is said and ends the walk, and so
// does the chainListed-th line.
func ChainLines(v JobView, job func(sched.JobID) (JobView, bool)) []string {
	var lines []string
	for v.After != 0 && v.Ready.After(v.Submitted) {
		if len(lines) == chainListed {
			return append(lines, fmt.Sprintf("The jobs before job %d aren't listed.", v.ID))
		}
		p, ok := job(v.After)
		if !ok {
			return append(lines, fmt.Sprintf("Job %d, which came before it, is no longer listed.", v.After))
		}
		took := ""
		if !p.Started.IsZero() {
			took = " in " + roundedDur(p.Ended.Sub(p.Started))
		}
		lines = append(lines, fmt.Sprintf("Job %d %q was done%s. Log: %s", p.ID, p.Description, took, p.LogPath))
		v = p
	}
	return lines
}
