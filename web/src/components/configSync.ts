import type {
  ServiceConfigResponse,
  ServiceDeviceItem,
  ServiceEnvItem,
  ServicePortItem,
  ServiceVolumeItem,
} from '../api/client'

export interface EditableServiceConfig {
  name: string
  containerName?: string
  image: string
  networkMode: string // 'bridge' | 'host' | 'none' | custom network
  networkSource?: 'network_mode' | 'networks'
  restartPolicy: string // '' | 'no' | 'always' | 'unless-stopped' | 'on-failure'
  user: string
  privileged: boolean
  capAdd: string[]
  hostname: string
  extraHosts: string[]
  extraFlags: string[]
  cmdArgs: string[]
  envFiles?: string[]
  envStyle?: 'list' | 'map'
  envs: ServiceEnvItem[]
  ports: ServicePortItem[]
  volumes: ServiceVolumeItem[]
  devices: ServiceDeviceItem[]
}

export interface ComposeTemplateVarInfo {
  name: string
  required: boolean
  defaultValue: string
  requiredHint: string
  sensitive: boolean
  usedByServices: string[]
}

export interface DiffChangedItem {
  serviceName: string
  kind?: 'net' | 'restart' | 'user' | 'priv' | 'env' | 'port' | 'vol' | 'dev'
  itemKey?: string
  label: string
  from: string
  to: string
}

export function isBindMountPath(raw?: string): boolean {
  const s = (raw ?? '').trim()
  if (!s) return true
  return (
    s.startsWith('/') ||
    s.startsWith('./') ||
    s.startsWith('../') ||
    s.startsWith('~/') ||
    s === '~' ||
    s.startsWith('$') ||
    s === '.' ||
    s === '..' ||
    /^[a-zA-Z]:[\\/]/.test(s)
  )
}

export function isNamedComposeVolume(raw?: string): boolean {
  const s = (raw ?? '').trim()
  if (!s || s.includes('$') || isBindMountPath(s)) return false
  return /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(s)
}

const KNOWN_VOL_MODIFIERS = new Set([
  'ro',
  'rw',
  'z',
  'Z',
  'nocopy',
  'rslave',
  'slave',
  'rshared',
  'shared',
  'rprivate',
  'private',
  'cached',
  'delegated',
  'consistent',
])

export function getVolumeAccessMode(mode?: string): 'rw' | 'ro' {
  const tokens = (mode ?? '')
    .split(',')
    .map((x) => x.trim().toLowerCase())
    .filter(Boolean)
  return tokens.includes('ro') ? 'ro' : 'rw'
}

export function setVolumeAccessModePreservingFlags(
  prevMode: string | undefined,
  nextAccess: 'rw' | 'ro',
): string {
  const extras = (prevMode ?? '')
    .split(',')
    .map((x) => x.trim())
    .filter((x) => x !== '' && x.toLowerCase() !== 'rw' && x.toLowerCase() !== 'ro')
  if (extras.length === 0) return nextAccess
  return [nextAccess, ...extras].join(',')
}

export function formatVolumeModeSuffix(mode?: string): string {
  const rawTokens = (mode ?? '')
    .split(',')
    .map((x) => x.trim())
    .filter(Boolean)
  if (rawTokens.length === 0) return ''
  const isRo = rawTokens.some((x) => x.toLowerCase() === 'ro')
  const extras = rawTokens.filter(
    (x) => x.toLowerCase() !== 'rw' && x.toLowerCase() !== 'ro' && KNOWN_VOL_MODIFIERS.has(x),
  )
  const out: string[] = []
  if (isRo) out.push('ro')
  out.push(...extras)
  return out.length > 0 ? `:${out.join(',')}` : ''
}

export function isDsmStandaloneUnsupportedBindPath(
  rawHostPath: string,
  suggestedRoots?: string[],
): boolean {
  const normalized = rawHostPath.trim().replace(/\\/g, '/')
  if (!normalized || !normalized.startsWith('/')) return false
  const clean = normalized.replace(/\/+$/, '') || '/'
  if (clean === '/') return true
  if (/^\/volume\d+\/[^/@][^/]*(?:\/.*)?$/.test(clean)) return false
  if (/^\/(?:usbshare|satashare|esatashare)\d*(?:\/.*)?$/i.test(clean)) return false
  if (suggestedRoots && suggestedRoots.length > 0) {
    for (const root of suggestedRoots) {
      const r = root.trim().replace(/\\/g, '/').replace(/\/+$/, '')
      if (r && r !== '/' && (clean === r || clean.startsWith(`${r}/`))) {
        return false
      }
    }
  }
  // 常见 Linux 系统路径（如 /var/run/docker.sock、/etc/...、/dev/...、/opt/... 等）均不属于群晖共享文件夹
  if (
    /^\/(?:var|etc|dev|proc|sys|run|usr|bin|sbin|lib|lib64|root|tmp|opt|srv|mnt|boot)(?:\/|$)/.test(
      clean,
    ) ||
    /^\/volume\d+(?:\/@.*)?$/.test(clean)
  ) {
    return true
  }
  return false
}

export function resolveCheckBindPath(rawPath: string, composeBaseDir?: string): string {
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

export interface PortBindHostIpInfo {
  family: 'any' | 'v4' | 'v6'
  wildcard: boolean
  norm: string
}

export function classifyPortBindHostIp(rawIp?: string): PortBindHostIpInfo {
  const s = (rawIp ?? '').trim()
  if (!s || s === '*') {
    return { family: 'any', wildcard: true, norm: '' }
  }
  const unbracketed = s.startsWith('[') && s.endsWith(']') ? s.slice(1, -1).trim() : s
  const low = unbracketed.toLowerCase()
  if (low === '0.0.0.0') {
    return { family: 'v4', wildcard: true, norm: '0.0.0.0' }
  }
  if (low === '::' || low === '0:0:0:0:0:0:0:0') {
    return { family: 'v6', wildcard: true, norm: '::' }
  }
  if (low.includes(':')) {
    return { family: 'v6', wildcard: false, norm: low }
  }
  return { family: 'v4', wildcard: false, norm: low }
}

export function portBindIpsConflict(a: PortBindHostIpInfo, b: PortBindHostIpInfo): boolean {
  if (a.family === 'any' || b.family === 'any') return true
  if (a.family !== b.family) return false
  if (a.wildcard || b.wildcard) return true
  return a.norm === b.norm
}

export function getPortBindFreqKey(
  hostIp: string | undefined,
  resolvedHp: string,
  proto: string,
): string {
  const info = classifyPortBindHostIp(hostIp)
  return `${info.family}:${info.norm}|${resolvedHp}/${proto.toLowerCase()}`
}

export function buildPortBindConflictMap(
  configs: EditableServiceConfig[],
  mode: 'yaml' | 'cmd',
  envMap: Record<string, string>,
): Map<string, number> {
  const entriesByPort = new Map<string, Array<{ key: string; ip: PortBindHostIpInfo }>>()
  for (const s of configs) {
    const nm = normalizeNetMode(s.networkMode)
    if (nm === 'host' || nm === 'none') continue
    for (const p of s.ports) {
      const rawHp = p.hostPort.trim()
      if (!rawHp) continue
      const hp = mode === 'yaml' ? expandComposeValue(rawHp, envMap).value.trim() : rawHp
      if (!isValidResolvedPortSpec(hp)) continue
      const proto = (p.protocol || 'tcp').toLowerCase()
      const rawIp = p.hostIp?.trim() ?? ''
      const resolvedIp = mode === 'yaml' && rawIp ? expandComposeValue(rawIp, envMap).value.trim() : rawIp
      const ipInfo = classifyPortBindHostIp(resolvedIp)
      const portProtoKey = `${hp}/${proto}`
      const fullKey = getPortBindFreqKey(resolvedIp, hp, proto)
      const list = entriesByPort.get(portProtoKey) ?? []
      list.push({ key: fullKey, ip: ipInfo })
      entriesByPort.set(portProtoKey, list)
    }
  }
  const freq = new Map<string, number>()
  for (const list of entriesByPort.values()) {
    for (let i = 0; i < list.length; i++) {
      let conflicts = 0
      for (let j = 0; j < list.length; j++) {
        if (portBindIpsConflict(list[i].ip, list[j].ip)) {
          conflicts++
        }
      }
      freq.set(list[i].key, Math.max(freq.get(list[i].key) ?? 0, conflicts))
    }
  }
  return freq
}

export interface PortRowValidation {
  isEmpty: boolean
  hasError: boolean
  isUnresolved: boolean
  isInvalidHostPort: boolean
  isInvalidContainerPort: boolean
  isDup: boolean
  isOccupied: boolean
  resolvedHp: string
  resolvedCp: string
}

export function validatePortRow(
  p: ServicePortItem,
  opts: {
    mode: 'yaml' | 'cmd'
    envMap: Record<string, string>
    portFreq: Map<string, number>
    portOccupiedMap: Record<string, boolean>
    selfRunningPorts?: ReadonlySet<string>
  },
): PortRowValidation {
  const rawHp = p.hostPort.trim()
  const rawCp = p.containerPort.trim()
  if (!rawHp && !rawCp) {
    return {
      isEmpty: true,
      hasError: false,
      isUnresolved: false,
      isInvalidHostPort: false,
      isInvalidContainerPort: false,
      isDup: false,
      isOccupied: false,
      resolvedHp: '',
      resolvedCp: '',
    }
  }
  const resolvedHp = opts.mode === 'yaml' ? expandComposeValue(rawHp, opts.envMap).value.trim() : rawHp
  const resolvedCp = opts.mode === 'yaml' ? expandComposeValue(rawCp, opts.envMap).value.trim() : rawCp
  const rawIp = p.hostIp?.trim() ?? ''
  const resolvedIp =
    opts.mode === 'yaml' && rawIp ? expandComposeValue(rawIp, opts.envMap).value.trim() : rawIp
  const isUnresolved =
    opts.mode === 'yaml' && rawHp.includes('$') && !isValidResolvedPortSpec(resolvedHp)
  // 空 hostPort 表示 Docker 随机分配宿主机端口（如 ports: ["80"] 或 -p 80），仅当 hostPort 非空时校验端口合法性
  const isInvalidHostPort = !isUnresolved && rawHp !== '' && !isValidResolvedPortSpec(resolvedHp)
  const isInvalidContainerPort = !rawCp || !isValidResolvedPortSpec(resolvedCp)
  const proto = (p.protocol || 'tcp').toLowerCase()
  const freqKey = `${resolvedHp}/${proto}`
  const bindFreqKey = getPortBindFreqKey(resolvedIp, resolvedHp, proto)
  const dupCount = opts.portFreq.has(bindFreqKey)
    ? (opts.portFreq.get(bindFreqKey) ?? 0)
    : (opts.portFreq.get(freqKey) ?? 0)
  const isDup =
    !isUnresolved &&
    !isInvalidHostPort &&
    resolvedHp !== '' &&
    dupCount > 1
  const isSelfRunningPort = Boolean(opts.selfRunningPorts?.has(freqKey))
  const isOccupied =
    !isUnresolved &&
    !isInvalidHostPort &&
    !isSelfRunningPort &&
    resolvedHp !== '' &&
    Boolean(opts.portOccupiedMap[freqKey])

  return {
    isEmpty: false,
    hasError: isUnresolved || isInvalidHostPort || isInvalidContainerPort || isDup || isOccupied,
    isUnresolved,
    isInvalidHostPort,
    isInvalidContainerPort,
    isDup,
    isOccupied,
    resolvedHp,
    resolvedCp,
  }
}

export interface DeviceRowValidation {
  isEmpty: boolean
  hasError: boolean
  isInvalidHostPath: boolean
  isInvalidContainerPath: boolean
}

export function isCdiDeviceSpec(raw: string): boolean {
  const s = raw.trim()
  return Boolean(s) && !s.startsWith('/') && s.includes('=')
}

function formatPortHostIpPrefix(hostIp?: string): string {
  const ip = (hostIp ?? '').trim()
  if (!ip) return ''
  if (ip.includes(':') && !ip.startsWith('[') && !ip.includes('$')) {
    return `[${ip}]:`
  }
  return `${ip}:`
}

function formatDeviceSpec(d: ServiceDeviceItem): string {
  const hp = d.hostPath.trim()
  const rawCp = d.containerPath.trim()
  const perm = d.permissions?.trim()
  const permPart = perm && perm !== 'rwm' ? `:${perm}` : ''
  if (isCdiDeviceSpec(hp) && (!rawCp || rawCp === hp) && !permPart) {
    return hp
  }
  const cp = rawCp || hp
  return `${hp || cp}:${cp || hp}${permPart}`
}

export function validateDeviceRow(
  d: ServiceDeviceItem,
  _opts: {
    mode: 'yaml' | 'cmd'
    envMap: Record<string, string>
  },
): DeviceRowValidation {
  const hpRaw = d.hostPath.trim()
  const cpRaw = d.containerPath.trim()
  if (!hpRaw && !cpRaw) {
    return {
      isEmpty: true,
      hasError: false,
      isInvalidHostPath: false,
      isInvalidContainerPath: false,
    }
  }
  // NOTE: 不强制要求路径以 / 开头，兼容 NVIDIA/Intel CDI 设备语法（如 nvidia.com/gpu=all）。
  const isValidHp = Boolean(hpRaw)
  const isValidCp = true
  return {
    isEmpty: false,
    hasError: !isValidHp || !isValidCp,
    isInvalidHostPath: !isValidHp,
    isInvalidContainerPath: !isValidCp,
  }
}

export interface VolumeRowValidation {
  isEmpty: boolean
  kind: 'bind' | 'volume'
  hasError: boolean
  isInvalidHostPath: boolean
  isInvalidContainerPath: boolean
  isMissingDir: boolean
  resolvedHostExpr: string
  resolvedBindPath: string
}

export function validateVolumeRow(
  v: ServiceVolumeItem,
  opts: {
    mode: 'yaml' | 'cmd'
    envMap: Record<string, string>
    kindOverride?: 'bind' | 'volume'
    composeBaseDir?: string
    hostId?: string
    dirExistsMap: Record<string, boolean>
  },
): VolumeRowValidation {
  const hpRaw = v.hostPath.trim()
  const cpRaw = v.containerPath.trim()
  const resolvedHostExpr =
    opts.mode === 'yaml' ? expandComposeValue(hpRaw, opts.envMap).value.trim() : hpRaw
  const inferredKind: 'bind' | 'volume' =
    resolvedHostExpr === '' || resolvedHostExpr.includes('$')
      ? 'bind'
      : isBindMountPath(resolvedHostExpr)
        ? 'bind'
        : 'volume'
  const kind = opts.kindOverride ?? inferredKind

  if (!hpRaw && !cpRaw) {
    return {
      isEmpty: true,
      kind,
      hasError: false,
      isInvalidHostPath: false,
      isInvalidContainerPath: false,
      isMissingDir: false,
      resolvedHostExpr: '',
      resolvedBindPath: '',
    }
  }

  const resolvedCp =
    opts.mode === 'yaml' ? expandComposeValue(cpRaw, opts.envMap).value.trim() : cpRaw
  const isValidCp =
    Boolean(cpRaw) &&
    (resolvedCp.startsWith('/') ||
      /^[a-zA-Z]:[\\/]/.test(resolvedCp) ||
      (opts.mode === 'yaml' && cpRaw.includes('$') && resolvedCp.includes('$')))
  const isInvalidContainerPath = !isValidCp

  let isInvalidHostPath = false
  if (kind === 'volume') {
    isInvalidHostPath = !hpRaw || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(resolvedHostExpr)
  } else if (hpRaw !== '') {
    if (opts.mode === 'cmd') {
      isInvalidHostPath =
        hpRaw.includes('$') || (!hpRaw.startsWith('/') && !/^[a-zA-Z]:[\\/]/.test(hpRaw))
    } else if (
      resolvedHostExpr !== '' &&
      !resolvedHostExpr.includes('$') &&
      !isBindMountPath(resolvedHostExpr)
    ) {
      isInvalidHostPath = true
    }
  }

  const resolvedBindPath =
    kind === 'bind' && !isInvalidHostPath && !resolvedHostExpr.includes('$')
      ? resolveCheckBindPath(resolvedHostExpr, opts.composeBaseDir)
      : ''
  const isMissingDir =
    Boolean(opts.hostId) &&
    kind === 'bind' &&
    resolvedBindPath !== '' &&
    opts.dirExistsMap[resolvedBindPath] === false

  return {
    isEmpty: false,
    kind,
    hasError: isInvalidHostPath || isInvalidContainerPath || isMissingDir,
    isInvalidHostPath,
    isInvalidContainerPath,
    isMissingDir,
    resolvedHostExpr,
    resolvedBindPath,
  }
}

export interface SectionDiff {
  changed: DiffChangedItem[]
  added: string[]
  removed: string[]
}

export interface ServiceConfigDiff {
  runtime: DiffChangedItem[]
  envs: SectionDiff
  ports: SectionDiff
  volumes: SectionDiff
  devices: SectionDiff
}

export interface ConfigDiffSummary {
  byService: Record<string, ServiceConfigDiff>
  changed: DiffChangedItem[]
  added: string[]
  removed: string[]
}

export interface ConfigDiffI18n {
  diffNetLabel: string
  diffRestartLabel: string
  diffUserLabel: string
  diffUserDefault: string
  diffPrivLabel: string
  diffPrivOn: string
  diffPrivOff: string
  diffEnvPrefix: string
  diffPortPrefix: string
  diffVolPrefix: string
  diffDevPrefix: string
  emptyVal: string
}

export function normalizeNetMode(raw?: string): string {
  const s = (raw ?? '').trim()
  if (!s || s === 'default') return 'bridge'
  return s
}

export function normalizeRestart(raw?: string): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  return s
}

