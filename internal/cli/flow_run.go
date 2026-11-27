package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/gofrs/flock"
	"github.com/spf13/cobra"
)

// engineArgv is the argv of a run's engine job (flow in loom part 3b,
// planning amendment 10): this binary's `flow run engine`. Tests replace it.
var engineArgv = func(id string) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{exe, "flow", "run", "engine", id}, nil
}

// envFlowRun marks the jobs a run submits (planning amendment 1).
const envFlowRun = "LOOM_FLOW_RUN"

func newFlowRunCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run a plan with the run engine: it drives the stories, asks a headless manager each question it can, and parks on what only the owner can answer",
	}
	cmd.AddCommand(newFlowRunStartCmd(), newFlowRunEngineCmd(), newFlowRunWaitCmd(), newFlowRunAnswerCmd(),
		newFlowRunShowCmd(), newFlowRunListCmd(), newFlowRunCancelCmd(), newFlowRunResumeCmd())
	return cmd
}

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

func runStatePath(dir, id string) string { return filepath.Join(dir, id+".json") }

// loadRun reads run id's state, an exit 125 when it can't.
func loadRun(dir, id string) (*flowrun.State, error) {
	st, err := flowrun.Load(runStatePath(dir, id))
	if err != nil {
		return nil, &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow run: %v; the state is left as it is", err)}
	}
	return st, nil
}

// The two engines' words, in the lines their commands print and the commands
// those lines name: `loom flow run …` and `loom flow draft …`.
const (
	engineRun   = "run"
	engineDraft = "draft"
)

// lockRunState takes the runs dir's lock: a command holds it to change a
// state, and an engine for its life.
func lockRunState(dir string) (func(), error) { return lockStateDir(dir, "runs.lock", engineRun) }

// lockDraftState takes the drafts dir's lock, as lockRunState takes the
// runs dir's.
func lockDraftState(dir string) (func(), error) {
	return lockStateDir(dir, "drafts.lock", engineDraft)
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

// latestRun is id checked, or dir's latest run when id is "".
func latestRun(dir, id string) (string, error) { return latestState(engineRun, dir, id) }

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

// queueEngine queues st's engine job in cwd: a run job, in this shell's
// environment less the Claude session's variables.
func (d *client) queueEngine(st *flowrun.State, cwd string) error {
	argv, err := engineArgv(st.ID)
	if err != nil {
		return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
	}
	id, err := d.queueEngineJob(engineRun, st.ID, argv, cwd)
	if err != nil {
		return err
	}
	st.Engine = int64(id)
	return nil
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

var leadingDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)

// planStem is plan's file name without .md.
func planStem(plan string) string { return strings.TrimSuffix(filepath.Base(plan), ".md") }

func newFlowRunStartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "start PLAN",
		Short: "Check the repo and the plan, write the run's state, and queue its engine",
		Long: "Refuses (exit 2) on a dirty tree, a doctor or check-plan FAIL, and while another run or a draft here hasn't " +
			"ended; exit 125 outside a session or when nothing was queued. Prints `started <run>, job <N>`.",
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
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			tools := newRunTools(root)
			git := &runFX{cwd: cwd}
			if status, err := git.git("status", "--porcelain"); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			} else if status != "" {
				return &ExitError{Code: exitUsage, Msg: "loom flow run: the tree isn't clean:\n" + status}
			}
			if err := checkAgentMode(engineRun); err != nil {
				return err
			}
			out, ok, err := tools.Doctor()
			switch {
			case err != nil:
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			case !ok:
				return &ExitError{Code: exitUsage, Msg: "loom flow run: loom flow conf doctor failed:\n" + failLines(out)}
			}
			plan, err := repoRelative(cwd, here, args[0])
			if err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow run: the plan " + err.Error()}
			}
			raw, fails, err := tools.CheckPlan(plan)
			switch {
			case err != nil:
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			case fails != "":
				return &ExitError{Code: exitUsage, Msg: "loom flow run: loom flow check-plan failed:\n" + strings.TrimSpace(fails)}
			}
			var checked struct {
				Spec    string          `json:"spec"`
				Stories []flowrun.Story `json:"stories"`
			}
			if err := json.Unmarshal(raw, &checked); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: check_plan.py --json: " + err.Error()}
			}
			spec := checked.Spec
			if spec != "" {
				if spec, err = repoRelative(cwd, cwd, spec); err != nil {
					return &ExitError{Code: exitUsage, Msg: "loom flow run: the spec " + err.Error()}
				}
			}
			show, err := tools.Show()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			services, err := tools.Services()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			roster, err := os.ReadFile(filepath.Join(root, flow.RosterFile))
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the roster: " + err.Error()}
			}
			if w := copyWarning(strings.TrimSpace(string(roster))); w != "" {
				fmt.Fprintln(c.ErrOrStderr(), w)
			}
			base, err := git.Head("")
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			text, err := os.ReadFile(plan)
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the plan: " + err.Error()}
			}
			blocks := splitBlocks(show)
			st := &flowrun.State{
				Common: flowrun.Common{
					Schema: flowrun.Schema, Status: flowrun.Running, Plan: plan, Spec: spec, Base: base,
					Start:   time.Now().UTC().Format(time.RFC3339),
					Roster:  strings.TrimSpace(string(roster)), // the file holds the whole line (flow.RosterID)
					Profile: blockLine(blocks["supervisor"], "Profile: "), Memo: map[string]json.RawMessage{},
				},
				DesignStage: designStage(string(text)),
				Part:        partLine(string(text)),
				Budget:      budgetLine(string(text)),
				RecordCopy:  strings.TrimSuffix(blockLine(blocks["supervisor"], "Record copy in the repo: "), "none"),
				Blocks: flowrun.Blocks{Developer: blocks["developer"], Verifier: blocks["verifier"], Reviewer: blocks["reviewer"],
					Supervisor: blocks["supervisor"], DocWriter: blocks["doc-writer"], Services: services},
				Docs:    blocks["doc-writer"] != "", // a flow root from before the doc pass prints no [doc-writer] block
				Stories: checked.Stories,
			}
			// The engine commits these when a gate run leaves only them changed
			// (feedback thread 22); an older flow root prints no such line.
			st.Generated = listedGlobs(blockLine(blocks["supervisor"], "Generated files: "))
			if s := os.Getenv("CLAUDE_CODE_SESSION_ID"); s != "" {
				st.Managers = []string{s}
			}
			unlock, err := lockStarts(dirs, engineRun)
			if err != nil {
				return err
			}
			defer unlock()
			st.ID = planStem(plan)
			for n := 2; ; n++ {
				held, err := stateHeld(dirs, st.ID)
				if err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
				}
				if !held {
					break
				}
				st.ID = fmt.Sprintf("%s-%d", planStem(plan), n)
			}
			path := runStatePath(dirs.runs, st.ID)
			if err := flowrun.Save(path, st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the state: " + err.Error()}
			}
			err = flowDaemon(c, func(d *client) error { return d.queueEngine(st, cwd) })
			if err != nil {
				_ = os.Remove(path)
				return err
			}
			if err := flowrun.Save(path, st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the state: " + err.Error()}
			}
			fmt.Fprintf(c.OutOrStdout(), "started %s, job %d\n", st.ID, st.Engine)
			return nil
		},
	}
}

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

