package keys

import (
	"charm.land/bubbles/v2/key"
)

// KeyName is the enum identifier used by the help panel and menu-bar
// highlighter to refer to a built-in binding. It is NOT the dispatch
// authority — that lives in script/defaults.lua, which can rebind any
// key at will. KeyName values are stable across releases; binding
// values in GlobalkeyBindings may change.
type KeyName int

// KeyUp through KeyDirectAttachTerminal enumerate the built-in keybindings
// surfaced in GlobalkeyBindings. They drive the help panel and menu-bar
// highlighter; dispatch itself is owned by script/defaults.lua, which may
// rebind any key. KeyDirectAttachAgent and KeyDirectAttachTerminal are
// reserved to stateDefault so they do not collide with textinput's ctrl+a
// (LineStart) binding in stateQuickInteract.
const (
	KeyUp KeyName = iota
	KeyDown
	KeyNew
	KeyKill
	KeyQuit
	KeySubmit
	KeySubmitName
	KeyStash
	KeyMerge
	KeyNewFromIssue
	KeyResume
	KeyRestartWithOptions
	KeyPrompt
	KeyHelp
	KeyWorkspace
	KeyWorkspaceLeft
	KeyWorkspaceRight
	KeyFullScreenAttachAgent
	KeyFullScreenAttachTerminal
	KeyDiff
	KeyQuickInputAgent
	KeyQuickInputTerminal
	KeyDirectAttachAgent
	KeyDirectAttachTerminal
	KeySettings
	// KeyRecover and KeyDiscard are display-only aliases of KeyResume and
	// KeyKill for Recoverable (orphan) selections: same physical keys,
	// menu/help labels that name what the keys actually do there. They are
	// excluded from the reverse lookup so dispatch and highlight still
	// resolve to the canonical names.
	KeyRecover
	KeyDiscard
	// KeyAnswerFlow opens the selected session's flow card (the `A`
	// overlay); the focus view's status line offers it only while the
	// selected session has a card.
	KeyAnswerFlow
)

// keyStringToName is the reverse lookup derived from GlobalkeyBindings. It
// exists solely to drive menu-bar highlighting when a built-in key is
// pressed; dispatch itself has moved to the Lua engine.
var keyStringToName = buildKeyStringToName()

func buildKeyStringToName() map[string]KeyName {
	out := make(map[string]KeyName)
	for name, binding := range GlobalkeyBindings {
		// Display-only aliases share physical keys with their canonical
		// names; skipping them keeps the reverse lookup deterministic
		// ("r" is always KeyResume, "D" always KeyKill).
		if name == KeyRecover || name == KeyDiscard {
			continue
		}
		for _, k := range binding.Keys() {
			out[k] = name
		}
	}
	return out
}

// KeyForString returns the KeyName bound to s via GlobalkeyBindings, or
// (0, false) when the string is not a built-in binding.
func KeyForString(s string) (KeyName, bool) {
	n, ok := keyStringToName[s]
	return n, ok
}

// GlobalkeyBindings is the global, immutable table of built-in
// bindings used by the help panel and menu-bar highlighter. It mirrors
// the defaults in script/defaults.lua — the Lua table is authoritative
// for dispatch, this map is for UI rendering only. Keep the two in sync
// when adding or changing a binding; app/keymap_parity_test.go's
// TestKeymapParity guard catches drift.
var GlobalkeyBindings = map[KeyName]key.Binding{
	KeyUp: key.NewBinding(
		key.WithKeys("up", "k"),
		key.WithHelp("↑/k", "up"),
	),
	KeyDown: key.NewBinding(
		key.WithKeys("down", "j"),
		key.WithHelp("↓/j", "down"),
	),
	KeyNew: key.NewBinding(
		key.WithKeys("n"),
		key.WithHelp("n", "new"),
	),
	KeyKill: key.NewBinding(
		key.WithKeys("D"),
		key.WithHelp("D", "kill"),
	),
	KeyHelp: key.NewBinding(
		key.WithKeys("?"),
		key.WithHelp("?", "help"),
	),
	KeyQuit: key.NewBinding(
		key.WithKeys("q"),
		key.WithHelp("q", "quit"),
	),
	KeySubmit: key.NewBinding(
		key.WithKeys("p"),
		key.WithHelp("p", "push branch"),
	),
	KeyPrompt: key.NewBinding(
		key.WithKeys("N"),
		key.WithHelp("N", "new with prompt"),
	),
	KeyStash: key.NewBinding(
		key.WithKeys("s"),
		key.WithHelp("s", "pause"),
	),
	KeyMerge: key.NewBinding(
		key.WithKeys("m"),
		key.WithHelp("m", "merge session"),
	),
	KeyNewFromIssue: key.NewBinding(
		key.WithKeys("I"),
		key.WithHelp("I", "new from issue"),
	),
	KeyResume: key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "resume"),
	),
	KeyRestartWithOptions: key.NewBinding(
		key.WithKeys("R"),
		key.WithHelp("R", "resume with options"),
	),
	KeyRecover: key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "recover"),
	),
	KeyDiscard: key.NewBinding(
		key.WithKeys("D"),
		key.WithHelp("D", "discard (branch kept)"),
	),

	KeyWorkspace: key.NewBinding(
		key.WithKeys("W"),
		key.WithHelp("W", "workspace"),
	),

	KeySettings: key.NewBinding(
		key.WithKeys("S"),
		key.WithHelp("S", "settings"),
	),

	KeyAnswerFlow: key.NewBinding(
		key.WithKeys("A"),
		key.WithHelp("A", "answer flow"),
	),

	KeyWorkspaceLeft: key.NewBinding(
		key.WithKeys("{", "l"),
		key.WithHelp("{/l", "prev ws"),
	),
	KeyWorkspaceRight: key.NewBinding(
		key.WithKeys("}", ";"),
		key.WithHelp("}/;", "next ws"),
	),

	KeyFullScreenAttachAgent: key.NewBinding(
		key.WithKeys("alt+a"),
		key.WithHelp("alt+a", "fullscreen agent"),
	),
	KeyFullScreenAttachTerminal: key.NewBinding(
		key.WithKeys("alt+t"),
		key.WithHelp("alt+t", "fullscreen terminal"),
	),

	KeyDiff: key.NewBinding(
		key.WithKeys("d"),
		key.WithHelp("d", "diff"),
	),

	KeyQuickInputAgent: key.NewBinding(
		key.WithKeys("a"),
		key.WithHelp("a", "input to agent"),
	),
	KeyQuickInputTerminal: key.NewBinding(
		key.WithKeys("t"),
		key.WithHelp("t", "input to terminal"),
	),
	KeyDirectAttachAgent: key.NewBinding(
		key.WithKeys("ctrl+a"),
		key.WithHelp("ctrl+a", "interact agent"),
	),
	KeyDirectAttachTerminal: key.NewBinding(
		key.WithKeys("ctrl+t"),
		key.WithHelp("ctrl+t", "interact terminal"),
	),

	// -- Special keybindings --

	KeySubmitName: key.NewBinding(
		key.WithKeys("enter"),
		key.WithHelp("enter", "submit name"),
	),
}
