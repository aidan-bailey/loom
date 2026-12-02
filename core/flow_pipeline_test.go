package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// submitFixture is a model holding a started Claude session "owner" on launch
// L1 whose flows may be looked at (flowLookable), with the state dir and the
// clock swapped to a temp dir (returned) and 2026-11-30T10:00:00Z.
func submitFixture(t *testing.T) (*Model, *session.Instance, string) {
	t.Helper()
	withMod(t)
	state := t.TempDir()
	swap(t, &submitStateDir, func(string) (string, error) { return state, nil })
	swap(t, &submitNextID, flowpipe.NextID)
	swap(t, &flowNow, func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) })
	m := NewForTest(Options{})
	inst := modInst(t, m, "owner")
	_, _, ok := flowLookable(inst)
	require.True(t, ok, "fixture: the session's flows can be looked at")
	return m, inst, state
}

// saveRec saves a record id in state, in the given state.
func saveRec(t *testing.T, state, id, st string) {
	t.Helper()
	require.NoError(t, flowpipe.Save(flowpipe.Path(state, id), &flowpipe.Record{
		Schema: flowpipe.Schema, ID: id, State: st, Plan: "docs/plan.md", Submitted: "2026-11-01T00:00:00Z"}))
}

// submitOnce submits s, runs the jobs and returns the one Reply.
func submitOnce(t *testing.T, m *Model, s FlowSubmit) Reply {
	t.Helper()
	m.SubmitFlow(s, 9)
	rs := submitReplies(t, m)
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(9), rs[0].Req)
	return rs[0]
}

// fileCount is the number of files in state's pipelines dir.
func fileCount(t *testing.T, state string) int {
	t.Helper()
	fs, err := flowpipe.List(state)
	require.NoError(t, err)
	return len(fs)
}

// goodSubmit is a submit from inst's launch L1 that passes every early check.
func goodSubmit(t *testing.T, inst *session.Instance) FlowSubmit {
	t.Helper()
	tree := inst.GetWorktreePath()
	require.True(t, filepath.IsAbs(tree))
	return FlowSubmit{
		Launch: "L1", Worktree: tree, Plan: "docs/plan.md", Spec: "docs/spec.md",
		Part: "3 of 3", Budget: "draft $15; run $43 (estimate 2026-11-30)",
		Stories:  []flowpipe.Entry{{ID: "1", Title: "One", Tier: "deep", Form: "brief"}, {ID: "2", Title: "Two", Tier: "intermediate-dev", Form: "mechanical"}},
		Estimate: "E",
	}
}

// submitReplies runs m's jobs to the end and returns the replies.
func submitReplies(t *testing.T, m *Model) []Reply {
	t.Helper()
	return replies(Out{Events: fbRunAll(t, m)})
}

// baselessInst is a held Claude session on launch launch whose worktree has no
// base commit.
func baselessInst(t *testing.T, m *Model, title, launch string) *session.Instance {
	t.Helper()
	repo := gitRepo(t)
	tree := filepath.Join(t.TempDir(), title)
	runGit(t, repo, "worktree", "add", "-q", "-b", "b-"+title, tree)
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: title, BranchName: "b-" + title},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	hold(m, inst)
	adoptLaunch(t, m, inst, launch, time.Now())
	return inst
}

func TestSubmitFlow_RefusesBeforeAnyJob(t *testing.T) {
	m, inst, _ := submitFixture(t)
	term := startedInst(t, "term", "claude")
	term.IsWorkspaceTerminal = true
	hold(m, term)
	adoptLaunch(t, m, term, "L2", time.Now())
	bare := baselessInst(t, m, "bare", "L3")
	m.Drain()

	with := func(f func(*FlowSubmit)) FlowSubmit {
		s := goodSubmit(t, inst)
		f(&s)
		return s
	}
	foreign := t.TempDir()
	type row struct {
		name   string
		submit FlowSubmit
		want   string
	}
	rows := []row{
		{"no launch", with(func(s *FlowSubmit) { s.Launch = "" }), "no launch: loom flow submit runs inside a session loom launched ($LOOM_LAUNCH)"},
		{"unknown launch", with(func(s *FlowSubmit) { s.Launch = "L9" }), "the launch is no served session's"},
		{"wrong worktree", with(func(s *FlowSubmit) { s.Worktree = foreign }), foreign + " is not owner's worktree"},
		{"relative worktree", with(func(s *FlowSubmit) { s.Worktree = "rel/tree" }), "rel/tree is not owner's worktree"},
		{"terminal", FlowSubmit{Launch: "L2", Worktree: term.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}, "term is not a session the board shows flows for: it is a workspace terminal"},
		{"no base commit", FlowSubmit{Launch: "L3", Worktree: bare.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}, "bare is not a session the board shows flows for: it has no worktree with a base commit"},
	}
	for _, p := range []string{"", "/abs.md", "docs/../plan.md", "../plan.md", "docs//plan.md"} {
		rows = append(rows,
			row{"plan " + p, with(func(s *FlowSubmit) { s.Plan = p }), sprintBad("plan", p)},
			row{"spec " + p, with(func(s *FlowSubmit) { s.Spec = p }), sprintBad("spec", p)})
	}
	for _, r := range rows {
		m.SubmitFlow(r.submit, 7)
		out := m.Drain()
		assert.Empty(t, out.Jobs, r.name+": no job is queued")
		rs := replies(out)
		require.Len(t, rs, 1, r.name)
		assert.ErrorIs(t, rs[0].Err, ErrRefused, r.name)
		assert.Equal(t, ReqID(7), rs[0].Req, r.name)
		assert.EqualError(t, rs[0].Err, r.want, r.name)
		assert.False(t, m.flowSubmitting, r.name)
	}

	m.SubmitFlow(goodSubmit(t, inst), 8)
	assert.Len(t, m.Drain().Jobs, 1, "the sparing side queues a job")
}

func sprintBad(which, p string) string {
	return "the " + which + " path \"" + p + "\" is not a clean path inside the worktree"
}

func TestSubmitFlow_ASymlinkedSpellingOfTheWorktreeIsTheSessions(t *testing.T) {
	m, inst, _ := submitFixture(t)
	link := filepath.Join(t.TempDir(), "ln")
	require.NoError(t, os.Symlink(inst.GetWorktreePath(), link))
	s := goodSubmit(t, inst)
	s.Worktree = link
	m.SubmitFlow(s, 7)
	out := m.Drain()
	assert.Len(t, out.Jobs, 1)
	assert.Empty(t, replies(out))
}

func TestSubmitFlow_ASecondSubmitIsRefusedWhileOneIsInFlight(t *testing.T) {
	m, inst, _ := submitFixture(t)
	other := startedInst(t, "other", "claude")
	hold(m, other)
	adoptLaunch(t, m, other, "L2", time.Now())
	m.Drain()
	second := FlowSubmit{Launch: "L2", Worktree: other.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}
	const inFlight = "a submit is in flight; try again when it has ended"

	m.SubmitFlow(goodSubmit(t, inst), 1)
	m.SubmitFlow(goodSubmit(t, inst), 2)
	m.SubmitFlow(second, 3)
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "only the first queues")
	rs := replies(out)
	require.Len(t, rs, 2)
	for i, r := range rs {
		assert.ErrorIs(t, r.Err, ErrRefused)
		assert.EqualError(t, r.Err, inFlight)
		assert.Equal(t, ReqID(i+2), r.Req)
	}

	for _, j := range out.Jobs {
		m.Deliver(j())
	}
	m.Drain()
	m.SubmitFlow(second, 4)
	assert.Len(t, m.Drain().Jobs, 1, "the hold is released once the first was delivered")
}

func TestSubmitFlow_WritesTheRecordAndNamesTheSession(t *testing.T) {
	m, inst, state := submitFixture(t)
	inst.SetAccount("work")
	s := goodSubmit(t, inst)
	r := submitOnce(t, m, s)
	require.NoError(t, r.Err)
	assert.Equal(t, m.idOf(inst), r.ID)

	rec, err := flowpipe.Load(flowpipe.Path(state, "plan"))
	require.NoError(t, err)
	assert.Equal(t, &flowpipe.Record{
		Schema: flowpipe.Schema, ID: "plan", State: flowpipe.StateSubmitted,
		Plan: "docs/plan.md", Spec: "docs/spec.md", Part: "3 of 3", Budget: s.Budget,
		Session: uint64(m.idOf(inst)), Title: "owner", Account: "work",
		Submitted: "2026-11-30T10:00:00Z", Stories: s.Stories, Estimate: "E",
	}, rec)
	assert.Equal(t, 1, fileCount(t, state))
	assert.False(t, m.flowSubmitting)
}

