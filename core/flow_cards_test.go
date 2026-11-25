package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A parked run's question is the owner's card in its session's flows: its
// words and its paths, and the answer's form from flowrun.AnswerForm.
func TestFlowCards_AParkedRunsQuestionIsTheOwnersCard(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    flowrun.Question
		want FlowCard
	}{
		{"a decision the manager handed over",
			flowrun.Question{Key: "needs-context:r-s2-dev1", Kind: flowrun.KindNeedsContext, Story: "2", Text: "NEEDS_CONTEXT", Ask: "Which port?", Reading: "the spec names none", Recommend: "4300", Paths: []string{"a.go"}},
			FlowCard{Run: "r", Key: "needs-context:r-s2-dev1", Kind: "needs-context", Story: "2", Text: "NEEDS_CONTEXT", Ask: "Which port?", Reading: "the spec names none", Recommend: "4300", Paths: []string{"a.go"}, FreeText: true}},
		{"a gate failure",
			flowrun.Question{Key: "gate-failure:r-s1-gates1", Kind: flowrun.KindGateFailure, Text: "go test failed"},
			FlowCard{Run: "r", Key: "gate-failure:r-s1-gates1", Kind: "gate-failure", Text: "go test failed", Words: []string{"retry", "accept", "stop"}, FreeText: true}},
		{"a tree the owner must look at",
			flowrun.Question{Key: "tree-moved:r-s1", Kind: flowrun.KindTreeMoved, Text: "files changed", Paths: []string{"x.go", "y.go"}},
			FlowCard{Run: "r", Key: "tree-moved:r-s1", Kind: "tree-moved", Text: "files changed", Paths: []string{"x.go", "y.go"}, Words: []string{"continue", "stop"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlowFixture(t)
			q := tc.q
			f.sums = []flowview.Summary{{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q}}
			f.m.wantFlowLook(f.inst)
			f.pump(t)

			v := f.m.viewOf(f.inst)
			require.Len(t, v.Flows, 1)
			require.NotNil(t, v.Flows[0].Card)
			assert.Equal(t, tc.want, *v.Flows[0].Card)
			assert.True(t, v.NeedsYou(), "the card counts as needing the owner")

			if len(q.Paths) > 0 {
				q.Paths[0] = "changed"
				assert.Equal(t, tc.want.Paths, v.Flows[0].Card.Paths, "the card holds a copy of the question's paths")
			}
		})
	}
}

// A run that is not parked has no card, and its session no claim on the owner.
func TestFlowCards_ARunWithNoOpenQuestionHasNoCard(t *testing.T) {
	f := newFlowFixture(t)
	f.job(7, sched.KindRun, 0, sched.Running) // the engine runs
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	v := f.m.viewOf(f.inst)
	require.Len(t, v.Flows, 1)
	assert.Nil(t, v.Flows[0].Card)
	assert.False(t, v.NeedsYou())
}

// actCall is one run of a flow command, as runFlowAct saw it.
type actCall struct {
	dir   string
	env   []string
	stdin string
	args  []string
}

// actFixture is a flow fixture whose run is parked on a question, with
// runFlowAct swapped to record each call and answer with err, and the model's
// clock (flowNow) held at now. A hooked one has a launch id (L1) and a
// withRoot one the flow files a launch writes, as a launch's env names them.
type actFixture struct {
	*flowFixture
	now   time.Time
	root  string
	calls []actCall
	err   error
}

