package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flowFixture is a model with a queue and one started session, its flow
// reader swapped to count its looks and answer sums.
type flowFixture struct {
	m     *Model
	inst  *session.Instance
	id    InstanceID
	looks int
	sums  []flowview.Summary
}

func newFlowFixture(t *testing.T) *flowFixture {
	t.Helper()
	swap(t, &flowLooksOn, true)
	f := &flowFixture{m: wqModel(t)}
	f.inst = activeInst(t, f.m, "owner")
	f.id = f.m.idOf(f.inst)
	f.sums = []flowview.Summary{{Plan: "docs/p.md", Kind: flowview.KindRun, Stage: flowview.StageRun, Status: flowrun.Running, Run: "r", Engine: 7, Total: 2}}
	swap(t, &findFlows, func(worktree, base, records string) ([]flowview.Summary, error) {
		f.looks++
		assert.Equal(t, f.inst.GetWorktreePath(), worktree)
		assert.NotEmpty(t, base)
		return f.sums, nil
	})
	f.m.Drain()
	return f
}

// swap sets *v to with for the test.
func swap[T any](t *testing.T, v *T, with T) {
	t.Helper()
	old := *v
	*v = with
	t.Cleanup(func() { *v = old })
}

// pump runs the model's jobs and delivers their results until none is
// left, and returns the events.
func (f *flowFixture) pump(t *testing.T) []Event {
	t.Helper()
	var events []Event
	for range 20 {
		out := f.m.Drain()
		events = append(events, out.Events...)
		if len(out.Jobs) == 0 {
			return events
		}
		for _, j := range out.Jobs {
			f.m.Deliver(j())
		}
	}
	t.Fatal("the model kept queuing jobs")
	return nil
}

// job puts a record in the queue's store, as an admission would.
func (f *flowFixture) job(id sched.JobID, kind string, run sched.JobID, state sched.State) {
	f.m.queue.store.Jobs = append(f.m.queue.store.Jobs, sched.Record{ID: id, Order: int64(id), Owner: uint64(f.id), Kind: kind, Run: run, State: state})
}

func (f *flowFixture) setState(id sched.JobID, state sched.State) {
	f.m.queue.store.Jobs[f.m.queue.index(id)].State = state
}

func TestFlows_ARunJobsStateChangeTriggersALook(t *testing.T) {
	f := newFlowFixture(t)
	f.m.maybeFlowLooks()
	f.pump(t)
	assert.Equal(t, 1, f.looks, "first sight")
	require.Len(t, f.m.viewOf(f.inst).Flows, 1)
	assert.Equal(t, "docs/p.md", f.m.viewOf(f.inst).Flows[0].Plan)

	f.m.maybeFlowLooks()
	f.pump(t)
	assert.Equal(t, 1, f.looks, "nothing moved")

	f.job(7, sched.KindRun, 0, sched.Running)
	f.m.maybeFlowLooks()
	f.pump(t)
	assert.Equal(t, 2, f.looks, "the run's engine started")

	f.job(8, sched.KindAgent, 7, sched.Running)
	f.m.maybeFlowLooks()
	f.pump(t)
	assert.Equal(t, 3, f.looks, "a step started")

	f.setState(8, sched.Done)
	f.m.maybeFlowLooks()
	f.pump(t)
	assert.Equal(t, 4, f.looks, "a step ended")
}

func TestFlows_AJobWithoutRunOrRunKindTriggersNothing(t *testing.T) {
	f := newFlowFixture(t)
	f.m.maybeFlowLooks()
	f.pump(t)
	f.job(9, "", 0, sched.Running)
	f.m.maybeFlowLooks()
	f.pump(t)
	f.setState(9, sched.Done)
	f.m.maybeFlowLooks()
	f.pump(t)
	assert.Equal(t, 1, f.looks, "a build job of the session is no step of a run")
}

func TestFlows_ATriggerDuringALookRunsOneMore(t *testing.T) {
	f := newFlowFixture(t)
	f.m.wantFlowLook(f.inst)
	f.m.wantFlowLook(f.inst)
	f.m.wantFlowLook(f.inst)
	out := f.m.Drain()
	require.Len(t, out.Jobs, 1, "one look in flight")
	f.m.Deliver(out.Jobs[0]())
	f.pump(t)
	assert.Equal(t, 2, f.looks, "the triggers during it ran exactly one more")
}

