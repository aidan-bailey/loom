package git

import (
	"fmt"
	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"io/fs"
	"path/filepath"
	"sync"
	"time"
)

// CommandRunner is an alias for internal/exec.Executor. Kept as a type alias
// so git-package callers keep the familiar name while the concrete interface
// lives in a leaf package shared with cmd/.
type CommandRunner = internalexec.Executor

// DefaultRunner returns the production subprocess runner.
func DefaultRunner() CommandRunner { return internalexec.Default{} }

func getWorktreeDirectory(configDir string) (string, error) {
	if configDir == "" {
		var err error
		configDir, err = config.GetConfigDir()
		if err != nil {
			return "", err
		}
	}

	return filepath.Join(configDir, "worktrees"), nil
}

// GitWorktree manages git worktree operations for a session
type GitWorktree struct {
	// Path to the repository
	repoPath string
	// Path to the worktree
	worktreePath string
	// Name of the session
	sessionName string
	// Branch name for the worktree
	branchName string
	// baseRef is WorktreeSpec.BaseRef, read once by setupNewWorktree.
	baseRef string
	// refMu guards baseCommitSHA and stashRef. Writers run on tea.Cmd
	// goroutines (Setup during Start/Resume, SetStashRef during Resume)
	// while Instance.Snapshot and diff refreshes read concurrently from
	// the metadata tick — without this, that's a data race. Never held
	// across subprocess I/O.
	refMu sync.Mutex
	// Base commit hash for the worktree
	baseCommitSHA string
	// isExistingBranch is true if the branch existed before the session was created.
	// When true, the branch will not be deleted on cleanup. Guarded by
	// refMu: a new session's Setup sets it on the start's goroutine while
	// Instance.Snapshot reads it from another.
	isExistingBranch bool
	// forNewSession marks a worktree built for a session being created
	// (NewGitWorktreeFromSpec) whose first Setup has not run yet. That Setup
	// treats a branch it finds already there as pre-existing; a later Setup
	// of the same worktree is a rebuild over the session's own branch.
	// Guarded by refMu.
	forNewSession bool
	// trashed is where Cleanup moved the tree, for a background job to
	// delete (see worktree_trash.go); "" until it moves one. Guarded by
	// refMu.
	trashed string
	// branchCreated records that this GitWorktree's own Setup created the
	// branch (guarded by refMu). Only such a branch may be deleted when
	// the session then fails to start: Setup also checks out a branch
	// left behind by an earlier session with the same title, whose
	// commits were never this session's. Never persisted.
	branchCreated bool
	// baseNotice is what a new session's Setup found about its base that
	// the user must hear: a base branch that has diverged from origin's.
	// Guarded by refMu. Never persisted.
	baseNotice error
	// stashRef is the commit SHA of the stash an older build's Pause
	// created for this worktree's uncommitted changes, or "" if none is
	// pending (Pause now keeps the worktree and stashes nothing). Set by
	// that Pause (via StashChanges), cleared by Instance.Resume
	// after a clean ApplyStash, or seeded from persisted
	// GitWorktreeData.StashRef when rehydrating a Paused instance from
	// disk (FromInstanceData, fromInstanceDataPaused).
	stashRef string
	// configDir is the resolved config directory for workspace-scoped worktrees.
	configDir string
	// runner executes git/gh subprocesses; injected so tests can mock them.
	runner CommandRunner

	// untrackedCacheMu guards the fields below. The cache short-circuits
	// `git ls-files --others --exclude-standard` on back-to-back Diff
	// calls — that subprocess runs on every metadata tick and is pure
	// overhead once we know there are no new untracked files.
	untrackedCacheMu sync.Mutex
	// untrackedCheckedAt is zero when no check has been recorded.
	untrackedCheckedAt time.Time
	// untrackedHadAny is the result of the most recent ls-files probe.
	untrackedHadAny bool

	// probeMu serializes the diff probe's writes to its private index (see
	// prepareProbe) and guards the fields below. Held across the copy and
	// the add -N subprocess, never across the diff itself.
	probeMu sync.Mutex
	// probeIndex is the private index last prepared, "" before the first
	// probe; probeIndexFrom is the real index it was copied from, nil when
	// the worktree had none.
	probeIndex     string
	probeIndexFrom fs.FileInfo
}

// untrackedCacheTTL caps how long an untracked-file check is trusted.
// Short enough that newly-created files appear in diff stats within a few
// ticks; long enough to skip the ls-files subprocess on the majority of
// metadata ticks. Tests rewind the cache timestamp directly rather than
// tightening this value.
var untrackedCacheTTL = 2 * time.Second

func defaultRunner(r CommandRunner) CommandRunner {
	if r == nil {
		return internalexec.Default{}
	}
	return r
}

