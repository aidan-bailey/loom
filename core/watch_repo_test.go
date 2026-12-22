package core

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseOrigin(t *testing.T) {
	for _, c := range []struct{ url, host, slug string }{
		{"git@github.com:Me/Fork.git", "", "Me/Fork"},
		{"git@github.com:me/fork", "", "me/fork"},
		{"ssh://git@github.com/me/fork.git", "", "me/fork"},
		{"ssh://git@ssh.example.com:2222/me/fork.git/", "", "me/fork"},
		{"github-work:me/fork", "", "me/fork"},
		{"https://github.com/me/fork", "github.com", "me/fork"},
		{"https://github.com/me/fork.git/", "github.com", "me/fork"},
		{"HTTPS://GitHub.com/Me/Fork", "github.com", "Me/Fork"},
		{"http://ghe.example.com:8080/me/fork", "ghe.example.com", "me/fork"},
		{"https://user:tok@www.github.com:443/me/fork.git", "github.com", "me/fork"},
		{"https://user:tok@github.com/acme", "", ""},
		{"git@github.com:widgets", "", ""},
		{"https://github.com/me/tok@fork", "", ""},
		{"https://github.com/tok@me/fork", "", ""},
		{"/srv/git/fork.git", "", "git/fork"},
		{"../fork", "", "../fork"},
		{"file:///srv/git/fork", "", "git/fork"},
		{"fork", "", ""},
		{"", "", ""},
	} {
		host, slug := parseOrigin(c.url)
		assert.Equal(t, c.host, host, "host of %q", c.url)
		assert.Equal(t, c.slug, slug, "slug of %q", c.url)
	}
}

func TestNetworkRemote(t *testing.T) {
	for url, want := range map[string]bool{
		"ssh://git@github.com/up/loom": true,
		"git://github.com/up/loom":     true,
		"http://github.com/up/loom":    true,
		"https://github.com/up/loom":   true,
		"git@github.com:up/loom.git":   true,
		"github-work:up/loom":          true,
		"/srv/x/y":                     false,
		"../y":                         false,
		"./a:b/c":                      false,
		"y":                            false,
		"file:///srv/x/y":              false,
		"C:/x":                         false,
		"":                             false,
	} {
		assert.Equal(t, want, networkRemote(url), "%q", url)
	}
}

func TestHookRepo_IsOwnerAndNameWithoutTheHost(t *testing.T) {
	assert.Equal(t, "Me/Fork", hookRepo("github.com/Me/Fork"))
	assert.Empty(t, hookRepo(""))
}

// newRepoRig is a watchRig whose repository gh calls def by default ("" for
// origin's own) and whose origin's URL reads origin.
func newRepoRig(t *testing.T, def, origin string) *watchRig {
	t.Helper()
	return newWatchRig(t, watchFiles(watchTestConfig)).named(def, origin)
}

func (r *watchRig) named(def, origin string) *watchRig {
	r.originURL = origin
	if def != "" {
		r.repos[""] = def
	}
	return r
}

// newHookedRig is a newRepoRig with a hook, whose issue 7 has a Ready session
// and an open PR, so that a poll that gets past the check calls the hook
// (hookRuns).
func newHookedRig(t *testing.T, def, origin string) *watchRig {
	t.Helper()
	rig := newWatchRig(t, watchHookFiles(watchNudgingHook)).named(def, origin)
	rig.issues = []string{ghIssueJSON(7, "OPEN")}
	rig.prs = []string{ghPRJSON(40, "OPEN", "loom/heal-7", "bot", 7)}
	rig.addSession("heal 7", 7, session.Ready)
	return rig
}

func (r *watchRig) hookRuns() int {
	r.t.Helper()
	calls, err := os.ReadFile(filepath.Join(r.ws.ctx.ConfigDir, "hook-calls.txt"))
	if os.IsNotExist(err) {
		return 0
	}
	require.NoError(r.t, err)
	return strings.Count(string(calls), "\n")
}

// assertDecided checks that the last tick read and decided.
func (r *watchRig) assertDecided() {
	r.t.Helper()
	assert.Empty(r.t, r.ws.watch.err)
	assert.NotNil(r.t, r.ws.watch.snap)
}

// assertFaulted checks that the last tick decided nothing, read nothing of any
// repository and never asked the hook; it returns the fault.
func (r *watchRig) assertFaulted() string {
	r.t.Helper()
	st := r.ws.watch
	assert.NotEmpty(r.t, st.err)
	assert.Nil(r.t, st.snap)
	assert.Empty(r.t, st.actions)
	assert.Empty(r.t, r.gh.callsTo("pr list"))
	assert.Empty(r.t, r.gh.callsTo("issue "))
	assert.Zero(r.t, r.hookRuns())
	return st.err
}

func TestWatchRepo_AMatchReadsThatRepository(t *testing.T) {
	rig := newHookedRig(t, "github.com/me/fork", "git@github.com:Me/Fork.git")
	rig.addSession("heal 8", 8, session.Paused)
	rig.views[8] = ghIssueJSON(8, "OPEN")

	rig.tick()

	rig.assertDecided()
	assert.Equal(t, 1, rig.hookRuns())
	assert.Equal(t, "github.com/me/fork", rig.ws.watch.repo, "gh's spelling, not origin's")
	require.Len(t, rig.gh.calls, 5, "%v", rig.gh.calls)
	assert.Len(t, rig.gh.callsTo("repo view"), 1, "a match needs one question")
	assert.True(t, strings.HasSuffix(rig.gh.callsTo("api user")[0], "--hostname github.com"))
	for _, c := range rig.gh.calls[2:] {
		assert.True(t, strings.HasSuffix(c, " -R github.com/me/fork"), c)
	}
}

