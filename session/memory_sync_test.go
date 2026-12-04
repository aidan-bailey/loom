package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeMemorySync records the requests a launch makes of the syncer.
type fakeMemorySync struct {
	dir      string // what Launch answers
	launches []memsync.LaunchRequest
	hookless []string
	hookReqs []memsync.LaunchRequest
}

func (f *fakeMemorySync) Launch(req memsync.LaunchRequest) memsync.LaunchResult {
	f.launches = append(f.launches, req)
	return memsync.LaunchResult{Dir: f.dir}
}

func (f *fakeMemorySync) Hookless(req memsync.LaunchRequest, reason string) {
	f.hookReqs = append(f.hookReqs, req)
	f.hookless = append(f.hookless, reason)
}

// withMemorySync sets the process-wide syncer for the test, as the daemon
// does at boot.
func withMemorySync(t *testing.T, ms MemorySync) {
	t.Helper()
	SetMemorySync(ms)
	t.Cleanup(func() { SetMemorySync(nil) })
}

func settingsBytes(t *testing.T, inst *Instance) string {
	t.Helper()
	b, err := os.ReadFile(hooks.SettingsPath(SubagentHooksDir(inst.ConfigDir, inst.Title)))
	require.NoError(t, err)
	return string(b)
}

func TestLaunchProgram_MappedSessionGetsTheSyncedDirOverTheUsersOwn(t *testing.T) {
	f := newMemoryFixture(t)
	// The user's own autoMemoryDirectory, which the account's settings.json
	// (a link to the main dir's) carries.
	require.NoError(t, os.WriteFile(filepath.Join(f.mainDir, "settings.json"),
		[]byte(`{"autoMemoryDirectory":"/home/me/own-memory"}`), 0o600))
	managed := filepath.Join(t.TempDir(), "memory", "repo-id", "memory")
	fake := &fakeMemorySync{dir: managed}
	withMemorySync(t, fake)
	inst := hooksInstance(t, "claude")
	inst.Path = f.repo
	old := flowExecutable
	flowExecutable = func() (string, error) { return "/opt/loom/bin/loom", nil }
	t.Cleanup(func() { flowExecutable = old })

	got := inst.launchProgram(LaunchEnv{Program: "claude", ClaudeConfigDir: f.acctDir}, true)

	assert.Contains(t, got, settingsFlag(inst))
	require.Len(t, fake.launches, 1)
	assert.Equal(t, memsync.LaunchRequest{
		RepoPath: f.repo, ConfigDir: inst.ConfigDir, ClaudeConfigDir: f.acctDir, Title: inst.Title,
	}, fake.launches[0])
	doc := hooksSettings(t, inst)
	assert.Equal(t, managed, doc["autoMemoryDirectory"])
	launchID, hooked := inst.HookLaunch()
	require.True(t, hooked)
	entries := doc["hooks"].(map[string]any)[hooks.EventPostToolUse].([]any)
	require.Len(t, entries, 1)
	entry := entries[0].(map[string]any)
	assert.Equal(t, "Write|Edit", entry["matcher"])
	cmd := entry["hooks"].([]any)[0].(map[string]any)
	assert.Equal(t, hooks.MemoryHookCommand("/opt/loom/bin/loom", launchID, managed), cmd["command"])
	assert.Equal(t, true, cmd["async"])
	assert.Empty(t, fake.hookless)
}

func TestLaunchProgram_UnmappedSessionKeepsTodaysSettings(t *testing.T) {
	f := newMemoryFixture(t)
	// The user's own autoMemoryDirectory (the account's settings.json links
	// to the main dir's): an unmapped session leaves it alone, so loom's
	// flag settings must not set one over it. The mapped session's test
	// above pins the other side: there the synced dir wins.
	require.NoError(t, os.WriteFile(filepath.Join(f.mainDir, "settings.json"),
		[]byte(`{"autoMemoryDirectory":"/home/me/own-memory"}`), 0o600))
	plain := hooksInstance(t, "claude")
	plain.Path = f.repo
	cfg := plain.ConfigDir
	plain.launchProgram(LaunchEnv{Program: "claude", ClaudeConfigDir: f.acctDir}, true)
	want := settingsBytes(t, plain)

	fake := &fakeMemorySync{dir: ""}
	withMemorySync(t, fake)
	inst := hooksInstance(t, "claude")
	inst.ConfigDir = cfg // the same hooks folder, so the same paths
	inst.Path = f.repo
	inst.launchProgram(LaunchEnv{Program: "claude", ClaudeConfigDir: f.acctDir}, true)

	assert.Len(t, fake.launches, 1, "it was asked")
	assert.Equal(t, want, settingsBytes(t, inst))
	assert.NotContains(t, hooksSettings(t, inst), "autoMemoryDirectory", "the user's own setting stays in force")
	assert.NotContains(t, hooksSettings(t, inst)["hooks"], hooks.EventPostToolUse)
	assert.Empty(t, fake.hookless)
}

