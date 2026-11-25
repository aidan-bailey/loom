package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/script"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/ui"
	"os"
	"path/filepath"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
)

// scriptDoneMsg is dispatched when a script action finishes (success
// or failure). pendingIntents carries the Intents a handler enqueued
// (via cs.await(cs.actions.foo()), a lifecycle call or ctx:new_instance)
// before yielding — handleScriptDone dispatches each one, and the
// matching runXYZ, or the model's Reply, schedules a scriptResumeMsg
// when done.
//
// trace is the correlation ID minted at key-dispatch time; propagating
// it through the message lets every downstream log record (intent
// dispatch, script.error, coroutine resume) share one grep-able
// identifier.
//
// slot is the slot that was focused when the host snapshot was taken
// (see scriptHost.slot): the one a ctx:new_instance among
// pendingIntents creates in.
type scriptDoneMsg struct {
	err            error
	pendingActions []func(*home)
	notices        []string
	pendingIntents []pendingIntent
	trace          string
	key            string
	slot           *workspaceSlot
}

// scriptResumeMsg feeds a value back into a suspended handler
// coroutine keyed by id. Carries no Lua-specific state so the app
// layer stays independent of gopher-lua; the engine turns value (nothing,
// an error message or an instance, script.ResumeValue) into the Lua value
// the yielding call returns. trace is the originating dispatch's trace
// ID so the resumed work continues to correlate with the triggering key
// press.
type scriptResumeMsg struct {
	id    script.IntentID
	trace string
	value script.ResumeValue
}

// scriptHost implements script.Host for *home. newScriptHost allocates
// a fresh one per dispatch and per resume so notices, intents and
// deferred actions don't leak across script invocations.
//
// It deliberately holds no *home: its methods run on the Lua dispatch
// goroutine, concurrently with Update/View, so reads come from a
// snapshot taken on the Update goroutine and writes are deferred (see
// deferModelMutation).
type scriptHost struct {
	selected       core.InstanceView
	hasSelected    bool
	instances      []core.InstanceView
	configDir      string
	repoPath       string
	defaultProgram string
	branchPrefix   string
	// splitPane is the focused slot's pane at snapshot time. Only its
	// terminal is used, which is fixed at construction and locks itself.
	splitPane *ui.SplitPane
	// slot is the focused slot at snapshot time, whose repo path
	// ctx:new_instance defaults to and whose workspace it creates in.
	// Identity only: carried into scriptDoneMsg and compared on the Update
	// goroutine, never dereferenced by the host.
	slot *workspaceSlot

	mu      sync.Mutex
	notices []string
	intents []pendingIntent
	// actions holds model mutations recorded by the "sync" primitives
	// (cursor/scroll/diff/workspace navigation). They are applied on the
	// main goroutine in handleScriptDone rather than executed during
	// dispatch — see deferModelMutation.
	actions []func(*home)
}

// newScriptHost snapshots the model state the script.Host read methods
// expose. It must run on the Update goroutine (dispatchScript,
// handleScriptResume); the view slice is the host's own.
func newScriptHost(m *home) *scriptHost {
	h := &scriptHost{
		configDir:      m.configDir(),
		repoPath:       m.repoPath(),
		defaultProgram: m.program,
		splitPane:      m.splitPane,
		slot:           m.workspaceSlot,
	}
	if m.list != nil {
		// A creation flow's draft row (ID 0) is no instance yet: a
		// script sees only the model's.
		if sel := m.list.GetSelectedInstance(); sel != nil && sel.ID != 0 {
			h.selected, h.hasSelected = *sel, true
		}
		for _, v := range m.list.GetInstances() {
			if v.ID != 0 {
				h.instances = append(h.instances, v)
			}
		}
	}
	// A copy of the workspace's settings, as last published.
	h.branchPrefix = m.settings().GetBranchPrefix()
	return h
}

// SelectedInstance implements script.Host.
func (s *scriptHost) SelectedInstance() (core.InstanceView, bool) {
	return s.selected, s.hasSelected
}

// Instances implements script.Host.
func (s *scriptHost) Instances() []core.InstanceView {
	return s.instances
}

// ConfigDir implements script.Host.
func (s *scriptHost) ConfigDir() string {
	return s.configDir
}

