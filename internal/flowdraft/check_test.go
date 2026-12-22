package flowdraft

import (
	"slices"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testJM places two stories: Story 1's heading is plan line 10, its entry the
// lines 12 to 16 and its draft the lines 18 to 47; Story 2's heading is line
// 50.
var testJM = JoinMap{Stories: []Joined{
	{ID: "1", Start: 18, Lines: 30, Entry: [2]int{12, 16}},
	{ID: "2", Start: 58, Lines: 30, Entry: [2]int{52, 56}},
}}

func known(ids ...string) func(string) bool {
	return func(id string) bool { return slices.Contains(ids, id) }
}

func TestFailItem(t *testing.T) {
	assert.Equal(t, item{Severity: "FAIL", Text: "line 340: task heading outside any story: ### Task 9.9", Plan: 340},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: line 340: task heading outside any story: ### Task 9.9"), "the prefix is taken off and the plan line read")
	assert.Equal(t, item{Severity: "WARN", Text: "Story 3: line 420: `Fails without:` names x, which no test holds", Plan: 420},
		failItem("WARN", "WARN [lint] docs/plans/p.md: Story 3: line 420: `Fails without:` names x, which no test holds"), "a line beats the story the text names")
	assert.Equal(t, item{Severity: "FAIL", Text: "Story 5: lacks a thing", Story: "5"},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: Story 5: lacks a thing"), "no line: the story the text names")
	assert.Equal(t, item{Severity: "FAIL", Text: "the spec docs/s.md does not exist"},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: the spec docs/s.md does not exist"), "no line, no story")
	assert.Equal(t, item{Severity: "FAIL", Text: "the **Parallel:** pair 3+4: Story 4 must be the story right after Story 3", Parallel: true},
		failItem("FAIL", "FAIL [plan] docs/plans/p.md: the **Parallel:** pair 3+4: Story 4 must be the story right after Story 3"), "a pair is the head's, whatever stories it names")
}

func TestFailItem_ReadsALandmineMarkerAndItsTier(t *testing.T) {
	light := "Story 3 (line 340): light, but its code has os.RemoveAll( (line 400): make it deep, or name the marker in the Review line's reason"
	assert.Equal(t, item{Severity: "FAIL", Text: light, Story: "3", Tier: "light"}, failItem("FAIL", "FAIL [plan] docs/plans/p.md: "+light))
	brief := "Story 3b (line 340): brief, but its code has os.RemoveAll( (line 400): make it full, or name the marker in the Form line's reason"
	assert.Equal(t, item{Severity: "FAIL", Text: brief, Story: "3b", Tier: "brief"}, failItem("FAIL", "FAIL [plan] docs/plans/p.md: "+brief))
	mech := "Story 3 (line 340): mechanical, but its code has os.RemoveAll( (line 400): make it full, or name the marker in the Form line's reason"
	assert.Equal(t, "mechanical", failItem("FAIL", mech).Tier)
	assert.Zero(t, failItem("FAIL", "FAIL [plan] p.md: Story 3 (line 340): Developer 'x' is not one of junior-dev").Tier, "another failure that names a story and a line is not a marker")
}

func TestJoinItem(t *testing.T) {
	assert.Equal(t, item{Severity: "FAIL", Text: "S3.md holds the marker line outside a fence (plan line 5); quote it inside a fence", Story: "3", Draft: true},
		joinItem("S3.md holds the marker line outside a fence (plan line 5); quote it inside a fence"), "a draft's own failure")
	assert.Equal(t, item{Severity: "FAIL", Text: "S3.md line 40: the code fence opened here never closes", Story: "3", Draft: true},
		joinItem("FAIL [join] docs/plans/p.md: S3.md line 40: the code fence opened here never closes"), "a draft's unclosed fence")
	assert.Equal(t, item{Severity: "FAIL", Text: "the Story 2 entry lacks **Verify:**: an entry gives every opening line the join writes into its story", Story: "2"},
		joinItem("FAIL [join] docs/plans/p.md: the Story 2 entry lacks **Verify:**: an entry gives every opening line the join writes into its story"), "an entry's failure")
	assert.Equal(t, item{Severity: "FAIL", Text: "a draft holds the marker line outside a fence (plan line 5); quote it inside a fence"},
		joinItem("a draft holds the marker line outside a fence (plan line 5); quote it inside a fence"), "a failure that names no story is the head's")
}

func TestPremiseItem(t *testing.T) {
	assert.Equal(t, item{Severity: "COSMETIC", Text: "plan:20 | STALE | COSMETIC | a.go:7 | moved", Plan: 20},
		premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "STALE", Class: "COSMETIC", Text: "plan:20 | STALE | COSMETIC | a.go:7 | moved"}))
	assert.Equal(t, item{Severity: "DESIGN", Text: "plan:20 | CLASH | DESIGN | x", Plan: 20, Design: true},
		premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "CLASH", Class: "DESIGN", Text: "plan:20 | CLASH | DESIGN | x"}))
	unsure := premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "UNSURE", Class: "COSMETIC", Text: "plan:20 | UNSURE | COSMETIC | x"})
	assert.True(t, unsure.Design, "an UNSURE verdict is the manager's, whatever class it carries")
	assert.Equal(t, "UNSURE", unsure.Severity)
	assert.True(t, premiseItem(flowcore.PremiseVerdict{Line: 20, Verdict: "STALE", Class: "-", Text: "x"}).Design, "a verdict with no class is not guessed cosmetic")
}

