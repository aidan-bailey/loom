package memsync

import (
	"os"
	"testing"

	"github.com/aidan-bailey/loom/internal/testenv"
	"github.com/aidan-bailey/loom/log"
)

// TestMain isolates the loom dirs for the whole test binary, the external
// memsync_test package's tests included.
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

// runTests returns the exit code rather than exiting, so its deferred
// cleanup runs.
func runTests(m *testing.M) int {
	_ = log.Initialize("", false)
	defer log.Close()
	defer testenv.MustIsolateLoomDirs()()
	return m.Run()
}
