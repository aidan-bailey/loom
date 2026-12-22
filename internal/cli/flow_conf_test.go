package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeConf is a flowConf with the test's answers: its own state dir, the
// gate lines it is given, and a vacuous check that finds nothing unless the
// test says otherwise. It records each Gates call's arguments.
type fakeConf struct {
	state    string
	gates    []string
	gatesErr error
	vacuous  func(file string) (string, bool, error)
	gateArgs [][]string
}

func (f *fakeConf) State() (string, error) { return f.state, nil }

func (f *fakeConf) Gates(args ...string) ([]string, error) {
	f.gateArgs = append(f.gateArgs, args)
	return f.gates, f.gatesErr
}

func (f *fakeConf) Vacuous(file string) (string, bool, error) {
	if f.vacuous == nil {
		return "", false, nil
	}
	return f.vacuous(file)
}

// useFakeConf makes newFlowConf answer with a fakeConf for the test.
func useFakeConf(t *testing.T) *fakeConf {
	t.Helper()
	f := &fakeConf{state: t.TempDir()}
	old := newFlowConf
	newFlowConf = func() (flowConf, func(), error) { return f, func() {}, nil }
	t.Cleanup(func() { newFlowConf = old })
	return f
}

// flowJobsDaemon serves a test daemon for flow's job commands, with no
// launch and a fake flowconf whose state dir is the test's own.
func flowJobsDaemon(t *testing.T) (*testDaemon, *fakeConf) {
	t.Helper()
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	d := serveDaemon(t, "true")
	return d, useFakeConf(t)
}

const fakeFlowconf = `import sys
cmd = sys.argv[1]
if cmd == "state":
    print("/the/state")
elif cmd == "gates" and sys.argv[2] == "--final":
    print("RUN echo a")
    print("FAIL cargo doc {packages} (cannot expand {packages}: no metadata)")
    sys.exit(1)
elif cmd == "gates":
    print("flowconf: no usable profile", file=sys.stderr)
    sys.exit(1)
elif cmd == "vacuous" and sys.argv[2] == "hollow":
    print("0 passed")
    print("0 passed again")
elif cmd == "vacuous" and sys.argv[2] == "fine":
    sys.exit(1)
else:
    print("flowconf: bad pattern", file=sys.stderr)
    sys.exit(2)
`

func TestScriptConf_ReadsFlowconfsAnswers(t *testing.T) {
	needPython(t)
	conf := scriptConf{root: fakeFlowRoot(t, map[string]string{"flowconf.py": fakeFlowconf})}

	state, err := conf.State()
	require.NoError(t, err)
	assert.Equal(t, "/the/state", state)

	lines, err := conf.Gates("--final")
	require.NoError(t, err, "exit 1 with a FAIL line is still an expansion")
	assert.Equal(t, []string{"RUN echo a", "FAIL cargo doc {packages} (cannot expand {packages}: no metadata)"}, lines)
	_, err = conf.Gates("--story", "abc")
	assert.ErrorContains(t, err, "no usable profile", "exit 1 with no FAIL line is an error")

	match, vacuous, err := conf.Vacuous("hollow")
	require.NoError(t, err)
	assert.True(t, vacuous)
	assert.Equal(t, "0 passed", match)
	_, vacuous, err = conf.Vacuous("fine")
	require.NoError(t, err)
	assert.False(t, vacuous)
	_, _, err = conf.Vacuous("broken")
	assert.ErrorContains(t, err, "bad pattern")
}

func TestFlowDaemon_ADaemonItCantReachExits125(t *testing.T) {
	useFakeConf(t)
	old := Join
	Join = nil
	t.Cleanup(func() { Join = old })
	_, _, err := runFlow(t, "wait", "start", "build", "--", "true")
	assert.Equal(t, exitNotRun, flowExit(err))
	assert.ErrorContains(t, err, "no way to reach the loom daemon")
}

