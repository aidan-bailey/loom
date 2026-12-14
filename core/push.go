package core

import (
	"fmt"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
)

// The pusher pushes a session's branch to origin when its head moves, in a
// workspace whose push_on_commit is on, and on demand (Push, "push now"):
// a plain push of the branch's committed tip (git.PushBranch), never a
// commit, a force or the workspace's base branch. Each session has at most
// one push in flight; its state lives in memory only, so after a daemon
// restart the first tick pushes every eligible session again, which is a
// no-op for a head origin already has.

// maxAutoPushes bounds the automatic pushes in flight model-wide: after a
// daemon restart every session's pushed head is unknown, and each push
// opens a connection to the remote.
const maxAutoPushes = 4

// pushBackoff is how long an automatic push waits after failures
// consecutive failures on the same head: 30 s, doubling, at most 30 min.
func pushBackoff(failures int) time.Duration {
	const first, most = 30 * time.Second, 30 * time.Minute
	d := first
	for i := 1; i < failures && d < most; i++ {
		d *= 2
	}
	return min(d, most)
}

// pushState is one session's push state. Loop-goroutine only.
type pushState struct {
	// id is the session's ID while a workspace held it, for answering a
	// push now after it left.
	id InstanceID
	// auto is whether the session's workspace has push_on_commit on, as
	// the last maybePush or Push read it.
	auto bool
	// inFlight is set while a push job runs; manual when that job is a
	// push now's, which the automatic cap leaves out.
	inFlight, manual bool
	// head is the full SHA last pushed and at when, "" before the first
	// push since the daemon started.
	head string
	at   time.Time
	// tried and read are the heads the last delivered attempt answered
	// for: the one the model knew when it started the job and the tip the
	// job read. They differ when the branch moved after the model's last
	// read, as a paused session's does (its head is read once), and either
	// counts as done by a success or backing off after a failure.
	tried, read string
	// err is the latest attempt's error, "" once a push succeeds; errAt is
	// when, failures the consecutive failures and retryAt when an
	// automatic retry of the heads it answered for is due.
	err      string
	errAt    time.Time
	failures int
	retryAt  time.Time
	// wanted is set by a push now that waits for the push in flight, and
	// waiting holds the requests to answer with the fresh push that
	// follows it.
	wanted  bool
	waiting []ReqID
}

// pushResult is a push job's result: what it pushed (Branch always, Head
// once the tip was read) or why it failed. manual is a push now's, which
// answers reqs; tried is the head the model knew when it started the job.
type pushResult struct {
	inst   *session.Instance
	id     InstanceID
	pushed git.Pushed
	err    error
	manual bool
	reqs   []ReqID
	tried  string
}

// pushNow is the pusher's clock.
func (m *Model) pushNow() time.Time {
	if m.pushClock != nil {
		return m.pushClock()
	}
	return time.Now()
}

// pushStateOf returns inst's push state, making it, with auto read from
// ws's push_on_commit (a nil config is off).
func (m *Model) pushStateOf(inst *session.Instance, ws *Workspace) *pushState {
	if m.pushes == nil {
		m.pushes = make(map[*session.Instance]*pushState)
	}
	st := m.pushes[inst]
	if st == nil {
		st = &pushState{id: m.idOf(inst)}
		m.pushes[inst] = st
	}
	st.auto = ws.cfg != nil && ws.cfg.GetPushOnCommit()
	return st
}

// maybePush starts the automatic pushes that are due, up to maxAutoPushes
// in flight, and drops the state of every session no loaded workspace
// holds, answering any push now still waiting on it. It runs on every
// health tick's delivery and after every push's.
func (m *Model) maybePush() {
	held := make(map[*session.Instance]bool)
	for _, ws := range m.Loaded() {
		for _, inst := range ws.instances() {
			if !inst.IsWorkspaceTerminal {
				held[inst] = true
				m.pushStateOf(inst, ws)
			}
		}
	}
	inFlight := 0
	for inst, st := range m.pushes {
		if !held[inst] {
			m.refuseWaiting(st, st.id, ErrNoSession)
			delete(m.pushes, inst)
			continue
		}
		if st.inFlight && !st.manual {
			inFlight++
		}
	}
	now := m.pushNow()
	for _, ws := range m.Loaded() {
		for _, inst := range ws.instances() {
			if inFlight >= maxAutoPushes {
				return
			}
			if st := m.pushes[inst]; st != nil && autoPushDue(inst, st, now) {
				m.startPush(inst, ws, st, false)
				inFlight++
			}
		}
	}
}