// RepoPath implements script.Host.
func (s *scriptHost) RepoPath() string {
	return s.repoPath
}

// DefaultProgram implements script.Host.
func (s *scriptHost) DefaultProgram() string {
	return s.defaultProgram
}

// BranchPrefix implements script.Host.
func (s *scriptHost) BranchPrefix() string {
	return s.branchPrefix
}

// Notify queues a message for the error/info bar. Routed through
// scriptDoneMsg rather than setting errBox directly so the UI only
// changes on the main goroutine.
func (s *scriptHost) Notify(msg string) {
	s.mu.Lock()
	s.notices = append(s.notices, msg)
	s.mu.Unlock()
}

// Enqueue stages an intent for main-loop processing. The actual
// handoff (and resume plumbing) is wired in Task 10 — for now this
// just appends so scriptHost still satisfies script.Host.
func (s *scriptHost) Enqueue(intent script.Intent) script.IntentID {
	id := script.NewIntentID()
	s.mu.Lock()
	s.intents = append(s.intents, pendingIntent{id: id, intent: intent})
	s.mu.Unlock()
	return id
}

// deferModelMutation records a model mutation to run on the main
// goroutine in handleScriptDone. The "sync" primitives below (cursor /
// scroll / diff / workspace navigation) MUST use this: Engine.Dispatch
// runs inside a tea.Cmd goroutine that Bubble Tea executes concurrently
// with Update and View, and ui.List / ui.SplitPane have no internal
// locking. Recording the mutation and applying it on the main loop (the
// same pattern Enqueue uses for intents) removes the race.
// Reads come from the newScriptHost snapshot, so a handler does not see
// its own deferred mutations; this matches how Intents already defer
// their effects.
func (s *scriptHost) deferModelMutation(fn func(*home)) {
	s.mu.Lock()
	s.actions = append(s.actions, fn)
	s.mu.Unlock()
}

// deferFocusMutation is deferModelMutation for the primitives that move
// the selection or the focused slot: cursor and list navigation,
// workspace switches, waiting-jumps and the overview toggle. They apply
// only in stateDefault. The message can land after an awaited intent
// opened a flow, or after the user did; creation flows, inline attach
// and the prompt overlay act on the selection and the focused slot, so
// moving either under them would retarget the flow.
func (s *scriptHost) deferFocusMutation(fn func(*home)) {
	s.deferModelMutation(func(m *home) {
		if m.state != stateDefault {
			return
		}
		fn(m)
	})
}

// CursorUp implements script.Host.
func (s *scriptHost) CursorUp() {
	s.deferFocusMutation(func(m *home) { m.moveCursor(-1) })
}

// CursorDown implements script.Host.
func (s *scriptHost) CursorDown() {
	s.deferFocusMutation(func(m *home) { m.moveCursor(1) })
}

// ToggleDiff implements script.Host.
func (s *scriptHost) ToggleDiff() {
	s.deferModelMutation(func(m *home) { m.splitPane.ToggleDiff() })
}

// WorkspacePrev implements script.Host.
func (s *scriptHost) WorkspacePrev() {
	s.deferFocusMutation(func(m *home) { m.switchWorkspaceSlot(-1) })
}

// WorkspaceNext implements script.Host.
func (s *scriptHost) WorkspaceNext() {
	s.deferFocusMutation(func(m *home) { m.switchWorkspaceSlot(1) })
}

// switchWorkspaceSlot rotates the focused workspace slot by delta (-1 prev,
// +1 next) via loadSlot. No-op with one slot. Runs on the main goroutine
// via deferModelMutation, so the embedded focused-slot swap (m.list,
// m.splitPane, m.info, … and m.focusedSlot) does not race the render
// loop.
func (m *home) switchWorkspaceSlot(delta int) {
	if len(m.slots) <= 1 {
		return
	}
	newIdx := (m.focusedSlot + delta + len(m.slots)) % len(m.slots)
	m.loadSlot(newIdx)
	m.updateTabBarStatuses()
	m.persistFocusedWorkspace()
}

// ScrollLineUp through ScrollBottom and ScrollTerminalLineUp through
// ScrollTerminalPageDown are thin pass-throughs to SplitPane, recorded as
// deferred mutations (see deferModelMutation). The diff-visible >
// focused-pane routing is handled inside SplitPane itself; the
// agent-vs-terminal split exists so scripts can address each pane
// explicitly rather than relying on focus state.

