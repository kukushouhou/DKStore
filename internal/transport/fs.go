package transport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/kukushouhou/DKStore/internal/i18n"
)

// SafeDirNameRe 约束新建目录与项目子目录名称：仅允许英文字母、数字、点、连字符与下划线，且以字母或数字开头。
var SafeDirNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

// IsSafeDirSegment 校验单个目录名片段是否安全且兼容各平台 Docker Compose 路径解析。
// 不做 TrimSpace，防止含前导/尾随空白或换行符的目录名被放行。
func IsSafeDirSegment(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return SafeDirNameRe.MatchString(name)
}

// FileAccessState 描述目标配置文件及其所在目录在目标主机上的存在性与读写权限。
type FileAccessState struct {
	Exists   bool `json:"exists"`
	Readable bool `json:"readable"`
	Writable bool `json:"writable"`
}

// DirListing 描述目标主机上单个目录的子文件夹列表及可写状态。
type DirListing struct {
	Path     string   `json:"path"`
	Dirs     []string `json:"dirs"`
	Writable bool     `json:"writable"`
	HomeDir  string   `json:"homeDir,omitempty"`
}

// HostFSTransport 扩展 Transport，提供宿主机配置文件权限探测、目录浏览与安全新建目录能力。
type HostFSTransport interface {
	Transport
	ProbeFileAccess(ctx context.Context, filePath string) (FileAccessState, error)
	ListDirectories(ctx context.Context, dirPath string) (*DirListing, error)
	CreateDirectory(ctx context.Context, dirPath string) error
}

// DirExistState 描述目标主机上单个目录路径的存在状态。
type DirExistState struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

// HostDirInspectTransport 扩展 HostFSTransport，支持批量检查挂载目录是否存在及按完整绝对路径创建多级目录。
type HostDirInspectTransport interface {
	HostFSTransport
	CheckDirectories(ctx context.Context, paths []string) ([]DirExistState, error)
	EnsureDirectoryPath(ctx context.Context, dirPath string) error
}

// HostFileWriteTransport 扩展 Transport，支持按指定文件权限将单文件原子写入目标主机指定绝对路径（自动创建缺失父目录）。
type HostFileWriteTransport interface {
	Transport
	WriteFileWithPerm(ctx context.Context, filePath string, data []byte, perm os.FileMode) error
}

const MaxUploadFileBytes = 32 << 20 // 32 MiB

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isSensitiveFileBaseName(base string) bool {
	// 剥离末尾点号与空格，防止 Windows 规范化绕过敏感文件拦截（如 secret.key. / dkstore.db ）
	norm := strings.TrimRight(strings.ToLower(strings.TrimSpace(base)), ". ")
	switch norm {
	case "secret.key", "dkstore.db", "dkstore.db-wal", "dkstore.db-shm", "dkstore.db-journal",
		"dkstore", "dkstore.exe", "dkstore.prev",
		"authorized_keys", "authorized_keys2", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		"passwd", "shadow", "gshadow", "sudoers", "master.passwd":
		return true
	}
	return false
}

func isSensitiveFullWritePath(slashPath string) bool {
	low := strings.TrimRight(strings.ToLower(strings.TrimSpace(slashPath)), ". ")
	if strings.HasSuffix(low, "/bin/state.json") || strings.HasSuffix(low, "/.dkstore-override") {
		return true
	}
	return false
}

func hasForbiddenSegment(slashPath string) bool {
	for _, seg := range strings.Split(slashPath, "/") {
		if strings.EqualFold(strings.TrimRight(seg, ". "), ".ssh") {
			return true
		}
	}
	return false
}

