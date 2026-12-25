import { useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api, apiBase, type AuthStatus, type CheckProgress, type UpdateJobItem } from '../api/client'
import { emitJobLog, useUIStore } from '../store/ui'

function isAuthActive(st: AuthStatus): boolean {
  return (
    st.mode !== 'setup_required' &&
    st.mode !== 'host_login_required' &&
    (st.mode !== 'password' || st.authenticated)
  )
}

/** 全局订阅 SSE 实时检查与更新进度事件，并在连接异常中断时自动探测登录态或重连。 */
export function useEvents(enabled: boolean) {
  const qc = useQueryClient()
  const locale = useUIStore((s) => s.locale)
  const lastOverviewInvalidateRef = useRef<number>(0)
  const pendingTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  useEffect(() => {
    if (!enabled) return
    let disposed = false
    let es: EventSource | null = null
    let retryTimer: ReturnType<typeof setTimeout> | null = null
    let probingAuth = false
    let reconcilingJobs = false
    let pendingReconcile = false

    const invalidateAfterJobFinish = () => {
      qc.invalidateQueries({ queryKey: ['overview'] })
      qc.invalidateQueries({ queryKey: ['containers'] })
      qc.invalidateQueries({ queryKey: ['containers-fast'] })
      qc.invalidateQueries({ queryKey: ['containers-cached'] })
      qc.invalidateQueries({ queryKey: ['updates'] })
    }

    let pendingIncludeServerRunning = false
    const reconcileActiveUpdateJobs = async (includeServerRunning = false) => {
      if (disposed) return
      if (reconcilingJobs) {
        pendingReconcile = true
        pendingIncludeServerRunning = pendingIncludeServerRunning || includeServerRunning
        return
      }
      const st = useUIStore.getState()
      const pending = Object.values(st.activeUpdateJobs).filter((j) => Boolean(j.id))
      const hasQueuedJobs = Object.keys(st.updateQueueJobs).length > 0
      if (!includeServerRunning && pending.length === 0 && !hasQueuedJobs) return
      reconcilingJobs = true
      try {
        const res = await api.listUpdates()
        if (disposed) return
        const byId = new Map<string, UpdateJobItem>()
        for (const item of res.items ?? []) {
          byId.set(item.id, item)
          // 首次建连或语言切换时：恢复服务端仍在排队/运行中的任务，并同步队列中仍保留任务的本地化文案
          if (
            (includeServerRunning && (item.status === 'queued' || item.status === 'running')) ||
            Boolean(useUIStore.getState().updateQueueJobs[item.id])
          ) {
            useUIStore.getState().upsertUpdateJob(item)
          }
        }
        let anyFinished = false
        for (const cur of pending) {
          let latest = byId.get(cur.id)
          if (!latest) {
            try {
              latest = await api.getUpdateJob(cur.id)
            } catch {
              continue
            }
          }
          if (disposed || !latest) continue
          useUIStore.getState().upsertUpdateJob(latest)
          if (latest.status === 'succeeded' || latest.status === 'failed') {
            anyFinished = true
          }
        }
        if (anyFinished) {
          invalidateAfterJobFinish()
        }
      } catch {
        // 网络抖动时忽略，下次重连或切回前台再对账
      } finally {
        reconcilingJobs = false
        if (pendingReconcile && !disposed) {
          const nextInclude = pendingIncludeServerRunning
          pendingReconcile = false
          pendingIncludeServerRunning = false
          void reconcileActiveUpdateJobs(nextInclude)
        }
      }
    }

    const clearPendingTimer = () => {
      if (pendingTimerRef.current !== null) {
        clearTimeout(pendingTimerRef.current)
        pendingTimerRef.current = null
      }
    }

    const clearRetryTimer = () => {
      if (retryTimer !== null) {
        clearTimeout(retryTimer)
        retryTimer = null
      }
    }

    const throttledInvalidateOverview = () => {
      const now = Date.now()
      const elapsed = now - lastOverviewInvalidateRef.current
      if (elapsed >= 450) {
        clearPendingTimer()
        lastOverviewInvalidateRef.current = now
        qc.invalidateQueries({ queryKey: ['overview'] })
      } else if (pendingTimerRef.current === null) {
        pendingTimerRef.current = setTimeout(() => {
          pendingTimerRef.current = null
          lastOverviewInvalidateRef.current = Date.now()
          qc.invalidateQueries({ queryKey: ['overview'] })
        }, 450 - elapsed)
      }
    }

    const probeAuthOrReconnect = () => {
      if (disposed || probingAuth) return
      probingAuth = true
      clearRetryTimer()
      api
        .authStatus()
        .then((st) => {
          if (disposed) return
          qc.setQueryData<AuthStatus>(['authStatus'], st)
          if (!isAuthActive(st)) {
            es?.close()
            es = null
            return
          }
          if (!es || es.readyState === EventSource.CLOSED) {
            retryTimer = setTimeout(() => {
              if (!disposed) connect()
            }, 1500)
          }
        })
        .catch(() => {
          if (disposed) return
          // 后端重启/短暂不可达期间持续探测，恢复后立即同步最新登录态
          retryTimer = setTimeout(() => {
            if (!disposed) probeAuthOrReconnect()
          }, 2500)
        })
        .finally(() => {
          probingAuth = false
        })
    }

    const connect = () => {
      if (disposed) return
      es?.close()
      const next = new EventSource(`${apiBase()}/events?lang=${encodeURIComponent(locale)}`)
      es = next

      next.onopen = () => {
        if (disposed) return
        void reconcileActiveUpdateJobs(true)
      }

      next.addEventListener('progress', (ev) => {
        try {
          const p = JSON.parse((ev as MessageEvent).data) as CheckProgress
          useUIStore.getState().setLiveProgress(p)
          if (!p.running && p.phase === 'done') {
            clearPendingTimer()
            lastOverviewInvalidateRef.current = Date.now()
            qc.invalidateQueries({ queryKey: ['overview'] })
            qc.invalidateQueries({ queryKey: ['hosts'] })
            qc.invalidateQueries({ queryKey: ['containers'] })
            qc.invalidateQueries({ queryKey: ['containers-fast'] })
            qc.invalidateQueries({ queryKey: ['containers-cached'] })
            qc.invalidateQueries({ queryKey: ['check-runs'] })
          } else if (p.running) {
            throttledInvalidateOverview()
          }
        } catch {
          // ignore malformed event
        }
      })

      next.addEventListener('update_job', (ev) => {
        try {
          const job = JSON.parse((ev as MessageEvent).data) as UpdateJobItem
          const chunk = job.logChunk ?? job.progress?.logChunk
          if (chunk) {
            emitJobLog(job.id, chunk, job.logOffset)
          }
          useUIStore.getState().upsertUpdateJob(job)
          if (job.status === 'succeeded' || job.status === 'failed') {
            invalidateAfterJobFinish()
          }
        } catch {
          // ignore malformed event
        }
      })

      next.onerror = () => {
        if (disposed) return
        probeAuthOrReconnect()
      }
    }

    connect()

    const onVisibilityChange = () => {
      if (!disposed && document.visibilityState === 'visible') {
        void reconcileActiveUpdateJobs()
      }
    }
    document.addEventListener('visibilitychange', onVisibilityChange)

    return () => {
      disposed = true
      document.removeEventListener('visibilitychange', onVisibilityChange)
      clearPendingTimer()
      clearRetryTimer()
      es?.close()
      es = null
    }
  }, [enabled, locale, qc])
}
