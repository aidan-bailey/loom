package flowrun

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
)

// The kinds' table and the records live in flowcore (its tests are the
// table's); these pin that flowrun's names are the core's, since every
// importer of the old names reads them through here.
func TestAliases_AreTheCores(t *testing.T) {
	assert.Equal(t, flowcore.KindLane, KindLane)
	assert.Equal(t, flowcore.KindCommitFailed, KindCommitFailed)
	assert.Equal(t, flowcore.WordRedo, WordRedo)
	assert.Equal(t, flowcore.Running, Running)
	assert.Equal(t, flowcore.FromManager, FromManager)
	assert.Equal(t, flowcore.AgentAPIError, AgentAPIError)
	assert.Equal(t, flowcore.LimitWaitWithin, LimitWaitWithin)
	var q flowcore.Question = Question{Key: "k"}
	assert.Equal(t, "k", q.Key)
}

func TestForwarders_ForwardToTheCore(t *testing.T) {
	assert.Equal(t, "a decision, retry, accept or stop", Takes(KindGateFailure))
	assert.True(t, Managed(KindGateFailure))
	assert.False(t, Managed(KindLane), "a lane question is the owner's alone")
	word, err := CheckAnswer(KindLane, "redo")
	assert.NoError(t, err)
	assert.Equal(t, "redo", word)
	words, text := AnswerForm(KindTreeMoved)
	assert.Equal(t, []string{"continue", "stop"}, words)
	assert.False(t, text)
	v, err := ParseVerdict("ANSWER: blue\nSTATUS: DONE")
	assert.NoError(t, err)
	assert.Equal(t, "blue", v.Answer)
	v2, ok := TagLine("**PLAN:** the loop", "PLAN:")
	assert.True(t, ok)
	assert.Equal(t, "the loop", v2)
	assert.True(t, ScrubbedVar("CLAUDECODE"))
	assert.False(t, Ended(Running))
	assert.True(t, Ended(Cancelled))
}

func TestStateAnswer_IsTheCommons(t *testing.T) {
	st := &State{Common: Common{Status: Parked, Question: &Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}}}
	assert.Error(t, st.Answer("Blue.", "m", "someone", ""), "only spec, owner or manager")
	assert.NoError(t, st.Answer(" Blue.\n", "m", FromOwner, ""))
	assert.Equal(t, Running, st.Status)
	assert.Equal(t, []string{"m"}, st.Managers)
	assert.JSONEq(t, `"Blue."`, string(st.Memo["q:k"]))
}
