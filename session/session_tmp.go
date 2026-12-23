package session

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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
