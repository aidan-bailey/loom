package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
)

// logPoll is how often a follower reads output.log for new output.
var logPoll = 200 * time.Millisecond

// notifyReq names the interrupted follower's NotifyJob request, apart from
// the SubmitJob request (sessionReq) the same command made before it.
const notifyReq core.ReqID = 2

// notifyWait bounds an interrupted follower's wait for the daemon to answer
// its request for a message.
var notifyWait = 2 * time.Second

// notifySignals delivers the signals that interrupt a follower (SIGINT,
// SIGTERM and SIGHUP, as a stopped call sends them) on the channel it
// returns, until the stop function it returns is called. It registers with
// signal.Notify and releases with signal.Stop, never signal.Ignore: an
// ignored signal would survive into a process started later. Tests replace
// it with a channel of their own.
var notifySignals = func() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	return ch, func() { signal.Stop(ch) }
}

// interruptible returns a context that the first interrupt cancels, the
// function that names that signal, and the stop that releases the handler.
// The context ends the follower's waits (client.ctx); the daemon's work is
// never touched by it.
func interruptible(parent context.Context) (ctx context.Context, signalled func() os.Signal, stop func()) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	sigs, release := notifySignals()
	var (
		mu  sync.Mutex
		got os.Signal
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case s := <-sigs:
			mu.Lock()
			got = s
			mu.Unlock()
			cancel()
		case <-ctx.Done():
		}
	}()
	signalled = func() os.Signal {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
	stop = func() {
		release()
		cancel()
		<-done
	}
	return ctx, signalled, stop
}

// interruptCode is the exit code of a command ended by sig, as a shell
// reports it: 128 plus the signal's number (130 for SIGINT, 143 for SIGTERM,
// 129 for SIGHUP). An interrupt no signal brought counts as SIGINT.
func interruptCode(sig os.Signal) int {
	if s, ok := sig.(syscall.Signal); ok {
		return 128 + int(s)
	}
	return 128 + int(syscall.SIGINT)
}

// jobOutcome is the line a follower writes when job v has ended, and the
// exit code that follows (spec §6.3): the job's own exit code, 128 plus the
// signal that killed it, or exitNotRun for a job that was lost, could not
// start or was cancelled.
func jobOutcome(v core.JobView) (line string, code int) {
	took := rounded(v.Ended.Sub(v.Started))
	switch v.State {
	case sched.Done:
		return fmt.Sprintf("job %d done in %s (exit 0)", v.ID, took), 0
	case sched.Cancelled:
		return strings.TrimSpace(fmt.Sprintf("job %d was cancelled %s", v.ID, v.CancelReason)), exitNotRun
	case sched.Lost:
		return fmt.Sprintf("job %d was lost: %s", v.ID, v.Failure), exitNotRun
	case sched.Failed:
		sig, exit, ran := ranAs(v)
		switch {
		case ran && sig != "" && v.Failure != "":
			// Killed for memory: the reason is loom's or the kernel's.
			return fmt.Sprintf("job %d was killed by %s after %s (%s)", v.ID, sig, took, v.Failure), signalExit(sig)
		case ran && sig != "":
			return fmt.Sprintf("job %d was killed by %s after %s", v.ID, sig, took), signalExit(sig)
		case ran:
			return fmt.Sprintf("job %d failed in %s (exit %d)", v.ID, took, exit), exit
		}
		return fmt.Sprintf("job %d could not start: %s", v.ID, startFailure(v)), exitNotRun
	}
	return fmt.Sprintf("job %d is %s", v.ID, v.State), 1
}

// startFailure is why a job that never ran failed: the daemon's reason, else
// the exec error the runner recorded.
func startFailure(v core.JobView) string {
	switch {
	case v.Failure != "":
		return v.Failure
	case v.Exit != nil && v.Exit.Error != "":
		return v.Exit.Error
	}
	return "no reason was recorded"
}

// say writes one of a command's progress lines to stderr.
func (d *client) say(format string, a ...any) {
	fmt.Fprintf(d.errOut, "loom: "+format+"\n", a...)
}

