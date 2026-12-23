package core

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
)

// What becomes of a job retention lets go (feedback batch 3 spec, ADEVT-1922).
// Its result is written into its folder (retainFinished), only then does it
// leave the list (deliverResults), and only once that list is saved is the
// folder stripped to its log and its record (tidyKept): a stop between any two
// steps loses nothing, and the next boot goes on from there (loadKept). The
// loop reads no result: queueState.kept holds what is on disk.

// resultWrite is what came of writing one job's result.
type resultWrite struct {
	id   sched.JobID
	kept sched.Kept
	err  error
}

// resultsWritten is writeResultsJob's result, one entry for each job.
type resultsWritten struct{ writes []resultWrite }

// writeResultsJob writes the results of recs, which have ended, off the loop.
func writeResultsJob(dir string, recs []sched.Record) Job {
	return func() any {
		var r resultsWritten
		for _, rec := range recs {
			kept, err := sched.WriteResult(dir, rec)
			r.writes = append(r.writes, resultWrite{id: rec.ID, kept: kept, err: err})
		}
		return r
	}
}

// deliverResults takes the jobs whose results are written off the list, those
// that may still go: one that has gained a follower since stays. So does one
// whose result couldn't be written, until the next job that ends has
// retainFinished try again. A job whose folder is gone leaves with no result,
// since there is nothing to keep and no later try would find any.
func (m *Model) deliverResults(r resultsWritten) {
	q := m.queue
	may := map[sched.JobID]bool{}
	for _, id := range droppable(q.store.Jobs, q.policy.KeepFinished) {
		may[id] = true
	}
	gone := map[sched.JobID]bool{}
	var failed []int64
	var firstErr error
	for _, w := range r.writes {
		delete(q.writing, w.id)
		missing := errors.Is(w.err, fs.ErrNotExist)
		switch {
		case w.err != nil && !missing:
			failed = append(failed, int64(w.id))
			firstErr = cmp.Or(firstErr, w.err)
		case !may[w.id]:
		default:
			gone[w.id] = true
			if !missing {
				q.kept[w.id] = w.kept
			}
		}
	}
	if len(failed) > 0 {
		log.For("core").Warn("queue.result_write_failed", "jobs", failed, "first_err", firstErr)
	}
	if len(gone) == 0 {
		return
	}
	q.store.Jobs = slices.DeleteFunc(q.store.Jobs, func(rec sched.Record) bool { return gone[rec.ID] })
	q.keptMoved = true
	q.moved()
	m.saveQueueQuiet("retention")
}

// loadKept reads the kept results into queueState.kept, once jobs.json has
// loaded, and finishes what a stop left undone: a strip, or a trim. Results
// that can't be read are left alone and uncounted, and one warning says how
// many and why the first. It runs in Boot, before the loop.
func (m *Model) loadKept() {
	q := m.queue
	kept, err := sched.LoadResults(q.dir, func(id sched.JobID) bool { return q.index(id) >= 0 })
	if err != nil {
		failed := []error{err}
		var each interface{ Unwrap() []error }
		if errors.As(err, &each) {
			failed = each.Unwrap()
		}
		log.For("core").Warn("queue.results_load_failed", "dir", q.dir, "failed", len(failed), "first_err", failed[0])
	}
	for _, k := range kept {
		q.kept[k.Record.ID] = k
	}
	q.keptMoved = true
	m.tidyKept()
}

