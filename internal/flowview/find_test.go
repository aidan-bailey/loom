package flowview

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	planP = "docs/superpowers/plans/2026-11-09-p.md"
	specP = "docs/superpowers/specs/2026-11-09-p-design.md"
)

// branchRepo is a repo whose main holds one commit, with a branch feat
// checked out at it; base is that commit.
func branchRepo(t *testing.T) (repo, base, records string) {
	t.Helper()
	repo = gitRepo(t)
	base = head(t, repo)
	git(t, repo, "checkout", "-q", "-b", "feat")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte(".flow/\n"), 0o644))
	return repo, base, t.TempDir()
}

func runState(id string, status string, stories ...flowrun.Story) *flowrun.State {
	return &flowrun.State{Common: flowrun.Common{Schema: flowrun.Schema, ID: id, Status: status, Plan: planP, Spec: specP, Base: "b0",
		Start: "2026-11-09T10:00:00Z", Memo: map[string]json.RawMessage{}}, Stories: stories}
}

func TestFind_TheBranchsOwnPlansOnly(t *testing.T) {
	repo := gitRepo(t)
	commitFile(t, repo, "docs/superpowers/plans/2026-01-01-old.md", skeleton("docs/superpowers/specs/old-design.md", "1"))
	base := head(t, repo)
	git(t, repo, "checkout", "-q", "-b", "feat")
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, skeleton(specP, "1", "2"))
	git(t, repo, "checkout", "-q", "main")
	commitFile(t, repo, "docs/superpowers/plans/2026-11-08-other.md", skeleton("docs/superpowers/specs/other-design.md", "1"))
	commitFile(t, repo, "docs/superpowers/specs/2026-11-08-other-design.md", "# Other\n")
	git(t, repo, "checkout", "-q", "feat")
	git(t, repo, "merge", "-q", "--no-edit", "main")

	got, err := Find(repo, base, t.TempDir())
	require.NoError(t, err)
	require.Len(t, got, 1, "%+v", got)
	s := got[0]
	assert.Equal(t, planP, s.Plan)
	assert.Equal(t, specP, s.Spec)
	assert.Equal(t, "P design", s.Title)
	assert.Equal(t, StageSpec, s.Stage)
	assert.Equal(t, StatusDesigned, s.Status)
	assert.Equal(t, 2, s.Total)
	assert.Empty(t, s.Unreadable)
}

func TestFind_ASpecWithNoPlanIsAFlowInDesign(t *testing.T) {
	repo, base, records := branchRepo(t)
	writeFile(t, repo, specP, "# P design\n\nbeing written\n")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, Summary{Plan: specP, Spec: specP, Title: "P design", Stage: StageDesign, Status: StatusDesigning, Updated: got[0].Updated}, got[0])

	// A plan that names the spec without being a flow's (an inline plan)
	// ends the flow in design: the design went on without flow.
	writeFile(t, repo, "docs/superpowers/plans/2026-11-09-p.md", "# P plan\n\nSpec: `"+specP+"`\n")
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestFind_ASpecWhosePlanWasCommittedBeforeTheBaseIsNoFlow(t *testing.T) {
	repo := gitRepo(t)
	commitFile(t, repo, "docs/superpowers/plans/2026-11-09-p.md", "# P plan\n\nSpec: `"+specP+"`\n")
	base := head(t, repo)
	git(t, repo, "checkout", "-q", "-b", "feat")
	commitFile(t, repo, specP, "# P design\n")
	got, err := Find(repo, base, t.TempDir())
	require.NoError(t, err)
	assert.Empty(t, got, "the plan that names the spec sits before the base, outside the branch's files")
}