// jobFollower follows one job: it copies the job's log as it grows and,
// unless quiet, says on stderr where the job stands in the queue and when it
// starts. It lives as long as its command: a daemon lost and reached again
// (runAcrossOutages) changes only d's client.
type jobFollower struct {
	d  *client
	id sched.JobID
	// log is the job's output, with the place reached in it.
	log   jobOutput
	quiet bool
	// silent says that no output is copied and no outage said either
	// (`wait --for`, which prints what it has to say at its end).
	silent bool
	// sub is the submission of `run`, until the first view of its job has
	// come and shown its locks (firstView); nil for a job the command did not
	// submit.
	sub *sched.Submit
	// chain says that the lines of the jobs `run`'s job came after
	// (core.ChainLines) are still to be said: a followed job sends no message
	// that could name them, and one of them that asked for a message has its
	// own. False for a job the command did not submit.
	chain bool
	// rejoined says that the daemon was lost and reached again.
	rejoined bool
	queued   bool
	started  bool
	sized    bool
	overdue  bool
	last     string
	// The attempt it follows (cgroup spec §8.4) and the rung it last saw.
	attempt     int
	attemptSeen bool
	rung        sched.Rung
	// A borrower's (memory borrowing spec §8): whether it was lent when last
	// seen, and its give-back requeues.
	lent     bool
	gaveBack int
	// Whether this attempt's no-room line was said (noteNoRoom).
	noRoom bool
}

// noteAttempt notices a requeue: a view of a later attempt than the last
// resets the start report, and returns the line to say; "" otherwise.
func (f *jobFollower) noteAttempt(v core.JobView) string {
	if !f.attemptSeen {
		f.attempt, f.attemptSeen, f.gaveBack = v.Attempt, true, v.GaveBack
		return ""
	}
	if v.Attempt == f.attempt {
		return ""
	}
	f.attempt, f.started, f.queued, f.last, f.rung, f.lent, f.noRoom = v.Attempt, false, true, "", "", false, false
	if v.GaveBack > f.gaveBack {
		f.gaveBack = v.GaveBack
		return fmt.Sprintf("job %d restarted to lend memory back; following its next attempt", v.ID)
	}
	return fmt.Sprintf("job %d requeued: %s; following its next attempt", v.ID, v.LastRequeue)
}

// noteLent is the line for a borrower lent or resumed (memory borrowing
// spec §8), "" for none.
func (f *jobFollower) noteLent(v core.JobView) string {
	lent := !v.LentAt.IsZero()
	if v.State != sched.Running || lent == f.lent {
		return ""
	}
	f.lent = lent
	if lent {
		return fmt.Sprintf("job %d lent its memory back: paused", v.ID)
	}
	return fmt.Sprintf("job %d resumed", v.ID)
}

// noteRung is the line for a running job's rung change, "" for none.
func (f *jobFollower) noteRung(v core.JobView) string {
	if v.State != sched.Running || v.Rung == f.rung {
		return ""
	}
	prev := f.rung
	f.rung = v.Rung
	switch {
	case v.Rung == sched.RungSqueezed && prev == "":
		return fmt.Sprintf("job %d squeezed: memory is short", v.ID)
	case v.Rung == sched.RungPaused:
		return fmt.Sprintf("job %d paused: memory is short", v.ID)
	case v.Rung == "":
		return fmt.Sprintf("job %d resumed", v.ID)
	}
	return ""
}

// noteNoRoom is the line for a queued job no running job's end makes room
// for (JobView.NoRoom), said once an attempt; "" otherwise.
func (f *jobFollower) noteNoRoom(v core.JobView) string {
	if v.State != sched.Queued || !v.NoRoom || f.noRoom {
		return ""
	}
	f.noRoom = true
	return fmt.Sprintf("job %d %s", v.ID, sched.NoRoomAdvice(v.ID, v.Claim, v.Waiting))
}

