import { create } from 'zustand'
import type { CheckProgress, LayerProgress, UpdateJobItem } from '../api/client'

export type ThemeMode = 'system' | 'light' | 'dark'
export type Locale = 'zh-CN' | 'en-US'
export type ProgressStyle = 'layered' | 'unified'

type JobLogCallback = (chunk: string, offset?: number) => void

const jobLogListeners = new Map<string, Set<JobLogCallback>>()

let pendingClearTimer: ReturnType<typeof setTimeout> | null = null

function cancelPendingClearTimer(): void {
  if (pendingClearTimer !== null) {
    clearTimeout(pendingClearTimer)
    pendingClearTimer = null
  }
}

/** 订阅单个更新任务的实时终端增量日志流（独立于 React 渲染树，避免逐字节重绘） */
export function subscribeJobLog(jobId: string, cb: JobLogCallback): () => void {
  let set = jobLogListeners.get(jobId)
  if (!set) {
    set = new Set()
    jobLogListeners.set(jobId, set)
  }
  set.add(cb)
  return () => {
    const cur = jobLogListeners.get(jobId)
    if (!cur) return
    cur.delete(cb)
    if (cur.size === 0) {
      jobLogListeners.delete(jobId)
    }
  }
}

/** 推送单个更新任务的增量终端日志片段给已打开的终端弹窗 */
export function emitJobLog(jobId: string, chunk: string, offset?: number): void {
  if (!chunk) return
  const listeners = jobLogListeners.get(jobId)
  if (!listeners || listeners.size === 0) return
  for (const cb of listeners) {
    cb(chunk, offset)
  }
}

export function safeStorageGet(key: string): string | null {
  try {
    return typeof window !== 'undefined' ? window.localStorage.getItem(key) : null
  } catch {
    return null
  }
}

export function safeStorageSet(key: string, value: string): void {
  try {
    if (typeof window !== 'undefined') {
      window.localStorage.setItem(key, value)
    }
  } catch {
    // 跨源 iframe 或隐私模式下忽略 localStorage 写入异常
  }
}

export function safeStorageRemove(key: string): void {
  try {
    if (typeof window !== 'undefined') {
      window.localStorage.removeItem(key)
    }
  } catch {
    // 跨源 iframe 或隐私模式下忽略 localStorage 删除异常
  }
}

function detectInitialThemeMode(): ThemeMode {
  const saved = safeStorageGet('dkstore.theme')
  if (saved === 'system' || saved === 'light' || saved === 'dark') {
    return saved
  }
  return 'system'
}

function detectInitialLocale(): Locale {
  const saved = safeStorageGet('dkstore.locale')
  if (saved === 'zh-CN' || saved === 'en-US') {
    return saved
  }
  const nav = (typeof navigator !== 'undefined' ? navigator.language || '' : '').toLowerCase()
  return nav.startsWith('zh') ? 'zh-CN' : 'en-US'
}

function detectInitialProgressStyle(): ProgressStyle {
  const saved = safeStorageGet('dkstore_progress_style')
  return saved === 'unified' ? 'unified' : 'layered'
}

function isSameLayers(a?: LayerProgress[], b?: LayerProgress[]): boolean {
  const lenA = a?.length ?? 0
  const lenB = b?.length ?? 0
  if (lenA !== lenB) return false
  if (!a || !b) return true
  for (let i = 0; i < lenA; i++) {
    const la = a[i]
    const lb = b[i]
    if (
      la.id !== lb.id ||
      la.status !== lb.status ||
      la.percent !== lb.percent ||
      la.current !== lb.current ||
      la.total !== lb.total ||
      (la.sizeBytes ?? 0) !== (lb.sizeBytes ?? 0) ||
      Boolean(la.cached) !== Boolean(lb.cached)
    ) {
      return false
    }
  }
  return true
}

