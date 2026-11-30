package script

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingHost captures each sync primitive method call by name so
// tests can assert the Lua primitive wired through to the right Host
// method in the right order.
type recordingHost struct {
	fakeHost
	calls []string
}

func (h *recordingHost) CursorUp()            { h.calls = append(h.calls, "CursorUp") }
func (h *recordingHost) CursorDown()          { h.calls = append(h.calls, "CursorDown") }
func (h *recordingHost) ToggleDiff()          { h.calls = append(h.calls, "ToggleDiff") }
func (h *recordingHost) WorkspacePrev()       { h.calls = append(h.calls, "WorkspacePrev") }
func (h *recordingHost) WorkspaceNext()       { h.calls = append(h.calls, "WorkspaceNext") }
func (h *recordingHost) ResetAgentScroll()    { h.calls = append(h.calls, "ResetAgentScroll") }
func (h *recordingHost) ResetTerminalScroll() { h.calls = append(h.calls, "ResetTerminalScroll") }

// dispatchExpectYield runs a handler bound to key and asserts it
// yielded (deferred primitives always yield). Returns the fakeHost so
// tests can inspect the enqueued intent.
func dispatchExpectYield(t *testing.T, e *Engine, key string) *fakeHost {
	t.Helper()
	h := &fakeHost{}
	_, err := e.Dispatch(context.Background(), key, h)
	if err != nil {
		t.Fatalf("dispatch %q: %v", key, err)
	}
	if len(h.enqueued) == 0 {
		t.Fatalf("dispatch %q: no intent enqueued", key)
	}
	return h
}

func TestCsActionsQuitEnqueuesIntent(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("q", function() cs.actions.quit() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "q")
	require.Len(t, h.enqueued, 1)
	_, ok := h.enqueued[0].(QuitIntent)
	assert.True(t, ok)
}

func TestCsActionsPushSelectedDefaultsConfirmTrue(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("p", function() cs.actions.push_selected() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "p")
	intent := h.enqueued[0].(PushSelectedIntent)
	assert.True(t, intent.Confirm)
}

func TestCsActionsPushSelectedRespectsConfirmFalse(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("p", function() cs.actions.push_selected{confirm=false} end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "p")
	intent := h.enqueued[0].(PushSelectedIntent)
	assert.False(t, intent.Confirm)
}

func TestCsActionsKillSelectedDefaultsConfirmTrue(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("k", function() cs.actions.kill_selected() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "k")
	intent := h.enqueued[0].(KillSelectedIntent)
	assert.True(t, intent.Confirm)
}

func TestCsActionsKillSelectedRespectsConfirmFalse(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("k", function() cs.actions.kill_selected{confirm=false} end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "k")
	intent := h.enqueued[0].(KillSelectedIntent)
	assert.False(t, intent.Confirm)
}

func TestCsActionsStashSelectedDefaults(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("s", function() cs.actions.stash_selected() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "s")
	intent := h.enqueued[0].(StashIntent)
	assert.True(t, intent.Confirm)
	assert.True(t, intent.Help)
}

func TestCsActionsStashSelectedAllowsOverrides(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("s", function() cs.actions.stash_selected{confirm=false, help=false} end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "s")
	intent := h.enqueued[0].(StashIntent)
	assert.False(t, intent.Confirm)
	assert.False(t, intent.Help)
}

func TestCsActionsResumeSelectedEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("r", function() cs.actions.resume_selected() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "r")
	_, ok := h.enqueued[0].(ResumeIntent)
	assert.True(t, ok)
}

func TestCsActionsRestartWithOptionsSelected(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("R", function() cs.actions.restart_with_options_selected() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "R")
	_ = h.enqueued[0].(RestartWithOptionsIntent)
}

func TestCsActionsOpenReview(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("c", function() cs.actions.open_review() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "c")
	_ = h.enqueued[0].(OpenReviewIntent)
}

func TestCsActionsNewInstanceDefaults(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("n", function() cs.actions.new_instance() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "n")
	intent := h.enqueued[0].(NewInstanceIntent)
	assert.False(t, intent.Prompt)
	assert.Equal(t, "", intent.Title)
}

func TestCsActionsNewInstanceParsesPromptAndTitle(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("N", function() cs.actions.new_instance{prompt=true, title="hello"} end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "N")
	intent := h.enqueued[0].(NewInstanceIntent)
	assert.True(t, intent.Prompt)
	assert.Equal(t, "hello", intent.Title)
}

func TestCsActionsShowHelpEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("?", function() cs.actions.show_help() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "?")
	_, ok := h.enqueued[0].(ShowHelpIntent)
	assert.True(t, ok)
}

func TestCsActionsOpenWorkspacePickerEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("W", function() cs.actions.open_workspace_picker() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "W")
	_, ok := h.enqueued[0].(WorkspacePickerIntent)
	assert.True(t, ok)
}

func TestCsActionsOpenSettingsEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("S", function() cs.actions.open_settings() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "S")
	_, ok := h.enqueued[0].(SettingsIntent)
	assert.True(t, ok)
}

func TestCsActionsAnswerFlowCardEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("A", function() cs.actions.answer_flow_card() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "A")
	_, ok := h.enqueued[0].(AnswerFlowCardIntent)
	assert.True(t, ok)
}

