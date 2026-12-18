package core

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/log"
)

// landqWorkspace is the served workspace id names and its land queue state,
// loaded from its file. It refuses (and answers req) a workspace the model
// does not serve and one with no repository, whose queue file has no place to
// live. The state's loadErr is the caller's to act on.
func (m *Model) landqWorkspace(op string, id WorkspaceID, req ReqID) (*Workspace, *landqState, bool) {
	ws := m.wsLookup(id)
	if ws == nil || ws.cfg == nil {
		m.refuse(req, 0, fmt.Errorf("%s: workspace %d is not served", op, id))
		return nil, nil, false
	}
	if ws.ctx == nil || ws.ctx.RepoPath == "" {
		m.refuse(req, 0, fmt.Errorf("%s: workspace %s has no repository to land into", op, ws.Label()))
		return nil, nil, false
	}
	return ws, m.landqFor(ws), true
}

// landqMutable is landqWorkspace for a request that changes the queue: it
// also refuses while the queue file did not load, which it leaves as it is.
func (m *Model) landqMutable(op string, id WorkspaceID, req ReqID) (*Workspace, *landqState, bool) {
	ws, st, ok := m.landqWorkspace(op, id, req)
	if !ok {
		return nil, nil, false
	}
	if st.loadErr != "" {
		m.refuse(req, 0, fmt.Errorf("%s: %s is left as it is: %s", op, landq.QueueFile, st.loadErr))
		return nil, nil, false
	}
	return ws, st, true
}

// landqViewOf is ws's LandQueueView: the switch, the queue's own fault, why it
// waits, and every entry with its packet left out (PacketSize stays). entry
// and existed are an add's, retry's or cancel's answer. It copies everything
// it holds, since the Reply leaves the loop.
func landqViewOf(ws *Workspace, st *landqState, entry int64, existed bool) LandQueueView {
	v := LandQueueView{
		On:      ws.cfg != nil && ws.cfg.GetLandQueueEnabled(),
		Err:     st.loadErr,
		Base:    st.base,
		Entry:   entry,
		Existed: existed,
		Actions: slices.Clone(st.actions),
	}
	v.Waiting = landqWaiting(st)
	bare := landq.Queue{Entries: slices.Clone(st.q.Entries)}
	for i := range bare.Entries {
		bare.Entries[i].Packet = nil
	}
	v.Entries = bare.Clone().Entries
	if a, ok := st.q.Active(); ok {
		v.Active = a.ID
	}
	return v
}

// landqWaiting is why the queue waits: the last tick's first wait, else the
// fetch's fault, else the checks file's.
func landqWaiting(st *landqState) string {
	for _, a := range st.actions {
		if a.Kind == landq.ActWait && a.Reason != "" {
			return a.Reason
		}
	}
	if st.fetchErr != "" {
		return st.fetchErr
	}
	return st.cfgErr
}

// SetLandQueue switches the land queue on or off for workspace id
// (Core.SetLandQueue): the switch is written to the workspace's own
// config.json (Settings.LandQueue), as SetWatch writes the watcher's. It
// refuses a workspace the model does not serve, one with no repository and a
// save that fails, which leaves the in-memory switch as it was. Turning it on
// ticks the queue at once.
func (m *Model) SetLandQueue(id WorkspaceID, on bool, req ReqID) {
	ws := m.wsLookup(id)
	if ws == nil || ws.cfg == nil {
		m.refuse(req, 0, fmt.Errorf("set land queue: workspace %d is not served", id))
		return
	}
	if ws.ctx == nil || ws.ctx.RepoPath == "" {
		m.refuse(req, 0, fmt.Errorf("set land queue: workspace %s has no repository to land into", ws.Label()))
		return
	}
	dir := settingsDir(ws)
	if dir == "" {
		m.refuse(req, 0, fmt.Errorf("set land queue: workspace %s has no config dir to write to", ws.Label()))
		return
	}
	var before *bool
	ws.cfg.Mutate(func(c *config.Config) { before, c.LandQueue = c.LandQueue, &on })
	if err := config.SaveConfigTo(ws.cfg, dir); err != nil {
		ws.cfg.Mutate(func(c *config.Config) { c.LandQueue = before })
		m.refuse(req, 0, fmt.Errorf("set land queue: %w", err))
		return
	}
	log.For("core").Info("landq.switch", "workspace", ws.Label(), "on", on)
	if on {
		m.landqKick()
	}
	m.reply(req, Reply{})
}

// ReadLandQueue answers with the queue of workspace id (Core.ReadLandQueue):
// the Reply's LandQueue, at once and whatever the switch says, packets left
// out. A queue file that did not load is the view's Err.
func (m *Model) ReadLandQueue(id WorkspaceID, req ReqID) {
	ws, st, ok := m.landqWorkspace("read land queue", id, req)
	if !ok {
		return
	}
	m.reply(req, Reply{LandQueue: landqViewOf(ws, st, 0, false)})
}

// landqAddChecked is what an add's off-loop git found: the base branch's name
// and why the branch is no good, "" when it is.
type landqAddChecked struct {
	ws  *Workspace
	st  *landqState
	add landq.Add
	req ReqID

	base string
	why  string
}

