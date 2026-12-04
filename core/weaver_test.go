package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/memsync"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	weaverURL = "https://weaver.example.com"
	weaverKey = "wvk_0123456789abcdefSECRET"
)

// fakeSyncer records what the model tells the syncer.
type fakeSyncer struct {
	conns    []*memsync.Connection
	reports  []fakeReport
	reportEr error
}

type fakeReport struct {
	dir, rel string
	attr     memsync.Attribution
}

func (f *fakeSyncer) SetConnection(c *memsync.Connection) { f.conns = append(f.conns, c) }
func (f *fakeSyncer) Report(dir, rel string, a memsync.Attribution) error {
	f.reports = append(f.reports, fakeReport{dir, rel, a})
	return f.reportEr
}

// weaverModel is a model on a fresh global dir that holds a weaver.json with
// body (none when empty), loaded by initWeaver with a fake syncer in place.
func weaverModel(t *testing.T, body string) (*Model, *fakeSyncer, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(config.EnvGlobalDir, dir)
	path := filepath.Join(dir, WeaverFile)
	if body != "" {
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	m := NewForTest(Options{})
	fs := &fakeSyncer{}
	m.UseMemorySync(fs)
	m.initWeaver()
	return m, fs, path
}

func TestConnectWeaver_StoresPublishesAndConnects(t *testing.T) {
	m, fs, path := weaverModel(t, "")
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	m.web.now = func() time.Time { return at }

	require.NoError(t, m.ConnectWeaver(" "+weaverURL+"/ ", weaverKey))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	conn, gotAt, err := loadWeaver(path)
	require.NoError(t, err)
	assert.Equal(t, memsync.Connection{URL: weaverURL, APIKey: weaverKey}, conn, "the file round-trips, trimmed")
	assert.True(t, at.Equal(gotAt))

	in := m.Web().Integration
	assert.Equal(t, weaverURL, in.WeaverURL)
	assert.True(t, at.Equal(in.WeaverConnectedAt))
	assert.Empty(t, in.WeaverError)
	assert.NotContains(t, fmtView(in), weaverKey, "the key is in no published view")

	require.Len(t, fs.conns, 1)
	assert.Equal(t, &memsync.Connection{URL: weaverURL, APIKey: weaverKey}, fs.conns[0])

	logged, err := os.ReadFile(log.LogFilePath())
	if err == nil {
		assert.NotContains(t, string(logged), weaverKey, "the key is in no log line")
	}
}

func fmtView(v IntegrationView) string {
	return v.WeaverURL + "|" + v.WeaverError + "|" + v.Listen + "|" + v.Error + "|" + v.Addr
}

func TestConnectWeaver_RefusesBadInputQuotingNothing(t *testing.T) {
	for _, tc := range []struct{ name, url, key string }{
		{"a key without the prefix", weaverURL, "nope_SECRETSECRET"},
		{"a URL with a path", weaverURL + "/api/SECRETPATH", weaverKey},
		{"a URL that is no URL", "SECRETHOST", weaverKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, fs, path := weaverModel(t, "")

			err := m.ConnectWeaver(tc.url, tc.key)

			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrRefused))
			assert.NotContains(t, err.Error(), "SECRET")
			assert.NoFileExists(t, path)
			assert.Empty(t, fs.conns)
			assert.Empty(t, m.Web().Integration.WeaverURL)
		})
	}
}

func TestConnectWeaver_AFailedWriteKeepsTheOldConnection(t *testing.T) {
	m, fs, path := weaverModel(t, "")
	require.NoError(t, m.ConnectWeaver(weaverURL, weaverKey))
	// A directory where the file is makes the replacing rename fail.
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Mkdir(path, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(path, "x"), nil, 0o600))

	err := m.ConnectWeaver("https://other.example.com", weaverKey)

	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrRefused), "a failed write is not a refusal of the input")
	assert.Equal(t, weaverURL, m.Web().Integration.WeaverURL)
	assert.Len(t, fs.conns, 1, "the syncer was not told")
}

func TestDisconnectWeaver_RemovesAndDisconnects(t *testing.T) {
	m, fs, path := weaverModel(t, "")
	require.NoError(t, m.ConnectWeaver(weaverURL, weaverKey))

	require.NoError(t, m.DisconnectWeaver())

	assert.NoFileExists(t, path)
	assert.Empty(t, m.Web().Integration.WeaverURL)
	assert.True(t, m.Web().Integration.WeaverConnectedAt.IsZero())
	require.Len(t, fs.conns, 2)
	assert.Nil(t, fs.conns[1])
	require.NoError(t, m.DisconnectWeaver(), "again is no error")
}

