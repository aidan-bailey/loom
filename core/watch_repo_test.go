package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/watch"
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

// The hosts are compared as the URLs write them, letter case, user and port
// aside.
func TestWrittenHost(t *testing.T) {
	for url, want := range map[string]string{
		"git@GHE.corp:acme/app.git":                      "ghe.corp",
		"github-work:me/fork":                            "github-work",
		"git@ssh.github.com:me/fork":                     "github.com",
		"ssh://git@ssh.github.com:443/me/fork":           "github.com",
		"ssh://git@ghe.corp:2222/acme/app":               "ghe.corp",
		"https://user:s3cret@www.GitHub.com:443/me/fork": "github.com",
		"/srv/git/fork.git":                              "",
		"file:///srv/git/fork":                           "",
		"C:/x/y":                                         "",
	} {
		assert.Equal(t, want, writtenHost(url), "%q", url)
	}
}

// markOrigin is what makes origin gh's default when gh's is on another host,
// or may be. Tried with gh 2.102.0 on two hosts: `gh repo set-default origin`
// exits 1 there with "does not correspond to any git remotes" and writes
// nothing, while these two work with no record, one on origin or one on the
// other remote.
const markOrigin = "`gh repo set-default --unset`, then `git config remote.origin.gh-resolved base`,"

// The older fault names what works for its hosts: gh's own command when gh's
// default is on the host origin's URL writes, as in the usual fork
// (TestWatchRepo_AnotherDefaultDecidesNothing has its whole text).
func TestWatchRepo_TheAdviceWorksForOriginsHost(t *testing.T) {
	const own = "`gh repo set-default origin`"
	for _, c := range []struct{ def, origin, named, run string }{
		{"github.com/up/loom", "https://github.com/me/loom", "me/loom", own},
		{"github.com/up/loom", "ssh://git@ssh.github.com:443/me/loom", "me/loom", own},
		{"ghe.corp/up/loom", "git@GHE.corp:me/loom.git", "me/loom", own},
		{"github.com/up/loom", "/srv/me/loom", "me/loom", own},
		{"github.com/up/loom", "git@ghe.corp:me/loom.git", "me/loom", markOrigin},
		{"github.com/up/loom", "https://ghe.corp/me/loom", "me/loom", markOrigin},
		{"github.com/me/loom", "https://ghe.corp/me/loom", "ghe.corp/me/loom", markOrigin},
		{"github.com/up/loom", "github-work:me/loom", "me/loom", markOrigin},
	} {
		rig := newHookedRig(t, c.def, c.origin)

		rig.tick()

		assert.Equal(t, "gh's default repository here is "+c.def+", not origin's "+c.named+": run "+c.run+" in "+rig.repo, rig.assertFaulted(), c.origin)
	}
}

// An ssh origin says no host gh's answer can be held against. A remote of the
// same owner and name on another host may then be the one gh prefers, as it
// does one called github: the watcher works on neither until gh's default is
// origin's, and what it remembers of origin is no move.
func TestWatchRepo_AMirrorOnAnotherHostIsNotOrigin(t *testing.T) {
	const alias = "; if that changes nothing and ghe.corp is an ssh alias, write the same host in both remotes' URLs (`git remote set-url`)"
	for _, mirror := range []struct{ url, names string }{
		{"git@github.com:acme/app.git", "github.com/acme/app"},
		{"https://github.com/Acme/App", "github.com/Acme/App"},
		{"ssh://git@ssh.github.com:443/acme/app", "github.com/acme/app"},
		{"gh-mirror:acme/app", "gh-mirror/acme/app"},
	} {
		for _, recorded := range []string{"", "ghe.corp/acme/app"} {
			t.Run(mirror.url+" recorded="+recorded, func(t *testing.T) {
				rig := newRepoRig(t, "github.com/acme/app", "git@ghe.corp:acme/app.git")
				runGit(t, rig.repo, "remote", "add", "github", mirror.url)
				if recorded != "" {
					rig.remember(recorded)
				}
				before := rig.file()
				want := "gh's default repository here is github.com/acme/app, and nothing shows that it is origin's, whose URL names the host ghe.corp: " +
					"it may be that of github (" + mirror.names + "). Run " + markOrigin + " in " + rig.repo + alias

				rig.tick()
				assert.Equal(t, want, rig.assertFaulted())

				rig.switchOn()
				assert.Equal(t, want, rig.assertFaulted(), "`loom watch on` doesn't make it origin's")
				assert.Equal(t, before, rig.file())
				assert.Empty(t, rig.setAside())
				assert.Empty(t, rig.ws.watch.repo)

				// What the fault's commands leave, and what gh then answers.
				runGit(t, rig.repo, "config", "remote.origin.gh-resolved", "base")
				rig.repos[""] = "ghe.corp/acme/app"
				rig.tick()
				rig.assertDecided()
				assert.Equal(t, "ghe.corp/acme/app", rig.memory().Repo)
				assert.Empty(t, rig.setAside())
			})
		}
	}
}

