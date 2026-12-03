package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runDraft runs `loom flow draft args…` with stdin.
func runDraft(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	return runDraftCtx(t, context.Background(), stdin, args...)
}

func runDraftCtx(t *testing.T, ctx context.Context, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := newFlowCmd()
	var out, errOut strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append([]string{"draft"}, args...))
	err := cmd.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

// startTools is the fake draft tools whose Drafts makes a real directory
// under root, as flowconf.py does.
type startTools struct {
	*fakeDraftTools
	root string
}

func (s startTools) Drafts(stem string) (string, error) {
	dir := filepath.Join(s.root, stem)
	return dir, os.MkdirAll(dir, 0o700)
}

// draftEnv is what a draft test runs over: the test daemon, the state dir,
// the fake claude's log dir and the draft tools.
type draftEnv struct {
	d      *testDaemon
	state  string
	logDir string
	tools  *startTools
}

// draftState is the path of draft id's state.
func (e *draftEnv) draftState(id string) string {
	return filepath.Join(e.state, "drafts", id+".json")
}

// draftStartFixture is runFixture with the draft's fakes: draft tools whose
// skeleton check passes with the one story of skeletonJSON, a drafts
// directory per plan under the test's own temp dir, an engine job that exits
// at once, and a drafter in the roster. A test replaces draftRun when it
// runs the engine.
func draftStartFixture(t *testing.T) *draftEnv {
	t.Helper()
	d, state, logDir := runFixture(t, runStory("1", "intermediate-dev"))
	addAgentDef(t, "drafter")
	tools := &startTools{fakeDraftTools: &fakeDraftTools{skeleton: skeletonJSON, drafter: "[drafter]\nPrefix: none\n"}, root: t.TempDir()}
	oldTools, oldArgv, oldRun := newDraftTools, draftEngineArgv, draftRun
	newDraftTools = func(string) draftTools { return tools }
	draftEngineArgv = func(string) ([]string, error) { return []string{"true"}, nil }
	t.Cleanup(func() { newDraftTools, draftEngineArgv, draftRun = oldTools, oldArgv, oldRun })
	return &draftEnv{d: d, state: state, logDir: logDir, tools: tools}
}

// addAgentDef adds a plugin agent definition for role to the session's flow
// root, as the roster has one.
func addAgentDef(t *testing.T, role string) {
	t.Helper()
	p := filepath.Join(os.Getenv(flow.EnvRoot), "plugin", "agents", role+".md")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
	require.NoError(t, os.WriteFile(p, []byte("---\nname: "+role+"\nmodel: sonnet\nskills:\n  - flow:habits\n---\n\nYou draft.\n"), 0o600))
}

// endedDraft saves an ended draft state of plan, whose drafts directory is
// dir, started at start.
func endedDraft(t *testing.T, state, id, plan, dir, start string) {
	t.Helper()
	drafts := filepath.Join(state, "drafts")
	require.NoError(t, os.MkdirAll(drafts, 0o700))
	st := &flowdraft.State{Drafts: dir}
	st.Schema, st.ID, st.Status, st.Plan, st.Start = flowdraft.Schema, id, flowcore.Done, plan, start
	require.NoError(t, flowdraft.Save(filepath.Join(drafts, id+".json"), st))
}

// endedRun saves an ended run state with the id.
func endedRun(t *testing.T, state, id string) {
	t.Helper()
	runs := filepath.Join(state, "runs")
	require.NoError(t, os.MkdirAll(runs, 0o700))
	st := &flowrun.State{}
	st.Schema, st.ID, st.Status = flowrun.Schema, id, flowrun.Done
	require.NoError(t, flowrun.Save(filepath.Join(runs, id+".json"), st))
}

func TestFlowDraft_IsASubcommandOfFlow(t *testing.T) {
	sub, _, err := newFlowCmd().Find([]string{"draft", "start"})
	require.NoError(t, err)
	assert.Equal(t, "start", sub.Name())
}

// start writes the whole state from the skeleton and queues the engine as a
// run job named for the draft.
func TestFlowDraft_StartQueuesTheEngineAndWritesTheWholeState(t *testing.T) {
	env := draftStartFixture(t)
	out, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	assert.Equal(t, "started plan-draft, job 1\n", out)
	j := env.d.job(1)
	assert.Equal(t, sched.KindRun, j.Kind, "the engine is a run job")
	assert.Equal(t, "flow draft plan-draft", j.Description)
	assert.Contains(t, env.tools.calls, "skeleton docs/plan.md", "the engine's own skeleton read")

	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, flowdraft.Schema, st.Schema)
	assert.Equal(t, "plan-draft", st.ID)
	assert.Equal(t, flowcore.Running, st.Status)
	assert.Equal(t, "docs/plan.md", st.Plan)
	assert.Equal(t, "docs/spec.md", st.Spec)
	assert.Equal(t, gitIn(t, ".", "rev-parse", "HEAD"), st.Base)
	assert.Equal(t, "loom flow roster 0123456789ab", st.Roster, "the flow root's roster line")
	assert.Equal(t, "/repo/.claude/flow.toml sha256:abcdefabcdef", st.Profile, "the profile line of the supervisor block")
	assert.Equal(t, []string{"m1"}, st.Managers)
	assert.Equal(t, int64(1), st.Engine)
	_, err = time.Parse(time.RFC3339, st.Start)
	assert.NoError(t, err)
	assert.Equal(t, filepath.Join(env.tools.root, "plan"), st.Drafts)
	assert.Equal(t, "2 of 3", st.Part)
	assert.Equal(t, 43.0, st.Budget)
	assert.Equal(t, []flowdraft.Story{{ID: "1", Title: "The core", Tier: "deep", Form: "mechanical", Effort: "xhigh", Markers: []string{"os.Environ()"}, Files: []string{"a.go"}}}, st.Stories,
		"each entry as a story: xhigh for the one that names a landmine marker")
}

