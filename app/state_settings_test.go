package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/ui"
	"github.com/aidan-bailey/loom/ui/overlay"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestHomeWithWsCtx extends newTestHome with a resolved
// wsCtx, since handleStateSettingsKey needs ConfigDir to persist.
func newTestHomeWithWsCtx(t *testing.T) *home {
	t.Helper()
	m := newTestHome(t)
	reworkspace(t, m, m.workspaceSlot, func(p *core.WorkspaceParts) { p.Ctx = &config.WorkspaceContext{ConfigDir: t.TempDir()} })
	m.program = m.appConfig().DefaultProgram
	return m
}

// settingsOverlayForTest opens a settings overlay as runOpenSettings does,
// over a config of the TUI's own built from the workspace's published
// settings (home.settingsEdit), without the accounts reload around it.
func settingsOverlayForTest(m *home) *overlay.SettingsOverlay {
	m.settingsEdit = config.FromSettings(m.settings())
	return overlay.NewSettingsOverlay(m.settingsEdit, false, "")
}

func TestHandleStateSettingsKeyRefreshesProgramShadow(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := settingsOverlayForTest(m)
	m.setOverlay(so, overlaySettings)
	m.state = stateSettings

	// Default Program starts at whatever DefaultConfig resolved (an
	// absolute path GetClaudeCommand found on PATH, not a short fixed
	// string); edit it to a distinct value and confirm m.program
	// follows. The textarea pre-fills with the current value and
	// leaves the cursor at the end, so the existing text must be
	// cleared before typing or "aider" would land appended to it.
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyEnter}) // open edit on row 0 (Default Program)
	for i := 0; i < 128; i++ {
		handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	for _, r := range "aider" {
		handleStateSettingsKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyEnter}) // submit

	assert.Equal(t, "aider", m.appConfig().DefaultProgram)
	assert.Equal(t, "aider", m.program, "m.program must be refreshed, not left stale")
}

func TestHandleStateSettingsKeyPersistsToDisk(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := settingsOverlayForTest(m)
	m.setOverlay(so, overlaySettings)
	m.state = stateSettings

	// Branch Prefix is row 1 (Default Program, Branch Prefix).
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: 'j', Text: "j"})
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyEnter}) // open edit
	for i := 0; i < 64; i++ {
		handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	for _, r := range "team/" {
		handleStateSettingsKey(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyEnter}) // submit

	reloaded := config.LoadConfigFrom(m.wsCtx().ConfigDir)
	require.NotNil(t, reloaded)
	assert.Equal(t, "team/", reloaded.BranchPrefix, "the edit must be persisted immediately, not only in memory")
}

func TestSettingsDrillsIntoClaudePreferences(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	loopOf(m).SetRCAuthForTest(session.RemoteControlAuth{State: session.RemoteControlAuthBlocked, Reason: "not logged in"})
	_, _ = runOpenSettings(m)

	so := m.settingsOverlay()
	require.NotNil(t, so)

	// Claude Preferences is row 5: Default Program, Branch Prefix, Base
	// Branch, Push on Commit, Profiles, Claude Preferences. Bump this when
	// inserting a row above it in settingsOverlay.go's settingsField enum.
	for i := 0; i < 5; i++ {
		handleStateSettingsKey(m, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyEnter}) // drill in
	handleStateSettingsKey(m, tea.KeyPressMsg{Code: tea.KeyEnter}) // toggle remote control off

	assert.False(t, m.appConfig().RemoteControlEnabled())
}

// otherTheme is a theme other than the one painted now.
func otherTheme(t *testing.T) string {
	t.Helper()
	for _, name := range ui.ThemeNames() {
		if name != ui.CurrentThemeName() {
			return name
		}
	}
	t.Fatal("one theme only")
	return ""
}

// saveFromAnotherTUI saves the focused workspace's settings as another TUI
// would, edited by edit: through the model, behind this TUI's back.
func saveFromAnotherTUI(t *testing.T, m *home, edit func(*config.Settings)) {
	t.Helper()
	settings := m.settings()
	edit(&settings)
	require.NoError(t, loopOf(m).SaveSettings(m.id, settings))
}

// TestSettingsChangedElsewhere_PaintsTheNewTheme: a theme another TUI saved
// for the focused workspace is painted when its WorkspacesChanged arrives,
// not at the next start.
func TestSettingsChangedElsewhere_PaintsTheNewTheme(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	prev := ui.CurrentThemeName()
	t.Cleanup(func() { ui.ApplyTheme(prev) })
	theme := otherTheme(t)

	saveFromAnotherTUI(t, m, func(s *config.Settings) { s.Theme = theme })
	_ = m.drainCore()

	assert.Equal(t, theme, m.settings().GetTheme(), "fixture: the slot holds the saved settings")
	assert.Equal(t, theme, ui.CurrentThemeName(), "painted at once")
}

