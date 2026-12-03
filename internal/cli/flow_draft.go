package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
)

// draftEngineArgv is the argv of a draft's engine job: this binary's `flow
// draft engine`. Tests replace it.
var draftEngineArgv = func(id string) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{exe, "flow", "draft", "engine", id}, nil
}

// draftRun is flowdraft.Run, which the engine runs; tests replace it.
var draftRun = flowdraft.Run

func newFlowDraftCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "draft",
		Short: "Draft a plan with the draft engine: it runs the drafters, the checks, the reviews and the commit, asks a headless manager each judgement it can, and parks on what only the owner can answer",
	}
	cmd.AddCommand(newFlowDraftStartCmd(), newFlowDraftEngineCmd(), newFlowDraftWaitCmd(), newFlowDraftAnswerCmd(), newFlowDraftShowCmd(), newFlowDraftListCmd(), newFlowDraftCancelCmd(), newFlowDraftResumeCmd(),
		newFlowDraftDiscussCmd())
	return cmd
}

// draftStatePath is draft id's state in the drafts dir.
func draftStatePath(dir, id string) string { return filepath.Join(dir, id+".json") }

// loadDraft reads draft id's state, an exit 125 when it can't.
func loadDraft(dir, id string) (*flowdraft.State, error) {
	st, err := flowdraft.Load(draftStatePath(dir, id))
	if err != nil {
		return nil, &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow draft: %v; the state is left as it is", err)}
	}
	return st, nil
}

// queueDraftEngine queues st's engine job in cwd, as queueEngine queues a
// run's: a run job in this shell's environment (os.Environ(), less the
// Claude session's variables), whose job id it sets in st.
func (d *client) queueDraftEngine(st *flowdraft.State, cwd string) error {
	argv, err := draftEngineArgv(st.ID)
	if err != nil {
		return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	id, err := d.queueEngineJob(engineDraft, st.ID, argv, cwd)
	if err != nil {
		return err
	}
	st.Engine = int64(id)
	return nil
}

// saveQueued saves st, whose engine queueDraftEngine just queued. When it
// can't, the saved state names no engine, or an ended one, while the new one
// runs, and a command would wait on it or queue a second: so the job is
// cancelled, and the error says so, or names the job to cancel when that
// fails too. The state as it was last saved stays, and resume queues its
// engine.
func (d *client) saveQueued(path string, st *flowdraft.State) error {
	err := flowdraft.Save(path, st)
	if err == nil {
		return nil
	}
	return d.cancelUnsaved(engineDraft, st.ID, st.Engine, err)
}

// cancelUnsaved is the error of a command of cmd (run or draft) whose state
// for id could not be saved after it queued engine job: it cancels the job,
// and the message says so, or names the job to cancel when that fails too.
func (d *client) cancelUnsaved(cmd, id string, engine int64, saveErr error) error {
	msg := "loom flow " + cmd + ": the state: " + saveErr.Error()
	if cerr := d.cancelJobs([]sched.JobID{sched.JobID(engine)}); cerr != nil {
		msg += fmt.Sprintf("; and the engine just queued, job %d, was not cancelled (%v): it may still run, and loom job cancel %d cancels it", engine, cerr, engine)
	} else {
		msg += fmt.Sprintf("; the engine just queued, job %d, was cancelled; loom flow %s resume %s queues it again", engine, cmd, id)
	}
	return &ExitError{Code: exitNotRun, Msg: msg}
}

// endedDraftOf is the ID of the ended draft of plan whose drafts directory is
// dir: the one that started last when several name it, "" when none does. A
// draft state it can't read is an error, never passed over.
func endedDraftOf(drafts, plan, dir string) (string, error) {
	want := config.CanonicalPath(dir)
	paths, err := filepath.Glob(filepath.Join(drafts, "*.json"))
	if err != nil || want == "" {
		return "", err
	}
	var id, start string
	for _, p := range paths {
		st, err := flowdraft.Load(p)
		if err != nil {
			return "", err
		}
		if st.Plan != plan || !flowcore.Ended(st.Status) || config.CanonicalPath(st.Drafts) != want {
			continue
		}
		if id == "" || st.Start >= start {
			id, start = st.ID, st.Start
		}
	}
	return id, nil
}

// takeDraftsDir is the drafts directory of the plan with the file stem stem,
// made by the tools (flowconf.py drafts), and empty. A directory that holds
// files is the drafts of an earlier draft or of an older draft session:
// when an ended draft of the plan names it, it is moved aside to
// <dir>.<that draft's id>, kept, and said on out; any other is refused (exit
// 2), and nothing is adopted or deleted.
func takeDraftsDir(tools draftTools, dirs *runDirs, plan, stem string, out io.Writer) (string, error) {
	dir, err := tools.Drafts(stem)
	if err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	if len(entries) == 0 {
		return dir, nil
	}
	owner, err := endedDraftOf(dirs.drafts, plan, dir)
	if err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	if owner == "" {
		return "", &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow draft: the drafts directory %s holds files that no ended draft of this plan put there "+
			"(an older draft's, or a draft that hasn't ended); finish them by hand or move the directory away, and nothing was started", dir)}
	}
	aside := dir + "." + owner
	if _, err := os.Lstat(aside); err == nil {
		return "", &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow draft: %s exists already, so %s can't be moved aside to it; nothing was started", aside, dir)}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	if err := os.Rename(dir, aside); err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	fmt.Fprintf(out, "moved aside the drafts of %s: %s is now %s\n", owner, dir, aside)
	if dir, err = tools.Drafts(stem); err != nil {
		return "", &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
	}
	return dir, nil
}

