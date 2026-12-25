import { useEffect, useRef, useState } from 'react'
import { AnimatePresence, motion } from 'motion/react'
import {
  Button,
  Flex,
  Grid,
  Input,
  Layout,
  Menu,
  Segmented,
  Space,
  Spin,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import {
  AppstoreOutlined,
  CheckCircleFilled,
  CloseCircleFilled,
  CloudServerOutlined,
  ContainerOutlined,
  HistoryOutlined,
  LockOutlined,
  ReloadOutlined,
  SettingOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import { Outlet, useLocation, useNavigate } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, api, onUnauthorized, showApiError, type AuthStatus } from '../api/client'
import AuthToolbar from '../components/AuthToolbar'
import CreateContainerModal from '../components/CreateContainerModal'
import DKStoreLogo from '../components/DKStoreLogo'
import HostMirrorModal from '../components/HostMirrorModal'
import RegistryCredentialModal from '../components/RegistryCredentialModal'
import StatusNoticeBar from '../components/StatusNoticeBar'
import UpdateLogModal from '../components/UpdateLogModal'
import UpdateQueuePanel from '../components/UpdateQueuePanel'
import { useEffectiveDark } from '../hooks/useEffectiveDark'
import { useEvents } from '../hooks/useEvents'
import { useIsUltrawide, useOrderedQueueJobs } from '../hooks/useUpdateQueue'
import { useI18n } from '../i18n'
import SetupPage from '../pages/Setup'
import { safeStorageGet, safeStorageSet, useUIStore, type Locale } from '../store/ui'

const AUTH_EXPIRED_MSG_KEY = 'dkstore-auth-expired'

export default function AppLayout() {
  const navigate = useNavigate()
  const { pathname } = useLocation()
  const screens = Grid.useBreakpoint()
  const { token } = theme.useToken()
  const { locale, setLocale, t } = useI18n()
  const isDark = useEffectiveDark()
  const qc = useQueryClient()

  const auth = useQuery({ queryKey: ['authStatus'], queryFn: api.authStatus })
  const [pw, setPw] = useState('')
  const [loggingIn, setLoggingIn] = useState(false)
  const [inSetupStep2, setInSetupStep2] = useState(false)
  const [skippedLocal, setSkippedLocal] = useState(
    () => safeStorageGet('dkstore_skipped_local') === '1',
  )
  const [dismissedRemind, setDismissedRemind] = useState(
    () => safeStorageGet('dkstore_dismiss_local_remind') === '1',
  )

  const isUltrawide = useIsUltrawide()
  const queueJobs = useOrderedQueueJobs()
  const queueCollapsed = useUIStore((s) => s.queueCollapsed)
  const queuePopoverOpen = useUIStore((s) => s.queuePopoverOpen)
  const queuePillPulseSeq = useUIStore((s) => s.queuePillPulseSeq)
  const activeLogJobId = useUIStore((s) => s.activeLogJobId)
  const activeMirrorHostId = useUIStore((s) => s.activeMirrorHostId)
  const activeRegCredTarget = useUIStore((s) => s.activeRegCredTarget)
  const requestCollapseQueue = useUIStore((s) => s.requestCollapseQueue)
  const expandQueue = useUIStore((s) => s.expandQueue)
  const setQueuePopoverOpen = useUIStore((s) => s.setQueuePopoverOpen)
  const closeQueuePopoverWithClear = useUIStore((s) => s.closeQueuePopoverWithClear)
  const queuePillWrapRef = useRef<HTMLDivElement | null>(null)
  const queuePopoverRef = useRef<HTMLDivElement | null>(null)
  const [popoverPos, setPopoverPos] = useState<{ top: number; right: number }>({
    top: 56,
    right: 32,
  })
  const hydratedProgressStyleRef = useRef(false)
  const wasAuthenticatedRef = useRef(false)
  const manualLogoutRef = useRef(false)
  const canSubscribeEventsRef = useRef(false)
  const tRef = useRef(t)

  const canSubscribeEvents =
    Boolean(auth.data) &&
    auth.data?.mode !== 'setup_required' &&
    auth.data?.mode !== 'host_login_required' &&
    (auth.data?.mode !== 'password' || auth.data.authenticated)
  useEvents(canSubscribeEvents)

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: api.getSettings,
    enabled: canSubscribeEvents,
  })

  const selfUpdateNavQuery = useQuery({
    queryKey: ['selfUpdate', locale],
    queryFn: () => api.selfUpdateStatus(false),
    enabled: canSubscribeEvents,
    staleTime: 10 * 60 * 1000,
  })

  // 同步后端保存的 progressStyle（默认 layered）
  useEffect(() => {
    if (!hydratedProgressStyleRef.current && settingsQuery.data?.progressStyle) {
      const s = settingsQuery.data.progressStyle
      if (s === 'layered' || s === 'unified') {
        hydratedProgressStyleRef.current = true
        useUIStore.getState().setProgressStyle(s)
      }
    }
  }, [settingsQuery.data?.progressStyle])

  // 页面首次加载时若后台已有正在排队/执行中的升级任务，统一交由 useEvents 的 SSE onopen 对账恢复，消除并发竞态
  // 首次初始化完成后将前端已选语言同步至后端 app_config.locale（确保后台通知语言一致）
  const syncedLocaleRef = useRef(false)
  useEffect(() => {
    if (!canSubscribeEvents || !settingsQuery.data || syncedLocaleRef.current) return
    syncedLocaleRef.current = true
    const savedBackendLocale = settingsQuery.data.locale
    if (!savedBackendLocale) {
      const updated = { ...settingsQuery.data, locale }
      qc.setQueryData(['settings'], updated)
      void api.saveSettings(updated).catch(() => {})
    }
  }, [canSubscribeEvents, locale, qc, settingsQuery.data])

  const hostsQuery = useQuery({
    queryKey: ['hosts', locale],
    queryFn: api.listHosts,
    enabled: canSubscribeEvents,
  })

  // 预加载本地已收录的容器快照并在后台静默预热实时状态，确保首次切换到「容器」页时零等待直出
  useEffect(() => {
    if (!canSubscribeEvents) return
    void qc.prefetchQuery({
      queryKey: ['containers-cached', ''],
      queryFn: () => api.listContainers(undefined, { cached: true }),
      staleTime: 30000,
    })
    const timer = setTimeout(() => {
      void qc.prefetchQuery({
        queryKey: ['containers', ''],
        queryFn: () => api.listContainers(undefined, { withStats: true }),
        staleTime: 10000,
      })
    }, 300)
    return () => clearTimeout(timer)
  }, [canSubscribeEvents, qc])

  useEffect(() => {
    tRef.current = t
  }, [t])

  const globalRegCredsQuery = useQuery({
    queryKey: ['regCreds'],
    queryFn: api.listRegCreds,
    enabled: canSubscribeEvents && Boolean(activeRegCredTarget),
  })

  const isHomeRoute = pathname === '/'
  const useHeaderPopover = !isUltrawide && !isHomeRoute
  const showHeaderPopover =
    useHeaderPopover &&
    queuePopoverOpen &&
    queueJobs.length > 0 &&
    !activeLogJobId &&
    !activeMirrorHostId &&
    !activeRegCredTarget

  useEffect(() => {
    if (!useHeaderPopover && queuePopoverOpen) {
      useUIStore.getState().setQueuePopoverOpen(false)
    }
  }, [useHeaderPopover, queuePopoverOpen])

  useEffect(() => {
    if (!showHeaderPopover) return
    const updatePos = () => {
      const el = queuePillWrapRef.current
      if (!el) return
      const r = el.getBoundingClientRect()
      setPopoverPos({
        top: Math.round(r.bottom + 8),
        right: Math.max(12, Math.round(window.innerWidth - r.right)),
      })
    }
    updatePos()
    window.addEventListener('resize', updatePos)
    const onPointerDown = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null
      if (!target) return
      if (queuePopoverRef.current?.contains(target)) return
      if (queuePillWrapRef.current?.contains(target)) return
      if (
        target.closest(
          '.ant-dropdown, .ant-select-dropdown, .ant-tooltip, .ant-modal-root, .ant-popover',
        )
      ) {
        return
      }
      useUIStore.getState().closeQueuePopoverWithClear()
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        useUIStore.getState().closeQueuePopoverWithClear()
      }
    }
    document.addEventListener('mousedown', onPointerDown)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      window.removeEventListener('resize', updatePos)
      document.removeEventListener('mousedown', onPointerDown)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [showHeaderPopover])

  // 记录已登录状态；当从已登录非主动退回未登录（后台重启、SSE 断连探测、切回标签页重验）时，弹出唯一掉线提醒
  useEffect(() => {
    canSubscribeEventsRef.current = canSubscribeEvents
    if (canSubscribeEvents) {
      wasAuthenticatedRef.current = true
      message.destroy(AUTH_EXPIRED_MSG_KEY)
      return
    }
    if (auth.data && wasAuthenticatedRef.current && !manualLogoutRef.current) {
      wasAuthenticatedRef.current = false
      message.warning({
        key: AUTH_EXPIRED_MSG_KEY,
        content: tRef.current.auth.sessionExpired,
      })
    }
  }, [auth.data, canSubscribeEvents])

  // 任一业务请求（含直接调用的 api.* 与 React Query）返回 401 时，立即提示掉线并切回对应登录/初始化页
  useEffect(() => {
    const handleAuthExpired = (err: ApiError) => {
      if (manualLogoutRef.current) return
      if (wasAuthenticatedRef.current || canSubscribeEventsRef.current) {
        wasAuthenticatedRef.current = false
        message.warning({
          key: AUTH_EXPIRED_MSG_KEY,
          content: tRef.current.auth.sessionExpired,
        })
      }
      qc.setQueryData<AuthStatus>(['authStatus'], (prev) => {
        if (!prev) return prev
        if (err.code === 'setup_required') {
          return { ...prev, mode: 'setup_required', authenticated: false }
        }
        return {
          ...prev,
          mode: prev.mode === 'device' ? 'password' : prev.mode,
          authenticated: false,
        }
      })
      void qc.invalidateQueries({ queryKey: ['authStatus'] })
    }

    const unsubApi = onUnauthorized(handleAuthExpired)
    const unsubCache = qc.getQueryCache().subscribe((ev) => {
      const err = ev.query.state.error
      if (
        ev.type === 'updated' &&
        err instanceof ApiError &&
        err.status === 401 &&
        err.code !== 'invalid_credentials' &&
        ev.query.queryKey[0] !== 'authStatus'
      ) {
        handleAuthExpired(err)
      }
    })
    return () => {
      unsubApi()
      unsubCache()
    }
  }, [qc])

  // 切回浏览器标签页或窗口获焦时静默核验一次登录态，无需等手动点击才发现掉线
  useEffect(() => {
    if (!canSubscribeEvents) return
    let lastCheckedAt = 0
    const checkNow = () => {
      if (document.visibilityState === 'hidden') return
      const now = Date.now()
      if (now - lastCheckedAt < 3000) return
      lastCheckedAt = now
      void qc.invalidateQueries({ queryKey: ['authStatus'] })
    }
    document.addEventListener('visibilitychange', checkNow)
    window.addEventListener('focus', checkNow)
    return () => {
      document.removeEventListener('visibilitychange', checkNow)
      window.removeEventListener('focus', checkNow)
    }
  }, [canSubscribeEvents, qc])

  const items = [
    { key: '/', icon: <AppstoreOutlined />, label: t.nav.updates },
    { key: '/containers', icon: <ContainerOutlined />, label: t.nav.containers },
    { key: '/hosts', icon: <CloudServerOutlined />, label: t.nav.hosts },
    { key: '/history', icon: <HistoryOutlined />, label: t.nav.history },
    { key: '/settings', icon: <SettingOutlined />, label: t.nav.settings },
  ]
  const selected = items.find((i) => i.key !== '/' && pathname.startsWith(i.key))?.key ?? '/'

  const onSwitchLang = async (next: Locale) => {
    // NOTE: 前端语言切换立即生效并持久存本地；后端同步仅影响后台通知语言，失败时不强行打回前端界面语言。
    setLocale(next)
    void qc.invalidateQueries({ queryKey: ['authStatus'] })
    try {
      const cfg = await api.getSettings()
      const updated = { ...cfg, locale: next }
      if (cfg.locale !== next) {
        await api.saveSettings(updated)
      }
      qc.setQueryData(['settings'], updated)
    } catch {
      // ignore transient backend sync failure
    }
  }

  const loggingInRef = useRef(false)
  const doLogin = async () => {
    if (loggingInRef.current || loggingIn) return
    loggingInRef.current = true
    setLoggingIn(true)
    try {
      await api.login(pw)
      setPw('')
      await qc.invalidateQueries()
    } catch (e) {
      if (e instanceof ApiError && e.code === 'setup_required') {
        void qc.invalidateQueries({ queryKey: ['authStatus'] })
        return
      }
      message.error((e as Error).message)
    } finally {
      loggingInRef.current = false
      setLoggingIn(false)
    }
  }

  if (auth.isPending && !inSetupStep2) {
    return (
      <Flex className="dk-aurora-bg" align="center" justify="center" style={{ minHeight: '100vh' }}>
        <Spin />
      </Flex>
    )
  }

  if (auth.isError && !auth.data && !inSetupStep2) {
    return (
      <Flex
        vertical
        justify="space-between"
        className="dk-aurora-bg"
        style={{ minHeight: '100vh', padding: 20 }}
      >
        <Flex justify="flex-end">
          <AuthToolbar />
        </Flex>
        <Flex align="center" justify="center" style={{ flex: 1, paddingBlock: 16 }}>
          <div
            className="dk-glass-card"
            style={{
              width: '100%',
              maxWidth: 420,
              borderRadius: 20,
              padding: '34px 32px',
              textAlign: 'center',
            }}
          >
            <Flex vertical align="center" style={{ marginBottom: 20 }}>
              <DKStoreLogo size={54} withHalo dark={isDark} />
              <div style={{ fontSize: 22, fontWeight: 700, color: token.colorText, marginTop: 14 }}>
                DKStore
              </div>
            </Flex>
            <Typography.Paragraph type="secondary" style={{ fontSize: token.fontSizeSM, marginBottom: 20 }}>
              {(auth.error as Error | null)?.message || t.auth.hostLoginDesc}
            </Typography.Paragraph>
            <Button
              type="primary"
              size="large"
              block
              icon={<ReloadOutlined />}
              loading={auth.isFetching}
              onClick={() => auth.refetch()}
              style={{ height: 42, borderRadius: 10, fontWeight: 500 }}
            >
              {t.auth.hostLoginRetry}
            </Button>
          </div>
        </Flex>
        <div />
      </Flex>
    )
  }

  if (auth.data?.mode === 'host_login_required' && !inSetupStep2) {
    return (
      <Flex
        vertical
        justify="space-between"
        className="dk-aurora-bg"
        style={{ minHeight: '100vh', padding: 20 }}
      >
        <Flex justify="flex-end">
          <AuthToolbar />
        </Flex>
        <Flex align="center" justify="center" style={{ flex: 1, paddingBlock: 16 }}>
          <div
            className="dk-glass-card"
            style={{
              width: '100%',
              maxWidth: 420,
              borderRadius: 20,
              padding: '34px 32px',
            }}
          >
            <Flex vertical align="center" style={{ textAlign: 'center', marginBottom: 22 }}>
              <DKStoreLogo size={54} withHalo dark={isDark} />
              <div
                style={{
                  fontSize: 22,
                  fontWeight: 700,
                  letterSpacing: '-0.02em',
                  color: token.colorText,
                  marginTop: 14,
                }}
              >
                DKStore
              </div>
              <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM, marginTop: 2 }}>
                {t.auth.tagline}
              </Typography.Text>
            </Flex>
            <div style={{ textAlign: 'center', marginBottom: 20 }}>
              <Typography.Title level={5} style={{ margin: '0 0 8px' }}>
                {t.auth.hostLoginTitle}
              </Typography.Title>
              <Typography.Paragraph
                type="secondary"
                style={{ fontSize: token.fontSizeSM, marginBottom: 0, lineHeight: 1.65 }}
              >
                {auth.data.deviceAuthHint || t.auth.hostLoginDesc}
              </Typography.Paragraph>
            </div>
            <Button
              type="primary"
              size="large"
              block
              icon={<ReloadOutlined />}
              loading={auth.isFetching}
              onClick={() => auth.refetch()}
              style={{ height: 42, borderRadius: 10, fontWeight: 500 }}
            >
              {t.auth.hostLoginRetry}
            </Button>
          </div>
        </Flex>
        <div
          style={{
            textAlign: 'center',
            fontSize: token.fontSizeSM,
            color: token.colorTextTertiary,
            paddingBottom: 4,
          }}
        >
          {t.auth.platformsFooter}
        </div>
      </Flex>
    )
  }

  if (auth.data?.mode === 'setup_required' || inSetupStep2) {
    return (
      <SetupPage
        authStatus={auth.data}
        onStepChange={setInSetupStep2}
        onDone={() => {
          setInSetupStep2(false)
          setSkippedLocal(safeStorageGet('dkstore_skipped_local') === '1')
          setDismissedRemind(safeStorageGet('dkstore_dismiss_local_remind') === '1')
          qc.invalidateQueries()
        }}
      />
    )
  }

  if (auth.data?.mode === 'password' && !auth.data.authenticated) {
    return (
      <Flex
        vertical
        justify="space-between"
        className="dk-aurora-bg"
        style={{ minHeight: '100vh', padding: 20 }}
      >
        <Flex justify="flex-end">
          <AuthToolbar />
        </Flex>
        <Flex align="center" justify="center" style={{ flex: 1, paddingBlock: 16 }}>
          <div
            className="dk-glass-card"
            style={{
              width: '100%',
              maxWidth: 400,
              borderRadius: 20,
              padding: '34px 32px',
            }}
          >
            <Flex vertical align="center" style={{ textAlign: 'center', marginBottom: 24 }}>
              <DKStoreLogo size={54} withHalo dark={isDark} />
              <div
                style={{
                  fontSize: 22,
                  fontWeight: 700,
                  letterSpacing: '-0.02em',
                  color: token.colorText,
                  marginTop: 14,
                }}
              >
                DKStore
              </div>
              <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM, marginTop: 2 }}>
                {t.auth.tagline}
              </Typography.Text>
            </Flex>
            <Space orientation="vertical" size={14} style={{ width: '100%' }}>
              <Input.Password
                size="large"
                prefix={<LockOutlined style={{ color: token.colorTextQuaternary }} />}
                placeholder={t.settings.loginTitle}
                value={pw}
                onChange={(e) => setPw(e.target.value)}
                onPressEnter={doLogin}
                autoFocus
                style={{ borderRadius: 10 }}
              />
              <Button
                type="primary"
                size="large"
                block
                loading={loggingIn}
                onClick={doLogin}
                style={{
                  height: 42,
                  borderRadius: 10,
                  fontWeight: 500,
                }}
              >
                {t.settings.loginBtn}
              </Button>
            </Space>
          </div>
        </Flex>
        <div
          style={{
            textAlign: 'center',
            fontSize: token.fontSizeSM,
            color: token.colorTextTertiary,
            paddingBottom: 4,
          }}
        >
          {t.auth.platformsFooter}
        </div>
      </Flex>
    )
  }

  const hostItems = hostsQuery.data?.items ?? []
  const hasLocalInHosts =
    Boolean(hostsQuery.data?.hasLocalHost) ||
    hostItems.some((h) => {
      if (h.transport === 'local') return true
      const addr = (h.address || '').trim().toLowerCase()
      if (addr === '127.0.0.1' || addr === 'localhost' || addr === '::1') return true
      const url = (h.dsmUrl || '').trim().toLowerCase()
      return url.includes('//127.0.0.1') || url.includes('//localhost') || url.includes('//[::1]')
    })
  const hasLocalHost = auth.data?.hasLocalHost !== false || hasLocalInHosts
  const showLocalRemind =
    Boolean(hostsQuery.data) &&
    (auth.data?.installMode !== 'docker' || skippedLocal) &&
    !(auth.data?.installMode === 'binary' && auth.data?.localStatus === 'socket_missing') &&
    !hasLocalHost &&
    !dismissedRemind

  const anyQueueRunning = queueJobs.some((j) => j.status === 'queued' || j.status === 'running')
  const hasFailed = queueJobs.some((j) => j.status === 'failed')

  const selfUpdatePillBtn =
    selfUpdateNavQuery.data?.hasUpdate && selfUpdateNavQuery.data?.latestVersion ? (
      <Tooltip
        title={t.nav.newVersionTip
          .replace('{current}', selfUpdateNavQuery.data.currentVersion || '-')
          .replace('{latest}', selfUpdateNavQuery.data.latestVersion)}
      >
        <button
          type="button"
          onClick={() => {
            if (pathname === '/settings') {
              window.scrollTo({ top: 0, behavior: 'smooth' })
            } else {
              navigate('/settings')
            }
          }}
          onMouseEnter={(e) => {
            e.currentTarget.style.opacity = '0.85'
          }}
          onMouseLeave={(e) => {
            e.currentTarget.style.opacity = '1'
          }}
          style={{
            height: 24,
            paddingInline: 10,
            borderRadius: 999,
            border: 'none',
            background: isDark ? 'rgba(47, 107, 255, 0.2)' : 'rgba(47, 107, 255, 0.1)',
            color: token.colorPrimaryText,
            fontFamily: 'inherit',
            fontSize: 12,
            lineHeight: 1,
            display: 'inline-flex',
            alignItems: 'center',
            gap: 4,
            cursor: 'pointer',
            whiteSpace: 'nowrap',
            transition: 'opacity 0.15s',
          }}
        >
          <svg
            width="13"
            height="13"
            viewBox="0 0 16 16"
            fill="none"
            aria-hidden="true"
            style={{ flexShrink: 0 }}
          >
            <path
              d="M8 12.5V3.5M4.5 7L8 3.5L11.5 7"
              stroke="currentColor"
              strokeWidth="1.65"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          </svg>
          {screens.sm && <span>{t.nav.newVersion}</span>}
          <span style={{ fontFamily: token.fontFamilyCode, fontVariantNumeric: 'tabular-nums' }}>
            {selfUpdateNavQuery.data.latestVersion}
          </span>
        </button>
      </Tooltip>
    ) : null

  const queuePillBtn =
    queueJobs.length > 0 ? (
      <Button
        size="small"
        data-dk-queue-pill="1"
        type={anyQueueRunning ? 'primary' : 'default'}
        ghost={anyQueueRunning}
        icon={
          anyQueueRunning ? (
            <SyncOutlined spin />
          ) : hasFailed ? (
            <CloseCircleFilled style={{ color: token.colorError }} />
          ) : (
            <CheckCircleFilled style={{ color: token.colorSuccess }} />
          )
        }
        onClick={() => {
          if (useHeaderPopover) {
            if (queuePopoverOpen) {
              closeQueuePopoverWithClear()
            } else {
              const el = queuePillWrapRef.current
              if (el) {
                const r = el.getBoundingClientRect()
                setPopoverPos({
                  top: Math.round(r.bottom + 8),
                  right: Math.max(12, Math.round(window.innerWidth - r.right)),
                })
              }
              setQueuePopoverOpen(true)
            }
            return
          }
          if (!queueCollapsed) {
            requestCollapseQueue()
          } else {
            expandQueue()
          }
        }}
      >
        {t.queue.headerPill.replace('{count}', String(queueJobs.length))}
      </Button>
    ) : null

  return (
    <Layout style={{ minHeight: '100vh', background: 'transparent' }}>
      <Layout.Header
        style={{
          padding: 0,
          height: 60,
          lineHeight: 'normal',
          background: token.colorBgContainer,
          borderBottom: '1px solid ' + token.colorBorderSecondary,
          display: 'flex',
          alignItems: 'center',
        }}
      >
        <div
          style={{
            width: '100%',
            maxWidth: 1280,
            margin: '0 auto',
            paddingInline: screens.md ? 32 : 16,
            display: 'flex',
            alignItems: 'center',
            gap: 16,
          }}
        >
          <div
            onClick={() => navigate('/')}
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 10,
              cursor: 'pointer',
              userSelect: 'none',
              flexShrink: 0,
            }}
          >
            <DKStoreLogo size={28} />
            <Typography.Title
              level={4}
              style={{ margin: 0, whiteSpace: 'nowrap', letterSpacing: '-0.02em' }}
            >
              DKStore
            </Typography.Title>
          </div>
          <Menu
            mode="horizontal"
            selectedKeys={[selected]}
            items={items}
            onClick={(e) => navigate(e.key)}
            style={{
              flex: 1,
              minWidth: 0,
              borderBottom: 'none',
              background: 'transparent',
              lineHeight: '58px',
            }}
          />
          <div style={{ display: 'flex', alignItems: 'center', flexShrink: 0 }}>
            {selfUpdatePillBtn && (
              <div style={{ display: 'inline-flex', alignItems: 'center', marginRight: 8 }}>
                {selfUpdatePillBtn}
              </div>
            )}
            <AnimatePresence initial={false}>
              {queuePillBtn && (
                <motion.div
                  key="header-queue-pill"
                  ref={queuePillWrapRef}
                  initial={{ width: 0, marginRight: 0, opacity: 0 }}
                  animate={{ width: 'auto', marginRight: 8, opacity: 1 }}
                  exit={{ width: 0, marginRight: 0, opacity: 0 }}
                  transition={{
                    width: { duration: 0.3, ease: [0.45, 0.02, 0.2, 1] },
                    marginRight: { duration: 0.3, ease: [0.45, 0.02, 0.2, 1] },
                    opacity: { duration: 0.24, ease: [0.4, 0, 0.2, 1] },
                  }}
                  style={{
                    overflow: 'hidden',
                    display: 'inline-flex',
                    alignItems: 'center',
                    flexShrink: 0,
                    paddingBlock: 3,
                    marginBlock: -3,
                  }}
                >
                  <motion.div
                    initial={{ scale: 0.84 }}
                    animate={{ scale: 1 }}
                    exit={{ scale: 0.84 }}
                    transition={{ duration: 0.28, ease: [0.22, 1, 0.36, 1] }}
                    style={{ display: 'inline-flex', alignItems: 'center' }}
                  >
                    <motion.div
                      key={queuePillPulseSeq}
                      initial={queuePillPulseSeq > 0 ? { scale: 1 } : false}
                      animate={
                        queuePillPulseSeq > 0 ? { scale: [1, 0.93, 1] } : { scale: 1 }
                      }
                      transition={{ duration: 0.26, ease: [0.22, 1, 0.36, 1] }}
                      style={{ display: 'inline-flex', alignItems: 'center' }}
                    >
                      {queuePillBtn}
                    </motion.div>
                  </motion.div>
                </motion.div>
              )}
            </AnimatePresence>
            <Segmented
              size="small"
              value={locale}
              onChange={(v) => onSwitchLang(v as Locale)}
              options={[
                { label: '中文', value: 'zh-CN' },
                { label: 'EN', value: 'en-US' },
              ]}
            />
            {auth.data?.mode === 'password' && (
              <Button
                size="small"
                style={{ marginLeft: 8 }}
                onClick={async () => {
                  manualLogoutRef.current = true
                  wasAuthenticatedRef.current = false
                  try {
                    await api.logout()
                    const ui = useUIStore.getState()
                    ui.setActiveLogJobId(null)
                    ui.setActiveMirrorHostId(null)
                    ui.setActiveRegCredTarget(null)
                    ui.closeCreateModal()
                    qc.setQueryData(['authStatus'], (prev: typeof auth.data) =>
                      prev ? { ...prev, authenticated: false } : prev,
                    )
                    qc.removeQueries({ predicate: (q) => q.queryKey[0] !== 'authStatus' })
                    await qc.invalidateQueries({ queryKey: ['authStatus'] })
                  } catch (e) {
                    showApiError(e)
                  } finally {
                    manualLogoutRef.current = false
                  }
                }}
              >
                {t.nav.logout}
              </Button>
            )}
          </div>
        </div>
      </Layout.Header>

      <Layout.Content
        style={{
          maxWidth: 1280,
          width: '100%',
          margin: '0 auto',
          padding: screens.md ? '24px 32px 40px' : 16,
        }}
      >
        {showLocalRemind && (
          <StatusNoticeBar
            level="info"
            title={t.auth.localRemindText}
            actionText={t.auth.localRemindConnectBtn}
            onAction={() => navigate('/hosts?connectLocal=1')}
            onClose={() => {
              safeStorageSet('dkstore_dismiss_local_remind', '1')
              setDismissedRemind(true)
            }}
            style={{ marginBottom: 16 }}
          />
        )}
        <Outlet />
      </Layout.Content>

      {/* 子页面（非首页且非超宽屏）右上角点击展开的队列浮层：与面板/按钮分步退场动效统一 */}
      <AnimatePresence
        initial={false}
        onExitComplete={() => useUIStore.getState().onQueuePanelExitComplete()}
      >
        {showHeaderPopover && (
          <motion.div
            key="header-popover-update-queue"
            ref={queuePopoverRef}
            initial={{ opacity: 0, scale: 0.93, y: -8 }}
            animate={{ opacity: 1, scale: 1, y: 0 }}
            exit={{ opacity: 0, scale: 0.93, y: -8 }}
            transition={{ duration: 0.28, ease: [0.45, 0.02, 0.2, 1] }}
            style={{
              position: 'fixed',
              top: popoverPos.top,
              right: popoverPos.right,
              width: 388,
              maxWidth: 'calc(100vw - 24px)',
              zIndex: 990,
              transformOrigin: 'top right',
              background: token.colorBgElevated,
              borderRadius: token.borderRadiusLG,
              boxShadow: token.boxShadowSecondary,
              border: `1px solid ${token.colorBorderSecondary}`,
              padding: '10px 12px',
            }}
          >
            <UpdateQueuePanel mode="popover" onCollapse={closeQueuePopoverWithClear} />
          </motion.div>
        )}
      </AnimatePresence>

      {/* 超宽屏（>= 2020px）停靠在右侧纯空白边距区域：0 遮挡、0 挤压卡片 */}
      <AnimatePresence
        initial={false}
        onExitComplete={() => useUIStore.getState().onQueuePanelExitComplete()}
      >
        {isUltrawide && queueJobs.length > 0 && !queueCollapsed && (
          <motion.div
            key="ultrawide-docked-update-queue"
            initial={{ opacity: 0, scale: 0.94, y: -10 }}
            animate={{ opacity: 1, scale: 1, y: 0 }}
            exit={{ opacity: 0, scale: 0.94, y: -10 }}
            transition={{ duration: 0.32, ease: [0.45, 0.02, 0.2, 1] }}
            style={{
              position: 'fixed',
              top: 80,
              right: 'max(16px, calc((100vw - 1280px) / 2 - 392px))',
              width: 376,
              zIndex: 90,
              transformOrigin: 'top right',
            }}
          >
            <UpdateQueuePanel mode="docked" />
          </motion.div>
        )}
      </AnimatePresence>

      {/* 全局只读 xterm.js 实时原始日志终端弹窗 */}
      <UpdateLogModal />
      <HostMirrorModal />
      <RegistryCredentialModal
        open={Boolean(activeRegCredTarget)}
        trigger="update"
        pendingImage={activeRegCredTarget?.imageRef || undefined}
        existingCreds={globalRegCredsQuery.data?.items ?? []}
        onClose={() => useUIStore.getState().setActiveRegCredTarget(null)}
        onSaved={() => {
          const pendingJobId = activeRegCredTarget?.jobId
          useUIStore.getState().setActiveRegCredTarget(null)
          void qc.invalidateQueries({ queryKey: ['regCreds'] })
          if (pendingJobId) {
            void api
              .retryUpdateJob(pendingJobId)
              .then((next) => {
                const st = useUIStore.getState()
                st.dismissQueueJob(pendingJobId)
                st.upsertUpdateJob(next)
                void qc.invalidateQueries({ queryKey: ['updates'] })
              })
              .catch(showApiError)
          }
        }}
      />
      <CreateContainerModal />
    </Layout>
  )
}
