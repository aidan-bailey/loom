package app

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/ui"
	"github.com/aidan-bailey/loom/ui/overlay"
)

// credentialOverrideWarning is what the strip and the Accounts screen say
// while a credential in the model's environment overrides every account
// (core.Core.CredentialOverride): every account session runs and bills as
// it, and the usage probes, which inherit that environment, show its usage
// under every account's name. "" otherwise. The model's environment is the
// daemon's, which some other terminal may have spawned, so the TUI's own
// environment says nothing here.
func (m *home) credentialOverrideWarning() string {
	if name := m.core.CredentialOverride(); name != "" {
		return "$" + name + " set: all accounts use it"
	}
	return ""
}

// showRunningAsAccount shows the model's warning that loom runs as an
// extra account (core.Core.RunningAsAccount), once per client: it holds
// for the model's whole life, in a daemon for every client that connects,
// so each shows it when it first sees it, not only the daemon's first.
func (m *home) showRunningAsAccount() tea.Cmd {
	text := m.core.RunningAsAccount()
	if text == "" || m.runningAsShown {
		return nil
	}
	m.runningAsShown = true
	return m.handleError(errors.New(text))
}

// accountsScreenNotice is the Accounts screen's notice: the credential
// override warning while an extra account exists, since with default
// alone there is no account choice for it to void.
func (m *home) accountsScreenNotice() string {
	if !m.core.HasExtraAccounts() {
		return ""
	}
	return m.credentialOverrideWarning()
}

// archiveWarning is what the strip says while the model's archives are
// failing (core.Core.ArchiveHealth): since when, the oldest failing base's
// error, naming its dir unless the error already does, and how many other
// bases fail too. "" while archives are healthy.
func (m *home) archiveWarning() string {
	a := m.core.ArchiveHealth()
	if a.Failing == 0 {
		return ""
	}
	w := "archives failing since " + a.Since.Local().Format("15:04") + ": "
	if !strings.Contains(a.Err, a.Dir) {
		w += a.Dir + ": "
	}
	w += a.Err
	if a.Failing > 1 {
		w += fmt.Sprintf(" (+%d more)", a.Failing-1)
	}
	return w
}

// stripWarning is the account strip's warning: the credential override's
// while an extra account exists (accountsScreenNotice) and the failing
// archives', joined. The archives' shows the strip with one account too.
func (m *home) stripWarning() string {
	var parts []string
	for _, w := range []string{m.accountsScreenNotice(), m.archiveWarning()} {
		if w != "" {
			parts = append(parts, w)
		}
	}
	return strings.Join(parts, " · ")
}

// syncStripWarning sets the strip's warning afresh (stripWarning), on a
// ModelChanged as well as on an accounts change. Returns
// tea.RequestWindowSize when that showed or hid the strip.
func (m *home) syncStripWarning() tea.Cmd {
	if m.accountStrip == nil {
		return nil
	}
	before := m.accountStrip.Height()
	m.accountStrip.SetWarning(m.stripWarning())
	if m.accountStrip.Height() != before {
		return tea.RequestWindowSize
	}
	return nil
}

// accountStatuses builds the view of every account, default first, for the
// strip, the Launch Options row and the Accounts screen.
func (m *home) accountStatuses() []ui.AccountStatus {
	names := m.core.AccountNames()
	if !names.Present {
		return nil
	}
	def := names.Default
	var out []ui.AccountStatus
	for _, name := range names.Names {
		usage, usageErr := m.core.AccountUsage(name)
		out = append(out, ui.AccountStatus{
			Name:      name,
			IsDefault: name == def,
			Usage:     usage,
			Failing:   usageErr != nil,
			LoggedOut: m.core.AccountLoggedOut(name),
		})
	}
	return out
}

