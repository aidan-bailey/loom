package flowcore

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommon_AnswerMovesTheThreadIntoTheRecord(t *testing.T) {
	q := kq()
	st := &Common{Status: Parked, Question: &q, Threads: map[string][]Turn{
		"k":     {{Text: "why?", Run: "r-talk-1"}},
		"other": {{Text: "kept", Run: "r-talk-9"}},
	}}
	require.NoError(t, st.Answer("blue", "", FromOwner, ""))
	require.Len(t, st.Answers, 1)
	assert.Equal(t, []Turn{{Text: "why?", Run: "r-talk-1"}}, st.Answers[0].Thread)
	assert.NotContains(t, st.Threads, "k")
	assert.Contains(t, st.Threads, "other", "another question's thread is not this answer's")
}

func TestTurnName(t *testing.T) {
	step := MgrStep("r", "", "ctx:x:1", 2)
	hash := strings.TrimSuffix(strings.TrimPrefix(step, "r-mgr-"), "-2")
	assert.Equal(t, "r-talk-"+hash+"-2", TurnName("r", "ctx:x:1", 2))
	assert.NotEqual(t, TurnName("r", "ctx:x:1", 1), TurnName("r", "ctx:x:2", 1))
}

func TestReadReply_ProseAndOptions(t *testing.T) {
	text, opts := ReadReply("It fails because the field moved.\n\nOPTION: rename — one fixer\nSTATUS: DONE\n")
	assert.Equal(t, "It fails because the field moved.", text)
	assert.Equal(t, []Option{{Answer: "rename", Note: "one fixer"}}, opts)
}

func TestReadReply_OnlyOptions(t *testing.T) {
	text, opts := ReadReply("OPTION: accept — fine\nSTATUS: DONE")
	assert.Empty(t, text)
	assert.Equal(t, []Option{{Answer: "accept", Note: "fine"}}, opts)
}

func TestDiscussPrompt_AsksForTheStatusLine(t *testing.T) {
	p := DiscussPrompt("Why not rename it?")
	assert.Contains(t, p, "Why not rename it?")
	assert.Contains(t, p, "STATUS: DONE")
}

func TestDiscussBrief_AsksForTheStatusLine(t *testing.T) {
	q := Question{Key: "design:3", Kind: KindDesignFinding, Story: "3", Text: "A review found…", Paths: []string{"/r/report.md"},
		Ask: "Rename or keep?", Context: "S3 renamed a field.", Reading: "silent"}
	b := DiscussBrief("r", "docs/plan.md", q, "a decision, accept or stop", "- earlier answer", "Why not rename it?")
	for _, s := range []string{"r", "docs/plan.md", "design:3", KindDesignFinding, "Story: 3", "A review found…", "/r/report.md",
		"Rename or keep?", "S3 renamed a field.", "silent", "a decision, accept or stop", "- earlier answer", "Why not rename it?", "STATUS: DONE", "OPTION:"} {
		assert.Contains(t, b, s)
	}
}
