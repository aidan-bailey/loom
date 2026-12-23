package session

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/tmux"
)

// OrphanCandidate describes a worktree directory found on disk that no
// loaded Instance refers to — typically the consequence of state.json
// being overwritten without removing the underlying worktree, or a
// crash mid-cleanup. Each field is populated to the extent possible
// from the filesystem and a quick git probe; downstream code uses this
// to reconstruct an InstanceData entry without losing the user's work.
type OrphanCandidate struct {
	// WorktreePath is the absolute path of the orphaned worktree.
	WorktreePath string
	// BranchName is the sanitized branch this worktree was created on,
	// recovered by stripping the trailing `_<hex>` timestamp suffix
	// from the worktree directory name.
	BranchName string
	// RepoPath is the main repository's working tree (resolved via
	// `git -C <worktreePath> rev-parse --git-common-dir`). Discovery
	// drops candidates where this lookup fails, unless a kill's marker
	// names the repository — there's no way to reconstruct a usable
	// Instance without it.
	RepoPath string
	// BaseCommitSHA is the worktree's current HEAD, captured as the
	// recovered instance's diff-stats baseline. Without it, the diff
	// pipeline emits "base commit SHA not set" warnings on every
	// metadata tick until the user pause+resumes the instance.
	BaseCommitSHA string
	// Title is the humanized branch leaf (e.g. branch
	// "aidanb/example-jupyter-notebook" → title "example jupyter
	// notebook"). Used as the recovered instance's display title.
	Title string
	// HasLiveTmux reports whether a tmux session named
	// loom_<sanitized-title> is currently running. When true, recovery
	// can adopt the live PTY rather than spawning a new one.
	HasLiveTmux bool
	// Account is the account a live session's agent runs on
	// (liveSessionAccount), so adopting it keeps the account it is
	// billed to; "" (the default account) without a live session, whose
	// account nothing on disk records.
	Account string
	// HasUncommittedChanges reports whether the worktree has uncommitted
	// edits (git status --porcelain). True (conservatively, on probe
	// error) keeps an orphan in the needs-review bucket so auto-clean
	// never discards unsaved work. False for a Left tree, which isn't
	// asked: the user decides about it whatever the answer.
	HasUncommittedChanges bool
	// Left reports that a kill left this tree on disk because it held work
	// it couldn't keep (git.MarkLeftTree). The tree may read clean, so only
	// the user deletes it.
	Left bool
}

// OrphanDisposition tells reconcileOrphans how to handle a candidate.
type OrphanDisposition int

const (
	// DisposeClean means dead tmux and no uncommitted changes — a stale
	// leftover. Auto-remove the worktree (branch preserved).
	DisposeClean OrphanDisposition = iota
	// DisposeReview means live tmux, uncommitted changes, or a tree a kill
	// left — surface inline as a Recoverable entry for the user to recover
	// or discard.
	DisposeReview
)

// Disposition buckets a candidate. Any signal of life (a running agent or
// unsaved edits), or a kill's word that the tree holds work, routes to
// review; everything else is safe to auto-clean.
func (c OrphanCandidate) Disposition() OrphanDisposition {
	if c.HasLiveTmux || c.HasUncommittedChanges || c.Left {
		return DisposeReview
	}
	return DisposeClean
}

// orphanProbeTimeout caps each git/tmux subprocess invocation during
// discovery. Discovery runs once at startup and shouldn't add
// noticeable latency even with many worktrees. A var, not a const, so
// tests can shorten it.
var orphanProbeTimeout = 3 * time.Second

// orphanProbeWaitDelay is how much longer a probe that reads a tree's files
// waits for a filter that outlives the git that ran it: the deadline ends
// git, not the filter, which can hold git's output open for ever.
const orphanProbeWaitDelay = time.Second

// probeWorktreeRepo resolves a worktree's main-repo working tree and
// HEAD commit sha. Defined as a package-level variable so tests can
// stub it out without setting up real `git init`/`git worktree`
// fixtures — every other piece of orphan discovery (path parsing,
// claimed-paths filtering, tmux liveness via the injected Executor)
// is exercisable without a git binary on disk.
var probeWorktreeRepo = func(worktreePath string) (repoPath, headSHA string, err error) {
	// Reject directories that are not themselves a worktree root. The
	// git probes below succeed for ANY directory that resolves into a
	// repo — including a plain subdirectory of an enclosing repo (e.g.
	// <repo>/.loom/worktrees/<user>/stray when the workspace itself is a
	// git repo) — which would surface a bogus orphan pointing at the main
	// repo's working tree. A real worktree always has a `.git` entry.
	if !isGitWorktreeRoot(worktreePath) {
		return "", "", fmt.Errorf("%s is not a git worktree root", worktreePath)
	}
	repo, err := findMainRepoForWorktree(worktreePath)
	if err != nil {
		return "", "", err
	}
	head, err := readWorktreeHEAD(worktreePath)
	if err != nil {
		return "", "", err
	}
	return repo, head, nil
}

