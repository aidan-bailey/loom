package core

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/costs"
	"github.com/aidan-bailey/loom/session/transcript"
)

// The cost pass (ADEVT-564): every costsInterval a gated job prices every
// Claude session's transcripts (session/costs, read incrementally) and
// estimates its share of its account's plan windows from the stored usage
// samples, the live sessions' spend and the ledger of killed sessions'
// spend. viewOf publishes the result as InstanceView.Usage. The estimate is
// a function of the files alone (samples.jsonl, ended.jsonl and the
// transcripts), never of a total kept only in memory, so a daemon restart
// leaves it unchanged.

// costsInterval is the cost pass's cadence.
const costsInterval = 30 * time.Second

// costsKeep is how far back boot's compaction keeps the samples and the
// ledger at least, whatever the sessions' ages.
const costsKeep = 90 * 24 * time.Hour

// loadPrices reads the price table; a test swaps it.
var loadPrices = costs.LoadPrices

// usageDirName is the store's folder under the global dir.
const usageDirName = "usage"

// costState is the model's half of the cost pass. Loop-goroutine only.
type costState struct {
	// store is <global dir>/usage; zero (nothing persisted) when the global
	// dir can't be resolved.
	store costs.Store
	// samples is each account's usage samples, sorted by time: the file's
	// at boot, and every probe round's since (deliverUsage).
	samples map[string][]costs.Sample
	// tracker is the incremental readers and the ledger; nil while a pass
	// holds it, and before boot (bootSessionCosts).
	tracker *costTracker
	// results is each session's last figures, by ID.
	results map[InstanceID]costs.SessionUsage
	// ended is the killed sessions waiting for the next pass to settle
	// their spend into the ledger.
	ended []endedSession
}

// endedSession is a killed session the next pass records in ended.jsonl.
type endedSession struct {
	id      InstanceID
	account string
	title   string
	inst    *session.Instance // for ChatDir alone, when no pass read it
}

// costTracker is what the pass keeps between runs. Only the job holding it
// touches it: costs.File is not safe for concurrent use.
type costTracker struct {
	prices costs.Prices
	// files is each transcript's reader, by path.
	files map[string]*costs.File
	// insts is each session's chat dir and last file list, by ID.
	insts map[InstanceID]*trackedSession
	// ledger is killed sessions' spend per account, sorted by time: the
	// points ended.jsonl holds.
	ledger map[string][]costs.Spend
}

// trackedSession is one session's place in the tracker.
type trackedSession struct {
	dir   string   // its chat dir, cached once found
	files []string // its transcripts at the last pass, in Paths order
}

// costInput is one session a pass prices, captured on the loop.
type costInput struct {
	id   InstanceID
	inst *session.Instance // for ChatDir alone, which reads under the instance's locks
	acct string            // its account's name, account.DefaultName for ""
}

// costResult is a pass's result: the tracker coming back, and the figures.
type costResult struct {
	tracker *costTracker
	results map[InstanceID]costs.SessionUsage
}

func newCostState() *costState {
	return &costState{samples: map[string][]costs.Sample{}, results: map[InstanceID]costs.SessionUsage{}}
}

func newCostTracker(prices costs.Prices, ended []costs.Ended) *costTracker {
	t := &costTracker{prices: prices, files: map[string]*costs.File{}, insts: map[InstanceID]*trackedSession{}, ledger: map[string][]costs.Spend{}}
	for _, e := range ended {
		t.ledger[e.Account] = append(t.ledger[e.Account], e.Spend...)
	}
	for acct, spend := range t.ledger {
		sort.SliceStable(spend, func(i, j int) bool { return spend[i].At.Before(spend[j].At) })
		t.ledger[acct] = spend
	}
	return t
}

// accountName is inst's account as the usage block names it.
func accountName(inst *session.Instance) string {
	if a := inst.Account(); a != "" {
		return a
	}
	return account.DefaultName
}

// sampleOf is a probe's result as the store keeps it.
func sampleOf(u account.Usage) costs.Sample {
	return costs.Sample{At: u.At, Available: u.Available, FiveHour: u.FiveHour, SevenDay: u.SevenDay}
}

