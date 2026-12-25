import { useRef, useState } from 'react'
import { AnimatePresence, motion } from 'motion/react'
import {
  Button,
  Card,
  Dropdown,
  Flex,
  Progress,
  Space,
  Tag,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import {
  CheckCircleFilled,
  CheckOutlined,
  CloseCircleFilled,
  SettingOutlined,
  SyncOutlined,
  UpOutlined,
} from '@ant-design/icons'
import { useQueryClient } from '@tanstack/react-query'
import { api, type LayerProgress, type OverviewResponse, type UpdateJobItem } from '../api/client'
import { useOrderedQueueJobs } from '../hooks/useUpdateQueue'
import { useI18n } from '../i18n'
import { useUIStore, type ProgressStyle } from '../store/ui'
import SameVersionHelpIcon from './SameVersionHelpIcon'
import { resolveJobComparisonHashes } from './versionUtils'
import {
  DOWNLOADED_SLOT_BG,
  EXTRACT_BAR_COLOR,
  areJobLayersReadyForDisplay,
  computeMaxLayerBytes,
  formatBytes,
  getExtractTextColor,
  getLayerTierFlex,
  isLayerDownloaded,
  resolveJobProgressDisplay,
} from '../utils/pullProgress'

function extractTagLabel(version?: string, imageRef?: string): string {
  if (version && version.trim()) return version.trim()
  if (!imageRef) return ''
  const withoutDigest = imageRef.split('@')[0]
  const lastSlash = withoutDigest.lastIndexOf('/')
  const colonIdx = withoutDigest.indexOf(':', lastSlash + 1)
  if (colonIdx >= 0) {
    return withoutDigest.slice(colonIdx + 1)
  }
  return 'latest'
}

interface UpdateQueuePanelProps {
  mode: 'inline' | 'docked' | 'popover'
  onCollapse?: () => void
}

export default function UpdateQueuePanel({ mode, onCollapse }: UpdateQueuePanelProps) {
  const { token } = theme.useToken()
  const { t } = useI18n()
  const qc = useQueryClient()

  const jobs = useOrderedQueueJobs()
  const progressStyle = useUIStore((s) => s.progressStyle)
  const setProgressStyle = useUIStore((s) => s.setProgressStyle)
  const requestCollapseQueue = useUIStore((s) => s.requestCollapseQueue)
  const setActiveLogJobId = useUIStore((s) => s.setActiveLogJobId)
  const dismissQueueJob = useUIStore((s) => s.dismissQueueJob)
  const upsertUpdateJob = useUIStore((s) => s.upsertUpdateJob)
  const [retryingIds, setRetryingIds] = useState<Record<string, boolean>>({})
  const retryingRef = useRef<Set<string>>(new Set())
  const [expandedErrIds, setExpandedErrIds] = useState<Record<string, boolean>>({})

  if (jobs.length === 0) return null

  const anyRunning = jobs.some((j) => j.status === 'queued' || j.status === 'running')

  const isTargetBusyInQueue = (target: UpdateJobItem): boolean =>
    jobs.some((j) => {
      if (j.id === target.id) return false
      if (j.status !== 'queued' && j.status !== 'running') return false
      if (j.appKey && target.appKey && j.appKey === target.appKey) {
        const jWhole = !j.serviceKey || j.serviceKey === j.appKey
        const tWhole = !target.serviceKey || target.serviceKey === target.appKey
        if (jWhole || tWhole) return true
      }
      return Boolean(j.serviceKey && target.serviceKey && j.serviceKey === target.serviceKey)
    })

  const handleRetry = async (job: UpdateJobItem) => {
    if (retryingRef.current.has(job.id) || job.retryable === false || isTargetBusyInQueue(job)) {
      return
    }
    retryingRef.current.add(job.id)
    setRetryingIds((prev) => ({ ...prev, [job.id]: true }))
    try {
      const next = await api.retryUpdateJob(job.id)
      dismissQueueJob(job.id)
      upsertUpdateJob(next)
      void qc.invalidateQueries({ queryKey: ['updates'] })
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      retryingRef.current.delete(job.id)
      setRetryingIds((prev) => {
        const copy = { ...prev }
        delete copy[job.id]
        return copy
      })
    }
  }

  const handleSwitchStyle = (next: ProgressStyle) => {
    if (next === progressStyle) return
    setProgressStyle(next)
    ;(async () => {
      try {
        const cfg = await api.getSettings()
        const updated = { ...cfg, progressStyle: next }
        await api.saveSettings(updated)
        qc.setQueryData(['settings'], updated)
      } catch {
        // localStorage already updated for instant persistence
      }
    })()
  }

  const extractTextColor = getExtractTextColor(token.colorBgContainer)

  const formatLayerStatus = (layer: LayerProgress, isDone: boolean): string => {
    if (isDone) return layer.cached ? t.queue.layerCached : t.queue.layerDone
    if (isLayerDownloaded(layer)) return t.queue.layerDownloaded
    switch (layer.status) {
      case 'downloading':
        return t.queue.layerDownloading
      case 'extracting':
        return t.queue.layerExtracting
      case 'done':
        return layer.cached ? t.queue.layerCached : t.queue.layerDone
      default:
        return t.queue.layerWaiting
    }
  }

  const handleCollapse = () => {
    if (onCollapse) {
      onCollapse()
    } else {
      requestCollapseQueue()
    }
  }

  const isCompactWidth = mode === 'docked' || mode === 'popover'

  return (
    <Card
      size="small"
      variant={mode === 'popover' ? 'borderless' : 'outlined'}
      styles={{
        body: {
          padding: mode === 'popover' ? '4px 2px' : '12px 14px',
          display: 'flex',
          flexDirection: 'column',
          gap: 10,
        },
      }}
      style={{
        borderColor: mode !== 'popover' && anyRunning ? token.colorPrimaryBorder : undefined,
        boxShadow:
          mode === 'docked'
            ? token.boxShadowSecondary
            : mode === 'popover'
              ? 'none'
              : undefined,
        background: mode === 'popover' ? 'transparent' : token.colorBgContainer,
      }}
    >
      {/* 队列标题栏 */}
      <Flex wrap="wrap" align="center" justify="space-between" gap={8}>
        <Space size={6} align="center" style={{ minWidth: 0 }}>
          {anyRunning ? (
            <SyncOutlined spin style={{ color: token.colorPrimary }} />
          ) : jobs.some((j) => j.status === 'failed') ? (
            <CloseCircleFilled style={{ color: token.colorError }} />
          ) : (
            <CheckCircleFilled style={{ color: token.colorSuccess }} />
          )}
          <Typography.Text strong>
            {t.queue.panelTitle.replace('{count}', String(jobs.length))}
          </Typography.Text>
        </Space>

        <Space size={6} align="center" style={{ flexShrink: 0 }}>
          {/* 官方圆形设置按钮 + 分组直选下拉框 */}
          <Dropdown
            trigger={['click']}
            placement="bottomRight"
            menu={{
              selectedKeys: [progressStyle],
              items: [
                {
                  key: 'progress-style-group',
                  type: 'group',
                  label: t.queue.progressStyleLabel,
                  children: [
                    {
                      key: 'layered',
                      label: (
                        <Tooltip mouseEnterDelay={2} placement="left" title={t.queue.layeredTip}>
                          <Flex align="center" justify="space-between" gap={20}>
                            <span>{t.queue.modeLayered}</span>
                            <CheckOutlined
                              style={{
                                fontSize: 12,
                                color: token.colorPrimary,
                                visibility: progressStyle === 'layered' ? 'visible' : 'hidden',
                              }}
                            />
                          </Flex>
                        </Tooltip>
                      ),
                      onClick: () => handleSwitchStyle('layered'),
                    },
                    {
                      key: 'unified',
                      label: (
                        <Tooltip mouseEnterDelay={2} placement="left" title={t.queue.unifiedTip}>
                          <Flex align="center" justify="space-between" gap={20}>
                            <span>{t.queue.modeUnified}</span>
                            <CheckOutlined
                              style={{
                                fontSize: 12,
                                color: token.colorPrimary,
                                visibility: progressStyle === 'unified' ? 'visible' : 'hidden',
                              }}
                            />
                          </Flex>
                        </Tooltip>
                      ),
                      onClick: () => handleSwitchStyle('unified'),
                    },
                  ],
                },
              ],
            }}
          >
            <Button
              size="small"
              shape="circle"
              icon={<SettingOutlined />}
              aria-label={t.queue.progressStyleLabel}
            />
          </Dropdown>

          <Button
            size="small"
            icon={<UpOutlined style={{ fontSize: 10 }} />}
            iconPlacement="end"
            onClick={handleCollapse}
          >
            {t.queue.collapseBtn}
          </Button>
        </Space>
      </Flex>

      {/* 任务行列表 */}
      <div
        style={{
          display: 'flex',
          flexDirection: 'column',
          maxHeight: isCompactWidth ? 'calc(100vh - 180px)' : 320,
          overflowY: 'auto',
          overflowX: 'hidden',
        }}
      >
        <AnimatePresence initial={false}>
          {jobs.map((job, jobIdx) => {
            const isLastJob = jobIdx === jobs.length - 1
            const cachedOverviews = qc.getQueriesData<OverviewResponse>({ queryKey: ['overview'] })
          let knownMultiContainer: boolean | undefined
          for (const [, ov] of cachedOverviews) {
            if (!ov) continue
            for (const list of [ov.normal, ov.caution, ov.noUpdate]) {
              const found = list?.find((a) => a.key === job.appKey || a.name === job.appName)
              if (found) {
                const cnt =
                  found.totalServiceCount ?? found.allServices?.length ?? found.services.length
                knownMultiContainer = cnt >= 2
                break
              }
            }
            if (knownMultiContainer !== undefined) break
          }
          const shouldAppendSvc =
            Boolean(job.serviceName) &&
            job.serviceName !== 'main' &&
            job.serviceName !== job.appName &&
            (knownMultiContainer === true ||
              (knownMultiContainer === undefined && job.serviceName !== 'app'))
          const displayName = shouldAppendSvc
            ? `${job.appName} / ${job.serviceName}`
            : job.appName
          const oldVer = extractTagLabel(job.oldVersion, job.oldImageRef)
          const tgtVer = extractTagLabel(job.targetVersion, job.targetImageRef)
          const verText = oldVer ? `${oldVer} → ${tgtVer}` : tgtVer
          const jobHashes = resolveJobComparisonHashes(job)
          const layers = job.progress?.layers ?? []
          const maxLayerBytes = computeMaxLayerBytes(layers, job.progress?.maxLayerBytes)
          const showLayered = progressStyle === 'layered' && areJobLayersReadyForDisplay(job)
          const doneLayers =
            job.status === 'succeeded'
              ? layers.length
              : layers.filter((l) => l.status === 'done').length
          const hasExtracting = layers.some((l) => l.status === 'extracting')
          const unifiedPct =
            job.status === 'succeeded'
              ? 100
              : Math.max(0, Math.min(100, job.progress?.percent ?? 0))
          const { isExtractingStage, phaseText, byteText } = resolveJobProgressDisplay(job, t)
          const hasBytes = job.status === 'running' && Boolean(byteText)

          return (
            <motion.div
              key={job.id}
              initial={{ opacity: 0, height: 0, y: -10, scale: 0.985 }}
              animate={{ opacity: 1, height: 'auto', y: 0, scale: 1 }}
              exit={{ opacity: 0, height: 0, scale: 0.98 }}
              transition={{
                height: { duration: 0.32, ease: [0.45, 0.02, 0.2, 1] },
                opacity: { duration: 0.22 },
                y: { duration: 0.3, ease: [0.22, 1, 0.36, 1] },
                scale: { duration: 0.3, ease: [0.22, 1, 0.36, 1] },
              }}
              style={{ overflow: 'hidden', flexShrink: 0 }}
            >
              <div style={{ paddingBottom: isLastJob ? 0 : 8 }}>
                <Card
                  size="small"
                  styles={{
                    body: {
                      padding: '10px 12px',
                      display: 'flex',
                      flexDirection: 'column',
                      gap: 6,
                    },
                  }}
                  style={{
                    background: token.colorFillAlter,
                    borderColor:
                      job.status === 'failed' ? token.colorErrorBorder : token.colorBorderSecondary,
                  }}
                >
              {/* 第一行：左侧容器名（失败时同行附紧凑版本号），右侧操作组 */}
              <Flex align="center" justify="space-between" gap={8} style={{ minWidth: 0 }}>
                <Flex align="center" gap={6} style={{ minWidth: 0, flex: 1 }}>
                  <Typography.Text
                    strong
                    ellipsis={{ tooltip: `${displayName} (${job.hostName})` }}
                    style={{ fontSize: token.fontSizeSM, minWidth: 0 }}
                  >
                    {displayName}
                  </Typography.Text>
                  {job.status === 'failed' && verText && (
                    <Space size={4} align="center" style={{ flexShrink: 0 }}>
                      <Tooltip title={verText.length > 24 ? verText : undefined}>
                        <Tag
                          variant="filled"
                          style={{
                            margin: 0,
                            fontFamily: token.fontFamilyCode,
                            fontSize: 11,
                            lineHeight: '18px',
                            paddingInline: 6,
                            maxWidth: 140,
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            flexShrink: 0,
                          }}
                        >
                          {verText}
                        </Tag>
                      </Tooltip>
                      <SameVersionHelpIcon
                        currentVersion={oldVer}
                        targetVersion={tgtVer}
                        oldHash={jobHashes.oldHash}
                        newHash={jobHashes.newHash}
                      />
                    </Space>
                  )}
                </Flex>

                <Space size={8} align="center" style={{ flexShrink: 0 }}>
                  {job.status === 'failed' ? (
                    <Space
                      size={6}
                      align="center"
                      separator={<Typography.Text type="secondary">·</Typography.Text>}
                    >
                      {job.errorAction === 'mirror' && job.hostId && (
                        <Typography.Link
                          onClick={() => useUIStore.getState().setActiveMirrorHostId(job.hostId)}
                          style={{ fontSize: 12, fontWeight: 500, whiteSpace: 'nowrap' }}
                        >
                          {t.home.errLinkMirror}
                        </Typography.Link>
                      )}
                      {job.errorAction === 'cred' && job.targetImageRef && (
                        <Typography.Link
                          onClick={() =>
                            useUIStore.getState().setActiveRegCredTarget({
                              imageRef: job.targetImageRef,
                              jobId: job.id,
                            })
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
                  ) : (
                    <Button size="small" onClick={() => setActiveLogJobId(job.id)}>
                      {t.queue.detailBtn}
                    </Button>
                  )}
                  {job.status === 'failed' && job.retryable !== false && !isTargetBusyInQueue(job) && (
                    <Button
                      size="small"
                      type="primary"
                      loading={Boolean(retryingIds[job.id])}
                      onClick={() => handleRetry(job)}
                    >
                      {t.queue.retryBtn}
                    </Button>
                  )}
                </Space>
              </Flex>

              {/* 第二行：非失败状态下版本号变化标签独占全宽 */}
              {job.status !== 'failed' && verText && (
                <Flex align="center" gap={6} style={{ minWidth: 0 }}>
                  <Tooltip title={verText.length > 28 ? verText : undefined}>
                    <Tag
                      variant="filled"
                      style={{
                        margin: 0,
                        fontFamily: token.fontFamilyCode,
                        fontSize: 12,
                        maxWidth: '100%',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        verticalAlign: 'bottom',
                      }}
                    >
                      {verText}
                    </Tag>
                  </Tooltip>
                  <SameVersionHelpIcon
                    currentVersion={oldVer}
                    targetVersion={tgtVer}
                    oldHash={jobHashes.oldHash}
                    newHash={jobHashes.newHash}
                  />
                </Flex>
              )}

              {/* 第三行：阶段文案 / 字节进度 / 结构化失败说明 */}
              {job.status === 'failed' ? (
                (() => {
                  const errTitle =
                    job.errorTitle ||
                    (job.kind === 'create' ? t.createContainer.installFailedTitle : t.queue.statusFailed)
                  const errDetail =
                    job.errorTitle
                      ? job.errorDetail || ''
                      : phaseText && phaseText !== errTitle
                        ? phaseText
                        : ''
                  return (
                    <div
                      style={{
                        background: token.colorErrorBg,
                        borderRadius: token.borderRadiusSM,
                        padding: '6px 8px',
                      }}
                    >
                      <div
                        style={{
                          fontSize: token.fontSizeSM,
                          fontWeight: 600,
                          color: token.colorError,
                          lineHeight: 1.4,
                        }}
                      >
                        {errTitle}
                      </div>
                      {errDetail && (
                        <div style={{ marginTop: 2 }}>
                          <div
                            style={{
                              fontSize: 12,
                              color: token.colorTextSecondary,
                              lineHeight: 1.45,
                              wordBreak: 'break-word',
                              ...(expandedErrIds[job.id]
                                ? {}
                                : {
                                    display: '-webkit-box',
                                    WebkitLineClamp: 2,
                                    WebkitBoxOrient: 'vertical',
                                    overflow: 'hidden',
                                  }),
                            }}
                          >
                            {errDetail}
                          </div>
                          {errDetail.length > 90 && (
                            <Typography.Link
                              onClick={() =>
                                setExpandedErrIds((prev) => ({
                                  ...prev,
                                  [job.id]: !prev[job.id],
                                }))
                              }
                              style={{ fontSize: 12, color: token.colorTextSecondary }}
                            >
                              {expandedErrIds[job.id]
                                ? t.home.collapseError
                                : t.home.expandError}
                            </Typography.Link>
                          )}
                        </div>
                      )}
                    </div>
                  )
                })()
              ) : (
                <Flex align="center" justify="space-between" gap={8}>
                  <Typography.Text
                    type={
                      job.status === 'succeeded'
                        ? 'success'
                        : isExtractingStage
                          ? undefined
                          : 'secondary'
                    }
                    strong={job.status === 'succeeded' || isExtractingStage}
                    ellipsis={{ tooltip: phaseText }}
                    style={{
                      fontSize: token.fontSizeSM,
                      minWidth: 0,
                      flex: 1,
                      color: isExtractingStage ? extractTextColor : undefined,
                    }}
                  >
                    {phaseText}
                  </Typography.Text>
                  {hasBytes && (
                    <Typography.Text
                      type="secondary"
                      style={{
                        fontFamily: token.fontFamilyCode,
                        fontVariantNumeric: 'tabular-nums',
                        fontSize: 11,
                        flexShrink: 0,
                      }}
                    >
                      {byteText}
                    </Typography.Text>
                  )}
                </Flex>
              )}

              {/* 第四行：分层细条（默认：蓝=下载，紫罗兰流光=正在解压，绿=完成）或 整体单条 */}
              {showLayered ? (
                <Flex align="center" gap={8}>
                  <Flex
                    align="center"
                    gap={layers.length > 24 ? 2 : 3}
                    style={{ flex: 1, minWidth: 0 }}
                  >
                    {layers.map((layer, idx) => {
                      const isDone = job.status === 'succeeded' || layer.status === 'done'
                      const isExtracting = !isDone && layer.status === 'extracting'
                      const isDownloaded = !isDone && !isExtracting && isLayerDownloaded(layer)
                      const isDownloading = !isDone && !isExtracting && !isDownloaded && layer.status === 'downloading'
                      const stagePct = Math.max(0, Math.min(100, layer.percent ?? 0))
                      const pct = isDone
                        ? 100
                        : isExtracting
                          ? Math.max(6, stagePct)
                          : isDownloaded
                            ? 100
                            : isDownloading
                              ? stagePct
                              : 0
                      const isFailedLayer =
                        job.status === 'failed' &&
                        !isDone &&
                        (hasExtracting
                          ? layer.status === 'extracting'
                          : isDownloading || isDownloaded || pct > 0)
                      const slotBg =
                        isExtracting && job.status === 'running'
                          ? DOWNLOADED_SLOT_BG
                          : token.colorFillSecondary
                      const fillBg = isDone
                        ? token.colorSuccess
                        : isFailedLayer
                          ? token.colorError
                          : job.status === 'failed'
                            ? token.colorTextQuaternary
                            : isExtracting
                              ? EXTRACT_BAR_COLOR
                              : token.colorPrimary
                      const fillOpacity =
                        !isDone && !isFailedLayer && job.status !== 'failed' && isDownloaded
                          ? 0.52
                          : 1
                      const tierFlex = getLayerTierFlex(layer, maxLayerBytes)
                      const sizeInfo =
                        !isDone && layer.total > 0
                          ? ` · ${formatBytes(layer.current)} / ${formatBytes(layer.total)} (${Math.round(stagePct)}%)`
                          : isDone && (layer.sizeBytes ?? 0) > 0
                            ? ` · ${formatBytes(layer.sizeBytes ?? 0)}`
                            : stagePct > 0 && !isDone && !isDownloaded
                              ? ` (${Math.round(stagePct)}%)`
                              : ''
                      const tip = `${t.queue.layerIdLabel} ${layer.id || idx + 1}: ${formatLayerStatus(layer, isDone)}${sizeInfo}`

                      return (
                        <Tooltip key={layer.id || idx} title={tip} mouseEnterDelay={0.15}>
                          <div
                            title={tip}
                            style={{
                              flex: `${tierFlex} 1 0%`,
                              minWidth: layers.length > 24 ? 3 : 4,
                              height: 8,
                              borderRadius: token.borderRadiusXS,
                              background: slotBg,
                              overflow: 'hidden',
                            }}
                          >
                            <div
                              className={
                                isExtracting && job.status === 'running'
                                  ? 'dk-card-progress-fill'
                                  : undefined
                              }
                              style={{
                                width: `${pct}%`,
                                height: '100%',
                                borderRadius: token.borderRadiusXS,
                                background: fillBg,
                                opacity: fillOpacity,
                                transition: 'width 0.2s ease, background-color 0.2s ease',
                              }}
                            />
                          </div>
                        </Tooltip>
                      )
                    })}
                  </Flex>
                  <Typography.Text
                    type="secondary"
                    style={{
                      fontFamily: token.fontFamilyCode,
                      fontVariantNumeric: 'tabular-nums',
                      fontSize: 11,
                      flexShrink: 0,
                    }}
                  >
                    {doneLayers}/{layers.length}
                  </Typography.Text>
                </Flex>
              ) : job.status === 'failed' && Math.round(unifiedPct) <= 0 ? null : progressStyle ===
                'layered' ? (
                <Flex align="center" gap={8}>
                  <div
                    className={
                      (job.status === 'queued' || job.status === 'running') &&
                      Math.round(unifiedPct) <= 0
                        ? 'dk-queue-waiting-slot'
                        : undefined
                    }
                    style={{
                      flex: 1,
                      minWidth: 0,
                      height: 8,
                      borderRadius: token.borderRadiusXS,
                      background: token.colorFillSecondary,
                      overflow: 'hidden',
                    }}
                  >
                    {Math.round(unifiedPct) > 0 && (
                      <div
                        className={
                          job.status === 'running' ? 'dk-card-progress-fill' : undefined
                        }
                        style={{
                          width: `${Math.round(unifiedPct)}%`,
                          height: '100%',
                          borderRadius: token.borderRadiusXS,
                          background:
                            job.status === 'succeeded'
                              ? token.colorSuccess
                              : job.status === 'failed'
                                ? token.colorError
                                : isExtractingStage
                                  ? EXTRACT_BAR_COLOR
                                  : token.colorPrimary,
                          transition: 'width 0.2s ease, background-color 0.2s ease',
                        }}
                      />
                    )}
                  </div>
                  <Typography.Text
                    type="secondary"
                    style={{
                      fontFamily: token.fontFamilyCode,
                      fontVariantNumeric: 'tabular-nums',
                      fontSize: 11,
                      flexShrink: 0,
                    }}
                  >
                    {Math.round(unifiedPct)}%
                  </Typography.Text>
                </Flex>
              ) : (
                <Progress
                  size="small"
                  percent={Math.round(unifiedPct)}
                  strokeColor={
                    job.status === 'running' && isExtractingStage ? EXTRACT_BAR_COLOR : undefined
                  }
                  status={
                    job.status === 'failed'
                      ? 'exception'
                      : job.status === 'succeeded'
                        ? 'success'
                        : job.status === 'running'
                          ? 'active'
                          : 'normal'
                  }
                  style={{ margin: 0 }}
                />
              )}
                </Card>
              </div>
            </motion.div>
          )
        })}
        </AnimatePresence>
      </div>
    </Card>
  )
}
