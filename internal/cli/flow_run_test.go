package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRunClaude is a claude for the run engine's tests (flow in loom part
// 3b): it logs its argv and environment under $FAKE_CLAUDE_LOG and answers
// by its prompt. A developer (Build Story, Fix) commits in its cwd before
// it reports DONE, Story 2's developer first asks a question, Story 3's
// developer ends with no result (no report), any other story's developer
// commits and reports DONE, Story 1's
// first review finds a Critical, any other review approves; Story 1's doc
// writer commits a doc, any other doc writer changes nothing; with
// $FAKE_SLOW set, Story 1's developer takes a few seconds.
const fakeRunClaude = `#!/bin/sh
n=$(ls "$FAKE_CLAUDE_LOG" | grep -c '\.args$')
printf '%s\n' "$@" > "$FAKE_CLAUDE_LOG/$n.args"
env > "$FAKE_CLAUDE_LOG/$n.env"
prompt=""; resume=""
while [ $# -gt 0 ]; do
  case "$1" in
    -p) prompt="$2"; shift 2;;
    --resume) resume="$2"; shift 2;;
    *) shift;;
  esac
done
printf '%s\n' '{"type":"system","subtype":"init","session_id":"sess-'$n'","model":"claude-fake"}'
result() { printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0.01,"session_id":"sess-'$n'","result":"'"$1"'"}'; }
commit() { git -c user.name=f -c user.email=f@f commit -q --allow-empty -m "$1" >/dev/null 2>&1; }
if [ -n "$resume" ]; then commit resumed; result 'resumed\nSTATUS: DONE'; exit 0; fi
case "$prompt" in
  *"Update the docs for Story 1 "*) commit docs; result 'DOC: README.md the new flag\nSTATUS: DONE';;
  *"Update the docs for Story"*) result 'nothing to change\nSTATUS: DONE';;
  *"Build Story 1"*) [ -n "$FAKE_SLOW" ] && sleep 4; commit s1; result 'built\nDEVIATION: renamed x\nSTATUS: DONE';;
  *"Build Story 2"*) result 'need one\nSTATUS: NEEDS_CONTEXT\nQUESTION: Which colour?';;
  *"Build Story 3"*) ;;
  *"Build Story"*) commit dev; result 'built\nSTATUS: DONE';;
  *"Fix "*) commit fix; result 'fixed\nSTATUS: DONE';;
  *"Review Story 1"*) result 'FINDING: Critical a.go:3 guard it\nVERDICT: CHANGES_REQUESTED\nSTATUS: DONE';;
  *) result 'VERDICT: APPROVED\nSTATUS: DONE';;
esac
`

// fakeRunTools is runTools with a fixed plan of stories, whose check-plan
// fails with fails when it is set.
type fakeRunTools struct {
	stories     []flowrun.Story
	fails       string
	generated   string // the supervisor block's Generated line's list, when set
	constraints bool   // check-plan's `constraints`: the plan has a Global Constraints block
}

func (f fakeRunTools) Doctor() (string, bool, error) { return "OK: everything", true, nil }
func (f fakeRunTools) CheckPlan(string) ([]byte, string, error) {
	if f.fails != "" {
		return nil, f.fails, nil
	}
	out := map[string]any{"spec": "docs/spec.md", "stories": f.stories}
	if f.constraints {
		out["constraints"] = true
	}
	b, err := json.Marshal(out)
	return b, "", err
}
func (f fakeRunTools) Show() (string, error) {
	generated := ""
	if f.generated != "" {
		generated = "Generated files: " + f.generated + "\n"
	}
	return "[supervisor]\nProfile: /repo/.claude/flow.toml sha256:abcdefabcdef\nRecord copy in the repo: none\n" + generated + "\n" +
		"[developer]\nPrefix: none\n\n[verifier]\nServices: none\n\n[reviewer]\nPrefix: none\n\n[doc-writer]\nPrefix for every check command: none\n", nil
}
func (f fakeRunTools) Services() ([]string, error)             { return nil, nil }
func (f fakeRunTools) Key() (string, error)                    { return "-the-repo", nil }
func (f fakeRunTools) Premises(string, string) (string, error) { return "", nil }
func (f fakeRunTools) Conformance(_, story, _, _ string) (string, error) {
	return "conformance of " + story + "\n", nil
}
func (f fakeRunTools) DocsCheck(string, string) ([]string, error) { return nil, nil }
func (f fakeRunTools) Costs(run string) (string, error) {
	return "COST of " + run + "\n<!-- agent-costs {} -->\n<!-- agent-costs-managers {\"m1\": [\"claude-fake\"]} -->", nil
}

func runStory(id, developer string) flowrun.Story {
	return flowrun.Story{ID: id, Line: 10, End: 20, Developer: developer, Tier: "deep", Verify: "true"}
}

// runFixture is agentFixture with the run engine's fakes: the roster's
// agents, a fake claude that commits, the stories' tools, gates of `true`,
// a git repo as the working directory, and an engine job that exits at
// once (each test runs the engine in-process). It returns the state dir
// and the fake claude's log dir.
func runFixture(t *testing.T, stories ...flowrun.Story) (*testDaemon, string, string) {
	t.Helper()
	d, conf, logDir := agentFixture(t, "junior-dev", "intermediate-dev", "senior-dev", "story-reviewer", "code-quality-reviewer", "premise-check", "doc-writer")
	bin := filepath.Dir(firstOnPath(t, "claude"))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeRunClaude), 0o700))
	conf.gates = []string{"RUN true"}
	oldTools, oldEngine := newRunTools, engineArgv
	newRunTools = func(string) runTools { return fakeRunTools{stories: stories} }
	engineArgv = func(string) ([]string, error) { return []string{"true"}, nil }
	t.Cleanup(func() { newRunTools, engineArgv = oldTools, oldEngine })
	repo := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "docs"), 0o700))
	for _, name := range []string{"plan.md", "2026-11-06-the-plan.md"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", name), []byte("# A plan\n\n**Design stage:** 1 session, 20 minutes\n"), 0o600))
	}
	// The spec fakeRunTools.CheckPlan names, committed at the base as a
	// production run's is: the real Answers reads it, and the manager's prefix
	// is its text at the base.
	require.NoError(t, os.WriteFile(filepath.Join(repo, "docs", "spec.md"), []byte("# A spec\n"), 0o600))
	// The repository has an identity of its own: the engine commits an owner's
	// answer to the spec, and a record's copy, with whatever the repository holds.
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "t"}, {"config", "user.email", "t@t"}, {"add", "docs"}, {"commit", "-q", "-m", "base"}} {
		require.NoError(t, exec.Command("git", append([]string{"-C", repo}, args...)...).Run())
	}
	t.Chdir(repo)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "m1")
	t.Setenv(sched.EnvJob, "")
	t.Setenv(envFlowRun, "")
	setPermissionMode(t, "auto")
	return d, conf.state, logDir
}

