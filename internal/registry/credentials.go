package registry

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/version"
)

const manifestProbeAccept = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

// ImageAuthCheckItem 描述单个镜像在提交安装/更新前的仓库认证探针结果。
type ImageAuthCheckItem struct {
	Image        string `json:"image"`
	Registry     string `json:"registry"`
	Repository   string `json:"repository"`
	AuthRequired bool   `json:"authRequired"`
	HasSavedCred bool   `json:"hasSavedCred,omitempty"`
	MatchedScope string `json:"matchedScope,omitempty"`
}

// NormalizeCredentialRegistryHost 规范化仓库凭证所属的真实仓库域名：
// 仅将 Docker Hub 官方域名别名归一为 "docker.io"，严禁把第三方公共/付费加速站（如 docker.1ms.run、docker.m.daocloud.io、ghcr.m.daocloud.io）
// 映射为官方域名，确保官方私有令牌与加速站会员凭证严格按实际请求域名隔离存储、互不覆盖、绝不串发。
func NormalizeCredentialRegistryHost(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(s)
	switch s {
	case "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com", "docker.io":
		return "docker.io"
	default:
		return s
	}
}

// SplitActualRegistryAndRepo 从原始镜像引用中拆分「实际请求仓库域名」与「仓库路径」（不做第三方加速源到上游的域名归并）。
func SplitActualRegistryAndRepo(rawImageRef string) (regHost, repoPath string) {
	s := strings.TrimSpace(rawImageRef)
	if s == "" {
		return "", ""
	}
	if at := strings.IndexByte(s, '@'); at >= 0 {
		s = strings.TrimSpace(s[:at])
	}
	lastSlash := strings.LastIndexByte(s, '/')
	lastColon := strings.LastIndexByte(s, ':')
	if lastColon > lastSlash {
		s = strings.TrimSpace(s[:lastColon])
	}
	if s == "" {
		return "", ""
	}
	first, rest, hasSlash := strings.Cut(s, "/")
	if !hasSlash {
		return "docker.io", "library/" + strings.ToLower(s)
	}
	if strings.ContainsAny(first, ".:") || strings.EqualFold(first, "localhost") {
		host := NormalizeCredentialRegistryHost(first)
		rest = strings.ToLower(strings.Trim(rest, "/"))
		if host == "docker.io" && !strings.Contains(rest, "/") {
			rest = "library/" + rest
		}
		return host, rest
	}
	return "docker.io", strings.ToLower(strings.Trim(s, "/"))
}

