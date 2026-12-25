// Package inventory 负责把各主机适配器发现的 App / Service 同步进 SQLite，并提供查询。
package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/version"
)

// Service 管理应用与服务的持久化库存。
type Service struct {
	st         *store.Store
	hosts      *host.Registry
	isHostBusy func(hostID string) bool
}

// New 创建 Inventory 服务。
func New(st *store.Store, hosts *host.Registry) *Service {
	return &Service{st: st, hosts: hosts}
}

// SetBusyChecker 注入主机忙碌检测回调，用于在主机无活跃更新任务时安全清扫异常中断残留的临时备份容器。
func (s *Service) SetBusyChecker(fn func(hostID string) bool) {
	s.isHostBusy = fn
}

// ReconcileAllHosts 在服务启动预热阶段对全部当前无活跃任务的主机执行一次残留备份容器对账（恢复断电中断的容器并清理已完成的备份容器）。
func (s *Service) ReconcileAllHosts(ctx context.Context) {
	if s == nil || s.hosts == nil {
		return
	}
	hosts, err := s.hosts.List(ctx)
	if err != nil {
		return
	}
	for _, h := range hosts {
		if s.isHostBusy != nil && s.isHostBusy(h.ID) {
			continue
		}
		ad, _, oErr := s.hosts.OpenAdapter(ctx, h.ID)
		if oErr != nil {
			continue
		}
		if rec, ok := ad.(platform.BusyAwareBackupReconciler); ok {
			hostID := h.ID
			_ = rec.ReconcileBackupContainersIfIdle(ctx, func() bool {
				return s.isHostBusy != nil && s.isHostBusy(hostID)
			})
		} else if rec, ok := ad.(platform.BackupContainerReconciler); ok {
			_ = rec.ReconcileBackupContainers(ctx)
		}
		_ = ad.Close()
	}
}

// SyncHost 连接单台主机，执行发现并将结果 upsert 到 app / service 表。
func (s *Service) SyncHost(ctx context.Context, hostID string) ([]platform.App, *platform.HostInfo, error) {
	markFail := func(err error) {
		if err == nil || errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		wCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		s.hosts.MarkOffline(wCtx, hostID, err)
		cancel()
	}

	ad, _, err := s.hosts.OpenAdapter(ctx, hostID)
	if err != nil {
		markFail(err)
		return nil, nil, err
	}
	defer ad.Close()

	info, err := ad.Probe(ctx)
	if err != nil {
		markFail(err)
		return nil, nil, err
	}
	if s.isHostBusy == nil || !s.isHostBusy(hostID) {
		if rec, ok := ad.(platform.BusyAwareBackupReconciler); ok {
			_ = rec.ReconcileBackupContainersIfIdle(ctx, func() bool {
				return s.isHostBusy != nil && s.isHostBusy(hostID)
			})
		} else if rec, ok := ad.(platform.BackupContainerReconciler); ok {
			_ = rec.ReconcileBackupContainers(ctx)
		}
	}
	apps, err := ad.ListApps(ctx)
	if err != nil {
		markFail(err)
		return nil, info, err
	}
	if err := s.saveHostInventory(ctx, hostID, info, apps); err != nil {
		return nil, info, err
	}
	s.hosts.RefreshRuntimeAsync(hostID)
	return apps, info, nil
}