// Every refusal is exit 2 (or 125 for a tool or a daemon that can't answer)
// and leaves no state and no job.
func TestFlowDraft_Refusals(t *testing.T) {
	env := draftStartFixture(t)
	jobs := len(env.d.jobs())
	refused := func(why string) {
		t.Helper()
		_, _, err := runDraft(t, "", "start", "docs/plan.md")
		assert.Equal(t, exitUsage, exitCode(t, err), why)
		assert.NoFileExists(t, env.draftState("plan-draft"), why)
		assert.Len(t, env.d.jobs(), jobs, why)
	}

	require.NoError(t, os.WriteFile("dirt.txt", []byte("x"), 0o600))
	refused("a dirty tree")
	require.NoError(t, os.Remove("dirt.txt"))

	// Headless agents can write only in auto or bypassPermissions.
	for _, mode := range []string{"default", "acceptEdits", "plan", "dontAsk", "manual"} {
		setPermissionMode(t, mode)
		refused("permission mode " + mode)
	}
	setPermissionMode(t, "auto")

	env.tools.doctorFails = "FAIL [roster] no drafter\n"
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err), "a failing doctor")
	assert.ErrorContains(t, err, "loom flow draft: loom flow conf doctor failed:\nFAIL [roster] no drafter")
	assert.NotContains(t, err.Error(), "OK: roster")
	assert.NoFileExists(t, env.draftState("plan-draft"))
	assert.Len(t, env.d.jobs(), jobs)
	env.tools.doctorFails = ""

	env.tools.skeletonFails = "FAIL [skeleton] docs/plan.md: Story 2 has no Developer line\n"
	_, _, err = runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: loom flow check-plan --skeleton failed:\nFAIL [skeleton] docs/plan.md: Story 2 has no Developer line")
	env.tools.skeletonFails = ""

	env.tools.skeleton = strings.Replace(skeletonJSON, `"spec": "docs/spec.md"`, `"spec": ""`, 1)
	_, _, err = runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "the plan names no spec")
	env.tools.skeleton = strings.Replace(skeletonJSON, `"spec": "docs/spec.md"`, `"spec": "/etc/hostname"`, 1)
	_, _, err = runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "the spec")
	env.tools.skeleton = skeletonJSON

	_, _, err = runDraft(t, "", "start", "/etc/hostname")
	assert.Equal(t, exitUsage, exitCode(t, err), "a plan outside the repository")
	assert.ErrorContains(t, err, "the plan")
	assert.NoFileExists(t, env.draftState("plan-draft"))
	assert.Len(t, env.d.jobs(), jobs)

	// One engine runs in a worktree: a run that hasn't ended refuses a draft, and a draft that hasn't refuses another.
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	jobs = len(env.d.jobs())
	_, _, err = runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: run plan hasn't ended here (loom flow run show plan)")
	require.NoError(t, os.Remove(filepath.Join(env.state, "runs", "plan.json")))
	out, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	jobs = len(env.d.jobs())
	_, _, err = runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: draft plan-draft hasn't ended here (loom flow draft show plan-draft)")
	assert.Len(t, env.d.jobs(), jobs, "nothing queued")

	t.Setenv("LOOM_FLOW_ROOT", "")
	_, _, err = runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitNotRun, exitCode(t, err), "outside a session")
}

// A draft's id is the first no run state and no draft state holds.
func TestFlowDraft_StartTakesTheFirstIdNoStateHolds(t *testing.T) {
	env := draftStartFixture(t)
	dir := filepath.Join(env.tools.root, "plan")
	out, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	assert.Regexp(t, `^started plan-draft, job \d+\n$`, out)

	endedDraft(t, env.state, "plan-draft", "docs/plan.md", dir, "2026-11-26T10:00:00Z")
	out, _, err = runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	assert.Regexp(t, `^started plan-draft-2, job \d+\n$`, out)

	endedDraft(t, env.state, "plan-draft-2", "docs/plan.md", dir, "2026-11-26T11:00:00Z")
	endedRun(t, env.state, "plan-draft-3")
	out, _, err = runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	assert.Regexp(t, `^started plan-draft-4, job \d+\n$`, out, "a run's state holds plan-draft-3 too")
}

// A drafts directory an ended draft of the plan names is moved aside, kept,
// and said so; the newest of several that name it gives the suffix, and an
// ended draft of another plan names none of the plan's.
func TestFlowDraft_StartMovesAsideTheDraftsOfAnEndedDraft(t *testing.T) {
	env := draftStartFixture(t)
	dir := filepath.Join(env.tools.root, "plan")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "S1.md"), []byte("## Story 1\n"), 0o600))
	endedDraft(t, env.state, "plan-draft", "docs/plan.md", dir, "2026-11-01T00:00:00Z")
	endedDraft(t, env.state, "plan-draft-2", "docs/plan.md", dir, "2026-11-02T00:00:00Z")
	endedDraft(t, env.state, "other-draft", "docs/other.md", dir, "2026-11-03T00:00:00Z")

	out, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	assert.Equal(t, "moved aside the drafts of plan-draft-2: "+dir+" is now "+dir+".plan-draft-2\nstarted plan-draft-3, job 1\n", out)
	kept, err := os.ReadFile(filepath.Join(dir+".plan-draft-2", "S1.md"))
	require.NoError(t, err)
	assert.Equal(t, "## Story 1\n", string(kept), "the earlier draft's files are kept")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "the new draft starts in a fresh directory")
	st, err := flowdraft.Load(env.draftState("plan-draft-3"))
	require.NoError(t, err)
	assert.Equal(t, dir, st.Drafts)
}

// Any other non-empty drafts directory is refused with its files where they
// are: nothing is adopted, deleted or moved.
func TestFlowDraft_StartRefusesADraftsDirectoryNoEndedDraftOfThePlanNames(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, env *draftEnv, dir string)
		want  string
	}{
		{"no state names it", func(*testing.T, *draftEnv, string) {}, "holds files that no ended draft of this plan put there"},
		{"an ended draft of another plan names it", func(t *testing.T, env *draftEnv, dir string) {
			endedDraft(t, env.state, "other-draft", "docs/other.md", dir, "2026-11-01T00:00:00Z")
		}, "holds files that no ended draft of this plan put there"},
		{"an ended draft of the plan names another directory", func(t *testing.T, env *draftEnv, dir string) {
			endedDraft(t, env.state, "plan-draft", "docs/plan.md", dir+"-elsewhere", "2026-11-01T00:00:00Z")
		}, "holds files that no ended draft of this plan put there"},
		{"the directory it would move to exists", func(t *testing.T, env *draftEnv, dir string) {
			endedDraft(t, env.state, "plan-draft", "docs/plan.md", dir, "2026-11-01T00:00:00Z")
			require.NoError(t, os.MkdirAll(dir+".plan-draft", 0o700))
		}, "exists already"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := draftStartFixture(t)
			dir := filepath.Join(env.tools.root, "plan")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "profile.md"), []byte("[drafter]\n"), 0o600))
			c.setup(t, env, dir)
			jobs := len(env.d.jobs())
			states := func() []string {
				entries, err := os.ReadDir(filepath.Join(env.state, "drafts"))
				if errors.Is(err, os.ErrNotExist) { // no state yet: start makes the directory
					return nil
				}
				require.NoError(t, err)
				var names []string
				for _, e := range entries {
					if strings.HasSuffix(e.Name(), ".json") { // the states: start takes drafts.lock before it refuses
						names = append(names, e.Name())
					}
				}
				return names
			}
			before := states()

			_, _, err := runDraft(t, "", "start", "docs/plan.md")
			assert.Equal(t, exitUsage, exitCode(t, err))
			assert.ErrorContains(t, err, c.want)
			if c.want == "holds files that no ended draft of this plan put there" {
				assert.ErrorContains(t, err, "an older draft's")
				assert.NotContains(t, err.Error(), "/flow:draft")
			}
			assert.FileExists(t, filepath.Join(dir, "profile.md"), "the files stay")
			assert.Len(t, env.d.jobs(), jobs, "nothing queued")
			assert.Equal(t, before, states(), "no state written")
		})
	}
}

// A start whose engine can't be queued leaves no state, so the next start
// takes the same id.
func TestFlowDraft_StartWritesNothingWhenTheEngineIsNotQueued(t *testing.T) {
	env := draftStartFixture(t)
	old := submitFlowJob
	submitFlowJob = func(*client, sched.Submit) (sched.JobID, error) { return 0, errors.New("the queue is full") }
	t.Cleanup(func() { submitFlowJob = old })
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: the engine was not queued: the queue is full")
	assert.NoFileExists(t, env.draftState("plan-draft"))

	submitFlowJob = old
	out, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	assert.Regexp(t, `^started plan-draft, job \d+\n$`, out)
}

// sleepingEngine makes the draft's engine a job that runs until it is
// cancelled.
func sleepingEngine() {
	draftEngineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
}

