package flowdraft

import (
	"strings"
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
	assert.Contains(t, h.f.briefs["p-draft-s3-fix1"], "a lint", "a fix job of the join and check has no findings file, so its brief lists the findings")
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
	assert.Contains(t, s2, "/w/drafts/findings/S2.md", "the brief names the file the findings are in")
	assert.NotContains(t, s2, "M1", "and holds no finding of its own: the file does")
	assert.NotContains(t, s2, "the key moved to key.go")
	assert.Contains(t, h.f.files["findings/S2.md"], "- M1 [seams, Important]")
	assert.Contains(t, h.f.files["findings/S2.md"], "the key moved to key.go")
	s3 := h.f.briefs["p-draft-s3-fix1"]
	assert.Contains(t, h.f.files["findings/S3.md"], "- M1 [seams, Important]")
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
	assert.Contains(t, h.f.briefs[leftover], "which runs once after the fixers")
	assert.NotContains(t, h.f.briefs[leftover], "seams re-check", "no seams re-check runs before the wave")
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

func TestFixWave_RunsOnceOneFixerAStoryWithFindingsLeftToIt(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: M2: it would change a name Story 2 uses")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, State: FindingWave, Text: "a"},
			Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"3"}, State: FindingWave, Text: "b"},
			Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"1"}, Entry: true, Text: "an entry's, not the wave's"},
			Finding{Source: SourceReview, Severity: "Minor", Stories: []string{"2"}, Line: 3, Text: "open, not the wave's"})
		return e.fixWave(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s2-fix1", "p-draft-s3-fix1"}, h.f.submitted())
	assert.Equal(t, 2, h.st.Summary.WaveJobs)
	assert.Contains(t, h.f.briefs["p-draft-s2-fix1"], "wave job")
	assert.Contains(t, h.f.briefs["p-draft-s2-fix1"], "/w/drafts/findings/wave-S2.md")
	assert.NotContains(t, h.f.briefs["p-draft-s2-fix1"], "M1", "the findings are in the file")
	assert.Contains(t, h.f.files["findings/wave-S2.md"], "- M1 [seams, Important]")
	assert.NotContains(t, h.f.files["findings/wave-S2.md"], "R2.1", "only what is left to the wave")
	assert.Contains(t, h.f.files["findings/wave-S3.md"], "M2")
	assert.Equal(t, FindingFixed, h.st.findingByID("M1").State)
	assert.Equal(t, FindingUnapplied, h.st.findingByID("M2").State, "what a wave fixer leaves unapplied is the owner's: the wave runs once")
	assert.Equal(t, FindingOpen, h.st.findingByID("M3").State)
	assert.Equal(t, FindingOpen, h.st.findingByID("R2.1").State)
}

func TestFixWave_AFindingNoWaveJobTookIsUnappliedForTheOwner(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"9"}, State: FindingWave, Text: "names a story the plan lacks"},
			Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"1"}, Entry: true, State: FindingWave, Text: "an entry's"})
		return e.fixWave(tr)
	})
	require.NoError(t, err)
	assert.Empty(t, h.f.submitted(), "no wave job for either")
	assert.Zero(t, h.st.Summary.WaveJobs)
	assert.Equal(t, FindingUnapplied, h.st.findingByID("M1").State, "left in the wave, nobody would fix it or ask about it")
	assert.Equal(t, FindingUnapplied, h.st.findingByID("M2").State)
}

func TestFixWave_WithNothingLeftToItRunsNoFixer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, Text: "open, not the wave's"})
		return e.fixWave(tr)
	})
	require.NoError(t, err)
	assert.Empty(t, h.f.submitted())
	assert.Zero(t, h.st.Summary.WaveJobs)
}