func TestFind_ARunStateNamesItsPlanEvenOutsideTheDiff(t *testing.T) {
	repo := gitRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1", "2"))
	base := head(t, repo)
	st := runState("r", flowrun.Running, flowrun.Story{ID: "1", Row: flowrun.Row{Status: "done"}}, flowrun.Story{ID: "2", Row: flowrun.Row{Status: "developing"}})
	st.Engine, st.Phase = 41, "story 2"
	writeRun(t, flowStateDir(t, repo), st)

	got, err := Find(repo, base, t.TempDir())
	require.NoError(t, err)
	require.Len(t, got, 1)
	s := got[0]
	assert.Equal(t, planP, s.Plan)
	assert.Equal(t, StageRun, s.Stage)
	assert.Equal(t, flowrun.Running, s.Status)
	assert.Equal(t, "r", s.Run)
	assert.Equal(t, int64(41), s.Engine)
	assert.Equal(t, 1, s.Done)
	assert.Equal(t, 2, s.Total)
	assert.Equal(t, "story 2 developing", s.Phase)
}

// The run's phase names its story's step, as a supervisor's **Phase** line
// does, so the fleet chip says the doc pass runs; a story that is done, or
// a phase that names no story, stays as the engine wrote it.
func TestFind_TheRunsPhaseNamesItsStorysStep(t *testing.T) {
	for _, tc := range []struct {
		name, phase, status, want string
	}{
		{"documenting", "story 2", "documenting", "story 2 documenting"},
		{"reviewing", "story 2", "reviewing", "story 2 reviewing"},
		{"a story done", "story 2", "done", "story 2"},
		{"a story not begun", "story 2", "", "story 2"},
		{"no story", "final", "documenting", "final"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := gitRepo(t)
			commitFile(t, repo, specP, "# P design\n")
			commitFile(t, repo, planP, joined(specP, "", "1", "2"))
			base := head(t, repo)
			st := runState("r", flowrun.Running, flowrun.Story{ID: "1", Row: flowrun.Row{Status: "documenting"}}, flowrun.Story{ID: "2", Row: flowrun.Row{Status: tc.status}})
			st.Phase = tc.phase
			writeRun(t, flowStateDir(t, repo), st)

			got, err := Find(repo, base, t.TempDir())
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, tc.want, got[0].Phase)
		})
	}
}

// stageStates is a summary's flow's stage states, by name, from Detail.
func stageStates(t *testing.T, repo, base, records, plan string) map[string]Stage {
	t.Helper()
	d, err := Detail(repo, base, records, plan)
	require.NoError(t, err)
	out := map[string]Stage{}
	for _, s := range d.Stages {
		out[s.Name] = s
	}
	return out
}

