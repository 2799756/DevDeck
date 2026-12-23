// 纯前端安全渲染工具：Markdown 渲染与 ANSI 终端日志着色，严格转义 HTML 防 XSS。

// 文件夹统一使用琥珀色，文件按名称和扩展名选择图标配色。
export function fileIconTone(name: string, isDir: boolean): string {
  const key = name.toLowerCase()
  if (isDir) return 'amber'
  if (/^(package(-lock)?\.json|\.git.*|yarn\.lock|pnpm-lock\.yaml)$/.test(key)) return 'red'
  if (/^(vite|webpack|rollup|vitest)\.config\.|^\.env(\.|$)/.test(key)) return 'purple'
  if (/^(license|copying)(\.|$)/.test(key)) return 'amber'
  if (/(_test\.go|\.(test|spec)\.[cm]?[jt]sx?)$/.test(key)) return 'green'
  if (/(\.go|^go\.(mod|sum|work))$/.test(key)) return 'cyan'
  if (/\.(md|mdx)$/.test(key)) return 'purple'
  if (/\.(vue|sh|bash|sql)$/.test(key)) return 'green'
  if (/\.(js|jsx|mjs|cjs|json|jsonc|yaml|yml|toml)$/.test(key)) return 'amber'
  if (/\.(ts|tsx|mts|cts|py|ps1|c|cpp|h)$/.test(key)) return 'blue'
  if (/\.(html?|xml|java|rs|svelte)$/.test(key)) return 'red'
  if (/\.(css|scss|sass|less|cs|php)$/.test(key)) return 'purple'
  if (/\.(svg|png|jpe?g|gif|webp|ico|avif)$/.test(key)) return 'pink'
  return 'slate'
}

