package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
)

// A discussion of a parked question with the manager (spec
// docs/superpowers/specs/2026-12-02-manager-card-discussion-design.md §5):
// `loom flow run discuss` and `loom flow draft discuss` queue one turn, an
// agent run of the manager that continues the last session that held the
// question, and a follower job that settles its reply; `loom flow agent
// follow` is that follower.

// followArgv is the argv of a turn's follower job: this binary's `flow agent
// follow <name>`. Tests replace it.
var followArgv = func(name string) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{exe, "flow", "agent", "follow", name}, nil
}

// followFor is how long a follower follows its turn: far past any reply, so
// it ends only when the turn does.
const followFor = 24 * time.Hour

// discussWhere is the parked run or draft a discussion is about: its command
// (engineRun or engineDraft), its state's common half, the save of the whole
// state, and the effects a fresh turn's prefix and answers are read with.
type discussWhere struct {
	cmd  string
	st   *flowcore.Common
	save func() error
	fx   *runFX
}

func newFlowRunDiscussCmd() *cobra.Command   { return newDiscussCmd(engineRun) }
func newFlowDraftDiscussCmd() *cobra.Command { return newDiscussCmd(engineDraft) }

func newDiscussCmd(engine string) *cobra.Command {
	var key string
	what := strings.ToUpper(engine)
	cmd := &cobra.Command{
		Use:   "discuss " + what + " --key KEY < MESSAGE",
		Short: "Ask the manager about a parked " + engine + "'s open question, the message on stdin, and queue its reply",
		Long: "Queues one turn of a discussion of the open question with the manager: a manager run that continues the " +
			"session of the manager step that handed the question over, or of the turn before, and replies in prose " +
			"with OPTION: lines; it edits nothing, and only an answer answers the question. --key names the question: " +
			"when the open question has another, it refuses and nothing is asked. A question takes " +
			fmt.Sprint(flowcore.DiscussTurns) + " turns, one at a time, each message at most 4 KiB; an answer cancels a turn still replying.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			pre := "loom flow " + engine + " discuss: "
			message, err := readTurnMessage(c, pre)
			if err != nil {
				return err
			}
			root, err := flowRootOfSession()
			if err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: pre + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			w := &discussWhere{cmd: engine}
			var unlock func()
			if engine == engineRun {
				id, err := latestRun(dirs.runs, args[0])
				if err != nil {
					return err
				}
				if unlock, err = lockRunState(dirs.runs); err != nil {
					return err
				}
				defer unlock()
				st, err := loadRun(dirs.runs, id)
				if err != nil {
					return err
				}
				w.st, w.save = &st.Common, func() error { return flowrun.Save(runStatePath(dirs.runs, id), st) }
			} else {
				id, err := latestState(engineDraft, dirs.drafts, args[0])
				if err != nil {
					return err
				}
				if unlock, err = lockDraftState(dirs.drafts); err != nil {
					return err
				}
				defer unlock()
				st, err := loadDraft(dirs.drafts, id)
				if err != nil {
					return err
				}
				w.st, w.save = &st.Common, func() error { return flowdraft.Save(draftStatePath(dirs.drafts, id), st) }
			}
			w.fx = &runFX{c: c, root: root, conf: dirs.conf, agents: dirs.agents, cwd: cwd, plan: w.st.Plan, spec: w.st.Spec, base: w.st.Base}
			return flowDaemon(c, func(d *client) error { return d.discuss(c.OutOrStdout(), w, key, message) })
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "The key of the question the message is about: refuse when the open question has another")
	_ = cmd.MarkFlagRequired("key")
	return cmd
}

// readTurnMessage is a turn's message on stdin: not empty, and at most
// flowcore.DiscussMax bytes.
func readTurnMessage(c *cobra.Command, pre string) (string, error) {
	text, err := io.ReadAll(io.LimitReader(c.InOrStdin(), flowcore.DiscussMax+1))
	switch {
	case err != nil:
		return "", &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("%sthe message: %v", pre, err)}
	case strings.TrimSpace(string(text)) == "":
		return "", &ExitError{Code: exitUsage, Msg: pre + "the message is empty; give it on stdin"}
	case len(text) > flowcore.DiscussMax:
		return "", &ExitError{Code: exitUsage, Msg: pre + "the message is at most 4 KiB"}
	}
	return string(text), nil
}

