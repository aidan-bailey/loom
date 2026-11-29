package core

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// remoteJSON is a remote.json holding one workspace's setting, one pending
// enrollment and one enrolled worker. tokenA and tokenB are 64 hex digits
// (web_store_test.go).
var remoteJSON = `{"version":1,"workspaces":{"/work/loom":{"remote_jobs":true,"remote_env":["FOO","BAR"],"secret_patterns":["*.token"]}},` +
	`"enrollments":[` + remoteEnrollmentJSON("e-00000001", tokenA) + `],` +
	`"workers":[` + remoteWorkerJSON("w-00000001", tokenB) + `]}`

// remoteEnrollmentJSON is one stored enrollment, made at 09:00 and good
// until 09:10.
func remoteEnrollmentJSON(id, hash string) string {
	return `{"id":"` + id + `","token_sha256":"` + hash + `","created":"2026-11-28T09:00:00Z","expires":"2026-11-28T09:10:00Z"}`
}

// remoteWorkerJSON is one stored worker, enrolled at 08:00 and good until
// 12:00.
func remoteWorkerJSON(id, hash string) string {
	return `{"id":"` + id + `","credential_sha256":"` + hash + `","enrolled":"2026-11-28T08:00:00Z","expires":"2026-11-28T12:00:00Z","build":"v1.2.3","arch":"linux/amd64"}`
}

// remoteWith is a remote.json of the given stored enrollments and workers.
func remoteWith(enrollments, workers []string) string {
	return `{"version":1,"enrollments":[` + strings.Join(enrollments, ",") + `],"workers":[` + strings.Join(workers, ",") + `]}`
}

// remoteEnrollments are n stored enrollments and remoteWorkers n stored
// workers, none sharing an ID or a hash with another.
func remoteEnrollments(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, remoteEnrollmentJSON(fmt.Sprintf("e-%08x", i+1), fmt.Sprintf("%064x", i+101)))
	}
	return out
}

func remoteWorkers(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, remoteWorkerJSON(fmt.Sprintf("w-%08x", i+1), fmt.Sprintf("%064x", i+1)))
	}
	return out
}

// remoteNames are n distinct names with the given prefix.
func remoteNames(prefix string, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("%s%d", prefix, i))
	}
	return out
}

// remoteWorkspaceJSON is a remote.json holding one workspace, /work/w, with
// the given env names and secret patterns, as written by hand.
func remoteWorkspaceJSON(env, patterns []string) string {
	quote := func(names []string) string {
		var out []string
		for _, n := range names {
			out = append(out, `"`+n+`"`)
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	return `{"version":1,"workspaces":{"/work/w":{"remote_jobs":true,"remote_env":` + quote(env) + `,"secret_patterns":` + quote(patterns) + `}}}`
}

// remoteHash is the 32 bytes of the 64 hex digits s.
func remoteHash(t *testing.T, s string) [32]byte {
	t.Helper()
	raw, err := hex.DecodeString(s)
	require.NoError(t, err)
	require.Len(t, raw, 32)
	var h [32]byte
	copy(h[:], raw)
	return h
}

// loadRemoteInto points the global config dir at a fresh temp dir holding a
// remote.json with body (none when body is empty) and loads it into m with
// initRemote, as Boot does.
func loadRemoteInto(t *testing.T, m *Model, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	if body != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, RemoteFile), []byte(body), 0o600))
	}
	m.initRemote()
}

// remoteModel is a model whose global dir holds a remote.json with body (none
// when body is empty), loaded by initRemote.
func remoteModel(t *testing.T, body string) *Model {
	t.Helper()
	m := NewForTest(Options{})
	loadRemoteInto(t, m, body)
	return m
}

// remoteFileBytes is remote.json's content in m's global dir.
func remoteFileBytes(t *testing.T, m *Model) []byte {
	t.Helper()
	data, err := os.ReadFile(m.remote.path)
	require.NoError(t, err)
	return data
}

// blockRemotePath moves m's remote.json to a place that can't be written:
// below a regular file.
func blockRemotePath(t *testing.T, m *Model) {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	m.remote.path = filepath.Join(blocker, RemoteFile)
}

