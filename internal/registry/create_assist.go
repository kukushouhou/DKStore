package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/version"
)

// PublicRepoSearchItem 表示在线公开仓库搜索返回的单个镜像仓库项（零本地混合、零中文假词典）。
type PublicRepoSearchItem struct {
	Repo        string `json:"repo"`
	Description string `json:"description,omitempty"`
	Stars       int    `json:"stars,omitempty"`
	Official    bool   `json:"official,omitempty"`
}

// DefaultTagResolution 描述未显式填写 :tag 时的异步版本探测结果。
type DefaultTagResolution struct {
	Image            string   `json:"image"`
	SelectedTag      string   `json:"selectedTag"`
	LatestExists     bool     `json:"latestExists"`
	Reason           string   `json:"reason"` // explicit | latest_exists | matched_stable | unreachable_fallback
	HighestStableTag string   `json:"highestStableTag,omitempty"`
	Tags             []string `json:"tags,omitempty"`
}

// ImageConfigDefaults 描述从远端/加速源 OCI Image Config 预读到的默认端口、数据目录与环境变量。
type ImageConfigDefaults struct {
	ExposedPorts []platform.PortBinding `json:"exposedPorts"`
	Volumes      []string               `json:"volumes"`
	Env          []platform.EnvVar      `json:"env"`
}

// SearchPublicRepositories 查询在线公开镜像仓库（Docker Hub / Quay），超时或被拦截时静默返回空切片，不报错阻断输入。
func (c *Client) SearchPublicRepositories(ctx context.Context, rawQuery string, hostHC *http.Client) []PublicRepoSearchItem {
	q := strings.TrimSpace(rawQuery)
	if q == "" || strings.ContainsAny(q, " \t\r\n") {
		return []PublicRepoSearchItem{}
	}
	// 若查询带非 Docker Hub / Quay 的第三方或私有仓库域名（如 ghcr.io/、lscr.io/、nas:5000/），直接返回空列表，不泄露给公网 Docker Hub
	isQuay := strings.HasPrefix(strings.ToLower(q), "quay.io/")
	if isQuay {
		q = strings.TrimPrefix(q[len("quay.io/"):], "/")
	} else {
		if slash := strings.IndexByte(q, '/'); slash > 0 {
			first := q[:slash]
			if strings.ContainsAny(first, ".:") || strings.EqualFold(first, "localhost") {
				if version.NormalizeRegistry(first) != "docker.io" {
					return []PublicRepoSearchItem{}
				}
				q = q[slash+1:]
			}
		}
		q = strings.TrimPrefix(q, "library/")
	}
	if idx := strings.LastIndex(q, ":"); idx > strings.LastIndex(q, "/") {
		q = q[:idx]
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return []PublicRepoSearchItem{}
	}

	sCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()

	doSearch := func(hc *http.Client) ([]PublicRepoSearchItem, bool) {
		if hc == nil {
			return nil, false
		}
		if isQuay {
			base := "https://quay.io"
			if c != nil && c.BaseURLOverride != nil && c.BaseURLOverride["quay.io"] != "" {
				base = strings.TrimRight(c.BaseURLOverride["quay.io"], "/")
			}
			u := base + "/api/v1/find/repositories?query=" + url.QueryEscape(q)
			req, err := http.NewRequestWithContext(sCtx, http.MethodGet, u, nil)
			if err != nil {
				return nil, false
			}
			resp, err := hc.Do(req)
			if err != nil {
				return nil, false
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return nil, false
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
			var parsed struct {
				Results []struct {
					Namespace struct {
						Name string `json:"name"`
					} `json:"namespace"`
					Name        string `json:"name"`
					Description string `json:"description"`
				} `json:"results"`
			}
			if json.Unmarshal(body, &parsed) != nil {
				return nil, false
			}
			var out []PublicRepoSearchItem
			for _, it := range parsed.Results {
				ns := strings.TrimSpace(it.Namespace.Name)
				nm := strings.TrimSpace(it.Name)
				if ns == "" || nm == "" {
					continue
				}
				out = append(out, PublicRepoSearchItem{
					Repo:        "quay.io/" + ns + "/" + nm,
					Description: truncateDesc(it.Description),
				})
				if len(out) >= 10 {
					break
				}
			}
			return out, true
		}

		hubBase := "https://hub.docker.com"
		if c != nil {
			hubBase = strings.TrimRight(c.hubAPIBase(), "/")
		}
		u := hubBase + "/v2/search/repositories/?page_size=10&query=" + url.QueryEscape(q)
		req, err := http.NewRequestWithContext(sCtx, http.MethodGet, u, nil)
		if err != nil {
			return nil, false
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, false
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 160<<10))
		var parsed struct {
			Results []struct {
				RepoName         string `json:"repo_name"`
				ShortDescription string `json:"short_description"`
				StarCount        int    `json:"star_count"`
				IsOfficial       bool   `json:"is_official"`
			} `json:"results"`
		}
		if json.Unmarshal(body, &parsed) != nil {
			return nil, false
		}
		out := make([]PublicRepoSearchItem, 0, len(parsed.Results))
		for _, it := range parsed.Results {
			rn := strings.TrimSpace(it.RepoName)
			if rn == "" {
				continue
			}
			out = append(out, PublicRepoSearchItem{
				Repo:        rn,
				Description: truncateDesc(it.ShortDescription),
				Stars:       it.StarCount,
				Official:    it.IsOfficial,
			})
			if len(out) >= 10 {
				break
			}
		}
		return out, true
	}

	if hostHC != nil {
		if items, ok := doSearch(hostHC); ok {
			return items
		}
	}
	if c != nil && c.httpClient != nil {
		if items, ok := doSearch(c.httpClient); ok {
			return items
		}
	}
	return []PublicRepoSearchItem{}
}

