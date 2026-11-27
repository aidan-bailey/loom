package flowdraft

import (
	"fmt"
	"slices"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reviewing runs the seams and the reviews over the harness's state, the plan
// as the fake joins it.
func (h *harness) reviewing(t *testing.T) (*engine, error) {
	t.Helper()
	return h.on(t, func(e *engine, tr *flowcore.Track) error {
		e.jm = h.f.joinMap()
		return e.reviewStep(tr)
	})
}

// reviewStory3 selects Story 3 for a risk review.
func reviewStory3(f *fakeFX) {
	f.tools.sel = func(f *fakeFX) ([]Selected, string) {
		var sel []Selected
		for _, e := range f.skeleton.Stories {
			c := Selected{ID: e.ID, Why: "skip"}
			if e.ID == "3" {
				c = Selected{ID: "3", Review: true, Why: "review (landmines: risky.Call())"}
			}
			sel = append(sel, c)
		}
		return sel, ""
	}
}

func TestReviewStep_TheReconAlwaysRunsAndItsFindingsAreNumbered(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-seams1"] = say("FINDING Critical Story 2, Story 3: Story 3 calls Judge.Open (D/S3.md:10) that Story 2 defines as Judge.Opened (D/S2.md:8)",
		"FINDING Important Story 1 ENTRY: its Files line omits a.go", "COVERAGE packet read")
	_, err := h.reviewing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-seams1"}, h.f.submitted(), "no story selected, so the recon alone")
	assert.Equal(t, []bool{false}, h.f.tools.packets, "the packet is the full one")
	assert.Equal(t, []string{"1", "2", "3"}, h.f.tools.copies["reviewing"], "every draft is copied before the batch, a skipped story's too")
	brief := h.f.briefs["p-draft-seams1"]
	assert.Contains(t, brief, "/w/drafts/packets/seams.md")
	assert.Contains(t, brief, planPath)
	assert.NotContains(t, brief, "**Parallel:**", "the skeleton declares no pair")
	assert.Equal(t, []Finding{
		{ID: "M1", Source: SourceSeams, Severity: "Critical", Stories: []string{"2", "3"}, State: FindingOpen,
			Text: "Story 3 calls Judge.Open (D/S3.md:10) that Story 2 defines as Judge.Opened (D/S2.md:8)"},
		{ID: "M2", Source: SourceSeams, Severity: "Important", Stories: []string{"1"}, Entry: true, State: FindingOpen,
			Text: "its Files line omits a.go"},
	}, h.st.Findings)
	file := h.f.files["findings/seams.md"]
	assert.Contains(t, file, "M1: FINDING Critical Story 2, Story 3: Story 3 calls Judge.Open")
	assert.Contains(t, file, "M2: FINDING Important Story 1 ENTRY: its Files line omits a.go")
	assert.Contains(t, file, "COVERAGE packet read")
	assert.Equal(t, PhaseReviewing, h.st.Phase)
}

func TestReviewStep_ASkeletonWithPairsAsksTheFourthQuestion(t *testing.T) {
	sk := baseSkeleton()
	sk.Parallel = []string{"1+2"}
	h := newHarness(t, sk)
	_, err := h.reviewing(t)
	require.NoError(t, err)
	assert.Contains(t, h.f.briefs["p-draft-seams1"], "1+2")
	assert.Contains(t, h.f.briefs["p-draft-seams1"], "4. ")
}

