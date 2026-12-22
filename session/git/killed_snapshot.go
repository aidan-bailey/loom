package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// maxKeptBytes bounds the changed files a snapshot takes in: they stay in
// the repository for as long as the ref does. A var, not a const, so tests
// can lower it.
var maxKeptBytes int64 = 1 << 30

// treeWork reads what an intact worktree would lose: its HEAD, "" on a
// branch with no commit yet, and a snapshot of its uncommitted changes, ""
// when it has none. tip is the tip of the branch the kill deletes. An error
// means the tree holds something no ref could keep, and must stay.
func (k *keeper) treeWork(tip string) (head, snapshot string, err error) {
	head, err = k.readRef(k.g.worktreePath, "HEAD")
	if err != nil {
		return "", "", err
	}
	nested, err := k.checkNested(head, tip)
	if err != nil {
		return "", "", err
	}
	dirty, err := k.isDirty(k.g.worktreePath)
	if err != nil {
		return "", "", err
	}
	if !dirty {
		return head, "", nil
	}
	if head == "" {
		return "", "", errors.New("it holds files on a branch with no commit yet, and a snapshot needs one")
	}
	if err := k.checkSize(); err != nil {
		return "", "", err
	}
	snapshot, err = k.snapshot(head, nested)
	return head, snapshot, err
}

// checkSize refuses changes over maxKeptBytes, before git hashes any of them
// into the repository. It asks git status, which compares the content of a
// file whose times moved: diff-index and ls-files would count one that was
// only touched.
func (k *keeper) checkSize() error {
	wt := k.g.worktreePath
	changed, err := k.look(nil, wt, "status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return fmt.Errorf("list its changed files: %w", err)
	}
	var total int64
	for _, entry := range splitNUL(changed) {
		if len(entry) <= len("XY ") {
			continue
		}
		fi, err := os.Lstat(filepath.Join(wt, filepath.FromSlash(entry[len("XY "):])))
		if isAbsent(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("size its changed files: %w", err)
		}
		if fi.Mode().IsRegular() {
			total += fi.Size()
		}
	}
	if total > maxKeptBytes {
		return fmt.Errorf("its changed files are %d bytes, over the %d a kill keeps", total, maxKeptBytes)
	}
	return nil
}