func TestSubmitFlow_ALiveRecordRefusesAndAnEndedOneDoesNot(t *testing.T) {
	for _, st := range []string{flowpipe.StateSubmitted, flowpipe.StateDrafting, flowpipe.StateDrafted, flowpipe.StateRunning} {
		m, inst, state := submitFixture(t)
		saveRec(t, state, "plan", st)
		before, err := os.ReadFile(flowpipe.Path(state, "plan"))
		require.NoError(t, err)
		s := goodSubmit(t, inst)
		r := submitOnce(t, m, s)
		assert.ErrorIs(t, r.Err, ErrRefused, st)
		assert.EqualError(t, r.Err, s.Worktree+" has a live pipeline, plan ("+st+")")
		after, err := os.ReadFile(flowpipe.Path(state, "plan"))
		require.NoError(t, err)
		assert.Equal(t, before, after, st)
		assert.Equal(t, 1, fileCount(t, state), st)
	}
	for _, st := range []string{flowpipe.StateEnded, flowpipe.StateCancelled} {
		m, inst, state := submitFixture(t)
		saveRec(t, state, "plan", st)
		before, err := os.ReadFile(flowpipe.Path(state, "plan"))
		require.NoError(t, err)
		r := submitOnce(t, m, goodSubmit(t, inst))
		require.NoError(t, r.Err, st)
		_, err = flowpipe.Load(flowpipe.Path(state, "plan-2"))
		assert.NoError(t, err, st)
		after, err := os.ReadFile(flowpipe.Path(state, "plan"))
		require.NoError(t, err)
		assert.Equal(t, before, after, st)
	}
}

func TestSubmitFlow_AnUnreadableOrNewerRecordRefuses(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, state string)
		want  string
		files int
	}{
		"unreadable": {func(t *testing.T, state string) {
			require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(flowpipe.Dir(state), "plan.json"), []byte("{"), 0o600))
		}, " has an unreadable pipeline record, plan.json: fix or remove it first", 1},
		"newer": {func(t *testing.T, state string) {
			require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
			require.NoError(t, os.WriteFile(flowpipe.Path(state, "plan"), []byte(`{"schema":2,"id":"plan","state":"weird","plan":"docs/plan.md"}`), 0o600))
		}, " has a live pipeline, plan (weird)", 1},
		"id not the file's": {func(t *testing.T, state string) {
			require.NoError(t, os.MkdirAll(flowpipe.Dir(state), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(flowpipe.Dir(state), "other.json"), []byte(`{"schema":1,"id":"plan","state":"ended"}`), 0o600))
		}, " has an unreadable pipeline record, other.json: fix or remove it first", 1},
	}
	for name, c := range cases {
		m, inst, state := submitFixture(t)
		c.setup(t, state)
		s := goodSubmit(t, inst)
		r := submitOnce(t, m, s)
		assert.ErrorIs(t, r.Err, ErrRefused, name)
		assert.EqualError(t, r.Err, s.Worktree+c.want, name)
		assert.Equal(t, c.files, fileCount(t, state), name)
	}
}