// denySavesAfterSubmit makes the state's directory read-only the moment an
// engine job is queued, so the save that follows the queueing fails.
func denySavesAfterSubmit(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	old := submitFlowJob
	submitFlowJob = func(d *client, sub sched.Submit) (sched.JobID, error) {
		id, err := d.submitJob(sub)
		_ = os.Chmod(dir, 0o500)
		return id, err
	}
	t.Cleanup(func() { submitFlowJob = old; _ = os.Chmod(dir, 0o700) })
}

// A state that can't be saved once the engine is queued must not leave that
// engine running unnamed: it is cancelled, and the error says so.
func TestFlowDraft_StartCancelsTheEngineItQueuedWhenTheStateIsNotSaved(t *testing.T) {
	env := draftStartFixture(t)
	sleepingEngine()
	denySavesAfterSubmit(t, filepath.Join(env.state, "drafts"))
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: the state:")
	assert.ErrorContains(t, err, "the engine just queued, job 1, was cancelled; loom flow draft resume plan-draft queues it again")
	assert.Equal(t, sched.Cancelled, env.d.waitFinished(t, 1).State, "the queued engine does not run on")
}

// engineDispatchesADrafter replaces draftRun with a stand-in for the engine
// that dispatches one drafter agent run through the engine's effects, as the
// engine's first step does, and records the report's status.
func engineDispatchesADrafter(t *testing.T) *string {
	t.Helper()
	status := new(string)
	draftRun = func(st *flowdraft.State, fx flowdraft.Effects) error {
		r, err := fx.Agent("", st.ID+"-s1-draft1", "drafter", "high", "Draft Story 1.", flowcore.Scope{})
		if err != nil {
			return err
		}
		*status = r.Status
		return nil
	}
	return status
}

// The engine runs flowdraft.Run over the draft's own state and effects, under
// drafts.lock for its life, with the mark its jobs carry set to its own job.
func TestFlowDraft_EngineRunsTheDraftsEngineUnderItsLock(t *testing.T) {
	env := draftStartFixture(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	old := runLockWait
	runLockWait = 100 * time.Millisecond
	t.Cleanup(func() { runLockWait = old })
	t.Setenv(sched.EnvJob, "7") // as the shim sets it for the engine's job
	drafts := filepath.Join(env.state, "drafts")

	var seen struct {
		calls   int
		fx      *draftFX
		id      string
		marked  string
		lockErr error
	}
	draftRun = func(st *flowdraft.State, fx flowdraft.Effects) error {
		seen.calls++
		seen.fx, _ = fx.(*draftFX)
		seen.id, seen.marked = st.ID, os.Getenv(envFlowRun)
		unlock, err := lockDraftState(drafts)
		if err == nil {
			unlock()
		}
		seen.lockErr = err
		st.Status = flowcore.Done
		return nil
	}
	out, _, err := runDraft(t, "", "engine", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, 1, seen.calls)
	assert.Equal(t, "plan-draft", seen.id)
	assert.Equal(t, "7", seen.marked, "the engine marks its jobs with its own")
	assert.Error(t, seen.lockErr, "drafts.lock is held while the engine runs")
	require.NotNil(t, seen.fx)
	assert.Equal(t, "docs/plan.md", seen.fx.plan)
	assert.Equal(t, "docs/spec.md", seen.fx.spec)
	assert.Equal(t, gitIn(t, ".", "rev-parse", "HEAD"), seen.fx.base)
	assert.Equal(t, filepath.Join(env.tools.root, "plan"), seen.fx.drafts)
	assert.Equal(t, env.draftState("plan-draft"), seen.fx.statePath)
	assert.Contains(t, out, "plan-draft: done")
	unlock, err := lockDraftState(drafts)
	require.NoError(t, err, "released when the engine ends")
	unlock()
}

// The engine's agent runs carry the mark of its job, which a pause of the
// session spares.
func TestFlowDraft_MarksItsJobs(t *testing.T) {
	env := draftStartFixture(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	t.Setenv(sched.EnvJob, "1")
	status := engineDispatchesADrafter(t)
	out, _, err := runDraft(t, "", "engine", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, "DONE", *status, "the drafter ran and reported")
	assert.Equal(t, "1", jobEnv(t, env.logDir, "0.env")[envFlowRun], "an agent of the draft carries the draft's job")
}

// An ended draft is left alone, an unknown one is exit 125, and a lock
// another engine or command holds is refused without running anything.
func TestFlowDraft_EngineRefusals(t *testing.T) {
	env := draftStartFixture(t)
	calls := 0
	draftRun = func(*flowdraft.State, flowdraft.Effects) error { calls++; return nil }
	old := runLockWait
	runLockWait = 100 * time.Millisecond
	t.Cleanup(func() { runLockWait = old })

	_, _, err := runDraft(t, "", "engine", "plan-draft")
	assert.Equal(t, exitNotRun, exitCode(t, err), "no such draft")

	saveDraftState(t, env.state, "plan-draft", flowcore.Done)
	out, _, err := runDraft(t, "", "engine", "plan-draft")
	require.NoError(t, err, out)
	assert.Zero(t, calls, "an ended draft is not run again")

	saveDraftState(t, env.state, "plan-draft", flowcore.Running)
	unlock, err := lockDraftState(filepath.Join(env.state, "drafts"))
	require.NoError(t, err)
	_, _, err = runDraft(t, "", "engine", "plan-draft")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "another engine has this draft, or a command holds its lock")
	assert.Zero(t, calls, "nothing ran under another's lock")
	unlock()
	_, _, err = runDraft(t, "", "engine", "plan-draft")
	require.NoError(t, err)
	assert.Equal(t, 1, calls, "a running draft is run once the lock is free")
}

// An engine that stops says how to carry on, and leaves the state as it is.
func TestFlowDraft_EngineStopsWithTheResumeHint(t *testing.T) {
	env := draftStartFixture(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	draftRun = func(*flowdraft.State, flowdraft.Effects) error { return errors.New("boom") }
	_, _, err = runDraft(t, "", "engine", "plan-draft")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: the engine stopped: boom (loom flow draft resume plan-draft carries on)")
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, flowcore.Running, st.Status)

	draftRun = func(st *flowdraft.State, _ flowdraft.Effects) error { st.Status = flowcore.Parked; return nil }
	out, _, err := runDraft(t, "", "engine", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "plan-draft: parked", "a parked draft is not an error")
}

// parkedDraft parks the draft on q, as its engine does, starting the draft
// when none is saved yet.
func parkedDraft(t *testing.T, env *draftEnv, q flowcore.Question) {
	t.Helper()
	if _, err := os.Stat(env.draftState("plan-draft")); err != nil {
		_, _, err := runDraft(t, "", "start", "docs/plan.md")
		require.NoError(t, err)
	}
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	st.Status, st.Question = flowcore.Parked, &q
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
}

func mustLoadDraft(t *testing.T, env *draftEnv) *flowdraft.State {
	t.Helper()
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	return st
}

func settleQuestion(key string) flowcore.Question {
	return flowcore.Question{Key: key, Kind: flowcore.KindSettle, Story: "1", Text: "Which colour?"}
}

// An answer is recorded in the memo under the question's key and in the
// answers, from the session and the source it names, with no HEAD, and the
// engine is queued again.
func TestFlowDraft_AnswerRecordsItAndQueuesTheEngineAgain(t *testing.T) {
	env := draftStartFixture(t)
	parkedDraft(t, env, settleQuestion("settle:1"))
	// HEAD moves while the draft is parked, as a manager session's commit to the spec would.
	require.NoError(t, os.WriteFile(filepath.Join("docs", "spec.md"), []byte("# A spec, amended\n"), 0o600))
	gitIn(t, ".", "commit", "-q", "-am", "docs: the owner's answer")

	out, _, err := runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "owner", "--key=settle:1")
	require.NoError(t, err, out)
	assert.Regexp(t, `^answered plan-draft: engine job \d+\n$`, out)
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, flowcore.Running, st.Status)
	assert.Nil(t, st.Question)
	assert.Equal(t, int64(2), st.Engine, "a second engine job")
	require.Len(t, st.Answers, 1)
	assert.Equal(t, "Blue.", st.Answers[0].Answer)
	assert.Equal(t, flowcore.FromOwner, st.Answers[0].From)
	assert.Equal(t, "m1", st.Answers[0].Session)
	assert.Equal(t, "settle:1", st.Answers[0].Key)
	assert.Empty(t, st.Answers[0].Head, "the draft takes no HEAD with an answer: its own tree check takes it")
	assert.JSONEq(t, `"Blue."`, string(st.Memo["q:settle:1"]))
	assert.NotContains(t, st.Memo, "took:settle:1")
}

