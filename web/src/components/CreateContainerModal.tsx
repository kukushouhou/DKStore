import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Alert,
  Button,
  Checkbox,
  Empty,
  Flex,
  Grid,
  Input,
  Modal,
  Progress,
  Space,
  Spin,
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
  CloseOutlined,
  DownOutlined,
  FolderOpenOutlined,
  LoadingOutlined,
  PlusOutlined,
  SearchOutlined,
  SyncOutlined,
} from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router'
import {
  api,
  showApiError,
  type DeleteFileItem,
  type HostItem,
  type HostRuntimeStat,
  type PublicRepoSearchItem,
  type ServiceEnvItem,
  type ServicePortItem,
  type ServiceVolumeItem,
  type SuggestedComposeDir,
} from '../api/client'
import { useI18n } from '../i18n'
import { useUIStore } from '../store/ui'
import { HostFolderPickerModal } from './ComposeSaveLocationBar'
import ConfigVisualEditor from './ConfigVisualEditor'
import {
  buildComposeYamlFromConfig,
  buildDockerRunCommand,
  cloneEditableConfig,
  deriveComposeProjectName,
  normalizeNetMode,
  normalizeRestart,
  parseComposeServices,
  parseDockerRunCommand,
  parseDotEnvText,
  patchComposeServiceInYaml,
  resolveComposeServiceImages,
  type EditableServiceConfig,
} from './configSync'
import HostCard from './HostCard'
import RegistryCredentialModal from './RegistryCredentialModal'
import {
  EXTRACT_BAR_COLOR,
  areJobLayersReadyForDisplay,
  getExtractTextColor,
  resolveJobProgressDisplay,
} from '../utils/pullProgress'

type SourceKind = 'image' | 'docker_run' | 'compose'
type RunMode = 'compose' | 'standalone'

const ENTITY_NAME_RE = /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/

function detectSourceKind(raw: string): SourceKind {
  const s = raw.trim()
  if (!s) return 'image'
  if (/^(?:sudo\s+)?docker\s+(?:container\s+)?run\b/i.test(s)) {
    return 'docker_run'
  }
  if (s.includes('\n') && /(?:^|\n)\s*services\s*:/m.test(s)) {
    return 'compose'
  }
  return 'image'
}

function splitImageRepoAndTag(raw: string): {
  repo: string
  explicitTag: string
  explicitDigest: string
} {
  const trimmed = raw.trim()
  if (!trimmed || /\s/.test(trimmed)) {
    return { repo: '', explicitTag: '', explicitDigest: '' }
  }
  const atIdx = trimmed.indexOf('@')
  const explicitDigest = atIdx >= 0 ? trimmed.slice(atIdx + 1).trim() : ''
  const clean = atIdx >= 0 ? trimmed.slice(0, atIdx).trim() : trimmed
  if (!clean) return { repo: '', explicitTag: '', explicitDigest: '' }
  const lastSlash = clean.lastIndexOf('/')
  const colonIdx = clean.indexOf(':', lastSlash + 1)
  if (colonIdx > 0) {
    return {
      repo: clean.slice(0, colonIdx).trim(),
      explicitTag: clean.slice(colonIdx + 1).trim(),
      explicitDigest,
    }
  }
  return { repo: clean, explicitTag: '', explicitDigest }
}

