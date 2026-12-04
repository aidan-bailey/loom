//go:build !windows

package memsync

import (
	"fmt"
	"os"
	"syscall"
)

// platformDirIdentity is a directory's device and inode, "" when unknown.
func platformDirIdentity(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}
