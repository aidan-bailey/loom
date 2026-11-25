package flowrun

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseVerdict(t *testing.T) {
	for _, c := range []struct {
		name, report string
		want         Verdict
		err          string
	}{
		{"an answer", "ANSWER: blue\nSTATUS: DONE", Verdict{Answer: "blue"}, ""},
		{"an answer with its amendment, in bold", "Thinking it over.\n**ANSWER:** accept\nAMEND: The tint is accepted.\nSTATUS: DONE", Verdict{Answer: "accept", Amend: "The tint is accepted."}, ""},
		{"an owner question", "OWNER: Which tint is it?\nREADING: The spec says blue once and teal once.\nRECOMMEND: blue\nSTATUS: DONE",
			Verdict{Ask: "Which tint is it?", Reading: "The spec says blue once and teal once.", Recommend: "blue"}, ""},
		{"an owner line with no text still hands the question over", "OWNER:\nSTATUS: DONE", Verdict{}, ""},
		{"neither", "I think it is blue.\nSTATUS: DONE", Verdict{}, "neither an ANSWER: nor an OWNER: line"},
		{"both", "ANSWER: blue\nOWNER: Which tint?\nSTATUS: DONE", Verdict{}, "both an ANSWER: and an OWNER: line"},
		{"an empty answer", "ANSWER:\nSTATUS: DONE", Verdict{}, "its ANSWER: line is empty"},
		{"two answers", "ANSWER: blue\nANSWER: teal\nSTATUS: DONE", Verdict{}, "more than one ANSWER: line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseVerdict(c.report)
			if c.err != "" {
				assert.ErrorContains(t, err, c.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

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
	return (&track{engine: newEngine(st, f), cur: id}).mgrStep(key, n)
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
		Ask: "Which tint is it?", Reading: "The spec says blue once and teal once.", Recommend: "blue"}, *st.Question)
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