function phaseOrder(phase?: string): number {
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

/** 合并同一 ID 的任务快照，防止滞后的 HTTP 查询结果覆盖实时 SSE 已推进到的更高阶段、百分比或终态 */
export function mergeMonotonicJob(prev: UpdateJobItem, incoming: UpdateJobItem): UpdateJobItem {
  const prevTerminal = prev.status === 'succeeded' || prev.status === 'failed'
  const incTerminal = incoming.status === 'succeeded' || incoming.status === 'failed'
  if (prevTerminal && !incTerminal) {
    return {
      ...prev,
      logs: incoming.logs || prev.logs,
    }
  }
  if (!prevTerminal && incTerminal) {
    return {
      ...prev,
      ...incoming,
      logs: incoming.logs || prev.logs,
    }
  }

  const prevPhase = prev.phase || prev.progress?.phase
  const incPhase = incoming.phase || incoming.progress?.phase
  const keepPrevPhase = phaseOrder(incPhase) < phaseOrder(prevPhase)
  const mergedPhase = keepPrevPhase ? prevPhase || '' : incoming.phase || prev.phase

  const pa = prev.progress
  const pb = incoming.progress
  const mergedProgress = pb
    ? {
        ...pa,
        ...pb,
        phase: keepPrevPhase ? pa?.phase || mergedPhase : pb.phase || mergedPhase,
        percent: Math.max(pa?.percent ?? 0, pb.percent ?? 0),
        totalLayers: (pb.totalLayers ?? 0) > 0 ? pb.totalLayers : (pa?.totalLayers ?? 0),
        completedLayers: Math.max(pa?.completedLayers ?? 0, pb.completedLayers ?? 0),
        downloadedBytes: Math.max(pa?.downloadedBytes ?? 0, pb.downloadedBytes ?? 0),
        totalBytes: (pb.totalBytes ?? 0) > 0 ? pb.totalBytes : (pa?.totalBytes ?? 0),
        maxLayerBytes: Math.max(pa?.maxLayerBytes ?? 0, pb.maxLayerBytes ?? 0),
        layers:
          keepPrevPhase ||
          ((pa?.completedLayers ?? 0) > (pb.completedLayers ?? 0) && (pa?.layers?.length ?? 0) > 0)
            ? pa?.layers
            : (pb.layers?.length ?? 0) > 0
              ? pb.layers
              : pa?.layers,
        logChunk: undefined,
      }
    : pa

  return {
    ...prev,
    ...incoming,
    status: prev.status === 'running' && incoming.status === 'queued' ? 'running' : incoming.status,
    phase: mergedPhase,
    progress: mergedProgress,
    logs: incoming.logs || prev.logs,
    logChunk: undefined,
  }
}

function isSameJobVisualState(prev: UpdateJobItem, next: UpdateJobItem): boolean {
  if (
    prev.status !== next.status ||
    prev.phase !== next.phase ||
    prev.retryable !== next.retryable ||
    prev.errorCode !== next.errorCode ||
    prev.errorMsg !== next.errorMsg ||
    prev.errorTitle !== next.errorTitle ||
    prev.errorDetail !== next.errorDetail ||
    prev.errorAction !== next.errorAction ||
    prev.finishedAt !== next.finishedAt ||
    prev.targetVersion !== next.targetVersion ||
    prev.targetImageRef !== next.targetImageRef
  ) {
    return false
  }
  const pa = prev.progress
  const pb = next.progress
  if (!pa || !pb) return pa === pb
  if (
    pa.phase !== pb.phase ||
    pa.statusText !== pb.statusText ||
    pa.percent !== pb.percent ||
    pa.completedLayers !== pb.completedLayers ||
    pa.totalLayers !== pb.totalLayers ||
    pa.downloadedBytes !== pb.downloadedBytes ||
    pa.totalBytes !== pb.totalBytes ||
    (pa.maxLayerBytes ?? 0) !== (pb.maxLayerBytes ?? 0)
  ) {
    return false
  }
  return isSameLayers(pa.layers, pb.layers)
}

export interface ActiveRegCredTarget {
  imageRef: string
  jobId?: string
}

interface UIState {
  themeMode: ThemeMode
  locale: Locale
  progressStyle: ProgressStyle
  liveProgress: CheckProgress | null
  activeUpdateJobs: Record<string, UpdateJobItem>
  lastFinishedJobs: Record<string, UpdateJobItem>
  updateQueueJobs: Record<string, UpdateJobItem>
  queueCollapsed: boolean
  queuePopoverOpen: boolean
  pendingQueueClearOnExit: boolean
  queuePillPulseSeq: number
  activeLogJobId: string | null
  activeMirrorHostId: string | null
  activeRegCredTarget: ActiveRegCredTarget | null
  createModalOpen: boolean
  createInitialHostId: string | null
  setThemeMode: (m: ThemeMode) => void
  setLocale: (l: Locale) => void
  setProgressStyle: (style: ProgressStyle) => void
  setLiveProgress: (p: CheckProgress | null) => void
  setQueueCollapsed: (collapsed: boolean) => void
  toggleQueueCollapsed: () => void
  setQueuePopoverOpen: (open: boolean) => void
  requestCollapseQueue: () => void
  expandQueue: () => void
  closeQueuePopoverWithClear: () => void
  onQueuePanelExitComplete: () => void
  setActiveLogJobId: (jobId: string | null) => void
  setActiveMirrorHostId: (hostId: string | null) => void
  setActiveRegCredTarget: (target: ActiveRegCredTarget | string | null) => void
  openCreateModal: (hostId?: string | null) => void
  closeCreateModal: () => void
  dismissQueueJob: (jobId: string) => void
  clearFinishedQueueJobs: () => void
  clearJobsByScope: (scope: 'failed' | 'all') => void
  upsertUpdateJob: (job: UpdateJobItem) => void
}

export const useUIStore = create<UIState>((set, get) => ({
  themeMode: detectInitialThemeMode(),
  locale: detectInitialLocale(),
  progressStyle: detectInitialProgressStyle(),
  liveProgress: null,
  activeUpdateJobs: {},
  lastFinishedJobs: {},
  updateQueueJobs: {},
  queueCollapsed: false,
  queuePopoverOpen: false,
  pendingQueueClearOnExit: false,
  queuePillPulseSeq: 0,
  activeLogJobId: null,
  activeMirrorHostId: null,
  activeRegCredTarget: null,
  createModalOpen: false,
  createInitialHostId: null,
  setThemeMode: (m) => {
    const safe: ThemeMode = m === 'light' || m === 'dark' ? m : 'system'
    safeStorageSet('dkstore.theme', safe)
    set({ themeMode: safe })
  },
  setLocale: (l) => {
    safeStorageSet('dkstore.locale', l)
    set({ locale: l })
  },
  setProgressStyle: (style) => {
    safeStorageSet('dkstore_progress_style', style)
    set({ progressStyle: style })
  },
  setLiveProgress: (p) => set({ liveProgress: p }),
  setQueueCollapsed: (collapsed) => {
    if (!collapsed) cancelPendingClearTimer()
    set((s) => ({
      queueCollapsed: collapsed,
      ...(collapsed ? {} : { pendingQueueClearOnExit: false }),
      queuePopoverOpen: collapsed ? false : s.queuePopoverOpen,
    }))
  },
  toggleQueueCollapsed: () =>
    set((s) => {
      const next = !s.queueCollapsed
      if (!next) cancelPendingClearTimer()
      return {
        queueCollapsed: next,
        ...(next ? {} : { pendingQueueClearOnExit: false }),
      }
    }),
  setQueuePopoverOpen: (open) => {
    if (open) cancelPendingClearTimer()
    set((s) => ({
      queuePopoverOpen: open,
      ...(open ? { pendingQueueClearOnExit: false } : {}),
      queueCollapsed: s.queueCollapsed,
    }))
  },
  requestCollapseQueue: () => {
    cancelPendingClearTimer()
    set({
      queueCollapsed: true,
      queuePopoverOpen: false,
      pendingQueueClearOnExit: true,
    })
  },
  expandQueue: () => {
    cancelPendingClearTimer()
    set({
      queueCollapsed: false,
      pendingQueueClearOnExit: false,
    })
  },
  closeQueuePopoverWithClear: () => {
    cancelPendingClearTimer()
    set({
      queuePopoverOpen: false,
      pendingQueueClearOnExit: true,
    })
  },
  onQueuePanelExitComplete: () => {
    const st = get()
    if (!st.pendingQueueClearOnExit) return
    const hasRunning = Object.values(st.updateQueueJobs).some(
      (j) => j.status === 'queued' || j.status === 'running',
    )
    if (hasRunning) {
      cancelPendingClearTimer()
      st.clearFinishedQueueJobs()
      set((s) => ({ queuePillPulseSeq: s.queuePillPulseSeq + 1 }))
      return
    }
    if (pendingClearTimer !== null) return
    set((s) => ({ queuePillPulseSeq: s.queuePillPulseSeq + 1 }))
    pendingClearTimer = setTimeout(() => {
      pendingClearTimer = null
      const cur = get()
      if (!cur.pendingQueueClearOnExit) return
      cur.clearFinishedQueueJobs()
    }, 150)
  },
  setActiveLogJobId: (jobId) => set({ activeLogJobId: jobId }),
  setActiveMirrorHostId: (hostId) => set({ activeMirrorHostId: hostId }),
  setActiveRegCredTarget: (target) =>
    set({
      activeRegCredTarget:
        typeof target === 'string'
          ? target.trim()
            ? { imageRef: target.trim() }
            : null
          : target && target.imageRef.trim()
            ? { imageRef: target.imageRef.trim(), jobId: target.jobId }
            : null,
    }),
  openCreateModal: (hostId) =>
    set({ createModalOpen: true, createInitialHostId: hostId ?? null }),
  closeCreateModal: () =>
    set({ createModalOpen: false, createInitialHostId: null }),
  dismissQueueJob: (jobId) =>
    set((s) => {
      if (!s.updateQueueJobs[jobId]) return s
      const nextQueue = { ...s.updateQueueJobs }
      delete nextQueue[jobId]
      return { updateQueueJobs: nextQueue }
    }),
  clearFinishedQueueJobs: () => {
    cancelPendingClearTimer()
    set((s) => {
      const nextQueue: Record<string, UpdateJobItem> = {}
      for (const [id, job] of Object.entries(s.updateQueueJobs)) {
        if (job.status === 'queued' || job.status === 'running') {
          nextQueue[id] = job
        }
      }
      const isEmpty = Object.keys(nextQueue).length === 0
      return {
        updateQueueJobs: nextQueue,
        pendingQueueClearOnExit: false,
        ...(isEmpty ? { queueCollapsed: false, queuePopoverOpen: false } : {}),
      }
    })
  },
  clearJobsByScope: (scope) => {
    cancelPendingClearTimer()
    set((s) => {
      const keep = (job: UpdateJobItem) => {
        if (job.status === 'queued' || job.status === 'running') return true
        if (scope === 'failed') return job.status !== 'failed'
        return false
      }
      const nextQueue: Record<string, UpdateJobItem> = {}
      for (const [id, job] of Object.entries(s.updateQueueJobs)) {
        if (keep(job)) nextQueue[id] = job
      }
      const nextFinished: Record<string, UpdateJobItem> = {}
      for (const [sk, job] of Object.entries(s.lastFinishedJobs)) {
        if (keep(job)) nextFinished[sk] = job
      }
      const isEmpty = Object.keys(nextQueue).length === 0
      return {
        updateQueueJobs: nextQueue,
        lastFinishedJobs: nextFinished,
        pendingQueueClearOnExit: false,
        ...(isEmpty ? { queueCollapsed: false, queuePopoverOpen: false } : {}),
      }
    })
  },
  upsertUpdateJob: (rawJob) =>
    set((s) => {
      if (!rawJob?.id || !rawJob.id.trim()) {
        return s
      }
      const existing = s.updateQueueJobs[rawJob.id]
      const cleanProgress = rawJob.progress
        ? { ...rawJob.progress, logChunk: undefined }
        : rawJob.progress
      const sanitized: UpdateJobItem = {
        ...rawJob,
        errorAction: rawJob.errorAction ?? existing?.errorAction ?? '',
        progress: cleanProgress,
        logChunk: undefined,
      }
      const job: UpdateJobItem = existing
        ? mergeMonotonicJob(existing, sanitized)
        : sanitized

      if (existing && isSameJobVisualState(existing, job)) {
        return s
      }

      const wasNonEmpty = Object.keys(s.updateQueueJobs).length > 0
      const isNewRunning =
        !existing && (job.status === 'queued' || job.status === 'running')
      if (isNewRunning) {
        cancelPendingClearTimer()
      }

      const nextQueue = { ...s.updateQueueJobs }
      for (const [oldId, oldJob] of Object.entries(nextQueue)) {
        if (
          oldId !== job.id &&
          oldJob.serviceKey === job.serviceKey &&
          (oldJob.status === 'failed' || oldJob.status === 'succeeded') &&
          (job.status === 'queued' ||
            job.status === 'running' ||
            (job.startedAt || 0) >= (oldJob.startedAt || 0))
        ) {
          delete nextQueue[oldId]
        }
      }
      nextQueue[job.id] = job

      if (job.status === 'succeeded' || job.status === 'failed') {
        // NOTE: 不为毫秒级“重试瞬间恰好并发回流旧终态”叠加额外时间戳状态机，避免前端任务队列卡死。
        const nextActive = { ...s.activeUpdateJobs }
        delete nextActive[job.serviceKey]
        return {
          activeUpdateJobs: nextActive,
          lastFinishedJobs: { ...s.lastFinishedJobs, [job.serviceKey]: job },
          updateQueueJobs: nextQueue,
        }
      }

      const nextFinished = { ...s.lastFinishedJobs }
      delete nextFinished[job.serviceKey]
      return {
        activeUpdateJobs: { ...s.activeUpdateJobs, [job.serviceKey]: job },
        lastFinishedJobs: nextFinished,
        updateQueueJobs: nextQueue,
        ...(isNewRunning
          ? {
              queueCollapsed: false,
              pendingQueueClearOnExit: false,
              ...(wasNonEmpty ? { queuePillPulseSeq: s.queuePillPulseSeq + 1 } : {}),
            }
          : {}),
      }
    }),
}))
