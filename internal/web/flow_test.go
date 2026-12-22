package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pastRecord = `# Run: 2026-11-06-p

- Plan: docs/superpowers/plans/2026-11-06-p.md (4 stories)
- Start: 2026-11-06T13:10:52Z, End: 2026-11-06T15:10:55Z
- Ended: stopped

<!-- agent-costs {"total": {"usd": 10.08}} -->
`

func TestAPI_FlowsListsLiveAndPast(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	records := filepath.Join(os.Getenv(config.EnvGlobalDir), "flow", "records", "-k")
	require.NoError(t, os.MkdirAll(records, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(records, "2026-11-06-p.md"), []byte(pastRecord), 0o644))

	got := env.readAnswer("/api/v1/flows")
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.JSONEq(t, `{"live": [], "past": [{"key": "-k", "file": "2026-11-06-p.md", "stem": "2026-11-06-p",
		"plan": "docs/superpowers/plans/2026-11-06-p.md", "stories": 4, "ended": "stopped", "end": "2026-11-06T15:10:55Z",
		"usd": 10.08, "unreadable": ""}]}`, string(got.body))
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "flows", result: "200 ok"})
}

func TestAPI_AFlowRouteNeedsItsPlanAndItsDoc(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	base := fmt.Sprintf("/api/v1/sessions/%d/flow", env.ids["one"])
	for _, path := range []string{base, base + "?plan=", base + "/doc?plan=p.md", base + "/doc?doc=spec"} {
		status, out := env.do(http.MethodGet, path, nil)
		assert.Equal(t, http.StatusBadRequest, status, path)
		assert.NotEmpty(t, apiErrorOf(t, out), path)
	}
	assert.Empty(t, env.loop.JobsForTest(), "a refused query reaches no model")
}

func TestAPI_AFlowOfASessionWithNoWorktreeIsTheModelsRefusal(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/flow?plan=p.md", env.ids["one"]), nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "read a flow of one: the session has no worktree to read", apiErrorOf(t, out))
	status, out = env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/flow/doc?plan=p.md&doc=spec", env.ids["one"]), nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, apiErrorOf(t, out), "read a flow document of one")
}