// placeLine is the line for a queued job's place in line, "" while it is the
// one last said, and for a job with no room (JobView.NoRoom), whose place
// says nothing of when it starts: its place is said again once it has room.
func (f *jobFollower) placeLine(v core.JobView, q core.QueueView) string {
	if v.NoRoom {
		f.last = ""
		return ""
	}
	n, running := queuePlace(q, v.ID)
	line := fmt.Sprintf("job %d queued (%s in line, %d running)", v.ID, ordinal(n), running)
	if line == f.last {
		return ""
	}
	f.last = line
	return line
}

// firstView waits for the first view of the job `run` submitted, and refuses
// a daemon that ignored its locks (refuseIgnoredLocks, as an *ExitError). The
// Reply to a submission can come before the view, but a daemon reached again
// has already sent all its jobs.
func (f *jobFollower) firstView() error {
	if !f.rejoined {
		if _, err := f.d.awaitJob(f.id); err != nil && f.d.Err() == nil {
			return fmt.Errorf("job %d was submitted, but %w", f.id, err)
		}
	}
	v, ok := jobOf(f.d.Queue(), f.id)
	if !ok || f.d.Err() != nil {
		return nil // run says why; the next connection's view is checked
	}
	sub := *f.sub
	f.sub = nil
	if err := f.d.refuseIgnoredLocks(sub, v); err != nil {
		return &ExitError{Code: exitNotRun, Msg: "loom: " + err.Error()}
	}
	return nil
}

// run follows the job on one connection until it has ended (its last view,
// with the log copied whole) or the command's context ends (that context's
// error, with the last view). A job that has left the list ends with the
// result kept of it (findJob), and one with none is a *noJobError. A lost
// daemon is a *lostDaemonError: the job goes on without it.
func (f *jobFollower) run() (core.JobView, error) {
	if f.sub != nil {
		if err := f.firstView(); err != nil {
			return core.JobView{}, err
		}
	}
	tick := time.NewTicker(logPoll)
	defer tick.Stop()
	for {
		f.d.events()
		v, missing := f.d.findJob(f.id)
		if missing != nil {
			if err := f.d.Err(); err != nil {
				return v, &lostDaemonError{id: f.id, err: err}
			}
			return v, missing
		}
		// An interrupt is answered before more output goes out: a closed pipe
		// would end the command first. A job seen ended has its own end.
		if err := f.d.ctx.Err(); err != nil && !v.State.Finished() {
			return v, err
		}
		f.log.until = f.d.ctx
		if v.State.Finished() && !f.quiet { // logs has no outcome that would stand
			f.log.until = nil // its output goes out whole
		}
		if line := f.noteAttempt(v); line != "" {
			if err := f.log.nextAttempt(); err != nil {
				return v, err
			}
			if !f.quiet {
				f.d.say("%s", line)
			}
		}
		// The view comes first, so a job seen ended has a complete log.
		if !f.silent {
			if err := f.log.copy(v.LogPath); err != nil {
				return v, err
			}
		}
		f.report(v)
		if v.State.Finished() {
			return v, nil
		}
		if err := f.d.Err(); err != nil {
			return v, &lostDaemonError{id: f.id, err: err}
		}
		select {
		case <-f.d.Wakes():
		case <-tick.C:
		case <-f.d.ctx.Done():
		}
	}
}

