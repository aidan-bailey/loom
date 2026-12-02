package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/flow"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
)

// FlowSubmit is what `loom flow submit` sends (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md T2): the design
// session's launch ($LOOM_LAUNCH), the worktree (the repository top the
// command ran in), the plan and the spec as repo-relative clean slash paths,
// the plan's part and budget line, the skeleton's stories as the first gate
// shows them, and the estimate's text.
type FlowSubmit struct {
	Launch   string
	Worktree string
	Plan     string
	Spec     string
	Part     string
	Budget   string
	Stories  []flowpipe.Entry
	Estimate string
}

// The state dir's resolver and the id's chooser; a test swaps them, as it
// does the variables of flows.go.
var (
	submitStateDir = flowview.StateDir
	submitNextID   = flowpipe.NextID
)

// submitStateTimeout bounds the state dir's resolution: flowview.StateDir
// runs git with no timeout of its own, and the hold is daemon-wide, so one
// stuck call would refuse every worktree's submit until the daemon restarts.
var submitStateTimeout = 30 * time.Second

// flowSubmitResult is a submit job's result: the session it ran for, the base
// name of the record written (empty on a refusal) and the refusal.
type flowSubmitResult struct {
	id   InstanceID
	inst *session.Instance
	file string
	err  error
}

// SubmitFlow writes the pipeline record for the design session submit.Launch
// resolves to (spec T2). Every refusal before the job matches ErrRefused and
// changes nothing; the Reply's ID is the session's.
func (m *Model) SubmitFlow(submit FlowSubmit, req ReqID) {
	if submit.Launch == "" {
		m.refuse(req, 0, errors.New("no launch: loom flow submit runs inside a session loom launched ($LOOM_LAUNCH)"))
		return
	}
	inst := m.instByLaunch(submit.Launch)
	if inst == nil {
		m.refuse(req, 0, errors.New("the launch is no served session's"))
		return
	}
	if want := config.CanonicalPath(submit.Worktree); want == "" || want != config.CanonicalPath(inst.GetWorktreePath()) {
		m.refuse(req, 0, fmt.Errorf("%s is not %s's worktree", submit.Worktree, inst.Title))
		return
	}
	for _, p := range []struct{ name, value string }{{"plan", submit.Plan}, {"spec", submit.Spec}} {
		if !cleanRepoPath(p.value) {
			m.refuse(req, 0, fmt.Errorf("the %s path %q is not a clean path inside the worktree", p.name, p.value))
			return
		}
	}
	if _, _, ok := flowLookable(inst); !ok {
		m.refuse(req, 0, fmt.Errorf("%s is not a session the board shows flows for: %s", inst.Title, notLookableWhy(inst)))
		return
	}
	if m.flowSubmitting {
		m.refuse(req, 0, errors.New("a submit is in flight; try again when it has ended"))
		return
	}
	m.flowSubmitting = true
	id := m.idOf(inst)
	// The job reads no model state: all it needs is captured here.
	title, account, session := inst.Title, inst.Account(), uint64(id)
	submit.Stories = slices.Clone(submit.Stories)
	m.spawn(m.track(req, id, func() any {
		return submitFlowJob(inst, id, submit, session, title, account)
	}))
}

