package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/landq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runLandQueue runs `loom land-queue args…` on a fresh command tree
// (newLandQueueCmd), so no flag carries over from another test.
func runLandQueue(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := newLandQueueCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

// landQueueWorkspace registers a repository as name with its base branch
// configured (a bare `git init` has no origin to name it), and seeds its
// queue file with seed when it is not nil.
func landQueueWorkspace(t *testing.T, name string, seed *landq.Queue) config.Workspace {
	t.Helper()
	ws := registered(t, name, "")
	dir := config.WorkspaceConfigDir(&ws)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, config.ConfigFileName), []byte(`{"base_branch":"main"}`), 0o644))
	if seed != nil {
		require.NoError(t, landq.SaveQueue(filepath.Join(dir, landq.QueueFile), *seed))
	}
	return ws
}

// landQueueOn serves a daemon over one workspace named name with its land
// queue switched on through the command itself.
func landQueueOn(t *testing.T, name string, seed *landq.Queue) (*testDaemon, config.Workspace) {
	t.Helper()
	isolateWorkspaces(t)
	ws := landQueueWorkspace(t, name, seed)
	d := serveDaemon(t, "true")
	_, _, err := runLandQueue(t, "on", "-w", name)
	require.NoError(t, err)
	return d, ws
}

var (
	landQueueSHA  = strings.Repeat("a", 40)
	landQueueSHA2 = strings.Repeat("b", 40)
)

func TestLandQueueOnOff_SwitchTheNamedWorkspace(t *testing.T) {
	isolateWorkspaces(t)
	landQueueWorkspace(t, "ws-a", nil)
	landQueueWorkspace(t, "ws-b", nil)
	d := serveDaemon(t, "true")

	out, _, err := runLandQueue(t, "on", "-w", "ws-a")

	require.NoError(t, err)
	assert.Equal(t, "land-queue on: ws-a\n", out)
	assert.True(t, d.workspace(t, "ws-a").Settings.LandQueueEnabled(), "the named workspace")
	assert.False(t, d.workspace(t, "ws-b").Settings.LandQueueEnabled(), "another workspace")

	out, _, err = runLandQueue(t, "off", "-w", "ws-a")

	require.NoError(t, err)
	assert.Equal(t, "land-queue off: ws-a\n", out)
	assert.False(t, d.workspace(t, "ws-a").Settings.LandQueueEnabled())
}

func TestLandQueueOn_TheWorkingDirectoryPicksTheWorkspace(t *testing.T) {
	isolateWorkspaces(t)
	ws := landQueueWorkspace(t, "ws-a", nil)
	d := serveDaemon(t, "true")
	t.Chdir(ws.Path)

	out, _, err := runLandQueue(t, "on")

	require.NoError(t, err)
	assert.Equal(t, "land-queue on: ws-a\n", out)
	assert.True(t, d.workspace(t, "ws-a").Settings.LandQueueEnabled())

	_, _, err = runLandQueue(t, "on", "-w", "nope")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `workspace "nope" not found`)
}

func TestLandQueueAdd_AddsAnEntryAndPrintsItsID(t *testing.T) {
	landQueueOn(t, "ws-a", nil)
	packet := filepath.Join(t.TempDir(), "packet.json")
	body := "{\"verdict\": \"ship it\"}\n\n"
	require.NoError(t, os.WriteFile(packet, []byte(body), 0o644))

	out, _, err := runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "--key", "ADEVT-1", "--pr", "pr/7", "--packet", packet, "-w", "ws-a")

	require.NoError(t, err)
	assert.Equal(t, "queued entry 1\n", out)

	out, _, err = runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "-w", "ws-a")

	require.NoError(t, err)
	assert.Equal(t, "entry 1 already holds that commit\n", out)

	out, _, err = runLandQueue(t, "show", "1", "--json", "-w", "ws-a")
	require.NoError(t, err)
	var e landq.Entry
	require.NoError(t, json.Unmarshal([]byte(out), &e))
	assert.Equal(t, landQueueSHA, e.Commit)
	assert.Equal(t, "ADEVT-1", e.Key)
	assert.Equal(t, "pr/7", e.PullRequest)
	// The command sends the file's bytes untrimmed; the wire's JSON encoder
	// compacts a RawMessage (the whitespace, inside and after), so the daemon
	// stores the compact form of the whole file.
	var compact bytes.Buffer
	require.NoError(t, json.Compact(&compact, []byte(body)))
	assert.Equal(t, compact.Len(), e.PacketSize, "the packet file's JSON is stored whole")
}