func newFlowDraftStartCmd() *cobra.Command {
	var pipeline string
	cmd := &cobra.Command{
		Use:   "start PLAN",
		Short: "Check the repo and the plan's skeleton, write the draft's state, and queue its engine",
		Long: "Refuses (exit 2) on a dirty tree, a doctor or skeleton-check FAIL, a plan that names no spec, a drafts " +
			"directory holding files that no ended draft of this plan put there (one an ended draft names is moved aside " +
			"to <dir>.<draft>), and while any run or draft here hasn't ended; exit 125 outside a session or when nothing " +
			"was queued. --pipeline ID stores the pipeline record's id in the state, and refuses (exit 2) a record that is " +
			"missing, unreadable, newer, another plan's, not submitted, or not approved under this launch. Prints `started <draft>, job <N>`.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			root, err := flowRootOfSession()
			if err != nil {
				return err
			}
			cwd, here, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			tools := newDraftTools(root)
			git := &runFX{cwd: cwd}
			if status, err := git.git("status", "--porcelain"); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			} else if status != "" {
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: the tree isn't clean:\n" + status}
			}
			if err := checkAgentMode(engineDraft); err != nil {
				return err
			}
			out, ok, err := tools.Doctor()
			switch {
			case err != nil:
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			case !ok:
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: loom flow conf doctor failed:\n" + failLines(out)}
			}
			plan, err := repoRelative(cwd, here, args[0])
			if err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: the plan " + err.Error()}
			}
			if err := checkPipeline(dirs, engineDraft, pipeline, plan, flowpipe.StateSubmitted); err != nil {
				return err
			}
			// The skeleton as the engine reads it: through its own effect, over a
			// state that holds only the plan.
			probe := newDraftFX(&runFX{cwd: cwd}, tools, &flowdraft.State{Common: flowcore.Common{Plan: plan}})
			sk, fails, err := probe.Skeleton()
			switch {
			case err != nil:
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			case fails != "":
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: loom flow check-plan --skeleton failed:\n" + fails}
			case sk.Spec == "":
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: the plan names no spec: its head needs a **Spec:** line"}
			}
			spec, err := repoRelative(cwd, cwd, sk.Spec)
			if err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: the spec " + err.Error()}
			}
			show, err := tools.Show()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			roster, err := os.ReadFile(filepath.Join(root, flow.RosterFile))
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: the roster: " + err.Error()}
			}
			if w := copyWarning(strings.TrimSpace(string(roster))); w != "" {
				fmt.Fprintln(c.ErrOrStderr(), w)
			}
			base, err := git.Head("")
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			blocks := splitBlocks(show)
			st := &flowdraft.State{
				Common: flowcore.Common{
					Schema: flowdraft.Schema, Status: flowcore.Running, Plan: plan, Spec: spec, Base: base,
					Start:    time.Now().UTC().Format(time.RFC3339),
					Roster:   strings.TrimSpace(string(roster)), // the file holds the whole line (flow.RosterID)
					Profile:  blockLine(blocks["supervisor"], "Profile: "),
					Memo:     map[string]json.RawMessage{},
					Pipeline: pipeline,
				},
				Part: sk.Part, Budget: sk.BudgetDraft,
			}
			for _, e := range sk.Stories {
				st.Stories = append(st.Stories, e.Story())
			}
			if s := os.Getenv("CLAUDE_CODE_SESSION_ID"); s != "" {
				st.Managers = []string{s}
			}
			unlock, err := lockStarts(dirs, engineDraft)
			if err != nil {
				return err
			}
			defer unlock()
			stem := planStem(plan)
			st.ID = stem + "-draft"
			for n := 2; ; n++ {
				held, err := stateHeld(dirs, st.ID)
				if err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
				}
				if !held {
					break
				}
				st.ID = fmt.Sprintf("%s-draft-%d", stem, n)
			}
			if st.Drafts, err = takeDraftsDir(tools, dirs, plan, stem, c.OutOrStdout()); err != nil {
				return err
			}
			path := draftStatePath(dirs.drafts, st.ID)
			if err := flowdraft.Save(path, st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: the state: " + err.Error()}
			}
			var saveErr error
			err = flowDaemon(c, func(d *client) error {
				if err := d.queueDraftEngine(st, cwd); err != nil {
					return err
				}
				saveErr = d.saveQueued(path, st)
				return nil
			})
			if err != nil {
				_ = os.Remove(path)
				return err
			}
			if saveErr != nil {
				return saveErr
			}
			fmt.Fprintf(c.OutOrStdout(), "started %s, job %d\n", st.ID, st.Engine)
			return nil
		},
	}
	cmd.Flags().StringVar(&pipeline, "pipeline", "", "the id of the pipeline record this draft belongs to")
	return cmd
}

func newFlowDraftEngineCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "engine DRAFT",
		Short:  "The draft's engine, as its run job runs it",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			if job := os.Getenv(sched.EnvJob); job != "" {
				_ = os.Setenv(envFlowRun, job)
			}
			root, err := flowRootOfSession()
			if err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			unlock, err := lockDraftState(dirs.drafts)
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: another engine has this draft, or a command holds its lock: " + err.Error()}
			}
			defer unlock()
			id := args[0]
			st, err := loadDraft(dirs.drafts, id)
			if err != nil || flowcore.Ended(st.Status) {
				return err
			}
			rfx := &runFX{c: c, root: root, conf: dirs.conf, agents: dirs.agents, gates: dirs.gates,
				statePath: draftStatePath(dirs.drafts, id), cwd: cwd, out: c.OutOrStdout()}
			fx := newDraftFX(rfx, newDraftTools(root), st)
			fx.logf("engine for %s", id)
			if err := draftRun(st, fx); err != nil {
				fx.logf("the engine stopped: %v", err)
				if up := (*daemonUpgradedError)(nil); errors.As(err, &up) {
					return up.exit("loom flow draft: the engine stopped", "loom flow draft resume "+id)
				}
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow draft: the engine stopped: %v (loom flow draft resume %s carries on)", err, id)}
			}
			fx.logf("%s: %s", id, st.Status)
			return nil
		},
	}
}

