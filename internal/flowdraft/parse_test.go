package flowdraft

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const goodQuestions = `## Names used
- ` + "`Judge.Managed`" + ` from Story 2: not given
## Names defined
none
## Proposed
none
## Entry lines
- Story 4 **Files:**: add effects.go; the interface is large
## Size
- Story 4: 6 subtasks: the ground; split: none
`

func TestCheckQuestions(t *testing.T) {
	assert.NoError(t, checkQuestions(goodQuestions))
	assert.NoError(t, checkQuestions("  ## Names used  \nnone\n## Names defined\nnone\n## Proposed\nnone\n## Entry lines\nnone\n## Size\n\n- Story 1: 2 subtasks\n"), "a heading may carry spaces and a list blank lines")
}

func TestCheckQuestions_RefusesWhatIsNotTheFiveLists(t *testing.T) {
	for name, text := range map[string]struct {
		text string
		want string
	}{
		"empty":        {"", `"## Names used"`},
		"missing last": {"## Names used\nnone\n## Names defined\nnone\n## Proposed\nnone\n## Entry lines\nnone\n", `"## Size"`},
		"out of order": {"## Names used\nnone\n## Proposed\nnone\n## Names defined\nnone\n## Entry lines\nnone\n## Size\nnone\n", `"## Proposed"`},
		"repeated":     {"## Names used\nnone\n## Names used\nnone\n", `"## Names used"`},
		"extra":        {"## Names used\nnone\n## Names defined\nnone\n## Proposed\nnone\n## Entry lines\nnone\n## Size\nnone\n## Notes\nmore\n", `"## Notes"`},
		"empty list":   {"## Names used\n\n## Names defined\nnone\n## Proposed\nnone\n## Entry lines\nnone\n## Size\nnone\n", `"## Names used"`},
		"empty last":   {"## Names used\nnone\n## Names defined\nnone\n## Proposed\nnone\n## Entry lines\nnone\n## Size\n", `"## Size"`},
		"prose first":  {"Here are my questions.\n## Names defined\nnone\n", `"## Names defined"`},
	} {
		err := checkQuestions(text.text)
		if assert.Error(t, err, name) {
			assert.ErrorContains(t, err, text.want, name)
		}
	}
}

const goodReview = `FINDING Critical SPEC §5: the rotation mints before it revokes; a crash between loses the token; revoke first
FINDING Important CONTRACT ` + "`Judge.Open`" + `: it says nothing of a rejected edit; the plan stays dirty; name the drop
- FINDING Important ENTRY Story 4 Files: it omits effects.go; the interface has no home; add it
COVERAGE spec §10 to §14 read; contract lines 152; files: internal/flowrun/engine.go; CLAUDE.md: internal/flowrun/CLAUDE.md
`

func TestParseSkeletonReview(t *testing.T) {
	found, coverage, err := parseSkeletonReview(goodReview)
	require.NoError(t, err)
	assert.Equal(t, "spec §10 to §14 read; contract lines 152; files: internal/flowrun/engine.go; CLAUDE.md: internal/flowrun/CLAUDE.md", coverage)
	require.Len(t, found, 3)
	assert.Equal(t, Finding{Source: SourceSkeleton, Severity: "Critical", Text: "SPEC §5: the rotation mints before it revokes; a crash between loses the token; revoke first"}, found[0])
	assert.Equal(t, "Important", found[1].Severity)
	assert.Equal(t, "CONTRACT `Judge.Open`: it says nothing of a rejected edit; the plan stays dirty; name the drop", found[1].Text)
	assert.False(t, found[1].Entry)
	assert.Empty(t, found[1].Stories)
	assert.Equal(t, Finding{Source: SourceSkeleton, Severity: "Important", Stories: []string{"4"}, Entry: true, Text: "ENTRY Story 4 Files: it omits effects.go; the interface has no home; add it"}, found[2], "a bulleted line reads too")
}

func TestParseSkeletonReview_ReadsNoneAndEntriesOfDottedIds(t *testing.T) {
	found, coverage, err := parseSkeletonReview("FINDING none\nCOVERAGE spec read\n")
	require.NoError(t, err)
	assert.Empty(t, found)
	assert.Equal(t, "spec read", coverage)
	found, _, err = parseSkeletonReview("**FINDING** Critical ENTRY Story 4b Form: it is brief; it holds a store write; make it full\nCOVERAGE x\n")
	require.NoError(t, err)
	if assert.Len(t, found, 1) {
		assert.Equal(t, []string{"4b"}, found[0].Stories)
		assert.True(t, found[0].Entry)
	}
}

