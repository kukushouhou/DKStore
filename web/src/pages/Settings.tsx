import { type CSSProperties, useCallback, useEffect, useId, useRef, useState } from 'react'
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Flex,
  Input,
  Row,
  Segmented,
  Space,
  Tag,
  Tooltip,
  Typography,
  Upload,
  message,
  theme,
} from 'antd'
import {
  CheckOutlined,
  CloudSyncOutlined,
  DeleteOutlined,
  DownOutlined,
  EditOutlined,
  GithubOutlined,
  GlobalOutlined,
  KeyOutlined,
  PlusOutlined,
  ReloadOutlined,
  SafetyOutlined,
  SyncOutlined,
  UploadOutlined,
} from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiError,
  api,
  resolveSelfUpdateChannelUrl,
  showApiError,
  type RegistryCred,
  type SelfUpdateConfig,
  type SelfUpdateJob,
} from '../api/client'
import MarkdownNotes from '../components/MarkdownNotes'
import NotificationChannelsCard from '../components/NotificationChannelsCard'
import RegistryCredentialModal, {
  classifyCredentialScopeKind,
  formatCredentialScopeDisplay,
  renderSlashBreakablePath,
} from '../components/RegistryCredentialModal'
import SelfUpdateSourceFields from '../components/SelfUpdateSourceFields'
import { useI18n } from '../i18n'
import { useUIStore, type Locale, type ThemeMode } from '../store/ui'

