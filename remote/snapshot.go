package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
)

// The snapshot's bounds: a bundle over MaxBundleBytes or changes over
// MaxPatchBytes are not shipped, and the job runs locally instead.
const (
	MaxBundleBytes = 2 << 30
	MaxPatchBytes  = 256 << 20
)

// maxBundleBytes and maxPatchBytes are the bounds TakeSnapshot applies; the
// tests lower them, since a real bundle of 2 GiB is not worth making.
var (
	maxBundleBytes int64 = MaxBundleBytes
	maxPatchBytes  int64 = MaxPatchBytes
)

const (
	// bundleName and patchName are the files TakeSnapshot writes in its
	// output directory; the daemon serves them to the worker by these names.
	bundleName = "head.bundle"
	patchName  = "changes.patch"
	// indexName is the temporary index the patch is built in.
	indexName = "index.tmp"
	// lastRef is the ref a worker keeps at the last commit it ran, so git gc
	// keeps the commit and the worker can report it as the one it holds.
	lastRef = "refs/loom/last"
)

// noLocks keeps git from taking optional locks, the checkout's index.lock
// among them, while it only reads.
var noLocks = []string{"GIT_OPTIONAL_LOCKS=0"}

// Snapshot is a checkout's state ready to ship to a worker. Commit is the
// checkout's HEAD. Bundle is the path of a git bundle holding Commit, or ""
// when the worker already has it. Patch is the path of a binary patch of the
// uncommitted and untracked changes, an empty file when nothing changed.
type Snapshot struct {
	Commit string
	Bundle string
	Patch  string
}

// SecretFileError is TakeSnapshot's refusal of a checkout with a file the
// snapshot would carry (an untracked one, or one the patch adds) whose name
// looks like a secret (SecretFile).
type SecretFileError struct {
	Path string
}

func (e *SecretFileError) Error() string {
	return "a file looks like a secret: " + e.Path
}

// ErrNestedRepo is wrapped, with the path, by the error TakeSnapshot returns
// for a checkout with an untracked nested repository: a patch records it as a
// gitlink, which the worker applies as an empty directory.
var ErrNestedRepo = errors.New("an untracked nested repository would ship as an empty directory")

// ErrTooBig is wrapped, with which part and how large, by the error
// TakeSnapshot returns for a snapshot over its bounds.
var ErrTooBig = errors.New("the snapshot is too big to ship")

// runGitTo runs git in dir (no -C for "") through internalexec.GitCommand,
// with env appended to its environment and prep, when non-nil, applied last
// (the worker's way to run git as the job user). Stdout goes to stdout. A
// cancelled or timed-out ctx gives an error that wraps ctx.Err(); any other
// failure wraps the *exec.ExitError (gitExit reads it) and names git's
// stderr.
func runGitTo(ctx context.Context, dir string, prep func(*exec.Cmd), env []string, stdout io.Writer, args ...string) error {
	cmd := internalexec.GitCommand(ctx, dir, args...)
	cmd.Env = append(cmd.Env, env...)
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	if prep != nil {
		prep(cmd)
	}
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("git %s: %w", gitVerb(args), ctxErr)
		}
		return fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// runGit is runGitTo with stdout collected and returned.
func runGit(ctx context.Context, dir string, prep func(*exec.Cmd), env []string, args ...string) (string, error) {
	var out bytes.Buffer
	err := runGitTo(ctx, dir, prep, env, &out, args...)
	return out.String(), err
}

