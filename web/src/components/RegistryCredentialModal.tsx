import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Alert,
  Button,
  Col,
  Flex,
  Grid,
  Input,
  Modal,
  Row,
  Space,
  Typography,
  message,
  theme,
} from 'antd'
import { CheckCircleFilled, CloseOutlined, KeyOutlined } from '@ant-design/icons'
import { api, showApiError, type RegistryCred } from '../api/client'
import { useI18n } from '../i18n'

export type CredentialModalTrigger = 'settings' | 'install' | 'update' | 'check'

export interface RegistryCredentialModalProps {
  open: boolean
  trigger?: CredentialModalTrigger
  /** 安装/更新/检查时触发弹窗的待拉取私有镜像（如 ghcr.io/kukushouhou/lvyou-device-manager:0.1.1） */
  pendingImage?: string
  /** 设置页点击「编辑」已有凭证时传入 */
  editingCred?: RegistryCred | null
  existingCreds?: RegistryCred[]
  onClose: () => void
  onSaved: (savedScope: string) => void
}

export function isMultiTenantPublicDomain(host: string): boolean {
  const h = host.trim().toLowerCase()
  if (!h) return false
  if (
    h === 'ghcr.io' ||
    h === 'lscr.io' ||
    h === 'docker.io' ||
    h === 'index.docker.io' ||
    h === 'registry-1.docker.io' ||
    h === 'quay.io' ||
    h === 'gcr.io' ||
    h === 'registry.gitlab.com'
  ) {
    return true
  }
  return (
    h.endsWith('.aliyuncs.com') ||
    h.endsWith('.tencentyun.com') ||
    h.endsWith('.tencentcloudcr.com')
  )
}