// ScrollLineUp implements script.Host.
func (s *scriptHost) ScrollLineUp() {
	s.deferModelMutation(func(m *home) { m.splitPane.ScrollUp() })
}

// ScrollLineDown implements script.Host.
func (s *scriptHost) ScrollLineDown() {
	s.deferModelMutation(func(m *home) { m.splitPane.ScrollDown() })
}

// ScrollPageUp implements script.Host.
func (s *scriptHost) ScrollPageUp() {
	s.deferModelMutation(func(m *home) { m.splitPane.PageUp() })
}

// ScrollPageDown implements script.Host.
func (s *scriptHost) ScrollPageDown() {
	s.deferModelMutation(func(m *home) { m.splitPane.PageDown() })
}

// ScrollTop implements script.Host.
func (s *scriptHost) ScrollTop() {
	s.deferModelMutation(func(m *home) { m.splitPane.GotoTop() })
}

// ScrollBottom implements script.Host.
func (s *scriptHost) ScrollBottom() {
	s.deferModelMutation(func(m *home) { m.splitPane.GotoBottom() })
}

// ScrollTerminalLineUp implements script.Host.
func (s *scriptHost) ScrollTerminalLineUp() {
	s.deferModelMutation(func(m *home) { m.splitPane.ScrollTerminalUp() })
}

// ScrollTerminalLineDown implements script.Host.
func (s *scriptHost) ScrollTerminalLineDown() {
	s.deferModelMutation(func(m *home) { m.splitPane.ScrollTerminalDown() })
}

// ScrollTerminalPageUp implements script.Host.
func (s *scriptHost) ScrollTerminalPageUp() {
	s.deferModelMutation(func(m *home) { m.splitPane.PageTerminalUp() })
}

// ScrollTerminalPageDown implements script.Host.
func (s *scriptHost) ScrollTerminalPageDown() {
	s.deferModelMutation(func(m *home) { m.splitPane.PageTerminalDown() })
}

// ResetAgentScroll implements script.Host. ResetAgentToNormalMode is
// nil/Paused-instance safe (preview.go:325) and idempotent — no-op when
// the pane is not scrolled. Errors are surfaced through the same
// info-log path as the Esc handler in state_default.go.
func (s *scriptHost) ResetAgentScroll() {
	s.deferModelMutation(func(m *home) {
		selected := m.list.GetSelectedInstance()
		if err := m.splitPane.ResetAgentToNormalMode(selected); err != nil {
			log.For("ui").Info("scripthost.reset_agent_scroll_failed", "err", err)
		}
	})
}

// ResetTerminalScroll implements script.Host.
func (s *scriptHost) ResetTerminalScroll() {
	s.deferModelMutation(func(m *home) { m.splitPane.ResetTerminalToNormalMode() })
}

// ListPageUp implements script.Host.
func (s *scriptHost) ListPageUp() {
	s.deferFocusMutation(func(m *home) { m.list.PageUp() })
}

// ListPageDown implements script.Host.
func (s *scriptHost) ListPageDown() {
	s.deferFocusMutation(func(m *home) { m.list.PageDown() })
}

// ListTop implements script.Host.
func (s *scriptHost) ListTop() {
	s.deferFocusMutation(func(m *home) { m.list.Top() })
}

// ListBottom implements script.Host.
func (s *scriptHost) ListBottom() {
	s.deferFocusMutation(func(m *home) { m.list.Bottom() })
}

// NextWaiting implements script.Host.
func (s *scriptHost) NextWaiting() {
	s.deferFocusMutation(func(m *home) { m.jumpWaiting(1) })
}

// PrevWaiting implements script.Host.
func (s *scriptHost) PrevWaiting() {
	s.deferFocusMutation(func(m *home) { m.jumpWaiting(-1) })
}

// ToggleRail implements script.Host. Persists the flag and re-runs the
// full window-size layout so the split pane immediately absorbs (or
// yields) the rail's width.
func (s *scriptHost) ToggleRail() {
	s.deferModelMutation(func(m *home) {
		m.railHidden = !m.railHidden
		m.mutateUIPrefs(func(p *config.UIPrefs) { p.RailHidden = m.railHidden })
		// Guard like applyUIPrefs: no size yet means nothing to re-lay-out.
		if m.lastWidth > 0 {
			m.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: m.lastWidth, Height: m.lastHeight})
		}
	})
}

