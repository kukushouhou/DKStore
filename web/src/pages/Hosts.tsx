import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Alert,
  Button,
  Card,
  Col,
  Empty,
  Flex,
  Form,
  Input,
  InputNumber,
  Modal,
  Radio,
  Row,
  Segmented,
  Space,
  Tag,
  Timeline,
  Typography,
  message,
  theme,
} from 'antd'
import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  CloudServerOutlined,
  CopyOutlined,
  DesktopOutlined,
  HddOutlined,
  KeyOutlined,
  MinusCircleOutlined,
  PlusOutlined,
  ReloadOutlined,
  SyncOutlined,
  WarningOutlined,
  WifiOutlined,
} from '@ant-design/icons'
import { useSearchParams } from 'react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  api,
  ApiError,
  copyTextSafe,
  showApiError,
  type HostInput,
  type HostItem,
  type HostRuntimeStat,
  type HostTestResult,
} from '../api/client'
import HostCard from '../components/HostCard'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'

type PlatformId = 'synology' | 'fnos' | 'openwrt' | 'linux' | 'local'

interface PlatformSpec {
  id: PlatformId
  kind: 'synology' | 'fnos' | 'openwrt' | 'docker'
  transports: ('dsm_api' | 'ssh' | 'local')[]
  defaultTransport: 'dsm_api' | 'ssh' | 'local'
}

const PLATFORM_SPECS: PlatformSpec[] = [
  {
    id: 'synology',
    kind: 'synology',
    transports: ['dsm_api', 'ssh'],
    defaultTransport: 'dsm_api',
  },
  {
    id: 'fnos',
    kind: 'fnos',
    transports: ['ssh'],
    defaultTransport: 'ssh',
  },
  {
    id: 'openwrt',
    kind: 'openwrt',
    transports: ['ssh'],
    defaultTransport: 'ssh',
  },
  {
    id: 'linux',
    kind: 'docker',
    transports: ['ssh'],
    defaultTransport: 'ssh',
  },
  {
    id: 'local',
    kind: 'docker',
    transports: ['local'],
    defaultTransport: 'local',
  },
]

