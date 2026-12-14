package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/attention"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/costs"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fleetView is a started instance in a status; a test sets what else it needs.
func fleetView(id core.InstanceID, title string, status session.Status) core.InstanceView {
	return core.InstanceView{ID: id, Title: title, Status: status, Started: true}
}

func TestGroupOf_ACardListsTheSessionUnderFlowAsksWhateverItsStatusButDeleting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  session.Status
		started bool
	}{
		{"prompting", session.Prompting, true},
		{"started ready", session.Ready, true},
		{"unstarted ready", session.Ready, false},
		{"running", session.Running, true},
		{"loading", session.Loading, false},
		{"paused", session.Paused, true},
		{"recoverable", session.Recoverable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fleetView(1, "t", tc.status)
			v.Started = tc.started
			v.Flows = []core.FlowSummary{{Card: &core.FlowCard{Run: "r", Key: "k"}}}
			group, label := groupOf(v)
			assert.Equal(t, sessionGroup("needs_you"), group)
			assert.Equal(t, "Flow asks", label)
		})
	}
}

func TestGroupOf_ADeletingRowWithACardKeepsItsStatusGroup(t *testing.T) {
	v := fleetView(1, "t", session.Deleting)
	v.Flows = []core.FlowSummary{{Card: &core.FlowCard{Run: "r", Key: "k"}}}
	group, label := groupOf(v)
	assert.Equal(t, sessionGroup("working"), group)
	assert.Equal(t, "Deleting", label)
}

func TestGroupOf_FlowsWithNoCardChangeNothing(t *testing.T) {
	for _, tc := range []struct {
		status  session.Status
		started bool
		group   sessionGroup
		label   string
	}{
		{session.Prompting, true, "needs_you", "Needs you"},
		{session.Ready, true, "your_turn", "Your turn"},
		{session.Ready, false, "paused", "Not started"},
		{session.Running, true, "working", "Working"},
		{session.Loading, false, "working", "Loading"},
		{session.Deleting, true, "working", "Deleting"},
		{session.Paused, true, "paused", "Paused"},
		{session.Recoverable, false, "paused", "Recoverable"},
	} {
		v := fleetView(1, "t", tc.status)
		v.Started = tc.started
		v.Flows = []core.FlowSummary{{}}
		group, label := groupOf(v)
		assert.Equal(t, tc.group, group, tc.status.String())
		assert.Equal(t, tc.label, label, tc.status.String())
	}
}

func TestGroupOf_ACardOnALaterFlowCounts(t *testing.T) {
	v := fleetView(1, "t", session.Running)
	v.Flows = []core.FlowSummary{{}, {Card: &core.FlowCard{Run: "r", Key: "k"}}}
	group, _ := groupOf(v)
	assert.Equal(t, sessionGroup("needs_you"), group)
}

func TestGroupOf_EachStatusLandsInItsGroup(t *testing.T) {
	cases := []struct {
		name    string
		status  session.Status
		started bool
		group   sessionGroup
		label   string
	}{
		{"prompting needs you", session.Prompting, true, "needs_you", "Needs you"},
		{"prompting needs you before it is started too", session.Prompting, false, "needs_you", "Needs you"},
		{"a started ready is your turn", session.Ready, true, "your_turn", "Your turn"},
		{"an unstarted ready is paused", session.Ready, false, "paused", "Not started"},
		{"running is working", session.Running, true, "working", "Working"},
		{"running is working before it is started too", session.Running, false, "working", "Working"},
		{"loading is working", session.Loading, false, "working", "Loading"},
		{"deleting is working", session.Deleting, true, "working", "Deleting"},
		{"paused", session.Paused, true, "paused", "Paused"},
		{"recoverable is paused", session.Recoverable, false, "paused", "Recoverable"},
		{"a status this build does not know is shown as itself", session.Status(99), true, "paused", "Status(99)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := fleetView(1, "t", tc.status)
			v.Started = tc.started
			group, label := groupOf(v)
			assert.Equal(t, tc.group, group)
			assert.Equal(t, tc.label, label)
		})
	}
}