// splitBlocks is `conf show --for supervisor`'s output by its [role]
// headings.
func splitBlocks(show string) map[string]string {
	blocks := map[string]string{}
	var name string
	var body []string
	flush := func() {
		if name != "" {
			blocks[name] = strings.TrimRight(strings.Join(body, "\n"), "\n")
		}
	}
	for _, l := range strings.Split(show, "\n") {
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") {
			flush()
			name, body = strings.Trim(l, "[]"), nil
			continue
		}
		body = append(body, l)
	}
	flush()
	return blocks
}

// blockLine is the value of block's line starting with label, or "".
func blockLine(block, label string) string {
	for _, l := range strings.Split(block, "\n") {
		if v, ok := strings.CutPrefix(l, label); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// listedGlobs is a block line's backticked list (flowconf.py's _listed),
// nil for "none" or no line.
func listedGlobs(v string) []string {
	if v == "" || v == "none" {
		return nil
	}
	var out []string
	for _, item := range strings.Split(v, ", ") {
		if g := strings.TrimSuffix(strings.TrimPrefix(item, "`"), "`"); g != "" {
			out = append(out, g)
		}
	}
	return out
}

// designStage is the text after the plan's first `**Design stage:**`.
func designStage(plan string) string {
	for _, l := range strings.Split(plan, "\n") {
		if v, ok := strings.CutPrefix(l, "**Design stage:**"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// partLine is the plan's **Part:** line before its first story ("2 of 3"),
// "" when it has none: the record copies it (the spec-splitting spec, §7).
func partLine(plan string) string {
	for _, l := range strings.Split(plan, "\n") {
		if strings.HasPrefix(l, "## Story") {
			return ""
		}
		if v, ok := strings.CutPrefix(l, "**Part:**"); ok {
			return strings.TrimSuffix(strings.TrimSpace(v), ".")
		}
	}
	return ""
}

// budgetLine is the plan's **Budget:** line before its first story, after
// its label ("draft $30; run $25 (estimate 2026-11-16)"), "" when it has
// none: the record copies it (plan treatment spec §6).
func budgetLine(plan string) string {
	for _, l := range strings.Split(plan, "\n") {
		if strings.HasPrefix(l, "## Story") {
			return ""
		}
		if v, ok := strings.CutPrefix(l, "**Budget:**"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// activeRunState is the ID of a run in dir that hasn't ended, or "". A
// state it can't read is an error, never passed over.
func activeRunState(dir string) (string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		st, err := flowrun.Load(p)
		if err != nil {
			return "", err
		}
		if !flowrun.Ended(st.Status) {
			return st.ID, nil
		}
	}
	return "", nil
}

// activeDraftState is the ID of a draft in dir that hasn't ended, or "". A
// state it can't read is an error, never passed over.
func activeDraftState(dir string) (string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		st, err := flowdraft.Load(p)
		if err != nil {
			return "", err
		}
		if !flowcore.Ended(st.Status) {
			return st.ID, nil
		}
	}
	return "", nil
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

func newFlowRunEngineCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "engine RUN",
		Short:  "The run's engine, as its run job runs it",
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
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			unlock, err := lockRunState(dirs.runs)
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: another engine has this run, or a command holds its lock: " + err.Error()}
			}
			defer unlock()
			id := args[0]
			st, err := loadRun(dirs.runs, id)
			if err != nil || flowrun.Ended(st.Status) {
				return err
			}
			fx := &runFX{c: c, root: root, conf: dirs.conf, tools: newRunTools(root), agents: dirs.agents, gates: dirs.gates,
				runDir: filepath.Join(dirs.runs, id), statePath: runStatePath(dirs.runs, id), cwd: cwd, plan: st.Plan, spec: st.Spec, base: st.Base, out: c.OutOrStdout()}
			fx.logf("engine for %s", id)
			if err := flowrun.Run(st, fx); err != nil {
				fx.logf("the engine stopped: %v", err)
				if up := (*daemonUpgradedError)(nil); errors.As(err, &up) {
					return up.exit("loom flow run: the engine stopped", "loom flow run resume "+id)
				}
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow run: the engine stopped: %v (loom flow run resume %s carries on)", err, id)}
			}
			if flowrun.Ended(st.Status) {
				fx.writeRecord(st)
				if err := fx.Save(st); err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom flow run: the state: " + err.Error()}
				}
			}
			fx.logf("%s: %s", id, st.Status)
			return nil
		},
	}
}

// writeRecord writes st's record (spec §5.7) and its in-repo copy, and
// keeps its path in st; a failure goes in st.Why.
func (fx *runFX) writeRecord(st *flowrun.State) {
	if err := fx.record(st); err != nil {
		st.Why = "the record: " + err.Error()
		fx.logf("%s", st.Why)
	}
}

func (fx *runFX) record(st *flowrun.State) error {
	cost, err := fx.tools.Costs(st.ID)
	if err != nil {
		cost = "The cost couldn't be read: " + err.Error()
	}
	in := flowrun.RecordInputs{Cost: cost, Models: managerModels(cost)}
	for _, name := range st.Agents {
		run, err := readAgentRun(agentPath(fx.agents, name))
		if err != nil {
			continue // a step that failed before it started has no record
		}
		in.Rules = append(in.Rules, flowrun.AgentRules{Name: name, Role: run.Role, Bytes: run.RulesBytes})
	}
	if b, err := os.ReadFile(filepath.Join(fx.root, flow.RosterFile)); err == nil {
		in.RosterEnd = strings.TrimSpace(string(b))
	}
	if in.Head, err = fx.Head(""); err != nil {
		return err
	}
	commits, err := fx.Commits(st.Base, in.Head)
	if err != nil {
		return err
	}
	in.Commits = len(commits)
	text := flowrun.Record(st, in)
	key, err := fx.tools.Key()
	if err != nil {
		return err
	}
	data, err := flowDataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(data, "records", key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	date := st.Start
	if len(date) >= 10 {
		date = date[:10]
	}
	base := date + "-" + leadingDate.ReplaceAllString(planStem(st.Plan), "")
	// A replay after a crash between the copy's commit and the state's save
	// finds its own record already written: it keeps that one, so the retro
	// does not count the run twice (<name>-2.md).
	committed := st.RecordCopy != "" && fx.recordCommitted(st)
	name := base + ".md"
	for n := 2; ; n++ {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if committed && err == nil && strings.Contains(string(b), "# Run: "+st.ID+"\n") {
			st.Record = filepath.Join(dir, name)
			return nil
		}
		name = fmt.Sprintf("%s-%d.md", base, n)
	}
	path := filepath.Join(dir, name)
	if err := config.AtomicWriteFile(path, []byte(text), 0o600); err != nil {
		return err
	}
	st.Record = path
	if st.RecordCopy != "" {
		if committed {
			return nil // a replay after a crash between that commit and the state's save, whose own record was not found above: the copy is in the repository already
		}
		top, err := fx.git("rev-parse", "--show-toplevel")
		if err != nil {
			return err
		}
		copyDir := filepath.Join(top, st.RecordCopy)
		if err := os.MkdirAll(copyDir, 0o755); err != nil {
			return err
		}
		if err := config.AtomicWriteFile(filepath.Join(copyDir, name), []byte(text), 0o644); err != nil {
			return err
		}
		rel := filepath.ToSlash(filepath.Join(st.RecordCopy, name))
		// git has nothing to commit in an ignored directory, which Commit answers
		// with the current HEAD: say it can't be committed instead of losing the copy.
		ignored, err := fx.git("ls-files", "--others", "--ignored", "--exclude-standard", "--", topPath(rel))
		if err != nil {
			return err
		}
		if ignored != "" {
			return fmt.Errorf("its in-repo copy %s was written, but git ignores it, so it can't be committed (check .gitignore against the profile's paths.records)", rel)
		}
		c, err := fx.Commit(rel, recordSubject(st.ID))
		if err != nil {
			return err
		}
		if c.Refused != "" {
			return fmt.Errorf("its in-repo copy %s was written but not committed: %s", rel, c.Refused)
		}
	}
	return nil
}

// recordSubject is the subject of the engine's commit of run id's record copy.
func recordSubject(id string) string { return "docs(flow): record the run " + id }

// recordCommitted reports whether the run's own commits (State.Base..HEAD)
// already hold the commit of its record's copy: a cancel or an engine that
// crashed between that commit and its save runs record again, and would commit
// a second copy as <name>-2.md. False when git can't say, which writes it.
func (fx *runFX) recordCommitted(st *flowrun.State) bool {
	subjects, err := fx.git("log", "--format=%s", st.Base+"..HEAD")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(subjects, "\n") {
		if line == recordSubject(st.ID) {
			return true
		}
	}
	return false
}

var managersComment = regexp.MustCompile(`<!-- agent-costs-managers (\{.*?\}) -->`)

// managerModels is the models each manager session used, from the costs
// output's managers comment.
func managerModels(cost string) map[string][]string {
	out := map[string][]string{}
	if m := managersComment.FindStringSubmatch(cost); m != nil {
		_ = json.Unmarshal([]byte(m[1]), &out)
	}
	return out
}

func newFlowRunWaitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "wait [RUN]",
		Short: "Wait, with no time cap, until a run parks on a question or ends, and say which",
		Long: "Meant for a background Bash. Exits 0 when the run has parked or ended done or stopped, 1 when it ended " +
			"cancelled or its engine was lost (loom flow run resume carries on), 125 when it can't follow the run. A " +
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
			id, err := latestRun(dirs.runs, optionalArg(args))
			if err != nil {
				return err
			}
			err = rejoin(c, time.Time{}, rejoinFor, reexecOnUpgrade, sayOnStderr(c), func(d *client) error { return d.waitFlowRun(c.OutOrStdout(), dirs.runs, id) })
			var away *outOfReachError
			var up *daemonUpgradedError
			switch {
			case errors.As(err, &away):
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow run: the run goes on, but %v (loom flow run wait %s follows it again)", away, id)}
			case errors.As(err, &up):
				return up.exit("loom flow run", "loom flow run resume "+id)
			}
			return err
		},
	}
}