// probeWorktreeDirty reports whether the worktree has uncommitted changes.
// The answer decides whether the tree is deleted, so git.DirtyStatusArgs pins
// what would make a tree that holds work read clean: a user's
// status.showUntrackedFiles=no, a submodule's ignore setting, git's caches.
// Package-level var so tests stub it without a git fixture (mirrors
// probeWorktreeRepo). On any git error, or a warning that git may not have
// read all of the tree (git.UnreadWarning), it returns true — the safe
// default that routes an unverifiable worktree to needs-review instead of
// auto-clean.
var probeWorktreeDirty = func(worktreePath string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), orphanProbeTimeout)
	defer cancel()
	cmd := internalexec.GitCommand(ctx, worktreePath, git.DirtyStatusArgs()...)
	// Only a look: a status otherwise takes index.lock and writes the index
	// back, here without the untracked cache its arguments turn off.
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
	cmd.WaitDelay = orphanProbeWaitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || git.UnreadWarning(stderr.String()) != "" {
		return true
	}
	return len(strings.TrimSpace(string(out))) > 0
}

// DiscoverOrphans scans configDir's worktrees directory and returns
// every entry that is not referenced by claimedPaths. Each returned
// candidate is enriched with the branch name, repo path (best-effort),
// humanized title, and a tmux liveness probe.
//
// claimedPaths is the set of WorktreePaths already accounted for in
// state.json — typically built by the caller from
// instance.GetGitWorktree().GetWorktreePath() across the loaded list.
// Paths are compared after resolving symlinks (worktreeKey), so a record's
// spelling of its path need not match the walk's.
//
// Returns an empty slice (not nil) when configDir has no worktree dir
// or no orphans exist. Errors from individual worktree probes are
// logged but do not abort discovery; the function only returns an
// error when the worktrees directory itself is unreadable for a
// non-NotExist reason.
func DiscoverOrphans(configDir string, claimedPaths map[string]bool, cmdExec internalexec.Executor) ([]OrphanCandidate, error) {
	worktreesDir := filepath.Join(configDir, "worktrees")

	if _, err := os.Stat(worktreesDir); err != nil {
		if os.IsNotExist(err) {
			return []OrphanCandidate{}, nil
		}
		return nil, fmt.Errorf("read worktrees dir: %w", err)
	}

	// Compare by canonical path: a record may spell its worktree through a
	// symlink (a repo reached under two paths), and a claimed tree read as
	// unclaimed is auto-removed when clean (DisposeClean), ignored files
	// and all, or listed a second time when dirty. Paused sessions keep
	// their trees under a dead session, so either would be common.
	claimed := make(map[string]bool, len(claimedPaths))
	for p, ok := range claimedPaths {
		if ok {
			claimed[worktreeKey(p)] = true
		}
	}

	// The layout mirrors session/git/worktree.go's resolveWorktreePaths:
	// <worktreesDir>/<sanitized branchPrefix+title>_<hex>. The default
	// BranchPrefix ("{username}/") yields one intermediate directory, but
	// an empty prefix yields none and a multi-slash prefix yields several
	// — so walk recursively instead of assuming a fixed depth. A directory
	// is a worktree candidate when it carries the generated `_<hex>`
	// suffix or is itself a git worktree root; anything else is a prefix
	// directory to descend into (bounded, so a runaway tree can't hang
	// startup).
	out := make([]OrphanCandidate, 0)
	// walk returns how many candidates it surfaced beneath dir.
	var walk func(dir, relPrefix string, depth int) int
	walk = func(dir, relPrefix string, depth int) int {
		entries, err := os.ReadDir(dir)
		if err != nil {
			log.For("session").Warn("orphan_scan.read_dir_failed", "dir", dir, "err", err)
			return 0
		}
		added := 0
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			path := filepath.Join(dir, e.Name())
			if claimed[worktreeKey(path)] {
				continue
			}
			_, hasSuffix := stripTimestampSuffix(e.Name())
			if hasSuffix || isGitWorktreeRoot(path) {
				cand, ok := buildOrphanCandidate(path, relPrefix, e.Name(), cmdExec)
				if !ok {
					// Discovery dropped the candidate because we can't
					// reconstruct a recoverable instance from it (typically
					// a stale dir whose underlying repo was deleted).
					// Skipping is safe — CleanupOrphanedSessions will sweep
					// the tmux session if one exists.
					continue
				}
				out = append(out, cand)
				added++
				continue
			}
			// Not a generated worktree dir: descend, then — below the
			// top level, matching the historical two-level behavior —
			// fall back to surfacing the dir itself under its raw name
			// (probe-gated) when nothing was found beneath, so the user
			// can still discard strays that sit at the worktree level.
			sub := 0
			if depth < maxOrphanScanDepth {
				sub = walk(path, filepath.Join(relPrefix, e.Name()), depth+1)
			}
			added += sub
			if sub == 0 && depth >= 1 {
				if cand, ok := buildOrphanCandidate(path, relPrefix, e.Name(), cmdExec); ok {
					out = append(out, cand)
					added++
				}
			}
		}
		return added
	}
	walk(worktreesDir, "", 0)
	return out, nil
}