// discuss queues the next turn of the discussion of w's open question key
// with message, and its follower, and records the turn in w's state, which
// the caller holds the lock of. Anything that fails once the turn is queued
// cancels what was queued and saves nothing.
func (d *client) discuss(out io.Writer, w *discussWhere, key, message string) error {
	st, fx := w.st, w.fx
	pre := "loom flow " + w.cmd + " discuss: "
	refuse := func(format string, args ...any) error {
		return &ExitError{Code: exitUsage, Msg: pre + fmt.Sprintf(format, args...)}
	}
	if st.Status != flowcore.Parked || st.Question == nil {
		return refuse("%s is %s; only a parked %s's question is discussed", st.ID, st.Status, w.cmd)
	}
	q := *st.Question
	if q.Key != key {
		return refuse("%s's open question is %s, not %s; nothing was asked", st.ID, q.Key, key)
	}
	if st.Spec == "" {
		return refuse("%s has no spec, so there is no manager to discuss it with", st.ID)
	}
	turns := st.Threads[key]
	if len(turns) >= flowcore.DiscussTurns {
		return refuse("the discussion of %s has had its %d turns; answer the question", key, flowcore.DiscussTurns)
	}
	if err := d.settleLastTurn(pre, fx.agents, turns, refuse); err != nil {
		return err
	}
	n := len(turns) + 1
	for _, a := range st.Answers {
		if a.Key == key {
			n += len(a.Thread) // an earlier park of the same key: its turns' names stay theirs
		}
	}
	name := flowcore.TurnName(st.ID, key, n)
	session, prefix := lastSession(fx.agents, q, turns)
	var argv []string
	var brief string
	var err error
	if session != "" {
		brief = flowcore.DiscussPrompt(message)
		argv, err = answerArgv(&agentRun{Role: managerRole, Cwd: fx.cwd, Session: session, Prefix: prefix}, fx.root, brief)
	} else {
		if prefix, err = fx.writePrefix(name); err != nil {
			return &ExitError{Code: exitNotRun, Msg: pre + err.Error()}
		}
		answers, aerr := fx.Answers()
		if aerr != nil {
			return &ExitError{Code: exitNotRun, Msg: pre + "the spec's answers can't be read: " + aerr.Error()}
		}
		brief = flowcore.DiscussBrief(st.ID, st.Plan, q, discussTakes(w.cmd, q), answers, message)
		argv, err = agentArgvWith(fx.root, managerRole, "", fx.cwd, headlessPreamble, []byte(brief), nil, prefix)
	}
	if err != nil {
		return err
	}
	run := &agentRun{Schema: agentRunSchema, ID: name, Role: managerRole, Cwd: fx.cwd, Prefix: prefix}
	if err := d.startAgent(io.Discard, fx.agents, fx.root, run, argv, []byte(brief)); err != nil {
		return err
	}
	follower, err := d.queueFollower(name, fx.cwd)
	if err != nil {
		d.dropTurn(fx.agents, name, 0)
		return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("%sits follower: nothing was queued: %v; the turn %s was cancelled, and nothing was asked", pre, err, name)}
	}
	if st.Threads == nil {
		st.Threads = map[string][]flowcore.Turn{}
	}
	st.Threads[key] = append(st.Threads[key], flowcore.Turn{Text: message, Run: name})
	st.Agents = append(st.Agents, name)
	if err := w.save(); err != nil {
		d.dropTurn(fx.agents, name, follower)
		return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("%sthe state: %v; the turn %s was cancelled, and nothing was asked", pre, err, name)}
	}
	fmt.Fprintf(out, "asked the manager: %s, job %d\n", name, run.Current().ID)
	return nil
}