// report writes the chain's lines at the first view of `run`'s job that shows
// it released or ended (chain), the held line when what a held job waits on
// changes, the queue line when the job's place changes, the no-room line of a
// job no running job's end makes room for, and the start line when a job seen
// waiting starts.
func (f *jobFollower) report(v core.JobView) {
	if f.quiet {
		return
	}
	if f.chain && v.State != sched.Held {
		f.chain = false
		for _, line := range core.ChainLines(v, f.d.lookedUp) {
			f.d.say("%s", line)
		}
	}
	switch v.State {
	case sched.Queued:
		f.queued = true
		if line := f.noteNoRoom(v); line != "" {
			f.d.say("%s", line)
		}
		if line := f.placeLine(v, f.d.Queue()); line != "" {
			f.d.say("%s", line)
		}
	case sched.Held:
		f.queued = true // its start is reported
		if line := fmt.Sprintf("job %d held: runs %s", v.ID, v.Waiting); line != f.last {
			f.d.say("%s", line)
			f.last = line
		}
	case sched.Running:
		if f.queued && !f.started {
			f.d.say("%s", startedLine(v))
		}
		f.started = true
		if line := f.noteRung(v); line != "" {
			f.d.say("%s", line)
		}
		if line := f.noteLent(v); line != "" {
			f.d.say("%s", line)
		}
		if ran := time.Since(v.Started); !f.overdue && v.OverdueAfter > 0 && ran > v.OverdueAfter {
			f.overdue = true
			f.d.say("job %d is overdue: %s so far, usually %s", v.ID, sched.RoughDuration(ran), sched.RoughDuration(v.Usual))
		}
	}
	if !f.sized && v.Sizing == "" && !v.State.Finished() {
		f.sized = true
		if line := sizingLine(v); line != "" {
			f.d.say("%s", line)
		}
	}
}

// follow follows job id to its end, with its output on out, then writes the
// outcome and returns the exit code it asks for (an *ExitError, or nil for
// exit 0). A daemon lost on the way is waited for (runAcrossOutages). A job
// of which there is nothing to read (findJob), a daemon that stays away or an
// output.log that can't be read ends the command with exitNotRun and a line on
// stderr that says which: with how to follow the job again while it may still
// run (mayStillRun), and with how it ended once it was seen ended. An interrupt
// (signalled names it) leaves the job running and ends the command
// (interrupted). sub is the submission of a job this command queued, so its
// start is reported even when it never waited; nil for any other. A reader that
// has gone ends it silently (withReaders).
func (d *client) follow(out io.Writer, id sched.JobID, signalled func() os.Signal, sub *sched.Submit) error {
	return d.withReaders(out, func(out io.Writer) error { return d.followRead(out, id, signalled, sub) })
}

// followRead is follow while somebody reads the command's output.
func (d *client) followRead(out io.Writer, id sched.JobID, signalled func() os.Signal, sub *sched.Submit) error {
	f := &jobFollower{d: d, id: id, log: jobOutput{out: out}, sub: sub, queued: sub != nil, chain: sub != nil}
	defer f.log.close()
	v, err := f.runAcrossOutages()
	if d.unread(err) {
		return err
	}
	var (
		noJob *noJobError
		lost  *lostDaemonError
		exit  *ExitError
	)
	switch {
	case errors.As(err, &exit): // refuseIgnoredLocks
		return exit
	case errors.As(err, &noJob):
		d.say("%v", noJob)
		return &ExitError{Code: exitNotRun}
	case errors.As(err, &lost):
		d.say("%v", lost)
		return &ExitError{Code: exitNotRun}
	case err == nil:
		d.sayOutputGone(v, f.log.opened())
		line, code := jobOutcome(v)
		d.say("%s", line)
		if code == 0 {
			return nil
		}
		return &ExitError{Code: code}
	case errors.Is(err, context.Canceled):
		return d.interrupted(id, signalled(), sub)
	}
	// What is left is a job the daemon never reported (firstView) or a log
	// that can't be read (jobOutput's errors). The view was read before the
	// log, so a job it shows ended is not running: the line says how it ended.
	// The exit is exitNotRun all the same, since its output was not passed on.
	if v.State.Finished() {
		line, _ := jobOutcome(v)
		d.say("%v; %s", err, line)
		return &ExitError{Code: exitNotRun}
	}
	return d.mayStillRun(id, err.Error())
}

// mayStillRun ends a follower that can't go on though job id was submitted:
// it says why (the line's start) and how to follow the job again, and exits
// with exitNotRun, since it saw no exit of the job's own. The job goes on.
func (d *client) mayStillRun(id sched.JobID, why string) error {
	d.say("%s; %s", why, followAgain(id))
	return &ExitError{Code: exitNotRun}
}

