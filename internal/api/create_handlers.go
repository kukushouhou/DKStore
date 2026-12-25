package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/i18n"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/platform/docker"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/transport"
	"github.com/kukushouhou/DKStore/internal/updater"
	"github.com/kukushouhou/DKStore/internal/version"
)

func (s *Server) resolveHostPlatformAndMirrors(ctx context.Context, hostID, rawImage string) (hostPlatform string, mirrorURLs []string) {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || s.d.Hosts == nil {
		return "", nil
	}
	if h, err := s.d.Hosts.Get(ctx, hostID); err == nil && h != nil && h.Info != nil {
		arch := strings.TrimSpace(h.Info.Arch)
		if arch != "" && arch != "unknown" {
			osName := strings.TrimSpace(h.Info.OS)
			if osName == "" {
				osName = "linux"
			}
			hostPlatform = osName + "/" + arch
			if v := strings.TrimSpace(h.Info.Variant); v != "" {
				hostPlatform += "/" + v
			}
		}
	}
	pairs, hasCached := s.d.Hosts.LoadCachedHostMirrorsState(ctx, hostID)
	if !hasCached {
		pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if livePairs, mErr := s.d.Hosts.GetHostMirrors(pCtx, hostID); mErr == nil {
			pairs = livePairs
		}
		cancel()
	}
	regHost := "docker.io"
	if pr, pErr := version.ParseImageRef(strings.TrimSpace(rawImage)); pErr == nil && pr.Registry != "" {
		regHost = docker.NormalizeRegistrySource(pr.Registry)
	}
	for _, p := range pairs {
		if docker.NormalizeRegistrySource(p.Source) == regHost {
			mirrorURLs = append(mirrorURLs, p.URLs...)
		}
	}
	return hostPlatform, mirrorURLs
}

func (s *Server) handleCreateSearchRepos(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	if q == "" || s.d.Reg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []registry.PublicRepoSearchItem{}})
		return
	}

	var hostHC *http.Client
	var cleanup func()
	if hostID != "" && s.d.Hosts != nil {
		oCtx, cancel := context.WithTimeout(r.Context(), 3500*time.Millisecond)
		defer cancel()
		if ad, _, err := s.d.Hosts.OpenAdapter(oCtx, hostID); err == nil {
			defer ad.Close()
			if hAd, ok := ad.(interface {
				NewHostHTTPClient(ctx context.Context) (*http.Client, func())
			}); ok {
				hostHC, cleanup = hAd.NewHostHTTPClient(oCtx)
				if cleanup != nil {
					defer cleanup()
				}
			}
		}
	}
	items := s.d.Reg.SearchPublicRepositories(r.Context(), q, hostHC)
	if items == nil {
		items = []registry.PublicRepoSearchItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateResolveTag(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	image := strings.TrimSpace(r.URL.Query().Get("image"))
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	if image == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing image")
		return
	}
	if s.d.Reg == nil {
		writeJSON(w, http.StatusOK, registry.DefaultTagResolution{
			Image:       image + ":latest",
			SelectedTag: "latest",
			Reason:      "unreachable_fallback",
			Tags:        []string{"latest"},
		})
		return
	}
	plat, mirrors := s.resolveHostPlatformAndMirrors(r.Context(), hostID, image)
	res, err := s.d.Reg.ResolveDefaultTag(r.Context(), image, plat, mirrors)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateSearchTags(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	image := strings.TrimSpace(r.URL.Query().Get("image"))
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	preParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("prerelease")))
	includePre := preParam == "1" || preParam == "true"
	if image == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing image")
		return
	}
	if s.d.Reg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	_, mirrors := s.resolveHostPlatformAndMirrors(r.Context(), hostID, image)
	items, highestStable, err := s.d.Reg.SearchRepositoryTags(r.Context(), image, q, includePre, mirrors)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "highestStableTag": ""})
		return
	}
	type tagItem struct {
		Tag           string `json:"tag"`
		UpdatedAt     int64  `json:"updatedAt,omitempty"`
		Prerelease    bool   `json:"prerelease,omitempty"`
		AliasOf       string `json:"aliasOf,omitempty"`
		StableVisible bool   `json:"stableVisible,omitempty"`
	}
	out := make([]tagItem, 0, len(items))
	for _, it := range items {
		out = append(out, tagItem{
			Tag:           it.Name,
			UpdatedAt:     it.UpdatedAt,
			Prerelease:    it.Prerelease,
			AliasOf:       it.AliasOf,
			StableVisible: it.StableVisible,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":            out,
		"highestStableTag": highestStable,
	})
}

