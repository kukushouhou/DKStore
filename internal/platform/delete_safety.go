package platform

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var (
	reWinDriveRoot = regexp.MustCompile(`^[a-zA-Z]:/$`)

	localSelfDataDirMu sync.RWMutex
	localSelfDataDir   string
)

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// SetLocalSelfDataDir 注册本机运行中 DKStore 自身的数据目录（由 main.go 启动时调用）。
// 在 ModeLocal 本机模式下，用于确定性阻止任何目录清理或卸载误删活跃的 dkstore.db 与 secret.key。
func SetLocalSelfDataDir(dir string) {
	trimmed := strings.TrimSpace(dir)
	var norm string
	if trimmed != "" {
		if strings.HasPrefix(trimmed, "/") || (len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':') {
			norm = NormalizeHostPath(trimmed)
		} else if abs, err := filepath.Abs(trimmed); err == nil {
			norm = NormalizeHostPath(abs)
		} else {
			norm = NormalizeHostPath(trimmed)
		}
	}
	localSelfDataDirMu.Lock()
	localSelfDataDir = norm
	localSelfDataDirMu.Unlock()
}

// LocalSelfDataDir 返回已注册的本机 DKStore 数据目录归一化路径（未注册时为空串）。
func LocalSelfDataDir() string {
	localSelfDataDirMu.RLock()
	defer localSelfDataDirMu.RUnlock()
	return localSelfDataDir
}

// NormalizeHostPath 归一化宿主机路径（转为正斜杠并清理冗余分隔符）。
func NormalizeHostPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsRune(s, 0) {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if len(s) >= 2 && s[1] == ':' {
		if !isASCIIAlpha(s[0]) {
			return ""
		}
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

// IsSubPathOrSame 判断 child 是否等于 parent 或位于 parent 目录内部（Windows 盘符路径忽略大小写）。
func IsSubPathOrSame(parent, child string) bool {
	p := NormalizeHostPath(parent)
	c := NormalizeHostPath(child)
	if p == "" || c == "" {
		return false
	}
	if len(p) >= 2 && p[1] == ':' && len(c) >= 2 && c[1] == ':' {
		p = strings.ToLower(p)
		c = strings.ToLower(c)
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
