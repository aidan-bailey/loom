package memsync_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/memsync/weavertest"
)

func TestParseConnection(t *testing.T) {
	c, err := memsync.ParseConnection("http://localhost:8080/", "wvk_abc123")
	require.NoError(t, err)
	assert.Equal(t, memsync.Connection{URL: "http://localhost:8080", APIKey: "wvk_abc123"}, c)

	c, err = memsync.ParseConnection("https://weaver.example.com", "wvk_x")
	require.NoError(t, err)
	assert.Equal(t, "https://weaver.example.com", c.URL)

	for _, tc := range []struct{ url, key string }{
		{"localhost:8080", "wvk_abc"},
		{"ftp://x", "wvk_abc"},
		{"http://x/api/v1", "wvk_abc"},
		{"http://x?a=1", "wvk_abc"},
		{"http://x/?", "wvk_abc"},
		{"http://x#frag", "wvk_abc"},
		{"http://u:p@x", "wvk_abc"},
		{"http:///path", "wvk_abc"},
		{"", "wvk_abc"},
		{"http://hostonly", "abc"},
		{"http://hostonly", "wvk_"},
		{"http://hostonly", ""},
	} {
		_, err := memsync.ParseConnection(tc.url, tc.key)
		require.ErrorIs(t, err, memsync.ErrBadConnection, "%+v", tc)
		for _, secret := range []string{tc.url, tc.key, "wvk_"} {
			if secret != "" {
				assert.NotContains(t, err.Error(), secret, "%+v", tc)
			}
		}
	}
}

func newClient(t *testing.T) (*memsync.Client, *weavertest.Stub) {
	t.Helper()
	s := weavertest.New(t)
	conn, err := memsync.ParseConnection(s.URL(), weavertest.Key)
	require.NoError(t, err)
	return memsync.NewClient(conn, nil), s
}

func TestClient_RepositoriesPagesUntilDone(t *testing.T) {
	c, s := newClient(t)
	s.SetPageSize(2)
	for i := range 5 {
		s.AddRepo(memsync.Repository{ID: fmt.Sprintf("0000000%d", i), URL: fmt.Sprintf("https://github.com/acme/r%d", i),
			NamespaceSlug: "acme", LoomWorkspace: "ws"})
	}
	repos, err := c.Repositories(context.Background())
	require.NoError(t, err)
	require.Len(t, repos, 5)
	assert.Equal(t, "00000004", repos[4].ID)
	assert.Equal(t, "https://github.com/acme/r4", repos[4].URL)
	assert.Equal(t, "acme", repos[4].NamespaceSlug)
	assert.Equal(t, "ws", repos[4].LoomWorkspace)

	pages := 0
	for _, r := range s.Requests() {
		if r.Route == "GET repositories" {
			pages++
		}
	}
	assert.Equal(t, 3, pages)
}

func TestClient_RepositoriesGivesUpAfterFiftyPages(t *testing.T) {
	c, s := newClient(t)
	s.SetPageSize(1)
	for i := range 60 {
		s.AddRepo(memsync.Repository{ID: fmt.Sprintf("%08d", i), URL: "https://x/y"})
	}
	_, err := c.Repositories(context.Background())
	require.Error(t, err, "a truncated list could map a repository wrongly: fail rather than return it")
	assert.Equal(t, memsync.Transient, memsync.Classify(err))
}

func TestClient_MemoriesDecodesTheSetAndTheFlag(t *testing.T) {
	c, s := newClient(t)
	s.AddRepo(memsync.Repository{ID: "abc"})
	s.SetFile("abc", "b.md", "bee")
	s.SetFile("abc", "a/x.md", "ex")

	set, err := c.Memories(context.Background(), "abc")
	require.NoError(t, err)
	require.Len(t, set.Files, 2)
	assert.Equal(t, "a/x.md", set.Files[0].Path, "sorted by path")
	assert.Equal(t, "ex", set.Files[0].Content)
	assert.Equal(t, "b.md", set.Files[1].Path)
	assert.Len(t, set.Files[1].ContentHash, 64)
	assert.Equal(t, "- [a/x](a/x.md)\n- [b](b.md)\n", set.Index)
	require.NotNil(t, set.EverWritten)
	assert.True(t, *set.EverWritten)

	s.AddRepo(memsync.Repository{ID: "empty"})
	set, err = c.Memories(context.Background(), "empty")
	require.NoError(t, err)
	assert.Empty(t, set.Files)
	require.NotNil(t, set.EverWritten)
	assert.False(t, *set.EverWritten)

	s.OmitEverWritten(true)
	set, err = c.Memories(context.Background(), "abc")
	require.NoError(t, err)
	assert.Nil(t, set.EverWritten, "an older Weaver sends no flag")
}