// The mirror was renamed on its host, so gh's default has a new name, which it
// also gives for origin's name there.
func TestWatchRepo_ARenamedMirrorIsNotOrigin(t *testing.T) {
	rig := newHookedRig(t, "github.com/acme/app2", "git@ghe.corp:acme/app.git")
	rig.repos["github.com/acme/app"] = "github.com/acme/app2"
	runGit(t, rig.repo, "remote", "add", "github", "git@github.com:acme/app.git")

	rig.tick()

	assert.Contains(t, rig.assertFaulted(), "it may be that of github (github.com/acme/app). Run "+markOrigin)

	runGit(t, rig.repo, "remote", "set-url", "github", "git@github.com:acme/app2.git")
	rig.tick()
	assert.Contains(t, rig.assertFaulted(), "it may be that of github (acme/app2). Run "+markOrigin)
}

// An ssh alias of github.com beside another remote: gh's answer can't change,
// so what settles it is gh's record that origin was chosen, or, when the other
// is on the host gh answers with, one host in both URLs.
func TestWatchRepo_AnSSHAliasBesideATwin(t *testing.T) {
	const doubt = "nothing shows that it is origin's, whose URL names the host github-work"

	rig := newHookedRig(t, "github.com/me/fork", "github-work:me/fork")
	runGit(t, rig.repo, "remote", "add", "mirror", "git@gitlab.com:me/fork.git")
	rig.tick()
	assert.Contains(t, rig.assertFaulted(), doubt)
	runGit(t, rig.repo, "config", "remote.mirror.gh-resolved", "base")
	rig.tick()
	assert.Contains(t, rig.assertFaulted(), doubt, "the mirror was chosen, not origin")
	runGit(t, rig.repo, "config", "remote.origin.gh-resolved", "me/other")
	rig.tick()
	assert.Contains(t, rig.assertFaulted(), doubt, "a record on origin that names another repository")
	runGit(t, rig.repo, "config", "remote.origin.gh-resolved", "base")
	rig.tick()
	rig.assertDecided() // gh takes origin's record before the mirror's

	// gh ranks these two before origin, and takes their record first.
	for _, name := range []string{"upstream", "GitHub"} {
		rig = newHookedRig(t, "github.com/me/fork", "github-work:me/fork")
		runGit(t, rig.repo, "remote", "add", name, "home:me/fork")
		runGit(t, rig.repo, "config", "remote."+name+".gh-resolved", "base")
		runGit(t, rig.repo, "config", "remote.origin.gh-resolved", "base")
		rig.tick()
		assert.Contains(t, rig.assertFaulted(), doubt, "only the second command was run")
		runGit(t, rig.repo, "config", "--unset", "remote."+name+".gh-resolved")
		rig.tick()
		rig.assertDecided()
	}

	rig = newHookedRig(t, "github.com/me/fork", "github-work:me/fork")
	runGit(t, rig.repo, "remote", "add", "second", "git@github.com:me/fork.git")
	runGit(t, rig.repo, "config", "remote.origin.gh-resolved", "base")
	rig.tick()
	assert.Contains(t, rig.assertFaulted(), doubt, "a gh that lost origin's host answers with the second's the same way")
	runGit(t, rig.repo, "remote", "set-url", "second", "GitHub-Work:Me/Fork.git")
	rig.tick()
	rig.assertDecided()

	rig = newHookedRig(t, "github.com/me/new", "github-work:me/old")
	rig.repos["github.com/me/old"] = "github.com/me/new"
	runGit(t, rig.repo, "remote", "add", "second", "github-work:me/new")
	rig.ws.insts = nil
	rig.tick()
	rig.assertDecided() // renamed, and both URLs write one host
}

// The other side: gh's default is on the host origin's URL writes, so a remote
// of the same name elsewhere is no doubt about it, nor is one of another name.
func TestWatchRepo_AMirrorIsNoFaultWhenGhIsOnOriginsHost(t *testing.T) {
	for _, c := range []struct{ def, origin, other string }{
		{"github.com/me/fork", "git@github.com:me/fork.git", "git@gitlab.com:me/fork.git"},
		{"github.com/me/fork", "ssh://git@ssh.github.com:443/me/fork", "git@gitlab.com:me/fork.git"},
		{"ghe.corp/me/fork", "git@GHE.corp:me/fork.git", "git@github.com:me/fork.git"},
		{"ghe.corp/me/fork", "https://ghe.corp/me/fork", "git@github.com:me/fork.git"},
		{"github.com/me/fork", "github-work:me/fork", "git@github.com:up/loom.git"},
		{"github.com/me/fork", "github-work:me/fork", "/srv/me/fork"},
		{"github.com/me/fork", "/srv/me/fork.git", "git@github.com:me/fork.git"},
	} {
		rig := newHookedRig(t, c.def, c.origin)
		rig.ws.insts = nil // no session that could be the mirror's
		runGit(t, rig.repo, "remote", "add", "mirror", c.other)

		rig.tick()

		rig.assertDecided()
		assert.Equal(t, c.def, rig.memory().Repo)
	}
}

// A local origin says no host at all, and gh never takes it for its default:
// its renamed repository matches as it does without another remote.
func TestWatchRepo_ALocalOriginHasNoTwins(t *testing.T) {
	rig := newHookedRig(t, "github.com/me/new", "/srv/me/old.git")
	rig.repos["github.com/me/old"] = "github.com/me/new"
	rig.remember("github.com/me/new")
	runGit(t, rig.repo, "remote", "add", "github", "git@github.com:me/new.git")

	rig.tick()

	rig.assertDecided()
	assert.Equal(t, "github.com/me/new", rig.ws.watch.repo)
}

