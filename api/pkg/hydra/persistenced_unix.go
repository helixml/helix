//go:build !windows

package hydra

import (
	"os"
	"syscall"
)

// dirDeleted reports whether fi is a directory that has been removed while
// still mounted (nlink 0), e.g. a bind source whose host directory was
// deleted.
func dirDeleted(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 0
}
