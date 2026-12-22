package git

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/log"
)

// A kill deletes the session's worktree and branch. KeepWork first puts the
// work nothing else holds under a private ref, refs/loom/killed/, or says
// that the tree or the branch must stay. Every doubt goes that way: a check
// git can't answer keeps the commit, and a commit that can't be kept keeps
// the tree or the branch.

// killedPrefix is where a kill's refs live. The last part of a name is the
// branch, with "/" as "-", then the time of the kill, then "-2", "-3" when
// that name was taken.
const killedPrefix = "refs/loom/killed/"

// killedStampLayout is the time in a killed ref's name, in UTC.
const killedStampLayout = "20060102T150405Z"

// killedRefAge is how long a killed ref is kept.
const killedRefAge = 30 * 24 * time.Hour

// maxKilledName bounds the last part of a killed ref's name: a file name
// holds at most 255 bytes, and git adds ".lock" to it. maxKilledSuffix is
// the highest number a taken name gets.
const (
	maxKilledName   = 240
	maxKilledSuffix = 999
)

// maxKilledBranch is what maxKilledName leaves for the branch, the same with
// and without a suffix, so that a retry recognizes its own ref.
const maxKilledBranch = maxKilledName - len("-"+killedStampLayout) - len("-999")

// killedNameRe splits the last part of a killed ref's name.
var killedNameRe = regexp.MustCompile(`^(.*)-(\d{8}T\d{6}Z)(-\d+)?$`)

// keepWorkTimeout bounds all of KeepWork's git after InspectTree, together:
// a snapshot hashes every changed file, so it needs far more than gitTimeout.
// A var, not a const, so tests can shorten it.
var keepWorkTimeout = 5 * time.Minute

// keepWaitDelay is how much longer KeepWork waits for a filter that outlives
// the git that ran it: the deadline ends git, not the filter.
const keepWaitDelay = 5 * time.Second

// noHooks keeps the user's hooks out of what loom writes for itself: a
// reference-transaction hook that fails would refuse the ref.
var noHooks = []string{"-c", "core.hooksPath=/dev/null"}

// keepIdentity is who a snapshot is by, so that it needs no user.name and is
// the same commit when a kill is retried.
var keepIdentity = []string{
	"GIT_AUTHOR_NAME=loom", "GIT_AUTHOR_EMAIL=loom@localhost",
	"GIT_COMMITTER_NAME=loom", "GIT_COMMITTER_EMAIL=loom@localhost",
}

// KeptKind says what a killed ref holds.
type KeptKind int

const (
	// KeptChanges is a stash-shaped snapshot of uncommitted changes: its
	// first parent is the worktree's HEAD.
	KeptChanges KeptKind = iota
	// KeptCommits is a commit no other ref held.
	KeptCommits
	// KeptStash is the entry an older build's pause left on the stash list.
	KeptStash
	// KeptAutostash is the edits a stopped rebase or merge had set aside, a
	// stash commit too.
	KeptAutostash
	// KeptStray is the commit of a worktree entry git can't place: another
	// worktree's, or this one's when its own entry was not found.
	KeptStray
)

// String implements fmt.Stringer for logs.
func (k KeptKind) String() string {
	switch k {
	case KeptChanges:
		return "changes"
	case KeptCommits:
		return "commits"
	case KeptStash:
		return "stash"
	case KeptAutostash:
		return "autostash"
	case KeptStray:
		return "stray"
	default:
		return fmt.Sprintf("KeptKind(%d)", int(k))
	}
}

// KeptRef is one ref a kill's work is kept under.
type KeptRef struct {
	Name, SHA string
	Kind      KeptKind
}

// Kept is what KeepWork did. With Left set, the worktree and the branch must
// both stay: only for a tree that is on disk with its .git and that git does
// not disown. In every other case a failure, a timeout included, is
// BranchStays: the rest may go but the branch must not. Refs made before a
// failure are named beside it.
//
// Beside BranchStays, Unkept is the commits that were neither kept nor are on
// that branch, and EntryUnread says that git's entry for the worktree could
// not all be read, so that it may name others.
type Kept struct {
	Refs        []KeptRef
	Left        error
	BranchStays error
	Unkept      []string
	EntryUnread bool
}

