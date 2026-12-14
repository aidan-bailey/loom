package web

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitIn runs git in dir for a fixture, failing the test on an error.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
}

// commitIn writes name into dir and commits it alone.
func commitIn(t *testing.T, dir, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644))
	gitIn(t, dir, "add", name)
	gitIn(t, dir, "commit", "-q", "-m", "add "+name)
}

// gitWorkspace makes the workspace's repository a git repository on main,
// with a bare origin and a branch feat one commit ahead of main, pushed. It
// returns the repository's path.
func gitWorkspace(t *testing.T, env *apiEnv) string {
	t.Helper()
	ws, ok := env.layer.client.Workspace(env.ws)
	require.True(t, ok)
	repo := ws.RepoPath
	require.NotEmpty(t, repo)
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "config", "user.email", "test@example.com")
	gitIn(t, repo, "config", "user.name", "Test")
	commitIn(t, repo, "README.md")
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, filepath.Dir(origin), "init", "-q", "--bare", origin)
	gitIn(t, repo, "remote", "add", "origin", origin)
	gitIn(t, repo, "push", "-q", "origin", "main")
	gitIn(t, repo, "checkout", "-q", "-b", "feat")
	commitIn(t, repo, "feat.txt")
	gitIn(t, repo, "push", "-q", "origin", "feat")
	gitIn(t, repo, "checkout", "-q", "main")
	return repo
}

// recordCreates keeps every spec the layer hands the model's Create.
func recordCreates(env *apiEnv) func() []core.NewInstance {
	var mu sync.Mutex
	var specs []core.NewInstance
	env.rb.mu.Lock()
	env.rb.beforeCreate = func(_ core.WorkspaceID, spec core.NewInstance) {
		mu.Lock()
		defer mu.Unlock()
		specs = append(specs, spec)
	}
	env.rb.mu.Unlock()
	return func() []core.NewInstance {
		mu.Lock()
		defer mu.Unlock()
		return append([]core.NewInstance(nil), specs...)
	}
}

func TestAPI_CreateOnAnExistingBranchHandsTheModelTheBranch(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	gitWorkspace(t, env)
	specs := recordCreates(env)

	status, out := env.created(map[string]any{"workspace": env.ws, "title": "cont", "branch": "feat"})
	require.Equal(t, http.StatusCreated, status, string(out))
	status, out = env.created(map[string]any{"workspace": env.ws, "title": "fresh"})
	require.Equal(t, http.StatusCreated, status, string(out))

	got := specs()
	require.Len(t, got, 2)
	assert.Equal(t, "feat", got[0].Branch)
	assert.Empty(t, got[0].BaseRef, "an existing branch is started as it is")
	assert.Empty(t, got[1].Branch, "no branch cuts a new one")
}

func TestAPI_CreateRefusesABranchItCannotStartOn(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	repo := gitWorkspace(t, env)
	gitIn(t, repo, "branch", "held", "main")
	held := filepath.Join(t.TempDir(), "held")
	gitIn(t, repo, "worktree", "add", "-q", held, "held")
	held, err := filepath.EvalSymlinks(held)
	require.NoError(t, err)
	// div is A on origin and B locally, each missing the other.
	gitIn(t, repo, "checkout", "-q", "-b", "div")
	commitIn(t, repo, "a.txt")
	gitIn(t, repo, "push", "-q", "origin", "div")
	gitIn(t, repo, "reset", "-q", "--hard", "HEAD~1")
	commitIn(t, repo, "b.txt")
	gitIn(t, repo, "checkout", "-q", "main")
	specs := recordCreates(env)

	for _, c := range []struct {
		branch string
		status int
		want   string
	}{
		{"-x", http.StatusBadRequest, "branch: not a valid branch name"},
		{"a..b", http.StatusBadRequest, "branch: not a valid branch name"},
		{"nope", http.StatusBadRequest, "branch: no such branch locally or on origin"},
		{"origin/feat", http.StatusBadRequest, "branch: no such branch locally or on origin"},
		{"main", http.StatusConflict, "branch main is the workspace's base branch"},
		{"held", http.StatusConflict, "branch held is checked out at " + held},
		{"div", http.StatusConflict, "branch div has diverged from origin/div (local "},
	} {
		status, out := env.created(map[string]any{"workspace": env.ws, "title": "x", "branch": c.branch})
		assert.Equal(t, c.status, status, "%s: %s", c.branch, out)
		assert.Contains(t, apiErrorOf(t, out), c.want, c.branch)
	}

	gitIn(t, repo, "remote", "set-url", "origin", "https://user:s3cret@127.0.0.1:1/x.git")
	status, out := env.created(map[string]any{"workspace": env.ws, "title": "x", "branch": "feat"})
	assert.Equal(t, http.StatusBadGateway, status, string(out))
	assert.Equal(t, "branch: the fetch of origin/feat failed (see serve.log)", apiErrorOf(t, out))
	assert.NotContains(t, string(out), "s3cret")

	assert.Empty(t, specs(), "no refused create reached the model")
	assert.Empty(t, env.layer.client.Views(env.ws))
}

func TestIntegrationListener_CreatesASessionOnAnExistingBranch(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver")
	env.layer.reqs.timeout = 10 * time.Second
	gitWorkspace(t, env)
	specs := recordCreates(env)

	status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodPost, "/api/v1/sessions",
		`{"workspace": "toy", "title": "cont", "branch": "feat"}`))

	require.Equal(t, http.StatusCreated, status, string(body))
	got := specs()
	require.Len(t, got, 1)
	assert.Equal(t, "feat", got[0].Branch)
	assert.Equal(t, "weaver", got[0].CreatedBy)
}

func TestAPI_CreateOnABranchInAWorkspaceWithNoRepositoryIs400(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	var global core.WorkspaceView
	for _, w := range env.layer.client.Workspaces() {
		if w.Name == "" {
			global = w
		}
	}
	require.NotZero(t, global.ID)
	require.Empty(t, global.RepoPath, "the global workspace has no repository")

	status, out := env.created(map[string]any{"workspace": global.ID, "title": "x", "branch": "feat"})

	assert.Equal(t, http.StatusBadRequest, status, string(out))
	assert.Equal(t, "branch: the workspace has no repository", apiErrorOf(t, out))
}