// noticeTexts is the text of each Notice error among events.
func noticeTexts(events []Event) []string {
	var out []string
	for _, ev := range events {
		if n, ok := ev.(Notice); ok && n.Err != nil {
			out = append(out, n.Err.Error())
		}
	}
	return out
}

func TestInitRemote_NoFileIsEmptyAndWritesNothing(t *testing.T) {
	m := remoteModel(t, "")

	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, RemoteFile), m.remote.path)
	assert.Empty(t, m.remote.loadErr)
	assert.False(t, m.remote.newer)
	assert.Empty(t, m.remote.workspaces)
	assert.Empty(t, m.remote.enrollments)
	assert.Empty(t, m.remote.workers)
	assert.Empty(t, m.Drain().Events, "nothing to tell anyone")
	assert.NoFileExists(t, m.remote.path, "loading writes nothing")
}

func TestInitRemote_LoadsTheFile(t *testing.T) {
	m := remoteModel(t, remoteJSON)

	r := m.remote
	assert.Empty(t, r.loadErr)
	assert.Equal(t, map[string]WorkspaceRemote{
		"/work/loom": {On: true, Env: []string{"FOO", "BAR"}, SecretPatterns: []string{"*.token"}},
	}, r.workspaces)
	require.Len(t, r.enrollments, 1)
	e := r.enrollments[0]
	assert.Equal(t, "e-00000001", e.id)
	assert.Equal(t, remoteHash(t, tokenA), e.tokenHash)
	assert.True(t, e.created.Equal(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)))
	assert.True(t, e.expires.Equal(time.Date(2026, 11, 28, 9, 10, 0, 0, time.UTC)))
	require.Len(t, r.workers, 1)
	w := r.worker("w-00000001")
	require.NotNil(t, w)
	assert.Equal(t, remoteHash(t, tokenB), w.credHash)
	assert.True(t, w.enrolled.Equal(time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)))
	assert.True(t, w.expires.Equal(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)))
	assert.Equal(t, "v1.2.3", w.build)
	assert.Equal(t, "linux/amd64", w.arch)
	assert.Nil(t, r.worker("w-00000002"), "no worker has an ID the file doesn't hold")
}

func TestInitRemote_TheLimitsThemselvesLoad(t *testing.T) {
	m := remoteModel(t, remoteWith(remoteEnrollments(MaxPendingEnrollments), remoteWorkers(MaxWorkers)))

	assert.Empty(t, m.remote.loadErr)
	assert.Len(t, m.remote.enrollments, MaxPendingEnrollments)
	assert.Len(t, m.remote.workers, MaxWorkers)
}

func TestInitRemote_TheWorkspaceLimitsThemselvesLoad(t *testing.T) {
	m := remoteModel(t, remoteWorkspaceJSON(remoteNames("V", sched.MaxRemoteEnv), remoteNames("p", remote.MaxPatterns)))

	assert.Empty(t, m.remote.loadErr)
	assert.Len(t, m.remote.workspaces["/work/w"].Env, sched.MaxRemoteEnv)
	assert.Len(t, m.remote.workspaces["/work/w"].SecretPatterns, remote.MaxPatterns)
}

func TestSaveRemote_WritesPrivatelyAndRoundTrips(t *testing.T) {
	m := remoteModel(t, remoteJSON)
	m.remote.setWorkspace("/work/other", WorkspaceRemote{Env: []string{"X"}})

	require.NoError(t, m.saveRemote())

	info, err := os.Stat(m.remote.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Contains(t, string(remoteFileBytes(t, m)), `"version": 1`)
	m2 := NewForTest(Options{})
	m2.initRemote() // the same global dir
	assert.Empty(t, m2.remote.loadErr)
	assert.Equal(t, m.remote.workspaces, m2.remote.workspaces)
	assert.Equal(t, m.remote.enrollments, m2.remote.enrollments)
	assert.Equal(t, m.remote.workers, m2.remote.workers)
}

func TestSaveRemote_ADisabledWorkspaceIsKept(t *testing.T) {
	m := remoteModel(t, "")
	m.remote.setWorkspace("/work/off", WorkspaceRemote{On: false})

	require.NoError(t, m.saveRemote())

	m2 := NewForTest(Options{})
	m2.initRemote()
	assert.Equal(t, map[string]WorkspaceRemote{"/work/off": {}}, m2.remote.workspaces)
}

func TestSaveRemote_AFailedWriteIsReported(t *testing.T) {
	m := remoteModel(t, remoteJSON)
	blockRemotePath(t, m)

	assert.Error(t, m.saveRemote())
}

func TestSaveRemote_NeedsAGlobalDirWhenTheModelHasNoPath(t *testing.T) {
	t.Setenv(config.EnvGlobalDir, "not/absolute")
	m := NewForTest(Options{}) // initRemote never ran, and the global dir is unknown: remote.json has no place

	assert.ErrorIs(t, m.saveRemote(), errRemoteNoDir)
}

func TestSaveRemote_AModelThatNeverBootedWritesUnderTheGlobalDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	m := NewForTest(Options{}) // initRemote never ran, as in a test of the web layer on a bare model

	require.NoError(t, m.saveRemote())

	assert.FileExists(t, filepath.Join(dir, RemoteFile))
}

