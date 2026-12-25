import { message } from 'antd'
import { useUIStore } from '../store/ui'
import { solvePowChallenge } from '../utils/pow'

export class ApiError extends Error {
  status: number
  code: string
  testResult?: HostTestResult
  removedServices?: string[]
  addedServices?: string[]
  constructor(
    status: number,
    code: string,
    message: string,
    testResult?: HostTestResult,
    removedServices?: string[],
    addedServices?: string[],
  ) {
    super(message)
    this.status = status
    this.code = code
    this.testResult = testResult
    this.removedServices = removedServices
    this.addedServices = addedServices
  }
}

type UnauthorizedListener = (err: ApiError) => void
const unauthorizedListeners = new Set<UnauthorizedListener>()

export function isAuthExpiredError(err: unknown): err is ApiError {
  return err instanceof ApiError && err.status === 401 && err.code !== 'invalid_credentials'
}

export function onUnauthorized(listener: UnauthorizedListener): () => void {
  unauthorizedListeners.add(listener)
  return () => {
    unauthorizedListeners.delete(listener)
  }
}

export function showApiError(err: unknown): void {
  if (isAuthExpiredError(err)) return
  message.error((err as Error)?.message || 'Request failed')
}

export function gatewayPrefix(): string {
  if (typeof window === 'undefined') return ''
  const p = window.location.pathname
  if (p === '/app/dkstore' || p.startsWith('/app/dkstore/')) {
    return '/app/dkstore'
  }
  if (p === '/dkstore' || p.startsWith('/dkstore/')) {
    return '/dkstore'
  }
  return ''
}

export function apiBase(): string {
  return `${gatewayPrefix()}/api/v1`
}

export function resolveIconUrl(iconUrl?: string): string | undefined {
  if (!iconUrl) return undefined
  if (
    iconUrl.startsWith('http://') ||
    iconUrl.startsWith('https://') ||
    iconUrl.startsWith('data:')
  ) {
    return iconUrl
  }
  const prefix = gatewayPrefix()
  if (iconUrl.startsWith('/app/dkstore/api/v1') || iconUrl.startsWith('/dkstore/api/v1')) {
    return iconUrl
  }
  if (iconUrl.startsWith('/api/v1')) {
    return prefix ? `${prefix}${iconUrl}` : iconUrl
  }
  if (iconUrl.startsWith('/')) {
    return `${apiBase()}${iconUrl}`
  }
  return `${apiBase()}/${iconUrl}`
}

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const locale = useUIStore.getState().locale
  const res = await fetch(`${apiBase()}${path}`, {
    credentials: 'same-origin',
    ...init,
    headers: {
      'Content-Type': 'application/json',
      'X-DKStore-Lang': locale,
      'Accept-Language': locale,
      ...init?.headers,
    },
  })
  const body = await res.json().catch(() => null)
  if (!res.ok) {
    const err = body?.error
    const apiErr = new ApiError(
      res.status,
      err?.code || 'http_error',
      err?.message || `HTTP ${res.status}`,
      body?.testResult,
      Array.isArray(body?.removedServices) ? body.removedServices : undefined,
      Array.isArray(body?.addedServices) ? body.addedServices : undefined,
    )
    if (
      isAuthExpiredError(apiErr) &&
      path !== '/auth/login' &&
      path !== '/auth/challenge' &&
      path !== '/auth/status' &&
      path !== '/auth/logout'
    ) {
      for (const listener of unauthorizedListeners) {
        listener(apiErr)
      }
    }
    throw apiErr
  }
  return body as T
}

/** 访问模式：device=宿主设备管理员登录态；password=DKStore 自有密码；setup_required=必须先设置密码；host_login_required=套件模式未登录宿主后台。 */
export type AuthMode = 'device' | 'password' | 'setup_required' | 'host_login_required'

export interface AuthStatus {
  mode: AuthMode
  authenticated: boolean
  passwordSet?: boolean
  installMode: string
  /** 宿主登录态核验失败原因（已本地化），仅群晖/OpenWrt 套件安装时可能给出。 */
  deviceAuthHint?: string
  hasLocalHost?: boolean
  canAddLocal?: boolean
  localStatus?: 'ok' | 'socket_missing' | 'permission_denied' | string
}

export interface HostsListResponse {
  items: HostItem[]
  hasLocalHost?: boolean
  canAddLocal?: boolean
  localStatus?: string
}

export interface LocalMeta {
  alias?: string
  tags?: string[]
  accessMode?: 'auto' | 'custom' | 'none' | ''
  scheme?: 'http' | 'https' | ''
  fixedPort?: string
  customUrl?: string
  note?: string
}

export interface SaveMetaItem {
  targetKey: string
  hostId: string
  meta: LocalMeta
}

export type ReminderPolicyMode = 'all' | 'prefix' | 'forever'

export interface SavePolicyItem {
  serviceKey: string
  mode: ReminderPolicyMode
  prefix?: string
}

export interface ContainerRuntimeStat {
  id: string
  metaKey?: string
  serviceKey?: string
  name: string
  service?: string
  image: string
  currentVersion?: string
  isStateful?: boolean
  uncomparable?: boolean
  policyMode?: ReminderPolicyMode
  policyPrefix?: string
  iconUrl?: string
  state: string
  health?: string
  healthFailingStreak?: number
  healthExitCode?: number
  healthLog?: string
  uptime?: string
  startedAt?: number
  cpuPercent: number
  memUsage: number
  memLimit: number
  ports?: ServicePortItem[]
  meta?: LocalMeta
}

export interface AppRuntimeTree {
  key: string
  hostId: string
  hostName: string
  hostAddress?: string
  name: string
  iconUrl?: string
  source: 'standalone' | 'compose' | 'dsm_project' | 'vendor_managed'
  runningCount: number
  totalCount: number
  cpuPercent: number
  memUsage: number
  statsReady?: boolean
  meta?: LocalMeta
  containers: ContainerRuntimeStat[]
}

