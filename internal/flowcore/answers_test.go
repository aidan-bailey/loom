package flowcore

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckAnswer(t *testing.T) {
	takes := map[string][]string{
		KindNeedsContext:  {"text"},
		KindBlocked:       {"text", WordStop},
		KindDesignFinding: {"text", WordAccept, WordStop},
		KindPremiseDesign: {"text", WordStop},
		KindUnresolved:    {"text", WordAccept, WordStop},
		KindGateFailure:   {"text", WordRetry, WordAccept, WordStop},
		KindAgentFailed:   {"text", WordRetry, WordStop},
		KindTreeMoved:     {WordContinue, WordStop},
		KindDocsStrayed:   {"text", WordAccept, WordStop},
		KindUsageLimit:    {WordWait, WordStop},
	}
	for kind, ok := range takes {
		for _, answer := range []string{"Use the cache.", WordStop, WordAccept, WordRetry, WordContinue, WordWait} {
			want := answer
			if answer == "Use the cache." {
				want = "text"
			}
			word, err := CheckAnswer(kind, "  "+answer+"\n")
			if !contains(ok, want) {
				assert.Error(t, err, "%s takes no %q", kind, answer)
				continue
			}
			if assert.NoError(t, err, "%s takes %q", kind, answer) && want != "text" {
				assert.Equal(t, answer, word)
			} else {
				assert.Empty(t, word)
			}
		}
	}
	_, err := CheckAnswer(KindBlocked, " ")
	assert.ErrorContains(t, err, "empty")
	_, err = CheckAnswer("nope", "x")
	assert.ErrorContains(t, err, "unknown question kind")
	_, err = CheckAnswer(KindNeedsContext, "accept")
	assert.ErrorContains(t, err, `doesn't take "accept"; it takes an answer`)
}

func TestTakes(t *testing.T) {
	assert.Equal(t, "an answer", Takes(KindNeedsContext))
	assert.Equal(t, "a decision or stop", Takes(KindBlocked))
	assert.Equal(t, "a decision, retry, accept or stop", Takes(KindGateFailure))
	assert.Equal(t, "continue or stop", Takes(KindTreeMoved))
	assert.Equal(t, "a decision, retry or stop", Takes(KindAgentFailed))
	assert.Equal(t, "a decision, accept or stop", Takes(KindDocsStrayed))
	assert.Equal(t, "wait or stop", Takes(KindUsageLimit))
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestCommonAnswer_RecordsWhereTheAnswerCameFrom(t *testing.T) {
	st := &Common{Status: Parked, Question: &Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}}
	assert.Error(t, st.Answer("Blue.", "m", "someone", ""), "only spec, owner or manager")
	assert.Equal(t, Parked, st.Status, "a refused answer changes nothing")
	assert.NoError(t, st.Answer(" Blue.\n", "m", FromOwner, ""))
	assert.Equal(t, []Answer{{Question: Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}, Answer: "Blue.", Session: "m", From: FromOwner}}, st.Answers)
	assert.Equal(t, Running, st.Status)
	assert.Equal(t, []string{"m"}, st.Managers)
	assert.Error(t, st.Answer("again", "m", FromSpec, ""), "no open question")
}

func TestCommonAnswer_AcceptsTheManager(t *testing.T) {
	st := &Common{Status: Parked, Question: &Question{Key: "k", Kind: KindNeedsContext, Text: "Which?"}}
	assert.NoError(t, st.Answer("Blue.", "", FromManager, ""))
	if assert.Len(t, st.Answers, 1) {
		assert.Equal(t, FromManager, st.Answers[0].From)
	}
	assert.Empty(t, st.Managers, "the engine's judge is no session")
	assert.Equal(t, Running, st.Status)
}

func TestCheckAnswer_CommitFailed(t *testing.T) {
	for answer, ok := range map[string]bool{"retry": true, "stop": true, "continue": false, "accept": false, "Fix the hook.": false} {
		_, err := CheckAnswer(KindCommitFailed, answer)
		assert.Equal(t, ok, err == nil, answer)
	}
	assert.Equal(t, "retry or stop", Takes(KindCommitFailed))
}

func TestAnswerForm(t *testing.T) {
	words, text := AnswerForm(KindGateFailure)
	assert.Equal(t, []string{WordRetry, WordAccept, WordStop}, words, "in the order takes lists them")
	assert.True(t, text)
	words, text = AnswerForm(KindTreeMoved)
	assert.Equal(t, []string{WordContinue, WordStop}, words)
	assert.False(t, text)
	words, text = AnswerForm(KindNeedsContext)
	assert.Empty(t, words)
	assert.True(t, text)
	words, text = AnswerForm(KindCommitFailed)
	assert.Equal(t, []string{WordRetry, WordStop}, words)
	assert.False(t, text)
	words, text = AnswerForm("nope")
	assert.Nil(t, words)
	assert.True(t, text, "an unknown kind takes text")
	words, _ = AnswerForm(KindGateFailure)
	words[0] = "changed"
	again, _ := AnswerForm(KindGateFailure)
	assert.Equal(t, WordRetry, again[0], "the words are a copy")
}

func TestManaged(t *testing.T) {
	for _, kind := range []string{KindNeedsContext, KindBlocked, KindDesignFinding, KindPremiseDesign, KindUnresolved, KindGateFailure, KindAgentFailed, KindDocsStrayed} {
		assert.True(t, Managed(kind), kind)
	}
	for _, kind := range []string{KindTreeMoved, KindUsageLimit, KindLane, KindCommitFailed, "nope"} {
		assert.False(t, Managed(kind), kind)
	}
}
