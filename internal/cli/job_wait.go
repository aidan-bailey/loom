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
	"github.com/aidan-bailey/loom/core/rpc"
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

// waitFlags are the flags of `loom job wait`. They are text, so that a value that
// is no number is refused with this command's code rather than cobra's.
type waitFlags struct {
	secs string
	tail string
}

// add registers the flags on c.
func (f *waitFlags) add(c *cobra.Command) {
	c.Flags().StringVar(&f.secs, "for", "", "Wait at most `S` seconds, 1–3600, then exit with 75 if the job hasn't ended")
	c.Flags().StringVar(&f.tail, "tail", strconv.Itoa(defaultTail), "With --for, the last `N` lines of the log to print, 0–200, within its last 4,000 bytes (loom job logs prints more)")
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
	tail, tailErr := strconv.Atoi(f.tail)
	switch {
	case bounded && (err != nil || secs < 1 || secs > maxWaitFor):
		return refuse("--for is %q: it must be whole seconds from 1 to %d", f.secs, maxWaitFor)
	case tailErr != nil || tail < 0 || tail > maxTail:
		return refuse("--tail is %s: it must be 0–%d", f.tail, maxTail)
	case !bounded && c.Flags().Changed("tail"):
		return refuse("--tail goes with --for: loom job logs %s --tail %d prints the end of a log", id, tail)
	case !bounded:
		return nil, nil
	}
	return &boundedWait{secs: secs, deadline: began.Add(time.Duration(secs) * time.Second), tail: tail}, nil
}

// again is the command that waits on.
func (w boundedWait) again() string { return fmt.Sprintf("loom job wait %d --for %d", w.id, w.secs) }

// away is the line of a wait whose bound came with no daemon to ask.
func (w boundedWait) away() string {
	return fmt.Sprintf("job %d may still be running: the loom daemon is away. Go on with %s", w.id, w.again())
}

// run is `loom job wait --for`. It joins the daemon as every command does, but
// no longer than w allows, or than an interrupt does (c's context): a join that
// goes on is left behind, and the job stands as with a daemon lost since.
func (w boundedWait) run(c *cobra.Command, signalled func() os.Signal) error {
	ctx, cancel := context.WithDeadline(c.Context(), w.deadline)
	defer cancel()
	err := withClient(c, func() (*rpc.Client, error) { return connectWithin(ctx, Join) }, func(d *client) error {
		return d.waitFor(c.OutOrStdout(), w, signalled)
	})
	var join *joinError
	switch ended := ctx.Err(); { // nil, which no failed join is, while the wait may go on
	case !errors.As(err, &join):
		return err
	case !errors.Is(err, ended): // the join's own failure
		return notFollowed(w.id, join, w.again())
	case errors.Is(ended, context.Canceled):
		sayOnStderr(c)(followAgain(w.id))
		return &ExitError{Code: interruptCode(signalled())}
	}
	sayOnStderr(c)(w.away())
	return &ExitError{Code: exitStillRunning}
}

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
		case errors.As(err, &noJob):
			d.say("%v", noJob)
			return &ExitError{Code: exitNotRun}
		case errors.As(err, &lost):
			lost.again = w.again()
			d.say("%v", lost)
			return &ExitError{Code: exitNotRun}
		case !errors.Is(err, context.DeadlineExceeded):
			return d.leave(v, w.id, signalled())
		case d.Err() != nil:
			d.say("%s", w.away())
		default:
			d.say("job %d hasn't ended after %d s: %s. Go on with %s", w.id, w.secs, unended(d.Queue(), v), w.again())
		}
		return &ExitError{Code: exitStillRunning}
	})
}

// unended is how q's queue stands for job v at the bound: standing, but for a
// queued job with no room (JobView.NoRoom) why it has none and what to do about
// it. Its place in line says nothing of when it starts, and a submitter that
// takes no messages isn't told by one.
func unended(q core.QueueView, v core.JobView) string {
	if v.State == sched.Queued && v.NoRoom {
		return "it " + sched.NoRoomAdvice(v.ID, v.Claim, v.Waiting)
	}
	return standing(q, v)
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
