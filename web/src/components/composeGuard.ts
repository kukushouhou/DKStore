import {
  expandComposeValue,
  extractSingleVarBinding,
  mergeDotEnvText,
  parseDotEnvText,
} from './configSync'

const SAMPLE_PLACEHOLDERS = new Set([
  'password',
  'secret',
  'secretkey',
  'changeme',
  'your_password',
  'your_secret',
  'example',
  '123456',
  'admin',
  'postgres',
  'root',
])

function findTopLevelTagColon(ref: string): number {
  let braceDepth = 0
  let lastSlash = -1
  let lastColon = -1
  for (let i = 0; i < ref.length; i++) {
    if (ref[i] === '$' && i + 1 < ref.length && ref[i + 1] === '{') {
      braceDepth++
      i++
      continue
    }
    if (ref[i] === '}' && braceDepth > 0) {
      braceDepth--
      continue
    }
    if (braceDepth === 0) {
      if (ref[i] === '/') lastSlash = i
      else if (ref[i] === ':') lastColon = i
    }
  }
  return lastColon > lastSlash ? lastColon : -1
}

export function normalizeImageRepo(imageRef: string): string {
  const withoutDigest = imageRef.trim().split('@')[0]
  const colonAfterSlash = findTopLevelTagColon(withoutDigest)
  const repoPath = colonAfterSlash >= 0 ? withoutDigest.slice(0, colonAfterSlash) : withoutDigest
  return repoPath
    .replace(/^docker\.io\/library\//, '')
    .replace(/^docker\.io\//, '')
    .replace(/^index\.docker\.io\/library\//, '')
    .replace(/^index\.docker\.io\//, '')
    .replace(/^library\//, '')
    .toLowerCase()
}

/**
 * 将 YAML 配置中对应容器的 image: 标签同步替换为当前选定的版本号：
 * 若该行 image 的 :tag 或整行镜像引用由单个 ${VAR} / ${VAR:-default} 控制，则优先更新 .env 中的变量值以保留原始模板引用。
 */
export function replaceComposeImageTagOrEnv(
  yamlContent: string,
  envContent: string,
  serviceImageRef: string,
  nextTag: string,
  targetServiceName?: string,
): { yaml: string; env: string } {
  if (!yamlContent || !nextTag.trim()) return { yaml: yamlContent, env: envContent }
  const targetTag = nextTag.trim()
  const envMap = parseDotEnvText(envContent)
  const targetRepo = normalizeImageRepo(serviceImageRef)
  const lines = yamlContent.split('\n')
  const imgRegex = /^(\s*image\s*:\s*)(["']?)([^\s#"']+)(["']?)(\s*(?:#.*)?\r?)$/i

  // 若指定了目标服务名，优先定位该服务块的行范围，避免多服务同仓库时误改兄弟服务
  let scopedStart = 0
  let scopedEnd = lines.length
  const wantSvc = (targetServiceName || '').trim()
  if (wantSvc) {
    let inServices = false
    let servicesIndent = -1
    let childKeyIndent = -1
    let foundStart = -1
    let foundEnd = lines.length
    const keyRegex = /^["']?([A-Za-z0-9._-]+)["']?\s*:(?:\s*(?:&[A-Za-z0-9._-]+\s*)?(?:\{.*\}\s*)?(?:#.*)?)?$/
    for (let i = 0; i < lines.length; i++) {
      const trimmed = lines[i].trim()
      if (!trimmed || trimmed.startsWith('#')) continue
      const indent = countYamlIndent(lines[i])
      if (!inServices) {
        if (/^services\s*:(?:\s*#.*)?$/.test(trimmed)) {
          inServices = true
          servicesIndent = indent
          childKeyIndent = -1
        }
        continue
      }
      if (indent <= servicesIndent) {
        if (foundStart >= 0 && foundEnd === lines.length) foundEnd = i
        inServices = false
        childKeyIndent = -1
        if (/^services\s*:(?:\s*#.*)?$/.test(trimmed)) {
          inServices = true
          servicesIndent = indent
        }
        continue
      }
      const m = keyRegex.exec(trimmed)
      if (!m) continue
      if (childKeyIndent < 0) childKeyIndent = indent
      if (indent === childKeyIndent) {
        if (foundStart >= 0 && foundEnd === lines.length) {
          foundEnd = i
          break
        }
        if (m[1] === wantSvc) {
          foundStart = i + 1
        }
      }
    }
    if (foundStart >= 0) {
      scopedStart = foundStart
      scopedEnd = foundEnd
    }
  }

  const matchIndices: number[] = []
  const allImageIndices: number[] = []

  for (let i = scopedStart; i < scopedEnd; i++) {
    const m = imgRegex.exec(lines[i])
    if (!m) continue
    allImageIndices.push(i)
    const expandedImg = expandComposeValue(m[3], envMap).value
    if (
      targetRepo &&
      (normalizeImageRepo(m[3]) === targetRepo || normalizeImageRepo(expandedImg) === targetRepo)
    ) {
      matchIndices.push(i)
    }
  }

  const indicesToUpdate =
    matchIndices.length > 0
      ? matchIndices
      : allImageIndices.length === 1
        ? allImageIndices
        : []

  if (indicesToUpdate.length === 0) return { yaml: yamlContent, env: envContent }

  const nextLines = [...lines]
  let nextEnv = envContent
  for (const idx of indicesToUpdate) {
    const m = imgRegex.exec(nextLines[idx])
    if (!m) continue
    const [, prefix, openQuote, rawRef, closeQuote, trailing] = m
    const withoutDigest = rawRef.split('@')[0]
    const wholeVarBound = extractSingleVarBinding(withoutDigest)
    if (wholeVarBound) {
      const expandedRef = expandComposeValue(withoutDigest, envMap).value.trim()
      const baseRef = (expandedRef || serviceImageRef || '').trim().split('@')[0]
      if (baseRef) {
        const expColonIdx = findTopLevelTagColon(baseRef)
        const baseRepo = expColonIdx >= 0 ? baseRef.slice(0, expColonIdx) : baseRef
        if (baseRepo) {
          nextEnv = mergeDotEnvText(nextEnv, { [wholeVarBound.name]: `${baseRepo}:${targetTag}` })
          continue
        }
      }
    }
    const colonIdx = findTopLevelTagColon(withoutDigest)
    if (colonIdx >= 0) {
      const tagExpr = withoutDigest.slice(colonIdx + 1).trim()
      const bound = extractSingleVarBinding(tagExpr)
      if (bound) {
        nextEnv = mergeDotEnvText(nextEnv, { [bound.name]: targetTag })
        continue
      }
    }
    const repoPart = colonIdx >= 0 ? withoutDigest.slice(0, colonIdx) : withoutDigest
    nextLines[idx] = `${prefix}${openQuote}${repoPart}:${targetTag}${closeQuote}${trailing}`
  }

  return { yaml: nextLines.join('\n'), env: nextEnv }
}

/** 将 YAML 配置中对应容器的 image: 标签同步替换为当前选定的版本号，保留原有注释与缩进 */
export function replaceComposeImageTag(
  yamlContent: string,
  serviceImageRef: string,
  nextTag: string,
): string {
  return replaceComposeImageTagOrEnv(yamlContent, '', serviceImageRef, nextTag).yaml
}

function countYamlIndent(line: string): number {
  let n = 0
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (ch === ' ') n += 1
    else if (ch === '\t') n += 2
    else break
  }
  return n
}

/** 按声明顺序提取 Compose YAML 中 services 块下的全部容器服务名称 */
export function parseComposeServiceNames(yamlContent: string): string[] {
  if (!yamlContent || !yamlContent.trim()) return []
  const lines = yamlContent.split(/\r?\n/)
  let inServices = false
  let servicesIndent = -1
  let childKeyIndent = -1
  const names: string[] = []
  const seen = new Set<string>()
  const keyRegex = /^["']?([A-Za-z0-9._-]+)["']?\s*:(?:\s*(?:&[A-Za-z0-9._-]+\s*)?(?:\{.*\}\s*)?(?:#.*)?)?$/

  for (const rawLine of lines) {
    const trimmed = rawLine.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const indent = countYamlIndent(rawLine)

    if (!inServices) {
      if (/^services\s*:(?:\s*#.*)?$/.test(trimmed)) {
        inServices = true
        servicesIndent = indent
        childKeyIndent = -1
      }
      continue
    }

    if (indent <= servicesIndent) {
      inServices = false
      childKeyIndent = -1
      if (/^services\s*:(?:\s*#.*)?$/.test(trimmed)) {
        inServices = true
        servicesIndent = indent
      }
      continue
    }

    const m = keyRegex.exec(trimmed)
    if (!m) continue
    if (childKeyIndent < 0) {
      childKeyIndent = indent
    }
    if (indent === childKeyIndent) {
      const svcName = m[1]
      if (svcName && !seen.has(svcName)) {
        seen.add(svcName)
        names.push(svcName)
      }
    }
  }

  return names
}

export interface ComposeServiceDiffOptions {
  effectiveOrigServices?: string[]
  extraFileServices?: string[]
}

export interface ComposeOverwriteRisks {
  missingPaths: string[]
  overwrittenSecrets: string[]
  missingServices: string[]
  addedServices: string[]
}

/** 提取原配置中的宿主机绝对挂载路径、敏感环境变量与容器集合，检测修改后的路径覆盖、密钥丢失与容器减少 */
export function detectComposeOverwriteRisks(
  origYaml: string,
  nextYaml: string,
  opts?: ComposeServiceDiffOptions,
): ComposeOverwriteRisks {
  if ((!origYaml.trim() && !(opts?.effectiveOrigServices?.length)) || !nextYaml.trim()) {
    return {
      missingPaths: [],
      overwrittenSecrets: [],
      missingServices: [],
      addedServices: [],
    }
  }

  const origServiceList =
    opts?.effectiveOrigServices && opts.effectiveOrigServices.length > 0
      ? Array.from(new Set(opts.effectiveOrigServices.map((s) => s.trim()).filter(Boolean)))
      : parseComposeServiceNames(origYaml)
  const nextPrimaryServices = parseComposeServiceNames(nextYaml)
  const extraServices = (opts?.extraFileServices ?? []).map((s) => s.trim()).filter(Boolean)

  let missingServices: string[] = []
  let addedServices: string[] = []
  if (origServiceList.length > 0 && (nextPrimaryServices.length > 0 || extraServices.length > 0)) {
    const effectiveNextList = Array.from(new Set([...nextPrimaryServices, ...extraServices]))
    const nextSet = new Set(effectiveNextList)
    const origSet = new Set(origServiceList)
    missingServices = origServiceList.filter((name) => !nextSet.has(name))
    addedServices = effectiveNextList.filter((name) => !origSet.has(name))
  }

  if (!origYaml.trim()) {
    return {
      missingPaths: [],
      overwrittenSecrets: [],
      missingServices,
      addedServices,
    }
  }

  const hostPaths = new Set<string>()
  const lines = origYaml.split(/\r?\n/)
  const volRegex = /^\s*-\s*["']?(\/[A-Za-z0-9._\-/]+):/
  const sourceRegex = /^\s*source:\s*["']?(\/[A-Za-z0-9._\-/]+)["']?\s*$/

  // NOTE: 覆盖风险检测为非阻塞辅助提示，保持轻量 ASCII/无引号正则扫描即可，不引入复杂全量 YAML 解析。
  for (const line of lines) {
    const m = volRegex.exec(line) || sourceRegex.exec(line)
    if (m && m[1]) {
      const p = m[1]
      if (p !== '/etc/localtime' && p !== '/etc/timezone') {
        hostPaths.add(p)
      }
    }
  }

  const missingPaths = [...hostPaths].filter((p) => !nextYaml.includes(p))

  const secretEntries = new Map<string, string>()
  const envListRegex =
    /^\s*-\s*([A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|KEY|TOKEN)[A-Z0-9_]*)\s*=\s*(.+?)\s*$/i
  const envMapRegex =
    /^\s*([A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|KEY|TOKEN)[A-Z0-9_]*)\s*:\s*(.+?)\s*$/i

  // NOTE: 覆盖风险检测为非阻塞辅助提示，保持轻量 ASCII/无引号正则扫描即可，不引入复杂全量 YAML 解析。
  for (const line of lines) {
    const m = envListRegex.exec(line) || envMapRegex.exec(line)
    if (m && m[1] && m[2]) {
      const key = m[1]
      const val = m[2].replace(/^["']|["']$/g, '').trim()
      if (val && !val.startsWith('${') && !SAMPLE_PLACEHOLDERS.has(val.toLowerCase())) {
        secretEntries.set(key, val)
      }
    }
  }

  const overwrittenSecrets: string[] = []
  for (const [key, origVal] of secretEntries) {
    if (!nextYaml.includes(origVal)) {
      overwrittenSecrets.push(key)
    }
  }

  return { missingPaths, overwrittenSecrets, missingServices, addedServices }
}