func TestSessionOf_ProjectsEveryFactTheAppShows(t *testing.T) {
	v := core.InstanceView{
		ID:           1234567,
		Title:        "fix login",
		Branch:       "loom/fix-login",
		RepoPath:     "/home/me/src/app",
		WorktreePath: "/home/me/src/app/.loom/worktrees/fix-login",
		TmuxSession:  "loom_fix-login",
		Program:      "claude",
		Status:       session.Prompting,
		StatusSince:  time.Date(2026, 10, 21, 9, 30, 0, 0, time.UTC),
		WaitReason:   "permission",
		WaitDetail:   "rm -rf build",
		Asks: []core.AskView{{
			ID: "p1", Kind: core.AskKindPermission, AgentID: "a1", AgentType: "general-purpose",
			Opened: time.Date(2026, 10, 21, 9, 30, 1, 0, time.UTC), Tool: "Bash", Summary: "rm -rf build",
			InputJSON:   `{"command":"rm -rf build","description":"Remove the build dir"}`,
			Suggestions: []core.AskSuggestion{{Type: "setMode", Mode: "acceptEdits", Destination: "session"}},
		}},
		LastMessage:    "Should I delete the build dir?",
		HasLastMessage: true,
		Subagents:      []subagent.View{{ID: "a1f00dcafe0001", Name: "explorer", Description: "reads the tree", Idle: true}},
		Diff:           git.DiffStats{Added: 12, Removed: 3, Content: "a long diff body"},
		HasDiff:        true,
		GitHub: github.State{
			Known: true, HasPR: true, PRNumber: 42, PRState: github.PROpen, Checks: github.ChecksFailing,
		},
		Ahead:         2,
		Behind:        5,
		ParityKnown:   true,
		Head:          "0123456789abcdef0123456789abcdef01234567",
		Account:       "work",
		RemoteSession: "session_01AbC",
		Started:       true,
		Bell:          true,
		Mockup:        core.MockupView{Screen: "layout.html", Changed: time.Date(2026, 10, 21, 9, 29, 0, 0, time.UTC), Fresh: true},
		Push:          core.PushView{Auto: true, Head: "0123456789abcdef0123456789abcdef01234567", At: time.Date(2026, 10, 21, 9, 28, 0, 0, time.UTC)},
	}

	got, err := json.Marshal(sessionOf(7, v))
	require.NoError(t, err)

	// The worktree and tmux session are in it, for the kill sheet; the repo
	// path, the program and the diff body are not.
	assert.JSONEq(t, `{
		"id": 1234567, "workspace": 7, "title": "fix login", "branch": "loom/fix-login",
		"head": "0123456789abcdef0123456789abcdef01234567",
		"worktree": "/home/me/src/app/.loom/worktrees/fix-login", "tmux": "loom_fix-login",
		"group": "needs_you", "label": "Needs you", "status": "Prompting",
		"since": "2026-10-21T09:30:00Z",
		"wait": {"reason": "permission", "detail": "Bash: rm -rf build"},
		"asks": [{"id": "p1", "kind": "permission", "agent": "general-purpose", "opened": "2026-10-21T09:30:01Z",
			"answering": false, "tool": "Bash", "summary": "rm -rf build",
			"input": [{"label": "command", "text": "rm -rf build", "mono": true}, {"label": "description", "text": "Remove the build dir"}],
			"suggestions": [{"label": "Yes, and switch to accept edits for this session"}]}],
		"last_message": "Should I delete the build dir?",
		"diff": {"added": 12, "removed": 3},
		"ahead": 2, "behind": 5, "parity_known": true,
		"pr": {"number": 42, "state": "open", "checks": "failing"},
		"account": "work",
		"agents": [{"id": "a1f00dcafe0001", "name": "explorer", "description": "reads the tree", "idle": true}],
		"remote_url": "https://claude.ai/code/session_01AbC",
		"claude": true,
		"mockup": {"screen": "layout.html", "changed": "2026-10-21T09:29:00Z", "fresh": true},
		"jobs": [], "jobs_label": "", "jobs_focus": 0, "flows": [], "usage": null, "undelivered": [],
		"push": {"auto": true, "head": "0123456789abcdef0123456789abcdef01234567", "at": "2026-10-21T09:28:00Z", "error": "", "error_at": ""}
	}`, string(got))
}

