package flowview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowdraft"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveRec saves a pipeline record id of planP in state, mutate adjusting it
// first.
func saveRec(t *testing.T, state, id, st string, mutate func(*flowpipe.Record)) {
	t.Helper()
	rec := &flowpipe.Record{Schema: flowpipe.Schema, ID: id, State: st, Plan: planP, Spec: specP, Submitted: "2026-11-30T10:00:00Z"}
	if mutate != nil {
		mutate(rec)
	}
	require.NoError(t, flowpipe.Save(flowpipe.Path(state, id), rec))
}

// planRepo is branchRepo with the plan committed, and its default state dir.
func planRepo(t *testing.T) (repo, base, records, state string) {
	t.Helper()
	repo, base, records = branchRepo(t)
	commitFile(t, repo, planP, joined(specP, "", "1"))
	return repo, base, records, flowStateDir(t, repo)
}

// summaryOfPlan is the one summary of got that names planP.
func summaryOfPlan(t *testing.T, got []Summary) Summary {
	t.Helper()
	for _, s := range got {
		if s.Plan == planP {
			return s
		}
	}
	require.Fail(t, "no summary of the plan", "%+v", got)
	return Summary{}
}

func TestStateDir_IsTheDirFindReads(t *testing.T) {
	repo := gitRepo(t)
	got, err := StateDir(repo)
	require.NoError(t, err)
	assert.Equal(t, flowStateDir(t, repo), got)
	assert.True(t, filepath.IsAbs(got))
	assert.NoDirExists(t, got)

	writeFile(t, repo, ".claude/flow.toml", "[paths]\nstate = \"st\"\n")
	got, err = StateDir(repo)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(repo, "st"), got)
	assert.NoDirExists(t, got)

	writeFile(t, repo, ".claude/flow.toml", "[paths]\nstate = \"\"\"x\"\"\"\n")
	_, err = StateDir(repo)
	assert.Error(t, err)
	assert.NoDirExists(t, filepath.Join(repo, "st"))
	assert.NoDirExists(t, flowStateDir(t, repo))
}

func TestFind_ARecordIsTheSummarysPipeline(t *testing.T) {
	repo, base, records, state := planRepo(t)
	saveRec(t, state, "p", flowpipe.StateSubmitted, nil)
	planMod, err := os.Stat(filepath.Join(repo, planP))
	require.NoError(t, err)
	later := planMod.ModTime().Add(24 * time.Hour)
	require.NoError(t, os.Chtimes(flowpipe.Path(state, "p"), later, later))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	s := got[0]
	require.NotNil(t, s.Pipeline)
	assert.Equal(t, "p", s.Pipeline.ID)
	assert.Equal(t, flowpipe.StateSubmitted, s.Pipeline.State)
	assert.Equal(t, flowpipe.Path(state, "p"), s.PipelinePath)
	assert.True(t, filepath.IsAbs(s.PipelinePath))
	assert.Nil(t, s.PipelineDraft)
	assert.Nil(t, s.PipelineRun)
	assert.Empty(t, s.PipelineErr)
	assert.Empty(t, s.EnginePipeline)
	assert.True(t, later.Equal(s.Updated), "the record's mtime moves Updated: %v", s.Updated)
}

func TestFind_TheLiveRecordIsTheOne(t *testing.T) {
	pick := func(t *testing.T, recs map[string]func(*flowpipe.Record), states map[string]string) string {
		repo, base, records, state := planRepo(t)
		for id, mut := range recs {
			saveRec(t, state, id, states[id], mut)
		}
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		s := summaryOfPlan(t, got)
		require.NotNil(t, s.Pipeline)
		return s.Pipeline.ID
	}
	at := func(when string) func(*flowpipe.Record) { return func(r *flowpipe.Record) { r.Submitted = when } }
	recs := map[string]func(*flowpipe.Record){
		"a": at("2026-11-30T12:00:00Z"), "b": at("2026-11-30T10:00:00Z"), "c": at("2026-11-30T09:00:00Z"),
	}
	assert.Equal(t, "b", pick(t, recs, map[string]string{"a": flowpipe.StateEnded, "b": flowpipe.StateDrafting, "c": flowpipe.StateCancelled}),
		"the live one, though an ended one is newer")
	assert.Equal(t, "a", pick(t, recs, map[string]string{"a": flowpipe.StateEnded, "b": flowpipe.StateEnded, "c": flowpipe.StateCancelled}),
		"no live one: the greatest Submitted")
	tie := map[string]func(*flowpipe.Record){"a": at("2026-11-30T10:00:00Z"), "b": at("2026-11-30T10:00:00Z")}
	assert.Equal(t, "b", pick(t, tie, map[string]string{"a": flowpipe.StateEnded, "b": flowpipe.StateEnded}), "a tie: the later file name")
}

