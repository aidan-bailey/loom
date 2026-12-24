package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/gofrs/flock"
	"github.com/spf13/cobra"
)

// The helpers the two flow engines' commands share (`loom flow run` and
// `loom flow draft`): the state dirs, the engine's job, the wait and the resume,
// and how a parked question and an agent run are printed.

// runDirs is the worktree's runs, drafts, agents and gates dirs, and the conf's
// cleanup.
type runDirs struct {
	conf                        flowConf
	runs, drafts, agents, gates string
	cleanup                     func()
}

func openRunDirs() (*runDirs, error) {
	conf, cleanup, err := newFlowConf()
	if err != nil {
		return nil, err
	}
	d := &runDirs{conf: conf, cleanup: cleanup}
	for _, p := range []struct {
		dir *string
		sub string
	}{{&d.runs, "runs"}, {&d.drafts, "drafts"}, {&d.agents, "agents"}, {&d.gates, "gates"}} {
		if *p.dir, err = flowStateDir(conf, p.sub); err != nil {
			cleanup()
			return nil, err
		}
	}
	return d, nil
}

// checkPipeline refuses (exit 2, `loom flow <cmd> start: <line>`) a start
// whose --pipeline id names a record that is not the one this start belongs
// to: a bad id, no record, an unreadable or newer one, another plan's, one not
// in the state wanted, and, last, one whose Launch is empty or is not
// $LOOM_LAUNCH. It reads the record and writes nothing, makes no directory and
// moves nothing, so a refusal leaves the engine's dirs as they were. An empty
// id is no flag. The launch term guards against mistakes by the design session
// and by shells (the daemon's start after an approve runs under the record's
// launch); it is no secret: Launch is readable in the record, and a process
// that copies it into $LOOM_LAUNCH passes.
func checkPipeline(dirs *runDirs, cmd, id, plan, wanted string) error {
	if id == "" {
		return nil
	}
	refuse := func(format string, args ...any) error {
		return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s start: ", cmd) + fmt.Sprintf(format, args...)}
	}
	if !flowpipe.PlainID(id) {
		return refuse("bad pipeline id %q", id)
	}
	state, err := dirs.conf.State()
	if err != nil {
		return &ExitError{Code: exitNotRun, Msg: err.Error()}
	}
	rec, err := flowpipe.Load(flowpipe.Path(state, id))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return refuse("pipeline %s has no record", id)
	case err != nil:
		return refuse("pipeline %s: %v", id, err)
	case rec.Newer():
		return refuse("pipeline %s is from a newer loom", id)
	case rec.Plan != plan:
		return refuse("pipeline %s is for %s, not %s", id, rec.Plan, plan)
	case rec.State != wanted:
		return refuse("pipeline %s is %s, not %s; nothing was started", id, rec.State, wanted)
	case rec.Launch == "" || rec.Launch != os.Getenv(claudemod.EnvLaunch):
		return refuse("pipeline %s was not approved: --pipeline is the daemon's, run under the pipeline's launch", id)
	}
	return nil
}

// pipelineHandOff reports whether a shell's answer or resume of the engine
// state st must go to the daemon instead of queueing the engine from the
// shell: st names a pipeline (Pipeline is set) and this process is neither a
// command the daemon runs (config.EnvDaemonChild: it carries the record's
// environment already, and a hand-off from it would ask the daemon to run
// itself again) nor under the record's launch. A queued engine takes its
// shell's $LOOM_LAUNCH and flow root, so one queued from another launch would
// run the pipeline's agents under the wrong one. A record that can't be read
// proves no launch, so it hands off too.
func pipelineHandOff(dirs *runDirs, st *flowcore.Common) bool {
	if st.Pipeline == "" || os.Getenv(config.EnvDaemonChild) != "" {
		return false
	}
	state, err := dirs.conf.State()
	if err != nil {
		return true
	}
	rec, err := flowpipe.Load(flowpipe.Path(state, st.Pipeline))
	return err != nil || rec.Launch == "" || rec.Launch != os.Getenv(claudemod.EnvLaunch)
}