// gitVerb is the subcommand of args, past any leading -c name=value pairs.
func gitVerb(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// gitExit is the exit code of the git process err wraps, or -1 when err is
// not one.
func gitExit(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// HeldCommit is the commit refs/loom/last names in checkout: the one a worker
// holds for the repo. It is "" when the checkout, its .git or the ref is
// absent. prep, when non-nil, is applied to the git command before it runs.
func HeldCommit(ctx context.Context, checkout string, prep func(*exec.Cmd)) (string, error) {
	if _, err := os.Stat(filepath.Join(checkout, ".git")); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("look for %s's .git: %w", checkout, err)
	}
	out, err := runGit(ctx, checkout, prep, noLocks, "rev-parse", "--verify", "--quiet", lastRef+"^{commit}")
	if err != nil {
		if gitExit(err) == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// TakeSnapshot captures checkout's state for a worker, writing head.bundle
// (when the worker lacks HEAD) and changes.patch into outDir, which it makes;
// the daemon passes <job dir>/source/<attempt>. checkout is the working
// tree's top. have is the commit the worker holds for the repo, "" when it
// holds nothing. patterns are a workspace's secret patterns, which add to
// DefaultSecretPatterns.
//
// In order: the untracked files that are not ignored are listed, and one
// that looks like a secret refuses the job (a *SecretFileError) before
// anything is written; HEAD is bundled against have, with no bundle when the
// worker holds HEAD or a commit that contains it, and a full one when the
// repo does not know have, and a bundle that does not hold the commit this
// resolved (HEAD moved meanwhile) is an error; and the uncommitted and
// untracked changes are written as a binary patch through a temporary index
// in outDir, seeded with a copy of the checkout's own index, so that index
// is only read, never written. The files the temporary index adds are
// checked for secrets again before the patch is written, which catches a
// staged secret and one created after the listing. An error leaves nothing
// of its own behind. A cancelled ctx gives an error that wraps ctx.Err().
func TakeSnapshot(ctx context.Context, checkout string, have string, patterns []string, outDir string) (snap Snapshot, err error) {
	outDir, err = filepath.Abs(outDir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("resolve the snapshot directory: %w", err)
	}

	listed, err := runGit(ctx, checkout, nil, noLocks, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return Snapshot{}, err
	}
	untracked := splitNUL(listed)
	if path, found := SecretFile(untracked, patterns); found {
		return Snapshot{}, &SecretFileError{Path: path}
	}

	// The bound is checked on the files' own sizes, before git add hashes
	// any of them into the repo.
	changed, err := changedBytes(ctx, checkout, untracked)
	if err != nil {
		return Snapshot{}, err
	}
	if changed > maxPatchBytes {
		return Snapshot{}, fmt.Errorf("%w: the changes are %d bytes", ErrTooBig, changed)
	}

	revOut, err := runGit(ctx, checkout, nil, noLocks, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return Snapshot{}, err
	}
	commit := strings.TrimSpace(revOut)

	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return Snapshot{}, fmt.Errorf("make %s: %w", outDir, err)
	}
	indexPath := filepath.Join(outDir, indexName)
	bundlePath := filepath.Join(outDir, bundleName)
	patchPath := filepath.Join(outDir, patchName)
	defer func() {
		_ = os.Remove(indexPath)
		_ = os.Remove(indexPath + ".lock")
		if err != nil {
			_ = os.Remove(bundlePath)
			_ = os.Remove(patchPath)
			_ = os.Remove(outDir) // only when empty
		}
	}()
	snap = Snapshot{Commit: commit, Patch: patchPath}

	bundle, exclude, err := wantBundle(ctx, checkout, commit, have)
	if err != nil {
		return Snapshot{}, err
	}
	if bundle {
		est, err := bundleEstimate(ctx, checkout, commit, exclude)
		if err != nil {
			return Snapshot{}, err
		}
		if est > maxBundleBytes {
			return Snapshot{}, fmt.Errorf("%w: the bundle is about %d bytes", ErrTooBig, est)
		}
		args := []string{"bundle", "create", "--quiet", bundlePath, "HEAD"}
		if exclude != "" {
			args = append(args, "^"+exclude)
		}
		if _, err := runGit(ctx, checkout, nil, noLocks, args...); err != nil {
			return Snapshot{}, err
		}
		// The bundle holds whatever HEAD is when it is written, and the
		// agent keeps working in the checkout while this runs.
		if err := checkBundleHead(ctx, checkout, bundlePath, commit); err != nil {
			return Snapshot{}, err
		}
		if err := checkBundleSize(bundlePath); err != nil {
			return Snapshot{}, err
		}
		snap.Bundle = bundlePath
	}

	// The patch is built in an index of its own: a copy of the checkout's
	// (or HEAD's tree), which git add -A then brings to the working tree's
	// state, and the diff against the commit is the patch. The checkout's real
	// index is only read, never written or locked.
	idxEnv := []string{"GIT_INDEX_FILE=" + indexPath, "GIT_OPTIONAL_LOCKS=0"}
	if err := seedIndex(ctx, checkout, commit, indexPath, idxEnv); err != nil {
		return Snapshot{}, err
	}
	// core.splitIndex=false: a copy of a split index still reads its shared
	// part from the checkout's .git, and a plain add would write a new
	// sharedindex.<sha> there.
	if _, err := runGit(ctx, checkout, nil, idxEnv, "-c", "core.splitIndex=false", "add", "-A"); err != nil {
		return Snapshot{}, err
	}
	// The patch holds more than the untracked listing covered: a file staged
	// in the checkout's index, and one created since the listing. Check what
	// the patch adds before it is written.
	added, err := runGit(ctx, checkout, nil, idxEnv, "diff", "--cached", "--raw", "--diff-filter=A", "-z", "--no-renames", commit, "--")
	if err != nil {
		return Snapshot{}, err
	}
	paths, nested := addedPaths(added)
	if path, found := SecretFile(paths, patterns); found {
		return Snapshot{}, &SecretFileError{Path: path}
	}
	if nested != "" {
		return Snapshot{}, fmt.Errorf("%w: %s", ErrNestedRepo, nested)
	}
	f, err := os.OpenFile(patchPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return Snapshot{}, fmt.Errorf("create %s: %w", patchPath, err)
	}
	// The user's diff config must not change what the worker applies: the
	// prefixes are pinned and no external diff or textconv runs.
	diffErr := runGitTo(ctx, checkout, nil, idxEnv, f,
		"-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false",
		"diff", "--cached", "--binary", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv",
		"--no-renames", "--src-prefix=a/", "--dst-prefix=b/", commit, "--")
	if closeErr := f.Close(); diffErr == nil {
		diffErr = closeErr
	}
	if diffErr != nil {
		return Snapshot{}, diffErr
	}
	fi, err := os.Stat(patchPath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("size the patch: %w", err)
	}
	if fi.Size() > maxPatchBytes {
		return Snapshot{}, fmt.Errorf("%w: the changes are %d bytes", ErrTooBig, fi.Size())
	}
	return snap, nil
}

// addedPaths reads the -z --raw output of a diff of added files: each entry
// is ":oldmode newmode oldsha newsha status", a NUL, then the path and a NUL.
// It returns the paths, and the first one added as a gitlink (mode 160000),
// "" when there is none.
func addedPaths(raw string) (paths []string, gitlink string) {
	f := splitNUL(raw)
	for i := 0; i+1 < len(f); i += 2 {
		paths = append(paths, f[i+1])
		if gitlink == "" {
			if m := strings.Fields(f[i]); len(m) > 1 && m[1] == "160000" {
				gitlink = f[i+1]
			}
		}
	}
	return paths, gitlink
}

// seedIndex makes the temporary index at indexPath: a copy of the
// checkout's own index, which keeps its stat data so that git add -A hashes
// only what changed, or HEAD's tree (commit) when the checkout has no index.
// The checkout's index is only read. A split index's copy is read fine (git
// takes its shared part from the checkout's .git), but writing it would add a
// sharedindex.<sha> file there, so the caller's add turns core.splitIndex
// off. env is the environment of the git command that reads the tree.
func seedIndex(ctx context.Context, checkout, commit, indexPath string, env []string) error {
	out, err := runGit(ctx, checkout, nil, noLocks, "rev-parse", "--git-path", "index")
	if err != nil {
		return err
	}
	realIndex := strings.TrimSuffix(out, "\n")
	if !filepath.IsAbs(realIndex) {
		realIndex = filepath.Join(checkout, realIndex)
	}
	src, err := os.Open(realIndex)
	if errors.Is(err, fs.ErrNotExist) {
		_, err := runGit(ctx, checkout, nil, env, "read-tree", commit)
		return err
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", realIndex, err)
	}
	defer src.Close()
	// Git trusts an entry whose stat data matches unless the entry is as new
	// as the index file ("racily clean"), so the copy keeps the original's
	// modification time, read before the copy: a later one would make an edit
	// of the same size in the same clock tick as the index's write look
	// unchanged to git add, and leave it out of the patch.
	srcInfo, err := src.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", realIndex, err)
	}
	dst, err := os.OpenFile(indexPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", indexPath, err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return fmt.Errorf("copy %s: %w", realIndex, err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("write %s: %w", indexPath, err)
	}
	if err := os.Chtimes(indexPath, srcInfo.ModTime(), srcInfo.ModTime()); err != nil {
		return fmt.Errorf("date %s: %w", indexPath, err)
	}
	return nil
}

// errHeadMoved is the error for a bundle that does not hold the commit the
// snapshot resolved.
var errHeadMoved = errors.New("HEAD moved during the snapshot")

// checkBundleHead requires the HEAD of the bundle at bundlePath to be
// commit. git bundle create reads HEAD when it runs, not the commit
// TakeSnapshot resolved earlier, so an agent that amends, resets or switches
// branch in the checkout meanwhile leaves a bundle without the commit the
// worker will check out.
func checkBundleHead(ctx context.Context, checkout, bundlePath, commit string) error {
	out, err := runGit(ctx, checkout, nil, noLocks, "bundle", "list-heads", bundlePath)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "HEAD" {
			if f[0] == commit {
				return nil
			}
			return errHeadMoved
		}
	}
	return errHeadMoved
}

