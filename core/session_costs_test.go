package core

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/costs"
	"github.com/aidan-bailey/loom/session/transcript"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixture conversations session/costs's tests price (testdata/project).
const (
	costConvA = "0a5e7c1d-3b2f-4e6a-9c8d-1f2e3d4c5b6a"
	costConvB = "7f3c2b1a-9e8d-4c7b-8a6f-5e4d3c2b1a09"
)

// costFixtureDir is session/costs's fixture project dir.
func costFixtureDir() string { return filepath.Join("..", "session", "costs", "testdata", "project") }

// costProject copies the fixture's conversations convs (each transcript with
// its subagents folder) into a new project dir and returns the path of the
// first one's transcript.
func costProject(t *testing.T, convs ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, c := range convs {
		copyTree(t, filepath.Join(costFixtureDir(), c+".jsonl"), filepath.Join(dir, c+".jsonl"))
		copyTree(t, filepath.Join(costFixtureDir(), c), filepath.Join(dir, c))
	}
	return filepath.Join(dir, convs[0]+".jsonl")
}

// copyTree copies the file or directory src to dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	require.NoError(t, filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(to, 0o700)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o600)
	}))
}

// expectedUsage is Summarize over the transcripts in dir, read in one go,
// in Paths order: what the cost pass must publish, Plan and At aside.
func expectedUsage(t *testing.T, acct, dir string) (costs.SessionUsage, []costs.Spend) {
	t.Helper()
	prices, err := costs.LoadPrices()
	require.NoError(t, err)
	convs, agents, err := transcript.Paths(dir)
	require.NoError(t, err)
	var figures []costs.FileFigures
	for _, c := range convs {
		for _, p := range append([]string{c}, agents[c]...) {
			var f costs.File
			require.NoError(t, f.Update(p))
			figures = append(figures, f.Figures(prices))
		}
	}
	return costs.Summarize(acct, figures)
}

// costModel is an unbooted model serving insts in one workspace (config dir
// wsDir, a new one when ""), its cost pass booted over the global dir
// globalDir (a new one when "").
func costModel(t *testing.T, globalDir, wsDir string, insts ...*session.Instance) *Model {
	t.Helper()
	if globalDir == "" {
		globalDir = t.TempDir()
	}
	t.Setenv(config.EnvGlobalDir, globalDir)
	if wsDir == "" {
		wsDir = t.TempDir()
	}
	state := config.LoadStateFrom(wsDir)
	storage, err := session.NewStorage(state, wsDir)
	require.NoError(t, err)
	ws := NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "costs", ConfigDir: wsDir}, Storage: storage, Config: config.DefaultConfig(), State: state})
	for _, inst := range insts {
		ws.add(inst)
	}
	m := NewForTest(Options{})
	m.SetWorkspacesForTest(ws)
	m.bootSessionCosts()
	require.NotNil(t, m.costs.tracker, "the cost pass booted")
	m.Drain()
	return m
}

// costPass runs one cost pass to its delivery and returns what it emitted.
func costPass(t *testing.T, m *Model) Out {
	t.Helper()
	m.gate(gateCosts).expedite()
	require.True(t, m.maybeSessionCosts(), "a pass is dispatched")
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "one background job: the pass")
	m.Deliver(out.Jobs[0]())
	return m.Drain()
}

func usageOfInst(t *testing.T, m *Model, inst *session.Instance) *costs.SessionUsage {
	t.Helper()
	v, ok := m.View(m.idOf(inst))
	require.True(t, ok)
	return v.Usage
}

// withoutAt is u with its At cleared, for comparing figures alone.
func withoutAt(u costs.SessionUsage) costs.SessionUsage {
	u.At = time.Time{}
	return u
}

// costSamples are two samples of the default account, an hour either side
// of the fixture's spend, the five-hour window rising 20 points.
func costSamples() []costs.Sample {
	resets := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	return []costs.Sample{
		{At: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), Available: true, FiveHour: &account.Window{Pct: 10, ResetsAt: resets}},
		{At: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC), Available: true, FiveHour: &account.Window{Pct: 30, ResetsAt: resets}},
	}
}

func seedSamples(t *testing.T, globalDir string, samples []costs.Sample) {
	t.Helper()
	require.NoError(t, costs.Store{Dir: filepath.Join(globalDir, usageDirName)}.AppendSamples(account.DefaultName, samples))
}