// strayPaths is the paths git status lists in cwd's worktree other than
// plan, the file a draft modifies until its commit.
func strayPaths(cwd, plan string) ([]string, error) {
	dirty, err := (&runFX{cwd: cwd}).Dirty()
	if err != nil {
		return nil, err
	}
	var strays []string
	for _, p := range dirty {
		if p != plan {
			strays = append(strays, p)
		}
	}
	return strays, nil
}

func newFlowDraftAnswerCmd() *cobra.Command {
	var from, key string
	cmd := &cobra.Command{
		Use:   "answer DRAFT --from spec|owner [--key KEY] < ANSWER",
		Short: "Answer a parked draft's question, on stdin, and queue its engine again",
		Long: "--from says where the answer came from: spec when you settled it without the owner (from the spec, " +
			"the plan or the code), owner when you asked the owner. --key answers only the question with that key: " +
			"when the draft's open question has another, it refuses and nothing is answered. The last round of a " +
			"question the engine asked in rounds (its fifth) takes only stop, or continue once you have edited the skeleton by " +
			"hand, whatever its kind; continue on a tree-moved question takes a tree whose only change is the plan file.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			text, err := readAnswer(c, engineDraft, from)
			if err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestState(engineDraft, dirs.drafts, args[0])
			if err != nil {
				return err
			}
			lock, err := lockDraftState(dirs.drafts)
			if err != nil {
				return err
			}
			unlock := sync.OnceFunc(lock)
			defer unlock()
			st, err := loadDraft(dirs.drafts, id)
			if err != nil {
				return err
			}
			if st.Status != flowcore.Parked || st.Question == nil {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow draft: %s is %s; only a parked draft takes an answer", id, st.Status)}
			}
			q := st.Question
			if key != "" && q.Key != key {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow draft answer: %s's open question is %s, not %s; nothing was answered", id, q.Key, key)}
			}
			if pipelineHandOff(dirs, &st.Common) {
				if from != flowcore.FromOwner {
					return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow draft answer: %s belongs to pipeline %s, whose answers go to the daemon as the owner's; "+
						"use --from owner, or answer on the board or in the TUI", id, st.Pipeline)}
				}
				question := q.Key
				unlock() // the daemon's command takes the lock
				if err := handOff(c, engineDraft, st.Plan, cwd, func(d *client, sess core.InstanceID) error {
					return handAnswer(d, sess, id, question, text)
				}); err != nil {
					return err
				}
				fmt.Fprintf(c.OutOrStdout(), "answered %s: the daemon runs the answer under pipeline %s's launch\n", id, st.Pipeline)
				return nil
			}
			// The last round of a question the engine asked in rounds (the flag
			// decide sets) takes exactly stop or continue, whatever its kind
			// takes: the kind's own check would refuse both words for a kind that
			// takes only text, and leave the draft parked for good.
			var word string
			if q.Last {
				word = strings.TrimSpace(text)
				if word != flowcore.WordStop && word != flowcore.WordContinue {
					return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow draft answer: the last round of %s's %s question takes only stop, "+
						"or continue once you have edited the skeleton by hand; nothing was answered", id, q.Kind)}
				}
			} else if word, err = flowcore.CheckDraftAnswer(q.Kind, text); err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: " + err.Error()}
			}
			if word == flowcore.WordContinue && q.Kind == flowcore.KindTreeMoved {
				strays, err := strayPaths(cwd, st.Plan)
				if err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
				}
				if len(strays) > 0 {
					return &ExitError{Code: exitUsage, Msg: "loom flow draft: continue takes a tree whose only change is the plan file; these paths are changed too:\n" +
						strings.Join(strays, "\n")}
				}
			}
			// No HEAD goes with the answer: a draft's tree is never clean, and the
			// engine's own tree check takes the head after a continue.
			if err := st.Answer(text, os.Getenv("CLAUDE_CODE_SESSION_ID"), from, ""); err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow draft: " + err.Error()}
			}
			path := draftStatePath(dirs.drafts, id)
			if err := flowdraft.Save(path, st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: the state: " + err.Error()}
			}
			var saveErr error
			err = flowDaemon(c, func(d *client) error {
				d.cancelTurn(c.ErrOrStderr(), "loom flow draft answer: ", dirs.agents, st.Answers[len(st.Answers)-1].Thread)
				if err := d.queueDraftEngine(st, cwd); err != nil {
					return err
				}
				saveErr = d.saveQueued(path, st)
				return nil
			})
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("%v; the answer is kept, and loom flow draft resume %s queues the engine", err, id)}
			}
			if saveErr != nil {
				return saveErr
			}
			fmt.Fprintf(c.OutOrStdout(), "answered %s: engine job %d\n", id, st.Engine)
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "Where the answer came from: spec (settled without the owner) or owner (you asked the owner)")
	cmd.Flags().StringVar(&key, "key", "", "The key of the question this answers: refuse when the draft's open question has another")
	return cmd
}

