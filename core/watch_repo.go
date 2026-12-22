package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/session/github"
)

// The watcher's repository: gh picks one for a directory by its own rules, in
// a fork the upstream project, and the watcher's sessions run plain gh. So a
// poll reads and decides only when that default is origin's repository, and
// every gh command then names it.

// watchGitTimeout bounds each plain git read of the remotes.
const watchGitTimeout = 10 * time.Second

// repoVerdict is what a poll's check of its repository found. Only repoOK
// lets the round read, decide and act.
type repoVerdict int

const (
	// repoUnchecked: the poll ended before the check had an answer
	// (watchResult.err says why).
	repoUnchecked repoVerdict = iota
	// repoOK: gh's default is origin's repository.
	repoOK
	// repoElsewhere: gh's default is another repository than origin's.
	repoElsewhere
)

// repoCheck is the check as the poll job returns it; watchResult.repo holds
// gh's answer.
type repoCheck struct {
	verdict repoVerdict
	// origin is how a fault names origin's repository (repoElsewhere).
	origin string
	// why is what gh said when it could not answer a second question.
	why string
}

// parseOrigin reads a remote's URL: the last two parts of its path, without a
// trailing slash or ".git", and its host when the URL is http(s) (an ssh host
// may be an alias, which only gh resolves), without user, port and a leading
// "www.". Both are "" when the path has fewer than two parts, or an "@" in
// them, which could be a token. The result is for comparing with gh's answer
// and for asking gh about, never for acting on: a local path gives an
// invented name.
func parseOrigin(url string) (host, slug string) {
	path := url
	switch scheme, rest, ok := strings.Cut(url, "://"); {
	case ok && strings.EqualFold(scheme, "file"):
		path = rest
	case ok:
		var authority string
		authority, path, _ = strings.Cut(rest, "/")
		if strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "http") {
			host = webHost(authority)
		}
	case networkRemote(url):
		_, path, _ = strings.Cut(url, ":")
	}
	path = strings.TrimSuffix(strings.TrimRight(path, "/"), ".git")
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	if len(parts) < 2 {
		return "", ""
	}
	slug = strings.Join(parts[len(parts)-2:], "/")
	if strings.Contains(slug, "@") {
		return "", ""
	}
	return host, slug
}

// webHost is an http(s) URL's authority as a bare host name: lower case,
// without user, port and a leading "www.".
func webHost(authority string) string {
	host := authority[strings.LastIndex(authority, "@")+1:]
	if i := strings.LastIndex(host, ":"); i > strings.LastIndex(host, "]") {
		host = host[:i]
	}
	return strings.TrimPrefix(strings.ToLower(host), "www.")
}

// networkRemote reports whether a remote's URL reaches a network host: any
// scheme but file://, or the scp form (host:path). A local path is not one,
// nor is a Windows drive's.
func networkRemote(url string) bool {
	if scheme, _, ok := strings.Cut(url, "://"); ok && strings.EqualFold(scheme, "file") {
		return false
	}
	colon, slash := strings.Index(url, ":"), strings.Index(url, "/")
	return colon > 1 && (slash < 0 || colon < slash)
}

// hookRepo is repo (HOST/OWNER/NAME) as the hook is given it: owner/name.
func hookRepo(repo string) string {
	_, slug, _ := strings.Cut(repo, "/")
	return slug
}

// gitRemote runs one `git remote` read in the repository. A failure carries
// git's own words.
func (p *watchPoll) gitRemote(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), watchGitTimeout)
	defer cancel()
	out, err := p.r.Output(internalexec.GitCommand(ctx, p.rq.repo, append([]string{"remote"}, args...)...))
	if err != nil {
		return "", internalexec.WithStderr(err)
	}
	return string(out), nil
}

// readOrigin reads what origin's URL names, on every poll: the owner may
// repoint it. No fault quotes the URL, which can hold a token.
func (p *watchPoll) readOrigin() error {
	url, err := p.gitRemote("get-url", "origin")
	if err != nil {
		return fmt.Errorf("origin remote: %w", err)
	}
	p.originHost, p.originSlug = parseOrigin(strings.TrimSpace(url))
	if p.originSlug == "" {
		return errors.New("origin's URL does not name an owner/name")
	}
	return nil
}

// checkRepo asks gh which repository it works on and compares it with
// origin's, ignoring case. When they differ it asks gh about origin's own
// name too, since a renamed repository answers with its new one.
func (p *watchPoll) checkRepo(ctx context.Context) error {
	repo, err := github.DefaultRepo(ctx, p.rq.repo, "", p.r)
	if err != nil {
		return fmt.Errorf("gh can't say which repository it works on here: run `gh repo set-default origin` in %s (%w)", p.rq.repo, err)
	}
	p.res.repo = repo
	c := &p.res.check
	host, slug, _ := strings.Cut(repo, "/")
	sameSlug := strings.EqualFold(slug, p.originSlug)
	if sameSlug && (p.originHost == "" || strings.EqualFold(host, p.originHost)) {
		c.verdict = repoOK
		return nil
	}
	named := cmp.Or(p.originHost, host) + "/" + p.originSlug
	switch now, err := github.DefaultRepo(ctx, p.rq.repo, named, p.r); {
	case err != nil:
		c.why = err.Error()
	case strings.EqualFold(now, repo):
		c.verdict = repoOK
		return nil
	}
	c.verdict, c.origin = repoElsewhere, p.originSlug
	if sameSlug {
		c.origin = named // only the host tells the two apart
	}
	return nil
}

// watchRepoFault is why the round of res decides nothing, by its check's
// verdict; "" for repoOK.
func watchRepoFault(res watchResult) string {
	switch c := res.check; c.verdict {
	case repoOK:
		return ""
	case repoElsewhere:
		fault := fmt.Sprintf("gh's default repository here is %s, not origin's %s: run `gh repo set-default origin` in %s", res.repo, c.origin, res.ws.ctx.RepoPath)
		if c.why != "" {
			fault += fmt.Sprintf(" (asking gh about %s failed: %s)", c.origin, c.why)
		}
		return fault
	}
	return "the poll did not check which repository gh works on"
}
