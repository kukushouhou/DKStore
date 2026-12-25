import { useRef, useState } from 'react'
import {
  Alert,
  Button,
  Col,
  Collapse,
  Flex,
  Form,
  Input,
  Modal,
  Row,
  Select,
  Space,
  Typography,
  message,
  theme,
} from 'antd'
import { MinusCircleOutlined, PlusOutlined } from '@ant-design/icons'
import {
  api,
  showApiError,
  type NotificationChannelView,
  type NotificationDraft,
  type NotificationProviderDefinition,
  type NotificationProviderField,
} from '../api/client'
import { useI18n } from '../i18n'
import BarkSoundSelect from './BarkSoundSelect'

type PathPart = string | number

function defaultConfigForProvider(provider?: NotificationProviderDefinition): Record<string, unknown> {
  if (!provider) return {}
  if (provider.configMode === 'custom-http') {
    return {
      method: 'POST',
      url: '',
      parameters: [
        { key: 'title', value: '{{title}}' },
        { key: 'body', value: '{{body}}' },
      ],
      queryParams: [],
      headers: [],
      bodyType: 'json',
      bodyTemplate: '',
    }
  }
  if (provider.type === 'ntfy') return { serverUrl: 'https://ntfy.sh' }
  if (provider.type === 'gotify') return { priority: '5' }
  return {}
}

function KeyValueEditor({
  name,
  label,
  keyPlaceholder,
  valuePlaceholder,
}: {
  name: PathPart[]
  label: string
  keyPlaceholder: string
  valuePlaceholder: string
}) {
  const { t } = useI18n()
  return (
    <Form.Item label={label}>
      <Form.List name={name}>
        {(fields, { add, remove }) => (
          <Space orientation="vertical" size={8} style={{ width: '100%' }}>
            {fields.map((field) => (
              <Flex key={field.key} align="center" gap={8}>
                <Form.Item
                  name={[field.name, 'key']}
                  rules={[{ required: true, message: t.settings.httpParamKeyReq }]}
                  noStyle
                >
                  <Input placeholder={keyPlaceholder} style={{ flex: 0.9, minWidth: 0 }} />
                </Form.Item>
                <Form.Item name={[field.name, 'value']} noStyle>
                  <Input placeholder={valuePlaceholder} style={{ flex: 1.4, minWidth: 0 }} />
                </Form.Item>
                <Button
                  type="text"
                  danger
                  aria-label={t.settings.httpDelPairPrefix.replace('{label}', label)}
                  icon={<MinusCircleOutlined />}
                  onClick={() => remove(field.name)}
                />
              </Flex>
            ))}
            <Button
              type="dashed"
              block
              icon={<PlusOutlined />}
              onClick={() => add({ key: '', value: '' })}
            >
              {t.settings.httpAddPairPrefix.replace('{label}', label)}
            </Button>
          </Space>
        )}
      </Form.List>
    </Form.Item>
  )
}

