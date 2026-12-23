package core

import (
	"cmp"
	"path/filepath"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/sched/advisor"
)

// QueueView is the work queue as a client sees it (published as
// QueueChanged, and what Core.Queue answers from a replica). It holds no
// job's environment: that crosses the wire only inside SubmitJob.
type QueueView struct {
	Host      sched.Host
	Settings  config.SchedulerSettings // as configured; a 0 field shows the default
	Policy    sched.Policy             // in effect; zero while Paused != ""
	Paused    string                   // why admission is paused; "" when it isn't
	Learning  string                   // why learning is off; "" while it is on (smart scheduler spec §5.3)
	Agent     AgentView                // the advisor (smart scheduler spec §5.6)
	Claimed   sched.Need               // what the running jobs' claims take
	Held      sched.Need               // what the running jobs' holds take (past-peak holds spec §7)
	UsedCPU   float64                  // cores the running jobs use, last sampled
	UsedRSSKB int64                    // memory they use, last sampled
	Dir       string                   // <globalDir>/jobs
	Jobs      []JobView                // running (by start), waiting (queued and held, in queue order), then finished (newest end first)
	// Uncontained is why jobs start uncontained while contain is on, on
	// Linux (cgroup spec §5.5); "" when they are contained, or when
	// containment isn't expected.
	Uncontained string
	// Greedy admission (cgroup spec §7): whether it runs, the memory budget
	// it packs into and the running jobs' forecast peak from now, in KB,
	// and the jobs slice's CPU pressure (%).
	Greedy      bool
	BudgetKB    int64
	PeakKB      int64
	CPUPressure float64
	// LadderErr is the ladder's last failed call, "" once one succeeds.
	LadderErr string
	// BorrowedKB is the running borrowers' predicted peaks, summed (memory
	// borrowing spec §8).
	BorrowedKB int64
}

// AgentView is the work queue's advisor as a client sees it (smart
// scheduler spec §5.6).
type AgentView struct {
	On     bool
	Model  string
	Effort string
	Wait   time.Duration
	Why    string // why it is off or paused; "" while on
	// Its work (smart scheduler spec §16): the calls waiting their turn,
	// the call in flight (zero when none), failed calls in a row, the end
	// of a pause (zero unless paused), and the calls that ran today.
	Pending     int
	Flight      AgentFlight
	Failures    int
	PausedUntil time.Time
	Today       AgentDay
}

// AgentFlight is the agent's call in flight.
type AgentFlight struct {
	Kind    string // advisor.KindPrior or advisor.KindReconcile; "" when none
	Job     sched.JobID
	Command string
	Started time.Time
}

// AgentDay is the agent's calls that ran since local midnight: how many,
// how many failed, and what they cost in dollars.
type AgentDay struct {
	Calls   int
	Failed  int
	CostUSD float64
}

// AgentPage is ReadAgent's answer (smart scheduler spec §16): the agent's
// state, its last calls newest first, how many the log holds, the log's
// file, and why the log is kept in memory only ("" when it isn't).
type AgentPage struct {
	State  AgentView
	Calls  []advisor.CallRecord
	Kept   int
	Path   string
	LogErr string
}