func TestFlowOf_TheBoardAsJSON(t *testing.T) {
	t0 := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	spent, projected := 4.71, 9.80
	view := core.FlowView{
		Detail: flowview.FlowDetail{
			Summary: flowview.Summary{Plan: "docs/p.md", Stage: flowview.StageRun, Status: flowrun.Parked, Run: "r", Done: 1, Total: 2, Asks: flowrun.KindBlocked},
			Stages:  []flowview.Stage{{Name: flowview.StageDesign, State: flowview.StateDone, Detail: "P design", Doc: flowview.DocSpec}},
			Stories: []flowview.StoryView{{ID: "1", Developer: "intermediate-dev", Tier: "deep", Review: "full", Line: 120, End: 300,
				Row:   flowrun.Row{Status: "done", Commits: 7, Findings: [3]int{0, 0, 1}},
				Cells: map[string]string{"dev": flowview.CellPassed, "gates": flowview.CellPassed, "review": flowview.CellPassed, "fix": flowview.CellSkipped},
				Steps: []flowview.StepView{
					{Name: "r-s1-dev1", Kind: "dev", K: 1, Role: "intermediate-dev", Status: "DONE", Jobs: []sched.JobID{3}, Report: true},
					{Name: "r-s1-gates1", Kind: "gates", K: 1, Status: "running", Jobs: []sched.JobID{4}, Gates: []flowview.GateLine{{Text: "go test ./...", Job: 4}}},
					{Name: "r-s1-review1", Kind: "review", K: 1, Role: "code-quality-reviewer", Status: "running", Jobs: []sched.JobID{5}},
				}}},
			Question: &flowrun.Question{Key: "blocked:r-s2-dev1", Kind: flowrun.KindBlocked, Story: "2", Text: "BLOCKED"},
			Kept:     []flowrun.Finding{{Severity: "Minor", File: "a.go", Line: 3, Fix: "tidy it"}},
		},
		Costs: flowview.Costs{Spent: spent, ByStory: map[string]float64{"1": 1.41}, Projection: &projected},
		Times: map[sched.JobID]core.JobTimes{3: {Started: t0, Ended: t0.Add(14 * time.Minute)}, 4: {Started: t0.Add(15 * time.Minute)},
			5: {Waiting: "waits for the account's usage limit (5-hour, resets 16:30)"}},
	}
	card := &core.FlowCard{Run: "r", Key: "blocked:r-s2-dev1", Kind: "blocked-decision", Story: "2", Text: "BLOCKED"}
	raw, err := json.Marshal(flowOf(view, false, card))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	summary := got["summary"].(map[string]any)
	assert.Equal(t, "parked", summary["status"])
	assert.Equal(t, "blocked-decision", summary["asks"])
	assert.InDelta(t, 4.71, summary["spent"], 1e-9)
	story := got["stories"].([]any)[0].(map[string]any)
	assert.Equal(t, map[string]any{"dev": "passed", "gates": "passed", "review": "passed", "fix": "skipped"}, story["cells"])
	steps := story["steps"].([]any)
	dev := steps[0].(map[string]any)
	assert.Equal(t, "2026-11-09T10:00:00Z", dev["started"])
	assert.Equal(t, "2026-11-09T10:14:00Z", dev["ended"])
	gate := steps[1].(map[string]any)
	assert.Equal(t, "", gate["ended"], "a step whose latest job runs has no end")
	assert.Equal(t, []any{map[string]any{"text": "go test ./...", "verdict": "", "job": float64(4)}}, gate["gates"])
	assert.Equal(t, "", gate["waiting"], "a step whose job runs waits for nothing")
	review := steps[2].(map[string]any)
	assert.Equal(t, "waits for the account's usage limit (5-hour, resets 16:30)", review["waiting"], "a waiting step says why")
	assert.Equal(t, []any{"Minor a.go:3 tidy it"}, got["kept"])
	assert.Equal(t, "blocked:r-s2-dev1", got["question"].(map[string]any)["key"])
	costs := got["costs"].(map[string]any)
	assert.InDelta(t, 9.80, costs["projection"], 1e-9)
	assert.Equal(t, []any{}, costs["unpriced"])
	assert.Contains(t, string(raw), `"unpriced_models":[]`)
	named := view
	named.Costs.UnpricedModels = []string{"claude-x-9"}
	withModels, err := json.Marshal(flowOf(named, false, card))
	require.NoError(t, err)
	assert.Contains(t, string(withModels), `"unpriced_models":["claude-x-9"]`)

	lost, err := json.Marshal(flowOf(view, true, card))
	require.NoError(t, err)
	assert.Contains(t, string(lost), `"status":"lost"`)
}

func TestFlowOf_TheQuestionIsTheCard(t *testing.T) {
	view := core.FlowView{Detail: flowview.FlowDetail{Question: &flowrun.Question{Key: "raw", Kind: flowrun.KindBlocked, Text: "raw text"}}}
	card := &core.FlowCard{Run: "r", Key: "k1", Kind: "needs-context", Story: "3", Text: "the question", Ask: "may the chip show asks?",
		Reading: "the spec is silent", Recommend: "show the kind", Paths: []string{"a.go", "b.go"}, Words: []string{"retry", "stop"}, FreeText: true,
		Context: "the chip has no room", Options: []core.FlowOption{{Answer: "show the kind", Note: "short", Recommended: true}, {Answer: "Redo: x", Redo: true}},
		Meanings: map[string]string{"retry": "runs it again", "stop": "ends the run here"},
		Thread:   []core.FlowTurn{{Owner: true, Text: "why?"}, {Text: "no room", Options: []core.FlowOption{{Answer: "hide it", Note: "simple"}}}, {Owner: true, Text: "and?"}, {Replying: true}, {Failed: "a usage limit"}},
		Discuss:  true, Replying: true}
	raw, err := json.Marshal(flowOf(view, false, card))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	opt := func(answer, note string, redo, recommended bool) map[string]any {
		return map[string]any{"answer": answer, "note": note, "redo": redo, "recommended": recommended}
	}
	turn := func(owner bool, text string, options []any, replying bool, failed string) map[string]any {
		return map[string]any{"owner": owner, "text": text, "options": options, "replying": replying, "failed": failed}
	}
	assert.Equal(t, map[string]any{"run": "r", "key": "k1", "kind": "needs-context", "story": "3", "text": "the question", "ask": "may the chip show asks?",
		"reading": "the spec is silent", "recommend": "show the kind", "paths": []any{"a.go", "b.go"}, "words": []any{"retry", "stop"}, "free": true,
		"context": "the chip has no room", "options": []any{opt("show the kind", "short", false, true), opt("Redo: x", "", true, false)},
		"meanings": map[string]any{"retry": "runs it again", "stop": "ends the run here"},
		"thread": []any{turn(true, "why?", []any{}, false, ""), turn(false, "no room", []any{opt("hide it", "simple", false, false)}, false, ""),
			turn(true, "and?", []any{}, false, ""), turn(false, "", []any{}, true, ""), turn(false, "", []any{}, false, "a usage limit")},
		"discuss": true, "replying": true, "earlier": float64(0)}, got["question"])
}

