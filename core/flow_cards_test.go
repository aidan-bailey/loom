package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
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
			want := tc.want
			want.Meanings = meaningsFor(want.Kind, want.Words, false)
			assert.Equal(t, want, *v.Flows[0].Card)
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

// A parked draft's question is the owner's card as a run's is: the draft's id
// in Run, the question's words, and the answer's form from the kind's table.
func TestFlowCards_ADraftsQuestionIsTheOwnersCard(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "The contract names no port.", Ask: "Which port?", Paths: []string{"findings/skeleton.md"}}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: q.Kind, OpenQuestion: &q}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	v := f.m.viewOf(f.inst)
	require.Len(t, v.Flows, 1)
	require.NotNil(t, v.Flows[0].Card)
	words, text := flowrun.AnswerForm(flowcore.KindSettle)
	assert.Equal(t, FlowCard{
		Run: "p-draft", Key: "settle:1", Kind: "settle", Text: "The contract names no port.", Ask: "Which port?",
		Paths: []string{"findings/skeleton.md"}, Words: words, FreeText: text, Meanings: meaningsFor(flowcore.KindSettle, words, true),
	}, *v.Flows[0].Card)
	assert.NotEmpty(t, words, "the owner's way to answer a settlement is a button")
	assert.True(t, v.NeedsYou(), "the card counts as needing the owner")
}

// A draft's design-finding and needs-context cards offer continue and stop and
// no accept, as `loom flow draft answer` takes; a run's design-finding card
// keeps accept.
func TestFlowCards_ADraftsCardOffersTheDraftsWordsAndARunsItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  string
		draft bool
		words []string
	}{
		{"a draft's design-finding", flowcore.KindDesignFinding, true, []string{"continue", "stop"}},
		{"a draft's needs-context", flowcore.KindNeedsContext, true, []string{"continue", "stop"}},
		{"a draft's premise-design", flowcore.KindPremiseDesign, true, []string{"continue", "stop"}},
		{"a run's design-finding", flowcore.KindDesignFinding, false, []string{"accept", "stop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlowFixture(t)
			q := flowrun.Question{Key: tc.kind + ":1", Kind: tc.kind, Text: "Question."}
			sum := flowview.Summary{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q}
			if tc.draft {
				sum.Kind = flowview.KindDraft
			}
			f.sums = []flowview.Summary{sum}
			f.m.wantFlowLook(f.inst)
			f.pump(t)
			v := f.m.viewOf(f.inst)
			require.Len(t, v.Flows, 1)
			require.NotNil(t, v.Flows[0].Card)
			assert.Equal(t, tc.words, v.Flows[0].Card.Words)
			assert.True(t, v.Flows[0].Card.FreeText)
		})
	}
}

// A draft question's last round (`Question.Last`, which the draft engine sets
// on its fifth round) takes only stop or continue, whatever its kind: the card
// offers exactly those two words and no free text, because `loom flow draft
// answer` refuses every other answer on it. The same kinds without the flag
// keep their own form.
func TestFlowCards_ALastRoundQuestionOffersOnlyStopAndContinue(t *testing.T) {
	for _, kind := range []string{flowcore.KindSettle, flowcore.KindNeedsContext, flowcore.KindDesignFinding, flowcore.KindForm} {
		for _, last := range []bool{false, true} {
			name := kind
			if last {
				name += " last"
			}
			t.Run(name, func(t *testing.T) {
				f := newFlowFixture(t)
				q := flowrun.Question{Key: kind + ":5", Kind: kind, Text: "Question.", Last: last}
				f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: q.Kind, OpenQuestion: &q}}
				f.m.wantFlowLook(f.inst)
				f.pump(t)

				v := f.m.viewOf(f.inst)
				require.Len(t, v.Flows, 1)
				require.NotNil(t, v.Flows[0].Card)
				card := *v.Flows[0].Card
				if last {
					assert.Equal(t, []string{flowrun.WordStop, flowrun.WordContinue}, card.Words)
					assert.False(t, card.FreeText, "a last round takes no free text")
					return
				}
				words, text := flowcore.DraftAnswerForm(kind)
				assert.Equal(t, words, card.Words, "without the flag the draft's own words")
				assert.Equal(t, text, card.FreeText, "without the flag the kind's own free text")
			})
		}
	}
}

// meaningsFor is a card's Meanings for words of kind: each word's
// flowcore.WordMeaning, nil for none.
func meaningsFor(kind string, words []string, draft bool) map[string]string {
	var m map[string]string
	for _, w := range words {
		if line := flowcore.WordMeaning(kind, w, draft); line != "" {
			if m == nil {
				m = map[string]string{}
			}
			m[w] = line
		}
	}
	return m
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
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: q}}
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
	return flowview.Summary{Plan: "docs/p.md", Kind: flowview.KindRun, Stage: flowview.StageRun, Status: status, Run: "r", Engine: engine, Total: 2, RunWritten: f.now.Add(-ago)}
}

// draftSummary is the summary of draft p-draft with the given status on engine
// job engine, its state file last written ago before f's clock.
func (f *actFixture) draftSummary(status string, engine int64, ago time.Duration) flowview.Summary {
	return flowview.Summary{Plan: "docs/p.md", Kind: flowview.KindDraft, Stage: flowview.StageDraft, Status: status, Run: "p-draft", Engine: engine, Total: 2, RunWritten: f.now.Add(-ago)}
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

// A draft's question is answered through `loom flow draft answer`, the
// subcommand of the summary's kind, with the same key, stdin and environment.
func TestAnswerFlow_ADraftsQuestionIsAnsweredThroughLoomFlowDraft(t *testing.T) {
	f := newActFixture(t, true, true)
	q := &flowrun.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "The contract names no port."}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: q.Kind, OpenQuestion: q}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	f.calls = nil

	f.m.AnswerFlow(f.id, "p-draft", "settle:1", "Port 4300.", 5)
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, []string{"draft", "answer", "p-draft", "--from", "owner", "--key=settle:1"}, c.args)
	assert.Equal(t, "Port 4300.", c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root)
	assert.NoError(t, replyFor(t, events, 5).Err)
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

