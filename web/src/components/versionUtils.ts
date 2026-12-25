function isShortHexHash(s: string): boolean {
  return /^[0-9a-f]{6}$/i.test(s)
}

/** 从 "2.6 (2.6.8)" / "latest (v3.16.0)" 中提取真实具体版本号；若仅含短哈希如 "latest (3d9048)" 则返回空串 */
export function unwrapConcreteVersion(tag?: string): string {
  if (!tag) return ''
  const s = tag.trim()
  const idx = s.indexOf(' (')
  if (idx > 0 && s.endsWith(')')) {
    const base = s.slice(0, idx).trim()
    const inner = s.slice(idx + 2, -1).trim()
    if (inner && !isShortHexHash(inner)) {
      return inner
    }
    if (/^v?\d+(\.\d+)*$/i.test(base)) {
      return base
    }
    return ''
  }
  return s
}

const ROLLING_CHANNEL_TAGS = new Set([
  'latest',
  'stable',
  'release',
  'prod',
  'production',
  'main',
  'master',
  'edge',
  'nightly',
  'canary',
  'dev',
  'devel',
  'develop',
  'next',
  'beta',
  'alpha',
  'rc',
  'preview',
  'snapshot',
  'testing',
])

const IGNORE_PLACEHOLDER_STRINGS = new Set([
  '@new_digest',
  '@republished',
  '检测到新镜像',
  '发现新版本',
  '当前版本未知',
  'new image detected',
  'new version available',
  'current version unknown',
])

const RE_REPUBLISHED_SUFFIX = /(?:@republished|\s*\(republished\)|（重新发布）)$/i
const RE_PLACEHOLDER_SUFFIX = /(?:@(?:new_digest|republished)|\s*\(republished\)|（重新发布）)$/i

/** 清洗可供选择的镜像标签：剔除 @new_digest/@republished/重新发布后缀或纯占位符与含空白提示文案 */
export function sanitizeSelectableTag(raw?: string): string {
  if (!raw) return ''
  const s = raw.trim()
  if (!s) return ''
  const stripped = s.replace(RE_PLACEHOLDER_SUFFIX, '').trim()
  if (!stripped || stripped.startsWith('@') || /\s/.test(stripped)) return ''
  if (IGNORE_PLACEHOLDER_STRINGS.has(stripped.toLowerCase())) return ''
  return stripped
}

/** 统一清洗待写入忽略规则的具体版本标签：剔除占位符（@new_digest/@republished/重新发布/提示文案）、含空白串、滚动通道标签及与当前版本相同的标签 */
export function sanitizeIgnoreTargetTag(
  targetVersion?: string,
  currentVersion?: string,
  extraPlaceholders: string[] = [],
): string | undefined {
  if (!targetVersion) return undefined
  const raw = targetVersion.trim()
  if (!raw) return undefined
  const rawLower = raw.toLowerCase()
  if (IGNORE_PLACEHOLDER_STRINGS.has(rawLower)) return undefined
  if (RE_REPUBLISHED_SUFFIX.test(raw)) return undefined
  const allPlaceholders = [...IGNORE_PLACEHOLDER_STRINGS, ...extraPlaceholders]
  if (
    currentVersion &&
    isSameDisplayVersion(currentVersion, raw, extraPlaceholders)
  ) {
    return undefined
  }
  const stripped = raw.replace(RE_PLACEHOLDER_SUFFIX, '').trim()
  if (!stripped || IGNORE_PLACEHOLDER_STRINGS.has(stripped.toLowerCase())) {
    return undefined
  }
  const unwrapped = unwrapConcreteVersion(stripped).trim()
  if (!unwrapped || unwrapped.startsWith('@') || /\s/.test(unwrapped)) return undefined
  const low = unwrapped.toLowerCase()
  if (ROLLING_CHANNEL_TAGS.has(low) || IGNORE_PLACEHOLDER_STRINGS.has(low)) {
    return undefined
  }
  for (const ph of allPlaceholders) {
    if (ph && low === ph.trim().toLowerCase()) {
      return undefined
    }
  }
  if (currentVersion) {
    const curConcrete = unwrapConcreteVersion(currentVersion).trim().toLowerCase()
    if (curConcrete && curConcrete === low) {
      return undefined
    }
    if (isSameDisplayVersion(currentVersion, unwrapped, extraPlaceholders)) {
      return undefined
    }
  }
  return unwrapped
}

