package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/script"
	"github.com/aidan-bailey/loom/session"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flowWatch is a home's Core that records the flow card's requests instead of
// sending them, and shows a card on the rows patch names.
type flowWatch struct {
	core.Core
	patch   map[core.InstanceID]func(*core.InstanceView)
	answers []flowAnswerCall
	asks    []flowAnswerCall
	resumes []flowResumeCall
	reqs    []core.ReqID
}

type flowAnswerCall struct {
	id               core.InstanceID
	run, key, answer string
}

type flowResumeCall struct {
	id  core.InstanceID
	run string
}

// watchFlow puts a flowWatch between m and its model.
func watchFlow(t *testing.T, m *home) *flowWatch {
	t.Helper()
	w := &flowWatch{Core: m.core, patch: map[core.InstanceID]func(*core.InstanceView){}}
	testStacks.Store(core.Core(w), stackOf(m))
	t.Cleanup(func() { testStacks.Delete(core.Core(w)) })
	m.core = w
	return w
}

func (w *flowWatch) Views(id core.WorkspaceID) []core.InstanceView {
	vs := slices.Clone(w.Core.Views(id))
	for i := range vs {
		if p := w.patch[vs[i].ID]; p != nil {
			p(&vs[i])
		}
	}
	return vs
}

func (w *flowWatch) AnswerFlow(id core.InstanceID, run, key, answer string, req core.ReqID) {
	w.answers = append(w.answers, flowAnswerCall{id: id, run: run, key: key, answer: answer})
	w.reqs = append(w.reqs, req)
}

func (w *flowWatch) ResumeFlow(id core.InstanceID, run string, req core.ReqID) {
	w.resumes = append(w.resumes, flowResumeCall{id: id, run: run})
	w.reqs = append(w.reqs, req)
}

// setCard shows c on the row id as a started, running session's only flow.
func (w *flowWatch) setCard(id core.InstanceID, c *core.FlowCard) {
	w.patch[id] = func(v *core.InstanceView) {
		v.Started, v.Status = true, session.Running
		v.Flows = []core.FlowSummary{{Card: c}}
	}
}

func wordsCard() core.FlowCard {
	return core.FlowCard{Run: "r-1", Key: "q1", Kind: "commit-failed", Ask: "the hook refused the spec commit", Words: []string{"retry", "stop"}}
}

func textCard() core.FlowCard {
	return core.FlowCard{Run: "r-1", Key: "q1", Kind: "needs-context", Text: "which store holds it?", FreeText: true}
}

func lostCard() core.FlowCard {
	return core.FlowCard{Run: "r-1", Key: "engine:7", Kind: core.FlowCardEngineLost, Text: "the engine job failed", Paths: []string{"/logs/7.log"}, Words: []string{"resume"}}
}

// flowHome is a home with one session, selected, showing card c.
func flowHome(t *testing.T, c core.FlowCard) (*home, *flowWatch, *session.Instance) {
	t.Helper()
	m := newTestHome(t)
	m.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: 120, Height: 40})
	inst := mustAddInstance(t, m, "plan-work")
	w := watchFlow(t, m)
	w.setCard(idOf(m, inst), &c)
	selectIn(m, m.list, inst)
	return m, w, inst
}

func pressFlowCard(t *testing.T, m *home, key string) {
	t.Helper()
	handleStateFlowCardKey(m, keyFor(t, key))
}