// docs-check's exit 1 lists the strays, but a crash exits 1 too: one with
// no paths is an error, never a pass that changed only docs (the doc pass's
// spec, §5.4).
func TestScriptTools_DocsCheck(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "lib"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, flow.RosterFile), []byte("loom flow roster 0123456789ab\n"), 0o600))
	stub := func(code int, out string) {
		script := fmt.Sprintf("import sys\nsys.stdout.write(%q)\nsys.stderr.write('why it failed')\nsys.exit(%d)\n", out, code)
		require.NoError(t, os.WriteFile(filepath.Join(root, "lib", "flowconf.py"), []byte(script), 0o600))
	}
	tools := scriptTools{root: root}

	stub(0, "")
	strays, err := tools.DocsCheck("b", "h")
	require.NoError(t, err)
	assert.Empty(t, strays)

	stub(1, "main.go\ngo.sum\n")
	strays, err = tools.DocsCheck("b", "h")
	require.NoError(t, err)
	assert.Equal(t, []string{"main.go", "go.sum"}, strays)

	stub(1, "")
	_, err = tools.DocsCheck("b", "h")
	assert.ErrorContains(t, err, "exited 1 and listed no paths: why it failed")

	stub(2, "")
	_, err = tools.DocsCheck("b", "h")
	assert.ErrorContains(t, err, "exited 2: why it failed")

	stub(0, "main.go\n")
	_, err = tools.DocsCheck("b", "h")
	assert.Error(t, err, "exit 0 with a path is no answer")
}

// A flow command the daemon runs carries config.EnvDaemonChild; the jobs it
// queues (the engine, its agents and gates) must not, or a loom they start
// from a sandbox could not replace its own daemon.
func TestFlowJob_DropsTheDaemonChildMark(t *testing.T) {
	t.Setenv(config.EnvDaemonChild, "1")
	t.Setenv("LOOM_FLOWJOB_KEPT", "yes")
	sub := flowJob([]string{"true"}, "x", t.TempDir(), 0)
	for _, kv := range sub.Env {
		name, _, _ := strings.Cut(kv, "=")
		assert.NotEqual(t, config.EnvDaemonChild, name, kv)
	}
	assert.Contains(t, sub.Env, "LOOM_FLOWJOB_KEPT=yes", "the rest of the environment passes")
}

func TestFlowRun_AQueuedEngineLacksTheDaemonChildMark(t *testing.T) {
	_, _, _ = runFixture(t, runStory("1", "intermediate-dev"))
	t.Setenv(config.EnvDaemonChild, "1")
	t.Setenv("LOOM_FLOWJOB_KEPT", "yes")
	var queued []sched.Submit
	old := submitFlowJob
	submitFlowJob = func(c *client, sub sched.Submit) (sched.JobID, error) {
		queued = append(queued, sub)
		return old(c, sub)
	}
	t.Cleanup(func() { submitFlowJob = old })

	out, _, err := runRun(t, "", "start", "docs/2026-11-06-the-plan.md")
	require.NoError(t, err, out)
	require.Len(t, queued, 1)
	assert.NotContains(t, queued[0].Env, config.EnvDaemonChild+"=1")
	assert.Contains(t, queued[0].Env, "LOOM_FLOWJOB_KEPT=yes")
}

// stubScript is what a stubbed flow script prints, writes to stderr and exits
// with.
type stubScript struct {
	out, errOut string
	code        int
}

