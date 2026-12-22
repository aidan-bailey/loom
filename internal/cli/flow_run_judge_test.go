package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parkedRun is the run "plan" of Story 2's question, started and run to its
// park, and the path of its state file. Until Task 3.5 gives the fixture a
// spec, the judge's stubs park it; after it, the real effects do, through a
// manager step that can't start (the fixture has no manager agent).
func parkedRun(t *testing.T) (*testDaemon, string) {
	t.Helper()
	d, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	return d, filepath.Join(state, "runs", "plan.json")
}

// An answer that names the question it answers lands only on that one: a
// daemon that sends a card's key never answers a question the card's reader
// did not see (flow pipeline spec §7).
func TestFlowRun_AnAnswerNamesTheQuestionItAnswers(t *testing.T) {
	_, path := parkedRun(t)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)
	key := st.Question.Key

	_, _, err = runRun(t, "Blue.", "answer", "plan", "--from", "owner", "--key", "not-"+key)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run answer: plan's open question is "+key+", not not-"+key+"; nothing was answered")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Parked, st.Status, "the run stays parked")
	assert.Empty(t, st.Answers, "nothing was answered")

	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "owner", "--key", key)
	require.NoError(t, err, out)
	assert.Regexp(t, `^answered plan: engine job \d+\n$`, out)
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	require.Len(t, st.Answers, 1)
	assert.Equal(t, key, st.Answers[0].Key)
	assert.Equal(t, "Blue.", st.Answers[0].Answer)
}

// The daemon's automatic resume goes through the lock and records itself: a
// lost engine is queued again once per loss. A second loss before the resumed
// engine has made progress is refused (Story 2's engine clears the flag on its
// first save after a step ends, which no engine ran here), and a loss after
// that progress is resumed again. The plain resume, which the engine-lost card
// runs, is not held to the flag.
func TestFlowRun_ResumeAutoResumesALostEngineOncePerLoss(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	path := filepath.Join(state, "runs", "plan.json")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan") // the engine job (`true`) ended without parking: lost
	assert.Equal(t, 1, exitCode(t, err), out)

	out, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 2\n", out)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	assert.True(t, st.AutoResumed, "set in the save that queued the engine")
	assert.Equal(t, int64(2), st.Engine)

	out, _, err = runRun(t, "", "wait", "plan") // lost again
	assert.Equal(t, 1, exitCode(t, err), out)
	_, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run resume: the daemon already resumed plan once")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, int64(2), st.Engine, "no engine was queued by the refused resume")

	st.AutoResumed = false // what Story 2's engine does on its first save after a step ends: the loss that follows is a new one
	require.NoError(t, flowrun.Save(path, st))
	out, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 3\n", out, "a later loss is resumed again")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.True(t, st.AutoResumed, "set again by that resume")

	out, _, err = runRun(t, "", "wait", "plan") // lost a third time, the flag set
	assert.Equal(t, 1, exitCode(t, err), out)
	out, _, err = runRun(t, "", "resume", "plan")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 4\n", out, "the plain resume still works after the automatic one")
}

// --auto decides under the lock whether the engine is lost, and does nothing
// when it is not: a run that isn't running, or whose engine job hasn't ended,
// exits 0 with its own words and sets nothing.
func TestFlowRun_ResumeAutoLeavesARunWhoseEngineIsNotLost(t *testing.T) {
	notLost := "loom flow run resume: plan's engine is not lost; nothing was resumed\n"
	t.Run("a parked run", func(t *testing.T) {
		_, path := parkedRun(t)
		out, _, err := runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err, out)
		assert.Equal(t, notLost, out)
		st, err := flowrun.Load(path)
		require.NoError(t, err)
		assert.Equal(t, flowrun.Parked, st.Status)
		assert.False(t, st.AutoResumed)
	})
	t.Run("an engine job that is still running", func(t *testing.T) {
		_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
		engineArgv = func(string) ([]string, error) { return []string{"sleep", "20"}, nil } // runFixture restores it
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err)

		out, _, err := runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err, out)
		assert.Equal(t, notLost, out)
		st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
		require.NoError(t, err)
		assert.Equal(t, int64(1), st.Engine, "no second engine was queued")
		assert.False(t, st.AutoResumed)
		_, _, err = runRun(t, "", "resume", "plan")
		assert.Equal(t, exitUsage, exitCode(t, err), "the plain resume still refuses an engine that hasn't ended")

		_, _, err = runRun(t, "", "cancel", "plan") // ends the sleeping engine job
		require.NoError(t, err)
	})
	t.Run("an engine job that runs after the daemon already resumed the run", func(t *testing.T) {
		// The race the order of the checks guards: the daemon judged engine job N lost,
		// then the owner's plain resume queued job N+1 before --auto took the lock.
		_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err)
		_, _, err = runRun(t, "", "wait", "plan") // job 1 ended: lost
		assert.Equal(t, 1, exitCode(t, err))
		_, _, err = runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err)
		_, _, err = runRun(t, "", "wait", "plan") // job 2 ended: lost again
		assert.Equal(t, 1, exitCode(t, err))

		engineArgv = func(string) ([]string, error) { return []string{"sleep", "20"}, nil } // runFixture restores it
		out, _, err := runRun(t, "", "resume", "plan")
		require.NoError(t, err, out)
		assert.Equal(t, "resumed plan: engine job 3\n", out)

		out, _, err = runRun(t, "", "resume", "plan", "--auto")
		require.NoError(t, err, out)
		assert.Equal(t, notLost, out, "an engine that runs is not lost, whether or not the daemon already resumed the run")
		st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
		require.NoError(t, err)
		assert.Equal(t, int64(3), st.Engine, "no fourth engine")
		assert.True(t, st.AutoResumed, "the flag is untouched")

		_, _, err = runRun(t, "", "cancel", "plan") // ends the sleeping engine job
		require.NoError(t, err)
	})
}