// reviewedStory3 seeds what the review left: Story 3 read, its Critical
// finding fixed by a fixer that has run (so its draft differs from its copy).
func reviewedStory3(h *harness, e *engine) {
	h.f.started["p-draft-s3-fix1"] = true
	e.st.Summary.Reviewed = []string{"3"}
	e.st.Stories[2].Row.Review = "findings"
	seed(e, Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, State: FindingFixed, Text: "the lock is released before the write lands"},
		Finding{Source: SourceReview, Severity: "Minor", Stories: []string{"3"}, Line: 9, State: FindingFixed, Text: "a name"},
		Finding{Source: SourceReview, Severity: "Important", Stories: []string{"3"}, Line: 6, State: FindingClosed, Text: "closed already"})
}

func TestRiskRecheck_ReadsTheDiffAndFlipsTheFindingsTheReviewerAnswers(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-recheck1"}, h.f.submitted(), "one fresh reviewer for the story whose draft differs")
	assert.Equal(t, []string{"3"}, h.f.tools.copies["rechecking"], "the draft is copied to rechecking/ before the reviewer reads it")
	brief := h.f.briefs["p-draft-s3-recheck1"]
	assert.Contains(t, brief, "re-check: `diff -u /w/drafts/reviewing/S3.md /w/drafts/rechecking/S3.md`")
	assert.Contains(t, brief, "- R3.1 [Critical]: the lock is released before the write lands", "with no review file, the brief keeps the findings' text")
	assert.NotContains(t, brief, "findings/review-S3.md")
	assert.NotContains(t, brief, "R3.2", "a Minor finding is not asked about")
	assert.NotContains(t, brief, "R3.3", "nor a closed one")
	assert.Equal(t, "clean", h.st.Stories[2].Row.Review)
	assert.Equal(t, FindingFixed, h.st.findingByID("R3.1").State)
	assert.Contains(t, h.f.files["findings/review-S3.md"], "FIXED R3.1", "the report is appended to the story's review file")
}

func TestRiskRecheck_AnOpenAnswerKeepsTheFindingOpenAndANewFindingIsRecorded(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-recheck1"] = say("OPEN R3.1: the lock is still released before the write lands",
		"FINDING Important plan:102: the new retry loop never stops; bound it", "COVERAGE Tasks 3.2 read")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	r1 := h.st.findingByID("R3.1")
	assert.Equal(t, FindingOpen, r1.State)
	assert.Contains(t, r1.Text, "still open after the re-check: the lock is still released before the write lands")
	r4 := h.st.findingByID("R3.4")
	require.NotNil(t, r4)
	assert.Equal(t, Finding{ID: "R3.4", Source: SourceReview, Severity: "Important", Stories: []string{"3"}, Line: 5, State: FindingOpen, Text: "the new retry loop never stops; bound it"}, *r4,
		"a new finding takes the next id and a draft line of the plan as it stands")
	assert.Equal(t, "findings", h.st.Stories[2].Row.Review)
	assert.Contains(t, h.f.files["findings/review-S3.md"], "OPEN R3.1")
	assert.Contains(t, h.f.files["findings/review-S3.md"], "R3.4: FINDING Important plan:102 (draft line 5)")
}

func TestRiskRecheck_AnAnswerAboutAFindingItWasNotAskedIsLoggedAndChangesNothing(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-recheck1"] = say("FIXED R3.1", "FIXED R2.1", "OPEN R2.2: still there", "FINDING none", "COVERAGE Tasks 3.2 read")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		seed(e, Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"2"}, Line: 3, Text: "Story 2's, not Story 3's"},
			Finding{Source: SourceReview, Severity: "Important", Stories: []string{"2"}, Line: 8, State: FindingFixed, Text: "Story 2's, fixed"})
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, FindingFixed, h.st.findingByID("R3.1").State, "the finding it was asked about is flipped")
	assert.Equal(t, FindingOpen, h.st.findingByID("R2.1").State, "a stray FIXED for another story's finding does not fix it")
	assert.Equal(t, FindingFixed, h.st.findingByID("R2.2").State, "nor does a stray OPEN reopen one")
	log := h.f.files["findings/review-S3.md"]
	assert.Contains(t, log, "FIXED R2.1 (not asked about: ignored)")
	assert.Contains(t, log, "OPEN R2.2: still there (not asked about: ignored)")
}

