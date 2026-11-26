package flowdraft

import (
	"testing"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/stretchr/testify/assert"
)

func stageState() *State {
	st := &State{Common: flowcore.Common{ID: "p-draft", Start: "2026-11-26T11:00:00Z"}, Budget: 43}
	return st
}

func stagePrice() Priced {
	return Priced{USD: 12.5, WithThinking: 15, Skeleton: 1.25, Risk: 2, Manager: 3.5,
		Forms: []FormCost{{Form: "full", Stories: 2, USD: 9}, {Form: "mechanical", Stories: 1, USD: 3.5}}}
}

func TestDesignStage_IsOneLineInTheContractsShape(t *testing.T) {
	line := DesignStage(stageState(), stagePrice(), 480, "a71e5c0a4f9b", "2026-11-26T12:30:00Z")
	assert.Equal(t, "**Design stage:** draft run p-draft, 2026-11-26T11:00:00Z to 2026-11-26T12:30:00Z UTC: $12.50 logged, $15.00 with estimated thinking; "+
		"480 plan lines, $26.04 per 1,000 lines; skeleton review $1.25; risk review $2.00; manager $3.50; budget $43; "+
		"forms: full 2 stories $9.00, mechanical 1 story $3.50; loom flow roster a71e5c0a4f9b.", line)
	assert.NotContains(t, line, "\n")
}

func TestDesignStage_LeavesOutWhatItDoesNotHave(t *testing.T) {
	st := stageState()
	st.Budget = 0
	p := stagePrice()
	p.Forms = []FormCost{{Form: "full", Stories: 0}, {Form: "brief", Stories: 1, USD: 0.5}, {Form: "mechanical", Stories: 0}}
	line := DesignStage(st, p, 480, "r", "2026-11-26T12:30:00Z")
	assert.NotContains(t, line, "budget", "no Budget line, no budget segment")
	assert.Contains(t, line, "forms: brief 1 story $0.50; loom flow roster r.", "a form with no stories is left out, and `story` is for one")
	assert.NotContains(t, line, "full 0")
	p.Forms = nil
	line = DesignStage(st, p, 480, "r", "2026-11-26T12:30:00Z")
	assert.NotContains(t, line, "forms:")
	assert.Contains(t, line, "manager $3.50; loom flow roster r.")
	st.Budget = 43.5
	assert.Contains(t, DesignStage(st, p, 480, "r", "e"), "budget $43.5;", "the budget's figure is as the Budget line gives it, not to two decimals")
}

func TestDesignStage_NoLinesIsNoDivision(t *testing.T) {
	assert.Contains(t, DesignStage(stageState(), stagePrice(), 0, "r", "e"), "0 plan lines, $0.00 per 1,000 lines")
}
