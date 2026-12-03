package flowrun

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManagerBrief(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	q := Question{Key: "gates:r-s1-gates1", Kind: KindGateFailure, Story: "1", Text: "go vet fails", Paths: []string{"/logs/vet.log"}}
	brief := ManagerBrief(st, q, "- ctx:r-s1-dev1:1 (needs-context, Story 1): Which? -- manager: Blue.", "")
	for _, want := range []string{
		"the run r", "The plan is p.md", "- ctx:r-s1-dev1:1 (needs-context, Story 1): Which? -- manager: Blue.",
		"Kind: gate-failure", "Story: 1", "Question key: gates:r-s1-gates1", "- /logs/vet.log", "Its answer takes: a decision, retry, accept or stop.",
		"go vet fails", "`ANSWER: <the decision>`", "`OWNER: <the question", "Never answer `stop`", "STATUS: DONE",
	} {
		assert.Contains(t, brief, want)
	}
	assert.NotContains(t, brief, "Your last attempt failed")

	none := ManagerBrief(st, Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}, "  \n", "")
	assert.Contains(t, none, "None yet.")
	assert.NotContains(t, none, "Story:", "a question with no story names none")
	assert.NotContains(t, none, "Paths it names")

	again := ManagerBrief(st, q, "", "check-plan fails on the plan:\nFAIL: Story 1 has no Verify line")
	assert.Contains(t, again, "## Your last attempt failed\n\ncheck-plan fails on the plan:\nFAIL: Story 1 has no Verify line\n")
}

// The judge's seven effects reach the fake through Effects, and the fake
// behaves as the real ones are specified to: Commit of a path with nothing
// to commit gives the current HEAD, a commit moves it, and AmendSpec adds an
// entry once.
func TestEffects_TheJudgesEffectsReachTheFake(t *testing.T) {
	f := newFake()
	var fx Effects = f
	r, err := fx.Manager("r-s1-mgr-00000000-1", "Question key: k\n")
	assert.NoError(t, err)
	assert.Equal(t, "OWNER:\nSTATUS: DONE", r.Text, "by default the manager hands the question to the owner")
	assert.Equal(t, "/reports/r-s1-mgr-00000000-1", r.Path)

	c, err := fx.Commit("p.md", "docs(flow): x")
	assert.NoError(t, err)
	assert.Equal(t, Committed{Head: "h0"}, c, "nothing to commit gives the current HEAD")
	assert.NoError(t, fx.AmendSpec("- k (needs-context): Q? -- manager: A."))
	assert.NoError(t, fx.AmendSpec("- k (needs-context): Q? -- manager: A."))
	text, err := fx.Answers()
	assert.NoError(t, err)
	assert.Equal(t, "- k (needs-context): Q? -- manager: A.", text, "an entry is added once")
	dirty, err := fx.Dirty()
	assert.NoError(t, err)
	assert.Equal(t, []string{"s.md"}, dirty)
	c, err = fx.Commit("s.md", "docs(flow): y")
	assert.NoError(t, err)
	assert.Equal(t, Committed{Head: "h1"}, c)
	dirty, _ = fx.Dirty()
	assert.Empty(t, dirty)
	f.refuse["p.md"] = 1
	f.paths = []string{"p.md"}
	c, _ = fx.Commit("p.md", "docs(flow): z")
	assert.Equal(t, Committed{Refused: "hook: no"}, c)
	saved, err := fx.DropPlanEdit("r-s1-mgr-00000000-2")
	assert.NoError(t, err)
	assert.Equal(t, "/drops/r-s1-mgr-00000000-2/rejected-plan.diff", saved)
	assert.NotEmpty(t, f.diffs["r-s1-mgr-00000000-2"], "the dropped edit is saved")
	again, err := fx.DropPlanEdit("r-s1-mgr-00000000-2")
	assert.NoError(t, err)
	assert.Equal(t, saved, again, "a drop replayed after a crash gives the same path")
	assert.NotEmpty(t, f.diffs["r-s1-mgr-00000000-2"], "and keeps the diff: the plan is already back at HEAD")
	fresh, err := fx.DropPlanEdit("r-s1-mgr-00000000-3")
	assert.NoError(t, err)
	assert.Equal(t, "/drops/r-s1-mgr-00000000-3/rejected-plan.diff", fresh)
	assert.Empty(t, f.diffs["r-s1-mgr-00000000-3"], "a clean plan with no diff yet writes an empty one")
	f.paths = []string{"main.go"}
	clean, err := fx.Clean("")
	assert.NoError(t, err)
	assert.False(t, clean, "a worktree with changed files is not clean")
	f.paths = nil
	stories, fails, err := fx.CheckPlan()
	assert.NoError(t, err)
	assert.Empty(t, fails)
	assert.Nil(t, stories, "no state saved yet")
}

// ctxKey is the question key of ctxRun's one question.
const ctxKey = "ctx:r-s1-dev1:1"