func TestCheckItems(t *testing.T) {
	its := checkItems("FAIL [plan] p.md: line 4: a\n\nFAIL [plan] p.md: line 9: b\n", []string{"WARN [lint] p.md: Story 1: line 20: c", " "})
	if assert.Len(t, its, 3) {
		assert.Equal(t, []string{"line 4: a", "line 9: b", "Story 1: line 20: c"}, []string{its[0].Text, its[1].Text, its[2].Text})
		assert.Equal(t, []string{"FAIL", "FAIL", "WARN"}, []string{its[0].Severity, its[1].Severity, its[2].Severity})
	}
	assert.Empty(t, checkItems("", nil))
}

func TestPlaceItem(t *testing.T) {
	for _, c := range []struct {
		name string
		it   item
		want where
	}{
		{"a line in a draft", item{Plan: 20}, where{Story: "1", Kind: placeDraft, Line: 3}},
		{"a draft's first line", item{Plan: 18}, where{Story: "1", Kind: placeDraft, Line: 1}},
		{"a draft's last line", item{Plan: 47}, where{Story: "1", Kind: placeDraft, Line: 30}},
		{"the line after a draft", item{Plan: 48}, where{Kind: placeHead}},
		{"a story's heading", item{Plan: 10}, where{Story: "1", Kind: placeEntry}},
		{"an entry's last line", item{Plan: 16}, where{Story: "1", Kind: placeEntry}},
		{"the line between an entry and its draft", item{Plan: 17}, where{Kind: placeHead}},
		{"above every story", item{Plan: 5}, where{Kind: placeHead}},
		{"the second story's entry", item{Plan: 52}, where{Story: "2", Kind: placeEntry}},
		{"no line, a story's entry", item{Story: "2"}, where{Story: "2", Kind: placeEntry}},
		{"no line, a story's draft", item{Story: "2", Draft: true}, where{Story: "2", Kind: placeDraft}},
		{"no line, no story", item{}, where{Kind: placeHead}},
		{"no line, a story the plan lacks", item{Story: "9"}, where{Kind: placeHead}},
		{"a marker", item{Story: "2", Tier: "light", Plan: 70}, where{Story: "2", Kind: placeEntry}},
		{"a marker in a story the plan lacks", item{Story: "9", Tier: "brief"}, where{Kind: placeHead}},
		{"a pair", item{Parallel: true, Plan: 20}, where{Kind: placeHead}},
	} {
		assert.Equal(t, c.want, placeItem(testJM, c.it, known("1", "2")), c.name)
	}
}