export interface HostInfo {
  os: string
  arch: string
  variant?: string
  dockerVersion: string
  platformVersion?: string
}

export interface DiskStat {
  mount: string
  label?: string
  filesystem?: string
  totalBytes: number
  freeBytes: number
  usedBytes: number
}

export interface HostRuntimeStat {
  hostId: string
  online: boolean
  cpuPercent: number
  cpuCores?: number
  memUsedBytes: number
  memTotalBytes: number
  disks?: DiskStat[]
  info?: HostInfo
  sampledAt?: number
}

export interface HostItem {
  id: string
  name: string
  kind: string
  transport: 'local' | 'ssh' | 'dsm_api'
  address?: string
  port?: number
  sshUser?: string
  sshAuth?: 'password' | 'key'
  sshHostKey?: string
  /** 指纹曾自动更新时的旧指纹（可能重装过系统） */
  sshPrevHostKey?: string
  /** 指纹自动更新的时间（Unix 秒），非空时卡片提示指纹已变化 */
  sshHostKeyChangedAt?: number
  dsmUrl?: string
  dsmUser?: string
  transportMode?: string
  info?: HostInfo
  mirrorCount?: number
  status: 'online' | 'offline' | 'unknown'
  lastError?: string
  lastSeenAt?: number
}

export interface MirrorPair {
  source: string
  urls: string[]
}

export interface HostMirrorContainerItem {
  name: string
  source: string
  image: string
}

export type MirrorTestStatus = 'ok' | 'basic_ok' | 'restricted' | 'not_found' | 'dead'

export interface MirrorTestItem {
  url: string
  ok: boolean
  status: MirrorTestStatus
  latencyMs?: number
  testedImage?: string
  httpStatus?: number
  error?: string
}

export interface HostInput {
  name: string
  kind: string
  transport: 'local' | 'ssh' | 'dsm_api'
  address?: string
  port?: number
  sshUser?: string
  sshAuth?: 'password' | 'key'
  sshSecret?: string
  sshPassphrase?: string
  dsmUrl?: string
  dsmUser?: string
  dsmSecret?: string
  dsmOtpCode?: string
  /** 测试连接返回的 DSM 设备令牌暂存凭证，保存时带回以避免同一动态码被用两次 */
  deviceTokenNonce?: string
  /** 仅测试连接使用：编辑已有设备时复用其已保存的密码 / 私钥 */
  hostId?: string
}

export interface HostTestResult {
  ok: boolean
  needOtp?: boolean
  steps: { step: string; status: 'ok' | 'error' | 'skipped'; message: string }[]
  presentedHostKey?: string
  hostKeyChanged?: boolean
  previousHostKey?: string
  deviceTokenNonce?: string
  transportMode?: string
  info?: HostInfo
}

export async function copyTextSafe(text: string): Promise<boolean> {
  if (!text) return false
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 内网 HTTP 非安全上下文回退到隐藏 textarea 复制
  }
  if (typeof document === 'undefined') return false
  try {
    const el = document.createElement('textarea')
    el.value = text
    el.setAttribute('readonly', 'true')
    el.style.position = 'fixed'
    el.style.top = '-9999px'
    el.style.opacity = '0'
    document.body.appendChild(el)
    el.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(el)
    return ok
  } catch {
    return false
  }
}

export interface RepoLink {
  repo?: string
  releases?: string
  website?: string
  docs?: string
  registryUrl?: string
}

export type IgnoreMode = 'all' | 'this_version' | 'prefix' | 'forever'
export type UpdatePolicyMode = 'all' | 'skip_latest' | 'prefix' | 'forever'

export interface ServiceItem {
  key: string
  metaKey?: string
  name: string
  state: string
  imageRef: string
  iconUrl?: string
  repoDigest?: string
  currentTags?: string[]
  ports?: ServicePortItem[]
  meta?: LocalMeta
  kind: 'none' | 'digest_update' | 'version_update' | 'check_failed' | 'uncomparable'
  category?: 'normal' | 'caution'
  reason?: string
  isDatabase?: boolean
  databaseName?: string
  roleKind?: 'database' | 'mq' | 'middleware' | string
  reasonText?: string
  currentVersion?: string
  targetVersion?: string
  currentHash?: string
  targetHash?: string
  rawTargetVersion?: string
  targetRef?: string
  targetDigest?: string
  targetTags?: string[]
  currentUpdatedAt?: number
  targetUpdatedAt?: number
  hint?: string
  errorKind?: string
  errorMsg?: string
  links: RepoLink
  ignored: boolean
  ignoreMode?: IgnoreMode
  ignorePrefix?: string
  ignoreTargetTag?: string
  policyMode?: ReminderPolicyMode
  ignoredTags?: string[]
  ignoredCount?: number
  checkedAt?: number
}

export interface AppCardItem {
  key: string
  hostId: string
  hostName: string
  hostAddress?: string
  hostStatus: string
  appName?: string
  name: string
  projectName?: string
  totalServiceCount?: number
  iconUrl?: string
  meta?: LocalMeta
  source: 'standalone' | 'compose' | 'dsm_project' | 'vendor_managed'
  group: 'normal' | 'caution' | 'no_update' | 'ignored' | 'up_to_date'
  summaryCurrent?: string
  summaryTarget?: string
  reasonText?: string
  isDatabase: boolean
  databaseName?: string
  roleKind?: 'database' | 'mq' | 'middleware' | string
  ignored?: boolean
  ignoreMode?: IgnoreMode
  ignorePrefix?: string
  ignoreTargetTag?: string
  policyMode?: ReminderPolicyMode
  ignoredTags?: string[]
  ignoredCount?: number
  composeEditable?: boolean
  links: RepoLink
  updateServiceKeys?: string[]
  services: ServiceItem[]
  allServices?: ServiceItem[]
}