// JobView is one job of the queue as a client sees it.
type JobView struct {
	ID               sched.JobID
	State            sched.State
	Description      string
	Argv             []string
	Cwd              string
	Owner            InstanceID  // 0: none
	OwnerTitle       string      // "" when the owner isn't served
	OwnerWorkspace   string      // the owner's workspace's WorkspaceView.Label; "" when the owner isn't served
	OwnerWorkspaceID WorkspaceID // the owner's workspace, which `o` opens (openTab); 0 when the owner isn't served
	Agent            string      // the subagent that submitted it (sched.Record.Agent), full ID; "" for none
	Claim            sched.Claim
	Need             sched.Need // an exclusive claim's at the current caps
	Submitted        time.Time
	Started          time.Time
	Ended            time.Time
	Exit             *sched.Exit
	Failure          string
	CancelReason     string
	PeakRSSKB        int64
	RSSKB            int64
	CPU              float64
	LogPath          string // JobDir(Dir, ID)/output.log
	Waiting          string
	NoRoom           bool // queued, and no running job's end has made room for it for noRoomAfter: Waiting says why
	Notice           sched.Notice
	NoticeWhy        string
	// The smart scheduler's sizing (spec 2026-11-05 §5.4).
	Signature sched.SignatureID
	Sizing    sched.Sizing
	Sources   sched.ClaimSources
	Learned   int
	// FamilyRuns is the family pool's runs its family parts came from,
	// Family its family's label ("" for none) (family sizing spec §6).
	FamilyRuns int
	Family     string
	AboveCap   bool
	BelowKB    int64
	Unsized    string
	AgentWhy   string
	// Durations (smart scheduler spec §5.5): the belief's usual duration
	// and P90 (0 for none; UsualFromPrior when they are the agent's
	// estimate), how long the job may run before it is overdue (0 for
	// never), and a queued job's forecast start (zero for none).
	Usual          time.Duration
	P90            time.Duration
	UsualFromPrior bool
	// UsualFromFamily says Usual and P90 are its family pool's.
	UsualFromFamily bool
	OverdueAfter    time.Duration
	StartsAt        time.Time
	// Job scaling (spec 2026-11-05-job-scaling §5.3): what a grant added to
	// a started job's base claim, and the width a grant could widen a
	// queued job to (0 when none could).
	Spare sched.Claim
	Ideal int
	// Exploration (spec 2026-11-08 §6): whether a started job's spare
	// cores are an explore, and the width a quiet host could explore a
	// queued job at (0 when none could, or exploring is off).
	Explored bool
	Explore  int
	// Past-peak holds (spec 2026-11-05-past-peak-holds §7): what a running
	// job counts at when that is below its claim; zero while it holds its
	// claim.
	Holds sched.Need
	// Dependent jobs (spec 2026-11-05-dependent-jobs §4): the job this one
	// runs after (0 for none), and when it joined the queue (zero while
	// held, and on a record from an earlier build).
	After sched.JobID
	Ready time.Time
	// Confinement (cgroup spec §5): the scope it runs in, why it runs
	// uncontained, and its earlier attempts (§8.4).
	Unit        string
	Uncontained string
	Attempt     int
	// The ladder (cgroup spec §8): its rung, how often it was requeued, why
	// and when last, and whether it may be.
	Rung        sched.Rung
	Requeues    int
	LastRequeue string
	Requeued    time.Time
	NoRequeue   bool
	// Memory borrowing (spec 2026-11-06 §8): whether it runs as a borrower,
	// when it was lent (zero unless lent), and its give-back requeues.
	Borrower bool
	LentAt   time.Time
	GaveBack int
	// Agent runs (flow in loom part 3a): sched.KindAgent for an agent job.
	Kind string
	// Named locks (--lock) it holds while it runs. A daemon from before
	// locks sends none, which is how `loom job submit` tells it ignored them.
	Locks []string
	// Job controls (spec 2026-11-16-job-controls §8): started by the owner
	// past the queue, parked, the last unpark, paused since (zero unless
	// paused) and whether its memory went to swap, a pause or resume in
	// flight, and the last failed one's error.
	Forced         bool
	Parked         bool
	Unparked       time.Time
	PausedAt       time.Time
	PauseReclaimed bool
	Control        sched.ControlKind
	ControlErr     string
}

// StartFailed reports whether the job failed without ever running its command:
// its state is Failed and its exit record is missing or says the exec failed
// (Exit.Error), or the daemon gave a reason (Failure) beside an exit record
// with no signal. A job that ran and exited non-zero or by a signal (with a
// reason: killed for memory), and a job in any other state, is not.
func (j JobView) StartFailed() bool { return startFailed(j.State, j.Failure, j.Exit) }

// QueuedSince is when the job joined the queue, as
// sched.Record.QueuedSince: Ready, else Submitted, or Unparked or Requeued
// when later.
func (j JobView) QueuedSince() time.Time {
	return sched.Record{Submitted: j.Submitted, Ready: j.Ready, Unparked: j.Unparked, Requeued: j.Requeued}.QueuedSince()
}