// on runs fn on the main track of a new engine over the harness's state,
// with the stories as the drafting leaves them (the skeleton's, in order) and
// the findings reset as a pass does.
func (h *harness) on(t *testing.T, fn func(e *engine, tr *flowcore.Track) error) (*engine, error) {
	t.Helper()
	h.st.Findings = nil
	e := newEngine(h.st, h.f)
	e.profile = "/w/drafts/profile.md"
	e.setStories(h.sk)
	err := e.core.Run(func(tr *flowcore.Track) error { return fn(e, tr) })
	e.core.Drain()
	return e, err
}

func checkStep(e *engine, tr *flowcore.Track) error { return e.checkStep(tr) }

func TestJoinCheck_AFailureInADraftIsThatStorysFixJob(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.fixed("3") {
			return "", nil
		}
		return draftFail(jm, "3", 4, "task heading outside any story: ### Task 9.9"), nil
	}
	_, err := h.on(t, checkStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted(), "one fix job, for the story whose draft failed")
	brief := h.f.briefs["p-draft-s3-fix1"]
	assert.Contains(t, brief, "(draft line 4)", "a plan line is given to the fixer as the draft's line")
	assert.Contains(t, brief, "task heading outside any story: ### Task 9.9")
	assert.Contains(t, brief, "/w/drafts/S3.md")
	assert.Equal(t, flowcore.Scope{Files: []string{"c.go"}}, h.f.scopes["p-draft-s3-fix1"])
	assert.Contains(t, h.f.calls, "agent p-draft-s3-fix1 drafter ", "a fix job runs at the drafter's pinned effort")
	assert.Equal(t, []Finding{{ID: "P1", Source: SourcePremises, Severity: "FAIL", Stories: []string{"3"}, Line: 4, Text: "line 101: task heading outside any story: ### Task 9.9", State: FindingFixed}}, h.st.Findings)
	assert.Equal(t, "p-draft-s3-fix1", h.st.Stories[2].Row.Fixer)
	assert.Zero(t, h.st.Stories[2].Row.Findings)
	assert.Equal(t, 2, h.f.tools.joins, "the join and check run once more after the fix jobs")
	assert.Equal(t, 2, h.f.tools.checks)
}

func TestCheckStep_TheSecondRunIsOneMoreCheckAndNoSecondFixRound(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		return draftFail(jm, "3", 4, "task heading outside any story: ### Task 9.9"), nil
	}
	_, err := h.on(t, checkStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted(), "the failure that outlasts the fix job is not fixed again")
	require.Len(t, h.st.Findings, 2)
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
	p2 := h.st.findingByID("P2")
	assert.Equal(t, FindingOpen, p2.State, "the second run's finding stays open for the fix round")
	assert.Equal(t, 1, h.st.Stories[2].Row.Findings)
}

func TestJoinCheck_AFixerThatLeavesAFindingUnappliedSaysSo(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.fixed("3") {
			return "", nil
		}
		return draftFail(jm, "3", 4, "a lint") + "\n" + draftFail(jm, "3", 9, "another"), nil
	}
	h.f.reports["p-draft-s3-fix1"] = say("UNAPPLIED: P2: it is the contract's to change")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
	p2 := h.st.findingByID("P2")
	assert.Equal(t, FindingUnapplied, p2.State)
	assert.Contains(t, p2.Text, "unapplied: it is the contract's to change")
	assert.Contains(t, h.f.briefs["p-draft-s3-fix1"], "- P1 [FAIL] (draft line 4)")
	assert.Contains(t, h.f.briefs["p-draft-s3-fix1"], "- P2 [FAIL] (draft line 9)", "one fix job for everything found in the draft")
}