// bootSessionCosts readies the cost pass: it resolves the store, loads the
// samples and the ledger, compacts them, and builds the tracker. A file
// with lines it can't read keeps what loaded, is left as it is (no
// compaction) and a Notice says so. Boot calls it after bootAttention, once
// every workspace has loaded and before anything can append. A price table
// that fails to parse leaves no tracker: no session gets figures, though the
// probes still persist their samples.
func (m *Model) bootSessionCosts() {
	c := m.costs
	dir, dirErr := config.GetGlobalConfigDir()
	if dirErr != nil {
		log.For("core").Error("costs.no_global_dir", "err", dirErr)
	} else {
		c.store = costs.Store{Dir: filepath.Join(dir, usageDirName)}
	}
	prices, err := loadPrices()
	if err != nil {
		log.For("core").Error("costs.prices_failed", "err", err)
		m.notifyErr(fmt.Errorf("session costs: the price table could not be read: %w; no session is priced", err))
		return
	}
	if dirErr != nil {
		c.tracker = newCostTracker(prices, nil)
		return
	}

	samples, ended, ok := m.loadCostStore()
	if ok {
		if cutoff, known := m.costsCutoff(time.Now()); known {
			if err := c.store.Compact(cutoff); err != nil {
				log.For("core").Error("costs.compact_failed", "dir", c.store.Dir, "err", err)
			} else {
				samples, ended, _ = m.loadCostStore()
			}
		}
	}
	c.samples = samples
	c.tracker = newCostTracker(prices, ended)
}

// loadCostStore loads the samples and the ledger, reporting false when
// either left lines unread (it logs and notices each).
func (m *Model) loadCostStore() (map[string][]costs.Sample, []costs.Ended, bool) {
	c := m.costs
	ok := true
	samples, err := c.store.LoadSamples()
	if err != nil {
		ok = false
		m.costLoadFailed("samples.jsonl", err)
	}
	if samples == nil {
		samples = map[string][]costs.Sample{}
	}
	ended, err := c.store.LoadEnded()
	if err != nil {
		ok = false
		m.costLoadFailed("ended.jsonl", err)
	}
	return samples, ended, ok
}

func (m *Model) costLoadFailed(name string, err error) {
	log.For("core").Error("costs.load_failed", "file", filepath.Join(m.costs.store.Dir, name), "unread_lines", errors.Is(err, costs.ErrUnreadLines), "err", err)
	m.notifyErr(fmt.Errorf("session costs: %s could not be read in full: %w; it is left as it is", name, err))
}

// costsCutoff is the compaction's cutoff: costsKeep before now, or the
// oldest CreatedAt of every instance the model holds when that is earlier.
// It reports false while a served workspace failed to load, or the
// registry did (Options.RegistryErr), since those sessions' ages are
// unknown.
func (m *Model) costsCutoff(now time.Time) (time.Time, bool) {
	if m.registryErr != nil {
		log.For("core").Warn("costs.compact_skipped", "why", "the workspace registry did not load", "err", m.registryErr)
		return time.Time{}, false
	}
	cutoff := now.Add(-costsKeep)
	for _, ws := range m.workspaces {
		if ws.loadErr != nil {
			return time.Time{}, false
		}
		for _, inst := range ws.insts {
			if inst.CreatedAt.Before(cutoff) {
				cutoff = inst.CreatedAt
			}
		}
	}
	return cutoff, true
}

// claudeRunning reports whether any served session that is no workspace
// terminal runs a Claude program and is neither Paused nor Recoverable:
// its spend needs the usage samples around it.
func (m *Model) claudeRunning() bool {
	for _, ws := range m.workspaces {
		for _, inst := range ws.insts {
			if inst.IsWorkspaceTerminal || !session.IsClaudeProgram(inst.Program()) {
				continue
			}
			if st := inst.GetStatus(); st != session.Paused && st != session.Recoverable {
				return true
			}
		}
	}
	return false
}

