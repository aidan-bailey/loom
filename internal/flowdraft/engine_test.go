package flowdraft

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// begin is the draft's first step on the main track of a new engine over the
// harness's state.
func (h *harness) begin(t *testing.T) *engine {
	t.Helper()
	e := newEngine(h.st, h.f)
	require.NoError(t, e.core.Run(e.begin))
	e.core.Drain()
	return e
}

func TestRun_EndsTheStateAsARunDoes(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Done, h.st.Status)
	assert.Nil(t, h.st.Question)
	assert.NotEmpty(t, h.st.End)
	assert.Equal(t, PhaseCommitted, h.st.Phase, "finish ends with the commit")
	saved, err := Load(h.f.path)
	require.NoError(t, err)
	assert.Equal(t, flowcore.Done, saved.Status, "the end is saved")
	assert.Equal(t, h.st.End, saved.End)
}

func TestRun_KeepsAnEndItAlreadyHas(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	end, err := json.Marshal("2026-11-26T12:00:00Z")
	require.NoError(t, err)
	h.st.Memo = map[string]json.RawMessage{"end": end}
	require.NoError(t, h.run())
	assert.Equal(t, "2026-11-26T12:00:00Z", h.st.End, "the commit step sets the end from its memo, and Run only fills one in")
}

func TestBegin_SavesTheProfileAndTheStartListOnce(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	e := h.begin(t)
	assert.Equal(t, "/w/drafts/profile.md", e.profile)
	var sk Skeleton
	require.NoError(t, json.Unmarshal(h.st.Memo["skeleton:start"], &sk))
	assert.Equal(t, []string{"1", "2", "3"}, ids(h.st.Stories))
	assert.Len(t, sk.Stories, 3)
	assert.Equal(t, "xhigh", h.st.Stories[2].Effort, "Story 3's entry names a marker")
	assert.Equal(t, "pending", h.st.Stories[0].Row.Review)
	assert.Equal(t, PhaseQuestions, h.st.Phase)
	h.f.edit(func(sk *Skeleton) { sk.Stories = sk.Stories[:1] })
	h.begin(t)
	assert.Equal(t, []string{"1", "2", "3"}, ids(h.st.Stories), "a later pass takes the memoized start list, not the skeleton as it stands")
	assert.Equal(t, 1, h.f.skeletonReads, "the skeleton is read once")
	assert.Equal(t, 1, h.f.profiles, "the profile block is saved once")
}

func TestBegin_RefusesASkeletonThatFails(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.fails = "FAIL story count over the budget"
	e := newEngine(h.st, h.f)
	err := e.core.Run(e.begin)
	e.core.Drain()
	assert.ErrorContains(t, err, "FAIL story count over the budget")
	assert.NotContains(t, h.st.Memo, "skeleton:start")
	h.f.fails = ""
	assert.NoError(t, h.run(), "the same state starts once the skeleton passes")
}

func TestAsked_SetsTheStoryOnlyWhenTheQuestionHasNone(t *testing.T) {
	e := newEngine(newDraftState(baseSkeleton()), newFake("", baseSkeleton()))
	q := flowcore.Question{Key: "k"}
	e.asked(&flowcore.Track{Cur: "3"}, &q, true)
	assert.Equal(t, "3", q.Story)
	q = flowcore.Question{Key: "k", Story: "2"}
	e.asked(&flowcore.Track{Cur: "3"}, &q, true)
	assert.Equal(t, "2", q.Story, "a question that names its story keeps it")
}

func TestManaged_TheDraftsKindsOnTopOfTheRuns(t *testing.T) {
	for _, kind := range []string{flowcore.KindSettle, flowcore.KindTriage, flowcore.KindPlanCheck, flowcore.KindForm, flowcore.KindNeedsContext, flowcore.KindAgentFailed, flowcore.KindPremiseDesign} {
		assert.True(t, managed(kind), kind)
	}
	for _, kind := range []string{flowcore.KindOpenFinding, flowcore.KindTreeMoved, flowcore.KindCommitFailed, flowcore.KindUsageLimit, "nope"} {
		assert.False(t, managed(kind), kind)
	}
}

// decide is decide of q on the main track of a new engine over the harness's
// state: its verdict, or the error that parked or stopped the draft.
func (h *harness) decide(t *testing.T, q flowcore.Question) (flowcore.Verdict, error) {
	t.Helper()
	e := newEngine(h.st, h.f)
	e.profile = "/w/drafts/profile.md"
	var v flowcore.Verdict
	err := e.core.Run(func(tr *flowcore.Track) error {
		var err error
		v, err = e.decide(tr, q)
		return err
	})
	e.core.Drain()
	return v, err
}

func entryQ() flowcore.Question {
	return flowcore.Question{Key: "entry:2", Kind: flowcore.KindPlanCheck, Story: "2", Text: "Story 2's entry cannot hold."}
}

func settleQ() flowcore.Question {
	return flowcore.Question{Key: "settle", Kind: flowcore.KindSettle, Text: "Settle."}
}

func ownerReport(ask string) flowcore.Report {
	return say("OWNER: "+ask, "READING: the spec is silent", "RECOMMEND: the first")
}

func TestDecide_TheManagersAnswerEndsTheRoundAndRecordsItsFixes(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("entry:2:1", 1)] = say("ANSWER: added the file", "FIX: 2: the file is new", "FIX: 3: its import changed")
	v, err := h.decide(t, entryQ())
	require.NoError(t, err)
	assert.Equal(t, "added the file", v.Answer)
	assert.Equal(t, []string{"FIX: 2: the file is new", "FIX: 3: its import changed"}, v.Lines)
	require.Len(t, h.st.Findings, 2, "one finding for each FIX line, recorded once")
	assert.Equal(t, Finding{ID: "F1", Source: SourceAmendment, Stories: []string{"2"}, Text: "the file is new", State: FindingOpen}, h.st.Findings[0])
	assert.Equal(t, "F2", h.st.Findings[1].ID)
	assert.Equal(t, []string{"3"}, h.st.Findings[1].Stories)
	assert.Len(t, h.f.managers, 1)
	assert.Contains(t, h.f.briefs[mgrName("entry:2:1", 1)], "Question key: entry:2:1")
	require.Len(t, h.st.Answers, 1)
	assert.Equal(t, flowcore.FromManager, h.st.Answers[0].From)
}