export function parseRegistryInputRef(raw: string): {
  domain: string
  segments: string[]
  sampleImage: string
} {
  let s = raw.trim()
  s = s.replace(/^(?:sudo\s+)?docker\s+pull\s+/i, '').trim()
  s = s.replace(/^["']|["']$/g, '').trim()
  s = s.replace(/^https?:\/\//i, '').trim()
  const hadTagOrDigest = s.includes('@') || /\/[^/]+:[^/]+$/.test(s)
  const sampleCand = s.replace(/\/+\*?$/, '')

  const atIdx = s.indexOf('@')
  if (atIdx >= 0) s = s.slice(0, atIdx)
  s = s.replace(/\/+\*$/, '').replace(/\/+$/, '').trim()
  if (!s) return { domain: '', segments: [], sampleImage: '' }

  const firstSlash = s.indexOf('/')
  if (firstSlash < 0) {
    const colonIdx = s.indexOf(':')
    if (colonIdx > 0) {
      const hostPart = s.slice(0, colonIdx).trim()
      const restPart = s.slice(colonIdx + 1).trim()
      const isHostWithPort =
        (hostPart.includes('.') || hostPart.toLowerCase() === 'localhost') && /^\d+$/.test(restPart)
      if (!isHostWithPort && !hostPart.includes('.') && hostPart.toLowerCase() !== 'localhost') {
        const imgName = hostPart.toLowerCase()
        return {
          domain: 'docker.io',
          segments: ['library', imgName],
          sampleImage: `docker.io/library/${imgName}:${restPart || 'latest'}`,
        }
      }
    }
    let dom = s.toLowerCase()
    if (dom === 'index.docker.io' || dom === 'registry-1.docker.io') dom = 'docker.io'
    return { domain: dom, segments: [], sampleImage: '' }
  }

  const first = s.slice(0, firstSlash).trim()
  let rest = s.slice(firstSlash + 1).trim()
  let domain = ''
  if (!first.includes('.') && !first.includes(':') && first.toLowerCase() !== 'localhost') {
    domain = 'docker.io'
    rest = s
  } else {
    domain = first.toLowerCase()
    if (domain === 'index.docker.io' || domain === 'registry-1.docker.io') {
      domain = 'docker.io'
    }
  }

  const lastSlash = rest.lastIndexOf('/')
  const colonIdx = rest.lastIndexOf(':')
  if (colonIdx > lastSlash) {
    rest = rest.slice(0, colonIdx)
  }

  const segments = rest
    .split('/')
    .map((x) => x.trim().toLowerCase())
    .filter((x) => x !== '' && x !== '*')

  const sampleImage =
    segments.length >= 2
      ? hadTagOrDigest
        ? sampleCand
        : `${domain}/${segments.join('/')}:latest`
      : ''

  return { domain, segments, sampleImage }
}

export function formatCredentialScopeDisplay(scope: string): string {
  const { domain, segments } = parseRegistryInputRef(scope)
  if (!domain) return scope
  if (segments.length === 0) return `${domain}/*`
  if (segments.length === 1) return `${domain}/${segments[0]}/*`
  return `${domain}/${segments.join('/')}`
}

interface ScopeCandidate {
  /** 提交给后端保存的规范化值（不含尾部 /*） */
  value: string
  /** 左栏等宽字体纯路径展示（如 ghcr.io/kukushouhou/*） */
  display: string
  /** 右侧弱化说明 */
  desc: string
}

export default function RegistryCredentialModal({
  open,
  trigger = 'settings',
  pendingImage,
  editingCred,
  existingCreds = [],
  onClose,
  onSaved,
}: RegistryCredentialModalProps) {
  const { token } = theme.useToken()
  const { t } = useI18n()
  const screens = Grid.useBreakpoint()

  const isReactive = Boolean(pendingImage)
  const isEditing = Boolean(editingCred && !pendingImage)

  const [rawAddress, setRawAddress] = useState('')
  const [selectedScope, setSelectedScope] = useState('')
  const [username, setUsername] = useState('')
  const [secret, setSecret] = useState('')
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<{ ok: boolean; text: string } | null>(null)
  const [saving, setSaving] = useState(false)
  const existingCredsRef = useRef(existingCreds)

  useEffect(() => {
    existingCredsRef.current = existingCreds
  }, [existingCreds])

  useEffect(() => {
    if (!open) return
    setTestResult(null)
    if (pendingImage) {
      setRawAddress(pendingImage)
      const parsed = parseRegistryInputRef(pendingImage)
      const defaultScope =
        parsed.domain && parsed.segments.length >= 1
          ? `${parsed.domain}/${parsed.segments[0]}`
          : parsed.domain
      setSelectedScope(defaultScope)
      const matched = existingCredsRef.current.find(
        (c) => c.registry === defaultScope || defaultScope.startsWith(`${c.registry}/`),
      )
      setUsername(
        matched?.username ||
          (parsed.domain === 'ghcr.io' && parsed.segments[0] ? parsed.segments[0] : ''),
      )
      setSecret('')
      return
    }
    if (editingCred) {
      setRawAddress(formatCredentialScopeDisplay(editingCred.registry))
      setSelectedScope(editingCred.registry)
      setUsername(editingCred.username || '')
      setSecret('')
      return
    }
    setRawAddress('')
    setSelectedScope('')
    setUsername('')
    setSecret('')
  }, [editingCred, open, pendingImage])

  useEffect(() => {
    if (!open || !pendingImage || existingCreds.length === 0) return
    const parsed = parseRegistryInputRef(pendingImage)
    const defaultScope =
      parsed.domain && parsed.segments.length >= 1
        ? `${parsed.domain}/${parsed.segments[0]}`
        : parsed.domain
    const matched = existingCreds.find(
      (c) => c.registry === defaultScope || defaultScope.startsWith(`${c.registry}/`),
    )
    if (matched?.username) {
      setUsername((prev) => (prev ? prev : matched.username))
    }
  }, [existingCreds, open, pendingImage])

  const parsedRef = useMemo(() => parseRegistryInputRef(rawAddress), [rawAddress])

  const scopeOptions: ScopeCandidate[] = useMemo(() => {
    const { domain, segments } = parsedRef
    if (!domain) return []
    const multiTenant = isMultiTenantPublicDomain(domain)
    const opts: ScopeCandidate[] = []

    if (!multiTenant && (domain.includes('.') || domain.includes(':') || domain === 'localhost')) {
      opts.push({
        value: domain,
        display: `${domain}/*`,
        desc: t.settings.credScopeAllRegistry,
      })
    }
    if (segments.length >= 1) {
      opts.push({
        value: `${domain}/${segments[0]}`,
        display: `${domain}/${segments[0]}/*`,
        desc: t.settings.credScopeNamespace,
      })
    }
    if (segments.length >= 2) {
      const fullPath = `${domain}/${segments.join('/')}`
      opts.push({
        value: fullPath,
        display: fullPath,
        desc: t.settings.credScopeSingleImage,
      })
    }
    return opts
  }, [
    parsedRef,
    t.settings.credScopeAllRegistry,
    t.settings.credScopeNamespace,
    t.settings.credScopeSingleImage,
  ])

  // 当用户输入镜像地址变化时，若当前选中项不在候选列表中，自动默认选中命名空间级（或首个有效项）
  useEffect(() => {
    if (scopeOptions.length === 0) {
      setSelectedScope('')
      return
    }
    if (scopeOptions.some((o) => o.value === selectedScope)) {
      return
    }
    const nsOpt = scopeOptions.find((o) => o.desc === t.settings.credScopeNamespace)
    setSelectedScope((nsOpt ?? scopeOptions[0]).value)
  }, [scopeOptions, selectedScope, t.settings.credScopeNamespace])

  const detectedKind: 'github' | 'docker' | 'aliyun' | 'tencent' | 'generic' = useMemo(() => {
    const d = parsedRef.domain
    if (d === 'ghcr.io' || d === 'lscr.io') return 'github'
    if (d === 'docker.io') return 'docker'
    if (d.endsWith('.aliyuncs.com')) return 'aliyun'
    if (d.endsWith('.tencentyun.com') || d.endsWith('.tencentcloudcr.com')) return 'tencent'
    return 'generic'
  }, [parsedRef.domain])

  const userFieldLabel =
    detectedKind === 'github'
      ? t.settings.credUserGithubLabel
      : detectedKind === 'docker'
        ? t.settings.credUserDockerLabel
        : detectedKind === 'aliyun'
          ? t.settings.credUserFixedLabel
          : t.settings.credUserGenericLabel

  const secretFieldLabel =
    (detectedKind === 'github'
      ? t.settings.credSecretGithubLabel
      : t.settings.credSecretGenericLabel) +
    (isEditing ? t.settings.credSecretKeepSuffix : '')

  const secretPlaceholder = isEditing
    ? t.settings.credSecretKeepPh
    : detectedKind === 'github'
      ? t.settings.credSecretGithubPh
      : t.settings.credSecretGenericPh

  const guideMeta = useMemo(() => {
    switch (detectedKind) {
      case 'github':
        return {
          title: t.settings.credGuideGithubTitle,
          btnText: t.settings.credGuideGithubBtn,
          btnHref:
            'https://github.com/settings/tokens/new?description=DKStore-NAS&scopes=read:packages',
          steps: [
            t.settings.credGuideGithubS1,
            t.settings.credGuideGithubS2,
            t.settings.credGuideGithubS3,
          ],
        }
      case 'docker':
        return {
          title: t.settings.credGuideDockerTitle,
          btnText: t.settings.credGuideDockerBtn,
          btnHref: 'https://app.docker.com/settings/personal-access-tokens',
          steps: [
            t.settings.credGuideDockerS1,
            t.settings.credGuideDockerS2,
            t.settings.credGuideDockerS3,
          ],
        }
      case 'aliyun':
        return {
          title: t.settings.credGuideAliyunTitle,
          btnText: t.settings.credGuideAliyunBtn,
          btnHref: 'https://cr.console.aliyun.com/',
          steps: [
            t.settings.credGuideAliyunS1,
            t.settings.credGuideAliyunS2,
            t.settings.credGuideAliyunS3,
          ],
        }
      case 'tencent':
        return {
          title: t.settings.credGuideTencentTitle,
          btnText: t.settings.credGuideTencentBtn,
          btnHref: 'https://console.cloud.tencent.com/tcr',
          steps: [
            t.settings.credGuideTencentS1,
            t.settings.credGuideTencentS2,
            t.settings.credGuideTencentS3,
          ],
        }
      default:
        return {
          title: t.settings.credGuideGenericTitle,
          btnText: '',
          btnHref: '',
          steps: [
            t.settings.credGuideGenericS1,
            t.settings.credGuideGenericS2,
            t.settings.credGuideGenericS3,
          ],
        }
    }
  }, [detectedKind, t.settings])

  const handleTest = async () => {
    const cleanScope = selectedScope.trim()
    const cleanUser = username.trim()
    const cleanSec = secret.trim()
    if (!cleanScope || !cleanUser || (!cleanSec && !isEditing)) {
      message.warning(t.settings.credIncompleteMsg)
      return
    }
    setTesting(true)
    setTestResult(null)
    try {
      const sample = pendingImage || parsedRef.sampleImage || undefined
      const res = await api.testRegCred({
        registry: cleanScope,
        originalRegistry: isEditing ? editingCred?.registry : undefined,
        username: cleanUser,
        secret: cleanSec,
        sampleImage: sample,
      })
      const disp = formatCredentialScopeDisplay(res.registry || cleanScope)
      setTestResult({
        ok: true,
        text: t.settings.credTestOkMsg.replace('{scope}', disp),
      })
    } catch (e) {
      setTestResult({
        ok: false,
        text: (e as Error)?.message || 'Authentication failed',
      })
    } finally {
      setTesting(false)
    }
  }

  const handleSave = async () => {
    const cleanScope = selectedScope.trim()
    const cleanUser = username.trim()
    const cleanSec = secret.trim()
    if (!cleanScope || !cleanUser || (!cleanSec && !isEditing)) {
      message.warning(t.settings.credIncompleteMsg)
      return
    }
    setSaving(true)
    try {
      const res = await api.saveRegCred({
        registry: cleanScope,
        originalRegistry: isEditing ? editingCred?.registry : undefined,
        username: cleanUser,
        secret: cleanSec,
      })
      const finalScope = res.registry || cleanScope
      onSaved(finalScope)
    } catch (e) {
      showApiError(e)
    } finally {
      setSaving(false)
    }
  }

  const primaryBtnText =
    trigger === 'install'
      ? t.settings.credSaveContinueInstallBtn
      : trigger === 'update'
        ? t.settings.credSaveContinueUpdateBtn
        : trigger === 'check'
          ? t.settings.credSaveRecheckBtn
          : t.settings.credSaveBtn

  const bannerAfterText =
    trigger === 'install'
      ? t.settings.credInstallBannerAfterInstall
      : trigger === 'check'
        ? t.settings.credInstallBannerAfterCheck
        : t.settings.credInstallBannerAfterUpdate

  const labelStyle: React.CSSProperties = {
    display: 'block',
    fontSize: 12.5,
    fontWeight: 600,
    color: token.colorText,
    marginBottom: 6,
  }

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      width={screens.md ? 860 : '95vw'}
      style={{ maxWidth: '96vw' }}
      destroyOnHidden
      closable={false}
      title={null}
      styles={{ body: { padding: 0 } }}
    >
      {/* 顶栏 */}
      <Flex
        align="center"
        justify="space-between"
        style={{
          padding: '14px 20px',
          borderBottom: `1px solid ${token.colorSplit}`,
        }}
      >
        <Space size={8}>
          <KeyOutlined style={{ color: token.colorPrimary }} />
          <Typography.Title level={5} style={{ margin: 0 }}>
            {isEditing ? t.settings.editCredTitle : t.settings.addCredModalTitle}
          </Typography.Title>
        </Space>
        <Button
          type="text"
          size="small"
          icon={<CloseOutlined />}
          onClick={onClose}
          aria-label={t.settings.cancelBtn}
        />
      </Flex>

      {/* 仅在点击立即安装/更新/检查缺少凭证时显示的一行顶部说明 */}
      {isReactive && pendingImage && (
        <div
          style={{
            padding: '10px 20px',
            background: token.colorFillAlter,
            borderBottom: `1px solid ${token.colorBorderSecondary}`,
            fontSize: 12.5,
            color: token.colorText,
            lineHeight: 1.55,
          }}
        >
          <span>{t.settings.credInstallBannerBefore}</span>
          <Typography.Text code strong style={{ fontSize: 12 }}>
            {pendingImage}
          </Typography.Text>
          <span>{bannerAfterText}</span>
        </div>
      )}

      {/* 主体两栏：左栏连续纯表单项（零穿插说明块） + 右栏独立手把手令牌获取步骤 */}
      <Row style={{ margin: 0 }}>
        <Col
          xs={24}
          md={13}
          style={{
            padding: '18px 20px',
            borderRight: screens.md ? `1px solid ${token.colorSplit}` : undefined,
            borderBottom: !screens.md ? `1px solid ${token.colorSplit}` : undefined,
          }}
        >
          <Flex vertical gap={14}>
            {!isReactive && (
              <div>
                <label style={labelStyle}>
                  {t.settings.credImageInputLabel}{' '}
                  <span style={{ color: token.colorError }}>*</span>
                </label>
                <Input
                  value={rawAddress}
                  onChange={(e) => {
                    setRawAddress(e.target.value)
                    setTestResult(null)
                  }}
                  placeholder={t.settings.credImageInputPh}
                  style={{ fontFamily: token.fontFamilyCode, fontSize: 12.5 }}
                  autoFocus={!isEditing}
                />
              </div>
            )}

            <div>
              <label style={labelStyle}>
                {t.settings.credScopeLabel} <span style={{ color: token.colorError }}>*</span>
              </label>
              {scopeOptions.length === 0 ? (
                <div
                  style={{
                    padding: '8px 11px',
                    borderRadius: token.borderRadius,
                    border: `1px dashed ${token.colorBorder}`,
                    background: token.colorFillAlter,
                    color: token.colorTextTertiary,
                    fontSize: 12,
                  }}
                >
                  {t.settings.credScopeWaitPh}
                </div>
              ) : (
                <Flex vertical gap={6}>
                  {scopeOptions.map((opt) => {
                    const active = selectedScope === opt.value
                    return (
                      <div
                        key={opt.value}
                        role="radio"
                        aria-checked={active}
                        tabIndex={0}
                        onClick={() => {
                          setSelectedScope(opt.value)
                          setTestResult(null)
                        }}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            setSelectedScope(opt.value)
                            setTestResult(null)
                          }
                        }}
                        style={{
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'space-between',
                          gap: 10,
                          padding: '7px 11px',
                          borderRadius: token.borderRadius,
                          border: `1.5px solid ${
                            active ? token.colorPrimary : token.colorBorderSecondary
                          }`,
                          background: active ? token.colorPrimaryBg : token.colorBgContainer,
                          cursor: 'pointer',
                          transition: 'border-color 0.15s ease, background-color 0.15s ease',
                        }}
                      >
                        <Flex align="center" gap={8} style={{ minWidth: 0, flex: 1 }}>
                          <span
                            style={{
                              width: 14,
                              height: 14,
                              borderRadius: '50%',
                              border: `1.5px solid ${
                                active ? token.colorPrimary : token.colorTextQuaternary
                              }`,
                              display: 'inline-flex',
                              alignItems: 'center',
                              justifyContent: 'center',
                              flexShrink: 0,
                            }}
                          >
                            {active && (
                              <span
                                style={{
                                  width: 7,
                                  height: 7,
                                  borderRadius: '50%',
                                  background: token.colorPrimary,
                                }}
                              />
                            )}
                          </span>
                          <Typography.Text
                            ellipsis={{ tooltip: opt.display }}
                            style={{
                              fontFamily: token.fontFamilyCode,
                              fontSize: 12.5,
                              fontWeight: active ? 600 : 500,
                              color: active ? token.colorPrimary : token.colorText,
                            }}
                          >
                            {opt.display}
                          </Typography.Text>
                        </Flex>
                        <Typography.Text
                          type="secondary"
                          style={{ fontSize: 11.5, flexShrink: 0 }}
                        >
                          {opt.desc}
                        </Typography.Text>
                      </div>
                    )
                  })}
                </Flex>
              )}
            </div>

            <div>
              <label style={labelStyle}>
                {userFieldLabel} <span style={{ color: token.colorError }}>*</span>
              </label>
              <Input
                value={username}
                onChange={(e) => {
                  setUsername(e.target.value)
                  setTestResult(null)
                }}
                placeholder={t.settings.credUserPh}
                style={{ fontFamily: token.fontFamilyCode, fontSize: 12.5 }}
                autoFocus={isReactive}
              />
            </div>

            <div>
              <label style={labelStyle}>
                {secretFieldLabel}
                {!isEditing && <span style={{ color: token.colorError }}> *</span>}
              </label>
              <Input.Password
                value={secret}
                onChange={(e) => {
                  setSecret(e.target.value)
                  setTestResult(null)
                }}
                placeholder={secretPlaceholder}
                onPressEnter={() => void handleSave()}
                style={{ fontFamily: token.fontFamilyCode, fontSize: 12.5 }}
              />
            </div>

            {testResult && (
              <Alert
                type={testResult.ok ? 'success' : 'error'}
                showIcon
                icon={testResult.ok ? <CheckCircleFilled /> : undefined}
                title={testResult.text}
                style={{ padding: '6px 10px', fontSize: 12 }}
              />
            )}
          </Flex>
        </Col>

        <Col
          xs={24}
          md={11}
          style={{
            padding: '18px 20px',
            background: token.colorFillQuaternary,
          }}
        >
          <Flex vertical gap={12}>
            <Typography.Text strong style={{ fontSize: 13 }}>
              {guideMeta.title}
            </Typography.Text>

            {guideMeta.btnHref && (
              <Button
                type="primary"
                href={guideMeta.btnHref}
                target="_blank"
                rel="noopener noreferrer"
                style={{ alignSelf: 'flex-start', fontWeight: 500 }}
              >
                {guideMeta.btnText} ↗
              </Button>
            )}

            <ol
              style={{
                margin: 0,
                paddingLeft: 18,
                fontSize: 12,
                color: token.colorTextSecondary,
                lineHeight: 1.65,
                display: 'flex',
                flexDirection: 'column',
                gap: 8,
              }}
            >
              {guideMeta.steps.map((st, idx) => (
                <li key={idx}>{st}</li>
              ))}
            </ol>
          </Flex>
        </Col>
      </Row>

      {/* 底栏 */}
      <Flex
        align="center"
        justify="space-between"
        gap={8}
        wrap="wrap"
        style={{
          padding: '12px 20px',
          borderTop: `1px solid ${token.colorSplit}`,
        }}
      >
        <Button
          loading={testing}
          disabled={!selectedScope || !username.trim() || (!secret.trim() && !isEditing)}
          onClick={() => void handleTest()}
        >
          {t.settings.credTestConnBtn}
        </Button>

        <Space size={8}>
          <Button disabled={saving} onClick={onClose}>
            {t.settings.cancelBtn}
          </Button>
          <Button
            type="primary"
            loading={saving}
            disabled={!selectedScope || !username.trim() || (!secret.trim() && !isEditing)}
            onClick={() => void handleSave()}
          >
            {primaryBtnText}
          </Button>
        </Space>
      </Flex>
    </Modal>
  )
}