func TestFind_TheStages(t *testing.T) {
	stem := strings.TrimSuffix(filepath.Base(planP), ".md")
	t.Run("design in progress", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		writeFile(t, repo, specP, "# P design\n")
		writeFile(t, repo, planP, skeleton(specP, "1"))
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, StatusDesigning, got[0].Status)
		st := stageStates(t, repo, base, records, planP)
		assert.Equal(t, StateNow, st[StageDesign].State)
		assert.Equal(t, DocSpec, st[StageDesign].Doc)
		assert.Equal(t, StateDone, st[StageSpec].State)
		assert.Equal(t, DocSkeleton, st[StageSpec].Doc)
	})
	t.Run("drafting", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, skeleton(specP, "1", "2"))
		writeFile(t, repo, ".flow/drafts/"+stem+"/S1.md", "## Story 1\n")
		writeFile(t, repo, ".flow/drafts/"+stem+"/STATE.md", "# State\n\n**Phase:** drafting batch 2\n")
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		require.Len(t, got, 1)
		s := got[0]
		assert.Equal(t, StageDraft, s.Stage)
		assert.Equal(t, StatusDrafting, s.Status)
		assert.Equal(t, 1, s.Drafted)
		assert.Equal(t, 2, s.Total)
		assert.Equal(t, "drafting batch 2", s.Phase)
		st := stageStates(t, repo, base, records, planP)
		assert.Equal(t, StateDone, st[StageDesign].State)
		assert.Equal(t, Stage{Name: StageDraft, State: StateNow, Detail: "1 of 2 drafted · drafting batch 2", Doc: DocDraftsState}, st[StageDraft])
	})
	t.Run("drafted by the draft engine", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, joined(specP, "/flow:draft session s1, … : $12.05 logged, $12.16 with estimated thinking; 500 plan lines.", "1"))
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, StatusDrafted, got[0].Status)
		st := stageStates(t, repo, base, records, planP)
		assert.Equal(t, Stage{Name: StageDraft, State: StateDone, Detail: "by the draft engine", Doc: DocPlan}, st[StageDraft])
	})
	t.Run("written by hand", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, strings.Replace(joined(specP, "", "1"), joinMarker+"\n", "", 1))
		st := stageStates(t, repo, base, records, planP)
		assert.Equal(t, Stage{Name: StageDraft, State: StateDone, Detail: "written by hand", Doc: DocPlan}, st[StageDraft])
		assert.Equal(t, DocPlan, st[StageSpec].Doc, "a plan with no marker has no skeleton apart from it")
	})
	t.Run("run parked", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, joined(specP, "", "1"))
		st := runState("r", flowrun.Parked, flowrun.Story{ID: "1"})
		st.Question = &flowrun.Question{Key: "blocked:r-s1-dev1", Kind: flowrun.KindBlocked, Story: "1", Text: "BLOCKED"}
		writeRun(t, flowStateDir(t, repo), st)
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, flowrun.Parked, got[0].Status)
		assert.Equal(t, flowrun.KindBlocked, got[0].Asks)
		assert.Equal(t, StateNow, stageStates(t, repo, base, records, planP)[StageRun].State)
	})
	t.Run("run done", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, joined(specP, "", "1"))
		writeRun(t, flowStateDir(t, repo), runState("r", flowrun.Done, flowrun.Story{ID: "1", Row: flowrun.Row{Status: "done"}}))
		assert.Equal(t, Stage{Name: StageRun, State: StateDone, Detail: flowrun.Done}, stageStates(t, repo, base, records, planP)[StageRun])
	})
	t.Run("supervised, then recorded", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, joined(specP, "", "1", "2"))
		writeFile(t, flowStateDir(t, repo), "agent-reports/supervisor-"+stem+".md", "# Supervisor\n\n**Phase:** story 2 reviewing\n")
		got, err := Find(repo, base, records)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, StageRun, got[0].Stage)
		assert.Equal(t, StatusSupervised, got[0].Status)
		assert.Equal(t, "story 2 reviewing", got[0].Phase)

		key, err := RepoKey(repo)
		require.NoError(t, err)
		writeFile(t, records, key+"/2026-11-10-p.md", "# Run: p\n")
		got, err = Find(repo, base, records)
		require.NoError(t, err)
		assert.Equal(t, StageRecord, got[0].Stage)
		assert.Equal(t, flowrun.Done, got[0].Status)
		st := stageStates(t, repo, base, records, planP)
		assert.Equal(t, StateDone, st[StageRun].State)
		assert.Equal(t, Stage{Name: StageRecord, State: StateDone, Detail: "2026-11-10-p.md", Doc: DocRecord}, st[StageRecord])
	})
	t.Run("a missing spec", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, planP, skeleton(specP, "1"))
		st := stageStates(t, repo, base, records, planP)
		assert.Equal(t, StateUnreadable, st[StageSpec].State)
		assert.Contains(t, st[StageSpec].Detail, "does not exist")
		assert.Equal(t, StateNow, st[StageDesign].State, "the design isn't done while its spec isn't committed")
	})
}