// startFailed is StartFailed over the fields a job's record and its view
// share, so the notice (which has a record) and the view agree.
//
// A signal proves the command ran: a reason beside it is why loom or the
// kernel killed it (killedForMemory), beside any other exit record the
// daemon's.
func startFailed(state sched.State, failure string, exit *sched.Exit) bool {
	switch {
	case state != sched.Failed:
		return false
	case exit == nil || exit.Error != "":
		return true
	}
	return failure != "" && exit.Signal == ""
}

// Clone is v with its own copy of everything a caller could edit in place:
// the scheduler block's default claim, and each job's argv and exit.
func (v QueueView) Clone() QueueView {
	v.Settings = cloneSchedulerSettings(v.Settings)
	v.Jobs = cloneJobViews(v.Jobs)
	return v
}

func cloneSchedulerSettings(s config.SchedulerSettings) config.SchedulerSettings {
	if s.DefaultClaim != nil {
		c := *s.DefaultClaim
		s.DefaultClaim = &c
	}
	if s.ReleasePastPeaks != nil {
		on := *s.ReleasePastPeaks
		s.ReleasePastPeaks = &on
	}
	if s.Borrow != nil {
		on := *s.Borrow
		s.Borrow = &on
	}
	if s.Agent != nil {
		a := *s.Agent
		if a.Enabled != nil {
			on := *a.Enabled
			a.Enabled = &on
		}
		s.Agent = &a
	}
	return s
}

func cloneJobViews(jobs []JobView) []JobView {
	out := slices.Clone(jobs)
	for i := range out {
		out[i].Argv = slices.Clone(out[i].Argv)
		out[i].Locks = slices.Clone(out[i].Locks)
		if e := out[i].Exit; e != nil {
			c := *e
			out[i].Exit = &c
		}
	}
	return out
}

// Queue is the work queue as it stands now (Core.Queue; a client's replica
// answers it from the last QueueChanged).
func (m *Model) Queue() QueueView { return m.queueView() }

// jobOwner is what a job's owner resolves to: the fields of its JobView that
// come from the model's workspaces and sessions, not from the queue. All zero
// when no served session holds the owner.
type jobOwner struct {
	title       string
	workspace   string
	workspaceID WorkspaceID
}

// jobOwners resolves the owners of jobs by identity, as lookup does (the
// first served session holding an ID, by the ID idOf gives it: a workspace
// registered again is resolved in the Sync that serves it, before its views
// have named its sessions), to each one's title, its workspace's
// label and its workspace's ID. It builds one map for the whole call, not a
// walk of every workspace per job, and none (nil, which every lookup answers
// with the zero jobOwner) when no job has an owner. The view (queueView) and
// the publisher's owner signature (queueOwners) both read it, so they can't
// disagree.
func (m *Model) jobOwners(jobs []sched.Record) map[InstanceID]jobOwner {
	owned := false
	for i := range jobs {
		if jobs[i].Owner != 0 {
			owned = true
			break
		}
	}
	if !owned {
		return nil
	}
	owners := map[InstanceID]jobOwner{}
	for _, ws := range m.workspaces {
		label, wsID := ws.Label(), m.wsIDOf(ws)
		for _, inst := range ws.insts {
			id := m.idOf(inst) // what a client's view of the session names it, assigned if the views have not yet
			if _, held := owners[id]; id == 0 || held {
				continue
			}
			owners[id] = jobOwner{title: inst.Title, workspace: label, workspaceID: wsID}
		}
	}
	return owners
}

// queueOwners is the owner each job of the store resolves to, in store
// order. publishQueue compares it with the last published one, since a
// rename, an unregister or a kill's completion changes it without bumping
// the queue's revision.
func (m *Model) queueOwners() []jobOwner {
	jobs := m.queue.store.Jobs
	byID := m.jobOwners(jobs)
	owners := make([]jobOwner, len(jobs))
	for i := range jobs {
		owners[i] = byID[InstanceID(jobs[i].Owner)]
	}
	return owners
}

// queueRev is the revision of the queue as last changed.
func (m *Model) queueRev() uint64 { return m.queue.rev }