func typeFlowCard(m *home, s string) {
	for _, r := range s {
		handleStateFlowCardKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestFlowCardOf(t *testing.T) {
	first := &core.FlowCard{Run: "r-1", Key: "a"}
	second := &core.FlowCard{Run: "r-2", Key: "b"}
	row := func(mod func(*core.InstanceView)) *core.InstanceView {
		v := &core.InstanceView{ID: 7, Started: true, Status: session.Running, Flows: []core.FlowSummary{{}, {Card: first}, {Card: second}}}
		if mod != nil {
			mod(v)
		}
		return v
	}
	cases := []struct {
		name string
		v    *core.InstanceView
		want *core.FlowCard
	}{
		{"no row", nil, nil},
		{"the first flow that has a card", row(nil), first},
		{"a paused session still answers", row(func(v *core.InstanceView) { v.Status = session.Paused }), first},
		{"no flows", row(func(v *core.InstanceView) { v.Flows = nil }), nil},
		{"flows without a card", row(func(v *core.InstanceView) { v.Flows = []core.FlowSummary{{}} }), nil},
		{"a draft row", row(func(v *core.InstanceView) { v.ID = 0 }), nil},
		{"a workspace terminal", row(func(v *core.InstanceView) { v.IsWorkspaceTerminal = true }), nil},
		{"a session not started", row(func(v *core.InstanceView) { v.Started = false }), nil},
		{"a recoverable orphan", row(func(v *core.InstanceView) { v.Status = session.Recoverable }), nil},
		{"a session loading", row(func(v *core.InstanceView) { v.Status = session.Loading }), nil},
		{"a session being deleted", row(func(v *core.InstanceView) { v.Status = session.Deleting }), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, flowCardOf(tc.v))
		})
	}
}

func TestAnswerFlowCard_WithNoCardShowsTheNotice(t *testing.T) {
	m := newTestHome(t)
	inst := mustAddInstance(t, m, "a")
	selectIn(m, m.list, inst)

	runAnswerFlowCard(m)
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Contains(t, m.errBox.String(), "no flow question on this session")
}

func TestAnswerFlowCard_WithNoSessionSaysSo(t *testing.T) {
	m := newTestHome(t)
	runAnswerFlowCard(m)
	assert.Equal(t, stateDefault, m.state)
	assert.Contains(t, m.errBox.String(), "no session selected")
}

func TestAnswerFlowCard_OpensTheSelectedSessionsCard(t *testing.T) {
	c := textCard()
	c.Ask, c.Reading, c.Recommend, c.Paths = "Which store holds it?", "the spec names two stores", "use the second", []string{"/w/spec.md"}
	m, _, inst := flowHome(t, c)

	runAnswerFlowCard(m)
	require.Equal(t, stateFlowCard, m.state)
	require.NotNil(t, m.flowCardOverlay())
	assert.Equal(t, overlayFlowCard, m.activeOverlayKind)
	assert.Equal(t, flowCardTarget{id: idOf(m, inst), run: "r-1", key: "q1", kind: "needs-context"}, m.flowCard)
	out := ansi.Strip(m.flowCardOverlay().Render())
	for _, want := range []string{"Which store holds it?", "the spec names two stores", "use the second", "/w/spec.md", "plan-work", "r-1"} {
		assert.Contains(t, out, want)
	}
}

func TestFlowCard_AWordAnswersTheCardItWasOpenedOn(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	runAnswerFlowCard(m)

	pressFlowCard(t, m, "2")
	assert.Equal(t, []flowAnswerCall{{id: idOf(m, inst), run: "r-1", key: "q1", answer: "stop"}}, w.answers)
	assert.Empty(t, w.resumes)
	require.Len(t, w.reqs, 1)
	assert.NotZero(t, w.reqs[0], "a request with no ReqID shows its refusal nowhere")
	assert.Equal(t, stateFlowCard, m.state, "the overlay waits for the Reply")
	assert.Contains(t, ansi.Strip(m.flowCardOverlay().Render()), "sending")

	pressFlowCard(t, m, "1")
	assert.Len(t, w.answers, 1, "an answer in flight is not sent twice")
}