func TestLandQueueAdd_RefusesAShortShaAMissingBranchAndAPacketFileItCannotRead(t *testing.T) {
	d, _ := landQueueOn(t, "ws-a", nil)

	_, _, err := runLandQueue(t, "add", "abc123", "--branch", "feat", "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "40 lower-case hex")

	_, _, err = runLandQueue(t, "add", landQueueSHA, "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"branch" not set`)

	_, _, err = runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "--packet", filepath.Join(t.TempDir(), "missing.json"), "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--packet")

	bad := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{not json"), 0o644))
	_, _, err = runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "--packet", bad, "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not valid JSON")

	_, _, err = runLandQueue(t, "add", landQueueSHA, "--branch", "main", "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base branch")

	out, _, err := runLandQueue(t, "list", "-w", "ws-a")
	require.NoError(t, err)
	assert.Equal(t, "The land queue is empty.\n", out, "no refusal queued anything")
	_ = d
}

func TestLandQueueAdd_IsRefusedWhileTheSwitchIsOff(t *testing.T) {
	isolateWorkspaces(t)
	landQueueWorkspace(t, "ws-a", nil)
	serveDaemon(t, "true")

	_, _, err := runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "-w", "ws-a")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "is off")
}

func TestLandQueueList_PrintsOneLineAnEntry(t *testing.T) {
	landQueueOn(t, "ws-a", nil)
	for _, args := range [][]string{
		{"add", landQueueSHA, "--branch", "feat-a", "--key", "ADEVT-1"},
		{"add", landQueueSHA2, "--branch", "feat-b"},
	} {
		_, _, err := runLandQueue(t, append(args, "-w", "ws-a")...)
		require.NoError(t, err)
	}

	out, _, err := runLandQueue(t, "list", "-w", "ws-a")

	require.NoError(t, err)
	assert.Regexp(t, `ID\s+STATE\s+ENTRY\s+COMMIT`, out)
	assert.Regexp(t, `(?m)^1\s+queued\s+ADEVT-1\s+aaaaaaaaaaaa$`, out, "the key names the entry, and the commit is cut to 12")
	assert.Regexp(t, `(?m)^2\s+queued\s+feat-b\s+bbbbbbbbbbbb$`, out, "with no key, the branch does")

	out, _, err = runLandQueue(t, "list", "--json", "-w", "ws-a")

	require.NoError(t, err)
	var v core.LandQueueView
	require.NoError(t, json.Unmarshal([]byte(out), &v))
	assert.True(t, v.On)
	require.Len(t, v.Entries, 2)
	assert.Equal(t, landQueueSHA2, v.Entries[1].Commit)
}

func TestLandQueueShow_PrintsTheEntryItsChecksAndItsNotes(t *testing.T) {
	landQueueOn(t, "ws-a", nil)
	_, _, err := runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "-w", "ws-a")
	require.NoError(t, err)

	out, _, err := runLandQueue(t, "show", "1", "-w", "ws-a")

	require.NoError(t, err)
	assert.Contains(t, out, "Entry 1: queued\n")
	assert.Contains(t, out, "Commit: "+landQueueSHA+"\n")
	assert.Contains(t, out, "Branch: feat\n")
	assert.Regexp(t, `Notes:\n  \S+  added\n`, out)

	_, _, err = runLandQueue(t, "show", "9", "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "entry 9: no such entry")

	_, _, err = runLandQueue(t, "show", "x", "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not an entry ID")
}

