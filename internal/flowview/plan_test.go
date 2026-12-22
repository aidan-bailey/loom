package flowview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The board reads a plan's fences by check-plan's rule: check_plan_test.py
// reads the same two files.
func TestParsePlan_ReadsTheSharedFixtureAsCheckPlanDoes(t *testing.T) {
	dir := filepath.Join("..", "..", "flow", "testdata")
	text, err := os.ReadFile(filepath.Join(dir, "fences.md"))
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, "fences.json"))
	require.NoError(t, err)
	var fixture struct {
		Stories []planStory `json:"stories"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Stories)

	h := parsePlan(string(text))
	assert.Equal(t, fixture.Stories, h.Stories)
	assert.Equal(t, "docs/superpowers/specs/2026-12-22-feedback-batch-1-design.md", h.Spec)
	assert.Equal(t, fixture.Stories, parsePlan(strings.ReplaceAll(string(text), "\n", "\r\n")).Stories, "with CRLF line endings")
}

// A marker quoted in a block that also holds a shorter fence doesn't end the
// skeleton; the real one does.
func TestSkeletonOf_StopsAtTheMarkerOutsideAFence(t *testing.T) {
	f3, f4 := strings.Repeat("`", 3), strings.Repeat("`", 4)
	head := "# Plan\n\n" + f4 + "markdown\n" + f3 + "\n" + joinMarker + "\n" + f3 + "\n" + joinMarker + "\n" + f4 + "\n\n## Stories\n"
	assert.Equal(t, head, skeletonOf(head+"\n"+joinMarker+"\n\n## Story 1: x\n"))
	assert.Equal(t, head, skeletonOf(head), "a plan with no marker is all skeleton")

	nested := "# Plan\n\n- quoted:\n\n    " + f3 + "\n" + joinMarker + "\n    " + f3 + "\n\n## Stories\n"
	assert.Equal(t, nested, skeletonOf(nested+"\n"+joinMarker+"\n"), "a block nested in a list, indented four")
}
