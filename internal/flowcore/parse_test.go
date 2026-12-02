package flowcore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTagLine(t *testing.T) {
	for _, c := range []struct{ line, value string }{
		{"PLAN: the loop", "the loop"},
		{"  PLAN:   the loop  ", "the loop"},
		{"PLAN:", ""},
		{"PLAN: fails the plan's own `a_row_too_wide`", "fails the plan's own `a_row_too_wide`"},
		{"PLAN: `snapshot` builds the footer", "`snapshot` builds the footer"},
		{"PLAN: `a` and `b`", "`a` and `b`"},
		{"**PLAN:** the loop", "the loop"},
		{"`PLAN:` the loop", "the loop"},
		{"**`PLAN:`** the loop", "the loop"},
		{"**PLAN: the loop**", "the loop"},
		{"`PLAN: the loop`", "the loop"},
		{"**PLAN: uses `foo`**", "uses `foo`"},
		{"PLAN: `the whole value`", "the whole value"},
		{"PLAN: **the whole value**", "the whole value"},
		{"PLAN: **", "**"},
		{"PLAN: `", "`"},
		{"**PLAN:**", ""},
	} {
		v, ok := TagLine(c.line, "PLAN:")
		assert.True(t, ok, "%q", c.line)
		assert.Equal(t, c.value, v, "%q", c.line)
	}
	for _, line := range []string{"the PLAN: here", "PLANS: x", "- PLAN: a list item", ""} {
		_, ok := TagLine(line, "PLAN:")
		assert.False(t, ok, "%q", line)
	}
}

func TestPremiseGroups(t *testing.T) {
	out := "plan_premises: p.md against the tree at abc\n" +
		"Preamble (plan:1): 2 premises, 1 flagged\n  plan:3  missing  x\n  ok held\n" +
		"Story 1 (plan:10): 4 premises, 0 flagged\n  ok a\n" +
		"Story 2 (plan:20): 4 premises, 1 flagged\n  plan:22  stale  y\n" +
		"Story 3 (plan:30): 4 premises, 1 flagged\n  plan:31  clash  z\n" +
		"Story 4 (plan:40): 4 premises, 1 flagged\n  plan:41  missing  w\n" +
		"Story 5 (plan:50): 4 premises, 2 flagged\n  plan:51  missing  v\n  plan:52  missing  u\n" +
		"7 of 22 premises flagged. Not flagged: 0.\nSend the flagged lines to premise-check.\n"
	groups := PremiseGroups(out, 3)
	require.Len(t, groups, 2)
	assert.Equal(t, []string{"preamble", "2", "3"}, groups[0].Stories)
	assert.Equal(t, "Preamble (plan:1): 2 premises, 1 flagged\n  plan:3  missing  x\nStory 2 (plan:20): 4 premises, 1 flagged\n  plan:22  stale  y\n"+
		"Story 3 (plan:30): 4 premises, 1 flagged\n  plan:31  clash  z\n", groups[0].Text)
	assert.Equal(t, []string{"4", "5"}, groups[1].Stories)
	assert.Contains(t, groups[1].Text, "plan:52  missing  u")
	assert.NotContains(t, groups[1].Text, "premises flagged")
	assert.Empty(t, PremiseGroups("", 3))
}

func TestPremiseVerdicts(t *testing.T) {
	got := PremiseVerdicts("plan:22 | STALE | DESIGN | y.go:4 | the type changed\n`plan:31 | HOLDS | - | z.go:1 |`\nnoise\n4 flags: 1 hold\n")
	require.Len(t, got, 2)
	assert.Equal(t, PremiseVerdict{Line: 22, Verdict: "STALE", Class: "DESIGN", Fix: "the type changed", Text: "plan:22 | STALE | DESIGN | y.go:4 | the type changed"}, got[0])
	assert.Equal(t, "HOLDS", got[1].Verdict)
	assert.Equal(t, "-", got[1].Class)
}

