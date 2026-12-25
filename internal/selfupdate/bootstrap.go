package selfupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/version"
)

const (
	envBootstrapped   = "DKSTORE_BOOTSTRAPPED"
	envBaseExecutable = "DKSTORE_BASE_EXE"
	maxBootAttempts   = 3
)

// OverrideState 记录持久化数据目录下热更新二进制（<DataDir>/bin/dkstore）的状态与熔断保护计数。
type OverrideState struct {
	Version           string `json:"version"`
	SHA256            string `json:"sha256"`
	PrevVersion       string `json:"prevVersion,omitempty"`
	PrevSHA256        string `json:"prevSha256,omitempty"`
	BaseExeSHA256     string `json:"baseExeSha256,omitempty"`
	FallbackPath      string `json:"fallbackPath,omitempty"`
	BootAttempts      int    `json:"bootAttempts"`
	Healthy           bool   `json:"healthy"`
	RolledBackNote    string `json:"rolledBackNote,omitempty"`
	RolledBackVersion string `json:"rolledBackVersion,omitempty"`
	UpdatedAt         int64  `json:"updatedAt"`
}

// OverrideBinaryPath 返回数据目录下的持久化自更新二进制路径。
func OverrideBinaryPath(dataDir string) string {
	name := "dkstore"
	if runtime.GOOS == "windows" {
		name = "dkstore.exe"
	}
	return filepath.Join(dataDir, "bin", name)
}

func overrideStatePath(dataDir string) string {
	return filepath.Join(dataDir, "bin", "state.json")
}

func readOverrideState(dataDir string) (OverrideState, error) {
	var st OverrideState
	b, err := os.ReadFile(overrideStatePath(dataDir))
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	return st, nil
}

