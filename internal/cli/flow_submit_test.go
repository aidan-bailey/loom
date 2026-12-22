package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const submitBudget = "draft $15; run $43 (estimate 2026-11-30)"

// submitPlan is a plan whose head names its spec and, when budget is not "",
// holds the Budget line.
func submitPlan(budget string) string {
	text := "# A plan\n\n**Spec:** docs/spec.md\n"
	if budget != "" {
		text += "**Budget:** " + budget + "\n"
	}
	return text + "\n## Stories\n\n- **Story 1: The core**\n"
}

// commitAll commits every change under the working directory (the fixture's
// repository).
func commitAll(t *testing.T, msg string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", msg}} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

// commitPaths commits only the named paths, so a break made earlier (a dirty
// file) stays dirty.
func commitPaths(t *testing.T, msg string, paths ...string) {
	t.Helper()
	add := append([]string{"add", "--"}, paths...)
	commit := append([]string{"commit", "-q", "-m", msg, "--"}, paths...)
	for _, args := range [][]string{add, commit} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

// submitEnv is draftStartFixture with the submit's seams: LOOM_LAUNCH set, a
// committed plan that has a Budget line, an estimate of "E\n", and a sender
// that records the request and answers InstanceID 4.
type submitEnv struct {
	*draftEnv
	sent     []core.FlowSubmit
	estimate func(root, plan string) (string, error)
}

func submitFixture(t *testing.T) *submitEnv {
	t.Helper()
	env := &submitEnv{draftEnv: draftStartFixture(t)}
	t.Setenv(claudemod.EnvLaunch, "L1")
	require.NoError(t, os.WriteFile(filepath.Join("docs", "plan.md"), []byte(submitPlan(submitBudget)), 0o600))
	commitAll(t, "plan")
	env.estimate = func(string, string) (string, error) { return "E\n", nil }
	oldEstimate, oldSend := submitEstimate, sendSubmit
	submitEstimate = func(root, plan string) (string, error) { return env.estimate(root, plan) }
	sendSubmit = func(_ *cobra.Command, s core.FlowSubmit) (core.InstanceID, error) {
		env.sent = append(env.sent, s)
		return 4, nil
	}
	t.Cleanup(func() { submitEstimate, sendSubmit = oldEstimate, oldSend })
	return env
}

// runSubmit runs `loom flow submit args…`.
func runSubmit(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := newFlowCmd()
	var out, errOut strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(append([]string{"submit"}, args...))
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func repoTop(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func TestFlowSubmit_SendsTheSkeletonAndPrintsTheGate(t *testing.T) {
	env := submitFixture(t)
	out, _, err := runSubmit(t, "docs/plan.md")
	require.NoError(t, err)
	assert.Equal(t, "submitted docs/plan.md: the first gate is on the board; end your turn here\n", out)
	require.Len(t, env.sent, 1)
	assert.Equal(t, core.FlowSubmit{
		Launch: "L1", Worktree: repoTop(t), Plan: "docs/plan.md", Spec: "docs/spec.md", Part: "2 of 3",
		Budget:   submitBudget,
		Stories:  []flowpipe.Entry{{ID: "1", Title: "The core", Tier: "deep", Form: "mechanical"}},
		Estimate: "E\n",
	}, env.sent[0])
}

func TestFlowSubmit_FromASubdirectorySendsTheRepositoryTop(t *testing.T) {
	env := submitFixture(t)
	top := repoTop(t)
	t.Chdir(filepath.Join(top, "docs"))
	_, _, err := runSubmit(t, "plan.md")
	require.NoError(t, err)
	require.Len(t, env.sent, 1)
	assert.Equal(t, top, env.sent[0].Worktree)
	assert.Equal(t, "docs/plan.md", env.sent[0].Plan)
}

// submitRefusals are the checks of spec T2 as one case each: what breaks the
// submit, and the line its refusal holds.
var submitRefusals = []struct {
	name   string
	break_ func(t *testing.T, env *submitEnv)
	want   string
}{
	{"no launch", func(t *testing.T, _ *submitEnv) { t.Setenv(claudemod.EnvLaunch, "") },
		"loom flow submit: runs inside a session loom launched: $LOOM_LAUNCH is not set"},
	{"the skeleton check", func(_ *testing.T, env *submitEnv) { env.tools.skeletonFails = "FAIL plan: x" },
		"loom flow check-plan --skeleton failed:\nFAIL plan: x"},
	{"no budget line", func(t *testing.T, _ *submitEnv) {
		require.NoError(t, os.WriteFile("docs/plan.md", []byte(submitPlan("")), 0o600))
		commitPaths(t, "no budget", "docs/plan.md")
	}, "the skeleton has no **Budget:** line"},
	{"a dirty tree", func(t *testing.T, _ *submitEnv) {
		require.NoError(t, os.WriteFile("scratch.txt", []byte("x"), 0o600))
	}, "the tree isn't clean:"},
	{"a spec in no commit", func(t *testing.T, _ *submitEnv) { uncommitSpec(t) }, "docs/spec.md is not committed"},
	{"the permission mode", func(t *testing.T, _ *submitEnv) { setPermissionMode(t, "default") }, "the submit's agents would run headless"},
	{"the doctor", func(_ *testing.T, env *submitEnv) { env.tools.doctorFails = "FAIL roster: x" },
		"loom flow conf doctor failed:\nFAIL roster: x"},
	{"the repo's own roster", func(t *testing.T, _ *submitEnv) { ownRoster(t) },
		"this repo defines its own roster (.claude/agents/plan-execution-supervisor.md)"},
	{"the estimate failing", func(_ *testing.T, env *submitEnv) {
		env.estimate = func(string, string) (string, error) { return "", errors.New("no records") }
	}, "loom flow estimate failed: no records"},
	{"an estimate over the bound", func(_ *testing.T, env *submitEnv) {
		env.estimate = func(string, string) (string, error) { return strings.Repeat("x", flowpipe.MaxEstimate+1), nil }
	}, "the estimate is 16385 bytes, over the 16384 the first gate stores"},
}

// uncommitSpec removes the spec from HEAD and keeps the file, ignored, so the
// tree is clean.
func uncommitSpec(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{{"rm", "-q", "--cached", "docs/spec.md"}, {"commit", "-q", "-m", "rm spec"}} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	top := repoTop(t)
	f, err := os.OpenFile(filepath.Join(top, ".git", "info", "exclude"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString("docs/spec.md\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// ownRoster commits a repo-level supervisor definition.
func ownRoster(t *testing.T) {
	t.Helper()
	p := filepath.Join(".claude", "agents", "plan-execution-supervisor.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
	require.NoError(t, os.WriteFile(p, []byte("---\nname: x\n---\n"), 0o600))
	commitAll(t, "own roster")
}

func TestFlowSubmit_EachCheckRefusesWithExit2AndSendsNothing(t *testing.T) {
	for _, c := range submitRefusals {
		env := submitFixture(t)
		c.break_(t, env)
		_, _, err := runSubmit(t, "docs/plan.md")
		var exit *ExitError
		require.ErrorAs(t, err, &exit, c.name)
		assert.Equal(t, exitUsage, exit.Code, c.name)
		assert.True(t, strings.HasPrefix(exit.Msg, "loom flow submit: "), c.name+": "+exit.Msg)
		assert.Contains(t, exit.Msg, c.want, c.name)
		assert.Empty(t, env.sent, c.name)
	}
}

func TestFlowSubmit_ChecksRunInTheOrderOfSpecT2(t *testing.T) {
	byName := map[string]func(t *testing.T, env *submitEnv){}
	for _, c := range submitRefusals {
		byName[c.name] = c.break_
	}
	for _, pair := range [][2]string{
		{"the skeleton check", "no budget line"},
		{"no budget line", "a dirty tree"},
		{"a dirty tree", "the permission mode"},
		{"the permission mode", "the doctor"},
		{"the doctor", "the repo's own roster"},
		{"the repo's own roster", "the estimate failing"},
	} {
		env := submitFixture(t)
		// The later break first: the earlier one may commit or dirty the tree.
		byName[pair[1]](t, env)
		byName[pair[0]](t, env)
		_, _, err := runSubmit(t, "docs/plan.md")
		var exit *ExitError
		require.ErrorAs(t, err, &exit, pair)
		for _, c := range submitRefusals {
			if c.name == pair[0] {
				assert.Contains(t, exit.Msg, c.want, pair[0]+" before "+pair[1])
			}
		}
		assert.Empty(t, env.sent)
	}
}

func TestFlowSubmit_IsNotRefusedInsideAProcessLoomLaunched(t *testing.T) {
	env := submitFixture(t)
	for _, name := range []string{"LOOM_FLOW_AGENT", "LOOM_FLOW_RUN", "LOOM_JOB", "LOOM_DAEMON_CHILD"} {
		t.Setenv(name, "1")
	}
	_, _, err := runSubmit(t, "docs/plan.md")
	require.NoError(t, err)
	assert.Len(t, env.sent, 1)
}

func TestFlowSubmit_TheDaemonsRefusalIsExit2(t *testing.T) {
	env := submitFixture(t)
	sendSubmit = submitToDaemon
	_, _, err := runSubmit(t, "docs/plan.md")
	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, exitUsage, exit.Code)
	assert.Equal(t, "loom flow submit: the launch is no served session's", exit.Msg)

	env.d.srv.Close()
	_, _, err = runSubmit(t, "docs/plan.md")
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, exitNotRun, exit.Code)
}

// runPipelines runs `loom flow pipelines`.
func runPipelines(t *testing.T) (string, error) {
	t.Helper()
	cmd := newFlowCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"pipelines"})
	err := cmd.Execute()
	return out.String(), err
}

func TestFlowPipelines_ListsTheWorktreesRecords(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	for id, st := range map[string]string{"plan": flowpipe.StateEnded, "plan-2": flowpipe.StateDrafting} {
		require.NoError(t, flowpipe.Save(flowpipe.Path(state, id), &flowpipe.Record{
			Schema: flowpipe.Schema, ID: id, State: st, Plan: "docs/plan.md", Submitted: "2026-11-30T10:00:00Z"}))
	}
	require.NoError(t, os.WriteFile(filepath.Join(flowpipe.Dir(state), "broken.json"), []byte("{"), 0o600))

	out, err := runPipelines(t)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 3, out)
	assert.True(t, strings.HasPrefix(lines[0], "broken.json  unreadable: "), lines[0])
	assert.Contains(t, lines[0], "bad JSON")
	assert.Equal(t, "plan-2  drafting  docs/plan.md", lines[1])
	assert.Equal(t, "plan  ended  docs/plan.md", lines[2])
}

func TestFlowPipelines_NoRecordsPrintsNothingAndMakesNothing(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	out, err := runPipelines(t)
	require.NoError(t, err)
	assert.Empty(t, out)
	_, err = os.Stat(flowpipe.Dir(state))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestFlowPipelines_CallsNoDaemon(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	require.NoError(t, flowpipe.Save(flowpipe.Path(state, "plan"), &flowpipe.Record{
		Schema: flowpipe.Schema, ID: "plan", State: flowpipe.StateEnded, Plan: "docs/plan.md", Submitted: "2026-11-30T10:00:00Z"}))
	prev := Join
	Join = func() (*rpc.Client, error) { t.Fatalf("joined the daemon"); return nil, nil }
	t.Cleanup(func() { Join = prev })
	out, err := runPipelines(t)
	require.NoError(t, err)
	assert.Equal(t, "plan  ended  docs/plan.md\n", out)
}

func TestSubmitEstimate_NamesTheException(t *testing.T) {
	root, _ := stubFlowRoot(t, map[string]stubScript{"plan_estimate.py": {errOut: trace, code: 1}})
	_, err := submitEstimate(root, "docs/plan.md")
	assert.ErrorContains(t, err, "plan_estimate.py exited 1")
	assert.ErrorContains(t, err, "ValueError: bad byte")
}