// KeepWork puts the work that deleting this worktree and its branch would
// lose under killed refs, and says when something can't be kept: uncommitted
// changes (a snapshot), the worktree's HEAD and the tip of a branch the
// session created when no other branch, remote branch, tag or killed ref
// holds them, and the edits a stopped rebase or merge had set aside. Ignored
// files are not kept. It never changes the worktree, its index or a branch,
// and a second call on the same tree names the same refs. now dates the refs
// and expires those a past kill made over 30 days ago, once this one kept
// something.
func (g *GitWorktree) KeepWork(now time.Time) Kept {
	if g.RepoGone() {
		return Kept{}
	}
	state, treeErr := g.InspectTree()
	k := g.newKeeper(now)
	if state == TreeUnverified {
		if err := k.mayHoldWork(treeErr); err != nil {
			return Kept{Left: err}
		}
	}
	if state == TreeIntact {
		k.kept.Left = k.keepTree()
	} else {
		k.kept.BranchStays = k.keepWithoutTree()
	}
	if k.kept.Left == nil && k.kept.BranchStays == nil && len(k.kept.Refs) > 0 {
		k.expire()
	}
	return k.kept
}

// KeepStash puts sha, the stash an older build's pause made, under a killed
// ref, so that its entry can be dropped from the stash list. Only an entry
// that is still listed: one the user dropped stays dropped, and listed is
// false. It never touches the list itself.
func (g *GitWorktree) KeepStash(sha string, now time.Time) (ref KeptRef, listed bool, err error) {
	entry, err := g.StashListed(sha)
	if err != nil || entry == "" {
		return KeptRef{}, false, err
	}
	k := g.newKeeper(now)
	if err := k.put(KeptStash, sha); err != nil {
		return KeptRef{}, true, err
	}
	return k.kept.Refs[0], true, nil
}

// KeptRefStands reports whether ref still holds what a kill put there: it can
// be deleted by hand or have expired since. When git doesn't answer it reads
// true, since a ref wrongly named costs less than one left unsaid.
func (g *GitWorktree) KeptRefStands(ref KeptRef) bool {
	sha, found, err := refTip(g.repoPath, ref.Name, g.runner)
	return err != nil || (found && sha == ref.SHA)
}

// keeper is one call of KeepWork or KeepStash.
type keeper struct {
	g        *GitWorktree
	now      time.Time
	deadline time.Time
	// branchPart is the branch as a killed ref's name has it.
	branchPart string
	// refs are the killed refs there are, those this call made included.
	refs []killedRef
	kept Kept
}

// killedRef is a ref under killedPrefix. at is the time in its name, and
// dated is false for a name that holds none, which never expires.
type killedRef struct {
	name, sha, branchPart string
	at                    time.Time
	dated                 bool
}

func (g *GitWorktree) newKeeper(now time.Time) *keeper {
	k := &keeper{g: g, now: now, deadline: time.Now().Add(keepWorkTimeout), branchPart: killedBranchPart(g.branchName)}
	refs, err := k.killedRefs()
	if err != nil {
		// Nothing then counts as held by a killed ref, and nothing expires.
		log.For("git").Warn("kill.killed_refs_unreadable", "repo", g.repoPath, "err", err.Error())
	}
	k.refs = refs
	return k
}

// git runs a git command under what is left of the call's deadline and
// returns its stdout.
func (k *keeper) git(env []string, dir string, args ...string) (string, error) {
	return k.run(nil, env, dir, args...)
}

// look is git for a command that reads a checkout's files. It keeps git from
// answering out of a cache (uncached), and fails when git may have passed
// over some of the files (UnreadWarning).
func (k *keeper) look(env []string, dir string, args ...string) (string, error) {
	var stderr bytes.Buffer
	out, err := k.run(&stderr, env, dir, slices.Concat(uncached, args)...)
	if err != nil {
		return "", err
	}
	if line := UnreadWarning(stderr.String()); line != "" {
		return "", fmt.Errorf("git may not have read all of it: %s", boundOutput(line))
	}
	return out, nil
}

