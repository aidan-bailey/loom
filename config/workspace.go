package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Workspace represents a registered workspace tied to a git repository.
type Workspace struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	AddedAt time.Time `json:"added_at"`
}

// WorkspaceRegistry holds all registered workspaces, tracks the last-focused
// one, and records the ordered list of open workspace tabs for restore.
type WorkspaceRegistry struct {
	Workspaces     []Workspace `json:"workspaces"`
	LastUsed       string      `json:"last_used"`
	OpenWorkspaces []string    `json:"open_workspaces,omitempty"`
}

const workspacesFileName = "workspaces.json"

// WorkspaceContext carries the resolved identity of the active workspace.
// A nil *WorkspaceContext means "global" (no workspace).
type WorkspaceContext struct {
	// Name is the workspace name. Empty string means global.
	Name string
	// ConfigDir is the absolute path to the config directory
	// (e.g., /repo/.loom or ~/.loom).
	ConfigDir string
	// RepoPath is the absolute path to the repo root. Empty for global.
	RepoPath string
}

// GlobalWorkspaceContext returns a WorkspaceContext pointing at ~/.loom.
func GlobalWorkspaceContext() (*WorkspaceContext, error) {
	dir, err := GetGlobalConfigDir()
	if err != nil {
		return nil, err
	}
	return &WorkspaceContext{ConfigDir: dir}, nil
}

// WorkspaceContextFor returns a WorkspaceContext for the given workspace.
func WorkspaceContextFor(ws *Workspace) *WorkspaceContext {
	return &WorkspaceContext{
		Name:      ws.Name,
		ConfigDir: WorkspaceConfigDir(ws),
		RepoPath:  ws.Path,
	}
}

// ResolveWorkspace determines the workspace context for the given working directory.
// If a registered workspace matches, returns its context. Otherwise returns the global context.
func ResolveWorkspace(cwd string, registry *WorkspaceRegistry) (*WorkspaceContext, error) {
	if registry != nil {
		if ws := registry.FindByPath(cwd); ws != nil {
			return WorkspaceContextFor(ws), nil
		}
	}
	return GlobalWorkspaceContext()
}

// EnvGlobalDir overrides the directory GetGlobalConfigDir returns — the home
// of workspaces.json and of the global workspace context. Deliberately
// separate from LOOM_HOME, which GetGlobalConfigDir ignores by design; the
// dev sandbox (internal/devsandbox) sets both.
const EnvGlobalDir = "LOOM_GLOBAL_DIR"

// EnvDaemonChild marks a command the daemon itself runs (core's loomFlow).
// replaceGuard refuses, whatever else the environment says, to let a loom
// carrying it replace a daemon: after an in-place rebuild its binary can be
// newer than the daemon waiting on it. internal/testenv mirrors the name.
const EnvDaemonChild = "LOOM_DAEMON_CHILD"

// GetGlobalConfigDir returns $LOOM_GLOBAL_DIR when set, otherwise ~/.loom/ —
// regardless of LOOM_HOME.
func GetGlobalConfigDir() (string, error) {
	if dir := os.Getenv(EnvGlobalDir); dir != "" {
		return resolveEnvDir(EnvGlobalDir, dir)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(homeDir, ".loom"), nil
}

// LoadWorkspaceRegistry reads the workspace registry from the global config dir.
// Returns an empty registry if the file doesn't exist.
func LoadWorkspaceRegistry() (*WorkspaceRegistry, error) {
	globalDir, err := GetGlobalConfigDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get global config dir: %w", err)
	}

	regPath := filepath.Join(globalDir, workspacesFileName)
	data, err := os.ReadFile(regPath)
	if err != nil {
		if os.IsNotExist(err) {
			return &WorkspaceRegistry{}, nil
		}
		return nil, fmt.Errorf("failed to read workspace registry: %w", err)
	}

	var reg WorkspaceRegistry
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("failed to parse workspace registry: %w", err)
	}
	return &reg, nil
}

// SaveWorkspaceRegistry writes the workspace registry to the global config dir.
func SaveWorkspaceRegistry(reg *WorkspaceRegistry) error {
	globalDir, err := GetGlobalConfigDir()
	if err != nil {
		return fmt.Errorf("failed to get global config dir: %w", err)
	}

	if err := os.MkdirAll(globalDir, 0755); err != nil {
		return fmt.Errorf("failed to create global config dir: %w", err)
	}

	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal workspace registry: %w", err)
	}

	regPath := filepath.Join(globalDir, workspacesFileName)
	return AtomicWriteFile(regPath, data, 0644)
}