func TestFlowCard_TypedTextIsTheAnswer(t *testing.T) {
	m, w, inst := flowHome(t, textCard())
	runAnswerFlowCard(m)

	typeFlowCard(m, "use the 2nd store")
	assert.Empty(t, w.answers, "typing sends nothing")
	pressFlowCard(t, m, "enter")
	assert.Equal(t, []flowAnswerCall{{id: idOf(m, inst), run: "r-1", key: "q1", answer: "use the 2nd store"}}, w.answers)
}

func gateCard() core.FlowCard {
	return core.FlowCard{Run: "p", Key: "gate:p:submitted", Kind: core.FlowCardGateDraft, Text: "Budget: draft $15",
		Words: []string{"approve", "cancel"}, FreeText: true}
}

func TestFlowCard_APipelineGateAnswersWithItsRunAndKey(t *testing.T) {
	m, w, inst := flowHome(t, gateCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	assert.Equal(t, []flowAnswerCall{{id: idOf(m, inst), run: "p", key: "gate:p:submitted", answer: "approve"}}, w.answers)
	assert.Empty(t, w.resumes)
	require.Len(t, w.reqs, 1)
	assert.NotZero(t, w.reqs[0])

	m2, w2, inst2 := flowHome(t, gateCard())
	runAnswerFlowCard(m2)
	pressFlowCard(t, m2, "tab")
	typeFlowCard(m2, "tighten story 3")
	pressFlowCard(t, m2, "enter")
	assert.Equal(t, []flowAnswerCall{{id: idOf(m2, inst2), run: "p", key: "gate:p:submitted", answer: "tighten story 3"}}, w2.answers)
}

func TestFlowCard_AnEngineLostCardResumesTheRun(t *testing.T) {
	m, w, inst := flowHome(t, lostCard())
	runAnswerFlowCard(m)

	pressFlowCard(t, m, "1")
	assert.Equal(t, []flowResumeCall{{id: idOf(m, inst), run: "r-1"}}, w.resumes)
	assert.Empty(t, w.answers, "a lost engine has no answer to send")
	require.Len(t, w.reqs, 1)
	assert.NotZero(t, w.reqs[0])
}

func TestFlowCard_TheAnswerNamesTheRunAndKeyItWasOpenedOn(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	opened := idOf(m, inst)

	// The row's card moves on to another question, and the selection to
	// another session with a card of its own, while the overlay is open.
	other := mustAddInstance(t, m, "b")
	w.setCard(idOf(m, other), &core.FlowCard{Run: "r-9", Key: "q9", Kind: "commit-failed", Words: []string{"retry", "stop"}})
	w.setCard(opened, &core.FlowCard{Run: "r-1", Key: "q2", Kind: "commit-failed", Words: []string{"retry", "stop"}})
	selectIn(m, m.list, other)

	pressFlowCard(t, m, "1")
	assert.Equal(t, []flowAnswerCall{{id: opened, run: "r-1", key: "q1", answer: "retry"}}, w.answers)
}

func TestFlowCardReply_ARefusalStaysInTheOverlay(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")

	refusal := errors.New("r-1's open question is q2, not q1; nothing was answered")
	m.handleReply(core.Reply{Req: w.reqs[0], Err: refusal})

	assert.Equal(t, stateFlowCard, m.state, "the overlay stays open")
	require.NotNil(t, m.flowCardOverlay())
	assert.Contains(t, ansi.Strip(m.flowCardOverlay().Render()), "nothing was answered")
	assert.Contains(t, m.errBox.String(), "nothing was answered", "and the daemon's text is a notice")
	assert.NotContains(t, ansi.Strip(m.flowCardOverlay().Render()), "press A again", "the row still shows this question, so it is no news")

	pressFlowCard(t, m, "2")
	require.Len(t, w.answers, 2, "the owner can answer again")
	assert.Equal(t, "stop", w.answers[1].answer)
}

func TestFlowCardReply_ARefusalAfterTheQuestionMovedOnSaysSo(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")

	// The run moves on to q2 while the answer to q1 is in flight.
	w.setCard(idOf(m, inst), &core.FlowCard{Run: "r-1", Key: "q2", Kind: "commit-failed", Words: []string{"retry", "stop"}})
	m.syncViews()
	m.handleReply(core.Reply{Req: w.reqs[0], Err: errors.New("r-1's open question is q2, not q1; nothing was answered")})

	assert.Equal(t, stateFlowCard, m.state, "the overlay stays open")
	// The refusal wraps in the box: compare its words, not its lines.
	out := strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(m.flowCardOverlay().Render()), "│", " ")), " ")
	assert.Contains(t, out, "nothing was answered")
	assert.Contains(t, out, "the question changed: close this and press A again")
}

