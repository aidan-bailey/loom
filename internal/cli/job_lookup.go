package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
)

// noJobError is the error for a job the daemon doesn't list and whose folder
// holds no result. why says which kind of missing it is; unknown is set for
// the two that say nothing of the job, a list that didn't load and a result
// that can't be read: a later look may find it.
type noJobError struct {
	why     string
	unknown bool
}

func (e *noJobError) Error() string { return e.why }

// cantTell reports whether missing, findJob's error, leaves open what became
// of the job: nothing may then be recorded or said of its end.
func cantTell(missing error) bool {
	var e *noJobError
	return errors.As(missing, &e) && e.unknown
}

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
		return core.JobView{}, &noJobError{why: fmt.Sprintf("loom can't tell what became of job %d: %s", id, q.Paused), unknown: true}
	}
	r, err := sched.ReadResult(q.Dir, id)
	switch {
	case err == nil:
		return core.JobViewOf(q.Dir, r), nil
	case !errors.Is(err, fs.ErrNotExist):
		return core.JobView{}, &noJobError{why: fmt.Sprintf("job %d's result can't be read: %v", id, err), unknown: true}
	}
	later := func(j core.JobView) bool { return j.ID > id }
	if id >= 1 && (id < q.NextID || slices.ContainsFunc(q.Jobs, later)) {
		return core.JobView{}, &noJobError{why: sched.GoneJobText(id)}
	}
	return core.JobView{}, &noJobError{why: sched.NoJobText(id)}
}

// outputGone reports whether job v's output is gone: v ran, and read says
// that no output.log was there when a command opened it to read it. A removal
// of its result that was cut short leaves it so, and unsaid it reads as a job
// that printed nothing. Only the exit record proves that a job ran: Started is
// set before there is a process or a log.
func outputGone(v core.JobView, read bool) bool {
	return !read && v.Exit != nil && v.Exit.Error == ""
}

// sayOutputGone says on stderr that job v's output is gone, if it is.
func (d *client) sayOutputGone(v core.JobView, read bool) {
	if outputGone(v, read) {
		d.say("job %d's output is gone", v.ID)
	}
}