// With the repository recorded, only the search for twins reads the remotes.
func TestWatchRepo_TheTwinsCannotBeRead(t *testing.T) {
	rig := newHookedRig(t, "github.com/me/fork", "github-work:me/fork")
	rig.remember("github.com/me/fork")
	rig.remotesErr = failedCmd(t, "fatal: bad config")

	rig.tick()

	assert.Equal(t, "the repository's other remotes: exit status 1: fatal: bad config", rig.assertFaulted())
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
			for _, text := range []string{fault, view.Err, view.Repo} {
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
	rig.remember("github.com/me/loom")
	rig.tick()
	rig.assertFaulted()

	rig.repos[""] = "github.com/me/loom"
	rig.tick()

	rig.assertDecided()
	assert.Equal(t, 1, rig.hookRuns(), "the hook is asked again too")
	assert.Equal(t, "github.com/me/loom", rig.ws.watch.repo)
}

// A mismatch that finds nothing to say a repository of records none: the next
// match would be told of a move that never was.
func TestWatchRepo_AFirstFaultLeavesNothingBehind(t *testing.T) {
	rig := newRepoRig(t, "github.com/up/loom", "git@github.com:me/loom.git")
	rig.addSession("scratch", 0, session.Paused) // not the watcher's
	rig.tick()
	rig.assertFaulted()
	assert.Empty(t, rig.file(), "watch.json was not written")

	rig.repos[""] = "github.com/me/loom"
	rig.tick()

	rig.assertDecided()
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
	assert.Empty(t, rig.setAside())
}

const (
	fromUp = "the watcher worked on github.com/up/loom until now"
	// repoAfresh, repoSessions and repoAction are a change's faults: with
	// nothing left open, with session heal 12, and with an action in flight.
	repoAfresh   = fromUp + ": it sets that memory aside and starts afresh on github.com/me/loom"
	repoSessions = fromUp + ", and its sessions heal 12 are still open: finish or kill them, and it starts afresh on github.com/me/loom"
	repoAction   = fromUp + ", and an action there is still running: it starts afresh on github.com/me/loom when that ends"
)

// newLoomRig is a rig whose repository is me/loom, for origin and for gh.
func newLoomRig(t *testing.T) *watchRig {
	t.Helper()
	return newRepoRig(t, "github.com/me/loom", "git@github.com:me/loom.git")
}

func (r *watchRig) memPath() string { return filepath.Join(r.ws.ctx.ConfigDir, watch.MemoryFile) }

// remember writes a memory of PR 5 and issue 12 whose repository is repo.
func (r *watchRig) remember(repo string) {
	r.t.Helper()
	mem := watch.Memory{Repo: repo}
	mem.Settle([]int{5})
	mem.SetSeen(12, "h:1")
	require.NoError(r.t, watch.SaveMemory(r.memPath(), mem))
}

// heal12 adds the watcher's own session for issue 12, which is state on the
// repository a poll reads: a decided tick kills it when that is CLOSED.
func (r *watchRig) heal12(state string) *session.Instance {
	r.t.Helper()
	r.views[12] = ghIssueJSON(12, state)
	return r.addSession("heal 12", 12, session.Paused)
}

// file is watch.json's text, "" for none.
func (r *watchRig) file() string {
	r.t.Helper()
	data, err := os.ReadFile(r.memPath())
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(r.t, err)
	return string(data)
}

// memory is watch.json's contents.
func (r *watchRig) memory() watch.Memory {
	r.t.Helper()
	mem, err := watch.LoadMemory(r.memPath())
	require.NoError(r.t, err)
	return mem
}

// setAside lists the memory files of other repositories beside watch.json.
func (r *watchRig) setAside() []string {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(r.ws.ctx.ConfigDir, "watch-*.json"))
	require.NoError(r.t, err)
	return files
}

// switchOn is `loom watch on`, and the poll it starts.
func (r *watchRig) switchOn() {
	r.t.Helper()
	r.m.SetWatch(r.m.wsIDOf(r.ws), true, 1)
	out := r.m.Drain()
	reply := replyTo(out.Events, 1)
	require.NotNil(r.t, reply)
	require.NoError(r.t, reply.Err)
	require.Len(r.t, out.Jobs, 1, "the poll")
	run(r.m, out)
}

// dryRun is `loom watch dry-run`: its error, nil when it answered a plan.
func (r *watchRig) dryRun() error {
	r.t.Helper()
	return r.dryReply().Err
}

func (r *watchRig) dryReply() Reply {
	r.t.Helper()
	r.m.ReadWatch(r.m.wsIDOf(r.ws), true, 9)
	reply := replyTo(run(r.m, r.m.Drain()).Events, 9)
	require.NotNil(r.t, reply)
	return *reply
}

func TestWatchRepoChange_ADryRunNamesTheRepositoryItReadAndRecordsNothing(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("")
	before := rig.file()

	r := rig.dryReply()

	require.NoError(t, r.Err)
	assert.Equal(t, "github.com/me/loom", r.Watch.Repo)
	assert.Equal(t, before, rig.file())
	assert.Empty(t, rig.ws.watch.repo)
}

func TestWatchRepoChange_TheFirstMatchRecordsOrigin(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("")
	rig.heal12("OPEN")

	rig.tick()

	rig.assertDecided()
	mem := rig.memory()
	assert.Equal(t, "github.com/me/loom", mem.Repo)
	assert.True(t, mem.PRs[5].Settled, "and the memory is kept")
	assert.Empty(t, rig.setAside())
}