func TestLaunchProgram_NoMemorySyncKeepsTodaysSettings(t *testing.T) {
	f := newMemoryFixture(t)
	inst := hooksInstance(t, "claude")
	inst.Path = f.repo

	inst.launchProgram(LaunchEnv{Program: "claude", ClaudeConfigDir: f.acctDir}, true)

	assert.NotContains(t, hooksSettings(t, inst)["hooks"], hooks.EventPostToolUse)
	assert.Equal(t, f.wantDir(t), hooksSettings(t, inst)["autoMemoryDirectory"], "the account's resolved dir, as before")
}

func TestLaunchProgram_HooklessMappedLaunchCallsHookless(t *testing.T) {
	fake := &fakeMemorySync{dir: "/m"}
	withMemorySync(t, fake)
	inst := hooksInstance(t, "claude --settings /own.json")
	inst.Path = "/repo"

	got := inst.launchProgram(LaunchEnv{Program: "claude --settings /own.json", ClaudeConfigDir: "/acct"}, true)

	assert.NotContains(t, got, settingsFlag(inst))
	assert.Equal(t, []string{"the program passes its own --settings"}, fake.hookless)
	require.Len(t, fake.hookReqs, 1)
	assert.Equal(t, memsync.LaunchRequest{RepoPath: "/repo", ConfigDir: inst.ConfigDir, ClaudeConfigDir: "/acct", Title: inst.Title}, fake.hookReqs[0])
	assert.Empty(t, fake.launches, "Launch is for hooked launches")
}

func TestLaunchProgram_HooklessWhenTheHooksFolderPathHasAQuote(t *testing.T) {
	fake := &fakeMemorySync{dir: "/m"}
	withMemorySync(t, fake)
	inst := hooksInstance(t, "claude")
	inst.ConfigDir = filepath.Join(t.TempDir(), "it's")

	inst.launchProgram(LaunchEnv{Program: "claude"}, true)

	assert.Equal(t, []string{"a single quote in the hooks folder path"}, fake.hookless)
	assert.Empty(t, fake.launches)
}

func TestLaunchProgram_NonClaudeProgramNeverAsks(t *testing.T) {
	fake := &fakeMemorySync{dir: "/m"}
	withMemorySync(t, fake)
	inst := hooksInstance(t, "aider")

	inst.launchProgram(LaunchEnv{Program: "aider"}, true)

	assert.Empty(t, fake.launches)
	assert.Empty(t, fake.hookless)
}

func TestLaunchProgram_WaitIsConsumedOnce(t *testing.T) {
	fake := &fakeMemorySync{}
	withMemorySync(t, fake)
	inst := hooksInstance(t, "claude")
	inst.SetMemoryLoadWait(memsync.LaunchWait)

	inst.launchProgram(LaunchEnv{Program: "claude"}, true)
	inst.launchProgram(LaunchEnv{Program: "claude"}, true)

	require.Len(t, fake.launches, 2)
	assert.Equal(t, memsync.LaunchWait, fake.launches[0].Wait)
	assert.Equal(t, time.Duration(0), fake.launches[1].Wait)
}

func TestLaunchProgram_UnnamableBinaryKeepsTheDirWithoutTheHook(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "memory", "r", "memory")
	fake := &fakeMemorySync{dir: managed}
	withMemorySync(t, fake)
	old := flowExecutable
	flowExecutable = func() (string, error) { return "/opt/it's/loom", nil }
	t.Cleanup(func() { flowExecutable = old })
	inst := hooksInstance(t, "claude")

	inst.launchProgram(LaunchEnv{Program: "claude"}, true)

	doc := hooksSettings(t, inst)
	assert.Equal(t, managed, doc["autoMemoryDirectory"])
	assert.NotContains(t, doc["hooks"], hooks.EventPostToolUse)
	assert.Empty(t, fake.hookless)
}