func sumSpend(spend []costs.Spend) float64 {
	var s float64
	for _, p := range spend {
		s += p.USD
	}
	return s
}

func TestSessionCosts_AClaudeSessionGetsTheScriptsFigures(t *testing.T) {
	path := costProject(t, costConvA, costConvB)
	inst := transcriptInst(t, "priced", path)
	require.Empty(t, inst.Account(), "fixture precondition: the default account")
	m := costModel(t, "", "", inst)
	assert.Nil(t, usageOfInst(t, m, inst), "nothing before the first pass")

	costPass(t, m)

	got := usageOfInst(t, m, inst)
	require.NotNil(t, got)
	want, _ := expectedUsage(t, account.DefaultName, filepath.Dir(path))
	assert.Equal(t, want, withoutAt(*got), "Summarize over the fixture, Plan nil without samples")
	assert.Equal(t, "default", got.Account)
	assert.Nil(t, got.Plan, "no samples: no plan")
	assert.False(t, got.At.IsZero())

	// And the figures are the script's (session/costs/testdata/script_figures.json).
	raw, err := os.ReadFile(filepath.Join("..", "session", "costs", "testdata", "script_figures.json"))
	require.NoError(t, err)
	var script map[string]struct {
		Input       int64   `json:"input"`
		Output      int64   `json:"output"`
		CacheRead   int64   `json:"cache_read"`
		Write5m     int64   `json:"write_5m"`
		Write1h     int64   `json:"write_1h"`
		Thinking    int64   `json:"thinking"`
		USD         float64 `json:"usd"`
		USDThinking float64 `json:"usd_thinking"`
	}
	require.NoError(t, json.Unmarshal(raw, &script))
	a, b := script[costConvA], script[costConvB]
	assert.Equal(t, costs.Tokens{Input: a.Input + b.Input, Output: a.Output + b.Output, CacheRead: a.CacheRead + b.CacheRead,
		CacheWrite: a.Write5m + a.Write1h + b.Write5m + b.Write1h, Thinking: a.Thinking + b.Thinking}, got.Tokens)
	assert.InDelta(t, a.USD+b.USD, got.USD, 1e-9)
	assert.InDelta(t, a.USDThinking+b.USDThinking, got.USDThinking, 1e-9)
}

func TestSessionCosts_ANonClaudeSessionHasNoUsage(t *testing.T) {
	aider, err := session.FromInstanceData(session.InstanceData{
		Title: "aider", Status: session.Paused, Program: "aider", ClaudeTranscriptPath: costProject(t, costConvA),
	}, t.TempDir())
	require.NoError(t, err)
	fresh := statusInst(t, "fresh", session.Paused) // Claude, no chat dir
	empty := transcriptInst(t, "empty", filepath.Join(t.TempDir(), costConvA+".jsonl"))
	priced := transcriptInst(t, "priced", costProject(t, costConvB))
	m := costModel(t, "", "", aider, fresh, empty, priced)

	costPass(t, m)

	assert.Nil(t, usageOfInst(t, m, aider), "not Claude")
	assert.Nil(t, usageOfInst(t, m, fresh), "no chat dir")
	assert.Nil(t, usageOfInst(t, m, empty), "a chat dir with no transcript yet")
	assert.NotNil(t, usageOfInst(t, m, priced), "the control: a Claude session with a transcript")
}

func TestSessionCosts_AWorkspaceTerminalHasNoUsage(t *testing.T) {
	term, err := session.FromInstanceData(session.InstanceData{
		Title: "term", Status: session.Paused, Program: "claude", IsWorkspaceTerminal: true, ClaudeTranscriptPath: costProject(t, costConvA),
	}, t.TempDir())
	require.NoError(t, err)
	m := costModel(t, "", "", term)

	m.gate(gateCosts).expedite()
	assert.False(t, m.maybeSessionCosts(), "nothing to price: no pass")
	assert.Nil(t, usageOfInst(t, m, term))
}

