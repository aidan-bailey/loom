package memsync

import (
	"os"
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
// forgotten, nothing is deleted in Weaver, and the next load refills the
// dir. The dir's identity is kept in memory (os.SameFile) and, where the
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
		// no agreed sha left, so they win over Weaver's.
		w.forget(r, "replaced")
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
	if len(r.st.Agreed) == 0 && len(r.seen) == 0 {
		return
	}
	logger().Warn("memory_sync.dir_"+why, "repo", r.id, "agreed", len(r.st.Agreed))
	r.st.Agreed, r.seen, r.loadedAt = map[string]string{}, map[string]seenFile{}, time.Time{}
	w.save(r)
}