// An answer past what the command takes is refused before it runs, whoever
// sent it; one at the limit goes through.
func TestAnswerFlow_AnAnswerPastTheCommandsLimitIsRefused(t *testing.T) {
	f := newActFixture(t, true, true)
	f.m.AnswerFlow(f.id, "r", "k", strings.Repeat("x", flowAnswerMax+1), 1)
	assert.Empty(t, f.calls)
	err := replyFor(t, f.pump(t), 1).Err
	require.ErrorIs(t, err, ErrRefused)
	assert.EqualError(t, err, "answer a flow of owner: the answer is longer than 48 KiB")

	f.m.AnswerFlow(f.id, "r", "k", strings.Repeat("x", flowAnswerMax), 2)
	f.pump(t)
	assert.Len(t, f.calls, 1)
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
		{"a flow whose summary names no engine kind", func(t *testing.T) (*actFixture, string) {
			f := newActFixture(t, true, true)
			f.sums = []flowview.Summary{{Plan: "docs/p.md", Status: flowrun.Parked, Run: "r"}}
			f.m.wantFlowLook(f.inst)
			f.pump(t)
			f.m.AnswerFlow(f.id, "r", "k", "a", 1)
			return f, `answer a flow of owner: "r" names no engine kind in the session's flows, so no command can be built for it`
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

// A lost draft engine is queued again through `loom flow draft resume`, the
// owner's way after the daemon's own try.
func TestResumeFlow_ADraftsLostEngineIsResumedThroughLoomFlowDraft(t *testing.T) {
	f := newActFixture(t, true, true)
	f.job(7, sched.KindRun, 0, sched.Failed)
	f.sums = []flowview.Summary{f.draftSummary(flowrun.Running, 7, time.Hour)}
	f.m.wantFlowLook(f.inst)
	f.pump(t) // the lost engine is the daemon's to try first
	f.calls = nil

	f.m.ResumeFlow(f.id, "p-draft", 3)
	f.sums = []flowview.Summary{f.draftSummary(flowrun.Running, 9, time.Minute)} // what the command queued
	f.job(9, sched.KindRun, 0, sched.Running)
	events := f.pump(t)

	require.Len(t, f.calls, 1)
	assert.Equal(t, []string{"draft", "resume", "p-draft"}, f.calls[0].args)
	assert.Empty(t, f.calls[0].stdin)
	assert.NoError(t, replyFor(t, events, 3).Err)
}

// lostEngine makes f's run a running one whose engine, job 7, ended as state
// with the reasons given and a log of its own, and returns that log's path.
func (f *actFixture) lostEngine(t *testing.T, state sched.State, failure, cancel string) string {
	t.Helper()
	f.job(7, sched.KindRun, 0, state)
	rec := &f.m.queue.store.Jobs[f.m.queue.index(7)]
	rec.Failure, rec.CancelReason = failure, cancel
	dir := f.m.queue.jobDir(7)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, sched.LogFile)
	require.NoError(t, os.WriteFile(path, []byte("starting\nloom flow run: the engine stopped: boom\n\n"), 0o600))
	f.sums = f.lostRun()
	return path
}

// A look that finds a running run whose engine job is gone runs the
// daemon's own resume, once: exit 0 shows nothing and asks for a fresh look.
func TestFlowAuto_ALostEngineIsResumedOnceByTheDaemon(t *testing.T) {
	f := newActFixture(t, true, true)
	account := f.useAccount(t)
	f.sums = f.lostRun() // job 7 is not in the queue
	before := f.looks

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 1)
	c := f.calls[0]
	assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
	assert.Equal(t, []string{"run", "resume", "r", "--auto"}, c.args)
	assert.Empty(t, c.stdin)
	assert.Contains(t, c.env, "LOOM_LAUNCH=L1")
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root)
	assert.Contains(t, c.env, account, "the engine the command queues bills the session's account")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card, "exit 0 shows nothing")
	assert.Equal(t, before+2, f.looks, "this look, and the fresh one the command's exit asks for")

	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.Len(t, f.calls, 1, "once per engine job: the second look finds the same lost engine and runs nothing")
}

// The daemon's own resume of a lost draft engine is `loom flow draft resume
// --auto`, once per engine job, as a run's is.
func TestFlowAuto_ALostDraftEngineIsResumedOnceThroughLoomFlowDraft(t *testing.T) {
	f := newActFixture(t, true, true)
	f.sums = []flowview.Summary{f.draftSummary(flowrun.Running, 7, time.Hour)} // job 7 is not in the queue

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 1)
	assert.Equal(t, []string{"draft", "resume", "p-draft", "--auto"}, f.calls[0].args)
	assert.Equal(t, f.inst.GetWorktreePath(), f.calls[0].dir)

	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.Len(t, f.calls, 1, "once per engine job: the second look finds the same lost engine and runs nothing")
}

// A summary that names an engine but no kind has no subcommand to resume
// through: the daemon runs nothing for it and does not use up its one try, so
// the look that does name the kind still resumes the engine.
func TestFlowAuto_ASummaryWithNoKindIsNotResumedAndNotMarkedTried(t *testing.T) {
	f := newActFixture(t, true, true)
	noKind := f.draftSummary(flowrun.Running, 7, time.Hour) // job 7 is not in the queue
	noKind.Kind = ""
	f.sums = []flowview.Summary{noKind}

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls, "no kind, no command")
	assert.Empty(t, f.m.flows[f.id].resumed, "the daemon's one try is not used up")

	f.sums = []flowview.Summary{f.draftSummary(flowrun.Running, 7, time.Hour)}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 1, "the same engine, now with its kind, is resumed")
	assert.Equal(t, []string{"draft", "resume", "p-draft", "--auto"}, f.calls[0].args)
}

// The daemon's try is once per engine job id: the engine the first resume
// queued, lost in its turn, gets its own try.
func TestFlowAuto_EachEngineJobGetsItsOwnTry(t *testing.T) {
	f := newActFixture(t, true, true)
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	require.Len(t, f.calls, 1)

	f.sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 2)
	assert.Equal(t, []string{"run", "resume", "r", "--auto"}, f.calls[1].args)
}

func TestFlowAuto_AnEngineThatRunsIsLeftAlone(t *testing.T) {
	f := newActFixture(t, true, true)
	f.job(7, sched.KindRun, 0, sched.Running)
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls)
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
}