func TestRiskRecheck_TheBriefNamesTheReviewFileThatHoldsTheEarlierFindings(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		e.reviews = map[string]string{"3": "# The plan review of Story 3\n"} // the review wrote findings/review-S3.md
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	brief := h.f.briefs["p-draft-s3-recheck1"]
	assert.Contains(t, brief, "/w/drafts/findings/review-S3.md")
	assert.Contains(t, brief, "- R3.1 [Critical]\n")
	assert.NotContains(t, brief, "the lock is released before the write lands", "the text is in the file")
}

func TestRiskRecheck_AReportThatLeavesAnAskedFindingUnansweredGoesToAFreshReviewer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-recheck1"] = say("FINDING none", "COVERAGE Tasks 3.2 read")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-recheck1", "p-draft-s3-recheck2"}, h.f.submitted(), "a report with no FIXED or OPEN for R3.1 is replaced once")
	assert.Empty(t, h.f.managers)
}

func TestRiskRecheck_OnlyAReviewedStoryWhoseDraftDiffersIsReread(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		e.st.Summary.Reviewed = []string{"3"}
		seed(e, Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, State: FindingFixed, Text: "x"})
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	assert.Empty(t, h.f.submitted(), "a draft no fixer touched is not re-checked")
	assert.Empty(t, h.f.tools.copies["rechecking"])

	h2 := newHarness(t, baseSkeleton())
	h2.f.started["p-draft-s2-fix1"] = true
	_, err = h2.fixing(t, func(e *engine, tr *flowcore.Track) error {
		e.st.Summary.Reviewed = []string{"3"}
		return e.riskRecheck(tr)
	})
	require.NoError(t, err)
	assert.Empty(t, h2.f.submitted(), "a story the review skipped is not re-checked, however its draft changed")
}

func TestAskOpen_AnAcceptLeavesTheFindingAndNamesItInTheSummary(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, Text: "Story 2 calls an item Story 1 never defines"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	q := h.st.Question
	require.NotNil(t, q)
	assert.Equal(t, flowcore.KindOpenFinding, q.Kind)
	assert.Equal(t, "open:M1", q.Key)
	assert.Equal(t, "2", q.Story)
	assert.Contains(t, q.Text, "Story 2 calls an item Story 1 never defines")
	assert.Empty(t, h.f.managers, "an open finding is the owner's: the manager only advises on it")
	assert.Equal(t, []string{mgrName("open:M1", 1)}, h.f.advisors)

	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Equal(t, FindingAccepted, h.st.findingByID("M1").State)
	assert.Equal(t, []string{"M1"}, h.st.Summary.Open)
	assert.Empty(t, h.f.submitted(), "an accepted finding starts no fixer")
}