func newActFixture(t *testing.T, hooked, withRoot bool) *actFixture {
	t.Helper()
	f := &actFixture{flowFixture: newFlowFixture(t), now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}
	swap(t, &flowNow, func() time.Time { return f.now })
	q := &flowrun.Question{Key: "needs-context:r-s1-dev1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "NEEDS_CONTEXT"}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: q}}
	if hooked {
		adoptLaunch(t, f.m, f.inst, "L1", time.Now())
	}
	if withRoot {
		f.root = filepath.Join(t.TempDir(), "flow")
		require.NoError(t, flow.Write(f.root))
		f.inst.SetFlowEnvForTest([]string{flow.EnvRoot + "=" + f.root})
	}
	swap(t, &runFlowAct, func(dir string, env []string, stdin string, args ...string) error {
		f.calls = append(f.calls, actCall{dir: dir, env: env, stdin: stdin, args: args})
		return f.err
	})
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	return f
}

// runSummary is the summary of run r with the given status on engine job
// engine, its state file last written ago before f's clock.
func (f *actFixture) runSummary(status string, engine int64, ago time.Duration) flowview.Summary {
	return flowview.Summary{Plan: "docs/p.md", Stage: flowview.StageRun, Status: status, Run: "r", Engine: engine, Total: 2, RunWritten: f.now.Add(-ago)}
}

// lostRun is a running run, written an hour ago, whose engine, job 7, is the
// one a test gives the queue (or leaves out of it).
func (f *actFixture) lostRun() []flowview.Summary {
	return []flowview.Summary{f.runSummary(flowrun.Running, 7, time.Hour)}
}

// useAccount gives f's session a registered account and returns the
// CLAUDE_CONFIG_DIR entry a command run for it must carry, which the daemon's
// own environment does not hold.
func (f *actFixture) useAccount(t *testing.T) string {
	t.Helper()
	withAccounts(t, f.m, "work")
	f.inst.SetAccount("work")
	env, err := f.m.accountEnv("work")
	require.NoError(t, err)
	dir := envValue(env, "CLAUDE_CONFIG_DIR")
	require.NotEmpty(t, dir, "the account's env names its config dir")
	require.NotEqual(t, os.Getenv("CLAUDE_CONFIG_DIR"), dir, "the entry tells the account's apart from the daemon's own")
	return "CLAUDE_CONFIG_DIR=" + dir
}

// AnswerFlow runs `loom flow run answer` where the session's worktree is and
// as the session would: its launch owns the jobs the engine submits, its
// flow files are the engine's, and the answer goes on stdin. The Reply comes
// when the command ends, and a fresh look follows.
func TestAnswerFlow_RunsItsCommandWhereAndAsTheSessionWould(t *testing.T) {
	f := newActFixture(t, true, true)
	account := f.useAccount(t)
	before := f.looks

	f.m.AnswerFlow(f.id, "r", "needs-context:r-s1-dev1", "Port 4300.", 5)
	assert.Empty(t, f.calls, "the command runs on a job, not on the loop")
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "answer", "r", "--from", "owner", "--key=needs-context:r-s1-dev1"}, c.args)
	assert.Equal(t, "Port 4300.", c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1", "the jobs the engine submits belong to the session")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root, "the engine finds the launch's flow files")
	assert.Contains(t, c.env, account, "the engine and its agents bill the session's account, not the daemon's default")
	assert.NoError(t, replyFor(t, events, 5).Err)
	assert.Equal(t, before+1, f.looks, "a fresh look follows")
}

// A session the daemon restarted under has no flow env of its own: the engine
// it answers for is found through the flow files its launch wrote, which its
// first hook scan (adoptLaunch) names. Built through the production path, not
// SetFlowEnvForTest, which no restore ever calls.
func TestAnswerFlow_ARestoredSessionAnswersThroughItsFlowFilesOnDisk(t *testing.T) {
	f := newActFixture(t, true, false)
	root := filepath.Join(session.SubagentHooksDir(f.inst.ConfigDir, f.inst.Title), "flow")
	require.NoError(t, flow.Write(root))

	f.m.AnswerFlow(f.id, "r", "needs-context:r-s1-dev1", "Port 4300.", 8)
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	assert.Contains(t, f.calls[0].env, "LOOM_FLOW_ROOT="+root)
	assert.Contains(t, f.calls[0].env, "LOOM_LAUNCH=L1")
	assert.NoError(t, replyFor(t, events, 8).Err)
}

// A command that fails answers with its first stderr line, which is no
// refusal of the model's: the command ran. A look follows all the same, since
// a command that failed late may have changed the run.
func TestAnswerFlow_ACommandThatFailsRepliesWithItsFirstStderrLine(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run answer: r's open question is needs-context:r-s1-dev1, not other; nothing was answered")
	before := f.looks

	f.m.AnswerFlow(f.id, "r", "other", "x", 6)
	events := f.pump(t)

	r := replyFor(t, events, 6)
	assert.EqualError(t, r.Err, f.err.Error())
	assert.NotErrorIs(t, r.Err, ErrRefused)
	assert.Len(t, f.calls, 1)
	assert.Equal(t, before+1, f.looks)
}