func TestFind_AnUnreadableRunStateSaysWhy(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	state := flowStateDir(t, repo)
	writeFile(t, state, "runs/r.json", `{"schema": 2, "plan": "`+planP+`"}`)
	writeFile(t, state, "runs/torn.json", `{`)
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 2)
	byPlan := map[string]Summary{}
	for _, s := range got {
		byPlan[s.Plan] = s
	}
	assert.Contains(t, byPlan[planP].Unreadable, "schema 2")
	assert.Equal(t, StageRun, byPlan[planP].Stage)
	torn := byPlan[filepath.Join(".git", "flow", "runs", "torn.json")]
	assert.NotEmpty(t, torn.Unreadable, "a run state that names no plan is listed, never dropped")
}

func TestFind_TwoRunsOfOnePlanShowTheNewest(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	old := runState("r1", flowrun.Stopped, flowrun.Story{ID: "1"})
	old.Start = "2026-11-01T10:00:00Z"
	writeRun(t, flowStateDir(t, repo), old)
	writeRun(t, flowStateDir(t, repo), runState("r2", flowrun.Running, flowrun.Story{ID: "1"}))
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "r2", got[0].Run)
	d, err := Detail(repo, base, records, planP)
	require.NoError(t, err)
	assert.Equal(t, []OtherRun{{ID: "r1", Status: flowrun.Stopped, Start: "2026-11-01T10:00:00Z"}}, d.Others)
}

func TestFind_LeavesTheWorktreeAsItWas(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	stem := strings.TrimSuffix(filepath.Base(planP), ".md")
	writeFile(t, repo, ".flow/drafts/"+stem+"/STATE.md", "**Phase:** x\n")
	writeRun(t, flowStateDir(t, repo), runState("r", flowrun.Running, flowrun.Story{ID: "1"}))
	saveRec(t, flowStateDir(t, repo), "p", flowpipe.StateDrafting, nil)
	require.NoError(t, os.WriteFile(filepath.Join(flowpipe.Dir(flowStateDir(t, repo)), "bad.json"), []byte("{"), 0o600))
	snapshot := func() (string, map[string]time.Time) {
		files := map[string]time.Time{}
		require.NoError(t, filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if info, err := d.Info(); err == nil {
				files[p] = info.ModTime()
			}
			return nil
		}))
		return git(t, repo, "--no-optional-locks", "status", "--porcelain", "--ignored"), files
	}
	status, files := snapshot()
	_, err := Find(repo, base, records)
	require.NoError(t, err)
	_, err = Detail(repo, base, records, planP)
	require.NoError(t, err)
	status2, files2 := snapshot()
	assert.Equal(t, status, status2)
	assert.Equal(t, files, files2)
}

func TestFind_APartOfAnEpicAndASpecThatSplitsAreLabelled(t *testing.T) {
	repo, base, records := branchRepo(t)
	writeFile(t, repo, specP, "# P design\n\n## Delivery\n\n1. **Part 1: a.** A.\n2. **Part 2: b.** B.\n3. **Part 3: c.** C.\n\n### Part 2 settlements (2026-11-14)\n\n1. **Part 9: no.** No.\n")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "epic, 3 parts", got[0].Part, "a spec in design that splits")

	writeFile(t, repo, planP, strings.Replace(skeleton(specP, "1"), "**Spec:**", "**Part:** 2 of 3\n**Spec:**", 1))
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "part 2 of 3", got[0].Part)
}

func TestFind_APlanOfNoEpicHasNoPartLabel(t *testing.T) {
	repo, base, records := branchRepo(t)
	writeFile(t, repo, specP, "# P design\n")
	writeFile(t, repo, planP, skeleton(specP, "1"))
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Empty(t, got[0].Part)
}