func TestSessionCosts_AnUnreadableTranscriptGivesNoFigures(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 0")
	}
	broken := costProject(t, costConvA)
	agent := filepath.Join(filepath.Dir(broken), costConvA, "subagents", "agent-a0c1d2e3f4a5b6c7d.jsonl")
	require.NoError(t, os.Chmod(agent, 0))
	t.Cleanup(func() { _ = os.Chmod(agent, 0o600) })
	a := transcriptInst(t, "broken", broken)
	b := transcriptInst(t, "fine", costProject(t, costConvB))
	m := costModel(t, "", "", a, b)

	costPass(t, m)

	assert.Nil(t, usageOfInst(t, m, a), "one file unreadable: no partial figure")
	assert.NotNil(t, usageOfInst(t, m, b), "the other session is priced")

	require.NoError(t, os.Chmod(agent, 0o600))
	costPass(t, m)
	got := usageOfInst(t, m, a)
	require.NotNil(t, got, "readable again: priced")
	want, _ := expectedUsage(t, account.DefaultName, filepath.Dir(broken))
	assert.Equal(t, want, withoutAt(*got))
}

// costRecord is an assistant record of message id with the given usage.
func costRecord(id, at string, input, output int) string {
	return `{"type":"assistant","timestamp":"` + at + `","message":{"role":"assistant","model":"claude-sonnet-5-5","id":"` + id +
		`","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":` + itoa(input) + `,"output_tokens":` + itoa(output) + `}}}` + "\n"
}

func itoa(n int) string { return strconv.Itoa(n) }

// transcriptOf is the transcript inst's launch named.
func transcriptOf(inst *session.Instance) string {
	_, path := inst.ClaudeSession()
	return path
}

func TestSessionCosts_ASecondPassReadsOnlyWhatWasAppended(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, costConvA+".jsonl")
	first := costRecord("msg_1", "2026-12-10T10:00:00.000Z", 100, 100)
	require.NoError(t, os.WriteFile(path, []byte(first), 0o600))
	inst := transcriptInst(t, "growing", path)
	m := costModel(t, "", "", inst)
	costPass(t, m)
	before := usageOfInst(t, m, inst)
	require.NotNil(t, before)
	assert.Equal(t, int64(100), before.Tokens.Input)

	// Overwrite the consumed record in place (same size, same file) and
	// append another: a pass that re-read the file would count 900.
	altered := costRecord("msg_1", "2026-12-10T10:00:00.000Z", 900, 100)
	require.Len(t, altered, len(first))
	second := costRecord("msg_2", "2026-12-10T10:00:05.000Z", 7, 3)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	_, err = f.WriteAt([]byte(altered), 0)
	require.NoError(t, err)
	_, err = f.WriteAt([]byte(second), int64(len(first)))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	costPass(t, m)

	after := usageOfInst(t, m, inst)
	require.NotNil(t, after)
	assert.Equal(t, int64(107), after.Tokens.Input, "moved by exactly the appended record")

	// The figures equal one read of what the pass saw: the first record as
	// it was, then the appended one.
	seen := filepath.Join(t.TempDir(), costConvA+".jsonl")
	require.NoError(t, os.WriteFile(seen, []byte(first+second), 0o600))
	want, _ := expectedUsage(t, account.DefaultName, filepath.Dir(seen))
	assert.Equal(t, want, withoutAt(*after))
}

func TestSessionCosts_UnchangedFiguresKeepTheirTime(t *testing.T) {
	inst := transcriptInst(t, "idle", costProject(t, costConvB))
	m := costModel(t, "", "", inst)
	first := costPass(t, m)
	assert.Contains(t, first.Events, Event(InstancesChanged{}), "new figures tell clients")
	at := usageOfInst(t, m, inst).At

	time.Sleep(2 * time.Millisecond)
	again := costPass(t, m)

	assert.Equal(t, at, usageOfInst(t, m, inst).At, "unchanged figures keep their time")
	assert.NotContains(t, again.Events, Event(InstancesChanged{}), "and tell no one")
}

// twoSessions is two sessions on the default account, one per fixture
// conversation, served by a model over globalDir and wsDir.
func twoSessions(t *testing.T, globalDir, wsDir string) (*Model, *session.Instance, *session.Instance) {
	t.Helper()
	a := transcriptInst(t, "a", costProject(t, costConvA))
	b := transcriptInst(t, "b", costProject(t, costConvB))
	return costModel(t, globalDir, wsDir, a, b), a, b
}

