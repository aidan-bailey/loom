package flowdraft

import (
	"fmt"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redrafting parks a draft on the form question about Story 1 (mechanical, with
// a marker the check refutes), scripts the manager's second round to make it
// full, and runs the draft again with the owner's answer: the story goes to a
// fresh drafter, whose step is p-draft-s1-draft1. It is the run the test
// scripts the drafter's report for.
func (h *harness) redrafting(t *testing.T) (*engine, error) {
	t.Helper()
	h.sk.Stories[0].Form = "mechanical"
	h.f.edit(func(sk *Skeleton) { sk.Stories[0].Form = "mechanical" })
	h.st.Stories[0].Form = "mechanical"
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.skeleton.Stories[0].Form == "full" {
			return "", nil
		}
		return markerFail(jm, "1", "mechanical", "Form"), nil
	}
	run := func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) }
	_, err := h.on(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	round2 := mgrName("form:1:2", 1)
	h.f.mgr[round2] = say("ANSWER: made Story 1 full")
	h.f.onMgr[round2] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[0].Form = "full" }) }
	require.NoError(t, h.st.Answer("full", "", flowcore.FromOwner, ""))
	return h.on(t, run)
}

func asksContext(q string) flowcore.Report {
	return flowcore.Report{Status: "NEEDS_CONTEXT", Question: q, Text: "QUESTION: " + q + "\nSTATUS: NEEDS_CONTEXT"}
}

func TestRedraft_ADrafterThatAsksForContextIsAnsweredThroughDecideAndResumed(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s1-draft1"] = asksContext("Which file holds the key?")
	h.f.mgr[mgrName("ctx:p-draft-s1-draft1:1:1", 1)] = say("ANSWER: key.go")
	_, err := h.redrafting(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s1-draft1"}, h.f.submitted(), "the same drafter is resumed with the answer")
	assert.Equal(t, []resumeCall{{"p-draft-s1-draft1", "The answer to your question (pass 1 of 3): key.go"}}, h.f.resumed)
	assert.True(t, h.st.Stories[0].Row.Drafted)
}

func TestRedraft_AnOwnersContinueIsNoAnswerTheDrafterIsToldSo(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s1-draft1"] = asksContext("Which file holds the key?")
	run := func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) }
	_, err := h.redrafting(t)
	require.ErrorIs(t, err, flowcore.ErrParked, "the manager hands the question over: it has no scripted answer")
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindNeedsContext, h.st.Question.Kind)
	assert.Equal(t, "ctx:p-draft-s1-draft1:1:1", h.st.Question.Key)
	require.NoError(t, h.st.Answer(flowcore.WordContinue, "", flowcore.FromOwner, ""))
	_, err = h.on(t, run)
	require.NoError(t, err)
	require.Len(t, h.f.resumed, 1)
	assert.Contains(t, h.f.resumed[0].text, "There is no answer to your question (pass 1 of 3)")
	assert.NotEqual(t, flowcore.WordContinue, h.f.resumed[0].text, "the literal word is not the answer")
}

func TestRedraft_ADrafterStillAskingAfterItsPassesIsAgentFailedAndReplaced(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s1-draft1"] = asksContext("Which file holds the key?")
	h.f.resumes["p-draft-s1-draft1"] = []flowcore.Report{asksContext("and again?"), asksContext("and again?"), asksContext("and again?")}
	for n := 1; n <= maxGapPasses; n++ {
		h.f.mgr[mgrName(fmt.Sprintf("ctx:p-draft-s1-draft1:%d:1", n), 1)] = say("ANSWER: an answer")
	}
	failed := mgrName("failed:p-draft-s1-draft1", 1)
	h.f.mgr[failed] = say("ANSWER: retry")
	_, err := h.redrafting(t)
	require.NoError(t, err)
	assert.Len(t, h.f.resumed, maxGapPasses, "no more passes than the bound")
	assert.Equal(t, "The answer to your question (pass 3 of 3): an answer", h.f.resumed[2].text)
	assert.Equal(t, []string{"p-draft-s1-draft1", "p-draft-s1-draft2"}, h.f.submitted(), "a fresh drafter replaces the one that kept asking")
	assert.Contains(t, h.f.briefs["p-draft-s1-draft2"], "kept asking for context after 3 answers")
	assert.Equal(t, "p-draft-s1-draft2", h.st.Stories[0].Row.Drafter)
	assert.True(t, h.st.Stories[0].Row.Drafted)
}

func TestRedraft_ADrafterThatFailsIsAgentFailedAndReplaced(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s1-draft1"] = flowcore.Report{Status: "failed", Why: "the job was killed"}
	failed := mgrName("failed:p-draft-s1-draft1", 1)
	h.f.mgr[failed] = say("ANSWER: retry")
	_, err := h.redrafting(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s1-draft1", "p-draft-s1-draft2"}, h.f.submitted())
	assert.Equal(t, "p-draft-s1-draft2", h.st.Stories[0].Row.Drafter)
	assert.True(t, h.st.Stories[0].Row.Drafted)
}
