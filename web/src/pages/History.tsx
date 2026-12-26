import { useMemo, useState } from 'react'
import {
  Alert,
  Button,
  Card,
  Collapse,
  Descriptions,
  Dropdown,
  Empty,
  Flex,
  Modal,
  Progress,
  Segmented,
  Space,
  Tag,
  Timeline,
  Tooltip,
  Typography,
  message,
  theme,
  type MenuProps,
} from 'antd'
import {
  ArrowRightOutlined,
  ClearOutlined,
  DeleteOutlined,
  DownOutlined,
  ExclamationCircleFilled,
  RollbackOutlined,
} from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, showApiError, type UpdateJobItem } from '../api/client'
import SameVersionHelpIcon from '../components/SameVersionHelpIcon'
import TerminalLogBox from '../components/TerminalLogBox'
import { resolveJobComparisonHashes } from '../components/versionUtils'
import { useI18n } from '../i18n'
import { mergeMonotonicJob, useUIStore } from '../store/ui'
import {
  EXTRACT_BAR_COLOR,
  areJobLayersReadyForDisplay,
  getExtractTextColor,
  resolveJobProgressDisplay,
} from '../utils/pullProgress'

export default function HistoryPage() {
  const { locale, t } = useI18n()
  const { token } = theme.useToken()
  const qc = useQueryClient()
  const [modal, modalContextHolder] = Modal.useModal()
  const [tab, setTab] = useState<'updates' | 'scans'>('updates')
  const [verifyingId, setVerifyingId] = useState<string | null>(null)
  const [retryingId, setRetryingId] = useState<string | null>(null)
  const [rollbackModalJob, setRollbackModalJob] = useState<UpdateJobItem | null>(null)
  const [rollbackRef, setRollbackRef] = useState('')
  const [dataWarning, setDataWarning] = useState('')
  const [rollingBack, setRollingBack] = useState(false)
  const [clearing, setClearing] = useState(false)
  const [clearAllModalOpen, setClearAllModalOpen] = useState(false)

  const updatesQuery = useQuery({
    queryKey: ['updates', locale],
    queryFn: api.listUpdates,
    refetchInterval: 4000,
  })
  const runsQuery = useQuery({ queryKey: ['check-runs', locale], queryFn: api.checkRuns })

  const scanItems = runsQuery.data?.items ?? []
  const activeUpdateJobs = useUIStore((s) => s.activeUpdateJobs)
  const updateQueueJobs = useUIStore((s) => s.updateQueueJobs)

  // 将 SSE 实时进度合并进历史列表，消除 4 秒轮询滞后
  const updateItems = useMemo(() => {
    const raw = updatesQuery.data?.items ?? []
    const seen = new Set<string>()
    const merged: UpdateJobItem[] = raw.map((item) => {
      seen.add(item.id)
      if (item.status === 'succeeded' || item.status === 'failed') {
        return item
      }
      const live = updateQueueJobs[item.id]
      if (!live) return item
      return mergeMonotonicJob(item, live)
    })
    const liveExtras: UpdateJobItem[] = []
    for (const live of Object.values(updateQueueJobs)) {
      if (!seen.has(live.id)) {
        liveExtras.push(live)
      }
    }
    if (liveExtras.length > 0) {
      liveExtras.sort((a, b) => (b.startedAt || 0) - (a.startedAt || 0))
      return [...liveExtras, ...merged]
    }
    return merged
  }, [updatesQuery.data?.items, updateQueueJobs])

  const extractTextColor = getExtractTextColor(token.colorBgContainer)

  // 同一项目/容器仅在其“最新一条记录仍是失败”且当前未在执行更新时才展示「重试」按钮
  // NOTE: 直接基于 4 秒轮询的持久化列表计算可重试集合，不与 SSE 瞬态队列强耦合，避免引入额外前端状态竞争。
  const retryableJobIds = useMemo(() => {
    const items = updatesQuery.data?.items ?? []
    const seenSvc = new Set<string>()
    const seenWholeApp = new Set<string>()
    const seenAnySvcInApp = new Set<string>()
    const allow = new Set<string>()
    const activeAppKeys = new Set(
      Object.values(activeUpdateJobs)
        .map((j) => j.appKey)
        .filter(Boolean),
    )
    for (const j of items) {
      const sk = j.serviceKey || j.appKey
      const ak = j.appKey || sk
      const isWholeApp = !j.serviceKey || j.serviceKey === j.appKey
      const hasActive =
        Boolean(sk && activeUpdateJobs[sk]) ||
        Boolean(ak && activeUpdateJobs[ak]) ||
        (isWholeApp && Boolean(ak && activeAppKeys.has(ak)))
      const superseded =
        seenSvc.has(sk) ||
        seenWholeApp.has(ak) ||
        (isWholeApp && seenAnySvcInApp.has(ak)) ||
        hasActive
      if (!superseded && j.status === 'failed' && j.retryable !== false) {
        allow.add(j.id)
      }
      if (sk) seenSvc.add(sk)
      if (ak) {
        seenAnySvcInApp.add(ak)
        if (isWholeApp) seenWholeApp.add(ak)
      }
    }
    return allow
  }, [updatesQuery.data?.items, activeUpdateJobs])

  const failedCount = updateItems.filter((j) => j.status === 'failed').length
  const clearableCount = updateItems.filter(
    (j) => j.status === 'succeeded' || j.status === 'failed',
  ).length

  const triggerLabel = (tr: string) => {
    if (tr === 'manual') return t.history.triggerManual
    if (tr === 'schedule') return t.history.triggerSchedule
    return t.history.triggerStartup
  }

  const changeTag = (chg: string) => {
    if (chg === 'appeared') return <Tag color="processing">{t.history.changeAppeared}</Tag>
    if (chg === 'changed') return <Tag color="warning">{t.history.changeChanged}</Tag>
    return <Tag color="success">{t.history.changeResolved}</Tag>
  }

  const statusTag = (st: string) => {
    if (st === 'succeeded') return <Tag color="success">{t.history.statusSucceeded}</Tag>
    if (st === 'failed') return <Tag color="error">{t.history.statusFailed}</Tag>
    return <Tag color="processing">{t.history.statusRunning}</Tag>
  }

  const onRetryJob = async (job: UpdateJobItem) => {
    setRetryingId(job.id)
    try {
      const next = await api.retryUpdateJob(job.id)
      const st = useUIStore.getState()
      st.dismissQueueJob(job.id)
      st.upsertUpdateJob(next)
      message.info(t.home.updating)
      await qc.invalidateQueries({ queryKey: ['updates'] })
    } catch (e) {
      showApiError(e)
    } finally {
      setRetryingId(null)
    }
  }

  const onVerifyRollback = async (job: UpdateJobItem) => {
    const sk = job.serviceKey || job.appKey
    const ak = job.appKey || sk
    const isWholeApp = !job.serviceKey || job.serviceKey === job.appKey
    const hasActive =
      Boolean(sk && activeUpdateJobs[sk]) ||
      Boolean(ak && activeUpdateJobs[ak]) ||
      (isWholeApp && Boolean(ak && Object.values(activeUpdateJobs).some((aj) => aj.appKey === ak)))
    if (hasActive) {
      message.warning(t.home.updating)
      return
    }
    setVerifyingId(job.id)
    try {
      const res = await api.verifyRollback(job.id)
      qc.invalidateQueries({ queryKey: ['updates'] })
      if (!res.eligible) {
        modal.warning({
          title: t.history.rollbackUnavailable,
          content: res.reasonText || job.rollbackReasonText || t.history.rollbackUnavailable,
        })
        return
      }
      setRollbackRef(res.rollbackRef || job.rollbackRef || job.oldImageRef)
      setDataWarning(res.dataWarning || '')
      setRollbackModalJob(job)
    } catch (e) {
      showApiError(e)
    } finally {
      setVerifyingId(null)
    }
  }

  const onConfirmRollback = async () => {
    if (!rollbackModalJob) return
    setRollingBack(true)
    try {
      const rbJob = await api.executeRollback(rollbackModalJob.id)
      if (rbJob?.id) {
        useUIStore.getState().upsertUpdateJob(rbJob)
      }
      message.success(t.history.rollbackStarted)
      setRollbackModalJob(null)
      qc.invalidateQueries({ queryKey: ['updates'] })
    } catch (e) {
      showApiError(e)
    } finally {
      setRollingBack(false)
    }
  }

  const onClearFailed = async () => {
    setClearing(true)
    try {
      const res = await api.clearUpdates('failed')
      useUIStore.getState().clearJobsByScope('failed')
      await qc.invalidateQueries({ queryKey: ['updates'] })
      message.success(
        t.history.clearFailedDone.replace('{count}', String(res.deleted ?? failedCount)),
      )
    } catch (e) {
      showApiError(e)
    } finally {
      setClearing(false)
    }
  }

  const onConfirmClearAll = async () => {
    setClearing(true)
    try {
      await api.clearUpdates('all')
      useUIStore.getState().clearJobsByScope('all')
      setClearAllModalOpen(false)
      await qc.invalidateQueries({ queryKey: ['updates'] })
      message.success(t.history.clearAllDone)
    } catch (e) {
      showApiError(e)
    } finally {
      setClearing(false)
    }
  }

  const clearMenuItems: MenuProps['items'] = [
    ...(failedCount > 0
      ? [
          {
            key: 'failed',
            icon: <ClearOutlined />,
            label: (
              <Flex align="center" justify="space-between" gap={16}>
                <span>{t.history.clearFailedItem}</span>
                <Tag
                  color="error"
                  style={{ margin: 0, borderRadius: 10, paddingInline: 6, lineHeight: '18px' }}
                >
                  {failedCount}
                </Tag>
              </Flex>
            ),
            onClick: () => void onClearFailed(),
          },
          { type: 'divider' as const },
        ]
      : []),
    {
      key: 'all',
      danger: true,
      icon: <DeleteOutlined />,
      label: t.history.clearAllItem,
      onClick: () => setClearAllModalOpen(true),
    },
  ]

  return (
    <Space orientation="vertical" size="large" style={{ width: '100%' }}>
      {modalContextHolder}
      <Flex justify="space-between" align="center" wrap gap={12}>
        <Typography.Title level={3} style={{ margin: 0 }}>
          {t.history.title}
        </Typography.Title>
        <Space size={10} wrap>
          {tab === 'updates' && clearableCount > 0 && (
            <Dropdown
              trigger={['click', 'hover']}
              placement="bottomRight"
              menu={{ items: clearMenuItems }}
            >
              <Button loading={clearing}>
                <Space size={6}>
                  <span>{t.history.clearMenuBtn}</span>
                  {failedCount > 0 && (
                    <Tag
                      color="error"
                      style={{
                        margin: 0,
                        paddingInline: 6,
                        lineHeight: '18px',
                        borderRadius: 10,
                        fontSize: token.fontSizeSM,
                      }}
                    >
                      {failedCount}
                    </Tag>
                  )}
                  <DownOutlined style={{ fontSize: 11, color: token.colorTextSecondary }} />
                </Space>
              </Button>
            </Dropdown>
          )}
          <Segmented
            value={tab}
            onChange={(v) => setTab(v as 'updates' | 'scans')}
            options={[
              { label: t.history.tabUpdates, value: 'updates' },
              { label: t.history.tabChecks, value: 'scans' },
            ]}
          />
        </Space>
      </Flex>

      {tab === 'updates' ? (
        updateItems.length === 0 ? (
          <Card style={{ textAlign: 'center', padding: '32px 16px' }}>
            <Empty description={t.history.emptyUpdates} />
          </Card>
        ) : (
          <Space orientation="vertical" size="middle" style={{ width: '100%' }}>
            {updateItems.map((job) => (
              <Card key={job.id} size="small">
                <Space orientation="vertical" size={8} style={{ width: '100%' }}>
                  <Flex justify="space-between" align="center" wrap gap={8}>
                    <Space wrap>
                      <Tag
                        color={
                          job.kind === 'rollback'
                            ? 'purple'
                            : job.kind === 'create'
                              ? 'cyan'
                              : 'blue'
                        }
                      >
                        {job.kind === 'rollback'
                          ? t.history.kindRollback
                          : job.kind === 'create'
                            ? t.history.kindCreate
                            : t.history.kindUpgrade}
                      </Tag>
                      <Typography.Text strong>
                        {job.appName}
                        {job.serviceName && job.serviceName !== 'main' && job.serviceName !== job.appName
                          ? ` / ${job.serviceName}`
                          : ''}
                      </Typography.Text>
                      <Typography.Text type="secondary">({job.hostName})</Typography.Text>
                      {statusTag(job.status)}
                      <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                        {new Date(job.startedAt * 1000).toLocaleString(locale)}
                      </Typography.Text>
                    </Space>

                    <Space wrap>
                      <Button
                        size="small"
                        onClick={() => useUIStore.getState().setActiveLogJobId(job.id)}
                      >
                        {t.home.viewLogs}
                      </Button>
                      {retryableJobIds.has(job.id) && (
                        <Button
                          size="small"
                          type="primary"
                          loading={retryingId === job.id}
                          onClick={() => onRetryJob(job)}
                        >
                          {t.queue.retryBtn}
                        </Button>
                      )}
                      {job.kind === 'upgrade' &&
                        job.status === 'succeeded' &&
                        (job.rollbackEligible ? (
                          <Button
                            size="small"
                            icon={<RollbackOutlined />}
                            loading={verifyingId === job.id}
                            onClick={() => onVerifyRollback(job)}
                          >
                            {t.history.verifyRollbackBtn}
                          </Button>
                        ) : (
                          <Tooltip
                            title={job.rollbackReasonText || t.history.rollbackUnavailable}
                            placement="topRight"
                          >
                            <span style={{ display: 'inline-block', cursor: 'not-allowed' }}>
                              <Button
                                size="small"
                                icon={<RollbackOutlined />}
                                disabled
                                style={{ pointerEvents: 'none' }}
                              >
                                {t.history.verifyRollbackBtn}
                              </Button>
                            </span>
                          </Tooltip>
                        ))}
                    </Space>
                  </Flex>

                  <Space size={6} wrap>
                    {job.kind !== 'create' && (
                      <>
                        <Tag style={{ fontFamily: token.fontFamilyCode, margin: 0 }}>
                          {job.oldVersion || job.oldImageRef || t.home.unknownCurrent}
                        </Tag>
                        <ArrowRightOutlined style={{ fontSize: token.fontSizeSM }} />
                      </>
                    )}
                    <Tag
                      color="processing"
                      style={{ fontFamily: token.fontFamilyCode, fontWeight: 600, margin: 0 }}
                    >
                      {job.targetVersion || job.targetImageRef || t.home.newImageDetected}
                    </Tag>
                    {job.kind !== 'create' &&
                      (() => {
                        const hs = resolveJobComparisonHashes(job)
                        return (
                          <SameVersionHelpIcon
                            currentVersion={job.oldVersion}
                            targetVersion={job.targetVersion}
                            oldHash={hs.oldHash}
                            newHash={hs.newHash}
                          />
                        )
                      })()}
                  </Space>

                  {job.status !== 'succeeded' &&
                    job.status !== 'failed' &&
                    (() => {
                      const { isExtractingStage, phaseText, byteText } = resolveJobProgressDisplay(
                        job,
                        t,
                      )
                      const rawTotalLayers = job.progress?.totalLayers ?? 0
                      const totalLayers =
                        rawTotalLayers > 0 &&
                        (!(job.progress?.layers && job.progress.layers.length > 0) ||
                          areJobLayersReadyForDisplay(job))
                          ? rawTotalLayers
                          : 0
                      const rightStat =
                        totalLayers > 0
                          ? `${t.home.layerStat
                              .replace('{done}', String(job.progress?.completedLayers ?? 0))
                              .replace('{total}', String(totalLayers))}${byteText ? ` (${byteText})` : ''}`
                          : byteText
                      return (
                        <div>
                          <Flex justify="space-between" align="center" gap={8}>
                            <Typography.Text
                              type={isExtractingStage ? undefined : 'secondary'}
                              strong={isExtractingStage}
                              ellipsis
                              style={{
                                fontSize: token.fontSizeSM,
                                flex: 1,
                                minWidth: 0,
                                color: isExtractingStage ? extractTextColor : undefined,
                              }}
                            >
                              {phaseText}
                            </Typography.Text>
                            {rightStat && (
                              <Typography.Text
                                type="secondary"
                                style={{
                                  fontSize: token.fontSizeSM,
                                  fontVariantNumeric: 'tabular-nums',
                                  flexShrink: 0,
                                }}
                              >
                                {rightStat}
                              </Typography.Text>
                            )}
                          </Flex>
                          <Progress
                            percent={job.progress?.percent ?? 0}
                            size="small"
                            strokeColor={isExtractingStage ? EXTRACT_BAR_COLOR : undefined}
                            status="active"
                          />
                        </div>
                      )
                    })()}

                  {job.errorMsg && <Alert type="error" showIcon title={job.errorMsg} />}

                  <Collapse
                    ghost
                    size="small"
                    destroyOnHidden
                    styles={{
                      header: { paddingInline: 0 },
                      body: { paddingInline: 0, paddingBottom: 0 },
                    }}
                    items={[
                      {
                        key: 'details',
                        label: t.history.logsLabel,
                        children: (
                          <Space orientation="vertical" size="small" style={{ width: '100%' }}>
                            <Descriptions column={1} size="small">
                              <Descriptions.Item label={t.history.imageAddrLabel}>
                                {!job.oldImageRef ||
                                !job.targetImageRef ||
                                job.oldImageRef === job.targetImageRef ? (
                                  <Typography.Text code>
                                    {job.targetImageRef || job.oldImageRef}
                                  </Typography.Text>
                                ) : (
                                  <>
                                    <Typography.Text code>{job.oldImageRef}</Typography.Text>{' '}
                                    <ArrowRightOutlined style={{ fontSize: token.fontSizeSM }} />{' '}
                                    <Typography.Text code>{job.targetImageRef}</Typography.Text>
                                  </>
                                )}
                              </Descriptions.Item>
                              {job.oldRepoDigest && (
                                <Descriptions.Item label={t.history.oldDigestLabel}>
                                  <Typography.Text
                                    code
                                    style={{ fontSize: token.fontSizeSM, wordBreak: 'break-all' }}
                                  >
                                    {job.oldRepoDigest}
                                  </Typography.Text>
                                </Descriptions.Item>
                              )}
                              {(job.targetRepoDigest || job.newRepoDigest) && (
                                <Descriptions.Item label={t.history.targetDigestLabel}>
                                  <Typography.Text
                                    code
                                    style={{ fontSize: token.fontSizeSM, wordBreak: 'break-all' }}
                                  >
                                    {job.targetRepoDigest || job.newRepoDigest}
                                  </Typography.Text>
                                </Descriptions.Item>
                              )}
                              {(job.oldMatchedTags?.length ?? 0) > 0 && (
                                <Descriptions.Item label={t.history.oldTagsLabel}>
                                  <Space size={[4, 4]} wrap>
                                    {job.oldMatchedTags?.map((tg) => (
                                      <Tag
                                        key={tg}
                                        style={{ margin: 0, fontFamily: token.fontFamilyCode }}
                                      >
                                        {tg}
                                      </Tag>
                                    ))}
                                  </Space>
                                </Descriptions.Item>
                              )}
                            </Descriptions>
                            {(Boolean(job.logs) ||
                              job.status === 'running' ||
                              job.status === 'queued') && (
                              <TerminalLogBox
                                jobId={job.id}
                                status={job.status}
                                initialLogs={job.logs}
                                fallbackMeta={job}
                                height={240}
                                showCopyOverlay
                              />
                            )}
                          </Space>
                        ),
                      },
                    ]}
                  />
                </Space>
              </Card>
            ))}
          </Space>
        )
      ) : scanItems.length === 0 ? (
        <Card style={{ textAlign: 'center', padding: '32px 16px' }}>
          <Empty description={t.history.empty} />
        </Card>
      ) : (
        <Timeline
          items={scanItems.map((r) => ({
            key: r.id,
            children: (
              <Card size="small" style={{ marginBottom: 8 }}>
                <Space orientation="vertical" size={6} style={{ width: '100%' }}>
                  <Space wrap>
                    <Typography.Text strong>
                      {new Date(r.startedAt * 1000).toLocaleString(locale)}
                    </Typography.Text>
                    <Tag>{triggerLabel(r.trigger)}</Tag>
                    {r.status === 'running' && (
                      <Tag color="processing">{t.history.statusRunning}</Tag>
                    )}
                    {r.status === 'failed' && <Tag color="error">{t.history.statusFailed}</Tag>}
                    <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                      {t.history.summary
                        .replace('{total}', String(r.summary?.total ?? 0))
                        .replace('{normal}', String(r.summary?.normal ?? 0))
                        .replace('{caution}', String(r.summary?.caution ?? 0))
                        .replace('{failed}', String(r.summary?.failed ?? 0))}
                    </Typography.Text>
                  </Space>
                  {r.changes && r.changes.length > 0 ? (
                    <Space orientation="vertical" size={4}>
                      {r.changes.map((c, idx) => (
                        <Space key={idx} size={6} wrap>
                          {changeTag(c.change)}
                          <Typography.Text strong>
                            {c.appName}
                            {c.serviceName && c.serviceName !== 'main' && c.serviceName !== c.appName
                              ? `/${c.serviceName}`
                              : ''}
                          </Typography.Text>
                          <Typography.Text type="secondary">({c.hostName})</Typography.Text>
                          {c.targetVersion && (
                            <Space size={4}>
                              <Typography.Text code>
                                {c.currentVersion || t.home.unknownCurrent}
                              </Typography.Text>
                              <ArrowRightOutlined style={{ fontSize: token.fontSizeSM }} />
                              <Typography.Text code>{c.targetVersion}</Typography.Text>
                            </Space>
                          )}
                        </Space>
                      ))}
                    </Space>
                  ) : (
                    <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                      {t.history.noChanges}
                    </Typography.Text>
                  )}
                </Space>
              </Card>
            ),
          }))}
        />
      )}

      <Modal
        open={Boolean(rollbackModalJob)}
        title={t.history.rollbackModalTitle}
        okText={t.history.rollbackConfirmBtn}
        cancelText={t.ignoreModal.cancel}
        confirmLoading={rollingBack}
        onOk={onConfirmRollback}
        onCancel={() => setRollbackModalJob(null)}
      >
        <Space orientation="vertical" size="middle" style={{ width: '100%' }}>
          <Descriptions column={1} size="small">
            <Descriptions.Item label={t.history.rollbackTargetLabel}>
              <Typography.Text code>{rollbackRef}</Typography.Text>
            </Descriptions.Item>
          </Descriptions>
          {dataWarning && <Alert type="warning" showIcon title={dataWarning} />}
        </Space>
      </Modal>

      <Modal
        open={clearAllModalOpen}
        title={
          <Space size={8}>
            <ExclamationCircleFilled style={{ color: token.colorWarning }} />
            <span>{t.history.clearAllModalTitle}</span>
          </Space>
        }
        okText={t.history.clearAllConfirmBtn}
        okButtonProps={{ danger: true }}
        cancelText={t.ignoreModal.cancel}
        confirmLoading={clearing}
        onOk={onConfirmClearAll}
        onCancel={() => setClearAllModalOpen(false)}
      >
        <Typography.Paragraph style={{ marginBottom: 0 }}>
          {t.history.clearAllModalDesc}
        </Typography.Paragraph>
      </Modal>
    </Space>
  )
}
