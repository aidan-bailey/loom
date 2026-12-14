package core

import (
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/session"
)

// idOf returns inst's ID. It names a record, not a position or a moment:
// a hash of the holding workspace's canonical config dir, the title and
// the creation time, so every daemon over one disk derives the same ID. The
// first call caches it by pointer. A hash a still-held instance already
// answers to (two records colliding) probes to the next free value; a
// holder no workspace holds any more gives its ID up, which is how a record
// rebuilt as a new instance (a retried load, a recovery whose title is
// unchanged) takes back its own ID. An instance no served workspace holds
// gets the ID its hash would give, uncached: its workspace is part of it.
func (m *Model) idOf(inst *session.Instance) InstanceID {
	if id, ok := m.ids[inst]; ok {
		return id
	}
	ws := m.holding(inst)
	want := idHash("instance", wsKey(ws), inst.Title, inst.CreatedAt.UTC().Format(time.RFC3339Nano))
	if ws == nil {
		return InstanceID(want)
	}
	if m.ids == nil {
		m.ids = make(map[*session.Instance]InstanceID)
	}
	if m.idHolders == nil {
		m.idHolders = make(map[InstanceID]*session.Instance)
	}
	id := InstanceID(probe(want, func(v uint64) bool {
		holder, ok := m.idHolders[InstanceID(v)]
		switch {
		case !ok || holder == inst:
			return false
		case m.holding(holder) != nil:
			return true
		}
		delete(m.ids, holder)
		delete(m.idHolders, InstanceID(v))
		return false
	}))
	m.ids[inst], m.idHolders[id] = id, inst
	return id
}

// lookup resolves id to its instance and the served workspace holding it,
// or nil, nil when none holds it. It runs on every pane event (PaneOutput,
// PaneQuiet), so it walks the workspaces directly rather than through
// Loaded, which allocates.
func (m *Model) lookup(id InstanceID) (*session.Instance, *Workspace) {
	if id == 0 {
		return nil, nil
	}
	find := func(ws *Workspace) *session.Instance {
		for _, inst := range ws.insts {
			if m.ids[inst] == id {
				return inst
			}
		}
		return nil
	}
	for _, ws := range m.workspaces {
		if inst := find(ws); inst != nil {
			return inst, ws
		}
	}
	return nil, nil
}

// viewOf copies inst's state into a view, under the instance's own locks.
func (m *Model) viewOf(inst *session.Instance) InstanceView {
	pane := inst.Pane()
	v := InstanceView{
		ID:                  m.idOf(inst),
		Title:               inst.Title,
		CreatedAt:           inst.CreatedAt,
		RepoPath:            inst.Path,
		WorktreePath:        inst.GetWorktreePath(),
		Branch:              inst.GetBranch(),
		TmuxSession:         pane.TmuxSessionName(),
		SessionProgram:      pane.SessionProgram(),
		Program:             inst.Program(),
		Status:              inst.GetStatus(),
		StatusSince:         inst.StatusSince(),
		WaitReason:          inst.WaitReason(),
		WaitDetail:          inst.WaitDetail(),
		Asks:                m.asksOf(inst),
		Subagents:           slices.Clone(inst.Subagents()),
		GitHub:              inst.GitHubState(),
		Issue:               inst.IssueNumber(),
		Account:             inst.Account(),
		CreatedBy:           inst.CreatedBy(),
		HeadroomProxy:       inst.HeadroomProxy(),
		CacheTTL1h:          inst.CacheTTL1h(),
		IsWorkspaceTerminal: inst.IsWorkspaceTerminal,
		Started:             inst.Started(),
	}
	if gw, err := inst.GetGitWorktree(); err == nil && gw != nil {
		v.WorktreeRepoPath = gw.GetRepoPath()
	}
	v.Conversation, v.TranscriptPath = inst.ClaudeSession()
	_, _, v.StatusReported = inst.ClaudeStatus()
	if entry, ok := m.rosterEntryFor(inst); ok {
		v.RemoteSession = entry.RemoteSession
	}
	v.LastMessage, v.HasLastMessage = inst.LastMessage()
	if v.HasLastMessage {
		v.Verdict, v.VerdictGist, v.VerdictStop, v.VerdictPending = m.verdictOf(inst)
	}
	v.Undelivered = m.undeliveredOf(inst, v.ID)
	v.Flows = m.flowSummaries(v.ID)
	v.Usage = m.usageOf(v.ID)
	v.Interrupted = m.interruptedAt(inst)
	if screen, changed := inst.Mockup(); screen != "" {
		start := inst.TurnStart()
		v.Mockup = MockupView{Screen: screen, Changed: changed, Fresh: !start.IsZero() && !changed.Before(start)}
	}
	if d := inst.GetDiffStats(); d != nil {
		v.Diff, v.HasDiff = *d, true
	}
	v.Ahead, v.Behind, v.ParityKnown = inst.Parity()
	v.Head, _ = inst.Head()
	v.Push = m.pushViewOf(inst)
	return v
}

