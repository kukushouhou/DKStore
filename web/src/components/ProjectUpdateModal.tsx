import { useEffect, useMemo, useState } from 'react'
import {
  Alert,
  Badge,
  Button,
  Checkbox,
  ConfigProvider,
  Flex,
  Grid,
  Modal,
  Segmented,
  Space,
  Spin,
  Tag,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowRightOutlined, DownOutlined } from '@ant-design/icons'
import {
  ApiError,
  api,
  showApiError,
  type AppCardItem,
  type ServiceItem,
  type SuggestedComposeDir,
} from '../api/client'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'
import { detectComposeOverwriteRisks } from './composeGuard'
import ComposeSaveLocationBar, { type ComposeSaveMode } from './ComposeSaveLocationBar'
import ConfigVisualEditor from './ConfigVisualEditor'
import {
  parseComposeServices,
  parseDotEnvText,
  patchComposeServiceInYaml,
  resolveComposeServiceImages,
} from './configSync'
import DeleteAppModal from './DeleteAppModal'
import RegistryCredentialModal from './RegistryCredentialModal'
import SameVersionHelpIcon from './SameVersionHelpIcon'
import StoppedUpdateModal from './StoppedUpdateModal'
import { ServiceRoleTag } from './VersionCompareGrid'
import VersionPickerModal, { type VersionPickSelection } from './VersionPickerModal'
import { sanitizeIgnoreTargetTag } from './versionUtils'

interface ProjectUpdateModalProps {
  open: boolean
  app: AppCardItem
  initialTab?: 'direct' | 'yaml'
  onClose: () => void
  onUpdated: () => void
}

function isServiceUpdatable(svc: ServiceItem): boolean {
  return (svc.kind === 'digest_update' || svc.kind === 'version_update') && !svc.ignored
}

function isServiceCaution(svc: ServiceItem): boolean {
  return Boolean(
    svc.category === 'caution' ||
      svc.isDatabase ||
      svc.databaseName ||
      svc.roleKind === 'database' ||
      svc.roleKind === 'mq' ||
      svc.roleKind === 'middleware',
  )
}

export default function ProjectUpdateModal(props: ProjectUpdateModalProps) {
  const screens = Grid.useBreakpoint()
  const [activeTabState, setActiveTabState] = useState<{
    key: string
    tab: 'direct' | 'yaml'
  }>({ key: '', tab: props.initialTab ?? 'direct' })
  const bodyKey = `${props.app.key}::${props.initialTab ?? 'direct'}`
  const effectiveOuterTab =
    activeTabState.key === bodyKey ? activeTabState.tab : (props.initialTab ?? 'direct')

  const handleClose = () => {
    setActiveTabState({ key: '', tab: props.initialTab ?? 'direct' })
    props.onClose()
  }

  return (
    <Modal
      open={props.open}
      onCancel={handleClose}
      footer={null}
      width={
        effectiveOuterTab === 'yaml'
          ? screens.md
            ? 'min(1180px, 94vw)'
            : '96vw'
          : screens.md
            ? 860
            : '95vw'
      }
      style={{ maxWidth: '96vw' }}
      destroyOnHidden
      closable={false}
      title={null}
      styles={{ body: { paddingTop: 4, paddingInline: screens.md ? undefined : 12 } }}
    >
      {props.open && (
        <ProjectUpdateModalBody
          key={bodyKey}
          {...props}
          onClose={handleClose}
          onTabChange={(next) => setActiveTabState({ key: bodyKey, tab: next })}
        />
      )}
    </Modal>
  )
}