func truncateDesc(s string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(clean)
	if len(runes) > 140 {
		return string(runes[:137]) + "..."
	}
	return clean
}

func hasExplicitTagOrDigest(raw string) bool {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "@") {
		return true
	}
	lastSlash := strings.LastIndex(s, "/")
	colon := strings.LastIndex(s, ":")
	return colon > lastSlash
}

func normalizeMirrorEndpoint(rawURL string) (host, baseURL string) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}
	h := strings.ToLower(u.Host)
	return h, scheme + "://" + h
}

func (c *Client) probeTagViaMirrors(ctx context.Context, mirrorURLs []string, repo, tag string) (exists bool, notFound bool, reached bool) {
	for _, mu := range mirrorURLs {
		mh, base := normalizeMirrorEndpoint(mu)
		if mh == "" {
			continue
		}
		if c.BaseURLOverride != nil && c.BaseURLOverride[mh] != "" {
			base = strings.TrimRight(c.BaseURLOverride[mh], "/")
		}
		u := fmt.Sprintf("%s/v2/%s/manifests/%s", base, repo, url.PathEscape(tag))
		_, _, err := c.doRegistryRequest(ctx, mh, repo, http.MethodHead, u, acceptManifestHeaders)
		if err == nil {
			return true, false, true
		}
		var re *RegistryError
		if errors.As(err, &re) && re.Kind == ErrNotFound {
			// 再发一次 GET 排除部分镜像源不支持 HEAD
			_, _, errGet := c.doRegistryRequest(ctx, mh, repo, http.MethodGet, u, acceptManifestHeaders)
			if errGet == nil {
				return true, false, true
			}
			var re2 *RegistryError
			if errors.As(errGet, &re2) && re2.Kind == ErrNotFound {
				return false, true, true
			}
		}
	}
	return false, false, false
}

func (c *Client) listTagsViaMirrors(ctx context.Context, mirrorURLs []string, repo string) []TagDigestEntry {
	for _, mu := range mirrorURLs {
		mh, base := normalizeMirrorEndpoint(mu)
		if mh == "" {
			continue
		}
		if c.BaseURLOverride != nil && c.BaseURLOverride[mh] != "" {
			base = strings.TrimRight(c.BaseURLOverride[mh], "/")
		}
		entries, err := c.fetchOCITagsListWithBase(ctx, mh, base, repo, 3)
		if err == nil && len(entries) > 0 {
			return entries
		}
	}
	return nil
}