export interface FailedItem {
  serviceKey: string
  appKey: string
  appName: string
  serviceName: string
  hostId?: string
  hostName: string
  imageRef: string
  registry?: string
  errorKind: string
  errorMsg: string
}

export interface CheckProgress {
  running: boolean
  runId?: number
  phase?: 'idle' | 'discovering' | 'checking' | 'done'
  hostId?: string
  hostName?: string
  currentServiceKey?: string
  currentAppName?: string
  completedServiceKeys?: string[]
  completed: number
  total: number
  startedAt?: number
}

export interface OverviewResponse {
  hosts: HostItem[]
  normal: AppCardItem[]
  caution: AppCardItem[]
  noUpdate?: AppCardItem[]
  ignored?: AppCardItem[]
  allTags?: string[]
  upToDateCount: number
  totalAppCount: number
  failed?: FailedItem[]
  lastCheckedAt?: number
  progress: CheckProgress
}

export type TagSortMode = 'version' | 'time'

export interface ServiceTagItem {
  tag: string
  updatedAt?: number
  digest?: string
  prerelease?: boolean
  aliasOf?: string
  stableVisible?: boolean
  preVisible?: boolean
  searchOrder?: number
}

export interface UpdateCandidates {
  patch?: string
  minor?: string
  major?: string
}

export interface ServiceTagsResponse {
  items: ServiceTagItem[]
  highestTag?: string
  highestStableTag?: string
  highestPrereleaseTag?: string
  currentPrerelease?: boolean
  hasTimestamps?: boolean
  candidates?: UpdateCandidates
  policyMode?: ReminderPolicyMode
  policyPrefix?: string
  ignoredTags?: string[]
}

export interface SearchServiceTagsOpts {
  q?: string
  remote?: boolean
  all?: boolean
  prerelease?: boolean
  sort?: TagSortMode
}

export interface SetIgnorePayload {
  serviceKeys: string[]
  mode: IgnoreMode
  prefix?: string
  targetTag?: string
  targetDigest?: string
}

export interface StartUpdateItemInput {
  serviceKey: string
  targetTag?: string
  policyMode?: UpdatePolicyMode
  policyPrefix?: string
  skipTargetTag?: string
  startAfter?: boolean
}

export interface StartUpdatesPayload {
  serviceKeys?: string[]
  items?: StartUpdateItemInput[]
}

export type LifecycleAction = 'start' | 'stop' | 'restart'

export interface AppLifecyclePayload {
  appKey: string
  containerId?: string
  containerName?: string
  serviceName?: string
  action: LifecycleAction
}

export interface SuggestedComposeDir {
  kind: 'data_parent' | 'opt' | 'home' | string
  path: string
}

export interface AppComposeResponse {
  editable: boolean
  content: string
  composePath?: string
  envPath?: string
  envContent?: string
  projectName?: string
  hostName?: string
  pathMissing?: boolean
  pathReadOnly?: boolean
  origWritable?: boolean
  suggestedDirs?: SuggestedComposeDir[]
  reason?: string
  effectiveServices?: string[]
  extraFileServices?: string[]
}

export interface ComposeDirEntry {
  name: string
  inUseBy?: string
  inUseState?: 'running' | 'stopped' | string
  canDelete: boolean
  hasCompose?: boolean
  hasEnv?: boolean
}

export interface ComposeHostDirListResponse {
  path: string
  dirs: string[]
  entries?: ComposeDirEntry[]
  writable: boolean
  homeDir?: string
}

export interface ComposeDirCheckResponse {
  targetFile: string
  writable: boolean
  existKind: 'none' | 'same' | 'other_stopped' | 'other_running' | 'other_untracked'
  owner?: string
  hasCompose?: boolean
  hasEnv?: boolean
  orphanVolumes?: DeleteFileItem[]
}

export interface UpdateAppComposePayload {
  appKey: string
  content: string
  targetComposePath?: string
  envPath?: string
  envContent?: string
  serviceKey?: string
  policyMode?: string
  policyPrefix?: string
  skipTargetTag?: string
  confirmRemoveServices?: boolean
  deleteRemovedImages?: boolean
  deleteRemovedFileIds?: string[]
  startAfter?: boolean
}

export interface DeleteFileItem {
  id: string
  kind: 'project_dir' | 'volume' | 'bind_mount'
  path: string
  target?: string
  defaultSelect: boolean
  protected: boolean
  reason?: string
  referencedBy?: string[]
}

export interface PreviewComposeRemovalPayload {
  appKey: string
  services: string[]
  newContent: string
}

export interface DeleteAppPreviewResponse {
  appKey: string
  appName: string
  source: 'standalone' | 'compose' | 'dsm_project' | 'vendor_managed'
  isProject: boolean
  containers: string[]
  images: string[]
  files: DeleteFileItem[]
}

export interface DeleteAppPayload {
  appKey: string
  deleteImages: boolean
  fileIds: string[]
}

export interface DeleteFailedItem {
  id?: string
  kind: 'project_dir' | 'volume' | 'bind_mount'
  path: string
  reason: string
}

export interface DeleteAppResult {
  removedContainers: number
  removedImages: number
  skippedImages?: string[]
  removedFiles: number
  failedFiles?: DeleteFailedItem[]
  warnings?: string[]
}

export interface ServiceEnvItem {
  key: string
  value: string
  passthrough?: boolean
}

export interface ServicePortItem {
  hostIp?: string
  hostPort: string
  containerPort: string
  protocol: string
}

export interface ServiceVolumeItem {
  hostPath: string
  containerPath: string
  mode?: string
}

export interface ServiceDeviceItem {
  hostPath: string
  containerPath: string
  permissions?: string
}

export interface ServiceConfigResponse {
  editable: boolean
  reason?: string
  containerName?: string
  imageRef: string
  networkMode?: string
  restartPolicy?: string
  user?: string
  privileged?: boolean
  capAdd?: string[]
  hostname?: string
  extraHosts?: string[]
  cmd?: string[]
  env: ServiceEnvItem[]
  ports: ServicePortItem[]
  volumes?: ServiceVolumeItem[]
  devices?: ServiceDeviceItem[]
}

