package flowdraft

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stageState() *State {
	st := &State{Common: flowcore.Common{ID: "p-draft", Start: "2026-11-26T11:00:00Z"}, Budget: 43}
	return st
}

func stagePrice() Priced {
	return Priced{USD: 12.5, WithThinking: 15, Skeleton: 1.25, Risk: 2, Manager: 3.5, Recon: 0.75, Premise: 0.5,
		Forms: []FormCost{{Form: "full", Stories: 2, USD: 9}, {Form: "mechanical", Stories: 1, USD: 3.5}}}
}

func TestDesignStage_IsOneLineInTheContractsShape(t *testing.T) {
	line := DesignStage(stageState(), stagePrice(), 480, "a71e5c0a4f9b", "2026-11-26T12:30:00Z")
	assert.Equal(t, "**Design stage:** draft run p-draft, 2026-11-26T11:00:00Z to 2026-11-26T12:30:00Z UTC: $12.50 logged, $15.00 with estimated thinking; "+
		"480 plan lines, $26.04 per 1,000 lines; skeleton review $1.25; risk review $2.00; manager $3.50; recon $0.75; premise $0.50; budget $43; "+
		"forms: full 2 stories $9.00, mechanical 1 story $3.50; loom flow roster a71e5c0a4f9b.", line)
	assert.NotContains(t, line, "\n")
}

func TestDesignStage_LeavesOutWhatItDoesNotHave(t *testing.T) {
	st := stageState()
	st.Budget = 0
	p := stagePrice()
	p.Forms = []FormCost{{Form: "full", Stories: 0}, {Form: "brief", Stories: 1, USD: 0.5}, {Form: "mechanical", Stories: 0}}
	line := DesignStage(st, p, 480, "r", "2026-11-26T12:30:00Z")
	assert.NotContains(t, line, "budget", "no Budget line, no budget segment")
	assert.Contains(t, line, "forms: brief 1 story $0.50; loom flow roster r.", "a form with no stories is left out, and `story` is for one")
	assert.NotContains(t, line, "full 0")
	p.Forms = nil
	line = DesignStage(st, p, 480, "r", "2026-11-26T12:30:00Z")
	assert.NotContains(t, line, "forms:")
	assert.Contains(t, line, "manager $3.50; recon $0.75; premise $0.50; loom flow roster r.")
	st.Budget = 43.5
	assert.Contains(t, DesignStage(st, p, 480, "r", "e"), "budget $43.5;", "the budget's figure is as the Budget line gives it, not to two decimals")
}

func TestDesignStage_NoLinesIsNoDivision(t *testing.T) {
	assert.Contains(t, DesignStage(stageState(), stagePrice(), 0, "r", "e"), "0 plan lines, $0.00 per 1,000 lines")
}

// commitHarness is a draft ready to commit: its end time already memoized (the
// step reads the clock once, after its final check), a price, a plan of 480 lines and three drafted
// stories.
func commitHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, baseSkeleton())
	h.f.tools.priced = stagePrice()
	h.f.tools.planLines = 480
	presetEnd(t, h)
	return h
}

func presetEnd(t *testing.T, h *harness) {
	t.Helper()
	end, err := json.Marshal("2026-11-26T12:30:00Z")
	require.NoError(t, err)
	h.st.Memo = map[string]json.RawMessage{"end": end}
}

func commitStep(e *engine, tr *flowcore.Track) error {
	for i := range e.st.Stories {
		e.st.Stories[i].Row.Drafted = true
	}
	seed(e,
		Finding{Source: SourceSkeleton, State: FindingClosed, Text: "k"},
		Finding{Source: SourceAmendment, Stories: []string{"2"}, State: FindingFixed, Text: "f"},
		Finding{Source: SourcePremises, Stories: []string{"1"}, State: FindingFixed, Text: "p"},
		Finding{Source: SourceSeams, Stories: []string{"2"}, State: FindingAccepted, Text: "m"},
		Finding{Source: SourceReview, Stories: []string{"3"}, State: FindingOpen, Text: "r"})
	e.st.Summary.Open = []string{"M1"}
	return e.commit(tr)
}