// ResolveDefaultTag 在用户未显式指定 :tag 时异步探测是否存在 :latest；
// 若存在则选 latest，若 404 不存在则自动从远端标签中选择最高稳定正式版（过滤预发布测试版）。
func (c *Client) ResolveDefaultTag(ctx context.Context, rawImage, hostPlatform string, mirrorURLs []string) (*DefaultTagResolution, error) {
	trimmed := strings.TrimSpace(rawImage)
	ref, err := version.ParseImageRef(trimmed)
	if err != nil {
		return nil, err
	}

	explicit := hasExplicitTagOrDigest(trimmed)
	rCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	effectiveMirrors := mirrorURLs
	if rawHost, _ := extractExplicitMirrorHostRepo(trimmed); rawHost != "" &&
		rawHost != ref.Registry && rawHost != "index.docker.io" && rawHost != "registry-1.docker.io" {
		effectiveMirrors = append([]string{"https://" + rawHost}, mirrorURLs...)
	}

	collectCandidateTags := func(anchorTag string) ([]string, string) {
		probeRef := ref
		if anchorTag != "" {
			probeRef.Tag = anchorTag
		}
		// 给官方源分配短子超时，避免丢包超时耗尽 8s 共享上下文导致加速源兜底永不生效
		directCtx, directCancel := context.WithTimeout(rCtx, 3*time.Second)
		sr, sErr := c.SearchTagsEx(directCtx, probeRef, SearchOptions{Remote: true})
		directCancel()
		if sErr == nil && sr != nil && len(sr.Items) > 0 {
			var tags []string
			seen := make(map[string]bool)
			for _, it := range sr.Items {
				if !it.StableVisible && len(tags) >= 20 {
					continue
				}
				if it.Name != "" && !seen[it.Name] {
					seen[it.Name] = true
					tags = append(tags, it.Name)
					if len(tags) >= 30 {
						break
					}
				}
			}
			best := sr.HighestStableTag
			if best == "" {
				best = sr.HighestTag
			}
			return tags, best
		}
		if mirrorEntries := c.listTagsViaMirrors(rCtx, effectiveMirrors, ref.Repository); len(mirrorEntries) > 0 {
			sr := buildFullModalSearchResult(mirrorEntries, probeRef, "", false, false, "", "")
			var tags []string
			for _, it := range sr.Items {
				if it.Name != "" {
					tags = append(tags, it.Name)
					if len(tags) >= 30 {
						break
					}
				}
			}
			best := sr.HighestStableTag
			if best == "" {
				best = sr.HighestTag
			}
			if best == "" && len(tags) > 0 {
				best = tags[0]
			}
			return tags, best
		}
		return nil, ""
	}

	if explicit {
		sel := ref.Tag
		if sel == "" {
			sel = ref.Digest
		}
		tags, highestStable := collectCandidateTags(sel)
		return &DefaultTagResolution{
			Image:            trimmed,
			SelectedTag:      sel,
			LatestExists:     sel == "latest",
			Reason:           "explicit",
			HighestStableTag: highestStable,
			Tags:             tags,
		}, nil
	}

	// 1. 先探测 :latest 是否存在
	latestRef := ref
	latestRef.Tag = "latest"
	latestExists := false
	latestNotFound := false

	pCtx, pCancel := context.WithTimeout(rCtx, 3*time.Second)
	mf, mfErr := c.CheckManifest(pCtx, latestRef, hostPlatform, false)
	pCancel()
	if mfErr == nil && mf != nil && mf.RepoDigest != "" {
		latestExists = true
	} else {
		var re *RegistryError
		if errors.As(mfErr, &re) && re.Kind == ErrNotFound {
			latestNotFound = true
		} else if len(effectiveMirrors) > 0 {
			ex, nf, reached := c.probeTagViaMirrors(rCtx, effectiveMirrors, ref.Repository, "latest")
			if reached {
				latestExists = ex
				latestNotFound = nf
			}
		}
	}

	tags, highestStable := collectCandidateTags("latest")

	if latestExists {
		if len(tags) == 0 || tags[0] != "latest" {
			dedup := []string{"latest"}
			for _, t := range tags {
				if t != "latest" {
					dedup = append(dedup, t)
				}
			}
			tags = dedup
		}
		return &DefaultTagResolution{
			Image:            trimmed + ":latest",
			SelectedTag:      "latest",
			LatestExists:     true,
			Reason:           "latest_exists",
			HighestStableTag: highestStable,
			Tags:             tags,
		}, nil
	}

	if latestNotFound || highestStable != "" || len(tags) > 0 {
		chosen := highestStable
		if chosen == "" {
			for _, t := range tags {
				if t != "" && t != "latest" && !version.IsPrereleaseAny(t) {
					chosen = t
					break
				}
			}
		}
		if chosen == "" && len(tags) > 0 {
			chosen = tags[0]
		}
		if chosen != "" {
			return &DefaultTagResolution{
				Image:            trimmed + ":" + chosen,
				SelectedTag:      chosen,
				LatestExists:     false,
				Reason:           "matched_stable",
				HighestStableTag: highestStable,
				Tags:             tags,
			}, nil
		}
	}

	// 远端网络完全不可达时平滑降级到 latest，允许用户随时手改
	return &DefaultTagResolution{
		Image:        trimmed + ":latest",
		SelectedTag:  "latest",
		LatestExists: false,
		Reason:       "unreachable_fallback",
		Tags:         []string{"latest"},
	}, nil
}

