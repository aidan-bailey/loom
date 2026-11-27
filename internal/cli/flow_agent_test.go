package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAgentClaude is a claude that writes its argv and environment under
// $FAKE_CLAUDE_LOG and answers in stream-json by its prompt, its report
// ending in status lines as a headless agent's does (spec §2a, 9): ASK →
// NEEDS_CONTEXT; CAPPED → the turn cap's error result; BROKEN → no result; FAILING → an error result; BADSTATUS →
// a status no report has; NOSTATUS → none; MUTE → NEEDS_CONTEXT with no
// question; SLOW → DONE after 30 s; LIMITED → a usage limit's refusal
// (5-hour, resetting at 1794360600); NOSESSION → a usage limit with no
// session the first time, DONE after; anything else, or a resume → DONE.
const fakeAgentClaude = `#!/bin/sh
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
limited() {
  printf '%s\n' '{"type":"assistant","message":{"role":"assistant","content":[]},"api_error_status":429,"api_error":"usage_limit_reached","api_error_params":{"rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1794360600}}}'
  printf '%s\n' '{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error":"usage_limit_reached","num_turns":1,"total_cost_usd":0,"result":"You have hit your 5-hour limit"}'
}
case "$prompt" in
  *NOSESSION*) if [ ! -e "$FAKE_CLAUDE_LOG/nosession" ]; then touch "$FAKE_CLAUDE_LOG/nosession"; limited; exit 1; fi;;
  *APIGONE*) if [ ! -e "$FAKE_CLAUDE_LOG/apigone" ]; then touch "$FAKE_CLAUDE_LOG/apigone"; printf '%s\n' '{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"num_turns":0,"total_cost_usd":0,"result":"Overloaded"}'; exit 1; fi;;
esac
printf '%s\n' '{"type":"system","subtype":"init","session_id":"sess-1","model":"claude-fake"}'
result() { printf '%s\n' '{"type":"result","subtype":"success","is_error":'"$1"',"num_turns":3,"total_cost_usd":0.25,"session_id":"sess-1","result":"'"$2"'"}'; }
if [ -n "$resume" ]; then result false 'answered\nSTATUS: DONE'; exit 0; fi
case "$prompt" in
  *BROKEN*) exit 0;;
  *FAILING*) result true 'boom'; exit 1;;
  *BADSTATUS*) result false 'x\nSTATUS: MAYBE';;
  *NOSTATUS*) result false 'just words';;
  *MUTE*) result false 'x\nSTATUS: NEEDS_CONTEXT';;
  *LIMITED*) limited; exit 1;;
  *APIERR*) printf '%s\n' '{"type":"result","subtype":"success","is_error":true,"api_error_status":403,"num_turns":1,"total_cost_usd":0,"session_id":"sess-1","result":"Failed to authenticate. API Error: 403 Attention Required! | Cloudflare"}'; exit 1;;
  *SLOW*) sleep 30; result false 'late\nSTATUS: DONE';;
  *CAPPED*) printf '%s\n' '{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":3,"total_cost_usd":0.1,"session_id":"sess-1"}'; exit 1;;
  *ASK*) result false 'need one\n**STATUS: NEEDS_CONTEXT**\nQUESTION: ` + "`Which colour?`" + `';;
  *) result false 'all done\nSTATUS: DONE';;
esac
`

// agentFixture serves the test daemon with a fake claude first on PATH, a
// flow root whose agents each preload flow:habits, and the fake
// flowconf's state dir.
func agentFixture(t *testing.T, agents ...string) (*testDaemon, *fakeConf, string) {
	t.Helper()
	d, conf := flowJobsDaemon(t)
	bin, logDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeAgentClaude), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CLAUDE_LOG", logDir)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	root := fakeFlowRoot(t, nil)
	for _, a := range agents {
		p := filepath.Join(root, "plugin", "agents", a+".md")
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte("---\nname: "+a+"\nmodel: sonnet\nskills:\n  - flow:habits\n---\n\nYou build.\n"), 0o600))
	}
	habits := filepath.Join(root, "plugin", "skills", "habits", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(habits), 0o700))
	require.NoError(t, os.WriteFile(habits, []byte("---\nname: habits\ndescription: x\n---\n\nHABIT-TEXT\n"), 0o600))
	t.Setenv(flow.EnvRoot, root)
	return d, conf, logDir
}

// jobEnv is the environment the fake claude logged as file under logDir,
// by name. A test compares the variables it names, never the whole text: a
// failed Contains over it prints every variable the test ran with, the
// developer's tokens among them (2026-11-11).
func jobEnv(t *testing.T, logDir, file string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(logDir, file))
	require.NoError(t, err)
	env := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			env[name] = value
		}
	}
	return env
}

