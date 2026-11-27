package flowdraft

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func briefState() *State {
	return &State{Common: flowcore.Common{ID: "p-draft", Plan: "docs/superpowers/plans/p.md", Spec: "docs/superpowers/specs/s.md", Base: "abc1234"}, Drafts: "/w/.flow/drafts/p"}
}

// markedFile writes a file under dir whose text is a line of marker, and
// returns its path: a brief that holds the marker has pasted the file in.
func markedFile(t *testing.T, dir, name, marker string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte("# header\n"+marker+"\nmore\n"), 0o644))
	return path
}

func TestBriefHead_NamesThePathsAndHoldsNoProfile(t *testing.T) {
	dir := t.TempDir()
	const marker = "PROFILE-MARKER-7f3a9c"
	profile := markedFile(t, dir, "profile.md", marker)
	st := briefState()
	st.Drafts = dir
	head := briefHead(st, profile)
	for _, want := range []string{"docs/superpowers/plans/p.md", "docs/superpowers/specs/s.md", dir, profile, "names contract"} {
		assert.Contains(t, head, want)
	}
	assert.NotContains(t, head, marker, "the block is a file the brief names, never its text")
	for name, b := range map[string]string{
		"question": questionBrief(st, &Story{ID: "4b", Title: "T"}, profile),
		"draft":    draftBrief(st, &Story{ID: "4b", Title: "T"}, profile),
		"review":   reviewBrief(st, profile),
	} {
		assert.Contains(t, b, profile, name)
		assert.NotContains(t, b, marker, name)
	}
}

func TestQuestionBrief_AsksOnlyForTheQuestionsFile(t *testing.T) {
	st := briefState()
	s := &Story{ID: "4b", Title: "The engine runs"}
	b := questionBrief(st, s, "/w/.flow/drafts/p/profile.md")
	assert.Contains(t, b, "Story 4b")
	assert.Contains(t, b, "Question round: write only /w/.flow/drafts/p/questions/S4b.md, then report.")
	assert.Contains(t, b, "/w/.flow/drafts/p/S4b.md", "the draft's own file is named as where its draft would go")
	assert.Contains(t, b, "/w/.flow/drafts/p/profile.md")
}

func TestDraftBrief_AFreshDrafterHasNoQuestionRound(t *testing.T) {
	st := briefState()
	b := draftBrief(st, &Story{ID: "4b", Title: "The engine runs", After: []string{"2", "4"}}, "/w/profile.md")
	assert.NotContains(t, b, "Question round")
	assert.Contains(t, b, "/w/.flow/drafts/p/S4b.md")
	assert.Contains(t, b, "**Drafts after:** line (2, 4)")
	assert.Contains(t, b, "/w/.flow/drafts/p/S2.md, /w/.flow/drafts/p/S4.md")
	assert.NotContains(t, draftBrief(st, &Story{ID: "5", Title: "T"}, "/w/profile.md"), "Drafts after", "a story with no line has no note")
}

func TestResumeBrief_NamesTheDiffByPathAndNeverHoldsIt(t *testing.T) {
	st := briefState()
	s := &Story{ID: "5", Title: "T", After: []string{"4"}}
	st.Drafts = t.TempDir()
	const marker = "DIFF-MARKER-5e21b8"
	diff := markedFile(t, st.Drafts, "settled.diff", marker)
	b := resumeBrief(st, s, true)
	assert.Contains(t, b, diff, "the diff is named by its path")
	assert.NotContains(t, b, marker, "and never pasted in")
	assert.Contains(t, b, "The contract is settled. Re-read `## Names contract` and your entries, and draft.")
	assert.Contains(t, b, "finish it against the settled contract without redoing what is there")
	assert.Contains(t, b, filepath.Join(st.Drafts, "S5.md"))
	assert.Contains(t, b, "**Drafts after:** line (4)")
	same := resumeBrief(st, &Story{ID: "6", Title: "T"}, false)
	assert.NotContains(t, same, "settled.diff", "no diff, no path")
	assert.Contains(t, same, "changed no line")
	assert.NotContains(t, same, "Drafts after")
}

func TestReviewBrief_HoldsWhatTheReviewerNeeds(t *testing.T) {
	b := reviewBrief(briefState(), "/w/profile.md")
	for _, want := range []string{"docs/superpowers/plans/p.md", "docs/superpowers/specs/s.md", "abc1234", "/w/profile.md", "COVERAGE"} {
		assert.Contains(t, b, want)
	}
}