func TestDecide_AnOwnersTextIsAppliedByTheNextRound(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("entry:2:1", 1)] = ownerReport("Which file?")
	_, err := h.decide(t, entryQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, "entry:2:1", h.st.Question.Key)
	assert.Equal(t, "Which file?", h.st.Question.Ask)
	require.NoError(t, h.st.Answer("Use b.go.", "", flowcore.FromOwner, ""))
	h.f.mgr[mgrName("entry:2:2", 1)] = say("ANSWER: added b.go", "FIX: 2: b.go is new")
	v, err := h.decide(t, entryQ())
	require.NoError(t, err)
	assert.Equal(t, "added b.go", v.Answer)
	brief := h.f.briefs[mgrName("entry:2:2", 1)]
	assert.Contains(t, brief, "This is round 2 of the question")
	assert.Contains(t, brief, "Use b.go.", "the owner's answer is in the spec's answers the manager reads")
	require.Len(t, h.st.Findings, 1, "the FIX lines of the round the manager answered, and no other")
}

// fifthRound is a draft parked on the fifth round of entryQ: four rounds the
// manager handed to the owner, who answered each with text.
func fifthRound(t *testing.T) *harness { return fifthRoundOf(t, entryQ()) }

// fifthRoundOf is a draft parked on the fifth round of q, whatever its kind.
func fifthRoundOf(t *testing.T, q flowcore.Question) *harness {
	t.Helper()
	h := newHarness(t, baseSkeleton())
	for round := 1; round <= 4; round++ {
		h.f.mgr[mgrName(fmt.Sprintf("%s:%d", q.Key, round), 1)] = ownerReport("Still unsure?")
		_, err := h.decide(t, q)
		require.ErrorIs(t, err, flowcore.ErrParked, "round %d", round)
		require.False(t, h.st.Question.Last, "round %d", round)
		require.NoError(t, h.st.Answer(fmt.Sprintf("Try %d.", round), "", flowcore.FromOwner, ""))
	}
	_, err := h.decide(t, q)
	require.ErrorIs(t, err, flowcore.ErrParked)
	return h
}

// ctxQ is a gap's question, whose key ends in a pass before it ends in a round.
func ctxQ() flowcore.Question {
	return flowcore.Question{Key: "ctx:p-draft-s3-draft1:1", Kind: flowcore.KindNeedsContext, Story: "3", Text: "Which file holds the key?"}
}

func TestDecide_TheFifthRoundTakesOnlyStopOrContinue(t *testing.T) {
	h := fifthRound(t)
	assert.Equal(t, "entry:2:5", h.st.Question.Key)
	assert.True(t, h.st.Question.Last, "decide sets Last on the fifth round's question")
	assert.Empty(t, h.st.Question.Ask, "no manager was asked to read it")
	assert.Len(t, h.f.managers, 4, "the fifth round asks no manager")
	require.NoError(t, h.st.Answer("A fifth try.", "", flowcore.FromOwner, ""))
	_, err := h.decide(t, entryQ())
	assert.ErrorContains(t, err, "takes only stop or continue")
	assert.Len(t, h.f.managers, 4, "and still no manager")
}

func TestDecide_TheFifthRoundOfAGapTakesOnlyStopOrContinue(t *testing.T) {
	// needs-context takes no answer word at the CLI's table, so the fifth
	// round's rule is the question's Last, not its kind or its key's suffix.
	h := fifthRoundOf(t, ctxQ())
	assert.Equal(t, "ctx:p-draft-s3-draft1:1:5", h.st.Question.Key)
	assert.True(t, h.st.Question.Last)
	assert.Len(t, h.f.managers, 4, "the fifth round asks no manager")
	require.NoError(t, h.st.Answer("A fifth try.", "", flowcore.FromOwner, ""))
	_, err := h.decide(t, ctxQ())
	assert.ErrorContains(t, err, "takes only stop or continue")
	assert.Len(t, h.f.managers, 4)

	stop := fifthRoundOf(t, ctxQ())
	require.NoError(t, stop.st.Answer("stop", "", flowcore.FromOwner, ""))
	_, err = stop.decide(t, ctxQ())
	assert.ErrorIs(t, err, flowcore.ErrStopped)

	cont := fifthRoundOf(t, ctxQ())
	require.NoError(t, cont.st.Answer("continue", "", flowcore.FromOwner, ""))
	v, err := cont.decide(t, ctxQ())
	require.NoError(t, err)
	assert.Equal(t, flowcore.WordContinue, v.Answer)
	assert.Len(t, cont.f.managers, 4, "continue at a gap's last round runs no manager")
}

func TestDecide_StopEndsAnyRound(t *testing.T) {
	h := fifthRound(t)
	require.NoError(t, h.st.Answer("stop", "", flowcore.FromOwner, ""))
	_, err := h.decide(t, entryQ())
	assert.ErrorIs(t, err, flowcore.ErrStopped)
	first := newHarness(t, baseSkeleton())
	first.f.mgr[mgrName("entry:2:1", 1)] = ownerReport("Which?")
	_, err = first.decide(t, entryQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, first.st.Answer("stop", "", flowcore.FromOwner, ""))
	_, err = first.decide(t, entryQ())
	assert.ErrorIs(t, err, flowcore.ErrStopped, "stop ends the first round too")
}

func TestDecide_ContinueEndsTheFifthRound(t *testing.T) {
	h := fifthRound(t)
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	v, err := h.decide(t, entryQ())
	require.NoError(t, err)
	assert.Equal(t, flowcore.WordContinue, v.Answer)
	assert.Empty(t, v.Lines)
	assert.Len(t, h.f.managers, 4)
}

func TestDecide_ContinueRunsTheSkeletonCheck(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("entry:2:1", 1)] = ownerReport("Which file?")
	h.f.mgr[mgrName("entry:2@1:1", 1)] = ownerReport("Still?")
	_, err := h.decide(t, entryQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	h.f.fails = "FAIL story 2 has no Files line"
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	_, err = h.decide(t, entryQ())
	require.ErrorIs(t, err, flowcore.ErrParked, "a failing check asks the round again")
	assert.Equal(t, "entry:2@1:1", h.st.Question.Key, "the same round, under a key of its own")
	assert.Contains(t, h.st.Question.Text, "FAIL story 2 has no Files line")
	assert.Contains(t, h.f.briefs[mgrName("entry:2@1:1", 1)], "FAIL story 2 has no Files line", "the manager reads the failure first")
	h.f.fails = ""
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	v, err := h.decide(t, entryQ())
	require.NoError(t, err)
	assert.Equal(t, flowcore.WordContinue, v.Answer)
	assert.Empty(t, v.Lines, "an owner's continue has no lines")
}

