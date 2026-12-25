package synology

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
	"github.com/kukushouhou/DKStore/internal/transport"
)

const dsmEnvRefHeaderPrefix = "# dkstore-env-source: "

// statDSMPath 通过 SYNO.FileStation.List getinfo 检测群晖共享路径（目录或单文件，含隐藏文件 .env）是否存在。
func (c *dsmClient) statDSMPath(ctx context.Context, sharePath string) (exists bool, isDir bool, err error) {
	clean := path.Clean("/" + strings.TrimSpace(sharePath))
	if clean == "/" || clean == "." {
		return false, false, nil
	}
	if strings.Count(strings.Trim(clean, "/"), "/") == 0 {
		return true, true, nil
	}
	var data struct {
		Files []struct {
			Path  string `json:"path"`
			Name  string `json:"name"`
			IsDir bool   `json:"isdir"`
			Code  int    `json:"code"`
		} `json:"files"`
	}
	callErr := c.call(ctx, "SYNO.FileStation.List", "2", "getinfo", map[string]string{
		"path": jsonParam([]string{clean}),
	}, &data)
	if callErr == nil && len(data.Files) > 0 {
		f := data.Files[0]
		if f.Code == 0 {
			return true, f.IsDir, nil
		}
		if f.Code == 408 || f.Code == 401 || f.Code == 400 || f.Code == 418 {
			return false, false, nil
		}
		return false, false, &DSMError{API: "SYNO.FileStation.List", Method: "getinfo", Code: f.Code}
	}
	// 兜底：部分旧版固件或模拟测试未实现 getinfo 时，列出父目录全部条目比对文件名
	parent := path.Dir(clean)
	base := path.Base(clean)
	var listData struct {
		Files []struct {
			Name  string `json:"name"`
			IsDir bool   `json:"isdir"`
		} `json:"files"`
	}
	lErr := c.call(ctx, "SYNO.FileStation.List", "2", "list", map[string]string{
		"folder_path": jsonParam(parent),
		"filetype":    `"all"`,
	}, &listData)
	if lErr == nil {
		for _, item := range listData.Files {
			if item.Name == base {
				return true, item.IsDir, nil
			}
		}
		return false, false, nil
	}
	var de *DSMError
	if (errors.As(lErr, &de) && (de.Code == 408 || de.Code == 401 || de.Code == 400 || de.Code == 418)) ||
		(callErr != nil && errors.As(callErr, &de) && (de.Code == 408 || de.Code == 401 || de.Code == 400 || de.Code == 418)) {
		return false, false, nil
	}
	if callErr != nil {
		return false, false, callErr
	}
	return false, false, lErr
}

type redactedSIDErr struct {
	msg   string
	cause error
}

func (e *redactedSIDErr) Error() string { return e.msg }
func (e *redactedSIDErr) Unwrap() error { return e.cause }

func sanitizeDSMSIDErr(err error, sid string) error {
	if err == nil || strings.TrimSpace(sid) == "" {
		return err
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, sid, "[REDACTED]")
	if esc := url.QueryEscape(sid); esc != "" && esc != sid {
		msg = strings.ReplaceAll(msg, esc, "[REDACTED]")
	}
	if msg == err.Error() {
		return err
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return &redactedSIDErr{msg: msg, cause: ue.Err}
	}
	return errors.New(msg)
}

// uploadDSMFile 通过 SYNO.FileStation.Upload v2 将文件上传并覆盖写入到指定共享目录下。
func (c *dsmClient) uploadDSMFile(ctx context.Context, shareDir, fileName string, data []byte) error {
	if len(data) > transport.MaxUploadFileBytes {
		return fmt.Errorf("file size exceeds %d MiB limit", transport.MaxUploadFileBytes>>20)
	}
	sid, err := c.currentSID(ctx)
	if err != nil {
		return err
	}
	err = c.doUploadDSMFile(ctx, sid, shareDir, fileName, data)
	var de *DSMError
	if errors.As(err, &de) && de.SessionExpired() {
		newSID, loginErr := c.relogin(ctx, sid)
		if loginErr != nil {
			return loginErr
		}
		return c.doUploadDSMFile(ctx, newSID, shareDir, fileName, data)
	}
	return err
}