// setPermissionMode writes mode as the global config's Claude permission
// mode, which a run's headless agents run in.
func setPermissionMode(t *testing.T, mode string) {
	t.Helper()
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	cfg := config.DefaultConfig()
	cfg.ClaudePermissionMode = &mode
	require.NoError(t, config.SaveConfigTo(cfg, dir))
}

func firstOnPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	require.NoError(t, err)
	return p
}

// runRun runs `loom flow run args…` with stdin.
func runRun(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	return runRunCtx(t, context.Background(), stdin, args...)
}

func runRunCtx(t *testing.T, ctx context.Context, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := newFlowCmd()
	var out, errOut strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append([]string{"run"}, args...))
	err := cmd.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

func TestFlowRun_EndToEnd(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"), runStory("2", "intermediate-dev"))
	out, _, err := runRun(t, "", "start", "docs/2026-11-06-the-plan.md")
	require.NoError(t, err, out)
	assert.Equal(t, "started 2026-11-06-the-plan, job 1\n", out)
	j := d.job(1)
	assert.Equal(t, sched.KindRun, j.Kind, "the engine is a run job")
	id := "2026-11-06-the-plan"

	out, _, err = runRun(t, "", "engine", id)
	require.NoError(t, err, out)
	out, _, err = runRun(t, "", "wait", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, "parked "+id+": needs-context (story 2)\nWhich colour?\n")
	assert.Contains(t, out, "answer with: an answer (loom flow run answer "+id+" --from spec|owner < answer)")

	out, _, err = runRun(t, "Blue.", "answer", id, "--from", "owner")
	require.NoError(t, err, out)
	assert.Regexp(t, `^answered `+id+`: engine job \d+\n$`, out)

	out, _, err = runRun(t, "", "engine", id)
	require.NoError(t, err, out)
	out, _, err = runRun(t, "", "wait", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, "ended "+id+": done\nstories: 2 of 2\nrecord: ")

	st, err := flowrun.Load(filepath.Join(state, "runs", id+".json"))
	require.NoError(t, err)
	var built []string
	managerSteps := 0
	for _, name := range st.Agents {
		if strings.Contains(name, "-mgr-") {
			managerSteps++
			continue
		}
		built = append(built, name)
	}
	assert.Equal(t, 1, managerSteps, "story 2's NEEDS_CONTEXT went to the manager first")
	assert.Equal(t, []string{id + "-s1-dev1", id + "-s1-review1", id + "-s1-fix1", id + "-s1-review2", id + "-s1-docs1",
		id + "-s2-dev1", id + "-s2-review1", id + "-s2-docs1", id + "-final-review1"}, built)
	assert.Equal(t, []string{id + "-s1-gates1", id + "-s1-gates2", id + "-s1-gates3", id + "-s2-gates1", id + "-final-gates1"}, st.Gates,
		"the fix and the doc pass were gated again")
	assert.True(t, st.Docs, "start switches the doc pass on when the profile prints its block")
	assert.Equal(t, []string{"m1"}, st.Managers)
	record, err := os.ReadFile(st.Record)
	require.NoError(t, err)
	text := string(record)
	assert.Contains(t, st.Record, filepath.Join("records", "-the-repo", st.Start[:10]+"-the-plan.md"))
	assert.Contains(t, text, "- Plan: docs/2026-11-06-the-plan.md (2 stories)")
	assert.Contains(t, text, "- Design stage: 1 session, 20 minutes")
	assert.Contains(t, text, "- Started from: claude-fake m1")
	assert.Contains(t, text, "COST of "+id)
	assert.Contains(t, text, "| 1 | intermediate-dev | deep | full | 3 | done | 1 | 0 | 0 | 1/0/0 | no | 1 | 0 |")
	assert.Contains(t, text, "- Questions: 1; answered by the manager: 0; from the spec: 0; by the owner: 1.")
	assert.Contains(t, text, "- Asked (needs-context, Story 2): Which colour?\n  Answered by the owner: Blue.")
	require.Len(t, st.Answers, 1)
	assert.Equal(t, flowrun.FromOwner, st.Answers[0].From)
}

// Each engine agent pre-loads the package rules its scope covers (package
// rules spec §2): Story 1's developer, fixer and reviewers get pkg's from
// its Files line; its doc writer and the final review, whose diffs (the
// fake's empty commits) name no file, get none.
func TestFlowRun_AgentsPreloadTheirPackageRules(t *testing.T) {
	s := runStory("1", "intermediate-dev")
	s.Files = []string{"pkg/a.go"}
	_, state, logDir := runFixture(t, s)
	repo, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "pkg"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "pkg", "CLAUDE.md"), []byte(strings.Repeat("r", 2047)+"\n"), 0o600))
	gitIn(t, repo, "add", "pkg")
	gitIn(t, repo, "commit", "-q", "-m", "pkg rules")
	id := "2026-11-06-the-plan"
	out, _, err := runRun(t, "", "start", "docs/2026-11-06-the-plan.md")
	require.NoError(t, err, out)
	out, _, err = runRun(t, "", "engine", id)
	require.NoError(t, err, out)
	out, _, err = runRun(t, "", "wait", id)
	require.NoError(t, err, out)
	require.Contains(t, out, "ended "+id+": done")

	read := func(name string) *agentRun {
		t.Helper()
		r, err := readAgentRun(agentPath(filepath.Join(state, "agents"), id+"-"+name))
		require.NoError(t, err)
		return r
	}
	dev := read("s1-dev1")
	pkg := filepath.Join(dev.Cwd, "pkg")
	assert.Equal(t, []string{pkg}, dev.Rules)
	assert.Equal(t, 2048, dev.RulesBytes)
	for _, name := range []string{"s1-review1", "s1-fix1", "s1-review2"} {
		assert.Equal(t, []string{pkg}, read(name).Rules, name)
	}
	assert.Empty(t, read("s1-docs1").Rules, "the doc writer's diff names no file")
	assert.Empty(t, read("final-review1").Rules, "nor does the run's")

	argFiles, err := filepath.Glob(filepath.Join(logDir, "*.args"))
	require.NoError(t, err)
	found := false
	for _, f := range argFiles {
		args, err := os.ReadFile(f)
		require.NoError(t, err)
		if !strings.Contains(string(args), "Build Story 1") {
			continue
		}
		found = true
		assert.Contains(t, string(args), "\n--add-dir\n"+pkg+"\n")
		env, err := os.ReadFile(strings.TrimSuffix(f, ".args") + ".env")
		require.NoError(t, err)
		assert.Contains(t, string(env), "\n"+envRulesFromDirs+"=1\n")
	}
	assert.True(t, found, "the developer's job ran")

	st, err := flowrun.Load(filepath.Join(state, "runs", id+".json"))
	require.NoError(t, err)
	record, err := os.ReadFile(st.Record)
	require.NoError(t, err)
	assert.Contains(t, string(record), "\n- Package rules: 4 of 6 agent runs pre-loaded rules, 2.0 KB a run, most 2.0 KB ("+id+"-s1-dev1, intermediate-dev)\n")
}

