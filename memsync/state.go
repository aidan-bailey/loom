package memsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/aidan-bailey/loom/config"
)

const (
	stateDirName  = "memory"
	pathIndexName = "paths.json"
	stateDirMode  = 0o700
	stateFileMode = 0o600
)

var repoIDPattern = regexp.MustCompile(`^[0-9A-Fa-f-]{1,64}$`)

// validRepoID reports whether id is safe as a path element: hex digits and
// dashes only (a UUID is). A repository ID comes from Weaver's reply, so it
// becomes part of a path only through this check.
func validRepoID(id string) bool { return repoIDPattern.MatchString(id) }

// RepoDir is the managed memory directory of a Weaver repository, shared by
// every session of it: <globalDir>/memory/<repoID>. The caller has checked
// repoID with validRepoID (the Syncer builds every such path through its
// repoDir, which does).
func RepoDir(globalDir, repoID string) string {
	return filepath.Join(globalDir, stateDirName, repoID)
}

// repoState is the sync record of one repository, <globalDir>/memory/<repoID>.json.
type repoState struct {
	RepoID        string `json:"repo_id"`
	Remote        string `json:"remote"`
	ImportDecided bool   `json:"import_decided"`
	// ImportStarted is set while an import has begun and not finished, so
	// the next load finishes it though the store is no longer empty.
	ImportStarted bool `json:"import_started,omitempty"`
	// DirID is the managed dir's identity (device and inode) when the
	// agreed set was last true of it; a different one means the dir was
	// replaced and holds none of the agreed files.
	DirID string `json:"dir_id,omitempty"`
	// Agreed maps a path to the content hash both sides last held.
	Agreed map[string]string `json:"agreed"`
}

func stateDir(globalDir string) string { return filepath.Join(globalDir, stateDirName) }

// loadRepoState reads a repository's record. A missing record is (zero,
// false, nil); an unreadable or undecodable one is an error, never read as
// "no state", so a corrupt record is not overwritten by a fresh import.
func loadRepoState(globalDir, repoID string) (repoState, bool, error) {
	if !validRepoID(repoID) {
		return repoState{}, false, fmt.Errorf("memory state: repository ID is not a safe path element")
	}
	var s repoState
	found, err := readJSON(filepath.Join(stateDir(globalDir), repoID+".json"), &s)
	if err != nil || !found {
		return repoState{}, false, err
	}
	if s.Agreed == nil {
		s.Agreed = map[string]string{}
	}
	return s, true, nil
}

// saveRepoState writes a repository's record, mode 0600 in a 0700 directory.
func saveRepoState(globalDir string, s repoState) error {
	if !validRepoID(s.RepoID) {
		return fmt.Errorf("memory state: repository ID is not a safe path element")
	}
	return writeJSON(globalDir, s.RepoID+".json", s)
}

// pathIndex maps a repository's physical root (symlinks resolved) to its
// Weaver repository ID, <globalDir>/memory/paths.json. It lets a hook find
// its managed directory without asking Weaver.
type pathIndex map[string]string

// loadPathIndex reads the index; a missing one is empty and writable.
func loadPathIndex(globalDir string) (pathIndex, error) {
	p := pathIndex{}
	if _, err := readJSON(filepath.Join(stateDir(globalDir), pathIndexName), &p); err != nil {
		return nil, err
	}
	if p == nil {
		p = pathIndex{}
	}
	return p, nil
}

func savePathIndex(globalDir string, p pathIndex) error {
	return writeJSON(globalDir, pathIndexName, p)
}

// readJSON decodes a file into v; found is false when it does not exist.
func readJSON(path string, v any) (found bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return false, fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	return true, nil
}

func writeJSON(globalDir, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	if err := os.MkdirAll(stateDir(globalDir), stateDirMode); err != nil {
		return fmt.Errorf("create memory state dir: %w", err)
	}
	if err := config.AtomicWriteFile(filepath.Join(stateDir(globalDir), name), data, stateFileMode); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