export default function HostsPage() {
  const { locale, t } = useI18n()
  const { token } = theme.useToken()
  const qc = useQueryClient()
  const setActiveMirrorHostId = useUIStore((s) => s.setActiveMirrorHostId)
  const openCreateModal = useUIStore((s) => s.openCreateModal)
  const [searchParams, setSearchParams] = useSearchParams()
  const authQuery = useQuery({ queryKey: ['authStatus'], queryFn: api.authStatus })
  const hostsQuery = useQuery({ queryKey: ['hosts', locale], queryFn: api.listHosts })

  // 本地已收录快照（纯 SQLite 读取，首次进入毫秒级直出）
  const cachedMetricsQuery = useQuery({
    queryKey: ['host-metrics-cached'],
    queryFn: () => api.listHostMetrics({ cached: true }),
    staleTime: 30000,
  })

  // 实时设备资源轮询（对齐容器列表页，每 10 秒刷新并回写快照）
  const liveMetricsQuery = useQuery({
    queryKey: ['host-metrics'],
    queryFn: () => api.listHostMetrics(),
    refetchInterval: 10000,
  })

  const [modalOpen, setModalOpen] = useState(false)
  const [editing, setEditing] = useState<HostItem | null>(null)
  const [platformId, setPlatformId] = useState<PlatformId>('synology')
  const [form] = Form.useForm<HostInput>()
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<HostTestResult | null>(null)
  const [generatedPubKey, setGeneratedPubKey] = useState('')
  const [saving, setSaving] = useState(false)
  const savingSessionRef = useRef<number | null>(null)

  // 2FA 即时弹窗状态（仅在测试连接或保存返回 needOtp 时弹出）
  const [otpModalOpen, setOtpModalOpen] = useState(false)
  const [otpCode, setOtpCode] = useState('')
  const [otpTrigger, setOtpTrigger] = useState<'test' | 'save'>('save')
  const [refreshingInfo, setRefreshingInfo] = useState(false)

  const canAddLocal = Boolean(hostsQuery.data?.canAddLocal)

  const visiblePlatforms = useMemo(() => {
    return PLATFORM_SPECS.filter((p) => {
      if (p.id === 'local') {
        if (editing) return editing.transport === 'local'
        return canAddLocal
      }
      if (editing && editing.transport === 'local') {
        return false
      }
      return true
    })
  }, [canAddLocal, editing])

  const selectPlatform = (nextId: PlatformId) => {
    const spec = PLATFORM_SPECS.find((p) => p.id === nextId) ?? PLATFORM_SPECS[0]
    setPlatformId(spec.id)
    setTestResult(null)
    const curUser = String(form.getFieldValue('sshUser') || '').trim()
    form.setFieldsValue({
      kind: spec.kind,
      transport: spec.defaultTransport,
      ...(spec.id === 'openwrt' && !curUser ? { sshUser: 'root' } : {}),
    })
  }

  const openAdd = () => {
    modalSessionRef.current += 1
    testSeqRef.current += 1
    setTesting(false)
    setSaving(false)
    setEditing(null)
    setTestResult(null)
    setGeneratedPubKey('')
    setOtpModalOpen(false)
    setOtpCode('')
    form.resetFields()
    setPlatformId('synology')
    form.setFieldsValue({
      name: '',
      kind: 'synology',
      transport: 'dsm_api',
      port: 22,
      sshAuth: 'password',
    })
    setModalOpen(true)
  }

  useEffect(() => {
    if (searchParams.get('connectLocal') === '1' && authQuery.data && hostsQuery.data) {
      modalSessionRef.current += 1
      testSeqRef.current += 1
      setTesting(false)
      setSaving(false)
      setEditing(null)
      setTestResult(null)
      setGeneratedPubKey('')
      setOtpModalOpen(false)
      setOtpCode('')
      form.resetFields()
      const instMode = authQuery.data.installMode
      if (instMode === 'synology_spk') {
        setPlatformId('synology')
        form.setFieldsValue({
          name: t.auth.spkDefaultName,
          kind: 'synology',
          transport: 'dsm_api',
          dsmUrl: 'http://127.0.0.1:5000',
          address: '127.0.0.1',
          port: 22,
          sshAuth: 'password',
        })
      } else if (canAddLocal) {
        setPlatformId('local')
        form.setFieldsValue({
          name:
            instMode === 'fnos_fpk'
              ? t.hosts.fnosLocalDefaultName
              : instMode === 'openwrt'
                ? t.hosts.openwrtLocalDefaultName
                : t.hosts.localDefaultName,
          kind:
            instMode === 'fnos_fpk'
              ? 'fnos'
              : instMode === 'openwrt'
                ? 'openwrt'
                : 'docker',
          transport: 'local',
        })
      } else if (instMode === 'fnos_fpk') {
        setPlatformId('fnos')
        form.setFieldsValue({
          name: t.hosts.fnosLocalDefaultName,
          kind: 'fnos',
          transport: 'ssh',
          address: '127.0.0.1',
          port: 22,
          sshAuth: 'password',
        })
      } else if (instMode === 'openwrt') {
        setPlatformId('openwrt')
        form.setFieldsValue({
          name: t.hosts.openwrtLocalDefaultName,
          kind: 'openwrt',
          transport: 'ssh',
          address: '127.0.0.1',
          port: 22,
          sshUser: 'root',
          sshAuth: 'password',
        })
      } else {
        setPlatformId('linux')
        form.setFieldsValue({
          name: t.hosts.localDefaultName,
          kind: 'docker',
          transport: 'ssh',
          address: '127.0.0.1',
          port: 22,
          sshAuth: 'password',
        })
      }
      setModalOpen(true)
      const next = new URLSearchParams(searchParams)
      next.delete('connectLocal')
      setSearchParams(next, { replace: true })
    }
  }, [
    authQuery.data,
    canAddLocal,
    form,
    hostsQuery.data,
    searchParams,
    setSearchParams,
    t.auth.spkDefaultName,
    t.hosts.fnosLocalDefaultName,
    t.hosts.localDefaultName,
    t.hosts.openwrtLocalDefaultName,
  ])

  const openEdit = (h: HostItem) => {
    modalSessionRef.current += 1
    testSeqRef.current += 1
    setTesting(false)
    setSaving(false)
    setEditing(h)
    setTestResult(null)
    setGeneratedPubKey('')
    setOtpModalOpen(false)
    setOtpCode('')
    form.resetFields()
    const initPlatform: PlatformId =
      h.transport === 'local'
        ? 'local'
        : h.kind === 'synology'
          ? 'synology'
          : h.kind === 'fnos'
            ? 'fnos'
            : h.kind === 'openwrt'
              ? 'openwrt'
              : 'linux'
    setPlatformId(initPlatform)
    form.setFieldsValue({
      name: h.name,
      kind: h.kind,
      transport: h.transport,
      address: h.address,
      port: h.port || 22,
      sshUser: h.sshUser,
      sshAuth: h.sshAuth || 'password',
      dsmUrl: h.dsmUrl,
      dsmUser: h.dsmUser,
    })
    setModalOpen(true)
  }

  const sanitizeHostPayload = (raw: HostInput): HostInput => {
    const out: HostInput = { ...raw }
    if (out.transport === 'local') {
      delete out.address
      delete out.port
      delete out.sshUser
      delete out.sshAuth
      delete out.sshSecret
      delete out.sshPassphrase
      delete out.dsmUrl
      delete out.dsmUser
      delete out.dsmSecret
      delete out.dsmOtpCode
      delete out.deviceTokenNonce
    } else if (out.transport === 'dsm_api') {
      delete out.address
      delete out.port
      delete out.sshUser
      delete out.sshAuth
      delete out.sshSecret
      delete out.sshPassphrase
    } else if (out.transport === 'ssh') {
      if (out.sshAuth !== 'key') {
        delete out.sshPassphrase
      }
      // SSH 模式不提供 DSM 附带字段，无条件清理防止群晖从 DSM 切为 SSH 时残留旧 dsmUrl/dsmUser
      delete out.dsmUrl
      delete out.dsmUser
      delete out.dsmSecret
      delete out.dsmOtpCode
      delete out.deviceTokenNonce
    }
    return out
  }

  const closeModal = () => {
    modalSessionRef.current += 1
    testSeqRef.current += 1
    setTesting(false)
    setSaving(false)
    setOtpModalOpen(false)
    setModalOpen(false)
  }

  const testSeqRef = useRef(0)
  const modalSessionRef = useRef(0)
  const runTest = async (extraOtp?: string) => {
    const seq = ++testSeqRef.current
    const session = modalSessionRef.current
    const vals = sanitizeHostPayload(form.getFieldsValue(true) as HostInput)
    if (extraOtp?.trim()) {
      vals.dsmOtpCode = extraOtp.trim()
    }
    setTesting(true)
    setTestResult(null)
    try {
      const res = await api.testHost(editing ? { ...vals, hostId: editing.id } : vals)
      if (seq !== testSeqRef.current || session !== modalSessionRef.current) return
      setTestResult(res)
      if (res.needOtp) {
        if (extraOtp?.trim()) {
          const failMsg = res.steps?.find((s) => s.status === 'error' && s.message)?.message
          message.error(failMsg || t.hosts.otpModalDesc)
        }
        setOtpTrigger('test')
        setOtpCode('')
        setOtpModalOpen(true)
      } else {
        setOtpModalOpen(false)
      }
    } catch (e) {
      if (seq !== testSeqRef.current || session !== modalSessionRef.current) return
      if (e instanceof ApiError && (e.code === 'need_otp' || e.testResult?.needOtp)) {
        if (e.testResult) setTestResult(e.testResult)
        if (extraOtp?.trim()) {
          message.error(e.message)
        }
        setOtpTrigger('test')
        setOtpCode('')
        setOtpModalOpen(true)
        return
      }
      showApiError(e)
    } finally {
      if (seq === testSeqRef.current && session === modalSessionRef.current) {
        setTesting(false)
      }
    }
  }

  const handleGenerateKey = async () => {
    try {
      const kp = await api.keygen()
      form.setFieldsValue({ sshAuth: 'key', sshSecret: kp.privateKey })
      setGeneratedPubKey(kp.authorizedKey)
    } catch (e) {
      showApiError(e)
    }
  }

  const handleSave = async (extraOtp?: string) => {
    const session = modalSessionRef.current
    if (savingSessionRef.current === session) return
    savingSessionRef.current = session
    try {
      try {
        await form.validateFields()
      } catch {
        return
      }
      const vals = sanitizeHostPayload(form.getFieldsValue(true) as HostInput)
      if (extraOtp?.trim()) {
        vals.dsmOtpCode = extraOtp.trim()
      }
      if (testResult?.deviceTokenNonce) {
        vals.deviceTokenNonce = testResult.deviceTokenNonce
      }
      delete vals.hostId
      setSaving(true)
      try {
        if (editing) {
          await api.updateHost(editing.id, vals)
        } else {
          await api.createHost(vals)
        }
        qc.invalidateQueries({ queryKey: ['authStatus'] })
        qc.invalidateQueries({ queryKey: ['hosts'] })
        qc.invalidateQueries({ queryKey: ['host-metrics'] })
        qc.invalidateQueries({ queryKey: ['host-metrics-cached'] })
        qc.invalidateQueries({ queryKey: ['overview'] })
        qc.invalidateQueries({ queryKey: ['containers'] })
        qc.invalidateQueries({ queryKey: ['containers-fast'] })
        qc.invalidateQueries({ queryKey: ['containers-cached'] })
        if (session !== modalSessionRef.current) return
        setOtpModalOpen(false)
        setOtpCode('')
        message.success(t.hosts.saved)
        setModalOpen(false)
      } catch (e) {
        if (session !== modalSessionRef.current) return
        if (e instanceof ApiError && e.testResult) {
          setTestResult(e.testResult)
        }
        if (e instanceof ApiError && (e.code === 'need_otp' || e.testResult?.needOtp)) {
          if (extraOtp?.trim()) {
            message.error(e.message)
          }
          setOtpTrigger('save')
          setOtpCode('')
          setOtpModalOpen(true)
          return
        }
        showApiError(e)
      } finally {
        if (session === modalSessionRef.current) {
          setSaving(false)
        }
      }
    } finally {
      if (savingSessionRef.current === session) {
        savingSessionRef.current = null
      }
    }
  }

  const onConfirmOtpModal = () => {
    if (otpTrigger === 'test') {
      runTest(otpCode)
    } else {
      handleSave(otpCode)
    }
  }

  const hosts = hostsQuery.data?.items ?? []

  const { metricsByHostId, isShowingCached } = useMemo(() => {
    const liveItems = liveMetricsQuery.data?.items
    const cachedItems = cachedMetricsQuery.data?.items
    const map = new Map<string, HostRuntimeStat>()
    if (liveItems) {
      for (const m of liveItems) map.set(m.hostId, m)
      return { metricsByHostId: map, isShowingCached: false }
    }
    if (cachedItems && cachedItems.some((m) => m.online)) {
      for (const m of cachedItems) map.set(m.hostId, m)
      return { metricsByHostId: map, isShowingCached: true }
    }
    return { metricsByHostId: map, isShowingCached: false }
  }, [cachedMetricsQuery.data?.items, liveMetricsQuery.data?.items])

  const liveOnlineByHostId = useMemo(() => {
    const map = new Map<string, boolean>()
    for (const m of liveMetricsQuery.data?.items ?? []) {
      map.set(m.hostId, m.online)
    }
    return map
  }, [liveMetricsQuery.data?.items])

  const handleRefresh = async () => {
    setRefreshingInfo(true)
    void liveMetricsQuery.refetch()
    try {
      const fresh = await api.refreshHosts()
      qc.setQueryData(['hosts', locale], fresh)
    } catch {
      void hostsQuery.refetch()
    } finally {
      setRefreshingInfo(false)
    }
  }

  const isRefreshing = refreshingInfo || hostsQuery.isFetching || liveMetricsQuery.isFetching
  const transportVal = Form.useWatch('transport', form)
  const authVal = Form.useWatch('sshAuth', form)
  const currentSpec = PLATFORM_SPECS.find((p) => p.id === platformId) ?? PLATFORM_SPECS[0]

  const effectiveTransport = transportVal || editing?.transport || currentSpec.defaultTransport
  const effectiveSshAuth = authVal || editing?.sshAuth || 'password'
  const canKeepDsmSecret = Boolean(editing && editing.transport === 'dsm_api')
  const canKeepSshPassword = Boolean(
    editing && editing.transport === 'ssh' && (editing.sshAuth || 'password') === 'password',
  )
  const canKeepSshKey = Boolean(
    editing && editing.transport === 'ssh' && editing.sshAuth === 'key' && !generatedPubKey,
  )
  const canKeepCurrentCred =
    effectiveTransport === 'dsm_api'
      ? canKeepDsmSecret
      : effectiveTransport === 'ssh'
        ? effectiveSshAuth === 'key'
          ? canKeepSshKey
          : canKeepSshPassword
        : false

  const platformMeta = (id: PlatformId) => {
    switch (id) {
      case 'synology':
        return {
          icon: <HddOutlined style={{ fontSize: 20, color: token.colorPrimary }} />,
          title: t.hosts.platformSynology,
          desc: t.hosts.platformSynologyDesc,
        }
      case 'fnos':
        return {
          icon: <HddOutlined style={{ fontSize: 20, color: token.colorPrimary }} />,
          title: t.hosts.platformFnos,
          desc: t.hosts.platformFnosDesc,
        }
      case 'openwrt':
        return {
          icon: <WifiOutlined style={{ fontSize: 20, color: token.colorPrimary }} />,
          title: t.hosts.platformOpenwrt,
          desc: t.hosts.platformOpenwrtDesc,
        }
      case 'linux':
        return {
          icon: <CloudServerOutlined style={{ fontSize: 20, color: token.colorPrimary }} />,
          title: t.hosts.platformLinux,
          desc: t.hosts.platformLinuxDesc,
        }
      case 'local':
        return {
          icon: <DesktopOutlined style={{ fontSize: 20, color: token.colorPrimary }} />,
          title: t.hosts.platformLocal,
          desc: t.hosts.platformLocalDesc,
        }
    }
  }

  return (
    <Space orientation="vertical" size="large" style={{ width: '100%' }}>
      <Flex justify="space-between" align="center" wrap gap={12}>
        <Space size={10} align="center" wrap>
          <Typography.Title level={3} style={{ margin: 0 }}>
            {t.hosts.title}
          </Typography.Title>
          {hosts.length > 0 && isShowingCached && isRefreshing && (
            <Tag icon={<SyncOutlined spin />} color="processing" style={{ margin: 0 }}>
              {t.hosts.syncingLiveBadge}
            </Tag>
          )}
        </Space>
        <Space wrap>
          {hosts.length > 0 && (
            <Button icon={<ReloadOutlined spin={isRefreshing} />} onClick={handleRefresh}>
              {t.hosts.refresh}
            </Button>
          )}
          <Button type="primary" icon={<PlusOutlined />} onClick={openAdd}>
            {t.hosts.addHost}
          </Button>
        </Space>
      </Flex>

      {hosts.length === 0 ? (
        <Card style={{ textAlign: 'center', padding: '32px 16px' }}>
          <Empty description={t.hosts.empty} />
        </Card>
      ) : (
        <Row gutter={[16, 16]}>
          {hosts.map((h) => (
            <Col key={h.id} xs={24} md={12}>
              <HostCard
                host={h}
                metric={metricsByHostId.get(h.id)}
                liveOnline={liveOnlineByHostId.get(h.id)}
                mode="default"
                onCreateContainer={(item) => openCreateModal(item.id)}
                onEdit={openEdit}
                onOpenMirrors={setActiveMirrorHostId}
                onDelete={async (item) => {
                  try {
                    await api.deleteHost(item.id)
                    message.success(t.hosts.deleted)
                    qc.invalidateQueries({ queryKey: ['hosts'] })
                    qc.invalidateQueries({ queryKey: ['authStatus'] })
                    qc.invalidateQueries({ queryKey: ['host-metrics'] })
                    qc.invalidateQueries({ queryKey: ['host-metrics-cached'] })
                    qc.invalidateQueries({ queryKey: ['overview'] })
                    qc.invalidateQueries({ queryKey: ['containers'] })
                    qc.invalidateQueries({ queryKey: ['containers-fast'] })
                    qc.invalidateQueries({ queryKey: ['containers-cached'] })
                  } catch (e) {
                    showApiError(e)
                  }
                }}
              />
            </Col>
          ))}
        </Row>
      )}

      <Modal
        open={modalOpen}
        title={
          editing ? (
            <Flex align="center" justify="space-between" wrap gap={8} style={{ paddingRight: 28 }}>
              <span>{t.hosts.editHostTitle.replace('{name}', editing.name)}</span>
              {effectiveTransport !== 'local' && (
                <span
                  style={{
                    fontSize: token.fontSizeSM,
                    fontWeight: 500,
                    padding: '2px 10px',
                    borderRadius: 999,
                    color: canKeepCurrentCred ? token.colorSuccess : token.colorWarning,
                    background: canKeepCurrentCred ? token.colorSuccessBg : token.colorWarningBg,
                  }}
                >
                  {canKeepCurrentCred ? t.hosts.credSavedPill : t.hosts.credSwitchedPill}
                </span>
              )}
            </Flex>
          ) : (
            t.hosts.addHost
          )
        }
        width={620}
        onCancel={closeModal}
        footer={
          <Flex justify="flex-end" gap={8}>
            <Button onClick={closeModal}>{t.ignoreModal.cancel}</Button>
            <Button
              icon={<SyncOutlined spin={testing} />}
              loading={testing}
              onClick={() => runTest()}
            >
              {testing ? t.hosts.testing : t.hosts.testBtn}
            </Button>
            <Button type="primary" loading={saving} onClick={() => handleSave()}>
              {t.hosts.saveBtn}
            </Button>
          </Flex>
        }
      >
        <Space orientation="vertical" size="middle" style={{ width: '100%' }}>
          {/* 1. 平台选择横向卡片（表驱动） */}
          {visiblePlatforms.length > 1 && (
            <div>
              <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                {t.hosts.platformLabel}
              </Typography.Text>
              <Row gutter={[12, 12]}>
                {visiblePlatforms.map((p) => {
                  const meta = platformMeta(p.id)
                  const active = platformId === p.id
                  return (
                    <Col key={p.id} xs={24} sm={visiblePlatforms.length === 3 ? 8 : 12}>
                      <Card
                        size="small"
                        hoverable
                        onClick={() => selectPlatform(p.id)}
                        style={{
                          height: '100%',
                          borderColor: active ? token.colorPrimary : token.colorBorderSecondary,
                          background: active ? token.colorPrimaryBg : token.colorBgContainer,
                        }}
                      >
                        <Flex align="flex-start" gap={10}>
                          {meta.icon}
                          <div style={{ minWidth: 0 }}>
                            <Typography.Text strong style={{ display: 'block' }}>
                              {meta.title}
                            </Typography.Text>
                            <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                              {meta.desc}
                            </Typography.Text>
                          </div>
                        </Flex>
                      </Card>
                    </Col>
                  )
                })}
              </Row>
            </div>
          )}

          <Form form={form} layout="vertical" style={{ marginTop: 4 }}>
            <Form.Item name="kind" hidden>
              <Input />
            </Form.Item>
            <Form.Item name="transport" hidden>
              <Input />
            </Form.Item>

            {(platformId === 'fnos' || platformId === 'openwrt') && (
              <Alert
                type="info"
                showIcon
                style={{ marginBottom: 16 }}
                title={
                  <Typography.Text style={{ fontSize: token.fontSizeSM }}>
                    {platformId === 'fnos' ? t.hosts.fnosSshGuide : t.hosts.openwrtSshGuide}
                  </Typography.Text>
                }
              />
            )}

            {/* 2. 连接方式切换（当平台支持多种连接方式时显示 Segmented + 对称优缺点提示卡片） */}
            {currentSpec.transports.length > 1 && (
              <Form.Item label={t.hosts.connMethodLabel} style={{ marginBottom: 16 }}>
                <div>
                  <Segmented
                    block
                    value={transportVal || currentSpec.defaultTransport}
                    onChange={(v) => {
                      setTestResult(null)
                      form.setFieldsValue({ transport: v as HostInput['transport'] })
                    }}
                    options={currentSpec.transports.map((tr) => ({
                      label: tr === 'dsm_api' ? t.hosts.connDsmApi : t.hosts.connSsh,
                      value: tr,
                    }))}
                  />
                  <Card
                    size="small"
                    style={{
                      marginTop: 10,
                      background: token.colorFillAlter,
                    }}
                  >
                    <Space orientation="vertical" size={4} style={{ width: '100%' }}>
                      <div>
                        <Typography.Text
                          strong
                          style={{ color: token.colorSuccess, fontSize: token.fontSizeSM }}
                        >
                          {t.hosts.connProsLabel}
                        </Typography.Text>
                        <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                          {(transportVal || currentSpec.defaultTransport) === 'dsm_api'
                            ? t.hosts.connDsmPros
                            : t.hosts.connSshPros}
                        </Typography.Text>
                      </div>
                      <div>
                        <Typography.Text
                          strong
                          style={{ color: token.colorWarning, fontSize: token.fontSizeSM }}
                        >
                          {t.hosts.connLimitLabel}
                        </Typography.Text>
                        <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                          {(transportVal || currentSpec.defaultTransport) === 'dsm_api'
                            ? t.hosts.connDsmLimit
                            : t.hosts.connSshLimit}
                        </Typography.Text>
                      </div>
                    </Space>
                  </Card>
                </div>
              </Form.Item>
            )}

            {/* 3. 表单输入区（不放任何 2FA 字段，检测到 needOtp 时即时弹窗） */}
            <Form.Item name="name" label={t.hosts.nameLabel} rules={[{ required: true }]}>
              <Input placeholder={t.hosts.namePlaceholder} />
            </Form.Item>

            {transportVal === 'local' && (
              <Alert type="info" showIcon title={t.hosts.connLocal} />
            )}

            {transportVal === 'dsm_api' && (
              <>
                <Form.Item name="dsmUrl" label={t.hosts.dsmUrlLabel} rules={[{ required: true }]}>
                  <Input
                    placeholder="http://192.168.1.10:5000"
                    style={{ fontFamily: token.fontFamilyCode }}
                  />
                </Form.Item>
                <Row gutter={12}>
                  <Col xs={24} sm={12}>
                    <Form.Item name="dsmUser" label={t.hosts.dsmUserLabel} rules={[{ required: true }]}>
                      <Input placeholder="admin" />
                    </Form.Item>
                  </Col>
                  <Col xs={24} sm={12}>
                    <Form.Item
                      name="dsmSecret"
                      label={
                        canKeepDsmSecret ? (
                          <span>
                            {t.hosts.dsmSecretLabel}
                            <Typography.Text
                              type="secondary"
                              style={{ fontWeight: 400, marginLeft: 4 }}
                            >
                              {t.hosts.optionalKeepSuffix}
                            </Typography.Text>
                          </span>
                        ) : (
                          t.hosts.dsmSecretLabel
                        )
                      }
                      extra={canKeepDsmSecret ? t.hosts.keepPasswordHint : undefined}
                      rules={[
                        { required: !canKeepDsmSecret, message: t.hosts.passwordRequiredMsg },
                      ]}
                    >
                      <Input.Password
                        placeholder={
                          canKeepDsmSecret
                            ? t.hosts.keepPasswordPlaceholder
                            : t.hosts.enterPasswordPlaceholder
                        }
                      />
                    </Form.Item>
                  </Col>
                </Row>
              </>
            )}

            {transportVal === 'ssh' && (
              <>
                <Row gutter={12}>
                  <Col span={17}>
                    <Form.Item name="address" label={t.hosts.addressLabel} rules={[{ required: true }]}>
                      <Input
                        placeholder="192.168.1.10"
                        style={{ fontFamily: token.fontFamilyCode }}
                      />
                    </Form.Item>
                  </Col>
                  <Col span={7}>
                    <Form.Item name="port" label={t.hosts.portLabel}>
                      <InputNumber min={1} max={65535} style={{ width: '100%' }} />
                    </Form.Item>
                  </Col>
                </Row>
                <Row gutter={12}>
                  <Col xs={24} sm={12}>
                    <Form.Item name="sshUser" label={t.hosts.userLabel} rules={[{ required: true }]}>
                      <Input placeholder="root / admin" />
                    </Form.Item>
                  </Col>
                  <Col xs={24} sm={12}>
                    <Form.Item name="sshAuth" label={t.hosts.authTypeLabel}>
                      <Radio.Group
                        onChange={() => {
                          // NOTE: 切换认证方式仅清理校验报错，不清空用户已粘贴的密钥或密码，防手滑丢失输入。
                          form.setFields([{ name: 'sshSecret', errors: [] }])
                        }}
                      >
                        <Radio value="password">{t.hosts.authPassword}</Radio>
                        <Radio value="key">{t.hosts.authKey}</Radio>
                      </Radio.Group>
                    </Form.Item>
                  </Col>
                </Row>
                {authVal === 'key' ? (
                  <>
                    <Space style={{ marginBottom: 8 }}>
                      <Button size="small" icon={<KeyOutlined />} onClick={handleGenerateKey}>
                        {t.hosts.generateKey}
                      </Button>
                    </Space>
                    {generatedPubKey && (
                      <Alert
                        type="info"
                        style={{ marginBottom: 12 }}
                        title={t.hosts.generatedPubTip}
                        description={
                          <Space orientation="vertical" style={{ width: '100%' }}>
                            <Typography.Text
                              code
                              style={{ fontSize: token.fontSizeSM, wordBreak: 'break-all' }}
                            >
                              {generatedPubKey}
                            </Typography.Text>
                            <Button
                              size="small"
                              icon={<CopyOutlined />}
                              onClick={() => {
                                void copyTextSafe(generatedPubKey).then((ok) => {
                                  if (ok) message.success(t.detail.copied)
                                })
                              }}
                            >
                              {t.detail.copyCmd}
                            </Button>
                          </Space>
                        }
                      />
                    )}
                    <Form.Item
                      name="sshSecret"
                      label={
                        canKeepSshKey ? (
                          <span>
                            {t.hosts.privateKeyLabel}
                            <Typography.Text
                              type="secondary"
                              style={{ fontWeight: 400, marginLeft: 4 }}
                            >
                              {t.hosts.optionalKeepSuffix}
                            </Typography.Text>
                          </span>
                        ) : (
                          t.hosts.privateKeyLabel
                        )
                      }
                      extra={canKeepSshKey ? t.hosts.keepPrivateKeyHint : undefined}
                      rules={[
                        { required: !canKeepSshKey, message: t.hosts.privateKeyRequiredMsg },
                      ]}
                    >
                      <Input.TextArea
                        rows={3}
                        placeholder={
                          canKeepSshKey
                            ? t.hosts.keepPrivateKeyPlaceholder
                            : '-----BEGIN OPENSSH PRIVATE KEY-----'
                        }
                        style={{ fontFamily: token.fontFamilyCode }}
                      />
                    </Form.Item>
                    <Form.Item
                      name="sshPassphrase"
                      label={t.hosts.passphraseLabel}
                      style={{ marginBottom: 4 }}
                    >
                      <Input.Password
                        placeholder={canKeepSshKey ? t.hosts.keepPassphrasePlaceholder : undefined}
                      />
                    </Form.Item>
                  </>
                ) : (
                  <Form.Item
                    name="sshSecret"
                    label={
                      canKeepSshPassword ? (
                        <span>
                          {t.hosts.passwordLabel}
                          <Typography.Text
                            type="secondary"
                            style={{ fontWeight: 400, marginLeft: 4 }}
                          >
                            {t.hosts.optionalKeepSuffix}
                          </Typography.Text>
                        </span>
                      ) : (
                        t.hosts.passwordLabel
                      )
                    }
                    extra={canKeepSshPassword ? t.hosts.keepPasswordHint : undefined}
                    rules={[
                      { required: !canKeepSshPassword, message: t.hosts.passwordRequiredMsg },
                    ]}
                    style={{ marginBottom: 4 }}
                  >
                    <Input.Password
                      placeholder={
                        canKeepSshPassword
                          ? t.hosts.keepPasswordPlaceholder
                          : t.hosts.enterPasswordPlaceholder
                      }
                    />
                  </Form.Item>
                )}
              </>
            )}
          </Form>

          {/* 4. 内联测试诊断结果 */}
          {testResult && (
            <Card
              size="small"
              style={{
                background: token.colorFillAlter,
              }}
            >
              <Space orientation="vertical" size="small" style={{ width: '100%' }}>
                <Alert
                  type={testResult.ok ? 'success' : 'error'}
                  showIcon
                  title={testResult.ok ? t.hosts.testPassed : t.hosts.testFailed}
                />
                <Timeline
                  style={{ marginTop: 8, marginBottom: 0 }}
                  items={testResult.steps.map((s) => ({
                    color: s.status === 'ok' ? 'green' : s.status === 'skipped' ? 'gray' : 'red',
                    dot:
                      s.status === 'ok' ? (
                        <CheckCircleOutlined />
                      ) : s.status === 'skipped' ? (
                        <MinusCircleOutlined />
                      ) : (
                        <CloseCircleOutlined />
                      ),
                    children: (
                      <div>
                        <Typography.Text strong>{s.step}</Typography.Text>
                        <div>
                          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                            {s.message}
                          </Typography.Text>
                        </div>
                      </div>
                    ),
                  }))}
                />
                {transportVal === 'ssh' && testResult.hostKeyChanged && (
                  <Alert
                    type="warning"
                    showIcon
                    icon={<WarningOutlined />}
                    title={t.hosts.fingerprintChanged}
                    description={
                      testResult.previousHostKey
                        ? `${t.hosts.fingerprintPrevious}: ${testResult.previousHostKey}`
                        : undefined
                    }
                  />
                )}
              </Space>
            </Card>
          )}
        </Space>
      </Modal>

      {/* 2FA 即时弹窗（仅当测试或保存返回 needOtp 时弹出） */}
      <Modal
        open={otpModalOpen}
        title={t.hosts.otpModalTitle}
        width={380}
        onCancel={() => setOtpModalOpen(false)}
        footer={
          <Flex justify="flex-end" gap={8}>
            <Button onClick={() => setOtpModalOpen(false)}>{t.ignoreModal.cancel}</Button>
            <Button
              type="primary"
              loading={testing || saving}
              onClick={onConfirmOtpModal}
            >
              {otpTrigger === 'test' ? t.hosts.otpVerifyTestBtn : t.hosts.otpVerifySaveBtn}
            </Button>
          </Flex>
        }
      >
        <Space orientation="vertical" size={12} style={{ width: '100%' }}>
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {t.hosts.otpModalDesc}
          </Typography.Text>
          <Input
            autoFocus
            size="large"
            maxLength={6}
            placeholder="000000"
            value={otpCode}
            onChange={(e) => setOtpCode(e.target.value)}
            onPressEnter={onConfirmOtpModal}
            style={{
              textAlign: 'center',
              letterSpacing: '0.4em',
              fontFamily: token.fontFamilyCode,
            }}
          />
        </Space>
      </Modal>
    </Space>
  )
}
