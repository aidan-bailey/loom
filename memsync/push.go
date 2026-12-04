package memsync

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"
)

// sent is what came of one write to Weaver.
type sent int

const (
	sentOK sent = iota
	// sentRefused: Weaver said no; the sha is remembered and the pass goes on.
	sentRefused
	// sentStopped: Weaver could not take it (down, key refused, repository
	// gone); the pass stops and a later one finds the change again.
	sentStopped
)

// refusedDelete marks a refused delete in repo.refused; no sha equals it.
const refusedDelete = "-"

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readRegular reads a regular file; ok is false for one that is missing
// or not a regular file (a directory, a symlink).
func readRegular(p string) (data []byte, ok bool, err error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, false, nil
	}
	data, err = os.ReadFile(p)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// syncPath pushes one file whose content is not the agreed one, or deletes
// in Weaver an agreed file gone from disk.
func (w *worker) syncPath(r *repo, dir, rel string, meta Meta) sent {
	data, ok, err := readRegular(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		logger().Warn("memory_sync.read_failed", "repo", r.id, "path", rel, "err", err)
		return sentOK
	}
	if !ok {
		if _, agreed := r.st.Agreed[rel]; agreed && r.refused[rel] != refusedDelete {
			return w.remove(r, rel, meta)
		}
		return sentOK
	}
	sum := sha(data)
	if sum == r.st.Agreed[rel] || r.refused[rel] == sum {
		return sentOK
	}
	return w.push(r, rel, data, sum, meta)
}

// push sends a file; Weaver's 200 or 201 makes its sha the agreed one.
// Root MEMORY.md never reaches here: every caller checks ValidPath.
func (w *worker) push(r *repo, rel string, data []byte, sum string, meta Meta) sent {
	if !utf8.Valid(data) {
		// JSON would carry the invalid bytes as U+FFFD, Weaver would keep
		// other content than the file holds, and the next load would write
		// that copy back over it: refused here, as Weaver itself would.
		return w.refuse(r, rel, sum, fmt.Sprintf(
			"memory sync: %s is not valid UTF-8 and is not pushed; it will be pushed again when it changes", rel))
	}
	ctx, cancel := w.call()
	defer cancel()
	if err := w.client.PutFile(ctx, r.id, rel, string(data), meta); err != nil {
		return w.writeFailed(r, rel, sum, err)
	}
	r.st.Agreed[rel] = sum
	delete(r.refused, rel)
	w.save(r)
	w.succeeded(r)
	return sentOK
}

// remove deletes a file in Weaver; 204 and 404 memory_file_not_found both
// drop it from the agreed set.
func (w *worker) remove(r *repo, rel string, meta Meta) sent {
	ctx, cancel := w.call()
	defer cancel()
	if err := w.client.DeleteFile(ctx, r.id, rel, meta); err != nil {
		return w.writeFailed(r, rel, refusedDelete, err)
	}
	delete(r.st.Agreed, rel)
	delete(r.refused, rel)
	w.save(r)
	w.succeeded(r)
	return sentOK
}

func (w *worker) writeFailed(r *repo, rel, sum string, err error) sent {
	if w.failed(r, err) != Refused {
		return sentStopped
	}
	why := "refused"
	var ae *APIError
	if errors.As(err, &ae) {
		why = strconv.Itoa(ae.Status)
		if ae.Key != "" {
			why = ae.Key
		}
	}
	return w.refuse(r, rel, sum, fmt.Sprintf(
		"memory sync: Weaver refused %s (%s); it will be pushed again when it changes", rel, why))
}

// refuse remembers that rel's content (sum) will not be pushed again until
// it changes, and warns once per daemon run for that content.
func (w *worker) refuse(r *repo, rel, sum, warning string) sent {
	r.refused[rel] = sum
	w.notifyOnce("refused\x00"+r.id+"\x00"+rel+"\x00"+sum, warning)
	return sentRefused
}

// failed acts on a failed Weaver call and returns what it meant: a refused
// key pauses sync, a confirmed missing repository drops its mapping, and a
// transient failure (or a bare 404 for a repository still listed, such as
// a proxy's) backs the repository off. r is nil for the repository list.
func (w *worker) failed(r *repo, err error) Outcome {
	o := Classify(err)
	repoID := ""
	if r != nil {
		repoID = r.id
	}
	logger().Warn("memory_sync.weaver_failed", "repo", repoID, "outcome", int(o), "err", err)
	switch o {
	case Unauthorized:
		w.pause()
	case RepoGone:
		if r != nil && w.gone(r) {
			return RepoGone
		}
		o = Transient
		if r != nil {
			w.backOff(r)
		}
	case Transient:
		if r != nil {
			w.backOff(r)
		}
	}
	return o
}

func (w *worker) pause() {
	if w.paused {
		return
	}
	w.paused = true
	w.notifyOnce(fmt.Sprintf("unauthorized\x00%d", w.connGen), "Weaver refused Loom's key; memory sync is paused until Weaver sends a new one")
}

// gone asks Weaver's list whether a repository that answered a bare 404
// is really gone, and drops its mapping only if the list lacks it.
func (w *worker) gone(r *repo) bool {
	ctx, cancel := w.call()
	defer cancel()
	list, err := w.client.Repositories(ctx)
	if err != nil {
		if Classify(err) == Unauthorized {
			w.pause()
		}
		return false
	}
	w.list, w.listAt = list, w.now()
	for _, x := range list {
		if x.ID == r.id {
			return false
		}
	}
	w.drop(r)
	return true
}

// drop forgets a repository Weaver no longer has: its sessions launch
// unsynced until it maps again. Its record and dir stay on disk.
func (w *worker) drop(r *repo) {
	for root, id := range w.index {
		if id == r.id {
			delete(w.index, root)
		}
	}
	delete(w.repos, r.id)
	w.saveIndex()
	w.notify(fmt.Sprintf("memory sync: Weaver no longer has repository %s; its sessions launch unsynced", r.name()))
}

// backOff delays a repository's next attempt: one poll interval, doubling
// up to 60.
func (w *worker) backOff(r *repo) {
	step := w.s.o.PollEvery
	switch {
	case r.backoff == 0:
		r.backoff = step
	case r.backoff < backoffCapPolls*step:
		r.backoff = min(2*r.backoff, backoffCapPolls*step)
	}
	r.retryAt = w.now().Add(r.backoff)
}

func (w *worker) succeeded(r *repo) { r.backoff, r.retryAt = 0, time.Time{} }
