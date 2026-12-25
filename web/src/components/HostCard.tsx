import {
  Alert,
  Button,
  Card,
  Col,
  Flex,
  Popconfirm,
  Row,
  Space,
  Tag,
  Tooltip,
  Typography,
  theme,
} from 'antd'
import {
  CheckOutlined,
  CodeOutlined,
  DesktopOutlined,
  DisconnectOutlined,
  EditOutlined,
  HddOutlined,
  PlusOutlined,
  WarningOutlined,
  WifiOutlined,
} from '@ant-design/icons'
import type { DiskStat, HostInfo, HostItem, HostRuntimeStat } from '../api/client'
import StatusNoticeBar from './StatusNoticeBar'
import { useI18n } from '../i18n'

export interface HostCardProps {
  host: HostItem
  metric?: HostRuntimeStat
  liveOnline?: boolean
  mode?: 'default' | 'small'
  selected?: boolean
  onSelect?: (host: HostItem) => void
  onCreateContainer?: (host: HostItem) => void
  onEdit?: (host: HostItem) => void
  onDelete?: (host: HostItem) => Promise<void> | void
  onOpenMirrors?: (hostId: string) => void
}

export function extractCleanDockerVer(info?: HostInfo): string {
  const raw = (info?.dockerVersion || '').trim()
  if (!raw || raw.includes('DSM WebAPI')) return ''
  return raw.replace(/^docker(\s+version)?\s+/i, '').replace(/^[vV]/, '').trim()
}

export function isDockerOutdatedForZstd(ver: string): boolean {
  if (!ver) return false
  const core = ver.split(/[-+\s]/)[0] || ''
  const parts = core.split('.')
  if (parts.length < 2) return false
  const maj = Number.parseInt(parts[0], 10)
  const min = Number.parseInt(parts[1], 10)
  const patch = parts.length >= 3 ? Number.parseInt(parts[2], 10) || 0 : 0
  if (Number.isNaN(maj) || Number.isNaN(min)) return false
  if (maj < 20) return true
  if (maj > 20) return false
  if (min < 10) return true
  if (min > 10) return false
  return patch < 10
}

function formatCap(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 GB'
  const tb = bytes / 1024 ** 4
  if (tb >= 1) return `${tb.toFixed(2)} TB`
  const gb = bytes / 1024 ** 3
  if (gb >= 100) return `${gb.toFixed(0)} GB`
  if (gb >= 1) return `${gb.toFixed(1)} GB`
  const mb = bytes / (1024 * 1024)
  return `${Math.max(1, Math.round(mb))} MB`
}

function formatMemCompact(usedBytes: number, totalBytes: number): string {
  if (!totalBytes || totalBytes <= 0) return '—'
  const gbTotal = totalBytes / 1024 ** 3
  if (gbTotal >= 1) {
    const usedStr = (usedBytes / 1024 ** 3).toFixed(1)
    const totalStr = gbTotal >= 10 ? gbTotal.toFixed(0) : gbTotal.toFixed(1).replace(/\.0$/, '')
    return `${usedStr} / ${totalStr} GB`
  }
  const mbUsed = Math.round(usedBytes / (1024 * 1024))
  const mbTotal = Math.round(totalBytes / (1024 * 1024))
  return `${mbUsed} / ${mbTotal} MB`
}

