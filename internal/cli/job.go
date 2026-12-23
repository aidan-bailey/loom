package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
)

// JobCmd is `loom job`: queue work (a build, a test run, a benchmark) with
// the daemon, follow it, read its output and cancel it. The daemon starts
// each job when its claim fits the host's caps and tells the submitting
// session's Claude when it ends. main attaches it.
var JobCmd = newJobCmd()

// defaultTail is how many lines of output.log a job's result message
// carries unless --tail says otherwise.
const defaultTail = 20

// descriptionLimit is how many characters of the command line a default
// description keeps.
const descriptionLimit = 60

// jobWait bounds the wait for the daemon to report a job it has just
// accepted: the Reply comes first, and the view that holds the job follows.
var jobWait = 5 * time.Second

// newJobCmd builds the `loom job` command tree, with flags of its own: each
// call is independent (tests build one per run).
func newJobCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "job",
		Short: "Queue builds, tests and benchmarks against this host's caps",
		Long: "Queue heavy work with the loom daemon, which starts each job when its claim fits what the host's caps leave " +
			"(cores, memory and I/O-heavy jobs) and keeps it running across daemon restarts.\n\n" +
			"Put the command after --. No shell is involved: a pipeline is `-- sh -c '…'`.",
	}
	cmd.AddCommand(newJobSubmitCmd(), newJobRunCmd(), newJobWaitCmd(), newJobLogsCmd(), newJobListCmd(), newJobCancelCmd(), newJobBeliefsCmd(), newJobAgentCmd())
	return cmd
}

// beginJob readies a `loom job` command's run: its errors are loom's, not
// usage mistakes, and the platform has a work queue.
func beginJob(c *cobra.Command) error {
	loomErrors(c)
	return checkPlatform(runtime.GOOS)
}

// checkPlatform refuses goos "windows", which has no scheduler, with the
// error the daemon's own refusal is too (sched.ErrUnsupported).
func checkPlatform(goos string) error {
	if goos == "windows" {
		return sched.ErrUnsupported
	}
	return nil
}

// claimFlags are the flags `submit` and `run` share: what the job is, what it
// claims, and the job it runs after.
type claimFlags struct {
	desc          string
	cpus          int
	mem           string // as typed: parseGB reads it
	io, exclusive bool
	after         int64
	noRequeue     bool
	locks         []string
	local, remote bool
	env           []string

	callerRead time.Time // when submission read the Bash command it runs in, on the wall clock
}

// add registers the flags on c.
func (f *claimFlags) add(c *cobra.Command) {
	fl := c.Flags()
	fl.StringVarP(&f.desc, "desc", "d", "", "What the job is (default: the command line, cut to 60 characters)")
	fl.IntVar(&f.cpus, "cpus", 0, "Cores to claim, at least 1 (default: the host's default claim)")
	fl.StringVar(&f.mem, "mem", "", "`GB` of memory to claim, whole and at least 1, as 4 or 4G (default: the host's default claim)")
	fl.BoolVar(&f.io, "io", false, "I/O-heavy: takes one of the host's I/O slots")
	fl.BoolVar(&f.exclusive, "exclusive", false, "Claim every cap, for a benchmark (not with --cpus, --mem or --io)")
	fl.Int64Var(&f.after, "after", 0, "Run after job N ends done: held until then, and cancelled if it ends any other way")
	fl.BoolVar(&f.noRequeue, "no-requeue", false, "Never requeue the job when memory runs short; pause it instead")
	fl.StringArrayVar(&f.locks, "lock", nil, "Hold a named lock while it runs, such as port:4300: jobs naming the same lock take turns (repeatable)")
	fl.BoolVar(&f.local, "local", false, "Run on this host even when the workspace sends its build jobs to a remote worker")
	fl.BoolVar(&f.remote, "remote", false, "Ask for a remote worker even when the workspace hasn't turned remote jobs on")
	fl.StringArrayVar(&f.env, "env", nil, "Pass the environment variable NAME from this shell to a remote worker's job: a name, never NAME=VALUE (repeatable)")
}