func (s *Service) saveHostInventory(ctx context.Context, hostID string, info *platform.HostInfo, apps []platform.App) error {
	now := time.Now().Unix()
	platStr := formatHostPlatform(info)

	infoBytes, _ := json.Marshal(info)
	tx, err := s.st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `UPDATE host SET status='online', last_error='', info_json=?, last_seen_at=? WHERE id=?`,
		string(infoBytes), now, hostID); err != nil {
		return err
	}

	type prevSvcSnapshot struct {
		imageRef   string
		imageID    string
		repoDigest string
		gone       bool
	}
	prevSvcs := make(map[string]prevSvcSnapshot)
	pRows, pErr := tx.QueryContext(ctx, `
		SELECT s.key, COALESCE(s.image_ref,''), COALESCE(s.image_id,''), COALESCE(s.repo_digest,''), s.gone_at IS NOT NULL
		FROM service s JOIN app a ON s.app_key=a.key
		WHERE a.host_id=?`, hostID)
	if pErr != nil {
		return pErr
	}
	for pRows.Next() {
		var k, ir, iid, rd string
		var gone bool
		if err := pRows.Scan(&k, &ir, &iid, &rd, &gone); err != nil {
			pRows.Close()
			return err
		}
		prevSvcs[k] = prevSvcSnapshot{imageRef: ir, imageID: iid, repoDigest: rd, gone: gone}
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return err
	}
	pRows.Close()

	seenApps := make(map[string]bool, len(apps))
	seenSvcs := make(map[string]bool)

	for _, a := range apps {
		seenApps[a.Key] = true
		var projJSON string
		if a.Project != nil {
			b, _ := json.Marshal(a.Project)
			projJSON = string(b)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO app(key, host_id, name, source, project_json, gone_at, updated_at)
			VALUES (?, ?, ?, ?, ?, NULL, ?)
			ON CONFLICT(key) DO UPDATE SET
				name=excluded.name,
				source=excluded.source,
				project_json=excluded.project_json,
				gone_at=NULL,
				updated_at=excluded.updated_at`,
			a.Key, hostID, a.Name, string(a.Source), projJSON, now,
		); err != nil {
			return err
		}

		for _, svc := range a.Services {
			seenSvcs[svc.Key] = true
			repoDigest := pickRepoDigest(svc.ImageRef, svc.RepoDigests)
			var labelsJSON string
			if len(svc.Labels) > 0 {
				if b, err := json.Marshal(svc.Labels); err == nil {
					labelsJSON = string(b)
				}
			}
			var portsJSON string
			if len(svc.Ports) > 0 {
				if b, err := json.Marshal(svc.Ports); err == nil {
					portsJSON = string(b)
				}
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO service(key, app_key, name, image_ref, image_id, repo_digest, platform, state, labels_json, ports_json, gone_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)
				ON CONFLICT(key) DO UPDATE SET
					name=excluded.name,
					current_tags_json=CASE
						WHEN service.gone_at IS NOT NULL
						  OR COALESCE(service.image_ref,'') <> COALESCE(excluded.image_ref,'')
						  OR COALESCE(service.image_id,'') <> COALESCE(excluded.image_id,'')
						  OR (excluded.repo_digest <> '' AND COALESCE(service.repo_digest,'') <> '' AND service.repo_digest <> excluded.repo_digest)
						THEN NULL
						ELSE service.current_tags_json
					END,
					image_ref=excluded.image_ref,
					image_id=excluded.image_id,
					repo_digest=CASE
						WHEN excluded.repo_digest <> '' THEN excluded.repo_digest
						WHEN service.gone_at IS NULL
						  AND COALESCE(service.image_id,'') <> ''
						  AND COALESCE(service.image_id,'') = COALESCE(excluded.image_id,'')
						  AND COALESCE(service.repo_digest,'') <> ''
						THEN service.repo_digest
						ELSE ''
					END,
					platform=excluded.platform,
					state=excluded.state,
					labels_json=excluded.labels_json,
					ports_json=excluded.ports_json,
					gone_at=NULL,
					updated_at=excluded.updated_at`,
				svc.Key, a.Key, svc.Name, svc.ImageRef, svc.ImageID, repoDigest, platStr, svc.State, labelsJSON, portsJSON, now,
			); err != nil {
				return err
			}
			if prev, existed := prevSvcs[svc.Key]; existed {
				imageChanged := prev.gone ||
					prev.imageRef != svc.ImageRef ||
					(prev.imageID != "" && svc.ImageID != "" && prev.imageID != svc.ImageID) ||
					(prev.repoDigest != "" && repoDigest != "" && prev.repoDigest != repoDigest)
				if imageChanged {
					if _, err := tx.ExecContext(ctx, `
						UPDATE finding
						SET kind='none', category='', reason='',
						    current_version='', current_resolved_tag='',
						    target_version='', target_resolved_tag='', target_ref='', target_digest='',
						    target_tags_json=NULL, links_json=NULL, hint='', error_kind='', error_msg='',
						    notified_at=NULL, checked_at=?
						WHERE service_key=?`,
						now, svc.Key,
					); err != nil {
						return err
					}
				}
			}
		}
	}

	// 将本次未出现的 app / service 标记为 gone_at（保留忽略规则，30 天后清理）
	rows, err := tx.QueryContext(ctx, `SELECT key FROM app WHERE host_id=? AND gone_at IS NULL`, hostID)
	if err != nil {
		return err
	}
	var staleApps []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		if !seenApps[k] {
			staleApps = append(staleApps, k)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, k := range staleApps {
		if _, err := tx.ExecContext(ctx, `UPDATE app SET gone_at=? WHERE key=?`, now, k); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE service SET gone_at=? WHERE app_key=? AND gone_at IS NULL`, now, k); err != nil {
			return err
		}
	}

	sRows, err := tx.QueryContext(ctx, `
		SELECT s.key FROM service s JOIN app a ON s.app_key=a.key
		WHERE a.host_id=? AND s.gone_at IS NULL`, hostID)
	if err != nil {
		return err
	}
	var staleSvcs []string
	for sRows.Next() {
		var k string
		if err := sRows.Scan(&k); err != nil {
			sRows.Close()
			return err
		}
		if !seenSvcs[k] {
			staleSvcs = append(staleSvcs, k)
		}
	}
	if err := sRows.Err(); err != nil {
		sRows.Close()
		return err
	}
	sRows.Close()
	for _, k := range staleSvcs {
		if _, err := tx.ExecContext(ctx, `UPDATE service SET gone_at=? WHERE key=?`, now, k); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// pickRepoDigest 从镜像的 RepoDigests（如 ["nginx@sha256:abc..."]）中提取 sha256:... 部分，
// 优先选择与当前镜像引用同一仓库的条目（审计 L5），找不到时退回第一个有效摘要。
func pickRepoDigest(imageRef string, repoDigests []string) string {
	if _, dig, ok := strings.Cut(imageRef, "@"); ok && strings.HasPrefix(dig, "sha256:") {
		// 引用本身固定了摘要时，优先使用 RepoDigests 中与之相同的条目
		for _, rd := range repoDigests {
			if _, d, ok := strings.Cut(rd, "@"); ok && d == dig {
				return d
			}
		}
	}
	wantRepo := repoKey(imageRef)
	first := ""
	for _, rd := range repoDigests {
		name, dig, ok := strings.Cut(rd, "@")
		if !ok || !strings.HasPrefix(dig, "sha256:") {
			continue
		}
		if first == "" {
			first = dig
		}
		if wantRepo != "" && repoKey(name) == wantRepo {
			return dig
		}
	}
	if first != "" {
		return first
	}
	if _, dig, ok := strings.Cut(imageRef, "@"); ok && strings.HasPrefix(dig, "sha256:") {
		return dig
	}
	return ""
}

// repoKey 返回 "registry/repository" 归一化键，解析失败返回空。
func repoKey(ref string) string {
	pr, err := version.ParseImageRef(ref)
	if err != nil {
		return ""
	}
	return strings.ToLower(pr.Registry + "/" + pr.Repository)
}

// formatHostPlatform 生成 service.platform 字符串；架构为空或未知时返回空串，检测时跳过平台级比对（不默认 amd64，审计 M2/H5）。
func formatHostPlatform(info *platform.HostInfo) string {
	if info == nil {
		return ""
	}
	osName := strings.ToLower(strings.TrimSpace(info.OS))
	arch := strings.ToLower(strings.TrimSpace(info.Arch))
	if arch == "" || arch == "unknown" {
		return ""
	}
	if osName == "" {
		osName = "linux"
	}
	p := osName + "/" + arch
	if v := strings.ToLower(strings.TrimSpace(info.Variant)); v != "" && !(arch == "arm64" && v == "v8") {
		p += "/" + v
	}
	return p
}
