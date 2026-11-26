package flowdraft

import (
	"slices"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
)

// testJM places two stories: Story 1's heading is plan line 10, its entry the
// lines 12 to 16 and its draft the lines 18 to 47; Story 2's heading is line
// 50.
var testJM = JoinMap{Stories: []Joined{
	{ID: "1", Start: 18, Lines: 30, Entry: [2]int{12, 16}},
	{ID: "2", Start: 58, Lines: 30, Entry: [2]int{52, 56}},
}}

func known(ids ...string) func(string) bool {
	return func(id string) bool { return slices.Contains(ids, id) }
}

func TestFailItem(t *testing.T) {
	assert.Equal(t, item{Severity: "FAIL", Text: "line 340: task heading outside any story: ### Task 9.9", Plan: 340},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: line 340: task heading outside any story: ### Task 9.9"), "the prefix is taken off and the plan line read")
	assert.Equal(t, item{Severity: "WARN", Text: "Story 3: line 420: `Fails without:` names x, which no test holds", Plan: 420},
		failItem("WARN", "WARN [lint] docs/plans/p.md: Story 3: line 420: `Fails without:` names x, which no test holds"), "a line beats the story the text names")
	assert.Equal(t, item{Severity: "FAIL", Text: "Story 5: lacks a thing", Story: "5"},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: Story 5: lacks a thing"), "no line: the story the text names")
	assert.Equal(t, item{Severity: "FAIL", Text: "the spec docs/s.md does not exist"},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: the spec docs/s.md does not exist"), "no line, no story")
	assert.Equal(t, item{Severity: "FAIL", Text: "the **Parallel:** pair 3+4: Story 4 must be the story right after Story 3", Parallel: true},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: the **Parallel:** pair 3+4: Story 4 must be the story right after Story 3"), "a pair is the head's, whatever stories it names")
}

func TestFailItem_ReadsALandmineMarkerAndItsTier(t *testing.T) {
	light := "Story 3 (line 340): light, but its code has os.RemoveAll( (line 400): make it deep, or name the marker in the Review line's reason"
	assert.Equal(t, item{Severity: "FAIL", Text: light, Story: "3", Tier: "light"}, failItem("FAIL", "FAIL [plan] docs/plans/p.md: "+light))
	brief := "Story 3b (line 340): brief, but its code has os.RemoveAll( (line 400): make it full, or name the marker in the Form line's reason"
	assert.Equal(t, item{Severity: "FAIL", Text: brief, Story: "3b", Tier: "brief"}, failItem("FAIL", "FAIL [plan] docs/plans/p.md: "+brief))
	mech := "Story 3 (line 340): mechanical, but its code has os.RemoveAll( (line 400): make it full, or name the marker in the Form line's reason"
	assert.Equal(t, "mechanical", failItem("FAIL", mech).Tier)
	assert.Zero(t, failItem("FAIL", "FAIL [plan] p.md: Story 3 (line 340): Developer 'x' is not one of junior-dev").Tier, "another failure that names a story and a line is not a marker")
}

func TestJoinItem(t *testing.T) {
	assert.Equal(t, item{Severity: "FAIL", Text: "S3.md holds the marker line outside a fence (plan line 5); quote it inside a fence", Story: "3", Draft: true},
		joinItem("S3.md holds the marker line outside a fence (plan line 5); quote it inside a fence"), "a draft's own failure")
	assert.Equal(t, item{Severity: "FAIL", Text: "the Story 2 entry lacks **Verify:**: an entry gives every opening line the join writes into its story", Story: "2"},
		joinItem("FAIL [join] docs/plans/p.md: the Story 2 entry lacks **Verify:**: an entry gives every opening line the join writes into its story"), "an entry's failure")
	assert.Equal(t, item{Severity: "FAIL", Text: "a draft holds the marker line outside a fence (plan line 5); quote it inside a fence"},
		joinItem("a draft holds the marker line outside a fence (plan line 5); quote it inside a fence"), "a failure that names no story is the head's")
}

func TestPremiseItem(t *testing.T) {
	assert.Equal(t, item{Severity: "COSMETIC", Text: "plan:20 | STALE | COSMETIC | a.go:7 | moved", Plan: 20},
		premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "STALE", Class: "COSMETIC", Text: "plan:20 | STALE | COSMETIC | a.go:7 | moved"}))
	assert.Equal(t, item{Severity: "DESIGN", Text: "plan:20 | CLASH | DESIGN | x", Plan: 20, Design: true},
		premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "CLASH", Class: "DESIGN", Text: "plan:20 | CLASH | DESIGN | x"}))
	unsure := premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "UNSURE", Class: "COSMETIC", Text: "plan:20 | UNSURE | COSMETIC | x"})
	assert.True(t, unsure.Design, "an UNSURE verdict is the manager's, whatever class it carries")
	assert.Equal(t, "UNSURE", unsure.Severity)
	assert.True(t, premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "STALE", Class: "-", Text: "x"}).Design, "a verdict with no class is not guessed cosmetic")
}

func TestCheckItems(t *testing.T) {
	its := checkItems("FAIL [plan] p.md: line 4: a\n\nFAIL [plan] p.md: line 9: b\n", []string{"WARN [lint] p.md: Story 1: line 20: c", " "})
	if assert.Len(t, its, 3) {
		assert.Equal(t, []string{"line 4: a", "line 9: b", "Story 1: line 20: c"}, []string{its[0].Text, its[1].Text, its[2].Text})
		assert.Equal(t, []string{"FAIL", "FAIL", "WARN"}, []string{its[0].Severity, its[1].Severity, its[2].Severity})
	}
	assert.Empty(t, checkItems("", nil))
}

func TestPlaceItem(t *testing.T) {
	for _, c := range []struct {
		name string
		it   item
		want where
	}{
		{"a line in a draft", item{Plan: 20}, where{Story: "1", Kind: placeDraft, Line: 3}},
		{"a draft's first line", item{Plan: 18}, where{Story: "1", Kind: placeDraft, Line: 1}},
		{"a draft's last line", item{Plan: 47}, where{Story: "1", Kind: placeDraft, Line: 30}},
		{"the line after a draft", item{Plan: 48}, where{Kind: placeHead}},
		{"a story's heading", item{Plan: 10}, where{Story: "1", Kind: placeEntry}},
		{"an entry's last line", item{Plan: 16}, where{Story: "1", Kind: placeEntry}},
		{"the line between an entry and its draft", item{Plan: 17}, where{Kind: placeHead}},
		{"above every story", item{Plan: 5}, where{Kind: placeHead}},
		{"the second story's entry", item{Plan: 52}, where{Story: "2", Kind: placeEntry}},
		{"no line, a story's entry", item{Story: "2"}, where{Story: "2", Kind: placeEntry}},
		{"no line, a story's draft", item{Story: "2", Draft: true}, where{Story: "2", Kind: placeDraft}},
		{"no line, no story", item{}, where{Kind: placeHead}},
		{"no line, a story the plan lacks", item{Story: "9"}, where{Kind: placeHead}},
		{"a marker", item{Story: "2", Tier: "light", Plan: 70}, where{Story: "2", Kind: placeEntry}},
		{"a marker in a story the plan lacks", item{Story: "9", Tier: "brief"}, where{Kind: placeHead}},
		{"a pair", item{Parallel: true, Plan: 20}, where{Kind: placeHead}},
	} {
		assert.Equal(t, c.want, placeItem(testJM, c.it, known("1", "2")), c.name)
	}
}
