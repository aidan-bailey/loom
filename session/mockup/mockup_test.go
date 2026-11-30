package mockup

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// companionPage is what the companion serves: a page with its helper's marker.
const companionPage = `<!DOCTYPE html><html><body><h2>Which layout?</h2><script>window.brainstorm = {send: 0};</script></body></html>`

// brainstormDir makes <tree>/.superpowers/brainstorm/<name> with a
// server-info naming port and a server.pid (neither when port is 0), the
// server-info changed at at, a server-stopped when stopped, and the
// screens, each a second newer than the one before.
func brainstormDir(t *testing.T, tree, name string, port int, stopped bool, at time.Time, screens ...string) {
	t.Helper()
	dir := filepath.Join(tree, ".superpowers", "brainstorm", name)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "state"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "content"), 0o755))
	if port != 0 {
		info := filepath.Join(dir, "state", "server-info")
		require.NoError(t, os.WriteFile(info, []byte(fmt.Sprintf(`{"type":"server-started","port":%d,"host":"127.0.0.1"}`+"\n", port)), 0o644))
		require.NoError(t, os.Chtimes(info, at, at))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "state", "server.pid"), []byte("4242\n"), 0o644))
	}
	if stopped {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "state", "server-stopped"), []byte("{}\n"), 0o644))
	}
	for i, s := range screens {
		p := filepath.Join(dir, "content", s)
		require.NoError(t, os.WriteFile(p, []byte("<h2>"+s+"</h2>"), 0o644))
		mt := at.Add(time.Duration(i+1) * time.Second)
		require.NoError(t, os.Chtimes(p, mt, mt))
	}
}

func TestFind_PicksTheNewestLiveCompanion(t *testing.T) {
	tree := t.TempDir()
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	brainstormDir(t, tree, "1-old", 50001, false, at, "a.html")
	brainstormDir(t, tree, "2-stopped", 50002, true, at.Add(20*time.Minute), "b.html")
	brainstormDir(t, tree, "3-live", 50003, false, at.Add(10*time.Minute), "layout.html", "layout-v2.html")

	c, ok, err := Find(tree)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, 50003, c.Port)
	assert.Equal(t, "layout-v2.html", c.Screen)
	assert.True(t, c.Changed.Equal(at.Add(10*time.Minute+2*time.Second)), "the screen's mtime: %v", c.Changed)
}

func TestFind_NoMockup(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	info := func(tree string) string {
		return filepath.Join(tree, ".superpowers", "brainstorm", "1", "state", "server-info")
	}
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, tree string)
	}{
		{"no brainstorm dir", func(t *testing.T, tree string) {}},
		{"only a stopped companion", func(t *testing.T, tree string) { brainstormDir(t, tree, "1", 50001, true, at, "a.html") }},
		{"no server-info", func(t *testing.T, tree string) { brainstormDir(t, tree, "1", 0, false, at, "a.html") }},
		{"stopped by stop-server.sh: no server.pid", func(t *testing.T, tree string) {
			brainstormDir(t, tree, "1", 50001, false, at, "a.html")
			require.NoError(t, os.Remove(filepath.Join(tree, ".superpowers", "brainstorm", "1", "state", "server.pid")))
		}},
		{"a garbled server-info", func(t *testing.T, tree string) {
			brainstormDir(t, tree, "1", 50001, false, at, "a.html")
			require.NoError(t, os.WriteFile(info(tree), []byte("{port"), 0o644))
		}},
		{"port 0", func(t *testing.T, tree string) {
			brainstormDir(t, tree, "1", 50001, false, at, "a.html")
			require.NoError(t, os.WriteFile(info(tree), []byte(`{"port":0}`), 0o644))
		}},
		{"port 65536", func(t *testing.T, tree string) { brainstormDir(t, tree, "1", 65536, false, at, "a.html") }},
		{"no screens", func(t *testing.T, tree string) { brainstormDir(t, tree, "1", 50001, false, at) }},
		{"the newest screen is a waiting screen", func(t *testing.T, tree string) {
			brainstormDir(t, tree, "1", 50001, false, at, "layout.html", "waiting-2.html")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := t.TempDir()
			tc.build(t, tree)
			_, ok, err := Find(tree)
			assert.NoError(t, err)
			assert.False(t, ok)
		})
	}
	_, ok, err := Find("")
	assert.NoError(t, err)
	assert.False(t, ok, "a session with no worktree has no companion")
}

// serve starts a loopback server answering h and returns its port.
func serve(t *testing.T, h http.HandlerFunc) int {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	return port
}