export interface UpdateServiceConfigPayload {
  serviceKey: string
  targetTag?: string
  targetImageRef?: string
  policyMode?: string
  policyPrefix?: string
  skipTargetTag?: string
  startAfter?: boolean
  env: ServiceEnvItem[]
  ports: ServicePortItem[]
  volumes?: ServiceVolumeItem[]
  devices?: ServiceDeviceItem[]
  networkMode?: string
  restartPolicy?: string
  user?: string
  privileged?: boolean
  capAdd?: string[]
  hostname?: string
  extraHosts?: string[]
  cmd?: string[]
}

export interface CheckRunItem {
  id: number
  trigger: string
  startedAt: number
  finishedAt: number
  status: string
  summary: { total?: number; normal?: number; caution?: number; failed?: number }
  changes?: {
    change: 'appeared' | 'changed' | 'resolved'
    hostName: string
    appName: string
    serviceName: string
    imageRef: string
    currentVersion?: string
    targetVersion?: string
  }[]
}

export interface AppSettings {
  locale: 'zh-CN' | 'en-US'
  progressStyle?: 'layered' | 'unified'
  checkIntervalHours: number
  channel: string
  webhookUrl: string
  telegramBotToken: string
  telegramChatId: string
  quietHoursStart?: string
  quietHoursEnd?: string
}

export interface NotificationProviderFieldOption {
  value: string
  label: string
}

export interface NotificationProviderField {
  key: string
  label: string
  type: 'url' | 'text' | 'password' | 'select' | 'bark-sound'
  placeholder?: string
  description?: string
  required: boolean
  advanced?: boolean
  options?: NotificationProviderFieldOption[]
}

export interface NotificationProviderDefinition {
  type: string
  name: string
  description: string
  fields: NotificationProviderField[]
  configMode?: 'fields' | 'custom-http'
}

export interface NotificationChannelView {
  id: number
  type: string
  name: string
  enabled: boolean
  configured: boolean
  config: Record<string, unknown>
  configError?: string
}

export interface NotificationChannelSettings {
  providers: NotificationProviderDefinition[]
  channels: NotificationChannelView[]
}

export interface NotificationDraft {
  type: string
  name: string
  enabled: boolean
  config: Record<string, unknown>
}

export interface RegistryCred {
  registry: string
  originalRegistry?: string
  username: string
  secret?: string
}

export interface ImageAuthCheckItem {
  image: string
  registry: string
  repository: string
  authRequired: boolean
  hasCred: boolean
  hasSavedCred?: boolean
  matchedScope?: string
  error?: string
}

export interface LayerProgress {
  id: string
  status: 'waiting' | 'downloading' | 'downloaded' | 'extracting' | 'done' | string
  current: number
  total: number
  sizeBytes?: number
  percent: number
  cached?: boolean
}

export interface PullProgress {
  phase: 'precheck' | 'pulling' | 'recreating' | 'verifying' | 'done' | string
  statusText: string
  totalLayers: number
  completedLayers: number
  downloadedBytes: number
  totalBytes: number
  maxLayerBytes?: number
  percent: number
  layers?: LayerProgress[]
  logChunk?: string
}

export interface UpdateJobItem {
  id: string
  kind: 'upgrade' | 'rollback' | 'create'
  hostId: string
  hostName: string
  appKey: string
  appName: string
  serviceKey: string
  serviceName: string
  source: string
  status: 'queued' | 'running' | 'succeeded' | 'failed'
  phase: string
  progress: PullProgress
  oldImageRef: string
  oldImageId?: string
  oldRepoDigest?: string
  oldVersion?: string
  oldResolvedTag?: string
  oldMatchedTags?: string[]
  targetImageRef: string
  targetRepoDigest?: string
  targetVersion?: string
  targetResolvedTag?: string
  targetMatchedTags?: string[]
  newImageId?: string
  newRepoDigest?: string
  rollbackEligible: boolean
  rollbackRef?: string
  rollbackReason?: string
  rollbackReasonText?: string
  retryable?: boolean
  errorCode?: string
  errorMsg?: string
  errorTitle?: string
  errorDetail?: string
  errorAction?: 'mirror' | 'cred' | string
  logChunk?: string
  logOffset?: number
  logs?: string
  startedAt: number
  finishedAt?: number
}

export interface RollbackVerifyResult {
  eligible: boolean
  rollbackRef?: string
  oldVersion?: string
  oldDigest?: string
  reasonCode?: string
  reasonText?: string
  dataWarning?: string
}

export interface SelfUpdateConfig {
  policy?: 'auto' | 'notify' | 'manual'
  repo: string
  channel: 'github' | 'mirror' | 'custom'
  customHost: string
  customMode: 'prefix' | 'host'
}

export function normalizeHttpBaseUrl(raw: string): string {
  const s = raw.trim()
  if (!s) return ''
  const withProto = s.includes('://') ? s : `https://${s}`
  try {
    const u = new URL(withProto)
    if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.host) {
      return ''
    }
    const cleanPath = u.pathname.replace(/\/+$/, '')
    return `${u.protocol}//${u.host}${cleanPath}`
  } catch {
    return ''
  }
}