// maxOrphanScanDepth bounds how many prefix directories DiscoverOrphans
// descends through below <configDir>/worktrees before giving up. Branch
// prefixes rarely contain more than one or two slashes.
const maxOrphanScanDepth = 4

// buildOrphanCandidate reconstructs the metadata for one orphaned
// worktree. Returns ok=false when the worktree is unrecoverable — its
// repo can't be located or its HEAD can't be read — so the caller
// drops it instead of surfacing a candidate the user can't actually
// recover. For a tree a kill left (git.ReadLeftMark) the marker names the
// repository, unless that one is gone and git names another, and the branch,
// whatever the directory's name says, and the HEAD when git can't answer. Only a marker without a repository then
// drops it, with a warning.
func buildOrphanCandidate(worktreePath, userPrefix, leafDirName string, cmdExec internalexec.Executor) (OrphanCandidate, bool) {
	branchLeaf, suffixOK := stripTimestampSuffix(leafDirName)
	if !suffixOK {
		// Directory doesn't match the `_<hex>` convention. Keep the
		// raw leaf — the git probes below still gate whether we
		// surface this candidate, so non-loom dirs (like a stray
		// `.git` clone) won't pass through.
		branchLeaf = leafDirName
	}
	branchName := branchLeaf
	if userPrefix != "" {
		branchName = filepath.Join(userPrefix, branchLeaf)
	}

	mark, left := git.ReadLeftMark(worktreePath)
	repoPath, headSHA, err := probeWorktreeRepo(worktreePath)
	switch {
	case err == nil:
	case left && mark.Repo != "":
		log.For("session").Debug("orphan_scan.probe_failed_left", "worktree", worktreePath, "err", err)
		headSHA = mark.Head
	case left:
		log.For("session").Warn("orphan_scan.left_tree_unreadable", "worktree", worktreePath, "why", mark.Why, "err", err)
		return OrphanCandidate{}, false
	default:
		log.For("session").Debug("orphan_scan.probe_failed", "worktree", worktreePath, "err", err)
		return OrphanCandidate{}, false
	}
	// The kill knew both. The directory's name has the branch in lower case,
	// and a bare repository's worktree resolves to the directory around it.
	// But a repository moved since then is where git says.
	if _, statErr := os.Stat(mark.Repo); mark.Repo != "" && (err != nil || !os.IsNotExist(statErr)) {
		repoPath = mark.Repo
	}
	if mark.Branch != "" {
		branchName = mark.Branch
	}

	// Prefer the exact title recorded at creation (sidecar) over the
	// lossy humanized branch leaf. The exact title also makes the tmux
	// liveness probe reliable: the live session is named
	// ToLoomTmuxName(originalTitle), which the humanized title cannot
	// reproduce once the branch name has been lowercased/dash-collapsed.
	title := HumanizeBranchLeaf(branchName)
	if exact, ok := readTitleSidecar(worktreePath); ok {
		title = exact
	}
	live := CheckTmuxAlive(title, cmdExec)
	acct := ""
	if live {
		acct = liveSessionAccount(title, cmdExec)
	}
	return OrphanCandidate{
		WorktreePath:          worktreePath,
		BranchName:            branchName,
		RepoPath:              repoPath,
		BaseCommitSHA:         headSHA,
		Title:                 title,
		HasLiveTmux:           live,
		Account:               acct,
		HasUncommittedChanges: !left && probeWorktreeDirty(worktreePath),
		Left:                  left,
	}, true
}

