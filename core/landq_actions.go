package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/git"
)

// landqTailLines is how much of a check's failed first run an entry keeps.
const landqTailLines = 200

// landqDescriptionLimit is the most a check job's description may hold: the
// work queue's own limit (sched.Submit.Validate).
const landqDescriptionLimit = 200

// landqActionResult is one action's result, delivered on the loop by
// deliverLandqAction. ws and st are identity only: a result for a state that
// is no longer the live one (the switch turned off, the workspace unloaded)
// records nothing.
type landqActionResult struct {
	ws  *Workspace
	st  *landqState
	res landq.Result
}

// landqJob is what an off-loop action works from, captured on the loop: the
// repository, the workspace's config dir and base branch (its name "" until a
// poll resolved it, then resolved by the job), the entry as it stood after
// Begin, and the executor.
type landqJob struct {
	repo       string
	configDir  string
	configured string
	base       string
	entry      landq.Entry
	act        landq.Action
	r          internalexec.Executor
}

// landqRun carries out action a for ws's queue: Begin's state saved first
// (an action whose Begin could not be saved does not run), the in-flight bit
// set, then the kind's work. The git of every kind runs off the loop as a
// background job; a check's submit, a timeout's cancel and the kinds that are
// only a change of state run on the loop and deliver at once.
func (m *Model) landqRun(ws *Workspace, st *landqState, a landq.Action) {
	st.q = landq.Begin(st.q, a, time.Now())
	if err := m.landqSave(st); err != nil {
		return
	}
	st.acting = true
	entry, _ := st.q.Find(a.Entry)
	configured := ""
	if ws.cfg != nil {
		configured = ws.cfg.GetBaseBranch()
	}
	job := landqJob{
		repo: ws.ctx.RepoPath, configDir: ws.configDir(), configured: configured, base: st.base,
		entry: entry, act: a, r: m.landqExec(),
	}
	now := func(res landq.Result) {
		m.deliverLandqAction(landqActionResult{ws: ws, st: st, res: res})
	}
	later := func(run func(landqJob) landq.Result) {
		m.spawnBackground(func() any { return landqActionResult{ws: ws, st: st, res: run(job)} })
	}
	switch a.Kind {
	case landq.ActMerge:
		later(landqMerge)
	case landq.ActSelect:
		if m.landqChecksBusy(job.configDir) {
			now(landq.Result{Action: a, Busy: true})
			return
		}
		later(landqSelect)
	case landq.ActRun:
		if a.Attempt < 2 {
			now(landq.Result{Action: a})
			return
		}
		logPath := ""
		if first, ok := landqFirstRun(entry, a.Check); ok && m.queue.ready() {
			logPath = filepath.Join(m.queue.jobDir(sched.JobID(first.Job)), "output.log")
		}
		later(func(j landqJob) landq.Result { return landqRetryTail(j, logPath) })
	case landq.ActTimeout:
		res := landq.Result{Action: a}
		if err := m.landqCancelJob(a.Job, "because its land check ran past its timeout"); err != nil {
			res.Err = err.Error()
		}
		now(res)
	case landq.ActPush:
		later(landqPush)
	case landq.ActFastForward:
		later(landqFastForward)
	case landq.ActDeleteBranch:
		later(landqDeleteBranch)
	default: // ActStop, ActCancel, ActRestart, ActLanded: the result is the action
		now(landq.Result{Action: a})
	}
}

// landqChecksBusy reports whether any unfinished job of the work queue runs
// in a check's checkout under configDir: a sync would change the files under
// it. A queue not ready, or whose file did not load, can't say, so it is
// busy.
func (m *Model) landqChecksBusy(configDir string) bool {
	q := m.queue
	if !q.ready() || q.loadErr != nil {
		return true
	}
	root := filepath.Join(configDir, landqChecksDir) + string(filepath.Separator)
	for _, rec := range q.store.Jobs {
		if !rec.State.Finished() && strings.HasPrefix(filepath.Clean(rec.Cwd)+string(filepath.Separator), root) {
			return true
		}
	}
	return false
}