function parseCoreSegs(raw: string): string[] {
  const clean = raw.trim().replace(/^v/i, '').split(/[-+_]/)[0]
  if (!/^\d+(\.\d+)+$/.test(clean)) return []
  return clean.split('.')
}

/** 提取多段纯数字版本号（至少 2 段，支持从 "8.4 (8.4.11)" / "latest (v3.9.1)" 括号内提取） */
export function parseNumericSegs(tag?: string): string[] {
  if (!tag) return []
  const s = tag.trim()
  const idx = s.indexOf(' (')
  if (idx > 0 && s.endsWith(')')) {
    const inner = s.slice(idx + 2, -1).trim()
    if (inner && !isShortHexHash(inner)) {
      const innerSegs = parseCoreSegs(inner)
      if (innerSegs.length > 0) return innerSegs
    }
    return parseCoreSegs(s.slice(0, idx))
  }
  return parseCoreSegs(s)
}

interface ParsedPrereleaseMeta {
  prerelease: boolean
  stage: number // 1=dev/nightly/canary/snapshot/test, 2=alpha/preview, 3=beta, 4=rc
  nums: number[]
}

const RE_PRERELEASE_TOKEN =
  /^(alpha|beta|rc|dev|preview|snapshot|nightly|canary|test)(?:[.]?(\d+(?:\.\d+)*))?$/i
const RE_CHANNEL_PRERELEASE =
  /^(alpha|beta|rc|dev|devel|develop|next|preview|snapshot|nightly|canary|edge|testing)\d*(?:[-_][a-z][a-z0-9]*)?$/i

function prereleaseStageOf(kw: string): number {
  const low = kw.toLowerCase()
  if (low === 'rc') return 4
  if (low === 'beta') return 3
  if (low === 'alpha' || low === 'preview') return 2
  return 1
}

function parsePrereleaseFromSingle(base: string): ParsedPrereleaseMeta {
  const dashIdx = base.search(/[-+_]/)
  if (dashIdx < 0) return { prerelease: false, stage: 0, nums: [] }
  const suffix = base.slice(dashIdx + 1)
  const parts = suffix.split(/[-_]/).filter(Boolean)
  for (let i = 0; i < parts.length; i++) {
    const m = parts[i].match(RE_PRERELEASE_TOKEN)
    if (m) {
      let numStr = m[2] || ''
      if (!numStr && i + 1 < parts.length && /^\d+(?:\.\d+)*$/.test(parts[i + 1])) {
        numStr = parts[i + 1]
      }
      const nums = numStr ? numStr.split('.').map((n) => Number(n)) : []
      return { prerelease: true, stage: prereleaseStageOf(m[1]), nums }
    }
  }
  return { prerelease: false, stage: 0, nums: [] }
}

function parsePrereleaseFromRaw(raw?: string): ParsedPrereleaseMeta {
  if (!raw) return { prerelease: false, stage: 0, nums: [] }
  const s = raw.trim()
  const idx = s.indexOf(' (')
  if (idx > 0 && s.endsWith(')')) {
    const inner = s.slice(idx + 2, -1).trim()
    if (inner && !isShortHexHash(inner)) {
      const innerMeta = parsePrereleaseFromSingle(inner)
      if (innerMeta.prerelease) return innerMeta
    }
    return parsePrereleaseFromSingle(s.slice(0, idx).trim())
  }
  return parsePrereleaseFromSingle(s)
}

function parseLsBuildNum(raw?: string): number {
  if (!raw) return 0
  const concrete = unwrapConcreteVersion(raw) || raw.trim()
  const m = /(?:^|[-_.+])ls(\d+)(?:$|[-_.+])/i.exec(concrete)
  return m ? Number(m[1]) : 0
}