// claim is the claim the flags ask for. The daemon applies the default claim
// to a 0 and holds every other bound, so an explicit 0 is the one number the
// wire cannot carry: it is refused here, that of --cpus with the daemon's
// wording.
func (f *claimFlags) claim(c *cobra.Command) (sched.Claim, error) {
	if c.Flags().Changed("cpus") && f.cpus < 1 {
		return sched.Claim{}, fmt.Errorf("--cpus is %d: it must be at least 1", f.cpus)
	}
	gb := 0
	if c.Flags().Changed("mem") {
		var err error
		if gb, err = parseGB(f.mem); err != nil {
			return sched.Claim{}, err
		}
	}
	return sched.Claim{CPUs: f.cpus, MemoryGB: gb, IO: f.io, Exclusive: f.exclusive}, nil
}

// parseGB is a --mem as typed: whole GB, at least 1, in decimal, alone or with
// G, GB or GiB in any case.
func parseGB(s string) (int, error) {
	number := strings.ToLower(s)
	for _, unit := range []string{"gib", "gb", "g"} {
		if n, ok := strings.CutSuffix(number, unit); ok {
			number = n
			break
		}
	}
	gb, err := strconv.Atoi(number)
	if err != nil || gb < 1 {
		return 0, fmt.Errorf("--mem is %q: it must be whole GB, at least 1, as 4 or 4G", s)
	}
	return gb, nil
}

// submission is the job the command line asks for: args (everything after
// --) as the argv, with the shell it runs in: its working directory, its
// whole environment, the launch it belongs to ($LOOM_LAUNCH, which the daemon
// resolves to the owning session) and the Bash command of Claude's it runs in
// (bashCaller), by which the daemon tells which agent submits. A flow's job
// takes no messages (inFlow), whatever notify says. The daemon checks every
// bound.
func (f *claimFlags) submission(c *cobra.Command, args []string, notify bool, tail int) (sched.Submit, error) {
	if len(args) == 0 || c.ArgsLenAtDash() != 0 {
		return sched.Submit{}, fmt.Errorf("put the command after --, as in: loom job %s -d \"<what>\" -- <cmd> [args…]", c.Name())
	}
	claim, err := f.claim(c)
	if err != nil {
		return sched.Submit{}, err
	}
	if c.Flags().Changed("after") && f.after < 1 {
		return sched.Submit{}, fmt.Errorf("--after is %d: it must be a job ID", f.after)
	}
	if f.local && f.remote {
		return sched.Submit{}, errors.New("--local and --remote can't both be given")
	}
	placement := ""
	switch {
	case f.local:
		placement = sched.PlaceLocal
	case f.remote:
		placement = sched.PlaceRemote
	}
	cwd, err := os.Getwd()
	if err != nil {
		return sched.Submit{}, fmt.Errorf("the working directory: %w", err)
	}
	desc := f.desc
	if !c.Flags().Changed("desc") {
		desc = defaultDescription(args)
	}
	f.callerRead = time.Now().Round(0)
	return sched.Submit{
		Argv: slices.Clone(args), Cwd: cwd, Env: os.Environ(), Description: desc, Claim: claim,
		Notify: notify && !inFlow(), Tail: tail, Launch: os.Getenv(claudemod.EnvLaunch), After: sched.JobID(f.after),
		NoRequeue: f.noRequeue, Locks: slices.Clone(f.locks),
		Placement: placement, RemoteEnv: slices.Clone(f.env),
		Caller: bashCaller(), NoMessages: inFlow(),
	}, nil
}

// sentNow is sub, which submission made, with its caller's age as it is now.
// The Bash command is read before the join, while its shell surely runs, and a
// join can take longer than the daemon lets a shell's start be off. The wait is
// the wall clock's, as the host's uptime counts it: Go's monotonic clock stands
// still while the host sleeps.
func (f *claimFlags) sentNow(sub sched.Submit) sched.Submit {
	if sub.Caller != nil {
		aged := *sub.Caller
		aged.AgeMS += max(0, time.Since(f.callerRead).Milliseconds()) // a clock can be set back
		sub.Caller = &aged
	}
	return sub
}

