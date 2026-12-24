package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/subagent"
)

// errQueueNotLoaded refuses a request made where the queue has no directory:
// before Boot, or where the global config dir could not be resolved.
var errQueueNotLoaded = errors.New("the work queue isn't loaded")

// jobOwner resolves a submitter's $LOOM_LAUNCH to the session whose current
// launch it is (spec §6.2), or, for a pipeline's launch, whose table of
// pipeline launches holds it: that session's ID, or 0 for a plain shell (no
// launch) and for a launch no served session holds, which is also reported
// (unknown) so the caller can warn.
func (m *Model) jobOwner(launch string) (owner InstanceID, unknown bool) {
	if launch == "" {
		return 0, false
	}
	inst := m.instByLaunch(launch)
	if inst == nil {
		return 0, true
	}
	return m.idOf(inst), false
}

// submitJob is submitRouted for a caller with no use for the route: the land
// queue, whose jobs have no owner and send no message.
func (m *Model) submitJob(s sched.Submit) (id sched.JobID, warning string, err error) {
	id, _, warning, err = m.submitRouted(s)
	return id, warning, err
}

// submitRouted queues a job (spec §6.1, §5.9): it refuses first, on Windows, with
// sched.ErrUnsupported; then it checks the submission against the bounds,
// answers a key the queue holds with its job (queueState.keyed), and runs
// the argv check (sched.CheckCommand), the prerequisite a --after names
// (prerequisiteOf; dependent jobs spec §5.1) and the caps, sizes its claim from its
// signature's belief (smart scheduler spec §5.4), writes spec.json and
// jobs.json, marks the belief seen, and runs an admission pass. It replies only once both files are
// written; a failed write refuses the request with the error and changes
// nothing. It sets the record's placement and env names (placeJob), the agent
// that submitted it (submitter), and, when that one takes no messages, that
// none is ever sent for the job (sched.NoticeUnwanted). route is where the
// result goes (resultRoute), and warning the unknown launch's text, then
// placeJob's, joined by "; ".
func (m *Model) submitRouted(s sched.Submit) (id sched.JobID, route JobRoute, warning string, err error) {
	q := m.queue
	switch {
	case queueGOOS == "windows" || (q != nil && errors.Is(q.runnerErr, sched.ErrUnsupported)):
		// First of all: no shim runs there, so nothing else is worth saying.
		return 0, "", "", sched.ErrUnsupported
	case !q.ready():
		return 0, "", "", errQueueNotLoaded
	}
	if err := s.Validate(); err != nil {
		return 0, "", "", err
	}
	if _, _, ok := flowpipe.ParseLaunch(s.Launch); ok && m.instByLaunch(s.Launch) == nil {
		// Never queued with owner 0: nothing would cancel it with its session.
		return 0, "", "", errors.New("the launch is no live pipeline's")
	}
	if s.Key != "" {
		// Sent again by a client that lost the daemon mid-submit: the job
		// its first try queued is the answer, whatever came of it since.
		owner, _ := m.jobOwner(s.Launch)
		if rec, ok := q.keyed(s.Key, owner); ok {
			log.For("core").Info("job.submit_keyed", "job", rec.ID, "key", s.Key)
			who := JobRoute("")
			if rec.Agent != "" {
				who = RouteAgent
			}
			return rec.ID, m.resultRoute(rec, who), "", nil
		}
	}
	if _, err := os.Stat(s.Cwd); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, "", "", fmt.Errorf("the folder %s does not exist", s.Cwd)
		}
		return 0, "", "", fmt.Errorf("the folder %s can't be read: %w", s.Cwd, err)
	}
	if err := sched.CheckCommand(s.Argv, s.Env, s.Cwd); err != nil {
		return 0, "", "", err
	}
	policy, paused := m.refreshPolicy()
	if paused != "" {
		return 0, "", "", fmt.Errorf("admission paused: %s", paused)
	}
	owner, unknown := m.jobOwner(s.Launch)
	prereq, err := q.prerequisiteOf(s.After, owner)
	if err != nil {
		return 0, "", "", err
	}
	now := time.Now()
	// An agent job (flow in loom part 3a, spec §5.2) or a run job (part 3b)
	// is never sized: no signature, no claim, no advisor; an agent job
	// records its account.
	unclaimed := sched.Unclaimed(s.Kind)
	sig, checkout, unsized := jobSignature(s.Argv, s.Cwd)
	if unclaimed {
		sig, checkout, unsized = nil, "", "an agent job is never sized"
		if s.Kind == sched.KindRun {
			unsized = "a run job is never sized"
		}
	}
	rec := sched.Record{
		Description: strings.TrimSpace(s.Description), Argv: slices.Clone(s.Argv), Cwd: s.Cwd,
		Notify: s.Notify, Tail: s.Tail, State: sched.Queued, Submitted: now, Ready: now, NoRequeue: s.NoRequeue,
		Asked: s.Claim, Unsized: unsized, Checkout: checkout, Kind: s.Kind, Locks: slices.Clone(s.Locks), Key: s.Key,
	}
	placement, remoteEnv, remoteWarn := m.placeJob(s)
	rec.Placement, rec.RemoteEnv = placement, remoteEnv
	rec.RemoteForced = placement == sched.PlaceRemote && s.Placement == sched.PlaceRemote
	if s.Kind == sched.KindAgent {
		rec.AccountKey = envValue(s.Env, "CLAUDE_CONFIG_DIR")
	}
	// A job a flow run submitted (its environment's LOOM_FLOW_RUN names a
	// run job) records the run, which a pause spares (part 3b, planning
	// amendment 1). Any other value is ignored.
	if n, err := strconv.ParseInt(envValue(s.Env, "LOOM_FLOW_RUN"), 10, 64); err == nil {
		if i := q.index(sched.JobID(n)); i >= 0 && q.store.Jobs[i].Kind == sched.KindRun {
			rec.Run = sched.JobID(n)
		}
	}
	if prereq != nil {
		// A dependent (dependent jobs spec §5.1): held while its
		// prerequisite waits or runs, queued at once after one already done;
		// its signature carries its prerequisite's (§5.6).
		rec.After = prereq.ID
		if !prereq.State.Finished() {
			rec.State, rec.Ready = sched.Held, time.Time{}
		}
		if sig != nil {
			sig.After = afterPart(*prereq)
		}
	}
	if sig != nil {
		rec.Signature = sig.ID()
	}
	if !unclaimed {
		q.sizeRecord(&rec, policy, sig)
		if err := sched.CheckClaim(rec.Claim, policy); err != nil {
			return 0, "", "", err
		}
	}
	if sig != nil && m.askForPrior(s.Claim, q.beliefOf(rec.Signature), q.familyPool(*sig), now) {
		rec.Sizing = sched.SizingAsking
	}

	agent, who, call := m.submitter(s.Launch, s, now)
	id = max(q.store.NextID, 1)
	rec.ID, rec.Order, rec.Owner = id, int64(id), uint64(owner)
	if rec.State == sched.Held {
		rec.Order = prereq.Order // its prerequisite's place in line (§5.2)
	}
	rec.Agent = agent
	if s.NoMessages || m.workflowAgent(owner, agent) {
		rec.Notify, rec.Notice, rec.NoticeWhy = false, sched.NoticeUnwanted, "the agent that submitted it takes no messages"
	}
	prev := q.store
	// The directory is made exclusively: NextID is past every directory the
	// load saw, but a directory that appeared since (or a counter that went
	// wrong) must never take a new job's spec, or be removed below as ours.
	if err := sched.CreateJobDir(q.dir, id); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// The counter only goes up: move it past the directory so the
			// next submit tries the next ID, not this one again until a
			// restart. Not saved here; LoadStore raises it past the
			// directory on the next load anyway.
			q.store.NextID = id + 1
			return 0, "", "", fmt.Errorf("job %d's directory already exists, so nothing was submitted (it is left as it is): %w", id, err)
		}
		return 0, "", "", err
	}
	if err := sched.WriteSpec(q.jobDir(id), sched.Spec{ID: id, Argv: rec.Argv, Cwd: s.Cwd, Env: slices.Clone(s.Env), Kind: rec.Kind}); err != nil {
		// Taking back the directory is safe: this submit just created it, and
		// id was never in a written jobs.json, so no shim can own it.
		_ = sched.RemoveJobDir(q.dir, id)
		return 0, "", "", fmt.Errorf("write the job's spec: %w", err)
	}
	q.store.NextID = id + 1
	q.store.Jobs = append(q.store.Jobs, rec)
	if err := m.saveQueue(); err != nil {
		q.store = prev
		// As above: this submit created the directory, and id was never in a
		// written jobs.json, so no shim can own it.
		_ = sched.RemoveJobDir(q.dir, id)
		return 0, "", "", err
	}
	q.moved()
	if call != nil {
		call.uses-- // spent only by a job that was saved
	}
	if sig != nil && q.beliefsErr == nil {
		q.beliefs.Ensure(*sig, now)
		m.saveBeliefsQuiet("submit")
	}
	if rec.Sizing != "" {
		m.queueAdvice(advisorCall{kind: advisePrior, sig: rec.Signature, job: id, queued: now})
	}
	if unknown {
		warning = fmt.Sprintf("this shell's loom session (launch %s) isn't one the daemon serves: job %d has no owner, so no message will come", s.Launch, id)
	}
	if remoteWarn != "" {
		warning = strings.Join(slices.DeleteFunc([]string{warning, remoteWarn}, func(w string) bool { return w == "" }), "; ")
	}
	route = m.resultRoute(rec, who)
	m.admitJobs()
	return id, route, warning, nil
}

