package flowrun

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares got with testdata/name, or rewrites it under -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run go test ./internal/flowrun -update to write it")
	assert.Equal(t, string(want), got)
}

func briefState() (*State, *Story) {
	st := newState(story("2", "intermediate-dev"))
	st.Blocks.Developer = "Prefix for every build and test command: none\nServices: none\nLandmine notes (deep stories only):\n    Never drop a stash.\n    Never run loom."
	st.Blocks.Reviewer = "Prefix: none\nLandmine notes:\n    Never drop a stash."
	st.Blocks.DocWriter = "Prefix for every check command: none\nDoc paths (change only files these match): `*.md`"
	s := &st.Stories[0]
	s.Interfaces = "exposes `Run`"
	s.Row.Corrections = []string{"plan:212 | MOVED | COSMETIC | a.go:4 | it is in a.go now"}
	return st, s
}

func TestBriefs(t *testing.T) {
	st, s := briefState()
	findings := []Finding{{Severity: "Critical", File: "a.go", Line: 3, Fix: "guard it"}, {Severity: "Minor", Design: true, File: "b.go", Line: 9, Fix: "rename"}}
	failing := GateResult{Ended: "failed", Failing: []GateStep{{Line: "go test ./...", Verdict: "FAIL", Log: "/state/gates/r-s2-gates1/2.log"}}}
	golden(t, "developer.golden", DeveloperBrief(st, s))
	golden(t, "escalated.golden", withEarlier(DeveloperBrief(st, s), []string{"/state/agents/r-s2-dev1/report.md"}, "Use the cache."))
	golden(t, "fix-gates.golden", FixGatesBrief(st, s, "h1", "h4", failing, "Skip the flaky test."))
	golden(t, "fix-findings.golden", FixFindingsBrief(st, s, "h1", "h4", findings, []string{"the loop never ends"}, ""))
	golden(t, "review.golden", ReviewBrief(st, s, "h1", "h4", "/state/runs/r/conformance-2-h4.txt", "/state/agents/r-s2-dev1/report.md"))
	golden(t, "re-review.golden", ReReviewBrief(st, s, "h4", "h6", findings, nil))
	golden(t, "anti-seam.golden", AntiSeamBrief(st, "h9"))
	sent := []SentFinding{{Finding: Finding{Severity: "Critical", File: "a.go", Line: 3, Fix: "guard it"}, Report: "/state/agents/r-s2-review1/report.md"}}
	golden(t, "docs.golden", DocsBrief(st, s, "h1", "h6", "/state/agents/r-s2-dev1/report.md", sent))
	assert.Contains(t, DocsBrief(st, s, "h1", "h6", "/state/agents/r-s2-dev1/report.md", nil), "\nIts reviews sent no Critical or Important finding to a fix round.\n")
	golden(t, "premise.golden", PremiseBrief(st, PremiseGroup{Stories: []string{"2"}, Text: "Story 2 (plan:200): 3 premises, 1 flagged\n  plan:212  missing  a.go\n"}))
	final := Story{ID: finalStory}
	assert.Contains(t, FixFindingsBrief(st, &final, "h0", "h9", findings, nil, ""), "Fix these review findings in the whole implementation.")
}

func TestReviewBrief_SaysHowToReadAMechanicalOrBriefStory(t *testing.T) {
	for _, form := range []string{"mechanical", "brief"} {
		st, s := briefState()
		s.Form = form
		golden(t, "review-"+form+".golden", ReviewBrief(st, s, "h1", "h4", "/state/runs/r/conformance-2-h4.txt", "/state/agents/r-s2-dev1/report.md"))
	}
	for _, form := range []string{"full", ""} {
		st, s := briefState()
		s.Form = form
		golden(t, "review.golden", ReviewBrief(st, s, "h1", "h4", "/state/runs/r/conformance-2-h4.txt", "/state/agents/r-s2-dev1/report.md"))
	}
}