// A resume whose state can't be saved after the engine was queued cancels that
// engine job: neither the state nor the flag names it, so the daemon, which
// sees the old finished job as the run's engine, would resume onto a live one.
func TestFlowRun_ResumeAutoCancelsTheEngineItQueuedWhenTheStateWontSave(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root process writes into a read-only directory")
	}
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	runs := filepath.Join(state, "runs")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "wait", "plan") // the engine job (`true`) ended without parking: lost
	assert.Equal(t, 1, exitCode(t, err))
	engineArgv = func(string) ([]string, error) { return []string{"sleep", "20"}, nil } // runFixture restores it

	require.NoError(t, os.Chmod(runs, 0o500))
	t.Cleanup(func() { _ = os.Chmod(runs, 0o700) })
	_, _, err = runRun(t, "", "resume", "plan", "--auto")
	require.Error(t, err)
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "the state")
	require.NoError(t, os.Chmod(runs, 0o700))

	assert.Equal(t, sched.Cancelled, d.waitFinished(t, 2).State, "the engine the failed save left unnamed was cancelled, not left to run")
	st, err := flowrun.Load(filepath.Join(runs, "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, int64(1), st.Engine)
	assert.False(t, st.AutoResumed)
}

// The manager's report lines are named in its run's preamble, and no other
// role's preamble carries them.
func TestRolePreamble_TheManagersNamesItsReportLines(t *testing.T) {
	p := rolePreamble("manager")
	assert.True(t, strings.HasPrefix(p, headlessPreamble), "after the headless preamble")
	for _, line := range []string{"ANSWER:", "AMEND:", "OWNER:", "READING:", "RECOMMEND:", "STATUS: DONE"} {
		assert.Contains(t, p, line)
	}
	for _, role := range []string{"intermediate-dev", "story-reviewer", "doc-writer", "recon"} {
		assert.NotContains(t, rolePreamble(role), "RECOMMEND:", role)
	}
}

// agentCommand passes the prefix file as the appended system prompt, and
// only when there is one.
func TestAgentCommand_PassesThePrefixFileOnlyWhenThereIsOne(t *testing.T) {
	with := agentCommand("claude", "manager", "low", 40, "auto", "/root", "{}", "Go.", "", nil, "/p/prefix.md")
	assert.Contains(t, "\n"+strings.Join(with, "\n")+"\n", "\n--append-system-prompt-file\n/p/prefix.md\n")
	without := agentCommand("claude", "manager", "low", 40, "auto", "/root", "{}", "Go.", "", nil, "")
	assert.NotContains(t, without, "--append-system-prompt-file")
}

// A manager's resume, and its retry from the brief after a limit that left
// no session, pass its prefix again, and its job's environment carries its
// plan: only its own, whatever the submitter's environment holds.
func TestAnswerArgv_KeepsTheManagersPrefixAndPlan(t *testing.T) {
	agentFixture(t, "manager")
	root := os.Getenv(flow.EnvRoot)
	prefix := "/state/agents/r-s1-mgr-0f0f0f0f-1/prefix.md"
	run := &agentRun{ID: "r-s1-mgr-0f0f0f0f-1", Role: "manager", Cwd: t.TempDir(), Session: "sess-1", Status: "NEEDS_CONTEXT",
		Prefix: prefix, Plan: "/w/docs/plan.md"}
	flag := "\n--append-system-prompt-file\n" + prefix + "\n"

	argv, err := answerArgv(run, root, "Blue.")
	require.NoError(t, err)
	assert.Contains(t, "\n"+strings.Join(argv, "\n")+"\n", flag, "a resume passes the prefix again")

	brief := filepath.Join(t.TempDir(), "brief.md")
	require.NoError(t, os.WriteFile(brief, []byte("Judge it."), 0o600))
	run.Session, run.Status, run.Brief = "", flowrun.AgentUsageLimit, brief
	argv, err = answerArgv(run, root, "Go on.")
	require.NoError(t, err)
	assert.Contains(t, "\n"+strings.Join(argv, "\n")+"\n", flag, "a retry from the brief passes it too")

	run.Prefix = ""
	argv, err = answerArgv(run, root, "Go on.")
	require.NoError(t, err)
	assert.NotContains(t, argv, "--append-system-prompt-file", "a run with no prefix passes none")

	env := []string{"PATH=/bin", envFlowPlan + "=/stray/plan.md"}
	assert.Equal(t, []string{"PATH=/bin", "LOOM_FLOW_AGENT=manager", "LOOM_FLOW_PLAN=/w/docs/plan.md"}, agentJobEnv(env, run, ""),
		"the record's plan replaces the submitter's")
	run.Plan = ""
	assert.Equal(t, []string{"PATH=/bin", "LOOM_FLOW_AGENT=manager"}, agentJobEnv(env, run, ""),
		"a run with no plan carries none, a stray value dropped")
}

// managerRepo is a repository whose base commit holds docs/spec.md ("v1")
// and docs/plan.md, and whose working tree has since changed the spec to
// "v2": what a manager's prefix must not show.
func managerRepo(t *testing.T) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	gitIn(t, repo, "init", "-q")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "docs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nv1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n"), 0o600))
	gitIn(t, repo, "add", "docs")
	gitIn(t, repo, "commit", "-q", "-m", "base")
	base = gitIn(t, repo, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nv2\n"), 0o600))
	return repo, base
}

