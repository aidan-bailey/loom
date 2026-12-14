package app

import (
	"fmt"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/keys"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/ui"
	"github.com/aidan-bailey/loom/ui/overlay"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type helpText interface {
	// toContent returns the help UI content.
	toContent() string
	// mask returns the bit mask for this help text. These are used to track which help screens
	// have been seen in the config and app state.
	mask() uint32
}

type helpTypeGeneral struct{}

type helpTypeInstanceStart struct {
	instance *core.InstanceView
}

type helpTypeInstanceAttach struct{}

type helpTypeInstanceStash struct{}

func helpStart(instance *core.InstanceView) helpText {
	return helpTypeInstanceStart{instance: instance}
}

// helpEntry describes one line in a help panel. The rendered label is the
// concatenation of each binding's Help().Key (joined with ", "), or rawKey
// when the action has no binding (e.g. "ctrl+q" detach). desc must be
// supplied — the help overlay is the canonical long-form description.
type helpEntry struct {
	bindings []keys.KeyName
	rawKey   string
	desc     string
}

func (e helpEntry) label() string {
	if e.rawKey != "" {
		return e.rawKey
	}
	parts := make([]string, 0, len(e.bindings))
	for _, k := range e.bindings {
		parts = append(parts, keys.GlobalkeyBindings[k].Help().Key)
	}
	return strings.Join(parts, ", ")
}

func (e helpEntry) description() string {
	return e.desc
}

// renderHelpSection returns a block of "<label><pad>- <desc>" lines with
// labels right-padded so the dash lands at column dashCol (0-indexed) for
// every entry.
func renderHelpSection(entries []helpEntry, dashCol int) string {
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteByte('\n')
		}
		label := e.label()
		pad := ""
		if w := lipgloss.Width(label); w < dashCol {
			pad = strings.Repeat(" ", dashCol-w)
		}
		b.WriteString(keyStyle.Render(label))
		b.WriteString(descStyle.Render(pad + "- " + e.description()))
	}
	return b.String()
}

var (
	generalManagingEntries = []helpEntry{
		{bindings: []keys.KeyName{keys.KeyNew}, desc: "Create a new session"},
		{bindings: []keys.KeyName{keys.KeyPrompt}, desc: "Create a new session with a prompt"},
		{bindings: []keys.KeyName{keys.KeyKill}, desc: "Kill (delete) the selected session"},
		{bindings: []keys.KeyName{keys.KeyUp, keys.KeyDown}, desc: "Navigate between sessions"},
		{bindings: []keys.KeyName{keys.KeyFullScreenAttachAgent}, desc: "Full-screen attach to agent pane"},
		{bindings: []keys.KeyName{keys.KeyFullScreenAttachTerminal}, desc: "Full-screen attach to terminal pane"},
		{bindings: []keys.KeyName{keys.KeyQuickInputAgent}, desc: "Quick input: type and send to agent"},
		{bindings: []keys.KeyName{keys.KeyQuickInputTerminal}, desc: "Quick input: type and send to terminal"},
		{bindings: []keys.KeyName{keys.KeyDirectAttachAgent}, desc: "Inline attach to agent pane"},
		{bindings: []keys.KeyName{keys.KeyDirectAttachTerminal}, desc: "Inline attach to terminal pane"},
		{rawKey: "ctrl+q", desc: "Detach from session"},
	}

	generalHandoffEntries = []helpEntry{
		{bindings: []keys.KeyName{keys.KeySubmit}, desc: "Push the branch's commits to origin"},
		{bindings: []keys.KeyName{keys.KeyStash}, desc: "Pause: stop the session's agent, keeping its worktree"},
		{bindings: []keys.KeyName{keys.KeyResume}, desc: "Resume a paused session"},
		{bindings: []keys.KeyName{keys.KeyRestartWithOptions}, desc: "Resume a paused session with different launch options"},
		{bindings: []keys.KeyName{keys.KeyRecover}, desc: "Recover an orphaned session (⟲ rows found on disk)"},
		{bindings: []keys.KeyName{keys.KeyDiscard}, desc: "Discard an orphaned session's worktree (branch is kept)"},
	}

	generalOtherEntries = []helpEntry{
		{bindings: []keys.KeyName{keys.KeyWorkspace}, desc: "Switch workspace"},
		{bindings: []keys.KeyName{keys.KeySettings}, desc: "Open settings"},
		{bindings: []keys.KeyName{keys.KeyDiff}, desc: "Toggle diff overlay"},
		{bindings: []keys.KeyName{keys.KeyQuit}, desc: "Quit the application"},
	}

	instanceStartManagingEntries = []helpEntry{
		{bindings: []keys.KeyName{keys.KeyFullScreenAttachAgent}, desc: "Full-screen attach to agent pane"},
		{bindings: []keys.KeyName{keys.KeyFullScreenAttachTerminal}, desc: "Full-screen attach to terminal pane"},
		{bindings: []keys.KeyName{keys.KeyDirectAttachAgent}, desc: "Inline attach to agent pane"},
		{bindings: []keys.KeyName{keys.KeyDirectAttachTerminal}, desc: "Inline attach to terminal pane"},
		{bindings: []keys.KeyName{keys.KeyDiff}, desc: "Toggle diff overlay"},
		{bindings: []keys.KeyName{keys.KeyKill}, desc: "Kill (delete) the selected session"},
	}

	instanceStartHandoffEntries = []helpEntry{
		{bindings: []keys.KeyName{keys.KeyStash}, desc: "Pause this instance"},
		{bindings: []keys.KeyName{keys.KeySubmit}, desc: "Push the branch's commits to origin"},
	}

	stashCommandEntries = []helpEntry{
		{bindings: []keys.KeyName{keys.KeyStash}, desc: "Pause: stop the session's agent, keeping its worktree"},
		{bindings: []keys.KeyName{keys.KeyResume}, desc: "Resume a paused session"},
	}
)