func TestWatchRepoChange_AnotherRemoteStopsAnUnrecordedWatcher(t *testing.T) {
	const has = "this repository also has the remote upstream (up/loom), and nothing records which one the watcher's memory "
	const say = "run `loom watch on` to say origin (github.com/me/loom)"
	for _, url := range []string{"git@github.com:up/loom.git", "https://github.com/up/loom"} {
		t.Run(url, func(t *testing.T) {
			rig := newLoomRig(t)
			runGit(t, rig.repo, "remote", "add", "upstream", url)
			rig.remember("")
			before := rig.file()
			rig.tick()
			assert.Equal(t, has+"belongs to: "+say, rig.assertFaulted())
			assert.Equal(t, before, rig.file(), "nothing is recorded")

			rig = newLoomRig(t)
			runGit(t, rig.repo, "remote", "add", "upstream", url)
			rig.heal12("OPEN")
			rig.tick()
			assert.Equal(t, has+"and its sessions heal 12 belong to: "+say, rig.assertFaulted())
			assert.Empty(t, rig.file())

			rig = newLoomRig(t)
			runGit(t, rig.repo, "remote", "add", "upstream", url)
			rig.addSession("scratch", 0, session.Paused)
			rig.tick()
			rig.assertDecided()
			assert.Equal(t, "github.com/me/loom", rig.memory().Repo, "with nothing that could be upstream's there is nothing to ask")
		})
	}
}

// A mirror of the same name on another host is another remote too: memory from
// before the watcher recorded its repository may be that one's.
func TestWatchRepoChange_AMirrorOnAnotherHostStopsAnUnrecordedWatcher(t *testing.T) {
	for _, origin := range []string{"git@ghe.corp:acme/app.git", "https://ghe.corp/acme/app"} {
		rig := newRepoRig(t, "ghe.corp/acme/app", origin)
		runGit(t, rig.repo, "remote", "add", "github", "git@github.com:acme/app.git")
		rig.remember("")

		rig.tick()
		assert.Equal(t, "this repository also has the remote github (github.com/acme/app), and nothing records which one the watcher's memory belongs to: "+
			"run `loom watch on` to say origin (ghe.corp/acme/app)", rig.assertFaulted())

		rig.switchOn()
		rig.assertDecided()
		assert.Equal(t, "ghe.corp/acme/app", rig.memory().Repo)
	}
}

// The answer is about the repository the question named. gh's default moves to
// the mirror before the poll it starts.
func TestWatchRepoChange_AnAnswerAboutOriginIsNotOneAboutItsMirror(t *testing.T) {
	rig := newRepoRig(t, "ghe.corp/acme/app", "git@ghe.corp:acme/app.git")
	runGit(t, rig.repo, "remote", "add", "github", "git@github.com:acme/app.git")
	rig.remember("")
	rig.tick()
	require.Contains(t, rig.assertFaulted(), "to say origin (ghe.corp/acme/app)")

	rig.repos[""] = "github.com/acme/app"
	rig.switchOn()

	assert.Contains(t, rig.assertFaulted(), "nothing shows that it is origin's")
	assert.Empty(t, rig.ws.watch.confirm)
}

func TestWatchRepoChange_EveryOtherRemoteIsNamed(t *testing.T) {
	rig := newLoomRig(t)
	runGit(t, rig.repo, "remote", "add", "backup", "https://user:s3cret@backup.example.com/loom")
	runGit(t, rig.repo, "remote", "add", "upstream", "git@github.com:up/loom.git")
	rig.remember("")

	rig.tick()

	fault := rig.assertFaulted()
	assert.Contains(t, fault, "also has the remotes backup, upstream (up/loom), and", "a remote whose URL names no owner/name is still another one")
	assert.NotContains(t, fault, "s3cret")
}

// A session that appears while the poll runs is judged as one that was there.
func TestWatchRepoChange_ASessionThatAppearsMidPollStopsAnUnrecordedWatcher(t *testing.T) {
	rig := newLoomRig(t)
	runGit(t, rig.repo, "remote", "add", "upstream", "git@github.com:up/loom.git")
	rig.m.watchFor(rig.ws).polling = true
	res := rig.job()
	inst := rig.heal12("CLOSED")

	rig.m.Deliver(res)

	assert.Contains(t, rig.ws.watch.err, "its sessions heal 12 belong to")
	assert.Equal(t, session.Paused, inst.GetStatus())
	assert.Empty(t, rig.file())
}

func TestWatchRepoChange_ALocalOrSameNamedRemoteDoesNotCount(t *testing.T) {
	for _, url := range []string{"/srv/x/y", "https://github.com/Me/Loom.git"} {
		rig := newLoomRig(t)
		runGit(t, rig.repo, "remote", "add", "second", url)
		rig.remember("")

		rig.tick()

		rig.assertDecided()
	}
}

func TestWatchRepoChange_SwitchingOnConfirmsOrigin(t *testing.T) {
	rig := newLoomRig(t)
	runGit(t, rig.repo, "remote", "add", "upstream", "git@github.com:up/loom.git")
	rig.remember("")

	rig.tick()
	fault := rig.assertFaulted()
	assert.ErrorContains(t, rig.dryRun(), fault, "a dry run answers nothing for the owner")
	rig.switchOn()

	rig.assertDecided()
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
	assert.True(t, rig.memory().PRs[5].Settled, "origin's memory now, so it is kept")
	assert.Empty(t, rig.ws.watch.confirm, "an answer is used once")
}