func TestJoinCheck_AFailureInAnEntryIsAPlanCheckQuestion(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	key := mgrName("check:1:2:1", 1)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if _, ok := f.mgrSeen[key]; ok {
			return "", nil
		}
		return entryFail(jm, "2", "Developer 'x' is not one of junior-dev, intermediate-dev"), nil
	}
	h.f.mgr[key] = say("ANSWER: fixed the Developer line")
	h.f.onMgr[key] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[1].Title = "The judge, amended" }) }
	_, err := h.on(t, checkStep)
	require.NoError(t, err)
	assert.Equal(t, []string{key}, h.f.summary().Managers, "the manager is asked about the entry, once")
	assert.Contains(t, h.f.briefs[key], "Developer 'x' is not one of junior-dev, intermediate-dev")
	assert.Empty(t, h.f.submitted(), "an entry's failure is no drafter's fix job")
	assert.Equal(t, []Finding{{ID: "P1", Source: SourcePremises, Severity: "FAIL", Stories: []string{"2"}, Entry: true,
		Text: "Story 2 (line 50): Developer 'x' is not one of junior-dev, intermediate-dev", State: FindingFixed}}, h.st.Findings)
	assert.Equal(t, "The judge, amended", h.st.Stories[1].Title, "the amended entry is read into the story")
	assert.Equal(t, 3, h.f.tools.joins, "the plan is joined again after the answer, and once more for the second run")
}

func TestJoinCheck_AFailureInTheHeadIsAPlanCheckQuestionOnTheHead(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	key := mgrName("check:1:head:1", 1)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if _, ok := f.mgrSeen[key]; ok {
			return "", nil
		}
		return "FAIL [plan] " + planPath + ": line 3: a second **Spec:** line", nil
	}
	h.f.mgr[key] = say("ANSWER: removed the second Spec line")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.Equal(t, []string{key}, h.f.summary().Managers)
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
	assert.Empty(t, h.st.findingByID("P1").Stories)
}

func TestJoinCheck_ALightStorysMarkerIsAPlanCheckQuestion(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	key := mgrName("check:1:2:1", 1)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		return markerFail(jm, "2", "light", "Review"), nil
	}
	h.f.mgr[key] = say("ANSWER: named the marker in the Review line")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.Equal(t, []string{key}, h.f.summary().Managers, "a marker in a light story is the manager's to settle")
	assert.Empty(t, h.f.submitted())
}

func TestJoinCheck_AMarkerInAMechanicalStoryIsTheOwnersFormQuestion(t *testing.T) {
	sk := baseSkeleton()
	sk.Stories[0].Form = "mechanical"
	h := newHarness(t, sk)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if f.skeleton.Stories[0].Form == "full" {
			return "", nil
		}
		return markerFail(jm, "1", "mechanical", "Form"), nil
	}
	run := func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) }
	_, err := h.on(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)
	q := h.st.Question
	require.NotNil(t, q)
	assert.Equal(t, flowcore.KindForm, q.Kind, "a story's Form is the owner's")
	assert.Equal(t, "form:1:1", q.Key)
	assert.Equal(t, "1", q.Story)
	assert.Contains(t, q.Text, "os.RemoveAll(")
	assert.Empty(t, h.f.submitted())

	round2 := mgrName("form:1:2", 1)
	h.f.mgr[round2] = say("ANSWER: made Story 1 full")
	h.f.onMgr[round2] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[0].Form = "full" }) }
	require.NoError(t, h.st.Answer("full", "", flowcore.FromOwner, ""))
	_, err = h.on(t, run)
	require.NoError(t, err)
	assert.Equal(t, "full", h.st.Stories[0].Form)
	assert.Equal(t, []string{"p-draft-s1-draft1"}, h.f.submitted(), "a story that is full now goes to a fresh drafter")
	assert.Contains(t, h.f.briefs["p-draft-s1-draft1"], "Story 1's Form is now full (it was mechanical)")
	assert.NotContains(t, h.f.briefs["p-draft-s1-draft1"], "Question round")
	assert.True(t, h.st.Stories[0].Row.Drafted)
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
}