/** 判断标签是否属于预发布版本（含 3.0.0-beta.1 及 :beta / :rc / :next / :nightly 通道标签） */
export function isPrereleaseTagStr(tag?: string): boolean {
  if (!tag) return false
  if (parsePrereleaseFromRaw(tag).prerelease) return true
  const clean = tag.trim().split(' (')[0].trim()
  if (!clean) return false
  const lower = clean.toLowerCase()
  if (
    lower === 'latest' ||
    lower === 'stable' ||
    lower === 'release' ||
    lower === 'prod' ||
    lower === 'production' ||
    lower === 'main' ||
    lower === 'master'
  ) {
    return false
  }
  if (!/^\d/.test(lower) && !/^v\d/.test(lower) && RE_CHANNEL_PRERELEASE.test(lower)) {
    return true
  }
  return false
}

/** 逐段比较两个版本号大小（含预发布阶段顺序 3.0.0 > 3.0.0-rc.1 > 3.0.0-beta.2 > 3.0.0-beta.1）：a > b 返回正数，a < b 返回负数，无法比较或相等返回 0 */
export function compareNumericSegs(tagA?: string, tagB?: string): number {
  const segA = parseNumericSegs(tagA)
  const segB = parseNumericSegs(tagB)
  if (segA.length === 0 || segB.length === 0) return 0
  const maxLen = Math.max(segA.length, segB.length)
  for (let i = 0; i < maxLen; i++) {
    const na = Number(segA[i] ?? 0)
    const nb = Number(segB[i] ?? 0)
    if (na !== nb) return na - nb
  }
  const preA = parsePrereleaseFromRaw(tagA)
  const preB = parsePrereleaseFromRaw(tagB)
  if (preA.prerelease !== preB.prerelease) {
    return preA.prerelease ? -1 : 1
  }
  if (preA.prerelease && preB.prerelease) {
    if (preA.stage !== preB.stage) return preA.stage - preB.stage
    const pLen = Math.max(preA.nums.length, preB.nums.length)
    for (let i = 0; i < pLen; i++) {
      const pa = preA.nums[i] ?? 0
      const pb = preB.nums[i] ?? 0
      if (pa !== pb) return pa - pb
    }
  }
  const lsA = parseLsBuildNum(tagA)
  const lsB = parseLsBuildNum(tagB)
  if (lsA !== lsB) return lsA - lsB
  return 0
}

/** 提取 12 位小写镜像短哈希（去除 sha256: 前缀） */
export function shortImageHash12(raw?: string): string {
  if (!raw) return ''
  let s = raw.trim().toLowerCase()
  const colon = s.indexOf(':')
  if (colon >= 0) {
    s = s.slice(colon + 1).trim()
  }
  return s.length > 12 ? s.slice(0, 12) : s
}

/** 判断起止展示版本号是否属于“版本号未变、仅镜像重推”的同名版本展示 */
export function isSameDisplayVersion(
  curVer?: string,
  tgtVer?: string,
  placeholders?: string[],
): boolean {
  const a = (curVer ?? '').trim()
  const b = (tgtVer ?? '').trim()
  if (!a || !b) return false
  if (placeholders && placeholders.some((p) => p && (a === p || b === p))) {
    return false
  }
  return a.toLowerCase() === b.toLowerCase()
}

/** 从升级任务提取同口径的新旧 12 位镜像短哈希（优先 RepoDigest 对 RepoDigest，无 RepoDigest 时 ImageID 对 ImageID） */
export function resolveJobComparisonHashes(
  job: {
    oldRepoDigest?: string
    oldImageId?: string
    targetRepoDigest?: string
    newRepoDigest?: string
    newImageId?: string
  },
  fallbackOld?: string,
  fallbackNew?: string,
): { oldHash: string; newHash: string } {
  const oldRepo = shortImageHash12(job.oldRepoDigest)
  const newRepo = shortImageHash12(job.newRepoDigest || job.targetRepoDigest)
  if (oldRepo && newRepo && oldRepo !== newRepo) {
    return { oldHash: oldRepo, newHash: newRepo }
  }
  const oldImg = shortImageHash12(job.oldImageId)
  const newImg = shortImageHash12(job.newImageId)
  if (oldImg && newImg && oldImg !== newImg) {
    return { oldHash: oldImg, newHash: newImg }
  }
  return {
    oldHash: shortImageHash12(fallbackOld) || oldRepo || oldImg,
    newHash: shortImageHash12(fallbackNew) || newRepo || newImg,
  }
}