func TestSessionOf_WithholdsWhatIsNotKnown(t *testing.T) {
	v := fleetView(2, "idle", session.Ready)
	v.LastMessage = "stale words"                                             // HasLastMessage is false
	v.Diff = git.DiffStats{Added: 9, Removed: 9}                              // HasDiff is false
	v.Ahead, v.Behind = 4, 4                                                  // ParityKnown is false
	v.GitHub = github.State{HasPR: true, PRNumber: 8, PRState: github.PROpen} // Known is false

	s := sessionOf(1, v)

	assert.Empty(t, s.LastMessage)
	assert.Equal(t, diffJSON{}, s.Diff)
	assert.Zero(t, s.Ahead)
	assert.Zero(t, s.Behind)
	assert.False(t, s.ParityKnown)
	assert.Nil(t, s.PR)
	assert.Empty(t, s.Since)
	assert.Empty(t, s.RemoteURL)
	assert.Empty(t, s.Worktree)
	assert.Empty(t, s.Tmux)

	// Empty lists and no PR are `[]` and `null` on the wire, never absent.
	b, err := json.Marshal(s)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"pr":null`)
	assert.Contains(t, string(b), `"agents":[]`)
	assert.Contains(t, string(b), `"since":""`)
	assert.Contains(t, string(b), `"head":""`, "an unknown tip is empty, never absent")
	assert.NotContains(t, string(b), `"worktree"`)
	assert.NotContains(t, string(b), `"tmux"`)
}

func TestSessionOf_ThePRNeedsAKnownPRInAStateWeName(t *testing.T) {
	cases := []struct {
		name  string
		state github.State
		want  bool
	}{
		{"a known PR", github.State{Known: true, HasPR: true, PRNumber: 1, PRState: github.PROpen}, true},
		{"known, with no PR", github.State{Known: true}, false},
		{"a PR in a repo that was not queried", github.State{HasPR: true, PRNumber: 1, PRState: github.PROpen}, false},
		{"a PR in no state", github.State{Known: true, HasPR: true, PRNumber: 1}, false},
		{"a PR in a state this build does not know", github.State{Known: true, HasPR: true, PRNumber: 1, PRState: github.PRState(99)}, false},
		{"checks this build does not know", github.State{Known: true, HasPR: true, PRNumber: 1, PRState: github.PROpen, Checks: github.Checks(99)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := prOf(tc.state)
			if tc.want {
				require.NotNil(t, pr)
				assert.Equal(t, 1, pr.Number)
			} else {
				assert.Nil(t, pr)
			}
		})
	}
}

func TestPRWords(t *testing.T) {
	for state, word := range map[github.PRState]prState{
		github.PRDraft:  prDraft,
		github.PROpen:   prOpen,
		github.PRMerged: prMerged,
		github.PRClosed: prClosed,
	} {
		pr := prOf(github.State{Known: true, HasPR: true, PRNumber: 7, PRState: state})
		require.NotNil(t, pr, word)
		assert.Equal(t, word, pr.State)
		assert.Equal(t, checksNone, pr.Checks)
	}
	for checks, word := range map[github.Checks]prChecks{
		github.ChecksNone:    checksNone,
		github.ChecksPending: checksPending,
		github.ChecksPassing: checksPassing,
		github.ChecksFailing: checksFailing,
	} {
		pr := prOf(github.State{Known: true, HasPR: true, PRNumber: 7, PRState: github.PROpen, Checks: checks})
		require.NotNil(t, pr, word)
		assert.Equal(t, word, pr.Checks)
		assert.Equal(t, prOpen, pr.State)
	}
}

func TestSessionOf_TheRemoteLinkStaysOnClaudesPath(t *testing.T) {
	v := fleetView(1, "t", session.Running)
	v.RemoteSession = "a/b?c#d"
	assert.Equal(t, "https://claude.ai/code/a%2Fb%3Fc%23d", sessionOf(1, v).RemoteURL)

	v.RemoteSession = ""
	assert.Empty(t, sessionOf(1, v).RemoteURL)
}

func TestDeviceOf(t *testing.T) {
	until := time.Date(2026, 10, 21, 11, 0, 0, 0, time.UTC)
	d := core.WebDevice{
		Name:     "iPhone",
		Paired:   time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC),
		LastSeen: time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC),
		Notify:   core.NotifySettings{Waiting: true, PausedUntil: until},
		Push:     core.PushOK,
	}

	got := deviceOf(d)
	assert.Equal(t, deviceJSON{
		Name:   "iPhone",
		Notify: notifyJSON{Waiting: true, Finished: false, PausedUntil: "2026-10-21T11:00:00Z"},
		Push:   "ok",
	}, got)

	// The app's record has no token, no pairing time and no last-seen time.
	b, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, `{"name": "iPhone", "notify": {"waiting": true, "finished": false, "paused_until": "2026-10-21T11:00:00Z"}, "push": "ok"}`, string(b))

	d.Notify.PausedUntil = time.Time{}
	d.Push = core.PushFailing(500)
	got = deviceOf(d)
	assert.Equal(t, "", got.Notify.PausedUntil)
	assert.Equal(t, "failing: 500", got.Push)
}

func TestNoticeOf(t *testing.T) {
	at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

	failed := noticeOf(core.Notice{Err: errors.New("push failed")}, at)
	assert.Equal(t, "push failed", failed.Text)
	assert.True(t, failed.Error)
	assert.True(t, failed.At.Equal(at))

	info := noticeOf(core.Notice{Info: "stash kept"}, at)
	assert.Equal(t, "stash kept", info.Text)
	assert.False(t, info.Error)

	b, err := json.Marshal(info)
	require.NoError(t, err)
	assert.JSONEq(t, `{"text": "stash kept", "error": false, "at": "2026-10-21T12:00:00Z"}`, string(b))

	// A time in another zone goes out in UTC, as since and paused_until do.
	local := time.Date(2026, 10, 21, 14, 0, 0, 0, time.FixedZone("CEST", 2*60*60))
	b, err = json.Marshal(noticeOf(core.Notice{Info: "x"}, local))
	require.NoError(t, err)
	assert.JSONEq(t, `{"text": "x", "error": false, "at": "2026-10-21T12:00:00Z"}`, string(b))
}

func TestWorkspaceOf(t *testing.T) {
	b, err := json.Marshal(workspaceOf(core.WorkspaceView{ID: 3, Name: "loom", Label: "loom", RepoPath: "/home/me/loom", ConfigDir: "/home/me/loom/.loom"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id": 3, "name": "loom", "label": "loom", "shown": false}`, string(b), "shown is the projection's to set (layout)")

	global := workspaceOf(core.WorkspaceView{ID: 4, Label: "global"})
	assert.Equal(t, "", global.Name)
	assert.Equal(t, "global", global.Label)
}