func TestSubmitFlow_AFreeIDSkipsTakenOnes(t *testing.T) {
	m, inst, state := submitFixture(t)
	saveRec(t, state, "plan", flowpipe.StateEnded)
	saveRec(t, state, "plan-2", flowpipe.StateCancelled)
	require.NoError(t, submitOnce(t, m, goodSubmit(t, inst)).Err)
	_, err := flowpipe.Load(flowpipe.Path(state, "plan-3"))
	assert.NoError(t, err)

	m, inst, state = submitFixture(t)
	require.NoError(t, os.MkdirAll(filepath.Join(state, "drafts"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(state, "drafts", "plan-draft.json"), []byte(`{"pipeline":"plan"}`), 0o600))
	require.NoError(t, submitOnce(t, m, goodSubmit(t, inst)).Err)
	_, err = flowpipe.Load(flowpipe.Path(state, "plan-2"))
	assert.NoError(t, err)
	assert.Equal(t, 1, fileCount(t, state))
}

func TestSubmitFlow_TheHoldIsReleasedWhateverTheJobDid(t *testing.T) {
	m, inst, state := submitFixture(t)
	saveRec(t, state, "plan", flowpipe.StateRunning)
	for range 2 {
		r := submitOnce(t, m, goodSubmit(t, inst))
		require.Error(t, r.Err)
		assert.Contains(t, r.Err.Error(), "has a live pipeline, plan (running)")
	}
	saveRec(t, state, "plan", flowpipe.StateEnded)
	require.NoError(t, submitOnce(t, m, goodSubmit(t, inst)).Err)
}

func TestSubmitFlow_AFailedSaveOrStateDirRefusesAndWritesNothing(t *testing.T) {
	m, inst, state := submitFixture(t)
	s := goodSubmit(t, inst)
	s.Estimate = strings.Repeat("x", flowpipe.MaxEstimate+1)
	r := submitOnce(t, m, s)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Zero(t, fileCount(t, state))
	assert.False(t, m.flowSubmitting)

	swap(t, &submitStateDir, func(string) (string, error) { return "", os.ErrPermission })
	s = goodSubmit(t, inst)
	r = submitOnce(t, m, s)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.EqualError(t, r.Err, s.Worktree+": "+os.ErrPermission.Error())
	assert.Zero(t, fileCount(t, state))
	assert.False(t, m.flowSubmitting)
}

func TestSubmitFlow_TheJobReadsNoModelState(t *testing.T) {
	m, inst, state := submitFixture(t)
	inst.SetAccount("work")
	m.SubmitFlow(goodSubmit(t, inst), 9)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	inst.SetAccount("other")
	m.Deliver(out.Jobs[0]())
	rec, err := flowpipe.Load(flowpipe.Path(state, "plan"))
	require.NoError(t, err)
	assert.Equal(t, "work", rec.Account)
}

func TestSubmitFlow_TwoWorktreesSharingAStateDirNeverInterleave(t *testing.T) {
	m, inst, state := submitFixture(t)
	other := startedInst(t, "other", "claude")
	hold(m, other)
	adoptLaunch(t, m, other, "L2", time.Now())
	m.Drain()
	second := FlowSubmit{Launch: "L2", Worktree: other.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}

	m.SubmitFlow(goodSubmit(t, inst), 1)
	m.SubmitFlow(second, 2)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.EqualError(t, rs[0].Err, "a submit is in flight; try again when it has ended")
	m.Deliver(out.Jobs[0]())
	m.Drain()

	m.SubmitFlow(second, 3)
	rs = replies(Out{Events: fbRunAll(t, m)})
	require.Len(t, rs, 1)
	assert.EqualError(t, rs[0].Err, second.Worktree+" has a live pipeline, plan (submitted)")
	fs, err := flowpipe.List(state)
	require.NoError(t, err)
	require.Len(t, fs, 1)
	assert.Equal(t, "plan.json", filepath.Base(fs[0].Path))
	assert.Equal(t, uint64(m.idOf(inst)), fs[0].Rec.Session)
}

func TestSubmitFlow_ARecordMadeMeanwhileIsNeverReplaced(t *testing.T) {
	m, inst, state := submitFixture(t)
	swap(t, &submitNextID, func(string, string) (string, error) { return "plan", nil })
	saveRec(t, state, "plan", flowpipe.StateEnded)
	before, err := os.ReadFile(flowpipe.Path(state, "plan"))
	require.NoError(t, err)
	s := goodSubmit(t, inst)
	r := submitOnce(t, m, s)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.EqualError(t, r.Err, s.Worktree+": the pipeline record plan was made meanwhile; try again")
	after, err := os.ReadFile(flowpipe.Path(state, "plan"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.False(t, m.flowSubmitting)
}

// submitEndedFixture is a submit whose jobs ran, with flow looks on and
// answering nothing, so a look queued after it shows.
func submitEndedFixture(t *testing.T) (*Model, *session.Instance, string, []any) {
	t.Helper()
	m, inst, state := submitFixture(t)
	swap(t, &flowLooksOn, true)
	swap(t, &findFlows, func(string, string, string) ([]flowview.Summary, error) { return nil, nil })
	m.SubmitFlow(goodSubmit(t, inst), 9)
	out := m.Drain()
	require.Len(t, out.Jobs, 1)
	var results []any
	for _, j := range out.Jobs {
		results = append(results, j())
	}
	return m, inst, state, results
}

const submitEndedErr = "owner ended while its submit ran; the record plan.json was written and no gate will show for it: remove it by hand"

func TestSubmitFlow_ASessionThatEndedDuringTheJobGetsTheRefusalAndKeepsTheRecord(t *testing.T) {
	m, inst, state, results := submitEndedFixture(t)
	id := m.idOf(inst)
	m.removeEverywhere(inst)
	for _, r := range results {
		m.Deliver(r)
	}
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.EqualError(t, rs[0].Err, submitEndedErr)
	rec, err := flowpipe.Load(flowpipe.Path(state, "plan"))
	require.NoError(t, err)
	assert.Equal(t, flowpipe.StateSubmitted, rec.State)
	assert.False(t, m.flowSubmitting)
	_, ok := m.flows[id]
	assert.False(t, ok, "no flowState was made for the ended session")
	assert.Empty(t, out.Jobs, "no flow look")

	// The delivery alone, given a success the recheck did not see: a session
	// no workspace holds still gets no flowState and no look.
	m.deliverFlowSubmit(flowSubmitResult{id: id, inst: inst, file: "plan.json"})
	_, ok = m.flows[id]
	assert.False(t, ok)
	assert.Empty(t, m.Drain().Jobs)
}

func TestSubmitFlow_ASessionBeingKilledGetsTheRefusalToo(t *testing.T) {
	m, inst, state, results := submitEndedFixture(t)
	require.NoError(t, inst.TransitionTo(session.Deleting))
	for _, r := range results {
		m.Deliver(r)
	}
	out := m.Drain()
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.EqualError(t, rs[0].Err, submitEndedErr)
	rec, err := flowpipe.Load(flowpipe.Path(state, "plan"))
	require.NoError(t, err)
	assert.Equal(t, flowpipe.StateSubmitted, rec.State)
	assert.False(t, m.flowSubmitting)
	assert.Empty(t, out.Jobs, "no flow look")
}

func TestSubmitFlow_AStuckStateDirRefusesAtTheDeadlineAndFreesTheHold(t *testing.T) {
	m, inst, state := submitFixture(t)
	swap(t, &submitStateTimeout, 50*time.Millisecond)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	good := submitStateDir
	swap(t, &submitStateDir, func(string) (string, error) { <-block; return "", nil })
	s := goodSubmit(t, inst)
	r := submitOnce(t, m, s)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.EqualError(t, r.Err, s.Worktree+": the state dir was not resolved within 50ms")
	assert.False(t, m.flowSubmitting)

	swap(t, &submitStateDir, good)
	require.NoError(t, submitOnce(t, m, goodSubmit(t, inst)).Err)
	_, err := flowpipe.Load(flowpipe.Path(state, "plan"))
	assert.NoError(t, err)
}

// pipeFix is an act fixture (a hooked session on L1 with flow files) whose
// look also reads a git dir, swapped for a temp dir, and whose state dir
// holds the record p.
type pipeFix struct {
	*actFixture
	state    string
	gitDir   string
	gitCalls int
	gitErr   error
}

// pipeFixture builds a pipeFix with the record p saved: state drafting, its
// launch LaunchOf(session, "p"), the session's id as its Session. The
// fixture has already looked once, at summaries with no pipeline.
func pipeFixture(t *testing.T) *pipeFix { return pipeFixtureOf(t, true, true) }

// pipeFixtureOf is pipeFixture over an act fixture that is hooked (has a
// launch id) and has flow files (withRoot), or not.
func pipeFixtureOf(t *testing.T, hooked, withRoot bool) *pipeFix {
	t.Helper()
	f := &pipeFix{actFixture: newActFixture(t, hooked, withRoot), state: t.TempDir(), gitDir: t.TempDir()}
	swap(t, &lookGitDir, func(string) (string, error) {
		f.gitCalls++
		if f.gitErr != nil {
			return "", f.gitErr
		}
		return f.gitDir, nil
	})
	f.save(t, &flowpipe.Record{
		Schema: flowpipe.Schema, ID: "p", State: flowpipe.StateDrafting,
		Plan: "docs/p.md", Spec: "docs/s.md", Budget: "draft $15; run $43 (estimate 2026-11-30)",
		Session: uint64(f.id), Title: "owner", Launch: flowpipe.LaunchOf(uint64(f.id), "p"),
		Submitted: "2026-11-25T11:00:00Z",
	})
	return f
}

// path is the file of record id (p by default).
func (f *pipeFix) path(id ...string) string {
	if len(id) == 0 {
		id = []string{"p"}
	}
	return flowpipe.Path(f.state, id[0])
}

// save writes r to its file.
func (f *pipeFix) save(t *testing.T, r *flowpipe.Record) {
	t.Helper()
	require.NoError(t, flowpipe.Save(f.path(r.ID), r))
}

// load reads record id (p by default) from disk.
func (f *pipeFix) load(t *testing.T, id ...string) *flowpipe.Record {
	t.Helper()
	r, err := flowpipe.Load(f.path(id...))
	require.NoError(t, err)
	return r
}

// pipeSummary is the summary of plan docs/p.md that rec's pipeline shows: rec
// as Pipeline, its file, the two engine states as given, and Kind and Run
// from whichever of them is set (the run's first).
func (f *pipeFix) pipeSummary(rec *flowpipe.Record, draft, run *flowpipe.Seen) flowview.Summary {
	cp := *rec
	s := flowview.Summary{
		Plan: "docs/p.md", Pipeline: &cp, PipelinePath: f.path(rec.ID),
		PipelineDraft: draft, PipelineRun: run, EnginePipeline: rec.ID,
	}
	switch {
	case run != nil:
		s.Kind, s.Run = flowview.KindRun, run.ID
	case draft != nil:
		s.Kind, s.Run = flowview.KindDraft, draft.ID
	}
	return s
}

// look runs a look at the fixture's summaries to the end.
func (f *pipeFix) look(t *testing.T) {
	t.Helper()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
}

func TestFlowGitDir_IsTheWorktreesAbsoluteGitDir(t *testing.T) {
	f := newActFixture(t, true, true)
	tree := f.inst.GetWorktreePath()
	got, err := flowGitDir(tree)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(got))
	main, merr := flowGitDir(f.inst.Path)
	require.NoError(t, merr)
	if st, serr := os.Stat(filepath.Join(tree, ".git")); serr == nil && st.IsDir() {
		real, _ := filepath.EvalSymlinks(filepath.Join(tree, ".git"))
		gotReal, _ := filepath.EvalSymlinks(got)
		assert.Equal(t, real, gotReal)
	} else {
		assert.Contains(t, filepath.ToSlash(got), "/.git/worktrees/", "a linked worktree's git dir is under the main one's")
	}
	assert.True(t, filepath.IsAbs(main), "the main tree's answer is absolute, never the relative .git")

	repo := gitRepo(t)
	runGit(t, repo, "config", "user.email", "t@t.com")
	runGit(t, repo, "config", "user.name", "T")
	runGit(t, repo, "commit", "--allow-empty", "-q", "-m", "init")
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-q", "-b", "lk", linked)
	got, err = flowGitDir(linked)
	require.NoError(t, err)
	wantRepo, _ := filepath.EvalSymlinks(filepath.Join(repo, ".git", "worktrees"))
	gotReal, _ := filepath.EvalSymlinks(filepath.Dir(got))
	assert.Equal(t, wantRepo, gotReal, "a linked worktree's git dir is <main>/.git/worktrees/<name>")

	got, err = flowGitDir(t.TempDir())
	assert.Error(t, err)
	assert.Empty(t, got)
}

func TestFlowLook_TakesTheGitDirOnlyForAWorktreeWithAPipeline(t *testing.T) {
	f := pipeFixture(t)
	_, known := f.m.flowGitDirOf(f.inst)
	assert.False(t, known, "before any look that read a pipeline")

	f.look(t) // the fixture's summaries carry no pipeline
	assert.Zero(t, f.gitCalls, "a look of a worktree with no pipeline makes no git call")
	_, known = f.m.flowGitDirOf(f.inst)
	assert.False(t, known)

	rec := f.load(t)
	with := f.pipeSummary(rec, &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}, nil)
	f.sums = []flowview.Summary{with}
	f.look(t)
	assert.Equal(t, 1, f.gitCalls)
	dir, known := f.m.flowGitDirOf(f.inst)
	assert.True(t, known)
	assert.Equal(t, f.gitDir, dir)

	// A look whose git call fails keeps its summaries and the last dir.
	f.gitErr = errors.New("git is wedged")
	other := with
	other.Title = "second look"
	f.sums = []flowview.Summary{other}
	f.look(t)
	assert.Equal(t, 2, f.gitCalls)
	assert.Equal(t, "second look", f.m.flows[f.id].sums[0].Title, "the look's summaries are kept")
	dir, known = f.m.flowGitDirOf(f.inst)
	assert.True(t, known)
	assert.Equal(t, f.gitDir, dir)

	// A look that read no dir (no pipeline) keeps it too.
	f.sums = []flowview.Summary{{Plan: "docs/q.md", Kind: flowview.KindRun, Run: "q"}}
	f.look(t)
	assert.Equal(t, 2, f.gitCalls)
	dir, known = f.m.flowGitDirOf(f.inst)
	assert.True(t, known)
	assert.Equal(t, f.gitDir, dir)
}

func TestPipelineEnv_IsTheRecordsNotTheSessions(t *testing.T) {
	f := pipeFixture(t)
	f.sums = []flowview.Summary{f.pipeSummary(f.load(t), &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}, nil)}
	f.look(t)

	rec := f.load(t)
	root := flowpipe.CopyDir(f.gitDir, "p")
	require.NoDirExists(t, root)
	env, err := f.m.pipelineEnv(f.inst, rec)
	require.NoError(t, err, "the copy is never stat-ed")
	assert.Equal(t, []string{"LOOM_FLOW_ROOT=" + root, "LOOM_LAUNCH=" + flowpipe.LaunchOf(uint64(f.id), "p")}, env)
	assert.NotContains(t, env, "LOOM_LAUNCH=L1")
	assert.NotContains(t, env, flow.EnvRoot+"="+f.root)

	withAccounts(t, f.m, "work")
	rec.Account = "work"
	acct, aerr := f.m.accountEnv("work")
	require.NoError(t, aerr)
	require.NotEmpty(t, acct)
	env, err = f.m.pipelineEnv(f.inst, rec)
	require.NoError(t, err)
	assert.Equal(t, append([]string{"LOOM_FLOW_ROOT=" + root, "LOOM_LAUNCH=" + rec.Launch}, acct...), env)
	assert.NotContains(t, env, flow.EnvRoot+"="+f.root)
}

