package ui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/aidan-bailey/loom/account"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
)

var stripNow = time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)

func probed(five, week float64) account.Usage {
	return account.Usage{
		Available: true, Plan: "max", At: stripNow.Add(-time.Minute),
		FiveHour: &account.Window{Pct: five, ResetsAt: stripNow.Add(time.Hour)},
		SevenDay: &account.Window{Pct: week, ResetsAt: stripNow.Add(72 * time.Hour)},
	}
}

func TestAccountUsageText(t *testing.T) {
	fresh := probed(12, 31)
	stale := probed(12, 31)
	stale.At = stripNow.Add(-9 * time.Minute)
	reset := probed(90, 31)
	reset.FiveHour.ResetsAt = stripNow.Add(-time.Minute)

	cases := map[string]struct {
		s    AccountStatus
		want string
	}{
		"fresh":        {AccountStatus{Usage: fresh}, "5h 12% · 7d 31%"},
		"stale":        {AccountStatus{Usage: stale}, "5h 12% · 7d 31% · 9m ago"},
		"window reset": {AccountStatus{Usage: reset}, "5h reset · 7d 31%"},
		"never probed": {AccountStatus{}, "—"},
		"no limits":    {AccountStatus{Usage: account.Usage{At: stripNow}}, "n/a"},
		"logged out":   {AccountStatus{Usage: fresh, LoggedOut: true}, "logged out"},
	}
	for name, tc := range cases {
		assert.Equal(t, tc.want, accountUsageText(tc.s, stripNow, true), name)
	}
	assert.Equal(t, "5h 12%", accountUsageText(AccountStatus{Usage: fresh}, stripNow, false), "compact drops 7d")
}

func TestAccountStrip_HiddenWithOnlyTheDefaultAccount(t *testing.T) {
	s := NewAccountStrip()
	s.SetWidth(120)
	s.SetAccounts([]AccountStatus{{Name: account.DefaultName, IsDefault: true, Usage: probed(1, 2)}})
	assert.Equal(t, 0, s.Height())
	assert.Equal(t, "", s.render(stripNow))
}

func TestAccountStrip_RendersEveryAccount(t *testing.T) {
	s := NewAccountStrip()
	s.SetWidth(120)
	s.SetAccounts([]AccountStatus{
		{Name: account.DefaultName, IsDefault: true, Usage: probed(64, 40)},
		{Name: "max-2", Usage: probed(12, 31)},
		{Name: "max-3", LoggedOut: true},
	})
	assert.Equal(t, 1, s.Height())
	out := ansi.Strip(s.render(stripNow))
	assert.Contains(t, out, "*default")
	assert.Contains(t, out, "5h 64% · 7d 40%")
	assert.Contains(t, out, "max-2")
	assert.Contains(t, out, "max-3  logged out")
}

// TestAccountStripStyles_ElevatedSeverityIsNotHighlight pins the color
// fix: Highlight reads as Attention (needs input), which is reserved for
// that one signal, so a usage number that merely crossed 80% must not
// use it.
func TestAccountStripStyles_ElevatedSeverityIsNotHighlight(t *testing.T) {
	assert.Equal(t, Text, stripWarnStyle.GetForeground(), "≥80% must use Text, not Highlight")
	assert.True(t, stripWarnStyle.GetBold())
	assert.Equal(t, ErrorColor, stripErrStyle.GetForeground(), "≥95% stays ErrorColor")
}

// TestAccountStrip_SeverityStylesRenderCorrectly pins compose()'s choice
// of style per severity bucket at render time.
func TestAccountStrip_SeverityStylesRenderCorrectly(t *testing.T) {
	s := NewAccountStrip()
	s.SetWidth(120)
	elevated := probed(85, 10) // >=80%, <95%
	critical := probed(97, 10) // >=95%
	s.SetAccounts([]AccountStatus{
		{Name: account.DefaultName, IsDefault: true, Usage: elevated},
		{Name: "max-2", Usage: critical},
	})
	out := s.render(stripNow)
	assert.Contains(t, out, stripWarnStyle.Render("5h 85% · 7d 10%"))
	assert.Contains(t, out, stripErrStyle.Render("5h 97% · 7d 10%"))
}