// managerFX is the engine's runFX for the repo, over the test daemon's
// agents dir.
func managerFX(t *testing.T, repo, base string) *runFX {
	t.Helper()
	dir, cleanup, err := agentDir()
	require.NoError(t, err)
	t.Cleanup(cleanup)
	c := &cobra.Command{}
	c.SetContext(context.Background())
	return &runFX{c: c, root: os.Getenv(flow.EnvRoot), agents: dir, cwd: repo, plan: "docs/plan.md", spec: "docs/spec.md", base: base, out: io.Discard}
}

// The manager's run has the spec as it stood at the base for its system
// prompt, and its plan's absolute path in its environment, on its first job
// and on the job that resumes it; no other agent's job has either, whatever
// the submitter's environment holds.
func TestRunFX_ManagerRunsWithTheSpecAtTheBaseAndThePlan(t *testing.T) {
	_, _, logDir := agentFixture(t, "manager", "intermediate-dev")
	t.Setenv(envFlowPlan, "/stray/plan.md")
	repo, base := managerRepo(t)
	fx := managerFX(t, repo, base)
	name := "r-s1-mgr-0f0f0f0f-1"
	prefix := filepath.Join(fx.agents, name, "prefix.md")
	flag := "\n--append-system-prompt-file\n" + prefix + "\n"
	plan := filepath.Join(repo, "docs", "plan.md")

	r, err := fx.Manager(name, "ASK which colour")
	require.NoError(t, err)
	assert.Equal(t, "NEEDS_CONTEXT", r.Status, "the fake claude asks: the run is followed to its end")
	got, err := os.ReadFile(prefix)
	require.NoError(t, err)
	assert.Equal(t, "# Spec\n\nv1\n", string(got), "the spec as it stood at the base, not the worktree's")
	args, err := os.ReadFile(filepath.Join(logDir, "0.args"))
	require.NoError(t, err)
	assert.Contains(t, "\n"+string(args), flag)
	assert.Contains(t, string(args), managerPreamble)
	assert.Equal(t, plan, jobEnv(t, logDir, "0.env")[envFlowPlan], "the plan's absolute path replaces the stray value")
	rec, err := readAgentRun(agentPath(fx.agents, name))
	require.NoError(t, err)
	assert.Equal(t, prefix, rec.Prefix)
	assert.Equal(t, plan, rec.Plan)

	r, err = fx.Manager(name, "ASK which colour")
	require.NoError(t, err)
	assert.Equal(t, "NEEDS_CONTEXT", r.Status, "a second call follows the run it finds, and starts nothing")
	_, err = os.Stat(filepath.Join(logDir, "1.args"))
	assert.True(t, os.IsNotExist(err), "no second job")

	r, err = fx.Resume(name, "Blue.")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	args, err = os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, "\n"+string(args), "\n--resume\nsess-1\n")
	assert.Contains(t, "\n"+string(args), flag, "the resume passes the prefix again")
	assert.Equal(t, plan, jobEnv(t, logDir, "1.env")[envFlowPlan], "and the plan")

	_, _, err = runAgent(t, "Build it.", "run", "intermediate-dev")
	require.NoError(t, err)
	_, _, err = runAgent(t, "", "wait", "60")
	require.NoError(t, err)
	args, err = os.ReadFile(filepath.Join(logDir, "2.args"))
	require.NoError(t, err)
	assert.NotContains(t, string(args), "--append-system-prompt-file")
	_, set := jobEnv(t, logDir, "2.env")[envFlowPlan]
	assert.False(t, set, "a developer's job carries no LOOM_FLOW_PLAN")
}

// An advice step's run is the manager's with the spec at the base for its
// system prompt but no plan: no LOOM_FLOW_PLAN in its job's environment or its
// record, so its guard refuses every write, on the job that resumes it too.
func TestRunFX_AdvisorRunsWithTheSpecAndNoPlan(t *testing.T) {
	_, _, logDir := agentFixture(t, "manager")
	t.Setenv(envFlowPlan, "/stray/plan.md")
	repo, base := managerRepo(t)
	fx := managerFX(t, repo, base)
	name := "r-mgr-0f0f0f0f-1"
	prefix := filepath.Join(fx.agents, name, "prefix.md")

	r, err := fx.Advisor(name, "ASK which colour")
	require.NoError(t, err)
	assert.Equal(t, "NEEDS_CONTEXT", r.Status)
	args, err := os.ReadFile(filepath.Join(logDir, "0.args"))
	require.NoError(t, err)
	assert.Contains(t, "\n"+string(args), "\n--append-system-prompt-file\n"+prefix+"\n", "the spec is its system prompt")
	_, set := jobEnv(t, logDir, "0.env")[envFlowPlan]
	assert.False(t, set, "an advice step's job names no plan, the stray value scrubbed")
	rec, err := readAgentRun(agentPath(fx.agents, name))
	require.NoError(t, err)
	assert.Equal(t, prefix, rec.Prefix)
	assert.Empty(t, rec.Plan, "its record names no plan, so a resume names none")

	r, err = fx.Resume(name, "Blue.")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	_, set = jobEnv(t, logDir, "1.env")[envFlowPlan]
	assert.False(t, set, "the resume names no plan either")
}

// A manager that can't start fails its step as a failed run, which the judge
// turns into a card with the reason: nothing is queued.
func TestRunFX_ManagerFailsItsStepWhenItCantStart(t *testing.T) {
	agentFixture(t, "manager")
	repo, base := managerRepo(t)
	name := "r-mgr-00000000-1"
	for _, c := range []struct{ name, spec, base string }{
		{"a spec the base lacks", "docs/missing.md", base},
		{"a base that is no commit", "docs/spec.md", "nope"},
		{"no base at all", "docs/spec.md", ""},
		{"no spec", "", base},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := managerFX(t, repo, c.base)
			fx.spec = c.spec
			r, err := fx.Manager(name, "Judge.")
			require.NoError(t, err)
			assert.Equal(t, agentFailed, r.Status)
			assert.Contains(t, r.Why, "can't be read")
			started, err := fx.AgentStarted(name)
			require.NoError(t, err)
			assert.False(t, started, "nothing was started")
		})
	}
}