// ToggleTerminalPane implements script.Host. Same persist + re-layout
// shape as ToggleRail.
func (s *scriptHost) ToggleTerminalPane() {
	s.deferModelMutation(func(m *home) {
		hidden := !m.splitPane.IsTerminalHidden()
		m.splitPane.SetTerminalHidden(hidden)
		m.mutateUIPrefs(func(p *config.UIPrefs) { p.TerminalHidden = hidden })
		// Guard like applyUIPrefs: no size yet means nothing to re-lay-out.
		if m.lastWidth > 0 {
			m.updateHandleWindowSizeEvent(tea.WindowSizeMsg{Width: m.lastWidth, Height: m.lastHeight})
		}
	})
}

// ToggleOverview implements script.Host.
func (s *scriptHost) ToggleOverview() {
	s.deferFocusMutation(func(m *home) {
		if m.viewMode == viewOverview {
			m.viewMode = viewFocus
		} else {
			m.enterOverview()
		}
		mode := ""
		if m.viewMode == viewOverview {
			mode = "overview"
		}
		m.mutateUIPrefs(func(p *config.UIPrefs) { p.ViewMode = mode })
	})
}

// ToggleWorkView implements script.Host. Not persisted, and applied only in
// stateDefault like the other focus mutations, so a dialog that opened
// meanwhile keeps the layout under it.
func (s *scriptHost) ToggleWorkView() {
	s.deferFocusMutation(func(m *home) { m.toggleWorkView() })
}

// ToggleFeedbackView implements script.Host, as ToggleWorkView does.
func (s *scriptHost) ToggleFeedbackView() {
	s.deferFocusMutation(func(m *home) { m.toggleFeedbackView() })
}

// ResizeSplitUp implements script.Host (divider up = agent shrinks).
func (s *scriptHost) ResizeSplitUp() {
	s.deferModelMutation(func(m *home) { m.resizeSplit(-0.05) })
}

// ResizeSplitDown implements script.Host.
func (s *scriptHost) ResizeSplitDown() {
	s.deferModelMutation(func(m *home) { m.resizeSplit(+0.05) })
}

// SendTerminalKeys implements script.Host.
func (s *scriptHost) SendTerminalKeys(v core.InstanceView, text string) error {
	if s.splitPane == nil {
		return fmt.Errorf("send_terminal_keys: no terminal pane")
	}
	return s.splitPane.SendTerminalKeysToInstance(v.Title, text)
}

// pendingIntent ties a caller-provided intent to the id the script
// awaits on. Task 10 drains this into scriptDoneMsg. trace records the
// dispatch that produced this intent so handleScriptIntent can log
// the routing decision under the same ID the earlier dispatch used.
type pendingIntent struct {
	id     script.IntentID
	intent script.Intent
	trace  string
}

// drain returns and clears the pending notices, intents, and deferred
// model actions. Called from dispatchScript after the Lua call returns
// and from scriptResumeMsg handling after each Resume — any call that
// wakes a coroutine may leave fresh Intents or actions in the host
// buffer.
func (s *scriptHost) drain() ([]string, []pendingIntent, []func(*home)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.notices
	in := s.intents
	ac := s.actions
	s.notices = nil
	s.intents = nil
	s.actions = nil
	return n, in, ac
}

// initScripts wires a fresh engine onto h and loads the global
// scripts directory. Never fails startup: a missing dir or a broken
// script is logged, not propagated.
func initScripts(h *home) {
	initScriptsIn(h, scriptsDir(), h.skipScripts)
}

// initScriptsIn is the testable core of initScripts. Callers (prod
// and tests) supply the user-scripts directory explicitly, plus a
// skipUser flag that lets --no-scripts load only the embedded
// defaults. Defaults always load because they ship in the binary
// and can't be corrupted by user state.
func initScriptsIn(h *home, dir string, skipUser bool) {
	if h.scripts != nil {
		return
	}
	h.scripts = script.NewEngine(buildReservedKeys())

	// Defaults ship embedded in the binary, so they always load —
	// even when --no-scripts is set or the user has no scripts
	// directory. User scripts run afterwards and can override any
	// default via cs.unbind + cs.bind (or just cs.bind, which
	// overwrites).
	h.scripts.LoadDefaults()

	if skipUser || dir == "" {
		return
	}
	h.scripts.Load(dir)
}