func (k *keeper) run(stderr *bytes.Buffer, env []string, dir string, args ...string) (string, error) {
	return k.g.runGitCall(gitCall{
		env:        append([]string{noOptionalLocks}, env...),
		timeout:    time.Until(k.deadline),
		stdoutOnly: true,
		stderr:     stderr,
		waitDelay:  keepWaitDelay,
	}, dir, args...)
}

// noSuchRef reports whether a `rev-parse --verify --quiet` failed by
// answering that the ref doesn't exist.
func noSuchRef(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 1
}

// readRef returns the commit ref names in the checkout at dir, "" when git
// answers that there is none.
func (k *keeper) readRef(dir, ref string) (string, error) {
	out, err := k.git(nil, dir, "rev-parse", "--verify", "--quiet", ref)
	if noSuchRef(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", ref, err)
	}
	return strings.TrimSpace(out), nil
}

// mayHoldWork returns why a tree InspectTree could not confirm must stay on
// disk, and nil for one git disowns, whose branch may go: git answered, its
// own files don't call it a worktree of this repository, and the
// repository's list of worktrees doesn't name it.
func (k *keeper) mayHoldWork(treeErr error) error {
	var pathErr *fs.PathError // a path that can't be read
	if IsTimeout(treeErr) || errors.As(treeErr, &pathErr) || linkedWorktreeOf(k.g.repoPath, k.g.worktreePath) {
		return treeErr
	}
	trees, err := k.worktrees()
	if err != nil {
		return fmt.Errorf("git can't say whether it is still a worktree: %w", err)
	}
	if _, listed := findWorktree(trees, k.g.worktreePath); listed {
		return treeErr
	}
	return nil
}

// keepTree keeps the work of an intact worktree. Everything is looked at
// before the first ref is made, and the first failure is returned: the tree
// then stays, with whatever is in it.
func (k *keeper) keepTree() error {
	tip, err := k.tip()
	if err != nil {
		return err
	}
	head, snapshot, err := k.treeWork(tip)
	if err != nil {
		return err
	}
	gitDir, err := worktreeGitDir(k.g.worktreePath, k.g.runner)
	if err != nil {
		return err
	}
	aside, err := k.setAside(gitDir)
	if err != nil {
		return err
	}
	if snapshot != "" {
		// Its first parent is HEAD.
		err = k.put(KeptChanges, snapshot)
	} else {
		err = k.keepCommit(KeptCommits, head)
	}
	if err != nil {
		return err
	}
	if err := k.keepCommit(KeptCommits, tip); err != nil {
		return err
	}
	return k.putAutostashes(aside)
}

// keepWithoutTree keeps the commits of a worktree that is gone, or that git
// has let go of. Its registration, with the HEAD and the set-aside edits only
// that records, goes with the prune whatever fails here, so each part is
// kept as far as it can be.
func (k *keeper) keepWithoutTree() error {
	head, headErr := k.recordedHead()
	tip, tipErr := k.tip()
	aside, strays, found, asideErr := k.recordedAside()
	errs := []error{headErr, tipErr, asideErr}
	var failed []string
	try := func(sha string, err error) {
		if err != nil {
			errs = append(errs, err)
			failed = append(failed, sha)
		}
	}
	try(head, k.keepCommit(KeptCommits, head))
	try(tip, k.keepCommit(KeptCommits, tip))
	for _, sha := range aside {
		try(sha, k.put(KeptAutostash, sha))
	}
	for _, sha := range strays {
		err := k.keepCommit(KeptStray, sha)
		if err != nil && found {
			// Another worktree's, so no reason for this branch to stay.
			log.For("git").Warn("kill.stray_not_kept", "sha", sha, "repo", k.g.repoPath, "err", err.Error())
			continue
		}
		try(sha, err)
	}
	for _, sha := range failed {
		// A later part may have kept it, or hold it.
		if !slices.Contains(k.kept.Unkept, sha) && !k.isKept(sha) && !k.isHeld(sha, tip) {
			k.kept.Unkept = append(k.kept.Unkept, sha)
		}
	}
	k.kept.EntryUnread = headErr != nil || asideErr != nil
	return firstError(errs...)
}

// firstError is the first of errs that isn't nil.
func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// isDirty reports whether the checkout at dir holds uncommitted work.
func (k *keeper) isDirty(dir string) (bool, error) {
	out, err := k.look(nil, dir, dirtyStatus...)
	return out != "", err
}