func premiseSkeleton() Skeleton {
	sk := baseSkeleton()
	sk.Stories = append(sk.Stories, Entry{ID: "4", Title: "The doc", Tier: "light", Form: "full", Files: []string{"d.go"}})
	return sk
}

// flaggedStories is `loom flow premises`'s output for one flagged line in each
// of the four stories of premiseSkeleton: Story i's draft starts at plan line
// 18+40(i-1), and the flag is on its second line.
const flaggedStories = `Story 1 (plan:10): 3 premises, 1 flagged
  plan:19 a.go:5 stale
Story 2 (plan:50): 3 premises, 1 flagged
  plan:59 b.go:5 stale
Story 3 (plan:90): 3 premises, 1 flagged
  plan:99 c.go:5 stale
Story 4 (plan:130): 3 premises, 1 flagged
  plan:139 d.go:5 stale
`

func TestPremiseChecks_NamesAreTakenBeforeTheFork(t *testing.T) {
	h := newHarness(t, premiseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string { return flaggedStories }
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, false) })
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-premise1", "p-draft-premise2"}, h.f.submitted(), "three stories to a premise check, so two groups")
	assert.Contains(t, h.f.briefs["p-draft-premise1"], "Story 1 (plan:10)")
	assert.Contains(t, h.f.briefs["p-draft-premise1"], "Story 3 (plan:90)")
	assert.NotContains(t, h.f.briefs["p-draft-premise1"], "Story 4")
	assert.Contains(t, h.f.briefs["p-draft-premise2"], "Story 4 (plan:130)", "the groups' names are in group order, whichever fork starts first")
	assert.Contains(t, h.f.briefs["p-draft-premise1"], "base0", "against the draft's base commit")
}

func TestPremiseChecks_AFailedCheckIsRetriedAfterTheFork(t *testing.T) {
	h := newHarness(t, premiseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string { return flaggedStories }
	h.f.reports["p-draft-premise1"] = flowcore.Report{Status: "failed", Why: "the job was killed"}
	failed := mgrName("failed:p-draft-premise1", 1)
	h.f.mgr[failed] = say("ANSWER: retry")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, false) })
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-premise1", "p-draft-premise2", "p-draft-premise3"}, h.f.submitted(), "only the failed group runs again, under the next name")
	assert.Equal(t, h.f.briefs["p-draft-premise1"], h.f.briefs["p-draft-premise3"], "with the same flags")
	assert.Equal(t, []string{failed}, h.f.summary().Managers, "the failure is asked on the main track, once the fork has ended")
}

func TestPremiseChecks_AReportWithNoCountLineIsRetried(t *testing.T) {
	h := newHarness(t, premiseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string { return flaggedStories }
	h.f.reports["p-draft-premise2"] = say("plan:139 | HOLDS | - | |")
	failed := mgrName("failed:p-draft-premise2", 1)
	h.f.mgr[failed] = say("ANSWER: retry")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, false) })
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-premise1", "p-draft-premise2", "p-draft-premise3"}, h.f.submitted(), "the cut-short check is replaced")
	assert.Contains(t, h.f.briefs["p-draft-premise3"], "Story 4 (plan:130)")
}