// gitIn runs git args in dir, failing the test on an error.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// The manager's commit to the plan while it answers rides with the answer,
// so the next dispatch doesn't park on it as tree-moved (2026-11-06).
func TestFlowRun_AnAnswerTakesTheManagersPlanCommit(t *testing.T) {
	_, _, _ = runFixture(t, runStory("1", "intermediate-dev"), runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/2026-11-06-the-plan.md")
	require.NoError(t, err)
	id := "2026-11-06-the-plan"
	_, _, err = runRun(t, "", "engine", id)
	require.NoError(t, err)
	out, _, err := runRun(t, "", "wait", id)
	require.NoError(t, err, out)
	require.Contains(t, out, "parked "+id+": needs-context (story 2)")

	require.NoError(t, os.WriteFile(filepath.Join("docs", "2026-11-06-the-plan.md"), []byte("# A plan, amended\n"), 0o600))
	gitIn(t, ".", "commit", "-q", "-am", "docs: the manager's answer")
	head := gitIn(t, ".", "rev-parse", "HEAD")
	out, _, err = runRun(t, "Blue.", "answer", id, "--from", "spec")
	require.NoError(t, err, out)
	assert.Contains(t, out, "the run takes HEAD "+head[:9]+" with the answer")

	_, _, err = runRun(t, "", "engine", id)
	require.NoError(t, err)
	out, _, err = runRun(t, "", "wait", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, "ended "+id+": done", "no tree-moved question")
}

// An agent that wrote no report parks with its job's output.log to read,
// and the manager's decision reaches the retried agent's brief (feedback
// thread 12).
func TestFlowRun_AFailedAgentPointsAtItsLogAndRetriesWithTheDecision(t *testing.T) {
	_, state, logDir := runFixture(t, runStory("3", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)
	require.Equal(t, flowrun.KindAgentFailed, st.Question.Kind)
	require.Len(t, st.Question.Paths, 1)
	assert.Equal(t, "output.log", filepath.Base(st.Question.Paths[0]), "no report.md was written")
	assert.FileExists(t, st.Question.Paths[0])

	out, _, err := runRun(t, "Merge main first.", "answer", "plan", "--from", "owner")
	require.NoError(t, err, out)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	args, err := os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, string(args), "Merge main first.", "the retried developer's brief")
}

// planEditFixture is a run of Stories 1, 2 and 4 parked on Story 2's
// question, whose check-plan the test changes through the tools it returns.
func planEditFixture(t *testing.T) (*fakeRunTools, string) {
	t.Helper()
	stories := []flowrun.Story{runStory("1", "intermediate-dev"), runStory("2", "intermediate-dev"), runStory("4", "intermediate-dev")}
	stories[1].Line, stories[1].End, stories[2].Line, stories[2].End = 30, 40, 50, 60
	_, state, _ := runFixture(t, stories...)
	tools := &fakeRunTools{stories: stories}
	newRunTools = func(string) runTools { return *tools } // runFixture's cleanup restores it
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	require.Equal(t, "needs-context", st.Question.Kind)
	return tools, filepath.Join(state, "runs", "plan.json")
}

// editPlan commits an edit to the plan, and to code.go too when code is set.
func editPlan(t *testing.T, code bool) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join("docs", "plan.md"), []byte("# A plan, amended\n"), 0o600))
	gitIn(t, ".", "add", "docs/plan.md")
	if code {
		require.NoError(t, os.WriteFile("code.go", []byte("package x\n"), 0o600))
		gitIn(t, ".", "add", "code.go")
	}
	gitIn(t, ".", "commit", "-q", "-m", "docs: the manager's answer")
}

func storyRanges(st *flowrun.State) [][2]int {
	var out [][2]int
	for _, s := range st.Stories {
		out = append(out, [2]int{s.Line, s.End})
	}
	return out
}

// A plan edit inside Story 2, taken with the answer, moves Story 2's range
// and Story 4's, and the next briefs carry them (feedback thread 14).
func TestFlowRun_AnAnswerRereadsTheStoriesOfAnEditedPlan(t *testing.T) {
	tools, path := planEditFixture(t)
	logDir := os.Getenv("FAKE_CLAUDE_LOG")
	editPlan(t, false)
	tools.stories[1].End, tools.stories[2].Line, tools.stories[2].End = 45, 55, 65
	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "spec")
	require.NoError(t, err, out)
	assert.Contains(t, out, "the plan changed since the question: its stories' plan lines are now Story 1 10-20, Story 2 30-45, Story 4 55-65\n")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, [][2]int{{10, 20}, {30, 45}, {55, 65}}, storyRanges(st))

	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Done, st.Status)
	prompts := map[string]string{}
	argFiles, err := filepath.Glob(filepath.Join(logDir, "*.args"))
	require.NoError(t, err)
	for _, f := range argFiles {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, who := range []string{"Review Story 2", "Build Story 4"} {
			if strings.Contains(string(b), who) {
				prompts[who] = string(b)
			}
		}
	}
	assert.Contains(t, prompts["Review Story 2"], "plan lines 30-45")
	assert.Contains(t, prompts["Build Story 4"], "plan lines 55-65")
}