// Reload replaces the receiver's in-memory state with the registry on
// disk, as every write does before it saves: another process (`loom
// workspace add`, a second loom) may have changed it.
func (r *WorkspaceRegistry) Reload() error {
	fresh, err := LoadWorkspaceRegistry()
	if err != nil {
		return err
	}
	r.syncFrom(fresh)
	return nil
}

// syncFrom refreshes the receiver's in-memory state from the merged
// registry after a reload-before-save cycle.
func (r *WorkspaceRegistry) syncFrom(fresh *WorkspaceRegistry) {
	r.Workspaces = fresh.Workspaces
	r.LastUsed = fresh.LastUsed
	r.OpenWorkspaces = fresh.OpenWorkspaces
}

// Add registers a new workspace. Validates uniqueness of name and that the path
// is a git repository. Automatically calls EnsureGitignore.
//
// Like UpdateLastUsed, the on-disk registry is reloaded before save so
// concurrent writers (another `loom workspace` invocation, a second
// running TUI) are not clobbered by this process's stale snapshot.
func (r *WorkspaceRegistry) Add(name, repoPath string) error {
	absPath, err := filepath.Abs(repoPath)
	if err != nil {
		return fmt.Errorf("failed to resolve absolute path: %w", err)
	}

	fresh, err := LoadWorkspaceRegistry()
	if err != nil {
		return err
	}

	// Validate unique name.
	for _, ws := range fresh.Workspaces {
		if ws.Name == name {
			return fmt.Errorf("workspace with name %q already exists", name)
		}
	}

	// Validate unique path.
	for _, ws := range fresh.Workspaces {
		if ws.Path == absPath {
			return fmt.Errorf("workspace for path %q already exists (name: %s)", absPath, ws.Name)
		}
	}

	fresh.Workspaces = append(fresh.Workspaces, Workspace{
		Name:    name,
		Path:    absPath,
		AddedAt: time.Now(),
	})

	if err := EnsureGitignore(absPath); err != nil {
		return fmt.Errorf("failed to update .gitignore: %w", err)
	}

	if err := SaveWorkspaceRegistry(fresh); err != nil {
		return err
	}
	r.syncFrom(fresh)
	return nil
}

// Remove removes a workspace by name. Does NOT delete the .loom/ directory.
func (r *WorkspaceRegistry) Remove(name string) error {
	fresh, err := LoadWorkspaceRegistry()
	if err != nil {
		return err
	}

	idx := -1
	for i, ws := range fresh.Workspaces {
		if ws.Name == name {
			idx = i
			break
		}
	}
	if idx == -1 {
		return fmt.Errorf("workspace %q not found", name)
	}

	fresh.Workspaces = append(fresh.Workspaces[:idx], fresh.Workspaces[idx+1:]...)

	if fresh.LastUsed == name {
		fresh.LastUsed = ""
	}

	fresh.OpenWorkspaces = removeString(fresh.OpenWorkspaces, name)

	if err := SaveWorkspaceRegistry(fresh); err != nil {
		return err
	}
	r.syncFrom(fresh)
	return nil
}

func removeString(s []string, target string) []string {
	out := s[:0]
	for _, v := range s {
		if v != target {
			out = append(out, v)
		}
	}
	return out
}

// FindByPath finds a workspace whose Path matches or is a parent of the
// given path. Both are compared canonically (CanonicalPath): a shell's
// working directory is spelled as its $PWD, which can reach the registered
// directory through another symlink (/tb/Source for a workspace registered
// under ~/Source -> /tb/Source).
func (r *WorkspaceRegistry) FindByPath(path string) *Workspace {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	p := CanonicalPath(absPath)

	// Pick the deepest (longest canonical path) match so a workspace
	// registered at /repo/sub wins over one at /repo for paths under both.
	best, bestLen := -1, 0
	for i, ws := range r.Workspaces {
		root := CanonicalPath(ws.Path)
		if root == "" {
			continue
		}
		if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
			if best == -1 || len(root) > bestLen {
				best, bestLen = i, len(root)
			}
		}
	}
	if best == -1 {
		return nil
	}
	return &r.Workspaces[best]
}

// Get finds a workspace by name.
func (r *WorkspaceRegistry) Get(name string) *Workspace {
	for i, ws := range r.Workspaces {
		if ws.Name == name {
			return &r.Workspaces[i]
		}
	}
	return nil
}

