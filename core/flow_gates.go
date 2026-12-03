package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
)

// The gates' words (spec docs/superpowers/specs/2026-11-25-flow-pipeline-design.md
// T5, T6, T7): AnswerFlow routes a gate or ended key to answerGate, which
// admits the word on the loop, marks the pipeline and runs the action in one
// job. The record is written only through savePipeline and removed only
// through removePipeline.

// wordSendBack is the model's name for a note at the first gate; it is no
// word a client sends.
const wordSendBack = "send-back"

// The seams of the gates' actions; a test swaps each.
const (
	// pipelineStartTimeout bounds `loom flow draft start` and `loom flow run
	// start`, which read the plan, check it and queue the engine.
	pipelineStartTimeout = 5 * time.Minute
	// launchSaveWait is how long approve's job waits for the record to hold
	// the launch before it starts the engine.
	launchSaveWait = 5 * time.Second
)

// runPipelineStart runs this binary's `loom flow <args>` in dir with env
// added to the daemon's environment, under pipelineStartTimeout, and returns
// its error, whose text is the command's first stderr line. A test swaps it.
var runPipelineStart = loomPipelineStart

func loomPipelineStart(dir string, env []string, args ...string) error {
	_, err := loomFlow(dir, env, pipelineStartTimeout, "", append([]string{"flow"}, args...)...)
	return err
}

// writeFlowCopy writes the flow tree a pipeline's agents run from; a test
// swaps it.
var writeFlowCopy = flow.Write

// gatePause is the pause job of approve: the model's own pause of the design
// session. A test swaps it.
var gatePause = func(m *Model, ws *Workspace, inst *session.Instance) Job { return m.pauseInst(ws, inst) }

// sendBackHeader is the line a send-back's message starts with; the note, as
// typed, follows on the next line.
const sendBackHeader = "From the owner, sending the skeleton back at the pipeline's first gate:"

// gateNoteCut is how many characters of an answer a refusal quotes.
const gateNoteCut = 40

// pipelineSummary is the summary of session id's last look whose record is
// pipeline; ok is false for none. It makes no flowState.
func (m *Model) pipelineSummary(id InstanceID, pipeline string) (flowview.Summary, bool) {
	if fs := m.flows[id]; fs != nil {
		for _, s := range fs.sums {
			if s.Pipeline != nil && s.Pipeline.ID == pipeline {
				return s, true
			}
		}
	}
	return flowview.Summary{}, false
}

// gateKeyNow is the key of rec's gate: the ended card's for an ended record,
// else the gate key of its state.
func gateKeyNow(rec *flowpipe.Record) string {
	if rec.State == flowpipe.StateEnded {
		return flowpipe.EndedKey(rec.ID)
	}
	return flowpipe.GateKey(rec.ID, rec.State)
}

// gateWordOf reads answer, trimmed and case-folded, as one of the four words.
func gateWordOf(answer string) (string, bool) {
	switch w := strings.ToLower(strings.TrimSpace(answer)); w {
	case flowpipe.WordApprove, flowpipe.WordStart, flowpipe.WordCancel, flowpipe.WordDone:
		return w, true
	}
	return "", false
}

// gateTakes is the kind a refusal names for a record in state, and the words
// that state takes (a note besides, at submitted).
func gateTakes(state string) (kind string, words []string) {
	switch state {
	case flowpipe.StateSubmitted:
		return FlowCardGateDraft, []string{flowpipe.WordApprove, flowpipe.WordCancel}
	case flowpipe.StateDrafted:
		return FlowCardGateRun, []string{flowpipe.WordStart, flowpipe.WordCancel}
	case flowpipe.StateEnded:
		return FlowCardPipelineEnded, []string{flowpipe.WordDone}
	case flowpipe.StateDrafting, flowpipe.StateRunning:
		return state, []string{flowpipe.WordCancel}
	}
	return state, nil
}

// cutChars is s cut to limit characters.
func cutChars(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit])
	}
	return s
}

// gateAction is what a gate word's job needs, all captured on the loop: the
// job reads no model state.
type gateAction struct {
	id         InstanceID
	inst       *session.Instance // for the result only
	title      string
	dir        string // the worktree
	gitDir     string
	rec        flowpipe.Record
	path       string
	draft, run *flowpipe.Seen
	key, word  string
	note       string
	now        time.Time
	env        []string
	launch     string // approve's
	pause      Job    // approve's pause job, nil when the session is paused already
	prev       session.Status
}