func TestSessionCosts_PlanSplitsAcrossTwoSessions(t *testing.T) {
	global := t.TempDir()
	seedSamples(t, global, costSamples())
	m, a, b := twoSessions(t, global, "")

	costPass(t, m)

	ua, ub := usageOfInst(t, m, a), usageOfInst(t, m, b)
	require.NotNil(t, ua)
	require.NotNil(t, ub)
	require.NotNil(t, ua.Plan)
	require.NotNil(t, ub.Plan)
	_, spendA := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(a)))
	_, spendB := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(b)))
	sa, sb := sumSpend(spendA), sumSpend(spendB)
	require.Positive(t, sa)
	require.Positive(t, sb)
	require.NotNil(t, ua.Plan.FiveHour)
	require.NotNil(t, ub.Plan.FiveHour)
	assert.InDelta(t, 20*sa/(sa+sb), *ua.Plan.FiveHour, 1e-9, "the rise split by spend")
	assert.InDelta(t, 20*sb/(sa+sb), *ub.Plan.FiveHour, 1e-9)
	assert.InDelta(t, 20, *ua.Plan.FiveHour+*ub.Plan.FiveHour, 1e-9)
	assert.Nil(t, ua.Plan.SevenDay, "no sample has the seven-day window")
}

func TestSessionCosts_ALatestSampleNotAvailableGivesNoPlan(t *testing.T) {
	global := t.TempDir()
	samples := append(costSamples(), costs.Sample{At: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)})
	seedSamples(t, global, samples)
	m, a, _ := twoSessions(t, global, "")

	costPass(t, m)

	ua := usageOfInst(t, m, a)
	require.NotNil(t, ua)
	assert.Nil(t, ua.Plan)
}

// splitSamples are costSamples with one more inside the minute of a's last
// requests (10:01:01 and 10:01:40 on): a per-minute bucket of a's spend
// would move its 10:01:01 request past it.
func splitSamples() []costs.Sample {
	s := costSamples()
	mid := costs.Sample{At: time.Date(2026, 12, 10, 10, 1, 30, 0, time.UTC), Available: true,
		FiveHour: &account.Window{Pct: 18, ResetsAt: s[0].FiveHour.ResetsAt}}
	return []costs.Sample{s[0], mid, s[1]}
}

func TestSessionCosts_AKilledSiblingKeepsItsShareOutOfTheSurvivors(t *testing.T) {
	global, wsDir := t.TempDir(), t.TempDir()
	samples := splitSamples()
	seedSamples(t, global, samples)
	m, a, b := twoSessions(t, global, wsDir)
	costPass(t, m)
	before := usageOfInst(t, m, b)
	require.NotNil(t, before)
	require.NotNil(t, before.Plan)
	killedID := m.idOf(a)
	_, spendA := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(a)))
	mid := samples[1].At
	var inMinuteBefore, pastMid bool
	for _, p := range spendA {
		inMinuteBefore = inMinuteBefore || (!p.At.Before(mid.Truncate(time.Minute)) && !p.At.After(mid))
		pastMid = pastMid || p.At.After(mid)
	}
	require.True(t, inMinuteBefore && pastMid, "fixture precondition: a's spend straddles the middle sample inside one minute")

	m.Deliver(KillResult{Instance: a, Title: a.Title})
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "the kill asks for a pass at once")
	m.Deliver(out.Jobs[0]())
	m.Drain()

	after := usageOfInst(t, m, b)
	require.NotNil(t, after)
	require.NotNil(t, after.Plan)
	assert.InDelta(t, *before.Plan.FiveHour, *after.Plan.FiveHour, 1e-9, "the killed sibling's share is credited to no one")

	ended, err := m.costs.store.LoadEnded()
	require.NoError(t, err)
	require.Len(t, ended, 1)
	assert.Equal(t, account.DefaultName, ended[0].Account)
	assert.Equal(t, int64(killedID), ended[0].Session)
	assert.Equal(t, "a", ended[0].Title)
	assert.Equal(t, costs.Bucket(spendA, sampleTimes(samples)), ended[0].Spend)
	assert.Len(t, ended[0].Spend, 2, "one point either side of the middle sample")

	// A restart over the same files: the survivor's estimate is unchanged.
	b2 := transcriptInst(t, "b", transcriptOf(b))
	m2 := costModel(t, global, wsDir, b2)
	costPass(t, m2)
	restarted := usageOfInst(t, m2, b2)
	require.NotNil(t, restarted)
	assert.Equal(t, withoutAt(*after), withoutAt(*restarted))
}