func (h helpTypeGeneral) toContent() string {
	sections := []string{
		titleStyle.Render("Loom"),
		"",
		"A terminal UI that manages multiple Claude Code (and other local agents) in separate workspaces.",
		"",
		headerStyle.Render("Managing:"),
		renderHelpSection(generalManagingEntries, 10),
		"",
		headerStyle.Render("Handoff:"),
		renderHelpSection(generalHandoffEntries, 10),
		"",
		headerStyle.Render("Other:"),
		renderHelpSection(generalOtherEntries, 10),
	}
	if scriptEntries := scriptHelpEntries(currentHomeForHelp); len(scriptEntries) > 0 {
		sections = append(sections,
			"",
			headerStyle.Render("Scripts:"),
			renderHelpSection(scriptEntries, 10),
		)
	}
	return lipgloss.JoinVertical(lipgloss.Left, sections...)
}

// currentHomeForHelp holds the home pointer referenced by
// toContent. help.helpTypeGeneral.toContent() has no parameter for
// the model, so we stash a pointer here right before rendering — see
// showHelpScreen. A package-level variable is acceptable because the
// TUI runs as a single goroutine (Bubble Tea's model update loop).
var currentHomeForHelp *home

// scriptHelpEntries reads the registered actions from h.scripts and
// returns them as helpEntry values for renderHelpSection. Returns
// nil when the engine isn't initialized or has no registrations —
// toContent omits the Scripts section in that case.
func scriptHelpEntries(m *home) []helpEntry {
	if m == nil || m.scripts == nil {
		return nil
	}
	regs := m.scripts.Registrations()
	if len(regs) == 0 {
		return nil
	}
	out := make([]helpEntry, 0, len(regs))
	for _, r := range regs {
		out = append(out, helpEntry{rawKey: r.Key, desc: r.Help})
	}
	return out
}

func (h helpTypeInstanceStart) toContent() string {
	var branch, program string
	if h.instance != nil {
		branch, program = h.instance.Branch, h.instance.Program
	}
	return lipgloss.JoinVertical(lipgloss.Left,
		titleStyle.Render("Instance Created"),
		"",
		descStyle.Render("New session created:"),
		descStyle.Render(fmt.Sprintf("• Git branch: %s (isolated worktree)",
			lipgloss.NewStyle().Bold(true).Render(branch))),
		descStyle.Render(fmt.Sprintf("• %s running in background tmux session",
			lipgloss.NewStyle().Bold(true).Render(program))),
		"",
		headerStyle.Render("Managing:"),
		renderHelpSection(instanceStartManagingEntries, 7),
		"",
		headerStyle.Render("Handoff:"),
		renderHelpSection(instanceStartHandoffEntries, 6),
	)
}