// runAgent runs `loom flow agent args…` with stdin.
func runAgent(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := newFlowCmd()
	var out, errOut strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append([]string{"agent"}, args...))
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func TestFlowAgent_RunWaitDone(t *testing.T) {
	d, conf, logDir := agentFixture(t, "intermediate-dev")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "the-parent")
	account := os.Getenv("CLAUDE_CONFIG_DIR")
	require.NoError(t, os.WriteFile(filepath.Join(account, "settings.json"),
		[]byte(`{"enabledPlugins": {"superpowers@official": true, "gone@official": false}}`), 0o600))

	out, _, err := runAgent(t, "Build story 1.", "run", "intermediate-dev", "--effort", "xhigh")
	require.NoError(t, err)
	assert.Equal(t, "started intermediate-dev-1: flow:intermediate-dev, job 1\n", out)
	j := d.job(1)
	assert.Equal(t, sched.KindAgent, j.Kind)

	out, _, err = runAgent(t, "", "wait", "60")
	require.NoError(t, err)
	report := filepath.Join(conf.state, "agents", "intermediate-dev-1", "report.md")
	assert.Equal(t, "done intermediate-dev-1: DONE\nreport: "+report+"\n", out)
	b, err := os.ReadFile(report)
	require.NoError(t, err)
	assert.Equal(t, "all done\nSTATUS: DONE\n", string(b))

	// One argument per line; the prompt holds newlines of its own.
	b, err = os.ReadFile(filepath.Join(logDir, "0.args"))
	require.NoError(t, err)
	args := string(b)
	prompt := rolePreamble("intermediate-dev") + "\n\nYour preloaded skill flow:habits:\n\nHABIT-TEXT\n\nBuild story 1."
	assert.True(t, strings.HasPrefix(args, "-p\n"+prompt+"\n--agent\nflow:intermediate-dev\n"), args)
	assert.Contains(t, args, "--effort\nxhigh\n")
	assert.Contains(t, args, "--output-format\nstream-json\n")
	assert.Contains(t, args, `"superpowers@official":false`, "the account's enabled plugins are turned off")
	assert.NotContains(t, args, "gone@official", "a plugin already off is left alone")
	assert.Contains(t, args, "flow guard", "the git guard")
	assert.NotContains(t, args, "--json-schema", "--agent turns it off (spec §2a, 9)")
	assert.NotContains(t, args, "--resume")
	env := jobEnv(t, logDir, "0.env")
	assert.Equal(t, "intermediate-dev", env["LOOM_FLOW_AGENT"])
	assert.Equal(t, account, env["CLAUDE_CONFIG_DIR"], "the starting session's account")
	_, kept := env["CLAUDE_CODE_SESSION_ID"]
	assert.False(t, kept, "the parent session's variables are dropped")

	out, _, err = runAgent(t, "", "show")
	require.NoError(t, err)
	assert.Contains(t, out, "session: sess-1")
	assert.Contains(t, out, "cost: $0.25")
}

func TestFlowAgent_AQuestionIsAnsweredByAResume(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "ASK me", "run", "intermediate-dev", "--name", "s1")
	require.NoError(t, err)

	out, _, err := runAgent(t, "", "wait", "s1", "60")
	require.NoError(t, err)
	assert.Contains(t, out, "done s1: NEEDS_CONTEXT\nquestion: Which colour?\n")

	_, _, err = runAgent(t, "", "answer", "s1")
	assert.Equal(t, exitUsage, flowExit(err), "an empty answer")
	out, _, err = runAgent(t, "Blue.", "answer", "s1")
	require.NoError(t, err)
	assert.Equal(t, "resumed s1: job 2\n", out)
	out, _, err = runAgent(t, "", "wait", "s1", "60")
	require.NoError(t, err)
	assert.Contains(t, out, "done s1: DONE\n")

	b, err := os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "--resume\nsess-1\n")
	assert.True(t, strings.HasPrefix(string(b), "-p\nBlue.\n"), "the answer alone is the prompt: the session holds the rest")
}

func TestResumable_StatusTable(t *testing.T) {
	for _, s := range []string{"NEEDS_CONTEXT", "BLOCKED", agentTurnCap, "DONE", "DONE_WITH_CONCERNS", flowrun.AgentUsageLimit, flowrun.AgentAPIError} {
		assert.True(t, resumable(s), s)
	}
	for _, s := range []string{agentRunning, agentFailed, flowrun.AgentCancelled, "", "MAYBE"} {
		assert.False(t, resumable(s), "%q", s)
	}
}

func TestFlowAgent_AFinishedRunTakesASecondBrief(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "work", "run", "intermediate-dev", "--name", "d1")
	require.NoError(t, err)
	out, _, err := runAgent(t, "", "wait", "d1", "60")
	require.NoError(t, err)
	assert.Contains(t, out, "done d1: DONE\n")

	out, _, err = runAgent(t, "Also this.", "answer", "d1")
	require.NoError(t, err)
	assert.Equal(t, "resumed d1: job 2\n", out)
	out, _, err = runAgent(t, "", "wait", "d1", "60")
	require.NoError(t, err)
	assert.Contains(t, out, "done d1: DONE\n")

	b, err := os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(b), "-p\nAlso this.\n"), string(b))
	assert.Contains(t, string(b), "--resume\nsess-1\n")
}