func TestPipelineEnv_Refuses(t *testing.T) {
	f := pipeFixture(t)
	good := f.load(t)
	// Before the first look reads the git dir.
	env, err := f.m.pipelineEnv(f.inst, good)
	assert.Nil(t, env)
	assert.ErrorIs(t, err, errGitDirUnknown)

	f.sums = []flowview.Summary{f.pipeSummary(good, &flowpipe.Seen{ID: "p-draft", Status: flowcore.Running}, nil)}
	f.look(t)
	env, err = f.m.pipelineEnv(f.inst, good)
	require.NoError(t, err, "the sparing case")
	require.NotEmpty(t, env)

	with := func(edit func(*flowpipe.Record)) *flowpipe.Record {
		r := *good
		edit(&r)
		return &r
	}
	rows := []struct {
		name string
		rec  *flowpipe.Record
		want string
	}{
		{"no launch", with(func(r *flowpipe.Record) { r.Launch = "" }), "the pipeline has no launch yet"},
		{"ended", with(func(r *flowpipe.Record) { r.State = flowpipe.StateEnded }), "the pipeline has ended"},
		{"cancelled", with(func(r *flowpipe.Record) { r.State = flowpipe.StateCancelled }), "the pipeline has ended"},
		{"unplain id", with(func(r *flowpipe.Record) { r.ID = "../x" }), "the pipeline's id is not a plain name"},
		{"ghost account", with(func(r *flowpipe.Record) { r.Account = "ghost" }), "the pipeline's account: account \"ghost\" isn't registered"},
	}
	for _, r := range rows {
		env, err := f.m.pipelineEnv(f.inst, r.rec)
		assert.Nil(t, env, r.name)
		if assert.Error(t, err, r.name) {
			assert.Contains(t, err.Error(), r.want, r.name)
			assert.NotErrorIs(t, err, errGitDirUnknown, r.name)
		}
	}
}

// deliverJobs runs jobs and delivers their results, once; the jobs those
// deliveries queue stay with the model.
func deliverJobs(m *Model, jobs []Job) {
	for _, j := range jobs {
		m.Deliver(j())
	}
}

// failure is a change that appends s to a record's Failure.
func failure(s string) func(*flowpipe.Record) bool {
	return func(r *flowpipe.Record) bool { r.Failure += s; return true }
}

func TestSavePipeline_ChangesTheRecordFromAFreshLoad(t *testing.T) {
	f := pipeFixture(t)
	before := f.looks
	orig := *f.load(t)
	f.m.savePipeline(f.inst, f.path(), failure("x"))
	f.pump(t)
	got := f.load(t)
	assert.Equal(t, "x", got.Failure)
	got.Failure = ""
	assert.Equal(t, orig, *got, "every other field as saved")
	assert.Equal(t, before+1, f.looks, "one more look was asked for")

	// A hand edit between the job's taking and its running is kept.
	f.m.savePipeline(f.inst, f.path(), func(r *flowpipe.Record) bool { r.Failure = "y"; return true })
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1)
	hand := f.load(t)
	hand.Approved = "2026-11-25T11:30:00Z"
	f.save(t, hand)
	deliverJobs(f.m, out.Jobs)
	f.pump(t)
	got = f.load(t)
	assert.Equal(t, "y", got.Failure)
	assert.Equal(t, "2026-11-25T11:30:00Z", got.Approved, "the change was applied to the file as it was when the job ran")

	// A change that returns false writes nothing and asks for no look.
	hourAgo := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(f.path(), hourAgo, hourAgo))
	bytesBefore, err := os.ReadFile(f.path())
	require.NoError(t, err)
	before = f.looks
	f.m.savePipeline(f.inst, f.path(), func(r *flowpipe.Record) bool { r.Failure = "never"; return false })
	f.pump(t)
	bytesAfter, err := os.ReadFile(f.path())
	require.NoError(t, err)
	assert.Equal(t, bytesBefore, bytesAfter)
	st, err := os.Stat(f.path())
	require.NoError(t, err)
	assert.True(t, st.ModTime().Equal(hourAgo), "the file was not rewritten")
	assert.Equal(t, before, f.looks, "no look for an unchanged file")
}

func TestSavePipeline_OneWritePerPathInCallOrder(t *testing.T) {
	f := pipeFixture(t)
	f.save(t, &flowpipe.Record{Schema: flowpipe.Schema, ID: "q", State: flowpipe.StateDrafting, Plan: "docs/q.md", Submitted: "2026-11-25T11:00:00Z"})
	f.m.savePipeline(f.inst, f.path(), failure("a"))
	f.m.savePipeline(f.inst, f.path(), failure("b"))
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1, "the second call is held behind the first")

	deliverJobs(f.m, out.Jobs)
	out = f.m.Drain()
	require.NotEmpty(t, out.Jobs, "the second write and the look")
	deliverJobs(f.m, out.Jobs)
	f.pump(t)
	assert.Equal(t, "ab", f.load(t).Failure)
	assert.NotContains(t, f.m.pipeWrites, f.path(), "the path's entry is gone")

	// A second path starts its own job at once.
	f.m.savePipeline(f.inst, f.path(), failure("c"))
	f.m.savePipeline(f.inst, f.path("q"), failure("d"))
	out = f.m.Drain()
	assert.Len(t, out.Jobs, 2, "another path is not held by the first's")
	deliverJobs(f.m, out.Jobs)
	f.pump(t)
	assert.Equal(t, "abc", f.load(t).Failure)
	assert.Equal(t, "d", f.load(t, "q").Failure)
}

func TestSavePipeline_AFailedLoadOrSaveChangesNothingAndTheNextCallRuns(t *testing.T) {
	f := pipeFixture(t)
	missing := f.path("gone")
	torn := f.path("torn")
	require.NoError(t, os.WriteFile(torn, []byte("{"), 0o600))
	paths := []string{missing, torn, f.path()}
	over := func(r *flowpipe.Record) bool { r.Estimate = strings.Repeat("e", flowpipe.MaxEstimate+1); return true }
	for _, p := range paths {
		var old []byte
		if b, err := os.ReadFile(p); err == nil {
			old = b
		}
		before := f.looks
		f.m.savePipeline(f.inst, p, over)
		f.pump(t)
		if old == nil {
			assert.NoFileExists(t, p)
		} else {
			now, err := os.ReadFile(p)
			require.NoError(t, err)
			assert.Equal(t, old, now, p)
		}
		assert.Equal(t, before, f.looks, "a failed write asks for no look")
		// The path is released: a good call on it runs.
		ran := false
		f.m.savePipelineThen(f.inst, p, func(r *flowpipe.Record) bool { ran = true; return false }, nil)
		f.pump(t)
		assert.Equal(t, p == f.path(), ran, "the good call ran its change where there is a record to load: "+p)
		assert.NotContains(t, f.m.pipeWrites, p)
	}
	f.m.savePipeline(f.inst, f.path(), failure("ok"))
	f.pump(t)
	assert.Equal(t, "ok", f.load(t).Failure)
}

