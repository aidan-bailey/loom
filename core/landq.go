package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/git"
)

// landQueueInterval is the land queue's cadence. It rides the health tick
// but ticks a workspace's queue at most this often (maybeLandQueue), and a
// delivery that moved the queue ticks it again at once (landqKick).
const landQueueInterval = 15 * time.Second

// The land queue's directories under the workspace's config dir: the merge's
// detached worktree, and one detached worktree per check, kept between lands.
const (
	landqCheckoutDir = "land-checkout"
	landqChecksDir   = "land-checks"
)

// landqState is the land queue's state for one workspace: the queue file as
// the loop holds it, what the last poll found on origin, and the in-flight
// bits. The loop owns it; a poll or action job never sees it (each captures
// what it needs, and its delivery stores what it returns).
type landqState struct {
	path     string // <configDir>/land-queue.json
	q        landq.Queue
	loaded   bool
	loadErr  string
	base     string // the base branch's name, once a poll resolved it
	origin   string // origin's base at the last fetch
	fetchErr string
	cfgErr   string
	fetched  time.Time
	polling  bool
	acting   bool
	actions  []landq.Action // the last tick's decisions, for status
	noticed  string         // the wait reason last raised as a notice
	// saveErr is the last failed save's error, so a save failing every
	// tick is noticed once, not every 15 seconds.
	saveErr string
}

// landqFor returns ws's land queue state, creating it on first use, and loads
// the queue file while it is not loaded: a file that fails to load keeps
// loadErr and is tried again on the next call, never written over. On the
// loop.
func (m *Model) landqFor(ws *Workspace) *landqState {
	if ws.landq == nil {
		ws.landq = &landqState{path: filepath.Join(ws.configDir(), landq.QueueFile)}
	}
	st := ws.landq
	if !st.loaded {
		q, err := landq.LoadQueue(st.path)
		if err != nil {
			st.loadErr = err.Error()
		} else {
			st.q, st.loaded, st.loadErr = q, true, ""
		}
	}
	return st
}

// landqOf returns ws's land queue state when the model still serves ws, ws
// has a repository and its switch is on, else nil. A result that arrives for
// any other state (the workspace dropped, or switched off while the job ran)
// records nothing.
func (m *Model) landqOf(ws *Workspace) *landqState {
	if !m.isLoadedWS(ws) || ws.landq == nil || ws.ctx == nil || ws.ctx.RepoPath == "" || ws.cfg == nil || !ws.cfg.GetLandQueueEnabled() {
		return nil
	}
	return ws.landq
}

// landqSave writes st's queue (landq.SaveQueue). A queue that never loaded is
// not written: the file on disk is the one loom could not read. A failure is
// noticed to every client, once while it keeps failing the same way, and
// returned.
func (m *Model) landqSave(st *landqState) error {
	if !st.loaded {
		return fmt.Errorf("land queue: %s did not load, so it is not written", st.path)
	}
	if err := landq.SaveQueue(st.path, st.q); err != nil {
		err = fmt.Errorf("land queue: save %s: %w", st.path, err)
		log.For("landq").Warn("save.failed", "path", st.path, "err", err)
		if err.Error() != st.saveErr {
			m.causedBy(0, func() { m.emit(Notice{Err: err}) })
		}
		st.saveErr = err.Error()
		return err
	}
	st.saveErr = ""
	return nil
}

// landqKick makes the land queue's gate due and ticks it now: a delivery that
// moved a queue goes on to its next step without waiting for the cadence.
func (m *Model) landqKick() {
	m.gate(gateLandQueue).expedite()
	m.maybeLandQueue()
}

// maybeLandQueue ticks the land queue of every served workspace that has a
// repository and the switch on, when gateLandQueue is due: at most every
// landQueueInterval. A workspace whose poll or action is out is skipped, and
// the gate is armed only when some workspace ticked. Loop goroutine only.
func (m *Model) maybeLandQueue() bool {
	now := time.Now()
	if !m.gateDue(gateLandQueue, now) {
		return false
	}
	ticked := false
	for _, ws := range m.Loaded() {
		if ws.ctx == nil || ws.ctx.RepoPath == "" || ws.cfg == nil || !ws.cfg.GetLandQueueEnabled() {
			continue
		}
		if ws.loadErr != nil || ws.resetting {
			continue
		}
		if m.landqTick(ws, now) {
			ticked = true
		}
	}
	if ticked {
		m.gate(gateLandQueue).last = now
	}
	return ticked
}