func TestBoot_LoadsWeaverJSON(t *testing.T) {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	body := `{"url":"` + weaverURL + `","api_key":"` + weaverKey + `","connected_at":"` + at.Format(time.RFC3339) + `"}`

	m, fs, _ := weaverModel(t, body)

	in := m.Web().Integration
	assert.Equal(t, weaverURL, in.WeaverURL)
	assert.True(t, at.Equal(in.WeaverConnectedAt))
	assert.Empty(t, in.WeaverError)
	require.Len(t, fs.conns, 1)
	assert.Equal(t, &memsync.Connection{URL: weaverURL, APIKey: weaverKey}, fs.conns[0])
	assert.Empty(t, m.Drain().Events)
}

func TestBoot_NoWeaverJSONIsNoConnection(t *testing.T) {
	m, fs, path := weaverModel(t, "")

	assert.Empty(t, m.Web().Integration.WeaverURL)
	assert.Empty(t, fs.conns)
	assert.NoFileExists(t, path, "loading writes nothing")
	assert.Empty(t, m.Drain().Events)
}

func TestBoot_LeavesABadWeaverJSONAloneAndSaysSo(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":     `{not json`,
		"a bad key":    `{"url":"` + weaverURL + `","api_key":"SECRETSECRET"}`,
		"a bad URL":    `{"url":"SECRETHOST","api_key":"` + weaverKey + `"}`,
		"an empty one": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			m, fs, path := weaverModel(t, body)

			in := m.Web().Integration
			assert.NotEmpty(t, in.WeaverError)
			assert.NotContains(t, in.WeaverError, "SECRET")
			assert.Empty(t, in.WeaverURL)
			assert.Empty(t, fs.conns, "fail closed: no connection")
			var notices []string
			for _, ev := range m.Drain().Events {
				if n, ok := ev.(Notice); ok && n.Err != nil {
					notices = append(notices, n.Err.Error())
				}
			}
			require.Len(t, notices, 1)
			assert.Contains(t, notices[0], "weaver:")
			assert.NotContains(t, notices[0], "SECRET")

			require.Error(t, m.ConnectWeaver(weaverURL, weaverKey), "nothing writes over it")
			require.Error(t, m.DisconnectWeaver())
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, body, string(data), "the file is as it was")
		})
	}
}

func TestReportMemoryWrite_AttributesTheLaunchsSessionAndWorkspace(t *testing.T) {
	m, fs, _ := weaverModel(t, "")
	ws := NewWorkspace(WorkspaceParts{Ctx: &config.WorkspaceContext{Name: "toy", ConfigDir: t.TempDir()}})
	m.SetWorkspacesForTest(ws)
	inst := activeInst(t, m, "fix-it")
	adoptLaunch(t, m, inst, "L1", time.Now())

	m.ReportMemoryWrite("L1", "/mem/dir", "topic.md", "claude")

	require.Len(t, fs.reports, 1)
	assert.Equal(t, fakeReport{"/mem/dir", "topic.md", memsync.Attribution{Workspace: "toy", Session: "fix-it", Agent: "claude"}}, fs.reports[0])
}

func TestReportMemoryWrite_UnknownLaunchStillPokesTheRepository(t *testing.T) {
	m, fs, _ := weaverModel(t, "")

	m.ReportMemoryWrite("nobody", "/mem/dir", "topic.md", "")

	require.Len(t, fs.reports, 1)
	assert.Equal(t, memsync.Attribution{Agent: "claude"}, fs.reports[0].attr)
}

func TestReportMemoryWrite_EmptyAgentIsClaudeAndANamedOneStays(t *testing.T) {
	m, fs, _ := weaverModel(t, "")

	m.ReportMemoryWrite("", "/d", "a.md", "")
	m.ReportMemoryWrite("", "/d", "b.md", "reviewer")

	require.Len(t, fs.reports, 2)
	assert.Equal(t, memsync.AgentClaude, fs.reports[0].attr.Agent)
	assert.Equal(t, "reviewer", fs.reports[1].attr.Agent)
}

func TestReportMemoryWrite_AnUnmanagedDirIsDropped(t *testing.T) {
	m, fs, _ := weaverModel(t, "")
	fs.reportEr = memsync.ErrNotManaged

	assert.NotPanics(t, func() { m.ReportMemoryWrite("", "/d", "a.md", "") })
	assert.Len(t, fs.reports, 1)
	assert.Empty(t, m.Drain().Events, "no notice for it")
}

func TestReportMemoryWrite_NoSyncerIsANoOp(t *testing.T) {
	m := NewForTest(Options{})
	t.Setenv(config.EnvGlobalDir, t.TempDir())

	assert.NotPanics(t, func() { m.ReportMemoryWrite("L1", "/d", "a.md", "claude") })
	require.NoError(t, m.ConnectWeaver(weaverURL, weaverKey), "connecting works with no syncer to tell")
	require.NoError(t, m.DisconnectWeaver())
}