// queueView builds the published view of m.queue: the running jobs by
// start, the waiting ones (queued and held) in queue order, then the finished
// ones, newest end first. It copies everything it holds, and never the environment, which no
// record keeps.
func (m *Model) queueView() QueueView {
	q := m.queue
	v := QueueView{
		Host:     q.host,
		Settings: cloneSchedulerSettings(q.settings),
		Policy:   q.policy,
		Paused:   q.paused,
		Learning: q.learningOff(),
		Agent:    m.agentView(time.Now()),
		Dir:      q.dir,
	}
	if queueGOOS == "linux" && q.policy.Contain {
		v.Uncontained = q.containWhy(q.policy)
	}
	v.LadderErr = q.ladderErr
	var running, queued, finished []sched.Record
	for _, r := range q.store.Jobs {
		switch r.State {
		case sched.Running:
			running = append(running, r)
		case sched.Queued, sched.Held:
			queued = append(queued, r)
		default:
			finished = append(finished, r)
		}
	}
	slices.SortStableFunc(running, func(a, b sched.Record) int {
		return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.ID, b.ID))
	})
	slices.SortStableFunc(queued, func(a, b sched.Record) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.ID, b.ID))
	})
	slices.SortStableFunc(finished, func(a, b sched.Record) int {
		return cmp.Or(b.Ended.Compare(a.Ended), cmp.Compare(b.ID, a.ID))
	})
	byID := m.jobOwners(q.store.Jobs)
	now := time.Now()
	var starts map[sched.JobID]time.Time
	if g, ok := m.greedyInputs(q.policy, now); ok {
		v.Greedy, v.BudgetKB, v.CPUPressure = true, g.BudgetKB, g.CPUPressure
		var preds []sched.Prediction
		var end time.Time
		for _, p := range g.Running {
			preds = append(preds, p)
			end = later(end, p.End())
		}
		v.PeakKB = sched.PeakSum(preds, now, end)
		for _, r := range running {
			if p, ok := g.Running[r.ID]; ok && r.Borrower {
				v.BorrowedKB += sched.PeakSum([]sched.Prediction{p}, now, p.End())
			}
		}
		starts = sched.ForecastGreedy(q.store.Jobs, q.policy, now, g, m.usualOf, m.hostUsual())
	} else {
		starts = sched.Forecast(q.store.Jobs, q.policy, now, q.holding, q.limits, m.usualOf, m.hostUsual())
	}
	for _, r := range slices.Concat(running, queued, finished) {
		jv := m.queueJobView(q, r, byID)
		if r.State.Waiting() {
			jv.StartsAt = starts[r.ID]
		}
		if r.State == sched.Running && !r.Remote() {
			// A job a worker holds claims nothing of this host's.
			v.Claimed.CPUs += jv.Need.CPUs
			v.Claimed.MemoryGB += jv.Need.MemoryGB
			v.Claimed.IOSlots += jv.Need.IOSlots
			held := jv.Need
			if jv.Holds != (sched.Need{}) {
				held = jv.Holds
			}
			v.Held.CPUs += held.CPUs
			v.Held.MemoryGB += held.MemoryGB
			v.Held.IOSlots += held.IOSlots
			v.UsedCPU += jv.CPU
			v.UsedRSSKB += jv.RSSKB
		}
		v.Jobs = append(v.Jobs, jv)
	}
	return v
}

// hostUsual is the forecast's duration for a job with none: the median of
// every belief's usual duration on this host, or 5 minutes with none.
func (m *Model) hostUsual() time.Duration {
	var all []time.Duration
	for i := range m.queue.beliefs.Beliefs {
		if u, _, n, _ := sched.Usual(&m.queue.beliefs.Beliefs[i], nil, 0); n > 0 {
			all = append(all, u)
		}
	}
	if len(all) == 0 {
		return 5 * time.Minute
	}
	slices.Sort(all)
	return all[len(all)/2]
}