func TestWatchRepoChange_SwitchingOnUnaskedConfirmsNothing(t *testing.T) {
	rig := newLoomRig(t)
	off := false
	rig.ws.cfg.Mutate(func(c *config.Config) { c.Watch = &off })
	runGit(t, rig.repo, "remote", "add", "upstream", "git@github.com:up/loom.git")
	rig.remember("")
	inst := rig.heal12("CLOSED")
	before := rig.file()

	rig.switchOn()

	rig.assertFaulted()
	assert.Equal(t, session.Paused, inst.GetStatus(), "origin's issue 12 is closed, but the session may be upstream's")
	assert.Equal(t, before, rig.file())

	rig.switchOn()

	rig.assertDecided()
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
	assert.Equal(t, session.Deleting, inst.GetStatus(), "the owner said it is origin's")
}

// `loom watch on` answers what the last tick asked, not what an earlier one did.
func TestWatchRepoChange_ATickThatAsksNothingWithdrawsTheQuestion(t *testing.T) {
	for name, fail := range map[string]func(rig *watchRig) (mend func()){
		"its check failed": func(rig *watchRig) func() {
			rig.repoErrs[""] = failedCmd(rig.t, "no git remotes found")
			return func() { delete(rig.repoErrs, "") }
		},
		"it ended before the check": func(rig *watchRig) func() {
			git := rig.gh.git
			rig.gh.git = func(argv string) (string, bool, error) {
				if strings.Contains(argv, " ls-tree ") {
					return "", true, failedCmd(rig.t, "fatal: bad object")
				}
				return git(argv)
			}
			return func() { rig.gh.git = git }
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLoomRig(t)
			runGit(t, rig.repo, "remote", "add", "upstream", "git@github.com:up/loom.git")
			rig.remember("")
			rig.tick()
			require.Contains(t, rig.assertFaulted(), "loom watch on")
			mend := fail(rig)
			rig.tick()
			require.NotContains(t, rig.assertFaulted(), "loom watch on")
			mend()

			rig.switchOn()

			assert.Contains(t, rig.assertFaulted(), "loom watch on", "it is asked again")
			assert.Empty(t, rig.memory().Repo)
		})
	}
}

func TestWatchRepoChange_ConfirmingDoesNotSkipOpenSessions(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("github.com/up/loom")
	rig.repoErrs["github.com/up/loom"] = failedCmd(t, "Could not resolve to a Repository")
	inst := rig.heal12("CLOSED")
	rig.tick()
	require.Contains(t, rig.assertFaulted(), "gh can't say whether")

	rig.switchOn()

	assert.Equal(t, repoSessions, rig.assertFaulted())
	assert.Equal(t, session.Paused, inst.GetStatus())
	assert.Equal(t, "github.com/up/loom", rig.memory().Repo)

	rig.switchOn() // it asked nothing new, so this answers nothing and takes nothing back
	assert.Equal(t, repoSessions, rig.assertFaulted())

	rig.ws.insts = nil
	rig.tick()
	assert.Equal(t, repoAfresh, rig.assertFaulted())
	rig.tick()
	rig.assertDecided()
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
}

// An answer is about one repository: when gh's default moves on, it is void.
func TestWatchRepoChange_AnAnswerDoesNotOutliveItsRepository(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("github.com/up/loom")
	rig.repoErrs["github.com/up/loom"] = failedCmd(t, "Could not resolve to a Repository")
	rig.heal12("OPEN")
	rig.tick()
	rig.switchOn()
	require.Equal(t, "github.com/me/loom", rig.ws.watch.confirm)

	rig.originURL, rig.repos[""] = "git@github.com:me/other.git", "github.com/me/other"
	rig.tick()

	assert.Contains(t, rig.assertFaulted(), "whether github.com/me/other is the same", "the new one is asked about")
	assert.Empty(t, rig.ws.watch.confirm)
}

func TestWatchRepoChange_TheOtherRemotesCannotBeRead(t *testing.T) {
	rig := newLoomRig(t)
	rig.remotesErr = failedCmd(t, "fatal: bad config")
	rig.remember("")
	before := rig.file()

	rig.tick()

	assert.Equal(t, "the repository's other remotes: exit status 1: fatal: bad config", rig.assertFaulted(), "a failed read is never no other remotes")
	assert.Equal(t, before, rig.file())
}

func TestWatchRepoChange_AMismatchRecordsWhereTheMemoryCameFrom(t *testing.T) {
	rig := newRepoRig(t, "github.com/up/loom", "git@github.com:me/loom.git")
	require.NoError(t, os.WriteFile(rig.memPath(), []byte(`{"version":1,"prs":{"5":{"settled":true}},"issues":{"12":{"seen":"h:1"}},"future":[1]}`), 0o600))

	rig.tick()

	rig.assertFaulted()
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(rig.file()), &got))
	assert.Equal(t, map[string]any{
		"version": 1.0, "repo": "github.com/up/loom", "future": []any{1.0},
		"prs":    map[string]any{"5": map[string]any{"settled": true}},
		"issues": map[string]any{"12": map[string]any{"seen": "h:1"}},
	}, got)
	assert.Empty(t, rig.ws.watch.repo, "the watcher still reads no repository")

	rig = newRepoRig(t, "github.com/up/loom", "git@github.com:me/loom.git")
	rig.heal12("OPEN")
	rig.tick()
	rig.assertFaulted()
	assert.Equal(t, "github.com/up/loom", rig.memory().Repo, "an open session came from there too")
}