// Each term of flowCardMovedOn is pinned alone: the card gone, and the same
// question key under another run.
func TestFlowCardReply_ARefusalWhenTheCardIsGoneOrIsAnotherRunsSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name string
		card *core.FlowCard
	}{
		{"the row shows no card", nil},
		{"the row shows the same key under another run", &core.FlowCard{Run: "r-9", Key: "q1", Kind: "commit-failed", Words: []string{"retry", "stop"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, w, inst := flowHome(t, wordsCard())
			runAnswerFlowCard(m)
			pressFlowCard(t, m, "1")

			w.setCard(idOf(m, inst), tc.card)
			m.syncViews()
			m.handleReply(core.Reply{Req: w.reqs[0], Err: errors.New("nothing was answered")})

			assert.Equal(t, stateFlowCard, m.state, "the overlay stays open")
			out := strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(m.flowCardOverlay().Render()), "│", " ")), " ")
			assert.Contains(t, out, "the question changed: close this and press A again")
		})
	}
}

func TestFlowCardReply_SuccessClosesTheOverlay(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")

	m.handleReply(core.Reply{Req: w.reqs[0]})
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Equal(t, flowCardTarget{}, m.flowCard)
	assert.Contains(t, m.errBox.String(), "answered r-1")

	m2, w2, _ := flowHome(t, lostCard())
	runAnswerFlowCard(m2)
	pressFlowCard(t, m2, "1")
	m2.handleReply(core.Reply{Req: w2.reqs[0]})
	assert.Contains(t, m2.errBox.String(), "resumed r-1")
}

func TestFlowCardReply_APipelineGateSuccessSaysWhichGate(t *testing.T) {
	m, w, _ := flowHome(t, gateCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	m.handleReply(core.Reply{Req: w.reqs[0]})
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Contains(t, m.errBox.String(), "answered the gate of pipeline p")

	m2, w2, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m2)
	pressFlowCard(t, m2, "1")
	m2.handleReply(core.Reply{Req: w2.reqs[0]})
	assert.Contains(t, m2.errBox.String(), "answered r-1")
	assert.NotContains(t, m2.errBox.String(), "the gate")
}

func TestFlowCardReply_ALateReplyLeavesAnotherOverlayAlone(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	first := w.reqs[0]
	pressFlowCard(t, m, "esc")
	require.Equal(t, stateDefault, m.state)

	runAnswerFlowCard(m)
	reopened := m.flowCardOverlay()
	require.NotNil(t, reopened)

	m.handleReply(core.Reply{Req: first})
	assert.Equal(t, stateFlowCard, m.state, "the first overlay's Reply does not close the second")
	assert.Same(t, reopened, m.flowCardOverlay())
	assert.Contains(t, m.errBox.String(), "answered r-1", "but its success is still said")
}

func TestFlowCardReply_AFailureAfterTheOverlayClosedIsStillShown(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	pressFlowCard(t, m, "esc")

	m.handleReply(core.Reply{Req: w.reqs[0], Err: errors.New("answer a flow of a: the session has no worktree to read its flows from")})
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Contains(t, m.errBox.String(), "the session has no worktree")
}