// A parked run's open question rides its summary, whole: the daemon turns it
// into the owner's card, and a run that isn't parked has none.
func TestFind_AParkedRunsQuestionRidesItsSummary(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	question := &flowrun.Question{
		Key: "needs-context:r-s1-dev1", Kind: flowrun.KindNeedsContext, Story: "1", Text: "Which port?",
		Ask: "Which port does the daemon bind?", Reading: "the spec names none", Recommend: "4300",
		Paths: []string{"internal/web/web.go"}, At: "abc123",
	}
	st := runState("r", flowrun.Parked, flowrun.Story{ID: "1"})
	st.Question = question
	writeRun(t, flowStateDir(t, repo), st)

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.NotNil(t, got[0].OpenQuestion)
	assert.Equal(t, *question, *got[0].OpenQuestion)

	st.Status = flowrun.Running // a state that still holds a question, as a run that took its answer may for a moment
	writeRun(t, flowStateDir(t, repo), st)
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Nil(t, got[0].OpenQuestion, "only a parked run's question is the owner's")
}

// A run's summary says when its state file was last written, as the daemon's
// automatic resume reads it: the state's mtime, not the newest of the flow's
// files, and none for a flow with no run.
func TestFind_ARunsSummaryCarriesWhenItsStateWasWritten(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, got[0].RunWritten.IsZero(), "a flow with no run has no state to date")

	writeRun(t, flowStateDir(t, repo), runState("r", flowrun.Running, flowrun.Story{ID: "1"}))
	written := time.Now().Add(-30 * time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(flowStateDir(t, repo), "runs", "r.json"), written, written))

	got, err = Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, written.Equal(got[0].RunWritten), "the state file's mtime: %s", got[0].RunWritten)
	assert.True(t, got[0].Updated.After(got[0].RunWritten), "the plan was written later, and Updated is the newest of the flow's files")
}

// A plan whose newest engine is a draft is a flow of kind draft: the summary's
// run, engine job, status, phase and written time are the draft's, and "n of m
// drafted" counts the rows that say a drafter ended, not S<id>.md files (this
// repo has no drafts directory at all).
func TestFind_ADraftStateIsTheFlowsEngineWhileItDrafts(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, skeleton(specP, "1", "2"))
	st := draftState("p-draft", flowrun.Running, true, false)
	st.Engine, st.Phase = 51, "drafting 2 of 2"
	state := flowStateDir(t, repo)
	writeDraft(t, state, st)
	written := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(state, "drafts", "p-draft.json"), written, written))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	s := got[0]
	assert.Equal(t, KindDraft, s.Kind)
	assert.Equal(t, "p-draft", s.Run)
	assert.Equal(t, int64(51), s.Engine)
	assert.Equal(t, flowrun.Running, s.Status)
	assert.Equal(t, "drafting 2 of 2", s.Phase)
	assert.Equal(t, 1, s.Drafted)
	assert.Equal(t, 2, s.Total)
	assert.Zero(t, s.Done)
	assert.Empty(t, s.Asks)
	assert.Equal(t, StageDraft, s.Stage)
	assert.True(t, written.Equal(s.RunWritten), "the draft state file's mtime: %s", s.RunWritten)
}

// Of a run state and a draft state of one plan the one that started later is
// the flow's engine, whichever kind it is: one engine runs per worktree, so
// the other has ended.
func TestFind_OfARunAndADraftTheOneThatStartedLaterIsShown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		runStart string
		kind     string
		run      string
		engine   int64
	}{
		{"the run started later", "2026-11-09T12:00:00Z", KindRun, "r", 7},
		{"the draft started later", "2026-11-09T08:00:00Z", KindDraft, "p-draft", 5},
		{"both started together: the run, since one engine runs per worktree and the other has ended", "2026-11-09T10:00:00Z", KindRun, "r", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, base, records := branchRepo(t)
			commitFile(t, repo, specP, "# P design\n")
			commitFile(t, repo, planP, joined(specP, "", "1"))
			run := runState("r", flowrun.Running, flowrun.Story{ID: "1"})
			run.Start, run.Engine = tc.runStart, 7
			draft := draftState("p-draft", flowrun.Running, false)
			draft.Engine = 5
			writeRun(t, flowStateDir(t, repo), run)
			writeDraft(t, flowStateDir(t, repo), draft)

			got, err := Find(repo, base, records)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, tc.kind, got[0].Kind)
			assert.Equal(t, tc.run, got[0].Run)
			assert.Equal(t, tc.engine, got[0].Engine)
		})
	}
}