// A plan edit check-plan fails on, or one that changes the stories, is
// refused, and the run stays parked as it was; a tree-moved continue
// re-reads the stories too.
func TestFlowRun_AnAnswerRefusesAPlanItCantReread(t *testing.T) {
	tools, path := planEditFixture(t)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	editPlan(t, false)

	tools.stories = tools.stories[:2]
	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), out)
	assert.ErrorContains(t, err, "the plan's stories are now stories 1, 2, and the run's are stories 1, 2, 4")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing saved")

	tools.stories = []flowrun.Story{runStory("1", "intermediate-dev"), runStory("2", "intermediate-dev"), runStory("4", "intermediate-dev")}
	tools.fails = "FAIL: Story 4 has no Verify line"
	_, _, err = runRun(t, "Blue.", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "FAIL: Story 4 has no Verify line")
	after, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "nothing saved")

	tools.fails = ""
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Question = &flowrun.Question{Key: "tree:plan-s4-dev1", Kind: flowrun.KindTreeMoved, Text: "moved", At: st.Question.At}
	require.NoError(t, flowrun.Save(path, st))
	editPlan(t, true) // a code commit too, which the answer doesn't take
	tools.stories[1].Line, tools.stories[1].End, tools.stories[2].Line, tools.stories[2].End = 30, 41, 51, 61
	out, _, err = runRun(t, "continue", "answer", "plan", "--from", "spec")
	require.NoError(t, err, out)
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, [][2]int{{10, 20}, {30, 41}, {51, 61}}, storyRanges(st))
}

func TestTakenHead(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	for _, f := range []string{"plan.md", "spec.md", "code.go"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, f), []byte("v1\n"), 0o600))
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "base")
	at := gitIn(t, repo, "rev-parse", "HEAD")
	st := &flowrun.State{Common: flowrun.Common{Plan: "plan.md", Spec: "spec.md", Question: &flowrun.Question{At: at}}}
	fx := &runFX{cwd: repo}
	edit := func(f string) {
		require.NoError(t, os.WriteFile(filepath.Join(repo, f), []byte("v2\n"), 0o600))
		gitIn(t, repo, "commit", "-q", "-am", "edit "+f)
	}

	assert.Empty(t, takenHead(fx, st), "HEAD where the engine left it")
	edit("spec.md")
	edit("plan.md")
	head := gitIn(t, repo, "rev-parse", "HEAD")
	assert.Equal(t, head, takenHead(fx, st), "the manager's spec and plan commits")

	require.NoError(t, os.WriteFile(filepath.Join(repo, "code.go"), []byte("dirty\n"), 0o600))
	assert.Empty(t, takenHead(fx, st), "a dirty tree")
	gitIn(t, repo, "checkout", "-q", "code.go")

	edit("code.go")
	assert.Empty(t, takenHead(fx, st), "a commit beyond the spec and plan")

	gitIn(t, repo, "reset", "-q", "--hard", at)
	gitIn(t, repo, "commit", "-q", "--amend", "-m", "base, rewritten")
	edit("plan.md")
	assert.Empty(t, takenHead(fx, st), "a HEAD that doesn't descend from the recorded one")

	assert.Empty(t, takenHead(fx, &flowrun.State{Common: flowrun.Common{Plan: "plan.md", Question: &flowrun.Question{}}}), "a question parked before At was recorded")
}

func TestFlowRun_ARestartedEngineFollowsWhatItQueued(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	t.Setenv("FAKE_SLOW", "1")
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := runRunCtx(t, ctx, "", "engine", "plan")
		done <- err
	}()
	record := filepath.Join(state, "agents", "plan-s1-dev1.json")
	require.Eventually(t, func() bool { _, err := os.Stat(record); return err == nil }, 30*time.Second, 20*time.Millisecond)
	cancel()
	err = <-done
	assert.Equal(t, exitNotRun, exitCode(t, err), "an engine whose wait ends stops, leaving the run running")

	out, _, err := runRun(t, "", "engine", "plan")
	require.NoError(t, err, out)
	n := 0
	for _, j := range d.jobs() {
		if strings.HasPrefix(j.Description, "agent plan-s1-dev1:") {
			n++
		}
	}
	assert.Equal(t, 1, n, "the restarted engine followed the agent job it had queued")
	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, flowrun.Done, st.Status)
}

func TestFlowRun_Refusals(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))

	_, _, err := runRun(t, "x", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitNotRun, exitCode(t, err), "no run of that name")
	_, _, err = runRun(t, "x", "answer", "plan")
	assert.Equal(t, exitUsage, exitCode(t, err), "an answer without --from")
	_, _, err = runRun(t, "x", "answer", "plan", "--from", "manager")
	assert.Equal(t, exitUsage, exitCode(t, err), "--from takes spec or owner")

	require.NoError(t, os.WriteFile("dirt.txt", []byte("x"), 0o600))
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err), "a dirty tree")
	require.NoError(t, os.Remove("dirt.txt"))

	// Headless agents can write only in auto or bypassPermissions (thread 7).
	for _, mode := range []string{"default", "acceptEdits", "plan", "dontAsk", "manual"} {
		setPermissionMode(t, mode)
		_, _, err = runRun(t, "", "start", "docs/plan.md")
		assert.Equal(t, exitUsage, exitCode(t, err), "permission mode %s", mode)
		assert.ErrorContains(t, err, "claude_permission_mode")
		assert.NoFileExists(t, filepath.Join(state, "runs", "plan.json"), "nothing written or queued")
	}
	setPermissionMode(t, "bypassPermissions")
	_, _, err = runRun(t, "", "cancel", "plan")
	assert.Equal(t, exitNotRun, exitCode(t, err), "still no run")
	setPermissionMode(t, "auto")

	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err), "a run not ended")
	_, _, err = runRun(t, "Blue.", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "an answer to a running run")

	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	_, _, err = runRun(t, "accept", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "a word a needs-context question doesn't take")
	_, _, err = runRun(t, "", "resume", "plan")
	assert.Equal(t, exitUsage, exitCode(t, err), "resume of a parked run")

	path := filepath.Join(state, "runs", "plan.json")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Question = &flowrun.Question{Key: "tree:x", Kind: flowrun.KindTreeMoved, Text: "moved"}
	require.NoError(t, flowrun.Save(path, st))
	require.NoError(t, os.WriteFile("dirt.txt", []byte("x"), 0o600))
	_, _, err = runRun(t, "continue", "answer", "plan", "--from", "spec")
	assert.Equal(t, exitUsage, exitCode(t, err), "continue with a dirty tree")
	require.NoError(t, os.Remove("dirt.txt"))

	t.Setenv("LOOM_FLOW_ROOT", "")
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitNotRun, exitCode(t, err), "outside a session")
}

