package ui

import (
	"testing"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/keys"
	"github.com/aidan-bailey/loom/session"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
)

func TestMenu_ShowsAnswerFlowOnlyForASessionWithACard(t *testing.T) {
	m := NewMenu()
	m.SetSize(200, 1)

	plain := &core.InstanceView{ID: 1, Started: true, Status: session.Running, Flows: []core.FlowSummary{{}}}
	m.SetInstance(plain)
	assert.NotContains(t, m.options, keys.KeyAnswerFlow, "a session with no card has nothing to answer")
	assert.NotContains(t, ansi.Strip(m.String()), "answer flow")

	carded := &core.InstanceView{ID: 2, Started: true, Status: session.Running, Flows: []core.FlowSummary{{}, {Card: &core.FlowCard{Run: "r-1", Key: "q1"}}}}
	m.SetInstance(carded)
	assert.Contains(t, m.options, keys.KeyAnswerFlow)
	assert.Contains(t, ansi.Strip(m.String()), "A answer flow")

	paused := *carded
	paused.Status = session.Paused
	m.SetInstance(&paused)
	assert.Contains(t, m.options, keys.KeyAnswerFlow, "a paused session's card is still answered")
}

func TestMenu_TheActionGroupHoldsWhatItWasGiven(t *testing.T) {
	m := NewMenu()
	m.SetSize(200, 1)
	m.SetInstance(&core.InstanceView{ID: 2, Started: true, Status: session.Running, Flows: []core.FlowSummary{{Card: &core.FlowCard{Run: "r-1"}}}})
	out := ansi.Strip(m.String())
	// n new • D kill │ p push branch • s pause • A answer flow │ diff • help │ quit…
	assert.Contains(t, out, "s pause • A answer flow │")
}
