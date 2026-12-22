package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/watch"
)

// The watcher's repository: gh picks one for a directory by its own rules, in
// a fork the upstream project, and the watcher's sessions run plain gh. So a
// poll reads and decides only when that default is origin's repository, and
// every gh command then names it.
//
// The memory and the sessions know issues by number alone, so they belong to
// one repository, which memory records (watch.Memory.Repo). A poll that finds
// another one there, or none and more than one it could be, decides nothing
// either. The job (checkRepo) only reads; the loop judges its answer against
// the sessions as they are now (judgeWatchRepo) and does every write
// (settleWatchRepo).

// watchGitTimeout bounds each plain git read of the remotes.
const watchGitTimeout = 10 * time.Second

// repoVerdict is what a poll's check of its repository found. Only repoOK
// lets the round read, decide and act.
type repoVerdict int

const (
	// repoUnchecked: the poll ended before the check had an answer
	// (watchResult.err says why).
	repoUnchecked repoVerdict = iota
	// repoOK: gh's default is origin's repository, and the memory is its own.
	repoOK
	// repoElsewhere: gh's default is another repository than origin's, or may
	// be one of the same owner and name on another host (repoCheck.twins).
	repoElsewhere
	// repoUnsure: gh's default is origin's, but nothing shows whether the
	// memory is: the owner confirms it with `loom watch on`.
	repoUnsure
	// repoChanged: gh's default is origin's, and the memory is another
	// repository's.
	repoChanged
)

// repoCheck is the check as the poll job returns it; watchResult.repo holds
// gh's answer.
type repoCheck struct {
	verdict repoVerdict
	// failed is set when the check itself could not be made (repoUnchecked):
	// origin, gh or git did not answer.
	failed bool
	// origin is how a fault names origin's repository (repoElsewhere).
	origin string
	// originHost is the host in origin's URL (writtenHost), and twins are the
	// remotes that make gh's default doubtful: origin's owner and name on
	// another host, worded for a fault (repoElsewhere).
	originHost string
	twins      []string
	// why is what gh said when it could not answer a second question.
	why string
	// recorded is the repository memory names, "" for none.
	recorded string
	// others are the repository's other remotes on a network host, worded for
	// a fault. Read only while memory names no repository.
	others []string
	// unasked is set on the loop for a dry run whose question the watcher has
	// not put itself: `loom watch on` answers only one it has (SetWatch).
	unasked bool
	// sessions and waits are set on the loop: whether one of the watcher's own
	// sessions is open, and whether a changed repository's start afresh waits,
	// for those or for an action in flight.
	sessions, waits bool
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

// writtenHost is the host a remote's URL names, as written: an ssh one may be
// an alias. It is lower case, without user, port and a leading "www.", with
// ssh.github.com, where GitHub takes ssh on port 443, as github.com, and "" for
// a URL that reaches no network host.
func writtenHost(url string) string {
	if !networkRemote(url) {
		return ""
	}
	authority, _, _ := strings.Cut(url, ":")
	if _, rest, ok := strings.Cut(url, "://"); ok {
		authority, _, _ = strings.Cut(rest, "/")
	}
	if host := webHost(authority); host != "ssh.github.com" {
		return host
	}
	return "github.com"
}

// hookRepo is repo (HOST/OWNER/NAME) as the hook is given it: owner/name.
func hookRepo(repo string) string {
	_, slug, _ := strings.Cut(repo, "/")
	return slug
}

// gitRead runs one plain git read in the repository. A failure carries git's
// own words.
func (p *watchPoll) gitRead(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), watchGitTimeout)
	defer cancel()
	out, err := p.r.Output(internalexec.GitCommand(ctx, p.rq.repo, args...))
	if err != nil {
		return "", internalexec.WithStderr(err)
	}
	return string(out), nil
}

// repoFailed marks err as a check that could not be made.
func (p *watchPoll) repoFailed(err error) error {
	p.res.check = repoCheck{failed: true}
	return err
}