// A parked draft's question rides its summary as a parked run's does, and only
// while the draft is parked.
func TestFind_AParkedDraftsQuestionRidesItsSummary(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, skeleton(specP, "1"))
	question := &flowrun.Question{
		Key: "settle:1", Kind: flowcore.KindSettle, Text: "The contract names no port.",
		Ask: "Which port does the daemon bind?", Paths: []string{"findings/skeleton.md"}, At: "abc123",
	}
	st := draftState("p-draft", flowrun.Parked, false)
	st.Question = question
	writeDraft(t, flowStateDir(t, repo), st)

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, flowcore.KindSettle, got[0].Asks)
	require.NotNil(t, got[0].OpenQuestion)
	assert.Equal(t, question.Key, got[0].OpenQuestion.Key)
	assert.Equal(t, question.Ask, got[0].OpenQuestion.Ask)
	assert.Equal(t, question.Paths, got[0].OpenQuestion.Paths)

	st.Status = flowrun.Running // a state that still holds a question, as a draft that took its answer may for a moment
	writeDraft(t, flowStateDir(t, repo), st)
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Nil(t, got[0].OpenQuestion, "only a parked draft's question is the owner's")
	assert.Empty(t, got[0].Asks)
}

// A draft state that can't be decoded says why, shows no engine, and a draft
// state that names no plan is listed alone: neither is dropped.
func TestFind_AnUnreadableDraftStateSaysWhy(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	state := flowStateDir(t, repo)
	writeFile(t, state, "drafts/bad.json", `{"plan": "`+planP+`", "stories": 5}`)
	writeFile(t, state, "drafts/torn.json", `{`)
	writeFile(t, state, "drafts/noplan.json", `{"id": "x"}`)
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 3)
	byPlan := map[string]Summary{}
	for _, s := range got {
		byPlan[s.Plan] = s
	}
	bad := byPlan[planP]
	assert.NotEmpty(t, bad.Unreadable)
	assert.Contains(t, bad.Unreadable, "bad.json")
	assert.Empty(t, bad.Kind, "an engine whose state can't be read is no engine to act for")
	assert.Empty(t, bad.Run)
	for _, name := range []string{"torn.json", "noplan.json"} {
		torn := byPlan[filepath.Join(".git", "flow", "drafts", name)]
		assert.NotEmpty(t, torn.Unreadable, name+" is listed, never dropped")
	}
}

// The draft stage of a draft engine counts the rows and names the phase, opens
// the draft's state, and is done with its status once the draft ended other
// than done; a running draft stays now.
func TestFind_TheDraftStageOfADraftEngine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  string
		phase   string
		drafted []bool
		want    Stage
	}{
		{"drafting", flowrun.Running, "drafting 2 of 2", []bool{true, false},
			Stage{Name: StageDraft, State: StateNow, Detail: "1 of 2 drafted · drafting 2 of 2", Doc: DocDraftsState}},
		{"stopped", flowrun.Stopped, "checking", []bool{true, true},
			Stage{Name: StageDraft, State: StateDone, Detail: "2 of 2 drafted · checking · stopped", Doc: DocDraftsState}},
		{"cancelled", flowrun.Cancelled, "checking", []bool{true, true},
			Stage{Name: StageDraft, State: StateDone, Detail: "2 of 2 drafted · checking · cancelled", Doc: DocDraftsState}},
		{"done", flowrun.Done, "committed", []bool{true, true},
			Stage{Name: StageDraft, State: StateDone, Detail: "2 of 2 drafted · committed", Doc: DocDraftsState}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, base, records := branchRepo(t)
			commitFile(t, repo, specP, "# P design\n")
			commitFile(t, repo, planP, skeleton(specP, "1", "2"))
			st := draftState("p-draft", tc.status, tc.drafted...)
			st.Phase = tc.phase
			writeDraft(t, flowStateDir(t, repo), st)
			stages := stageStates(t, repo, base, records, planP)
			assert.Equal(t, tc.want, stages[StageDraft])
			assert.Equal(t, StateTodo, stages[StageRun].State, "a draft is no run")
		})
	}
}