// NormalizeCredentialScope 将用户输入的仓库域名、命名空间路径、完整镜像引用或 docker pull 命令
// 规范化为统一的凭证作用范围键（如 "ghcr.io/kukushouhou"、"docker.1ms.run"、"harbor.local:8443"）。
func NormalizeCredentialScope(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	hadHTTPPrefix := false
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "docker ") {
		fields := strings.Fields(s)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "docker") && strings.EqualFold(fields[1], "pull") {
			s = fields[len(fields)-1]
		}
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToLower(s), "https://") || strings.HasPrefix(strings.ToLower(s), "http://") {
		hadHTTPPrefix = true
	}
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "HTTPS://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "HTTP://")
	if at := strings.IndexByte(s, '@'); at >= 0 {
		s = s[:at]
	}
	for strings.HasSuffix(s, "/*") || strings.HasSuffix(s, "/") {
		s = strings.TrimSuffix(s, "*")
		s = strings.TrimSuffix(s, "/")
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	firstSlash := strings.IndexByte(s, '/')
	if firstSlash < 0 {
		if strings.HasPrefix(s, "[") {
			return NormalizeCredentialRegistryHost(s)
		}
		if colon := strings.IndexByte(s, ':'); colon > 0 {
			hostPart := strings.TrimSpace(s[:colon])
			restPart := strings.TrimSpace(s[colon+1:])
			allDigits := len(restPart) > 0
			for i := 0; i < len(restPart); i++ {
				if restPart[i] < '0' || restPart[i] > '9' {
					allDigits = false
					break
				}
			}
			isHostWithPort := (hadHTTPPrefix || strings.Contains(hostPart, ".") || strings.EqualFold(hostPart, "localhost")) && allDigits
			if !isHostWithPort && !strings.Contains(hostPart, ".") && !strings.EqualFold(hostPart, "localhost") && hostPart != "" {
				return "docker.io/library/" + strings.ToLower(hostPart)
			}
		} else if !strings.Contains(s, ".") && !strings.EqualFold(s, "localhost") {
			return "docker.io/library/" + strings.ToLower(s)
		}
		return NormalizeCredentialRegistryHost(s)
	}

	first := strings.TrimSpace(s[:firstSlash])
	rest := strings.Trim(s[firstSlash+1:], "/")
	var regHost string
	if !strings.ContainsAny(first, ".:") && !strings.EqualFold(first, "localhost") {
		regHost = "docker.io"
		rest = strings.Trim(s, "/")
	} else {
		regHost = NormalizeCredentialRegistryHost(first)
	}
	if regHost == "" {
		return ""
	}
	if rest == "" {
		return regHost
	}

	// 剥离最末段可能携带的 :tag（不影响域名段的 :port）
	lastSlash := strings.LastIndexByte(rest, '/')
	colon := strings.LastIndexByte(rest, ':')
	if colon > lastSlash {
		rest = rest[:colon]
	}
	var cleanSegs []string
	for _, seg := range strings.Split(rest, "/") {
		seg = strings.ToLower(strings.TrimSpace(seg))
		if seg == "" || seg == "*" {
			continue
		}
		cleanSegs = append(cleanSegs, seg)
	}
	// 兼容用户从 ~/.docker/config.json 或浏览器复制的 https://index.docker.io/v1/、https://mirror.example.com/v2/ 端点地址
	if len(cleanSegs) == 1 && (cleanSegs[0] == "v1" || cleanSegs[0] == "v2") && (hadHTTPPrefix || regHost == "docker.io") {
		return regHost
	}
	if len(cleanSegs) == 0 {
		return regHost
	}
	return regHost + "/" + strings.Join(cleanSegs, "/")
}

// SplitCredentialScope 拆分规范化后的凭证作用范围为 (仓库域名, 仓库路径前缀)。
func SplitCredentialScope(scope string) (regHost, repoPrefix string) {
	norm := NormalizeCredentialScope(scope)
	if norm == "" {
		return "", ""
	}
	first, rest, ok := strings.Cut(norm, "/")
	if !ok {
		return first, ""
	}
	return first, rest
}

// IsMultiTenantPublicRegistry 判断域名是否为多租户公共镜像托管平台（此类平台不存在全站通用凭证，新增凭证需带命名空间或仓库前缀）。
func IsMultiTenantPublicRegistry(regHost string) bool {
	h := strings.ToLower(strings.TrimSpace(regHost))
	switch h {
	case "ghcr.io", "lscr.io", "quay.io", "gcr.io", "registry.gitlab.com":
		return true
	}
	return strings.HasSuffix(h, ".aliyuncs.com") ||
		strings.HasSuffix(h, ".tencentyun.com") ||
		strings.HasSuffix(h, ".tencentcloudcr.com")
}

func credentialSecretID(normScope string) string {
	if !strings.Contains(normScope, "/") {
		return "regsec_" + normScope
	}
	sum := sha256.Sum256([]byte(normScope))
	return "regsec_" + hex.EncodeToString(sum[:16])
}

func (c *Client) clearRegistryUpstream404Cache(ctx context.Context, regHost string) {
	if c == nil || c.st == nil || c.st.DB == nil || regHost == "" {
		return
	}
	_, _ = c.st.DB.ExecContext(ctx, `DELETE FROM registry_cache WHERE k LIKE ?`, "up404:"+regHost+"/%")
}

