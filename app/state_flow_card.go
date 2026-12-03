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

// pendingCard is an answer, a resume or an ask of a flow card waiting for
// its Reply. form is the overlay that sent it; done is what a success says;
// ask marks a message to the manager, whose success keeps the overlay open
// for the reply.
type pendingCard struct {
	form *overlay.FlowCardOverlay
	done string
	ask  bool
}

// flowCardOptions copies a card's options into the overlay's own type.
func flowCardOptions(opts []core.FlowOption) []overlay.FlowCardOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]overlay.FlowCardOption, len(opts))
	for i, o := range opts {
		out[i] = overlay.FlowCardOption{Answer: o.Answer, Note: o.Note, Redo: o.Redo, Recommended: o.Recommended}
	}
	return out
}

// flowCardThread copies a card's discussion into the overlay's own type.
func flowCardThread(thread []core.FlowTurn) []overlay.FlowCardTurn {
	if len(thread) == 0 {
		return nil
	}
	out := make([]overlay.FlowCardTurn, len(thread))
	for i, t := range thread {
		out[i] = overlay.FlowCardTurn{Owner: t.Owner, Text: t.Text, Options: flowCardOptions(t.Options), Replying: t.Replying, Failed: t.Failed}
	}
	return out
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
		Session: v.Title, Run: c.Run, Kind: c.Kind, Story: c.Story, Context: c.Context,
		Text: c.Text, Ask: c.Ask, Reading: c.Reading, Recommend: c.Recommend,
		Paths: c.Paths, Options: flowCardOptions(c.Options), Words: c.Words, Meanings: c.Meanings, FreeText: c.FreeText,
		Thread: flowCardThread(c.Thread), Earlier: c.Earlier, Discuss: c.Discuss, Replying: c.Replying,
	})
	o.SetSize(int(float32(m.lastWidth)*ui.OverlayWidthPercent), int(float32(m.lastHeight)*ui.OverlayHeightPercent))
	m.flowCard = flowCardTarget{id: v.ID, run: c.Run, key: c.Key, kind: c.Kind}
	m.setOverlay(o, overlayFlowCard)
	m.state = stateFlowCard
}

// handleStateFlowCardKey drives the card overlay. Esc closes it; an answer
// goes to the daemon as AnswerFlow (ResumeFlow for a lost engine's card, which
// has no answer to carry), a message to the manager as DiscussFlow, and the
// overlay holds until the Reply (flowCardReplied).
func handleStateFlowCardKey(m *home, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := m.flowCardOverlay()
	if o == nil {
		return m, nil
	}
	closed, answer, act := o.HandleKeyPress(msg)
	switch {
	case closed:
		m.dismissOverlay()
		m.state = stateDefault
		m.flowCard = flowCardTarget{}
	case act == overlay.FlowCardAsk:
		t := m.flowCard
		o.SetSending(true)
		req := m.newReq(pendingReq{card: &pendingCard{form: o, done: "asked the manager about " + t.run, ask: true}})
		m.core.DiscussFlow(t.id, t.run, t.key, answer, req)
	case act == overlay.FlowCardAnswer:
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
	switch {
	case open && p.ask:
		o.SetAsked()
	case open:
		m.dismissOverlay()
		m.state = stateDefault
		m.flowCard = flowCardTarget{}
	}
	m.errBox.SetInfo(p.done)
	return nil
}

// refreshFlowCard brings the open overlay the discussion and the replying
// state of its card from the row it was opened on, read by ID (viewByID),
// when the row still shows the same run's same question. The question
// itself stays as it opened; another card, or none, leaves the overlay alone
// (an answer from it is refused and says so). The ViewsChanged applier runs
// it after replacing a store.
func (m *home) refreshFlowCard() {
	o := m.flowCardOverlay()
	if o == nil || m.state != stateFlowCard {
		return
	}
	t := m.flowCard
	v, _ := m.viewByID(t.id)
	c := flowCardOf(v)
	if c == nil || c.Run != t.run || c.Key != t.key {
		return
	}
	o.SetThread(flowCardThread(c.Thread), c.Earlier, c.Replying)
}