func TestDecide_AFailedContinueIsNotRecheckedOnReplay(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("entry:2:1", 1)] = ownerReport("Which file?")
	h.f.mgr[mgrName("entry:2@1:1", 1)] = ownerReport("Still?")
	_, err := h.decide(t, entryQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	h.f.fails = "FAIL budget"
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	_, err = h.decide(t, entryQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	h.f.fails = "" // the owner fixes the skeleton by hand, then stops the draft
	require.NoError(t, h.st.Answer("stop", "", flowcore.FromOwner, ""))
	_, err = h.decide(t, entryQ())
	assert.ErrorIs(t, err, flowcore.ErrStopped, "the first round's continue failed, and a replay must not find it holds now")
}

func skeletonFindings(t *testing.T, h *harness) {
	t.Helper()
	h.st.addFinding(Finding{Source: SourceSkeleton, Severity: "Critical", Text: "SPEC §1: a"})
	h.st.addFinding(Finding{Source: SourceSkeleton, Severity: "Important", Stories: []string{"2"}, Entry: true, Text: "ENTRY Story 2 Files: b"})
}

func TestCheck_TheSettlementNamesEveryFinding(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	skeletonFindings(t, h)
	h.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SETTLED: K1: did it")
	h.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SETTLED: K1: did it", "CLOSE: K2: the spec says it")
	v, err := h.decide(t, settleQ())
	require.NoError(t, err)
	assert.Equal(t, []string{"SETTLED: K1: did it", "CLOSE: K2: the spec says it"}, v.Lines, "the accepted attempt's lines, never the rejected one's")
	assert.Len(t, h.f.managers, 2)
	second := h.f.briefs[mgrName("settle:1", 2)]
	assert.Contains(t, second, "Your last attempt failed")
	assert.Contains(t, second, "leaves K2 without a SETTLED: or CLOSE: line")
	assert.Empty(t, h.f.drops, "a first failure drops nothing: the edit is carried to the next attempt")
}

func TestCheck_ASecondFailureDropsTheEditAndGoesToTheOwner(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	skeletonFindings(t, h)
	first, second := mgrName("settle:1", 1), mgrName("settle:1", 2)
	h.f.mgr[first] = say("ANSWER: settled", "SETTLED: K1: did it")
	h.f.mgr[second] = say("ANSWER: settled", "SETTLED: K1: did it")
	h.f.onMgr[second] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[0].Files = []string{"x.go"} }) }
	_, err := h.decide(t, settleQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, [][2]string{{first, second}}, h.f.drops, "the edit is dropped to the copy saved before the question's first step")
	assert.Equal(t, h.f.basePlan, h.f.planText, "and the plan is the copy again")
	require.NotNil(t, h.st.Question)
	assert.Equal(t, "settle:1", h.st.Question.Key)
	assert.Contains(t, h.st.Question.Reading, "K2")
	assert.Contains(t, h.st.Question.Paths, "/agents/"+second+"/rejected-plan.diff")
}

func splitEdit(f *fakeFX) func() {
	return func() {
		f.edit(func(sk *Skeleton) {
			first := sk.Stories[2]
			second := Entry{ID: "3b", Title: "The engine, second half", Tier: "deep"}
			sk.Stories = []Entry{sk.Stories[0], sk.Stories[1], first, second}
		})
	}
}

func TestCheck_OnlyASplitLineChangesTheStoryList(t *testing.T) {
	// A kind that is not the settlement: a manager that adds a story is sent
	// back, and a second attempt that takes it out again is accepted.
	h := newHarness(t, baseSkeleton())
	add, remove := mgrName("entry:2:1", 1), mgrName("entry:2:1", 2)
	h.f.mgr[add], h.f.mgr[remove] = say("ANSWER: done"), say("ANSWER: done")
	h.f.onMgr[add] = func() {
		h.f.edit(func(sk *Skeleton) { sk.Stories = append(sk.Stories, Entry{ID: "4", Title: "New", Tier: "light"}) })
	}
	h.f.onMgr[remove] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories = sk.Stories[:3] }) }
	_, err := h.decide(t, entryQ())
	require.NoError(t, err)
	brief := h.f.briefs[remove]
	assert.Contains(t, brief, "the story list is now 1, 2, 3, 4, and it must be 1, 2, 3")
	assert.Contains(t, brief, "only a SPLIT: line")

	// The settlement: a SPLIT line over a list changed to match is accepted at
	// the first attempt.
	ok := newHarness(t, baseSkeleton())
	ok.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SPLIT: 3: 3, 3b")
	ok.f.onMgr[mgrName("settle:1", 1)] = splitEdit(ok.f)
	v, err := ok.decide(t, settleQ())
	require.NoError(t, err)
	assert.Equal(t, []string{"SPLIT: 3: 3, 3b"}, v.Lines)
	assert.Len(t, ok.f.managers, 1)

	// A SPLIT line over a list that was not changed, and a changed list with no
	// SPLIT line, are each sent back.
	bad := newHarness(t, baseSkeleton())
	bad.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SPLIT: 3: 3, 3b")
	bad.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SPLIT: 3: 3, 3b")
	bad.f.onMgr[mgrName("settle:1", 2)] = splitEdit(bad.f)
	_, err = bad.decide(t, settleQ())
	require.NoError(t, err)
	assert.Contains(t, bad.f.briefs[mgrName("settle:1", 2)], "the story list is now 1, 2, 3, and it must be 1, 2, 3, 3b")
	nosplit := newHarness(t, baseSkeleton())
	nosplit.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled")
	nosplit.f.onMgr[mgrName("settle:1", 1)] = splitEdit(nosplit.f)
	nosplit.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SPLIT: 3: 3, 3b")
	_, err = nosplit.decide(t, settleQ())
	require.NoError(t, err)
	assert.Contains(t, nosplit.f.briefs[mgrName("settle:1", 2)], "the story list is now 1, 2, 3, 3b, and it must be 1, 2, 3")

	// A split whose second half is the story's own id is sent back, whatever
	// the list holds: the first attempt's halves are in the other order.
	own := newHarness(t, baseSkeleton())
	own.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SPLIT: 3: 3b, 3")
	own.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SPLIT: 3: 3, 3b")
	own.f.onMgr[mgrName("settle:1", 2)] = splitEdit(own.f)
	v, err = own.decide(t, settleQ())
	require.NoError(t, err)
	assert.Contains(t, own.f.briefs[mgrName("settle:1", 2)], "gives the second half the story's own id")
	assert.Equal(t, []string{"SPLIT: 3: 3, 3b"}, v.Lines, "the second attempt, with the story's id in the first half, is accepted")
}

