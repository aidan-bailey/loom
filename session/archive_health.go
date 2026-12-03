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

	// probed is when a probe last passed (ProbeArchives), zero since a
	// failure. A pass clears nothing on its own: SettleArchiveProbes clears
	// the entry once a sweep begun after it has finished with no failure.
	probed time.Time
}

// archiveHealth is the process-wide record of failing archive bases, which
// every archive attempt into loom's archive reports to (recordArchive) and
// the model reads (ArchiveFailures).
var archiveHealth = struct {
	mu      sync.Mutex
	failing map[string]*ArchiveFailure
}{failing: map[string]*ArchiveFailure{}}

// recordArchive records one attempt to write into base: nil (a write that
// succeeded) clears base's entry, an archive-side error (claudetmp.IsDestination) raises or bumps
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
		f.probed = time.Time{}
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

// probeSize is how much a probe writes and syncs: enough that a full disk
// refuses it, where an empty file needs only an inode.
const probeSize = 64 << 10

// archiveBases is every base the workspaces of configDirs archive under:
// claude_tmp_archive_dir alone when it is set, else each one's own
// <configDir>/archive (archiveBase).
func archiveBases(configDirs []string) map[string]bool {
	if root := configuredArchiveRoot(); root != "" {
		return map[string]bool{root: true}
	}
	bases := make(map[string]bool, len(configDirs))
	for _, cfg := range configDirs {
		if cfg != "" {
			bases[filepath.Join(cfg, "archive")] = true
		}
	}
	return bases
}

// ProbeArchives probes every failing base the served workspaces (their
// config dirs, configDirs) still archive under, and returns those that
// passed. A failing base none of them archives under any more (a root the
// user changed or unset, a workspace gone) is forgotten first, never
// probed, since nothing would clear it and a probe would create it. A pass
// clears nothing: it marks the entry, which SettleArchiveProbes clears once
// a sweep begun after it finishes with no failure, since a dir can take
// the probe's write while the archive's still fail.
func ProbeArchives(configDirs []string) []string {
	current := archiveBases(configDirs)
	forgetArchiveBasesExcept(current)
	root := configuredArchiveRoot()
	var passed []string
	for _, f := range ArchiveFailures() {
		if probeArchive(f.Base, f.Base == root) == nil {
			markProbed(f.Base)
			passed = append(passed, f.Base)
		}
	}
	return passed
}

// forgetArchiveBasesExcept drops every tracked base not in keep.
func forgetArchiveBasesExcept(keep map[string]bool) {
	archiveHealth.mu.Lock()
	defer archiveHealth.mu.Unlock()
	for base, f := range archiveHealth.failing {
		if !keep[base] {
			delete(archiveHealth.failing, base)
			log.For("archive").Info("archive.forgotten", "base", base, "failures", f.Failures, "since", f.Since)
		}
	}
}

// probeArchive checks that base takes a write: a configured root (isRoot)
// must exist, since it is never created, and a workspace's own base is
// created; then probeSize bytes go into a temp file, are synced, and the
// file is removed.
func probeArchive(base string, isRoot bool) error {
	if isRoot {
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
	_, werr := f.Write(make([]byte, probeSize))
	serr := f.Sync()
	cerr := f.Close()
	rerr := os.Remove(name)
	if err := errors.Join(werr, serr, cerr, rerr); err != nil {
		return claudetmp.DestinationError(fmt.Errorf("write in %s: %w", base, err))
	}
	return nil
}

// markProbed records that a probe of base passed just now.
func markProbed(base string) {
	archiveHealth.mu.Lock()
	defer archiveHealth.mu.Unlock()
	if f, ok := archiveHealth.failing[base]; ok {
		f.probed = time.Now()
	}
}

// SettleArchiveProbes clears every base whose probe passed no later than
// started, the start of a sweep that has now finished, and that has failed
// no write since: the archive's own writes have run on it and none failed.
// A base that failed since the probe stays, its stretch's start kept.
func SettleArchiveProbes(started time.Time) {
	archiveHealth.mu.Lock()
	defer archiveHealth.mu.Unlock()
	for base, f := range archiveHealth.failing {
		if f.probed.IsZero() || f.probed.After(started) {
			continue
		}
		delete(archiveHealth.failing, base)
		log.For("archive").Info("archive.recovered", "base", base, "failures", f.Failures, "since", f.Since)
	}
}
