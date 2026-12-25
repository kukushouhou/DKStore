import type { LayerProgress, UpdateJobItem } from '../api/client'
import type { useI18n } from '../i18n'

type I18nDict = ReturnType<typeof useI18n>['t']

/** 解压阶段专属紫罗兰色（进度条填充） */
export const EXTRACT_BAR_COLOR = '#8b5cf6'

/** 分层小格在正在解压时的底层已下载淡蓝底槽 */
export const DOWNLOADED_SLOT_BG = 'rgba(47, 107, 255, 0.28)'

/** 根据容器背景色判断当前是否处于深色主题，返回高对比度的紫罗兰文字色 */
export function getExtractTextColor(colorBgContainer: string): string {
  const hex = colorBgContainer.trim().replace('#', '')
  if (hex.length === 6) {
    const r = parseInt(hex.slice(0, 2), 16)
    const g = parseInt(hex.slice(2, 4), 16)
    const b = parseInt(hex.slice(4, 6), 16)
    if (!Number.isNaN(r) && !Number.isNaN(g) && !Number.isNaN(b)) {
      const lum = (0.299 * r + 0.587 * g + 0.114 * b) / 255
      if (lum < 0.45) {
        return '#a78bfa'
      }
    }
  }
  return '#7c3aed'
}

export function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val.toFixed(idx > 1 ? 1 : 0)} ${units[idx]}`
}

/** 判断单个分包是否已完成网络下载（含 downloaded 或旧流中 downloading 且 percent >= 100） */
export function isLayerDownloaded(layer: LayerProgress): boolean {
  return (
    layer.status === 'downloaded' ||
    (layer.status === 'downloading' && (layer.percent ?? 0) >= 100)
  )
}

/** 提取单个分包的固有压缩包大小（避免使用解压阶段的临时解压字节数） */
export function getLayerEffectiveBytes(layer: LayerProgress): number {
  if ((layer.sizeBytes ?? 0) > 0) return layer.sizeBytes ?? 0
  if (layer.status !== 'extracting' && layer.total > 0) return layer.total
  return 0
}

/** 计算当前容器的最大单个分包字节数（结合后端预读的 maxLayerBytes，首帧起即可稳定定档） */
export function computeMaxLayerBytes(
  layers?: LayerProgress[],
  hintMaxBytes?: number,
): number {
  let maxB = hintMaxBytes && hintMaxBytes > 0 ? hintMaxBytes : 0
  if (layers) {
    for (const l of layers) {
      const sz = getLayerEffectiveBytes(l)
      if (sz > maxB) maxB = sz
    }
  }
  return maxB
}

/**
 * 按分包占当前容器最大分包的相对比例动态归入温和的四档宽度权重（1 : 2 : 3 : 4）：
 * < 8% -> 1 份，8%~25% -> 2 份，25%~60% -> 3 份，>= 60% -> 4 份
 */
export function getLayerTierFlex(layer: LayerProgress, maxLayerBytes: number): number {
  const bytes = getLayerEffectiveBytes(layer)
  if (bytes <= 0 || maxLayerBytes <= 0) return 1
  const ratio = bytes / maxLayerBytes
  if (ratio < 0.08) return 1
  if (ratio < 0.25) return 2
  if (ratio < 0.6) return 3
  return 4
}

/** 阶段推进先后顺序等级（用于单调防倒退保护） */
export function getUpdatePhaseRank(phase?: string): number {
  switch (phase) {
    case 'precheck':
      return 1
    case 'pulling':
      return 2
    case 'recreating':
      return 3
    case 'verifying':
      return 4
    case 'done':
      return 5
    default:
      return 0
  }
}

/**
 * 判断任务的分层列表是否已就绪可对外渲染分格或层计数：
 * - 终态（succeeded / failed）或已离开拉取阶段（recreating / verifying / done）且存在层数据时直接展示；
 * - 在 precheck / pulling 阶段，若层列表为空，或当前仅收到本地缓存层（全部 cached）且总进度仍为 0%，
 *   说明后续待下载新层尚未从流中吐出，暂不展示分格以避免开局闪现 100% 满绿。
 */
export function areJobLayersReadyForDisplay(
  job: UpdateJobItem | null | undefined,
): boolean {
  if (!job) return false
  const layers = job.progress?.layers
  if (!layers || layers.length === 0) return false
  if (job.status === 'succeeded' || job.status === 'failed') return true
  const phase = job.phase || job.progress?.phase
  if (phase && phase !== 'precheck' && phase !== 'pulling') return true
  const hasUncached = layers.some((l) => !l.cached)
  return hasUncached || (job.progress?.percent ?? 0) > 0
}

/**
 * 判断任务是否已全部完成网络下载、进入或保持在本地解压阶段：
 * 要求存在非缓存新分包、进度已启动（>0%），且无 waiting 或未满 100% 的 downloading 分包；
 * 当全部新分包刚完成解压（全 done）但后端仍在校验摘要尚未发出 recreating 时，同样保持在「正在解压…」不跳回下载。
 */
export function isPureExtractingStage(job: UpdateJobItem | null | undefined): boolean {
  if (!job || job.status !== 'running') return false
  const phase = job.phase || job.progress?.phase
  if (phase !== 'pulling') return false
  const layers = job.progress?.layers
  if (!layers || layers.length === 0) return false
  let hasUncached = false
  for (const l of layers) {
    if (!l.cached) {
      hasUncached = true
    }
    if (l.status === 'done') continue
    if (l.status !== 'extracting' && !isLayerDownloaded(l)) {
      return false
    }
  }
  return hasUncached && (job.progress?.percent ?? 0) > 0
}

/** 提取当前正在解压分包的实时字节进度（若该分包无字节明细则返回 null，避免回退显示已满的总下载大小） */
export function getActiveExtractingBytes(
  layers?: LayerProgress[],
): { current: number; total: number } | null {
  if (!layers || layers.length === 0) return null
  let curSum = 0
  let totSum = 0
  for (const l of layers) {
    if (l.status === 'extracting' && l.total > 0) {
      curSum += Math.max(0, Math.min(l.total, l.current || 0))
      totSum += l.total
    }
  }
  if (totSum <= 0) return null
  return { current: curSum, total: totSum }
}

export interface JobProgressDisplay {
  isExtractingStage: boolean
  phaseText: string
  byteText: string
}

/** 统一计算首页卡片、更新队列、历史页与新建容器弹窗的阶段文案与实时字节进度 */
export function resolveJobProgressDisplay(
  job: UpdateJobItem,
  t: I18nDict,
): JobProgressDisplay {
  if (job.status === 'queued') {
    return { isExtractingStage: false, phaseText: t.queue.statusQueued, byteText: '' }
  }
  if (job.status === 'succeeded') {
    return {
      isExtractingStage: false,
      phaseText: job.kind === 'create' ? t.queue.statusCreateSucceeded : t.queue.statusSucceeded,
      byteText: '',
    }
  }
  if (job.status === 'failed') {
    return {
      isExtractingStage: false,
      phaseText:
        job.errorMsg ||
        job.errorCode ||
        (job.kind === 'create' ? t.queue.statusCreateFailed : t.queue.statusFailed),
      byteText: '',
    }
  }

  const phase = job.phase || job.progress?.phase
  const isExtractingStage = isPureExtractingStage(job)

  switch (phase) {
    case 'precheck':
      return { isExtractingStage: false, phaseText: t.home.phasePrecheck, byteText: '' }
    case 'pulling': {
      const prog = job.progress
      const totalLayers = prog?.totalLayers ?? 0
      const dlBytes = prog?.downloadedBytes ?? 0
      const totBytes = prog?.totalBytes ?? 0
      const hasReadyLayers =
        totalLayers > 0 &&
        (!(prog?.layers && prog.layers.length > 0) || areJobLayersReadyForDisplay(job))
      if (!hasReadyLayers && dlBytes === 0) {
        return { isExtractingStage: false, phaseText: t.home.phaseFetchingLayers, byteText: '' }
      }
      if (isExtractingStage) {
        const ex = getActiveExtractingBytes(prog?.layers)
        return {
          isExtractingStage: true,
          phaseText: t.home.phaseExtracting,
          byteText: ex ? `${formatBytes(ex.current)} / ${formatBytes(ex.total)}` : '',
        }
      }
      let byteText = ''
      if (totBytes > 0) {
        byteText = `${formatBytes(dlBytes)} / ${formatBytes(totBytes)}`
      } else if (dlBytes > 0) {
        byteText = t.home.downloadedOnly.replace('{size}', formatBytes(dlBytes))
      }
      return {
        isExtractingStage: false,
        phaseText: job.kind === 'create' ? t.home.phasePullingCreate : t.home.phasePulling,
        byteText,
      }
    }
    case 'recreating':
      return {
        isExtractingStage: false,
        phaseText: job.kind === 'create' ? t.home.phaseRecreatingCreate : t.home.phaseRecreating,
        byteText: '',
      }
    case 'verifying':
      return { isExtractingStage: false, phaseText: t.home.phaseVerifying, byteText: '' }
    case 'done':
      return { isExtractingStage: false, phaseText: t.home.phaseDone, byteText: '' }
    default:
      return {
        isExtractingStage: false,
        phaseText: job.progress?.statusText || job.phase || t.home.updating,
        byteText: '',
      }
  }
}