func (h helpTypeInstanceAttach) toContent() string {
	return lipgloss.JoinVertical(lipgloss.Left,
		titleStyle.Render("Full-Screen Attach"),
		"",
		descStyle.Render("You are entering full-screen mode. Press ")+keyStyle.Render("ctrl+q")+descStyle.Render(" to detach."),
	)
}

func (h helpTypeInstanceStash) toContent() string {
	return lipgloss.JoinVertical(lipgloss.Left,
		titleStyle.Render("Pause Instance"),
		"",
		"The agent stops. Its worktree stays as it is, uncommitted and ignored files included.",
		"",
		"Feel free to make changes in the worktree and commit them. When resuming, the agent is relaunched there and continues from where it left off.",
		"",
		headerStyle.Render("Commands:"),
		renderHelpSection(stashCommandEntries, 2),
	)
}
func (h helpTypeGeneral) mask() uint32 {
	return 1
}

func (h helpTypeInstanceStart) mask() uint32 {
	return 1 << 1
}
func (h helpTypeInstanceAttach) mask() uint32 {
	return 1 << 2
}
func (h helpTypeInstanceStash) mask() uint32 {
	return 1 << 3
}

var (
	titleStyle, headerStyle, keyStyle, descStyle lipgloss.Style
)

func init() { ui.RegisterThemeHook(rebuildHelpStyles) }

func rebuildHelpStyles() {
	titleStyle = lipgloss.NewStyle().Bold(true).Underline(true).Foreground(ui.Accent)
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(ui.Accent)
	keyStyle = lipgloss.NewStyle().Bold(true).Foreground(ui.Highlight)
	descStyle = lipgloss.NewStyle().Foreground(ui.Text)
}

// showHelpScreen displays the help screen overlay if it hasn't been shown before.
// The onDismiss callback, if non-nil, is invoked when the overlay is closed (or
// immediately when the overlay is skipped because the user has already seen it).
// It may mutate model state (e.g. to open a follow-up modal) and return a tea.Cmd
// to be dispatched once the help state has been cleared.
func (m *home) showHelpScreen(helpType helpText, onDismiss func() tea.Cmd) (tea.Model, tea.Cmd) {
	// The general help panel wants to render the live list of
	// registered scripts, so hand the current model off for the
	// duration of toContent. See currentHomeForHelp docs above.
	currentHomeForHelp = m
	defer func() { currentHomeForHelp = nil }()

	// Get the flag for this help type
	var alwaysShow bool
	switch helpType.(type) {
	case helpTypeGeneral:
		alwaysShow = true
	}

	flag := helpType.mask()

	// Check if this help screen has been seen before
	// Only show if we're showing the general help screen or the corresponding flag is not set
	// in the seen bitmask.
	if alwaysShow || (m.info.HelpScreensSeen&flag) == 0 {
		// Mark this help screen as seen and save state
		if err := m.core.SetHelpScreensSeen(m.id, m.info.HelpScreensSeen|flag); err != nil {
			log.For("app").Warn("help.save_screen_state_failed", "err", err)
		} else {
			m.info.HelpScreensSeen |= flag
		}

		content := helpType.toContent()

		to := overlay.NewTextOverlay(content)
		to.OnDismiss = onDismiss
		m.setOverlay(to, overlayText)
		m.state = stateHelp
		return m, nil
	}

	// Skip displaying the help screen — fire the dismiss Cmd inline.
	var cmd tea.Cmd
	if onDismiss != nil {
		cmd = onDismiss()
	}
	return m, cmd
}

// handleHelpState handles key events when in help state
func (m *home) handleHelpState(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	to := m.textOverlay()
	if to == nil {
		return m, nil
	}
	// Any key press will close the help overlay. HandleKeyPress invokes
	// OnDismiss and returns its tea.Cmd (if any) alongside the close flag.
	shouldClose, dismissCmd := to.HandleKeyPress(msg)
	if shouldClose {
		// Only reset to default if the OnDismiss callback didn't transition to
		// another state (e.g. stash's callback sets stateConfirm).
		if m.state == stateHelp {
			m.state = stateDefault
		}
		m.menu.SetState(ui.StateDefault)
		return m, tea.Batch(dismissCmd, tea.RequestWindowSize)
	}

	return m, nil
}