// stubFlowRoot is a flow root whose lib holds the scripts as python stubs. A
// stub appends "<script> <its arguments>" to a log and answers as given; the
// function returned is the log's lines so far.
func stubFlowRoot(t *testing.T, scripts map[string]stubScript) (string, func() []string) {
	t.Helper()
	needPython(t)
	log := filepath.Join(t.TempDir(), "calls")
	bodies := map[string]string{}
	for name, s := range scripts {
		bodies[name] = fmt.Sprintf("import sys\nwith open(%s, 'a') as f:\n    f.write(%s + ' '.join(sys.argv[1:]) + '\\n')\nsys.stdout.write(%s)\nsys.stderr.write(%s)\nsys.exit(%d)\n",
			strconv.Quote(log), strconv.Quote(name+" "), strconv.Quote(s.out), strconv.Quote(s.errOut), s.code)
	}
	root := fakeFlowRoot(t, bodies)
	return root, func() []string {
		b, err := os.ReadFile(log)
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

func TestNewDraftTools_AreTheScriptTools(t *testing.T) {
	assert.Equal(t, scriptTools{root: "/flow"}, newDraftTools("/flow"))
}

// The skeleton check is check-plan's JSON on success, its FAIL lines on exit
// 1, and an error for anything else.
func TestScriptTools_SkeletonIsCheckPlansJSONOrItsFailLines(t *testing.T) {
	root, calls := stubFlowRoot(t, map[string]stubScript{"check_plan.py": {out: `{"spec": "s.md"}`}})
	raw, fails, err := scriptTools{root: root}.Skeleton("docs/p.md")
	require.NoError(t, err)
	assert.JSONEq(t, `{"spec": "s.md"}`, string(raw))
	assert.Empty(t, fails)
	assert.Equal(t, []string{"check_plan.py --skeleton --json docs/p.md"}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"check_plan.py": {out: "FAIL [skeleton] docs/p.md: no spec\n", code: 1}})
	raw, fails, err = scriptTools{root: root}.Skeleton("docs/p.md")
	require.NoError(t, err)
	assert.Nil(t, raw)
	assert.Equal(t, "FAIL [skeleton] docs/p.md: no spec\n", fails)

	root, _ = stubFlowRoot(t, map[string]stubScript{"check_plan.py": {errOut: "usage", code: 2}})
	_, _, err = scriptTools{root: root}.Skeleton("docs/p.md")
	assert.ErrorContains(t, err, "check_plan.py exited 2: usage")
}

// The drafts directory, the drafter's block and the roster are flowconf.py's
// answers, the directory and the roster trimmed and the block as printed.
func TestScriptTools_TheDraftersConfAnswers(t *testing.T) {
	root, calls := stubFlowRoot(t, map[string]stubScript{"flowconf.py": {out: "[drafter]\nPrefix: none\n"}})
	tools := scriptTools{root: root}
	block, err := tools.Drafter()
	require.NoError(t, err)
	assert.Equal(t, "[drafter]\nPrefix: none\n", block)
	dir, err := tools.Drafts("2026-11-26-the-plan")
	require.NoError(t, err)
	assert.Equal(t, "[drafter]\nPrefix: none", dir, "the path flowconf.py prints, trimmed")
	roster, err := tools.Roster()
	require.NoError(t, err)
	assert.Equal(t, "[drafter]\nPrefix: none", roster)
	assert.Equal(t, []string{"flowconf.py show --for drafter", "flowconf.py drafts 2026-11-26-the-plan", "flowconf.py roster"}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: "no profile", code: 1}})
	_, err = scriptTools{root: root}.Drafter()
	assert.ErrorContains(t, err, "flowconf.py exited 1: no profile")
}

// The join runs with the drafts directory it is told, and its FAIL lines are
// the failure, not an error.
func TestScriptTools_JoinGivesItsFailLines(t *testing.T) {
	root, calls := stubFlowRoot(t, map[string]stubScript{"plan_join.py": {out: "joined 2 stories into docs/p.md: 300 lines\n"}})
	fails, err := scriptTools{root: root}.Join("docs/p.md", "/w/.flow/drafts/p")
	require.NoError(t, err)
	assert.Empty(t, fails)
	assert.Equal(t, []string{"plan_join.py docs/p.md --drafts /w/.flow/drafts/p"}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"plan_join.py": {out: "FAIL [join] docs/p.md: S3.md is missing\n", code: 1}})
	fails, err = scriptTools{root: root}.Join("docs/p.md", "/d")
	require.NoError(t, err)
	assert.Equal(t, "FAIL [join] docs/p.md: S3.md is missing\n", fails)

	root, _ = stubFlowRoot(t, map[string]stubScript{"plan_join.py": {errOut: "boom", code: 2}})
	_, err = scriptTools{root: root}.Join("docs/p.md", "/d")
	assert.ErrorContains(t, err, "plan_join.py exited 2: boom")
}