function CustomHttpFields({ prefix }: { prefix: PathPart[] }) {
  const { t } = useI18n()
  return (
    <>
      <Row gutter={16}>
        <Col xs={24} md={7}>
          <Form.Item
            name={[...prefix, 'method']}
            label={t.settings.httpMethodLabel}
            rules={[{ required: true }]}
          >
            <Select
              options={['GET', 'POST', 'PUT', 'PATCH'].map((v) => ({ value: v, label: v }))}
            />
          </Form.Item>
        </Col>
        <Col xs={24} md={17}>
          <Form.Item
            name={[...prefix, 'url']}
            label={t.settings.httpUrlLabel}
            rules={[
              { required: true, message: t.settings.httpUrlReq },
              {
                validator: async (_rule, value: unknown) => {
                  if (!value) return
                  try {
                    const rendered = String(value).replace(
                      /\{\{\s*[A-Za-z][A-Za-z0-9]*\s*\}\}/g,
                      'preview',
                    )
                    const u = new URL(rendered)
                    if (u.protocol !== 'http:' && u.protocol !== 'https:') {
                      throw new Error('protocol')
                    }
                  } catch {
                    throw new Error(t.settings.httpUrlInvalid)
                  }
                },
              },
            ]}
          >
            <Input type="url" placeholder="https://example.com/webhook" />
          </Form.Item>
        </Col>
      </Row>

      <KeyValueEditor
        name={[...prefix, 'parameters']}
        label={t.settings.httpBasicParams}
        keyPlaceholder={t.settings.httpParamKeyPh}
        valuePlaceholder={t.settings.httpParamValPh}
      />

      <Collapse
        ghost
        items={[
          {
            key: 'advanced',
            label: t.settings.advancedSectionTitle,
            forceRender: true,
            children: (
              <>
                <Alert
                  type="info"
                  showIcon
                  title={t.settings.httpPlaceholderTitle}
                  description={t.settings.httpPlaceholderDesc}
                  style={{ marginBottom: 16 }}
                />
                <Row gutter={16}>
                  <Col xs={24} md={12}>
                    <KeyValueEditor
                      name={[...prefix, 'queryParams']}
                      label={t.settings.httpQueryParams}
                      keyPlaceholder={t.settings.httpQueryKeyPh}
                      valuePlaceholder={t.settings.httpQueryValPh}
                    />
                  </Col>
                  <Col xs={24} md={12}>
                    <KeyValueEditor
                      name={[...prefix, 'headers']}
                      label={t.settings.httpHeaders}
                      keyPlaceholder={t.settings.httpHeaderKeyPh}
                      valuePlaceholder={t.settings.httpHeaderValPh}
                    />
                  </Col>
                </Row>
                <Form.Item name={[...prefix, 'bodyType']} label={t.settings.httpBodyType}>
                  <Select
                    options={[
                      { value: 'json', label: t.settings.httpBodyJson },
                      { value: 'form', label: t.settings.httpBodyForm },
                      { value: 'text', label: t.settings.httpBodyText },
                      { value: 'none', label: t.settings.httpBodyNone },
                    ]}
                  />
                </Form.Item>
                <Form.Item
                  name={[...prefix, 'bodyTemplate']}
                  label={t.settings.httpBodyTemplate}
                  extra={t.settings.httpBodyTemplateExtra}
                >
                  <Input.TextArea
                    autoSize={{ minRows: 4, maxRows: 12 }}
                    placeholder={t.settings.httpBodyTemplatePh}
                  />
                </Form.Item>
              </>
            ),
          },
        ]}
      />
    </>
  )
}

function ProviderConfigFields({
  provider,
  prefix,
}: {
  provider: NotificationProviderDefinition
  prefix: PathPart[]
}) {
  const { t } = useI18n()
  if (provider.configMode === 'custom-http') {
    return <CustomHttpFields prefix={prefix} />
  }

  const basicFields = provider.fields.filter((f) => !f.advanced)
  const advancedFields = provider.fields.filter((f) => f.advanced)

  const renderFields = (fields: NotificationProviderField[]) => (
    <Row gutter={16}>
      {fields.map((field) => (
        <Col xs={24} md={fields.length > 1 ? 12 : 24} key={field.key}>
          <Form.Item
            name={[...prefix, field.key]}
            label={field.label}
            tooltip={field.description}
            rules={[
              ...(field.required
                ? [{ required: true, message: t.settings.fieldReqPrefix.replace('{label}', field.label) }]
                : []),
              ...(field.type === 'url'
                ? [
                    {
                      validator: (_: unknown, value?: string) => {
                        const raw = (value ?? '').trim()
                        if (!raw) return Promise.resolve()
                        try {
                          const u = new URL(raw)
                          if ((u.protocol === 'http:' || u.protocol === 'https:') && u.hostname) {
                            return Promise.resolve()
                          }
                        } catch {
                          // fall through
                        }
                        return Promise.reject(
                          new Error(t.settings.fieldUrlInvalid.replace('{label}', field.label)),
                        )
                      },
                    },
                  ]
                : []),
            ]}
          >
            {field.type === 'bark-sound' ? (
              <BarkSoundSelect options={field.options ?? []} />
            ) : field.type === 'password' ? (
              <Input.Password placeholder={field.placeholder} autoComplete="new-password" />
            ) : field.type === 'select' ? (
              <Select allowClear options={field.options ?? []} placeholder={field.placeholder} />
            ) : (
              <Input
                type={field.type === 'url' ? 'url' : 'text'}
                placeholder={field.placeholder}
              />
            )}
          </Form.Item>
        </Col>
      ))}
    </Row>
  )

  return (
    <>
      {renderFields(basicFields)}
      {advancedFields.length > 0 && (
        <Collapse
          ghost
          items={[
            {
              key: 'advanced',
              label: t.settings.advancedSectionTitle,
              forceRender: true,
              children: renderFields(advancedFields),
            },
          ]}
        />
      )}
      {provider.fields.length === 0 && (
        <Typography.Text type="secondary">{t.settings.noExtraFields}</Typography.Text>
      )}
    </>
  )
}

