package flowcore

import (
	"encoding/json"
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

func TestQuestion_LastRoundTrips(t *testing.T) {
	out, err := json.Marshal(Question{Key: "settle:5", Kind: KindSettle, Text: "Settle.", Last: true})
	assert.NoError(t, err)
	assert.Contains(t, string(out), `"last":true`)
	var back Question
	assert.NoError(t, json.Unmarshal(out, &back))
	assert.True(t, back.Last, "the field survives a round trip")

	out, err = json.Marshal(Question{Key: "settle:1", Kind: KindSettle, Text: "Settle."})
	assert.NoError(t, err)
	assert.NotContains(t, string(out), "last", "a question that is not the last round writes no key, so a state file from before the field is unchanged")
}

func TestCheckAnswer_DraftKinds(t *testing.T) {
	cases := []struct {
		kind, answer, word string
		ok                 bool
	}{
		{KindSettle, "Cut Story 3 into two.", "", true},
		{KindSettle, WordContinue, WordContinue, true},
		{KindSettle, WordStop, WordStop, true},
		{KindSettle, WordAccept, "", false},
		{KindSettle, WordFull, "", false},
		{KindTriage, "Close R2.1; it is wrong.", "", true},
		{KindTriage, WordContinue, WordContinue, true},
		{KindTriage, WordRetry, "", false},
		{KindPlanCheck, "Move the file to Story 2's list.", "", true},
		{KindPlanCheck, WordContinue, WordContinue, true},
		{KindPlanCheck, WordAccept, "", false},
		{KindForm, WordFull, WordFull, true},
		{KindForm, WordContinue, WordContinue, true},
		{KindForm, WordStop, WordStop, true},
		{KindForm, "Its code is a table of renames.", "", true},
		{KindForm, WordRetry, "", false},
		{KindOpenFinding, WordAccept, WordAccept, true},
		{KindOpenFinding, WordStop, WordStop, true},
		{KindOpenFinding, "Keep the cap at 48 KiB.", "", true},
		{KindOpenFinding, WordContinue, "", false},
		{KindOpenFinding, WordFull, "", false},
		{KindGateFailure, WordFull, "", false},
	}
	for _, c := range cases {
		word, err := CheckAnswer(c.kind, c.answer)
		if c.ok {
			assert.NoError(t, err, "%s takes %q", c.kind, c.answer)
			assert.Equal(t, c.word, word, "%s: %q", c.kind, c.answer)
		} else {
			assert.Error(t, err, "%s takes no %q", c.kind, c.answer)
		}
	}
}

func TestTakes_DraftKinds(t *testing.T) {
	assert.Equal(t, "a decision, continue or stop", Takes(KindSettle))
	assert.Equal(t, "a decision, continue or stop", Takes(KindTriage))
	assert.Equal(t, "a decision, continue or stop", Takes(KindPlanCheck))
	assert.Equal(t, "a decision, full, continue or stop", Takes(KindForm))
	assert.Equal(t, "a decision, accept or stop", Takes(KindOpenFinding))
}

func TestAnswerForm_DraftKinds(t *testing.T) {
	for kind, want := range map[string][]string{
		KindSettle:      {WordContinue, WordStop},
		KindTriage:      {WordContinue, WordStop},
		KindPlanCheck:   {WordContinue, WordStop},
		KindForm:        {WordFull, WordContinue, WordStop},
		KindOpenFinding: {WordAccept, WordStop},
	} {
		words, text := AnswerForm(kind)
		assert.Equal(t, want, words, kind)
		assert.True(t, text, "%s takes text", kind)
	}
}

func TestManaged_StaysTheRuns(t *testing.T) {
	for _, kind := range []string{KindSettle, KindTriage, KindPlanCheck, KindForm, KindOpenFinding} {
		assert.False(t, Managed(kind), "%s is managed by the draft engine's own list, not the run's", kind)
	}
	assert.True(t, Managed(KindNeedsContext), "the run's kinds stay managed")
}

// A draft's round questions take a decision, continue or stop (form also
// full), and accept is refused with the word that means it; the run's kinds
// keep their words.
func TestCheckDraftAnswer(t *testing.T) {
	for _, kind := range []string{KindSettle, KindTriage, KindPlanCheck, KindForm, KindNeedsContext, KindPremiseDesign, KindDesignFinding} {
		for _, w := range []string{WordContinue, WordStop} {
			word, err := CheckDraftAnswer(kind, w)
			assert.NoError(t, err, "%s takes %s", kind, w)
			assert.Equal(t, w, word)
		}
		word, err := CheckDraftAnswer(kind, "Blue.")
		assert.NoError(t, err, "%s takes a decision", kind)
		assert.Empty(t, word)
		_, err = CheckDraftAnswer(kind, WordAccept)
		assert.ErrorContains(t, err, "continue goes on as it stands", kind)
		assert.ErrorContains(t, err, "it takes a decision, ")
		words, text := DraftAnswerForm(kind)
		assert.NotContains(t, words, WordAccept, kind)
		assert.Contains(t, words, WordContinue, kind)
		assert.True(t, text, kind)
	}
	word, err := CheckDraftAnswer(KindForm, WordFull)
	assert.NoError(t, err)
	assert.Equal(t, WordFull, word)
	assert.Equal(t, "a decision, continue or stop", DraftTakes(KindDesignFinding))
	assert.Equal(t, "a decision, continue or stop", DraftTakes(KindNeedsContext))

	// The run's own words, and the draft's other kinds, are as they were.
	for _, kind := range []string{KindDesignFinding, KindUnresolved, KindDocsStrayed} {
		_, err := CheckAnswer(kind, WordAccept)
		assert.NoError(t, err, "a run's %s still takes accept", kind)
	}
	_, err = CheckAnswer(KindNeedsContext, WordContinue)
	assert.Error(t, err, "a run's needs-context takes no word")
	assert.Equal(t, "an answer", Takes(KindNeedsContext))
	_, err = CheckDraftAnswer(KindOpenFinding, WordAccept)
	assert.NoError(t, err, "open-finding keeps accept in a draft")
	_, err = CheckDraftAnswer(KindAgentFailed, WordRetry)
	assert.NoError(t, err)
	_, err = CheckDraftAnswer("nope", "x")
	assert.Error(t, err)
}

func TestWordMeaning_EveryWordOfEveryKindHasOne(t *testing.T) {
	for kind, k := range takes {
		for _, w := range k.words {
			assert.NotEmpty(t, WordMeaning(kind, w, false), "the run's %s %s", kind, w)
		}
	}
	for kind, k := range answerKinds {
		for _, w := range k.words {
			assert.NotEmpty(t, WordMeaning(kind, w, true), "the draft's %s %s", kind, w)
		}
	}
	for kind := range takes {
		for _, w := range []string{WordStop, WordContinue} {
			assert.NotEmpty(t, WordMeaning(kind, w, true), "a draft's last round of %s, %s", kind, w)
		}
	}
	assert.Contains(t, WordMeaning(KindTriage, WordContinue, true), "no cross-story decisions")
	assert.Empty(t, WordMeaning(KindTriage, "nope", true))
	assert.Equal(t, lastContinue, LastRoundMeaning(WordContinue), "a last round's continue runs the check on the skeleton as it stands")
	assert.Equal(t, draftStop, LastRoundMeaning(WordStop))
}