export function cloneEditableConfig(cfg: EditableServiceConfig): EditableServiceConfig {
  return {
    ...cfg,
    capAdd: [...cfg.capAdd],
    extraHosts: [...cfg.extraHosts],
    extraFlags: [...cfg.extraFlags],
    cmdArgs: [...cfg.cmdArgs],
    envFiles: [...(cfg.envFiles ?? [])],
    envs: cfg.envs.map((e) => ({ ...e })),
    ports: cfg.ports.map((p) => ({ ...p })),
    volumes: cfg.volumes.map((v) => ({ ...v })),
    devices: cfg.devices.map((d) => ({ ...d })),
  }
}

export function editableConfigFromApi(
  res: ServiceConfigResponse,
  fallbackName: string,
  targetImageRef: string,
): EditableServiceConfig {
  return {
    name: res.containerName || fallbackName,
    image: targetImageRef || res.imageRef,
    networkMode: normalizeNetMode(res.networkMode),
    restartPolicy: normalizeRestart(res.restartPolicy),
    user: (res.user ?? '').trim(),
    privileged: Boolean(res.privileged),
    capAdd: [...(res.capAdd ?? [])],
    hostname: (res.hostname ?? '').trim(),
    extraHosts: [...(res.extraHosts ?? [])],
    extraFlags: [],
    cmdArgs: [...(res.cmd ?? [])],
    envs: (res.env ?? []).map((e) => ({ key: e.key, value: e.value })),
    ports: (res.ports ?? []).map((p) => ({
      ...(p.hostIp ? { hostIp: p.hostIp } : {}),
      hostPort: p.hostPort,
      containerPort: p.containerPort,
      protocol: (p.protocol || 'tcp').toLowerCase(),
    })),
    volumes: (res.volumes ?? []).map((v) => ({
      hostPath: v.hostPath,
      containerPath: v.containerPath,
      mode: v.mode || 'rw',
    })),
    devices: (res.devices ?? []).map((d) => ({
      hostPath: d.hostPath,
      containerPath: d.containerPath || d.hostPath,
      permissions: d.permissions,
    })),
  }
}

function shellQuote(val: string): string {
  if (!val) return '""'
  if (/[\s"'\\$`;&|<>()*?[\]#~!{}]/.test(val)) {
    return `"${val
      .replace(/\\/g, '\\\\')
      .replace(/"/g, '\\"')
      .replace(/\$/g, '\\$')
      .replace(/`/g, '\\`')}"`
  }
  return val
}

/** 根据结构化配置生成格式整洁的 docker run 多行命令 */
export function buildDockerRunCommand(cfg: EditableServiceConfig): string {
  const parts: string[] = ['docker run -d']
  if (cfg.name.trim()) {
    parts.push(`--name ${shellQuote(cfg.name.trim())}`)
  }
  const net = normalizeNetMode(cfg.networkMode)
  if (net && net !== 'bridge') {
    parts.push(`--network ${shellQuote(net)}`)
  }
  const rp = normalizeRestart(cfg.restartPolicy)
  if (rp && rp !== 'no') {
    parts.push(`--restart ${shellQuote(rp)}`)
  }
  if (cfg.user.trim()) {
    parts.push(`--user ${shellQuote(cfg.user.trim())}`)
  }
  if (cfg.privileged) {
    parts.push('--privileged')
  }
  if (cfg.hostname.trim()) {
    parts.push(`--hostname ${shellQuote(cfg.hostname.trim())}`)
  }
  for (const cap of cfg.capAdd) {
    if (cap.trim()) parts.push(`--cap-add ${shellQuote(cap.trim())}`)
  }
  for (const eh of cfg.extraHosts) {
    if (eh.trim()) parts.push(`--add-host ${shellQuote(eh.trim())}`)
  }
  for (const efPath of cfg.envFiles ?? []) {
    if (efPath.trim()) parts.push(`--env-file ${shellQuote(efPath.trim())}`)
  }
  for (const ef of cfg.extraFlags) {
    if (ef.trim()) parts.push(ef.trim())
  }
  if (net !== 'host' && net !== 'none') {
    for (const p of cfg.ports) {
      const hp = p.hostPort.trim()
      const cp = p.containerPort.trim()
      if (!hp && !cp) continue
      const ipPart = formatPortHostIpPrefix(p.hostIp)
      const proto = (p.protocol || 'tcp').toLowerCase()
      const protoPart = proto !== 'tcp' ? `/${proto}` : ''
      const portSpec = hp || ipPart ? `${ipPart}${hp}:${cp}${protoPart}` : `${cp}${protoPart}`
      parts.push(`-p ${shellQuote(portSpec)}`)
    }
  }
  for (const e of cfg.envs) {
    const k = e.key.trim()
    const v = e.value
    if (!k && !v) continue
    parts.push(`-e ${shellQuote(`${k}=${v}`)}`)
  }
  for (const v of cfg.volumes) {
    const hp = v.hostPath.trim()
    const cp = v.containerPath.trim()
    if (!hp && !cp) continue
    const modeSuffix = formatVolumeModeSuffix(v.mode)
    const spec = hp ? `${hp}:${cp}${modeSuffix}` : cp
    parts.push(`-v ${shellQuote(spec)}`)
  }
  for (const d of cfg.devices) {
    const hp = d.hostPath.trim()
    const cp = d.containerPath.trim()
    if (!hp && !cp) continue
    parts.push(`--device ${shellQuote(formatDeviceSpec(d))}`)
  }
  if (cfg.image.trim()) {
    parts.push(shellQuote(cfg.image.trim()))
  }
  if (cfg.cmdArgs.length > 0) {
    parts.push(cfg.cmdArgs.map(shellQuote).join(' '))
  }
  return parts.join(' \\\n  ')
}