// costInputs is every served session the pass prices: Claude, no
// workspace terminal, not Recoverable.
func (m *Model) costInputs() []costInput {
	var out []costInput
	for _, ws := range m.workspaces {
		for _, inst := range ws.insts {
			if inst.IsWorkspaceTerminal || !session.IsClaudeProgram(inst.Program()) || inst.GetStatus() == session.Recoverable {
				continue
			}
			out = append(out, costInput{id: m.idOf(inst), inst: inst, acct: accountName(inst)})
		}
	}
	return out
}

// maybeSessionCosts dispatches a cost pass when gateCosts is due, no pass
// holds the tracker, and there is a Claude session to price or a killed one
// to settle. Loop goroutine only.
func (m *Model) maybeSessionCosts() bool {
	return m.dispatchGated(gateCosts, time.Now(), func() Job {
		c := m.costs
		if c.tracker == nil {
			return nil
		}
		insts := m.costInputs()
		// A killed session's spend is bucketed by its account's sample
		// times, so it waits while a probe is out: that probe's sample may
		// be stamped before the kill and must be a boundary.
		ended, held := c.ended, []endedSession(nil)
		if m.gate(gateUsage).inFlight {
			ended, held = nil, c.ended
		}
		if len(insts) == 0 && len(ended) == 0 {
			return nil
		}
		// deliverUsage never changes a sample in place (appendSample): a
		// slice capped at its length is the job's own without a copy.
		samples := make(map[string][]costs.Sample, len(c.samples))
		for acct, list := range c.samples {
			samples[acct] = list[:len(list):len(list)]
		}
		c.ended = held
		tracker := c.tracker
		c.tracker = nil
		return costPassJob(c.store, tracker, insts, samples, ended, slices.Clone(held), maps.Clone(c.results), time.Now)
	})
}

// costPassJob settles the killed sessions into the ledger, prices every
// session, splits each account's plan windows across its sessions, and
// hands the tracker back. held is the killed sessions still waiting to be
// settled (a probe is out): the tracker keeps their files, and their spend
// counts in this pass's totals for no one, as the ledger's will; prev is a
// copy of the last pass's results.
func costPassJob(store costs.Store, t *costTracker, insts []costInput, samples map[string][]costs.Sample, ended, held []endedSession, prev map[InstanceID]costs.SessionUsage, now func() time.Time) Job {
	return func() any {
		at := now()
		for _, e := range ended {
			t.settle(store, e, sampleTimes(samples[e.account]), at)
		}
		gone := make(map[string][]costs.Spend, len(t.ledger))
		for acct, ledger := range t.ledger {
			gone[acct] = ledger
		}
		keep := make(map[InstanceID]bool, len(held))
		for _, e := range held {
			keep[e.id] = true
			if spend := t.spendOf(e); len(spend) > 0 {
				gone[e.account] = append(slices.Clone(gone[e.account]), spend...)
			}
		}

		usage := make(map[InstanceID]costs.SessionUsage, len(insts))
		spend := map[string]map[InstanceID][]costs.Spend{}
		seen := make(map[InstanceID]bool, len(insts))
		for _, in := range insts {
			seen[in.id] = true
			u, s, ok := t.price(in)
			if !ok {
				continue
			}
			usage[in.id] = u
			if spend[in.acct] == nil {
				spend[in.acct] = map[InstanceID][]costs.Spend{}
			}
			spend[in.acct][in.id] = s
		}
		for id := range t.insts {
			if !seen[id] && !keep[id] {
				t.forget(id)
			}
		}

		for acct, sessions := range spend {
			list := samples[acct]
			if len(list) == 0 || !list[len(list)-1].Available {
				continue
			}
			for id, p := range costs.SplitPlan(list, sessions, gone[acct]) {
				u := usage[id]
				u.Plan = &p
				usage[id] = u
			}
		}

		for id, u := range usage {
			u.At = at
			if p, ok := prev[id]; ok && sameFigures(p, u) {
				u.At = p.At
			}
			usage[id] = u
		}
		return costResult{tracker: t, results: usage}
	}
}