// The refusals are exit 2 and answer nothing: the state stays parked.
func TestFlowDraft_AnswerRefusals(t *testing.T) {
	env := draftStartFixture(t)
	parkedDraft(t, env, settleQuestion("settle:1"))
	stillParked := func(why string) {
		t.Helper()
		st, err := flowdraft.Load(env.draftState("plan-draft"))
		require.NoError(t, err)
		assert.Equal(t, flowcore.Parked, st.Status, why)
		assert.Empty(t, st.Answers, why)
	}

	_, _, err := runDraft(t, "x", "answer", "plan-draft")
	assert.Equal(t, exitUsage, exitCode(t, err), "an answer without --from")
	_, _, err = runDraft(t, "x", "answer", "plan-draft", "--from", "manager")
	assert.Equal(t, exitUsage, exitCode(t, err), "--from takes spec or owner")
	_, _, err = runDraft(t, "  \n", "answer", "plan-draft", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "an empty answer")
	_, _, err = runDraft(t, strings.Repeat("x", 48<<10+1), "answer", "plan-draft", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "an answer over 48 KiB")
	_, _, err = runDraft(t, "retry", "answer", "plan-draft", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "a word a settle question doesn't take")
	_, _, err = runDraft(t, "x", "answer", "other-draft", "--from", "spec")
	assert.Equal(t, exitNotRun, exitCode(t, err), "no draft of that name")
	stillParked("a refused answer")

	_, _, err = runDraft(t, "Blue.", "answer", "plan-draft", "--from", "owner", "--key", "ctx:step:1:1")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow draft answer: plan-draft's open question is settle:1, not ctx:step:1:1; nothing was answered")
	stillParked("a question the sender didn't see")

	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	st.Status = flowcore.Running
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
	_, _, err = runDraft(t, "Blue.", "answer", "plan-draft", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "an answer to a draft that isn't parked")
	assert.ErrorContains(t, err, "plan-draft is running; only a parked draft takes an answer")
}

// A question whose Last flag is set (the engine's fifth round of a question it
// asked in rounds) takes exactly stop or continue, whatever its kind takes,
// and refuses all else; the same text goes to a question without the flag, even
// when its key ends in a round's number, as a redrafted story's needs-context
// question does (Track.Settle keys it ctx:<step>:<pass>).
func TestFlowDraft_AnswerOnTheLastRoundTakesOnlyStopOrContinue(t *testing.T) {
	env := draftStartFixture(t)
	last := func(q flowcore.Question) flowcore.Question { q.Last = true; return q }
	for _, c := range []struct {
		name string
		q    flowcore.Question
		text string
		ok   bool
	}{
		{"a decision on the last round of a settle", last(settleQuestion("settle:5")), "Blue.", false},
		{"a decision on the last round of a form", last(flowcore.Question{Key: "form:2:5", Kind: flowcore.KindForm, Text: "t"}), "Blue.", false},
		{"full on the last round of a form", last(flowcore.Question{Key: "form:2:5", Kind: flowcore.KindForm, Text: "t"}), "full", false},
		{"text on the last round of a needs-context", last(flowcore.Question{Key: "ctx:s:1:5", Kind: flowcore.KindNeedsContext, Text: "t"}), "Blue.", false},
		{"text on the last round of a design-finding", last(flowcore.Question{Key: "spec:K1:5", Kind: flowcore.KindDesignFinding, Text: "t"}), "Blue.", false},
		{"accept on the last round of a design-finding", last(flowcore.Question{Key: "spec:K1:5", Kind: flowcore.KindDesignFinding, Text: "t"}), "accept", false},
		{"stop on the last round of a settle", last(settleQuestion("settle:5")), "stop", true},
		{"continue on the last round of a settle", last(settleQuestion("settle:5")), "continue", true},
		{"stop on the last round of a needs-context", last(flowcore.Question{Key: "ctx:s:1:5", Kind: flowcore.KindNeedsContext, Text: "t"}), "stop", true},
		{"continue on the last round of a needs-context", last(flowcore.Question{Key: "ctx:s:1:5", Kind: flowcore.KindNeedsContext, Text: "t"}), "continue", true},
		{"continue on the last round of a design-finding", last(flowcore.Question{Key: "spec:K1:5", Kind: flowcore.KindDesignFinding, Text: "t"}), "continue", true},
		{"a decision on the fourth round", settleQuestion("settle:4"), "Blue.", true},
		{"a decision on the first round", settleQuestion("settle:1"), "Blue.", true},
		{"text on a ctx:<step>:5 question that is no round", flowcore.Question{Key: "ctx:s:5", Kind: flowcore.KindNeedsContext, Text: "t"}, "Blue.", true},
		{"text on a settle that ends :5 and is no round", settleQuestion("settle:5"), "Blue.", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			parkedDraft(t, env, c.q)
			out, _, err := runDraft(t, c.text, "answer", "plan-draft", "--from", "owner")
			st, lerr := flowdraft.Load(env.draftState("plan-draft"))
			require.NoError(t, lerr)
			if c.ok {
				require.NoError(t, err, out)
				assert.Equal(t, flowcore.Running, st.Status)
				return
			}
			assert.Equal(t, exitUsage, exitCode(t, err))
			assert.ErrorContains(t, err, "the last round")
			assert.ErrorContains(t, err, "nothing was answered")
			assert.Equal(t, flowcore.Parked, st.Status, "the draft stays parked")
		})
	}
}

// continue on a tree-moved question takes a tree whose only change is the
// plan file, which a draft modifies throughout; any other path refuses it. A
// continue on another kind looks at no path.
func TestFlowDraft_AnswerContinueLooksPastThePlanFile(t *testing.T) {
	env := draftStartFixture(t)
	parkedDraft(t, env, flowcore.Question{Key: "tree:p-draft-s1-draft1", Kind: flowcore.KindTreeMoved, Text: "moved"})
	require.NoError(t, os.WriteFile(filepath.Join("docs", "plan.md"), []byte("# A plan, edited by the manager\n"), 0o600))
	require.NoError(t, os.WriteFile("dirt.txt", []byte("x"), 0o600))

	_, _, err := runDraft(t, "continue", "answer", "plan-draft", "--from", "owner")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "continue takes a tree whose only change is the plan file")
	assert.ErrorContains(t, err, "dirt.txt")
	assert.NotContains(t, err.Error(), "docs/plan.md", "the plan file is no stray")
	assert.Equal(t, flowcore.Parked, mustLoadDraft(t, env).Status)
	out, _, err := runDraft(t, "stop", "answer", "plan-draft", "--from", "owner")
	require.NoError(t, err, out)

	// Only the plan changed: a draft's own edit doesn't refuse continue.
	require.NoError(t, os.Remove("dirt.txt"))
	parkedDraft(t, env, flowcore.Question{Key: "tree:x", Kind: flowcore.KindTreeMoved, Text: "moved"})
	out, _, err = runDraft(t, "continue", "answer", "plan-draft", "--from", "owner")
	require.NoError(t, err, out)
	assert.Regexp(t, `^answered plan-draft: engine job \d+\n$`, out)

	// Another kind's continue (the skeleton edited by hand) looks at no path.
	parkedDraft(t, env, settleQuestion("settle:1"))
	require.NoError(t, os.WriteFile("dirt.txt", []byte("x"), 0o600))
	out, _, err = runDraft(t, "continue", "answer", "plan-draft", "--from", "owner")
	require.NoError(t, err, out)
}

