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

// NormalizeCredentialScope 将用户输入的仓库域名、命名空间路径、完整镜像引用或 docker pull 命令
// 规范化为统一的凭证作用范围键（如 "ghcr.io/kukushouhou"、"ghcr.io/author/app"、"harbor.local:8443"）。
func NormalizeCredentialScope(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "docker ") {
		fields := strings.Fields(s)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "docker") && strings.EqualFold(fields[1], "pull") {
			s = fields[len(fields)-1]
		}
	}
	s = strings.TrimSpace(s)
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
			return version.NormalizeRegistry(s)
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
			isHostWithPort := (strings.Contains(hostPart, ".") || strings.EqualFold(hostPart, "localhost")) && allDigits
			if !isHostWithPort && !strings.Contains(hostPart, ".") && !strings.EqualFold(hostPart, "localhost") && hostPart != "" {
				return "docker.io/library/" + strings.ToLower(hostPart)
			}
		} else if !strings.Contains(s, ".") && !strings.EqualFold(s, "localhost") {
			return "docker.io/library/" + strings.ToLower(s)
		}
		return version.NormalizeRegistry(s)
	}

	first := strings.TrimSpace(s[:firstSlash])
	rest := strings.Trim(s[firstSlash+1:], "/")
	var regHost string
	if !strings.ContainsAny(first, ".:") && !strings.EqualFold(first, "localhost") {
		regHost = "docker.io"
		rest = strings.Trim(s, "/")
	} else {
		regHost = version.NormalizeRegistry(first)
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
	normReg := version.NormalizeRegistry(reg)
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

// CredentialForRef 返回指定镜像引用按最长前缀匹配的仓库凭证（未配置时返回 nil）。
func (c *Client) CredentialForRef(ctx context.Context, ref version.ParsedRef) *Creds {
	if c == nil {
		return nil
	}
	cr, err := c.getCredentialForRepo(ctx, ref.Registry, ref.Repository)
	if err != nil || cr == nil || cr.Username == "" {
		return nil
	}
	return cr
}

// DockerAuthHeaderForRef 生成供 Docker Engine POST /images/create 使用的按镜像精确匹配 X-Registry-Auth 头。
func (c *Client) DockerAuthHeaderForRef(ctx context.Context, ref version.ParsedRef) string {
	creds := c.CredentialForRef(ctx, ref)
	if creds == nil {
		return ""
	}
	return encodeDockerAuthHeader(ref.Registry, creds.Username, creds.Secret)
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
		pr, err := version.ParseImageRef(trimmed)
		if err != nil {
			continue
		}
		auth := c.DockerAuthHeaderForRef(ctx, pr)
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
		if pr, err := version.ParseImageRef(sampleImage); err == nil && pr.Registry == regHost {
			probeRepo = pr.Repository
			probeRef = pr.Tag
			if pr.Digest != "" {
				probeRef = pr.Digest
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
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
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
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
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
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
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

	resp, err := send("", cred)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp.StatusCode, nil
	}
	www := resp.Header.Get("WWW-Authenticate")
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(www)), "bearer ") {
		return resp.StatusCode, nil
	}
	if fallbackBearerScope != "" && !strings.Contains(strings.ToLower(www), "scope=") {
		www = www + fmt.Sprintf(`,scope="%s"`, fallbackBearerScope)
	}
	tok, tokErr := c.acquireBearerToken(ctx, www, cred)
	if tokErr != nil || tok == "" {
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
			tokPlain, errPlain := c.acquireBearerToken(ctx, resp.Header.Get("WWW-Authenticate"), cred)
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
			item := ImageAuthCheckItem{
				Image:      rawImg,
				Registry:   pr.Registry,
				Repository: pr.Repository,
			}
			if matched := c.CredentialForRef(pCtx, pr); matched != nil {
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
			targetURL := fmt.Sprintf("%s/v2/%s/manifests/%s", c.registryAPIBase(pr.Registry), pr.Repository, refOrDig)
			_, _, reqErr := c.doRegistryRequest(pCtx, pr.Registry, pr.Repository, http.MethodHead, targetURL, manifestProbeAccept)
			var re *RegistryError
			if errors.As(reqErr, &re) && re.Kind == ErrAuthRequired {
				item.AuthRequired = true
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
