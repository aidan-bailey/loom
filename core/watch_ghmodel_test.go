package core

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This file works gh's default repository out as gh 2.102.0 does, from the
// remotes, its own records (remote.<name>.gh-resolved) and the hosts it is
// logged in to, so that a test's gh changes its answer only when the real one
// would. The cases below were run against the real one too.

type ghRemote struct{ name, host, slug, mark string }

var ghURLRE = regexp.MustCompile(`^(?:(\w+)://)?(?:[^@/]*@)?([^:/]+)(?::\d+)?[:/]([^:/]+/[^/]+?)(?:\.git)?$`)

// ghRemotes are the remotes gh takes into account, in its order: those on
// github.com or a host it is logged in to, and with one login only that host's,
// if there are any.
func (r *watchRig) ghRemotes() []ghRemote {
	r.t.Helper()
	urls := map[string]string{"origin": r.originURL}
	for _, name := range strings.Fields(gitOut(r.t, r.repo, "remote")) {
		if name != "origin" {
			urls[name] = gitOut(r.t, r.repo, "remote", "get-url", name)
		}
	}
	var remotes, only []ghRemote
	for name, url := range urls {
		m := ghURLRE.FindStringSubmatch(url)
		if m == nil {
			continue
		}
		host := m[2]
		if m[1] == "" || m[1] == "ssh" {
			_, host, _ = strings.Cut(r.sshSays(host), "\nhostname ")
			host, _, _ = strings.Cut(host, "\n")
			if host == "ssh.github.com" {
				host = "github.com"
			}
		}
		rem := ghRemote{name, host, m[3], gitOut(r.t, r.repo, "config", "--default", "", "--get", "remote."+name+".gh-resolved")}
		if host == "github.com" || slices.Contains(r.ghHosts, host) {
			remotes = append(remotes, rem)
		}
		if len(r.ghHosts) == 1 && host == r.ghHosts[0] {
			only = append(only, rem)
		}
	}
	if len(only) > 0 {
		remotes = only
	}
	rank := map[string]int{"upstream": -3, "github": -2, "origin": -1}
	slices.SortFunc(remotes, func(a, b ghRemote) int {
		return cmp.Or(cmp.Compare(rank[a.name], rank[b.name]), cmp.Compare(a.name, b.name))
	})
	return remotes
}

func ghMarked(rem ghRemote) bool { return rem.mark != "" }

// ghModelView is gh repo view for name, "" for its default.
func (r *watchRig) ghModelView(name string) (string, error) {
	if name == "" {
		remotes := r.ghRemotes()
		if len(remotes) == 0 {
			return "", failedCmd(r.t, "none of the git remotes configured for this repository point to a known GitHub host")
		}
		rem := remotes[max(0, slices.IndexFunc(remotes, ghMarked))]
		name = rem.host + "/" + rem.slug
	}
	if host, _, _ := strings.Cut(name, "/"); !slices.Contains(r.ghHosts, host) {
		return "", failedCmd(r.t, "gh is not logged in to "+host)
	}
	return "https://" + cmp.Or(r.repos[name], name) + "\n", nil
}

// ghRun does what command, one a fault names, does to the repository and gh.
func (r *watchRig) ghRun(command string) {
	r.t.Helper()
	unset := func(remotes []ghRemote) {
		if i := slices.IndexFunc(remotes, ghMarked); i >= 0 {
			runGit(r.t, r.repo, "config", "--unset", "remote."+remotes[i].name+".gh-resolved")
		}
	}
	remotes := r.ghRemotes()
	host, login := strings.CutPrefix(command, "gh auth login --hostname ")
	args, git := strings.CutPrefix(command, "git ")
	switch {
	case login:
		if !slices.Contains(r.ghHosts, host) {
			r.ghHosts = append(slices.Clone(r.ghHosts), host)
		}
	case git:
		runGit(r.t, r.repo, strings.Fields(args)...)
	case command == "gh repo set-default --unset":
		unset(remotes)
	case command == "gh repo set-default origin":
		i := slices.IndexFunc(remotes, func(rem ghRemote) bool { return rem.name == "origin" })
		require.GreaterOrEqual(r.t, i, 0, "gh drops origin")
		require.Equal(r.t, remotes[0].host, remotes[i].host, "gh looks every remote up on the first one's host")
		same := slices.IndexFunc(remotes, func(rem ghRemote) bool { return rem.host == remotes[i].host && rem.slug == remotes[i].slug })
		unset(remotes)
		runGit(r.t, r.repo, "config", "remote."+remotes[same].name+".gh-resolved", "base")
	default:
		require.Fail(r.t, "a command no fault should name: "+command)
	}
}

var faultCommandRE = regexp.MustCompile("`([^`]+)`")