// inFlow reports whether this process descends from a flow run's agent or
// engine: LOOM_FLOW_AGENT or LOOM_FLOW_RUN is set and not empty. No message can
// wake such a process, and one sent for its job would start a turn in the
// session's main conversation, which has no use for it.
func inFlow() bool {
	return os.Getenv(envAgentRole) != "" || os.Getenv(envFlowRun) != ""
}

// locksIgnored reports whether the daemon dropped the locks sub asked for:
// one from before locks reads no Locks field and its view of the job (v)
// carries none, so the job would run without them.
func locksIgnored(sub sched.Submit, v core.JobView) bool {
	return len(sub.Locks) > 0 && len(v.Locks) == 0
}

// refuseIgnoredLocks cancels job id when the daemon ignored its locks
// (locksIgnored), and says so: a job that should wait its turn would run
// beside the one holding its lock, and fail the way --lock exists to stop.
func (d *client) refuseIgnoredLocks(sub sched.Submit, v core.JobView) error {
	if !locksIgnored(sub, v) {
		return nil
	}
	what := "cancelled"
	if err := d.request(func(req core.ReqID) { d.CancelJob(v.ID, core.CancelFromCLI, req) }); err != nil {
		what = fmt.Sprintf("not cancelled (%v): cancel it with loom job cancel %d", err, v.ID)
	}
	return fmt.Errorf("the loom daemon is older than this loom and ignores --lock, so job %d was %s; restart the daemon on this build to use locks", v.ID, what)
}

// oneLine maps every control character (a newline, a tab, an escape) to a
// space, so a text stays on one line of a list's table.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// defaultDescription is the command line, each word shell-quoted and on one
// line, cut to descriptionLimit characters.
func defaultDescription(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = shellWord(a)
	}
	r := []rune(oneLine(strings.Join(words, " ")))
	if len(r) > descriptionLimit {
		r = r[:descriptionLimit]
	}
	return string(r)
}

// shellWord quotes s for a POSIX shell: as it is when it holds only
// characters a shell never treats specially, else in single quotes.
func shellWord(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plainWordRune(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func plainWordRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("_@%+=:,./-", r)
}

func newJobSubmitCmd() *cobra.Command {
	var (
		f        claimFlags
		tail     int
		noNotify bool
	)
	cmd := &cobra.Command{
		Use:   "submit [flags] -- CMD [ARGS…]",
		Short: "Queue a command and return at once; a message brings the result",
		Long: "Queues the command with the daemon and returns as soon as it is queued or started. When it ends, " +
			"the daemon sends the result to the agent that submitted it (unless --no-notify). The last line says whether it can, " +
			"and else how to follow the job.",
		Args: cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			sub, err := f.submission(c, args, !noNotify, tail)
			if err != nil {
				return err
			}
			return withDaemon(c, func(d *client) error {
				id, route, err := d.submitJob(f.sentNow(sub))
				var lost *lostAfterSend
				if errors.As(err, &lost) {
					return fmt.Errorf("%w; the job may be queued (loom job list shows it)", err)
				}
				if err != nil {
					return err
				}
				v, err := d.awaitJob(id)
				if errors.Is(err, errNotReported) {
					return fmt.Errorf("job %d was submitted, but %w (loom job list shows where it is)", id, err)
				}
				if err != nil {
					return fmt.Errorf("job %d was submitted, but %w", id, err)
				}
				if err := d.refuseIgnoredLocks(sub, v); err != nil {
					return err
				}
				out := c.OutOrStdout()
				d.printPlacement(out, v)
				d.printSizing(out, id)
				if line := resultRoute(sub, v, route, !noNotify); line != "" {
					fmt.Fprintln(out, line)
				}
				return nil
			})
		},
	}
	f.add(cmd)
	cmd.Flags().IntVar(&tail, "tail", defaultTail, "Lines of output the result message carries, 0–200")
	cmd.Flags().BoolVar(&noNotify, "no-notify", false, "Send no message when the job ends")
	return cmd
}