// TestSettingsChangedElsewhere_DefaultsDraftsToTheNewProgram: a default
// program another TUI saved for the focused workspace becomes the one this
// TUI's drafts default to, as its own save makes it; an event that changes
// no setting leaves the program alone (it may be -p's).
func TestSettingsChangedElsewhere_DefaultsDraftsToTheNewProgram(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	m.program = "from -p"

	require.NoError(t, m.appState().SetUIPrefs(config.UIPrefs{RailHidden: true}))
	_ = m.drainCore()
	require.True(t, m.uiPrefs().RailHidden, "fixture: a WorkspacesChanged arrived")
	assert.Equal(t, "from -p", m.program, "no setting changed: the program stays")

	saveFromAnotherTUI(t, m, func(s *config.Settings) { s.DefaultProgram = "aider" })
	_ = m.drainCore()
	assert.Equal(t, "aider", m.program)
}

// openSettingsForTest opens the settings overlay as runOpenSettings does,
// with the Build Sweep row's value, and resets the global threshold when
// the test ends.
func openSettingsForTest(t *testing.T, m *home) *overlay.SettingsOverlay {
	t.Helper()
	t.Cleanup(func() { _ = loopOf(m).ConfigureBuildSweep(0) })
	so := settingsOverlayForTest(m)
	so.SetBuildSweep(m.core.BuildSweep().AfterHours)
	m.setOverlay(so, overlaySettings)
	m.state = stateSettings
	return so
}