func TestFlowOf_ACardWithNoPathsOrWordsSendsEmptyLists(t *testing.T) {
	raw, err := json.Marshal(flowOf(core.FlowView{}, false, &core.FlowCard{Run: "r", Key: "k"}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"paths":[]`)
	assert.Contains(t, string(raw), `"words":[]`)
	assert.Contains(t, string(raw), `"options":[]`)
	assert.Contains(t, string(raw), `"meanings":{}`)
	assert.Contains(t, string(raw), `"thread":[]`)
	assert.NotContains(t, string(raw), `"paths":null`)
	assert.NotContains(t, string(raw), `"words":null`)
}

func TestFlowOf_NoCardIsNoQuestion(t *testing.T) {
	view := core.FlowView{Detail: flowview.FlowDetail{Question: &flowrun.Question{Key: "raw", Kind: flowrun.KindBlocked, Text: "raw text"}}}
	raw, err := json.Marshal(flowOf(view, false, nil))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"question":null`)
}

func TestFlowOf_AnEngineLostCardIsAQuestionOfItsOwnKind(t *testing.T) {
	card := &core.FlowCard{Run: "r", Key: "engine:7", Kind: core.FlowCardEngineLost, Words: []string{"resume"}, FreeText: false, Paths: []string{"/logs/7.log"}}
	view := core.FlowView{Detail: flowview.FlowDetail{Summary: flowview.Summary{Status: flowrun.Running, Run: "r"}}}
	raw, err := json.Marshal(flowOf(view, true, card))
	require.NoError(t, err)
	var got struct {
		Summary  struct{ Status string } `json:"summary"`
		Question flowQuestionJSON        `json:"question"`
	}
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "lost", got.Summary.Status)
	assert.Equal(t, flowQuestionKind("engine-lost"), got.Question.Kind)
	assert.Equal(t, "r", got.Question.Run, "the card names its run, which the board answers")
	assert.Equal(t, []string{"resume"}, got.Question.Words)
	assert.False(t, got.Question.Free)
	assert.Equal(t, []string{"/logs/7.log"}, got.Question.Paths)
}

func TestFlowStateOf_TakesTheLostFlagAndCardOfThePlanItsBoardIsOf(t *testing.T) {
	card := &core.FlowCard{Run: "r", Key: "k"}
	v := core.InstanceView{Flows: []core.FlowSummary{
		{Summary: flowview.Summary{Plan: "a.md"}},
		{Summary: flowview.Summary{Plan: "b.md"}, Lost: true, Card: card},
	}}
	lost, got := flowStateOf(v, "b.md")
	assert.True(t, lost)
	assert.Equal(t, card, got)
	lost, got = flowStateOf(v, "a.md")
	assert.False(t, lost)
	assert.Nil(t, got)
	lost, got = flowStateOf(v, "none.md")
	assert.False(t, lost)
	assert.Nil(t, got)
}

func TestFlowQuestionKind_HoldsTheKindsTheCardsCarry(t *testing.T) {
	values := unions()[reflect.TypeFor[flowQuestionKind]()].values
	for _, want := range []string{"commit-failed", "settle", "triage", "plan-check", "form", "open-finding", "engine-lost", "lane", ""} {
		assert.Contains(t, values, want)
	}
}

func TestFlowQuestionKind_HoldsThePipelineKinds(t *testing.T) {
	values := unions()[reflect.TypeFor[flowQuestionKind]()].values
	for _, want := range []string{"gate-draft", "gate-run", "pipeline-ended", "pipeline-unreadable"} {
		assert.Contains(t, values, want)
	}
}