// landqTick is one tick of ws's land queue, on the loop: it folds the work
// queue's jobs into the active entry (landq.Observe), then starts a poll of
// origin when the queue wants one (landq.WantsFetch) or decides at once. It
// reports false when a poll or an action is still out, so the tick did
// nothing.
func (m *Model) landqTick(ws *Workspace, now time.Time) bool {
	st := m.landqFor(ws)
	if st.polling || st.acting {
		return false
	}
	if st.loadErr != "" {
		m.landqDecide(ws, st, landq.Snapshot{Now: now})
		return true
	}
	m.landqObserve(st, now)
	if landq.WantsFetch(st.q, st.fetched, now) {
		m.startLandqPoll(ws, st, now)
		return true
	}
	m.landqDecide(ws, st, landq.Snapshot{Now: now, ConfigErr: st.cfgErr})
	return true
}

// landqObserve folds the work-queue records of the active entry's unfinished
// runs into st's queue and saves it when that changed anything. A queue that
// did not load says nothing about its jobs, so nothing is observed then.
func (m *Model) landqObserve(st *landqState, now time.Time) {
	q := m.queue
	if !q.ready() || q.loadErr != nil {
		return
	}
	active, ok := st.q.Active()
	if !ok {
		return
	}
	jobs := map[int64]landq.JobObs{}
	for _, c := range active.Checks {
		for _, r := range c.Runs {
			if r.State != landq.RunWaiting && r.State != landq.RunRunning {
				continue
			}
			if i := q.index(sched.JobID(r.Job)); i >= 0 {
				jobs[r.Job] = landqJobObs(q.store.Jobs[i])
			}
		}
	}
	next := landq.Observe(st.q, jobs, now)
	if reflect.DeepEqual(next, st.q) {
		return
	}
	st.q = next
	_ = m.landqSave(st)
}

// landqJobObs is a work-queue record as the rule table sees it: held or
// queued is waiting, running is running, done is a pass, and every other
// state (failed, cancelled, lost, and any state a later loom adds) a failure.
func landqJobObs(rec sched.Record) landq.JobObs {
	obs := landq.JobObs{Started: rec.Started, Ended: rec.Ended}
	if rec.Exit != nil {
		obs.Exit = rec.Exit.Code
	}
	switch rec.State {
	case sched.Held, sched.Queued:
		obs.State = landq.RunWaiting
	case sched.Running:
		obs.State = landq.RunRunning
	case sched.Done:
		obs.State = landq.RunPassed
	default:
		obs.State, obs.Why = landq.RunFailed, endedHow(rec)
	}
	return obs
}

// landqExec is the executor the land queue runs git with: the test seam when
// set (Options.GHExec), the production executor otherwise, as watchExec.
func (m *Model) landqExec() internalexec.Executor {
	if m.ghExec != nil {
		return m.ghExec
	}
	return internalexec.Default{}
}

// landqPollResult is one poll's reads of origin, delivered to
// deliverLandqPoll. ws and st are identity only. fetchErr is why origin's base
// could not be fetched (or the merge compared with it): nothing else in the
// result is then to be used. cfgErr is loom-land.json's fault at the fetched
// commit, "" when it parsed.
type landqPollResult struct {
	ws *Workspace
	st *landqState
	at time.Time

	base     string
	origin   string
	fetchErr string
	cfgErr   string
	// merge is the active entry's merge commit as of dispatch, and onOrigin
	// whether origin's base holds it.
	merge    string
	onOrigin bool
}

// startLandqPoll dispatches ws's poll job: the base branch resolved and
// fetched, loom-land.json read and parsed at the fetched commit, and the
// active entry's merge compared with it. Loop-goroutine only.
func (m *Model) startLandqPoll(ws *Workspace, st *landqState, now time.Time) {
	st.polling = true
	merge := ""
	if a, ok := st.q.Active(); ok {
		merge = a.Merge
	}
	configured := ""
	if ws.cfg != nil {
		configured = ws.cfg.GetBaseBranch()
	}
	repo, r := ws.ctx.RepoPath, m.landqExec()
	res := landqPollResult{ws: ws, st: st, at: now, merge: merge}
	m.spawnBackground(func() any {
		res.base, res.origin, res.onOrigin, res.cfgErr, res.fetchErr = landqPoll(repo, configured, merge, r)
		return res
	})
}

// landqPoll is the poll's git, off the loop. A failure to resolve or fetch the
// base, or to compare the merge with it, is fetchErr; a checks file that is
// missing, unreadable or invalid at the fetched commit is cfgErr.
func landqPoll(repo, configured, merge string, r internalexec.Executor) (base, origin string, onOrigin bool, cfgErr, fetchErr string) {
	base, err := landqBaseName(repo, configured, r)
	if err != nil {
		return "", "", false, "", err.Error()
	}
	origin, err = git.FetchBranch(repo, base, r)
	if err != nil {
		return base, "", false, "", err.Error()
	}
	if merge != "" {
		if onOrigin, err = git.IsAncestor(repo, merge, origin, r); err != nil {
			return base, "", false, "", fmt.Sprintf("can't tell whether origin/%s holds the merge: %v", base, err)
		}
	}
	if _, err := landqReadConfig(repo, origin, base, r); err != nil {
		cfgErr = err.Error()
	}
	return base, origin, onOrigin, cfgErr, ""
}