func TestSnapshotJSON_HasTheContractsKeys(t *testing.T) {
	b, err := json.Marshal(snapshotJSON{
		Workspaces:   []workspaceJSON{},
		Sessions:     map[core.WorkspaceID][]sessionJSON{},
		Notices:      []noticeJSON{},
		Usage:        []usageJSON{},
		QuickReplies: []string{},
	})
	require.NoError(t, err)

	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &keys))
	var got []string
	for k := range keys {
		got = append(got, k)
	}
	assert.ElementsMatch(t, []string{"build", "host", "workspaces", "sessions", "device", "badge", "notices", "usage", "usage_stale_after_s", "quick_replies", "terminal", "archive"}, got)
}

func TestTerminalStateJSON_NamesTheFlagEvenWhenOff(t *testing.T) {
	on, err := json.Marshal(terminalStateJSON{Enabled: true})
	require.NoError(t, err)
	assert.JSONEq(t, `{"enabled":true}`, string(on))
	off, err := json.Marshal(terminalStateJSON{})
	require.NoError(t, err)
	assert.JSONEq(t, `{"enabled":false}`, string(off))
}

func TestProjection_KeepsTheModelsOrderAndLeavesWorkspaceTerminalsOut(t *testing.T) {
	p := newProjection()
	p.setWorkspaces([]core.WorkspaceView{{ID: 1, Name: "a", Label: "a"}})
	terminal := fleetView(12, "terminal", session.Ready)
	terminal.IsWorkspaceTerminal = true

	ok := p.setViews(1, []core.InstanceView{
		fleetView(11, "listed first", session.Running),
		terminal,
		fleetView(10, "listed second, with the lower ID", session.Prompting),
	})

	require.True(t, ok)
	require.Len(t, p.sessions[1], 2)
	assert.Equal(t, core.InstanceID(11), p.sessions[1][0].ID)
	assert.Equal(t, core.InstanceID(10), p.sessions[1][1].ID)
	assert.Equal(t, core.WorkspaceID(1), p.sessions[1][0].Workspace)
}

func TestProjection_IgnoresViewsOfAWorkspaceItDoesNotServe(t *testing.T) {
	p := newProjection()
	p.setWorkspaces([]core.WorkspaceView{{ID: 1, Label: "a"}})

	ok := p.setViews(9, []core.InstanceView{fleetView(1, "x", session.Running)})

	assert.False(t, ok)
	assert.NotContains(t, p.sessions, core.WorkspaceID(9))
}

func TestProjection_ANewWorkspaceStartsEmptyAndAGoneOneLosesItsSessions(t *testing.T) {
	p := newProjection()
	p.setWorkspaces([]core.WorkspaceView{{ID: 1, Label: "a"}, {ID: 2, Label: "b"}})
	require.True(t, p.setViews(1, []core.InstanceView{fleetView(10, "kept", session.Running)}))
	require.True(t, p.setViews(2, []core.InstanceView{fleetView(20, "lost", session.Running)}))

	p.setWorkspaces([]core.WorkspaceView{{ID: 1, Label: "a"}, {ID: 3, Label: "c"}})

	require.Len(t, p.workspaces, 2)
	assert.Equal(t, core.WorkspaceID(3), p.workspaces[1].ID)
	require.Len(t, p.sessions[1], 1, "a workspace that stays keeps its sessions")
	assert.Equal(t, "kept", p.sessions[1][0].Title)
	assert.NotNil(t, p.sessions[3], "a new workspace has an empty list, not none")
	assert.Empty(t, p.sessions[3])
	assert.NotContains(t, p.sessions, core.WorkspaceID(2))
	assert.True(t, p.served(1))
	assert.True(t, p.served(3))
	assert.False(t, p.served(2))
	assert.False(t, p.served(9))
}