// ctxRun is a run whose developer asks one question, which the judge takes
// first.
func ctxRun() (*State, *fakeFX) {
	f := newFake()
	f.reports["r-s1-dev1"] = Report{Status: "NEEDS_CONTEXT", Question: "Which colour?"}
	return newState(story("1", "intermediate-dev")), f
}

// mgrName is the name of the manager's attempt n at key, in story id's
// scope ("" for a step outside any story), as the engine names it.
func mgrName(st *State, f *fakeFX, id, key string, n int) string {
	scope := ""
	if id != "" {
		scope = storyPrefix(id) + "-"
	}
	return flowcore.MgrStep(st.ID, scope, key, n)
}

// mgrSays is a manager report of lines, ending as the manager's does.
func mgrSays(lines ...string) Report {
	return Report{Status: "DONE", Text: strings.Join(lines, "\n") + "\nSTATUS: DONE"}
}

func TestRun_TheManagerAnswersAQuestion(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
	drive(t, st, f, nil) // a question that parks fails the test
	require.Equal(t, Done, st.Status)
	assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
	require.Len(t, st.Answers, 1)
	assert.Equal(t, FromManager, st.Answers[0].From)
	assert.Equal(t, "blue", st.Answers[0].Answer)
	assert.Equal(t, ctxKey, st.Answers[0].Key)
	assert.Equal(t, "h0", st.Answers[0].At)
	runs := f.managerRuns()
	require.Len(t, runs, 1)
	assert.Regexp(t, `^r-s1-mgr-[0-9a-f]{8}-1$`, runs[0])
	assert.Contains(t, st.Agents, runs[0], "the run, the record and the board see the step")
	assert.Contains(t, f.mgrBriefs[runs[0]], "Question key: "+ctxKey)
	assert.Contains(t, f.mgrBriefs[runs[0]], "Which colour?")
	assert.Empty(t, f.specLines, "no AMEND, so nothing is recorded in the spec")
	assert.Equal(t, 1, st.Stories[0].Row.Escalated)
}

func TestRun_AnOwnerVerdictParksTheCard(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("OWNER: Which tint is it?", "READING: The spec says blue once and teal once.", "RECOMMEND: blue")}
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	assert.Equal(t, Question{Key: ctxKey, Kind: KindNeedsContext, Story: "1", Text: "Which colour?", Paths: []string{"/reports/r-s1-dev1"}, At: "h0",
		Ask: "Which tint is it?", Reading: "The spec says blue once and teal once.", Recommend: "blue", Manager: flowcore.MgrStep("r", "s1-", ctxKey, 1)}, *st.Question)
	assert.Empty(t, st.Answers)
	drive(t, st, f, map[string]string{ctxKey: "teal"})
	assert.Equal(t, Done, st.Status)
	assert.Len(t, f.managerRuns(), 1, "the question was judged once")
}

// A manager that does not answer parks the question with what there is: its
// stop as an owner question, a failed run and an unreadable report with the
// report's path.
func TestRun_ANonAnswerParksWithWhatThereIs(t *testing.T) {
	for _, c := range []struct {
		name   string
		report Report
		check  func(t *testing.T, q Question, run string)
	}{
		{"an answer of stop", mgrSays("ANSWER: stop"), func(t *testing.T, q Question, run string) {
			assert.Equal(t, "The manager would stop the run, which only the owner decides.", q.Ask)
			assert.Equal(t, WordStop, q.Recommend)
			assert.Equal(t, []string{"/reports/r-s1-dev1"}, q.Paths)
		}},
		{"a failed run", Report{Status: "failed", Why: "it ended with no result"}, func(t *testing.T, q Question, run string) {
			assert.Empty(t, q.Ask)
			assert.Equal(t, "the manager's run did not finish: it ended with no result", q.Reading)
			assert.Equal(t, []string{"/reports/r-s1-dev1", "/reports/" + run}, q.Paths, "the card carries the manager's report")
		}},
		{"an unreadable report", mgrSays("I think it is blue."), func(t *testing.T, q Question, run string) {
			assert.Equal(t, "the manager's report can't be read: its report has neither an ANSWER: nor an OWNER: line", q.Reading)
			assert.Equal(t, []string{"/reports/r-s1-dev1", "/reports/" + run}, q.Paths)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f := ctxRun()
			f.mgrScript[ctxKey] = []Report{c.report}
			require.NoError(t, runSettled(st, f))
			require.Equal(t, Parked, st.Status)
			assert.Equal(t, ctxKey, st.Question.Key)
			runs := f.managerRuns()
			require.Len(t, runs, 1)
			c.check(t, *st.Question, runs[0])
			drive(t, st, f, map[string]string{ctxKey: "blue"})
			assert.Equal(t, Done, st.Status)
		})
	}
}

func TestRun_ARunWithNoSpecParksAtOnce(t *testing.T) {
	st, f := ctxRun()
	st.Spec = ""
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	assert.Equal(t, Question{Key: ctxKey, Kind: KindNeedsContext, Story: "1", Text: "Which colour?", Paths: []string{"/reports/r-s1-dev1"}, At: "h0"}, *st.Question)
	assert.Empty(t, f.managerRuns(), "there is no spec to give the manager")
}