// handAnswer asks the daemon to answer question key of run, an engine of the
// session id's worktree, with answer, as the board does (Core.AnswerFlow), and
// waits for the Reply; tests replace it.
var handAnswer = func(d *client, id core.InstanceID, run, key, answer string) error {
	return d.request(func(req core.ReqID) { d.AnswerFlow(id, run, key, answer, req) })
}

// handResume asks the daemon to queue the lost engine of run, as the board
// does (Core.ResumeFlow), and waits for the Reply; tests replace it.
var handResume = func(d *client, id core.InstanceID, run string) error {
	return d.request(func(req core.ReqID) { d.ResumeFlow(id, run, req) })
}

// handOff finds the session whose worktree is top and sends it through send:
// the daemon then runs the command under the record's environment (launch, flow
// copy and account). The caller has released the engine dir's lock, which the
// daemon's command takes. A failure is exit 125 saying nothing was queued.
func handOff(c *cobra.Command, cmd, plan, top string, send func(d *client, id core.InstanceID) error) error {
	err := flowDaemon(c, func(d *client) error {
		t, err := findGateTarget(d, top, plan)
		if err != nil {
			return err
		}
		return send(d, t.ID)
	})
	var exit *ExitError
	if err != nil && !errors.As(err, &exit) {
		return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: the daemon was asked to act under the pipeline's launch and did not: %v", cmd, err)}
	}
	return err
}

// handOffResume is `resume` for the pipeline engine id (cmd is engineRun or
// engineDraft) whose shell is not under the pipeline's launch: the daemon
// queues the lost engine again under it (handResume). --auto is the daemon's
// own resume and runs under the record's launch, so a shell's is refused. It
// releases the engine dir's lock (unlock) first.
func handOffResume(c *cobra.Command, cmd, id, pipeline, plan, top string, auto bool, unlock func()) error {
	if auto {
		return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s resume: --auto is the daemon's, run under the launch of pipeline %s; resume without it", cmd, pipeline)}
	}
	unlock() // the daemon's command takes the lock
	if err := handOff(c, cmd, plan, top, func(d *client, sess core.InstanceID) error {
		return handResume(d, sess, id)
	}); err != nil {
		return err
	}
	fmt.Fprintf(c.OutOrStdout(), "resumed %s: the daemon queues the engine under pipeline %s's launch\n", id, pipeline)
	return nil
}

// latestState is id checked, or dir's latest run or draft (cmd is engineRun
// or engineDraft) when id is "": the state files of both kinds are
// <dir>/<id>.json.
func latestState(cmd, dir, id string) (string, error) {
	if id != "" {
		if !flowName.MatchString(id) {
			return "", &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s: bad %s %q", cmd, cmd, id)}
		}
		if _, err := os.Stat(runStatePath(dir, id)); err != nil {
			return "", &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: no %s %s here", cmd, cmd, id)}
		}
		return id, nil
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow " + cmd + ": " + err.Error()}
	}
	var latest string
	var at time.Time
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && info.ModTime().After(at) {
			latest, at = strings.TrimSuffix(filepath.Base(p), ".json"), info.ModTime()
		}
	}
	if latest == "" {
		return "", &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s: no %s here; loom flow %s start starts one", cmd, cmd, cmd)}
	}
	return latest, nil
}

// readAnswer is the answer on stdin of `loom flow <cmd> answer` (cmd is
// engineRun or engineDraft), once from, where it came from, is checked: at
// most 48 KiB, and never empty.
func readAnswer(c *cobra.Command, cmd, from string) (string, error) {
	if from != flowcore.FromSpec && from != flowcore.FromOwner {
		return "", &ExitError{Code: exitUsage, Msg: "loom flow " + cmd + ": --from spec or --from owner: say whether the spec settled it or you asked the owner"}
	}
	text, err := io.ReadAll(io.LimitReader(c.InOrStdin(), maxBrief+1))
	switch {
	case err != nil:
		return "", &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: the answer: %v", cmd, err)}
	case strings.TrimSpace(string(text)) == "":
		return "", &ExitError{Code: exitUsage, Msg: "loom flow " + cmd + ": the answer is empty; give it on stdin"}
	case len(text) > maxBrief:
		return "", &ExitError{Code: exitUsage, Msg: "loom flow " + cmd + ": the answer is at most 48 KiB"}
	}
	return string(text), nil
}