func TestProjection_TheBadgeCountsWhatNeedsYouAcrossTheWorkspaces(t *testing.T) {
	p := newProjection()
	assert.Zero(t, p.badge(), "an empty fleet needs no one")
	p.setWorkspaces([]core.WorkspaceView{{ID: 1, Label: "a"}, {ID: 2, Label: "b"}})
	terminal := fleetView(14, "terminal", session.Prompting)
	terminal.IsWorkspaceTerminal = true
	require.True(t, p.setViews(1, []core.InstanceView{
		fleetView(10, "asks", session.Prompting),
		fleetView(11, "works", session.Running),
		fleetView(12, "idle", session.Ready),
		terminal,
	}))
	require.True(t, p.setViews(2, []core.InstanceView{
		fleetView(20, "also asks", session.Prompting),
		fleetView(21, "paused", session.Paused),
	}))

	assert.Equal(t, 2, p.badge(), "the terminal is not a session of the fleet")

	require.True(t, p.setViews(1, []core.InstanceView{fleetView(10, "answered", session.Running)}))
	assert.Equal(t, 1, p.badge())
}

// shownOf is the projection's workspaces as "label:shown", in its order.
func shownOf(p *projection) []string {
	var out []string
	for _, w := range p.workspaces {
		out = append(out, fmt.Sprintf("%s:%v", w.Label, w.Shown))
	}
	return out
}

// projectionOf is a projection serving ws in that order, with the views each
// workspace holds and the open list open.
func projectionOf(t *testing.T, ws []core.WorkspaceView, views map[core.WorkspaceID][]core.InstanceView, open ...string) *projection {
	t.Helper()
	p := newProjection()
	p.setWorkspaces(ws)
	for id, list := range views {
		require.True(t, p.setViews(id, list))
	}
	p.setOpen(open)
	return p
}

func TestProjection_ShowsTheOpenTabsAndTheWorkspacesWithALiveSession(t *testing.T) {
	ws := []core.WorkspaceView{
		{ID: 1, Label: "global"},
		{ID: 2, Name: "loom", Label: "loom"},
		{ID: 3, Name: "flow", Label: "flow"},
		{ID: 4, Name: "system", Label: "system"},
		{ID: 5, Name: "idle", Label: "idle"},
	}
	views := map[core.WorkspaceID][]core.InstanceView{
		2: {fleetView(20, "paused", session.Paused)},
		3: {fleetView(30, "works", session.Running), fleetView(31, "paused", session.Paused)},
		5: {fleetView(50, "paused", session.Paused), fleetView(51, "recoverable", session.Recoverable)},
	}

	p := projectionOf(t, ws, views, "system", "loom")

	assert.Equal(t, []string{"system:true", "loom:true", "global:false", "flow:true", "idle:false"}, shownOf(p),
		"the tabs first in tab order, shown with no session or only paused ones; then the rest in serve order, shown while a session isn't paused")
}

func TestProjection_WithNoTabOpenEveryWorkspaceIsShown(t *testing.T) {
	ws := []core.WorkspaceView{{ID: 1, Label: "global"}, {ID: 2, Name: "loom", Label: "loom"}}

	p := projectionOf(t, ws, nil)
	assert.Equal(t, []string{"global:true", "loom:true"}, shownOf(p), "global mode, or a list never saved")

	assert.True(t, p.setOpen([]string{"gone"}))
	assert.Equal(t, []string{"global:true", "loom:true"}, shownOf(p), "a list that names no served workspace is no list")
}

func TestProjection_TheGlobalWorkspaceIsShownOnlyForALiveSession(t *testing.T) {
	ws := []core.WorkspaceView{{ID: 1, Label: "global"}, {ID: 2, Name: "loom", Label: "loom"}}
	p := projectionOf(t, ws, map[core.WorkspaceID][]core.InstanceView{1: {fleetView(10, "asks", session.Prompting)}}, "", "loom")
	assert.Equal(t, []string{"loom:true", "global:true"}, shownOf(p), "shown for its waiting session; a tab named \"\" is not it")

	require.True(t, p.setViews(1, []core.InstanceView{fleetView(10, "asks", session.Paused)}))
	assert.Equal(t, []string{"loom:true", "global:false"}, shownOf(p))
}