func TestReviewStep_AMarkedStoryGetsOneRiskReviewerBesideTheRecon(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	reviewStory3(h.f)
	h.f.reports["p-draft-s3-risk1"] = say("FINDING Critical plan:101: the lock is released before the write lands; hold it across the write",
		"FINDING Minor plan:110: the test never injects the failure; inject it", "COVERAGE Tasks 3.2 read")
	_, err := h.reviewing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-risk1", "p-draft-seams1"}, h.f.submitted(), "one reviewer for the marked story, none for a skipped one")
	brief := h.f.briefs["p-draft-s3-risk1"]
	for _, want := range []string{"Story 3", "plan lines 90 to 127", "base0", "Story 3: review (landmines: risky.Call())", "/w/drafts/risk/S3.md", "/w/drafts/profile.md"} {
		assert.Contains(t, brief, want)
	}
	assert.Equal(t, []Finding{
		{ID: "R3.1", Source: SourceReview, Severity: "Critical", Stories: []string{"3"}, Line: 4, State: FindingOpen, Text: "the lock is released before the write lands; hold it across the write"},
		{ID: "R3.2", Source: SourceReview, Severity: "Minor", Stories: []string{"3"}, Line: 13, State: FindingOpen, Text: "the test never injects the failure; inject it"},
	}, h.st.Findings, "a plan line becomes the story's draft line, Minor findings included")
	assert.Contains(t, h.f.files["findings/review-S3.md"], "R3.1: FINDING Critical plan:101 (draft line 4): the lock is released")
	assert.Contains(t, h.f.files["findings/review-S3.md"], "COVERAGE Tasks 3.2 read")
	assert.Equal(t, "findings", h.st.Stories[2].Row.Review, "a Critical finding is open")
	assert.Equal(t, "skipped", h.st.Stories[0].Row.Review)
	assert.Equal(t, "skipped", h.st.Stories[1].Row.Review)
	assert.Equal(t, []string{"3"}, h.st.Summary.Reviewed)
	assert.Equal(t, []string{"1", "2"}, h.st.Summary.Skipped)
	assert.Equal(t, 2, h.st.Stories[2].Row.Findings)
}

func TestReviewStep_AReviewWithOnlyMinorFindingsIsClean(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	reviewStory3(h.f)
	h.f.reports["p-draft-s3-risk1"] = say("FINDING Minor plan:110: the test never injects the failure; inject it", "COVERAGE Tasks 3.2 read")
	_, err := h.reviewing(t)
	require.NoError(t, err)
	assert.Equal(t, "clean", h.st.Stories[2].Row.Review, "a story's review is clean when no Critical, Important or SPEC finding is open")
	assert.Len(t, h.st.Findings, 1, "the Minor finding is kept for the fix job")
}

func TestReviewStep_ASpecFindingIsADesignFindingQuestionAndItsAnswerTheFindingsDecision(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	reviewStory3(h.f)
	h.f.reports["p-draft-s3-risk1"] = say("SPEC plan:105: the entry mandates one lock for both stores, which deadlocks two callers; split the lock", "COVERAGE Tasks 3.2 read")
	_, err := h.reviewing(t)
	require.ErrorIs(t, err, flowcore.ErrParked, "the manager hands it over: the manager is not scripted")
	q := h.st.Question
	require.NotNil(t, q)
	assert.Equal(t, flowcore.KindDesignFinding, q.Kind)
	assert.Equal(t, "spec:3:1:1", q.Key)
	assert.Equal(t, "3", q.Story)
	assert.Contains(t, q.Text, "one lock for both stores")

	round2 := mgrName("spec:3:1:2", 1)
	h.f.mgr[round2] = say("ANSWER: use two locks")
	require.NoError(t, h.st.Answer("Use two locks, one a store.", "", flowcore.FromOwner, ""))
	_, err = h.reviewing(t)
	require.NoError(t, err)
	f := h.st.findingByID("R3.1")
	require.NotNil(t, f)
	assert.Equal(t, "SPEC", f.Severity)
	assert.Equal(t, 8, f.Line, "plan line 105 is draft line 8")
	assert.Equal(t, FindingOpen, f.State, "the finding stays open and its fixer is given the decision")
	assert.Contains(t, f.Text, "Decision: use two locks")
	assert.Contains(t, h.f.files["findings/review-S3.md"], "decision: use two locks")
	assert.Equal(t, "findings", h.st.Stories[2].Row.Review)
}