// refreshAccountViews pushes the current account state into every view
// that shows it, with the strip's warning read afresh (stripWarning).
// Returns tea.RequestWindowSize when the
// strip appeared or disappeared, since that changes the content height.
//
// An open Settings overlay's Accounts rows always follow. An open Launch
// Options modal follows only while its Account row shows
// (a Claude launch that was given accounts) and the registry loaded: a
// failed load lists no accounts, and refreshing would hide the row and
// reset the choice to the default account, where keeping the stale one
// makes a named account's launch fail closed instead. When the modal's
// selected account is gone the selection moves to the first choice, and
// the modal says so (core.RemovedAccountNotice).
func (m *home) refreshAccountViews() tea.Cmd {
	statuses := m.accountStatuses()
	if so := m.settingsOverlay(); so != nil {
		so.SetAccountRows(m.accountRows(statuses))
		so.SetAccountNotice(m.accountsScreenNotice())
	}
	if lo := m.launchOptionsOverlay(); lo != nil && lo.AccountsShown() && m.core.AccountsLoaded() {
		choices := m.accountChoices(statuses)
		if sel := lo.Options().Account; sel != "" && len(choices) > 0 && !hasAccountChoice(choices, sel) {
			lo.SetAccountNotice(core.RemovedAccountNotice(sel, choices[0].Name))
		}
		lo.SetAccounts(choices)
	}
	if m.accountStrip == nil {
		return nil
	}
	before := m.accountStrip.Height()
	m.accountStrip.SetWarning(m.stripWarning())
	m.accountStrip.SetAccounts(statuses)
	if m.accountStrip.Height() != before {
		return tea.RequestWindowSize
	}
	return nil
}

// accountChoices are the Launch Options Account row's options, default
// first. Default alone hides the row unless a notice shows it.
func (m *home) accountChoices(statuses []ui.AccountStatus) []overlay.AccountChoice {
	now := time.Now()
	out := make([]overlay.AccountChoice, 0, len(statuses))
	for _, s := range statuses {
		a := m.core.RCAuthFor(s.Name)
		out = append(out, overlay.AccountChoice{
			Name:      s.Name,
			Summary:   ui.AccountUsageText(s, now),
			RCBlocked: a.Blocked(),
			RCReason:  a.Reason,
		})
	}
	return out
}

func hasAccountChoice(choices []overlay.AccountChoice, name string) bool {
	for _, c := range choices {
		if c.Name == name {
			return true
		}
	}
	return false
}

// newLaunchOptionsOverlay builds the Session Launch Options modal for opts,
// launching program, and the Cmd of re-reading the registry, which it does
// first (core.Model.ReloadAccounts). The account it pre-fills is
// core.ChooseLaunchAccount's. A Claude launch gets the Account row when an
// extra account exists, or when the account it chose replaces a removed
// one, even with default the only choice left, with a notice naming the
// switch. A registry that failed to load lists no accounts, so the row is
// hidden. Any other program records no account and gets no row.
func (m *home) newLaunchOptionsOverlay(opts overlay.LaunchOptions, program string) (*overlay.SessionLaunchOptions, tea.Cmd) {
	m.core.ReloadAccounts()
	reloaded := m.drainCore()
	claude := session.IsClaudeProgram(program)
	opts, notice := core.ChooseLaunchAccount(m.core, opts, program)
	auth := m.core.RCAuthFor(opts.Account)
	lo := overlay.NewSessionLaunchOptions(opts, auth.Blocked(), auth.Reason)
	// Otherwise the row stays hidden: a registry that failed to load lists
	// default alone, and SetAccounts would move the kept account onto it.
	if claude && (m.core.HasExtraAccounts() || notice != "") {
		lo.SetAccountNotice(notice)
		lo.SetAccounts(m.accountChoices(m.accountStatuses()))
	}
	return lo, reloaded
}

// accountOrDefault maps an instance's stored account ("" = default) to the
// name the Account row shows.
func accountOrDefault(name string) string {
	if name == "" {
		return account.DefaultName
	}
	return name
}

