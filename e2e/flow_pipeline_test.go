//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/devsandbox"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The flow pipeline end to end, with a stub Claude program (testdata/flowstub/claude): a design
// session submits a committed skeleton, the owner approves and starts it from a plain shell, and
// the draft and run engines carry the one-story plan to its end. The stub logs every headless
// call's flow root and launch, which is how the tests prove each agent ran under the pipeline's
// environment and not the session's.

const (
	pipelineID    = "plan"
	pipelinePlan  = "docs/plan.md"
	pipelineTitle = "designer"
	// flowTimeout bounds a stage of the draft or the run: three agent rounds and the checks.
	flowTimeout = 5 * time.Minute
)

// stubCall is one line of the stub's call log.
type stubCall struct {
	Role, Resume, FlowRoot, Launch, Target string
}

var stubCallRE = regexp.MustCompile(`^role=(\S*) phase=start resume=(\S*) flow_root=(\S*) launch=(\S*) cwd=.* target=(.*)$`)

// stubCallsTry reads the stub's call log; a missing log is no calls. It never fails the test, so a
// require.Eventually condition can call it.
func stubCallsTry(path string) ([]stubCall, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var calls []stubCall
	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		m := stubCallRE.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("a call log line the test cannot read: %q", line)
		}
		calls = append(calls, stubCall{Role: m[1], Resume: m[2], FlowRoot: m[3], Launch: m[4], Target: m[5]})
	}
	return calls, nil
}

// stubCalls is stubCallsTry that fails the test on an error.
func stubCalls(t *testing.T, path string) []stubCall {
	t.Helper()
	calls, err := stubCallsTry(path)
	require.NoError(t, err)
	return calls
}

// flowAgentCalls counts the calls that name a role: the daemon's own queue advisor runs claude with
// no --agent and is not a flow agent.
func flowAgentCalls(calls []stubCall) int {
	n := 0
	for _, c := range calls {
		if c.Role != "" {
			n++
		}
	}
	return n
}

// callsOf is the calls of role.
func callsOf(calls []stubCall, role string) []stubCall {
	var out []stubCall
	for _, c := range calls {
		if c.Role == role {
			out = append(out, c)
		}
	}
	return out
}

// stubResult is the second line of a headless stub run's stdout.
type stubResult struct {
	Type   string `json:"type"`
	Result string `json:"result"`
}

// stubPath is the stub program.
func stubPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("testdata/flowstub/claude")
	require.NoError(t, err)
	return p
}

// stubDir is the stub's fixtures.
func stubDir(t *testing.T) string {
	t.Helper()
	return filepath.Dir(stubPath(t))
}

// runStub runs the stub headless as role with prompt in dir. env is the stub's whole environment
// beyond PATH.
func runStub(t *testing.T, dir string, env []string, role, prompt string, extra ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := stubCommand(t, dir, env, role, prompt, extra...)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

func stubCommand(t *testing.T, dir string, env []string, role, prompt string, extra ...string) *exec.Cmd {
	t.Helper()
	argv := append([]string{"-p", prompt, "--agent", "flow:" + role}, extra...)
	argv = append(argv, "--output-format", "stream-json", "--verbose")
	cmd := exec.Command(stubPath(t), argv...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}, env...)
	return cmd
}

// resultOf decodes the stub's two stdout lines and returns the result's lines.
func resultOf(t *testing.T, stdout string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, lines, 2, "the stub prints an init line and a result line: %q", stdout)
	var init struct{ Type, Subtype string }
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &init), lines[0])
	assert.Equal(t, "system", init.Type)
	assert.Equal(t, "init", init.Subtype)
	var res stubResult
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &res), lines[1])
	require.Equal(t, "result", res.Type)
	var out []string
	for _, l := range strings.Split(res.Result, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	require.NotEmpty(t, out)
	return out
}

// questionsShape is nil when text holds the five lists, each under its heading, in order.
func questionsShape(text string) error {
	at := 0
	for _, h := range []string{"## Names used", "## Names defined", "## Proposed", "## Entry lines", "## Size"} {
		i := strings.Index(text[at:], h+"\n")
		if i < 0 {
			return fmt.Errorf("%q is missing or out of order", h)
		}
		at += i + len(h) + 1
		if strings.TrimSpace(strings.SplitN(text[at:], "\n", 2)[0]) == "" {
			return fmt.Errorf("%q has no line", h)
		}
	}
	return nil
}