// workflowAgent reports whether agent, a subagent of session owner, is one
// that a Claude Code workflow runs, which no message can reach. One whose
// files loom can't find is taken for a plain subagent.
func (m *Model) workflowAgent(owner InstanceID, agent string) bool {
	inst := m.ownerInst(owner)
	if inst == nil || agent == "" {
		return false
	}
	_, transcript := inst.ClaudeSession()
	return subagent.WorkflowAgent(transcript, agent)
}

// resultRoute is where rec's result goes, as its submitter is told: nowhere
// when it takes no messages; "" when it asked for none, or there is no session
// to send one to; nowhere now when the session's mod isn't connected; else to
// who submitted it (submitter's route). A subagent the mod can't send to (an
// older loom's launch) is told RouteUnknown, since ModInbox gives its message
// to the main conversation.
func (m *Model) resultRoute(rec sched.Record, who JobRoute) JobRoute {
	inst := m.ownerInst(InstanceID(rec.Owner))
	switch {
	case rec.Notice == sched.NoticeUnwanted:
		return RouteNone
	case !rec.Notify || rec.Owner == 0:
		return ""
	case !m.modConnected(inst):
		return RouteNoMod
	case who == RouteAgent && !m.mods[inst].agents:
		return RouteUnknown
	}
	return who
}