func TestFlowRun_CancelEndsTheRunAndWritesItsRecord(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)

	out, _, err := runRun(t, "", "cancel", "plan")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "cancelled plan\nrecord: "), out)
	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
	record, err := os.ReadFile(st.Record)
	require.NoError(t, err)
	assert.Contains(t, string(record), "- Ended: cancelled")

	out, _, err = runRun(t, "", "wait", "plan")
	assert.Equal(t, 1, exitCode(t, err), out)
	assert.Contains(t, out, "ended plan: cancelled")
}

func TestFlowRun_LostEngineSaysResume(t *testing.T) {
	runFixture(t, runStory("1", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)

	out, _, err := runRun(t, "", "wait", "plan")
	assert.Equal(t, 1, exitCode(t, err), out)
	assert.Contains(t, out, "lost plan: the engine (job 1) ended done without parking; loom flow run resume plan carries on")

	out, _, err = runRun(t, "", "resume", "plan")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 2\n", out)
}

func TestFlowRun_TheEngineMarksItsJobs(t *testing.T) {
	_, _, logDir := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	t.Setenv(sched.EnvJob, "1") // as the shim sets it for the engine's job
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	assert.Equal(t, "1", jobEnv(t, logDir, "0.env")[envFlowRun], "an agent of the run carries the run's job, which a pause spares")
}

func TestBudgetLine(t *testing.T) {
	assert.Equal(t, "draft $30; run $25 (estimate 2026-11-16)", budgetLine("# P\n\n**Spec:** `s.md`\n**Budget:** draft $30; run $25 (estimate 2026-11-16)\n\n## Stories\n"))
	assert.Empty(t, budgetLine("# P\n\n**Spec:** `s.md`\n"))
	assert.Empty(t, budgetLine("# P\n\n## Story 1: x\n\n**Budget:** draft $1; run $2 (estimate 2026-11-16)\n"), "a line inside a story is not the plan's")
}

func TestPartLine(t *testing.T) {
	assert.Equal(t, "2 of 3", partLine("# P\n\n**Spec:** `s.md`\n**Part:** 2 of 3\n\n## Stories\n"))
	assert.Equal(t, "2 of 3", partLine("**Part:** 2 of 3.\n"))
	assert.Empty(t, partLine("# P\n\n**Spec:** `s.md`\n"))
	assert.Empty(t, partLine("# P\n\n## Story 1: x\n\n**Part:** 2 of 3\n"), "a line inside a story is not the plan's")
}

// The judge names its manager step in the run's state before any agent
// exists, so a parked run's last step may have no record: cancel leaves it
// alone and ends the run.
func TestFlowRun_CancelSkipsALastStepWithNoRecord(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.NotEmpty(t, st.Agents)
	last := st.Agents[len(st.Agents)-1]
	require.Contains(t, last, "-mgr-", "the judge's manager step is the run's last, and started no agent")
	require.NoFileExists(t, flowrun.AgentPath(filepath.Join(state, "agents"), last))

	out, _, err := runRun(t, "", "cancel", "plan")

	require.NoError(t, err, out)
	assert.Contains(t, out, "cancelled plan\n")
	st, err = flowrun.Load(path)
	require.NoError(t, err)
	assert.Equal(t, flowrun.Cancelled, st.Status)
}

// A last step that has a record is still cancelled: the guard skips only a
// step with none.
func TestFlowRun_CancelCancelsALastStepThatHasARecord(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	agents := filepath.Join(state, "agents")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Agents = append(st.Agents, "plan-s2-review1")
	require.NoError(t, flowrun.Save(path, st))
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-s2-review1", Role: "story-reviewer",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))

	out, _, err := runRun(t, "", "cancel", "plan")

	require.NoError(t, err, out)
	rec, err := flowrun.LoadAgent(agents, "plan-s2-review1")
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentCancelled, rec.Status, "the last step had a record, so cancel marked its run cancelled")
}

// A state dir's lock names the command whose refusal it is and its own file,
// is taken by one holder at a time, and is free again once released.
func TestLockStateDir_NamesItsCommandAndItsFile(t *testing.T) {
	dir := t.TempDir()
	old := runLockWait
	runLockWait = 50 * time.Millisecond
	t.Cleanup(func() { runLockWait = old })

	unlock, err := lockStateDir(dir, "drafts.lock", engineDraft)
	require.NoError(t, err)
	_, err = lockStateDir(dir, "drafts.lock", engineDraft)
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow draft: another command or an engine holds "+filepath.Join(dir, "drafts.lock"))
	other, err := lockStateDir(dir, "runs.lock", engineRun)
	require.NoError(t, err, "another file in the dir is another lock")
	other()

	unlock()
	again, err := lockStateDir(dir, "drafts.lock", engineDraft)
	require.NoError(t, err, "released")
	again()

	held, err := lockRunState(dir)
	require.NoError(t, err)
	_, err = lockRunState(dir)
	assert.ErrorContains(t, err, "loom flow run: another command or an engine holds "+filepath.Join(dir, "runs.lock"), "the run's own words are as they were")
	held()
}

// The mode check refuses every mode but auto and bypassPermissions, in the
// words of the command that asked.
func TestCheckAgentMode_NamesItsCommand(t *testing.T) {
	before := agentPermissionMode()
	t.Cleanup(func() { setPermissionMode(t, before) })
	for _, mode := range []string{"auto", "bypassPermissions"} {
		setPermissionMode(t, mode)
		assert.NoError(t, checkAgentMode(engineRun), mode)
		assert.NoError(t, checkAgentMode(engineDraft), mode)
	}
	setPermissionMode(t, "acceptEdits")
	err := checkAgentMode(engineDraft)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, `loom flow draft: the draft's agents would run headless in claude_permission_mode "acceptEdits"`)
	err = checkAgentMode(engineRun)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, `loom flow run: the run's agents would run headless in claude_permission_mode "acceptEdits"`)
}