// The lint warnings are the WARN [lint] lines of a plain check-plan run,
// whether the plan passes or fails.
func TestScriptTools_LintIsTheWarnLinesOfAPlainRun(t *testing.T) {
	out := "OK: docs/p.md: 2 stories; spec s.md\nWARN [lint] docs/p.md: Story 1 is long\nWARN [lint] docs/p.md: Story 2 has no risk file\n"
	root, calls := stubFlowRoot(t, map[string]stubScript{"check_plan.py": {out: out}})
	warns, err := scriptTools{root: root}.Lint("docs/p.md")
	require.NoError(t, err)
	assert.Equal(t, []string{"WARN [lint] docs/p.md: Story 1 is long", "WARN [lint] docs/p.md: Story 2 has no risk file"}, warns)
	assert.Equal(t, []string{"check_plan.py docs/p.md"}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"check_plan.py": {out: "FAIL [plan] docs/p.md: x\nWARN [lint] docs/p.md: y\n", code: 1}})
	warns, err = scriptTools{root: root}.Lint("docs/p.md")
	require.NoError(t, err)
	assert.Equal(t, []string{"WARN [lint] docs/p.md: y"}, warns, "a failing plan's warnings are read too")

	root, _ = stubFlowRoot(t, map[string]stubScript{"check_plan.py": {out: "OK: docs/p.md\n"}})
	warns, err = scriptTools{root: root}.Lint("docs/p.md")
	require.NoError(t, err)
	assert.Empty(t, warns)
}

// The selection is plan_review.py's lines on exit 0, its stderr as the
// failure on exit 1, and an error for anything else.
func TestScriptTools_SelectGivesItsLinesOrItsStderr(t *testing.T) {
	root, calls := stubFlowRoot(t, map[string]stubScript{"plan_review.py": {out: "Story 1: review (no risk file)\n1 of 1 stories to review: 1\n"}})
	out, fails, err := scriptTools{root: root}.Select("docs/p.md")
	require.NoError(t, err)
	assert.Equal(t, "Story 1: review (no risk file)\n1 of 1 stories to review: 1\n", out)
	assert.Empty(t, fails)
	assert.Equal(t, []string{"plan_review.py --select docs/p.md"}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"plan_review.py": {errOut: "plan_review.py: docs/p.md: Story 2 is mechanical but its drafter lists Task 2.1\n", code: 1}})
	out, fails, err = scriptTools{root: root}.Select("docs/p.md")
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Equal(t, "plan_review.py: docs/p.md: Story 2 is mechanical but its drafter lists Task 2.1", fails)

	root, _ = stubFlowRoot(t, map[string]stubScript{"plan_review.py": {code: 1}})
	_, fails, err = scriptTools{root: root}.Select("docs/p.md")
	require.NoError(t, err)
	assert.Equal(t, "plan_review.py exited 1 and said nothing", fails)

	root, _ = stubFlowRoot(t, map[string]stubScript{"plan_review.py": {errOut: "usage", code: 2}})
	_, _, err = scriptTools{root: root}.Select("docs/p.md")
	assert.ErrorContains(t, err, "plan_review.py exited 2: usage")
}

func TestScriptTools_CostsDraftIsTheDraftsJSON(t *testing.T) {
	root, calls := stubFlowRoot(t, map[string]stubScript{"agent_costs.py": {out: `{"total": {"usd": 1.5}}`}})
	raw, err := scriptTools{root: root}.CostsDraft("p-draft")
	require.NoError(t, err)
	assert.JSONEq(t, `{"total": {"usd": 1.5}}`, string(raw))
	assert.Equal(t, []string{"agent_costs.py draft p-draft --json"}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"agent_costs.py": {errOut: "no draft", code: 1}})
	_, err = scriptTools{root: root}.CostsDraft("p-draft")
	assert.ErrorContains(t, err, "agent_costs.py exited 1: no draft")
}

// trace is the stderr of a script Python stopped with an uncaught exception.
const trace = "Traceback (most recent call last):\n  File \"x.py\", line 1\n    f()\nValueError: bad byte\n"

// pthNoise is what Python prints for a broken .pth file: it carries on, and
// the traceback it quotes is indented.
const pthNoise = "Error processing line 1 of a.pth:\n\n  Traceback (most recent call last):\n    x\n  ImportError: y\n"