// tree-moved and an unknown usage-limit reset park with no manager call;
// lane is pinned beside it by TestRun_ALaneQuestionParksWhileItsPartnerWorks.
func TestRun_PolicyKindsParkWithoutTheManager(t *testing.T) {
	t.Run("tree-moved", func(t *testing.T) {
		f := newFake()
		f.head = 3
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Empty(t, f.managerRuns())
	})
	t.Run("an unknown usage-limit reset", func(t *testing.T) {
		f := newFake()
		f.reports["r-s1-dev1"] = limitAt("", 0)
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, KindUsageLimit, st.Question.Kind)
		assert.Empty(t, f.managerRuns())
	})
}

// An answer the question's kind refuses goes back to the manager once with
// the refusal, and parks after a second one with the last answer as the
// recommendation.
func TestRun_AnAnswerTheKindRefusesGoesBackOnce(t *testing.T) {
	t.Run("the second attempt answers", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: blue")}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 2)
		assert.Contains(t, f.mgrBriefs[runs[1]], "## Your last attempt failed")
		assert.Contains(t, f.mgrBriefs[runs[1]], `a needs-context question doesn't take "retry"; it takes an answer`)
		assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
		require.Len(t, st.Answers, 1)
		assert.Equal(t, "blue", st.Answers[0].Answer)
	})
	t.Run("a second refusal parks", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: accept")}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Len(t, f.managerRuns(), 2, "two attempts, no more")
		assert.Contains(t, st.Question.Reading, `a needs-context question doesn't take "accept"`)
		assert.Equal(t, "accept", st.Question.Recommend)
		assert.Empty(t, f.dropped, "the plan was not edited, so there is no edit to drop")
		assert.Equal(t, []string{"/reports/r-s1-dev1"}, st.Question.Paths)
	})
}

// A manager step's name is a function of the question's key and the step's
// place: a story's, the final round's, or before any story's.
func TestRun_TheManagersStepsAreNamedByTheirScope(t *testing.T) {
	t.Run("a story's", func(t *testing.T) {
		st, f := ctxRun()
		require.NoError(t, runSettled(st, f))
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Regexp(t, `^r-s1-mgr-[0-9a-f]{8}-1$`, runs[0])
		got, ok := StepOf("r", runs[0], st.Stories)
		assert.True(t, ok)
		assert.Equal(t, Step{Story: "1", Kind: KindMgr, K: 1}, got)
	})
	t.Run("the final round's", func(t *testing.T) {
		f := newFake()
		f.reports["r-final-review1"] = Report{Status: "DONE", Text: "FINDING: Important design a.go:3 fix\nVERDICT: CHANGES_REQUESTED\nSTATUS: DONE"}
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		require.Equal(t, "design:final", st.Question.Key)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Regexp(t, `^r-final-mgr-[0-9a-f]{8}-1$`, runs[0])
		got, ok := StepOf("r", runs[0], st.Stories)
		assert.True(t, ok)
		assert.Equal(t, Step{Final: true, Kind: KindMgr, K: 1}, got)
	})
	t.Run("before any story", func(t *testing.T) {
		f := newFake()
		f.premises = "plan_premises: p.md against the tree at h0\n" +
			"Story 1 (plan:100): 3 premises, 2 flagged\n  plan:120  missing  a.go: no such file\n  plan:130  stale    b.go: changed\n" +
			"2 of 3 premises flagged. Not flagged: 0, 0, 0.\n"
		f.reports["r-premise1"] = Report{Status: "DONE", Text: "plan:130 | STALE | DESIGN | b.go:4 | the type changed\n"}
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		require.Equal(t, "premise-design", st.Question.Key)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Regexp(t, `^r-mgr-[0-9a-f]{8}-1$`, runs[0])
		got, ok := StepOf("r", runs[0], st.Stories)
		assert.True(t, ok)
		assert.Equal(t, Step{Kind: KindMgr, K: 1}, got)
	})
}

// A pass over a finished run replays every question from its memo: no
// manager step is asked again.
func TestRun_AReplayAsksTheManagerNothingTwice(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
	drive(t, st, f, nil)
	require.Equal(t, Done, st.Status)
	st.Status, st.End = Running, ""
	require.NoError(t, runSettled(st, f))
	assert.Equal(t, Done, st.Status)
	assert.Len(t, f.managerRuns(), 1)
	assert.Len(t, f.managers, 1, "not even a follow")
	assert.Len(t, st.Answers, 1)
}