func TestParseSkeletonReview_RefusesAReportItCannotTrust(t *testing.T) {
	_, _, err := parseSkeletonReview("FINDING Critical SPEC §5: x; y; z\n")
	assert.ErrorContains(t, err, "COVERAGE", "a report with no COVERAGE line is a quiet reviewer's")
	_, _, err = parseSkeletonReview("FINDING Minor SPEC §5: x; y; z\nCOVERAGE x\n")
	assert.ErrorContains(t, err, "can't read", "the severities are Critical and Important")
	_, _, err = parseSkeletonReview("FINDING the spec is fine\nCOVERAGE x\n")
	assert.ErrorContains(t, err, "can't read")
	_, _, err = parseSkeletonReview("FINDING Critical NOTE §5: x\nCOVERAGE x\n")
	assert.ErrorContains(t, err, "can't read", "a finding is about the spec, the contract or an entry")
	_, _, err = parseSkeletonReview("FINDING Critical ENTRY the Files line: it omits effects.go\nCOVERAGE x\n")
	assert.ErrorContains(t, err, "Story <id>", "an ENTRY finding names its story")
	_, _, err = parseSkeletonReview("FINDING Critical ENTRY Story 4, Files: x\nCOVERAGE x\n")
	assert.ErrorContains(t, err, "Story <id>", "`4,` is no story id")
	_, _, err = parseSkeletonReview("FINDING Critical ENTRY Story 4's Files: x\nCOVERAGE x\n")
	assert.ErrorContains(t, err, "Story <id>", "`4's` is no story id")
}

func TestParseSkeletonReview_ReadsEveryBullet(t *testing.T) {
	for _, bullet := range []string{"- ", "* ", "+ ", "1. ", "12) ", ""} {
		found, _, err := parseSkeletonReview(bullet + "FINDING Important ENTRY Story 4.1 Files: it omits effects.go\nCOVERAGE x\n")
		require.NoError(t, err, bullet)
		if assert.Len(t, found, 1, "a %q-bulleted FINDING is still the line", bullet) {
			assert.Equal(t, []string{"4.1"}, found[0].Stories, bullet)
		}
	}
	found, _, err := parseSkeletonReview("* FINDING Critical SPEC §5: x; y; z\n* COVERAGE spec read\n")
	require.NoError(t, err)
	assert.Len(t, found, 1)
}

func TestSkeletonFile(t *testing.T) {
	found, coverage, err := parseSkeletonReview(goodReview)
	require.NoError(t, err)
	found[0].ID, found[1].ID, found[2].ID = "K1", "K2", "K3"
	text := skeletonFile(found, coverage)
	assert.Contains(t, text, "K1: FINDING Critical SPEC §5: the rotation mints before it revokes")
	assert.Contains(t, text, "K3: FINDING Important ENTRY Story 4 Files: it omits effects.go")
	assert.Contains(t, text, "\nCOVERAGE spec §10 to §14 read")
	assert.NotContains(t, text, "FINDING none")
	assert.Contains(t, skeletonFile(nil, "spec read"), "FINDING none\n")
}

func TestParseSettlement(t *testing.T) {
	s, err := parseSettlement([]string{
		"SETTLED: K1: split the names between Story 2 and Story 3",
		"SETTLED: K2: added the drop to the contract",
		"CLOSE: K3: the spec's §4 already says it: the plan stays dirty",
		"SPLIT: 4: 4, 4b",
		"FIX: 5: Judge.Managed gained a field",
		"FIX: 5: the memo key mgrok: is new",
		"WAVE: R3.2: 3, 4",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"K1": "split the names between Story 2 and Story 3", "K2": "added the drop to the contract"}, s.Settled)
	assert.Equal(t, map[string]string{"K3": "the spec's §4 already says it: the plan stays dirty"}, s.Closed, "a reason keeps its colons")
	assert.Equal(t, []Split{{Story: "4", A: "4", B: "4b"}}, s.Splits)
	assert.Equal(t, []Fix{{Story: "5", Text: "Judge.Managed gained a field"}, {Story: "5", Text: "the memo key mgrok: is new"}}, s.Fixes)
	assert.Equal(t, map[string][]string{"R3.2": {"3", "4"}}, s.Waves)
}

func TestParseSettlement_NoLinesIsEmptyNotAnError(t *testing.T) {
	s, err := parseSettlement(nil)
	require.NoError(t, err)
	assert.Empty(t, s.Settled)
	assert.Empty(t, s.Closed)
	assert.Empty(t, s.Splits)
	assert.Empty(t, s.Fixes)
	assert.Empty(t, s.Waves)
	s, err = parseSettlement([]string{"ANSWER: x", "STATUS: DONE"})
	require.NoError(t, err)
	assert.Empty(t, s.Settled, "a line that is no settlement tag is none of its business")
}

