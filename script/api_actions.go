package script

import lua "github.com/yuin/gopher-lua"

// installActions wires cs.actions.* onto the already-constructed cs
// table. The primitives split into two categories:
//
//   - Sync: execute on the dispatch goroutine by calling a Host
//     method directly (no overlay, no tea.Cmd). Safe because the
//     engine mutex serializes dispatches.
//
//   - Deferred: enqueue an Intent on the host and yield the current
//     coroutine with the resulting IntentID so cs.await routes the
//     resume back in. Any UI work that opens an overlay or produces a
//     tea.Cmd goes through this path (added in Tasks 7-9).
//
// Deferred variants installed here always call L.Yield, so a bare call
// already waits: the handler stays parked until the host resumes it
// once the intent completes, and code after the call runs then.
// Wrapping the call in cs.await (cs.await(cs.actions.quit())) is
// equivalent, since the resumed action returns nil and cs.await(nil)
// returns at once.
func installActions(L *lua.LState, e *Engine) {
	actions := L.NewTable()

	installSyncActions(L, e, actions)
	installDeferredActions(L, e, actions)

	cs, ok := L.GetGlobal("cs").(*lua.LTable)
	if !ok {
		// Should never happen — installAPI runs before installActions.
		return
	}
	cs.RawSetString("actions", actions)
}

// installSyncActions attaches the primitives that run on the dispatch
// goroutine. Each delegates to a method on the currently-dispatching
// Host, which the engine stores in curHost for the duration of
// runAction.
func installSyncActions(L *lua.LState, e *Engine, actions *lua.LTable) {
	actions.RawSetString("cursor_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.CursorUp()
		}
		return 0
	}))
	actions.RawSetString("cursor_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.CursorDown()
		}
		return 0
	}))
	actions.RawSetString("toggle_diff", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ToggleDiff()
		}
		return 0
	}))
	actions.RawSetString("workspace_prev", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.WorkspacePrev()
		}
		return 0
	}))
	actions.RawSetString("workspace_next", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.WorkspaceNext()
		}
		return 0
	}))

	// Scroll actions — route through the active pane (diff > focused).
	actions.RawSetString("scroll_line_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollLineUp()
		}
		return 0
	}))
	actions.RawSetString("scroll_line_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollLineDown()
		}
		return 0
	}))
	actions.RawSetString("scroll_page_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollPageUp()
		}
		return 0
	}))
	actions.RawSetString("scroll_page_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollPageDown()
		}
		return 0
	}))
	actions.RawSetString("scroll_top", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollTop()
		}
		return 0
	}))
	actions.RawSetString("scroll_bottom", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollBottom()
		}
		return 0
	}))

	// Explicit terminal scroll — ignores diff-visible and focused-pane state.
	actions.RawSetString("scroll_terminal_line_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollTerminalLineUp()
		}
		return 0
	}))
	actions.RawSetString("scroll_terminal_line_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollTerminalLineDown()
		}
		return 0
	}))
	actions.RawSetString("scroll_terminal_page_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollTerminalPageUp()
		}
		return 0
	}))
	actions.RawSetString("scroll_terminal_page_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ScrollTerminalPageDown()
		}
		return 0
	}))

	// Pane-explicit scroll-mode reset — drops the named pane back to the
	// live tail. No-op when the pane isn't scrolled. Used by the default
	// `a`/`t` bindings to wake a scrolled-back pane before opening the
	// quick-input bar.
	actions.RawSetString("reset_agent_scroll", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ResetAgentScroll()
		}
		return 0
	}))
	actions.RawSetString("reset_terminal_scroll", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ResetTerminalScroll()
		}
		return 0
	}))

	// List jump actions.
	actions.RawSetString("list_page_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ListPageUp()
		}
		return 0
	}))
	actions.RawSetString("list_page_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ListPageDown()
		}
		return 0
	}))
	actions.RawSetString("list_top", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ListTop()
		}
		return 0
	}))
	actions.RawSetString("list_bottom", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ListBottom()
		}
		return 0
	}))

	// Fleet actions — attention jumps and layout toggles/resize.
	actions.RawSetString("next_waiting", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.NextWaiting()
		}
		return 0
	}))
	actions.RawSetString("prev_waiting", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.PrevWaiting()
		}
		return 0
	}))
	actions.RawSetString("toggle_rail", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ToggleRail()
		}
		return 0
	}))
	actions.RawSetString("toggle_terminal_pane", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ToggleTerminalPane()
		}
		return 0
	}))
	actions.RawSetString("toggle_overview", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ToggleOverview()
		}
		return 0
	}))
	actions.RawSetString("toggle_work_view", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ToggleWorkView()
		}
		return 0
	}))
	actions.RawSetString("toggle_feedback_view", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ToggleFeedbackView()
		}
		return 0
	}))
	actions.RawSetString("resize_split_up", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ResizeSplitUp()
		}
		return 0
	}))
	actions.RawSetString("resize_split_down", L.NewFunction(func(L *lua.LState) int {
		if e.curHost != nil {
			e.curHost.ResizeSplitDown()
		}
		return 0
	}))
}

