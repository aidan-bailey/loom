package git

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
)

// A kill that can't keep a worktree's work leaves the tree on disk, with a
// marker beside it (MarkLeftTree). Orphan discovery auto-deletes a leftover
// tree that reads clean, and several left trees do (a submodule with
// unpushed commits, a tree git was too slow to answer for), so a marked one
// is always offered for review instead. The marker is written before the kill
// looks at the tree, so that a kill the daemon's end cuts short leaves one
// too.

// leftMarkSuffix is appended to a worktree's path to form its marker's.
const leftMarkSuffix = ".loom-left"

// LeftMark is what the marker beside a left tree records, so that the tree
// can be offered again even when git can't read it. Head is "" when unknown.
type LeftMark struct {
	Why    string `json:"why"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
}

// MarkLeftTree writes the marker of the left tree at worktreePath, a sibling
// of the tree as the title sidecar is. An error leaves the marker there was;
// a tree without one may be deleted by the next load when it reads clean.
func MarkLeftTree(worktreePath string, m LeftMark) error {
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode the marker of %s: %w", worktreePath, err)
	}
	if err := config.AtomicWriteFile(worktreePath+leftMarkSuffix, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("mark %s as left: %w", worktreePath, err)
	}
	return nil
}

// UnmarkLeftTree deletes the marker and the title beside worktreePath, for a directory that
// is left but that no git answers for: no load deletes that one, and a row
// for it would name a branch that is gone.
func UnmarkLeftTree(worktreePath string) error {
	if err := os.Remove(worktreePath + leftMarkSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("unmark %s: %w", worktreePath, err)
	}
	removeTitleSidecar(worktreePath)
	return nil
}

// ReadLeftMark returns the marker beside worktreePath, and whether there is
// one. A marker that can't be read or parsed still answers left, with empty
// fields: only a marker that doesn't exist lets the tree be deleted.
func ReadLeftMark(worktreePath string) (m LeftMark, left bool) {
	data, err := os.ReadFile(worktreePath + leftMarkSuffix)
	if errors.Is(err, fs.ErrNotExist) {
		return LeftMark{}, false
	}
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil {
		log.For("git").Warn("worktree.left_mark_unreadable", "path", worktreePath, "err", err.Error())
		return LeftMark{}, true
	}
	return m, true
}