func TestFind_TheEnginesThatNameTheRecord(t *testing.T) {
	repo, base, records, state := planRepo(t)
	saveRec(t, state, "p", flowpipe.StateDrafting, nil)
	named := func(id, pipeline, status, start string) {
		st := draftState(id, status)
		st.Pipeline, st.Start = pipeline, start
		writeDraft(t, state, st)
	}
	named("p-draft", "p", flowcore.Running, "2026-11-30T10:00:00Z")
	named("hand", "", flowcore.Done, "2026-11-30T11:00:00Z")
	named("x-draft", "other", flowcore.Running, "2026-11-30T12:00:00Z")
	other := runState("r", flowrun.Running)
	other.Pipeline = "other"
	writeRun(t, state, other)
	require.NoError(t, os.WriteFile(filepath.Join(state, "drafts", "bad.json"), []byte("{"), 0o600))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	s := summaryOfPlan(t, got)
	assert.Equal(t, &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}, s.PipelineDraft)
	assert.Nil(t, s.PipelineRun)
	assert.Empty(t, s.PipelineErr)
}

func TestFind_ARecordWhoseEngineStateIsGoneSaysSo(t *testing.T) {
	gone := "pipeline p: the pipeline's engine state is gone"
	look := func(t *testing.T, st string, setup func(t *testing.T, state string)) Summary {
		repo, base, records, state := planRepo(t)
		saveRec(t, state, "p", st, nil)
		if setup != nil {
			setup(t, state)
		}
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		s := summaryOfPlan(t, got)
		require.NotNil(t, s.Pipeline)
		return s
	}
	s := look(t, flowpipe.StateDrafting, nil)
	assert.Equal(t, gone, s.PipelineErr)
	assert.Equal(t, flowpipe.StateDrafting, s.Pipeline.State, "the record is the one stored, never moved")
	assert.Equal(t, gone, look(t, flowpipe.StateDrafting, func(t *testing.T, state string) {
		require.NoError(t, os.MkdirAll(filepath.Join(state, "drafts"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(state, "drafts", "p-draft.json"), []byte("{"), 0o600))
	}).PipelineErr)
	assert.Equal(t, gone, look(t, flowpipe.StateRunning, nil).PipelineErr)

	assert.Empty(t, look(t, flowpipe.StateDrafting, func(t *testing.T, state string) {
		st := draftState("p-draft", flowcore.Running)
		st.Pipeline = "p"
		writeDraft(t, state, st)
	}).PipelineErr)
	assert.Empty(t, look(t, flowpipe.StateSubmitted, nil).PipelineErr)
}

func TestFind_TheShownEnginesPipeline(t *testing.T) {
	repo, base, records, state := planRepo(t)
	saveRec(t, state, "p", flowpipe.StateDrafting, nil)
	find := func() Summary {
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		return summaryOfPlan(t, got)
	}
	assert.Empty(t, find().EnginePipeline, "no engine state at all")

	d := draftState("p-draft", flowcore.Running)
	d.Pipeline = "p"
	writeDraft(t, state, d)
	assert.Equal(t, "p", find().EnginePipeline)

	r := runState("hand", flowrun.Running)
	r.Start = "2026-11-30T11:00:00Z"
	writeRun(t, state, r)
	s := find()
	assert.Equal(t, "hand", s.Run, "the run started later is the one shown")
	assert.Empty(t, s.EnginePipeline)
	require.NotNil(t, s.Pipeline)
	assert.Equal(t, "p", s.Pipeline.ID)
}

func TestFind_ANewerRecordIsShownAndSaysNothing(t *testing.T) {
	repo, base, records, state := planRepo(t)
	require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
	require.NoError(t, os.WriteFile(flowpipe.Path(state, "p"),
		[]byte(`{"schema":2,"id":"p","state":"frozen","plan":"`+planP+`","submitted":"2026-11-30T10:00:00Z"}`), 0o600))
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	s := summaryOfPlan(t, got)
	require.NotNil(t, s.Pipeline)
	assert.Equal(t, "frozen", s.Pipeline.State)
	assert.Equal(t, 2, s.Pipeline.Schema)
	assert.Empty(t, s.PipelineErr)
}

func TestFind_ARecordNamesItsPlanEvenOutsideTheDiff(t *testing.T) {
	repo := gitRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	base := head(t, repo)
	saveRec(t, flowStateDir(t, repo), "p", flowpipe.StateSubmitted, nil)

	got, err := Find(repo, base, t.TempDir())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, planP, got[0].Plan)
	require.NotNil(t, got[0].Pipeline)
	assert.Equal(t, "p", got[0].Pipeline.ID)
}