// A manager step that stops on the account's usage limit or on an API error
// is resumed like any agent run (outlast), not read as a failed judgement: no
// owner card, and only the outcome is memoized.
func TestRun_AManagerThatStopsOnALimitOrAnAPIErrorIsResumed(t *testing.T) {
	for _, c := range []struct {
		name   string
		report Report
	}{
		{"a usage limit with a reset within the wait", limitAt("five_hour", time.Hour)},
		{"an API error", Report{Status: AgentAPIError, Why: "overloaded"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f := ctxRun()
			name := mgrName(st, f, "1", ctxKey, 1)
			f.mgrScript[ctxKey] = []Report{c.report}
			f.resumes[name] = []Report{mgrSays("ANSWER: blue")}
			drive(t, st, f, nil) // a question that parks fails the test
			require.Equal(t, Done, st.Status)
			assert.Len(t, f.resumesOf(name), 1, "the stopped step is resumed once")
			assert.Equal(t, []string{name}, f.managerRuns(), "no second attempt: the stop was no failed judgement")
			require.Len(t, st.Answers, 1)
			assert.Equal(t, "blue", st.Answers[0].Answer)
			assert.Equal(t, FromManager, st.Answers[0].From)
			assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
		})
	}
}

// AutoResumed is set by the daemon's one automatic resume of a lost engine;
// the engine clears it on its first save after a step it dispatched ends, and
// a resumed engine that dies before any step ends leaves it set. The saves of
// the first story's first run are the premises' memo (1), the step's name in
// State.Agents (2) and its report (3).
func TestRun_AutoResumedIsClearedByTheFirstSaveAfterAStepEnds(t *testing.T) {
	setup := func() (*State, *fakeFX) {
		st := newState(story("1", "intermediate-dev"))
		st.AutoResumed = true
		return st, newFake()
	}
	t.Run("a step that ends clears it", func(t *testing.T) {
		st, f := setup()
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.False(t, st.AutoResumed)
		require.NotNil(t, f.saved)
		assert.False(t, f.saved.AutoResumed)
	})
	t.Run("a crash before the save after the first step leaves it set", func(t *testing.T) {
		for k := 1; k <= 3; k++ {
			st, f := setup()
			f.failAt = k
			require.ErrorIs(t, runSettled(st, f), errCrash, "save %d", k)
			var resumed *State // the engine restarts from the file, or from the start with none
			if f.saved != nil {
				assert.True(t, f.saved.AutoResumed, "the last save before save %d", k)
				resumed = clone(f.saved)
			} else {
				resumed, _ = setup()
			}
			require.NoError(t, runSettled(resumed, f))
			assert.Equal(t, Done, resumed.Status)
			assert.False(t, f.saved.AutoResumed, "cleared once a step ends")
		}
	})
	t.Run("the save that records the ended step carries the clear", func(t *testing.T) {
		st, f := setup()
		f.failAt = 4
		require.ErrorIs(t, runSettled(st, f), errCrash)
		require.NotNil(t, f.saved)
		assert.Contains(t, f.saved.Memo, "agent:r-s1-dev1", "save 3 holds the first step's report")
		assert.False(t, f.saved.AutoResumed)
	})
}

// A plan the manager edited is checked, re-read into the run's stories, and
// committed by the engine, whose head it becomes; a plan it left alone is
// checked too and committed never.
func TestRun_AManagersPlanEditIsCommitted(t *testing.T) {
	t.Run("an edited plan", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.fresh = []Story{{ID: "1", Line: 150, End: 199, Developer: "intermediate-dev", Tier: "deep", Verify: "go test ./y"}}
		drive(t, st, f, nil) // a tree-moved question fails the test: the commit is the run's head
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"p.md"}, f.committed)
		assert.Equal(t, []string{"docs(flow): edit the plan for " + ctxKey}, f.subjects)
		assert.Equal(t, 150, st.Stories[0].Line, "Restory moved the story's range")
		assert.Equal(t, "go test ./y", st.Stories[0].Verify)
		assert.Equal(t, 1, f.checks)
	})
	t.Run("an unedited plan is checked and not committed", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Equal(t, 1, f.checks, "check-plan runs after every manager step")
		assert.Empty(t, f.committed)
	})
}

// A manager step that changes any other path parks as tree-moved naming the
// paths; the engine neither checks nor commits the plan edit beside them. A
// continue leaves the tree as it is, so the next fresh dispatch finds those
// paths uncommitted and parks again, as it does in production.
func TestRun_AManagerStepThatChangesOtherPathsAsksTreeMoved(t *testing.T) {
	parked := func(t *testing.T) (*State, *fakeFX, string) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md", "main.go"}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		return st, f, runs[0]
	}
	t.Run("continue goes on with the manager's answer, and the stray paths park the next dispatch", func(t *testing.T) {
		st, f, run := parked(t)
		assert.Equal(t, "tree:"+run, st.Question.Key)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "main.go")
		assert.NotContains(t, st.Question.Text, "p.md", "the plan is the manager's to edit")
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "the judged question is the one counted")
		assert.Zero(t, f.checks)
		assert.Empty(t, f.committed, "nothing is committed beside a path the engine cannot account for")
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status, "p.md and main.go are still uncommitted at the next fresh dispatch")
		assert.Equal(t, "tree:r-s1-review1", st.Question.Key)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "uncommitted changes")
		assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
		assert.Empty(t, f.committed)
		f.paths = nil // the owner cleans the tree
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Done, st.Status)
		// The dispatch's own tree-moved question is not asked again on this pass
		// (the owner cleaned the tree, so the check passes), and Escalated counts
		// the questions a pass asks: only the judged one.
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "the judged question")
	})
	t.Run("stop stops", func(t *testing.T) {
		st, f, _ := parked(t)
		require.NoError(t, st.Answer("stop", "m", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Stopped, st.Status)
	})
}

