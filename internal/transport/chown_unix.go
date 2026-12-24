//go:build !windows

package transport

import (
	"os"
	"syscall"
)

func preserveFileOwner(origInfo os.FileInfo, dstPath string) {
	if origInfo == nil {
		return
	}
	if st, ok := origInfo.Sys().(*syscall.Stat_t); ok && st != nil {
		_ = os.Chown(dstPath, int(st.Uid), int(st.Gid))
	}
}