func TestProjection_AClosedWorkspaceHidesWhenItsLastLiveSessionPauses(t *testing.T) {
	ws := []core.WorkspaceView{{ID: 2, Name: "loom", Label: "loom"}, {ID: 3, Name: "flow", Label: "flow"}}
	p := projectionOf(t, ws, map[core.WorkspaceID][]core.InstanceView{3: {fleetView(30, "works", session.Running)}}, "loom")
	require.Equal(t, []string{"loom:true", "flow:true"}, shownOf(p))

	require.True(t, p.setViews(3, []core.InstanceView{fleetView(30, "works", session.Paused)}))

	assert.Equal(t, []string{"loom:true", "flow:false"}, shownOf(p))
	require.Len(t, p.sessions[3], 1, "its sessions stay in the snapshot: a link still opens them")
}

func TestProjection_ARenamedTabKeepsItsPlace(t *testing.T) {
	p := projectionOf(t, []core.WorkspaceView{{ID: 2, Name: "loom", Label: "loom"}, {ID: 3, Name: "flow", Label: "flow"}}, nil, "flow", "loom")
	require.Equal(t, []string{"flow:true", "loom:true"}, shownOf(p))

	// RenameWorkspace renames the served workspace and the open list together.
	p.setWorkspaces([]core.WorkspaceView{{ID: 2, Name: "loom", Label: "loom"}, {ID: 3, Name: "river", Label: "river"}})
	require.True(t, p.setOpen([]string{"river", "loom"}))

	assert.Equal(t, []string{"river:true", "loom:true"}, shownOf(p))
	assert.False(t, p.setOpen([]string{"river", "loom"}), "the same list again changes nothing")
}

func TestUsageOf_FollowsTheRegistryAndLeavesOutWhatHasNoLimits(t *testing.T) {
	at := time.Date(2026, 10, 23, 9, 0, 0, 0, time.FixedZone("CEST", 2*60*60))
	resets := time.Date(2026, 10, 23, 12, 40, 0, 0, time.UTC)
	v := core.AccountsView{
		Names: core.AccountNames{Present: true, Default: "default", Names: []string{"default", "work", "api", "new"}},
		Usage: map[string]account.Usage{
			"default": {Available: true, Plan: "max", FiveHour: &account.Window{Pct: 62, ResetsAt: resets}, SevenDay: &account.Window{Pct: 38}, At: at},
			"work":    {Available: true, Plan: "team", SevenDay: &account.Window{Pct: 71, ResetsAt: resets}, At: at},
			"api":     {Available: false, At: at},
			"ghost":   {Available: true, Plan: "pro", At: at},
		},
	}

	b, err := json.Marshal(usageOf(v))

	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"account": "default", "plan": "max", "five_hour": {"pct": 62, "resets_at": "2026-10-23T12:40:00Z"}, "seven_day": {"pct": 38, "resets_at": ""}, "at": "2026-10-23T07:00:00Z"},
		{"account": "work", "plan": "team", "five_hour": null, "seven_day": {"pct": 71, "resets_at": "2026-10-23T12:40:00Z"}, "at": "2026-10-23T07:00:00Z"}
	]`, string(b), "no plan limits (api), no sample yet (new) and no registered name (ghost) are left out")
	assert.NotNil(t, usageOf(core.AccountsView{}), "an empty list, never null")
}

func TestPrOf_KeepsTheURLOnlyWhenItIsHTTPS(t *testing.T) {
	base := github.State{Known: true, HasPR: true, PRNumber: 318, PRState: github.PROpen, Checks: github.ChecksPassing}
	for _, tc := range []struct{ url, want string }{
		{"https://github.com/o/r/pull/318", "https://github.com/o/r/pull/318"},
		{"http://github.com/o/r/pull/318", ""},
		{"javascript:void(0)", ""},
		{"/o/r/pull/318", ""},
		{"", ""},
	} {
		s := base
		s.PRURL = tc.url
		pr := prOf(s)
		require.NotNil(t, pr, tc.url)
		assert.Equal(t, tc.want, pr.URL, tc.url)
	}

	b, err := json.Marshal(prOf(base))
	require.NoError(t, err)
	assert.JSONEq(t, `{"number": 318, "state": "open", "checks": "passing"}`, string(b), "no URL, no key")
}

func TestProjection_SetTerminalReportsOnlyAChange(t *testing.T) {
	p := newProjection()
	assert.False(t, p.setTerminal(false), "nothing changed from the start")
	assert.True(t, p.setTerminal(true))
	assert.True(t, p.terminal)
	assert.False(t, p.setTerminal(true))
	assert.True(t, p.setTerminal(false))
	assert.False(t, p.terminal)
}

func TestResolvedQuickReplies(t *testing.T) {
	assert.Equal(t, core.DefaultQuickReplies(), resolvedQuickReplies(nil), "unset: the defaults")
	none := resolvedQuickReplies([]string{})
	assert.NotNil(t, none, "none: an empty list, never null")
	assert.Empty(t, none)
	assert.Equal(t, []string{"ship it"}, resolvedQuickReplies([]string{"ship it"}))
}

func TestSessionOf_TheMockupIsItsScreenOrNull(t *testing.T) {
	at := time.Date(2026, 11, 4, 9, 30, 0, 0, time.UTC)
	got := sessionOf(1, core.InstanceView{Mockup: core.MockupView{Screen: "layout.html", Changed: at, Fresh: true}})
	require.NotNil(t, got.Mockup)
	assert.Equal(t, mockupJSON{Screen: "layout.html", Changed: "2026-11-04T09:30:00Z", Fresh: true}, *got.Mockup)
	assert.Nil(t, sessionOf(1, core.InstanceView{}).Mockup)

	raw, err := json.Marshal(sessionOf(1, core.InstanceView{}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"mockup":null`, "the app reads null as none")
}