// submitFlowJob writes the submitted record for the session: it resolves the
// state dir, refuses a live or an unreadable record, takes a free id and
// creates the record, which never replaces one another writer made. It reads
// no model state; every refusal names the worktree and writes nothing.
func submitFlowJob(inst *session.Instance, id InstanceID, submit FlowSubmit, session uint64, title, account string) flowSubmitResult {
	refused := func(format string, args ...any) flowSubmitResult {
		return flowSubmitResult{id: id, inst: inst, err: refusedError{fmt.Errorf("%s: "+format, append([]any{submit.Worktree}, args...)...)}}
	}
	state, err := resolveStateDir(submit.Worktree)
	if err != nil {
		return refused("%w", err)
	}
	files, err := flowpipe.List(state)
	if err != nil {
		return refused("%w", err)
	}
	for _, f := range files {
		if f.Err != nil {
			return flowSubmitResult{id: id, inst: inst, err: refusedError{fmt.Errorf("%s has an unreadable pipeline record, %s: fix or remove it first", submit.Worktree, filepath.Base(f.Path))}}
		}
		if f.Rec.Live() {
			return flowSubmitResult{id: id, inst: inst, err: refusedError{fmt.Errorf("%s has a live pipeline, %s (%s)", submit.Worktree, f.Rec.ID, f.Rec.State)}}
		}
	}
	rid, err := submitNextID(state, strings.TrimSuffix(path.Base(submit.Plan), ".md"))
	if err != nil {
		return refused("%w", err)
	}
	p := flowpipe.Path(state, rid)
	err = flowpipe.Create(p, &flowpipe.Record{
		Schema: flowpipe.Schema, ID: rid, State: flowpipe.StateSubmitted,
		Plan: submit.Plan, Spec: submit.Spec, Part: submit.Part, Budget: submit.Budget,
		Stories: submit.Stories, Estimate: submit.Estimate,
		Session: session, Title: title, Account: account,
		Submitted: flowNow().UTC().Format(time.RFC3339),
	})
	switch {
	case errors.Is(err, os.ErrExist):
		return refused("the pipeline record %s was made meanwhile; try again", rid)
	case err != nil:
		return refused("save the pipeline record: %w", err)
	}
	return flowSubmitResult{id: id, inst: inst, file: filepath.Base(p)}
}

// resolveStateDir runs submitStateDir in a goroutine and waits for it up to
// submitStateTimeout; an abandoned call only resolves a directory, writes
// nothing, and its answer is dropped (the channel is buffered).
func resolveStateDir(worktree string) (string, error) {
	type answer struct {
		dir string
		err error
	}
	ch := make(chan answer, 1)
	resolve := submitStateDir // read here: the abandoned call outlives this one
	go func() {
		dir, err := resolve(worktree)
		ch <- answer{dir, err}
	}()
	timer := time.NewTimer(submitStateTimeout)
	defer timer.Stop()
	select {
	case a := <-ch:
		return a.dir, a.err
	case <-timer.C:
		return "", fmt.Errorf("the state dir was not resolved within %s", submitStateTimeout)
	}
}

// cleanRepoPath reports whether p is a non-empty, relative, clean slash path
// that stays inside the worktree.
func cleanRepoPath(p string) bool {
	return p != "" && !path.IsAbs(p) && path.Clean(p) == p && filepath.IsLocal(p)
}

// notLookableWhy says why flowLookable refused inst.
func notLookableWhy(inst *session.Instance) string {
	switch {
	case inst.IsWorkspaceTerminal:
		return "it is a workspace terminal"
	case !inst.Started():
		return "it has not started"
	}
	switch inst.GetStatus() {
	case session.Loading:
		return "it is loading"
	case session.Deleting:
		return "it is being deleted"
	case session.Recoverable:
		return "it is recoverable, not running"
	}
	return "it has no worktree with a base commit"
}

// deliverFlowSubmit clears the daemon-wide hold, whatever the job did, and
// asks for a flow look at a session still held, so the gate's card reaches the
// board without waiting for a tick. It never calls flowsOf: a session a kill
// removed from m.flows gets no flowState back.
func (m *Model) deliverFlowSubmit(r flowSubmitResult) {
	m.flowSubmitting = false
	if r.err == nil && m.holding(r.inst) != nil {
		m.wantFlowLook(r.inst)
	}
}

// recheckSubmit turns a success for a session no workspace holds, or whose
// flows flowLookable now refuses, into a refusal: the record stays, since
// nothing is deleted on a guess, but no gate will show for it.
func (m *Model) recheckSubmit(res flowSubmitResult) flowSubmitResult {
	if res.err != nil {
		return res
	}
	if _, _, ok := flowLookable(res.inst); m.holding(res.inst) == nil || !ok {
		res.err = refusedError{fmt.Errorf("%s ended while its submit ran; the record %s was written and no gate will show for it: remove it by hand", res.inst.Title, res.file)}
	}
	return res
}