// settleSecond is a settlement whose first attempt says first (with no edit of
// the skeleton) and whose second is a plain split of Story 3: it returns the
// second attempt's brief, which holds why the first was sent back.
func settleSecond(t *testing.T, first string) string {
	t.Helper()
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", first)
	h.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SPLIT: 3: 3, 3b")
	h.f.onMgr[mgrName("settle:1", 2)] = splitEdit(h.f)
	_, err := h.decide(t, settleQ())
	require.NoError(t, err)
	require.Len(t, h.f.managers, 2, "%q is sent back once", first)
	return h.f.briefs[mgrName("settle:1", 2)]
}

func TestCheck_ASplitNamesAStoryTheSkeletonListsAndTakesNoIdAStoryHas(t *testing.T) {
	assert.Contains(t, settleSecond(t, "SPLIT: 9: 9, 9b"), "SPLIT: names Story 9, which the skeleton does not list")
	assert.Contains(t, settleSecond(t, "SPLIT: 3: 3, 2"), "which names a story twice", "a half takes another story's id")
	assert.Contains(t, settleSecond(t, "SPLIT: 3: 2, 3b"), "which names a story twice", "the first half too")
}

func TestCheck_LinesNameKnownWaveFindings(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	skeletonFindings(t, h)
	h.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SETTLED: K1: a", "CLOSE: K2: b", "WAVE: K7: 2")
	h.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SETTLED: K1: a", "CLOSE: K2: b", "WAVE: K1: 2")
	_, err := h.decide(t, settleQ())
	require.NoError(t, err)
	assert.Contains(t, h.f.briefs[mgrName("settle:1", 2)], "K7, which is no finding of the draft")
}

func TestCheck_AnOwnersContinueAtTheSettlementNeedsAStoryList(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("settle:1", 1)] = ownerReport("Which stories?")
	_, err := h.decide(t, settleQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	h.f.skeleton.Stories = nil // the owner emptied the list by hand
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	_, err = h.decide(t, settleQ())
	require.ErrorIs(t, err, flowcore.ErrParked, "a continue over an empty list asks the round again")
	assert.Equal(t, "settle@1:1", h.st.Question.Key)
	assert.Contains(t, h.st.Question.Text, "the skeleton lists no story")

	// Any list that is not empty passes: the owner may change it here.
	ok := newHarness(t, baseSkeleton())
	ok.f.mgr[mgrName("settle:1", 1)] = ownerReport("Which stories?")
	_, err = ok.decide(t, settleQ())
	require.ErrorIs(t, err, flowcore.ErrParked)
	ok.f.skeleton.Stories = ok.f.skeleton.Stories[:1]
	require.NoError(t, ok.st.Answer("continue", "", flowcore.FromOwner, ""))
	v, err := ok.decide(t, settleQ())
	require.NoError(t, err)
	assert.Equal(t, flowcore.WordContinue, v.Answer)
}

func TestCheck_AFormsFirstRoundIsTheOwners(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	formQ := flowcore.Question{Key: "form:3", Kind: flowcore.KindForm, Story: "3", Text: "Story 3 names a marker."}
	h.f.mgr[mgrName("form:3:1", 1)] = say("ANSWER: full")
	h.f.mgr[mgrName("form:3:1", 2)] = ownerReport("Full, or a reason?")
	_, err := h.decide(t, formQ)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Contains(t, h.f.briefs[mgrName("form:3:1", 2)], "first round is the owner's: report OWNER:")
	assert.Equal(t, "Full, or a reason?", h.st.Question.Ask)
	require.NoError(t, h.st.Answer("full", "", flowcore.FromOwner, ""))
	h.f.mgr[mgrName("form:3:2", 1)] = say("ANSWER: kept full")
	v, err := h.decide(t, formQ)
	require.NoError(t, err)
	assert.Equal(t, "kept full", v.Answer, "a later round's manager answer is accepted")
}

func TestCheck_LinesNameKnownFindingsAndStories(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	skeletonFindings(t, h)
	h.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SETTLED: K1: a", "CLOSE: K2: b", "CLOSE: K7: no such finding")
	h.f.mgr[mgrName("settle:1", 2)] = say("ANSWER: settled", "SETTLED: K1: a", "CLOSE: K2: b")
	_, err := h.decide(t, settleQ())
	require.NoError(t, err)
	assert.Contains(t, h.f.briefs[mgrName("settle:1", 2)], "K7, which is no finding of the draft")

	other := newHarness(t, baseSkeleton())
	other.f.mgr[mgrName("entry:2:1", 1)] = say("ANSWER: done", "FIX: 9: no such story")
	other.f.mgr[mgrName("entry:2:1", 2)] = say("ANSWER: done", "FIX: 3: its import changed")
	_, err = other.decide(t, entryQ())
	require.NoError(t, err)
	assert.Contains(t, other.f.briefs[mgrName("entry:2:1", 2)], "Story 9, which the skeleton does not list")
}

func TestCheck_TheManagerNeverAnswersContinue(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("entry:2:1", 1)] = say("ANSWER: continue")
	h.f.mgr[mgrName("entry:2:1", 2)] = say("ANSWER: amended")
	v, err := h.decide(t, entryQ())
	require.NoError(t, err)
	assert.Equal(t, "amended", v.Answer)
	assert.Contains(t, h.f.briefs[mgrName("entry:2:1", 2)], "continue and stop are the owner's")
}

var roundSteps = []string{"p-draft-s1-draft1", "p-draft-s2-draft1", "p-draft-s3-draft1", "p-draft-skeleton1"}

