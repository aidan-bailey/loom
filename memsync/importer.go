package memsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/session/claudetmp"
)

// importDue decides whether a load runs the one-time import. It runs when
// Weaver's store is empty and has never held a file, or when an import
// started before has not finished (the store is no longer empty then).
// Once the store is seen non-empty, or an import finishes, the record says
// so and no import runs again. A Weaver that doesn't report whether the
// store was ever written gets none and no decision, with one warning per
// daemon run.
func (w *worker) importDue(r *repo, set Set) bool {
	switch {
	case r.st.ImportDecided:
		return false
	case r.st.ImportStarted:
		return true
	case len(set.Files) > 0:
	case set.EverWritten == nil:
		w.notifyOnce("everwritten\x00"+r.id, fmt.Sprintf(
			"memory sync: Weaver doesn't report whether %s ever had memories; the one-time import waits for a Weaver that does", r.name()))
		return false
	case !*set.EverWritten:
		return true
	}
	r.st.ImportDecided = true
	w.save(r)
	return false
}

// runImport pushes every topic file of the dir Claude used before for this
// account and repository, attributed to the launching session, except the
// paths Weaver already holds (set, the fetch before it): a resumed import
// sends only what the part that failed left out, never an old copy over a
// later edit. It only reads the source. A file Weaver refuses, whose name
// Weaver's rules refuse, or that can't be read, is logged and skipped. It
// returns false when Weaver failed part way; the import is then resumed
// by the next load.
func (w *worker) runImport(r *repo, req LaunchRequest, set Set) bool {
	if !r.st.ImportStarted {
		r.st.ImportStarted = true
		w.save(r)
	}
	complete := true
	if src := importSource(req); src != "" {
		var stopped bool
		if complete, stopped = w.importFrom(r, req, src, set); stopped {
			return false
		}
	}
	if complete {
		r.st.ImportDecided, r.st.ImportStarted = true, false
		w.save(r)
	}
	return true
}

// importFrom pushes src's files that set lacks. complete is false when the
// source could not be walked; stopped is true when Weaver failed.
func (w *worker) importFrom(r *repo, req LaunchRequest, src string, set Set) (complete, stopped bool) {
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		logger().Warn("memory_sync.import_source_failed", "repo", r.id, "err", err)
		return false, false
	}
	files, err := scanDir(real, func(rel string) {
		logger().Info("memory_sync.import_skipped", "repo", r.id, "path", rel)
	})
	if err != nil {
		logger().Warn("memory_sync.import_source_failed", "repo", r.id, "err", err)
		return false, false
	}
	workspace := ""
	if w.s.o.WorkspaceName != nil {
		workspace = w.s.o.WorkspaceName(req.ConfigDir)
	}
	meta := Meta{Workspace: workspace, Session: req.Title, Agent: AgentImport}
	held := map[string]bool{}
	for _, f := range set.Files {
		held[f.Path] = true
	}
	for _, rel := range sortedKeys(files) {
		if held[rel] {
			continue
		}
		data, ok, err := readRegular(filepath.Join(real, filepath.FromSlash(rel)))
		if err != nil || !ok || !utf8.Valid(data) {
			logger().Warn("memory_sync.import_skipped", "repo", r.id, "path", rel, "err", err)
			continue
		}
		ctx, cancel := w.call()
		err = w.client.PutFile(ctx, r.id, rel, string(data), meta)
		cancel()
		if err == nil {
			continue
		}
		if w.failed(r, err) != Refused {
			return false, true
		}
		logger().Warn("memory_sync.import_refused", "repo", r.id, "path", rel, "err", err)
	}
	return true, false
}

// importSource is the dir Claude used for this account and repository
// before, the first that exists: the account's own autoMemoryDirectory
// ("~/" expanded), then <config>/projects/<key>/memory with Claude's key
// for the physical repository root (none when Claude would cut the key
// short). <config> is the launch's Claude config dir, else
// $CLAUDE_CONFIG_DIR, else ~/.claude.
func importSource(req LaunchRequest) string {
	cfg := req.ClaudeConfigDir
	if cfg == "" {
		cfg = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if cfg == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		cfg = filepath.Join(home, ".claude")
	}
	if d := userMemoryDir(cfg); d != "" && isDir(d) {
		return d
	}
	key, truncated := claudetmp.DirName(physicalRoot(req.RepoPath))
	if truncated {
		return ""
	}
	if d := filepath.Join(cfg, "projects", key, "memory"); isDir(d) {
		return d
	}
	return ""
}

// userMemoryDir is the autoMemoryDirectory the account's settings.json
// sets, or "".
func userMemoryDir(cfg string) string {
	data, err := os.ReadFile(filepath.Join(cfg, "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		AutoMemoryDirectory string `json:"autoMemoryDirectory"`
	}
	if json.Unmarshal(data, &s) != nil {
		return ""
	}
	d := s.AutoMemoryDirectory
	if rest, ok := strings.CutPrefix(d, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		d = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(d) {
		return ""
	}
	return d
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