// SearchRepositoryTags 直接按镜像引用查询远端候选版本标签列表（供新建容器向导下拉选择与搜索）。
func (c *Client) SearchRepositoryTags(ctx context.Context, rawImage, query string, includePre bool, mirrorURLs []string) ([]TaggedSearchItem, string, error) {
	ref, err := version.ParseImageRef(strings.TrimSpace(rawImage))
	if err != nil {
		return nil, "", err
	}
	inc := includePre
	effectiveMirrors := mirrorURLs
	if rawHost, _ := extractExplicitMirrorHostRepo(strings.TrimSpace(rawImage)); rawHost != "" &&
		rawHost != ref.Registry && rawHost != "index.docker.io" && rawHost != "registry-1.docker.io" {
		effectiveMirrors = append([]string{"https://" + rawHost}, mirrorURLs...)
	}
	directCtx, directCancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	sr, err := c.SearchTagsEx(directCtx, ref, SearchOptions{
		Query:             strings.TrimSpace(query),
		Remote:            true,
		IncludePrerelease: &inc,
	})
	directCancel()
	if err == nil && sr != nil && len(sr.Items) > 0 {
		return sr.Items, sr.HighestStableTag, nil
	}
	if len(effectiveMirrors) > 0 {
		if mirrorEntries := c.listTagsViaMirrors(ctx, effectiveMirrors, ref.Repository); len(mirrorEntries) > 0 {
			built := buildFullModalSearchResult(mirrorEntries, ref, "", includePre, false, "", "")
			qLower := strings.ToLower(strings.TrimSpace(query))
			if qLower == "" {
				return built.Items, built.HighestStableTag, nil
			}
			var filtered []TaggedSearchItem
			for _, it := range built.Items {
				if strings.Contains(strings.ToLower(it.Name), qLower) {
					filtered = append(filtered, it)
				}
			}
			return filtered, built.HighestStableTag, nil
		}
	}
	if err != nil {
		return nil, "", err
	}
	return []TaggedSearchItem{}, "", nil
}

var noisyDefaultEnvKeys = map[string]bool{
	"PATH":             true,
	"HOME":             true,
	"HOSTNAME":         true,
	"TERM":             true,
	"LANG":             true,
	"LANGUAGE":         true,
	"LC_ALL":           true,
	"DEBIAN_FRONTEND":  true,
	"GPG_KEYS":         true,
	"GOSU_VERSION":     true,
	"TINI_VERSION":     true,
	"S6_OVERLAY_ARCH":  true,
	"PS1":              true,
	"SHLVL":            true,
	"SSL_CERT_FILE":    true,
	"SSL_CERT_DIR":     true,
	"REQUESTS_CA_BUNDLE": true,
}