// The card of an open finding carries the manager's advice: its context, its
// options with their pros and cons, and its pick, from one read-only step
// whose brief asks for a hand-over alone; an option the owner picks is a
// typed decision, and the replay asks for no advice again.
func TestAskOpen_TheCardCarriesTheManagersAdvice(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	name := mgrName("open:M1", 1)
	h.f.mgr[name] = say(
		"OWNER: Add the missing test, or leave it to the run's review?",
		"CONTEXT: The fixer dropped the claim; the wave put it back without the test.",
		"READING: The spec wants each failure path tested.",
		"OPTION: accept — leaves it. Pro: no more cost. Con: the run's review must catch it.",
		"OPTION: Story 2 adds a test whose division overflows — a fresh fixer writes it. Pro: the claim holds. Con: one more fixer.",
		"OPTION: stop — ends the draft.",
		"RECOMMEND: Story 2 adds a test whose division overflows")
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, Text: "Story 2 never tests the quotient's overflow"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	q := h.st.Question
	require.NotNil(t, q)
	assert.Equal(t, "open:M1", q.Key)
	assert.Equal(t, "The fixer dropped the claim; the wave put it back without the test.", q.Context)
	assert.Equal(t, "Story 2 adds a test whose division overflows", q.Recommend)
	assert.Equal(t, []flowcore.Option{
		{Answer: "accept", Note: "leaves it. Pro: no more cost. Con: the run's review must catch it."},
		{Answer: "Story 2 adds a test whose division overflows", Note: "a fresh fixer writes it. Pro: the claim holds. Con: one more fixer."},
	}, q.Options)
	assert.Equal(t, name, q.Manager, "a discussion resumes the advice's session")
	brief := h.f.briefs[name]
	assert.Contains(t, brief, "Story 2 never tests the quotient's overflow")
	assert.Contains(t, brief, "Never write `ANSWER:`")
	assert.Contains(t, brief, "Pro: <what it gains>. Con: <what it costs>.")
	assert.Empty(t, h.f.managers)
	assert.Empty(t, h.f.drops, "an advice step edits nothing, so nothing is kept or dropped")

	require.NoError(t, h.st.Answer("Story 2 adds a test whose division overflows", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Len(t, h.f.submitted(), 1, "the picked option is a typed decision: one fresh fixer")
	assert.Equal(t, 1, h.f.mgrCalls[name], "the replay asks for no advice again")
}

// A check failure takes no accept, so its card offers none, whatever the
// manager advised.
func TestAskOpen_ACheckFailuresCardOffersNoAcceptOption(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.mgr[mgrName("open:P1", 1)] = say(
		"OWNER: How should Story 3 hold its task?",
		"OPTION: accept — leaves it. Pro: cheap. Con: the commit fails.",
		"OPTION: Move the task under Story 3's heading — a fixer moves it. Pro: the check passes. Con: none.",
		"RECOMMEND: Move the task under Story 3's heading")
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourcePremises, Severity: "FAIL", Stories: []string{"3"}, Line: 4, Text: "task heading outside any story"})
		return e.askOpen(tr)
	})
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NotNil(t, h.st.Question)
	assert.Equal(t, []flowcore.Option{{Answer: "Move the task under Story 3's heading", Note: "a fixer moves it. Pro: the check passes. Con: none."}}, h.st.Question.Options)
}

func TestAskOpen_AStopStopsTheDraft(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, Text: "x"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, h.st.Answer("stop", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	assert.ErrorIs(t, err, flowcore.ErrStopped)
	assert.Empty(t, h.f.submitted())
}

func TestAskOpen_AFindingIsAskedOnlyWhileItIsOpenOrUnapplied(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	_, err := h.fixing(t, func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Stories: []string{"2"}, State: FindingFixed, Text: "a"},
			Finding{Source: SourceSeams, Stories: []string{"2"}, State: FindingClosed, Text: "b"},
			Finding{Source: SourceSeams, Stories: []string{"2"}, State: FindingAccepted, Text: "c"},
			Finding{Source: SourceSeams, Stories: []string{"2"}, State: FindingWave, Text: "d"})
		return e.askOpen(tr)
	})
	require.NoError(t, err)
	assert.Nil(t, h.st.Question, "nothing is open, so nothing is asked")
}

func TestAskOpen_ATypedDecisionGoesToOneFreshFixerForEachStoryItNames(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2", "3"}, Text: "a seam"},
			Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, State: FindingUnapplied, Text: "a lock (unapplied: it is the entry's)"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:M1", h.st.Question.Key)
	require.NoError(t, h.st.Answer("Use two locks, one a store.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:R3.1", h.st.Question.Key, "one question a finding, in order, each on its own")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)

	assert.Equal(t, []string{"p-draft-s2-fix1", "p-draft-s3-fix1"}, h.f.submitted(), "one fixer a story the decided finding names, none for the accepted one")
	for _, story := range []string{"2", "3"} {
		brief := h.f.briefs["p-draft-s"+story+"-fix1"]
		assert.NotContains(t, brief, "Use two locks", "the decision is in the file, not in the brief")
		assert.Contains(t, h.f.files["findings/owner-S"+story+".md"], "Owner's decision: Use two locks, one a store.", story)
		assert.Contains(t, brief, "/w/drafts/findings/owner-S"+story+".md", story)
		assert.Contains(t, h.f.files["findings/owner-S"+story+".md"], "Use two locks, one a store.", story)
	}
	assert.NotContains(t, h.f.briefs["p-draft-s3-fix1"], "R3.1", "the accepted finding is not in the fixer's brief")
	assert.Equal(t, FindingFixed, h.st.findingByID("M1").State)
	assert.Equal(t, FindingAccepted, h.st.findingByID("R3.1").State)
	assert.Equal(t, []string{"R3.1"}, h.st.Summary.Open)
	require.NotEmpty(t, h.f.amends)
	assert.Contains(t, h.f.amends[0], "Use two locks", "the decision is recorded in the spec's answers")
	assert.Contains(t, h.f.amends[0], "a seam", "with the question the owner answered, whose text holds the finding")
	assert.Equal(t, 1, h.f.tools.checks, "the fixes are joined and checked once")
}

