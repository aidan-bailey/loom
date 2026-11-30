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

// The packet is written for the base commit and the drafts directory, with
// --changed when asked; plan_packet.py's FAIL lines are an error.
func TestScriptTools_PacketPassesItsFlags(t *testing.T) {
	root, calls := stubFlowRoot(t, map[string]stubScript{"plan_packet.py": {out: "wrote /d/packets/seams.md: 40 lines\n"}})
	tools := scriptTools{root: root}
	out, err := tools.Packet("docs/p.md", "/d", "abc123", false)
	require.NoError(t, err)
	assert.Equal(t, "wrote /d/packets/seams.md: 40 lines\n", out)
	_, err = tools.Packet("docs/p.md", "/d", "abc123", true)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"plan_packet.py docs/p.md --seams --rev abc123 --drafts /d",
		"plan_packet.py docs/p.md --seams --rev abc123 --drafts /d --changed",
	}, calls())

	root, _ = stubFlowRoot(t, map[string]stubScript{"plan_packet.py": {out: "FAIL [packet] docs/p.md: the plan isn't the join of its drafts; re-run loom flow join\n", code: 1}})
	_, err = scriptTools{root: root}.Packet("docs/p.md", "/d", "abc123", false)
	assert.ErrorContains(t, err, "the plan isn't the join of its drafts")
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