func TestFetch_ReturnsTheCompanionsPage(t *testing.T) {
	port := serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/", r.URL.Path)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(companionPage))
	})
	got, err := Fetch(context.Background(), port, "")
	require.NoError(t, err)
	assert.Equal(t, companionPage, got)
}

func TestFetch_RefusesWhatIsNotTheCompanion(t *testing.T) {
	old := fetchTimeout
	fetchTimeout = 200 * time.Millisecond
	t.Cleanup(func() { fetchTimeout = old })
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		want string
	}{
		{"no marker", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>another server</html>"))
		}, "is not the brainstorm companion"},
		{"too large", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(companionPage + strings.Repeat("x", maxPageBytes)))
		}, "over 1 MiB"},
		{"not HTML", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"window.brainstorm":1}`))
		}, "not HTML"},
		{"not 200", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", http.StatusNotFound) }, "answered 404"},
		{"a redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://example.com/", http.StatusFound)
		}, "answered 302"},
		{"too slow", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(time.Second)
		}, "does not answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := serve(t, tc.h)
			got, err := Fetch(context.Background(), port, "")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, got)
			assert.NotContains(t, err.Error(), "<html", "the error never carries the body")
		})
	}
}

// TestFetch_NothingListeningIsAnError: a companion killed without its
// shutdown leaves a server-info naming a port nothing serves.
func TestFetch_NothingListeningIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	closed, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	srv.Close()
	_, err = Fetch(context.Background(), closed, "")
	require.ErrorIs(t, err, ErrNotRunning)
	assert.Equal(t, fmt.Sprintf("nothing listens on port %d: the brainstorm companion is not running", closed), err.Error())
}

// setServerInfo rewrites the server-info of <tree>/.superpowers/brainstorm/<name>,
// keeping its mtime, so a test can give it the fields a companion version writes.
func setServerInfo(t *testing.T, tree, name, body string) {
	t.Helper()
	info := filepath.Join(tree, ".superpowers", "brainstorm", name, "state", "server-info")
	st, err := os.Stat(info)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(info, []byte(body+"\n"), 0o600))
	require.NoError(t, os.Chtimes(info, st.ModTime(), st.ModTime()))
}

// A v6+ companion's server-info carries its session key in its url; a
// v5.1.0 one has no url; a url that doesn't parse is no companion.
func TestFind_ReadsTheCompanionsKey(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name, info, key string
		ok              bool
	}{
		{"a keyed url", `{"type":"server-started","port":50001,"url":"http://localhost:50001/?key=k123"}`, "k123", true},
		{"no url", `{"type":"server-started","port":50001}`, "", true},
		{"a url without a key", `{"type":"server-started","port":50001,"url":"http://localhost:50001/"}`, "", true},
		{"a garbled url", `{"type":"server-started","port":50001,"url":"::not a url"}`, "", false},
		{"a garbled query", `{"type":"server-started","port":50001,"url":"http://localhost:50001/?key=%zz"}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := t.TempDir()
			brainstormDir(t, tree, "1", 50001, false, at, "a.html")
			setServerInfo(t, tree, "1", tc.info)
			c, ok, err := Find(tree)
			require.NoError(t, err)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.key, c.Key)
		})
	}
}

// gated answers like a v6+ companion: 403 unless the request carries the
// session key as the cookie brainstorm-key-<port>.
func gated(key, page string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := strings.Cut(r.Host, ":")
		if c, err := r.Cookie("brainstorm-key-" + port); err != nil || c.Value != key {
			http.Error(w, "Session key required", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}
}

func TestFetch_SendsTheKeyAsTheCookie(t *testing.T) {
	port := serve(t, gated("k123", companionPage))
	got, err := Fetch(context.Background(), port, "k123")
	require.NoError(t, err)
	assert.Equal(t, companionPage, got)
}

func TestFetch_WithoutTheKeyIsRefused(t *testing.T) {
	port := serve(t, gated("k123", companionPage))
	got, err := Fetch(context.Background(), port, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "answered 403")
	assert.NotErrorIs(t, err, ErrNotRunning, "a refusal is not a dead companion: its look stays")
	assert.Empty(t, got)
}

// A v5.1.0 companion names no key and is sent no cookie.
func TestFetch_NoKeyNoCookie(t *testing.T) {
	port := serve(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Cookie"))
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(companionPage))
	})
	got, err := Fetch(context.Background(), port, "")
	require.NoError(t, err)
	assert.Equal(t, companionPage, got)
}