func TestFlows_AStopTriggersALook(t *testing.T) {
	f := newFlowFixture(t)
	adoptLaunch(t, f.m, f.inst, "L1", time.Now().Add(-time.Minute))
	f.pump(t)
	before := f.looks
	f.m.Deliver(hookScanResults{results: []hookScanResult{{instance: f.inst, result: session.HookScanResult{
		LaunchID: "L1", Events: []hooks.Event{{Name: hooks.EventStop, At: time.Now()}},
	}}}})
	f.pump(t)
	assert.Equal(t, before+1, f.looks)
}

func TestFlows_AFailedLookKeepsTheLastSummaries(t *testing.T) {
	f := newFlowFixture(t)
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	swap(t, &findFlows, func(string, string, string) ([]flowview.Summary, error) { return nil, errors.New("git broke") })
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.Len(t, f.m.viewOf(f.inst).Flows, 1, "a doubt changes nothing")
}

func TestFlows_ARunningRunWhoseEngineEndedIsLost(t *testing.T) {
	f := newFlowFixture(t)
	f.job(7, sched.KindRun, 0, sched.Running)
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.False(t, f.m.viewOf(f.inst).Flows[0].Lost, "its engine runs")
	f.setState(7, sched.Done)
	assert.True(t, f.m.viewOf(f.inst).Flows[0].Lost, "its engine ended")
	f.m.queue.store.Jobs = nil
	assert.True(t, f.m.viewOf(f.inst).Flows[0].Lost, "its engine left the queue")
	f.sums[0].Status = flowrun.Parked
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.False(t, f.m.viewOf(f.inst).Flows[0].Lost, "a parked run has no engine running")
}

// replyFor is the Reply naming req among events.
func replyFor(t *testing.T, events []Event, req ReqID) Reply {
	t.Helper()
	for _, e := range events {
		if r, ok := e.(Reply); ok && r.Req == req {
			return r
		}
	}
	t.Fatalf("no Reply for request %d in %v", req, events)
	return Reply{}
}

// boardFixture swaps the reader to a board whose story 1 has a finished
// developer (job 3) and a running reviewer (job 8), and the pricer to one
// that records its arguments.
func boardFixture(t *testing.T, f *flowFixture) *[][]string {
	t.Helper()
	board := flowview.FlowDetail{
		Summary: flowview.Summary{Plan: "docs/p.md", Spec: "docs/s-design.md", Kind: flowview.KindRun, Run: "r", Status: flowrun.Running},
		Stories: []flowview.StoryView{{ID: "1", Steps: []flowview.StepView{
			{Name: "r-s1-dev1", Kind: "dev", K: 1, Role: "intermediate-dev", Status: "DONE", Session: "dsess", Jobs: []sched.JobID{3}},
			{Name: "r-s1-review1", Kind: "review", K: 1, Role: "code-quality-reviewer", Status: flowrun.AgentRunning, Jobs: []sched.JobID{8}},
		}}},
	}
	swap(t, &detailFlow, func(worktree, base, records, plan string) (flowview.FlowDetail, error) {
		assert.Equal(t, "docs/p.md", plan)
		return board, nil
	})
	swap(t, &flowHistory, func(string) ([]flowview.PastRun, error) { return nil, nil })
	swap(t, &flowRepoKey, func(string) (string, error) { return "-k", nil })
	var calls [][]string
	swap(t, &runFlowCosts, func(dir string, env []string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		if args[0] == "design" {
			return []byte(`{"sessions": [{"session": "x"}], "total": {"usd": 3.14}}`), nil
		}
		return []byte(`{"run": "r", "agents": [{"name": "r-s1-dev1", "role": "intermediate-dev", "usd": 0.5}, {"name": "r-s1-review1", "role": "code-quality-reviewer", "usd": 0.25, "running": true}], "managers": [{"name": "manager m", "role": "manager", "usd": 1}], "total": {"usd": 1.75}}`), nil
	})
	f.job(3, sched.KindAgent, 0, sched.Done)
	f.job(8, sched.KindAgent, 0, sched.Running)
	f.m.queue.store.Jobs[f.m.queue.index(3)].Started = time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	log := filepath.Join(f.m.queue.jobDir(8), sched.LogFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(log), 0o700))
	require.NoError(t, os.WriteFile(log, []byte(`{"type":"system","subtype":"init","session_id":"rsess"}`+"\n"+`{"type":"assistant"}`+"\n"), 0o600))
	return &calls
}

