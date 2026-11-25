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