// landqMerge is ActMerge, off the loop: the entry's branch fetched (so a
// commit whose session is gone is still reachable; its error matters only
// when the commit is then missing), the commit required, and the --no-ff
// merge made in the queue's own detached checkout.
func landqMerge(j landqJob) landq.Result {
	res := landq.Result{Action: j.act}
	_, fetchErr := git.FetchBranch(j.repo, j.entry.Branch, j.r)
	found, err := git.CommitExists(j.repo, j.entry.Commit, j.r)
	switch {
	case err != nil:
		res.Err = err.Error()
		return res
	case !found && fetchErr != nil:
		res.Err = fmt.Sprintf("the commit can't be found, and the fetch of %s failed: %v", j.entry.Branch, fetchErr)
		return res
	case !found:
		res.Refused = "the commit can't be found"
		return res
	}
	merged, err := git.MergeNoFF(j.repo, filepath.Join(j.configDir, landqCheckoutDir), j.act.Base, j.entry.Commit, landq.MergeMessages(j.entry), j.r)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	res.Merge, res.Already, res.Conflicts, res.Refused = merged.SHA, merged.Already, merged.Conflicts, merged.Refused
	return res
}

// landqSelect is ActSelect, off the loop: the checks file read at the entry's
// base (origin's base as fetched for the merge), the land's changed paths,
// the merged tree's copy of the file parsed when the land changes it (only to
// refuse a land that leaves it invalid), the checks chosen, and each chosen
// check's checkout synced to the merge.
func landqSelect(j landqJob) landq.Result {
	res := landq.Result{Action: j.act}
	e := j.entry
	cfg, err := landqReadConfig(j.repo, e.Base, j.base, j.r)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	changed, err := git.ChangedPaths(j.repo, e.Base, e.Merge, j.r)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	if slices.Contains(changed, landq.ConfigFile) {
		data, err := git.ShowFile(j.repo, e.Merge, landq.ConfigFile, j.r)
		switch {
		case errors.Is(err, git.ErrNoSuchPath):
			res.InvalidConfig = "the land deletes " + landq.ConfigFile
			return res
		case err != nil:
			res.Err = err.Error()
			return res
		}
		if _, err := landq.ParseConfig(data); err != nil {
			res.InvalidConfig = err.Error()
			return res
		}
	}
	res.Checks, res.Skipped = cfg.Select(changed)
	for _, c := range res.Checks {
		if err := git.SyncDetachedWorktree(j.repo, landqCheckDir(j.configDir, c.Name), e.Merge, j.r); err != nil {
			return landq.Result{Action: j.act, Err: err.Error()}
		}
	}
	return res
}

// landqCheckDir is check name's checkout under the workspace's config dir.
func landqCheckDir(configDir, name string) string {
	return filepath.Join(configDir, landqChecksDir, name)
}

// landqFirstRun is the first run of the entry's check name.
func landqFirstRun(e landq.Entry, name string) (landq.Run, bool) {
	for _, c := range e.Checks {
		if c.Name == name && len(c.Runs) > 0 {
			return c.Runs[0], true
		}
	}
	return landq.Run{}, false
}

// landqRetryTail is a retry's off-loop half: the first run's log tail and the
// tests its check's failure_pattern names in it. A log that can't be read is
// an empty tail, never an error: the retry still runs.
func landqRetryTail(j landqJob, logPath string) landq.Result {
	res := landq.Result{Action: j.act}
	if logPath == "" {
		return res
	}
	_, lines, err := readLogTail(logPath, landqTailLines)
	if err != nil {
		log.For("landq").Info("tail.unreadable", "path", logPath, "err", err)
		return res
	}
	res.FirstTail = lines
	for _, c := range j.entry.Checks {
		if c.Name == j.act.Check {
			res.FailedTests = landq.FailedTests(lines, c.FailurePattern)
		}
	}
	return res
}

// landqResolveBase is the job's base branch name: the one the last poll
// resolved, or resolved now.
func landqResolveBase(j landqJob) (string, error) {
	if j.base != "" {
		return j.base, nil
	}
	return landqBaseName(j.repo, j.configured, j.r)
}

// landqPush is ActPush, off the loop: a plain push of the merge the checks ran
// on to origin's base branch. The only call of git.PushBase.
func landqPush(j landqJob) landq.Result {
	res := landq.Result{Action: j.act}
	base, err := landqResolveBase(j)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	err = git.PushBase(j.repo, base, j.configured, j.act.Merge, j.r)
	var refused *git.PushRefusedError
	switch {
	case err == nil:
	case errors.Is(err, git.ErrBaseMoved):
		res.Moved = true
	case errors.As(err, &refused):
		res.Refused = refused.Output
	default:
		res.Err = err.Error()
	}
	return res
}

// landqFastForward is ActFastForward, off the loop: the owner's local base
// moved to what landed, by fast-forward only, with Land's rules.
func landqFastForward(j landqJob) landq.Result {
	res := landq.Result{Action: j.act}
	base, err := landqResolveBase(j)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	ff, err := git.FastForwardBase(j.repo, base, "", j.entry.Tip(), j.r)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	res.Checkout = &landq.CheckoutResult{Outcome: string(ff.Outcome), N: ff.N, Detail: ff.Detail}
	return res
}