// sampleTimes is samples' times, in their order.
func sampleTimes(samples []costs.Sample) []time.Time {
	out := make([]time.Time, len(samples))
	for i, s := range samples {
		out[i] = s.At
	}
	return out
}

// appendSample adds s to list, kept sorted by time. A sample that is not the
// latest gets a new slice, so a pass's capped view of list never sees an
// element change.
func appendSample(list []costs.Sample, s costs.Sample) []costs.Sample {
	if n := len(list); n == 0 || s.At.After(list[n-1].At) {
		return append(list, s)
	}
	out := append(slices.Clone(list), s)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// sameFigures reports whether a and b differ in nothing but At.
func sameFigures(a, b costs.SessionUsage) bool {
	a.At, b.At = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

// price reads what in's transcripts appended and sums its figures, with
// its spend for the plan split. It reports false, giving the session no
// figures this pass, when its chat dir can't be found or has no
// conversation yet, or any of its files fails to read.
func (t *costTracker) price(in costInput) (costs.SessionUsage, []costs.Spend, bool) {
	ts := t.insts[in.id]
	if ts == nil {
		ts = &trackedSession{}
		t.insts[in.id] = ts
	}
	if ts.dir == "" {
		dir, err := in.inst.ChatDir()
		if err != nil {
			log.For("core").Debug("costs.chat_dir_failed", "instance", in.inst.Title, "err", err)
			return costs.SessionUsage{}, nil, false
		}
		if dir == "" {
			return costs.SessionUsage{}, nil, false
		}
		ts.dir = dir
	}
	conversations, agents, err := transcript.Paths(ts.dir)
	if err != nil {
		// Look the dir up again next pass: it may have moved.
		log.For("core").Warn("costs.list_failed", "instance", in.inst.Title, "dir", ts.dir, "err", err)
		ts.dir = ""
		return costs.SessionUsage{}, nil, false
	}
	var paths []string
	for _, c := range conversations {
		paths = append(paths, c)
		paths = append(paths, agents[c]...)
	}
	old := ts.files
	ts.files = paths
	t.release(old)
	if len(conversations) == 0 {
		return costs.SessionUsage{}, nil, false
	}

	figures := make([]costs.FileFigures, 0, len(paths))
	failed := false
	for _, p := range paths {
		f := t.files[p]
		if f == nil {
			f = &costs.File{}
			t.files[p] = f
		}
		if err := f.Update(p); err != nil {
			log.For("core").Warn("costs.read_failed", "instance", in.inst.Title, "path", p, "err", err)
			failed = true
			continue
		}
		figures = append(figures, f.Figures(t.prices))
	}
	if failed {
		return costs.SessionUsage{}, nil, false
	}
	u, spend := costs.Summarize(in.acct, figures)
	return u, spend, true
}

// spendOf is held killed session e's spend as its readers have it, read up
// to date; none when the tracker never priced it.
func (t *costTracker) spendOf(e endedSession) []costs.Spend {
	ts := t.insts[e.id]
	if ts == nil {
		return nil
	}
	figures := make([]costs.FileFigures, 0, len(ts.files))
	for _, p := range ts.files {
		if f := t.files[p]; f != nil {
			if err := f.Update(p); err != nil {
				log.For("core").Debug("costs.ended_read_failed", "instance", e.title, "path", p, "err", err)
			}
			figures = append(figures, f.Figures(t.prices))
		}
	}
	_, spend := costs.Summarize(e.account, figures)
	return spend
}

// settle records killed session e's spend: its files read once more (a
// file that fails keeps what was read before; a session no pass read yet is
// read from its chat dir, if that still answers), bucketed by boundaries (its
// account's sample times, costs.Bucket), appended to ended.jsonl and added
// to the account's ledger. A session whose chat dir no longer answers has
// nothing to settle.
func (t *costTracker) settle(store costs.Store, e endedSession, boundaries []time.Time, at time.Time) {
	if t.insts[e.id] == nil && e.inst != nil {
		// Killed before any pass read it: read it now, as far as its files
		// still can be.
		t.price(costInput{id: e.id, inst: e.inst, acct: e.account})
	}
	if t.insts[e.id] == nil {
		return
	}
	spend := t.spendOf(e)
	t.forget(e.id)
	points := costs.Bucket(spend, boundaries)
	if len(points) == 0 {
		return
	}
	if store.Dir != "" {
		if err := store.AppendEnded(costs.Ended{Account: e.account, Session: int64(e.id), Title: e.title, At: at, Spend: points}); err != nil {
			log.For("core").Error("costs.ledger_append_failed", "instance", e.title, "err", err)
		}
	}
	ledger := append(t.ledger[e.account], points...)
	sort.SliceStable(ledger, func(i, j int) bool { return ledger[i].At.Before(ledger[j].At) })
	t.ledger[e.account] = ledger
}

// forget drops session id and the readers of its files no other session
// lists.
func (t *costTracker) forget(id InstanceID) {
	ts := t.insts[id]
	if ts == nil {
		return
	}
	delete(t.insts, id)
	t.release(ts.files)
}

// release drops the readers of paths that no tracked session lists.
func (t *costTracker) release(paths []string) {
	if len(paths) == 0 {
		return
	}
	listed := map[string]bool{}
	for _, ts := range t.insts {
		for _, p := range ts.files {
			listed[p] = true
		}
	}
	for _, p := range paths {
		if !listed[p] {
			delete(t.files, p)
		}
	}
}

// deliverSessionCosts takes the tracker back and the pass's figures,
// telling clients only when some session's figures changed: unchanged
// figures keep their At, so an idle fleet publishes nothing.
func (m *Model) deliverSessionCosts(r costResult) {
	c := m.costs
	c.tracker = r.tracker
	changed := len(c.results) != len(r.results)
	if !changed {
		for id, u := range r.results {
			if prev, ok := c.results[id]; !ok || !reflect.DeepEqual(prev, u) {
				changed = true
				break
			}
		}
	}
	c.results = r.results
	if changed {
		m.emit(InstancesChanged{})
	}
}

// endCosts queues killed session inst's spend for the ledger when it is a
// Claude session and no workspace terminal, so its share stays out of the
// survivors' (settle records nothing for one the tracker never read), asks
// for a pass, and reports whether it queued it. Nothing is queued before
// the cost pass booted, or when it never can run (no tracker, none in
// flight). Called by deliverKill before the instance leaves the model, which
// then dispatches the pass.
func (m *Model) endCosts(inst *session.Instance) bool {
	c := m.costs
	if inst.IsWorkspaceTerminal || !session.IsClaudeProgram(inst.Program()) {
		return false
	}
	if c.tracker == nil && !m.gate(gateCosts).inFlight {
		return false
	}
	id := m.idOf(inst)
	delete(c.results, id)
	c.ended = append(c.ended, endedSession{id: id, account: accountName(inst), title: inst.Title, inst: inst})
	m.gate(gateCosts).request()
	return true
}

// usageOf is session id's figures for its view, a copy; nil when it has
// none.
func (m *Model) usageOf(id InstanceID) *costs.SessionUsage {
	if m.costs == nil {
		return nil
	}
	u, ok := m.costs.results[id]
	if !ok {
		return nil
	}
	return cloneUsage(&u)
}

// cloneUsage deep-copies u: its slices and each model's prices, and its
// plan.
func cloneUsage(u *costs.SessionUsage) *costs.SessionUsage {
	if u == nil {
		return nil
	}
	out := *u
	out.Unpriced = slices.Clone(u.Unpriced)
	if u.ByModel != nil {
		out.ByModel = make([]costs.ModelUsage, len(u.ByModel))
		for i, mu := range u.ByModel {
			mu.USD = clonePtr(mu.USD)
			mu.USDThinking = clonePtr(mu.USDThinking)
			out.ByModel[i] = mu
		}
	}
	if u.Plan != nil {
		p := costs.Plan{FiveHour: clonePtr(u.Plan.FiveHour), SevenDay: clonePtr(u.Plan.SevenDay)}
		out.Plan = &p
	}
	return &out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