// readOrigin reads what origin's URL names, on every poll: the owner may
// repoint it. No fault quotes the URL, which can hold a token.
func (p *watchPoll) readOrigin() error {
	url, err := p.gitRead("remote", "get-url", "origin")
	if err != nil {
		return p.repoFailed(fmt.Errorf("origin remote: %w", err))
	}
	url = strings.TrimSpace(url)
	p.originHost, p.originSlug = parseOrigin(url)
	p.originWritten = writtenHost(url)
	if p.originSlug == "" {
		return p.repoFailed(errors.New("origin's URL does not name an owner/name"))
	}
	return nil
}

// checkRepo asks gh which repository it works on and compares it with
// origin's, ignoring case. When they differ it asks gh about origin's own
// name too, since a renamed repository answers with its new one. An ssh origin
// says no host to compare, so on a match its twins are looked for (twinsOf);
// without any, checkMemory has the last word.
func (p *watchPoll) checkRepo(ctx context.Context) error {
	repo, err := github.DefaultRepo(ctx, p.rq.repo, "", p.r)
	if err != nil {
		return p.repoFailed(fmt.Errorf("gh can't say which repository it works on here: run `gh repo set-default origin` in %s (%w)", p.rq.repo, err))
	}
	p.res.repo = repo
	c := &p.res.check
	c.originHost = p.originWritten
	host, slug, _ := strings.Cut(repo, "/")
	sameSlug := strings.EqualFold(slug, p.originSlug)
	if !sameSlug || (p.originHost != "" && !strings.EqualFold(host, p.originHost)) {
		named := cmp.Or(p.originHost, host) + "/" + p.originSlug
		now, err := github.DefaultRepo(ctx, p.rq.repo, named, p.r)
		if err != nil || !strings.EqualFold(now, repo) {
			c.verdict, c.origin = repoElsewhere, p.originSlug
			if sameSlug {
				c.origin = named // only the host tells the two apart
			}
			if err != nil {
				c.why = err.Error()
			}
			return nil
		}
	}
	twins, err := p.twinsOf(host, slug)
	switch {
	case err != nil:
		return p.repoFailed(fmt.Errorf("the repository's other remotes: %w", err))
	case len(twins) > 0:
		c.verdict, c.twins = repoElsewhere, describeRemotes(twins)
		return nil
	}
	return p.checkMemory(ctx)
}

// twinsOf lists the remotes gh's default (host, slug) may be instead of
// origin, whose owner and name it has: those with them, or with the default's,
// on another host than origin's. There are none to fear when origin's URL names
// the default's own host. Otherwise that host may be an ssh alias of the
// default's, or another one whose mirror gh prefers. A remote on the default's
// own host leaves that open; with none there, gh's record that origin was
// chosen (ghChoseOrigin) settles it. An origin on no network host has none: gh
// never takes it for the default, so no choice could settle it.
func (p *watchPoll) twinsOf(host, slug string) ([]otherRemote, error) {
	if p.originWritten == "" || strings.EqualFold(host, p.originWritten) {
		return nil, nil
	}
	others, err := p.otherRemotes()
	if err != nil {
		return nil, err
	}
	var twins []otherRemote
	onDefaultsHost := false
	for _, r := range others {
		if r.host != p.originWritten && (strings.EqualFold(r.slug, p.originSlug) || strings.EqualFold(r.slug, slug)) {
			twins = append(twins, r)
			onDefaultsHost = onDefaultsHost || strings.EqualFold(r.host, host)
		}
	}
	if len(twins) > 0 && !onDefaultsHost && p.ghChoseOrigin() {
		return nil, nil
	}
	return twins, nil
}

// ghChoseOrigin reports whether gh's record of a chosen default
// (remote.<name>.gh-resolved) makes origin the one: `gh repo set-default`
// writes it, or the owner does where that can't (chooseOrigin). gh takes the
// first remote with a record, and upstream and github before origin, so one of
// those with a record overrules origin's. A read that fails counts as no
// record: git exits 1 when there is none.
func (p *watchPoll) ghChoseOrigin() bool {
	out, err := p.gitRead("config", "--get-regexp", `^remote\..*\.gh-resolved$`)
	if err != nil {
		return false
	}
	chosen := false
	for _, line := range strings.Split(out, "\n") {
		key, value, _ := strings.Cut(line, " ")
		name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".gh-resolved")
		switch {
		case name == "origin":
			chosen = value == "base"
		case strings.EqualFold(name, "upstream") || strings.EqualFold(name, "github"):
			return false
		}
	}
	return chosen
}