func isNoisyImageBuildEnv(key string) bool {
	u := strings.ToUpper(strings.TrimSpace(key))
	if u == "" || noisyDefaultEnvKeys[u] {
		return true
	}
	for _, suf := range []string{"_SHA256", "_SHA512", "_MD5", "_GPG", "_GPG_KEYS", "_DOWNLOAD_URL", "_DOWNLOAD_SHA256"} {
		if strings.HasSuffix(u, suf) {
			return true
		}
	}
	for _, pre := range []string{"NGINX_", "NJS_", "PKG_RELEASE", "NODE_VERSION", "YARN_VERSION", "PYTHON_", "GOLANG_", "JAVA_HOME", "JAVA_VERSION", "RUBY_", "PHP_"} {
		if strings.HasPrefix(u, pre) {
			return true
		}
	}
	return false
}

// InspectImageDefaults 预读远端或镜像加速源的 OCI Image Config，提取镜像内置声明的 ExposedPorts、Volumes 与关键默认环境变量。
func (c *Client) InspectImageDefaults(ctx context.Context, rawImage, hostPlatform string, mirrorURLs []string) *ImageConfigDefaults {
	empty := &ImageConfigDefaults{
		ExposedPorts: []platform.PortBinding{},
		Volumes:      []string{},
		Env:          []platform.EnvVar{},
	}
	if c == nil {
		return empty
	}
	trimmed := strings.TrimSpace(rawImage)
	ref, err := version.ParseImageRef(trimmed)
	if err != nil {
		return empty
	}
	tag := ref.Tag
	if tag == "" {
		tag = ref.Digest
	}
	if tag == "" {
		tag = "latest"
	}

	cacheKey := fmt.Sprintf("imgdefaults:%s/%s:%s@%s", ref.Registry, ref.Repository, tag, hostPlatform)
	if b, ok := c.getCache(ctx, cacheKey); ok {
		var cached ImageConfigDefaults
		if json.Unmarshal(b, &cached) == nil {
			return &cached
		}
	}

	iCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	type endpoint struct {
		reg  string
		base string
		repo string
	}
	var endpoints []endpoint
	if rawHost, rawRepo := extractExplicitMirrorHostRepo(trimmed); rawHost != "" &&
		rawHost != ref.Registry && rawHost != "index.docker.io" && rawHost != "registry-1.docker.io" {
		endpoints = append(endpoints, endpoint{reg: rawHost, base: c.registryAPIBase(rawHost), repo: rawRepo})
	}
	for _, mu := range mirrorURLs {
		if mh, base := normalizeMirrorEndpoint(mu); mh != "" {
			if c.BaseURLOverride != nil && c.BaseURLOverride[mh] != "" {
				base = strings.TrimRight(c.BaseURLOverride[mh], "/")
			}
			endpoints = append(endpoints, endpoint{reg: mh, base: base, repo: ref.Repository})
		}
	}
	endpoints = append(endpoints, endpoint{reg: ref.Registry, base: c.registryAPIBase(ref.Registry), repo: ref.Repository})

	var cfgBlob []byte
	for _, ep := range endpoints {
		epCtx, epCancel := context.WithTimeout(iCtx, 2500*time.Millisecond)
		blob := c.fetchOCIImageConfigBlob(epCtx, ep.reg, ep.base, ep.repo, tag, hostPlatform)
		epCancel()
		if len(blob) > 0 {
			cfgBlob = blob
			break
		}
	}
	if len(cfgBlob) == 0 {
		return empty
	}

	var parsed struct {
		Config struct {
			ExposedPorts map[string]any `json:"ExposedPorts"`
			Volumes      map[string]any `json:"Volumes"`
			Env          []string       `json:"Env"`
		} `json:"config"`
	}
	if json.Unmarshal(cfgBlob, &parsed) != nil {
		return empty
	}

	type portSortItem struct {
		num  int
		bind platform.PortBinding
	}
	var portItems []portSortItem
	for k := range parsed.Config.ExposedPorts {
		cPort, proto, hasProto := strings.Cut(strings.TrimSpace(k), "/")
		if !hasProto || proto == "" {
			proto = "tcp"
		}
		proto = strings.ToLower(strings.TrimSpace(proto))
		n, pErr := strconv.Atoi(strings.TrimSpace(cPort))
		if pErr != nil || n <= 0 || n > 65535 {
			continue
		}
		hPort := strconv.Itoa(n)
		portItems = append(portItems, portSortItem{
			num: n,
			bind: platform.PortBinding{
				HostPort:      hPort,
				ContainerPort: strconv.Itoa(n),
				Protocol:      proto,
			},
		})
	}
	sort.Slice(portItems, func(i, j int) bool {
		if portItems[i].num != portItems[j].num {
			return portItems[i].num < portItems[j].num
		}
		return portItems[i].bind.Protocol < portItems[j].bind.Protocol
	})
	ports := make([]platform.PortBinding, 0, len(portItems))
	for _, it := range portItems {
		ports = append(ports, it.bind)
	}

	vols := make([]string, 0, len(parsed.Config.Volumes))
	for v := range parsed.Config.Volumes {
		clean := strings.TrimSpace(v)
		if clean != "" {
			vols = append(vols, clean)
		}
	}
	sort.Strings(vols)

	var envs []platform.EnvVar
	for _, rawEnv := range parsed.Config.Env {
		k, val, ok := strings.Cut(rawEnv, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || isNoisyImageBuildEnv(k) {
			continue
		}
		envs = append(envs, platform.EnvVar{Key: k, Value: val})
		if len(envs) >= 12 {
			break
		}
	}

	res := &ImageConfigDefaults{
		ExposedPorts: ports,
		Volumes:      vols,
		Env:          envs,
	}
	if b, mErr := json.Marshal(res); mErr == nil {
		c.putCache(ctx, cacheKey, b, 30*time.Minute)
	}
	return res
}

func (c *Client) fetchOCIImageConfigBlob(ctx context.Context, reg, baseURL, repo, tag, hostPlatform string) []byte {
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", baseURL, repo, url.PathEscape(tag))
	resp, body, err := c.doRegistryRequest(ctx, reg, repo, http.MethodGet, manifestURL, acceptManifestHeaders)
	if err != nil || len(body) == 0 {
		return nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "manifest.list") || strings.Contains(ct, "image.index") || parseConfigDigest(body) == "" {
		var idx struct {
			Manifests []struct {
				Digest   string `json:"digest"`
				Platform struct {
					OS      string `json:"os"`
					Architecture string `json:"architecture"`
					Variant string `json:"variant"`
				} `json:"platform"`
			} `json:"manifests"`
		}
		if json.Unmarshal(body, &idx) == nil && len(idx.Manifests) > 0 {
			cands := make([]string, len(idx.Manifests))
			for i, m := range idx.Manifests {
				p := m.Platform.OS + "/" + m.Platform.Architecture
				if m.Platform.Variant != "" {
					p += "/" + m.Platform.Variant
				}
				cands[i] = p
			}
			chosen := selectPlatformIndex(hostPlatform, cands)
			if chosen < 0 {
				chosen = selectPlatformIndex("linux/amd64", cands)
			}
			if chosen < 0 {
				for i, m := range idx.Manifests {
					if m.Platform.OS != "" && m.Platform.OS != "unknown" && m.Digest != "" {
						chosen = i
						break
					}
				}
			}
			if chosen < 0 {
				chosen = 0
			}
			subDig := NormalizeDigest(idx.Manifests[chosen].Digest)
			if subDig == "" {
				return nil
			}
			subURL := fmt.Sprintf("%s/v2/%s/manifests/%s", baseURL, repo, url.PathEscape(subDig))
			_, subBody, subErr := c.doRegistryRequest(ctx, reg, repo, http.MethodGet, subURL, acceptManifestHeaders)
			if subErr != nil {
				return nil
			}
			body = subBody
		}
	}
	cfgDigest := parseConfigDigest(body)
	if cfgDigest == "" {
		return nil
	}
	blobURL := fmt.Sprintf("%s/v2/%s/blobs/%s", baseURL, repo, url.PathEscape(cfgDigest))
	_, blobBytes, bErr := c.doRegistryRequest(ctx, reg, repo, http.MethodGet, blobURL, "application/vnd.oci.image.config.v1+json, application/vnd.docker.container.image.v1+json, */*")
	if bErr != nil {
		return nil
	}
	return blobBytes
}