func TestReadFlow_AnswersTheBoardWithItsCosts(t *testing.T) {
	f := newFlowFixture(t)
	calls := boardFixture(t, f)
	f.m.ReadFlow(f.id, "docs/p.md", 1)
	r := replyFor(t, f.pump(t), 1)
	require.NoError(t, r.Err)
	assert.Equal(t, "r", r.Flow.Detail.Run)
	assert.InDelta(t, 1.75, r.Flow.Costs.Spent, 1e-9)
	assert.InDelta(t, 0.75, r.Flow.Costs.ByStory["1"], 1e-9)
	require.NotNil(t, r.Flow.Costs.Design)
	assert.InDelta(t, 3.14, *r.Flow.Costs.Design, 1e-9)
	assert.Equal(t, time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC), r.Flow.Times[3].Started)
	require.NotEmpty(t, *calls)
	assert.Equal(t, []string{"run", "r", "--json", "--session", "r-s1-review1=rsess"}, (*calls)[0],
		"the running reviewer's session comes from its job's log; the developer's record has its own")

	f.m.ReadFlow(f.id, "docs/p.md", 2)
	require.InDelta(t, 1.75, replyFor(t, f.pump(t), 2).Flow.Costs.Spent, 1e-9)
	assert.Len(t, *calls, 3, "the second read prices nothing: the run's agents haven't moved (design is priced again while its plan isn't committed)")
}

func TestReadFlow_PricesAgainOnlyWhenTheAgentsMovedOrTimePassed(t *testing.T) {
	f := newFlowFixture(t)
	calls := boardFixture(t, f)
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	swap(t, &flowNow, func() time.Time { return now })
	runs := func() int {
		n := 0
		for _, c := range *calls {
			if c[0] == "run" {
				n++
			}
		}
		return n
	}
	f.m.ReadFlow(f.id, "docs/p.md", 1)
	f.pump(t)
	f.m.ReadFlow(f.id, "docs/p.md", 2)
	f.pump(t)
	assert.Equal(t, 1, runs())
	now = now.Add(flowPriceEvery)
	f.m.ReadFlow(f.id, "docs/p.md", 3)
	f.pump(t)
	assert.Equal(t, 2, runs(), "an agent runs, and flowPriceEvery has passed")
}

// The design session's and the run's models with no price reach the board,
// the design's from the cache too once its plan is committed; a pricer's
// output without the key names none.
func TestReadFlow_TheCostsNameTheModelsWithNoPrice(t *testing.T) {
	read := func(t *testing.T, design, run string) (FlowView, FlowView, int) {
		f := newFlowFixture(t)
		boardFixture(t, f)
		board := flowview.FlowDetail{
			Summary: flowview.Summary{Plan: "docs/p.md", Spec: "docs/s-design.md", Kind: flowview.KindRun, Run: "r", Status: flowrun.Running},
			Stages:  []flowview.Stage{{Name: flowview.StageDesign, State: flowview.StateDone}},
		}
		swap(t, &detailFlow, func(worktree, base, records, plan string) (flowview.FlowDetail, error) { return board, nil })
		designs := 0
		swap(t, &runFlowCosts, func(dir string, env []string, args ...string) ([]byte, error) {
			if args[0] == "design" {
				designs++
				return []byte(design), nil
			}
			return []byte(run), nil
		})
		f.m.ReadFlow(f.id, "docs/p.md", 1)
		first := replyFor(t, f.pump(t), 1)
		require.NoError(t, first.Err)
		f.m.ReadFlow(f.id, "docs/p.md", 2)
		second := replyFor(t, f.pump(t), 2)
		require.NoError(t, second.Err)
		return first.Flow, second.Flow, designs
	}
	first, second, designs := read(t,
		`{"sessions": [{"session": "x"}], "total": {"usd": 3.14}, "unpriced_models": ["claude-y-9"], "builder_check": {"unpriced_models": ["claude-z-9"]}}`,
		`{"run": "r", "total": {"usd": 1.75}, "unpriced_models": ["claude-x-9"]}`)
	require.Equal(t, 1, designs, "the second read takes the design figure from the cache")
	assert.Equal(t, []string{"claude-x-9", "claude-y-9"}, first.Costs.UnpricedModels)
	assert.Equal(t, []string{"claude-x-9", "claude-y-9"}, second.Costs.UnpricedModels)
	require.NotNil(t, second.Costs.Design)
	assert.InDelta(t, 3.14, *second.Costs.Design, 1e-9)

	first, second, _ = read(t, `{"sessions": [{"session": "x"}], "total": {"usd": 3.14}}`, `{"run": "r", "total": {"usd": 1.75}}`)
	assert.Empty(t, first.Costs.UnpricedModels)
	assert.Empty(t, second.Costs.UnpricedModels)
}

