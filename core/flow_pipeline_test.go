package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowview"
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
		prefix bool
	}
	rows := []row{
		{"no launch", with(func(s *FlowSubmit) { s.Launch = "" }), "no launch: loom flow submit runs inside a session loom launched ($LOOM_LAUNCH)", false},
		{"unknown launch", with(func(s *FlowSubmit) { s.Launch = "L9" }), "the launch is no served session's", false},
		{"wrong worktree", with(func(s *FlowSubmit) { s.Worktree = foreign }), foreign + " is not owner's worktree", false},
		{"relative worktree", with(func(s *FlowSubmit) { s.Worktree = "rel/tree" }), "rel/tree is not owner's worktree", false},
		{"terminal", FlowSubmit{Launch: "L2", Worktree: term.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}, "term is not a session the board shows flows for: it is a workspace terminal", false},
		{"no base commit", FlowSubmit{Launch: "L3", Worktree: bare.GetWorktreePath(), Plan: "docs/plan.md", Spec: "docs/spec.md"}, "bare is not a session the board shows flows for: ", true},
	}
	for _, p := range []string{"", "/abs.md", "docs/../plan.md", "../plan.md", "docs//plan.md"} {
		rows = append(rows,
			row{"plan " + p, with(func(s *FlowSubmit) { s.Plan = p }), sprintBad("plan", p), false},
			row{"spec " + p, with(func(s *FlowSubmit) { s.Spec = p }), sprintBad("spec", p), false})
	}
	for _, r := range rows {
		m.SubmitFlow(r.submit, 7)
		out := m.Drain()
		assert.Empty(t, out.Jobs, r.name+": no job is queued")
		rs := replies(out)
		require.Len(t, rs, 1, r.name)
		assert.ErrorIs(t, rs[0].Err, ErrRefused, r.name)
		assert.Equal(t, ReqID(7), rs[0].Req, r.name)
		if r.prefix {
			assert.True(t, strings.HasPrefix(rs[0].Err.Error(), r.want), r.name+": "+rs[0].Err.Error())
		} else {
			assert.EqualError(t, rs[0].Err, r.want, r.name)
		}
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
