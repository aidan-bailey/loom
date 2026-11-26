package flowdraft

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// joinFixing is a harness whose check fails on Story 3's draft until a fix agent
// of it has been submitted, and the run that gives that draft its fix job.
func (h *harness) joinFixing(t *testing.T) (*engine, error) {
	t.Helper()
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.fixed("3") {
			return "", nil
		}
		return draftFail(jm, "3", 4, "a lint"), nil
	}
	return h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
}

func TestFixJob_AFixerThatFailsParksForTheOwnerAndItsFindingIsNotFixed(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = flowcore.Report{Status: "failed", Why: "the job was killed"}
	_, err := h.joinFixing(t)
	require.ErrorIs(t, err, flowcore.ErrParked, "a fix job runs on a fork: its failure parks for the owner")
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindAgentFailed, h.st.Question.Kind)
	assert.Equal(t, "failed:p-draft-s3-fix1", h.st.Question.Key)
	assert.Equal(t, FindingOpen, h.st.findingByID("P1").State, "a fixer whose report fails fixed nothing")
	assert.Empty(t, h.st.Stories[2].Row.Fixer)

	require.NoError(t, h.st.Answer("retry", "", flowcore.FromOwner, ""))
	_, err = h.joinFixing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1", "p-draft-s3-fix2"}, h.f.submitted(), "a retry starts the next fix step")
	assert.Equal(t, h.f.briefs["p-draft-s3-fix1"], h.f.briefs["p-draft-s3-fix2"], "with the same findings")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
	assert.Equal(t, "p-draft-s3-fix2", h.st.Stories[2].Row.Fixer, "the row names the step that fixed it")
}

func TestFixJob_AFixerThatAsksForContextIsAgentFailedAndTheOwnersDecisionGoesToTheNext(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = asksContext("Which file holds the key?")
	_, err := h.joinFixing(t)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, flowcore.KindAgentFailed, h.st.Question.Kind)
	assert.Contains(t, h.st.Question.Text, "it asked for context in a fix job")
	assert.Contains(t, h.st.Question.Text, "Which file holds the key?")
	assert.Equal(t, FindingOpen, h.st.findingByID("P1").State)

	require.NoError(t, h.st.Answer("the key is in key.go", "", flowcore.FromOwner, ""))
	_, err = h.joinFixing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1", "p-draft-s3-fix2"}, h.f.submitted())
	assert.Contains(t, h.f.briefs["p-draft-s3-fix2"], "the key is in key.go", "the decision is in the next fixer's brief")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
}

// fixing runs fn on the main track with the plan as the fake joins it and
// the plan kept as the fix round keeps it when it begins.
func (h *harness) fixing(t *testing.T, fn func(e *engine, tr *flowcore.Track) error) (*engine, error) {
	t.Helper()
	return h.on(t, func(e *engine, tr *flowcore.Track) error {
		e.jm = h.f.joinMap()
		if err := e.fx.KeepPlan(fixRoundName(e.st.ID)); err != nil { // the round's start, as fixRound saves it
			return err
		}
		return fn(e, tr)
	})
}

// seed adds findings to the engine's state, as the earlier steps do.
func seed(e *engine, fs ...Finding) {
	for _, f := range fs {
		e.st.addFinding(f)
	}
}

func fixStage(e *engine, tr *flowcore.Track) error { return e.fixStage(tr) }

// seedFour is P1 (Story 1's draft), M1 (Stories 2 and 3), M2 (Story 1's
// entry) and R3.1 (Story 3's draft).
func seedFour(e *engine) {
	seed(e,
		Finding{Source: SourcePremises, Severity: "COSMETIC", Stories: []string{"1"}, Line: 2, Text: "plan:19 | STALE | COSMETIC | a.go:7 | moved"},
		Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2", "3"}, Text: "Story 3 calls Judge.Open that Story 2 defines as Judge.Opened"},
		Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"1"}, Entry: true, Text: "its Files line omits a.go"},
		Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, Text: "the lock is released before the write lands"},
	)
}