func TestWriteLandQueueEntry_ShowsItsChecksRunsAndStop(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)
	e := landq.Entry{
		ID: 4, State: landq.Failed, Commit: landQueueSHA, Branch: "feat", Key: "ADEVT-4", PacketSize: 12,
		AddedAt: at, StopReason: "check failed", StopDetail: "race",
		Checks: []landq.CheckRun{{
			Check:       landq.Check{Name: "race"},
			Runs:        []landq.Run{{Job: 31, State: landq.RunFailed, Why: "failed (exit 1)"}, {Job: 33, State: landq.RunFailed}},
			FailedTests: []string{"TestRed"},
		}, {Check: landq.Check{Name: "lint"}}},
		Skipped: []string{"web"},
		Notes:   []landq.Note{{At: at, Text: "added"}},
	}
	var out bytes.Buffer

	require.NoError(t, writeLandQueueEntry(&out, e))

	got := out.String()
	assert.Contains(t, got, "Entry 4: failed\n")
	assert.Contains(t, got, "Key: ADEVT-4\n")
	assert.Contains(t, got, "Packet: 12 bytes\n")
	assert.Contains(t, got, "Stopped: check failed: race\n")
	assert.Contains(t, got, "  race: failed (job 31): failed (exit 1); then failed (job 33)\n")
	assert.Contains(t, got, "    failed tests: TestRed\n")
	assert.Contains(t, got, "  lint: not run\n")
	assert.Contains(t, got, "Skipped: web\n")
	assert.Contains(t, got, "  2026-12-16T09:30:00Z  added\n")
}

func TestWriteLandQueueEntry_ShowsTheOwnerCheckoutWithItsN(t *testing.T) {
	for _, tc := range []struct {
		result landq.CheckoutResult
		want   string
	}{
		{landq.CheckoutResult{Outcome: "behind", N: 3}, "Owner checkout: behind 3 lands\n"},
		{landq.CheckoutResult{Outcome: "behind", N: 1}, "Owner checkout: behind 1 land\n"},
		{landq.CheckoutResult{Outcome: "diverged", N: 2}, "Owner checkout: diverged by 2 commits\n"},
		{landq.CheckoutResult{Outcome: "diverged", N: 1}, "Owner checkout: diverged by 1 commit\n"},
		{landq.CheckoutResult{Outcome: "fast_forwarded"}, "Owner checkout: fast_forwarded\n"},
		{landq.CheckoutResult{Outcome: "busy", Detail: "a rebase is in progress"}, "Owner checkout: busy: a rebase is in progress\n"},
	} {
		r := tc.result
		e := landq.Entry{ID: 4, State: landq.Landed, Commit: landQueueSHA, Branch: "feat", OwnerCheckout: &r}
		var out bytes.Buffer

		require.NoError(t, writeLandQueueEntry(&out, e))

		assert.Contains(t, out.String(), tc.want)
	}
}

