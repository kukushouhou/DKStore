import type {
  AppCardItem,
  AppRuntimeTree,
  ContainerRuntimeStat,
  LocalMeta,
  ReminderPolicyMode,
  ServiceItem,
  ServicePortItem,
} from '../api/client'

export const USER_TAG_COLORS = ['blue', 'cyan', 'purple', 'geekblue', 'magenta', 'orange'] as const

export function pickUserTagColor(tag: string) {
  let h = 0
  for (let i = 0; i < tag.length; i++) {
    h = (h * 31 + tag.charCodeAt(i)) | 0
  }
  return USER_TAG_COLORS[Math.abs(h) % USER_TAG_COLORS.length]
}

export function effectiveHostAddress(hostAddress?: string): string {
  const trimmed = (hostAddress || '').trim()
  if (trimmed) return trimmed
  if (typeof window !== 'undefined' && window.location.hostname) {
    return window.location.hostname
  }
  return 'localhost'
}

function formatUrlHost(host: string): string {
  const clean = host.trim().replace(/^\[|\]$/g, '')
  if (clean.includes(':')) {
    return `[${clean}]`
  }
  return clean
}

export function defaultSchemeForPort(
  hostPort: string,
  containerPort?: string,
): 'http' | 'https' {
  if (hostPort === '443' || hostPort === '8443' || containerPort === '443') {
    return 'https'
  }
  return 'http'
}