func TestWatchRepoChange_AMismatchLeavesARecordedNameAlone(t *testing.T) {
	rig := newRepoRig(t, "github.com/up/loom", "git@github.com:me/fork.git")
	rig.remember("github.com/me/fork")
	before := rig.file()

	rig.tick()

	rig.assertFaulted()
	assert.Equal(t, before, rig.file())
}

func TestWatchRepoChange_AChangeWaitsForOpenSessions(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("github.com/up/loom")
	inst := rig.heal12("CLOSED")
	before := rig.file()

	rig.tick()

	assert.Equal(t, repoSessions, rig.assertFaulted())
	assert.Equal(t, session.Paused, inst.GetStatus(), "nothing was killed")
	assert.Equal(t, before, rig.file())
	assert.Empty(t, rig.setAside())
	assert.True(t, rig.ws.watch.mem.PRs[5].Settled)
}

func TestWatchRepoChange_AChangeWaitsForActionsInFlight(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("github.com/up/loom")
	before := rig.file()
	st := rig.m.watchFor(rig.ws)
	st.inFlight["close-pr:5"] = true

	rig.tick()

	assert.Equal(t, repoAction, rig.assertFaulted())
	assert.Equal(t, before, rig.file())
	assert.Empty(t, rig.setAside())

	delete(st.inFlight, "close-pr:5")
	rig.tick()
	assert.Equal(t, repoAfresh, rig.assertFaulted())
	assert.Len(t, rig.setAside(), 1)
}

func TestWatchRepoChange_AChangeStartsAfresh(t *testing.T) {
	rig := newRepoRig(t, "github.com/up/loom", "git@github.com:up/loom.git")
	rig.remember("")
	rig.issues = []string{ghIssueJSON(7, "OPEN")}
	rig.tick()
	rig.assertDecided()
	st := rig.ws.watch
	require.Equal(t, "bot", st.viewer)
	st.inFlight = map[string]bool{} // issue 7's start has ended
	st.actErrs = map[int]string{12: "kill: busy"}
	old := rig.file()

	rig.originURL, rig.repos[""] = "git@github.com:me/loom.git", "github.com/me/loom"
	rig.gh.calls = nil
	rig.m.gate(gateWatch).last = time.Now()
	rig.tick()

	assert.Equal(t, repoAfresh, rig.assertFaulted())
	aside := rig.setAside()
	require.Len(t, aside, 1)
	assert.Contains(t, filepath.Base(aside[0]), "watch-up-loom-")
	kept, err := os.ReadFile(aside[0])
	require.NoError(t, err)
	assert.Equal(t, old, string(kept), "the old memory, byte for byte")
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
	assert.True(t, rig.memory().Empty())
	assert.True(t, st.mem.Empty())
	assert.Empty(t, st.viewer, "another host may have another login")
	assert.Empty(t, st.actErrs)
	assert.Empty(t, st.repo)
	assert.Equal(t, "github.com/me/loom", rig.m.watchViewOf(rig.ws, nil).Repo)

	rig.m.Drain()
	require.True(t, rig.m.maybeWatch(), "the next poll is due at once")
	run(rig.m, rig.m.Drain())
	rig.assertDecided()
	assert.Equal(t, "github.com/me/loom", st.repo)
	assert.Len(t, rig.gh.callsTo("api user"), 1, "the login is asked for again")
	assert.Len(t, rig.setAside(), 1)
}

// The model holds more than watch.json after a save that failed.
func TestWatchRepoChange_WhatASaveLostIsSetAsideToo(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("github.com/up/loom")
	st := rig.m.watchFor(rig.ws)
	st.inFlight["escalate:12"] = true
	rig.tick()
	require.Equal(t, repoAction, rig.assertFaulted())
	st.mem.Settle([]int{9})
	delete(st.inFlight, "escalate:12")

	rig.tick()

	assert.Equal(t, repoAfresh, rig.assertFaulted())
	aside := rig.setAside()
	require.Len(t, aside, 1)
	kept, err := watch.LoadMemory(aside[0])
	require.NoError(t, err)
	assert.True(t, kept.PRs[5].Settled)
	assert.True(t, kept.PRs[9].Settled)
	assert.Equal(t, "github.com/up/loom", kept.Repo)
}