func TestAskOpen_ADecisionOnAnEntryFindingIsRecordedAndStartsNoFixer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"2"}, Entry: true, Text: "its Files line omits a.go"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, h.st.Answer("Add a.go to the Files line.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Empty(t, h.f.submitted(), "an entry is no drafter's")
	f := h.st.findingByID("M1")
	assert.Equal(t, FindingAccepted, f.State)
	assert.Contains(t, f.Text, "Owner's decision: Add a.go to the Files line.")
	require.NotEmpty(t, h.f.amends)
	assert.Contains(t, h.f.amends[0], "Add a.go to the Files line.", "the decision is recorded in the spec, whoever applies it")
}

func TestAskOpen_ADecisionOnAnUnappliedFindingEndsItFixed(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, State: FindingUnapplied, Text: "a lock (unapplied: it is the entry's)"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:R3.1", h.st.Question.Key, "an unapplied finding is asked about")
	require.NoError(t, h.st.Answer("Take the lock before the write.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted())
	assert.Equal(t, FindingFixed, h.st.findingByID("R3.1").State, "the owner decided and the fixer applied it: the finding is fixed, not counted open")
	assert.Empty(t, h.st.Summary.Open)
	assert.Equal(t, 0, h.st.Stories[2].Row.Findings)
}

func TestAskOpen_AFindingTheOwnersFixerCannotApplyIsAcceptedAndNamed(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: M1: the entry forbids it")
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"3"}, Text: "a seam"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, h.st.Answer("Use two locks.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	m1 := h.st.findingByID("M1")
	assert.Equal(t, FindingAccepted, m1.State, "the owner decided and the fixer could not apply it: it is accepted, not left unasked")
	assert.Contains(t, m1.Text, "(unapplied: the entry forbids it)")
	assert.Equal(t, []string{"M1"}, h.st.Summary.Open)
	assert.Empty(t, h.f.managers, "no question is asked about it again")
}

// A check that fails in a draft after the owner's fixes is an open-finding
// card of its own, and takes no accept: the card parks again, and a typed
// decision goes to one fresh fixer of the story, which the commit's final
// check confirms.
func TestAskOpen_ACheckFailureAfterTheOwnersFixIsTheOwnersCardAndTakesNoAccept(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.started["p-draft-s3-fix2"] {
			return "", nil
		}
		return draftFail(jm, "3", 4, "task heading outside any story: ### Task 9.9"), nil
	}
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceSeams, Severity: "Important", Stories: []string{"3"}, Text: "a seam"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, h.st.Answer("Use two locks.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	q := h.st.Question
	assert.Equal(t, "open:P1", q.Key, "the check's failure in the draft is the owner's card")
	assert.Equal(t, flowcore.KindOpenFinding, q.Kind)
	assert.Contains(t, q.Text, "can't be committed or run")
	assert.Empty(t, h.f.managers, "no plan-check question: the manager edits no draft")

	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:P1:2", h.st.Question.Key, "accept on a check failure parks the same card again")
	assert.Contains(t, h.st.Question.Text, "`accept` is not taken")
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted())
	assert.NotEqual(t, FindingAccepted, h.st.findingByID("P1").State)

	require.NoError(t, h.st.Answer("Drop the heading.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1", "p-draft-s3-fix2"}, h.f.submitted(), "one fresh fixer on the decision")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
	assert.Equal(t, FindingFixed, h.st.findingByID("M1").State)
	assert.Empty(t, h.st.Summary.Open)
}

func TestAskOpen_AnAcceptOnACheckFailureParksTheCardAgain(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourcePremises, Severity: "FAIL", Stories: []string{"3"}, Line: 4, Text: "task heading outside any story"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Contains(t, h.st.Question.Text, "can't be committed or run")
	assert.NotContains(t, h.st.Question.Text, "`accept` leaves it")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:P1:2", h.st.Question.Key)
	assert.Equal(t, FindingOpen, h.st.findingByID("P1").State)
	assert.Empty(t, h.st.Summary.Open)
}

// accept still leaves a finding of any other source (a review's here), and a
// WARN of the check, which blocks nothing.
func TestAskOpen_AnAcceptOnAReviewFindingStillLeavesIt(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		seed(e, Finding{Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, Text: "a lock"},
			Finding{Source: SourcePremises, Severity: "WARN", Stories: []string{"3"}, Line: 5, Text: "a lint"})
		return e.askOpen(tr)
	}
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Contains(t, h.st.Question.Text, "`accept` leaves it")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:P1", h.st.Question.Key, "the WARN is asked next")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Equal(t, FindingAccepted, h.st.findingByID("R3.1").State)
	assert.Equal(t, FindingAccepted, h.st.findingByID("P1").State)
	assert.Equal(t, []string{"R3.1", "P1"}, h.st.Summary.Open)
	assert.Empty(t, h.f.submitted())
}

