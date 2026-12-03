package core

import (
	"fmt"
	"slices"
	"strings"
	"time"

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
	inst, _, ok := m.admit(opAnswerFlow, id, req)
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
	m.spawn(m.track(req, id, func() any { return gateJob(a) }))
}

// gateJob runs a's word. Each word's own job replaces its refusal.
func gateJob(a *gateAction) *gateResult {
	r := a.result()
	if _, err := gateFresh(a); err != nil {
		return a.refused(r, err)
	}
	return a.refused(r, fmt.Errorf("%s is not wired yet", a.word))
}

// deliverGate settles a gate action's result on the loop: it drops the mark
// (a look that saw the action's effect clears it), puts back a status whose
// pause never ran, delivers the pause's result, and saves a failure or asks
// for a look.
func (m *Model) deliverGate(r *gateResult) {
	if m.flows[r.id] != nil {
		m.unmarkPipeline(r.id, r.pipe)
	}
	if m.holding(r.inst) == nil {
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
	m.wantFlowLook(r.inst)
}