// buildReservedKeys is the hard-reserve list the engine uses to
// reject cs.bind / cs.unbind calls at load time. Reservation is a
// property of the binding API, not of dispatch — dispatch only runs
// in stateDefault via dispatchScript, so binding a key like ctrl+a
// (which the textinput widget uses for LineStart in stateQuickInteract)
// is safe and not reserved here.
//
// ctrl+c is the panic-exit backstop the app handles before any state
// routing, and must never reach the script engine. ctrl+q is the
// overlay-detach key handled by the attach overlays themselves; it
// never reaches stateDefault's dispatchScript, but we reserve it to
// keep the user model simple ("the detach key can't be overridden").
func buildReservedKeys() map[string]bool {
	return map[string]bool{
		"ctrl+c": true,
		"ctrl+q": true,
	}
}

// scriptsDir resolves the global scripts directory. Per plan
// docs/specs/scripting.md, scripts are always global — we read
// directly from config.GetConfigDir rather than any per-workspace
// config path.
func scriptsDir() string {
	dir, err := config.GetConfigDir()
	if err != nil {
		log.For("app").Warn("scripts_dir_resolve_failed", "err", err)
		return ""
	}
	return filepath.Join(dir, "scripts")
}

// dispatchScript looks the raw key up in the script engine and, if
// bound, returns a tea.Cmd that runs the action in a goroutine and
// produces a scriptDoneMsg. Returns (nil, false) if no script owns
// the key — the caller then falls through to its normal unhandled
// path.
func (m *home) dispatchScript(key string) (tea.Cmd, bool) {
	if m.scripts == nil {
		return nil, false
	}

	// Peek: run a cheap lookup on the same goroutine to decide
	// whether a script owns this key. Dispatch itself holds the
	// engine mutex and actually runs the Lua code under it — we
	// defer that to the tea.Cmd so the main loop stays responsive.
	if !m.scripts.HasAction(key) {
		return nil, false
	}

	// Snapshot here, on Update; the Cmd body below must not touch m.
	host := newScriptHost(m)
	engine := m.scripts

	ctx, trace := log.WithTrace(context.Background())
	log.For("script").Debug("dispatch", "trace", trace, "key", key)

	return func() tea.Msg {
		_, err := engine.Dispatch(ctx, key, host)
		notices, intents, actions := host.drain()
		// Stamp trace on every intent so handleScriptIntent can
		// log under the same ID. Engine.Dispatch already produced
		// traced handler.begin/end records; this carries the trace
		// across the async boundary into the intent-dispatch phase.
		for i := range intents {
			intents[i].trace = trace
		}
		return scriptDoneMsg{
			err:            err,
			pendingActions: actions,
			notices:        notices,
			pendingIntents: intents,
			trace:          trace,
			key:            key,
			slot:           host.slot,
		}
	}, true
}