// The stub plays each role as an agent job reads it: an init line, a result line ending in its
// status, and what the role does in its worktree.
func TestFlowStub_PlaysEachRoleAsAnAgentJobReadsIt(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	fixtures := stubDir(t)
	logPath := filepath.Join(t.TempDir(), "calls.log")
	env := []string{"FLOWSTUB_DIR=" + fixtures, "FLOWSTUB_LOG=" + logPath}

	tmp := t.TempDir()
	questions := filepath.Join(tmp, "questions", "S1.md")
	repo := t.TempDir()
	gitOut(t, repo, "init", "-q")
	cases := []struct {
		role, prompt string
		dir          string
		verdict      bool
	}{
		{"drafter", "Question round: write only " + questions + ", then report.", tmp, false},
		{"manager", "Judge one question of the draft plan, as the manager.", tmp, false},
		{"skeleton-reviewer", "Review the design of the plan docs/plan.md.", tmp, false},
		{"risk-reviewer", "Review the riskiest tasks of Story 1.", tmp, false},
		{"premise-check", "Check the premises of the plan.", tmp, false},
		{"junior-dev", "Build Story 1.", repo, false},
		{"code-quality-reviewer", "Review the code of Story 1.", tmp, true},
		{"story-reviewer", "Review Story 1.", tmp, true},
		{"doc-writer", "Write the docs of Story 1.", tmp, false},
	}
	for _, c := range cases {
		stdout, stderr, err := runStub(t, c.dir, env, c.role, c.prompt)
		require.NoError(t, err, "%s: %s", c.role, stderr)
		lines := resultOf(t, stdout)
		assert.Equal(t, "STATUS: DONE", lines[len(lines)-1], c.role)
		if c.verdict {
			assert.Contains(t, lines, "VERDICT: APPROVED", c.role)
		}
	}
	text, err := os.ReadFile(questions)
	require.NoError(t, err)
	assert.NoError(t, questionsShape(string(text)))
	calls := stubCalls(t, logPath)
	for _, c := range cases {
		assert.Len(t, callsOf(calls, c.role), 1, "one logged call of %s", c.role)
	}
	assert.NotEmpty(t, strings.TrimSpace(gitOut(t, repo, "log", "--format=%s", "--", "flowstub/hello.txt")), "the developer commits the story's file")

	t.Run("the hold keeps a question round waiting", func(t *testing.T) {
		hold := filepath.Join(t.TempDir(), "hold")
		require.NoError(t, os.WriteFile(hold, nil, 0o644))
		heldLog := filepath.Join(t.TempDir(), "calls.log")
		held := filepath.Join(t.TempDir(), "q", "S1.md")
		cmd := stubCommand(t, t.TempDir(), []string{"FLOWSTUB_DIR=" + fixtures, "FLOWSTUB_LOG=" + heldLog, "FLOWSTUB_HOLD=" + hold},
			"drafter", "Question round: write only "+held+", then report.")
		require.NoError(t, cmd.Start())
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		time.Sleep(time.Second)
		_, err := os.Stat(held)
		assert.True(t, os.IsNotExist(err), "the held drafter wrote nothing")
		assert.Len(t, callsOf(stubCalls(t, heldLog), "drafter"), 1, "the held drafter is in the log from its start")
		require.NoError(t, os.Remove(hold))
		require.Eventually(t, func() bool { _, err := os.Stat(held); return err == nil }, 10*time.Second, 100*time.Millisecond)
		require.NoError(t, cmd.Wait())
	})

	t.Run("a missing FLOWSTUB_DIR stops the stub", func(t *testing.T) {
		stdout, stderr, err := runStub(t, t.TempDir(), []string{"FLOWSTUB_LOG=" + logPath}, "manager", "p")
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
		assert.Equal(t, 1, exit.ExitCode())
		assert.Contains(t, stderr, "FLOWSTUB_DIR")
		assert.Empty(t, stdout)
	})

	t.Run("a drafting resume names its draft by the prompt", func(t *testing.T) {
		dir := t.TempDir()
		stdout, stderr, err := runStub(t, dir, env, "drafter", "The contract is settled. Re-read the contract, and draft.", "--resume", "abc")
		require.NoError(t, err, stderr)
		lines := resultOf(t, stdout)
		assert.Equal(t, "STATUS: DONE", lines[len(lines)-1])
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries, "a prompt with no draft path changes nothing")

		draft := filepath.Join(dir, "drafts", "S1.md")
		stdout, stderr, err = runStub(t, dir, env, "drafter",
			"The contract is settled. If "+draft+" already holds a draft, finish it against the settled contract without redoing what is there.\n", "--resume", "abc")
		require.NoError(t, err, stderr)
		lines = resultOf(t, stdout)
		assert.Equal(t, "STATUS: DONE", lines[len(lines)-1])
		want, err := os.ReadFile(filepath.Join(fixtures, "S1.md"))
		require.NoError(t, err)
		got, err := os.ReadFile(draft)
		require.NoError(t, err)
		assert.Equal(t, string(want), string(got))
		risk, err := os.ReadFile(filepath.Join(dir, "drafts", "risk", "S1.md"))
		require.NoError(t, err)
		assert.Equal(t, "none", strings.TrimSpace(string(risk)))
	})
}