func TestFixStage_TriagesOnceThenGivesEachStoryItsFindings(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	key := mgrName("triage:1", 1)
	h.f.mgr[key] = say("ANSWER: decided where the key lives", "CLOSE: R3.1: the caller already holds the lock", "FIX: 2: the key moved to key.go")
	h.f.onMgr[key] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[0].Files = []string{"a.go"} }) } // the amendment of Story 1's entry
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seedFour(e)
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{key}, h.f.summary().Managers, "one triage question for the whole round")
	assert.Contains(t, h.f.briefs[key], "Kind: triage")
	assert.Contains(t, h.f.briefs[key], "/w/drafts/findings/index.md", "the manager reads the index")
	index := h.f.files["findings/index.md"]
	for _, want := range []string{"P1 [premises, COSMETIC] Story 1 (draft line 2)", "M1 [seams, Important] Story 2, Story 3", "M2 [seams, Important] Story 1 (entry)", "R3.1 [review, Critical] Story 3 (draft line 4)"} {
		assert.Contains(t, index, want)
	}

	assert.Equal(t, []string{"p-draft-s1-fix1", "p-draft-s2-fix1", "p-draft-s3-fix1"}, h.f.submitted(), "one fixer for each story with findings of its draft")
	states := map[string]string{}
	for _, f := range h.st.Findings {
		states[f.ID] = f.State
	}
	assert.Equal(t, map[string]string{"P1": FindingFixed, "M1": FindingFixed, "M2": FindingFixed, "R3.1": FindingClosed, "F1": FindingFixed}, states,
		"an entry's finding is fixed by the manager's amendment (the plan above its marker changed), a closed one is closed with its reason, and the FIX: line is a finding of its own")
	assert.Contains(t, h.st.findingByID("R3.1").Text, "(closed: the caller already holds the lock)")

	s2 := h.f.briefs["p-draft-s2-fix1"]
	assert.Contains(t, s2, "- M1 [Important]")
	assert.Contains(t, s2, "- F1: the key moved to key.go")
	assert.Contains(t, s2, "/w/drafts/findings/S2.md", "the brief names the file the same findings are in")
	s3 := h.f.briefs["p-draft-s3-fix1"]
	assert.Contains(t, s3, "- M1 [Important]")
	assert.NotContains(t, s3, "R3.1", "a closed finding is not given to a fixer")
	assert.NotContains(t, h.f.briefs["p-draft-s1-fix1"], "its Files line omits a.go", "an entry's finding is no fixer's")
	assert.Contains(t, h.f.files["findings/S3.md"], "M1")
	assert.NotContains(t, h.f.files["findings/S3.md"], "R3.1")
	assert.Equal(t, "p-draft-s2-fix1", h.st.Stories[1].Row.Fixer)
}

func TestFixStage_WithNothingOpenAsksNoQuestionAndStartsNoFixer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSkeleton, Stories: []string{"2"}, State: FindingFixed, Text: "settled"},
			Finding{Source: SourceReview, Severity: "Minor", Stories: []string{"3"}, State: FindingClosed, Text: "closed"})
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	assert.Empty(t, h.f.managers)
	assert.Empty(t, h.f.submitted())
	assert.Empty(t, h.f.files["findings/index.md"])
}

func TestFixStage_AnOwnersContinueSettlesByHandAndTheFindingsStayForTheFixers(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	key := mgrName("triage:1", 1)
	h.f.mgr[key] = say("OWNER: the findings contradict each other", "READING: the spec is silent", "RECOMMEND: keep Story 2's")
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, Text: "x"})
		return e.fixStage(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, flowcore.KindTriage, h.st.Question.Kind)
	assert.Equal(t, "triage:1", h.st.Question.Key)
	assert.Empty(t, h.f.submitted(), "no fixer starts while the triage is open")
	require.NoError(t, h.st.Answer("continue", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s2-fix1"}, h.f.submitted(), "the owner's continue settles it by hand: the findings go to their fixers as they are")
}

func TestFixStage_AFixerThatLeavesAFindingUnappliedIsAskedAsLeftoverAndAWaveLineSendsItToTheWave(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: M1: it is the contract's to change")
	leftover := mgrName("leftover:1", 1)
	h.f.mgr[leftover] = say("ANSWER: wave it", "WAVE: M1: 2, 3", "FIX: 2: the key moved to key.go")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"3"}, Text: "Story 3 uses a name Story 2 renamed"})
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{mgrName("triage:1", 1), leftover}, h.f.managers, "triage first, then the leftover, which reads each fixer's reason")
	assert.Contains(t, h.f.briefs[leftover], "unapplied: it is the contract's to change")
	m1 := h.st.findingByID("M1")
	assert.Equal(t, FindingWave, m1.State)
	assert.Equal(t, []string{"2", "3"}, m1.Stories, "the wave line names the stories whose fix waits")
	f1 := h.st.findingByID("F1")
	require.NotNil(t, f1)
	assert.Equal(t, FindingWave, f1.State, "a draft the leftover's answer touches is fixed in the wave, whose fixers have not run yet")
}