// A session killed while the pass that first prices it is in flight is
// settled by the pass its delivery dispatches once more.
func TestSessionCosts_AKillDuringThePassIsSettledByTheNext(t *testing.T) {
	global := t.TempDir()
	seedSamples(t, global, costSamples())
	m, a, b := twoSessions(t, global, "")
	_, spendA := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(a)))
	_, spendB := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(b)))
	require.True(t, m.maybeSessionCosts())
	flight := m.Drain().Jobs
	require.Len(t, flight, 1)

	m.Deliver(KillResult{Instance: a, Title: a.Title})
	assert.Empty(t, m.Drain().Jobs, "one pass at a time")
	m.Deliver(flight[0]())
	next := m.Drain().Jobs
	require.Len(t, next, 1, "the landing pass dispatches once more")
	m.Deliver(next[0]())
	m.Drain()

	ended, err := m.costs.store.LoadEnded()
	require.NoError(t, err)
	require.Len(t, ended, 1)
	assert.Equal(t, costs.Bucket(spendA, sampleTimes(costSamples())), ended[0].Spend)
	ub := usageOfInst(t, m, b)
	require.NotNil(t, ub)
	require.NotNil(t, ub.Plan)
	sa, sb := sumSpend(spendA), sumSpend(spendB)
	assert.InDelta(t, 20*sb/(sa+sb), *ub.Plan.FiveHour, 1e-9, "the killed session's spend stays in the total")
	assert.NotContains(t, m.costs.results, m.idOf(a))
}

// A session killed while a usage probe is out waits for its sample, which
// may be stamped before the kill: its spend is bucketed with it as a
// boundary.
func TestSessionCosts_AKillDuringAProbeWaitsForItsSample(t *testing.T) {
	global := t.TempDir()
	samples := costSamples()
	seedSamples(t, global, samples)
	m, a, b := twoSessions(t, global, "")
	costPass(t, m)
	_, spendA := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(a)))
	m.gate(gateUsage).inFlight = true

	before := usageOfInst(t, m, b)
	require.NotNil(t, before)
	require.NotNil(t, before.Plan)

	m.Deliver(KillResult{Instance: a, Title: a.Title})
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "the survivors are priced at once")
	m.Deliver(out.Jobs[0]())
	m.Drain()
	ended, err := m.costs.store.LoadEnded()
	require.NoError(t, err)
	assert.Empty(t, ended, "held while the probe is out")
	require.Len(t, m.costs.ended, 1)
	held := usageOfInst(t, m, b)
	require.NotNil(t, held)
	require.NotNil(t, held.Plan)
	assert.InDelta(t, *before.Plan.FiveHour, *held.Plan.FiveHour, 1e-9, "the held session's spend still counts for no one")

	// The probe lands with a sample stamped inside a's spend.
	mid := splitSamples()[1]
	m.Deliver(gatedResult{kind: gateUsage, result: usageResult{
		results: map[string]account.Usage{account.DefaultName: {At: mid.At, Available: true, FiveHour: mid.FiveHour}},
	}})
	out = m.Drain()
	require.Len(t, out.Jobs, 1, "the round settles the held session")
	m.Deliver(out.Jobs[0]())
	m.Drain()

	ended, err = m.costs.store.LoadEnded()
	require.NoError(t, err)
	require.Len(t, ended, 1)
	assert.Equal(t, costs.Bucket(spendA, sampleTimes(splitSamples())), ended[0].Spend, "the probe's sample is a boundary")
	assert.Equal(t, sampleTimes(splitSamples()), sampleTimes(m.costs.samples[account.DefaultName]), "kept in time order")
	assert.Empty(t, m.costs.ended)
	ub := usageOfInst(t, m, b)
	require.NotNil(t, ub)
	require.NotNil(t, ub.Plan)
}