// An engine job is a run job named for its command and its id, in the
// submitter's environment less the Claude session's variables and the mark
// the engine sets for itself; a refused submit is exit 125 saying so.
func TestQueueEngineJob_QueuesARunJobNamedForItsCommand(t *testing.T) {
	flowJobsDaemon(t)
	t.Setenv(envFlowRun, "7")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("LOOM_FLOWJOB_KEPT", "yes")
	var queued []sched.Submit
	old := submitFlowJob
	submitFlowJob = func(c *client, sub sched.Submit) (sched.JobID, error) {
		queued = append(queued, sub)
		return old(c, sub)
	}
	t.Cleanup(func() { submitFlowJob = old })
	dir := t.TempDir()

	var job sched.JobID
	err := flowDaemon(&cobra.Command{}, func(c *client) error {
		var err error
		job, err = c.queueEngineJob(engineDraft, "p-draft", []string{"true"}, dir)
		return err
	})
	require.NoError(t, err)
	require.Len(t, queued, 1)
	sub := queued[0]
	assert.Equal(t, sched.JobID(1), job)
	assert.Equal(t, sched.KindRun, sub.Kind)
	assert.Equal(t, "flow draft p-draft", sub.Description)
	assert.Equal(t, []string{"true"}, sub.Argv)
	assert.Equal(t, dir, sub.Cwd)
	assert.Contains(t, sub.Env, "LOOM_FLOWJOB_KEPT=yes", "the rest of the environment passes")
	assert.NotContains(t, sub.Env, envFlowRun+"=7", "the engine marks its own jobs")
	assert.NotContains(t, sub.Env, "CLAUDECODE=1", "the session's variables stay out")

	submitFlowJob = func(*client, sched.Submit) (sched.JobID, error) { return 0, errors.New("the queue is full") }
	err = flowDaemon(&cobra.Command{}, func(c *client) error {
		_, err := c.queueEngineJob(engineRun, "plan", []string{"true"}, dir)
		return err
	})
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "loom flow run: the engine was not queued: the queue is full")
}

// saveDraftState writes a draft state with the status to <state>/drafts/id.json.
func saveDraftState(t *testing.T, state, id, status string) {
	t.Helper()
	dir := filepath.Join(state, "drafts")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	st := &flowdraft.State{}
	st.Schema, st.ID, st.Status = flowdraft.Schema, id, status
	require.NoError(t, flowdraft.Save(filepath.Join(dir, id+".json"), st))
}

// One engine runs in a worktree: a run starts only when no draft is live, as
// a draft starts only when no run is. A state that can't be read is an
// error, never passed over.
func TestFlowRun_StartRefusesWhileADraftHasNotEnded(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	runState := filepath.Join(state, "runs", "plan.json")
	for _, status := range []string{flowcore.Running, flowcore.Parked} {
		saveDraftState(t, state, "plan-draft", status)
		_, _, err := runRun(t, "", "start", "docs/plan.md")
		assert.Equal(t, exitUsage, exitCode(t, err), status)
		assert.ErrorContains(t, err, "loom flow run: draft plan-draft hasn't ended here (loom flow draft show plan-draft)")
		assert.NoFileExists(t, runState, "nothing written or queued")
	}
	for _, status := range []string{flowcore.Done, flowcore.Stopped, flowcore.Cancelled} {
		saveDraftState(t, state, "plan-draft", status)
		out, _, err := runRun(t, "", "start", "docs/plan.md")
		require.NoError(t, err, status)
		assert.Regexp(t, `^started plan, job \d+\n$`, out, status)
		require.NoError(t, os.Remove(runState))
	}

	require.NoError(t, os.Remove(filepath.Join(state, "drafts", "plan-draft.json")))
	require.NoError(t, os.WriteFile(filepath.Join(state, "drafts", "bad.json"), []byte("{"), 0o600))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitNotRun, exitCode(t, err), "a draft state it can't read")
	assert.NoFileExists(t, runState)
	require.NoError(t, os.Remove(filepath.Join(state, "drafts", "bad.json")))

	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitUsage, exitCode(t, err), "a run not ended still refuses, in its own words")
	assert.ErrorContains(t, err, "loom flow run: run plan hasn't ended here (loom flow run show plan)")
}

// A start checks under both locks: a draft engine holds drafts.lock for its
// life, so a start can't go past it to write a state beside the draft's.
func TestFlowRun_StartTakesTheDraftsLock(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	drafts := filepath.Join(state, "drafts")
	require.NoError(t, os.MkdirAll(drafts, 0o700))
	old := runLockWait
	runLockWait = 100 * time.Millisecond
	t.Cleanup(func() { runLockWait = old })

	unlock, err := lockDraftState(drafts)
	require.NoError(t, err)
	_, _, err = runRun(t, "", "start", "docs/plan.md")
	assert.Equal(t, exitNotRun, exitCode(t, err), "a draft engine holds the lock")
	assert.ErrorContains(t, err, "loom flow run: another command or an engine holds "+filepath.Join(drafts, "drafts.lock"))
	assert.NoFileExists(t, filepath.Join(state, "runs", "plan.json"))
	unlock()

	_, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err, "released")
}

// A run's id is free only when no draft state holds it either: a run of
// plan-draft.md would take the id of plan.md's draft, and the two would share
// step names in the agents dir.
func TestFlowRun_StartSkipsAnIdADraftHolds(t *testing.T) {
	_, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	require.NoError(t, os.WriteFile(filepath.Join("docs", "plan-draft.md"), []byte("# A plan\n\n**Design stage:** 1 session, 20 minutes\n"), 0o600))
	gitIn(t, ".", "add", "docs/plan-draft.md") // a start refuses a tree that isn't clean
	gitIn(t, ".", "commit", "-q", "-m", "the plan")
	saveDraftState(t, state, "plan-draft", flowcore.Done)

	out, _, err := runRun(t, "", "start", "docs/plan-draft.md")
	require.NoError(t, err)
	assert.Regexp(t, `^started plan-draft-2, job \d+\n$`, out)
	assert.FileExists(t, filepath.Join(state, "runs", "plan-draft-2.json"))
	assert.NoFileExists(t, filepath.Join(state, "runs", "plan-draft.json"))
}

// stateHeld sees a run state, a draft state, and neither; a path it can't
// look at is an error, never "free".
func TestStateHeld(t *testing.T) {
	root := t.TempDir()
	dirs := &runDirs{runs: filepath.Join(root, "runs"), drafts: filepath.Join(root, "drafts")}
	require.NoError(t, os.MkdirAll(dirs.runs, 0o700))
	require.NoError(t, os.MkdirAll(dirs.drafts, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dirs.runs, "a-run.json"), []byte("{}"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirs.drafts, "a-draft.json"), []byte("{}"), 0o600))

	for id, want := range map[string]bool{"a-run": true, "a-draft": true, "neither": false} {
		held, err := stateHeld(dirs, id)
		require.NoError(t, err, id)
		assert.Equal(t, want, held, id)
	}

	file := filepath.Join(root, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err := stateHeld(&runDirs{runs: dirs.runs, drafts: file}, "neither")
	assert.Error(t, err, "a drafts dir that is a file can't be looked in")
}