func TestSavePipeline_ThenCallsDoneOnceAfterTheSave(t *testing.T) {
	f := pipeFixture(t)
	var calls []error
	done := func(err error) { calls = append(calls, err) }
	f.m.savePipelineThen(f.inst, f.path(), failure("x"), done)
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1)
	assert.Empty(t, calls, "done does not run at the call")
	deliverJobs(f.m, out.Jobs)
	require.Len(t, calls, 1)
	assert.NoError(t, calls[0])
	assert.Equal(t, "x", f.load(t).Failure)
	f.pump(t)

	calls = nil
	f.m.savePipelineThen(f.inst, f.path(), func(*flowpipe.Record) bool { return false }, done)
	f.pump(t)
	require.Len(t, calls, 1)
	assert.NoError(t, calls[0])
	assert.Equal(t, "x", f.load(t).Failure)

	calls = nil
	f.m.savePipelineThen(f.inst, f.path("gone"), failure("x"), done)
	f.pump(t)
	require.Len(t, calls, 1)
	assert.ErrorIs(t, calls[0], os.ErrNotExist)
}

func TestSavePipeline_ARelativePathRunsNothing(t *testing.T) {
	f := pipeFixture(t)
	f.m.Drain()
	f.m.savePipeline(f.inst, "docs/x.json", failure("x"))
	assert.Empty(t, f.m.Drain().Jobs)
	assert.Empty(t, f.m.pipeWrites)
}

func TestSavePipeline_AQueuedWriteOutlivesItsSessionsFlowState(t *testing.T) {
	f := pipeFixture(t)
	f.m.savePipeline(f.inst, f.path(), failure("a"))
	f.m.savePipeline(f.inst, f.path(), failure("b"))
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1)
	f.m.removeEverywhere(f.inst)
	f.m.Sync()
	assert.NotContains(t, f.m.flows, f.id, "the session's flow state is forgotten")

	deliverJobs(f.m, out.Jobs)
	next := f.m.Drain()
	require.Len(t, next.Jobs, 1, "the queued write still runs, and no look is asked for")
	deliverJobs(f.m, next.Jobs)
	assert.Equal(t, "ab", f.load(t).Failure)
	assert.NotContains(t, f.m.pipeWrites, f.path())
}

func TestRemovePipeline_RemovesTheFileAfterEarlierWrites(t *testing.T) {
	f := pipeFixture(t)
	before := f.looks
	var calls []error
	f.m.savePipeline(f.inst, f.path(), failure("a"))
	f.m.removePipeline(f.inst, f.path(), func(r *flowpipe.Record) error {
		if r.Failure != "a" {
			return errors.New("the earlier write has not run: Failure is " + r.Failure)
		}
		return nil
	}, func(err error) { calls = append(calls, err) })
	f.pump(t)
	assert.NoFileExists(t, f.path())
	require.Len(t, calls, 1)
	assert.NoError(t, calls[0])
	assert.Greater(t, f.looks, before, "a look follows")
}

func TestRemovePipeline_AnOkErrorAMissingOrATornFileKeepsTheRecord(t *testing.T) {
	f := pipeFixture(t)
	var calls []error
	done := func(err error) { calls = append(calls, err) }

	refusal := errors.New("not yours")
	old, err := os.ReadFile(f.path())
	require.NoError(t, err)
	f.m.removePipeline(f.inst, f.path(), func(*flowpipe.Record) error { return refusal }, done)
	f.pump(t)
	now, err := os.ReadFile(f.path())
	require.NoError(t, err)
	assert.Equal(t, old, now, "the file is as it was")
	require.Len(t, calls, 1)
	assert.Same(t, refusal, calls[0], "done receives ok's own error")

	calls = nil
	torn := f.path("torn")
	require.NoError(t, os.WriteFile(torn, []byte("{"), 0o600))
	f.m.removePipeline(f.inst, f.path("gone"), func(*flowpipe.Record) error { return nil }, done)
	f.m.removePipeline(f.inst, torn, func(*flowpipe.Record) error { return nil }, done)
	f.pump(t)
	assert.FileExists(t, torn)
	require.Len(t, calls, 2)
	assert.ErrorIs(t, calls[0], os.ErrNotExist)
	assert.Error(t, calls[1])

	// Two removals on one path, the first succeeding; a save called from the
	// first's done runs after the second.
	calls = nil
	order := []string{}
	f.m.removePipeline(f.inst, f.path(), func(*flowpipe.Record) error { return nil }, func(err error) {
		order = append(order, "first")
		calls = append(calls, err)
		f.m.savePipelineThen(f.inst, f.path(), failure("z"), func(err error) {
			order = append(order, "save")
			calls = append(calls, err)
		})
	})
	f.m.removePipeline(f.inst, f.path(), func(*flowpipe.Record) error { return nil }, func(err error) {
		order = append(order, "second")
		calls = append(calls, err)
	})
	f.pump(t)
	assert.Equal(t, []string{"first", "second", "save"}, order)
	require.Len(t, calls, 3)
	assert.NoError(t, calls[0])
	assert.Error(t, calls[1], "the second removal's load fails: the file is gone")
	assert.Error(t, calls[2])
	assert.NoFileExists(t, f.path())
	assert.NotContains(t, f.m.pipeWrites, f.path())

	// A relative path calls done at once and spawns no job.
	calls = nil
	f.m.Drain()
	f.m.removePipeline(f.inst, "rel.json", func(*flowpipe.Record) error { return nil }, done)
	require.Len(t, calls, 1)
	assert.Error(t, calls[0])
	assert.Empty(t, f.m.Drain().Jobs)
}

// launchFixture is a flow fixture (a model with a queue and a started session
// that no look has read yet, as after a restart) whose look reads the git dir
// gitDir. f.sums is what its looks find.
func launchFixture(t *testing.T) *flowFixture {
	t.Helper()
	f := newFlowFixture(t)
	f.sums = nil
	dir := t.TempDir()
	swap(t, &lookGitDir, func(string) (string, error) { return dir, nil })
	return f
}

// look runs a look to the end.
func (f *flowFixture) look(t *testing.T) {
	t.Helper()
	f.m.wantFlowLook(f.inst)
	f.pump(t)
}

// launchOf is the launch of pipeline pipe of f's session.
func (f *flowFixture) launchOf(pipe string) string {
	return flowpipe.LaunchOf(uint64(f.id), pipe)
}

// pipeRec is a record id of state st on launch.
func pipeRec(id, st, launch string) *flowpipe.Record {
	return &flowpipe.Record{Schema: flowpipe.Schema, ID: id, State: st, Plan: "docs/p.md", Launch: launch, Submitted: "2026-11-25T11:00:00Z"}
}

// recSum is the summary of plan docs/p.md that shows rec's pipeline, its shown
// engine being job engine of pipeline enginePipeline.
func recSum(rec *flowpipe.Record, engine int64, enginePipeline string) flowview.Summary {
	return flowview.Summary{
		Plan: "docs/p.md", Kind: flowview.KindRun, Run: "r", Status: flowrun.Running, Engine: engine,
		Pipeline: rec, PipelinePath: "/state/pipelines/" + rec.ID + ".json", EnginePipeline: enginePipeline,
	}
}

// ownerOf is the session jobOwner gives launch, 0 and whether it was unknown.
func (f *flowFixture) ownerOf(launch string) (InstanceID, bool) {
	return f.m.jobOwner(launch)
}