// waitFlowRun follows run id until it parks or ends, and prints where it stands.
func (d *client) waitFlowRun(out io.Writer, dir, id string) error {
	return d.waitEngine(out, engineRun, id, runView(out, dir, id))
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

// runView is the load function waitEngine and engineLost read run id's state
// in dir with; its stop prints the state to out.
func runView(out io.Writer, dir, id string) func() (engineView, error) {
	return func() (engineView, error) {
		st, err := loadRun(dir, id)
		if err != nil {
			return engineView{}, err
		}
		return engineView{running: st.Status == flowrun.Running, engine: sched.JobID(st.Engine), stop: func() error { return printRunStop(out, st) }}, nil
	}
}

// waitEngine follows the engine of run or draft id (cmd is engineRun or
// engineDraft) until its state parks or ends, and prints where it stands: load
// reads the state afresh each time it is asked.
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
		v, known := jobOf(d.Queue(), engine)
		if !known {
			if v, err = d.awaitJob(engine); err == nil {
				known = true
			} else if !errors.Is(err, errNotReported) {
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow %s: %v (loom flow %s wait %s follows it again)", cmd, err, cmd, id)}
			}
		}
		if known && !v.State.Finished() {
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
		fmt.Fprintln(out, lostEngine(cmd, id, engine, v, known))
		return &ExitError{Code: 1}
	}
}