// A flow root with no manager agent (an older one) fails the step the same
// way, with the refusal's own words.
func TestRunFX_ManagerFailsItsStepWithoutTheAgent(t *testing.T) {
	agentFixture(t, "intermediate-dev")
	repo, base := managerRepo(t)
	fx := managerFX(t, repo, base)
	r, err := fx.Manager("r-mgr-00000000-1", "Judge.")
	require.NoError(t, err)
	assert.Equal(t, agentFailed, r.Status)
	assert.Contains(t, r.Why, "no agent manager")
}

// judgeRepo is a repository with docs/plan.md, docs/spec.md and other.txt
// committed, and a runFX over it. It has an identity of its own: the
// effects commit with whatever the repository holds.
func judgeRepo(t *testing.T) (string, *runFX) {
	t.Helper()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "config", "user.name", "t")
	gitIn(t, repo, "config", "user.email", "t@t")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "docs"), 0o700))
	for f, text := range map[string]string{"docs/plan.md": "# Plan\n", "docs/spec.md": "# Spec\n", "other.txt": "other\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, f), []byte(text), 0o600))
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "base")
	return repo, &runFX{cwd: repo, plan: "docs/plan.md", spec: "docs/spec.md", agents: t.TempDir(), out: &strings.Builder{}}
}

// Dirty lists every changed path, relative to the repository, an untracked
// directory's files one by one and both paths of a rename.
func TestRunFX_DirtyListsTheRepoRelativePathsOfEveryChange(t *testing.T) {
	repo, fx := judgeRepo(t)
	dirty, err := fx.Dirty()
	require.NoError(t, err)
	assert.Empty(t, dirty, "a clean tree")

	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nv2\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "new", "deep"), 0o700))
	for _, f := range []string{"new/a.txt", "new/deep/b.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, f), []byte("x"), 0o600))
	}
	gitIn(t, repo, "mv", "other.txt", "moved.txt")
	dirty, err = fx.Dirty()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"docs/spec.md", "new/a.txt", "new/deep/b.txt", "moved.txt", "other.txt"}, dirty,
		"an untracked directory's files one by one, and a rename's both paths")

	fx.cwd = filepath.Join(repo, "docs")
	dirty, err = fx.Dirty()
	require.NoError(t, err)
	assert.Contains(t, dirty, "docs/spec.md", "relative to the repository, not to the worktree's directory")
}

// Commit commits the one path by pathspec, and only that one; a path with
// nothing to commit gives the current head; a new file is committed too.
func TestRunFX_CommitCommitsOnePathAlone(t *testing.T) {
	repo, fx := judgeRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nedited\n"), 0o600))
	before := gitIn(t, repo, "rev-parse", "HEAD")

	c, err := fx.Commit("docs/plan.md", "docs(flow): edit the plan for k")
	require.NoError(t, err)
	head := gitIn(t, repo, "rev-parse", "HEAD")
	assert.Equal(t, flowrun.Committed{Head: head}, c)
	assert.NotEqual(t, before, head)
	assert.Equal(t, "docs(flow): edit the plan for k", gitIn(t, repo, "log", "-1", "--format=%s"))
	assert.Equal(t, "docs/plan.md", gitIn(t, repo, "show", "--name-only", "--format=", "HEAD"), "the plan alone")
	assert.Equal(t, "M docs/spec.md", gitIn(t, repo, "status", "--porcelain"), "the spec's edit is left alone")

	again, err := fx.Commit("docs/plan.md", "docs(flow): again")
	require.NoError(t, err)
	assert.Equal(t, flowrun.Committed{Head: head}, again, "nothing to commit gives the current head")
	assert.Equal(t, head, gitIn(t, repo, "rev-parse", "HEAD"), "and makes no commit")

	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "new.md"), []byte("new\n"), 0o600))
	fx.cwd = filepath.Join(repo, "docs") // a path is the repository's, whatever directory the worktree command runs in
	c, err = fx.Commit("docs/new.md", "docs(flow): add new")
	require.NoError(t, err)
	assert.NotEmpty(t, c.Head)
	assert.Empty(t, c.Refused)
	assert.Equal(t, "docs/new.md", gitIn(t, repo, "show", "--name-only", "--format=", "HEAD"), "a new file is committed too")
	assert.Equal(t, "M docs/spec.md", gitIn(t, repo, "status", "--porcelain"))
}

// A commit a hook refuses is a result with the hook's output, no head, and
// the edit kept; the hook is never skipped.
func TestRunFX_ACommitAHookRefusesComesBackRefused(t *testing.T) {
	repo, fx := judgeRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o700))
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho 'no commits today' >&2\nexit 1\n"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))
	before := gitIn(t, repo, "rev-parse", "HEAD")

	c, err := fx.Commit("docs/plan.md", "docs(flow): edit the plan")
	require.NoError(t, err, "a refusal is the result, not an error")
	assert.Empty(t, c.Head)
	assert.Contains(t, c.Refused, "no commits today")
	assert.Equal(t, before, gitIn(t, repo, "rev-parse", "HEAD"), "no commit was made")
	assert.Equal(t, "M docs/plan.md", gitIn(t, repo, "status", "--porcelain"), "the edit is kept")

	require.NoError(t, os.Remove(hook))
	c, err = fx.Commit("docs/plan.md", "docs(flow): edit the plan")
	require.NoError(t, err)
	assert.NotEmpty(t, c.Head, "once the hook lets it, the same commit goes through")
}