// A resume that fails, or is refused, gives the engine job the engine-lost
// card: the command's first stderr line, how the engine ended with its
// reason, and its log's last line, the log as the card's path.
func TestFlowAuto_AResumeThatFailsGivesTheEngineLostCard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   sched.State
		failure string
		cancel  string
		ended   string
	}{
		{"an engine whose shim vanished", sched.Lost, "the shim vanished without writing its result", "", "ended as lost (the shim vanished without writing its result)"},
		{"an engine cancelled with its session", sched.Cancelled, "", "because the session was paused", "ended as cancelled (because the session was paused)"},
		{"an engine that ended with no reason", sched.Done, "", "", "ended as done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActFixture(t, true, true)
			f.err = errors.New("loom flow run resume: the daemon already resumed r once")
			logPath := f.lostEngine(t, tc.state, tc.failure, tc.cancel)

			f.m.wantFlowLook(f.inst)
			f.pump(t)

			require.Len(t, f.calls, 1)
			v := f.m.viewOf(f.inst)
			require.NotNil(t, v.Flows[0].Card)
			want := FlowCard{Run: "r", Key: "engine:7", Kind: FlowCardEngineLost, Paths: []string{logPath}, Words: []string{"resume"},
				Meanings: map[string]string{"resume": engineResumeMeaning}}
			want.Text = "loom flow run resume: the daemon already resumed r once; the engine (job 7) " + tc.ended + "; its log ends: loom flow run: the engine stopped: boom"
			assert.Equal(t, want, *v.Flows[0].Card)
			assert.True(t, v.NeedsYou(), "a lost engine the daemon could not resume is the owner's")
		})
	}
}

// An engine the queue no longer holds has no reason and no log to name.
func TestFlowAuto_AnEngineGoneFromTheQueueHasNoLogToName(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the engine of r is job 7, which hasn't ended")
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Equal(t, "loom flow run resume: the engine of r is job 7, which hasn't ended; the engine (job 7) is no longer in the queue", card.Text)
	assert.Nil(t, card.Paths)
}

// A session the daemon can never act for (here: its launch wrote no flow
// files) runs no command, and its lost engine is the owner's all the same,
// with the reason.
func TestFlowAuto_ASessionTheDaemonCanNeverActForGetsTheCardToo(t *testing.T) {
	f := newActFixture(t, true, false)
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls, "nothing ran")
	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Equal(t, "the daemon did not resume the run: the session's launch has no flow files; the engine (job 7) is no longer in the queue", card.Text)
}

// A session the daemon can't act for yet (a restart left its launch
// unadopted) is left for the next look: no command, no card, and nothing
// marked, so the look after its first hook scan resumes the engine.
func TestFlowAuto_ASessionNotYetAdoptedIsLeftForTheNextLook(t *testing.T) {
	f := newActFixture(t, false, true)
	f.sums = f.lostRun()

	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Empty(t, f.calls, "nothing ran")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card, "no card for what the next look may do")
	assert.Empty(t, f.m.flows[f.id].resumed, "the daemon's one try is not used up")

	adoptLaunch(t, f.m, f.inst, "L1", time.Time{})
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	require.Len(t, f.calls, 1)
	assert.Equal(t, []string{"run", "resume", "r", "--auto"}, f.calls[0].args)
	assert.Contains(t, f.calls[0].env, "LOOM_LAUNCH=L1")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
}

// The daemon resumes only a run whose state was written within 24 hours: an
// older one, one whose time is unknown, and one whose engine job the queue has
// long dropped get the card at once and no command, and are not tried again.
func TestFlowAuto_OnlyARunWrittenWithin24HoursIsResumed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ago     time.Duration
		unknown bool
		resumed bool
	}{
		{"written a minute inside the bound", 24*time.Hour - time.Minute, false, true},
		{"written a minute outside the bound", 24*time.Hour + time.Minute, false, false},
		{"written a week ago", 7 * 24 * time.Hour, false, false},
		{"a state with no time", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActFixture(t, true, true)
			sum := f.runSummary(flowrun.Running, 7, tc.ago) // job 7 is not in the queue
			if tc.unknown {
				sum.RunWritten = time.Time{}
			}
			f.sums = []flowview.Summary{sum}

			f.m.wantFlowLook(f.inst)
			f.pump(t)
			f.m.wantFlowLook(f.inst)
			f.pump(t)

			card := f.m.viewOf(f.inst).Flows[0].Card
			if tc.resumed {
				require.Len(t, f.calls, 1, "a recent run's engine is resumed, once")
				assert.Nil(t, card, "exit 0 shows nothing")
				return
			}
			assert.Empty(t, f.calls, "an old run's engine is not resumed")
			require.NotNil(t, card)
			assert.Equal(t, FlowCardEngineLost, card.Kind)
			assert.Equal(t, "engine:7", card.Key)
			assert.Equal(t, "the daemon did not resume the run: its state was last written more than 24 hours ago; the engine (job 7) is no longer in the queue", card.Text)
			assert.True(t, f.m.viewOf(f.inst).NeedsYou())
		})
	}
}

// The card goes when a look shows the run with another engine job, and what
// the daemon remembers of the engine goes with it.
func TestFlowAuto_TheCardGoesWhenTheRunIsOnAnotherEngineJob(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the daemon already resumed r once")
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	require.NotNil(t, f.m.viewOf(f.inst).Flows[0].Card)

	f.sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)}
	f.job(9, sched.KindRun, 0, sched.Running)
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
	assert.Empty(t, f.m.flows[f.id].lost)
	assert.Empty(t, f.m.flows[f.id].resumed)
}

// The automatic resume's end gives the card only to a run still on the engine
// it tried: a look that moved the run to another engine while the command ran
// leaves nothing remembered for the old one.
func TestFlowAuto_AResultForAnEngineTheRunLeftShowsNoCard(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the daemon already resumed r once")
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	moved := false
	for range 20 {
		out := f.m.Drain()
		if len(out.Jobs) == 0 {
			break
		}
		for _, j := range out.Jobs {
			res := j()
			if _, auto := res.(flowAutoResult); auto {
				// The command ran (f.calls); now a look shows the run on engine 9.
				f.m.flows[f.id].sums = []flowview.Summary{f.runSummary(flowrun.Running, 9, time.Minute)}
				moved = true
			}
			f.m.Deliver(res)
		}
	}
	require.True(t, moved, "the automatic resume ran")
	require.Len(t, f.calls, 1)
	assert.Empty(t, f.m.flows[f.id].lost, "the old engine's card is not kept")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
}