func TestWatchRepo_AnotherDefaultDecidesNothing(t *testing.T) {
	rig := newHookedRig(t, "github.com/up/loom", "git@github.com:me/loom.git")

	rig.tick()

	assert.Equal(t, "gh's default repository here is github.com/up/loom, not origin's me/loom: run `gh repo set-default origin` in "+rig.repo, rig.assertFaulted())
	assert.Equal(t, []string{"repo view --json url --jq .url", "repo view github.com/me/loom --json url --jq .url"}, rig.gh.calls)
	assert.Empty(t, rig.ws.watch.repo, "nothing was read there")
}

func TestWatchRepo_AFailedSecondQuestionIsInTheFault(t *testing.T) {
	rig := newHookedRig(t, "github.com/up/loom", "git@github.com:me/loom.git")
	rig.repoErrs["github.com/me/loom"] = failedCmd(t, "Could not resolve to a Repository")

	rig.tick()

	assert.Equal(t, "gh's default repository here is github.com/up/loom, not origin's me/loom: run `gh repo set-default origin` in "+rig.repo+
		" (asking gh about me/loom failed: gh repo view: exit status 1: Could not resolve to a Repository)", rig.assertFaulted())
}

func TestWatchRepo_ARenameIsNoFault(t *testing.T) {
	rig := newHookedRig(t, "github.com/me/new", "git@github.com:me/old.git")
	rig.repos["github.com/me/old"] = "github.com/me/new"

	rig.tick()

	rig.assertDecided()
	assert.True(t, strings.HasSuffix(rig.gh.callsTo("pr list")[0], " -R github.com/me/new"))
}

func TestWatchRepo_AnotherHostIsAnotherRepository(t *testing.T) {
	rig := newHookedRig(t, "github.com/me/fork", "https://ghe.example.com/me/fork")

	rig.tick()

	assert.Contains(t, rig.assertFaulted(), "is github.com/me/fork, not origin's ghe.example.com/me/fork: ", "the host is all that differs, so it is named")

	rig = newHookedRig(t, "ghe.example.com/me/fork", "https://GHE.example.com/me/fork")
	rig.tick()
	rig.assertDecided()
	assert.True(t, strings.HasSuffix(rig.gh.callsTo("api user")[0], "--hostname ghe.example.com"))
}

func TestWatchRepo_AnSSHOriginMatchesWhateverItsHost(t *testing.T) {
	for _, origin := range []string{"github-work:me/fork", "ssh://git@ssh.github.com:443/Me/Fork.git/"} {
		rig := newHookedRig(t, "github.com/me/fork", origin)

		rig.tick()

		rig.assertDecided()
	}
}

func TestWatchRepo_GhCannotSay(t *testing.T) {
	rig := newHookedRig(t, "", "git@github.com:me/fork.git")
	rig.repoErrs[""] = failedCmd(t, "no git remotes found")

	rig.tick()

	assert.Equal(t, "gh can't say which repository it works on here: run `gh repo set-default origin` in "+rig.repo+
		" (gh repo view: exit status 1: no git remotes found)", rig.assertFaulted())
}

func TestWatchRepo_NoOrigin(t *testing.T) {
	rig := newHookedRig(t, "github.com/me/fork", "")
	rig.originErr = failedCmd(t, "error: No such remote 'origin'")

	rig.tick()

	assert.Equal(t, "origin remote: exit status 1: error: No such remote 'origin'", rig.assertFaulted())
	assert.Empty(t, rig.gh.calls, "with nothing to compare gh's answer to, gh is not asked")
}

func TestWatchRepo_NoFaultQuotesOriginsURL(t *testing.T) {
	path := log.LogFilePath()
	require.NotEmpty(t, path, "the test log")
	prev := slog.LevelError
	for _, l := range []slog.Level{slog.LevelWarn, slog.LevelInfo, slog.LevelDebug} {
		if log.For("watch").Enabled(context.Background(), l) {
			prev = l
		}
	}
	log.SetLevel(slog.LevelDebug)
	t.Cleanup(func() { log.SetLevel(prev) })
	size := func() int64 {
		fi, err := os.Stat(path)
		require.NoError(t, err)
		return fi.Size()
	}
	log.For("watch").Debug("fixture")
	before := size()

	for _, origin := range []string{"https://user:s3cret@github.com/acme", "https://user:s3cret@github.com/me/fork"} {
		for _, another := range []bool{false, true} {
			rig := newHookedRig(t, "github.com/up/fork", origin)
			if !another {
				rig.repoErrs[""] = failedCmd(t, "no git remotes found")
			}

			rig.tick()

			fault := rig.assertFaulted()
			view := rig.m.watchViewOf(rig.ws, rig.ws.watch.actions)
			for _, text := range []string{fault, view.Err} {
				assert.NotContains(t, text, "s3cret")
				assert.NotContains(t, text, "@")
			}
			if strings.HasSuffix(origin, "/acme") {
				assert.Equal(t, "origin's URL does not name an owner/name", fault)
			}
		}
	}

	logged, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := string(logged[before:])
	assert.Contains(t, lines, "poll.failed", "the faults were logged")
	assert.NotContains(t, lines, "s3cret")
	assert.NotContains(t, lines, "@github.com")
}

func TestWatchRepo_AFaultClearsByItself(t *testing.T) {
	rig := newHookedRig(t, "github.com/up/loom", "git@github.com:me/loom.git")
	rig.tick()
	rig.assertFaulted()

	rig.repos[""] = "github.com/me/loom"
	rig.tick()

	rig.assertDecided()
	assert.Equal(t, 1, rig.hookRuns(), "the hook is asked again too")
	assert.Equal(t, "github.com/me/loom", rig.ws.watch.repo)
}