func TestFlowSummaryOf_CarriesThePipeline(t *testing.T) {
	of := func(rec *flowpipe.Record) flowSummaryJSON {
		return flowSummaryOf(core.FlowSummary{Summary: flowview.Summary{Pipeline: rec}})
	}
	got := of(&flowpipe.Record{ID: "p", State: flowpipe.StateDrafting})
	assert.Equal(t, &flowPipelineJSON{ID: "p", State: "drafting"}, got.Pipeline)
	for _, state := range []string{"submitted", "drafting", "drafted", "running", "ended", "cancelled"} {
		got := of(&flowpipe.Record{ID: "p", State: state})
		require.NotNil(t, got.Pipeline, state)
		assert.Equal(t, flowPipelineState(state), got.Pipeline.State, state)
	}
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"pipeline":{"id":"p","state":"drafting"}`)

	raw, err = json.Marshal(of(nil))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"pipeline":null`)

	got = of(&flowpipe.Record{ID: "p", State: "someday", Schema: flowpipe.Schema + 1})
	require.NotNil(t, got.Pipeline)
	assert.Equal(t, flowPipelineState(""), got.Pipeline.State)
	assert.Equal(t, "p", got.Pipeline.ID)
}

func TestFlowSummaryOf_CarriesTheKind(t *testing.T) {
	for _, kind := range []string{flowview.KindRun, flowview.KindDraft, ""} {
		got := flowSummaryOf(core.FlowSummary{Summary: flowview.Summary{Kind: kind, Run: "r"}})
		assert.Equal(t, flowKind(kind), got.Kind, kind)
	}
	raw, err := json.Marshal(flowSummaryOf(core.FlowSummary{Summary: flowview.Summary{Kind: flowview.KindDraft}}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"kind":"draft"`)
	raw, err = json.Marshal(flowSummaryOf(core.FlowSummary{}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"kind":""`, "a flow with no engine sends an empty kind")
}

func TestFlowOf_ADraftsCardIsAQuestionOfItsKind(t *testing.T) {
	card := &core.FlowCard{Run: "p-draft", Key: "settle:1", Kind: flowcore.KindSettle, Words: []string{"continue", "stop"}, FreeText: true}
	view := core.FlowView{Detail: flowview.FlowDetail{Summary: flowview.Summary{Kind: flowview.KindDraft, Status: flowrun.Parked, Run: "p-draft", Asks: flowcore.KindSettle}}}
	raw, err := json.Marshal(flowOf(view, false, card))
	require.NoError(t, err)
	var got struct {
		Summary struct {
			Kind flowKind
			Asks flowQuestionKind
		} `json:"summary"`
		Question flowQuestionJSON `json:"question"`
	}
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, flowKind("draft"), got.Summary.Kind)
	assert.Equal(t, flowQuestionKind("settle"), got.Summary.Asks)
	assert.Equal(t, "p-draft", got.Question.Run)
	assert.Equal(t, flowQuestionKind("settle"), got.Question.Kind)
	assert.Equal(t, []string{"continue", "stop"}, got.Question.Words)
	assert.True(t, got.Question.Free)
}

func TestFlowStepKind_HoldsTheManagersStep(t *testing.T) {
	values := unions()[reflect.TypeFor[flowStepKind]()].values
	assert.Contains(t, values, "mgr")
	assert.Contains(t, values, "docs")
}

func TestSessionJSON_CarriesTheFlows(t *testing.T) {
	v := core.InstanceView{ID: 4, Title: "s", Flows: []core.FlowSummary{
		{Summary: flowview.Summary{Plan: "docs/a.md", Stage: flowview.StageRun, Status: flowrun.Running, Done: 2, Total: 5}, Lost: true, Spent: 4.71, Priced: true},
		{Summary: flowview.Summary{Plan: "docs/b-design.md", Stage: flowview.StageDesign, Status: flowview.StatusDesigning}},
	}}
	s := sessionOf(1, v)
	require.Len(t, s.Flows, 2)
	assert.Equal(t, flowLost, s.Flows[0].Status)
	require.NotNil(t, s.Flows[0].Spent)
	assert.InDelta(t, 4.71, *s.Flows[0].Spent, 1e-9)
	assert.Nil(t, s.Flows[1].Spent, "not priced is null, never 0")
	assert.Equal(t, []flowSummaryJSON{}, sessionOf(1, core.InstanceView{}).Flows, "an empty list for none")
}