// The automatic resume's end for a session removed while the command ran
// shows nothing and keeps nothing: deliverFlowAuto's holding guard.
func TestFlowAuto_AResultForASessionRemovedMeanwhileKeepsNoCard(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the daemon already resumed r once")
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	removed := false
	for range 20 {
		out := f.m.Drain()
		if len(out.Jobs) == 0 {
			break
		}
		for _, j := range out.Jobs {
			res := j()
			if _, auto := res.(flowAutoResult); auto {
				// The command ran (f.calls); now the session goes before its result lands.
				f.m.removeEverywhere(f.inst)
				removed = true
			}
			f.m.Deliver(res)
		}
	}
	require.True(t, removed, "the automatic resume ran")
	require.Len(t, f.calls, 1)
	if fs := f.m.flows[f.id]; fs != nil {
		assert.Empty(t, fs.lost, "a removed session keeps no engine card")
	}
}

// ... and when a look shows the run no longer running.
func TestFlowAuto_TheCardGoesWhenTheRunEnds(t *testing.T) {
	f := newActFixture(t, true, true)
	f.err = errors.New("loom flow run resume: the daemon already resumed r once")
	f.sums = f.lostRun()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	require.NotNil(t, f.m.viewOf(f.inst).Flows[0].Card)

	f.sums = []flowview.Summary{f.runSummary(flowrun.Done, 7, time.Minute)}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card)
	assert.Empty(t, f.m.flows[f.id].lost)
	assert.Empty(t, f.m.flows[f.id].resumed)
}

// pipeQuestion is the summary of draft p-draft parked on a question, shown for
// the pipeline rec whose own engine it is.
func (f *pipeFix) pipeQuestion(rec *flowpipe.Record) flowview.Summary {
	s := f.pipeSummary(rec, seen("p-draft", flowrun.Parked), nil)
	s.Status = flowrun.Parked
	s.OpenQuestion = &flowrun.Question{Key: "needs-context:p-draft-s1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "NEEDS_CONTEXT"}
	return s
}

// lastCall is the command run last.
func (f *pipeFix) lastCall(t *testing.T) actCall {
	t.Helper()
	require.NotEmpty(t, f.calls)
	return f.calls[len(f.calls)-1]
}

func TestAnswerFlow_APipelinesEngineRunsUnderTheRecordsEnvironment(t *testing.T) {
	f := pipeFixture(t)
	withAccounts(t, f.m, "sess", "rec")
	f.inst.SetAccount("sess")
	sessEnv, err := f.m.accountEnv("sess")
	require.NoError(t, err)
	recEnv, err := f.m.accountEnv("rec")
	require.NoError(t, err)
	rec := f.load(t)
	rec.Account = "rec"
	f.save(t, rec)
	root := writeCopy(t, f.gitDir, "p")
	f.sums = []flowview.Summary{f.pipeQuestion(rec)}
	f.look(t)

	f.m.AnswerFlow(f.id, "p-draft", "needs-context:p-draft-s1", "Port 4300.", 5)
	f.pump(t)
	c := f.lastCall(t)
	assert.Equal(t, []string{"draft", "answer", "p-draft", "--from", "owner", "--key=needs-context:p-draft-s1"}, c.args)
	assert.Contains(t, c.env, "LOOM_LAUNCH="+flowpipe.LaunchOf(uint64(f.id), "p"))
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+root)
	for _, e := range recEnv {
		assert.Contains(t, c.env, e, "the record's account bills the engine")
	}
	assert.NotContains(t, c.env, "LOOM_LAUNCH=L1")
	assert.NotContains(t, c.env, "LOOM_FLOW_ROOT="+f.root, "not the session's own flow root")
	for _, e := range sessEnv {
		assert.NotContains(t, c.env, e, "not the session's account")
	}
}

func TestAnswerFlow_ASessionNeverAdoptedStillAnswersItsPipeline(t *testing.T) {
	f := pipeFixtureOf(t, false, false)
	root := writeCopy(t, f.gitDir, "p")
	f.sums = []flowview.Summary{f.pipeQuestion(f.load(t))}
	f.look(t)
	f.m.AnswerFlow(f.id, "p-draft", "needs-context:p-draft-s1", "x", 5)
	f.pump(t)
	c := f.lastCall(t)
	assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+root)

	// A summary with no pipeline over that fixture is refused, as today.
	calls := len(f.calls)
	q := &flowrun.Question{Key: "needs-context:r-s1-dev1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "NEEDS_CONTEXT"}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", OpenQuestion: q}}
	f.look(t)
	f.m.AnswerFlow(f.id, "r", q.Key, "x", 6)
	r := requestReply(t, f.m, 6)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), errLaunchNotAdopted.Error())
	assert.Len(t, f.calls, calls)
}

func TestAnswerFlow_APipelinesGoneCopyIsRefused(t *testing.T) {
	f := pipeFixture(t)
	f.sums = []flowview.Summary{f.pipeQuestion(f.load(t))}
	f.look(t)
	require.NoDirExists(t, flowpipe.CopyDir(f.gitDir, "p"))
	calls := len(f.calls)
	f.m.AnswerFlow(f.id, "p-draft", "needs-context:p-draft-s1", "x", 5)
	r := requestReply(t, f.m, 5)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "the pipeline's flow files are gone")
	assert.Len(t, f.calls, calls, "no command ran")
}

func TestAnswerFlow_AnotherEnginesSummaryKeepsTheSessionsEnvironment(t *testing.T) {
	rows := []struct {
		name   string
		state  string
		engine string
	}{
		{"a run started by hand after the pipeline was cancelled", flowpipe.StateCancelled, ""},
		{"an ended record whose own engine it is", flowpipe.StateEnded, "p"},
		{"another plan's engine, under a live record", flowpipe.StateDrafting, ""},
	}
	for _, row := range rows {
		f := pipeFixture(t)
		writeCopy(t, f.gitDir, "p")
		rec := f.load(t)
		rec.State = row.state
		s := f.pipeQuestion(rec)
		s.EnginePipeline = row.engine
		f.sums = []flowview.Summary{s}
		f.look(t)
		f.m.AnswerFlow(f.id, "p-draft", "needs-context:p-draft-s1", "x", 5)
		f.pump(t)
		c := f.lastCall(t)
		assert.Contains(t, c.env, "LOOM_LAUNCH=L1", row.name)
		assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root, row.name)
	}
}