// tip is the tip of the session's branch, "" when the kill keeps the branch
// (it was there before the session) or git answers that there is none.
func (k *keeper) tip() (string, error) {
	if k.g.IsExistingBranch() || k.g.branchName == "" {
		return "", nil
	}
	return k.readRef(k.g.repoPath, "refs/heads/"+k.g.branchName)
}

// keepCommit puts sha under a killed ref when nothing that outlives the kill
// holds it. "" is no commit.
func (k *keeper) keepCommit(kind KeptKind, sha string) error {
	if sha == "" || k.isHeld(sha) {
		return nil
	}
	return k.put(kind, sha)
}

// isHeld reports whether sha is on a branch, remote branch, tag, killed ref
// or one of also that outlives the kill. A check git can't answer reads
// false, and the commit is kept.
//
// The branch the kill deletes doesn't count, and neither does a killed ref
// this call would expire. When an earlier try of this kill already made a
// ref for sha, the other killed refs don't count either: sha is then kept
// under that ref again, and the kill can name it.
func (k *keeper) isHeld(sha string, also ...string) bool {
	args := []string{"rev-list", "-1", sha, "--not"}
	if !k.g.IsExistingBranch() && k.g.branchName != "" {
		// The plain name: --branches matches what follows refs/heads/.
		args = append(args, "--exclude="+k.g.branchName)
	}
	args = append(args, "--branches", "--remotes", "--tags")
	for _, ref := range k.kept.Refs {
		args = append(args, ref.SHA)
	}
	if k.ownRef(sha) == "" {
		for _, ref := range k.refs {
			if !k.isExpired(ref) {
				args = append(args, ref.sha)
			}
		}
	}
	for _, other := range also {
		if other != "" {
			args = append(args, other)
		}
	}
	out, err := k.git(nil, k.g.repoPath, args...)
	if err != nil {
		log.For("git").Warn("kill.held_unknown", "sha", sha, "err", err.Error())
		return false
	}
	return strings.TrimSpace(out) == ""
}

// setAside lists the commits that hold the edits a stopped rebase or merge
// took out of the way (rebase.autoStash), which only a file or a pseudo-ref
// in gitDir names. The tree can read clean meanwhile.
func (k *keeper) setAside(gitDir string) ([]string, error) {
	// A work tree of its own, since a submodule's git dir may name one that
	// is gone.
	at := []string{"--git-dir=" + gitDir, "--work-tree=" + gitDir}
	out, err := k.git(nil, k.g.repoPath, append(at, "rev-parse", "--path-format=absolute",
		"--git-path", "rebase-merge/autostash", "--git-path", "rebase-apply/autostash")...)
	if err != nil {
		return nil, fmt.Errorf("look for edits a rebase set aside: %w", err)
	}
	var found []string
	for _, path := range strings.Split(strings.TrimSpace(out), "\n") {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the edits a rebase set aside: %w", err)
		}
		sha := strings.TrimSpace(string(data))
		if !IsFullSHA(sha) {
			return nil, fmt.Errorf("read the edits a rebase set aside: %s holds no commit", path)
		}
		found = append(found, sha)
	}
	merge, err := k.git(nil, k.g.repoPath, append(at, "rev-parse", "--verify", "--quiet", "MERGE_AUTOSTASH")...)
	switch {
	case err == nil:
		found = append(found, strings.TrimSpace(merge))
	case !noSuchRef(err):
		return nil, fmt.Errorf("look for edits a merge set aside: %w", err)
	}
	return found, nil
}

// putAutostashes puts each of the commits setAside found under a ref of its
// own.
func (k *keeper) putAutostashes(shas []string) error {
	var errs []error
	for _, sha := range shas {
		errs = append(errs, k.put(KeptAutostash, sha))
	}
	return firstError(errs...)
}

// worktreeEntry is a worktree as the repository registers it. head is ""
// when it has no commit yet.
type worktreeEntry struct {
	path, head string
	detached   bool
	// unread is set when git lists the worktree without being able to read
	// its HEAD.
	unread bool
}