func (s *Server) handleCreateImageDefaults(w http.ResponseWriter, r *http.Request) {
	image := strings.TrimSpace(r.URL.Query().Get("image"))
	hostID := strings.TrimSpace(r.URL.Query().Get("hostId"))
	if image == "" || s.d.Reg == nil {
		writeJSON(w, http.StatusOK, registry.ImageConfigDefaults{
			ExposedPorts: []platform.PortBinding{},
			Volumes:      []string{},
			Env:          []platform.EnvVar{},
		})
		return
	}
	plat, mirrors := s.resolveHostPlatformAndMirrors(r.Context(), hostID, image)
	res := s.d.Reg.InspectImageDefaults(r.Context(), image, plat, mirrors)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetHostCreateEnv(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	res, err := s.d.Updater.InspectHostCreateEnv(r.Context(), hostID)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCheckHostPorts(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Ports         []platform.PortBinding `json:"ports"`
		ExcludeAppKey string                 `json:"excludeAppKey"`
		ExcludeNames  []string               `json:"excludeNames"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.d.Updater.CheckHostPorts(r.Context(), hostID, body.Ports, body.ExcludeAppKey, body.ExcludeNames)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCheckHostDirs(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	items, err := s.d.Updater.CheckHostDirs(r.Context(), hostID, body.Paths)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateHostDirs(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var paths []string
	if strings.TrimSpace(body.Path) != "" {
		paths = append(paths, strings.TrimSpace(body.Path))
	}
	paths = append(paths, body.Paths...)
	if len(paths) == 0 {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing path")
		return
	}
	if err := s.d.Updater.EnsureHostDirs(r.Context(), hostID, paths); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListHostDirs(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	dirPath := strings.TrimSpace(r.URL.Query().Get("path"))
	res, err := s.d.Updater.ListHostDirs(r.Context(), hostID, dirPath)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateHostSubDir(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		ParentPath string `json:"parentPath"`
		Name       string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	createdPath, err := s.d.Updater.CreateHostSubDir(r.Context(), hostID, body.ParentPath, body.Name)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": createdPath})
}

func (s *Server) handleCheckHostComposeDir(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		ProjectName string `json:"projectName"`
		Path        string `json:"path"`
		SubFolder   string `json:"subFolder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	res, err := s.d.Updater.CheckHostComposeSaveDir(r.Context(), hostID, body.ProjectName, body.Path, body.SubFolder)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCleanComposeDir(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		HostID      string   `json:"hostId"`
		AppKey      string   `json:"appKey"`
		Key         string   `json:"key"`
		Path        string   `json:"path"`
		VolumeNames []string `json:"volumeNames"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if hostID == "" {
		hostID = strings.TrimSpace(body.HostID)
	}
	appKey := strings.TrimSpace(body.AppKey)
	if appKey == "" {
		appKey = strings.TrimSpace(body.Key)
	}
	if strings.TrimSpace(body.Path) == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing path")
		return
	}
	res, err := s.d.Updater.CleanHostComposeDir(r.Context(), hostID, appKey, body.Path, body.VolumeNames, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (s *Server) handleUploadHostFile(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	r.Body = http.MaxBytesReader(w, r.Body, transport.MaxUploadFileBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing file")
		return
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, transport.MaxUploadFileBytes+1))
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if int64(len(data)) > transport.MaxUploadFileBytes {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "file size exceeds 32 MiB")
		return
	}

	targetPath := strings.ReplaceAll(strings.TrimSpace(r.FormValue("targetPath")), "\\", "/")
	if targetPath == "" {
		targetDir := strings.ReplaceAll(strings.TrimSpace(r.FormValue("targetDir")), "\\", "/")
		fileName := strings.TrimSpace(r.FormValue("fileName"))
		if fileName == "" && hdr != nil {
			fileName = path.Base(strings.ReplaceAll(strings.TrimSpace(hdr.Filename), "\\", "/"))
		}
		// 禁止 fileName 包含路径分隔符或 ..，防止 targetDir 模式下路径穿越
		if fileName == "" || fileName == "." || fileName == ".." || strings.ContainsAny(fileName, "/\\") {
			writeError(w, lang, http.StatusBadRequest, "bad_request", "invalid fileName")
			return
		}
		if targetDir != "" {
			targetPath = path.Join(targetDir, fileName)
		}
	}
	if targetPath == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing targetPath")
		return
	}

	var mode uint32
	if modeStr := strings.TrimSpace(r.FormValue("mode")); modeStr != "" {
		if parsed, pErr := strconv.ParseUint(modeStr, 8, 32); pErr == nil {
			mode = uint32(parsed)
		}
	}
	savedPath, err := s.d.Updater.UploadHostFile(r.Context(), hostID, targetPath, data, mode)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": savedPath, "size": len(data)})
}

func (s *Server) handleReadHostFile(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	hostID := strings.TrimSpace(r.PathValue("id"))
	filePath := strings.TrimSpace(r.URL.Query().Get("path"))
	if filePath == "" {
		writeError(w, lang, http.StatusBadRequest, "bad_request", "missing path")
		return
	}
	content, err := s.d.Updater.ReadHostFile(r.Context(), hostID, filePath)
	if err != nil {
		if transport.IsNotExistError(err) {
			writeJSON(w, http.StatusOK, map[string]any{"path": filePath, "content": "", "exists": false})
			return
		}
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": filePath, "content": content, "exists": true})
}

func (s *Server) handleCreateAppCompose(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var req updater.CreateComposeSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	job, err := s.d.Updater.StartCreateCompose(r.Context(), req, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job, "hostId": job.HostID})
}

func (s *Server) handleCreateAppStandalone(w http.ResponseWriter, r *http.Request) {
	lang := s.langOf(r)
	if s.d.Updater == nil {
		writeError(w, lang, http.StatusInternalServerError, "updater_unavailable", "")
		return
	}
	var req updater.CreateStandaloneSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	job, err := s.d.Updater.StartCreateStandalone(r.Context(), req, lang)
	if err != nil {
		writeError(w, lang, http.StatusBadRequest, "bad_request", i18n.LocalizeError(lang, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": job, "hostId": job.HostID})
}