func TestInstByLaunch_APipelineLaunchResolvesThroughTheTable(t *testing.T) {
	f := launchFixture(t)
	adoptLaunch(t, f.m, f.inst, "L1", time.Now())
	l := f.launchOf("p")
	assert.Nil(t, f.m.instByLaunch(l), "the table does not hold it yet")
	f.m.holdLaunch(l, f.id)
	assert.Same(t, f.inst, f.m.instByLaunch(l))
	require.NoError(t, f.inst.TransitionTo(session.Paused))
	assert.Same(t, f.inst, f.m.instByLaunch(l), "whatever its status")

	assert.Nil(t, f.m.instByLaunch(flowpipe.LaunchOf(uint64(f.id)+1, "p")), "another session's launch")
	assert.Nil(t, f.m.instByLaunch(f.launchOf("q")), "a launch of the session that the table lacks")
	assert.Nil(t, f.m.instByLaunch("pipeline:abc"), "no valid shape: as a hook launch, which none holds")
	assert.Same(t, f.inst, f.m.instByLaunch("L1"), "the session's own hook launch resolves as before")
}

func TestPipelineLaunches_AreSetFromEachDeliveredLook(t *testing.T) {
	f := launchFixture(t)
	l := f.launchOf("p")
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateDrafting, l), 0, "")}
	f.look(t)
	owner, unknown := f.ownerOf(l)
	assert.Equal(t, f.id, owner)
	assert.False(t, unknown)

	f.job(7, sched.KindRun, 0, sched.Running)
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateEnded, l), 7, "p")}
	f.look(t)
	_, unknown = f.ownerOf(l)
	assert.False(t, unknown, "an ended record's entry stays while its engine job runs")
	f.setState(7, sched.Done)
	f.look(t)
	_, unknown = f.ownerOf(l)
	assert.True(t, unknown, "and goes once job 7 ended")

	// A launch naming another session is not entered.
	other := flowpipe.LaunchOf(uint64(f.id)+9, "p")
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateDrafting, other), 0, "")}
	f.look(t)
	_, unknown = f.ownerOf(other)
	assert.True(t, unknown)
	_, unknown = f.ownerOf(l)
	assert.True(t, unknown)

	// A failed look leaves the table as it was.
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateDrafting, l), 0, "")}
	f.look(t)
	_, unknown = f.ownerOf(l)
	require.False(t, unknown)
	swap(t, &findFlows, func(string, string, string) ([]flowview.Summary, error) { return nil, errors.New("git is wedged") })
	f.look(t)
	_, unknown = f.ownerOf(l)
	assert.False(t, unknown, "a failed look drops nothing")
}

func TestPipelineLaunches_ALookStartedBeforeTheHoldDoesNotDropIt(t *testing.T) {
	f := launchFixture(t)
	l := f.launchOf("p")
	f.look(t) // seq 1: the session has looked
	f.m.wantFlowLook(f.inst)
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1)
	f.m.holdLaunch(l, f.id)
	deliverJobs(f.m, out.Jobs) // the old look, which read no record
	_, unknown := f.ownerOf(l)
	assert.False(t, unknown, "a look started before the hold cannot have read the record that carries the launch")
	f.look(t)
	_, unknown = f.ownerOf(l)
	assert.True(t, unknown, "a look started after it, with no record, drops it")
}

func TestPipelineLaunches_AMarkedPipelinesEntryOutlivesALookThatReadNoLaunch(t *testing.T) {
	f := launchFixture(t)
	l := f.launchOf("p")
	f.look(t)
	require.True(t, f.m.markPipeline(f.id, "p"))
	f.m.holdLaunch(l, f.id)
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateSubmitted, ""), 0, "")}
	f.look(t) // started after the hold, read a record with no Launch
	_, unknown := f.ownerOf(l)
	assert.False(t, unknown, "the mark keeps the entry")
	assert.Same(t, f.inst, f.m.instByLaunch(l))

	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateDrafting, l), 0, "")}
	f.m.unmarkPipeline(f.id, "p")
	f.pump(t)
	assert.False(t, f.m.pipelineActing(f.id, "p"), "the look started after the release cleared the mark")
	_, unknown = f.ownerOf(l)
	assert.False(t, unknown, "the record now carries it")

	require.True(t, f.m.markPipeline(f.id, "p"))
	f.sums = nil
	f.m.unmarkPipeline(f.id, "p")
	f.pump(t)
	assert.False(t, f.m.pipelineActing(f.id, "p"))
	_, unknown = f.ownerOf(l)
	assert.True(t, unknown, "with the record missing the entry goes")
}

func TestPipelineMark_ClearsOnlyOnALookStartedAfterTheRelease(t *testing.T) {
	f := launchFixture(t)
	f.look(t)
	assert.True(t, f.m.markPipeline(f.id, "p"))
	assert.False(t, f.m.markPipeline(f.id, "p"))
	assert.True(t, f.m.markPipeline(f.id, "q"))

	f.m.wantFlowLook(f.inst)
	older := f.m.Drain()
	require.Len(t, older.Jobs, 1)
	f.m.unmarkPipeline(f.id, "p")
	assert.True(t, f.m.pipelineActing(f.id, "p"), "the mark is not cleared at the call")
	assert.False(t, f.m.markPipeline(f.id, "p"), "nor free to take while its release is pending")

	failing := false
	swap(t, &findFlows, func(string, string, string) ([]flowview.Summary, error) {
		if failing {
			return nil, errors.New("git is wedged")
		}
		return nil, nil
	})
	olderResult := older.Jobs[0]() // the older look succeeds
	failing = true
	f.m.Deliver(olderResult)
	assert.True(t, f.m.pipelineActing(f.id, "p"), "an older look does not clear it")

	asked := f.m.Drain() // the look the call asked for, started after it
	require.Len(t, asked.Jobs, 1)
	deliverJobs(f.m, asked.Jobs) // fails
	assert.True(t, f.m.pipelineActing(f.id, "p"), "a failed look keeps it")

	f.m.maybeFlowLooks()
	retry := f.m.Drain()
	require.Len(t, retry.Jobs, 1, "the tick asks for another look while a release is pending")
	failing = false
	deliverJobs(f.m, retry.Jobs)
	assert.False(t, f.m.pipelineActing(f.id, "p"), "a look started after the release, delivered without an error, clears it")
	assert.True(t, f.m.markPipeline(f.id, "p"))
	assert.True(t, f.m.pipelineActing(f.id, "q"), "another pipeline's mark is its own")
}

// submitUnder submits a plain job under launch as request req.
func submitUnder(t *testing.T, m *Model, launch string, req ReqID) {
	t.Helper()
	sub := wqJob(t, "true")
	sub.Launch = launch
	m.SubmitJob(sub, req)
}

func TestSubmitJob_APipelineJobIsOwnedByItsSession(t *testing.T) {
	f := launchFixture(t)
	f.look(t)
	l := f.launchOf("p")
	f.m.holdLaunch(l, f.id)
	sub := wqJob(t, "true")
	sub.Launch, sub.Kind = l, sched.KindRun
	f.m.SubmitJob(sub, 5)
	r := requestReply(t, f.m, 5)
	require.NoError(t, r.Err)
	rec := wqRecord(t, f.m, r.Job)
	assert.Equal(t, uint64(f.id), rec.Owner)

	f.m.cancelOwnerJobs(map[InstanceID]bool{f.id: true}, "paused", true)
	assert.Empty(t, wqRecord(t, f.m, r.Job).CancelReason, "a pause spares a run job")
	f.m.cancelOwnerJobs(map[InstanceID]bool{f.id: true}, "killed", false)
	assert.Equal(t, "killed", wqRecord(t, f.m, r.Job).CancelReason, "a kill cancels it")
}

func TestSubmitJob_AJobWhosePipelineIsNotLiveIsRefused(t *testing.T) {
	f := launchFixture(t)
	f.look(t)
	before := len(f.m.queue.store.Jobs)
	submitUnder(t, f.m, f.launchOf("p"), 5)
	r := requestReply(t, f.m, 5)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "the launch is no live pipeline's")
	assert.Len(t, f.m.queue.store.Jobs, before, "nothing is queued")

	submitUnder(t, f.m, "", 6)
	r = requestReply(t, f.m, 6)
	require.NoError(t, r.Err)
	assert.Zero(t, wqRecord(t, f.m, r.Job).Owner, "a job with no launch queues with owner 0")
	submitUnder(t, f.m, "L9", 7)
	r = requestReply(t, f.m, 7)
	require.NoError(t, r.Err)
	assert.Zero(t, wqRecord(t, f.m, r.Job).Owner, "so does one with an unknown ordinary launch")
	assert.Error(t, r.Notice, "with its warning")
}