// NewGitWorktreeFromStorage rehydrates a GitWorktree from its persisted
// [session.GitWorktreeData] fields. Unlike [NewGitWorktree], this
// constructor does no git work — it simply reattaches the in-memory
// wrapper to an on-disk worktree that already exists (or that needs to
// be rebuilt by a caller via Setup on resume).
func NewGitWorktreeFromStorage(repoPath string, worktreePath string, sessionName string, branchName string, baseCommitSHA string, isExistingBranch bool, configDir string) *GitWorktree {
	return NewGitWorktreeFromStorageWithRunner(repoPath, worktreePath, sessionName, branchName, baseCommitSHA, isExistingBranch, configDir, nil)
}

// NewGitWorktreeFromStorageWithRunner is [NewGitWorktreeFromStorage]
// with an injected [CommandRunner] for tests. Passing nil falls back to
// the default subprocess runner.
func NewGitWorktreeFromStorageWithRunner(repoPath string, worktreePath string, sessionName string, branchName string, baseCommitSHA string, isExistingBranch bool, configDir string, runner CommandRunner) *GitWorktree {
	return &GitWorktree{
		repoPath:         repoPath,
		worktreePath:     worktreePath,
		sessionName:      sessionName,
		branchName:       branchName,
		baseCommitSHA:    baseCommitSHA,
		isExistingBranch: isExistingBranch,
		configDir:        configDir,
		runner:           defaultRunner(runner),
	}
}

// resolveWorktreePaths resolves the repo root and generates a unique worktree path for the given branch name.
func resolveWorktreePaths(repoPath string, branchName string, configDir string, runner CommandRunner) (resolvedRepo string, worktreePath string, err error) {
	absPath, err := filepath.Abs(repoPath)
	if err != nil {
		log.For("git").Error("worktree_path_abs_failed", "fallback_repo_path", repoPath, "err", err)
		absPath = repoPath
	}

	resolvedRepo, err = findGitRepoRoot(absPath, runner)
	if err != nil {
		return "", "", err
	}

	worktreeDir, err := getWorktreeDirectory(configDir)
	if err != nil {
		return "", "", err
	}

	worktreePath = filepath.Join(worktreeDir, SanitizeBranchName(branchName))
	worktreePath = worktreePath + "_" + fmt.Sprintf("%x", time.Now().UnixNano())

	return resolvedRepo, worktreePath, nil
}

// WorktreeSpec describes a request for a new-branch worktree. It exists so
// callers can override the branch prefix per session without every
// constructor growing another positional parameter — the same shape as
// session.InstanceOptions and overlay.LaunchOptions.
type WorktreeSpec struct {
	// RepoPath is any path inside the target repository.
	RepoPath string
	// SessionName is the instance title; it becomes the branch name's leaf.
	SessionName string
	// ConfigDir is the workspace config directory. Empty falls back to the
	// global directory and logs a warning.
	ConfigDir string
	// BranchPrefix overrides the workspace config's branch_prefix for this
	// session. nil means "use the configured value"; a non-nil empty string
	// deliberately means "no prefix at all", which is why this is a pointer.
	BranchPrefix *string
	// Runner injects a CommandRunner for tests. nil uses the default.
	Runner CommandRunner
	// BaseRef is a full commit SHA to cut the new branch from. Empty keeps
	// ResolveBaseCommit's answer. It is consumed by the first Setup and
	// never persisted: a rebuild of a stored record resolves its base as
	// before. A value that is not a full SHA of a commit in the repository
	// fails the setup, never falls back.
	BaseRef string
}

// NewGitWorktree creates a new GitWorktree instance using the workspace
// config's branch prefix.
// configDir is the workspace config directory; if empty, falls back to GetConfigDir().
func NewGitWorktree(repoPath string, sessionName string, configDir string) (tree *GitWorktree, branchname string, err error) {
	return NewGitWorktreeWithRunner(repoPath, sessionName, configDir, nil)
}

// NewGitWorktreeWithRunner is NewGitWorktree with an injected CommandRunner
// (used by tests). Passing nil falls back to the default runner. configDir
// must be a concrete workspace config directory (callers thread this
// through via config.WorkspaceContext); passing empty string falls back to
// the global directory and logs a warning.
func NewGitWorktreeWithRunner(repoPath string, sessionName string, configDir string, runner CommandRunner) (tree *GitWorktree, branchname string, err error) {
	return NewGitWorktreeFromSpec(WorktreeSpec{
		RepoPath:    repoPath,
		SessionName: sessionName,
		ConfigDir:   configDir,
		Runner:      runner,
	})
}