// liveEngine is the view of the engine job the queue holds, when it hasn't
// ended.
func (d *client) liveEngine(engine int64) (core.JobView, bool) {
	v, ok := jobOf(d.Queue(), sched.JobID(engine))
	return v, ok && !v.State.Finished()
}

// lostEngine is the line for run or draft id (cmd is engineRun or engineDraft)
// whose engine, job engine with view v
// (known: the queue holds it), ended without parking: how it ended and why,
// with the last line its log holds, so a manager doesn't resume into the
// same wall.
func lostEngine(cmd, id string, engine sched.JobID, v core.JobView, known bool) string {
	if !known {
		return fmt.Sprintf("lost %s: the engine (job %d) is no longer in the queue; loom flow %s resume %s carries on", id, engine, cmd, id)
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

// lastLogLine is the last non-empty line of the log at path, read from its
// last logTail bytes and cut to lineLimit characters; "" when there is
// none or it can't be read.
func lastLogLine(path string) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > logTail {
		if _, err := f.Seek(-logTail, io.SeekEnd); err != nil {
			return ""
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if r := []rune(strings.TrimSpace(lines[i])); len(r) > 0 {
			return string(r[:min(len(r), lineLimit)])
		}
	}
	return ""
}

// logTail is how much of a log's end lastLogLine reads, lineLimit how much
// of its line it keeps.
const (
	logTail   = 16 << 10
	lineLimit = 300
)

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
	fmt.Fprintf(out, "answer with: %s (loom flow %s answer %s --from spec|owner < answer)\n", answerTakes(q), cmd, id)
}

// answerTakes is what an answer to q takes, for the words that say so: its
// kind's form, except on the last round of a question the draft engine asked
// in rounds (the flag decide sets), which takes only stop or continue and no
// free text: what `draft answer` refuses is never offered.
func answerTakes(q *flowcore.Question) string {
	if q.Last {
		return flowcore.WordStop + " or " + flowcore.WordContinue
	}
	return flowcore.Takes(q.Kind)
}

// printQuestion prints an open question for `show`: its kind and text on one
// line, what the manager made of it, the paths to read and what an answer
// takes (answerTakes).
func printQuestion(w io.Writer, q *flowcore.Question) {
	fmt.Fprintf(w, "question (%s): %s\n", q.Kind, oneLine(q.Text))
	printAsk(w, q)
	if len(q.Paths) > 0 {
		fmt.Fprintf(w, "read: %s\n", strings.Join(q.Paths, " "))
	}
	fmt.Fprintf(w, "answer with: %s\n", answerTakes(q))
}

// printRunStop prints a parked or ended run, and exits as it stands.
func printRunStop(out io.Writer, st *flowrun.State) error {
	if st.Status == flowrun.Parked && st.Question != nil {
		printParked(out, engineRun, st.ID, st.Question)
		return nil
	}
	done := 0
	for _, s := range st.Stories {
		if s.Row.Status == "done" {
			done++
		}
	}
	fmt.Fprintf(out, "ended %s: %s\nstories: %d of %d\n", st.ID, st.Status, done, len(st.Stories))
	if st.Record != "" {
		fmt.Fprintf(out, "record: %s\n", st.Record)
	}
	if st.Why != "" {
		fmt.Fprintf(out, "note: %s\n", st.Why)
	}
	if st.Status == flowrun.Cancelled {
		return &ExitError{Code: 1}
	}
	return nil
}

func newFlowRunAnswerCmd() *cobra.Command {
	var from, key string
	cmd := &cobra.Command{
		Use:   "answer RUN --from spec|owner [--key KEY] < ANSWER",
		Short: "Answer a parked run's question, on stdin, and queue its engine again",
		Long: "--from says where the answer came from: spec when you settled it without the owner (from the spec, " +
			"the plan or the code), owner when you asked the owner. The run's record counts them. --key answers only " +
			"the question with that key: when the run's open question has another, it refuses and nothing is answered.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			text, err := readAnswer(c, engineRun, from)
			if err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestRun(dirs.runs, args[0])
			if err != nil {
				return err
			}
			unlock, err := lockRunState(dirs.runs)
			if err != nil {
				return err
			}
			defer unlock()
			st, err := loadRun(dirs.runs, id)
			if err != nil {
				return err
			}
			if st.Status != flowrun.Parked || st.Question == nil {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run: %s is %s; only a parked run takes an answer", id, st.Status)}
			}
			if key != "" && st.Question.Key != key {
				return &ExitError{Code: exitUsage, Msg: fmt.Sprintf("loom flow run answer: %s's open question is %s, not %s; nothing was answered", id, st.Question.Key, key)}
			}
			word, err := flowrun.CheckAnswer(st.Question.Kind, string(text))
			if err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow run: " + err.Error()}
			}
			if word == flowrun.WordContinue {
				git := &runFX{cwd: cwd}
				if status, err := git.git("status", "--porcelain"); err != nil || status != "" {
					return &ExitError{Code: exitUsage, Msg: "loom flow run: continue takes a clean tree; this one isn't:\n" + status}
				}
			}
			fx := &runFX{cwd: cwd}
			head := takenHead(fx, st)
			carry := head
			if word == flowrun.WordContinue {
				if carry, err = fx.git("rev-parse", "HEAD"); err != nil {
					return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
				}
			}
			reread, err := rereadStories(fx, st, carry)
			if err != nil {
				return err
			}
			if err := st.Answer(string(text), os.Getenv("CLAUDE_CODE_SESSION_ID"), from, head); err != nil {
				return &ExitError{Code: exitUsage, Msg: "loom flow run: " + err.Error()}
			}
			if head != "" {
				fmt.Fprintf(c.OutOrStdout(), "the run takes HEAD %s with the answer: your commits to its spec and plan\n", shortSHA(head))
			}
			for _, l := range reread {
				fmt.Fprintln(c.OutOrStdout(), l)
			}
			path := runStatePath(dirs.runs, id)
			if err := flowrun.Save(path, st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the state: " + err.Error()}
			}
			if err := flowDaemon(c, func(d *client) error { return d.queueEngine(st, cwd) }); err != nil {
				return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("%v; the answer is kept, and loom flow run resume %s queues the engine", err, id)}
			}
			if err := flowrun.Save(path, st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the state: " + err.Error()}
			}
			fmt.Fprintf(c.OutOrStdout(), "answered %s: engine job %d\n", id, st.Engine)
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "Where the answer came from: spec (settled without the owner) or owner (you asked the owner)")
	cmd.Flags().StringVar(&key, "key", "", "The key of the question this answers: refuse when the run's open question has another")
	return cmd
}

