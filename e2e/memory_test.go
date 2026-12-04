//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/devsandbox"
	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/memsync/weavertest"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memoryRepoID is the stub Weaver repository's ID: hex digits and dashes,
// the shape memsync accepts as a path element.
const memoryRepoID = "3f0c1d2e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"

// memoryRemote is what the toy repository's origin is set to. The sandbox's
// own origin is a bare repository on disk, which names no host and so can
// match no Weaver repository (memsync.NormalizeRemote refuses it); git never
// fetches from it in these tests.
const memoryRemote = "https://git.example.test/e2e/toy.git"

// hooksSettings is the part of a session's hooks settings.json the test reads.
type hooksSettings struct {
	AutoMemoryDirectory string `json:"autoMemoryDirectory"`
	Hooks               map[string][]struct {
		Matcher string `json:"matcher"`
	} `json:"hooks"`
}

// settingsOf reads the settings loom passed to the session titled title.
func settingsOf(t *testing.T, sb *devsandbox.Sandbox, title string) hooksSettings {
	t.Helper()
	dir := session.SubagentHooksDir(sb.WorkspaceConfigDir(), title)
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	var s hooksSettings
	require.NoError(t, json.Unmarshal(data, &s))
	return s
}

// requestsOf is the stub's requests to route, in order.
func requestsOf(stub *weavertest.Stub, route string) []weavertest.Request {
	var out []weavertest.Request
	for _, r := range stub.Requests() {
		if r.Route == route {
			out = append(out, r)
		}
	}
	return out
}

// sawRequest reports whether the stub has seen route for path with meta.
func sawRequest(stub *weavertest.Stub, route, path string, meta memsync.Meta) bool {
	for _, r := range requestsOf(stub, route) {
		if r.Path == path && r.Meta == meta {
			return true
		}
	}
	return false
}

// connectWeaver turns the integration API on, mints a token and gives the
// daemon the stub's URL and key the way Weaver does.
func connectWeaver(t *testing.T, sb *devsandbox.Sandbox, stubURL string) {
	t.Helper()
	addr := freeLoopbackAddr(t)
	out, err := runLoom(t, sb, sb.LoomBin(), "integration", "enable", "--listen", addr)
	require.NoError(t, err, out)
	awaitListening(t, addr)

	// The token is the only thing on stdout; the hint goes to stderr.
	tokenCmd := sb.Cmd(sb.LoomBin(), "integration", "token", "add", "weaver")
	raw, err := tokenCmd.Output()
	require.NoError(t, err)
	token := strings.TrimSpace(string(raw))
	require.NotEmpty(t, token)

	body, err := json.Marshal(map[string]string{"url": stubURL, "api_key": weavertest.Key})
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPut, "http://"+addr+"/api/v1/weaver", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

// A session of a repository Weaver holds launches on a managed memory dir
// filled from Weaver, and what is written there reaches Weaver with the
// session and agent: through the PostToolUse hook for the agent's own write,
// through the daemon's poll for a change made outside the agent.
func TestE2E_MemorySyncWithWeaver(t *testing.T) {
	sb := newSandbox(t, "fake-claude")
	gitOut(t, sb.RepoDir(), "remote", "set-url", "origin", memoryRemote)
	origin := strings.TrimSpace(gitOut(t, sb.RepoDir(), "remote", "get-url", "origin"))
	normalized, err := memsync.NormalizeRemote(origin)
	require.NoError(t, err)

	stub := weavertest.New(t)
	stub.AddRepo(memsync.Repository{ID: memoryRepoID, URL: normalized, LoomWorkspace: devsandbox.WorkspaceName})
	stub.SetFile(memoryRepoID, "seed.md", "from weaver\n")

	startLoom(t, sb)
	connectWeaver(t, sb, stub.URL())

	// A mapped launch: the managed dir over Claude's own, the hook, Weaver's files.
	createSession(t, sb, "mem")
	loadedAt := time.Now()
	dir, err := filepath.EvalSymlinks(memsync.RepoDir(sb.GlobalDir(), memoryRepoID))
	require.NoError(t, err)
	s := settingsOf(t, sb, "mem")
	assert.Equal(t, dir, s.AutoMemoryDirectory)
	require.Len(t, s.Hooks["PostToolUse"], 1, "a mapped launch registers the memory hook")
	assert.Equal(t, "Write|Edit", s.Hooks["PostToolUse"][0].Matcher)
	seed, err := os.ReadFile(filepath.Join(dir, "seed.md"))
	require.NoError(t, err)
	assert.Equal(t, "from weaver\n", string(seed))
	assert.FileExists(t, filepath.Join(dir, "MEMORY.md"))

	// The agent's own write reaches Weaver through the hook, as the
	// session's own and as Claude's: only the hook knows both.
	sendToAgent(t, sb, "write "+filepath.Join(dir, "new.md")+" hello")
	hooked := memsync.Meta{Workspace: devsandbox.WorkspaceName, Session: "mem", Agent: memsync.AgentClaude}
	require.Eventually(t, func() bool { return sawRequest(stub, "PUT file", "new.md", hooked) },
		10*time.Second, 200*time.Millisecond, "new.md never reached Weaver attributed to the session; requests: %+v", stub.Requests())
	assert.Equal(t, "hello\n", stub.Files(memoryRepoID)["new.md"])

	// A file written and one removed outside the agent are found by the poll.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "outside.md"), []byte("by hand\n"), 0o600))
	require.NoError(t, os.Remove(filepath.Join(dir, "seed.md")))
	watcher := memsync.Meta{Agent: "loom-watcher"}
	require.Eventually(t, func() bool { return sawRequest(stub, "PUT file", "outside.md", watcher) },
		15*time.Second, 200*time.Millisecond, "outside.md was never pushed by the watcher; requests: %+v", stub.Requests())
	require.Eventually(t, func() bool { return len(requestsOf(stub, "DELETE file")) > 0 },
		15*time.Second, 200*time.Millisecond, "seed.md's removal never reached Weaver; requests: %+v", stub.Requests())
	assert.True(t, sawRequest(stub, "DELETE file", "seed.md", watcher))
	assert.NotContains(t, stub.Files(memoryRepoID), "seed.md")

	// Weaver down: the launch goes ahead on the local copy and says so. The
	// syncer reuses a load for 10 s, so the next one must start after that
	// to ask Weaver at all.
	time.Sleep(time.Until(loadedAt.Add(11 * time.Second)))
	stub.SetDown(true)
	createSession(t, sb, "mem-down")
	require.NoError(t, sb.WaitFor("memory not synced with Weaver (unreachable)", uiTimeout))

	// A repository Weaver no longer shows launches as today: no managed dir,
	// no hook. The launch's load meets a bare 404 (the repository is gone),
	// and a fresh repository list that also lacks it drops the mapping; the
	// cached list alone would still show it.
	stub.SetDown(false)
	stub.RemoveRepo(memoryRepoID)
	createSession(t, sb, "plain")
	plain := settingsOf(t, sb, "plain")
	assert.Empty(t, plain.AutoMemoryDirectory)
	assert.Empty(t, plain.Hooks["PostToolUse"], "an unmapped launch registers no memory hook")

	// Never pushed, in any step above: the generated index, and the echo of
	// what Weaver sent.
	for _, r := range stub.Requests() {
		assert.NotEqual(t, "MEMORY.md", r.Path, "MEMORY.md is never pushed: %+v", r)
		assert.False(t, r.Route == "PUT file" && r.Path == "seed.md", "Weaver's own file is never pushed back: %+v", r)
	}
}