// A Design stage line the commit stamped does not make the draft stage done
// while the shown draft engine runs or is parked (a refused commit parks it
// after the stamp), and does once the engine ended done; a draft that ended
// otherwise shows its status, not `by the draft engine`.
func TestFind_AStampedDesignLineIsDoneOnlyForADraftThatFinished(t *testing.T) {
	const stage = "draft run p-draft, a to b UTC: $12.05 logged, $12.16 with estimated thinking; 500 plan lines."
	done := Stage{Name: StageDraft, State: StateDone, Detail: "by the draft engine", Doc: DocPlan}
	for _, tc := range []struct {
		name   string
		status string
		want   Stage
	}{
		{"running", flowrun.Running, Stage{Name: StageDraft, State: StateNow, Detail: "1 of 1 drafted · committed", Doc: DocDraftsState}},
		{"parked", flowrun.Parked, Stage{Name: StageDraft, State: StateNow, Detail: "1 of 1 drafted · committed", Doc: DocDraftsState}},
		{"an unknown status", "", Stage{Name: StageDraft, State: StateNow, Detail: "1 of 1 drafted · committed", Doc: DocDraftsState}},
		{"stopped", flowrun.Stopped, Stage{Name: StageDraft, State: StateDone, Detail: "1 of 1 drafted · committed · stopped", Doc: DocDraftsState}},
		{"cancelled", flowrun.Cancelled, Stage{Name: StageDraft, State: StateDone, Detail: "1 of 1 drafted · committed · cancelled", Doc: DocDraftsState}},
		{"done", flowrun.Done, done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, base, records := branchRepo(t)
			commitFile(t, repo, specP, "# P design\n")
			commitFile(t, repo, planP, joined(specP, stage, "1"))
			st := draftState("p-draft", tc.status, true)
			st.Phase = "committed"
			writeDraft(t, flowStateDir(t, repo), st)
			assert.Equal(t, tc.want, stageStates(t, repo, base, records, planP)[StageDraft])
		})
	}
	t.Run("a run is shown", func(t *testing.T) {
		repo, base, records := branchRepo(t)
		commitFile(t, repo, specP, "# P design\n")
		commitFile(t, repo, planP, joined(specP, stage, "1"))
		draft := draftState("p-draft", flowrun.Done, true)
		draft.Start = "2026-11-09T08:00:00Z"
		writeDraft(t, flowStateDir(t, repo), draft)
		writeRun(t, flowStateDir(t, repo), runState("r", flowrun.Running, flowrun.Story{ID: "1"}))
		assert.Equal(t, done, stageStates(t, repo, base, records, planP)[StageDraft])
	})
}

// A draft that started after an ended run is the flow's engine: the run stage
// is to come again, and the status is the draft's, not the old run's.
func TestFind_ADraftAfterARunLeavesTheRunStageToCome(t *testing.T) {
	repo, base, records := branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, skeleton(specP, "1"))
	run := runState("r", flowrun.Done, flowrun.Story{ID: "1"})
	run.Start = "2026-11-09T08:00:00Z"
	writeRun(t, flowStateDir(t, repo), run)
	writeDraft(t, flowStateDir(t, repo), draftState("p-draft", flowrun.Running, false))

	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, flowrun.Running, got[0].Status)
	assert.Equal(t, StageDraft, got[0].Stage)
	assert.Equal(t, StateTodo, stageStates(t, repo, base, records, planP)[StageRun].State)
}