func TestManagerBrief_AnswersAndTheQuestion(t *testing.T) {
	st := briefState()
	q := flowcore.Question{Key: "ctx:p-draft-s3-draft1:1:1", Kind: flowcore.KindNeedsContext, Story: "3", Text: "Which file holds the key?", Paths: []string{"a/report.md"}}
	b := managerBrief(st, q, "", "")
	assert.Contains(t, b, "the draft p-draft")
	assert.Contains(t, b, "docs/superpowers/plans/p.md")
	assert.Contains(t, b, "None yet.")
	assert.Contains(t, b, "Kind: needs-context")
	assert.Contains(t, b, "Story: 3")
	assert.Contains(t, b, "Question key: ctx:p-draft-s3-draft1:1:1")
	assert.Contains(t, b, "- a/report.md")
	assert.Contains(t, b, "Its answer takes: an answer.")
	assert.Contains(t, b, "Which file holds the key?")
	df := managerBrief(st, flowcore.Question{Key: "spec:K1:1", Kind: flowcore.KindDesignFinding, Text: "t"}, "", "")
	assert.Contains(t, df, "Its answer takes: a decision, continue or stop.")
	assert.NotContains(t, df, "accept", "accept is no word of a draft's question")
	assert.Contains(t, b, "FIX: <story id>: <what changed for it>")
	assert.NotContains(t, b, "SETTLED:", "a gap's brief names no settlement line")
	assert.NotContains(t, b, "Your last attempt failed")
	assert.NotContains(t, b, "round 2")
	again := managerBrief(st, q, "- settle:1 (settle): x -- owner: y", "check-plan fails on the plan")
	assert.Contains(t, again, "- settle:1 (settle): x -- owner: y")
	assert.NotContains(t, again, "None yet.")
	assert.Contains(t, again, "Your last attempt failed")
	assert.Contains(t, again, "check-plan fails on the plan")
}

func TestManagerBrief_EachKindTellsItsLines(t *testing.T) {
	st := briefState()
	settle := managerBrief(st, flowcore.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "Settle."}, "", "")
	for _, want := range []string{"SETTLED: <finding id>: <what changed>", "CLOSE: <finding id>: <why it is wrong>", "SPLIT: <story id>: <half id>, <half id>", "Every id needs one of the two lines", "OWNER:"} {
		assert.Contains(t, settle, want)
	}
	assert.Contains(t, settle, "Its answer takes: a decision, continue or stop.")
	triage := managerBrief(st, flowcore.Question{Key: "triage:1", Kind: flowcore.KindTriage, Text: "Triage."}, "", "")
	assert.Contains(t, triage, "WAVE: <finding id>: <story id>[, <story id>]")
	assert.Contains(t, triage, "CLOSE: <finding id>: <why it is wrong>")
	assert.NotContains(t, triage, "SPLIT:", "only the settlement splits")
	check := managerBrief(st, flowcore.Question{Key: "check:1:3", Kind: flowcore.KindPlanCheck, Text: "Fix."}, "", "")
	assert.Contains(t, check, "FIX: <story id>: <what changed for it>")
	form1 := managerBrief(st, flowcore.Question{Key: "form:3:1", Kind: flowcore.KindForm, Text: "Form?"}, "", "")
	assert.Contains(t, form1, "first round is always the owner's")
	assert.Contains(t, form1, "Its answer takes: a decision, full, continue or stop.")
	form2 := managerBrief(st, flowcore.Question{Key: "form:3:2", Kind: flowcore.KindForm, Text: "Form?"}, "", "")
	assert.Contains(t, form2, "round 2")
	assert.Contains(t, form2, "Apply it to the skeleton")
	assert.NotContains(t, form2, "first round is always the owner's")
	assert.Contains(t, managerBrief(st, flowcore.Question{Key: "settle:2", Kind: flowcore.KindSettle, Text: "Settle."}, "", ""), "round 2")
}

func TestManagerBrief_NeverAnswersStopOrContinue(t *testing.T) {
	b := managerBrief(briefState(), flowcore.Question{Key: "settle:1", Kind: flowcore.KindSettle, Text: "Settle."}, "", "")
	assert.Contains(t, b, "Never answer `stop` or `continue`")
	assert.Contains(t, b, "never edit a story's draft")
}

