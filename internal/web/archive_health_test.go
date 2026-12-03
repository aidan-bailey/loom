package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// configureArchiveRoot sets claude_tmp_archive_dir in the global config
// the test's env made, keeping what else it holds.
func configureArchiveRoot(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(os.Getenv(config.EnvGlobalDir), config.ConfigFileName)
	cfg := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		require.NoError(t, json.Unmarshal(data, &cfg))
	case !errors.Is(err, fs.ErrNotExist):
		require.NoError(t, err)
	}
	cfg["claude_tmp_archive_dir"] = root
	data, err = json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

// TestChatsArchive_AFallbackCarriesTheHeader: while the archive dir is
// unavailable the download is the fallback export, marked so a caller can
// tell it is not loom's archive; the real archive, once back, is unmarked.
func TestChatsArchive_AFallbackCarriesTheHeader(t *testing.T) {
	session.ResetArchiveHealthForTest()
	t.Cleanup(session.ResetArchiveHealthForTest)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	inst := apiWithTranscript(t, "talk", talkLines...)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	root := filepath.Join(t.TempDir(), "Expansion", "Loom")
	configureArchiveRoot(t, root) // not mounted: the root is missing
	id := env.ids["talk"]

	fallback := env.archiveAnswer(id, nil)

	require.Equal(t, http.StatusOK, fallback.status, "body: %s", fallback.body)
	assert.Equal(t, "application/zip", fallback.header.Get("Content-Type"))
	assert.Equal(t, "fallback", fallback.header.Get("Loom-Chat-Archive"))
	assert.NotEmpty(t, fallback.body)

	require.NoError(t, os.MkdirAll(root, 0o700))
	real := env.archiveAnswer(id, nil)

	require.Equal(t, http.StatusOK, real.status, "body: %s", real.body)
	assert.Empty(t, real.header.Get("Loom-Chat-Archive"), "the real archive carries no mark")
	assert.Empty(t, real.header.Values("Loom-Chat-Archive"))
}

func TestStream_TheSnapshotCarriesArchiveHealth(t *testing.T) {
	session.ResetArchiveHealthForTest()
	t.Cleanup(session.ResetArchiveHealthForTest)
	e := newStreamEnv(t, streamSession{title: "one", status: session.Running})
	s := e.open(t, e.cookie)
	healthy := s.expect("snapshot")
	assert.Nil(t, unframe[snapshotJSON](t, healthy).Archive)
	assert.Contains(t, string(healthy.Data), `"archive":null`, "healthy is null, not absent")

	session.RecordArchiveFailureForTest("/gone", "the archive dir /gone does not exist (is its drive mounted?)")
	e.loop.TimerTickForTest()
	s.expect("archive")

	got := unframe[snapshotJSON](t, e.open(t, e.cookie).expect("snapshot")).Archive
	require.NotNil(t, got)
	assert.Equal(t, 1, got.Failing)
	assert.Equal(t, "/gone", got.Dir)
	assert.Equal(t, "the archive dir /gone does not exist (is its drive mounted?)", got.Error)
	assert.WithinDuration(t, time.Now(), got.Since, time.Minute)
}

func TestStream_AnArchiveEventOnlyOnAChange(t *testing.T) {
	session.ResetArchiveHealthForTest()
	t.Cleanup(session.ResetArchiveHealthForTest)
	e := newStreamEnv(t, streamSession{title: "one", status: session.Running})
	s := e.open(t, e.cookie)
	s.expect("snapshot")

	session.RecordArchiveFailureForTest("/gone", "the archive dir /gone does not exist (is its drive mounted?)")
	e.loop.TimerTickForTest()
	got := unframe[archiveEventJSON](t, s.expect("archive")).Archive
	require.NotNil(t, got)
	assert.Equal(t, 1, got.Failing)
	assert.Equal(t, "/gone", got.Dir)

	e.loop.TimerTickForTest()
	s.none(300 * time.Millisecond)

	session.ResetArchiveHealthForTest()
	e.loop.TimerTickForTest()
	f := s.expect("archive")
	assert.JSONEq(t, `{"archive": null}`, string(f.Data))
}
