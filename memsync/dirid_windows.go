//go:build windows

package memsync

import "os"

// platformDirIdentity is "" on Windows, whose FileInfo carries no file ID; the
// in-memory os.SameFile check still catches a dir replaced while the
// daemon runs.
func platformDirIdentity(os.FileInfo) string { return "" }