func optionalArg(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return ""
}

// queueEngineJob queues argv, the engine of the run or draft id (cmd is
// engineRun or engineDraft), in cwd as a run job named `flow <cmd> <id>`. Its
// environment is this shell's (flowJob takes os.Environ()) less the Claude
// session's variables and LOOM_FLOW_RUN, which the engine sets to its own job
// before it submits anything. A refused submit is exit 125 saying the engine
// was not queued.
func (d *client) queueEngineJob(cmd, id string, argv []string, cwd string) (sched.JobID, error) {
	sub := flowJob(argv, "flow "+cmd+" "+id, cwd, 0)
	sub.Kind = sched.KindRun
	var env []string
	for _, kv := range sub.Env {
		if name, _, _ := strings.Cut(kv, "="); !scrubbedVar(name) && name != envFlowRun {
			env = append(env, kv)
		}
	}
	sub.Env = env
	job, err := submitFlowJob(d, sub)
	if err != nil {
		return 0, &ExitError{Code: exitNotRun, Msg: "loom flow " + cmd + ": the engine was not queued: " + err.Error()}
	}
	return job, nil
}

// planStem is plan's file name without .md.
func planStem(plan string) string { return strings.TrimSuffix(filepath.Base(plan), ".md") }

// checkAgentMode refuses (exit 2) a run or draft (cmd is engineRun or
// engineDraft) whose headless agents couldn't
// write: `claude -p` has nobody to approve a prompt, so every mode but auto
// and bypassPermissions denies the developers' edits, or acceptEdits their
// Bash, and a whole dispatch is spent before the run parks (feedback thread
// 7).
func checkAgentMode(cmd string) error {
	mode := agentPermissionMode()
	if mode == "auto" || mode == "bypassPermissions" {
		return nil
	}
	where := "the global config dir's config.json"
	if dir, err := config.GetGlobalConfigDir(); err == nil {
		where = filepath.Join(dir, "config.json")
	}
	return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s: the %s's agents would run headless in claude_permission_mode %q (%s), "+
		"which denies their writes; set it to auto or bypassPermissions there", cmd, cmd, mode, where)}
}

// failLines is out's FAIL lines.
func failLines(out string) string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "FAIL") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// stateHeld reports whether a run or a draft state in dirs has the id: an id
// is free only when neither does, so a run and a draft never share an id or a
// step name in the agents dir. A path it can't look at is an error.
func stateHeld(dirs *runDirs, id string) (bool, error) {
	for _, path := range []string{runStatePath(dirs.runs, id), filepath.Join(dirs.drafts, id+".json")} {
		_, err := os.Stat(path)
		switch {
		case err == nil:
			return true, nil
		case !errors.Is(err, fs.ErrNotExist):
			return false, err
		}
	}
	return false, nil
}

// lockStarts is what a start (cmd is engineRun or engineDraft) takes before
// it picks its id and writes its state: the runs dir's lock, then the drafts
// dir's, and a refusal (exit 2) while any run or any draft in them hasn't
// ended, since one engine works in a worktree at a time. The function it
// returns releases both. An engine holds its own lock for its life, so a
// start finds a live engine's lock held before it can read its state; a
// state it can't read is exit 125.
func lockStarts(dirs *runDirs, cmd string) (func(), error) {
	unlockRuns, err := lockStateDir(dirs.runs, "runs.lock", cmd)
	if err != nil {
		return nil, err
	}
	unlockDrafts, err := lockStateDir(dirs.drafts, "drafts.lock", cmd)
	if err != nil {
		unlockRuns()
		return nil, err
	}
	unlock := func() {
		unlockDrafts()
		unlockRuns()
	}
	for _, live := range []struct {
		kind   string
		active func() (string, error)
	}{
		{engineRun, func() (string, error) { return activeRunState(dirs.runs) }},
		{engineDraft, func() (string, error) { return activeDraftState(dirs.drafts) }},
	} {
		id, err := live.active()
		if err != nil {
			unlock()
			return nil, &ExitError{Code: exitNotRun, Msg: "loom flow " + cmd + ": " + err.Error()}
		}
		if id != "" {
			unlock()
			return nil, &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s: %s %s hasn't ended here (loom flow %s show %s)", cmd, live.kind, id, live.kind, id)}
		}
	}
	return unlock, nil
}

