//go:build !linux

package hostauth

import "net"

// VerifyUnixGatewayPeer 在非 Linux 开发环境下对本机 Unix Socket 默认放行。
func VerifyUnixGatewayPeer(conn net.Conn) (trusted bool, isRoot bool) {
	if conn == nil {
		return false, false
	}
	return true, true
}