// landqBaseName is the workspace's base branch: the configured one, or the
// repository's default as git.ResolveBaseCommit finds it.
func landqBaseName(repo, configured string, r internalexec.Executor) (string, error) {
	if configured != "" {
		return configured, nil
	}
	_, name, err := git.ResolveBaseCommit(repo, "", r)
	if err != nil {
		return "", fmt.Errorf("base branch: %w", err)
	}
	base := strings.TrimPrefix(name, "origin/")
	if base == "HEAD" || base == "" {
		return "", errors.New("base branch: none found; set base_branch")
	}
	return base, nil
}

// landqReadConfig reads and parses loom-land.json at sha, a commit of
// origin's base: the only place the checks file is read from.
func landqReadConfig(repo, sha, base string, r internalexec.Executor) (landq.Config, error) {
	data, err := git.ShowFile(repo, sha, landq.ConfigFile, r)
	switch {
	case errors.Is(err, git.ErrNoSuchPath):
		return landq.Config{}, fmt.Errorf("%s is missing on origin/%s", landq.ConfigFile, base)
	case err != nil:
		return landq.Config{}, fmt.Errorf("read %s on origin/%s: %w", landq.ConfigFile, base, err)
	}
	cfg, err := landq.ParseConfig(data)
	if err != nil {
		return landq.Config{}, fmt.Errorf("%s: %w", landq.ConfigFile, err)
	}
	return cfg, nil
}

// deliverLandqPoll keeps a poll's reads and decides. The in-flight bit clears
// first, whatever the result is; a result for a workspace the model no longer
// serves, or whose switch is off, records nothing. A failed fetch keeps the
// last checks-file fault and decides with the fetch's error alone.
func (m *Model) deliverLandqPoll(res landqPollResult) {
	res.st.polling = false
	st := m.landqOf(res.ws)
	if st != res.st {
		log.For("landq").Debug("poll.dropped", "workspace", res.ws.Name())
		return
	}
	if res.base != "" {
		st.base = res.base
	}
	st.fetched, st.fetchErr = res.at, res.fetchErr
	snap := landq.Snapshot{Now: time.Now(), FetchErr: res.fetchErr}
	if res.fetchErr == "" {
		st.origin, st.cfgErr = res.origin, res.cfgErr
		snap.OriginBase = res.origin
		if a, ok := st.q.Active(); ok && a.Merge != "" && a.Merge == res.merge {
			snap.MergeOnOrigin = res.onOrigin
		}
	} else {
		log.For("landq").Info("poll.fetch_failed", "workspace", res.ws.Name(), "err", res.fetchErr)
	}
	snap.ConfigErr = st.cfgErr
	m.landqDecide(res.ws, st, snap)
}

// landqDecide runs the rule table for st with snap (its switch on, its queue
// file's fault and nothing in flight filled in here), keeps the actions for
// status, raises a wait's notice when its reason is new, and runs the first
// action that is not a wait. On the loop.
func (m *Model) landqDecide(ws *Workspace, st *landqState, snap landq.Snapshot) {
	snap.Enabled = true
	if st.loadErr != "" {
		snap.QueueErr = "land-queue.json is left as it is: " + st.loadErr
	}
	actions := landq.Decide(snap, st.q)
	st.actions = actions
	m.landqWaitNotice(ws, st, snap, actions)
	for _, a := range actions {
		if a.Kind != landq.ActWait {
			m.landqRun(ws, st, a)
			return
		}
	}
}

// landqWaitNotice raises a notice when the queue starts waiting on a bad
// queue file or a bad checks file, once per change of reason; any other
// decision forgets the reason, so the same fault coming back is noticed
// again.
func (m *Model) landqWaitNotice(ws *Workspace, st *landqState, snap landq.Snapshot, actions []landq.Action) {
	reason := ""
	for _, a := range actions {
		if a.Kind != landq.ActWait {
			continue
		}
		if a.Reason == snap.QueueErr || (snap.ConfigErr != "" && strings.HasSuffix(a.Reason, snap.ConfigErr)) {
			reason = a.Reason
		}
		break
	}
	if reason == st.noticed {
		return
	}
	st.noticed = reason
	if reason != "" {
		m.landqNotice(ws, "waiting: "+reason)
	}
}

// landqNotice raises an informational notice for every client, prefixed with
// the workspace it is about.
func (m *Model) landqNotice(ws *Workspace, text string) {
	m.causedBy(0, func() { m.emit(Notice{Info: fmt.Sprintf("land queue (%s): %s", ws.Label(), text)}) })
}