// engineView is what a wait reads of a run's or a draft's state: whether its
// status is still running, its engine's job, and the function that prints
// where the state stands once it is not running (parked or ended) and
// returns the command's exit as it stands.
type engineView struct {
	running bool
	engine  sched.JobID
	stop    func() error
}

// waitEngine follows the engine of run or draft id (cmd is engineRun or
// engineDraft) until its state parks or ends, and prints where it stands: load
// reads the state afresh each time it is asked. An engine whose end can't be
// told (cantTell) isn't called lost.
func (d *client) waitEngine(out io.Writer, cmd, id string, load func() (engineView, error)) error {
	for {
		now, err := load()
		if err != nil {
			return err
		}
		if !now.running {
			return now.stop()
		}
		engine := now.engine
		v, missing := d.findJob(engine)
		if missing != nil {
			// The view of a job just queued can come after its Reply.
			if _, err = d.awaitJob(engine); err != nil && !errors.Is(err, errNotReported) {
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: %v (loom flow %s wait %s follows it again)", cmd, err, cmd, id)}
			}
			v, missing = d.findJob(engine)
		}
		if missing == nil && !v.State.Finished() {
			if _, _, err = d.jobWithin(engine, 5*time.Second); err != nil {
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: the %s goes on, but %v (loom flow %s wait %s follows it again)", cmd, cmd, err, cmd, id)}
			}
			continue
		}
		// The engine's job has ended: what it left is in the state.
		if now, err = load(); err != nil {
			return err
		}
		if !now.running {
			return now.stop()
		}
		if cantTell(missing) {
			return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: %v (loom flow %s wait %s follows it again)", cmd, missing, cmd, id)}
		}
		fmt.Fprintln(out, lostEngine(cmd, id, engine, v, missing))
		return &ExitError{Code: 1}
	}
}

// liveEngine is the view of the engine job the queue holds, when it hasn't
// ended.
func (d *client) liveEngine(engine sched.JobID) (core.JobView, bool) {
	v, ok := jobOf(d.Queue(), engine)
	return v, ok && !v.State.Finished()
}

// printParked prints the question a run or draft id (cmd is engineRun or
// engineDraft) is parked on, what the manager made of it, and the answer
// command that takes it (answerTakes gives the words it takes).
func printParked(out io.Writer, cmd, id string, q *flowcore.Question) {
	where := ""
	if q.Story != "" {
		where = " (story " + q.Story + ")"
	}
	fmt.Fprintf(out, "parked %s: %s%s\n%s\n", id, q.Kind, where, strings.TrimSpace(q.Text))
	printAsk(out, q)
	if len(q.Paths) > 0 {
		fmt.Fprintf(out, "read: %s\n", strings.Join(q.Paths, " "))
	}
	fmt.Fprintf(out, "answer with: %s (loom flow %s answer %s --from spec|owner < answer)\n", answerTakes(q, cmd == engineDraft), cmd, id)
}

// answerTakes is what an answer to q takes, for the words that say so: its
// kind's form, except on the last round of a question the draft engine asked
// in rounds (the flag decide sets), which takes only stop or continue and no
// free text: what `draft answer` refuses is never offered. A draft's
// question (draft set) takes its own words (flowcore.CheckDraftAnswer).
func answerTakes(q *flowcore.Question, draft bool) string {
	if q.Last {
		return flowcore.WordStop + " or " + flowcore.WordContinue
	}
	if draft {
		return flowcore.DraftTakes(q.Kind)
	}
	return flowcore.Takes(q.Kind)
}