func TestCommit_StampsPricesAndCommitsThePlanAndFillsTheSummary(t *testing.T) {
	h := commitHarness(t)
	_, err := h.on(t, commitStep)
	require.NoError(t, err)
	want := "**Design stage:** draft run p-draft, 2026-11-26T11:00:00Z to 2026-11-26T12:30:00Z UTC: $12.50 logged, $15.00 with estimated thinking; " +
		"480 plan lines, $26.04 per 1,000 lines; skeleton review $1.25; risk review $2.00; manager $3.50; recon $0.75; premise $0.50; budget $43; " +
		"forms: full 2 stories $9.00, mechanical 1 story $3.50; loom flow roster a71e5c0a4f9b."
	assert.Equal(t, []string{provisionalStage, want}, h.f.tools.stamps, "a provisional line to learn the plan's line count, then the real one")
	assert.Equal(t, want, h.st.DesignStage)
	assert.Equal(t, "2026-11-26T12:30:00Z", h.st.End, "the end time is the memoized one")
	assert.Equal(t, []string{planPath + "|docs(flow): draft p"}, h.f.tools.commits, "the plan, alone, with the subject of the contract")
	assert.GreaterOrEqual(t, h.f.tools.joins, 1, "the plan is joined, by the final check, before the stamp")
	assert.Equal(t, PhaseCommitted, h.st.Phase)
	sm := h.st.Summary
	assert.Equal(t, 3, sm.Drafted)
	assert.Equal(t, 12.5, sm.USD)
	assert.Equal(t, []SourceCount{
		{Source: SourceSkeleton, Found: 2, Closed: 1, Fixed: 1},
		{Source: SourcePremises, Found: 1, Fixed: 1},
		{Source: SourceSeams, Found: 1, Open: 1},
		{Source: SourceReview, Found: 1, Open: 1},
	}, sm.Sources, "an amendment is counted with the skeleton, an accepted or open finding as open")
	assert.Equal(t, []string{"M1"}, sm.Open)
}

func TestCommit_ARestartAfterTheStampStampsAndCommitsNothingTwice(t *testing.T) {
	h := commitHarness(t)
	_, err := h.on(t, commitStep)
	require.NoError(t, err)
	_, err = h.on(t, commitStep)
	require.NoError(t, err)
	assert.Len(t, h.f.tools.stamps, 2, "the provisional stamp and the real one are each made once, and a replay makes neither")
	assert.Len(t, h.f.tools.commits, 1, "the commit is made once")
}

func TestDesignStage_NamesTheModelsItHasNoPriceFor(t *testing.T) {
	p := stagePrice()
	p.USD, p.UnpricedModels = 12.4, []string{"claude-x-9"}
	line := DesignStage(stageState(), p, 480, "r", "e")
	assert.Contains(t, line, " UTC: $12.40 logged (partial: no price for claude-x-9), $15.00 with estimated thinking; ")
}

func TestCommit_PutsTheModelsWithNoPriceInTheSummary(t *testing.T) {
	h := commitHarness(t)
	h.f.tools.priced.UnpricedModels = []string{"claude-x-9"}
	_, err := h.on(t, commitStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"claude-x-9"}, h.st.Summary.UnpricedModels)
	assert.Contains(t, h.st.DesignStage, "logged (partial: no price for claude-x-9), ")
}