// NewGitWorktreeFromSpec creates a new GitWorktree from spec, returning the
// composed branch name alongside it.
func NewGitWorktreeFromSpec(spec WorktreeSpec) (tree *GitWorktree, branchname string, err error) {
	configDir := spec.ConfigDir
	if configDir == "" {
		log.For("git").Warn("new_worktree_missing_config_dir", "action", "falling_back_to_global")
		resolved, resolveErr := config.GetConfigDir()
		if resolveErr != nil {
			return nil, "", fmt.Errorf("resolve config dir: %w", resolveErr)
		}
		configDir = resolved
	}

	prefix := ""
	if spec.BranchPrefix != nil {
		prefix = *spec.BranchPrefix
	} else {
		prefix = config.LoadConfigFrom(configDir).GetBranchPrefix()
	}

	branchName := fmt.Sprintf("%s%s", prefix, spec.SessionName)
	// Sanitize the final branch name to handle invalid characters from any source
	// (e.g., backslashes from Windows domain usernames like DOMAIN\user)
	branchName = SanitizeBranchName(branchName)
	// Reachable only since the prefix became user-controlled: with it
	// cleared, a title that is entirely punctuation sanitizes away to
	// nothing, and `worktree add -b ""` fails cryptically further down.
	if branchName == "" {
		return nil, "", fmt.Errorf("cannot derive a branch name from prefix %q and title %q: nothing usable remains after sanitization", prefix, spec.SessionName)
	}

	r := defaultRunner(spec.Runner)
	repoPath, worktreePath, err := resolveWorktreePaths(spec.RepoPath, branchName, configDir, r)
	if err != nil {
		return nil, "", err
	}

	return &GitWorktree{
		repoPath:      repoPath,
		sessionName:   spec.SessionName,
		branchName:    branchName,
		worktreePath:  worktreePath,
		forNewSession: true,
		configDir:     configDir,
		runner:        r,
		baseRef:       spec.BaseRef,
	}, branchName, nil
}

// NewGitWorktreeFromBranch creates a new GitWorktree that uses an existing branch.
// The branch will not be deleted on cleanup.
// configDir is the workspace config directory; if empty, falls back to GetConfigDir().
func NewGitWorktreeFromBranch(repoPath string, branchName string, sessionName string, configDir string) (*GitWorktree, error) {
	return NewGitWorktreeFromBranchWithRunner(repoPath, branchName, sessionName, configDir, nil)
}

// NewGitWorktreeFromBranchWithRunner is [NewGitWorktreeFromBranch]
// with an injected [CommandRunner] for tests. Passing nil falls back
// to the default subprocess runner.
func NewGitWorktreeFromBranchWithRunner(repoPath string, branchName string, sessionName string, configDir string, runner CommandRunner) (*GitWorktree, error) {
	r := defaultRunner(runner)
	repoPath, worktreePath, err := resolveWorktreePaths(repoPath, branchName, configDir, r)
	if err != nil {
		return nil, err
	}

	return &GitWorktree{
		repoPath:         repoPath,
		sessionName:      sessionName,
		branchName:       branchName,
		worktreePath:     worktreePath,
		isExistingBranch: true,
		// Called only at a session's first start, so its first Setup is a
		// new session's (setupFromExistingBranch takes the base from it).
		forNewSession: true,
		configDir:     configDir,
		runner:        r,
	}, nil
}

// IsExistingBranch returns whether this worktree uses a pre-existing branch
func (g *GitWorktree) IsExistingBranch() bool {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	return g.isExistingBranch
}

// takeNewSessionSetup reports whether this is the first Setup of a worktree
// built for a new session, and clears the mark so a later Setup reads as a
// rebuild.
func (g *GitWorktree) takeNewSessionSetup() bool {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	first := g.forNewSession
	g.forNewSession = false
	return first
}

// markExistingBranch records that the branch was there before this session,
// so Cleanup keeps it.
func (g *GitWorktree) markExistingBranch() {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	g.isExistingBranch = true
}

// GetWorktreePath returns the path to the worktree
func (g *GitWorktree) GetWorktreePath() string {
	return g.worktreePath
}

// GetBranchName returns the name of the branch associated with this worktree
func (g *GitWorktree) GetBranchName() string {
	return g.branchName
}

// GetRepoPath returns the path to the repository
func (g *GitWorktree) GetRepoPath() string {
	return g.repoPath
}

// GetRepoName returns the name of the repository (last part of the repoPath).
func (g *GitWorktree) GetRepoName() string {
	return filepath.Base(g.repoPath)
}

// GetBaseCommitSHA returns the base commit SHA for the worktree
func (g *GitWorktree) GetBaseCommitSHA() string {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	return g.baseCommitSHA
}

// BaseNotice is what the first Setup of a new session found about the base
// it cut the branch from that the user must hear, or nil: the local base
// branch has diverged from origin's, so the branch was cut from the local
// one and lacks origin's commits.
func (g *GitWorktree) BaseNotice() error {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	return g.baseNotice
}

func (g *GitWorktree) setBaseNotice(err error) {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	g.baseNotice = err
}

// setBaseCommitSHA records the diff baseline for the worktree.
func (g *GitWorktree) setBaseCommitSHA(sha string) {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	g.baseCommitSHA = sha
}

func (g *GitWorktree) setBranchCreated() {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	g.branchCreated = true
}

func (g *GitWorktree) createdBranch() bool {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	return g.branchCreated
}

// GetStashRef returns the pending stash commit SHA, or "" if none.
func (g *GitWorktree) GetStashRef() string {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	return g.stashRef
}

// SetStashRef sets the pending stash commit SHA (or clears it, for
// "").
func (g *GitWorktree) SetStashRef(sha string) {
	g.refMu.Lock()
	defer g.refMu.Unlock()
	g.stashRef = sha
}