// topChromeHeight is the rows above the content: the daemon banner (while
// offline, link.go), the account strip (when shown) plus the workspace tab
// bar. Every content-height and mouse/cursor offset goes through it, so
// every row stays accounted for.
func (m *home) topChromeHeight() int {
	h := m.tabBar.Height() + m.bannerHeight()
	if m.accountStrip != nil {
		h += m.accountStrip.Height()
	}
	return h
}

// accountRows formats the Accounts screen's rows. A logged-out account
// says so in its usage column (ui.AccountUsageText), so the warning line
// carries only what the row can't show.
func (m *home) accountRows(statuses []ui.AccountStatus) []overlay.AccountRow {
	now := time.Now()
	rows := make([]overlay.AccountRow, 0, len(statuses))
	for _, s := range statuses {
		id := m.core.RCAuthFor(s.Name).Identity
		row := overlay.AccountRow{Name: s.Name, Email: id.Email, Plan: id.Plan, Usage: ui.AccountUsageText(s, now), IsDefault: s.IsDefault}
		if rep, ok := m.core.AccountSync(s.Name); ok && len(rep.Diverged) > 0 {
			row.Warning = "not shared: " + strings.Join(rep.Diverged, ", ")
		}
		rows = append(rows, row)
	}
	return rows
}

// accountLoginDoneMsg is returned when `claude auth login` hands the
// terminal back.
type accountLoginDoneMsg struct {
	name string
	err  error
}

// accountLoginCmd suspends the TUI and runs `claude auth login` as acct in
// the real terminal (it is a browser flow), like $EDITOR in the file
// explorer. A registered account whose config dir is gone is refused, as
// `loom account login` refuses it: claude would recreate the dir bare,
// without the links to the main config that removing and re-adding it
// restores.
func (m *home) accountLoginCmd(acct string) tea.Cmd {
	program := m.core.ClaudeProgram()
	if program == "" {
		program = "claude"
	}
	env, err := m.core.AccountEnv(acct)
	if err != nil {
		return m.handleError(err)
	}
	if a, ok := m.core.Account(acct); ok {
		if _, err := os.Stat(a.Dir); os.IsNotExist(err) {
			return m.handleError(fmt.Errorf("account %q's config dir %s is missing; run `loom account remove %s`, then add it again", acct, a.Dir, acct))
		} else if err != nil {
			return m.handleError(fmt.Errorf("account %q: %w", acct, err))
		}
	}
	return tea.ExecProcess(account.LoginCmd(program, env), func(err error) tea.Msg {
		return accountLoginDoneMsg{name: acct, err: err}
	})
}

// handleAccountRequest carries out one Accounts-screen action, on the
// registry as it is on disk now: each of the model's requests reloads it
// first. The model's events (the reload's, the change's) are applied
// before the request's own error or login, as they were when the reload
// and the change refreshed the views themselves, so an open Accounts
// screen is current when this returns.
func (m *home) handleAccountRequest(req overlay.AccountRequest) tea.Cmd {
	if !m.core.AccountNames().Present {
		return m.handleError(errors.New("the account registry is unavailable"))
	}
	login, err := m.carryOutAccountRequest(req)
	cmds := []tea.Cmd{m.drainCore()}
	if err != nil {
		return tea.Batch(append(cmds, m.handleError(err))...)
	}
	if login != "" {
		cmds = append(cmds, m.accountLoginCmd(login))
	}
	return tea.Batch(cmds...)
}

// carryOutAccountRequest asks the model to carry out req. It returns the
// account whose `claude auth login` runs next (an add, a login), or the
// request's error.
func (m *home) carryOutAccountRequest(req overlay.AccountRequest) (login string, err error) {
	switch req.Kind {
	case overlay.AccountRequestAdd:
		return m.core.AddAccount(req.Name)
	case overlay.AccountRequestLogin:
		m.core.ReloadAccounts()
		return req.Name, nil
	case overlay.AccountRequestSetDefault:
		return "", m.core.SetDefaultAccount(req.Name)
	case overlay.AccountRequestRemove:
		return "", m.core.RemoveAccount(req.Name, false)
	}
	return "", nil
}