func TestCrashLine(t *testing.T) {
	chained := trace + "\nDuring handling of the above exception, another exception occurred:\n\n" +
		"Traceback (most recent call last):\n  File \"y.py\", line 2\n    g()\nKeyError: 'k'\n"
	for _, c := range []struct {
		name, stderr, line string
		crashed            bool
	}{
		{"a traceback", trace, "ValueError: bad byte", true},
		{"two chained tracebacks", chained, "KeyError: 'k'", true},
		{"a fatal error", "Fatal Python error: init_fs_encoding: failed\n", "Fatal Python error: init_fs_encoding: failed", true},
		{"a traceback's first line alone", "Traceback (most recent call last):\n", "Traceback (most recent call last):", true},
		{"a broken .pth file", pthNoise, "", false},
		{"an indented first line", "  Traceback (most recent call last):\n    x\n  ImportError: y\n", "", false},
		{"a script's own message", "flowconf: the profile can't be read\n", "", false},
		{"nothing", "", "", false},
	} {
		line, crashed := crashLine(c.stderr)
		assert.Equal(t, c.line, line, c.name)
		assert.Equal(t, c.crashed, crashed, c.name)
	}
}

func TestScriptTools_ACrashIsAnErrorNamingTheException(t *testing.T) {
	for _, c := range []struct {
		method, script string
		call           func(s scriptTools) error
	}{
		{"CheckPlan", "check_plan.py", func(s scriptTools) error { _, _, err := s.CheckPlan("p.md"); return err }},
		{"Premises", "plan_premises.py", func(s scriptTools) error { _, err := s.Premises("p.md", "HEAD"); return err }},
		{"Conformance", "plan_conformance.py", func(s scriptTools) error { _, err := s.Conformance("p.md", "1", "b", "h"); return err }},
		{"Skeleton", "check_plan.py", func(s scriptTools) error { _, _, err := s.Skeleton("p.md"); return err }},
		{"Join", "plan_join.py", func(s scriptTools) error { _, err := s.Join("p.md", "/d"); return err }},
		{"Lint", "check_plan.py", func(s scriptTools) error { _, err := s.Lint("p.md"); return err }},
		{"Doctor", "flowconf.py", func(s scriptTools) error { _, _, err := s.Doctor(); return err }},
		{"DocsCheck", "flowconf.py", func(s scriptTools) error { _, err := s.DocsCheck("b", "h"); return err }},
		{"Select", "plan_review.py", func(s scriptTools) error { _, _, err := s.Select("p.md"); return err }},
	} {
		root, _ := stubFlowRoot(t, map[string]stubScript{c.script: {errOut: trace, code: 1}})
		assert.ErrorContains(t, c.call(scriptTools{root: root}), "ValueError: bad byte", c.method)
	}
}

func TestScriptTools_ACrashAfterOutputIsAnError(t *testing.T) {
	root, _ := stubFlowRoot(t, map[string]stubScript{"plan_premises.py": {out: "Story 1: x is already defined\n", errOut: trace, code: 1}})
	flags, err := scriptTools{root: root}.Premises("p.md", "HEAD")
	assert.ErrorContains(t, err, "ValueError: bad byte")
	assert.Empty(t, flags)
}

func TestScriptTools_AnExitOneWithBlankOutputIsAnError(t *testing.T) {
	root, _ := stubFlowRoot(t, map[string]stubScript{"plan_premises.py": {out: "\n", code: 1}})
	_, err := scriptTools{root: root}.Premises("p.md", "HEAD")
	assert.ErrorContains(t, err, "plan_premises.py exited 1 and printed nothing")
}

func TestScriptTools_ANoteBesideOutputIsHarmless(t *testing.T) {
	root, _ := stubFlowRoot(t, map[string]stubScript{"plan_premises.py": {out: "Story 1: x is already defined\n", errOut: "plan_premises: the profile can't be read\n", code: 1}})
	flags, err := scriptTools{root: root}.Premises("p.md", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, "Story 1: x is already defined\n", flags)
}