// A hook that prints pages comes back as its capped tail: the refusal lands in
// state.json, in the record and on the owner's card, and a hook's verdict is
// at the end of its output.
func TestRunFX_ARefusalKeepsOnlyTheTailOfTheHooksOutput(t *testing.T) {
	repo, fx := judgeRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o700))
	hook := "#!/bin/sh\ni=0\nwhile [ $i -lt 2000 ]; do echo \"lint warning number $i in some file\"; i=$((i+1)); done >&2\necho 'the last word' >&2\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "hooks", "pre-commit"), []byte(hook), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "plan.md"), []byte("# Plan\n\nedited\n"), 0o600))

	c, err := fx.Commit("docs/plan.md", "docs(flow): edit the plan")
	require.NoError(t, err)
	assert.Empty(t, c.Head)
	assert.LessOrEqual(t, len(c.Refused), maxRefusal+len("…\n"), "the tail is capped")
	assert.True(t, strings.HasPrefix(c.Refused, "…\n"), "and the cut is marked")
	assert.True(t, strings.HasSuffix(c.Refused, "the last word"), "what is kept is the end of the output")
	assert.NotContains(t, c.Refused, "number 0 in", "the start is dropped")
}

// DropPlanEdit saves the plan's uncommitted diff, restores the plan to HEAD
// and leaves every other change; a second call, with the plan clean, keeps
// the diff it saved.
func TestRunFX_DropPlanEditSavesTheDiffAndRestoresThePlan(t *testing.T) {
	repo, fx := judgeRepo(t)
	plan := filepath.Join(repo, "docs", "plan.md")
	require.NoError(t, os.WriteFile(plan, []byte("# Plan\n\nedited\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# Spec\n\nedited\n"), 0o600))
	name := "r-s1-mgr-0f0f0f0f-2"

	saved, err := fx.DropPlanEdit(name)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(fx.agents, name, "rejected-plan.diff"), saved)
	diff, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Contains(t, string(diff), "+edited")
	got, err := os.ReadFile(plan)
	require.NoError(t, err)
	assert.Equal(t, "# Plan\n", string(got), "the plan is back at HEAD")
	dirty, err := fx.Dirty()
	require.NoError(t, err)
	assert.Equal(t, []string{"docs/spec.md"}, dirty, "the spec's edit is left alone")

	again, err := fx.DropPlanEdit(name)
	require.NoError(t, err)
	assert.Equal(t, saved, again)
	kept, err := os.ReadFile(saved)
	require.NoError(t, err)
	assert.Equal(t, string(diff), string(kept), "a replay with the plan clean leaves the saved diff's bytes alone")
	assert.NotEmpty(t, kept)

	// A plan edited again, with a diff already saved: the new diff replaces it.
	require.NoError(t, os.WriteFile(plan, []byte("# Plan\n\nedited twice\n"), 0o600))
	_, err = fx.DropPlanEdit(name)
	require.NoError(t, err)
	kept, err = os.ReadFile(saved)
	require.NoError(t, err)
	assert.Contains(t, string(kept), "+edited twice")
	assert.NotContains(t, string(kept), "+edited\n")
}

// CheckPlan is check-plan's stories, or its FAIL lines, for the run's plan.
func TestRunFX_CheckPlanGivesTheStoriesOrTheFailLines(t *testing.T) {
	_, fx := judgeRepo(t)
	fx.tools = fakeRunTools{stories: []flowrun.Story{runStory("1", "intermediate-dev"), runStory("2", "junior-dev")}}
	stories, fails, err := fx.CheckPlan()
	require.NoError(t, err)
	require.Len(t, stories, 2)
	assert.Equal(t, "1", stories[0].ID)
	assert.Equal(t, "2", stories[1].ID)
	assert.Empty(t, fails)

	fx.tools = fakeRunTools{fails: "FAIL [plan] docs/plan.md: story 2 has no Files line\n"}
	stories, fails, err = fx.CheckPlan()
	require.NoError(t, err)
	assert.Nil(t, stories)
	assert.Equal(t, "FAIL [plan] docs/plan.md: story 2 has no Files line", fails)
}

// specFX is a runFX over a spec file of the given content, mode 0640.
func specFX(t *testing.T, content string) (*runFX, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "spec.md")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o640))
	return &runFX{cwd: dir, spec: "spec.md"}, path
}