// recheckRaises is the re-check of reviewedStory3's Story 3 answering R3.1
// FIXED and raising lines, its new FINDING lines, which take R3.4 on.
func recheckRaises(h *harness, lines ...string) func(e *engine, tr *flowcore.Track) error {
	h.f.reports["p-draft-s3-recheck1"] = say(append(append([]string{"FIXED R3.1"}, lines...), "COVERAGE Tasks 3.2 read")...)
	return func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		if err := e.riskRecheck(tr); err != nil {
			return err
		}
		return e.askOpen(tr)
	}
}

// A Minor finding the re-check raised is no card: it goes to a fixer of its
// story's draft, joined and checked once, while an Important one is still the
// owner's card. The owner's accepts are named afresh, so an accept of the
// Minor's card an older build recorded is not named.
func TestAskOpen_AMinorFindingTheRecheckRaisedGoesToAFixerWithNoCard(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.st.Summary.Open = []string{"R3.4"} // an older build's pass, which asked the Minor's card and was told accept
	run := recheckRaises(h, "FINDING Minor plan:105: the comment names the old lock", "FINDING Important plan:106: the retry never stops; bound it")
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:R3.5", h.st.Question.Key, "the Important finding is the owner's card, and the Minor one asks nothing first")
	assert.Equal(t, []string{"p-draft-s3-recheck1"}, h.f.submitted(), "no fixer runs before the owner has answered")

	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-minorfix1", "p-draft-s3-recheck1"}, h.f.submitted(), "one fixer for the Minor finding's story")
	assert.Empty(t, h.f.managers, "the manager is not asked about it either")
	brief := h.f.briefs["p-draft-s3-minorfix1"]
	assert.Contains(t, brief, "/w/drafts/findings/minor-S3.md")
	assert.Contains(t, brief, "Your fix is joined and checked once and is not reviewed again.")
	assert.NotContains(t, brief, "the comment names the old lock", "the finding is in the file, not in the brief")
	assert.NotContains(t, brief, "owner-S3.md", "no owner's decision, so no owner's file")
	assert.Contains(t, h.f.files["findings/minor-S3.md"], "R3.4 [review, Minor] Story 3 (draft line 8): the comment names the old lock")
	assert.NotContains(t, h.f.files["findings/minor-S3.md"], "R3.5", "the accepted finding is not the fixer's")
	assert.Equal(t, FindingFixed, h.st.findingByID("R3.4").State)
	assert.Equal(t, FindingAccepted, h.st.findingByID("R3.5").State)
	assert.Equal(t, []string{"R3.5"}, h.st.Summary.Open, "only what the owner accepted on this build")
	assert.Equal(t, []string{"R3.4"}, h.st.Summary.Minors)
	assert.Equal(t, 1, h.f.tools.checks, "the fix is joined and checked once")
}