func TestFind_ASubmittedRecordsGateTextIsItsStoriesBudgetAndEstimate(t *testing.T) {
	look := func(t *testing.T, mutate func(*flowpipe.Record)) Summary {
		repo, base, records, state := planRepo(t)
		saveRec(t, state, "p", flowpipe.StateSubmitted, mutate)
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		return summaryOfPlan(t, got)
	}
	s := look(t, func(r *flowpipe.Record) {
		r.Budget = "draft $15; run $43"
		r.Estimate = "about 12 stories-hours\n"
		r.Stories = []flowpipe.Entry{{ID: "1", Title: "Parser", Tier: "junior-dev", Form: "brief"}, {ID: "2", Title: "Wire", Tier: "intermediate-dev"}}
	})
	assert.Equal(t, "Budget: draft $15; run $43\nStories:\nStory 1  Parser  junior-dev  brief\nStory 2  Wire  intermediate-dev  full\nEstimate:\nabout 12 stories-hours", s.GateText)

	s = look(t, func(r *flowpipe.Record) { r.Budget = "draft $15"; r.Estimate = "x\n" })
	assert.Contains(t, s.GateText, "Stories: none")
	s = look(t, func(r *flowpipe.Record) { r.Budget = "draft $15" })
	assert.Equal(t, "Budget: draft $15\nStories: none", s.GateText, "no estimate, no Estimate: block")
}

func TestFind_ADraftedRecordsGateTextIsTheDraftsSummary(t *testing.T) {
	repo, base, records, state := planRepo(t)
	saveRec(t, state, "p", flowpipe.StateDrafted, func(r *flowpipe.Record) { r.Draft = "p-draft" })
	find := func() Summary {
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		return summaryOfPlan(t, got)
	}
	assert.Equal(t, "The draft's state can't be read (p-draft).", find().GateText)
	saveRec(t, state, "p", flowpipe.StateDrafted, nil)
	assert.Equal(t, "The draft's state can't be read.", find().GateText)

	st := draftState("p-draft", flowcore.Done)
	st.Pipeline, st.Budget = "p", 15
	st.Summary = flowdraft.Summary{Drafted: 2, Sources: []flowdraft.SourceCount{{Source: "skeleton", Found: 3, Closed: 1, Fixed: 1, Open: 1}}, USD: 3.5}
	writeDraft(t, state, st)
	loaded, err := flowdraft.Load(filepath.Join(state, "drafts", "p-draft.json"))
	require.NoError(t, err)
	got := find().GateText
	assert.Equal(t, strings.TrimRight(flowdraft.SummaryText(loaded), "\n"), got)
	assert.Contains(t, got, "Cost: $3.50 against a budget of $15")
}

func TestFind_OtherStatesHaveNoGateText(t *testing.T) {
	for _, c := range []struct {
		name  string
		state string
		setup func(t *testing.T, state string)
	}{
		{"drafting", flowpipe.StateDrafting, func(t *testing.T, state string) {
			st := draftState("p-draft", flowcore.Running)
			st.Pipeline = "p"
			writeDraft(t, state, st)
		}},
		{"running", flowpipe.StateRunning, func(t *testing.T, state string) {
			st := runState("p-run", flowrun.Running)
			st.Pipeline = "p"
			writeRun(t, state, st)
		}},
		{"ended", flowpipe.StateEnded, nil},
		{"cancelled", flowpipe.StateCancelled, nil},
		{"a drafting record whose engine state is gone", flowpipe.StateDrafting, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, base, records, state := planRepo(t)
			saveRec(t, state, "p", c.state, func(r *flowpipe.Record) { r.Budget = "draft $15"; r.Estimate = "x" })
			if c.setup != nil {
				c.setup(t, state)
			}
			got, err := Find(repo, base, records)
			require.NoError(t, err)
			assert.Empty(t, summaryOfPlan(t, got).GateText)
		})
	}
	t.Run("a newer record", func(t *testing.T) {
		repo, base, records, state := planRepo(t)
		require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
		require.NoError(t, os.WriteFile(flowpipe.Path(state, "p"),
			[]byte(`{"schema":2,"id":"p","state":"submitted","plan":"`+planP+`","budget":"draft $15"}`), 0o600))
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		assert.Empty(t, summaryOfPlan(t, got).GateText)
	})
}

