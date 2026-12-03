package session

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/claudetmp"
)

// ArchiveFailure is an archive base that loom's archives fail to write:
// since when, the latest error, and how many attempts have failed since.
// A base is claude_tmp_archive_dir when it is set, else a workspace's own
// <configDir>/archive (archiveBase), so one dead drive is one failure.
type ArchiveFailure struct {
	Base     string
	Err      string
	Since    time.Time
	Failures int
}

// archiveHealth is the process-wide record of failing archive bases, which
// every archive attempt into loom's archive reports to (recordArchive) and
// the model reads (ArchiveFailures).
var archiveHealth = struct {
	mu      sync.Mutex
	failing map[string]*ArchiveFailure
}{failing: map[string]*ArchiveFailure{}}

// recordArchive records one attempt to write into base: nil clears base's
// entry, an archive-side error (claudetmp.IsDestination) raises or bumps
// it, and any other error is the source's and changes nothing. It reports
// whether err starts a failing stretch, the one failure worth a warning.
func recordArchive(base string, err error) (startsStretch bool) {
	if base == "" {
		return false
	}
	lg := log.For("archive")
	archiveHealth.mu.Lock()
	defer archiveHealth.mu.Unlock()
	f, failing := archiveHealth.failing[base]
	switch {
	case err == nil:
		if failing {
			delete(archiveHealth.failing, base)
			lg.Info("archive.recovered", "base", base, "failures", f.Failures, "since", f.Since)
		}
		return false
	case !claudetmp.IsDestination(err):
		return false
	case failing:
		f.Err = err.Error()
		f.Failures++
		return false
	}
	archiveHealth.failing[base] = &ArchiveFailure{Base: base, Err: err.Error(), Since: time.Now(), Failures: 1}
	lg.Warn("archive.unavailable", "base", base, "err", err.Error())
	return true
}

// ArchiveFailures is every failing archive base, the oldest failure first
// (then by base): a copy.
func ArchiveFailures() []ArchiveFailure {
	archiveHealth.mu.Lock()
	defer archiveHealth.mu.Unlock()
	out := make([]ArchiveFailure, 0, len(archiveHealth.failing))
	for _, f := range archiveHealth.failing {
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b ArchiveFailure) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return cmp.Compare(a.Base, b.Base)
	})
	return out
}

// logArchiveFailure logs a failed archive: at WARN for a source-side
// failure and for the archive-side failure that starts a stretch
// (recordArchive), at DEBUG for the rest of that stretch, which
// archive.unavailable already reported.
func logArchiveFailure(lg *slog.Logger, msg string, startsStretch bool, err error, kv ...any) {
	kv = append(kv, "err", err.Error())
	if claudetmp.IsDestination(err) && !startsStretch {
		lg.Debug(msg, kv...)
		return
	}
	lg.Warn(msg, kv...)
}

// clearArchiveHealth forgets every failure: a test's reset.
func clearArchiveHealth() {
	archiveHealth.mu.Lock()
	defer archiveHealth.mu.Unlock()
	archiveHealth.failing = map[string]*ArchiveFailure{}
}

// archiveBase is the base configDir's archives are written under:
// claude_tmp_archive_dir when it is set, else <configDir>/archive.
func archiveBase(configDir string) string {
	if root := configuredArchiveRoot(); root != "" {
		return root
	}
	return filepath.Join(configDir, "archive")
}

// checkArchiveRoot refuses a configured claude_tmp_archive_dir that is not
// an existing directory, as an archive-side error: loom creates the folders
// under the root but never the root, so an unmounted drive whose mount
// point is gone reads as unavailable instead of being written beneath.
// nil when no root is configured.
func checkArchiveRoot() error {
	root := configuredArchiveRoot()
	if root == "" {
		return nil
	}
	fi, err := os.Stat(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return claudetmp.DestinationError(fmt.Errorf("the archive dir %s does not exist (is its drive mounted?)", root))
	case err != nil:
		return claudetmp.DestinationError(fmt.Errorf("the archive dir %s: %w", root, err))
	case !fi.IsDir():
		return claudetmp.DestinationError(fmt.Errorf("the archive dir %s is not a directory", root))
	}
	return nil
}

// ProbeArchive checks that base can be written again: the configured root
// must exist (it is never created), a workspace's own base is created, and
// a temp file must go in and come out. A pass clears base's failure.
func ProbeArchive(base string) error {
	if base == configuredArchiveRoot() {
		if err := checkArchiveRoot(); err != nil {
			return err
		}
	} else if err := os.MkdirAll(base, 0o700); err != nil {
		return claudetmp.DestinationError(fmt.Errorf("create %s: %w", base, err))
	}
	f, err := os.CreateTemp(base, ".loom-probe-*")
	if err != nil {
		return claudetmp.DestinationError(fmt.Errorf("write in %s: %w", base, err))
	}
	name := f.Name()
	cerr := f.Close()
	rerr := os.Remove(name)
	if err := errors.Join(cerr, rerr); err != nil {
		return claudetmp.DestinationError(fmt.Errorf("write in %s: %w", base, err))
	}
	recordArchive(base, nil)
	return nil
}
