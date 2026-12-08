//go:build unix

package main

import (
	"os"
	"syscall"
)

// owner returns a file's uid and gid, for error messages.
func owner(fi os.FileInfo) (uid, gid int, ok bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid), true
	}
	return 0, 0, false
}