// notSubmitted ends `run` with exitNotRun when it failed before the job
// existed: it says on stderr that nothing was submitted, and why. `submit`
// keeps exit 1 for the same failures.
func notSubmitted(err error) error {
	return &ExitError{Code: exitNotRun, Msg: "loom: nothing was submitted: " + err.Error()}
}

// submitFailure is run's error for a submit that failed: nothing was
// submitted when the daemon refused it or was gone before it went out, but
// a daemon lost after it went out may have queued the job (lostAfterSend),
// and a caller told otherwise would run the build twice.
func submitFailure(err error) error {
	var lost *lostAfterSend
	if errors.As(err, &lost) {
		return &ExitError{Code: exitNotRun, Msg: "loom: the daemon was lost before it answered, so the job may be queued (loom job list shows it): " + lost.Error()}
	}
	return notSubmitted(err)
}

// interrupted ends a follower that sig interrupted. The job is never
// cancelled by it. A job that has an owner and has not ended gets a message
// asked for (the follower's job was submitted without one), and so does a job
// `run` submitted from a session but has no view of yet. None is asked for
// inside a flow (inFlow), nor for a job whose submitter takes none. The daemon
// can take notifyWait to answer, so the job's state is read again after it, and
// interruptedLine says how the job stands then. With the daemon away there is
// nobody to ask. sub is follow's. The exit code is the signal's.
func (d *client) interrupted(id sched.JobID, sig os.Signal, sub *sched.Submit) error {
	exit := &ExitError{Code: interruptCode(sig)}
	v := d.latest(core.JobView{ID: id})
	if !v.State.Finished() && d.Err() != nil {
		d.say("job %d may still be running; no message was asked for: the loom daemon is away (loom job wait %d follows it again)", id, id)
		return exit
	}
	unseen := v.State == ""
	owned := v.Owner != 0 || (unseen && sub != nil && sub.Launch != "")
	wakes := !inFlow() && v.Notice != sched.NoticeUnwanted
	asked := owned && wakes && !v.State.Finished() && d.askForMessage(id)
	v = d.latest(v)
	switch {
	case v.State.Finished():
		line, _ := jobOutcome(v)
		d.say("%s", line)
	case !asked && d.Err() != nil: // lost since: how the job stands isn't known
		d.say("%s", followAgain(id))
	default:
		d.say("%s", interruptedLine(v, asked, sub != nil))
	}
	return exit
}

// latest is the latest there is of the job v shows (findJob: it may have ended
// and left the list since), or v when there is nothing of it.
func (d *client) latest(v core.JobView) core.JobView {
	d.events()
	if now, err := d.findJob(v.ID); err == nil {
		return now
	}
	return v
}

// interruptedLine is the last line of an interrupted follower whose job goes
// on: how the job stands (one not seen yet reads as running), who is sent its
// result when a message was asked for, and what can be done with it. run says
// that the command submitted the job itself. `wait` can follow another
// session's job, so it neither names the cancel nor says that the message
// comes to its reader.
func interruptedLine(v core.JobView, asked, run bool) string {
	stands, waits := "continues", true
	switch {
	case v.State == sched.Held:
		stands = "is still held"
	case v.State == sched.Queued && v.Attempt > 0:
		stands = "is queued again"
	case v.State == sched.Queued:
		stands = "is still queued"
	default:
		waits = false
	}
	message := ""
	if asked {
		message = "; a message will bring its result"
		switch {
		case !run && v.Agent != "":
			message += fmt.Sprintf(" to the subagent that submitted it (%s)", core.ShortAgent(v.Agent))
		case !run:
			message += " to the main conversation of the session that submitted it"
		case v.Agent != "":
			message += fmt.Sprintf(" to this subagent (%s)", core.ShortAgent(v.Agent))
		}
	}
	cancel := ""
	if run && waits {
		cancel = fmt.Sprintf(", loom job cancel %d cancels it", v.ID)
	}
	return fmt.Sprintf("job %d %s%s (loom job wait %d follows it again%s)", v.ID, stands, message, v.ID, cancel)
}