// gateResult is a gate action's result: always used as a *gateResult, so
// deliverGate can set err before the Reply reads it.
type gateResult struct {
	id         InstanceID
	inst       *session.Instance
	pipe, path string
	from       string
	err        error
	cause      string
	pause      any
	note       string
	failed     bool
	prev       session.Status
	revert     bool
	// word and at are what a successful cancel's save needs (deliverGate).
	word string
	at   time.Time
}

// result is a's empty result.
func (a *gateAction) result() *gateResult {
	return &gateResult{id: a.id, inst: a.inst, pipe: a.rec.ID, path: a.path, from: a.rec.State, word: a.word, at: a.now}
}

// refused settles r as a refusal of the action: no Failure is saved.
func (a *gateAction) refused(r *gateResult, err error) *gateResult {
	r.err = refusedError{fmt.Errorf("%s %s: %w", opAnswerFlow, a.title, err)}
	return r
}

// failure settles r as a failure of the action's own steps: cause is saved as
// the record's Failure.
func (a *gateAction) failure(r *gateResult, cause string) *gateResult {
	r.failed, r.cause = true, cause
	r.err = fmt.Errorf("%s %s: %s", opAnswerFlow, a.title, cause)
	return r
}

// gateFresh is the first step of every job that acts: it loads the record
// afresh and checks it (gateCheck). Its errors are refusals.
func gateFresh(a *gateAction) (*flowpipe.Record, error) {
	rec, err := flowpipe.Load(a.path)
	if err != nil {
		return nil, refusedError{fmt.Errorf("the pipeline's record can't be read: %w", err)}
	}
	if err := gateCheck(a, rec); err != nil {
		return nil, err
	}
	return rec, nil
}

// gateCheck applies the moves the look's two engine states give rec, then
// checks the action's key against what rec then holds. It reads no model
// state and does no I/O.
func gateCheck(a *gateAction, rec *flowpipe.Record) error {
	if _, err := flowpipe.Move(rec, a.draft, a.run, a.now); err != nil {
		return refusedError{err}
	}
	if now := gateKeyNow(rec); now != a.key {
		return refusedError{fmt.Errorf("%s's gate is %s, not %s; nothing was done", rec.ID, now, a.key)}
	}
	return nil
}

// releaseGateMark drops pipe's mark at once: for a refusal after the mark, and
// for an action that ran nothing a look has to see.
func (m *Model) releaseGateMark(id InstanceID, pipe string) {
	if fs := m.flows[id]; fs != nil {
		delete(fs.acting, pipe)
	}
}

// gateRefuse drops the mark and refuses the request.
func (m *Model) gateRefuse(req ReqID, id InstanceID, inst *session.Instance, pipe string, err error) {
	m.releaseGateMark(id, pipe)
	m.refuse(req, id, fmt.Errorf("%s %s: %w", opAnswerFlow, inst.Title, err))
}

// answerGate admits a gate word on the loop: identity, record, key, word and
// the session's state, in that order, then the mark, which comes before any
// other effect of the word, then the word's own checks and effects.
func (m *Model) answerGate(id InstanceID, pipe, key, answer string, req ReqID) {
	inst, ws, ok := m.admit(opAnswerFlow, id, req)
	if !ok {
		return
	}
	refuse := func(format string, args ...any) {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", opAnswerFlow, inst.Title, fmt.Sprintf(format, args...)))
	}
	s, found := m.pipelineSummary(id, pipe)
	if !found {
		refuse("%q is not a pipeline of the session's flows", pipe)
		return
	}
	rec := s.Pipeline
	switch {
	case s.PipelineErr != "":
		refuse("the pipeline's record can't be used: %s", s.PipelineErr)
		return
	case rec.Newer():
		refuse("the pipeline's record is from a newer loom")
		return
	case rec.Session != uint64(id):
		refuse("the pipeline belongs to another session")
		return
	}
	dir, _, lookable := flowLookable(inst)
	if !lookable {
		refuse("the session has no worktree to read its flows from")
		return
	}
	if now := gateKeyNow(rec); key != now {
		refuse("%s's gate is %s, not %s; nothing was done", rec.ID, now, key)
		return
	}
	word, isWord := gateWordOf(answer)
	kind, takes := gateTakes(rec.State)
	note := ""
	switch {
	case !isWord && rec.State != flowpipe.StateSubmitted:
		refuse("%s is not a word of %s", cutChars(answer, gateNoteCut), kind)
		return
	case !isWord && strings.TrimSpace(answer) == "":
		refuse("the note is empty")
		return
	case !isWord && len(answer) > flowpipe.MaxNote:
		refuse("the note is longer than %d KiB", flowpipe.MaxNote>>10)
		return
	case !isWord:
		word, note = wordSendBack, answer
	case !slices.Contains(takes, word):
		refuse("%s is not a word of %s", word, kind)
		return
	}
	if word == flowpipe.WordDone {
		// No job and no mark: the write and the look follow, and the card goes
		// with the next look. A second done changes nothing.
		m.savePipeline(inst, s.PipelinePath, func(r *flowpipe.Record) bool {
			if r.State != flowpipe.StateEnded || r.Dismissed {
				return false
			}
			r.Dismissed = true
			return true
		})
		m.reply(req, Reply{ID: id})
		return
	}
	if !m.markPipeline(id, rec.ID) {
		refuse("%s has a gate action in flight; nothing was done", rec.ID)
		return
	}
	cp := *rec
	cp.Stories = slices.Clone(rec.Stories)
	a := &gateAction{
		id: id, inst: inst, title: inst.Title, dir: dir, rec: cp, path: s.PipelinePath,
		draft: seenCopy(s.PipelineDraft), run: seenCopy(s.PipelineRun),
		key: key, word: word, note: note, now: flowNow(),
	}
	switch word {
	case flowpipe.WordApprove:
		if !m.gateApprove(a, ws, req) {
			return
		}
	case wordSendBack:
		m.gateSendBack(a, req)
		return
	case flowpipe.WordStart, flowpipe.WordCancel:
		if !m.gateRunEnv(a, req) {
			return
		}
	}
	m.spawn(m.track(req, id, func() any { return gateJob(a) }))
}