export function escapeHtml(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

// 仅解码本机盘符 URI，避免 URL 规范化吞掉越界路径段。
function localFilePath(value: string): string {
  const match = /^file:\/\/(?:localhost)?\/([a-z]:\/[^?#]+)$/i.exec(value.replace(/&#39;/g, "'"))
  if (!match) return ''
  try {
    const path = decodeURIComponent(match[1].replace(/&amp;/g, '&'))
    const parts = path.slice(3).split('/')
    if (parts.some(part => !part || /[ .]$|[\\:*?"<>|\x00-\x1f]/.test(part))) return ''
    return escapeHtml(path)
  } catch {
    return ''
  }
}

// 输入已转义，只将完整的盘符文件路径缩写为文件名，保留原路径供打开与复制。
function localFileButton(value: string, label = '', location = ''): string {
  const path = value.replace(/\\/g, '/')
  if (!/^[a-z]:\//i.test(path) || /[\x00-\x1f:*?"<>|]|&(?:lt|gt|quot);/.test(path.slice(3))) return ''
  const parts = path.slice(3).split('/')
  if (parts.some(part => !part || /[ .]$/.test(part))) return ''
  const name = parts[parts.length - 1]
  if (!label && !/\.[\p{L}\d_-]+$/u.test(name)) return ''
  return `<button type="button" class="projectLink" data-local-file="${path}" title="${path.replace(/\//g, '\\')}">${label || name + location}</button>`
}

// 仅识别常见文件扩展名，避免将版本号、网址和普通代码变成项目链接。
export function previewableChatFile(path: string): boolean {
  return /\.(md|markdown|txt|log|go|mod|sum|tsx?|jsx?|[cm]js|vue|css|scss|html?|jsonc?|ya?ml|toml|xml|ini|sql|py|java|rs|c|cpp|h|cs|ps1|sh|bat|cmd)$/i.test(path)
}

// 分离源码行列号，兼容 Windows 盘符前多出的斜杠。
function chatFileTarget(value: string) {
  const location = value.match(/(?:#L[1-9]\d*(?:C\d+)?(?:-L?\d+(?:C\d+)?)?|:[1-9]\d*(?::\d+|-\d+)?)$/i)?.[0] || ''
  const path = value.slice(0, value.length - location.length).replace(/^\/(?=[a-z]:[\\/])/i, '')
  return { path, location }
}

// 项目链接保留原文中的行列号，悬停只显示文件路径。
function chatFileButton(value: string): string {
  const { path: target, location } = chatFileTarget(value)
  if (/^file:/i.test(target)) return localFileButton(localFilePath(target), '', location)
  if (/^[a-z]:[\\/]/i.test(target)) return localFileButton(target, '', location)
  const path = target.replace(/\\/g, '/').replace(/^\.\//, '')
  if (!/^[\p{L}\d_.-]+(?:\/[\p{L}\d_.-]+)*$/u.test(path) || path.split('/').some(part => /[.]$/.test(part))) return ''
  if (!previewableChatFile(path) && !/\.(exe|pdf|png|jpe?g|gif|webp)$/i.test(path)) return ''
  return `<button type="button" class="projectLink" data-project-file="${path}" title="${path}">${value}</button>`
}

// 将行内 Markdown（代码、粗体、斜体、删除线、安全链接）转换为受控 HTML。
function inlineMarkdown(raw: string, session: number): string {
  const tokens: string[] = []
  const stash = (html: string) => {
    const id = `\x00T${tokens.length}\x00`
    tokens.push(html)
    return id
  }
  let text = escapeHtml(raw)
  // 先保护行内代码，避免内部符号被二次格式化。
  const codeLabels = new Map<string, string>()
  text = text.replace(/`([^`\n]+)`/g, (_, code: string) => {
    const token = stash(chatFileButton(code) || `<code class="inlineCode">${code}</code>`)
    codeLabels.set(token, code)
    return token
  })
  // 识别本地路径，保留代码和网络链接，图片只通过受控接口加载。
  text = text.replace(/!?\[([^\]\n]*)\]\(((?:[^()\n]|\([^()\n]*\))+)\)/g, (original, label: string, value: string) => {
    const { path: target, location } = chatFileTarget(value)
    label = label.replace(/\x00T\d+\x00/g, token => codeLabels.get(token) ?? '')
    if (/^file:/i.test(target)) {
      const local = localFilePath(target)
      if (!local) return original
      return stash(localFileButton(local, label || local.split('/').pop(), location))
    }
    const path = target.replace(/\\/g, '/').replace(/^\.\//, '')
    const relative = path.replace(/^[a-z]:\//i, '')
    if (/[:?#\x00]/.test(relative) || relative.split('/').some(part => !part || part === '.' || part === '..') || !relative.includes('.')) return original
    const caption = label || relative.split('/').pop()
    if (/\.(png|jpe?g|gif|webp)$/i.test(path)) {
      const encoded = encodeURIComponent(path.replace(/&#39;/g, "'").replace(/&amp;/g, '&'))
      return stash(`<button type="button" class="chatPreview" title="点击放大"><img loading="lazy" decoding="async" src="/api/chat-preview?session=${session}&amp;path=${encoded}" alt="${caption}"><span>${caption}</span></button>`)
    }
    if (/^[a-z]:\//i.test(path)) return stash(localFileButton(path, label, location) || original)
    return stash(`<button type="button" class="projectLink" data-project-file="${path}" title="${path}">${caption}</button>`)
  })
  // 仅允许 http/https 链接，避免 javascript: 等协议注入。
  text = text.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label: string, url: string) =>
    stash(`<a href="${url}" target="_blank" rel="noopener noreferrer">${label}</a>`),
  )
  // 普通正文以空白或标点为界，含空格的路径可用行内代码包裹。
  text = text.replace(/(^|[\s（(：，。*])((?:(?:file:\/\/(?:localhost)?\/|\/)?[a-z]:[\\/])?[^\s\x00，。；！？、（）()*<>|":]+?\.[\w-]+(?:#L[\dCL-]+|:\d+(?:[:-]\d+)?)?)(?=$|[\s\x00，。；！？、）)*,;]|\.(?:\s|$))/gi,
    (all, prefix, path) => {
      const button = chatFileButton(path)
      return button ? prefix + stash(button) : all
    })
  text = text.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>')
  text = text.replace(/~~([^~\n]+)~~/g, '<del>$1</del>')
  text = text.replace(/(^|[^\w])\*([^*\n]+)\*(?!\w)/g, '$1<em>$2</em>')
  return text.replace(/\x00T(\d+)\x00/g, (_, i: string) => tokens[Number(i)] ?? '')
}

function isTableRow(line: string): boolean {
  const t = line.trim()
  return t.includes('|') && /^\|?.+\|.+\|?$/.test(t)
}

function isTableSep(line: string): boolean {
  const t = line.trim().replace(/^\|/, '').replace(/\|$/, '')
  const cells = t.split('|').map(c => c.trim())
  return cells.length >= 2 && cells.every(c => /^:?-{2,}:?$/.test(c))
}

function splitTableCells(line: string): string[] {
  return line.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(c => c.trim())
}

const CODE_KEYWORDS = new Set([
  'as', 'async', 'await', 'bool', 'boolean', 'break', 'byte', 'case', 'catch', 'chan', 'char', 'class',
  'const', 'continue', 'def', 'default', 'defer', 'delete', 'do', 'double', 'elif', 'else', 'enum', 'export',
  'extends', 'fallthrough', 'false', 'final', 'finally', 'float', 'float32', 'float64', 'for', 'from', 'func',
  'function', 'go', 'goto', 'if', 'implements', 'import', 'in', 'int', 'int32', 'int64', 'interface', 'is',
  'lambda', 'let', 'long', 'make', 'map', 'new', 'nil', 'None', 'null', 'number', 'object', 'package', 'pass',
  'private', 'protected', 'public', 'raise', 'range', 'readonly', 'return', 'select', 'self', 'static',
  'string', 'struct', 'super', 'switch', 'this', 'throw', 'throws', 'true', 'True', 'False', 'try', 'type',
  'typeof', 'uint', 'uint32', 'uint64', 'undefined', 'var', 'void', 'while', 'with', 'yield',
  'SELECT', 'FROM', 'WHERE', 'JOIN', 'LEFT', 'RIGHT', 'INNER', 'ON', 'GROUP', 'BY', 'ORDER', 'LIMIT',
  'INSERT', 'INTO', 'VALUES', 'UPDATE', 'SET', 'DELETE', 'CREATE', 'TABLE', 'INDEX', 'AND', 'OR', 'NOT',
])

const HIGHLIGHT_LANGS = new Set([
  'go', 'golang', 'ts', 'tsx', 'typescript', 'js', 'jsx', 'javascript', 'cjs', 'mjs',
  'json', 'java', 'py', 'python', 'sh', 'bash', 'shell', 'ps1', 'powershell', 'css', 'scss', 'sql', 'yaml', 'yml', 'diff', 'patch',
])

// 轻量安全语法高亮：单遍扫描源码并先转义 HTML，零外部依赖。
export function highlightCode(raw: string, lang: string): string {
  const norm = (lang || '').trim().toLowerCase()
  if (!raw || !HIGHLIGHT_LANGS.has(norm)) return escapeHtml(raw)
  if (norm === 'diff' || norm === 'patch') {
    return raw
      .split('\n')
      .map(line => {
        const esc = escapeHtml(line)
        if (line.startsWith('+') && !line.startsWith('+++')) return `<span class="tok-add">${esc}</span>`
        if (line.startsWith('-') && !line.startsWith('---')) return `<span class="tok-del">${esc}</span>`
        if (line.startsWith('@@')) return `<span class="tok-fn">${esc}</span>`
        return esc
      })
      .join('\n')
  }
  const hashComment = norm === 'py' || norm === 'python' || norm === 'sh' || norm === 'bash' || norm === 'shell' || norm === 'ps1' || norm === 'powershell' || norm === 'yaml' || norm === 'yml'
  const sqlComment = norm === 'sql'
  const tokenRe = hashComment
    ? /(#[^\n]*|"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|`(?:\\.|[^`\\])*`|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g
    : sqlComment
      ? /(--[^\n]*|\/\*[\s\S]*?\*\/|'(?:''|[^'])*'|"(?:\\.|[^"\\\n])*"|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g
      : /(\/\/[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\\n])*"|'(?:\\.|[^'\\\n])*'|`(?:\\.|[^`\\])*`|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g
  let out = ''
  let last = 0
  let m: RegExpExecArray | null
  while ((m = tokenRe.exec(raw)) !== null) {
    if (m.index > last) out += escapeHtml(raw.slice(last, m.index))
    const tok = m[0]
    const esc = escapeHtml(tok)
    if (tok.startsWith('//') || tok.startsWith('/*') || (hashComment && tok.startsWith('#')) || (sqlComment && tok.startsWith('--'))) {
      out += `<span class="tok-com">${esc}</span>`
    } else if (tok[0] === '"' || tok[0] === "'" || tok[0] === '`') {
      if (norm === 'json') {
        let k = tokenRe.lastIndex
        while (k < raw.length && (raw.charCodeAt(k) === 32 || raw.charCodeAt(k) === 9 || raw.charCodeAt(k) === 10 || raw.charCodeAt(k) === 13)) k++
        if (raw[k] === ':') {
          out += `<span class="tok-prop">${esc}</span>`
        } else {
          out += `<span class="tok-str">${esc}</span>`
        }
      } else {
        out += `<span class="tok-str">${esc}</span>`
      }
    } else if (/^\d/.test(tok)) {
      out += `<span class="tok-num">${esc}</span>`
    } else if (CODE_KEYWORDS.has(tok) || (sqlComment && CODE_KEYWORDS.has(tok.toUpperCase()))) {
      out += `<span class="tok-kw">${esc}</span>`
    } else if (/^[A-Z][A-Za-z0-9_]*$/.test(tok)) {
      out += `<span class="tok-type">${esc}</span>`
    } else if (raw[tokenRe.lastIndex] === '(') {
      out += `<span class="tok-fn">${esc}</span>`
    } else {
      out += esc
    }
    last = tokenRe.lastIndex
  }
  if (last < raw.length) out += escapeHtml(raw.slice(last))
  return out
}

// 轻量安全的 Markdown 渲染器，兼容流式未闭合代码块、语法高亮与长代码块折叠。
export function renderMarkdown(source: string, session = 0, allowRun = false): string {
  return markdownBlocks(source, session, undefined, allowRun).join('')
}

// 只允许明确标注终端语言的单行命令，排除提示符、注释和隐藏控制字符。
function commandButton(lang: string, code: string, session: number): string {
  const line = code.trim()
  if (!line || /[\x00-\x1f\x7f-\x9f\u200b-\u200f\u2028-\u202e\u2066-\u2069\ufeff]/.test(code) ||
      /^(?:#|::|rem(?:\s|$)|\$\s|PS [^>]*>|[a-z]:\\[^>]*>)/i.test(line)) return ''
  const kind = lang.toLowerCase()
  const shell = /^(powershell|pwsh|ps1)$/.test(kind) ? 'powershell'
    : /^(cmd|bat|batch)$/.test(kind) ? 'cmd'
    : /^(bash|sh|gitbash|git-bash)$/.test(kind) ? 'gitbash'
    : kind === 'shell' ? 'default' : ''
  if (!shell) return ''
  return `<button type="button" class="codeRunBtn" data-shell="${shell}" data-session="${session}" title="在当前项目终端执行">▶ 执行</button>`
}

// 每条流只复用解析器确认的完整块，切换会话或正文被替换时从头解析。
export function createMarkdownStream() {
  let owner = 0
  let prefix = ''
  let stable: string[] = []
  return (source: string, session: number) => {
    const text = source.replace(/\r\n?/g, '\n')
    if (owner !== session || !text.startsWith(prefix)) {
      owner = session
      prefix = ''
      stable = []
    }
    const boundary = { chars: 0, blocks: 0 }
    const tail = markdownBlocks(text.slice(prefix.length), session, boundary)
    const result = stable.concat(tail)
    if (boundary.chars) {
      prefix = text.slice(0, prefix.length + boundary.chars)
      stable = result.slice(0, stable.length + boundary.blocks)
    }
    return result
  }
}

// 只提交完整块，保留列表内部的空行以便后续说明和代码块继续归属当前项。
function markdownBlocks(source: string, session: number, boundary?: {chars:number; blocks:number}, allowRun = false, depth = 0): string[] {
  const renderInline = (raw: string) => inlineMarkdown(raw, session)
  if (!source) return []
  const lines = source.replace(/\r\n?/g, '\n').split('\n')
  const out: string[] = []
  let i = 0
  let committed = 0

  while (i < lines.length) {
    const line = lines[i]
    const trimmed = line.trim()

    // 空行跳过。
    if (!trimmed) {
      i++
      if (boundary && i < lines.length) {
        while (committed < i) boundary.chars += lines[committed++].length + 1
        boundary.blocks = out.length
      }
      continue
    }

    // 围栏代码块（支持未闭合流式输出）。
    const fence = trimmed.match(/^(`{3,}|~{3,})\s*([a-zA-Z0-9_+#.-]*)\s*$/)
    if (fence) {
      const marker = fence[1][0]
      const minLen = fence[1].length
      const lang = fence[2] || ''
      const body: string[] = []
      let closed = false
      i++
      while (i < lines.length) {
        const close = lines[i].trim()
        if (close.length >= minLen && close.split('').every(ch => ch === marker)) {
          closed = true
          i++
          break
        }
        body.push(lines[i])
        i++
      }
      const rawCode = body.join('\n')
      const runBtn = allowRun && closed ? commandButton(lang, rawCode, session) : ''
      const lineCount = body.length
      const collapsible = lineCount > 18
      const langTag = lang ? `<span class="codeLang">${escapeHtml(lang)}</span>` : '<span class="codeLang">code</span>'
      const toggleBtn = collapsible
        ? `<button type="button" class="codeToggleBtn" data-toggle-code="${lineCount}">展开全部 (${lineCount} 行)</button>`
        : ''
      out.push(
        `<div class="codeBlock${collapsible ? ' isCollapsed' : ''}"><div class="codeBar">${langTag}<div class="codeBarActs">${toggleBtn}${runBtn}<button type="button" class="codeCopyBtn" data-copy-code="${escapeHtml(rawCode)}">复制代码</button></div></div><pre><code>${highlightCode(rawCode, lang)}</code></pre></div>`,
      )
      continue
    }

    // 标题 h1-h4。
    const heading = trimmed.match(/^(#{1,4})\s+(.+)$/)
    if (heading) {
      const level = heading[1].length
      out.push(`<h${level} class="mdH${level}">${renderInline(heading[2])}</h${level}>`)
      i++
      continue
    }

    // 分割线。
    if (/^(-{3,}|\*{3,}|_{3,})$/.test(trimmed)) {
      out.push('<hr class="mdHr">')
      i++
      continue
    }

    // 表格。
    if (i + 1 < lines.length && isTableRow(line) && isTableSep(lines[i + 1])) {
      const headers = splitTableCells(line)
      i += 2
      const rows: string[][] = []
      while (i < lines.length && lines[i].trim() && isTableRow(lines[i])) {
        rows.push(splitTableCells(lines[i]))
        i++
      }
      const thead = `<thead><tr>${headers.map(h => `<th>${renderInline(h)}</th>`).join('')}</tr></thead>`
      const tbody = `<tbody>${rows
        .map(r => `<tr>${headers.map((_, idx) => `<td>${renderInline(r[idx] ?? '')}</td>`).join('')}</tr>`)
        .join('')}</tbody>`
      const copyBtn = '<button type="button" class="tableCopyBtn iconBtn xs" title="复制表格" aria-label="复制表格"><svg viewBox="0 0 20 20" aria-hidden="true"><rect x="7" y="7" width="10" height="10" rx="2"/><path d="M4 13H3a1 1 0 0 1-1-1V4a2 2 0 0 1 2-2h8a1 1 0 0 1 1 1v1"/></svg></button>'
      out.push(`<div class="mdTableBlock"><div class="mdTableWrap"><table class="mdTable">${thead}${tbody}</table></div>${copyBtn}</div>`)
      continue
    }

    // 引用块。
    if (/^>\s?/.test(trimmed)) {
      const quoteLines: string[] = []
      while (i < lines.length && /^>\s?/.test(lines[i].trim())) {
        quoteLines.push(lines[i].trim().replace(/^>\s?/, ''))
        i++
      }
      out.push(`<blockquote class="mdQuote">${quoteLines.map(renderInline).join('<br>')}</blockquote>`)
      continue
    }

    // 无序列表 / 任务清单。
    if (/^[-*+]\s+/.test(trimmed)) {
      const items: string[] = []
      while (i < lines.length && /^\s*[-*+]\s+/.test(lines[i])) {
        const content = lines[i].replace(/^\s*[-*+]\s+/, '')
        const task = content.match(/^\[([ xX])\]\s+(.+)$/)
        if (task) {
          const checked = task[1].toLowerCase() === 'x'
          items.push(`<li class="mdTask ${checked ? 'done' : ''}"><span class="mdBox">${checked ? '✓' : ''}</span><span>${renderInline(task[2])}</span></li>`)
        } else {
          items.push(`<li>${renderInline(content)}</li>`)
        }
        i++
      }
      out.push(`<ul class="mdList">${items.join('')}</ul>`)
      continue
    }

    // 保留分段的起始编号，同级条目由浏览器递增，缩进内容沿用块渲染器。
    const ordered = /^(\s*)(\d+)[.)]\s+/
    const first = line.match(ordered)
    if (first) {
      const items: string[] = []
      const start = Number(first[2])
      const attr = start !== 1 && Number.isSafeInteger(start) ? ` start="${start}"` : ''
      while (i < lines.length) {
        const marker = lines[i].match(ordered)
        if (!marker || marker[1] !== first[1]) break
        const content = lines[i++].slice(marker[0].length)
        const children: string[] = []
        let fenceMarker = ''
        while (i < lines.length) {
          const next = lines[i]
          // 围栏内的空行和未缩进代码都属于原代码块，避免误识别成列表或正文。
          if (fenceMarker) {
            const close = next.trim()
            if (close.length >= fenceMarker.length && close.split('').every(ch => ch === fenceMarker[0])) fenceMarker = ''
            children.push(next.slice(Math.min(next.length - next.trimStart().length, marker[0].length)))
            i++
            continue
          }
          if (!next.trim()) {
            if (children.length) children.push('')
            i++
            continue
          }
          const indent = next.length - next.trimStart().length
          if (depth >= 8 || indent <= marker[1].length) break
          fenceMarker = next.trim().match(/^(`{3,}|~{3,})\s*[a-zA-Z0-9_+#.-]*$/)?.[1] || ''
          children.push(next.slice(Math.min(indent, marker[0].length)))
          i++
        }
        const nested = children.length ? markdownBlocks(children.join('\n'), session, undefined, allowRun, depth + 1).join('') : ''
        items.push(`<li>${renderInline(content)}${nested}</li>`)
      }
      out.push(`<ol class="mdList"${attr}>${items.join('')}</ol>`)
      continue
    }

    // 普通段落：合并相邻普通文本行。
    const para: string[] = []
    while (
      i < lines.length &&
      lines[i].trim() &&
      !/^(`{3,}|~{3,})/.test(lines[i].trim()) &&
      !/^#{1,4}\s+/.test(lines[i].trim()) &&
      !/^>\s?/.test(lines[i].trim()) &&
      !/^\s*[-*+]\s+/.test(lines[i]) &&
      !/^\s*\d+[.)]\s+/.test(lines[i]) &&
      !/^(-{3,}|\*{3,}|_{3,})$/.test(lines[i].trim()) &&
      !(i + 1 < lines.length && isTableRow(lines[i]) && isTableSep(lines[i + 1]))
    ) {
      para.push(lines[i])
      i++
    }
    // 不完整或不支持的围栏标记按普通文本消费，防止流式解析停在同一行。
    if (!para.length) para.push(lines[i++])
    // 连续预览并排显示，窄窗口自动换行。
    const body = para.map(renderInline).join('<br>').replace(/(<\/button>)(?:\s*·\s*|<br>)(?=<button type="button" class="chatPreview")/g, '$1 ')
    out.push(`<p class="mdP">${body}</p>`)
  }

  return out
}

// 去除 ANSI 控制码用于纯文本搜索、复制和过滤。
export function stripAnsiText(input: string): string {
  if (!input || !input.includes('\x1b')) return input
  return input
    .replace(/\x1b\[[0-9;?]*[ -/]*[@-~]/g, '')
    .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, '')
}

const JSON_LEVEL_RE = /"level"\s*:\s*"?(fatal|crit(?:ical)?|error|err|warn(?:ing)?|info|debug|trace|10|20|30|40|50|60)"?/i
const KV_LEVEL_RE = /(?:^|\s)(?:level|lvl)\s*=\s*"?(fatal|crit(?:ical)?|error|err|warn(?:ing)?|info|debug|trace)"?(?:\s|$)/i
const BRACKET_LEVEL_RE = /^\s*(?:\[?(?:\d{4}[-/]\d{2}[-/]\d{2}[T ])?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\]?\s*)?[\[\(<]?\s*(FATAL|CRIT(?:ICAL)?|SEVERE|ERROR|ERR!|WARN(?:ING)?|INFO|DEBUG|TRACE)\s*[\]\)>:]?(?:\s|$)/i
const TS_PREFIX_RE = /^\s*\[?(?:\d{4}[-/]\d{2}[-/]\d{2}[T ])?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\]?\s+/

const BENIGN_ZERO_RE = /\b(?:0\s+(?:errors?|err|warnings?|warns?|failed|failures?|exceptions?)|(?:errors?|err|warnings?|failed|failures?|(?:error|err|fail(?:ure)?|warn(?:ing)?)_(?:count|num|total))\s*[:=]\s*0|no\s+(?:errors?|warnings?|failures?|exceptions?)|(?:without|zero)\s+(?:errors?|warnings?))\b/gi
const BENIGN_SYMBOL_RE = /\b[A-Za-z0-9_]*Error(?:Boundary|Handler|Fallback|Page|View|Modal|Toast|Icon|Codes?|Types?|Message|Schema|Config)\b/g
const BENIGN_CODE_RE = /\bif\s+err\s*!=\s*nil\b/gi
const BENIGN_HTTP2XX_RE = /\b(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+\/\S*error\S*\s+(?:HTTP\/\S+\s+)?[23]\d\d\b/gi
const FATAL_OVERRIDE_RE = /panic:|build failure|caused by:|traceback \(most recent call last\)|\b[A-Za-z0-9_.]*Exception\s*:/i
const ERROR_LINE_RE = /\b(?:fatal|severe|panic|critical)\b|\bERROR\b|\bERR!\b|\b(?:[a-z0-9_.]*Exception|SyntaxError|TypeError|ReferenceError|RangeError|URIError|EvalError|AggregateError|AssertionError|RuntimeError|ValueError|KeyError|ImportError|ModuleNotFoundError|AttributeError|OSError|IOError|FileNotFoundError)\b|build failure|caused by:|traceback \(most recent call last\)|\berror\s*[:\[]|\berror\b|\bfailed\b|失败|错误|异常/i
const WARN_LINE_RE = /\bwarn(?:ing)?\b|警告/i
const CONTINUATION_RE = /^(?:Caused by:|Suppressed:|\.\.\.\s+\d+\s+(?:more|common frames omitted)|During handling of the above exception|The above exception was the direct cause|goroutine\s+\d+\s+\[|created by\s+|at\s+[A-Za-z0-9_$.<>]+\()/

// 将日志框架级别名与 Pino 数值级别规范化为渲染级别。
function normalizeLogLevelToken(token: string): '' | 'err' | 'warn' {
  const k = token.trim().toLowerCase()
  if (k === 'fatal' || k === 'crit' || k === 'critical' || k === 'severe' || k === 'error' || k === 'err' || k === 'err!' || k === '50' || k === '60') return 'err'
  if (k === 'warn' || k === 'warning' || k === '40') return 'warn'
  return ''
}

// 精准判定单行日志级别，优先结构化级别并过滤 0 errors / ErrorBoundary 等常见误报。
export function classifyLogText(clean: string): { level: '' | 'err' | 'warn'; explicit: boolean } {
  const trimmed = clean.trim()
  if (!trimmed) return { level: '', explicit: false }
  const jsonM = JSON_LEVEL_RE.exec(trimmed)
  if (jsonM) {
    const level = normalizeLogLevelToken(jsonM[1])
    if (!level && FATAL_OVERRIDE_RE.test(trimmed)) return { level: 'err', explicit: true }
    return { level, explicit: true }
  }
  const kvM = KV_LEVEL_RE.exec(trimmed)
  if (kvM) {
    const level = normalizeLogLevelToken(kvM[1])
    if (!level && FATAL_OVERRIDE_RE.test(trimmed)) return { level: 'err', explicit: true }
    return { level, explicit: true }
  }
  const brM = BRACKET_LEVEL_RE.exec(trimmed)
  if (brM) {
    const level = normalizeLogLevelToken(brM[1])
    if (!level && FATAL_OVERRIDE_RE.test(trimmed)) return { level: 'err', explicit: true }
    return { level, explicit: true }
  }
  const scrubbed = trimmed
    .replace(BENIGN_ZERO_RE, ' ')
    .replace(BENIGN_SYMBOL_RE, ' ')
    .replace(BENIGN_CODE_RE, ' ')
    .replace(BENIGN_HTTP2XX_RE, ' ')
  if (ERROR_LINE_RE.test(scrubbed)) return { level: 'err', explicit: false }
  if (WARN_LINE_RE.test(scrubbed)) return { level: 'warn', explicit: false }
  return { level: '', explicit: false }
}

// 判断某行是否属于前一条日志记录的多行堆栈或缩进续行。
export function isLogContinuationText(clean: string, explicit: boolean, hasPrev: boolean): boolean {
  if (!hasPrev || explicit || !clean.trim()) return false
  if (TS_PREFIX_RE.test(clean)) return false
  if (clean.startsWith('\t') || clean.startsWith('  ')) return true
  return CONTINUATION_RE.test(clean.trim())
}

const ANSI_FG_CLASS: Record<number, string> = {
  30: 'ansi-black',
  31: 'ansi-red',
  32: 'ansi-green',
  33: 'ansi-yellow',
  34: 'ansi-blue',
  35: 'ansi-magenta',
  36: 'ansi-cyan',
  37: 'ansi-white',
  90: 'ansi-bright-black',
  91: 'ansi-bright-red',
  92: 'ansi-bright-green',
  93: 'ansi-bright-yellow',
  94: 'ansi-bright-blue',
  95: 'ansi-bright-magenta',
  96: 'ansi-bright-cyan',
  97: 'ansi-bright-white',
}

const ANSI_BG_CLASS: Record<number, string> = {
  40: 'ansi-bg-black',
  41: 'ansi-bg-red',
  42: 'ansi-bg-green',
  43: 'ansi-bg-yellow',
  44: 'ansi-bg-blue',
  45: 'ansi-bg-magenta',
  46: 'ansi-bg-cyan',
  47: 'ansi-bg-white',
  100: 'ansi-bg-bright-black',
  101: 'ansi-bg-bright-red',
  102: 'ansi-bg-bright-green',
  103: 'ansi-bg-bright-yellow',
  104: 'ansi-bg-bright-blue',
  105: 'ansi-bg-bright-magenta',
  106: 'ansi-bg-bright-cyan',
  107: 'ansi-bg-bright-white',
}

const ANSI_256_STD_NAMES = [
  'black', 'red', 'green', 'yellow', 'blue', 'magenta', 'cyan', 'white',
  'bright-black', 'bright-red', 'bright-green', 'bright-yellow', 'bright-blue', 'bright-magenta', 'bright-cyan', 'bright-white',
] as const

// 将 xterm 256 色 0–15 映射为主题适配的语义 CSS 类，避免亮/暗主题下硬编码颜色隐身。
function ansi256StdClass(index: number, isFg: boolean): string {
  const n = Math.trunc(index)
  if (!Number.isFinite(n) || n < 0 || n > 15) return ''
  return (isFg ? 'ansi-' : 'ansi-bg-') + ANSI_256_STD_NAMES[n]
}

// 将 xterm 256 色扩展色（16–255）安全转换为十六进制颜色值。
function ansi256Hex(index: number): string {
  const n = Math.trunc(index)
  if (!Number.isFinite(n) || n < 16 || n > 255) return ''
  if (n >= 232) {
    const v = (8 + (n - 232) * 10).toString(16).padStart(2, '0')
    return '#' + v + v + v
  }
  const c = n - 16
  const steps = [0, 95, 135, 175, 215, 255]
  const r = steps[Math.floor(c / 36)].toString(16).padStart(2, '0')
  const g = steps[Math.floor((c % 36) / 6)].toString(16).padStart(2, '0')
  const b = steps[c % 6].toString(16).padStart(2, '0')
  return '#' + r + g + b
}

// 将 24 位真彩色通道严格限定为 0–255 整数，杜绝样式注入。
function ansiRgbColor(r: number, g: number, b: number): string {
  const clamp = (v: number) => Math.max(0, Math.min(255, Math.trunc(Number(v) || 0)))
  return `rgb(${clamp(r)},${clamp(g)},${clamp(b)})`
}

export type AnsiState = {
  fg: string
  fgStyle: string
  bg: string
  bgStyle: string
  bold: boolean
  dim: boolean
  italic: boolean
  underline: boolean
  inverse: boolean
  strike: boolean
}

// 创建初始 ANSI 样式状态，可用于跨行延续。
export function createAnsiState(): AnsiState {
  return { fg: '', fgStyle: '', bg: '', bgStyle: '', bold: false, dim: false, italic: false, underline: false, inverse: false, strike: false }
}

function ansiStateToRender(s: AnsiState): { cls: string; style: string } {
  const cls = [
    s.fg, s.bg,
    s.bold ? 'ansi-bold' : '',
    s.dim ? 'ansi-dim' : '',
    s.italic ? 'ansi-italic' : '',
    s.underline ? 'ansi-underline' : '',
    s.inverse ? 'ansi-inverse' : '',
    s.strike ? 'ansi-strike' : '',
  ].filter(Boolean).join(' ')
  const styleParts: string[] = []
  if (s.fgStyle) styleParts.push('color:' + s.fgStyle)
  if (s.bgStyle) styleParts.push('background-color:' + s.bgStyle)
  return { cls, style: styleParts.join(';') }
}

const FILE_EXTS = 'go|ts|tsx|js|jsx|cjs|mjs|vue|java|kt|py|rs|css|scss|html|json|yaml|yml|toml|sql|xml|ps1|sh|cs|cpp|c|h'
const FILE_LOC_RE = new RegExp(
  `(?<![\\p{L}\\p{N}_/\\\\.:-])([\\p{L}\\p{N}_.-]+(?:[\\\\/][\\p{L}\\p{N}_.-]+)*\\.(?:${FILE_EXTS})):(\\d{1,6})(?::\\d{1,4})?` +
  `|(?<![\\p{L}\\p{N}_/\\\\.:-])([\\p{L}\\p{N}_.-]+(?:[\\\\/][\\p{L}\\p{N}_.-]+)*\\.(?:${FILE_EXTS}))\\((\\d{1,6})(?:,\\d{1,4})?\\)` +
  `|File (["'])([\\p{L}\\p{N}_.-]+(?:[\\\\/][\\p{L}\\p{N}_.-]+)*\\.py)\\5, line (\\d{1,6})` +
  `|([a-zA-Z]:[\\\\/][^\\s<>|":*?]+\\.(?:${FILE_EXTS}))(?::(\\d{1,6})(?::\\d{1,4})?|\\((\\d{1,6})(?:,\\d{1,4})?\\))` +
  `|(http:\\/\\/(?:localhost|127\\.0\\.0\\.1):[1-9]\\d{0,4}(?:\\/[^\\s"'<>)]*)?)`,
  'giu',
)

// 将属于当前项目根目录内的绝对路径收敛为安全相对路径，越界路径一律拒绝。
function resolveProjectAbsFile(absPath: string, projectDir?: string): string {
  if (!projectDir) return ''
  const normRoot = projectDir.replace(/\\/g, '/').replace(/\/+$/, '')
  const normPath = absPath.replace(/\\/g, '/')
  if (!normRoot || normPath.length <= normRoot.length + 1) return ''
  if (!normPath.toLowerCase().startsWith(normRoot.toLowerCase() + '/')) return ''
  const rel = normPath.slice(normRoot.length + 1)
  if (!rel || rel.split('/').some(seg => !seg || seg === '.' || seg === '..')) return ''
  return rel
}

// 根据纯文本偏移记录颜色与修饰符变化，支持 16/256/真彩色、背景色与跨行状态延续。
function ansiStyles(raw: string, state: AnsiState) {
  const initial = ansiStateToRender(state)
  const marks: { at: number; cls: string; style: string }[] = []
  if (initial.cls || initial.style) marks.push({ at: 0, ...initial })
  if (!raw.includes('\x1b')) return marks
  let removed = 0
  for (const match of raw.matchAll(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[([0-9;?]*)[ -/]*([@-~])/g)) {
    const at = match.index! - removed
    removed += match[0].length
    if (match[2] !== 'm') continue
    const rawCodes = match[1]
    const codes = rawCodes === '' ? [0] : rawCodes.split(';').map(n => (n === '' ? 0 : Number(n)))
    for (let i = 0; i < codes.length; i++) {
      const c = codes[i]
      if (c === 0) {
        state.fg = state.fgStyle = state.bg = state.bgStyle = ''
        state.bold = state.dim = state.italic = state.underline = state.inverse = state.strike = false
      } else if (c === 1) state.bold = true
      else if (c === 2) state.dim = true
      else if (c === 3) state.italic = true
      else if (c === 4) state.underline = true
      else if (c === 7) state.inverse = true
      else if (c === 9) state.strike = true
      else if (c === 22) { state.bold = false; state.dim = false }
      else if (c === 23) state.italic = false
      else if (c === 24) state.underline = false
      else if (c === 27) state.inverse = false
      else if (c === 29) state.strike = false
      else if (c === 39) { state.fg = ''; state.fgStyle = '' }
      else if (c === 49) { state.bg = ''; state.bgStyle = '' }
      else if (c === 38 || c === 48) {
        const isFg = c === 38
        const mode = codes[i + 1]
        if (mode === 5 && i + 2 < codes.length) {
          const idx = codes[i + 2]
          const stdCls = ansi256StdClass(idx, isFg)
          if (stdCls) {
            if (isFg) { state.fg = stdCls; state.fgStyle = '' }
            else { state.bg = stdCls; state.bgStyle = '' }
          } else {
            const hex = ansi256Hex(idx)
            if (isFg) { state.fg = ''; state.fgStyle = hex }
            else { state.bg = ''; state.bgStyle = hex }
          }
          i += 2
        } else if (mode === 2 && i + 4 < codes.length) {
          const rgb = ansiRgbColor(codes[i + 2], codes[i + 3], codes[i + 4])
          if (isFg) { state.fg = ''; state.fgStyle = rgb }
          else { state.bg = ''; state.bgStyle = rgb }
          i += 4
        } else {
          i += mode === 2 ? 4 : 2
        }
      } else if (ANSI_FG_CLASS[c]) {
        state.fg = ANSI_FG_CLASS[c]
        state.fgStyle = ''
      } else if (ANSI_BG_CLASS[c]) {
        state.bg = ANSI_BG_CLASS[c]
        state.bgStyle = ''
      }
    }
    marks.push({ at, ...ansiStateToRender(state) })
  }
  return marks
}

export type CompiledLogMatcher = {
  active: boolean
  error: string
  test(clean: string): boolean
  ranges(clean: string): [number, number][]
  excluded(clean: string): boolean
}

// 统一编译搜索词、正则表达式、大小写及反向排除词，避免非法正则抛出异常。
export function compileLogSearch(
  query: string,
  opts: { caseSensitive?: boolean; regex?: boolean; exclude?: string } = {},
): CompiledLogMatcher {
  const rawQuery = (query || '').trim()
  const caseSensitive = !!opts.caseSensitive
  const useRegex = !!opts.regex
  const excludeTerms: string[] = []
  let includeQuery = rawQuery

  if (opts.exclude?.trim()) {
    for (const part of opts.exclude.trim().split(/\s+/)) {
      if (part) excludeTerms.push(caseSensitive ? part : part.toLowerCase())
    }
  }
  // 非正则模式下支持 Google 风格 `-noise` 排除词。
  if (!useRegex && rawQuery) {
    const kept: string[] = []
    for (const token of rawQuery.split(/\s+/)) {
      if (token.length > 1 && token.startsWith('-')) {
        excludeTerms.push(caseSensitive ? token.slice(1) : token.slice(1).toLowerCase())
      } else if (token) {
        kept.push(token)
      }
    }
    if (excludeTerms.length > 0 && kept.length !== rawQuery.split(/\s+/).length) {
      includeQuery = kept.join(' ')
    }
  }

  const excluded = (clean: string) => {
    if (!excludeTerms.length) return false
    const hay = caseSensitive ? clean : clean.toLowerCase()
    return excludeTerms.some(term => hay.includes(term))
  }

  if (!includeQuery) {
    return { active: false, error: '', test: () => true, ranges: () => [], excluded }
  }

  if (useRegex) {
    if (includeQuery.length > 200) {
      return { active: false, error: '正则表达式过长（最多 200 字符）', test: () => true, ranges: () => [], excluded }
    }
    try {
      const re = new RegExp(includeQuery, caseSensitive ? 'g' : 'gi')
      return {
        active: true,
        error: '',
        test: clean => {
          re.lastIndex = 0
          return re.test(clean)
        },
        ranges: clean => {
          const hits: [number, number][] = []
          re.lastIndex = 0
          let m: RegExpExecArray | null
          let guard = 0
          while ((m = re.exec(clean)) !== null && guard++ < 256) {
            if (m[0].length === 0) {
              re.lastIndex++
              continue
            }
            hits.push([m.index, m.index + m[0].length])
          }
          return hits
        },
        excluded,
      }
    } catch {
      return { active: false, error: '正则表达式语法无效', test: () => true, ranges: () => [], excluded }
    }
  }

  const needle = caseSensitive ? includeQuery : includeQuery.toLowerCase()
  return {
    active: true,
    error: '',
    test: clean => (caseSensitive ? clean : clean.toLowerCase()).includes(needle),
    ranges: clean => {
      const hay = caseSensitive ? clean : clean.toLowerCase()
      const hits: [number, number][] = []
      let from = 0
      while (hits.length < 256) {
        const at = hay.indexOf(needle, from)
        if (at < 0) break
        hits.push([at, at + needle.length])
        from = at + needle.length
      }
      return hits
    },
    excluded,
  }
}

export type ParsedJsonLog = {
  level?: '' | 'err' | 'warn'
  time?: string
  msg: string
  fields: { key: string; value: string }[]
  readonly pretty: string
}

// 仅在展开单条结构化 JSON 日志时按需美化，避免大量日志急切序列化占用内存。
export function formatJsonLogPretty(clean: string): string {
  const trimmed = clean.trim()
  if (!trimmed) return ''
  try {
    return JSON.stringify(JSON.parse(trimmed), null, 2)
  } catch {
    return trimmed
  }
}

// 识别结构化单行 JSON 日志并提取摘要字段，美化文本按需惰性计算。
export function parseJsonLogLine(clean: string): ParsedJsonLog | null {
  const trimmed = clean.trim()
  if (trimmed.length < 6 || trimmed.length > 16384 || trimmed[0] !== '{' || trimmed[trimmed.length - 1] !== '}') return null
  try {
    const obj = JSON.parse(trimmed)
    if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return null
    const entries = Object.entries(obj as Record<string, unknown>)
    if (entries.length < 2 && !('msg' in obj || 'message' in obj || 'error' in obj || 'err' in obj)) return null
    const rawLevel = obj.level ?? obj.lvl ?? obj.severity
    const level = rawLevel != null ? normalizeLogLevelToken(String(rawLevel)) : undefined
    const rawTime = obj.time ?? obj.timestamp ?? obj.ts ?? obj['@timestamp']
    const time = rawTime != null ? String(rawTime) : undefined
    const rawMsg = obj.msg ?? obj.message ?? obj.error ?? obj.err ?? ''
    const msg = typeof rawMsg === 'string' ? rawMsg : rawMsg ? JSON.stringify(rawMsg) : ''
    const skip = new Set(['level', 'lvl', 'severity', 'time', 'timestamp', 'ts', '@timestamp', 'msg', 'message'])
    const fields: { key: string; value: string }[] = []
    for (const [key, val] of entries) {
      if (skip.has(key) || val === undefined) continue
      const text = typeof val === 'string' ? val : JSON.stringify(val)
      fields.push({ key, value: text.length > 80 ? text.slice(0, 77) + '…' : text })
      if (fields.length >= 8) break
    }
    return {
      level,
      time,
      msg,
      fields,
      get pretty() {
        return formatJsonLogPretty(trimmed)
      },
    }
  } catch {
    return null
  }
}

// 按纯文本偏移将 ANSI 颜色、搜索高亮、项目文件与本机地址链接无损合成为安全 HTML。
export function renderAnsiLineHtml(
  raw: string,
  clean: string,
  matcher: CompiledLogMatcher,
  linkFiles: boolean,
  projectDir?: string,
  ansiState: AnsiState = createAnsiState(),
): string {
  if (!clean) return '&nbsp;'
  const styles = ansiStyles(raw, ansiState)
  const hits = matcher.active ? matcher.ranges(clean) : []
  let hitIdx = 0
  let pos = 0
  let styleIdx = 0
  let curCls = ''
  let curStyle = ''
  let html = ''

  function emit(end: number) {
    while (pos < end) {
      while (styleIdx < styles.length && styles[styleIdx].at <= pos) {
        curCls = styles[styleIdx].cls
        curStyle = styles[styleIdx].style
        styleIdx++
      }
      while (hitIdx < hits.length && hits[hitIdx][1] <= pos) hitIdx++
      const curHit = hits[hitIdx]
      const marked = !!curHit && pos >= curHit[0] && pos < curHit[1]
      const nextHitStop = curHit ? (marked ? curHit[1] : curHit[0]) : end
      const stop = Math.min(end, styles[styleIdx]?.at ?? end, nextHitStop)
      if (stop <= pos) break
      let part = escapeHtml(clean.slice(pos, stop))
      if (marked) part = '<mark class="logHit">' + part + '</mark>'
      if (curCls || curStyle) {
        const clsAttr = curCls ? ' class="' + curCls + '"' : ''
        const styAttr = curStyle ? ' style="' + curStyle + '"' : ''
        html += '<span' + clsAttr + styAttr + '>' + part + '</span>'
      } else {
        html += part
      }
      pos = stop
    }
  }

  if (linkFiles && (clean.includes(':') || clean.includes('(') || clean.includes('File '))) {
    FILE_LOC_RE.lastIndex = 0
    for (const m of clean.matchAll(FILE_LOC_RE)) {
      const url = m[11]
      if (url) {
        emit(m.index!)
        const safeUrl = escapeHtml(url)
        html += '<button type="button" class="logUrlLink" data-open-url="' + safeUrl + '" title="在浏览器打开 ' + safeUrl + '">'
        emit(m.index! + m[0].length)
        html += '</button>'
        continue
      }
      let file = ''
      let line = ''
      if (m[1]) {
        file = m[1].replace(/\\/g, '/').replace(/^\.\//, '')
        line = m[2]
      } else if (m[3]) {
        file = m[3].replace(/\\/g, '/').replace(/^\.\//, '')
        line = m[4]
      } else if (m[6]) {
        file = m[6].replace(/\\/g, '/').replace(/^\.\//, '')
        line = m[7]
      } else if (m[8]) {
        file = resolveProjectAbsFile(m[8], projectDir)
        line = m[9] || m[10] || ''
      }
      if (!file || file.split('/').includes('..') || Number(line) < 1) continue
      emit(m.index!)
      const path = escapeHtml(file)
      html += '<button type="button" class="logFileLink" data-open-file="' + path + '" data-open-line="' + line + '" title="定位 ' + path + ':' + line + '">'
      emit(m.index! + m[0].length)
      html += '</button>'
    }
  }
  emit(clean.length)
  return html
}

export type ErrorGroup = {
  signature: string
  count: number
  sample: string
}

export type LogRenderOptions = {
  levelFilter?: 'all' | 'err' | 'warn' | 'warnOnly' | 'info'
  foldDuplicates?: boolean
  linkFiles?: boolean
  sinceMinutes?: number
  nowMs?: number
  caseSensitive?: boolean
  regex?: boolean
  exclude?: string
  filterMode?: 'filter' | 'find'
  contextLines?: number
  projectDir?: string
}

const LOG_FULL_TIME_RE = /\b(\d{4})[-/](\d{2})[-/](\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:[.,](\d+))?(Z|[+-]\d{2}:?\d{2})?(?!\d)/
const LOG_HMS_RE = /\b([01]\d|2[0-3]):([0-5]\d):([0-5]\d)\b/

// 从日志行解析本机时间戳，用于按时间窗口筛选，无法解析时返回 null。
export function parseLogTimestamp(line: string, nowMs: number): number | null {
  const full = LOG_FULL_TIME_RE.exec(line)
  if (full) {
    const normalized = full[1]+'-'+full[2]+'-'+full[3]+'T'+full[4]+':'+full[5]+':'+full[6]+'.'+(full[7] || '').padEnd(3,'0').slice(0,3)+(full[8] || '')
    const ms = Date.parse(normalized)
    return Number.isFinite(ms) ? ms : null
  }
  const hms = LOG_HMS_RE.exec(line)
  if (hms) {
    const d = new Date(nowMs)
    d.setHours(Number(hms[1]), Number(hms[2]), Number(hms[3]), 0)
    // 跨午夜日志（比当前时间晚超过 10 分钟）自动归入前一日。
    if (d.getTime() - nowMs > 10 * 60_000) d.setDate(d.getDate() - 1)
    return d.getTime()
  }
  return null
}

export type RenderedLogs = {
  html: string
  plain: string
  total: number
  matched: number
  visible: number
  errorCount: number
  warnCount: number
  errorGroups: ErrorGroup[]
  regexError?: string
}

// 折叠仅忽略时间差异，避免合并端口、状态码或路径不同的输出。
export function withoutTimestamp(line: string): string {
  return line
    .replace(/^\s*(\[?)(?:\d{4}[-/]\d{2}[-/]\d{2}[T ])?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\]?\s*/, '')
}

// 错误聚合允许归并相似的地址，不影响可复制的原始行。
export function errorSignature(line: string): string {
  return withoutTimestamp(line)
    .replace(/0x[0-9a-fA-F]+/g, '0x*')
    .replace(/\b\d{3,}\b/g, '#')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, 140)
}

// 渲染带完整 ANSI 颜色、精准级别、堆栈续行、错误聚合、重复折叠与路径定位的日志文本。
export function renderAnsiLogs(
  raw: string,
  query = '',
  errorsOnly = false,
  maxLines = 2500,
  opts: LogRenderOptions = {},
): RenderedLogs {
  if (!raw) return { html: '', plain: '', total: 0, matched: 0, visible: 0, errorCount: 0, warnCount: 0, errorGroups: [] }
  const allLines = raw.replace(/\r\n/g, '\n').split('\n')
  if (!allLines.at(-1)) allLines.pop()
  const matcher = compileLogSearch(query, opts)
  const levelFilter = errorsOnly ? 'err' : (opts.levelFilter || 'all')
  const foldDuplicates = !!opts.foldDuplicates
  const linkFiles = !!opts.linkFiles
  const filterMode = opts.filterMode || 'filter'
  const sinceMinutes = opts.sinceMinutes && opts.sinceMinutes > 0 ? opts.sinceMinutes : 0
  const nowMs = opts.nowMs ?? Date.now()
  const cutoffMs = sinceMinutes ? nowMs - sinceMinutes * 60_000 : 0
  let lastTimeInRange = true
  let prevLevel: '' | 'err' | 'warn' = ''
  let hasPrev = false
  // 复制和检索保留全部匹配文本，渲染信息只保留最后一屏的行。
  const plain: string[] = []
  const capacity = maxLines > 0 ? maxLines : allLines.length
  const kept: { raw: string; clean: string; level: '' | 'err' | 'warn'; continuation: boolean; repeat: number; no: number }[] = []
  const groupMap = new Map<string, ErrorGroup>()
  let errorCount = 0
  let warnCount = 0
  for (const [index, line] of allLines.entries()) {
    const clean = stripAnsiText(line)
    if (cutoffMs) {
      const ts = parseLogTimestamp(clean, nowMs)
      if (ts !== null) lastTimeInRange = ts >= cutoffMs
      if (!lastTimeInRange) {
        hasPrev = false
        prevLevel = ''
        continue
      }
    }
    const cls = classifyLogText(clean)
    const continuation = isLogContinuationText(clean, cls.explicit, hasPrev)
    const level: '' | 'err' | 'warn' = continuation && !cls.level && prevLevel ? prevLevel : cls.level
    hasPrev = true
    prevLevel = level

    if (level === 'err' && !continuation) {
      errorCount++
      const sig = errorSignature(clean) || clean.slice(0, 80)
      const hit = groupMap.get(sig)
      if (hit) hit.count++
      else if (groupMap.size < 32) groupMap.set(sig, { signature: sig, count: 1, sample: clean.slice(0, 180) })
    } else if (level === 'warn' && !continuation) {
      warnCount++
    }
    if (matcher.excluded(clean)) continue
    if (levelFilter === 'err' && level !== 'err') continue
    if (levelFilter === 'warn' && level !== 'warn' && level !== 'err') continue
    if (levelFilter === 'warnOnly' && level !== 'warn') continue
    if (levelFilter === 'info' && (level === 'err' || level === 'warn')) continue
    if (filterMode === 'filter' && matcher.active && !matcher.test(clean)) continue

    if (foldDuplicates && kept.length > 0 && clean.trim() !== '') {
      const prev = kept[(plain.length - 1) % capacity]
      if (prev.no + prev.repeat === index + 1 && prev.level === level && withoutTimestamp(prev.clean) === withoutTimestamp(clean)) {
        prev.repeat++
        continue
      }
    }
    kept[plain.length % capacity] = { raw: line, clean, level, continuation, repeat: 1, no: index + 1 }
    plain.push(clean)
  }
  const start = plain.length > capacity ? plain.length % capacity : 0
  const sliced = start ? kept.slice(start).concat(kept.slice(0, start)) : kept
  const ansiState = createAnsiState()
  const html = sliced
    .map(item => {
      const cls = [
        'logLine',
        item.level ? `log-${item.level}` : '',
        item.continuation ? 'log-cont' : '',
      ].filter(Boolean).join(' ')
      const badge = item.repeat > 1 ? `<span class="logRepeatTag">×${item.repeat}</span>` : ''
      return `<div class="${cls}" data-line="${item.no}">${renderAnsiLineHtml(item.raw, item.clean, matcher, linkFiles, opts.projectDir, ansiState)}${badge}</div>`
    })
    .join('')
  const errorGroups = [...groupMap.values()].sort((a, b) => b.count - a.count).slice(0, 8)
  return {
    html,
    plain: plain.join('\n'),
    total: allLines.length,
    matched: plain.length,
    visible: sliced.length,
    errorCount,
    warnCount,
    errorGroups,
    regexError: matcher.error || undefined,
  }
}

export type AgentMeta = {
  id: string
  name: string
  vendor: string
  short: string
  defaultModel: string
}

const AGENT_META_MAP: Record<string, AgentMeta> = {
  Codex: { id: 'Codex', name: 'Codex', vendor: 'OpenAI', short: 'Codex', defaultModel: '自动（Codex 默认）' },
  'Claude Code': { id: 'Claude Code', name: 'Claude Code', vendor: 'Anthropic', short: 'Claude', defaultModel: '自动（Claude 默认）' },
  Antigravity: { id: 'Antigravity', name: 'Antigravity', vendor: 'Google', short: 'Antigravity', defaultModel: '自动（Antigravity 默认）' },
}

// 固定内置品牌矢量图标（无动态拼接，安全可控）。
const AGENT_ICON_SVG: Record<string, string> = {
  Codex:
    '<svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M22.28 9.82a5.98 5.98 0 0 0-.52-4.91 6.05 6.05 0 0 0-6.51-2.9A6.07 6.07 0 0 0 4.98 4.18a5.98 5.98 0 0 0-4 2.9 6.05 6.05 0 0 0 .74 7.1 5.98 5.98 0 0 0 .51 4.91 6.05 6.05 0 0 0 6.51 2.9A5.98 5.98 0 0 0 13.26 24a6.06 6.06 0 0 0 5.77-4.21 5.99 5.99 0 0 0 4-2.9 6.06 6.06 0 0 0-.75-7.07zM13.26 22.43a4.48 4.48 0 0 1-2.88-1.04l.14-.08 4.78-2.76a.8.8 0 0 0 .39-.68v-6.74l2.02 1.17a.07.07 0 0 1 .04.05v5.58a4.5 4.5 0 0 1-4.49 4.5zM3.6 18.3a4.47 4.47 0 0 1-.54-3.01l.14.09 4.78 2.76a.77.77 0 0 0 .78 0l5.84-3.37v2.33a.08.08 0 0 1-.03.06L9.74 19.95a4.5 4.5 0 0 1-6.14-1.65zM2.34 7.9a4.49 4.49 0 0 1 2.37-1.97V11.6a.77.77 0 0 0 .39.68l5.81 3.35-2.02 1.17a.08.08 0 0 1-.07 0l-4.83-2.79A4.5 4.5 0 0 1 2.34 7.9zm16.6 3.86-5.83-3.39 2.02-1.16a.08.08 0 0 1 .07 0l4.83 2.79a4.49 4.49 0 0 1-.68 8.1v-5.67a.79.79 0 0 0-.41-.67zm2.01-3.02-.14-.09-4.77-2.78a.78.78 0 0 0-.79 0L9.41 9.23V6.9a.07.07 0 0 1 .03-.06l4.83-2.79a4.5 4.5 0 0 1 6.68 4.66zM8.31 12.86 6.29 11.7a.08.08 0 0 1-.04-.06V6.07a4.5 4.5 0 0 1 7.38-3.45l-.14.08-4.78 2.76a.8.8 0 0 0-.39.68zm1.1-2.37 2.6-1.5 2.6 1.5v3l-2.6 1.5-2.6-1.5z"/></svg>',
  'Claude Code':
    '<svg viewBox="0 0 24 24" fill="none" aria-hidden="true"><g stroke="currentColor" stroke-width="2.1" stroke-linecap="round"><line x1="12" y1="2.4" x2="12" y2="21.6"/><line x1="2.4" y1="12" x2="21.6" y2="12"/><line x1="4.7" y1="5.6" x2="19.3" y2="18.4"/><line x1="19.3" y1="5.6" x2="4.7" y2="18.4"/><line x1="8.1" y1="3.3" x2="15.9" y2="20.7"/><line x1="15.9" y1="3.3" x2="8.1" y2="20.7"/></g><circle cx="12" cy="12" r="2.7" fill="currentColor"/></svg>',
  Antigravity:
    '<svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M10.8 2.2c.65 5.2 4.55 9.1 9.75 9.75-5.2.65-9.1 4.55-9.75 9.75-.65-5.2-4.55-9.1-9.75-9.75 5.2-.65 9.1-4.55 9.75-9.75Z"/><path d="M19.3 2.3c.25 1.75 1.55 3.05 3.3 3.3-1.75.25-3.05 1.55-3.3 3.3-.25-1.75-1.55-3.05-3.3-3.3 1.75-.25 3.05-1.55 3.3-3.3Z" opacity=".88"/></svg>',
  DevDeck:
    '<svg viewBox="0 0 20 20" fill="none" aria-hidden="true"><rect x="2.5" y="2.5" width="6.5" height="6.5" rx="1.8" fill="currentColor"/><rect x="11" y="2.5" width="6.5" height="6.5" rx="1.8" fill="currentColor" opacity=".35"/><rect x="2.5" y="11" width="6.5" height="6.5" rx="1.8" fill="currentColor" opacity=".35"/><rect x="11" y="11" width="6.5" height="6.5" rx="1.8" fill="#10b981"/></svg>',
}

// 获取 Agent 品牌展示元数据。
export function agentMeta(name: string): AgentMeta {
  const key = (name || '').trim()
  return AGENT_META_MAP[key] || { id: key, name: key || 'DevDeck', vendor: '', short: key || 'DevDeck', defaultModel: '自动（默认模型）' }
}

// 获取对应 Agent 的矢量品牌图标 SVG。
export function agentIconSvg(name: string): string {
  const key = (name || '').trim()
  return AGENT_ICON_SVG[key] || AGENT_ICON_SVG.DevDeck
}

const MODEL_ALIASES: Record<string, string> = {
  sonnet: 'Claude Sonnet',
  opus: 'Claude Opus',
  haiku: 'Claude Haiku',
  'codex-mini-latest': 'Codex Mini',
}

const MODEL_WORDS: Record<string, string> = {
  gpt: 'GPT',
  codex: 'Codex',
  claude: 'Claude',
  sonnet: 'Sonnet',
  opus: 'Opus',
  haiku: 'Haiku',
  gemini: 'Gemini',
  pro: 'Pro',
  flash: 'Flash',
  mini: 'Mini',
  nano: 'Nano',
  spark: 'Spark',
  astra: 'Astra',
  neon: 'Neon',
  max: 'Max',
  ultra: 'Ultra',
  lite: 'Lite',
  turbo: 'Turbo',
  preview: 'Preview',
  thinking: 'Thinking',
  exp: 'Exp',
  high: 'High',
  medium: 'Medium',
  low: 'Low',
}

// 将底层 CLI 模型标识格式化为专业易读的展示名称，同时不改动原始发送值。
export function formatModelName(slug: string, agent = ''): string {
  const raw = (slug || '').trim()
  if (!raw) return ''
  const lower = raw.toLowerCase()
  if (MODEL_ALIASES[lower]) return MODEL_ALIASES[lower]

  // 去掉末尾 8 位日期戳与 -latest 标记，保留核心型号。
  let cleaned = raw.replace(/-(?:20\d{6}|latest)$/i, '')

  // 合并 claude 模型中的短横版本号（如 claude-sonnet-4-6 -> claude-sonnet-4.6）。
  if (/^claude-/i.test(cleaned)) {
    cleaned = cleaned.replace(/(^|-)(\d)-(\d)(?=-|$)/g, '$1$2.$3')
  }

  // 处理 Gemini 末尾档位后缀（如 gemini-3.1-pro-high -> Gemini 3.1 Pro (High)）。
  let tierSuffix = ''
  if (/^gemini-/i.test(cleaned)) {
    const tierMatch = cleaned.match(/-(high|medium|low)$/i)
    if (tierMatch) {
      tierSuffix = ` (${MODEL_WORDS[tierMatch[1].toLowerCase()] || tierMatch[1]})`
      cleaned = cleaned.slice(0, -tierMatch[0].length)
    }
  }

  const parts = cleaned.split('-').filter(Boolean)
  if (!parts.length) return raw

  const out: string[] = []
  for (let i = 0; i < parts.length; i++) {
    const p = parts[i]
    const lp = p.toLowerCase()
    // GPT-5.3 / GPT-5.4 / GPT-4o 保留连字符连接。
    if (lp === 'gpt' && i + 1 < parts.length && /^\d/.test(parts[i + 1])) {
      out.push(`GPT-${parts[i + 1]}`)
      i++
      continue
    }
    // OpenAI o 系列推理模型（o1 / o3 / o4-mini）。
    if (/^o\d+[a-z]?$/i.test(lp)) {
      if (i + 1 < parts.length && parts[i + 1].toLowerCase() === 'mini') {
        out.push(`${lp}-mini`)
        i++
      } else {
        out.push(lp)
      }
      continue
    }
    if (MODEL_WORDS[lp]) {
      out.push(MODEL_WORDS[lp])
    } else if (/^\d+(\.\d+)*$/.test(p)) {
      out.push(p)
    } else {
      out.push(p.charAt(0).toUpperCase() + p.slice(1))
    }
  }

  // Claude 简称回落补全品牌前缀。
  if (agent === 'Claude Code' && out.length === 1 && !/^Claude\b/i.test(out[0])) {
    out.unshift('Claude')
  }
  return out.join(' ') + tierSuffix
}

const EFFORT_LABELS: Record<string, { full: string; short: string }> = {
  none: { full: 'None · 关闭推理', short: 'None' },
  minimal: { full: 'Minimal · 极快', short: 'Min' },
  low: { full: 'Low · 轻量', short: 'Low' },
  medium: { full: 'Medium · 均衡', short: 'Med' },
  high: { full: 'High · 深度', short: 'High' },
  xhigh: { full: 'Extra High · 极深', short: 'XHigh' },
  max: { full: 'Max · 最大推理', short: 'Max' },
  ultra: { full: 'Ultra · 超深推理', short: 'Ultra' },
  persistent: { full: 'Persistent · 持续深度', short: 'Pers' },
}

// 格式化推理强度标签，模型选择器可省略档位说明。
export function formatEffortLabel(level: string, withDescription = true): string {
  const key = (level || '').trim().toLowerCase()
  if (!key) return ''
  const label = EFFORT_LABELS[key]?.full
  if (!label) return level.charAt(0).toUpperCase() + level.slice(1)
  return withDescription ? label : label.split(' · ')[0]
}

// 格式化输入栏紧凑推理强度徽章。
export function formatEffortShort(level: string): string {
  const key = (level || '').trim().toLowerCase()
  if (!key) return ''
  return EFFORT_LABELS[key]?.short || level
}
