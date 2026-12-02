package flowrun

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
)

func TestRecord(t *testing.T) {
	st, f, answers := script()
	drive(t, st, f, answers)
	st.Start, st.End = "2026-11-06T10:00:00Z", "2026-11-06T12:30:00Z"
	st.Managers = []string{"m1", "m"}
	st.Roster, st.Profile = "loom flow roster 0123456789ab", "/repo/.claude/flow.toml sha256:abcdefabcdef"
	st.DesignStage = "2 sessions, 40 minutes"
	st.Part = "2 of 3"
	st.Budget = "draft $30; run $25 (estimate 2026-11-06)"
	st.Stories[1].Form = "mechanical"
	st.Answers = append(st.Answers, Answer{Question: Question{Kind: KindBlocked, Story: "2", Text: "Which store?"}, Answer: "The cache.", From: FromOwner})
	got := Record(st, RecordInputs{
		Cost:      "COST TABLES\n<!-- agent-costs {} -->",
		Models:    map[string][]string{"m1": {"claude-opus-5-5"}},
		RosterEnd: "loom flow roster ba9876543210",
		Commits:   7,
		Head:      "h7abcdef1234",
	})
	golden(t, "record.golden", got)
}

// The Package rules line (package rules spec §2.3) follows the Engine
// line: absent when the record knows no agent run's rules.
func TestRecord_PackageRulesLine(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	st.Status = Done
	assert.NotContains(t, Record(st, RecordInputs{}), "Package rules")
	assert.Contains(t, Record(st, RecordInputs{Rules: []AgentRules{{Name: "r-s1-dev1", Role: "intermediate-dev"}}}),
		"\n- Package rules: none pre-loaded\n\n## Cost")
	got := Record(st, RecordInputs{Rules: []AgentRules{
		{Name: "r-s1-dev1", Role: "intermediate-dev", Bytes: 2048},
		{Name: "r-s1-review1", Role: "code-quality-reviewer", Bytes: 4096},
		{Name: "r-s1-docs1", Role: "doc-writer"},
	}})
	assert.Contains(t, got, "- Engine: loom flow run (flow in loom part 3b)\n"+
		"- Package rules: 2 of 3 agent runs pre-loaded rules, 3.0 KB a run, most 4.0 KB (r-s1-review1, code-quality-reviewer)\n\n## Cost")
}

// The record counts answers by source: the manager's (the engine's judge,
// and its usage-limit policy), the spec's (an older run's manager session),
// the owner's.
func TestRecord_CountsAnswersBySource(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	st.Status = Done
	st.Answers = []Answer{
		{Question: Question{Kind: KindNeedsContext, Story: "1", Text: "Which?"}, Answer: "blue", From: FromManager},
		{Question: Question{Kind: KindBlocked, Story: "1", Text: "Which store?"}, Answer: "The cache.", From: FromOwner},
		{Question: Question{Kind: KindGateFailure, Story: "1", Text: "A gate."}, Answer: "retry", From: FromSpec},
		{Question: Question{Kind: KindAgentFailed, Story: "1", Text: "Failed."}, Answer: "retry", From: FromManager},
	}
	got := Record(st, RecordInputs{})
	assert.Contains(t, got, "- Questions: 4; answered by the manager: 2; from the spec: 1; by the owner: 1.\n")
	assert.Contains(t, got, "- Asked (needs-context, Story 1): Which?\n  Answered by the manager: blue\n")
	assert.Contains(t, got, "  Answered by the owner: The cache.\n")
	assert.Contains(t, got, "  Answered from the spec: retry\n")
}

// A needs-context question a developer opens with `CONTRACT <item>:` is a
// contract mismatch, which the record counts (the brief-default spec's
// Wrong-if); another needs-context question is not one, nor is a blocked
// report whatever its text.
func TestRecord_CountsContractQuestions(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	st.Status = Done
	st.Answers = []Answer{
		{Question: Question{Kind: KindNeedsContext, Story: "1", Text: "CONTRACT `Decode`: Story 2's Decode refuses an unknown field, which the contract says it drops"}, Answer: "amend", From: FromManager},
		{Question: Question{Kind: KindNeedsContext, Story: "1", Text: "Which store?"}, Answer: "the cache", From: FromManager},
		{Question: Question{Kind: KindBlocked, Story: "1", Text: "CONTRACT `fetch`: it chowns the part"}, Answer: "adapt", From: FromOwner},
	}
	assert.Contains(t, Record(st, RecordInputs{}), "\n- Contract questions: 1.\n")
}

// The line is written with no answers at all, so a retro tells a record from
// before it by its absence.
func TestRecord_WritesTheContractLineWithNoQuestions(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	st.Status = Done
	got := Record(st, RecordInputs{})
	assert.Contains(t, got, "## Notes\n\n- Contract questions: 0.\n")
	assert.NotContains(t, got, "- Questions:")
}

func TestRecord_CountsDiscussedQuestions(t *testing.T) {
	st := newState(story("1", "intermediate-dev"))
	st.Status = Done
	st.Answers = []Answer{
		{Question: Question{Kind: KindBlocked, Story: "1", Text: "Which store?"}, Answer: "The cache.", From: FromOwner,
			Thread: []flowcore.Turn{{Text: "a", Run: "r1"}, {Text: "b", Run: "r2"}, {Text: "c", Run: "r3"}}},
		{Question: Question{Kind: KindNeedsContext, Story: "1", Text: "Which?"}, Answer: "blue", From: FromManager},
	}
	assert.Contains(t, Record(st, RecordInputs{}), "\n- Discussed: 1 question, 3 turns.\n")
	st.Answers[0].Thread = nil
	assert.NotContains(t, Record(st, RecordInputs{}), "Discussed:", "no line when nothing was discussed")
}