// An engine that can't be queued leaves the answer kept, and says how to
// queue the engine.
func TestFlowDraft_AnswerKeepsItWhenTheEngineIsNotQueued(t *testing.T) {
	env := draftStartFixture(t)
	parkedDraft(t, env, settleQuestion("settle:1"))
	old := submitFlowJob
	submitFlowJob = func(*client, sched.Submit) (sched.JobID, error) { return 0, errors.New("the queue is full") }
	t.Cleanup(func() { submitFlowJob = old })
	_, _, err := runDraft(t, "Blue.", "answer", "plan-draft", "--from", "owner")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "the answer is kept, and loom flow draft resume plan-draft queues the engine")
	st, lerr := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, lerr)
	assert.Equal(t, flowcore.Running, st.Status, "the answer is saved")
	assert.Len(t, st.Answers, 1)
}

// A state that can't be saved once the engine is queued again leaves no engine
// running that the state doesn't name: it is cancelled, and the error says so.
func TestFlowDraft_AnswerCancelsTheEngineItQueuedWhenTheStateIsNotSaved(t *testing.T) {
	env := draftStartFixture(t)
	parkedDraft(t, env, settleQuestion("settle:1")) // starts the draft: job 1, which ends at once
	env.d.waitFinished(t, 1)
	sleepingEngine()
	denySavesAfterSubmit(t, filepath.Join(env.state, "drafts"))
	_, _, err := runDraft(t, "Blue.", "answer", "plan-draft", "--from", "owner")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: the state:")
	assert.ErrorContains(t, err, "the engine just queued, job 2, was cancelled; loom flow draft resume plan-draft queues it again")
	assert.Equal(t, sched.Cancelled, env.d.waitFinished(t, 2).State, "the queued engine does not run on")
}