func writeOverrideState(dataDir string, st OverrideState) error {
	dir := filepath.Join(dataDir, "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := overrideStatePath(dataDir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, overrideStatePath(dataDir))
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sameFilePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 == nil && err2 == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// MaybeBootstrap 在进程启动初期检查 <DataDir>/bin/dkstore 是否存在有效的新版二进制；
// 若存在且未触发连续启动失败熔断，则调用 execve 原地切换至新版运行（保持 PID 不变）。
func MaybeBootstrap(dataDir string, log *slog.Logger) {
	if runtime.GOOS == "windows" || dataDir == "" {
		return
	}
	if os.Getenv(envBootstrapped) == "1" {
		return
	}

	overrideBin := OverrideBinaryPath(dataDir)
	exePath, _ := os.Executable()
	info, err := os.Stat(overrideBin)
	if err != nil || info.IsDir() || info.Size() == 0 {
		cleanupStaleOverrideStateIfUpgraded(dataDir, exePath)
		return
	}
	if exePath != "" && sameFilePath(exePath, overrideBin) {
		return
	}

	st, stErr := readOverrideState(dataDir)
	if stErr != nil || strings.TrimSpace(st.SHA256) == "" {
		_ = os.Remove(overrideBin)
		_ = os.Remove(overrideBin + ".prev")
		_ = os.Remove(overrideStatePath(dataDir))
		if log != nil {
			log.Warn("热更状态文件缺失或无哈希校验值，已拒绝加载并清理覆盖二进制", "err", stErr)
		}
		return
	}
	curBaseHash, _ := fileSHA256(exePath)

	// 若外层镜像或系统套件本身已被用户更新（外层哈希发生变化且版本 >= 热更版本，或非语义化热更包下外层已更新），自动归位并清理旧热更文件。
	// 外层未变更时保留用户离线上传的降级包；外层追平时若存在更高故障版本的熔断记录则保留熔断版本防止自动更新重踩。
	pOuter := version.ParseTag(version.Version)
	pOver := version.ParseTag(st.Version)
	outerChanged := st.BaseExeSHA256 != "" && curBaseHash != "" && curBaseHash != st.BaseExeSHA256
	retireOverride := false
	if pOuter.Scheme != version.SchemeUnknown && pOver.Scheme != version.SchemeUnknown {
		cmp := version.Compare(pOuter, pOver)
		if (outerChanged && cmp >= 0) || (st.BaseExeSHA256 == "" && cmp > 0) {
			retireOverride = true
		}
	} else if pOuter.Scheme != version.SchemeUnknown && pOver.Scheme == version.SchemeUnknown && outerChanged {
		retireOverride = true
	}
	if retireOverride {
		_ = os.Remove(overrideBin)
		_ = os.Remove(overrideBin + ".prev")
		if st.FallbackPath != "" {
			_ = os.Remove(st.FallbackPath)
		}
		if exePath != "" {
			_ = os.Remove(filepath.Join(filepath.Dir(exePath), ".dkstore-override"))
		}
		keepRollback := false
		if rbVer := strings.TrimSpace(st.RolledBackVersion); rbVer != "" {
			pRB := version.ParseTag(rbVer)
			if pOuter.Scheme != version.SchemeUnknown && pRB.Scheme != version.SchemeUnknown && version.Compare(pRB, pOuter) > 0 {
				keepRollback = true
			}
		}
		if keepRollback {
			_ = writeOverrideState(dataDir, OverrideState{
				RolledBackVersion: st.RolledBackVersion,
				RolledBackNote:    st.RolledBackNote,
				UpdatedAt:         time.Now().Unix(),
			})
		} else {
			_ = os.Remove(overrideStatePath(dataDir))
		}
		if log != nil {
			log.Info("检测到外层程序版本已追平或超越热更包，自动切回主程序", "outer", version.Version, "override", st.Version)
		}
		return
	}

	// 连续启动未就绪熔断保护（防止损坏包导致容器/服务无限重启）
	if !st.Healthy && st.BootAttempts >= maxBootAttempts {
		attempts := st.BootAttempts
		restored := rollbackOverrideBinary(dataDir, overrideBin, &st, func(failedVer, targetVer string) string {
			return fmt.Sprintf("%s failed to start %d times; rolled back to %s", failedVer, attempts, targetVer)
		})
		if log != nil {
			log.Warn("热更二进制连续启动失败，已自动熔断回退", "failedVersion", st.RolledBackVersion, "attempts", attempts, "restoredPrev", restored)
		}
		if !restored {
			return
		}
	}

	// 校验文件哈希与架构头合法性
	actualHash, err := fileSHA256(overrideBin)
	if err != nil || !strings.EqualFold(actualHash, st.SHA256) {
		restored := rollbackOverrideBinary(dataDir, overrideBin, &st, func(_, _ string) string {
			return "override binary checksum mismatch; rolled back"
		})
		if !restored {
			return
		}
	}
	if hdrErr := verifyBinaryFileArch(overrideBin, runtime.GOOS, runtime.GOARCH); hdrErr != nil {
		restored := rollbackOverrideBinary(dataDir, overrideBin, &st, func(_, _ string) string {
			return "override binary architecture invalid; rolled back"
		})
		if !restored {
			return
		}
	}

	_ = os.Chmod(overrideBin, 0o755)
	st.BootAttempts++
	st.Healthy = false
	if wErr := writeOverrideState(dataDir, st); wErr != nil {
		if log != nil {
			log.Warn("写入热更启动计数失败，放弃切换以避免无限重启", "err", wErr)
		}
		return
	}

	env := withEnv(os.Environ(), envBootstrapped, "1")
	if exePath != "" {
		env = withEnv(env, envBaseExecutable, exePath)
	}
	tryExecWithNoexecFallback := func(binPath string) error {
		err := execReplaceProcess(binPath, os.Args, env)
		if err != nil && errors.Is(err, os.ErrPermission) {
			if binBytes, rErr := os.ReadFile(binPath); rErr == nil {
				if fbPath, _, fbErr := stageExecFallbackCopy(binBytes, exePath); fbErr == nil {
					st.FallbackPath = fbPath
					_ = writeOverrideState(dataDir, st)
					return execReplaceProcess(fbPath, os.Args, env)
				}
			}
		}
		return err
	}
	if err := tryExecWithNoexecFallback(overrideBin); err != nil {
		restored := rollbackOverrideBinary(dataDir, overrideBin, &st, func(_, _ string) string {
			return fmt.Sprintf("exec override failed (%v); rolled back", err)
		})
		if restored {
			_ = os.Chmod(overrideBin, 0o755)
			st.BootAttempts = 1
			st.Healthy = false
			if writeOverrideState(dataDir, st) == nil {
				if tryExecWithNoexecFallback(overrideBin) == nil {
					return
				}
			}
			_ = os.Remove(overrideBin)
			_ = writeOverrideState(dataDir, st)
		}
		if log != nil {
			log.Warn("切换热更二进制失败，继续运行原程序", "err", err)
		}
	}
}

// rollbackOverrideBinary 在新版热更二进制启动失败时优先恢复上一次健康运行的 .prev 热更二进制，无有效 .prev 时回退至外层主程序并记录 RolledBackVersion。
func rollbackOverrideBinary(dataDir, overrideBin string, st *OverrideState, noteFn func(failedVer, targetVer string) string) bool {
	failedVer := strings.TrimSpace(st.Version)
	prevBin := overrideBin + ".prev"
	prevHash := strings.TrimSpace(st.PrevSHA256)
	if prevHash != "" {
		if actualPrev, pErr := fileSHA256(prevBin); pErr == nil && strings.EqualFold(actualPrev, prevHash) {
			if verifyBinaryFileArch(prevBin, runtime.GOOS, runtime.GOARCH) == nil {
				if os.Rename(prevBin, overrideBin) == nil {
					targetVer := nonEmpty(st.PrevVersion, version.Version)
					st.Version = strings.TrimSpace(st.PrevVersion)
					st.SHA256 = prevHash
					st.PrevVersion = ""
					st.PrevSHA256 = ""
					st.BootAttempts = 0
					st.Healthy = true
					st.RolledBackVersion = failedVer
					st.RolledBackNote = noteFn(nonEmpty(failedVer, "update"), targetVer)
					_ = writeOverrideState(dataDir, *st)
					return true
				}
			}
		}
	}
	_ = os.Remove(overrideBin)
	_ = os.Remove(prevBin)
	st.PrevVersion = ""
	st.PrevSHA256 = ""
	st.RolledBackVersion = failedVer
	st.RolledBackNote = noteFn(nonEmpty(failedVer, "update"), version.Version)
	_ = writeOverrideState(dataDir, *st)
	return false
}

func cleanupStaleOverrideStateIfUpgraded(dataDir, exePath string) {
	if dataDir == "" {
		return
	}
	_ = os.Remove(OverrideBinaryPath(dataDir) + ".prev")
	if exePath != "" {
		_ = os.Remove(filepath.Join(filepath.Dir(exePath), ".dkstore-override"))
	}
	st, err := readOverrideState(dataDir)
	if err != nil {
		return
	}
	if st.FallbackPath != "" {
		_ = os.Remove(st.FallbackPath)
	}
	rolledVer := strings.TrimSpace(st.RolledBackVersion)
	if rolledVer == "" {
		if strings.TrimSpace(st.RolledBackNote) == "" {
			_ = os.Remove(overrideStatePath(dataDir))
		}
		return
	}
	pOuter := version.ParseTag(version.Version)
	pRolled := version.ParseTag(rolledVer)
	if pOuter.Scheme != version.SchemeUnknown && pRolled.Scheme != version.SchemeUnknown && version.Compare(pOuter, pRolled) >= 0 {
		_ = os.Remove(overrideStatePath(dataDir))
	}
}

// MarkBootHealthy 在数据库打开且 HTTP 服务成功监听后调用，清零启动失败计数、标记当前热更包健康并清理 Windows 旧版备份文件。
func MarkBootHealthy(dataDir string) {
	cleanupStaleOldBinary()
	if dataDir == "" {
		return
	}
	overrideBin := OverrideBinaryPath(dataDir)
	if _, err := os.Stat(overrideBin); err != nil {
		exePath, _ := os.Executable()
		cleanupStaleOverrideStateIfUpgraded(dataDir, exePath)
		return
	}
	if runtime.GOOS != "windows" && os.Getenv(envBootstrapped) != "1" {
		return
	}
	st, err := readOverrideState(dataDir)
	if err != nil || strings.TrimSpace(st.SHA256) == "" {
		return
	}
	if exePath, exeErr := os.Executable(); exeErr == nil && exePath != "" {
		if runHash, hErr := fileSHA256(exePath); hErr == nil && runHash != "" && !strings.EqualFold(runHash, strings.TrimSpace(st.SHA256)) {
			return
		}
	}
	if st.Healthy && st.BootAttempts == 0 {
		return
	}
	st.BootAttempts = 0
	st.Healthy = true
	st.UpdatedAt = time.Now().Unix()
	_ = writeOverrideState(dataDir, st)
}

// ExecReload 在优雅关闭 HTTP 与数据库连接后，原地切换进程映像至新版可执行文件（Linux 保持 PID 不变，Windows 拉起新进程退出）。
func ExecReload(targetBin, dataDir string) error {
	env := os.Environ()
	overrideBin := OverrideBinaryPath(dataDir)
	isFallbackOverride := strings.HasSuffix(filepath.Base(targetBin), ".dkstore-override")
	if isFallbackOverride || (dataDir != "" && sameFilePath(targetBin, overrideBin)) {
		env = withEnv(env, envBootstrapped, "1")
		if os.Getenv(envBaseExecutable) == "" {
			if exe, err := os.Executable(); err == nil && exe != "" &&
				!sameFilePath(exe, overrideBin) && !strings.HasSuffix(filepath.Base(exe), ".dkstore-override") {
				env = withEnv(env, envBaseExecutable, exe)
			}
		}
	} else {
		env = withEnv(env, envBootstrapped, "0")
	}
	return execReplaceProcess(targetBin, os.Args, env)
}

// stageExecFallbackCopy 在数据目录挂载了 noexec 时，将已校验的新版二进制拷入容器/系统可执行目录以供运行。
func stageExecFallbackCopy(binBytes []byte, baseExe string) (string, string, error) {
	var dirs []string
	if baseExe != "" {
		if absBase, err := filepath.Abs(baseExe); err == nil && absBase != "" {
			baseExe = absBase
		}
		if resolved, err := filepath.EvalSymlinks(baseExe); err == nil && resolved != "" {
			dirs = append(dirs, filepath.Dir(resolved))
		} else {
			dirs = append(dirs, filepath.Dir(baseExe))
		}
	}
	dirs = append(dirs, "/usr/local/bin", "/dev/shm", "/run")

	var lastErr error
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		d = filepath.Clean(d)
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue
		}
		dst := filepath.Join(d, ".dkstore-override")
		tmp := fmt.Sprintf("%s.tmp-%d", dst, time.Now().UnixNano())
		if err := os.WriteFile(tmp, binBytes, 0o755); err != nil {
			_ = os.Remove(tmp)
			lastErr = err
			continue
		}
		ver, pErr := probeBinaryVersion(tmp)
		if pErr != nil {
			_ = os.Remove(tmp)
			lastErr = pErr
			continue
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			lastErr = err
			continue
		}
		return dst, ver, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no executable fallback directory available")
	}
	return "", "", lastErr
}