// errPrintedStop is what a test's stop function returns in place of printing
// a parked or ended state.
var errPrintedStop = errors.New("the state was printed as it stands")

// draftView writes a draft state with the status and engine job to
// <state>/drafts/p-draft.json and is a load function over it, as waitEngine
// and engineLost read a state.
func draftView(t *testing.T, state, status string, engine int64) func() (engineView, error) {
	t.Helper()
	dir := filepath.Join(state, "drafts")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, "p-draft.json")
	st := &flowdraft.State{}
	st.Schema, st.ID, st.Status, st.Engine = flowdraft.Schema, "p-draft", status, engine
	require.NoError(t, flowdraft.Save(path, st))
	return func() (engineView, error) {
		got, err := flowdraft.Load(path)
		if err != nil {
			return engineView{}, err
		}
		return engineView{running: got.Status == flowcore.Running, engine: sched.JobID(got.Engine), stop: func() error { return errPrintedStop }}, nil
	}
}

// The line for a lost engine names the command that carries it on, and says
// of one with no result which kind of missing it is.
func TestLostEngine_NamesItsCommand(t *testing.T) {
	assert.Equal(t, "lost p-draft: the engine is gone ("+goneText+"); loom flow draft resume p-draft carries on",
		lostEngine(engineDraft, "p-draft", 1, core.JobView{}, &noJobError{why: goneText}))
	assert.Equal(t, "lost plan: the engine is gone (there is no job 3); loom flow run resume plan carries on",
		lostEngine(engineRun, "plan", 3, core.JobView{}, &noJobError{why: "there is no job 3"}))
}

// An engine that has left the daemon's list is lost as it ended, with its
// log's last line; one of which nothing is left is gone; and one of which
// nothing can be told is neither.
func TestLostEngine_AnEngineThatLeftTheList(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo the wall; exit 3"}, nil } // runFixture restores it
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitFinished(t, 1)
	d.leaves(t, 1)
	defer func(w time.Duration) { jobWait = w }(jobWait)
	load := draftView(t, state, flowcore.Running, 1)
	wait := func() (string, error) {
		var out strings.Builder
		err := flowDaemon(&cobra.Command{}, func(c *client) error { return c.waitEngine(&out, engineDraft, "p-draft", load) })
		return out.String(), err
	}
	show := func() string {
		line, err := engineLost(&cobra.Command{}, engineDraft, "p-draft", load)
		require.NoError(t, err)
		return line
	}

	const ended = "lost p-draft: the engine (job 1) ended failed (exit 3) without parking; its log ends: the wall; loom flow draft resume p-draft carries on"
	jobWait = 30 * time.Second // which a kept result doesn't wait out
	began := time.Now()
	out, err := wait()
	assert.Equal(t, 1, exitCode(t, err))
	assert.Equal(t, ended+"\n", out)
	assert.Equal(t, ended, show())
	assert.Less(t, time.Since(began), jobWait)

	jobWait = 50 * time.Millisecond
	for name, u := range unknowns(t, d, 1) {
		back := u.hide()
		out, err := wait()
		line := show()
		back()
		assert.Equal(t, exitNotRun, exitCode(t, err), name)
		require.Error(t, err, name)
		assert.Regexp(t, `^loom flow draft: `+u.text+` \(loom flow draft wait p-draft follows it again\)$`, err.Error())
		assert.Empty(t, out, name)
		assert.Empty(t, line, name)
	}

	d.forget(t, 1)
	const gone = "lost p-draft: the engine is gone (" + goneText + "); loom flow draft resume p-draft carries on"
	out, err = wait()
	assert.Equal(t, 1, exitCode(t, err))
	assert.Equal(t, gone+"\n", out)
	assert.Equal(t, gone, show())
}

// A wait on a state whose engine's job has ended says the engine is lost,
// unless the state stopped running meanwhile: then it prints the state.
func TestWaitEngine_AnEndedEngineIsLostUnlessItParked(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md") // queues job 1, which ends at once
	require.NoError(t, err)
	d.waitFinished(t, 1)
	wait := func(load func() (engineView, error)) (string, error) {
		var out strings.Builder
		err := flowDaemon(&cobra.Command{}, func(c *client) error { return c.waitEngine(&out, engineDraft, "p-draft", load) })
		return out.String(), err
	}

	out, err := wait(draftView(t, state, flowcore.Running, 1))
	assert.Equal(t, 1, exitCode(t, err))
	assert.Equal(t, "lost p-draft: the engine (job 1) ended done without parking; loom flow draft resume p-draft carries on\n", out)

	out, err = wait(draftView(t, state, flowcore.Parked, 1))
	assert.ErrorIs(t, err, errPrintedStop, "a parked draft is printed as it stands")
	assert.Empty(t, out)
}

// show asks whether a running state's engine is lost: a running state whose
// job has ended is, a parked one and one with no engine job yet are not.
func TestEngineLost_OnlyARunningStateWhoseJobEndedIsLost(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	d.waitFinished(t, 1)

	line, err := engineLost(&cobra.Command{}, engineDraft, "p-draft", draftView(t, state, flowcore.Running, 1))
	require.NoError(t, err)
	assert.Equal(t, "lost p-draft: the engine (job 1) ended done without parking; loom flow draft resume p-draft carries on", line)
	line, err = engineLost(&cobra.Command{}, engineDraft, "p-draft", draftView(t, state, flowcore.Parked, 1))
	require.NoError(t, err)
	assert.Empty(t, line, "a parked state's engine has ended by design")
	line, err = engineLost(&cobra.Command{}, engineDraft, "p-draft", draftView(t, state, flowcore.Running, 0))
	require.NoError(t, err)
	assert.Empty(t, line, "a start that has queued no engine yet")
}