// The answers are the text under the `## Answers` heading, to the next
// section or the end.
func TestRunFX_AnswersAreTheTextUnderTheHeading(t *testing.T) {
	for _, c := range []struct{ name, spec, want string }{
		{"no section", "# Spec\n\nText.\n", ""},
		{"an empty section", "# Spec\n\n## Answers\n", ""},
		{"its entries", "# Spec\n\n## Answers\n\n- k1 (needs-context): Q? -- manager: A.\n- k2 (design-finding, Story 2): Q2? -- owner: B.\n",
			"- k1 (needs-context): Q? -- manager: A.\n- k2 (design-finding, Story 2): Q2? -- owner: B."},
		{"stops at the next section", "# Spec\n\n## Answers\n\n- k1: a\n\n## Later\n\nNot an answer.\n", "- k1: a"},
		{"a heading that only starts with the name", "## Answers and more\n\n- x\n", ""},
		{"a heading quoted in a code fence", "# Spec\n\n```\n## Answers\n\n- x\n```\n", ""},
		{"the real section after a quoted one", "# Spec\n\n```md\n## Answers\n\n- quoted\n```\n\n## Answers\n\n- k1: a\n", "- k1: a"},
		{"beside an example indented four spaces", "# Spec\n\nAn example:\n\n    ```\n    x\n\n## Answers\n\n- k1: a\n", "- k1: a"},
		{"a heading inside a fence in the section", "## Answers\n\n- k1: a\n\n~~~\n## Later\n- b\n~~~\n", "- k1: a\n\n~~~\n## Later\n- b\n~~~"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, _ := specFX(t, c.spec)
			got, err := fx.Answers()
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
	fx, _ := specFX(t, "")
	fx.spec = "gone.md"
	_, err := fx.Answers()
	assert.Error(t, err, "a spec that can't be read is an error, not no answers")
}

// An amendment is appended on a line of its own under the heading, the
// heading added at the end when missing; an entry the section already holds,
// as a whole line, changes nothing.
func TestRunFX_AmendSpecAppendsOnceUnderTheHeading(t *testing.T) {
	entry := "- k1 (needs-context, Story 2): Which colour? -- manager: Blue."
	for _, c := range []struct{ name, spec, want string }{
		{"no heading: it is added at the end", "# Spec\n\nText.\n", "# Spec\n\nText.\n\n## Answers\n\n" + entry + "\n"},
		{"an empty section", "# Spec\n\n## Answers\n", "# Spec\n\n## Answers\n\n" + entry + "\n"},
		{"after the entries already there", "# Spec\n\n## Answers\n\n- k0: a\n", "# Spec\n\n## Answers\n\n- k0: a\n" + entry + "\n"},
		{"a file with no newline at its end", "# Spec\n\n## Answers\n\n- k0: a", "# Spec\n\n## Answers\n\n- k0: a\n" + entry + "\n"},
		{"before a later section", "## Answers\n\n- k0: a\n\n## Later\n\nText.\n", "## Answers\n\n- k0: a\n" + entry + "\n\n## Later\n\nText.\n"},
		{"an entry it holds as a whole line", "## Answers\n\n- k0: a\n" + entry + "\n", "## Answers\n\n- k0: a\n" + entry + "\n"},
		{"a heading quoted in a code fence is no section", "# Spec\n\n```\n## Answers\n```\n", "# Spec\n\n```\n## Answers\n```\n\n## Answers\n\n" + entry + "\n"},
		{"the real section after a quoted one", "```\n## Answers\n```\n\n## Answers\n\n- k0: a\n", "```\n## Answers\n```\n\n## Answers\n\n- k0: a\n" + entry + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, path := specFX(t, c.spec)
			require.NoError(t, fx.AmendSpec(entry))
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, c.want, string(got))
			require.NoError(t, fx.AmendSpec(entry), "again")
			again, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, c.want, string(again), "an entry is added once")
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "the file's mode is kept")
		})
	}
	t.Run("an entry that only starts like one is not held", func(t *testing.T) {
		fx, path := specFX(t, "## Answers\n\n"+entry+" And more.\n")
		require.NoError(t, fx.AmendSpec(entry))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "## Answers\n\n"+entry+" And more.\n"+entry+"\n", string(got))
	})
	t.Run("an entry that is not one line is refused", func(t *testing.T) {
		fx, path := specFX(t, "# Spec\n")
		assert.Error(t, fx.AmendSpec("two\nlines"))
		assert.Error(t, fx.AmendSpec("  "))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "# Spec\n", string(got), "the spec is untouched")
	})
}

// copyingTools is fakeRunTools whose profile names dir as the record's
// in-repo copy.
type copyingTools struct {
	fakeRunTools
	dir string
}

func (c copyingTools) Show() (string, error) {
	out, err := c.fakeRunTools.Show()
	return strings.Replace(out, "Record copy in the repo: none", "Record copy in the repo: "+c.dir, 1), err
}

// copyRun is runFixture with the record's copy named docs/runs (the
// fixture's repository has an identity for the engine's commit).
func copyRun(t *testing.T, stories ...flowrun.Story) (state string) {
	t.Helper()
	_, state, _ = runFixture(t, stories...)
	newRunTools = func(string) runTools { return copyingTools{fakeRunTools{stories: stories}, "docs/runs"} } // runFixture's cleanup restores it
	return state
}

// A run that ends has its record's in-repo copy committed by pathspec, in a
// commit of its own, and leaves the tree clean.
func TestFlowRun_TheEngineCommitsTheRecordsCopy(t *testing.T) {
	story := runStory("4", "intermediate-dev")
	state := copyRun(t, story)
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)
	assert.Contains(t, out, "ended plan: done")

	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.Empty(t, st.Why, "the copy was committed")
	assert.Equal(t, "docs(flow): record the run plan", gitIn(t, ".", "log", "-1", "--format=%s"))
	assert.Equal(t, "docs/runs/"+filepath.Base(st.Record), gitIn(t, ".", "show", "--name-only", "--format=", "HEAD"), "the copy alone")
	assert.Empty(t, gitIn(t, ".", "status", "--porcelain"))
}