function ProjectUpdateModalBody({
  app,
  initialTab = 'direct',
  onTabChange,
  onClose,
  onUpdated,
}: ProjectUpdateModalProps & { onTabChange?: (next: 'direct' | 'yaml') => void }) {
  const { token } = theme.useToken()
  const { locale, t } = useI18n()
  const qc = useQueryClient()
  const upsertUpdateJob = useUIStore((s) => s.upsertUpdateJob)
  const regCredsQuery = useQuery({
    queryKey: ['regCreds'],
    queryFn: api.listRegCreds,
    staleTime: 30000,
  })

  const services = useMemo(
    () => (app.allServices && app.allServices.length > 0 ? app.allServices : app.services),
    [app.allServices, app.services],
  )
  const totalCount = app.totalServiceCount ?? services.length
  const projectTitle = app.projectName || app.appName || app.name

  const [tab, setTabInner] = useState<'direct' | 'yaml'>(initialTab)
  const setTab = (next: 'direct' | 'yaml') => {
    setTabInner(next)
    onTabChange?.(next)
  }
  const [checkedKeys, setCheckedKeys] = useState<Set<string>>(() => {
    const initSet = new Set<string>()
    for (const s of services) {
      if (isServiceUpdatable(s) && !isServiceCaution(s)) {
        initSet.add(s.key)
      }
    }
    return initSet
  })
  const [overrides, setOverrides] = useState<Record<string, VersionPickSelection>>({})
  const [pickerSvc, setPickerSvc] = useState<ServiceItem | null>(null)
  const [submittingDirect, setSubmittingDirect] = useState(false)
  const [skippingSvcKey, setSkippingSvcKey] = useState('')

  // YAML 编辑状态
  const [yamlLoaded, setYamlLoaded] = useState(false)
  const [yamlEditable, setYamlEditable] = useState(true)
  const [yamlReason, setYamlReason] = useState('')
  const [origYaml, setOrigYaml] = useState('')
  const [yamlText, setYamlText] = useState('')
  const [origEnvText, setOrigEnvText] = useState('')
  const [envText, setEnvText] = useState('')
  const [envPath, setEnvPath] = useState('')
  const [pendingAuthCtx, setPendingAuthCtx] = useState<{
    image: string
    hasSavedCred?: boolean
    opts?: {
      confirmRemoveServices?: boolean
      deleteRemovedImages?: boolean
      deleteRemovedFileIds?: string[]
    }
  } | null>(null)
  const [yamlComposePath, setYamlComposePath] = useState('')
  const [yamlProjectName, setYamlProjectName] = useState('')
  const [yamlHostName, setYamlHostName] = useState('')
  const [yamlPathMissing, setYamlPathMissing] = useState(false)
  const [yamlPathReadOnly, setYamlPathReadOnly] = useState(false)
  const [yamlOrigWritable, setYamlOrigWritable] = useState(true)
  const [yamlSuggestedDirs, setYamlSuggestedDirs] = useState<SuggestedComposeDir[]>([])
  const [yamlSaveMode, setYamlSaveMode] = useState<ComposeSaveMode>('orig')
  const [yamlPickedNewFile, setYamlPickedNewFile] = useState('')
  const [effectiveOrigServices, setEffectiveOrigServices] = useState<string[]>([])
  const [extraFileServices, setExtraFileServices] = useState<string[]>([])
  const [submittingYaml, setSubmittingYaml] = useState(false)
  const [pendingRemovalConfirm, setPendingRemovalConfirm] = useState<{
    removedServices: string[]
    addedServices: string[]
  } | null>(null)
  const [stoppedModal, setStoppedModal] = useState<{
    mode: 'direct' | 'yaml'
    title: string
    description: string
    partial: boolean
    yamlOpts?: {
      confirmRemoveServices?: boolean
      deleteRemovedImages?: boolean
      deleteRemovedFileIds?: string[]
    }
  } | null>(null)
  const [stoppedChoiceLoading, setStoppedChoiceLoading] = useState<'keep' | 'start' | null>(null)
  const [editorHasBlockers, setEditorHasBlockers] = useState(false)
  const [editorBlockerSummary, setEditorBlockerSummary] = useState('')

  const loadingYaml = tab === 'yaml' && !yamlLoaded

  useEffect(() => {
    if (tab !== 'yaml' || yamlLoaded) return
    let cancelled = false
    ;(async () => {
      try {
        const res = await api.getAppCompose(app.key)
        if (cancelled) return
        setYamlEditable(res.editable)
        setYamlReason(res.reason || '')
        setOrigYaml(res.content || '')
        setYamlText(res.content || '')
        setOrigEnvText(res.envContent || '')
        setEnvText(res.envContent || '')
        setEnvPath(res.envPath || '')
        setYamlComposePath(res.composePath || '')
        setYamlProjectName(res.projectName || app.projectName || app.name)
        setYamlHostName(res.hostName || app.hostName)
        const pMissing = Boolean(res.pathMissing)
        const pReadOnly = Boolean(res.pathReadOnly)
        const oWritable = res.origWritable !== false && Boolean(res.composePath)
        setYamlPathMissing(pMissing)
        setYamlPathReadOnly(pReadOnly)
        setYamlOrigWritable(oWritable)
        setYamlSuggestedDirs(res.suggestedDirs ?? [])
        setYamlSaveMode((pMissing || pReadOnly) && !oWritable ? 'new' : 'orig')
        setEffectiveOrigServices(res.effectiveServices ?? [])
        setExtraFileServices(res.extraFileServices ?? [])
        setYamlLoaded(true)
      } catch (e) {
        if (!cancelled) {
          setYamlEditable(false)
          setYamlReason((e as Error).message)
          setYamlLoaded(true)
        }
      }
    })()
    return () => {
      cancelled = true
    }
  }, [tab, yamlLoaded, app.key, app.projectName, app.hostName, app.name])

  const updatableServices = useMemo(
    () => services.filter((s) => isServiceUpdatable(s)),
    [services],
  )

  const toggleService = (key: string) => {
    setCheckedKeys((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const selectAllUpdatable = () => {
    setCheckedKeys(new Set(updatableServices.map((s) => s.key)))
  }

  const handleSkipServiceVersion = async (svc: ServiceItem) => {
    if (skippingSvcKey) return
    const rawVer = svc.rawTargetVersion || svc.targetVersion || ''
    const targetTag = sanitizeIgnoreTargetTag(rawVer, svc.currentVersion, [
      t.home.unknownCurrent,
      t.home.newImageDetected,
    ])
    setSkippingSvcKey(svc.key)
    try {
      await api.setIgnore({
        serviceKeys: [svc.key],
        mode: 'this_version',
        targetTag,
        targetDigest: svc.targetDigest,
      })
      setCheckedKeys((prev) => {
        const next = new Set(prev)
        next.delete(svc.key)
        return next
      })
      message.success(
        targetTag
          ? t.home.skippedThisVerMsg.replace('{ver}', targetTag)
          : t.home.skippedGenericMsg,
      )
      onUpdated()
    } catch (e) {
      showApiError(e)
    } finally {
      setSkippingSvcKey('')
    }
  }

  const isSvcStopped = (svc: ServiceItem): boolean =>
    Boolean(svc.state && svc.state.trim() && svc.state !== 'running')

  const joinNames = (list: ServiceItem[]): string =>
    list.map((s) => s.name).join(locale === 'zh-CN' ? '、' : ', ')

  const doDirectSubmit = async (startStopped?: boolean) => {
    const selected = updatableServices.filter((s) => checkedKeys.has(s.key))
    if (selected.length === 0) return
    setSubmittingDirect(true)
    if (startStopped !== undefined) {
      setStoppedChoiceLoading(startStopped ? 'start' : 'keep')
    }
    try {
      const res = await api.startUpdates({
        items: selected.map((s) => {
          const ov = overrides[s.key]
          const stopped = isSvcStopped(s)
          return {
            serviceKey: s.key,
            targetTag: ov?.targetTag,
            policyMode: ov?.policyMode,
            policyPrefix: ov?.policyPrefix,
            skipTargetTag: ov?.skipTargetTag,
            startAfter: stopped && startStopped !== undefined ? startStopped : undefined,
          }
        }),
      })
      if (res.items) {
        for (const job of res.items) {
          upsertUpdateJob(job)
        }
      }
      message.info(t.home.updating)
      setStoppedModal(null)
      onUpdated()
      onClose()
    } catch (e) {
      showApiError(e)
    } finally {
      setSubmittingDirect(false)
      setStoppedChoiceLoading(null)
    }
  }

  const handleDirectSubmit = () => {
    const selected = updatableServices.filter((s) => checkedKeys.has(s.key))
    if (selected.length === 0) return
    const stoppedSel = selected.filter(isSvcStopped)
    if (stoppedSel.length === 0) {
      void doDirectSubmit()
      return
    }
    const allSelStopped = stoppedSel.length === selected.length
    const names = joinNames(stoppedSel)
    setStoppedModal({
      mode: 'direct',
      title: allSelStopped
        ? t.lifecycle.stoppedSelectedAllTitle
        : t.lifecycle.stoppedSelectedPartTitle,
      description: (allSelStopped
        ? t.lifecycle.stoppedSelectedAllDesc
        : t.lifecycle.stoppedSelectedPartDesc
      ).replace('{names}', names),
      partial: !allSelStopped,
    })
  }

  const origYamlConfigs = useMemo(() => parseComposeServices(origYaml), [origYaml])
  const curYamlConfigs = useMemo(() => parseComposeServices(yamlText), [yamlText])

  const overwriteRisks = useMemo(
    () =>
      detectComposeOverwriteRisks(origYaml, yamlText, {
        effectiveOrigServices,
        extraFileServices,
      }),
    [effectiveOrigServices, extraFileServices, origYaml, yamlText],
  )

  const needYamlSaveChoice = yamlPathMissing || yamlPathReadOnly
  const effectiveYamlTargetFile = needYamlSaveChoice
    ? yamlSaveMode === 'orig'
      ? yamlOrigWritable
        ? yamlComposePath
        : ''
      : yamlPickedNewFile
    : ''
  const composeBaseDir = useMemo(() => {
    const targetFile = effectiveYamlTargetFile || yamlComposePath
    if (!targetFile) return ''
    const idx = targetFile.lastIndexOf('/')
    return idx > 0 ? targetFile.slice(0, idx) : ''
  }, [effectiveYamlTargetFile, yamlComposePath])

  const effectiveEnvPath = useMemo(() => {
    const isRelocatingNew = needYamlSaveChoice && yamlSaveMode === 'new' && Boolean(yamlPickedNewFile)
    const origComposeDir = yamlComposePath.includes('/')
      ? yamlComposePath.slice(0, yamlComposePath.lastIndexOf('/'))
      : ''
    const trimmedEnvPath = envPath.trim()
    if (
      isRelocatingNew &&
      composeBaseDir &&
      (!trimmedEnvPath || (origComposeDir && trimmedEnvPath === `${origComposeDir}/.env`))
    ) {
      return `${composeBaseDir}/.env`
    }
    return trimmedEnvPath || (composeBaseDir ? `${composeBaseDir}/.env` : '')
  }, [needYamlSaveChoice, yamlSaveMode, yamlPickedNewFile, yamlComposePath, envPath, composeBaseDir])

  const submitComposeWithOptions = async (opts?: {
    confirmRemoveServices?: boolean
    deleteRemovedImages?: boolean
    deleteRemovedFileIds?: string[]
    startAfter?: boolean
  }) => {
    const shouldSendEnv = envText !== origEnvText || envText.trim() !== ''
    const finalEnvPath = effectiveEnvPath || undefined
    const res = await api.updateAppCompose({
      appKey: app.key,
      content: yamlText,
      targetComposePath: needYamlSaveChoice ? effectiveYamlTargetFile || undefined : undefined,
      envPath: shouldSendEnv ? finalEnvPath : undefined,
      envContent: shouldSendEnv ? envText : undefined,
      confirmRemoveServices: opts?.confirmRemoveServices,
      deleteRemovedImages: opts?.deleteRemovedImages,
      deleteRemovedFileIds: opts?.deleteRemovedFileIds,
      startAfter: opts?.startAfter,
    })
    if (res.job) {
      upsertUpdateJob(res.job)
    }
    if (res.items) {
      for (const job of res.items) {
        upsertUpdateJob(job)
      }
    }
    message.success(t.projectUpdate.yamlUpdateStarted)
    setStoppedModal(null)
    onUpdated()
    onClose()
  }

  const executeYamlWithOptionalPrompt = async (opts?: {
    confirmRemoveServices?: boolean
    deleteRemovedImages?: boolean
    deleteRemovedFileIds?: string[]
  }) => {
    if (submittingYaml) return
    setSubmittingYaml(true)
    const targetImages = resolveComposeServiceImages(yamlText, parseDotEnvText(envText))
    if (app.hostId && targetImages.length > 0) {
      try {
        const authCheck = await api.checkImagesAuth(app.hostId, targetImages)
        const missingAuth = (authCheck.items ?? []).find((it) => it.authRequired)
        if (missingAuth) {
          setSubmittingYaml(false)
          setPendingAuthCtx({
            image: missingAuth.image,
            hasSavedCred: Boolean(missingAuth.hasSavedCred),
            opts,
          })
          return
        }
      } catch {
        // ignore precheck network error
      }
    }
    const removedSet = new Set(overwriteRisks.missingServices)
    const keptServices = services.filter((s) => !removedSet.has(s.name))
    const stoppedAll = keptServices.filter(isSvcStopped)
    if (stoppedAll.length > 0) {
      setSubmittingYaml(false)
      const allStopped = stoppedAll.length === keptServices.length
      const names = joinNames(stoppedAll)
      setStoppedModal({
        mode: 'yaml',
        title: allStopped ? t.lifecycle.stoppedProjectAllTitle : t.lifecycle.stoppedProjectPartTitle,
        description: allStopped
          ? t.lifecycle.stoppedProjectAllDesc.replace('{name}', projectTitle)
          : t.lifecycle.stoppedProjectPartDesc
              .replace('{name}', projectTitle)
              .replace('{names}', names),
        partial: !allStopped,
        yamlOpts: opts,
      })
      return
    }
    try {
      await submitComposeWithOptions(opts)
    } catch (e) {
      if (e instanceof ApiError && e.code === 'compose_services_removed' && e.removedServices?.length) {
        setPendingRemovalConfirm({
          removedServices: e.removedServices,
          addedServices: e.addedServices ?? [],
        })
        return
      }
      showApiError(e)
    } finally {
      setSubmittingYaml(false)
    }
  }

  const handleYamlSubmit = async () => {
    if (!yamlText.trim()) {
      message.warning(t.projectUpdate.yamlEmptyError)
      return
    }
    if (overwriteRisks.missingServices.length > 0) {
      setPendingRemovalConfirm({
        removedServices: overwriteRisks.missingServices,
        addedServices: overwriteRisks.addedServices,
      })
      return
    }
    await executeYamlWithOptionalPrompt()
  }

  const roleBadgeForService = (svc: ServiceItem) => (
    <ServiceRoleTag service={svc} includeDbName />
  )

  return (
    <>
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
          <div>
            <Typography.Title level={5} style={{ margin: 0 }}>
              {t.projectUpdate.title.replace('{name}', projectTitle)}
            </Typography.Title>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
            >
              {t.projectUpdate.subtitle
                .replace('{host}', app.hostName)
                .replace('{total}', String(totalCount))}
            </Typography.Text>
          </div>

          {(app.composeEditable || tab === 'yaml') && totalCount >= 2 && (
            <Segmented
              value={tab}
              onChange={(val) => setTab(val as 'direct' | 'yaml')}
              options={[
                { label: t.projectUpdate.tabDirect, value: 'direct' },
                { label: t.projectUpdate.tabYaml, value: 'yaml' },
              ]}
            />
          )}
        </Flex>

        {tab === 'direct' ? (
          <Flex vertical gap={14}>
            {/* 顶部自然提示框 */}
            <Alert
              type="warning"
              showIcon
              title={
                <Typography.Text style={{ fontSize: token.fontSizeSM }}>
                  <strong>{t.projectUpdate.tipPrefix}</strong>
                  {t.projectUpdate.tipDirectBody}
                  {app.composeEditable ? (
                    <>
                      {t.projectUpdate.tipYamlSuffixBefore}
                      <Typography.Link
                        onClick={() => setTab('yaml')}
                        style={{ fontSize: token.fontSizeSM, marginInline: 2 }}
                      >
                        {t.projectUpdate.tipYamlLink}
                      </Typography.Link>
                      {t.projectUpdate.tipYamlSuffixAfter}
                    </>
                  ) : (
                    t.projectUpdate.tipNoYamlEnd
                  )}
                </Typography.Text>
              }
            />

            {/* 项目内全部容器列表 */}
            <Flex vertical gap={10}>
              {services.map((svc) => {
                const updatable = isServiceUpdatable(svc)
                const caution = isServiceCaution(svc)
                const checked = checkedKeys.has(svc.key)
                const ov = overrides[svc.key]
                const displayTgt =
                  ov?.targetTag || svc.targetVersion || t.home.newImageDetected
                const displayCur = svc.currentVersion || t.home.unknownCurrent
                const extLink = svc.links.releases || svc.links.repo

                if (!updatable) {
                  const svcPolicyMode =
                    svc.policyMode ??
                    (svc.ignoreMode === 'forever'
                      ? 'forever'
                      : svc.ignorePrefix
                        ? 'prefix'
                        : 'all')
                  const svcIgnoredCount =
                    svc.ignoredCount ??
                    (svc.ignoreMode === 'this_version' && svc.ignored ? 1 : 0)

                  return (
                    <Flex
                      key={svc.key}
                      align="center"
                      justify="space-between"
                      gap={12}
                      style={{
                        padding: '10px 14px',
                        borderRadius: token.borderRadiusLG,
                        border: `1px solid ${token.colorBorderSecondary}`,
                        background: token.colorFillAlter,
                        opacity: 0.72,
                      }}
                    >
                      <Space size={10} align="center">
                        <Checkbox disabled />
                        <Typography.Text strong>{svc.name}</Typography.Text>
                        {svc.state && svc.state !== 'running' && (
                          <Tag
                            variant="filled"
                            style={{
                              margin: 0,
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: 5,
                            }}
                          >
                            <Badge status="default" />
                            <span>{t.home.tagNotRunning}</span>
                          </Tag>
                        )}
                        {svc.currentVersion && (
                          <Tag style={{ margin: 0, fontFamily: token.fontFamilyCode }}>
                            {svc.currentVersion}
                          </Tag>
                        )}
                      </Space>
                      {svcPolicyMode === 'forever' ? (
                        <Tag color="default" variant="filled" style={{ margin: 0 }}>
                          {t.home.pausedReminderStatus}
                        </Tag>
                      ) : svc.kind === 'check_failed' ? (
                        <Tag color="warning" variant="filled" style={{ margin: 0 }}>
                          {t.home.checkFailedStatus}
                        </Tag>
                      ) : svc.kind === 'uncomparable' ? (
                        <Tag color="default" variant="filled" style={{ margin: 0 }}>
                          {t.projectUpdate.uncomparable}
                        </Tag>
                      ) : svcIgnoredCount > 0 ? (
                        <Typography.Link
                          onClick={() => setPickerSvc(svc)}
                          style={{ fontSize: token.fontSizeSM }}
                        >
                          {t.home.ignoredCountStatus.replace('{count}', String(svcIgnoredCount))}
                        </Typography.Link>
                      ) : svcPolicyMode === 'prefix' && svc.ignorePrefix ? (
                        <Tag color="success" variant="filled" style={{ margin: 0 }}>
                          {t.home.latestInPrefix.replace('{prefix}', svc.ignorePrefix)}
                        </Tag>
                      ) : (
                        <Tag color="success" variant="filled" style={{ margin: 0 }}>
                          {t.projectUpdate.upToDate}
                        </Tag>
                      )}
                    </Flex>
                  )
                }

                return (
                  <Flex
                    key={svc.key}
                    wrap="wrap"
                    align="center"
                    justify="space-between"
                    gap={12}
                    onClick={() => toggleService(svc.key)}
                    style={{
                      padding: '11px 14px',
                      borderRadius: token.borderRadiusLG,
                      border: `1px solid ${
                        checked
                          ? caution
                            ? token.colorWarning
                            : token.colorPrimary
                          : token.colorBorderSecondary
                      }`,
                      background: checked
                        ? caution
                          ? token.colorWarningBg
                          : token.colorPrimaryBg
                        : token.colorBgContainer,
                      cursor: 'pointer',
                      transition: 'border-color 0.15s ease, background-color 0.15s ease',
                    }}
                  >
                    <Flex align="center" gap={12}>
                      <Checkbox
                        checked={checked}
                        onChange={() => toggleService(svc.key)}
                        onClick={(e) => e.stopPropagation()}
                      />
                      <div>
                        <Space size={6} align="center" wrap>
                          <Typography.Text strong>{svc.name}</Typography.Text>
                          {svc.state && svc.state !== 'running' && (
                            <Tag
                              variant="filled"
                              style={{
                                margin: 0,
                                display: 'inline-flex',
                                alignItems: 'center',
                                gap: 5,
                              }}
                            >
                              <Badge status="default" />
                              <span>{t.home.tagNotRunning}</span>
                            </Tag>
                          )}
                          {roleBadgeForService(svc)}
                        </Space>
                        <div style={{ marginTop: 4 }}>
                          <Space size={6} align="center" wrap>
                            <Tag style={{ margin: 0, fontFamily: token.fontFamilyCode }}>
                              {displayCur}
                            </Tag>
                            <ArrowRightOutlined
                              style={{ fontSize: 11, color: token.colorTextTertiary }}
                            />
                            <ConfigProvider
                              theme={caution ? { token: { colorPrimary: token.colorWarning } } : undefined}
                            >
                              <Tooltip title={t.home.pickOtherVersionTip}>
                                <Button
                                  size="small"
                                  type="primary"
                                  ghost
                                  onClick={(e) => {
                                    e.stopPropagation()
                                    setPickerSvc(svc)
                                  }}
                                  style={{
                                    fontFamily: token.fontFamilyCode,
                                    fontWeight: 600,
                                  }}
                                >
                                  {displayTgt} <DownOutlined style={{ fontSize: 10 }} />
                                </Button>
                              </Tooltip>
                            </ConfigProvider>
                            {!ov?.targetTag && (
                              <SameVersionHelpIcon
                                currentVersion={displayCur}
                                targetVersion={displayTgt}
                                oldHash={svc.currentHash || svc.repoDigest}
                                newHash={svc.targetHash || svc.targetDigest}
                              />
                            )}
                          </Space>
                        </div>
                      </div>
                    </Flex>

                    <Space size={8} align="center" style={{ flexShrink: 0 }}>
                      {extLink && (
                        <Typography.Link
                          href={extLink}
                          target="_blank"
                          onClick={(e) => e.stopPropagation()}
                          style={{ fontSize: token.fontSizeSM }}
                        >
                          {svc.links.releases
                            ? t.projectUpdate.releaseNotesExt
                            : t.projectUpdate.repoExt}
                        </Typography.Link>
                      )}
                      <Button
                        size="small"
                        loading={skippingSvcKey === svc.key}
                        onClick={(e) => {
                          e.stopPropagation()
                          void handleSkipServiceVersion(svc)
                        }}
                      >
                        {t.home.skipThisVerBtn}
                      </Button>
                    </Space>
                  </Flex>
                )
              })}
            </Flex>

            {/* 底栏 */}
            <Flex
              wrap="wrap"
              align="center"
              justify="space-between"
              gap={8}
              style={{
                paddingTop: 12,
                borderTop: `1px solid ${token.colorSplit}`,
              }}
            >
              {updatableServices.length > 0 ? (
                <Button
                  type="link"
                  size="small"
                  onClick={selectAllUpdatable}
                  style={{ padding: 0 }}
                >
                  {t.projectUpdate.selectAllUpdatable.replace(
                    '{count}',
                    String(updatableServices.length),
                  )}
                </Button>
              ) : (
                <span />
              )}

              {(() => {
                const effectiveCheckedCount = updatableServices.filter((s) =>
                  checkedKeys.has(s.key),
                ).length
                return (
                  <Space size={8}>
                    <Button onClick={onClose}>{t.projectUpdate.cancel}</Button>
                    <Button
                      type="primary"
                      disabled={effectiveCheckedCount === 0}
                      loading={submittingDirect}
                      onClick={handleDirectSubmit}
                    >
                      {effectiveCheckedCount > 0
                        ? t.projectUpdate.submitSelected.replace(
                            '{count}',
                            String(effectiveCheckedCount),
                          )
                        : t.projectUpdate.selectAtLeastOne}
                    </Button>
                  </Space>
                )
              })()}
            </Flex>
          </Flex>
        ) : (
          /* 按配置更新模式（上方 compose.yaml 与下方多容器表单实时双向同步） */
          <Flex vertical gap={12}>
            {loadingYaml ? (
              <Flex align="center" justify="center" gap={8} style={{ height: 200 }}>
                <Spin size="small" />
                <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                  {t.projectUpdate.loadingCompose}
                </Typography.Text>
              </Flex>
            ) : !yamlEditable ? (
              <Alert
                type="info"
                showIcon
                title={yamlReason || t.projectUpdate.uneditableReason}
              />
            ) : (
              <>
                {needYamlSaveChoice && (
                  <ComposeSaveLocationBar
                    appKey={app.key}
                    hostId={app.hostId}
                    hostName={yamlHostName || app.hostName}
                    projectName={yamlProjectName || app.projectName || app.name}
                    composePath={yamlComposePath}
                    pathMissing={yamlPathMissing}
                    pathReadOnly={yamlPathReadOnly}
                    origWritable={yamlOrigWritable}
                    suggestedDirs={yamlSuggestedDirs}
                    saveMode={yamlSaveMode}
                    pickedNewFile={yamlPickedNewFile}
                    onChangeSaveMode={setYamlSaveMode}
                    onSelectNewFile={setYamlPickedNewFile}
                  />
                )}

                <ConfigVisualEditor
                  mode="yaml"
                  scene="update"
                  hostId={app.hostId}
                  hostName={yamlHostName || app.hostName}
                  excludeAppKey={app.key}
                  serviceStates={Object.fromEntries(
                    (app.allServices?.length ? app.allServices : app.services).map((s) => [
                      s.name,
                      s.state,
                    ]),
                  )}
                  composeBaseDir={composeBaseDir}
                  defaultUploadDir={composeBaseDir}
                  envPath={effectiveEnvPath || '.env'}
                  onChangeEnvPath={setEnvPath}
                  envText={envText}
                  origEnvText={origEnvText}
                  onChangeEnvText={setEnvText}
                  textValue={yamlText}
                  origTextValue={origYaml}
                  origConfigs={origYamlConfigs}
                  curConfigs={curYamlConfigs}
                  onValidationChange={(blocked, summary) => {
                    setEditorHasBlockers(blocked)
                    setEditorBlockerSummary(summary)
                  }}
                  onChangeText={(nextText) => setYamlText(nextText)}
                  onChangeService={(svcName, nextSvc) => {
                    setYamlText((prev) => patchComposeServiceInYaml(prev, svcName, nextSvc))
                  }}
                  onRestoreAllChangedValues={(restoredServices) => {
                    setYamlText((prev) =>
                      restoredServices.reduce(
                        (acc, s) => patchComposeServiceInYaml(acc, s.name, s),
                        prev,
                      ),
                    )
                  }}
                  onResetAll={() => {
                    setYamlText(origYaml)
                    setEnvText(origEnvText)
                  }}
                />

                {overwriteRisks.missingServices.length > 0 && (
                  <Alert
                    type="warning"
                    showIcon
                    title={
                      <Typography.Text style={{ fontSize: token.fontSizeSM }}>
                        <strong>{t.projectUpdate.warnRemovedPrefix}</strong>
                        {t.projectUpdate.warnRemovedBefore}
                        <Space size={4} wrap style={{ display: 'inline-flex' }}>
                          {overwriteRisks.missingServices.map((name) => (
                            <Typography.Text key={name} code strong>
                              {name}
                            </Typography.Text>
                          ))}
                        </Space>
                        {overwriteRisks.missingServices.length === 1
                          ? t.projectUpdate.warnRemovedSingleAfter
                          : t.projectUpdate.warnRemovedMultiAfter.replace(
                              '{count}',
                              String(overwriteRisks.missingServices.length),
                            )}
                        {overwriteRisks.addedServices.length > 0 && (
                          <>
                            {t.projectUpdate.warnRemovedAddedBefore}
                            <Space size={4} wrap style={{ display: 'inline-flex' }}>
                              {overwriteRisks.addedServices.map((name) => (
                                <Typography.Text key={name} code>
                                  {name}
                                </Typography.Text>
                              ))}
                            </Space>
                            {t.projectUpdate.warnRemovedAddedAfter}
                          </>
                        )}
                        {t.projectUpdate.warnRemovedEnd}
                      </Typography.Text>
                    }
                  />
                )}
              </>
            )}

            <Flex
              wrap="wrap"
              align="center"
              justify="space-between"
              gap={8}
              style={{
                paddingTop: 12,
                borderTop: `1px solid ${token.colorSplit}`,
              }}
            >
              <Typography.Text
                type={
                  editorHasBlockers
                    ? 'danger'
                    : needYamlSaveChoice && !effectiveYamlTargetFile
                      ? 'warning'
                      : 'secondary'
                }
                style={{ fontSize: token.fontSizeSM }}
              >
                {editorHasBlockers
                  ? editorBlockerSummary
                  : needYamlSaveChoice
                    ? effectiveYamlTargetFile
                      ? t.composeSaveLocation.willSaveToHint.replace(
                          '{path}',
                          effectiveYamlTargetFile,
                        )
                      : t.composeSaveLocation.mustPickHint
                    : t.projectUpdate.autoRollbackNote}
              </Typography.Text>
              <Space size={8}>
                {totalCount >= 2 && initialTab !== 'yaml' ? (
                  <Button onClick={() => setTab('direct')}>
                    {t.projectUpdate.backToDirectBtn}
                  </Button>
                ) : (
                  <Button onClick={onClose}>{t.projectUpdate.cancel}</Button>
                )}
                <Button
                  type="primary"
                  disabled={
                    !yamlEditable ||
                    loadingYaml ||
                    !yamlText.trim() ||
                    editorHasBlockers ||
                    (needYamlSaveChoice && !effectiveYamlTargetFile)
                  }
                  loading={submittingYaml}
                  onClick={handleYamlSubmit}
                >
                  {t.projectUpdate.submitYamlBtn}
                </Button>
              </Space>
            </Flex>
          </Flex>
        )}
      </Flex>

      {/* 行内点击版本号胶囊时打开版本选择器，选定后写回该容器行 */}
      <VersionPickerModal
        open={Boolean(pickerSvc)}
        appName={pickerSvc?.name || app.name}
        subtitle={`${app.hostName}${projectTitle ? ` · ${t.home.projectSubPrefix}${projectTitle}` : ''}`}
        service={pickerSvc}
        iconUrl={pickerSvc?.iconUrl || app.iconUrl}
        initialSelectedTag={pickerSvc ? overrides[pickerSvc.key]?.targetTag : undefined}
        onPickOnly={
          pickerSvc && isServiceUpdatable(pickerSvc)
            ? (sel) => {
                setOverrides((prev) => ({ ...prev, [pickerSvc.key]: sel }))
                setCheckedKeys((prev) => new Set(prev).add(pickerSvc.key))
              }
            : undefined
        }
        onUpdated={onUpdated}
        onClose={() => setPickerSvc(null)}
      />

      {/* 新配置移除原有容器时，复用 DeleteAppModal 确认旧容器、镜像与关联数据的清理范围 */}
      <DeleteAppModal
        open={Boolean(pendingRemovalConfirm)}
        appKey={app.key}
        appName={projectTitle}
        hostName={app.hostName}
        source={app.source}
        composeRemoval={
          pendingRemovalConfirm
            ? {
                removedServices: pendingRemovalConfirm.removedServices,
                addedServices: pendingRemovalConfirm.addedServices,
                newContent: yamlText,
                onConfirm: async ({ deleteImages, fileIds }) => {
                  await executeYamlWithOptionalPrompt({
                    confirmRemoveServices: true,
                    deleteRemovedImages: deleteImages,
                    deleteRemovedFileIds: fileIds,
                  })
                },
              }
            : undefined
        }
        onClose={() => setPendingRemovalConfirm(null)}
      />

      <StoppedUpdateModal
        open={Boolean(stoppedModal)}
        title={stoppedModal?.title || ''}
        description={stoppedModal?.description || ''}
        partial={stoppedModal?.partial}
        loadingChoice={stoppedChoiceLoading}
        onConfirm={async (startAfter) => {
          if (!stoppedModal) return
          if (stoppedModal.mode === 'direct') {
            await doDirectSubmit(startAfter)
            return
          }
          setStoppedChoiceLoading(startAfter ? 'start' : 'keep')
          setSubmittingYaml(true)
          try {
            await submitComposeWithOptions({
              ...stoppedModal.yamlOpts,
              startAfter,
            })
          } catch (e) {
            if (
              e instanceof ApiError &&
              e.code === 'compose_services_removed' &&
              e.removedServices?.length
            ) {
              setStoppedModal(null)
              setPendingRemovalConfirm({
                removedServices: e.removedServices,
                addedServices: e.addedServices ?? [],
              })
              return
            }
            showApiError(e)
          } finally {
            setStoppedChoiceLoading(null)
            setSubmittingYaml(false)
          }
        }}
        onCancel={() => setStoppedModal(null)}
      />

      <RegistryCredentialModal
        open={Boolean(pendingAuthCtx)}
        trigger="update"
        pendingImage={pendingAuthCtx?.image}
        authFailedWithSavedCred={Boolean(pendingAuthCtx?.hasSavedCred)}
        existingCreds={regCredsQuery.data?.items ?? []}
        onClose={() => setPendingAuthCtx(null)}
        onSaved={() => {
          const resumeOpts = pendingAuthCtx?.opts
          setPendingAuthCtx(null)
          void qc.invalidateQueries({ queryKey: ['regCreds'] })
          void executeYamlWithOptionalPrompt(resumeOpts)
        }}
      />
    </>
  )
}