// liveEngine finds a job the queue holds that has not ended, and nothing for
// one that has ended or that the queue does not know.
func TestLiveEngine_AJobThatHasNotEnded(t *testing.T) {
	d, _, _ := runFixture(t, runStory("1", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md") // job 1 is `true`
	require.NoError(t, err)
	d.waitFinished(t, 1)
	engineArgv = func(string) ([]string, error) { return []string{"sh", "-c", "echo up; sleep 30"}, nil } // runFixture restores it
	out, _, err := runRun(t, "", "resume", "plan")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed plan: engine job 2\n", out)
	d.waitLog(t, 2, "up")

	live := func(job sched.JobID) bool {
		var ok bool
		_ = flowDaemon(&cobra.Command{}, func(c *client) error {
			c.events()
			_, ok = c.liveEngine(job)
			return nil
		})
		return ok
	}
	assert.False(t, live(1), "a job that has ended")
	assert.True(t, live(2), "a job that runs")
	assert.False(t, live(99), "a job the queue does not know")
}

func TestFlowRun_StartPipelineStoresTheIdAndShowPrintsIt(t *testing.T) {
	d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
	// The daemon holds the launch, as approve's would have: a job under a
	// pipeline launch it does not hold is refused.
	launch := d.loop.PipelineLaunchForTest("design", t.TempDir(), "plan")
	t.Setenv(claudemod.EnvLaunch, launch)
	savePipelineRecord(t, state, flowpipe.StateDrafted, func(r *flowpipe.Record) { r.Launch = launch })

	out, _, err := runRun(t, "", "start", "docs/plan.md", "--pipeline", "plan")
	require.NoError(t, err, out)
	assert.Equal(t, "started plan, job 1\n", out)
	raw, err := os.ReadFile(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	var flat map[string]any
	require.NoError(t, json.Unmarshal(raw, &flat))
	assert.Equal(t, "plan", flat["pipeline"])
	shown, _, err := runRun(t, "", "show", "plan")
	require.NoError(t, err, shown)
	assert.Contains(t, shown, "plan: docs/plan.md\npipeline: plan\n")

	// No flag: no key, no line.
	require.NoError(t, os.Remove(filepath.Join(state, "runs", "plan.json")))
	out, _, err = runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err, out)
	raw, err = os.ReadFile(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"pipeline"`)
	shown, _, err = runRun(t, "", "show", "plan")
	require.NoError(t, err, shown)
	assert.NotContains(t, shown, "pipeline:")
}

func TestFlowRun_StartPipelineRefusesARecordNotAtItsGate(t *testing.T) {
	record := func(st string, mutate func(*flowpipe.Record)) func(*testing.T, string) {
		return func(t *testing.T, state string) { savePipelineRecord(t, state, st, mutate) }
	}
	raw := func(body string) func(*testing.T, string) {
		return func(t *testing.T, state string) {
			require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
			require.NoError(t, os.WriteFile(flowpipe.Path(state, "plan"), []byte(body), 0o600))
		}
	}
	for _, c := range []struct {
		name  string
		id    string
		setup func(t *testing.T, state string)
		want  string
	}{
		{"no record", "plan", func(*testing.T, string) {}, "pipeline plan has no record"},
		{"a torn file", "plan", raw("{"), "pipeline plan: "},
		{"a newer record", "plan", raw(`{"schema":2,"id":"plan","state":"drafted","plan":"docs/plan.md","launch":"` + pipelineLaunch + `"}`),
			"pipeline plan is from a newer loom"},
		{"another plan's record", "plan", record(flowpipe.StateDrafted, func(r *flowpipe.Record) { r.Plan = "docs/other.md" }),
			"pipeline plan is for docs/other.md, not docs/plan.md"},
		{"submitted", "plan", record(flowpipe.StateSubmitted, nil), "loom flow run start: pipeline plan is submitted, not drafted; nothing was started"},
		{"running", "plan", record(flowpipe.StateRunning, nil), "pipeline plan is running, not drafted; nothing was started"},
		{"ended", "plan", record(flowpipe.StateEnded, nil), "pipeline plan is ended, not drafted; nothing was started"},
		{"a bad id", "../x", func(*testing.T, string) {}, "bad pipeline id"},
		{"no launch", "plan", record(flowpipe.StateDrafted, func(r *flowpipe.Record) { r.Launch = "" }), "pipeline plan was not approved"},
		{"no launch on either side", "plan", func(t *testing.T, state string) {
			t.Setenv(claudemod.EnvLaunch, "")
			savePipelineRecord(t, state, flowpipe.StateDrafted, func(r *flowpipe.Record) { r.Launch = "" })
		}, "pipeline plan was not approved"},
		{"another launch", "plan", record(flowpipe.StateDrafted, func(r *flowpipe.Record) { r.Launch = "pipeline:8:plan" }), "pipeline plan was not approved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, state, _ := runFixture(t, runStory("1", "intermediate-dev"))
			t.Setenv(claudemod.EnvLaunch, pipelineLaunch)
			c.setup(t, state)
			jobs := len(d.jobs())
			runs := dirFiles(t, filepath.Join(state, "runs"))

			_, _, err := runRun(t, "", "start", "docs/plan.md", "--pipeline", c.id)
			assert.Equal(t, exitUsage, exitCode(t, err))
			assert.ErrorContains(t, err, "loom flow run start: "+strings.TrimPrefix(c.want, "loom flow run start: "))
			if c.name == "a torn file" {
				assert.ErrorContains(t, err, "bad JSON")
			}
			assert.Equal(t, runs, dirFiles(t, filepath.Join(state, "runs")), "no state written")
			assert.Len(t, d.jobs(), jobs, "nothing queued")
		})
	}
}

// Cancel cancels every agent run in flight, not only the last one named: a
// lane partner works while the run is parked, and a discussion turn appended
// after it would otherwise be the only one cancelled.
func TestFlowRun_CancelCancelsEveryAgentInFlight(t *testing.T) {
	_, state, _ := runFixture(t, runStory("2", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	_, _, err = runRun(t, "", "engine", "plan")
	require.NoError(t, err)
	path := filepath.Join(state, "runs", "plan.json")
	agents := filepath.Join(state, "agents")
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	st.Agents = append(st.Agents, "plan-s2-dev2", "plan-talk-0a1b2c3d-1")
	require.NoError(t, flowrun.Save(path, st))
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-s2-dev2", Role: "intermediate-dev",
		Jobs: []flowrun.AgentRecordJob{{ID: 7}}, Status: flowrun.AgentRunning}))
	require.NoError(t, flowrun.SaveAgent(agents, &flowrun.AgentRecord{Schema: flowrun.AgentSchema, ID: "plan-talk-0a1b2c3d-1", Role: "manager",
		Jobs: []flowrun.AgentRecordJob{{ID: 8}}, Status: "DONE"}))

	out, _, err := runRun(t, "", "cancel", "plan")

	require.NoError(t, err, out)
	rec, err := flowrun.LoadAgent(agents, "plan-s2-dev2")
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentCancelled, rec.Status, "the partner still at work is cancelled, though a turn came after it")
	rec, err = flowrun.LoadAgent(agents, "plan-talk-0a1b2c3d-1")
	require.NoError(t, err)
	assert.Equal(t, "DONE", rec.Status, "an ended run stays as it ended")
}