// landqDeleteBranch is ActDeleteBranch, off the loop: origin's copy of the
// landed branch deleted while it is still at the landed commit.
func landqDeleteBranch(j landqJob) landq.Result {
	res := landq.Result{Action: j.act}
	base, err := landqResolveBase(j)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	deleted, why, err := git.DeleteRemoteBranch(j.repo, j.entry.Branch, j.entry.Commit, base, j.r)
	if err != nil {
		res.Err = err.Error()
		return res
	}
	res.Branch = &landq.BranchResult{Deleted: deleted, Why: why}
	return res
}

// landqCancelJob cancels a check's job. A job the queue no longer holds, or
// one that has finished, needs no cancel.
func (m *Model) landqCancelJob(id int64, reason string) error {
	q := m.queue
	if !q.ready() {
		return errQueueNotLoaded
	}
	i := q.index(sched.JobID(id))
	if i < 0 || q.store.Jobs[i].State.Finished() {
		return nil
	}
	return m.cancelJob(sched.JobID(id), reason)
}

// landqSubmit submits attempt of check c of entry e as a work-queue job: no
// owner, run on this host, its claim and locks from the check, in the
// check's own checkout, with the daemon's environment less the variable that
// marks the daemon's own children, and a key naming the workspace, entry,
// merge, check and attempt, so a submit retried after an error gets the same
// job back.
func (m *Model) landqSubmit(ws *Workspace, e landq.Entry, c landq.CheckRun, attempt int) (sched.JobID, error) {
	id, _, err := m.submitJob(sched.Submit{
		Argv:        slices.Clone(c.Command),
		Cwd:         landqCheckDir(ws.configDir(), c.Name),
		Env:         landqJobEnv(),
		Description: landqDescription(e, c.Name),
		Claim:       sched.Claim{CPUs: c.CPUs, MemoryGB: c.Mem},
		Locks:       slices.Clone(c.Locks),
		Key:         fmt.Sprintf("landq:%d:%d:%s:%s:%d", m.wsIDOf(ws), e.ID, e.Merge, c.Name, attempt),
		Placement:   sched.PlaceLocal,
	})
	return id, err
}

// landqJobEnv is a check job's environment: the daemon's own, less
// config.EnvDaemonChild, as flow's jobs get it. A job's shim adds nothing.
func landqJobEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == config.EnvDaemonChild
	})
}

// landqName is how an entry is named to people: its key, else its branch.
func landqName(e landq.Entry) string {
	if e.Key != "" {
		return e.Key
	}
	return e.Branch
}

// landqDescription is a check job's description, "land <KEY-N|branch>:
// <check>", the name cut so the whole fits the work queue's limit.
func landqDescription(e landq.Entry, check string) string {
	suffix := ": " + check
	name := landqName(e)
	if room := landqDescriptionLimit - utf8.RuneCountInString("land "+suffix); utf8.RuneCountInString(name) > room {
		name = string([]rune(name)[:max(room, 0)])
	}
	return "land " + name + suffix
}

// landqUnfinishedJobs is the set of jobs of entry id's runs still waiting or
// running in q.
func landqUnfinishedJobs(q landq.Queue, id int64) map[int64]bool {
	out := map[int64]bool{}
	e, ok := q.Find(id)
	if !ok {
		return out
	}
	for _, c := range e.Checks {
		for _, r := range c.Runs {
			if r.State == landq.RunWaiting || r.State == landq.RunRunning {
				out[r.Job] = true
			}
		}
	}
	return out
}