func TestFlowAgent_AFailedRunStillTakesNoAnswer(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "FAILING work", "run", "intermediate-dev", "--name", "f1")
	require.NoError(t, err)
	_, _, err = runAgent(t, "", "wait", "f1", "60")
	assert.Equal(t, 1, flowExit(err))

	_, _, err = runAgent(t, "x", "answer", "f1")
	assert.Equal(t, exitUsage, flowExit(err))
	assert.ErrorContains(t, err, "DONE_WITH_CONCERNS")
	assert.NoFileExists(t, filepath.Join(logDir, "1.args"), "no second job is queued")
}

func TestRunFX_ResumeTakesAFinishedRun(t *testing.T) {
	agentFixture(t, "intermediate-dev")
	for name, brief := range map[string]string{"w1": "work", "f1": "FAILING work"} {
		_, _, err := runAgent(t, brief, "run", "intermediate-dev", "--name", name)
		require.NoError(t, err)
		_, _, err = runAgent(t, "", "wait", name, "60")
		want := 0
		if name == "f1" {
			want = 1
		}
		assert.Equal(t, want, flowExit(err), "the setup wait for %s", name)
	}
	dir, cleanup, err := agentDir()
	require.NoError(t, err)
	defer cleanup()
	c := &cobra.Command{}
	c.SetContext(context.Background())
	fx := &runFX{c: c, root: os.Getenv(flow.EnvRoot), agents: dir, out: io.Discard}

	r, err := fx.Resume("w1", "Second brief.")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	run, err := readAgentRun(agentPath(dir, "w1"))
	require.NoError(t, err)
	assert.Len(t, run.Jobs, 2)
	assert.Equal(t, "Second brief.", run.Current().Answer)

	r, err = fx.Resume("w1", "Second brief.")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	run, err = readAgentRun(agentPath(dir, "w1"))
	require.NoError(t, err)
	assert.Len(t, run.Jobs, 2, "a follow of the answer already queued")

	_, err = fx.Resume("f1", "x")
	assert.ErrorContains(t, err, "DONE_WITH_CONCERNS")
}

// The draft roles' report lines are restated in their runs' preambles, each
// role's own and no other's.
func TestRolePreamble_TheDraftRolesRestateTheirLines(t *testing.T) {
	own := map[string][]string{
		"drafter":           {"ENTRY:", "UNAPPLIED:", "QUESTION:"},
		"recon":             {"FINDING <Critical|Important> Story <id>[, Story <id>]", "FINDING none", "COVERAGE"},
		"skeleton-reviewer": {"SPEC §", "CONTRACT <name>", "ENTRY Story <id>"},
		"risk-reviewer":     {"plan:<n>", "FIXED <finding>", "OPEN <finding>"},
		"premise-check":     {"plan:LINE |"},
	}
	foreign := map[string]string{
		"drafter": "UNAPPLIED:", "recon": "Story <id>[, Story <id>]", "skeleton-reviewer": "CONTRACT <name>",
		"risk-reviewer": "FIXED <finding>", "premise-check": "plan:LINE |",
	}
	for role, fragments := range own {
		p := rolePreamble(role)
		assert.True(t, strings.HasPrefix(p, headlessPreamble), role)
		for _, f := range fragments {
			assert.Contains(t, p, f, role)
		}
		for other, f := range foreign {
			if other != role {
				assert.NotContains(t, p, f, "%s carries %s's line", role, other)
			}
		}
		assert.NotContains(t, p, "SETTLED:", role)
		assert.NotContains(t, p, "RECOMMEND:", role)
	}
}

func TestRolePreamble_TheManagerListsTheSettlementLines(t *testing.T) {
	p := rolePreamble("manager")
	for _, line := range []string{"SETTLED:", "CLOSE:", "SPLIT: <story id>: <half id>, <half id>", "FIX:", "WAVE:", "ANSWER:", "OWNER:", "STATUS: DONE"} {
		assert.Contains(t, p, line)
	}
	assert.Contains(t, p, "on a settle question every finding of the skeleton review gets a SETTLED or a CLOSE line")
	assert.Contains(t, p, "on a triage question each finding a fixer left unapplied gets a CLOSE or a WAVE line")
	for _, role := range []string{"intermediate-dev", "story-reviewer", "doc-writer", "drafter", "recon"} {
		assert.NotContains(t, rolePreamble(role), "SETTLED:", role)
	}
}

