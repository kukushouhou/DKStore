import { type CSSProperties, type ReactNode, useMemo } from 'react'
import { theme } from 'antd'

interface MarkdownNotesProps {
  content: string
  maxHeight?: number
  style?: CSSProperties
}

function sanitizeExternalHref(raw: string): string | null {
  const s = raw.trim()
  if (!s) return null
  try {
    const u = new URL(s)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') {
      return null
    }
    return u.toString()
  } catch {
    return null
  }
}

function decodeHtmlEntities(input: string): string {
  if (!input.includes('&')) return input
  return input
    .replace(/&rarr;/gi, '→')
    .replace(/&nbsp;/gi, ' ')
    .replace(/&quot;/gi, '"')
    .replace(/&#39;|&apos;/gi, "'")
    .replace(/&lt;/gi, '<')
    .replace(/&gt;/gi, '>')
    .replace(/&amp;/gi, '&')
}

interface InlineMatch {
  index: number
  length: number
  render: (key: string) => ReactNode
}

function findEarliestInlineMatch(src: string): InlineMatch | null {
  let best: InlineMatch | null = null

  const consider = (m: RegExpExecArray | null, build: (m: RegExpExecArray) => InlineMatch) => {
    if (!m) return
    const cand = build(m)
    if (!best || cand.index < best.index) {
      best = cand
    }
  }

  // 1. HTML 换行 <br> / <br/>
  consider(/<br\s*\/?>/i.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => <br key={key} />,
  }))

  // 2. Markdown 链接 [label](url)（支持内部含行内代码，如 [`fcc13e5`](https://...)）
  consider(/\[([^\]]+)\]\(([^)\s]+)\)/.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => {
      const href = sanitizeExternalHref(decodeHtmlEntities(m[2]))
      const inner = renderInline(m[1], `${key}-lbl`)
      if (!href) return <span key={key}>{inner}</span>
      return (
        <a key={key} href={href} target="_blank" rel="noopener noreferrer">
          {inner}
        </a>
      )
    },
  }))

  // 3. 安全 HTML 超链接 <a href="...">...</a>
  consider(/<a\s+[^>]*href=["']([^"']+)["'][^>]*>([\s\S]*?)<\/a>/i.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => {
      const href = sanitizeExternalHref(decodeHtmlEntities(m[1]))
      const inner = renderInline(m[2], `${key}-ha`)
      if (!href) return <span key={key}>{inner}</span>
      return (
        <a key={key} href={href} target="_blank" rel="noopener noreferrer">
          {inner}
        </a>
      )
    },
  }))

  // 4. 安全 HTML 行内包装标签 <strong> / <b> / <em> / <i> / <sub> / <code>
  consider(/<(strong|b|em|i|sub|code)>([\s\S]*?)<\/\1>/i.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => {
      const tag = m[1].toLowerCase()
      if (tag === 'code') {
        return (
          <code key={key} className="dk-md-code">
            {decodeHtmlEntities(m[2])}
          </code>
        )
      }
      const inner = renderInline(m[2], `${key}-ht`)
      if (tag === 'strong' || tag === 'b') return <strong key={key}>{inner}</strong>
      if (tag === 'em' || tag === 'i') return <em key={key}>{inner}</em>
      return (
        <span key={key} className="dk-md-sub">
          {inner}
        </span>
      )
    },
  }))

  // 5. Markdown 行内代码 `code`
  consider(/`([^`\n]+)`/.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => (
      <code key={key} className="dk-md-code">
        {m[1]}
      </code>
    ),
  }))

  // 6. 加粗斜体 ***text***
  consider(/\*\*\*([^*]+)\*\*\*/.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => (
      <strong key={key}>
        <em>{renderInline(m[1], `${key}-bi`)}</em>
      </strong>
    ),
  }))

  // 7. 加粗 **text**
  consider(/\*\*([^*]+)\*\*/.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => <strong key={key}>{renderInline(m[1], `${key}-b`)}</strong>,
  }))

  // 8. 斜体 *text*
  consider(/(?<!\*)\*([^*\s][^*]*?)\*(?!\*)/.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => <em key={key}>{renderInline(m[1], `${key}-i`)}</em>,
  }))

  // 9. 删除线 ~~text~~
  consider(/~~([^~]+)~~/.exec(src), (m) => ({
    index: m.index,
    length: m[0].length,
    render: (key) => <del key={key}>{renderInline(m[1], `${key}-del`)}</del>,
  }))

  // 10. 裸 URL (https://...)
  consider(/https?:\/\/[^\s<>[\]"'`]+/.exec(src), (m) => {
    let urlPart = m[0]
    while (urlPart.length > 0 && /[.,;:!?，。；：！？]$/.test(urlPart)) {
      urlPart = urlPart.slice(0, -1)
    }
    while (urlPart.endsWith(')') && (urlPart.match(/\(/g)?.length ?? 0) < (urlPart.match(/\)/g)?.length ?? 0)) {
      urlPart = urlPart.slice(0, -1)
    }
    return {
      index: m.index,
      length: urlPart.length,
      render: (key) => {
        const href = sanitizeExternalHref(urlPart)
        if (!href) return urlPart
        return (
          <a key={key} href={href} target="_blank" rel="noopener noreferrer">
            {urlPart}
          </a>
        )
      },
    }
  })

  return best
}

