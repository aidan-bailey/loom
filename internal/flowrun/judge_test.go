package flowrun

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