// checkMemory settles whose the memory is, once gh's default is origin's
// repository. A recorded name gh now gives that same answer for is a rename.
// With none recorded, memory or an own session beside another remote could
// belong to either, as everything did before the watcher recorded one. The
// name the owner confirmed answers both that and an old name gh can't answer
// for, and nothing else.
func (p *watchPoll) checkMemory(ctx context.Context) error {
	c := &p.res.check
	recorded, empty := p.rq.recorded, p.rq.memEmpty
	if p.res.mem != nil {
		recorded, empty = p.res.mem.Repo, p.res.mem.Empty()
	}
	confirmed := strings.EqualFold(p.rq.confirm, p.res.repo)
	c.verdict, c.recorded = repoOK, recorded
	switch {
	case strings.EqualFold(recorded, p.res.repo) || (recorded == "" && confirmed):
		return nil
	case recorded == "":
		others, err := p.otherRemotes()
		if err != nil {
			return p.repoFailed(fmt.Errorf("the repository's other remotes: %w", err))
		}
		c.others = describeRemotes(others)
		if len(others) > 0 && (!empty || len(watchOwnTitles(p.rq.sessions, p.res.tmpl)) > 0) {
			c.verdict = repoUnsure
		}
		return nil
	}
	switch now, err := github.DefaultRepo(ctx, p.rq.repo, recorded, p.r); {
	case err != nil && !confirmed:
		c.verdict, c.why = repoUnsure, err.Error()
	case err != nil || !strings.EqualFold(now, p.res.repo):
		c.verdict = repoChanged
	}
	return nil
}

// otherRemote is a remote besides origin: what its URL names, the host as
// writtenHost has it and "" for a slug it doesn't name.
type otherRemote struct {
	name, host, slug string
	// twin: the owner and name are origin's, so only the host differs.
	twin bool
}

// describeRemotes words remotes for a fault: "remote (owner/name)", a twin's with
// its host.
func describeRemotes(remotes []otherRemote) []string {
	var names []string
	for _, r := range remotes {
		switch {
		case r.twin:
			names = append(names, r.name+" ("+r.host+"/"+r.slug+")")
		case r.slug != "":
			names = append(names, r.name+" ("+r.slug+")")
		default:
			names = append(names, r.name)
		}
	}
	return names
}

// otherRemotes lists the remotes besides origin that fetch from a network host
// and name another repository than it does: another owner/name, or the same on
// another host as the two URLs write it. An origin on no network host has none
// to compare.
func (p *watchPoll) otherRemotes() ([]otherRemote, error) {
	out, err := p.gitRead("remote", "-v")
	if err != nil {
		return nil, err
	}
	var others []otherRemote
	for _, line := range strings.Split(out, "\n") {
		name, rest, _ := strings.Cut(line, "\t")
		end := strings.LastIndex(rest, " (fetch)")
		if name == "origin" || end < 0 {
			continue
		}
		url := rest[:end]
		if !networkRemote(url) {
			continue
		}
		_, slug := parseOrigin(url)
		r := otherRemote{name: name, host: writtenHost(url), slug: slug, twin: strings.EqualFold(slug, p.originSlug)}
		if r.twin && (p.originWritten == "" || r.host == p.originWritten) {
			continue
		}
		others = append(others, r)
	}
	return others, nil
}

// watchOwnTitles are the titles of the watcher's own sessions among sessions.
func watchOwnTitles(sessions []watch.Session, tmpl watch.TitleTemplate) []string {
	var titles []string
	for _, s := range sessions {
		if watch.OwnSession(s, tmpl) {
			titles = append(titles, s.Title)
		}
	}
	return titles
}