// autoPushDue reports whether inst's head should be pushed now: it is
// started, not busy or Recoverable (Paused is fine), its head is known and
// not yet pushed, it has commits of its own, nothing of it is in flight,
// and the last attempt did not answer for that head already: one that
// worked covered it, one that failed backs off.
func autoPushDue(inst *session.Instance, st *pushState, now time.Time) bool {
	if !st.auto || st.inFlight || inst.IsWorkspaceTerminal || !inst.Started() {
		return false
	}
	switch inst.GetStatus() {
	case session.Loading, session.Deleting, session.Recoverable:
		return false
	}
	head, ok := inst.Head()
	if !ok || head == "" || head == st.head {
		return false
	}
	gw, err := inst.GetGitWorktree()
	if err != nil || gw == nil || head == gw.GetBaseCommitSHA() {
		return false
	}
	if head != st.tried && head != st.read {
		return true
	}
	return st.err != "" && !now.Before(st.retryAt)
}

// startPush queues inst's push: a push now's (manual) as a request's job,
// answering every request waiting, an automatic one in the background. The
// job captures the repository, branch and configured base here and reads
// the branch's tip itself, so a push now pushes the current head.
func (m *Model) startPush(inst *session.Instance, ws *Workspace, st *pushState, manual bool) {
	gw, err := inst.GetGitWorktree()
	if err != nil || gw == nil {
		return
	}
	repo, branch := gw.GetRepoPath(), gw.GetBranchName()
	base := ""
	if ws.cfg != nil {
		base = ws.cfg.GetBaseBranch()
	}
	r := pushResult{inst: inst, id: m.idOf(inst), manual: manual, reqs: st.waiting}
	r.tried, _ = inst.Head()
	st.waiting, st.wanted = nil, false
	st.inFlight, st.manual = true, manual
	job := func() any {
		r.pushed, r.err = git.PushBranch(repo, branch, base, nil)
		return r
	}
	if manual {
		m.spawn(job)
	} else {
		m.spawnBackground(job)
	}
}

// Push pushes the session id's branch now (push now): its committed tip, to
// origin, whether or not push_on_commit is on and past any backoff. A push
// in flight is waited for, then one fresh push answers every request
// waiting. The Reply carries what was pushed (Pushed) or the failure, which
// is a notice too. Refused for a workspace terminal, a busy session
// (precondition) and one with no worktree.
func (m *Model) Push(id InstanceID, req ReqID) {
	inst, ws, ok := m.admit(opPush, id, req)
	if !ok {
		return
	}
	if gw, err := inst.GetGitWorktree(); err != nil || gw == nil {
		m.refuse(req, id, fmt.Errorf("push: %s has no worktree", inst.Title))
		return
	}
	st := m.pushStateOf(inst, ws)
	st.waiting = append(st.waiting, req)
	st.wanted = true
	if !st.inFlight {
		m.startPush(inst, ws, st, true)
	}
}

// deliverPush records a push's outcome in its session's state, answers the
// requests a push now carried (a failure is a notice too; a success
// expedites the GitHub poll so the PR badge follows), runs the push now
// that waited for it, and starts whatever automatic push is due, a head
// that moved during this push included. An automatic failure is only
// logged: the session object carries it.
func (m *Model) deliverPush(r pushResult) {
	now := m.pushNow()
	st := m.pushes[r.inst]
	if st != nil {
		st.inFlight, st.manual = false, false
		st.tried, st.read = r.tried, r.pushed.Head
		if r.err == nil {
			st.head, st.at = r.pushed.Head, now
			st.err, st.errAt, st.failures, st.retryAt = "", time.Time{}, 0, time.Time{}
		} else {
			st.err, st.errAt = r.err.Error(), now
			st.failures++
			st.retryAt = now.Add(pushBackoff(st.failures))
		}
	}
	if r.manual {
		pushed := r.pushed
		if r.err != nil {
			pushed = git.Pushed{}
		}
		for _, req := range r.reqs {
			m.causedBy(req, func() { m.notifyErr(r.err) })
			m.reply(req, Reply{ID: r.id, Err: r.err, Pushed: pushed})
		}
		if r.err == nil {
			m.ExpediteGitHub()
		}
	} else if r.err != nil {
		log.For("core").Info("push.failed", "instance", r.inst.Title, "err", r.err.Error())
	}
	// A push now waiting on a session no workspace holds any more is
	// answered by maybePush, which drops its state.
	if ws := m.holding(r.inst); st != nil && st.wanted && ws != nil {
		if err := precondition(opPush, r.inst); err != nil {
			m.refuseWaiting(st, r.id, err)
		} else {
			m.startPush(r.inst, ws, st, true)
		}
	}
	m.maybePush()
}

// refuseWaiting answers every push now waiting on st with err.
func (m *Model) refuseWaiting(st *pushState, id InstanceID, err error) {
	for _, req := range st.waiting {
		m.refuse(req, id, err)
	}
	st.waiting, st.wanted = nil, false
}

// pushViewOf is inst's push state for its view; zero before the pusher
// first saw it.
func (m *Model) pushViewOf(inst *session.Instance) PushView {
	st := m.pushes[inst]
	if st == nil {
		return PushView{}
	}
	return PushView{Auto: st.auto, Head: st.head, At: st.at, Err: st.err, ErrAt: st.errAt}
}