// getCredentialForRepo 按最长前缀匹配查找适用于指定 (reg, repo) 的已存仓库凭证。
// 例如同时存在 "ghcr.io/kukushouhou" 与 "ghcr.io/kukushouhou/special" 时，拉取 special 优先命中后者。
func (c *Client) getCredentialForRepo(ctx context.Context, reg, repo string) (*Creds, error) {
	if c == nil || c.st == nil || c.box == nil {
		return nil, nil
	}
	normReg := NormalizeCredentialRegistryHost(reg)
	rawReg := strings.ToLower(strings.TrimSpace(reg))
	cleanRepo := strings.ToLower(strings.Trim(strings.TrimSpace(repo), "/"))

	target := normReg
	if cleanRepo != "" {
		target = normReg + "/" + cleanRepo
	}

	rows, err := c.st.DB.QueryContext(ctx, `
		SELECT registry, username, secret_ref
		FROM registry_credential
		WHERE registry = ? OR registry LIKE ? OR registry = ? OR registry LIKE ?`,
		normReg, normReg+"/%", rawReg, rawReg+"/%",
	)
	if err != nil {
		return nil, err
	}
	type candRow struct {
		scope  string
		rawReg string
		user   string
		secRef string
	}
	var best *candRow
	for rows.Next() {
		var rReg, rUser, rSec string
		if err := rows.Scan(&rReg, &rUser, &rSec); err != nil {
			continue
		}
		normScope := NormalizeCredentialScope(rReg)
		if normScope == "" {
			continue
		}
		// 兼容 docker.io 官方镜像（如 docker.io/library/nginx 匹配 docker.io/library 或历史裸 docker.io）
		matched := target == normScope || strings.HasPrefix(target, normScope+"/")
		if !matched && normReg == "docker.io" && strings.HasPrefix(cleanRepo, "library/") {
			shortTarget := "docker.io/" + strings.TrimPrefix(cleanRepo, "library/")
			matched = shortTarget == normScope || strings.HasPrefix(shortTarget, normScope+"/")
		}
		if !matched {
			continue
		}
		if best == nil || len(normScope) > len(best.scope) {
			best = &candRow{scope: normScope, rawReg: rReg, user: rUser, secRef: rSec}
		}
	}
	_ = rows.Close()
	if best == nil {
		return nil, sqlErrNoRows
	}

	var nonce, cipher []byte
	if err := c.st.DB.QueryRowContext(ctx, `SELECT nonce, cipher FROM secret WHERE id=?`, best.secRef).Scan(&nonce, &cipher); err != nil {
		return nil, err
	}
	plain, err := c.box.Open(nonce, cipher)
	if err != nil {
		return nil, err
	}
	return &Creds{
		Registry: best.scope,
		Username: best.user,
		Secret:   string(plain),
	}, nil
}

var sqlErrNoRows = errors.New("no matching registry credential")

// ociEndpointForRef 返回针对该镜像引用发起 OCI Distribution v2 请求时应使用的 (registryHost, repoPath)：
// 当 ref.Raw 带有显式第三方/付费加速镜像域名且用户为该独立域名配置了凭证时，直接走该镜像站域名而非归一化后的官方域名。
func (c *Client) ociEndpointForRef(ctx context.Context, ref version.ParsedRef) (string, string) {
	if c != nil && strings.TrimSpace(ref.Raw) != "" {
		if actualHost, actualRepo := SplitActualRegistryAndRepo(ref.Raw); actualHost != "" && actualRepo != "" && actualHost != ref.Registry {
			if cr, err := c.getCredentialForRepo(ctx, actualHost, actualRepo); err == nil && cr != nil && cr.Username != "" {
				return actualHost, actualRepo
			}
		}
	}
	return ref.Registry, ref.Repository
}

// CredentialForRef 返回指定镜像引用按最长前缀匹配的仓库凭证（未配置时返回 nil）。
// 若 ref.Raw 带有显式第三方/付费加速域名（如 docker.1ms.run/...），严格按实际请求域名匹配，不误用 docker.io 官方凭证。
func (c *Client) CredentialForRef(ctx context.Context, ref version.ParsedRef) *Creds {
	if c == nil {
		return nil
	}
	regHost := ref.Registry
	repoPath := ref.Repository
	if strings.TrimSpace(ref.Raw) != "" {
		if actualHost, actualRepo := SplitActualRegistryAndRepo(ref.Raw); actualHost != "" {
			regHost = actualHost
			repoPath = actualRepo
		}
	}
	cr, err := c.getCredentialForRepo(ctx, regHost, repoPath)
	if err != nil || cr == nil || cr.Username == "" {
		return nil
	}
	return cr
}