func TestStory_FormDecodesAndDefaults(t *testing.T) {
	var formed, plain Story
	require.NoError(t, json.Unmarshal([]byte(`{"id":"1","tier":"deep","review":"full","form":"mechanical"}`), &formed))
	require.NoError(t, json.Unmarshal([]byte(`{"id":"1","tier":"deep","review":"full"}`), &plain))
	assert.Equal(t, "mechanical", formed.Form)
	assert.Equal(t, "", plain.Form, "a plan from before forms gives none, which the briefs read as full")
}

func TestDeveloperBlock_ALightStoryLosesItsLandmineNotes(t *testing.T) {
	st, s := briefState()
	assert.Contains(t, developerBlock(st, s), "Never drop a stash.", "a deep story keeps them")
	s.Tier = "light"
	got := developerBlock(st, s)
	assert.Equal(t, "Prefix for every build and test command: none\nServices: none\nLandmine notes (deep stories only): none (a light story)", got)
}

// A brief story's review checks the names contract's Behaviour sentences
// (the brief-default spec, 2026-11-30); a full story's gets no form note.
func TestFormNote_ABriefStorysReviewChecksTheContractsBehaviour(t *testing.T) {
	note := formNote(&Story{Form: "brief"}, "b", "h")
	assert.Contains(t, note, "honours its Behaviour sentence in the names contract")
	assert.Contains(t, note, "a test pins it")
	assert.Contains(t, note, "no `CONTRACT` question")
	assert.Empty(t, formNote(&Story{Form: "full"}, "b", "h"))
}

// The plan's Global Constraints and a story's Review Focus lines reach its
// developer, its review and the final review (the superpowers v7 design,
// §4); a state without them gives today's briefs, which TestBriefs pins.
func TestBriefs_ReadTheHeaderBlocks(t *testing.T) {
	st, s := briefState()
	st.Constraints = true
	s.Focus = []string{"an empty name → refused", "a name of 300 bytes → refused, never truncated"}
	dev := DeveloperBrief(st, s)
	assert.Contains(t, dev, "The plan's `## Global Constraints` section binds every story: read it.\n")
	golden(t, "developer-blocks.golden", dev)
	review := ReviewBrief(st, s, "h1", "h4", "/state/runs/r/conformance-2-h4.txt", "/state/agents/r-s2-dev1/report.md")
	assert.Contains(t, review, "Review Focus lines this story owns, each to be pinned by a test that exercises it:\n- an empty name → refused\n")
	golden(t, "review-blocks.golden", review)
	final := AntiSeamBrief(st, "h9")
	assert.Contains(t, final, "Check that every line of the plan's `## Review Focus` section is pinned by a test that exercises it and passes, and that the plan's `## Global Constraints` hold across story boundaries.\n")
	golden(t, "anti-seam-blocks.golden", final)

	st.Constraints = false
	assert.NotContains(t, DeveloperBrief(st, s), "Global Constraints")
	assert.Contains(t, AntiSeamBrief(st, "h9"), "pinned by a test that exercises it and passes.\n", "focus alone")
	s.Focus = nil
	assert.NotContains(t, ReviewBrief(st, s, "h1", "h4", "c", "r"), "Review Focus")
	assert.NotContains(t, AntiSeamBrief(st, "h9"), "Review Focus")
}

// A failing gate whose output is gone has no log to send a developer to.
func TestFixGatesBrief_AStepWithNoLogNamesNone(t *testing.T) {
	st, s := briefState()
	brief := FixGatesBrief(st, s, "h1", "h4", GateResult{Ended: "failed", Failing: []GateStep{
		{Line: "go vet ./...", Verdict: "FAIL"}, {Line: "go test ./...", Verdict: "FAIL", Log: "/logs/2"},
	}}, "")
	assert.Contains(t, brief, "\n- FAIL: go vet ./... (no log)\n- FAIL: go test ./... (log: /logs/2)\n")
}
