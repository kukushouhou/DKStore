import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Alert,
  AutoComplete,
  Button,
  Checkbox,
  Col,
  Flex,
  Input,
  Popover,
  Row,
  Segmented,
  Select,
  Space,
  Tag,
  Tooltip,
  Typography,
  message,
  theme,
} from 'antd'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  DeleteOutlined,
  FolderOpenOutlined,
  KeyOutlined,
  PlusOutlined,
  QuestionCircleOutlined,
  RollbackOutlined,
  UploadOutlined,
} from '@ant-design/icons'
import { useQuery } from '@tanstack/react-query'
import { api, showApiError } from '../api/client'
import { useI18n } from '../i18n'
import { HostFolderPickerModal } from './ComposeSaveLocationBar'
import {
  buildDockerRunCommand,
  buildPortBindConflictMap,
  cloneEditableConfig,
  diffConfigLists,
  expandComposeValue,
  extractSingleVarBinding,
  formatVolumeModeSuffix,
  generateRandomHexSecret,
  getVolumeAccessMode,
  isBindMountPath,
  isCdiDeviceSpec,
  isDsmStandaloneUnsupportedBindPath,
  isSensitiveVarName,
  isValidResolvedPortSpec,
  mergeDotEnvText,
  normalizeNetMode,
  normalizeRestart,
  parseDotEnvText,
  patchComposeServiceInYaml,
  removeDotEnvKey,
  resolveCheckBindPath,
  restoreDotEnvBoundVars,
  restoreServiceChangedValues,
  scanComposeTemplateVars,
  setVolumeAccessModePreservingFlags,
  validateDeviceRow,
  validatePortRow,
  validateVolumeRow,
  type DiffChangedItem,
  type EditableServiceConfig,
} from './configSync'

export interface ConfigVisualEditorProps {
  mode: 'yaml' | 'cmd'
  scene?: 'create' | 'update'
  hostId?: string
  hostName?: string
  dsmStandaloneRestricted?: boolean
  onSwitchToCompose?: () => void
  excludeAppKey?: string
  serviceStates?: Record<string, string>
  defaultServiceRunning?: boolean
  composeBaseDir?: string
  defaultUploadDir?: string
  envPath?: string
  onChangeEnvPath?: (nextPath: string) => void
  envText?: string
  origEnvText?: string
  onChangeEnvText?: (nextEnvText: string) => void
  startAfterCreate?: boolean
  onChangeStartAfterCreate?: (next: boolean) => void
  onValidationChange?: (hasBlockers: boolean, summaryText: string) => void
  textValue: string
  origTextValue: string
  origConfigs: EditableServiceConfig[]
  curConfigs: EditableServiceConfig[]
  onChangeText: (nextText: string) => void
  onChangeService: (svcName: string, nextSvc: EditableServiceConfig) => void
  onRestoreAllChangedValues: (nextServices: EditableServiceConfig[]) => void
  onResetAll: () => void
}

function RandomPortSvgIcon() {
  return (
    <svg
      width="14"
      height="14"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      style={{ display: 'block' }}
    >
      <polyline points="16 3 21 3 21 8" />
      <line x1="4" y1="20" x2="21" y2="3" />
      <polyline points="21 16 21 21 16 21" />
      <line x1="15" y1="15" x2="21" y2="21" />
      <line x1="4" y1="4" x2="9" y2="9" />
    </svg>
  )
}

function computeLineDiff(oldText: string, newText: string) {
  const oldLines = oldText.split(/\r?\n/)
  const newLines = newText.split(/\r?\n/)
  const oldCount = new Map<string, number>()
  const newCount = new Map<string, number>()
  for (const l of oldLines) oldCount.set(l, (oldCount.get(l) ?? 0) + 1)
  for (const l of newLines) newCount.set(l, (newCount.get(l) ?? 0) + 1)

  const usedInNew = new Map<string, number>()
  const oldFlags = oldLines.map((l) => {
    const avail = newCount.get(l) ?? 0
    const used = usedInNew.get(l) ?? 0
    if (l.trim() === '' || used < avail) {
      usedInNew.set(l, used + 1)
      return false
    }
    return true
  })

  const usedInOld = new Map<string, number>()
  const newFlags = newLines.map((l) => {
    const avail = oldCount.get(l) ?? 0
    const used = usedInOld.get(l) ?? 0
    if (l.trim() === '' || used < avail) {
      usedInOld.set(l, used + 1)
      return false
    }
    return true
  })

  return { oldLines, newLines, oldFlags, newFlags }
}

function buildUploadTargetPath(
  currentInputPath: string,
  fallbackBaseDir: string,
  fileName: string,
): string {
  const cleanFile = fileName.replace(/\\/g, '/').split('/').pop()?.trim() || 'uploaded.conf'
  const base = (fallbackBaseDir || '/volume1/docker').trim().replace(/\\/g, '/').replace(/\/+$/, '') || '/volume1/docker'
  const cur = currentInputPath.trim().replace(/\\/g, '/')
  if (!cur) {
    return `${base}/${cleanFile}`
  }
  const resolved = cur.startsWith('/') ? cur : resolveCheckBindPath(cur, base) || base
  if (cur.endsWith('/')) {
    return `${resolved.replace(/\/+$/, '')}/${cleanFile}`
  }
  if (resolved === base) {
    return `${base}/${cleanFile}`
  }
  const leaf = resolved.split('/').pop() || ''
  if (leaf.startsWith('.') || leaf.includes('.')) {
    const idx = resolved.lastIndexOf('/')
    const parent = idx > 0 ? resolved.slice(0, idx) : base
    return `${parent}/${cleanFile}`
  }
  return `${resolved.replace(/\/+$/, '')}/${cleanFile}`
}