// gateJob runs a's word. Each word's own job replaces its refusal.
func gateJob(a *gateAction) *gateResult {
	switch a.word {
	case flowpipe.WordApprove:
		return gateApproveJob(a)
	case flowpipe.WordStart:
		return gateStartJob(a)
	case flowpipe.WordCancel:
		return gateCancelJob(a)
	}
	r := a.result()
	return a.refused(r, fmt.Errorf("%s is not wired yet", a.word))
}

// deliverGate settles a gate action's result on the loop: it puts back a status
// whose pause never ran, delivers the pause's result, drops the mark (a look
// that saw the action's effect clears it; the look the drop asks for is
// skipped while the session is Loading, so the pause comes first), and saves a
// failure or asks for a look.
func (m *Model) deliverGate(r *gateResult) {
	if r.note != "" {
		m.deliverSendBack(r)
	}
	// A successful cancel keeps its mark until its cancelled save has landed.
	cancelled := r.word == flowpipe.WordCancel && !r.failed && r.err == nil
	unmark := func() {
		if !cancelled && m.flows[r.id] != nil {
			m.unmarkPipeline(r.id, r.pipe)
		}
	}
	if m.holding(r.inst) == nil {
		unmark()
		return
	}
	if r.revert {
		if err := r.inst.TransitionTo(r.prev); err != nil {
			log.For("core").Warn("flow.gate_revert_failed", "err", err)
		}
		m.emit(Reactivated{ID: r.id})
		if ws := m.holding(r.inst); ws != nil && ws.storage != nil {
			if err := m.saveWS(ws); err != nil {
				m.notifyErr(err)
			}
		}
		m.emit(InstancesChanged{})
	}
	if r.pause != nil {
		m.Deliver(r.pause)
	}
	unmark()
	if r.failed {
		from, cause := r.from, r.cause
		m.savePipeline(r.inst, r.path, func(rec *flowpipe.Record) bool {
			if !rec.Live() || rec.State != from {
				return false
			}
			rec.Failure = cause
			return true
		})
		return
	}
	if cancelled {
		id, pipe, at := r.id, r.pipe, r.at.UTC().Format(time.RFC3339)
		m.savePipelineThen(r.inst, r.path, func(rec *flowpipe.Record) bool {
			if !rec.Live() {
				return false
			}
			rec.State, rec.Outcome, rec.EndedAt, rec.Failure = flowpipe.StateCancelled, "cancelled", at, ""
			return true
		}, func(error) {
			if m.flows[id] != nil {
				m.unmarkPipeline(id, pipe)
			}
		})
		return
	}
	m.wantFlowLook(r.inst)
}