// worktrees lists the repository's worktrees, the main checkout first.
func (k *keeper) worktrees() ([]worktreeEntry, error) {
	out, err := k.git(nil, k.g.repoPath, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("list the repository's worktrees: %w", err)
	}
	var trees []worktreeEntry
	for _, block := range strings.Split(out, "\x00\x00") {
		var e worktreeEntry
		onBranch := false
		for _, line := range strings.Split(block, "\x00") {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				e.path = value
			case "HEAD":
				if strings.Trim(value, "0") != "" {
					e.head = value
				}
			case "branch":
				onBranch = true
			case "detached":
				e.detached = true
			}
		}
		if e.path == "" {
			continue
		}
		e.unread = e.head == "" && !onBranch
		trees = append(trees, e)
	}
	return trees, nil
}

// findWorktree is the entry of the worktree at path, compared resolved.
func findWorktree(trees []worktreeEntry, path string) (worktreeEntry, bool) {
	want := resolvedAbsent(path)
	for _, e := range trees {
		if resolvedAbsent(e.path) == want {
			return e, true
		}
	}
	return worktreeEntry{}, false
}

// resolvedAbsent is resolvedPath for a path that may be gone: the symlinks
// of what is left of it are resolved.
func resolvedAbsent(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolvedAbsent(parent), filepath.Base(path))
}

// recordedHead is the HEAD the repository still records for a worktree that
// is gone, "" when it records none.
func (k *keeper) recordedHead() (string, error) {
	trees, err := k.worktrees()
	if err != nil {
		return "", err
	}
	e, _ := findWorktree(trees, k.g.worktreePath)
	if e.unread {
		return "", fmt.Errorf("git can't read the HEAD of %s", k.g.worktreePath)
	}
	return e.head, nil
}

// recordedAside is setAside for a worktree that is gone, from the admin dir
// the repository still has for it. When no admin dir names the worktree but
// one can't be read, that one may be its own, and the answer is an error.
//
// Git leaves such an unread admin dir out of its list, and the prune after
// the kill deletes it whichever worktree it is of. strays are the commits
// that the HEADs of these are detached at. They are other worktrees' when
// found is set: the worktree's own admin dir was there to read.
func (k *keeper) recordedAside() (aside, strays []string, found bool, err error) {
	out, err := k.git(nil, k.g.repoPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, nil, false, err
	}
	admins := filepath.Join(strings.TrimSpace(out), "worktrees")
	entries, err := os.ReadDir(admins)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("look for the worktree's admin dir: %w", err)
	}
	want := resolvedAbsent(k.g.worktreePath)
	own := ""
	var unread error
	for _, entry := range entries {
		admin := filepath.Join(admins, entry.Name())
		back, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if isAbsent(err) {
			continue
		}
		gitFile := strings.TrimSpace(string(back))
		if err == nil && gitFile == "" {
			err = errors.New("its gitdir file is empty")
		}
		if err != nil {
			head, _ := os.ReadFile(filepath.Join(admin, "HEAD"))
			if sha := strings.TrimSpace(string(head)); IsFullSHA(sha) && strings.Trim(sha, "0") != "" {
				strays = append(strays, sha)
			}
			log.For("git").Warn("kill.admin_dir_unread", "dir", admin, "head", strings.TrimSpace(string(head)), "err", err.Error())
			unread = fmt.Errorf("%s may be the worktree's admin dir: %w", admin, err)
			continue
		}
		if !filepath.IsAbs(gitFile) {
			gitFile = filepath.Join(admin, gitFile)
		}
		if resolvedAbsent(filepath.Dir(gitFile)) == want {
			own = admin
		}
	}
	if own == "" {
		return nil, strays, false, unread
	}
	aside, err = k.setAside(own)
	return aside, strays, true, err
}