// pipelineEnv is a sandbox set up for the stub: its files and the sandbox.
type pipelineEnv struct {
	sb                      *devsandbox.Sandbox
	goFile, outFile, logOut string
	holdFile                string
}

// editConfig reads the JSON config at path, lets change edit it, and writes it back whole.
func editConfig(t *testing.T, path string, change func(cfg map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	cfg := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &cfg))
	change(cfg)
	out, err := json.MarshalIndent(cfg, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, out, 0o644))
}

// pipelineSandbox makes a sandbox whose default program is the stub. It sets the stub's
// environment before any loom command, since the daemon and every agent job inherit it.
func pipelineSandbox(t *testing.T) *pipelineEnv {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed (flow's tools need it)")
	}
	files := t.TempDir()
	p := &pipelineEnv{
		goFile:   filepath.Join(files, "go"),
		outFile:  filepath.Join(files, "out"),
		logOut:   filepath.Join(files, "calls.log"),
		holdFile: filepath.Join(files, "hold"),
	}
	p.sb = newSandbox(t, "")
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("FLOWSTUB_DIR", stubDir(t))
	t.Setenv("FLOWSTUB_LOOM", p.sb.LoomBin())
	t.Setenv("FLOWSTUB_PERSONA", filepath.Join(p.sb.PersonaDir(), "claude"))
	t.Setenv("FLOWSTUB_GO", p.goFile)
	t.Setenv("FLOWSTUB_OUT", p.outFile)
	t.Setenv("FLOWSTUB_LOG", p.logOut)
	t.Setenv("FLOWSTUB_HOLD", p.holdFile)
	for _, dir := range []string{p.sb.GlobalDir(), p.sb.WorkspaceConfigDir()} {
		global := dir == p.sb.GlobalDir()
		editConfig(t, filepath.Join(dir, "config.json"), func(cfg map[string]any) {
			profiles, _ := cfg["profiles"].([]any)
			cfg["profiles"] = append(profiles, map[string]any{"name": "flowstub", "program": stubPath(t)})
			cfg["default_program"] = "flowstub"
			if global {
				cfg["claude_permission_mode"] = "auto"
			}
		})
	}
	return p
}

// pipelinesInTry is `loom flow pipelines` run in worktree: its lines. It never fails the test, so a
// require.Eventually condition can call it.
func pipelinesInTry(sb *devsandbox.Sandbox, worktree string) ([]string, error) {
	out, err := watchLoomIn(sb, worktree, sb.LoomBin(), "flow", "pipelines")
	if err != nil {
		return nil, fmt.Errorf("flow pipelines: %w: %s", err, out)
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines, nil
}

// pipelinesIn is pipelinesInTry that fails the test on an error.
func pipelinesIn(t *testing.T, sb *devsandbox.Sandbox, worktree string) []string {
	t.Helper()
	lines, err := pipelinesInTry(sb, worktree)
	require.NoError(t, err)
	return lines
}

// pipelineIs is whether the pipeline is in state; an unreadable list is no.
func pipelineIs(sb *devsandbox.Sandbox, worktree, state string) bool {
	lines, err := pipelinesInTry(sb, worktree)
	return err == nil && stateOf(lines, pipelineID) == state
}

// stateOf is the second field of the line of id, or "".
func stateOf(lines []string, id string) string {
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == id {
			return f[1]
		}
	}
	return ""
}

// plainLoom runs `loom args…` in dir from a plain shell: none of the variables a process loom
// launched carries (unset, never empty).
func plainLoom(t *testing.T, sb *devsandbox.Sandbox, dir string, args ...string) (string, error) {
	t.Helper()
	argv := []string{"env"}
	for _, name := range []string{"LOOM_LAUNCH", "LOOM_FLOW_AGENT", "LOOM_FLOW_RUN", "LOOM_JOB", "LOOM_DAEMON_CHILD", "LOOM_FLOW_ROOT"} {
		argv = append(argv, "-u", name)
	}
	argv = append(argv, sb.LoomBin())
	return watchLoomIn(sb, dir, append(argv, args...)...)
}