func TestInitRemote_ANewerVersionIsLeftAloneAndSaysSo(t *testing.T) {
	body := `{"version":2,"workspaces":{"/w":{"remote_jobs":true}}}`

	m := remoteModel(t, body)

	assert.True(t, m.remote.newer)
	assert.Contains(t, m.remote.loadErr, "remote.json is from a newer loom")
	assert.Empty(t, m.remote.workspaces, "nothing of it is taken")
	assert.ErrorContains(t, m.saveRemote(), "remote.json is left alone")
	assert.Equal(t, body, string(remoteFileBytes(t, m)), "and nothing writes over it")
	texts := noticeTexts(m.Drain().Events)
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], "remote.json is from a newer loom")
}

func TestInitRemote_ANewerVersionWithAShapeThisBuildCannotReadIsNotQuarantined(t *testing.T) {
	body := `{"version":2,"workspaces":[1]}`

	m := remoteModel(t, body)

	assert.True(t, m.remote.newer)
	assert.Contains(t, m.remote.loadErr, "remote.json is from a newer loom")
	assert.Equal(t, body, string(remoteFileBytes(t, m)), "the file is as it was")
	matches, err := filepath.Glob(m.remote.path + ".corrupted-*")
	require.NoError(t, err)
	assert.Empty(t, matches, "a newer build's file is not this build's to move")
	assert.ErrorContains(t, m.saveRemote(), "remote.json is left alone")
	assert.Equal(t, body, string(remoteFileBytes(t, m)), "and nothing writes over it")
}

func TestInitRemote_AnUnparseableFileIsQuarantinedAndTheStateStartsEmpty(t *testing.T) {
	m := remoteModel(t, `{not json`)

	assert.Empty(t, m.remote.loadErr, "the file is out of the way, so a write is safe")
	assert.False(t, m.remote.newer)
	assert.NoFileExists(t, m.remote.path)
	matches, err := filepath.Glob(m.remote.path + ".corrupted-*")
	require.NoError(t, err)
	require.Len(t, matches, 1)
	data, err := os.ReadFile(matches[0])
	require.NoError(t, err)
	assert.Equal(t, `{not json`, string(data), "its bytes are kept for whoever debugs it")
	texts := noticeTexts(m.Drain().Events)
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], "moved to "+matches[0])
	require.NoError(t, m.saveRemote(), "and the model can write a fresh one")
	assert.FileExists(t, m.remote.path)
}

func TestInitRemote_AnUnparseableFileThatCannotBeMovedIsLeftAloneAndRefusesWrites(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can move a file out of a read-only directory")
	}
	body := `{not json`
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	path := filepath.Join(dir, RemoteFile)
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	// A read-only directory: the file reads, but cannot be renamed.
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	m := NewForTest(Options{})

	m.initRemote()

	assert.NotEmpty(t, m.remote.loadErr, "the load is latched")
	assert.False(t, m.remote.newer)
	assert.ErrorContains(t, m.saveRemote(), "remote.json is left alone")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, body, string(data), "the bytes are unchanged")
	matches, err := filepath.Glob(path + ".corrupted-*")
	require.NoError(t, err)
	assert.Empty(t, matches)
	texts := noticeTexts(m.Drain().Events)
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], "remote.json is left as it is")
}

