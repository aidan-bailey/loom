package sched

import "slices"

// RemotePick is a queued remote-eligible job and the idle worker that is to
// take it.
type RemotePick struct {
	Job    JobID
	Worker string
}

// PickRemote pairs the queued remote-eligible jobs in jobs with the idle
// workers (remote job workers spec, "Dispatch"). In queue order it takes each
// Queued job whose Placement is PlaceRemote and that no running job's lock,
// nor a lock a pick before it took, blocks: such a job waits, and is in
// neither result. A Parked job and a job still being sized (Sizing) are in
// neither either, and a Forced job is picked like any other. Workers go out
// in two passes. First, in queue order, each such job whose After
// prerequisite ran on a worker (Record.Worker) that is idle gets that
// worker, so an earlier job cannot take it. Then each job left, in queue
// order, gets the first idle worker left. A job whose After prerequisite
// ran locally (its record ended with no Worker) is returned in local, and
// so is a job with no idle worker left: the host's own machinery runs them,
// and they take no lock. A pick takes its job's named lock at once, so it
// may take one ahead of a local job queued before it: part 1 has no wait,
// and that job's turn comes once the remote job ends. picks come in queue
// order. idle is the worker IDs in the order to use them. It is a pure
// function of its arguments, which it leaves as they are, and the caller
// passes only the jobs local admission would consider.
func PickRemote(jobs []Record, idle []string) (picks []RemotePick, local []JobID) {
	byID := make(map[JobID]Record, len(jobs))
	var queued []Record
	for _, r := range jobs {
		byID[r.ID] = r
		if r.State == Queued && r.Placement == PlaceRemote && !r.Parked && r.Sizing == "" {
			queued = append(queued, r)
		}
	}
	slices.SortFunc(queued, queueOrder)

	free := slices.Clone(idle)
	held := lockHolders(jobs)
	workerOf := make(map[JobID]string, len(queued))
	assign := func(r Record, i int) {
		workerOf[r.ID] = free[i]
		free = slices.Delete(free, i, i+1)
		held.take(r)
	}
	// First pass: a dependent gets the idle worker its prerequisite ran on.
	for _, r := range queued {
		if i := preferredWorker(byID, r, free); i >= 0 && held.blocks(r) == "" {
			assign(r, i)
		}
	}
	// Second pass: every other job takes the first idle worker left, or goes
	// local.
	for _, r := range queued {
		if _, ok := workerOf[r.ID]; ok || held.blocks(r) != "" {
			continue
		}
		if ranLocally(byID, r) || len(free) == 0 {
			local = append(local, r.ID)
			continue
		}
		assign(r, 0)
	}
	for _, r := range queued {
		if w, ok := workerOf[r.ID]; ok {
			picks = append(picks, RemotePick{Job: r.ID, Worker: w})
		}
	}
	return picks, local
}

// ranLocally reports whether r has an After prerequisite among the jobs that
// ended with no Worker: it ran on the host.
func ranLocally(byID map[JobID]Record, r Record) bool {
	pre, ok := byID[r.After]
	return r.After != 0 && ok && pre.Worker == ""
}

// preferredWorker is the index in free of the worker r's prerequisite ran
// on, or -1 when r has no prerequisite, it is not among the jobs, it ran
// locally, or its worker is not free.
func preferredWorker(byID map[JobID]Record, r Record, free []string) int {
	if r.After == 0 {
		return -1
	}
	pre, ok := byID[r.After]
	if !ok || pre.Worker == "" {
		return -1
	}
	return slices.Index(free, pre.Worker)
}