// The definitions the draft engine's agents run from say what its preambles
// say, and a drafter's no longer reads a hand-back or SendMessage.
func TestShippedDefinitions_NameTheDraftEnginesLines(t *testing.T) {
	root := filepath.Join(t.TempDir(), "flow")
	require.NoError(t, flow.Write(root))
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(root, "plugin", "agents", name))
		require.NoError(t, err)
		return string(b)
	}

	drafter := read("drafter.md")
	front, body, ok := strings.Cut(strings.TrimPrefix(drafter, "---\n"), "\n---\n")
	require.True(t, ok, "front matter")
	for _, s := range []string{"ENTRY:", "UNAPPLIED:", "QUESTION:", "STATUS: NEEDS_CONTEXT"} {
		assert.Contains(t, body, s)
	}
	assert.NotContains(t, body, "hand-back")
	assert.NotContains(t, body, "SendMessage")
	assert.Regexp(t, `(?m)^tools:.*SendMessage`, front)

	recon := read("recon.md")
	for _, s := range []string{"FINDING <Critical|Important> Story <id>[, Story <id>]", "FINDING none", "COVERAGE"} {
		assert.Contains(t, recon, s)
	}

	manager := read("manager.md")
	for _, s := range []string{"the plan or skeleton your brief names", "SETTLED:", "CLOSE:", "SPLIT:", "FIX:", "WAVE:", "first round", "story budget"} {
		assert.Contains(t, manager, s)
	}
	assert.NotContains(t, manager, "continue")
	assert.Contains(t, manager, "On a `settle` question every finding of the skeleton review gets a `SETTLED:` or\na `CLOSE:` line. On `triage`, each finding a fixer left unapplied gets a\n`CLOSE:` or a `WAVE:` line")
	assert.NotContains(t, manager, "Every finding the brief numbers")
}

func TestFlowAgent_AJobWithoutAUsableReportFails(t *testing.T) {
	agentFixture(t, "intermediate-dev")
	for prompt, why := range map[string]string{
		"BROKEN":    "no result",
		"FAILING":   "an error result",
		"BADSTATUS": `status "MAYBE"`,
		"NOSTATUS":  "no STATUS line",
		"MUTE":      "a question was asked but not given",
	} {
		name := strings.ToLower(prompt)
		_, _, err := runAgent(t, prompt, "run", "intermediate-dev", "--name", name)
		require.NoError(t, err)
		out, _, err := runAgent(t, "", "wait", name, "60")
		assert.Equal(t, 1, flowExit(err), prompt)
		assert.Contains(t, out, "failed "+name+": ", prompt)
		assert.Contains(t, out, why, prompt)
	}
}

// TestReadResult_AnErrorResultSaysWhatItSays pins that an error result's
// text and API error reach the run's Why (thread 19: Claude Code 2.1.322's
// result event, subtype success with is_error): an API error's as the
// resumable API_ERROR (an overload or a Cloudflare 403 is no broken agent;
// the 2026-11-20 retro), any other's as the failure.
func TestReadResult_AnErrorResultSaysWhatItSays(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{`{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"num_turns":1,"total_cost_usd":0,"session_id":"s","result":"Rate limited"}`,
			"it ended with an error result: Rate limited (API 429)"},
		{`{"type":"result","subtype":"success","is_error":true,"api_error_status":529,"num_turns":1,"result":"Overloaded"}`,
			"it ended with an error result: Overloaded (API 529)"},
		{`{"type":"result","subtype":"success","is_error":true,"api_error":"connection_failed","num_turns":1,"result":""}`,
			"it ended with an error result (connection_failed)"},
		{`{"type":"result","subtype":"success","is_error":true,"api_error_status":403,"num_turns":1,"session_id":"s","result":"Failed to authenticate. API Error: 403 Attention Required! | Cloudflare"}`,
			"it ended with an error result: Failed to authenticate. API Error: 403 Attention Required! | Cloudflare (API 403)"},
	} {
		res, err := readResult([]byte(tc.line + "\n"))
		require.NoError(t, err, tc.line)
		assert.Equal(t, flowrun.AgentAPIError, res.Status, tc.line)
		assert.Equal(t, tc.want, res.Why, tc.line)
	}
	_, err := readResult([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"api_error_status":null,"num_turns":1}` + "\n"))
	require.Error(t, err, "an error result with no API error is a failure")
	assert.Equal(t, "it ended with an error result", err.Error())
}

// An agent that ended on an API error ends API_ERROR with the error as its
// Why, and an answer resumes its session; with no session, the answer starts
// it again from its brief.
func TestFlowAgent_AnAPIErrorIsResumable(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "APIERR work", "run", "intermediate-dev", "--name", "a1")
	require.NoError(t, err)
	out, _, err := runAgent(t, "", "wait", "a1", "60")
	assert.Equal(t, 1, flowExit(err), out)
	assert.Contains(t, out, "failed a1: it ended with an error result: Failed to authenticate. API Error: 403 Attention Required! | Cloudflare (API 403)")
	dir, cleanup, err := agentDir()
	require.NoError(t, err)
	defer cleanup()
	run, err := readAgentRun(agentPath(dir, "a1"))
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentAPIError, run.Status)

	out, _, err = runAgent(t, "Continue.", "answer", "a1")
	require.NoError(t, err, out)
	out, _, err = runAgent(t, "", "wait", "a1", "60")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "done a1: DONE\n"), out)
	b, err := os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "--resume\nsess-1\n")

	_, _, err = runAgent(t, "APIGONE work", "run", "intermediate-dev", "--name", "a2")
	require.NoError(t, err)
	_, _, _ = runAgent(t, "", "wait", "a2", "60")
	out, _, err = runAgent(t, "Continue.", "answer", "a2")
	require.NoError(t, err, out)
	out, _, err = runAgent(t, "", "wait", "a2", "60")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "done a2: DONE\n"), out)
	b, err = os.ReadFile(filepath.Join(logDir, "3.args"))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "--resume", "no session to resume")
	assert.Contains(t, string(b), "APIGONE work", "it starts again from its brief")
}

// A usage limit is a status of its own, not a failure: the window and the
// reset from the log, and when the run stopped on it (usage-limit hold spec
// §3).
func TestReadResult_AUsageLimitIsItsOwnStatus(t *testing.T) {
	log := `{"type":"system","subtype":"init","session_id":"s"}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[]},"api_error_status":429,"api_error":"usage_limit_reached","api_error_params":{"rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1794360600}}}` + "\n" +
		`{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"api_error":"usage_limit_reached","num_turns":1,"session_id":"s","result":"You've hit your 5-hour limit · resets 4:30pm"}` + "\n"
	res, err := readResult([]byte(log))
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentUsageLimit, res.Status)
	assert.Equal(t, "s", res.Session)
	require.NotNil(t, res.Limit)
	assert.Equal(t, "five_hour", res.Limit.Window)
	assert.True(t, time.Unix(1794360600, 0).Equal(res.Limit.Resets))
}