// submitJob makes the SubmitJob request and waits for its Reply: the new
// job's ID and where its result goes, or the daemon's refusal. The warning an
// unknown launch earns rides the Reply and goes to errOut.
func (d *client) submitJob(sub sched.Submit) (sched.JobID, core.JobRoute, error) {
	gone := d.Err() != nil // a daemon already lost is sent nothing
	d.SubmitJob(sub, sessionReq)
	reply, err := d.awaitReply(sessionReq)
	switch {
	case err != nil && !gone && d.Err() != nil:
		return 0, "", &lostAfterSend{err: err}
	case err != nil:
		return 0, "", err
	case reply.Err != nil:
		return 0, "", reply.Err
	}
	if reply.Notice != nil {
		fmt.Fprintf(d.errOut, "loom: %v\n", reply.Notice)
	}
	return reply.Job, reply.Route, nil
}

// lostAfterSend is submitJob's error when the daemon was lost after the
// submission went out: the daemon saves a job before it replies, so it may
// be queued, and the client can't tell.
type lostAfterSend struct{ err error }

func (e *lostAfterSend) Error() string { return e.err.Error() }
func (e *lostAfterSend) Unwrap() error { return e.err }

// errNotReported is awaitJob's error when the daemon accepted a job but its
// view never arrived.
var errNotReported = errors.New("the loom daemon did not report it")

// awaitJob waits, for up to jobWait, until the replica holds job id: the
// Reply to a submission can arrive before the view that shows the job.
func (d *client) awaitJob(id sched.JobID) (core.JobView, error) {
	var v core.JobView
	ok, err := d.await(jobWait, func([]core.Event) bool {
		var found bool
		v, found = jobOf(d.Queue(), id)
		return found
	})
	switch {
	case err != nil:
		return v, err
	case !ok:
		return v, errNotReported
	}
	return v, nil
}

// printPlacement writes the line `submit` ends with: where a queued job
// stands, what a held job runs after, how a job that has already ended
// ended, or that it started.
func (d *client) printPlacement(out io.Writer, v core.JobView) {
	switch {
	case v.State.Finished():
		fmt.Fprintf(out, "job %d %s\n", v.ID, stateText(v))
		return
	case v.State == sched.Held:
		fmt.Fprintf(out, "job %d held: runs %s\n", v.ID, v.Waiting)
		return
	case v.State != sched.Queued:
		fmt.Fprintf(out, "job %d started\n", v.ID)
		return
	}
	n, running := queuePlace(d.Queue(), v.ID)
	fmt.Fprintf(out, "job %d queued (%s in line, %d running)", v.ID, ordinal(n), running)
	if strings.HasPrefix(v.Waiting, "waits for lock ") {
		fmt.Fprintf(out, ": %s", v.Waiting)
	}
	fmt.Fprintln(out)
}

// resultRoute is the last line of `submit`: who will hear of the job, by its
// ID, so that several submissions' lines can be told apart, and how to follow
// it when nobody is sure to. An agent often keeps only that line, so all it has
// to do stands in it. route is the daemon's answer, and decides alone: the view
// can name an agent that the session's mod can't send to. A daemon from before
// routes gives "", and only then the view's agent says whose the result is. asked is false with
// --no-notify, which gets no line, and so does a launch the daemon doesn't
// serve: its warning says that no message comes.
func resultRoute(sub sched.Submit, v core.JobView, route core.JobRoute, asked bool) string {
	switch {
	case sub.Launch == "":
		return fmt.Sprintf("no session to notify: follow it with loom job wait %d", v.ID)
	case !asked:
		return ""
	case sub.NoMessages || route == core.RouteNone:
		return fmt.Sprintf("no message comes to this agent: follow job %d before you finish, with %s", v.ID, waitInTurn(v.ID))
	case v.Owner == 0:
		return ""
	case route == core.RouteNoMod:
		return fmt.Sprintf("no message can come now: this session's loom mod isn't connected; follow job %d with %s", v.ID, waitInTurn(v.ID))
	case route == core.RouteUnknown:
		return fmt.Sprintf("job %d's result comes to this session's main conversation: loom can't tell which agent submitted it, "+
			"so a subagent follows it with %s", v.ID, waitInTurn(v.ID))
	case route == core.RouteMain || v.Agent == "":
		return fmt.Sprintf("job %d's result comes to this session", v.ID)
	}
	line := fmt.Sprintf("job %d's result comes back to this subagent (%s)", v.ID, core.ShortAgent(v.Agent))
	if route == core.RouteAgent {
		line += ": stay in your turn until then, with " + waitInTurn(v.ID)
	}
	return line
}

