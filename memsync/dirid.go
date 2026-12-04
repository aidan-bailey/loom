package memsync

import (
	"os"
	"path/filepath"
	"time"
)

// dirIdentity is a directory's identity, "" where the platform has none
// (a variable so a test can take it away).
var dirIdentity = platformDirIdentity

// checkDir looks at a repository's managed dir before anything acts on
// what it holds, and reports whether it is there. A dir that is missing,
// or is not the dir the last look saw (removed and made again, by a
// session writing its next memory or by a launch), holds none of the
// agreed files, so their absence is no delete: the agreed set is
// forgotten (but for the entries whose file is on disk with the agreed
// content, which the swap did not touch: a device number that changed
// under the same dir reads as a replacement, and those files must not
// then be pushed over Weaver's newer copies), nothing is deleted in
// Weaver, and the next load refills the dir. The dir's identity is kept in memory (os.SameFile) and, where the
// platform has one, in the record, so a dir replaced while no daemon ran
// is caught too.
func (w *worker) checkDir(r *repo, dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		r.dirInfo = nil
		w.forget(r, "missing")
		return false
	}
	id := dirIdentity(fi)
	if (r.dirInfo != nil && !os.SameFile(r.dirInfo, fi)) || (id != "" && r.st.DirID != "" && id != r.st.DirID) {
		// A dir swapped for an older copy pushes that copy: its files have
		// no agreed sha left, so they win over Weaver's. A file still on
		// disk with its agreed content stays agreed.
		w.forgetReplaced(r, dir)
	}
	r.dirInfo = fi
	if id != r.st.DirID {
		r.st.DirID = id
		w.save(r)
	}
	return true
}

// forget drops what a repository's dir was known to hold.
func (w *worker) forget(r *repo, why string) {
	w.forgetExcept(r, why, nil)
}

// forgetReplaced is forget for a dir that reads as replaced: it keeps the
// agreed entries whose file is on disk with the agreed content. A really
// new dir holds none of them (empty, or other content), so nothing it holds
// stays agreed and nothing is deleted in Weaver; an unchanged dir under a
// new identity keeps all of them and pushes nothing.
func (w *worker) forgetReplaced(r *repo, dir string) {
	keep := map[string]string{}
	for rel, sum := range r.st.Agreed {
		data, ok, err := readRegular(filepath.Join(dir, filepath.FromSlash(rel)))
		if err == nil && ok && sha(data) == sum {
			keep[rel] = sum
		}
	}
	w.forgetExcept(r, "replaced", keep)
}

// forgetExcept drops what a repository's dir was known to hold but for the
// agreed entries in keep.
func (w *worker) forgetExcept(r *repo, why string, keep map[string]string) {
	if len(r.st.Agreed) == 0 && len(r.seen) == 0 {
		return
	}
	logger().Warn("memory_sync.dir_"+why, "repo", r.id, "agreed", len(r.st.Agreed), "kept", len(keep))
	if keep == nil {
		keep = map[string]string{}
	}
	r.st.Agreed, r.seen, r.loadedAt = keep, map[string]seenFile{}, time.Time{}
	w.save(r)
}