func TestQuestionRound_ForksOverTheStartListAndKeepsThePlan(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	require.NoError(t, h.run())
	assert.Subset(t, h.f.submitted(), roundSteps, "one drafter a story and the skeleton reviewer")
	assert.Contains(t, h.f.kept, QuestionsName(draftID), "the plan is copied before the round")
	assert.Contains(t, h.f.calls, "agent p-draft-s3-draft1 drafter xhigh", "Story 3's entry names a landmine marker")
	assert.Contains(t, h.f.calls, "agent p-draft-s1-draft1 drafter ")
	assert.Contains(t, h.f.calls, "agent p-draft-skeleton1 skeleton-reviewer ")
	assert.Equal(t, []string{"a.go"}, h.f.scopes["p-draft-s1-draft1"].Files, "a drafter's package rules are its story's Files")
	assert.Contains(t, h.f.briefs["p-draft-s1-draft1"], "Question round: write only /w/drafts/questions/S1.md, then report.")
	assert.Contains(t, h.f.briefs["p-draft-skeleton1"], "REV is base0")
	assert.Equal(t, "p-draft-s2-draft1", h.st.Stories[1].Row.Drafter)
	f := h.st.findingByID("K1")
	require.NotNil(t, f)
	assert.Equal(t, Finding{ID: "K1", Source: SourceSkeleton, Severity: "Important", Stories: []string{"2"}, Entry: true, State: f.State,
		Text: "ENTRY Story 2 Files: it omits a file the story needs; the draft cannot compile; add it"}, *f)
	assert.Contains(t, h.f.files["findings/skeleton.md"], "K1: FINDING Important ENTRY Story 2 Files: it omits a file")
	assert.Contains(t, h.f.files["findings/skeleton.md"], "COVERAGE spec read")
	assert.Len(t, h.st.Findings, 1, "the review's one finding is numbered once")
	assert.Contains(t, h.st.Memo, "questions:kept")
}

// onlySettle asserts the manager was asked nothing but the settlement, which
// runs after the question round (Task 4b.5): the round itself asks none.
func onlySettle(t *testing.T, f *fakeFX, msg string) {
	t.Helper()
	for _, m := range f.managers {
		assert.Equal(t, mgrName("settle:1", 1), m, msg)
	}
}

func TestQuestionRound_AFileThatIsNotTheFiveListsGoesToAFreshDrafterOnce(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.badRound["1"] = 1
	require.NoError(t, h.run())
	assert.Subset(t, h.f.submitted(), []string{"p-draft-s1-draft1", "p-draft-s1-draft2"}, "the same brief goes to a fresh agent")
	assert.Equal(t, h.f.briefs["p-draft-s1-draft1"], h.f.briefs["p-draft-s1-draft2"])
	assert.NotContains(t, h.f.submitted(), "p-draft-s1-draft3")
	assert.Equal(t, "p-draft-s1-draft2", h.st.Stories[0].Row.Drafter)
	onlySettle(t, h.f, "a shape miss asks no manager")
}

func TestQuestionRound_ASecondMissParksForTheOwnerNotTheManager(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.badRound["1"] = 2
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Parked, h.st.Status)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindAgentFailed, h.st.Question.Kind)
	assert.Equal(t, "failed:p-draft-s1-draft2", h.st.Question.Key)
	assert.Contains(t, h.st.Question.Text, "five lists")
	assert.Empty(t, h.f.managers, "a forked drafter's question never reaches the manager")
	assert.Subset(t, h.f.submitted(), []string{"p-draft-s2-draft1", "p-draft-s3-draft1", "p-draft-skeleton1"}, "the other agents of the round ran to their ends")
	require.NoError(t, h.st.Answer("retry", "", flowcore.FromOwner, ""))
	require.NoError(t, h.run())
	assert.Contains(t, h.f.submitted(), "p-draft-s1-draft3", "the owner's retry is a third drafter")
	assert.Equal(t, "p-draft-s1-draft3", h.st.Stories[0].Row.Drafter)
}

func TestQuestionRound_ADraftersFailureParksForTheOwnerNotTheManager(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s2-draft1"] = flowcore.Report{Status: "failed", Why: "the job was killed"}
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Parked, h.st.Status)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindAgentFailed, h.st.Question.Kind)
	assert.Equal(t, "failed:p-draft-s2-draft1", h.st.Question.Key)
	assert.Contains(t, h.st.Question.Text, "the job was killed")
	assert.Empty(t, h.f.managers)
	assert.Subset(t, h.f.submitted(), []string{"p-draft-s1-draft1", "p-draft-s3-draft1", "p-draft-skeleton1"})
}

func TestQuestionRound_AReviewWithNoCoverageGoesToAFreshReviewer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.badReviews = 1
	require.NoError(t, h.run())
	assert.Subset(t, h.f.submitted(), []string{"p-draft-skeleton1", "p-draft-skeleton2"})
	require.NotNil(t, h.st.findingByID("K1"), "the findings are the second review's")
	onlySettle(t, h.f, "a review miss asks no manager")
}

func TestTreeCheck_AnythingButThePlanParksBeforeADispatch(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.extra = []string{"stray.go"}
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Parked, h.st.Status)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindTreeMoved, h.st.Question.Kind)
	assert.Equal(t, []string{"stray.go"}, h.st.Question.Paths)
	assert.Empty(t, h.f.submitted(), "no agent started in a tree that has changes besides the plan")
	assert.Empty(t, h.f.managers)
}

func TestTreeCheck_TheEditedPlanAloneIsNotAStray(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.planText = "plan v0, edited"
	require.NoError(t, h.run())
	if q := h.st.Question; q != nil {
		assert.NotEqual(t, flowcore.KindTreeMoved, q.Kind, "the plan stays edited until the last step")
	}
	assert.Subset(t, h.f.submitted(), roundSteps)
}

func TestSettle_TheSettlementIsAppliedToTheFindingsRowsAndList(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	require.NoError(t, h.run())
	assert.Equal(t, []string{"1", "2", "3", "3b"}, ids(h.st.Stories), "the split's halves, in place")
	k1 := h.st.findingByID("K1")
	require.NotNil(t, k1)
	assert.Equal(t, FindingFixed, k1.State, "a SETTLED finding is fixed")
	assert.Equal(t, 1, h.st.Stories[1].Row.Settled, "K1 names Story 2")
	assert.Equal(t, 1, h.st.Stories[2].Row.Settled, "an accepted split counts for each half")
	assert.Equal(t, 1, h.st.Stories[3].Row.Settled)
	assert.Equal(t, "xhigh", h.st.Stories[2].Effort, "the first half keeps the marker")
	assert.Equal(t, "", h.st.Stories[3].Effort)
	assert.Equal(t, []string{"b.go", "d.go"}, h.st.Stories[1].Files[:2], "the entry fields are the settled skeleton's")
	notes := h.f.files["findings/skeleton.md"]
	assert.Contains(t, notes, "K1: FINDING Important ENTRY Story 2 Files")
	assert.Contains(t, notes, "## The settlement")
	assert.Contains(t, notes, "K1: settled: added the file to Story 2's entry")
	assert.Contains(t, h.st.Memo, "skeleton:settled")
	assert.Contains(t, h.f.files["settled.diff"], "--- p-draft-questions", "the diff is from the plan the questions saw")
	brief := h.f.briefs[mgrName("settle:1", 1)]
	assert.Contains(t, brief, "/w/drafts/questions/S1.md")
	assert.Contains(t, brief, "/w/drafts/questions/S3.md")
	assert.Contains(t, brief, "/w/drafts/findings/skeleton.md")
	assert.Contains(t, brief, "Report a SETTLED: or CLOSE: line for each of K1.")
	assert.Equal(t, "p-draft-s3-draft1", h.st.Stories[2].Row.Drafter, "the first half keeps the story's drafter")
}