// A cancel commits the copy too, though the run's last agent step is a
// manager that never started (the fixture has no manager agent: the step has
// no record, and nothing to cancel); a hook that refuses the commit leaves the
// copy written, the record kept, and the run's Why saying so.
func TestFlowRun_CancelCommitsTheRecordsCopyAndSaysWhenAHookRefuses(t *testing.T) {
	cancelled := func(t *testing.T, hook bool) (*flowrun.State, string) {
		state := copyRun(t, runStory("2", "intermediate-dev"))
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err)
		_, _, err = runRun(t, "", "engine", "plan")
		require.NoError(t, err)
		if hook {
			require.NoError(t, os.MkdirAll(filepath.Join(".git", "hooks"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(".git", "hooks", "pre-commit"), []byte("#!/bin/sh\necho 'hook said no' >&2\nexit 1\n"), 0o700))
		}
		before := gitIn(t, ".", "rev-parse", "HEAD")
		out, _, err := runRun(t, "", "cancel", "plan")
		require.NoError(t, err, out)
		st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
		require.NoError(t, err)
		require.Equal(t, flowrun.Cancelled, st.Status)
		return st, before
	}
	t.Run("a cancel", func(t *testing.T) {
		st, before := cancelled(t, false)
		assert.Empty(t, st.Why)
		assert.NotEqual(t, before, gitIn(t, ".", "rev-parse", "HEAD"))
		assert.Equal(t, "docs/runs/"+filepath.Base(st.Record), gitIn(t, ".", "show", "--name-only", "--format=", "HEAD"))
		assert.Empty(t, gitIn(t, ".", "status", "--porcelain"))
	})
	t.Run("a hook that refuses the commit", func(t *testing.T) {
		st, before := cancelled(t, true)
		assert.Contains(t, st.Why, "was written but not committed")
		assert.Contains(t, st.Why, "hook said no")
		assert.Equal(t, before, gitIn(t, ".", "rev-parse", "HEAD"), "no commit was made")
		assert.FileExists(t, st.Record, "the record is kept")
		assert.FileExists(t, filepath.Join("docs", "runs", filepath.Base(st.Record)), "and so is its copy")
	})
}

// A cancel that crashed after the copy's commit and before it saved the state
// runs again: it finds the commit among the run's own and writes no second
// copy (<name>-2.md) or commit, in the repository or among the private
// records, whose path the state keeps.
func TestFlowRun_ACancelReplayedAfterTheCopysCommitCommitsNoSecondCopy(t *testing.T) {
	state := copyRun(t, runStory("2", "intermediate-dev"))
	path := filepath.Join(state, "runs", "plan.json")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)
	committed := gitIn(t, ".", "rev-parse", "HEAD")

	st, err := flowrun.Load(path) // the crash: the commit was made, the state not saved
	require.NoError(t, err)
	first := st.Record
	require.NotEmpty(t, first)
	st.Status, st.Record, st.End = flowrun.Running, "", ""
	require.NoError(t, flowrun.Save(path, st))
	out, _, err = runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)
	privates, err := os.ReadDir(filepath.Dir(first))
	require.NoError(t, err)
	assert.Len(t, privates, 1, "no second private record")

	assert.Equal(t, committed, gitIn(t, ".", "rev-parse", "HEAD"), "no second commit")
	copies, err := os.ReadDir(filepath.Join("docs", "runs"))
	require.NoError(t, err)
	assert.Len(t, copies, 1, "no second copy")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
	assert.Equal(t, first, st.Record, "the replay keeps the record the first pass wrote")
	assert.Empty(t, st.Why)
}

// A copy directory that .gitignore covers can't be committed, and the engine
// says so: git has nothing to commit there, which Commit answers with the
// current HEAD, and the copy would otherwise be silently lost.
func TestFlowRun_ARecordCopyThatGitIgnoresIsReported(t *testing.T) {
	state := copyRun(t, runStory("4", "intermediate-dev"))
	require.NoError(t, os.WriteFile(".gitignore", []byte("docs/runs/\n"), 0o600))
	gitIn(t, ".", "add", ".gitignore")
	gitIn(t, ".", "commit", "-q", "-m", "ignore the run copies")
	before := gitIn(t, ".", "rev-parse", "HEAD")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)

	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, flowrun.Done, st.Status)
	assert.Contains(t, st.Why, "docs/runs/"+filepath.Base(st.Record))
	assert.Contains(t, st.Why, "git ignores it")
	// HEAD moves during the run (the fake developer commits "dev"), so "no
	// record commit" is read from the commits since before, not from HEAD.
	subjects := strings.Split(gitIn(t, ".", "log", "--format=%s", before+"..HEAD"), "\n")
	assert.Contains(t, subjects, "dev", "the developer's commit is in the window, so it is not empty")
	assert.NotContains(t, subjects, "docs(flow): record the run plan", "no commit holds the record's copy")
	assert.Empty(t, gitIn(t, ".", "ls-files", "docs/runs"), "and git tracks none of it")
	assert.FileExists(t, filepath.Join("docs", "runs", filepath.Base(st.Record)), "the copy is written")
}

