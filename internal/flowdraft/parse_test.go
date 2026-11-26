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
