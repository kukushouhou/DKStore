import { useMemo, useState } from 'react'
import {
  Button,
  Col,
  Flex,
  Grid,
  Input,
  Modal,
  Radio,
  Row,
  Segmented,
  Select,
  Tag,
  Typography,
  message,
  theme,
} from 'antd'
import { useQueryClient } from '@tanstack/react-query'
import {
  api,
  showApiError,
  type LocalMeta,
  type ReminderPolicyMode,
  type SaveMetaItem,
  type SavePolicyItem,
} from '../api/client'
import { useI18n } from '../i18n'
import AppIconAvatar from './AppIconAvatar'
import LockableVersionBar from './LockableVersionBar'
import {
  defaultSchemeForPort,
  effectiveHostAddress,
  pickUserTagColor,
  type MetaModalContext,
  type MetaScopeOption,
} from './metaUtils'
import { parseNumericSegs } from './versionUtils'

interface ContainerMetaModalProps {
  open: boolean
  context: MetaModalContext | null
  allTags?: string[]
  onClose: () => void
  onSaved?: () => void
}

interface DraftMeta {
  alias: string
  tags: string[]
  accessMode: 'auto' | 'custom' | 'none'
  scheme: 'http' | 'https'
  fixedPort: string
  customUrl: string
  note: string
  policyMode: ReminderPolicyMode
  lockDepth: number
}

function resolveInitialLockDepth(segs: string[], savedPrefix?: string): number {
  const clean = (savedPrefix || '').trim().replace(/^v/i, '')
  if (!clean) return Math.min(2, Math.max(1, segs.length - 1))
  const prefParts = clean.split('.').filter(Boolean)
  if (prefParts.length >= 1) {
    if (segs.length >= 2) {
      return Math.min(Math.max(1, prefParts.length), Math.max(1, segs.length - 1))
    }
    return prefParts.length
  }
  return 1
}

function resolveScopeSegments(scope: MetaScopeOption): string[] {
  const fromVer = parseNumericSegs(scope.currentVersion)
  if (fromVer.length >= 2) return fromVer
  const pfx = (scope.initialPolicyPrefix || '').trim().replace(/^v/i, '')
  if (/^\d+(\.\d+)*$/.test(pfx)) {
    const parts = pfx.split('.')
    return [...parts, 'x']
  }
  return []
}

function buildInitialDraft(scope: MetaScopeOption): DraftMeta {
  const m: LocalMeta = scope.initialMeta ?? {}
  const firstPort = scope.ports[0]?.port
  const fixedPort =
    (m.fixedPort && scope.ports.some((p) => p.port.hostPort === m.fixedPort)
      ? m.fixedPort
      : firstPort?.hostPort) || ''
  const matchedPort = scope.ports.find((p) => p.port.hostPort === fixedPort)?.port ?? firstPort
  const defaultScheme = matchedPort
    ? defaultSchemeForPort(matchedPort.hostPort, matchedPort.containerPort)
    : 'http'
  const scheme = m.scheme === 'http' || m.scheme === 'https' ? m.scheme : defaultScheme
  const accessMode =
    m.accessMode === 'custom' || m.accessMode === 'none' ? m.accessMode : 'auto'
  const segs = resolveScopeSegments(scope)
  const rawMode = scope.initialPolicyMode ?? 'all'
  const policyMode: ReminderPolicyMode =
    rawMode === 'prefix' && segs.length < 2 ? 'all' : rawMode

  return {
    alias: m.alias ?? '',
    tags: Array.isArray(m.tags) ? [...m.tags] : [],
    accessMode,
    scheme,
    fixedPort,
    customUrl: m.customUrl ?? '',
    note: m.note ?? '',
    policyMode,
    lockDepth: resolveInitialLockDepth(segs, scope.initialPolicyPrefix),
  }
}

function computeLockedPrefixForScope(scope: MetaScopeOption, d: DraftMeta): string {
  const segs = resolveScopeSegments(scope)
  if (segs.length >= 2) {
    const safeDepth = Math.min(Math.max(1, d.lockDepth), Math.max(1, segs.length - 1))
    return segs.slice(0, safeDepth).join('.')
  }
  return (scope.initialPolicyPrefix || '').trim().replace(/^v/i, '')
}

