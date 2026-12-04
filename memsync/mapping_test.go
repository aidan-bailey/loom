package memsync_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
)

func TestMapping_MatchesAcrossRemoteSpellings(t *testing.T) {
	f := newFixture(t)
	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: "https://github.com/Acme/API"})
	for _, remote := range []string{
		"git@GitHub.com:Acme/API.git",
		"https://www.github.com/acme/api/",
		"ssh://git@github.com:22/Acme/API.git",
		"https://user:token@github.com/ACME/api.git",
	} {
		repo := t.TempDir()
		f.setRemotes(repo, "not a remote", remote)
		res := f.s.Launch(memsync.LaunchRequest{RepoPath: repo, Title: title, Wait: memsync.LaunchWait})
		assert.Equal(t, f.dir(), res.Dir, remote)
		assert.Equal(t, repoID, f.pathIndex()[physical(t, repo)], remote)
	}
}

func TestMapping_NoMatchIsUnmappedAndLogged(t *testing.T) {
	f := newFixture(t)
	f.setRemotes(f.repo, "git@github.com:acme/elsewhere.git")
	assert.Equal(t, memsync.LaunchResult{}, f.launch())
	assert.Empty(t, f.pathIndex())
	assert.NoDirExists(t, memsync.RepoDir(f.global, repoID))
	assert.Empty(t, f.requests("GET memories"))
	assert.Empty(t, f.notices.all(), "an unmapped session launches as today, with no warning")
}

func TestMapping_NoRemotesIsUnmapped(t *testing.T) {
	f := newFixture(t)
	f.setRemotes(f.repo)
	assert.Equal(t, memsync.LaunchResult{}, f.launch())
}

func TestMapping_SeveralCandidatesUseTheWorkspaceTiebreak(t *testing.T) {
	f := newFixture(t)
	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: repoURL, NamespaceSlug: "a", LoomWorkspace: "alpha"})
	f.stub.AddRepo(memsync.Repository{ID: otherID, URL: repoURL, NamespaceSlug: "b", LoomWorkspace: wsName})
	res := f.launch()
	assert.Equal(t, f.dirOf(otherID), res.Dir, "the repository registered for this workspace")
	assert.Equal(t, otherID, f.pathIndex()[physical(t, f.repo)])
}

func TestMapping_StillAmbiguousIsUnmapped(t *testing.T) {
	f := newFixture(t)
	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: repoURL, LoomWorkspace: "alpha"})
	f.stub.AddRepo(memsync.Repository{ID: otherID, URL: repoURL, LoomWorkspace: "gamma"})
	assert.Equal(t, memsync.LaunchResult{}, f.launch(), "neither is this workspace's")

	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: repoURL, LoomWorkspace: wsName})
	f.stub.AddRepo(memsync.Repository{ID: otherID, URL: repoURL, LoomWorkspace: wsName})
	f.clock.advance(time.Minute + time.Second)
	assert.Equal(t, memsync.LaunchResult{}, f.launch(), "both are")

	// A launch with no workspace name never tiebreaks on an empty one.
	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: repoURL})
	f.stub.AddRepo(memsync.Repository{ID: otherID, URL: repoURL, LoomWorkspace: "x"})
	f.clock.advance(time.Minute + time.Second)
	assert.Equal(t, memsync.LaunchResult{}, f.s.Launch(memsync.LaunchRequest{RepoPath: f.repo, Title: title, Wait: memsync.LaunchWait}))
	assert.Empty(t, f.pathIndex())
}

func TestMapping_TwoRemotesOnDifferentReposIsUnmapped(t *testing.T) {
	f := newFixture(t)
	f.stub.AddRepo(memsync.Repository{ID: otherID, URL: otherURL, LoomWorkspace: wsName})
	f.setRemotes(f.repo, "git@github.com:acme/api.git", "https://github.com/acme/other.git")
	assert.Equal(t, memsync.LaunchResult{}, f.launch(), "never guess between two repositories")
	assert.Empty(t, f.pathIndex())
}

func TestMapping_ListIsCachedFor60Seconds(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	other := t.TempDir()
	f.setRemotes(other, "https://github.com/acme/api")
	f.clock.advance(30 * time.Second)
	require.NotEmpty(t, f.s.Launch(memsync.LaunchRequest{RepoPath: other, Title: title, Wait: memsync.LaunchWait}).Dir)
	assert.Len(t, f.requests("GET repositories"), 1)

	f.clock.advance(31 * time.Second)
	require.NotEmpty(t, f.launch().Dir)
	assert.Len(t, f.requests("GET repositories"), 2, "a list over 60 s old is fetched again")
}

func TestMapping_ALaterLaunchThatNoLongerMatchesForgetsThePath(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.setRemotes(f.repo, "git@github.com:acme/moved.git")
	f.clock.advance(time.Minute + time.Second)
	assert.Equal(t, memsync.LaunchResult{}, f.launch())
	assert.Empty(t, f.pathIndex())
	assert.Equal(t, memsync.LaunchResult{}, f.s.Launch(f.req(0)))
}

func TestMapping_WeaverDownFallsBackToThePersistedMapping(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.stub.SetDown(true)
	f.clock.advance(time.Minute + time.Second)
	assert.Equal(t, f.dir(), f.launch().Dir)

	never := t.TempDir()
	f.setRemotes(never, "https://github.com/acme/api")
	assert.Equal(t, memsync.LaunchResult{}, f.s.Launch(memsync.LaunchRequest{RepoPath: never, Title: title, Wait: memsync.LaunchWait}),
		"a repository never mapped launches as today")
}