export function resolveSelfUpdateChannelUrl(params: {
  channel: 'github' | 'mirror' | 'custom'
  repo: string
  defaultRepo: string
  officialMirror: string
  customHost: string
  customMode: 'prefix' | 'host'
}): string {
  const cleanRepo = params.repo.trim().replace(/^\/+|\/+$/g, '') || params.defaultRepo
  const isOfficial = cleanRepo.toLowerCase() === params.defaultRepo.toLowerCase()
  const mirrorRoot = normalizeHttpBaseUrl(params.officialMirror)
  const effectiveChannel =
    (!mirrorRoot || !isOfficial) && params.channel === 'mirror' ? 'github' : params.channel

  if (effectiveChannel === 'mirror' && mirrorRoot) {
    return mirrorRoot
  }
  if (effectiveChannel === 'custom') {
    const hostRoot = normalizeHttpBaseUrl(params.customHost)
    if (hostRoot) {
      return params.customMode === 'host' ? `${hostRoot}/${cleanRepo}` : hostRoot
    }
  }
  return `https://github.com/${cleanRepo}`
}

export interface SelfUpdateJob {
  state: 'idle' | 'running' | 'restarting' | 'succeeded' | 'failed'
  phase: string
  percent: number
  downloadedBytes: number
  totalBytes: number
  targetVersion?: string
  error?: string
  updatedAt: number
}

export interface SelfUpdateProbeResult {
  state: 'probing' | 'ok' | 'unreachable'
  ok: boolean
  latencyMs?: number
  latestVersion?: string
  effectiveUrl?: string
  error?: string
}

export interface SelfUpdateStatus {
  currentVersion: string
  commit: string
  latestVersion: string
  hasUpdate: boolean
  installMode: string
  releaseUrl: string
  releaseNotes?: string
  assetName?: string
  assetSize?: number
  preserveNote: string
  commandHint: string
  config: SelfUpdateConfig
  effectiveUrl: string
  defaultRepo: string
  officialMirror: string
  presetMirrors: string[]
  rolledBackError?: string
  rolledBackVersion?: string
  checkError?: string
  job?: SelfUpdateJob
}

export interface PublicRepoSearchItem {
  repo: string
  description?: string
  stars?: number
  official?: boolean
}

export interface DefaultTagResolution {
  image: string
  selectedTag: string
  latestExists: boolean
  reason: 'explicit' | 'latest_exists' | 'matched_stable' | 'unreachable_fallback' | string
  highestStableTag?: string
  tags?: string[]
}

export interface CreateTagItem {
  tag: string
  updatedAt?: number
  prerelease?: boolean
  aliasOf?: string
  stableVisible?: boolean
}

export interface ImageConfigDefaults {
  exposedPorts: ServicePortItem[]
  volumes: string[]
  env: ServiceEnvItem[]
}

export interface HostUserItem {
  name: string
  uidGid: string
}

export interface HostCreateEnvInfo {
  customNetworks: string[]
  volumes: string[]
  users: HostUserItem[]
  suggestedDirs?: SuggestedComposeDir[]
}

export interface PortCheckResult {
  occupied: Record<string, boolean>
  allOccupiedTcp?: number[]
  allOccupiedUdp?: number[]
  selfExemptPorts?: string[]
}

export interface DirCheckItem {
  path: string
  exists: boolean
  isFile?: boolean
}

export interface CreateComposePayload {
  hostId: string
  projectName: string
  composePath: string
  content: string
  envPath?: string
  envContent?: string
  cleanResiduals?: boolean
  cleanVolumeNames?: string[]
  startAfter?: boolean
}

export interface CreateStandalonePayload {
  hostId: string
  containerName: string
  imageRef: string
  startAfter?: boolean
  networkMode?: string
  restartPolicy?: string
  user?: string
  privileged?: boolean
  capAdd?: string[]
  hostname?: string
  extraHosts?: string[]
  cmd?: string[]
  env: ServiceEnvItem[]
  ports: ServicePortItem[]
  volumes: ServiceVolumeItem[]
  devices: ServiceDeviceItem[]
}