interface NotificationChannelModalProps {
  providers: NotificationProviderDefinition[]
  initial: NotificationChannelView | null
  onSave: (draft: NotificationDraft) => Promise<void>
  onClose: () => void
}

export default function NotificationChannelModal({
  providers,
  initial,
  onSave,
  onClose,
}: NotificationChannelModalProps) {
  const { t } = useI18n()
  const { token } = theme.useToken()
  const [form] = Form.useForm<NotificationDraft>()

  const defaultProvider = providers[0]
  const initDraft: NotificationDraft = initial
    ? {
        type: initial.type,
        name: initial.name,
        enabled: initial.enabled,
        config: { ...initial.config },
      }
    : {
        type: defaultProvider?.type ?? 'bark',
        name: defaultProvider?.name ?? 'Bark',
        enabled: true,
        config: defaultConfigForProvider(defaultProvider),
      }

  const [draft, setDraft] = useState<NotificationDraft>(initDraft)
  const [dirty, setDirty] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const [busy, setBusy] = useState<'test' | 'save' | null>(null)
  const lockRef = useRef(false)

  const watchedType = Form.useWatch('type', form) ?? draft.type
  const watchedLevel = Form.useWatch(['config', 'level'], form)
  const activeProvider = providers.find((p) => p.type === watchedType)

  const handleRequestClose = () => {
    if (lockRef.current || busy !== null) return
    if (dirty) {
      setLeaving(true)
    } else {
      onClose()
    }
  }

  const handleSubmit = async (testing: boolean) => {
    if (lockRef.current) return
    lockRef.current = true
    try {
      await form.validateFields()
      const merged: NotificationDraft = {
        ...draft,
        ...(form.getFieldsValue(true) as NotificationDraft),
      }
      setDraft(merged)
      setBusy(testing ? 'test' : 'save')
      if (testing) {
        await api.testDraftNotificationChannel({
          type: merged.type,
          name: merged.name,
          config: merged.config ?? {},
        })
        message.success(t.settings.testSentMsg)
      } else {
        await onSave({
          type: merged.type,
          name: merged.name.trim(),
          enabled: initial ? initial.enabled : true,
          config: merged.config ?? {},
        })
        setDirty(false)
        onClose()
      }
    } catch (err) {
      if (!(err && typeof err === 'object' && 'errorFields' in err)) {
        showApiError(err)
      }
    } finally {
      lockRef.current = false
      setBusy(null)
    }
  }

  return (
    <Modal
      open
      centered
      title={initial ? t.settings.modalEditTitle : t.settings.modalAddTitle}
      width="min(880px, 94vw)"
      onCancel={handleRequestClose}
      styles={{
        body: {
          maxHeight: 'calc(100vh - 220px)',
          overflowY: 'auto',
          overflowX: 'hidden',
          paddingInline: 2,
        },
      }}
      footer={
        leaving ? null : (
          <Space>
            <Button
              onClick={() => void handleSubmit(true)}
              loading={busy === 'test'}
              disabled={busy === 'save'}
            >
              {t.settings.testBtn}
            </Button>
            <Button
              type="primary"
              onClick={() => void handleSubmit(false)}
              loading={busy === 'save'}
              disabled={busy === 'test'}
            >
              {t.settings.saveBtn}
            </Button>
            <Button onClick={handleRequestClose} disabled={busy !== null}>
              {t.settings.cancelBtn}
            </Button>
          </Space>
        )
      }
    >
      <Space orientation="vertical" size={14} style={{ width: '100%' }}>
        {leaving && (
          <div
            style={{
              padding: '12px 14px',
              borderRadius: token.borderRadius,
              background: token.colorWarningBg,
              border: `1px solid ${token.colorWarningBorder}`,
            }}
          >
            <Flex align="center" justify="space-between" wrap gap={12}>
              <div>
                <div style={{ fontWeight: 600, color: token.colorText }}>
                  {t.settings.discardTitle}
                </div>
                <div style={{ fontSize: token.fontSizeSM, color: token.colorTextSecondary }}>
                  {t.settings.discardDesc}
                </div>
              </div>
              <Space size={8}>
                <Button size="small" onClick={() => setLeaving(false)}>
                  {t.settings.cancelBtn}
                </Button>
                <Button size="small" type="primary" danger onClick={onClose}>
                  {t.settings.discardConfirmBtn}
                </Button>
              </Space>
            </Flex>
          </div>
        )}

        {initial?.configError && <Alert type="error" showIcon title={initial.configError} />}

        <Form
          form={form}
          layout="vertical"
          initialValues={initDraft}
          disabled={busy !== null}
          onValuesChange={() => {
            setDraft(form.getFieldsValue(true) as NotificationDraft)
            setDirty(true)
          }}
        >
          <Typography.Text strong style={{ display: 'block', marginBottom: 10 }}>
            {t.settings.basicSectionTitle}
          </Typography.Text>

          <Row gutter={16}>
            <Col xs={24} md={12}>
              <Form.Item
                name="type"
                label={t.settings.fieldTypeLabel}
                rules={[{ required: true, message: t.settings.fieldTypeReq }]}
              >
                <Select
                  disabled={Boolean(initial)}
                  placeholder={t.settings.fieldTypePlaceholder}
                  options={providers.map((p) => ({ value: p.type, label: p.name }))}
                  onChange={(nextType: string) => {
                    const selected = providers.find((p) => p.type === nextType)
                    if (!selected) return
                    const curName = String(form.getFieldValue('name') ?? '').trim()
                    if (!curName || providers.some((p) => p.name === curName)) {
                      form.setFieldValue('name', selected.name)
                    }
                    form.setFieldValue('config', defaultConfigForProvider(selected))
                  }}
                />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item
                name="name"
                label={t.settings.fieldNameLabel}
                rules={[
                  { required: true, whitespace: true, message: t.settings.fieldNameReq },
                  { max: 100 },
                ]}
              >
                <Input placeholder={t.settings.fieldNamePlaceholder} maxLength={100} />
              </Form.Item>
            </Col>
          </Row>

          {activeProvider && (
            <div key={activeProvider.type}>
              <ProviderConfigFields provider={activeProvider} prefix={['config']} />
              {watchedType === 'bark' && watchedLevel === 'critical' && (
                <div
                  style={{
                    color: token.colorTextSecondary,
                    fontSize: token.fontSizeSM,
                    marginTop: 6,
                  }}
                >
                  {t.settings.barkCriticalNote}
                </div>
              )}
              {watchedType === 'bark' && watchedLevel === 'timeSensitive' && (
                <div
                  style={{
                    color: token.colorTextSecondary,
                    fontSize: token.fontSizeSM,
                    marginTop: 6,
                  }}
                >
                  {t.settings.barkTimeSensitiveNote}
                </div>
              )}
            </div>
          )}
        </Form>
      </Space>
    </Modal>
  )
}
