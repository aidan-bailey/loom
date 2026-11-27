package flowview

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadDoc_OnlyTheFlowsOwnDocuments(t *testing.T) {
	repo, base, records, state := boardRepo(t)
	stem := strings.TrimSuffix(filepath.Base(planP), ".md")
	writeFile(t, repo, ".flow/drafts/"+stem+"/STATE.md", "**Phase:** committed\n")
	key, err := RepoKey(repo)
	require.NoError(t, err)
	writeFile(t, records, key+"/2026-11-10-p.md", "# Run: p\n")
	st := runState("r", flowrun.Running, flowrun.Story{ID: "1"})
	st.Agents = []string{"r-s1-dev1"}
	writeRun(t, state, st)
	writeFile(t, state, "agents/r-s1-dev1/report.md", "STATUS: DONE\n")
	writeFile(t, state, "agents/r-other/report.md", "STATUS: DONE\n")

	for doc, want := range map[string]string{
		DocSpec:                 "# P design\n",
		DocPlan:                 joined(specP, "", "1", "2", "3"),
		DocRecord:               "# Run: p\n",
		DocDraftsState:          "**Phase:** committed\n",
		DocReport + "r-s1-dev1": "STATUS: DONE\n",
	} {
		d, err := ReadDoc(repo, base, records, planP, doc)
		require.NoError(t, err, doc)
		assert.Equal(t, want, d.Text, doc)
		assert.False(t, d.Cut, doc)
	}
	sk, err := ReadDoc(repo, base, records, planP, DocSkeleton)
	require.NoError(t, err)
	assert.NotContains(t, sk.Text, "## Story 1:", "the skeleton stops at the marker")
	assert.Contains(t, sk.Text, "## Stories")
	assert.Equal(t, planP, sk.Path)

	for _, doc := range []string{DocReport + "r-other", DocReport + "../r-s1-dev1", "../etc/passwd", "plan/../x", "", "notes"} {
		_, err := ReadDoc(repo, base, records, planP, doc)
		assert.Error(t, err, doc)
	}
}

// The drafts-state document is the newest draft state of the plan rendered by
// flowdraft.StateDoc, whatever an old STATE.md says; with no draft state it is
// that file, and with neither it is refused.
func TestReadDoc_TheDraftsStateIsTheNewestDraftStatesRendering(t *testing.T) {
	repo, base, records, state := boardRepo(t)
	_, err := ReadDoc(repo, base, records, planP, DocDraftsState)
	assert.Error(t, err, "no draft state and no STATE.md")

	stem := strings.TrimSuffix(filepath.Base(planP), ".md")
	writeFile(t, repo, ".flow/drafts/"+stem+"/STATE.md", "**Phase:** from the old file\n")
	older := draftState("p-draft", flowrun.Done, true)
	older.Start, older.Phase = "2026-11-02T10:00:00Z", "committed"
	writeDraft(t, state, older)
	newer := draftState("p-draft-2", flowrun.Running, true, false)
	newer.Phase = "drafting 2 of 2"
	writeDraft(t, state, newer)

	got, err := ReadDoc(repo, base, records, planP, DocDraftsState)
	require.NoError(t, err)
	loaded, err := flowdraft.Load(filepath.Join(state, "drafts", "p-draft-2.json"))
	require.NoError(t, err)
	assert.Equal(t, flowdraft.StateDoc(loaded), got.Text)
	assert.Contains(t, got.Text, "drafting 2 of 2")
	assert.NotContains(t, got.Text, "from the old file")
	assert.Equal(t, filepath.Join(".git", "flow", "drafts", "p-draft-2.json"), got.Path)
	assert.False(t, got.Cut)
}

func TestReadDoc_CutsAtTheLimit(t *testing.T) {
	repo, base, records, _ := boardRepo(t)
	writeFile(t, repo, specP, "# P design\n"+strings.Repeat("x", DocLimit))
	d, err := ReadDoc(repo, base, records, planP, DocSpec)
	require.NoError(t, err)
	assert.True(t, d.Cut)
	assert.Len(t, d.Text, DocLimit)
}