// gitDirTimeout bounds flowGitDir's git call.
const gitDirTimeout = 10 * time.Second

// flowGitDir is worktree's absolute git directory (`git rev-parse
// --absolute-git-dir`): for a linked worktree <main>/.git/worktrees/<name>,
// where a pipeline's flow copy lives. An error when git fails or times out,
// prints nothing or prints a path that is not absolute, never a guess. It
// only reads, and runs on a job: the loop never calls it.
func flowGitDir(worktree string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitDirTimeout)
	defer cancel()
	out, err := internalexec.GitCommand(ctx, worktree, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if line := refusalLine(string(ee.Stderr)); line != "" {
				err = errors.New(line)
			}
		}
		return "", fmt.Errorf("the git directory of %s: %w", worktree, err)
	}
	dir := strings.TrimSpace(string(out))
	switch {
	case dir == "":
		return "", fmt.Errorf("the git directory of %s: git printed nothing", worktree)
	case !filepath.IsAbs(dir):
		return "", fmt.Errorf("the git directory of %s: git printed %q, which is not absolute", worktree, dir)
	}
	return dir, nil
}

// lookGitDir is flowGitDir as the look's job calls it; a test swaps it.
var lookGitDir = flowGitDir

// errGitDirUnknown is why a pipeline's environment can't be built before a
// flow look has read the worktree's git dir; a caller tells it from the final
// refusals with errors.Is.
var errGitDirUnknown = errors.New("the worktree's git directory is not known yet: no flow look has read it")

// flowGitDirOf is the git dir inst's last successful flow look read, and
// whether it is known; no I/O.
func (m *Model) flowGitDirOf(inst *session.Instance) (string, bool) {
	fs := m.flows[m.idOf(inst)]
	if fs == nil || fs.gitDir == "" {
		return "", false
	}
	return fs.gitDir, true
}

// pipelineEnv is the environment added to the daemon's for a flow command
// run for rec's pipeline: its flow copy as the flow root, its launch (which
// makes the design session the owner of every job the engine submits) and its
// account's entries, in that order. It refuses, with a nil slice, a record
// with no launch, one no longer live, an id that is no plain name, an unknown
// git dir (errGitDirUnknown) and an account the registry lacks, never the
// default account in its place. It does no I/O and never stats the copy, and
// never reads the instance's own launch or flow root.
func (m *Model) pipelineEnv(inst *session.Instance, rec *flowpipe.Record) ([]string, error) {
	switch {
	case rec.Launch == "":
		return nil, errors.New("the pipeline has no launch yet")
	case !rec.Live():
		return nil, errors.New("the pipeline has ended")
	case !flowpipe.PlainID(rec.ID):
		return nil, errors.New("the pipeline's id is not a plain name")
	}
	gitDir, ok := m.flowGitDirOf(inst)
	if !ok {
		return nil, errGitDirUnknown
	}
	acct, err := m.accountEnv(rec.Account)
	if err != nil {
		return nil, fmt.Errorf("the pipeline's account: %w", err)
	}
	env := []string{flow.EnvRoot + "=" + flowpipe.CopyDir(gitDir, rec.ID), claudemod.EnvLaunch + "=" + rec.Launch}
	return append(env, acct...), nil
}

// pipelineChange edits a record freshly loaded by a savePipeline job and says
// whether to save it. It reads no model state and does no I/O: it runs on a
// job.
type pipelineChange func(rec *flowpipe.Record) bool

// pipeOp is one write queued for a record's path: a save (change set) or a
// removal (ok set), the session to look at after it, and what to tell its
// caller.
type pipeOp struct {
	inst   *session.Instance
	path   string
	change pipelineChange
	ok     func(rec *flowpipe.Record) error
	done   func(err error)
}

// pipeWrite is the queue of one record path: busy while one op's job is in
// flight, the rest waiting in call order.
type pipeWrite struct {
	busy    bool
	waiting []pipeOp
}