func TestFlowCard_EscClosesIt(t *testing.T) {
	m, w, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "esc")
	assert.Equal(t, stateDefault, m.state)
	assert.Nil(t, m.activeOverlay)
	assert.Equal(t, flowCardTarget{}, m.flowCard)
	assert.Empty(t, w.answers)
}

// TestHandleKeyPress_FlowCardTypingBurstNotScrambled: "t" is a registered
// global key, so a fast burst typed into the card's field used to be
// reordered ("toy" typed as "oyt") by handleMenuHighlighting's deferred
// replay, unless the state is on its exclusion list; the burst also proves
// handleKeyPress routes the keys to the card, not the default keymap.
func TestHandleKeyPress_FlowCardTypingBurstNotScrambled(t *testing.T) {
	m, w, _ := flowHome(t, textCard())
	runAnswerFlowCard(m)

	typeBurstThroughHandleKeyPress(t, m, "toy")

	out := ansi.Strip(m.flowCardOverlay().Render())
	assert.Contains(t, out, "> toy_", "a fast burst must type in order")
	assert.NotContains(t, out, "oyt")
	assert.Equal(t, stateFlowCard, m.state)
	assert.Empty(t, w.answers, "typing must not itself answer")
}

func TestView_DrawsTheFlowCard(t *testing.T) {
	m, _, _ := flowHome(t, wordsCard())
	runAnswerFlowCard(m)
	require.Equal(t, stateFlowCard, m.state)

	screen := ansi.Strip(m.View().Content)
	assert.Contains(t, screen, "Flow question")
	assert.Contains(t, screen, "the hook refused the spec commit")
	assert.Len(t, strings.Split(screen, "\n"), 40, "drawn over the screen, not below it")
}

// The overlay names a pipeline's cards by literal kinds (ui/overlay imports no
// core): a kind core renames falls back to "Flow question" and fails here.
func TestView_DrawsEachPipelineCardUnderItsOwnTitle(t *testing.T) {
	for kind, title := range map[string]string{
		core.FlowCardGateDraft:          "Pipeline gate · the skeleton",
		core.FlowCardGateRun:            "Pipeline gate · the draft",
		core.FlowCardPipelineEnded:      "Pipeline ended",
		core.FlowCardPipelineUnreadable: "Pipeline record unreadable",
	} {
		c := gateCard()
		c.Kind = kind
		m, _, _ := flowHome(t, c)
		runAnswerFlowCard(m)
		require.Equal(t, stateFlowCard, m.state, kind)

		screen := ansi.Strip(m.View().Content)
		assert.Contains(t, screen, title, kind)
		assert.NotContains(t, screen, "Flow question", kind)
	}
}

func TestAnswerFlowCardIntent_OpensTheOverlayOnTheSelectedSessionsCard(t *testing.T) {
	m, _, _ := flowHome(t, wordsCard())

	m.handleScriptIntent(pendingIntent{intent: script.AnswerFlowCardIntent{}}, m.workspaceSlot)
	assert.Equal(t, stateFlowCard, m.state)
	assert.NotNil(t, m.flowCardOverlay())
}

func TestAnswerFlowCardIntent_WithNoCardShowsTheNotice(t *testing.T) {
	m := newTestHome(t)
	selectIn(m, m.list, mustAddInstance(t, m, "a"))

	m.handleScriptIntent(pendingIntent{intent: script.AnswerFlowCardIntent{}}, m.workspaceSlot)
	assert.Equal(t, stateDefault, m.state)
	assert.Contains(t, m.errBox.String(), "no flow question on this session")
}

// TestAnswerFlowCardKey_StaysOffTheOverviewAndOfflineGates: A acts on the
// focus selection, so overview drops it, and it needs the model, so the
// offline gate refuses it with the info line instead of dispatching it into
// a refusal.
func TestAnswerFlowCardKey_StaysOffTheOverviewAndOfflineGates(t *testing.T) {
	assert.False(t, overviewKeyAllowed["A"])
	assert.False(t, offlineKeyAllowed["A"])
}