export default function ConfigVisualEditor({
  mode,
  scene = 'update',
  hostId,
  hostName,
  dsmStandaloneRestricted = false,
  onSwitchToCompose,
  excludeAppKey,
  serviceStates,
  defaultServiceRunning,
  composeBaseDir,
  defaultUploadDir,
  envPath,
  onChangeEnvPath,
  envText = '',
  origEnvText = '',
  onChangeEnvText,
  startAfterCreate = true,
  onChangeStartAfterCreate,
  onValidationChange,
  textValue,
  origTextValue,
  origConfigs,
  curConfigs,
  onChangeText,
  onChangeService,
  onRestoreAllChangedValues,
  onResetAll,
}: ConfigVisualEditorProps) {
  const { token } = theme.useToken()
  const { locale, t } = useI18n()

  const isUpdateScene = scene === 'update'
  const [selectedSvcName, setSelectedSvcName] = useState<string>('')
  const [createTextExpanded, setCreateTextExpanded] = useState<boolean>(false)
  const [dotEnvExpanded, setDotEnvExpanded] = useState<boolean>(false)
  const [dotEnvTab, setDotEnvTab] = useState<'kv' | 'raw'>('kv')
  const [newDotEnvKey, setNewDotEnvKey] = useState<string>('')
  const [newDotEnvVal, setNewDotEnvVal] = useState<string>('')
  const [updateCodeTab, setUpdateCodeTab] = useState<'current' | 'diff'>('current')
  const [customUserForceOpen, setCustomUserForceOpen] = useState<Record<string, boolean>>({})
  const [volKindOverrides, setVolKindOverrides] = useState<Record<string, 'bind' | 'volume'>>({})
  const [rolledPortRows, setRolledPortRows] = useState<Record<string, boolean>>({})
  const [folderPickerRowIdx, setFolderPickerRowIdx] = useState<number | null>(null)
  const [specialFolderPicker, setSpecialFolderPicker] = useState<'dotenv' | 'envfile' | null>(null)
  const [uploadingKey, setUploadingKey] = useState<string | null>(null)
  const [hoveredTrashKey, setHoveredTrashKey] = useState<string | null>(null)
  const [focusedBoundDraft, setFocusedBoundDraft] = useState<{
    fieldKey: string
    value: string
  } | null>(null)

  const dotEnvUploadInputRef = useRef<HTMLInputElement | null>(null)
  const envFileUploadInputRef = useRef<HTMLInputElement | null>(null)
  const volFileUploadInputRef = useRef<HTMLInputElement | null>(null)
  const pendingVolUploadIdxRef = useRef<number | null>(null)

  const hasDotEnvSupport = mode === 'yaml' && Boolean(onChangeEnvText)
  const effectiveEnvPath = useMemo(() => {
    const explicit = (envPath ?? '').trim()
    if (explicit) return explicit
    const base = (composeBaseDir ?? defaultUploadDir ?? '').trim().replace(/\/+$/, '')
    return base ? `${base}/.env` : '.env'
  }, [composeBaseDir, defaultUploadDir, envPath])

  const envMap = useMemo(() => parseDotEnvText(envText), [envText])
  const origEnvMap = useMemo(() => parseDotEnvText(origEnvText), [origEnvText])
  const templateVars = useMemo(
    () => (mode === 'yaml' ? scanComposeTemplateVars(textValue) : []),
    [mode, textValue],
  )
  const requiredTemplateVars = useMemo(
    () => templateVars.filter((v) => v.required),
    [templateVars],
  )
  const missingRequiredVars = useMemo(
    () => requiredTemplateVars.filter((v) => !(envMap[v.name] ?? '').trim()),
    [envMap, requiredTemplateVars],
  )

  const allDotEnvRows = useMemo(() => {
    const seen = new Set<string>()
    const rows: Array<{
      name: string
      value: string
      defaultValue: string
      required: boolean
      requiredHint: string
      sensitive: boolean
      fromTemplate: boolean
    }> = []
    for (const tv of templateVars) {
      seen.add(tv.name)
      rows.push({
        name: tv.name,
        value: Object.prototype.hasOwnProperty.call(envMap, tv.name)
          ? envMap[tv.name]
          : tv.defaultValue,
        defaultValue: tv.defaultValue,
        required: tv.required,
        requiredHint: tv.requiredHint,
        sensitive: tv.sensitive,
        fromTemplate: true,
      })
    }
    for (const [k, v] of Object.entries(envMap)) {
      if (!seen.has(k)) {
        seen.add(k)
        rows.push({
          name: k,
          value: v,
          defaultValue: '',
          required: false,
          requiredHint: '',
          sensitive: isSensitiveVarName(k),
          fromTemplate: false,
        })
      }
    }
    return rows
  }, [envMap, templateVars])

  const updateDotEnvVar = useCallback(
    (key: string, val: string) => {
      if (!onChangeEnvText || !key.trim()) return
      onChangeEnvText(mergeDotEnvText(envText, { [key.trim()]: val }))
    },
    [envText, onChangeEnvText],
  )

  const envQuery = useQuery({
    queryKey: ['host-create-env', hostId],
    queryFn: () => api.getHostCreateEnv(hostId!),
    enabled: Boolean(hostId),
    staleTime: 30000,
  })

  const customNetworks = useMemo(
    () => envQuery.data?.customNetworks ?? [],
    [envQuery.data?.customNetworks],
  )
  const hostVolumes = useMemo(() => envQuery.data?.volumes ?? [], [envQuery.data?.volumes])
  const hostUsers = useMemo(() => envQuery.data?.users ?? [], [envQuery.data?.users])
  const suggestedDirs = useMemo(
    () => envQuery.data?.suggestedDirs ?? [],
    [envQuery.data?.suggestedDirs],
  )

  // 可视化卡片本地草稿层：保留刚点击「+ 添加」但尚未填全写入 YAML 的空白/半填行；外部直接改 YAML/命令或重选版本时自动清空以同步外部最新文本
  const [visualDrafts, setVisualDrafts] = useState<Record<string, EditableServiceConfig>>({})
  const lastEmittedTextRef = useRef<string>(textValue)
  useEffect(() => {
    if (textValue === lastEmittedTextRef.current) {
      return
    }
    lastEmittedTextRef.current = textValue
    setVisualDrafts({})
    setVolKindOverrides({})
    setCustomUserForceOpen({})
  }, [textValue])

  const effectiveConfigs: EditableServiceConfig[] = useMemo(
    () => curConfigs.map((s) => visualDrafts[s.name] ?? s),
    [curConfigs, visualDrafts],
  )

  // 目标机器端口占用实时检测
  const [portOccupiedMap, setPortOccupiedMap] = useState<Record<string, boolean>>({})
  const [allOccupiedTcp, setAllOccupiedTcp] = useState<number[]>([])
  const [allOccupiedUdp, setAllOccupiedUdp] = useState<number[]>([])

  // 目标机器目录存在性实时检测
  const [dirExistsMap, setDirExistsMap] = useState<Record<string, boolean>>({})
  const [creatingDirKey, setCreatingDirKey] = useState<string | null>(null)

  const diffLabels = useMemo(
    () => ({
      diffNetLabel: t.configEditor.diffNetLabel,
      diffRestartLabel: t.configEditor.diffRestartLabel,
      diffUserLabel: t.configEditor.diffUserLabel,
      diffUserDefault: t.configEditor.diffUserDefault,
      diffPrivLabel: t.configEditor.diffPrivLabel,
      diffPrivOn: t.configEditor.diffPrivOn,
      diffPrivOff: t.configEditor.diffPrivOff,
      diffEnvPrefix: t.configEditor.diffEnvPrefix,
      diffPortPrefix: t.configEditor.diffPortPrefix,
      diffVolPrefix: t.configEditor.diffVolPrefix,
      diffDevPrefix: t.configEditor.diffDevPrefix,
      emptyVal: t.configEditor.emptyVal,
    }),
    [t.configEditor],
  )

  const diff = useMemo(
    () =>
      isUpdateScene
        ? diffConfigLists(origConfigs, effectiveConfigs, diffLabels, {
            mode,
            origEnvMap,
            curEnvMap: envMap,
          })
        : { byService: {}, changed: [], added: [], removed: [] },
    [diffLabels, effectiveConfigs, envMap, isUpdateScene, mode, origConfigs, origEnvMap],
  )

  const activeSvc: EditableServiceConfig | undefined = useMemo(() => {
    if (effectiveConfigs.length === 0) return undefined
    return effectiveConfigs.find((s) => s.name === selectedSvcName) ?? effectiveConfigs[0]
  }, [effectiveConfigs, selectedSvcName])

  const origActiveSvc: EditableServiceConfig | undefined = useMemo(() => {
    if (!isUpdateScene || !activeSvc) return undefined
    return (
      origConfigs.find((o) => o.name === activeSvc.name) ??
      (origConfigs.length === 1 && effectiveConfigs.length === 1 ? origConfigs[0] : undefined)
    )
  }, [activeSvc, effectiveConfigs.length, isUpdateScene, origConfigs])

  const svcDiff = activeSvc ? diff.byService[activeSvc.name] : undefined

  // 正在正常运行的容器/服务，其原配置中已在使用的端口本来就是自身合法占用，直接放行、无需向宿主机发端口冲突探测
  const origRunningPortSet = useMemo(() => {
    const set = new Set<string>()
    if (!isUpdateScene) return set
    for (const origSvc of origConfigs) {
      const explicitState = serviceStates?.[origSvc.name]
      const isRunning =
        explicitState !== undefined
          ? explicitState.trim().toLowerCase() === 'running'
          : origConfigs.length === 1 && Boolean(defaultServiceRunning)
      if (!isRunning) continue
      const nm = normalizeNetMode(origSvc.networkMode)
      if (nm === 'host' || nm === 'none') continue
      for (const op of origSvc.ports) {
        const rawHp = op.hostPort.trim()
        if (!rawHp) continue
        const resolvedHp =
          mode === 'yaml' ? expandComposeValue(rawHp, origEnvMap).value.trim() : rawHp
        if (!isValidResolvedPortSpec(resolvedHp)) continue
        const proto = (op.protocol || 'tcp').toLowerCase()
        set.add(`${resolvedHp}/${proto}`)
      }
    }
    return set
  }, [defaultServiceRunning, isUpdateScene, mode, origConfigs, origEnvMap, serviceStates])

  // 汇总需要向目标机器核查占用的候选端口（仅检查新建容器、已停止容器、或修改/新增后的新端口）
  const { allCandidatePorts, needOccupiedPoolForRandom } = useMemo(() => {
    const out: { hostIp?: string; hostPort: string; containerPort: string; protocol: string }[] = []
    let hasEmptyRow = false
    for (const s of effectiveConfigs) {
      const nm = normalizeNetMode(s.networkMode)
      if (nm === 'host' || nm === 'none') continue
      for (const p of s.ports) {
        const rawHp = p.hostPort.trim()
        const resolvedHp =
          mode === 'yaml' ? expandComposeValue(rawHp, envMap).value.trim() : rawHp
        if (resolvedHp === '') {
          hasEmptyRow = true
          continue
        }
        const proto = (p.protocol || 'tcp').toLowerCase()
        if (origRunningPortSet.has(`${resolvedHp}/${proto}`)) {
          continue
        }
        const resolvedCp =
          mode === 'yaml'
            ? expandComposeValue(p.containerPort.trim(), envMap).value.trim()
            : p.containerPort.trim()
        const resolvedIp =
          mode === 'yaml' && p.hostIp
            ? expandComposeValue(p.hostIp.trim(), envMap).value.trim()
            : p.hostIp?.trim()
        if (/^\d+$/.test(resolvedHp)) {
          out.push({
            ...(resolvedIp ? { hostIp: resolvedIp } : {}),
            hostPort: resolvedHp,
            containerPort: resolvedCp || resolvedHp,
            protocol: proto,
          })
        }
      }
    }
    return { allCandidatePorts: out, needOccupiedPoolForRandom: hasEmptyRow }
  }, [effectiveConfigs, envMap, mode, origRunningPortSet])

  const portsSig = useMemo(
    () =>
      `${needOccupiedPoolForRandom ? '1' : '0'}|${allCandidatePorts
        .map((p) => `${p.hostPort}/${p.protocol}`)
        .join(',')}`,
    [allCandidatePorts, needOccupiedPoolForRandom],
  )

  useEffect(() => {
    if (!hostId) return
    if (isUpdateScene && allCandidatePorts.length === 0 && !needOccupiedPoolForRandom) {
      return
    }
    let cancelled = false
    const timer = window.setTimeout(async () => {
      try {
        const excludeNameList = isUpdateScene
          ? Array.from(
              new Set(
                origConfigs
                  .flatMap((o) => [o.name, o.containerName ?? ''])
                  .map((x) => x.trim())
                  .filter(Boolean),
              ),
            )
          : []
        const res = await api.checkHostPorts(hostId, allCandidatePorts, {
          excludeAppKey,
          excludeNames: excludeNameList,
        })
        if (cancelled) return
        setPortOccupiedMap(res.occupied ?? {})
        setAllOccupiedTcp(res.allOccupiedTcp ?? [])
        setAllOccupiedUdp(res.allOccupiedUdp ?? [])
      } catch {
        // 网络抖动时静默保留上次检测结果
      }
    }, 260)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [
    allCandidatePorts,
    excludeAppKey,
    hostId,
    isUpdateScene,
    needOccupiedPoolForRandom,
    origConfigs,
    portsSig,
  ])

  // 汇总全部服务的 bind 目录路径并防抖检测是否存在（自动展开 ${VAR:-./data}）
  const allBindPaths = useMemo(() => {
    const set = new Set<string>()
    effectiveConfigs.forEach((s) => {
      s.volumes.forEach((v, idx) => {
        const rowKey = `${s.name}:${idx}`
        const resolvedHostExpr =
          mode === 'yaml' ? expandComposeValue(v.hostPath, envMap).value.trim() : v.hostPath.trim()
        const kind =
          volKindOverrides[rowKey] ??
          (resolvedHostExpr === '' ? 'bind' : isBindMountPath(resolvedHostExpr) ? 'bind' : 'volume')
        if (kind !== 'bind') return
        if (resolvedHostExpr.includes('$')) return
        const resolved = resolveCheckBindPath(resolvedHostExpr, composeBaseDir)
        if (resolved) set.add(resolved)
      })
    })
    return Array.from(set)
  }, [composeBaseDir, effectiveConfigs, envMap, mode, volKindOverrides])

  const bindPathsSig = allBindPaths.join('|')
  const dirCheckSeqRef = useRef(0)

  useEffect(() => {
    dirCheckSeqRef.current += 1
    setDirExistsMap({})
    setPortOccupiedMap({})
    setAllOccupiedTcp([])
    setAllOccupiedUdp([])
  }, [hostId])

  const refreshDirCheck = useCallback(
    async (paths: string[]) => {
      if (!hostId || paths.length === 0) return
      const seq = ++dirCheckSeqRef.current
      try {
        const res = await api.checkHostDirs(hostId, paths)
        if (seq !== dirCheckSeqRef.current) return
        setDirExistsMap((prev) => {
          const next = { ...prev }
          const returned = new Set((res.items ?? []).map((it) => it.path))
          for (const p of paths) {
            if (!returned.has(p)) delete next[p]
          }
          for (const it of res.items ?? []) {
            next[it.path] = it.exists
          }
          return next
        })
      } catch {
        // 静默降级
      }
    },
    [hostId],
  )

  useEffect(() => {
    if (!hostId || allBindPaths.length === 0) return
    const timer = window.setTimeout(() => {
      void refreshDirCheck(allBindPaths)
    }, 260)
    return () => window.clearTimeout(timer)
  }, [allBindPaths, bindPathsSig, hostId, refreshDirCheck])

  const isDsmRestrictedCmd = Boolean(dsmStandaloneRestricted && mode === 'cmd')
  const isStandaloneCmd = mode === 'cmd'
  const suggestedDirPaths = useMemo(() => suggestedDirs.map((d) => d.path), [suggestedDirs])

  const dsmUnsupportedState = useMemo(() => {
    const emptyMap = new Map<number, 'named_volume' | 'system_bind' | 'anon_volume'>()
    if (!isStandaloneCmd || !activeSvc) {
      return {
        totalCount: 0,
        userUnsupported: false,
        cliFlagsUnsupported: false,
        cliFlags: [] as string[],
        volRowReasons: emptyMap,
        devCount: 0,
      }
    }
    const cliFlags: string[] = []
    if (isDsmRestrictedCmd) {
      if (activeSvc.capAdd.some((c) => Boolean(c.trim()))) cliFlags.push('--cap-add')
      if (activeSvc.hostname.trim() !== '') cliFlags.push('--hostname')
      if (activeSvc.extraHosts.some((h) => Boolean(h.trim()))) cliFlags.push('--add-host')
    }
    if ((activeSvc.envFiles ?? []).some((ef) => Boolean(ef.trim()))) {
      cliFlags.push('--env-file')
    }
    for (const ef of activeSvc.extraFlags) {
      const tok = ef.trim().split(/\s+/)[0]
      if (tok && !cliFlags.includes(tok)) {
        cliFlags.push(tok)
      }
    }
    const cliFlagsUnsupported = cliFlags.length > 0

    if (!isDsmRestrictedCmd) {
      return {
        totalCount: cliFlagsUnsupported ? 1 : 0,
        userUnsupported: false,
        cliFlagsUnsupported,
        cliFlags,
        volRowReasons: emptyMap,
        devCount: 0,
      }
    }

    const userUnsupported = activeSvc.user.trim() !== ''

    const volRowReasons = new Map<number, 'named_volume' | 'system_bind' | 'anon_volume'>()
    activeSvc.volumes.forEach((v, idx) => {
      const rowKey = `${activeSvc.name}:${idx}`
      const hpTrim = v.hostPath.trim()
      const cpTrim = v.containerPath.trim()
      if (!hpTrim && !cpTrim) return
      const inferredKind: 'bind' | 'volume' =
        hpTrim === '' ? 'bind' : isBindMountPath(hpTrim) ? 'bind' : 'volume'
      const curKind = volKindOverrides[rowKey] ?? inferredKind
      if (curKind === 'volume') {
        volRowReasons.set(idx, 'named_volume')
      } else if (!hpTrim && cpTrim) {
        volRowReasons.set(idx, 'anon_volume')
      } else if (hpTrim && isDsmStandaloneUnsupportedBindPath(hpTrim, suggestedDirPaths)) {
        volRowReasons.set(idx, 'system_bind')
      }
    })

    const devCount = activeSvc.devices.filter(
      (d) => Boolean(d.hostPath.trim()) || Boolean(d.containerPath.trim()),
    ).length
    const totalCount =
      (userUnsupported ? 1 : 0) +
      (cliFlagsUnsupported ? 1 : 0) +
      volRowReasons.size +
      devCount
    return {
      totalCount,
      userUnsupported,
      cliFlagsUnsupported,
      cliFlags,
      volRowReasons,
      devCount,
    }
  }, [activeSvc, isDsmRestrictedCmd, isStandaloneCmd, suggestedDirPaths, volKindOverrides])

  // 表单内重复端口检测、未解析/非法端口拦截、必填变量缺失拦截与总阻断项统计
  const validationState = useMemo(() => {
    let portConflicts = 0
    let missingDirs = 0
    const missingReqCount = hasDotEnvSupport ? missingRequiredVars.length : 0
    const dsmUnsupportedCount = dsmUnsupportedState.totalCount
    const portFreq = buildPortBindConflictMap(effectiveConfigs, mode, envMap)

    for (const s of effectiveConfigs) {
      const nm = normalizeNetMode(s.networkMode)
      if (nm !== 'host' && nm !== 'none') {
        for (const p of s.ports) {
          const check = validatePortRow(p, {
            mode,
            envMap,
            portFreq,
            portOccupiedMap,
            selfRunningPorts: origRunningPortSet,
          })
          if (check.hasError) {
            portConflicts++
          }
        }
      }
      s.volumes.forEach((v, idx) => {
        if (isDsmRestrictedCmd && dsmUnsupportedState.volRowReasons.has(idx)) {
          return
        }
        const rowKey = `${s.name}:${idx}`
        const check = validateVolumeRow(v, {
          mode,
          envMap,
          kindOverride: volKindOverrides[rowKey],
          composeBaseDir,
          hostId,
          dirExistsMap,
        })
        if (check.hasError) {
          missingDirs++
        }
      })
      if (!isDsmRestrictedCmd) {
        for (const d of s.devices) {
          const devCheck = validateDeviceRow(d, { mode, envMap })
          if (devCheck.hasError) {
            missingDirs++
          }
        }
      }
    }

    let summary = ''
    if (
      dsmUnsupportedCount > 0 &&
      missingReqCount === 0 &&
      portConflicts === 0 &&
      missingDirs === 0
    ) {
      summary = t.configEditor.dsmBlockerSummaryFmt.replace('{n}', String(dsmUnsupportedCount))
    } else if (dsmUnsupportedCount === 0 && missingReqCount === 0 && portConflicts > 0 && missingDirs > 0) {
      summary = t.configEditor.blockerSummaryPortsAndDirs
        .replace('{p}', String(portConflicts))
        .replace('{d}', String(missingDirs))
    } else if (dsmUnsupportedCount === 0 && missingReqCount === 0 && portConflicts > 0) {
      summary = t.configEditor.blockerSummaryPortsOnly.replace('{p}', String(portConflicts))
    } else if (dsmUnsupportedCount === 0 && missingReqCount === 0 && missingDirs > 0) {
      summary = t.configEditor.blockerSummaryDirsOnly.replace('{d}', String(missingDirs))
    } else if (dsmUnsupportedCount === 0 && missingReqCount > 0 && portConflicts === 0 && missingDirs === 0) {
      summary = t.configEditor.blockerSummaryReqVars.replace('{r}', String(missingReqCount))
    } else if (dsmUnsupportedCount > 0 || missingReqCount > 0 || portConflicts > 0 || missingDirs > 0) {
      const parts: string[] = []
      if (dsmUnsupportedCount > 0) {
        parts.push(t.configEditor.dsmUnsupportedBadgeFmt.replace('{n}', String(dsmUnsupportedCount)))
      }
      if (missingReqCount > 0) {
        parts.push(t.configEditor.blockerPartReqVars.replace('{n}', String(missingReqCount)))
      }
      if (portConflicts > 0) {
        parts.push(t.configEditor.blockerPartPorts.replace('{n}', String(portConflicts)))
      }
      if (missingDirs > 0) {
        parts.push(t.configEditor.blockerPartDirs.replace('{n}', String(missingDirs)))
      }
      summary = `${t.configEditor.blockerSummaryCombinedPrefix}${parts.join(locale === 'zh-CN' ? '、' : ', ')}`
    }

    return {
      missingReqCount,
      portConflicts,
      missingDirs,
      dsmUnsupportedCount,
      portFreq,
      hasBlockers:
        dsmUnsupportedCount > 0 || missingReqCount > 0 || portConflicts > 0 || missingDirs > 0,
      summary,
    }
  }, [
    composeBaseDir,
    dsmUnsupportedState.totalCount,
    dsmUnsupportedState.volRowReasons,
    isDsmRestrictedCmd,
    locale,
    dirExistsMap,
    effectiveConfigs,
    envMap,
    hasDotEnvSupport,
    hostId,
    missingRequiredVars.length,
    mode,
    origRunningPortSet,
    portOccupiedMap,
    t.configEditor,
    volKindOverrides,
  ])

  const prevValidationRef = useRef<string>('')
  useEffect(() => {
    if (!onValidationChange) return
    const sig = `${validationState.hasBlockers}|${validationState.summary}`
    if (prevValidationRef.current !== sig) {
      prevValidationRef.current = sig
      onValidationChange(validationState.hasBlockers, validationState.summary)
    }
  }, [onValidationChange, validationState.hasBlockers, validationState.summary])

  const emitServiceChange = (svcName: string, draft: EditableServiceConfig) => {
    // NOTE: 保持预测文本生成轻量，不额外透传 externalVolumes 集合耦合父组件状态（极小众先填半行再切宿主机卷场景可接受）。
    const predicted =
      mode === 'yaml'
        ? patchComposeServiceInYaml(textValue, svcName, draft)
        : buildDockerRunCommand(draft)
    lastEmittedTextRef.current = predicted
    setVisualDrafts((prev) => ({ ...prev, [svcName]: draft }))
    onChangeService(svcName, draft)
  }

  const updateActiveSvc = (updater: (draft: EditableServiceConfig) => void) => {
    if (!activeSvc) return
    const draft = cloneEditableConfig(activeSvc)
    updater(draft)
    emitServiceChange(activeSvc.name, draft)
  }

  const handleRestorePersonalizedAll = () => {
    let nextEnvText = envText
    const restoredList = effectiveConfigs.map((cs) => {
      const os =
        origConfigs.find((o) => o.name === cs.name) ??
        (origConfigs.length === 1 && effectiveConfigs.length === 1 ? origConfigs[0] : undefined)
      if (!os) return cloneEditableConfig(cs)
      if (hasDotEnvSupport) {
        nextEnvText = restoreDotEnvBoundVars(os, cs, origEnvMap, nextEnvText)
      }
      return restoreServiceChangedValues(os, cs)
    })
    setVisualDrafts({})
    setVolKindOverrides({})
    setCustomUserForceOpen({})
    if (hasDotEnvSupport && nextEnvText !== envText) {
      onChangeEnvText?.(nextEnvText)
    }
    onRestoreAllChangedValues(restoredList)
  }

  const handleSectionRestore = (
    section: 'runtime' | 'envs' | 'ports' | 'volumes' | 'devices',
  ) => {
    if (!activeSvc || !origActiveSvc) return
    const nextSvc = restoreServiceChangedValues(origActiveSvc, activeSvc, section)
    if (section === 'runtime') {
      setCustomUserForceOpen((prev) => {
        const copy = { ...prev }
        delete copy[activeSvc.name]
        return copy
      })
    }
    if (section === 'volumes') {
      const prefix = `${activeSvc.name}:`
      setVolKindOverrides((prev) => {
        const copy: Record<string, 'bind' | 'volume'> = {}
        for (const [k, val] of Object.entries(prev)) {
          if (!k.startsWith(prefix)) {
            copy[k] = val
          }
        }
        return copy
      })
    }
    if (hasDotEnvSupport && (section === 'envs' || section === 'ports' || section === 'volumes')) {
      const nextEnvText = restoreDotEnvBoundVars(
        origActiveSvc,
        activeSvc,
        origEnvMap,
        envText,
        section,
      )
      if (nextEnvText !== envText) {
        onChangeEnvText?.(nextEnvText)
      }
    }
    emitServiceChange(activeSvc.name, nextSvc)
  }

  const restoreDotEnvKeys = (varNames: string[]) => {
    if (!hasDotEnvSupport || !onChangeEnvText || varNames.length === 0) return
    const unique = Array.from(new Set(varNames.map((v) => v.trim()).filter(Boolean)))
    if (unique.length === 0) return
    let nextEnvText = envText
    for (const varName of unique) {
      const hasOrig = Object.prototype.hasOwnProperty.call(origEnvMap, varName)
      nextEnvText = hasOrig
        ? mergeDotEnvText(nextEnvText, { [varName]: origEnvMap[varName] })
        : removeDotEnvKey(nextEnvText, varName)
    }
    if (nextEnvText !== envText) {
      onChangeEnvText(nextEnvText)
    }
  }

  const handleRestoreSingleDiffItem = (it: DiffChangedItem) => {
    const targetCur = effectiveConfigs.find((c) => c.name === it.serviceName)
    const targetOrig =
      origConfigs.find((o) => o.name === it.serviceName) ??
      (origConfigs.length === 1 && effectiveConfigs.length === 1 ? origConfigs[0] : undefined)
    if (!targetCur || !targetOrig) return
    const draft = cloneEditableConfig(targetCur)
    switch (it.kind) {
      case 'net':
        draft.networkMode = targetOrig.networkMode
        draft.networkSource = targetOrig.networkSource
        break
      case 'restart':
        draft.restartPolicy = targetOrig.restartPolicy
        break
      case 'user':
        draft.user = targetOrig.user
        setCustomUserForceOpen((prev) => {
          const copy = { ...prev }
          delete copy[targetCur.name]
          return copy
        })
        break
      case 'priv':
        draft.privileged = targetOrig.privileged
        break
      case 'env': {
        const oe = targetOrig.envs.find((x) => x.key.trim() === it.itemKey)
        if (oe) {
          const envVarsToRestore: string[] = []
          draft.envs = draft.envs.map((ce) => {
            if (ce.key.trim() !== it.itemKey) return ce
            const bound = extractSingleVarBinding(oe.value) ?? extractSingleVarBinding(ce.value)
            if (bound) envVarsToRestore.push(bound.name)
            return { ...ce, value: oe.value, passthrough: oe.passthrough }
          })
          restoreDotEnvKeys(envVarsToRestore)
        }
        break
      }
      case 'port': {
        const op = targetOrig.ports.find(
          (x) => `${x.containerPort.trim()}/${(x.protocol || 'tcp').toLowerCase()}` === it.itemKey,
        )
        if (op) {
          const portVarsToRestore: string[] = []
          draft.ports = draft.ports.map((cp) => {
            if (
              `${cp.containerPort.trim()}/${(cp.protocol || 'tcp').toLowerCase()}` !== it.itemKey
            ) {
              return cp
            }
            const hpBound =
              extractSingleVarBinding(op.hostPort) ?? extractSingleVarBinding(cp.hostPort)
            if (hpBound) portVarsToRestore.push(hpBound.name)
            const ipBound =
              extractSingleVarBinding(op.hostIp ?? '') ?? extractSingleVarBinding(cp.hostIp ?? '')
            if (ipBound) portVarsToRestore.push(ipBound.name)
            const restored = { ...cp, hostPort: op.hostPort }
            if (op.hostIp && op.hostIp.trim() !== '') {
              restored.hostIp = op.hostIp
            } else {
              delete restored.hostIp
            }
            return restored
          })
          restoreDotEnvKeys(portVarsToRestore)
        }
        break
      }
      case 'vol': {
        const ov = targetOrig.volumes.find((x) => x.containerPath.trim() === it.itemKey)
        if (ov) {
          const volVarsToRestore: string[] = []
          draft.volumes = draft.volumes.map((cv, idx) => {
            if (cv.containerPath.trim() === it.itemKey) {
              const bound =
                extractSingleVarBinding(ov.hostPath) ?? extractSingleVarBinding(cv.hostPath)
              if (bound) volVarsToRestore.push(bound.name)
              setVolKindOverrides((prev) => {
                const copy = { ...prev }
                delete copy[`${targetCur.name}:${idx}`]
                return copy
              })
              return { ...cv, hostPath: ov.hostPath, mode: ov.mode || 'rw' }
            }
            return cv
          })
          restoreDotEnvKeys(volVarsToRestore)
        }
        break
      }
      case 'dev': {
        const od = targetOrig.devices.find(
          (x) => (x.containerPath || x.hostPath).trim() === it.itemKey,
        )
        if (od) {
          draft.devices = draft.devices.map((cd) => {
            if (xOrHost(cd) !== it.itemKey) return cd
            const restored = { ...cd, hostPath: od.hostPath }
            if (od.permissions && od.permissions.trim() !== '') {
              restored.permissions = od.permissions
            } else {
              delete restored.permissions
            }
            return restored
          })
        }
        break
      }
    }
    emitServiceChange(targetCur.name, draft)
  }

  function xOrHost(cd: { hostPath: string; containerPath: string }) {
    return (cd.containerPath || cd.hostPath).trim()
  }

  const rollRandomFreePort = (rowIdx: number, proto: string) => {
    if (!activeSvc) return
    const isUdp = proto.toLowerCase() === 'udp'
    const usedSet = new Set<number>(isUdp ? allOccupiedUdp : allOccupiedTcp)
    for (const s of effectiveConfigs) {
      for (const p of s.ports) {
        const effHp =
          mode === 'yaml'
            ? expandComposeValue(p.hostPort.trim(), envMap).value.trim()
            : p.hostPort.trim()
        const n = Number.parseInt(effHp, 10)
        if (!Number.isNaN(n) && n > 0) usedSet.add(n)
      }
    }
    let picked = 18080
    for (let attempt = 0; attempt < 120; attempt++) {
      const cand = 10000 + Math.floor(Math.random() * 45000)
      if (!usedSet.has(cand)) {
        picked = cand
        break
      }
    }
    const rowKey = `${activeSvc.name}:${rowIdx}`
    setRolledPortRows((prev) => ({ ...prev, [rowKey]: true }))
    const targetPortObj = activeSvc.ports[rowIdx]
    const boundVar =
      hasDotEnvSupport && targetPortObj ? extractSingleVarBinding(targetPortObj.hostPort) : null
    if (boundVar) {
      updateDotEnvVar(boundVar.name, String(picked))
      return
    }
    updateActiveSvc((d) => {
      if (d.ports[rowIdx]) {
        d.ports[rowIdx].hostPort = String(picked)
      }
    })
  }

  const handleImportLocalDotEnvFile = async (file: File) => {
    if (!onChangeEnvText) return
    try {
      const text = await file.text()
      const importedMap = parseDotEnvText(text)
      // 仅更新前端草稿态，由用户最终点击保存/安装时原子落盘，避免提前改写目标机器线上 .env
      const nextText =
        envText.trim() === '' ? text : mergeDotEnvText(text, parseDotEnvText(envText))
      const finalMerged =
        envText.trim() === ''
          ? text
          : mergeDotEnvText(
              nextText,
              Object.fromEntries(
                Object.entries(importedMap).filter(([, v]) => v.trim() !== ''),
              ),
            )
      onChangeEnvText(finalMerged)
      message.success(t.configEditor.dotEnvImportedMsg)
    } catch (e) {
      showApiError(e)
    }
  }

  const handleUploadEnvFileToHost = async (file: File) => {
    if (!hostId || !activeSvc) return
    const curPath = activeSvc.envFiles?.[0] || ''
    const baseDir =
      composeBaseDir ||
      defaultUploadDir ||
      `/volume1/docker/${activeSvc.name.trim() || 'app'}`
    const targetPath = buildUploadTargetPath(curPath, baseDir, file.name || '.env')
    setUploadingKey('envfile')
    try {
      const fileText = await file.text()
      const res = await api.uploadHostFile(hostId, file, {
        targetPath,
        mode: '0600',
      })
      updateActiveSvc((d) => {
        const rest = (d.envFiles ?? []).slice(1)
        d.envFiles = [res.path, ...rest]
      })
      const normUploaded = res.path.trim().replace(/\/+$/, '')
      const normProjectEnv = effectiveEnvPath.trim().replace(/\/+$/, '')
      if (hasDotEnvSupport && normUploaded && normUploaded === normProjectEnv) {
        onChangeEnvText?.(fileText)
      }
      message.success(t.configEditor.uploadedFileMsg.replace('{path}', res.path))
    } catch (e) {
      showApiError(e)
    } finally {
      setUploadingKey(null)
    }
  }

  const handleUploadVolumeFileToHost = async (file: File, rowIdx: number) => {
    if (!hostId || !activeSvc) return
    const curRow = activeSvc.volumes[rowIdx]
    if (!curRow) return
    const baseDir =
      composeBaseDir ||
      defaultUploadDir ||
      `/volume1/docker/${activeSvc.name.trim() || 'app'}`
    const targetPath = buildUploadTargetPath(curRow.hostPath, baseDir, file.name)
    const rowKey = `${activeSvc.name}:${rowIdx}`
    setUploadingKey(`vol:${rowKey}`)
    try {
      const res = await api.uploadHostFile(hostId, file, { targetPath })
      setDirExistsMap((prev) => ({ ...prev, [res.path]: true }))
      setVolKindOverrides((prev) => ({ ...prev, [rowKey]: 'bind' }))
      updateActiveSvc((d) => {
        if (d.volumes[rowIdx]) {
          d.volumes[rowIdx].hostPath = res.path
          if (!d.volumes[rowIdx].containerPath.trim()) {
            const cleanLeaf = file.name.replace(/\\/g, '/').split('/').pop() || 'config'
            d.volumes[rowIdx].containerPath = `/app/${cleanLeaf}`
          }
        }
      })
      message.success(t.configEditor.uploadedFileMsg.replace('{path}', res.path))
    } catch (e) {
      showApiError(e)
    } finally {
      setUploadingKey(null)
    }
  }

  const handleCreateSingleDir = async (resolvedPath: string) => {
    if (!hostId || !resolvedPath) return
    setCreatingDirKey(resolvedPath)
    try {
      await api.mkdirHostDirs(hostId, [resolvedPath])
      setDirExistsMap((prev) => ({ ...prev, [resolvedPath]: true }))
      message.success(t.configEditor.volDirCreatedMsg.replace('{path}', resolvedPath))
    } catch (e) {
      showApiError(e)
    } finally {
      setCreatingDirKey(null)
    }
  }

  const activeMissingBindDirs = useMemo(() => {
    if (!activeSvc) return []
    const out: string[] = []
    const seen = new Set<string>()
    activeSvc.volumes.forEach((v, idx) => {
      if (isDsmRestrictedCmd && dsmUnsupportedState.volRowReasons.has(idx)) return
      const rowKey = `${activeSvc.name}:${idx}`
      const resolvedHostExpr =
        mode === 'yaml' ? expandComposeValue(v.hostPath, envMap).value.trim() : v.hostPath.trim()
      const kind =
        volKindOverrides[rowKey] ??
        (resolvedHostExpr === '' ? 'bind' : isBindMountPath(resolvedHostExpr) ? 'bind' : 'volume')
      if (kind !== 'bind') return
      if (resolvedHostExpr.includes('$')) return
      const resolved = resolveCheckBindPath(resolvedHostExpr, composeBaseDir)
      if (resolved && dirExistsMap[resolved] === false && !seen.has(resolved)) {
        seen.add(resolved)
        out.push(resolved)
      }
    })
    return out
  }, [
    activeSvc,
    composeBaseDir,
    dirExistsMap,
    dsmUnsupportedState.volRowReasons,
    envMap,
    isDsmRestrictedCmd,
    mode,
    volKindOverrides,
  ])

  const handleCreateAllActiveDirs = async () => {
    if (!hostId || activeMissingBindDirs.length === 0) return
    setCreatingDirKey('__ALL__')
    try {
      await api.mkdirHostDirs(hostId, activeMissingBindDirs)
      setDirExistsMap((prev) => {
        const next = { ...prev }
        for (const p of activeMissingBindDirs) next[p] = true
        return next
      })
      message.success(
        t.configEditor.volAllDirsCreatedMsg.replace('{n}', String(activeMissingBindDirs.length)),
      )
    } catch (e) {
      showApiError(e)
    } finally {
      setCreatingDirKey(null)
    }
  }

  // 问号帮助浮层渲染器（默认向下展开并开启自动防溢出，避免遮挡上方步骤条）
  const renderHelpIcon = (
    title: string,
    items?: { code: string; desc: string }[],
    desc?: string,
    alignRight?: boolean,
  ) => (
    <Popover
      placement={alignRight ? 'bottomRight' : 'bottomLeft'}
      trigger={['hover', 'click']}
      content={
        <div style={{ maxWidth: 360, fontSize: 12, lineHeight: 1.6 }}>
          <div style={{ fontWeight: 600, marginBottom: 6, color: token.colorText }}>{title}</div>
          {desc && <div style={{ color: token.colorTextSecondary }}>{desc}</div>}
          {items && (
            <Flex vertical gap={6}>
              {items.map((it) => (
                <div key={it.code}>
                  <Typography.Text code style={{ fontSize: 11.5, fontWeight: 600 }}>
                    {it.code}
                  </Typography.Text>
                  <span style={{ color: token.colorTextSecondary, marginLeft: 4 }}>{it.desc}</span>
                </div>
              ))}
            </Flex>
          )}
        </div>
      }
    >
      <QuestionCircleOutlined
        style={{
          fontSize: 13,
          color: token.colorTextTertiary,
          cursor: 'help',
          marginLeft: 4,
          flexShrink: 0,
        }}
      />
    </Popover>
  )

  // 方案 B：字段下方中性紧凑「旧XX」还原条（纯净无黄橙色块）
  const renderOldHintBar = (oldLabel: string, oldVal: string, onRestore: () => void) => (
    <Flex
      align="center"
      justify="space-between"
      gap={8}
      style={{
        marginTop: 4,
        padding: '3px 8px',
        borderRadius: token.borderRadiusSM,
        background: token.colorFillQuaternary,
        border: `1px solid ${token.colorBorderSecondary}`,
        fontSize: 12,
      }}
    >
      <Typography.Text
        type="secondary"
        ellipsis={{ tooltip: `${oldLabel}${locale === 'zh-CN' ? '：' : ': '}${oldVal}` }}
        style={{ fontSize: 11.5, minWidth: 0 }}
      >
        <span>
          {oldLabel}
          {locale === 'zh-CN' ? '：' : ': '}
        </span>
        <span style={{ fontFamily: token.fontFamilyCode, color: token.colorText }}>{oldVal}</span>
      </Typography.Text>
      <Typography.Link
        onClick={onRestore}
        style={{
          fontSize: 11.5,
          flexShrink: 0,
          display: 'inline-flex',
          alignItems: 'center',
          gap: 3,
        }}
      >
        <RollbackOutlined style={{ fontSize: 11 }} />
        {t.configEditor.restoreSingleBtn}
      </Typography.Link>
    </Flex>
  )

  // 缺少旧项虚线找回条
  const renderMissingOldBar = (missingLabel: string, specText: string, onRecover: () => void) => (
    <Flex
      align="center"
      justify="space-between"
      gap={8}
      style={{
        marginTop: 6,
        padding: '4px 10px',
        borderRadius: token.borderRadiusSM,
        border: `1px dashed ${token.colorBorder}`,
        background: token.colorFillAlter,
        fontSize: 12,
      }}
    >
      <Typography.Text
        type="secondary"
        ellipsis={{ tooltip: `${missingLabel} ${specText}` }}
        style={{ fontSize: 12, minWidth: 0 }}
      >
        <span>{missingLabel} </span>
        <span style={{ fontFamily: token.fontFamilyCode, color: token.colorText }}>{specText}</span>
      </Typography.Text>
      <Typography.Link onClick={onRecover} style={{ fontSize: 12, flexShrink: 0, fontWeight: 500 }}>
        {t.configEditor.recoverMissingBtn}
      </Typography.Link>
    </Flex>
  )

  const renderTrashBtn = (key: string, onClick: () => void, extraClassName?: string) => {
    const hovered = hoveredTrashKey === key
    return (
      <Tooltip title={t.versionPicker.removeRowTip}>
        <Button
          type="text"
          icon={<DeleteOutlined />}
          aria-label={t.versionPicker.removeRowTip}
          className={extraClassName}
          onMouseEnter={() => setHoveredTrashKey(key)}
          onMouseLeave={() => setHoveredTrashKey((cur) => (cur === key ? null : cur))}
          onClick={onClick}
          style={{
            width: 28,
            height: 32,
            minWidth: 28,
            padding: 0,
            color: hovered ? token.colorError : token.colorTextTertiary,
            flexShrink: 0,
          }}
        />
      </Tooltip>
    )
  }

  const activePortErrorsCount = useMemo(() => {
    if (!activeSvc) return 0
    const nm = normalizeNetMode(activeSvc.networkMode)
    if (nm === 'host' || nm === 'none') return 0
    let cnt = 0
    for (const p of activeSvc.ports) {
      if (
        validatePortRow(p, {
          mode,
          envMap,
          portFreq: validationState.portFreq,
          portOccupiedMap,
          selfRunningPorts: origRunningPortSet,
        }).hasError
      ) {
        cnt++
      }
    }
    return cnt
  }, [activeSvc, envMap, mode, origRunningPortSet, portOccupiedMap, validationState.portFreq])

  const activeVolErrorsCount = useMemo(() => {
    if (!activeSvc) return 0
    let cnt = 0
    activeSvc.volumes.forEach((v, idx) => {
      const rowKey = `${activeSvc.name}:${idx}`
      if (
        validateVolumeRow(v, {
          mode,
          envMap,
          kindOverride: volKindOverrides[rowKey],
          composeBaseDir,
          hostId,
          dirExistsMap,
        }).hasError
      ) {
        cnt++
      }
    })
    return cnt
  }, [activeSvc, composeBaseDir, dirExistsMap, envMap, hostId, mode, volKindOverrides])

  const cardShellStyle: React.CSSProperties = {
    borderRadius: token.borderRadiusLG,
    border: `1px solid ${token.colorBorderSecondary}`,
    background: token.colorBgContainer,
    display: 'flex',
    flexDirection: 'column',
    overflow: 'hidden',
  }

  const cardHeaderStyle: React.CSSProperties = {
    padding: '8px 12px',
    background: token.colorFillAlter,
    borderBottom: `1px solid ${token.colorBorderSecondary}`,
  }

  const colHeaderStyle: React.CSSProperties = {
    padding: '6px 12px',
    fontSize: 12,
    fontWeight: 600,
    color: token.colorTextSecondary,
    background: token.colorFillQuaternary,
    borderBottom: `1px solid ${token.colorSplit}`,
  }

  const hasChangedValues = diff.changed.length > 0
  const hasAddedOrRemoved = diff.added.length > 0 || diff.removed.length > 0
  const showInfoPopover = isUpdateScene && (hasChangedValues || hasAddedOrRemoved)

  const summaryPopoverContent = (
    <div style={{ maxWidth: 380, fontSize: 12, lineHeight: 1.55 }}>
      <div style={{ fontWeight: 600, marginBottom: 4 }}>{t.configEditor.tipPopoverTitle}</div>
      <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginBottom: 6 }}>
        {hasChangedValues ? t.configEditor.tipHeaderWithChanged : t.configEditor.tipHeaderNoChanged}
      </Typography.Text>

      {diff.changed.length > 0 && (
        <div style={{ paddingTop: 6, marginTop: 6, borderTop: `1px dashed ${token.colorSplit}` }}>
          <div style={{ fontWeight: 600, marginBottom: 4 }}>
            {t.configEditor.tipChangedTitle.replace('{n}', String(diff.changed.length))}
          </div>
          {diff.changed.map((it, idx) => (
            <Flex
              key={`${it.label}-${idx}`}
              align="center"
              justify="space-between"
              gap={8}
              style={{ marginBottom: 3 }}
            >
              <span
                style={{
                  fontFamily: token.fontFamilyCode,
                  fontSize: 11.5,
                  wordBreak: 'break-all',
                }}
              >
                {it.label}: <span style={{ color: token.colorTextSecondary }}>{it.to}</span> →{' '}
                <strong style={{ color: token.colorPrimary }}>{it.from}</strong>
              </span>
              {it.kind && (
                <Typography.Link
                  onClick={() => handleRestoreSingleDiffItem(it)}
                  style={{ fontSize: 11.5, flexShrink: 0 }}
                >
                  <RollbackOutlined style={{ fontSize: 10, marginRight: 2 }} />
                  {t.configEditor.restoreSingleBtn}
                </Typography.Link>
              )}
            </Flex>
          ))}
        </div>
      )}

      {diff.added.length > 0 && (
        <div style={{ paddingTop: 6, marginTop: 6, borderTop: `1px dashed ${token.colorSplit}` }}>
          <div style={{ fontWeight: 600, marginBottom: 3 }}>{t.configEditor.tipAddedTitle}</div>
          {diff.added.map((s, idx) => (
            <div
              key={`add-${idx}`}
              style={{
                fontFamily: token.fontFamilyCode,
                fontSize: 11.5,
                color: token.colorTextSecondary,
                wordBreak: 'break-all',
                marginBottom: 2,
              }}
            >
              + {s}
            </div>
          ))}
        </div>
      )}

      {diff.removed.length > 0 && (
        <div style={{ paddingTop: 6, marginTop: 6, borderTop: `1px dashed ${token.colorSplit}` }}>
          <div style={{ fontWeight: 600, marginBottom: 3 }}>{t.configEditor.tipRemovedTitle}</div>
          {diff.removed.map((s, idx) => (
            <div
              key={`rem-${idx}`}
              style={{
                fontFamily: token.fontFamilyCode,
                fontSize: 11.5,
                color: token.colorTextSecondary,
                wordBreak: 'break-all',
                marginBottom: 2,
              }}
            >
              - {s}
            </div>
          ))}
        </div>
      )}
    </div>
  )

  const lineDiff = useMemo(
    () =>
      isUpdateScene && updateCodeTab === 'diff'
        ? computeLineDiff(origTextValue, textValue)
        : null,
    [isUpdateScene, origTextValue, textValue, updateCodeTab],
  )

  // 运行参数下拉项构建
  const curNet = activeSvc ? normalizeNetMode(activeSvc.networkMode) : 'bridge'
  const origNet = origActiveSvc ? normalizeNetMode(origActiveSvc.networkMode) : 'bridge'
  const netChanged = Boolean(origActiveSvc && origNet !== curNet)

  const netSelectOptions = useMemo(() => {
    const baseOpts = [
      { value: 'bridge', label: t.configEditor.netOptBridge },
      { value: 'host', label: t.configEditor.netOptHost },
      { value: 'none', label: t.configEditor.netOptNone },
    ]
    const extraSet = new Set<string>(customNetworks)
    if (curNet && !['bridge', 'host', 'none'].includes(curNet)) {
      extraSet.add(curNet)
    }
    if (origNet && !['bridge', 'host', 'none'].includes(origNet)) {
      extraSet.add(origNet)
    }
    if (extraSet.size === 0) return baseOpts
    return [
      ...baseOpts,
      {
        label: t.configEditor.netGroupExisting,
        options: Array.from(extraSet).map((nm) => ({
          value: nm,
          label: t.configEditor.netOptCustomFmt.replace('{name}', nm),
        })),
      },
    ]
  }, [curNet, customNetworks, origNet, t.configEditor])

  const curRp = activeSvc ? normalizeRestart(activeSvc.restartPolicy) || 'no' : 'unless-stopped'
  const origRp = origActiveSvc ? normalizeRestart(origActiveSvc.restartPolicy) || 'no' : curRp
  const rpChanged = Boolean(origActiveSvc && origRp !== curRp)

  const curUser = activeSvc ? activeSvc.user.trim() : ''
  const origUser = origActiveSvc ? origActiveSvc.user.trim() : ''
  const userChanged = Boolean(origActiveSvc && origUser !== curUser)

  const presetUserValues = useMemo(() => new Set(hostUsers.map((u) => u.uidGid)), [hostUsers])
  const activeUserForceCustom = Boolean(activeSvc && customUserForceOpen[activeSvc.name])
  const isCustomUserActive =
    activeUserForceCustom || (curUser !== '' && !presetUserValues.has(curUser))
  const userSelectValue = isCustomUserActive ? '__custom__' : curUser

  const curPriv = Boolean(activeSvc?.privileged)
  const origPriv = Boolean(origActiveSvc?.privileged)
  const privChanged = Boolean(origActiveSvc && origPriv !== curPriv)

  // 缺失旧项列表（按卡片分类，供底部一键找回）
  const missingOldPorts = useMemo(() => {
    if (!origActiveSvc || !activeSvc) return []
    return origActiveSvc.ports.filter((op) => {
      const pk = `${op.containerPort.trim()}/${(op.protocol || 'tcp').toLowerCase()}`
      return (
        op.containerPort.trim() !== '' &&
        !activeSvc.ports.some(
          (cp) => `${cp.containerPort.trim()}/${(cp.protocol || 'tcp').toLowerCase()}` === pk,
        )
      )
    })
  }, [activeSvc, origActiveSvc])

  const missingOldVols = useMemo(() => {
    if (!origActiveSvc || !activeSvc) return []
    return origActiveSvc.volumes.filter((ov) => {
      const target = ov.containerPath.trim()
      return target !== '' && !activeSvc.volumes.some((cv) => cv.containerPath.trim() === target)
    })
  }, [activeSvc, origActiveSvc])

  const missingOldEnvs = useMemo(() => {
    if (!origActiveSvc || !activeSvc) return []
    return origActiveSvc.envs.filter((oe) => {
      const k = oe.key.trim()
      return k !== '' && !activeSvc.envs.some((ce) => ce.key.trim() === k)
    })
  }, [activeSvc, origActiveSvc])

  const missingOldDevs = useMemo(() => {
    if (!origActiveSvc || !activeSvc) return []
    return origActiveSvc.devices.filter((od) => {
      const target = (od.containerPath || od.hostPath).trim()
      return (
        target !== '' &&
        !activeSvc.devices.some((cd) => (cd.containerPath || cd.hostPath).trim() === target)
      )
    })
  }, [activeSvc, origActiveSvc])

  const modifiedInputStyle = (changed: boolean): React.CSSProperties =>
    changed ? { borderColor: token.colorPrimaryBorder } : {}

  const toolbarTitleStyle: React.CSSProperties = {
    height: 24,
    fontSize: 13,
    lineHeight: '24px',
    display: 'inline-flex',
    alignItems: 'center',
  }

  const toolbarToggleLinkStyle: React.CSSProperties = {
    height: 24,
    fontSize: 13,
    lineHeight: '24px',
    display: 'inline-flex',
    alignItems: 'center',
    gap: 4,
  }

  const cardRestoreLinkStyle: React.CSSProperties = {
    height: 24,
    fontSize: 12,
    lineHeight: '24px',
    display: 'inline-flex',
    alignItems: 'center',
    gap: 3,
  }

  return (
    <Flex vertical gap={12}>
      {dsmUnsupportedState.totalCount > 0 && (
        <Alert
          type="warning"
          showIcon
          title={(isDsmRestrictedCmd
            ? t.configEditor.dsmUnsupportedAlertTitle
            : t.configEditor.standaloneUnsupportedAlertTitle
          ).replace('{n}', String(dsmUnsupportedState.totalCount))}
          description={t.configEditor.dsmUnsupportedAlertDesc}
          action={
            onSwitchToCompose ? (
              <Button type="primary" size="small" onClick={onSwitchToCompose}>
                {t.configEditor.dsmSwitchToComposeBtn}
              </Button>
            ) : undefined
          }
        />
      )}

      {/* 顶栏：新建态折叠代码开关 + 启动复选框；更新态 [当前配置 | 对比旧配置] + 恢复个性化配置 */}
      <Flex wrap="wrap" align="center" justify="space-between" gap={8} style={{ minHeight: 24 }}>
        <Flex align="center" gap={12} wrap="wrap">
          <Typography.Text strong style={toolbarTitleStyle}>
            {mode === 'yaml' ? t.configEditor.yamlBoxLabel : t.configEditor.cmdBoxLabel}
          </Typography.Text>

          {isUpdateScene ? (
            <Segmented
              size="small"
              value={updateCodeTab}
              onChange={(v) => setUpdateCodeTab(v as 'current' | 'diff')}
              options={[
                { value: 'current', label: t.configEditor.segCurrentConfig },
                { value: 'diff', label: t.configEditor.segCompareOld },
              ]}
            />
          ) : (
            <Typography.Link
              onClick={() => setCreateTextExpanded((v) => !v)}
              style={toolbarToggleLinkStyle}
            >
              {createTextExpanded ? (
                <CaretDownOutlined style={{ fontSize: 11, lineHeight: 1 }} />
              ) : (
                <CaretRightOutlined style={{ fontSize: 11, lineHeight: 1 }} />
              )}
              <span>
                {mode === 'yaml'
                  ? createTextExpanded
                    ? t.configEditor.collapseYamlBtn
                    : t.configEditor.expandYamlBtn
                  : createTextExpanded
                    ? t.configEditor.collapseCmdBtn
                    : t.configEditor.expandCmdBtn}
              </span>
            </Typography.Link>
          )}

          {hasDotEnvSupport && (
            <Typography.Link
              onClick={() => setDotEnvExpanded((v) => !v)}
              style={toolbarToggleLinkStyle}
            >
              {dotEnvExpanded ? (
                <CaretDownOutlined style={{ fontSize: 11, lineHeight: 1 }} />
              ) : (
                <CaretRightOutlined style={{ fontSize: 11, lineHeight: 1 }} />
              )}
              <span>
                {dotEnvExpanded
                  ? t.configEditor.collapseDotEnvBtn
                  : allDotEnvRows.length > 0
                    ? t.configEditor.expandDotEnvBtn.replace('{n}', String(allDotEnvRows.length))
                    : t.configEditor.expandDotEnvEmptyBtn}
              </span>
            </Typography.Link>
          )}
        </Flex>

        {isUpdateScene ? (
          <Space size={6} wrap align="center">
            {hasChangedValues && (
              <Button
                size="small"
                type="primary"
                ghost
                onClick={handleRestorePersonalizedAll}
              >
                {t.configEditor.restorePersonalizedCountBtn.replace(
                  '{n}',
                  String(diff.changed.length),
                )}
              </Button>
            )}

            {showInfoPopover && (
              <Popover
                placement="bottomRight"
                trigger={['hover', 'click']}
                content={summaryPopoverContent}
              >
                <span
                  role="button"
                  tabIndex={0}
                  aria-label={t.configEditor.tipPopoverTitle}
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    width: 20,
                    height: 20,
                    borderRadius: '50%',
                    border: `1.5px solid ${token.colorPrimary}`,
                    background: token.colorPrimaryBg,
                    color: token.colorPrimary,
                    fontSize: 12,
                    fontWeight: 700,
                    lineHeight: 1,
                    cursor: 'pointer',
                    userSelect: 'none',
                  }}
                >
                  !
                </span>
              </Popover>
            )}

            <Button
              size="small"
              disabled={
                textValue === origTextValue &&
                envText === origEnvText &&
                Object.keys(visualDrafts).length === 0
              }
              onClick={() => {
                setVisualDrafts({})
                setVolKindOverrides({})
                setCustomUserForceOpen({})
                onResetAll()
              }}
            >
              {t.configEditor.restoreAllBtn}
            </Button>
          </Space>
        ) : (
          onChangeStartAfterCreate && (
            <Checkbox
              checked={startAfterCreate}
              onChange={(e) => onChangeStartAfterCreate(e.target.checked)}
              style={{ height: 24, fontSize: 13, lineHeight: '24px', alignItems: 'center' }}
            >
              {t.configEditor.startAfterCreateCheckbox}
            </Checkbox>
          )
        )}
      </Flex>

      {/* 隐藏的本地文件选择器（供 .env 导入、env_file 上传、目录挂载单文件一步上传复用） */}
      <input
        ref={dotEnvUploadInputRef}
        type="file"
        style={{ display: 'none' }}
        onChange={(e) => {
          const f = e.target.files?.[0]
          e.target.value = ''
          if (f) void handleImportLocalDotEnvFile(f)
        }}
      />
      <input
        ref={envFileUploadInputRef}
        type="file"
        style={{ display: 'none' }}
        onChange={(e) => {
          const f = e.target.files?.[0]
          e.target.value = ''
          if (f) void handleUploadEnvFileToHost(f)
        }}
      />
      <input
        ref={volFileUploadInputRef}
        type="file"
        style={{ display: 'none' }}
        onChange={(e) => {
          const f = e.target.files?.[0]
          const rowIdx = pendingVolUploadIdxRef.current
          pendingVolUploadIdxRef.current = null
          e.target.value = ''
          if (f && rowIdx !== null) void handleUploadVolumeFileToHost(f, rowIdx)
        }}
      />

      {/* 代码编辑框或双栏对比视图 */}
      {(isUpdateScene || createTextExpanded || dsmUnsupportedState.cliFlagsUnsupported) && (
        <>
          {isUpdateScene && updateCodeTab === 'diff' && lineDiff ? (
            <Row gutter={8}>
              <Col xs={24} md={12}>
                <div
                  style={{
                    borderRadius: token.borderRadius,
                    border: `1px solid ${token.colorBorderSecondary}`,
                    overflow: 'hidden',
                  }}
                >
                  <div
                    style={{
                      padding: '4px 10px',
                      fontSize: 11.5,
                      fontWeight: 600,
                      color: token.colorTextSecondary,
                      background: token.colorFillAlter,
                      borderBottom: `1px solid ${token.colorSplit}`,
                    }}
                  >
                    {t.configEditor.oldConfigPaneTitle}
                  </div>
                  <pre
                    style={{
                      margin: 0,
                      padding: '8px 0',
                      maxHeight: 176,
                      overflow: 'auto',
                      fontFamily: token.fontFamilyCode,
                      fontSize: 12,
                      lineHeight: 1.55,
                      background: token.colorBgContainer,
                    }}
                  >
                    {lineDiff.oldLines.map((line, i) => (
                      <div
                        key={`old-${i}`}
                        style={{
                          paddingInline: 10,
                          background: lineDiff.oldFlags[i] ? token.colorFillSecondary : 'transparent',
                          color: lineDiff.oldFlags[i] ? token.colorText : token.colorTextSecondary,
                        }}
                      >
                        {line || ' '}
                      </div>
                    ))}
                  </pre>
                </div>
              </Col>
              <Col xs={24} md={12}>
                <div
                  style={{
                    borderRadius: token.borderRadius,
                    border: `1px solid ${token.colorPrimaryBorder}`,
                    overflow: 'hidden',
                  }}
                >
                  <div
                    style={{
                      padding: '4px 10px',
                      fontSize: 11.5,
                      fontWeight: 600,
                      color: token.colorPrimary,
                      background: token.colorPrimaryBg,
                      borderBottom: `1px solid ${token.colorSplit}`,
                    }}
                  >
                    {t.configEditor.newConfigPaneTitle}
                  </div>
                  <pre
                    style={{
                      margin: 0,
                      padding: '8px 0',
                      maxHeight: 176,
                      overflow: 'auto',
                      fontFamily: token.fontFamilyCode,
                      fontSize: 12,
                      lineHeight: 1.55,
                      background: token.colorBgContainer,
                    }}
                  >
                    {lineDiff.newLines.map((line, i) => (
                      <div
                        key={`new-${i}`}
                        style={{
                          paddingInline: 10,
                          background: lineDiff.newFlags[i] ? token.colorPrimaryBg : 'transparent',
                          color: lineDiff.newFlags[i] ? token.colorPrimary : token.colorText,
                          fontWeight: lineDiff.newFlags[i] ? 500 : 400,
                        }}
                      >
                        {line || ' '}
                      </div>
                    ))}
                  </pre>
                </div>
              </Col>
            </Row>
          ) : (
            <div>
              <Input.TextArea
                rows={isUpdateScene ? 6 : 5}
                spellCheck={false}
                status={dsmUnsupportedState.cliFlagsUnsupported ? 'error' : undefined}
                value={textValue}
                onChange={(e) => {
                  const val = e.target.value
                  lastEmittedTextRef.current = val
                  setVisualDrafts({})
                  setVolKindOverrides({})
                  setCustomUserForceOpen({})
                  onChangeText(val)
                }}
                style={{
                  fontFamily: token.fontFamilyCode,
                  fontSize: 12.5,
                  lineHeight: 1.55,
                }}
              />
              {dsmUnsupportedState.cliFlagsUnsupported && (
                <div
                  style={{
                    marginTop: 4,
                    fontSize: 12,
                    color: token.colorError,
                    lineHeight: 1.45,
                  }}
                >
                  {t.configEditor.dsmUnsupportedCliFlagsMsg.replace(
                    '{flags}',
                    dsmUnsupportedState.cliFlags.join(', '),
                  )}
                </div>
              )}
            </div>
          )}
        </>
      )}

      {/* 默认折叠的 .env 环境文件面板（顶部显示具体可编辑存储路径 + 浏览目录 + 一步上传本地文件） */}
      {hasDotEnvSupport && dotEnvExpanded && (
        <div
          style={{
            borderRadius: token.borderRadiusLG,
            border: `1px solid ${token.colorBorderSecondary}`,
            background: token.colorBgContainer,
            overflow: 'hidden',
          }}
        >
          <Flex
            wrap="wrap"
            align="center"
            justify="space-between"
            gap={8}
            style={{
              padding: '8px 12px',
              background: token.colorFillAlter,
              borderBottom: `1px solid ${token.colorBorderSecondary}`,
            }}
          >
            <Space size={8} wrap>
              <Segmented
                size="small"
                value={dotEnvTab}
                onChange={(v) => setDotEnvTab(v as 'kv' | 'raw')}
                options={[
                  { value: 'kv', label: `${t.configEditor.dotEnvTabKv} (${allDotEnvRows.length})` },
                  { value: 'raw', label: t.configEditor.dotEnvTabRaw },
                ]}
              />
            </Space>

            <Flex align="center" gap={6} style={{ flex: '1 1 320px', maxWidth: 480 }}>
              <Typography.Text
                type="secondary"
                style={{ fontSize: 12, flexShrink: 0 }}
              >
                {t.configEditor.storagePathLabel}
              </Typography.Text>
              <Input
                size="small"
                value={envPath !== undefined ? envPath : effectiveEnvPath}
                placeholder={effectiveEnvPath}
                onChange={(e) => onChangeEnvPath?.(e.target.value)}
                style={{
                  flex: 1,
                  minWidth: 0,
                  fontFamily: token.fontFamilyCode,
                  fontSize: 12,
                }}
                suffix={
                  hostId ? (
                    <Tooltip title={t.configEditor.volPickFolderTip}>
                      <FolderOpenOutlined
                        onClick={() => setSpecialFolderPicker('dotenv')}
                        style={{ color: token.colorTextSecondary, cursor: 'pointer' }}
                      />
                    </Tooltip>
                  ) : null
                }
              />
              <Tooltip title={t.configEditor.uploadLocalEnvTip}>
                <Button
                  size="small"
                  icon={<UploadOutlined />}
                  loading={uploadingKey === 'dotenv'}
                  onClick={() => dotEnvUploadInputRef.current?.click()}
                >
                  {t.configEditor.uploadFileShortBtn}
                </Button>
              </Tooltip>
            </Flex>
          </Flex>

          {dotEnvTab === 'raw' ? (
            <div style={{ padding: 10 }}>
              <Input.TextArea
                rows={6}
                spellCheck={false}
                value={envText}
                onChange={(e) => onChangeEnvText?.(e.target.value)}
                placeholder="APP_VERSION=0.1.1&#10;MYSQL_HOST_PORT=13306"
                style={{
                  fontFamily: token.fontFamilyCode,
                  fontSize: 12.5,
                  lineHeight: 1.55,
                }}
              />
            </div>
          ) : (
            <div>
              {allDotEnvRows.length > 0 && (
                <Flex align="center" gap={8} style={colHeaderStyle}>
                  <span style={{ flex: 0.9, minWidth: 0 }}>{t.configEditor.dotEnvColName}</span>
                  <span style={{ flex: 1.3, minWidth: 0 }}>{t.configEditor.dotEnvColVal}</span>
                  <span style={{ flex: 1, minWidth: 0 }}>{t.configEditor.dotEnvColDefault}</span>
                  <span style={{ width: 28, flexShrink: 0 }} />
                </Flex>
              )}
              <div style={{ padding: 10, maxHeight: 220, overflowY: 'auto' }}>
                <Flex vertical gap={8}>
                  {allDotEnvRows.length === 0 && (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      {t.configEditor.dotEnvEmptyHint}
                    </Typography.Text>
                  )}
                  {allDotEnvRows.map((row) => (
                    <Flex key={row.name} align="center" gap={8}>
                      <Typography.Text
                        ellipsis={{ tooltip: row.name }}
                        style={{
                          flex: 0.9,
                          minWidth: 0,
                          fontFamily: token.fontFamilyCode,
                          fontSize: 12.5,
                          fontWeight: row.required ? 600 : 500,
                        }}
                      >
                        {row.name}
                        {row.required && <span style={{ color: token.colorError }}> *</span>}
                      </Typography.Text>
                      <Flex gap={4} style={{ flex: 1.3, minWidth: 0 }}>
                        <Input
                          size="small"
                          status={row.required && !row.value.trim() ? 'error' : undefined}
                          value={row.value}
                          placeholder={row.requiredHint || row.defaultValue}
                          onChange={(e) => updateDotEnvVar(row.name, e.target.value)}
                          style={{
                            flex: 1,
                            minWidth: 0,
                            fontFamily: token.fontFamilyCode,
                            fontSize: 12.5,
                          }}
                        />
                        {row.sensitive && (
                          <Button
                            size="small"
                            icon={<KeyOutlined />}
                            onClick={() =>
                              updateDotEnvVar(row.name, generateRandomHexSecret(row.name))
                            }
                          >
                            {t.configEditor.reqVarGenRandomBtn}
                          </Button>
                        )}
                      </Flex>
                      <Typography.Text
                        type="secondary"
                        ellipsis={{ tooltip: row.requiredHint || row.defaultValue || '-' }}
                        style={{
                          flex: 1,
                          minWidth: 0,
                          fontSize: 12,
                          fontFamily: row.defaultValue ? token.fontFamilyCode : undefined,
                        }}
                      >
                        {row.requiredHint || row.defaultValue || '-'}
                      </Typography.Text>
                      {!row.fromTemplate ? (
                        renderTrashBtn(`dotenv-${row.name}`, () =>
                          onChangeEnvText?.(removeDotEnvKey(envText, row.name)),
                        )
                      ) : (
                        <span style={{ width: 28, flexShrink: 0 }} />
                      )}
                    </Flex>
                  ))}

                  <Flex align="center" gap={8} style={{ paddingTop: 4 }}>
                    <Input
                      size="small"
                      value={newDotEnvKey}
                      onChange={(e) => setNewDotEnvKey(e.target.value)}
                      placeholder="NEW_VAR_NAME"
                      style={{ flex: 0.9, fontFamily: token.fontFamilyCode, fontSize: 12 }}
                    />
                    <Input
                      size="small"
                      value={newDotEnvVal}
                      onChange={(e) => setNewDotEnvVal(e.target.value)}
                      onPressEnter={() => {
                        if (!newDotEnvKey.trim()) return
                        updateDotEnvVar(newDotEnvKey.trim(), newDotEnvVal)
                        setNewDotEnvKey('')
                        setNewDotEnvVal('')
                      }}
                      placeholder={t.configEditor.envValPh}
                      style={{ flex: 1.3, fontFamily: token.fontFamilyCode, fontSize: 12 }}
                    />
                    <div style={{ flex: 1 }}>
                      <Button
                        size="small"
                        icon={<PlusOutlined />}
                        disabled={!newDotEnvKey.trim()}
                        onClick={() => {
                          if (!newDotEnvKey.trim()) return
                          updateDotEnvVar(newDotEnvKey.trim(), newDotEnvVal)
                          setNewDotEnvKey('')
                          setNewDotEnvVal('')
                        }}
                      >
                        {t.configEditor.dotEnvAddVarBtn}
                      </Button>
                    </div>
                    <span style={{ width: 28, flexShrink: 0 }} />
                  </Flex>
                </Flex>
              </div>
            </div>
          )}
        </div>
      )}

      {/* 仅当 Compose 模板声明了 ${VAR:?提示} 必填变量时出现的紧凑必填项卡片（右上角直接显示具体 .env 存储路径与上传入口） */}
      {hasDotEnvSupport && requiredTemplateVars.length > 0 && (
        <div
          style={{
            borderRadius: token.borderRadiusLG,
            border: `1px solid ${
              missingRequiredVars.length > 0 ? token.colorErrorBorder : token.colorBorderSecondary
            }`,
            background:
              missingRequiredVars.length > 0 ? token.colorErrorBg : token.colorFillAlter,
            overflow: 'hidden',
          }}
        >
          <Flex
            wrap="wrap"
            align="center"
            justify="space-between"
            gap={8}
            style={{
              padding: '8px 12px',
              borderBottom: `1px solid ${
                missingRequiredVars.length > 0 ? token.colorErrorBorder : token.colorSplit
              }`,
            }}
          >
            <Tag
              color={missingRequiredVars.length > 0 ? 'error' : 'success'}
              variant="filled"
              style={{ margin: 0, fontWeight: 600 }}
            >
              {missingRequiredVars.length > 0
                ? t.configEditor.reqVarsCardTitle
                    .replace('{remain}', String(missingRequiredVars.length))
                    .replace('{total}', String(requiredTemplateVars.length))
                : t.configEditor.reqVarsAllFilledTitle.replaceAll(
                    '{total}',
                    String(requiredTemplateVars.length),
                  )}
            </Tag>

            <Flex align="center" gap={6} style={{ flex: '1 1 300px', maxWidth: 460 }}>
              <Typography.Text type="secondary" style={{ fontSize: 12, flexShrink: 0 }}>
                {t.configEditor.storagePathLabel}
              </Typography.Text>
              <Input
                size="small"
                value={envPath !== undefined ? envPath : effectiveEnvPath}
                placeholder={effectiveEnvPath}
                onChange={(e) => onChangeEnvPath?.(e.target.value)}
                style={{
                  flex: 1,
                  minWidth: 0,
                  fontFamily: token.fontFamilyCode,
                  fontSize: 12,
                }}
                suffix={
                  hostId ? (
                    <Tooltip title={t.configEditor.volPickFolderTip}>
                      <FolderOpenOutlined
                        onClick={() => setSpecialFolderPicker('dotenv')}
                        style={{ color: token.colorTextSecondary, cursor: 'pointer' }}
                      />
                    </Tooltip>
                  ) : null
                }
              />
              <Tooltip title={t.configEditor.uploadLocalEnvTip}>
                <Button
                  size="small"
                  icon={<UploadOutlined />}
                  loading={uploadingKey === 'dotenv'}
                  onClick={() => dotEnvUploadInputRef.current?.click()}
                >
                  {t.configEditor.uploadFileShortBtn}
                </Button>
              </Tooltip>
            </Flex>
          </Flex>

          <div style={{ padding: '10px 12px', display: 'flex', flexDirection: 'column', gap: 8 }}>
            {requiredTemplateVars.map((rv) => {
              const curVal = envMap[rv.name] ?? ''
              const isEmpty = !curVal.trim()
              return (
                <Flex key={rv.name} align="center" gap={8} wrap="wrap">
                  <Typography.Text
                    strong
                    style={{
                      width: 210,
                      maxWidth: '100%',
                      flexShrink: 0,
                      fontFamily: token.fontFamilyCode,
                      fontSize: 12.5,
                    }}
                  >
                    {rv.name} <span style={{ color: token.colorError }}>*</span>
                  </Typography.Text>
                  <Flex gap={6} style={{ flex: '1 1 260px', minWidth: 0 }}>
                    <Input
                      status={isEmpty ? 'error' : undefined}
                      value={curVal}
                      placeholder={rv.requiredHint || t.configEditor.reqVarDefaultHint}
                      onChange={(e) => updateDotEnvVar(rv.name, e.target.value)}
                      style={{
                        flex: 1,
                        minWidth: 0,
                        fontFamily: token.fontFamilyCode,
                        fontSize: 12.5,
                      }}
                    />
                    {rv.sensitive && (
                      <Button
                        icon={<KeyOutlined />}
                        onClick={() => updateDotEnvVar(rv.name, generateRandomHexSecret(rv.name))}
                      >
                        {t.configEditor.reqVarGenRandomBtn}
                      </Button>
                    )}
                  </Flex>
                </Flex>
              )
            })}
          </div>
        </div>
      )}

      {/* 多容器项目可视化切换器 */}
      {mode === 'yaml' && curConfigs.length > 1 && activeSvc && (
        <Flex align="center" gap={8} wrap="wrap" style={{ minHeight: 24 }}>
          <Typography.Text type="secondary" style={toolbarTitleStyle}>
            {t.configEditor.servicePickerLabel}
          </Typography.Text>
          <Segmented
            size="small"
            value={activeSvc.name}
            onChange={(val) => setSelectedSvcName(String(val))}
            options={curConfigs.map((s) => ({ label: s.name, value: s.name }))}
          />
        </Flex>
      )}

      {/* 下方可视化表单区：基于编辑器自身实际净宽 (@container cve) 多档自适应 */}
      {activeSvc && (
        <div className="dk-cve-root" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
          {/* 1. 运行参数区：左固定宽标签 + 右 32px 标准高度下拉框 */}
          <div
            style={{
              padding: '12px 14px',
              borderRadius: token.borderRadiusLG,
              border: `1px solid ${token.colorBorderSecondary}`,
              background: token.colorFillAlter,
            }}
          >
            {(svcDiff?.runtime.length ?? 0) > 0 && (
              <Flex justify="flex-end" style={{ marginBottom: 8 }}>
                <Typography.Link
                  onClick={() => handleSectionRestore('runtime')}
                  style={cardRestoreLinkStyle}
                >
                  <RollbackOutlined style={{ fontSize: 11, lineHeight: 1 }} />
                  <span>{t.configEditor.restoreRuntimeBtn}</span>
                </Typography.Link>
              </Flex>
            )}

            <div className="dk-cve-rt-grid">
              {/* 网络模式 */}
              <div>
                <div className="dk-cve-rt-row">
                  <span
                    className="dk-cve-rt-label"
                    style={{
                      fontSize: 12.5,
                      color: token.colorTextSecondary,
                      display: 'inline-flex',
                      alignItems: 'center',
                    }}
                  >
                    <span>{t.configEditor.networkLabel}</span>
                    {renderHelpIcon(
                      t.configEditor.helpNetworkTitle,
                      t.configEditor.helpNetworkItems,
                    )}
                  </span>
                  <Select
                    style={{ flex: 1, minWidth: 0 }}
                    value={curNet}
                    options={netSelectOptions}
                    onChange={(val) =>
                      updateActiveSvc((d) => {
                        d.networkMode = val
                        d.networkSource = undefined
                      })
                    }
                  />
                </div>
                {netChanged && (
                  <div className="dk-cve-rt-old-indent">
                    {renderOldHintBar(t.configEditor.oldNetworkLabel, origNet, () =>
                      updateActiveSvc((d) => {
                        d.networkMode = origActiveSvc!.networkMode
                        d.networkSource = origActiveSvc!.networkSource
                      }),
                    )}
                  </div>
                )}
              </div>

              {/* 重启策略 */}
              <div>
                <div className="dk-cve-rt-row">
                  <span
                    className="dk-cve-rt-label"
                    style={{
                      fontSize: 12.5,
                      color: token.colorTextSecondary,
                      display: 'inline-flex',
                      alignItems: 'center',
                    }}
                  >
                    <span>{t.configEditor.restartLabel}</span>
                    {renderHelpIcon(
                      t.configEditor.helpRestartTitle,
                      t.configEditor.helpRestartItems,
                    )}
                  </span>
                  <Select
                    style={{ flex: 1, minWidth: 0 }}
                    value={curRp}
                    options={[
                      { value: 'unless-stopped', label: t.configEditor.restartOptUnlessStopped },
                      { value: 'always', label: t.configEditor.restartOptAlways },
                      { value: 'on-failure', label: t.configEditor.restartOptOnFailure },
                      { value: 'no', label: t.configEditor.restartOptNo },
                    ]}
                    onChange={(val) =>
                      updateActiveSvc((d) => {
                        d.restartPolicy = val
                      })
                    }
                  />
                </div>
                {rpChanged && (
                  <div className="dk-cve-rt-old-indent">
                    {renderOldHintBar(t.configEditor.oldRestartLabel, origRp, () =>
                      updateActiveSvc((d) => {
                        d.restartPolicy = origActiveSvc!.restartPolicy
                      }),
                    )}
                  </div>
                )}
              </div>

              {/* 运行用户 */}
              <div>
                <div className="dk-cve-rt-row">
                  <span
                    className="dk-cve-rt-label"
                    style={{
                      fontSize: 12.5,
                      color: dsmUnsupportedState.userUnsupported
                        ? token.colorError
                        : token.colorTextSecondary,
                      display: 'inline-flex',
                      alignItems: 'center',
                    }}
                  >
                    <span>{t.configEditor.userLabel}</span>
                    {renderHelpIcon(t.configEditor.helpUserTitle, t.configEditor.helpUserItems)}
                    {dsmUnsupportedState.userUnsupported && (
                      <Tag
                        color="error"
                        variant="filled"
                        style={{ marginInlineStart: 4, marginInlineEnd: 0, fontSize: 11, lineHeight: '16px', paddingInline: 5 }}
                      >
                        {t.configEditor.dsmUnsupportedSingleBadge}
                      </Tag>
                    )}
                  </span>
                  <Flex gap={6} style={{ flex: 1, minWidth: 0 }}>
                    <Select
                      status={dsmUnsupportedState.userUnsupported ? 'error' : undefined}
                      style={{ flex: isCustomUserActive ? '0 0 156px' : 1, minWidth: 0 }}
                      value={userSelectValue}
                      options={[
                        { value: '', label: t.configEditor.userOptDefault },
                        ...hostUsers.map((u) => ({
                          value: u.uidGid,
                          label: t.configEditor.userOptHostFmt
                            .replace('{name}', u.name)
                            .replace('{uidGid}', u.uidGid),
                        })),
                        { value: '__custom__', label: t.configEditor.userOptCustom },
                      ]}
                      onChange={(val) => {
                        if (val === '__custom__') {
                          setCustomUserForceOpen((prev) => ({
                            ...prev,
                            [activeSvc.name]: true,
                          }))
                        } else {
                          setCustomUserForceOpen((prev) => ({
                            ...prev,
                            [activeSvc.name]: false,
                          }))
                          updateActiveSvc((d) => {
                            d.user = val
                          })
                        }
                      }}
                    />
                    {isCustomUserActive && (
                      <Input
                        status={dsmUnsupportedState.userUnsupported ? 'error' : undefined}
                        value={activeSvc.user}
                        placeholder={t.configEditor.userPlaceholder}
                        style={{
                          flex: 1,
                          minWidth: 96,
                          fontFamily: token.fontFamilyCode,
                          fontSize: 12.5,
                          ...(!dsmUnsupportedState.userUnsupported
                            ? modifiedInputStyle(userChanged)
                            : {}),
                        }}
                        onChange={(e) =>
                          updateActiveSvc((d) => {
                            d.user = e.target.value
                          })
                        }
                      />
                    )}
                  </Flex>
                </div>
                {dsmUnsupportedState.userUnsupported && (
                  <div
                    className="dk-cve-rt-old-indent"
                    style={{ marginTop: 4, fontSize: 12, color: token.colorError, lineHeight: 1.45 }}
                  >
                    {t.configEditor.dsmUnsupportedUserMsg}
                  </div>
                )}
                {userChanged && (
                  <div className="dk-cve-rt-old-indent">
                    {renderOldHintBar(
                      t.configEditor.oldUserLabel,
                      origUser || t.configEditor.diffUserDefault,
                      () => {
                        setCustomUserForceOpen((prev) => ({
                          ...prev,
                          [activeSvc.name]: Boolean(
                            origUser && !presetUserValues.has(origUser),
                          ),
                        }))
                        updateActiveSvc((d) => {
                          d.user = origActiveSvc!.user
                        })
                      },
                    )}
                  </div>
                )}
              </div>

              {/* 特权模式 */}
              <div>
                <div className="dk-cve-rt-row">
                  <span
                    className="dk-cve-rt-label"
                    style={{
                      fontSize: 12.5,
                      color: token.colorTextSecondary,
                      display: 'inline-flex',
                      alignItems: 'center',
                    }}
                  >
                    <span>{t.configEditor.privilegedLabel}</span>
                    {renderHelpIcon(
                      t.configEditor.helpPrivTitle,
                      t.configEditor.helpPrivItems,
                    )}
                  </span>
                  <Select
                    style={{ flex: 1, minWidth: 0 }}
                    value={curPriv ? 'true' : 'false'}
                    options={[
                      { value: 'false', label: t.configEditor.privOptOff },
                      { value: 'true', label: t.configEditor.privOptOn },
                    ]}
                    onChange={(val) =>
                      updateActiveSvc((d) => {
                        d.privileged = val === 'true'
                      })
                    }
                  />
                </div>
                {privChanged && (
                  <div className="dk-cve-rt-old-indent">
                    {renderOldHintBar(
                      t.configEditor.oldPrivLabel,
                      origPriv ? t.configEditor.diffPrivOn : t.configEditor.diffPrivOff,
                      () =>
                        updateActiveSvc((d) => {
                          d.privileged = origActiveSvc!.privileged
                        }),
                    )}
                  </div>
                )}
              </div>
            </div>
          </div>

          {/* 2. 四张映射参数卡片（宽屏 2x2 四宫格；中宽短卡片双列 + 长路径/变量通栏；窄屏单列双行流式） */}
          <div className="dk-cve-cards-grid">
            {/* 2.1 端口映射 (-p) */}
            <div className="dk-cve-card-ports" style={cardShellStyle}>
              <Flex justify="space-between" align="center" gap={8} style={cardHeaderStyle}>
                <Flex align="center" gap={6} style={{ minWidth: 0 }}>
                  <Typography.Text strong style={toolbarTitleStyle}>
                    {t.configEditor.portTitle}
                  </Typography.Text>
                  {renderHelpIcon(
                    t.configEditor.helpPortTitle,
                    undefined,
                    t.configEditor.helpPortDesc,
                  )}
                  {curNet !== 'host' && curNet !== 'none' && activeSvc.ports.length > 0 && (
                    <Tag
                      variant="filled"
                      color={activePortErrorsCount > 0 ? 'error' : 'success'}
                      style={{ margin: 0, fontSize: 11, lineHeight: '18px', paddingInline: 6 }}
                    >
                      {activePortErrorsCount > 0
                        ? t.configEditor.badgePortConflicts.replace(
                            '{n}',
                            String(activePortErrorsCount),
                          )
                        : t.configEditor.badgePortOk}
                    </Tag>
                  )}
                </Flex>
                <Space size={8} style={{ flexShrink: 0 }}>
                  {(svcDiff?.ports.changed.length ?? 0) > 0 && (
                    <Typography.Link
                      onClick={() => handleSectionRestore('ports')}
                      style={cardRestoreLinkStyle}
                    >
                      <RollbackOutlined style={{ fontSize: 11, lineHeight: 1 }} />
                      <span>{t.configEditor.restorePortBtn}</span>
                    </Typography.Link>
                  )}
                  <Button
                    size="small"
                    disabled={curNet === 'host' || curNet === 'none'}
                    icon={<PlusOutlined />}
                    onClick={() =>
                      updateActiveSvc((d) => {
                        d.ports.push({ hostPort: '', containerPort: '', protocol: 'tcp' })
                      })
                    }
                  >
                    {t.configEditor.addPortShort}
                  </Button>
                </Space>
              </Flex>

              {curNet === 'host' || curNet === 'none' ? (
                <div
                  style={{
                    padding: '12px 14px',
                    color: token.colorTextSecondary,
                    fontSize: 12.5,
                    lineHeight: 1.6,
                  }}
                >
                  {curNet === 'host'
                    ? t.configEditor.portHostModeHint
                    : t.configEditor.portNoneModeHint}
                </div>
              ) : (
                <>
                  {activeSvc.ports.length > 0 && (
                    <Flex align="center" gap={6} style={colHeaderStyle}>
                      <span style={{ flex: 1, minWidth: 0 }}>{t.configEditor.colPortHost}</span>
                      <span style={{ width: 10, textAlign: 'center', flexShrink: 0 }}>:</span>
                      <span style={{ flex: 1, minWidth: 0 }}>{t.configEditor.colPortCtr}</span>
                      <span style={{ width: 72, flexShrink: 0 }}>{t.configEditor.colPortProto}</span>
                      <span style={{ width: 28, flexShrink: 0 }} />
                    </Flex>
                  )}

                  <div style={{ padding: 12, maxHeight: 228, overflowY: 'auto' }}>
                    {activeSvc.ports.length === 0 && missingOldPorts.length === 0 ? (
                      <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                        {t.configEditor.portEmpty}
                      </Typography.Text>
                    ) : (
                      <Flex vertical gap={10}>
                        {activeSvc.ports.map((p, idx) => {
                          const rawHp = p.hostPort.trim()
                          const rawCp = p.containerPort.trim()
                          const boundPortVar = hasDotEnvSupport
                            ? extractSingleVarBinding(rawHp)
                            : null
                          const boundCpVar = hasDotEnvSupport
                            ? extractSingleVarBinding(rawCp)
                            : null
                          const portCheck = validatePortRow(p, {
                            mode,
                            envMap,
                            portFreq: validationState.portFreq,
                            portOccupiedMap,
                            selfRunningPorts: origRunningPortSet,
                          })
                          const resolvedHp = portCheck.resolvedHp
                          const hpDraftKey = `port-hp:${activeSvc.name}:${idx}`
                          const displayHp = boundPortVar
                            ? focusedBoundDraft?.fieldKey === hpDraftKey
                              ? focusedBoundDraft.value
                              : resolvedHp
                            : p.hostPort
                          const resolvedCp =
                            mode === 'yaml' ? portCheck.resolvedCp : p.containerPort
                          const cpDraftKey = `port-cp:${activeSvc.name}:${idx}`
                          const displayCp = boundCpVar
                            ? focusedBoundDraft?.fieldKey === cpDraftKey
                              ? focusedBoundDraft.value
                              : resolvedCp
                            : p.containerPort
                          const proto = (p.protocol || 'tcp').toLowerCase()
                          const pk = `${rawCp}/${proto}`
                          const isUnresolved = portCheck.isUnresolved
                          const isInvalidFormat = portCheck.isInvalidHostPort
                          const isDup = portCheck.isDup
                          const isOccupied = portCheck.isOccupied
                          const isCpInvalid = portCheck.isInvalidContainerPort
                          const hasHostPortError =
                            isUnresolved || isInvalidFormat || isDup || isOccupied
                          const hasPortError = portCheck.hasError
                          const rowKey = `${activeSvc.name}:${idx}`
                          const showRandomIcon =
                            hasHostPortError || resolvedHp === '' || Boolean(rolledPortRows[rowKey])

                          const origPort = origActiveSvc?.ports.find(
                            (x) =>
                              x.containerPort.trim() !== '' &&
                              `${x.containerPort.trim()}/${(x.protocol || 'tcp').toLowerCase()}` ===
                                pk,
                          )
                          const origResolvedHp = origPort
                            ? mode === 'yaml'
                              ? expandComposeValue(origPort.hostPort.trim(), origEnvMap).value.trim()
                              : origPort.hostPort.trim()
                            : ''
                          const origResolvedIp = origPort
                            ? mode === 'yaml' && origPort.hostIp
                              ? expandComposeValue(origPort.hostIp.trim(), origEnvMap).value.trim()
                              : (origPort.hostIp ?? '').trim()
                            : ''
                          const curResolvedIp =
                            mode === 'yaml' && p.hostIp
                              ? expandComposeValue(p.hostIp.trim(), envMap).value.trim()
                              : (p.hostIp ?? '').trim()
                          const origPortDisplay = origResolvedIp
                            ? `${origResolvedIp}:${origResolvedHp}`
                            : origResolvedHp
                          const isChanged = Boolean(
                            origPort &&
                              (origPort.hostPort.trim() !== rawHp ||
                                origResolvedHp !== resolvedHp ||
                                (origPort.hostIp ?? '').trim() !== (p.hostIp ?? '').trim() ||
                                origResolvedIp !== curResolvedIp),
                          )

                          return (
                            <div key={`port-${idx}`}>
                              <Flex align="center" gap={6}>
                                {p.hostIp !== undefined && (
                                  <>
                                    <Input
                                      value={p.hostIp}
                                      placeholder={t.configEditor.portIpPh}
                                      title={p.hostIp}
                                      style={{
                                        width: 102,
                                        flexShrink: 0,
                                        fontFamily: token.fontFamilyCode,
                                        fontSize: 12,
                                      }}
                                      onChange={(e) =>
                                        updateActiveSvc((d) => {
                                          d.ports[idx].hostIp = e.target.value
                                        })
                                      }
                                    />
                                    <Typography.Text
                                      type="secondary"
                                      style={{ width: 6, textAlign: 'center', flexShrink: 0 }}
                                    >
                                      :
                                    </Typography.Text>
                                  </>
                                )}
                                <Input
                                  status={hasHostPortError ? 'error' : undefined}
                                  value={displayHp}
                                  placeholder={
                                    boundPortVar ? `\${${boundPortVar.name}}` : t.configEditor.portHostPh
                                  }
                                  style={{
                                    flex: 1,
                                    minWidth: 0,
                                    fontFamily: token.fontFamilyCode,
                                    fontSize: 13,
                                    fontWeight: 500,
                                    ...(!hasHostPortError ? modifiedInputStyle(isChanged) : {}),
                                  }}
                                  suffix={
                                    <Space size={4}>
                                      {boundPortVar && (
                                        <Tooltip
                                          title={t.configEditor.varBoundTip.replace(
                                            '{name}',
                                            boundPortVar.name,
                                          )}
                                        >
                                          <span
                                            style={{
                                              fontSize: 10.5,
                                              fontFamily: token.fontFamilyCode,
                                              color: token.colorTextSecondary,
                                              background: token.colorFillSecondary,
                                              borderRadius: 4,
                                              padding: '0 4px',
                                              lineHeight: '16px',
                                              cursor: 'help',
                                            }}
                                          >
                                            $
                                          </span>
                                        </Tooltip>
                                      )}
                                      {showRandomIcon ? (
                                        <Tooltip title={t.configEditor.portRandomTip}>
                                          <span
                                            role="button"
                                            tabIndex={0}
                                            aria-label={t.configEditor.portRandomTip}
                                            onClick={(e) => {
                                              e.stopPropagation()
                                              rollRandomFreePort(idx, proto)
                                            }}
                                            onKeyDown={(e) => {
                                              if (e.key === 'Enter' || e.key === ' ') {
                                                e.preventDefault()
                                                rollRandomFreePort(idx, proto)
                                              }
                                            }}
                                            style={{
                                              display: 'inline-flex',
                                              alignItems: 'center',
                                              justifyContent: 'center',
                                              color: hasPortError
                                                ? token.colorError
                                                : token.colorPrimary,
                                              cursor: 'pointer',
                                              padding: 2,
                                            }}
                                          >
                                            <RandomPortSvgIcon />
                                          </span>
                                        </Tooltip>
                                      ) : null}
                                    </Space>
                                  }
                                  onBlur={() => {
                                    setFocusedBoundDraft((cur) =>
                                      cur?.fieldKey === hpDraftKey ? null : cur,
                                    )
                                  }}
                                  onChange={(e) => {
                                    const nextVal = e.target.value
                                    if (boundPortVar) {
                                      setFocusedBoundDraft({ fieldKey: hpDraftKey, value: nextVal })
                                      updateDotEnvVar(boundPortVar.name, nextVal)
                                      return
                                    }
                                    updateActiveSvc((d) => {
                                      d.ports[idx].hostPort = nextVal
                                    })
                                  }}
                                />
                                <Typography.Text
                                  type="secondary"
                                  style={{ width: 10, textAlign: 'center', flexShrink: 0 }}
                                >
                                  :
                                </Typography.Text>
                                <Input
                                  status={isCpInvalid ? 'error' : undefined}
                                  value={displayCp}
                                  placeholder={
                                    boundCpVar ? `\${${boundCpVar.name}}` : t.configEditor.portCtrPh
                                  }
                                  style={{
                                    flex: 1,
                                    minWidth: 0,
                                    fontFamily: token.fontFamilyCode,
                                    fontSize: 13,
                                  }}
                                  suffix={
                                    boundCpVar ? (
                                      <Tooltip
                                        title={t.configEditor.varBoundTip.replace(
                                          '{name}',
                                          boundCpVar.name,
                                        )}
                                      >
                                        <span
                                          style={{
                                            fontSize: 10.5,
                                            fontFamily: token.fontFamilyCode,
                                            color: token.colorTextSecondary,
                                            background: token.colorFillSecondary,
                                            borderRadius: 4,
                                            padding: '0 4px',
                                            lineHeight: '16px',
                                            cursor: 'help',
                                          }}
                                        >
                                          $
                                        </span>
                                      </Tooltip>
                                    ) : undefined
                                  }
                                  onBlur={() => {
                                    setFocusedBoundDraft((cur) =>
                                      cur?.fieldKey === cpDraftKey ? null : cur,
                                    )
                                  }}
                                  onChange={(e) => {
                                    const nextVal = e.target.value
                                    if (boundCpVar) {
                                      setFocusedBoundDraft({ fieldKey: cpDraftKey, value: nextVal })
                                      updateDotEnvVar(boundCpVar.name, nextVal)
                                      return
                                    }
                                    updateActiveSvc((d) => {
                                      d.ports[idx].containerPort = nextVal
                                    })
                                  }}
                                />
                                <Select
                                  value={proto}
                                  style={{ width: 72, flexShrink: 0 }}
                                  options={[
                                    { value: 'tcp', label: 'tcp' },
                                    { value: 'udp', label: 'udp' },
                                  ]}
                                  onChange={(val) =>
                                    updateActiveSvc((d) => {
                                      d.ports[idx].protocol = val
                                    })
                                  }
                                />
                                {renderTrashBtn(`port-${idx}`, () => {
                                  const svcPrefix = `${activeSvc.name}:`
                                  setRolledPortRows((prev) => {
                                    const next: Record<string, boolean> = {}
                                    for (const [k, val] of Object.entries(prev)) {
                                      if (!k.startsWith(svcPrefix)) {
                                        next[k] = val
                                        continue
                                      }
                                      const rowNum = Number(k.slice(svcPrefix.length))
                                      if (!Number.isInteger(rowNum) || rowNum === idx) {
                                        continue
                                      }
                                      next[`${svcPrefix}${rowNum > idx ? rowNum - 1 : rowNum}`] =
                                        val
                                    }
                                    return next
                                  })
                                  updateActiveSvc((d) => {
                                    d.ports.splice(idx, 1)
                                  })
                                })}
                              </Flex>

                              {boundPortVar && (
                                <div
                                  style={{
                                    marginTop: 3,
                                    fontSize: 11,
                                    fontFamily: token.fontFamilyCode,
                                    color: token.colorTextTertiary,
                                    lineHeight: 1.35,
                                  }}
                                >
                                  ${boundPortVar.name}
                                </div>
                              )}

                              {hasPortError && (
                                <div
                                  style={{
                                    marginTop: 4,
                                    fontSize: 12,
                                    color: token.colorError,
                                    lineHeight: 1.45,
                                  }}
                                >
                                  {isUnresolved
                                    ? t.configEditor.portUnresolvedMsg.replace('{expr}', rawHp || '?')
                                    : isInvalidFormat
                                      ? t.configEditor.portInvalidNumMsg.replace(
                                          '{port}',
                                          resolvedHp || rawHp || '?',
                                        )
                                      : isCpInvalid
                                        ? t.configEditor.portCtrInvalidNumMsg.replace(
                                            '{port}',
                                            resolvedCp || rawCp || '?',
                                          )
                                        : isDup
                                          ? t.configEditor.portDupInFormMsg.replace('{port}', resolvedHp)
                                          : t.configEditor.portOccupiedMsg.replace('{port}', resolvedHp)}
                                </div>
                              )}

                              {isChanged &&
                                origPort &&
                                renderOldHintBar(
                                  t.configEditor.oldPortLabel,
                                  origPortDisplay || origPort.hostPort.trim(),
                                  () => {
                                    const varsToRestore: string[] = []
                                    const hpBound =
                                      extractSingleVarBinding(origPort.hostPort) ??
                                      extractSingleVarBinding(p.hostPort)
                                    if (hpBound) varsToRestore.push(hpBound.name)
                                    const ipBound =
                                      extractSingleVarBinding(origPort.hostIp ?? '') ??
                                      extractSingleVarBinding(p.hostIp ?? '')
                                    if (ipBound) varsToRestore.push(ipBound.name)
                                    restoreDotEnvKeys(varsToRestore)
                                    updateActiveSvc((d) => {
                                      d.ports[idx].hostPort = origPort.hostPort
                                      if (origPort.hostIp && origPort.hostIp.trim() !== '') {
                                        d.ports[idx].hostIp = origPort.hostIp
                                      } else {
                                        delete d.ports[idx].hostIp
                                      }
                                    })
                                  },
                                )}
                            </div>
                          )
                        })}

                        {missingOldPorts.map((op, mIdx) => (
                          <div key={`mp-${mIdx}`}>
                            {renderMissingOldBar(
                              t.configEditor.missingOldPort,
                              `${op.hostPort}:${op.containerPort}/${(op.protocol || 'tcp').toLowerCase()}`,
                              () =>
                                updateActiveSvc((d) => {
                                  d.ports.push({ ...op })
                                }),
                            )}
                          </div>
                        ))}
                      </Flex>
                    )}
                  </div>
                </>
              )}
            </div>

            {/* 2.2 目录挂载 (-v)：大宽屏四宫格宽敞单行；中宽自动独占通栏；窄屏内部子容器自动双行 */}
            <div
              className="dk-cve-card-vols dk-vol-card-inner"
              style={{
                ...cardShellStyle,
                ...(dsmUnsupportedState.volRowReasons.size > 0
                  ? { borderColor: token.colorErrorBorder }
                  : {}),
              }}
            >
              <Flex justify="space-between" align="center" gap={8} style={cardHeaderStyle}>
                <Flex align="center" gap={6} style={{ minWidth: 0 }}>
                  <Typography.Text strong style={toolbarTitleStyle}>
                    {t.configEditor.volTitle}
                  </Typography.Text>
                  {renderHelpIcon(
                    t.configEditor.helpVolTitle,
                    t.configEditor.helpVolItems,
                  )}
                  {dsmUnsupportedState.volRowReasons.size > 0 ? (
                    <Tag
                      variant="filled"
                      color="error"
                      style={{ margin: 0, fontSize: 11, lineHeight: '18px', paddingInline: 6 }}
                    >
                      {t.configEditor.dsmUnsupportedBadgeFmt.replace(
                        '{n}',
                        String(dsmUnsupportedState.volRowReasons.size),
                      )}
                    </Tag>
                  ) : (
                    activeSvc.volumes.length > 0 && (
                      <Tag
                        variant="filled"
                        color={activeVolErrorsCount > 0 ? 'error' : 'success'}
                        style={{ margin: 0, fontSize: 11, lineHeight: '18px', paddingInline: 6 }}
                      >
                        {activeVolErrorsCount > 0
                          ? t.configEditor.badgeVolNotReady.replace(
                              '{n}',
                              String(activeVolErrorsCount),
                            )
                          : t.configEditor.badgeVolOk}
                      </Tag>
                    )
                  )}
                </Flex>
                <Space size={6} wrap style={{ flexShrink: 0 }}>
                  {activeMissingBindDirs.length > 1 && hostId && (
                    <Button
                      size="small"
                      loading={creatingDirKey === '__ALL__'}
                      onClick={() => {
                        void handleCreateAllActiveDirs()
                      }}
                    >
                      {t.configEditor.volCreateAllDirsBtn.replace(
                        '{n}',
                        String(activeMissingBindDirs.length),
                      )}
                    </Button>
                  )}
                  {(svcDiff?.volumes.changed.length ?? 0) > 0 && (
                    <Typography.Link
                      onClick={() => handleSectionRestore('volumes')}
                      style={cardRestoreLinkStyle}
                    >
                      <RollbackOutlined style={{ fontSize: 11, lineHeight: 1 }} />
                      <span>{t.configEditor.restoreVolBtn}</span>
                    </Typography.Link>
                  )}
                  <Button
                    size="small"
                    icon={<PlusOutlined />}
                    onClick={() =>
                      updateActiveSvc((d) => {
                        d.volumes.push({ hostPath: '', containerPath: '', mode: 'rw' })
                      })
                    }
                  >
                    {t.configEditor.addVolShort}
                  </Button>
                </Space>
              </Flex>

              {activeSvc.volumes.length > 0 && (
                <div className="dk-vol-col-hdr" style={{ ...colHeaderStyle, alignItems: 'center', gap: 6 }}>
                  <span style={{ width: 122, flexShrink: 0 }}>{t.configEditor.colVolType}</span>
                  <span style={{ flex: 1.25, minWidth: 0 }}>{t.configEditor.colVolHost}</span>
                  <span style={{ width: 10, textAlign: 'center', flexShrink: 0 }}>:</span>
                  <span style={{ flex: 1, minWidth: 0 }}>{t.configEditor.colVolCtr}</span>
                  <span style={{ width: 106, flexShrink: 0 }}>{t.configEditor.colVolPerm}</span>
                  <span style={{ width: 28, flexShrink: 0 }} />
                </div>
              )}

              <div style={{ padding: 12, maxHeight: 238, overflowY: 'auto' }}>
                {activeSvc.volumes.length === 0 && missingOldVols.length === 0 ? (
                  <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                    {t.configEditor.volEmpty}
                  </Typography.Text>
                ) : (
                  <Flex vertical gap={10}>
                    {activeSvc.volumes.map((v, idx) => {
                      const rowKey = `${activeSvc.name}:${idx}`
                      const hpTrim = v.hostPath.trim()
                      const volCheck = validateVolumeRow(v, {
                        mode,
                        envMap,
                        kindOverride: volKindOverrides[rowKey],
                        composeBaseDir,
                        hostId,
                        dirExistsMap,
                      })
                      const curKind = volCheck.kind
                      const resolvedBindPath = volCheck.resolvedBindPath
                      const dsmVolUnsupportedReason = dsmUnsupportedState.volRowReasons.get(idx)
                      const isMissingDir = !dsmVolUnsupportedReason && volCheck.isMissingDir
                      const isInvalidHostPath =
                        !dsmVolUnsupportedReason && volCheck.isInvalidHostPath
                      const isInvalidContainerPath = volCheck.isInvalidContainerPath

                      const origVol = origActiveSvc?.volumes.find(
                        (x) =>
                          v.containerPath.trim() !== '' &&
                          x.containerPath.trim() === v.containerPath.trim(),
                      )
                      const origModeSuffix = origVol ? formatVolumeModeSuffix(origVol.mode) : ''
                      const curModeSuffix = formatVolumeModeSuffix(v.mode)
                      const isModeChanged = Boolean(origVol && origModeSuffix !== curModeSuffix)
                      const origResolvedHp = origVol
                        ? mode === 'yaml'
                          ? expandComposeValue(origVol.hostPath.trim(), origEnvMap).value.trim()
                          : origVol.hostPath.trim()
                        : ''
                      const curResolvedHp =
                        mode === 'yaml'
                          ? expandComposeValue(hpTrim, envMap).value.trim()
                          : hpTrim
                      const isChanged = Boolean(
                        origVol &&
                          (origVol.hostPath.trim() !== hpTrim ||
                            origResolvedHp !== curResolvedHp ||
                            isModeChanged),
                      )
                      const origIsBind = origVol ? isBindMountPath(origVol.hostPath) : true

                      return (
                        <div key={`vol-${idx}`}>
                          <div className="dk-vol-row-line">
                            <Select
                              className="dk-vol-cell-kind"
                              status={
                                dsmVolUnsupportedReason === 'named_volume' ? 'error' : undefined
                              }
                              value={curKind}
                              options={[
                                { value: 'bind', label: t.configEditor.volTypeBind },
                                { value: 'volume', label: t.configEditor.volTypeVolume },
                              ]}
                              onChange={(nextKind: 'bind' | 'volume') => {
                                setVolKindOverrides((prev) => ({ ...prev, [rowKey]: nextKind }))
                                if (nextKind === 'volume' && isBindMountPath(v.hostPath)) {
                                  const cleanSeg = v.containerPath
                                    .trim()
                                    .replace(/^\/+|\/+$/g, '')
                                    .replace(/[^a-zA-Z0-9._-]/g, '_')
                                  const suggestedVol = cleanSeg
                                    ? `${activeSvc.name}_${cleanSeg}`
                                    : `${activeSvc.name}_data`
                                  updateActiveSvc((d) => {
                                    d.volumes[idx].hostPath = suggestedVol
                                  })
                                } else if (nextKind === 'bind' && !isBindMountPath(v.hostPath)) {
                                  updateActiveSvc((d) => {
                                    d.volumes[idx].hostPath = ''
                                  })
                                }
                              }}
                            />

                            {curKind === 'bind' ? (
                              <Input
                                className="dk-vol-cell-host"
                                status={
                                  dsmVolUnsupportedReason || isMissingDir || isInvalidHostPath
                                    ? 'error'
                                    : undefined
                                }
                                value={v.hostPath}
                                title={v.hostPath || undefined}
                                placeholder={t.configEditor.volHostPh}
                                style={{
                                  fontFamily: token.fontFamilyCode,
                                  fontSize: 12.5,
                                  ...(!dsmVolUnsupportedReason && !isMissingDir && !isInvalidHostPath
                                    ? modifiedInputStyle(isChanged)
                                    : {}),
                                }}
                                suffix={
                                  hostId ? (
                                    <Space size={6}>
                                      <Tooltip title={t.configEditor.uploadLocalMountTip}>
                                        <UploadOutlined
                                          onClick={() => {
                                            pendingVolUploadIdxRef.current = idx
                                            volFileUploadInputRef.current?.click()
                                          }}
                                          style={{
                                            color:
                                              uploadingKey === `vol:${rowKey}`
                                                ? token.colorPrimary
                                                : token.colorTextSecondary,
                                            cursor: 'pointer',
                                          }}
                                        />
                                      </Tooltip>
                                      <Tooltip title={t.configEditor.volPickFolderTip}>
                                        <FolderOpenOutlined
                                          onClick={() => setFolderPickerRowIdx(idx)}
                                          style={{
                                            color: token.colorTextSecondary,
                                            cursor: 'pointer',
                                          }}
                                        />
                                      </Tooltip>
                                    </Space>
                                  ) : null
                                }
                                onChange={(e) => {
                                  const val = e.target.value
                                  updateActiveSvc((d) => {
                                    d.volumes[idx].hostPath = val
                                  })
                                }}
                              />
                            ) : (
                              <AutoComplete
                                className="dk-vol-cell-host"
                                status={
                                  dsmVolUnsupportedReason || isInvalidHostPath ? 'error' : undefined
                                }
                                value={v.hostPath}
                                placeholder={t.configEditor.volNamePh}
                                options={hostVolumes.map((vn) => ({ value: vn, label: vn }))}
                                filterOption={(inputVal, opt) =>
                                  String(opt?.value ?? '')
                                    .toLowerCase()
                                    .includes(inputVal.toLowerCase())
                                }
                                style={{
                                  fontFamily: token.fontFamilyCode,
                                  fontSize: 12.5,
                                }}
                                onChange={(val) => {
                                  updateActiveSvc((d) => {
                                    d.volumes[idx].hostPath = val
                                  })
                                }}
                              />
                            )}

                            <Typography.Text
                              type="secondary"
                              className="dk-vol-cell-sep"
                            >
                              :
                            </Typography.Text>

                            <Input
                              className="dk-vol-cell-ctr"
                              status={isInvalidContainerPath ? 'error' : undefined}
                              value={v.containerPath}
                              title={v.containerPath || undefined}
                              placeholder={t.configEditor.volCtrPh}
                              style={{
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                              }}
                              onChange={(e) =>
                                updateActiveSvc((d) => {
                                  d.volumes[idx].containerPath = e.target.value
                                })
                              }
                            />

                            <Select
                              className="dk-vol-cell-mode"
                              value={getVolumeAccessMode(v.mode)}
                              options={[
                                { value: 'rw', label: t.configEditor.volPermRw },
                                { value: 'ro', label: t.configEditor.volPermRo },
                              ]}
                              onChange={(val: 'rw' | 'ro') =>
                                updateActiveSvc((d) => {
                                  d.volumes[idx].mode = setVolumeAccessModePreservingFlags(
                                    d.volumes[idx].mode,
                                    val,
                                  )
                                })
                              }
                            />

                            {renderTrashBtn(
                              `vol-${idx}`,
                              () => {
                                const svcPrefix = `${activeSvc.name}:`
                                setVolKindOverrides((prev) => {
                                  const next: Record<string, 'bind' | 'volume'> = {}
                                  for (const [k, val] of Object.entries(prev)) {
                                    if (!k.startsWith(svcPrefix)) {
                                      next[k] = val
                                      continue
                                    }
                                    const rowNum = Number(k.slice(svcPrefix.length))
                                    if (!Number.isInteger(rowNum) || rowNum === idx) {
                                      continue
                                    }
                                    next[`${svcPrefix}${rowNum > idx ? rowNum - 1 : rowNum}`] = val
                                  }
                                  return next
                                })
                                updateActiveSvc((d) => {
                                  d.volumes.splice(idx, 1)
                                })
                              },
                              'dk-vol-cell-del',
                            )}
                          </div>

                          {dsmVolUnsupportedReason && (
                            <div
                              style={{
                                marginTop: 4,
                                fontSize: 12,
                                color: token.colorError,
                                lineHeight: 1.45,
                              }}
                            >
                              {dsmVolUnsupportedReason === 'named_volume'
                                ? t.configEditor.dsmUnsupportedNamedVolMsg
                                : dsmVolUnsupportedReason === 'anon_volume'
                                  ? t.configEditor.dsmUnsupportedAnonVolMsg
                                  : t.configEditor.dsmUnsupportedSystemBindMsg}
                            </div>
                          )}

                          {!dsmVolUnsupportedReason && (isInvalidContainerPath || isInvalidHostPath) && (
                            <div
                              style={{
                                marginTop: 4,
                                fontSize: 12,
                                color: token.colorError,
                                lineHeight: 1.45,
                              }}
                            >
                              {isInvalidContainerPath
                                ? t.configEditor.volInvalidMsg
                                : curKind === 'volume'
                                  ? t.configEditor.volInvalidVolumeNameMsg
                                  : t.configEditor.volInvalidBindHostMsg}
                            </div>
                          )}

                          {isMissingDir && !isInvalidContainerPath && !isInvalidHostPath && (
                            <Flex
                              align="center"
                              justify="space-between"
                              wrap="wrap"
                              gap={8}
                              style={{ marginTop: 6, paddingInline: 2 }}
                            >
                              <span style={{ fontSize: 12, color: token.colorError }}>
                                {t.configEditor.volDirMissingMsg}
                              </span>
                              <Button
                                size="small"
                                loading={creatingDirKey === resolvedBindPath}
                                onClick={() => {
                                  void handleCreateSingleDir(resolvedBindPath)
                                }}
                              >
                                {t.configEditor.volCreateDirBtn}
                              </Button>
                            </Flex>
                          )}

                          {isChanged &&
                            origVol &&
                            renderOldHintBar(
                              origIsBind
                                ? t.configEditor.oldPathLabel
                                : t.configEditor.oldVolumeLabel,
                              isModeChanged
                                ? `${origResolvedHp || origVol.hostPath.trim()}${origModeSuffix || ':rw'}`
                                : origResolvedHp || origVol.hostPath.trim(),
                              () => {
                                const bound =
                                  extractSingleVarBinding(origVol.hostPath) ??
                                  extractSingleVarBinding(v.hostPath)
                                if (bound) restoreDotEnvKeys([bound.name])
                                setVolKindOverrides((prev) => {
                                  const copy = { ...prev }
                                  delete copy[rowKey]
                                  return copy
                                })
                                updateActiveSvc((d) => {
                                  d.volumes[idx].hostPath = origVol.hostPath
                                  d.volumes[idx].mode = origVol.mode || 'rw'
                                })
                              },
                            )}
                        </div>
                      )
                    })}

                    {missingOldVols.map((ov, mIdx) => {
                      const wasBind = isBindMountPath(ov.hostPath)
                      return (
                        <div key={`mv-${mIdx}`}>
                          {renderMissingOldBar(
                            wasBind
                              ? t.configEditor.missingOldPath
                              : t.configEditor.missingOldVolume,
                            `${ov.hostPath}:${ov.containerPath}`,
                            () => {
                              const nextIdx = activeSvc.volumes.length
                              setVolKindOverrides((prev) => {
                                const copy = { ...prev }
                                delete copy[`${activeSvc.name}:${nextIdx}`]
                                return copy
                              })
                              updateActiveSvc((d) => {
                                d.volumes.push({ ...ov })
                              })
                            },
                          )}
                        </div>
                      )
                    })}
                  </Flex>
                )}
              </div>
            </div>

            {/* 2.3 环境变量 (-e) */}
            <div className="dk-cve-card-envs" style={cardShellStyle}>
              <Flex justify="space-between" align="center" gap={8} style={cardHeaderStyle}>
                <Flex align="center" gap={6}>
                  <Typography.Text strong style={toolbarTitleStyle}>
                    {t.configEditor.envTitle}
                  </Typography.Text>
                  {renderHelpIcon(
                    t.configEditor.helpEnvTitle,
                    undefined,
                    t.configEditor.helpEnvDesc,
                  )}
                </Flex>
                <Space size={8}>
                  {(svcDiff?.envs.changed.length ?? 0) > 0 && (
                    <Typography.Link
                      onClick={() => handleSectionRestore('envs')}
                      style={cardRestoreLinkStyle}
                    >
                      <RollbackOutlined style={{ fontSize: 11, lineHeight: 1 }} />
                      <span>{t.configEditor.restoreEnvBtn}</span>
                    </Typography.Link>
                  )}
                  <Button
                    size="small"
                    icon={<PlusOutlined />}
                    onClick={() =>
                      updateActiveSvc((d) => {
                        d.envs.push({ key: '', value: '' })
                      })
                    }
                  >
                    {t.configEditor.addEnvShort}
                  </Button>
                </Space>
              </Flex>

              {/* 可选引入环境文件 (env_file)：仅 YAML/Compose 模式展示（独立单容器 Engine API 不解析宿主机 env_file） */}
              {mode === 'yaml' && (
              <div
                style={{
                  padding: '7px 12px',
                  borderBottom: `1px solid ${token.colorSplit}`,
                  background: token.colorFillQuaternary,
                }}
              >
                <Flex align="center" gap={8} wrap="wrap">
                  <Checkbox
                    checked={(activeSvc.envFiles?.length ?? 0) > 0}
                    onChange={(e) => {
                      const checked = e.target.checked
                      updateActiveSvc((d) => {
                        d.envFiles = checked
                          ? [
                              effectiveEnvPath ||
                                (composeBaseDir ? `${composeBaseDir}/.env` : '.env'),
                            ]
                          : []
                      })
                    }}
                    style={{ height: 24, fontSize: 12, lineHeight: '24px', alignItems: 'center' }}
                  >
                    {t.configEditor.envFileCheckboxLabel}
                  </Checkbox>

                  {(activeSvc.envFiles?.length ?? 0) > 0 && (
                    <Flex align="center" gap={6} style={{ flex: '1 1 220px', minWidth: 0 }}>
                      <Input
                        size="small"
                        value={activeSvc.envFiles?.[0] ?? ''}
                        placeholder={t.configEditor.envFilePathPh}
                        onChange={(e) => {
                          const val = e.target.value
                          updateActiveSvc((d) => {
                            const rest = (d.envFiles ?? []).slice(1)
                            d.envFiles = [val, ...rest]
                          })
                        }}
                        style={{
                          flex: 1,
                          minWidth: 0,
                          fontFamily: token.fontFamilyCode,
                          fontSize: 12,
                        }}
                        suffix={
                          hostId ? (
                            <Tooltip title={t.configEditor.volPickFolderTip}>
                              <FolderOpenOutlined
                                onClick={() => setSpecialFolderPicker('envfile')}
                                style={{ color: token.colorTextSecondary, cursor: 'pointer' }}
                              />
                            </Tooltip>
                          ) : null
                        }
                      />
                      {hostId && (
                        <Tooltip title={t.configEditor.uploadLocalEnvTip}>
                          <Button
                            size="small"
                            icon={<UploadOutlined />}
                            loading={uploadingKey === 'envfile'}
                            onClick={() => envFileUploadInputRef.current?.click()}
                          >
                            {t.configEditor.uploadFileShortBtn}
                          </Button>
                        </Tooltip>
                      )}
                    </Flex>
                  )}
                </Flex>
              </div>
              )}

              {activeSvc.envs.length > 0 && (
                <Flex align="center" gap={6} style={colHeaderStyle}>
                  <span style={{ flex: 0.9, minWidth: 0 }}>{t.configEditor.colEnvKey}</span>
                  <span style={{ width: 10, textAlign: 'center', flexShrink: 0 }}>=</span>
                  <span style={{ flex: 1.2, minWidth: 0 }}>{t.configEditor.colEnvVal}</span>
                  <span style={{ width: 28, flexShrink: 0 }} />
                </Flex>
              )}

              <div style={{ padding: 12, maxHeight: 228, overflowY: 'auto' }}>
                {activeSvc.envs.length === 0 && missingOldEnvs.length === 0 ? (
                  <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                    {t.configEditor.envEmpty}
                  </Typography.Text>
                ) : (
                  <Flex vertical gap={10}>
                    {activeSvc.envs.map((env, idx) => {
                      const boundEnvVar = hasDotEnvSupport
                        ? extractSingleVarBinding(env.value)
                        : null
                      const expandedEnv =
                        mode === 'yaml' && env.value.includes('$')
                          ? expandComposeValue(env.value, envMap).value
                          : env.value
                      const envDraftKey = `env:${activeSvc.name}:${idx}`
                      const displayEnvVal = boundEnvVar
                        ? focusedBoundDraft?.fieldKey === envDraftKey
                          ? focusedBoundDraft.value
                          : expandedEnv
                        : env.value
                      const isBoundMissingReq = Boolean(
                        boundEnvVar &&
                          (boundEnvVar.op === ':?' || boundEnvVar.op === '?') &&
                          !displayEnvVal.trim(),
                      )
                      const showCompositePreview =
                        mode === 'yaml' &&
                        !boundEnvVar &&
                        env.value.includes('${') &&
                        expandedEnv !== env.value

                      const origEnv = origActiveSvc?.envs.find(
                        (x) => env.key.trim() !== '' && x.key.trim() === env.key.trim(),
                      )
                      const origExpandedEnv = origEnv
                        ? mode === 'yaml' && origEnv.value.includes('$')
                          ? expandComposeValue(origEnv.value, origEnvMap).value
                          : origEnv.value
                        : ''
                      const isChanged = Boolean(
                        origEnv &&
                          (origEnv.value !== env.value ||
                            origExpandedEnv !== expandedEnv ||
                            Boolean(origEnv.passthrough) !== Boolean(env.passthrough)),
                      )

                      return (
                        <div key={`env-${idx}`}>
                          <Flex align="center" gap={6}>
                            <Input
                              value={env.key}
                              title={env.key || undefined}
                              placeholder={t.configEditor.envKeyPh}
                              style={{
                                flex: 0.9,
                                minWidth: 0,
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                              }}
                              onChange={(e) =>
                                updateActiveSvc((d) => {
                                  d.envs[idx].key = e.target.value
                                })
                              }
                            />
                            <Typography.Text
                              type="secondary"
                              style={{ width: 10, textAlign: 'center', flexShrink: 0 }}
                            >
                              =
                            </Typography.Text>
                            <Input
                              status={isBoundMissingReq ? 'error' : undefined}
                              value={displayEnvVal}
                              title={displayEnvVal || undefined}
                              placeholder={
                                boundEnvVar &&
                                (boundEnvVar.op === ':?' || boundEnvVar.op === '?') &&
                                boundEnvVar.arg
                                  ? boundEnvVar.arg
                                  : t.configEditor.envValPh
                              }
                              suffix={
                                boundEnvVar ? (
                                  <Tooltip
                                    title={t.configEditor.varBoundTip.replace(
                                      '{name}',
                                      boundEnvVar.name,
                                    )}
                                  >
                                    <Typography.Text
                                      type="secondary"
                                      style={{
                                        fontSize: 10.5,
                                        fontFamily: token.fontFamilyCode,
                                        cursor: 'help',
                                      }}
                                    >
                                      ${boundEnvVar.name}
                                    </Typography.Text>
                                  </Tooltip>
                                ) : undefined
                              }
                              style={{
                                flex: 1.2,
                                minWidth: 0,
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                                ...(!isBoundMissingReq ? modifiedInputStyle(isChanged) : {}),
                              }}
                              onBlur={() => {
                                setFocusedBoundDraft((cur) =>
                                  cur?.fieldKey === envDraftKey ? null : cur,
                                )
                              }}
                              onChange={(e) => {
                                const nextVal = e.target.value
                                if (boundEnvVar) {
                                  setFocusedBoundDraft({ fieldKey: envDraftKey, value: nextVal })
                                  updateDotEnvVar(boundEnvVar.name, nextVal)
                                  return
                                }
                                updateActiveSvc((d) => {
                                  d.envs[idx].value = nextVal
                                  d.envs[idx].passthrough = undefined
                                })
                              }}
                            />
                            {renderTrashBtn(`env-${idx}`, () =>
                              updateActiveSvc((d) => {
                                d.envs.splice(idx, 1)
                              }),
                            )}
                          </Flex>

                          {showCompositePreview && (
                            <Typography.Text
                              type="secondary"
                              ellipsis={{ tooltip: expandedEnv }}
                              style={{
                                display: 'block',
                                marginTop: 3,
                                fontSize: 11,
                                fontFamily: token.fontFamilyCode,
                              }}
                            >
                              → {expandedEnv}
                            </Typography.Text>
                          )}

                          {isChanged &&
                            origEnv &&
                            renderOldHintBar(
                              t.configEditor.oldValueLabel,
                              origExpandedEnv || origEnv.value || t.configEditor.emptyVal,
                              () => {
                                const bound =
                                  extractSingleVarBinding(origEnv.value) ??
                                  extractSingleVarBinding(env.value)
                                if (bound) restoreDotEnvKeys([bound.name])
                                updateActiveSvc((d) => {
                                  d.envs[idx].value = origEnv.value
                                  d.envs[idx].passthrough = origEnv.passthrough
                                })
                              },
                            )}
                        </div>
                      )
                    })}

                    {missingOldEnvs.map((oe, mIdx) => (
                      <div key={`me-${mIdx}`}>
                        {renderMissingOldBar(
                          t.configEditor.missingOldEnv,
                          `${oe.key}=${oe.value}`,
                          () =>
                            updateActiveSvc((d) => {
                              d.envs.push({ ...oe })
                            }),
                        )}
                      </div>
                    ))}
                  </Flex>
                )}
              </div>
            </div>

            {/* 2.4 硬件直通 (--device) */}
            <div
              className="dk-cve-card-devs"
              style={{
                ...cardShellStyle,
                ...(dsmUnsupportedState.devCount > 0
                  ? { borderColor: token.colorErrorBorder }
                  : {}),
              }}
            >
              <Flex justify="space-between" align="center" gap={8} style={cardHeaderStyle}>
                <Flex align="center" gap={6}>
                  <Typography.Text strong style={toolbarTitleStyle}>
                    {t.configEditor.devTitle}
                  </Typography.Text>
                  {renderHelpIcon(
                    t.configEditor.helpDevTitle,
                    undefined,
                    t.configEditor.helpDevDesc,
                  )}
                  {dsmUnsupportedState.devCount > 0 && (
                    <Tag
                      variant="filled"
                      color="error"
                      style={{ margin: 0, fontSize: 11, lineHeight: '18px', paddingInline: 6 }}
                    >
                      {t.configEditor.dsmUnsupportedBadgeFmt.replace(
                        '{n}',
                        String(dsmUnsupportedState.devCount),
                      )}
                    </Tag>
                  )}
                </Flex>
                <Space size={8}>
                  {(svcDiff?.devices.changed.length ?? 0) > 0 && (
                    <Typography.Link
                      onClick={() => handleSectionRestore('devices')}
                      style={cardRestoreLinkStyle}
                    >
                      <RollbackOutlined style={{ fontSize: 11, lineHeight: 1 }} />
                      <span>{t.configEditor.restoreDevBtn}</span>
                    </Typography.Link>
                  )}
                  <Button
                    size="small"
                    icon={<PlusOutlined />}
                    onClick={() =>
                      updateActiveSvc((d) => {
                        d.devices.push({ hostPath: '', containerPath: '' })
                      })
                    }
                  >
                    {t.configEditor.addDevShort}
                  </Button>
                </Space>
              </Flex>

              {activeSvc.devices.length > 0 && (
                <Flex align="center" gap={6} style={colHeaderStyle}>
                  <span style={{ flex: 1, minWidth: 0 }}>{t.configEditor.colDevHost}</span>
                  <span style={{ width: 10, textAlign: 'center', flexShrink: 0 }}>:</span>
                  <span style={{ flex: 1, minWidth: 0 }}>{t.configEditor.colDevCtr}</span>
                  <span style={{ width: 28, flexShrink: 0 }} />
                </Flex>
              )}

              <div style={{ padding: 12, maxHeight: 228, overflowY: 'auto' }}>
                {activeSvc.devices.length === 0 && missingOldDevs.length === 0 ? (
                  <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
                    {t.configEditor.devEmpty}
                  </Typography.Text>
                ) : (
                  <Flex vertical gap={10}>
                    {activeSvc.devices.map((dev, idx) => {
                      const target = (dev.containerPath || dev.hostPath).trim()
                      const origDev = origActiveSvc?.devices.find(
                        (x) => target !== '' && (x.containerPath || x.hostPath).trim() === target,
                      )
                      const origDevPerm = origDev?.permissions?.trim() || 'rwm'
                      const curDevPerm = dev.permissions?.trim() || 'rwm'
                      const devPermChanged = Boolean(origDev && origDevPerm !== curDevPerm)
                      const isChanged = Boolean(
                        origDev &&
                          (origDev.hostPath.trim() !== dev.hostPath.trim() || devPermChanged),
                      )
                      const devCheck = !isDsmRestrictedCmd
                        ? validateDeviceRow(dev, { mode, envMap })
                        : { isEmpty: true, hasError: false, isInvalidHostPath: false, isInvalidContainerPath: false }

                      return (
                        <div key={`dev-${idx}`}>
                          <Flex align="center" gap={6}>
                            <Input
                              status={
                                dsmUnsupportedState.devCount > 0 || devCheck.isInvalidHostPath
                                  ? 'error'
                                  : undefined
                              }
                              value={dev.hostPath}
                              placeholder={t.configEditor.devHostPh}
                              style={{
                                flex: 1,
                                minWidth: 0,
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                                ...(dsmUnsupportedState.devCount === 0 && !devCheck.isInvalidHostPath
                                  ? modifiedInputStyle(isChanged)
                                  : {}),
                              }}
                              onChange={(e) =>
                                updateActiveSvc((d) => {
                                  const nextHost = e.target.value
                                  const prevHost = d.devices[idx].hostPath
                                  if (
                                    !isUpdateScene &&
                                    !isCdiDeviceSpec(nextHost) &&
                                    (!d.devices[idx].containerPath ||
                                      d.devices[idx].containerPath === prevHost)
                                  ) {
                                    d.devices[idx].containerPath = nextHost
                                  } else if (
                                    !isUpdateScene &&
                                    isCdiDeviceSpec(nextHost) &&
                                    d.devices[idx].containerPath === prevHost
                                  ) {
                                    d.devices[idx].containerPath = ''
                                  }
                                  d.devices[idx].hostPath = nextHost
                                })
                              }
                            />
                            <Typography.Text
                              type="secondary"
                              style={{ width: 10, textAlign: 'center', flexShrink: 0 }}
                            >
                              :
                            </Typography.Text>
                            <Input
                              status={
                                dsmUnsupportedState.devCount > 0 || devCheck.isInvalidContainerPath
                                  ? 'error'
                                  : undefined
                              }
                              value={dev.containerPath}
                              placeholder={t.configEditor.devCtrPh}
                              style={{
                                flex: 1,
                                minWidth: 0,
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                              }}
                              onChange={(e) =>
                                updateActiveSvc((d) => {
                                  d.devices[idx].containerPath = e.target.value
                                })
                              }
                            />
                            {renderTrashBtn(`dev-${idx}`, () =>
                              updateActiveSvc((d) => {
                                d.devices.splice(idx, 1)
                              }),
                            )}
                          </Flex>

                          {dsmUnsupportedState.devCount > 0 && (
                            <div
                              style={{
                                marginTop: 4,
                                fontSize: 12,
                                color: token.colorError,
                                lineHeight: 1.45,
                              }}
                            >
                              {t.configEditor.dsmUnsupportedDeviceMsg}
                            </div>
                          )}

                          {!isDsmRestrictedCmd && devCheck.hasError && (
                            <div
                              style={{
                                marginTop: 4,
                                fontSize: 12,
                                color: token.colorError,
                                lineHeight: 1.45,
                              }}
                            >
                              {t.configEditor.devInvalidMsg}
                            </div>
                          )}

                          {isChanged &&
                            origDev &&
                            renderOldHintBar(
                              t.configEditor.oldDeviceLabel,
                              devPermChanged
                                ? `${origDev.hostPath.trim()}:${origDevPerm}`
                                : origDev.hostPath.trim(),
                              () =>
                                updateActiveSvc((d) => {
                                  d.devices[idx].hostPath = origDev.hostPath
                                  if (origDev.permissions && origDev.permissions.trim() !== '') {
                                    d.devices[idx].permissions = origDev.permissions
                                  } else {
                                    delete d.devices[idx].permissions
                                  }
                                }),
                            )}
                        </div>
                      )
                    })}

                    {missingOldDevs.map((od, mIdx) => (
                      <div key={`md-${mIdx}`}>
                        {renderMissingOldBar(
                          t.configEditor.missingOldDevice,
                          `${od.hostPath}:${od.containerPath || od.hostPath}`,
                          () =>
                            updateActiveSvc((d) => {
                              d.devices.push({ ...od })
                            }),
                        )}
                      </div>
                    ))}
                  </Flex>
                )}
              </div>
            </div>
          </div>
        </div>
      )}

      {hostId && folderPickerRowIdx !== null && activeSvc && (
        <HostFolderPickerModal
          open={folderPickerRowIdx !== null}
          hostId={hostId}
          pickMode="directory"
          hostName={hostName}
          suggestedDirs={suggestedDirs}
          initialFile={(() => {
            const rawHp = activeSvc.volumes[folderPickerRowIdx]?.hostPath || ''
            const expanded =
              mode === 'yaml' && rawHp.includes('$')
                ? expandComposeValue(rawHp, envMap).value.trim()
                : rawHp.trim()
            return (
              resolveCheckBindPath(expanded, composeBaseDir || defaultUploadDir) ||
              composeBaseDir ||
              defaultUploadDir ||
              ''
            )
          })()}
          onClose={() => setFolderPickerRowIdx(null)}
          onConfirmFile={(dirPath) => {
            const targetIdx = folderPickerRowIdx
            setFolderPickerRowIdx(null)
            if (targetIdx === null) return
            setDirExistsMap((prev) => ({ ...prev, [dirPath]: true }))
            updateActiveSvc((d) => {
              if (d.volumes[targetIdx]) {
                d.volumes[targetIdx].hostPath = dirPath
              }
            })
          }}
        />
      )}
      {hostId && specialFolderPicker !== null && (
        <HostFolderPickerModal
          open={specialFolderPicker !== null}
          hostId={hostId}
          pickMode="directory"
          hostName={hostName}
          suggestedDirs={suggestedDirs}
          initialFile={(() => {
            const rawTarget = (
              specialFolderPicker === 'dotenv'
                ? effectiveEnvPath
                : activeSvc?.envFiles?.[0] || effectiveEnvPath
            ).trim()
            const relNormalized =
              rawTarget &&
              !rawTarget.startsWith('/') &&
              !rawTarget.startsWith('./') &&
              !rawTarget.startsWith('../') &&
              rawTarget !== '.'
                ? `./${rawTarget}`
                : rawTarget
            const resolved =
              resolveCheckBindPath(relNormalized, composeBaseDir || defaultUploadDir) ||
              (rawTarget.startsWith('/') ? rawTarget : '')
            return (
              (resolved.startsWith('/') ? resolved.replace(/\/[^/]+$/, '') : '') ||
              composeBaseDir ||
              defaultUploadDir ||
              '/'
            )
          })()}
          onClose={() => setSpecialFolderPicker(null)}
          onConfirmFile={(dirPath) => {
            const target = specialFolderPicker
            setSpecialFolderPicker(null)
            const cleanDir = dirPath.replace(/\/+$/, '') || ''
            if (target === 'dotenv') {
              const curLeaf = effectiveEnvPath.split('/').pop() || '.env'
              onChangeEnvPath?.(`${cleanDir}/${curLeaf}`)
            } else if (target === 'envfile') {
              const curLeaf = (activeSvc?.envFiles?.[0] || '.env').split('/').pop() || '.env'
              updateActiveSvc((d) => {
                const rest = (d.envFiles ?? []).slice(1)
                d.envFiles = [`${cleanDir}/${curLeaf}`, ...rest]
              })
            }
          }}
        />
      )}
    </Flex>
  )
}