func TestBuildTreeLimit_HeadingsCarryTheirLines(t *testing.T) {
	text := "# Title\n\nsome text\n\n## Two\n\n```\n## not a heading\n```\n\n### Three\n"
	blocks, cut := buildTreeLimit(text, 1<<20, 1000, true)
	assert.False(t, cut)
	var lines []int
	for _, b := range blocks {
		if b.T == "h" {
			lines = append(lines, b.Line)
		}
	}
	assert.Equal(t, []int{1, 5, 11}, lines)
	plain, _ := buildTree(text)
	assert.Zero(t, plain[0].Line, "a message's tree carries no lines")
	_, cut = buildTreeLimit(text, 1<<20, 2, true)
	assert.True(t, cut, "past its node bound the tree says it is cut")
}

func TestFlowOf_CellsEncodeAsStringsAndNoneAsAnEmptyObject(t *testing.T) {
	view := core.FlowView{Detail: flowview.FlowDetail{Stories: []flowview.StoryView{
		{ID: "1", Cells: map[string]string{"dev": flowview.CellPassed, "fix": flowview.CellSkipped}},
		{ID: "2"},
	}}}
	raw, err := json.Marshal(flowOf(view, false, nil))
	require.NoError(t, err)
	var got struct {
		Stories []struct {
			Cells json.RawMessage `json:"cells"`
		} `json:"stories"`
	}
	require.NoError(t, json.Unmarshal(raw, &got))
	require.Len(t, got.Stories, 2)
	assert.JSONEq(t, `{"dev":"passed","fix":"skipped"}`, string(got.Stories[0].Cells))
	assert.Equal(t, `{}`, string(got.Stories[1].Cells), "none is an empty object, never null")
}

func TestFlowSummaryOf_ConvertsStageStatusAndAsks(t *testing.T) {
	f := core.FlowSummary{Summary: flowview.Summary{Stage: flowview.StageRun, Status: flowrun.Parked, Asks: flowrun.KindBlocked}}
	got := flowSummaryOf(f)
	assert.Equal(t, flowStageName("run"), got.Stage)
	assert.Equal(t, flowStatus("parked"), got.Status)
	assert.Equal(t, flowQuestionKind("blocked-decision"), got.Asks)
	f.Lost = true
	assert.Equal(t, flowLost, flowSummaryOf(f).Status)
}

// An engine-lost card has no open question in its summary, so the summary's
// asks (the flow tab's dot, the "Flow asks" list) comes from the card's kind.
func TestFlowSummaryOf_AsksFollowsTheCardWhenTheSummaryHasNoQuestion(t *testing.T) {
	f := core.FlowSummary{
		Summary: flowview.Summary{Status: flowrun.Running, Run: "r"}, Lost: true,
		Card: &core.FlowCard{Run: "r", Key: "engine:7", Kind: core.FlowCardEngineLost},
	}
	assert.Equal(t, flowQuestionKind("engine-lost"), flowSummaryOf(f).Asks)
	f.Card = nil
	assert.Equal(t, flowQuestionKind(""), flowSummaryOf(f).Asks)
}

// The fleet's flow summary changes when the manager starts or stops replying,
// which is what reads the board again (flowKey): a reply that lands in the
// same second as the owner's message moves no Updated stamp.
func TestFlowSummaryOf_SaysWhenTheManagerIsReplying(t *testing.T) {
	assert.False(t, flowSummaryOf(core.FlowSummary{}).Replying)
	assert.False(t, flowSummaryOf(core.FlowSummary{Card: &core.FlowCard{Run: "r"}}).Replying)
	got := flowSummaryOf(core.FlowSummary{Card: &core.FlowCard{Run: "r", Replying: true}})
	assert.True(t, got.Replying)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"replying":true`)
}

func TestFlowOf_TheCardSaysHowManyEarlierEntriesItLeftOut(t *testing.T) {
	view := core.FlowView{Detail: flowview.FlowDetail{Question: &flowrun.Question{Key: "k1", Kind: flowrun.KindBlocked}}}
	raw, err := json.Marshal(flowOf(view, false, &core.FlowCard{Run: "r", Key: "k1", Kind: "blocked", Thread: []core.FlowTurn{{Owner: true, Text: "q"}}, Earlier: 6}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"earlier":6`)
}