func newFlowDraftResumeCmd() *cobra.Command {
	var auto bool
	cmd := &cobra.Command{
		Use:   "resume [DRAFT] [--auto]",
		Short: "Queue a running draft's engine again after it was lost",
		Long: "--auto is the daemon's automatic resume of a lost engine, once per loss: under the draft's lock it does nothing, " +
			"and exits 0, when the draft isn't running or its engine job hasn't ended; it refuses (exit 2) when the daemon " +
			"already resumed the draft once and the resumed engine has made no progress since (the engine clears the record of " +
			"the resume on its first save after a step ends); otherwise it queues the engine and records the resume in the draft's state.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestState(engineDraft, dirs.drafts, optionalArg(args))
			if err != nil {
				return err
			}
			lock, err := lockDraftState(dirs.drafts)
			if err != nil {
				return err
			}
			unlock := sync.OnceFunc(lock)
			defer unlock()
			st, err := loadDraft(dirs.drafts, id)
			if err != nil {
				return err
			}
			if pipelineHandOff(dirs, &st.Common) {
				return handOffResume(c, engineDraft, id, st.Pipeline, st.Plan, cwd, auto, unlock)
			}
			return resumeEngine(c, engineDraft, id, &st.Common, auto,
				func(d *client) error { return d.queueDraftEngine(st, cwd) },
				func() error { return flowdraft.Save(draftStatePath(dirs.drafts, id), st) })
		},
	}
	cmd.Flags().BoolVar(&auto, "auto", false, "The daemon's automatic resume, once per loss: do nothing for an engine that isn't lost, refuse a draft the daemon resumed whose engine has made no progress since")
	return cmd
}

func newFlowDraftCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel [DRAFT]",
		Short: "Cancel a draft: its engine and every agent run in flight; its drafts and the plan file stay as they are",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestState(engineDraft, dirs.drafts, optionalArg(args))
			if err != nil {
				return err
			}
			st, err := loadDraft(dirs.drafts, id)
			if err != nil {
				return err
			}
			if flowcore.Ended(st.Status) {
				fmt.Fprintf(c.OutOrStdout(), "nothing to cancel: %s is %s\n", id, st.Status)
				return nil
			}
			cancelled := false
			err = flowDaemon(c, func(d *client) error {
				d.events()
				engine := sched.JobID(st.Engine)
				if _, ok := d.liveEngine(engine); ok {
					if err := d.cancelJobs([]sched.JobID{engine}); err != nil {
						return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow draft: the engine (job %d) was not cancelled: %v", engine, err)}
					}
					if _, _, err := d.jobWithin(engine, 30*time.Second); err != nil {
						return err
					}
				}
				// The engine has ended, so it starts no agent from here on, and the
				// state it left is the whole record: forked tracks run many agents
				// at once, and one started while the engine was being cancelled is in
				// that state and not in the one read above. The lock is taken only
				// now: the engine held it for its life. It is taken before the state
				// is read, so a draft that ended on its own meanwhile is left alone.
				unlock, err := lockDraftState(dirs.drafts)
				if err != nil {
					return err
				}
				defer unlock()
				if st, err = loadDraft(dirs.drafts, id); err != nil {
					return err
				}
				if flowcore.Ended(st.Status) {
					return nil
				}
				// Every run in flight is cancelled, not the last: a step the engine
				// named before it started one has no record and nothing to cancel.
				var first error
				for _, name := range st.Agents {
					if !agentRecorded(dirs.agents, name) {
						continue
					}
					if _, _, err := d.cancelAgentRun(dirs.agents, name); err != nil && first == nil {
						first = err
					}
				}
				if first != nil {
					return first
				}
				st.Status, st.Question = flowcore.Cancelled, nil
				st.End = time.Now().UTC().Format(time.RFC3339)
				if err := flowdraft.Save(draftStatePath(dirs.drafts, id), st); err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom flow draft: the state: " + err.Error()}
				}
				cancelled = true
				return nil
			})
			if err != nil {
				return err
			}
			if !cancelled {
				fmt.Fprintf(c.OutOrStdout(), "nothing to cancel: %s is %s\n", id, st.Status)
				return nil
			}
			fmt.Fprintf(c.OutOrStdout(), "cancelled %s\n", id)
			return nil
		},
	}
}

// draftDrafted is how many of st's stories are drafted.
func draftDrafted(st *flowdraft.State) int {
	n := 0
	for _, s := range st.Stories {
		if s.Row.Drafted {
			n++
		}
	}
	return n
}

// printSummary prints the summary of a draft that has ended: the part of its
// state document after the table.
func printSummary(out io.Writer, st *flowdraft.State) {
	if !flowcore.Ended(st.Status) {
		return
	}
	if text := strings.TrimRight(flowdraft.SummaryText(st), "\n"); text != "" {
		fmt.Fprintln(out, text)
	}
}

// printDraftStop prints a parked or ended draft, and exits as it stands.
func printDraftStop(out io.Writer, st *flowdraft.State) error {
	if st.Status == flowcore.Parked && st.Question != nil {
		printParked(out, engineDraft, st.ID, st.Question)
		return nil
	}
	fmt.Fprintf(out, "ended %s: %s\nstories: %d of %d drafted\n", st.ID, st.Status, draftDrafted(st), len(st.Stories))
	if st.Why != "" {
		fmt.Fprintf(out, "note: %s\n", st.Why)
	}
	printSummary(out, st)
	if st.Status == flowcore.Cancelled {
		return &ExitError{Code: 1}
	}
	return nil
}

// draftEngineView is the load function waitEngine and engineLost read draft
// id's state in dir with; its stop prints the state to out.
func draftEngineView(out io.Writer, dir, id string) func() (engineView, error) {
	return func() (engineView, error) {
		st, err := loadDraft(dir, id)
		if err != nil {
			return engineView{}, err
		}
		return engineView{running: st.Status == flowcore.Running, engine: sched.JobID(st.Engine), stop: func() error { return printDraftStop(out, st) }}, nil
	}
}

func newFlowDraftWaitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "wait [DRAFT]",
		Short: "Wait, with no time cap, until a draft parks on a question or ends, and say which",
		Long: "Meant for a background Bash. Exits 0 when the draft has parked or ended done or stopped, 1 when it ended " +
			"cancelled or its engine was lost (loom flow draft resume carries on), 125 when it can't follow the draft. A " +
			"daemon lost mid-wait (a restart) is joined again, saying so on stderr, for up to 10 minutes.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestState(engineDraft, dirs.drafts, optionalArg(args))
			if err != nil {
				return err
			}
			err = rejoin(c, time.Time{}, rejoinFor, reexecOnUpgrade, sayOnStderr(c), func(d *client) error {
				return d.waitEngine(c.OutOrStdout(), engineDraft, id, draftEngineView(c.OutOrStdout(), dirs.drafts, id))
			})
			var away *outOfReachError
			var up *daemonUpgradedError
			switch {
			case errors.As(err, &away):
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow draft: the draft goes on, but %v (loom flow draft wait %s follows it again)", away, id)}
			case errors.As(err, &up):
				return up.exit("loom flow draft", "loom flow draft resume "+id)
			}
			return err
		},
	}
}

