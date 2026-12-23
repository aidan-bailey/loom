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
	if err := nested.inIndex(nested.root, env); err != nil {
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
	// root is the worktree, resolved, as every path here is.
	root string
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
	if err := c.inside(c.root, head != ""); err != nil {
		return nil, err
	}
	gitDir, err := worktreeGitDir(k.g.worktreePath, k.g.runner)
	if err != nil {
		return nil, err
	}
	return c, c.leftovers(filepath.Join(gitDir, "modules"))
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
	if err := c.inside(e.path, e.head != ""); err != nil {
		return err
	}
	return c.leftovers(filepath.Join(gitDir, "modules"))
}

// inside judges the repositories in the checkout at dir: at each gitlink of
// its index and its HEAD, and beside its tracked files.
func (c *nestedCheck) inside(dir string, hasHead bool) error {
	if err := c.inIndex(dir, nil); err != nil {
		return err
	}
	if !hasHead {
		return nil
	}
	out, err := c.k.git(nil, dir, "ls-tree", "-r", "-z", "HEAD")
	if err != nil {
		return fmt.Errorf("list the files %s committed: %w", c.rel(dir), err)
	}
	links, _ := gitlinks(out)
	for _, link := range links {
		if err := c.at(dir, link, true); err != nil {
			return err
		}
	}
	return nil
}

// inIndex judges the repositories at the gitlinks of an index of the checkout
// at dir, and those in a directory that holds a tracked file. Git shows
// nothing of the latter: it takes the files as the outer repository's. env
// names another index than the checkout's own.
func (c *nestedCheck) inIndex(dir string, env []string) error {
	out, err := c.k.look(env, dir, append(slices.Clone(scratchConfig), "ls-files", "-s", "-z")...)
	if err != nil {
		return fmt.Errorf("list the files %s tracks: %w", c.rel(dir), err)
	}
	links, files := gitlinks(out)
	for _, link := range links {
		if err := c.at(dir, link, true); err != nil {
			return err
		}
	}
	dirs := map[string]bool{}
	for _, file := range append(files, links...) {
		for d := path.Dir(file); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
			if err := c.at(dir, d, false); err != nil {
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

// at judges what is at rel in the checkout at dir. A gitlink without a
// repository is a submodule that was never initialised, complete when its
// directory is empty; git says nothing of files in there.
func (c *nestedCheck) at(dir, rel string, gitlink bool) error {
	p := filepath.Join(dir, filepath.FromSlash(rel))
	repository, err := hasGitEntry(p)
	if err != nil {
		return err
	}
	if !repository && !gitlink || throughLink(dir, rel) {
		return nil
	}
	if repository {
		if c.others[p] {
			return nil
		}
		return c.repository(p)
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

// repository judges a repository of its own at p. Everything in it goes with
// the worktree, so it must be clean, with every commit on a remote branch or
// tag of its own.
func (c *nestedCheck) repository(p string) error {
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
	if err := c.pushed(gitDir, what); err != nil {
		return err
	}
	if err := c.nothingAside(gitDir, what); err != nil {
		return err
	}
	if err := c.inside(p, true); err != nil {
		return err
	}
	return c.leftovers(filepath.Join(gitDir, "modules"))
}

// leftovers judges the git directories under a modules directory that no
// checkout led to: a submodule's stays there when the submodule is removed.
// A submodule's name may hold slashes, so they sit at any depth.
func (c *nestedCheck) leftovers(modules string) error {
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
		inner := dir
		if isGitDir(dir) {
			if err := c.pushed(dir, dir+" is a removed submodule's repository"); err != nil {
				return err
			}
			inner = filepath.Join(dir, "modules")
		}
		if err := c.leftovers(inner); err != nil {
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

// pushed refuses the repository of gitDir when its HEAD, a branch or its
// stash holds a commit that is on no remote branch or tag of its own, and
// that it didn't fetch from a remote either: git clones a submodule with
// "shallow = true" as its remote branch's tip alone, and fetches the commit
// to check out by its SHA, which leaves no ref.
func (c *nestedCheck) pushed(gitDir, what string) error {
	unpushed, err := c.unpushed(gitDir, nil)
	if err == nil && unpushed {
		if fetched := c.fetched(gitDir); len(fetched) > 0 {
			unpushed, err = c.unpushed(gitDir, fetched)
		}
	}
	if err != nil {
		return fmt.Errorf("%s whose commits git can't tell: %w", what, err)
	}
	if unpushed {
		return fmt.Errorf("%s with commits that are on no remote branch or tag of its own", what)
	}
	return nil
}

// unpushed reports whether the repository of gitDir has a commit that none of
// its remote branches and tags holds, nor any of fetched. Git appends "/*" to
// a glob without a wildcard, so a plain refs/stash would match nothing: hence
// the bracket.
func (c *nestedCheck) unpushed(gitDir string, fetched []string) (bool, error) {
	args := []string{"rev-list", "-1", "HEAD", "--branches", "--glob=refs/stas[h]", "--not", "--remotes", "--tags"}
	out, err := c.gitAt(gitDir, append(args, fetched...)...)
	return out != "", err
}

// gitAt runs git on the repository of gitDir. The work tree is given since a
// removed submodule's config names one that is gone.
func (c *nestedCheck) gitAt(gitDir string, args ...string) (string, error) {
	return c.k.git(nil, c.k.g.repoPath, append([]string{"--git-dir=" + gitDir, "--work-tree=" + gitDir}, args...)...)
}

// fetched are the commits the last fetch in the repository of gitDir got from
// one of its remotes, as its FETCH_HEAD has them. A fetch from anywhere else,
// such as "git fetch . HEAD", says nothing of where a commit is. None when
// that can't be read: the tree is then left.
func (c *nestedCheck) fetched(gitDir string) []string {
	heads, err := os.ReadFile(filepath.Join(gitDir, "FETCH_HEAD"))
	if err != nil {
		return nil
	}
	remotes, err := c.gitAt(gitDir, "remote", "-v")
	if err != nil {
		return nil
	}
	urls := map[string]bool{}
	for _, line := range strings.Split(remotes, "\n") {
		_, url, _ := strings.Cut(line, "\t")
		if end := strings.LastIndex(url, " (fetch)"); end > 0 {
			urls[fetchHeadURL(url[:end])] = true
		}
	}
	var found []string
	for _, line := range strings.Split(string(heads), "\n") {
		// <sha> TAB [not-for-merge] TAB [<what> of ]<url>
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) == 3 && IsFullSHA(fields[0]) && urls[fetchHeadRef.ReplaceAllString(fields[2], "")] {
			found = append(found, fields[0])
		}
	}
	return found
}

// fetchHeadRef matches what git puts before the URL in FETCH_HEAD, for
// anything but a remote's HEAD.
var fetchHeadRef = regexp.MustCompile(`^((branch|tag|remote-tracking branch) )?'[^']*' of `)

// urlUser matches the user of a URL or of an scp-like address, up to its
// first "@", as git cuts it off.
var urlUser = regexp.MustCompile(`^(?:([A-Za-z0-9+.-]+://)[^/@]*@|[^/:@]*@([^/:]*:))`)

// fetchHeadURL is a remote's URL as git writes it into FETCH_HEAD. A form git
// writes otherwise matches nothing there.
func fetchHeadURL(url string) string {
	return strings.TrimSuffix(strings.TrimRight(urlUser.ReplaceAllString(url, "$1$2"), "/"), ".git")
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
