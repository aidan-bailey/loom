package cli

import (
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Start keeps check-plan's constraints and each story's Review Focus lines
// in the run's state, for the briefs (the superpowers v7 design, §4); a
// plan without them starts a run with neither.
func TestFlowRun_StartKeepsTheHeaderBlocks(t *testing.T) {
	_, state, _ := runFixture(t, runStory("5", "intermediate-dev"))
	focused := runStory("5", "intermediate-dev")
	focused.Focus = []string{"an empty name → refused"}
	newRunTools = func(string) runTools {
		return fakeRunTools{stories: []flowrun.Story{focused}, constraints: true}
	}
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.True(t, st.Constraints)
	assert.Equal(t, []string{"an empty name → refused"}, st.Stories[0].Focus)
}

func TestFlowRun_StartWithoutTheHeaderBlocks(t *testing.T) {
	_, state, _ := runFixture(t, runStory("5", "intermediate-dev"))
	_, _, err := runRun(t, "", "start", "docs/plan.md")
	require.NoError(t, err)
	st, err := flowrun.Load(filepath.Join(state, "runs", "plan.json"))
	require.NoError(t, err)
	assert.False(t, st.Constraints)
	assert.Empty(t, st.Stories[0].Focus)
}