// DockerAuthHeaderForRef 生成供 Docker Engine POST /images/create 使用的按镜像精确匹配 X-Registry-Auth 头。
func (c *Client) DockerAuthHeaderForRef(ctx context.Context, ref version.ParsedRef) string {
	if strings.TrimSpace(ref.Raw) != "" {
		return c.DockerAuthHeaderForImageRef(ctx, ref.Raw)
	}
	creds := c.CredentialForRef(ctx, ref)
	if creds == nil {
		return ""
	}
	return encodeDockerAuthHeader(ref.Registry, creds.Username, creds.Secret)
}

// DockerAuthHeaderForImageRef 按原始镜像引用的真实请求域名（支持付费加速站与自建镜像站）查找凭证并生成 X-Registry-Auth 头。
func (c *Client) DockerAuthHeaderForImageRef(ctx context.Context, rawImageRef string) string {
	if c == nil {
		return ""
	}
	actualHost, actualRepo := SplitActualRegistryAndRepo(rawImageRef)
	if actualHost == "" {
		return ""
	}
	creds, err := c.getCredentialForRepo(ctx, actualHost, actualRepo)
	if err != nil || creds == nil || creds.Username == "" {
		return ""
	}
	return encodeDockerAuthHeader(actualHost, creds.Username, creds.Secret)
}

// DockerAuthHeadersForImages 批量为一组已展开具体镜像引用生成匹配的 X-Registry-Auth 映射表。
func (c *Client) DockerAuthHeadersForImages(ctx context.Context, imageRefs []string) map[string]string {
	if c == nil || len(imageRefs) == 0 {
		return nil
	}
	var out map[string]string
	for _, raw := range imageRefs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.Contains(trimmed, "$") {
			continue
		}
		auth := c.DockerAuthHeaderForImageRef(ctx, trimmed)
		if auth == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[trimmed] = auth
	}
	return out
}

func encodeDockerAuthHeader(serverAddr, username, password string) string {
	b, _ := json.Marshal(map[string]string{
		"username":      username,
		"password":      password,
		"serveraddress": serverAddr,
	})
	return base64.URLEncoding.EncodeToString(b)
}

