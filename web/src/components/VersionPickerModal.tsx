import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Alert,
  Button,
  Checkbox,
  Col,
  Empty,
  Flex,
  Grid,
  Input,
  Modal,
  Radio,
  Row,
  Segmented,
  Space,
  Spin,
  Switch,
  Tag,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import {
  CheckOutlined,
  FolderOpenOutlined,
  PlusOutlined,
} from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ApiError,
  api,
  showApiError,
  type AppCardItem,
  type ReminderPolicyMode,
  type ServiceDeviceItem,
  type ServiceEnvItem,
  type ServiceItem,
  type ServicePortItem,
  type ServiceTagItem,
  type ServiceVolumeItem,
  type SuggestedComposeDir,
  type TagSortMode,
  type UpdateCandidates,
  type UpdatePolicyMode,
  type UpdateServiceConfigPayload,
} from '../api/client'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'
import {
  detectComposeOverwriteRisks,
  replaceComposeImageTagOrEnv,
} from './composeGuard'
import ComposeSaveLocationBar, {
  HostFolderPickerModal,
  type ComposeSaveMode,
} from './ComposeSaveLocationBar'
import ConfigVisualEditor from './ConfigVisualEditor'
import {
  buildComposeYamlFromConfig,
  buildDockerRunCommand,
  cloneEditableConfig,
  editableConfigFromApi,
  isValidResolvedPortSpec,
  normalizeNetMode,
  normalizeRestart,
  parseComposeServices,
  parseDockerRunCommand,
  parseDotEnvText,
  patchComposeServiceInYaml,
  resolveComposeServiceImages,
  type EditableServiceConfig,
} from './configSync'
import AppIconAvatar from './AppIconAvatar'
import DeleteAppModal from './DeleteAppModal'
import LockableVersionBar from './LockableVersionBar'
import RegistryCredentialModal from './RegistryCredentialModal'
import StoppedUpdateModal from './StoppedUpdateModal'
import VersionCompareGrid, { ServiceRoleTag } from './VersionCompareGrid'
import {
  compareNumericSegs,
  isPrereleaseTagStr,
  isSameDisplayVersion,
  parseNumericSegs,
  sanitizeSelectableTag,
  shortImageHash12,
  unwrapConcreteVersion,
} from './versionUtils'

function sameTagToken(a?: string, b?: string): boolean {
  const ca = (a || '').trim()
  const cb = (b || '').trim()
  if (!ca || !cb) return false
  if (ca.toLowerCase() === cb.toLowerCase()) return true
  const na = ca.replace(/^v/i, '')
  const nb = cb.replace(/^v/i, '')
  return Boolean(na && na.toLowerCase() === nb.toLowerCase())
}

function initialPolicyFromService(svc: ServiceItem): {
  mode: ReminderPolicyMode
  depth: number
} {
  const rawMode =
    svc.policyMode === 'forever' || svc.ignoreMode === 'forever'
      ? 'forever'
      : svc.policyMode === 'prefix' || svc.ignoreMode === 'prefix' || Boolean(svc.ignorePrefix)
        ? 'prefix'
        : 'all'
  const cleanPref = (svc.ignorePrefix || '').trim().replace(/^v/i, '')
  const prefParts = cleanPref ? cleanPref.split('.').filter(Boolean) : []
  return {
    mode: rawMode,
    depth: prefParts.length >= 1 ? prefParts.length : 1,
  }
}

export interface VersionPickSelection {
  targetTag: string
  policyMode: UpdatePolicyMode
  policyPrefix?: string
  skipTargetTag?: string
}

interface VersionPickerModalProps {
  open: boolean
  appName: string
  subtitle: string
  service: ServiceItem | null
  app?: AppCardItem
  iconUrl?: string
  initialTab?: 'version' | 'config'
  initialSelectedTag?: string
  onPickOnly?: (sel: VersionPickSelection) => void
  onClose: () => void
  onUpdated?: () => void
}

function replaceImageTagInRef(imageRef: string, newTag: string): string {
  const cleanRef = imageRef.trim().split('@')[0]
  const lastSlash = cleanRef.lastIndexOf('/')
  const colonIdx = cleanRef.indexOf(':', lastSlash + 1)
  const base = colonIdx >= 0 ? cleanRef.slice(0, colonIdx) : cleanRef
  return newTag ? `${base}:${newTag}` : base
}