// A manager step that commits (its git guard bypassed, spec §5) moves HEAD
// under the engine: the engine takes none of it silently, and neither checks
// nor commits a plan edit beside it; continue takes the new HEAD as the head.
func TestRun_AManagerStepThatMovesHeadAsksTreeMoved(t *testing.T) {
	parked := func(t *testing.T, touch ...string) (*State, *fakeFX, string) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = touch
		f.mgrCommits[ctxKey+":1"] = true
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 1)
		assert.Equal(t, "tree:"+runs[0], st.Question.Key)
		assert.Equal(t, KindTreeMoved, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "HEAD moved from h0 to h1")
		assert.Zero(t, f.checks)
		assert.Empty(t, f.committed)
		return st, f, runs[0]
	}
	t.Run("with a plan edit open beside it", func(t *testing.T) {
		parked(t, "p.md") // the plan is neither checked nor committed on top of the manager's commit
	})
	t.Run("continue takes the new HEAD", func(t *testing.T) {
		st, f, _ := parked(t)
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		drive(t, st, f, nil) // the next dispatch's tree check passes at h1
		assert.Equal(t, Done, st.Status)
		assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
	})
	t.Run("stop stops", func(t *testing.T) {
		st, f, _ := parked(t)
		require.NoError(t, st.Answer("stop", "m", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Stopped, st.Status)
	})
}

// An answer the question's kind refuses is never recorded as the answer,
// whatever else the step did: when the step also moved HEAD or changed a
// stray path and the owner answers continue on the tree-moved card, the
// refusal is still the attempt's problem, as on the ordinary path (a second
// attempt, then a park), and the plan edit beside it is open as there.
func TestRun_ARefusedAnswerSurvivesATreeMovedContinue(t *testing.T) {
	answersTo := func(st *State, key string) []string {
		var out []string
		for _, a := range st.Answers {
			if a.Key == key {
				out = append(out, a.Answer)
			}
		}
		return out
	}
	for _, c := range []struct {
		name      string
		touch     []string
		moves     bool
		afterward []string // the paths the owner leaves dirty when they continue
		committed []string
	}{
		{"HEAD moved", nil, true, nil, nil},
		{"a stray path", []string{"main.go"}, false, nil, nil},
		{"a plan edit beside the stray path is carried and committed with the second answer", []string{"p.md", "main.go"}, false, []string{"p.md"}, []string{"p.md"}},
	} {
		t.Run(c.name+": the second attempt answers", func(t *testing.T) {
			st, f := ctxRun()
			f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: blue")}
			f.touch[ctxKey+":1"] = c.touch
			f.mgrCommits[ctxKey+":1"] = c.moves
			require.NoError(t, runSettled(st, f))
			require.Equal(t, Parked, st.Status)
			require.Equal(t, KindTreeMoved, st.Question.Kind)
			require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
			f.paths = slices.Clone(c.afterward) // the owner cleans the stray paths
			drive(t, st, f, nil)
			assert.Equal(t, Done, st.Status)
			runs := f.managerRuns()
			require.Len(t, runs, 2, "the refused answer goes back to the manager")
			assert.Contains(t, f.mgrBriefs[runs[1]], "## Your last attempt failed")
			assert.Contains(t, f.mgrBriefs[runs[1]], `a needs-context question doesn't take "retry"`)
			assert.Contains(t, f.calls, "resume r-s1-dev1 blue")
			assert.NotContains(t, f.calls, "resume r-s1-dev1 retry")
			got := answersTo(st, ctxKey) // the owner's tree-moved answer is another key's
			require.Len(t, got, 1, "only the answer the kind takes is recorded")
			assert.Equal(t, "blue", got[0])
			assert.Equal(t, c.committed, f.committed)
			assert.Empty(t, f.dropped)
		})
	}
	t.Run("a second refusal parks and drops the plan edit", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: retry"), mgrSays("ANSWER: retry")}
		f.touch[ctxKey+":1"] = []string{"p.md", "main.go"}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, KindTreeMoved, st.Question.Kind)
		require.NoError(t, st.Answer("continue", "m", FromOwner, ""))
		f.paths = []string{"p.md"} // the owner cleans main.go
		require.NoError(t, runSettled(st, f))
		runs := f.managerRuns()
		require.Len(t, runs, 2, "the refused answer goes back once")
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, ctxKey, st.Question.Key, "parked on the judged question, not on a recorded answer")
		assert.Equal(t, KindNeedsContext, st.Question.Kind)
		assert.Contains(t, st.Question.Reading, `a needs-context question doesn't take "retry"`)
		assert.Equal(t, []string{runs[1]}, f.dropped, "the carried plan edit is dropped with the card")
		assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
		assert.Empty(t, f.committed)
		assert.Empty(t, answersTo(st, ctxKey), "no answer is recorded for the judged question")
		assert.NotContains(t, f.calls, "resume r-s1-dev1 retry")
	})
}

