package config

import (
	"fmt"
	"github.com/aidan-bailey/loom/log"
	"os"
	"time"
)

// quarantineCorruptFile moves a corrupt config/state file aside so the
// next save cannot silently clobber it with defaults-overwrite, and so
// operators have the original bytes to debug from. On success it
// returns the quarantine path; on failure it logs at ERROR level and
// returns the empty string. Either way the caller is expected to
// proceed with defaults — quarantine is a best-effort forensic step,
// not a correctness gate.
func quarantineCorruptFile(path string) string {
	// Nanosecond precision: two quarantines within the same second must
	// not collide, or the second rename silently overwrites the first.
	ts := time.Now().UTC().Format("20060102-150405.000000000")
	quarantine := fmt.Sprintf("%s.corrupted-%s", path, ts)
	if err := os.Rename(path, quarantine); err != nil {
		log.For("config").Error("quarantine_failed", "path", path, "err", err)
		return ""
	}
	return quarantine
}

// QuarantineCorruptFile is quarantineCorruptFile for a file another package
// owns (core's remote.json), which that package reads itself: it moves path
// aside and returns where it went, or "" when it could not, and the file is
// then still where it was.
func QuarantineCorruptFile(path string) string {
	return quarantineCorruptFile(path)
}