// A session killed before any pass read it is read at its settling: its
// spend reaches the ledger all the same.
func TestSessionCosts_AKillBeforeTheFirstPassStillReachesTheLedger(t *testing.T) {
	global := t.TempDir()
	samples := costSamples()
	seedSamples(t, global, samples)
	m, a, b := twoSessions(t, global, "")
	_, spendA := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(a)))
	_, spendB := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(b)))

	m.Deliver(KillResult{Instance: a, Title: a.Title})
	out := m.Drain()
	require.Len(t, out.Jobs, 1, "the kill asks for a pass")
	m.Deliver(out.Jobs[0]())
	m.Drain()

	ended, err := m.costs.store.LoadEnded()
	require.NoError(t, err)
	require.Len(t, ended, 1)
	assert.Equal(t, costs.Bucket(spendA, sampleTimes(samples)), ended[0].Spend)
	ub := usageOfInst(t, m, b)
	require.NotNil(t, ub)
	require.NotNil(t, ub.Plan)
	sa, sb := sumSpend(spendA), sumSpend(spendB)
	assert.InDelta(t, 20*sb/(sa+sb), *ub.Plan.FiveHour, 1e-9)
}

// A kill that left the worktree settles nothing: the tree comes back over the
// same transcripts, and their spend would count twice.
func TestSessionCosts_ALeftTreeIsNotSettled(t *testing.T) {
	m, a, _ := twoSessions(t, "", "")
	costPass(t, m)

	m.Deliver(KillResult{Instance: a, Title: a.Title, Left: true})

	assert.Empty(t, m.costs.ended)
	costPass(t, m)
	ended, err := m.costs.store.LoadEnded()
	require.NoError(t, err)
	assert.Empty(t, ended)
}

// A model that never booted its cost pass queues no kill: nothing would
// ever settle it.
func TestSessionCosts_AnUnbootedModelQueuesNoKill(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	a := transcriptInst(t, "a", costProject(t, costConvA))
	ws.add(a)
	m.SetWorkspacesForTest(ws)

	m.Deliver(KillResult{Instance: a, Title: a.Title})

	assert.Empty(t, m.costs.ended)
	assert.Empty(t, m.Drain().Jobs)
}

func TestBootSessionCosts_ABrokenPriceTableStillPersistsSamples(t *testing.T) {
	swap(t, &loadPrices, func() (costs.Prices, error) { return costs.Prices{}, errors.New("broken") })
	m := bootModel(t)
	m.bootSessionCosts()

	assert.Nil(t, m.costs.tracker, "no session is priced")
	assert.Equal(t, filepath.Join(os.Getenv(config.EnvGlobalDir), usageDirName), m.costs.store.Dir, "the probes still persist")
	var noticed bool
	for _, ev := range m.Drain().Events {
		if n, ok := ev.(Notice); ok && n.Err != nil {
			noticed = true
		}
	}
	assert.True(t, noticed)
}

func TestViewForTest_HasNoUsage(t *testing.T) {
	assert.Nil(t, ViewForTest(newInst(t, "v"), 5).Usage)
	assert.Nil(t, (&Model{}).usageOf(5), "a bare model has no cost state")
}

// A reset's sessions go to the ledger, as killed ones do.
func TestSessionCosts_AResetsSessionsReachTheLedger(t *testing.T) {
	global := t.TempDir()
	samples := costSamples()
	seedSamples(t, global, samples)
	m, a, b := twoSessions(t, global, "")
	costPass(t, m)
	_, spendA := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(a)))
	_, spendB := expectedUsage(t, account.DefaultName, filepath.Dir(transcriptOf(b)))

	require.NoError(t, m.Reset(m.wsIDOf(m.workspaces[0]), 0))
	require.Len(t, m.bgJobs, 1, "the reset asks for a pass (its own job is a request's, out.Jobs)")
	pass := m.bgJobs[0]
	m.bgJobs = nil
	m.Deliver(pass())

	ended, err := m.costs.store.LoadEnded()
	require.NoError(t, err)
	require.Len(t, ended, 2)
	byTitle := map[string][]costs.Spend{}
	for _, e := range ended {
		byTitle[e.Title] = e.Spend
	}
	assert.Equal(t, costs.Bucket(spendA, sampleTimes(samples)), byTitle["a"])
	assert.Equal(t, costs.Bucket(spendB, sampleTimes(samples)), byTitle["b"])
	assert.Empty(t, m.costs.results)
}