func TestRoundOf(t *testing.T) {
	assert.Equal(t, 1, roundOf("settle:1"))
	assert.Equal(t, 3, roundOf("ctx:p-draft-s3-draft1:2:3"))
	assert.Equal(t, 1, roundOf("settle"), "a key with no round is round 1")
	assert.Equal(t, 1, roundOf("entry:3:x"))
}

func TestPremiseBrief_HoldsTheGroupsFlagsAndTheCommit(t *testing.T) {
	g := flowcore.PremiseGroup{Stories: []string{"1", "2"}, Text: "Story 1 (plan:10): 3 premises, 1 flagged\n  plan:20 a.go:5 stale\n"}
	b := premiseBrief(briefState(), g)
	for _, want := range []string{"docs/superpowers/plans/p.md", "abc1234", "Story 1 (plan:10): 3 premises, 1 flagged", "  plan:20 a.go:5 stale"} {
		assert.Contains(t, b, want)
	}
}

func TestReconBrief_NamesThePacketAndTheFourthQuestionOnlyForDeclaredPairs(t *testing.T) {
	st := briefState()
	b := reconBrief(st, "/w/.flow/drafts/p/profile.md", "/w/.flow/drafts/p/packets/seams.md", nil)
	for _, want := range []string{"/w/.flow/drafts/p/packets/seams.md", "docs/superpowers/plans/p.md", "docs/superpowers/specs/s.md", "/w/.flow/drafts/p/profile.md", "design registries",
		"1. Do the contracts", "2. Does the behaviour", "3. Which files outside", "FINDING <Critical|Important> Story <id>", "ENTRY", "FINDING none", "COVERAGE"} {
		assert.Contains(t, b, want)
	}
	assert.NotContains(t, b, "**Parallel:**", "no pair declared, no fourth question")
	b = reconBrief(st, "/w/.flow/drafts/p/profile.md", "/w/.flow/drafts/p/packets/seams.md", []string{"3+4", "5+6"})
	assert.Contains(t, b, "4. ")
	assert.Contains(t, b, "3+4, 5+6")
}

func TestRiskBrief_HoldsWhatTheReviewerNeeds(t *testing.T) {
	s := &Story{ID: "4b", Title: "The engine runs"}
	jr := Joined{ID: "4b", Start: 98, Lines: 30, Entry: [2]int{92, 96}}
	b := riskBrief(briefState(), "/w/.flow/drafts/p/profile.md", s, jr, "review (landmines: os.Environ())", "/w/.flow/drafts/p/risk/S4b.md")
	for _, want := range []string{"Story 4b", "docs/superpowers/plans/p.md", "plan lines 90 to 127", "docs/superpowers/specs/s.md", "abc1234",
		"/w/.flow/drafts/p/profile.md", "Story 4b: review (landmines: os.Environ())", "/w/.flow/drafts/p/risk/S4b.md", "COVERAGE"} {
		assert.Contains(t, b, want)
	}
}

func TestFixBrief_GivesDraftLinesAndAsksForUnappliedLines(t *testing.T) {
	s := &Story{ID: "4b", Title: "The engine runs"}
	fs := []Finding{
		{ID: "P1", Severity: "COSMETIC", Line: 3, Text: "plan:20 | STALE | COSMETIC | a.go:7 | moved"},
		{ID: "M2", Severity: "Important", Text: "Story 4b calls Judge.Open that Story 2 defines as Judge.Opened"},
		{ID: "F1", Text: "the key moved to key.go"},
	}
	b := fixBrief(briefState(), s, "/w/.flow/drafts/p/profile.md", fs, false)
	for _, want := range []string{"/w/.flow/drafts/p/S4b.md", "/w/.flow/drafts/p/profile.md", "fix job", "edit it and nothing else",
		"- P1 [COSMETIC] (draft line 3): plan:20 | STALE", "- M2 [Important]: Story 4b calls", "- F1: the key moved to key.go",
		"UNAPPLIED: <finding id>: <why>", "grep it for each name", "quoted by another story"} {
		assert.Contains(t, b, want)
	}
	assert.NotContains(t, b, "Question round", "a fix job has no question round")
}