function normalizeCustomUrl(raw?: string): string | null {
  const u = (raw || '').trim()
  if (!u) return null
  if (/^https?:\/\//i.test(u)) return u
  return `http://${u}`
}

const NON_WEB_PORT_SET = new Set<number>([
  21, 22, 25, 53, 110, 139, 143, 389, 445, 465, 554, 587, 636, 993, 995, 1433, 1521, 1883, 1935,
  2181, 2379, 2380, 3306, 3389, 3478, 5432, 5672, 6379, 6881, 8554, 8883, 9042, 9092, 11211,
  22000, 25565, 27017, 33060, 51413,
])

function isLoopbackHostIp(ip?: string): boolean {
  const s = (ip || '').trim().replace(/^\[|\]$/g, '').toLowerCase()
  return s === '127.0.0.1' || s === '::1' || s === 'localhost'
}

function filterUsableWebPorts(ports?: ServicePortItem[]): ServicePortItem[] {
  if (!ports || ports.length === 0) return []
  return ports.filter((p) => {
    if (p.protocol && p.protocol.toLowerCase() !== 'tcp') return false
    if (isLoopbackHostIp(p.hostIp)) return false
    const hp = Number.parseInt((p.hostPort || '').trim(), 10)
    if (!Number.isFinite(hp) || hp <= 0 || hp > 65535) return false
    const cp = Number.parseInt((p.containerPort || '').trim(), 10)
    if (NON_WEB_PORT_SET.has(hp) || (Number.isFinite(cp) && NON_WEB_PORT_SET.has(cp))) {
      return false
    }
    return true
  })
}

const STATEFUL_OR_BG_NAME_RE =
  /^(db|database|mysql|mariadb|postgres|postgresql|redis|valkey|mongo|mongodb|memcached|etcd|zookeeper|mosquitto|mqtt|kafka|nats|worker|celery|beat|sidekiq|cron|scheduler|migrate|migration|init)([-_]\d+)?$/i

interface CustomUrlInheritCandidate {
  name: string
  service?: string
  image?: string
  state?: string
  ports?: ServicePortItem[]
  meta?: LocalMeta
  isStateful?: boolean
  isDatabase?: boolean
  roleKind?: string
}

function isStatefulOrBackgroundItem(item: CustomUrlInheritCandidate): boolean {
  if (
    item.isStateful ||
    item.isDatabase ||
    item.roleKind === 'database' ||
    item.roleKind === 'mq' ||
    item.roleKind === 'middleware'
  ) {
    return true
  }
  const svc = (item.service || item.name || '').trim()
  if (STATEFUL_OR_BG_NAME_RE.test(svc)) return true
  const imgRepo = ((item.image || '').split('@')[0].split(':')[0].split('/').pop() || '').trim()
  if (STATEFUL_OR_BG_NAME_RE.test(imgRepo)) return true
  return false
}

function shouldChildInheritProjectCustomUrl(
  projectName: string,
  projectMeta: LocalMeta | undefined,
  target: CustomUrlInheritCandidate,
  siblings: CustomUrlInheritCandidate[],
): string | null {
  if (projectMeta?.accessMode !== 'custom') return null
  const cu = normalizeCustomUrl(projectMeta.customUrl)
  if (!cu) return null
  if (target.state && target.state !== 'running') return null
  if (target.meta?.accessMode === 'none' || target.meta?.accessMode === 'custom') return null
  if (filterUsableWebPorts(target.ports).length > 0) return null
  if (isStatefulOrBackgroundItem(target)) return null

  const eligible = siblings.filter(
    (s) =>
      s.meta?.accessMode !== 'none' &&
      filterUsableWebPorts(s.ports).length === 0 &&
      !isStatefulOrBackgroundItem(s),
  )
  if (eligible.length <= 1) return cu

  // 若存在多个无端口映射的非数据库服务，仅允许明确的主前端/主应用服务继承项目自定义地址
  const projLow = projectName.trim().toLowerCase()
  const isPrimary = (s: CustomUrlInheritCandidate) => {
    const sn = (s.service || s.name || '').trim().toLowerCase()
    return (
      sn === projLow ||
      sn === 'web' ||
      sn === 'frontend' ||
      sn === 'ui' ||
      sn === 'app' ||
      sn === 'server'
    )
  }
  const primaries = eligible.filter(isPrimary)
  if (primaries.length === 1 && primaries[0] === target) {
    return cu
  }
  return null
}

function isUsableSpecificHostIp(ip?: string): boolean {
  const s = (ip || '').trim().replace(/^\[|\]$/g, '')
  if (!s || s === '0.0.0.0' || s === '::' || s === '*' || isLoopbackHostIp(s)) {
    return false
  }
  return true
}

export function buildPortUrl(
  hostAddress: string | undefined,
  port: ServicePortItem,
  schemeOverride?: string,
): string {
  const host = isUsableSpecificHostIp(port.hostIp)
    ? port.hostIp!.trim()
    : effectiveHostAddress(hostAddress)
  const scheme =
    schemeOverride === 'http' || schemeOverride === 'https'
      ? schemeOverride
      : defaultSchemeForPort(port.hostPort, port.containerPort)
  return `${scheme}://${formatUrlHost(host)}:${port.hostPort}`
}

export function resolveContainerUrl(
  hostAddress: string | undefined,
  c: { state?: string; ports?: ServicePortItem[]; meta?: LocalMeta },
): string | null {
  const mode = c.meta?.accessMode || 'auto'
  if (mode === 'none') return null
  if (mode === 'custom') return normalizeCustomUrl(c.meta?.customUrl)
  if (c.state && c.state !== 'running') return null
  const ports = filterUsableWebPorts(c.ports)
  if (ports.length === 0) return null
  const picked =
    (c.meta?.fixedPort ? ports.find((p) => p.hostPort === c.meta?.fixedPort) : undefined) ??
    ports[0]
  return buildPortUrl(hostAddress, picked, c.meta?.scheme)
}

export function resolveTreeChildContainerUrl(
  tree: AppRuntimeTree,
  c: ContainerRuntimeStat,
): string | null {
  const direct = resolveContainerUrl(tree.hostAddress, c)
  if (direct) return direct
  return shouldChildInheritProjectCustomUrl(tree.name, tree.meta, c, tree.containers)
}

export interface PortCandidate {
  port: ServicePortItem
  ownerName: string
}

function collectPortCandidates(
  items: {
    name: string
    state?: string
    ports?: ServicePortItem[]
    meta?: LocalMeta
  }[],
  requireRunning: boolean,
): PortCandidate[] {
  const seen = new Set<string>()
  const out: PortCandidate[] = []
  for (const it of items) {
    if (it.meta?.accessMode === 'none') continue
    if (requireRunning && it.state && it.state !== 'running') continue
    for (const p of filterUsableWebPorts(it.ports)) {
      if (!p.hostPort || seen.has(p.hostPort)) continue
      seen.add(p.hostPort)
      out.push({ port: p, ownerName: it.name })
    }
  }
  return out
}

export function resolveTreeAccessUrl(tree: AppRuntimeTree): string | null {
  if (tree.containers.length === 1) {
    const c = tree.containers[0]
    const mergedMeta = tree.meta ?? c.meta
    return resolveContainerUrl(tree.hostAddress, {
      state: c.state,
      ports: c.ports,
      meta: mergedMeta,
    })
  }
  const mode = tree.meta?.accessMode || 'auto'
  if (mode === 'none') return null
  if (mode === 'custom') return normalizeCustomUrl(tree.meta?.customUrl)

  const candidates = collectPortCandidates(tree.containers, true)
  if (tree.meta?.fixedPort) {
    const matched = candidates.find((c) => c.port.hostPort === tree.meta?.fixedPort)
    if (matched) {
      return buildPortUrl(tree.hostAddress, matched.port, tree.meta.scheme)
    }
  }
  for (const c of tree.containers) {
    if (c.state === 'running' && c.meta?.accessMode === 'custom') {
      const cu = normalizeCustomUrl(c.meta.customUrl)
      if (cu) return cu
    }
  }
  if (candidates.length === 0) return null
  return buildPortUrl(tree.hostAddress, candidates[0].port, tree.meta?.scheme)
}

export function resolveHomeCardUrl(app: AppCardItem): string | null {
  const pool = app.allServices?.length ? app.allServices : app.services
  const totalCount = app.totalServiceCount ?? pool.length
  const isSplitSingleSvc = totalCount > 1 && app.services.length === 1

  if (isSplitSingleSvc) {
    const svc = app.services[0]
    if (svc.meta?.accessMode === 'none') return null
    if (svc.meta?.accessMode === 'custom') return normalizeCustomUrl(svc.meta.customUrl)
    const usableSvcPorts = filterUsableWebPorts(svc.ports)
    if (usableSvcPorts.length > 0) {
      if (!svc.meta?.accessMode) {
        if (app.meta?.accessMode === 'none') return null
        if (app.meta?.accessMode === 'custom') {
          const cu = normalizeCustomUrl(app.meta.customUrl)
          if (cu) return cu
        }
      }
      return resolveContainerUrl(app.hostAddress, {
        state: svc.state,
        ports: usableSvcPorts,
        meta: svc.meta ?? app.meta,
      })
    }
    const rawProjName = app.projectName || app.appName || app.name
    return shouldChildInheritProjectCustomUrl(rawProjName, app.meta, svc, pool)
  }

  const mode = app.meta?.accessMode || 'auto'
  if (mode === 'none') return null
  if (mode === 'custom') return normalizeCustomUrl(app.meta?.customUrl)

  const candidates = collectPortCandidates(pool, true)
  if (app.meta?.fixedPort) {
    const matched = candidates.find((c) => c.port.hostPort === app.meta?.fixedPort)
    if (matched) {
      return buildPortUrl(app.hostAddress, matched.port, app.meta.scheme)
    }
  }
  for (const s of pool) {
    if ((!s.state || s.state === 'running') && s.meta?.accessMode === 'custom') {
      const cu = normalizeCustomUrl(s.meta.customUrl)
      if (cu) return cu
    }
  }
  if (candidates.length === 0) return null
  return buildPortUrl(app.hostAddress, candidates[0].port, app.meta?.scheme)
}

export function getHomeCardDisplayInfo(
  app: AppCardItem,
  projectSubPrefix: string,
  servicesCountTpl: string,
): { title: string; subtitle: string; tags: string[] } {
  const pool = app.allServices?.length ? app.allServices : app.services
  const totalCount = app.totalServiceCount ?? pool.length
  const isMulti = totalCount >= 2
  const isSplitSingleSvc = isMulti && app.services.length === 1
  const rawProjName = app.projectName || app.appName || app.name

  const projAlias = (app.meta?.alias || '').trim()
  const svc = isSplitSingleSvc ? app.services[0] : null
  const svcAlias = (svc?.meta?.alias || '').trim()

  let title = app.name
  const subParts: string[] = [app.hostName]

  if (!isMulti) {
    if (projAlias) {
      title = projAlias
      if (projAlias !== app.name) subParts.push(app.name)
    }
  } else if (isSplitSingleSvc && svc) {
    if (svcAlias) {
      title = svcAlias
      subParts.push(`${projectSubPrefix}${projAlias || rawProjName} (${svc.name})`)
    } else if (projAlias) {
      title = app.name !== rawProjName ? `${projAlias} · ${app.name}` : projAlias
      subParts.push(`${projectSubPrefix}${rawProjName}`)
    } else if (rawProjName) {
      subParts.push(`${projectSubPrefix}${rawProjName}`)
    } else {
      subParts.push(servicesCountTpl.replace('{count}', String(totalCount)))
    }
  } else {
    if (projAlias) {
      title = projAlias
      if (projAlias !== rawProjName) subParts.push(rawProjName)
    }
    subParts.push(servicesCountTpl.replace('{count}', String(totalCount)))
  }

  const tagSet = new Set<string>()
  for (const t of app.meta?.tags ?? []) {
    if (t.trim()) tagSet.add(t.trim())
  }
  if (isSplitSingleSvc && svc?.meta?.tags) {
    for (const t of svc.meta.tags) {
      if (t.trim()) tagSet.add(t.trim())
    }
  }
  return {
    title,
    subtitle: subParts.join(' · '),
    tags: Array.from(tagSet),
  }
}

export interface MetaScopeOption {
  scopeId: string
  targetKey: string
  label: string
  rawName: string
  iconUrl?: string
  isProject: boolean
  ports: PortCandidate[]
  initialMeta?: LocalMeta
  serviceKey?: string
  currentVersion?: string
  canEditPolicy?: boolean
  initialPolicyMode?: ReminderPolicyMode
  initialPolicyPrefix?: string
}

export interface MetaModalContext {
  hostId: string
  hostName: string
  hostAddress?: string
  defaultScopeId: string
  scopes: MetaScopeOption[]
}

function resolveServicePolicyMode(
  policyMode?: ReminderPolicyMode,
  ignoreMode?: string,
  ignorePrefix?: string,
): ReminderPolicyMode {
  if (policyMode === 'forever' || ignoreMode === 'forever') return 'forever'
  if (policyMode === 'prefix' || ignoreMode === 'prefix' || Boolean(ignorePrefix)) return 'prefix'
  return 'all'
}

export function buildMetaContextFromTree(
  tree: AppRuntimeTree,
  targetContainer?: ContainerRuntimeStat,
  wholeProjectLabel = '整个项目',
): MetaModalContext {
  const isVendor = tree.source === 'vendor_managed'
  const isMulti = tree.containers.length > 1
  if (!isMulti) {
    const c = tree.containers[0]
    const ports: PortCandidate[] = filterUsableWebPorts(c?.ports).map((p) => ({
      port: p,
      ownerName: c.name,
    }))
    const svcKey = c?.serviceKey || ''
    const canEdit = Boolean(svcKey && !isVendor && !c?.uncomparable)
    return {
      hostId: tree.hostId,
      hostName: tree.hostName,
      hostAddress: tree.hostAddress,
      defaultScopeId: 'project',
      scopes: [
        {
          scopeId: 'project',
          targetKey: tree.key,
          label: tree.name,
          rawName: tree.name,
          iconUrl: tree.iconUrl || c?.iconUrl,
          isProject: false,
          ports,
          initialMeta: tree.meta ?? c?.meta,
          serviceKey: svcKey,
          currentVersion: c?.currentVersion,
          canEditPolicy: canEdit,
          initialPolicyMode: c?.policyMode ?? 'all',
          initialPolicyPrefix: c?.policyPrefix ?? '',
        },
      ],
    }
  }

  const projPorts = collectPortCandidates(tree.containers, false)
  const childScopes: MetaScopeOption[] = tree.containers.map((c) => {
    const mKey = c.metaKey || `${tree.key}/ctr/${c.name}`
    const svcKey = c.serviceKey || ''
    const canEdit = Boolean(svcKey && !isVendor && !c.uncomparable)
    return {
      scopeId: mKey,
      targetKey: mKey,
      label: c.service || c.name,
      rawName: c.name,
      iconUrl: c.iconUrl,
      isProject: false,
      ports: filterUsableWebPorts(c.ports).map((p) => ({ port: p, ownerName: c.name })),
      initialMeta: c.meta,
      serviceKey: svcKey,
      currentVersion: c.currentVersion,
      canEditPolicy: canEdit,
      initialPolicyMode: c.policyMode ?? 'all',
      initialPolicyPrefix: c.policyPrefix ?? '',
    }
  })

  const scopes: MetaScopeOption[] = [
    {
      scopeId: 'project',
      targetKey: tree.key,
      label: wholeProjectLabel,
      rawName: tree.name,
      iconUrl: tree.iconUrl,
      isProject: true,
      ports: projPorts,
      initialMeta: tree.meta,
      canEditPolicy: childScopes.some((sc) => Boolean(sc.canEditPolicy)),
    },
    ...childScopes,
  ]

  let defaultScopeId = 'project'
  if (targetContainer) {
    const tKey = targetContainer.metaKey || `${tree.key}/ctr/${targetContainer.name}`
    if (scopes.some((s) => s.scopeId === tKey)) {
      defaultScopeId = tKey
    }
  }

  return {
    hostId: tree.hostId,
    hostName: tree.hostName,
    hostAddress: tree.hostAddress,
    defaultScopeId,
    scopes,
  }
}

export function buildMetaContextFromCard(
  app: AppCardItem,
  wholeProjectLabel = '整个项目',
): MetaModalContext {
  const isVendor = app.source === 'vendor_managed'
  const pool: ServiceItem[] = app.allServices?.length ? app.allServices : app.services
  const totalCount = app.totalServiceCount ?? pool.length
  const isMulti = totalCount >= 2 && pool.length >= 2
  const rawProjName = app.projectName || app.appName || app.name

  if (!isMulti) {
    const s = pool[0]
    const canEdit = Boolean(s?.key && !isVendor && s.kind !== 'uncomparable')
    const pMode = resolveServicePolicyMode(
      s?.policyMode ?? app.policyMode,
      s?.ignoreMode ?? app.ignoreMode,
      s?.ignorePrefix ?? app.ignorePrefix,
    )
    return {
      hostId: app.hostId,
      hostName: app.hostName,
      hostAddress: app.hostAddress,
      defaultScopeId: 'project',
      scopes: [
        {
          scopeId: 'project',
          targetKey: app.key,
          label: rawProjName,
          rawName: rawProjName,
          iconUrl: app.iconUrl || s?.iconUrl,
          isProject: false,
          ports: filterUsableWebPorts(s?.ports).map((p) => ({ port: p, ownerName: s.name })),
          initialMeta: app.meta ?? s?.meta,
          serviceKey: s?.key,
          currentVersion: s?.currentVersion || app.summaryCurrent,
          canEditPolicy: canEdit,
          initialPolicyMode: pMode,
          initialPolicyPrefix: s?.ignorePrefix ?? app.ignorePrefix ?? '',
        },
      ],
    }
  }

  const projPorts = collectPortCandidates(pool, false)
  const childScopes: MetaScopeOption[] = pool.map((s) => {
    const mKey = s.metaKey || `${app.key}/svc/${s.name}`
    const canEdit = Boolean(s.key && !isVendor && s.kind !== 'uncomparable')
    const pMode = resolveServicePolicyMode(s.policyMode, s.ignoreMode, s.ignorePrefix)
    return {
      scopeId: mKey,
      targetKey: mKey,
      label: s.name,
      rawName: s.name,
      iconUrl: s.iconUrl,
      isProject: false,
      ports: filterUsableWebPorts(s.ports).map((p) => ({ port: p, ownerName: s.name })),
      initialMeta: s.meta,
      serviceKey: s.key,
      currentVersion: s.currentVersion,
      canEditPolicy: canEdit,
      initialPolicyMode: pMode,
      initialPolicyPrefix: s.ignorePrefix ?? '',
    }
  })

  const scopes: MetaScopeOption[] = [
    {
      scopeId: 'project',
      targetKey: app.key,
      label: wholeProjectLabel,
      rawName: rawProjName,
      iconUrl: app.iconUrl,
      isProject: true,
      ports: projPorts,
      initialMeta: app.meta,
      canEditPolicy: childScopes.some((sc) => Boolean(sc.canEditPolicy)),
    },
    ...childScopes,
  ]

  let defaultScopeId = 'project'
  if (app.services.length === 1) {
    const s = app.services[0]
    const mKey = s.metaKey || `${app.key}/svc/${s.name}`
    if (scopes.some((sc) => sc.scopeId === mKey)) {
      defaultScopeId = mKey
    }
  }

  return {
    hostId: app.hostId,
    hostName: app.hostName,
    hostAddress: app.hostAddress,
    defaultScopeId,
    scopes,
  }
}