// lostPipelineRun is the summary of a running run r, on engine job 7 the queue
// does not hold, written an hour ago, which belongs to the pipeline rec.
func (f *pipeFix) lostPipelineRun(rec *flowpipe.Record) flowview.Summary {
	s := f.pipeSummary(rec, seen("p-draft", flowcore.Done), seen("r", flowcore.Running))
	s.Stage, s.Status, s.Engine, s.Total = flowview.StageRun, flowrun.Running, 7, 2
	s.RunWritten = f.now.Add(-time.Hour)
	return s
}

func TestFlowAuto_APipelinesLostEngineIsResumedUnderTheRecordsEnvironment(t *testing.T) {
	for _, hooked := range []bool{true, false} {
		f := pipeFixtureOf(t, hooked, hooked)
		rec := f.load(t)
		rec.State = flowpipe.StateRunning
		f.save(t, rec)
		root := writeCopy(t, f.gitDir, "p")
		f.sums = []flowview.Summary{f.lostPipelineRun(rec)}
		before := len(f.calls)
		f.look(t)
		require.Len(t, f.calls, before+1, "hooked %v", hooked)
		c := f.lastCall(t)
		assert.Equal(t, []string{"run", "resume", "r", "--auto"}, c.args)
		assert.Contains(t, c.env, "LOOM_LAUNCH="+flowpipe.LaunchOf(uint64(f.id), "p"))
		assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+root)
		assert.NotContains(t, c.env, "LOOM_LAUNCH=L1")
		f.look(t)
		assert.Len(t, f.calls, before+1, "a second look runs nothing")
	}
}

func TestFlowAuto_AnUnknownGitDirLeavesThePipelinesResumeForTheNextLook(t *testing.T) {
	f := pipeFixture(t)
	rec := f.load(t)
	rec.State = flowpipe.StateRunning
	f.save(t, rec)
	root := writeCopy(t, f.gitDir, "p")
	f.sums = []flowview.Summary{f.lostPipelineRun(rec)}
	f.gitErr = errors.New("git timed out")
	before := len(f.calls)
	f.look(t)
	assert.Len(t, f.calls, before, "no command runs")
	assert.Nil(t, f.m.viewOf(f.inst).Flows[0].Card, "no engine-lost card yet")
	assert.Empty(t, f.m.flows[f.id].resumed, "job 7 is not marked tried")

	f.gitErr = nil
	f.look(t)
	require.Len(t, f.calls, before+1)
	assert.Contains(t, f.lastCall(t).env, "LOOM_FLOW_ROOT="+root)
	f.look(t)
	assert.Len(t, f.calls, before+1, "a third look runs nothing")

	// An account the registry lacks is final: tried at once, the card says why.
	g := pipeFixture(t)
	grec := g.load(t)
	grec.State, grec.Account = flowpipe.StateRunning, "ghost"
	g.save(t, grec)
	writeCopy(t, g.gitDir, "p")
	g.sums = []flowview.Summary{g.lostPipelineRun(grec)}
	gbefore := len(g.calls)
	g.look(t)
	assert.True(t, g.m.flows[g.id].resumed[7], "the loss is marked tried")
	card := g.m.viewOf(g.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Contains(t, card.Text, "the pipeline's account: account \"ghost\" isn't registered")
	g.look(t)
	assert.Len(t, g.calls, gbefore, "nothing runs, then or later")
}

func TestReadFlow_PricingTakesTheAccountsEnvironmentAlone(t *testing.T) {
	f := pipeFixture(t)
	boardFixture(t, f.flowFixture)
	withAccounts(t, f.m, "sess")
	f.inst.SetAccount("sess")
	acct, err := f.m.accountEnv("sess")
	require.NoError(t, err)
	var envs [][]string
	swap(t, &runFlowCosts, func(dir string, env []string, args ...string) ([]byte, error) {
		envs = append(envs, env)
		if args[0] == "design" {
			return []byte(`{"sessions": [{"session": "x"}], "total": {"usd": 3.14}}`), nil
		}
		return []byte(`{"run": "r", "agents": [], "managers": [], "total": {"usd": 1.75}}`), nil
	})
	rec := f.load(t)
	rec.State = flowpipe.StateRunning
	f.sums = []flowview.Summary{f.lostPipelineRun(rec)}
	f.look(t)
	f.m.ReadFlow(f.id, "docs/p.md", 1)
	r := replyFor(t, f.pump(t), 1)
	require.NoError(t, r.Err)
	require.NotEmpty(t, envs)
	for _, env := range envs {
		assert.Equal(t, acct, env, "the account's entries alone")
		assert.NotContains(t, strings.Join(env, "\n"), "LOOM_FLOW_ROOT")
		assert.NotContains(t, strings.Join(env, "\n"), "LOOM_LAUNCH")
	}
}

// cardAfter looks at f's summaries and returns the first summary's card and
// the session view's NeedsYou.
func (f *pipeFix) cardAfter(t *testing.T) (*FlowCard, bool) {
	t.Helper()
	f.look(t)
	v := f.m.viewOf(f.inst)
	require.NotEmpty(t, v.Flows)
	return v.Flows[0].Card, v.NeedsYou()
}

func TestFlowCards_TheFirstGateIsTheSkeletonsCard(t *testing.T) {
	f := pipeFixture(t)
	rec := f.load(t)
	rec.State = flowpipe.StateSubmitted
	s := f.pipeSummary(rec, nil, nil)
	s.GateText = "Budget: draft $15\n1 One deep brief"
	f.sums = []flowview.Summary{s}
	card, needs := f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, FlowCardGateDraft, card.Kind)
	assert.Equal(t, "p", card.Run)
	assert.Equal(t, "gate:p:submitted", card.Key)
	assert.Equal(t, []string{"approve", "cancel"}, card.Words)
	assert.True(t, card.FreeText)
	assert.Equal(t, s.GateText, card.Text)
	assert.True(t, needs, "a pipeline card counts as NeedsYou")

	rec.Failure = "the pause failed"
	f.sums = []flowview.Summary{f.pipeSummary(rec, nil, nil)}
	f.sums[0].GateText = s.GateText
	card, _ = f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, s.GateText+"\nthe last action failed: the pause failed", card.Text)
}