// The end time is read from the clock once and memoized (`end`): a restart
// after the stamp, with no memo preset and the clock a second on, keeps the
// first run's end and so its Design stage line.
func TestCommit_ARestartTakesTheMemoizedEndNotTheClock(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.priced = stagePrice()
	h.f.tools.planLines = 480
	_, err := h.on(t, commitStep)
	require.NoError(t, err)
	end, line := h.st.End, h.st.DesignStage
	require.NotEmpty(t, end)
	require.Contains(t, line, end, "the Design stage line holds the end time")
	time.Sleep(1100 * time.Millisecond) // the RFC 3339 time has second resolution: a clock read again would differ
	h.st.End, h.st.DesignStage = "", ""
	_, err = h.on(t, commitStep)
	require.NoError(t, err)
	assert.Equal(t, end, h.st.End, "the end time is the memoized one, not the clock's")
	assert.Equal(t, line, h.st.DesignStage)
	assert.Len(t, h.f.tools.stamps, 2, "and nothing is stamped again")
}

func TestCommit_AHookThatRefusesTheCommitIsACommitFailedQuestion(t *testing.T) {
	h := commitHarness(t)
	h.f.tools.refusals = 1
	_, err := h.on(t, commitStep)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, flowcore.KindCommitFailed, h.st.Question.Kind)
	assert.Equal(t, "commit:plan:draft:1", h.st.Question.Key)
	assert.Contains(t, h.st.Question.Text, "pre-commit: the plan fails lint")
	assert.Empty(t, h.f.tools.commits)
	require.NoError(t, h.st.Answer("retry", "", flowcore.FromOwner, ""))
	_, err = h.on(t, commitStep)
	require.NoError(t, err)
	assert.Len(t, h.f.tools.commits, 1, "the owner's retry commits again, once")
	assert.Equal(t, PhaseCommitted, h.st.Phase)
}

func TestCommit_ACheckThatFailsBeforeTheCommitIsAPlanCheckQuestionOnce(t *testing.T) {
	h := commitHarness(t)
	key := mgrName("check:1:head:1", 1)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if _, ok := f.mgrSeen[key]; ok {
			return "", nil
		}
		return "FAIL [plan] " + planPath + ": line 3: a second **Spec:** line", nil
	}
	h.f.mgr[key] = say("ANSWER: removed the second Spec line")
	var endAsked, endPriced string
	h.f.onMgr[key] = func() { endAsked = h.st.End }
	h.f.tools.onPrice = func() { endPriced = h.st.End }
	_, err := h.on(t, commitStep)
	require.NoError(t, err)
	assert.Equal(t, []string{key}, h.f.summary().Managers)
	assert.Equal(t, 1, h.f.tools.pricedAt, "the price is read after the check's question, so it counts the manager's call")
	assert.Empty(t, endAsked, "the draft has no end while the final check's question is open")
	assert.Equal(t, "2026-11-26T12:30:00Z", endPriced, "the end is set before the price, which counts nothing after it")
	assert.Len(t, h.f.tools.stamps, 2, "and the stamp's line holds that price")
	assert.Len(t, h.f.tools.commits, 1, "the plan is committed once the check holds")
}

// The price reads the state file, not the engine's memory: the first pass
// must have saved the end it just chose by the time it asks for the price.
func TestCommit_TheStateTheFirstPassPricesAlreadyCarriesTheEnd(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.priced = stagePrice()
	h.f.tools.planLines = 480
	var savedEnd string
	h.f.tools.onPrice = func() {
		saved, err := Load(h.f.path)
		require.NoError(t, err)
		savedEnd = saved.End
	}
	_, err := h.on(t, commitStep)
	require.NoError(t, err)
	assert.NotEmpty(t, h.st.End)
	assert.Equal(t, h.st.End, savedEnd, "the saved state the price reads has the end the price counts to")
}

func TestCommit_ACheckQuestionThatParksLeavesTheDraftWithNoEnd(t *testing.T) {
	h := commitHarness(t)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		return "FAIL [plan] " + planPath + ": line 3: a second **Spec:** line", nil
	}
	_, err := h.on(t, commitStep)
	require.ErrorIs(t, err, flowcore.ErrParked, "the manager has no answer, so the check's question is the owner's")
	assert.Empty(t, h.st.End, "a draft parked in the final check is still live: it has no end")
	assert.Zero(t, h.f.tools.pricedAt, "nothing is priced before the check holds")
	assert.Empty(t, h.f.tools.stamps)
	assert.Empty(t, h.f.tools.commits)
}