// ResolveExistingSecret 在编辑已有凭证但前端未重填密码框时，读取原凭证密文还原。
func (c *Client) ResolveExistingSecret(ctx context.Context, origScope string) (string, error) {
	if c == nil || c.st == nil || c.box == nil {
		return "", errors.New("credential store unavailable")
	}
	norm := NormalizeCredentialScope(origScope)
	raw := strings.ToLower(strings.TrimSpace(origScope))
	var secRef string
	err := c.st.DB.QueryRowContext(ctx, `SELECT secret_ref FROM registry_credential WHERE registry=?`, norm).Scan(&secRef)
	if err != nil && raw != "" && raw != norm {
		err = c.st.DB.QueryRowContext(ctx, `SELECT secret_ref FROM registry_credential WHERE registry=?`, raw).Scan(&secRef)
	}
	if err != nil {
		return "", err
	}
	var nonce, cipher []byte
	if err := c.st.DB.QueryRowContext(ctx, `SELECT nonce, cipher FROM secret WHERE id=?`, secRef).Scan(&nonce, &cipher); err != nil {
		return "", err
	}
	plain, err := c.box.Open(nonce, cipher)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// TestCredential 在保存前实测仓库账号与访问令牌是否有效。
func (c *Client) TestCredential(ctx context.Context, in Creds, sampleImage string) error {
	scope := NormalizeCredentialScope(in.Registry)
	user := strings.TrimSpace(in.Username)
	sec := strings.TrimSpace(in.Secret)
	if sec == "" && strings.TrimSpace(in.OriginalRegistry) != "" {
		if oldSec, err := c.ResolveExistingSecret(ctx, in.OriginalRegistry); err == nil {
			sec = oldSec
		}
	}
	if scope == "" || user == "" || sec == "" {
		return i18n.NewEngineError(i18n.MsgRegistryCredIncomplete)
	}
	regHost, repoPrefix := SplitCredentialScope(scope)
	if IsMultiTenantPublicRegistry(regHost) && repoPrefix == "" {
		return fmt.Errorf("%s requires a namespace or repository path (e.g. %s/%s)", regHost, regHost, user)
	}

	tCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	cand := &Creds{Registry: scope, Username: user, Secret: sec}

	// 若带有具体镜像（如从“立即安装”触发）或范围已精确到 owner/repo，直接对该仓库发起真实鉴权探针
	var probeRepo, probeRef string
	if strings.TrimSpace(sampleImage) != "" {
		actualHost, actualRepo := SplitActualRegistryAndRepo(sampleImage)
		if pr, err := version.ParseImageRef(sampleImage); err == nil && actualHost == regHost && actualRepo != "" {
			probeRepo = actualRepo
			if hasExplicitTagOrDigest(sampleImage) {
				probeRef = pr.Tag
				if pr.Digest != "" {
					probeRef = pr.Digest
				}
			}
		}
	}
	if probeRepo == "" && strings.Contains(repoPrefix, "/") {
		probeRepo = repoPrefix
	}

	base := c.registryAPIBase(regHost)
	if probeRepo != "" && probeRef != "" {
		targetURL := fmt.Sprintf("%s/v2/%s/manifests/%s", base, probeRepo, probeRef)
		status, err := c.probeWithExplicitCred(tCtx, regHost, targetURL, http.MethodHead, manifestProbeAccept, cand, "")
		if err != nil {
			return err
		}
		if status == http.StatusNotFound {
			// 无该具体标签时回退探测 /tags/list?n=1，避免无 :latest 的私有仓库将 404 误判为认证失败
			tagsURL := fmt.Sprintf("%s/v2/%s/tags/list?n=1", base, probeRepo)
			tStatus, tErr := c.probeWithExplicitCred(tCtx, regHost, tagsURL, http.MethodGet, "application/json", cand, "")
			if tErr != nil {
				return tErr
			}
			if tStatus >= 200 && tStatus < 300 {
				return nil
			}
			return classifyHTTPStatus(regHost, tStatus)
		}
		if status < 200 || status >= 300 {
			return classifyHTTPStatus(regHost, status)
		}
		return nil
	}
	if probeRepo != "" {
		targetURL := fmt.Sprintf("%s/v2/%s/tags/list?n=1", base, probeRepo)
		status, err := c.probeWithExplicitCred(tCtx, regHost, targetURL, http.MethodGet, "application/json", cand, "")
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return classifyHTTPStatus(regHost, status)
		}
		return nil
	}

	// 命名空间级或整站级：向 /v2/ 发起实测握手与 Bearer Token 换取验证
	fallbackScope := ""
	if repoPrefix != "" {
		fallbackScope = fmt.Sprintf("repository:%s/__dkstore_probe__:pull", repoPrefix)
	}
	status, err := c.probeWithExplicitCred(tCtx, regHost, base+"/v2/", http.MethodGet, "application/json", cand, fallbackScope)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return classifyHTTPStatus(regHost, status)
	}
	return nil
}