func TestReviewStep_AReportWithNoCoverageGoesToAFreshReviewer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	reviewStory3(h.f)
	h.f.reports["p-draft-s3-risk1"] = say("FINDING none")
	h.f.tools.quietRecon = 1
	_, err := h.reviewing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-risk1", "p-draft-s3-risk2", "p-draft-seams1", "p-draft-seams2"}, h.f.submitted(), "a quiet reviewer and a quiet recon are each replaced once")
	assert.Equal(t, h.f.briefs["p-draft-s3-risk1"], h.f.briefs["p-draft-s3-risk2"], "with the same brief")
	assert.Empty(t, h.f.managers, "a shape miss asks no manager")
}

func TestReviewStep_AReconFindingThatNamesAStoryThePlanLacksGoesToAFreshRecon(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.reports["p-draft-seams1"] = say("FINDING Important Story 9: its draft calls a function Story 1 never makes", "COVERAGE packet and contract read; files: none")
	_, err := h.reviewing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-seams1", "p-draft-seams2"}, h.f.submitted(), "the report is a shape miss: the recon is replaced")
	assert.Empty(t, h.st.Findings, "a finding about a story the plan lacks is never recorded, for no fixer would get it")
	assert.Empty(t, h.f.managers, "a shape miss asks no manager")
}

func TestReviewStep_ASelectionFailureThatKeepsNamingAStoryEndsAfterMaxSelects(t *testing.T) {
	sk := baseSkeleton()
	sk.Stories[0].Form = "brief"
	h := newHarness(t, sk)
	h.f.tools.sel = func(f *fakeFX) ([]Selected, string) {
		return nil, "Story 1 is brief but its drafter lists Task 1.1 (risky logic): make it full, or name each task in the Form line's reason"
	}
	for n := 1; n < maxSelects; n++ {
		_, err := h.reviewing(t)
		require.ErrorIs(t, err, flowcore.ErrParked, "attempt %d asks the owner", n)
		require.NotNil(t, h.st.Question)
		key := "form:1"
		if n > 1 {
			key = fmt.Sprintf("form:1@%d", n)
		}
		assert.Equal(t, key+":1", h.st.Question.Key)
		h.f.mgr[mgrName(key+":2", 1)] = say("ANSWER: the Form line names the tasks")
		require.NoError(t, h.st.Answer("keep it", "", flowcore.FromOwner, ""))
	}
	_, err := h.reviewing(t)
	require.Error(t, err)
	assert.NotErrorIs(t, err, flowcore.ErrParked)
	assert.ErrorContains(t, err, "plan-review --select fails")
	assert.Empty(t, h.f.submitted(), "no agent starts before the selection holds")
}

func TestReviewStep_ASelectionThatFailsOnAMechanicalStoryIsTheOwnersFormQuestion(t *testing.T) {
	sk := baseSkeleton()
	sk.Stories[0].Form = "brief"
	h := newHarness(t, sk)
	h.f.tools.sel = func(f *fakeFX) ([]Selected, string) {
		if f.skeleton.Stories[0].Form == "full" {
			return []Selected{{ID: "1", Why: "skip"}, {ID: "2", Why: "skip"}, {ID: "3", Why: "skip"}}, ""
		}
		return nil, "Story 1 is brief but its drafter lists Task 1.1 (risky logic): make it full, or name each task in the Form line's reason"
	}
	_, err := h.reviewing(t)
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, flowcore.KindForm, h.st.Question.Kind)
	assert.Equal(t, "form:1:1", h.st.Question.Key)
	assert.Contains(t, h.st.Question.Text, "Task 1.1")
	assert.Empty(t, h.f.submitted(), "no agent starts before the selection holds")

	round2 := mgrName("form:1:2", 1)
	h.f.mgr[round2] = say("ANSWER: made Story 1 full")
	h.f.onMgr[round2] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[0].Form = "full" }) }
	require.NoError(t, h.st.Answer("full", "", flowcore.FromOwner, ""))
	_, err = h.reviewing(t)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s1-draft1", "p-draft-seams1"}, h.f.submitted(), "Story 1 is drafted again as a full story, then the selection holds")
	redrafted := slices.Index(h.f.calls, "agent p-draft-s1-draft1 drafter ")
	copied := slices.Index(h.f.calls, "copy reviewing")
	require.GreaterOrEqual(t, redrafted, 0)
	assert.Greater(t, copied, redrafted, "the drafts are copied after the redraft, so the copy is the draft the reviewers read")
}