func TestFlowCards_TheSecondGateIsTheRunsCard(t *testing.T) {
	f := pipeFixture(t)
	rec := f.load(t)
	rec.State = flowpipe.StateDrafted
	s := f.pipeSummary(rec, seen("p-draft", flowcore.Done), nil)
	s.GateText = "the draft's summary"
	f.sums = []flowview.Summary{s}
	card, _ := f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, FlowCardGateRun, card.Kind)
	assert.Equal(t, "gate:p:drafted", card.Key)
	assert.Equal(t, []string{"start", "cancel"}, card.Words)
	assert.False(t, card.FreeText)

	// An open draft question does not cover it.
	q := f.pipeQuestion(rec)
	q.GateText = s.GateText
	f.sums = []flowview.Summary{q}
	card, _ = f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, FlowCardGateRun, card.Kind, "the gate shows, not the question's card")
}

func TestFlowCards_AnUnreadableOrEngineGoneRecordIsReported(t *testing.T) {
	f := pipeFixture(t)
	bad := filepath.Join(f.state, "pipelines", "bad.json")
	f.sums = []flowview.Summary{{Plan: "pipelines/bad.json", Title: "pipeline bad", PipelinePath: bad, PipelineErr: "bad JSON: unexpected end"}}
	card, needs := f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, FlowCardPipelineUnreadable, card.Kind)
	assert.Equal(t, "bad", card.Run)
	assert.Equal(t, "pipeline:"+bad, card.Key)
	assert.Empty(t, card.Words)
	assert.Equal(t, []string{bad}, card.Paths)
	assert.Contains(t, card.Text, "bad JSON: unexpected end")
	assert.Equal(t, "The pipeline record "+bad+" can't be used: bad JSON: unexpected end. Nothing moves until it is fixed by hand.", card.Text)
	assert.True(t, needs)

	rec := f.load(t)
	q := f.pipeQuestion(rec)
	q.PipelineErr = "pipeline p: the pipeline's engine state is gone"
	f.sums = []flowview.Summary{q}
	card, _ = f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, FlowCardPipelineUnreadable, card.Kind, "ahead of the engine's question")
	assert.Equal(t, "p", card.Run)
}

func TestFlowCards_TheEndedCardNamesTheOutcomeTheCostAndTheNextPart(t *testing.T) {
	build := func(t *testing.T, edit func(*flowpipe.Record), price bool) (*pipeFix, *FlowCard) {
		f := pipeFixture(t)
		rec := f.load(t)
		rec.State, rec.Outcome, rec.Part = flowpipe.StateEnded, "run done", "2 of 3"
		rec.Budget = "draft $15; run $43 (estimate 2026-11-30)"
		edit(rec)
		f.sums = []flowview.Summary{f.pipeSummary(rec, seen("p-draft", flowcore.Done), seen("r", flowcore.Done))}
		f.look(t)
		if price {
			p := &flowview.Priced{}
			p.Total.USD = 38.2
			f.m.flows[f.id].priced["r"] = pricedRun{p: p}
		}
		card := f.m.viewOf(f.inst).Flows[0].Card
		return f, card
	}
	f, card := build(t, func(*flowpipe.Record) {}, true)
	require.NotNil(t, card)
	assert.Equal(t, FlowCardPipelineEnded, card.Kind)
	assert.Equal(t, "p", card.Run)
	assert.Equal(t, "ended:p", card.Key)
	assert.Equal(t, []string{"done"}, card.Words)
	assert.Equal(t, []string{"docs/p.md", f.path()}, card.Paths)
	assert.Equal(t, strings.Join([]string{
		"Outcome: run done", "Plan: docs/p.md", "Record: " + f.path(),
		"Cost: $38.20 against a budget of $43",
		"Next: merge this part, then start a design session for part 3 of 3.",
	}, "\n"), card.Text)

	for _, part := range []string{"3 of 3", ""} {
		_, c := build(t, func(r *flowpipe.Record) { r.Part = part }, true)
		require.NotNil(t, c)
		assert.NotContains(t, c.Text, "Next:", "part %q", part)
	}
	_, c := build(t, func(*flowpipe.Record) {}, false)
	require.NotNil(t, c)
	assert.Contains(t, c.Text, "\nCost: not priced yet\n")
	failed, _ := build(t, func(*flowpipe.Record) {}, false)
	failed.m.flows[failed.id].priced["r"] = pricedRun{err: "the pricer failed"}
	c = failed.m.viewOf(failed.inst).Flows[0].Card
	require.NotNil(t, c)
	assert.Contains(t, c.Text, "\nCost: not priced yet\n", "a failed pricing is none")
	_, c = build(t, func(r *flowpipe.Record) { r.Outcome = "draft stopped" }, true)
	require.NotNil(t, c)
	assert.NotContains(t, c.Text, "Cost:")
	_, c = build(t, func(r *flowpipe.Record) { r.Budget = "draft $15" }, true)
	require.NotNil(t, c)
	assert.Contains(t, c.Text, "\nCost: $38.20\n", "no run figure: the spend alone")
	partial, _ := build(t, func(*flowpipe.Record) {}, true)
	partial.m.flows[partial.id].priced["r"].p.UnpricedModels = []string{"claude-x-9"}
	c = partial.m.viewOf(partial.inst).Flows[0].Card
	require.NotNil(t, c)
	assert.Contains(t, c.Text, "\nCost: $38.20 (partial: no price for claude-x-9) against a budget of $43\n")
}

