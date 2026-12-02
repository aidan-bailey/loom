package ui

import (
	"github.com/aidan-bailey/loom/keys"
	"strings"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"

	"charm.land/lipgloss/v2"
)

var (
	keyStyle, descStyle, sepStyle, actionGroupStyle, menuStyle lipgloss.Style
)

func init() { RegisterThemeHook(rebuildMenuStyles) }

func rebuildMenuStyles() {
	keyStyle = lipgloss.NewStyle().Foreground(Dim)
	descStyle = lipgloss.NewStyle().Foreground(Dim)
	sepStyle = lipgloss.NewStyle().Foreground(Rule)
	actionGroupStyle = lipgloss.NewStyle().Foreground(Workspace)
	menuStyle = lipgloss.NewStyle().Foreground(Accent)
}

var separator = " • "
var verticalSeparator = " │ "

// MenuState represents different states the menu can be in
type MenuState int

// StateDefault through StateInlineAttach enumerate the menu's display
// modes. The active state selects which subset of keybindings the
// menu-bar shows and how they are grouped visually.
const (
	StateDefault MenuState = iota
	StateEmpty
	StateNewInstance
	StatePrompt
	StateQuickInteract
	StateInlineAttach
)

// Menu is the bottom-row keybinding hint strip. It reads GlobalkeyBindings
// to render labels and tracks the most recent keypress so the UI can
// momentarily underline the matching entry for visual feedback.
type Menu struct {
	options       []keys.KeyName
	height, width int
	state         MenuState
	instance      *core.InstanceView

	// keyDown is the key which is pressed. The default is -1.
	keyDown keys.KeyName
	// groups are the [start, end) bounds of the options' groups as
	// addInstanceOptions built them (management, action, system); nil for
	// every other option list, which String draws with fixedGroups.
	groups []menuGroup
}

// menuGroup is one group of the menu's options, [start, end).
type menuGroup struct{ start, end int }

// fixedGroups are the group bounds of the option lists addInstanceOptions
// does not build.
var fixedGroups = []menuGroup{
	{0, 2}, // Instance management group (n, D)
	{2, 4}, // Action group (submit, stash/resume)
	{4, 7}, // System group (diff, help, q)
}

var defaultMenuOptions = []keys.KeyName{keys.KeyNew, keys.KeyPrompt, keys.KeyWorkspace, keys.KeyWorkspaceLeft, keys.KeyWorkspaceRight, keys.KeyHelp, keys.KeyQuit}
var newInstanceMenuOptions = []keys.KeyName{keys.KeySubmitName}
var promptMenuOptions = []keys.KeyName{keys.KeySubmitName}
var quickInteractMenuOptions = []keys.KeyName{keys.KeySubmitName}
var inlineAttachMenuOptions = []keys.KeyName{}

// NewMenu constructs a Menu in StateEmpty with no active keypress. The
// caller must SetSize before the first render.
func NewMenu() *Menu {
	return &Menu{
		options: defaultMenuOptions,
		state:   StateEmpty,
		keyDown: -1,
	}
}

// Keydown marks name as the most recently pressed key so the next render
// underlines its menu entry. ClearKeydown resets this.
func (m *Menu) Keydown(name keys.KeyName) {
	// The reverse lookup always resolves the canonical names; when the
	// menu is showing the Recoverable display aliases, highlight those
	// instead so the pressed key lights the row the user actually sees.
	for _, opt := range m.options {
		if (opt == keys.KeyRecover && name == keys.KeyResume) ||
			(opt == keys.KeyDiscard && name == keys.KeyKill) {
			name = opt
			break
		}
	}
	m.keyDown = name
}

// ClearKeydown removes any active key-press highlight.
func (m *Menu) ClearKeydown() {
	m.keyDown = -1
}

// SetState updates the menu state and options accordingly
func (m *Menu) SetState(state MenuState) {
	m.state = state
	m.updateOptions()
}

// State returns the menu's current state.
func (m *Menu) State() MenuState { return m.state }

// Instance returns the instance the menu was last pointed at (nil for none).
func (m *Menu) Instance() *core.InstanceView { return m.instance }

// SetInstance updates the current instance and refreshes menu options. It
// keeps the copy it is given, so a change to the instance reaches the menu
// only through another SetInstance.
func (m *Menu) SetInstance(instance *core.InstanceView) {
	m.instance = instance
	// Only change the state if we're not in a special state (NewInstance or Prompt)
	if m.state != StateNewInstance && m.state != StatePrompt && m.state != StateQuickInteract && m.state != StateInlineAttach {
		if m.instance != nil {
			m.state = StateDefault
		} else {
			m.state = StateEmpty
		}
	}
	m.updateOptions()
}