func TestSettle_AClosedFindingIsClosedAndAnOwnersContinueSettlesByHand(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "CLOSE: K1: the entry already lists the file")
	require.NoError(t, h.run())
	assert.Equal(t, FindingClosed, h.st.findingByID("K1").State)
	assert.Contains(t, h.f.files["findings/skeleton.md"], "K1: closed: the entry already lists the file")
	assert.Equal(t, 0, h.st.Stories[1].Row.Settled, "a closed finding settled nothing")

	owner := newHarness(t, baseSkeleton())
	require.NoError(t, owner.run())
	require.Equal(t, flowcore.Parked, owner.st.Status)
	assert.Equal(t, "settle:1", owner.st.Question.Key)
	assert.Contains(t, owner.st.Question.Paths, "/w/drafts/findings/skeleton.md")
	owner.f.edit(func(sk *Skeleton) {
		sk.Stories = append(sk.Stories, Entry{ID: "4", Title: "Costs", Tier: "light", Form: "brief"})
	})
	require.NoError(t, owner.st.Answer("continue", "", flowcore.FromOwner, ""))
	require.NoError(t, owner.run())
	assert.Equal(t, []string{"1", "2", "3", "4"}, ids(owner.st.Stories), "an owner's continue adopts the skeleton as it stands")
	assert.Equal(t, FindingFixed, owner.st.findingByID("K1").State, "a finding the owner settled by hand is fixed")
	assert.Contains(t, owner.f.files["findings/skeleton.md"], "K1: settled by the owner, by hand")
	assert.Len(t, owner.f.managers, 1, "no manager step after the owner's continue")
}

func TestSettle_ASplitsRenamedFirstHalfKeepsTheStorysRowAndDrafter(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("settle:1", 1)] = say("ANSWER: settled", "SETTLED: K1: did it", "SPLIT: 3: 3a, 3b")
	h.f.onMgr[mgrName("settle:1", 1)] = func() {
		h.f.edit(func(sk *Skeleton) {
			first := sk.Stories[2]
			first.ID, first.Title = "3a", "The engine, first half"
			second := Entry{ID: "3b", Title: "The engine, second half", Tier: "deep", Form: "full", Files: []string{"c2.go"}}
			sk.Stories = []Entry{sk.Stories[0], sk.Stories[1], first, second}
		})
	}
	require.NoError(t, h.run())
	require.Equal(t, []string{"1", "2", "3a", "3b"}, ids(h.st.Stories))
	assert.Equal(t, "p-draft-s3-draft1", h.st.Stories[2].Row.Drafter, "the first half keeps the story's drafter, whatever its new id")
	assert.True(t, h.st.Stories[2].Row.Drafted)
	assert.Contains(t, h.f.resumeTexts("p-draft-s3-draft1")[0], "/w/drafts/S3a.md", "the first half's draft resumes the question round's drafter, under its new id")
	assert.NotContains(t, h.f.submitted(), "p-draft-s3a-draft1", "no fresh drafter for the first half")
	assert.Contains(t, h.f.submitted(), "p-draft-s3b-draft1", "the second half is new")
}

func TestSettle_ARestartAfterTheSettleKeepsTheSplitStories(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	h.f.crashWhen = func(st *State) bool { _, ok := st.Memo["settled:diff"]; return ok }
	require.ErrorIs(t, h.run(), errCrash)
	h.restart(t)
	require.Contains(t, h.st.Memo, "skeleton:settled", "the crash is after the settled list was memoized")
	require.NotContains(t, h.st.Memo, "settled:diff")
	require.NoError(t, h.run())
	assert.Equal(t, []string{"1", "2", "3", "3b"}, ids(h.st.Stories), "the settled list, once its memo exists")
	assert.Equal(t, 1, h.f.roundCalls["3"], "Story 3's drafter ran its question round once")
	assert.Zero(t, h.f.roundCalls["3b"], "the question round forks over the start list: the split's second half has none")
	assert.Equal(t, 1, h.f.mgrCalls[mgrName("settle:1", 1)], "the settlement's manager step is not asked again")
	skeletal := 0
	for _, f := range h.st.Findings {
		if f.Source == SourceSkeleton {
			skeletal++
		}
	}
	assert.Equal(t, 1, skeletal, "the findings are rebuilt on a pass, not added to")
}

func TestStart_AParkedDraftIsLeftParkedAndAStoppedOneEndsStopped(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Parked, h.st.Status)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, "settle:1", h.st.Question.Key)
	assert.Equal(t, PhaseSettling, h.st.Phase)
	assert.Equal(t, flowcore.KindSettle, h.st.Question.Kind)
	assert.Empty(t, h.st.End)
	require.NoError(t, h.st.Answer("stop", "", flowcore.FromOwner, ""))
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Stopped, h.st.Status)
	assert.NotEmpty(t, h.st.End)
	assert.Nil(t, h.st.Question)
}

func TestWaves_OrderStoriesByDraftsAfter(t *testing.T) {
	sk := Skeleton{Stories: []Entry{{ID: "1"}, {ID: "2", After: []string{"1"}}, {ID: "3", After: []string{"2", "1"}}, {ID: "4", After: []string{"9"}}}}
	e := newEngine(newDraftState(sk), newFake("", sk))
	waves, err := e.waves()
	require.NoError(t, err)
	assert.Equal(t, [][]int{{0, 3}, {1}, {2}}, waves, "by the longest chain of Drafts after:, in story order; an id no story has is ignored")
	cycle := Skeleton{Stories: []Entry{{ID: "1", After: []string{"2"}}, {ID: "2", After: []string{"1"}}}}
	_, err = newEngine(newDraftState(cycle), newFake("", cycle)).waves()
	assert.ErrorContains(t, err, "Drafts after")
}