// pipelineSaveResult is a pipeline write job's result: changed says the file
// was saved or removed.
type pipelineSaveResult struct {
	inst    *session.Instance
	path    string
	changed bool
	err     error
	done    func(error)
}

// savePipeline is savePipelineThen with no done.
func (m *Model) savePipeline(inst *session.Instance, path string, change func(rec *flowpipe.Record) bool) {
	m.savePipelineThen(inst, path, change, nil)
}

// savePipelineThen is the one writer of an existing pipeline record: calls on
// one path (saves and removals) run one at a time, in call order, each in a
// job that loads the record afresh, calls change on it and saves it only when
// change returns true, so no write is built from an earlier snapshot. A
// failed load or save is logged and the next look derives the move again;
// after a change the model asks for a flow look of inst. done, when not nil,
// is called once on the loop when the job's result is delivered, after the
// path's queue advanced, with the load's or the save's error or nil. path must
// be absolute: a relative one runs nothing, and done is called at once with
// the error. It removes no flow copy.
func (m *Model) savePipelineThen(inst *session.Instance, path string, change func(rec *flowpipe.Record) bool, done func(err error)) {
	m.queuePipelineOp(pipeOp{inst: inst, path: path, change: change, done: done})
}

// removePipeline removes a record's file in savePipeline's order for path: its
// job runs after every write queued earlier, loads the record afresh, calls ok
// on it (no model state, no I/O) and removes the file only when ok returns
// nil. done is called once, on the loop, when the job's result is delivered,
// with nil only when the file is gone, else ok's, the load's or the removal's
// error, the file then as it was. A relative path calls done at once with an
// error.
func (m *Model) removePipeline(inst *session.Instance, path string, ok func(rec *flowpipe.Record) error, done func(err error)) {
	m.queuePipelineOp(pipeOp{inst: inst, path: path, ok: ok, done: done})
}

// queuePipelineOp runs op now when its path is idle, else queues it behind
// the ones in flight. The queue lives in the model: publishViews forgets a
// session's flowState, and a queue kept there would lose the done of every
// removal waiting in it.
func (m *Model) queuePipelineOp(op pipeOp) {
	if !filepath.IsAbs(op.path) {
		err := fmt.Errorf("the pipeline path is not absolute: %q", op.path)
		log.For("core").Warn("flow.pipeline_save_refused", "path", op.path, "err", err)
		if op.done != nil {
			op.done(err)
		}
		return
	}
	if m.pipeWrites == nil {
		m.pipeWrites = map[string]*pipeWrite{}
	}
	pw := m.pipeWrites[op.path]
	if pw == nil {
		pw = &pipeWrite{}
		m.pipeWrites[op.path] = pw
	}
	if pw.busy {
		pw.waiting = append(pw.waiting, op)
		return
	}
	pw.busy = true
	m.spawn(pipelineJob(op))
}

// pipelineJob is op's job: it reads no model state, only the file and what
// op's functions take (a record).
func pipelineJob(op pipeOp) Job {
	return func() any {
		res := pipelineSaveResult{inst: op.inst, path: op.path, done: op.done}
		rec, err := flowpipe.Load(op.path)
		if err != nil {
			res.err = err
			return res
		}
		if op.change != nil {
			if op.change(rec) {
				if res.err = flowpipe.Save(op.path, rec); res.err == nil {
					res.changed = true
				}
			}
			return res
		}
		if res.err = op.ok(rec); res.err != nil {
			return res
		}
		if res.err = os.Remove(op.path); res.err == nil {
			res.changed = true
		}
		return res
	}
}

// deliverPipelineSave logs a failed write, advances the path's queue (the next
// waiting op's job, or the entry's removal), asks for a flow look of a
// still-served session when the file changed, and last calls the op's done,
// which so sees the queue advanced and may queue a write itself.
func (m *Model) deliverPipelineSave(r pipelineSaveResult) {
	if r.err != nil {
		log.For("core").Warn("flow.pipeline_save_failed", "path", r.path, "err", r.err)
	}
	if pw := m.pipeWrites[r.path]; pw != nil {
		if len(pw.waiting) > 0 {
			next := pw.waiting[0]
			pw.waiting = pw.waiting[1:]
			m.spawn(pipelineJob(next))
		} else {
			delete(m.pipeWrites, r.path)
		}
	}
	if r.changed && m.holding(r.inst) != nil {
		m.wantFlowLook(r.inst)
	}
	if r.done != nil {
		r.done(r.err)
	}
}