// judgeWatchRepo ends the round of res in a fault unless its check says it may
// act on its repository: nothing of one was read, so without the fault the
// round would decide on an empty snapshot and look healthy. It judges on the
// loop, from the workspace's sessions as they are now, and writes nothing.
func (m *Model) judgeWatchRepo(res *watchResult) {
	c := &res.check
	if c.verdict == repoUnchecked {
		if res.err == "" {
			res.err = "the poll did not check which repository gh works on"
		}
		return
	}
	own := watchOwnTitles(m.watchSessions(res.ws), res.tmpl)
	if c.verdict == repoOK && len(c.others) > 0 && len(own) > 0 {
		c.verdict = repoUnsure // a session that appeared while the poll ran
	}
	busy := res.ws.watch != nil && len(res.ws.watch.inFlight) > 0
	c.unasked = res.dry && (res.ws.watch == nil || res.ws.watch.asked != res.repo)
	c.sessions = len(own) > 0
	c.waits = c.sessions || busy
	if c.verdict != repoOK {
		res.err = watchRepoFault(*res, own, busy)
	}
}

// chooseOrigin is what the owner runs to make origin gh's default. gh's own
// command looks every remote up on the host of the one it ranks first, so it
// fails, writing nothing, when origin is on another host (gh 2.102.0). The record
// it would have written works; gh takes an older one on upstream or github
// before it, so that goes first.
func chooseOrigin(repo, originHost string) string {
	host, _, _ := strings.Cut(repo, "/")
	if originHost == "" || strings.EqualFold(host, originHost) {
		return "`gh repo set-default origin`"
	}
	return "`gh repo set-default --unset`, then `git config remote.origin.gh-resolved base`,"
}

// watchRepoFault is why the round of res decides nothing, by its check's
// verdict: own are the titles of the watcher's own sessions, busy whether an
// action is in flight.
func watchRepoFault(res watchResult, own []string, busy bool) string {
	c := res.check
	confirm := "run `loom watch on`"
	if c.unasked {
		confirm = "switch the watcher on, then run `loom watch on` once more when `loom watch status` asks,"
	}
	switch {
	case c.verdict == repoElsewhere && len(c.twins) > 0:
		return fmt.Sprintf("gh's default repository here is %s, and nothing shows that it is origin's, whose URL names the host %s: it may be that of %s. "+
			"Run %s in %s; if that changes nothing and %s is an ssh alias, write the same host in both remotes' URLs (`git remote set-url`)",
			res.repo, c.originHost, strings.Join(c.twins, " or "), chooseOrigin(res.repo, c.originHost), res.ws.ctx.RepoPath, c.originHost)
	case c.verdict == repoElsewhere:
		fault := fmt.Sprintf("gh's default repository here is %s, not origin's %s: run %s in %s", res.repo, c.origin, chooseOrigin(res.repo, c.originHost), res.ws.ctx.RepoPath)
		if c.why != "" {
			fault += fmt.Sprintf(" (asking gh about %s failed: %s)", c.origin, c.why)
		}
		return fault
	case c.verdict == repoUnsure && c.recorded == "":
		remotes := "remote"
		if len(c.others) > 1 {
			remotes = "remotes"
		}
		whose := "the watcher's memory belongs"
		if len(own) > 0 {
			whose = "the watcher's memory and its sessions " + strings.Join(own, ", ") + " belong"
		}
		return fmt.Sprintf("this repository also has the %s %s, and nothing records which one %s to: %s to say origin (%s)",
			remotes, strings.Join(c.others, ", "), whose, confirm, res.repo)
	case c.verdict == repoUnsure:
		return fmt.Sprintf("the watcher worked on %s until now, and gh can't say whether %s is the same repository under a new name: %s; %s to go on with %s",
			c.recorded, res.repo, c.why, confirm, res.repo)
	case len(own) > 0:
		return fmt.Sprintf("the watcher worked on %s until now, and its sessions %s are still open: finish or kill them, and it starts afresh on %s",
			c.recorded, strings.Join(own, ", "), res.repo)
	case busy:
		return fmt.Sprintf("the watcher worked on %s until now, and an action there is still running: it starts afresh on %s when that ends", c.recorded, res.repo)
	}
	return fmt.Sprintf("the watcher worked on %s until now: it sets that memory aside and starts afresh on %s", c.recorded, res.repo)
}