// tidyKept strips the folders of the kept results that hold more than a
// result, and removes the results past the limits, off the loop. The caller
// has just saved or loaded jobs.json, so that a job in q.kept is in neither
// list; one that is in the list all the same is left alone. A strip or a trim
// that fails is logged, and tried again only at the next boot.
func (m *Model) tidyKept() {
	q := m.queue
	if !q.keptMoved {
		return
	}
	q.keptMoved = false
	for _, rec := range q.store.Jobs {
		delete(q.kept, rec.ID)
	}
	trim := trimKept(q.kept, sched.KeepResults, sched.KeepResultsBytes)
	for _, id := range trim {
		delete(q.kept, id)
	}
	var strip []sched.JobID
	for id, k := range q.kept {
		if k.Unclean {
			strip = append(strip, id)
			k.Unclean = false
			q.kept[id] = k
		}
	}
	if len(strip) > 0 || len(trim) > 0 {
		slices.Sort(strip)
		m.spawnBackground(tidyKeptJob(q.dir, strip, trim))
	}
}

// tidyKeptJob strips the folders of strip and removes those of trim. A folder
// to be removed is stripped first: the strip refuses one with no result, and
// leaves RemoveJobDir only the log and the record, which it takes in that
// order. So a stop on the way leaves a record, which the next boot counts
// against the limits again, or at the very last an empty folder, and never a
// spec.json or a log that nothing would ever clear.
func tidyKeptJob(dir string, strip, trim []sched.JobID) Job {
	return func() any {
		for _, id := range strip {
			if err := sched.StripJobDir(dir, id); err != nil {
				log.For("core").Warn("queue.strip_job_dir_failed", "job", int64(id), "err", err)
			}
		}
		for _, id := range trim {
			err := sched.StripJobDir(dir, id)
			if err == nil {
				err = sched.RemoveJobDir(dir, id)
			}
			if err != nil {
				log.For("core").Warn("queue.remove_job_dir_failed", "job", int64(id), "err", err)
			}
		}
		return nil
	}
}

// trimKept is the results to let go so that at most results and size bytes of
// them stay, oldest end first, by ID when equal. A result over size on its own
// goes before that and takes no other with it.
func trimKept(kept map[sched.JobID]sched.Kept, results int, size int64) []sched.JobID {
	var out []sched.JobID
	var rest []sched.Kept
	var total int64
	for id, k := range kept {
		if k.Bytes > size {
			out = append(out, id)
			continue
		}
		rest = append(rest, k)
		total += k.Bytes
	}
	slices.Sort(out)
	slices.SortFunc(rest, func(a, b sched.Kept) int {
		return cmp.Or(a.Record.Ended.Compare(b.Record.Ended), cmp.Compare(a.Record.ID, b.Record.ID))
	})
	for len(rest) > results || total > size {
		out = append(out, rest[0].Record.ID)
		total -= rest[0].Bytes
		rest = rest[1:]
	}
	return out
}

// issued reports whether id was given to a job. Nothing is known of any ID
// while jobs.json hasn't loaded.
func (q *queueState) issued(id sched.JobID) bool {
	return q.loadErr == nil && id >= 1 && id < q.store.NextID
}

// missing is what a request naming job id, which isn't in the list, is refused
// with: never issued, finished with its result kept, or gone. A list that
// didn't load says nothing of any job, so the answer is then why it didn't.
func (q *queueState) missing(id sched.JobID) error {
	if q.loadErr != nil {
		return errors.New(q.pauseReason(nil))
	}
	if !q.issued(id) {
		return errors.New(sched.NoJobText(id))
	}
	if _, ok := q.kept[id]; ok {
		return fmt.Errorf("job %d has finished", id)
	}
	return errors.New(sched.GoneJobText(id))
}

// missingPrerequisite is why no job may be submitted --after job id, which
// isn't in the list. One that was done is refused too: a worker could then
// take the new job without the build that is on this host.
func (q *queueState) missingPrerequisite(id sched.JobID, owner InstanceID) error {
	if k, ok := q.kept[id]; ok {
		if err := prerequisiteRefusal(k.Record, owner); err != nil {
			return err
		}
		return fmt.Errorf("job %d was done, and has left the list since: submit without --after", id)
	}
	if q.issued(id) {
		return fmt.Errorf("job %d is no longer kept, so loom can't tell whether it succeeded: submit without --after if you know it did", id)
	}
	return q.missing(id)
}