func TestSubmitJob_ASubmissionBeforeTheFirstLookIsHeldUntilIt(t *testing.T) {
	f := launchFixture(t)
	l := f.launchOf("p")
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateDrafting, l), 0, "")}
	submitUnder(t, f.m, l, 5)
	submitUnder(t, f.m, l, 6)
	out := f.m.Drain()
	assert.Nil(t, replyTo(out.Events, 5), "no reply yet")
	assert.Nil(t, replyTo(out.Events, 6))
	assert.Empty(t, f.m.queue.store.Jobs, "nothing is queued")
	require.Len(t, out.Jobs, 1, "one look is asked for")

	deliverJobs(f.m, out.Jobs)
	events := f.pump(t)
	var order []ReqID
	for _, e := range events {
		if r, ok := e.(Reply); ok {
			order = append(order, r.Req)
			require.NoError(t, r.Err)
			assert.Equal(t, uint64(f.id), wqRecord(t, f.m, r.Job).Owner)
		}
	}
	assert.Equal(t, []ReqID{5, 6}, order, "each is judged once, in order")
	assert.Empty(t, f.m.heldSubmits)

	// A look that shows no record refuses it instead.
	g := launchFixture(t)
	submitUnder(t, g.m, g.launchOf("p"), 5)
	out = g.m.Drain()
	require.Len(t, out.Jobs, 1)
	deliverJobs(g.m, out.Jobs)
	r := requestReply(t, g.m, 5)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Empty(t, g.m.queue.store.Jobs)

	// A plain submission is never held.
	submitUnder(t, g.m, "", 6)
	assert.NotNil(t, replyTo(g.m.Drain().Events, 6))
}

func TestSubmitJob_AHeldSubmissionOfASessionThatWentIsRefused(t *testing.T) {
	for _, how := range []string{"its own look", "the tick", "another session's look"} {
		f := launchFixture(t)
		submitUnder(t, f.m, f.launchOf("p"), 5)
		out := f.m.Drain()
		require.Len(t, out.Jobs, 1)
		f.m.removeEverywhere(f.inst)
		f.m.Sync()
		require.NotContains(t, f.m.flows, f.id, "publishViews forgot the session's flow state")
		switch how {
		case "the tick":
			f.m.maybeFlowLooks()
		case "its own look":
			deliverJobs(f.m, out.Jobs)
		default:
			other := activeInst(t, f.m, "other")
			swap(t, &findFlows, func(string, string, string) ([]flowview.Summary, error) { return nil, nil })
			f.m.wantFlowLook(other)
			look := f.m.Drain()
			require.Len(t, look.Jobs, 1)
			deliverJobs(f.m, look.Jobs)
		}
		r := requestReply(t, f.m, 5)
		assert.ErrorIs(t, r.Err, ErrRefused, how)
		assert.Empty(t, f.m.queue.store.Jobs)
		assert.Empty(t, f.m.heldSubmits)
	}
}

func TestSubmitJob_ASubmissionIsHeldWhateverTheStatusOfASessionALookWillServe(t *testing.T) {
	f := launchFixture(t)
	l := f.launchOf("p")
	f.sums = []flowview.Summary{recSum(pipeRec("p", flowpipe.StateDrafting, l), 0, "")}
	require.NoError(t, f.inst.TransitionTo(session.Loading))
	submitUnder(t, f.m, l, 5)
	out := f.m.Drain()
	assert.Nil(t, replyTo(out.Events, 5), "held with no reply")
	assert.Empty(t, out.Jobs, "no look can be spawned for a Loading session")
	require.NoError(t, f.inst.TransitionTo(session.Running))
	f.m.maybeFlowLooks()
	events := f.pump(t)
	r := replyTo(events, 5)
	require.NotNil(t, r)
	require.NoError(t, r.Err)
	assert.Equal(t, uint64(f.id), wqRecord(t, f.m, r.Job).Owner)

	// Sessions no look will serve are refused at once, and nothing is held.
	g := launchFixture(t)
	recoverable := statusInst(t, "orphan", session.Recoverable)
	hold(g.m, recoverable)
	deleting := activeInst(t, g.m, "going")
	require.NoError(t, deleting.TransitionTo(session.Deleting))
	term := startedInst(t, "term", "claude")
	term.IsWorkspaceTerminal = true
	hold(g.m, term)
	bare := baselessInst(t, g.m, "bare", "L3")
	for i, inst := range []*session.Instance{recoverable, deleting, term, bare} {
		req := ReqID(10 + i)
		submitUnder(t, g.m, flowpipe.LaunchOf(uint64(g.m.idOf(inst)), "p"), req)
		out := g.m.Drain()
		rr := replyTo(out.Events, req)
		require.NotNil(t, rr, inst.Title)
		assert.ErrorIs(t, rr.Err, ErrRefused, inst.Title)
		assert.Contains(t, rr.Err.Error(), "the launch is no live pipeline's", inst.Title)
		assert.Empty(t, g.m.heldSubmits, inst.Title)
	}

	// A list left behind a delivered first look is released by the tick.
	k := launchFixture(t)
	k.look(t)
	k.m.heldSubmits = map[InstanceID][]heldSubmit{k.id: {{spec: func() sched.Submit { s := wqJob(t, "true"); s.Launch = k.launchOf("p"); return s }(), req: 5}}}
	k.m.maybeFlowLooks()
	rk := replyTo(k.m.Drain().Events, 5)
	require.NotNil(t, rk)
	assert.ErrorIs(t, rk.Err, ErrRefused)

	// Held while Loading, then the session goes: refused on the next tick.
	h := launchFixture(t)
	require.NoError(t, h.inst.TransitionTo(session.Loading))
	submitUnder(t, h.m, h.launchOf("p"), 5)
	require.Nil(t, replyTo(h.m.Drain().Events, 5))
	require.NoError(t, h.inst.TransitionTo(session.Deleting))
	h.m.maybeFlowLooks()
	rr := replyTo(h.m.Drain().Events, 5)
	require.NotNil(t, rr)
	assert.ErrorIs(t, rr.Err, ErrRefused)
}

// afterLook runs one look of f's summaries, delivers it and returns what the
// model then holds to run: the jobs its delivery queued.
func (f *pipeFix) afterLook(t *testing.T) []Job {
	t.Helper()
	f.m.wantFlowLook(f.inst)
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1)
	deliverJobs(f.m, out.Jobs)
	return f.m.Drain().Jobs
}

// seen is an engine state of id at status.
func seen(id, status string) *flowpipe.Seen { return &flowpipe.Seen{ID: id, Status: status} }

func TestPipelineMoves_EachMoveIsSavedFromTheEngineStates(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	rows := []struct {
		name      string
		state     string
		draft     *flowpipe.Seen
		run       *flowpipe.Seen
		wantState string
		check     func(*testing.T, *flowpipe.Record)
	}{
		{"submitted, draft running", flowpipe.StateSubmitted, seen("p-draft", flowcore.Running), nil, flowpipe.StateDrafting,
			func(t *testing.T, r *flowpipe.Record) { assert.Equal(t, "p-draft", r.Draft) }},
		{"drafting, draft done", flowpipe.StateDrafting, seen("p-draft", flowcore.Done), nil, flowpipe.StateDrafted,
			func(t *testing.T, r *flowpipe.Record) { assert.Equal(t, stamp, r.DraftedAt) }},
		{"drafting, draft stopped", flowpipe.StateDrafting, seen("p-draft", flowcore.Stopped), nil, flowpipe.StateEnded,
			func(t *testing.T, r *flowpipe.Record) { assert.Equal(t, "draft stopped", r.Outcome) }},
		{"drafted, run running", flowpipe.StateDrafted, seen("p-draft", flowcore.Done), seen("r", flowcore.Running), flowpipe.StateRunning,
			func(t *testing.T, r *flowpipe.Record) { assert.Equal(t, "r", r.Run) }},
		{"running, run done", flowpipe.StateRunning, seen("p-draft", flowcore.Done), seen("r", flowcore.Done), flowpipe.StateEnded,
			func(t *testing.T, r *flowpipe.Record) { assert.Equal(t, "run done", r.Outcome) }},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := pipeFixture(t)
			rec := f.load(t)
			rec.State = row.state
			f.save(t, rec)
			f.sums = []flowview.Summary{f.pipeSummary(rec, row.draft, row.run)}
			f.look(t)
			moved := f.load(t)
			assert.Equal(t, row.wantState, moved.State)
			row.check(t, moved)

			// A second look, which shows the moved record, writes nothing.
			f.sums = []flowview.Summary{f.pipeSummary(moved, row.draft, row.run)}
			hourAgo := time.Now().Add(-time.Hour).Truncate(time.Second)
			require.NoError(t, os.Chtimes(f.path(), hourAgo, hourAgo))
			assert.Empty(t, f.afterLook(t), "an idle look is free")
			st, err := os.Stat(f.path())
			require.NoError(t, err)
			assert.True(t, st.ModTime().Equal(hourAgo), "the file was not rewritten")
		})
	}
}

