package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A hand-off the daemon was asked for: the session, the run, the question key
// (an answer's) and the answer, and whether the engine dir's lock was free
// when it was asked, as the daemon's command needs it.
type handed struct {
	sess     core.InstanceID
	run, key string
	answer   string
	resume   bool
	lockFree bool
}

// handoffFixture replaces the daemon's side of a hand-off: findGateTarget
// names session 7, handAnswer and handResume record what they are asked and
// whether lockDir could be taken then. The environment holds no launch.
func handoffFixture(t *testing.T, lockDir func() (func(), error)) *[]handed {
	t.Helper()
	t.Setenv(claudemod.EnvLaunch, "")
	t.Setenv(config.EnvDaemonChild, "")
	var calls []handed
	oldFind, oldAnswer, oldResume := findGateTarget, handAnswer, handResume
	findGateTarget = func(*client, string, string) (gateTarget, error) { return gateTarget{ID: 7, Title: "design"}, nil }
	probe := func() bool {
		unlock, err := lockDir()
		if err != nil {
			return false
		}
		unlock()
		return true
	}
	handAnswer = func(_ *client, id core.InstanceID, run, key, answer string) error {
		calls = append(calls, handed{sess: id, run: run, key: key, answer: answer, lockFree: probe()})
		return nil
	}
	handResume = func(_ *client, id core.InstanceID, run string) error {
		calls = append(calls, handed{sess: id, run: run, resume: true, lockFree: probe()})
		return nil
	}
	t.Cleanup(func() { findGateTarget, handAnswer, handResume = oldFind, oldAnswer, oldResume })
	return &calls
}

func pipelineDraft(t *testing.T, env *draftEnv, q flowcore.Question) {
	t.Helper()
	parkedDraft(t, env, q)
	st := mustLoadDraft(t, env)
	st.Pipeline = "plan"
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))
	savePipelineRecord(t, env.state, flowpipe.StateDrafting, nil)
}

// An answer to a pipeline's draft from a shell not under the record's launch
// goes to the daemon, keyed by the open question, with the engine dir's lock
// released and nothing queued or changed here.
func TestFlowDraft_AnswerOfAPipelineFromAnotherLaunchGoesToTheDaemon(t *testing.T) {
	env := draftStartFixture(t)
	calls := handoffFixture(t, func() (func(), error) { return lockDraftState(filepath.Join(env.state, "drafts")) })
	pipelineDraft(t, env, settleQuestion("settle:1"))
	t.Setenv(claudemod.EnvLaunch, "pipeline:9:other")

	out, _, err := runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "owner")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answered plan-draft: the daemon runs the answer under pipeline plan's launch")
	require.Len(t, *calls, 1)
	assert.Equal(t, handed{sess: 7, run: "plan-draft", key: "settle:1", answer: "Blue.\n", lockFree: true}, (*calls)[0])
	st := mustLoadDraft(t, env)
	assert.Equal(t, flowcore.Parked, st.Status, "nothing was answered here")
	assert.Equal(t, int64(1), st.Engine, "and no engine was queued")
}

// --from spec cannot go: the daemon's command records the owner.
func TestFlowDraft_AnswerOfAPipelineFromSpecIsRefusedNotHandedOff(t *testing.T) {
	env := draftStartFixture(t)
	calls := handoffFixture(t, func() (func(), error) { return lockDraftState(filepath.Join(env.state, "drafts")) })
	pipelineDraft(t, env, settleQuestion("settle:1"))

	_, _, err := runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "belongs to pipeline plan")
	assert.Empty(t, *calls)
}

// A shell under the record's launch, and a command the daemon runs, answer
// as before: the engine is queued here.
func TestFlowDraft_AnswerOfAPipelineUnderItsLaunchOrFromTheDaemonQueuesTheEngine(t *testing.T) {
	for name, set := range map[string]func(*testing.T, *draftEnv){
		"the record's launch": func(t *testing.T, env *draftEnv) {
			// The daemon holds the launch, or it refuses the engine job.
			launch := env.d.loop.PipelineLaunchForTest("design", t.TempDir(), "plan")
			savePipelineRecord(t, env.state, flowpipe.StateDrafting, func(r *flowpipe.Record) { r.Launch = launch })
			t.Setenv(claudemod.EnvLaunch, launch)
		},
		"the daemon's own": func(t *testing.T, _ *draftEnv) { t.Setenv(config.EnvDaemonChild, "1") },
	} {
		t.Run(name, func(t *testing.T) {
			env := draftStartFixture(t)
			calls := handoffFixture(t, func() (func(), error) { return lockDraftState(filepath.Join(env.state, "drafts")) })
			pipelineDraft(t, env, settleQuestion("settle:1"))
			set(t, env)

			out, _, err := runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "owner")
			require.NoError(t, err, out)
			assert.Regexp(t, `^answered plan-draft: engine job \d+\n$`, out)
			assert.Empty(t, *calls)
			assert.Equal(t, flowcore.Running, mustLoadDraft(t, env).Status)
		})
	}
}