// printQuestion prints an open question for `show`: its kind and text on one
// line, what the manager made of it, the paths to read and what an answer
// takes (answerTakes); draft says the engine is a draft's.
func printQuestion(w io.Writer, q *flowcore.Question, draft bool) {
	fmt.Fprintf(w, "question (%s): %s\n", q.Kind, oneLine(q.Text))
	printAsk(w, q)
	if len(q.Paths) > 0 {
		fmt.Fprintf(w, "read: %s\n", strings.Join(q.Paths, " "))
	}
	fmt.Fprintf(w, "answer with: %s\n", answerTakes(q, draft))
}

// resumeEngine is `resume` for run or draft id (cmd is engineRun or
// engineDraft) whose state's common part is st: it queues the engine again
// (queue sets st.Engine) and saves the state (save). Under the state's lock,
// --auto does nothing, and exits 0, when the state isn't running or its
// engine's job hasn't ended; it refuses (exit 2) when the daemon already
// resumed the state once and the resumed engine has made no progress since
// (the engine clears the record of the resume on its first save after a step
// ends); otherwise it queues the engine and records the resume in the save.
func resumeEngine(c *cobra.Command, cmd, id string, st *flowcore.Common, auto bool, queue func(d *client) error, save func() error) error {
	notLost := fmt.Sprintf("loom flow %s resume: %s's engine is not lost; nothing was resumed\n", cmd, id)
	if st.Status != flowcore.Running {
		if auto {
			fmt.Fprint(c.OutOrStdout(), notLost)
			return nil
		}
		return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s: %s is %s; resume queues the engine of a running %s (a parked one takes loom flow %s answer)", cmd, id, st.Status, cmd, cmd)}
	}
	return flowDaemon(c, func(d *client) error {
		if v, ok := d.liveEngine(sched.JobID(st.Engine)); ok {
			if auto {
				fmt.Fprint(c.OutOrStdout(), notLost)
				return nil
			}
			return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s: the engine of %s is job %d, which hasn't ended", cmd, id, v.ID)}
		}
		if auto && st.AutoResumed {
			return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow %s resume: the daemon already resumed %s once", cmd, id)}
		}
		if err := queue(d); err != nil {
			return err
		}
		if auto {
			st.AutoResumed = true // in the save that follows the queueing: a loss before the engine makes progress is the owner's
		}
		if err := save(); err != nil {
			// The state names the old, ended engine: a live one it doesn't name would be resumed onto.
			return d.cancelUnsaved(cmd, id, st.Engine, err)
		}
		fmt.Fprintf(c.OutOrStdout(), "resumed %s: engine job %d\n", id, st.Engine)
		return nil
	})
}

// agentRecorded reports whether agent run name has a record in agents (the
// agents dir). A step the engine named in the run's state before it started
// (the judge's manager step) and that never started has none, and nothing to
// cancel; any other error reading it is left to the caller, which reports it.
func agentRecorded(agents string, name string) bool {
	_, err := os.Stat(agentPath(agents, name))
	return !errors.Is(err, fs.ErrNotExist)
}

// lastRecordedAgent is the last of names that has a record in agents, or "".
func lastRecordedAgent(agents string, names []string) string {
	for i := len(names) - 1; i >= 0; i-- {
		if agentRecorded(agents, names[i]) {
			return names[i]
		}
	}
	return ""
}

// agentRunLine is agent run name with its current job and, when it ended
// with one, its report, read from its record in dir: the name alone when
// the record can't be read (feedback thread 18).
func agentRunLine(dir, name string) string {
	run, err := readAgentRun(agentPath(dir, name))
	if err != nil { // ReadAgent refuses a run with no job
		return name
	}
	if run.Report == "" { // a running one has none: a resume clears it
		return fmt.Sprintf("%s (job %d)", name, run.Current().ID)
	}
	return fmt.Sprintf("%s (job %d, report %s)", name, run.Current().ID, filepath.Join(dir, name, "report.md"))
}

