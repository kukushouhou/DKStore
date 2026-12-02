import { useRef, useState } from 'react'
import {
  BellOutlined,
  PlusOutlined,
} from '@ant-design/icons'
import {
  Alert,
  Button,
  Card,
  Empty,
  Flex,
  Grid,
  Popconfirm,
  Segmented,
  Skeleton,
  Space,
  Switch,
  Table,
  Typography,
  message,
  theme,
} from 'antd'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  api,
  showApiError,
  type AppSettings,
  type NotificationChannelView,
  type NotificationDraft,
} from '../api/client'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'
import NotificationChannelModal from './NotificationChannelModal'

export default function NotificationChannelsCard() {
  const { locale, t } = useI18n()
  const { token } = theme.useToken()
  const screens = Grid.useBreakpoint()
  const isMobile = !screens.md
  const qc = useQueryClient()

  const settingsQuery = useQuery({ queryKey: ['settings'], queryFn: api.getSettings })
  const channelsQuery = useQuery({
    queryKey: ['notifyChannels', locale],
    queryFn: api.getNotificationChannels,
  })

  const [savingInterval, setSavingInterval] = useState(false)
  const [editingChannel, setEditingChannel] = useState<NotificationChannelView | null | undefined>(
    undefined,
  )
  const [busyMap, setBusyMap] = useState<Record<number, 'test' | 'toggle' | 'delete'>>({})
  const locksRef = useRef(new Set<number>())

  const curInterval = settingsQuery.data?.checkIntervalHours ?? 6
  const providers = channelsQuery.data?.providers ?? []
  const channels = channelsQuery.data?.channels ?? []

  const providerName = (chType: string) =>
    providers.find((p) => p.type === chType)?.name ?? chType

  const handleIntervalChange = async (nextVal: number) => {
    if (nextVal === curInterval || savingInterval) return
    setSavingInterval(true)
    const base: AppSettings = settingsQuery.data ?? {
      locale,
      progressStyle: useUIStore.getState().progressStyle,
      checkIntervalHours: nextVal,
      channel: '',
      webhookUrl: '',
      telegramBotToken: '',
      telegramChatId: '',
    }
    try {
      const updated = await api.saveSettings({
        ...base,
        locale,
        progressStyle: useUIStore.getState().progressStyle,
        checkIntervalHours: nextVal,
      })
      qc.setQueryData(['settings'], updated)
      message.success(t.settings.settingsSaved)
    } catch (e) {
      showApiError(e)
    } finally {
      setSavingInterval(false)
    }
  }

  const handleRowAction = async (
    channel: NotificationChannelView,
    op: 'test' | 'toggle' | 'delete',
  ) => {
    if (locksRef.current.has(channel.id)) return
    locksRef.current.add(channel.id)
    setBusyMap((prev) => ({ ...prev, [channel.id]: op }))
    try {
      if (op === 'test') {
        await api.testSavedNotificationChannel(channel.id)
        message.success(t.settings.testSentMsg)
      } else if (op === 'toggle') {
        await api.updateNotificationChannel(channel.id, { enabled: !channel.enabled })
        await qc.invalidateQueries({ queryKey: ['notifyChannels'] })
      } else if (op === 'delete') {
        await api.deleteNotificationChannel(channel.id)
        message.success(t.settings.deletedMsg)
        await qc.invalidateQueries({ queryKey: ['notifyChannels'] })
      }
    } catch (e) {
      showApiError(e)
    } finally {
      locksRef.current.delete(channel.id)
      setBusyMap((prev) => {
        const next = { ...prev }
        delete next[channel.id]
        return next
      })
    }
  }

  const handleSaveChannel = async (draft: NotificationDraft) => {
    if (editingChannel) {
      await api.updateNotificationChannel(editingChannel.id, {
        name: draft.name,
        config: draft.config,
      })
    } else {
      await api.createNotificationChannel(draft)
    }
    message.success(t.settings.savedMsg)
    await qc.invalidateQueries({ queryKey: ['notifyChannels'] })
  }

  const renderStatus = (ch: NotificationChannelView) => (
    <Space size={8} style={{ whiteSpace: 'nowrap' }}>
      <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
        {ch.enabled ? t.settings.statusEnabled : t.settings.statusDisabled}
      </Typography.Text>
      <Switch
        size="small"
        checked={ch.enabled}
        loading={busyMap[ch.id] === 'toggle'}
        disabled={Boolean(busyMap[ch.id])}
        onChange={() => void handleRowAction(ch, 'toggle')}
      />
    </Space>
  )

  const renderActions = (ch: NotificationChannelView) => (
    <Space size={8} wrap>
      <Button
        size={isMobile ? 'middle' : 'small'}
        loading={busyMap[ch.id] === 'test'}
        disabled={Boolean(busyMap[ch.id])}
        onClick={() => void handleRowAction(ch, 'test')}
      >
        {t.settings.testBtn}
      </Button>
      <Button
        size={isMobile ? 'middle' : 'small'}
        disabled={Boolean(busyMap[ch.id])}
        onClick={() => setEditingChannel(ch)}
      >
        {t.settings.editBtn}
      </Button>
      <Popconfirm
        title={t.settings.deleteConfirmTitle.replace('{name}', ch.name)}
        description={t.settings.deleteConfirmDesc}
        okText={t.settings.deleteBtn}
        cancelText={t.settings.cancelBtn}
        okButtonProps={{ danger: true }}
        onConfirm={() => handleRowAction(ch, 'delete')}
      >
        <Button
          size={isMobile ? 'middle' : 'small'}
          danger
          loading={busyMap[ch.id] === 'delete'}
          disabled={Boolean(busyMap[ch.id])}
        >
          {t.settings.deleteBtn}
        </Button>
      </Popconfirm>
    </Space>
  )

  const renderChannelName = (ch: NotificationChannelView) => (
    <div style={{ minWidth: 0 }}>
      <div style={{ fontWeight: 500, overflowWrap: 'anywhere' }}>{ch.name}</div>
      {ch.configError && (
        <div style={{ color: token.colorError, fontSize: token.fontSizeSM, marginTop: 2 }}>
          {ch.configError}
        </div>
      )}
    </div>
  )

  return (
    <>
      <Card
        title={
          <Space size={8}>
            <BellOutlined />
            <span>{t.settings.notifyCardTitle}</span>
          </Space>
        }
        extra={
          <Button
            type="primary"
            icon={<PlusOutlined />}
            disabled={!channelsQuery.data || channelsQuery.isError}
            onClick={() => setEditingChannel(null)}
          >
            {t.settings.addChannelBtn}
          </Button>
        }
      >
        <Space orientation="vertical" size={14} style={{ width: '100%' }}>
          {/* 排布 A 首行：后台自动检查频率（点选即自动保存，无多余保存按钮） */}
          <Flex
            align="center"
            justify="space-between"
            wrap
            gap={12}
            style={{
              paddingBottom: 14,
              borderBottom: `1px solid ${token.colorSplit}`,
            }}
          >
            <div
              style={{
                display: 'flex',
                flexWrap: 'wrap',
                alignItems: 'center',
                gap: 12,
                width: isMobile ? '100%' : undefined,
              }}
            >
              <Typography.Text strong={false} style={{ minWidth: isMobile ? undefined : 148 }}>
                {t.settings.intervalLabel}
              </Typography.Text>
              <Segmented
                size={isMobile ? 'small' : 'middle'}
                block={isMobile}
                style={isMobile ? { width: '100%' } : undefined}
                disabled={savingInterval || settingsQuery.isLoading}
                value={curInterval}
                onChange={(v) => void handleIntervalChange(Number(v))}
                options={[
                  { label: t.settings.intervalOffShort, value: 0 },
                  ...[1, 3, 6, 12, 24].map((n) => ({
                    label: isMobile
                      ? `${n}h`
                      : t.settings.intervalHoursShort.replace('{n}', String(n)),
                    value: n,
                  })),
                ]}
              />
            </div>
            <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
              {t.settings.notifyScheduleHint}
            </Typography.Text>
          </Flex>

          {channelsQuery.isError && (
            <Alert
              type="error"
              showIcon
              title={(channelsQuery.error as Error)?.message || 'Error'}
              action={
                <Button size="small" onClick={() => void channelsQuery.refetch()}>
                  {t.hosts.mirrorLoadRetryBtn}
                </Button>
              }
            />
          )}

          {channelsQuery.isLoading ? (
            <Skeleton active paragraph={{ rows: 2 }} />
          ) : channels.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description={t.settings.emptyChannels}
              style={{ marginBlock: 12 }}
            />
          ) : isMobile ? (
            <div style={{ display: 'grid', gap: 12 }}>
              {channels.map((ch) => (
                <div
                  key={ch.id}
                  style={{
                    padding: '12px 14px',
                    borderRadius: token.borderRadiusLG,
                    border: `1px solid ${token.colorBorderSecondary}`,
                    background: token.colorFillAlter,
                  }}
                >
                  <Flex align="flex-start" justify="space-between" gap={12}>
                    <div style={{ minWidth: 0 }}>
                      {renderChannelName(ch)}
                      <div
                        style={{
                          color: token.colorTextSecondary,
                          fontSize: token.fontSizeSM,
                          marginTop: 2,
                        }}
                      >
                        {providerName(ch.type)}
                      </div>
                    </div>
                    {renderStatus(ch)}
                  </Flex>
                  <div style={{ marginTop: 10 }}>{renderActions(ch)}</div>
                </div>
              ))}
            </div>
          ) : (
            <Table<NotificationChannelView>
              rowKey="id"
              dataSource={channels}
              pagination={false}
              size="middle"
              columns={[
                {
                  title: t.settings.colName,
                  key: 'name',
                  render: (_, ch) => renderChannelName(ch),
                },
                {
                  title: t.settings.colType,
                  dataIndex: 'type',
                  width: 165,
                  render: (val: string) => providerName(val),
                },
                {
                  title: t.settings.colEnabled,
                  key: 'enabled',
                  width: 150,
                  render: (_, ch) => renderStatus(ch),
                },
                {
                  title: t.settings.colActions,
                  key: 'actions',
                  width: 210,
                  render: (_, ch) => renderActions(ch),
                },
              ]}
            />
          )}
        </Space>
      </Card>

      {editingChannel !== undefined && (
        <NotificationChannelModal
          key={editingChannel?.id ?? 'new'}
          providers={providers}
          initial={editingChannel}
          onSave={handleSaveChannel}
          onClose={() => setEditingChannel(undefined)}
        />
      )}
    </>
  )
}
