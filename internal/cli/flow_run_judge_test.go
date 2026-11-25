package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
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