// engineLost is lostEngine's line for run or draft id (cmd is engineRun or
// engineDraft) when its state says running but its engine's job has ended or
// is gone, asked of the daemon best-effort: "" when the engine runs, or when
// the daemon can't be reached or can't tell (cantTell), so show still prints
// the state without one. load reads the state.
func engineLost(c *cobra.Command, cmd, id string, load func() (engineView, error)) (string, error) {
	var line string
	var err error
	_ = withDaemon(c, func(d *client) error {
		d.events()
		var now engineView
		if now, err = load(); err != nil || !now.running || now.engine == 0 {
			return nil // read again under the daemon's view: an engine that has just parked isn't lost
		}
		if v, missing := d.findJob(now.engine); !cantTell(missing) && (missing != nil || v.State.Finished()) {
			line = lostEngine(cmd, id, now.engine, v, missing)
		}
		return nil
	})
	return line, err
}

// atRepoTop changes the process's directory to the top of the repository it
// runs in, and is that top and the directory it ran in. Every loom flow run
// command works from the top: State.Plan and State.Spec are paths relative to
// it, which the git, check-plan and file reads of the engine and of answer,
// resume and cancel resolve there, from whatever directory the owner typed the
// command in.
func atRepoTop() (top, from string, err error) {
	from, err = os.Getwd()
	if err != nil {
		return "", "", err
	}
	if top, err = (&runFX{cwd: from}).git("rev-parse", "--show-toplevel"); err != nil {
		return "", "", err
	}
	if err := os.Chdir(top); err != nil {
		return "", "", err
	}
	return top, from, nil
}

// repoRelative is p, typed relative to dir or absolute, as a clean slash path
// relative to the repository's top; an error when it lies outside the
// repository. Symlinks of the top and of p's directory are resolved first, so
// /var and /private/var name the same place.
func repoRelative(top, dir, p string) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		p = filepath.Join(resolved, filepath.Base(p))
	}
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		top = resolved
	}
	rel, err := filepath.Rel(top, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the repository %s", p, top)
	}
	return filepath.ToSlash(rel), nil
}

// lockStateDir takes the lock file name in dir for the command cmd
// (engineRun or engineDraft), which a refusal names: a command holds it to
// change a state, and an engine for its life.
func lockStateDir(dir, name, cmd string) (func(), error) {
	l := flock.New(filepath.Join(dir, name))
	ctx, cancel := context.WithTimeout(context.Background(), runLockWait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil || !ok {
		_ = l.Close()
		return nil, &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: another command or an engine holds %s (%v)", cmd, l.Path(), err)}
	}
	return func() {
		_ = l.Unlock()
		_ = l.Close()
	}, nil
}

// lostEngine is the line for run or draft id (cmd is engineRun or engineDraft)
// whose engine, job engine with view v, ended without parking: how it ended
// and why, with the last line its log holds, so a manager doesn't resume into
// the same wall. With missing set (findJob's error) there is no view, and it
// says that instead.
func lostEngine(cmd, id string, engine sched.JobID, v core.JobView, missing error) string {
	if missing != nil {
		return fmt.Sprintf("lost %s: the engine is gone (%v); loom flow %s resume %s carries on", id, missing, cmd, id)
	}
	ended := "ended " + stateText(v)
	for _, why := range []string{v.CancelReason, v.Failure} {
		if why = oneLine(why); why != "" {
			ended += " (" + why + ")"
		}
	}
	if last := lastLogLine(v.LogPath); last != "" {
		ended += " without parking; its log ends: " + last
	} else {
		ended += " without parking"
	}
	return fmt.Sprintf("lost %s: the engine (job %d) %s; loom flow %s resume %s carries on", id, engine, ended, cmd, id)
}