func (c *Client) probeWithExplicitCred(
	ctx context.Context,
	regHost, targetURL, method, accept string,
	cred *Creds,
	fallbackBearerScope string,
) (int, error) {
	send := func(bearer string, basic *Creds) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
		if err != nil {
			return nil, &RegistryError{Kind: ErrNetwork, Message: i18n.EngineDetail(i18n.MsgRegistryNetwork, regHost, err.Error())}
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		} else if basic != nil && basic.Username != "" {
			req.SetBasicAuth(basic.Username, basic.Secret)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, &RegistryError{Kind: ErrNetwork, Message: i18n.EngineDetail(i18n.MsgRegistryNetwork, regHost, err.Error())}
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		return resp, nil
	}

	// 第一包绝不盲发 Basic Auth，待服务端返回 401 挑战后再按 Bearer / Basic 认证协议应答
	resp, err := send("", nil)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		// 若匿名访问公开镜像/接口直接返回 200，复核 /v2/ 校验密码；仅明确返回 401/403 时判失败，避免非标准代理 /v2/ 返回 404 误拦。
		if resp.StatusCode == http.StatusOK && cred != nil && cred.Username != "" {
			if strings.HasSuffix(targetURL, "/v2/") {
				if rBasic, bErr := send("", cred); bErr == nil && (rBasic.StatusCode == http.StatusUnauthorized || rBasic.StatusCode == http.StatusForbidden) {
					return rBasic.StatusCode, nil
				}
			} else if idx := strings.Index(targetURL, "/v2/"); idx > 0 {
				v2URL := targetURL[:idx+4]
				v2Code, v2Err := c.probeWithExplicitCred(ctx, regHost, v2URL, http.MethodGet, "application/json", cred, fallbackBearerScope)
				var re *RegistryError
				if v2Code == http.StatusUnauthorized || v2Code == http.StatusForbidden || (errors.As(v2Err, &re) && re.Kind == ErrAuthRequired) {
					return v2Code, v2Err
				}
			}
		}
		return resp.StatusCode, nil
	}
	www := strings.TrimSpace(resp.Header.Get("WWW-Authenticate"))
	lowerWWW := strings.ToLower(www)
	if lowerWWW == "basic" || strings.HasPrefix(lowerWWW, "basic ") || www == "" {
		respBasic, bErr := send("", cred)
		if bErr != nil {
			return 0, bErr
		}
		return respBasic.StatusCode, nil
	}
	if !strings.HasPrefix(strings.ToLower(www), "bearer ") {
		return resp.StatusCode, nil
	}
	if fallbackBearerScope != "" {
		www = ensureOrReplacePlaceholderBearerScope(www, fallbackBearerScope)
	}
	tok, _, tokErr := c.acquireBearerTokenForTarget(ctx, targetURL, www, cred)
	if tokErr != nil || tok == "" {
		var re *RegistryError
		if errors.As(tokErr, &re) && re.Kind != ErrAuthRequired {
			return 0, re
		}
		return http.StatusUnauthorized, classifyHTTPStatus(regHost, http.StatusUnauthorized)
	}
	// 若仅为命名空间探针（无具体 repo），成功通过 Basic Auth 换取 Bearer Token 即证明账号与令牌本身有效
	if strings.HasSuffix(targetURL, "/v2/") && fallbackBearerScope != "" {
		resp2, err2 := send(tok, nil)
		if err2 != nil {
			return 0, err2
		}
		if resp2.StatusCode == http.StatusUnauthorized || resp2.StatusCode == http.StatusForbidden {
			// 部分 Registry（如 GHCR）对带特定 repo scope 的 Token 访问 /v2/ 仍返回 200；若返回 401 则再不带 scope 复核一次 /v2/
			tokPlain, _, errPlain := c.acquireBearerTokenForTarget(ctx, targetURL, resp.Header.Get("WWW-Authenticate"), cred)
			if errPlain == nil && tokPlain != "" {
				if r3, e3 := send(tokPlain, nil); e3 == nil {
					return r3.StatusCode, nil
				}
			}
		}
		return resp2.StatusCode, nil
	}
	resp2, err2 := send(tok, nil)
	if err2 != nil {
		return 0, err2
	}
	return resp2.StatusCode, nil
}