// The key reaches the command as one word, so a key that looks like a flag is
// a value, never an option.
func TestAnswerFlow_TheKeyGoesAsOneWord(t *testing.T) {
	f := newActFixture(t, true, true)

	f.m.AnswerFlow(f.id, "r", "--from", "x", 7)
	f.pump(t)

	require.Len(t, f.calls, 1)
	require.Len(t, f.calls[0].args, 6)
	assert.Equal(t, "--key=--from", f.calls[0].args[5])
}

// Whatever the session cannot act for is refused before any command runs: the
// reply is a refusal naming the operation, the session and why, and nothing ran.
func TestFlowCommands_RefuseBeforeAnyCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T) (*actFixture, string)
	}{
		{"a run the session's flows do not hold", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.AnswerFlow(f.id, "other", "k", "a", 1)
			return f, `answer a flow of owner: "other" is not a run of the session's flows`
		}},
		{"an empty run", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.AnswerFlow(f.id, "", "k", "a", 1)
			return f, `answer a flow of owner: "" is not a run of the session's flows`
		}},
		{"a run named like a flag", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.AnswerFlow(f.id, "--help", "k", "a", 1)
			return f, `answer a flow of owner: "--help" is not a run of the session's flows`
		}},
		{"a session with no launch id", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, false, true)
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, "answer a flow of owner: the session has no launch id, so the run's jobs would have no owner"
		}},
		{"a launch with no flow files", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, false)
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, "answer a flow of owner: the session's launch has no flow files"
		}},
		{"flow files that are gone", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			require.NoError(t, os.Remove(filepath.Join(f.root, flow.RosterFile)))
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, "answer a flow of owner: the session's flow files are gone (" + f.root + " is no flow root); relaunching its agent writes them again"
		}},
		{"an account the registry lacks", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.inst.SetAccount("gone")
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, `answer a flow of owner: the session's account: account "gone" isn't registered`
		}},
		{"a resume of a run whose engine is not lost", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.m.ResumeFlow(f.id, "r", 1)
			return f, `resume a flow of owner: the engine of "r" is not lost (its run isn't running, or its engine job hasn't ended)`
		}},
		{"a resume with no launch id", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, false, true)
			f.sums = f.lostRun() // job 7 is not in the queue: lost, and the session's launch is not adopted yet
			f.m.wantFlowLook(f.inst)
			f.pump(t)
			f.m.ResumeFlow(f.id, "r", 1)
			return f, "resume a flow of owner: the session has no launch id, so the run's jobs would have no owner"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, want := tc.run(t)
			events := f.pump(t)

			r := replyFor(t, events, 1)
			assert.EqualError(t, r.Err, want)
			assert.ErrorIs(t, r.Err, ErrRefused)
			assert.Empty(t, f.calls, "a refusal runs nothing")
		})
	}
}

// ResumeFlow resumes the engine the owner's card names: the plain command,
// which `--auto` (the daemon's own, once) is not.
func TestResumeFlow_RunsTheCommandForALostEngine(t *testing.T) {
	f := newActFixture(t, true, true)
	account := f.useAccount(t)
	f.m.ResumeFlow(f.id, "r", 2)
	assert.ErrorIs(t, replyFor(t, f.pump(t), 2).Err, ErrRefused, "the run is parked: its engine is not lost")

	f.job(7, sched.KindRun, 0, sched.Failed)
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t) // the lost engine is the daemon's to try first
	f.calls = nil

	f.m.ResumeFlow(f.id, "r", 3)
	f.sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)} // what the command queued
	f.job(9, sched.KindRun, 0, sched.Running)
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "resume", "r"}, c.args)
	assert.Empty(t, c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root)
	assert.Contains(t, c.env, account)
	assert.NoError(t, replyFor(t, events, 3).Err)
}