func TestAccountStrip_NarrowDropsTheWeekThenTruncates(t *testing.T) {
	s := NewAccountStrip()
	s.SetAccounts([]AccountStatus{
		{Name: account.DefaultName, IsDefault: true, Usage: probed(64, 40)},
		{Name: "max-2", Usage: probed(12, 31)},
	})
	s.SetWidth(40)
	out := s.render(stripNow)
	assert.NotContains(t, ansi.Strip(out), "7d")
	assert.LessOrEqual(t, lipgloss.Width(out), 40)

	s.SetWidth(12)
	out = s.render(stripNow)
	assert.LessOrEqual(t, lipgloss.Width(out), 12)
	assert.False(t, strings.Contains(out, "\n"))
}

func twoAccounts() []AccountStatus {
	return []AccountStatus{
		{Name: account.DefaultName, IsDefault: true, Usage: probed(64, 40)},
		{Name: "max-2", Usage: probed(12, 31)},
	}
}

// TestAccountStrip_AWarningLeadsTheRow: a credential in loom's environment
// voids every account's selection; the strip says so first.
func TestAccountStrip_AWarningLeadsTheRow(t *testing.T) {
	s := NewAccountStrip()
	s.SetWidth(160)
	s.SetAccounts(twoAccounts())
	s.SetWarning("$CLAUDE_CODE_OAUTH_TOKEN set: all accounts use it")

	out := ansi.Strip(s.render(stripNow))

	assert.Contains(t, out, "⚠ $CLAUDE_CODE_OAUTH_TOKEN set: all accounts use it")
	assert.Contains(t, out, "max-2")
	assert.Less(t, strings.Index(out, "⚠"), strings.Index(out, "*default"))
	assert.Equal(t, 1, s.Height(), "still one row")
}

// TestAccountStrip_NarrowCutsUsageBeforeTheWarning: the warning is the one
// thing the row must still say when space runs out.
func TestAccountStrip_NarrowCutsUsageBeforeTheWarning(t *testing.T) {
	s := NewAccountStrip()
	s.SetAccounts(twoAccounts())
	s.SetWarning("$CLAUDE_CODE_OAUTH_TOKEN set: all accounts use it")
	s.SetWidth(64)

	out := s.render(stripNow)

	assert.LessOrEqual(t, lipgloss.Width(out), 64)
	assert.Contains(t, ansi.Strip(out), "⚠ $CLAUDE_CODE_OAUTH_TOKEN set: all accounts use it")
	assert.False(t, strings.Contains(out, "\n"))
}

// TestAccountStrip_AWarningShowsTheStripWithOneAccount: a warning such as
// failing archives matters with one account too, so it shows the strip on
// its own, and its row still leads with it when space runs out.
func TestAccountStrip_AWarningShowsTheStripWithOneAccount(t *testing.T) {
	s := NewAccountStrip()
	s.SetWidth(120)
	s.SetAccounts([]AccountStatus{{Name: account.DefaultName, IsDefault: true}})
	s.SetWarning("x")
	assert.Equal(t, 1, s.Height())
	assert.True(t, strings.HasPrefix(ansi.Strip(s.render(stripNow)), " ⚠ x"))

	s.SetWarning("")
	assert.Equal(t, 0, s.Height())
	assert.Equal(t, "", s.render(stripNow))

	s.SetWidth(30)
	s.SetWarning("archives failing since 17:51: " + strings.Repeat("/run/media/u/Expansion/Loom ", 6))
	out := s.render(stripNow)
	assert.LessOrEqual(t, lipgloss.Width(out), 30)
	assert.True(t, strings.HasPrefix(ansi.Strip(out), " ⚠ archives failing"), "the warning leads: %q", ansi.Strip(out))
}

func TestAccountStripStyles_TheWarningIsAnErrorNotAttention(t *testing.T) {
	assert.Equal(t, ErrorColor, stripAlertStyle.GetForeground())
	assert.NotEqual(t, Attention, stripAlertStyle.GetForeground())
}