// A draft is priced by `loom flow costs draft <id> --json`, with no --session
// arguments (the command takes none), and priced again when its phase or its
// rows moved or, while it runs, flowPriceEvery passed: a draft's detail has no
// agent rows to key the pricing on.
func TestReadFlow_ADraftIsPricedByCostsDraftAndAgainWhenItMoves(t *testing.T) {
	f := newFlowFixture(t)
	board := flowview.FlowDetail{Summary: flowview.Summary{
		Plan: "docs/p.md", Spec: "docs/s-design.md", Kind: flowview.KindDraft, Run: "p-draft",
		Status: flowrun.Running, Phase: "drafting 1 of 2", Drafted: 1,
	}}
	swap(t, &detailFlow, func(worktree, base, records, plan string) (flowview.FlowDetail, error) { return board, nil })
	swap(t, &flowHistory, func(string) ([]flowview.PastRun, error) { return nil, nil })
	swap(t, &flowRepoKey, func(string) (string, error) { return "-k", nil })
	var calls [][]string
	swap(t, &runFlowCosts, func(dir string, env []string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		if args[0] == "design" {
			return []byte(`{"sessions": [], "total": {"usd": 0}}`), nil
		}
		return []byte(`{"run": "p-draft", "agents": [], "managers": [], "total": {"usd": 2.5}}`), nil
	})
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	swap(t, &flowNow, func() time.Time { return now })
	priced := func() [][]string {
		var out [][]string
		for _, c := range calls {
			if c[0] == "draft" {
				out = append(out, c)
			}
		}
		return out
	}
	read := func(req ReqID) FlowView {
		f.m.ReadFlow(f.id, "docs/p.md", req)
		r := replyFor(t, f.pump(t), req)
		require.NoError(t, r.Err)
		return r.Flow
	}

	v := read(1)
	require.Len(t, priced(), 1)
	assert.Equal(t, []string{"draft", "p-draft", "--json"}, priced()[0])
	assert.InDelta(t, 2.5, v.Costs.Spent, 1e-9)
	assert.Nil(t, v.Costs.Projection)
	assert.NotEmpty(t, v.Costs.Why)

	read(2)
	assert.Len(t, priced(), 1, "nothing moved")
	board.Phase = "drafting 2 of 2"
	read(3)
	assert.Len(t, priced(), 2, "the phase moved")
	board.Drafted = 2
	read(4)
	assert.Len(t, priced(), 3, "the rows moved")
	now = now.Add(flowPriceEvery)
	read(5)
	assert.Len(t, priced(), 4, "the draft runs, and flowPriceEvery has passed")
	board.Status = flowrun.Parked
	read(6)
	assert.Len(t, priced(), 5, "the status moved")
	now = now.Add(flowPriceEvery)
	read(7)
	assert.Len(t, priced(), 5, "a parked draft has no agent running: time alone prices nothing")
}

func TestReadFlow_APricerFailureIsTheCostsError(t *testing.T) {
	f := newFlowFixture(t)
	boardFixture(t, f)
	swap(t, &runFlowCosts, func(string, []string, ...string) ([]byte, error) { return nil, errors.New("agent_costs: boom") })
	f.m.ReadFlow(f.id, "docs/p.md", 1)
	r := replyFor(t, f.pump(t), 1)
	require.NoError(t, r.Err, "the board still answers")
	assert.Equal(t, "cost unavailable: agent_costs: boom", r.Flow.Costs.Error)
	assert.Zero(t, r.Flow.Costs.Spent)
	assert.Nil(t, r.Flow.Costs.Design)
}

func TestReadFlow_ASummarysSpentIsTheLastPricing(t *testing.T) {
	f := newFlowFixture(t)
	boardFixture(t, f)
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	assert.False(t, f.m.viewOf(f.inst).Flows[0].Priced)
	f.m.ReadFlow(f.id, "docs/p.md", 1)
	f.pump(t)
	s := f.m.viewOf(f.inst).Flows[0]
	assert.True(t, s.Priced)
	assert.InDelta(t, 1.75, s.Spent, 1e-9)
}