// An agent stopped on a usage limit ends USAGE_LIMIT with the limit in its
// record, and an answer resumes its session; with no session, the answer
// starts it again from its brief.
func TestFlowAgent_AUsageLimitIsResumable(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "LIMITED work", "run", "intermediate-dev", "--name", "l1")
	require.NoError(t, err)
	out, _, err := runAgent(t, "", "wait", "l1", "60")
	assert.Equal(t, 1, flowExit(err), out)
	assert.Contains(t, out, "failed l1: it stopped on the account's usage limit (5-hour, resets ")
	dir, cleanup, err := agentDir()
	require.NoError(t, err)
	defer cleanup()
	run, err := readAgentRun(agentPath(dir, "l1"))
	require.NoError(t, err)
	assert.Equal(t, flowrun.AgentUsageLimit, run.Status)
	require.NotNil(t, run.Limit)
	assert.Equal(t, "five_hour", run.Limit.Window)
	assert.False(t, run.Limit.At.IsZero(), "when it stopped, which the engine measures from")

	out, _, err = runAgent(t, "Continue.", "answer", "l1")
	require.NoError(t, err, out)
	out, _, err = runAgent(t, "", "wait", "l1", "60")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "done l1: DONE\n"), out)
	b, err := os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "--resume\nsess-1\n")

	_, _, err = runAgent(t, "NOSESSION work", "run", "intermediate-dev", "--name", "l2")
	require.NoError(t, err)
	_, _, _ = runAgent(t, "", "wait", "l2", "60")
	out, _, err = runAgent(t, "Continue.", "answer", "l2")
	require.NoError(t, err, out)
	out, _, err = runAgent(t, "", "wait", "l2", "60")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "done l2: DONE\n"), out)
	b, err = os.ReadFile(filepath.Join(logDir, "3.args"))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "--resume", "no session to resume")
	assert.Contains(t, string(b), "NOSESSION work", "it starts again from its brief")
}

// The engine's resume of an agent run that ended on an API error waits
// apiRetryPause before the resume is queued, once: a follow of the answer
// already queued, and an answer to a question, are queued at once (the
// 2026-11-20 retro).
func TestRunFX_ResumePausesOnlyAfterAnAPIError(t *testing.T) {
	var paused []time.Duration
	old := apiRetrySleep
	apiRetrySleep = func(d time.Duration) { paused = append(paused, d) }
	t.Cleanup(func() { apiRetrySleep = old })
	agentFixture(t, "intermediate-dev")
	for name, brief := range map[string]string{"a1": "APIERR work", "q1": "ASK work"} {
		_, _, err := runAgent(t, brief, "run", "intermediate-dev", "--name", name)
		require.NoError(t, err)
		_, _, _ = runAgent(t, "", "wait", name, "60")
	}
	dir, cleanup, err := agentDir()
	require.NoError(t, err)
	defer cleanup()
	c := &cobra.Command{}
	c.SetContext(context.Background())
	fx := &runFX{c: c, root: os.Getenv(flow.EnvRoot), agents: dir, out: io.Discard}

	r, err := fx.Resume("q1", "Blue.")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	assert.Empty(t, paused, "an answer to a question is queued at once")

	text := "The API failed and stopped you (retry 1): it ended with an error result. Continue from where you stopped."
	r, err = fx.Resume("a1", text)
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	assert.Equal(t, []time.Duration{apiRetryPause}, paused, "the API error's resume waits first")
	r, err = fx.Resume("a1", text)
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	assert.Len(t, paused, 1, "following the resume it already queued waits no more")
}