// gateApprove is approve's part of admission, after the mark: its checks, each
// refused through gateRefuse (the mark dropped, nothing yet changed), then its
// effects in order: the session's queued jobs cancelled and its pause job
// taken before it goes Loading (when it is not paused already), the launch
// held in the table, and the launch saved in the record. All come before the
// job is spawned, so the table and the saved launch exist before any engine
// submits a job. It reports false for a refusal.
func (m *Model) gateApprove(a *gateAction, ws *Workspace, req ReqID) bool {
	inst := a.inst
	refuse := func(err error) bool {
		m.gateRefuse(req, a.id, inst, a.rec.ID, err)
		return false
	}
	gitDir, ok := m.flowGitDirOf(inst)
	if !ok {
		return refuse(errors.New("the worktree's git directory is not known yet"))
	}
	a.gitDir = gitDir
	a.launch = flowpipe.LaunchOf(a.rec.Session, a.rec.ID)
	withLaunch := a.rec
	withLaunch.Launch = a.launch
	env, err := m.pipelineEnv(inst, &withLaunch)
	if err != nil {
		return refuse(fmt.Errorf("the pipeline's environment: %w", err))
	}
	a.env = env
	paused := inst.GetStatus() == session.Paused
	if !paused {
		if err := precondition(opPause, inst); err != nil {
			why := strings.TrimPrefix(err.Error(), fmt.Sprintf("%s %s: ", opPause, inst.Title))
			return refuse(fmt.Errorf("the session can't be paused: %s", why))
		}
		// The steps Pause takes, in its order: the session's queued jobs go
		// first, then the pause job is taken before the status moves.
		m.cancelOwnerJobs(map[InstanceID]bool{a.id: true}, "because the session was paused", true)
		a.pause = gatePause(m, ws, inst)
		a.prev = inst.GetStatus()
		if err := inst.TransitionTo(session.Loading); err != nil {
			log.For("core").Warn("flow.gate_pause_transition_failed", "err", err)
		}
	}
	m.holdLaunch(a.launch, a.id)
	launch := a.launch
	m.savePipeline(inst, a.path, func(rec *flowpipe.Record) bool {
		if !rec.Live() || rec.State != flowpipe.StateSubmitted {
			return false
		}
		changed := rec.Launch != launch || rec.Failure != ""
		rec.Launch, rec.Failure = launch, ""
		return changed
	})
	return true
}

// gateApproveJob is approve's job: the record is read afresh, a copy an
// earlier approve left is replaced by one from the daemon's build, the session
// is paused (its pause job, when it was not paused already), the launch is
// waited for on disk, and the draft engine is started. A step before the pause
// ran leaves the session's status to deliverGate (revert). A refusal or a
// failure leaves the record submitted.
func gateApproveJob(a *gateAction) *gateResult {
	r := a.result()
	unrun := func(r *gateResult) *gateResult {
		if a.pause != nil {
			r.revert, r.prev = true, a.prev
		}
		return r
	}
	rec, err := gateFresh(a)
	if err != nil {
		return unrun(a.refused(r, err))
	}
	if err := flowpipe.RemoveCopy(a.gitDir, rec.ID); err != nil {
		return unrun(a.failure(r, err.Error()))
	}
	if err := writeFlowCopy(flowpipe.CopyDir(a.gitDir, rec.ID)); err != nil {
		return unrun(a.failure(r, err.Error()))
	}
	if a.pause != nil {
		res := a.pause()
		r.pause = res
		if of, ok := res.(OpFailed); ok {
			return a.failure(r, "the pause failed: "+of.Err.Error())
		}
	}
	if err := waitLaunchSaved(a.path, a.launch, launchSaveWait); err != nil {
		return a.failure(r, err.Error())
	}
	if err := runPipelineStart(a.dir, a.env, "draft", "start", rec.Plan, "--pipeline", rec.ID); err != nil {
		return a.failure(r, err.Error())
	}
	return r
}