func TestReadFlows_EverySessionsFlowsAndTheHistory(t *testing.T) {
	f := newFlowFixture(t)
	swap(t, &flowHistory, func(string) ([]flowview.PastRun, error) {
		return []flowview.PastRun{{Key: "-k", File: "2026-11-06-p.md", Stories: 4, USD: 10.08, HasUSD: true}}, nil
	})
	f.m.wantFlowLook(f.inst)
	f.pump(t)
	f.m.ReadFlows(1)
	r := replyFor(t, f.pump(t), 1)
	require.NoError(t, r.Err)
	require.Len(t, r.Flows.Live, 1)
	assert.Equal(t, f.id, r.Flows.Live[0].Instance)
	assert.Equal(t, "owner", r.Flows.Live[0].Title)
	assert.Equal(t, "docs/p.md", r.Flows.Live[0].Flow.Plan)
	require.Len(t, r.Flows.History, 1)
}

func TestReadFlowDoc_AnswersTheDocumentOrTheRefusal(t *testing.T) {
	f := newFlowFixture(t)
	swap(t, &readFlowDoc, func(worktree, base, records, plan, doc string) (flowview.Doc, error) {
		if doc != flowview.DocSpec {
			return flowview.Doc{}, errors.New("\"" + doc + "\" is no document of a flow")
		}
		return flowview.Doc{Path: "docs/s.md", Text: "# S\n"}, nil
	})
	f.m.ReadFlowDoc(f.id, "docs/p.md", "spec", 1)
	r := replyFor(t, f.pump(t), 1)
	require.NoError(t, r.Err)
	assert.Equal(t, FlowDocView{Path: "docs/s.md", Text: "# S\n"}, r.FlowDoc)
	f.m.ReadFlowDoc(f.id, "docs/p.md", "../etc/passwd", 2)
	r = replyFor(t, f.pump(t), 2)
	require.Error(t, r.Err)
	assert.True(t, strings.Contains(r.Err.Error(), "read a flow document of"), r.Err.Error())
}

func TestInitSession(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "output.log")
	require.NoError(t, os.WriteFile(p, []byte("not json\n"+`{"type":"system","subtype":"init","session_id":"S"}`+"\n"), 0o600))
	assert.Equal(t, "S", initSession(p))
	require.NoError(t, os.WriteFile(p, []byte(`{"type":"assistant","session_id":"X"}`+"\n"), 0o600))
	assert.Empty(t, initSession(p), "only the init line names it")
	assert.Empty(t, initSession(filepath.Join(dir, "missing")))
}

// A waiting step's job carries why it waits to the board (usage-limit hold
// spec §2), as the queue view says it.
func TestFlowJobFacts_CarryWhyAJobWaits(t *testing.T) {
	f := newFlowFixture(t)
	f.job(9, sched.KindAgent, 0, sched.Queued)
	f.job(10, sched.KindAgent, 0, sched.Running)
	why := "waits for the account's usage limit (5-hour, resets 16:30)"
	f.m.queue.waiting[9] = why
	times, _ := f.m.flowJobFacts(f.id)
	assert.Equal(t, why, times[9].Waiting)
	assert.Empty(t, times[10].Waiting, "a running job waits for nothing")
}

// loomScript makes loomFlow run an executable shell script with body in
// place of this binary.
func loomScript(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "loom")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755))
	swap(t, &loomExecutable, func() (string, error) { return path, nil })
}

// loomFlow marks its command as the daemon's (config.EnvDaemonChild), so
// the command's own join never replaces the daemon.
func TestLoomFlow_MarksItsCommandAsTheDaemons(t *testing.T) {
	loomScript(t, "printf 'child=%s\\n' \"$LOOM_DAEMON_CHILD\"\n")
	t.Setenv(config.EnvDaemonChild, "")
	out, err := loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	require.NoError(t, err)
	assert.Equal(t, "child=1\n", string(out))
}