func TestFixStage_ACloseLineClosesAnUnappliedFindingAndOneSettledNeitherWayStaysUnapplied(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: M1: it is the contract's to change", "UNAPPLIED: R3.1: the entry mandates it")
	h.f.mgr[mgrName("leftover:1", 1)] = say("ANSWER: settled", "CLOSE: M1: the contract already says it")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"3"}, Text: "m"},
			Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, Text: "r"})
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, FindingClosed, h.st.findingByID("M1").State)
	assert.Equal(t, FindingUnapplied, h.st.findingByID("R3.1").State, "a finding the manager settles neither way is the owner's after the wave")
}

func TestFixStage_AFindingNamingTwoStoriesStaysUnappliedWhicheverFixerLeftIt(t *testing.T) {
	for _, who := range []string{"2", "3"} {
		h := newHarness(t, baseSkeleton())
		h.f.reports["p-draft-s"+who+"-fix1"] = say("UNAPPLIED: M1: it is the contract's to change")
		_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
			seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2", "3"}, Text: "a seam"})
			return e.fixStage(tr)
		})
		require.NoError(t, err, who)
		assert.Equal(t, FindingUnapplied, h.st.findingByID("M1").State, "Story %s's fixer left it, whatever order the forks ended in", who)
		assert.Equal(t, []string{"p-draft-s2-fix1", "p-draft-s3-fix1"}, h.f.submitted())
	}
}

func TestFixStage_TheReasonsOfAFindingBothFixersLeftAreAppendedInStoryOrder(t *testing.T) {
	for i := 0; i < 10; i++ {
		h := newHarness(t, baseSkeleton())
		h.f.reports["p-draft-s2-fix1"] = say("UNAPPLIED: M1: reason two")
		h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: M1: reason three")
		_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
			seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2", "3"}, Text: "a seam"})
			return e.fixStage(tr)
		})
		require.NoError(t, err)
		assert.Equal(t, "a seam (unapplied: reason two) (unapplied: reason three)", h.st.findingByID("M1").Text, "the forks settle nothing: the text is the same whichever fork ended first (run %d)", i)
	}
}

func TestFixStage_AnEntryFindingTheTriageLeftTheEntryUnchangedForStaysOpen(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"1"}, Entry: true, Text: "its Files line omits a.go"})
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{mgrName("triage:1", 1)}, h.f.managers)
	assert.Equal(t, FindingOpen, h.st.findingByID("M1").State, "the manager answered without amending the plan above its marker: the finding is still the owner's to settle")
	assert.Empty(t, h.f.submitted(), "an entry is no drafter's")
}

func TestFixStage_AWaveLineForAnEntryFindingOrAnUnknownStoryIsIgnored(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("triage:1", 1)] = say("ANSWER: triaged", "WAVE: M2: 3")
	h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: M1: not mine to change")
	h.f.mgr[mgrName("leftover:1", 1)] = say("ANSWER: wave it", "WAVE: M1: 9")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"3"}, Text: "m"},
			Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"1"}, Entry: true, Text: "an entry's"})
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	m1 := h.st.findingByID("M1")
	assert.Equal(t, FindingUnapplied, m1.State, "a WAVE: line naming only a story the plan lacks settles nothing: the finding stays the owner's")
	assert.Equal(t, []string{"3"}, m1.Stories)
	m2 := h.st.findingByID("M2")
	assert.Equal(t, FindingOpen, m2.State, "a WAVE: line for an entry's finding settles nothing: no wave fixer takes an entry")
	assert.Equal(t, []string{"1"}, m2.Stories)
}

func TestFixStage_AnUnappliedFindingOfAnEarlierFixJobIsTriagedAgain(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourcePremises, Severity: "FAIL", Stories: []string{"3"}, Line: 4, State: FindingUnapplied, Text: "a lint (unapplied: it is the contract's)"})
		return e.fixStage(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{mgrName("triage:1", 1)}, h.f.managers, "the check step's unapplied finding is part of the round's triage")
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted(), "and goes to a fixer once the contract is settled")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
}