// A draft whose engine ended without parking is lost: resume queues it again
// and says so; a plain resume refuses a draft that is parked or whose engine
// is still running.
func TestFlowDraft_ResumeQueuesALostEngine(t *testing.T) {
	env := draftStartFixture(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md") // job 1 is `true`, which ends at once
	require.NoError(t, err)
	env.d.waitFinished(t, 1)

	out, _, err := runDraft(t, "", "resume", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan-draft: engine job 2\n", out)
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, int64(2), st.Engine)
	assert.False(t, st.AutoResumed, "a plain resume is not the daemon's")

	draftEngineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	env.d.waitFinished(t, 2)
	out, _, err = runDraft(t, "", "resume", "plan-draft")
	require.NoError(t, err, out)
	env.d.waitLog(t, 3, "up")
	_, _, err = runDraft(t, "", "resume", "plan-draft")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: the engine of plan-draft is job 3, which hasn't ended")

	st, err = flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	st.Status = flowcore.Parked
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
	_, _, err = runDraft(t, "", "resume", "plan-draft")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: plan-draft is parked; resume queues the engine of a running draft (a parked one takes loom flow draft answer)")

	_, _, err = runDraft(t, "", "cancel", "plan-draft") // ends the sleeping engine job
	require.NoError(t, err)
}

// --auto is the daemon's resume, once per loss: it does nothing, exit 0, for
// an engine that isn't lost, and refuses (exit 2) a draft it resumed whose
// engine has made no progress since.
func TestFlowDraft_ResumeAutoIsOncePerLoss(t *testing.T) {
	notLost := "loom flow draft resume: plan-draft's engine is not lost; nothing was resumed\n"
	env := draftStartFixture(t)
	draftEngineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	env.d.waitLog(t, 1, "up")
	out, _, err := runDraft(t, "", "resume", "plan-draft", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, notLost, out, "an engine that runs is not lost")
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, int64(1), st.Engine, "no second engine")
	assert.False(t, st.AutoResumed)

	_, _, err = runDraft(t, "", "cancel", "plan-draft") // ends the sleeping engine job
	require.NoError(t, err)
	env.d.waitFinished(t, 1)
	st, err = flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	st.Status, st.End = flowcore.Running, "" // lost: running, with an engine that ended
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
	draftEngineArgv = func(string) ([]string, error) { return []string{"true"}, nil }

	out, _, err = runDraft(t, "", "resume", "plan-draft", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan-draft: engine job 2\n", out)
	st, err = flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.True(t, st.AutoResumed, "recorded with the save that follows the queueing")
	env.d.waitFinished(t, 2) // the resumed engine ended without progress: lost again

	_, _, err = runDraft(t, "", "resume", "plan-draft", "--auto")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow draft resume: the daemon already resumed plan-draft once")
	out, _, err = runDraft(t, "", "resume", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan-draft: engine job 3\n", out, "the owner's resume still works")

	st, err = flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	st.Status = flowcore.Parked
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
	out, _, err = runDraft(t, "", "resume", "plan-draft", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, notLost, out, "a parked draft is not lost")
}

// Cancel stops the engine and every agent run in flight, marks the draft
// cancelled with an end time, and leaves the drafts and the plan file as they
// are; a step with no record is skipped and a run that ended is left alone.
func TestFlowDraft_CancelStopsTheEngineAndEveryAgentRun(t *testing.T) {
	env := draftStartFixture(t)
	draftEngineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil }
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	env.d.waitLog(t, 1, "up")
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	agents := filepath.Join(env.state, "agents")
	save := func(name, status string) {
		require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: name, Role: "drafter",
			Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: status}))
	}
	save("plan-draft-s1-draft1", flowrun.AgentRunning)
	save("plan-draft-s2-draft1", flowrun.AgentRunning)
	save("plan-draft-s3-draft1", "DONE")
	st.Agents = []string{"plan-draft-s1-draft1", "plan-draft-s2-draft1", "plan-draft-s3-draft1", "plan-draft-mgr-aa-1"}
	st.Question = &flowcore.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "q"}
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
	require.NoError(t, os.WriteFile(filepath.Join(st.Drafts, "S1.md"), []byte("## Story 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join("docs", "plan.md"), []byte("# A plan, edited by the manager\n"), 0o600))

	out, _, err := runDraft(t, "", "cancel", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, "cancelled plan-draft\n", out)
	assert.Equal(t, sched.Cancelled, env.d.waitFinished(t, 1).State, "the engine job was cancelled")
	got, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, flowcore.Cancelled, got.Status)
	assert.Nil(t, got.Question)
	assert.NotEmpty(t, got.End)
	for _, name := range []string{"plan-draft-s1-draft1", "plan-draft-s2-draft1"} {
		rec, err := flowrun.LoadAgent(agents, name)
		require.NoError(t, err)
		assert.Equal(t, flowrun.AgentCancelled, rec.Status, name)
	}
	rec, err := flowrun.LoadAgent(agents, "plan-draft-s3-draft1")
	require.NoError(t, err)
	assert.Equal(t, "DONE", rec.Status, "a run that ended is left as it is")
	kept, err := os.ReadFile(filepath.Join(st.Drafts, "S1.md"))
	require.NoError(t, err)
	assert.Equal(t, "## Story 1\n", string(kept), "the drafts stay")
	plan, err := os.ReadFile(filepath.Join("docs", "plan.md"))
	require.NoError(t, err)
	assert.Equal(t, "# A plan, edited by the manager\n", string(plan), "and the plan file")

	out, _, err = runDraft(t, "", "cancel", "plan-draft")
	require.NoError(t, err)
	assert.Equal(t, "nothing to cancel: plan-draft is cancelled\n", out)
	_, _, err = runDraft(t, "", "cancel", "other-draft")
	assert.Equal(t, exitNotRun, exitCode(t, err), "no such draft")
}

// slowDyingEngine makes the draft's engine a job that, on the SIGTERM of a
// cancel, says "term" and then waits for the file the test makes before it
// exits: the window in which a live engine still changes the state.
func slowDyingEngine(t *testing.T) (release string) {
	t.Helper()
	release = filepath.Join(t.TempDir(), "release")
	script := `trap 'echo term; while [ ! -e "$1" ]; do sleep 0.1; done; exit 0' TERM; echo up; while :; do sleep 0.1; done`
	draftEngineArgv = func(string) ([]string, error) { return []string{"sh", "-c", script, "sh", release}, nil }
	return release
}

// An agent the engine starts while its job is being cancelled is in the state
// the engine saved, not in the one cancel first read: it is cancelled too.
func TestFlowDraft_CancelStopsAnAgentTheEngineStartedWhileItWasDying(t *testing.T) {
	env := draftStartFixture(t)
	release := slowDyingEngine(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	env.d.waitLog(t, 1, "up")
	agents := filepath.Join(env.state, "agents")

	done := make(chan error, 1)
	go func() {
		_, _, err := runDraft(t, "", "cancel", "plan-draft")
		done <- err
	}()
	env.d.waitLog(t, 1, "term")
	// The engine is still alive: it records a new step's run and saves the state, as a forked track does.
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-draft-s9-draft1", Role: "drafter",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	editDraft(t, env, func(st *flowdraft.State) { st.Agents = append(st.Agents, "plan-draft-s9-draft1") })
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	require.NoError(t, <-done)

	rec, err := flowrun.LoadAgent(agents, "plan-draft-s9-draft1")
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentCancelled, rec.Status, "the run started after cancel's first read is cancelled too")
	assert.Equal(t, flowcore.Cancelled, mustLoadDraft(t, env).Status)
}

// A draft that ends on its own while cancel waits for its engine is left as it
// ended: cancel says there was nothing to cancel.
func TestFlowDraft_CancelLeavesADraftThatEndedWhileItWaited(t *testing.T) {
	env := draftStartFixture(t)
	release := slowDyingEngine(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	env.d.waitLog(t, 1, "up")

	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, _, err := runDraft(t, "", "cancel", "plan-draft")
		done <- result{out, err}
	}()
	env.d.waitLog(t, 1, "term")
	editDraft(t, env, func(st *flowdraft.State) { st.Status, st.End = flowcore.Done, "2026-11-26T12:00:00Z" })
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	r := <-done
	require.NoError(t, r.err, r.out)

	assert.Equal(t, "nothing to cancel: plan-draft is done\n", r.out)
	got := mustLoadDraft(t, env)
	assert.Equal(t, flowcore.Done, got.Status, "not overwritten as cancelled")
	assert.Equal(t, "2026-11-26T12:00:00Z", got.End, "and its end time kept")
}

// editDraft starts a draft when none is saved yet and applies edit to its
// state.
func editDraft(t *testing.T, env *draftEnv, edit func(st *flowdraft.State)) {
	t.Helper()
	if _, err := os.Stat(env.draftState("plan-draft")); err != nil {
		_, _, err := runDraft(t, "", "start", "docs/plan.md")
		require.NoError(t, err)
	}
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	edit(st)
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
}

// wait prints a parked draft's question as the run's wait does, and the
// answer command that takes it.
func TestFlowDraft_WaitPrintsAParkedQuestion(t *testing.T) {
	env := draftStartFixture(t)
	editDraft(t, env, func(st *flowdraft.State) {
		st.Status = flowcore.Parked
		st.Question = &flowcore.Question{Key: "settle:5", Kind: flowcore.KindSettle, Story: "1", Text: "Which colour?\n",
			Ask: "Blue or green?", Reading: "§3 says blue", Recommend: "blue", Paths: []string{"docs/spec.md"}}
	})
	out, _, err := runDraft(t, "", "wait", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, "parked plan-draft: settle (story 1)\nWhich colour?\n"+
		"ask: Blue or green?\nreading: §3 says blue\nrecommend: blue\nread: docs/spec.md\n"+
		"answer with: "+flowcore.Takes(flowcore.KindSettle)+" (loom flow draft answer plan-draft --from spec|owner < answer)\n", out)
}

// The last round of a question (its Last flag) takes only stop or continue,
// and `wait`, `show` and the parked line say so, as `answer` enforces it: the
// kind's form (a decision, free text) is offered only to a question without
// the flag.
func TestFlowDraft_WaitAndShowOfALastRoundOfferOnlyStopOrContinue(t *testing.T) {
	env := draftStartFixture(t)
	park := func(last bool) {
		editDraft(t, env, func(st *flowdraft.State) {
			st.Status = flowcore.Parked
			st.Question = &flowcore.Question{Key: "settle:5", Kind: flowcore.KindSettle, Story: "1", Text: "Which colour?\n", Last: last}
		})
	}

	park(true)
	out, _, err := runDraft(t, "", "wait", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answer with: stop or continue (loom flow draft answer plan-draft --from spec|owner < answer)\n")
	assert.NotContains(t, out, "a decision", "no free text is offered on the last round")
	out, _, err = runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answer with: stop or continue\n")
	assert.NotContains(t, out, "a decision")

	park(false)
	out, _, err = runDraft(t, "", "wait", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answer with: "+flowcore.Takes(flowcore.KindSettle)+" (loom flow draft answer plan-draft")
	out, _, err = runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answer with: "+flowcore.Takes(flowcore.KindSettle)+"\n", "a question without the flag keeps its kind's form")
}

// wait on an ended draft prints how it ended, how many stories were drafted
// and the summary; a cancelled one exits 1.
func TestFlowDraft_WaitPrintsHowTheDraftEnded(t *testing.T) {
	env := draftStartFixture(t)
	editDraft(t, env, func(st *flowdraft.State) {
		st.Status, st.Why = flowcore.Done, "a note"
		st.Stories[0].Row.Drafted = true
		st.Summary = flowdraft.Summary{Drafted: 1, USD: 3.5, Sources: []flowdraft.SourceCount{{Source: flowdraft.SourceSkeleton, Found: 2, Closed: 1, Fixed: 1}}}
	})
	text := strings.TrimRight(flowdraft.SummaryText(mustLoadDraft(t, env)), "\n")
	require.NotEmpty(t, text, "the summary of a draft that has ended says something")

	out, _, err := runDraft(t, "", "wait", "plan-draft")
	require.NoError(t, err, out)
	assert.Equal(t, "ended plan-draft: done\nstories: 1 of 1 drafted\nnote: a note\n"+text+"\n", out)

	editDraft(t, env, func(st *flowdraft.State) { st.Status = flowcore.Cancelled })
	out, _, err = runDraft(t, "", "wait", "plan-draft")
	assert.Equal(t, 1, exitCode(t, err), out)
	assert.Contains(t, out, "ended plan-draft: cancelled\nstories: 1 of 1 drafted\n")
}

// A draft whose engine job ended without parking is lost: wait says so, with
// the command that carries on, and exits 1.
func TestFlowDraft_WaitSaysALostEngineIsLost(t *testing.T) {
	draftStartFixture(t)
	_, _, err := runDraft(t, "", "start", "docs/plan.md") // job 1 ends at once
	require.NoError(t, err)
	out, _, err := runDraft(t, "", "wait", "plan-draft")
	assert.Equal(t, 1, exitCode(t, err), out)
	assert.Equal(t, "lost plan-draft: the engine (job 1) ended done without parking; loom flow draft resume plan-draft carries on\n", out)
}

// show prints the phase, a row a story, the open question, the engine (or its
// loss), the agent runs in flight and, once the draft has ended, the summary.
func TestFlowDraft_ShowPrintsTheRowsTheQuestionAndTheStepInFlight(t *testing.T) {
	env := draftStartFixture(t)
	agents := filepath.Join(env.state, "agents")
	require.NoError(t, os.MkdirAll(agents, 0o700)) // no command has made it yet
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-draft-s1-draft1", Role: "drafter",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	editDraft(t, env, func(st *flowdraft.State) {
		st.Phase = "drafting 0 of 1"
		st.Agents = []string{"plan-draft-s1-draft1", "plan-draft-mgr-aa-1"}
		st.Stories[0].Row = flowdraft.Row{Drafted: true, Settled: 2, Findings: 1, Review: "findings", Fixer: "plan-draft-s1-fix1"}
		st.Question = &flowcore.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "Which colour?\nOr green?", Ask: "Blue or green?"}
	})
	env.d.waitFinished(t, 1) // the engine job ended: the draft is lost

	out, _, err := runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, out)
	want := "plan-draft: lost, drafting 0 of 1\nplan: docs/plan.md\n" +
		"  Story 1    drafted     deep  mechanical settled 2, findings 1, plan review findings, fixer plan-draft-s1-fix1\n" +
		"question (settle): Which colour? Or green?\nask: Blue or green?\nanswer with: " + flowcore.Takes(flowcore.KindSettle) + "\n" +
		"lost plan-draft: the engine (job 1) ended done without parking; loom flow draft resume plan-draft carries on\n" +
		"last agent run: plan-draft-s1-draft1 (job 7)\nin flight: plan-draft-s1-draft1 (job 7)\n"
	assert.Equal(t, want, out)

	editDraft(t, env, func(st *flowdraft.State) {
		st.Status, st.Question = flowcore.Done, nil
		st.Stories[0].Row = flowdraft.Row{}
		st.Summary = flowdraft.Summary{Drafted: 1, USD: 3.5}
	})
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-draft-s1-draft1", Role: "drafter",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: "DONE"}))
	text := strings.TrimRight(flowdraft.SummaryText(mustLoadDraft(t, env)), "\n")
	require.NotEmpty(t, text)
	out, _, err = runDraft(t, "", "show")
	require.NoError(t, err, out)
	assert.Contains(t, out, "plan-draft: done, drafting 0 of 1\n")
	assert.Contains(t, out, "  Story 1    not drafted deep  mechanical settled 0, findings 0, plan review -\n")
	assert.NotContains(t, out, "in flight", "a run that ended is not in flight")
	assert.True(t, strings.HasSuffix(out, "\n"+text+"\n"), "the summary ends the output of a draft that has ended:\n%s", out)

	editDraft(t, env, func(st *flowdraft.State) { st.Status = flowcore.Running })
	out, _, err = runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, out)
	assert.NotContains(t, out, text, "no summary before the draft has ended")
}