// When the fresh memory can't be saved after the old one was set aside, the
// old one goes back; when that fails too, the fault says where it is.
func TestWatchRepoChange_AFailedFreshSavePutsTheOldMemoryBack(t *testing.T) {
	for name, stuck := range map[string]bool{"it goes back": false, "it can't go back": true} {
		t.Run(name, func(t *testing.T) {
			rig := newLoomRig(t)
			rig.remember("github.com/up/loom")
			before := rig.file()
			var aside []string
			saveWatchMemory = func(path string, mem watch.Memory) error {
				if mem.Repo != "github.com/me/loom" {
					return watch.SaveMemory(path, mem)
				}
				aside = rig.setAside()
				assert.Empty(t, rig.file(), "the old memory is out of the way")
				if stuck {
					require.NoError(t, os.Mkdir(path, 0o700)) // no file can be renamed over it
				}
				return errors.New("disk full")
			}
			t.Cleanup(func() { saveWatchMemory = watch.SaveMemory })

			rig.tick()

			require.Len(t, aside, 1)
			st := rig.ws.watch
			fault := rig.assertFaulted()
			assert.Contains(t, fault, "start the watcher's memory afresh: disk full")
			assert.NotContains(t, fault, "\n", "status prints one line")
			assert.Equal(t, fault, st.repoFault)
			assert.Equal(t, "github.com/up/loom", st.mem.Repo, "the model keeps the old memory")
			assert.True(t, st.mem.PRs[5].Settled)
			if stuck {
				assert.Contains(t, fault, "; the old memory stays in "+aside[0]+": ")
				assert.Equal(t, aside, rig.setAside())
				return
			}
			assert.Equal(t, before, rig.file())
			assert.Empty(t, rig.setAside())

			saveWatchMemory = watch.SaveMemory
			rig.tick()
			assert.Equal(t, repoAfresh, rig.assertFaulted())
			assert.Len(t, rig.setAside(), 1)
		})
	}
}

func TestWatchRepoChange_AnEmptyMemoryIsNotSetAside(t *testing.T) {
	rig := newLoomRig(t)
	require.NoError(t, os.WriteFile(rig.memPath(), []byte(`{"version":1,"repo":"github.com/up/loom","prs":{},"issues":{},"future":[1]}`), 0o600))

	rig.tick()

	assert.Equal(t, repoAfresh, rig.assertFaulted())
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
	assert.Empty(t, rig.setAside())
	assert.Contains(t, rig.file(), "future", "a newer loom's key stays")
	rig.tick()
	rig.assertDecided()
}

func TestWatchRepoChange_ARenameOnlyUpdatesTheName(t *testing.T) {
	rig := newRepoRig(t, "github.com/me/new", "git@github.com:me/old.git")
	rig.repos["github.com/me/old"] = "github.com/me/new"
	rig.remember("github.com/me/old")
	rig.heal12("OPEN")

	rig.tick()

	rig.assertDecided()
	mem := rig.memory()
	assert.Equal(t, "github.com/me/new", mem.Repo)
	assert.True(t, mem.PRs[5].Settled)
	assert.Empty(t, rig.setAside())
}

func TestWatchRepoChange_AnUnansweredOldNameWaits(t *testing.T) {
	rig := newLoomRig(t)
	rig.remember("github.com/up/loom")
	rig.repoErrs["github.com/up/loom"] = failedCmd(t, "Could not resolve to a Repository")
	before := rig.file()

	rig.tick()

	assert.Equal(t, fromUp+", and gh can't say whether github.com/me/loom is the same repository under a new name: "+
		"gh repo view: exit status 1: Could not resolve to a Repository; run `loom watch on` to go on with github.com/me/loom", rig.assertFaulted())
	assert.Equal(t, before, rig.file())
	assert.Empty(t, rig.setAside())

	rig.switchOn()
	assert.Equal(t, repoAfresh, rig.assertFaulted())
	assert.Len(t, rig.setAside(), 1)
	rig.tick()
	rig.assertDecided()
}

// dryConfirm is what a dry run says instead of "run `loom watch on` to": that
// answers only a question the watcher has asked, and a dry run asks none.
const dryConfirm = "switch the watcher on, then run `loom watch on` once more when `loom watch status` asks, to "

// What the dry run of a switched-off watcher says to do works, step by step.
func TestWatchRepoChange_ADryRunsAdviceConfirmsOrigin(t *testing.T) {
	rig := newLoomRig(t)
	off := false
	rig.ws.cfg.Mutate(func(c *config.Config) { c.Watch = &off })
	runGit(t, rig.repo, "remote", "add", "upstream", "git@github.com:up/loom.git")
	rig.remember("")
	require.ErrorContains(t, rig.dryRun(), dryConfirm+"say origin (github.com/me/loom)")

	rig.switchOn()
	assert.Contains(t, rig.assertFaulted(), "run `loom watch on` to say origin (github.com/me/loom)", "status asks")
	rig.switchOn()

	rig.assertDecided()
	assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
}