// takenHead is the HEAD a parked run takes with its answer: the manager's
// own commits to the run's spec and plan since the head the engine recorded
// (Question.At), which would otherwise park its next dispatch as tree-moved
// (the first real runs, 2026-11-06). It is "" when HEAD is still that head,
// the tree isn't clean, HEAD doesn't descend from it, a commit touches
// another file, or git can't say: the engine's tree check then asks.
func takenHead(fx *runFX, st *flowrun.State) string {
	if st.Question == nil || st.Question.At == "" {
		return ""
	}
	at := st.Question.At
	head, err := fx.git("rev-parse", "HEAD")
	if err != nil || head == at {
		return ""
	}
	if status, err := fx.git("status", "--porcelain"); err != nil || status != "" {
		return ""
	}
	if ok, err := onlyPlanCommits(fx.git, st.Plan, st.Spec, at, head); err != nil || !ok {
		return ""
	}
	return head
}

// rereadStories re-reads a parked run's stories with check-plan when its
// plan differs between the head the engine parked at (Question.At) and
// carry, the head the run carries on from (the taken head, or HEAD for a
// continue), and moves them (State.Restory): the ranges recorded at start
// would aim every later brief at the wrong lines (feedback thread 14). The
// tree is clean and at carry whenever carry is set, so check-plan reads
// carry's plan. It is the lines to print, or an exit 2 that changes
// nothing when check-plan fails or the stories changed.
func rereadStories(fx *runFX, st *flowrun.State, carry string) ([]string, error) {
	at := st.Question.At
	if carry == "" || at == "" || carry == at {
		return nil, nil
	}
	changed, err := fx.git("diff", "--name-only", at, carry, "--", st.Plan)
	if err != nil {
		return nil, &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
	}
	if changed == "" {
		return nil, nil
	}
	root, err := flowRootOfSession()
	if err != nil {
		return nil, err
	}
	refuse := func(why string) error {
		return &ExitError{Code: exitUsage, Msg: "loom flow run: the plan changed since the question, and " + why + "; the run stays parked, and nothing was answered"}
	}
	stories, fails, err := checkedStories(newRunTools(root), st.Plan)
	switch {
	case err != nil:
		return nil, &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
	case fails != "":
		return nil, refuse("loom flow check-plan fails on it:\n" + strings.TrimSpace(fails) + "\n")
	}
	kept, err := st.Restory(stories)
	if err != nil {
		return nil, refuse(err.Error())
	}
	var now []string
	for _, s := range st.Stories {
		now = append(now, fmt.Sprintf("Story %s %d-%d", s.ID, s.Line, s.End))
	}
	return append([]string{"the plan changed since the question: its stories' plan lines are now " + strings.Join(now, ", ")}, kept...), nil
}