// list prints a line a draft, and says which state it can't read.
func TestFlowDraft_ListPrintsADraftALineAndNamesWhatItCantRead(t *testing.T) {
	env := draftStartFixture(t)
	editDraft(t, env, func(st *flowdraft.State) {
		st.Phase = "fixing"
		st.Stories[0].Row.Drafted = true
		st.Question = &flowcore.Question{Key: "open:K1", Kind: flowcore.KindOpenFinding, Text: "q"}
	})
	require.NoError(t, os.WriteFile(filepath.Join(env.state, "drafts", "bad.json"), []byte("{"), 0o600))
	out, _, err := runDraft(t, "", "list")
	require.NoError(t, err, out)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 2)
	assert.Regexp(t, `^bad\.json: unreadable \(.*\)$`, lines[0])
	assert.Equal(t, "plan-draft  running  fixing  1 of 1 stories drafted  asks: open-finding", lines[1])
}

// Every question the draft engine asks through its rounds takes a decision,
// continue or stop (form also full); accept is refused there with the word
// that means it, and the run's kinds keep their words.
func TestFlowDraft_AnswerWordsOfTheDraftsRoundQuestions(t *testing.T) {
	env := draftStartFixture(t)
	gap := flowcore.Question{Key: "ctx:p-draft-s1-draft1:1", Kind: flowcore.KindNeedsContext, Story: "1", Text: "Which colour?"}
	finding := flowcore.Question{Key: "spec:K1:1", Kind: flowcore.KindDesignFinding, Text: "The spec disagrees with itself."}
	premise := flowcore.Question{Key: "premise:1", Kind: flowcore.KindPremiseDesign, Text: "A premise the design must settle."}
	for _, c := range []struct {
		name   string
		q      flowcore.Question
		text   string
		answer string // "" refuses
	}{
		{"continue on a drafter's gap before the last round", gap, "continue", "continue"},
		{"stop on a drafter's gap before the last round", gap, "stop", "stop"},
		{"text on a drafter's gap", gap, "Blue.", "Blue."},
		{"accept on a gap", gap, "accept", ""},
		{"continue on a design-finding", finding, "continue", "continue"},
		{"stop on a design-finding", finding, "stop", "stop"},
		{"accept on a design-finding", finding, "accept", ""},
		{"continue on a premise-design", premise, "continue", "continue"},
		{"accept on a premise-design", premise, "accept", ""},
		{"full on a settle", settleQuestion("settle:1"), "full", ""},
		{"accept on a settle", settleQuestion("settle:1"), "accept", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			parkedDraft(t, env, c.q)
			out, _, err := runDraft(t, c.text, "answer", "plan-draft", "--from", "owner")
			st := mustLoadDraft(t, env)
			if c.answer == "" {
				assert.Equal(t, exitUsage, exitCode(t, err), out)
				assert.Equal(t, flowcore.Parked, st.Status, "nothing was answered")
				if c.text == "accept" {
					assert.ErrorContains(t, err, "continue goes on as it stands")
				}
				return
			}
			require.NoError(t, err, out)
			assert.Equal(t, flowcore.Running, st.Status)
			require.NotEmpty(t, st.Answers)
			assert.Equal(t, c.answer, st.Answers[len(st.Answers)-1].Answer)
		})
	}
}

