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
function localFileButton(value: string, label = ''): string {
  const path = value.replace(/\\/g, '/')
  if (!/^[a-z]:\//i.test(path) || /[\x00-\x1f:*?"<>|]|&(?:lt|gt|quot);/.test(path.slice(3))) return ''
  const parts = path.slice(3).split('/')
  if (parts.some(part => !part || /[ .]$/.test(part))) return ''
  const name = parts[parts.length - 1]
  if (!label && !/\.[\p{L}\d_-]+$/u.test(name)) return ''
  return `<button type="button" class="projectLink" data-local-file="${path}" title="${path.replace(/\//g, '\\')}（右键定位文件或复制路径）">${label || name}</button>`
}

// 仅识别常见文件扩展名，避免将版本号、网址和普通代码变成项目链接。
export function previewableChatFile(path: string): boolean {
  return /\.(md|markdown|txt|log|go|mod|sum|tsx?|jsx?|[cm]js|vue|css|scss|html?|jsonc?|ya?ml|toml|xml|ini|sql|py|java|rs|c|cpp|h|cs|ps1|sh|bat|cmd)$/i.test(path)
}

// 项目相对路径保留目录信息，单独的文件名按项目根目录解析。
function chatFileButton(value: string): string {
  if (/^[a-z]:[\\/]/i.test(value)) return localFileButton(value)
  const path = value.replace(/\\/g, '/').replace(/^\.\//, '')
  if (!/^[\p{L}\d_.-]+(?:\/[\p{L}\d_.-]+)*$/u.test(path) || path.split('/').some(part => /[.]$/.test(part))) return ''
  if (!previewableChatFile(path) && !/\.(exe|pdf|png|jpe?g|gif|webp)$/i.test(path)) return ''
  return `<button type="button" class="projectLink" data-project-file="${path}" title="${path}（右键定位文件或复制路径）">${value}</button>`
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
  text = text.replace(/`([^`\n]+)`/g, (_, code: string) => stash(chatFileButton(code) || `<code class="inlineCode">${code}</code>`))
  // 识别本地路径，保留代码和网络链接，图片只通过受控接口加载。
  text = text.replace(/!?\[([^\]\n]*)\]\(((?:[^()\n]|\([^()\n]*\))+)\)/g, (original, label: string, value: string) => {
    if (/^file:/i.test(value)) {
      const local = localFilePath(value)
      if (!local) return original
      return stash(localFileButton(local, label || local.split('/').pop()))
    }
    const path = value.replace(/\\/g, '/').replace(/^\.\//, '')
    const relative = path.replace(/^[a-z]:\//i, '')
    if (/[:?#\x00]/.test(relative) || relative.split('/').some(part => !part || part === '.' || part === '..') || !relative.includes('.')) return original
    const caption = label || relative.split('/').pop()
    if (/\.(png|jpe?g|gif|webp)$/i.test(path)) {
      const encoded = encodeURIComponent(path.replace(/&#39;/g, "'").replace(/&amp;/g, '&'))
      return stash(`<button type="button" class="chatPreview" title="点击放大"><img loading="lazy" decoding="async" src="/api/chat-preview?session=${session}&amp;path=${encoded}" alt="${caption}"><span>${caption}</span></button>`)
    }
    if (/^[a-z]:\//i.test(path)) return stash(localFileButton(path, label) || original)
    return stash(`<button type="button" class="projectLink" data-project-file="${path}" title="打开或定位 ${path}">${caption}</button>`)
  })
  // 仅允许 http/https 链接，避免 javascript: 等协议注入。
  text = text.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label: string, url: string) =>
    stash(`<a href="${url}" target="_blank" rel="noopener noreferrer">${label}</a>`),
  )
  // 普通正文以空白或标点为界，含空格的路径可用行内代码包裹。
  text = text.replace(/(^|[\s（(：，。*])((?:[a-z]:[\\/])?[^\s\x00，。；！？、（）()*<>|":]+?\.[\w-]+)(?=$|[\s\x00，。；！？、）)*,;]|\.(?:\s|$))/gi,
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
      if (norm === 'json' && raw.slice(tokenRe.lastIndex).trimStart().startsWith(':')) {
        out += `<span class="tok-prop">${esc}</span>`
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
export function renderMarkdown(source: string, session = 0): string {
  const renderInline = (raw: string) => inlineMarkdown(raw, session)
  if (!source) return ''
  const lines = source.replace(/\r\n?/g, '\n').split('\n')
  const out: string[] = []
  let i = 0

  while (i < lines.length) {
    const line = lines[i]
    const trimmed = line.trim()

    // 空行跳过。
    if (!trimmed) {
      i++
      continue
    }

    // 围栏代码块（支持未闭合流式输出）。
    const fence = trimmed.match(/^(`{3,}|~{3,})\s*([a-zA-Z0-9_+#.-]*)\s*$/)
    if (fence) {
      const marker = fence[1][0]
      const minLen = fence[1].length
      const lang = fence[2] || ''
      const body: string[] = []
      i++
      while (i < lines.length) {
        const close = lines[i].trim()
        if (close.length >= minLen && close.split('').every(ch => ch === marker)) {
          i++
          break
        }
        body.push(lines[i])
        i++
      }
      const rawCode = body.join('\n')
      const lineCount = body.length
      const collapsible = lineCount > 18
      const langTag = lang ? `<span class="codeLang">${escapeHtml(lang)}</span>` : '<span class="codeLang">code</span>'
      const toggleBtn = collapsible
        ? `<button type="button" class="codeToggleBtn" data-toggle-code="${lineCount}">展开全部 (${lineCount} 行)</button>`
        : ''
      out.push(
        `<div class="codeBlock${collapsible ? ' isCollapsed' : ''}"><div class="codeBar">${langTag}<div class="codeBarActs">${toggleBtn}<button type="button" class="codeCopyBtn" data-copy-code="${escapeHtml(rawCode)}">复制代码</button></div></div><pre><code>${highlightCode(rawCode, lang)}</code></pre></div>`,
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

    // 有序列表。
    if (/^\d+[.)]\s+/.test(trimmed)) {
      const items: string[] = []
      while (i < lines.length && /^\s*\d+[.)]\s+/.test(lines[i])) {
        const content = lines[i].replace(/^\s*\d+[.)]\s+/, '')
        items.push(`<li>${renderInline(content)}</li>`)
        i++
      }
      out.push(`<ol class="mdList">${items.join('')}</ol>`)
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
    // 连续预览并排显示，窄窗口自动换行。
    const body = para.map(renderInline).join('<br>').replace(/(<\/button>)(?:\s*·\s*|<br>)(?=<button type="button" class="chatPreview")/g, '$1 ')
    out.push(`<p class="mdP">${body}</p>`)
  }

  return out.join('')
}

// 去除 ANSI 控制码用于纯文本搜索、复制和过滤。
export function stripAnsiText(input: string): string {
  if (!input || !input.includes('\x1b')) return input
  return input
    .replace(/\x1b\[[0-9;?]*[ -/]*[@-~]/g, '')
    .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, '')
}

const ERROR_LINE_RE = /\berr\b|error\b|exception\b|\b(?:fatal|severe|failed)\b|build failure|panic:|caused by:|traceback \(most recent call last\)|失败|错误|异常/i
const WARN_LINE_RE = /\bwarn(?:ing)?\b|警告/i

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

const FILE_LOC_RE = /(?<![\p{L}\p{N}_/\\.:-])([\p{L}\p{N}_.-]+(?:[\\/][\p{L}\p{N}_.-]+)*\.(?:go|ts|tsx|js|jsx|cjs|mjs|vue|java|kt|py|rs|css|scss|html|json|yaml|yml|toml|sql|xml|ps1|sh)):(\d{1,6})(?::\d{1,4})?|File (["'])([\p{L}\p{N}_.-]+(?:[\\/][\p{L}\p{N}_.-]+)*\.py)\3, line (\d{1,6})/giu

// 根据纯文本偏移记录颜色变化，避免高亮或文件链接打断 ANSI 样式。
function ansiStyles(raw: string) {
  const marks: {at:number; cls:string}[] = []
  if (!raw.includes('\x1b[')) return marks
  let fg = '', bold = false, dim = false, removed = 0
  for (const match of raw.matchAll(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[([0-9;?]*)[ -/]*([@-~])/g)) {
    const at = match.index! - removed
    removed += match[0].length
    if (match[2] !== 'm') continue
    const codes = match[1].split(';').map(Number)
    for (let i = 0; i < codes.length; i++) {
      const c = codes[i]
      if (c === 0) {
        fg = ''
        bold = dim = false
      } else if (c === 1) bold = true
      else if (c === 2) dim = true
      else if (c === 22) bold = dim = false
      else if (c === 39) fg = ''
      else if (c === 38 || c === 48) i += codes[i+1] === 2 ? 4 : 2
      else if (ANSI_FG_CLASS[c]) fg = ANSI_FG_CLASS[c]
    }
    marks.push({at, cls:[fg, bold ? 'ansi-bold' : '', dim ? 'ansi-dim' : ''].filter(Boolean).join(' ')})
  }
  return marks
}

// 只在纯文本上识别相对文件位置，按顺序输出转义后的链接、搜索命中和颜色片段。
function renderAnsiSingleLine(raw: string, clean: string, q: string, linkFiles: boolean): string {
  if (!clean) return '&nbsp;'
  const styles = ansiStyles(raw)
  const lower = q ? clean.toLowerCase() : ''
  let hit = q ? lower.indexOf(q) : -1
  let pos = 0, style = 0, cls = '', html = ''
  // 片段可以跨越多次换色，所有位置均以去掉控制码后的正文为准。
  function emit(end: number) {
    while (pos < end) {
      while (style < styles.length && styles[style].at <= pos) cls = styles[style++].cls
      const marked = hit >= 0 && pos >= hit
      const stop = Math.min(end, styles[style]?.at ?? end, hit < 0 ? end : marked ? hit + q.length : hit)
      let part = escapeHtml(clean.slice(pos, stop))
      if (marked) part = '<mark class="logHit">' + part + '</mark>'
      html += cls ? '<span class="' + cls + '">' + part + '</span>' : part
      pos = stop
      if (marked && pos === hit + q.length) hit = lower.indexOf(q, pos)
    }
  }
  if (linkFiles && (clean.includes(':') || clean.includes('File '))) {
    for (const m of clean.matchAll(FILE_LOC_RE)) {
      const file = (m[1] || m[4]).replace(/\\/g, '/').replace(/^\.\//, '')
      const line = m[2] || m[5]
      if (file.split('/').includes('..') || Number(line) < 1) continue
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
  levelFilter?: 'all' | 'err' | 'warn' | 'info'
  foldDuplicates?: boolean
  linkFiles?: boolean
  sinceMinutes?: number
  nowMs?: number
}

const LOG_FULL_TIME_RE = /\b(\d{4})[-/](\d{2})[-/](\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:[.,](\d+))?(Z|[+-]\d{2}:?\d{2})?(?!\d)/
const LOG_HMS_RE = /\b([01]\d|2[0-3]):([0-5]\d):([0-5]\d)\b/

// 从日志行解析本机时间戳，用于按时间窗口筛选，无法解析时返回 null。
function parseLogTimestamp(line: string, nowMs: number): number | null {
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
}

// 折叠仅忽略时间差异，避免合并端口、状态码或路径不同的输出。
function withoutTimestamp(line: string): string {
  return line
    .replace(/^\s*(\[?)(?:\d{4}[-/]\d{2}[-/]\d{2}[T ])?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\]?\s*/, '')
}

// 错误聚合允许归并相似的地址，不影响可复制的原始行。
function errorSignature(line: string): string {
  return withoutTimestamp(line)
    .replace(/0x[0-9a-fA-F]+/g, '0x*')
    .replace(/\b\d{3,}\b/g, '#')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, 140)
}

// 渲染带 ANSI 颜色、错误聚合、重复折叠、路径定位与等级筛选的日志文本。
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
  const q = query.trim().toLowerCase()
  const levelFilter = errorsOnly ? 'err' : (opts.levelFilter || 'all')
  const foldDuplicates = !!opts.foldDuplicates
  const linkFiles = !!opts.linkFiles
  const sinceMinutes = opts.sinceMinutes && opts.sinceMinutes > 0 ? opts.sinceMinutes : 0
  const nowMs = opts.nowMs ?? Date.now()
  const cutoffMs = sinceMinutes ? nowMs - sinceMinutes * 60_000 : 0
  let lastTimeInRange = true
  // 复制和检索保留全部匹配文本，渲染信息只保留最后一屏的行。
  const plain: string[] = []
  const capacity = maxLines > 0 ? maxLines : allLines.length
  const kept: { raw: string; clean: string; level: '' | 'err' | 'warn'; repeat: number; no: number }[] = []
  const groupMap = new Map<string, ErrorGroup>()
  let errorCount = 0
  let warnCount = 0
  for (const [index, line] of allLines.entries()) {
    const clean = stripAnsiText(line)
    if (cutoffMs) {
      const ts = parseLogTimestamp(clean, nowMs)
      if (ts !== null) lastTimeInRange = ts >= cutoffMs
      if (!lastTimeInRange) continue
    }
    const isErr = ERROR_LINE_RE.test(clean)
    const isWarn = !isErr && WARN_LINE_RE.test(clean)
    if (isErr) {
      errorCount++
      const sig = errorSignature(clean) || clean.slice(0, 80)
      const hit = groupMap.get(sig)
      if (hit) hit.count++
      else if (groupMap.size < 32) groupMap.set(sig, { signature: sig, count: 1, sample: clean.slice(0, 180) })
    } else if (isWarn) {
      warnCount++
    }
    if (levelFilter === 'err' && !isErr) continue
    if (levelFilter === 'warn' && !isWarn && !isErr) continue
    if (levelFilter === 'info' && (isErr || isWarn)) continue
    if (q && !clean.toLowerCase().includes(q)) continue
    const level: '' | 'err' | 'warn' = isErr ? 'err' : isWarn ? 'warn' : ''
    if (foldDuplicates && kept.length > 0 && clean.trim() !== '') {
      const prev = kept[(plain.length - 1) % capacity]
      if (prev.no + prev.repeat === index + 1 && prev.level === level && withoutTimestamp(prev.clean) === withoutTimestamp(clean)) {
        prev.repeat++
        continue
      }
    }
    kept[plain.length % capacity] = { raw: line, clean, level, repeat: 1, no: index + 1 }
    plain.push(clean)
  }
  const start = plain.length > capacity ? plain.length % capacity : 0
  const sliced = start ? kept.slice(start).concat(kept.slice(0,start)) : kept
  const html = sliced
    .map(item => {
      const cls = item.level ? `logLine log-${item.level}` : 'logLine'
      const badge = item.repeat > 1 ? `<span class="logRepeatTag">×${item.repeat}</span>` : ''
      return `<div class="${cls}" data-line="${item.no}">${renderAnsiSingleLine(item.raw, item.clean, q, linkFiles)}${badge}</div>`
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