func TestReviewStep_ASelectionThatFailsNamingNoStoryStopsTheDraft(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.sel = func(f *fakeFX) ([]Selected, string) { return nil, "the plan is out of date with its drafts" }
	_, err := h.reviewing(t)
	require.Error(t, err)
	assert.NotErrorIs(t, err, flowcore.ErrParked)
	assert.ErrorContains(t, err, "plan-review --select fails")
	assert.Empty(t, h.f.submitted())
}

func TestReviewStep_TheTerminalSelectionFailureIsNotMemoizedSoAResumeSelectsAgain(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.sel = func(f *fakeFX) ([]Selected, string) { return nil, "the plan is out of date with its drafts" }
	_, err := h.reviewing(t)
	require.ErrorContains(t, err, "plan-review --select fails")

	h.f.tools.sel = nil
	_, err = h.reviewing(t)
	require.NoError(t, err, "the owner mended the plan: the resumed draft selects again")
	assert.Equal(t, []string{"p-draft-seams1"}, h.f.submitted())
}

func TestReviewStep_APacketThatFailsStopsTheDraft(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.packetFails = "the plan is out of date with its drafts; re-run loom flow join"
	_, err := h.reviewing(t)
	assert.ErrorContains(t, err, "out of date")
	assert.Empty(t, h.f.submitted(), "no recon runs on a plan that is not the join of its drafts")
}

// reviewScript is baselineScript with the checks and the reviews scripted:
// Story 3b's draft fails a check until its fixer ran, Story 1 has a stale
// premise row, Story 3 is reviewed, the recon finds a seam and the reviewer
// a defect and a SPEC finding.
func reviewScript(f *fakeFX) {
	baselineScript(f)
	f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.fixed("3b") {
			return "", nil
		}
		return draftFail(jm, "3b", 2, "task heading outside any story: ### Task 9.9"), nil
	}
	f.tools.flags = func(f *fakeFX, jm JoinMap) string {
		if f.fixed("1") {
			return ""
		}
		return "Story 1 (plan:10): 3 premises, 1 flagged\n  plan:19 a.go:5 the quoted block is stale\n"
	}
	f.reports["p-draft-premise1"] = say("plan:19 | STALE | COSMETIC | a.go:7 | the block moved to line 7", "1 flags: 0 hold, 1 cosmetic, 0 design, 0 unsure")
	reviewStory3(f)
	f.reports["p-draft-seams1"] = say("FINDING Important Story 2, Story 3: Story 3 calls Judge.Open that Story 2 defines as Judge.Opened", "COVERAGE packet read")
	f.reports["p-draft-s3-risk1"] = say("FINDING Important plan:100: the lock is dropped before the write; hold it",
		"SPEC plan:102: the entry mandates one lock for both stores; use two", "COVERAGE Tasks 3.2 read")
	f.mgr[mgrName("spec:3:1:1", 1)] = say("ANSWER: use two locks")
}