// A plan edit that fails check-plan, or changes the stories, goes back to
// the manager once with the failure; a second failure parks with the
// rejected edit saved and dropped.
func TestRun_AFailingPlanEditGoesBackOnce(t *testing.T) {
	const fail = "FAIL: Story 1 has no Verify line"
	t.Run("the second attempt fixes it", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue"), mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.checkFails = []string{fail}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 2)
		assert.Contains(t, f.mgrBriefs[runs[1]], "check-plan fails on the plan:\n"+fail)
		assert.Equal(t, []string{"p.md"}, f.committed, "the fixed plan is committed once, though the second step did not touch it")
		assert.Empty(t, f.dropped)
	})
	for _, c := range []struct {
		name, reading string
		setup         func(f *fakeFX)
	}{
		{"check-plan fails twice", "check-plan fails on the plan:\n" + fail, func(f *fakeFX) { f.checkFails = []string{fail, fail} }},
		{"the story list changes", "the plan's story list changed: ", func(f *fakeFX) {
			f.fresh = []Story{{ID: "9", Line: 100, End: 199, Developer: "intermediate-dev", Tier: "deep"}}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f := ctxRun()
			f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue"), mgrSays("ANSWER: blue")}
			f.touch[ctxKey+":1"] = []string{"p.md"}
			c.setup(f)
			require.NoError(t, runSettled(st, f))
			require.Equal(t, Parked, st.Status)
			runs := f.managerRuns()
			require.Len(t, runs, 2)
			assert.Contains(t, f.mgrBriefs[runs[1]], "## Your last attempt failed")
			assert.Equal(t, []string{runs[1]}, f.dropped, "the rejected edit is dropped once, by the last step's name")
			assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
			assert.Equal(t, []string{"/reports/r-s1-dev1", "/drops/" + runs[1] + "/rejected-plan.diff"}, st.Question.Paths)
			assert.Contains(t, st.Question.Reading, c.reading)
			assert.Equal(t, "blue", st.Question.Recommend, "the manager's answer is the card's recommendation")
			assert.Empty(t, f.committed)
			drive(t, st, f, map[string]string{ctxKey: "blue"})
			assert.Equal(t, Done, st.Status)
		})
	}
}

// An answer the question's kind refuses is a failed attempt like a failed
// check, and the plan edit beside it is committed with no answer: the edit
// stays open, carried to the next attempt or dropped with the card.
func TestRun_ARefusedAnswersPlanEditIsNotCommitted(t *testing.T) {
	t.Run("the second attempt answers, and the carried edit is committed then", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: accept"), mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"p.md"}, f.committed, "committed once, with the answer that was kept")
		assert.Equal(t, 1, f.checks, "the first attempt's refused answer ends it before check-plan")
		assert.Empty(t, f.dropped)
		require.Len(t, st.Answers, 1)
		assert.Equal(t, "blue", st.Answers[0].Answer)
	})
	t.Run("a second refusal parks and drops the edit", func(t *testing.T) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: accept"), mgrSays("ANSWER: retry")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		runs := f.managerRuns()
		require.Len(t, runs, 2)
		assert.Equal(t, []string{runs[1]}, f.dropped)
		assert.Empty(t, f.committed)
		assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
		assert.Equal(t, []string{"/reports/r-s1-dev1", "/drops/" + runs[1] + "/rejected-plan.diff"}, st.Question.Paths)
		assert.Contains(t, st.Question.Reading, `a needs-context question doesn't take "retry"`)
		assert.Zero(t, f.checks)
	})
}

// A restart at every save of the "check-plan fails twice" run: the rejected
// edit is saved once and kept. DropPlanEdit may run again for the same step
// after a crash between the drop and its memo, and by the Effects contract a
// plan already back at HEAD keeps the diff it wrote.
func TestRun_ARejectedPlanEditSurvivesARestartAtEverySave(t *testing.T) {
	script := func() (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue"), mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.checkFail = "FAIL: Story 1 has no Verify line"
		return st, f
	}
	st, f := script()
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	runs := f.managerRuns()
	require.Len(t, runs, 2)
	require.NotEmpty(t, f.diffs[runs[1]], "the edit is saved")
	wantPaths := slices.Clone(st.Question.Paths)
	total := f.saves
	for k := 1; k <= total; k++ {
		t.Run(fmt.Sprintf("a crash at save %d", k), func(t *testing.T) {
			st, f := script()
			f.failAt = k
			err := runSettled(st, f)
			for err != nil {
				require.ErrorIs(t, err, errCrash)
				if f.saved != nil {
					st = clone(f.saved) // the engine restarts from the file
				} else {
					st, _ = script()
				}
				err = runSettled(st, f)
			}
			require.Equal(t, Parked, st.Status)
			assert.Equal(t, wantPaths, st.Question.Paths)
			assert.NotEmpty(t, f.diffs[runs[1]], "the saved diff the card points at survives every crash")
			assert.NotContains(t, f.paths, "p.md", "the plan is back at HEAD")
			assert.Empty(t, f.committed)
			assert.Len(t, f.managerRuns(), 2, "two attempts, however many restarts")
		})
	}
}

