package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
)

// noJobError is the error for a job the daemon doesn't list and whose folder
// holds no result. why says which kind of missing it is.
type noJobError struct{ why string }

func (e *noJobError) Error() string { return e.why }

// findJob is job id from the daemon's list, else from the result kept in its
// folder (lookupJob). A job just submitted may not be in the list yet: awaitJob
// waits for that.
func (d *client) findJob(id sched.JobID) (core.JobView, error) { return lookupJob(d.Queue(), id) }

// lookedUp is findJob as core.ChainLines asks for a job.
func (d *client) lookedUp(id sched.JobID) (core.JobView, bool) {
	v, err := d.findJob(id)
	return v, err == nil
}

// lookupJob is job id in q's list, else the result kept in its folder: a
// folder can hold one while its job is still listed. Its error is a *noJobError,
// whose text says which kind of missing the job is. A list that didn't load
// says nothing of any job, so the error is then why it didn't. A daemon from
// before NextID gives none; the ID was given to a job if a later one was. No
// job is given one below 1.
func lookupJob(q core.QueueView, id sched.JobID) (core.JobView, error) {
	if v, ok := jobOf(q, id); ok {
		return v, nil
	}
	if q.NextID == 0 && q.Paused != "" && len(q.Jobs) == 0 {
		return core.JobView{}, &noJobError{fmt.Sprintf("loom can't tell what became of job %d: %s", id, q.Paused)}
	}
	r, err := sched.ReadResult(q.Dir, id)
	switch {
	case err == nil:
		return core.JobViewOf(q.Dir, r), nil
	case !errors.Is(err, fs.ErrNotExist):
		return core.JobView{}, &noJobError{fmt.Sprintf("job %d's result can't be read: %v", id, err)}
	}
	later := func(j core.JobView) bool { return j.ID > id }
	if id >= 1 && (id < q.NextID || slices.ContainsFunc(q.Jobs, later)) {
		return core.JobView{}, &noJobError{sched.GoneJobText(id)}
	}
	return core.JobView{}, &noJobError{sched.NoJobText(id)}
}

// outputGone reports whether job v ran to an end and its output.log isn't
// there any more, as a removal of its result that was cut short leaves it:
// read as it is, that is a job that printed nothing. A job that hasn't ended,
// or never ran, has no output to miss. A cancelled one counts as run only by
// its exit, since the Started of one a worker held is when it was picked. A
// log that can't be looked at isn't gone: reading it says why.
func outputGone(v core.JobView) bool {
	ran := false
	switch v.State {
	case sched.Done:
		ran = true
	case sched.Failed:
		_, _, ran = ranAs(v)
	case sched.Cancelled:
		ran = v.Exit != nil && v.Exit.Error == ""
	case sched.Lost:
		ran = !v.Started.IsZero()
	}
	if !ran {
		return false
	}
	_, err := os.Stat(v.LogPath)
	return errors.Is(err, fs.ErrNotExist)
}

// sayOutputGone says on stderr that job v's output is gone, if it is.
func (d *client) sayOutputGone(v core.JobView) {
	if outputGone(v) {
		d.say("job %d's output is gone", v.ID)
	}
}
