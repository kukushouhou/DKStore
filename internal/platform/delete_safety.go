package platform

import (
	"path"
	"regexp"
	"strings"
)

var reWinDriveRoot = regexp.MustCompile(`^[a-zA-Z]:/$`)

// NormalizeHostPath 归一化宿主机路径（转为正斜杠并清理冗余分隔符）。
func NormalizeHostPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsRune(s, 0) {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if len(s) >= 2 && s[1] == ':' {
		prefix := s[:2]
		rest := s[2:]
		if !strings.HasPrefix(rest, "/") {
			return ""
		}
		cleaned := path.Clean(rest)
		return prefix + cleaned
	}
	if !strings.HasPrefix(s, "/") {
		return ""
	}
	return path.Clean(s)
}

// IsProtectedHostPath 仅拦截空路径、非绝对路径与操作系统根目录（/ 或盘符根），不做厂商特定的目录白名单/黑名单猜测。
// 跨容器共用目录的删除保护由 Docker Mounts 引用检测确定性完成。
func IsProtectedHostPath(raw string) bool {
	p := NormalizeHostPath(raw)
	if p == "" {
		return true
	}
	if p == "/" || reWinDriveRoot.MatchString(p) {
		return true
	}
	return false
}

// IsSubPathOrSame 判断 child 是否等于 parent 或位于 parent 目录内部。
func IsSubPathOrSame(parent, child string) bool {
	p := NormalizeHostPath(parent)
	c := NormalizeHostPath(child)
	if p == "" || c == "" {
		return false
	}
	if p == c {
		return true
	}
	return strings.HasPrefix(c, strings.TrimRight(p, "/")+"/")
}

// PathsOverlap 判断两个宿主机路径是否相同或互为父子目录（任一方被其他容器引用时均不可删除）。
func PathsOverlap(pathA, pathB string) bool {
	return IsSubPathOrSame(pathA, pathB) || IsSubPathOrSame(pathB, pathA)
}