// A commit a hook refuses asks commit-failed, which takes retry or stop.
func TestRun_AHookRefusingThePlanCommit(t *testing.T) {
	parked := func(t *testing.T) (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		f.refuse["p.md"] = 1
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, "commit:plan:"+ctxKey+":1", st.Question.Key)
		assert.Equal(t, KindCommitFailed, st.Question.Kind)
		assert.Contains(t, st.Question.Text, "hook: no")
		assert.Contains(t, st.Question.Text, "p.md")
		assert.Empty(t, f.committed)
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "the judged question is counted once, the nested commit-failed not again")
		return st, f
	}
	t.Run("retry commits again", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("retry", "", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Done, st.Status)
		assert.Equal(t, 1, st.Stories[0].Row.Escalated, "and the same on the pass that replays it")
		assert.Equal(t, []string{"p.md"}, f.committed)
		assert.Len(t, f.managerRuns(), 1, "the judged question is not asked again")
	})
	t.Run("stop stops", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("stop", "", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Equal(t, Stopped, st.Status)
		assert.Empty(t, f.committed)
	})
	t.Run("a second refusal asks again under its own key", func(t *testing.T) {
		st, f := parked(t)
		f.refuse["p.md"] = 1
		require.NoError(t, st.Answer("retry", "", FromOwner, ""))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, "commit:plan:"+ctxKey+":2", st.Question.Key, "a memoised retry never answers the next refusal")
	})
}

// The manager's AMEND: is recorded in the spec's answers and committed, and
// the commit is the run's head.
func TestRun_AnAnswerWithAnAmendmentIsRecordedInTheSpec(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue", "AMEND: The colour is blue.")}
	drive(t, st, f, nil) // a tree-moved question fails the test: the commit is the run's head
	require.Equal(t, Done, st.Status)
	assert.Equal(t, []string{"- " + ctxKey + " (needs-context, Story 1): Which colour? -- manager: The colour is blue."}, f.specLines)
	assert.Equal(t, []string{"s.md"}, f.committed)
	assert.Equal(t, []string{"docs(flow): record the answer to " + ctxKey + " in the spec"}, f.subjects)
	runs := f.managerRuns()
	require.Len(t, runs, 1)
	assert.Contains(t, f.mgrBriefs[runs[0]], "None yet.")
}

// The owner's answer to a managed kind is appended to the spec and committed
// on the pass that reads it, once, however many passes replay it; an answer
// from the spec, or to a kind the manager is not asked, is not.
func TestRun_TheOwnersAnswerIsRecordedInTheSpec(t *testing.T) {
	parked := func(t *testing.T) (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("OWNER: Which tint is it?", "READING: Blue once, teal once.", "RECOMMEND: blue")}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Empty(t, f.specLines, "nothing is recorded before the owner answers")
		return st, f
	}
	t.Run("the owner's", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("teal", "", FromOwner, ""))
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"- " + ctxKey + " (needs-context, Story 1): Which colour? -- owner: teal"}, f.specLines)
		assert.Equal(t, []string{"s.md"}, f.committed)
		assert.Len(t, f.managerRuns(), 1)
		st.Status, st.End = Running, ""
		require.NoError(t, runSettled(st, f)) // a replay of the whole run
		assert.Equal(t, Done, st.Status)
		assert.Len(t, f.specLines, 1, "appended once")
		assert.Equal(t, []string{"s.md"}, f.committed, "committed once")
	})
	t.Run("one the manager was never asked", func(t *testing.T) {
		st, f := parked(t)
		for k := range st.Memo { // a run from a build before the judge
			if strings.HasPrefix(k, "mgrdirty:") {
				delete(st.Memo, k)
			}
		}
		require.NoError(t, st.Answer("teal", "", FromOwner, ""))
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Empty(t, f.specLines)
		assert.Empty(t, f.committed)
	})
	t.Run("one from the spec", func(t *testing.T) {
		st, f := parked(t)
		require.NoError(t, st.Answer("teal", "m", FromSpec, ""))
		drive(t, st, f, nil)
		require.Equal(t, Done, st.Status)
		assert.Empty(t, f.specLines)
		assert.Empty(t, f.committed)
	})
	t.Run("a kind the manager is not asked", func(t *testing.T) {
		f := newFake()
		f.head = 3
		st := newState(story("1", "intermediate-dev"))
		require.NoError(t, runSettled(st, f))
		require.Equal(t, KindTreeMoved, st.Question.Kind)
		require.NoError(t, st.Answer("continue", "", FromOwner, ""))
		drive(t, st, f, nil)
		assert.Empty(t, f.specLines)
	})
}