function renderInline(text: string, keyPrefix: string): ReactNode[] {
  const nodes: ReactNode[] = []
  let rest = text
  let idx = 0

  while (rest.length > 0) {
    const match = findEarliestInlineMatch(rest)
    if (!match || match.length <= 0) {
      nodes.push(decodeHtmlEntities(rest))
      break
    }
    if (match.index > 0) {
      nodes.push(decodeHtmlEntities(rest.slice(0, match.index)))
    }
    nodes.push(match.render(`${keyPrefix}-${idx}`))
    rest = rest.slice(match.index + match.length)
    idx += 1
  }

  return nodes
}

interface ParsedListItem {
  ordered: boolean
  text: string
  children: ParsedListItem[]
}

function measureIndent(line: string): number {
  let count = 0
  for (let i = 0; i < line.length; i += 1) {
    if (line[i] === '\t') count += 2
    else if (line[i] === ' ') count += 1
    else break
  }
  return count
}

function matchListLine(line: string): { indent: number; ordered: boolean; text: string } | null {
  const ul = /^(\s*)[-*+]\s+(.+)$/.exec(line)
  if (ul) {
    return { indent: measureIndent(ul[1]), ordered: false, text: ul[2].trim() }
  }
  const ol = /^(\s*)\d+\.\s+(.+)$/.exec(line)
  if (ol) {
    return { indent: measureIndent(ol[1]), ordered: true, text: ol[2].trim() }
  }
  return null
}

function renderListItems(items: ParsedListItem[], keyPrefix: string): ReactNode {
  if (items.length === 0) return null
  const isOrdered = items[0].ordered
  const Tag = isOrdered ? 'ol' : 'ul'
  return (
    <Tag key={keyPrefix} className={isOrdered ? 'dk-md-ol' : 'dk-md-ul'}>
      {items.map((item, i) => (
        <li key={`${keyPrefix}-${i}`}>
          {renderInline(item.text, `${keyPrefix}-${i}-txt`)}
          {item.children.length > 0 && renderListItems(item.children, `${keyPrefix}-${i}-sub`)}
        </li>
      ))}
    </Tag>
  )
}

function parsePipeRow(line: string): string[] {
  const trimmed = line.trim().replace(/^\|/, '').replace(/\|$/, '')
  return trimmed.split('|').map((c) => c.trim())
}

function isPipeDividerLine(line: string): boolean {
  const trimmed = line.trim()
  if (!trimmed.includes('|') && !trimmed.includes('-')) return false
  const cells = parsePipeRow(trimmed)
  return cells.length > 0 && cells.every((c) => /^:?-{3,}:?$/.test(c))
}