func TestParseVerdict(t *testing.T) {
	settle := []string{"SETTLED:", "CLOSE:"}
	for _, c := range []struct {
		name, report string
		tags         []string
		want         Verdict
		err          string
	}{
		{"an answer", "ANSWER: blue\nSTATUS: DONE", nil, Verdict{Answer: "blue"}, ""},
		{"an answer with its amendment, in bold", "Thinking it over.\n**ANSWER:** accept\nAMEND: The tint is accepted.\nSTATUS: DONE", nil,
			Verdict{Answer: "accept", Amend: "The tint is accepted."}, ""},
		{"an owner question", "OWNER: Which tint is it?\nREADING: The spec says blue once and teal once.\nRECOMMEND: blue\nSTATUS: DONE", nil,
			Verdict{Ask: "Which tint is it?", Reading: "The spec says blue once and teal once.", Recommend: "blue"}, ""},
		{"an owner line with no text still hands the question over", "OWNER:\nSTATUS: DONE", nil, Verdict{}, ""},
		{"neither", "I think it is blue.\nSTATUS: DONE", nil, Verdict{}, "neither an ANSWER: nor an OWNER: line"},
		{"both", "ANSWER: blue\nOWNER: Which tint?\nSTATUS: DONE", nil, Verdict{}, "both an ANSWER: and an OWNER: line"},
		{"an empty answer", "ANSWER:\nSTATUS: DONE", nil, Verdict{}, "its ANSWER: line is empty"},
		{"two answers", "ANSWER: blue\nANSWER: teal\nSTATUS: DONE", nil, Verdict{}, "more than one ANSWER: line"},
		{"the host's tagged lines are kept in order, bold or not, with an empty value as the bare tag",
			"SETTLED: K1: split the names\nThinking.\n**CLOSE:** K2: it is wrong\nSETTLED:\nANSWER: go\nSTATUS: DONE", settle,
			Verdict{Answer: "go", Lines: []string{"SETTLED: K1: split the names", "CLOSE: K2: it is wrong", "SETTLED:"}}, ""},
		{"a tag the host did not name is not kept", "SETTLED: K1: split\nANSWER: go\nSTATUS: DONE", nil, Verdict{Answer: "go"}, ""},
		{"the verdict's own tags are never lines, whatever the host names", "ANSWER: blue\nSTATUS: DONE", []string{"ANSWER:"}, Verdict{Answer: "blue"}, ""},
		{"tagged lines do not make a report an answer", "SETTLED: K1: split\nSTATUS: DONE", settle, Verdict{}, "neither an ANSWER: nor an OWNER: line"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseVerdict(c.report, c.tags)
			if c.err != "" {
				assert.ErrorContains(t, err, c.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestParseVerdict_ContextAndOptions(t *testing.T) {
	v, err := ParseVerdict("OWNER: which?\nCONTEXT: S2's check failed on a renamed field.\nREADING: silent\nOPTION: rename it back — keeps the contract; one fixer\nOPTION: keep the new name -- the contract changes\nRECOMMEND: rename it back\nSTATUS: DONE", nil)
	require.NoError(t, err)
	assert.Equal(t, "S2's check failed on a renamed field.", v.Context)
	assert.Equal(t, []Option{{Answer: "rename it back", Note: "keeps the contract; one fixer"}, {Answer: "keep the new name", Note: "the contract changes"}}, v.Options)
	assert.Equal(t, "rename it back", v.Recommend)
}

func TestParseVerdict_AReportWithoutTheNewLinesReadsAsBefore(t *testing.T) {
	v, err := ParseVerdict("OWNER: which?\nREADING: silent\nRECOMMEND: blue\nSTATUS: DONE", nil)
	require.NoError(t, err)
	assert.Empty(t, v.Context)
	assert.Nil(t, v.Options)
	assert.Equal(t, "which?", v.Ask)
}

func TestParseOption_NoSeparatorIsAllAnswer(t *testing.T) {
	assert.Equal(t, Option{Answer: "accept"}, ParseOption("accept"))
	assert.Equal(t, Option{Answer: "a", Note: "b — c"}, ParseOption("a — b — c"), "only the first separator splits")
	assert.Equal(t, Option{Answer: "x-y", Note: "z"}, ParseOption("  x-y  --  z "))
}

func TestOptions_AreBoundedInCountAndSize(t *testing.T) {
	var b strings.Builder
	b.WriteString("OWNER: which?\nOPTION: " + strings.Repeat("y", OptionMax) + " — too long to be a button\n")
	for i := range OptionsMax + 2 {
		fmt.Fprintf(&b, "OPTION: a%d — n\n", i)
	}
	report := b.String() + "STATUS: DONE"
	v, err := ParseVerdict(report, nil)
	require.NoError(t, err)
	require.Len(t, v.Options, OptionsMax, "a manager's options are capped")
	assert.Equal(t, "a0", v.Options[0].Answer, "an option over the size bound is dropped, not cut")

	_, opts := ReadReply(report)
	require.Len(t, opts, OptionsMax)
	assert.Equal(t, "a0", opts[0].Answer)
}