func TestRun_DraftsEveryStoryUpToTheLastReport(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	require.NoError(t, h.run())
	st := h.st
	assert.Equal(t, flowcore.Done, st.Status)
	assert.Equal(t, PhaseCommitted, st.Phase)
	assert.Equal(t, []string{"p-draft-s1-draft1", "p-draft-s2-draft1", "p-draft-s2-fix1", "p-draft-s3-draft1", "p-draft-s3b-draft1", "p-draft-seams1", "p-draft-skeleton1"}, h.f.submitted(),
		"the question round's agents, one fresh drafter for the split's second half, the seams recon, and Story 2's fixer for F1")
	assert.ElementsMatch(t, []string{mgrName("settle:1", 1), mgrName("ctx:p-draft-s3-draft1:1:1", 1), mgrName("entry:2:1", 1), mgrName("triage:1", 1)}, h.f.summary().Managers,
		"the settlement, Story 3's gap, Story 2's entry line, and the triage of the one finding the draft has")

	// The waves: Story 2 drafts after Story 1, so it is resumed last.
	require.Len(t, h.f.resumed, 4)
	assert.Equal(t, "p-draft-s2-draft1", h.f.resumed[3].name)
	assert.Equal(t, 1, len(h.f.resumeTexts("p-draft-s1-draft1")))
	assert.Contains(t, h.f.resumeTexts("p-draft-s1-draft1")[0], "The contract is settled.")
	assert.Contains(t, h.f.resumeTexts("p-draft-s1-draft1")[0], "/w/drafts/settled.diff", "the diff is named by its path")
	assert.Contains(t, h.f.resumeTexts("p-draft-s2-draft1")[0], "**Drafts after:** line (1)")
	assert.Equal(t, []string{
		h.f.resumeTexts("p-draft-s3-draft1")[0],
		"The answer to your question (pass 1 of 3): key.go",
	}, h.f.resumeTexts("p-draft-s3-draft1"), "Story 3's drafter is resumed for the settlement and then for the gap's answer")
	assert.Contains(t, h.f.briefs["p-draft-s3b-draft1"], "Story 3b was split out of Story 3")
	assert.NotContains(t, h.f.briefs["p-draft-s3b-draft1"], "Question round")

	// The rows.
	for i, want := range []string{"p-draft-s1-draft1", "p-draft-s2-draft1", "p-draft-s3-draft1", "p-draft-s3b-draft1"} {
		assert.Equal(t, want, st.Stories[i].Row.Drafter)
		assert.True(t, st.Stories[i].Row.Drafted, want)
	}
	assert.Equal(t, 0, st.Stories[1].Row.Findings, "F1 named Story 2, and its fixer has fixed it")
	assert.Equal(t, []string{"b.go", "d.go", "e.go"}, st.Stories[1].Files, "the entry's file the manager added is the story's now")

	// The findings: the review's, and the amendment's.
	require.Len(t, st.Findings, 2)
	assert.Equal(t, FindingFixed, st.findingByID("K1").State)
	f1 := st.findingByID("F1")
	require.NotNil(t, f1)
	assert.Equal(t, Finding{ID: "F1", Source: SourceAmendment, Stories: []string{"2"}, Text: "the key moved to key.go", State: FindingFixed}, *f1)
}

func TestGaps_ThreePassesThenTheOwner(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	gap := flowcore.Report{Status: "NEEDS_CONTEXT", Question: "Still which file?", Text: "QUESTION: Still which file?\nSTATUS: NEEDS_CONTEXT"}
	h.f.resumes["p-draft-s1-draft1"] = []flowcore.Report{gap, gap, gap, gap}
	for pass := 1; pass <= 3; pass++ {
		h.f.mgr[mgrName(fmt.Sprintf("ctx:p-draft-s1-draft1:%d:1", pass), 1)] = say("ANSWER: use a.go")
	}
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Parked, h.st.Status)
	q := h.st.Question
	require.NotNil(t, q)
	assert.Equal(t, flowcore.KindAgentFailed, q.Kind)
	assert.Equal(t, "failed:p-draft-s1-draft1", q.Key)
	assert.Contains(t, q.Text, "NEEDS_CONTEXT")
	assert.Len(t, h.f.managers, 5, "the settlement, Story 3's gap, and Story 1's three passes; the stuck drafter's failure is the owner's")
	texts := h.f.resumeTexts("p-draft-s1-draft1")
	require.Len(t, texts, 4, "the settlement's resume and one for each pass")
	assert.Equal(t, len(texts), len(uniq(texts)), "no two resumes of a drafter carry the same text: the CLI follows a text it has sent")
	assert.Equal(t, "The answer to your question (pass 3 of 3): use a.go", texts[3])
	assert.NotContains(t, h.f.submitted(), "p-draft-s1-draft2", "the owner has not answered yet")
	require.NoError(t, h.st.Answer("retry", "", flowcore.FromOwner, ""))
	require.NoError(t, h.run())
	assert.Contains(t, h.f.submitted(), "p-draft-s1-draft2", "the owner's retry is a fresh drafter that finishes the draft")
	assert.Equal(t, flowcore.Done, h.st.Status)
	assert.Equal(t, "p-draft-s1-draft2", h.st.Stories[0].Row.Drafter)
}

func TestGaps_AReplacementDraftersPassesStartAtTheFirst(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	gap := flowcore.Report{Status: "NEEDS_CONTEXT", Question: "Which file?", Text: "QUESTION: Which file?\nSTATUS: NEEDS_CONTEXT"}
	// Story 1's drafter asks once (pass 1), then its resume with the answer
	// fails; the owner's retry is a fresh drafter that asks again.
	h.f.resumes["p-draft-s1-draft1"] = []flowcore.Report{gap, {Status: "failed", Why: "the job was killed"}}
	h.f.reports["p-draft-s1-draft2"] = gap
	h.f.mgr[mgrName("ctx:p-draft-s1-draft1:1:1", 1)] = say("ANSWER: use a.go")
	h.f.mgr[mgrName("ctx:p-draft-s1-draft2:1:1", 1)] = say("ANSWER: use b.go")
	require.NoError(t, h.run())
	require.Equal(t, flowcore.Parked, h.st.Status)
	assert.Equal(t, "failed:p-draft-s1-draft1", h.st.Question.Key)
	require.NoError(t, h.st.Answer("retry", "", flowcore.FromOwner, ""))
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Done, h.st.Status)
	assert.Equal(t, []string{"The answer to your question (pass 1 of 3): use b.go"}, h.f.resumeTexts("p-draft-s1-draft2"),
		"the replacement's first pass is pass 1, whatever pass its predecessor was on")
}

