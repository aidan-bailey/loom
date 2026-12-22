package flowdraft

import (
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
)

func docState() *State {
	st := &State{Common: flowcore.Common{ID: "p-draft", Status: flowcore.Running, Plan: "docs/plans/p.md", Base: "abc1234", Start: "2026-11-26T11:00:00Z", Phase: "drafting 1 of 2"}, Budget: 43}
	st.Stories = []Story{
		{ID: "1", Title: "The core", Tier: "deep", Form: "full", Effort: "xhigh", Row: Row{Drafter: "p-draft-s1-draft1", Drafted: true, Settled: 2, Findings: 1, Review: "findings", Fixer: "p-draft-s1-fix1"}},
		{ID: "2", Title: "The judge", Tier: "light", Row: Row{Review: "pending"}},
	}
	return st
}

func TestStateDoc_HasThePhaseTheStartAndTheTable(t *testing.T) {
	doc := StateDoc(docState())
	assert.Contains(t, doc, "**Phase:** drafting 1 of 2")
	assert.Contains(t, doc, "2026-11-26T11:00:00Z")
	assert.Contains(t, doc, "abc1234")
	assert.Contains(t, doc, "| Story | Tier | Form | Effort | Drafter | Settled | Findings | Plan review | Fixer |")
	assert.Contains(t, doc, "| 1 | deep | full | xhigh | p-draft-s1-draft1 | 2 | 1 | findings | p-draft-s1-fix1 |")
	assert.Contains(t, doc, "| 2 | light | full | high |  | 0 | 0 | pending |  |", "an empty form is full and an empty effort the drafter's pinned high")
	assert.NotContains(t, doc, "## Summary", "a draft still running has no summary")
	assert.NotContains(t, doc, "## Open question")
}

func TestStateDoc_NamesTheOpenQuestion(t *testing.T) {
	st := docState()
	st.Status = flowcore.Parked
	st.Question = &flowcore.Question{Key: "settle:1", Kind: flowcore.KindSettle, Story: "1", Text: "Which colour?",
		Ask: "Blue or green?", Reading: "§3 says blue", Recommend: "blue"}
	doc := StateDoc(st)
	assert.Contains(t, doc, "## Open question")
	for _, want := range []string{"settle:1", "settle", "Story 1", "Which colour?", "Blue or green?", "§3 says blue", "blue"} {
		assert.Contains(t, doc, want)
	}
}

func TestStateDoc_HoldsTheSummaryOnceTheDraftHasEnded(t *testing.T) {
	st := docState()
	st.Status = flowcore.Done
	st.Summary = Summary{Drafted: 2, USD: 20}
	doc := StateDoc(st)
	assert.Contains(t, doc, "## Summary")
	assert.True(t, strings.HasSuffix(doc, SummaryText(st)), "the document ends with the summary text, which `loom flow draft show` prints on its own")
	st.Status = flowcore.Cancelled
	assert.Contains(t, StateDoc(st), "## Summary", "a cancelled draft has ended too")
}

func TestSummaryText_SaysWhatWasDrafted(t *testing.T) {
	st := docState()
	st.Stories[1].Row.Drafted = true
	st.Summary = Summary{
		Drafted: 2,
		Sources: []SourceCount{
			{Source: SourceSkeleton, Found: 3, Closed: 1, Fixed: 2},
			{Source: SourcePremises, Found: 2, Fixed: 2},
			{Source: SourceSeams, Found: 1, Open: 1},
		},
		Reviewed: []string{"1"}, Skipped: []string{"2"},
		WaveJobs: 1,
		Dropped:  []string{"3+4"}, Open: []string{"M1"}, USD: 20,
	}
	text := SummaryText(st)
	assert.Equal(t, "Drafted 2 of 2 stories.\n"+
		"Findings: skeleton 3 found (1 closed, 2 fixed, 0 open); premises 2 found (0 closed, 2 fixed, 0 open); seams 1 found (0 closed, 0 fixed, 1 open).\n"+
		"Plan review: read Story 1; skipped Story 2.\n"+
		"Fix wave: 1 wave jobs.\n"+
		"Parallel pairs dropped: 3+4.\n"+
		"Left open by the owner: M1.\n"+
		"Cost: $20.00 against a budget of $43.\n", text)
}

func TestSummaryText_SaysNoneForWhatIsEmpty(t *testing.T) {
	st := docState()
	st.Summary = Summary{Drafted: 1, USD: 5.5}
	st.Budget = 0
	text := SummaryText(st)
	assert.Equal(t, "Drafted 1 of 2 stories.\n"+
		"Findings: none.\n"+
		"Plan review: read none; skipped none.\n"+
		"Fix wave: 0 wave jobs.\n"+
		"Parallel pairs dropped: none.\n"+
		"Left open by the owner: none.\n"+
		"Cost: $5.50.\n", text)
}

func TestSummaryText_NamesTheModelsItHasNoPriceFor(t *testing.T) {
	st := docState()
	st.Summary = Summary{USD: 20, UnpricedModels: []string{"claude-x-9"}}
	assert.Contains(t, SummaryText(st), "Cost: $20.00 (partial: no price for claude-x-9) against a budget of $43.\n")
	st.Summary.UnpricedModels = []string{}
	assert.Contains(t, SummaryText(st), "Cost: $20.00 against a budget of $43.\n")
}

func TestSummaryText_IsNeverEmpty(t *testing.T) {
	assert.NotEmpty(t, strings.TrimSpace(SummaryText(&State{})), "`loom flow draft show` prints it for every ended draft")
}

func TestSummaryText_CountsDiscussedQuestions(t *testing.T) {
	st := &State{}
	st.Answers = []flowcore.Answer{{Answer: "x", Thread: []flowcore.Turn{{Text: "a", Run: "r1"}}}, {Answer: "y", Thread: []flowcore.Turn{{Text: "b", Run: "r2"}}}}
	assert.Contains(t, SummaryText(st), "Discussed: 2 questions, 2 turns.\n")
	st.Answers = nil
	assert.NotContains(t, SummaryText(st), "Discussed:")
}
