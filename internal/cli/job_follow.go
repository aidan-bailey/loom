package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// SIGTERM and SIGHUP, as a Bash timeout sends them) on the channel it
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

// jobFollower follows one job: it copies the job's output to out as the log
// grows and, unless quiet, says on stderr where the job stands in the queue
// and when it starts.
type jobFollower struct {
	d       *client
	id      sched.JobID
	out     io.Writer
	off     int64
	quiet   bool
	queued  bool
	started bool
	sized   bool
	overdue bool
	last    string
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
// resets the log's offset and the start report, and returns the line to
// say; "" otherwise.
func (f *jobFollower) noteAttempt(v core.JobView) string {
	if !f.attemptSeen {
		f.attempt, f.attemptSeen, f.gaveBack = v.Attempt, true, v.GaveBack
		return ""
	}
	if v.Attempt == f.attempt {
		return ""
	}
	f.attempt, f.off, f.started, f.queued, f.last, f.rung, f.lent, f.noRoom = v.Attempt, 0, false, true, "", "", false, false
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

// noJobError is the error of a follower whose job the daemon does not hold.
type noJobError struct{ id sched.JobID }

func (e *noJobError) Error() string { return fmt.Sprintf("there is no job %d", e.id) }

// lostDaemonError is the error of a follower that lost the daemon: the job
// goes on without it.
type lostDaemonError struct {
	id  sched.JobID
	err error
}

func (e *lostDaemonError) Error() string {
	return fmt.Sprintf("job %d continues (loom job wait %d follows it again): lost the loom daemon: %v", e.id, e.id, e.err)
}

func (e *lostDaemonError) Unwrap() error { return e.err }

// run follows the job until it has ended (its last view, with the log copied
// whole) or the command's context ends (that context's error, with the last
// view). A job the daemon does not hold is a *noJobError, and a lost daemon a
// *lostDaemonError: the job goes on without it.
func (f *jobFollower) run() (core.JobView, error) {
	tick := time.NewTicker(logPoll)
	defer tick.Stop()
	for {
		f.d.events()
		v, ok := jobOf(f.d.Queue(), f.id)
		if !ok {
			return v, &noJobError{id: f.id}
		}
		if line := f.noteAttempt(v); line != "" && !f.quiet {
			f.d.say("%s", line)
		}
		// The view comes first, so a job seen ended has a complete log.
		if err := f.copyLog(v.LogPath); err != nil {
			return v, err
		}
		f.report(v)
		if v.State.Finished() {
			return v, nil
		}
		if err := f.d.Err(); err != nil {
			return v, &lostDaemonError{id: f.id, err: err}
		}
		if err := f.d.ctx.Err(); err != nil {
			return v, err
		}
		select {
		case <-f.d.Wakes():
		case <-tick.C:
		case <-f.d.ctx.Done():
		}
	}
}

// report writes the held line when what a held job waits on changes, the
// queue line when the job's place changes, the no-room line of a job no
// running job's end makes room for, and the start line when a job seen
// waiting starts.
func (f *jobFollower) report(v core.JobView) {
	if f.quiet {
		return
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

// copyLog copies what the log at path has gained since the last call to out.
// A log that does not exist yet (a job still queued) has gained nothing.
func (f *jobFollower) copyLog(path string) error {
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read the job's output: %w", err)
	}
	defer file.Close()
	if _, err := file.Seek(f.off, io.SeekStart); err != nil {
		return fmt.Errorf("read the job's output: %w", err)
	}
	n, err := io.Copy(f.out, file)
	f.off += n
	if err != nil {
		return fmt.Errorf("copy the job's output: %w", err)
	}
	return nil
}

// follow follows job id to its end, with its output on out, then writes the
// outcome and returns the exit code it asks for (an *ExitError, or nil for
// exit 0). A job the daemon does not know, a lost daemon or an output.log
// that can't be read ends the command with exitNotRun and a line on stderr
// that says which: with how to follow the job again while it may still run
// (lostDaemon, mayStillRun), and with how it ended once it was seen ended.
// An interrupt (signalled names it) leaves the job running and ends the
// command (interrupted). queuedHere is true for a job this command queued,
// so its start is reported even when it never waited.
func (d *client) follow(out io.Writer, id sched.JobID, signalled func() os.Signal, queuedHere bool) error {
	f := &jobFollower{d: d, id: id, out: out, queued: queuedHere}
	v, err := f.run()
	var (
		noJob *noJobError
		lost  *lostDaemonError
	)
	switch {
	case errors.As(err, &noJob):
		d.say("%v", noJob)
		return &ExitError{Code: exitNotRun}
	case errors.As(err, &lost):
		return d.lostDaemon(id)
	case err == nil:
		line, code := jobOutcome(v)
		d.say("%s", line)
		if code == 0 {
			return nil
		}
		return &ExitError{Code: code}
	case errors.Is(err, context.Canceled):
		return d.interrupted(id, signalled())
	}
	// What is left is a log that can't be read (copyLog's errors). The view
	// was read before the log, so a job it shows ended is not running: the
	// line says how it ended. The exit is exitNotRun all the same, since its
	// output was not passed on.
	if v.State.Finished() {
		line, _ := jobOutcome(v)
		d.say("%v; %s", err, line)
		return &ExitError{Code: exitNotRun}
	}
	return d.mayStillRun(id, err.Error())
}

// lostDaemon ends a command that lost the daemon while job id was submitted:
// it says so on stderr, with how to follow the job again, and exits with
// exitNotRun. The job goes on without the daemon.
func (d *client) lostDaemon(id sched.JobID) error {
	return d.mayStillRun(id, "lost the daemon")
}

// mayStillRun ends a follower that can't go on though job id was submitted:
// it says why (the line's start) and how to follow the job again, and exits
// with exitNotRun, since it saw no exit of the job's own. The job goes on.
func (d *client) mayStillRun(id sched.JobID, why string) error {
	d.say("%s; job %d may still be running (loom job wait %d follows it again)", why, id, id)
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
// asked for (the follower's job was submitted without one), and the line says
// so only when the daemon took the request; otherwise it says how to follow
// the job again. The exit code is the signal's.
func (d *client) interrupted(id sched.JobID, sig os.Signal) error {
	d.events() // writes the daemon's pending notices before the outcome line
	v, _ := jobOf(d.Queue(), id)
	switch {
	case v.State.Finished():
		line, _ := jobOutcome(v)
		d.say("%s", line)
	case v.Owner != 0 && d.askForMessage(id):
		d.say("%s", continuesLine(v))
	default:
		d.say("job %d continues (loom job wait %d follows it again)", id, id)
	}
	return &ExitError{Code: interruptCode(sig)}
}

// continuesLine is what an interrupted follower says of a job that keeps
// running and will send a message: to the subagent that submitted it when it
// has one.
func continuesLine(v core.JobView) string {
	to := ""
	if v.Agent != "" {
		to = fmt.Sprintf(" to this subagent (%s)", core.ShortAgent(v.Agent))
	}
	return fmt.Sprintf("job %d continues; a message will bring its result%s (loom job wait %d follows it again)", v.ID, to, v.ID)
}

// askForMessage sends NotifyJob on a copy of the client whose context is not
// the interrupted one (client.await would give up at once), and reports
// whether the daemon took it. A refusal or no answer is written to errOut.
func (d *client) askForMessage(id sched.JobID) bool {
	n := *d
	n.ctx = context.Background()
	n.NotifyJob(id, notifyReq)
	var reply core.Reply
	got, err := n.await(notifyWait, func(events []core.Event) bool {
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

func newJobRunCmd() *cobra.Command {
	var f claimFlags
	cmd := &cobra.Command{
		Use:   "run [flags] -- CMD [ARGS…]",
		Short: "Queue a command, follow it, and exit with its exit code",
		Long: "Queues the command and follows it: its output goes to stdout, where it stands in the queue to stderr, " +
			"and the command exits with the job's exit code: the job's own; 128 plus N for a job killed by signal N; " +
			"125 for a job that was lost, could not start or was cancelled, when the follower can't go on " +
			"(it lost the daemon, the daemon does not know the job or never reported it, or the output can't be read), " +
			"and when nothing was submitted; 130, 143 or 129 when an interrupt ends the follower. " +
			"No message is sent when the job ends. An interrupt (Ctrl-C, a Bash timeout) leaves the job running: " +
			"when it belongs to a session, that session is sent a message with its result.",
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
				id, err := d.submitJob(sub)
				switch {
				case errors.Is(err, context.Canceled):
					return &ExitError{
						Code: interruptCode(signalled()),
						Msg:  "interrupted before the daemon answered: the job may still be queued (loom job list shows it)",
					}
				case err != nil:
					return submitFailure(err)
				}
				v, err := d.awaitJob(id)
				if err != nil {
					if errors.Is(err, context.Canceled) {
						return d.interrupted(id, signalled())
					}
					if d.Err() != nil {
						return d.lostDaemon(id)
					}
					return d.mayStillRun(id, fmt.Sprintf("job %d was submitted, but %v", id, err))
				}
				if err := d.refuseIgnoredLocks(sub, v); err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom: " + err.Error()}
				}
				return d.follow(c.OutOrStdout(), id, signalled, true)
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

func newJobWaitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "wait ID",
		Short: "Follow a job to its end, and exit with its exit code",
		Long: "Follows a queued, running or finished job as `run` does: its output goes to stdout, its progress to stderr, " +
			"and the exit code is the job's own; 128 plus N for a job killed by signal N; " +
			"125 for a job that was lost, could not start or was cancelled, and when the follower can't go on " +
			"(it lost the daemon, the daemon does not know the job, or the output can't be read); " +
			"130, 143 or 129 when an interrupt ends the follower, which leaves the job running.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			id, err := parseJobID(args[0])
			if err != nil {
				return err
			}
			ctx, signalled, stop := interruptible(c.Context())
			defer stop()
			c.SetContext(ctx)
			return withDaemon(c, func(d *client) error {
				return d.follow(c.OutOrStdout(), id, signalled, false)
			})
		},
	}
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
			lines := -1
			if c.Flags().Changed("tail") {
				lines = int(min(tail, 1<<31-1))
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

// logs prints job id's output (all of it with tail below 0, else the last
// tail lines) and, with follow, goes on printing until the job ends.
func (d *client) logs(out io.Writer, id sched.JobID, tail int, follow bool) error {
	v, ok := jobOf(d.Queue(), id)
	if !ok {
		return fmt.Errorf("there is no job %d", id)
	}
	off, err := tailOffsetOf(v.LogPath, tail)
	if err != nil {
		return err
	}
	f := &jobFollower{d: d, id: id, out: out, off: off, quiet: true}
	if !follow {
		return f.copyLog(v.LogPath)
	}
	_, err = f.run()
	return err
}

// tailOffsetOf is where the last n lines of the file at path begin (see
// tailOffset); a log that does not exist yet begins at 0.
func tailOffsetOf(path string, n int) (int64, error) {
	if n < 0 || path == "" {
		return 0, nil
	}
	file, err := os.Open(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the job's output: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, fmt.Errorf("read the job's output: %w", err)
	}
	return tailOffset(file, info.Size(), n)
}

// tailOffset is the offset in r (size bytes long) where its last n lines
// begin: 0 when it has no more than n lines, or when n is negative (all of
// it); size when n is 0. A final newline ends the last line rather than
// starting another. It reads backwards in blocks, so a large log costs only
// its tail.
func tailOffset(r io.ReaderAt, size int64, n int) (int64, error) {
	if n < 0 {
		return 0, nil
	}
	if n == 0 {
		return size, nil
	}
	end := size
	if size > 0 {
		last := make([]byte, 1)
		if _, err := r.ReadAt(last, size-1); err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("read the job's output: %w", err)
		}
		if last[0] == '\n' {
			end--
		}
	}
	buf := make([]byte, 32<<10)
	seen := 0
	for end > 0 {
		step := min(int64(len(buf)), end)
		start := end - step
		if _, err := r.ReadAt(buf[:step], start); err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("read the job's output: %w", err)
		}
		for i := step - 1; i >= 0; i-- {
			if buf[i] != '\n' {
				continue
			}
			seen++
			if seen == n {
				return start + i + 1, nil
			}
		}
		end = start
	}
	return 0, nil
}
