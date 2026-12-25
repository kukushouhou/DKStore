import { useEffect, useMemo, useState } from 'react'
import {
  Badge,
  Button,
  Card,
  Empty,
  Flex,
  Grid,
  Input,
  Popconfirm,
  Segmented,
  Space,
  Spin,
  Tag,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import {
  CaretRightOutlined,
  DeleteOutlined,
  DownOutlined,
  EditOutlined,
  ExpandAltOutlined,
  ExportOutlined,
  HddOutlined,
  PlusOutlined,
  PoweroffOutlined,
  ReloadOutlined,
  RightOutlined,
  SearchOutlined,
  SettingOutlined,
  ShrinkOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router'
import {
  api,
  showApiError,
  type AppCardItem,
  type AppRuntimeTree,
  type ContainerRuntimeStat,
  type LifecycleAction,
  type ServiceItem,
} from '../api/client'
import AppIconAvatar from '../components/AppIconAvatar'
import ContainerMetaModal from '../components/ContainerMetaModal'
import DeleteAppModal from '../components/DeleteAppModal'
import { formatHostEndpoint, formatShortNames } from '../components/noticeUtils'
import ProjectUpdateModal from '../components/ProjectUpdateModal'
import StatusNoticeBar, { type StatusNoticeRow } from '../components/StatusNoticeBar'
import VersionPickerModal from '../components/VersionPickerModal'
import {
  buildMetaContextFromTree,
  pickUserTagColor,
  resolveTreeAccessUrl,
  resolveTreeChildContainerUrl,
  type MetaModalContext,
} from '../components/metaUtils'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'

function formatMem(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 MB'
  const mb = bytes / (1024 * 1024)
  if (mb >= 1024) {
    return `${(mb / 1024).toFixed(2)} GB`
  }
  return `${mb >= 10 ? mb.toFixed(0) : mb.toFixed(1)} MB`
}

function mergeFastWithCachedStats(
  fastItems: AppRuntimeTree[],
  statsItems?: AppRuntimeTree[],
): AppRuntimeTree[] {
  if (!statsItems || statsItems.length === 0) return fastItems
  const appStatsByKey = new Map<string, AppRuntimeTree>()
  for (const sApp of statsItems) {
    if (sApp.statsReady !== false) {
      appStatsByKey.set(sApp.key, sApp)
    }
  }
  if (appStatsByKey.size === 0) return fastItems

  return fastItems.map((fApp) => {
    const prevApp = appStatsByKey.get(fApp.key)
    if (!prevApp) return fApp
    const cMap = new Map<string, ContainerRuntimeStat>()
    for (const sc of prevApp.containers) {
      cMap.set(sc.id || sc.name, sc)
    }
    let cpuSum = 0
    let memSum = 0
    let allRunningHadStats = true
    const mergedContainers = fApp.containers.map((fc) => {
      const prevC = cMap.get(fc.id || fc.name)
      if (fc.state !== 'running') return fc
      // 仅复用之前本身处于运行态的采样值，避免刚启动的容器把停止态的 0.0% / 0 MB 当作已就绪数据展示
      if (!prevC || prevC.state !== 'running') {
        allRunningHadStats = false
        return fc
      }
      cpuSum += prevC.cpuPercent
      memSum += prevC.memUsage
      return {
        ...fc,
        cpuPercent: prevC.cpuPercent,
        memUsage: prevC.memUsage,
        memLimit: prevC.memLimit,
      }
    })
    return {
      ...fApp,
      cpuPercent: Math.round(cpuSum * 100) / 100,
      memUsage: memSum,
      statsReady: allRunningHadStats,
      containers: mergedContainers,
    }
  })
}

function isContainerStoppableState(state?: string): boolean {
  const s = (state || '').trim().toLowerCase()
  return s === 'running' || s === 'restarting' || s === 'paused'
}

export default function ContainersPage() {
  const { locale, t } = useI18n()
  const { token } = theme.useToken()
  const screens = Grid.useBreakpoint()
  const isMobile = screens.sm === false
  const qc = useQueryClient()
  const navigate = useNavigate()
  const openCreateModal = useUIStore((s) => s.openCreateModal)

  const [hostFilter, setHostFilter] = useState<string>('')
  const [stateFilter, setStateFilter] = useState<'all' | 'running' | 'stopped'>('all')
  const [tagFilter, setTagFilter] = useState<string>('')
  const [keyword, setKeyword] = useState('')
  const [collapsedKeys, setCollapsedKeys] = useState<Record<string, boolean>>({})
  const [deletingApp, setDeletingApp] = useState<AppRuntimeTree | null>(null)
  const [actingSlots, setActingSlots] = useState<Record<string, LifecycleAction>>({})
  const [loadingConfigKey, setLoadingConfigKey] = useState<string>('')
  const [configProjectApp, setConfigProjectApp] = useState<AppCardItem | null>(null)
  const [configSingleTarget, setConfigSingleTarget] = useState<{
    app: AppCardItem
    service: ServiceItem
  } | null>(null)
  const [editingTarget, setEditingTarget] = useState<{
    appKey: string
    containerMetaKey?: string
  } | null>(null)
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000))

  useEffect(() => {
    const id = setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 30000)
    return () => clearInterval(id)
  }, [])

  const hostsQuery = useQuery({
    queryKey: ['hosts', locale],
    queryFn: api.listHosts,
  })

  const effectiveHostFilter = useMemo(() => {
    if (!hostFilter) return ''
    const list = hostsQuery.data?.items
    if (!list) return hostFilter
    return list.some((h) => h.id === hostFilter) ? hostFilter : ''
  }, [hostFilter, hostsQuery.data?.items])

  // 本地已收录快照（纯 SQLite 读取，零远程连接等待，首次进入毫秒级直出）
  const cachedQuery = useQuery({
    queryKey: ['containers-cached', effectiveHostFilter],
    queryFn: () => api.listContainers(effectiveHostFilter || undefined, { cached: true }),
    staleTime: 30000,
  })

  // 实时快速列表（跳过慢速 stats 采样，更新最新启停状态）
  const fastQuery = useQuery({
    queryKey: ['containers-fast', effectiveHostFilter],
    queryFn: () => api.listContainers(effectiveHostFilter || undefined, { withStats: false }),
    staleTime: 10000,
  })

  // 完整实时资源占用轮询（异步补齐 CPU / 内存并在后台定时刷新，同时写回本地快照）
  const statsQuery = useQuery({
    queryKey: ['containers', effectiveHostFilter],
    queryFn: () => api.listContainers(effectiveHostFilter || undefined, { withStats: true }),
    refetchInterval: 10000,
  })

  const hosts = useMemo(() => {
    const base = hostsQuery.data?.items ?? []
    const liveCandidates = [
      { list: statsQuery.data?.hosts, at: statsQuery.dataUpdatedAt },
      { list: fastQuery.data?.hosts, at: fastQuery.dataUpdatedAt },
      { list: cachedQuery.data?.hosts, at: cachedQuery.dataUpdatedAt },
    ]
      .filter((c) => c.list && c.list.length > 0)
      .sort((a, b) => b.at - a.at)
    const freshestLive = liveCandidates[0]
    if (freshestLive && freshestLive.at >= (hostsQuery.dataUpdatedAt || 0)) {
      return freshestLive.list!
    }
    return base.length > 0 ? base : (freshestLive?.list ?? [])
  }, [
    cachedQuery.data?.hosts,
    cachedQuery.dataUpdatedAt,
    fastQuery.data?.hosts,
    fastQuery.dataUpdatedAt,
    hostsQuery.data?.items,
    hostsQuery.dataUpdatedAt,
    statsQuery.data?.hosts,
    statsQuery.dataUpdatedAt,
  ])

  const offlineHostNotice = useMemo(() => {
    const offline = hosts.filter(
      (h) => (!effectiveHostFilter || h.id === effectiveHostFilter) && h.status === 'offline',
    )
    if (offline.length === 0) return null
    const title =
      offline.length === 1
        ? t.home.hostOfflineSingle
        : t.home.hostOfflineMulti.replace('{count}', String(offline.length))
    const names = formatShortNames(
      offline.map((h) => h.name),
      t.home.nameListSep,
      t.home.nameListMore,
    )
    const summary =
      offline.length === 1
        ? `${offline[0].name} (${formatHostEndpoint(offline[0], t.home.localHostEndpoint)}) · ${
            offline[0].lastError || t.home.hostOfflineDefaultReason
          }`
        : `${names} · ${t.home.hostOfflineMultiSummary}`
    const rows: StatusNoticeRow[] = offline.map((h) => ({
      key: h.id,
      name: h.name,
      sub: formatHostEndpoint(h, t.home.localHostEndpoint),
      reason: h.lastError || t.home.hostOfflineDefaultReason,
      actionText: t.home.hostOfflineFixRow,
      onAction: () => navigate('/hosts'),
    }))
    return { title, summary, rows }
  }, [
    effectiveHostFilter,
    hosts,
    navigate,
    t.home.hostOfflineDefaultReason,
    t.home.hostOfflineFixRow,
    t.home.hostOfflineMulti,
    t.home.hostOfflineMultiSummary,
    t.home.hostOfflineSingle,
    t.home.localHostEndpoint,
    t.home.nameListMore,
    t.home.nameListSep,
  ])

  const { rawTrees, isShowingCached } = useMemo(() => {
    const statsItems = statsQuery.data?.items
    const fastItems = fastQuery.data?.items
    const cachedItems = cachedQuery.data?.items
    if (statsItems && (!fastItems || statsQuery.dataUpdatedAt >= fastQuery.dataUpdatedAt)) {
      return { rawTrees: statsItems, isShowingCached: false }
    }
    if (fastItems) {
      return {
        rawTrees: mergeFastWithCachedStats(fastItems, statsItems ?? cachedItems),
        isShowingCached: false,
      }
    }
    if (cachedItems && cachedItems.length > 0) {
      return { rawTrees: cachedItems, isShowingCached: true }
    }
    return { rawTrees: statsItems ?? cachedItems ?? [], isShowingCached: false }
  }, [
    cachedQuery.data?.items,
    fastQuery.data?.items,
    fastQuery.dataUpdatedAt,
    statsQuery.data?.items,
    statsQuery.dataUpdatedAt,
  ])

  const distinctHostCount = useMemo(() => {
    const ids = new Set<string>()
    for (const h of hosts) ids.add(h.id)
    for (const a of rawTrees) {
      if (a.hostId) ids.add(a.hostId)
    }
    return ids.size
  }, [hosts, rawTrees])

  // 当存在多台设备且处于「全部设备」视图时，独立展示「所属设备」列；单设备或已筛选具体设备时自动收起冗余列
  const showHostCol = distinctHostCount > 1 && !effectiveHostFilter

  const origAppByKey = useMemo(() => {
    const map = new Map<string, AppRuntimeTree>()
    for (const app of rawTrees) {
      map.set(app.key, app)
    }
    return map
  }, [rawTrees])

  const tableMinWidth = showHostCol ? 1000 : 840
  const gridTemplateColumns = showHostCol
    ? 'minmax(240px, 2.25fr) minmax(128px, 1fr) minmax(154px, 1.15fr) minmax(112px, 0.85fr) minmax(124px, 0.9fr) minmax(146px, 1.3fr) 104px'
    : 'minmax(260px, 2.35fr) minmax(154px, 1.15fr) minmax(116px, 0.9fr) minmax(128px, 0.95fr) minmax(176px, 1.5fr) 104px'

  const rawUnhealthyByAppKey = useMemo(() => {
    const map = new Map<string, ContainerRuntimeStat[]>()
    for (const app of rawTrees) {
      const bad = app.containers.filter((c) => c.state === 'running' && c.health === 'unhealthy')
      if (bad.length > 0) {
        map.set(app.key, bad)
      }
    }
    return map
  }, [rawTrees])

  const allTagsPool = useMemo(
    () =>
      statsQuery.data?.allTags ??
      fastQuery.data?.allTags ??
      cachedQuery.data?.allTags ??
      [],
    [cachedQuery.data?.allTags, fastQuery.data?.allTags, statsQuery.data?.allTags],
  )

  const tagCounts = useMemo(() => {
    const counts = new Map<string, number>()
    for (const app of rawTrees) {
      const set = new Set<string>()
      for (const tg of app.meta?.tags ?? []) {
        if (tg.trim()) set.add(tg.trim())
      }
      for (const c of app.containers) {
        for (const tg of c.meta?.tags ?? []) {
          if (tg.trim()) set.add(tg.trim())
        }
      }
      for (const tg of set) {
        counts.set(tg, (counts.get(tg) ?? 0) + 1)
      }
    }
    return Array.from(counts.entries()).sort((a, b) => a[0].localeCompare(b[0]))
  }, [rawTrees])

  const effectiveTagFilter = useMemo(
    () => (tagFilter && tagCounts.some(([tg]) => tg === tagFilter) ? tagFilter : ''),
    [tagCounts, tagFilter],
  )

  const counts = useMemo(() => {
    let all = 0
    let running = 0
    let stopped = 0
    for (const app of rawTrees) {
      for (const c of app.containers) {
        all++
        if (isContainerStoppableState(c.state)) running++
        else stopped++
      }
    }
    return { all, running, stopped }
  }, [rawTrees])

  const filteredTrees = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    const result: AppRuntimeTree[] = []
    for (const app of rawTrees) {
      const appTags = app.meta?.tags ?? []
      if (effectiveTagFilter) {
        const appHasTag = appTags.includes(effectiveTagFilter)
        const anyChildHasTag = app.containers.some((c) =>
          c.meta?.tags?.includes(effectiveTagFilter),
        )
        if (!appHasTag && !anyChildHasTag) continue
      }

      const appAlias = (app.meta?.alias || '').toLowerCase()
      const appOrHostMatches = q
        ? app.name.toLowerCase().includes(q) ||
          appAlias.includes(q) ||
          appTags.some((tg) => tg.toLowerCase().includes(q)) ||
          app.hostName.toLowerCase().includes(q)
        : true

      const appHasActiveTag = effectiveTagFilter ? appTags.includes(effectiveTagFilter) : true

      const matchedContainers = app.containers.filter((c) => {
        const isActive = isContainerStoppableState(c.state)
        if (stateFilter === 'running' && !isActive) return false
        if (stateFilter === 'stopped' && isActive) return false
        if (effectiveTagFilter && !appHasActiveTag && !c.meta?.tags?.includes(effectiveTagFilter)) {
          return false
        }
        if (!q) return true
        if (appOrHostMatches) return true
        const cAlias = (c.meta?.alias || '').toLowerCase()
        const cTags = c.meta?.tags ?? []
        return (
          c.name.toLowerCase().includes(q) ||
          cAlias.includes(q) ||
          cTags.some((tg) => tg.toLowerCase().includes(q)) ||
          (c.service && c.service.toLowerCase().includes(q)) ||
          c.image.toLowerCase().includes(q)
        )
      })
      if (matchedContainers.length > 0) {
        result.push({
          ...app,
          containers: matchedContainers,
        })
      }
    }
    return result
  }, [rawTrees, stateFilter, effectiveTagFilter, keyword])

  const multiContainerKeys = useMemo(
    () => filteredTrees.filter((a) => (a.totalCount || a.containers.length) > 1).map((a) => a.key),
    [filteredTrees],
  )

  const allCollapsed =
    multiContainerKeys.length > 0 && multiContainerKeys.every((k) => Boolean(collapsedKeys[k]))

  const toggleAll = () => {
    if (allCollapsed) {
      setCollapsedKeys({})
    } else {
      const next: Record<string, boolean> = {}
      for (const k of multiContainerKeys) {
        next[k] = true
      }
      setCollapsedKeys(next)
    }
  }

  const toggleOne = (key: string) => {
    setCollapsedKeys((prev) => ({ ...prev, [key]: !prev[key] }))
  }

  const handleRefresh = () => {
    void cachedQuery.refetch()
    void fastQuery.refetch()
    void statsQuery.refetch()
  }

  const isRefreshing = fastQuery.isFetching || statsQuery.isFetching
  const isInitialLoading =
    rawTrees.length === 0 && fastQuery.isPending && statsQuery.isPending

  const formatUptime = (c: ContainerRuntimeStat): string => {
    if (!isContainerStoppableState(c.state)) {
      return t.containers.stateStopped
    }
    if (c.uptime) {
      const cleaned = c.uptime.replace(/\s*\([^)]*\)\s*$/, '').trim()
      if (locale === 'zh-CN' && /^up\s+/i.test(cleaned)) {
        const body = cleaned.replace(/^up\s+/i, '').trim()
        if (/^about an hour/i.test(body)) return '已运行 1 小时'
        if (/^about a minute/i.test(body) || /^less than a second/i.test(body)) return t.containers.uptimeJustNow
        const m = body.match(/^(\d+)\s+(second|minute|hour|day|week|month|year)s?/i)
        if (m) {
          const n = Number(m[1])
          const unit = m[2].toLowerCase()
          if (unit === 'day') return `已运行 ${n} 天`
          if (unit === 'week') return `已运行 ${n * 7} 天`
          if (unit === 'month') return `已运行 ${n * 30} 天`
          if (unit === 'year') return `已运行 ${n * 365} 天`
          if (unit === 'hour') return `已运行 ${n} 小时`
          if (unit === 'minute') return `已运行 ${n} 分钟`
          return t.containers.uptimeJustNow
        }
      }
      if (cleaned) return cleaned
    }
    if (c.startedAt && c.startedAt > 0) {
      const diff = Math.max(0, nowSec - c.startedAt)
      const days = Math.floor(diff / 86400)
      const hours = Math.floor((diff % 86400) / 3600)
      const mins = Math.floor((diff % 3600) / 60)
      if (days > 0) {
        return t.containers.uptimeDaysHours.replace('{d}', String(days)).replace('{h}', String(hours))
      }
      if (hours > 0) {
        return t.containers.uptimeHoursMins.replace('{h}', String(hours)).replace('{m}', String(mins))
      }
      if (mins > 0) {
        return t.containers.uptimeMins.replace('{m}', String(mins))
      }
      return t.containers.uptimeJustNow
    }
    return t.containers.stateRunning
  }

  const formatProjectUptime = (app: AppRuntimeTree): string => {
    const runningList = app.containers.filter((c) => isContainerStoppableState(c.state))
    if (runningList.length === 0) return t.containers.stateStopped
    const withStarted = runningList.filter((c) => c.startedAt && c.startedAt > 0)
    if (withStarted.length > 0) {
      const oldest = withStarted.reduce((acc, cur) =>
        (cur.startedAt ?? 0) < (acc.startedAt ?? 0) ? cur : acc,
      )
      return formatUptime(oldest)
    }
    return formatUptime(runningList[0])
  }

  const renderUnhealthyTooltip = (c: ContainerRuntimeStat) => {
    const streak = c.healthFailingStreak ?? 0
    const hasCode = typeof c.healthExitCode === 'number'
    let titleText = t.containers.healthUnhealthyTitleDefault
    if (streak > 0 && hasCode) {
      titleText = t.containers.healthUnhealthyTitleStreakCode
        .replace('{streak}', String(streak))
        .replace('{code}', String(c.healthExitCode))
    } else if (streak > 0) {
      titleText = t.containers.healthUnhealthyTitleStreak.replace('{streak}', String(streak))
    } else if (hasCode) {
      titleText = t.containers.healthUnhealthyTitleCode.replace('{code}', String(c.healthExitCode))
    }
    const detailText = (c.healthLog || '').trim() || t.containers.healthUnhealthyNoLog
    return (
      <div style={{ lineHeight: 1.5 }}>
        <div style={{ fontWeight: 500, marginBottom: 2 }}>{titleText}</div>
        <div
          style={{
            fontFamily: token.fontFamilyCode,
            fontSize: token.fontSizeSM,
            opacity: 0.88,
            overflowWrap: 'anywhere',
          }}
        >
          {detailText}
        </div>
      </div>
    )
  }

  const renderProjectUnhealthyTooltip = (badList: ContainerRuntimeStat[]) => {
    if (badList.length === 1) {
      const only = badList[0]
      const cLabel = (only.meta?.alias || '').trim() || only.name
      return (
        <div style={{ lineHeight: 1.5 }}>
          <div style={{ fontWeight: 600, marginBottom: 4 }}>{cLabel}</div>
          {renderUnhealthyTooltip(only)}
        </div>
      )
    }
    return (
      <div style={{ lineHeight: 1.5 }}>
        <div style={{ fontWeight: 600, marginBottom: 6 }}>
          {t.containers.projectUnhealthyTitle.replace('{count}', String(badList.length))}
        </div>
        <Flex vertical gap={6}>
          {badList.map((c) => {
            const cLabel = (c.meta?.alias || '').trim() || c.name
            const detail = (c.healthLog || '').trim() || t.containers.healthUnhealthyNoLog
            return (
              <div key={c.id || c.name}>
                <div style={{ fontWeight: 500 }}>{cLabel}</div>
                <div
                  style={{
                    fontFamily: token.fontFamilyCode,
                    fontSize: token.fontSizeSM,
                    opacity: 0.88,
                    overflowWrap: 'anywhere',
                  }}
                >
                  {detail}
                </div>
              </div>
            )
          })}
        </Flex>
      </div>
    )
  }

  const renderProjectUnhealthyTag = (appKey: string) => {
    const badList = rawUnhealthyByAppKey.get(appKey)
    if (!badList || badList.length === 0) return null
    const label =
      badList.length > 1
        ? t.containers.healthUnhealthyCount.replace('{count}', String(badList.length))
        : t.containers.healthUnhealthy
    return (
      <Tooltip
        title={renderProjectUnhealthyTooltip(badList)}
        styles={{ root: { maxWidth: 380 } }}
      >
        <Tag
          color="error"
          onClick={(e) => e.stopPropagation()}
          style={{ margin: 0, cursor: 'help', whiteSpace: 'nowrap', flexShrink: 0 }}
        >
          {label}
        </Tag>
      </Tooltip>
    )
  }

  const renderStateCell = (c: ContainerRuntimeStat) => {
    if (c.state === 'running') {
      return (
        <Space size={6} align="center" style={{ whiteSpace: 'nowrap' }}>
          <Badge
            status="success"
            text={<span style={{ whiteSpace: 'nowrap' }}>{t.containers.stateRunning}</span>}
          />
          {c.health === 'healthy' && (
            <Tag color="success" style={{ margin: 0, whiteSpace: 'nowrap' }}>
              {t.containers.healthHealthy}
            </Tag>
          )}
          {c.health === 'unhealthy' && (
            <Tooltip title={renderUnhealthyTooltip(c)} styles={{ root: { maxWidth: 360 } }}>
              <Tag color="error" style={{ margin: 0, cursor: 'help', whiteSpace: 'nowrap' }}>
                {t.containers.healthUnhealthy}
              </Tag>
            </Tooltip>
          )}
          {c.health === 'starting' && (
            <Tag color="processing" style={{ margin: 0, whiteSpace: 'nowrap' }}>
              {t.containers.healthStarting}
            </Tag>
          )}
        </Space>
      )
    }
    if (c.state === 'restarting') {
      return (
        <Badge
          status="warning"
          text={<span style={{ whiteSpace: 'nowrap' }}>{t.containers.stateRestarting}</span>}
        />
      )
    }
    if (c.state === 'paused') {
      return (
        <Badge
          status="warning"
          text={<span style={{ whiteSpace: 'nowrap' }}>{t.containers.statePaused}</span>}
        />
      )
    }
    return (
      <Badge
        status="default"
        text={<span style={{ whiteSpace: 'nowrap' }}>{t.containers.stateStopped}</span>}
      />
    )
  }

  const renderHostCell = (hostName: string, muted = false) => (
    <Flex align="center" gap={6} style={{ minWidth: 0, paddingRight: 8, opacity: muted ? 0.65 : 1 }}>
      <HddOutlined style={{ color: token.colorTextTertiary, fontSize: token.fontSizeSM, flexShrink: 0 }} />
      <Typography.Text
        type="secondary"
        style={{ fontSize: token.fontSizeSM }}
        ellipsis={{ tooltip: hostName }}
      >
        {hostName}
      </Typography.Text>
    </Flex>
  )

  const renderImageCell = (image: string) => (
    <Tooltip title={image}>
      <Typography.Text
        type="secondary"
        style={{
          fontSize: token.fontSizeSM,
          fontFamily: token.fontFamilyCode,
          maxWidth: '100%',
          display: 'inline-block',
        }}
        ellipsis
      >
        {image}
      </Typography.Text>
    </Tooltip>
  )

  const editingMetaContext: MetaModalContext | null = useMemo(() => {
    if (!editingTarget) return null
    const tree = rawTrees.find((a) => a.key === editingTarget.appKey)
    if (!tree) return null
    const targetC = editingTarget.containerMetaKey
      ? tree.containers.find(
          (c) =>
            (c.metaKey || `${tree.key}/ctr/${c.name}`) === editingTarget.containerMetaKey,
        )
      : undefined
    return buildMetaContextFromTree(tree, targetC, t.metaModal.wholeProject)
  }, [editingTarget, rawTrees, t.metaModal.wholeProject])

  const renderResourceCell = (
    isRunning: boolean,
    statsReady: boolean,
    cpuPercent: number,
    memUsage: number,
    strong = false,
  ) => {
    if (!isRunning) {
      return <Typography.Text style={{ fontSize: token.fontSizeSM }}>-</Typography.Text>
    }
    if (!statsReady) {
      return (
        <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
          {t.containers.statsLoading}
        </Typography.Text>
      )
    }
    return (
      <div style={{ lineHeight: 1.4, whiteSpace: 'nowrap' }}>
        <div style={{ whiteSpace: 'nowrap' }}>
          <Typography.Text
            type="secondary"
            style={{ fontSize: token.fontSizeSM, marginRight: 6 }}
          >
            {t.containers.cpuLabel}
          </Typography.Text>
          <Typography.Text
            strong={strong}
            style={{ fontSize: token.fontSizeSM, fontFamily: token.fontFamilyCode }}
          >
            {`${cpuPercent.toFixed(1)}%`}
          </Typography.Text>
        </div>
        <div style={{ whiteSpace: 'nowrap' }}>
          <Typography.Text
            type="secondary"
            style={{ fontSize: token.fontSizeSM, marginRight: 6 }}
          >
            {t.containers.memLabel}
          </Typography.Text>
          <Typography.Text
            type="secondary"
            style={{ fontSize: token.fontSizeSM, fontFamily: token.fontFamilyCode }}
          >
            {formatMem(memUsage)}
          </Typography.Text>
        </div>
      </div>
    )
  }

  const renderEditIconBtn = (onClick: (e: React.MouseEvent) => void) => (
    <Tooltip title={t.containers.editInfoTip}>
      <Button
        type="text"
        size="small"
        aria-label={t.containers.editInfoTip}
        icon={<EditOutlined style={{ fontSize: 13 }} />}
        onClick={onClick}
        style={{
          width: 22,
          height: 22,
          minWidth: 22,
          padding: 0,
          color: token.colorTextTertiary,
          flexShrink: 0,
        }}
      />
    </Tooltip>
  )

  const renderUserTags = (tags?: string[]) => {
    if (!tags || tags.length === 0) return null
    return tags.map((tg) => {
      const active = effectiveTagFilter === tg
      return (
        <Tag
          key={tg}
          variant={active ? 'solid' : 'filled'}
          color={active ? 'blue' : pickUserTagColor(tg)}
          onClick={(e) => {
            e.stopPropagation()
            setTagFilter((prev) => (prev === tg ? '' : tg))
          }}
          style={{ margin: 0, cursor: 'pointer', userSelect: 'none', flexShrink: 0 }}
        >
          {tg}
        </Tag>
      )
    })
  }

  const renderOpenIconBtn = (url: string | null) => {
    if (!url) return null
    const tip = t.containers.openWebTip.replace('{url}', url)
    return (
      <Tooltip title={tip}>
        <Button
          type="text"
          size="small"
          aria-label={tip}
          icon={<ExportOutlined />}
          href={url}
          target="_blank"
          rel="noopener noreferrer"
          onClick={(e) => e.stopPropagation()}
          style={{ color: token.colorTextSecondary }}
        />
      </Tooltip>
    )
  }

  const handleOpenEditConfig = async (tree: AppRuntimeTree) => {
    if (loadingConfigKey) return
    setLoadingConfigKey(tree.key)
    try {
      const card = await api.getApp(tree.key)
      const allSvcs = card.allServices?.length ? card.allServices : card.services
      const totalCnt = card.totalServiceCount ?? allSvcs.length
      if (totalCnt >= 2) {
        setConfigProjectApp(card)
      } else {
        const svc = allSvcs[0]
        if (svc) {
          setConfigSingleTarget({ app: card, service: svc })
        }
      }
    } catch (e) {
      showApiError(e)
    } finally {
      setLoadingConfigKey('')
    }
  }

  const renderEditConfigBtn = (tree: AppRuntimeTree) => {
    if (tree.source === 'vendor_managed') return null
    return (
      <Tooltip title={t.containers.editConfigTip}>
        <Button
          type="text"
          size="small"
          aria-label={t.containers.editConfigTip}
          loading={loadingConfigKey === tree.key}
          icon={<SettingOutlined />}
          onClick={(e) => {
            e.stopPropagation()
            void handleOpenEditConfig(tree)
          }}
          style={{ color: token.colorTextSecondary }}
        />
      </Tooltip>
    )
  }

  const isAppOrSlotBusy = (slotPrefix: string, appKey: string): boolean => {
    if (actingSlots[slotPrefix]) return true
    if (actingSlots[`proj::${appKey}`] || actingSlots[`single::${appKey}`]) return true
    if (slotPrefix === `proj::${appKey}`) {
      const childPrefix = `child::${appKey}::`
      return Object.keys(actingSlots).some((k) => k.startsWith(childPrefix))
    }
    return false
  }

  const executeLifecycle = async (
    slotPrefix: string,
    action: LifecycleAction,
    appKey: string,
    displayName: string,
    isProjectTarget: boolean,
    container?: ContainerRuntimeStat,
  ) => {
    if (isAppOrSlotBusy(slotPrefix, appKey)) return
    setActingSlots((prev) => ({ ...prev, [slotPrefix]: action }))
    try {
      await api.controlAppLifecycle({
        appKey,
        containerId: container?.id || undefined,
        containerName: container?.name || undefined,
        serviceName: container?.service || undefined,
        action,
      })
      const msgTpl = isProjectTarget
        ? action === 'start'
          ? t.lifecycle.startedProjectMsg
          : action === 'stop'
            ? t.lifecycle.stoppedProjectMsg
            : t.lifecycle.restartedProjectMsg
        : action === 'start'
          ? t.lifecycle.startedMsg
          : action === 'stop'
            ? t.lifecycle.stoppedMsg
            : t.lifecycle.restartedMsg
      message.success(msgTpl.replace('{name}', displayName))
      void qc.invalidateQueries({ queryKey: ['overview'] })
      handleRefresh()
    } catch (e) {
      showApiError(e)
    } finally {
      setActingSlots((prev) => {
        const copy = { ...prev }
        delete copy[slotPrefix]
        return copy
      })
    }
  }

  const renderLifecycleTopBtns = (
    slotPrefix: string,
    appKey: string,
    displayName: string,
    isProjectTarget: boolean,
    running: boolean,
    container?: ContainerRuntimeStat,
  ) => {
    const activeAction = actingSlots[slotPrefix]
    const targetBusy = isAppOrSlotBusy(slotPrefix, appKey)
    if (!running) {
      const tip = isProjectTarget ? t.lifecycle.startProject : t.lifecycle.startContainer
      const confirmText = (
        isProjectTarget ? t.lifecycle.confirmStartProject : t.lifecycle.confirmStart
      ).replace('{name}', displayName)
      return (
        <Space size={2}>
          <Popconfirm
            placement="left"
            title={confirmText}
            okText={t.lifecycle.ok}
            cancelText={t.lifecycle.cancel}
            onConfirm={(e) => {
              e?.stopPropagation()
              return executeLifecycle(
                slotPrefix,
                'start',
                appKey,
                displayName,
                isProjectTarget,
                container,
              )
            }}
            onCancel={(e) => e?.stopPropagation()}
            onPopupClick={(e) => e.stopPropagation()}
          >
            <Tooltip title={tip}>
              <Button
                type="text"
                size="small"
                aria-label={tip}
                loading={activeAction === 'start'}
                disabled={targetBusy && activeAction !== 'start'}
                icon={<CaretRightOutlined />}
                onClick={(e) => e.stopPropagation()}
                style={{ color: token.colorSuccess }}
              />
            </Tooltip>
          </Popconfirm>
        </Space>
      )
    }

    const restartTip = isProjectTarget ? t.lifecycle.restartProject : t.lifecycle.restartContainer
    const stopTip = isProjectTarget ? t.lifecycle.stopProject : t.lifecycle.stopContainer
    const restartConfirm = (
      isProjectTarget ? t.lifecycle.confirmRestartProject : t.lifecycle.confirmRestart
    ).replace('{name}', displayName)
    const stopConfirm = (
      isProjectTarget ? t.lifecycle.confirmStopProject : t.lifecycle.confirmStop
    ).replace('{name}', displayName)

    return (
      <Space size={2}>
        <Popconfirm
          placement="left"
          title={restartConfirm}
          okText={t.lifecycle.ok}
          cancelText={t.lifecycle.cancel}
          onConfirm={(e) => {
            e?.stopPropagation()
            return executeLifecycle(
              slotPrefix,
              'restart',
              appKey,
              displayName,
              isProjectTarget,
              container,
            )
          }}
          onCancel={(e) => e?.stopPropagation()}
          onPopupClick={(e) => e.stopPropagation()}
        >
          <Tooltip title={restartTip}>
            <Button
              type="text"
              size="small"
              aria-label={restartTip}
              loading={activeAction === 'restart'}
              disabled={targetBusy && activeAction !== 'restart'}
              icon={<ReloadOutlined />}
              onClick={(e) => e.stopPropagation()}
              style={{ color: token.colorTextSecondary }}
            />
          </Tooltip>
        </Popconfirm>

        <Popconfirm
          placement="left"
          title={stopConfirm}
          okText={t.lifecycle.ok}
          cancelText={t.lifecycle.cancel}
          okButtonProps={{ danger: true }}
          onConfirm={(e) => {
            e?.stopPropagation()
            return executeLifecycle(
              slotPrefix,
              'stop',
              appKey,
              displayName,
              isProjectTarget,
              container,
            )
          }}
          onCancel={(e) => e?.stopPropagation()}
          onPopupClick={(e) => e.stopPropagation()}
        >
          <Tooltip title={stopTip}>
            <Button
              type="text"
              size="small"
              aria-label={stopTip}
              loading={activeAction === 'stop'}
              disabled={targetBusy && activeAction !== 'stop'}
              icon={<PoweroffOutlined />}
              onClick={(e) => e.stopPropagation()}
              style={{ color: token.colorWarning }}
            />
          </Tooltip>
        </Popconfirm>
      </Space>
    )
  }

  if (!hostsQuery.isPending && hosts.length === 0) {
    return (
      <Card style={{ textAlign: 'center', padding: '48px 16px' }}>
        <Empty description={t.home.emptyNoHosts}>
          <Button type="primary" icon={<PlusOutlined />} onClick={() => navigate('/hosts')}>
            {t.home.emptyNoHostsBtn}
          </Button>
        </Empty>
      </Card>
    )
  }

  return (
    <Space orientation="vertical" size="large" style={{ width: '100%' }}>
      <Flex justify="space-between" align="center" wrap gap={12}>
        <Space size={10} align="center" wrap>
          <Typography.Title level={3} style={{ margin: 0 }}>
            {t.containers.title}
          </Typography.Title>
          {isShowingCached && isRefreshing && (
            <Tag icon={<SyncOutlined spin />} color="processing" style={{ margin: 0 }}>
              {t.containers.syncingLiveBadge}
            </Tag>
          )}
        </Space>
        <Space wrap>
          {multiContainerKeys.length > 0 && (
            <Button
              icon={allCollapsed ? <ExpandAltOutlined /> : <ShrinkOutlined />}
              onClick={toggleAll}
            >
              {allCollapsed ? t.containers.expandAll : t.containers.collapseAll}
            </Button>
          )}
          <Button
            icon={<ReloadOutlined spin={isRefreshing} />}
            loading={isRefreshing && isInitialLoading}
            onClick={handleRefresh}
          >
            {t.containers.refresh}
          </Button>
          <Button
            type="primary"
            icon={<PlusOutlined />}
            onClick={() => openCreateModal(effectiveHostFilter || undefined)}
          >
            {t.containers.createBtn}
          </Button>
        </Space>
      </Flex>

      {/* 筛选工具栏 */}
      <Flex justify="space-between" align="center" wrap gap={12}>
        <Space wrap size={12}>
          {hosts.length > 1 && (
            <Segmented
              value={effectiveHostFilter}
              onChange={(v) => setHostFilter(String(v))}
              options={[
                { label: t.containers.allHosts, value: '' },
                ...hosts.map((h) => ({ label: h.name, value: h.id })),
              ]}
            />
          )}
          <Segmented
            value={stateFilter}
            onChange={(v) => setStateFilter(v as 'all' | 'running' | 'stopped')}
            options={[
              {
                label: t.containers.filterAll.replace('{count}', String(counts.all)),
                value: 'all',
              },
              {
                label: t.containers.filterRunning.replace('{count}', String(counts.running)),
                value: 'running',
              },
              {
                label: t.containers.filterStopped.replace('{count}', String(counts.stopped)),
                value: 'stopped',
              },
            ]}
          />
          {tagCounts.length > 0 && (
            <Segmented
              value={effectiveTagFilter}
              onChange={(v) => setTagFilter(String(v))}
              options={[
                { label: t.containers.allTags, value: '' },
                ...tagCounts.map(([tg, cnt]) => ({
                  label: `${tg} (${cnt})`,
                  value: tg,
                })),
              ]}
            />
          )}
        </Space>
        <Input
          allowClear
          prefix={<SearchOutlined />}
          placeholder={t.containers.searchPlaceholder}
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          style={{ width: 280, maxWidth: '100%' }}
        />
      </Flex>

      {offlineHostNotice && (
        <StatusNoticeBar
          level="error"
          title={offlineHostNotice.title}
          summary={offlineHostNotice.summary}
          expandText={t.home.noticeExpand}
          collapseText={t.home.noticeCollapse}
          actionText={t.home.hostOfflineGoHosts}
          onAction={() => navigate('/hosts')}
          rows={offlineHostNotice.rows}
        />
      )}

      {isInitialLoading ? (
        <Flex justify="center" style={{ padding: 48 }}>
          <Spin />
        </Flex>
      ) : filteredTrees.length === 0 ? (
        <Card>
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t.containers.empty} />
        </Card>
      ) : isMobile ? (
        <Flex vertical gap={10}>
          {filteredTrees.map((app) => {
            const origApp = origAppByKey.get(app.key) ?? app
            const totalProjectCount = origApp.totalCount || origApp.containers.length
            const isProject = totalProjectCount > 1
            const isNarrowedByFilter =
              isProject &&
              Boolean(keyword.trim() || effectiveTagFilter || stateFilter !== 'all') &&
              app.containers.length < totalProjectCount
            const collapsed =
              collapsedKeys[app.key] !== undefined
                ? Boolean(collapsedKeys[app.key])
                : isNarrowedByFilter
                  ? false
                  : false
            const statsReady = app.statsReady !== false
            const appAlias = (app.meta?.alias || '').trim()
            const appTitle = appAlias || app.name
            const hasAppAlias = Boolean(appAlias && appAlias !== app.name)
            const appUrl = resolveTreeAccessUrl(origApp)

            if (!isProject && app.containers.length === 1) {
              const c = app.containers[0]
              const isRunning = c.state === 'running'
              const isStoppable = isContainerStoppableState(c.state)
              const isSingleProject = app.source === 'compose' || app.source === 'dsm_project'
              const canDelete = app.source !== 'vendor_managed'
              return (
                <Card key={app.key} size="small" styles={{ body: { padding: 12 } }}>
                  <Flex align="flex-start" justify="space-between" gap={8}>
                    <Flex align="center" gap={10} style={{ minWidth: 0, flex: 1 }}>
                      <AppIconAvatar
                        name={appTitle}
                        fallbackColorSeed={app.name}
                        iconUrl={app.iconUrl || c.iconUrl}
                        size={36}
                      />
                      <div style={{ minWidth: 0, flex: 1 }}>
                        <Flex align="center" gap={4} style={{ minWidth: 0 }}>
                          <Typography.Text strong ellipsis={{ tooltip: appTitle }}>
                            {appTitle}
                          </Typography.Text>
                          {renderEditIconBtn(() => setEditingTarget({ appKey: app.key }))}
                        </Flex>
                        <Flex wrap="wrap" align="center" gap={6} style={{ marginTop: 3 }}>
                          {hasAppAlias && (
                            <Typography.Text
                              type="secondary"
                              style={{
                                fontSize: token.fontSizeSM,
                                fontFamily: token.fontFamilyCode,
                              }}
                            >
                              {app.name}
                            </Typography.Text>
                          )}
                          <Tag
                            variant="filled"
                            color={
                              app.source === 'dsm_project'
                                ? 'geekblue'
                                : app.source === 'compose'
                                  ? 'blue'
                                  : app.source === 'vendor_managed'
                                    ? 'purple'
                                    : undefined
                            }
                            style={{ margin: 0 }}
                          >
                            {app.source === 'dsm_project'
                              ? t.home.tagDSM
                              : app.source === 'compose'
                                ? t.home.tagCompose
                                : app.source === 'vendor_managed'
                                  ? t.home.tagVendor
                                  : t.home.tagStandalone}
                          </Tag>
                          {renderUserTags(app.meta?.tags ?? c.meta?.tags)}
                        </Flex>
                      </div>
                    </Flex>
                    <Space size={2} style={{ flexShrink: 0 }}>
                      {canDelete &&
                        renderLifecycleTopBtns(
                          `single::${app.key}`,
                          app.key,
                          appTitle,
                          isSingleProject,
                          isStoppable,
                          isSingleProject ? undefined : c,
                        )}
                      {renderOpenIconBtn(appUrl)}
                      {canDelete && renderEditConfigBtn(app)}
                      {canDelete && (
                        <Button
                          type="text"
                          danger
                          size="small"
                          aria-label={
                            app.source === 'compose' || app.source === 'dsm_project'
                              ? t.containers.deleteProjectBtn
                              : t.containers.deleteContainerBtn
                          }
                          icon={<DeleteOutlined />}
                          onClick={() => setDeletingApp(app)}
                        />
                      )}
                    </Space>
                  </Flex>
                  <Flex
                    wrap="wrap"
                    align="center"
                    gap={8}
                    style={{
                      marginTop: 10,
                      paddingTop: 8,
                      borderTop: `1px solid ${token.colorSplit}`,
                      fontSize: token.fontSizeSM,
                      color: token.colorTextSecondary,
                    }}
                  >
                    {renderStateCell(c)}
                    {showHostCol && <span style={{ whiteSpace: 'nowrap' }}>· {app.hostName}</span>}
                    <span style={{ whiteSpace: 'nowrap' }}>· {formatUptime(c)}</span>
                    {isRunning && (
                      <span style={{ whiteSpace: 'nowrap', fontFamily: token.fontFamilyCode }}>
                        · {statsReady ? `${c.cpuPercent.toFixed(1)}% / ${formatMem(c.memUsage)}` : t.containers.statsLoading}
                      </span>
                    )}
                  </Flex>
                </Card>
              )
            }

            const allRunning = app.runningCount === totalProjectCount && totalProjectCount > 0
            const someRunning = app.runningCount > 0 && app.runningCount < totalProjectCount
            const canDeleteProject = app.source !== 'vendor_managed'

            return (
              <Card key={app.key} size="small" styles={{ body: { padding: 0 } }} style={{ overflow: 'hidden' }}>
                <div
                  onClick={() => toggleOne(app.key)}
                  style={{
                    padding: 12,
                    cursor: 'pointer',
                    background: collapsed ? 'transparent' : token.colorFillAlter,
                  }}
                >
                  <Flex align="flex-start" justify="space-between" gap={8}>
                    <Flex align="center" gap={8} style={{ minWidth: 0, flex: 1 }}>
                      <Typography.Text type="secondary" style={{ fontSize: 11, flexShrink: 0 }}>
                        {collapsed ? <RightOutlined /> : <DownOutlined />}
                      </Typography.Text>
                      <AppIconAvatar
                        name={appTitle}
                        fallbackColorSeed={app.name}
                        iconUrl={app.iconUrl}
                        size={36}
                      />
                      <div style={{ minWidth: 0, flex: 1 }}>
                        <Flex align="center" gap={4} style={{ minWidth: 0 }}>
                          <Typography.Text strong ellipsis={{ tooltip: appTitle }}>
                            {appTitle}
                          </Typography.Text>
                          {renderEditIconBtn((e) => {
                            e.stopPropagation()
                            setEditingTarget({ appKey: app.key })
                          })}
                        </Flex>
                        <Flex wrap="wrap" align="center" gap={6} style={{ marginTop: 3 }}>
                          <Tag variant="filled" color="blue" style={{ margin: 0 }}>
                            {t.containers.projectTag.replace('{count}', String(totalProjectCount))}
                          </Tag>
                          {renderUserTags(app.meta?.tags)}
                        </Flex>
                      </div>
                    </Flex>
                    <Space size={2} style={{ flexShrink: 0 }} onClick={(e) => e.stopPropagation()}>
                      {canDeleteProject &&
                        renderLifecycleTopBtns(
                          `proj::${app.key}`,
                          app.key,
                          appTitle,
                          true,
                          app.runningCount > 0 ||
                            origApp.containers.some((c) => isContainerStoppableState(c.state)),
                        )}
                      {renderOpenIconBtn(appUrl)}
                      {canDeleteProject && renderEditConfigBtn(app)}
                      {canDeleteProject && (
                        <Button
                          type="text"
                          danger
                          size="small"
                          aria-label={t.containers.deleteProjectBtn}
                          icon={<DeleteOutlined />}
                          onClick={() => setDeletingApp(app)}
                        />
                      )}
                    </Space>
                  </Flex>

                  <Flex
                    wrap="wrap"
                    align="center"
                    gap={8}
                    style={{
                      marginTop: 10,
                      paddingTop: 8,
                      borderTop: `1px solid ${token.colorSplit}`,
                      fontSize: token.fontSizeSM,
                      color: token.colorTextSecondary,
                    }}
                  >
                    <Badge
                      status={allRunning ? 'success' : someRunning ? 'warning' : 'default'}
                      text={
                        <Typography.Text
                          style={{
                            fontSize: token.fontSizeSM,
                            fontWeight: 500,
                            whiteSpace: 'nowrap',
                            color: allRunning
                              ? token.colorSuccess
                              : someRunning
                                ? token.colorWarning
                                : token.colorTextSecondary,
                          }}
                        >
                          {t.containers.runningBadge
                            .replace('{running}', String(app.runningCount))
                            .replace('{total}', String(totalProjectCount))}
                        </Typography.Text>
                      }
                    />
                    {renderProjectUnhealthyTag(app.key)}
                    {showHostCol && <span style={{ whiteSpace: 'nowrap' }}>· {app.hostName}</span>}
                    <span style={{ whiteSpace: 'nowrap' }}>· {formatProjectUptime(origApp)}</span>
                    {app.runningCount > 0 && (
                      <span style={{ whiteSpace: 'nowrap', fontFamily: token.fontFamilyCode }}>
                        · {statsReady ? `${app.cpuPercent.toFixed(1)}% / ${formatMem(app.memUsage)}` : t.containers.statsLoading}
                      </span>
                    )}
                  </Flex>
                </div>

                {!collapsed && (
                  <div style={{ borderTop: `1px solid ${token.colorBorderSecondary}` }}>
                    {app.containers.map((c, idx) => {
                      const isLastChild = idx === app.containers.length - 1
                      const isRunning = c.state === 'running'
                      const isStoppable = isContainerStoppableState(c.state)
                      const cAlias = (c.meta?.alias || '').trim()
                      const cTitle = cAlias || c.name
                      const hasCAlias = Boolean(cAlias && cAlias !== c.name)
                      const cUrl = resolveTreeChildContainerUrl(origApp, c)
                      const cMetaKey = c.metaKey || `${app.key}/ctr/${c.name}`
                      return (
                        <div
                          key={c.id || c.name}
                          style={{
                            padding: '10px 12px 10px 20px',
                            background: token.colorFillQuaternary,
                            borderBottom: isLastChild
                              ? 'none'
                              : `1px solid ${token.colorBorderSecondary}`,
                          }}
                        >
                          <Flex align="center" justify="space-between" gap={8}>
                            <Flex align="center" gap={6} style={{ minWidth: 0, flex: 1 }}>
                              <Typography.Text
                                type="secondary"
                                style={{ fontFamily: token.fontFamilyCode, flexShrink: 0 }}
                              >
                                {isLastChild ? '└─' : '├─'}
                              </Typography.Text>
                              <Typography.Text
                                strong
                                ellipsis={{ tooltip: cTitle }}
                                style={{ fontSize: token.fontSizeSM }}
                              >
                                {cTitle}
                              </Typography.Text>
                              {renderEditIconBtn(() =>
                                setEditingTarget({
                                  appKey: app.key,
                                  containerMetaKey: cMetaKey,
                                }),
                              )}
                            </Flex>
                            <Space size={2} style={{ flexShrink: 0 }}>
                              {canDeleteProject &&
                                renderLifecycleTopBtns(
                                  `child::${app.key}::${c.id || c.name}`,
                                  app.key,
                                  cTitle,
                                  false,
                                  isStoppable,
                                  c,
                                )}
                              {renderOpenIconBtn(cUrl)}
                            </Space>
                          </Flex>
                          {(hasCAlias || (c.meta?.tags?.length ?? 0) > 0) && (
                            <Flex
                              wrap="wrap"
                              align="center"
                              gap={6}
                              style={{ marginTop: 3, paddingLeft: 22 }}
                            >
                              {hasCAlias && (
                                <Typography.Text
                                  type="secondary"
                                  style={{
                                    fontSize: token.fontSizeSM,
                                    fontFamily: token.fontFamilyCode,
                                  }}
                                >
                                  {c.name}
                                </Typography.Text>
                              )}
                              {renderUserTags(c.meta?.tags)}
                            </Flex>
                          )}
                          <Flex
                            wrap="wrap"
                            align="center"
                            gap={8}
                            style={{
                              marginTop: 4,
                              paddingLeft: 22,
                              fontSize: token.fontSizeSM,
                              color: token.colorTextSecondary,
                            }}
                          >
                            {renderStateCell(c)}
                            <span style={{ whiteSpace: 'nowrap' }}>· {formatUptime(c)}</span>
                            {isRunning && (
                              <span style={{ whiteSpace: 'nowrap', fontFamily: token.fontFamilyCode }}>
                                · {statsReady ? `${c.cpuPercent.toFixed(1)}% / ${formatMem(c.memUsage)}` : t.containers.statsLoading}
                              </span>
                            )}
                          </Flex>
                        </div>
                      )
                    })}
                  </div>
                )}
              </Card>
            )
          })}
        </Flex>
      ) : (
        <Card styles={{ body: { padding: 0 } }} style={{ overflow: 'hidden' }}>
          <div style={{ overflowX: 'auto', WebkitOverflowScrolling: 'touch' }}>
            <div style={{ minWidth: tableMinWidth }}>
              {/* 统一表头（分屏窄窗口自动横向滚动并保持右侧操作列贴边固定，严禁中文竖排挤压） */}
              <div
                style={{
                  display: 'grid',
                  gridTemplateColumns,
                  alignItems: 'center',
                  columnGap: 12,
                  padding: '12px 16px',
                  background: token.colorFillAlter,
                  borderBottom: `1px solid ${token.colorBorderSecondary}`,
                  fontSize: token.fontSizeSM,
                  fontWeight: 600,
                  color: token.colorTextSecondary,
                  whiteSpace: 'nowrap',
                }}
              >
                <div style={{ minWidth: 0 }}>{t.containers.colName}</div>
                {showHostCol && <div style={{ minWidth: 0 }}>{t.containers.colHost}</div>}
                <div style={{ minWidth: 0 }}>{t.containers.colState}</div>
                <div style={{ minWidth: 0 }}>{t.containers.colUptime}</div>
                <div style={{ minWidth: 0 }}>{t.containers.colResource}</div>
                <div style={{ minWidth: 0 }}>{t.containers.colImage}</div>
                <div
                  style={{
                    textAlign: 'right',
                    whiteSpace: 'nowrap',
                    position: 'sticky',
                    right: 0,
                    zIndex: 2,
                    padding: '12px 16px 12px 10px',
                    margin: '-12px -16px -12px 0',
                    background: `linear-gradient(${token.colorFillAlter}, ${token.colorFillAlter}), ${token.colorBgContainer}`,
                    boxShadow: `-1px 0 0 ${token.colorSplit}`,
                  }}
                >
                  {t.containers.colActions}
                </div>
              </div>

              {/* 树状双行列表 */}
              {filteredTrees.map((app, appIdx) => {
                const origApp = origAppByKey.get(app.key) ?? app
                const totalProjectCount = origApp.totalCount || origApp.containers.length
                const isProject = totalProjectCount > 1
                const isNarrowedByFilter =
                  isProject &&
                  Boolean(keyword.trim() || effectiveTagFilter || stateFilter !== 'all') &&
                  app.containers.length < totalProjectCount
                const collapsed =
                  collapsedKeys[app.key] !== undefined
                    ? Boolean(collapsedKeys[app.key])
                    : isNarrowedByFilter
                      ? false
                      : false
                const isLastApp = appIdx === filteredTrees.length - 1
                const statsReady = app.statsReady !== false
                const appAlias = (app.meta?.alias || '').trim()
                const appTitle = appAlias || app.name
                const hasAppAlias = Boolean(appAlias && appAlias !== app.name)
                const appUrl = resolveTreeAccessUrl(origApp)

                // 单容器项目行（标准双行：左侧 38px 真实图标撑满两行 + 双行名称标签 + 双行 CPU/内存）
                if (!isProject && app.containers.length === 1) {
                  const c = app.containers[0]
                  const isRunning = c.state === 'running'
                  const isStoppable = isContainerStoppableState(c.state)
                  const isSingleProject = app.source === 'compose' || app.source === 'dsm_project'
                  const canDelete = app.source !== 'vendor_managed'
                  return (
                    <div
                      key={app.key}
                      style={{
                        display: 'grid',
                        gridTemplateColumns,
                        alignItems: 'center',
                        columnGap: 12,
                        padding: '12px 16px',
                        borderBottom: isLastApp
                          ? 'none'
                          : `1px solid ${token.colorBorderSecondary}`,
                        fontSize: token.fontSize,
                      }}
                    >
                      <div style={{ minWidth: 0 }}>
                        <Flex
                          align="center"
                          gap={12}
                          style={{ paddingLeft: 22, paddingRight: 4, minWidth: 0 }}
                        >
                          <AppIconAvatar
                            name={appTitle}
                            fallbackColorSeed={app.name}
                            iconUrl={app.iconUrl || c.iconUrl}
                            size={38}
                          />
                          <div style={{ minWidth: 0, flex: 1 }}>
                            <Flex align="center" gap={4} style={{ minWidth: 0 }}>
                              <Typography.Text
                                strong
                                ellipsis={{ tooltip: appTitle }}
                                style={{ fontSize: token.fontSize }}
                              >
                                {appTitle}
                              </Typography.Text>
                              {renderEditIconBtn(() => setEditingTarget({ appKey: app.key }))}
                            </Flex>
                            <Flex wrap="wrap" align="center" gap={6} style={{ marginTop: 3 }}>
                              {hasAppAlias && (
                                <Typography.Text
                                  type="secondary"
                                  style={{
                                    fontSize: token.fontSizeSM,
                                    fontFamily: token.fontFamilyCode,
                                  }}
                                >
                                  {app.name}
                                </Typography.Text>
                              )}
                              <Tag
                                variant="filled"
                                color={
                                  app.source === 'dsm_project'
                                    ? 'geekblue'
                                    : app.source === 'compose'
                                      ? 'blue'
                                      : app.source === 'vendor_managed'
                                        ? 'purple'
                                        : undefined
                                }
                                style={{ margin: 0, flexShrink: 0 }}
                              >
                                {app.source === 'dsm_project'
                                  ? t.home.tagDSM
                                  : app.source === 'compose'
                                    ? t.home.tagCompose
                                    : app.source === 'vendor_managed'
                                      ? t.home.tagVendor
                                      : t.home.tagStandalone}
                              </Tag>
                              {renderUserTags(app.meta?.tags ?? c.meta?.tags)}
                            </Flex>
                          </div>
                        </Flex>
                      </div>
                      {showHostCol && <div style={{ minWidth: 0 }}>{renderHostCell(app.hostName)}</div>}
                      <div style={{ minWidth: 0 }}>{renderStateCell(c)}</div>
                      <div style={{ minWidth: 0, whiteSpace: 'nowrap' }}>
                        <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                          {formatUptime(c)}
                        </Typography.Text>
                      </div>
                      <div style={{ minWidth: 0 }}>
                        {renderResourceCell(isRunning, statsReady, c.cpuPercent, c.memUsage)}
                      </div>
                      <div style={{ minWidth: 0 }}>{renderImageCell(c.image)}</div>
                      <div
                        style={{
                          textAlign: 'right',
                          position: 'sticky',
                          right: 0,
                          zIndex: 1,
                          alignSelf: 'stretch',
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'flex-end',
                          padding: '12px 16px 12px 10px',
                          margin: '-12px -16px -12px 0',
                          background: token.colorBgContainer,
                          boxShadow: `-1px 0 0 ${token.colorSplit}`,
                        }}
                      >
                        {!appUrl && !canDelete ? (
                          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                            -
                          </Typography.Text>
                        ) : !canDelete ? (
                          <Space size={2}>{renderOpenIconBtn(appUrl)}</Space>
                        ) : (
                          <Flex vertical align="flex-end" gap={2}>
                            {renderLifecycleTopBtns(
                              `single::${app.key}`,
                              app.key,
                              appTitle,
                              isSingleProject,
                              isStoppable,
                              isSingleProject ? undefined : c,
                            )}
                            <Space size={2}>
                              {renderOpenIconBtn(appUrl)}
                              {renderEditConfigBtn(app)}
                              <Tooltip
                                title={
                                  app.source === 'compose' || app.source === 'dsm_project'
                                    ? t.containers.deleteProjectBtn
                                    : t.containers.deleteContainerBtn
                                }
                              >
                                <Button
                                  type="text"
                                  danger
                                  size="small"
                                  aria-label={
                                    app.source === 'compose' || app.source === 'dsm_project'
                                      ? t.containers.deleteProjectBtn
                                      : t.containers.deleteContainerBtn
                                  }
                                  icon={<DeleteOutlined />}
                                  onClick={() => setDeletingApp(app)}
                                />
                              </Tooltip>
                            </Space>
                          </Flex>
                        )}
                      </div>
                    </div>
                  )
                }

                // 多容器项目父节点 + 子容器行
                const allRunning = app.runningCount === totalProjectCount && totalProjectCount > 0
                const someRunning = app.runningCount > 0 && app.runningCount < totalProjectCount
                const uniqueImages = Array.from(
                  new Set(app.containers.map((c) => c.image).filter(Boolean)),
                )
                const canDeleteProject = app.source !== 'vendor_managed'
                const parentStickyBg = collapsed
                  ? token.colorBgContainer
                  : `linear-gradient(${token.colorFillAlter}, ${token.colorFillAlter}), ${token.colorBgContainer}`

                return (
                  <div
                    key={app.key}
                    style={{
                      borderBottom: isLastApp
                        ? 'none'
                        : `1px solid ${token.colorBorderSecondary}`,
                    }}
                  >
                    {/* 父节点行 */}
                    <div
                      onClick={() => toggleOne(app.key)}
                      style={{
                        display: 'grid',
                        gridTemplateColumns,
                        alignItems: 'center',
                        columnGap: 12,
                        padding: '12px 16px',
                        cursor: 'pointer',
                        background: collapsed ? 'transparent' : token.colorFillAlter,
                        borderBottom: collapsed
                          ? 'none'
                          : `1px solid ${token.colorBorderSecondary}`,
                        fontSize: token.fontSize,
                      }}
                    >
                      <div style={{ minWidth: 0 }}>
                        <Flex align="center" gap={10} style={{ paddingRight: 4, minWidth: 0 }}>
                          <Typography.Text
                            type="secondary"
                            style={{
                              fontSize: token.fontSizeSM,
                              width: 12,
                              display: 'inline-block',
                              flexShrink: 0,
                            }}
                          >
                            {collapsed ? <RightOutlined /> : <DownOutlined />}
                          </Typography.Text>
                          <AppIconAvatar
                            name={appTitle}
                            fallbackColorSeed={app.name}
                            iconUrl={app.iconUrl}
                            size={38}
                          />
                          <div style={{ minWidth: 0, flex: 1 }}>
                            <Flex align="center" gap={4} style={{ minWidth: 0 }}>
                              <Typography.Text
                                strong
                                ellipsis={{ tooltip: appTitle }}
                                style={{ fontSize: token.fontSize }}
                              >
                                {appTitle}
                              </Typography.Text>
                              {renderEditIconBtn((e) => {
                                e.stopPropagation()
                                setEditingTarget({ appKey: app.key })
                              })}
                            </Flex>
                            <Flex wrap="wrap" align="center" gap={6} style={{ marginTop: 3 }}>
                              {hasAppAlias && (
                                <Typography.Text
                                  type="secondary"
                                  style={{
                                    fontSize: token.fontSizeSM,
                                    fontFamily: token.fontFamilyCode,
                                  }}
                                >
                                  {app.name}
                                </Typography.Text>
                              )}
                              <Tag variant="filled" color="blue" style={{ margin: 0, flexShrink: 0 }}>
                                {t.containers.projectTag.replace('{count}', String(totalProjectCount))}
                              </Tag>
                              {renderUserTags(app.meta?.tags)}
                            </Flex>
                          </div>
                        </Flex>
                      </div>
                      {showHostCol && <div style={{ minWidth: 0 }}>{renderHostCell(app.hostName)}</div>}
                      <div style={{ minWidth: 0 }}>
                        <Space size={6} align="center" style={{ whiteSpace: 'nowrap' }}>
                          <Badge
                            status={allRunning ? 'success' : someRunning ? 'warning' : 'default'}
                            text={
                              <Typography.Text
                                style={{
                                  fontSize: token.fontSizeSM,
                                  fontWeight: 500,
                                  whiteSpace: 'nowrap',
                                  color: allRunning
                                    ? token.colorSuccess
                                    : someRunning
                                      ? token.colorWarning
                                      : token.colorTextSecondary,
                                }}
                              >
                                {t.containers.runningBadge
                                  .replace('{running}', String(app.runningCount))
                                  .replace('{total}', String(totalProjectCount))}
                              </Typography.Text>
                            }
                          />
                          {renderProjectUnhealthyTag(app.key)}
                        </Space>
                      </div>
                      <div style={{ minWidth: 0, whiteSpace: 'nowrap' }}>
                        <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                          {formatProjectUptime(origApp)}
                        </Typography.Text>
                      </div>
                      <div style={{ minWidth: 0 }}>
                        {renderResourceCell(
                          app.runningCount > 0,
                          statsReady,
                          app.cpuPercent,
                          app.memUsage,
                          true,
                        )}
                      </div>
                      <div style={{ minWidth: 0 }}>
                        {uniqueImages.length === 1 ? (
                          renderImageCell(uniqueImages[0])
                        ) : (
                          <Tooltip
                            title={
                              <div
                                style={{
                                  fontFamily: token.fontFamilyCode,
                                  fontSize: token.fontSizeSM,
                                }}
                              >
                                {uniqueImages.map((img) => (
                                  <div key={img}>{img}</div>
                                ))}
                              </div>
                            }
                          >
                            <Typography.Text
                              type="secondary"
                              style={{
                                fontSize: token.fontSizeSM,
                                color: token.colorTextTertiary,
                                whiteSpace: 'nowrap',
                              }}
                            >
                              {t.containers.projectImagesCount.replace(
                                '{count}',
                                String(uniqueImages.length),
                              )}
                            </Typography.Text>
                          </Tooltip>
                        )}
                      </div>
                      <div
                        style={{
                          textAlign: 'right',
                          position: 'sticky',
                          right: 0,
                          zIndex: 1,
                          alignSelf: 'stretch',
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'flex-end',
                          padding: '12px 16px 12px 10px',
                          margin: '-12px -16px -12px 0',
                          background: parentStickyBg,
                          boxShadow: `-1px 0 0 ${token.colorSplit}`,
                        }}
                      >
                        {!appUrl && !canDeleteProject ? (
                          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                            -
                          </Typography.Text>
                        ) : !canDeleteProject ? (
                          <Space size={2} onClick={(e) => e.stopPropagation()}>
                            {renderOpenIconBtn(appUrl)}
                          </Space>
                        ) : (
                          <Flex
                            vertical
                            align="flex-end"
                            gap={2}
                            onClick={(e) => e.stopPropagation()}
                          >
                            {renderLifecycleTopBtns(
                              `proj::${app.key}`,
                              app.key,
                              appTitle,
                              true,
                              app.runningCount > 0 ||
                                origApp.containers.some((c) => isContainerStoppableState(c.state)),
                            )}
                            <Space size={2}>
                              {renderOpenIconBtn(appUrl)}
                              {renderEditConfigBtn(app)}
                              <Tooltip title={t.containers.deleteProjectBtn}>
                                <Button
                                  type="text"
                                  danger
                                  size="small"
                                  aria-label={t.containers.deleteProjectBtn}
                                  icon={<DeleteOutlined />}
                                  onClick={() => setDeletingApp(app)}
                                />
                              </Tooltip>
                            </Space>
                          </Flex>
                        )}
                      </div>
                    </div>

                    {/* 展开的子容器行 */}
                    {!collapsed &&
                      app.containers.map((c, idx) => {
                        const isLastChild = idx === app.containers.length - 1
                        const isRunning = c.state === 'running'
                        const isStoppable = isContainerStoppableState(c.state)
                        const cAlias = (c.meta?.alias || '').trim()
                        const cTitle = cAlias || c.name
                        const hasCAlias = Boolean(cAlias && cAlias !== c.name)
                        const cUrl = resolveTreeChildContainerUrl(origApp, c)
                        const cMetaKey = c.metaKey || `${app.key}/ctr/${c.name}`
                        const hasSubLine =
                          hasCAlias ||
                          Boolean(c.service && c.service !== c.name) ||
                          Boolean(c.meta?.tags && c.meta.tags.length > 0)

                        return (
                          <div
                            key={c.id || c.name}
                            style={{
                              display: 'grid',
                              gridTemplateColumns,
                              alignItems: 'center',
                              columnGap: 12,
                              padding: '10px 16px',
                              background: token.colorFillQuaternary,
                              borderBottom: isLastChild
                                ? 'none'
                                : `1px solid ${token.colorBorderSecondary}`,
                              fontSize: token.fontSizeSM,
                            }}
                          >
                            <div style={{ minWidth: 0 }}>
                              <Flex
                                align="center"
                                gap={10}
                                style={{ paddingLeft: 26, paddingRight: 4, minWidth: 0 }}
                              >
                                <Typography.Text
                                  type="secondary"
                                  style={{
                                    fontFamily: token.fontFamilyCode,
                                    userSelect: 'none',
                                    flexShrink: 0,
                                  }}
                                >
                                  {isLastChild ? '└─' : '├─'}
                                </Typography.Text>
                                <AppIconAvatar
                                  name={cTitle}
                                  fallbackColorSeed={c.name}
                                  iconUrl={c.iconUrl}
                                  size={32}
                                />
                                <div style={{ minWidth: 0, flex: 1 }}>
                                  <Flex align="center" gap={4} style={{ minWidth: 0 }}>
                                    <Typography.Text
                                      style={{ fontWeight: 500, fontSize: token.fontSizeSM }}
                                      ellipsis={{ tooltip: cTitle }}
                                    >
                                      {cTitle}
                                    </Typography.Text>
                                    {renderEditIconBtn(() =>
                                      setEditingTarget({
                                        appKey: app.key,
                                        containerMetaKey: cMetaKey,
                                      }),
                                    )}
                                  </Flex>
                                  {hasSubLine && (
                                    <Flex wrap="wrap" align="center" gap={6} style={{ marginTop: 2 }}>
                                      {hasCAlias && (
                                        <Typography.Text
                                          type="secondary"
                                          style={{
                                            fontSize: token.fontSizeSM,
                                            fontFamily: token.fontFamilyCode,
                                          }}
                                        >
                                          {c.name}
                                        </Typography.Text>
                                      )}
                                      {c.service && c.service !== c.name && (
                                        <Tag variant="filled" style={{ margin: 0, flexShrink: 0 }}>
                                          {c.service}
                                        </Tag>
                                      )}
                                      {renderUserTags(c.meta?.tags)}
                                    </Flex>
                                  )}
                                </div>
                              </Flex>
                            </div>
                            {showHostCol && (
                              <div style={{ minWidth: 0 }}>{renderHostCell(app.hostName, true)}</div>
                            )}
                            <div style={{ minWidth: 0 }}>{renderStateCell(c)}</div>
                            <div style={{ minWidth: 0, whiteSpace: 'nowrap' }}>
                              <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                                {formatUptime(c)}
                              </Typography.Text>
                            </div>
                            <div style={{ minWidth: 0 }}>
                              {renderResourceCell(isRunning, statsReady, c.cpuPercent, c.memUsage)}
                            </div>
                            <div style={{ minWidth: 0 }}>{renderImageCell(c.image)}</div>
                            <div
                              style={{
                                textAlign: 'right',
                                position: 'sticky',
                                right: 0,
                                zIndex: 1,
                                alignSelf: 'stretch',
                                display: 'flex',
                                alignItems: 'center',
                                justifyContent: 'flex-end',
                                padding: '10px 16px 10px 10px',
                                margin: '-10px -16px -10px 0',
                                background: `linear-gradient(${token.colorFillQuaternary}, ${token.colorFillQuaternary}), ${token.colorBgContainer}`,
                                boxShadow: `-1px 0 0 ${token.colorSplit}`,
                              }}
                            >
                              {!canDeleteProject ? (
                                renderOpenIconBtn(cUrl)
                              ) : cUrl ? (
                                <Flex vertical align="flex-end" gap={2}>
                                  {renderLifecycleTopBtns(
                                    `child::${app.key}::${c.id || c.name}`,
                                    app.key,
                                    cTitle,
                                    false,
                                    isStoppable,
                                    c,
                                  )}
                                  <Space size={2}>{renderOpenIconBtn(cUrl)}</Space>
                                </Flex>
                              ) : (
                                renderLifecycleTopBtns(
                                  `child::${app.key}::${c.id || c.name}`,
                                  app.key,
                                  cTitle,
                                  false,
                                  isStoppable,
                                  c,
                                )
                              )}
                            </div>
                          </div>
                        )
                      })}
                  </div>
                )
              })}
            </div>
          </div>
        </Card>
      )}

      <ContainerMetaModal
        open={Boolean(editingMetaContext)}
        context={editingMetaContext}
        allTags={allTagsPool}
        onClose={() => setEditingTarget(null)}
        onSaved={handleRefresh}
      />

      <DeleteAppModal
        open={Boolean(deletingApp)}
        appKey={deletingApp?.key ?? ''}
        appName={deletingApp?.name ?? ''}
        hostName={deletingApp?.hostName ?? ''}
        source={deletingApp?.source ?? 'standalone'}
        isProjectHint={
          // NOTE: Compose/群晖项目已由 source 准确判定；不额外穿透裁剪前的 origApp，极罕见“非项目多容器筛选剩 1 个”不影响删除安全。
          Boolean(deletingApp) &&
          (deletingApp!.source === 'compose' ||
            deletingApp!.source === 'dsm_project' ||
            deletingApp!.containers.length > 1)
        }
        onClose={() => setDeletingApp(null)}
        onDeleted={handleRefresh}
      />

      {configProjectApp && (
        <ProjectUpdateModal
          open={Boolean(configProjectApp)}
          app={configProjectApp}
          initialTab="yaml"
          onClose={() => setConfigProjectApp(null)}
          onUpdated={() => {
            void qc.invalidateQueries({ queryKey: ['overview'] })
            handleRefresh()
          }}
        />
      )}

      <VersionPickerModal
        open={Boolean(configSingleTarget)}
        appName={configSingleTarget?.app.appName || configSingleTarget?.app.name || ''}
        subtitle={configSingleTarget?.app.hostName || ''}
        service={configSingleTarget?.service ?? null}
        app={configSingleTarget?.app}
        initialTab="config"
        onClose={() => setConfigSingleTarget(null)}
        onUpdated={() => {
          void qc.invalidateQueries({ queryKey: ['overview'] })
          handleRefresh()
        }}
      />
    </Space>
  )
}