func TestRun_ChecksAndReviewsTheDraft(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	reviewScript(h.f)
	require.NoError(t, h.run())
	st := h.st
	assert.Equal(t, flowcore.Done, st.Status)
	assert.Equal(t, PhaseCommitted, st.Phase)
	assert.ElementsMatch(t, []string{"p-draft-s1-draft1", "p-draft-s2-draft1", "p-draft-s3-draft1", "p-draft-s3b-draft1", "p-draft-skeleton1",
		"p-draft-premise1", "p-draft-s1-fix1", "p-draft-s3b-fix1", "p-draft-seams1", "p-draft-s3-risk1",
		"p-draft-s2-fix1", "p-draft-s3-fix1", "p-draft-s3-recheck1"}, h.f.submitted(), "the fix round's fixers for Stories 2 and 3 and the re-check of Story 3 come after the review")
	states := map[string]string{}
	for _, f := range st.Findings {
		states[f.ID] = f.State
	}
	assert.Equal(t, map[string]string{"K1": FindingFixed, "F1": FindingFixed, "P1": FindingFixed, "P2": FindingFixed, "M1": FindingFixed, "R3.1": FindingFixed, "R3.2": FindingFixed}, states,
		"the checks' findings are fixed by their fix jobs, and the seams and the review's by the fix round's")
	assert.Equal(t, []string{"3"}, st.Summary.Reviewed)
	assert.Equal(t, []string{"1", "2", "3b"}, st.Summary.Skipped)
	assert.Equal(t, "clean", st.Stories[2].Row.Review, "the re-check found Story 3's Important finding fixed")
	assert.Equal(t, "p-draft-s1-fix1", st.Stories[0].Row.Fixer)
	assert.Equal(t, []int{0, 0, 0, 0}, []int{st.Stories[0].Row.Findings, st.Stories[1].Row.Findings, st.Stories[2].Row.Findings, st.Stories[3].Row.Findings}, "no finding is open once the fix round has run")
}

func TestRun_AChecksAndReviewsRestartAtEverySave(t *testing.T) {
	base := newHarness(t, baseSkeleton())
	reviewScript(base.f)
	require.NoError(t, base.run())
	want := base.f.summary()
	total := base.f.saves
	require.Greater(t, total, 30, "the baseline saves at every step")
	for failAt := 1; failAt <= total; failAt++ {
		h := newHarness(t, baseSkeleton())
		reviewScript(h.f)
		h.f.failAt = failAt
		require.ErrorIs(t, h.run(), errCrash, "save %d", failAt)
		h.restart(t)
		require.NoError(t, h.run(), "save %d", failAt)
		assert.Equal(t, flowcore.Done, h.st.Status, "save %d", failAt)
		assert.Equal(t, want, h.f.summary(), "a draft crashed at save %d submits the steps of one that never crashed, each once", failAt)
		assert.Equal(t, base.st.Findings, h.st.Findings, "findings numbered and settled as a draft that never crashed numbers them, at save %d", failAt)
		assert.Equal(t, base.st.Summary.Reviewed, h.st.Summary.Reviewed, "save %d", failAt)
		assert.Equal(t, fmt.Sprint(base.st.Stories), fmt.Sprint(h.st.Stories), "the rows, at save %d", failAt)
	}
}

// fixScript is reviewScript with the fix round scripted: the triage closes
// F1 and changes the plan (so the seams re-check is the full recon), Story 2's
// fixer leaves M1 unapplied (a finding it shares with Story 3, whose fixer
// applied it), the leftover sends M1 to the wave, and the draft is priced.
func fixScript(f *fakeFX) {
	reviewScript(f)
	triage := mgrName("triage:1", 1)
	f.mgr[triage] = say("ANSWER: decided where the key lives", "CLOSE: F1: the key's move needs no fix of its own")
	f.onMgr[triage] = func() { f.edit(func(sk *Skeleton) { sk.Stories[1].Title = "The judge, decided" }) }
	f.reports["p-draft-s2-fix1"] = say("UNAPPLIED: M1: it is the contract's to change")
	f.mgr[mgrName("leftover:1", 1)] = say("ANSWER: wave it", "WAVE: M1: 2")
	f.tools.priced = Priced{USD: 20, WithThinking: 24, Skeleton: 1.5, Risk: 3, Manager: 4, Forms: []FormCost{{Form: "full", Stories: 4, USD: 11}}}
}