func TestJoinCheck_ACosmeticPremiseRowIsAFixJobForItsStory(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string {
		if f.fixed("1") {
			return ""
		}
		return "Story 1 (plan:10): 3 premises, 1 flagged\n  plan:20 a.go:5 the quoted block is stale\n"
	}
	h.f.reports["p-draft-premise1"] = say("plan:20 | STALE | COSMETIC | a.go:7 | the block moved to line 7", "1 flags: 0 hold, 1 cosmetic, 0 design, 0 unsure")
	_, err := h.on(t, checkStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-premise1", "p-draft-s1-fix1"}, h.f.submitted())
	assert.Equal(t, []Finding{{ID: "P1", Source: SourcePremises, Severity: "COSMETIC", Stories: []string{"1"}, Line: 3,
		Text: "plan:20 | STALE | COSMETIC | a.go:7 | the block moved to line 7", State: FindingFixed}}, h.st.Findings)
	assert.Contains(t, h.f.briefs["p-draft-s1-fix1"], "(draft line 3)")
	assert.Contains(t, h.f.files["findings/premises.md"], "plan:20 | STALE | COSMETIC", "the report is kept on arrival")
}

func TestJoinCheck_ADesignPremiseRowIsTheManagersAndItsAnswerGoesToTheFixer(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string {
		if f.fixed("1") {
			return ""
		}
		return "Story 1 (plan:10): 3 premises, 1 flagged\n  plan:20 a.go:5 the story defines Item\n"
	}
	h.f.reports["p-draft-premise1"] = say("plan:20 | CLASH | DESIGN | a.go:7 | the story defines Item, which a.go already has", "1 flags: 0 hold, 0 cosmetic, 1 design, 0 unsure")
	key := mgrName("premise:1:20:1", 1)
	h.f.mgr[key] = say("ANSWER: reuse Item; do not define it again")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.Equal(t, []string{key}, h.f.summary().Managers)
	assert.Contains(t, h.f.briefs[key], "Kind: premise-design")
	assert.Contains(t, h.f.briefs[key], "Story: 1")
	assert.Contains(t, h.f.briefs["p-draft-s1-fix1"], "Decision: reuse Item; do not define it again", "the answer is the finding's decision, in its fixer's brief")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
}

func TestJoinCheck_AnOwnersContinueOnADesignPremiseIsAnInstructionToGoOn(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string {
		if f.fixed("1") {
			return ""
		}
		return "Story 1 (plan:10): 3 premises, 1 flagged\n  plan:20 a.go:5 the story defines Item\n"
	}
	h.f.reports["p-draft-premise1"] = say("plan:20 | CLASH | DESIGN | a.go:7 | the story defines Item, which a.go already has", "1 flags: 0 hold, 0 cosmetic, 1 design, 0 unsure")
	h.f.mgr[mgrName("premise:1:20:1", 1)] = ownerReport("Which Item should the story use?")
	join := func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) }
	_, err := h.on(t, join)
	require.ErrorIs(t, err, flowcore.ErrParked)
	require.NoError(t, h.st.Answer(flowcore.WordContinue, "", flowcore.FromOwner, ""))
	_, err = h.on(t, join)
	require.NoError(t, err)
	assert.Contains(t, h.f.briefs["p-draft-s1-fix1"], "Decision: "+continueDecision)
	assert.NotContains(t, h.f.briefs["p-draft-s1-fix1"], "Decision: continue\n")
}

func TestDecisionText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"continue", continueDecision},
		{"reuse Item", "reuse Item"},
		{"continue with Item", "continue with Item"},
		{"", ""},
	} {
		assert.Equal(t, c.want, decisionText(c.in), c.in)
	}
}

func TestJoinCheck_ADesignPremiseRowParksForTheOwnerWhenTheManagerHandsItOver(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string {
		return "Story 1 (plan:10): 3 premises, 1 flagged\n  plan:20 a.go:5 the story defines Item\n"
	}
	h.f.reports["p-draft-premise1"] = say("plan:20 | UNSURE | - | a.go:7 | the story may define Item", "1 flags: 0 hold, 0 cosmetic, 0 design, 1 unsure")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.ErrorIs(t, err, flowcore.ErrParked)
	assert.Equal(t, flowcore.KindPremiseDesign, h.st.Question.Kind, "an UNSURE verdict is asked as a design question")
	assert.Equal(t, "premise:1:20:1", h.st.Question.Key)
	assert.Equal(t, "1", h.st.Question.Story)
	assert.NotContains(t, h.f.submitted(), "p-draft-s1-fix1", "no fix job runs while the question is open")
}

