package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/claudetmp"
)

// EnvSessionTmp marks a launch's environment with the session's temp
// directory. A daemon spawned from inside a session reads it to tell the
// session's TMPDIR, which a kill removes, from one the user set themselves.
const EnvSessionTmp = "LOOM_SESSION_TMP"

// sessionTmpWarn rate-limits the warning about an unusable session_tmp_dir:
// every launch, archive and kill reads it.
var sessionTmpWarn = log.NewEvery(time.Minute)

// SessionTmpRoot is the directory that holds every session's temp dir, one
// subfolder a session: the global config.json's session_tmp_dir, else
// <global dir>/tmp. On disk by default, where the host's /tmp may be held
// in RAM. The setting is read at each use; one that cannot be used (not
// absolute) is logged and the default kept. "" when the global dir can't be
// found, and then no session gets a temp dir of its own.
func SessionTmpRoot() string {
	global, err := config.GetGlobalConfigDir()
	if err != nil {
		return ""
	}
	root, err := config.LoadConfigFrom(global).SessionTmpRoot()
	if err != nil {
		if sessionTmpWarn.ShouldLog() {
			log.For("session").Warn("session.tmp_dir_ignored", "err", err.Error())
		}
		root = ""
	}
	if root == "" {
		return filepath.Join(global, "tmp")
	}
	return filepath.Clean(root)
}

// SessionTmpDir is the temp directory of the session with this identity:
// <root>/<name>, where <name> is twelve hex characters of a hash of the
// workspace's config dir (canonical, so every spelling agrees), the title
// and the creation time. Named from the identity alone, so every launch of
// a session names the same dir across pauses and daemon restarts, two
// sessions never share one, and the name is short enough for a socket made
// beneath it. It makes nothing. "" when there is no root.
func SessionTmpDir(configDir, title string, createdAt time.Time) string {
	root := SessionTmpRoot()
	if root == "" {
		return ""
	}
	cfg := canonicalPath(configDir)
	if cfg == "" {
		cfg = filepath.Clean(configDir)
	}
	sum := sha256.Sum256([]byte(cfg + "\x00" + title + "\x00" + strconv.FormatInt(createdAt.UnixNano(), 10)))
	return filepath.Join(root, hex.EncodeToString(sum[:])[:12])
}

// SessionTmpEnv is the tmux session environment that names dir as the
// launch's temp directory: TMPDIR for every program and what it runs
// (mktemp, compilers, the session's queued jobs), the EnvSessionTmp marker,
// and CLAUDE_CODE_TMPDIR for Claude, which otherwise keeps its scratchpad
// and task output under /tmp whatever TMPDIR says. Nil for no dir.
func SessionTmpEnv(dir, program string) []string {
	if dir == "" {
		return nil
	}
	env := []string{"TMPDIR=" + dir, EnvSessionTmp + "=" + dir}
	if IsClaudeProgram(program) {
		env = append(env, claudetmp.EnvTmpDir+"="+dir)
	}
	return env
}

// sessionTmpDir is SessionTmpDir of i's identity. It makes nothing.
func (i *Instance) sessionTmpDir() string {
	return SessionTmpDir(i.ConfigDir, i.Title, i.CreatedAt)
}

// ensureSessionTmp makes i's temp dir, private to the user, and returns it.
// A dir that can't be made is logged and "" returned: the launch then names
// none and the agent runs on the host's temp dir, as it did before.
func (i *Instance) ensureSessionTmp() string {
	dir := i.sessionTmpDir()
	if dir == "" {
		return ""
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.For("session").Warn("session.tmp_dir_failed", "title", i.Title, "dir", dir, "err", err.Error())
		return ""
	}
	return dir
}

// sessionTmpName matches the name SessionTmpDir gives a session's dir.
var sessionTmpName = regexp.MustCompile(`^[0-9a-f]{12}$`)

// removeTmpDir removes dir, a session's temp dir under root, and
// everything in it. It is the one place loom deletes a tree of files an
// agent wrote, so it refuses, removing nothing, whatever is not a session's
// dir directly under root: root must be absolute and clean, and dir a clean
// path whose parent is root and whose name is one SessionTmpDir gives. It
// never follows a link: a dir that is itself a link (or a file) is unlinked
// alone, and RemoveAll unlinks the links inside one.
//
// One thing in it may be the only copy of work: a directory under Claude's
// root (<dir>/claude-<uid>) that no archive took, because the archive
// failed or because the agent ran a Claude in another directory. When
// that root still holds a directory that is not an archive's or a restore's
// own leftover (claudetmp.IsLeftover), every other entry of dir goes, the
// root stays as it is, and keptClaude says so. A root that can't be read is
// kept the same way. A dir that is not there is nothing to do.
func removeTmpDir(root, dir string) (keptClaude bool, err error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Clean(dir) != dir ||
		filepath.Dir(dir) != root || !sessionTmpName.MatchString(filepath.Base(dir)) {
		return false, fmt.Errorf("refusing to remove %q: not a session's temp dir directly under %q", dir, root)
	}
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, os.Remove(dir)
	}
	claude := fmt.Sprintf("claude-%d", os.Getuid())
	if !holdsClaudeDir(filepath.Join(dir, claude)) {
		return false, claudetmp.RemoveTree(dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true, err
	}
	var errs []error
	for _, e := range entries {
		if e.Name() == claude {
			continue
		}
		if err := claudetmp.RemoveTree(filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return true, errors.Join(errs...)
}

// holdsClaudeDir reports whether root, Claude's root under a session's temp
// dir, holds a directory that may be a session's files: any directory
// there but an archive's or a restore's leftover. A root that is a link, a
// file or missing holds none; one that can't be read is taken to hold one.
func holdsClaudeDir(root string) bool {
	fi, err := os.Lstat(root)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if !fi.IsDir() {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if e.IsDir() && !claudetmp.IsLeftover(e.Name()) {
			return true
		}
	}
	return false
}

// removeSessionTmp removes i's temp dir at the end of a kill that
// succeeded, after the archives took Claude's dir out of it (removeTmpDir).
// It returns nothing: the kill is done, and a dir it could not remove, or a
// Claude dir it kept, is logged for whoever looks under the root.
func (i *Instance) removeSessionTmp() {
	root, dir := SessionTmpRoot(), i.sessionTmpDir()
	if root == "" || dir == "" {
		return
	}
	if _, err := os.Lstat(dir); err != nil {
		return
	}
	lg := log.For("session")
	kept, err := removeTmpDir(root, dir)
	switch {
	case err != nil:
		lg.Warn("session.tmp_dir_remove_failed", "title", i.Title, "dir", dir, "kept_claude", kept, "err", err.Error())
	case kept:
		lg.Warn("session.tmp_dir_kept_claude", "title", i.Title, "dir", dir)
	default:
		lg.Info("session.tmp_dir_removed", "title", i.Title, "dir", dir)
	}
}