// The judge on the real effects, end to end: story 2's NEEDS_CONTEXT goes to
// a manager run, whose spec prefix is the spec at the base and whose
// environment holds the plan; its ANSWER: and AMEND: are recorded in the
// spec, committed, and become the developer's answer; the run ends with the
// tree clean.
func TestFlowRun_AManagerAnswersAQuestionAndTheEngineRecordsIt(t *testing.T) {
	_, state, logDir := runFixture(t, runStory("2", "intermediate-dev"))
	root := os.Getenv(flow.EnvRoot)
	require.NoError(t, os.WriteFile(filepath.Join(root, "plugin", "agents", "manager.md"),
		[]byte("---\nname: manager\nmodel: sonnet\nskills:\n  - flow:habits\n---\n\nYou judge.\n"), 0o600))
	script := strings.Replace(fakeRunClaude, "case \"$prompt\" in\n",
		"case \"$prompt\" in\n  *\"Question key:\"*) result 'ANSWER: Blue.\\nAMEND: Blue is the colour.\\nSTATUS: DONE';;\n", 1)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(firstOnPath(t, "claude")), "claude"), []byte(script), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join("docs", "spec.md"), []byte("# Spec\n\nBlue or red.\n"), 0o600)) // the fixture's spec, with a question's two answers in it
	gitIn(t, ".", "add", "docs/spec.md")
	gitIn(t, ".", "commit", "-q", "-m", "a spec")
	cwd, err := os.Getwd()
	require.NoError(t, err)

	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", "plan")
	require.NoError(t, err, out)
	assert.Contains(t, out, "ended plan: done", "the manager answered: nothing parked")

	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	require.Len(t, st.Answers, 1)
	assert.Equal(t, flowrun.FromManager, st.Answers[0].From)
	assert.Equal(t, "Blue.", st.Answers[0].Answer)
	spec, err := os.ReadFile(filepath.Join("docs", "spec.md"))
	require.NoError(t, err)
	assert.Contains(t, string(spec), "\n## Answers\n")
	assert.Contains(t, string(spec), "-- manager: Blue is the colour.")
	assert.Contains(t, gitIn(t, ".", "log", "--format=%s"), "docs(flow): record the answer to ")
	assert.Empty(t, gitIn(t, ".", "status", "--porcelain"), "the spec's commit left the tree clean")

	var found bool
	files, err := filepath.Glob(filepath.Join(logDir, "*.args"))
	require.NoError(t, err)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		require.NoError(t, err)
		lines := strings.Split(string(raw), "\n")
		for i, l := range lines {
			if l != "--append-system-prompt-file" || i+1 >= len(lines) {
				continue
			}
			found = true
			prefix, err := os.ReadFile(lines[i+1])
			require.NoError(t, err)
			assert.Equal(t, "# Spec\n\nBlue or red.\n", string(prefix), "the spec as it stood at the base, before the amendment")
			assert.Equal(t, filepath.Join(cwd, "docs", "plan.md"), jobEnv(t, logDir, strings.TrimSuffix(filepath.Base(f), ".args")+".env")[envFlowPlan])
		}
	}
	assert.True(t, found, "the manager's job passed a prefix file")
}

// start stores the plan and the spec as clean repo-relative paths, however the
// plan was typed, and from whatever directory: Story 2 compares them with the
// repository's paths that git lists.
func TestFlowRun_StartStoresRepoRelativePaths(t *testing.T) {
	for _, c := range []struct{ name, dir, typed string }{
		{"as typed", "", "docs/plan.md"},
		{"a ./ prefix", "", "./docs/plan.md"},
		{"not clean", "", "docs/../docs//plan.md"},
		{"absolute", "", "ABS"},
		{"from a subdirectory", "docs", "plan.md"},
		{"from a subdirectory, up and over", "docs", "../docs/plan.md"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
			repo, err := os.Getwd()
			require.NoError(t, err)
			typed := c.typed
			if typed == "ABS" {
				typed = filepath.Join(repo, "docs", "plan.md")
			}
			if c.dir != "" {
				t.Chdir(filepath.Join(repo, c.dir))
			}
			out, _, err := runRun(t, "", "start", typed)
			require.NoError(t, err, out)
			st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
			require.NoError(t, err)
			assert.Equal(t, "docs/plan.md", st.Plan)
			assert.Equal(t, "docs/spec.md", st.Spec)
		})
	}
}

// A plan outside the repository is refused with exit 2, whether it is named by
// an absolute path or by a path that climbs out; nothing is written or queued.
func TestFlowRun_StartRefusesAPlanOutsideTheRepository(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	outside := filepath.Join(t.TempDir(), "plan.md")
	require.NoError(t, os.WriteFile(outside, []byte("# A plan\n"), 0o600))
	for _, typed := range []string{outside, "../plan.md"} {
		_, _, err := runRun(t, "", "start", typed)
		require.Error(t, err, typed)
		assert.Equal(t, exitUsage, exitCode(t, err), typed)
		assert.ErrorContains(t, err, "is outside the repository", typed)
	}
	assert.NoFileExists(t, filepath.Join(state, "runs", "plan.json"))
	assert.Empty(t, d.jobs(), "nothing was queued")
}

// The commands that read a run's state work from the repository's top, whatever
// directory they are typed in: the stored paths are the top's.
func TestFlowRun_CommandsWorkFromASubdirectoryOfTheRepo(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	repo, err := os.Getwd()
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)

	t.Chdir(filepath.Join(repo, "docs"))
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err, "the engine reads the spec at docs/spec.md, not docs/docs/spec.md")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)

	t.Chdir(filepath.Join(repo, "docs"))
	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "owner")
	require.NoError(t, err, out)
	t.Chdir(filepath.Join(repo, "docs"))
	out, _, err = runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
}

// show and wait print what the manager made of a parked question, each of its
// ask, reading and recommendation that it has, and print nothing of them for a
// question that has none.
func TestFlowRun_ShowAndWaitPrintTheManagersAskReadingAndRecommendation(t *testing.T) {
	_, path := parkedRun(t)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Question.Ask, st.Question.Reading, st.Question.Recommend = "", "", ""
	require.NoError(t, flowrun.Save(path, st))
	for _, command := range []string{"wait", "show"} {
		out, _, err := runRun(t, "", command, "plan")
		require.NoError(t, err, out)
		assert.NotContains(t, out, "ask:", command)
		assert.NotContains(t, out, "reading:", command)
		assert.NotContains(t, out, "recommend:", command)
	}

	st.Question.Ask = "Which colour should the border be?"
	st.Question.Reading = "The spec says blue in section 2 and red in section 5."
	st.Question.Recommend = "blue"
	require.NoError(t, flowrun.Save(path, st))
	for _, command := range []string{"wait", "show"} {
		out, _, err := runRun(t, "", command, "plan")
		require.NoError(t, err, out)
		assert.Contains(t, out, "ask: Which colour should the border be?\n", command)
		assert.Contains(t, out, "reading: The spec says blue in section 2 and red in section 5.\n", command)
		assert.Contains(t, out, "recommend: blue\n", command)
	}
}
