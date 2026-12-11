package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const webCompanionHTML = `<html><body>Which layout?<script>window.brainstorm = {};</script></body></html>`

// withCompanion runs a companion on loopback and writes its live session
// dir into tree.
func withCompanion(t *testing.T, tree string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(webCompanionHTML))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Port())
	require.NoError(t, err)
	dir := filepath.Join(tree, ".superpowers", "brainstorm", "1-1")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "state"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "content"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state", "server-info"), []byte(fmt.Sprintf(`{"port":%d}`, port)), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state", "server.pid"), []byte("4242\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "content", "layout.html"), []byte("<h2>x</h2>"), 0o644))
}

// TestMockup_ServesThePageSandboxed: the page is HTML a session wrote, so it
// runs under the sandbox policy (an opaque origin, no connections) and is
// never cached.
func TestMockup_ServesThePageSandboxed(t *testing.T) {
	inst, _ := apiWithWorktree(t, "live")
	withCompanion(t, inst.GetWorktreePath())
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/mockup?v=1", env.ids["live"]))
	require.NoError(t, got.err)
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.Equal(t, webCompanionHTML, string(got.body))
	assert.Equal(t, "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' https:; style-src 'unsafe-inline' https:; img-src data: https:; font-src data: https:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'", got.header.Get("Content-Security-Policy"))
	assert.Equal(t, "text/html; charset=utf-8", got.header.Get("Content-Type"))
	assert.Equal(t, "no-store", got.header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", got.header.Get("X-Content-Type-Options"), "guard's other headers stay")
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "mockup", session: env.ids["live"], result: "200 ok"})
}

// TestMockup_ARefusalIsAPageThatSaysWhy: the route is only an iframe's src,
// so a failure is a page in the frame, sandboxed like the mockup.
func TestMockup_ARefusalIsAPageThatSaysWhy(t *testing.T) {
	inst, _ := apiWithWorktree(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/mockup", env.ids["live"]))
	require.NoError(t, got.err)
	assert.Equal(t, http.StatusConflict, got.status)
	assert.Equal(t, mockupCSP, got.header.Get("Content-Security-Policy"))
	assert.Equal(t, "text/html; charset=utf-8", got.header.Get("Content-Type"))
	assert.Contains(t, string(got.body), "read the mockup of live: no brainstorm companion is running in this session&#39;s worktree")
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "mockup", session: env.ids["live"],
		result: "409 read the mockup of live: no brainstorm companion is running in this session's worktree"})
}

func TestMockupErrorPage_EscapesTheMessage(t *testing.T) {
	page := mockupErrorPage(`<script>alert(1)</script>`)
	assert.NotContains(t, page, "<script>alert")
	assert.Contains(t, page, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

// mockupPage makes GET …/mockup/page of the session titled title on the
// integration listener's mux with token, plays the loop's part by running
// the read's job, and returns the answer.
func (e *apiEnv) mockupPage(token, title string) *httptest.ResponseRecorder {
	e.t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		e.layer.integrationMux().ServeHTTP(w, bearerRequest(fmt.Sprintf("/api/v1/sessions/%d/mockup/page", e.ids[title]), token))
		done <- w
	}()
	e.finish(e.heldJob()())
	select {
	case w := <-done:
		return w
	case <-time.After(10 * time.Second):
		e.t.Fatal("the handler never answered")
		return nil
	}
}

// waitMockupScreen waits for the web client's replica to hold screen want
// for the session titled title.
func (e *apiEnv) waitMockupScreen(title, want string) {
	e.t.Helper()
	require.Eventually(e.t, func() bool {
		v, ok := e.layer.client.View(e.ids[title])
		return ok && v.Mockup.Screen == want
	}, 5*time.Second, 10*time.Millisecond, "the session's mockup screen is %q", want)
}

// weaverSessionOnAWorktree is a model whose session "mine", on a worktree of
// its own, was created by the integration token "weaver", and that token.
func weaverSessionOnAWorktree(t *testing.T) (*apiEnv, *session.Instance, string) {
	t.Helper()
	inst, _ := apiWithWorktree(t, "mine")
	inst.SetCreatedBy("weaver")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	token, err := env.connect(t).AddIntegrationToken("weaver")
	require.NoError(t, err)
	return env, inst, token
}

// TestMockupPage_IsThePageAsJSONForTheSessionsCreator: Weaver reads the
// companion's page as JSON, unedited, draws it itself, and the read
// refreshes the session's screen. The HTML is never logged.
func TestMockupPage_IsThePageAsJSONForTheSessionsCreator(t *testing.T) {
	env, inst, token := weaverSessionOnAWorktree(t)
	withCompanion(t, inst.GetWorktreePath())
	info, err := os.Stat(filepath.Join(inst.GetWorktreePath(), ".superpowers", "brainstorm", "1-1", "content", "layout.html"))
	require.NoError(t, err)

	w := env.mockupPage(token, "mine")

	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.NotEqual(t, mockupCSP, w.Header().Get("Content-Security-Policy"), "loom adds no policy to the answer")
	var got map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, map[string]any{
		"screen":  "layout.html",
		"changed": info.ModTime().UTC().Format(time.RFC3339),
		"html":    webCompanionHTML,
	}, got)
	env.waitMockupScreen("mine", "layout.html")
	assert.Contains(t, env.logged(), loggedAction{device: integrationCaller("weaver"), name: "mockup_page", session: env.ids["mine"], result: "200 ok"})
	for _, a := range env.logged() {
		assert.NotContains(t, a.result, "Which layout?", "the page is never logged")
	}
}

// TestMockupPage_NoCompanionIs409AndClearsTheScreen: the model's refusal is
// its 409 with its words, as JSON, and an empty find clears the session's
// screen.
func TestMockupPage_NoCompanionIs409AndClearsTheScreen(t *testing.T) {
	env, inst, token := weaverSessionOnAWorktree(t)
	withCompanion(t, inst.GetWorktreePath())
	require.Equal(t, http.StatusOK, env.mockupPage(token, "mine").Code)
	env.waitMockupScreen("mine", "layout.html")

	require.NoError(t, os.WriteFile(filepath.Join(inst.GetWorktreePath(), ".superpowers", "brainstorm", "1-1", "state", "server-stopped"), nil, 0o644))
	w := env.mockupPage(token, "mine")

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Equal(t, "read the mockup of mine: no brainstorm companion is running in this session's worktree", apiErrorOf(t, w.Body.Bytes()))
	env.waitMockupScreen("mine", "")
}

// TestMockupPage_NoAnswerInTimeIs504: a read the model has not answered
// within the wait is 504 for a token, never a 202.
func TestMockupPage_NoAnswerInTimeIs504(t *testing.T) {
	env, inst, token := weaverSessionOnAWorktree(t)
	withCompanion(t, inst.GetWorktreePath())
	env.layer.reqs.timeout = 100 * time.Millisecond

	w := httptest.NewRecorder()
	env.layer.integrationMux().ServeHTTP(w, bearerRequest(fmt.Sprintf("/api/v1/sessions/%d/mockup/page", env.ids["mine"]), token))

	assert.Equal(t, http.StatusGatewayTimeout, w.Code)
	assert.Equal(t, "loom did not answer in time", apiErrorOf(t, w.Body.Bytes()))
	assert.Len(t, env.loop.JobsForTest(), 1, "the read reached the model, which never ran it")
}