// ValidateFullWriteFilePath 校验读写目标主机单文件的完整绝对路径是否安全。
func ValidateFullWriteFilePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) || strings.HasSuffix(trimmed, "/") || strings.HasSuffix(trimmed, "\\") {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	normSlash := strings.ReplaceAll(trimmed, "\\", "/")
	if len(normSlash) >= 3 && isASCIIAlpha(normSlash[0]) && normSlash[1] == ':' && normSlash[2] == '/' {
		dirPart := path.Dir(normSlash[2:])
		cleanDir, err := validateFullCreateDirPath(normSlash[:2] + dirPart)
		if err != nil {
			return "", err
		}
		base := path.Base(normSlash)
		if base == "" || base == "." || base == ".." || strings.HasSuffix(base, ".") || strings.HasSuffix(base, " ") ||
			strings.ContainsAny(base, "\r\n\t:*?\"<>|") || isSensitiveFileBaseName(base) || hasForbiddenSegment(cleanDir+"/"+base) || isSensitiveFullWritePath(cleanDir+"/"+base) {
			return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
		return cleanDir + "/" + base, nil
	}
	if !strings.HasPrefix(normSlash, "/") {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	clean := path.Clean(normSlash)
	if clean == "/" || clean == "." || hasForbiddenSegment(clean) || isSensitiveFullWritePath(clean) {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	dir := path.Dir(clean)
	if _, err := validateFullCreateDirPath(dir); err != nil {
		return "", err
	}
	base := path.Base(clean)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "\r\n\t") || isSensitiveFileBaseName(base) {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	return clean, nil
}

func isForbiddenCreateDir(p string) bool {
	clean := normalizePosixDir(p)
	if clean == "/" || clean == "/boot" || clean == "/etc" || clean == "/usr" ||
		isPseudoReadOnlyDir(clean) || hasForbiddenSegment(clean) {
		return true
	}
	for _, sys := range []string{
		"/bin", "/lib", "/lib32", "/lib64", "/run", "/sbin",
		"/boot/grub", "/boot/grub2", "/boot/efi",
		"/etc/ssh", "/etc/pam.d", "/etc/sudoers.d", "/etc/systemd", "/etc/init.d",
		"/etc/cron.d", "/etc/cron.daily", "/etc/cron.hourly", "/etc/cron.weekly", "/etc/cron.monthly",
		"/etc/crontabs", "/etc/config", "/etc/dkstore", "/etc/uci-defaults", "/etc/hotplug.d", "/etc/profile.d", "/etc/security",
		"/usr/bin", "/usr/sbin", "/usr/lib", "/usr/lib32", "/usr/lib64", "/usr/libexec", "/usr/syno", "/usr/share",
		"/var/run", "/var/lock", "/var/packages", "/var/apps", "/var/lib/docker", "/var/lib/dkstore",
	} {
		if clean == sys || strings.HasPrefix(clean, sys+"/") {
			return true
		}
	}
	// 拦截飞牛 fnOS 系统套件内部目录（/vol1/@appcenter、/vol1/@appconf、/vol1/@apphome 等）
	if strings.HasPrefix(clean, "/vol") {
		rest := clean[len("/vol"):]
		idx := strings.IndexByte(rest, '/')
		if idx > 0 {
			allDigits := true
			for i := 0; i < idx; i++ {
				if rest[i] < '0' || rest[i] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				sub := rest[idx:]
				for _, fnSys := range []string{"/@appcenter", "/@appconf", "/@apphome"} {
					if sub == fnSys || strings.HasPrefix(sub, fnSys+"/") {
						return true
					}
				}
			}
		}
	}
	return false
}

func validateFullCreateDirPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	// 兼容本机 Windows 盘符绝对路径（开发/测试环境）
	normSlash := strings.ReplaceAll(trimmed, "\\", "/")
	if len(normSlash) >= 3 && isASCIIAlpha(normSlash[0]) && normSlash[1] == ':' && normSlash[2] == '/' {
		cleanWin := normSlash[:2] + path.Clean(normSlash[2:])
		if cleanWin == normSlash[:2]+"/" || hasForbiddenSegment(cleanWin[2:]) {
			return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
		lowerSub := strings.ToLower(cleanWin[2:])
		for _, winSys := range []string{"/windows", "/program files", "/program files (x86)", "/programdata"} {
			if lowerSub == winSys || strings.HasPrefix(lowerSub, winSys+"/") {
				return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
			}
		}
		for _, seg := range strings.Split(strings.TrimPrefix(cleanWin[2:], "/"), "/") {
			if seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || strings.ContainsAny(seg, "\r\n\t:*?\"<>|") {
				return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
			}
		}
		return cleanWin, nil
	}
	if !strings.HasPrefix(normSlash, "/") {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	clean := normalizePosixDir(normSlash)
	if isForbiddenCreateDir(clean) {
		return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(clean, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "\r\n\t") {
			return "", i18n.NewEngineError(i18n.MsgTransportInvalidPath)
		}
	}
	return clean, nil
}

func normalizePosixDir(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" {
		return "/"
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	cleaned := path.Clean(s)
	if cleaned == "" || cleaned == "." {
		return "/"
	}
	return cleaned
}

func isPseudoReadOnlyDir(p string) bool {
	clean := normalizePosixDir(p)
	return clean == "/proc" || strings.HasPrefix(clean, "/proc/") ||
		clean == "/sys" || strings.HasPrefix(clean, "/sys/") ||
		clean == "/dev" || strings.HasPrefix(clean, "/dev/")
}

func isLocalDirWritable(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	f, err := os.CreateTemp(dir, ".dkstore-perm-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// ProbeFileAccess 探测本机目标配置文件是否存在、可读、可写（文件不存在时探测最近已存在父目录是否可创建）。
func (l *LocalTransport) ProbeFileAccess(_ context.Context, filePath string) (FileAccessState, error) {
	p := strings.TrimSpace(filePath)
	if p == "" || strings.ContainsRune(p, 0) {
		return FileAccessState{}, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	if isPseudoReadOnlyDir(p) {
		return FileAccessState{}, nil
	}
	st, err := os.Stat(p)
	if err == nil {
		if st.IsDir() {
			return FileAccessState{Exists: false, Readable: false, Writable: false}, nil
		}
		readable := false
		if rf, rErr := os.Open(p); rErr == nil {
			readable = true
			_ = rf.Close()
		}
		writable := false
		if wf, wErr := os.OpenFile(p, os.O_WRONLY, 0); wErr == nil {
			_ = wf.Close()
			writable = isLocalDirWritable(filepath.Dir(p))
		}
		return FileAccessState{Exists: true, Readable: readable, Writable: writable}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return FileAccessState{}, nil
	}
	cur := filepath.Dir(p)
	for cur != "" && cur != "." {
		if info, sErr := os.Stat(cur); sErr == nil {
			if !info.IsDir() {
				return FileAccessState{}, nil
			}
			return FileAccessState{Exists: false, Readable: false, Writable: isLocalDirWritable(cur)}, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return FileAccessState{}, nil
}

// ListDirectories 列出本机指定路径下的可见子文件夹。
func (l *LocalTransport) ListDirectories(_ context.Context, dirPath string) (*DirListing, error) {
	clean := strings.TrimSpace(dirPath)
	if clean == "" {
		clean = "/"
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() {
			dirs = append(dirs, name)
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			if st, sErr := os.Stat(filepath.Join(clean, name)); sErr == nil && st.IsDir() {
				dirs = append(dirs, name)
			}
		}
	}
	sort.Strings(dirs)
	homeDir, _ := os.UserHomeDir()
	return &DirListing{
		Path:     filepath.ToSlash(clean),
		Dirs:     dirs,
		Writable: !isPseudoReadOnlyDir(clean) && isLocalDirWritable(clean),
		HomeDir:  filepath.ToSlash(homeDir),
	}, nil
}

// CreateDirectory 在本机创建新目录（叶节点须符合安全目录命名规范）。
func (l *LocalTransport) CreateDirectory(_ context.Context, dirPath string) error {
	clean := strings.TrimSpace(dirPath)
	if clean == "" || strings.ContainsRune(clean, 0) {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	base := filepath.Base(clean)
	if !IsSafeDirSegment(base) {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	return os.MkdirAll(clean, 0o755)
}

// CheckDirectories 批量检测本机挂载路径（目录、普通文件或 Socket）是否已存在。
func (l *LocalTransport) CheckDirectories(_ context.Context, paths []string) ([]DirExistState, error) {
	out := make([]DirExistState, 0, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		_, err := os.Stat(p)
		out = append(out, DirExistState{
			Path:   p,
			Exists: err == nil,
		})
	}
	return out, nil
}

// EnsureDirectoryPath 按完整绝对路径在本机创建目录（含缺失的中间父级目录）。
func (l *LocalTransport) EnsureDirectoryPath(_ context.Context, dirPath string) error {
	clean, err := validateFullCreateDirPath(dirPath)
	if err != nil {
		return err
	}
	return os.MkdirAll(filepath.FromSlash(clean), 0o755)
}

// WriteFileWithPerm 在本机创建缺失父目录并以指定权限原子写入目标文件。
func (l *LocalTransport) WriteFileWithPerm(_ context.Context, filePath string, data []byte, perm os.FileMode) error {
	if len(data) > MaxUploadFileBytes {
		return fmt.Errorf("file size exceeds %d MiB limit", MaxUploadFileBytes>>20)
	}
	clean, err := ValidateFullWriteFilePath(filePath)
	if err != nil {
		return err
	}
	if perm == 0 {
		perm = 0o644
	}
	native := filepath.FromSlash(clean)
	var origStat os.FileInfo
	if st, sErr := os.Stat(native); sErr == nil {
		origStat = st
	}
	if err := os.MkdirAll(filepath.Dir(native), 0o755); err != nil {
		return err
	}
	tmp := randomAtomicTmpPath(native)
	if err := os.WriteFile(tmp, data, perm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(tmp, perm)
	preserveFileOwner(origStat, tmp)
	if err := atomicRenameLocal(tmp, native); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// runHostProbeWithSudoFallback 统一先普通用户探测，仅当需要提权时才尝试 sudo，遇受限 sudo 被拒平滑保留普通用户探测结果；
// 非密码 sudo 场景或普通账号无 sudoers 权限时不盲目喂密码触发 PAM 锁号。
func (t *SSHTransport) runHostProbeWithSudoFallback(ctx context.Context, script string, escalate func(out string, err error) bool) (string, error) {
	cmd := "sh -c " + shellQuote(script)
	b, err := t.runSession(ctx, cmd, nil, 256*1024, false)
	out := string(b)
	if !escalate(out, err) || ctx.Err() != nil || errors.Is(err, ErrTransportClosed) {
		return out, err
	}
	sb, sErr := t.runSession(ctx, "sudo -n "+cmd, nil, 256*1024, false)
	if sErr == nil {
		return string(sb), nil
	}
	if t.canUseSudoPassword() && (t.mode == ModeSudoPassStdio || isSudoPasswordRequired(sErr, sb)) {
		if pb, pErr := t.runSession(ctx, "sudo -k -S -p '' "+cmd, sudoStdin(t.cfg.Secret, nil), 256*1024, false); pErr == nil {
			return string(pb), nil
		}
	}
	return out, err
}

// ProbeFileAccess 探测远端主机目标配置文件的存在性与读写权限（若普通权限受限则自动探测 sudo 提权后是否可读写）。
func (t *SSHTransport) ProbeFileAccess(ctx context.Context, filePath string) (FileAccessState, error) {
	p := normalizePosixDir(filePath)
	if strings.TrimSpace(filePath) == "" || strings.ContainsRune(filePath, 0) || p == "/" {
		return FileAccessState{}, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	if isPseudoReadOnlyDir(p) {
		return FileAccessState{}, nil
	}
	if err := t.ensureClient(ctx); err != nil {
		return FileAccessState{}, err
	}

	script := fmt.Sprintf(`p=%s
if [ -d "$p" ]; then
  printf '0 0 0\n'
elif [ -e "$p" ]; then
  r=0; w=0
  [ -r "$p" ] && r=1
  dp=$(dirname -- "$p")
  [ -w "$p" ] && [ -w "$dp" ] && w=1
  printf '1 %%d %%d\n' "$r" "$w"
else
  d=$(dirname -- "$p")
  while [ ! -e "$d" ] && [ "$d" != "/" ] && [ "$d" != "." ]; do
    d=$(dirname -- "$d")
  done
  w=0
  [ -d "$d" ] && [ -w "$d" ] && w=1
  printf '0 0 %%d\n' "$w"
fi`, shellQuote(p))

	parseState := func(raw string) (FileAccessState, bool) {
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) < 3 {
			return FileAccessState{}, false
		}
		return FileAccessState{
			Exists:   fields[0] == "1",
			Readable: fields[1] == "1",
			Writable: fields[2] == "1",
		}, true
	}

	out, err := t.runHostProbeWithSudoFallback(ctx, script, func(s string, e error) bool {
		if e != nil {
			return true
		}
		st, ok := parseState(s)
		if !ok {
			return true
		}
		// 若普通权限不可写或不可读，尝试看 sudo 提权后是否可读写（与 WriteFileAtomic/ReadFile 行为严格一致）
		return !st.Writable || (st.Exists && !st.Readable)
	})
	if err != nil {
		return FileAccessState{}, err
	}
	st, _ := parseState(out)
	return st, nil
}

// ListDirectories 列出远端主机指定目录下的可见子目录、可写状态及当前登录账号主目录。
func (t *SSHTransport) ListDirectories(ctx context.Context, dirPath string) (*DirListing, error) {
	clean := normalizePosixDir(dirPath)
	if strings.ContainsRune(dirPath, 0) {
		return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	if err := t.ensureClient(ctx); err != nil {
		return nil, err
	}

	script := fmt.Sprintf(`orig_home="$HOME"
cd -- %s || exit 1
cur=$(pwd)
w=0
[ -w . ] && w=1
printf 'META\t%%s\t%%d\t%%s\n' "$cur" "$w" "$orig_home"
for entry in *; do
  [ -e "$entry" ] || continue
  if [ -d "$entry" ]; then
    printf 'DIR\t%%s\n' "$entry"
  fi
done`, shellQuote(clean))

	parseListing := func(raw string) (*DirListing, bool) {
		lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
		res := &DirListing{Path: clean, Dirs: []string{}}
		gotMeta := false
		for _, line := range lines {
			if strings.HasPrefix(line, "META\t") {
				parts := strings.SplitN(line, "\t", 4)
				if len(parts) >= 3 {
					gotMeta = true
					if strings.TrimSpace(parts[1]) != "" {
						res.Path = normalizePosixDir(parts[1])
					}
					res.Writable = parts[2] == "1" && !isPseudoReadOnlyDir(res.Path)
					if len(parts) == 4 {
						res.HomeDir = strings.TrimSpace(parts[3])
					}
				}
			} else if strings.HasPrefix(line, "DIR\t") {
				name := strings.TrimPrefix(line, "DIR\t")
				if name != "" && name != "." && name != ".." && !strings.HasPrefix(name, ".") {
					res.Dirs = append(res.Dirs, name)
				}
			}
		}
		sort.Strings(res.Dirs)
		return res, gotMeta
	}

	// 先读取非 sudo 下的真实用户 HOME 目录，以便即使走 sudo 后快捷跳转仍指向用户自己的家目录
	var sshUserHome string
	if hb, hErr := t.runSession(ctx, `sh -c 'printf "%s" "$HOME"'`, nil, 4096, false); hErr == nil {
		sshUserHome = strings.TrimSpace(string(hb))
	}

	out, err := t.runHostProbeWithSudoFallback(ctx, script, func(s string, e error) bool {
		if e != nil {
			return true
		}
		parsed, ok := parseListing(s)
		return !ok || !parsed.Writable
	})
	if err != nil {
		return nil, err
	}
	res, ok := parseListing(out)
	if !ok {
		return nil, fmt.Errorf("unexpected directory listing output")
	}
	if sshUserHome != "" {
		res.HomeDir = normalizePosixDir(sshUserHome)
	}
	return res, nil
}

// CreateDirectory 在远端主机上安全创建新文件夹（支持自动 sudo 提权）。
func (t *SSHTransport) CreateDirectory(ctx context.Context, dirPath string) error {
	clean := normalizePosixDir(dirPath)
	if strings.ContainsRune(dirPath, 0) || clean == "/" || isPseudoReadOnlyDir(clean) {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	base := path.Base(clean)
	if !IsSafeDirSegment(base) {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	if err := t.ensureClient(ctx); err != nil {
		return err
	}
	cmd := "mkdir -p -- " + shellQuote(clean)
	out, err := t.runPrivilegedCmd(ctx, "sh -c "+shellQuote(cmd), nil)
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w (%s)", err, msg)
		}
		return err
	}
	return nil
}

// CheckDirectories 批量检测远端主机上指定目录路径是否已存在（必要时自动尝试 sudo 探测受限父目录）。
func (t *SSHTransport) CheckDirectories(ctx context.Context, paths []string) ([]DirExistState, error) {
	var cleaned []string
	var origs []string
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" || strings.ContainsRune(p, 0) {
			continue
		}
		origs = append(origs, p)
		cleaned = append(cleaned, normalizePosixDir(p))
	}
	if len(cleaned) == 0 {
		return []DirExistState{}, nil
	}
	if err := t.ensureClient(ctx); err != nil {
		return nil, err
	}

	var sb strings.Builder
	for i, cp := range cleaned {
		fmt.Fprintf(&sb,
			"p=%s\nif [ -e \"$p\" ]; then printf '%d\\t1\\t1\\n'; else d=$(dirname -- \"$p\"); while [ ! -e \"$d\" ] && [ \"$d\" != \"/\" ] && [ \"$d\" != \".\" ]; do d=$(dirname -- \"$d\"); done; if [ -d \"$d\" ] && [ -r \"$d\" ] && [ -x \"$d\" ]; then printf '%d\\t0\\t1\\n'; else printf '%d\\t0\\t0\\n'; fi; fi\n",
			shellQuote(cp), i, i, i,
		)
	}
	type dirCheckItem struct {
		exists  bool
		certain bool
	}
	parseOut := func(raw string) (map[int]dirCheckItem, bool) {
		res := make(map[int]dirCheckItem, len(cleaned))
		for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
			parts := strings.Split(strings.TrimSpace(line), "\t")
			if len(parts) < 2 {
				continue
			}
			var idx int
			if _, sErr := fmt.Sscanf(parts[0], "%d", &idx); sErr == nil {
				certain := true
				if len(parts) >= 3 {
					certain = parts[2] == "1"
				}
				res[idx] = dirCheckItem{exists: parts[1] == "1", certain: certain}
			}
		}
		return res, len(res) == len(cleaned)
	}

	outStr, err := t.runHostProbeWithSudoFallback(ctx, sb.String(), func(s string, e error) bool {
		if e != nil {
			return true
		}
		m, ok := parseOut(s)
		if !ok {
			return true
		}
		// 仅当存在最近父目录不可读/不可遍历（certain=false）时才需要尝试 sudo 探测
		for _, item := range m {
			if !item.exists && !item.certain {
				return true
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	m, _ := parseOut(outStr)
	out := make([]DirExistState, len(origs))
	for i, orig := range origs {
		out[i] = DirExistState{
			Path:   orig,
			Exists: m[i].exists,
		}
	}
	return out, nil
}

// EnsureDirectoryPath 按完整绝对路径在远端主机创建多级文件夹（支持自动 sudo 提权）。
func (t *SSHTransport) EnsureDirectoryPath(ctx context.Context, dirPath string) error {
	clean, err := validateFullCreateDirPath(dirPath)
	if err != nil {
		return err
	}
	if err := t.ensureClient(ctx); err != nil {
		return err
	}
	cmd := "mkdir -p -- " + shellQuote(clean)
	out, err := t.runPrivilegedCmd(ctx, "sh -c "+shellQuote(cmd), nil)
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w (%s)", err, msg)
		}
		return err
	}
	return nil
}

// WriteFileWithPerm 在远端主机上自动创建父目录并以指定权限原子写入单文件（支持自动 sudo 提权）。
func (t *SSHTransport) WriteFileWithPerm(ctx context.Context, filePath string, data []byte, perm os.FileMode) error {
	if len(data) > MaxUploadFileBytes {
		return fmt.Errorf("file size exceeds %d MiB limit", MaxUploadFileBytes>>20)
	}
	clean, err := ValidateFullWriteFilePath(filePath)
	if err != nil {
		return err
	}
	if err := t.ensureClient(ctx); err != nil {
		return err
	}
	if perm == 0 {
		perm = 0o644
	}
	dir := path.Dir(clean)
	tmp := randomAtomicTmpPath(clean)
	modeOctal := fmt.Sprintf("%04o", perm.Perm())
	// 1. 不在 chmod 权限参数后使用 `--`（OpenWrt musl BusyBox 将 `--` 当文件名报 ENOENT）；
	// 2. 写前 cp -p 保留已有文件属主；
	// 3. 0 字节写入使用 `: > tmp` 且 payload=nil，防止 NOPASSWD 主机把 sudo 密码写入目标文件。
	writeStep := fmt.Sprintf("cat > %s", shellQuote(tmp))
	var payload []byte = data
	if len(data) == 0 {
		writeStep = fmt.Sprintf(": > %s", shellQuote(tmp))
		payload = nil
	}
	script := fmt.Sprintf(
		"mkdir -p -- %s && umask 077 && { { cp -p -- %s %s 2>/dev/null && chmod u+w %s 2>/dev/null || :; } && %s && chmod %s %s && mv -f -- %s %s || { rm -f -- %s; exit 1; }; }",
		shellQuote(dir),
		shellQuote(clean),
		shellQuote(tmp),
		shellQuote(tmp),
		writeStep,
		modeOctal,
		shellQuote(tmp),
		shellQuote(tmp),
		shellQuote(clean),
		shellQuote(tmp),
	)
	out, err := t.runPrivilegedCmd(ctx, "sh -c "+shellQuote(script), payload)
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w (%s)", err, msg)
		}
		return err
	}
	return nil
}