function hasCustomDraft(d: DraftMeta, scope: MetaScopeOption): boolean {
  const firstPort = scope.ports[0]?.port
  const defScheme = firstPort
    ? defaultSchemeForPort(firstPort.hostPort, firstPort.containerPort)
    : 'http'
  const hasPortOverride =
    d.accessMode === 'auto' &&
    scope.ports.length > 0 &&
    ((d.fixedPort && d.fixedPort !== firstPort?.hostPort) || d.scheme !== defScheme)

  return Boolean(
    d.alias.trim() ||
      d.tags.length > 0 ||
      d.accessMode !== 'auto' ||
      hasPortOverride ||
      d.note.trim() ||
      (!scope.isProject && scope.canEditPolicy && d.policyMode !== 'all'),
  )
}

export default function ContainerMetaModal({
  open,
  context,
  allTags = [],
  onClose,
  onSaved,
}: ContainerMetaModalProps) {
  const screens = Grid.useBreakpoint()
  const hasAnyPolicyScope = Boolean(context?.scopes.some((s) => Boolean(s.canEditPolicy)))

  return (
    <Modal
      open={open && Boolean(context)}
      onCancel={onClose}
      footer={null}
      width={hasAnyPolicyScope ? (screens.md ? 820 : '95vw') : 500}
      style={{ maxWidth: '94vw' }}
      destroyOnHidden
      closable={false}
      title={null}
      styles={{ body: { paddingTop: 4 } }}
    >
      {open && context && (
        <ContainerMetaModalBody
          key={`${context.defaultScopeId}::${context.scopes.map((s) => `${s.scopeId}:${s.initialPolicyMode ?? ''}:${s.initialPolicyPrefix ?? ''}`).join('|')}`}
          context={context}
          allTags={allTags}
          hasAnyPolicyScope={hasAnyPolicyScope}
          onClose={onClose}
          onSaved={onSaved}
        />
      )}
    </Modal>
  )
}