// handleScriptIntent routes a yielded Intent to its legacy runXYZ
// handler and batches a scriptResumeMsg so the awaiting Lua coroutine
// unblocks. Preconditions that used to live on ActionRegistry entries
// now run here — a blocked intent still resumes the coroutine (so
// scripts don't hang) but produces no side-effect Cmd. The resume
// fires as soon as the intent dispatches rather than after any
// confirmation overlay closes; scripts that need to observe user
// confirmation must arrange their own signal path. Quit routes
// through handleQuit, as the "q" key does.
//
// A lifecycle call or ctx:new_instance is a request to the model
// instead, and its coroutine resumes when the model replies
// (scriptInstanceOp, scriptCreate). slot is the workspace a
// ctx:new_instance creates in: the script's snapshot slot while it was
// still focused, nil when focus had moved (handleScriptDone).
func (m *home) handleScriptIntent(p pendingIntent, slot *workspaceSlot) tea.Cmd {
	log.For("script").Debug("intent", "trace", p.trace, "intent_id", int(p.id), "kind", fmt.Sprintf("%T", p.intent))
	var cmd tea.Cmd
	switch i := p.intent.(type) {
	case script.InstanceOpIntent:
		return m.scriptInstanceOp(p, i) // resumed by the Reply (scriptReplied)
	case script.CreateInstanceIntent:
		return m.scriptCreate(p, i, slot)
	case script.QuitIntent:
		// Falling through to the tea.Batch below resumes the awaiting
		// Lua coroutine before the program quits.
		_, cmd = m.handleQuit()
	case script.PushSelectedIntent:
		if !selectedNotBusyNotWorkspace(m) {
			break
		}
		if i.Confirm {
			_, cmd = runSubmitSelected(m)
		} else {
			_, cmd = runSubmitSelectedNoConfirm(m)
		}
	case script.KillSelectedIntent:
		if !selectedNotBusyNotWorkspace(m) {
			break
		}
		if i.Confirm {
			_, cmd = runKillSelected(m)
		} else {
			_, cmd = runKillSelectedNoConfirm(m)
		}
	case script.StashIntent:
		if !selectedNotBusyNotWorkspace(m) {
			break
		}
		_, cmd = runStashSelectedOpts(m, i.Confirm, i.Help)
	case script.ResumeIntent:
		if !selectedResumable(m) {
			break
		}
		_, cmd = runResumeOrRecover(m)
	case script.RestartWithOptionsIntent:
		if !selectedPausedNotWorkspace(m) {
			break
		}
		_, cmd = runRestartWithOptionsSelected(m)
	case script.OpenReviewIntent:
		cmd = m.enterWorkbenchReview()
	case script.NewInstanceIntent:
		// Title pre-fill is not yet wired through the overlay; for now
		// the field is accepted but ignored. Follow-up can plumb a
		// pre-filled list entry through runNewInstance.
		if i.Prompt {
			_, cmd = runPromptNewInstance(m)
		} else {
			_, cmd = runNewInstance(m)
		}
	case script.ShowHelpIntent:
		_, cmd = runShowHelp(m)
	case script.WorkspacePickerIntent:
		_, cmd = runOpenWorkspacePicker(m)
	case script.SettingsIntent:
		_, cmd = runOpenSettings(m)
	case script.AnswerFlowCardIntent:
		_, cmd = runAnswerFlowCard(m)
	case script.InlineAttachIntent:
		if !selectedReadyForInput(m) {
			break
		}
		if i.Pane == script.AttachPaneTerminal {
			_, cmd = runInlineAttachTerminal(m)
		} else {
			_, cmd = runInlineAttachAgent(m)
		}
	case script.FullscreenAttachIntent:
		if !selectedReadyForInputNotWorkspace(m) {
			break
		}
		if i.Pane == script.AttachPaneTerminal {
			_, cmd = runFullScreenAttachTerminal(m)
		} else {
			_, cmd = runFullScreenAttachAgent(m)
		}
	case script.QuickInputIntent:
		if !selectedReadyForQuickInput(m) {
			break
		}
		if i.Pane == script.AttachPaneTerminal {
			_, cmd = runQuickInputTerminal(m)
		} else {
			_, cmd = runQuickInputAgent(m)
		}
	case script.ToggleFileExplorerIntent:
		_, cmd = runToggleFileExplorer(m)
	case script.MergeSessionsIntent:
		_, cmd = runMergeSelected(m)
	case script.NewFromIssueIntent:
		_, cmd = runNewFromIssue(m)
	}
	resumeCmd := func() tea.Msg { return scriptResumeMsg{id: p.id, trace: p.trace} }
	if cmd == nil {
		return resumeCmd
	}
	return tea.Batch(cmd, resumeCmd)
}