func (c *dsmClient) doUploadDSMFile(ctx context.Context, sid, shareDir, fileName string, data []byte) error {
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	// SYNO.FileStation.Upload v2 要求元数据字段必须排在二进制 file 字段之前
	_ = mw.WriteField("path", shareDir)
	_ = mw.WriteField("create_parents", "true")
	_ = mw.WriteField("overwrite", "true")
	fw, err := mw.CreateFormFile("file", fileName)
	if err != nil {
		return err
	}
	if _, err := fw.Write(data); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	q := url.Values{
		"api":     {"SYNO.FileStation.Upload"},
		"version": {"2"},
		"method":  {"upload"},
		"_sid":    {sid},
	}
	cctx, cancel := context.WithTimeout(ctx, dsmDefaultTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, c.cfg.URL+"/webapi/entry.cgi?"+q.Encode(), &bodyBuf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return sanitizeDSMSIDErr(err, sid)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var env struct {
		Success bool `json:"success"`
		Error   struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &env); err != nil {
		return &dsmDecodeError{API: "SYNO.FileStation.Upload", Method: "upload", Err: err}
	}
	if !env.Success {
		return &DSMError{API: "SYNO.FileStation.Upload", Method: "upload", Code: env.Error.Code}
	}
	return nil
}

// downloadDSMFile 通过 SYNO.FileStation.Download v2 读取群晖共享路径下的单文件内容。
func (c *dsmClient) downloadDSMFile(ctx context.Context, shareFilePath string) ([]byte, error) {
	exists, isDir, err := c.statDSMPath(ctx, shareFilePath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, os.ErrNotExist
	}
	if isDir {
		return nil, fmt.Errorf("path is a directory: %s", shareFilePath)
	}
	sid, err := c.currentSID(ctx)
	if err != nil {
		return nil, err
	}
	b, err := c.doDownloadDSMFile(ctx, sid, shareFilePath)
	var de *DSMError
	if errors.As(err, &de) && de.SessionExpired() {
		newSID, loginErr := c.relogin(ctx, sid)
		if loginErr != nil {
			return nil, loginErr
		}
		return c.doDownloadDSMFile(ctx, newSID, shareFilePath)
	}
	return b, err
}

func (c *dsmClient) doDownloadDSMFile(ctx context.Context, sid, shareFilePath string) ([]byte, error) {
	q := url.Values{
		"api":     {"SYNO.FileStation.Download"},
		"version": {"2"},
		"method":  {"download"},
		"path":    {jsonParam([]string{shareFilePath})},
		"mode":    {`"open"`},
		"_sid":    {sid},
	}
	cctx, cancel := context.WithTimeout(ctx, dsmDefaultTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, c.cfg.URL+"/webapi/entry.cgi?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, sanitizeDSMSIDErr(err, sid)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, os.ErrNotExist
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, transport.MaxUploadFileBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > transport.MaxUploadFileBytes {
		return nil, fmt.Errorf("file size exceeds %d MiB limit", transport.MaxUploadFileBytes>>20)
	}
	// 当文件不存在或会话失效时，Download 接口不返回 Content-Disposition，而是返回 JSON 错误信封
	if strings.TrimSpace(resp.Header.Get("Content-Disposition")) == "" && len(data) < 4096 {
		var env struct {
			Success *bool `json:"success"`
			Error   struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(bytes.TrimSpace(data), &env) == nil && env.Success != nil && !*env.Success && env.Error.Code != 0 {
			if env.Error.Code == 408 || env.Error.Code == 401 {
				return nil, os.ErrNotExist
			}
			return nil, &DSMError{API: "SYNO.FileStation.Download", Method: "download", Code: env.Error.Code}
		}
	}
	return data, nil
}

// isDSMSharedFolderRoot 判断群晖共享路径是否为根 "/" 或顶层共享文件夹根（如 "/docker"、"/homes"），此类路径严禁通过 FileStation 删除。
func isDSMSharedFolderRoot(sharePath string) bool {
	clean := path.Clean("/" + strings.TrimSpace(sharePath))
	if clean == "/" || clean == "." {
		return true
	}
	return strings.Count(strings.Trim(clean, "/"), "/") == 0
}

// batchStatDSMPaths 通过单次 SYNO.FileStation.List getinfo 批量检测一组共享路径是否存在，用于目录浏览时快速标记残留配置。
func (c *dsmClient) batchStatDSMPaths(ctx context.Context, sharePaths []string) map[string]bool {
	out := make(map[string]bool, len(sharePaths))
	if len(sharePaths) == 0 {
		return out
	}
	cleanList := make([]string, 0, len(sharePaths))
	seen := make(map[string]bool, len(sharePaths))
	for _, raw := range sharePaths {
		cl := path.Clean("/" + strings.TrimSpace(raw))
		if cl == "/" || cl == "." || seen[cl] {
			continue
		}
		seen[cl] = true
		cleanList = append(cleanList, cl)
	}
	if len(cleanList) == 0 {
		return out
	}
	var data struct {
		Files []struct {
			Path  string `json:"path"`
			IsDir bool   `json:"isdir"`
			Code  int    `json:"code"`
		} `json:"files"`
	}
	if err := c.call(ctx, "SYNO.FileStation.List", "2", "getinfo", map[string]string{
		"path": jsonParam(cleanList),
	}, &data); err == nil && len(data.Files) > 0 {
		for i, f := range data.Files {
			if f.Code != 0 {
				continue
			}
			p := path.Clean("/" + strings.TrimSpace(f.Path))
			if p != "/" && p != "." {
				out[p] = true
			} else if i < len(cleanList) {
				out[cleanList[i]] = true
			}
		}
		return out
	}
	for _, cl := range cleanList {
		if ex, _, sErr := c.statDSMPath(ctx, cl); sErr == nil && ex {
			out[cl] = true
		}
	}
	return out
}

// deleteDSMSharePathRecursive 通过 SYNO.FileStation.Delete v2 递归删除共享文件夹下的普通子目录或单文件（严格拒绝删除共享文件夹根目录）。
func (c *dsmClient) deleteDSMSharePathRecursive(ctx context.Context, sharePath string) error {
	clean := path.Clean("/" + strings.TrimSpace(sharePath))
	if isDSMSharedFolderRoot(clean) {
		return i18n.NewEngineError(i18n.MsgCleanDirProtected)
	}
	if exists, _, sErr := c.statDSMPath(ctx, clean); sErr == nil && !exists {
		return nil
	}

	var startRes struct {
		TaskID string `json:"taskid"`
	}
	startErr := c.call(ctx, "SYNO.FileStation.Delete", "2", "start", map[string]string{
		"path":      jsonParam([]string{clean}),
		"recursive": "true",
	}, &startRes)
	if startErr == nil && strings.TrimSpace(startRes.TaskID) != "" {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
		}
		pollWait := 250 * time.Millisecond
		if taskPollInterval < pollWait && taskPollInterval > 0 {
			pollWait = taskPollInterval
		}
		ticker := time.NewTicker(pollWait)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				var st struct {
					Finished bool `json:"finished"`
					Errors   []struct {
						Code int    `json:"code"`
						Path string `json:"path"`
					} `json:"errors"`
				}
				if err := c.call(ctx, "SYNO.FileStation.Delete", "2", "status", map[string]string{
					"taskid": jsonParam(startRes.TaskID),
				}, &st); err != nil {
					return err
				}
				if !st.Finished {
					continue
				}
				for _, fe := range st.Errors {
					if fe.Code != 0 && fe.Code != 408 && fe.Code != 401 {
						return &DSMError{API: "SYNO.FileStation.Delete", Method: "status", Code: fe.Code}
					}
				}
				return nil
			}
		}
	}

	err := c.call(ctx, "SYNO.FileStation.Delete", "2", "delete", map[string]string{
		"path":      jsonParam([]string{clean}),
		"recursive": "true",
	}, nil)
	var de *DSMError
	if errors.As(err, &de) && (de.Code == 408 || de.Code == 401) {
		return nil
	}
	return err
}

