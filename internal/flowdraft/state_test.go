package flowdraft

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sampleState() *State {
	st := &State{Common: flowcore.Common{Schema: Schema, ID: "p-draft", Status: flowcore.Running, Plan: "docs/p.md", Spec: "docs/s.md", Base: "abc123", Start: "2026-11-26T11:45:42Z", Phase: PhaseQuestions}}
	st.Drafts = "/w/.flow/drafts/p"
	st.Part = "2 of 3"
	st.Budget = 43
	st.Stories = []Story{{ID: "1", Title: "The core", Tier: "deep", Form: "full", Files: []string{"a.go"}, Row: Row{Drafter: "p-draft-s1-draft1", Settled: 2}}}
	st.Findings = []Finding{{ID: "K1", Source: SourceSkeleton, Severity: "Critical", Text: "SPEC §3: x", State: FindingOpen}}
	st.Summary = Summary{Drafted: 1, Sources: []SourceCount{{Source: SourceSkeleton, Found: 1}}}
	return st
}

func TestSaveLoad_RoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts", "p-draft.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	st := sampleState()
	require.NoError(t, Save(path, st))
	got, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, st, got)
}

func TestSave_WritesCommonFlat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p-draft.json")
	require.NoError(t, Save(path, sampleState()))
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(b, &raw))
	for _, k := range []string{"schema", "id", "status", "plan", "spec", "base", "start", "phase", "drafts", "part", "budget", "stories", "findings", "summary"} {
		assert.Contains(t, raw, k)
	}
	assert.NotContains(t, raw, "Common")
	assert.NotContains(t, raw, "common")
}

func TestLoad_RefusesWhatItCannotRead(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}
	_, err := Load(write("other.json", `{"schema": 2, "id": "x"}`))
	assert.ErrorContains(t, err, "schema 2")
	_, err = Load(write("bad.json", `{"schema": `))
	assert.Error(t, err)
	_, err = Load(filepath.Join(dir, "missing.json"))
	assert.Error(t, err)
	st, err := Load(write("ok.json", `{"schema": 1, "id": "x"}`))
	if assert.NoError(t, err) {
		assert.Equal(t, "x", st.ID)
	}
}

func TestLoad_ReadsAStateWithTheOldSeamsSummary(t *testing.T) {
	p := filepath.Join(t.TempDir(), "old.json")
	body := `{"schema": 1, "id": "x", "summary": {"drafted": 2, "seams_names": 3, "seams_full": true, "wave_jobs": 1},
		"findings": [{"id": "M1", "source": "seams", "severity": "Important", "stories": ["2"], "state": "fixed", "text": "a seam"}]}`
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	st, err := Load(p)
	require.NoError(t, err, "a state the build with the seams recon saved still loads")
	assert.Equal(t, 2, st.Summary.Drafted)
	assert.Equal(t, 1, st.Summary.WaveJobs)
	require.Len(t, st.Findings, 1)
	assert.Equal(t, SourceSeams, st.Findings[0].Source)
}

func TestAddFinding_NumbersBySource(t *testing.T) {
	st := &State{}
	assert.Equal(t, "K1", st.addFinding(Finding{Source: SourceSkeleton, Text: "a"}))
	assert.Equal(t, "K2", st.addFinding(Finding{Source: SourceSkeleton, Text: "b"}))
	assert.Equal(t, "P1", st.addFinding(Finding{Source: SourcePremises, Text: "c"}))
	assert.Equal(t, "M1", st.addFinding(Finding{Source: SourceSeams, Text: "d"}))
	assert.Equal(t, "F1", st.addFinding(Finding{Source: SourceAmendment, Stories: []string{"3"}, Text: "e"}))
	assert.Equal(t, "R3.1", st.addFinding(Finding{Source: SourceReview, Stories: []string{"3"}, Text: "f"}))
	assert.Equal(t, "R3.2", st.addFinding(Finding{Source: SourceReview, Stories: []string{"3"}, Text: "g"}))
	assert.Equal(t, "R4.1", st.addFinding(Finding{Source: SourceReview, Stories: []string{"4", "5"}, Text: "h"}), "a review finding counts per story, by its first")
	assert.Equal(t, "F2", st.addFinding(Finding{Source: SourceAmendment, Text: "i"}))
	if assert.Len(t, st.Findings, 9) {
		assert.Equal(t, FindingOpen, st.Findings[0].State, "a finding with no state is open")
		assert.Equal(t, "K1", st.Findings[0].ID)
		assert.Equal(t, "i", st.Findings[8].Text)
	}
	assert.Equal(t, "K3", st.addFinding(Finding{Source: SourceSkeleton, State: FindingClosed, Text: "j"}))
	assert.Equal(t, FindingClosed, st.Findings[9].State, "a state the caller gave is kept")
}