// settleLastTurn settles the last of turns when its job has ended and
// nobody followed it (a follower lost to a restart), and refuses while it
// still replies: one turn at a time. A last turn whose record can't be read
// is refused too, since whether it still replies can't be told.
func (d *client) settleLastTurn(pre, agents string, turns []flowcore.Turn, refuse func(string, ...any) error) error {
	if len(turns) == 0 {
		return nil
	}
	last := turns[len(turns)-1].Run
	rec, err := readAgentRun(agentPath(agents, last))
	if err != nil {
		return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("%sthe last turn %s: %v; nothing was asked", pre, last, err)}
	}
	if rec.Ended() {
		return nil
	}
	d.events()
	v, missing := d.findJob(rec.Current().ID)
	if missing == nil && !v.State.Finished() {
		return refuse("the manager is still replying to %s; ask again once it has", last)
	}
	_, err = d.settleAgent(agents, last, v, missing)
	return err
}

// lastSession is the Claude session a turn continues, and the prefix it was
// started with: the newest turn's that has one (a turn that failed before it
// had a session leaves the one before it), else the session of the manager
// step that handed the question over. Neither is "", "": a fresh run.
func lastSession(agents string, q flowcore.Question, turns []flowcore.Turn) (string, string) {
	names := []string{}
	for i := len(turns) - 1; i >= 0; i-- {
		names = append(names, turns[i].Run)
	}
	if q.Manager != "" {
		names = append(names, q.Manager)
	}
	for _, name := range names {
		if rec, err := readAgentRun(agentPath(agents, name)); err == nil && rec.Session != "" {
			return rec.Session, rec.Prefix
		}
	}
	return "", ""
}

// discussTakes is the form q's answer takes, as a fresh turn's brief says it.
func discussTakes(engine string, q flowcore.Question) string {
	if engine == engineRun {
		return flowcore.Takes(q.Kind)
	}
	if q.Last {
		return "only continue (once the skeleton is edited by hand) or stop: it is the question's last round"
	}
	return flowcore.DraftTakes(q.Kind)
}

// queueFollower queues the job that follows turn name until it ends and
// settles its reply: a run job, which starts at once and claims nothing, in
// the shell's environment less the Claude session's variables.
func (d *client) queueFollower(name, cwd string) (sched.JobID, error) {
	argv, err := followArgv(name)
	if err != nil {
		return 0, err
	}
	sub := flowJob(argv, "agent "+name+": follow", cwd, 0)
	sub.Kind = sched.KindRun
	var env []string
	for _, kv := range sub.Env {
		if n, _, _ := strings.Cut(kv, "="); !scrubbedVar(n) && n != envFlowRun {
			env = append(env, kv)
		}
	}
	sub.Env = env
	return submitFlowJob(d, sub)
}

// dropTurn cancels turn name's run and, when it isn't 0, its follower: what
// discuss queued before a step after it failed. A cancel refused here is
// said on the daemon's notice line by cancelJobs.
func (d *client) dropTurn(agents, name string, follower sched.JobID) {
	_, _, _ = d.cancelAgentRun(agents, name)
	if follower != 0 {
		_ = d.cancelJobs([]sched.JobID{follower})
	}
}

// cancelTurn cancels the last turn of thread, an answered question's
// discussion, when it still replies: the answer ends the discussion. What it
// can't cancel it says on errOut; the answer stands either way.
func (d *client) cancelTurn(errOut io.Writer, pre, agents string, thread []flowcore.Turn) {
	if len(thread) == 0 {
		return
	}
	last := thread[len(thread)-1].Run
	run, _, err := d.cancelAgentRun(agents, last)
	if err == nil {
		return
	}
	var exit *ExitError
	msg := err.Error()
	if errors.As(err, &exit) && exit.Msg == "" && run != nil {
		msg = fmt.Sprintf("job %d's cancel was refused", run.Current().ID)
	}
	fmt.Fprintf(errOut, "%sthe discussion's last turn %s was not cancelled: %s; the answer stands\n", pre, last, msg)
}

func newFlowAgentFollowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "follow ID",
		Short: "Follow an agent run until it ends and record its report: a discussion turn's follower job",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			dir, cleanup, err := agentDir()
			if err != nil {
				return err
			}
			defer cleanup()
			name, err := latestAgent(dir, args[0])
			if err != nil {
				return err
			}
			deadline := time.Now().Add(followFor)
			return rejoin(c, deadline, 0, reexecOnUpgrade, sayOnStderr(c), func(d *client) error { return d.waitAgent(c.OutOrStdout(), dir, name, deadline) })
		},
	}
}