// AddLandQueue queues a commit in workspace id's land queue
// (Core.AddLandQueue). It refuses while the switch is off and while the queue
// file did not load; the branch is checked off the loop (it is not the base
// branch's name, and git accepts it as one: landqCheckAdd), and its delivery
// adds, saves, ticks the queue and answers with the entry, Existed when the
// commit already held one.
func (m *Model) AddLandQueue(id WorkspaceID, add landq.Add, req ReqID) {
	ws, st, ok := m.landqMutable("add to the land queue", id, req)
	if !ok {
		return
	}
	if !ws.cfg.GetLandQueueEnabled() {
		m.refuse(req, 0, fmt.Errorf("add to the land queue: the land queue is off for workspace %s", ws.Label()))
		return
	}
	configured := ws.cfg.GetBaseBranch()
	repo, ex, base := ws.ctx.RepoPath, m.landqExec(), st.base
	add.Packet = slices.Clone(add.Packet)
	m.spawn(func() any {
		res := landqAddChecked{ws: ws, st: st, add: add, req: req}
		res.base, res.why = landqCheckAdd(repo, configured, base, add.Branch, ex)
		return res
	})
}

// landqCheckAdd is the add's git, off the loop: the base branch's name (known
// from a poll, else resolved as the poll does), and why branch can't be
// queued: it is the base, or git does not accept it as a branch name.
func landqCheckAdd(repo, configured, base, branch string, ex internalexec.Executor) (baseName, why string) {
	if base == "" {
		var err error
		if base, err = landqBaseName(repo, configured, ex); err != nil {
			return "", err.Error()
		}
	}
	if branch == base {
		return base, fmt.Sprintf("branch: %q is the base branch", branch)
	}
	if branch != "" {
		if err := ex.Run(internalexec.GitCommand(context.Background(), repo, "check-ref-format", "refs/heads/"+branch)); err != nil {
			return base, fmt.Sprintf("branch: %q is not a valid branch name", branch)
		}
	}
	return base, ""
}

// deliverLandqAdd finishes an add. It refuses when the workspace is gone, its
// switch went off or its queue file stopped loading while the check ran, and
// otherwise adds, saves (a failed save puts the queue back and refuses),
// ticks the queue and answers.
func (m *Model) deliverLandqAdd(res landqAddChecked) {
	refuse := func(why string) {
		m.refuse(res.req, 0, fmt.Errorf("add to the land queue: %s", why))
	}
	st := m.landqOf(res.ws)
	switch {
	case st == nil || st != res.st:
		refuse("the land queue was switched off, or the workspace is no longer served")
		return
	case res.why != "":
		refuse(res.why)
		return
	case st.loadErr != "":
		refuse(landq.QueueFile + " is left as it is: " + st.loadErr)
		return
	}
	if st.base == "" {
		st.base = res.base
	}
	before := st.q.Clone()
	e, existed, err := st.q.Add(res.add, time.Now())
	if err != nil {
		st.q = before
		refuse(err.Error())
		return
	}
	if existed {
		m.reply(res.req, Reply{LandQueue: landqViewOf(res.ws, st, e.ID, true)})
		return
	}
	if err := m.landqSave(st); err != nil {
		st.q = before
		refuse(err.Error())
		return
	}
	m.landqKick()
	m.reply(res.req, Reply{LandQueue: landqViewOf(res.ws, st, e.ID, false)})
}

// RetryLandQueue puts a stopped entry of workspace id's queue back at the
// front (Core.RetryLandQueue), saves, ticks and answers with the entry.
func (m *Model) RetryLandQueue(id WorkspaceID, entry int64, req ReqID) {
	m.changeLandQueue("retry land queue entry", id, entry, req, func(q *landq.Queue, now time.Time) error {
		return q.Retry(entry, now)
	})
}

// CancelLandQueue cancels an entry of workspace id's queue
// (Core.CancelLandQueue): a queued, conflict or failed one at once, a merging,
// checking or pushing one by asking it to stop (the rule table ends it).
func (m *Model) CancelLandQueue(id WorkspaceID, entry int64, req ReqID) {
	m.changeLandQueue("cancel land queue entry", id, entry, req, func(q *landq.Queue, now time.Time) error {
		return q.Cancel(entry, now)
	})
}

// changeLandQueue is a retry's or cancel's shared body: change the queue, put
// it back when the change or its save fails, otherwise tick and answer.
func (m *Model) changeLandQueue(op string, id WorkspaceID, entry int64, req ReqID, change func(*landq.Queue, time.Time) error) {
	ws, st, ok := m.landqMutable(op, id, req)
	if !ok {
		return
	}
	before := st.q.Clone()
	if err := change(&st.q, time.Now()); err != nil {
		st.q = before
		m.refuse(req, 0, fmt.Errorf("%s: %w", op, err))
		return
	}
	if err := m.landqSave(st); err != nil {
		st.q = before
		m.refuse(req, 0, fmt.Errorf("%s: %w", op, err))
		return
	}
	m.landqKick()
	m.reply(req, Reply{LandQueue: landqViewOf(ws, st, entry, false)})
}