// A dry run says what the next tick would say, and changes neither the file
// nor the model.
func TestWatchRepoChange_ADryRunChangesNothing(t *testing.T) {
	noName := func(rig *watchRig) {
		rig.repoErrs["github.com/up/loom"] = failedCmd(rig.t, "Could not resolve to a Repository")
	}
	for name, prepare := range map[string]func(rig *watchRig){
		"another default":     func(rig *watchRig) { rig.repos[""] = "github.com/up/loom"; rig.remember("") },
		"gh can't say":        func(rig *watchRig) { rig.repoErrs[""] = failedCmd(rig.t, "no git remotes found"); rig.remember("") },
		"no origin":           func(rig *watchRig) { rig.originErr = failedCmd(rig.t, "no such remote"); rig.remember("") },
		"another remote":      func(rig *watchRig) { runGit(rig.t, rig.repo, "remote", "add", "up", "a.b:up/loom"); rig.remember("") },
		"no remotes":          func(rig *watchRig) { rig.remotesErr = failedCmd(rig.t, "fatal: bad config"); rig.remember("") },
		"an open session":     func(rig *watchRig) { rig.heal12("CLOSED"); rig.remember("github.com/up/loom") },
		"an action in flight": func(rig *watchRig) { rig.m.watchFor(rig.ws).inFlight["x"] = true; rig.remember("github.com/up/loom") },
		"an unanswered name":  func(rig *watchRig) { noName(rig); rig.remember("github.com/up/loom") },
		"a change":            func(rig *watchRig) { rig.remember("github.com/up/loom") },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLoomRig(t)
			prepare(rig)
			st := rig.m.watchFor(rig.ws)
			state, file := *st, rig.file()

			err := rig.dryRun()

			require.ErrorIs(t, err, ErrRefused)
			assert.Equal(t, file, rig.file())
			assert.Empty(t, rig.setAside())
			assert.Equal(t, state, *st)

			rig.tick()
			fault := rig.assertFaulted()
			if name == "another remote" || name == "an unanswered name" {
				// The tick asks, and then once is enough.
				require.Contains(t, fault, "run `loom watch on` to ")
				assert.ErrorContains(t, rig.dryRun(), "dry run: "+fault)
				fault = strings.Replace(fault, "run `loom watch on` to ", dryConfirm, 1)
			}
			assert.ErrorContains(t, err, "dry run: "+fault, "the tick's own fault")
		})
	}
}

func TestWatchRepoChange_AFailedWriteLeavesTheOldState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	for name, recorded := range map[string]string{"recording": "", "starting afresh": "github.com/up/loom"} {
		t.Run(name, func(t *testing.T) {
			rig := newLoomRig(t)
			rig.repoErrs[""] = failedCmd(t, "no git remotes found")
			rig.remember(recorded)
			rig.tick() // makes the checkout, which the config dir must allow
			rig.assertFaulted()
			delete(rig.repoErrs, "")
			before := rig.file()
			dir := rig.ws.ctx.ConfigDir
			require.NoError(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

			rig.tick()

			st := rig.ws.watch
			assert.Contains(t, st.err, "permission denied")
			assert.Nil(t, st.snap, "it decides nothing on a repository it could not record")
			assert.Empty(t, st.repo)
			assert.Equal(t, st.err, st.repoFault)
			assert.Equal(t, recorded, st.mem.Repo)
			assert.True(t, st.mem.PRs[5].Settled)
			assert.Equal(t, before, rig.file())

			require.NoError(t, os.Chmod(dir, 0o700))
			rig.tick()
			assert.Equal(t, "github.com/me/loom", rig.memory().Repo)
		})
	}
}

// A start's hook may run for minutes. What it was decided for must still be
// what the watcher works on when it returns.
func TestWatchRepoChange_AStartReturnsAfterAFault(t *testing.T) {
	withMod(t)
	rename := func(rig *watchRig) {
		rig.repos[""], rig.repos["github.com/me/loom"] = "github.com/me/new", "github.com/me/new"
	}
	for _, c := range []struct {
		name string
		// meanwhile happens while the start's job is out, then a poll runs.
		meanwhile func(rig *watchRig)
		stale     bool
	}{
		{"with no fault between", func(*watchRig) {}, false},
		{"after another default", func(rig *watchRig) { rig.repos[""] = "github.com/up/loom" }, true},
		{"after a check that failed", func(rig *watchRig) { rig.repoErrs[""] = failedCmd(rig.t, "no git remotes found") }, true},
		{"after a rename", rename, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newLoomRig(t)
			rig.issues = []string{ghIssueJSON(7, "OPEN")}
			rig.tick()
			rig.assertDecided()
			jobs := rig.m.Drain().Jobs
			require.Len(t, jobs, 1, "the start")
			res := jobs[0]()
			c.meanwhile(rig)
			rig.tick()

			rig.m.Deliver(res)

			st := rig.ws.watch
			if !c.stale {
				assert.Len(t, rig.ws.insts, 1, "%v", st.actErrs)
				return
			}
			assert.Empty(t, rig.ws.insts, "no session is created")
			why := st.err
			if why == "" {
				why = "it was decided for github.com/me/loom, and the watcher works on github.com/me/new now"
			}
			assert.Equal(t, "start: nothing was started: "+why, st.actErrs[7])
		})
	}
}

func TestWatchRepoChange_AStaleResumeIsNoResumeFailure(t *testing.T) {
	for name, stale := range map[string]bool{"with no fault between": false, "after another default": true} {
		t.Run(name, func(t *testing.T) {
			rig := newLoomRig(t)
			rig.issues = []string{ghIssueJSON(7, "OPEN")}
			// No session: the PR is resumed, on a branch origin doesn't have.
			rig.prs = []string{ghPRJSON(40, "OPEN", "loom/heal-7", "bot", 7)}
			rig.tick()
			rig.assertDecided()
			jobs := rig.m.Drain().Jobs
			require.Len(t, jobs, 1, "the resume")
			res := jobs[0]()
			if stale {
				rig.repos[""] = "github.com/up/loom"
				rig.tick()
			}

			rig.m.Deliver(res)

			st := rig.ws.watch
			assert.Equal(t, !stale, st.mem.PRs[40].ResumeFailed != nil)
			assert.NotEmpty(t, st.actErrs[7])
		})
	}
}