func TestParseSettlement_RefusesALineItCannotTrust(t *testing.T) {
	for name, line := range map[string]string{
		"no id":             "SETTLED: split the names",
		"no text":           "SETTLED: K1:",
		"empty close":       "CLOSE: K1:   ",
		"a spaced id":       "SETTLED: K1 and K2: both",
		"split one half":    "SPLIT: 4: 4b",
		"split empty half":  "SPLIT: 4: 4,",
		"split same halves": "SPLIT: 4: 4b, 4b",
		"split three":       "SPLIT: 4: 4, 4b, 4c",
		"fix no story":      "FIX: what changed",
		"wave no stories":   "WAVE: R3.2:",
		"wave empty story":  "WAVE: R3.2: 3,, 4",
	} {
		_, err := parseSettlement([]string{line})
		assert.Error(t, err, name)
	}
}

func TestParseSettlement_RefusesAFindingSettledTwiceOrBothWays(t *testing.T) {
	for name, lines := range map[string][]string{
		"settled twice":       {"SETTLED: K1: a", "SETTLED: K1: b"},
		"closed twice":        {"CLOSE: K1: a", "CLOSE: K1: b"},
		"settled then closed": {"SETTLED: K1: a", "CLOSE: K1: b"},
		"closed then settled": {"CLOSE: K1: b", "SETTLED: K1: a"},
		"closed and waved":    {"CLOSE: R3.1: b", "WAVE: R3.1: 3"},
		"split twice":         {"SPLIT: 4: 4, 4b", "SPLIT: 4: 4, 4c"},
		"waved twice":         {"WAVE: M1: 3", "WAVE: M1: 4"},
	} {
		_, err := parseSettlement(lines)
		assert.Error(t, err, name)
	}
	_, err := parseSettlement([]string{"SETTLED: K1: a", "SETTLED: K2: b", "WAVE: K1: 3"})
	assert.NoError(t, err, "a settled finding may still be waved: the wave is a story's, not a finding's closing")
}

func TestParseDrafter(t *testing.T) {
	d := parseDrafter("ENTRY: Story 4 **Files:**: add effects.go; the interface needs a home\n" +
		"- ENTRY: Story 4 **Verify:**: add ./tools/claudemd/; the docs lint reads CLAUDE.md\n" +
		"UNAPPLIED: R3.2: the finding cites a line that is no longer there\n" +
		"UNAPPLIED: K1: contradicts K2: left to the manager\n" +
		"QUESTION: Which file holds the key?\n" +
		"STATUS: NEEDS_CONTEXT\n")
	assert.Equal(t, []string{"Story 4 **Files:**: add effects.go; the interface needs a home", "Story 4 **Verify:**: add ./tools/claudemd/; the docs lint reads CLAUDE.md"}, d.Entries)
	assert.Equal(t, map[string]string{"R3.2": "the finding cites a line that is no longer there", "K1": "contradicts K2: left to the manager"}, d.Unapplied)
	assert.Equal(t, "Which file holds the key?", d.Question)
}

func TestParseDrafter_NothingToReport(t *testing.T) {
	d := parseDrafter("STATUS: DONE\nENTRY:\nUNAPPLIED:\nQUESTION:\n")
	assert.Empty(t, d.Entries, "an empty ENTRY line is no entry")
	assert.NotNil(t, d.Unapplied, "the map is ready to read")
	assert.Empty(t, d.Unapplied)
	assert.Equal(t, "", d.Question)
	assert.Equal(t, "second", parseDrafter("QUESTION: first\nQUESTION: second\n").Question, "the last gap is the one the report ends on")
}

func TestParseDrafter_ReadsLeniently(t *testing.T) {
	d := parseDrafter("UNAPPLIED: : x\n")
	assert.Empty(t, d.Unapplied, "a line with no id is no entry, and nothing is refused")
	d = parseDrafter("UNAPPLIED: R3.2 and K1: x\n")
	assert.Equal(t, map[string]string{"R3.2 and K1": "x"}, d.Unapplied, "an id is kept as written; the re-checks of a fixed draft catch a claim that names nothing")
}