// printDraftRow prints a story's row for `show`: whether it is drafted, its
// tier and form, what was settled for it, its open findings, its plan review
// and its fixer.
func printDraftRow(w io.Writer, s flowdraft.Story) {
	r := s.Row
	status := "not drafted"
	if r.Drafted {
		status = "drafted"
	}
	form := s.Form
	if form == "" {
		form = "full"
	}
	review := r.Review
	if review == "" {
		review = "-"
	}
	fmt.Fprintf(w, "  Story %-4s %-11s %-5s %-10s settled %d, findings %d, plan review %s", s.ID, status, s.Tier, form, r.Settled, r.Findings, review)
	if r.Fixer != "" {
		fmt.Fprintf(w, ", fixer %s", r.Fixer)
	}
	fmt.Fprintln(w)
}

func newFlowDraftShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show [DRAFT]",
		Short: "Print a draft's phase, stories, open question and the steps in flight, and its summary once it has ended",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			loomErrors(c)
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestState(engineDraft, dirs.drafts, optionalArg(args))
			if err != nil {
				return err
			}
			st, err := loadDraft(dirs.drafts, id)
			if err != nil {
				return err
			}
			status, lost := st.Status, ""
			if st.Status == flowcore.Running {
				if lost, err = engineLost(c, engineDraft, id, draftEngineView(io.Discard, dirs.drafts, id)); err != nil {
					return err
				}
				if lost != "" {
					status = "lost"
				}
			}
			w := c.OutOrStdout()
			fmt.Fprintf(w, "%s: %s, %s\nplan: %s\n", st.ID, status, st.Phase, st.Plan)
			if st.Pipeline != "" {
				fmt.Fprintf(w, "pipeline: %s\n", st.Pipeline)
			}
			for _, s := range st.Stories {
				printDraftRow(w, s)
			}
			if q := st.Question; q != nil {
				printQuestion(w, q, true)
			}
			if lost != "" {
				fmt.Fprintln(w, lost)
			} else {
				fmt.Fprintf(w, "engine: job %d\n", st.Engine)
			}
			if name := lastRecordedAgent(dirs.agents, st.Agents); name != "" {
				fmt.Fprintf(w, "last agent run: %s\n", agentRunLine(dirs.agents, name))
			}
			// Forked tracks run many agents at once, in any phase.
			for _, name := range st.Agents {
				if run, err := readAgentRun(agentPath(dirs.agents, name)); err == nil && !run.Ended() {
					fmt.Fprintf(w, "in flight: %s\n", agentRunLine(dirs.agents, name))
				}
			}
			printSummary(w, st)
			return nil
		},
	}
}

func newFlowDraftListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List this worktree's drafts",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			paths, err := filepath.Glob(filepath.Join(dirs.drafts, "*.json"))
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow draft: " + err.Error()}
			}
			for _, p := range paths {
				st, err := flowdraft.Load(p)
				if err != nil {
					fmt.Fprintf(c.OutOrStdout(), "%s: unreadable (%v)\n", filepath.Base(p), err)
					continue
				}
				kind := ""
				if st.Question != nil {
					kind = "  asks: " + st.Question.Kind
				}
				fmt.Fprintf(c.OutOrStdout(), "%s  %s  %s  %d of %d stories drafted%s\n", st.ID, st.Status, st.Phase, draftDrafted(st), len(st.Stories), kind)
			}
			return nil
		},
	}
}