// The parked question's print offers the draft's words, never accept.
func TestFlowDraft_ShowOffersTheDraftsWords(t *testing.T) {
	env := draftStartFixture(t)
	parkedDraft(t, env, flowcore.Question{Key: "spec:K1:1", Kind: flowcore.KindDesignFinding, Text: "t"})
	out, _, err := runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answer with: a decision, continue or stop")
	assert.NotContains(t, out, "accept")
}

// pipelineLaunch is the launch the pipeline tests' records carry and their
// environment holds.
const pipelineLaunch = "pipeline:7:plan"

// savePipelineRecord saves a record `plan` of docs/plan.md in state, with the
// launch every pipeline test approves under; mutate adjusts it first.
func savePipelineRecord(t *testing.T, state, st string, mutate func(*flowpipe.Record)) {
	t.Helper()
	rec := &flowpipe.Record{Schema: flowpipe.Schema, ID: "plan", State: st, Plan: "docs/plan.md", Launch: pipelineLaunch, Submitted: "2026-11-30T10:00:00Z"}
	if mutate != nil {
		mutate(rec)
	}
	require.NoError(t, flowpipe.Save(flowpipe.Path(state, "plan"), rec))
}

// dirFiles is the sorted names under dir, "" for a dir that is not there.
func dirFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestFlowDraft_StartPipelineStoresTheIdAndShowPrintsIt(t *testing.T) {
	env := draftStartFixture(t)
	// The daemon holds the launch, as approve's would have: a job under a
	// pipeline launch it does not hold is refused.
	launch := env.d.loop.PipelineLaunchForTest("design", t.TempDir(), "plan")
	t.Setenv(claudemod.EnvLaunch, launch)
	savePipelineRecord(t, env.state, flowpipe.StateSubmitted, func(r *flowpipe.Record) { r.Launch = launch })

	out, _, err := runDraft(t, "", "start", "docs/plan.md", "--pipeline", "plan")
	require.NoError(t, err, out)
	assert.Equal(t, "started plan-draft, job 1\n", out)
	raw, err := os.ReadFile(env.draftState("plan-draft"))
	require.NoError(t, err)
	var flat map[string]any
	require.NoError(t, json.Unmarshal(raw, &flat))
	assert.Equal(t, "plan", flat["pipeline"])
	st, err := flowdraft.Load(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.Equal(t, "plan", st.Pipeline)
	shown, _, err := runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, shown)
	assert.Contains(t, shown, "plan: docs/plan.md\npipeline: plan\n")

	// No flag: no key, no line.
	require.NoError(t, os.Remove(env.draftState("plan-draft")))
	out, _, err = runDraft(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	raw, err = os.ReadFile(env.draftState("plan-draft"))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"pipeline"`)
	shown, _, err = runDraft(t, "", "show", "plan-draft")
	require.NoError(t, err, shown)
	assert.NotContains(t, shown, "pipeline:")
}

func TestFlowDraft_StartPipelineRefusesARecordNotAtItsGate(t *testing.T) {
	for _, c := range []struct {
		name  string
		id    string
		setup func(t *testing.T, env *draftEnv)
		want  string
	}{
		{"no record", "plan", nil, "pipeline plan has no record"},
		{"a torn file", "plan", func(t *testing.T, env *draftEnv) {
			require.NoError(t, os.MkdirAll(flowpipe.Dir(env.state), 0o700))
			require.NoError(t, os.WriteFile(flowpipe.Path(env.state, "plan"), []byte("{"), 0o600))
		}, "pipeline plan: "},
		{"a newer record", "plan", func(t *testing.T, env *draftEnv) {
			require.NoError(t, os.MkdirAll(flowpipe.Dir(env.state), 0o700))
			require.NoError(t, os.WriteFile(flowpipe.Path(env.state, "plan"),
				[]byte(`{"schema":2,"id":"plan","state":"submitted","plan":"docs/plan.md","launch":"`+pipelineLaunch+`"}`), 0o600))
		}, "pipeline plan is from a newer loom"},
		{"another plan's record", "plan", func(t *testing.T, env *draftEnv) {
			savePipelineRecord(t, env.state, flowpipe.StateSubmitted, func(r *flowpipe.Record) { r.Plan = "docs/other.md" })
		}, "pipeline plan is for docs/other.md, not docs/plan.md"},
		{"drafting", "plan", func(t *testing.T, env *draftEnv) { savePipelineRecord(t, env.state, flowpipe.StateDrafting, nil) },
			"pipeline plan is drafting, not submitted; nothing was started"},
		{"drafted", "plan", func(t *testing.T, env *draftEnv) { savePipelineRecord(t, env.state, flowpipe.StateDrafted, nil) },
			"pipeline plan is drafted, not submitted; nothing was started"},
		{"ended", "plan", func(t *testing.T, env *draftEnv) { savePipelineRecord(t, env.state, flowpipe.StateEnded, nil) },
			"pipeline plan is ended, not submitted; nothing was started"},
		{"cancelled", "plan", func(t *testing.T, env *draftEnv) { savePipelineRecord(t, env.state, flowpipe.StateCancelled, nil) },
			"pipeline plan is cancelled, not submitted; nothing was started"},
		{"a bad id", "../x", nil, "bad pipeline id"},
		{"no launch", "plan", func(t *testing.T, env *draftEnv) {
			savePipelineRecord(t, env.state, flowpipe.StateSubmitted, func(r *flowpipe.Record) { r.Launch = "" })
		}, "pipeline plan was not approved"},
		{"no launch on either side", "plan", func(t *testing.T, env *draftEnv) {
			t.Setenv(claudemod.EnvLaunch, "")
			savePipelineRecord(t, env.state, flowpipe.StateSubmitted, func(r *flowpipe.Record) { r.Launch = "" })
		}, "pipeline plan was not approved"},
		{"another launch", "plan", func(t *testing.T, env *draftEnv) {
			savePipelineRecord(t, env.state, flowpipe.StateSubmitted, func(r *flowpipe.Record) { r.Launch = "pipeline:8:plan" })
		}, "pipeline plan was not approved"},
		{"an ended draft's directory in the way", "plan", func(t *testing.T, env *draftEnv) {
			dir := filepath.Join(env.tools.root, "plan")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "S1.md"), []byte("## Story 1\n"), 0o600))
			endedDraft(t, env.state, "plan-draft", "docs/plan.md", dir, "2026-11-01T00:00:00Z")
			savePipelineRecord(t, env.state, flowpipe.StateDrafted, nil)
		}, "pipeline plan is drafted, not submitted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := draftStartFixture(t)
			t.Setenv(claudemod.EnvLaunch, pipelineLaunch)
			if c.setup != nil {
				c.setup(t, env)
			}
			jobs := len(env.d.jobs())
			drafts, tools := dirFiles(t, filepath.Join(env.state, "drafts")), dirFiles(t, env.tools.root)

			_, _, err := runDraft(t, "", "start", "docs/plan.md", "--pipeline", c.id)
			assert.Equal(t, exitUsage, exitCode(t, err))
			assert.ErrorContains(t, err, "loom flow draft start: "+c.want)
			if c.name == "a torn file" {
				assert.ErrorContains(t, err, "bad JSON")
			}
			assert.Equal(t, drafts, dirFiles(t, filepath.Join(env.state, "drafts")), "no state written")
			assert.Equal(t, tools, dirFiles(t, env.tools.root), "the drafts directory as it was")
			assert.Len(t, env.d.jobs(), jobs, "nothing queued")
			if c.name == "an ended draft's directory in the way" {
				assert.FileExists(t, filepath.Join(env.tools.root, "plan", "S1.md"))
			}
		})
	}
}