function ContainerMetaModalBody({
  context,
  allTags,
  hasAnyPolicyScope,
  onClose,
  onSaved,
}: {
  context: MetaModalContext
  allTags: string[]
  hasAnyPolicyScope: boolean
  onClose: () => void
  onSaved?: () => void
}) {
  const { token } = theme.useToken()
  const screens = Grid.useBreakpoint()
  const { locale, t } = useI18n()
  const qc = useQueryClient()

  const [scopeId, setScopeId] = useState<string>(context.defaultScopeId)
  const [submitting, setSubmitting] = useState(false)
  const [drafts, setDrafts] = useState<Record<string, DraftMeta>>(() => {
    const map: Record<string, DraftMeta> = {}
    for (const sc of context.scopes) {
      map[sc.scopeId] = buildInitialDraft(sc)
    }
    return map
  })

  const activeScope = useMemo(
    () => context.scopes.find((s) => s.scopeId === scopeId) ?? context.scopes[0],
    [context.scopes, scopeId],
  )
  const activeDraft = drafts[activeScope.scopeId] ?? buildInitialDraft(activeScope)
  const hostAddr = effectiveHostAddress(context.hostAddress)

  const updateActiveDraft = (patch: Partial<DraftMeta>) => {
    setDrafts((prev) => ({
      ...prev,
      [activeScope.scopeId]: {
        ...(prev[activeScope.scopeId] ?? buildInitialDraft(activeScope)),
        ...patch,
      },
    }))
  }

  const editableChildScopes = useMemo(
    () => context.scopes.filter((sc) => !sc.isProject && Boolean(sc.canEditPolicy && sc.serviceKey)),
    [context.scopes],
  )

  const setAllChildrenPolicyMode = (mode: ReminderPolicyMode) => {
    setDrafts((prev) => {
      const next = { ...prev }
      for (const sc of editableChildScopes) {
        const cur = next[sc.scopeId] ?? buildInitialDraft(sc)
        next[sc.scopeId] = { ...cur, policyMode: mode }
      }
      return next
    })
  }

  const tagOptions = useMemo(() => {
    const set = new Set<string>(allTags)
    for (const d of Object.values(drafts)) {
      for (const tg of d.tags) {
        if (tg.trim()) set.add(tg.trim())
      }
    }
    return Array.from(set).map((v) => ({ label: v, value: v }))
  }, [allTags, drafts])

  const handleSave = async () => {
    setSubmitting(true)
    try {
      const payload: SaveMetaItem[] = context.scopes.map((sc) => {
        const d = drafts[sc.scopeId] ?? buildInitialDraft(sc)
        const firstPort = sc.ports[0]?.port
        const matchedPort =
          sc.ports.find((p) => p.port.hostPort === d.fixedPort)?.port ?? firstPort
        const defScheme = matchedPort
          ? defaultSchemeForPort(matchedPort.hostPort, matchedPort.containerPort)
          : 'http'

        const keepPort =
          d.accessMode === 'auto' &&
          sc.ports.length > 0 &&
          d.fixedPort &&
          d.fixedPort !== firstPort?.hostPort
            ? d.fixedPort
            : ''
        const keepScheme =
          d.accessMode === 'auto' && sc.ports.length > 0 && d.scheme !== defScheme ? d.scheme : ''

        return {
          targetKey: sc.targetKey,
          hostId: context.hostId,
          meta: {
            alias: d.alias.trim(),
            tags: d.tags.map((x) => x.trim()).filter(Boolean),
            accessMode: d.accessMode,
            scheme: keepScheme,
            fixedPort: keepPort,
            customUrl: d.accessMode === 'custom' ? d.customUrl.trim() : '',
            note: d.note.trim(),
          },
        }
      })

      const policyPayload: SavePolicyItem[] = []
      for (const sc of editableChildScopes) {
        const d = drafts[sc.scopeId] ?? buildInitialDraft(sc)
        const lockedPfx = d.policyMode === 'prefix' ? computeLockedPrefixForScope(sc, d) : ''
        const effMode: ReminderPolicyMode =
          d.policyMode === 'prefix' && !lockedPfx ? 'all' : d.policyMode
        const initMode: ReminderPolicyMode = sc.initialPolicyMode ?? 'all'
        const initPfx = (sc.initialPolicyPrefix || '').trim().replace(/^v/i, '')
        if (effMode !== initMode || (effMode === 'prefix' && lockedPfx !== initPfx)) {
          policyPayload.push({
            serviceKey: sc.serviceKey!,
            mode: effMode,
            prefix: effMode === 'prefix' ? lockedPfx : undefined,
          })
        }
      }

      await api.saveMeta(payload, policyPayload)
      await Promise.all([
        qc.invalidateQueries({ queryKey: ['overview'], refetchType: 'all' }),
        qc.invalidateQueries({ queryKey: ['containers-cached'], refetchType: 'all' }),
        qc.invalidateQueries({ queryKey: ['containers-fast'], refetchType: 'all' }),
        qc.invalidateQueries({ queryKey: ['containers'], refetchType: 'all' }),
      ])
      message.success(t.metaModal.savedMsg)
      onSaved?.()
      onClose()
    } catch (e) {
      showApiError(e)
    } finally {
      setSubmitting(false)
    }
  }

  const renderPolicyCard = (
    key: string,
    checked: boolean,
    titleText: string,
    descNode?: React.ReactNode,
    extraNode?: React.ReactNode,
    onSelect?: () => void,
  ) => (
    <div
      key={key}
      onClick={onSelect}
      style={{
        padding: '10px 12px',
        borderRadius: token.borderRadiusLG,
        border: `1px solid ${checked ? token.colorPrimary : token.colorBorderSecondary}`,
        background: checked ? token.colorPrimaryBg : token.colorBgContainer,
        cursor: onSelect ? 'pointer' : 'default',
        transition: 'border-color 0.15s ease, background-color 0.15s ease',
      }}
    >
      <Flex align="flex-start" gap={10}>
        <Radio
          checked={checked}
          onChange={onSelect}
          style={{ marginTop: 2, marginInlineEnd: 0 }}
        />
        <div style={{ flex: 1, minWidth: 0 }}>
          <Typography.Text
            strong
            style={{
              color: checked ? token.colorPrimary : token.colorText,
              display: 'block',
            }}
          >
            {titleText}
          </Typography.Text>
          {extraNode}
          {descNode && (
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
            >
              {descNode}
            </Typography.Text>
          )}
        </div>
      </Flex>
    </div>
  )

  const scopeSegmentedNode =
    context.scopes.length > 1 ? (
      <Segmented
        block={!screens.md || context.scopes.length > 5}
        value={activeScope.scopeId}
        onChange={(val) => setScopeId(String(val))}
        options={context.scopes.map((sc) => {
          const d = drafts[sc.scopeId] ?? buildInitialDraft(sc)
          const customized = hasCustomDraft(d, sc)
          return {
            value: sc.scopeId,
            label: (
              <Flex align="center" justify="center" gap={5}>
                <span>{sc.label}</span>
                {customized && (
                  <span
                    style={{
                      width: 6,
                      height: 6,
                      borderRadius: '50%',
                      backgroundColor: token.colorPrimary,
                      display: 'inline-block',
                      flexShrink: 0,
                    }}
                  />
                )}
              </Flex>
            ),
          }
        })}
      />
    ) : null

  const inlineHeaderScope = Boolean(screens.md && context.scopes.length > 1 && context.scopes.length <= 5)
  const activeSegs = useMemo(() => resolveScopeSegments(activeScope), [activeScope])
  const safeDepth = Math.min(Math.max(1, activeDraft.lockDepth), Math.max(1, activeSegs.length - 1))

  const renderRightPolicyPane = () => {
    if (activeScope.isProject) {
      const allNormal =
        editableChildScopes.length > 0 &&
        editableChildScopes.every((sc) => (drafts[sc.scopeId] ?? buildInitialDraft(sc)).policyMode === 'all')
      const allForever =
        editableChildScopes.length > 0 &&
        editableChildScopes.every(
          (sc) => (drafts[sc.scopeId] ?? buildInitialDraft(sc)).policyMode === 'forever',
        )

      return (
        <Flex vertical gap={8}>
          <Flex align="center" justify="space-between" gap={8}>
            <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
              {t.metaModal.policyLabel}
              {locale === 'zh-CN' ? '：' : ':'}
            </Typography.Text>
            <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
              {t.home.servicesCount.replace('{count}', String(context.scopes.length - 1))}
            </Typography.Text>
          </Flex>

          {renderPolicyCard(
            'proj-all',
            allNormal,
            t.versionPicker.policyAllTitle,
            t.metaModal.projectAllNormalDesc,
            undefined,
            () => setAllChildrenPolicyMode('all'),
          )}

          {!allNormal &&
            !allForever &&
            renderPolicyCard(
              'proj-custom',
              true,
              t.metaModal.projectPerContainerTitle,
              t.metaModal.projectPerContainerDesc,
              <Flex wrap="wrap" gap={6} style={{ marginTop: 6 }}>
                {editableChildScopes.map((sc) => {
                  const cd = drafts[sc.scopeId] ?? buildInitialDraft(sc)
                  const pfx = computeLockedPrefixForScope(sc, cd)
                  const summary =
                    cd.policyMode === 'forever'
                      ? t.metaModal.summaryForever
                      : cd.policyMode === 'prefix' && pfx
                        ? t.metaModal.summaryLocked.replace('{prefix}', pfx)
                        : t.metaModal.summaryNormal
                  return (
                    <Button
                      key={sc.scopeId}
                      size="small"
                      onClick={(e) => {
                        e.stopPropagation()
                        setScopeId(sc.scopeId)
                      }}
                      style={{ height: 'auto', padding: '2px 8px', fontSize: token.fontSizeSM }}
                    >
                      <span style={{ fontFamily: token.fontFamilyCode, fontWeight: 500 }}>
                        {sc.label}
                      </span>
                      <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                        {' · '}
                        {summary}
                      </Typography.Text>
                    </Button>
                  )
                })}
              </Flex>,
            )}

          {renderPolicyCard(
            'proj-forever',
            allForever,
            t.versionPicker.policyForeverTitle,
            t.metaModal.projectAllForeverDesc,
            undefined,
            () => setAllChildrenPolicyMode('forever'),
          )}
        </Flex>
      )
    }

    if (!activeScope.canEditPolicy) {
      return (
        <Flex vertical gap={8}>
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {t.metaModal.policyLabel}
            {locale === 'zh-CN' ? '：' : ':'}
          </Typography.Text>
          <div
            style={{
              padding: '12px 14px',
              borderRadius: token.borderRadiusLG,
              border: `1px dashed ${token.colorBorder}`,
              color: token.colorTextTertiary,
              fontSize: token.fontSizeSM,
            }}
          >
            {t.metaModal.uncomparableHint}
          </div>
        </Flex>
      )
    }

    return (
      <Flex vertical gap={8}>
        <Flex align="center" justify="space-between" gap={8} wrap="wrap">
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {t.metaModal.policyLabel}
            {locale === 'zh-CN' ? '：' : ':'}
          </Typography.Text>
          {activeScope.currentVersion && (
            <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
              {t.metaModal.currentVerPrefix}{' '}
              <Typography.Text code>{activeScope.currentVersion}</Typography.Text>
            </Typography.Text>
          )}
        </Flex>

        {renderPolicyCard(
          'all',
          activeDraft.policyMode === 'all',
          t.versionPicker.policyAllTitle,
          t.versionPicker.policyAllDesc,
          undefined,
          () => updateActiveDraft({ policyMode: 'all' }),
        )}

        {activeSegs.length >= 2 &&
          renderPolicyCard(
            'prefix',
            activeDraft.policyMode === 'prefix',
            t.versionPicker.policyPrefixTitle,
            undefined,
            <LockableVersionBar
              segments={activeSegs}
              depth={safeDepth}
              active={activeDraft.policyMode === 'prefix'}
              onDepthChange={(d) => updateActiveDraft({ policyMode: 'prefix', lockDepth: d })}
            />,
            () => updateActiveDraft({ policyMode: 'prefix' }),
          )}

        {renderPolicyCard(
          'forever',
          activeDraft.policyMode === 'forever',
          t.versionPicker.policyForeverTitle,
          t.ignoreModal.muteForeverDesc,
          undefined,
          () => updateActiveDraft({ policyMode: 'forever' }),
        )}
      </Flex>
    )
  }

  return (
    <Flex vertical gap={16}>
      {/* 顶栏 */}
      <Flex
        wrap="wrap"
        align="center"
        justify="space-between"
        gap={12}
        style={{
          paddingBottom: 12,
          borderBottom: `1px solid ${token.colorSplit}`,
        }}
      >
        <Flex align="center" gap={12} style={{ minWidth: 0, flex: 1 }}>
          <AppIconAvatar
            name={activeDraft.alias.trim() || activeScope.rawName}
            fallbackColorSeed={activeScope.rawName}
            iconUrl={activeScope.iconUrl}
            size={38}
          />
          <div style={{ minWidth: 0, flex: 1 }}>
            <Typography.Title level={5} style={{ margin: 0 }}>
              {t.metaModal.title}
            </Typography.Title>
            <Typography.Text
              type="secondary"
              ellipsis
              style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
            >
              {context.hostName} ·{' '}
              <span style={{ fontFamily: token.fontFamilyCode }}>{activeScope.rawName}</span>
            </Typography.Text>
          </div>
        </Flex>

        {inlineHeaderScope && scopeSegmentedNode}
      </Flex>

      {/* 多容器范围切换（移动端或容器较多时独立成行） */}
      {scopeSegmentedNode && !inlineHeaderScope && (
        <div style={{ overflowX: 'auto' }}>{scopeSegmentedNode}</div>
      )}

      {/* 桌面端宽屏双栏主体：左栏原有基础信息，右栏三项更新提醒设置 */}
      <Row gutter={[20, 16]} align="stretch">
        <Col xs={24} md={hasAnyPolicyScope ? 13 : 24}>
          <Flex vertical gap={14}>
            {/* 备注名 & 标签 */}
            <Row gutter={12}>
              <Col xs={24} sm={11}>
                <Typography.Text
                  strong
                  style={{ fontSize: token.fontSizeSM, display: 'block', marginBottom: 6 }}
                >
                  {t.metaModal.aliasLabel}
                </Typography.Text>
                <Input
                  allowClear
                  value={activeDraft.alias}
                  placeholder={activeScope.rawName}
                  onChange={(e) => updateActiveDraft({ alias: e.target.value })}
                />
              </Col>
              <Col xs={24} sm={13} style={{ marginTop: 0 }}>
                <Typography.Text
                  strong
                  style={{ fontSize: token.fontSizeSM, display: 'block', marginBottom: 6 }}
                >
                  {t.metaModal.tagsLabel}
                </Typography.Text>
                <Select
                  mode="tags"
                  style={{ width: '100%' }}
                  value={activeDraft.tags}
                  placeholder={t.metaModal.tagsPlaceholder}
                  tokenSeparators={[',', '，']}
                  options={tagOptions}
                  onChange={(vals) => updateActiveDraft({ tags: vals })}
                  tagRender={({ label, value, closable, onClose: onTagClose }) => (
                    <Tag
                      variant="filled"
                      color={pickUserTagColor(String(value))}
                      closable={closable}
                      onClose={onTagClose}
                      style={{ marginInlineEnd: 4 }}
                    >
                      {label}
                    </Tag>
                  )}
                />
              </Col>
            </Row>

            {/* 访问入口 */}
            <div>
              <Flex align="center" justify="space-between" gap={8} style={{ marginBottom: 8 }}>
                <Typography.Text strong style={{ fontSize: token.fontSizeSM }}>
                  {t.metaModal.accessLabel}
                </Typography.Text>
                <Segmented
                  size="small"
                  value={activeDraft.accessMode}
                  onChange={(v) =>
                    updateActiveDraft({ accessMode: v as 'auto' | 'custom' | 'none' })
                  }
                  options={[
                    { label: t.metaModal.modeAuto, value: 'auto' },
                    { label: t.metaModal.modeCustom, value: 'custom' },
                    { label: t.metaModal.modeNone, value: 'none' },
                  ]}
                />
              </Flex>

              {activeDraft.accessMode === 'auto' &&
                (activeScope.ports.length > 0 ? (
                  <Flex gap={8}>
                    <Select
                      value={activeDraft.scheme}
                      onChange={(val) => updateActiveDraft({ scheme: val })}
                      style={{ width: 108, fontFamily: token.fontFamilyCode }}
                      options={[
                        { label: 'http://', value: 'http' },
                        { label: 'https://', value: 'https' },
                      ]}
                    />
                    <Select
                      value={activeDraft.fixedPort || activeScope.ports[0].port.hostPort}
                      onChange={(portVal) => {
                        const found = activeScope.ports.find((p) => p.port.hostPort === portVal)
                        const nextScheme = found
                          ? defaultSchemeForPort(found.port.hostPort, found.port.containerPort)
                          : activeDraft.scheme
                        updateActiveDraft({ fixedPort: portVal, scheme: nextScheme })
                      }}
                      style={{ flex: 1, fontFamily: token.fontFamilyCode }}
                      options={activeScope.ports.map((item) => {
                        const suffix = activeScope.isProject
                          ? `(${item.ownerName})`
                          : item.port.containerPort
                            ? `(${t.metaModal.containerPortHint.replace('{port}', item.port.containerPort)})`
                            : ''
                        return {
                          value: item.port.hostPort,
                          label: `${hostAddr}:${item.port.hostPort}${suffix ? ` ${suffix}` : ''}`,
                        }
                      })}
                    />
                  </Flex>
                ) : (
                  <div
                    style={{
                      height: 32,
                      paddingInline: 12,
                      borderRadius: token.borderRadius,
                      border: `1px dashed ${token.colorBorder}`,
                      display: 'flex',
                      alignItems: 'center',
                      color: token.colorTextTertiary,
                      fontSize: token.fontSizeSM,
                    }}
                  >
                    {t.metaModal.noMappedPorts}
                  </div>
                ))}

              {activeDraft.accessMode === 'custom' && (
                <Input
                  allowClear
                  value={activeDraft.customUrl}
                  placeholder={t.metaModal.customUrlPlaceholder}
                  onChange={(e) => updateActiveDraft({ customUrl: e.target.value })}
                  style={{ fontFamily: token.fontFamilyCode }}
                />
              )}
            </div>

            {/* 备注 */}
            <div>
              <Typography.Text
                strong
                style={{ fontSize: token.fontSizeSM, display: 'block', marginBottom: 6 }}
              >
                {t.metaModal.noteLabel}
              </Typography.Text>
              <Input.TextArea
                rows={3}
                value={activeDraft.note}
                onChange={(e) => updateActiveDraft({ note: e.target.value })}
              />
            </div>
          </Flex>
        </Col>

        {hasAnyPolicyScope && (
          <Col
            xs={24}
            md={11}
            style={{
              borderLeft: screens.md ? `1px solid ${token.colorSplit}` : 'none',
              borderTop: !screens.md ? `1px solid ${token.colorSplit}` : 'none',
              paddingLeft: screens.md ? 20 : 10,
              paddingTop: !screens.md ? 14 : 0,
            }}
          >
            {renderRightPolicyPane()}
          </Col>
        )}
      </Row>

      {/* 底栏按钮 */}
      <Flex
        justify="flex-end"
        gap={8}
        style={{
          paddingTop: 12,
          borderTop: `1px solid ${token.colorSplit}`,
        }}
      >
        <Button onClick={onClose}>{t.metaModal.cancel}</Button>
        <Button type="primary" loading={submitting} onClick={handleSave}>
          {t.metaModal.save}
        </Button>
      </Flex>
    </Flex>
  )
}