// waitInTurn is the command that follows job id within one Bash call of a
// subagent's, which Claude Code moves to the background after 180 s.
func waitInTurn(id sched.JobID) string {
	return fmt.Sprintf("loom job wait %d --for 170", id)
}

// jobOf is job id among q's jobs.
func jobOf(q core.QueueView, id sched.JobID) (core.JobView, bool) {
	for _, j := range q.Jobs {
		if j.ID == id {
			return j, true
		}
	}
	return core.JobView{}, false
}

// queuePlace is job id's place among the queued jobs (1 for the head, 0 when
// it is not queued) and how many jobs run.
func queuePlace(q core.QueueView, id sched.JobID) (place, running int) {
	queued := 0
	for _, j := range q.Jobs {
		switch j.State {
		case sched.Running:
			running++
		case sched.Queued:
			queued++
			if j.ID == id {
				place = queued
			}
		}
	}
	return place, running
}

// ordinal is n as "1st", "2nd", "3rd", "4th", "11th", "21st"…
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

// parseJobID is a job ID typed on the command line.
func parseJobID(s string) (sched.JobID, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%q is not a job ID", s)
	}
	return sched.JobID(n), nil
}

// stateText is a job's state, with how a failed one failed.
func stateText(j core.JobView) string {
	if j.State != sched.Failed {
		return string(j.State)
	}
	sig, code, ran := ranAs(j)
	switch {
	case !ran:
		return "failed (not started)"
	case sig != "":
		return "failed (" + sig + ")"
	}
	return fmt.Sprintf("failed (exit %d)", code)
}

// ranAs says how a failed job ran: ran is false when it never did (its start
// failed, as core.JobView.StartFailed says, which the notice and the TUI use
// too), else it was killed by the signal sig (a name) or exited with code.
func ranAs(j core.JobView) (sig string, code int, ran bool) {
	e := j.Exit
	switch {
	case j.StartFailed() || e == nil:
		return "", 0, false
	case e.Signal != "":
		return e.Signal, 0, true
	case e.Code > 0:
		return "", e.Code, true
	}
	return "", 0, false
}

// rounded is d to the second, as "3m10s".
func rounded(d time.Duration) string {
	return d.Round(time.Second).String()
}

func newJobCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel ID",
		Short: "Cancel a queued or running job",
		Long: "A queued job is cancelled at once. A running job's processes get SIGTERM, and SIGKILL ten seconds later " +
			"if they are still there; the job ends as cancelled either way.\n\n" +
			"Jobs held after the cancelled one (--after) are cancelled with it. The ID can be any session's job, so cancel only your own.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			id, err := parseJobID(args[0])
			if err != nil {
				return err
			}
			return withDaemon(c, func(d *client) error {
				if err := d.request(func(req core.ReqID) { d.CancelJob(id, core.CancelFromCLI, req) }); err != nil {
					return err
				}
				fmt.Fprintf(c.OutOrStdout(), "cancel requested for job %d\n", id)
				return nil
			})
		},
	}
}

// ExitError ends a command with Code as the process's exit code. main prints
// Msg first when it has one: a follower says what happened on stderr as it
// goes, so most carry none.
type ExitError struct {
	Code int
	Msg  string
}

func (e *ExitError) Error() string { return e.Msg }

// exitNotRun is the exit code of a follower whose job was lost, could not
// start or was cancelled, or that can't go on (the daemon stayed away, did
// not know the job or never reported it, or the output could not be read),
// and of `run` when it submitted nothing: it saw no exit of the job's own.
const exitNotRun = 125
