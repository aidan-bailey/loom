package app

import (
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/ui"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// archiveFailing records a failing archive base in session's tracker for
// this test, as a failed archive would, and forgets it at cleanup.
func archiveFailing(t *testing.T, base, err string) {
	t.Helper()
	t.Cleanup(session.ResetArchiveHealthForTest)
	session.RecordArchiveFailureForTest(base, err)
}

func TestArchiveWarning_TheModelsHealthDecides(t *testing.T) {
	session.ResetArchiveHealthForTest()
	m := newTestHome(t)
	assert.Empty(t, m.archiveWarning(), "healthy: no warning")

	archiveFailing(t, "/run/media/u/Expansion/Loom", "the archive dir /run/media/u/Expansion/Loom does not exist (is its drive mounted?)")
	tickModel(t, m)

	w := m.archiveWarning()
	assert.True(t, strings.HasPrefix(w, "archives failing since "), w)
	assert.True(t, strings.HasSuffix(w, ": the archive dir /run/media/u/Expansion/Loom does not exist (is its drive mounted?)"), w)
	assert.Equal(t, 1, strings.Count(w, "/run/media/u/Expansion/Loom"), "the dir once, since the error names it")

	archiveFailing(t, "/b/.loom/archive", "disk full")
	tickModel(t, m)

	assert.True(t, strings.HasSuffix(m.archiveWarning(), " (+1 more)"), m.archiveWarning())
}

func TestArchiveWarning_NamesTheDirWhenTheErrorDoesNot(t *testing.T) {
	session.ResetArchiveHealthForTest()
	m := newTestHome(t)
	archiveFailing(t, "/b/.loom/archive", "disk full")
	tickModel(t, m)

	assert.True(t, strings.HasSuffix(m.archiveWarning(), ": /b/.loom/archive: disk full"), m.archiveWarning())
}

func TestStripWarning_ShowsBothWarnings(t *testing.T) {
	session.ResetArchiveHealthForTest()
	noCredentialOverride(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-daemon")
	m := newTestHome(t)
	withAccounts(t, m, "max-2")
	archiveFailing(t, "/gone", "the archive dir /gone does not exist (is its drive mounted?)")
	tickModel(t, m)
	m.accountStrip.SetWidth(300)

	m.refreshAccountViews()

	out := ansi.Strip(m.accountStrip.String())
	assert.Contains(t, out, "$ANTHROPIC_API_KEY set: all accounts use it · archives failing since ")
}

// TestStripWarning_ACredentialOverrideAloneStillNeedsAnExtraAccount: with
// default alone there is no account choice for the override to void, so it
// still shows no strip; only the archive warning shows one.
func TestStripWarning_ACredentialOverrideAloneStillNeedsAnExtraAccount(t *testing.T) {
	session.ResetArchiveHealthForTest()
	noCredentialOverride(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-daemon")
	m := newTestHome(t)
	withAccounts(t, m)

	m.refreshAccountViews()

	assert.Equal(t, 0, m.accountStrip.Height())
}

func TestTopChromeHeight_CountsTheStripForAWarning(t *testing.T) {
	session.ResetArchiveHealthForTest()
	noCredentialOverride(t)
	m := newTestHome(t)
	m.accountStrip = ui.NewAccountStrip()
	withAccounts(t, m)
	m.refreshAccountViews()
	base := m.topChromeHeight()
	require.Equal(t, m.tabBar.Height(), base, "no extra account and no warning: no strip row")

	archiveFailing(t, "/gone", "the archive dir /gone does not exist (is its drive mounted?)")
	tickModel(t, m)

	assert.Equal(t, base+1, m.topChromeHeight(), "the warning's ModelChanged shows the strip")

	session.ResetArchiveHealthForTest()
	tickModel(t, m)

	assert.Equal(t, base, m.topChromeHeight(), "and its clearing hides it")
}