// readTitleSidecar reads the original instance title recorded beside a
// worktree at creation time. Returns ok=false when the sidecar is absent
// (worktrees created before this existed) or empty, so the caller falls
// back to the humanized branch leaf.
func readTitleSidecar(worktreePath string) (string, bool) {
	data, err := os.ReadFile(git.WorktreeTitleSidecarPath(worktreePath))
	if err != nil {
		return "", false
	}
	title := strings.TrimSpace(string(data))
	if title == "" {
		return "", false
	}
	return title, true
}

// minTimestampNanos / maxTimestampNanos bound the values accepted as a
// generated worktree suffix. resolveWorktreePaths appends
// fmt.Sprintf("%x", time.Now().UnixNano()), which for any realistic
// launch date is a ~15-16 hex-digit value in this window. Requiring the
// trailing token to parse as a plausible nanosecond timestamp — not just
// "is hex" — prevents human branch leaves that happen to end in a hex
// token (issue_1234, pr_42, bugfix_deadbeef) from being mistaken for the
// suffix and silently mangled.
const (
	minTimestampNanos = 1_420_000_000_000_000_000 // ~2015-01-01
	maxTimestampNanos = 4_200_000_000_000_000_000 // ~2103-01-01
)

// WorktreeCreatedAt reads when a worktree was made from the `_<hex
// UnixNano>` suffix resolveWorktreePaths gave its directory. ok is false
// when the name carries no plausible suffix (not a generated worktree).
func WorktreeCreatedAt(worktreePath string) (time.Time, bool) {
	name := filepath.Base(worktreePath)
	idx := strings.LastIndex(name, "_")
	if idx <= 0 {
		return time.Time{}, false
	}
	n, ok := parseTimestampSuffix(name[idx+1:])
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(0, int64(n)).UTC(), true
}

// stripTimestampSuffix removes the trailing `_<hex-timestamp>` segment
// that resolveWorktreePaths appends. Returns ok=false when the input has
// no underscore, or when the trailing token is not a plausible generated
// timestamp — those directories aren't loom-managed (or the underscore is
// part of the branch name), so the caller should use the raw name.
//
// Splits from the right so branch names containing underscores
// (e.g. "feature_x") still recover correctly.
func stripTimestampSuffix(name string) (string, bool) {
	idx := strings.LastIndex(name, "_")
	if idx <= 0 {
		return name, false
	}
	suffix := name[idx+1:]
	if !looksLikeTimestampSuffix(suffix) {
		return name, false
	}
	return name[:idx], true
}

// looksLikeTimestampSuffix reports whether s is hex AND parses as a
// nanosecond timestamp within the plausible window. A token too short
// (small magnitude) or too long (overflows uint64) is rejected.
func looksLikeTimestampSuffix(s string) bool {
	_, ok := parseTimestampSuffix(s)
	return ok
}

// parseTimestampSuffix is the nanosecond timestamp s encodes, when s is
// hex and within the plausible window (looksLikeTimestampSuffix).
func parseTimestampSuffix(s string) (uint64, bool) {
	if !isHexString(s) {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0, false // more than 16 hex digits — not a UnixNano value
	}
	return n, n >= minTimestampNanos && n <= maxTimestampNanos
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// HumanizeBranchLeaf turns a branch name into a plausible display
// title by taking the last `/`-segment and replacing dashes with
// spaces. e.g. "aidanb/example-jupyter-notebook" → "example jupyter
// notebook". This is the lossy fallback used when the original title
// is unrecoverable; users can rename via the existing rename flow if
// the auto-derived title is wrong.
func HumanizeBranchLeaf(branch string) string {
	parts := strings.Split(branch, "/")
	leaf := parts[len(parts)-1]
	return strings.ReplaceAll(leaf, "-", " ")
}

// isGitWorktreeRoot reports whether dir is the root of a git worktree
// (linked or main) rather than an arbitrary subdirectory that merely
// resolves into a repo. A linked worktree has a `.git` FILE
// (containing "gitdir: ..."); the main repo has a `.git` DIRECTORY. A
// plain subdir of a repo has neither, so this distinguishes a genuine
// orphaned worktree from a stray directory under worktrees/.
func isGitWorktreeRoot(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// findMainRepoForWorktree returns the working tree of the main
// repository that owns the given worktree path. Implementation parallels
// session/git's findMainRepoRoot but is duplicated here to avoid an
// import cycle for one helper.
func findMainRepoForWorktree(worktreePath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), orphanProbeTimeout)
	defer cancel()
	cmd := internalexec.GitCommand(ctx, worktreePath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	commonDir := strings.TrimSpace(string(out))
	if commonDir == "" {
		return "", fmt.Errorf("git returned empty common-dir for %s", worktreePath)
	}
	// `--git-common-dir` returns the .git dir of the main repo;
	// stripping its parent yields the working tree.
	return filepath.Dir(commonDir), nil
}

// readWorktreeHEAD returns the worktree's current HEAD commit SHA via
// `git rev-parse HEAD`. Used as the recovered instance's
// BaseCommitSHA so its diff pipeline doesn't emit "base commit SHA
// not set" errors on every metadata tick. Empty branches (no commits
// yet) return an error from git, which buildOrphanCandidate treats as
// "corrupt — drop this candidate."
func readWorktreeHEAD(worktreePath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), orphanProbeTimeout)
	defer cancel()
	cmd := internalexec.GitCommand(ctx, worktreePath, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", fmt.Errorf("git returned empty HEAD sha for %s", worktreePath)
	}
	return sha, nil
}