// modConnected reports whether inst's current launch has a live mod.
func (m *Model) modConnected(inst *session.Instance) bool {
	l := m.mods[inst]
	if inst == nil || l == nil || l.live != modLive {
		return false
	}
	launch, _ := inst.HookLaunch()
	return l.launch == launch
}

// cancelJob cancels job id (spec §5.5) for reason, which the notice and the
// follower's line give after "was cancelled": a queued or held job is
// cancelled at once, and the jobs held after it with it (dependent jobs spec
// §5.4); a running job's request is recorded and gateQueue carries it out
// (SIGTERM to its group, SIGKILL if the lock is still held 10 s later). A
// finished job is refused, and a failed write refuses the request.
func (m *Model) cancelJob(id sched.JobID, reason string) error {
	q := m.queue
	if !q.ready() {
		return errQueueNotLoaded
	}
	i := q.index(id)
	switch {
	case i < 0:
		return q.missing(id)
	case q.store.Jobs[i].State.Finished():
		return fmt.Errorf("job %d has finished", id)
	}
	rec := &q.store.Jobs[i]
	prev := *rec
	waiting := rec.State.Waiting()
	switch {
	case waiting:
		rec.CancelReason = reason
		endJob(rec, sched.Cancelled, time.Now())
	case rec.CancelReason != "":
		return nil // asked for already: the first request stands
	default:
		rec.CancelReason = reason
	}
	if err := m.saveQueue(); err != nil {
		*rec = prev
		return err
	}
	q.moved()
	if waiting {
		m.settledJob(i)
		m.afterSettle()
		return nil
	}
	if rec.Remote() {
		// No shim holds it for gateQueue to signal: the worker is told.
		m.cancelRemote(i)
		return nil
	}
	m.gate(gateQueue).request()
	m.maybeQueue()
	return nil
}