// settleWatchRepo carries out what the check of a kept round found, on the
// loop, and returns the round's fault: res.err, or the write's that failed,
// which leaves the old state. A matching repository is recorded, or its new
// name is; a mismatch with none recorded records gh's answer, which is where
// the memory and the open sessions came from, unless there are neither; a
// changed one starts afresh once nothing is left open. st.repo is set by a
// matching round only. A question put to the owner is remembered until the
// next round, so that `loom watch on` answers the one on show and no other
// (SetWatch); the answer holds until memory carries that name or gh gives
// another.
func (m *Model) settleWatchRepo(st *watchState, res watchResult) string {
	c, fault := res.check, res.err
	st.asked = ""
	if c.verdict == repoUnchecked {
		if c.failed {
			st.repoFault = fault
		}
		return fault
	}
	var err error
	switch {
	case c.verdict == repoOK:
		if err = recordWatchRepo(st, res.repo); err == nil {
			st.repo = res.repo
		}
	case c.verdict == repoElsewhere && st.mem.Repo == "" && (!st.mem.Empty() || c.sessions):
		err = recordWatchRepo(st, res.repo)
	case c.verdict == repoChanged && !c.waits:
		err = m.restartWatch(st, res.repo)
	}
	if err != nil {
		fault = err.Error()
	}
	st.repoFault = ""
	if c.verdict != repoOK || err != nil {
		st.repoFault = fault
	}
	if c.verdict == repoUnsure {
		st.asked = res.repo
	}
	if strings.EqualFold(st.mem.Repo, st.confirm) || !strings.EqualFold(res.repo, st.confirm) {
		st.confirm = ""
	}
	return fault
}

// recordWatchRepo writes repo into memory as the repository it is of.
func recordWatchRepo(st *watchState, repo string) error {
	if st.mem.Repo == repo {
		return nil
	}
	mem := st.mem
	mem.Repo = repo
	if err := watch.SaveMemory(st.memPath, mem); err != nil {
		return fmt.Errorf("record the watcher's repository: %w", err)
	}
	log.For("watch").Info("repo.recorded", "repo", repo, "was", st.mem.Repo)
	st.mem = mem
	return nil
}

// saveWatchMemory is watch.SaveMemory; tests make one of restartWatch's saves
// fail.
var saveWatchMemory = watch.SaveMemory

// restartWatch starts the watcher afresh on repo: the memory of the old
// repository becomes a file of its own (an empty one just changes its name),
// and what was read there is dropped. The next poll is due at once. The old
// memory is saved first, since the model can hold more than its file after a
// save that failed; when the fresh one can't be saved, the old file goes back.
func (m *Model) restartWatch(st *watchState, repo string) error {
	fresh, aside := st.mem, ""
	if !fresh.Empty() {
		err := saveWatchMemory(st.memPath, st.mem)
		if err != nil {
			return fmt.Errorf("save the watcher's memory of %s: %w", st.mem.Repo, err)
		}
		if aside, err = watch.SetAsideMemory(st.memPath, st.mem.Repo, time.Now()); err != nil {
			return err
		}
		fresh = watch.Memory{}
	}
	fresh.Repo = repo
	if err := saveWatchMemory(st.memPath, fresh); err != nil {
		err = fmt.Errorf("start the watcher's memory afresh: %w", err)
		if aside == "" {
			return err
		}
		if back := os.Rename(aside, st.memPath); back != nil {
			err = fmt.Errorf("%w; the old memory stays in %s: %w", err, aside, back)
		}
		return err
	}
	log.For("watch").Info("repo.changed", "repo", repo, "was", st.mem.Repo, "set_aside", aside)
	st.mem = fresh
	st.repo, st.viewer, st.snap, st.actions, st.actErrs = "", "", nil, nil, map[int]string{}
	m.gate(gateWatch).expedite()
	return nil
}

// watchStartStale is why a start decided for repo may not create its session
// any more, "" when it may: the last check of the repository failed, or the
// watcher reads another one by now.
func watchStartStale(st *watchState, repo string) string {
	switch {
	case st.repoFault != "":
		return st.repoFault
	case st.repo != repo:
		return fmt.Sprintf("it was decided for %s, and the watcher works on %s now", repo, st.repo)
	}
	return ""
}