function extractShortRepo(imageRef: string): string {
  const withoutDigest = imageRef.split('@')[0]
  const lastSlash = withoutDigest.lastIndexOf('/')
  const colonAfterSlash = withoutDigest.indexOf(':', lastSlash + 1)
  const repoPath = colonAfterSlash >= 0 ? withoutDigest.slice(0, colonAfterSlash) : withoutDigest
  return repoPath
    .replace(/^docker\.io\/library\//, '')
    .replace(/^docker\.io\//, '')
    .replace(/^index\.docker\.io\/library\//, '')
    .replace(/^index\.docker\.io\//, '')
    .replace(/^library\//, '')
}

function formatTagTime(ts?: number): string {
  if (!ts || ts <= 0) return ''
  const d = new Date(ts * 1000)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function stripDisplayHash(raw?: string): string {
  if (!raw) return ''
  return raw.trim().split(' (')[0].trim()
}

function extractTagFromRef(imageRef?: string): string {
  if (!imageRef) return ''
  const withoutDigest = imageRef.trim().split('@')[0]
  const colonIdx = withoutDigest.lastIndexOf(':')
  const slashIdx = withoutDigest.lastIndexOf('/')
  if (colonIdx > slashIdx) {
    return withoutDigest.slice(colonIdx + 1).trim()
  }
  return ''
}

function cleanInitialTag(svc: ServiceItem, explicit?: string): string {
  const expClean = sanitizeSelectableTag(stripDisplayHash(explicit))
  if (expClean) return expClean
  const targetRefTag = sanitizeSelectableTag(extractTagFromRef(svc.targetRef))
  if (targetRefTag) return targetRefTag
  const rawTargetClean = sanitizeSelectableTag(svc.rawTargetVersion)
  if (rawTargetClean) return rawTargetClean
  const targetVerClean = sanitizeSelectableTag(svc.targetVersion)
  if (targetVerClean) return targetVerClean
  const curRefTag = sanitizeSelectableTag(extractTagFromRef(svc.imageRef))
  if (curRefTag) return curRefTag
  const curClean = sanitizeSelectableTag(stripDisplayHash(svc.currentVersion))
  if (curClean) return curClean
  return 'latest'
}

function parseAnyNumericSegs(tag?: string): number[] {
  if (!tag) return []
  const clean = tag.trim().replace(/^v/i, '').split(/[-+_]/)[0]
  if (!/^\d+(\.\d+)*$/.test(clean)) return []
  const nums = clean.split('.').map((p) => Number(p))
  if (nums.length === 1 && nums[0] > 1000) return []
  return nums
}

function compareAnyNumericSegs(tagA?: string, tagB?: string): number | null {
  const a = parseAnyNumericSegs(tagA)
  const b = parseAnyNumericSegs(tagB)
  if (a.length === 0 || b.length === 0) return null
  if (a.length >= 2 && b.length >= 2) {
    return compareNumericSegs(tagA, tagB)
  }
  const len = Math.max(a.length, b.length)
  for (let i = 0; i < len; i++) {
    const va = a[i] ?? 0
    const vb = b[i] ?? 0
    if (va !== vb) return va - vb
  }
  const preA = isPrereleaseTagStr(tagA)
  const preB = isPrereleaseTagStr(tagB)
  if (preA !== preB) return preA ? -1 : 1
  return 0
}

const PAGE_RENDER_STEP = 80

function sortMatchedTagsClient(
  items: ServiceTagItem[],
  rawQuery: string,
  sortMode: TagSortMode,
  hasTimestamps: boolean,
): ServiceTagItem[] {
  const qLow = rawQuery.trim().toLowerCase()
  const trimV = (s: string) => s.replace(/^v/i, '')
  const qNoV = trimV(qLow)
  return [...items].sort((a, b) => {
    const la = a.tag.toLowerCase()
    const lb = b.tag.toLowerCase()
    const exactA = la === qLow || (qNoV !== '' && trimV(la) === qNoV)
    const exactB = lb === qLow || (qNoV !== '' && trimV(lb) === qNoV)
    if (exactA !== exactB) return exactA ? -1 : 1
    const prefA = la.startsWith(qLow) || (qNoV !== '' && trimV(la).startsWith(qNoV))
    const prefB = lb.startsWith(qLow) || (qNoV !== '' && trimV(lb).startsWith(qNoV))
    if (prefA !== prefB) return prefA ? -1 : 1
    if (sortMode === 'time' && hasTimestamps && (a.updatedAt ?? 0) !== (b.updatedAt ?? 0)) {
      return (b.updatedAt ?? 0) - (a.updatedAt ?? 0)
    }
    if (
      a.searchOrder !== undefined &&
      b.searchOrder !== undefined &&
      a.searchOrder !== b.searchOrder
    ) {
      return a.searchOrder - b.searchOrder
    }
    const cmp = compareAnyNumericSegs(b.tag, a.tag)
    if (cmp !== null) {
      if (cmp !== 0) return cmp
      if (a.tag.length !== b.tag.length) return a.tag.length - b.tag.length
    }
    if ((a.updatedAt ?? 0) !== (b.updatedAt ?? 0)) {
      return (b.updatedAt ?? 0) - (a.updatedAt ?? 0)
    }
    return b.tag.localeCompare(a.tag)
  })
}

export default function VersionPickerModal(props: VersionPickerModalProps) {
  const screens = Grid.useBreakpoint()
  const qc = useQueryClient()
  const ignoreDirtyRef = useRef(false)
  const canShowCfg = Boolean(!props.onPickOnly && props.app && props.app.source !== 'vendor_managed')
  const defaultTab: 'version' | 'config' = canShowCfg ? (props.initialTab ?? 'version') : 'version'
  const bodyKey = `${props.service?.key ?? ''}::${props.initialSelectedTag ?? ''}::${props.initialTab ?? 'version'}`
  const [activeTabState, setActiveTabState] = useState<{
    key: string
    tab: 'version' | 'config'
  }>({ key: '', tab: defaultTab })
  const effectiveOuterTab =
    activeTabState.key === bodyKey ? activeTabState.tab : defaultTab

  const handleClose = () => {
    setActiveTabState({ key: '', tab: defaultTab })
    if (ignoreDirtyRef.current) {
      ignoreDirtyRef.current = false
      void qc.invalidateQueries({ queryKey: ['overview'], refetchType: 'all' })
      props.onUpdated?.()
    }
    props.onClose()
  }

  return (
    <Modal
      open={props.open}
      onCancel={handleClose}
      footer={null}
      width={
        effectiveOuterTab === 'config'
          ? screens.md
            ? 'min(1180px, 94vw)'
            : '96vw'
          : screens.md
            ? 880
            : '95vw'
      }
      style={{ maxWidth: '96vw' }}
      destroyOnHidden
      styles={{ body: { paddingTop: 4, paddingInline: screens.md ? undefined : 12 } }}
      title={null}
      closable={false}
    >
      {props.open && props.service && (
        <VersionPickerModalBody
          key={bodyKey}
          {...props}
          onTabChange={(next) => setActiveTabState({ key: bodyKey, tab: next })}
          onClose={handleClose}
          onMarkIgnoreDirty={() => {
            ignoreDirtyRef.current = true
          }}
          service={props.service}
        />
      )}
    </Modal>
  )
}

function VersionPickerModalBody({
  appName,
  subtitle,
  service,
  app,
  iconUrl,
  initialTab = 'version',
  initialSelectedTag,
  onPickOnly,
  onTabChange,
  onClose,
  onUpdated,
  onMarkIgnoreDirty,
}: VersionPickerModalProps & {
  service: ServiceItem
  onTabChange?: (next: 'version' | 'config') => void
  onMarkIgnoreDirty: () => void
}) {
  const { token } = theme.useToken()
  const { locale, t } = useI18n()
  const screens = Grid.useBreakpoint()
  const qc = useQueryClient()
  const upsertUpdateJob = useUIStore((s) => s.upsertUpdateJob)
  const regCredsQuery = useQuery({
    queryKey: ['regCreds'],
    queryFn: api.listRegCreds,
    staleTime: 30000,
  })
  const hostsQuery = useQuery({
    queryKey: ['hosts', locale],
    queryFn: api.listHosts,
    enabled: Boolean(app?.hostId),
    staleTime: 30000,
  })
  const targetHost = useMemo(
    () => (hostsQuery.data?.items ?? []).find((h) => h.id === app?.hostId),
    [app?.hostId, hostsQuery.data?.items],
  )
  const isDsmApiHost = Boolean(
    targetHost?.kind === 'synology' && targetHost?.transport === 'dsm_api',
  )
  const userPickedVersionRef = useRef<boolean>(false)
  const userChangedPolicyRef = useRef<boolean>(false)

  const canShowConfigTab = Boolean(!onPickOnly && app && app.source !== 'vendor_managed')
  const [tab, setTabInner] = useState<'version' | 'config'>(
    canShowConfigTab ? initialTab : 'version',
  )
  const setTab = (next: 'version' | 'config') => {
    setTabInner(next)
    onTabChange?.(next)
  }

  const initialPrereleaseOn = useMemo(
    () =>
      isPrereleaseTagStr(extractTagFromRef(service.imageRef)) ||
      isPrereleaseTagStr(service.currentVersion) ||
      isPrereleaseTagStr(initialSelectedTag),
    [initialSelectedTag, service.currentVersion, service.imageRef],
  )

  const [allTags, setAllTags] = useState<ServiceTagItem[]>([])
  const [candidates, setCandidates] = useState<UpdateCandidates | undefined>(undefined)
  const [highestStableTag, setHighestStableTag] = useState<string>('')
  const [highestPrereleaseTag, setHighestPrereleaseTag] = useState<string>('')
  const [loading, setLoading] = useState(true)
  const [showPrerelease, setShowPrerelease] = useState<boolean>(initialPrereleaseOn)
  const [sortMode, setSortMode] = useState<TagSortMode>('version')
  const [hasTimestamps, setHasTimestamps] = useState<boolean>(true)
  const [query, setQuery] = useState('')
  const [visibleLimit, setVisibleLimit] = useState<number>(PAGE_RENDER_STEP)
  const [selectedTag, setSelectedTag] = useState(() =>
    cleanInitialTag(service, initialSelectedTag),
  )
  const initPol = useMemo(() => initialPolicyFromService(service), [service])
  const [policy, setPolicy] = useState<ReminderPolicyMode>(initPol.mode)
  const [lockDepth, setLockDepth] = useState(initPol.depth)
  const [ignoredTags, setIgnoredTags] = useState<string[]>(() => service.ignoredTags ?? [])
  const [togglingTag, setTogglingTag] = useState<string>('')
  const [skipHigherOnSubmit, setSkipHigherOnSubmit] = useState<boolean>(true)
  const [submitting, setSubmitting] = useState(false)

  const showPrereleaseRef = useRef(showPrerelease)
  showPrereleaseRef.current = showPrerelease
  const userToggledPreRef = useRef(false)
  const listBoxRef = useRef<HTMLDivElement | null>(null)

  // 按配置更新 —— 分支 A：单容器 YAML 项目编辑状态（或独立单容器一键切换为 Compose 项目迁移状态）
  const isRawStandaloneApp = Boolean(
    app && !app.composeEditable && app.source === 'standalone',
  )
  const [migratedToCompose, setMigratedToCompose] = useState(false)
  const [migratedComposeDir, setMigratedComposeDir] = useState('')
  const [migratedFolderPickerOpen, setMigratedFolderPickerOpen] = useState(false)
  const isStandaloneConfigMode = isRawStandaloneApp && !migratedToCompose
  const hostCreateEnvQuery = useQuery({
    queryKey: ['host-create-env', app?.hostId],
    queryFn: () => api.getHostCreateEnv(app!.hostId),
    enabled: Boolean(app?.hostId && tab === 'config' && isRawStandaloneApp),
    staleTime: 30000,
  })
  const [yamlLoaded, setYamlLoaded] = useState(false)
  const [yamlEditable, setYamlEditable] = useState(true)
  const [yamlReason, setYamlReason] = useState('')
  const [origYaml, setOrigYaml] = useState('')
  const [yamlText, setYamlText] = useState('')
  const [origEnvText, setOrigEnvText] = useState('')
  const [envText, setEnvText] = useState('')
  const [envPath, setEnvPath] = useState('')
  const [envPathDirty, setEnvPathDirty] = useState(false)
  const [pendingAuthResume, setPendingAuthResume] = useState<{
    image: string
    hasSavedCred?: boolean
    resume: () => void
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
  const [pendingRemovalConfirm, setPendingRemovalConfirm] = useState<{
    removedServices: string[]
    addedServices: string[]
  } | null>(null)

  // 按配置更新 —— 分支 B：独立容器命令模式（docker run <-> 可视化表单实时双向同步）
  const [standaloneLoaded, setStandaloneLoaded] = useState(false)
  const [standaloneEditable, setStandaloneEditable] = useState(true)
  const [standaloneReason, setStandaloneReason] = useState('')
  const [origCmdCfg, setOrigCmdCfg] = useState<EditableServiceConfig | null>(null)
  const [origCmdText, setOrigCmdText] = useState('')
  const [cmdCfg, setCmdCfg] = useState<EditableServiceConfig | null>(null)
  const [cmdText, setCmdText] = useState('')

  const [submittingConfig, setSubmittingConfig] = useState(false)
  const [stoppedPending, setStoppedPending] = useState<
    | { kind: 'version' }
    | {
        kind: 'yaml'
        title?: string
        description?: string
        partial?: boolean
        opts?: {
          confirmRemoveServices?: boolean
          deleteRemovedImages?: boolean
          deleteRemovedFileIds?: string[]
        }
      }
    | {
        kind: 'standalone'
        payload: Omit<UpdateServiceConfigPayload, 'startAfter'>
      }
    | null
  >(null)
  const [stoppedChoiceLoading, setStoppedChoiceLoading] = useState<'keep' | 'start' | null>(null)
  const [editorHasBlockers, setEditorHasBlockers] = useState(false)
  const [editorBlockerSummary, setEditorBlockerSummary] = useState('')
  const isSvcStopped = Boolean(
    service.state && service.state.trim() && service.state !== 'running',
  )

  const defaultTrackTag = useMemo(
    () => extractTagFromRef(service.targetRef) || extractTagFromRef(service.imageRef) || 'latest',
    [service.imageRef, service.targetRef],
  )

  const resolveHighestForTag = (
    tag: string,
    pool: ServiceTagItem[],
    stHi: string,
    preHi: string,
  ): string => {
    const isTagPre = Boolean(
      pool.find((i) => i.tag === tag)?.prerelease || isPrereleaseTagStr(tag),
    )
    if (isTagPre && preHi) return preHi
    if (stHi) return stHi
    if (preHi) return preHi
    const rawTargetClean = sanitizeSelectableTag(service.rawTargetVersion)
    if (rawTargetClean) {
      return rawTargetClean
    }
    const targetVerClean = sanitizeSelectableTag(service.targetVersion)
    if (targetVerClean) {
      return targetVerClean
    }
    const firstVer = pool.find((item) => item.tag !== 'latest')
    if (firstVer) return firstVer.tag
    return pool[0]?.tag || ''
  }

  // 计算当前所选标签对应通道（稳定版 / 预发布版）内已知最高版本标签
  const highestTag = useMemo(
    () => resolveHighestForTag(selectedTag, allTags, highestStableTag, highestPrereleaseTag),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [allTags, highestPrereleaseTag, highestStableTag, selectedTag, service],
  )

  const checkIsAtOrAboveLatest = (
    tag: string,
    knownHighest: string,
    pool: ServiceTagItem[],
  ): boolean => {
    if (!knownHighest || tag === knownHighest || tag === 'latest') return true
    if (isPrereleaseTagStr(tag) && parseAnyNumericSegs(tag).length === 0) return true
    if (
      tag === defaultTrackTag &&
      (service.kind === 'digest_update' || service.kind === 'none')
    ) {
      return true
    }
    const tagEntry = pool.find((item) => item.tag === tag)
    const hiEntry = pool.find((item) => item.tag === knownHighest)
    if (tagEntry?.digest && hiEntry?.digest && tagEntry.digest === hiEntry.digest) {
      return true
    }
    const cmp = compareAnyNumericSegs(tag, knownHighest)
    if (cmp !== null && cmp >= 0) {
      return true
    }
    return false
  }

  const applyTagSelection = (tag: string) => {
    userPickedVersionRef.current = true
    setSelectedTag(tag)

    if (yamlLoaded && yamlEditable) {
      const updated = replaceComposeImageTagOrEnv(
        yamlText,
        envText,
        service.imageRef,
        tag,
        service.name,
      )
      setYamlText(updated.yaml)
      setEnvText(updated.env)
    }
    if (standaloneEditable && cmdCfg) {
      const nextCfg = cloneEditableConfig(cmdCfg)
      nextCfg.image = replaceImageTagInRef(nextCfg.image || service.imageRef, tag)
      setCmdCfg(nextCfg)
      setCmdText(buildDockerRunCommand(nextCfg))
    }
  }

  const resetListViewport = () => {
    setVisibleLimit(PAGE_RENDER_STEP)
    if (listBoxRef.current) {
      listBoxRef.current.scrollTop = 0
    }
  }

  const handleTogglePrerelease = (checked: boolean) => {
    userToggledPreRef.current = true
    setShowPrerelease(checked)
    resetListViewport()
  }

  const handleChangeSortMode = (nextSort: TagSortMode) => {
    if (nextSort === 'time' && !hasTimestamps) return
    setSortMode(nextSort)
    resetListViewport()
  }

  const serviceRef = useRef(service)
  useEffect(() => {
    serviceRef.current = service
  }, [service])

  const tagsLoadedForKeyRef = useRef<string>('')
  useEffect(() => {
    if (tab !== 'version') {
      setLoading(false)
      return
    }
    const fetchKey = `${service.key}::${initialSelectedTag ?? ''}`
    if (tagsLoadedForKeyRef.current === fetchKey) {
      return
    }

    let cancelled = false
    const initTag = cleanInitialTag(serviceRef.current, initialSelectedTag)
    setLoading(true)

    ;(async () => {
      try {
        const res = await api.searchServiceTags(service.key, {
          all: true,
          remote: true,
        })
        if (cancelled) return
        tagsLoadedForKeyRef.current = fetchKey
        if (res.currentPrerelease && !userToggledPreRef.current && !showPrereleaseRef.current) {
          setShowPrerelease(true)
        }
        if (res.hasTimestamps !== undefined) {
          setHasTimestamps(res.hasTimestamps)
        }
        const items = res.items ?? []
        const stHi = res.highestStableTag || res.highestTag || ''
        const preHi = res.highestPrereleaseTag || res.highestTag || ''
        setAllTags(items)
        setCandidates(res.candidates)
        setHighestStableTag(stHi)
        setHighestPrereleaseTag(preHi)
        if (res.ignoredTags !== undefined) {
          setIgnoredTags(res.ignoredTags ?? [])
        }
        if (!userChangedPolicyRef.current && res.policyMode) {
          setPolicy(res.policyMode)
          if (res.policyPrefix) {
            const pParts = res.policyPrefix.replace(/^v/i, '').split('.').filter(Boolean)
            if (pParts.length >= 1) {
              setLockDepth(pParts.length)
            }
          }
        }

        if (!userPickedVersionRef.current) {
          setSelectedTag(initTag)
        }
      } catch (e) {
        if (!cancelled) {
          tagsLoadedForKeyRef.current = fetchKey
          setAllTags([])
          setCandidates(undefined)
          showApiError(e)
        }
      } finally {
        if (!cancelled) setLoading(false)
      }
    })()

    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [service.key, initialSelectedTag, tab])

  // 加载单容器 YAML 配置（Case A，排除由独立单容器临时切换过来的内存迁移态）
  useEffect(() => {
    if (tab !== 'config' || !app || isRawStandaloneApp || yamlLoaded) return
    let cancelled = false
    ;(async () => {
      try {
        const res = await api.getAppCompose(app.key)
        if (cancelled) return
        setYamlEditable(res.editable)
        setYamlReason(res.reason || '')
        const raw = res.content || ''
        const rawEnv = res.envContent || ''
        setOrigYaml(raw)
        setOrigEnvText(rawEnv)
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
        if (userPickedVersionRef.current) {
          const updated = replaceComposeImageTagOrEnv(
            raw,
            rawEnv,
            service.imageRef,
            selectedTag,
            service.name,
          )
          setYamlText(updated.yaml)
          setEnvText(updated.env)
        } else {
          setYamlText(raw)
          setEnvText(rawEnv)
        }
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
  }, [tab, app, isRawStandaloneApp, yamlLoaded, service.imageRef, service.name, selectedTag])

  const cleanMigratedDir = migratedComposeDir.trim().replace(/\/+$/, '')

  const handleSwitchStandaloneToComposeMigration = () => {
    if (!cmdCfg) return
    const entity = (app?.name || appName || cmdCfg.name || 'my-app').trim() || 'my-app'
    const existingVolSet = new Set<string>(hostCreateEnvQuery.data?.volumes ?? [])
    for (const ov of origCmdCfg?.volumes ?? []) {
      const hp = ov.hostPath.trim()
      if (hp && !hp.startsWith('/')) {
        existingVolSet.add(hp)
      }
    }
    let nextDir = cleanMigratedDir
    if (!nextDir || !nextDir.startsWith('/')) {
      const root = (hostCreateEnvQuery.data?.suggestedDirs?.[0]?.path || '/volume1/docker')
        .trim()
        .replace(/\/+$/, '')
      nextDir = `${root || '/volume1/docker'}/${entity}`
      setMigratedComposeDir(nextDir)
    }
    const origGenYaml = buildComposeYamlFromConfig(entity, origCmdCfg ?? cmdCfg, {
      externalVolumes: existingVolSet,
    })
    const genYaml = buildComposeYamlFromConfig(entity, cmdCfg, {
      externalVolumes: existingVolSet,
    })
    setOrigYaml(origGenYaml)
    setYamlText(genYaml)
    setOrigEnvText('')
    setEnvText('')
    setEnvPath(`${nextDir}/.env`)
    setEnvPathDirty(false)
    setYamlEditable(true)
    setYamlLoaded(true)
    setMigratedToCompose(true)
    setEditorHasBlockers(false)
    setEditorBlockerSummary('')
    message.success(t.createContainer.switchedToComposeToast)
  }

  // 加载独立容器命令配置（Case B）
  useEffect(() => {
    if (tab !== 'config' || !isStandaloneConfigMode || standaloneLoaded) return
    let cancelled = false
    ;(async () => {
      try {
        const res = await api.getServiceConfig(service.key)
        if (cancelled) return
        setStandaloneEditable(res.editable)
        setStandaloneReason(res.reason || '')
        const baseOrigCfg = editableConfigFromApi(
          res,
          service.name && service.name !== 'main' ? service.name : appName,
          res.imageRef || service.imageRef,
        )
        const baseOrigCmd = buildDockerRunCommand(baseOrigCfg)
        setOrigCmdCfg(baseOrigCfg)
        setOrigCmdText(baseOrigCmd)

        if (userPickedVersionRef.current && selectedTag) {
          const pickedCfg = cloneEditableConfig(baseOrigCfg)
          pickedCfg.image = replaceImageTagInRef(baseOrigCfg.image, selectedTag)
          setCmdCfg(pickedCfg)
          setCmdText(buildDockerRunCommand(pickedCfg))
        } else {
          setCmdCfg(cloneEditableConfig(baseOrigCfg))
          setCmdText(baseOrigCmd)
        }
        setStandaloneLoaded(true)
      } catch (e) {
        if (!cancelled) {
          setStandaloneEditable(false)
          setStandaloneReason((e as Error).message)
          setStandaloneLoaded(true)
        }
      }
    })()
    return () => {
      cancelled = true
    }
  }, [tab, isStandaloneConfigMode, standaloneLoaded, service.key, service.name, service.imageRef, appName, selectedTag])

  const handleApplySearch = () => {
    resetListViewport()
  }

  const trimmedQuery = query.trim()
  const effectiveSortMode: TagSortMode = hasTimestamps ? sortMode : 'version'

  const matchedAllTags = useMemo(() => {
    if (trimmedQuery) {
      const qLow = trimmedQuery.toLowerCase()
      const rawMatched = allTags.filter((item) => item.tag.toLowerCase().includes(qLow))
      return sortMatchedTagsClient(rawMatched, trimmedQuery, effectiveSortMode, hasTimestamps)
    }

    const base = allTags.filter((item) =>
      showPrerelease ? Boolean(item.preVisible) : Boolean(item.stableVisible),
    )

    const initTag = cleanInitialTag(service, initialSelectedTag)
    const initIsPre = isPrereleaseTagStr(initTag)
    let list = base
    if (initTag && (!initIsPre || showPrerelease) && !base.some((item) => item.tag === initTag)) {
      const existingInPool = allTags.find((item) => item.tag === initTag)
      const extraItem: ServiceTagItem = existingInPool ?? {
        tag: initTag,
        updatedAt: service.targetUpdatedAt || service.currentUpdatedAt,
        prerelease: initIsPre,
      }
      if (effectiveSortMode === 'version' && base[0]?.tag === 'latest') {
        list = [base[0], extraItem, ...base.slice(1)]
      } else {
        list = [extraItem, ...base]
      }
    }

    if (effectiveSortMode === 'time') {
      return [...list].sort((a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0))
    }
    return list
  }, [
    allTags,
    effectiveSortMode,
    hasTimestamps,
    initialSelectedTag,
    service,
    showPrerelease,
    trimmedQuery,
  ])

  const displayedTags = useMemo(
    () => matchedAllTags.slice(0, visibleLimit),
    [matchedAllTags, visibleLimit],
  )

  const candidateTracks = useMemo(() => {
    if (!candidates) return []
    const defs: {
      kind: 'patch' | 'minor' | 'major'
      tag?: string
      label: string
      tip: string
      color: 'cyan' | 'blue' | 'purple'
    }[] = [
      {
        kind: 'patch',
        tag: candidates.patch,
        label: t.versionPicker.candPatch,
        tip: t.versionPicker.candPatchTip,
        color: 'cyan',
      },
      {
        kind: 'minor',
        tag: candidates.minor,
        label: t.versionPicker.candMinor,
        tip: t.versionPicker.candMinorTip,
        color: 'blue',
      },
      {
        kind: 'major',
        tag: candidates.major,
        label: t.versionPicker.candMajor,
        tip: t.versionPicker.candMajorTip,
        color: 'purple',
      },
    ]
    const seen = new Set<string>()
    const out: {
      kind: 'patch' | 'minor' | 'major'
      tag: string
      label: string
      tip: string
      color: 'cyan' | 'blue' | 'purple'
    }[] = []
    for (const d of defs) {
      const tg = (d.tag || '').trim()
      if (!tg || seen.has(tg)) continue
      if (!showPrerelease && isPrereleaseTagStr(tg)) continue
      seen.add(tg)
      out.push({ ...d, tag: tg })
    }
    return out.length >= 2 ? out : []
  }, [
    candidates,
    showPrerelease,
    t.versionPicker.candMajor,
    t.versionPicker.candMajorTip,
    t.versionPicker.candMinor,
    t.versionPicker.candMinorTip,
    t.versionPicker.candPatch,
    t.versionPicker.candPatchTip,
  ])

  const candidateByTag = useMemo(
    () => new Map(candidateTracks.map((c) => [c.tag, c])),
    [candidateTracks],
  )

  const handlePickCandidateTrack = (tag: string) => {
    if (trimmedQuery && !tag.toLowerCase().includes(trimmedQuery.toLowerCase())) {
      setQuery('')
    }
    applyTagSelection(tag)
    const idx = matchedAllTags.findIndex((item) => item.tag === tag)
    if (idx >= visibleLimit) {
      setVisibleLimit(idx + PAGE_RENDER_STEP)
    }
    requestAnimationFrame(() => {
      const box = listBoxRef.current
      if (!box) return
      const esc =
        typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
          ? CSS.escape(tag)
          : tag.replace(/["\\]/g, '\\$&')
      const el = box.querySelector<HTMLElement>(`[data-tag-option="${esc}"]`)
      el?.scrollIntoView({ block: 'nearest' })
    })
  }

  const handleListScroll = (e: React.UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget
    if (
      visibleLimit < matchedAllTags.length &&
      el.scrollTop + el.clientHeight >= el.scrollHeight - 120
    ) {
      setVisibleLimit((prev) => Math.min(prev + PAGE_RENDER_STEP, matchedAllTags.length))
    }
  }

  const selectedTagItem = useMemo(
    () => allTags.find((item) => item.tag === selectedTag),
    [allTags, selectedTag],
  )
  const selectedDisplayVer = useMemo(() => {
    if (!selectedTag) return t.home.newImageDetected
    if (selectedTagItem?.aliasOf) {
      return `${selectedTagItem.tag} (${selectedTagItem.aliasOf})`
    }
    if (!selectedTagItem && selectedTag === defaultTrackTag) {
      const candidateVer = service.targetVersion || service.currentVersion || ''
      if (candidateVer.startsWith(`${selectedTag} (`)) {
        return candidateVer
      }
    }
    return selectedTag
  }, [
    defaultTrackTag,
    selectedTag,
    selectedTagItem,
    service.currentVersion,
    service.targetVersion,
    t.home.newImageDetected,
  ])
  const isSelectedPrerelease = useMemo(
    () =>
      Boolean(
        selectedTagItem?.prerelease || isPrereleaseTagStr(selectedTag),
      ),
    [selectedTag, selectedTagItem?.prerelease],
  )
  const isLatest = checkIsAtOrAboveLatest(selectedTag, highestTag, allTags)
  const numericSegs = useMemo(
    () => parseNumericSegs(selectedDisplayVer),
    [selectedDisplayVer],
  )
  const safeLockDepth = Math.min(Math.max(1, lockDepth), Math.max(1, numericSegs.length - 1))
  const lockedPrefix = numericSegs.length >= 2 ? numericSegs.slice(0, safeLockDepth).join('.') : ''
  const effectivePolicy: ReminderPolicyMode =
    policy === 'prefix' && !lockedPrefix ? 'all' : policy

  const curConcreteTag = useMemo(
    () =>
      unwrapConcreteVersion(service.currentVersion) ||
      extractTagFromRef(service.imageRef) ||
      stripDisplayHash(service.currentVersion),
    [service.currentVersion, service.imageRef],
  )

  const isTagIgnored = (tag: string): boolean => ignoredTags.some((ig) => sameTagToken(ig, tag))

  const handleToggleIgnoreTag = async (tag: string, currentlyIgnored: boolean) => {
    if (!tag || togglingTag) return
    setTogglingTag(tag)
    try {
      if (currentlyIgnored) {
        await api.removeIgnoredTag(service.key, tag)
        setIgnoredTags((prev) => prev.filter((ig) => !sameTagToken(ig, tag)))
      } else {
        await api.setIgnore({
          serviceKeys: [service.key],
          mode: 'this_version',
          targetTag: tag,
        })
        setIgnoredTags((prev) => (prev.some((ig) => sameTagToken(ig, tag)) ? prev : [...prev, tag]))
      }
      onMarkIgnoreDirty()
    } catch (e) {
      showApiError(e)
    } finally {
      setTogglingTag('')
    }
  }

  const handleClearIgnoredTags = async () => {
    if (ignoredTags.length === 0 || togglingTag) return
    setTogglingTag('__clear__')
    try {
      await api.clearIgnoredTags(service.key)
      setIgnoredTags([])
      message.success(t.versionPicker.clearIgnoredDone)
      onMarkIgnoreDirty()
    } catch (e) {
      showApiError(e)
    } finally {
      setTogglingTag('')
    }
  }

  // 当所选目标版本低于当前提醒设置允许范围内的最高未忽略版本时，底栏左侧提供顺手忽略勾选
  const higherUnignoredTag = useMemo(() => {
    if (!selectedTag || effectivePolicy === 'forever') return ''
    if (effectivePolicy === 'all') {
      if (!isLatest && highestTag && !isTagIgnored(highestTag)) {
        return highestTag
      }
      return ''
    }
    if (effectivePolicy === 'prefix' && lockedPrefix) {
      const selectedConcrete = unwrapConcreteVersion(selectedDisplayVer)
      const hit = allTags.find((r) => {
        if (
          r.tag === selectedTag ||
          (selectedConcrete && sameTagToken(r.tag, selectedConcrete)) ||
          isTagIgnored(r.tag)
        ) {
          return false
        }
        if (!isSelectedPrerelease && (r.prerelease || isPrereleaseTagStr(r.tag))) return false
        if (!(isSelectedPrerelease ? r.preVisible : r.stableVisible)) return false
        const clean = r.tag.replace(/^v/i, '')
        const matchesPrefix = clean === lockedPrefix || clean.startsWith(`${lockedPrefix}.`)
        if (!matchesPrefix) return false
        return compareNumericSegs(r.tag, selectedDisplayVer) > 0
      })
      if (hit) return hit.tag
    }
    return ''
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [
    allTags,
    effectivePolicy,
    highestTag,
    ignoredTags,
    isLatest,
    isSelectedPrerelease,
    lockedPrefix,
    selectedDisplayVer,
    selectedTag,
  ])

  const effectiveSkipTargetTag =
    higherUnignoredTag && skipHigherOnSubmit ? higherUnignoredTag : undefined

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

  const doSubmitVersion = async (startAfter?: boolean) => {
    if (!service || !selectedTag) return
    const selection: VersionPickSelection = {
      targetTag: selectedTag,
      policyMode: effectivePolicy,
      policyPrefix: effectivePolicy === 'prefix' ? lockedPrefix : undefined,
      skipTargetTag: effectiveSkipTargetTag,
    }
    setSubmitting(true)
    if (startAfter !== undefined) {
      setStoppedChoiceLoading(startAfter ? 'start' : 'keep')
    }
    try {
      const res = await api.startUpdates({
        items: [
          {
            serviceKey: service.key,
            targetTag: selection.targetTag,
            policyMode: selection.policyMode,
            policyPrefix: selection.policyPrefix,
            skipTargetTag: selection.skipTargetTag,
            startAfter,
          },
        ],
      })
      if (res.items) {
        for (const job of res.items) {
          upsertUpdateJob(job)
        }
      }
      message.info(t.home.updating)
      setStoppedPending(null)
      onUpdated?.()
      onClose()
    } catch (e) {
      showApiError(e)
    } finally {
      setSubmitting(false)
      setStoppedChoiceLoading(null)
    }
  }

  const handleSubmitVersion = () => {
    if (!service || !selectedTag) return
    if (onPickOnly) {
      onPickOnly({
        targetTag: selectedTag,
        policyMode: effectivePolicy,
        policyPrefix: effectivePolicy === 'prefix' ? lockedPrefix : undefined,
        skipTargetTag: effectiveSkipTargetTag,
      })
      onClose()
      return
    }
    if (isSvcStopped) {
      setStoppedPending({ kind: 'version' })
      return
    }
    void doSubmitVersion()
  }

  const needYamlSaveChoice =
    !isStandaloneConfigMode && !migratedToCompose && (yamlPathMissing || yamlPathReadOnly)
  const effectiveYamlTargetFile = migratedToCompose
    ? cleanMigratedDir && cleanMigratedDir.startsWith('/')
      ? `${cleanMigratedDir}/compose.yaml`
      : ''
    : needYamlSaveChoice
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

  const submitYamlConfigWithOptions = async (opts?: {
    confirmRemoveServices?: boolean
    deleteRemovedImages?: boolean
    deleteRemovedFileIds?: string[]
    startAfter?: boolean
  }) => {
    if (!app) return
    const shouldSendEnv = envText !== origEnvText || envText.trim() !== ''
    const isRelocatingNew =
      needYamlSaveChoice && yamlSaveMode === 'new' && Boolean(yamlPickedNewFile)
    const origComposeDir = yamlComposePath
      ? yamlComposePath.slice(0, Math.max(0, yamlComposePath.lastIndexOf('/')))
      : ''
    let finalEnvPath = envPath.trim() || (composeBaseDir ? `${composeBaseDir}/.env` : undefined)
    if (
      isRelocatingNew &&
      composeBaseDir &&
      (!finalEnvPath || (origComposeDir && finalEnvPath === `${origComposeDir}/.env`))
    ) {
      finalEnvPath = `${composeBaseDir}/.env`
    }
    const res = await api.updateAppCompose({
      appKey: app.key,
      content: yamlText,
      targetComposePath:
        migratedToCompose || needYamlSaveChoice ? effectiveYamlTargetFile || undefined : undefined,
      envPath: shouldSendEnv ? finalEnvPath : undefined,
      envContent: shouldSendEnv ? envText : undefined,
      serviceKey: service.key,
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
    message.success(t.versionPicker.configUpdateStarted)
    setStoppedPending(null)
    onUpdated?.()
    onClose()
  }

  const executeYamlConfigOrPrompt = async (opts?: {
    confirmRemoveServices?: boolean
    deleteRemovedImages?: boolean
    deleteRemovedFileIds?: string[]
  }) => {
    if (submittingConfig) return
    if (migratedToCompose && (!cleanMigratedDir || !cleanMigratedDir.startsWith('/'))) {
      message.warning(t.createContainer.step3MissingDirErr)
      return
    }
    setSubmittingConfig(true)
    if (app?.hostId) {
      const targetImages = resolveComposeServiceImages(yamlText, parseDotEnvText(envText))
      if (targetImages.length > 0) {
        try {
          const authCheck = await api.checkImagesAuth(app.hostId, targetImages)
          const missingAuth = (authCheck.items ?? []).find((it) => it.authRequired)
          if (missingAuth) {
            setSubmittingConfig(false)
            setPendingAuthResume({
              image: missingAuth.image,
              hasSavedCred: Boolean(missingAuth.hasSavedCred),
              resume: () => void executeYamlConfigOrPrompt(opts),
            })
            return
          }
        } catch {
          // ignore precheck network error
        }
      }
    }
    const removedSet = new Set(overwriteRisks.missingServices)
    const allProjServices = app?.allServices?.length ? app.allServices : (app?.services ?? [])
    const isMultiSvcProject = !migratedToCompose && allProjServices.length > 1
    const keptServices = isMultiSvcProject
      ? allProjServices.filter((s) => !removedSet.has(s.name))
      : [service]
    const keptStoppedSvcs = isMultiSvcProject
      ? keptServices.filter(
          (s) => Boolean(s.state) && s.state.trim().toLowerCase() !== 'running',
        )
      : isSvcStopped
        ? [service]
        : []
    if (keptStoppedSvcs.length > 0) {
      setSubmittingConfig(false)
      if (isMultiSvcProject) {
        const allStopped = keptStoppedSvcs.length === keptServices.length
        const projTitle = app?.projectName || app?.name || appName
        const names = keptStoppedSvcs.map((s) => s.name).join(locale === 'zh-CN' ? '、' : ', ')
        setStoppedPending({
          kind: 'yaml',
          opts,
          title: allStopped
            ? t.lifecycle.stoppedProjectAllTitle
            : t.lifecycle.stoppedProjectPartTitle,
          description: allStopped
            ? t.lifecycle.stoppedProjectAllDesc.replace('{name}', projTitle)
            : t.lifecycle.stoppedProjectPartDesc
                .replace('{name}', projTitle)
                .replace('{names}', names),
          partial: !allStopped,
        })
      } else {
        setStoppedPending({ kind: 'yaml', opts })
      }
      return
    }
    try {
      await submitYamlConfigWithOptions(opts)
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
      setSubmittingConfig(false)
    }
  }

  const doStandaloneSubmit = async (
    basePayload: Omit<UpdateServiceConfigPayload, 'startAfter'>,
    startAfter?: boolean,
  ) => {
    setSubmittingConfig(true)
    if (startAfter !== undefined) {
      setStoppedChoiceLoading(startAfter ? 'start' : 'keep')
    }
    try {
      const res = await api.updateServiceConfig({
        ...basePayload,
        startAfter,
      })
      if (res.job) {
        upsertUpdateJob(res.job)
      }
      message.success(t.versionPicker.configUpdateStarted)
      setStoppedPending(null)
      onUpdated?.()
      onClose()
    } catch (e) {
      showApiError(e)
    } finally {
      setSubmittingConfig(false)
      setStoppedChoiceLoading(null)
    }
  }

  const handleSubmitConfig = async () => {
    if (!app) return

    if (!isStandaloneConfigMode) {
      if (!yamlText.trim()) {
        message.warning(t.projectUpdate.yamlEmptyError)
        return
      }
      if (submittingConfig) return
      if (!migratedToCompose && overwriteRisks.missingServices.length > 0) {
        setPendingRemovalConfirm({
          removedServices: overwriteRisks.missingServices,
          addedServices: overwriteRisks.addedServices,
        })
        return
      }
      await executeYamlConfigOrPrompt()
      return
    }

    // 分支 B：独立容器命令模式提交
    if (!cmdCfg) return

    const cleanedEnv: ServiceEnvItem[] = []
    for (const row of cmdCfg.envs) {
      const k = row.key.trim()
      const v = row.value
      if (!k && !v.trim()) continue
      if (!k) {
        message.warning(t.versionPicker.envKeyRequired)
        return
      }
      cleanedEnv.push({ key: k, value: v })
    }

    const cleanedPorts: ServicePortItem[] = []
    const normNet = normalizeNetMode(cmdCfg.networkMode)
    if (normNet !== 'host' && normNet !== 'none') {
      for (const row of cmdCfg.ports) {
        const hp = row.hostPort.trim()
        const cp = row.containerPort.trim()
        if (!hp && !cp) continue
        if ((hp !== '' && !isValidResolvedPortSpec(hp)) || !isValidResolvedPortSpec(cp)) {
          message.warning(t.versionPicker.portInvalidMsg)
          return
        }
        cleanedPorts.push({
          ...(row.hostIp ? { hostIp: row.hostIp } : {}),
          hostPort: hp,
          containerPort: cp,
          protocol: (row.protocol || 'tcp').toLowerCase(),
        })
      }
    }

    const cleanedVolumes: ServiceVolumeItem[] = []
    for (const row of cmdCfg.volumes) {
      const hp = row.hostPath.trim()
      const cp = row.containerPath.trim()
      if (!hp && !cp) continue
      if (!cp || !cp.startsWith('/')) {
        message.warning(t.configEditor.volInvalidMsg)
        return
      }
      cleanedVolumes.push({
        hostPath: hp,
        containerPath: cp,
        mode: row.mode || 'rw',
      })
    }

    const cleanedDevices: ServiceDeviceItem[] = []
    for (const row of cmdCfg.devices) {
      const hp = row.hostPath.trim()
      const cp = (row.containerPath || row.hostPath).trim()
      if (!hp && !cp) continue
      cleanedDevices.push({
        hostPath: hp || cp,
        containerPath: cp || hp,
        ...(row.permissions ? { permissions: row.permissions } : {}),
      })
    }

    const explicitCmdImg = cmdCfg.image.trim()
    if (!explicitCmdImg) {
      message.warning(t.versionPicker.cmdImageRequired)
      return
    }
    const targetImg = explicitCmdImg
    const targetTagVal = targetImg.includes('@') ? '' : extractTagFromRef(targetImg)

    const basePayload: Omit<UpdateServiceConfigPayload, 'startAfter'> = {
      serviceKey: service.key,
      targetTag: targetTagVal,
      targetImageRef: targetImg,
      env: cleanedEnv,
      ports: cleanedPorts,
      volumes: cleanedVolumes,
      devices: cleanedDevices,
      networkMode: normalizeNetMode(cmdCfg.networkMode),
      restartPolicy: normalizeRestart(cmdCfg.restartPolicy) || 'no',
      user: cmdCfg.user.trim(),
      privileged: Boolean(cmdCfg.privileged),
      capAdd: cmdCfg.capAdd,
      hostname: cmdCfg.hostname.trim(),
      extraHosts: cmdCfg.extraHosts,
      cmd: cmdCfg.cmdArgs,
    }

    if (submittingConfig) return
    setSubmittingConfig(true)
    if (app.hostId && targetImg) {
      try {
        const authCheck = await api.checkImagesAuth(app.hostId, [targetImg])
        const missingAuth = (authCheck.items ?? []).find((it) => it.authRequired)
        if (missingAuth) {
          setSubmittingConfig(false)
          setPendingAuthResume({
            image: missingAuth.image,
            hasSavedCred: Boolean(missingAuth.hasSavedCred),
            resume: () => void handleSubmitConfig(),
          })
          return
        }
      } catch {
        // ignore precheck network error
      }
    }

    if (isSvcStopped) {
      setSubmittingConfig(false)
      setStoppedPending({ kind: 'standalone', payload: basePayload })
      return
    }
    await doStandaloneSubmit(basePayload)
  }

  const shortRepo = extractShortRepo(service.imageRef)
  const curVer = service.currentVersion || t.home.unknownCurrent
  const effectiveIconUrl = iconUrl || app?.iconUrl || service.iconUrl
  const selectedOldHash = service.currentHash || service.repoDigest
  const selectedNewHash =
    selectedTagItem?.digest ||
    (selectedTag === defaultTrackTag ? service.targetHash || service.targetDigest : undefined)
  const selectedIsSameVerRebuild = useMemo(() => {
    if (
      !isSameDisplayVersion(curVer, selectedDisplayVer, [
        t.home.unknownCurrent,
        t.home.newImageDetected,
      ])
    ) {
      return false
    }
    const cleanOld = shortImageHash12(selectedOldHash)
    const cleanNew = shortImageHash12(selectedNewHash)
    if (cleanOld && cleanNew) {
      return cleanOld !== cleanNew
    }
    return service.kind === 'digest_update' && selectedTag === defaultTrackTag
  }, [
    curVer,
    defaultTrackTag,
    selectedDisplayVer,
    selectedNewHash,
    selectedOldHash,
    selectedTag,
    service.kind,
    t.home.newImageDetected,
    t.home.unknownCurrent,
  ])
  const exactTagExists = allTags.some((r) => r.tag === trimmedQuery)

  const selectPolicy = (next: ReminderPolicyMode) => {
    userChangedPolicyRef.current = true
    setPolicy(next)
  }

  const renderRadioCard = (
    key: ReminderPolicyMode,
    titleText: string,
    descNode: React.ReactNode,
    extraNode?: React.ReactNode,
  ) => {
    const checked = effectivePolicy === key
    return (
      <div
        key={key}
        onClick={() => selectPolicy(key)}
        style={{
          padding: '10px 12px',
          borderRadius: token.borderRadiusLG,
          border: `1px solid ${checked ? token.colorPrimary : token.colorBorderSecondary}`,
          background: checked ? token.colorPrimaryBg : token.colorBgContainer,
          cursor: 'pointer',
          transition: 'border-color 0.15s ease, background-color 0.15s ease',
        }}
      >
        <Flex align="flex-start" gap={10}>
          <Radio
            checked={checked}
            onChange={() => selectPolicy(key)}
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
  }

  const loadingConfig =
    tab === 'config' && (isStandaloneConfigMode ? !standaloneLoaded : !yamlLoaded)
  const configEditable = isStandaloneConfigMode ? standaloneEditable : yamlEditable
  const configReason = isStandaloneConfigMode ? standaloneReason : yamlReason

  return (
    <Flex vertical gap={16}>
      {/* 顶栏 */}
      <div
        style={{
          paddingBottom: 14,
          borderBottom: `1px solid ${token.colorSplit}`,
        }}
      >
        <Flex wrap="wrap" align="center" justify="space-between" gap={12}>
          <Flex align="center" gap={12} style={{ minWidth: 0, flex: 1 }}>
            <AppIconAvatar
              name={appName}
              fallbackColorSeed={service.name || app?.name || appName}
              iconUrl={effectiveIconUrl}
              size={40}
            />
            <div style={{ minWidth: 0, flex: 1 }}>
              <Flex align="center" gap={8} style={{ minWidth: 0 }}>
                <Typography.Title
                  level={5}
                  ellipsis={{
                    tooltip: (tab === 'config'
                      ? t.versionPicker.configTitle
                      : t.versionPicker.title
                    ).replace('{name}', appName),
                  }}
                  style={{ margin: 0 }}
                >
                  {(tab === 'config' ? t.versionPicker.configTitle : t.versionPicker.title).replace(
                    '{name}',
                    appName,
                  )}
                </Typography.Title>
                <ServiceRoleTag service={service} app={app} />
              </Flex>
              <Typography.Text
                type="secondary"
                ellipsis={tab === 'version' ? { tooltip: subtitle } : undefined}
                style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
              >
                {subtitle}
                {tab === 'config' && (
                  <>
                    {' · '}
                    {t.versionPicker.runningNow}
                    <Typography.Text code>{curVer}</Typography.Text>
                  </>
                )}
              </Typography.Text>
            </div>
          </Flex>

          {/* 右上角双页签切换：选择版本 | 按配置更新 */}
          {canShowConfigTab && (
            <Segmented
              value={tab}
              onChange={(val) => setTab(val as 'version' | 'config')}
              options={[
                { label: t.versionPicker.tabVersion, value: 'version' },
                { label: t.versionPicker.tabConfig, value: 'config' },
              ]}
            />
          )}
        </Flex>

        {/* 选择版本页签：1:1 左右对称版本对比面板 */}
        {tab === 'version' && (
          <div style={{ marginTop: 12 }}>
            <VersionCompareGrid
              tone="primary"
              currentLabel={t.versionPicker.currentRunningLabel}
              currentVersion={curVer}
              targetLabel={t.versionPicker.targetVersionLabel}
              targetVersion={selectedDisplayVer}
              targetExtra={selectedTag ? `${shortRepo}:${selectedTag}` : shortRepo}
              showSameVerHelp={selectedIsSameVerRebuild}
              oldHash={selectedOldHash}
              newHash={selectedNewHash}
            />
          </div>
        )}
      </div>

      {tab === 'version' ? (
        <>
          {/* 双栏主体：桌面左宽右精 14:10，移动端上下叠放 */}
          <Row gutter={[20, 16]} align="stretch">
            <Col xs={24} md={14} style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {/* 组合式搜索框（直接基于已拉取的完整标签池本地即时筛选，点击按钮或回车同样本地生效） */}
              <Space.Compact style={{ width: '100%' }}>
                <Input
                  allowClear
                  value={query}
                  onChange={(e) => {
                    setQuery(e.target.value)
                    resetListViewport()
                  }}
                  onPressEnter={(e) => {
                    e.preventDefault()
                    handleApplySearch()
                  }}
                  placeholder={t.versionPicker.searchPlaceholder}
                  style={{ fontFamily: token.fontFamilyCode }}
                />
                <Button type="primary" ghost onClick={handleApplySearch}>
                  {t.versionPicker.searchBtn}
                </Button>
              </Space.Compact>

              {/* 排序方式切换 + 预发布版本开关 */}
              <Flex align="center" justify="space-between" gap={8} wrap="wrap">
                <Segmented
                  size="small"
                  value={effectiveSortMode}
                  onChange={(val) => handleChangeSortMode(val as TagSortMode)}
                  options={[
                    { label: t.versionPicker.sortByVersion, value: 'version' },
                    {
                      label: hasTimestamps ? (
                        t.versionPicker.sortByTime
                      ) : (
                        <Tooltip title={t.versionPicker.sortByTimeDisabledTip}>
                          <span>{t.versionPicker.sortByTime}</span>
                        </Tooltip>
                      ),
                      value: 'time',
                      disabled: !hasTimestamps,
                    },
                  ]}
                />
                <Space size={12} align="center">
                  {ignoredTags.length > 0 && (
                    <Typography.Link
                      onClick={() => void handleClearIgnoredTags()}
                      style={{ fontSize: token.fontSizeSM }}
                    >
                      {t.versionPicker.clearIgnoredBtn.replace(
                        '{count}',
                        String(ignoredTags.length),
                      )}
                    </Typography.Link>
                  )}
                  <Tooltip title={t.versionPicker.prereleaseSwitchTip}>
                    <Space
                      size={6}
                      style={{ cursor: 'pointer', paddingInline: 2 }}
                      onClick={() => handleTogglePrerelease(!showPrerelease)}
                    >
                      <Typography.Text
                        type="secondary"
                        style={{ fontSize: token.fontSizeSM, userSelect: 'none' }}
                      >
                        {t.versionPicker.prereleaseSwitch}
                      </Typography.Text>
                      <Switch
                        size="small"
                        checked={showPrerelease}
                        onChange={(checked, e) => {
                          e.stopPropagation()
                          handleTogglePrerelease(checked)
                        }}
                      />
                    </Space>
                  </Tooltip>
                </Space>
              </Flex>

              {trimmedQuery && (
                <Typography.Text
                  type="secondary"
                  style={{ fontSize: token.fontSizeSM, paddingInline: 2 }}
                >
                  {t.versionPicker.matchedCaption.replace('{q}', trimmedQuery)}
                </Typography.Text>
              )}

              {/* 标签列表：桌面双栏下由外层弹性壳吸收右栏撑出的全部剩余高度，避免列表下方留白且不反向撑高右栏 */}
              <div
                style={{
                  flex: screens.md ? '1 1 260px' : undefined,
                  minHeight: screens.md ? 220 : undefined,
                  position: screens.md ? 'relative' : 'static',
                }}
              >
                <div
                  ref={listBoxRef}
                  role="listbox"
                  onScroll={handleListScroll}
                  style={{
                    position: screens.md ? 'absolute' : 'static',
                    inset: screens.md ? 0 : undefined,
                    maxHeight: screens.md ? undefined : 260,
                    minHeight: screens.md ? undefined : 180,
                    overflowY: 'auto',
                    borderRadius: token.borderRadiusLG,
                    border: `1px solid ${token.colorBorderSecondary}`,
                    background: token.colorBgContainer,
                  }}
                >
                {loading ? (
                  <Flex align="center" justify="center" gap={8} style={{ height: 180 }}>
                    <Spin size="small" />
                    <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                      {t.versionPicker.loadingTags}
                    </Typography.Text>
                  </Flex>
                ) : (
                  <>
                    {displayedTags.map((item, idx) => {
                      const active = item.tag === selectedTag
                      const timeStr = formatTagTime(item.updatedAt)
                      const isPre = Boolean(item.prerelease || isPrereleaseTagStr(item.tag))
                      const candBadge = candidateByTag.get(item.tag)
                      const tagIgnored = isTagIgnored(item.tag)
                      const canToggleIgnore =
                        item.tag !== 'latest' && !sameTagToken(item.tag, curConcreteTag)
                      return (
                        <Flex
                          key={item.tag}
                          className="dk-ver-tag-row"
                          data-tag-option={item.tag}
                          role="option"
                          aria-selected={active}
                          tabIndex={0}
                          align="flex-start"
                          justify="space-between"
                          gap={10}
                          onClick={() => applyTagSelection(item.tag)}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter' || e.key === ' ') {
                              e.preventDefault()
                              applyTagSelection(item.tag)
                            }
                          }}
                          style={{
                            padding: '8px 12px',
                            borderBottom:
                              idx < displayedTags.length - 1
                                ? `1px solid ${token.colorSplit}`
                                : 'none',
                            background: active ? token.colorPrimaryBg : 'transparent',
                            cursor: 'pointer',
                            transition: 'background-color 0.15s ease',
                          }}
                        >
                          <Flex align="flex-start" gap={6} style={{ minWidth: 0, flex: 1 }}>
                            <CheckOutlined
                              style={{
                                fontSize: 12,
                                marginTop: 4,
                                color: token.colorPrimary,
                                visibility: active ? 'visible' : 'hidden',
                                flexShrink: 0,
                              }}
                            />
                            <div
                              style={{
                                display: 'flex',
                                flexWrap: 'wrap',
                                alignItems: 'center',
                                columnGap: 6,
                                rowGap: 2,
                                minWidth: 0,
                                flex: 1,
                              }}
                            >
                              <span
                                style={{
                                  wordBreak: 'break-all',
                                  fontFamily: token.fontFamilyCode,
                                  fontSize: token.fontSizeSM,
                                  lineHeight: '20px',
                                  fontWeight: active ? 600 : 400,
                                  color: active
                                    ? token.colorPrimary
                                    : tagIgnored
                                      ? token.colorTextTertiary
                                      : token.colorText,
                                }}
                              >
                                {item.tag}
                                {item.aliasOf && (
                                  <span
                                    style={{
                                      marginLeft: 5,
                                      fontSize: 11,
                                      fontWeight: 400,
                                      color: token.colorTextSecondary,
                                    }}
                                  >
                                    ({item.aliasOf})
                                  </span>
                                )}
                              </span>
                              {candBadge && (
                                <Tag
                                  color={candBadge.color}
                                  style={{
                                    margin: 0,
                                    fontSize: 11,
                                    lineHeight: '16px',
                                    paddingInline: 5,
                                    flexShrink: 0,
                                  }}
                                >
                                  {candBadge.label}
                                </Tag>
                              )}
                              {isPre && (
                                <Tag
                                  color="warning"
                                  style={{
                                    margin: 0,
                                    fontSize: 11,
                                    lineHeight: '16px',
                                    paddingInline: 5,
                                    flexShrink: 0,
                                  }}
                                >
                                  {t.versionPicker.prereleaseBadge}
                                </Tag>
                              )}
                              {tagIgnored && (
                                <Tag
                                  variant="filled"
                                  style={{
                                    margin: 0,
                                    fontSize: 11,
                                    lineHeight: '16px',
                                    paddingInline: 5,
                                    flexShrink: 0,
                                  }}
                                >
                                  {t.versionPicker.tagIgnoredBadge}
                                </Tag>
                              )}
                              {canToggleIgnore && (
                                <Button
                                  size="small"
                                  type="default"
                                  ghost={tagIgnored}
                                  className="dk-ver-ignore-btn"
                                  loading={togglingTag === item.tag}
                                  onClick={(e) => {
                                    e.stopPropagation()
                                    void handleToggleIgnoreTag(item.tag, tagIgnored)
                                  }}
                                  style={{
                                    height: 18,
                                    paddingInline: 6,
                                    fontSize: 11,
                                    lineHeight: '16px',
                                    borderColor: tagIgnored ? token.colorPrimary : undefined,
                                    color: tagIgnored ? token.colorPrimary : token.colorTextSecondary,
                                    flexShrink: 0,
                                  }}
                                >
                                  {tagIgnored
                                    ? t.versionPicker.hoverUnignoreBtn
                                    : t.versionPicker.hoverIgnoreBtn}
                                </Button>
                              )}
                            </div>
                          </Flex>
                          {timeStr && (
                            <Typography.Text
                              type="secondary"
                              style={{
                                fontSize: 11,
                                lineHeight: '20px',
                                fontFamily: token.fontFamilyCode,
                                flexShrink: 0,
                              }}
                            >
                              {timeStr}
                            </Typography.Text>
                          )}
                        </Flex>
                      )
                    })}

                    {trimmedQuery && !exactTagExists && (
                      <Flex
                        role="option"
                        aria-selected={selectedTag === trimmedQuery}
                        tabIndex={0}
                        align="center"
                        justify="space-between"
                        gap={8}
                        onClick={() => applyTagSelection(trimmedQuery)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            applyTagSelection(trimmedQuery)
                          }
                        }}
                        style={{
                          padding: '9px 12px',
                          borderTop:
                            displayedTags.length > 0 ? `1px solid ${token.colorSplit}` : 'none',
                          background:
                            selectedTag === trimmedQuery ? token.colorPrimaryBg : 'transparent',
                          cursor: 'pointer',
                        }}
                      >
                        <Space size={6}>
                          <PlusOutlined style={{ fontSize: 11, color: token.colorPrimary }} />
                          <Typography.Text
                            strong
                            style={{
                              fontFamily: token.fontFamilyCode,
                              fontSize: token.fontSizeSM,
                            }}
                          >
                            {trimmedQuery}
                          </Typography.Text>
                        </Space>
                        <Typography.Text
                          style={{ fontSize: token.fontSizeSM, color: token.colorPrimary }}
                        >
                          {t.versionPicker.useCustomTag}
                        </Typography.Text>
                      </Flex>
                    )}

                    {!trimmedQuery && displayedTags.length === 0 && (
                      <Empty
                        image={Empty.PRESENTED_IMAGE_SIMPLE}
                        description={t.versionPicker.emptyTags}
                        style={{ marginBlock: 20 }}
                      />
                    )}
                  </>
                )}
                </div>
              </div>
            </Col>

            {/* 右栏：更新完成后的提醒设置 */}
            <Col
              xs={24}
              md={10}
              style={{
                borderLeft: screens.md ? `1px solid ${token.colorSplit}` : 'none',
                paddingLeft: screens.md ? 20 : 10,
                display: 'flex',
                flexDirection: 'column',
                justifyContent: 'space-between',
                gap: 10,
              }}
            >
              <Flex vertical gap={8}>
                {candidateTracks.length >= 2 && (
                  <div
                    style={{
                      paddingBottom: 12,
                      marginBottom: 4,
                      borderBottom: `1px solid ${token.colorSplit}`,
                    }}
                  >
                    <Typography.Text
                      type="secondary"
                      style={{ fontSize: token.fontSizeSM, display: 'block', marginBottom: 8 }}
                    >
                      {t.versionPicker.candidatesHeader}
                    </Typography.Text>
                    <Flex wrap="wrap" gap={6}>
                      {candidateTracks.map((cand) => {
                        const active = selectedTag === cand.tag
                        return (
                          <Tooltip key={cand.kind} title={cand.tip}>
                            <Button
                              size="small"
                              type="default"
                              onClick={() => handlePickCandidateTrack(cand.tag)}
                              style={{
                                height: 'auto',
                                padding: '3px 8px',
                                display: 'inline-flex',
                                alignItems: 'center',
                                gap: 6,
                                borderColor: active
                                  ? token.colorPrimary
                                  : token.colorBorderSecondary,
                                background: active ? token.colorPrimaryBg : token.colorBgContainer,
                              }}
                            >
                              <Tag
                                color={cand.color}
                                style={{
                                  margin: 0,
                                  fontSize: 11,
                                  lineHeight: '16px',
                                  paddingInline: 5,
                                }}
                              >
                                {cand.label}
                              </Tag>
                              <span
                                style={{
                                  fontFamily: token.fontFamilyCode,
                                  fontSize: token.fontSizeSM,
                                  fontWeight: active ? 600 : 400,
                                  color: active ? token.colorPrimary : token.colorText,
                                }}
                              >
                                {cand.tag}
                              </span>
                            </Button>
                          </Tooltip>
                        )
                      })}
                    </Flex>
                  </div>
                )}

                <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                  {t.versionPicker.policyHeader}
                </Typography.Text>

                {/* 1. 正常提醒所有新版本 */}
                {renderRadioCard(
                  'all',
                  t.versionPicker.policyAllTitle,
                  isSelectedPrerelease
                    ? t.versionPicker.policyAllPrereleaseDesc
                    : t.versionPicker.policyAllDesc,
                )}

                {/* 2. 锁定前面的版本号（至少 2 段数字版本号时展示） */}
                {numericSegs.length >= 2 &&
                  renderRadioCard(
                    'prefix',
                    t.versionPicker.policyPrefixTitle,
                    null,
                    <LockableVersionBar
                      segments={numericSegs}
                      depth={safeLockDepth}
                      active={effectivePolicy === 'prefix'}
                      onDepthChange={(d) => {
                        selectPolicy('prefix')
                        setLockDepth(d)
                      }}
                    />,
                  )}

                {/* 3. 不再提醒更新 */}
                {renderRadioCard(
                  'forever',
                  t.versionPicker.policyForeverTitle,
                  t.versionPicker.policyForeverDesc,
                )}
              </Flex>
            </Col>
          </Row>

          {/* 底栏 */}
          <Flex
            wrap="wrap"
            align="center"
            justify="space-between"
            gap={8}
            style={{
              paddingTop: 14,
              borderTop: `1px solid ${token.colorSplit}`,
            }}
          >
            <div>
              {higherUnignoredTag && (
                <Checkbox
                  checked={skipHigherOnSubmit}
                  onChange={(e) => setSkipHigherOnSubmit(e.target.checked)}
                >
                  <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                    {t.versionPicker.skipHigherCheckboxBefore}
                    <Typography.Text code>{higherUnignoredTag}</Typography.Text>
                  </Typography.Text>
                </Checkbox>
              )}
            </div>
            <Space size={8}>
              <Button onClick={onClose}>{t.versionPicker.cancel}</Button>
              <Button
                type="primary"
                loading={submitting}
                disabled={!selectedTag}
                onClick={handleSubmitVersion}
              >
                {onPickOnly ? t.versionPicker.confirmPickOnly : t.versionPicker.confirmUpdate}
              </Button>
            </Space>
          </Flex>
        </>
      ) : (
        /* 右页签：按配置更新（支持单容器 YAML 与独立容器 docker run 双向可视化编辑） */
        <Flex vertical gap={12}>
          {loadingConfig ? (
            <Flex align="center" justify="center" gap={8} style={{ height: 220 }}>
              <Spin size="small" />
              <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                {isStandaloneConfigMode
                  ? t.versionPicker.loadingConfig
                  : t.projectUpdate.loadingCompose}
              </Typography.Text>
            </Flex>
          ) : !configEditable ? (
            <Alert
              type="info"
              showIcon
              title={
                configReason ||
                (isStandaloneConfigMode
                  ? t.versionPicker.configUneditable
                  : t.projectUpdate.uneditableReason)
              }
            />
          ) : !isStandaloneConfigMode ? (
            /* Case A：单容器 YAML 项目（或独立容器一键切换为 Compose 项目迁移态） */
            <>
              {migratedToCompose && (
                <div
                  style={{
                    padding: '10px 12px',
                    borderRadius: token.borderRadiusLG,
                    border: `1px solid ${token.colorBorderSecondary}`,
                    background: token.colorFillAlter,
                  }}
                >
                  <Flex align="center" justify="space-between" gap={10} wrap="wrap">
                    <Flex align="center" gap={8} style={{ flex: '1 1 320px', minWidth: 0 }}>
                      <Typography.Text
                        type="secondary"
                        style={{ fontSize: 12.5, fontWeight: 500, flexShrink: 0 }}
                      >
                        {t.createContainer.composeDirLabel}
                      </Typography.Text>
                      <Input
                        size="small"
                        value={migratedComposeDir}
                        onChange={(e) => {
                          const v = e.target.value
                          setMigratedComposeDir(v)
                          const clean = v.trim().replace(/\/+$/, '')
                          if (!envPathDirty && clean.startsWith('/')) {
                            setEnvPath(`${clean}/.env`)
                          }
                        }}
                        status={
                          !cleanMigratedDir || !cleanMigratedDir.startsWith('/')
                            ? 'error'
                            : undefined
                        }
                        placeholder={t.createContainer.composeDirPlaceholder}
                        style={{ flex: 1, minWidth: 0, fontFamily: token.fontFamilyCode }}
                        suffix={
                          app?.hostId ? (
                            <Tooltip title={t.createContainer.composeDirBrowseTip}>
                              <FolderOpenOutlined
                                onClick={() => setMigratedFolderPickerOpen(true)}
                                style={{ color: token.colorTextSecondary, cursor: 'pointer' }}
                              />
                            </Tooltip>
                          ) : null
                        }
                      />
                    </Flex>
                    <Typography.Link
                      style={{ fontSize: 12.5, flexShrink: 0 }}
                      onClick={() => setMigratedToCompose(false)}
                    >
                      {t.createContainer.migratedComposeBackBtn}
                    </Typography.Link>
                  </Flex>
                </div>
              )}

              {app && needYamlSaveChoice && (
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
                hostId={app?.hostId}
                hostName={yamlHostName || app?.hostName}
                excludeAppKey={app?.key}
                serviceStates={Object.fromEntries(
                  (app?.allServices?.length ? app.allServices : app?.services ?? [service]).map(
                    (s) => [s.name, s.state],
                  ),
                )}
                defaultServiceRunning={(service.state || '').trim().toLowerCase() === 'running'}
                composeBaseDir={composeBaseDir}
                defaultUploadDir={composeBaseDir}
                envPath={envPath || (composeBaseDir ? `${composeBaseDir}/.env` : '.env')}
                onChangeEnvPath={(nextPath) => {
                  setEnvPath(nextPath)
                  setEnvPathDirty(true)
                }}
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

              {!migratedToCompose && overwriteRisks.missingServices.length > 0 && (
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
          ) : (
            /* Case B：独立容器命令模式（上方 docker run 与下方表单实时双向同步） */
            origCmdCfg &&
            cmdCfg && (
              <ConfigVisualEditor
                mode="cmd"
                scene="update"
                hostId={app?.hostId}
                hostName={app?.hostName}
                dsmStandaloneRestricted={isDsmApiHost}
                onSwitchToCompose={handleSwitchStandaloneToComposeMigration}
                excludeAppKey={app?.key}
                defaultServiceRunning={(service.state || '').trim().toLowerCase() === 'running'}
                defaultUploadDir={`${(hostCreateEnvQuery.data?.suggestedDirs?.[0]?.path || '/volume1/docker').trim().replace(/\/+$/, '')}/${app?.name || appName || 'app'}`}
                textValue={cmdText}
                origTextValue={origCmdText}
                origConfigs={[origCmdCfg]}
                curConfigs={[cmdCfg]}
                onValidationChange={(blocked, summary) => {
                  setEditorHasBlockers(blocked)
                  setEditorBlockerSummary(summary)
                }}
                onChangeText={(nextText) => {
                  setCmdText(nextText)
                  setCmdCfg(parseDockerRunCommand(nextText, origCmdCfg.name))
                }}
                onChangeService={(_svcName, nextSvc) => {
                  setCmdCfg(nextSvc)
                  setCmdText(buildDockerRunCommand(nextSvc))
                }}
                onRestoreAllChangedValues={(restoredServices) => {
                  const first = restoredServices[0]
                  if (!first) return
                  setCmdCfg(first)
                  setCmdText(buildDockerRunCommand(first))
                }}
                onResetAll={() => {
                  setCmdCfg(cloneEditableConfig(origCmdCfg))
                  setCmdText(origCmdText)
                }}
              />
            )
          )}

          {/* 配置页签底栏 */}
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
                    ? t.composeSaveLocation.willSaveToHint.replace('{path}', effectiveYamlTargetFile)
                    : t.composeSaveLocation.mustPickHint
                  : t.projectUpdate.autoRollbackNote}
            </Typography.Text>
            <Space size={8}>
              <Button onClick={onClose}>{t.versionPicker.cancel}</Button>
              <Button
                type="primary"
                disabled={
                  !configEditable ||
                  loadingConfig ||
                  editorHasBlockers ||
                  (!isStandaloneConfigMode && !yamlText.trim()) ||
                  ((migratedToCompose || needYamlSaveChoice) && !effectiveYamlTargetFile) ||
                  (isStandaloneConfigMode && !cmdText.trim())
                }
                loading={submittingConfig}
                onClick={handleSubmitConfig}
              >
                {t.projectUpdate.submitYamlBtn}
              </Button>
            </Space>
          </Flex>
        </Flex>
      )}

      {app && (
        <DeleteAppModal
          open={Boolean(pendingRemovalConfirm)}
          appKey={app.key}
          appName={app.projectName || app.appName || app.name}
          hostName={app.hostName}
          source={app.source}
          composeRemoval={
            pendingRemovalConfirm
              ? {
                  removedServices: pendingRemovalConfirm.removedServices,
                  addedServices: pendingRemovalConfirm.addedServices,
                  newContent: yamlText,
                  onConfirm: async ({ deleteImages, fileIds }) => {
                    await executeYamlConfigOrPrompt({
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
      )}

      <StoppedUpdateModal
        open={Boolean(stoppedPending)}
        title={
          stoppedPending?.kind === 'yaml' && stoppedPending.title
            ? stoppedPending.title
            : t.lifecycle.stoppedSingleTitle
        }
        description={
          stoppedPending?.kind === 'yaml' && stoppedPending.description
            ? stoppedPending.description
            : t.lifecycle.stoppedSingleDesc.replace(
                '{name}',
                service.name && service.name !== 'main' ? service.name : appName,
              )
        }
        partial={stoppedPending?.kind === 'yaml' ? stoppedPending.partial : undefined}
        loadingChoice={stoppedChoiceLoading}
        onConfirm={async (startAfter) => {
          if (!stoppedPending) return
          if (stoppedPending.kind === 'version') {
            await doSubmitVersion(startAfter)
            return
          }
          if (stoppedPending.kind === 'standalone') {
            await doStandaloneSubmit(stoppedPending.payload, startAfter)
            return
          }
          setStoppedChoiceLoading(startAfter ? 'start' : 'keep')
          setSubmittingConfig(true)
          try {
            await submitYamlConfigWithOptions({
              ...stoppedPending.opts,
              startAfter,
            })
          } catch (e) {
            if (
              e instanceof ApiError &&
              e.code === 'compose_services_removed' &&
              e.removedServices?.length
            ) {
              setStoppedPending(null)
              setPendingRemovalConfirm({
                removedServices: e.removedServices,
                addedServices: e.addedServices ?? [],
              })
              return
            }
            showApiError(e)
          } finally {
            setStoppedChoiceLoading(null)
            setSubmittingConfig(false)
          }
        }}
        onCancel={() => setStoppedPending(null)}
      />

      {app?.key && migratedFolderPickerOpen && (
        <HostFolderPickerModal
          open={migratedFolderPickerOpen}
          appKey={app.key}
          hostId={app.hostId}
          pickMode="composeFile"
          allowCleanResiduals={false}
          hostName={app.hostName}
          projectName={app.name || appName}
          suggestedDirs={hostCreateEnvQuery.data?.suggestedDirs ?? []}
          initialFile={cleanMigratedDir ? `${cleanMigratedDir}/compose.yaml` : undefined}
          onClose={() => setMigratedFolderPickerOpen(false)}
          onConfirmFile={(filePath) => {
            const dir =
              filePath
                .replace(/\/compose\.ya?ml$/i, '')
                .replace(/\/docker-compose\.ya?ml$/i, '') || '/'
            const cleanPicked = dir.replace(/\/+$/, '') || '/'
            setMigratedComposeDir(dir)
            if (!envPathDirty || !envPath.trim()) {
              setEnvPath(`${cleanPicked === '/' ? '' : cleanPicked}/.env`)
            }
            setMigratedFolderPickerOpen(false)
          }}
        />
      )}

      <RegistryCredentialModal
        open={Boolean(pendingAuthResume)}
        trigger="update"
        pendingImage={pendingAuthResume?.image}
        authFailedWithSavedCred={Boolean(pendingAuthResume?.hasSavedCred)}
        existingCreds={regCredsQuery.data?.items ?? []}
        onClose={() => setPendingAuthResume(null)}
        onSaved={() => {
          const cb = pendingAuthResume?.resume
          setPendingAuthResume(null)
          void qc.invalidateQueries({ queryKey: ['regCreds'] })
          cb?.()
        }}
      />
    </Flex>
  )
}