// editBuildSweep types value into the Build Sweep row.
func editBuildSweep(m *home, value string) {
	press := func(msg tea.KeyPressMsg) { handleStateSettingsKey(m, msg) }
	for i := 0; i < 20; i++ {
		press(tea.KeyPressMsg{Code: tea.KeyDown}) // the list clamps at its last row, Accounts
	}
	press(tea.KeyPressMsg{Code: tea.KeyUp}) // Web Terminal
	press(tea.KeyPressMsg{Code: tea.KeyUp}) // Job Borrowing
	press(tea.KeyPressMsg{Code: tea.KeyUp}) // Build Sweep
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
	for i := 0; i < 16; i++ {
		press(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	for _, r := range value {
		press(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// TestSettingsBuildSweep_SetsTheGlobalThreshold: the row writes the global
// config.json, not the focused workspace's, and shows the new value.
func TestSettingsBuildSweep_SetsTheGlobalThreshold(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := openSettingsForTest(t, m)

	editBuildSweep(m, "12")

	assert.Equal(t, 12, m.core.BuildSweep().AfterHours)
	dir, err := config.GetConfigDir()
	require.NoError(t, err)
	cfg, err := config.ReadConfigFrom(dir)
	require.NoError(t, err)
	assert.Equal(t, 12, cfg.GetBuildSweepAfterHours(), "the global config.json")
	assert.Zero(t, m.settings().BuildSweepAfterHours, "not the workspace's settings")
	assert.Contains(t, so.Render(), "12h (all workspaces)")
}

func TestSettingsBuildSweep_ShowsARefusal(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	dir, err := config.GetConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, config.ConfigFileName)
	prev, readErr := os.ReadFile(path)
	t.Cleanup(func() {
		if readErr != nil {
			_ = os.Remove(path)
		} else {
			_ = os.WriteFile(path, prev, 0o644)
		}
	})
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))
	openSettingsForTest(t, m)

	editBuildSweep(m, "12")

	assert.Contains(t, m.errBox.String(), "configure build sweep")
	assert.Zero(t, m.core.BuildSweep().AfterHours)
}

// TestSettingsBuildSweep_AChangeElsewhereRefreshesTheRow: another client's
// change reaches an open overlay with its ModelChanged.
func TestSettingsBuildSweep_AChangeElsewhereRefreshesTheRow(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := openSettingsForTest(t, m)

	require.NoError(t, loopOf(m).ConfigureBuildSweep(24))
	_ = m.drainCore()

	assert.Contains(t, so.Render(), "24h (all workspaces)")
}

// toggleBorrow presses Enter on the Job Borrowing row.
func toggleBorrow(m *home) {
	press := func(msg tea.KeyPressMsg) { handleStateSettingsKey(m, msg) }
	for i := 0; i < 20; i++ {
		press(tea.KeyPressMsg{Code: tea.KeyDown}) // the list clamps at its last row, Accounts
	}
	press(tea.KeyPressMsg{Code: tea.KeyUp}) // Web Terminal
	press(tea.KeyPressMsg{Code: tea.KeyUp}) // Job Borrowing
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// TestSettingsBorrow_ReachesTheModel: the toggle is ConfigureBorrow, whose
// refusal (this package's models have no queue) reaches the error line.
func TestSettingsBorrow_ReachesTheModel(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	openSettingsForTest(t, m)
	toggleBorrow(m)
	assert.Contains(t, m.errBox.String(), "the work queue isn't loaded")
}

// TestSettingsBorrow_AQueueChangeRefreshesTheRow: another client's toggle
// reaches an open overlay with its QueueChanged.
func TestSettingsBorrow_AQueueChangeRefreshesTheRow(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := openSettingsForTest(t, m)
	on := true
	_ = m.applyCoreEvent(core.QueueChanged{View: core.QueueView{Settings: config.SchedulerSettings{Borrow: &on}}})
	assert.Contains(t, so.Render(), "on (all workspaces)")
}

// toggleWebTerminal presses Enter on the Web Terminal row.
func toggleWebTerminal(m *home) {
	press := func(msg tea.KeyPressMsg) { handleStateSettingsKey(m, msg) }
	for i := 0; i < 20; i++ {
		press(tea.KeyPressMsg{Code: tea.KeyDown}) // the list clamps at its last row, Accounts
	}
	press(tea.KeyPressMsg{Code: tea.KeyUp}) // Web Terminal
	press(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// webTerminalLine is the Web Terminal row of so's render.
func webTerminalLine(t *testing.T, so *overlay.SettingsOverlay) string {
	t.Helper()
	for line := range strings.SplitSeq(so.Render(), "\n") {
		if strings.Contains(line, "Web Terminal") {
			return line
		}
	}
	t.Fatal("no Web Terminal row")
	return ""
}

// webTerminalOffAfter puts the global switch back off when the test ends.
func webTerminalOffAfter(t *testing.T, m *home) {
	t.Helper()
	t.Cleanup(func() { _ = loopOf(m).SetWebTerminal(false) })
}

// TestSettingsWebTerminal_ReachesTheModel: the toggle is SetWebTerminal,
// and the row shows what the model then holds.
func TestSettingsWebTerminal_ReachesTheModel(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := openSettingsForTest(t, m)
	webTerminalOffAfter(t, m)
	quiet := m.errBox.String() // an empty error box still renders its frame

	toggleWebTerminal(m)
	assert.True(t, m.core.Web().Terminal)
	assert.Equal(t, quiet, m.errBox.String())
	assert.Contains(t, webTerminalLine(t, so), "on (all workspaces)")

	toggleWebTerminal(m)
	assert.False(t, m.core.Web().Terminal)
	assert.Contains(t, webTerminalLine(t, so), "off (all workspaces)")
}

// TestSettingsWebTerminal_ShowsARefusalAndKeepsTheRow: a failed write
// leaves the switch off, shows the model's error, and the row still says
// off.
func TestSettingsWebTerminal_ShowsARefusalAndKeepsTheRow(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := openSettingsForTest(t, m)
	webTerminalOffAfter(t, m)
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	web := filepath.Join(dir, core.WebFile)
	if err := os.Remove(web); err != nil {
		require.True(t, os.IsNotExist(err), err)
	}
	require.NoError(t, os.Mkdir(web, 0o700))
	t.Cleanup(func() { _ = os.Remove(web) })

	toggleWebTerminal(m)

	assert.False(t, m.core.Web().Terminal)
	assert.Contains(t, m.errBox.String(), "save web terminal")
	assert.Contains(t, webTerminalLine(t, so), "off (all workspaces)")
}

// TestSettingsWebTerminal_OpeningTheOverlaySeedsTheRow: the row shows the
// model's switch the moment the overlay opens.
func TestSettingsWebTerminal_OpeningTheOverlaySeedsTheRow(t *testing.T) {
	for _, on := range []bool{false, true} {
		m := newTestHomeWithWsCtx(t)
		if on {
			webTerminalOffAfter(t, m)
			require.NoError(t, loopOf(m).SetWebTerminal(true))
			_ = m.drainCore()
		}

		runOpenSettings(m)

		want := "off (all workspaces)"
		if on {
			want = "on (all workspaces)"
		}
		assert.Contains(t, webTerminalLine(t, m.settingsOverlay()), want)
	}
}

// TestSettingsWebTerminal_AChangeElsewhereRefreshesTheRow: another client's
// change reaches an open overlay with its ModelChanged.
func TestSettingsWebTerminal_AChangeElsewhereRefreshesTheRow(t *testing.T) {
	m := newTestHomeWithWsCtx(t)
	so := openSettingsForTest(t, m)
	webTerminalOffAfter(t, m)

	require.NoError(t, loopOf(m).SetWebTerminal(true))
	_ = m.drainCore()
	assert.Contains(t, webTerminalLine(t, so), "on (all workspaces)")

	require.NoError(t, loopOf(m).SetWebTerminal(false))
	_ = m.drainCore()
	assert.Contains(t, webTerminalLine(t, so), "off (all workspaces)")
}