// deliverLandqAction records an action's result. The in-flight bit clears
// first, whatever the result is; a result for a state that is no longer live
// records nothing. A run's job is submitted here, on the loop, before Apply
// records it (and only while the entry still wants that attempt on that
// merge). Then Apply; every job of a run Apply ended (a stop, a cancel, a
// restart, a land) is cancelled; the queue is saved; the notices its change
// calls for are raised; and a change with no error ticks the queue again at
// once. An error waits for the next tick.
func (m *Model) deliverLandqAction(r landqActionResult) {
	r.st.acting = false
	st := m.landqOf(r.ws)
	if st != r.st {
		log.For("landq").Info("action.dropped", "workspace", r.ws.Name(), "kind", string(r.res.Action.Kind), "entry", r.res.Action.Entry)
		return
	}
	a := r.res.Action
	if a.Kind == landq.ActRun && r.res.Err == "" {
		m.landqSubmitRun(r.ws, st, &r.res)
	}
	if r.res.Err != "" {
		log.For("landq").Warn("action.failed", "workspace", r.ws.Name(), "kind", string(a.Kind), "entry", a.Entry, "err", r.res.Err)
	}
	now := time.Now()
	before := st.q
	open := landqUnfinishedJobs(before, a.Entry)
	st.q = landq.Apply(st.q, r.res, now)
	still := landqUnfinishedJobs(st.q, a.Entry)
	after, _ := st.q.Find(a.Entry)
	for id := range open {
		if still[id] {
			continue
		}
		if err := m.landqCancelJob(id, landqCancelReason(after)); err != nil {
			log.For("landq").Warn("cancel.failed", "job", id, "err", err)
		}
	}
	changed := !reflect.DeepEqual(before, st.q)
	if !changed {
		return
	}
	_ = m.landqSave(st)
	m.landqEntryNotices(r.ws, before, st.q, a.Entry)
	if r.res.Err == "" {
		m.landqKick()
	}
}

// landqSubmitRun submits the run res's ActRun asks for, filling res.Job, or
// res.Err with the submit's refusal. Nothing is submitted for an entry that no
// longer wants that attempt on that merge: Apply would not record the job.
func (m *Model) landqSubmitRun(ws *Workspace, st *landqState, res *landq.Result) {
	a := res.Action
	e, ok := st.q.Find(a.Entry)
	if !ok || e.State != landq.Checking || e.Merge != a.Merge {
		return
	}
	for _, c := range e.Checks {
		if c.Name != a.Check || len(c.Runs) != a.Attempt-1 {
			continue
		}
		id, err := m.landqSubmit(ws, e, c, a.Attempt)
		if err != nil {
			res.Err = fmt.Sprintf("check %s: submit: %v", c.Name, err)
			return
		}
		res.Job = int64(id)
		return
	}
}

// landqCancelReason is why the jobs of an entry's ended runs are cancelled, by
// the state Apply left it in.
func landqCancelReason(e landq.Entry) string {
	switch e.State {
	case landq.Cancelled:
		return "because its land was cancelled"
	case landq.Landed:
		return "because its land has landed"
	case landq.Merging:
		return "because its land merges again on a newer base"
	}
	return "because its land stopped"
}

// landqEntryNotices raises the notices a change to entry id calls for: a stop
// (conflict or failed) with its reason, and a land, once both after-steps are
// recorded, with its merge's short SHA and, unless the owner's checkout was
// fast-forwarded, what became of it.
func (m *Model) landqEntryNotices(ws *Workspace, before, after landq.Queue, id int64) {
	b, _ := before.Find(id)
	e, ok := after.Find(id)
	if !ok {
		return
	}
	name := landqName(e)
	if e.State != b.State && (e.State == landq.Conflict || e.State == landq.Failed) {
		text := fmt.Sprintf("%s stopped as %s: %s", name, e.State, e.StopReason)
		if e.StopDetail != "" {
			text += ": " + e.StopDetail
		}
		m.landqNotice(ws, text)
	}
	if e.State == landq.Landed && e.Finished() && !b.Finished() {
		text := fmt.Sprintf("%s landed as %s", name, landqShort(e.Tip()))
		if words := landqCheckoutWords(e.OwnerCheckout); words != "" {
			text += "; " + words
		}
		m.landqNotice(ws, text)
	}
}

// landqShort is a SHA cut to 12 characters for a notice.
func landqShort(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// landqCheckoutWords says what became of the owner's checkout, "" when it was
// fast-forwarded (nothing for the owner to do).
func landqCheckoutWords(c *landq.CheckoutResult) string {
	if c == nil {
		return ""
	}
	switch git.FFOutcome(c.Outcome) {
	case git.FFForwarded:
		return ""
	case git.FFRefMoved:
		return "your local branch, checked out nowhere, was moved to it"
	case git.FFUpToDate:
		return "your checkout already had it"
	case git.FFBehind:
		return fmt.Sprintf("your checkout has uncommitted changes, so it was left alone and is %s behind", plural(c.N, "land"))
	case git.FFDiverged:
		return fmt.Sprintf("your checkout has diverged by %s origin lacks, so it was left alone; those commits were not pushed", plural(c.N, "commit"))
	case git.FFBusy:
		return "your checkout was left alone: " + c.Detail
	case git.FFNoLocal:
		return "you have no local copy of the base branch"
	}
	if c.Detail != "" {
		return "your checkout was not updated: " + c.Detail
	}
	return "your checkout was not updated"
}