func TestCsActionsInlineAttachPanes(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`
		cs.bind("a", function() cs.actions.inline_attach_agent() end)
		cs.bind("t", function() cs.actions.inline_attach_terminal() end)
	`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "a")
	agent := h.enqueued[0].(InlineAttachIntent)
	assert.Equal(t, AttachPaneAgent, agent.Pane)

	h = dispatchExpectYield(t, e, "t")
	term := h.enqueued[0].(InlineAttachIntent)
	assert.Equal(t, AttachPaneTerminal, term.Pane)
}

func TestCsActionsFullscreenAttachPanes(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`
		cs.bind("A", function() cs.actions.fullscreen_attach_agent() end)
		cs.bind("T", function() cs.actions.fullscreen_attach_terminal() end)
	`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "A")
	agent := h.enqueued[0].(FullscreenAttachIntent)
	assert.Equal(t, AttachPaneAgent, agent.Pane)

	h = dispatchExpectYield(t, e, "T")
	term := h.enqueued[0].(FullscreenAttachIntent)
	assert.Equal(t, AttachPaneTerminal, term.Pane)
}

func TestCsActionsQuickInputPanes(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`
		cs.bind("a", function() cs.actions.quick_input_agent() end)
		cs.bind("t", function() cs.actions.quick_input_terminal() end)
	`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "a")
	agent := h.enqueued[0].(QuickInputIntent)
	assert.Equal(t, AttachPaneAgent, agent.Pane)

	h = dispatchExpectYield(t, e, "t")
	term := h.enqueued[0].(QuickInputIntent)
	assert.Equal(t, AttachPaneTerminal, term.Pane)
}

func TestCsActionsMergeSelectedEnqueues(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("m", function() cs.actions.merge_selected() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "m")
	_, ok := h.enqueued[0].(MergeSessionsIntent)
	assert.True(t, ok)
}

func TestActionsNewFromIssueEnqueuesIntent(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("I", function() cs.actions.new_from_issue() end)`))
	e.EndLoad()

	h := dispatchExpectYield(t, e, "I")
	_, ok := h.enqueued[0].(NewFromIssueIntent)
	assert.True(t, ok)
}

func TestCsActionsSyncPrimitivesCallHost(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	h := &recordingHost{}
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`
		cs.bind("a", function() cs.actions.cursor_up() end)
		cs.bind("b", function() cs.actions.cursor_down() end)
		cs.bind("c", function() cs.actions.toggle_diff() end)
		cs.bind("d", function() cs.actions.workspace_prev() end)
		cs.bind("e", function() cs.actions.workspace_next() end)
		cs.bind("f", function() cs.actions.reset_agent_scroll() end)
		cs.bind("g", function() cs.actions.reset_terminal_scroll() end)
	`))
	e.EndLoad()

	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		_, err := e.Dispatch(context.Background(), k, h)
		require.NoError(t, err)
	}
	assert.Equal(t, []string{
		"CursorUp", "CursorDown", "ToggleDiff", "WorkspacePrev", "WorkspaceNext",
		"ResetAgentScroll", "ResetTerminalScroll",
	}, h.calls)
}

func TestSyncActions_FleetPrimitivesReachHost(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	h := &fakeHost{}
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`
		cs.bind("]", function() cs.actions.next_waiting() end)
		cs.bind("[", function() cs.actions.prev_waiting() end)
		cs.bind("\\", function() cs.actions.toggle_rail() end)
		cs.bind("T", function() cs.actions.toggle_terminal_pane() end)
		cs.bind("tab", function() cs.actions.toggle_overview() end)
		cs.bind("ctrl+up", function() cs.actions.resize_split_up() end)
		cs.bind("ctrl+down", function() cs.actions.resize_split_down() end)
	`))
	e.EndLoad()

	for _, key := range []string{"]", "[", "\\", "T", "tab", "ctrl+up", "ctrl+down"} {
		_, err := e.Dispatch(context.Background(), key, h)
		require.NoError(t, err, key)
	}
	assert.Equal(t, 1, h.nextWaitingCalls)
	assert.Equal(t, 1, h.prevWaitingCalls)
	assert.Equal(t, 1, h.toggleRailCalls)
	assert.Equal(t, 1, h.toggleTerminalPaneCalls)
	assert.Equal(t, 1, h.toggleOverviewCalls)
	assert.Equal(t, 1, h.resizeSplitUpCalls)
	assert.Equal(t, 1, h.resizeSplitDownCalls)
}

func TestSyncActions_ToggleFeedbackViewReachesTheHost(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	h := &fakeHost{}
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("Q", function() cs.actions.toggle_feedback_view() end)`))
	e.EndLoad()

	matched, err := e.Dispatch(context.Background(), "Q", h)
	require.NoError(t, err)
	assert.True(t, matched)
	assert.Equal(t, 1, h.toggleFeedbackViewCalls)
}

func TestSyncActions_ToggleWorkViewReachesTheHost(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	h := &fakeHost{}
	e.BeginLoad("t.lua")
	require.NoError(t, e.L.DoString(`cs.bind("Q", function() cs.actions.toggle_work_view() end)`))
	e.EndLoad()

	matched, err := e.Dispatch(context.Background(), "Q", h)
	require.NoError(t, err)
	assert.True(t, matched)
	assert.Equal(t, 1, h.toggleWorkViewCalls)
}

func TestDefaults_WTogglesTheWorkView(t *testing.T) {
	e := NewEngine(nil)
	defer e.Close()
	e.LoadDefaults()
	h := &fakeHost{}

	matched, err := e.Dispatch(context.Background(), "w", h)
	require.NoError(t, err)
	assert.True(t, matched, "script/defaults.lua binds w")
	assert.Equal(t, 1, h.toggleWorkViewCalls)
}