// gate is `loom flow args…` from a plain shell in worktree.
func gate(t *testing.T, sb *devsandbox.Sandbox, worktree string, args ...string) (string, error) {
	t.Helper()
	return plainLoom(t, sb, worktree, append([]string{"flow"}, args...)...)
}

// pairedWeb enables the web layer on a loopback port and pairs a device with it.
func pairedWeb(t *testing.T, sb *devsandbox.Sandbox) *webClient {
	t.Helper()
	addr := freeLoopbackAddr(t)
	web := &webClient{t: t, origin: "http://" + addr, client: &http.Client{Timeout: 45 * time.Second}}
	loomWeb := webCommand(t, sb)
	loomWeb("enable", "--listen", addr, "--origin", web.origin)
	awaitListening(t, addr)
	code := pairingCode.FindString(loomWeb("pair", "--name", "e2e-flow"))
	require.NotEmpty(t, code, "loom web pair printed no code")
	web.pairWith(code)
	return web
}

// flowEntry is a session's entry of GET /api/v1/flows for the pipeline tests.
type flowEntry struct {
	Title string `json:"title"`
	Flow  struct {
		Plan     string `json:"plan"`
		Asks     string `json:"asks"`
		Phase    string `json:"phase"`
		Pipeline *struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"pipeline"`
	} `json:"flow"`
}

// flowOfTry reads GET /api/v1/flows and returns the entry of the session titled title, or an error;
// it never fails the test, so a require.Eventually condition can call it.
func flowOfTry(web *webClient, title string) (flowEntry, error) {
	req := web.request(http.MethodGet, "/api/v1/flows", nil)
	req.AddCookie(&http.Cookie{Name: webCookie, Value: web.token})
	resp, err := web.client.Do(req)
	if err != nil {
		return flowEntry{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return flowEntry{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return flowEntry{}, fmt.Errorf("GET /api/v1/flows: %d %s", resp.StatusCode, body)
	}
	var doc struct {
		Live []flowEntry `json:"live"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return flowEntry{}, err
	}
	for _, e := range doc.Live {
		if e.Title == title {
			return e, nil
		}
	}
	return flowEntry{}, fmt.Errorf("no flow of %q in %s", title, body)
}

// cardIs is whether the session's card asks asks and its pipeline is in state.
func cardIs(web *webClient, title, asks, state string) bool {
	e, err := flowOfTry(web, title)
	return err == nil && e.Flow.Asks == asks && e.Flow.Pipeline != nil && e.Flow.Pipeline.ID == pipelineID && e.Flow.Pipeline.State == state
}