func TestFlowCards_ThePipelineShowsNoCardWhereItsEnginesOrNoneAreTheOwners(t *testing.T) {
	rows := []struct {
		name  string
		edit  func(*flowpipe.Record)
		owner string // the summary's EnginePipeline; "p" when empty
	}{
		{"cancelled", func(r *flowpipe.Record) { r.State = flowpipe.StateCancelled }, ""},
		{"dismissed", func(r *flowpipe.Record) { r.State, r.Dismissed = flowpipe.StateEnded, true }, ""},
		{"a run started by hand since", func(r *flowpipe.Record) { r.State = flowpipe.StateEnded }, "-"},
		{"drafting", func(r *flowpipe.Record) { r.State = flowpipe.StateDrafting }, ""},
		{"running", func(r *flowpipe.Record) { r.State = flowpipe.StateRunning }, ""},
		{"newer", func(r *flowpipe.Record) { r.State, r.Schema = flowpipe.StateSubmitted, 2 }, ""},
	}
	for _, row := range rows {
		f := pipeFixture(t)
		rec := f.load(t)
		row.edit(rec)
		s := f.pipeSummary(rec, seen("p-draft", flowcore.Running), seen("r", flowcore.Running))
		if row.owner == "-" {
			s.EnginePipeline = ""
		}
		f.sums = []flowview.Summary{s}
		card, _ := f.cardAfter(t)
		assert.Nil(t, card, row.name)
	}
	f := pipeFixture(t)
	rec := f.load(t)
	f.sums = []flowview.Summary{f.pipeQuestion(rec)}
	card, _ := f.cardAfter(t)
	require.NotNil(t, card)
	assert.Equal(t, flowrun.KindNeedsContext, card.Kind, "a drafting record shows its engine's question")
}

// A card carries what the manager made of its question for the owner: the
// context, the options (the one RECOMMEND names marked), what each word does
// (the engine's own line, flowcore.WordMeaning), and the discussion so far,
// which the summary reads from the turns' records.
func TestFlowCards_ACardCarriesContextOptionsMeaningsAndThread(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "gate-failure:r-s1-gates1", Kind: flowrun.KindGateFailure, Text: "go test failed", Ask: "Retry or accept?",
		Context: "S1's tests fail on a renamed field.", Recommend: "retry",
		Options: []flowcore.Option{{Answer: "accept", Note: "the final gates may fail too"}, {Answer: "retry", Note: "after the fix"}}}
	thread := []flowview.ThreadEntry{{Owner: true, Text: "Why?"}, {Text: "The field moved.", Options: []flowcore.Option{{Answer: "retry", Note: "once fixed"}}, Run: "r-talk-1"}}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q, Thread: thread, Discuss: true}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)

	v := f.m.viewOf(f.inst)
	require.Len(t, v.Flows, 1)
	require.NotNil(t, v.Flows[0].Card)
	card := *v.Flows[0].Card
	assert.Equal(t, "S1's tests fail on a renamed field.", card.Context)
	assert.Equal(t, []FlowOption{{Answer: "accept", Note: "the final gates may fail too"}, {Answer: "retry", Note: "after the fix", Recommended: true}}, card.Options)
	require.NotEmpty(t, card.Words)
	assert.Len(t, card.Meanings, len(card.Words))
	for _, w := range card.Words {
		assert.NotEmpty(t, card.Meanings[w], w)
		assert.Equal(t, flowcore.WordMeaning(q.Kind, w, false), card.Meanings[w], w)
	}
	assert.Equal(t, []FlowTurn{{Owner: true, Text: "Why?"}, {Text: "The field moved.", Options: []FlowOption{{Answer: "retry", Note: "once fixed"}}}}, card.Thread)
	assert.True(t, card.Discuss)
	assert.False(t, card.Replying)
}

// A turn still replying marks the card, so a client waits before it asks
// again (the command would refuse).
func TestFlowCards_ATurnStillReplyingMarksTheCard(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "k", Kind: flowrun.KindNeedsContext, Text: "Which port?"}
	thread := []flowview.ThreadEntry{{Owner: true, Text: "Why?"}, {Replying: true, Run: "r-talk-1"}}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q, Thread: thread, Discuss: true}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.True(t, card.Replying)
	assert.Equal(t, FlowTurn{Replying: true}, card.Thread[1])
}

// A give-up that offers the ready redo makes continue say what it costs:
// continue drops the manager's rejected work, which the redo keeps.
func TestFlowCards_ARedoMakesContinueSayItDropsTheWork(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "The plan check failed.", Last: true,
		Options: []flowcore.Option{{Answer: "Redo: keep your settlement from s, and fix: x", Note: "the manager's work, fixed", Redo: true}}}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: q.Kind, OpenQuestion: &q}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Equal(t, []FlowOption{{Answer: "Redo: keep your settlement from s, and fix: x", Note: "the manager's work, fixed", Redo: true}}, card.Options)
	assert.True(t, strings.HasPrefix(card.Meanings["continue"], flowcore.LastRoundMeaning("continue")), "a last round's continue: %s", card.Meanings["continue"])
	assert.Contains(t, card.Meanings["continue"], "drops the manager's rejected work")
	assert.NotContains(t, card.Meanings["stop"], "drops")
}

// An engine-lost card has no manager behind it: nothing to discuss, and its
// one word says what it does.
func TestFlowCards_AnEngineLostCardOffersNoDiscuss(t *testing.T) {
	card := engineLostCard("r", 7, engineCard{text: "ended"})
	assert.False(t, card.Discuss)
	assert.Empty(t, card.Thread)
	assert.NotEmpty(t, card.Meanings[flowCardResume])
}

// DiscussFlow runs `loom flow <kind> discuss` where and as AnswerFlow runs
// its answer, the message on stdin, and a fresh look follows.
func TestDiscussFlow_RunsDiscussWithTheTextOnStdin(t *testing.T) {
	for _, draft := range []bool{false, true} {
		t.Run(map[bool]string{false: "run", true: "draft"}[draft], func(t *testing.T) {
			f := newActFixture(t, true, true)
			run, kind := "r", "run"
			if draft {
				q := &flowrun.Question{Key: "needs-context:r-s1-dev1", Kind: flowcore.KindSettle, Text: "x"}
				f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: q.Kind, OpenQuestion: q}}
				f.m.wantFlowLook(f.inst)
				f.pump(t)
				f.calls, run, kind = nil, "p-draft", "draft"
			}
			before := f.looks
			f.m.DiscussFlow(f.id, run, "needs-context:r-s1-dev1", "Why did it fail?", 5)
			events := f.pump(t)

			require.Len(t, f.calls, 1)
			c := f.calls[0]
			assert.Equal(t, f.inst.GetWorktreePath(), c.dir)
			assert.Equal(t, []string{kind, "discuss", run, "--key=needs-context:r-s1-dev1"}, c.args)
			assert.Equal(t, "Why did it fail?", c.stdin)
			assert.Contains(t, c.env, "LOOM_LAUNCH=L1")
			assert.Contains(t, c.env, "LOOM_FLOW_ROOT="+f.root)
			assert.NoError(t, replyFor(t, events, 5).Err)
			assert.Equal(t, before+1, f.looks)
		})
	}
}

