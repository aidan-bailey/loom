package memsync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/aidan-bailey/loom/config"
)

const memoryFileMode = 0o600

// load brings a repository's dir in step with Weaver at a launch, in the
// spec's order: push what's pending, fetch, import once, write Weaver's
// files and index, remove what Weaver deleted. A load finished in the last
// 10 s is reused. If Weaver can't be reached the load stops and the dir
// stays as it is, with a warning naming the session.
func (w *worker) load(r *repo, req LaunchRequest) {
	if !w.online() {
		return
	}
	if !r.loadedAt.IsZero() && w.now().Sub(r.loadedAt) <= loadReuse {
		return
	}
	dir, err := w.s.repoDir(r.id)
	if err != nil {
		return
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) && len(r.st.Agreed) > 0 {
		// The whole dir went: that is no local delete of every file.
		// Weaver's copy refills it.
		logger().Warn("memory_sync.dir_missing", "repo", r.id)
		r.st.Agreed, r.seen = map[string]string{}, map[string]seenFile{}
		w.save(r)
	}
	if _, err := w.s.ensureDir(r.id); err != nil {
		logger().Warn("memory_sync.dir_failed", "repo", r.id, "err", err)
		return
	}

	// 1. Push what's pending.
	if !w.pushLocal(r, false) {
		w.loadStopped(r, req)
		return
	}
	// 2. Fetch.
	set, ok := w.fetch(r)
	if !ok {
		w.loadStopped(r, req)
		return
	}
	// 3. Import, once.
	if w.importDue(r, set) {
		if !w.runImport(r, req) {
			w.loadStopped(r, req)
			return
		}
		if set, ok = w.fetch(r); !ok {
			w.loadStopped(r, req)
			return
		}
	}
	// 4 and 5. Write and remove.
	w.apply(r, dir, set)
	r.loadedAt = w.now()
}

func (w *worker) fetch(r *repo) (Set, bool) {
	ctx, cancel := w.call()
	defer cancel()
	set, err := w.client.Memories(ctx, r.id)
	if err != nil {
		w.failed(r, err)
		return Set{}, false
	}
	w.succeeded(r)
	return set, true
}

// loadStopped warns a launch whose load Weaver couldn't serve. A refused
// key and a repository gone have their own warning.
func (w *worker) loadStopped(r *repo, req LaunchRequest) {
	if w.paused || w.repos[r.id] == nil {
		return
	}
	w.notify(fmt.Sprintf("%s: memory not synced with Weaver (unreachable); using the local copy", req.Title))
}

// apply writes Weaver's live files into the dir, except over a local
// edit Weaver hasn't got (pushed instead: last write wins), writes the
// index as MEMORY.md, and removes local files Weaver deleted: only those
// whose sha is the agreed one. A file with no agreed entry, or one that
// differs from it, is a change Weaver hasn't got and stays.
func (w *worker) apply(r *repo, dir string, set Set) {
	live := map[string]bool{}
	for _, f := range set.Files {
		if !ValidPath(f.Path) {
			logger().Warn("memory_sync.invalid_weaver_path", "repo", r.id)
			continue
		}
		live[f.Path] = true
		data, ok, err := readRegular(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil {
			w.unwritable(r, f.Path, err)
			continue
		}
		local := ""
		if ok {
			local = sha(data)
		}
		switch {
		case ok && local == f.ContentHash:
			r.st.Agreed[f.Path] = f.ContentHash
		case ok && local != r.st.Agreed[f.Path]:
			if w.online() && !w.now().Before(r.retryAt) && r.refused[f.Path] != local {
				w.push(r, f.Path, data, local, Meta{Agent: AgentWatcher})
			}
		default:
			if err := writeMemoryFile(dir, f.Path, f.Content); err != nil {
				w.unwritable(r, f.Path, err)
				continue
			}
			r.st.Agreed[f.Path] = f.ContentHash
		}
	}
	if err := writeMemoryFile(dir, IndexFile, set.Index); err != nil {
		w.unwritable(r, IndexFile, err)
	}

	files, err := scanDir(dir, nil)
	if err != nil {
		logger().Warn("memory_sync.walk_failed", "repo", r.id, "err", err)
		w.save(r)
		return
	}
	for _, rel := range sortedKeys(files) {
		if live[rel] {
			continue
		}
		data, ok, err := readRegular(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || !ok || sha(data) != r.st.Agreed[rel] {
			continue
		}
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			logger().Warn("memory_sync.remove_failed", "repo", r.id, "path", rel, "err", err)
			continue
		}
		delete(r.st.Agreed, rel)
		delete(r.seen, rel)
		pruneParents(dir, rel)
	}
	for rel := range r.st.Agreed {
		if _, onDisk := files[rel]; !live[rel] && !onDisk {
			delete(r.st.Agreed, rel)
		}
	}
	w.pruneEmpty(dir, w.now())
	w.save(r)
}

// writeMemoryFile writes one file into a managed dir by temp file and
// rename, creating its parent directories.
func writeMemoryFile(dir, rel, content string) error {
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), stateDirMode); err != nil {
		return err
	}
	return config.AtomicWriteFile(p, []byte(content), memoryFileMode)
}

// unwritable warns, once per path and cause per daemon run, of a file the
// load could not write. The cause is the innermost error, without the
// temp file's random name.
func (w *worker) unwritable(r *repo, rel string, err error) {
	for u := errors.Unwrap(err); u != nil; u = errors.Unwrap(err) {
		err = u
	}
	w.notifyOnce("unwritable\x00"+r.id+"\x00"+rel+"\x00"+err.Error(),
		fmt.Sprintf("memory sync: %s could not be written (%v)", rel, err))
}