// updateOptions updates the menu options based on current state and instance
func (m *Menu) updateOptions() {
	m.groups = nil
	switch m.state {
	case StateEmpty:
		m.options = defaultMenuOptions
	case StateDefault:
		if m.instance != nil {
			// When there is an instance, show that instance's options
			m.addInstanceOptions()
		} else {
			// When there is no instance, show the empty state
			m.options = defaultMenuOptions
		}
	case StateNewInstance:
		m.options = newInstanceMenuOptions
	case StatePrompt:
		m.options = promptMenuOptions
	case StateQuickInteract:
		m.options = quickInteractMenuOptions
	case StateInlineAttach:
		m.options = inlineAttachMenuOptions
	}
}

func (m *Menu) addInstanceOptions() {
	// Loading instances only get minimal options
	if m.instance != nil && m.instance.Status == session.Loading {
		m.options = []keys.KeyName{keys.KeyNew, keys.KeyHelp, keys.KeyQuit}
		return
	}

	// Recoverable orphans have exactly two meaningful actions: adopt it
	// (r) or discard the worktree keeping the branch (D). Stash/push/kill
	// labels would mislead here — there is no attached agent or PTY yet.
	if m.instance != nil && m.instance.Status == session.Recoverable {
		m.options = []keys.KeyName{
			keys.KeyNew,
			keys.KeyRecover, keys.KeyDiscard,
			keys.KeyDiff, keys.KeyHelp, keys.KeyQuit,
		}
		return
	}

	// Instance management group
	options := []keys.KeyName{keys.KeyNew}
	if !m.instance.IsWorkspaceTerminal {
		options = append(options, keys.KeyKill)
	}

	// Action group — direct pane targeting keys
	actionGroup := []keys.KeyName{}
	if !m.instance.IsWorkspaceTerminal {
		actionGroup = append(actionGroup, keys.KeySubmit)
		if m.instance.Status == session.Paused {
			actionGroup = append(actionGroup, keys.KeyResume)
		} else {
			actionGroup = append(actionGroup, keys.KeyStash)
		}
	} else if m.instance.Status == session.Paused {
		// Its relaunch failed or its breaker tripped: r brings it back.
		actionGroup = append(actionGroup, keys.KeyResume)
	}
	if !m.instance.IsWorkspaceTerminal && m.instance.HasFlowCard() {
		// A flow waits on the owner's answer: A opens its card.
		actionGroup = append(actionGroup, keys.KeyAnswerFlow)
	}

	// System group
	systemGroup := []keys.KeyName{keys.KeyDiff, keys.KeyHelp, keys.KeyQuit}

	// Combine all groups
	m.groups = []menuGroup{
		{0, len(options)},
		{len(options), len(options) + len(actionGroup)},
		{len(options) + len(actionGroup), len(options) + len(actionGroup) + len(systemGroup)},
	}
	options = append(options, actionGroup...)
	options = append(options, systemGroup...)

	m.options = options
}

// SetSize sets the width of the window. The menu will be centered horizontally within this width.
func (m *Menu) SetSize(width, height int) {
	m.width = width
	m.height = height
}

func (m *Menu) String() string {
	var s strings.Builder

	groups := m.groups
	if groups == nil {
		groups = fixedGroups
	}

	for i, k := range m.options {
		binding := keys.GlobalkeyBindings[k]

		var (
			localActionStyle = actionGroupStyle
			localKeyStyle    = keyStyle
			localDescStyle   = descStyle
		)
		if m.keyDown == k {
			localActionStyle = localActionStyle.Underline(true)
			localKeyStyle = localKeyStyle.Underline(true)
			localDescStyle = localDescStyle.Underline(true)
		}

		var inActionGroup bool
		switch m.state {
		case StateEmpty:
			// For empty state, the action group is the first group
			inActionGroup = i <= 1
		default:
			// For other states, the action group is the second group
			inActionGroup = i >= groups[1].start && i < groups[1].end
		}

		if inActionGroup {
			s.WriteString(localActionStyle.Render(binding.Help().Key))
			s.WriteString(" ")
			s.WriteString(localActionStyle.Render(binding.Help().Desc))
		} else {
			s.WriteString(localKeyStyle.Render(binding.Help().Key))
			s.WriteString(" ")
			s.WriteString(localDescStyle.Render(binding.Help().Desc))
		}

		// Add appropriate separator
		if i != len(m.options)-1 {
			isGroupEnd := false
			for _, group := range groups {
				if i == group.end-1 {
					s.WriteString(sepStyle.Render(verticalSeparator))
					isGroupEnd = true
					break
				}
			}
			if !isGroupEnd {
				s.WriteString(sepStyle.Render(separator))
			}
		}
	}

	centeredMenuText := menuStyle.Render(s.String())
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, centeredMenuText)
}