func TestSessionCosts_TheEstimateSurvivesARestart(t *testing.T) {
	global, wsDir := t.TempDir(), t.TempDir()
	seedSamples(t, global, costSamples())
	m, a, b := twoSessions(t, global, wsDir)
	// One sample more from a probe round, after boot: memory and file must
	// agree.
	probe := usageProbeJob("/nonexistent/loom-test/claude", t.TempDir(), []usageTarget{{name: account.DefaultName}}, usageExec{out: usageOut(35)}, m.costs.store)
	m.Deliver(probe())
	require.Len(t, m.costs.samples[account.DefaultName], 3)
	costPass(t, m)
	ua, ub := usageOfInst(t, m, a), usageOfInst(t, m, b)
	require.NotNil(t, ua)
	require.NotNil(t, ub)
	require.NotNil(t, ua.Plan)

	a2 := transcriptInst(t, "a", transcriptOf(a))
	b2 := transcriptInst(t, "b", transcriptOf(b))
	m2 := costModel(t, global, wsDir, a2, b2)
	costPass(t, m2)

	ua2, ub2 := usageOfInst(t, m2, a2), usageOfInst(t, m2, b2)
	require.NotNil(t, ua2)
	require.NotNil(t, ub2)
	assert.Equal(t, withoutAt(*ua), withoutAt(*ua2), "every figure equal, Plan included")
	assert.Equal(t, withoutAt(*ub), withoutAt(*ub2))
}

func TestUsageProbe_RunsWithOnlyTheDefaultAccount(t *testing.T) {
	const program = "/nonexistent/loom-test/claude"
	swap(t, &probeForSessions, true)

	probesDefaultAlone := func(t *testing.T, m *Model) {
		t.Helper()
		ws := storedWorkspace(t, "a")
		ws.add(programInst(t, "run", program))
		m.SetWorkspacesForTest(ws)

		require.True(t, m.maybeUsageProbe())
		out := m.Drain()
		require.Len(t, out.Jobs, 1)
		gr, ok := out.Jobs[0]().(gatedResult)
		require.True(t, ok)
		res, ok := gr.result.(usageResult)
		require.True(t, ok)
		assert.Empty(t, res.results, "the program does not exist")
		assert.Len(t, res.errs, 1, "one target")
		assert.Contains(t, res.errs, account.DefaultName, "the default account")
	}

	t.Run("a running Claude session", func(t *testing.T) {
		m := NewForTest(Options{})
		withAccounts(t, m)
		probesDefaultAlone(t, m)
	})

	t.Run("a running Claude session, no account registry loaded", func(t *testing.T) {
		probesDefaultAlone(t, NewForTest(Options{}))
	})

	t.Run("no running Claude session", func(t *testing.T) {
		m := NewForTest(Options{Program: program})
		withAccounts(t, m)
		ws := storedWorkspace(t, "a")
		ws.add(programInst(t, "aider", "aider"))
		m.SetWorkspacesForTest(ws)
		assert.False(t, m.maybeUsageProbe())
	})

	t.Run("a paused Claude session alone", func(t *testing.T) {
		m := NewForTest(Options{Program: program})
		withAccounts(t, m)
		ws := storedWorkspace(t, "a")
		ws.add(statusInst(t, "paused", session.Paused))
		m.SetWorkspacesForTest(ws)
		assert.False(t, m.maybeUsageProbe())
	})
}

// usageExec answers every command with a usage probe's output.
type usageExec struct{ out string }

func (e usageExec) Run(*exec.Cmd) error                      { return nil }
func (e usageExec) Output(*exec.Cmd) ([]byte, error)         { return []byte(e.out), nil }
func (e usageExec) CombinedOutput(*exec.Cmd) ([]byte, error) { return []byte(e.out), nil }

// usageOut is a usage probe's output: plan access, the five-hour window at
// pct.
func usageOut(pct float64) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"loom-usage","response":{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":` +
		strconv.FormatFloat(pct, 'f', -1, 64) + `,"resets_at":null},"seven_day":null}}}}` + "\n"
}