// snapshot builds a commit of the worktree's staged, unstaged and untracked
// changes on head, in the shape of a stash (StashChanges): its parents are
// head and a commit of the index. It is "" when both trees are head's own.
// It works in a copy of the worktree's index and writes nothing else, and
// the same content makes the same commit, so a retried kill finds its ref.
func (k *keeper) snapshot(head string, nested *nestedCheck) (string, error) {
	wt := k.g.worktreePath
	dir, err := os.MkdirTemp("", "loom-kill-")
	if err != nil {
		return "", fmt.Errorf("make a scratch index: %w", err)
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	env := []string{"GIT_INDEX_FILE=" + index}
	// Each looks at the files or only at the scratch index; one that may have
	// missed a file must fail, or the snapshot would claim to be whole.
	raw := func(args ...string) (string, error) {
		return k.look(env, wt, append(slices.Clone(scratchConfig), args...)...)
	}
	run := func(args ...string) (string, error) {
		out, err := raw(args...)
		return strings.TrimSpace(out), err
	}

	if err := k.seedIndex(index); err != nil {
		return "", err
	}
	if _, err := os.Stat(index); errors.Is(err, fs.ErrNotExist) {
		if _, err := run("read-tree", head); err != nil {
			return "", fmt.Errorf("start a scratch index: %w", err)
		}
	}

	headTree, err := run("rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("read the tree of its HEAD: %w", err)
	}
	unmerged, err := run("ls-files", "-u", "-z")
	if err != nil {
		return "", fmt.Errorf("look for a merge conflict: %w", err)
	}
	indexTree := headTree
	if unmerged == "" { // an index with a conflict has no tree
		if indexTree, err = run("write-tree"); err != nil {
			return "", fmt.Errorf("write what it has staged: %w", err)
		}
	}

	// Once more when it fails: a job of the session may still be stopping,
	// and a file it deletes under the add fails it.
	if _, err = run("add", "-A", "--sparse"); err != nil && !IsTimeout(err) {
		_, err = run("add", "-A", "--sparse")
	}
	if err != nil {
		return "", fmt.Errorf("take in its changed files: %w", err)
	}
	if err := takeSkippedSubmodules(raw); err != nil {
		return "", fmt.Errorf("take in its submodules: %w", err)
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", fmt.Errorf("write its changed files: %w", err)
	}
	// What was untracked shows only now, a new repository as a gitlink.
	if err := nested.inIndex(nested.outer, env); err != nil {
		return "", err
	}
	if tree == headTree && indexTree == headTree {
		return "", nil
	}

	stamp, err := run("rev-list", "-1", "--timestamp", head)
	if err != nil {
		return "", fmt.Errorf("read the date of its HEAD: %w", err)
	}
	seconds, _, _ := strings.Cut(stamp, " ")
	date := "@" + seconds + " +0000"
	env = append(env, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	env = append(env, keepIdentity...)
	name := k.g.branchName
	staged, err := run("commit-tree", indexTree, "-p", head, "-m", "index on "+name+": kept by a loom kill")
	if err != nil {
		return "", fmt.Errorf("commit what it has staged: %w", err)
	}
	work, err := run("commit-tree", tree, "-p", head, "-p", staged, "-m", "On "+name+": uncommitted work kept by a loom kill")
	if err != nil {
		return "", fmt.Errorf("commit its changed files: %w", err)
	}
	return work, nil
}

// takeSkippedSubmodules records the commit each submodule is at in the
// scratch index git runs on. A git add passes over a submodule whose ignore
// setting is "all", which .gitmodules can carry, and says nothing.
func takeSkippedSubmodules(git func(args ...string) (string, error)) error {
	changed, err := git("diff-files", "--name-only", "-z", "--ignore-submodules=none", "--diff-filter=d")
	if err != nil {
		return err
	}
	listing, err := git("ls-files", "-s", "-z")
	if err != nil {
		return err
	}
	links, _ := gitlinks(listing)
	var skipped []string
	for _, name := range splitNUL(changed) {
		if slices.Contains(links, name) {
			skipped = append(skipped, name)
		}
	}
	if len(skipped) == 0 {
		return nil
	}
	_, err = git(append([]string{"update-index", "--"}, skipped...)...)
	return err
}

// scratchConfig goes before every command on the scratch index: a split
// index would leave a sharedindex file in the worktree's git dir, and
// core.safecrlf=true, a guard for the user's own commits, refuses a file
// whose line endings git would convert.
var scratchConfig = append([]string{"-c", "core.splitIndex=false", "-c", "core.safecrlf=false"}, noHooks...)

// seedIndex copies the worktree's index to index, or writes nothing when it
// has none. Starting from it, git add hashes only what changed. Git trusts
// an entry whose stat data matches unless it is as new as the index file, so
// the copy keeps the index's modification time: a later one would hide an
// edit of the same size made in the same clock tick as the index.
func (k *keeper) seedIndex(index string) error {
	out, err := k.git(nil, k.g.worktreePath, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return fmt.Errorf("find its index: %w", err)
	}
	from := strings.TrimSuffix(out, "\n")
	fi, err := os.Stat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read its index: %w", err)
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("read its index: %w", err)
	}
	if err := os.WriteFile(index, data, 0o600); err != nil {
		return fmt.Errorf("copy its index: %w", err)
	}
	if err := os.Chtimes(index, fi.ModTime(), fi.ModTime()); err != nil {
		return fmt.Errorf("date the copy of its index: %w", err)
	}
	return nil
}

// nestedCheck looks for work nested in a worktree that no snapshot of it can
// hold: another repository's commits, which a snapshot names but doesn't
// contain, and another worktree's changes. Its errors name the path and what
// is there. A question git can't answer is an error too.
type nestedCheck struct {
	k *keeper
	// root is the worktree, resolved, as every path here is, and outer the
	// same as the repository that others are nested in.
	root  string
	outer *outerRepo
	// others are the repository's other worktrees under root. They are
	// judged by their own rule: their branches outlive the kill.
	others map[string]bool
	// checked are the nested repositories judged so far, and gitDirs their
	// git directories.
	checked, gitDirs map[string]bool
}

// checkNested judges everything nested in the worktree that shows without a
// snapshot. head and tip are the session's own commits, which the kill keeps
// or stays for.
func (k *keeper) checkNested(head, tip string) (*nestedCheck, error) {
	c := &nestedCheck{
		k: k, root: resolvedPath(k.g.worktreePath),
		others: map[string]bool{}, checked: map[string]bool{}, gitDirs: map[string]bool{},
	}
	gitDir, err := worktreeGitDir(k.g.worktreePath, k.g.runner)
	if err != nil {
		return nil, err
	}
	c.outer = c.checkout(c.root, gitDir)
	trees, err := k.worktrees()
	if err != nil {
		return nil, err
	}
	var under []worktreeEntry
	for _, e := range trees {
		e.path = resolvedAbsent(e.path)
		if strings.HasPrefix(e.path, c.root+string(filepath.Separator)) {
			c.others[e.path] = true
			under = append(under, e)
		}
	}
	for _, e := range under {
		if err := c.worktree(e, head, tip); err != nil {
			return nil, err
		}
	}
	if err := c.inside(c.outer, head != ""); err != nil {
		return nil, err
	}
	return c, c.leftovers(filepath.Join(gitDir, "modules"), c.outer)
}

// checkout is a worktree of the session's repository as the outer one of
// what is nested in it.
func (c *nestedCheck) checkout(dir, gitDir string) *outerRepo {
	o := &outerRepo{dir: dir, gitDir: gitDir}
	if base := c.k.g.GetBaseCommitSHA(); base != "" {
		o.settled = []string{base}
	}
	return o
}

// rel names a nested path from the worktree.
func (c *nestedCheck) rel(p string) string {
	if r, err := filepath.Rel(c.root, p); err == nil {
		return filepath.ToSlash(r)
	}
	return p
}

// worktree judges another worktree of this repository. Its branch outlives
// the kill, so only uncommitted changes and a detached HEAD can be lost.
func (c *nestedCheck) worktree(e worktreeEntry, head, tip string) error {
	if there, err := hasGitEntry(e.path); err != nil || !there {
		return err
	}
	what := c.rel(e.path) + " is another worktree of this repository"
	gitDir, err := c.open(e.path)
	if err != nil {
		return fmt.Errorf("%s that git can't read: %w", what, err)
	}
	if err := c.clean(e.path, what); err != nil {
		return err
	}
	if e.detached && !c.k.isHeld(e.head, head, tip) {
		return fmt.Errorf("%s on a commit nothing else holds", what)
	}
	if err := c.nothingAside(gitDir, what); err != nil {
		return err
	}
	in := c.checkout(e.path, gitDir)
	if err := c.inside(in, e.head != ""); err != nil {
		return err
	}
	return c.leftovers(filepath.Join(gitDir, "modules"), in)
}

// inside judges the repositories in the checkout of o: at each gitlink of its
// index and its HEAD, and beside its tracked files.
func (c *nestedCheck) inside(o *outerRepo, hasHead bool) error {
	if err := c.inIndex(o, nil); err != nil {
		return err
	}
	if !hasHead {
		return nil
	}
	out, err := c.k.git(nil, o.dir, "ls-tree", "-r", "-z", "HEAD")
	if err != nil {
		return fmt.Errorf("list the files %s committed: %w", c.rel(o.dir), err)
	}
	links, _ := gitlinks(out)
	for _, link := range links {
		if err := c.at(o, link, true); err != nil {
			return err
		}
	}
	return nil
}

// inIndex judges the repositories at the gitlinks of an index of the checkout
// of o, and those in a directory that holds a tracked file. Git shows
// nothing of the latter: it takes the files as the outer repository's. env
// names another index than the checkout's own.
func (c *nestedCheck) inIndex(o *outerRepo, env []string) error {
	out, err := c.k.look(env, o.dir, append(slices.Clone(scratchConfig), "ls-files", "-s", "-z")...)
	if err != nil {
		return fmt.Errorf("list the files %s tracks: %w", c.rel(o.dir), err)
	}
	links, files := gitlinks(out)
	for _, link := range links {
		if err := c.at(o, link, true); err != nil {
			return err
		}
	}
	dirs := map[string]bool{}
	for _, file := range append(files, links...) {
		for d := path.Dir(file); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
			if err := c.at(o, d, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// gitlinks splits the paths of `ls-files -s -z` or `ls-tree -z` into the
// gitlinks and the rest.
func gitlinks(listing string) (links, files []string) {
	for _, entry := range splitNUL(listing) {
		meta, name, _ := strings.Cut(entry, "\t")
		if strings.HasPrefix(meta, "160000 ") {
			links = append(links, name)
		} else {
			files = append(files, name)
		}
	}
	return links, files
}

// at judges what is at rel in the checkout of o. A gitlink without a
// repository is a submodule that was never initialised, complete when its
// directory is empty; git says nothing of files in there.
func (c *nestedCheck) at(o *outerRepo, rel string, gitlink bool) error {
	p := filepath.Join(o.dir, filepath.FromSlash(rel))
	repository, err := hasGitEntry(p)
	if err != nil {
		return err
	}
	if !repository && !gitlink || throughLink(o.dir, rel) {
		return nil
	}
	if repository {
		if c.others[p] {
			return nil
		}
		return c.repository(p, o)
	}
	entries, err := os.ReadDir(p)
	if err != nil && !isAbsent(err) {
		return fmt.Errorf("look into %s: %w", c.rel(p), err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is a submodule whose repository is gone, with files git doesn't show", c.rel(p))
	}
	return nil
}

// repository judges a repository of its own at p, nested in o. Everything in
// it goes with the worktree, so it must be clean, with no commit made there
// that isn't pushed (pushed).
func (c *nestedCheck) repository(p string, o *outerRepo) error {
	if c.checked[p] {
		return nil
	}
	c.checked[p] = true
	what := c.rel(p) + " is a repository"
	gitDir, err := c.open(p)
	if err != nil {
		return fmt.Errorf("%s git can't read: %w", what, err)
	}
	c.gitDirs[gitDir] = true
	if err := c.clean(p, what); err != nil {
		return err
	}
	settled, err := c.pushed(gitDir, what, o)
	if err != nil {
		return err
	}
	if err := c.nothingAside(gitDir, what); err != nil {
		return err
	}
	in := &outerRepo{dir: p, gitDir: gitDir, settled: settled}
	if err := c.inside(in, true); err != nil {
		return err
	}
	return c.leftovers(filepath.Join(gitDir, "modules"), in)
}

// leftovers judges the git directories under a modules directory that no
// checkout led to: a submodule's stays there when the submodule is removed
// from o. A submodule's name may hold slashes, so they sit at any depth.
func (c *nestedCheck) leftovers(modules string, o *outerRepo) error {
	entries, err := os.ReadDir(modules)
	if isAbsent(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look for removed submodules: %w", err)
	}
	for _, e := range entries {
		dir := filepath.Join(modules, e.Name())
		if !e.IsDir() || c.gitDirs[resolvedPath(dir)] {
			continue
		}
		inner, in := dir, o
		if isGitDir(dir) {
			settled, err := c.pushed(dir, dir+" is a removed submodule's repository", o)
			if err != nil {
				return err
			}
			inner, in = filepath.Join(dir, "modules"), &outerRepo{gitDir: dir, settled: settled}
		}
		if err := c.leftovers(inner, in); err != nil {
			return err
		}
	}
	return nil
}

// open is the git directory of the checkout at p, resolved. Git must answer
// for p itself: from a directory whose .git it can't use, it walks up and
// answers for the repository around it.
func (c *nestedCheck) open(p string) (string, error) {
	out, err := c.k.git(nil, p, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	top, gitDir, _ := strings.Cut(strings.TrimSuffix(out, "\n"), "\n")
	if same, err := sameFile(top, p); err != nil {
		return "", err
	} else if !same {
		return "", fmt.Errorf("git answers for %s instead", top)
	}
	return resolvedPath(gitDir), nil
}

// clean refuses the checkout at p when it holds uncommitted changes.
func (c *nestedCheck) clean(p, what string) error {
	dirty, err := c.k.isDirty(p)
	if err != nil {
		return fmt.Errorf("%s whose changes git can't tell: %w", what, err)
	}
	if dirty {
		return fmt.Errorf("%s with uncommitted changes", what)
	}
	return nil
}

// pushed refuses the repository of gitDir, nested in o, when its HEAD, a
// branch or its stash holds a commit that is on no remote branch or tag of
// its own, and that o doesn't account for either: git clones a submodule with
// "shallow = true" as its remote branch's tip alone and fetches the recorded
// commit by itself, so an untouched one can be on no ref. settled are the
// commits o accounts for, when it had to be asked.
func (c *nestedCheck) pushed(gitDir, what string, o *outerRepo) (settled []string, err error) {
	unpushed, err := c.unpushed(gitDir)
	if err == nil && unpushed {
		if settled = c.fetched(gitDir, o); len(settled) > 0 {
			unpushed, err = c.unpushed(gitDir, settled...)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s whose commits git can't tell: %w", what, err)
	}
	if unpushed {
		return nil, fmt.Errorf("%s with commits that are on no remote branch or tag of its own", what)
	}
	return settled, nil
}

// unpushed reports whether the repository of gitDir has a commit that none of
// its remote branches and tags holds, nor any of besides. Git appends "/*" to
// a glob without a wildcard, so a plain refs/stash would match nothing: hence
// the bracket.
func (c *nestedCheck) unpushed(gitDir string, besides ...string) (bool, error) {
	args := []string{"rev-list", "-1", "HEAD", "--branches", "--glob=refs/stas[h]", "--not", "--remotes", "--tags"}
	out, err := c.gitAt(gitDir, append(args, besides...)...)
	return out != "", err
}

// gitAt runs git on the repository of gitDir. The work tree is given since a
// removed submodule's config names one that is gone.
func (c *nestedCheck) gitAt(gitDir string, args ...string) (string, error) {
	return c.k.git(nil, c.k.g.repoPath, append([]string{"--git-dir=" + gitDir, "--work-tree=" + gitDir}, args...)...)
}

// outerRepo is a repository that others are nested in: the worktree, another
// worktree in it, or a nested repository itself.
type outerRepo struct {
	// dir is its checkout, "" for a removed submodule's repository.
	dir, gitDir string
	// settled are commits of it that aren't the session's work though no
	// remote branch need hold them: the session's base commit, or what the
	// repository around it accounts for (nestedCheck.pushed).
	settled []string
	// links are the submodule commits recordedLinks found, once asked is set.
	links []string
	asked bool
}

// fetched are the submodule commits that o records in a commit of its own
// that isn't the session's work, and that the repository of gitDir has had
// checked out. There are none unless nobody worked there (checkedOut): an
// agent can commit in a submodule, and push only the repository around it.
func (c *nestedCheck) fetched(gitDir string, o *outerRepo) []string {
	there := c.checkedOut(gitDir)
	if len(there) == 0 {
		return nil
	}
	var found []string
	for _, sha := range c.recordedLinks(o) {
		if slices.Contains(there, sha) {
			found = append(found, sha)
		}
	}
	return found
}

// untouchedLog matches what git logs of a clone nobody worked in. The reset
// is a git stash's; one to another commit, or a fast-forward, can bring in a
// commit made here.
var untouchedLog = regexp.MustCompile(`^(clone: |checkout: |branch: Created from |reset: moving to HEAD$)`)

// checkedOut are the commits the HEAD of a submodule has been at, when it is
// a shallow clone with no worktree of its own and no log of its HEAD or a
// branch shows work. It is nil for any other, and when git can't tell.
func (c *nestedCheck) checkedOut(gitDir string) []string {
	if shallow, err := c.gitAt(gitDir, "rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(shallow) != "true" {
		return nil
	}
	if linked, err := os.ReadDir(filepath.Join(gitDir, "worktrees")); len(linked) > 0 || err != nil && !isAbsent(err) {
		return nil
	}
	branches, err := c.gitAt(gitDir, "for-each-ref", "--format=%(refname)", "refs/heads")
	if err != nil {
		return nil
	}
	var commits []string
	for _, ref := range append(strings.Fields(branches), "HEAD") {
		out, err := c.gitAt(gitDir, "log", "-g", "--no-show-signature", "--format=%H %gs", ref, "--")
		if err != nil {
			return nil
		}
		commits = nil // HEAD's, in the end
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			sha, how, _ := strings.Cut(line, " ")
			if !untouchedLog.MatchString(how) { // a missing log's as well
				return nil
			}
			commits = append(commits, sha)
		}
	}
	return commits
}

// recordedLinks are the submodule commits recorded in o's settled commits,
// and in the newest commit of its HEAD's history that a remote branch holds.
// A commit git can't read adds none, and the tree is left.
func (c *nestedCheck) recordedLinks(o *outerRepo) []string {
	if o.asked {
		return o.links
	}
	o.asked = true
	commits := slices.Clone(o.settled)
	if newest, err := c.newestPushed(o.gitDir); err == nil && newest != "" {
		commits = append(commits, newest)
	}
	for _, commit := range commits {
		out, err := c.gitAt(o.gitDir, "ls-tree", "-r", "-z", "--full-tree", commit)
		if err != nil {
			continue
		}
		for _, entry := range splitNUL(out) {
			if sha, ok := strings.CutPrefix(entry, "160000 commit "); ok {
				sha, _, _ = strings.Cut(sha, "\t")
				o.links = append(o.links, sha)
			}
		}
	}
	return o.links
}

// newestPushed is the newest commit in the history of the HEAD of gitDir that
// a remote branch holds, "" when there is none.
func (c *nestedCheck) newestPushed(gitDir string) (string, error) {
	out, err := c.gitAt(gitDir, "rev-list", "--boundary", "--timestamp", "HEAD", "--not", "--remotes")
	if err != nil {
		return "", err
	}
	if out == "" {
		return "HEAD", nil
	}
	// The boundary, marked with a "-", is where the pushed history begins:
	// more than one commit when the session merged a pushed branch.
	newest, at := "", int64(-1)
	for _, line := range strings.Split(out, "\n") {
		stamp, mark, _ := strings.Cut(line, " ")
		sha, boundary := strings.CutPrefix(mark, "-")
		if t, err := strconv.ParseInt(stamp, 10, 64); err == nil && boundary && t > at {
			newest, at = sha, t
		}
	}
	return newest, nil
}

// nothingAside refuses the repository of gitDir when a stopped rebase or
// merge there set edits aside.
func (c *nestedCheck) nothingAside(gitDir, what string) error {
	aside, err := c.k.setAside(gitDir)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if len(aside) > 0 {
		return fmt.Errorf("%s with edits a stopped rebase or merge set aside", what)
	}
	return nil
}

// hasGitEntry reports whether the directory at p holds a .git.
func hasGitEntry(p string) (bool, error) {
	_, err := os.Lstat(filepath.Join(p, ".git"))
	if isAbsent(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for a nested repository: %w", err)
	}
	return true, nil
}

// isGitDir reports whether dir looks like a git directory, a broken one
// included, rather than a directory of them.
func isGitDir(dir string) bool {
	for _, name := range []string{"HEAD", "objects"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

// throughLink reports whether rel is, or is reached through, a symlink in
// dir: what is there lies elsewhere, and a kill doesn't delete it.
func throughLink(dir, rel string) bool {
	for p := rel; p != "."; p = path.Dir(p) {
		fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// isAbsent reports whether err says that a path doesn't exist, or that a
// parent of it is no directory.
func isAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