// installDeferredActions attaches primitives that can't complete on
// the dispatch goroutine — they open overlays, emit tea.Cmds, or
// otherwise need the main loop. Each enqueues an Intent on the Host,
// records the returned IntentID on e.lastEnqueued so bare cs.await()
// can consume it, and yields the running coroutine with the id so
// runAction can re-track it under that id. Even if a handler forgets
// cs.await, the yield leaves the coroutine parked cleanly rather than
// racing ahead into host-owned state.
func installDeferredActions(L *lua.LState, e *Engine, actions *lua.LTable) {
	enqueue := e.enqueueAndYield

	actions.RawSetString("quit", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, QuitIntent{})
	}))

	actions.RawSetString("push_selected", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, PushSelectedIntent{Confirm: optBool(L, "confirm", true)})
	}))

	actions.RawSetString("kill_selected", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, KillSelectedIntent{Confirm: optBool(L, "confirm", true)})
	}))

	actions.RawSetString("stash_selected", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, StashIntent{
			Confirm: optBool(L, "confirm", true),
			Help:    optBool(L, "help", true),
		})
	}))

	actions.RawSetString("resume_selected", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, ResumeIntent{})
	}))

	actions.RawSetString("restart_with_options_selected", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, RestartWithOptionsIntent{})
	}))

	actions.RawSetString("open_review", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, OpenReviewIntent{})
	}))

	actions.RawSetString("new_instance", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, NewInstanceIntent{
			Prompt: optBool(L, "prompt", false),
			Title:  optString(L, "title", ""),
		})
	}))

	actions.RawSetString("show_help", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, ShowHelpIntent{})
	}))

	actions.RawSetString("open_workspace_picker", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, WorkspacePickerIntent{})
	}))

	actions.RawSetString("open_settings", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, SettingsIntent{})
	}))

	actions.RawSetString("answer_flow_card", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, AnswerFlowCardIntent{})
	}))

	actions.RawSetString("inline_attach_agent", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, InlineAttachIntent{Pane: AttachPaneAgent})
	}))
	actions.RawSetString("inline_attach_terminal", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, InlineAttachIntent{Pane: AttachPaneTerminal})
	}))
	actions.RawSetString("fullscreen_attach_agent", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, FullscreenAttachIntent{Pane: AttachPaneAgent})
	}))
	actions.RawSetString("fullscreen_attach_terminal", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, FullscreenAttachIntent{Pane: AttachPaneTerminal})
	}))
	actions.RawSetString("quick_input_agent", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, QuickInputIntent{Pane: AttachPaneAgent})
	}))
	actions.RawSetString("quick_input_terminal", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, QuickInputIntent{Pane: AttachPaneTerminal})
	}))

	actions.RawSetString("toggle_file_explorer", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, ToggleFileExplorerIntent{})
	}))

	actions.RawSetString("merge_selected", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, MergeSessionsIntent{})
	}))

	actions.RawSetString("new_from_issue", L.NewFunction(func(L *lua.LState) int {
		return enqueue(L, NewFromIssueIntent{})
	}))
}

// enqueueAndYield enqueues intent on the current host, records its id on
// e.lastEnqueued so a bare cs.await() can consume it, and yields the
// running coroutine with the id. Without a host (no dispatch) it does
// nothing. The deferred cs.actions.* primitives use it; the yielding
// instance and ctx methods use waitIn.
func (e *Engine) enqueueAndYield(L *lua.LState, intent Intent) int {
	if e.curHost == nil {
		return 0
	}
	id := e.curHost.Enqueue(intent)
	e.lastEnqueued = id
	return L.Yield(lua.LNumber(id))
}

// waitIn is enqueueAndYield for the yielding method op (lifecycleOp,
// ctxNewInstance), which has checked for a host already: it also records
// op, and inst, the instance userdata a lifecycle call acts on (nil for
// ctx:new_instance), under the intent's id (waitingIn), so a shutdown
// raises in the method rather than returning from it as if the TUI had
// replied, and the reply's view refreshes inst (luaValue).
func (e *Engine) waitIn(L *lua.LState, op string, inst *lua.LUserData, intent Intent) int {
	id := e.curHost.Enqueue(intent)
	e.lastEnqueued = id
	e.waitingIn[id] = waiting{op: op, inst: inst}
	return L.Yield(lua.LNumber(id))
}

// optBool reads a boolean field from the single table argument at
// index 1. Missing table or missing field returns def. The opt-table
// lets callers write cs.actions.push_selected{confirm=false} without a
// positional-argument ordering contract.
func optBool(L *lua.LState, field string, def bool) bool {
	if L.GetTop() < 1 {
		return def
	}
	t, ok := L.Get(1).(*lua.LTable)
	if !ok {
		return def
	}
	v := t.RawGetString(field)
	if v == lua.LNil {
		return def
	}
	return lua.LVAsBool(v)
}

// optString mirrors optBool for string fields. Non-string values
// (e.g. numbers) fall back to def rather than coercing, so a script
// that accidentally passes `title=123` gets predictable behavior.
func optString(L *lua.LState, field string, def string) string {
	if L.GetTop() < 1 {
		return def
	}
	t, ok := L.Get(1).(*lua.LTable)
	if !ok {
		return def
	}
	v := t.RawGetString(field)
	s, ok := v.(lua.LString)
	if !ok {
		return def
	}
	return string(s)
}
