import { type CSSProperties, useCallback, useEffect, useId, useRef, useState } from 'react'
import {
  Alert,
  Button,
  Card,
  Col,
  Flex,
  Form,
  Input,
  List,
  Row,
  Segmented,
  Select,
  Space,
  Tooltip,
  Typography,
  Upload,
  message,
  theme,
} from 'antd'
import {
  CheckOutlined,
  DeleteOutlined,
  DownOutlined,
  GithubOutlined,
  PlusOutlined,
  ReloadOutlined,
  SendOutlined,
  SyncOutlined,
  UploadOutlined,
} from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  api,
  showApiError,
  type AppSettings,
  type RegistryCred,
  type SelfUpdateConfig,
  type SelfUpdateJob,
} from '../api/client'
import SelfUpdateSourceFields from '../components/SelfUpdateSourceFields'
import { useI18n } from '../i18n'
import { useUIStore, type Locale, type ThemeMode } from '../store/ui'

export default function SettingsPage() {
  const { locale, setLocale, t } = useI18n()
  const { token } = theme.useToken()
  const { themeMode, setThemeMode } = useUIStore()
  const qc = useQueryClient()

  const settingsQuery = useQuery({ queryKey: ['settings'], queryFn: api.getSettings })
  const credsQuery = useQuery({ queryKey: ['regCreds'], queryFn: api.listRegCreds })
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

  useEffect(() => {
    if (
      localSucceeded ||
      !activeJob ||
      (activeJob.state !== 'running' && activeJob.state !== 'restarting')
    ) {
      return
    }
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | undefined

    const pollRunning = async () => {
      try {
        const st = await api.selfUpdateStatus(false)
        if (cancelled) return
        if (st.job) {
          setLocalJob(st.job)
          if (st.job.state === 'running') {
            timer = setTimeout(pollRunning, 550)
          }
        }
      } catch {
        if (!cancelled) {
          setLocalJob((prev) => {
            const base = prev ?? activeJob
            return base ? { ...base, state: 'restarting', phase: 'restarting', percent: 100 } : null
          })
        }
      }
    }

    const pollRestarting = async (attempt: number) => {
      try {
        const h = await api.health()
        if (cancelled) return
        if (h.status === 'ok') {
          setLocalSucceeded(true)
          message.success(t.selfUpdate.upgradedReloading)
          setTimeout(() => window.location.reload(), 650)
          return
        }
      } catch {
        // 切换瞬间连接重置属正常现象，继续轮询
      }
      if (!cancelled && attempt < 40) {
        timer = setTimeout(() => void pollRestarting(attempt + 1), 650)
      }
    }

    if (activeJob.state === 'running') {
      timer = setTimeout(pollRunning, 550)
    } else if (activeJob.state === 'restarting') {
      timer = setTimeout(() => void pollRestarting(0), 950)
    }

    return () => {
      cancelled = true
      if (timer) clearTimeout(timer)
    }
  }, [activeJob, localSucceeded, t.selfUpdate.upgradedReloading])

  const [form] = Form.useForm<AppSettings>()
  const [credForm] = Form.useForm<RegistryCred>()
  const [oldPw, setOldPw] = useState('')
  const [newPw, setNewPw] = useState('')
  const [confirmPw, setConfirmPw] = useState('')
  const [saving, setSaving] = useState(false)
  const [testingNotify, setTestingNotify] = useState(false)

  useEffect(() => {
    if (settingsQuery.data) {
      form.setFieldsValue(settingsQuery.data)
    }
  }, [settingsQuery.data, form])

  const channelVal = Form.useWatch('channel', form)

  const onSaveSettings = async () => {
    const vals = form.getFieldsValue(true) as AppSettings
    vals.locale = locale
    vals.progressStyle = useUIStore.getState().progressStyle
    setSaving(true)
    try {
      await api.saveSettings(vals)
      message.success(t.settings.settingsSaved)
      qc.invalidateQueries({ queryKey: ['settings'] })
    } catch (e) {
      showApiError(e)
    } finally {
      setSaving(false)
    }
  }

  const onTestNotify = async () => {
    const vals = form.getFieldsValue(true) as AppSettings
    vals.locale = locale
    setTestingNotify(true)
    try {
      await api.testNotify(vals)
      message.success(t.settings.testSent)
    } catch (e) {
      showApiError(e)
    } finally {
      setTestingNotify(false)
    }
  }

  const onAddCred = async () => {
    const vals = await credForm.validateFields()
    try {
      await api.saveRegCred(vals)
      credForm.resetFields()
      qc.invalidateQueries({ queryKey: ['regCreds'] })
      message.success(t.settings.settingsSaved)
    } catch (e) {
      showApiError(e)
    }
  }

  const onUpdatePw = async () => {
    if (!oldPw || !newPw) {
      message.error(t.settings.pwRequired)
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
    try {
      await api.setPassword(oldPw, newPw)
      setOldPw('')
      setNewPw('')
      setConfirmPw('')
      qc.invalidateQueries({ queryKey: ['authStatus'] })
      message.success(t.settings.pwUpdated)
    } catch (e) {
      showApiError(e)
    }
  }

  const switchLang = async (next: Locale) => {
    setLocale(next)
    if (settingsQuery.data) {
      await api.saveSettings({ ...settingsQuery.data, locale: next })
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

  const onApplyOnline = async () => {
    try {
      const res = await api.applySelfUpdate()
      setLocalSucceeded(false)
      setLocalJob(res.job)
    } catch (e) {
      showApiError(e)
    }
  }

  const onUploadPackage = async (file: File) => {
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
      const res = await api.uploadSelfUpdate(file)
      setLocalJob(res.job)
    } catch (e) {
      setLocalJob({
        state: 'failed',
        phase: 'verifying',
        percent: 45,
        downloadedBytes: 0,
        totalBytes: file.size,
        error: (e as Error).message,
        updatedAt: Math.floor(Date.now() / 1000),
      })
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
        <Button type="primary" onClick={onApplyOnline}>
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
          title={t.selfUpdate.cardTitle}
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
                onClick={() => setShowSuSettings((v) => !v)}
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
              {selfUpdateQuery.data?.rolledBackError && (
                <Alert
                  type="warning"
                  showIcon
                  title={selfUpdateQuery.data.rolledBackError}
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
                    ) : localSucceeded ||
                      (!hasSuUpdate && !isUpgrading && activeJob?.state !== 'failed') ? (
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
                          marginLeft: 6,
                        }}
                      >
                        · {savedChannelLabel}
                      </span>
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
                <div
                  style={{
                    padding: '10px 14px',
                    borderRadius: token.borderRadius,
                    background: token.colorFillAlter,
                    border: `1px solid ${token.colorBorderSecondary}`,
                    fontSize: token.fontSizeSM,
                    whiteSpace: 'pre-wrap',
                    maxHeight: 220,
                    overflowY: 'auto',
                  }}
                >
                  {selfUpdateQuery.data.releaseNotes}
                </div>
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
                        beforeUpload={(file) => {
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

      <Card title={t.settings.appearanceAndLang}>
        <Space direction="vertical" size="middle">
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

      <Card title={`${t.settings.scheduleTitle} & ${t.settings.notifyTitle}`}>
        <Form form={form} layout="vertical">
          <Form.Item name="checkIntervalHours" label={t.settings.intervalLabel}>
            <Select
              style={{ maxWidth: 280 }}
              options={[
                { label: t.settings.intervalOff, value: 0 },
                ...[1, 3, 6, 12, 24].map((n) => ({
                  label: t.settings.intervalHours.replace('{n}', String(n)),
                  value: n,
                })),
              ]}
            />
          </Form.Item>

          <Form.Item name="channel" label={t.settings.channelLabel}>
            <Select
              style={{ maxWidth: 320 }}
              options={[
                { label: t.settings.channelNone, value: '' },
                { label: t.settings.channelWebhook, value: 'webhook' },
                { label: t.settings.channelWecom, value: 'wecom' },
                { label: t.settings.channelBark, value: 'bark' },
                { label: t.settings.channelTelegram, value: 'telegram' },
                { label: t.settings.channelNtfy, value: 'ntfy' },
              ]}
            />
          </Form.Item>

          {channelVal && channelVal !== 'telegram' && (
            <Form.Item name="webhookUrl" label={t.settings.webhookUrlLabel}>
              <Input placeholder="https://..." />
            </Form.Item>
          )}

          {channelVal === 'telegram' && (
            <Row gutter={12}>
              <Col xs={24} md={12}>
                <Form.Item name="telegramBotToken" label={t.settings.tgTokenLabel}>
                  <Input.Password />
                </Form.Item>
              </Col>
              <Col xs={24} md={12}>
                <Form.Item name="telegramChatId" label={t.settings.tgChatIdLabel}>
                  <Input />
                </Form.Item>
              </Col>
            </Row>
          )}

          <Space>
            <Button type="primary" loading={saving} onClick={onSaveSettings}>
              {t.settings.saveSettings}
            </Button>
            {channelVal && (
              <Button icon={<SendOutlined />} loading={testingNotify} onClick={onTestNotify}>
                {t.settings.testNotify}
              </Button>
            )}
          </Space>
        </Form>
      </Card>

      <Card title={t.settings.regCredsTitle}>
        <Space direction="vertical" size="middle" style={{ width: '100%' }}>
          <Typography.Text type="secondary">{t.settings.regCredsDesc}</Typography.Text>
          <Form form={credForm} layout="inline" style={{ rowGap: 8 }}>
            <Form.Item name="registry" rules={[{ required: true }]}>
              <Input placeholder={t.settings.regDomain} />
            </Form.Item>
            <Form.Item name="username" rules={[{ required: true }]}>
              <Input placeholder={t.settings.regUser} />
            </Form.Item>
            <Form.Item name="secret" rules={[{ required: true }]}>
              <Input.Password placeholder={t.settings.regSecret} />
            </Form.Item>
            <Form.Item>
              <Button icon={<PlusOutlined />} onClick={onAddCred}>
                {t.settings.addCred}
              </Button>
            </Form.Item>
          </Form>

          <List
            size="small"
            dataSource={credsQuery.data?.items ?? []}
            renderItem={(item) => (
              <List.Item
                actions={[
                  <Button
                    key="del"
                    type="text"
                    danger
                    size="small"
                    icon={<DeleteOutlined />}
                    onClick={async () => {
                      await api.deleteRegCred(item.registry)
                      qc.invalidateQueries({ queryKey: ['regCreds'] })
                    }}
                  />,
                ]}
              >
                <Space>
                  <Typography.Text strong>{item.registry}</Typography.Text>
                  <Typography.Text type="secondary">({item.username})</Typography.Text>
                </Space>
              </List.Item>
            )}
          />
        </Space>
      </Card>

      <Card title={t.settings.securityTitle}>
        <Row gutter={[12, 12]} style={{ maxWidth: 860 }}>
          <Col xs={24} md={7}>
            <Input.Password
              placeholder={t.settings.oldPw}
              value={oldPw}
              onChange={(e) => setOldPw(e.target.value)}
              autoComplete="current-password"
            />
          </Col>
          <Col xs={24} md={7}>
            <Input.Password
              placeholder={t.settings.newPw}
              value={newPw}
              onChange={(e) => setNewPw(e.target.value)}
              autoComplete="new-password"
            />
          </Col>
          <Col xs={24} md={7}>
            <Input.Password
              placeholder={t.settings.confirmPw}
              value={confirmPw}
              status={confirmPw && confirmPw !== newPw ? 'error' : undefined}
              onChange={(e) => setConfirmPw(e.target.value)}
              onPressEnter={onUpdatePw}
              autoComplete="new-password"
            />
          </Col>
          <Col xs={24} md={3}>
            <Button onClick={onUpdatePw}>
              {t.settings.updatePw}
            </Button>
          </Col>
        </Row>
      </Card>
    </Space>
  )
}