// An unreadable record proves no launch, so the answer goes to the daemon.
func TestFlowDraft_AnswerOfAPipelineWhoseRecordIsGoneGoesToTheDaemon(t *testing.T) {
	env := draftStartFixture(t)
	calls := handoffFixture(t, func() (func(), error) { return lockDraftState(filepath.Join(env.state, "drafts")) })
	pipelineDraft(t, env, settleQuestion("settle:1"))
	require.NoError(t, os.Remove(flowpipe.Path(env.state, "plan")))

	_, _, err := runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "owner")
	require.NoError(t, err)
	assert.Len(t, *calls, 1)
}

func TestFlowDraft_ResumeOfAPipelineFromAnotherLaunchGoesToTheDaemon(t *testing.T) {
	env := draftStartFixture(t)
	calls := handoffFixture(t, func() (func(), error) { return lockDraftState(filepath.Join(env.state, "drafts")) })
	pipelineDraft(t, env, settleQuestion("settle:1"))
	st := mustLoadDraft(t, env)
	st.Status, st.Question = flowcore.Running, nil
	require.NoError(t, flowdraft.Save(env.draftState("plan-draft"), st))

	out, _, err := runDraft(t, "", "resume", "plan-draft")
	require.NoError(t, err, out)
	assert.Contains(t, out, "resumed plan-draft: the daemon queues the engine under pipeline plan's launch")
	assert.Equal(t, []handed{{sess: 7, run: "plan-draft", resume: true, lockFree: true}}, *calls)
	assert.Equal(t, int64(1), mustLoadDraft(t, env).Engine, "no engine was queued here")

	_, _, err = runDraft(t, "", "resume", "plan-draft", "--auto")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "--auto is the daemon's")
	assert.Len(t, *calls, 1)
}

func TestFlowDraft_AHandOffTheDaemonRefusesIsAnError(t *testing.T) {
	env := draftStartFixture(t)
	handoffFixture(t, func() (func(), error) { return lockDraftState(filepath.Join(env.state, "drafts")) })
	pipelineDraft(t, env, settleQuestion("settle:1"))
	handAnswer = func(*client, core.InstanceID, string, string, string) error {
		return errors.New("answer a flow of design: the key moved")
	}

	_, _, err := runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "owner")
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "the key moved")
	assert.Equal(t, flowcore.Parked, mustLoadDraft(t, env).Status)
}

func TestFlowRun_AnswerAndResumeOfAPipelineFromAnotherLaunchGoToTheDaemon(t *testing.T) {
	_, state, _ := runFixture(t, runStory("3", "intermediate-dev"))
	calls := handoffFixture(t, func() (func(), error) { return lockRunState(filepath.Join(state, "runs")) })
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)
	key := st.Question.Key
	st.Pipeline = "plan"
	require.NoError(t, flowrun.Save(path, st))
	savePipelineRecord(t, state, flowpipe.StateRunning, nil)
	t.Setenv(claudemod.EnvLaunch, "pipeline:9:other")

	_, _, err = runRun(t, "Merge main first.", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.Empty(t, *calls)

	out, _, err := runRun(t, "Merge main first.", "answer", "plan", "--from", "owner")
	require.NoError(t, err, out)
	assert.Contains(t, out, "answered plan: the daemon runs the answer")
	assert.Equal(t, []handed{{sess: 7, run: "plan", key: key, answer: "Merge main first.", lockFree: true}}, *calls)
	after, err := flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Parked, after.Status)

	after.Status, after.Question = flowrun.Running, nil
	require.NoError(t, flowrun.Save(path, after))
	out, _, err = runRun(t, "", "resume", "plan")
	require.NoError(t, err, out)
	assert.Contains(t, out, "resumed plan: the daemon queues the engine")
	assert.Equal(t, handed{sess: 7, run: "plan", resume: true, lockFree: true}, (*calls)[1])
}