// DiscussFlow is refused for what AnswerFlow is refused for, before any
// command runs.
func TestDiscussFlow_RefusesWhatAnswerFlowRefuses(t *testing.T) {
	for _, tc := range []struct {
		name           string
		hooked, rooted bool
		run, want      string
	}{
		{"a run the session's flows do not hold", true, true, "other", `discuss a flow of owner: "other" is not a run of the session's flows`},
		{"a session with no launch id", false, true, "r", "discuss a flow of owner: the session has no launch id, so the run's jobs would have no owner"},
		{"a launch with no flow files", true, false, "r", "discuss a flow of owner: the session's launch has no flow files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActFixture(t, tc.hooked, tc.rooted)
			f.m.DiscussFlow(f.id, tc.run, "k", "Why?", 1)
			r := replyFor(t, f.pump(t), 1)
			assert.EqualError(t, r.Err, tc.want)
			assert.ErrorIs(t, r.Err, ErrRefused)
			assert.Empty(t, f.calls)
		})
	}
}

// A message past what the command takes is refused before it runs; one at
// the limit goes through.
func TestDiscussFlow_RefusesATextOverTheLimit(t *testing.T) {
	f := newActFixture(t, true, true)
	f.m.DiscussFlow(f.id, "r", "k", strings.Repeat("x", flowcore.DiscussMax+1), 1)
	err := replyFor(t, f.pump(t), 1).Err
	require.ErrorIs(t, err, ErrRefused)
	assert.EqualError(t, err, "discuss a flow of owner: the message is longer than 4 KiB")
	assert.Empty(t, f.calls)

	f.m.DiscussFlow(f.id, "r", "k", strings.Repeat("x", flowcore.DiscussMax), 2)
	f.pump(t)
	assert.Len(t, f.calls, 1)
}

// A turn whose agent job has ended, but whose reply nobody read (its follower
// died with the host, or was cancelled), is no longer replying: the owner can
// ask again, and the ask reads the ended turn first.
func TestFlowCards_AReplyingTurnWhoseJobEndedIsNoLongerReplying(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "k", Kind: flowrun.KindNeedsContext, Text: "Which port?"}
	thread := []flowview.ThreadEntry{{Owner: true, Text: "Why?"}, {Replying: true, Run: "r-talk-1", Job: 41}}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q, Thread: thread, Discuss: true}}
	f.job(41, sched.KindAgent, 0, sched.Running)
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.True(t, card.Replying, "its job still runs")

	f.setState(41, sched.Done)
	card = f.m.viewOf(f.inst).Flows[0].Card
	assert.False(t, card.Replying, "its job ended: nothing is replying")
	assert.Equal(t, FlowTurn{Failed: flowTurnUnread}, card.Thread[1])

	f.m.queue.store.Jobs = nil
	card = f.m.viewOf(f.inst).Flows[0].Card
	assert.False(t, card.Replying, "a job the queue no longer holds is no reply in progress")
}

// The view carries a discussion once, on the card, and only its newest
// entries within flowThreadMax, counting the rest in Earlier: every view
// change sends every client every session's flows.
func TestFlowCards_TheViewCarriesTheThreadOnceAndBounded(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "k", Kind: flowrun.KindNeedsContext, Text: "Which port?"}
	var thread []flowview.ThreadEntry
	for i := range 12 {
		thread = append(thread,
			flowview.ThreadEntry{Owner: true, Text: fmt.Sprintf("q%02d %s", i, strings.Repeat("x", 3000))},
			flowview.ThreadEntry{Text: fmt.Sprintf("a%02d %s", i, strings.Repeat("y", 6000)), Options: []flowcore.Option{{Answer: "4300", Note: "the default"}}})
	}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Status: flowrun.Parked, Run: "r", Asks: q.Kind, OpenQuestion: &q, Thread: thread, Discuss: true}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	v := f.m.viewOf(f.inst)
	assert.Nil(t, v.Flows[0].Thread, "the summary's own copy goes once the card holds it")
	card := v.Flows[0].Card
	require.NotNil(t, card)
	size := 0
	for _, e := range card.Thread {
		size += len(e.Text) + len(e.Failed)
		for _, o := range e.Options {
			size += len(o.Answer) + len(o.Note)
		}
	}
	assert.LessOrEqual(t, size, flowThreadMax)
	require.NotEmpty(t, card.Thread)
	assert.True(t, strings.HasPrefix(card.Thread[len(card.Thread)-1].Text, "a11 "), "the newest entries stay")
	assert.Equal(t, 24-len(card.Thread), card.Earlier)
	assert.Positive(t, card.Earlier)

	f.sums[0].Thread = thread[:4]
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	card = f.m.viewOf(f.inst).Flows[0].Card
	assert.Len(t, card.Thread, 4, "a short thread goes whole")
	assert.Zero(t, card.Earlier)
}

// A draft's last round says what continue does there: it runs the question's
// check on the skeleton as it stands, which the kind's own line doesn't say.
func TestFlowCards_ALastRoundCardSaysWhatContinueDoesThere(t *testing.T) {
	f := newFlowFixture(t)
	q := flowrun.Question{Key: "settle:5", Kind: flowcore.KindSettle, Text: "Question.", Last: true}
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: q.Kind, OpenQuestion: &q}}
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	card := f.m.viewOf(f.inst).Flows[0].Card
	require.NotNil(t, card)
	assert.Equal(t, flowcore.LastRoundMeaning(flowcore.WordContinue), card.Meanings[flowcore.WordContinue])
	assert.Equal(t, flowcore.LastRoundMeaning(flowcore.WordStop), card.Meanings[flowcore.WordStop])
}