// heldSubmit is a job submission waiting for its session's first flow look.
type heldSubmit struct {
	spec sched.Submit
	req  ReqID
}

// flowSeq numbering: a look started by wantFlowLook has the number
// flowState.lookSeq gave it, and the table of pipeline launches and the gate
// marks use it to tell a look that may have read what they await from one that
// cannot have.

// markPipeline takes the gate mark of pipeline pipe of session id: the loop
// holds it while a gate word's action runs, and the look makes no move of the
// record meanwhile. It reports false, changing nothing, when the mark is
// already set (also while its release is pending).
func (m *Model) markPipeline(id InstanceID, pipe string) bool {
	fs := m.flowsOf(id)
	if fs.acting[pipe] {
		return false
	}
	if fs.acting == nil {
		fs.acting = map[string]bool{}
	}
	fs.acting[pipe] = true
	return true
}

// pipelineActing reports whether pipe's gate mark is set.
func (m *Model) pipelineActing(id InstanceID, pipe string) bool {
	fs := m.flows[id]
	return fs != nil && fs.acting[pipe]
}

// unmarkPipeline releases pipe's mark, not at once: the action's own start or
// cancel changed the engine states and no look has seen it. It records the
// number of the first look that may clear the mark (one started after this
// call) and asks for a look; deliverFlowLook clears the mark when that look is
// delivered without an error.
func (m *Model) unmarkPipeline(id InstanceID, pipe string) {
	fs := m.flowsOf(id)
	if fs.unmarking == nil {
		fs.unmarking = map[string]uint64{}
	}
	fs.unmarking[pipe] = fs.lookSeq + 1
	if inst, _ := m.lookup(id); inst != nil {
		m.wantFlowLook(inst)
	}
}

// clearMarks clears the marks whose release a successful look numbered seq
// may clear, each with its pending release.
func (fs *flowState) clearMarks(seq uint64) {
	for pipe, first := range fs.unmarking {
		if seq >= first {
			delete(fs.unmarking, pipe)
			delete(fs.acting, pipe)
		}
	}
}

// holdLaunch records launch, a pipeline launch of session id that approve just
// minted, in the table instByLaunch answers from: only a look started after
// this call may judge it, since one already in flight cannot have read the
// record that carries it. Approve writes the record's Launch in a later job,
// so the entry is also kept while its pipeline's mark is set.
func (m *Model) holdLaunch(launch string, id InstanceID) {
	fs := m.flowsOf(id)
	if fs.launches == nil {
		fs.launches = map[string]uint64{}
	}
	fs.launches[launch] = fs.lookSeq + 1
}

// engineJobEnded reports whether engine job's queue record is finished or
// gone; a queue that is not loaded has no opinion, so false.
func (m *Model) engineJobEnded(job int64) bool {
	q := m.queue
	if q == nil || !q.ready() {
		return false
	}
	i := q.index(sched.JobID(job))
	return i < 0 || q.store.Jobs[i].State.Finished()
}

// rebuildLaunches replaces the session's table of pipeline launches after a
// successful look: the launches of the look's records that carry
// LaunchOf(id, <their id>) and are live, or not live while the pipeline's
// shown engine job has not ended in the queue; plus every old entry that only
// a later look may judge (its number is above the look's) and every old entry
// whose pipeline's mark is set.
func (m *Model) rebuildLaunches(id InstanceID, fs *flowState, r flowLookResult) {
	next := map[string]uint64{}
	for _, s := range r.sums {
		rec := s.Pipeline
		if rec == nil || rec.Launch == "" || rec.Launch != flowpipe.LaunchOf(uint64(id), rec.ID) {
			continue
		}
		engine := s.EnginePipeline == rec.ID && s.Engine != 0 && !m.engineJobEnded(s.Engine)
		if rec.Live() || engine {
			next[rec.Launch] = 0
		}
	}
	for launch, n := range fs.launches {
		if _, ok := next[launch]; ok {
			continue
		}
		_, pipe, _ := flowpipe.ParseLaunch(launch)
		if n > r.seq || fs.acting[pipe] {
			next[launch] = n
		}
	}
	fs.launches = next
}