// queueJobView is the view of record r. Only a running job has usage, and
// only a queued one has a reason to wait: a stale entry for a job that has
// moved on is not shown. A queued job the last pass said nothing about,
// while admission is paused, waits for that. owners is jobOwners' answer.
func (m *Model) queueJobView(q *queueState, r sched.Record, owners map[InstanceID]jobOwner) JobView {
	jv := JobView{
		ID:           r.ID,
		State:        r.State,
		Description:  r.Description,
		Argv:         slices.Clone(r.Argv),
		Cwd:          r.Cwd,
		Owner:        InstanceID(r.Owner),
		Agent:        r.Agent,
		Claim:        r.Claim,
		Need:         r.Claim.Need(q.policy.Caps),
		Submitted:    r.Submitted,
		Started:      r.Started,
		Ended:        r.Ended,
		Failure:      r.Failure,
		CancelReason: r.CancelReason,
		PeakRSSKB:    r.PeakRSSKB,
		LogPath:      filepath.Join(sched.JobDir(q.dir, r.ID), sched.LogFile),
		Kind:         r.Kind,
		Notice:       r.Notice,
		NoticeWhy:    r.NoticeWhy,
		Signature:    r.Signature,
		Sizing:       r.Sizing,
		Sources:      r.Sources,
		Learned:      r.Learned,
		FamilyRuns:   r.FamilyRuns,
		AboveCap:     r.AboveCap,
		BelowKB:      r.BelowKB,
		Unsized:      r.Unsized,
		AgentWhy:     r.AgentWhy,
		Spare:        r.Spare,
		Explored:     r.Explored,
		After:        r.After,
		Ready:        r.Ready,
		Unit:         r.Unit,
		Uncontained:  r.Uncontained,
		Attempt:      r.Attempt,
		Rung:         r.Rung,
		Requeues:     r.Requeues,
		LastRequeue:  r.LastRequeue,
		Requeued:     r.Requeued,
		NoRequeue:    r.NoRequeue,
		Borrower:     r.Borrower,
		LentAt:       r.LentAt,
		GaveBack:     r.GaveBack,
		Locks:        slices.Clone(r.Locks),

		Forced:         r.Forced,
		Parked:         r.Parked,
		Unparked:       r.Unparked,
		PausedAt:       r.PausedAt,
		PauseReclaimed: r.PauseReclaimed,
		Control:        r.Control,
		ControlErr:     r.ControlErr,
	}
	if r.Exit != nil {
		e := *r.Exit
		jv.Exit = &e
	}
	b := q.beliefOf(r.Signature)
	var family *sched.Belief
	if b != nil {
		family = q.familyPool(b.Signature)
	}
	var src sched.DurationSource
	jv.Usual, jv.P90, _, src = sched.Usual(b, family, r.Claim.CPUs)
	jv.UsualFromPrior, jv.UsualFromFamily = src == sched.DurationPrior, src == sched.DurationFamily
	jv.Family = q.familyLabel(b)
	jv.OverdueAfter = sched.OverdueAfter(b, r.Claim.CPUs)
	if jv.OverdueAfter > 0 {
		// Paused and lent time is no running time (job controls spec §7.3,
		// memory borrowing spec §6.4).
		now := time.Now()
		jv.OverdueAfter += r.PausedFor(now) + r.LentFor(now)
	}
	o := owners[jv.Owner]
	jv.OwnerTitle, jv.OwnerWorkspace, jv.OwnerWorkspaceID = o.title, o.workspace, o.workspaceID
	switch r.State {
	case sched.Running:
		u := q.usage[r.ID]
		jv.RSSKB, jv.CPU = u.RSSKB, u.CPU
		if h, ok := q.holding[r.ID]; ok && h != jv.Need {
			jv.Holds = h
		}
	case sched.Queued:
		jv.Ideal = sched.SpareWidth(r, b)
		if q.policy.Explore {
			jv.Explore = sched.ExploreWidth(r, b, q.policy.Caps.CPUs)
		}
	}
	jv.Waiting = q.waitingOf(r)
	jv.NoRoom = r.State == sched.Queued && q.noRoom[r.ID].shown
	return jv
}

// waitingOf is why r waits: a held job for its prerequisite, a queued one
// for what the last admission pass said, or the pause; "" for any other.
func (q *queueState) waitingOf(r sched.Record) string {
	switch r.State {
	case sched.Held:
		return q.heldWaiting(r)
	case sched.Queued:
		if w := q.waiting[r.ID]; w != "" || q.paused == "" {
			return w
		}
		return "admission paused: " + q.paused
	}
	return ""
}

// ShortAgent is a subagent's ID as the job views show it: its first 7
// characters, enough to tell one session's subagents apart.
func ShortAgent(id string) string {
	if len(id) <= 7 {
		return id
	}
	return id[:7]
}