func TestScriptTools_DoctorsExitOneNeedsAFailLine(t *testing.T) {
	root, _ := stubFlowRoot(t, map[string]stubScript{"flowconf.py": {out: "OK profile\n", errOut: "why it stopped\n", code: 1}})
	_, _, err := scriptTools{root: root}.Doctor()
	assert.ErrorContains(t, err, "flowconf.py doctor exited 1 and listed no FAIL: why it stopped")

	root, _ = stubFlowRoot(t, map[string]stubScript{"flowconf.py": {out: "OK profile\nFAIL roster: x\n", code: 1}})
	out, ok, err := scriptTools{root: root}.Doctor()
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "OK profile\nFAIL roster: x\n", out)
}

func TestScriptConf_AVacuousCheckThatCrashesIsAnError(t *testing.T) {
	for _, c := range []struct{ name, stderr, want string }{
		{"a crash", trace, "ValueError: bad byte"},
		{"its own error", "a note\nflowconf: bad pattern\n", "flowconf: bad pattern"},
	} {
		root, _ := stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: c.stderr, code: 1}})
		_, vacuous, err := scriptConf{root: root}.Vacuous("log")
		assert.False(t, vacuous, c.name)
		if assert.ErrorContains(t, err, c.want, c.name) {
			assert.NotContains(t, err.Error(), "\n", c.name)
			assert.NotContains(t, err.Error(), "a note", c.name)
		}
	}
	for _, c := range []struct{ name, stderr string }{
		{"a silent exit 1", ""},
		{"a broken .pth file", pthNoise},
		{"indented noise first", "  Traceback (most recent call last):\n    x\n  ImportError: y\n"},
	} {
		root, _ := stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: c.stderr, code: 1}})
		_, vacuous, err := scriptConf{root: root}.Vacuous("log")
		assert.NoError(t, err, c.name)
		assert.False(t, vacuous, c.name)
	}
	// Only exit 1 is "not vacuous": any other code is an error, whatever it says.
	root, _ := stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: "a note\nusage\n", code: 2}})
	_, _, err := scriptConf{root: root}.Vacuous("log")
	assert.ErrorContains(t, err, "loom flow conf vacuous exited 2: usage")
}

// The sentences for flow tools that aren't this build's.
const (
	sessionAdvice  = "; this session's flow tools are another build's: relaunch it (pause, then resume)"
	pipelineAdvice = "; this pipeline's flow tools are another build's: cancel it and submit the plan again"
)

// olderRoots is a session's flow root and a pipeline's copy, each with the
// advice its failures get. Both hold real tools with one script changed, so
// neither is this build's.
func olderRoots(t *testing.T) map[string]string {
	t.Helper()
	needPython(t)
	tmp := t.TempDir()
	roots := map[string]string{
		filepath.Join(tmp, "flow"):            sessionAdvice,
		filepath.Join(tmp, "loom-flow", "p1"): pipelineAdvice,
	}
	for root := range roots {
		require.NoError(t, flow.WriteTools(root))
		stderrScript(t, root, "langs.py", "")
	}
	return roots
}

// stderrScript makes root's lib/<script> one that writes stderr and exits 1.
func stderrScript(t *testing.T, root, script, stderr string) {
	t.Helper()
	body := "import sys\nsys.stderr.write(" + strconv.Quote(stderr) + ")\nsys.exit(1)\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "lib", script), []byte(body), 0o600))
}

// A daemon's card shows the first line of a failed command's stderr, and a
// lost engine's card the last line of its log: both say why and what to do.
func TestScriptFailure_ItsFirstLineSaysWhyAndWhatToDo(t *testing.T) {
	long := "Traceback (most recent call last):\n" + strings.Repeat("  File \"x.py\", line 1\n    f()\n", 100) + "ValueError: bad byte\n"
	require.Greater(t, len(long), maxRefusal)
	for root, advice := range olderRoots(t) {
		for name, stderr := range map[string]string{"short": trace, "over the cap": long} {
			stderrScript(t, root, "plan_premises.py", stderr)
			_, err := scriptTools{root: root}.Premises("p.md", "HEAD")
			require.Error(t, err, name)
			lines := strings.Split(err.Error(), "\n")
			assert.Equal(t, "plan_premises.py exited 1 and printed nothing: ValueError: bad byte"+advice, lines[0], name)
			assert.Contains(t, lines, "    f()", "%s: the traceback follows", name)
			assert.Equal(t, "ValueError: bad byte"+advice, lines[len(lines)-1], name)
			assert.Less(t, len(err.Error()), maxRefusal+600, "%s: the end is capped", name)
		}
	}
}