// askForMessage sends NotifyJob on a copy of the client whose context is not
// the interrupted one (client.await would give up at once), and reports
// whether the daemon took it. A refusal or no answer is written to errOut.
// notifyWait bounds all of it: the request waits for the daemon's answer with
// no timeout of its own, so it is left behind when none comes.
func (d *client) askForMessage(id sched.JobID) bool {
	n := *d
	n.ctx = context.Background()
	deadline := time.Now().Add(notifyWait)
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		n.NotifyJob(id, notifyReq)
	}()
	select {
	case <-sent:
	case <-time.After(notifyWait):
		d.say("no message was asked for: the daemon did not answer")
		return false
	}
	var reply core.Reply
	left := max(time.Until(deadline), time.Millisecond) // await takes 0 for no bound
	got, err := n.await(left, func(events []core.Event) bool {
		for _, ev := range events {
			if r, ok := ev.(core.Reply); ok && r.Req == notifyReq {
				reply = r
				return true
			}
		}
		return false
	})
	switch {
	case err != nil:
		d.say("no message was asked for: %v", err)
		return false
	case !got:
		d.say("no message was asked for: the daemon did not answer")
		return false
	case reply.Err != nil:
		d.say("no message was asked for: %v", reply.Err)
		return false
	}
	return true
}

// followerEnds is what the help of `run` and `wait` says of a follower's end,
// for a reader who never sees the follower's last line: an agent that stops
// its background task.
const followerEnds = "An interrupt (Ctrl-C) or stopping its background task ends the follower, never the job: " +
	"loom job wait N follows it again, loom job cancel N cancels it. " +
	"A restart of the loom daemon ends neither: the follower waits for the daemon and carries on. " +
	"A Bash timeout can move the command to the background, where it goes on."

func newJobRunCmd() *cobra.Command {
	var f claimFlags
	cmd := &cobra.Command{
		Use:   "run [flags] -- CMD [ARGS…]",
		Short: "Queue a command, follow it, and exit with its exit code",
		Long: "Queues the command and follows it: its output goes to stdout, where it stands in the queue to stderr, " +
			"and the command exits with the job's exit code: the job's own; 128 plus N for a job killed by signal N; " +
			"125 for a job that was lost, could not start or was cancelled, when the follower can't go on " +
			"(the daemon stayed away for 10 minutes, does not know the job or never reported it, or the output can't be read), " +
			"and when nothing was submitted; 130, 143 or 129 when an interrupt ends the follower.\n\n" + followerEnds + " " +
			"No message is sent when a followed job ends. An interrupted follower asks for one when the job belongs to a session, " +
			"except inside a flow run or when the agent that submitted it takes none.",
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return notSubmitted(err)
			}
			sub, err := f.submission(c, args, false, defaultTail)
			if err != nil {
				return notSubmitted(err)
			}
			ctx, signalled, stop := interruptible(c.Context())
			defer stop()
			c.SetContext(ctx)
			err = withDaemon(c, func(d *client) error {
				id, _, err := d.submitJob(sub)
				switch {
				case errors.Is(err, context.Canceled):
					return &ExitError{
						Code: interruptCode(signalled()),
						Msg:  "interrupted before the daemon answered: the job may still be queued (loom job list shows it)",
					}
				case err != nil:
					return submitFailure(err)
				}
				return d.follow(c.OutOrStdout(), id, signalled, &sub)
			})
			// A join that failed sent nothing.
			var join *joinError
			if errors.As(err, &join) {
				return notSubmitted(err)
			}
			return err
		},
	}
	f.add(cmd)
	return cmd
}

// notFollowed ends a `wait` of job id that could not join the daemon, with
// again as the command that tries again. Exit 1 would read as the job's own.
func notFollowed(id sched.JobID, join *joinError, again string) error {
	return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom: job %d was not followed: %v; %s tries again", id, join, again)}
}