// killedRefs lists the refs under killedPrefix.
func (k *keeper) killedRefs() ([]killedRef, error) {
	out, err := k.git(nil, k.g.repoPath, "for-each-ref", "--format=%(objectname) %(refname)", killedPrefix)
	if err != nil {
		return nil, fmt.Errorf("list the killed refs: %w", err)
	}
	var refs []killedRef
	for _, line := range strings.Split(out, "\n") {
		sha, name, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		ref := killedRef{name: name, sha: sha}
		if m := killedNameRe.FindStringSubmatch(strings.TrimPrefix(name, killedPrefix)); m != nil {
			if at, err := time.Parse(killedStampLayout, m[2]); err == nil {
				ref.branchPart, ref.at, ref.dated = m[1], at, true
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// isExpired reports whether ref is past its 30 days.
func (k *keeper) isExpired(ref killedRef) bool {
	return ref.dated && k.now.Sub(ref.at) >= killedRefAge
}

// ownRef is the name of a ref of this branch, still within its 30 days, that
// is at sha already: an earlier try of this kill made it. "" when there is
// none.
func (k *keeper) ownRef(sha string) string {
	for _, ref := range k.refs {
		if ref.dated && ref.sha == sha && ref.branchPart == k.branchPart && !k.isExpired(ref) {
			return ref.name
		}
	}
	return ""
}

// put keeps sha under a killed ref, the one an earlier try made or a new one.
// A commit this call already kept needs no second.
func (k *keeper) put(kind KeptKind, sha string) error {
	if k.isKept(sha) {
		return nil
	}
	name := k.ownRef(sha)
	if name == "" {
		var err error
		if name, err = k.createRef(sha); err != nil {
			return err
		}
	}
	k.kept.Refs = append(k.kept.Refs, KeptRef{Name: name, SHA: sha, Kind: kind})
	log.For("git").Info("kill.kept", "ref", name, "sha", sha, "kind", kind.String(), "branch", k.g.branchName, "repo", k.g.repoPath)
	return nil
}

// isKept reports whether this call has put sha under a ref.
func (k *keeper) isKept(sha string) bool {
	return slices.ContainsFunc(k.kept.Refs, func(ref KeptRef) bool { return ref.SHA == sha })
}

// createRef makes a killed ref at sha, under the first name that is free. It
// never moves a ref: another kill may take a name at the same moment.
func (k *keeper) createRef(sha string) (string, error) {
	base := killedPrefix + k.branchPart + "-" + k.now.UTC().Format(killedStampLayout)
	name := base
	for n := 2; ; n++ {
		if !k.isTaken(name) {
			// An empty old value means "must not exist" whatever the
			// repository's object format.
			_, err := k.git(keepIdentity, k.g.repoPath, append(slices.Clone(noHooks), "update-ref", name, sha, "")...)
			if err == nil {
				k.refs = append(k.refs, killedRef{name: name, sha: sha, branchPart: k.branchPart, at: k.now, dated: true})
				return name, nil
			}
			refs, listErr := k.killedRefs()
			if listErr == nil {
				k.refs = refs
			}
			if listErr != nil || !k.isTaken(name) {
				return "", fmt.Errorf("put %.12s under %s: %w", sha, name, err)
			}
		}
		if n > maxKilledSuffix {
			return "", fmt.Errorf("put %.12s under %s: that name and %d after it are taken", sha, base, n-2)
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
}

func (k *keeper) isTaken(name string) bool {
	return slices.ContainsFunc(k.refs, func(ref killedRef) bool { return ref.name == name })
}

// expire deletes the killed refs past their 30 days, which none that this
// call returns is: it neither reuses such a ref nor counts it as holding
// anything. A failure only leaves the ref for a later kill.
func (k *keeper) expire() {
	for _, ref := range k.refs {
		if !k.isExpired(ref) {
			continue
		}
		if _, err := k.git(nil, k.g.repoPath, append(slices.Clone(noHooks), "update-ref", "-d", ref.name, ref.sha)...); err != nil {
			log.For("git").Warn("kill.expire_failed", "ref", ref.name, "sha", ref.sha, "err", err.Error())
			continue
		}
		log.For("git").Info("kill.expired", "ref", ref.name, "sha", ref.sha, "repo", k.g.repoPath)
	}
}

// killedBranchPart is branch as a killed ref's name has it: "/" as "-",
// since a ref can't be both a name and a directory of others, and cut to
// maxKilledBranch bytes between two characters.
func killedBranchPart(branch string) string {
	part := strings.ToValidUTF8(strings.ReplaceAll(branch, "/", "-"), "_")
	if part == "" {
		return "worktree"
	}
	if len(part) > maxKilledBranch {
		cut := maxKilledBranch
		for !utf8.RuneStart(part[cut]) {
			cut--
		}
		part = part[:cut]
	}
	return part
}