export const api = {
  authStatus: () => request<AuthStatus>('/auth/status'),
  login: async (password: string) => {
    let challenge = ''
    let nonce = ''
    try {
      const ch = await request<{ challenge: string; difficulty: number }>('/auth/challenge')
      challenge = ch.challenge || ''
      if (challenge && ch.difficulty > 0) {
        nonce = await solvePowChallenge(challenge, ch.difficulty)
      }
    } catch {
      // 兼容旧版或 0 难度场景，交由后端最终校验
    }
    return request<{ ok: boolean }>('/auth/login', {
      method: 'POST',
      body: JSON.stringify({ password, challenge, nonce }),
    })
  },
  logout: () => request<{ ok: boolean }>('/auth/logout', { method: 'POST' }),
  /** 首次设置管理员密码（仅未设置密码时可用），成功后直接登录。 */
  setupPassword: (password: string) =>
    request<{ ok: boolean }>('/auth/setup', { method: 'POST', body: JSON.stringify({ password }) }),
  /** 修改管理员密码（必须已设置密码并提供旧密码）。 */
  setPassword: (oldPassword: string, newPassword: string) =>
    request<{ ok: boolean }>('/auth/password', {
      method: 'POST',
      body: JSON.stringify({ oldPassword, newPassword }),
    }),

  overview: (hostId?: string) =>
    request<OverviewResponse>(hostId ? `/overview?hostId=${encodeURIComponent(hostId)}` : '/overview'),
  getApp: (key: string) =>
    request<AppCardItem>(`/apps?key=${encodeURIComponent(key)}`),
  triggerCheck: (hostId?: string, bypassCache = true) =>
    request<CheckProgress>('/check', {
      method: 'POST',
      body: JSON.stringify({ hostId: hostId || '', bypassCache }),
    }),
  checkRuns: () => request<{ items: CheckRunItem[] }>('/check-runs'),

  setIgnore: (payload: SetIgnorePayload) =>
    request<{ ok: boolean }>('/ignore', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  removeIgnoreByService: (serviceKey: string) =>
    request<{ ok: boolean }>(`/ignore?serviceKey=${encodeURIComponent(serviceKey)}`, { method: 'DELETE' }),
  removeIgnoredTag: (serviceKey: string, tag: string) =>
    request<{ ok: boolean }>(
      `/ignore?serviceKey=${encodeURIComponent(serviceKey)}&tag=${encodeURIComponent(tag)}`,
      { method: 'DELETE' },
    ),
  clearIgnoredTags: (serviceKey: string) =>
    request<{ ok: boolean }>(
      `/ignore?serviceKey=${encodeURIComponent(serviceKey)}&clearTags=1`,
      { method: 'DELETE' },
    ),
  removeIgnoreByApp: (appKey: string) =>
    request<{ ok: boolean }>(`/ignore?appKey=${encodeURIComponent(appKey)}`, { method: 'DELETE' }),

  searchServiceTags: (
    serviceKey: string,
    qOrOpts: string | SearchServiceTagsOpts = '',
    remote = false,
  ) => {
    const opts: SearchServiceTagsOpts =
      typeof qOrOpts === 'string' ? { q: qOrOpts, remote } : qOrOpts
    const params = new URLSearchParams()
    params.set('serviceKey', serviceKey)
    if (opts.q) params.set('q', opts.q)
    params.set('remote', opts.remote ? '1' : '0')
    if (opts.all) {
      params.set('all', '1')
    }
    if (opts.prerelease !== undefined) {
      params.set('prerelease', opts.prerelease ? '1' : '0')
    }
    if (opts.sort) {
      params.set('sort', opts.sort)
    }
    return request<ServiceTagsResponse>(`/services/tags?${params.toString()}`)
  },

  getAppCompose: (appKey: string) =>
    request<AppComposeResponse>(`/apps/compose?key=${encodeURIComponent(appKey)}`),
  listAppComposeDirs: (appKey: string, dirPath = '/') =>
    request<ComposeHostDirListResponse>(
      `/apps/compose-dirs?key=${encodeURIComponent(appKey)}&path=${encodeURIComponent(dirPath)}`,
    ),
  createAppComposeDir: (appKey: string, parentPath: string, name: string) =>
    request<{ ok: boolean; path: string }>('/apps/compose-mkdir', {
      method: 'POST',
      body: JSON.stringify({ appKey, parentPath, name }),
    }),
  checkAppComposeDir: (appKey: string, path: string, subFolder = '') =>
    request<ComposeDirCheckResponse>('/apps/compose-check-dir', {
      method: 'POST',
      body: JSON.stringify({ appKey, path, subFolder }),
    }),
  cleanAppComposeDir: (appKey: string, path: string, volumeNames: string[] = []) =>
    request<{ ok: boolean; result: DeleteAppResult }>('/apps/compose-clean-dir', {
      method: 'POST',
      body: JSON.stringify({ appKey, path, volumeNames }),
    }),
  updateAppCompose: (payload: UpdateAppComposePayload) =>
    request<{ ok: boolean; job?: UpdateJobItem; items?: UpdateJobItem[] }>('/apps/compose-update', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  createAppCompose: (payload: CreateComposePayload) =>
    request<{ ok: boolean; job: UpdateJobItem }>('/apps/create-compose', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  createAppStandalone: (payload: CreateStandalonePayload) =>
    request<{ ok: boolean; job: UpdateJobItem }>('/apps/create-standalone', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  searchCreateRepos: (q: string, hostId?: string) => {
    const params = new URLSearchParams({ q })
    if (hostId) params.set('hostId', hostId)
    return request<{ items: PublicRepoSearchItem[] }>(`/create/search-repos?${params.toString()}`)
  },
  resolveCreateTag: (image: string, hostId?: string) => {
    const params = new URLSearchParams({ image })
    if (hostId) params.set('hostId', hostId)
    return request<DefaultTagResolution>(`/create/resolve-tag?${params.toString()}`)
  },
  searchCreateTags: (image: string, opts?: { hostId?: string; q?: string; prerelease?: boolean }) => {
    const params = new URLSearchParams({ image })
    if (opts?.hostId) params.set('hostId', opts.hostId)
    if (opts?.q) params.set('q', opts.q)
    if (opts?.prerelease) params.set('prerelease', '1')
    return request<{ items: CreateTagItem[]; highestStableTag?: string }>(
      `/create/tags?${params.toString()}`,
    )
  },
  getCreateImageDefaults: (image: string, hostId?: string) => {
    const params = new URLSearchParams({ image })
    if (hostId) params.set('hostId', hostId)
    return request<ImageConfigDefaults>(`/create/image-defaults?${params.toString()}`)
  },
  getHostCreateEnv: (hostId: string) =>
    request<HostCreateEnvInfo>(`/hosts/${encodeURIComponent(hostId)}/create-env`),
  checkHostPorts: (
    hostId: string,
    ports: ServicePortItem[],
    opts?: { excludeAppKey?: string; excludeNames?: string[] },
  ) =>
    request<PortCheckResult>(`/hosts/${encodeURIComponent(hostId)}/check-ports`, {
      method: 'POST',
      body: JSON.stringify({
        ports,
        excludeAppKey: opts?.excludeAppKey ?? '',
        excludeNames: opts?.excludeNames ?? [],
      }),
    }),
  checkHostDirs: (hostId: string, paths: string[]) =>
    request<{ items: DirCheckItem[] }>(`/hosts/${encodeURIComponent(hostId)}/check-dirs`, {
      method: 'POST',
      body: JSON.stringify({ paths }),
    }),
  mkdirHostDirs: (hostId: string, paths: string[]) =>
    request<{ ok: boolean }>(`/hosts/${encodeURIComponent(hostId)}/mkdir`, {
      method: 'POST',
      body: JSON.stringify({ paths }),
    }),
  listHostDirs: (hostId: string, dirPath = '/') =>
    request<ComposeHostDirListResponse>(
      `/hosts/${encodeURIComponent(hostId)}/dirs?path=${encodeURIComponent(dirPath)}`,
    ),
  createHostSubDir: (hostId: string, parentPath: string, name: string) =>
    request<{ ok: boolean; path: string }>(`/hosts/${encodeURIComponent(hostId)}/sub-mkdir`, {
      method: 'POST',
      body: JSON.stringify({ parentPath, name }),
    }),
  checkHostComposeDir: (hostId: string, projectName: string, path: string, subFolder = '') =>
    request<ComposeDirCheckResponse>(`/hosts/${encodeURIComponent(hostId)}/check-compose-dir`, {
      method: 'POST',
      body: JSON.stringify({ projectName, path, subFolder }),
    }),
  cleanHostComposeDir: (hostId: string, path: string, volumeNames: string[] = []) =>
    request<{ ok: boolean; result: DeleteAppResult }>(
      `/hosts/${encodeURIComponent(hostId)}/clean-compose-dir`,
      {
        method: 'POST',
        body: JSON.stringify({ path, volumeNames }),
      },
    ),
  uploadHostFile: async (
    hostId: string,
    file: File,
    opts: { targetPath?: string; targetDir?: string; fileName?: string; mode?: string },
  ) => {
    const locale = useUIStore.getState().locale
    const fd = new FormData()
    fd.append('file', file)
    if (opts.targetPath) fd.append('targetPath', opts.targetPath)
    if (opts.targetDir) fd.append('targetDir', opts.targetDir)
    if (opts.fileName) fd.append('fileName', opts.fileName)
    if (opts.mode) fd.append('mode', opts.mode)
    const res = await fetch(`${apiBase()}/hosts/${encodeURIComponent(hostId)}/files/upload`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'X-DKStore-Lang': locale,
        'Accept-Language': locale,
      },
      body: fd,
    })
    const body = await res.json().catch(() => null)
    if (!res.ok) {
      const err = body?.error
      const apiErr = new ApiError(
        res.status,
        err?.code ?? 'http_error',
        err?.message ?? `HTTP ${res.status}`,
      )
      if (isAuthExpiredError(apiErr)) {
        for (const listener of unauthorizedListeners) listener(apiErr)
      }
      throw apiErr
    }
    return body as { ok: boolean; path: string; size: number }
  },
  readHostFile: (hostId: string, path: string) =>
    request<{ path: string; content: string; exists?: boolean }>(
      `/hosts/${encodeURIComponent(hostId)}/files/read?path=${encodeURIComponent(path)}`,
    ),
  previewDeleteApp: (appKey: string) =>
    request<DeleteAppPreviewResponse>(`/apps/delete-preview?key=${encodeURIComponent(appKey)}`),
  previewComposeRemoval: (payload: PreviewComposeRemovalPayload) =>
    request<DeleteAppPreviewResponse>('/apps/delete-preview', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteApp: (payload: DeleteAppPayload) =>
    request<{ ok: boolean; result: DeleteAppResult }>('/apps/delete', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  controlAppLifecycle: (payload: AppLifecyclePayload) =>
    request<{ ok: boolean }>('/apps/lifecycle', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  getServiceConfig: (serviceKey: string) =>
    request<ServiceConfigResponse>(`/services/config?serviceKey=${encodeURIComponent(serviceKey)}`),
  updateServiceConfig: (payload: UpdateServiceConfigPayload) =>
    request<{ ok: boolean; job?: UpdateJobItem }>('/services/config-update', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),

  listHosts: () => request<HostsListResponse>('/hosts'),
  refreshHosts: () => request<HostsListResponse>('/hosts?refresh=1'),
  listHostMetrics: (opts?: { hostId?: string; cached?: boolean }) => {
    const params = new URLSearchParams()
    if (opts?.hostId) params.set('hostId', opts.hostId)
    if (opts?.cached) params.set('cached', '1')
    const qs = params.toString()
    return request<{ items: HostRuntimeStat[]; cached?: boolean }>(
      qs ? `/hosts/metrics?${qs}` : '/hosts/metrics',
    )
  },
  createHost: (input: HostInput) =>
    request<HostItem>('/hosts', { method: 'POST', body: JSON.stringify(input) }),
  updateHost: (id: string, input: HostInput) =>
    request<HostItem>(`/hosts/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(input) }),
  deleteHost: (id: string) =>
    request<{ ok: boolean }>(`/hosts/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  getHostMirrors: (id: string) =>
    request<{ pairs: MirrorPair[]; localContainers?: HostMirrorContainerItem[] }>(
      `/hosts/${encodeURIComponent(id)}/mirrors`,
    ),
  saveHostMirrors: (id: string, pairs: MirrorPair[], alsoApplyHostIds?: string[]) =>
    request<{ ok: boolean; pairs: MirrorPair[] }>(`/hosts/${encodeURIComponent(id)}/mirrors`, {
      method: 'PUT',
      body: JSON.stringify({ pairs, alsoApplyHostIds: alsoApplyHostIds ?? [] }),
    }),
  testHostMirrors: (id: string, source: string, urls: string[], targetImage?: string) =>
    request<{ items: MirrorTestItem[] }>(`/hosts/${encodeURIComponent(id)}/mirrors/test`, {
      method: 'POST',
      body: JSON.stringify({ source, urls, targetImage: targetImage ?? '' }),
    }),
  searchHostMirrorRepos: (id: string, source: string, q: string) => {
    const params = new URLSearchParams({ source, q })
    return request<{ items: string[] }>(
      `/hosts/${encodeURIComponent(id)}/mirrors/search?${params.toString()}`,
    )
  },
  testHost: (input: HostInput) =>
    request<HostTestResult>('/hosts/test', { method: 'POST', body: JSON.stringify(input) }),
  keygen: () => request<{ privateKey: string; authorizedKey: string }>('/hosts/keygen', { method: 'POST' }),

  listContainers: (
    hostId?: string,
    opts?: boolean | { withStats?: boolean; cached?: boolean },
  ) => {
    const params = new URLSearchParams()
    if (hostId) params.set('hostId', hostId)
    const withStats = typeof opts === 'boolean' ? opts : (opts?.withStats ?? true)
    const cached = typeof opts === 'object' && Boolean(opts?.cached)
    if (cached) {
      params.set('cached', '1')
    } else if (!withStats) {
      params.set('stats', '0')
    }
    const qs = params.toString()
    return request<{
      items: AppRuntimeTree[]
      allTags?: string[]
      hosts?: HostItem[]
      cached?: boolean
    }>(qs ? `/containers?${qs}` : '/containers')
  },

  saveMeta: (items: SaveMetaItem[], policies?: SavePolicyItem[]) =>
    request<{ ok: boolean }>('/meta', {
      method: 'PUT',
      body: JSON.stringify({ items, ...(policies && policies.length > 0 ? { policies } : {}) }),
    }),

  getSettings: () => request<AppSettings>('/settings'),
  saveSettings: (cfg: AppSettings) =>
    request<AppSettings>('/settings', { method: 'PUT', body: JSON.stringify(cfg) }),
  testNotify: (cfg: AppSettings) =>
    request<{ ok: boolean }>('/notify/test', { method: 'POST', body: JSON.stringify(cfg) }),
  getNotificationChannels: () => request<NotificationChannelSettings>('/notification-channels'),
  createNotificationChannel: (payload: NotificationDraft) =>
    request<NotificationChannelView>('/notification-channels', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateNotificationChannel: (
    id: number,
    payload: Partial<Omit<NotificationDraft, 'type'>>,
  ) =>
    request<NotificationChannelView>(`/notification-channels/${id}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteNotificationChannel: (id: number) =>
    request<{ ok: boolean }>(`/notification-channels/${id}`, { method: 'DELETE' }),
  testDraftNotificationChannel: (payload: {
    type: string
    name: string
    config: Record<string, unknown>
  }) =>
    request<{ ok: boolean }>('/notification-channels/test', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  testSavedNotificationChannel: (id: number) =>
    request<{ ok: boolean }>(`/notification-channels/${id}/test`, { method: 'POST' }),

  listRegCreds: () => request<{ items: RegistryCred[] }>('/registry-credentials'),
  saveRegCred: (cred: RegistryCred) =>
    request<{ ok: boolean; registry?: string }>('/registry-credentials', {
      method: 'POST',
      body: JSON.stringify(cred),
    }),
  testRegCred: (payload: RegistryCred & { sampleImage?: string }) =>
    request<{ ok: boolean; registry: string }>('/registry-credentials/test', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  checkImagesAuth: (hostId: string, images: string[]) =>
    request<{ items: ImageAuthCheckItem[] }>('/registry-credentials/check-images', {
      method: 'POST',
      body: JSON.stringify({ hostId, images }),
    }),
  deleteRegCred: (registry: string) =>
    request<{ ok: boolean }>(`/registry-credentials?registry=${encodeURIComponent(registry)}`, {
      method: 'DELETE',
    }),

  listUpdates: () => request<{ items: UpdateJobItem[] }>('/updates'),
  clearUpdates: (scope: 'failed' | 'all') =>
    request<{ ok: boolean; deleted: number }>(`/updates?scope=${encodeURIComponent(scope)}`, {
      method: 'DELETE',
    }),
  getUpdateJob: (id: string) =>
    request<UpdateJobItem>(`/updates/${encodeURIComponent(id)}`),
  retryUpdateJob: (id: string) =>
    request<UpdateJobItem>(`/updates/${encodeURIComponent(id)}/retry`, { method: 'POST' }),
  startUpdates: (payload: string[] | StartUpdatesPayload) =>
    request<{ items: UpdateJobItem[] }>('/updates', {
      method: 'POST',
      body: JSON.stringify(Array.isArray(payload) ? { serviceKeys: payload } : payload),
    }),
  verifyRollback: (id: string) =>
    request<RollbackVerifyResult>(`/updates/${encodeURIComponent(id)}/rollback-check`),
  executeRollback: (id: string) =>
    request<UpdateJobItem>(`/updates/${encodeURIComponent(id)}/rollback`, { method: 'POST' }),
  health: () =>
    request<{ status: string; version: string; commit: string; time: number }>('/health'),
  probeGitHubDefault: () => request<SelfUpdateProbeResult>('/self-update/probe-github'),
  selfUpdateStatus: (refresh = false) =>
    request<SelfUpdateStatus>(refresh ? '/self-update/status?refresh=1' : '/self-update/status'),
  saveSelfUpdateConfig: (cfg: SelfUpdateConfig) =>
    request<{ ok: boolean; config: SelfUpdateConfig; effectiveUrl: string }>('/self-update/config', {
      method: 'PUT',
      body: JSON.stringify(cfg),
    }),
  testSelfUpdateSource: (cfg: SelfUpdateConfig) =>
    request<SelfUpdateProbeResult>('/self-update/test', {
      method: 'POST',
      body: JSON.stringify(cfg),
    }),
  applySelfUpdate: (force = false) =>
    request<{ ok: boolean; job: SelfUpdateJob }>(
      `/self-update/apply${force ? '?force=1' : ''}`,
      { method: 'POST' },
    ),
  uploadSelfUpdate: async (file: File, force = false) => {
    const locale = useUIStore.getState().locale
    const fd = new FormData()
    fd.append('file', file)
    const res = await fetch(`${apiBase()}/self-update/upload${force ? '?force=1' : ''}`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'X-DKStore-Lang': locale,
        'Accept-Language': locale,
      },
      body: fd,
    })
    const body = await res.json().catch(() => null)
    if (!res.ok) {
      const err = body?.error
      const apiErr = new ApiError(
        res.status,
        err?.code ?? 'http_error',
        err?.message ?? `HTTP ${res.status}`,
      )
      if (isAuthExpiredError(apiErr)) {
        for (const listener of unauthorizedListeners) {
          listener(apiErr)
        }
      }
      throw apiErr
    }
    return body as { ok: boolean; job: SelfUpdateJob }
  },
}
