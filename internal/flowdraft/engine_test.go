package flowdraft

import (
	"encoding/json"
	"fmt"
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
	assert.Equal(t, PhaseChecking, h.st.Phase, "finish leaves the phase checking")
	saved, err := Load(h.f.path)
	require.NoError(t, err)
	assert.Equal(t, flowcore.Done, saved.Status, "the end is saved")
	assert.Equal(t, h.st.End, saved.End)
}

func TestRun_KeepsAnEndItAlreadyHas(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	baselineScript(h.f)
	h.st.End = "2026-11-26T12:00:00Z"
	require.NoError(t, h.run())
	assert.Equal(t, "2026-11-26T12:00:00Z", h.st.End, "the commit step sets the end, and Run only fills one in")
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
	assert.Len(t, h.st.Findings, 1, "a second pass does not number the findings again")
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
