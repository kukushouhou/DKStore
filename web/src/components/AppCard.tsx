import { useCallback, useMemo, useState } from 'react'
import {
  Alert,
  Badge,
  Button,
  Card,
  ConfigProvider,
  Dropdown,
  Flex,
  Modal,
  Popconfirm,
  Popover,
  Space,
  Tag,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import {
  ArrowRightOutlined,
  CloseCircleFilled,
  DownOutlined,
  EditOutlined,
  ExportOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import { useQueryClient } from '@tanstack/react-query'
import {
  api,
  showApiError,
  type AppCardItem,
  type LifecycleAction,
  type ServiceItem,
  type UpdateJobItem,
} from '../api/client'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'
import AppIconAvatar from './AppIconAvatar'
import ContainerMetaModal from './ContainerMetaModal'
import DeleteAppModal from './DeleteAppModal'
import DetailDrawer from './DetailDrawer'
import {
  buildMetaContextFromCard,
  getHomeCardDisplayInfo,
  pickUserTagColor,
  resolveHomeCardUrl,
} from './metaUtils'
import ProjectUpdateModal from './ProjectUpdateModal'
import StoppedUpdateModal from './StoppedUpdateModal'
import VersionPickerModal from './VersionPickerModal'
import { unwrapConcreteVersion } from './versionUtils'
import {
  EXTRACT_BAR_COLOR,
  getExtractTextColor,
  resolveJobProgressDisplay,
} from '../utils/pullProgress'

function extractJobStructuredError(
  job: UpdateJobItem,
  fallbackTitle: string,
): { title: string; detail: string; action: 'mirror' | 'cred' | '' } {
  if (job.errorTitle) {
    return {
      title: job.errorTitle,
      detail: job.errorDetail || '',
      action: (job.errorAction as 'mirror' | 'cred' | '') || '',
    }
  }
  const raw = (job.errorMsg || job.errorCode || '').trim()
  const idxZh = raw.indexOf('：')
  const idxEn = raw.indexOf(': ')
  if (idxZh > 0 && idxZh <= 20) {
    return {
      title: raw.slice(0, idxZh).trim(),
      detail: raw.slice(idxZh + 1).trim(),
      action: '',
    }
  }
  if (idxEn > 0 && idxEn <= 36) {
    return {
      title: raw.slice(0, idxEn).trim(),
      detail: raw.slice(idxEn + 2).trim(),
      action: '',
    }
  }
  return { title: fallbackTitle.replace(/[:：\s]+$/, ''), detail: raw, action: '' }
}

function extractImageRegistryDomain(imageRef?: string): string {
  const s = (imageRef || '').trim()
  if (!s) return 'docker.io'
  const slash = s.indexOf('/')
  if (slash <= 0) return 'docker.io'
  const first = s.slice(0, slash).toLowerCase()
  if (first.includes('.') || first.includes(':') || first === 'localhost') {
    if (
      first === 'index.docker.io' ||
      first === 'registry-1.docker.io' ||
      first === 'registry.hub.docker.com'
    ) {
      return 'docker.io'
    }
    return first
  }
  return 'docker.io'
}

interface AppCardProps {
  app: AppCardItem
  isChecking?: boolean
  allTags?: string[]
  activeTag?: string
  onTagClick?: (tag: string) => void
  onOpenRegCred?: (registry?: string) => void
  onChanged: () => void
}

export default function AppCard({
  app,
  isChecking = false,
  allTags = [],
  activeTag = '',
  onTagClick,
  onOpenRegCred,
  onChanged,
}: AppCardProps) {
  const { token } = theme.useToken()
  const { t } = useI18n()
  const qc = useQueryClient()

  const activeUpdateJobs = useUIStore((s) => s.activeUpdateJobs)
  const lastFinishedJobs = useUIStore((s) => s.lastFinishedJobs)
  const updateQueueJobs = useUIStore((s) => s.updateQueueJobs)
  const upsertUpdateJob = useUIStore((s) => s.upsertUpdateJob)
  const dismissQueueJob = useUIStore((s) => s.dismissQueueJob)
  const setActiveLogJobId = useUIStore((s) => s.setActiveLogJobId)
  const setActiveMirrorHostId = useUIStore((s) => s.setActiveMirrorHostId)

  const [metaOpen, setMetaOpen] = useState(false)
  const [pickerSvc, setPickerSvc] = useState<ServiceItem | null>(null)
  const [pickerInitialTab, setPickerInitialTab] = useState<'version' | 'config'>('version')
  const [skippingVer, setSkippingVer] = useState(false)
  const [projectModalOpen, setProjectModalOpen] = useState(false)
  const [projectInitialTab, setProjectInitialTab] = useState<'direct' | 'yaml'>('direct')
  const [detailOpen, setDetailOpen] = useState(false)
  const [deleteOpen, setDeleteOpen] = useState(false)
  const [cautionTargetSvc, setCautionTargetSvc] = useState<ServiceItem | null>(null)
  const [stoppedUpdateSvc, setStoppedUpdateSvc] = useState<ServiceItem | null>(null)
  const [stoppedLoadingChoice, setStoppedLoadingChoice] = useState<'keep' | 'start' | null>(null)
  const [pendingLifecycleAction, setPendingLifecycleAction] = useState<LifecycleAction | null>(null)
  const [lifecycleSubmitting, setLifecycleSubmitting] = useState(false)
  const [updatingSvcKey, setUpdatingSvcKey] = useState('')
  const [retryingJobId, setRetryingJobId] = useState<string | null>(null)
  const [expandedErrIds, setExpandedErrIds] = useState<Record<string, boolean>>({})
  const [restoring, setRestoring] = useState(false)
  const [mutingNotFound, setMutingNotFound] = useState(false)

  const isNoUpdate =
    app.group === 'no_update' || app.group === 'up_to_date' || app.group === 'ignored'
  const isCaution = app.group === 'caution'
  const cautionBtnTheme = useMemo(
    () =>
      isCaution
        ? {
            token: { colorPrimary: token.colorWarning },
            components: { Button: { primaryShadow: 'none' } },
          }
        : undefined,
    [isCaution, token.colorWarning],
  )

  const totalServiceCount =
    app.totalServiceCount ?? app.allServices?.length ?? app.services.length
  const isMultiContainer = totalServiceCount >= 2
  const isProjectApp =
    app.source === 'compose' || app.source === 'dsm_project' || isMultiContainer

  const projectName = app.projectName || (isMultiContainer ? app.appName : undefined)
  const { title: displayTitle, subtitle, tags: userTags } = useMemo(
    () => getHomeCardDisplayInfo(app, t.home.projectSubPrefix, t.home.servicesCount),
    [app, t.home.projectSubPrefix, t.home.servicesCount],
  )
  const accessUrl = useMemo(() => resolveHomeCardUrl(app), [app])
  const metaCtx = useMemo(
    () => (metaOpen ? buildMetaContextFromCard(app, t.metaModal.wholeProject) : null),
    [app, metaOpen, t.metaModal.wholeProject],
  )

  const primaryService: ServiceItem | null = useMemo(() => {
    const updatable = app.services.find(
      (s) => (s.kind === 'digest_update' || s.kind === 'version_update') && !s.ignored,
    )
    return updatable ?? app.services[0] ?? app.allServices?.[0] ?? null
  }, [app.allServices, app.services])

  const effIgnoreMode = app.ignoreMode ?? primaryService?.ignoreMode
  const isIgnored = Boolean(app.ignored || app.group === 'ignored' || effIgnoreMode || primaryService?.ignored)
  const effIgnorePrefix = app.ignorePrefix ?? primaryService?.ignorePrefix ?? ''
  const effPolicyMode =
    app.policyMode ??
    primaryService?.policyMode ??
    (effIgnoreMode === 'forever' ? 'forever' : effIgnorePrefix ? 'prefix' : 'all')
  const effIgnoredCount =
    app.ignoredCount ??
    primaryService?.ignoredCount ??
    (effIgnoreMode === 'this_version' && isIgnored ? 1 : 0)

  const activeJobsForApp: UpdateJobItem[] = useMemo(() => {
    const seen = new Set<string>()
    const list: UpdateJobItem[] = []
    for (const s of app.services) {
      const j = activeUpdateJobs[s.key]
      if (j && !seen.has(j.id)) {
        seen.add(j.id)
        list.push(j)
      }
    }
    for (const j of Object.values(updateQueueJobs)) {
      if (
        j.appKey === app.key &&
        (j.status === 'queued' || j.status === 'running') &&
        !seen.has(j.id)
      ) {
        seen.add(j.id)
        list.push(j)
      }
    }
    return list
  }, [activeUpdateJobs, app.key, app.services, updateQueueJobs])

  const failedJobsForApp: UpdateJobItem[] = useMemo(() => {
    const seen = new Set<string>()
    const list: UpdateJobItem[] = []
    for (const s of app.services) {
      const j = lastFinishedJobs[s.key]
      if (j && j.status === 'failed' && !seen.has(j.id)) {
        seen.add(j.id)
        list.push(j)
      }
    }
    for (const j of Object.values(updateQueueJobs)) {
      if (j.appKey === app.key && j.status === 'failed' && !seen.has(j.id)) {
        seen.add(j.id)
        list.push(j)
      }
    }
    return list
  }, [app.key, app.services, lastFinishedJobs, updateQueueJobs])

  const isSvcNotRunning = (svc: ServiceItem | null | undefined): boolean =>
    Boolean(svc?.state && svc.state.trim() && svc.state !== 'running')

  const triggerSingleServiceUpdate = async (svc: ServiceItem, startAfter?: boolean) => {
    setUpdatingSvcKey(svc.key)
    if (startAfter !== undefined) {
      setStoppedLoadingChoice(startAfter ? 'start' : 'keep')
    }
    try {
      const res =
        startAfter !== undefined
          ? await api.startUpdates({ items: [{ serviceKey: svc.key, startAfter }] })
          : await api.startUpdates([svc.key])
      if (res.items && res.items[0]) {
        upsertUpdateJob(res.items[0])
      }
      message.info(t.home.updating)
      setStoppedUpdateSvc(null)
    } catch (e) {
      showApiError(e)
    } finally {
      setUpdatingSvcKey('')
      setStoppedLoadingChoice(null)
      setCautionTargetSvc(null)
    }
  }

  const requestSingleServiceUpdate = (svc: ServiceItem) => {
    if (isSvcNotRunning(svc)) {
      setCautionTargetSvc(null)
      setStoppedUpdateSvc(svc)
      return
    }
    void triggerSingleServiceUpdate(svc)
  }

  const handleRetryFailedJob = async (jobId: string) => {
    setRetryingJobId(jobId)
    try {
      const next = await api.retryUpdateJob(jobId)
      dismissQueueJob(jobId)
      upsertUpdateJob(next)
      message.info(t.home.updating)
    } catch (e) {
      showApiError(e)
    } finally {
      setRetryingJobId(null)
    }
  }

  const handleUpdateClick = () => {
    if (isMultiContainer) {
      setProjectInitialTab('direct')
      setProjectModalOpen(true)
      return
    }
    if (!primaryService) {
      setDetailOpen(true)
      return
    }
    if (isCaution || app.isDatabase || primaryService.category === 'caution') {
      setCautionTargetSvc(primaryService)
      return
    }
    requestSingleServiceUpdate(primaryService)
  }

  const handleUpdateByConfigClick = useCallback(() => {
    if (isMultiContainer) {
      setProjectInitialTab('yaml')
      setProjectModalOpen(true)
      return
    }
    if (primaryService) {
      setPickerInitialTab('config')
      setPickerSvc(primaryService)
    }
  }, [isMultiContainer, primaryService])

  const cardServicesPool = useMemo(
    () => (app.allServices?.length ? app.allServices : app.services),
    [app.allServices, app.services],
  )
  const cardRunning = useMemo(() => {
    const withState = cardServicesPool.filter((s) => Boolean(s.state && s.state.trim()))
    if (withState.length === 0) return true
    return withState.some((s) => s.state === 'running')
  }, [cardServicesPool])

  const handleConfirmLifecycle = async () => {
    if (!pendingLifecycleAction) return
    const action = pendingLifecycleAction
    setLifecycleSubmitting(true)
    try {
      await api.controlAppLifecycle({
        appKey: app.key,
        action,
      })
      const msgTpl = isMultiContainer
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
      message.success(msgTpl.replace('{name}', displayTitle))
      setPendingLifecycleAction(null)
      void qc.invalidateQueries({ queryKey: ['containers'] })
      void qc.invalidateQueries({ queryKey: ['containers-fast'] })
      void qc.invalidateQueries({ queryKey: ['containers-cached'] })
      onChanged()
    } catch (e) {
      showApiError(e)
    } finally {
      setLifecycleSubmitting(false)
    }
  }

  const lifecyclePopTitle = useMemo(() => {
    if (!pendingLifecycleAction) return ''
    const tpl = isMultiContainer
      ? pendingLifecycleAction === 'start'
        ? t.lifecycle.confirmStartProject
        : pendingLifecycleAction === 'stop'
          ? t.lifecycle.confirmStopProject
          : t.lifecycle.confirmRestartProject
      : pendingLifecycleAction === 'start'
        ? t.lifecycle.confirmStart
        : pendingLifecycleAction === 'stop'
          ? t.lifecycle.confirmStop
          : t.lifecycle.confirmRestart
    return tpl.replace('{name}', displayTitle)
  }, [displayTitle, isMultiContainer, pendingLifecycleAction, t.lifecycle])

  const deleteMenuLabel = isProjectApp ? t.home.deleteProjectMenu : t.home.deleteContainerMenu
  const canEditConfig = isMultiContainer || Boolean(primaryService)
  const extendedMenuItems = useMemo(
    () => [
      ...(cardRunning
        ? [
            {
              key: 'restart',
              label: isMultiContainer ? t.lifecycle.restartProject : t.lifecycle.restartContainer,
              onClick: () => setPendingLifecycleAction('restart'),
            },
            {
              key: 'stop',
              label: isMultiContainer ? t.lifecycle.stopProject : t.lifecycle.stopContainer,
              onClick: () => setPendingLifecycleAction('stop'),
            },
          ]
        : [
            {
              key: 'start',
              label: isMultiContainer ? t.lifecycle.startProject : t.lifecycle.startContainer,
              onClick: () => setPendingLifecycleAction('start'),
            },
          ]),
      { type: 'divider' as const },
      ...(canEditConfig
        ? [
            {
              key: 'by-config',
              label: t.home.updateByNewConfigMenu,
              onClick: handleUpdateByConfigClick,
            },
            { type: 'divider' as const },
          ]
        : []),
      {
        key: 'delete',
        label: deleteMenuLabel,
        danger: true,
        onClick: () => setDeleteOpen(true),
      },
    ],
    [
      canEditConfig,
      cardRunning,
      deleteMenuLabel,
      handleUpdateByConfigClick,
      isMultiContainer,
      t.home.updateByNewConfigMenu,
      t.lifecycle.restartContainer,
      t.lifecycle.restartProject,
      t.lifecycle.startContainer,
      t.lifecycle.startProject,
      t.lifecycle.stopContainer,
      t.lifecycle.stopProject,
    ],
  )

  const handleRestoreReminder = async () => {
    setRestoring(true)
    try {
      const targetKeys = app.services.length > 0 ? app.services.map((s) => s.key) : []
      if (targetKeys.length > 0) {
        await api.setIgnore({ serviceKeys: targetKeys, mode: 'all' })
      } else {
        await api.removeIgnoreByApp(app.key)
      }
      message.success(t.ignoreModal.restored)
      void qc.invalidateQueries({ queryKey: ['containers-cached'], refetchType: 'all' })
      void qc.invalidateQueries({ queryKey: ['containers-fast'], refetchType: 'all' })
      void qc.invalidateQueries({ queryKey: ['containers'], refetchType: 'all' })
      onChanged()
    } catch (e) {
      showApiError(e)
    } finally {
      setRestoring(false)
    }
  }

  const handleSkipCurrentVersion = async () => {
    const updatableSvcs = app.services.filter(
      (s) => (s.kind === 'digest_update' || s.kind === 'version_update') && !s.ignored,
    )
    if ((updatableSvcs.length === 0 && ignoreKeys.length === 0) || skippingVer) return
    setSkippingVer(true)
    try {
      let singleSkippedTag = ''
      if (updatableSvcs.length > 0) {
        for (const svc of updatableSvcs) {
          const rawVer = svc.rawTargetVersion || svc.targetVersion || ''
          const cleanTag = unwrapConcreteVersion(rawVer)
          const targetTag =
            cleanTag && !cleanTag.includes(' ') && cleanTag !== t.home.newImageDetected
              ? cleanTag
              : undefined
          if (updatableSvcs.length === 1 && targetTag) {
            singleSkippedTag = targetTag
          }
          await api.setIgnore({
            serviceKeys: [svc.key],
            mode: 'this_version',
            targetTag,
            targetDigest: svc.targetDigest,
          })
        }
      } else {
        const rawVer = primaryService?.rawTargetVersion || tgtVer
        const cleanTag = unwrapConcreteVersion(rawVer)
        const targetTag =
          cleanTag && !cleanTag.includes(' ') && cleanTag !== t.home.newImageDetected
            ? cleanTag
            : undefined
        if (targetTag) singleSkippedTag = targetTag
        await api.setIgnore({
          serviceKeys: ignoreKeys,
          mode: 'this_version',
          targetTag,
          targetDigest: primaryService?.targetDigest,
        })
      }
      message.success(
        singleSkippedTag
          ? t.home.skippedThisVerMsg.replace('{ver}', singleSkippedTag)
          : t.home.skippedGenericMsg,
      )
      onChanged()
    } catch (e) {
      showApiError(e)
    } finally {
      setSkippingVer(false)
    }
  }

  const handleMuteNotFound = async () => {
    const keys = app.services
      .filter((s) => s.kind === 'check_failed' && s.errorKind === 'not_found')
      .map((s) => s.key)
    const targetKeys = keys.length > 0 ? keys : primaryService?.key ? [primaryService.key] : []
    if (targetKeys.length === 0) return
    setMutingNotFound(true)
    try {
      await api.setIgnore({ serviceKeys: targetKeys, mode: 'forever' })
      message.success(t.home.failedIgnoreSaved)
      void qc.invalidateQueries({ queryKey: ['containers-cached'], refetchType: 'all' })
      void qc.invalidateQueries({ queryKey: ['containers-fast'], refetchType: 'all' })
      void qc.invalidateQueries({ queryKey: ['containers'], refetchType: 'all' })
      onChanged()
    } catch (e) {
      showApiError(e)
    } finally {
      setMutingNotFound(false)
    }
  }

  // 角色标签（谨慎分组：数据库 / 消息队列 / 中间件）
  const renderRoleBadge = (svcOverride?: ServiceItem | null) => {
    const target = svcOverride ?? primaryService
    if (!isCaution && !app.isDatabase && target?.category !== 'caution' && !target?.isDatabase) {
      return null
    }
    const rk = target?.roleKind || app.roleKind || primaryService?.roleKind
    let text = ''
    if (rk === 'mq') {
      text = t.home.roleMq
    } else if (rk === 'middleware') {
      text = t.home.roleMiddleware
    } else if (app.isDatabase || rk === 'database' || target?.isDatabase) {
      text = t.home.roleDatabase
    }
    if (!text) return null
    return (
      <Tag variant="filled" color="warning" style={{ margin: 0, flexShrink: 0 }}>
        {text}
      </Tag>
    )
  }

  // 容器未运行状态标识（图标保持原色，消除“停止更新”歧义）
  const renderNotRunningBadge = () => {
    const cardSvcs = app.services?.length ? app.services : []
    const withState = cardSvcs.filter((s) => Boolean(s.state && s.state.trim()))
    if (withState.length === 0) return null
    const stoppedSvcs = withState.filter((s) => s.state !== 'running')
    if (stoppedSvcs.length === 0) return null

    const allStopped = stoppedSvcs.length === withState.length
    const tagNode = (
      <Tag
        variant="filled"
        style={{
          margin: 0,
          flexShrink: 0,
          display: 'inline-flex',
          alignItems: 'center',
          gap: 5,
        }}
      >
        <Badge status="default" />
        <span>{allStopped ? t.home.tagNotRunning : t.home.tagPartNotRunning}</span>
      </Tag>
    )

    if (!allStopped) {
      return (
        <Tooltip
          title={t.home.notRunningServicesTip.replace(
            '{names}',
            stoppedSvcs.map((s) => s.name).join(', '),
          )}
        >
          {tagNode}
        </Tooltip>
      )
    }
    return tagNode
  }

  const curVer =
    app.summaryCurrent || primaryService?.currentVersion || t.home.unknownCurrent
  const tgtVer =
    app.summaryTarget || primaryService?.targetVersion || t.home.newImageDetected
  const releaseUrl = app.links.releases || app.links.repo
  const ignoreKeys = app.updateServiceKeys?.length
    ? app.updateServiceKeys
    : app.services.map((s) => s.key)

  const updatingNow = activeJobsForApp.length > 0 || Boolean(updatingSvcKey)

  const activePrimaryJob: UpdateJobItem | null = useMemo(() => {
    if (activeJobsForApp.length === 0) return null
    return activeJobsForApp.find((j) => j.status === 'running') ?? activeJobsForApp[0]
  }, [activeJobsForApp])

  const activeProgressPercent = useMemo(() => {
    if (activeJobsForApp.length === 0) return 0
    const sum = activeJobsForApp.reduce((acc, j) => acc + (j.progress?.percent ?? 0), 0)
    return Math.max(0, Math.min(100, Math.round(sum / activeJobsForApp.length)))
  }, [activeJobsForApp])

  const extractTextColor = getExtractTextColor(token.colorBgContainer)

  const activeProgressInfo = useMemo(() => {
    if (!activePrimaryJob) {
      return { isExtractingStage: false, statusLine: t.home.phasePrecheck }
    }
    const svcPrefix =
      activeJobsForApp.length > 1 &&
      activePrimaryJob.serviceName &&
      activePrimaryJob.serviceName !== 'main'
        ? `${activePrimaryJob.serviceName}: `
        : ''
    const { isExtractingStage, phaseText, byteText } = resolveJobProgressDisplay(
      activePrimaryJob,
      t,
    )
    if (byteText) {
      return { isExtractingStage, statusLine: `${svcPrefix}${phaseText} · ${byteText}` }
    }
    const prog = activePrimaryJob.progress
    if (!isExtractingStage && (prog?.totalLayers ?? 0) > 0) {
      return {
        isExtractingStage,
        statusLine: `${svcPrefix}${phaseText} · ${t.home.layerStat
          .replace('{done}', String(prog.completedLayers ?? 0))
          .replace('{total}', String(prog.totalLayers ?? 0))}`,
      }
    }
    return { isExtractingStage, statusLine: `${svcPrefix}${phaseText}` }
  }, [activeJobsForApp.length, activePrimaryJob, t])

  const activeStatusLine = activeProgressInfo.statusLine
  const activeExtracting = activeProgressInfo.isExtractingStage

  const displayTargetVer = activePrimaryJob?.targetVersion || tgtVer

  const inlineBadgesNode = (() => {
    const items: { key: string; isActiveUserTag?: boolean; node: React.ReactNode }[] = []

    if (!isChecking) {
      const roleNode = renderRoleBadge()
      if (roleNode) {
        items.push({ key: 'role', node: roleNode })
      }
      const notRunNode = renderNotRunningBadge()
      if (notRunNode) {
        items.push({ key: 'not-running', node: notRunNode })
      }
    }

    if (app.hostStatus === 'offline') {
      items.push({
        key: 'offline',
        node: (
          <Tag variant="filled" color="error" style={{ margin: 0, flexShrink: 0 }}>
            {t.home.tagOffline}
          </Tag>
        ),
      })
    }

    for (const tg of userTags) {
      const active = activeTag === tg
      items.push({
        key: `tag:${tg}`,
        isActiveUserTag: active,
        node: (
          <Tag
            variant={active ? 'solid' : 'filled'}
            color={active ? 'blue' : pickUserTagColor(tg)}
            title={tg}
            onClick={onTagClick ? () => onTagClick(tg) : undefined}
            style={{
              margin: 0,
              flexShrink: 0,
              maxWidth: 110,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              cursor: onTagClick ? 'pointer' : 'default',
              userSelect: 'none',
            }}
          >
            {tg}
          </Tag>
        ),
      })
    }

    if (items.length === 0) return null

    const MAX_VISIBLE = 2
    let ordered = items
    if (items.length > MAX_VISIBLE) {
      const activeIdx = items.findIndex((it) => it.isActiveUserTag)
      if (activeIdx >= MAX_VISIBLE) {
        const picked = items[activeIdx]
        const without = items.filter((_, idx) => idx !== activeIdx)
        ordered = [without[0], picked, ...without.slice(1)]
      }
    }

    const visible = ordered.slice(0, MAX_VISIBLE)
    const hidden = ordered.slice(MAX_VISIBLE)

    return (
      <Flex align="center" gap={6} style={{ flexShrink: 0 }}>
        {visible.map((it) => (
          <span key={it.key} style={{ display: 'inline-flex', flexShrink: 0 }}>
            {it.node}
          </span>
        ))}
        {hidden.length > 0 && (
          <Popover
            placement="topRight"
            trigger={['hover', 'click']}
            styles={{ container: { padding: '8px 10px' } }}
            content={
              <Flex wrap="wrap" gap={6} style={{ maxWidth: 240 }}>
                {hidden.map((it) => (
                  <span key={it.key} style={{ display: 'inline-flex' }}>
                    {it.node}
                  </span>
                ))}
              </Flex>
            }
          >
            <Tag
              variant="filled"
              style={{
                margin: 0,
                flexShrink: 0,
                cursor: 'pointer',
                userSelect: 'none',
              }}
            >
              +{hidden.length}
            </Tag>
          </Popover>
        )}
      </Flex>
    )
  })()

  return (
    <>
      <Card
        size="small"
        styles={{
          body: {
            padding: '16px 18px',
            flex: 1,
            display: 'flex',
            flexDirection: 'column',
          },
        }}
        style={{
          width: '100%',
          height: '100%',
          display: 'flex',
          flexDirection: 'column',
          borderColor: isCaution && !isChecking ? token.colorWarningBorder : undefined,
        }}
      >
        {/* 上半区：图标名称副标题与右上角快捷入口（保持原样） */}
        <div>
          <Flex align="flex-start" justify="space-between" gap={8}>
            <Flex align="center" gap={12} style={{ minWidth: 0, flex: 1 }}>
              <AppIconAvatar
                name={displayTitle}
                fallbackColorSeed={app.name}
                iconUrl={app.iconUrl}
                size={42}
                dimmed={isChecking}
              />

              <div style={{ minWidth: 0, flex: 1 }}>
                <Flex align="center" gap={4} style={{ minWidth: 0 }}>
                  <Typography.Text
                    strong
                    ellipsis={{ tooltip: displayTitle }}
                    style={{ fontSize: 15 }}
                  >
                    {displayTitle}
                  </Typography.Text>
                  <Tooltip title={t.home.editInfoTip}>
                    <Button
                      type="text"
                      size="small"
                      aria-label={t.home.editInfoTip}
                      icon={<EditOutlined style={{ fontSize: 13 }} />}
                      onClick={() => setMetaOpen(true)}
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
                </Flex>

                <Typography.Text
                  type="secondary"
                  ellipsis={{ tooltip: subtitle }}
                  style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
                >
                  {subtitle}
                </Typography.Text>
              </div>
            </Flex>

            {accessUrl && (
              <Tooltip title={t.home.openWebTip.replace('{url}', accessUrl)}>
                <Button
                  type="text"
                  size="small"
                  aria-label={t.home.openWebTip.replace('{url}', accessUrl)}
                  icon={<ExportOutlined />}
                  href={accessUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  style={{
                    color: token.colorTextSecondary,
                    flexShrink: 0,
                    marginRight: -4,
                    marginTop: -2,
                  }}
                />
              </Tooltip>
            )}
          </Flex>
        </div>

        {/* 中部版本状态行（左侧版本变化，右侧对齐角色/状态/自定义标签，保证全站卡片单行等高） */}
        <Flex
          align="center"
          justify="space-between"
          gap={8}
          style={{ marginTop: 14, minHeight: 26, width: '100%', minWidth: 0 }}
        >
          {isChecking ? (
            <>
              <Tag
                icon={<SyncOutlined spin />}
                color="processing"
                variant="filled"
                style={{ margin: 0, padding: '2px 10px', fontSize: token.fontSizeSM }}
              >
                {t.home.checkingCard}
              </Tag>
              {inlineBadgesNode}
            </>
          ) : isNoUpdate ? (
            updatingNow && activePrimaryJob?.targetVersion ? (
              <>
                <Flex align="center" gap={6} style={{ minWidth: 0, flex: 1, overflow: 'hidden' }}>
                  <Tooltip title={curVer}>
                    <Tag
                      style={{
                        margin: 0,
                        fontFamily: token.fontFamilyCode,
                        fontSize: token.fontSizeSM,
                        padding: '2px 8px',
                        maxWidth: inlineBadgesNode ? '44%' : '52%',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                    >
                      {curVer}
                    </Tag>
                  </Tooltip>
                  <ArrowRightOutlined
                    style={{ fontSize: 11, color: token.colorTextTertiary, flexShrink: 0 }}
                  />
                  <Button
                    size="small"
                    type="primary"
                    ghost
                    style={{
                      fontFamily: token.fontFamilyCode,
                      fontWeight: 600,
                      pointerEvents: 'none',
                      minWidth: 0,
                      overflow: 'hidden',
                    }}
                  >
                    <span
                      style={{
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                    >
                      {activePrimaryJob.targetVersion}
                    </span>
                  </Button>
                </Flex>
                {inlineBadgesNode}
              </>
            ) : (
              <>
                <Tooltip title={curVer}>
                  <Tag
                    style={{
                      margin: 0,
                      fontFamily: token.fontFamilyCode,
                      fontSize: token.fontSizeSM,
                      padding: '2px 8px',
                      maxWidth: inlineBadgesNode ? '46%' : '65%',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {curVer}
                  </Tag>
                </Tooltip>

                <Flex
                  align="center"
                  gap={6}
                  style={{
                    minWidth: 0,
                    flexShrink: 0,
                    maxWidth: inlineBadgesNode ? '72%' : undefined,
                  }}
                >
                  {inlineBadgesNode}
                  {app.source === 'vendor_managed' ? (
                    <Typography.Text
                      type="secondary"
                      style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
                    >
                      {t.home.tagVendor}
                    </Typography.Text>
                  ) : effPolicyMode === 'forever' ? (
                    <Typography.Text
                      type="secondary"
                      style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
                    >
                      {t.home.pausedReminderStatus}
                    </Typography.Text>
                  ) : primaryService?.kind === 'check_failed' ? (
                    <Typography.Text
                      type="warning"
                      strong
                      style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
                    >
                      {primaryService.errorKind === 'not_found'
                        ? t.home.repoNotFoundStatus
                        : t.home.checkFailedStatus}
                    </Typography.Text>
                  ) : primaryService?.kind === 'uncomparable' ? (
                    <Typography.Text
                      type="secondary"
                      style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
                    >
                      {t.home.localImageStatus}
                    </Typography.Text>
                  ) : effIgnoredCount > 0 ? (
                    <Typography.Link
                      type="secondary"
                      onClick={() => {
                        if (primaryService) {
                          setPickerInitialTab('version')
                          setPickerSvc(primaryService)
                        }
                      }}
                      style={{
                        fontSize: token.fontSizeSM,
                        flexShrink: 0,
                        textDecoration: 'underline dashed',
                        textUnderlineOffset: 3,
                      }}
                    >
                      {t.home.ignoredCountStatus.replace('{count}', String(effIgnoredCount))}
                    </Typography.Link>
                  ) : effPolicyMode === 'prefix' && effIgnorePrefix ? (
                    <Typography.Text
                      type="secondary"
                      ellipsis={{
                        tooltip: t.home.latestInPrefix.replace('{prefix}', effIgnorePrefix),
                      }}
                      style={{ fontSize: token.fontSizeSM }}
                    >
                      {t.home.latestInPrefix.replace('{prefix}', effIgnorePrefix)}
                    </Typography.Text>
                  ) : (
                    <Typography.Text
                      type="success"
                      strong
                      style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
                    >
                      {t.home.upToDateStatus}
                    </Typography.Text>
                  )}
                </Flex>
              </>
            )
          ) : (
            <>
              <Flex align="center" gap={6} style={{ minWidth: 0, flex: 1, overflow: 'hidden' }}>
                <Tooltip title={curVer}>
                  <Tag
                    style={{
                      margin: 0,
                      fontFamily: token.fontFamilyCode,
                      fontSize: token.fontSizeSM,
                      padding: '2px 8px',
                      maxWidth: inlineBadgesNode ? '44%' : '52%',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {curVer}
                  </Tag>
                </Tooltip>

                <ArrowRightOutlined
                  style={{ fontSize: 11, color: token.colorTextTertiary, flexShrink: 0 }}
                />

                <ConfigProvider theme={cautionBtnTheme}>
                  {updatingNow ? (
                    <Button
                      size="small"
                      type="primary"
                      ghost
                      style={{
                        fontFamily: token.fontFamilyCode,
                        fontWeight: 600,
                        pointerEvents: 'none',
                        minWidth: 0,
                        overflow: 'hidden',
                      }}
                    >
                      <span
                        style={{
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                        }}
                      >
                        {displayTargetVer}
                      </span>
                    </Button>
                  ) : (
                    <Tooltip
                      title={
                        tgtVer.length > 18
                          ? `${tgtVer} · ${t.home.pickOtherVersionTip}`
                          : t.home.pickOtherVersionTip
                      }
                    >
                      <Button
                        size="small"
                        type="primary"
                        ghost
                        onClick={() => {
                          if (primaryService) {
                            setPickerInitialTab('version')
                            setPickerSvc(primaryService)
                          }
                        }}
                        style={{
                          fontFamily: token.fontFamilyCode,
                          fontWeight: 600,
                          minWidth: 0,
                          gap: 4,
                          overflow: 'hidden',
                        }}
                      >
                        <span
                          style={{
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                        >
                          {tgtVer}
                        </span>
                        <DownOutlined style={{ fontSize: 10, flexShrink: 0 }} />
                      </Button>
                    </Tooltip>
                  )}
                </ConfigProvider>
              </Flex>
              {inlineBadgesNode}
            </>
          )}
        </Flex>

        {!updatingNow &&
          failedJobsForApp.map((job) => {
            const errInfo = extractJobStructuredError(job, t.home.updateFailed)
            const isLongErr = errInfo.detail.length > 84
            const isExpanded = Boolean(expandedErrIds[job.id])
            return (
              <div
                key={job.id}
                style={{
                  marginTop: 10,
                  padding: '8px 10px',
                  borderRadius: token.borderRadius,
                  border: `1px solid ${token.colorErrorBorder}`,
                  background: token.colorErrorBg,
                }}
              >
                <Flex align="center" justify="space-between" gap={8}>
                  <Flex align="center" gap={6} style={{ minWidth: 0, flex: 1 }}>
                    <CloseCircleFilled
                      style={{ color: token.colorError, fontSize: 13, flexShrink: 0 }}
                    />
                    <Typography.Text
                      strong
                      ellipsis={{ tooltip: errInfo.title }}
                      style={{ fontSize: token.fontSizeSM, color: token.colorError }}
                    >
                      {errInfo.title}
                    </Typography.Text>
                  </Flex>

                  <Space
                    size={6}
                    align="center"
                    separator={<Typography.Text type="secondary">·</Typography.Text>}
                    style={{ flexShrink: 0 }}
                  >
                    {errInfo.action === 'mirror' && job.hostId && (
                      <Typography.Link
                        onClick={() => setActiveMirrorHostId(job.hostId)}
                        style={{ fontSize: 12, fontWeight: 500, whiteSpace: 'nowrap' }}
                      >
                        {t.home.errLinkMirror}
                      </Typography.Link>
                    )}
                    {errInfo.action === 'cred' && onOpenRegCred && (
                      <Typography.Link
                        onClick={() =>
                          onOpenRegCred(extractImageRegistryDomain(job.targetImageRef))
                        }
                        style={{ fontSize: 12, fontWeight: 500, whiteSpace: 'nowrap' }}
                      >
                        {t.home.errLinkCred}
                      </Typography.Link>
                    )}
                    <Typography.Link
                      onClick={() => setActiveLogJobId(job.id)}
                      style={{ fontSize: 12, whiteSpace: 'nowrap' }}
                    >
                      {t.home.errLinkLog}
                    </Typography.Link>
                  </Space>
                </Flex>

                {errInfo.detail && (
                  <div style={{ paddingLeft: 19, marginTop: 3 }}>
                    <div
                      style={{
                        fontSize: 12,
                        lineHeight: 1.5,
                        color: token.colorTextSecondary,
                        wordBreak: 'break-word',
                        ...(isExpanded
                          ? {}
                          : {
                              display: '-webkit-box',
                              WebkitLineClamp: 2,
                              WebkitBoxOrient: 'vertical',
                              overflow: 'hidden',
                            }),
                      }}
                    >
                      {errInfo.detail}
                    </div>
                    {isLongErr && (
                      <Typography.Link
                        onClick={() =>
                          setExpandedErrIds((prev) => ({ ...prev, [job.id]: !prev[job.id] }))
                        }
                        style={{ fontSize: 12, color: token.colorTextSecondary }}
                      >
                        {isExpanded ? t.home.collapseError : t.home.expandError}
                      </Typography.Link>
                    )}
                  </div>
                )}
              </div>
            )
          })}

        <div style={{ flex: 1, minHeight: 14 }} />

        {/* 底部固定高度区（37px）：常规操作栏 / 更新中原位实时进度栏（确保更新前后卡片零增高且同行底栏齐平） */}
        {updatingNow ? (
          <div
            style={{
              height: 37,
              paddingTop: 8,
              borderTop: `1px solid ${token.colorSplit}`,
              boxSizing: 'border-box',
              display: 'flex',
              flexDirection: 'column',
              justifyContent: 'space-between',
            }}
          >
            <Flex align="center" justify="space-between" gap={8} style={{ lineHeight: '16px' }}>
              <Typography.Text
                type={activeExtracting ? undefined : 'secondary'}
                strong={activeExtracting}
                ellipsis={{ tooltip: activeStatusLine }}
                style={{
                  fontSize: token.fontSizeSM,
                  lineHeight: '16px',
                  flex: 1,
                  minWidth: 0,
                  color: activeExtracting ? extractTextColor : undefined,
                }}
              >
                {activeStatusLine}
              </Typography.Text>
              <Space size={8} align="center" style={{ flexShrink: 0, lineHeight: '16px' }}>
                <Typography.Text
                  style={{
                    fontFamily: token.fontFamilyCode,
                    fontVariantNumeric: 'tabular-nums',
                    fontSize: token.fontSizeSM,
                    lineHeight: '16px',
                    fontWeight: 500,
                    color: token.colorText,
                  }}
                >
                  {activeProgressPercent}%
                </Typography.Text>
                {activePrimaryJob && (
                  <Typography.Link
                    onClick={() => setActiveLogJobId(activePrimaryJob.id)}
                    style={{ fontSize: token.fontSizeSM, lineHeight: '16px', whiteSpace: 'nowrap' }}
                  >
                    {t.home.viewLogs}
                  </Typography.Link>
                )}
              </Space>
            </Flex>

            <div
              style={{
                width: '100%',
                height: 6,
                borderRadius: 999,
                background: token.colorFillSecondary,
                overflow: 'hidden',
              }}
            >
              <div
                className={activeProgressPercent > 0 ? 'dk-card-progress-fill' : undefined}
                style={{
                  width: `${activeProgressPercent}%`,
                  height: '100%',
                  borderRadius: 999,
                  background: activeExtracting ? EXTRACT_BAR_COLOR : token.colorPrimary,
                  position: 'relative',
                  overflow: 'hidden',
                  transition: 'width 0.24s ease, background-color 0.2s ease',
                }}
              />
            </div>
          </div>
        ) : (
          <Flex
            align="center"
            justify="space-between"
            gap={8}
            style={{
              height: 37,
              paddingTop: 12,
              borderTop: `1px solid ${token.colorSplit}`,
              boxSizing: 'border-box',
              opacity: isChecking ? 0.45 : 1,
              pointerEvents: isChecking ? 'none' : 'auto',
            }}
          >
            {/* 底栏左侧：更新说明/官方仓库 · 详情 */}
            <Space
              size={6}
              align="center"
              separator={<Typography.Text type="secondary">·</Typography.Text>}
              style={{ minWidth: 0 }}
            >
              {releaseUrl && (
                <Typography.Link
                  href={releaseUrl}
                  target="_blank"
                  style={{ fontSize: token.fontSize, whiteSpace: 'nowrap' }}
                >
                  {app.links.releases ? t.home.viewReleaseNotes : t.home.viewRepo}
                </Typography.Link>
              )}
              <Typography.Link
                type="secondary"
                onClick={() => setDetailOpen(true)}
                style={{ fontSize: token.fontSize, whiteSpace: 'nowrap' }}
              >
                {t.home.detailsBtn}
              </Typography.Link>
            </Space>

            {/* 底栏右侧：按分组渲染操作按钮 */}
            {isNoUpdate ? (
              <Space size={8} style={{ flexShrink: 0 }}>
                {failedJobsForApp[0] && (
                  <Button
                    size="small"
                    type="primary"
                    loading={retryingJobId === failedJobsForApp[0].id}
                    onClick={() => handleRetryFailedJob(failedJobsForApp[0].id)}
                  >
                    {t.queue.retryBtn}
                  </Button>
                )}
                {!isIgnored &&
                  primaryService?.kind === 'check_failed' &&
                  primaryService.errorKind === 'not_found' && (
                    <Button
                      size="small"
                      loading={mutingNotFound}
                      onClick={handleMuteNotFound}
                    >
                      {t.home.ignoreReminderBtn}
                    </Button>
                  )}
                {effPolicyMode === 'forever' && (
                  <Button
                    size="small"
                    type="primary"
                    ghost
                    loading={restoring}
                    onClick={handleRestoreReminder}
                  >
                    {t.home.restoreReminder}
                  </Button>
                )}
                {app.source !== 'vendor_managed' && (
                  <Popconfirm
                    open={Boolean(pendingLifecycleAction)}
                    placement="topRight"
                    title={lifecyclePopTitle}
                    okText={t.lifecycle.ok}
                    cancelText={t.lifecycle.cancel}
                    okButtonProps={{
                      danger: pendingLifecycleAction === 'stop',
                      loading: lifecycleSubmitting,
                    }}
                    onConfirm={handleConfirmLifecycle}
                    onCancel={() => {
                      if (!lifecycleSubmitting) setPendingLifecycleAction(null)
                    }}
                  >
                    {primaryService && primaryService.kind !== 'uncomparable' ? (
                      <Space.Compact size="small">
                        <Button
                          disabled={lifecycleSubmitting}
                          onClick={() => {
                            setPickerInitialTab('version')
                            setPickerSvc(primaryService)
                          }}
                        >
                          {t.home.switchVersion}
                        </Button>
                        <Dropdown
                          trigger={['click']}
                          placement="bottomRight"
                          disabled={lifecycleSubmitting}
                          menu={{ items: extendedMenuItems }}
                        >
                          <Button
                            disabled={lifecycleSubmitting}
                            aria-label={t.home.moreActionsAria}
                            icon={<DownOutlined />}
                          />
                        </Dropdown>
                      </Space.Compact>
                    ) : (
                      <Dropdown
                        trigger={['click']}
                        placement="bottomRight"
                        disabled={lifecycleSubmitting}
                        menu={{ items: extendedMenuItems }}
                      >
                        <Button
                          size="small"
                          disabled={lifecycleSubmitting}
                          aria-label={t.home.moreActionsAria}
                          icon={<DownOutlined />}
                        />
                      </Dropdown>
                    )}
                  </Popconfirm>
                )}
              </Space>
            ) : (
              <Space size={8} style={{ flexShrink: 0 }}>
                <Button size="small" loading={skippingVer} onClick={handleSkipCurrentVersion}>
                  {t.home.skipThisVerBtn}
                </Button>

                {app.source === 'vendor_managed' ? (
                  <Tooltip title={t.home.vendorReadonlyTip}>
                    <Tag variant="filled" style={{ margin: 0 }}>
                      {t.home.tagVendor}
                    </Tag>
                  </Tooltip>
                ) : (
                  /* 统一组合主按钮 [ 更新 | ▾ ] */
                  <ConfigProvider theme={cautionBtnTheme}>
                    <Popconfirm
                      open={Boolean(pendingLifecycleAction)}
                      placement="topRight"
                      title={lifecyclePopTitle}
                      okText={t.lifecycle.ok}
                      cancelText={t.lifecycle.cancel}
                      okButtonProps={{
                        danger: pendingLifecycleAction === 'stop',
                        loading: lifecycleSubmitting,
                      }}
                      onConfirm={handleConfirmLifecycle}
                      onCancel={() => {
                        if (!lifecycleSubmitting) setPendingLifecycleAction(null)
                      }}
                    >
                      <Space.Compact size="small">
                        <Button
                          type="primary"
                          loading={
                            Boolean(failedJobsForApp[0]) &&
                            retryingJobId === failedJobsForApp[0].id
                          }
                          disabled={lifecycleSubmitting}
                          onClick={
                            failedJobsForApp[0]
                              ? () => handleRetryFailedJob(failedJobsForApp[0].id)
                              : handleUpdateClick
                          }
                        >
                          {failedJobsForApp[0] ? t.queue.retryBtn : t.home.updateBtn}
                        </Button>
                        <Dropdown
                          trigger={['click']}
                          placement="bottomRight"
                          disabled={lifecycleSubmitting}
                          menu={{ items: extendedMenuItems }}
                        >
                          <Button
                            type="primary"
                            disabled={lifecycleSubmitting}
                            aria-label={t.home.moreActionsAria}
                            icon={<DownOutlined />}
                          />
                        </Dropdown>
                      </Space.Compact>
                    </Popconfirm>
                  </ConfigProvider>
                )}
              </Space>
            )}
          </Flex>
        )}
      </Card>

      <ContainerMetaModal
        open={metaOpen}
        context={metaCtx}
        allTags={allTags}
        onClose={() => setMetaOpen(false)}
        onSaved={onChanged}
      />

      {/* 单容器谨慎更新确认弹窗 */}
      <Modal
        open={Boolean(cautionTargetSvc)}
        title={t.home.cautionConfirmTitle}
        okText={t.home.cautionConfirmBtn}
        cancelText={t.ignoreModal.cancel}
        okButtonProps={{ danger: true, loading: Boolean(updatingSvcKey) }}
        onOk={() => cautionTargetSvc && requestSingleServiceUpdate(cautionTargetSvc)}
        onCancel={() => setCautionTargetSvc(null)}
      >
        <Flex vertical gap={12}>
          {cautionTargetSvc && (() => {
            const modalAppTitle =
              isMultiContainer && cautionTargetSvc.name && cautionTargetSvc.name !== 'main'
                ? cautionTargetSvc.name
                : displayTitle
            return (
              <Flex
                wrap="wrap"
                align="center"
                justify="space-between"
                gap={12}
                style={{
                  padding: '10px 12px',
                  borderRadius: token.borderRadiusLG,
                  border: `1px solid ${token.colorBorderSecondary}`,
                  background: token.colorFillAlter,
                }}
              >
                <Flex align="center" gap={10} style={{ minWidth: 180, flex: 1 }}>
                  <AppIconAvatar
                    name={modalAppTitle}
                    fallbackColorSeed={cautionTargetSvc.name || app.name}
                    iconUrl={app.iconUrl || cautionTargetSvc.iconUrl}
                    size={38}
                  />
                  <div style={{ minWidth: 0, flex: 1 }}>
                    <Flex align="center" gap={6} style={{ minWidth: 0 }}>
                      <Typography.Text
                        strong
                        ellipsis={{ tooltip: modalAppTitle }}
                        style={{ fontSize: 14.5 }}
                      >
                        {modalAppTitle}
                      </Typography.Text>
                      {renderRoleBadge(cautionTargetSvc)}
                    </Flex>
                    {subtitle && (
                      <Typography.Text
                        type="secondary"
                        ellipsis={{ tooltip: subtitle }}
                        style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 1 }}
                      >
                        {subtitle}
                      </Typography.Text>
                    )}
                  </div>
                </Flex>
                <Space size={6} wrap style={{ marginLeft: 'auto' }}>
                  <Tag
                    style={{
                      margin: 0,
                      fontFamily: token.fontFamilyCode,
                      wordBreak: 'break-all',
                      whiteSpace: 'normal',
                    }}
                  >
                    {cautionTargetSvc.currentVersion || curVer}
                  </Tag>
                  <ArrowRightOutlined style={{ fontSize: 11, color: token.colorTextTertiary }} />
                  <Tag
                    color="warning"
                    style={{
                      margin: 0,
                      fontFamily: token.fontFamilyCode,
                      fontWeight: 600,
                      wordBreak: 'break-all',
                      whiteSpace: 'normal',
                    }}
                  >
                    {cautionTargetSvc.targetVersion || tgtVer}
                  </Tag>
                </Space>
              </Flex>
            )
          })()}
          <Alert
            type="warning"
            showIcon
            title={cautionTargetSvc?.reasonText || app.reasonText || t.home.cautionConfirmTitle}
          />
          <Typography.Text>{t.home.cautionConfirmDesc}</Typography.Text>
        </Flex>
      </Modal>

      <StoppedUpdateModal
        open={Boolean(stoppedUpdateSvc)}
        title={t.lifecycle.stoppedSingleTitle}
        description={t.lifecycle.stoppedSingleDesc.replace(
          '{name}',
          stoppedUpdateSvc?.name && stoppedUpdateSvc.name !== 'main'
            ? stoppedUpdateSvc.name
            : displayTitle,
        )}
        loadingChoice={stoppedLoadingChoice}
        onConfirm={(startAfter) => {
          if (stoppedUpdateSvc) {
            void triggerSingleServiceUpdate(stoppedUpdateSvc, startAfter)
          }
        }}
        onCancel={() => setStoppedUpdateSvc(null)}
      />

      {/* 双栏版本选择与按新版配置更新一体化弹窗 */}
      <VersionPickerModal
        open={Boolean(pickerSvc)}
        appName={isMultiContainer ? pickerSvc?.name || displayTitle : displayTitle}
        subtitle={subtitle}
        service={pickerSvc}
        app={app}
        initialTab={pickerInitialTab}
        onClose={() => setPickerSvc(null)}
        onUpdated={onChanged}
      />

      {/* 多容器项目协同更新 / 按官方新版配置更新弹窗 */}
      <ProjectUpdateModal
        open={projectModalOpen}
        app={app}
        initialTab={projectInitialTab}
        onClose={() => setProjectModalOpen(false)}
        onUpdated={onChanged}
      />

      {/* 次要信息收纳抽屉 */}
      <DetailDrawer
        open={detailOpen}
        app={app}
        updatingNow={updatingNow}
        onClose={() => setDetailOpen(false)}
        onOpenVersionPicker={(svc) => {
          setDetailOpen(false)
          setPickerInitialTab('version')
          setPickerSvc(svc)
        }}
        onOpenComposeYaml={() => {
          setDetailOpen(false)
          handleUpdateByConfigClick()
        }}
        onUpdateNow={(targetSvc) => {
          setDetailOpen(false)
          if (isMultiContainer) {
            setProjectInitialTab('direct')
            setProjectModalOpen(true)
            return
          }
          if (isCaution || app.isDatabase || targetSvc.category === 'caution') {
            setCautionTargetSvc(targetSvc)
            return
          }
          requestSingleServiceUpdate(targetSvc)
        }}
        onOpenDelete={
          app.source !== 'vendor_managed'
            ? () => {
                setDetailOpen(false)
                setDeleteOpen(true)
              }
            : undefined
        }
      />

      {/* 删除容器 / 整项目确认弹窗 */}
      <DeleteAppModal
        open={deleteOpen}
        appKey={app.key}
        appName={isProjectApp ? projectName || app.appName || app.name : app.name}
        hostName={app.hostName}
        source={app.source}
        isProjectHint={isProjectApp}
        onClose={() => setDeleteOpen(false)}
        onDeleted={onChanged}
      />
    </>
  )
}