func TestAddFinding_ADottedStoryIdKeepsItsOwnCount(t *testing.T) {
	st := &State{}
	assert.Equal(t, "R1.1", st.addFinding(Finding{Source: SourceReview, Stories: []string{"1"}}))
	assert.Equal(t, "R1.1.1", st.addFinding(Finding{Source: SourceReview, Stories: []string{"1.1"}}))
	assert.Equal(t, "R1.2", st.addFinding(Finding{Source: SourceReview, Stories: []string{"1"}}), "Story 1.1's finding is not Story 1's")
	assert.Equal(t, "R1.1.2", st.addFinding(Finding{Source: SourceReview, Stories: []string{"1.1"}}))
}

func TestFindingByID(t *testing.T) {
	st := &State{}
	st.addFinding(Finding{Source: SourceSkeleton, Text: "a"})
	st.addFinding(Finding{Source: SourceSeams, Text: "b"})
	f := st.findingByID("M1")
	if assert.NotNil(t, f) {
		assert.Equal(t, "b", f.Text)
		f.State = FindingClosed
		assert.Equal(t, FindingClosed, st.Findings[1].State, "the pointer is the state's own finding")
	}
	assert.Nil(t, st.findingByID("K9"))
	assert.Nil(t, st.findingByID(""))
}

func TestSkeleton_DecodesCheckPlansJSON(t *testing.T) {
	const out = `{"spec": "docs/s.md", "part": "2 of 3", "budget_draft": 43.5, "contract_lines": 152, "parallel": ["3+4"],
 "stories": [{"id": "1", "title": "The core", "tier": "deep", "form": "mechanical", "files": ["a.go", "b.go"], "after": ["0"], "markers": ["os.Environ()"]},
  {"id": "2", "title": "The judge", "tier": "light", "form": "", "files": [], "after": [], "markers": []}]}`
	var sk Skeleton
	require.NoError(t, json.Unmarshal([]byte(out), &sk))
	assert.Equal(t, "docs/s.md", sk.Spec)
	assert.Equal(t, "2 of 3", sk.Part)
	assert.Equal(t, 43.5, sk.BudgetDraft)
	assert.Equal(t, 152, sk.ContractLines)
	assert.Equal(t, []string{"3+4"}, sk.Parallel)
	if assert.Len(t, sk.Stories, 2) {
		assert.Equal(t, Entry{ID: "1", Title: "The core", Tier: "deep", Form: "mechanical", Files: []string{"a.go", "b.go"}, After: []string{"0"}, Markers: []string{"os.Environ()"}}, sk.Stories[0])
		assert.Equal(t, "light", sk.Stories[1].Tier)
	}
}

func TestJoinMapAndChecked_DecodeTheToolsJSON(t *testing.T) {
	var jm JoinMap
	require.NoError(t, json.Unmarshal([]byte(`{"stories": [{"id": "1", "start": 300, "lines": 40, "entry": [170, 178]}]}`), &jm))
	assert.Equal(t, []Joined{{ID: "1", Start: 300, Lines: 40, Entry: [2]int{170, 178}}}, jm.Stories)
	var ck []Checked
	require.NoError(t, json.Unmarshal([]byte(`[{"id": "2", "line": 341, "end": 380}]`), &ck))
	assert.Equal(t, []Checked{{ID: "2", Line: 341, End: 380}}, ck)
}

func TestEntry_Story_EffortFollowsTheMarkers(t *testing.T) {
	marked := Entry{ID: "6", Title: "The commands", Tier: "deep", Form: "full", Files: []string{"a.go"}, After: []string{"4"}, Markers: []string{"os.Environ()"}}
	s := marked.Story()
	assert.Equal(t, "xhigh", s.Effort)
	assert.Equal(t, Story{ID: "6", Title: "The commands", Tier: "deep", Form: "full", Effort: "xhigh", After: []string{"4"}, Markers: []string{"os.Environ()"}, Files: []string{"a.go"}}, s, "an empty Row")
	plain := Entry{ID: "7", Title: "Costs", Tier: "light", Markers: []string{}}
	assert.Equal(t, "", plain.Story().Effort, "no marker, no effort")
	s.Files[0], s.After[0], s.Markers[0] = "changed", "changed", "changed"
	assert.Equal(t, []string{"a.go"}, marked.Files, "the story's slices are copies")
	assert.Equal(t, []string{"4"}, marked.After)
	assert.Equal(t, []string{"os.Environ()"}, marked.Markers)
}
