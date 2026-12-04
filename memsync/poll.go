package memsync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// poll walks every synced repository's dir, while Weaver may be called and
// each repository's backoff allows.
func (w *worker) poll() {
	if !w.online() {
		return
	}
	for _, id := range sortedKeys(w.repos) {
		r := w.repos[id]
		if r == nil || w.now().Before(r.retryAt) {
			continue // dropped earlier in this pass, or backing off
		}
		w.pushLocal(r, true)
		if !w.online() {
			return
		}
	}
}

// pushLocal pushes what changed in a repository's dir: topic files whose
// sha is not the agreed one, then deletes for agreed paths gone from disk.
// With settle, a file changed less than Settle ago waits for a later pass.
// It reports false when Weaver failed and the pass stopped. A dir that
// does not exist, or was replaced since the last look, forgets the agreed
// set (checkDir), and one that can't be walked whole pushes nothing: a
// file missing from a partial walk, or from a new dir, is not a delete.
func (w *worker) pushLocal(r *repo, settle bool) bool {
	dir, err := w.s.repoDir(r.id)
	if err != nil || !w.checkDir(r, dir) {
		return true
	}
	files, err := scanDir(dir, nil)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logger().Warn("memory_sync.walk_failed", "repo", r.id, "err", err)
		}
		return true
	}
	now := w.now()
	meta := Meta{Agent: AgentWatcher}
	for _, rel := range sortedKeys(files) {
		fi := files[rel]
		if prev, ok := r.seen[rel]; ok && prev.size == fi.Size() && prev.mod.Equal(fi.ModTime()) &&
			(prev.sum == r.st.Agreed[rel] || prev.sum == r.refused[rel]) {
			continue // unchanged since a walk that found nothing to push
		}
		if settle && now.Sub(fi.ModTime()) < w.s.o.Settle {
			continue // still being written, or the hook's report is on its way
		}
		data, ok, err := readRegular(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || !ok {
			continue
		}
		sum := sha(data)
		r.seen[rel] = seenFile{size: fi.Size(), mod: fi.ModTime(), sum: sum}
		if sum == r.st.Agreed[rel] || sum == r.refused[rel] {
			continue
		}
		if w.push(r, rel, data, sum, meta) == sentStopped {
			return false
		}
	}
	if w.allAgreedVanished(r, dir, files) {
		return true
	}
	for _, rel := range sortedKeys(r.st.Agreed) {
		if _, ok := files[rel]; ok || r.refused[rel] == refusedDelete {
			continue
		}
		if w.remove(r, rel, meta) == sentStopped {
			return false
		}
	}
	for rel := range r.seen {
		if _, ok := files[rel]; !ok {
			delete(r.seen, rel)
		}
	}
	w.pruneEmpty(dir, now)
	return true
}

// minMassDelete is how many agreed files must vanish in one walk, every
// one of them, for the dir to count as replaced rather than edited.
const minMassDelete = 2

// allAgreedVanished guards against a dir replaced by one with the same
// inode (removed and made again between two walks; ext4 hands the freed
// number back), which checkDir can't tell from the old one: when a walk
// finds every agreed file gone and there were at least two, the agreed set
// is forgotten as for a replaced dir, nothing is deleted in Weaver, and
// the owner is told once per daemon run. One agreed file gone, or only
// some, is an edit and deleted as usual.
func (w *worker) allAgreedVanished(r *repo, dir string, files map[string]fs.FileInfo) bool {
	if len(r.st.Agreed) < minMassDelete {
		return false
	}
	for rel := range r.st.Agreed {
		if _, ok := files[rel]; ok {
			return false
		}
	}
	w.forget(r, "emptied")
	w.notifyOnce("vanished\x00"+r.id, fmt.Sprintf(
		"memory sync: every memory file in %s vanished at once; nothing was deleted in Weaver (delete them there instead)", dir))
	return true
}

// scanDir lists the topic files under dir: regular files whose path,
// relative and "/"-separated, passes ValidPath. Root MEMORY.md, hidden
// and temp files, other names and symlinks are left out (skipped, when
// non-nil, hears each such regular file); directories whose name no valid
// path could hold are not entered. Any error fails the whole scan.
func scanDir(dir string, skipped func(rel string)) (map[string]fs.FileInfo, error) {
	files := map[string]fs.FileInfo{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if d.IsDir() {
			if !pathSegment.MatchString(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() || !ValidPath(rel) {
			if skipped != nil && d.Type().IsRegular() {
				skipped(rel)
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		files[rel] = fi
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// pruneEmpty removes the empty subdirectories of dir that have not changed
// for Settle (so a directory a session just made for its next file stays),
// deepest first; never dir itself.
func (w *worker) pruneEmpty(dir string, now time.Time) {
	var dirs []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && p != dir {
			dirs = append(dirs, p)
		}
		return nil
	})
	slices.Reverse(dirs)
	for _, d := range dirs {
		fi, err := os.Lstat(d)
		if err != nil || now.Sub(fi.ModTime()) < w.s.o.Settle {
			continue
		}
		_ = os.Remove(d) // fails, as it should, unless empty
	}
}

// pruneParents removes the directories a removed file leaves empty, up to
// but never including dir.
func pruneParents(dir, rel string) {
	for p := filepath.Dir(filepath.Join(dir, filepath.FromSlash(rel))); p != dir && len(p) > len(dir); p = filepath.Dir(p) {
		if os.Remove(p) != nil {
			return
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