func TestFixBrief_NamesNoFindingTextWhenAFileHoldsThem(t *testing.T) {
	s := &Story{ID: "4b", Title: "The engine runs"}
	fs := []Finding{{ID: "M2", Severity: "Important", Line: 3, Text: "Story 4b calls Judge.Open that Story 2 defines as Judge.Opened"}}
	b := fixBrief(briefState(), s, "/w/.flow/drafts/p/profile.md", fs, true)
	assert.Contains(t, b, "findings are in the file named below")
	assert.Contains(t, b, "UNAPPLIED: <finding id>: <why>", "the rest of the brief is the same")
	assert.NotContains(t, b, "Judge.Opened", "a finding's text is in its file, not pasted into every resume of the agent")
	assert.NotContains(t, b, "M2")
}

func TestFixNotes_NameTheFileAndWhatTheJobIs(t *testing.T) {
	assert.Contains(t, findingsNote("/w/.flow/drafts/p/findings/S4b.md"), "/w/.flow/drafts/p/findings/S4b.md")
	wave := waveNote("/w/.flow/drafts/p/findings/wave-S4b.md")
	for _, want := range []string{"wave job", "/w/.flow/drafts/p/findings/wave-S4b.md", "runs once", "UNAPPLIED: <finding id>: <why>"} {
		assert.Contains(t, wave, want)
	}
	owner := ownerNote("/w/.flow/drafts/p/findings/owner-S4b.md")
	for _, want := range []string{"owner", "/w/.flow/drafts/p/findings/owner-S4b.md", "decision"} {
		assert.Contains(t, owner, want)
	}
}

func TestReconChangedBrief_AsksTheTwoQuestionsOfTheListedPairs(t *testing.T) {
	b := reconChangedBrief(briefState(), "/w/.flow/drafts/p/profile.md", "/w/.flow/drafts/p/packets/seams-changed.md")
	for _, want := range []string{"/w/.flow/drafts/p/packets/seams-changed.md", "docs/superpowers/plans/p.md", "/w/.flow/drafts/p/profile.md",
		"still match", "behaviour across them", "FINDING <Critical|Important> Story <id>", "FINDING none", "COVERAGE"} {
		assert.Contains(t, b, want)
	}
	assert.NotContains(t, b, "Which files outside", "the changed-names recon asks about the listed pairs only")
}

func TestRecheckBrief_GivesTheDiffAndTheEarlierFindingsByID(t *testing.T) {
	s := &Story{ID: "4b", Title: "The engine runs"}
	jr := Joined{ID: "4b", Start: 98, Lines: 30, Entry: [2]int{92, 96}}
	fs := []Finding{{ID: "R4b.1", Severity: "Critical", Text: "the lock is released early"}, {ID: "R4b.2", Severity: "Important", Text: "the test never fails"}}
	b := recheckBrief(briefState(), "/w/.flow/drafts/p/profile.md", s, jr, "/w/.flow/drafts/p/risk/S4b.md", fs, "")
	for _, want := range []string{"Story 4b", "plan lines 90 to 127", "abc1234", "/w/.flow/drafts/p/risk/S4b.md",
		"re-check: `diff -u /w/.flow/drafts/p/reviewing/S4b.md /w/.flow/drafts/p/rechecking/S4b.md`",
		"- R4b.1 [Critical]: the lock is released early", "- R4b.2 [Important]: the test never fails", "FIXED <id>", "OPEN <id>: <why>", "COVERAGE"} {
		assert.Contains(t, b, want)
	}
}

func TestRecheckBrief_NamesTheReviewFileAndNoFindingTextWhenOneHoldsThem(t *testing.T) {
	s := &Story{ID: "4b", Title: "The engine runs"}
	jr := Joined{ID: "4b", Start: 98, Lines: 30, Entry: [2]int{92, 96}}
	fs := []Finding{{ID: "R4b.1", Severity: "Critical", Text: "the lock is released early"}}
	b := recheckBrief(briefState(), "/w/.flow/drafts/p/profile.md", s, jr, "/w/.flow/drafts/p/risk/S4b.md", fs, "/w/.flow/drafts/p/findings/review-S4b.md")
	for _, want := range []string{"/w/.flow/drafts/p/findings/review-S4b.md", "- R4b.1 [Critical]", "FIXED <id>", "OPEN <id>: <why>"} {
		assert.Contains(t, b, want)
	}
	assert.NotContains(t, b, "the lock is released early", "the text is in the review file")
}