func TestUsageProbe_PersistsItsSamples(t *testing.T) {
	m := costModel(t, "", "")
	job := usageProbeJob("/nonexistent/loom-test/claude", t.TempDir(), []usageTarget{{name: account.DefaultName}}, usageExec{out: usageOut(12.5)}, m.costs.store)

	res := job().(usageResult)
	require.Contains(t, res.results, account.DefaultName)
	onDisk, err := m.costs.store.LoadSamples()
	require.NoError(t, err)
	require.Len(t, onDisk[account.DefaultName], 1, "the job wrote the sample before it returned")

	m.Deliver(res)
	inMemory := m.costs.samples[account.DefaultName]
	require.Len(t, inMemory, 1, "the delivery keeps it in memory")
	assert.True(t, inMemory[0].At.Equal(onDisk[account.DefaultName][0].At))
	assert.Equal(t, onDisk[account.DefaultName][0].FiveHour, inMemory[0].FiveHour)
	assert.True(t, inMemory[0].Available)
	assert.Equal(t, 12.5, inMemory[0].FiveHour.Pct)
}

func TestBootSessionCosts_CompactsOnlyWhenEveryWorkspaceLoaded(t *testing.T) {
	now := time.Now()
	samples := []costs.Sample{
		{At: now.Add(-200 * 24 * time.Hour), Available: true, FiveHour: &account.Window{Pct: 1}},
		{At: now.Add(-100 * 24 * time.Hour), Available: true, FiveHour: &account.Window{Pct: 2}},
		{At: now.Add(-time.Hour), Available: true, FiveHour: &account.Window{Pct: 3}},
	}
	boot := func(t *testing.T, defs ...config.Workspace) (*Model, []byte) {
		t.Helper()
		m := bootModel(t, defs...)
		global := os.Getenv(config.EnvGlobalDir)
		seedSamples(t, global, samples)
		before, err := os.ReadFile(filepath.Join(global, usageDirName, "samples.jsonl"))
		require.NoError(t, err)
		m.boot()
		m.bootSessionCosts()
		return m, before
	}

	t.Run("a workspace failed to load", func(t *testing.T) {
		m, before := boot(t, workspaceDef(t, "broken", `{"not":"an array"}`, "true"))
		after, err := os.ReadFile(filepath.Join(m.costs.store.Dir, "samples.jsonl"))
		require.NoError(t, err)
		assert.Equal(t, before, after, "left as it is: the broken workspace's sessions' ages are unknown")
		assert.Len(t, m.costs.samples[account.DefaultName], 3)
	})

	t.Run("the registry failed to load", func(t *testing.T) {
		regErr := errors.New("workspaces.json: bad")
		require.Equal(t, regErr, NewForTest(Options{RegistryErr: regErr}).registryErr, "carried from Options")
		m := bootModel(t, workspaceDef(t, "fine", `[]`, "true"))
		m.registryErr = regErr
		global := os.Getenv(config.EnvGlobalDir)
		seedSamples(t, global, samples)
		before, err := os.ReadFile(filepath.Join(global, usageDirName, "samples.jsonl"))
		require.NoError(t, err)
		m.boot()
		m.bootSessionCosts()
		after, err := os.ReadFile(filepath.Join(m.costs.store.Dir, "samples.jsonl"))
		require.NoError(t, err)
		assert.Equal(t, before, after, "left as it is: the registered workspaces' sessions' ages are unknown")
		assert.Len(t, m.costs.samples[account.DefaultName], 3)
		assert.NotNil(t, m.costs.tracker, "the pass still runs")
	})

	t.Run("every workspace loaded", func(t *testing.T) {
		m, _ := boot(t, workspaceDef(t, "fine", `[]`, "true"))
		onDisk, err := m.costs.store.LoadSamples()
		require.NoError(t, err)
		require.Len(t, onDisk[account.DefaultName], 2, "the sample before the last one at the cutoff is dropped")
		assert.Equal(t, onDisk, m.costs.samples, "memory equals the file")
	})
}

func TestBootSessionCosts_UnreadLinesAreKeptAndNoticed(t *testing.T) {
	m := bootModel(t)
	global := os.Getenv(config.EnvGlobalDir)
	seedSamples(t, global, costSamples())
	path := filepath.Join(global, usageDirName, "samples.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("garbage\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	m.boot()
	m.Drain()
	m.bootSessionCosts()

	assert.Len(t, m.costs.samples[account.DefaultName], 2, "what loaded is kept")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the file is left as it is")
	var noticed bool
	for _, ev := range m.Drain().Events {
		if n, ok := ev.(Notice); ok && n.Err != nil {
			noticed = true
			assert.ErrorContains(t, n.Err, "samples.jsonl")
		}
	}
	assert.True(t, noticed)
	assert.NotNil(t, m.costs.tracker, "the pass still runs")
}