func discussCard() core.FlowCard {
	return core.FlowCard{
		Run: "r-1", Key: "q1", Kind: "blocked", Ask: "which name does S2 keep?", FreeText: true, Discuss: true,
		Context: "S2's check failed on a renamed field.",
		Options: []core.FlowOption{{Answer: "rename it back", Note: "one fixer", Recommended: true}},
		Words:   []string{"stop"}, Meanings: map[string]string{"stop": "ends the run here"},
	}
}

func (w *flowWatch) DiscussFlow(id core.InstanceID, run, key, text string, req core.ReqID) {
	w.asks = append(w.asks, flowAnswerCall{id: id, run: run, key: key, answer: text})
	w.reqs = append(w.reqs, req)
}

// renderOpenCard is the open card overlay, drawn as text.
func renderOpenCard(t *testing.T, m *home) string {
	t.Helper()
	o := m.flowCardOverlay()
	require.NotNil(t, o)
	return ansi.Strip(o.Render())
}

// viewsChanged applies the model's views of the home's workspace as the drain would.
func viewsChanged(m *home) {
	m.applyCoreEvent(core.ViewsChanged{WS: m.workspaceSlot.id, Views: m.core.Views(m.workspaceSlot.id)})
}

func TestFlowCard_TheOverlayShowsTheCardsOptionsAndMeanings(t *testing.T) {
	m, _, _ := flowHome(t, discussCard())
	runAnswerFlowCard(m)
	out := renderOpenCard(t, m)
	for _, want := range []string{"S2's check failed on a renamed field.", "1  rename it back", "one fixer", "2  stop", "ends the run here"} {
		assert.Contains(t, out, want)
	}
}

func TestFlowCard_AnOptionAnswersWithItsAnswer(t *testing.T) {
	m, w, inst := flowHome(t, discussCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "1")
	require.Len(t, w.answers, 1)
	assert.Equal(t, flowAnswerCall{id: idOf(m, inst), run: "r-1", key: "q1", answer: "rename it back"}, w.answers[0])
}

func TestFlowCard_AnAskSendsDiscussFlowAndKeepsTheOverlayOpen(t *testing.T) {
	m, w, inst := flowHome(t, discussCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "tab")
	typeFlowCard(m, "why not both?")
	pressFlowCard(t, m, "enter")
	require.Len(t, w.asks, 1)
	assert.Equal(t, flowAnswerCall{id: idOf(m, inst), run: "r-1", key: "q1", answer: "why not both?"}, w.asks[0])
	assert.Empty(t, w.answers, "Enter asks; it never answers")

	m.handleReply(core.Reply{Req: w.reqs[0]})
	assert.Equal(t, stateFlowCard, m.state, "an ask keeps the card open for the reply")
	out := renderOpenCard(t, m)
	assert.Contains(t, out, "asked the manager")
	assert.NotContains(t, out, "why not both?", "the field is cleared")
}

func TestFlowCard_ARefusedAskStaysInTheOverlay(t *testing.T) {
	m, w, _ := flowHome(t, discussCard())
	runAnswerFlowCard(m)
	pressFlowCard(t, m, "tab")
	typeFlowCard(m, "why?")
	pressFlowCard(t, m, "enter")
	m.handleReply(core.Reply{Req: w.reqs[0], Err: errors.New("the manager is still replying to r-1-talk-1")})
	assert.Equal(t, stateFlowCard, m.state)
	out := renderOpenCard(t, m)
	assert.Contains(t, out, "the manager is still replying")
	assert.Contains(t, out, "> why?", "the text stays for another try")
}