func TestFlowAgent_Refusals(t *testing.T) {
	agentFixture(t, "intermediate-dev", "stray")
	stray := filepath.Join(os.Getenv(flow.EnvRoot), "plugin", "agents", "stray.md")
	require.NoError(t, os.WriteFile(stray, []byte("---\nname: stray\nskills: [other:skill]\n---\n"), 0o600))
	for _, c := range []struct {
		stdin string
		args  []string
		code  int
		says  string
	}{
		{"x", []string{"run", "no-such-agent"}, exitUsage, "no agent no-such-agent"},
		{"", []string{"run", "intermediate-dev"}, exitUsage, "the brief is empty"},
		{strings.Repeat("x", 49<<10), []string{"run", "intermediate-dev"}, exitUsage, "at most 48 KiB"},
		{"x", []string{"run", "intermediate-dev", "--name", "bad name"}, exitUsage, "bad name"},
		{"x", []string{"run", "stray"}, exitNotRun, "other:skill"},
		{"", []string{"wait", "never"}, exitNotRun, "never"},
	} {
		_, _, err := runAgent(t, c.stdin, c.args...)
		assert.Equal(t, c.code, flowExit(err), "%q", c.args)
		assert.ErrorContains(t, err, c.says, "%q", c.args)
	}

	settings := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "settings.json")
	require.NoError(t, os.WriteFile(settings, []byte("{not json"), 0o600))
	_, _, err := runAgent(t, "x", "run", "intermediate-dev")
	assert.Equal(t, exitNotRun, flowExit(err), "a settings file it can't read refuses the run")
	assert.ErrorContains(t, err, "settings.json")
	require.NoError(t, os.Remove(settings))

	t.Setenv(flow.EnvRoot, "")
	_, _, err = runAgent(t, "x", "run", "intermediate-dev")
	assert.Equal(t, exitNotRun, flowExit(err))
	assert.ErrorContains(t, err, "inside a session")
}

func TestFlowAgent_ANameWhoseRunHasntEndedIsRefusedAndCancelEndsIt(t *testing.T) {
	d, _, _ := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "ASK", "run", "intermediate-dev", "--name", "s1")
	require.NoError(t, err)
	_, _, err = runAgent(t, "ASK", "run", "intermediate-dev", "--name", "s1")
	assert.Equal(t, exitUsage, flowExit(err))
	assert.ErrorContains(t, err, "s1 hasn't ended")

	out, _, err := runAgent(t, "", "cancel", "s1")
	require.NoError(t, err)
	assert.Contains(t, out, "cancelled s1")
	d.waitFinished(t, 1)
	_, _, err = runAgent(t, "x", "run", "intermediate-dev", "--name", "s1")
	require.NoError(t, err, "a cancelled run's name is free again")
}

// A headless agent is a main session, which writes its prompt cache at one
// hour whatever its definition pins (the 2026-11-11 probe): the job carries
// the switch that makes a `5m` pin hold.
func TestFlowAgent_AFiveMinutePinReachesTheJob(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev", "junior-dev")
	// A job inherits the switch from the test's own environment, which a
	// headless agent running the suite has set: start from an unset one.
	t.Setenv(envCache5m, "")
	require.NoError(t, os.Unsetenv(envCache5m))
	root := os.Getenv(flow.EnvRoot)
	pin := func(role, ttl string) {
		p := filepath.Join(root, "plugin", "agents", role+".md")
		require.NoError(t, os.WriteFile(p, []byte("---\nname: "+role+"\nmodel: sonnet\nexperimental:\n  cacheTtl: "+ttl+"\n---\n\nYou build.\n"), 0o600))
	}
	pin("intermediate-dev", "5m")
	pin("junior-dev", "1h")
	// The switch in the job's environment, "" when it has none.
	switchOf := func(role, log string) string {
		_, _, err := runAgent(t, "Build it.", "run", role)
		require.NoError(t, err)
		_, _, err = runAgent(t, "", "wait", "60")
		require.NoError(t, err)
		if v, ok := jobEnv(t, logDir, log)["FORCE_PROMPT_CACHING_5M"]; ok {
			return "set to " + v
		}
		return ""
	}
	assert.Equal(t, "set to 1", switchOf("intermediate-dev", "0.env"))
	assert.Equal(t, "", switchOf("junior-dev", "1.env"), "a one-hour pin is the session's default")
}

