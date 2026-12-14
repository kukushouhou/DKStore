//go:build linux

package hostauth

import (
	"net"
	"syscall"
)

// VerifyUnixGatewayPeer 通过 Linux SO_PEERCRED 校验本机 Unix Socket 对端进程 UID：
// 仅信任系统网关/守护进程（UID < 1000，如 root 或 www-data/nginx），拒绝普通非特权用户（UID >= 1000）。
func VerifyUnixGatewayPeer(conn net.Conn) (trusted bool, isRoot bool) {
	uc, ok := conn.(*net.UnixConn)
	if !ok || uc == nil {
		return false, false
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return false, false
	}
	var cred *syscall.Ucred
	var credErr error
	if cErr := rc.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); cErr != nil || credErr != nil || cred == nil {
		return false, false
	}
	if cred.Uid >= 1000 {
		return false, false
	}
	return true, cred.Uid == 0
}