func TestJoinCheck_AParallelPairTheCheckRefutesIsDroppedByTheManagerAndNamed(t *testing.T) {
	sk := baseSkeleton()
	sk.Parallel = []string{"1+2"}
	h := newHarness(t, sk)
	key := mgrName("check:1:head:1", 1)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		if len(f.skeleton.Parallel) == 0 {
			return "", nil
		}
		return "FAIL [plan] " + planPath + ": the **Parallel:** pair 1+2: both stories' **Files** name a.go", nil
	}
	h.f.mgr[key] = say("ANSWER: dropped the pair 1+2 from the Parallel line")
	h.f.onMgr[key] = func() { h.f.edit(func(sk *Skeleton) { sk.Parallel = nil }) }
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.Equal(t, []string{"1+2"}, h.st.Summary.Dropped, "the draft's summary names the pair the manager dropped")
	assert.Contains(t, h.f.briefs[key], "**Parallel:**")
}

func TestJoinCheck_AParallelPairTheManagerKeepsIsNotNamedDropped(t *testing.T) {
	sk := baseSkeleton()
	sk.Parallel = []string{"1+2"}
	h := newHarness(t, sk)
	key := mgrName("check:1:head:1", 1)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		return "FAIL [plan] " + planPath + ": the **Parallel:** pair 1+2: both stories' **Files** name a.go", nil
	}
	h.f.mgr[key] = say("ANSWER: the pair stands; the Files lines are amended")
	h.f.onMgr[key] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[1].Files = []string{"z.go"} }) }
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.Empty(t, h.st.Summary.Dropped)
}

func TestJoinCheck_AStoryTheOwnerMakesFullIsGivenNoFixJobForItsOldDraftsFindings(t *testing.T) {
	sk := baseSkeleton()
	sk.Stories[0].Form = "mechanical"
	h := newHarness(t, sk)
	h.f.tools.check = func(f *fakeFX, jm JoinMap) (string, []string) {
		return markerFail(jm, "1", "mechanical", "Form") + "\n" + draftFail(jm, "1", 4, "a lint on the old draft"), nil
	}
	run := func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) }
	_, err := h.on(t, run)
	require.ErrorIs(t, err, flowcore.ErrParked)

	round2 := mgrName("form:1:2", 1)
	h.f.mgr[round2] = say("ANSWER: made Story 1 full")
	h.f.onMgr[round2] = func() { h.f.edit(func(sk *Skeleton) { sk.Stories[0].Form = "full" }) }
	require.NoError(t, h.st.Answer("full", "", flowcore.FromOwner, ""))
	_, err = h.on(t, run)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s1-draft1"}, h.f.submitted(), "a fresh drafter, and no fix job about a draft that is gone")
	var old *Finding
	for i := range h.st.Findings {
		if f := &h.st.Findings[i]; !f.Entry && f.Line == 4 {
			old = f
		}
	}
	require.NotNil(t, old, "the old draft's finding is kept")
	assert.Equal(t, FindingClosed, old.State)
	assert.Contains(t, old.Text, "drafted again as a full story")
	assert.Zero(t, h.st.Stories[0].Row.Findings, "nothing is left open about Story 1")
}

func TestJoinCheck_TwoDesignVerdictsOnOneLineAreTwoQuestions(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.flags = func(f *fakeFX, jm JoinMap) string {
		if f.fixed("1") {
			return ""
		}
		return "Story 1 (plan:10): 3 premises, 2 flagged\n  plan:20 a.go:5 the story defines Item\n  plan:20 b.go:5 the story defines Other\n"
	}
	h.f.reports["p-draft-premise1"] = say("plan:20 | CLASH | DESIGN | a.go:7 | the story defines Item, which a.go already has",
		"plan:20 | CLASH | DESIGN | b.go:7 | the story defines Other, which b.go already has", "2 flags: 0 hold, 0 cosmetic, 2 design, 0 unsure")
	first, second := mgrName("premise:1:20:1", 1), mgrName("premise:1:20@2:1", 1)
	h.f.mgr[first] = say("ANSWER: reuse Item")
	h.f.mgr[second] = say("ANSWER: reuse Other")
	_, err := h.on(t, func(e *engine, tr *flowcore.Track) error { return e.joinCheck(tr, true) })
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{first, second}, h.f.summary().Managers, "each verdict is asked, though both are on plan line 20")
	assert.Contains(t, h.f.briefs["p-draft-s1-fix1"], "Decision: reuse Item")
	assert.Contains(t, h.f.briefs["p-draft-s1-fix1"], "Decision: reuse Other", "the second verdict's own answer, not the first's")
}