// `--agent` runs a headless agent at the account's effort, medium for Haiku,
// whatever its definition pins (the 2026-11-11 probe): every job carries
// the pin, and `--effort` still overrides it.
func TestFlowAgent_ThePinnedEffortReachesEveryJob(t *testing.T) {
	_, _, logDir := agentFixture(t, "junior-dev")
	p := filepath.Join(os.Getenv(flow.EnvRoot), "plugin", "agents", "junior-dev.md")
	require.NoError(t, os.WriteFile(p, []byte("---\nname: junior-dev\nmodel: haiku\neffort: xhigh\n---\n\nYou build.\n"), 0o600))
	// A run that asks, then its answer: the two jobs' arguments.
	asked := func(name, first, resumed string, flags ...string) (string, string) {
		_, _, err := runAgent(t, "ASK me", append([]string{"run", "junior-dev", "--name", name}, flags...)...)
		require.NoError(t, err)
		_, _, err = runAgent(t, "", "wait", name, "60")
		require.NoError(t, err)
		_, _, err = runAgent(t, "Blue.", "answer", name)
		require.NoError(t, err)
		_, _, err = runAgent(t, "", "wait", name, "60")
		require.NoError(t, err)
		a, err := os.ReadFile(filepath.Join(logDir, first))
		require.NoError(t, err)
		b, err := os.ReadFile(filepath.Join(logDir, resumed))
		require.NoError(t, err)
		return string(a), string(b)
	}
	first, resumed := asked("pinned", "0.args", "1.args")
	assert.Contains(t, first, "--effort\nxhigh\n")
	assert.Contains(t, resumed, "--effort\nxhigh\n", "a resume runs at the pin too")
	first, resumed = asked("flagged", "2.args", "3.args", "--effort", "low")
	assert.Contains(t, first, "--effort\nlow\n")
	assert.NotContains(t, first, "xhigh")
	assert.Contains(t, resumed, "--effort\nlow\n", "a resume keeps the run's own effort")
	assert.NotContains(t, resumed, "xhigh")
}

func TestFrontmatterEffort(t *testing.T) {
	for front, want := range map[string]string{
		"model: haiku\neffort: xhigh\n":          "xhigh",
		"effort:   high  \nmodel: opus\n":        "high",
		"model: sonnet\n":                        "",
		"experimental:\n  effort: low\n":         "",
		"description: effort: high in a brief\n": "",
	} {
		assert.Equal(t, want, frontmatterEffort([]byte("---\nname: x\n"+front+"---\n\neffort: max\n")), front)
	}
	assert.Equal(t, "", frontmatterEffort([]byte("effort: high")))
}

func TestFrontmatterCacheTTL(t *testing.T) {
	for _, c := range []struct{ front, want string }{
		{"model: sonnet\nexperimental:\n  cacheTtl: 5m\n", "5m"},
		{"experimental:\n  cacheTtl: 1h\nmodel: haiku\n", "1h"},
		{"experimental: {cacheTtl: 5m}\n", "5m"},
		{"experimental: { cacheTtl: 1h }\n", "1h"},
		{"model: sonnet\n", ""},
		// Only the experimental block's key counts.
		{"cacheTtl: 5m\n", ""},
		{"experimental:\n  other: x\nmodel: sonnet\ncacheTtl: 5m\n", ""},
		// Claude Code takes only 5m or 1h.
		{"experimental:\n  cacheTtl: 10m\n", ""},
	} {
		assert.Equal(t, c.want, frontmatterCacheTTL([]byte("---\nname: x\n"+c.front+"---\n\nBody.\n")), c.front)
	}
	assert.Equal(t, "", frontmatterCacheTTL([]byte("no front matter")))
}

func TestAgentEnv_AFiveMinutePinSetsTheSwitchOnce(t *testing.T) {
	env := []string{"PATH=/bin", "FORCE_PROMPT_CACHING_5M=0", "LOOM_FLOW_AGENT=old", "CLAUDECODE=1"}
	assert.Equal(t, []string{"PATH=/bin", "LOOM_FLOW_AGENT=recon", "FORCE_PROMPT_CACHING_5M=1"}, agentEnv(env, "recon", "5m", false))
	// Any other pin, or none, leaves the submitter's choice as it is.
	assert.Equal(t, []string{"PATH=/bin", "FORCE_PROMPT_CACHING_5M=0", "LOOM_FLOW_AGENT=verifier"}, agentEnv(env, "verifier", "1h", false))
	assert.Equal(t, []string{"PATH=/bin", "FORCE_PROMPT_CACHING_5M=0", "LOOM_FLOW_AGENT=x"}, agentEnv(env, "x", "", false))
	assert.Equal(t, []string{"PATH=/bin", "LOOM_FLOW_AGENT=x", envRulesFromDirs + "=1"},
		agentEnv([]string{"PATH=/bin", envRulesFromDirs + "=0"}, "x", "", true), "package rules turn the variable on, once")
}

func TestScrubbedVar(t *testing.T) {
	for _, name := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_MESSAGING_TOKEN", "LOOM_MOD_SOCKET", "CLAUDE_EFFORT"} {
		assert.True(t, scrubbedVar(name), name)
	}
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "PATH", "LOOM_FLOW_ROOT", "LOOM_LAUNCH", "CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_API_KEY"} {
		assert.False(t, scrubbedVar(name), name)
	}
}

