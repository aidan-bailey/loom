package app

import (
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/ui"
	"github.com/aidan-bailey/loom/ui/overlay"

	tea "charm.land/bubbletea/v2"
)

// noFlowQuestion is the notice for a session with no card.
const noFlowQuestion = "no flow question on this session"

// flowCardTarget is what the open flow card overlay answers, copied from the
// row and its card when the overlay opened: an answer goes to this session,
// run and question whatever the selection, or the card, does meanwhile, and
// the daemon refuses it when the run's open question has moved on.
type flowCardTarget struct {
	id       core.InstanceID
	run, key string
	kind     string
}

// pendingCard is an answer or a resume of a flow card waiting for its Reply.
// form is the overlay that sent it; done is what a success says.
type pendingCard struct {
	form *overlay.FlowCardOverlay
	done string
}

// flowCardOf is the first card among v's flows (newest first), or nil when v
// has none or is not a session the daemon reads flows of or acts for: a
// draft row, a workspace terminal, an unstarted session, or one Recoverable,
// Loading or Deleting. It mirrors core's flowLookable, which AnswerFlow and
// ResumeFlow refuse by.
func flowCardOf(v *core.InstanceView) *core.FlowCard {
	if v == nil || v.ID == 0 || v.IsWorkspaceTerminal || !v.Started {
		return nil
	}
	switch v.Status {
	case session.Recoverable, session.Loading, session.Deleting:
		return nil
	}
	for _, f := range v.Flows {
		if f.Card != nil {
			return f.Card
		}
	}
	return nil
}

// runAnswerFlowCard opens the card overlay on the selected session's first
// card, or says why it can't.
func runAnswerFlowCard(m *home) (tea.Model, tea.Cmd) {
	v := m.list.GetSelectedInstance()
	if v == nil {
		m.errBox.SetInfo("no session selected")
		return m, nil
	}
	c := flowCardOf(v)
	if c == nil {
		m.errBox.SetInfo(noFlowQuestion)
		return m, nil
	}
	m.openFlowCard(v, *c)
	return m, nil
}

// openFlowCard opens the overlay on a copy of c, the card of v's row, and
// records what its answer will name.
func (m *home) openFlowCard(v *core.InstanceView, c core.FlowCard) {
	o := overlay.NewFlowCardOverlay(overlay.FlowCardView{
		Session: v.Title, Run: c.Run, Kind: c.Kind, Story: c.Story,
		Text: c.Text, Ask: c.Ask, Reading: c.Reading, Recommend: c.Recommend,
		Paths: c.Paths, Words: c.Words, FreeText: c.FreeText,
	})
	o.SetSize(int(float32(m.lastWidth)*ui.OverlayWidthPercent), int(float32(m.lastHeight)*ui.OverlayHeightPercent))
	m.flowCard = flowCardTarget{id: v.ID, run: c.Run, key: c.Key, kind: c.Kind}
	m.setOverlay(o, overlayFlowCard)
	m.state = stateFlowCard
}

// handleStateFlowCardKey drives the card overlay. Esc closes it; an answer
// goes to the daemon as AnswerFlow (ResumeFlow for a lost engine's card, which
// has no answer to carry) and the overlay holds until the Reply
// (flowCardReplied).
func handleStateFlowCardKey(m *home, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := m.flowCardOverlay()
	if o == nil {
		return m, nil
	}
	closed, answer, submit := o.HandleKeyPress(msg)
	switch {
	case closed:
		m.dismissOverlay()
		m.state = stateDefault
		m.flowCard = flowCardTarget{}
	case submit:
		t := m.flowCard
		o.SetSending(true)
		lost := t.kind == core.FlowCardEngineLost
		done := "answered " + t.run
		switch {
		case lost:
			done = "resumed " + t.run
		case isPipelineCard(t.kind):
			done = "answered the gate of pipeline " + t.run
		}
		req := m.newReq(pendingReq{card: &pendingCard{form: o, done: done}})
		if lost {
			m.core.ResumeFlow(t.id, t.run, req)
		} else {
			m.core.AnswerFlow(t.id, t.run, t.key, answer, req)
		}
	}
	return m, nil
}

// isPipelineCard reports whether kind is a pipeline's card, whose run is the
// pipeline's id.
func isPipelineCard(kind string) bool {
	switch kind {
	case core.FlowCardGateDraft, core.FlowCardGateRun, core.FlowCardPipelineEnded, core.FlowCardPipelineUnreadable:
		return true
	}
	return false
}

// flowCardMovedOn reports whether the row the open overlay was opened on now
// shows another question (another run or key) or none, read by ID (viewByID)
// because the overlay's copy follows nothing: every answer from it would be
// refused the same way, so the overlay says to reopen it.
func (m *home) flowCardMovedOn() bool {
	t := m.flowCard
	v, _ := m.viewByID(t.id)
	c := flowCardOf(v)
	return c == nil || c.Run != t.run || c.Key != t.key
}

// flowCardReplied routes the Reply of an AnswerFlow or a ResumeFlow. A
// failure (a refusal, or the command's first stderr line) goes into the
// overlay that sent it while that one is still open, which stays open for
// another answer, and is always shown as a notice. A success closes it; a
// Reply for an overlay since closed or replaced only says how it ended, and
// leaves the one open alone.
func (m *home) flowCardReplied(p *pendingCard, r core.Reply) tea.Cmd {
	o := m.flowCardOverlay()
	open := o != nil && o == p.form
	if r.Err != nil {
		if open {
			text := r.Err.Error()
			if m.flowCardMovedOn() {
				text += "; the question changed: close this and press A again"
			}
			o.SetError(text)
		}
		return m.handleError(r.Err)
	}
	if open {
		m.dismissOverlay()
		m.state = stateDefault
		m.flowCard = flowCardTarget{}
	}
	m.errBox.SetInfo(p.done)
	return nil
}