// RolledBackNote 读取并返回可能存在的自动熔断回退提示。
func RolledBackNote(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	st, err := readOverrideState(dataDir)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(st.RolledBackNote)
}

// RolledBackVersion 返回上次熔断回退的版本号（供自动更新跳过该版本及界面展示）。
func RolledBackVersion(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	st, err := readOverrideState(dataDir)
	if err != nil {
		return ""
	}
	if v := strings.TrimSpace(st.RolledBackVersion); v != "" {
		return ensureVPrefix(v)
	}
	if strings.TrimSpace(st.RolledBackNote) != "" && strings.TrimSpace(st.Version) != "" {
		return ensureVPrefix(st.Version)
	}
	return ""
}

// isVersionSkippedByRollback 判断自动更新是否应跳过目标版本（目标版本 <= 已熔断回退版本时跳过，出现更高版本后恢复）。
func isVersionSkippedByRollback(latestVer, rolledBackVer string) bool {
	latestVer = strings.TrimSpace(latestVer)
	rolledBackVer = strings.TrimSpace(rolledBackVer)
	if latestVer == "" || rolledBackVer == "" {
		return false
	}
	if strings.EqualFold(ensureVPrefix(latestVer), ensureVPrefix(rolledBackVer)) {
		return true
	}
	pLatest := version.ParseTag(latestVer)
	pRolled := version.ParseTag(rolledBackVer)
	if pLatest.Scheme != version.SchemeUnknown && pRolled.Scheme != version.SchemeUnknown {
		return version.Compare(pLatest, pRolled) <= 0
	}
	return false
}

func withEnv(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			out = append(out, prefix+val)
			replaced = true
		} else {
			out = append(out, kv)
		}
	}
	if !replaced {
		out = append(out, prefix+val)
	}
	return out
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return fallback
}