func TestParseSeams(t *testing.T) {
	found, coverage, err := parseSeams(`FINDING Critical Story 3, Story 4: Story 4 calls Judge.Open (D/S4.md:210) that Story 3 defines as Judge.Opened (D/S3.md:88)
- FINDING Important Story 2 ENTRY: its Files line omits d.go, which its draft edits (D/S2.md:40)
**FINDING** Important Story 4b: plan.go lists a count (D/S4b.md:5) the story changes
COVERAGE packet read; contract lines 120; premises checked: 6
`)
	require.NoError(t, err)
	assert.Equal(t, "packet read; contract lines 120; premises checked: 6", coverage)
	require.Len(t, found, 3)
	assert.Equal(t, seamsFinding{Severity: "Critical", Stories: []string{"3", "4"}, Text: "Story 4 calls Judge.Open (D/S4.md:210) that Story 3 defines as Judge.Opened (D/S3.md:88)"}, found[0], "two stories, and a colon inside the defect")
	assert.Equal(t, seamsFinding{Severity: "Important", Stories: []string{"2"}, Entry: true, Text: "its Files line omits d.go, which its draft edits (D/S2.md:40)"}, found[1], "a bulleted ENTRY finding reads too")
	assert.Equal(t, []string{"4b"}, found[2].Stories, "a bold tag and an id with a letter")
}

func TestParseSeams_ReadsNone(t *testing.T) {
	found, coverage, err := parseSeams("FINDING none\nCOVERAGE packet read\n")
	require.NoError(t, err)
	assert.Empty(t, found)
	assert.Equal(t, "packet read", coverage)
}

func TestParseSeams_RefusesAReportItCannotTrust(t *testing.T) {
	_, _, err := parseSeams("FINDING Critical Story 3: x\n")
	assert.ErrorContains(t, err, "COVERAGE", "a report with no COVERAGE line is a quiet recon's")
	for name, line := range map[string]string{
		"minor":       "FINDING Minor Story 3: x",
		"no story":    "FINDING Important the packet is fine: x",
		"empty id":    "FINDING Important Story : x",
		"no defect":   "FINDING Important Story 3:",
		"no colon":    "FINDING Important Story 3 x",
		"two words":   "FINDING Important Story 3 and Story 4: x",
		"prose first": "FINDING the contracts match",
	} {
		_, _, err := parseSeams(line + "\nCOVERAGE x\n")
		assert.ErrorContains(t, err, "can't read", name)
	}
}

const goodRisk = `FINDING Critical plan:412: the rotation mints before it revokes; a crash between loses the token; revoke first
- FINDING Minor plan:430: the test never injects the failure; inject it
SPEC plan:398: the entry mandates one lock for both stores, which deadlocks two callers; split the lock
FIXED R3.1
COVERAGE Tasks 5.3, 5.4 read
`

func TestParseReview(t *testing.T) {
	lines, coverage, err := parseReview(goodRisk)
	require.NoError(t, err)
	assert.Equal(t, "Tasks 5.3, 5.4 read", coverage)
	assert.Equal(t, []reviewLine{
		{Severity: "Critical", Plan: 412, Text: "the rotation mints before it revokes; a crash between loses the token; revoke first"},
		{Severity: "Minor", Plan: 430, Text: "the test never injects the failure; inject it"},
		{Severity: "SPEC", Plan: 398, Text: "the entry mandates one lock for both stores, which deadlocks two callers; split the lock"},
	}, lines, "a bulleted line reads, a SPEC line is severity SPEC, and a re-check's FIXED line is none of its business")
	lines, coverage, err = parseReview("FINDING none\nCOVERAGE Tasks 1.1 read\n")
	require.NoError(t, err)
	assert.Empty(t, lines)
	assert.Equal(t, "Tasks 1.1 read", coverage)
}

func TestParseReview_RefusesAReportItCannotTrust(t *testing.T) {
	_, _, err := parseReview("FINDING Critical plan:4: x; y\n")
	assert.ErrorContains(t, err, "COVERAGE")
	for name, line := range map[string]string{
		"no plan line":   "FINDING Critical: the lock is wrong",
		"a plan word":    "FINDING Important plan:x: the lock is wrong",
		"seams severity": "FINDING Minor Story 3: x",
		"empty defect":   "FINDING Important plan:4:",
		"a bad SPEC":     "SPEC plan:four: the entry is wrong",
	} {
		_, _, err := parseReview(line + "\nCOVERAGE x\n")
		assert.ErrorContains(t, err, "can't read", name)
	}
}

func TestPremiseShape(t *testing.T) {
	assert.Equal(t, "", premiseShape("plan:5 | HOLDS | - | | fine\n1 flags: 1 hold, 0 cosmetic, 0 design, 0 unsure\n"))
	assert.Equal(t, "", premiseShape("**3 flags**: 3 hold, 0 cosmetic, 0 design, 0 unsure\n"), "a bold count line reads")
	assert.Contains(t, premiseShape("plan:5 | HOLDS | - | | fine\n"), "N flags", "a report with no count line is cut short")
	assert.Contains(t, premiseShape(""), "N flags")
}