// Rename changes a workspace's name. Updates LastUsed if it pointed to the old name.
func (r *WorkspaceRegistry) Rename(oldName, newName string) error {
	if oldName == newName {
		return nil
	}

	fresh, err := LoadWorkspaceRegistry()
	if err != nil {
		return err
	}

	// Check new name doesn't conflict.
	for _, ws := range fresh.Workspaces {
		if ws.Name == newName {
			return fmt.Errorf("workspace with name %q already exists", newName)
		}
	}
	found := false
	for i, ws := range fresh.Workspaces {
		if ws.Name == oldName {
			fresh.Workspaces[i].Name = newName
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("workspace %q not found", oldName)
	}
	if fresh.LastUsed == oldName {
		fresh.LastUsed = newName
	}
	for i, n := range fresh.OpenWorkspaces {
		if n == oldName {
			fresh.OpenWorkspaces[i] = newName
		}
	}

	if err := SaveWorkspaceRegistry(fresh); err != nil {
		return err
	}
	r.syncFrom(fresh)
	return nil
}

// UpdateLastUsed sets the last used workspace and saves the registry.
// Returns an error if no workspace with the given name exists.
//
// The on-disk registry is reloaded before save so concurrent writers
// (a `loom workspace add` invocation in another shell, or a second
// running TUI) are not clobbered by this process's stale snapshot of
// Workspaces. The receiver's in-memory state is refreshed to match
// the merged result.
func (r *WorkspaceRegistry) UpdateLastUsed(name string) error {
	fresh, err := LoadWorkspaceRegistry()
	if err != nil {
		return err
	}
	if fresh.Get(name) == nil {
		return fmt.Errorf("workspace %q not found", name)
	}
	fresh.LastUsed = name
	if err := SaveWorkspaceRegistry(fresh); err != nil {
		return err
	}
	r.syncFrom(fresh)
	return nil
}

// WorkspaceConfigDir returns the .loom directory inside the workspace repo.
func WorkspaceConfigDir(ws *Workspace) string {
	return filepath.Join(ws.Path, ".loom")
}

// SetOpenWorkspaces replaces the ordered list of open workspace names and
// persists the registry. Unknown names are silently dropped so the stored list
// always references workspaces that still exist.
//
// The on-disk registry is reloaded before save so concurrent writers
// (a `loom workspace add` invocation in another shell, or a second
// running TUI) are not clobbered by this process's stale snapshot of
// Workspaces. The receiver's in-memory state is refreshed to match
// the merged result.
func (r *WorkspaceRegistry) SetOpenWorkspaces(names []string) error {
	fresh, err := LoadWorkspaceRegistry()
	if err != nil {
		return err
	}
	filtered := make([]string, 0, len(names))
	for _, n := range names {
		if fresh.Get(n) != nil {
			filtered = append(filtered, n)
		}
	}
	fresh.OpenWorkspaces = filtered
	if err := SaveWorkspaceRegistry(fresh); err != nil {
		return err
	}
	r.syncFrom(fresh)
	return nil
}

// GetOpenWorkspaces returns the workspaces named in OpenWorkspaces, in order.
// Names that no longer exist in the registry are skipped silently.
func (r *WorkspaceRegistry) GetOpenWorkspaces() []Workspace {
	out := make([]Workspace, 0, len(r.OpenWorkspaces))
	for _, n := range r.OpenWorkspaces {
		if ws := r.Get(n); ws != nil {
			out = append(out, *ws)
		}
	}
	return out
}

// EnsureGitignore ensures .loom/ is listed in the repo's .gitignore.
// Writes atomically via AtomicWriteFile so a crash or a concurrent call can't
// leave a half-written entry behind. An O_APPEND-based write would issue two
// syscalls (newline fixup, then entry), and racing callers each saw an absent
// entry and each appended their own copy.
func EnsureGitignore(repoPath string) error {
	gitignorePath := filepath.Join(repoPath, ".gitignore")

	const entry = ".loom/"
	const comment = "# loom local data"

	data, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read .gitignore: %w", err)
	}

	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		// ".loom" (no slash) also ignores the directory — don't duplicate.
		if trimmed == entry || trimmed == strings.TrimSuffix(entry, "/") {
			return nil
		}
	}

	newContent := make([]byte, 0, len(data)+len(comment)+len(entry)+3)
	newContent = append(newContent, data...)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		newContent = append(newContent, '\n')
	}
	newContent = append(newContent, comment...)
	newContent = append(newContent, '\n')
	newContent = append(newContent, entry...)
	newContent = append(newContent, '\n')

	if err := AtomicWriteFile(gitignorePath, newContent, 0644); err != nil {
		return fmt.Errorf("failed to write .gitignore: %w", err)
	}
	return nil
}