function parsePipeAlignments(line: string): Array<'left' | 'center' | 'right'> {
  return parsePipeRow(line).map((c) => {
    if (c.startsWith(':') && c.endsWith(':')) return 'center'
    if (c.endsWith(':')) return 'right'
    return 'left'
  })
}

function renderHtmlTableBlock(rawTableHtml: string, key: string): ReactNode {
  const parseCells = (rowHtml: string, cellTag: 'th' | 'td', rowKey: string) => {
    const re = new RegExp(`<${cellTag}([^>]*)>([\\s\\S]*?)<\\/${cellTag}>`, 'gi')
    const cells: ReactNode[] = []
    let m: RegExpExecArray | null
    let cIdx = 0
    while ((m = re.exec(rowHtml)) !== null) {
      const attrs = m[1] || ''
      const body = m[2] || ''
      const rsMatch = /rowspan=["']?(\d+)["']?/i.exec(attrs)
      const csMatch = /colspan=["']?(\d+)["']?/i.exec(attrs)
      const alMatch = /align=["']?(left|center|right)["']?/i.exec(attrs)
      const rowSpan = rsMatch ? Math.min(20, Math.max(1, Number(rsMatch[1]))) : undefined
      const colSpan = csMatch ? Math.min(20, Math.max(1, Number(csMatch[1]))) : undefined
      const textAlign = (alMatch?.[1]?.toLowerCase() as 'left' | 'center' | 'right' | undefined) ?? 'left'
      const CellTag = cellTag
      cells.push(
        <CellTag
          key={`${rowKey}-${cIdx}`}
          rowSpan={rowSpan}
          colSpan={colSpan}
          style={{ textAlign }}
        >
          {renderInline(body.trim(), `${rowKey}-${cIdx}-in`)}
        </CellTag>,
      )
      cIdx += 1
    }
    return cells
  }

  const headMatch = /<thead>([\s\S]*?)<\/thead>/i.exec(rawTableHtml)
  const bodyMatch = /<tbody>([\s\S]*?)<\/tbody>/i.exec(rawTableHtml)

  const renderRows = (sectionHtml: string, cellTag: 'th' | 'td', secKey: string) => {
    const trRe = /<tr[^>]*>([\s\S]*?)<\/tr>/gi
    const rows: ReactNode[] = []
    let rm: RegExpExecArray | null
    let rIdx = 0
    while ((rm = trRe.exec(sectionHtml)) !== null) {
      const cells = parseCells(rm[1], cellTag, `${secKey}-r${rIdx}`)
      if (cells.length > 0) {
        rows.push(<tr key={`${secKey}-r${rIdx}`}>{cells}</tr>)
      }
      rIdx += 1
    }
    return rows
  }

  const headRows = headMatch ? renderRows(headMatch[1], 'th', `${key}-th`) : []
  const bodySource = bodyMatch ? bodyMatch[1] : rawTableHtml
  const bodyRows = renderRows(bodySource, 'td', `${key}-tb`)

  if (headRows.length === 0 && bodyRows.length === 0) {
    return null
  }

  return (
    <div key={key} className="dk-md-table-wrap">
      <table>
        {headRows.length > 0 && <thead>{headRows}</thead>}
        {bodyRows.length > 0 && <tbody>{bodyRows}</tbody>}
      </table>
    </div>
  )
}

function parseMarkdownBlocks(markdown: string): ReactNode[] {
  const lines = markdown.replace(/\r\n|\r|\u2028|\u2029/g, '\n').split('\n')
  const blocks: ReactNode[] = []
  let i = 0
  let bIdx = 0

  while (i < lines.length) {
    const line = lines[i]
    const trimmed = line.trim()

    if (!trimmed) {
      i += 1
      continue
    }

    // 1. HTML <table>...</table> 块（兼容 GitHub Release 安装包选型表）
    if (/^<table[\s>]/i.test(trimmed)) {
      const buf: string[] = [line]
      i += 1
      if (!/<\/table>/i.test(line)) {
        while (i < lines.length) {
          buf.push(lines[i])
          if (/<\/table>/i.test(lines[i])) {
            i += 1
            break
          }
          i += 1
        }
      }
      const tbl = renderHtmlTableBlock(buf.join('\n'), `blk-${bIdx++}`)
      if (tbl) blocks.push(tbl)
      continue
    }

    // 2. 围栏代码块 ```
    if (/^```/.test(trimmed)) {
      const codeLines: string[] = []
      i += 1
      while (i < lines.length && !/^```/.test(lines[i].trim())) {
        codeLines.push(lines[i])
        i += 1
      }
      if (i < lines.length) i += 1
      blocks.push(
        <pre key={`blk-${bIdx++}`} className="dk-md-pre">
          <code>{codeLines.join('\n')}</code>
        </pre>,
      )
      continue
    }

    // 3. 水平分割线 --- / *** / ___
    if (/^(?:-{3,}|\*{3,}|_{3,})$/.test(trimmed)) {
      blocks.push(<hr key={`blk-${bIdx++}`} className="dk-md-hr" />)
      i += 1
      continue
    }

    // 4. 标题 # ~ ######
    const headingMatch = /^(#{1,6})\s+(.+)$/.exec(trimmed)
    if (headingMatch) {
      const level = headingMatch[1].length
      const hKey = `blk-${bIdx++}`
      const content = renderInline(headingMatch[2].trim(), `${hKey}-h`)
      if (level <= 2) {
        blocks.push(
          <h3 key={hKey} className="dk-md-h2">
            {content}
          </h3>,
        )
      } else if (level === 3) {
        blocks.push(
          <h3 key={hKey} className="dk-md-h3">
            {content}
          </h3>,
        )
      } else {
        blocks.push(
          <h4 key={hKey} className="dk-md-h4">
            {content}
          </h4>,
        )
      }
      i += 1
      continue
    }

    // 5. Markdown 管道表格
    if (trimmed.includes('|') && i + 1 < lines.length && isPipeDividerLine(lines[i + 1])) {
      const headers = parsePipeRow(line)
      const aligns = parsePipeAlignments(lines[i + 1])
      i += 2
      const rows: string[][] = []
      while (i < lines.length && lines[i].trim().includes('|') && lines[i].trim() !== '') {
        rows.push(parsePipeRow(lines[i]))
        i += 1
      }
      const tKey = `blk-${bIdx++}`
      blocks.push(
        <div key={tKey} className="dk-md-table-wrap">
          <table>
            <thead>
              <tr>
                {headers.map((h, c) => (
                  <th key={`${tKey}-h-${c}`} style={{ textAlign: aligns[c] ?? 'left' }}>
                    {renderInline(h, `${tKey}-h-${c}`)}
                  </th>
                ))}
              </tr>
            </thead>
            {rows.length > 0 && (
              <tbody>
                {rows.map((r, rIdx) => (
                  <tr key={`${tKey}-r-${rIdx}`}>
                    {headers.map((_, c) => (
                      <td
                        key={`${tKey}-r-${rIdx}-c-${c}`}
                        style={{ textAlign: aligns[c] ?? 'left' }}
                      >
                        {renderInline(r[c] ?? '', `${tKey}-r-${rIdx}-c-${c}`)}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            )}
          </table>
        </div>,
      )
      continue
    }

    // 6. 引用块 > ...
    if (/^>\s?/.test(trimmed)) {
      const quoteLines: string[] = []
      while (i < lines.length && /^>\s?/.test(lines[i].trim())) {
        quoteLines.push(lines[i].trim().replace(/^>\s?/, ''))
        i += 1
      }
      const qKey = `blk-${bIdx++}`
      blocks.push(
        <blockquote key={qKey} className="dk-md-quote">
          {renderInline(quoteLines.join(' '), `${qKey}-q`)}
        </blockquote>,
      )
      continue
    }

    // 7. 有序 / 无序及嵌套列表
    const firstItem = matchListLine(line)
    if (firstItem) {
      const rootItems: ParsedListItem[] = []
      const stack: Array<{ indent: number; items: ParsedListItem[] }> = [
        { indent: firstItem.indent, items: rootItems },
      ]

      while (i < lines.length) {
        const curLine = lines[i]
        const curTrim = curLine.trim()
        if (!curTrim) {
          if (i + 1 < lines.length && matchListLine(lines[i + 1])) {
            i += 1
            continue
          }
          break
        }
        const m = matchListLine(curLine)
        if (m) {
          while (stack.length > 1 && m.indent < stack[stack.length - 1].indent) {
            stack.pop()
          }
          const top = stack[stack.length - 1]
          if (m.indent >= top.indent + 2 && top.items.length > 0) {
            const parent = top.items[top.items.length - 1]
            const newEntry: ParsedListItem = {
              ordered: m.ordered,
              text: m.text,
              children: [],
            }
            parent.children.push(newEntry)
            stack.push({ indent: m.indent, items: parent.children })
          } else {
            top.items.push({
              ordered: m.ordered,
              text: m.text,
              children: [],
            })
          }
          i += 1
          continue
        }

        // 缩进续行归入上一列表项
        const contIndent = measureIndent(curLine)
        if (
          contIndent >= 2 &&
          !/^(?:#{1,6}\s|```|<table[\s>]|>{1}|(?:-{3,}|\*{3,}|_{3,})$)/i.test(curTrim)
        ) {
          const top = stack[stack.length - 1]
          if (top.items.length > 0) {
            top.items[top.items.length - 1].text += ` ${curTrim}`
            i += 1
            continue
          }
        }
        break
      }

      const listNode = renderListItems(rootItems, `blk-${bIdx++}`)
      if (listNode) blocks.push(listNode)
      continue
    }

    // 8. 普通段落（合并相邻正文行，保留行尾双空格换行）
    const paraLines: string[] = []
    while (i < lines.length) {
      const pl = lines[i]
      const pt = pl.trim()
      if (
        !pt ||
        /^```/.test(pt) ||
        /^<table[\s>]/i.test(pt) ||
        /^(?:-{3,}|\*{3,}|_{3,})$/.test(pt) ||
        /^#{1,6}\s+/.test(pt) ||
        /^>\s?/.test(pt) ||
        Boolean(matchListLine(pl)) ||
        (pt.includes('|') && i + 1 < lines.length && isPipeDividerLine(lines[i + 1]))
      ) {
        break
      }
      paraLines.push(pl)
      i += 1
    }

    if (paraLines.length > 0) {
      const pKey = `blk-${bIdx++}`
      const joined = paraLines
        .map((l, idx) =>
          idx < paraLines.length - 1 && / {2,}$/.test(l) ? `${l.trim()}<br/>` : l.trim(),
        )
        .join(' ')
      blocks.push(
        <p key={pKey} className="dk-md-p">
          {renderInline(joined, `${pKey}-p`)}
        </p>,
      )
    } else {
      i += 1
    }
  }

  return blocks
}

export default function MarkdownNotes({ content, maxHeight = 240, style }: MarkdownNotesProps) {
  const { token } = theme.useToken()
  const rendered = useMemo(() => parseMarkdownBlocks(content), [content])

  const cssVars = {
    '--dk-md-text': token.colorText,
    '--dk-md-text-sec': token.colorTextSecondary,
    '--dk-md-bg': token.colorFillAlter,
    '--dk-md-border': token.colorBorderSecondary,
    '--dk-md-code-bg': token.colorFillSecondary,
    '--dk-md-link': token.colorLink,
    '--dk-md-link-hover': token.colorLinkHover,
    '--dk-md-font-code': token.fontFamilyCode,
    borderRadius: token.borderRadius,
    fontSize: token.fontSizeSM,
    maxHeight,
    ...style,
  } as CSSProperties

  return (
    <div className="dk-md-notes" style={cssVars}>
      {rendered}
    </div>
  )
}