// deleteDSMFile 尽力删除新建失败回滚时产生的单文件（如 .env）；若目标为目录或状态探测失败则拒绝递归删除（失败关闭）。
func (c *dsmClient) deleteDSMFile(ctx context.Context, shareFilePath string) error {
	exists, isDir, err := c.statDSMPath(ctx, shareFilePath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if isDir {
		return fmt.Errorf("refusing to delete directory as single file: %s", shareFilePath)
	}
	return c.deleteDSMSharePathRecursive(ctx, shareFilePath)
}

// ensureRegistryRegistered 确保第三方仓库域名已在群晖 SYNO.Docker.Registry 列表中注册（不写入全局账号密码，由每次 pull_start 按镜像独立传参认证，避免多作者同域名凭证覆盖）。
// 返回群晖中实际匹配或新注册的仓库 URL（保留用户已配置的 http:// 等协议）。
func (c *dsmClient) ensureRegistryRegistered(ctx context.Context, registryURL string) string {
	regURL := strings.TrimRight(strings.TrimSpace(registryURL), "/")
	if regURL == "" {
		return ""
	}
	stripScheme := func(u string) string {
		low := strings.ToLower(u)
		if strings.HasPrefix(low, "https://") {
			return u[8:]
		}
		if strings.HasPrefix(low, "http://") {
			return u[7:]
		}
		return u
	}
	regName := stripScheme(regURL)
	items, _, err := c.getRegistries(ctx)
	if err == nil {
		for _, item := range items {
			itemURL := strings.TrimRight(strings.TrimSpace(item.URL), "/")
			itemHost := stripScheme(itemURL)
			if strings.EqualFold(itemURL, regURL) || (regName != "" && strings.EqualFold(itemHost, regName)) {
				if itemURL != "" {
					return itemURL
				}
				return regURL
			}
		}
	}
	_ = c.call(ctx, "SYNO.Docker.Registry", "1", "add", map[string]string{
		"name":             jsonParam(regName),
		"url":              jsonParam(regURL),
		"enable_trust_SSC": "false",
		"username":         jsonParam(""),
		"password":         jsonParam(""),
	}, nil)
	return regURL
}

// ReadHostFile 读取群晖设备指定绝对路径的单文件内容（SSH/Local 委托底层传输层，纯 DSM WebAPI 走 SYNO.FileStation.Download）。
func (a *Adapter) ReadHostFile(ctx context.Context, filePath string) ([]byte, error) {
	if a.dock != nil {
		return a.dock.ReadHostFile(ctx, filePath)
	}
	if a.dsmCli == nil {
		return nil, i18n.NewHostError("dsm.not_configured", nil)
	}
	clean, err := transport.ValidateFullWriteFilePath(filePath)
	if err != nil {
		return nil, err
	}
	shares, err := a.dsmCli.listSharedFolders(ctx)
	if err != nil {
		return nil, err
	}
	sp, _, ok := resolveDSMSharePathWithShares(shares, clean)
	if !ok || sp == "/" {
		return nil, i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	return a.dsmCli.downloadDSMFile(ctx, sp)
}

// WriteHostFile 将单文件内容写入群晖设备指定绝对路径（SSH/Local 走原子文件写入，纯 DSM WebAPI 走 SYNO.FileStation.Upload）。
func (a *Adapter) WriteHostFile(ctx context.Context, filePath string, data []byte, mode uint32) error {
	if a.dock != nil {
		return a.dock.WriteHostFile(ctx, filePath, data, mode)
	}
	if a.dsmCli == nil {
		return i18n.NewHostError("dsm.not_configured", nil)
	}
	clean, err := transport.ValidateFullWriteFilePath(filePath)
	if err != nil {
		return err
	}
	shares, err := a.dsmCli.listSharedFolders(ctx)
	if err != nil {
		return err
	}
	sp, _, ok := resolveDSMSharePathWithShares(shares, clean)
	if !ok || sp == "/" {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	shareDir := path.Dir(sp)
	fileName := path.Base(sp)
	if shareDir == "/" || shareDir == "." || fileName == "" || fileName == "." {
		return i18n.NewEngineError(i18n.MsgTransportInvalidPath)
	}
	return a.dsmCli.uploadDSMFile(ctx, shareDir, fileName, data)
}

// resolveDSMProjectEnvFileAndContentStrict 严格读取群晖原生项目的 .env 路径与现有内容；
// 仅当文件不存在时返回空内容与 nil 错误，遇到权限/网络/I/O 错误直接向上返回（失败关闭）。
func (a *Adapter) resolveDSMProjectEnvFileAndContentStrict(ctx context.Context, projectDir string) (envPath string, envContent string, err error) {
	cleanDir := strings.TrimRight(strings.TrimSpace(projectDir), "/")
	if cleanDir == "" {
		return "", "", nil
	}
	defaultEnv := cleanDir + "/.env"
	b, rErr := a.ReadHostFile(ctx, defaultEnv)
	if rErr != nil {
		if transport.IsNotExistError(rErr) {
			return defaultEnv, "", nil
		}
		return defaultEnv, "", rErr
	}
	text := string(b)
	firstLine, rest, _ := strings.Cut(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if strings.HasPrefix(firstLine, dsmEnvRefHeaderPrefix) {
		extPath := strings.TrimSpace(strings.TrimPrefix(firstLine, dsmEnvRefHeaderPrefix))
		if extPath != "" && extPath != defaultEnv {
			extBytes, eErr := a.ReadHostFile(ctx, extPath)
			if eErr == nil {
				return extPath, string(extBytes), nil
			}
			if transport.IsNotExistError(eErr) {
				return extPath, rest, nil
			}
			return extPath, "", eErr
		}
	}
	return defaultEnv, text, nil
}

// resolveDSMProjectEnvFileAndContent 读取群晖原生项目的 .env 路径与现有内容（若用户曾指定外部自定义路径则自动跟随）。
func (a *Adapter) resolveDSMProjectEnvFileAndContent(ctx context.Context, projectDir string) (envPath string, envContent string) {
	p, c, _ := a.resolveDSMProjectEnvFileAndContentStrict(ctx, projectDir)
	return p, c
}

type dsmEnvBackup struct {
	primaryPath    string
	primaryExisted bool
	primaryPrev    []byte
	primaryWrote   bool
	mirrorPath     string
	mirrorExisted  bool
	mirrorPrev     []byte
	mirrorWrote    bool
	wrote          bool
}

// writeDSMProjectEnvWithBackup 在群晖原生项目创建或更新前写入 .env；若用户指定了项目目录外的自定义存储路径，同时在项目目录同步一份供 SYNO.Docker.Project build_stream 插值使用。
func (a *Adapter) writeDSMProjectEnvWithBackup(ctx context.Context, projectRealDir, customEnvPath string, envContent *string) (*dsmEnvBackup, error) {
	if envContent == nil {
		return &dsmEnvBackup{}, nil
	}
	cleanDir := strings.TrimRight(strings.TrimSpace(projectRealDir), "/")
	defaultEnv := cleanDir + "/.env"
	targetEnv := strings.TrimSpace(customEnvPath)
	if targetEnv == "" {
		targetEnv = defaultEnv
	} else if validated, err := transport.ValidateFullWriteFilePath(targetEnv); err == nil {
		targetEnv = validated
	} else {
		return nil, err
	}

	// 归一化群晖共享路径（如 /docker/app/.env）与真实卷路径（/volume1/docker/app/.env），防止同指一物理文件时二次覆写破坏备份
	samePhysicalEnv := targetEnv == defaultEnv
	if !samePhysicalEnv && cleanDir != "" && a.dock == nil && a.dsmCli != nil {
		shares, sErr := a.dsmCli.listSharedFolders(ctx)
		if sErr != nil {
			return nil, sErr
		}
		spT, rpT, okT := resolveDSMSharePathWithShares(shares, targetEnv)
		spD, rpD, okD := resolveDSMSharePathWithShares(shares, defaultEnv)
		if okT && okD && (spT == spD || (rpT != "" && rpT == rpD)) {
			samePhysicalEnv = true
			if rpD != "" {
				targetEnv = rpD
				defaultEnv = rpD
			}
		}
	}

	// 先完成全部预读备份，再执行任何磁盘写入，防止半途读取报错导致回滚误删原有 .env
	bk := &dsmEnvBackup{primaryPath: targetEnv}
	if prev, err := a.ReadHostFile(ctx, targetEnv); err == nil {
		bk.primaryExisted = true
		bk.primaryPrev = prev
	} else if !transport.IsNotExistError(err) {
		return nil, err
	}
	needMirror := !samePhysicalEnv && cleanDir != ""
	if needMirror {
		if mPrev, err := a.ReadHostFile(ctx, defaultEnv); err == nil {
			bk.mirrorExisted = true
			bk.mirrorPrev = mPrev
		} else if !transport.IsNotExistError(err) {
			return nil, err
		}
		bk.mirrorPath = defaultEnv
	}

	// 新建时若内容为空且此前不存在任何 .env 文件，无需平白生成空文件
	if !bk.primaryExisted && strings.TrimSpace(*envContent) == "" && samePhysicalEnv {
		return bk, nil
	}
	if err := a.WriteHostFile(ctx, targetEnv, []byte(*envContent), 0o600); err != nil {
		return nil, err
	}
	bk.primaryWrote = true
	bk.wrote = true

	if needMirror {
		mirrorData := []byte(dsmEnvRefHeaderPrefix + targetEnv + "\n" + *envContent)
		if err := a.WriteHostFile(ctx, defaultEnv, mirrorData, 0o600); err != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			a.rollbackDSMProjectEnv(rctx, bk)
			cancel()
			return nil, err
		}
		bk.mirrorWrote = true
	}
	return bk, nil
}

func (a *Adapter) rollbackDSMProjectEnv(ctx context.Context, bk *dsmEnvBackup) {
	if bk == nil || !bk.wrote {
		return
	}
	restoreOne := func(p string, wrote bool, existed bool, prev []byte) {
		if p == "" || !wrote {
			return
		}
		if existed {
			_ = a.WriteHostFile(ctx, p, prev, 0o600)
			return
		}
		if a.dock != nil {
			if cleanTr, ok := a.tr.(transport.CleanupTransport); ok {
				_ = cleanTr.RemoveHostPaths(ctx, []string{p})
			}
			return
		}
		if a.dsmCli != nil {
			if sp, _, ok := a.dsmCli.resolveDSMSharePath(ctx, p); ok && sp != "/" {
				_ = a.dsmCli.deleteDSMFile(ctx, sp)
			}
		}
	}
	restoreOne(bk.primaryPath, bk.primaryWrote, bk.primaryExisted, bk.primaryPrev)
	if bk.mirrorPath != "" {
		restoreOne(bk.mirrorPath, bk.mirrorWrote, bk.mirrorExisted, bk.mirrorPrev)
	}
}

func isRegistryAuthStreamErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, kw := range []string{
		"unauthorized",
		"authentication required",
		"pull access denied",
		"no basic auth credentials",
		"access forbidden",
		"401 unauthorized",
		"403 forbidden",
		": denied",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// prePullDSMProjectAuthenticatedImages 在群晖纯 DSM WebAPI 模式下，使用 DKStore 保存的按镜像精确匹配凭证预先拉取私有镜像到本地缓存，使随后 SYNO.Docker.Project build_stream 直接命中本地镜像。
func (a *Adapter) prePullDSMProjectAuthenticatedImages(
	ctx context.Context,
	yamlContent string,
	envBytes []byte,
	registryAuths map[string]string,
	onProgress func(platform.PullProgress),
) error {
	if a.dsmCli == nil || len(registryAuths) == 0 {
		return nil
	}
	svcImgs, err := docker.ValidateComposeYAML(yamlContent)
	if err != nil || len(svcImgs) == 0 {
		return nil
	}
	envMap := docker.ParseDotEnv(envBytes)
	seen := make(map[string]bool)
	for _, rawTpl := range svcImgs {
		resolved := strings.TrimSpace(docker.ExpandEnv(rawTpl, envMap))
		if resolved == "" || strings.Contains(resolved, "$") || seen[resolved] {
			continue
		}
		authB64 := strings.TrimSpace(registryAuths[resolved])
		if authB64 == "" {
			continue
		}
		authUser, authPass := decodeRegistryAuth(authB64)
		if authUser == "" {
			continue
		}
		seen[resolved] = true
		repo, tag := splitDSMRepoTag(resolved)
		regURL, _ := splitDSMRegistryAndRepo(repo)
		a.dsmCli.ensureRegistryRegistered(ctx, regURL)
		if err := a.dsmCli.PullImage(ctx, repo, tag, authUser, authPass, onProgress); err != nil {
			return &platform.UpdateError{
				Code:    "pull_failed",
				Message: fmt.Sprintf("%s:%s — %s", repo, tag, biErr(err)),
			}
		}
	}
	return nil
}