function tokenizeShell(raw: string): string[] {
  const joined = raw.replace(/\\\r?\n/g, ' ')
  const tokens: string[] = []
  let cur = ''
  let quote: '"' | "'" | null = null
  let inToken = false

  for (let i = 0; i < joined.length; i++) {
    const ch = joined[i]
    if (quote === "'") {
      if (ch === "'") quote = null
      else cur += ch
      continue
    }
    if (quote === '"') {
      if (ch === '\\' && i + 1 < joined.length && /["\\$`]/.test(joined[i + 1])) {
        cur += joined[++i]
      } else if (ch === '"') {
        quote = null
      } else {
        cur += ch
      }
      continue
    }
    if (ch === "'" || ch === '"') {
      quote = ch
      inToken = true
      continue
    }
    if (ch === '\\' && i + 1 < joined.length) {
      cur += joined[++i]
      inToken = true
      continue
    }
    if (/\s/.test(ch)) {
      if (inToken) {
        tokens.push(cur)
        cur = ''
        inToken = false
      }
      continue
    }
    if (!inToken && ch === '#') {
      while (i < joined.length && joined[i] !== '\n') i++
      continue
    }
    cur += ch
    inToken = true
  }
  if (inToken) tokens.push(cur)
  return tokens
}

/**
 * 按顶层冒号切分 Compose 端口/目录/设备短语法：
 * 自动忽略 ${...} 变量默认值/报错提示内部的冒号、[...] IPv6 方括号内部的冒号以及 Windows 盘符前缀（C:/...）。
 */
export function splitComposeColonFields(spec: string): string[] {
  const s = spec.trim()
  if (!s) return []
  const parts: string[] = []
  let braceDepth = 0
  let bracketDepth = 0
  let start = 0

  for (let i = 0; i < s.length; i++) {
    if (s[i] === '$' && i + 1 < s.length && s[i + 1] === '{') {
      braceDepth++
      i++
      continue
    }
    if (s[i] === '}' && braceDepth > 0) {
      braceDepth--
      continue
    }
    if (s[i] === '[' && braceDepth === 0) {
      bracketDepth++
      continue
    }
    if (s[i] === ']' && braceDepth === 0 && bracketDepth > 0) {
      bracketDepth--
      continue
    }
    if (s[i] === ':' && braceDepth === 0 && bracketDepth === 0) {
      const segLen = i - start
      if (
        segLen === 1 &&
        /[a-zA-Z]/.test(s[start]) &&
        i + 1 < s.length &&
        (s[i + 1] === '/' || s[i + 1] === '\\')
      ) {
        continue
      }
      parts.push(s.slice(start, i))
      start = i + 1
    }
  }
  parts.push(s.slice(start))
  return parts
}

export function parsePortSpec(raw: string): ServicePortItem {
  let s = raw.trim().replace(/^["']|["']$/g, '')
  let protocol = 'tcp'
  const lastBrace = s.lastIndexOf('}')
  const slashIdx = s.lastIndexOf('/')
  if (slashIdx > lastBrace && slashIdx >= 0) {
    const candProto = s.slice(slashIdx + 1).trim().toLowerCase()
    if (/^[a-z0-9_-]+$/.test(candProto)) {
      protocol = candProto || 'tcp'
      s = s.slice(0, slashIdx)
    }
  }
  const parts = splitComposeColonFields(s)
  if (parts.length >= 3) {
    return {
      hostIp: parts.slice(0, -2).join(':').trim(),
      hostPort: parts[parts.length - 2].trim(),
      containerPort: parts[parts.length - 1].trim(),
      protocol,
    }
  }
  if (parts.length === 2) {
    return { hostPort: parts[0].trim(), containerPort: parts[1].trim(), protocol }
  }
  return { hostPort: '', containerPort: s.trim(), protocol }
}

export function parseVolumeSpec(raw: string): ServiceVolumeItem {
  const s = raw.trim().replace(/^["']|["']$/g, '')
  const parts = splitComposeColonFields(s)
  if (parts.length >= 3) {
    const last = parts[parts.length - 1].trim()
    const rawFlags = last.split(',').map((f) => f.trim()).filter(Boolean)
    if (
      rawFlags.length > 0 &&
      rawFlags.every((f) => KNOWN_VOL_MODIFIERS.has(f) || KNOWN_VOL_MODIFIERS.has(f.toLowerCase()))
    ) {
      const hasRo = rawFlags.some((f) => f.toLowerCase() === 'ro')
      const extras = rawFlags
        .map((f) => (f === 'Z' ? 'Z' : f.toLowerCase()))
        .filter((f) => f !== 'ro' && f !== 'rw')
      const mode = extras.length > 0 ? [hasRo ? 'ro' : 'rw', ...extras].join(',') : hasRo ? 'ro' : 'rw'
      return {
        hostPath: parts.slice(0, -2).join(':').trim(),
        containerPath: parts[parts.length - 2].trim(),
        mode,
      }
    }
  }
  if (parts.length >= 2) {
    return {
      hostPath: parts[0].trim(),
      containerPath: parts.slice(1).join(':').trim(),
      mode: 'rw',
    }
  }
  return { hostPath: '', containerPath: s, mode: 'rw' }
}

function parseDockerMountFlag(
  raw: string,
): { kind: 'volume_item'; item: ServiceVolumeItem } | { kind: 'extra_flag' } {
  const fields = raw.split(',').map((x) => x.trim()).filter(Boolean)
  let mountType = 'volume'
  let src = ''
  let dst = ''
  let ro = false
  let propagation = ''
  for (const f of fields) {
    const eq = f.indexOf('=')
    const k = (eq >= 0 ? f.slice(0, eq) : f).trim().toLowerCase()
    const v = (eq >= 0 ? f.slice(eq + 1) : '').trim().replace(/^["']|["']$/g, '')
    if (k === 'type') mountType = v.toLowerCase()
    else if (k === 'source' || k === 'src') src = v
    else if (k === 'target' || k === 'destination' || k === 'dst') dst = v
    else if (k === 'readonly' || k === 'ro') {
      const low = v.toLowerCase()
      ro = low === '' || (low !== 'false' && low !== '0')
    }
    else if (k === 'bind-propagation') propagation = v.toLowerCase()
  }
  if ((mountType !== 'bind' && mountType !== 'volume') || !dst) {
    return { kind: 'extra_flag' }
  }
  const access = ro ? 'ro' : 'rw'
  const mode =
    propagation && KNOWN_VOL_MODIFIERS.has(propagation) ? `${access},${propagation}` : access
  return {
    kind: 'volume_item',
    item: {
      hostPath: src,
      containerPath: dst,
      mode,
    },
  }
}

export function parseDeviceSpec(raw: string): ServiceDeviceItem {
  const s = raw.trim().replace(/^["']|["']$/g, '')
  const parts = splitComposeColonFields(s)
  if (parts.length >= 3) {
    return {
      hostPath: parts[0].trim(),
      containerPath: parts[1].trim(),
      permissions: parts[2].trim(),
    }
  }
  if (parts.length === 2) {
    return { hostPath: parts[0].trim(), containerPath: parts[1].trim() }
  }
  if (isCdiDeviceSpec(s)) {
    return { hostPath: s, containerPath: '' }
  }
  return { hostPath: s, containerPath: s }
}

const VALUE_FLAGS = new Set([
  '--platform',
  '--pull',
  '--tmpfs',
  '--entrypoint',
  '--workdir',
  '-w',
  '--memory',
  '-m',
  '--memory-swap',
  '--memory-reservation',
  '--cpus',
  '--cpu-shares',
  '-c',
  '--cpuset-cpus',
  '--pids-limit',
  '--shm-size',
  '--dns',
  '--dns-search',
  '--dns-opt',
  '--domainname',
  '--network-alias',
  '--link',
  '--ip',
  '--ip6',
  '--mac-address',
  '--pid',
  '--ipc',
  '--uts',
  '--cgroupns',
  '--log-driver',
  '--log-opt',
  '--label',
  '-l',
  '--env-file',
  '--security-opt',
  '--sysctl',
  '--ulimit',
  '--cap-drop',
  '--group-add',
  '--runtime',
  '--gpus',
  '--health-cmd',
  '--health-interval',
  '--health-timeout',
  '--health-retries',
  '--health-start-period',
  '--health-start-interval',
  '--stop-signal',
  '--stop-timeout',
  '--expose',
  '--volumes-from',
  '--label-file',
  '--cidfile',
  '--blkio-weight',
  '--cpu-period',
  '--cpu-quota',
  '--cpu-rt-period',
  '--cpu-rt-runtime',
  '--cpuset-mems',
  '--device-cgroup-rule',
  '--device-read-bps',
  '--device-read-iops',
  '--device-write-bps',
  '--device-write-iops',
  '--isolation',
  '--kernel-memory',
  '--memory-swappiness',
  '--oom-score-adj',
  '--storage-opt',
  '--userns',
  '--volume-driver',
  '--annotation',
])

/** 解析 docker run 命令字符串为结构化配置 */
export function parseDockerRunCommand(
  rawText: string,
  fallbackName = '',
): EditableServiceConfig {
  const toks = tokenizeShell(rawText)
  const out: EditableServiceConfig = {
    name: fallbackName,
    image: '',
    networkMode: 'bridge',
    restartPolicy: '',
    user: '',
    privileged: false,
    capAdd: [],
    hostname: '',
    extraHosts: [],
    extraFlags: [],
    cmdArgs: [],
    envs: [],
    ports: [],
    volumes: [],
    devices: [],
  }

  let i = 0
  if (toks[0] === 'sudo') i++
  if (toks[i] === 'docker' && toks[i + 1] === 'run') i += 2
  else if (toks[i] === 'docker' && toks[i + 1] === 'container' && toks[i + 2] === 'run') i += 3

  const readOptVal = (flag: string): string | null => {
    const t = toks[i]
    if (t === flag && i + 1 < toks.length) {
      i += 2
      return toks[i - 1]
    }
    if (t.startsWith(`${flag}=`)) {
      i += 1
      return t.slice(flag.length + 1)
    }
    if (flag.length === 2 && flag[0] === '-' && flag[1] !== '-' && t.length > 2 && t.startsWith(flag)) {
      i += 1
      return t.slice(2)
    }
    return null
  }

  while (i < toks.length) {
    const t = toks[i]
    if (t === '--detach' || /^-[dit]+$/.test(t)) {
      i++
      continue
    }
    // 拆解常见组合短参数（如 -dp 8080:80、-dv /a:/b、-de K=V、-du 1000:1000、-dh host）
    const comboShort = t.match(/^-([dit]+)([pveuh])(.*)$/)
    if (comboShort) {
      toks[i] = `-${comboShort[2]}${comboShort[3]}`
      continue
    }
    if (t === '--privileged') {
      out.privileged = true
      i++
      continue
    }
    if (t.startsWith('--privileged=')) {
      out.privileged = t.slice(13).toLowerCase() !== 'false'
      i++
      continue
    }

    let val: string | null = null
    if ((val = readOptVal('--name')) !== null) {
      out.name = val
      continue
    }
    if ((val = readOptVal('--network')) !== null || (val = readOptVal('--net')) !== null) {
      out.networkMode = normalizeNetMode(val)
      continue
    }
    if ((val = readOptVal('--restart')) !== null) {
      out.restartPolicy = normalizeRestart(val)
      continue
    }
    if ((val = readOptVal('--user')) !== null || (val = readOptVal('-u')) !== null) {
      out.user = val
      continue
    }
    if ((val = readOptVal('--hostname')) !== null || (val = readOptVal('-h')) !== null) {
      out.hostname = val
      continue
    }
    if ((val = readOptVal('--cap-add')) !== null) {
      out.capAdd.push(val)
      continue
    }
    if ((val = readOptVal('--add-host')) !== null) {
      out.extraHosts.push(val)
      continue
    }
    if ((val = readOptVal('--env-file')) !== null) {
      out.envFiles = [...(out.envFiles ?? []), val]
      continue
    }
    if ((val = readOptVal('-e')) !== null || (val = readOptVal('--env')) !== null) {
      const eq = val.indexOf('=')
      if (eq >= 0) out.envs.push({ key: val.slice(0, eq), value: val.slice(eq + 1) })
      else out.envs.push({ key: val, value: '' })
      continue
    }
    if ((val = readOptVal('-p')) !== null || (val = readOptVal('--publish')) !== null) {
      out.ports.push(parsePortSpec(val))
      continue
    }
    if ((val = readOptVal('-v')) !== null || (val = readOptVal('--volume')) !== null) {
      out.volumes.push(parseVolumeSpec(val))
      continue
    }
    if ((val = readOptVal('--mount')) !== null) {
      const parsedMount = parseDockerMountFlag(val)
      if (parsedMount.kind === 'volume_item') {
        out.volumes.push(parsedMount.item)
      } else {
        out.extraFlags.push(`--mount ${shellQuote(val)}`)
      }
      continue
    }
    if ((val = readOptVal('--device')) !== null) {
      out.devices.push(parseDeviceSpec(val))
      continue
    }

    if (t.startsWith('-')) {
      if (VALUE_FLAGS.has(t) && i + 1 < toks.length) {
        out.extraFlags.push(`${t} ${shellQuote(toks[i + 1])}`)
        i += 2
      } else {
        const eqIdx = t.indexOf('=')
        if (eqIdx > 0) {
          out.extraFlags.push(`${t.slice(0, eqIdx)}=${shellQuote(t.slice(eqIdx + 1))}`)
        } else {
          out.extraFlags.push(shellQuote(t))
        }
        i++
      }
      continue
    }

    out.image = t
    out.cmdArgs = toks.slice(i + 1)
    break
  }

  return out
}

/* ==================== Compose YAML 解析与原位局部写回 ==================== */

function countIndent(line: string): number {
  let n = 0
  for (let i = 0; i < line.length; i++) {
    if (line[i] === ' ') n += 1
    else if (line[i] === '\t') n += 2
    else break
  }
  return n
}

export function isValidResolvedPortSpec(raw: string): boolean {
  const s = raw.trim()
  if (!s) return false
  if (/^\d+$/.test(s)) {
    const n = Number(s)
    return n >= 1 && n <= 65535
  }
  const rangeMatch = /^(\d+)-(\d+)$/.exec(s)
  if (rangeMatch) {
    const a = Number(rangeMatch[1])
    const b = Number(rangeMatch[2])
    return a >= 1 && b <= 65535 && a <= b
  }
  return false
}

export function stripYamlInlineComment(rawLine: string): string {
  let quote: '"' | "'" | null = null
  let braceDepth = 0
  for (let i = 0; i < rawLine.length; i++) {
    const ch = rawLine[i]
    if (quote === "'") {
      if (ch === "'" && i + 1 < rawLine.length && rawLine[i + 1] === "'") {
        i++
        continue
      }
      if (ch === "'") quote = null
      continue
    }
    if (quote === '"') {
      if (ch === '\\' && i + 1 < rawLine.length) {
        i++
        continue
      }
      if (ch === '"') quote = null
      continue
    }
    if (
      braceDepth === 0 &&
      (ch === '"' || ch === "'") &&
      (i === 0 || /[\s:\-[{,=]/.test(rawLine[i - 1]))
    ) {
      quote = ch
      continue
    }
    if (ch === '$' && i + 1 < rawLine.length && rawLine[i + 1] === '{') {
      braceDepth++
      i++
      continue
    }
    if (ch === '}' && braceDepth > 0) {
      braceDepth--
      continue
    }
    if (braceDepth === 0 && ch === '#' && (i === 0 || /\s/.test(rawLine[i - 1]))) {
      return rawLine.slice(0, i).trimEnd()
    }
  }
  return rawLine
}

export function unquoteYamlScalar(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ''
  if (trimmed[0] === '"' || trimmed[0] === "'") {
    const q = trimmed[0]
    let i = 1
    let inner = ''
    while (i < trimmed.length) {
      const ch = trimmed[i]
      if (q === '"' && ch === '\\' && i + 1 < trimmed.length) {
        const nx = trimmed[i + 1]
        if (nx === 'n') inner += '\n'
        else if (nx === 'r') inner += '\r'
        else if (nx === 't') inner += '\t'
        else inner += nx
        i += 2
        continue
      }
      if (q === "'" && ch === "'" && i + 1 < trimmed.length && trimmed[i + 1] === "'") {
        inner += "'"
        i += 2
        continue
      }
      if (ch === q) {
        const rest = trimmed.slice(i + 1).trim()
        if (rest === '' || rest.startsWith('#')) {
          return inner
        }
        break
      }
      inner += ch
      i++
    }
  }
  return stripYamlInlineComment(trimmed).trim()
}

function escapeComposeLiteralDollars(val: string, preserveTemplateExpr = false): string {
  if (!val || !val.includes('$')) return val
  if (preserveTemplateExpr) return val
  // 保留已转义的 $$ 以及合法的 ${VAR...} 模板引用，将裸字面量 $（如 bcrypt 哈希 $2a$12$...）转义为 $$
  let out = ''
  for (let i = 0; i < val.length; i++) {
    if (val[i] !== '$') {
      out += val[i]
      continue
    }
    if (i + 1 < val.length && val[i + 1] === '$') {
      out += '$$'
      i++
      continue
    }
    if (i + 1 < val.length && val[i + 1] === '{') {
      const closeIdx = findMatchingComposeBrace(val, i + 1)
      if (closeIdx > i + 2 && /^[A-Za-z_][A-Za-z0-9_]*/.test(val.slice(i + 2, closeIdx))) {
        out += val.slice(i, closeIdx + 1)
        i = closeIdx
        continue
      }
    }
    out += '$$'
  }
  return out
}

function escapeYamlDoubleQuoted(val: string): string {
  return val
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\r/g, '\\r')
    .replace(/\n/g, '\\n')
    .replace(/\t/g, '\\t')
}

function formatYamlScalar(val: string): string {
  if (val === '') return '""'
  if (
    /[:#{}[\],&*?|<>=!%@`"'\\\r\n\t]|^\s|\s$/.test(val) ||
    /^(true|false|null|~|yes|no|on|off|\d+(\.\d+)?)$/i.test(val) ||
    /^[-?](?:\s|$)|^(?:---|\.\.\.)$/.test(val)
  ) {
    return `"${escapeYamlDoubleQuoted(val)}"`
  }
  return val
}

interface ServiceBlockRange {
  name: string
  headerLine: number
  startLine: number
  endLine: number
  svcIndent: number
  propIndent: number
}

function locateComposeServiceBlocks(lines: string[]): ServiceBlockRange[] {
  let inServices = false
  let servicesIndent = -1
  let svcIndent = -1
  const blocks: ServiceBlockRange[] = []
  const keyRe = /^["']?([A-Za-z0-9._-]+)["']?\s*:(?:\s*(?:&[A-Za-z0-9._-]+\s*)?(?:\{\s*\}\s*)?(?:#.*)?)?$/

  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const ind = countIndent(lines[i])

    if (!inServices) {
      if (ind === 0 && /^services\s*:(?:\s*#.*)?$/.test(trimmed)) {
        inServices = true
        servicesIndent = ind
        svcIndent = -1
      }
      continue
    }

    if (ind <= servicesIndent) {
      if (blocks.length > 0 && blocks[blocks.length - 1].endLine < 0) {
        blocks[blocks.length - 1].endLine = i
      }
      inServices = false
      if (ind === 0 && /^services\s*:(?:\s*#.*)?$/.test(trimmed)) {
        inServices = true
        servicesIndent = ind
        svcIndent = -1
      }
      continue
    }

    const m = keyRe.exec(trimmed)
    if (m && (svcIndent < 0 || ind === svcIndent)) {
      if (svcIndent < 0) svcIndent = ind
      if (blocks.length > 0 && blocks[blocks.length - 1].endLine < 0) {
        blocks[blocks.length - 1].endLine = i
      }
      blocks.push({
        name: m[1],
        headerLine: i,
        startLine: i + 1,
        endLine: -1,
        svcIndent: ind,
        propIndent: ind + 2,
      })
    } else if (blocks.length > 0) {
      const cur = blocks[blocks.length - 1]
      if (cur.propIndent === cur.svcIndent + 2 && ind > cur.svcIndent) {
        // 记录真实首属性缩进
        if (cur.startLine === i || countIndent(lines[cur.startLine] ?? '') <= cur.svcIndent) {
          cur.propIndent = ind
        }
      }
    }
  }

  if (blocks.length > 0 && blocks[blocks.length - 1].endLine < 0) {
    blocks[blocks.length - 1].endLine = lines.length
  }

  for (const b of blocks) {
    for (let j = b.startLine; j < b.endLine; j++) {
      const t = lines[j].trim()
      if (!t || t.startsWith('#')) continue
      const ind = countIndent(lines[j])
      if (ind > b.svcIndent) {
        b.propIndent = ind
        break
      }
    }
  }

  return blocks
}

function parseYamlFlowList(rest: string): string[] | null {
  const clean = stripYamlInlineComment(rest).trim()
  if (!clean.startsWith('[') || !clean.endsWith(']')) return null
  const inner = clean.slice(1, -1).trim()
  if (!inner) return []
  const items: string[] = []
  let cur = ''
  let quote: '"' | "'" | null = null
  let depth = 0
  for (let i = 0; i < inner.length; i++) {
    const ch = inner[i]
    if (quote === "'") {
      cur += ch
      if (ch === "'" && i + 1 < inner.length && inner[i + 1] === "'") {
        cur += inner[++i]
      } else if (ch === "'") {
        quote = null
      }
      continue
    }
    if (quote === '"') {
      cur += ch
      if (ch === '\\' && i + 1 < inner.length) {
        cur += inner[++i]
      } else if (ch === '"') {
        quote = null
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      cur += ch
      continue
    }
    if (ch === '[' || ch === '{') {
      depth++
      cur += ch
      continue
    }
    if ((ch === ']' || ch === '}') && depth > 0) {
      depth--
      cur += ch
      continue
    }
    if (ch === ',' && depth === 0) {
      const item = unquoteYamlScalar(cur)
      if (item) items.push(item)
      cur = ''
      continue
    }
    cur += ch
  }
  const tail = unquoteYamlScalar(cur)
  if (tail) items.push(tail)
  return items
}

export function parseComposeServices(yamlContent: string): EditableServiceConfig[] {
  if (!yamlContent.trim()) return []
  const lines = yamlContent.split(/\r?\n/)
  const blocks = locateComposeServiceBlocks(lines)

  return blocks.map((b) => {
    const cfg: EditableServiceConfig = {
      name: b.name,
      image: '',
      networkMode: 'bridge',
      restartPolicy: '',
      user: '',
      privileged: false,
      capAdd: [],
      hostname: '',
      extraHosts: [],
      extraFlags: [],
      cmdArgs: [],
      envFiles: [],
      envStyle: 'list',
      envs: [],
      ports: [],
      volumes: [],
      devices: [],
    }

    let curProp = ''
    let propBaseIndent = b.propIndent
    let networksChildIndent = -1
    let curObjItem: Record<string, string> | null = null
    let curObjKind: 'ports' | 'volumes' | 'env_file' | null = null
    let curObjIndent = -1

    const pushEnvListItem = (item: string) => {
      const eq = item.indexOf('=')
      if (eq >= 0) {
        cfg.envs.push({ key: item.slice(0, eq).trim(), value: item.slice(eq + 1) })
      } else {
        const col = item.indexOf(':')
        if (col >= 0) {
          cfg.envs.push({
            key: item.slice(0, col).trim(),
            value: unquoteYamlScalar(item.slice(col + 1)),
          })
        } else if (item) {
          cfg.envs.push({ key: item, value: '', passthrough: true })
        }
      }
    }

    const flushCurObj = () => {
      if (!curObjItem || !curObjKind) return
      if (curObjKind === 'ports') {
        const target = (curObjItem.target ?? '').trim()
        const published = (curObjItem.published ?? '').trim()
        const hostIp = (curObjItem.host_ip ?? '').trim()
        const protocol = (curObjItem.protocol || 'tcp').trim().toLowerCase()
        if (published || target) {
          cfg.ports.push({
            ...(hostIp ? { hostIp } : {}),
            hostPort: published,
            containerPort: target || published,
            protocol,
          })
        }
      } else if (curObjKind === 'volumes') {
        const volType = (curObjItem.type ?? '').trim().toLowerCase()
        // NOTE: 可视化编辑器仅管理 bind/volume 挂载，长语法 tmpfs/npipe 等高级挂载可直接使用原始 YAML 文本模式编辑。
        if (volType === 'tmpfs' || volType === 'npipe') {
          curObjItem = null
          curObjKind = null
          curObjIndent = -1
          return
        }
        const src = (curObjItem.source ?? '').trim()
        const tgt = (curObjItem.target ?? '').trim()
        const ro =
          (curObjItem.read_only ?? '').toLowerCase() === 'true' ||
          (curObjItem.readonly ?? '').toLowerCase() === 'true'
        if (src || tgt) {
          cfg.volumes.push({
            hostPath: src,
            containerPath: tgt,
            mode: ro ? 'ro' : 'rw',
          })
        }
      } else if (curObjKind === 'env_file') {
        const p = (curObjItem.path ?? '').trim()
        if (p) cfg.envFiles = [...(cfg.envFiles ?? []), p]
      }
      curObjItem = null
      curObjKind = null
      curObjIndent = -1
    }

    for (let i = b.startLine; i < b.endLine; i++) {
      const raw = lines[i]
      const trimmed = raw.trim()
      if (!trimmed || trimmed.startsWith('#')) continue
      const ind = countIndent(raw)

      if (ind === b.propIndent && !trimmed.startsWith('-')) {
        flushCurObj()
        curProp = ''
        networksChildIndent = -1
        const colonIdx = trimmed.indexOf(':')
        if (colonIdx < 0) continue
        const key = trimmed.slice(0, colonIdx).trim()
        const rest = trimmed.slice(colonIdx + 1).trim()

        if (key === 'image' && rest) {
          cfg.image = unquoteYamlScalar(rest)
        } else if (key === 'container_name' && rest) {
          cfg.containerName = unquoteYamlScalar(rest)
        } else if (key === 'network_mode' && rest) {
          cfg.networkMode = normalizeNetMode(unquoteYamlScalar(rest))
          cfg.networkSource = 'network_mode'
        } else if (key === 'restart' && rest) {
          cfg.restartPolicy = normalizeRestart(unquoteYamlScalar(rest))
        } else if (key === 'user' && rest) {
          cfg.user = unquoteYamlScalar(rest)
        } else if (key === 'privileged' && rest) {
          cfg.privileged = unquoteYamlScalar(rest).toLowerCase() === 'true'
        } else if (key === 'hostname' && rest) {
          cfg.hostname = unquoteYamlScalar(rest)
        } else if (key === 'env_file') {
          if (rest && !rest.startsWith('#')) {
            const flow = parseYamlFlowList(rest)
            if (flow !== null) {
              cfg.envFiles = [...(cfg.envFiles ?? []), ...flow]
            } else {
              const singlePath = unquoteYamlScalar(rest)
              if (singlePath) cfg.envFiles = [singlePath]
            }
          } else {
            curProp = 'env_file'
            propBaseIndent = ind
          }
        } else if (
          key === 'environment' ||
          key === 'ports' ||
          key === 'volumes' ||
          key === 'devices' ||
          key === 'networks' ||
          key === 'cap_add'
        ) {
          if (!rest || rest.startsWith('#')) {
            curProp = key
            propBaseIndent = ind
          } else {
            const flow = parseYamlFlowList(rest)
            if (flow !== null) {
              if (key === 'environment') {
                cfg.envStyle = 'list'
                for (const item of flow) pushEnvListItem(item)
              } else if (key === 'ports') {
                for (const item of flow) cfg.ports.push(parsePortSpec(item))
              } else if (key === 'volumes') {
                for (const item of flow) cfg.volumes.push(parseVolumeSpec(item))
              } else if (key === 'devices') {
                for (const item of flow) cfg.devices.push(parseDeviceSpec(item))
              } else if (key === 'networks' && !cfg.networkSource && flow.length > 0) {
                cfg.networkMode = flow[0]
                cfg.networkSource = 'networks'
              } else if (key === 'cap_add') {
                cfg.capAdd.push(...flow)
              }
            }
          }
        }
        continue
      }

      if ((ind > propBaseIndent || (ind === propBaseIndent && trimmed.startsWith('-'))) && curProp) {
        if (curObjItem && ind > curObjIndent && !trimmed.startsWith('-')) {
          const col = trimmed.indexOf(':')
          if (col > 0) {
            const fk = unquoteYamlScalar(trimmed.slice(0, col))
            const fv = unquoteYamlScalar(trimmed.slice(col + 1))
            curObjItem[fk] = fv
          }
          continue
        }
        if (trimmed.startsWith('-')) {
          flushCurObj()
        }

        if (curProp === 'environment') {
          // NOTE: 轻量行解析仅处理单行键值对，含 YAML 多行块标量（| / >）的复杂环境变量请直接使用原始 YAML 文本模式编辑。
          if (trimmed.startsWith('-')) {
            cfg.envStyle = 'list'
            const item = unquoteYamlScalar(trimmed.replace(/^-\s*/, ''))
            pushEnvListItem(item)
          } else {
            const col = trimmed.indexOf(':')
            if (col > 0) {
              const k = unquoteYamlScalar(trimmed.slice(0, col))
              if (k === '<<') {
                // 跳过 YAML 锚点合并键（<<: *anchor），避免当作普通环境变量破坏锚点语法
                if (cfg.envs.length === 0) cfg.envStyle = 'map'
                continue
              }
              if (cfg.envs.length === 0) cfg.envStyle = 'map'
              const rawVal = stripYamlInlineComment(trimmed.slice(col + 1)).trim()
              if (rawVal === '' || rawVal === 'null' || rawVal === '~') {
                cfg.envs.push({ key: k, value: '', passthrough: true })
              } else {
                cfg.envs.push({ key: k, value: unquoteYamlScalar(rawVal) })
              }
            }
          }
        } else if (curProp === 'env_file') {
          if (trimmed.startsWith('-')) {
            const body = trimmed.replace(/^-\s*/, '').trim()
            const kvMatch = /^(path|required|format)\s*:(?:\s+(.*))?$/.exec(body)
            if (kvMatch) {
              curObjKind = 'env_file'
              curObjIndent = ind
              curObjItem = { [kvMatch[1]]: unquoteYamlScalar(kvMatch[2] ?? '') }
            } else {
              const item = unquoteYamlScalar(body)
              if (item) cfg.envFiles = [...(cfg.envFiles ?? []), item]
            }
          }
        } else if (curProp === 'ports') {
          if (trimmed.startsWith('-')) {
            const body = trimmed.replace(/^-\s*/, '').trim()
            const unq = unquoteYamlScalar(body)
            const kvMatch = /^(target|published|host_ip|protocol|mode|name|app_protocol)\s*:(?:\s+(.*))?$/.exec(body)
            if (kvMatch) {
              curObjKind = 'ports'
              curObjIndent = ind
              curObjItem = { [kvMatch[1]]: unquoteYamlScalar(kvMatch[2] ?? '') }
            } else if (unq) {
              cfg.ports.push(parsePortSpec(unq))
            }
          }
        } else if (curProp === 'volumes') {
          if (trimmed.startsWith('-')) {
            const body = trimmed.replace(/^-\s*/, '').trim()
            const unq = unquoteYamlScalar(body)
            const kvMatch = /^(type|source|target|read_only|readonly|bind|volume|tmpfs|consistency)\s*:(?:\s+(.*))?$/.exec(body)
            if (kvMatch) {
              curObjKind = 'volumes'
              curObjIndent = ind
              curObjItem = { [kvMatch[1]]: unquoteYamlScalar(kvMatch[2] ?? '') }
            } else if (unq) {
              cfg.volumes.push(parseVolumeSpec(unq))
            }
          }
        } else if (curProp === 'devices') {
          if (trimmed.startsWith('-')) {
            const item = unquoteYamlScalar(trimmed.replace(/^-\s*/, ''))
            if (item) cfg.devices.push(parseDeviceSpec(item))
          }
        } else if (curProp === 'networks' && !cfg.networkSource) {
          if (networksChildIndent < 0) networksChildIndent = ind
          if (ind === networksChildIndent) {
            if (trimmed.startsWith('-')) {
              const netName = unquoteYamlScalar(trimmed.replace(/^-\s*/, ''))
              if (netName) {
                cfg.networkMode = netName
                cfg.networkSource = 'networks'
              }
            } else {
              const cleanNet = stripYamlInlineComment(trimmed).trim()
              const col = cleanNet.indexOf(':')
              if (col > 0) {
                const netName = unquoteYamlScalar(cleanNet.slice(0, col))
                if (netName) {
                  cfg.networkMode = netName
                  cfg.networkSource = 'networks'
                }
              }
            }
          }
        } else if (curProp === 'cap_add') {
          if (trimmed.startsWith('-')) {
            const cap = unquoteYamlScalar(trimmed.replace(/^-\s*/, ''))
            if (cap) cfg.capAdd.push(cap)
          }
        }
      }
    }
    flushCurObj()

    return cfg
  })
}

interface PropRange {
  start: number
  end: number
}

function findServicePropRanges(
  lines: string[],
  block: ServiceBlockRange,
): Record<string, PropRange> {
  const map: Record<string, PropRange> = {}
  let curKey = ''
  let curStart = -1

  for (let i = block.startLine; i < block.endLine; i++) {
    const trimmed = lines[i].trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const ind = countIndent(lines[i])
    if (ind === block.propIndent && !trimmed.startsWith('-')) {
      if (curKey && curStart >= 0) {
        let end = i
        while (
          end > curStart &&
          (lines[end - 1].trim() === '' || lines[end - 1].trim().startsWith('#'))
        ) {
          end--
        }
        map[curKey] = { start: curStart, end }
      }
      const col = trimmed.indexOf(':')
      if (col > 0) {
        curKey = trimmed.slice(0, col).trim()
        curStart = i
      } else {
        curKey = ''
        curStart = -1
      }
    }
  }
  if (curKey && curStart >= 0) {
    let end = block.endLine
    while (
      end > curStart &&
      (lines[end - 1].trim() === '' || lines[end - 1].trim().startsWith('#'))
    ) {
      end--
    }
    map[curKey] = { start: curStart, end }
  }
  return map
}

function listTopLevelComposeNetworks(lines: string[]): Set<string> {
  const declared = new Set<string>()
  let topNetLine = -1
  let topNetEnd = lines.length
  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i]
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const ind = countIndent(raw)
    if (ind === 0) {
      if (topNetLine >= 0) {
        topNetEnd = i
        break
      }
      if (/^networks\s*:(?:\s*(?:#.*)?)?$/.test(trimmed)) {
        topNetLine = i
      }
    }
  }
  if (topNetLine < 0) return declared
  let netKeyIndent = -1
  for (let i = topNetLine + 1; i < topNetEnd; i++) {
    const raw = lines[i]
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const ind = countIndent(raw)
    if (ind > 0) {
      if (netKeyIndent < 0) netKeyIndent = ind
      if (ind === netKeyIndent) {
        const clean = stripYamlInlineComment(trimmed).trim()
        const col = clean.indexOf(':')
        if (col > 0) {
          const name = unquoteYamlScalar(clean.slice(0, col).trim())
          if (name) declared.add(name)
        }
      }
    }
  }
  return declared
}

function sameJson(a: unknown, b: unknown): boolean {
  return JSON.stringify(a) === JSON.stringify(b)
}

/** 将单个服务在表单中的改动原位局部写回 Compose YAML，保留未改动区块与注释 */
export function patchComposeServiceInYaml(
  yamlContent: string,
  svcName: string,
  next: EditableServiceConfig,
  opts?: { externalVolumes?: ReadonlySet<string> },
): string {
  const eol = yamlContent.includes('\r\n') ? '\r\n' : '\n'
  const lines = yamlContent.split(/\r?\n/)
  const blocks = locateComposeServiceBlocks(lines)
  const block = blocks.find((b) => b.name === svcName)
  if (!block) return yamlContent

  const currentParsed = parseComposeServices(yamlContent).find((s) => s.name === svcName)
  if (!currentParsed) return yamlContent

  const pad = ' '.repeat(block.propIndent)
  const itemPad = ' '.repeat(block.propIndent + 2)

  const applyKeyPatch = (workLines: string[], key: string, newLines: string[] | null) => {
    const curBlocks = locateComposeServiceBlocks(workLines)
    const b = curBlocks.find((x) => x.name === svcName)
    if (!b) return
    const ranges = findServicePropRanges(workLines, b)
    const r = ranges[key]
    if (r) {
      if (newLines === null || newLines.length === 0) {
        workLines.splice(r.start, r.end - r.start)
      } else {
        workLines.splice(r.start, r.end - r.start, ...newLines)
      }
    } else if (newLines && newLines.length > 0) {
      // 若服务头为内联空映射（如 `  app: {}` 或 `  app: &base {}`），插入子属性前剥离行尾 `{}`，避免生成非法 YAML
      const hdr = workLines[b.headerLine]
      if (hdr && /(:(?:\s*&[A-Za-z0-9._-]+)?)\s*\{\s*\}(\s*(?:#.*)?)$/.test(hdr)) {
        workLines[b.headerLine] = hdr.replace(/(:(?:\s*&[A-Za-z0-9._-]+)?)\s*\{\s*\}(\s*(?:#.*)?)$/, '$1$2')
      }
      let insertAt = b.endLine
      while (insertAt > b.startLine && workLines[insertAt - 1].trim() === '') {
        insertAt--
      }
      workLines.splice(insertAt, 0, ...newLines)
    }
  }

  const work = [...lines]

  if (next.image.trim() && next.image.trim() !== currentParsed.image.trim()) {
    applyKeyPatch(work, 'image', [`${pad}image: ${next.image.trim()}`])
  }

  const netModeChanged =
    normalizeNetMode(next.networkMode) !== normalizeNetMode(currentParsed.networkMode)
  const netSourceChanged =
    Boolean(next.networkSource) && next.networkSource !== currentParsed.networkSource
  if (netModeChanged || netSourceChanged) {
    const nm = normalizeNetMode(next.networkMode)
    const topNets = listTopLevelComposeNetworks(work)
    if (nm === 'bridge') {
      applyKeyPatch(work, 'network_mode', null)
      if (currentParsed.networkSource === 'networks') {
        applyKeyPatch(work, 'networks', null)
      }
    } else if (nm === 'host' || nm === 'none' || nm.startsWith('container:')) {
      if (currentParsed.networkSource === 'networks') {
        applyKeyPatch(work, 'networks', null)
      }
      applyKeyPatch(work, 'network_mode', [`${pad}network_mode: ${formatYamlScalar(nm)}`])
    } else if (
      topNets.has(nm) &&
      (next.networkSource === 'networks' ||
        (!next.networkSource && currentParsed.networkSource === 'networks') ||
        !next.networkSource)
    ) {
      applyKeyPatch(work, 'network_mode', null)
      applyKeyPatch(work, 'networks', [`${pad}networks:`, `${itemPad}- ${formatYamlScalar(nm)}`])
    } else {
      if (currentParsed.networkSource === 'networks') {
        applyKeyPatch(work, 'networks', null)
      }
      applyKeyPatch(work, 'network_mode', [`${pad}network_mode: ${formatYamlScalar(nm)}`])
    }
  }

  const nextEffRp = normalizeRestart(next.restartPolicy) || 'no'
  const curEffRp = normalizeRestart(currentParsed.restartPolicy) || 'no'
  if (nextEffRp !== curEffRp) {
    applyKeyPatch(work, 'restart', nextEffRp !== 'no' ? [`${pad}restart: ${nextEffRp}`] : null)
  }

  if (next.user.trim() !== currentParsed.user.trim()) {
    const u = next.user.trim()
    applyKeyPatch(work, 'user', u ? [`${pad}user: "${escapeYamlDoubleQuoted(u)}"`] : null)
  }

  if (Boolean(next.privileged) !== Boolean(currentParsed.privileged)) {
    applyKeyPatch(work, 'privileged', next.privileged ? [`${pad}privileged: true`] : null)
  }

  const nextNetMode = normalizeNetMode(next.networkMode)
  const curNetMode = normalizeNetMode(currentParsed.networkMode)
  const effNextPorts = nextNetMode === 'host' || nextNetMode === 'none' ? [] : next.ports
  const effCurPorts = curNetMode === 'host' || curNetMode === 'none' ? [] : currentParsed.ports
  if (
    !sameJson(effNextPorts, effCurPorts) ||
    ((nextNetMode === 'host' || nextNetMode === 'none') && currentParsed.ports.length > 0)
  ) {
    const validPorts = effNextPorts.filter((p) => Boolean(p.containerPort.trim()))
    if (validPorts.length === 0) {
      applyKeyPatch(work, 'ports', null)
    } else {
      const pLines = [`${pad}ports:`]
      for (const p of validPorts) {
        const hp = p.hostPort.trim()
        const cp = p.containerPort.trim()
        const ipPart = formatPortHostIpPrefix(p.hostIp)
        const proto = (p.protocol || 'tcp').toLowerCase()
        const protoPart = proto !== 'tcp' ? `/${proto}` : ''
        const spec = hp || ipPart ? `${ipPart}${hp}:${cp}${protoPart}` : `${cp}${protoPart}`
        pLines.push(`${itemPad}- "${escapeYamlDoubleQuoted(spec)}"`)
      }
      applyKeyPatch(work, 'ports', pLines)
    }
  }

  if (!sameJson(next.envFiles ?? [], currentParsed.envFiles ?? [])) {
    const validEnvFiles = (next.envFiles ?? []).map((p) => p.trim()).filter(Boolean)
    if (validEnvFiles.length === 0) {
      applyKeyPatch(work, 'env_file', null)
    } else {
      const efLines = [`${pad}env_file:`]
      for (const p of validEnvFiles) {
        efLines.push(`${itemPad}- ${formatYamlScalar(p)}`)
      }
      applyKeyPatch(work, 'env_file', efLines)
    }
  }

  if (!sameJson(next.envs, currentParsed.envs)) {
    const validEnvs = next.envs.filter((e) => Boolean(e.key.trim()))
    const useMap = (currentParsed.envStyle ?? next.envStyle) === 'map'
    const preservedEnvMergeLines: string[] = []
    if (useMap) {
      const curBlk = locateComposeServiceBlocks(work).find((x) => x.name === svcName)
      const envRange = curBlk ? findServicePropRanges(work, curBlk)['environment'] : undefined
      if (envRange) {
        for (let i = envRange.start + 1; i < envRange.end; i++) {
          if (/^\s*<<\s*:/.test(work[i])) {
            preservedEnvMergeLines.push(work[i])
          }
        }
      }
    }
    if (validEnvs.length === 0 && preservedEnvMergeLines.length === 0) {
      applyKeyPatch(work, 'environment', null)
    } else {
      const eLines = [`${pad}environment:`, ...preservedEnvMergeLines]
      const origEnvMap = new Map(currentParsed.envs.map((x) => [x.key.trim(), x.value]))
      for (const e of validEnvs) {
        const kTrim = e.key.trim()
        if (e.passthrough && e.value === '') {
          if (useMap) {
            eLines.push(`${itemPad}${kTrim}:`)
          } else {
            eLines.push(`${itemPad}- ${formatYamlScalar(kTrim)}`)
          }
          continue
        }
        const wasOrig = origEnvMap.get(kTrim) === e.value
        const safeVal = escapeComposeLiteralDollars(e.value, wasOrig)
        if (useMap) {
          eLines.push(`${itemPad}${kTrim}: ${formatYamlScalar(safeVal)}`)
        } else {
          const itemStr = `${kTrim}=${safeVal}`
          eLines.push(
            `${itemPad}- ${
              /[:#{}[\]\\\r\n\t]|^\s|\s$/.test(itemStr)
                ? `"${escapeYamlDoubleQuoted(itemStr)}"`
                : itemStr
            }`,
          )
        }
      }
      applyKeyPatch(work, 'environment', eLines)
    }
  }

  if (!sameJson(next.volumes, currentParsed.volumes)) {
    const validVols = next.volumes.filter((v) => Boolean(v.containerPath.trim()))
    if (validVols.length === 0) {
      applyKeyPatch(work, 'volumes', null)
    } else {
      const vLines = [`${pad}volumes:`]
      for (const v of validVols) {
        const hp = v.hostPath.trim()
        const cp = v.containerPath.trim()
        const modeSuffix = formatVolumeModeSuffix(v.mode)
      const spec = hp ? `${hp}:${cp}${modeSuffix}` : cp
      vLines.push(
        `${itemPad}- ${
          /[#{}[\]\s\\\r\n\t'"]/.test(spec) || (hp.includes('${') && hp.includes(':'))
            ? `"${escapeYamlDoubleQuoted(spec)}"`
            : spec
        }`,
      )
    }
    applyKeyPatch(work, 'volumes', vLines)
  }
  }

  if (!sameJson(next.devices, currentParsed.devices)) {
    const validDevs = next.devices.filter((d) => Boolean(d.hostPath.trim()))
    if (validDevs.length === 0) {
      applyKeyPatch(work, 'devices', null)
    } else {
      const dLines = [`${pad}devices:`]
      for (const d of validDevs) {
        dLines.push(`${itemPad}- "${escapeYamlDoubleQuoted(formatDeviceSpec(d))}"`)
      }
      applyKeyPatch(work, 'devices', dLines)
    }
  }

  syncTopLevelComposeNamedVolumes(work, opts?.externalVolumes)
  return work.join(eol)
}

function syncTopLevelComposeNamedVolumes(
  work: string[],
  externalVolumes?: ReadonlySet<string>,
): void {
  const allSvcs = parseComposeServices(work.join('\n'))
  const usedNamedVols: string[] = []
  const seen = new Set<string>()
  for (const s of allSvcs) {
    for (const v of s.volumes) {
      const hp = v.hostPath.trim()
      if (isNamedComposeVolume(hp) && !seen.has(hp)) {
        seen.add(hp)
        usedNamedVols.push(hp)
      }
    }
  }

  // 查找顶层 volumes: 区块（含 volumes: {} / volumes: null / volumes: ~ 流式空映射）
  let topVolLine = -1
  let topVolEnd = work.length
  let topVolInlineRest = ''
  for (let i = 0; i < work.length; i++) {
    const raw = work[i]
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const ind = countIndent(raw)
    if (ind === 0) {
      if (topVolLine >= 0) {
        topVolEnd = i
        break
      }
      const m = /^volumes\s*:(.*)$/.exec(trimmed)
      if (m) {
        const restClean = stripYamlInlineComment(m[1]).trim()
        if (restClean === '' || restClean === '{}' || restClean === 'null' || restClean === '~') {
          topVolLine = i
          topVolInlineRest = restClean
        }
      }
    }
  }

  const formatVolDeclLines = (pad: string, nv: string): string[] =>
    externalVolumes?.has(nv) ? [`${pad}${nv}:`, `${pad}  external: true`] : [`${pad}${nv}:`]

  if (topVolLine < 0) {
    if (usedNamedVols.length === 0) return
    while (work.length > 0 && work[work.length - 1].trim() === '') {
      work.pop()
    }
    work.push('', 'volumes:')
    for (const nv of usedNamedVols) {
      work.push(...formatVolDeclLines('  ', nv))
    }
    return
  }

  // 清理顶层 volumes: 中已不再被任何服务引用且无自定义子属性的空声明（防止逐键编辑卷名残留垃圾空键）
  const usedSet = new Set(usedNamedVols)
  let volKeyIndent = -1
  const declEntries: Array<{ name: string; lineIdx: number; hasChildrenOrValue: boolean }> = []
  for (let i = topVolLine + 1; i < topVolEnd; i++) {
    const raw = work[i]
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const ind = countIndent(raw)
    if (ind > 0) {
      if (volKeyIndent < 0) {
        volKeyIndent = ind
      }
      if (ind === volKeyIndent) {
        const clean = stripYamlInlineComment(trimmed).trim()
        const col = clean.indexOf(':')
        if (col > 0) {
          const name = unquoteYamlScalar(clean.slice(0, col).trim())
          const valRest = clean.slice(col + 1).trim()
          declEntries.push({
            name,
            lineIdx: i,
            hasChildrenOrValue: valRest !== '' && valRest !== '{}' && valRest !== 'null' && valRest !== '~',
          })
        }
      } else if (declEntries.length > 0 && ind > volKeyIndent) {
        declEntries[declEntries.length - 1].hasChildrenOrValue = true
      }
    }
  }

  const removeLineIndices: number[] = []
  for (const entry of declEntries) {
    if (!usedSet.has(entry.name) && !entry.hasChildrenOrValue) {
      removeLineIndices.push(entry.lineIdx)
    }
  }
  for (let i = removeLineIndices.length - 1; i >= 0; i--) {
    work.splice(removeLineIndices[i], 1)
    topVolEnd--
  }

  const remainingDeclared = new Set(
    declEntries
      .filter((e) => !removeLineIndices.includes(e.lineIdx))
      .map((e) => e.name),
  )

  const missing = usedNamedVols.filter((nv) => !remainingDeclared.has(nv))
  if (missing.length === 0) {
    // 若顶层 volumes: 块已完全为空且之前清理了条目，则移除空 volumes: 头部
    if (removeLineIndices.length > 0 && remainingDeclared.size === 0) {
      let hasAnyContent = false
      for (let i = topVolLine + 1; i < topVolEnd; i++) {
        if (work[i].trim() !== '') {
          hasAnyContent = true
          break
        }
      }
      if (!hasAnyContent) {
        const delStart = topVolLine > 0 && work[topVolLine - 1].trim() === '' ? topVolLine - 1 : topVolLine
        work.splice(delStart, topVolEnd - delStart)
      }
    }
    return
  }

  if (topVolInlineRest !== '') {
    work[topVolLine] = 'volumes:'
  }

  const childPad = ' '.repeat(volKeyIndent > 0 ? volKeyIndent : 2)
  let insertPos = topVolEnd
  while (insertPos > topVolLine + 1 && work[insertPos - 1].trim() === '') {
    insertPos--
  }
  const toInsert = missing.flatMap((nv) => formatVolDeclLines(childPad, nv))
  work.splice(insertPos, 0, ...toInsert)
}

/** 根据单容器结构化配置生成标准简洁的 compose.yaml */
export function buildComposeYamlFromConfig(
  serviceName: string,
  cfg: EditableServiceConfig,
  opts?: { externalVolumes?: ReadonlySet<string> },
): string {
  const svc = (serviceName || cfg.name || 'app').trim() || 'app'
  const lines: string[] = ['services:', `  ${svc}:`]
  if (cfg.image.trim()) {
    lines.push(`    image: ${cfg.image.trim()}`)
  }
  if (cfg.name.trim()) {
    lines.push(`    container_name: ${formatYamlScalar(cfg.name.trim())}`)
  }
  const net = normalizeNetMode(cfg.networkMode)
  if (net && net !== 'bridge') {
    lines.push(`    network_mode: ${formatYamlScalar(net)}`)
  }
  const rp = cfg.restartPolicy.trim() ? normalizeRestart(cfg.restartPolicy) : 'unless-stopped'
  if (rp && rp !== 'no') {
    lines.push(`    restart: ${rp}`)
  }
  if (cfg.user.trim()) {
    lines.push(`    user: "${escapeYamlDoubleQuoted(cfg.user.trim())}"`)
  }
  if (cfg.privileged) {
    lines.push('    privileged: true')
  }
  if (cfg.hostname.trim()) {
    lines.push(`    hostname: ${formatYamlScalar(cfg.hostname.trim())}`)
  }
  const validCaps = cfg.capAdd.map((c) => c.trim()).filter(Boolean)
  if (validCaps.length > 0) {
    lines.push('    cap_add:')
    for (const c of validCaps) lines.push(`      - ${c}`)
  }
  const validExtraHosts = cfg.extraHosts.map((h) => h.trim()).filter(Boolean)
  if (validExtraHosts.length > 0) {
    lines.push('    extra_hosts:')
    for (const h of validExtraHosts) {
      lines.push(`      - "${escapeYamlDoubleQuoted(h)}"`)
    }
  }
  if (cfg.cmdArgs.length > 0) {
    lines.push('    command:')
    for (const arg of cfg.cmdArgs) {
      lines.push(`      - ${formatYamlScalar(arg)}`)
    }
  }
  const validPorts =
    net === 'host' || net === 'none'
      ? []
      : cfg.ports.filter((p) => Boolean(p.containerPort.trim()))
  if (validPorts.length > 0) {
    lines.push('    ports:')
    for (const p of validPorts) {
      const hp = p.hostPort.trim()
      const cp = p.containerPort.trim()
      const ipPart = formatPortHostIpPrefix(p.hostIp)
      const proto = (p.protocol || 'tcp').toLowerCase()
      const protoPart = proto !== 'tcp' ? `/${proto}` : ''
      const spec = hp || ipPart ? `${ipPart}${hp}:${cp}${protoPart}` : `${cp}${protoPart}`
      lines.push(`      - "${escapeYamlDoubleQuoted(spec)}"`)
    }
  }
  const validEnvFiles = (cfg.envFiles ?? []).map((p) => p.trim()).filter(Boolean)
  if (validEnvFiles.length > 0) {
    lines.push('    env_file:')
    for (const p of validEnvFiles) {
      lines.push(`      - ${formatYamlScalar(p)}`)
    }
  }
  const validEnvs = cfg.envs.filter((e) => Boolean(e.key.trim()))
  if (validEnvs.length > 0) {
    lines.push('    environment:')
    for (const e of validEnvs) {
      const safeVal = escapeComposeLiteralDollars(e.value, false)
      const itemStr = `${e.key.trim()}=${safeVal}`
      lines.push(
        `      - ${
          /[:#{}[\]\\\r\n\t]|^\s|\s$/.test(itemStr)
            ? `"${escapeYamlDoubleQuoted(itemStr)}"`
            : itemStr
        }`,
      )
    }
  }
  const validVols = cfg.volumes.filter((v) => Boolean(v.containerPath.trim()))
  if (validVols.length > 0) {
    lines.push('    volumes:')
    for (const v of validVols) {
      const hp = v.hostPath.trim()
      const cp = v.containerPath.trim()
      const modeSuffix = formatVolumeModeSuffix(v.mode)
      const spec = hp ? `${hp}:${cp}${modeSuffix}` : cp
      lines.push(
        `      - ${
          /[#{}[\]\s\\\r\n\t'"]/.test(spec) || (hp.includes('${') && hp.includes(':'))
            ? `"${escapeYamlDoubleQuoted(spec)}"`
            : spec
        }`,
      )
    }
  }
  const validDevs = cfg.devices.filter((d) => d.hostPath.trim() || d.containerPath.trim())
  if (validDevs.length > 0) {
    lines.push('    devices:')
    for (const d of validDevs) {
      lines.push(`      - "${escapeYamlDoubleQuoted(formatDeviceSpec(d))}"`)
    }
  }

  // 将 docker run 额外参数（extraFlags）尽量无损映射为标准 Compose 字段，其余未映射参数保留为显式注释
  if (cfg.extraFlags.length > 0) {
    const scalarMap: Record<string, string> = {
      '--entrypoint': 'entrypoint',
      '--shm-size': 'shm_size',
      '--workdir': 'working_dir',
      '-w': 'working_dir',
      '--pid': 'pid',
      '--ipc': 'ipc',
      '--uts': 'uts',
      '--cgroupns': 'cgroup',
      '--runtime': 'runtime',
      '--stop-signal': 'stop_signal',
      '--stop-grace-period': 'stop_grace_period',
      '--platform': 'platform',
      '--pull': 'pull_policy',
      '--domainname': 'domainname',
      '--mac-address': 'mac_address',
      '--memory': 'mem_limit',
      '-m': 'mem_limit',
      '--memory-reservation': 'mem_reservation',
      '--cpus': 'cpus',
      '--pids-limit': 'pids_limit',
    }
    const listMap: Record<string, string> = {
      '--label': 'labels',
      '-l': 'labels',
      '--security-opt': 'security_opt',
      '--tmpfs': 'tmpfs',
      '--dns': 'dns',
      '--dns-search': 'dns_search',
      '--dns-opt': 'dns_opt',
      '--cap-drop': 'cap_drop',
      '--group-add': 'group_add',
      '--sysctl': 'sysctls',
      '--expose': 'expose',
    }
    const boolMap: Record<string, string> = {
      '--read-only': 'read_only',
      '--init': 'init',
      '--stdin-open': 'stdin_open',
      '--tty': 'tty',
    }
    const collectedLists = new Map<string, string[]>()
    const unmappedFlags: string[] = []
    let hasGpusAll = false

    for (const rawFlag of cfg.extraFlags) {
      const flagToks = tokenizeShell(rawFlag)
      if (flagToks.length === 0) continue
      let fName = flagToks[0]
      let fVal = flagToks.length > 1 ? flagToks.slice(1).join(' ') : ''
      const eqIdx = fName.indexOf('=')
      if (eqIdx > 0) {
        fVal = fName.slice(eqIdx + 1)
        fName = fName.slice(0, eqIdx)
      }
      if (fName === '--stop-timeout' && fVal) {
        lines.push(`    stop_grace_period: ${/^\d+$/.test(fVal) ? `${fVal}s` : formatYamlScalar(fVal)}`)
      } else if (fName === '--gpus' && (fVal.toLowerCase() === 'all' || fVal === '')) {
        hasGpusAll = true
      } else if (boolMap[fName]) {
        const boolVal = fVal ? fVal.toLowerCase() !== 'false' : true
        if (boolVal) lines.push(`    ${boolMap[fName]}: true`)
      } else if (scalarMap[fName] && fVal) {
        const composeKey = scalarMap[fName]
        const isBareNum =
          (composeKey === 'pids_limit' && /^-?\d+$/.test(fVal)) ||
          (composeKey === 'cpus' && /^\d+(?:\.\d+)?$/.test(fVal))
        lines.push(`    ${composeKey}: ${isBareNum ? fVal : formatYamlScalar(fVal)}`)
      } else if (listMap[fName] && fVal) {
        const composeKey = listMap[fName]
        const arr = collectedLists.get(composeKey) ?? []
        arr.push(fVal)
        collectedLists.set(composeKey, arr)
      } else {
        unmappedFlags.push(rawFlag.trim())
      }
    }

    for (const [composeKey, vals] of collectedLists.entries()) {
      lines.push(`    ${composeKey}:`)
      for (const v of vals) {
        lines.push(`      - ${formatYamlScalar(v)}`)
      }
    }
    if (hasGpusAll) {
      lines.push(
        '    deploy:',
        '      resources:',
        '        reservations:',
        '          devices:',
        '            - driver: nvidia',
        '              count: all',
        '              capabilities: [gpu]',
      )
    }
    if (unmappedFlags.length > 0) {
      lines.push(`    # docker run extra flags: ${unmappedFlags.join(' ')}`)
    }
  }

  syncTopLevelComposeNamedVolumes(lines, opts?.externalVolumes)
  return lines.join('\n') + '\n'
}

/* ==================== 三分类对比（改值 / 新增 / 缺少）与仅还原改值项 ==================== */

function portKey(p: ServicePortItem): string {
  const cp = p.containerPort.trim()
  if (!cp) return ''
  return `${cp}/${(p.protocol || 'tcp').toLowerCase()}`
}

export interface DiffConfigOptions {
  mode?: 'yaml' | 'cmd'
  origEnvMap?: Record<string, string>
  curEnvMap?: Record<string, string>
}

export function diffServiceConfig(
  origSvc: EditableServiceConfig | undefined,
  curSvc: EditableServiceConfig,
  labels: ConfigDiffI18n,
  opts?: DiffConfigOptions,
): ServiceConfigDiff {
  const out: ServiceConfigDiff = {
    runtime: [],
    envs: { changed: [], added: [], removed: [] },
    ports: { changed: [], added: [], removed: [] },
    volumes: { changed: [], added: [], removed: [] },
    devices: { changed: [], added: [], removed: [] },
  }
  if (!origSvc) return out

  const svcName = curSvc.name
  const isYaml = opts?.mode === 'yaml'
  const origEnvMap = opts?.origEnvMap ?? {}
  const curEnvMap = opts?.curEnvMap ?? {}
  const resolveVal = (raw: string, map: Record<string, string>) =>
    isYaml && raw.includes('$') ? expandComposeValue(raw, map).value : raw

  const origNet = normalizeNetMode(origSvc.networkMode)
  const curNet = normalizeNetMode(curSvc.networkMode)
  if (origNet !== curNet) {
    out.runtime.push({
      serviceName: svcName,
      kind: 'net',
      label: labels.diffNetLabel,
      from: curNet,
      to: origNet,
    })
  }

  const origRp = normalizeRestart(origSvc.restartPolicy) || 'no'
  const curRp = normalizeRestart(curSvc.restartPolicy) || 'no'
  if (origRp !== curRp) {
    out.runtime.push({
      serviceName: svcName,
      kind: 'restart',
      label: labels.diffRestartLabel,
      from: curRp,
      to: origRp,
    })
  }

  const origUser = origSvc.user.trim()
  const curUser = curSvc.user.trim()
  if (origUser !== curUser) {
    out.runtime.push({
      serviceName: svcName,
      kind: 'user',
      label: labels.diffUserLabel,
      from: curUser || labels.diffUserDefault,
      to: origUser || labels.diffUserDefault,
    })
  }

  if (Boolean(origSvc.privileged) !== Boolean(curSvc.privileged)) {
    out.runtime.push({
      serviceName: svcName,
      kind: 'priv',
      label: labels.diffPrivLabel,
      from: curSvc.privileged ? labels.diffPrivOn : labels.diffPrivOff,
      to: origSvc.privileged ? labels.diffPrivOn : labels.diffPrivOff,
    })
  }

  // 环境变量
  for (const ce of curSvc.envs) {
    const k = ce.key.trim()
    if (!k) continue
    const oe = origSvc.envs.find((x) => x.key.trim() === k)
    if (!oe) {
      out.envs.added.push(`${labels.diffEnvPrefix}${k}=${resolveVal(ce.value, curEnvMap)}`)
    } else {
      const curResolved = resolveVal(ce.value, curEnvMap)
      const origResolved = resolveVal(oe.value, origEnvMap)
      if (
        origResolved !== curResolved ||
        oe.value !== ce.value ||
        Boolean(oe.passthrough) !== Boolean(ce.passthrough)
      ) {
        out.envs.changed.push({
          serviceName: svcName,
          kind: 'env',
          itemKey: k,
          label: `${labels.diffEnvPrefix}${k}`,
          from: curResolved || labels.emptyVal,
          to: origResolved || labels.emptyVal,
        })
      }
    }
  }
  for (const oe of origSvc.envs) {
    const k = oe.key.trim()
    if (k && !curSvc.envs.some((x) => x.key.trim() === k)) {
      out.envs.removed.push(`${labels.diffEnvPrefix}${k}=${resolveVal(oe.value, origEnvMap)}`)
    }
  }

  // 端口映射
  const fmtPortEndpoint = (p: ServicePortItem, map: Record<string, string>) => {
    const hp = resolveVal(p.hostPort.trim(), map).trim()
    const ip = resolveVal(p.hostIp?.trim() ?? '', map).trim()
    return ip ? `${ip}:${hp}` : hp
  }
  for (const cp of curSvc.ports) {
    const pk = portKey(cp)
    if (!pk) continue
    const op = origSvc.ports.find((x) => portKey(x) === pk)
    if (!op) {
      out.ports.added.push(
        `${labels.diffPortPrefix}${fmtPortEndpoint(cp, curEnvMap)}→${cp.containerPort}`,
      )
    } else {
      const curEnd = fmtPortEndpoint(cp, curEnvMap)
      const origEnd = fmtPortEndpoint(op, origEnvMap)
      if (
        origEnd !== curEnd ||
        op.hostPort.trim() !== cp.hostPort.trim() ||
        (op.hostIp ?? '').trim() !== (cp.hostIp ?? '').trim()
      ) {
        out.ports.changed.push({
          serviceName: svcName,
          kind: 'port',
          itemKey: pk,
          label: `${labels.diffPortPrefix}${cp.containerPort}`,
          from: curEnd || labels.emptyVal,
          to: origEnd || labels.emptyVal,
        })
      }
    }
  }
  for (const op of origSvc.ports) {
    const pk = portKey(op)
    if (pk && !curSvc.ports.some((x) => portKey(x) === pk)) {
      out.ports.removed.push(
        `${labels.diffPortPrefix}${fmtPortEndpoint(op, origEnvMap)}→${op.containerPort}`,
      )
    }
  }

  // 目录挂载
  for (const cv of curSvc.volumes) {
    const target = cv.containerPath.trim()
    if (!target) continue
    const ov = origSvc.volumes.find((x) => x.containerPath.trim() === target)
    const curRawHp = cv.hostPath.trim()
    const curDispHp = resolveVal(curRawHp, curEnvMap)
    if (!ov) {
      out.volumes.added.push(`${labels.diffVolPrefix}${curDispHp}→${target}`)
    } else {
      const origRawHp = ov.hostPath.trim()
      const origDispHp = resolveVal(origRawHp, origEnvMap)
      const ovModeSuffix = formatVolumeModeSuffix(ov.mode)
      const cvModeSuffix = formatVolumeModeSuffix(cv.mode)
      const modeChanged = ovModeSuffix !== cvModeSuffix
      if (origRawHp !== curRawHp || origDispHp !== curDispHp || modeChanged) {
        const fmtVolVal = (hp: string, suffix: string) => {
          const cleanHp = hp.trim()
          if (!modeChanged) return cleanHp || labels.emptyVal
          return `${cleanHp || labels.emptyVal}${suffix || ':rw'}`
        }
        out.volumes.changed.push({
          serviceName: svcName,
          kind: 'vol',
          itemKey: target,
          label: `${labels.diffVolPrefix}${target}`,
          from: fmtVolVal(curDispHp, cvModeSuffix),
          to: fmtVolVal(origDispHp, ovModeSuffix),
        })
      }
    }
  }
  for (const ov of origSvc.volumes) {
    const target = ov.containerPath.trim()
    if (target && !curSvc.volumes.some((x) => x.containerPath.trim() === target)) {
      const origDispHp = resolveVal(ov.hostPath.trim(), origEnvMap)
      out.volumes.removed.push(`${labels.diffVolPrefix}${origDispHp}→${target}`)
    }
  }

  // 硬件直通
  const normDevPerm = (perm?: string) => (perm?.trim() || 'rwm')
  for (const cd of curSvc.devices) {
    const target = (cd.containerPath || cd.hostPath).trim()
    if (!target) continue
    const od = origSvc.devices.find((x) => (x.containerPath || x.hostPath).trim() === target)
    if (!od) {
      out.devices.added.push(`${labels.diffDevPrefix}${cd.hostPath}→${target}`)
    } else {
      const origPerm = normDevPerm(od.permissions)
      const curPerm = normDevPerm(cd.permissions)
      const permChanged = origPerm !== curPerm
      if (od.hostPath.trim() !== cd.hostPath.trim() || permChanged) {
        out.devices.changed.push({
          serviceName: svcName,
          kind: 'dev',
          itemKey: target,
          label: `${labels.diffDevPrefix}${target}`,
          from: permChanged
            ? `${cd.hostPath.trim() || labels.emptyVal}:${curPerm}`
            : cd.hostPath.trim() || labels.emptyVal,
          to: permChanged
            ? `${od.hostPath.trim()}:${origPerm}`
            : od.hostPath.trim(),
        })
      }
    }
  }
  for (const od of origSvc.devices) {
    const target = (od.containerPath || od.hostPath).trim()
    if (target && !curSvc.devices.some((x) => (x.containerPath || x.hostPath).trim() === target)) {
      out.devices.removed.push(`${labels.diffDevPrefix}${od.hostPath}→${target}`)
    }
  }

  return out
}

export function diffConfigLists(
  origList: EditableServiceConfig[],
  curList: EditableServiceConfig[],
  labels: ConfigDiffI18n,
  opts?: DiffConfigOptions,
): ConfigDiffSummary {
  const byService: Record<string, ServiceConfigDiff> = {}
  const changed: DiffChangedItem[] = []
  const added: string[] = []
  const removed: string[] = []
  const multi = curList.length > 1 || origList.length > 1

  for (let i = 0; i < curList.length; i++) {
    const cs = curList[i]
    const os =
      origList.find((o) => o.name === cs.name) ?? (origList.length === 1 && curList.length === 1 ? origList[0] : undefined)
    const d = diffServiceConfig(os, cs, labels, opts)
    byService[cs.name] = d
    const prefix = multi ? `[${cs.name}] ` : ''
    for (const it of [
      ...d.runtime,
      ...d.envs.changed,
      ...d.ports.changed,
      ...d.volumes.changed,
      ...d.devices.changed,
    ]) {
      changed.push({ ...it, label: `${prefix}${it.label}` })
    }
    for (const s of [...d.envs.added, ...d.ports.added, ...d.volumes.added, ...d.devices.added]) {
      added.push(`${prefix}${s}`)
    }
    for (const s of [
      ...d.envs.removed,
      ...d.ports.removed,
      ...d.volumes.removed,
      ...d.devices.removed,
    ]) {
      removed.push(`${prefix}${s}`)
    }
  }

  return { byService, changed, added, removed }
}

/** 严格仅恢复【同名但值被改动】的项，保留镜像版本号，不删新增项、也不找回缺失项 */
export function restoreServiceChangedValues(
  origSvc: EditableServiceConfig,
  curSvc: EditableServiceConfig,
  section?: 'runtime' | 'envs' | 'ports' | 'volumes' | 'devices',
): EditableServiceConfig {
  const next = cloneEditableConfig(curSvc)

  if (!section || section === 'runtime') {
    next.networkMode = origSvc.networkMode
    next.networkSource = origSvc.networkSource
    next.restartPolicy = origSvc.restartPolicy
    next.user = origSvc.user
    next.privileged = origSvc.privileged
  }

  if (!section || section === 'envs') {
    next.envs = next.envs.map((ce) => {
      const k = ce.key.trim()
      if (!k) return ce
      const oe = origSvc.envs.find((x) => x.key.trim() === k)
      return oe && (oe.value !== ce.value || Boolean(oe.passthrough) !== Boolean(ce.passthrough))
        ? { ...ce, value: oe.value, passthrough: oe.passthrough }
        : ce
    })
  }

  if (!section || section === 'ports') {
    next.ports = next.ports.map((cp) => {
      const pk = portKey(cp)
      if (!pk) return cp
      const op = origSvc.ports.find((x) => portKey(x) === pk)
      if (!op) return cp
      if (
        op.hostPort.trim() !== cp.hostPort.trim() ||
        (op.hostIp ?? '').trim() !== (cp.hostIp ?? '').trim()
      ) {
        const restored: ServicePortItem = { ...cp, hostPort: op.hostPort }
        if (op.hostIp && op.hostIp.trim() !== '') {
          restored.hostIp = op.hostIp
        } else {
          delete restored.hostIp
        }
        return restored
      }
      return cp
    })
  }

  if (!section || section === 'volumes') {
    next.volumes = next.volumes.map((cv) => {
      const target = cv.containerPath.trim()
      if (!target) return cv
      const ov = origSvc.volumes.find((x) => x.containerPath.trim() === target)
      return ov &&
        (ov.hostPath.trim() !== cv.hostPath.trim() ||
          formatVolumeModeSuffix(ov.mode) !== formatVolumeModeSuffix(cv.mode))
        ? { ...cv, hostPath: ov.hostPath, mode: ov.mode || 'rw' }
        : cv
    })
  }

  if (!section || section === 'devices') {
    next.devices = next.devices.map((cd) => {
      const target = (cd.containerPath || cd.hostPath).trim()
      if (!target) return cd
      const od = origSvc.devices.find((x) => (x.containerPath || x.hostPath).trim() === target)
      if (!od) return cd
      const origPerm = od.permissions?.trim() || 'rwm'
      const curPerm = cd.permissions?.trim() || 'rwm'
      if (od.hostPath.trim() !== cd.hostPath.trim() || origPerm !== curPerm) {
        const restored: ServiceDeviceItem = { ...cd, hostPath: od.hostPath }
        if (od.permissions && od.permissions.trim() !== '') {
          restored.permissions = od.permissions
        } else {
          delete restored.permissions
        }
        return restored
      }
      return cd
    })
  }

  return next
}

/** 同步还原在 Compose 环境变量或端口中通过单变量 ${VAR} 绑定的 .env 值 */
export function restoreDotEnvBoundVars(
  origSvc: EditableServiceConfig,
  curSvc: EditableServiceConfig,
  origEnvMap: Record<string, string>,
  curEnvText: string,
  section?: 'runtime' | 'envs' | 'ports' | 'volumes' | 'devices',
): string {
  const varsToRestore = new Set<string>()
  if (!section || section === 'envs') {
    for (const ce of curSvc.envs) {
      const k = ce.key.trim()
      if (!k) continue
      const oe = origSvc.envs.find((x) => x.key.trim() === k)
      if (!oe) continue
      const bound = extractSingleVarBinding(oe.value) ?? extractSingleVarBinding(ce.value)
      if (bound) varsToRestore.add(bound.name)
    }
  }
  if (!section || section === 'ports') {
    for (const cp of curSvc.ports) {
      const pk = portKey(cp)
      if (!pk) continue
      const op = origSvc.ports.find((x) => portKey(x) === pk)
      if (!op) continue
      const hpBound = extractSingleVarBinding(op.hostPort) ?? extractSingleVarBinding(cp.hostPort)
      if (hpBound) varsToRestore.add(hpBound.name)
      const ipBound =
        extractSingleVarBinding(op.hostIp ?? '') ?? extractSingleVarBinding(cp.hostIp ?? '')
      if (ipBound) varsToRestore.add(ipBound.name)
    }
  }
  if (!section || section === 'volumes') {
    for (const cv of curSvc.volumes) {
      const target = cv.containerPath.trim()
      if (!target) continue
      const ov = origSvc.volumes.find((x) => x.containerPath.trim() === target)
      if (!ov) continue
      const bound = extractSingleVarBinding(ov.hostPath) ?? extractSingleVarBinding(cv.hostPath)
      if (bound) varsToRestore.add(bound.name)
    }
  }
  if (varsToRestore.size === 0) return curEnvText
  const curEnvMap = parseDotEnvText(curEnvText)
  let nextEnvText = curEnvText
  for (const name of varsToRestore) {
    const hasOrig = Object.prototype.hasOwnProperty.call(origEnvMap, name)
    const origVal = hasOrig ? origEnvMap[name] : ''
    const hasCur = Object.prototype.hasOwnProperty.call(curEnvMap, name)
    const curVal = hasCur ? curEnvMap[name] : ''
    if (hasOrig !== hasCur || origVal !== curVal) {
      nextEnvText = hasOrig
        ? mergeDotEnvText(nextEnvText, { [name]: origVal })
        : removeDotEnvKey(nextEnvText, name)
    }
  }
  return nextEnvText
}

/* ==================== .env 解析合并、Compose 变量插值与智能项目名推导 ==================== */

export function isSensitiveVarName(key: string): boolean {
  const u = key.trim().toUpperCase()
  if (!u) return false
  const kws = [
    'PASSWORD',
    'PASSWD',
    'PWD',
    'SECRET',
    'TOKEN',
    'API_KEY',
    'APIKEY',
    'PRIVATE_KEY',
    'ENCRYPTION_KEY',
    'ACCESS_KEY',
    'CREDENTIAL',
    'DATABASE_URL',
    'REDIS_URL',
    'DSN',
  ]
  if (kws.some((kw) => u.includes(kw))) return true
  return u.endsWith('_KEY')
}

export function generateRandomHexSecret(varName = ''): string {
  const u = varName.trim().toUpperCase()
  const byteLen =
    u.includes('PASSWORD') || u.includes('PASSWD') || u.endsWith('PWD') ? 16 : 32
  const arr = new Uint8Array(byteLen)
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    crypto.getRandomValues(arr)
  } else {
    for (let i = 0; i < byteLen; i++) arr[i] = Math.floor(Math.random() * 256)
  }
  return Array.from(arr, (b) => b.toString(16).padStart(2, '0')).join('')
}

function parseSingleDotEnvVal(raw: string): string {
  let s = raw.replace(/^[ \t]+/, '')
  if (!s) return ''
  if (s.startsWith("'")) {
    const end = s.indexOf("'", 1)
    return end >= 0 ? s.slice(1, end) : s.slice(1)
  }
  if (s.startsWith('"')) {
    let out = ''
    for (let i = 1; i < s.length; i++) {
      const ch = s[i]
      if (ch === '\\' && i + 1 < s.length) {
        i++
        const nx = s[i]
        if (nx === 'n') out += '\n'
        else if (nx === 'r') out += '\r'
        else if (nx === 't') out += '\t'
        else if (nx === '"' || nx === '\\' || nx === '$') out += nx
        else out += '\\' + nx
        continue
      }
      if (ch === '"') return out
      out += ch
    }
    return out
  }
  for (let i = 0; i < s.length; i++) {
    if (s[i] === '#' && (i === 0 || s[i - 1] === ' ' || s[i - 1] === '\t')) {
      s = s.slice(0, i)
      break
    }
  }
  return s.replace(/[ \t]+$/, '')
}

export function parseDotEnvText(raw: string): Record<string, string> {
  const out: Record<string, string> = {}
  if (!raw) return out
  const clean = raw.replace(/^\uFEFF/, '')
  for (const rawLine of clean.split(/\r?\n/)) {
    let trimmed = rawLine.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    if (trimmed.startsWith('export ') || trimmed.startsWith('export\t')) {
      trimmed = trimmed.slice(6).trim()
    }
    const eq = trimmed.indexOf('=')
    if (eq <= 0) continue
    const k = trimmed.slice(0, eq).trim()
    if (!k) continue
    out[k] = parseSingleDotEnvVal(trimmed.slice(eq + 1))
  }
  return out
}

export function formatDotEnvValue(val: string): string {
  if (!val) return ''
  if (!/[ \t#"'$\\\r\n]/.test(val)) return val
  if (!/['\r\n]/.test(val)) return `'${val}'`
  return `"${val
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\$/g, '\\$')
    .replace(/\n/g, '\\n')
    .replace(/\r/g, '\\r')
    .replace(/\t/g, '\\t')}"`
}

export function mergeDotEnvText(existing: string, updates: Record<string, string>): string {
  const keys = Object.keys(updates).filter((k) => k.trim() !== '')
  if (keys.length === 0) return existing
  const clean = existing.replace(/^\uFEFF/, '').replace(/\r\n/g, '\n')
  const lines = clean.trim() ? clean.replace(/\n$/, '').split('\n') : []
  const applied = new Set<string>()

  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    let prefix = ''
    let work = trimmed
    if (work.startsWith('export ') || work.startsWith('export\t')) {
      prefix = 'export '
      work = work.slice(6).trim()
    }
    const eq = work.indexOf('=')
    if (eq <= 0) continue
    const k = work.slice(0, eq).trim()
    if (Object.prototype.hasOwnProperty.call(updates, k)) {
      lines[i] = `${prefix}${k}=${formatDotEnvValue(updates[k])}`
      applied.add(k)
    }
  }

  for (const k of keys) {
    if (!applied.has(k)) {
      lines.push(`${k}=${formatDotEnvValue(updates[k])}`)
    }
  }
  return lines.length > 0 ? `${lines.join('\n')}\n` : ''
}

export function removeDotEnvKey(existing: string, targetKey: string): string {
  const kTarget = targetKey.trim()
  if (!existing || !kTarget) return existing
  const clean = existing.replace(/^\uFEFF/, '').replace(/\r\n/g, '\n')
  const lines = clean.replace(/\n$/, '').split('\n')
  const kept = lines.filter((line) => {
    let trimmed = line.trim()
    if (!trimmed || trimmed.startsWith('#')) return true
    if (trimmed.startsWith('export ') || trimmed.startsWith('export\t')) {
      trimmed = trimmed.slice(6).trim()
    }
    const eq = trimmed.indexOf('=')
    if (eq <= 0) return true
    return trimmed.slice(0, eq).trim() !== kTarget
  })
  return kept.some((l) => l.trim() !== '') ? `${kept.join('\n')}\n` : ''
}

function findMatchingComposeBrace(s: string, openIdx: number): number {
  let depth = 0
  for (let i = openIdx; i < s.length; i++) {
    if (s[i] === '$' && i + 1 < s.length && s[i + 1] === '{') {
      depth++
      i++
      continue
    }
    if (s[i] === '{' && i === openIdx) {
      depth++
      continue
    }
    if (s[i] === '}') {
      depth--
      if (depth === 0) return i
    }
  }
  return -1
}

function parseBracedComposeExpr(
  inner: string,
): { name: string; op: string; arg: string } | null {
  const m = /^([A-Za-z_][A-Za-z0-9_]*)(.*)$/s.exec(inner)
  if (!m) return null
  const name = m[1]
  const rest = m[2]
  if (rest === '') return { name, op: '', arg: '' }
  for (const op of [':-', '-', ':?', '?', ':+', '+']) {
    if (rest.startsWith(op)) {
      return { name, op, arg: rest.slice(op.length) }
    }
  }
  return null
}

/**
 * 若字段模板由单个 ${VAR...} 控制（如 "${MYSQL_HOST_PORT:-3306}" 或 "${ENCRYPTION_KEY:?提示}"），
 * 返回该变量绑定信息，以便可视化修改直接写入 .env 而不破坏 compose.yaml 原始引用。
 */
export function extractSingleVarBinding(
  expr: string,
): { name: string; op: string; arg: string } | null {
  const s = expr.trim()
  if (!s.startsWith('${') || !s.endsWith('}')) return null
  if (findMatchingComposeBrace(s, 1) !== s.length - 1) return null
  const parsed = parseBracedComposeExpr(s.slice(2, -1))
  if (!parsed || parsed.op === ':+' || parsed.op === '+') return null
  return parsed
}

export function expandComposeValue(
  input: string,
  envMap: Record<string, string>,
): {
  value: string
  missingRequired: { name: string; hint: string }[]
  unresolvedVars: string[]
} {
  if (!input || !input.includes('$')) {
    return { value: input, missingRequired: [], unresolvedVars: [] }
  }
  const missingRequired: { name: string; hint: string }[] = []
  const seenMissing = new Set<string>()
  const unresolvedVars: string[] = []
  const seenUnres = new Set<string>()

  const addMissing = (name: string, hint: string) => {
    if (!seenMissing.has(name)) {
      seenMissing.add(name)
      missingRequired.push({ name, hint: hint.trim() })
    }
  }
  const addUnres = (name: string) => {
    if (!seenUnres.has(name)) {
      seenUnres.add(name)
      unresolvedVars.push(name)
    }
  }

  const evalStr = (s: string): string => {
    let out = ''
    let i = 0
    while (i < s.length) {
      if (s[i] !== '$') {
        out += s[i++]
        continue
      }
      if (i + 1 >= s.length) {
        out += '$'
        i++
        continue
      }
      const nx = s[i + 1]
      if (nx === '$') {
        out += '$'
        i += 2
        continue
      }
      if (nx === '{') {
        const end = findMatchingComposeBrace(s, i + 1)
        if (end < 0) {
          out += s[i++]
          continue
        }
        const parsed = parseBracedComposeExpr(s.slice(i + 2, end))
        if (!parsed) {
          out += s.slice(i, end + 1)
          i = end + 1
          continue
        }
        const isSet = Object.prototype.hasOwnProperty.call(envMap, parsed.name)
        const val = isSet ? envMap[parsed.name] : ''
        switch (parsed.op) {
          case ':-':
            out += isSet && val !== '' ? val : evalStr(parsed.arg)
            break
          case '-':
            out += isSet ? val : evalStr(parsed.arg)
            break
          case ':?':
            if (isSet && val !== '') out += val
            else addMissing(parsed.name, evalStr(parsed.arg))
            break
          case '?':
            if (isSet) out += val
            else addMissing(parsed.name, evalStr(parsed.arg))
            break
          case ':+':
            out += isSet && val !== '' ? evalStr(parsed.arg) : ''
            break
          case '+':
            out += isSet ? evalStr(parsed.arg) : ''
            break
          default:
            if (!isSet) addUnres(parsed.name)
            out += val
            break
        }
        i = end + 1
        continue
      }
      if (/[A-Za-z_]/.test(nx)) {
        let j = i + 2
        while (j < s.length && /[A-Za-z0-9_]/.test(s[j])) j++
        const name = s.slice(i + 1, j)
        if (!Object.prototype.hasOwnProperty.call(envMap, name)) {
          addUnres(name)
        }
        out += envMap[name] ?? ''
        i = j
        continue
      }
      out += '$'
      i++
    }
    return out
  }

  const value = evalStr(input)
  return { value, missingRequired, unresolvedVars }
}

/**
 * 扫描 Compose YAML 中引用的全部项目级变量（${VAR} / ${VAR:-def} / ${VAR:?hint} / $VAR），
 * 自动归并默认值、必填报错提示、敏感标记与引用该变量的服务列表。
 */
export function scanComposeTemplateVars(yamlContent: string): ComposeTemplateVarInfo[] {
  if (!yamlContent || !yamlContent.includes('$')) return []
  const lines = yamlContent.split(/\r?\n/)
  const blocks = locateComposeServiceBlocks(lines)
  const map = new Map<string, ComposeTemplateVarInfo>()

  const recordVar = (
    name: string,
    op: string,
    arg: string,
    svcName: string,
  ) => {
    let info = map.get(name)
    if (!info) {
      info = {
        name,
        required: false,
        defaultValue: '',
        requiredHint: '',
        sensitive: isSensitiveVarName(name),
        usedByServices: [],
      }
      map.set(name, info)
    }
    if (svcName && !info.usedByServices.includes(svcName)) {
      info.usedByServices.push(svcName)
    }
    if (op === ':?' || op === '?') {
      info.required = true
      if (arg.trim() && !info.requiredHint) {
        info.requiredHint = arg.trim()
      }
    } else if ((op === ':-' || op === '-') && info.defaultValue === '' && arg !== '') {
      info.defaultValue = arg
    }
  }

  const scanStr = (s: string, svcName: string) => {
    let i = 0
    while (i < s.length) {
      if (s[i] !== '$') {
        i++
        continue
      }
      if (i + 1 >= s.length) break
      const nx = s[i + 1]
      if (nx === '$') {
        i += 2
        continue
      }
      if (nx === '{') {
        const end = findMatchingComposeBrace(s, i + 1)
        if (end < 0) {
          i++
          continue
        }
        const parsed = parseBracedComposeExpr(s.slice(i + 2, end))
        if (parsed) {
          recordVar(parsed.name, parsed.op, parsed.arg, svcName)
          if (parsed.op !== ':?' && parsed.op !== '?' && parsed.arg.includes('$')) {
            scanStr(parsed.arg, svcName)
          }
        }
        i = end + 1
        continue
      }
      if (/[A-Za-z_]/.test(nx)) {
        let j = i + 2
        while (j < s.length && /[A-Za-z0-9_]/.test(s[j])) j++
        recordVar(s.slice(i + 1, j), '', '', svcName)
        i = j
        continue
      }
      i++
    }
  }

  for (let lineIdx = 0; lineIdx < lines.length; lineIdx++) {
    const raw = lines[lineIdx]
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#') || !trimmed.includes('$')) continue
    // 剥离行尾不在引号和 ${...} 内的注释，保留带引号键名与引号内 # 字符
    const cleanLine = stripYamlInlineComment(trimmed)
    const blk = blocks.find((b) => lineIdx >= b.startLine && lineIdx < b.endLine)
    scanStr(cleanLine, blk?.name ?? '')
  }

  return Array.from(map.values())
}

export function resolveComposeServiceImages(
  yamlContent: string,
  envMap: Record<string, string>,
): string[] {
  const svcs = parseComposeServices(yamlContent)
  const out: string[] = []
  const seen = new Set<string>()
  for (const s of svcs) {
    if (!s.image.trim()) continue
    const resolved = expandComposeValue(s.image.trim(), envMap).value.trim()
    if (
      resolved &&
      !resolved.includes('$') &&
      !resolved.endsWith(':') &&
      !resolved.startsWith(':') &&
      !seen.has(resolved)
    ) {
      seen.add(resolved)
      out.push(resolved)
    }
  }
  return out
}

const INFRA_SERVICE_TOKENS = new Set([
  'db',
  'database',
  'mysql',
  'mariadb',
  'percona',
  'postgres',
  'postgresql',
  'postgis',
  'pgvector',
  'redis',
  'valkey',
  'keydb',
  'dragonfly',
  'memcached',
  'mongo',
  'mongodb',
  'etcd',
  'rabbitmq',
  'kafka',
  'zookeeper',
  'nats',
  'mosquitto',
  'emqx',
  'minio',
  'clickhouse',
  'influxdb',
  'elasticsearch',
  'opensearch',
  'meilisearch',
  'qdrant',
  'milvus',
  'traefik',
  'caddy',
  'watchtower',
  'cloudflared',
  'init',
  'migration',
  'migrate',
])

const GENERIC_SERVICE_NAMES = new Set([
  'app',
  'web',
  'server',
  'backend',
  'api',
  'frontend',
  'main',
  'service',
  'worker',
  'docker',
  'container',
])

function extractCleanLeafFromImage(imageRef: string): string {
  const clean = imageRef.trim().split('@')[0]
  if (!clean) return ''
  const lastSlash = clean.lastIndexOf('/')
  const colonIdx = clean.indexOf(':', lastSlash + 1)
  const repo = (colonIdx > 0 ? clean.slice(0, colonIdx) : clean)
    .replace(/^(?:docker\.io|index\.docker\.io|ghcr\.io|lscr\.io|quay\.io|gcr\.io|mcr\.microsoft\.com)\//i, '')
    .replace(/^library\//i, '')
  const segs = repo.split('/').filter(Boolean)
  let cand = segs[segs.length - 1] || ''
  if (segs.length >= 2 && GENERIC_SERVICE_NAMES.has(cand.toLowerCase())) {
    const parent = segs[segs.length - 2]
    if (parent && !['linuxserver', 'bitnami', 'official'].includes(parent.toLowerCase())) {
      cand = parent
    }
  }
  return cand
    .replace(/[^a-zA-Z0-9_.-]+/g, '-')
    .replace(/^[^a-zA-Z0-9]+/, '')
    .replace(/-+/g, '-')
}

function isInfraComposeService(svc: EditableServiceConfig, resolvedImage: string): boolean {
  const sLow = svc.name.trim().toLowerCase()
  if (INFRA_SERVICE_TOKENS.has(sLow)) return true
  if ([...INFRA_SERVICE_TOKENS].some((tok) => sLow === `${tok}s` || sLow.endsWith(`-${tok}`) || sLow.endsWith(`_${tok}`))) {
    // 仅当镜像本身也是基础设施镜像时判定为纯依赖组件
    const imgLeaf = extractCleanLeafFromImage(resolvedImage).toLowerCase()
    if (INFRA_SERVICE_TOKENS.has(imgLeaf)) return true
  }
  const imgLeaf = extractCleanLeafFromImage(resolvedImage).toLowerCase()
  return INFRA_SERVICE_TOKENS.has(imgLeaf)
}

/**
 * 智能推导多服务 Compose 项目的默认名称：
 * 1. 优先取 Compose 顶层显式声明的 name: 字段；
 * 2. 否则跳过 db / mysql / redis / postgres 等基础依赖组件，优先从主业务服务的镜像仓库名（展开变量默认值后）提取，避免生成 db / redis 等冲突名称。
 */
export function deriveComposeProjectName(
  yamlContent: string,
  envMap: Record<string, string> = {},
): string {
  const lines = yamlContent.split(/\r?\n/)
  for (const raw of lines) {
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    if (countIndent(raw) === 0 && /^name\s*:/.test(trimmed)) {
      const val = unquoteYamlScalar(trimmed.replace(/^name\s*:/, ''))
      const resolved = expandComposeValue(val, envMap).value.trim()
      const sanitized = resolved
        .replace(/[^a-zA-Z0-9_.-]+/g, '-')
        .replace(/^[^a-zA-Z0-9]+/, '')
        .replace(/-+/g, '-')
      if (sanitized) return sanitized
    }
  }

  const svcs = parseComposeServices(yamlContent)
  if (svcs.length === 0) return 'my-app'

  const withResolved = svcs.map((svc) => ({
    svc,
    resolvedImg: expandComposeValue(svc.image, envMap).value.trim(),
  }))

  const primary =
    withResolved.find((item) => !isInfraComposeService(item.svc, item.resolvedImg)) ??
    withResolved[0]

  const fromImg = !primary.resolvedImg.includes('$')
    ? extractCleanLeafFromImage(primary.resolvedImg)
    : ''
  if (fromImg) {
    return fromImg
  }
  const sName = primary.svc.name.trim()
  if (sName && !GENERIC_SERVICE_NAMES.has(sName.toLowerCase())) {
    return sName
      .replace(/[^a-zA-Z0-9_.-]+/g, '-')
      .replace(/^[^a-zA-Z0-9]+/, '')
      .replace(/-+/g, '-')
  }
  return fromImg || sName || 'my-app'
}

export function parseRegistryInputRef(raw: string): {
  domain: string
  segments: string[]
  sampleImage: string
} {
  let s = raw.trim()
  s = s.replace(/^(?:sudo\s+)?docker\s+pull\s+/i, '').trim()
  s = s.replace(/^["']|["']$/g, '').trim()
  const hadHTTPPrefix = /^https?:\/\//i.test(s)
  s = s.replace(/^https?:\/\//i, '').trim()
  const sampleCand = s.replace(/\/+\*?$/, '')
  let refSuffix = ':latest'
  const candAtIdx = sampleCand.indexOf('@')
  if (candAtIdx >= 0) {
    const dig = sampleCand.slice(candAtIdx).trim()
    if (dig.length > 1) refSuffix = dig
  } else {
    const lastSlashCand = sampleCand.lastIndexOf('/')
    const lastColonCand = sampleCand.lastIndexOf(':')
    if (lastColonCand > lastSlashCand && lastColonCand >= 0) {
      const tag = sampleCand.slice(lastColonCand + 1).trim()
      if (tag && tag !== '*') refSuffix = `:${tag}`
    }
  }

  const atIdx = s.indexOf('@')
  if (atIdx >= 0) s = s.slice(0, atIdx)
  s = s.replace(/\/+\*$/, '').replace(/\/+$/, '').trim()
  if (!s) return { domain: '', segments: [], sampleImage: '' }

  const firstSlash = s.indexOf('/')
  if (firstSlash < 0) {
    if (s.startsWith('[')) {
      return { domain: s.toLowerCase(), segments: [], sampleImage: '' }
    }
    const colonIdx = s.indexOf(':')
    if (colonIdx > 0) {
      const hostPart = s.slice(0, colonIdx).trim()
      const restPart = s.slice(colonIdx + 1).trim()
      const isHostWithPort =
        (hadHTTPPrefix || hostPart.includes('.') || hostPart.toLowerCase() === 'localhost') &&
        /^\d+$/.test(restPart)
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
    if (!dom.includes('.') && !dom.includes(':') && dom !== 'localhost') {
      return {
        domain: 'docker.io',
        segments: ['library', dom],
        sampleImage: `docker.io/library/${dom}:latest`,
      }
    }
    if (
      dom === 'index.docker.io' ||
      dom === 'registry-1.docker.io' ||
      dom === 'registry.hub.docker.com'
    ) {
      dom = 'docker.io'
    }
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
    if (
      domain === 'index.docker.io' ||
      domain === 'registry-1.docker.io' ||
      domain === 'registry.hub.docker.com'
    ) {
      domain = 'docker.io'
    }
  }

  const lastSlash = rest.lastIndexOf('/')
  const colonIdx = rest.lastIndexOf(':')
  if (colonIdx > lastSlash) {
    rest = rest.slice(0, colonIdx)
  }

  let segments = rest
    .split('/')
    .map((x) => x.trim().toLowerCase())
    .filter((x) => x !== '' && x !== '*')
  if (
    segments.length === 1 &&
    (segments[0] === 'v1' || segments[0] === 'v2') &&
    (hadHTTPPrefix || domain === 'docker.io')
  ) {
    segments = []
  }

  const sampleImage =
    segments.length >= 2 ? `${domain}/${segments.join('/')}${refSuffix}` : ''

  return { domain, segments, sampleImage }
}

export function formatCredentialScopeDisplay(scope: string): string {
  const { domain, segments } = parseRegistryInputRef(scope)
  if (!domain) return scope
  if (segments.length === 0) return `${domain}/*`
  if (segments.length === 1) return `${domain}/${segments[0]}/*`
  return `${domain}/${segments.join('/')}`
}

export function classifyCredentialScopeKind(
  scope: string,
): 'registry' | 'namespace' | 'repository' {
  const { segments } = parseRegistryInputRef(scope)
  if (segments.length === 0) return 'registry'
  if (segments.length === 1) return 'namespace'
  return 'repository'
}