func newJobWaitCmd() *cobra.Command {
	var f waitFlags
	cmd := &cobra.Command{
		Use:   "wait ID",
		Short: "Follow a job to its end, and exit with its exit code",
		Long: "Follows a queued, running or finished job as `run` does: its output goes to stdout, its progress to stderr, " +
			"and the exit code is the job's own; 128 plus N for a job killed by signal N; " +
			"125 for a job that was lost, could not start or was cancelled, and when the follower can't go on " +
			"(the daemon stayed away for 10 minutes or does not know the job, or the output can't be read); " +
			"130, 143 or 129 when an interrupt ends the follower.\n\n" + followerEnds + " " +
			"An interrupted follower asks for a message with the result, which goes to the agent that submitted the job, " +
			"or to its session's main conversation when loom couldn't tell which; it asks for none inside a flow run, or when that agent takes none.\n\n" +
			"With --for S it waits at most S seconds from its start, prints nothing meanwhile, and asks for no message. " +
			"Of a job that has ended by then it prints the end of its log (--tail lines of it) and the log's path, and exits with the job's code, " +
			"or as above for a job that has none, also when the log can't be read, which it prints instead. " +
			"Otherwise it says on stderr where the job stands, or that the daemon is away, and exits with 75: run it again. " +
			"--for 170 with Bash's timeout at 180000 fits a subagent's call, which Claude Code moves to the background after 3 minutes.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			began := time.Now()
			if err := beginJob(c); err != nil {
				return err
			}
			bounded, err := f.bound(c, args[0], began)
			if err != nil {
				return err
			}
			id, err := parseJobID(args[0])
			if err != nil {
				return err
			}
			ctx, signalled, stop := interruptible(c.Context())
			defer stop()
			c.SetContext(ctx)
			if bounded != nil {
				bounded.id = id
				return bounded.run(c, signalled)
			}
			err = withDaemon(c, func(d *client) error {
				return d.follow(c.OutOrStdout(), id, signalled, nil)
			})
			var join *joinError
			if errors.As(err, &join) {
				return notFollowed(id, join, waitCommand(id))
			}
			return err
		},
	}
	f.add(cmd)
	return cmd
}

func newJobLogsCmd() *cobra.Command {
	var (
		tail   uint
		follow bool
	)
	cmd := &cobra.Command{
		Use:   "logs ID",
		Short: "Print a job's output",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			id, err := parseJobID(args[0])
			if err != nil {
				return err
			}
			var lines *int
			if c.Flags().Changed("tail") {
				n := int(min(tail, 1<<31-1))
				lines = &n
			}
			ctx, signalled, stop := interruptible(c.Context())
			defer stop()
			c.SetContext(ctx)
			return withDaemon(c, func(d *client) error {
				err := d.logs(c.OutOrStdout(), id, lines, follow)
				if errors.Is(err, context.Canceled) {
					return &ExitError{Code: interruptCode(signalled())}
				}
				return err
			})
		},
	}
	cmd.Flags().UintVar(&tail, "tail", 0, "Print only the last N lines")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Keep printing until the job ends")
	return cmd
}

// logs prints job id's output (the last tail lines of it, or all with nil)
// and, with follow, goes on printing until the job ends, over a lost daemon
// too (runAcrossOutages). Output that is gone is said on stderr.
func (d *client) logs(out io.Writer, id sched.JobID, tail *int, follow bool) error {
	f := &jobFollower{d: d, id: id, log: jobOutput{out: out, tail: tail, until: d.ctx}, quiet: true}
	defer f.log.close()
	var (
		v   core.JobView
		err error
	)
	if follow {
		v, err = f.runAcrossOutages()
	} else if v, err = d.findJob(id); err == nil {
		err = f.log.copy(v.LogPath)
	}
	if err != nil {
		return err
	}
	d.sayOutputGone(v, f.log.opened())
	return nil
}