// Without more on stderr than the reason, the error is one line; a reason too
// long for it is cut there and whole below.
func TestScriptFailure_OnlyMoreStderrMakesMoreLines(t *testing.T) {
	root, _ := stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: "\nflowconf: no profile\n\n", code: 1}})
	_, err := scriptTools{root: root}.Show()
	assert.EqualError(t, err, "flowconf.py exited 1: flowconf: no profile")

	root, _ = stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: "a note\nflowconf: no profile\n", code: 1}})
	_, err = scriptTools{root: root}.Show()
	assert.EqualError(t, err, "flowconf.py exited 1: flowconf: no profile\na note\nflowconf: no profile")

	long := "flowconf: " + strings.Repeat("é", 400)
	root, _ = stubFlowRoot(t, map[string]stubScript{"flowconf.py": {errOut: long, code: 1}})
	_, err = scriptTools{root: root}.Show()
	require.Error(t, err)
	first, rest, _ := strings.Cut(err.Error(), "\n")
	assert.Equal(t, "flowconf.py exited 1: "+string([]rune(long)[:300])+"…", first)
	assert.Equal(t, long, rest)

	// A gate table's row takes the vacuous check's error, so it stays one line.
	_, _, err = scriptConf{root: root}.Vacuous("log")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "\n")
}

// An older copy is to blame for a crash, for silence and for arguments or a
// script it doesn't know, not for what a script refuses in its own words.
func TestScriptFailure_AdvisesOnlyWhenTheCopyCanBeAtFault(t *testing.T) {
	const badTOML = "flowconf: /r/.claude/flow.toml: not valid TOML: Expected '=' after a key (at line 1, column 5)"
	for root, advice := range olderRoots(t) {
		_, _, err := scriptTools{root: root}.run("plan_join.py", []int{0, 1}, "--no-such-flag", "p.md")
		require.Error(t, err)
		first, _, _ := strings.Cut(err.Error(), "\n")
		assert.Equal(t, "plan_join.py exited 2: plan_join.py: error: unrecognized arguments: --no-such-flag"+advice, first)

		require.NoError(t, os.Remove(filepath.Join(root, "lib", "plan_review.py")))
		_, _, err = scriptTools{root: root}.Select("p.md")
		require.ErrorContains(t, err, "can't open file")
		assert.True(t, strings.HasSuffix(err.Error(), advice), err.Error())

		// The other scripts import flowconf.py, so it is the last to be replaced.
		stderrScript(t, root, "flowconf.py", badTOML+"\n")
		_, err = scriptConf{root: root}.Gates("--final")
		assert.EqualError(t, err, "loom flow conf gates exited 1: "+badTOML)
		_, _, err = scriptConf{root: root}.Vacuous("log")
		assert.EqualError(t, err, "loom flow conf vacuous exited 1: "+badTOML)

		stderrScript(t, root, "flowconf.py", "")
		_, err = scriptTools{root: root}.Show()
		assert.EqualError(t, err, "flowconf.py exited 1"+advice, "silence")

		stderrScript(t, root, "flowconf.py", trace)
		_, _, err = scriptConf{root: root}.Vacuous("log")
		assert.EqualError(t, err, "loom flow conf vacuous exited 1: ValueError: bad byte"+advice)
	}
}

// This build's own tools get no advice, whatever went wrong.
func TestScriptFailure_AdvisesNothingForThisBuildsTools(t *testing.T) {
	needPython(t)
	root := filepath.Join(t.TempDir(), "flow")
	require.NoError(t, flow.WriteTools(root))
	_, _, err := scriptTools{root: root}.run("plan_join.py", []int{0, 1}, "--no-such-flag", "p.md")
	require.ErrorContains(t, err, "plan_join.py exited 2")
	assert.NotContains(t, err.Error(), "another build's")
}