func TestLandQueueRetryAndCancel_NameTheEntry(t *testing.T) {
	seed := &landq.Queue{}
	q, err := landq.LoadQueue(filepath.Join(t.TempDir(), "none.json"))
	require.NoError(t, err)
	seed = &q
	_, _, err = seed.Add(landq.Add{Commit: landQueueSHA, Branch: "feat-a"}, time.Now())
	require.NoError(t, err)
	_, _, err = seed.Add(landq.Add{Commit: landQueueSHA2, Branch: "feat-b"}, time.Now())
	require.NoError(t, err)
	seed.Entries[0].State = landq.Failed
	landQueueOn(t, "ws-a", seed)

	out, _, err := runLandQueue(t, "retry", "1", "-w", "ws-a")

	require.NoError(t, err)
	assert.Equal(t, "retried entry 1\n", out)

	out, _, err = runLandQueue(t, "retry", "1", "-w", "ws-a")
	require.Error(t, err, "a queued entry is not stopped")
	assert.Contains(t, err.Error(), "only a conflict or failed entry")

	out, _, err = runLandQueue(t, "cancel", "2", "-w", "ws-a")

	require.NoError(t, err)
	assert.Equal(t, "cancelled entry 2\n", out)

	_, _, err = runLandQueue(t, "cancel", "2", "-w", "ws-a")
	require.Error(t, err, "a cancelled entry can't be cancelled again")

	_, _, err = runLandQueue(t, "cancel", "77", "-w", "ws-a")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such entry")

	out, _, err = runLandQueue(t, "list", "-w", "ws-a")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^1\s+queued\s+feat-a`, out)
	assert.Regexp(t, `(?m)^2\s+cancelled\s+feat-b`, out)
}

func TestLandQueueStatus_SaysTheSwitchTheActiveEntryAndWhyItWaits(t *testing.T) {
	d, _ := landQueueOn(t, "ws-a", nil)
	_, _, err := runLandQueue(t, "add", landQueueSHA, "--branch", "feat", "-w", "ws-a")
	require.NoError(t, err)

	out, _, err := runLandQueue(t, "status", "-w", "ws-a")

	require.NoError(t, err)
	assert.Contains(t, out, "Land queue on for ws-a\n")
	assert.Contains(t, out, "Active: none\n")
	assert.Contains(t, out, "Entries: 1 queued\n")

	_, _, err = runLandQueue(t, "off", "-w", "ws-a")
	require.NoError(t, err)
	out, _, err = runLandQueue(t, "status", "-w", "ws-a")
	require.NoError(t, err)
	assert.Contains(t, out, "Land queue off for ws-a\n")
	assert.True(t, d.workspace(t, "ws-a").Name == "ws-a")

	var view bytes.Buffer
	require.NoError(t, writeLandQueueStatus(&view, "ws-a", core.LandQueueView{
		On: true, Base: "main", Active: 3, Waiting: "loom-land.json is missing on origin/main", Err: "land-queue.json: version 9",
		Entries: []landq.Entry{{ID: 3, State: landq.Checking, Key: "ADEVT-3", Commit: landQueueSHA}, {ID: 4, State: landq.Queued}},
	}))
	got := view.String()
	assert.Contains(t, got, "Queue file: land-queue.json: version 9\n")
	assert.Contains(t, got, "Base: main\n")
	assert.Contains(t, got, "Active: entry 3, checking (ADEVT-3, aaaaaaaaaaaa)\n")
	assert.Contains(t, got, "Waiting: loom-land.json is missing on origin/main\n")
	assert.Contains(t, got, "Entries: 1 queued, 1 checking\n")
}

// landQueueChecksFile is a loom-land.json of n checks.
func landQueueChecksFile(n int) string {
	var checks []string
	for i := range n {
		checks = append(checks, `{"name":"c`+string(rune('a'+i))+`","command":["true"],"mem":1}`)
	}
	return `{"version":1,"checks":[` + strings.Join(checks, ",") + `]}`
}

func TestLandQueueCheck_ValidatesAFileWithoutADaemon(t *testing.T) {
	prev := Join
	t.Cleanup(func() { Join = prev })
	Join = func() (*rpc.Client, error) { return nil, errors.New("check must not join the daemon") }
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	require.NoError(t, os.WriteFile(good, []byte(landQueueChecksFile(5)), 0o644))
	bad := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte(`{"version":1,"checks":[{"name":"x","command":["true"]}]}`), 0o644))

	out, _, err := runLandQueue(t, "check", good)

	require.NoError(t, err)
	assert.Equal(t, good+": ok, 5 checks\n", out)

	out, errOut, err := runLandQueue(t, "check", bad)

	var exit *ExitError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 1, exit.Code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, bad+": ")
	assert.Contains(t, errOut, "mem", "the parser's error names the key")

	_, _, err = runLandQueue(t, "check", filepath.Join(dir, "missing.json"))
	require.Error(t, err)
	assert.False(t, errors.As(err, &exit), "a file it can't read is an ordinary error")
}

func TestLandQueueCheck_ReadsTheRepositorysFileByDefault(t *testing.T) {
	repo := gitRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, landq.ConfigFile), []byte(landQueueChecksFile(1)), 0o644))
	sub := filepath.Join(repo, "deep", "er")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	t.Chdir(sub)

	out, _, err := runLandQueue(t, "check")

	require.NoError(t, err)
	assert.Contains(t, out, landq.ConfigFile+": ok, 1 check\n", "the file at the root, from a subdirectory")

	t.Chdir(t.TempDir())
	_, _, err = runLandQueue(t, "check")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no git repository")
}