func TestStatusLines(t *testing.T) {
	for _, c := range []struct{ report, status, question string }{
		{"all done\nSTATUS: DONE", "DONE", ""},
		{"x\n**STATUS: NEEDS_CONTEXT**\nQUESTION: `Which colour?`", "NEEDS_CONTEXT", "Which colour?"},
		{"STATUS: BLOCKED\nlater\nSTATUS: DONE", "DONE", ""},
		// The order the preamble asks for, and the one real runs wrote
		// (2026-11-06): the question before the status line.
		{"x\nQUESTION: Merge main?\n\nSTATUS: NEEDS_CONTEXT", "NEEDS_CONTEXT", "Merge main?"},
		{"QUESTION: first\nQUESTION: second\nSTATUS: NEEDS_CONTEXT", "NEEDS_CONTEXT", "second"},
		{"STATUS: NEEDS_CONTEXT\nQUESTION: a\nlater\nSTATUS: DONE", "DONE", ""},
		// A bare status word counts only when no STATUS line does.
		{"x\nNEEDS_CONTEXT\nQUESTION: Rewrite them?\nDEVIATION: d", "NEEDS_CONTEXT", "Rewrite them?"},
		{"**DONE**", "DONE", ""},
		{"BLOCKED\nlater\nSTATUS: DONE", "DONE", ""},
		{"we're not DONE yet", "", ""},
		// A bold tag, and a question ending in a code span (feedback
		// thread 18).
		{"**STATUS:** DONE", "DONE", ""},
		{"**QUESTION:** Rename `foo` to `bar`?\n**STATUS:** NEEDS_CONTEXT", "NEEDS_CONTEXT", "Rename `foo` to `bar`?"},
		{"QUESTION: Keep `foo`\nSTATUS: NEEDS_CONTEXT", "NEEDS_CONTEXT", "Keep `foo`"},
		{"no lines at all", "", ""},
	} {
		status, question := statusLines(c.report)
		assert.Equal(t, c.status, status, "%q", c.report)
		assert.Equal(t, c.question, question, "%q", c.report)
	}
}

// A job that stops at its turn cap ends its run TURN_CAP, which answer
// resumes on its session (flow in loom part 3b, spec §6).
func TestFlowAgent_ATurnCapIsResumable(t *testing.T) {
	_, _, logDir := agentFixture(t, "intermediate-dev")
	_, _, err := runAgent(t, "CAPPED work", "run", "intermediate-dev", "--name", "c1")
	require.NoError(t, err)

	out, _, err := runAgent(t, "", "wait", "c1", "60")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "done c1: TURN_CAP\n"), out)

	out, _, err = runAgent(t, "Continue from where you stopped.", "answer", "c1")
	require.NoError(t, err, out)
	assert.Equal(t, "resumed c1: job 2\n", out)
	out, _, err = runAgent(t, "", "wait", "c1", "60")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "done c1: DONE\n"), out)
	b, err := os.ReadFile(filepath.Join(logDir, "1.args"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "--resume\nsess-1\n")
}

// Reviewers and developers get their own report lines after the headless
// preamble, and a definition's maxTurns becomes --max-turns (part 3b's probe:
// --agent doesn't apply it).
func TestAgentArgv_RolePreamblesAndMaxTurns(t *testing.T) {
	agentFixture(t)
	root := os.Getenv(flow.EnvRoot)
	write := func(role, front string) {
		p := filepath.Join(root, "plugin", "agents", role+".md")
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte("---\nname: "+role+"\n"+front+"---\n\nBody.\n"), 0o600))
	}
	write("story-reviewer", "model: opus\n")
	write("intermediate-dev", "model: sonnet\nmaxTurns: 250\n")
	write("recon", "model: sonnet\n")
	write("doc-writer", "model: sonnet\nmaxTurns: 100\n")
	cwd := t.TempDir()
	argvOf := func(role string) string {
		argv, err := agentArgv(root, role, "", cwd, []byte("Go."), nil, "")
		require.NoError(t, err)
		return strings.Join(argv, "\n")
	}
	review, dev, recon := argvOf("story-reviewer"), argvOf("intermediate-dev"), argvOf("recon")
	assert.Contains(t, review, reviewPreamble)
	assert.NotContains(t, review, developerPreamble)
	assert.Contains(t, dev, developerPreamble)
	assert.NotContains(t, dev, reviewPreamble)
	assert.NotContains(t, recon, reviewPreamble)
	assert.NotContains(t, recon, developerPreamble)
	docs := argvOf("doc-writer")
	assert.Contains(t, docs, docWriterPreamble)
	assert.NotContains(t, docs, reviewPreamble)
	assert.NotContains(t, docs, developerPreamble)
	assert.Contains(t, docs, "\n--max-turns\n100\n")
	assert.Contains(t, dev, "\n--max-turns\n250\n")
	assert.NotContains(t, review, "--max-turns", "no maxTurns, no flag")

	_, err := agentArgv(root, "nobody", "", cwd, []byte("Go."), nil, "")
	assert.Equal(t, exitUsage, exitCode(t, err))
	_, err = agentArgv(root, "recon", "", cwd, []byte("  "), nil, "")
	assert.Equal(t, exitUsage, exitCode(t, err))
}
