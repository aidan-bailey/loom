package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
)

const (
	// maxWaitFor is the longest `loom job wait --for`, in seconds.
	maxWaitFor = 3600
	// maxTail is the most lines --tail takes, as the daemon's bound for a
	// submission's.
	maxTail = 200
)

// boundedWait is what `loom job wait --for` asks for: to wait for job id until
// deadline, which is secs after the command began, and then to print the last
// tail lines of its log.
type boundedWait struct {
	id       sched.JobID
	secs     int
	deadline time.Time
	tail     int
}

// waitFlags are the flags of `loom job wait`. secs is text, so that a value
// that is no number is refused with this command's code rather than cobra's.
type waitFlags struct {
	secs string
	tail int
}

// add registers the flags on c.
func (f *waitFlags) add(c *cobra.Command) {
	c.Flags().StringVar(&f.secs, "for", "", "Wait at most `S` seconds, 1–3600, then exit with 75 if the job hasn't ended")
	c.Flags().IntVar(&f.tail, "tail", defaultTail, "With --for, lines of the log's end to print, 0–200")
}

// bound is the wait the flags ask for of the job named id, begun at began, but
// for its job; nil without --for. A value it can't take is refused with
// exitNotRun, since exit 1 would read as the job's own.
func (f *waitFlags) bound(c *cobra.Command, id string, began time.Time) (*boundedWait, error) {
	refuse := func(format string, a ...any) (*boundedWait, error) {
		return nil, &ExitError{Code: exitNotRun, Msg: fmt.Sprintf(format, a...)}
	}
	bounded := c.Flags().Changed("for")
	secs, err := strconv.Atoi(f.secs)
	switch {
	case bounded && (err != nil || secs < 1 || secs > maxWaitFor):
		return refuse("--for is %q: it must be whole seconds from 1 to %d", f.secs, maxWaitFor)
	case f.tail < 0 || f.tail > maxTail:
		return refuse("--tail is %d: it must be 0–%d", f.tail, maxTail)
	case !bounded && c.Flags().Changed("tail"):
		return refuse("--tail goes with --for: loom job logs %s --tail %d prints the end of a log", id, f.tail)
	case !bounded:
		return nil, nil
	}
	return &boundedWait{secs: secs, deadline: began.Add(time.Duration(secs) * time.Second), tail: f.tail}, nil
}

// again is the command that waits on.
func (w boundedWait) again() string { return fmt.Sprintf("loom job wait %d --for %d", w.id, w.secs) }

// waitFor waits for w's job until w's deadline, printing nothing meanwhile. Of
// a job that has ended by then it prints the end of the log on out, how it
// ended on stderr, and returns its own exit code. Of one that may go on, the
// daemon away included, it says so and how to wait on, and returns
// exitStillRunning. It asks for no message, an interrupt's end included: the
// submission has settled that. Its other ends are follow's.
func (d *client) waitFor(out io.Writer, w boundedWait, signalled func() os.Signal) error {
	return d.withReaders(out, func(out io.Writer) error {
		v, err := d.endWithin(w)
		var (
			noJob *noJobError
			lost  *lostDaemonError
		)
		switch {
		case d.unread(err):
			return err
		case err == nil:
			return d.printEnd(out, v, w.tail)
		case errors.As(err, &noJob), errors.As(err, &lost):
			d.say("%v", err)
			return &ExitError{Code: exitNotRun}
		case !errors.Is(err, context.DeadlineExceeded):
			return d.leave(v, w.id, signalled())
		case d.Err() != nil:
			d.say("job %d may still be running: the loom daemon is away. Go on with %s", w.id, w.again())
		default:
			d.say("job %d hasn't ended after %d s: %s. Go on with %s", w.id, w.secs, standing(d.Queue(), v), w.again())
		}
		return &ExitError{Code: exitStillRunning}
	})
}

// endWithin follows w's job in silence to its end, and returns its last view.
// d's context ends at w's deadline meanwhile, which ends every wait of the
// follower's, a dial included. A job seen ended after it has ended all the same
// (jobFollower.run).
func (d *client) endWithin(w boundedWait) (core.JobView, error) {
	command := d.ctx
	ctx, cancel := context.WithDeadline(command, w.deadline)
	defer func() {
		cancel()
		d.ctx = command
	}()
	d.ctx = ctx
	f := &jobFollower{d: d, id: w.id, quiet: true, silent: true}
	return f.runAcrossOutages()
}

// printEnd ends the wait for job v, which has ended.
func (d *client) printEnd(out io.Writer, v core.JobView, tail int) error {
	line, code := jobOutcome(v)
	end := core.LogEnd(v.LogPath, tail)
	if end != "" {
		if _, err := fmt.Fprintln(out, end); d.unread(err) {
			return err
		} else if err != nil {
			d.say("print the end of the log: %v; %s", err, line)
			return &ExitError{Code: exitNotRun}
		}
	}
	d.sayOutputGone(v, end != "")
	d.say("%s", line)
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code}
}

// leave ends a wait for job id, last seen as v, that sig interrupted: it says
// how the job stands and asks for nothing.
func (d *client) leave(v core.JobView, id sched.JobID, sig os.Signal) error {
	if now, err := d.findJob(id); err == nil {
		v = now
	}
	switch {
	case v.State.Finished():
		line, _ := jobOutcome(v)
		d.say("%s", line)
	case d.Err() != nil:
		d.say("%s", followAgain(id))
	default:
		d.say("%s", interruptedLine(v, false, false))
	}
	return &ExitError{Code: interruptCode(sig)}
}