export default function HostCard({
  host: h,
  metric,
  liveOnline,
  mode = 'default',
  selected = false,
  onSelect,
  onCreateContainer,
  onEdit,
  onDelete,
  onOpenMirrors,
}: HostCardProps) {
  const { locale, t } = useI18n()
  const { token } = theme.useToken()

  const getMetricColor = (pct: number) => {
    if (pct >= 90) return token.colorError
    if (pct >= 75) return token.colorWarning
    return token.colorPrimary
  }

  const getMetricValueColor = (pct: number) => {
    if (pct >= 90) return token.colorError
    if (pct >= 75) return token.colorWarning
    return token.colorText
  }

  const formatCpuArch = (info?: HostInfo) => {
    const arch = (info?.arch || '').toLowerCase().trim()
    const variant = (info?.variant || '').toLowerCase().trim()
    if (!arch) return t.hosts.archUnknown
    if (arch === 'amd64' || arch === 'x86_64') return 'x86_64 (amd64)'
    if (arch === 'arm64' || arch === 'aarch64') return 'ARM64 (arm64)'
    if (arch === 'arm') {
      return variant ? `${t.hosts.archArm32} (arm/${variant})` : `${t.hosts.archArm32} (arm)`
    }
    if (arch === '386' || arch === 'i386' || arch === 'x86') {
      return `${t.hosts.archX8632} (386)`
    }
    return variant ? `${arch}/${variant}` : arch
  }

  const formatShortArch = (info?: HostInfo) => {
    const arch = (info?.arch || '').toLowerCase().trim()
    if (!arch) return t.hosts.archUnknown
    if (arch === 'amd64' || arch === 'x86_64') return 'amd64'
    if (arch === 'arm64' || arch === 'aarch64') return 'arm64'
    return arch
  }

  const formatSystemEnv = (info?: HostInfo) => {
    if (!info) return '—'
    return (info.platformVersion || info.os || '').trim() || '—'
  }

  const formatDiskTitle = (d: DiskStat): string => {
    const m = d.mount.match(/^\/(?:volume|vol)(\d+)$/i)
    if (m) {
      const volTitle = t.hosts.metricVolumeLabel.replace('{n}', m[1])
      return d.label ? `${volTitle} (${d.mount} · ${d.label})` : `${volTitle} (${d.mount})`
    }
    return d.label ? `${d.label} (${d.mount})` : d.mount
  }

  const getHostCardMeta = (item: HostItem) => {
    const transportTitle =
      item.transport === 'local'
        ? t.hosts.localSocket
        : item.transport === 'dsm_api'
          ? t.hosts.dsmWebApi
          : t.hosts.sshRemote

    if (item.kind === 'synology') {
      return {
        icon: <HddOutlined style={{ fontSize: mode === 'small' ? 16 : 18, color: token.colorPrimary }} />,
        iconBg: token.colorPrimaryBg,
        platformBadge: 'Synology',
        subtitle: `${t.hosts.platformSynology} · ${transportTitle}`,
      }
    }
    if (item.kind === 'fnos') {
      return {
        icon: <HddOutlined style={{ fontSize: mode === 'small' ? 16 : 18, color: '#13c2c2' }} />,
        iconBg: 'rgba(19, 194, 194, 0.12)',
        platformBadge: t.hosts.tagFnos,
        subtitle: `${t.hosts.platformFnos} · ${transportTitle}`,
      }
    }
    if (item.kind === 'openwrt') {
      const openwrtName = item.info?.platformVersion?.toLowerCase().includes('istoreos')
        ? t.hosts.tagIstoreos
        : t.hosts.tagOpenwrt
      return {
        icon: <WifiOutlined style={{ fontSize: mode === 'small' ? 16 : 18, color: '#fa8c16' }} />,
        iconBg: 'rgba(250, 140, 22, 0.12)',
        platformBadge: openwrtName,
        subtitle: `${openwrtName} · ${transportTitle}`,
      }
    }
    if (item.transport === 'local') {
      return {
        icon: <DesktopOutlined style={{ fontSize: mode === 'small' ? 16 : 18, color: token.colorPrimary }} />,
        iconBg: token.colorPrimaryBg,
        platformBadge: 'Local',
        subtitle: `${t.hosts.localDefaultName} · ${transportTitle}`,
      }
    }
    return {
      icon: <CodeOutlined style={{ fontSize: mode === 'small' ? 16 : 18, color: '#6366f1' }} />,
      iconBg: 'rgba(99, 102, 241, 0.12)',
      platformBadge: 'Linux',
      subtitle: `${t.hosts.platformLinux} · ${transportTitle}`,
    }
  }

  const cardMeta = getHostCardMeta(h)
  const effectiveStatus =
    liveOnline !== undefined
      ? liveOnline
        ? 'online'
        : 'offline'
      : metric !== undefined
        ? metric.online
          ? 'online'
          : 'offline'
        : h.status
  const isOffline = effectiveStatus === 'offline'
  const statusStyle =
    effectiveStatus === 'online'
      ? {
          fg: token.colorSuccess,
          bg: token.colorSuccessBg,
          dot: token.colorSuccess,
          label: t.hosts.online,
        }
      : isOffline
        ? {
            fg: token.colorError,
            bg: token.colorErrorBg,
            dot: token.colorError,
            label: t.hosts.offline,
          }
        : {
            fg: token.colorTextSecondary,
            bg: token.colorFillSecondary,
            dot: token.colorTextQuaternary,
            label: t.hosts.unknown,
          }

  const effInfo = metric?.info ?? h.info
  const sysEnvText = formatSystemEnv(effInfo)
  const dockerVer = extractCleanDockerVer(effInfo)
  const dockerOutdated = isDockerOutdatedForZstd(dockerVer)
  const hasLiveMetrics = Boolean(
    effectiveStatus === 'online' && metric && metric.online && metric.memTotalBytes > 0,
  )
  const cpuPct = hasLiveMetrics ? Math.max(0, Math.min(100, metric!.cpuPercent ?? 0)) : 0
  const memPct =
    hasLiveMetrics && metric!.memTotalBytes > 0
      ? Math.max(0, Math.min(100, Math.round((metric!.memUsedBytes / metric!.memTotalBytes) * 100)))
      : 0
  const disks = hasLiveMetrics ? (metric!.disks ?? []) : []
  const totalDiskBytes = disks.reduce((s, d) => s + d.totalBytes, 0)
  const totalFreeBytes = disks.reduce((s, d) => s + d.freeBytes, 0)
  const totalUsedBytes = disks.reduce((s, d) => s + d.usedBytes, 0)
  const diskPct =
    totalDiskBytes > 0 ? Math.max(0, Math.min(100, Math.round((totalUsedBytes / totalDiskBytes) * 100))) : 0

  if (mode === 'small') {
    const clickable = !isOffline && Boolean(onSelect)
    return (
      <div
        role="radio"
        aria-checked={selected}
        aria-disabled={isOffline}
        tabIndex={clickable ? 0 : -1}
        onClick={() => {
          if (clickable && onSelect) onSelect(h)
        }}
        onKeyDown={(e) => {
          if (clickable && onSelect && (e.key === 'Enter' || e.key === ' ')) {
            e.preventDefault()
            onSelect(h)
          }
        }}
        style={{
          boxSizing: 'border-box',
          position: 'relative',
          padding: '12px 14px',
          borderRadius: token.borderRadiusLG,
          border: isOffline
            ? `1.5px dashed ${token.colorBorder}`
            : selected
              ? `2px solid ${token.colorPrimary}`
              : `1.5px solid ${token.colorBorder}`,
          boxShadow: selected ? `0 0 0 3px ${token.colorPrimaryBg}` : undefined,
          background: isOffline ? token.colorFillAlter : token.colorBgContainer,
          opacity: isOffline ? 0.56 : 1,
          cursor: clickable ? 'pointer' : 'not-allowed',
          transition: 'border-color 0.16s ease, box-shadow 0.16s ease',
        }}
      >
        <Flex align="center" justify="space-between" gap={12}>
          <Flex align="center" gap={10} style={{ minWidth: 0, flex: 1 }}>
            <span
              style={{
                width: 18,
                height: 18,
                borderRadius: '50%',
                border: `1.5px solid ${
                  isOffline
                    ? token.colorBorder
                    : selected
                      ? token.colorPrimary
                      : token.colorTextQuaternary
                }`,
                background: selected && !isOffline ? token.colorPrimary : 'transparent',
                color: '#fff',
                display: 'inline-flex',
                alignItems: 'center',
                justifyContent: 'center',
                fontSize: 10,
                flexShrink: 0,
              }}
            >
              {selected && !isOffline && <CheckOutlined />}
            </span>

            <div
              style={{
                width: 32,
                height: 32,
                borderRadius: token.borderRadius,
                background: cardMeta.iconBg,
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                flexShrink: 0,
              }}
            >
              {cardMeta.icon}
            </div>

            <div style={{ minWidth: 0, flex: 1 }}>
              <Flex align="center" gap={6} wrap={false}>
                <Typography.Text
                  strong
                  ellipsis={{ tooltip: h.name }}
                  style={{ fontSize: 14, lineHeight: 1.3 }}
                >
                  {h.name}
                </Typography.Text>
                <Tag
                  variant="filled"
                  style={{ margin: 0, fontSize: 11, lineHeight: '18px', paddingInline: 6, flexShrink: 0 }}
                >
                  {cardMeta.platformBadge}
                </Tag>
                {isOffline && (
                  <Tag color="error" variant="filled" style={{ margin: 0, fontSize: 11, lineHeight: '18px', paddingInline: 6 }}>
                    {t.hosts.offline}
                  </Tag>
                )}
              </Flex>

              <Typography.Text
                type="secondary"
                ellipsis
                style={{ display: 'block', fontSize: 12, marginTop: 3 }}
              >
                <span>{sysEnvText}</span>
                <span> · {formatShortArch(effInfo)}</span>
                {dockerVer && (
                  <>
                    <span> · Docker </span>
                    <span
                      style={{
                        fontFamily: token.fontFamilyCode,
                        color: dockerOutdated ? token.colorWarning : undefined,
                        fontWeight: dockerOutdated ? 600 : 400,
                      }}
                    >
                      {dockerVer}
                    </span>
                  </>
                )}
              </Typography.Text>
            </div>
          </Flex>

          {/* 右侧固定 142px 三行对齐单条资源进度（CPU / 内存 / 磁盘总余量） */}
          <div style={{ width: 142, flexShrink: 0, display: 'flex', flexDirection: 'column', gap: 5 }}>
            <div>
              <Flex justify="space-between" align="center" style={{ fontSize: 11, lineHeight: 1.2, marginBottom: 2 }}>
                <span style={{ color: token.colorTextSecondary }}>{t.hosts.metricCpu}</span>
                <span style={{ fontFamily: token.fontFamilyCode, color: hasLiveMetrics ? getMetricValueColor(cpuPct) : token.colorTextQuaternary }}>
                  {hasLiveMetrics ? `${Math.round(cpuPct)}%` : '—'}
                </span>
              </Flex>
              <div style={{ height: 4, borderRadius: 2, background: token.colorFillSecondary, overflow: 'hidden' }}>
                {hasLiveMetrics && (
                  <div style={{ width: `${cpuPct}%`, height: '100%', background: getMetricColor(cpuPct) }} />
                )}
              </div>
            </div>

            <div>
              <Flex justify="space-between" align="center" style={{ fontSize: 11, lineHeight: 1.2, marginBottom: 2 }}>
                <span style={{ color: token.colorTextSecondary }}>{t.hosts.metricMem}</span>
                <span style={{ fontFamily: token.fontFamilyCode, color: hasLiveMetrics ? getMetricValueColor(memPct) : token.colorTextQuaternary }}>
                  {hasLiveMetrics ? `${memPct}%` : '—'}
                </span>
              </Flex>
              <div style={{ height: 4, borderRadius: 2, background: token.colorFillSecondary, overflow: 'hidden' }}>
                {hasLiveMetrics && (
                  <div style={{ width: `${memPct}%`, height: '100%', background: getMetricColor(memPct) }} />
                )}
              </div>
            </div>

            <div>
              <Flex justify="space-between" align="center" style={{ fontSize: 11, lineHeight: 1.2, marginBottom: 2 }}>
                <span style={{ color: token.colorTextSecondary }}>{t.createContainer.diskAggregatedLabel}</span>
                <span style={{ fontFamily: token.fontFamilyCode, color: hasLiveMetrics && totalDiskBytes > 0 ? getMetricValueColor(diskPct) : token.colorTextQuaternary }}>
                  {hasLiveMetrics && totalDiskBytes > 0
                    ? t.createContainer.diskFreeFmt.replace('{free}', formatCap(totalFreeBytes))
                    : '—'}
                </span>
              </Flex>
              <div style={{ height: 4, borderRadius: 2, background: token.colorFillSecondary, overflow: 'hidden' }}>
                {hasLiveMetrics && totalDiskBytes > 0 && (
                  <div style={{ width: `${diskPct}%`, height: '100%', background: getMetricColor(diskPct) }} />
                )}
              </div>
            </div>
          </div>
        </Flex>
      </div>
    )
  }

  const cleanDsmAddr = (h.dsmUrl || '').replace(/^https?:\/\//i, '').replace(/\/+$/, '')

  const actions = [
    ...(onCreateContainer
      ? [
          <Button
            key="create"
            type="text"
            size="small"
            disabled={isOffline}
            icon={<PlusOutlined />}
            onClick={() => onCreateContainer(h)}
          >
            {t.hosts.createContainer}
          </Button>,
        ]
      : []),
    ...(onEdit
      ? [
          <Button
            key="edit"
            type="text"
            size="small"
            icon={<EditOutlined />}
            onClick={() => onEdit(h)}
          >
            {t.hosts.editHost}
          </Button>,
        ]
      : []),
    ...(onDelete
      ? [
          <Popconfirm
            key="del"
            title={t.hosts.deleteConfirm}
            description={t.hosts.deleteConfirmDesc}
            okText={t.hosts.unbindOkBtn}
            cancelText={t.ignoreModal.cancel}
            okButtonProps={{ danger: true }}
            onConfirm={() => onDelete(h)}
          >
            <Button type="text" danger size="small" icon={<DisconnectOutlined />}>
              {t.hosts.unbindHost}
            </Button>
          </Popconfirm>,
        ]
      : []),
  ]

  return (
    <Card styles={{ body: { padding: 18 } }} actions={actions}>
      <Space orientation="vertical" size={14} style={{ width: '100%' }}>
        <Flex justify="space-between" align="flex-start" gap={12}>
          <Flex align="center" gap={12} style={{ minWidth: 0, flex: 1 }}>
            <div
              style={{
                width: 38,
                height: 38,
                borderRadius: token.borderRadiusLG,
                background: cardMeta.iconBg,
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                flexShrink: 0,
              }}
            >
              {cardMeta.icon}
            </div>
            <div style={{ minWidth: 0, flex: 1 }}>
              <Typography.Text
                strong
                ellipsis={{ tooltip: h.name }}
                style={{ display: 'block', fontSize: 15, lineHeight: 1.35 }}
              >
                {h.name}
              </Typography.Text>
              <Typography.Text
                type="secondary"
                ellipsis={{ tooltip: cardMeta.subtitle }}
                style={{ display: 'block', fontSize: token.fontSizeSM, marginTop: 2 }}
              >
                {cardMeta.subtitle}
              </Typography.Text>
            </div>
          </Flex>

          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 6,
              padding: '2px 10px',
              borderRadius: 999,
              fontSize: token.fontSizeSM,
              fontWeight: 500,
              color: statusStyle.fg,
              background: statusStyle.bg,
              flexShrink: 0,
            }}
          >
            <span
              style={{
                width: 6,
                height: 6,
                borderRadius: '50%',
                background: statusStyle.dot,
              }}
            />
            {statusStyle.label}
          </span>
        </Flex>

        <div
          style={{
            background: token.colorFillAlter,
            borderRadius: token.borderRadiusLG,
            padding: '10px 14px',
            display: 'flex',
            flexDirection: 'column',
            gap: 6,
            fontSize: token.fontSizeSM,
          }}
        >
          <Flex justify="space-between" align="center" gap={12}>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
            >
              {t.hosts.cardConnAddr}
            </Typography.Text>
            <Typography.Text
              ellipsis={{
                tooltip:
                  h.transport === 'dsm_api'
                    ? `${h.dsmUrl || ''} (${h.dsmUser || ''})`
                    : h.transport === 'ssh'
                      ? `${h.address}:${h.port || 22} (${h.sshUser || ''})`
                      : '/var/run/docker.sock',
              }}
              style={{ fontSize: token.fontSizeSM, fontFamily: token.fontFamilyCode }}
            >
              {h.transport === 'dsm_api' ? (
                <>
                  {cleanDsmAddr}
                  {h.dsmUser && (
                    <span
                      style={{
                        color: token.colorTextSecondary,
                        fontFamily: token.fontFamily,
                        marginLeft: 4,
                      }}
                    >
                      ({h.dsmUser})
                    </span>
                  )}
                </>
              ) : h.transport === 'ssh' ? (
                <>
                  {h.address}:{h.port || 22}
                  {h.sshUser && (
                    <span
                      style={{
                        color: token.colorTextSecondary,
                        fontFamily: token.fontFamily,
                        marginLeft: 4,
                      }}
                    >
                      ({h.sshUser})
                    </span>
                  )}
                </>
              ) : (
                '/var/run/docker.sock'
              )}
            </Typography.Text>
          </Flex>

          <Flex justify="space-between" align="center" gap={12}>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
            >
              {t.hosts.cardCpuArch}
            </Typography.Text>
            <Typography.Text
              strong
              style={{ fontSize: token.fontSizeSM, fontFamily: token.fontFamilyCode }}
            >
              {formatCpuArch(effInfo)}
            </Typography.Text>
          </Flex>

          <Flex justify="space-between" align="center" gap={12}>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
            >
              {t.hosts.cardSysEnv}
            </Typography.Text>
            <Typography.Text
              ellipsis={{ tooltip: sysEnvText !== '—' ? sysEnvText : undefined }}
              style={{ fontSize: token.fontSizeSM }}
            >
              {sysEnvText}
            </Typography.Text>
          </Flex>

          <div
            style={{
              borderTop: `1px solid ${token.colorBorderSecondary}`,
              marginBlock: 2,
            }}
          />

          <Flex justify="space-between" align="center" gap={12}>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
            >
              {t.hosts.cardDockerVer}
            </Typography.Text>
            {!dockerVer ? (
              <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                —
              </Typography.Text>
            ) : dockerOutdated ? (
              <Space size={6} align="center">
                <Tooltip title={t.hosts.dockerOutdatedTip}>
                  <Tag
                    color="warning"
                    icon={<WarningOutlined />}
                    style={{
                      margin: 0,
                      fontSize: 11,
                      lineHeight: '18px',
                      paddingInline: 6,
                    }}
                  >
                    {t.hosts.dockerOutdatedBadge}
                  </Tag>
                </Tooltip>
                <Tooltip title={t.hosts.dockerOutdatedTip}>
                  <Typography.Text
                    strong
                    style={{
                      fontSize: token.fontSizeSM,
                      fontFamily: token.fontFamilyCode,
                      color: token.colorWarning,
                    }}
                  >
                    {dockerVer}
                  </Typography.Text>
                </Tooltip>
              </Space>
            ) : (
              <Typography.Text
                strong
                style={{ fontSize: token.fontSizeSM, fontFamily: token.fontFamilyCode }}
              >
                {dockerVer}
              </Typography.Text>
            )}
          </Flex>

          <Flex justify="space-between" align="center" gap={12}>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
            >
              {t.hosts.cardDockerMirrors}
            </Typography.Text>
            <Typography.Link
              onClick={() => onOpenMirrors?.(h.id)}
              style={{ fontSize: token.fontSizeSM, fontWeight: 500 }}
            >
              {(h.mirrorCount ?? 0) > 0
                ? t.hosts.mirrorConfiguredCount.replace('{n}', String(h.mirrorCount))
                : t.hosts.mirrorUnconfigured}
            </Typography.Link>
          </Flex>
        </div>

        <div
          style={{
            border: `1px solid ${token.colorBorderSecondary}`,
            background: token.colorFillQuaternary,
            borderRadius: token.borderRadiusLG,
            padding: '10px 14px',
            display: 'flex',
            flexDirection: 'column',
            gap: 10,
            opacity: hasLiveMetrics ? 1 : 0.6,
          }}
        >
          <Row gutter={14}>
            <Col span={12}>
              <Tooltip
                title={
                  hasLiveMetrics
                    ? t.hosts.metricCpuTip.replace('{pct}', cpuPct.toFixed(1))
                    : undefined
                }
              >
                <div>
                  <Flex justify="space-between" align="center" gap={6} style={{ marginBottom: 5 }}>
                    <Typography.Text
                      type="secondary"
                      ellipsis
                      style={{ fontSize: token.fontSizeSM }}
                    >
                      {hasLiveMetrics && (metric?.cpuCores ?? 0) > 0
                        ? t.hosts.metricCpuCores.replace('{n}', String(metric!.cpuCores))
                        : t.hosts.metricCpu}
                    </Typography.Text>
                    <Typography.Text
                      style={{
                        fontSize: token.fontSizeSM,
                        fontFamily: token.fontFamilyCode,
                        fontWeight: hasLiveMetrics ? 500 : 400,
                        color: hasLiveMetrics
                          ? getMetricValueColor(cpuPct)
                          : token.colorTextSecondary,
                        flexShrink: 0,
                      }}
                    >
                      {hasLiveMetrics ? `${cpuPct.toFixed(1)}%` : '—'}
                    </Typography.Text>
                  </Flex>
                  <div
                    style={{
                      width: '100%',
                      height: 6,
                      borderRadius: token.borderRadiusXS,
                      background: token.colorFillSecondary,
                      overflow: 'hidden',
                    }}
                  >
                    {hasLiveMetrics && (
                      <div
                        style={{
                          width: `${cpuPct}%`,
                          height: '100%',
                          borderRadius: token.borderRadiusXS,
                          background: getMetricColor(cpuPct),
                          transition: 'width 0.25s ease, background-color 0.2s ease',
                        }}
                      />
                    )}
                  </div>
                </div>
              </Tooltip>
            </Col>

            <Col span={12}>
              <Tooltip
                title={
                  hasLiveMetrics
                    ? t.hosts.metricMemTip
                        .replace('{used}', formatCap(metric!.memUsedBytes))
                        .replace(
                          '{free}',
                          formatCap(Math.max(0, metric!.memTotalBytes - metric!.memUsedBytes)),
                        )
                        .replace('{total}', formatCap(metric!.memTotalBytes))
                        .replace('{pct}', String(memPct))
                    : undefined
                }
              >
                <div>
                  <Flex justify="space-between" align="center" gap={6} style={{ marginBottom: 5 }}>
                    <Typography.Text
                      type="secondary"
                      ellipsis
                      style={{ fontSize: token.fontSizeSM }}
                    >
                      {t.hosts.metricMem}
                    </Typography.Text>
                    <Typography.Text
                      style={{
                        fontSize: token.fontSizeSM,
                        fontFamily: token.fontFamilyCode,
                        fontWeight: hasLiveMetrics ? 500 : 400,
                        color: hasLiveMetrics
                          ? getMetricValueColor(memPct)
                          : token.colorTextSecondary,
                        flexShrink: 0,
                      }}
                    >
                      {hasLiveMetrics
                        ? formatMemCompact(metric!.memUsedBytes, metric!.memTotalBytes)
                        : '—'}
                    </Typography.Text>
                  </Flex>
                  <div
                    style={{
                      width: '100%',
                      height: 6,
                      borderRadius: token.borderRadiusXS,
                      background: token.colorFillSecondary,
                      overflow: 'hidden',
                    }}
                  >
                    {hasLiveMetrics && (
                      <div
                        style={{
                          width: `${memPct}%`,
                          height: '100%',
                          borderRadius: token.borderRadiusXS,
                          background: getMetricColor(memPct),
                          transition: 'width 0.25s ease, background-color 0.2s ease',
                        }}
                      />
                    )}
                  </div>
                </div>
              </Tooltip>
            </Col>
          </Row>

          <div>
            <Flex justify="space-between" align="center" gap={8} style={{ marginBottom: 5 }}>
              <Flex align="center" gap={6} style={{ minWidth: 0 }}>
                <Typography.Text
                  type="secondary"
                  style={{ fontSize: token.fontSizeSM, flexShrink: 0 }}
                >
                  {t.hosts.metricStorage}
                </Typography.Text>
                {hasLiveMetrics && disks.length > 1 && (
                  <span
                    style={{
                      padding: '0 6px',
                      borderRadius: token.borderRadiusXS,
                      background: token.colorFillSecondary,
                      color: token.colorTextSecondary,
                      fontFamily: token.fontFamilyCode,
                      fontSize: 12,
                      lineHeight: '18px',
                      flexShrink: 0,
                    }}
                  >
                    {t.hosts.metricVolumesBadge.replace('{n}', String(disks.length))}
                  </span>
                )}
              </Flex>

              <Typography.Text
                style={{
                  fontSize: token.fontSizeSM,
                  fontFamily: token.fontFamilyCode,
                  fontWeight: hasLiveMetrics && disks.length > 0 ? 500 : 400,
                  color:
                    hasLiveMetrics && disks.length > 0
                      ? token.colorText
                      : token.colorTextSecondary,
                  flexShrink: 0,
                }}
              >
                {hasLiveMetrics && disks.length > 0 && totalDiskBytes > 0 ? (
                  <>
                    {t.hosts.metricFreePrefix} {formatCap(totalFreeBytes)}{' '}
                    <span style={{ color: token.colorTextSecondary, fontWeight: 400 }}>
                      / {formatCap(totalDiskBytes)}
                    </span>
                  </>
                ) : (
                  '—'
                )}
              </Typography.Text>
            </Flex>

            {hasLiveMetrics && disks.length > 0 ? (
              <Flex align="center" gap={4}>
                {disks.map((d, idx) => {
                  const rawPct =
                    d.totalBytes > 0 ? Math.round((d.usedBytes / d.totalBytes) * 100) : 0
                  const clampedPct = Math.max(0, Math.min(100, rawPct))
                  const barWidth = d.usedBytes > 0 ? Math.max(2, clampedPct) : 0
                  const tip = t.hosts.metricDiskTip
                    .replace('{name}', formatDiskTitle(d))
                    .replace('{free}', formatCap(d.freeBytes))
                    .replace('{total}', formatCap(d.totalBytes))
                    .replace('{used}', formatCap(d.usedBytes))
                    .replace('{pct}', String(clampedPct))

                  return (
                    <Tooltip key={d.mount || idx} title={tip} mouseEnterDelay={0.12}>
                      <div
                        title={tip}
                        style={{
                          flex: 1,
                          minWidth: 6,
                          height: 8,
                          borderRadius: token.borderRadiusXS,
                          background: token.colorFillSecondary,
                          overflow: 'hidden',
                        }}
                      >
                        <div
                          style={{
                            width: `${barWidth}%`,
                            height: '100%',
                            borderRadius: token.borderRadiusXS,
                            background: getMetricColor(clampedPct),
                            transition: 'width 0.25s ease, background-color 0.2s ease',
                          }}
                        />
                      </div>
                    </Tooltip>
                  )
                })}
              </Flex>
            ) : (
              <div
                style={{
                  width: '100%',
                  height: 8,
                  borderRadius: token.borderRadiusXS,
                  background: token.colorFillSecondary,
                  overflow: 'hidden',
                }}
              />
            )}
          </div>
        </div>

        {effectiveStatus === 'offline' && h.lastError && (
          <StatusNoticeBar
            level="error"
            title={h.lastError}
            style={{ padding: '8px 12px', background: token.colorFillAlter }}
          />
        )}

        {h.transport === 'ssh' && Boolean(h.sshHostKeyChangedAt) && (
          <Alert
            type="warning"
            showIcon
            icon={<WarningOutlined />}
            title={
              <span style={{ fontSize: token.fontSizeSM }}>
                {t.hosts.fingerprintChanged}
                {h.sshHostKeyChangedAt
                  ? ` · ${new Date(h.sshHostKeyChangedAt * 1000).toLocaleString(locale)}`
                  : ''}
              </span>
            }
            description={
              h.sshPrevHostKey ? (
                <Typography.Text
                  type="secondary"
                  style={{ fontSize: token.fontSizeSM, fontFamily: token.fontFamilyCode }}
                >
                  {t.hosts.fingerprintPrevious}: {h.sshPrevHostKey}
                </Typography.Text>
              ) : undefined
            }
          />
        )}
      </Space>
    </Card>
  )
}