// moveJobToFront puts queued or held job id ahead of every other waiting
// job: its order, and the order of every job held down its chain (dependent
// jobs spec §5.2), becomes one below the lowest waiting order. Anything but
// a waiting job is refused.
func (m *Model) moveJobToFront(id sched.JobID) error {
	q := m.queue
	if !q.ready() {
		return errQueueNotLoaded
	}
	i := q.index(id)
	switch {
	case i < 0:
		return q.missing(id)
	case !q.store.Jobs[i].State.Waiting():
		return fmt.Errorf("job %d isn't waiting", id)
	}
	lowest := q.store.Jobs[i].Order
	for _, rec := range q.store.Jobs {
		if rec.State.Waiting() && rec.Order < lowest {
			lowest = rec.Order
		}
	}
	moved := append([]sched.JobID{id}, q.heldChain(id)...)
	prev := make(map[sched.JobID]int64, len(moved))
	for _, c := range moved {
		r := &q.store.Jobs[q.index(c)]
		prev[c], r.Order = r.Order, lowest-1
	}
	if err := m.saveQueue(); err != nil {
		for c, o := range prev {
			q.store.Jobs[q.index(c)].Order = o
		}
		return err
	}
	q.moved()
	m.admitJobs()
	return nil
}

// notifyJob sets the notify flag of job id, which has not ended, is not being
// cancelled, has an owner and was submitted by one that takes messages: a
// message will come when it ends (what an interrupted `loom job run` asks for).
func (m *Model) notifyJob(id sched.JobID) error {
	q := m.queue
	if !q.ready() {
		return errQueueNotLoaded
	}
	i := q.index(id)
	switch {
	case i < 0:
		return q.missing(id)
	case q.store.Jobs[i].State.Finished():
		return fmt.Errorf("job %d has finished", id)
	case q.store.Jobs[i].Notice == sched.NoticeUnwanted:
		return fmt.Errorf("the agent that submitted job %d takes no messages", id)
	case q.store.Jobs[i].Owner == 0:
		return fmt.Errorf("job %d has no owner", id)
	case q.store.Jobs[i].CancelReason != "":
		// cancelOwnerJobs cleared the flag for a pause, kill or reset: setting
		// it again would send a notice nobody asked for.
		return fmt.Errorf("job %d is being cancelled", id)
	case q.store.Jobs[i].Notify:
		return nil
	}
	q.store.Jobs[i].Notify = true
	if err := m.saveQueue(); err != nil {
		q.store.Jobs[i].Notify = false
		return err
	}
	q.moved()
	return nil
}

// setSchedulerCaps replaces the scheduler block of the global config.json with
// s (a field left 0 takes the host's default), after resolving it against the
// host: an invalid block is refused, with sched.Resolve's text, and writes
// nothing. The rest of config.json is kept, and the global workspace's own
// copy follows. An admission pass applies it at once.
func (m *Model) setSchedulerCaps(s config.SchedulerSettings) error {
	q := m.queue
	if !q.ready() {
		return errQueueNotLoaded
	}
	if _, err := sched.Resolve(s, q.host); err != nil {
		return err
	}
	cfg, err := readGlobalConfig(q.cfgDir)
	if err != nil {
		return fmt.Errorf("config.json could not be read, so the caps were not saved: %w", err)
	}
	// The caps form never edits the agent block (smart scheduler spec §6),
	// release_past_peaks (past-peak holds spec §8), release_unused, the
	// cgroup keys (cgroup spec §10), agent_jobs (flow in loom part 3a),
	// borrow (memory borrowing spec §9) nor explore (exploration spec §5):
	// keep the file's.
	file := cfg.GetScheduler()
	s.Agent, s.AgentJobs = file.Agent, file.AgentJobs
	s.ReleasePastPeaks, s.ReleaseUnused = file.ReleasePastPeaks, file.ReleaseUnused
	s.Contain, s.JobsCPUWeight = file.Contain, file.JobsCPUWeight
	s.InteractiveReserveGB, s.CPUPressurePct, s.CPUOvercommit = file.InteractiveReserveGB, file.CPUPressurePct, file.CPUOvercommit
	s.Borrow, s.Explore = file.Borrow, file.Explore
	cfg.SetScheduler(s)
	if err := config.SaveConfigTo(cfg, q.cfgDir); err != nil {
		return fmt.Errorf("write the caps to config.json: %w", err)
	}
	if ws := m.wsByConfigDir(q.cfgDir); ws != nil && ws.cfg != nil {
		ws.cfg.SetScheduler(s)
	}
	m.admitJobs()
	return nil
}