// loomFlow runs the binary in the directory it is given, with the daemon's
// environment and the added variables over it (an added one winning over the
// daemon's own), and the input on stdin.
func TestLoomFlow_RunsTheBinaryWhereAndAsItIsTold(t *testing.T) {
	loomScript(t, `printf 'dir=%s\n' "$(pwd -P)"
printf 'added=%s\n' "$LOOM_TEST_FLOW_ADDED"
printf 'kept=%s\n' "$LOOM_TEST_FLOW_KEPT"
printf 'args=%s\n' "$*"
printf 'stdin=%s\n' "$(cat)"
`)
	t.Setenv("LOOM_TEST_FLOW_ADDED", "the daemon's own")
	t.Setenv("LOOM_TEST_FLOW_KEPT", "inherited")
	dir := t.TempDir()
	want, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	out, err := loomFlow(dir, []string{"LOOM_TEST_FLOW_ADDED=the session's"}, time.Minute, "Blue.", "flow", "run", "answer")
	require.NoError(t, err)
	assert.Equal(t, "dir="+want+"\nadded=the session's\nkept=inherited\nargs=flow run answer\nstdin=Blue.\n", string(out))

	out, err = loomFlow(dir, nil, time.Minute, "", "flow", "costs")
	require.NoError(t, err)
	assert.Contains(t, string(out), "\nstdin=\n", "no stdin is none")
}

func TestLoomFlow_AFailureCarriesTheFirstStderrLine(t *testing.T) {
	loomScript(t, "echo 'loom flow run answer: refused' >&2\necho 'a second line' >&2\nexit 2\n")
	_, err := loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "loom flow run answer: refused")

	loomScript(t, "exit 3\n")
	_, err = loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "exit status 3", "a silent failure says how it ended")

	swap(t, &loomExecutable, func() (string, error) { return "", errors.New("no binary") })
	_, err = loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "no binary")
}

// A CLI join says "loom: using the loom daemon as it is …" and prints the
// daemon's notices before the command fails; the refusal is the command's own
// line, not the join's.
func TestLoomFlow_AFailureSkipsTheJoinsAndNoticesLines(t *testing.T) {
	loomScript(t, `echo 'loom: using the loom daemon as it is (0.12.0, older than this loom, 0.13.0)' >&2
echo 'loom: a notice' >&2
echo 'loom flow run resume: the run is not lost' >&2
echo 'a second line' >&2
exit 1
`)
	_, err := loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "loom flow run resume: the run is not lost")

	loomScript(t, "echo 'loom: only a notice' >&2\nexit 1\n")
	_, err = loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	assert.EqualError(t, err, "loom: only a notice", "nothing else to say: the last of them")
}

// The daemon's own variables that tie it to a Claude session are not the
// command's: a daemon started from a Claude pane would otherwise hand its
// session id to `flow run answer`, which records the owner's answer as a
// manager session. What a session's env adds stays.
func TestLoomFlow_LeavesTheDaemonsClaudeSessionVariablesOut(t *testing.T) {
	loomScript(t, `printf 'sid=%s\n' "$CLAUDE_CODE_SESSION_ID"
printf 'job=%s\n' "$CLAUDE_JOB_DIR"
printf 'kept=%s\n' "$LOOM_TEST_FLOW_KEPT"
`)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "the pane's")
	t.Setenv("CLAUDE_JOB_DIR", "a dir")
	t.Setenv("LOOM_TEST_FLOW_KEPT", "inherited")
	out, err := loomFlow(t.TempDir(), nil, time.Minute, "", "flow")
	require.NoError(t, err)
	assert.Equal(t, "sid=\njob=\nkept=inherited\n", string(out))
}

func TestLoomFlow_AStuckCommandIsStoppedAtItsTimeout(t *testing.T) {
	loomScript(t, "exec sleep 60\n")
	start := time.Now()
	_, err := loomFlow(t.TempDir(), nil, 200*time.Millisecond, "", "flow")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 30*time.Second, "the timeout stopped it, not the sleep's end")
}

// A grandchild that keeps the command's stdout open (a git hook, a helper the
// command spawned) outlives the timeout's kill of the command itself: the
// call still returns, within the wait delay, since the Reply it feeds must
// come.
func TestLoomFlow_AGrandchildHoldingThePipeDoesNotHoldTheCall(t *testing.T) {
	swap(t, &flowWaitDelay, 200*time.Millisecond)
	loomScript(t, "sleep 8 &\nexec sleep 8\n")
	start := time.Now()
	_, err := loomFlow(t.TempDir(), nil, 200*time.Millisecond, "", "flow")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 4*time.Second, "the call returned at the timeout and the wait delay, not when the grandchild ended")
}