// ensureOrReplacePlaceholderBearerScope 在 WWW-Authenticate 缺失 scope 或仅带占位 scope（如 scope="" / scope="repository::pull" / scope="repository:user/image:pull"）时替换为目标命名空间 scope。
func ensureOrReplacePlaceholderBearerScope(www, fallbackScope string) string {
	if fallbackScope == "" {
		return www
	}
	lower := strings.ToLower(www)
	idx := strings.Index(lower, "scope=")
	if idx < 0 {
		return www + fmt.Sprintf(`,scope="%s"`, fallbackScope)
	}
	valStart := idx + len("scope=")
	if valStart >= len(www) {
		return www[:idx] + fmt.Sprintf(`scope="%s"`, fallbackScope)
	}
	var valEnd int
	var curVal string
	if www[valStart] == '"' {
		relEnd := strings.IndexByte(www[valStart+1:], '"')
		if relEnd < 0 {
			return www
		}
		curVal = www[valStart+1 : valStart+1+relEnd]
		valEnd = valStart + 1 + relEnd + 1
	} else {
		relEnd := strings.IndexByte(www[valStart:], ',')
		if relEnd < 0 {
			curVal = strings.TrimSpace(www[valStart:])
			valEnd = len(www)
		} else {
			curVal = strings.TrimSpace(www[valStart : valStart+relEnd])
			valEnd = valStart + relEnd
		}
	}
	lowVal := strings.ToLower(strings.TrimSpace(curVal))
	isPlaceholder := lowVal == "" ||
		lowVal == "repository::pull" ||
		lowVal == "repository:user/image:pull" ||
		strings.Contains(lowVal, "repository:user/image:")
	if !isPlaceholder {
		return www
	}
	return www[:idx] + fmt.Sprintf(`scope="%s"`, fallbackScope) + www[valEnd:]
}

// CheckImagesAuth 并发探测一组即将安装/更新的镜像是否存在因未配凭证或凭证无权限导致的 401/403 拦截。
// 注意：此处不做 GitHub 页面 404 下架改写（私有 GitHub 仓库匿名访问同样返回 404），确保私有镜像准确触发凭证引导。
func (c *Client) CheckImagesAuth(ctx context.Context, images []string, skipIfCached func(imageRef string) bool) []ImageAuthCheckItem {
	var unique []string
	seen := make(map[string]bool, len(images))
	for _, raw := range images {
		s := strings.TrimSpace(raw)
		if s == "" || strings.Contains(s, "$") || seen[s] {
			continue
		}
		if skipIfCached != nil && skipIfCached(s) {
			continue
		}
		seen[s] = true
		unique = append(unique, s)
	}
	if len(unique) == 0 {
		return []ImageAuthCheckItem{}
	}

	pCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	results := make([]ImageAuthCheckItem, len(unique))
	var wg sync.WaitGroup
	for i, img := range unique {
		wg.Add(1)
		go func(idx int, rawImg string) {
			defer wg.Done()
			pr, err := version.ParseImageRef(rawImg)
			if err != nil {
				results[idx] = ImageAuthCheckItem{Image: rawImg}
				return
			}
			actualHost, actualRepo := SplitActualRegistryAndRepo(rawImg)
			if actualHost == "" {
				actualHost = pr.Registry
				actualRepo = pr.Repository
			}
			item := ImageAuthCheckItem{
				Image:      rawImg,
				Registry:   actualHost,
				Repository: actualRepo,
			}
			if matched, mErr := c.getCredentialForRepo(pCtx, actualHost, actualRepo); mErr == nil && matched != nil && matched.Username != "" {
				item.HasSavedCred = true
				item.MatchedScope = matched.Registry
			}
			refOrDig := pr.Tag
			if pr.Digest != "" {
				refOrDig = pr.Digest
			}
			if refOrDig == "" {
				refOrDig = "latest"
			}
			targetURL := fmt.Sprintf("%s/v2/%s/manifests/%s", c.registryAPIBase(actualHost), actualRepo, refOrDig)
			_, _, reqErr := c.doRegistryRequest(pCtx, actualHost, actualRepo, http.MethodHead, targetURL, manifestProbeAccept)
			var re *RegistryError
			if errors.As(reqErr, &re) && re.Kind == ErrAuthRequired {
				// Docker Hub library/* 全为公开官方镜像，匿名返回 401 属于拼写错误/镜像不存在而非需要登录凭据
				if !(actualHost == "docker.io" && strings.HasPrefix(actualRepo, "library/") && !item.HasSavedCred) {
					item.AuthRequired = true
				}
			}
			results[idx] = item
		}(i, img)
	}
	wg.Wait()

	out := make([]ImageAuthCheckItem, 0, len(results))
	for _, it := range results {
		if it.Image != "" {
			out = append(out, it)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].AuthRequired != out[j].AuthRequired {
			return out[i].AuthRequired
		}
		return false
	})
	return out
}