func newFlowRunResumeCmd() *cobra.Command {
	var auto bool
	cmd := &cobra.Command{
		Use:   "resume [RUN] [--auto]",
		Short: "Queue a running run's engine again after it was lost",
		Long: "--auto is the daemon's automatic resume of a lost engine, once per loss: under the run's lock it does nothing, " +
			"and exits 0, when the run isn't running or its engine job hasn't ended; it refuses (exit 2) when the daemon " +
			"already resumed the run and the resumed engine has made no progress since (the engine clears the record of " +
			"the resume on its first save after a step ends); otherwise it queues the engine and records the resume in the run's state.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestRun(dirs.runs, optionalArg(args))
			if err != nil {
				return err
			}
			unlock, err := lockRunState(dirs.runs)
			if err != nil {
				return err
			}
			defer unlock()
			st, err := loadRun(dirs.runs, id)
			if err != nil {
				return err
			}
			return resumeEngine(c, engineRun, id, &st.Common, auto,
				func(d *client) error { return d.queueEngine(st, cwd) },
				func() error { return flowrun.Save(runStatePath(dirs.runs, id), st) })
		},
	}
	cmd.Flags().BoolVar(&auto, "auto", false, "The daemon's automatic resume, once per loss: do nothing for an engine that isn't lost, refuse a run the daemon resumed whose engine has made no progress since")
	return cmd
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
		if v, ok := d.liveEngine(st.Engine); ok {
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
			msg := "loom flow " + cmd + ": the state: " + err.Error()
			// The state names the old, ended engine: a live one it doesn't name would be resumed onto.
			if cerr := d.cancelJobs([]sched.JobID{sched.JobID(st.Engine)}); cerr != nil {
				msg += fmt.Sprintf("; and the engine just queued, job %d, was not cancelled (%v): it may still run, and loom job cancel %d cancels it", st.Engine, cerr, st.Engine)
			}
			return &ExitError{Code: exitNotRun, Msg: msg}
		}
		fmt.Fprintf(c.OutOrStdout(), "resumed %s: engine job %d\n", id, st.Engine)
		return nil
	})
}

func newFlowRunCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel [RUN]",
		Short: "Cancel a run: its engine, its agent run and its gate run, and write its record",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := beginJob(c); err != nil {
				return err
			}
			root, err := flowRootOfSession()
			if err != nil {
				return err
			}
			cwd, _, err := atRepoTop()
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestRun(dirs.runs, optionalArg(args))
			if err != nil {
				return err
			}
			st, err := loadRun(dirs.runs, id)
			if err != nil {
				return err
			}
			if flowrun.Ended(st.Status) {
				fmt.Fprintf(c.OutOrStdout(), "nothing to cancel: %s is %s\n", id, st.Status)
				return nil
			}
			err = flowDaemon(c, func(d *client) error {
				d.events()
				engine := sched.JobID(st.Engine)
				if _, ok := d.liveEngine(int64(engine)); ok {
					if err := d.cancelJobs([]sched.JobID{engine}); err != nil {
						return &ExitError{Code: exitNotRun, Msg: fmt.Sprintf("loom flow run: the engine (job %d) was not cancelled: %v", engine, err)}
					}
					if _, _, err := d.jobWithin(engine, 30*time.Second); err != nil {
						return err
					}
				}
				if n := len(st.Agents); n > 0 && agentRecorded(dirs.agents, st.Agents[n-1]) {
					if _, _, err := d.cancelAgentRun(dirs.agents, st.Agents[n-1]); err != nil {
						return err
					}
				}
				if n := len(st.Gates); n > 0 {
					if r, err := readRun(runPath(dirs.gates, st.Gates[n-1])); err == nil && !r.Ended() {
						if err := d.cancelRun(io.Discard, dirs.gates, st.Gates[n-1]); err != nil {
							return err
						}
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			unlock, err := lockRunState(dirs.runs)
			if err != nil {
				return err
			}
			defer unlock()
			if st, err = loadRun(dirs.runs, id); err != nil {
				return err
			}
			st.Status, st.Question = flowrun.Cancelled, nil
			st.End = time.Now().UTC().Format(time.RFC3339)
			fx := &runFX{c: c, root: root, conf: dirs.conf, tools: newRunTools(root), agents: dirs.agents, gates: dirs.gates,
				runDir: filepath.Join(dirs.runs, id), statePath: runStatePath(dirs.runs, id), cwd: cwd, plan: st.Plan, out: io.Discard}
			fx.writeRecord(st)
			if err := fx.Save(st); err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: the state: " + err.Error()}
			}
			fmt.Fprintf(c.OutOrStdout(), "cancelled %s\n", id)
			if st.Record != "" {
				fmt.Fprintf(c.OutOrStdout(), "record: %s\n", st.Record)
			}
			return nil
		},
	}
}

func newFlowRunShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show [RUN]",
		Short: "Print a run's phase, stories, open question and the step in flight",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			loomErrors(c)
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			id, err := latestRun(dirs.runs, optionalArg(args))
			if err != nil {
				return err
			}
			st, err := loadRun(dirs.runs, id)
			if err != nil {
				return err
			}
			status, lost := st.Status, ""
			if st.Status == flowrun.Running {
				if lost, err = engineLost(c, engineRun, id, runView(io.Discard, dirs.runs, id)); err != nil {
					return err
				}
				if lost != "" {
					status = "lost"
				}
			}
			w := c.OutOrStdout()
			fmt.Fprintf(w, "%s: %s, %s\nplan: %s\n", st.ID, status, st.Phase, st.Plan)
			for _, s := range st.Stories {
				r := s.Row
				status := r.Status
				if status == "" {
					status = "not started"
				}
				if r.Lane != "" && status == "developing" {
					status = "developing (lane)"
				}
				dev := r.Developer
				if dev == "" {
					dev = s.Developer
				}
				fmt.Fprintf(w, "  Story %-4s %-17s %-17s %d commits, findings %d/%d/%d\n", s.ID, status, dev, r.Commits, r.Findings[0], r.Findings[1], r.Findings[2])
			}
			for _, s := range st.Stories {
				if s.Row.Lane != "" && s.Row.Status == "developing" {
					fmt.Fprintf(w, "lane: Story %s at %s\n", s.ID, s.Row.Lane)
				}
			}
			if q := st.Question; q != nil {
				printQuestion(w, q)
			}
			if lost != "" {
				fmt.Fprintln(w, lost)
			} else {
				fmt.Fprintf(w, "engine: job %d\n", st.Engine)
			}
			if name := lastRecordedAgent(dirs.agents, st.Agents); name != "" {
				fmt.Fprintf(w, "last agent run: %s\n", agentRunLine(dirs.agents, name))
			}
			if st.Status == flowrun.Parked {
				// With a lane, the other track's agent may still work while
				// the run is parked (parallel pairs spec §5.4).
				for _, name := range st.Agents {
					if run, err := readAgentRun(agentPath(dirs.agents, name)); err == nil && !run.Ended() {
						fmt.Fprintf(w, "in flight: %s\n", agentRunLine(dirs.agents, name))
					}
				}
			}
			if n := len(st.Gates); n > 0 {
				fmt.Fprintf(w, "last gate run: %s\n", st.Gates[n-1])
			}
			if st.Record != "" {
				fmt.Fprintf(w, "record: %s\n", st.Record)
			}
			return nil
		},
	}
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
// left the queue, asked of the daemon best-effort: "" when the engine runs,
// or when the daemon can't be reached, so show still prints the state without
// one. load reads the state.
func engineLost(c *cobra.Command, cmd, id string, load func() (engineView, error)) (string, error) {
	var line string
	var err error
	_ = withDaemon(c, func(d *client) error {
		d.events()
		var now engineView
		if now, err = load(); err != nil || !now.running || now.engine == 0 {
			return nil // read again under the daemon's view: an engine that has just parked isn't lost
		}
		if v, known := jobOf(d.Queue(), now.engine); !known || v.State.Finished() {
			line = lostEngine(cmd, id, now.engine, v, known)
		}
		return nil
	})
	return line, err
}

func newFlowRunListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List this worktree's runs",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			loomErrors(c)
			dirs, err := openRunDirs()
			if err != nil {
				return err
			}
			defer dirs.cleanup()
			paths, err := filepath.Glob(filepath.Join(dirs.runs, "*.json"))
			if err != nil {
				return &ExitError{Code: exitNotRun, Msg: "loom flow run: " + err.Error()}
			}
			for _, p := range paths {
				st, err := flowrun.Load(p)
				if err != nil {
					fmt.Fprintf(c.OutOrStdout(), "%s: unreadable (%v)\n", filepath.Base(p), err)
					continue
				}
				done := 0
				for _, s := range st.Stories {
					if s.Row.Status == "done" {
						done++
					}
				}
				kind := ""
				if st.Question != nil {
					kind = "  asks: " + st.Question.Kind
				}
				fmt.Fprintf(c.OutOrStdout(), "%s  %s  %s  %d of %d stories%s\n", st.ID, st.Status, st.Phase, done, len(st.Stories), kind)
			}
			return nil
		},
	}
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
