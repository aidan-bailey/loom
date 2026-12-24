package core

import (
	"slices"

	"github.com/aidan-bailey/loom/sched"
)

// chainKept is how many links a kept or unfinished job holds the finished jobs
// before it: more than the longest chains (flow's gate runs, 16), and few
// enough that always naming the last job with --after doesn't keep everything.
const chainKept = 20

// droppable is the IDs of the finished jobs retention lets go, oldest end
// first; nil for keep <= 0. A finished job stays while any of these holds:
//
//  1. it is among the newest keep finished jobs;
//  2. its own message is still on its way (wantsNotice);
//  3. an unfinished job, or one kept by rule 1 or 2, comes after it in a
//     chain, at most chainKept links down.
//
// Rules 2 and 3 only add to the newest keep, and a job kept by rule 3 alone
// starts no walk of its own, or a chain would keep all of itself.
func droppable(jobs []sched.Record, keep int) []sched.JobID {
	if keep <= 0 {
		return nil
	}
	after := make(map[sched.JobID]sched.JobID, len(jobs))
	var finished, roots []sched.Record
	for _, r := range jobs {
		after[r.ID] = r.After
		if r.State.Finished() {
			finished = append(finished, r)
		} else {
			roots = append(roots, r)
		}
	}
	if len(finished) <= keep {
		return nil
	}
	slices.SortStableFunc(finished, func(a, b sched.Record) int { return a.Ended.Compare(b.Ended) })
	for i, r := range finished {
		if i >= len(finished)-keep || wantsNotice(r) {
			roots = append(roots, r)
		}
	}
	kept := map[sched.JobID]bool{}
	for _, r := range roots {
		id := r.ID
		kept[id] = true
		for range chainKept { // the bound also ends a cycle
			if id = after[id]; id == 0 {
				break
			}
			kept[id] = true
		}
	}
	var drop []sched.JobID
	for _, r := range finished {
		if !kept[r.ID] {
			drop = append(drop, r.ID)
		}
	}
	return drop
}