// Whatever the remotes, the marks and the logins, the watcher works on origin's
// repository or on none, after every step of the way its fault names, and at the
// end of that it works.
func TestWatchRepo_FollowingTheFaultLeadsToOrigin(t *testing.T) {
	type row struct {
		origin  string
		remotes []string // name, URL, ...
		marked  string   // the remote gh has a record of
		hosts   []string
		// def and named are the two repositories the first fault names, and run
		// and login what it says to do; "" for a match at once.
		def, named, run, login string
		want                   string
	}
	const mine, corp = "github.com/me/fork", "ghe.corp/acme/app"
	hub, both := []string{"github.com"}, []string{"ghe.corp", "github.com"}
	cases := map[string]row{
		"an ordinary fork": {origin: "git@github.com:me/fork.git", remotes: []string{"upstream", "git@github.com:up/loom.git"}, hosts: hub,
			def: "github.com/up/loom", named: "me/fork", run: ownCommand, want: mine},
		"an ordinary fork, by https": {origin: "https://github.com/me/fork", remotes: []string{"upstream", "ssh://git@ssh.github.com:443/up/loom.git"}, marked: "upstream", hosts: hub,
			def: "github.com/up/loom", named: "me/fork", run: ownCommand, want: mine},
		"a fork of a repository on another host": {origin: "https://ghe.corp/acme/app", remotes: []string{"upstream", "https://github.com/up/loom"}, hosts: hub,
			def: "github.com/up/loom", named: corp, run: markOrigin, login: "ghe.corp", want: corp},
		"a fork behind an alias": {origin: "github-work:me/fork", remotes: []string{"upstream", "git@github.com:up/loom.git"}, hosts: hub,
			def: "github.com/up/loom", named: "me/fork", run: markOrigin, want: mine},
		"a fork with one alias for both": {origin: "github-work:me/fork", remotes: []string{"upstream", "github-work:up/loom.git"}, hosts: hub,
			def: "github.com/up/loom", named: "me/fork", run: ownCommand, want: mine},
		"a chosen remote on origin's host beside one elsewhere": {origin: "git@ghe.corp:acme/app.git", hosts: both, marked: "team",
			remotes: []string{"team", "git@ghe.corp:team/app.git", "github", "git@github.com:acme/app.git"},
			def:     "ghe.corp/team/app", named: "acme/app", run: markOrigin, want: corp},
		"a lone alias": {origin: "github-work:me/fork", hosts: hub, want: mine},
		"an alias beside a mirror gh doesn't know": {origin: "github-work:me/fork", remotes: []string{"github", "git@gitlab.com:me/fork.git"}, hosts: hub, want: mine},
		"a mirror gh isn't logged in to":           {origin: "git@ghe.corp:acme/app.git", remotes: []string{"github", "gh-mirror:acme/app"}, hosts: []string{"ghe.corp"}, want: corp},
		"a mirror gh ranks after origin":           {origin: "git@ghe.corp:acme/app.git", remotes: []string{"mirror", "gh-mirror:acme/app"}, hosts: both, want: corp},
	}
	for _, name := range []string{"upstream", "github", "second"} {
		cases["an alias beside the same repository, "+name] = row{origin: "github-work:me/fork", remotes: []string{name, "https://github.com/me/fork"}, marked: name, hosts: hub, want: mine}
		for _, url := range []string{"git@github.com:acme/app.git", "https://github.com/acme/app", "gh-mirror:acme/app"} {
			for _, hosts := range [][]string{hub, both} {
				marked := ""
				if name == "second" {
					marked = name // gh ranks it after origin
				}
				cases["a mirror, "+name+" "+url+", logged in to "+strings.Join(hosts, " and ")] = row{
					origin: "git@ghe.corp:acme/app.git", remotes: []string{name, url}, marked: marked, hosts: hosts,
					def: "github.com/acme/app", named: corp, run: markOrigin, login: "ghe.corp", want: corp}
			}
		}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rig := newRepoRig(t, "", c.origin)
			for _, alias := range []string{"github-work", "gh-mirror"} {
				rig.sshOut[alias] = "host " + alias + "\nhostname github.com\n"
			}
			for i := 0; i < len(c.remotes); i += 2 {
				runGit(t, rig.repo, "remote", "add", c.remotes[i], c.remotes[i+1])
			}
			if c.marked != "" {
				runGit(t, rig.repo, "config", "remote."+c.marked+".gh-resolved", "base")
			}
			rig.ghHosts = c.hosts

			rig.tick()

			if c.run != "" {
				want := "gh's default repository here is " + c.def + ", not origin's " + c.named + ": run " + c.run + " in " + rig.repo
				if c.login != "" {
					want += "; gh must also be logged in to " + c.login + ": `gh auth login --hostname " + c.login + "`"
				}
				fault, why, _ := strings.Cut(rig.assertFaulted(), " (asking gh about ")
				assert.Equal(t, want, fault)
				assert.Equal(t, c.login != "" && !slices.Contains(c.hosts, c.login), why != "", why)
				for _, m := range faultCommandRE.FindAllStringSubmatch(fault, -1) {
					rig.assertFaulted() // a command too many would be bad advice
					rig.ghRun(m[1])
					rig.tick()
					assert.Contains(t, []string{"", c.want}, rig.ws.watch.repo, "after %s", m[1])
					if rig.ws.watch.err == "" {
						break // it needed no login
					}
				}
			}
			rig.assertDecided()
			assert.Equal(t, c.want, rig.ws.watch.repo)
			assert.Equal(t, c.want, rig.memory().Repo)
		})
	}
}