func TestGroupOf_Verdicts(t *testing.T) {
	for _, tc := range []struct {
		verdict string
		group   sessionGroup
		label   string
	}{
		{attention.NeedsYou, groupNeedsYou, "Asks you"},
		{attention.Done, groupYourTurn, "Done"},
		{attention.Waiting, groupWorking, "Waiting"},
		{attention.Stopped, groupYourTurn, "Your turn"},
		{"", groupYourTurn, "Your turn"},
	} {
		g, l := groupOf(core.InstanceView{Status: session.Ready, Started: true, Verdict: tc.verdict})
		assert.Equal(t, tc.group, g, tc.verdict)
		assert.Equal(t, tc.label, l, tc.verdict)
	}
}

func TestSessionOf_TheWireWordsAreUnchanged(t *testing.T) {
	pr := github.State{Known: true, HasPR: true, PRNumber: 7, PRState: github.PROpen, Checks: github.ChecksPassing}
	for _, tc := range []struct {
		status session.Status
		want   string
	}{
		{session.Prompting, "Prompting"},
		{session.Ready, "Ready"},
	} {
		v := fleetView(1, "t", tc.status)
		v.HasLastMessage = true
		v.Verdict = attention.NeedsYou
		v.GitHub = pr
		raw, err := json.Marshal(sessionOf(1, v))
		require.NoError(t, err)
		var got map[string]any
		require.NoError(t, json.Unmarshal(raw, &got))
		assert.Equal(t, "needs_you", got["group"], tc.want)
		assert.Equal(t, tc.want, got["status"])
		assert.Equal(t, "needs_you", got["verdict"], tc.want)
		prm, ok := got["pr"].(map[string]any)
		require.True(t, ok, tc.want)
		assert.Equal(t, "open", prm["state"])
		assert.Equal(t, "passing", prm["checks"])
	}
}

func TestSessionOf_AnUnknownStatusIsSentAsItsString(t *testing.T) {
	got := sessionOf(1, core.InstanceView{Status: session.Status(99)})
	assert.Equal(t, sessionStatus("Status(99)"), got.Status)
	assert.Equal(t, groupPaused, got.Group)
}

func ptr[T any](v T) *T { return &v }