// holdSubmit holds spec, a job submission whose launch is a pipeline's, off
// the loop's wait until its session's first flow look since boot is
// delivered, and asks for that look: a submission before it cannot be judged
// against a table no look has built. It reports whether it held. Nothing is
// held for a session no look will serve (it is refused at once), nor once a
// look was delivered. The list lives in the model, never the session's
// flowState, which publishViews forgets.
func (m *Model) holdSubmit(spec sched.Submit, req ReqID) bool {
	if !flowLooksOn {
		return false
	}
	sess, _, ok := flowpipe.ParseLaunch(spec.Launch)
	if !ok {
		return false
	}
	id := InstanceID(sess)
	inst, _ := m.lookup(id)
	if inst == nil || !flowLookServes(inst) {
		return false
	}
	if fs := m.flows[id]; fs != nil && fs.looked {
		return false
	}
	if m.heldSubmits == nil {
		m.heldSubmits = map[InstanceID][]heldSubmit{}
	}
	m.heldSubmits[id] = append(m.heldSubmits[id], heldSubmit{spec: spec, req: req})
	m.wantFlowLook(inst)
	return true
}

// releaseHeldSubmits judges session id's held submissions, in order, through
// SubmitJob.
func (m *Model) releaseHeldSubmits(id InstanceID) {
	held := m.heldSubmits[id]
	delete(m.heldSubmits, id)
	for _, h := range held {
		m.SubmitJob(h.spec, h.req)
	}
}