export default function SettingsPage() {
  const { modal } = App.useApp()
  const { locale, setLocale, t } = useI18n()
  const { token } = theme.useToken()
  const { themeMode, setThemeMode } = useUIStore()
  const qc = useQueryClient()

  const settingsQuery = useQuery({ queryKey: ['settings'], queryFn: api.getSettings })
  const credsQuery = useQuery({ queryKey: ['regCreds'], queryFn: api.listRegCreds })
  const authQuery = useQuery({ queryKey: ['authStatus'], queryFn: api.authStatus })
  const healthQuery = useQuery({
    queryKey: ['health'],
    queryFn: api.health,
    staleTime: 5 * 60 * 1000,
  })
  const selfUpdateQuery = useQuery({
    queryKey: ['selfUpdate', locale],
    queryFn: () => api.selfUpdateStatus(false),
  })

  const [suCfgDraft, setSuCfg] = useState<SelfUpdateConfig | null>(null)
  const suCfg: SelfUpdateConfig = suCfgDraft ??
    selfUpdateQuery.data?.config ?? {
      policy: 'auto',
      repo: 'kukushouhou/DKStore',
      channel: 'github',
      customHost: '',
      customMode: 'prefix',
    }
  const [savingSuCfg, setSavingSuCfg] = useState(false)
  const [recheckingSu, setRecheckingSu] = useState(false)
  const [uploadingPkg, setUploadingPkg] = useState(false)
  const [showNotes, setShowNotes] = useState(false)
  const [showSuSettings, setShowSuSettings] = useState(false)
  const [safetyModalOpen, setSafetyModalOpen] = useState(false)
  const [localJob, setLocalJob] = useState<SelfUpdateJob | null>(null)
  const [localSucceeded, setLocalSucceeded] = useState(false)
  const activeJob = localJob ?? selfUpdateQuery.data?.job ?? null

  const glowFilterId = `dk-su-glow-${useId().replace(/:/g, '')}`
  const suCardWrapRef = useRef<HTMLDivElement | null>(null)
  const railPathRef = useRef<SVGPathElement | null>(null)
  const trackPathRef = useRef<SVGPathElement | null>(null)
  const orbitPathRef = useRef<SVGPathElement | null>(null)
  const perimeterRef = useRef<number>(0)

  const syncBorderStroke = useCallback(() => {
    const L = perimeterRef.current
    const rail = railPathRef.current
    const track = trackPathRef.current
    const orbit = orbitPathRef.current
    if (!L || !rail || !track || !orbit) return

    const mode: 'idle' | 'running' | 'restarting' | 'succeeded' | 'failed' = localSucceeded
      ? 'succeeded'
      : activeJob?.state === 'restarting'
        ? 'restarting'
        : activeJob?.state === 'running'
          ? 'running'
          : activeJob?.state === 'failed'
            ? 'failed'
            : 'idle'

    if (mode === 'idle') {
      rail.setAttribute('opacity', '0')
      track.setAttribute('opacity', '0')
      orbit.setAttribute('opacity', '0')
      return
    }

    const strokeColor =
      mode === 'failed'
        ? token.colorError
        : mode === 'succeeded'
          ? token.colorSuccess
          : token.colorPrimary

    const pct =
      mode === 'succeeded' || mode === 'restarting'
        ? 100
        : mode === 'failed'
          ? activeJob && activeJob.percent > 0
            ? Math.max(12, Math.min(100, activeJob.percent))
            : 100
          : Math.max(4, Math.min(99, activeJob?.percent || 5))

    rail.setAttribute('stroke', strokeColor)
    rail.setAttribute('opacity', mode === 'failed' ? '0.18' : '0.16')

    track.setAttribute('stroke', strokeColor)
    track.setAttribute('stroke-dasharray', `${L}`)
    track.setAttribute('stroke-dashoffset', `${L * (1 - pct / 100)}`)
    track.setAttribute('opacity', mode === 'restarting' ? '0.38' : '1')

    if (mode === 'restarting') {
      const seg = Math.max(64, L * 0.18)
      orbit.setAttribute('stroke', token.colorPrimary)
      orbit.setAttribute('stroke-dasharray', `${seg} ${Math.max(0, L - seg)}`)
      orbit.setAttribute('opacity', '1')
    } else {
      orbit.setAttribute('opacity', '0')
    }
  }, [activeJob, localSucceeded, token.colorError, token.colorPrimary, token.colorSuccess])

  const syncBorderStrokeRef = useRef(syncBorderStroke)
  useEffect(() => {
    syncBorderStrokeRef.current = syncBorderStroke
    syncBorderStroke()
  }, [syncBorderStroke])

  useEffect(() => {
    const wrap = suCardWrapRef.current
    if (!wrap) return

    const updateGeometry = () => {
      const rect = wrap.getBoundingClientRect()
      const W = rect.width
      const H = rect.height
      if (W <= 4 || H <= 4) return

      const s = 0.5
      const r = Math.max(1, token.borderRadiusLG - 0.5)
      const x0 = s
      const y0 = s
      const x1 = W - s
      const y1 = H - s
      const cr = Math.min(r, (x1 - x0) / 2, (y1 - y0) / 2)

      const d = [
        `M ${x0 + cr} ${y0}`,
        `L ${x1 - cr} ${y0}`,
        `A ${cr} ${cr} 0 0 1 ${x1} ${y0 + cr}`,
        `L ${x1} ${y1 - cr}`,
        `A ${cr} ${cr} 0 0 1 ${x1 - cr} ${y1}`,
        `L ${x0 + cr} ${y1}`,
        `A ${cr} ${cr} 0 0 1 ${x0} ${y1 - cr}`,
        `L ${x0} ${y0 + cr}`,
        `A ${cr} ${cr} 0 0 1 ${x0 + cr} ${y0}`,
        'Z',
      ].join(' ')

      railPathRef.current?.setAttribute('d', d)
      trackPathRef.current?.setAttribute('d', d)
      orbitPathRef.current?.setAttribute('d', d)

      const len =
        trackPathRef.current?.getTotalLength() ||
        2 * (x1 - x0 - 2 * cr) + 2 * (y1 - y0 - 2 * cr) + 2 * Math.PI * cr
      perimeterRef.current = len
      syncBorderStrokeRef.current()
    }

    updateGeometry()
    const ro = new ResizeObserver(updateGeometry)
    ro.observe(wrap)
    return () => ro.disconnect()
  }, [token.borderRadiusLG])

  useEffect(() => {
    if (localSucceeded || activeJob?.state !== 'restarting') {
      return
    }
    let rafId = 0
    let offset = 0
    const tick = () => {
      const L = perimeterRef.current
      if (L > 0 && orbitPathRef.current) {
        offset = (offset - L * 0.009) % L
        orbitPathRef.current.setAttribute('stroke-dashoffset', `${offset}`)
      }
      rafId = requestAnimationFrame(tick)
    }
    rafId = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(rafId)
  }, [activeJob?.state, localSucceeded])

  const activeJobRef = useRef(activeJob)
  activeJobRef.current = activeJob
  const sawRestartDisconnectRef = useRef(false)
  const pollErrCountRef = useRef(0)

  useEffect(() => {
    const jobState = activeJob?.state
    if (localSucceeded || uploadingPkg || (jobState !== 'running' && jobState !== 'restarting')) {
      sawRestartDisconnectRef.current = false
      pollErrCountRef.current = 0
      return
    }
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const beforeVersion = selfUpdateQuery.data?.currentVersion || healthQuery.data?.version || ''
    const beforeCommit = healthQuery.data?.commit || ''
    const beforeRolledBackVer = selfUpdateQuery.data?.rolledBackVersion || ''
    const beforeRolledBackErr = selfUpdateQuery.data?.rolledBackError || ''

    const hasFreshRollback = (st: { rolledBackVersion?: string; rolledBackError?: string }) => {
      const nextVer = st.rolledBackVersion || ''
      const nextErr = st.rolledBackError || ''
      if (!nextVer && !nextErr) return false
      return (
        nextVer !== beforeRolledBackVer ||
        nextErr !== beforeRolledBackErr ||
        sawRestartDisconnectRef.current
      )
    }

    // NOTE: 重启轮询保持简洁判断，不为“进度>=85%恰好断网且后台同时失败”的双重巧合叠加复杂状态机（刷新页面即可同步真实状态）。
    const pollRunning = async () => {
      try {
        const st = await api.selfUpdateStatus(false)
        if (cancelled) return
        pollErrCountRef.current = 0
        if (st.job) {
          setLocalJob(st.job)
          if (st.job.state === 'running') {
            timer = setTimeout(pollRunning, 550)
          }
        } else {
          // 后端已快速完成重启且不再持有内存 job：收敛退出轮询并核验最终状态
          if (hasFreshRollback(st)) {
            setLocalJob(null)
            qc.setQueryData(['selfUpdate', locale], st)
            return
          }
          const verChanged = Boolean(beforeVersion && st.currentVersion && st.currentVersion !== beforeVersion)
          if (verChanged || sawRestartDisconnectRef.current) {
            setLocalSucceeded(true)
            message.success(t.selfUpdate.upgradedReloading)
            setTimeout(() => window.location.reload(), 650)
          } else {
            setLocalJob(null)
            qc.setQueryData(['selfUpdate', locale], st)
          }
        }
      } catch (err) {
        if (cancelled) return
        // 登录失效不误判为进程重启
        if (err && typeof err === 'object' && 'status' in err && (err as { status: number }).status === 401) {
          return
        }
        pollErrCountRef.current += 1
        const curJob = activeJobRef.current
        const curPhase = curJob?.phase || ''
        const likelyInstalling =
          curPhase === 'installing' || curPhase === 'restarting' || (curJob?.percent ?? 0) >= 85
        if (!likelyInstalling) {
          if (pollErrCountRef.current < 10) {
            timer = setTimeout(pollRunning, 750)
          } else {
            // 连续轮询超时收敛状态，避免升级动画永久卡死
            setLocalJob(null)
            void qc.invalidateQueries({ queryKey: ['selfUpdate'] })
            showApiError(err)
          }
          return
        }
        sawRestartDisconnectRef.current = true
        setLocalJob((prev) => {
          const base = prev ?? curJob
          return base ? { ...base, state: 'restarting', phase: 'restarting', percent: 100 } : null
        })
      }
    }

    const pollRestarting = async (attempt: number) => {
      try {
        const h = await api.health()
        if (cancelled) return
        if (h.status === 'ok') {
          const verChanged = Boolean(beforeVersion && h.version && h.version !== beforeVersion)
          const commitChanged = Boolean(beforeCommit && h.commit && h.commit !== beforeCommit)
          let jobIdleAfterRestart = false
          let probeFailed = false
          if (!verChanged && !commitChanged && !sawRestartDisconnectRef.current && attempt >= 2) {
            try {
              const su = await api.selfUpdateStatus(false)
              if (cancelled) return
              if (su.job?.state === 'failed' || su.job?.state === 'running') {
                setLocalJob(su.job)
                qc.setQueryData(['selfUpdate', locale], su)
                return
              }
              jobIdleAfterRestart = !su.job || su.job.state === 'succeeded'
            } catch {
              sawRestartDisconnectRef.current = true
              probeFailed = true
            }
          }
          if (!probeFailed && (verChanged || commitChanged || sawRestartDisconnectRef.current || jobIdleAfterRestart)) {
            try {
              const su = await api.selfUpdateStatus(false)
              if (cancelled) return
              if (hasFreshRollback(su)) {
                setLocalJob(null)
                qc.setQueryData(['selfUpdate', locale], su)
                return
              }
              if (su.job?.state === 'failed' || su.job?.state === 'running') {
                setLocalJob(su.job)
                qc.setQueryData(['selfUpdate', locale], su)
                return
              }
            } catch {
              // ignore status check error during reload
            }
            setLocalSucceeded(true)
            message.success(t.selfUpdate.upgradedReloading)
            setTimeout(() => window.location.reload(), 650)
            return
          }
        }
      } catch {
        // 切换瞬间连接重置属正常现象，标记已发生真实断连并继续轮询
        sawRestartDisconnectRef.current = true
      }
      if (!cancelled && attempt < 45) {
        timer = setTimeout(() => void pollRestarting(attempt + 1), 650)
      } else if (!cancelled) {
        // 轮询达上限后收敛退出动画并回刷最新状态
        setLocalJob(null)
        void qc.invalidateQueries({ queryKey: ['selfUpdate'] })
        void qc.invalidateQueries({ queryKey: ['health'] })
      }
    }

    if (jobState === 'running') {
      timer = setTimeout(pollRunning, 550)
    } else if (jobState === 'restarting') {
      timer = setTimeout(() => void pollRestarting(0), 950)
    }

    return () => {
      cancelled = true
      if (timer) clearTimeout(timer)
    }
  }, [
    activeJob?.state,
    healthQuery.data?.commit,
    healthQuery.data?.version,
    localSucceeded,
    locale,
    qc,
    selfUpdateQuery.data?.currentVersion,
    selfUpdateQuery.data?.rolledBackError,
    selfUpdateQuery.data?.rolledBackVersion,
    t.selfUpdate.upgradedReloading,
    uploadingPkg,
  ])

  const [credModalOpen, setCredModalOpen] = useState(false)
  const [editingCred, setEditingCred] = useState<RegistryCred | null>(null)
  const [oldPw, setOldPw] = useState('')
  const [newPw, setNewPw] = useState('')
  const [confirmPw, setConfirmPw] = useState('')
  const [updatingPw, setUpdatingPw] = useState(false)
  const updatingPwRef = useRef(false)
  const isPasswordSet = authQuery.data?.passwordSet !== false

  const onUpdatePw = async () => {
    if (updatingPwRef.current) return
    if (isPasswordSet && (!oldPw || !newPw)) {
      message.error(t.settings.pwRequired)
      return
    }
    if (!isPasswordSet && !newPw) {
      message.error(t.settings.newPwRequired)
      return
    }
    if ([...newPw].length < 6) {
      message.error(t.settings.pwTooShort)
      return
    }
    if (newPw !== confirmPw) {
      message.error(t.settings.pwMismatch)
      return
    }
    updatingPwRef.current = true
    setUpdatingPw(true)
    try {
      await api.setPassword(isPasswordSet ? oldPw : '', newPw)
      setOldPw('')
      setNewPw('')
      setConfirmPw('')
      void qc.invalidateQueries({ queryKey: ['authStatus'] })
      message.success(isPasswordSet ? t.settings.pwUpdated : t.settings.pwSetMsg)
    } catch (e) {
      showApiError(e)
    } finally {
      updatingPwRef.current = false
      setUpdatingPw(false)
    }
  }

  const switchLang = async (next: Locale) => {
    // NOTE: 前端语言切换立即生效，后端同步失败不强行打回前端语言。
    const prevSettings = settingsQuery.data
    setLocale(next)
    void qc.invalidateQueries({ queryKey: ['authStatus'] })
    if (prevSettings) {
      const updated = { ...prevSettings, locale: next }
      qc.setQueryData(['settings'], updated)
      try {
        await api.saveSettings(updated)
      } catch {
        // ignore transient backend sync failure
      }
    }
  }

  const onRefreshSelfUpdate = async () => {
    setRecheckingSu(true)
    try {
      const fresh = await api.selfUpdateStatus(true)
      qc.setQueryData(['selfUpdate', locale], fresh)
    } catch (e) {
      showApiError(e)
    } finally {
      setRecheckingSu(false)
    }
  }

  const onSaveSelfUpdateCfg = async () => {
    setSavingSuCfg(true)
    try {
      const res = await api.saveSelfUpdateConfig(suCfg)
      setSuCfg(res.config)
      qc.setQueryData(['selfUpdate', locale], (prev: typeof selfUpdateQuery.data) =>
        prev ? { ...prev, config: res.config } : prev,
      )
      setShowSuSettings(false)
      message.success(t.selfUpdate.savedMsg)
      const fresh = await api.selfUpdateStatus(true)
      qc.setQueryData(['selfUpdate', locale], fresh)
    } catch (e) {
      showApiError(e)
    } finally {
      setSavingSuCfg(false)
    }
  }

  const confirmForceSelfUpdate = (onForce: () => void) => {
    const inst = modal.confirm({
      title: t.selfUpdate.busyTasksConfirmTitle,
      content: t.selfUpdate.busyTasksConfirmDesc,
      footer: () => (
        <Flex justify="space-between" align="center" style={{ marginTop: 18 }}>
          <Button
            danger
            onClick={() => {
              inst.destroy()
              onForce()
            }}
          >
            {t.selfUpdate.busyTasksForceBtn}
          </Button>
          <Button
            type="primary"
            autoFocus
            onClick={() => {
              inst.destroy()
            }}
          >
            {t.selfUpdate.busyTasksNotNowBtn}
          </Button>
        </Flex>
      ),
    })
  }

  const onApplyOnline = async (force = false) => {
    try {
      const res = await api.applySelfUpdate(force)
      setLocalSucceeded(false)
      setLocalJob(res.job)
    } catch (e) {
      if (!force && e instanceof ApiError && e.code === 'busy_tasks') {
        confirmForceSelfUpdate(() => {
          void onApplyOnline(true)
        })
        return
      }
      showApiError(e)
    }
  }

  const onUploadPackage = async (file: File, force = false) => {
    setUploadingPkg(true)
    setLocalSucceeded(false)
    setLocalJob({
      state: 'running',
      phase: 'verifying',
      percent: 45,
      downloadedBytes: 0,
      totalBytes: file.size,
      updatedAt: Math.floor(Date.now() / 1000),
    })
    try {
      const res = await api.uploadSelfUpdate(file, force)
      setLocalJob(res.job)
    } catch (e) {
      if (!force && e instanceof ApiError && e.code === 'busy_tasks') {
        setLocalJob(null)
        confirmForceSelfUpdate(() => {
          void onUploadPackage(file, true)
        })
        return
      }
      setLocalJob(null)
      showApiError(e)
    } finally {
      setUploadingPkg(false)
    }
  }

  const isUpgrading =
    localSucceeded || activeJob?.state === 'running' || activeJob?.state === 'restarting'
  const isCheckingSu = recheckingSu || (!selfUpdateQuery.data && selfUpdateQuery.isFetching)
  const hasSuUpdate = Boolean(selfUpdateQuery.data?.hasUpdate)
  const curVersionText = localSucceeded
    ? activeJob?.targetVersion ||
      selfUpdateQuery.data?.latestVersion ||
      selfUpdateQuery.data?.currentVersion ||
      '-'
    : selfUpdateQuery.data?.currentVersion || healthQuery.data?.version || '-'
  const targetVersionText =
    activeJob?.targetVersion || selfUpdateQuery.data?.latestVersion || curVersionText
  const effectivePkgBytes =
    activeJob?.totalBytes && activeJob.totalBytes > 0
      ? activeJob.totalBytes
      : (selfUpdateQuery.data?.assetSize ?? 0)

  const savedSuCfg = selfUpdateQuery.data?.config ?? suCfg
  const savedPolLabel =
    savedSuCfg.policy === 'notify'
      ? t.selfUpdate.policyNotify
      : savedSuCfg.policy === 'manual'
        ? t.selfUpdate.policyManual
        : t.selfUpdate.policyAuto
  const hasOfficialMirror = Boolean(selfUpdateQuery.data?.officialMirror?.trim())
  const defaultRepoName = selfUpdateQuery.data?.defaultRepo || 'kukushouhou/DKStore'
  const isOfficialSavedRepo =
    (savedSuCfg.repo || defaultRepoName).trim().replace(/^\/+|\/+$/g, '').toLowerCase() ===
    defaultRepoName.toLowerCase()
  const effectiveSavedChannel =
    (!hasOfficialMirror || !isOfficialSavedRepo) && savedSuCfg.channel === 'mirror'
      ? 'github'
      : savedSuCfg.channel
  const savedChannelLabel =
    effectiveSavedChannel === 'mirror'
      ? t.selfUpdate.optMirror
      : effectiveSavedChannel === 'custom'
        ? t.selfUpdate.optCustom
        : t.selfUpdate.optGitHub
  const savedChannelHref = resolveSelfUpdateChannelUrl({
    channel: effectiveSavedChannel,
    repo: savedSuCfg.repo || defaultRepoName,
    defaultRepo: defaultRepoName,
    officialMirror: selfUpdateQuery.data?.officialMirror || '',
    customHost: savedSuCfg.customHost || '',
    customMode: savedSuCfg.customMode === 'host' ? 'host' : 'prefix',
  })

  const renderNotesLink = (isCurrentVer = false) => {
    if (selfUpdateQuery.data?.releaseNotes) {
      return (
        <Typography.Link
          onClick={() => setShowNotes((v) => !v)}
          style={{ fontSize: token.fontSizeSM, whiteSpace: 'nowrap' }}
        >
          {showNotes
            ? t.selfUpdate.notesCollapse
            : isCurrentVer
              ? t.selfUpdate.notesCurrentToggle
              : t.selfUpdate.notesToggle}
        </Typography.Link>
      )
    }
    if (selfUpdateQuery.data?.releaseUrl) {
      return (
        <Typography.Link
          href={selfUpdateQuery.data.releaseUrl}
          target="_blank"
          rel="noreferrer"
          style={{ fontSize: token.fontSizeSM, whiteSpace: 'nowrap' }}
        >
          <GithubOutlined style={{ marginRight: 4 }} />
          {t.settings.viewReleaseBtn}
        </Typography.Link>
      )
    }
    return null
  }

  const renderSuRightAction = () => {
    if (localSucceeded) {
      return (
        <Space size={6} style={{ color: token.colorSuccess, fontSize: token.fontSizeSM, fontWeight: 500 }}>
          <CheckOutlined />
          <span>{t.selfUpdate.upgradedReloading}</span>
        </Space>
      )
    }

    if (activeJob?.state === 'running' || activeJob?.state === 'restarting') {
      let label = t.selfUpdate.phaseDownloadingShort
      let detail = `${activeJob.percent}%`
      if (activeJob.state === 'restarting' || activeJob.phase === 'restarting') {
        label = t.selfUpdate.phaseRestarting
        detail = '100%'
      } else if (activeJob.phase === 'installing') {
        label = t.selfUpdate.phaseInstalling
      } else if (activeJob.phase === 'verifying') {
        label = t.selfUpdate.phaseVerifying
      } else if (activeJob.totalBytes > 0) {
        const dlMB = (activeJob.downloadedBytes / (1024 * 1024)).toFixed(1)
        const totMB = (activeJob.totalBytes / (1024 * 1024)).toFixed(1)
        detail = `${dlMB} / ${totMB} MB · ${activeJob.percent}%`
      } else {
        label = t.selfUpdate.phaseDownloading
      }

      return (
        <Space size={8} align="center" style={{ fontSize: token.fontSizeSM }}>
          <SyncOutlined spin style={{ color: token.colorPrimary }} />
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {label}
          </Typography.Text>
          <Typography.Text
            strong
            style={{
              fontFamily: token.fontFamilyCode,
              fontVariantNumeric: 'tabular-nums',
              fontSize: token.fontSizeSM,
            }}
          >
            {detail}
          </Typography.Text>
        </Space>
      )
    }

    if (hasSuUpdate) {
      return (
        <Button type="primary" onClick={() => void onApplyOnline(false)}>
          {activeJob?.state === 'failed' ? t.selfUpdate.retryUpdateBtn : t.selfUpdate.updateNowBtn}
        </Button>
      )
    }

    return null
  }

  const suRightNode = renderSuRightAction()

  return (
    <Space orientation="vertical" size="large" style={{ width: '100%' }}>
      <Typography.Title level={3} style={{ margin: 0 }}>
        {t.settings.title}
      </Typography.Title>

      <div ref={suCardWrapRef} style={{ position: 'relative' }}>
        <svg
          aria-hidden="true"
          style={{
            position: 'absolute',
            inset: 0,
            width: '100%',
            height: '100%',
            pointerEvents: 'none',
            overflow: 'visible',
            zIndex: 2,
          }}
        >
          <defs>
            <filter id={glowFilterId} x="-10%" y="-10%" width="120%" height="120%">
              <feGaussianBlur stdDeviation="1.8" result="blur" />
              <feMerge>
                <feMergeNode in="blur" />
                <feMergeNode in="SourceGraphic" />
              </feMerge>
            </filter>
          </defs>
          <path ref={railPathRef} fill="none" strokeWidth={2} opacity={0} />
          <path
            ref={trackPathRef}
            fill="none"
            strokeWidth={2.5}
            strokeLinecap="round"
            filter={`url(#${glowFilterId})`}
            opacity={0}
            style={{ transition: 'stroke-dashoffset 0.2s ease-out, stroke 0.22s ease, opacity 0.2s ease' }}
          />
          <path
            ref={orbitPathRef}
            fill="none"
            strokeWidth={2.5}
            strokeLinecap="round"
            opacity={0}
          />
        </svg>

        <Card
          title={
            <Space size={8}>
              <CloudSyncOutlined />
              <span>{t.selfUpdate.cardTitle}</span>
            </Space>
          }
          extra={
            <Space size={4}>
              <Tooltip title={t.selfUpdate.checkBtnTip}>
                <Button
                  type="text"
                  size="small"
                  icon={<ReloadOutlined spin={recheckingSu || selfUpdateQuery.isFetching} />}
                  disabled={isUpgrading}
                  onClick={onRefreshSelfUpdate}
                  style={{ color: token.colorTextSecondary }}
                />
              </Tooltip>
              <Button
                type="text"
                size="small"
                onClick={() => {
                  if (showSuSettings && selfUpdateQuery.data?.config) {
                    setSuCfg(selfUpdateQuery.data.config)
                  }
                  setShowSuSettings((v) => !v)
                }}
                style={{
                  color: showSuSettings ? token.colorPrimary : token.colorTextSecondary,
                  background: showSuSettings ? token.colorFillSecondary : undefined,
                  fontWeight: 500,
                }}
              >
                <Space size={4}>
                  <span>{t.selfUpdate.settingsToggle}</span>
                  <DownOutlined
                    style={{
                      fontSize: 10,
                      transition: 'transform 0.2s ease',
                      transform: showSuSettings ? 'rotate(180deg)' : 'none',
                    }}
                  />
                </Space>
              </Button>
            </Space>
          }
        >
          <div
            className="dk-su-card-body"
            style={{ '--dk-su-split': token.colorSplit } as CSSProperties}
          >
            <Space orientation="vertical" size={14} style={{ width: '100%' }}>
              {(selfUpdateQuery.data?.rolledBackVersion ||
                selfUpdateQuery.data?.rolledBackError) && (
                <Alert
                  type="warning"
                  showIcon
                  title={
                    selfUpdateQuery.data.rolledBackVersion
                      ? t.selfUpdate.rolledBackSkipMsg.replace(
                          '{ver}',
                          selfUpdateQuery.data.rolledBackVersion,
                        )
                      : selfUpdateQuery.data.rolledBackError
                  }
                />
              )}

              <Flex align="center" justify="space-between" wrap gap={16}>
                <div className="dk-su-metrics" style={{ flex: 1, minWidth: 0 }}>
                  {/* 列 1：当前版本 */}
                  <div className="dk-su-metric-col">
                    <div
                      style={{
                        fontSize: token.fontSizeSM,
                        color: token.colorTextSecondary,
                        marginBottom: 2,
                      }}
                    >
                      {t.settings.curVersionLabel}
                    </div>
                    <div
                      style={{
                        fontFamily: token.fontFamilyCode,
                        fontSize: token.fontSize,
                        fontWeight: 600,
                        color: token.colorText,
                        wordBreak: 'break-all',
                      }}
                    >
                      {curVersionText}
                    </div>
                  </div>

                  {/* 列 2：版本状态 / 可更新至 */}
                  <div className="dk-su-metric-col">
                    {isCheckingSu && !isUpgrading ? (
                      <>
                        <div
                          style={{
                            fontSize: token.fontSizeSM,
                            color: token.colorTextSecondary,
                            marginBottom: 2,
                          }}
                        >
                          {t.selfUpdate.colStatus}
                        </div>
                        <div style={{ fontSize: token.fontSize, color: token.colorTextSecondary }}>
                          {t.selfUpdate.statusChecking}
                        </div>
                      </>
                    ) : localSucceeded || (!hasSuUpdate && !isUpgrading) ? (
                      <>
                        <div
                          style={{
                            fontSize: token.fontSizeSM,
                            color: token.colorTextSecondary,
                            marginBottom: 2,
                          }}
                        >
                          {t.selfUpdate.colStatus}
                        </div>
                        {!localSucceeded && selfUpdateQuery.data?.checkError ? (
                          <Tooltip title={selfUpdateQuery.data.checkError}>
                            <span
                              style={{
                                fontSize: token.fontSize,
                                fontWeight: 500,
                                color: token.colorWarning,
                                cursor: 'help',
                              }}
                            >
                              {t.selfUpdate.statusCheckFailed}
                            </span>
                          </Tooltip>
                        ) : (
                          <Flex align="center" wrap gap={10}>
                            <span
                              style={{
                                fontSize: token.fontSize,
                                fontWeight: 500,
                                color: token.colorSuccess,
                              }}
                            >
                              {t.selfUpdate.statusUpToDate}
                            </span>
                            {renderNotesLink(true)}
                          </Flex>
                        )}
                      </>
                    ) : (
                      <>
                        <Flex
                          align="center"
                          gap={8}
                          style={{
                            fontSize: token.fontSizeSM,
                            color: token.colorTextSecondary,
                            marginBottom: 2,
                          }}
                        >
                          <span>
                            {isUpgrading ? t.selfUpdate.colUpgrading : t.selfUpdate.colAvailable}
                          </span>
                          {effectivePkgBytes > 0 && (
                            <span style={{ fontFamily: token.fontFamilyCode }}>
                              {(effectivePkgBytes / (1024 * 1024)).toFixed(1)} MB
                            </span>
                          )}
                        </Flex>
                        <Flex align="center" wrap gap={10}>
                          <span
                            style={{
                              fontFamily: token.fontFamilyCode,
                              fontSize: token.fontSize,
                              fontWeight: 600,
                              color: token.colorPrimary,
                              wordBreak: 'break-all',
                            }}
                          >
                            {targetVersionText}
                          </span>
                          {renderNotesLink(false)}
                        </Flex>
                      </>
                    )}
                  </div>

                  {/* 列 3：更新策略 */}
                  <div className="dk-su-metric-col">
                    <div
                      style={{
                        fontSize: token.fontSizeSM,
                        color: token.colorTextSecondary,
                        marginBottom: 2,
                      }}
                    >
                      {t.selfUpdate.colPolicy}
                    </div>
                    <div style={{ fontSize: token.fontSize, color: token.colorText }}>
                      <span>{savedPolLabel}</span>
                      <span
                        style={{
                          fontSize: token.fontSizeSM,
                          color: token.colorTextSecondary,
                          margin: '0 4px 0 6px',
                        }}
                      >
                        ·
                      </span>
                      <Tooltip
                        title={savedChannelHref}
                        styles={{ root: { maxWidth: 'none' }, container: { whiteSpace: 'nowrap' } }}
                      >
                        <Typography.Link
                          href={savedChannelHref}
                          target="_blank"
                          rel="noopener noreferrer"
                          style={{ fontSize: token.fontSizeSM, whiteSpace: 'nowrap' }}
                        >
                          {savedChannelLabel} ↗
                        </Typography.Link>
                      </Tooltip>
                    </div>
                  </div>
                </div>

                {suRightNode && <div style={{ flexShrink: 0 }}>{suRightNode}</div>}
              </Flex>

              {activeJob?.state === 'failed' && activeJob.error && (
                <div
                  style={{
                    padding: '8px 12px',
                    borderRadius: token.borderRadius,
                    background: token.colorErrorBg,
                    border: `1px solid ${token.colorErrorBorder}`,
                    color: token.colorError,
                    fontSize: token.fontSizeSM,
                    lineHeight: 1.5,
                    wordBreak: 'break-word',
                  }}
                >
                  {activeJob.error}
                </div>
              )}

              {showNotes && selfUpdateQuery.data?.releaseNotes && !isCheckingSu && (
                <MarkdownNotes content={selfUpdateQuery.data.releaseNotes} maxHeight={240} />
              )}

              {showSuSettings && (
                <div
                  style={{
                    paddingTop: 14,
                    borderTop: `1px solid ${token.colorSplit}`,
                  }}
                >
                  <SelfUpdateSourceFields
                    layout="horizontal"
                    value={suCfg}
                    onChange={setSuCfg}
                    defaultRepo={selfUpdateQuery.data?.defaultRepo}
                    officialMirror={selfUpdateQuery.data?.officialMirror}
                    presetMirrors={selfUpdateQuery.data?.presetMirrors}
                    onSave={onSaveSelfUpdateCfg}
                    saving={savingSuCfg}
                    safetyModalOpen={safetyModalOpen}
                    onSafetyModalChange={setSafetyModalOpen}
                    showInlineSafetyLink
                    extraRightAction={
                      <Upload
                        showUploadList={false}
                        disabled={isUpgrading || uploadingPkg}
                        beforeUpload={(file) => {
                          if (isUpgrading || uploadingPkg) return false
                          void onUploadPackage(file)
                          return false
                        }}
                      >
                        <Button
                          icon={<UploadOutlined />}
                          loading={uploadingPkg}
                          disabled={isUpgrading}
                        >
                          {t.selfUpdate.uploadOfflineBtn}
                        </Button>
                      </Upload>
                    }
                  />
                </div>
              )}
            </Space>
          </div>
        </Card>
      </div>

      <Card
        title={
          <Space size={8}>
            <GlobalOutlined />
            <span>{t.settings.appearanceAndLang}</span>
          </Space>
        }
      >
        <Space orientation="vertical" size="middle">
          <Space wrap>
            <Typography.Text style={{ minWidth: 200, display: 'inline-block' }}>
              {t.settings.language}
            </Typography.Text>
            <Segmented
              value={locale}
              onChange={(v) => switchLang(v as Locale)}
              options={[
                { label: '简体中文 (zh-CN)', value: 'zh-CN' },
                { label: 'English (en-US)', value: 'en-US' },
              ]}
            />
          </Space>
          <Space wrap>
            <Typography.Text style={{ minWidth: 200, display: 'inline-block' }}>
              {t.settings.theme}
            </Typography.Text>
            <Segmented
              value={themeMode}
              onChange={(v) => setThemeMode(v as ThemeMode)}
              options={[
                { label: t.settings.themeSystem, value: 'system' },
                { label: t.settings.themeLight, value: 'light' },
                { label: t.settings.themeDark, value: 'dark' },
              ]}
            />
          </Space>
        </Space>
      </Card>

      <NotificationChannelsCard />

      <Card
        title={
          <Space size={8}>
            <KeyOutlined />
            <span>{t.settings.regCredsTitle}</span>
          </Space>
        }
        extra={
          <Button
            type="primary"
            size="small"
            icon={<PlusOutlined />}
            onClick={() => {
              setEditingCred(null)
              setCredModalOpen(true)
            }}
          >
            {t.settings.addCredBtn}
          </Button>
        }
      >
        {(credsQuery.data?.items?.length ?? 0) === 0 ? (
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {t.settings.emptyRegCreds}
          </Typography.Text>
        ) : (
          <div
            style={{
              borderRadius: token.borderRadius,
              border: `1px solid ${token.colorBorderSecondary}`,
              overflow: 'hidden',
            }}
          >
            <Flex
              align="center"
              style={{
                padding: '8px 14px',
                background: token.colorFillAlter,
                borderBottom: `1px solid ${token.colorBorderSecondary}`,
                fontSize: 12,
                fontWeight: 600,
                color: token.colorTextSecondary,
              }}
            >
              <span style={{ flex: 2.5, minWidth: 0 }}>{t.settings.colCredScope}</span>
              <span style={{ flex: 1, minWidth: 0 }}>{t.settings.colCredUser}</span>
              <span style={{ width: 128, textAlign: 'right', flexShrink: 0 }}>
                {t.settings.colActions}
              </span>
            </Flex>
            {(credsQuery.data?.items ?? []).map((item, idx, arr) => {
              const scopeKind = classifyCredentialScopeKind(item.registry)
              const scopeTagText =
                scopeKind === 'registry'
                  ? t.settings.credScopeTagRegistry
                  : scopeKind === 'namespace'
                    ? t.settings.credScopeTagNamespace
                    : t.settings.credScopeTagSingle
              return (
              <Flex
                key={item.registry}
                align="center"
                gap={8}
                style={{
                  padding: '10px 14px',
                  borderBottom:
                    idx === arr.length - 1 ? 'none' : `1px solid ${token.colorSplit}`,
                }}
              >
                <Flex align="center" gap={8} wrap="wrap" style={{ flex: 2.5, minWidth: 0 }}>
                  <span
                    style={{
                      fontFamily: token.fontFamilyCode,
                      fontSize: 13,
                      fontWeight: 600,
                      color: token.colorText,
                      wordBreak: 'break-all',
                    }}
                  >
                    {renderSlashBreakablePath(formatCredentialScopeDisplay(item.registry))}
                  </span>
                  <Tag
                    variant="filled"
                    style={{
                      margin: 0,
                      fontSize: 11.5,
                      lineHeight: '18px',
                      paddingInline: 6,
                      flexShrink: 0,
                    }}
                  >
                    {scopeTagText}
                  </Tag>
                </Flex>
                <Typography.Text
                  type="secondary"
                  ellipsis={{ tooltip: item.username }}
                  style={{
                    flex: 1,
                    minWidth: 0,
                    fontFamily: token.fontFamilyCode,
                    fontSize: 12.5,
                  }}
                >
                  {item.username}
                </Typography.Text>
                <Space size={4} style={{ width: 128, justifyContent: 'flex-end', flexShrink: 0 }}>
                  <Button
                    type="text"
                    size="small"
                    icon={<EditOutlined />}
                    onClick={() => {
                      setEditingCred(item)
                      setCredModalOpen(true)
                    }}
                  >
                    {t.settings.editBtn}
                  </Button>
                  <Button
                    type="text"
                    danger
                    size="small"
                    icon={<DeleteOutlined />}
                    onClick={async () => {
                      try {
                        await api.deleteRegCred(item.registry)
                        void qc.invalidateQueries({ queryKey: ['regCreds'] })
                        message.success(t.settings.deletedMsg)
                      } catch (e) {
                        showApiError(e)
                      }
                    }}
                  >
                    {t.settings.deleteBtn}
                  </Button>
                </Space>
              </Flex>
            )
            })}
          </div>
        )}
      </Card>

      <RegistryCredentialModal
        open={credModalOpen}
        trigger="settings"
        editingCred={editingCred}
        existingCreds={credsQuery.data?.items ?? []}
        onClose={() => {
          setCredModalOpen(false)
          setEditingCred(null)
        }}
        onSaved={() => {
          setCredModalOpen(false)
          setEditingCred(null)
          void qc.invalidateQueries({ queryKey: ['regCreds'] })
          message.success(t.settings.savedMsg)
        }}
      />

      <Card
        title={
          <Space size={8}>
            <SafetyOutlined />
            <span>{t.settings.securityTitle}</span>
          </Space>
        }
      >
        {!isPasswordSet && (
          <Typography.Text
            type="secondary"
            style={{ display: 'block', fontSize: token.fontSizeSM, marginBottom: 12 }}
          >
            {t.settings.deviceModeDesc}
          </Typography.Text>
        )}
        <Row gutter={[12, 12]} style={{ maxWidth: isPasswordSet ? 860 : 620 }}>
          {isPasswordSet && (
            <Col xs={24} md={7}>
              <Input.Password
                placeholder={t.settings.oldPw}
                value={oldPw}
                onChange={(e) => setOldPw(e.target.value)}
                autoComplete="current-password"
              />
            </Col>
          )}
          <Col xs={24} md={isPasswordSet ? 7 : 9}>
            <Input.Password
              placeholder={t.settings.newPw}
              value={newPw}
              onChange={(e) => setNewPw(e.target.value)}
              autoComplete="new-password"
            />
          </Col>
          <Col xs={24} md={isPasswordSet ? 7 : 9}>
            <Input.Password
              placeholder={t.settings.confirmPw}
              value={confirmPw}
              status={confirmPw && confirmPw !== newPw ? 'error' : undefined}
              onChange={(e) => setConfirmPw(e.target.value)}
              onPressEnter={onUpdatePw}
              autoComplete="new-password"
            />
          </Col>
          <Col xs={24} md={isPasswordSet ? 3 : 6}>
            <Button
              type={isPasswordSet ? 'default' : 'primary'}
              loading={updatingPw}
              onClick={onUpdatePw}
            >
              {isPasswordSet ? t.settings.updatePw : t.settings.setPwBtn}
            </Button>
          </Col>
        </Row>
      </Card>
    </Space>
  )
}