// designerRow is a session of `loom session list --json`, with the id sessionRow lacks.
type designerRow struct {
	ID       uint64 `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Worktree string `json:"worktree"`
}

// designerOf is the row of title; ok is false when it is not listed or the list cannot be read.
func designerOf(sb *devsandbox.Sandbox, title string) (designerRow, bool) {
	out, err := watchLoom(sb, sb.LoomBin(), "session", "list", "--json", "-w", devsandbox.WorkspaceName)
	if err != nil {
		return designerRow{}, false
	}
	var rows []designerRow
	if json.Unmarshal([]byte(out), &rows) != nil {
		return designerRow{}, false
	}
	for _, r := range rows {
		if r.Title == title {
			return r, true
		}
	}
	return designerRow{}, false
}

// startDesigner starts the design session and returns its row once its pane shows the persona's
// banner (the stub has exec'd it).
func startDesigner(t *testing.T, sb *devsandbox.Sandbox) designerRow {
	t.Helper()
	sessionCLI(t, sb, "new", pipelineTitle)
	require.Eventually(t, func() bool {
		return hasSession(sb, pipelineTitle) && strings.Contains(paneText(t, sb, tmux.ToLoomTmuxName(pipelineTitle)), "commands: work N")
	}, uiTimeout, 100*time.Millisecond, "the design session never came up")
	row, ok := designerOf(sb, pipelineTitle)
	require.True(t, ok, "the design session is not listed")
	require.NotZero(t, row.ID)
	require.NotEmpty(t, row.Worktree)
	return row
}

// readOut is the design session's own command output, "" before it exists.
func readOut(p *pipelineEnv) string {
	raw, _ := os.ReadFile(p.outFile)
	return string(raw)
}

// submitFromTheDesigner has the design session commit the skeleton and run submit and approve.
func submitFromTheDesigner(t *testing.T, p *pipelineEnv) {
	t.Helper()
	require.NoError(t, os.WriteFile(p.goFile, nil, 0o644))
	require.Eventually(t, func() bool {
		out := readOut(p)
		return strings.Contains(out, "== flow submit docs/plan.md exit 0") && strings.Contains(out, "== flow approve docs/plan.md exit")
	}, uiTimeout, 100*time.Millisecond, "the design session's commands never finished:\n%s", readOut(p))
}

func isPaused(sb *devsandbox.Sandbox) bool {
	row, ok := designerOf(sb, pipelineTitle)
	return ok && strings.EqualFold(row.Status, "paused")
}

func absGitDir(t *testing.T, worktree string) string {
	t.Helper()
	dir := strings.TrimSpace(gitOut(t, worktree, "rev-parse", "--absolute-git-dir"))
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		return r
	}
	return dir
}

// requirePipelineCalls asserts every logged flow agent's call ran from the pipeline's flow copy under its launch.
func requirePipelineCalls(t *testing.T, calls []stubCall, copyDir string, session uint64) {
	t.Helper()
	launch := fmt.Sprintf("pipeline:%d:%s", session, pipelineID)
	for _, c := range calls {
		if c.Role == "" {
			continue // the daemon's own queue advisor runs claude with no --agent: not a flow agent
		}
		root := c.FlowRoot
		if r, err := filepath.EvalSymlinks(root); err == nil {
			root = r
		}
		assert.Equal(t, copyDir, root, "role %q ran from another flow root than the pipeline's", c.Role)
		assert.Equal(t, launch, c.Launch, "role %q ran under another launch than the pipeline's", c.Role)
	}
}

// A design session submits its skeleton; the owner, from a plain shell, approves it (the session
// pauses, the draft engine runs to the second gate) and starts it (the run engine carries the plan
// to its end). The record, the card and the session's status follow each step, and every agent
// runs under the pipeline's environment.
func TestE2E_FlowPipeline_CarriesAPlanFromSubmitToTheEnd(t *testing.T) {
	p := pipelineSandbox(t)
	sb := p.sb
	web := pairedWeb(t, sb)

	// Stage 1: the stub submits; its own approve is refused inside loom.
	designer := startDesigner(t, sb)
	worktree := designer.Worktree
	submitFromTheDesigner(t, p)
	out := readOut(p)
	assert.Contains(t, out, "submitted docs/plan.md: the first gate is on the board; end your turn here")
	assert.Regexp(t, `== flow approve docs/plan\.md exit [1-9]`, out)
	assert.Contains(t, out, "refused inside a process loom launched ($LOOM_LAUNCH is set)")
	assert.Equal(t, []string{"plan  submitted  docs/plan.md"}, pipelinesIn(t, sb, worktree))
	assert.False(t, isPaused(sb), "a refused approve pauses nothing")
	require.Eventually(t, func() bool { return cardIs(web, pipelineTitle, "gate-draft", "submitted") }, uiTimeout, 200*time.Millisecond,
		"no gate-draft card for the submitted pipeline")

	// Stage 2: approve pauses the session and the draft engine runs to the second gate.
	out, err := gate(t, sb, worktree, "approve", pipelinePlan)
	require.NoError(t, err, out)
	assert.Contains(t, out, "approved docs/plan.md: the session is paused and the draft engine started")
	require.Eventually(t, func() bool { return isPaused(sb) }, uiTimeout, 200*time.Millisecond, "the session never paused")
	first := stateOf(pipelinesIn(t, sb, worktree), pipelineID)
	assert.Contains(t, []string{"drafting", "drafted"}, first)
	require.Eventually(t, func() bool { return pipelineIs(sb, worktree, "drafted") }, flowTimeout, 500*time.Millisecond,
		"the draft never reached drafted:\n%s", sb.TailLogs(40))
	require.Eventually(t, func() bool { return cardIs(web, pipelineTitle, "gate-run", "drafted") }, uiTimeout, 200*time.Millisecond,
		"no gate-run card for the drafted pipeline")

	copyDir := filepath.Join(absGitDir(t, worktree), "loom-flow", pipelineID)
	assert.DirExists(t, filepath.Join(copyDir, "plugin"))
	calls := stubCalls(t, p.logOut)
	for _, role := range []string{"drafter", "manager", "skeleton-reviewer"} {
		assert.NotEmpty(t, callsOf(calls, role), "no %s call in the log", role)
	}
	requirePipelineCalls(t, calls, copyDir, designer.ID)
	show, err := plainLoom(t, sb, worktree, "flow", "draft", "show")
	require.NoError(t, err, show)
	assert.Contains(t, show, "pipeline: plan")
	assert.Empty(t, strings.TrimSpace(gitOut(t, worktree, "status", "--porcelain")), "the draft committed the plan")
	assert.Equal(t, "docs(flow): draft plan", strings.TrimSpace(gitOut(t, worktree, "log", "-1", "--format=%s", "--", pipelinePlan)))
	plan, err := os.ReadFile(filepath.Join(worktree, pipelinePlan))
	require.NoError(t, err)
	assert.Contains(t, string(plan), "## Story 1")
	again, err := gate(t, sb, worktree, "approve", pipelinePlan)
	assert.Error(t, err, "a second approve is refused")
	assert.NotContains(t, again, "approved docs/plan.md")
	assert.Equal(t, "drafted", stateOf(pipelinesIn(t, sb, worktree), pipelineID))

	// Stage 3: start runs the plan to its end.
	out, err = gate(t, sb, worktree, "start", pipelinePlan)
	require.NoError(t, err, out)
	assert.Contains(t, out, "started the run of docs/plan.md")
	// The reply precedes the daemon's background look, so the record may still read drafted.
	assert.Contains(t, []string{"drafted", "running", "ended"}, stateOf(pipelinesIn(t, sb, worktree), pipelineID), "the record's first look after start")
	require.Eventually(t, func() bool { return pipelineIs(sb, worktree, "ended") }, flowTimeout, 500*time.Millisecond,
		"the run never ended:\n%s", sb.TailLogs(40))
	require.Eventually(t, func() bool { return cardIs(web, pipelineTitle, "pipeline-ended", "ended") }, uiTimeout, 200*time.Millisecond,
		"no pipeline-ended card")
	assert.NotEmpty(t, strings.TrimSpace(gitOut(t, worktree, "log", "--format=%s", "--", "flowstub/hello.txt")), "the story's commit")
	hello, err := os.ReadFile(filepath.Join(worktree, "flowstub", "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello from the flow stub\n", string(hello))
	calls = stubCalls(t, p.logOut)
	for _, role := range []string{"junior-dev", "code-quality-reviewer"} {
		assert.NotEmpty(t, callsOf(calls, role), "no %s call in the log", role)
	}
	requirePipelineCalls(t, calls, copyDir, designer.ID)
	assert.True(t, isPaused(sb), "the end leaves the session paused")
	require.Eventually(t, func() bool { _, err := os.Stat(copyDir); return os.IsNotExist(err) }, uiTimeout, 200*time.Millisecond,
		"the pipeline's flow copy outlived its engines")
	late, err := gate(t, sb, worktree, "start", pipelinePlan)
	assert.Error(t, err, "a start after the end is refused")
	assert.NotContains(t, late, "started the run")
}

// jobRow is a row of `loom job list --all`.
type jobRow struct{ ID, State, Desc, Owner string }

var columnGap = regexp.MustCompile(`\s{2,}`)

// jobRowsTry reads the job list; it never fails the test.
func jobRowsTry(sb *devsandbox.Sandbox) ([]jobRow, error) {
	out, err := watchLoom(sb, sb.LoomBin(), "job", "list", "--all")
	if err != nil {
		return nil, fmt.Errorf("job list: %w: %s", err, out)
	}
	var rows []jobRow
	for _, line := range strings.Split(out, "\n") {
		cols := columnGap.Split(strings.TrimSpace(line), -1)
		if len(cols) < 4 {
			continue
		}
		if _, err := strconv.Atoi(cols[0]); err != nil {
			continue
		}
		rows = append(rows, jobRow{ID: cols[0], State: cols[1], Desc: cols[2], Owner: cols[3]})
	}
	return rows, nil
}

func jobRows(t *testing.T, sb *devsandbox.Sandbox) []jobRow {
	t.Helper()
	rows, err := jobRowsTry(sb)
	require.NoError(t, err)
	return rows
}

// engineOf is the draft engine's jobs, each described `flow draft <id>`.
func engineOf(rows []jobRow) []jobRow {
	var out []jobRow
	for _, r := range rows {
		if strings.HasPrefix(r.Desc, "flow draft ") {
			out = append(out, r)
		}
	}
	return out
}

// engineProcess is the pid of the sandbox build's `loom flow draft engine` process, 0 for none.
func engineProcess(sb *devsandbox.Sandbox) int {
	for _, c := range engineCandidates(sb) {
		if c.mine && c.alive {
			return c.pid
		}
	}
	return 0
}

// engineEntries describes every process whose command line is `<x> flow draft engine …`, whichever
// build it runs, for a failure message.
func engineEntries(sb *devsandbox.Sandbox) string {
	var parts []string
	for _, c := range engineCandidates(sb) {
		parts = append(parts, fmt.Sprintf("pid %d exe %q alive=%v sandbox-build=%v", c.pid, c.exe, c.alive, c.mine))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// engineCandidate is a /proc entry whose command line is `<x> flow draft engine …`.
type engineCandidate struct {
	pid         int
	exe         string
	alive, mine bool // mine: its executable is in the sandbox's bin dir
}

func engineCandidates(sb *devsandbox.Sandbox) []engineCandidate {
	bin, err := filepath.EvalSymlinks(sb.BinDir())
	if err != nil {
		bin = sb.BinDir()
	}
	var out []engineCandidate
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		if len(args) < 5 || args[1] != "flow" || args[2] != "draft" || args[3] != "engine" {
			continue
		}
		exe, err := filepath.EvalSymlinks(exeOf(pid))
		if err != nil {
			exe = exeOf(pid)
		}
		out = append(out, engineCandidate{pid: pid, exe: exe, alive: alive(pid), mine: err == nil && filepath.Dir(exe) == bin})
	}
	return out
}

// environOf is the entries of process pid's environment.
func environOf(t *testing.T, pid int) []string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

// A daemon restart while the draft's drafter is held: the next daemon resumes the draft engine once,
// with the pipeline's environment and not its own, the held drafter is neither killed nor sent
// again, and every job of the draft keeps the design session as its owner.
func TestE2E_FlowPipeline_ARestartResumesTheDraftWithThePipelinesEnvironment(t *testing.T) {
	if exeOf(os.Getpid()) == "" {
		t.Skip("no /proc to find the engine's process by")
	}
	p := pipelineSandbox(t)
	sb := p.sb
	require.NoError(t, os.WriteFile(p.holdFile, nil, 0o644))

	designer := startDesigner(t, sb)
	worktree := designer.Worktree
	require.NoError(t, os.WriteFile(p.goFile, nil, 0o644))
	require.Eventually(t, func() bool { return strings.Contains(readOut(p), "== flow submit docs/plan.md exit 0") }, uiTimeout, 100*time.Millisecond,
		"the design session never submitted:\n%s", readOut(p))

	// 1. approve; the drafter is in flight, held.
	out, err := gate(t, sb, worktree, "approve", pipelinePlan)
	require.NoError(t, err, out)
	require.Eventually(t, func() bool {
		calls, err := stubCallsTry(p.logOut)
		return err == nil && len(callsOf(calls, "drafter")) > 0 && pipelineIs(sb, worktree, "drafting")
	}, uiTimeout, 200*time.Millisecond, "the drafter never started:\n%s", sb.TailLogs(40))

	// 2. the draft's jobs are the design session's.
	var firstEngine string
	require.Eventually(t, func() bool {
		rows, err := jobRowsTry(sb)
		return err == nil && len(engineOf(rows)) == 1 && drafterRunning(rows)
	}, uiTimeout, 200*time.Millisecond, "no engine job and running drafter job: %+v", jobRows(t, sb))
	rows := jobRows(t, sb)
	require.Len(t, engineOf(rows), 1)
	firstEngine = engineOf(rows)[0].ID
	for _, r := range rows {
		if strings.HasPrefix(r.Desc, "flow draft ") || strings.Contains(r.Desc, "flow:drafter") {
			assert.Equal(t, pipelineTitle, r.Owner, "job %s (%s) has the design session as its owner", r.ID, r.Desc)
		}
	}

	// 3. stop the engine's process, stop the daemon, kill the engine.
	engine := engineProcess(sb)
	require.NotZero(t, engine, "no `loom flow draft engine` process of this sandbox's build (jobs: %+v; matching /proc entries: %s)", rows, engineEntries(sb))
	require.NoError(t, syscall.Kill(engine, syscall.SIGSTOP))
	engineDead := false // once waitExit has seen it dead its pid may be reused: the cleanup must not signal it
	t.Cleanup(func() {
		if !engineDead {
			_ = syscall.Kill(engine, syscall.SIGKILL)
		}
	})
	rec := servingDaemon(t, sb)
	stopped, err := runLoom(t, sb, sb.LoomBin(), "serve", "stop")
	require.NoError(t, err, stopped)
	require.True(t, waitExit(rec.PID, uiTimeout), "the daemon did not stop")
	require.NoError(t, syscall.Kill(engine, syscall.SIGKILL))
	require.True(t, waitExit(engine, uiTimeout), "the engine did not die")
	engineDead = true
	before := flowAgentCalls(stubCalls(t, p.logOut))

	// 4. the next daemon starts from a plain shell and resumes the engine, once.
	t.Cleanup(func() {
		if t.Failed() {
			rows, _ := jobRowsTry(sb)
			show, _ := plainLoom(t, sb, worktree, "flow", "draft", "show")
			t.Logf("the draft's jobs and state when the test failed:\n%+v\n%s", rows, show)
		}
	})
	listed, err := plainLoom(t, sb, worktree, "job", "list", "--all")
	require.NoError(t, err, listed)
	pids := daemonsOf(sb.BinDir())
	require.Len(t, pids, 1, "one daemon serves the sandbox")
	for _, kv := range environOf(t, pids[0]) {
		for _, name := range []string{"LOOM_LAUNCH=", "LOOM_JOB=", "LOOM_FLOW_ROOT="} {
			require.False(t, strings.HasPrefix(kv, name), "the daemon's environment holds %s…: the resumed engine's would not be its own", name)
		}
	}
	require.Eventually(t, func() bool {
		show, err := plainLoom(t, sb, worktree, "flow", "draft", "show")
		if err != nil || !strings.Contains(show, "pipeline: plan") {
			return false
		}
		rows, err := jobRowsTry(sb)
		if err != nil {
			return false
		}
		eng := engineOf(rows)
		if len(eng) != 2 {
			return false
		}
		first, next := byID(eng, firstEngine), otherEngine(eng, firstEngine)
		return first.ID != "" && next.ID != "" && first.State != "running" && next.State == "running"
	}, flowTimeout, 500*time.Millisecond, "the daemon never resumed the engine once")
	resumed := otherEngine(engineOf(jobRows(t, sb)), firstEngine).ID
	drafters := callsOf(stubCalls(t, p.logOut), "drafter")
	require.Len(t, drafters, 1, "the held drafter was sent again")
	require.NotEmpty(t, drafters[0].Target, "the held drafter's questions path was not read from its prompt")
	require.Equal(t, "no", drafters[0].Resume, "the held drafter is a fresh start")
	_, statErr := os.Stat(drafters[0].Target)
	assert.True(t, os.IsNotExist(statErr), "the held drafter's questions file is already written")
	assert.True(t, drafterRunning(jobRows(t, sb)), "the restart killed the held drafter")
	require.NoError(t, os.Remove(p.holdFile))

	// 5. the draft finishes.
	require.Eventually(t, func() bool { return pipelineIs(sb, worktree, "drafted") }, flowTimeout, 500*time.Millisecond,
		"the draft never reached drafted:\n%s", sb.TailLogs(40))
	calls := stubCalls(t, p.logOut)
	var fresh int
	for _, c := range callsOf(calls, "drafter") {
		if c.Resume == "no" {
			fresh++
		}
	}
	assert.Equal(t, 1, fresh, "one drafter start, never a replay")
	requirePipelineCalls(t, calls, filepath.Join(absGitDir(t, worktree), "loom-flow", pipelineID), designer.ID)
	assert.Greater(t, flowAgentCalls(calls), before, "flow agent calls followed the restart")
	rows = jobRows(t, sb)
	eng := engineOf(rows)
	require.Len(t, eng, 2, "the engine is resumed once per loss")
	assert.Equal(t, firstEngine, byID(eng, firstEngine).ID)
	assert.Equal(t, resumed, otherEngine(eng, firstEngine).ID)
	for _, r := range rows {
		if strings.HasPrefix(r.Desc, "flow draft ") || strings.Contains(r.Desc, "flow:drafter") {
			assert.Equal(t, pipelineTitle, r.Owner, "job %s (%s) keeps the design session as its owner", r.ID, r.Desc)
		}
	}
}

// drafterRunning is whether a drafter's job runs.
func drafterRunning(rows []jobRow) bool {
	for _, r := range rows {
		if strings.Contains(r.Desc, "flow:drafter") && r.State == "running" {
			return true
		}
	}
	return false
}

// byID is the row with id, the zero row for none (`loom job list` is not in id order).
func byID(rows []jobRow, id string) jobRow {
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	return jobRow{}
}

// otherEngine is the row of rows whose id is not id, the zero row for none.
func otherEngine(rows []jobRow, id string) jobRow {
	for _, r := range rows {
		if r.ID != id {
			return r
		}
	}
	return jobRow{}
}
