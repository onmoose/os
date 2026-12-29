//go:build unix

package lifecycle

import (
	"errors"
	"os"
	"syscall"
)

// ownerOf is a path's owner on the host.
func ownerOf(p string) (uid, gid int, err error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return 0, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("no owner in the file info")
	}
	return int(st.Uid), int(st.Gid), nil
}