func TestFind_AnUnreadableRecordIsASummaryOfItsOwn(t *testing.T) {
	repo, base, records, _ := planRepo(t)
	// The state dir is outside the tree (the default one, under .git, is inside it).
	state, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	writeFile(t, repo, ".claude/flow.toml", "[paths]\nstate = '"+state+"'\n")
	saveRec(t, state, "p", flowpipe.StateSubmitted, nil)
	dir := flowpipe.Dir(state)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "q.json"),
		[]byte(`{"schema":1,"id":"p","state":"submitted","plan":"`+planP+`"}`), 0o600))
	when := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, name := range []string{"bad.json", "q.json"} {
		require.NoError(t, os.Chtimes(filepath.Join(dir, name), when, when))
	}

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 3)
	plan := summaryOfPlan(t, got)
	require.NotNil(t, plan.Pipeline)
	assert.Equal(t, "p", plan.Pipeline.ID)
	assert.Empty(t, plan.PipelineErr)
	for name, why := range map[string]string{"bad": "bad JSON", "q": "is not the file's name"} {
		path := filepath.Join(dir, name+".json")
		var s Summary
		for _, c := range got {
			if c.Title == "pipeline "+name {
				s = c
			}
		}
		require.Equal(t, "pipeline "+name, s.Title)
		assert.Equal(t, path, s.Plan)
		assert.Equal(t, path, s.PipelinePath)
		assert.Contains(t, s.PipelineErr, why)
		assert.True(t, when.Equal(s.Updated), "Updated is the file's mtime: %v", s.Updated)
		assert.Empty(t, s.Stage)
		assert.Empty(t, s.Status)
		assert.Empty(t, s.Kind)
		assert.Empty(t, s.Run)
		assert.Empty(t, s.Unreadable)
		assert.Nil(t, s.Pipeline)
	}
}

func TestFind_AnUnreadableRecordInsideTheTreeHasARelativePlan(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, planP, joined(specP, "", "1"))
	writeFile(t, repo, ".claude/flow.toml", "[paths]\nstate = \"st\"\n")
	writeFile(t, repo, "st/pipelines/bad.json", "{")
	// The state dir is in the tree: keep it out of the plan files' way.
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte(".flow/\nst/\n.claude/\n"), 0o644))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	var s Summary
	for _, c := range got {
		if c.Title == "pipeline bad" {
			s = c
		}
	}
	require.Equal(t, "pipeline bad", s.Title)
	assert.Equal(t, "st/pipelines/bad.json", s.Plan)
	assert.Equal(t, filepath.Join(repo, "st", "pipelines", "bad.json"), s.PipelinePath)
}

func TestDetail_AnUnreadablePipelineRecordHasNoBoard(t *testing.T) {
	repo, base, records, _ := planRepo(t)
	// The state dir is outside the tree, as the unreadable-summary test's is.
	state, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	writeFile(t, repo, ".claude/flow.toml", "[paths]\nstate = '"+state+"'\n")
	require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
	bad := filepath.Join(flowpipe.Dir(state), "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{"), 0o600))

	d, err := Detail(repo, base, records, bad)
	require.NoError(t, err)
	assert.Equal(t, bad, d.Plan)
	assert.Equal(t, "pipeline bad", d.Title)
	assert.Equal(t, bad, d.PipelinePath)
	assert.Contains(t, d.PipelineErr, "bad JSON")
	assert.Empty(t, d.Stages, "no guessed strip")
	assert.Empty(t, d.Stories)
	assert.Empty(t, d.Stage)

	_, err = ReadDoc(repo, base, records, bad, DocPlan)
	assert.ErrorContains(t, err, "unreadable")
}