// ConfigureBorrow turns job borrowing on or off (scheduler.borrow, borrow
// setting spec) in the queue's global config.json, whichever workspace asks
// (Core.ConfigureBorrow). The file is read strictly and only that key
// changes; a served workspace on that dir takes the block in memory, and an
// admission pass rereads it. When the queue isn't loaded, or the file can't
// be read or written, nothing changes.
func (m *Model) ConfigureBorrow(on bool) error {
	q := m.queue
	if !q.ready() {
		return errQueueNotLoaded
	}
	cfg, err := readGlobalConfig(q.cfgDir)
	if err != nil {
		return fmt.Errorf("configure borrowing: %w", err)
	}
	s := cfg.GetScheduler()
	s.Borrow = &on
	cfg.SetScheduler(s)
	if err := config.SaveConfigTo(cfg, q.cfgDir); err != nil {
		return fmt.Errorf("configure borrowing: %w", err)
	}
	if ws := m.wsByConfigDir(q.cfgDir); ws != nil && ws.cfg != nil {
		ws.cfg.SetScheduler(s)
	}
	m.admitJobs()
	return nil
}

// readGlobalConfig decodes dir's config.json in full over the defaults, as
// config.LoadConfigFrom does for a file that decodes (a missing file is the
// defaults too). It differs where LoadConfigFrom would rename a file that
// fails to decode and return the defaults: a file that can't be read or
// decoded is an error, and is left as it is, since saving defaults over it
// would drop every other global setting.
func readGlobalConfig(dir string) (*config.Config, error) {
	path := filepath.Join(dir, config.ConfigFileName)
	cfg := config.DefaultConfig()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return cfg, nil
}

// cancelOwnerJobs cancels every job of the sessions in owners that has not
// ended, for reason ("because the session was paused", "…killed" or
// "…reset"): the queued and held ones at once, the running ones by a request
// gateQueue carries out. Every job is marked first (no message, the reason)
// and the waiting ones are ended after, so a cascade one of them sets off
// finds the jobs after it marked: they keep this reason and send nothing
// (dependent jobs spec §5.4). Pause and Kill call it with a set of one before
// they act, and a reset with all its sessions, so that one walk ends every
// queued job before the single admission pass: ending them one session at a
// time let the first's settle start a later session's job, only to cancel it.
// Neither waits for the jobs to exit. The owners are sent no notice for them
// (the flag is cleared), and the jobs of other owners and of none (owner 0,
// whether or not the set holds it) are not touched. A pause spares a flow
// run's jobs (spareRuns: its run jobs and the jobs with a Run): the run goes
// on while its manager is paused, and a kill, which removes the worktree,
// ends it (part 3b, planning amendment 1).
func (m *Model) cancelOwnerJobs(owners map[InstanceID]bool, reason string, spareRuns bool) {
	q := m.queue
	if q == nil || !q.ready() || len(owners) == 0 {
		return
	}
	now := time.Now()
	found := false
	var waiting []sched.JobID
	for i := range q.store.Jobs {
		rec := &q.store.Jobs[i]
		if rec.Owner == 0 || !owners[InstanceID(rec.Owner)] || rec.State.Finished() {
			continue
		}
		if spareRuns && (rec.Kind == sched.KindRun || rec.Run != 0) {
			continue
		}
		found = true
		rec.Notify = false
		if rec.CancelReason == "" {
			rec.CancelReason = reason
		}
		if rec.State.Waiting() {
			waiting = append(waiting, rec.ID)
		}
	}
	if !found {
		return
	}
	for _, id := range waiting {
		i := q.index(id)
		if !q.store.Jobs[i].State.Waiting() {
			continue // the cascade of a job before it ended it
		}
		endJob(&q.store.Jobs[i], sched.Cancelled, now)
		m.settledJob(i)
	}
	q.moved()
	if len(waiting) > 0 {
		m.afterSettle()
	} else {
		m.saveQueueQuiet("cancel")
	}
	m.gate(gateQueue).request()
	m.maybeQueue()
}

// envValue is name's value in env, the last one set; "" when it is unset.
func envValue(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v
		}
	}
	return ""
}
