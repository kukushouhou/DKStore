import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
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
  PlusOutlined,
  QuestionCircleOutlined,
  RollbackOutlined,
} from '@ant-design/icons'
import { useQuery } from '@tanstack/react-query'
import { api, showApiError } from '../api/client'
import { useI18n } from '../i18n'
import { HostFolderPickerModal } from './ComposeSaveLocationBar'
import {
  cloneEditableConfig,
  diffConfigLists,
  isBindMountPath,
  normalizeNetMode,
  normalizeRestart,
  restoreServiceChangedValues,
  type DiffChangedItem,
  type EditableServiceConfig,
} from './configSync'

export interface ConfigVisualEditorProps {
  mode: 'yaml' | 'cmd'
  scene?: 'create' | 'update'
  hostId?: string
  hostName?: string
  excludeAppKey?: string
  composeBaseDir?: string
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

function resolveCheckBindPath(rawPath: string, composeBaseDir?: string): string {
  const s = rawPath.trim().replace(/\\/g, '/')
  if (!s) return ''
  if (s.startsWith('/')) return s.replace(/\/+$/g, '') || '/'
  if ((s.startsWith('./') || s.startsWith('../') || s === '.') && composeBaseDir) {
    const base = composeBaseDir.trim().replace(/\\/g, '/').replace(/\/+$/g, '')
    if (base.startsWith('/')) {
      const segs = base.split('/').filter(Boolean)
      for (const part of s.split('/')) {
        if (!part || part === '.') continue
        if (part === '..') segs.pop()
        else segs.push(part)
      }
      return '/' + segs.join('/')
    }
  }
  return ''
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

export default function ConfigVisualEditor({
  mode,
  scene = 'update',
  hostId,
  hostName,
  excludeAppKey,
  composeBaseDir,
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
  const { t } = useI18n()

  const isUpdateScene = scene === 'update'
  const [selectedSvcName, setSelectedSvcName] = useState<string>('')
  const [createTextExpanded, setCreateTextExpanded] = useState<boolean>(false)
  const [updateCodeTab, setUpdateCodeTab] = useState<'current' | 'diff'>('current')
  const [customUserForceOpen, setCustomUserForceOpen] = useState<Record<string, boolean>>({})
  const [volKindOverrides, setVolKindOverrides] = useState<Record<string, 'bind' | 'volume'>>({})
  const [rolledPortRows, setRolledPortRows] = useState<Record<string, boolean>>({})
  const [folderPickerRowIdx, setFolderPickerRowIdx] = useState<number | null>(null)
  const [hoveredTrashKey, setHoveredTrashKey] = useState<string | null>(null)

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

  // 可视化卡片本地草稿层：保留刚点击「+ 添加」但尚未填全写入 YAML 的空白/半填行；外部直接改 YAML 文本或一键重置时自动清空以重新从代码解析
  const [visualDrafts, setVisualDrafts] = useState<Record<string, EditableServiceConfig>>({})
  const internalEditFlagRef = useRef(false)
  useEffect(() => {
    if (internalEditFlagRef.current) {
      internalEditFlagRef.current = false
      return
    }
    setVisualDrafts({})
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
        ? diffConfigLists(origConfigs, effectiveConfigs, diffLabels)
        : { byService: {}, changed: [], added: [], removed: [] },
    [diffLabels, effectiveConfigs, isUpdateScene, origConfigs],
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

  // 汇总全部服务的待检测端口
  const allCandidatePorts = useMemo(() => {
    const out: { hostPort: string; containerPort: string; protocol: string }[] = []
    for (const s of effectiveConfigs) {
      const nm = normalizeNetMode(s.networkMode)
      if (nm === 'host' || nm === 'none') continue
      for (const p of s.ports) {
        const hp = p.hostPort.trim()
        if (/^\d+$/.test(hp)) {
          out.push({
            hostPort: hp,
            containerPort: p.containerPort.trim() || hp,
            protocol: (p.protocol || 'tcp').toLowerCase(),
          })
        }
      }
    }
    return out
  }, [effectiveConfigs])

  const portsSig = useMemo(
    () => allCandidatePorts.map((p) => `${p.hostPort}/${p.protocol}`).join(','),
    [allCandidatePorts],
  )

  useEffect(() => {
    if (!hostId) return
    const timer = window.setTimeout(async () => {
      try {
        const res = await api.checkHostPorts(hostId, allCandidatePorts, {
          excludeAppKey,
          excludeNames: isUpdateScene ? origConfigs.map((o) => o.name).filter(Boolean) : [],
        })
        setPortOccupiedMap(res.occupied ?? {})
        setAllOccupiedTcp(res.allOccupiedTcp ?? [])
        setAllOccupiedUdp(res.allOccupiedUdp ?? [])
      } catch {
        // 网络抖动时静默保留上次检测结果
      }
    }, 260)
    return () => window.clearTimeout(timer)
  }, [allCandidatePorts, excludeAppKey, hostId, isUpdateScene, origConfigs, portsSig])

  // 汇总全部服务的 bind 目录路径并防抖检测是否存在
  const allBindPaths = useMemo(() => {
    const set = new Set<string>()
    effectiveConfigs.forEach((s) => {
      s.volumes.forEach((v, idx) => {
        const rowKey = `${s.name}:${idx}`
        const kind =
          volKindOverrides[rowKey] ??
          (v.hostPath.trim() === '' ? 'bind' : isBindMountPath(v.hostPath) ? 'bind' : 'volume')
        if (kind !== 'bind') return
        const resolved = resolveCheckBindPath(v.hostPath, composeBaseDir)
        if (resolved) set.add(resolved)
      })
    })
    return Array.from(set)
  }, [composeBaseDir, effectiveConfigs, volKindOverrides])

  const bindPathsSig = allBindPaths.join('|')

  const refreshDirCheck = useCallback(
    async (paths: string[]) => {
      if (!hostId || paths.length === 0) return
      try {
        const res = await api.checkHostDirs(hostId, paths)
        setDirExistsMap((prev) => {
          const next = { ...prev }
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

  // 表单内重复端口检测与总阻断项统计
  const validationState = useMemo(() => {
    let portConflicts = 0
    let missingDirs = 0
    const portFreq = new Map<string, number>()

    for (const s of effectiveConfigs) {
      const nm = normalizeNetMode(s.networkMode)
      if (nm !== 'host' && nm !== 'none') {
        for (const p of s.ports) {
          const hp = p.hostPort.trim()
          if (!hp) continue
          const proto = (p.protocol || 'tcp').toLowerCase()
          const k = `${hp}/${proto}`
          portFreq.set(k, (portFreq.get(k) ?? 0) + 1)
        }
      }
    }

    for (const s of effectiveConfigs) {
      const nm = normalizeNetMode(s.networkMode)
      if (nm !== 'host' && nm !== 'none') {
        for (const p of s.ports) {
          const hp = p.hostPort.trim()
          if (!hp) continue
          const proto = (p.protocol || 'tcp').toLowerCase()
          const k = `${hp}/${proto}`
          if ((portFreq.get(k) ?? 0) > 1 || portOccupiedMap[k]) {
            portConflicts++
          }
        }
      }
      s.volumes.forEach((v, idx) => {
        const rowKey = `${s.name}:${idx}`
        const kind =
          volKindOverrides[rowKey] ??
          (v.hostPath.trim() === '' ? 'bind' : isBindMountPath(v.hostPath) ? 'bind' : 'volume')
        if (kind !== 'bind') return
        const resolved = resolveCheckBindPath(v.hostPath, composeBaseDir)
        if (resolved && dirExistsMap[resolved] === false) {
          missingDirs++
        }
      })
    }

    let summary = ''
    if (portConflicts > 0 && missingDirs > 0) {
      summary = t.configEditor.blockerSummaryPortsAndDirs
        .replace('{p}', String(portConflicts))
        .replace('{d}', String(missingDirs))
    } else if (portConflicts > 0) {
      summary = t.configEditor.blockerSummaryPortsOnly.replace('{p}', String(portConflicts))
    } else if (missingDirs > 0) {
      summary = t.configEditor.blockerSummaryDirsOnly.replace('{d}', String(missingDirs))
    }

    return {
      portConflicts,
      missingDirs,
      portFreq,
      hasBlockers: portConflicts > 0 || missingDirs > 0,
      summary,
    }
  }, [composeBaseDir, dirExistsMap, effectiveConfigs, portOccupiedMap, t.configEditor, volKindOverrides])

  const prevValidationRef = useRef<string>('')
  useEffect(() => {
    if (!onValidationChange) return
    const sig = `${validationState.hasBlockers}|${validationState.summary}`
    if (prevValidationRef.current !== sig) {
      prevValidationRef.current = sig
      onValidationChange(validationState.hasBlockers, validationState.summary)
    }
  }, [onValidationChange, validationState.hasBlockers, validationState.summary])

  const updateActiveSvc = (updater: (draft: EditableServiceConfig) => void) => {
    if (!activeSvc) return
    const draft = cloneEditableConfig(activeSvc)
    updater(draft)
    internalEditFlagRef.current = true
    setVisualDrafts((prev) => ({ ...prev, [activeSvc.name]: draft }))
    onChangeService(activeSvc.name, draft)
  }

  const handleRestorePersonalizedAll = () => {
    const restoredList = effectiveConfigs.map((cs) => {
      const os =
        origConfigs.find((o) => o.name === cs.name) ??
        (origConfigs.length === 1 && effectiveConfigs.length === 1 ? origConfigs[0] : undefined)
      return os ? restoreServiceChangedValues(os, cs) : cloneEditableConfig(cs)
    })
    setVisualDrafts({})
    onRestoreAllChangedValues(restoredList)
  }

  const handleSectionRestore = (
    section: 'runtime' | 'envs' | 'ports' | 'volumes' | 'devices',
  ) => {
    if (!activeSvc || !origActiveSvc) return
    const nextSvc = restoreServiceChangedValues(origActiveSvc, activeSvc, section)
    if (section === 'volumes') {
      setVolKindOverrides((prev) => {
        const copy = { ...prev }
        nextSvc.volumes.forEach((v, idx) => {
          copy[`${activeSvc.name}:${idx}`] = isBindMountPath(v.hostPath) ? 'bind' : 'volume'
        })
        return copy
      })
    }
    internalEditFlagRef.current = true
    setVisualDrafts((prev) => ({ ...prev, [activeSvc.name]: nextSvc }))
    onChangeService(activeSvc.name, nextSvc)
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
        break
      case 'priv':
        draft.privileged = targetOrig.privileged
        break
      case 'env': {
        const oe = targetOrig.envs.find((x) => x.key.trim() === it.itemKey)
        if (oe) {
          draft.envs = draft.envs.map((ce) =>
            ce.key.trim() === it.itemKey ? { ...ce, value: oe.value } : ce,
          )
        }
        break
      }
      case 'port': {
        const op = targetOrig.ports.find(
          (x) => `${x.containerPort.trim()}/${(x.protocol || 'tcp').toLowerCase()}` === it.itemKey,
        )
        if (op) {
          draft.ports = draft.ports.map((cp) =>
            `${cp.containerPort.trim()}/${(cp.protocol || 'tcp').toLowerCase()}` === it.itemKey
              ? { ...cp, hostPort: op.hostPort, ...(op.hostIp ? { hostIp: op.hostIp } : {}) }
              : cp,
          )
        }
        break
      }
      case 'vol': {
        const ov = targetOrig.volumes.find((x) => x.containerPath.trim() === it.itemKey)
        if (ov) {
          draft.volumes = draft.volumes.map((cv, idx) => {
            if (cv.containerPath.trim() === it.itemKey) {
              setVolKindOverrides((prev) => ({
                ...prev,
                [`${targetCur.name}:${idx}`]: isBindMountPath(ov.hostPath) ? 'bind' : 'volume',
              }))
              return { ...cv, hostPath: ov.hostPath, mode: ov.mode ?? cv.mode }
            }
            return cv
          })
        }
        break
      }
      case 'dev': {
        const od = targetOrig.devices.find(
          (x) => (x.containerPath || x.hostPath).trim() === it.itemKey,
        )
        if (od) {
          draft.devices = draft.devices.map((cd) =>
            (cd.containerPath || xOrHost(cd)) === it.itemKey
              ? { ...cd, hostPath: od.hostPath }
              : cd,
          )
        }
        break
      }
    }
    internalEditFlagRef.current = true
    setVisualDrafts((prev) => ({ ...prev, [targetCur.name]: draft }))
    onChangeService(targetCur.name, draft)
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
        const n = Number.parseInt(p.hostPort.trim(), 10)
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
    updateActiveSvc((d) => {
      if (d.ports[rowIdx]) {
        d.ports[rowIdx].hostPort = String(picked)
      }
    })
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
      const rowKey = `${activeSvc.name}:${idx}`
      const kind =
        volKindOverrides[rowKey] ??
        (v.hostPath.trim() === '' ? 'bind' : isBindMountPath(v.hostPath) ? 'bind' : 'volume')
      if (kind !== 'bind') return
      const resolved = resolveCheckBindPath(v.hostPath, composeBaseDir)
      if (resolved && dirExistsMap[resolved] === false && !seen.has(resolved)) {
        seen.add(resolved)
        out.push(resolved)
      }
    })
    return out
  }, [activeSvc, composeBaseDir, dirExistsMap, volKindOverrides])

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
        ellipsis={{ tooltip: `${oldLabel}：${oldVal}` }}
        style={{ fontSize: 11.5, minWidth: 0 }}
      >
        <span>{oldLabel}：</span>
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
      const hp = p.hostPort.trim()
      if (!hp) continue
      const proto = (p.protocol || 'tcp').toLowerCase()
      const k = `${hp}/${proto}`
      if ((validationState.portFreq.get(k) ?? 0) > 1 || portOccupiedMap[k]) {
        cnt++
      }
    }
    return cnt
  }, [activeSvc, portOccupiedMap, validationState.portFreq])

  const activeVolErrorsCount = activeMissingBindDirs.length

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

  return (
    <Flex vertical gap={12}>
      {/* 顶栏：新建态折叠代码开关 + 启动复选框；更新态 [当前配置 | 对比旧配置] + 恢复个性化配置 */}
      <Flex wrap="wrap" align="center" justify="space-between" gap={8}>
        <Flex align="center" gap={10} wrap="wrap">
          <Typography.Text strong style={{ fontSize: 13 }}>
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
              style={{ fontSize: 12, display: 'inline-flex', alignItems: 'center', gap: 4 }}
            >
              {createTextExpanded ? <CaretDownOutlined /> : <CaretRightOutlined />}
              {mode === 'yaml'
                ? createTextExpanded
                  ? t.configEditor.collapseYamlBtn
                  : t.configEditor.expandYamlBtn
                : createTextExpanded
                  ? t.configEditor.collapseCmdBtn
                  : t.configEditor.expandCmdBtn}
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
              disabled={textValue === origTextValue}
              onClick={() => {
                setVisualDrafts({})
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
              style={{ fontSize: 12.5 }}
            >
              {t.configEditor.startAfterCreateCheckbox}
            </Checkbox>
          )
        )}
      </Flex>

      {/* 代码编辑框或双栏对比视图 */}
      {(isUpdateScene || createTextExpanded) && (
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
            <Input.TextArea
              rows={isUpdateScene ? 6 : 5}
              spellCheck={false}
              value={textValue}
              onChange={(e) => {
                setVisualDrafts({})
                onChangeText(e.target.value)
              }}
              style={{
                fontFamily: token.fontFamilyCode,
                fontSize: 12.5,
                lineHeight: 1.55,
              }}
            />
          )}
        </>
      )}

      {/* 多容器项目可视化切换器 */}
      {mode === 'yaml' && curConfigs.length > 1 && activeSvc && (
        <Flex align="center" gap={8} wrap="wrap">
          <Typography.Text type="secondary" style={{ fontSize: 12.5 }}>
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
                  style={{ fontSize: 12 }}
                >
                  <RollbackOutlined style={{ fontSize: 11, marginRight: 3 }} />
                  {t.configEditor.restoreRuntimeBtn}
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
                      undefined,
                      true,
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
                        d.restartPolicy = val === 'no' ? '' : val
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
                      color: token.colorTextSecondary,
                      display: 'inline-flex',
                      alignItems: 'center',
                    }}
                  >
                    <span>{t.configEditor.userLabel}</span>
                    {renderHelpIcon(t.configEditor.helpUserTitle, t.configEditor.helpUserItems)}
                  </span>
                  <Flex gap={6} style={{ flex: 1, minWidth: 0 }}>
                    <Select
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
                        value={activeSvc.user}
                        placeholder={t.configEditor.userPlaceholder}
                        style={{
                          flex: 1,
                          minWidth: 96,
                          fontFamily: token.fontFamilyCode,
                          fontSize: 12.5,
                          ...modifiedInputStyle(userChanged),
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
                      undefined,
                      true,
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
                  <Typography.Text strong style={{ fontSize: 13 }}>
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
                      style={{ fontSize: 12 }}
                    >
                      <RollbackOutlined style={{ fontSize: 11, marginRight: 2 }} />
                      {t.configEditor.restorePortBtn}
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
                          const hpTrim = p.hostPort.trim()
                          const proto = (p.protocol || 'tcp').toLowerCase()
                          const pk = `${p.containerPort.trim()}/${proto}`
                          const freqKey = `${hpTrim}/${proto}`
                          const isDup =
                            hpTrim !== '' && (validationState.portFreq.get(freqKey) ?? 0) > 1
                          const isOccupied = hpTrim !== '' && Boolean(portOccupiedMap[freqKey])
                          const hasPortError = isDup || isOccupied
                          const rowKey = `${activeSvc.name}:${idx}`
                          const showRandomIcon =
                            hasPortError || hpTrim === '' || Boolean(rolledPortRows[rowKey])

                          const origPort = origActiveSvc?.ports.find(
                            (x) =>
                              x.containerPort.trim() !== '' &&
                              `${x.containerPort.trim()}/${(x.protocol || 'tcp').toLowerCase()}` ===
                                pk,
                          )
                          const isChanged = Boolean(origPort && origPort.hostPort.trim() !== hpTrim)

                          return (
                            <div key={`port-${idx}`}>
                              <Flex align="center" gap={6}>
                                <Input
                                  status={hasPortError ? 'error' : undefined}
                                  value={p.hostPort}
                                  placeholder={t.configEditor.portHostPh}
                                  style={{
                                    flex: 1,
                                    minWidth: 0,
                                    fontFamily: token.fontFamilyCode,
                                    fontSize: 13,
                                    fontWeight: 500,
                                    ...(!hasPortError ? modifiedInputStyle(isChanged) : {}),
                                  }}
                                  suffix={
                                    showRandomIcon ? (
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
                                    ) : null
                                  }
                                  onChange={(e) =>
                                    updateActiveSvc((d) => {
                                      d.ports[idx].hostPort = e.target.value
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
                                  value={p.containerPort}
                                  placeholder={t.configEditor.portCtrPh}
                                  style={{
                                    flex: 1,
                                    minWidth: 0,
                                    fontFamily: token.fontFamilyCode,
                                    fontSize: 13,
                                  }}
                                  onChange={(e) =>
                                    updateActiveSvc((d) => {
                                      d.ports[idx].containerPort = e.target.value
                                    })
                                  }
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
                                {renderTrashBtn(`port-${idx}`, () =>
                                  updateActiveSvc((d) => {
                                    d.ports.splice(idx, 1)
                                  }),
                                )}
                              </Flex>

                              {hasPortError && (
                                <div
                                  style={{
                                    marginTop: 4,
                                    fontSize: 12,
                                    color: token.colorError,
                                    lineHeight: 1.45,
                                  }}
                                >
                                  {isDup
                                    ? t.configEditor.portDupInFormMsg.replace('{port}', hpTrim)
                                    : t.configEditor.portOccupiedMsg.replace('{port}', hpTrim)}
                                </div>
                              )}

                              {isChanged &&
                                origPort &&
                                renderOldHintBar(
                                  t.configEditor.oldPortLabel,
                                  origPort.hostPort.trim(),
                                  () =>
                                    updateActiveSvc((d) => {
                                      d.ports[idx].hostPort = origPort.hostPort
                                    }),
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
            <div className="dk-cve-card-vols dk-vol-card-inner" style={cardShellStyle}>
              <Flex justify="space-between" align="center" gap={8} style={cardHeaderStyle}>
                <Flex align="center" gap={6} style={{ minWidth: 0 }}>
                  <Typography.Text strong style={{ fontSize: 13 }}>
                    {t.configEditor.volTitle}
                  </Typography.Text>
                  {renderHelpIcon(
                    t.configEditor.helpVolTitle,
                    t.configEditor.helpVolItems,
                  )}
                  {activeSvc.volumes.length > 0 && (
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
                      style={{ fontSize: 12 }}
                    >
                      <RollbackOutlined style={{ fontSize: 11, marginRight: 2 }} />
                      {t.configEditor.restoreVolBtn}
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
                      const inferredKind: 'bind' | 'volume' =
                        hpTrim === '' ? 'bind' : isBindMountPath(hpTrim) ? 'bind' : 'volume'
                      const curKind = volKindOverrides[rowKey] ?? inferredKind

                      const resolvedBindPath =
                        curKind === 'bind' ? resolveCheckBindPath(hpTrim, composeBaseDir) : ''
                      const isMissingDir =
                        Boolean(hostId) &&
                        curKind === 'bind' &&
                        resolvedBindPath !== '' &&
                        dirExistsMap[resolvedBindPath] === false

                      const origVol = origActiveSvc?.volumes.find(
                        (x) =>
                          v.containerPath.trim() !== '' &&
                          x.containerPath.trim() === v.containerPath.trim(),
                      )
                      const isChanged = Boolean(origVol && origVol.hostPath.trim() !== hpTrim)
                      const origIsBind = origVol ? isBindMountPath(origVol.hostPath) : true

                      return (
                        <div key={`vol-${idx}`}>
                          <div className="dk-vol-row-line">
                            <Select
                              className="dk-vol-cell-kind"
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
                                status={isMissingDir ? 'error' : undefined}
                                value={v.hostPath}
                                title={v.hostPath || undefined}
                                placeholder={t.configEditor.volHostPh}
                                style={{
                                  fontFamily: token.fontFamilyCode,
                                  fontSize: 12.5,
                                  ...(!isMissingDir ? modifiedInputStyle(isChanged) : {}),
                                }}
                                suffix={
                                  hostId ? (
                                    <Tooltip title={t.configEditor.volPickFolderTip}>
                                      <FolderOpenOutlined
                                        onClick={() => setFolderPickerRowIdx(idx)}
                                        style={{
                                          color: token.colorTextSecondary,
                                          cursor: 'pointer',
                                        }}
                                      />
                                    </Tooltip>
                                  ) : null
                                }
                                onChange={(e) => {
                                  const val = e.target.value
                                  setVolKindOverrides((prev) => ({
                                    ...prev,
                                    [rowKey]:
                                      val.trim() && !isBindMountPath(val) ? 'volume' : 'bind',
                                  }))
                                  updateActiveSvc((d) => {
                                    d.volumes[idx].hostPath = val
                                  })
                                }}
                              />
                            ) : (
                              <AutoComplete
                                className="dk-vol-cell-host"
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
                                  setVolKindOverrides((prev) => ({
                                    ...prev,
                                    [rowKey]:
                                      isBindMountPath(val) && val.startsWith('/')
                                        ? 'bind'
                                        : 'volume',
                                  }))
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
                              value={v.mode?.toLowerCase() === 'ro' ? 'ro' : 'rw'}
                              options={[
                                { value: 'rw', label: t.configEditor.volPermRw },
                                { value: 'ro', label: t.configEditor.volPermRo },
                              ]}
                              onChange={(val) =>
                                updateActiveSvc((d) => {
                                  d.volumes[idx].mode = val
                                })
                              }
                            />

                            {renderTrashBtn(
                              `vol-${idx}`,
                              () =>
                                updateActiveSvc((d) => {
                                  d.volumes.splice(idx, 1)
                                }),
                              'dk-vol-cell-del',
                            )}
                          </div>

                          {isMissingDir && (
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
                              origVol.hostPath.trim(),
                              () => {
                                setVolKindOverrides((prev) => ({
                                  ...prev,
                                  [rowKey]: origIsBind ? 'bind' : 'volume',
                                }))
                                updateActiveSvc((d) => {
                                  d.volumes[idx].hostPath = origVol.hostPath
                                  d.volumes[idx].mode = origVol.mode ?? d.volumes[idx].mode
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
                              setVolKindOverrides((prev) => ({
                                ...prev,
                                [`${activeSvc.name}:${nextIdx}`]: wasBind ? 'bind' : 'volume',
                              }))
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
                  <Typography.Text strong style={{ fontSize: 13 }}>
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
                      style={{ fontSize: 12 }}
                    >
                      <RollbackOutlined style={{ fontSize: 11, marginRight: 2 }} />
                      {t.configEditor.restoreEnvBtn}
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
                      const origEnv = origActiveSvc?.envs.find(
                        (x) => env.key.trim() !== '' && x.key.trim() === env.key.trim(),
                      )
                      const isChanged = Boolean(origEnv && origEnv.value !== env.value)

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
                              value={env.value}
                              title={env.value || undefined}
                              placeholder={t.configEditor.envValPh}
                              style={{
                                flex: 1.2,
                                minWidth: 0,
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                                ...modifiedInputStyle(isChanged),
                              }}
                              onChange={(e) =>
                                updateActiveSvc((d) => {
                                  d.envs[idx].value = e.target.value
                                })
                              }
                            />
                            {renderTrashBtn(`env-${idx}`, () =>
                              updateActiveSvc((d) => {
                                d.envs.splice(idx, 1)
                              }),
                            )}
                          </Flex>

                          {isChanged &&
                            origEnv &&
                            renderOldHintBar(
                              t.configEditor.oldValueLabel,
                              origEnv.value || t.configEditor.emptyVal,
                              () =>
                                updateActiveSvc((d) => {
                                  d.envs[idx].value = origEnv.value
                                }),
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
            <div className="dk-cve-card-devs" style={cardShellStyle}>
              <Flex justify="space-between" align="center" gap={8} style={cardHeaderStyle}>
                <Flex align="center" gap={6}>
                  <Typography.Text strong style={{ fontSize: 13 }}>
                    {t.configEditor.devTitle}
                  </Typography.Text>
                  {renderHelpIcon(
                    t.configEditor.helpDevTitle,
                    undefined,
                    t.configEditor.helpDevDesc,
                  )}
                </Flex>
                <Space size={8}>
                  {(svcDiff?.devices.changed.length ?? 0) > 0 && (
                    <Typography.Link
                      onClick={() => handleSectionRestore('devices')}
                      style={{ fontSize: 12 }}
                    >
                      <RollbackOutlined style={{ fontSize: 11, marginRight: 2 }} />
                      {t.configEditor.restoreDevBtn}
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
                      const isChanged = Boolean(
                        origDev && origDev.hostPath.trim() !== dev.hostPath.trim(),
                      )

                      return (
                        <div key={`dev-${idx}`}>
                          <Flex align="center" gap={6}>
                            <Input
                              value={dev.hostPath}
                              placeholder={t.configEditor.devHostPh}
                              style={{
                                flex: 1,
                                minWidth: 0,
                                fontFamily: token.fontFamilyCode,
                                fontSize: 12.5,
                                ...modifiedInputStyle(isChanged),
                              }}
                              onChange={(e) =>
                                updateActiveSvc((d) => {
                                  const nextHost = e.target.value
                                  const prevHost = d.devices[idx].hostPath
                                  if (
                                    !d.devices[idx].containerPath ||
                                    d.devices[idx].containerPath === prevHost
                                  ) {
                                    d.devices[idx].containerPath = nextHost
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

                          {isChanged &&
                            origDev &&
                            renderOldHintBar(
                              t.configEditor.oldDeviceLabel,
                              origDev.hostPath.trim(),
                              () =>
                                updateActiveSvc((d) => {
                                  d.devices[idx].hostPath = origDev.hostPath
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
          initialFile={activeSvc.volumes[folderPickerRowIdx]?.hostPath || ''}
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
    </Flex>
  )
}