func TestGaps_AnOwnersContinueTellsTheDrafterToGoOnWithoutAnAnswer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	h.f.mgr[mgrName("ctx:p-draft-s3-draft1:1:1", 1)] = ownerReport("Which file holds the key?")
	require.NoError(t, h.run())
	require.Equal(t, flowcore.Parked, h.st.Status)
	require.Equal(t, "ctx:p-draft-s3-draft1:1:1", h.st.Question.Key)
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Done, h.st.Status)
	texts := h.f.resumeTexts("p-draft-s3-draft1")
	require.Len(t, texts, 2, "the settlement's resume and the pass's")
	assert.Contains(t, texts[1], "There is no answer to your question (pass 1 of 3)")
	assert.Contains(t, texts[1], "go on without one")
	assert.NotContains(t, texts[1], "continue", "the owner's word is not an answer the drafter can use")
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func TestDrafting_AFailedResumeIsAskedOnTheForkAndReplaced(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	h.f.resumes["p-draft-s1-draft1"] = []flowcore.Report{{Status: "failed", Why: "the job was killed"}}
	require.NoError(t, h.run())
	require.Equal(t, flowcore.Parked, h.st.Status, "a drafter that fails in a wave parks for the owner")
	assert.Equal(t, "failed:p-draft-s1-draft1", h.st.Question.Key)
	require.NoError(t, h.st.Answer("Check the file before you start.", "", flowcore.FromOwner, ""))
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Done, h.st.Status)
	assert.Equal(t, "p-draft-s1-draft2", h.st.Stories[0].Row.Drafter)
	assert.Contains(t, h.f.briefs["p-draft-s1-draft2"], "Finish /w/drafts/S1.md without redoing what is there.")
	assert.Contains(t, h.f.briefs["p-draft-s1-draft2"], "Check the file before you start.", "the decision is in the replacement's brief")
	assert.NotContains(t, h.f.briefs["p-draft-s1-draft2"], "Question round")
	assert.True(t, h.st.Stories[0].Row.Drafted)
	assert.Equal(t, []string{"b.go", "d.go", "e.go"}, h.st.Stories[1].Files)
}

func TestRun_ARestartAtEverySaveSubmitsNothingTwice(t *testing.T) {
	base := newHarness(t, baseSkeleton())
	baselineScript(base.f)
	require.NoError(t, base.run())
	want := base.f.summary()
	total := base.f.saves
	require.Greater(t, total, 20, "the baseline saves at every step")
	for failAt := 1; failAt <= total; failAt++ {
		h := newHarness(t, baseSkeleton())
		baselineScript(h.f)
		h.f.failAt = failAt
		require.ErrorIs(t, h.run(), errCrash, "save %d", failAt)
		h.restart(t)
		require.NoError(t, h.run(), "save %d", failAt)
		assert.Equal(t, flowcore.Done, h.st.Status, "save %d", failAt)
		assert.Equal(t, want, h.f.summary(), "a draft crashed at save %d submits the steps of one that never crashed, each once", failAt)
		assert.Equal(t, ids(base.st.Stories), ids(h.st.Stories), "save %d", failAt)
		assert.Equal(t, base.st.Findings, h.st.Findings, "save %d", failAt)
	}
}

// TestRun_AReplayTakesTheMemoizedSkeletonDiffAndShapeNotTheLiveOnes crashes a
// finished draft at its last save, changes what a replay could read live (the
// skeleton, the plan and the questions files), and restarts it: every memoized
// read (skeleton:settled, settled:diff, skeleton:<key>, shape:<step>) must win.
func TestRun_AReplayTakesTheMemoizedSkeletonDiffAndShapeNotTheLiveOnes(t *testing.T) {
	base := newHarness(t, baseSkeleton())
	baselineScript(base.f)
	require.NoError(t, base.run())
	require.Equal(t, flowcore.Done, base.st.Status)
	require.True(t, strings.Contains(base.f.files["settled.diff"], "--- p-draft-questions"))

	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	h.f.crashWhen = func(st *State) bool { return st.Status == flowcore.Done }
	require.ErrorIs(t, h.run(), errCrash)
	h.restart(t)
	for _, key := range []string{"skeleton:settled", "settled:diff", "skeleton:entry:2", "shape:p-draft-s1-draft1", "shape:p-draft-skeleton1"} {
		require.Contains(t, h.st.Memo, key, "the crash is after every memo was saved")
	}
	h.f.edit(func(sk *Skeleton) {
		sk.Stories[0].Title = "Changed after the crash"
		sk.Stories[1].Files = []string{"zzz.go"}
		sk.Stories = sk.Stories[:3]
	})
	for _, f := range []string{"questions/S1.md", "questions/S2.md", "questions/S3.md"} {
		h.f.files[f] = "I have no questions."
	}
	h.f.reviews, h.f.badReviews = 0, 1
	require.NoError(t, h.run())
	assert.Equal(t, flowcore.Done, h.st.Status)
	assert.Equal(t, base.st.Stories, h.st.Stories, "the settled list, and the entry fields the plan-check answer left")
	assert.Equal(t, base.f.summary(), h.f.summary(), "a replay submits, resumes and asks nothing the first pass did not")
}

func TestSettle_AReplayTakesTheMemoizedDiffNotTheLivePlan(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	saves := 0
	h.f.crashWhen = func(st *State) bool {
		_, ok := st.Memo["settled:diff"]
		if ok {
			saves++
		}
		return ok && saves == 2 // the save after the memo's own
	}
	require.ErrorIs(t, h.run(), errCrash)
	h.restart(t)
	require.Equal(t, "true", string(h.st.Memo["settled:diff"]), "the settlement changed the plan, and the memo says so")
	h.f.planText = h.f.kept[QuestionsName(draftID)].text // the live diff since the questions is empty now
	e := newEngine(h.st, h.f)
	var got bool
	err := e.core.Run(func(tr *flowcore.Track) error {
		if err := e.begin(tr); err != nil {
			return err
		}
		if err := e.questionRound(tr); err != nil {
			return err
		}
		var err error
		got, err = e.settle(tr)
		return err
	})
	e.core.Drain()
	require.NoError(t, err)
	assert.True(t, got, "the memoized answer, not a diff of the plan as it stands")
}

func TestRun_EveryStepNameStaysInsideItsStorysPrefix(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	require.NoError(t, h.run())
	prefix := regexp.MustCompile(`^p-draft-(s(1|2|3|3b)-(draft|fix|recheck)[0-9]+|skeleton[0-9]+|seams[0-9]+)$`)
	for _, name := range h.f.submitted() {
		assert.Regexp(t, prefix, name)
	}
}