// heldIDs is the sessions with held submissions, in order.
func (m *Model) heldIDs() []InstanceID {
	ids := make([]InstanceID, 0, len(m.heldSubmits))
	for id := range m.heldSubmits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// releaseGoneSubmits releases the held submissions of every session no
// workspace holds any more: a refusal, since the hold is not made for it.
func (m *Model) releaseGoneSubmits() {
	for _, id := range m.heldIDs() {
		if inst, _ := m.lookup(id); inst == nil {
			m.releaseHeldSubmits(id)
		}
	}
}

// releaseStrandedSubmits, on the tick, releases the held submissions of each
// session that is forgotten, that no look will serve any more (it went
// Recoverable or Deleting) or whose first look has been delivered, so no
// request waits on a look that never comes.
func (m *Model) releaseStrandedSubmits() {
	for _, id := range m.heldIDs() {
		inst, _ := m.lookup(id)
		fs := m.flows[id]
		if inst == nil || !flowLookServes(inst) || (fs != nil && fs.looked) {
			m.releaseHeldSubmits(id)
		}
	}
}

// seenCopy is a copy of s, so a job built now holds no pointer a later look
// replaces.
func seenCopy(s *flowpipe.Seen) *flowpipe.Seen {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

// movePipelines saves the moves of each live, readable pipeline of the last
// look whose engine state exists and that no gate action holds: it dry-runs
// flowpipe.Move on a copy of the record, and only a record that moves is
// queued through savePipeline, whose job runs Move again on the freshly
// loaded record with the look's two engine states, so no write is made from
// the look's snapshot and an idle look is free. A record the look could not
// move (PipelineErr: its engine state is gone), a newer one and one that is
// not live move nothing.
func (m *Model) movePipelines(inst *session.Instance, fs *flowState) {
	id := m.idOf(inst)
	for _, s := range fs.sums {
		rec := s.Pipeline
		if rec == nil || !rec.Live() || rec.Newer() || s.PipelineErr != "" || m.pipelineActing(id, rec.ID) {
			continue
		}
		now := flowNow()
		cp := *rec
		if changed, _ := flowpipe.Move(&cp, s.PipelineDraft, s.PipelineRun, now); !changed {
			continue
		}
		draft, run := seenCopy(s.PipelineDraft), seenCopy(s.PipelineRun)
		m.savePipeline(inst, s.PipelinePath, func(r *flowpipe.Record) bool {
			// The look's own Move error is already PipelineErr.
			changed, _ := flowpipe.Move(r, draft, run, now)
			return changed
		})
	}
}

// removePipelineCopy removes a pipeline's flow copy; a test swaps it.
var removePipelineCopy = flowpipe.RemoveCopy

// endedCopies is, on a look's job, the ids of sums' pipelines that are neither
// live nor newer and whose flow copy under gitDir exists as a directory.
func endedCopies(gitDir string, sums []flowview.Summary) []string {
	var ids []string
	for _, s := range sums {
		rec := s.Pipeline
		if rec == nil || rec.Live() || rec.Newer() || !flowpipe.PlainID(rec.ID) || slices.Contains(ids, rec.ID) {
			continue
		}
		if st, err := os.Stat(flowpipe.CopyDir(gitDir, rec.ID)); err == nil && st.IsDir() {
			ids = append(ids, rec.ID)
		}
	}
	return ids
}

// copyRemoveResult is a flow copy's removal job's result.
type copyRemoveResult struct {
	inst *session.Instance
	id   string
	err  error
}

// removeEndedCopies queues, in the background, the removal of each ended
// pipeline's flow copy that the look noted and that is not being removed
// already, once its engine's job has ended in the queue: the engine command's
// last step (the run's record, its costs, its roster) still needs its flow
// root. A pipeline whose shown engine is another's, or that shows none, has no
// engine of the summary's to wait for. A copy of a record the look does not
// show is left for the worktree's removal. The next look asks again after a
// failure.
func (m *Model) removeEndedCopies(inst *session.Instance, fs *flowState, r flowLookResult) {
	if fs.gitDir == "" {
		return
	}
	gitDir := fs.gitDir
	for _, id := range r.copies {
		if fs.removing[id] {
			continue
		}
		for _, s := range fs.sums {
			if s.Pipeline == nil || s.Pipeline.ID != id {
				continue
			}
			if s.EnginePipeline == id && s.Engine != 0 && !m.engineJobEnded(s.Engine) {
				break
			}
			if fs.removing == nil {
				fs.removing = map[string]bool{}
			}
			fs.removing[id] = true
			m.spawnBackground(func() any {
				return copyRemoveResult{inst: inst, id: id, err: removePipelineCopy(gitDir, id)}
			})
			break
		}
	}
}

// deliverCopyRemove clears the removal's flag, so the next look asks again,
// and logs a failure.
func (m *Model) deliverCopyRemove(r copyRemoveResult) {
	if fs := m.flows[m.idOf(r.inst)]; fs != nil {
		delete(fs.removing, r.id)
	}
	if r.err != nil {
		log.For("core").Warn("flow.pipeline_copy_failed", "id", r.id, "err", r.err)
	}
}

// flowEnvFor is the environment added to the daemon's for a flow command run
// for summary s of inst: the live pipeline's (pipelineEnv) when s shows that
// pipeline's own engine (its EnginePipeline is the record's id), with the one
// stat flowCommandEnv makes, on the loop, that proves its flow copy is still a
// flow root; every other summary's, a run started by hand after a pipeline was
// cancelled or ended among them, is the session's (flowCommandEnv).
func (m *Model) flowEnvFor(inst *session.Instance, s flowview.Summary) ([]string, error) {
	rec := s.Pipeline
	if rec == nil || !rec.Live() || rec.Newer() || s.EnginePipeline != rec.ID {
		return m.flowCommandEnv(inst)
	}
	env, err := m.pipelineEnv(inst, rec)
	if err != nil {
		return nil, err
	}
	if root := envValue(env, flow.EnvRoot); !flow.IsRoot(root) {
		return nil, fmt.Errorf("the pipeline's flow files are gone (%s is no flow root)", root)
	}
	return env, nil
}
