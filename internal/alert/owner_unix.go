//go:build unix

package alert

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByMe says whether the file belongs to the user running the plugin.
func ownedByMe(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