// handleScriptResume wakes the suspended handler coroutine keyed by
// msg.id. A fresh scriptHost (with a fresh snapshot) is allocated per
// resume so any intents the resumed coroutine enqueues on its way to
// the next yield are drained into a follow-up scriptDoneMsg. The
// engine resumes with msg.value, which it turns into the Lua value
// itself (callers don't pass Lua values across the app boundary).
// Errors flow through handleError on the next tick.
func (m *home) handleScriptResume(msg scriptResumeMsg) tea.Cmd {
	if m.scripts == nil {
		return nil
	}
	host := newScriptHost(m)
	engine := m.scripts
	// Re-seed ctx with the same trace the originating dispatch used.
	// log.WithTrace reuses an existing ID when the ctx already carries
	// one, but here we're starting from Background, so seed directly
	// via WithValue-equivalent (WithTrace on an empty ctx + overwrite
	// would mint a fresh ID). The engine only reads TraceID(ctx), so
	// an empty-trace resume logs under an empty ID — acceptable and
	// unusual in practice.
	ctx := context.Background()
	if msg.trace != "" {
		ctx = log.WithValueForTrace(ctx, msg.trace)
	}
	return func() tea.Msg {
		err := engine.ResumeWithHost(ctx, msg.id, host, msg.value)
		notices, intents, actions := host.drain()
		for i := range intents {
			intents[i].trace = msg.trace
		}
		return scriptDoneMsg{
			err:            err,
			pendingActions: actions,
			notices:        notices,
			pendingIntents: intents,
			trace:          msg.trace,
			slot:           host.slot,
		}
	}
}