func TestJoined_AFailureThatNamesADraftIsThatStorysFixJob(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.join = func(f *fakeFX) string {
		if f.fixed("3") {
			return ""
		}
		return "S3.md holds the marker line outside a fence (plan line 101); quote it inside a fence"
	}
	_, err := h.on(t, checkStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted())
	assert.Equal(t, []Finding{{ID: "P1", Source: SourcePremises, Severity: "FAIL", Stories: []string{"3"}, Entry: false,
		Text: "S3.md holds the marker line outside a fence (plan line 101); quote it inside a fence", State: FindingFixed}}, h.st.Findings)
	assert.Equal(t, 3, h.f.tools.joins, "the failed join, the join after the fix job, and the second run's")
}

func TestJoined_AFailureThatNamesNoDraftIsAPlanCheckQuestionAndThreeFailuresStopTheDraft(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.join = func(f *fakeFX) string {
		return "a draft holds the marker line outside a fence (plan line 5); quote it inside a fence"
	}
	h.f.mgr[mgrName("check:2:head:1", 1)] = say("ANSWER: nothing in the skeleton to amend")
	h.f.mgr[mgrName("check:3:head:1", 1)] = say("ANSWER: nothing in the skeleton to amend")
	_, err := h.on(t, checkStep)
	require.Error(t, err)
	assert.NotErrorIs(t, err, flowcore.ErrParked)
	assert.ErrorContains(t, err, "does not join after 3 tries")
	assert.Equal(t, 3, h.f.tools.joins)
	assert.Empty(t, h.f.submitted(), "no drafter is given a failure that names none")
}

func TestJoined_AFailureThatNamesADraftOnTheSecondRunIsThatStorysFixJobToo(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.join = func(f *fakeFX) string {
		if f.tools.joins < 2 || f.fixed("3") {
			return ""
		}
		return "S3.md holds the marker line outside a fence (plan line 101); quote it inside a fence"
	}
	_, err := h.on(t, checkStep)
	require.NoError(t, err)
	assert.Equal(t, []string{"p-draft-s3-fix1"}, h.f.submitted(), "the second run gives no fix round, but a join that fails on a draft needs its fixer")
	assert.Empty(t, h.f.summary().Managers, "the manager edits no draft: it is not asked")
	assert.Equal(t, 3, h.f.tools.joins, "the first run's join, the second run's failed join, and the join after the fix job")
	assert.Equal(t, FindingFixed, h.st.findingByID("P1").State)
}

func TestJoined_TheThirdFailureIsNotMemoizedSoAResumeJoinsTheMendedPlanAgain(t *testing.T) {
	h := newHarness(t, baseSkeleton())
	h.f.tools.join = func(f *fakeFX) string {
		return "a draft holds the marker line outside a fence (plan line 5); quote it inside a fence"
	}
	h.f.mgr[mgrName("check:2:head:1", 1)] = say("ANSWER: nothing in the skeleton to amend")
	h.f.mgr[mgrName("check:3:head:1", 1)] = say("ANSWER: nothing in the skeleton to amend")
	_, err := h.on(t, checkStep)
	require.ErrorContains(t, err, "does not join after 3 tries")
	assert.Equal(t, 3, h.f.tools.joins)

	h.f.tools.join = nil
	_, err = h.on(t, checkStep)
	require.NoError(t, err, "the owner mended the plan: the resumed draft joins it again")
	assert.Equal(t, 5, h.f.tools.joins, "the two failures it asked about are recalled, the third attempt is a new join, and the second run joins once more")
	assert.Len(t, h.f.summary().Managers, 2, "the answered questions are not asked again")
}