func TestRun_FixesAndCommitsTheDraft(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	fixScript(h.f)
	presetEnd(t, h)
	require.NoError(t, h.run())
	st := h.st
	assert.Equal(t, flowcore.Done, st.Status)
	assert.Equal(t, PhaseCommitted, st.Phase)
	assert.ElementsMatch(t, []string{"p-draft-s1-draft1", "p-draft-s2-draft1", "p-draft-s3-draft1", "p-draft-s3b-draft1", "p-draft-skeleton1",
		"p-draft-premise1", "p-draft-s1-fix1", "p-draft-s3b-fix1", "p-draft-seams1", "p-draft-s3-risk1",
		"p-draft-s2-fix1", "p-draft-s3-fix1", "p-draft-seams2", "p-draft-s2-fix2", "p-draft-s3-recheck1"}, h.f.submitted(),
		"the fixers, the full recon again (the triage changed the plan), the wave job for the finding left to it, and the re-check")
	assert.ElementsMatch(t, []string{mgrName("settle:1", 1), mgrName("ctx:p-draft-s3-draft1:1:1", 1), mgrName("entry:2:1", 1), mgrName("spec:3:1:1", 1),
		mgrName("triage:1", 1), mgrName("leftover:1", 1)}, h.f.summary().Managers)
	states := map[string]string{}
	for _, f := range st.Findings {
		states[f.ID] = f.State
	}
	assert.Equal(t, map[string]string{"K1": FindingFixed, "F1": FindingClosed, "P1": FindingFixed, "P2": FindingFixed, "M1": FindingFixed, "R3.1": FindingFixed, "R3.2": FindingFixed}, states)
	assert.Equal(t, []SourceCount{
		{Source: SourceSkeleton, Found: 2, Closed: 1, Fixed: 1},
		{Source: SourcePremises, Found: 2, Fixed: 2},
		{Source: SourceSeams, Found: 1, Fixed: 1},
		{Source: SourceReview, Found: 2, Fixed: 2},
	}, st.Summary.Sources)
	assert.True(t, st.Summary.SeamsFull)
	assert.Equal(t, 1, st.Summary.WaveJobs)
	assert.Equal(t, []string{"3"}, st.Summary.Reviewed)
	assert.Empty(t, st.Summary.Open)
	assert.Equal(t, 20.0, st.Summary.USD)
	assert.Equal(t, 4, st.Summary.Drafted)
	assert.Equal(t, DesignStage(st, h.f.tools.priced, 100, "a71e5c0a4f9b", "2026-11-26T12:30:00Z"), st.DesignStage)
	assert.Contains(t, h.f.tools.commits, planPath+"|docs(flow): draft p")
	assert.Contains(t, h.f.files["findings/seams-rerun.md"], "COVERAGE")
	assert.Contains(t, h.f.files["findings/wave-S2.md"], "M1")
	assert.Contains(t, h.f.files["findings/S3.md"], "M1")
	assert.NotEmpty(t, SummaryText(st))
	assert.Contains(t, StateDoc(st), "## Summary")
}

func TestRun_AFixAndCommitRestartAtEverySave(t *testing.T) {
	base := newHarness(t, baseSkeleton())
	fixScript(base.f)
	presetEnd(t, base)
	require.NoError(t, base.run())
	want := base.f.summary()
	total := base.f.saves
	require.Greater(t, total, 40, "the baseline saves at every step")
	for failAt := 1; failAt <= total; failAt++ {
		h := newHarness(t, baseSkeleton())
		fixScript(h.f)
		presetEnd(t, h)
		h.f.failAt = failAt
		require.ErrorIs(t, h.run(), errCrash, "save %d", failAt)
		h.restart(t)
		if h.st.Memo["end"] == nil {
			presetEnd(t, h) // a crash at the first save left no state file to restart from
		}
		require.NoError(t, h.run(), "save %d", failAt)
		assert.Equal(t, flowcore.Done, h.st.Status, "save %d", failAt)
		assert.Equal(t, want, h.f.summary(), "a draft crashed at save %d submits the steps of one that never crashed, each once", failAt)
		assert.Equal(t, base.st.Findings, h.st.Findings, "save %d", failAt)
		assert.Equal(t, base.st.Summary, h.st.Summary, "save %d", failAt)
		assert.Equal(t, base.st.DesignStage, h.st.DesignStage, "save %d", failAt)
		assert.Equal(t, fmt.Sprint(base.st.Stories), fmt.Sprint(h.st.Stories), "the rows, at save %d", failAt)
		assert.Contains(t, h.f.tools.commits, planPath+"|docs(flow): draft p", "the plan is committed, at save %d", failAt)
	}
}