// waitLaunchSaved polls the record at path every 20 ms until it holds launch,
// for at most within.
func waitLaunchSaved(path, launch string, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		if rec, err := flowpipe.Load(path); err == nil && rec.Launch == launch {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errors.New("the launch was not saved")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// gateSendBack is a note's part of admission, after the mark: the live-session
// checks, each refused through gateRefuse (the mark dropped at once), then the
// one effect, the record's removal, in savePipeline's order for the path. What
// follows starts from the removal's done: an error means the file is as it
// was; success means the record is gone, and one job removes the copy an
// approve left and carries the note to deliverGate.
func (m *Model) gateSendBack(a *gateAction, req ReqID) {
	inst := a.inst
	refuse := func(err error) { m.gateRefuse(req, a.id, inst, a.rec.ID, err) }
	// opSend's precondition (not started, paused) and a Loading session are
	// refused before this point: flowLookable, which admission passed, refuses
	// a session not started or Loading, so only Paused and the mod remain.
	switch {
	case inst.GetStatus() == session.Paused:
		refuse(errors.New("the session is paused: resume it before sending the skeleton back"))
		return
	case m.linkFor(inst).live == modAbsent:
		refuse(fmt.Errorf("send to %s: %s", inst.Title, noModReason(inst)))
		return
	}
	gitDir, ok := m.flowGitDirOf(inst)
	if !ok {
		refuse(errors.New("the worktree's git directory is not known yet"))
		return
	}
	a.gitDir = gitDir
	m.removePipeline(inst, a.path, func(rec *flowpipe.Record) error { return gateCheck(a, rec) }, func(err error) {
		if err != nil {
			m.releaseGateMark(a.id, a.rec.ID)
			err = fmt.Errorf("%s %s: %w", opAnswerFlow, a.title, err)
			if errors.Is(err, ErrRefused) {
				m.refuse(req, a.id, err)
			} else {
				m.reply(req, Reply{ID: a.id, Err: err})
			}
			return
		}
		m.spawn(m.track(req, a.id, func() any {
			r := a.result()
			r.note = a.note
			if err := flowpipe.RemoveCopy(a.gitDir, a.rec.ID); err != nil {
				r.err = fmt.Errorf("%s %s: the skeleton was sent back and its record is gone, but its copy stays: %w", opAnswerFlow, a.title, err)
			}
			return r
		}))
	})
}

// deliverSendBack queues a send-back's note for the session's mod, after
// checking, on the loop, that the session is still served, not paused and
// holds a live link: the record is gone by now, so a session that can't take
// the note says so in the Reply, and the note is not queued. It runs first in
// deliverGate, before the return for a session no longer held.
func (m *Model) deliverSendBack(r *gateResult) {
	inst := r.inst
	why := ""
	switch {
	case m.holding(inst) == nil:
		why = "the session is no longer served"
	case inst.GetStatus() == session.Paused:
		why = "the session is paused"
	case inst.GetStatus() == session.Loading:
		why = "the session is busy"
	case m.linkFor(inst).live == modAbsent:
		why = noModReason(inst)
	}
	if why != "" {
		r.err = fmt.Errorf("%s %s: the skeleton was sent back but the session can't take the note now: %s", opAnswerFlow, inst.Title, why)
		return
	}
	m.enqueue(inst, &modMessage{text: sendBackHeader + "\n" + r.note, origin: OriginCLI})
}

// gateRunEnv is start's and cancel's part of admission, after the mark: the
// environment of the record, for a word that runs a command (a cancel at a
// gate runs none). A refusal drops the mark. It reports false for one.
func (m *Model) gateRunEnv(a *gateAction, req ReqID) bool {
	runs := a.word == flowpipe.WordStart || a.rec.State == flowpipe.StateDrafting || a.rec.State == flowpipe.StateRunning
	if !runs {
		return true
	}
	env, err := m.pipelineEnv(a.inst, &a.rec)
	if err != nil {
		m.gateRefuse(req, a.id, a.inst, a.rec.ID, fmt.Errorf("the pipeline's environment: %w", err))
		return false
	}
	a.env = env
	return true
}

// gateStartJob is start's job: the record is read afresh and the run engine
// started under the record's environment. A refusal leaves the record drafted
// with its text; the look moves it to running.
func gateStartJob(a *gateAction) *gateResult {
	r := a.result()
	rec, err := gateFresh(a)
	if err != nil {
		return a.refused(r, err)
	}
	r.from = rec.State
	if err := runPipelineStart(a.dir, a.env, "run", "start", rec.Plan, "--pipeline", rec.ID); err != nil {
		return a.failure(r, err.Error())
	}
	return r
}

// gateCancelJob is cancel's job: the record is read afresh, the live engine's
// cancel runs under the record's environment (a submitted or drafted record
// has none), and a failing cancel leaves the record as it was with the text.
// deliverGate marks the record cancelled once the cancel succeeded.
func gateCancelJob(a *gateAction) *gateResult {
	r := a.result()
	rec, err := gateFresh(a)
	if err != nil {
		return a.refused(r, err)
	}
	r.from = rec.State
	switch {
	case rec.State == flowpipe.StateDrafting && rec.Draft == "", rec.State == flowpipe.StateRunning && rec.Run == "":
		err = errors.New("the pipeline's record names no engine to cancel")
	case rec.State == flowpipe.StateDrafting:
		err = runFlowAct(a.dir, a.env, "", "draft", "cancel", rec.Draft)
	case rec.State == flowpipe.StateRunning:
		err = runFlowAct(a.dir, a.env, "", "run", "cancel", rec.Run)
	}
	if err != nil {
		return a.failure(r, err.Error())
	}
	return r
}