function deriveEntityNameFromImage(imageRef: string): string {
  const { repo } = splitImageRepoAndTag(imageRef)
  if (!repo) return 'my-app'
  const clean = repo
    .replace(/^docker\.io\/library\//i, '')
    .replace(/^docker\.io\//i, '')
    .replace(/^index\.docker\.io\/library\//i, '')
    .replace(/^index\.docker\.io\//i, '')
    .replace(/^ghcr\.io\//i, '')
    .replace(/^lscr\.io\//i, '')
    .replace(/^quay\.io\//i, '')
    .replace(/^library\//i, '')
  const segs = clean.split('/').filter(Boolean)
  const genericLeaf = new Set(['server', 'app', 'web', 'docker', 'container', 'service'])
  let candidate = segs[segs.length - 1] || 'my-app'
  if (segs.length >= 2 && genericLeaf.has(candidate.toLowerCase())) {
    const parent = segs[segs.length - 2]
    if (parent && parent.toLowerCase() !== 'linuxserver' && parent.toLowerCase() !== 'bitnami') {
      candidate = parent
    }
  }
  const sanitized = candidate
    .replace(/[^a-zA-Z0-9_.-]+/g, '-')
    .replace(/^[^a-zA-Z0-9]+/, '')
    .replace(/-+/g, '-')
  return sanitized || 'my-app'
}

function formatStarCount(stars: number): string {
  if (!stars || stars <= 0) return '0'
  if (stars >= 1000) {
    return `${(stars / 1000).toFixed(stars >= 10000 ? 1 : 1)}k`
  }
  return String(stars)
}

export default function CreateContainerModal() {
  const open = useUIStore((s) => s.createModalOpen)
  const initialHostId = useUIStore((s) => s.createInitialHostId)
  const closeCreateModal = useUIStore((s) => s.closeCreateModal)
  const screens = Grid.useBreakpoint()
  const [curStep, setCurStep] = useState<number>(1)

  const modalWidth = screens.md
    ? curStep === 4
      ? 'min(1180px, 94vw)'
      : 'min(940px, 94vw)'
    : '96vw'

  return (
    <Modal
      open={open}
      onCancel={closeCreateModal}
      footer={null}
      width={modalWidth}
      style={{ maxWidth: '96vw' }}
      destroyOnHidden
      closable={false}
      title={null}
      styles={{ body: { paddingTop: 6, paddingInline: screens.md ? undefined : 12 } }}
    >
      {open && (
        <CreateContainerModalBody
          key={initialHostId || 'default'}
          initialHostId={initialHostId}
          onStepChange={setCurStep}
          onClose={closeCreateModal}
        />
      )}
    </Modal>
  )
}

function CreateContainerModalBody({
  initialHostId,
  onStepChange,
  onClose,
}: {
  initialHostId: string | null
  onStepChange: (s: number) => void
  onClose: () => void
}) {
  const { token } = theme.useToken()
  const { locale, t } = useI18n()
  const screens = Grid.useBreakpoint()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const upsertUpdateJob = useUIStore((s) => s.upsertUpdateJob)
  const setActiveLogJobId = useUIStore((s) => s.setActiveLogJobId)

  const hostsQuery = useQuery({
    queryKey: ['hosts', locale],
    queryFn: api.listHosts,
  })
  const metricsQuery = useQuery({
    queryKey: ['host-metrics'],
    queryFn: () => api.listHostMetrics(),
    staleTime: 10000,
  })
  const regCredsQuery = useQuery({
    queryKey: ['regCreds'],
    queryFn: api.listRegCreds,
    staleTime: 30000,
  })

  const hosts = useMemo(() => hostsQuery.data?.items ?? [], [hostsQuery.data?.items])
  const onlineHosts = useMemo(() => hosts.filter((h) => h.status !== 'offline'), [hosts])
  const metricsMap = useMemo(() => {
    const map = new Map<string, HostRuntimeStat>()
    for (const m of metricsQuery.data?.items ?? []) {
      map.set(m.hostId, m)
    }
    return map
  }, [metricsQuery.data?.items])

  const [step, setStep] = useState<1 | 2 | 3 | 4 | 5>(1)
  const [maxReachedStep, setMaxReachedStep] = useState<number>(1)
  const [selectedHostId, setSelectedHostId] = useState<string>('')
  const initAppliedRef = useRef(false)

  useEffect(() => {
    onStepChange(step)
  }, [onStepChange, step])

  useEffect(() => {
    if (initAppliedRef.current || hostsQuery.isPending) return
    initAppliedRef.current = true
    if (initialHostId) {
      const matched = onlineHosts.find((h) => h.id === initialHostId)
      if (matched) {
        setSelectedHostId(matched.id)
        setStep(2)
        setMaxReachedStep(2)
        return
      }
    }
    if (onlineHosts.length === 1) {
      setSelectedHostId(onlineHosts[0].id)
      setStep(2)
      setMaxReachedStep(2)
    } else if (onlineHosts.length > 1) {
      setSelectedHostId(onlineHosts[0].id)
      setStep(1)
      setMaxReachedStep(1)
    }
  }, [hostsQuery.isPending, initialHostId, onlineHosts])

  const selectedHost: HostItem | undefined = useMemo(
    () => hosts.find((h) => h.id === selectedHostId),
    [hosts, selectedHostId],
  )

  // Step 2: 镜像来源输入、在线公开仓库搜索与智能标签解析
  const [rawSource, setRawSource] = useState('')
  const sourceKind = useMemo(() => detectSourceKind(rawSource), [rawSource])
  const parsedImageInput = useMemo(
    () =>
      sourceKind === 'image'
        ? splitImageRepoAndTag(rawSource)
        : { repo: '', explicitTag: '', explicitDigest: '' },
    [rawSource, sourceKind],
  )

  const [searchResults, setSearchResults] = useState<PublicRepoSearchItem[]>([])
  const [searchingRepos, setSearchingRepos] = useState(false)
  const pickedFromListRef = useRef(false)

  const [selectedTag, setSelectedTag] = useState('')
  const [tagDropdownOpen, setTagDropdownOpen] = useState(false)
  const [resolvingTag, setResolvingTag] = useState(false)
  const [resolvedHint, setResolvedHint] = useState('')
  const [tagPool, setTagPool] = useState<string[]>([])
  const [tagSearchLoading, setTagSearchLoading] = useState(false)
  const lastResolvedRepoRef = useRef<string>('')
  const userEditedTagRef = useRef(false)

  // 在线公开仓库搜索防抖（点击候选行切换已选仓库时保留当前候选列表不重搜闪烁）
  useEffect(() => {
    if (sourceKind !== 'image' || parsedImageInput.explicitTag) {
      setSearchResults([])
      setSearchingRepos(false)
      return
    }
    if (pickedFromListRef.current) {
      pickedFromListRef.current = false
      return
    }
    const q = parsedImageInput.repo.trim()
    if (q.length < 2) {
      setSearchResults([])
      setSearchingRepos(false)
      return
    }
    let cancelled = false
    setSearchingRepos(true)
    const timer = setTimeout(async () => {
      try {
        const res = await api.searchCreateRepos(q, selectedHostId || undefined)
        if (!cancelled) {
          setSearchResults(res.items ?? [])
        }
      } catch {
        if (!cancelled) setSearchResults([])
      } finally {
        if (!cancelled) setSearchingRepos(false)
      }
    }, 320)
    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [parsedImageInput.explicitTag, parsedImageInput.repo, selectedHostId, sourceKind])

  // 仅当镜像来源类型、仓库名或目标主机变化时重置远程标签搜索状态与候选池（编辑显式 :tag 时不打断远程搜索）
  useEffect(() => {
    userEditedTagRef.current = false
    tagSearchSeqRef.current += 1
    if (handleTagSearch.current) {
      clearTimeout(handleTagSearch.current)
      handleTagSearch.current = null
    }
    setTagSearchLoading(false)
    setTagPool([])
  }, [sourceKind, parsedImageInput.repo, selectedHostId])

  // 当输入镜像名但未指定 :tag / @digest 时，自动探测 :latest 是否存在，不存在则选最新正式版（绝不提前硬编码填入 latest）
  useEffect(() => {
    if (sourceKind !== 'image') {
      setResolvingTag(false)
      setResolvedHint('')
      lastResolvedRepoRef.current = ''
      return
    }
    const { repo, explicitTag, explicitDigest } = parsedImageInput
    if (!repo) {
      setSelectedTag('')
      setResolvingTag(false)
      setResolvedHint('')
      lastResolvedRepoRef.current = ''
      return
    }
    if (explicitTag || explicitDigest) {
      setSelectedTag(explicitTag)
      setResolvingTag(false)
      setResolvedHint('')
      lastResolvedRepoRef.current = `${repo}::explicit`
      return
    }

    const resolveKey = `${selectedHostId}::${repo}`
    if (lastResolvedRepoRef.current === resolveKey) return

    let cancelled = false
    userEditedTagRef.current = false
    setResolvingTag(true)
    setSelectedTag('')
    setResolvedHint('')
    const timer = setTimeout(async () => {
      try {
        const res = await api.resolveCreateTag(repo, selectedHostId || undefined)
        if (cancelled) return
        lastResolvedRepoRef.current = resolveKey
        const chosen = res.selectedTag || 'latest'
        if (!userEditedTagRef.current) {
          setSelectedTag(chosen)
        }
        if (res.tags && res.tags.length > 0) {
          setTagPool(res.tags)
        } else {
          setTagPool([chosen])
        }
        if (res.reason === 'unreachable_fallback') {
          setResolvedHint(t.createContainer.resolvedFallbackHint)
        } else if (res.latestExists && chosen === 'latest') {
          setResolvedHint(t.createContainer.resolvedLatestHint)
        } else {
          setResolvedHint(t.createContainer.resolvedStableHint.replace('{tag}', chosen))
        }
      } catch {
        if (!cancelled) {
          if (!userEditedTagRef.current) {
            setSelectedTag('latest')
          }
          setTagPool(['latest'])
          setResolvedHint(t.createContainer.resolvedFallbackHint)
        }
      } finally {
        if (!cancelled) setResolvingTag(false)
      }
    }, 380)
    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [
    parsedImageInput,
    selectedHostId,
    sourceKind,
    t.createContainer.resolvedFallbackHint,
    t.createContainer.resolvedLatestHint,
    t.createContainer.resolvedStableHint,
  ])

  const handleTagSearch = useRef<ReturnType<typeof setTimeout> | null>(null)
  const tagSearchSeqRef = useRef(0)
  const triggerRemoteTagSearch = (q: string) => {
    const repo = parsedImageInput.repo
    if (!repo) return
    if (handleTagSearch.current) clearTimeout(handleTagSearch.current)
    const seq = ++tagSearchSeqRef.current
    handleTagSearch.current = setTimeout(async () => {
      setTagSearchLoading(true)
      try {
        const res = await api.searchCreateTags(repo, {
          hostId: selectedHostId || undefined,
          q,
        })
        if (seq !== tagSearchSeqRef.current) return
        const names = (res.items ?? []).map((i) => i.tag).filter(Boolean)
        if (names.length > 0) {
          setTagPool(
            q.trim()
              ? Array.from(new Set(names))
              : Array.from(new Set([selectedTag, ...names].filter(Boolean))),
          )
        }
      } catch {
        // ignore
      } finally {
        if (seq === tagSearchSeqRef.current) {
          setTagSearchLoading(false)
        }
      }
    }, 260)
  }

  const parsedComposePreview = useMemo(
    () => (sourceKind === 'compose' ? parseComposeServices(rawSource) : []),
    [rawSource, sourceKind],
  )

  // Step 3: 运行模式与目标机器位置
  const [runMode, setRunMode] = useState<RunMode>('compose')
  const [entityName, setEntityName] = useState('')
  const [entityNameDirty, setEntityNameDirty] = useState(false)
  const [composeDir, setComposeDir] = useState('')
  const [folderPickerOpen, setFolderPickerOpen] = useState(false)
  const [suggestedDirs, setSuggestedDirs] = useState<SuggestedComposeDir[]>([])
  const [hostVolumes, setHostVolumes] = useState<string[]>([])
  const [loadingStep4, setLoadingStep4] = useState(false)
  type ResidualCleanChoiceState = {
    hostId: string
    projectName: string
    forDir: string
    cleanResiduals: boolean
    cleanVolumeNames: string[]
  }
  const [residualCleanChoice, setResidualCleanChoice] = useState<ResidualCleanChoiceState | null>(
    null,
  )
  const [step3ResidualPrompt, setStep3ResidualPrompt] = useState<{
    dir: string
    orphanVolumes: DeleteFileItem[]
    selectedVolumes: string[]
    fromStep4?: boolean
  } | null>(null)
  const lastCheckedComposeDirRef = useRef<string>('')
  const isResidualChoiceValid = (
    hostIdVal: string,
    projName: string,
    dir: string,
    choice: ResidualCleanChoiceState | null = residualCleanChoice,
  ) =>
    Boolean(
      choice &&
        choice.hostId === hostIdVal &&
        choice.projectName === projName &&
        choice.forDir === dir,
    )
  const listJoiner = locale === 'zh-CN' ? '、' : ', '

  // 预取目标机器快捷目录与已有数据卷列表供第 3/4 步使用
  useEffect(() => {
    setSuggestedDirs([])
    setHostVolumes([])
    setResidualCleanChoice(null)
    lastCheckedComposeDirRef.current = ''
    if (!selectedHostId) return
    let cancelled = false
    ;(async () => {
      try {
        const env = await api.getHostCreateEnv(selectedHostId)
        if (!cancelled) {
          setSuggestedDirs(env.suggestedDirs ?? [])
          setHostVolumes(env.volumes ?? [])
        }
      } catch {
        // ignore
      }
    })()
    return () => {
      cancelled = true
    }
  }, [selectedHostId])

  // Step 4: 参数配置状态
  const [yamlText, setYamlText] = useState('')
  const [origYamlText, setOrigYamlText] = useState('')
  const [envText, setEnvText] = useState('')
  const [origEnvText, setOrigEnvText] = useState('')
  const [envPath, setEnvPath] = useState('')
  const [envPathDirty, setEnvPathDirty] = useState(false)
  const lastPreparedRawRef = useRef<string>('')
  const [pendingAuthImage, setPendingAuthImage] = useState('')
  const [pendingAuthHasSavedCred, setPendingAuthHasSavedCred] = useState(false)
  const [cmdCfg, setCmdCfg] = useState<EditableServiceConfig | null>(null)
  const [origCmdCfg, setOrigCmdCfg] = useState<EditableServiceConfig | null>(null)
  const [cmdText, setCmdText] = useState('')
  const [origCmdText, setOrigCmdText] = useState('')
  const [startAfterCreate, setStartAfterCreate] = useState(true)
  const [editorHasBlockers, setEditorHasBlockers] = useState(false)
  const [editorBlockerSummary, setEditorBlockerSummary] = useState('')
  const [switchedFromStandaloneStep4, setSwitchedFromStandaloneStep4] = useState(false)
  const [submittingInstall, setSubmittingInstall] = useState(false)
  const preparedSignatureRef = useRef<string>('')
  const preparedBaseSigRef = useRef<string>('')
  const preparedNameDirRef = useRef<{ name: string; dir: string; cleanResiduals: boolean }>({
    name: '',
    dir: '',
    cleanResiduals: false,
  })
  const lastDefaultRunModeSourceRef = useRef<SourceKind | ''>('')

  // Step 5: 实时安装进度状态
  const [createdJobId, setCreatedJobId] = useState<string>('')
  const liveJob = useUIStore((s) => (createdJobId ? s.updateQueueJobs[createdJobId] : undefined))

  const curYamlConfigs = useMemo(
    () => (runMode === 'compose' && yamlText ? parseComposeServices(yamlText) : []),
    [runMode, yamlText],
  )
  const origYamlConfigs = useMemo(
    () => (runMode === 'compose' && origYamlText ? parseComposeServices(origYamlText) : []),
    [origYamlText, runMode],
  )

  const fullImageRef = useMemo(() => {
    if (sourceKind !== 'image') return ''
    const { repo, explicitTag, explicitDigest } = parsedImageInput
    if (!repo) return ''
    if (explicitDigest) {
      const tg = (explicitTag || selectedTag).trim()
      return tg ? `${repo}:${tg}@${explicitDigest}` : `${repo}@${explicitDigest}`
    }
    const tg = (explicitTag || selectedTag || 'latest').trim()
    return `${repo}:${tg}`
  }, [parsedImageInput, selectedTag, sourceKind])

  const advanceFromStep1 = () => {
    if (!selectedHostId) return
    setStep(2)
    setMaxReachedStep((m) => Math.max(m, 2))
  }

  const advanceFromStep2 = () => {
    const trimmed = rawSource.trim()
    if (!trimmed) {
      message.warning(t.createContainer.step2EmptyErr)
      return
    }
    if (sourceKind === 'compose') {
      if (parsedComposePreview.length === 0) {
        message.warning(t.createContainer.step2EmptyErr)
        return
      }
      setRunMode('compose')
      lastDefaultRunModeSourceRef.current = 'compose'
      if (!entityNameDirty || !entityName.trim()) {
        setEntityName(deriveComposeProjectName(trimmed))
      }
    } else if (sourceKind === 'docker_run') {
      const parsedRun = parseDockerRunCommand(trimmed, '')
      if (!parsedRun.image) {
        message.warning(t.createContainer.step2EmptyErr)
        return
      }
      if (lastDefaultRunModeSourceRef.current !== 'docker_run') {
        setRunMode('standalone')
        lastDefaultRunModeSourceRef.current = 'docker_run'
      }
      if (!entityNameDirty || !entityName.trim()) {
        setEntityName(
          parsedRun.name && ENTITY_NAME_RE.test(parsedRun.name)
            ? parsedRun.name
            : deriveEntityNameFromImage(parsedRun.image),
        )
      }
    } else {
      if (!parsedImageInput.repo) {
        message.warning(t.createContainer.step2EmptyErr)
        return
      }
      if (lastDefaultRunModeSourceRef.current !== 'image') {
        setRunMode('compose')
        lastDefaultRunModeSourceRef.current = 'image'
      }
      if (!entityNameDirty || !entityName.trim()) {
        setEntityName(deriveEntityNameFromImage(parsedImageInput.repo))
      }
    }
    setStep(3)
    setMaxReachedStep((m) => Math.max(m, 3))
  }

  const advanceFromStep3 = async (
    bypassResidualCheck = false,
    choiceOverride?: ResidualCleanChoiceState | null,
  ) => {
    const activeChoice = choiceOverride !== undefined ? choiceOverride : residualCleanChoice
    const cleanName = entityName.trim()
    if (!cleanName || !ENTITY_NAME_RE.test(cleanName)) {
      message.warning(t.createContainer.step3MissingNameErr)
      return
    }
    const effectiveMode: RunMode = sourceKind === 'compose' ? 'compose' : runMode
    const cleanDir = composeDir.trim().replace(/\/+$/, '')
    if (effectiveMode === 'compose' && (!cleanDir || !cleanDir.startsWith('/'))) {
      message.warning(t.createContainer.step3MissingDirErr)
      return
    }

    const checkSig = `${selectedHostId}|${cleanName}|${cleanDir}`
    if (
      effectiveMode === 'compose' &&
      selectedHostId &&
      !bypassResidualCheck &&
      !isResidualChoiceValid(selectedHostId, cleanName, cleanDir, activeChoice)
    ) {
      setLoadingStep4(true)
      try {
        const chk = await api.checkHostComposeDir(selectedHostId, cleanName, cleanDir, '')
        if (!chk.writable) {
          message.warning(t.composeSaveLocation.errDirNotWritable)
          return
        }
        if (chk.existKind === 'other_running') {
          message.error(
            t.composeSaveLocation.errInUseRunning.replace('{owner}', chk.owner || ''),
          )
          return
        }
        const vols = chk.orphanVolumes ?? []
        if (
          (chk.existKind === 'same' ||
            chk.existKind === 'other_untracked' ||
            chk.existKind === 'other_stopped') &&
          (chk.hasCompose || chk.hasEnv || vols.length > 0)
        ) {
          const defaults = vols.filter((v) => !v.protected && v.defaultSelect).map((v) => v.path)
          setStep3ResidualPrompt({
            dir: cleanDir,
            orphanVolumes: vols,
            selectedVolumes: defaults,
          })
          return
        }
        lastCheckedComposeDirRef.current = checkSig
      } catch {
        // NOTE: 新路径尚不存在或预检接口瞬时异常时直接放行，由创建阶段兜底处理，不卡死向导。
      } finally {
        setLoadingStep4(false)
      }
    } else if (effectiveMode === 'compose' && bypassResidualCheck) {
      lastCheckedComposeDirRef.current = checkSig
    }

    const cleanResiduals =
      effectiveMode === 'compose' &&
      isResidualChoiceValid(selectedHostId, cleanName, cleanDir, activeChoice) &&
      Boolean(activeChoice?.cleanResiduals)

    const baseSig = JSON.stringify({
      hostId: selectedHostId,
      sourceKind,
      raw: rawSource.trim(),
      tag: selectedTag,
      mode: effectiveMode,
    })
    const sig = JSON.stringify({
      baseSig,
      name: cleanName,
      dir: cleanDir,
      cleanResiduals,
    })

    if (preparedSignatureRef.current === sig) {
      setStep(4)
      setMaxReachedStep((m) => Math.max(m, 4))
      return
    }

    // 若仅在第 3 步修改了项目名/容器名、存放目录或残留清理选项（镜像、来源与运行方式未变），保留第 4 步已填写的参数而不重头覆盖
    if (preparedBaseSigRef.current === baseSig) {
      const prevName = preparedNameDirRef.current.name
      const prevDir = preparedNameDirRef.current.dir
      const prevCleanResiduals = preparedNameDirRef.current.cleanResiduals
      if (effectiveMode === 'compose') {
        if (!envPathDirty || !envPath.trim() || (prevDir && envPath.trim() === `${prevDir}/.env`)) {
          setEnvPath(`${cleanDir}/.env`)
        }
        const nameChanged = Boolean(prevName && prevName !== cleanName)
        const dirChanged = Boolean(prevDir && cleanDir && prevDir !== cleanDir)
        if (sourceKind !== 'compose' && yamlText && (nameChanged || dirChanged)) {
          const escPrev = prevName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
          const renameYaml = (src: string) => {
            let next = src
            if (nameChanged) {
              next = next
                .replace(new RegExp(`^(\\s{2})${escPrev}:`, 'm'), () => `  ${cleanName}:`)
                .replace(
                  new RegExp(`^(\\s+container_name:\\s*)${escPrev}(\\s*)$`, 'm'),
                  (_, p1: string, p2: string) => `${p1}${cleanName}${p2}`,
                )
            }
            if (dirChanged) {
              next = next.split(`${prevDir}/`).join(`${cleanDir}/`)
            }
            return next
          }
          setYamlText((cur) => renameYaml(cur))
          setOrigYamlText((cur) => renameYaml(cur))
        }
        if (envText === origEnvText) {
          if (cleanResiduals) {
            setEnvText('')
            setOrigEnvText('')
          } else if ((dirChanged || prevCleanResiduals) && selectedHostId && cleanDir) {
            setLoadingStep4(true)
            try {
              const existingEnv = await api.readHostFile(selectedHostId, `${cleanDir}/.env`)
              const content = existingEnv?.content || ''
              setEnvText(content)
              setOrigEnvText(content)
            } catch {
              setEnvText('')
              setOrigEnvText('')
            } finally {
              setLoadingStep4(false)
            }
          }
        }
      } else if (cmdCfg) {
        const nextCmd = cloneEditableConfig(cmdCfg)
        if (!nextCmd.name.trim() || nextCmd.name.trim() === prevName) {
          nextCmd.name = cleanName
        }
        setCmdCfg(nextCmd)
        setCmdText(buildDockerRunCommand(nextCmd))
        if (origCmdCfg) {
          const nextOrig = cloneEditableConfig(origCmdCfg)
          if (!nextOrig.name.trim() || nextOrig.name.trim() === prevName) {
            nextOrig.name = cleanName
          }
          setOrigCmdCfg(nextOrig)
          setOrigCmdText(buildDockerRunCommand(nextOrig))
        }
      }
      preparedSignatureRef.current = sig
      preparedNameDirRef.current = { name: cleanName, dir: cleanDir, cleanResiduals }
      setStep(4)
      setMaxReachedStep((m) => Math.max(m, 4))
      return
    }

    setLoadingStep4(true)
    try {
      const curRaw = rawSource.trim()
      if (effectiveMode === 'compose' && (!envPathDirty || !envPath.trim())) {
        setEnvPath(`${cleanDir}/.env`)
      }
      if (lastPreparedRawRef.current !== curRaw) {
        lastPreparedRawRef.current = curRaw
        setEnvText('')
        setOrigEnvText('')
      }
      // 保留旧数据覆盖安装时，提前读取目标目录已有 .env，避免以空串提交把线上 .env 截断为 0 字节
      const keepExistingEnv = effectiveMode === 'compose' && selectedHostId && !cleanResiduals
      if (keepExistingEnv) {
        try {
          const existingEnv = await api.readHostFile(selectedHostId, `${cleanDir}/.env`)
          if (existingEnv?.content) {
            setEnvText(existingEnv.content)
            setOrigEnvText(existingEnv.content)
          } else if (envText === origEnvText) {
            setEnvText('')
            setOrigEnvText('')
          }
        } catch {
          if (envText === origEnvText) {
            setEnvText('')
            setOrigEnvText('')
          }
        }
      } else if (cleanResiduals && envText === origEnvText) {
        setEnvText('')
        setOrigEnvText('')
      }
      setSwitchedFromStandaloneStep4(false)
      if (sourceKind === 'compose') {
        const initYaml = curRaw
        setYamlText(initYaml)
        setOrigYamlText(initYaml)
      } else if (sourceKind === 'docker_run') {
        const parsed = parseDockerRunCommand(rawSource.trim(), cleanName)
        parsed.name = cleanName
        if (!parsed.restartPolicy) parsed.restartPolicy = 'unless-stopped'
        if (effectiveMode === 'compose') {
          const genYaml = buildComposeYamlFromConfig(cleanName, parsed, {
            externalVolumes: new Set(hostVolumes),
          })
          setYamlText(genYaml)
          setOrigYamlText(genYaml)
        } else {
          const genCmd = buildDockerRunCommand(parsed)
          setCmdCfg(parsed)
          setOrigCmdCfg(cloneEditableConfig(parsed))
          setCmdText(genCmd)
          setOrigCmdText(genCmd)
        }
      } else {
        // 单镜像模式：读取 OCI 镜像默认暴露端口、声明卷与环境变量
        let defPorts: ServicePortItem[] = []
        let defVols: ServiceVolumeItem[] = []
        let defEnvs: ServiceEnvItem[] = []
        try {
          const defs = await api.getCreateImageDefaults(fullImageRef, selectedHostId || undefined)
          defPorts = (defs.exposedPorts ?? []).map((p) => ({
            hostPort: p.hostPort || p.containerPort,
            containerPort: p.containerPort,
            protocol: (p.protocol || 'tcp').toLowerCase(),
          }))
          const usedLeaves = new Set<string>()
          defVols = (defs.volumes ?? []).map((volPath) => {
            const cPath = volPath || '/data'
            const segs = cPath
              .split('/')
              .filter(Boolean)
              .map((s) => s.replace(/[^a-zA-Z0-9_.-]+/g, '-'))
              .filter(Boolean)
            const baseLeaf = segs[segs.length - 1] || 'data'
            let subLeaf = baseLeaf
            if (usedLeaves.has(subLeaf.toLowerCase())) {
              const parentLeaf = segs.length >= 2 ? `${segs[segs.length - 2]}-${baseLeaf}` : ''
              if (parentLeaf && !usedLeaves.has(parentLeaf.toLowerCase())) {
                subLeaf = parentLeaf
              } else {
                let seq = 2
                while (usedLeaves.has(`${baseLeaf}-${seq}`.toLowerCase())) seq += 1
                subLeaf = `${baseLeaf}-${seq}`
              }
            }
            usedLeaves.add(subLeaf.toLowerCase())
            const defaultHostPath =
              effectiveMode === 'compose' && cleanDir ? `${cleanDir}/${subLeaf}` : ''
            return {
              hostPath: defaultHostPath,
              containerPath: cPath,
              mode: 'rw',
            }
          })
          defEnvs = (defs.env ?? []).map((e) => ({
            key: e.key,
            value: e.value,
          }))
        } catch {
          // 读取镜像元数据超时或失败时静默降级为空默认项，绝不阻塞配置页
        }

        const baseCfg: EditableServiceConfig = {
          name: cleanName,
          image: fullImageRef,
          networkMode: 'bridge',
          restartPolicy: 'unless-stopped',
          user: '',
          privileged: false,
          capAdd: [],
          hostname: '',
          extraHosts: [],
          extraFlags: [],
          cmdArgs: [],
          envs: defEnvs,
          ports: defPorts,
          volumes: defVols,
          devices: [],
        }

        if (effectiveMode === 'compose') {
          const genYaml = buildComposeYamlFromConfig(cleanName, baseCfg)
          setYamlText(genYaml)
          setOrigYamlText(genYaml)
        } else {
          const genCmd = buildDockerRunCommand(baseCfg)
          setCmdCfg(baseCfg)
          setOrigCmdCfg(cloneEditableConfig(baseCfg))
          setCmdText(genCmd)
          setOrigCmdText(genCmd)
        }
      }

      preparedBaseSigRef.current = baseSig
      preparedNameDirRef.current = { name: cleanName, dir: cleanDir, cleanResiduals }
      preparedSignatureRef.current = sig
      setStep(4)
      setMaxReachedStep((m) => Math.max(m, 4))
    } finally {
      setLoadingStep4(false)
    }
  }

  const handleInstallSubmit = async (choiceOverride?: ResidualCleanChoiceState | null) => {
    const activeChoice = choiceOverride !== undefined ? choiceOverride : residualCleanChoice
    if (!selectedHostId || editorHasBlockers) return
    const effectiveMode: RunMode = sourceKind === 'compose' ? 'compose' : runMode
    const cleanName = entityName.trim()

    setSubmittingInstall(true)
    try {
      const targetImages =
        effectiveMode === 'compose'
          ? resolveComposeServiceImages(yamlText, parseDotEnvText(envText))
          : cmdCfg?.image.trim()
            ? [cmdCfg.image.trim()]
            : []
      if (targetImages.length > 0) {
        try {
          const authCheck = await api.checkImagesAuth(selectedHostId, targetImages)
          const missingAuth = (authCheck.items ?? []).find((it) => it.authRequired)
          if (missingAuth) {
            setPendingAuthHasSavedCred(Boolean(missingAuth.hasSavedCred))
            setPendingAuthImage(missingAuth.image)
            return
          }
        } catch {
          // 网络抖动无法预检时放行交由安装任务执行兜底
        }
      }

      if (effectiveMode === 'compose') {
        const cleanDir = composeDir.trim().replace(/\/+$/, '')
        if (!cleanDir || !cleanDir.startsWith('/')) {
          message.warning(t.createContainer.step3MissingDirErr)
          return
        }
        // 若在第 4 步切换为 Compose 或修改了目录且尚未预检，则提交前补做目录预检
        const checkSig = `${selectedHostId}|${cleanName}|${cleanDir}`
        if (
          lastCheckedComposeDirRef.current !== checkSig &&
          !isResidualChoiceValid(selectedHostId, cleanName, cleanDir, activeChoice)
        ) {
          try {
            const chk = await api.checkHostComposeDir(selectedHostId, cleanName, cleanDir, '')
            if (!chk.writable) {
              message.warning(t.composeSaveLocation.errDirNotWritable)
              return
            }
            if (chk.existKind === 'other_running') {
              message.error(
                t.composeSaveLocation.errInUseRunning.replace('{owner}', chk.owner || ''),
              )
              return
            }
            const vols = chk.orphanVolumes ?? []
            if (
              (chk.existKind === 'same' ||
                chk.existKind === 'other_untracked' ||
                chk.existKind === 'other_stopped') &&
              (chk.hasCompose || chk.hasEnv || vols.length > 0)
            ) {
              const defaults = vols
                .filter((v) => !v.protected && v.defaultSelect)
                .map((v) => v.path)
              setStep3ResidualPrompt({
                dir: cleanDir,
                orphanVolumes: vols,
                selectedVolumes: defaults,
                fromStep4: true,
              })
              return
            }
            lastCheckedComposeDirRef.current = checkSig
          } catch {
            // NOTE: 目录预检瞬时异常时直接放行，由后端创建流程兜底。
          }
        }
        const shouldSendEnv = envText !== origEnvText || envText.trim() !== ''
        const finalEnvPath = (envPath.trim() || `${cleanDir}/.env`).trim()
        const shouldClean =
          isResidualChoiceValid(selectedHostId, cleanName, cleanDir, activeChoice) &&
          Boolean(activeChoice?.cleanResiduals)
        const res = await api.createAppCompose({
          hostId: selectedHostId,
          projectName: cleanName,
          composePath: `${cleanDir}/compose.yaml`,
          content: yamlText,
          envPath: shouldSendEnv ? finalEnvPath : undefined,
          envContent: shouldSendEnv ? envText : undefined,
          cleanResiduals: shouldClean ? true : undefined,
          cleanVolumeNames: shouldClean ? activeChoice?.cleanVolumeNames : undefined,
          startAfter: startAfterCreate,
        })
        setResidualCleanChoice(null)
        if (res.job) {
          upsertUpdateJob(res.job)
          setCreatedJobId(res.job.id)
          setStep(5)
        }
      } else {
        if (!cmdCfg) return
        const cmdNetMode = normalizeNetMode(cmdCfg.networkMode)
        const cleanedPorts =
          cmdNetMode === 'host' || cmdNetMode === 'none'
            ? []
            : cmdCfg.ports
                .filter((p) => p.hostPort.trim() || p.containerPort.trim())
                .map((p) => ({
                  ...(p.hostIp ? { hostIp: p.hostIp } : {}),
                  hostPort: p.hostPort.trim(),
                  containerPort: p.containerPort.trim(),
                  protocol: (p.protocol || 'tcp').toLowerCase(),
                }))
        const cleanedVols = cmdCfg.volumes
          .filter((v) => v.hostPath.trim() || v.containerPath.trim())
          .map((v) => ({
            hostPath: v.hostPath.trim(),
            containerPath: v.containerPath.trim(),
            mode: v.mode || 'rw',
          }))
        const cleanedEnvs = cmdCfg.envs
          .filter((e) => e.key.trim())
          .map((e) => ({ key: e.key.trim(), value: e.value }))
        const cleanedDevs = cmdCfg.devices
          .filter((d) => d.hostPath.trim())
          .map((d) => ({
            hostPath: d.hostPath.trim(),
            containerPath: (d.containerPath || d.hostPath).trim(),
            ...(d.permissions ? { permissions: d.permissions } : {}),
          }))

        const res = await api.createAppStandalone({
          hostId: selectedHostId,
          containerName: cmdCfg.name.trim() || cleanName,
          imageRef: cmdCfg.image.trim(),
          env: cleanedEnvs,
          ports: cleanedPorts,
          volumes: cleanedVols,
          devices: cleanedDevs,
          networkMode: cmdNetMode || 'bridge',
          restartPolicy: normalizeRestart(cmdCfg.restartPolicy) || 'no',
          user: cmdCfg.user.trim(),
          privileged: cmdCfg.privileged,
          capAdd: cmdCfg.capAdd,
          hostname: cmdCfg.hostname.trim(),
          extraHosts: cmdCfg.extraHosts,
          cmd: cmdCfg.cmdArgs.length > 0 ? cmdCfg.cmdArgs : undefined,
          startAfter: startAfterCreate,
        })
        if (res.job) {
          upsertUpdateJob(res.job)
          setCreatedJobId(res.job.id)
          setStep(5)
        }
      }
      void qc.invalidateQueries({ queryKey: ['updates'] })
    } catch (e) {
      showApiError(e)
    } finally {
      setSubmittingInstall(false)
    }
  }

  // 当安装成功时自动刷新容器与更新概览缓存
  const refreshedAfterDoneRef = useRef(false)
  useEffect(() => {
    if (liveJob?.status === 'succeeded' && !refreshedAfterDoneRef.current) {
      refreshedAfterDoneRef.current = true
      void qc.invalidateQueries({ queryKey: ['containers'] })
      void qc.invalidateQueries({ queryKey: ['containers-fast'] })
      void qc.invalidateQueries({ queryKey: ['containers-cached'] })
      void qc.invalidateQueries({ queryKey: ['overview'] })
    }
  }, [liveJob?.status, qc])

  const stepSummaries = useMemo(() => {
    const s1 = selectedHost?.name || ''
    let s2 = ''
    if (maxReachedStep > 2 || step > 2) {
      if (sourceKind === 'compose') {
        s2 = `compose.yaml (${parsedComposePreview.length})`
      } else if (sourceKind === 'docker_run') {
        const p = parseDockerRunCommand(rawSource, '')
        s2 = p.image || 'docker run'
      } else {
        s2 = fullImageRef
      }
    }
    let s3 = ''
    if (maxReachedStep > 3 || step > 3) {
      const effMode = sourceKind === 'compose' ? 'compose' : runMode
      s3 = `${effMode === 'compose' ? 'Compose' : 'docker run'} · ${entityName.trim()}`
    }
    return { 1: s1, 2: s2, 3: s3, 4: '' }
  }, [entityName, fullImageRef, maxReachedStep, parsedComposePreview.length, rawSource, runMode, selectedHost?.name, sourceKind, step])

  const renderStepper = () => {
    const stepsList: Array<{ num: 1 | 2 | 3 | 4; title: string; summary: string }> = [
      { num: 1, title: t.createContainer.step1Title, summary: stepSummaries[1] },
      { num: 2, title: t.createContainer.step2Title, summary: stepSummaries[2] },
      { num: 3, title: t.createContainer.step3Title, summary: stepSummaries[3] },
      { num: 4, title: t.createContainer.step4Title, summary: stepSummaries[4] },
    ]
    return (
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: screens.md ? 'repeat(4, minmax(0, 1fr))' : 'repeat(2, minmax(0, 1fr))',
          gap: 8,
          padding: '10px 12px',
          borderRadius: token.borderRadiusLG,
          background: token.colorFillAlter,
          border: `1px solid ${token.colorBorderSecondary}`,
        }}
      >
        {stepsList.map((item) => {
          const active = step === item.num
          const completed = item.num < step || (item.num <= maxReachedStep && item.num !== step)
          const clickable =
            !loadingStep4 &&
            !submittingInstall &&
            item.num !== step &&
            (item.num < step || (item.num === step + 1 && item.num <= maxReachedStep))
          const handleStepClick = () => {
            if (!clickable) return
            if (item.num < step) {
              if (step === 4) {
                setSwitchedFromStandaloneStep4(false)
              }
              setStep(item.num)
            } else if (step === 1 && item.num === 2) {
              advanceFromStep1()
            } else if (step === 2 && item.num === 3) {
              advanceFromStep2()
            } else if (step === 3 && item.num === 4) {
              void advanceFromStep3()
            }
          }
          return (
            <div
              key={item.num}
              role={clickable ? 'button' : undefined}
              tabIndex={clickable ? 0 : undefined}
              onClick={handleStepClick}
              onKeyDown={(e) => {
                if (clickable && (e.key === 'Enter' || e.key === ' ')) {
                  e.preventDefault()
                  handleStepClick()
                }
              }}
              style={{
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                padding: '6px 10px',
                borderRadius: token.borderRadius,
                background: active ? token.colorBgContainer : 'transparent',
                border: `1px solid ${active ? token.colorPrimaryBorder : 'transparent'}`,
                cursor: clickable ? 'pointer' : 'default',
                minWidth: 0,
                transition: 'all 0.15s ease',
              }}
            >
              <span
                style={{
                  width: 22,
                  height: 22,
                  borderRadius: '50%',
                  display: 'inline-flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  fontSize: 12,
                  fontWeight: 600,
                  flexShrink: 0,
                  background: active
                    ? token.colorPrimary
                    : completed
                      ? token.colorPrimaryBg
                      : token.colorFillSecondary,
                  color: active
                    ? '#fff'
                    : completed
                      ? token.colorPrimary
                      : token.colorTextTertiary,
                }}
              >
                {completed && !active ? <CheckOutlined style={{ fontSize: 11 }} /> : item.num}
              </span>
              <div style={{ minWidth: 0, flex: 1 }}>
                <Typography.Text
                  strong={active}
                  style={{
                    fontSize: 13,
                    display: 'block',
                    lineHeight: 1.25,
                    color: active
                      ? token.colorText
                      : completed
                        ? token.colorText
                        : token.colorTextTertiary,
                  }}
                  ellipsis
                >
                  {item.title}
                </Typography.Text>
                {item.summary && (
                  <Typography.Text
                    type="secondary"
                    style={{
                      fontSize: 11,
                      display: 'block',
                      lineHeight: 1.25,
                      fontFamily: item.num >= 2 ? token.fontFamilyCode : undefined,
                    }}
                    ellipsis={{ tooltip: item.summary }}
                  >
                    {item.summary}
                  </Typography.Text>
                )}
              </div>
            </div>
          )
        })}
      </div>
    )
  }

  const renderStep5Progress = () => {
    const status = liveJob?.status ?? 'running'
    const rawPhase =
      liveJob?.phase && liveJob.phase !== 'done' ? liveJob.phase : liveJob?.progress?.phase
    const phase = rawPhase || 'precheck'
    const pct =
      status === 'succeeded'
        ? 100
        : Math.max(0, Math.min(99, liveJob?.progress?.percent ?? 0))

    const step1State: 'done' | 'active' | 'error' =
      status === 'queued'
        ? 'active'
        : status === 'failed' && phase === 'precheck'
          ? 'error'
          : phase === 'precheck' && status === 'running'
            ? 'active'
            : 'done'
    const step2State: 'wait' | 'done' | 'active' | 'error' =
      status === 'queued' || step1State !== 'done'
        ? 'wait'
        : status === 'failed' && phase === 'pulling'
          ? 'error'
          : phase === 'pulling' && status === 'running'
            ? 'active'
            : 'done'
    const step3State: 'wait' | 'done' | 'active' | 'error' =
      status === 'queued' || step2State !== 'done'
        ? 'wait'
        : status === 'succeeded'
          ? 'done'
          : status === 'failed'
            ? 'error'
            : 'active'

    const renderCheckIcon = (st: 'wait' | 'done' | 'active' | 'error') => {
      if (st === 'done') {
        return <CheckCircleFilled style={{ color: token.colorSuccess, fontSize: 16 }} />
      }
      if (st === 'error') {
        return <CloseCircleFilled style={{ color: token.colorError, fontSize: 16 }} />
      }
      if (st === 'active') {
        return <SyncOutlined spin style={{ color: token.colorPrimary, fontSize: 16 }} />
      }
      return (
        <span
          style={{
            width: 16,
            height: 16,
            borderRadius: '50%',
            border: `1.5px solid ${token.colorBorder}`,
            display: 'inline-block',
          }}
        />
      )
    }

    const rawTotalLayers = liveJob?.progress?.totalLayers ?? 0
    const totalLayers =
      rawTotalLayers > 0 &&
      (!(liveJob?.progress?.layers && liveJob.progress.layers.length > 0) ||
        areJobLayersReadyForDisplay(liveJob))
        ? rawTotalLayers
        : 0
    const completedLayers = liveJob?.progress?.completedLayers ?? 0
    const progInfo = liveJob
      ? resolveJobProgressDisplay(liveJob, t)
      : { isExtractingStage: false, phaseText: '', byteText: '' }
    const extractTextColor = getExtractTextColor(token.colorBgContainer)

    return (
      <Flex vertical gap={16} style={{ paddingTop: 4 }}>
        <div
          style={{
            padding: '16px 18px',
            borderRadius: token.borderRadiusLG,
            border: `1px solid ${
              status === 'failed'
                ? token.colorErrorBorder
                : status === 'succeeded'
                  ? token.colorSuccessBorder
                  : token.colorBorderSecondary
            }`,
            background: token.colorFillAlter,
          }}
        >
          <Flex align="center" justify="space-between" gap={12} style={{ marginBottom: 10 }}>
            <Space size={8}>
              {status === 'succeeded' ? (
                <CheckCircleFilled style={{ color: token.colorSuccess, fontSize: 18 }} />
              ) : status === 'failed' ? (
                <CloseCircleFilled style={{ color: token.colorError, fontSize: 18 }} />
              ) : (
                <SyncOutlined spin style={{ color: token.colorPrimary, fontSize: 18 }} />
              )}
              <Typography.Text strong style={{ fontSize: 15 }}>
                {status === 'succeeded'
                  ? t.createContainer.installSucceededTitle
                  : status === 'failed'
                    ? t.createContainer.installFailedTitle
                    : t.createContainer.installProgressTitle.replace('{name}', entityName.trim())}
              </Typography.Text>
            </Space>
            {selectedHost && (
              <Tag variant="filled" style={{ margin: 0 }}>
                {selectedHost.name}
              </Tag>
            )}
          </Flex>

          <Progress
            percent={pct}
            strokeColor={
              status === 'running' && progInfo.isExtractingStage ? EXTRACT_BAR_COLOR : undefined
            }
            status={
              status === 'failed' ? 'exception' : status === 'succeeded' ? 'success' : 'active'
            }
            size="small"
          />

          {status === 'running' && (totalLayers > 0 || Boolean(progInfo.byteText)) && (
            <Typography.Text
              type={progInfo.isExtractingStage ? undefined : 'secondary'}
              strong={progInfo.isExtractingStage}
              style={{
                fontSize: 12,
                display: 'block',
                marginTop: 4,
                fontVariantNumeric: 'tabular-nums',
                color: progInfo.isExtractingStage ? extractTextColor : undefined,
              }}
            >
              {progInfo.phaseText}
              {progInfo.byteText ? ` · ${progInfo.byteText}` : ''}
              {totalLayers > 0
                ? ` (${t.home.layerStat
                    .replace('{done}', String(completedLayers))
                    .replace('{total}', String(totalLayers))})`
                : ''}
            </Typography.Text>
          )}

          <Flex vertical gap={10} style={{ marginTop: 14 }}>
            {[
              { state: step1State, label: t.createContainer.installStepPrepare },
              { state: step2State, label: t.createContainer.installStepPull },
              { state: step3State, label: t.createContainer.installStepCreate },
            ].map((row, idx) => (
              <Flex key={idx} align="center" gap={10}>
                {renderCheckIcon(row.state)}
                <Typography.Text
                  style={{
                    fontSize: 13,
                    color:
                      row.state === 'wait'
                        ? token.colorTextTertiary
                        : row.state === 'error'
                          ? token.colorError
                          : token.colorText,
                    fontWeight: row.state === 'active' ? 500 : 400,
                  }}
                >
                  {row.label}
                </Typography.Text>
              </Flex>
            ))}
          </Flex>
        </div>

        {status === 'failed' && liveJob?.errorMsg && (
          <Alert type="error" showIcon title={liveJob.errorMsg} />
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
          <Button
            onClick={() => {
              if (createdJobId) setActiveLogJobId(createdJobId)
            }}
          >
            {t.createContainer.installViewLogsBtn}
          </Button>

          <Space size={8}>
            {status === 'running' || status === 'queued' ? (
              <Button type="primary" onClick={onClose}>
                {t.createContainer.installBackgroundBtn}
              </Button>
            ) : status === 'failed' ? (
              <>
                <Button onClick={onClose}>{t.createContainer.cancelBtn}</Button>
                <Button
                  type="primary"
                  onClick={() => {
                    refreshedAfterDoneRef.current = false
                    setStep(4)
                  }}
                >
                  {t.createContainer.installRetryEditBtn}
                </Button>
              </>
            ) : (
              <>
                <Button onClick={onClose}>{t.detail.closeBtn}</Button>
                <Button
                  type="primary"
                  onClick={() => {
                    onClose()
                    navigate('/containers')
                  }}
                >
                  {t.createContainer.installGoContainersBtn}
                </Button>
              </>
            )}
          </Space>
        </Flex>
      </Flex>
    )
  }

  const effectiveMode: RunMode = sourceKind === 'compose' ? 'compose' : runMode
  const cleanComposeDir = composeDir.trim().replace(/\/+$/, '')
  const isDsmApiHost = Boolean(
    selectedHost?.kind === 'synology' && selectedHost?.transport === 'dsm_api',
  )

  const handleSwitchStandaloneToCompose = () => {
    if (!cmdCfg) return
    const cleanName = entityName.trim() || cmdCfg.name.trim() || 'my-app'
    let targetDir = cleanComposeDir
    if (!targetDir || !targetDir.startsWith('/')) {
      const baseRoot = (suggestedDirs[0]?.path || '/volume1/docker').trim().replace(/\/+$/, '')
      targetDir = `${baseRoot || '/volume1/docker'}/${cleanName}`
      setComposeDir(targetDir)
    }
    if (!envPathDirty || !envPath.trim()) {
      setEnvPath(`${targetDir}/.env`)
    }
    const genYaml = buildComposeYamlFromConfig(cleanName, cmdCfg, {
      externalVolumes: new Set(hostVolumes),
    })
    setYamlText(genYaml)
    setOrigYamlText(genYaml)
    setRunMode('compose')
    setSwitchedFromStandaloneStep4(true)
    setEditorHasBlockers(false)
    setEditorBlockerSummary('')
    const nextBaseSig = JSON.stringify({
      hostId: selectedHostId,
      sourceKind,
      raw: rawSource.trim(),
      tag: selectedTag,
      mode: 'compose',
    })
    preparedBaseSigRef.current = nextBaseSig
    preparedNameDirRef.current = { name: cleanName, dir: targetDir, cleanResiduals: false }
    preparedSignatureRef.current = JSON.stringify({
      baseSig: nextBaseSig,
      name: cleanName,
      dir: targetDir,
      cleanResiduals: false,
    })
    message.success(t.createContainer.switchedToComposeToast)
  }

  return (
    <>
      <Flex vertical gap={16}>
        {/* 顶栏标题 + 关闭按钮 */}
        <Flex
          align="center"
          justify="space-between"
          style={{
            paddingBottom: 10,
            borderBottom: `1px solid ${token.colorSplit}`,
          }}
        >
          <Space size={8} align="center">
            <Typography.Title level={5} style={{ margin: 0 }}>
              {t.createContainer.modalTitle}
            </Typography.Title>
            {step >= 2 && step <= 4 && selectedHost && (
              <Tag variant="filled" style={{ margin: 0 }}>
                {selectedHost.name}
              </Tag>
            )}
          </Space>
          <Button
            type="text"
            size="small"
            icon={<CloseOutlined />}
            onClick={onClose}
            aria-label={t.createContainer.cancelBtn}
          />
        </Flex>

        {/* 顶部 4 步进度条（安装进度态隐藏） */}
        {step <= 4 && renderStepper()}

        {/* 第 1 步：选择设备 */}
        {step === 1 && (
          <Flex vertical gap={14}>
            <Typography.Text strong style={{ fontSize: 14 }}>
              {t.createContainer.step1Heading}
            </Typography.Text>

            {hostsQuery.isPending ? (
              <Flex justify="center" style={{ padding: 40 }}>
                <Spin />
              </Flex>
            ) : onlineHosts.length === 0 ? (
              <Empty description={t.createContainer.step1Empty} style={{ paddingBlock: 24 }}>
                <Button
                  type="primary"
                  icon={<PlusOutlined />}
                  onClick={() => {
                    onClose()
                    navigate('/hosts')
                  }}
                >
                  {t.home.emptyNoHostsBtn}
                </Button>
              </Empty>
            ) : (
              <div
                style={{
                  display: 'grid',
                  gridTemplateColumns: screens.md ? 'repeat(2, minmax(0, 1fr))' : 'minmax(0, 1fr)',
                  gap: 12,
                }}
              >
                {hosts.map((h) => {
                  const offline = h.status === 'offline'
                  return (
                    <div key={h.id} style={{ minWidth: 0 }}>
                      <HostCard
                        host={h}
                        metric={metricsMap.get(h.id)}
                        mode="small"
                        selected={selectedHostId === h.id}
                        onSelect={() => {
                          if (!offline && selectedHostId !== h.id) {
                            setSelectedHostId(h.id)
                            setMaxReachedStep((m) => Math.min(m, 1))
                          }
                        }}
                      />
                    </div>
                  )
                })}
              </div>
            )}

            <Flex
              justify="space-between"
              align="center"
              gap={8}
              style={{
                paddingTop: 12,
                borderTop: `1px solid ${token.colorSplit}`,
              }}
            >
              <Typography.Text type="secondary" ellipsis style={{ fontSize: 13 }}>
                {selectedHost ? (
                  <>
                    <span>{t.createContainer.targetMachineLabel}</span>
                    <Typography.Text strong>{selectedHost.name}</Typography.Text>
                  </>
                ) : null}
              </Typography.Text>
              <Space size={8} style={{ flexShrink: 0 }}>
                <Button onClick={onClose}>{t.createContainer.cancelBtn}</Button>
                <Button
                  type="primary"
                  disabled={!selectedHostId || onlineHosts.length === 0}
                  onClick={advanceFromStep1}
                >
                  {t.createContainer.nextBtn}
                </Button>
              </Space>
            </Flex>
          </Flex>
        )}

        {/* 第 2 步：镜像来源（严格对齐 v26 定稿：首行镜像输入 + 右侧同行版本胶囊，下方展开标签面板，最下方在线仓库候选） */}
        {step === 2 && (
          <Flex vertical gap={12}>
            <Flex align="center" justify="space-between" wrap="wrap" gap={8}>
              <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                {t.createContainer.step2Heading}
              </Typography.Text>
              {rawSource.trim() && (
                <Tag color="blue" variant="filled" style={{ margin: 0 }}>
                  {sourceKind === 'compose'
                    ? t.createContainer.detectedBadgeCompose
                    : sourceKind === 'docker_run'
                      ? t.createContainer.detectedBadgeDockerRun
                      : t.createContainer.detectedBadgeImage}
                </Tag>
              )}
            </Flex>

            {/* 首行：镜像输入与版本按钮左右同行并排（粘贴多行命令或 YAML 时左侧自动多行展开） */}
            <Flex gap={8} align="flex-start" wrap={screens.xs ? 'wrap' : 'nowrap'}>
              <Input.TextArea
                value={rawSource}
                onChange={(e) => {
                  pickedFromListRef.current = false
                  setRawSource(e.target.value)
                  setMaxReachedStep((m) => Math.min(m, 2))
                }}
                autoSize={{
                  minRows: sourceKind === 'image' && !rawSource.includes('\n') ? 1 : 3,
                  maxRows: 8,
                }}
                placeholder={t.createContainer.step2Placeholder}
                style={{
                  flex: 1,
                  minWidth: 0,
                  fontFamily: token.fontFamilyCode,
                  fontSize: 13,
                }}
              />

              {sourceKind === 'image' && Boolean(parsedImageInput.repo) && (
                <Button
                  onClick={() => {
                    const nextOpen = !tagDropdownOpen
                    setTagDropdownOpen(nextOpen)
                    if (nextOpen) {
                      triggerRemoteTagSearch('')
                    }
                  }}
                  style={{
                    flexShrink: 0,
                    fontFamily: token.fontFamilyCode,
                    fontSize: 13,
                    borderColor: tagDropdownOpen ? token.colorPrimary : undefined,
                  }}
                >
                  <Space size={6}>
                    {resolvingTag && !(parsedImageInput.explicitTag || selectedTag) ? (
                      <>
                        <LoadingOutlined style={{ color: token.colorPrimary, fontSize: 12 }} />
                        <span>{t.createContainer.resolvingLatestText}</span>
                      </>
                    ) : (
                      <>
                        <span style={{ color: token.colorTextSecondary }}>
                          {t.createContainer.versionBtnPrefix}
                        </span>
                        <Typography.Text strong style={{ fontFamily: token.fontFamilyCode }}>
                          {parsedImageInput.explicitTag || selectedTag || 'latest'}
                        </Typography.Text>
                        <DownOutlined
                          style={{
                            fontSize: 10,
                            color: token.colorTextTertiary,
                            transform: tagDropdownOpen ? 'rotate(180deg)' : undefined,
                            transition: 'transform 0.15s ease',
                          }}
                        />
                      </>
                    )}
                  </Space>
                </Button>
              )}
            </Flex>

            {/* 点击右侧版本按钮时，紧贴在首行正下方展开手动版本输入与快捷标签胶囊 */}
            {sourceKind === 'image' && Boolean(parsedImageInput.repo) && tagDropdownOpen && (
              <div
                style={{
                  padding: 12,
                  borderRadius: token.borderRadiusLG,
                  border: `1px solid ${token.colorPrimary}`,
                  background: token.colorFillAlter,
                }}
              >
                <Flex vertical gap={8}>
                  {resolvedHint && (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      {resolvedHint}
                    </Typography.Text>
                  )}
                  <Input
                    value={parsedImageInput.explicitTag || selectedTag}
                    placeholder={t.createContainer.tagSelectPlaceholder}
                    suffix={tagSearchLoading ? <LoadingOutlined /> : undefined}
                    style={{ fontFamily: token.fontFamilyCode, fontSize: 13 }}
                    onChange={(e) => {
                      userEditedTagRef.current = true
                      const val = e.target.value
                      if (parsedImageInput.explicitTag || parsedImageInput.explicitDigest) {
                        const digestSuffix = parsedImageInput.explicitDigest
                          ? `@${parsedImageInput.explicitDigest}`
                          : ''
                        if (!val) {
                          // 在版本面板手动清空显式标签时锁定当前仓库的自动探测键，避免 380ms 后被自动覆写回 latest
                          lastResolvedRepoRef.current = `${selectedHostId}::${parsedImageInput.repo}`
                          setSelectedTag('')
                        }
                        setRawSource(
                          val ? `${parsedImageInput.repo}:${val}${digestSuffix}` : `${parsedImageInput.repo}${digestSuffix}`,
                        )
                      } else {
                        setSelectedTag(val)
                      }
                      setMaxReachedStep((m) => Math.min(m, 2))
                      triggerRemoteTagSearch(val)
                    }}
                  />
                  {tagPool.length > 0 && (
                    <Flex
                      wrap="wrap"
                      gap={6}
                      style={{ maxHeight: 132, overflowY: 'auto', paddingTop: 2 }}
                    >
                      {tagPool.map((tg) => {
                        const curTag = parsedImageInput.explicitTag || selectedTag
                        const isPicked = curTag === tg
                        return (
                          <Button
                            key={tg}
                            size="small"
                            type={isPicked ? 'primary' : 'default'}
                            onClick={() => {
                              userEditedTagRef.current = true
                              if (parsedImageInput.explicitTag || parsedImageInput.explicitDigest) {
                                const digestSuffix = parsedImageInput.explicitDigest
                                  ? `@${parsedImageInput.explicitDigest}`
                                  : ''
                                setRawSource(`${parsedImageInput.repo}:${tg}${digestSuffix}`)
                              } else {
                                setSelectedTag(tg)
                              }
                              setMaxReachedStep((m) => Math.min(m, 2))
                              setTagDropdownOpen(false)
                            }}
                            style={{ fontFamily: token.fontFamilyCode, fontSize: 12 }}
                          >
                            {tg}
                          </Button>
                        )
                      })}
                    </Flex>
                  )}
                </Flex>
              </div>
            )}

            {/* 未展开面板但自动回退匹配了非 latest 正式版时，紧跟首行下方显示一行轻量提示 */}
            {sourceKind === 'image' &&
              Boolean(parsedImageInput.repo) &&
              !tagDropdownOpen &&
              !resolvingTag &&
              resolvedHint &&
              (parsedImageInput.explicitTag || selectedTag) !== 'latest' && (
                <Typography.Text type="secondary" style={{ fontSize: 12, marginTop: -4 }}>
                  {resolvedHint}
                </Typography.Text>
              )}

            {/* 最下方：在线公开仓库搜索候选列表（右侧显示 已选 / 选择） */}
            {sourceKind === 'image' &&
              !parsedImageInput.explicitTag &&
              (searchingRepos || searchResults.length > 0) && (
                <div
                  style={{
                    borderRadius: token.borderRadiusLG,
                    border: `1px solid ${token.colorBorderSecondary}`,
                    background: token.colorBgContainer,
                    overflow: 'hidden',
                  }}
                >
                  <Flex
                    align="center"
                    justify="space-between"
                    style={{
                      padding: '7px 12px',
                      background: token.colorFillAlter,
                      borderBottom: `1px solid ${token.colorBorderSecondary}`,
                    }}
                  >
                    <Space size={6}>
                      <SearchOutlined style={{ fontSize: 12, color: token.colorTextTertiary }} />
                      <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                        {searchingRepos
                          ? t.createContainer.onlineSearchLoading
                          : t.createContainer.onlineSearchHeader}
                      </Typography.Text>
                    </Space>
                    {searchingRepos && <Spin size="small" />}
                  </Flex>

                  <div style={{ maxHeight: 220, overflowY: 'auto' }}>
                    {searchResults.map((item, idx) => {
                      const active = parsedImageInput.repo === item.repo
                      return (
                        <div
                          key={item.repo}
                          role="button"
                          tabIndex={0}
                          onClick={() => {
                            lastResolvedRepoRef.current = ''
                            pickedFromListRef.current = true
                            setRawSource(item.repo)
                            setMaxReachedStep((m) => Math.min(m, 2))
                            if (!entityNameDirty) {
                              setEntityName(deriveEntityNameFromImage(item.repo))
                            }
                          }}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter' || e.key === ' ') {
                              e.preventDefault()
                              lastResolvedRepoRef.current = ''
                              pickedFromListRef.current = true
                              setRawSource(item.repo)
                              setMaxReachedStep((m) => Math.min(m, 2))
                              if (!entityNameDirty) {
                                setEntityName(deriveEntityNameFromImage(item.repo))
                              }
                            }
                          }}
                          style={{
                            padding: '9px 14px',
                            cursor: 'pointer',
                            background: active ? token.colorFillAlter : 'transparent',
                            borderBottom:
                              idx === searchResults.length - 1
                                ? 'none'
                                : `1px solid ${token.colorBorderSecondary}`,
                          }}
                        >
                          <Flex align="center" justify="space-between" gap={12}>
                            <div style={{ minWidth: 0, flex: 1 }}>
                              <Space size={8} wrap>
                                <Typography.Text
                                  strong
                                  style={{
                                    fontFamily: token.fontFamilyCode,
                                    fontSize: 13,
                                    color: active ? token.colorPrimary : token.colorText,
                                  }}
                                >
                                  {item.repo}
                                </Typography.Text>
                                {item.official && (
                                  <Tag
                                    color="blue"
                                    variant="filled"
                                    style={{ margin: 0, fontSize: 11, lineHeight: '18px' }}
                                  >
                                    {t.createContainer.onlineSearchOfficialBadge}
                                  </Tag>
                                )}
                                {(item.stars ?? 0) > 0 && (
                                  <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                                    {`${t.createContainer.repoStarsPrefix}${formatStarCount(item.stars ?? 0)}`}
                                  </Typography.Text>
                                )}
                              </Space>
                              {item.description && (
                                <Typography.Text
                                  type="secondary"
                                  ellipsis={{ tooltip: item.description }}
                                  style={{ fontSize: 12, display: 'block', marginTop: 2 }}
                                >
                                  {item.description}
                                </Typography.Text>
                              )}
                            </div>

                            <Typography.Text
                              style={{
                                fontSize: 12,
                                flexShrink: 0,
                                fontWeight: active ? 600 : 400,
                                color: active ? token.colorPrimary : token.colorTextSecondary,
                              }}
                            >
                              {active
                                ? t.createContainer.repoSelectedText
                                : t.createContainer.repoSelectAction}
                            </Typography.Text>
                          </Flex>
                        </div>
                      )
                    })}
                  </div>
                </div>
              )}

            {/* 多容器 Compose 识别提示 */}
            {sourceKind === 'compose' && parsedComposePreview.length > 0 && (
              <Alert
                type="info"
                showIcon
                title={t.createContainer.multiServiceDetectedHint
                  .replace('{n}', String(parsedComposePreview.length))
                  .replace('{names}', parsedComposePreview.map((s) => s.name).join(', '))}
              />
            )}

            <Flex
              justify="space-between"
              align="center"
              gap={8}
              style={{
                paddingTop: 12,
                borderTop: `1px solid ${token.colorSplit}`,
              }}
            >
              <div>
                {hosts.length > 1 && (
                  <Button onClick={() => setStep(1)}>{t.createContainer.prevBtn}</Button>
                )}
              </div>
              <Space size={8}>
                <Button onClick={onClose}>{t.createContainer.cancelBtn}</Button>
                <Button
                  type="primary"
                  disabled={
                    !rawSource.trim() ||
                    (sourceKind === 'image' &&
                      (!parsedImageInput.repo ||
                        (!parsedImageInput.explicitDigest &&
                          ((resolvingTag && !parsedImageInput.explicitTag) ||
                            !(parsedImageInput.explicitTag || selectedTag).trim()))))
                  }
                  onClick={advanceFromStep2}
                >
                  {t.createContainer.nextBtn}
                </Button>
              </Space>
            </Flex>
          </Flex>
        )}

        {/* 第 3 步：模式与位置（严格对齐 v26 定稿：CSS Grid 等高双列模式卡片 + Compose 下名称与存放目录双列并排） */}
        {step === 3 && (
          <Flex vertical gap={16}>
            {sourceKind === 'compose' && (
              <Typography.Text strong style={{ fontSize: 14 }}>
                {t.createContainer.step3HeadingLocOnly}
              </Typography.Text>
            )}

            {/* 当第 2 步粘贴的是 compose.yaml 时隐藏运行模式选择，直接填写项目名与存放文件夹 */}
            {sourceKind !== 'compose' && (
              <div>
                <Typography.Text
                  type="secondary"
                  style={{ fontSize: 12, fontWeight: 500, display: 'block', marginBottom: 8 }}
                >
                  {t.createContainer.runModeLabel}
                </Typography.Text>
                <div
                  style={{
                    display: 'grid',
                    gridTemplateColumns: screens.md ? 'repeat(2, minmax(0, 1fr))' : 'minmax(0, 1fr)',
                    gap: 12,
                  }}
                >
                  {(
                    [
                      {
                        key: 'compose' as const,
                        title: t.createContainer.modeComposeTitle,
                        desc: t.createContainer.modeComposeDesc,
                        synoBadge:
                          selectedHost?.kind === 'synology'
                            ? t.createContainer.modeComposeSynoBadge
                            : '',
                      },
                      {
                        key: 'standalone' as const,
                        title: t.createContainer.modeStandaloneTitle,
                        desc: t.createContainer.modeStandaloneDesc,
                        synoBadge: '',
                      },
                    ] as const
                  ).map((opt) => {
                    const active = runMode === opt.key
                    return (
                      <div
                        key={opt.key}
                        role="radio"
                        aria-checked={active}
                        tabIndex={0}
                        onClick={() => {
                          if (runMode !== opt.key) {
                            setRunMode(opt.key)
                            setSwitchedFromStandaloneStep4(false)
                            setMaxReachedStep((m) => Math.min(m, 3))
                          }
                        }}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            if (runMode !== opt.key) {
                              setRunMode(opt.key)
                              setSwitchedFromStandaloneStep4(false)
                              setMaxReachedStep((m) => Math.min(m, 3))
                            }
                          }
                        }}
                        style={{
                          boxSizing: 'border-box',
                          padding: '14px',
                          borderRadius: token.borderRadiusLG,
                          border: active
                            ? `2px solid ${token.colorPrimary}`
                            : `1.5px solid ${token.colorBorderSecondary}`,
                          background: active ? token.colorPrimaryBg : token.colorBgContainer,
                          cursor: 'pointer',
                          transition: 'border-color 0.15s ease, background-color 0.15s ease',
                          display: 'flex',
                          alignItems: 'flex-start',
                          gap: 10,
                        }}
                      >
                        <span
                          style={{
                            width: 16,
                            height: 16,
                            marginTop: 2,
                            borderRadius: '50%',
                            border: `1.5px solid ${
                              active ? token.colorPrimary : token.colorTextQuaternary
                            }`,
                            background: active ? token.colorPrimary : 'transparent',
                            color: '#fff',
                            display: 'inline-flex',
                            alignItems: 'center',
                            justifyContent: 'center',
                            fontSize: 10,
                            flexShrink: 0,
                          }}
                        >
                          {active && <CheckOutlined />}
                        </span>
                        <div style={{ minWidth: 0, flex: 1 }}>
                          <Flex align="center" gap={8} wrap="wrap">
                            <Typography.Text strong style={{ fontSize: 13.5 }}>
                              {opt.title}
                            </Typography.Text>
                            {opt.synoBadge && (
                              <Tag color="blue" variant="filled" style={{ margin: 0, fontSize: 11 }}>
                                {opt.synoBadge}
                              </Tag>
                            )}
                          </Flex>
                          <Typography.Text
                            type="secondary"
                            style={{ fontSize: 12, display: 'block', marginTop: 4, lineHeight: 1.5 }}
                          >
                            {opt.desc}
                          </Typography.Text>
                        </div>
                      </div>
                    )
                  })}
                </div>

                {runMode === 'standalone' &&
                  selectedHost?.kind === 'synology' &&
                  selectedHost?.transport === 'dsm_api' && (
                  <Typography.Text
                    type="secondary"
                    style={{ fontSize: 12, display: 'block', marginTop: 8 }}
                  >
                    {t.createContainer.modeStandaloneSynoNote}
                  </Typography.Text>
                )}
              </div>
            )}

            {/* Compose 模式：项目名称 与 目标机器存放文件夹 双列并排；独立单容器模式：容器名称 */}
            {effectiveMode === 'compose' ? (
              <div
                style={{
                  display: 'grid',
                  gridTemplateColumns: screens.md ? 'repeat(2, minmax(0, 1fr))' : 'minmax(0, 1fr)',
                  gap: 14,
                  alignItems: 'start',
                }}
              >
                <div>
                  <Typography.Text
                    type="secondary"
                    style={{ fontSize: 12, fontWeight: 500, display: 'block', marginBottom: 6 }}
                  >
                    {t.createContainer.projectNameLabel}
                  </Typography.Text>
                  <Input
                    value={entityName}
                    onChange={(e) => {
                      const nextName = e.target.value
                      setEntityName(nextName)
                      setEntityNameDirty(true)
                      setMaxReachedStep((m) => Math.min(m, 3))
                      if (
                        residualCleanChoice &&
                        residualCleanChoice.projectName !== nextName.trim()
                      ) {
                        setResidualCleanChoice(null)
                      }
                    }}
                    status={
                      entityName.trim() && !ENTITY_NAME_RE.test(entityName.trim())
                        ? 'error'
                        : undefined
                    }
                    placeholder={t.createContainer.projectNamePlaceholder}
                    style={{ fontFamily: token.fontFamilyCode }}
                  />
                </div>

                <div>
                  <Typography.Text
                    type="secondary"
                    style={{ fontSize: 12, fontWeight: 500, display: 'block', marginBottom: 6 }}
                  >
                    {t.createContainer.composeDirLabel}
                  </Typography.Text>
                  <Input
                    value={composeDir}
                    onChange={(e) => {
                      const nextVal = e.target.value
                      setComposeDir(nextVal)
                      setMaxReachedStep((m) => Math.min(m, 3))
                      const nextClean = nextVal.trim().replace(/\/+$/, '')
                      if (residualCleanChoice && residualCleanChoice.forDir !== nextClean) {
                        setResidualCleanChoice(null)
                      }
                    }}
                    placeholder={t.createContainer.composeDirPlaceholder}
                    style={{ fontFamily: token.fontFamilyCode }}
                    suffix={
                      <Tooltip title={t.createContainer.composeDirBrowseTip}>
                        <Button
                          type="text"
                          size="small"
                          icon={<FolderOpenOutlined />}
                          onClick={() => setFolderPickerOpen(true)}
                          aria-label={t.createContainer.composeDirBrowseTip}
                          style={{
                            width: 24,
                            height: 24,
                            minWidth: 24,
                            padding: 0,
                            color: token.colorTextSecondary,
                          }}
                        />
                      </Tooltip>
                    }
                  />
                  {cleanComposeDir && cleanComposeDir.startsWith('/') && (
                    <Typography.Text
                      type="secondary"
                      style={{
                        fontSize: 12,
                        display: 'block',
                        marginTop: 6,
                        fontFamily: token.fontFamilyCode,
                      }}
                    >
                      {t.createContainer.composeSavePreview.replace(
                        '{path}',
                        `${cleanComposeDir}/compose.yaml`,
                      )}
                    </Typography.Text>
                  )}
                  {isResidualChoiceValid(selectedHostId, entityName.trim(), cleanComposeDir) &&
                    residualCleanChoice?.cleanResiduals && (
                      <Typography.Text
                        style={{
                          fontSize: 12,
                          display: 'block',
                          marginTop: 4,
                          color: token.colorPrimary,
                        }}
                      >
                        {t.createContainer.composeCleanInstallHint.replace(
                          '{volPart}',
                          residualCleanChoice.cleanVolumeNames.length > 0
                            ? t.createContainer.composeCleanInstallVolPart.replace(
                                '{n}',
                                String(residualCleanChoice.cleanVolumeNames.length),
                              )
                            : '',
                        )}
                      </Typography.Text>
                    )}
                </div>
              </div>
            ) : (
              <div>
                <Typography.Text
                  type="secondary"
                  style={{ fontSize: 12, fontWeight: 500, display: 'block', marginBottom: 6 }}
                >
                  {t.createContainer.containerNameLabel}
                </Typography.Text>
                <Input
                  value={entityName}
                  onChange={(e) => {
                    setEntityName(e.target.value)
                    setEntityNameDirty(true)
                    setMaxReachedStep((m) => Math.min(m, 3))
                  }}
                  status={
                    entityName.trim() && !ENTITY_NAME_RE.test(entityName.trim())
                      ? 'error'
                      : undefined
                  }
                  placeholder={t.createContainer.containerNamePlaceholder}
                  style={{ maxWidth: 420, fontFamily: token.fontFamilyCode }}
                />
              </div>
            )}

            <Flex
              justify="space-between"
              align="center"
              wrap="wrap"
              gap={8}
              style={{
                paddingTop: 12,
                borderTop: `1px solid ${token.colorSplit}`,
              }}
            >
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                {t.createContainer.step3NextStepHint}
              </Typography.Text>
              <Space size={8}>
                <Button disabled={loadingStep4} onClick={() => setStep(2)}>
                  {t.createContainer.prevBtn}
                </Button>
                <Button disabled={loadingStep4} onClick={onClose}>
                  {t.createContainer.cancelBtn}
                </Button>
                <Button
                  type="primary"
                  loading={loadingStep4}
                  disabled={
                    !entityName.trim() ||
                    !ENTITY_NAME_RE.test(entityName.trim()) ||
                    (effectiveMode === 'compose' &&
                      (!cleanComposeDir || !cleanComposeDir.startsWith('/')))
                  }
                  onClick={() => void advanceFromStep3()}
                >
                  {loadingStep4 ? t.createContainer.loadingDefaultsText : t.createContainer.nextBtn}
                </Button>
              </Space>
            </Flex>
          </Flex>
        )}

        {/* 第 4 步：可视化参数配置（100% 复用 ConfigVisualEditor） */}
        {step === 4 && (
          <Flex vertical gap={12}>
            {effectiveMode === 'compose' ? (
              <>
                {switchedFromStandaloneStep4 && (
                  <div
                    style={{
                      padding: '10px 12px',
                      borderRadius: token.borderRadiusLG,
                      border: `1px solid ${token.colorBorderSecondary}`,
                      background: token.colorFillAlter,
                    }}
                  >
                    <Flex align="center" gap={10} wrap="wrap">
                      <Typography.Text
                        type="secondary"
                        style={{ fontSize: 12.5, fontWeight: 500, flexShrink: 0 }}
                      >
                        {t.createContainer.composeDirLabel}
                      </Typography.Text>
                      <Input
                        size="small"
                        value={composeDir}
                        onChange={(e) => {
                          const nextVal = e.target.value
                          setComposeDir(nextVal)
                          const nextClean = nextVal.trim().replace(/\/+$/, '')
                          if (!envPathDirty && nextClean.startsWith('/')) {
                            setEnvPath(`${nextClean}/.env`)
                          }
                          if (residualCleanChoice && residualCleanChoice.forDir !== nextClean) {
                            setResidualCleanChoice(null)
                          }
                        }}
                        status={
                          !cleanComposeDir || !cleanComposeDir.startsWith('/') ? 'error' : undefined
                        }
                        placeholder={t.createContainer.composeDirPlaceholder}
                        style={{ flex: '1 1 260px', minWidth: 0, fontFamily: token.fontFamilyCode }}
                        suffix={
                          <Tooltip title={t.createContainer.composeDirBrowseTip}>
                            <FolderOpenOutlined
                              onClick={() => setFolderPickerOpen(true)}
                              style={{ color: token.colorTextSecondary, cursor: 'pointer' }}
                            />
                          </Tooltip>
                        }
                      />
                      {cmdCfg && (
                        <Typography.Link
                          style={{ fontSize: 12, flexShrink: 0 }}
                          onClick={() => {
                            setRunMode('standalone')
                            setSwitchedFromStandaloneStep4(false)
                            setEditorHasBlockers(false)
                            setEditorBlockerSummary('')
                            const backName = (entityName.trim() || cmdCfg.name.trim()).trim()
                            const nextBaseSig = JSON.stringify({
                              hostId: selectedHostId,
                              sourceKind,
                              raw: rawSource.trim(),
                              tag: selectedTag,
                              mode: 'standalone',
                            })
                            preparedBaseSigRef.current = nextBaseSig
                            preparedNameDirRef.current = {
                              name: backName,
                              dir: cleanComposeDir,
                              cleanResiduals: false,
                            }
                            preparedSignatureRef.current = JSON.stringify({
                              baseSig: nextBaseSig,
                              name: backName,
                              dir: cleanComposeDir,
                              cleanResiduals: false,
                            })
                          }}
                        >
                          {t.createContainer.switchBackStandaloneBtn}
                        </Typography.Link>
                      )}
                    </Flex>
                  </div>
                )}
                <ConfigVisualEditor
                  mode="yaml"
                  scene="create"
                hostId={selectedHostId}
                hostName={selectedHost?.name}
                composeBaseDir={cleanComposeDir}
                defaultUploadDir={cleanComposeDir}
                envPath={envPath || `${cleanComposeDir}/.env`}
                onChangeEnvPath={(nextPath) => {
                  setEnvPath(nextPath)
                  setEnvPathDirty(true)
                }}
                envText={envText}
                origEnvText={origEnvText}
                onChangeEnvText={setEnvText}
                textValue={yamlText}
                origTextValue={origYamlText}
                origConfigs={origYamlConfigs}
                curConfigs={curYamlConfigs}
                startAfterCreate={startAfterCreate}
                onChangeStartAfterCreate={setStartAfterCreate}
                onValidationChange={(blocked, summary) => {
                  setEditorHasBlockers(blocked)
                  setEditorBlockerSummary(summary)
                }}
                onChangeText={(nextText) => setYamlText(nextText)}
                onChangeService={(svcName, nextSvc) => {
                  const extVols = new Set(hostVolumes)
                  setYamlText((prev) =>
                    patchComposeServiceInYaml(prev, svcName, nextSvc, { externalVolumes: extVols }),
                  )
                }}
                onRestoreAllChangedValues={(restoredServices) => {
                  const extVols = new Set(hostVolumes)
                  setYamlText((prev) =>
                    restoredServices.reduce(
                      (acc, s) =>
                        patchComposeServiceInYaml(acc, s.name, s, { externalVolumes: extVols }),
                      prev,
                    ),
                  )
                }}
                onResetAll={() => {
                  setYamlText(origYamlText)
                  setEnvText(origEnvText)
                }}
              />
              </>
            ) : (
              cmdCfg &&
              origCmdCfg && (
                <ConfigVisualEditor
                  mode="cmd"
                  scene="create"
                  hostId={selectedHostId}
                  hostName={selectedHost?.name}
                  dsmStandaloneRestricted={isDsmApiHost}
                  onSwitchToCompose={handleSwitchStandaloneToCompose}
                  defaultUploadDir={`${(suggestedDirs[0]?.path || '/volume1/docker').trim().replace(/\/+$/, '')}/${entityName.trim() || 'app'}`}
                  textValue={cmdText}
                  origTextValue={origCmdText}
                  origConfigs={[origCmdCfg]}
                  curConfigs={[cmdCfg]}
                  startAfterCreate={startAfterCreate}
                  onChangeStartAfterCreate={setStartAfterCreate}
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
              <div>
                {editorHasBlockers && editorBlockerSummary && (
                  <Typography.Text type="danger" style={{ fontSize: token.fontSizeSM }}>
                    {editorBlockerSummary}
                  </Typography.Text>
                )}
              </div>
              <Space size={8}>
                <Button
                  disabled={submittingInstall}
                  onClick={() => {
                    setSwitchedFromStandaloneStep4(false)
                    setStep(3)
                  }}
                >
                  {t.createContainer.prevBtn}
                </Button>
                <Button
                  type="primary"
                  loading={submittingInstall}
                  disabled={
                    editorHasBlockers ||
                    (effectiveMode === 'compose'
                      ? !yamlText.trim() || !cleanComposeDir || !cleanComposeDir.startsWith('/')
                      : !cmdText.trim())
                  }
                  onClick={() => void handleInstallSubmit()}
                >
                  {t.createContainer.installNowBtn}
                </Button>
              </Space>
            </Flex>
          </Flex>
        )}

        {/* 第 5 步：目标机器实时安装进度视图 */}
        {step === 5 && renderStep5Progress()}
      </Flex>

      {/* 第 3 步目标机器存放文件夹浏览器弹窗 */}
      <HostFolderPickerModal
        open={folderPickerOpen}
        hostId={selectedHostId}
        pickMode="composeFile"
        hostName={selectedHost?.name || ''}
        projectName={entityName.trim() || 'my-app'}
        suggestedDirs={suggestedDirs}
        initialFile={cleanComposeDir ? `${cleanComposeDir}/compose.yaml` : undefined}
        onClose={() => setFolderPickerOpen(false)}
        onConfirmFile={(filePath, meta) => {
          const dir =
            filePath.replace(/\/compose\.ya?ml$/i, '').replace(/\/docker-compose\.ya?ml$/i, '') ||
            '/'
          const cleanPicked = dir.replace(/\/+$/, '') || '/'
          setComposeDir(dir)
          if ((!envPathDirty || !envPath.trim()) && cleanPicked.startsWith('/')) {
            setEnvPath(`${cleanPicked === '/' ? '' : cleanPicked}/.env`)
          }
          if (step <= 3) {
            setMaxReachedStep((m) => Math.min(m, 3))
          }
          if (meta) {
            setResidualCleanChoice({
              hostId: selectedHostId,
              projectName: entityName.trim(),
              forDir: dir.replace(/\/+$/, ''),
              cleanResiduals: Boolean(meta.cleanResiduals),
              cleanVolumeNames: meta.cleanVolumeNames ?? [],
            })
            lastCheckedComposeDirRef.current = `${selectedHostId}|${entityName.trim()}|${dir.replace(/\/+$/, '')}`
          } else {
            setResidualCleanChoice(null)
          }
          setFolderPickerOpen(false)
        }}
      />

      {/* 手动输入已存在残留配置目录后点击下一步时的安装方式选择弹窗 */}
      <Modal
        open={Boolean(step3ResidualPrompt)}
        onCancel={() => setStep3ResidualPrompt(null)}
        footer={null}
        width={480}
        destroyOnHidden
        title={t.createContainer.residualModalTitle}
      >
        {step3ResidualPrompt && (
          <Flex vertical gap={12}>
            <Typography.Text type="secondary" style={{ fontSize: 13 }}>
              {t.createContainer.residualModalDesc.replace('{dir}', step3ResidualPrompt.dir)}
            </Typography.Text>

            {step3ResidualPrompt.orphanVolumes.length > 0 && (
              <div>
                <Typography.Text
                  type="secondary"
                  style={{ fontSize: 12, display: 'block', marginBottom: 6 }}
                >
                  {t.composeSaveLocation.cleanDirVolumesLabel}
                </Typography.Text>
                <Flex
                  vertical
                  gap={6}
                  style={{
                    maxHeight: 150,
                    overflowY: 'auto',
                    padding: '8px 10px',
                    borderRadius: token.borderRadius,
                    background: token.colorFillAlter,
                    border: `1px solid ${token.colorBorderSecondary}`,
                  }}
                >
                  {step3ResidualPrompt.orphanVolumes.map((vol) => {
                    const checked =
                      !vol.protected && step3ResidualPrompt.selectedVolumes.includes(vol.path)
                    const refSuffix =
                      vol.protected && (vol.referencedBy?.length ?? 0) > 0
                        ? t.composeSaveLocation.cleanDirVolumeRefSuffix.replace(
                            '{names}',
                            (vol.referencedBy ?? []).join(listJoiner),
                          )
                        : ''
                    return (
                      <Checkbox
                        key={vol.id}
                        checked={checked}
                        disabled={vol.protected}
                        onChange={(e) => {
                          const nextChecked = e.target.checked
                          setStep3ResidualPrompt((prev) => {
                            if (!prev) return prev
                            const next = nextChecked
                              ? Array.from(new Set([...prev.selectedVolumes, vol.path]))
                              : prev.selectedVolumes.filter((v) => v !== vol.path)
                            return { ...prev, selectedVolumes: next }
                          })
                        }}
                        style={{ fontSize: 12.5 }}
                      >
                        <Tag
                          variant="filled"
                          color={vol.reason === 'external_bind' ? 'warning' : 'orange'}
                          style={{ marginInlineEnd: 6, fontSize: 11 }}
                        >
                          {vol.reason === 'external_bind'
                            ? t.deleteModal.kindExternalVolume
                            : t.deleteModal.kindVolume}
                        </Tag>
                        <span style={{ fontFamily: token.fontFamilyCode }}>{vol.path}</span>
                        {vol.target && (
                          <span style={{ color: token.colorTextTertiary }}> → {vol.target}</span>
                        )}
                        {refSuffix && <span style={{ color: token.colorWarning }}>{refSuffix}</span>}
                      </Checkbox>
                    )
                  })}
                </Flex>
              </div>
            )}

            <Flex wrap="wrap" justify="flex-end" gap={8} style={{ paddingTop: 4 }}>
              <Button onClick={() => setStep3ResidualPrompt(null)}>
                {t.createContainer.cancelBtn}
              </Button>
              <Button
                onClick={() => {
                  const dir = step3ResidualPrompt.dir
                  const from4 = Boolean(step3ResidualPrompt.fromStep4)
                  const nextChoice: ResidualCleanChoiceState = {
                    hostId: selectedHostId,
                    projectName: entityName.trim(),
                    forDir: dir,
                    cleanResiduals: false,
                    cleanVolumeNames: [],
                  }
                  setResidualCleanChoice(nextChoice)
                  lastCheckedComposeDirRef.current = `${selectedHostId}|${entityName.trim()}|${dir}`
                  setStep3ResidualPrompt(null)
                  if (from4) {
                    void handleInstallSubmit(nextChoice)
                  } else {
                    void advanceFromStep3(true, nextChoice)
                  }
                }}
              >
                {t.createContainer.residualKeepOverwriteBtn}
              </Button>
              <Button
                type="primary"
                onClick={() => {
                  const dir = step3ResidualPrompt.dir
                  const vols = step3ResidualPrompt.selectedVolumes
                  const from4 = Boolean(step3ResidualPrompt.fromStep4)
                  const nextChoice: ResidualCleanChoiceState = {
                    hostId: selectedHostId,
                    projectName: entityName.trim(),
                    forDir: dir,
                    cleanResiduals: true,
                    cleanVolumeNames: vols,
                  }
                  setResidualCleanChoice(nextChoice)
                  lastCheckedComposeDirRef.current = `${selectedHostId}|${entityName.trim()}|${dir}`
                  setStep3ResidualPrompt(null)
                  if (from4) {
                    void handleInstallSubmit(nextChoice)
                  } else {
                    void advanceFromStep3(true, nextChoice)
                  }
                }}
              >
                {t.createContainer.residualCleanInstallBtn}
              </Button>
            </Flex>
          </Flex>
        )}
      </Modal>

      {/* 点击「立即安装」时按需弹出的私有镜像仓库凭证窗口，保存后自动继续安装 */}
      <RegistryCredentialModal
        open={Boolean(pendingAuthImage)}
        trigger="install"
        pendingImage={pendingAuthImage || undefined}
        authFailedWithSavedCred={pendingAuthHasSavedCred}
        existingCreds={regCredsQuery.data?.items ?? []}
        onClose={() => {
          setPendingAuthImage('')
          setPendingAuthHasSavedCred(false)
        }}
        onSaved={() => {
          setPendingAuthImage('')
          setPendingAuthHasSavedCred(false)
          void qc.invalidateQueries({ queryKey: ['regCreds'] })
          void handleInstallSubmit()
        }}
      />
    </>
  )
}