// wantBundle says whether the worker needs a bundle, and the commit to leave
// out of it (exclude, "" for a full bundle). It needs none when it holds
// commit or a commit that contains it; it needs a full one when have is not
// a commit ID or the repo does not know it. have comes from the worker, so
// only a hex ID is ever given to git.
func wantBundle(ctx context.Context, checkout, commit, have string) (bundle bool, exclude string, err error) {
	switch {
	case !isHex(have):
		return true, "", nil
	case have == commit:
		return false, "", nil
	}
	if _, err := runGit(ctx, checkout, nil, noLocks, "rev-parse", "--verify", "--quiet", have+"^{commit}"); err != nil {
		if gitExit(err) == 1 {
			return true, "", nil
		}
		return false, "", err
	}
	_, err = runGit(ctx, checkout, nil, noLocks, "merge-base", "--is-ancestor", commit, have)
	switch {
	case err == nil:
		return false, "", nil
	case gitExit(err) == 1:
		return true, have, nil
	}
	return false, "", err
}

// isHex reports whether s is the 40 or 64 lower-case hex digits of a commit
// ID, which is all that is safe to give git from a worker.
func isHex(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// splitNUL splits git's -z output into its non-empty names.
func splitNUL(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// changedBytes is the combined size of the files the patch will carry: the
// untracked files listed and the tracked files that differ from HEAD. A
// deleted file, a directory (an untracked repo) and anything else that is
// not a regular file counts nothing. The tracked files come from plumbing,
// git diff-index, which never refreshes or writes the checkout's index (the
// porcelain git diff does, under index.lock, whenever an entry's stat data
// is stale, and GIT_OPTIONAL_LOCKS does not stop it); it lists a file with
// stale stat data and the same content too, which only over-counts.
func changedBytes(ctx context.Context, checkout string, untracked []string) (int64, error) {
	diffed, err := runGit(ctx, checkout, nil, noLocks, "diff-index", "--name-only", "-z", "--no-renames", "HEAD", "--")
	if err != nil {
		return 0, err
	}
	var total int64
	for _, name := range append(splitNUL(diffed), untracked...) {
		fi, err := os.Lstat(filepath.Join(checkout, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("size %s: %w", name, err)
		}
		if fi.Mode().IsRegular() {
			total += fi.Size()
		}
	}
	return total, nil
}

// bundleEstimate is the disk size git reports for the objects a bundle of
// commit would hold, without those reachable from exclude when it is not
// "". It is made before the bundle is, so a full bundle of a large history
// is refused without being written to the host's disk first.
func bundleEstimate(ctx context.Context, checkout, commit, exclude string) (int64, error) {
	args := []string{"rev-list", "--objects", "--disk-usage", commit}
	if exclude != "" {
		args = append(args, "^"+exclude)
	}
	out, err := runGit(ctx, checkout, nil, noLocks, args...)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("size the bundle: git rev-list printed %q", strings.TrimSpace(out))
	}
	return n, nil
}

// checkBundleSize refuses the written bundle at path when it is over the
// bound.
func checkBundleSize(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("size the bundle: %w", err)
	}
	if fi.Size() > maxBundleBytes {
		return fmt.Errorf("%w: the bundle is %d bytes", ErrTooBig, fi.Size())
	}
	return nil
}

// ApplySnapshot makes checkout match s: the state TakeSnapshot captured. It
// makes checkout with git init when it has no .git, and then, in order:
// fetches s.Bundle's HEAD when there is a bundle; checks out s.Commit
// detached, with --force, since the last job may have left a tracked file
// modified; resets hard; cleans untracked files with -fd, never -x, so an
// ignored build directory such as target/ survives from job to job; applies
// s.Patch when it is not empty; and points refs/loom/last at s.Commit.
// s.Bundle and s.Patch must be readable by the user prep runs git as. It
// does not run direnv allow, which is the worker's.
//
// prep, when non-nil, is applied to every git command before it runs, so a
// worker started as root can run them as the job user, which then owns what
// they write. A cancelled ctx gives an error that wraps ctx.Err().
func ApplySnapshot(ctx context.Context, checkout string, s Snapshot, prep func(*exec.Cmd)) error {
	if !isHex(s.Commit) {
		return fmt.Errorf("snapshot: %q is not a commit ID", s.Commit)
	}
	checkout, err := filepath.Abs(checkout)
	if err != nil {
		return fmt.Errorf("resolve the checkout: %w", err)
	}
	if _, err := os.Stat(filepath.Join(checkout, ".git")); errors.Is(err, fs.ErrNotExist) {
		if _, err := runGit(ctx, "", prep, nil, "init", "--quiet", checkout); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("look for %s's .git: %w", checkout, err)
	}

	var steps [][]string
	if s.Bundle != "" {
		bundle, err := filepath.Abs(s.Bundle)
		if err != nil {
			return fmt.Errorf("resolve the bundle: %w", err)
		}
		steps = append(steps, []string{"-c", "gc.auto=0", "-c", "maintenance.auto=false", "fetch", "--quiet", bundle, "HEAD"})
	}
	steps = append(steps,
		[]string{"checkout", "--quiet", "--force", "--detach", s.Commit},
		[]string{"reset", "--quiet", "--hard"},
		[]string{"clean", "-fdq"},
	)
	if s.Patch != "" {
		fi, err := os.Stat(s.Patch)
		if err != nil {
			return fmt.Errorf("look at the patch: %w", err)
		}
		if fi.Size() > 0 {
			patch, err := filepath.Abs(s.Patch)
			if err != nil {
				return fmt.Errorf("resolve the patch: %w", err)
			}
			steps = append(steps, []string{"apply", "--binary", patch})
		}
	}
	steps = append(steps, []string{"update-ref", lastRef, s.Commit})

	for _, args := range steps {
		if _, err := runGit(ctx, checkout, prep, nil, args...); err != nil {
			return err
		}
	}
	return nil
}