// The story's one fixer carries the owner's decision and the re-check's Minor
// finding together, each in its own file; a Minor finding it leaves unapplied
// is accepted, named among the Minors and not among the owner's.
func TestAskOpen_AMinorFindingSharesItsStorysFixerAndOneLeftUnappliedIsAccepted(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-s3-minorfix1"] = say("UNAPPLIED: R3.4: the comment is in the entry's quoted block")
	run := recheckRaises(h, "FINDING Minor plan:105: the comment names the old lock", "FINDING Important plan:106: the retry never stops; bound it")
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, h.st.Answer("Bound the retry at three tries.", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)

	assert.Equal(t, []string{"p-draft-s3-minorfix1", "p-draft-s3-recheck1"}, h.f.submitted(), "one fixer a story, never two on one draft")
	brief := h.f.briefs["p-draft-s3-minorfix1"]
	assert.Contains(t, brief, "/w/drafts/findings/owner-S3.md")
	assert.Contains(t, brief, "/w/drafts/findings/minor-S3.md")
	assert.Equal(t, 1, strings.Count(brief, "joined and checked once"), "said once, by the owner's note")
	assert.Contains(t, h.f.files["findings/owner-S3.md"], "Owner's decision: Bound the retry at three tries.")
	assert.NotContains(t, h.f.files["findings/owner-S3.md"], "R3.4")
	assert.Contains(t, h.f.files["findings/minor-S3.md"], "R3.4")
	assert.NotContains(t, h.f.files["findings/minor-S3.md"], "R3.5")
	assert.Equal(t, FindingFixed, h.st.findingByID("R3.5").State)
	r4 := h.st.findingByID("R3.4")
	assert.Equal(t, FindingAccepted, r4.State, "left unapplied, it is accepted with no card")
	assert.Contains(t, r4.Text, "(unapplied: the comment is in the entry's quoted block)")
	assert.Empty(t, h.st.Summary.Open, "the owner accepted nothing")
	assert.Equal(t, []string{"R3.4"}, h.st.Summary.Minors)
	h.st.Status = flowcore.Done
	text := SummaryText(h.st)
	assert.Contains(t, text, "Left open by the owner: none.")
	assert.Contains(t, text, "Re-check Minors sent to a fixer with no card: R3.4; left open: R3.4.")
}

// Only the re-check's new Minor findings skip the card: a Minor finding of the
// first review left unapplied, and the re-check's Critical and SPEC ones, are
// still the owner's.
func TestAskOpen_OnlyTheRechecksNewMinorFindingsSkipTheCard(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	run := func(e *engine, tr *flowcore.Track) error {
		reviewedStory3(h, e)
		seed(e, Finding{Source: SourceReview, Severity: "Minor", Stories: []string{"3"}, Line: 7, State: FindingUnapplied, Text: "a name (unapplied: the contract quotes it)"})
		if err := e.riskRecheck(tr); err != nil {
			return err
		}
		return e.askOpen(tr)
	}
	h.f.reports["p-draft-s3-recheck1"] = say("FIXED R3.1", "FINDING Critical plan:106: the write races the read", "SPEC plan:107: the entry mandates one lock", "COVERAGE Tasks 3.2 read")
	_, err := h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:R3.4", h.st.Question.Key, "the first review's unapplied Minor is still asked")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:R3.5", h.st.Question.Key, "the re-check's Critical finding is asked")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, "open:R3.6", h.st.Question.Key, "and its SPEC finding")
	require.NoError(t, h.st.Answer("accept", "", flowcore.FromOwner, ""))
	_, err = h.fixing(t, run)
	require.NoError(t, err)
	assert.Empty(t, h.st.Summary.Minors)
	assert.Equal(t, []string{"p-draft-s3-recheck1"}, h.f.submitted())
}