func TestFlowCard_ARefreshUpdatesTheThreadOfTheSameKey(t *testing.T) {
	m, w, inst := flowHome(t, discussCard())
	runAnswerFlowCard(m)
	c := discussCard()
	c.Ask = "a new wording the overlay keeps out"
	c.Thread = []core.FlowTurn{{Owner: true, Text: "why not both?"}, {Replying: true}}
	c.Replying = true
	w.setCard(idOf(m, inst), &c)
	viewsChanged(m)
	out := renderOpenCard(t, m)
	assert.Contains(t, out, "why not both?")
	assert.Contains(t, out, "the manager is replying")
	assert.NotContains(t, out, "a new wording", "the question stays as it opened")

	c2 := c
	c2.Thread = []core.FlowTurn{{Owner: true, Text: "why not both?"}, {Text: "Two names split the contract."}}
	c2.Replying = false
	w.setCard(idOf(m, inst), &c2)
	viewsChanged(m)
	out = renderOpenCard(t, m)
	assert.Contains(t, out, "Two names split the contract.")
	assert.NotContains(t, out, "the manager is replying")
}

func TestFlowCard_ARefreshForAnotherKeyLeavesTheThread(t *testing.T) {
	m, w, inst := flowHome(t, discussCard())
	runAnswerFlowCard(m)
	c := discussCard()
	c.Key = "q2"
	c.Thread = []core.FlowTurn{{Owner: true, Text: "a thread of another question"}}
	w.setCard(idOf(m, inst), &c)
	viewsChanged(m)
	assert.NotContains(t, renderOpenCard(t, m), "a thread of another question")

	other := discussCard()
	other.Run = "r-2"
	other.Thread = []core.FlowTurn{{Owner: true, Text: "a thread of another run"}}
	w.setCard(idOf(m, inst), &other)
	viewsChanged(m)
	assert.NotContains(t, renderOpenCard(t, m), "a thread of another run")
}

func TestView_TheStatusLineOffersAOnlyForASessionWithACard(t *testing.T) {
	m, w, inst := flowHome(t, wordsCard())
	require.Equal(t, viewFocus, m.viewMode)
	assert.Contains(t, ansi.Strip(m.View().Content), "A answer flow · ")

	w.patch[idOf(m, inst)] = func(v *core.InstanceView) { v.Started, v.Status = true, session.Running }
	viewsChanged(m)
	assert.NotContains(t, ansi.Strip(m.View().Content), "A answer flow", "no card, nothing to answer")
}

func TestFlowCard_ARefreshWithTheSameThreadKeepsTheScroll(t *testing.T) {
	c := discussCard()
	for i := range 40 {
		c.Thread = append(c.Thread, core.FlowTurn{Owner: i%2 == 0, Text: fmt.Sprintf("turn %02d", i)})
	}
	m, _, _ := flowHome(t, c)
	runAnswerFlowCard(m)
	for range 20 {
		pressFlowCard(t, m, "pgup")
	}
	require.Contains(t, renderOpenCard(t, m), "turn 00")

	viewsChanged(m) // another session's change, or this one's with the same thread
	assert.Contains(t, renderOpenCard(t, m), "turn 00", "an unchanged thread keeps where the owner scrolled to")
}

func TestFlowCard_TheOverlayTakesTheCardsEarlierCount(t *testing.T) {
	c := discussCard()
	c.Thread = []core.FlowTurn{{Owner: true, Text: "and?"}, {Text: "done"}}
	c.Earlier = 4
	m, w, inst := flowHome(t, c)
	runAnswerFlowCard(m)
	assert.Contains(t, renderOpenCard(t, m), "4 earlier entries not shown")

	c2 := c
	c2.Thread = []core.FlowTurn{{Text: "done"}, {Owner: true, Text: "next?"}, {Replying: true}}
	c2.Earlier, c2.Replying = 5, true
	w.setCard(idOf(m, inst), &c2)
	viewsChanged(m)
	for range 5 {
		pressFlowCard(t, m, "pgup") // the count sits above the oldest entry shown
	}
	assert.Contains(t, renderOpenCard(t, m), "5 earlier entries not shown", "a refresh brings the new count")
}