func TestCommit_ACheckThatStillFailsAfterTheAnswerIsAnErrorAndNothingIsCommitted(t *testing.T) {
	h := commitHarness(t)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		return "FAIL [plan] " + planPath + ": line 3: a second **Spec:** line", nil
	}
	h.f.mgr[mgrName("check:1:head:1", 1)] = say("ANSWER: nothing to amend")
	_, err := h.on(t, commitStep)
	require.Error(t, err)
	assert.NotErrorIs(t, err, flowcore.ErrParked)
	assert.ErrorContains(t, err, "fails its check")
	assert.Empty(t, h.f.tools.commits, "a plan that fails its check is not committed")
}

// A check failure inside a story's draft at the commit is that story's
// open-finding card, not the manager's plan-check question: the manager edits
// no draft. The card takes no accept (it parks again, saying why), and a typed
// decision goes to one fresh fixer of the story, which the next check confirms.
func TestCommit_ADraftFailureAtTheCommitIsTheOwnersCardAndATypedDecisionsFixerClearsIt(t *testing.T) {
	h := commitHarness(t)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.started["p-draft-s3-fix1"] {
			return "", nil
		}
		return draftFail(jm, "3", 4, "task heading outside any story: ### Task 9.9"), nil
	}
	_, err := h.on(t, commitStep)
	require.ErrorIs(t, err, flowcore.ErrParked)
	q := h.st.Question
	require.NotNil(t, q)
	assert.Equal(t, flowcore.KindOpenFinding, q.Kind, "a draft's failure is the owner's card, not a manager's plan-check question")
	assert.Equal(t, "open:P2", q.Key)
	assert.Equal(t, "3", q.Story)
	assert.Contains(t, q.Text, "task heading outside any story")
	assert.Contains(t, q.Text, "can't be committed or run")
	assert.Empty(t, h.f.managers, "the manager is not asked")
	assert.Empty(t, h.st.End, "a draft parked in the final check has no end")

	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.on(t, commitStep)
	require.ErrorIs(t, err, flowcore.ErrParked, "accept is not taken for a check failure")
	assert.Equal(t, "open:P2:2", h.st.Question.Key, "the card parks again")
	assert.Contains(t, h.st.Question.Text, "`accept` is not taken")
	assert.Empty(t, h.f.submitted(), "an accept starts no fixer")
	assert.Empty(t, h.f.tools.commits)

	require.NoError(t, h.st.Answer("Move the heading into a fence.", "", flowcore.FromOwner, ""))
	_, err = h.on(t, commitStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted(), "one fresh fixer of the story the failure is in")
	assert.Contains(t, h.f.briefs["p-draft-s3-fix1"], "findings/owner-S3.md")
	assert.Contains(t, h.f.files["findings/owner-S3.md"], "Move the heading into a fence.")
	assert.Equal(t, FindingFixed, h.st.findingByID("P2").State)
	require.Len(t, h.f.tools.commits, 2, "the decision's spec commit, then the plan")
	assert.Equal(t, planPath+"|docs(flow): draft p", h.f.tools.commits[1], "the plan is committed once the next check holds")
	assert.NotContains(t, h.st.Summary.Open, "P2")
}

func TestSourceCounts_OmitsASourceWithNoFindings(t *testing.T) {
	assert.Empty(t, sourceCounts(nil))
	got := sourceCounts([]Finding{{Source: SourceSeams, State: FindingWave}, {Source: SourceSeams, State: FindingUnapplied}})
	assert.Equal(t, []SourceCount{{Source: SourceSeams, Found: 2, Open: 2}}, got, "a finding waiting for the wave, or unapplied, is open")
}