// RemoveOrphanWorktree removes an orphaned worktree directory while
// preserving its branch (git worktree remove -f deletes the working tree
// but never the branch). Used to auto-clean stale leftovers during
// reconciliation. -f is required because the worktree may hold tracked
// edits we have already decided to discard, or git may consider it dirty.
//
// A stale "initializing" lock (an interrupted `git worktree add`) is
// removed first; any lock loom respects returns a *git.LockedError
// (errors.Is git.ErrWorktreeLocked) with the tree untouched.
func RemoveOrphanWorktree(repoPath, worktreePath string) error {
	if err := git.RefuseLocked(repoPath, worktreePath, nil); err != nil {
		return err
	}
	// Not orphanProbeTimeout: that bounds cheap probes. A remove walks and
	// unlinks the whole tree, and killing it at a short deadline leaves a
	// half-removed worktree (.git gone, sources partly present) — see
	// git.WorktreeRemoveTimeout.
	ctx, cancel := context.WithTimeout(context.Background(), git.WorktreeRemoveTimeout())
	defer cancel()
	cmd := internalexec.GitCommand(ctx, repoPath, "worktree", "remove", "-f", worktreePath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("remove worktree %s: %w (%s)", worktreePath, err, strings.TrimSpace(string(out)))
	}
	// Drop the title sidecar so it doesn't linger beside a now-removed
	// worktree — otherwise a later orphan scan of the (now-gone) path
	// leaves a dangling <path>.loom-title file forever.
	git.RemoveTitleSidecar(worktreePath)
	return nil
}

// InstanceDataFromOrphan reconstructs InstanceData for an orphan candidate.
// IsExistingBranch is always true so a later Kill (discard) removes only the
// worktree, never the branch. Status is left zero (Running); callers override
// it (Recoverable for the inline placeholder, Running for recovery).
//
// CreatedAt is when the worktree was made (WorktreeCreatedAt), not when it
// was discovered: the instance's ID derives from it, so every daemon and
// every load must read the same value from the same worktree.
func InstanceDataFromOrphan(cand OrphanCandidate, program string) InstanceData {
	now := time.Now()
	created, ok := WorktreeCreatedAt(cand.WorktreePath)
	if !ok {
		created = now
	}
	return InstanceData{
		SchemaVersion: CurrentSchemaVersion,
		Title:         cand.Title,
		Path:          cand.RepoPath,
		Branch:        cand.BranchName,
		CreatedAt:     created,
		UpdatedAt:     now,
		Program:       program,
		Account:       cand.Account,
		Worktree: GitWorktreeData{
			RepoPath:         cand.RepoPath,
			WorktreePath:     cand.WorktreePath,
			SessionName:      cand.Title,
			BranchName:       cand.BranchName,
			BaseCommitSHA:    cand.BaseCommitSHA,
			IsExistingBranch: true,
		},
	}
}

// SanitizedToTmuxName mirrors tmux.ToLoomTmuxName. Re-exporting the
// computation here keeps orphan discovery self-contained — callers
// don't have to reach into the tmux package directly.
func SanitizedToTmuxName(title string) string {
	return tmux.ToLoomTmuxName(title)
}