// handleScriptDone processes a scriptDoneMsg: runs the script's
// deferred actions, routes a failure through handleError, surfaces
// script notices via errBox so users see them inline, and dispatches the
// intents the script yielded on, a ctx:new_instance's among them, which
// creates in the slot the script's snapshot was taken on, provided that
// slot was still focused when the result arrived (or is refused, if the
// user switched workspace mid-dispatch). instanceChanged fires
// unconditionally on dispatch so sync primitives (CursorUp/Down/
// ToggleDiff) that used to trigger a refresh in the legacy runXYZ now
// still do.
func (m *home) handleScriptDone(msg scriptDoneMsg) tea.Cmd {
	// A ctx:new_instance defaults to the snapshot slot's repo path. If the
	// user switched workspace while the script ran, creating it in the
	// slot focused now would file one workspace's session under another,
	// so it is refused (like handleIssuePicked's repo guard). Decide
	// before the deferred actions run: one of them may be the script's own
	// workspace switch, after which the instance still belongs to — and is
	// created in — the slot it was built for.
	var owner *workspaceSlot
	if msg.slot != nil && msg.slot == m.workspaceSlot {
		owner = msg.slot
	}
	// Apply deferred model mutations from the script "sync" primitives
	// (cursor/scroll/diff/workspace navigation) first, on the main
	// goroutine. They were recorded — not executed — during dispatch to
	// avoid racing Update/View; see scriptHost.deferModelMutation. They
	// act on whichever slot is focused now.
	for _, act := range msg.pendingActions {
		act(m)
	}
	var cmds []tea.Cmd
	// Notices surface through the error bar so they auto-clear on
	// the same 3s schedule as real errors. ErrBox has no info-style
	// channel yet; adding one is deferred to a follow-up change.
	// Throttled split-ratio persistence: resizeSplit (run just above as a
	// deferred action) only records pending ratios in-memory — a deferred
	// action can't return a tea.Cmd, so the flush tick is armed here where
	// Cmds flow. maybeArmRatioSave no-ops when nothing is pending or a
	// tick is already in flight.
	if c := m.maybeArmRatioSave(); c != nil {
		cmds = append(cmds, c)
	}
	for _, n := range msg.notices {
		cmds = append(cmds, m.handleError(errors.New(n)))
	}
	if msg.err != nil {
		// Route the error to BOTH the TUI error bar and the log
		// file. Historically script errors only reached the error
		// bar (which auto-clears on a 3s schedule), so a failure
		// the user didn't happen to be watching vanished without
		// trace. The KV form lets a post-mortem grep by trace ID
		// to rebuild the full dispatch chain.
		log.For("script").Error("error", "trace", msg.trace, "key", msg.key, "err", msg.err)
		cmds = append(cmds, m.handleError(msg.err))
	}
	cmds = append(cmds, m.instanceChanged())
	// Dispatch any yielded intents. handleScriptIntent mutates state
	// synchronously (opens overlays, flips m.state, sends a request to
	// the model, etc.) and returns a Cmd that batches the intent's
	// side-effect Cmd with a resume message for the awaiting coroutine,
	// or nil for a request, whose Reply resumes it.
	for _, p := range msg.pendingIntents {
		if c := m.handleScriptIntent(p, owner); c != nil {
			cmds = append(cmds, c)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// scriptInstanceOp runs a Lua lifecycle call (inst:kill(), :pause(),
// :resume(), :send_prompt()) as a request to the model. Its coroutine
// resumes when the Reply lands (scriptReplied), or at once with the error
// when the TUI refuses the call itself. Three rules carry the methods'
// behaviour from when they called the instance directly, and the keys':
//   - pause refuses a Paused session, as Instance.Pause did and the
//     model's precondition does.
//   - resume on a Recoverable session recovers it, as r does
//     (runResumeOrRecover); the model's Resume refuses one.
//   - send_prompt holds input to the session until its Reply, as the
//     TUI's own sends do (sendPrompt), and is refused while another send
//     to it is in flight. It goes through the loom mod (Send, as the
//     person's own words) where the launch has one, and is pasted where
//     it has none.
func (m *home) scriptInstanceOp(p pendingIntent, i script.InstanceOpIntent) tea.Cmd {
	ps := &pendingScript{intent: p.id, trace: p.trace, op: i.Op}
	v, _ := m.viewByID(i.ID)
	switch i.Op {
	case "kill":
		ps.killed = v
		m.core.Kill(i.ID, m.newReq(pendingReq{script: ps}))
	case "pause":
		if v != nil && v.Paused() {
			return m.resumeScript(p, script.ResumeValue{Err: "pause: instance is already paused"})
		}
		m.core.Pause(i.ID, m.newReq(pendingReq{script: ps}))
	case "resume":
		if v != nil && v.Status == session.Recoverable {
			m.core.Recover(i.ID, m.newReq(pendingReq{script: ps}))
		} else {
			m.core.Resume(i.ID, m.newReq(pendingReq{script: ps}))
		}
	case "send_prompt":
		if m.sending[i.ID] {
			return m.resumeScript(p, script.ResumeValue{Err: fmt.Sprintf("send_prompt: still sending the last prompt to %s", i.Title)})
		}
		m.holdInput(i.ID)
		ps.held = i.ID
		m.core.Send(i.ID, core.Message{Text: i.Text, Origin: core.OriginScript}, m.newReq(pendingReq{script: ps}))
	default:
		return m.resumeScript(p, script.ResumeValue{Err: fmt.Sprintf("%s: unknown operation", i.Op)})
	}
	return nil
}

// scriptCreate runs ctx:new_instance as a Create, unstarted, in slot's
// workspace: the script's snapshot slot, or nil when focus moved while
// the script ran (handleScriptDone), which refuses it. Its coroutine
// resumes with the new instance when the Reply lands (scriptReplied).
//
// A relative path is resolved here, against the TUI's working directory:
// the model, in the daemon, would resolve it against the daemon's
// (session.NewInstance), which is wherever some client spawned it. A
// leading "~" or "~/" is the user's home, as a shell would expand it.
func (m *home) scriptCreate(p pendingIntent, i script.CreateInstanceIntent, slot *workspaceSlot) tea.Cmd {
	if slot == nil {
		log.For("script").Warn("new_instance_dropped", "trace", p.trace, "title", i.Title)
		return m.resumeScript(p, script.ResumeValue{Err: fmt.Sprintf("new_instance: workspace changed while a script ran; not creating %s here", i.Title)})
	}
	path, err := scriptPath(i.Path)
	if err != nil {
		return m.resumeScript(p, script.ResumeValue{Err: scriptError("new_instance", err)})
	}
	req := m.newReq(pendingReq{script: &pendingScript{intent: p.id, trace: p.trace, op: "new_instance"}})
	m.core.Create(slot.id, core.NewInstance{Title: i.Title, Path: path, Program: i.Program, Prompt: i.Prompt, Branch: i.Branch}, req)
	return nil
}

// scriptPath is a script's path made absolute: a leading "~" or "~/" is
// the user's home, and a relative path is the TUI's working directory's.
func scriptPath(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand ~ in %s: %w", path, err)
		}
		path = filepath.Join(home, path[1:])
	}
	return filepath.Abs(path)
}

// resumeScript resumes p's coroutine with v.
func (m *home) resumeScript(p pendingIntent, v script.ResumeValue) tea.Cmd {
	return func() tea.Msg { return scriptResumeMsg{id: p.id, trace: p.trace, value: v} }
}