func TestInitRemote_AValueThisBuildWouldNeverWriteIsLeftAlone(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"a version no build wrote", `{"version":0}`},
		{"a workspace keyed by no path", `{"version":1,"workspaces":{"":{"remote_jobs":true}}}`},
		{"a hash that is not hex", remoteWith([]string{remoteEnrollmentJSON("e-00000001", strings.Repeat("zz", 32))}, nil)},
		{"a hash of the wrong length", remoteWith(nil, []string{remoteWorkerJSON("w-00000001", "abab")})},
		{"a worker with no ID", remoteWith(nil, []string{remoteWorkerJSON("", tokenA)})},
		{"an enrollment with no ID", remoteWith([]string{remoteEnrollmentJSON("", tokenA)}, nil)},
		{"two workers with one ID", remoteWith(nil, []string{remoteWorkerJSON("w-00000001", tokenA), remoteWorkerJSON("w-00000001", tokenB)})},
		{"two enrollments with one ID", remoteWith([]string{remoteEnrollmentJSON("e-00000001", tokenA), remoteEnrollmentJSON("e-00000001", tokenB)}, nil)},
		{"an enrollment and a worker with one hash", remoteWith([]string{remoteEnrollmentJSON("e-00000001", tokenA)}, []string{remoteWorkerJSON("w-00000001", tokenA)})},
		{"more workers than MaxWorkers", remoteWith(nil, remoteWorkers(MaxWorkers+1))},
		{"more enrollments than MaxPendingEnrollments", remoteWith(remoteEnrollments(MaxPendingEnrollments+1), nil)},
		{"a secret pattern holding a slash", remoteWorkspaceJSON(nil, []string{"a/b"})},
		{"a secret pattern path.Match refuses", remoteWorkspaceJSON(nil, []string{"[a"})},
		{"an env name that is an assignment", remoteWorkspaceJSON([]string{"A=1"}, nil)},
		{"an env name that starts with a digit", remoteWorkspaceJSON([]string{"FOO", "1BAR"}, nil)},
		{"more env names than MaxRemoteEnv", remoteWorkspaceJSON(remoteNames("V", sched.MaxRemoteEnv+1), nil)},
		{"more secret patterns than MaxPatterns", remoteWorkspaceJSON(nil, remoteNames("p", remote.MaxPatterns+1))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := remoteModel(t, tc.body)

			assert.NotEmpty(t, m.remote.loadErr)
			assert.False(t, m.remote.newer, "that is for a newer version only")
			assert.Empty(t, m.remote.workers)
			assert.Empty(t, m.remote.enrollments)
			assert.ErrorContains(t, m.saveRemote(), "remote.json is left alone")
			assert.Equal(t, tc.body, string(remoteFileBytes(t, m)), "the file is as it was")
			matches, err := filepath.Glob(m.remote.path + ".corrupted-*")
			require.NoError(t, err)
			assert.Empty(t, matches, "it parses, so it is not quarantined")
			assert.Len(t, noticeTexts(m.Drain().Events), 1, "a notice tells the next TUI")
		})
	}
}

func TestInitRemote_AWorkspaceEntryThatIsRefusedIsNamed(t *testing.T) {
	cases := []struct {
		name, body, entry string
	}{
		{"a pattern", remoteWorkspaceJSON(nil, []string{"a/b"}), `"a/b"`},
		{"an env name", remoteWorkspaceJSON([]string{"A=1"}, nil), `"A=1"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := remoteModel(t, tc.body)

			assert.Contains(t, m.remote.loadErr, "/work/w", "the workspace")
			assert.Contains(t, m.remote.loadErr, tc.entry, "and the entry")
		})
	}
}

func TestBoot_LoadsRemoteJSON(t *testing.T) {
	m := bootModel(t)
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, RemoteFile), []byte(remoteJSON), 0o600))

	m.Boot()

	assert.Contains(t, m.remote.workspaces, "/work/loom")
	assert.Len(t, m.remote.workers, 1)
}

func TestBoot_TellsOfARemoteJSONItLeftAlone(t *testing.T) {
	m := bootModel(t)
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, RemoteFile), []byte(`{"version":2}`), 0o600))

	notices := m.Boot()

	assert.Contains(t, strings.Join(noticeTexts(notices), "\n"), "remote: remote.json is from a newer loom")
	assert.True(t, m.remote.newer)
}