// A hook refusing the spec's commit asks commit-failed too; the manager's
// answer is recorded once it is committed.
func TestRun_AHookRefusingTheSpecCommit(t *testing.T) {
	st, f := ctxRun()
	f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue", "AMEND: The colour is blue.")}
	f.refuse["s.md"] = 1
	require.NoError(t, runSettled(st, f))
	require.Equal(t, Parked, st.Status)
	assert.Equal(t, "commit:spec:"+ctxKey+":1", st.Question.Key)
	assert.Equal(t, KindCommitFailed, st.Question.Kind)
	assert.Empty(t, st.Answers, "the answer is recorded once the spec holds it")
	require.NoError(t, st.Answer("retry", "", FromOwner, ""))
	drive(t, st, f, nil)
	require.Equal(t, Done, st.Status)
	assert.Equal(t, []string{"s.md"}, f.committed)
	assert.Len(t, f.specLines, 1)
	assert.Len(t, f.managerRuns(), 1)
	assert.Equal(t, FromManager, st.Answers[len(st.Answers)-1].From)
}

// A restart at every save of a manager's step that edits the plan and
// amends the spec submits and commits each once: every stage of an attempt
// is memoized before the next runs (spec §4, §5).
func TestRun_AManagersStepsReplayAtEverySave(t *testing.T) {
	script := func() (*State, *fakeFX) {
		st, f := ctxRun()
		f.mgrScript[ctxKey] = []Report{mgrSays("ANSWER: blue", "AMEND: The colour is blue.")}
		f.touch[ctxKey+":1"] = []string{"p.md"}
		return st, f
	}
	st, f := script()
	drive(t, st, f, nil)
	require.Equal(t, Done, st.Status)
	require.Equal(t, []string{"p.md", "s.md"}, f.committed)
	want := f.submits()
	slices.Sort(want)
	wantHead := f.head
	for k := 1; k <= f.saves; k++ {
		t.Run(fmt.Sprintf("a crash at save %d", k), func(t *testing.T) {
			st, f := script()
			f.failAt = k
			err := runSettled(st, f)
			for err != nil {
				require.ErrorIs(t, err, errCrash)
				if f.saved != nil {
					st = clone(f.saved) // the engine restarts from the file
				} else {
					st, _ = script()
				}
				err = runSettled(st, f)
			}
			require.Equal(t, Done, st.Status)
			assert.Equal(t, []string{"p.md", "s.md"}, f.committed, "each committed once")
			assert.Len(t, f.specLines, 1)
			assert.Equal(t, wantHead, f.head)
			got := f.submits()
			slices.Sort(got)
			assert.Equal(t, want, got)
			assert.Len(t, st.Answers, 1)
		})
	}
}

// A manager step that ends at its turn cap is resumed before it counts as
// unfinished: the judge resumes it with "continue", up to flowcore's
// ManagerContinues times, each with a text of its own.
func TestRun_AManagerAtItsTurnCapIsResumed(t *testing.T) {
	first := "Continue from where you stopped, and end with your report."
	t.Run("and its report is the judgement", func(t *testing.T) {
		st, f := ctxRun()
		name := mgrName(st, f, "1", ctxKey, 1)
		f.mgrScript[ctxKey] = []Report{{Status: "TURN_CAP"}}
		f.resumes[name] = []Report{mgrSays("ANSWER: blue")}
		drive(t, st, f, nil) // a question that parks fails the test
		require.Equal(t, Done, st.Status)
		assert.Equal(t, []string{"resume " + name + " " + first}, f.resumesOf(name))
		assert.Equal(t, []string{name}, f.managerRuns(), "no second attempt: the stop was no failed judgement")
		require.Len(t, st.Answers, 1)
		assert.Equal(t, "blue", st.Answers[0].Answer)
		assert.Equal(t, FromManager, st.Answers[0].From)
	})
	t.Run("twice at most, and then the owner", func(t *testing.T) {
		st, f := ctxRun()
		name := mgrName(st, f, "1", ctxKey, 1)
		f.mgrScript[ctxKey] = []Report{{Status: "TURN_CAP"}}
		f.resumes[name] = []Report{{Status: "TURN_CAP"}, {Status: "TURN_CAP"}, mgrSays("ANSWER: blue")}
		require.NoError(t, runSettled(st, f))
		require.Equal(t, Parked, st.Status)
		assert.Equal(t, ctxKey, st.Question.Key)
		assert.Equal(t, "the manager's run did not finish: it reported TURN_CAP", st.Question.Reading)
		assert.Equal(t, []string{"resume " + name + " " + first, "resume " + name + " " + first + " (continue 2 of 2)"}, f.resumesOf(name))
		drive(t, st, f, map[string]string{ctxKey: "blue"})
		assert.Equal(t, Done, st.Status)
		assert.Len(t, f.resumesOf(name), 2, "the replay resumes nothing again")
	})
}