// viewsWS returns ws's instances as views, in display order (a fresh slice).
// The TUI seeds a new slot's store with it; afterwards ViewsChanged keeps
// the store current. ws must be loaded: the IDs it assigns to a workspace
// that isn't are pruned by the next publish, and its instances get new
// ones if it loads later.
func (m *Model) viewsWS(ws *Workspace) []InstanceView {
	if ws == nil {
		return nil
	}
	out := make([]InstanceView, len(ws.insts))
	for i, inst := range ws.insts {
		out[i] = m.viewOf(inst)
	}
	return out
}

// View returns the view of the instance id, which a served workspace must
// hold (false otherwise).
func (m *Model) View(id InstanceID) (InstanceView, bool) {
	inst, _ := m.lookup(id)
	if inst == nil {
		return InstanceView{}, false
	}
	return m.viewOf(inst), true
}

// publishViews builds every served workspace's views and returns a
// ViewsChanged for each whose views differ from the last published ones
// (always for a workspace not published before). It then forgets the
// published views of workspaces no longer served and the IDs of instances
// no served workspace holds.
func (m *Model) publishViews() []Event {
	var events []Event
	next := make(map[*Workspace][]InstanceView, len(m.published))
	live := make(map[*session.Instance]bool, len(m.ids))
	for _, ws := range m.workspaces {
		views := make([]InstanceView, len(ws.insts))
		for i, inst := range ws.insts {
			live[inst] = true
			views[i] = m.viewOf(inst)
		}
		next[ws] = views
		if prev, ok := m.published[ws]; !ok || !reflect.DeepEqual(prev, views) {
			// The event gets its own copy: the TUI keeps it as its store, which
			// must not alias the copy the next publish compares against.
			events = append(events, ViewsChanged{WS: m.wsIDOf(ws), Views: cloneViews(views)})
		}
	}
	m.published = next
	for inst, id := range m.ids {
		if !live[inst] {
			delete(m.ids, inst)
			delete(m.idHolders, id)
			delete(m.flows, id)
			delete(m.failedSends, id)
		}
	}
	return events
}

// cloneViews deep-copies views: the slice and each view's Subagents, Asks,
// Undelivered, Flows and Usage, the fields that refer to shared memory. Its
// other reference fields (strings, Diff.Error, StatusSince's location) are
// immutable.
func cloneViews(views []InstanceView) []InstanceView {
	out := slices.Clone(views)
	for i := range out {
		out[i].Subagents = slices.Clone(out[i].Subagents)
		out[i].Asks = cloneAsks(out[i].Asks)
		out[i].Undelivered = slices.Clone(out[i].Undelivered)
		out[i].Flows = cloneFlows(out[i].Flows)
		out[i].Usage = cloneUsage(out[i].Usage)
	}
	return out
}

// cloneFlows deep-copies flows: the slice, each flow's open question with
// its Paths and Options, its discussion thread, its card with its slices and
// map, and its pipeline record (with its Stories) and the two engines' Seen,
// which a clone's holder must not share with the model's summaries.
func cloneFlows(flows []FlowSummary) []FlowSummary {
	out := slices.Clone(flows)
	for i := range out {
		if q := out[i].OpenQuestion; q != nil {
			c := *q
			c.Paths, c.Options = slices.Clone(q.Paths), slices.Clone(q.Options)
			out[i].OpenQuestion = &c
		}
		if th := out[i].Thread; th != nil {
			out[i].Thread = slices.Clone(th)
			for j := range out[i].Thread {
				out[i].Thread[j].Options = slices.Clone(th[j].Options)
			}
		}
		if c := out[i].Card; c != nil {
			d := *c
			d.Paths, d.Words, d.Options, d.Meanings = slices.Clone(c.Paths), slices.Clone(c.Words), slices.Clone(c.Options), maps.Clone(c.Meanings)
			if c.Thread != nil {
				d.Thread = slices.Clone(c.Thread)
				for j := range d.Thread {
					d.Thread[j].Options = slices.Clone(c.Thread[j].Options)
				}
			}
			out[i].Card = &d
		}
		if r := out[i].Pipeline; r != nil {
			c := *r
			c.Stories = slices.Clone(r.Stories)
			out[i].Pipeline = &c
		}
		if s := out[i].PipelineDraft; s != nil {
			c := *s
			out[i].PipelineDraft = &c
		}
		if s := out[i].PipelineRun; s != nil {
			c := *s
			out[i].PipelineRun = &c
		}
	}
	return out
}

// syncEvents publishes the workspace views that changed (WorkspacesChanged,
// first), then the model, account and GitHub views that changed
// (publishState), then the instance views that changed (ViewsChanged), and
// returns them ahead of every other event produced since the last call,
// which it forgets. It leaves the jobs: the loop starts those after every
// step.
func (m *Model) syncEvents() []Event {
	published := m.publishWorkspaces()
	published = append(published, m.publishState()...)
	published = append(published, m.publishViews()...)
	events := m.out.Events
	m.out.Events = nil
	return append(published, events...)
}

// Sync is syncEvents plus the jobs queued since the last call: everything
// the model produced, for a caller that runs its jobs itself (core's own
// tests; until stage 1E, the TUI). The loop (Loop.Sync) uses syncEvents.
func (m *Model) Sync() Out {
	return Out{Events: m.syncEvents(), Jobs: m.takeJobs()}
}