func TestSessionOf_CarriesTheUsageBlock(t *testing.T) {
	at := time.Date(2026, 12, 10, 21, 15, 0, 0, time.FixedZone("EET", 2*3600))
	in := &costs.SessionUsage{
		Account: "work", USD: 12.5, USDThinking: 1.25,
		Unpriced: []string{"claude-future"},
		Tokens:   costs.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, Thinking: 5},
		ByModel: []costs.ModelUsage{
			{Model: "claude-opus", USD: ptr(12.5), USDThinking: ptr(1.25), Tokens: costs.Tokens{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, Thinking: 5}},
			{Model: "claude-future", Tokens: costs.Tokens{Input: 6, Output: 7, CacheRead: 8, CacheWrite: 9, Thinking: 10}},
		},
		Plan: &costs.Plan{FiveHour: ptr(130.5)},
		At:   at,
	}
	got := sessionOf(1, core.InstanceView{Usage: in}).Usage
	require.NotNil(t, got)
	assert.Equal(t, &sessionUsageJSON{
		Account: "work", USD: 12.5, USDThinking: 1.25,
		Unpriced: []string{"claude-future"},
		Tokens:   tokensJSON{Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, Thinking: 5},
		ByModel: []modelUsageJSON{
			{Model: "claude-opus", USD: ptr(12.5), USDThinking: ptr(1.25), Input: 1, Output: 2, CacheRead: 3, CacheWrite: 4, Thinking: 5},
			{Model: "claude-future", Input: 6, Output: 7, CacheRead: 8, CacheWrite: 9, Thinking: 10},
		},
		Plan: &planJSON{FiveHour: ptr(130.5)},
		At:   "2026-12-10T19:15:00Z",
	}, got, "field for field, the time in UTC, order kept")

	raw, err := json.Marshal(got)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	models := wire["by_model"].([]any)
	unpriced := models[1].(map[string]any)
	assert.Contains(t, unpriced, "usd")
	assert.Nil(t, unpriced["usd"], "an unpriced model's usd is null, not 0")
	assert.Contains(t, unpriced, "usd_thinking")
	assert.Nil(t, unpriced["usd_thinking"])
	assert.Equal(t, map[string]any{"five_hour": 130.5, "seven_day": nil}, wire["plan"], "a window with no sample is null")

	// The block is a copy: changing the view's afterwards changes nothing.
	*in.ByModel[0].USD = 99
	assert.Equal(t, 12.5, *got.ByModel[0].USD)
}

func TestSessionOf_NoUsageOrNoPlanIsNull(t *testing.T) {
	raw, err := json.Marshal(sessionOf(1, core.InstanceView{}))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"usage":null`, "always present, null for none")
	assert.Nil(t, sessionOf(1, core.InstanceView{}).Usage)

	got := sessionOf(1, core.InstanceView{Usage: &costs.SessionUsage{Account: "default"}}).Usage
	require.NotNil(t, got)
	assert.Nil(t, got.Plan)
	assert.NotNil(t, got.Unpriced, "unpriced is [] for none")
	assert.NotNil(t, got.ByModel)
	raw, err = json.Marshal(got)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"plan":null`)
	assert.Contains(t, string(raw), `"unpriced":[]`)
	assert.Contains(t, string(raw), `"by_model":[]`)
}

func TestSessionOf_CarriesWhenLoomLastInterruptedTheTurn(t *testing.T) {
	s := sessionOf(1, core.InstanceView{ID: 7, Interrupted: time.Date(2026, 12, 11, 9, 30, 0, 0, time.FixedZone("x", 7200))})
	assert.Equal(t, "2026-12-11T07:30:00Z", s.InterruptedAt)

	out, err := json.Marshal(sessionOf(1, core.InstanceView{ID: 7}))
	require.NoError(t, err)
	assert.NotContains(t, string(out), "interrupted_at", "no interrupt, no key")
}

func TestFleet_ASessionListsItsUndeliveredMessages(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	view := fleetView(1, "a", session.Running)
	view.Undelivered = []core.UndeliveredView{
		{ID: "a1", Text: "hi", Mode: core.SendWhenFinished, Queued: t0, Held: true},
		{ID: "a2", Text: "now what", Mode: core.SendNextStep, Queued: t0.Add(time.Minute), Failed: "loom lost track of it"},
	}

	raw, err := json.Marshal(sessionOf(1, view))
	require.NoError(t, err)
	var got struct {
		Undelivered json.RawMessage `json:"undelivered"`
	}
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.JSONEq(t, `[
		{"id":"a1","text":"hi","mode":"when_finished","queued":"2026-12-11T09:30:00Z","held":true},
		{"id":"a2","text":"now what","mode":"next_step","queued":"2026-12-11T09:31:00Z","held":false,"failed":"loom lost track of it"}
	]`, string(got.Undelivered))

	raw, err = json.Marshal(sessionOf(1, fleetView(2, "b", session.Running)))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"undelivered":[]`, "always a list, never null")
}

// TestSessionOf_CarriesThePushState: the session object says whether its
// workspace pushes on commit, what was last pushed and the latest failure,
// with "" for every time and SHA it does not know.
func TestSessionOf_CarriesThePushState(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	v := core.InstanceView{ID: 1, Push: core.PushView{Auto: true, Head: "abc", At: t0, Err: "boom", ErrAt: t1}}
	assert.Equal(t, pushJSON{Auto: true, Head: "abc", At: "2026-12-14T09:00:00Z", Error: "boom", ErrorAt: "2026-12-14T09:01:00Z"}, sessionOf(1, v).Push)
	assert.Equal(t, pushJSON{}, sessionOf(1, core.InstanceView{ID: 1}).Push)
}