func TestClient_PutSendsContentAndMeta(t *testing.T) {
	c, s := newClient(t)
	s.AddRepo(memsync.Repository{ID: "abc"})
	meta := memsync.Meta{Workspace: "ws", Session: "title", Agent: "claude"}

	require.NoError(t, c.PutFile(context.Background(), "abc", "topic/a-b.md", "hello", meta))
	assert.Equal(t, map[string]string{"topic/a-b.md": "hello"}, s.Files("abc"))
	reqs := s.Requests()
	last := reqs[len(reqs)-1]
	assert.Equal(t, weavertest.Request{Method: "PUT", Route: "PUT file", Path: "topic/a-b.md", Meta: meta}, last)

	// 200 (unchanged) is success too.
	require.NoError(t, c.PutFile(context.Background(), "abc", "topic/a-b.md", "hello", meta))
	// Empty content is content.
	require.NoError(t, c.PutFile(context.Background(), "abc", "e.md", "", memsync.Meta{}))
	assert.Equal(t, "", s.Files("abc")["e.md"])
	assert.Contains(t, s.Files("abc"), "e.md")
}

func TestClient_PutRefusalsAreAPIErrors(t *testing.T) {
	c, s := newClient(t)
	s.AddRepo(memsync.Repository{ID: "abc"})
	s.RefusePath("abc", "bad.md", "memory_content_invalid")

	err := c.PutFile(context.Background(), "abc", "bad.md", "x", memsync.Meta{})
	var ae *memsync.APIError
	require.True(t, errors.As(err, &ae))
	assert.Equal(t, http.StatusBadRequest, ae.Status)
	assert.Equal(t, "memory_content_invalid", ae.Key)
	assert.Equal(t, memsync.Refused, memsync.Classify(err))

	err = c.PutFile(context.Background(), "abc", "MEMORY.md", "x", memsync.Meta{})
	require.True(t, errors.As(err, &ae))
	assert.Equal(t, "memory_index_not_storable", ae.Key)
}

func TestClient_DeleteTreatsNotFoundAsSuccess(t *testing.T) {
	c, s := newClient(t)
	s.AddRepo(memsync.Repository{ID: "abc"})
	s.SetFile("abc", "a.md", "x")

	require.NoError(t, c.DeleteFile(context.Background(), "abc", "a.md", memsync.Meta{Agent: "claude"}))
	assert.Empty(t, s.Files("abc"))
	require.NoError(t, c.DeleteFile(context.Background(), "abc", "a.md", memsync.Meta{}), "already gone: 404 memory_file_not_found")

	// A bare 404 is the repository gone, not a deleted file.
	s.RemoveRepo("abc")
	err := c.DeleteFile(context.Background(), "abc", "a.md", memsync.Meta{})
	require.Error(t, err)
	assert.Equal(t, memsync.RepoGone, memsync.Classify(err))
}

func TestClient_MetaIsCutTo200Bytes(t *testing.T) {
	c, s := newClient(t)
	s.AddRepo(memsync.Repository{ID: "abc"})
	long := strings.Repeat("é", 150)      // 300 bytes, cut to 200
	odd := strings.Repeat("a", 199) + "é" // 201 bytes: a cut at 200 would split the rune

	require.NoError(t, c.PutFile(context.Background(), "abc", "a.md", "x", memsync.Meta{Workspace: long, Session: odd, Agent: "ok"}))
	reqs := s.Requests()
	m := reqs[len(reqs)-1].Meta
	assert.Equal(t, strings.Repeat("é", 100), m.Workspace)
	assert.Equal(t, strings.Repeat("a", 199), m.Session, "cut at a UTF-8 boundary, never inside a rune")
	assert.Equal(t, "ok", m.Agent)
}