func TestPipelineMoves_AreMadeOnTheFreshRecord(t *testing.T) {
	f := pipeFixture(t)
	rec := f.load(t)
	rec.State = flowpipe.StateSubmitted
	f.save(t, rec)
	f.sums = []flowview.Summary{f.pipeSummary(rec, seen("p-draft", flowcore.Running), nil)}
	jobs := f.afterLook(t)
	require.Len(t, jobs, 1, "the move is queued")
	cancelled := f.load(t)
	cancelled.State = flowpipe.StateCancelled
	f.save(t, cancelled)
	deliverJobs(f.m, jobs)
	f.pump(t)
	assert.Equal(t, flowpipe.StateCancelled, f.load(t).State, "the move on the fresh record is a no-op")
}

func TestPipelineMoves_SparesWhatMustNotMove(t *testing.T) {
	running := seen("p-draft", flowcore.Running)
	type row struct {
		name  string
		setup func(*testing.T, *pipeFix, *flowpipe.Record) flowview.Summary
	}
	rows := []row{
		{"engine state gone", func(t *testing.T, f *pipeFix, r *flowpipe.Record) flowview.Summary {
			r.State = flowpipe.StateDrafting
			f.save(t, r)
			s := f.pipeSummary(r, nil, nil)
			s.PipelineErr = "pipeline p: the pipeline's engine state is gone"
			return s
		}},
		{"an error on the summary, though the engine states would move it", func(t *testing.T, f *pipeFix, r *flowpipe.Record) flowview.Summary {
			r.State = flowpipe.StateSubmitted
			f.save(t, r)
			s := f.pipeSummary(r, running, nil)
			s.PipelineErr = "pipeline p: the pipeline's engine state is gone"
			return s
		}},
		{"a newer record", func(t *testing.T, f *pipeFix, r *flowpipe.Record) flowview.Summary {
			r.State, r.Schema = flowpipe.StateSubmitted, 2
			b, err := json.Marshal(r)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(f.path(), b, 0o600))
			return f.pipeSummary(r, running, nil)
		}},
		{"an ended record", func(t *testing.T, f *pipeFix, r *flowpipe.Record) flowview.Summary {
			r.State = flowpipe.StateEnded
			f.save(t, r)
			return f.pipeSummary(r, running, nil)
		}},
	}
	for _, row := range rows {
		f := pipeFixture(t)
		rec := f.load(t)
		f.sums = []flowview.Summary{row.setup(t, f, rec)}
		before, err := os.ReadFile(f.path())
		require.NoError(t, err)
		assert.Empty(t, f.afterLook(t), row.name)
		after, err := os.ReadFile(f.path())
		require.NoError(t, err)
		assert.Equal(t, before, after, row.name)
	}

	// A marked record: no move before the mark clears, one in the delivery of
	// the look that clears it.
	f := pipeFixture(t)
	rec := f.load(t)
	rec.State = flowpipe.StateSubmitted
	f.save(t, rec)
	f.sums = []flowview.Summary{f.pipeSummary(rec, running, nil)}
	require.True(t, f.m.markPipeline(f.id, "p"))
	assert.Empty(t, f.afterLook(t), "a marked record does not move")
	assert.Equal(t, flowpipe.StateSubmitted, f.load(t).State)
	f.m.unmarkPipeline(f.id, "p")
	f.pump(t)
	assert.Equal(t, flowpipe.StateDrafting, f.load(t).State, "the look that cleared the mark moved it")
	// The sparing side of the guard: an unmarked, live, readable record moves
	// (the table's rows above).
}

// writeCopy writes a flow copy of pipeline id under gitDir.
func writeCopy(t *testing.T, gitDir, id string) string {
	t.Helper()
	dir := flowpipe.CopyDir(gitDir, id)
	require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o700))
	require.NoError(t, flow.Write(dir))
	return dir
}

// copyCalls swaps removePipelineCopy for the real one, counting its calls.
func copyCalls(t *testing.T) *int {
	t.Helper()
	n := 0
	swap(t, &removePipelineCopy, func(gitDir, id string) error { n++; return flowpipe.RemoveCopy(gitDir, id) })
	return &n
}

func TestPipelineCopies_AnEndedRecordsCopyGoesOnceItsEngineEnded(t *testing.T) {
	f := pipeFixture(t)
	calls := copyCalls(t)
	copyDir := writeCopy(t, f.gitDir, "p")
	rec := f.load(t)
	rec.State = flowpipe.StateEnded
	f.job(7, sched.KindRun, 0, sched.Running)
	s := f.pipeSummary(rec, seen("p-draft", flowcore.Done), seen("r", flowcore.Done))
	s.Engine = 7
	f.sums = []flowview.Summary{s}
	f.look(t)
	assert.DirExists(t, copyDir, "its engine job still runs")
	assert.Zero(t, *calls)

	f.setState(7, sched.Done)
	f.look(t)
	assert.NoDirExists(t, copyDir)
	assert.False(t, flow.IsRoot(copyDir))
	assert.DirExists(t, filepath.Dir(copyDir), "loom-flow itself stays")
	assert.Equal(t, 1, *calls)
	f.look(t)
	assert.Equal(t, 1, *calls, "a second look queues no removal")

	// A cancelled record with no engine goes at once.
	g := pipeFixture(t)
	gcalls := copyCalls(t)
	gdir := writeCopy(t, g.gitDir, "p")
	grec := g.load(t)
	grec.State = flowpipe.StateCancelled
	g.sums = []flowview.Summary{g.pipeSummary(grec, nil, nil)}
	g.look(t)
	assert.NoDirExists(t, gdir)
	assert.Equal(t, 1, *gcalls)

	// An ended one whose shown engine is another's goes at once, though that
	// engine runs.
	h := pipeFixture(t)
	hdir := writeCopy(t, h.gitDir, "p")
	hrec := h.load(t)
	hrec.State = flowpipe.StateEnded
	h.job(9, sched.KindRun, 0, sched.Running)
	hs := h.pipeSummary(hrec, nil, nil)
	hs.EnginePipeline, hs.Engine = "", 9
	h.sums = []flowview.Summary{hs}
	h.look(t)
	assert.NoDirExists(t, hdir)

	// A drafting one keeps its copy.
	k := pipeFixture(t)
	kdir := writeCopy(t, k.gitDir, "p")
	k.sums = []flowview.Summary{k.pipeSummary(k.load(t), seen("p-draft", flowcore.Running), nil)}
	k.look(t)
	assert.DirExists(t, kdir)
}

func TestPipelineCopies_ARefusedRemovalIsLoggedAndTriedAgain(t *testing.T) {
	f := pipeFixture(t)
	copyDir := writeCopy(t, f.gitDir, "p")
	rec := f.load(t)
	rec.State = flowpipe.StateCancelled
	f.sums = []flowview.Summary{f.pipeSummary(rec, nil, nil)}
	fails := 0
	swap(t, &removePipelineCopy, func(string, string) error { fails++; return errors.New("busy") })
	f.look(t)
	assert.Equal(t, 1, fails)
	assert.DirExists(t, copyDir)
	assert.Empty(t, f.m.flows[f.id].removing, "the flag is clear after the result")

	calls := copyCalls(t)
	f.look(t)
	assert.Equal(t, 1, *calls, "the next look queues another job")
	assert.NoDirExists(t, copyDir)
}

func TestPipelineCopies_AQueuedRemovalIsNotQueuedAgainByTheNextLook(t *testing.T) {
	f := pipeFixture(t)
	calls := copyCalls(t)
	copyDir := writeCopy(t, f.gitDir, "p")
	rec := f.load(t)
	rec.State = flowpipe.StateCancelled
	f.sums = []flowview.Summary{f.pipeSummary(rec, nil, nil)}

	first := f.afterLook(t)
	require.Len(t, first, 1, "the first look queues the removal")
	assert.DirExists(t, copyDir, "the removal has not run")
	assert.True(t, f.m.flows[f.id].removing["p"])

	assert.Empty(t, f.afterLook(t), "a look while the removal is queued queues no second one")

	deliverJobs(f.m, first)
	assert.NoDirExists(t, copyDir)
	assert.Equal(t, 1, *calls)
	assert.Empty(t, f.m.flows[f.id].removing, "the flag clears with the result")
}