func TestClient_DeleteMetaIsCutTo200Bytes(t *testing.T) {
	c, s := newClient(t)
	s.AddRepo(memsync.Repository{ID: "abc"})
	s.SetFile("abc", "a.md", "x")

	require.NoError(t, c.DeleteFile(context.Background(), "abc", "a.md", memsync.Meta{Workspace: strings.Repeat("w", 300), Session: "s"}))
	reqs := s.Requests()
	m := reqs[len(reqs)-1].Meta
	assert.Equal(t, strings.Repeat("w", 200), m.Workspace)
	assert.Equal(t, "s", m.Session)
}

func TestClient_SendsTheBearerAndNeverEchoesIt(t *testing.T) {
	_, s := newClient(t)
	bad, err := memsync.ParseConnection(s.URL(), "wvk_wrong_secret")
	require.NoError(t, err)
	c := memsync.NewClient(bad, nil)

	_, err = c.Repositories(context.Background())
	require.Error(t, err)
	assert.Equal(t, memsync.Unauthorized, memsync.Classify(err))
	assert.NotContains(t, err.Error(), "wvk_")
	assert.NotContains(t, err.Error(), "Bearer")

	good, _ := newClient(t)
	_, err = good.Repositories(context.Background())
	assert.NoError(t, err)

	s.SetUnauthorized(true)
	c2, err := memsync.ParseConnection(s.URL(), weavertest.Key)
	require.NoError(t, err)
	_, err = memsync.NewClient(c2, nil).Repositories(context.Background())
	require.Error(t, err)
	assert.Equal(t, memsync.Unauthorized, memsync.Classify(err))
	assert.NotContains(t, err.Error(), weavertest.Key)
}

func TestClient_DownAndHangAreTransient(t *testing.T) {
	c, s := newClient(t)
	s.SetDown(true)
	_, err := c.Repositories(context.Background())
	require.Error(t, err)
	assert.Equal(t, memsync.Transient, memsync.Classify(err))

	s.SetDown(false)
	s.SetHang(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = c.Repositories(ctx)
	require.Error(t, err)
	assert.Equal(t, memsync.Transient, memsync.Classify(err))
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), s.URL(), "an error never carries the server address")
}

func TestClient_ABareNotFoundIsTheRepositoryGone(t *testing.T) {
	c, _ := newClient(t) // the stub lists no repository "abc"
	_, err := c.Memories(context.Background(), "abc")
	require.Error(t, err)
	assert.Equal(t, memsync.RepoGone, memsync.Classify(err))
}

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want memsync.Outcome
	}{
		{errors.New("connection refused"), memsync.Transient},
		{context.DeadlineExceeded, memsync.Transient},
		{context.Canceled, memsync.Transient},
		{fmt.Errorf("wrap: %w", &memsync.APIError{Status: 503}), memsync.Transient},
		{&memsync.APIError{Status: 500}, memsync.Transient},
		{&memsync.APIError{Status: 429}, memsync.Transient},
		{&memsync.APIError{Status: 401}, memsync.Unauthorized},
		{&memsync.APIError{Status: 404}, memsync.RepoGone},
		{&memsync.APIError{Status: 404, Key: "memory_file_not_found"}, memsync.Refused},
		{&memsync.APIError{Status: 400, Key: "memory_path_invalid"}, memsync.Refused},
		{&memsync.APIError{Status: 400}, memsync.Refused},
		{&memsync.APIError{Status: 403}, memsync.Refused},
		{&memsync.APIError{Status: 409}, memsync.Refused},
	} {
		assert.Equal(t, tc.want, memsync.Classify(tc.err), "%v", tc.err)
	}
}

func TestAPIError_Error(t *testing.T) {
	e := &memsync.APIError{Status: 400, Code: "validation_error", Key: "memory_path_invalid", Message: "bad path"}
	assert.Contains(t, e.Error(), "400")
	assert.Contains(t, e.Error(), "memory_path_invalid")
	assert.Contains(t, e.Error(), "bad path")
}
