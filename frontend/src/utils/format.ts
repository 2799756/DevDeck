import type { RunInfo, RunStatus } from '../types/devdeck'

export function normalizeStatus(raw: unknown): RunStatus {
  if (raw === 'running' || raw === 'stopped' || raw === 'failed' || raw === 'starting') {
    return raw
  }
  return 'stopped'
}

export function createEmptyRun(): RunInfo {
  return {
    status: 'stopped',
    pid: 0,
    cpu: 0,
    memory: 0,
    seconds: 0,
    ports: [],
    error: '',
  }
}

export function extractErrorMessage(err: unknown): string {
  if (!err) return '未知错误'
  if (typeof err === 'string') return err
  if (err instanceof Error) return err.message || '操作失败'
  if (typeof err === 'object') {
    const record = err as Record<string, unknown>
    if (typeof record.message === 'string' && record.message) return record.message
    if (typeof record.error === 'string' && record.error) return record.error
    try {
      return JSON.stringify(err)
    } catch {
      return String(err)
    }
  }
  return String(err)
}

export function formatDuration(totalSeconds: number): string {
  const sec = Math.max(0, Math.floor(Number(totalSeconds) || 0))
  if (sec < 60) return `${sec}s`
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = sec % 60
  const pad = (n: number) => String(n).padStart(2, '0')
  if (h > 0) return `${pad(h)}:${pad(m)}:${pad(s)}`
  return `${pad(m)}:${pad(s)}`
}

export function formatCpu(cpu: number): string {
  const val = Number(cpu) || 0
  if (val === 0) return '0.0%'
  if (val < 10) return `${val.toFixed(1)}%`
  return `${val.toFixed(1)}%`
}

export function formatMemory(mb: number): string {
  const val = Number(mb) || 0
  if (val >= 1024) {
    return `${(val / 1024).toFixed(2)} GB`
  }
  if (val > 0 && val < 10) {
    return `${val.toFixed(1)} MB`
  }
  return `${Math.round(val)} MB`
}

export function shortenPath(dir: string, maxLen = 44): string {
  if (!dir) return ''
  if (dir.length <= maxLen) return dir
  const normalized = dir.replace(/\//g, '\\')
  const parts = normalized.split('\\').filter(Boolean)
  if (parts.length <= 2) return dir
  const first = parts[0]
  const lastTwo = parts.slice(-2).join('\\')
  const candidate = `${first}\\…\\${lastTwo}`
  if (candidate.length <= maxLen) return candidate
  return `${first}\\…\\${parts[parts.length - 1]}`
}

export function getStatusLabel(status: RunStatus): string {
  switch (status) {
    case 'running':
      return '运行中'
    case 'starting':
      return '启动中'
    case 'failed':
      return '失败'
    case 'stopped':
    default:
      return '已停止'
  }
}

export function generateUniqueId(prefix: string, existing: Set<string>): string {
  for (let i = 0; i < 16; i++) {
    let raw = ''
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
      raw = crypto.randomUUID().replace(/-/g, '').slice(0, 12)
    } else {
      raw = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`
    }
    const id = `${prefix}_${raw}`
    if (!existing.has(id)) {
      existing.add(id)
      return id
    }
  }
  const fallback = `${prefix}_${Date.now()}_${Math.floor(Math.random() * 1e6)}`
  existing.add(fallback)
  return fallback
}

// --- Env KEY=value parsing & serialization ---

export interface EnvRow {
  id: string
  key: string
  value: string
  comment: boolean
  raw: string
}

let envRowSeq = 0
function nextEnvRowId(): string {
  envRowSeq += 1
  return `env_${envRowSeq}`
}

export function parseEnvString(envText: string): EnvRow[] {
  if (!envText) return []
  const lines = envText.replace(/\r\n/g, '\n').split('\n')
  const rows: EnvRow[] = []
  for (const line of lines) {
    const trimmed = line.trim()
    if (!trimmed) continue
    if (trimmed.startsWith('#')) {
      rows.push({ id: nextEnvRowId(), key: '', value: '', comment: true, raw: line })
      continue
    }
    const eqIdx = line.indexOf('=')
    if (eqIdx === -1) {
      rows.push({ id: nextEnvRowId(), key: trimmed, value: '', comment: false, raw: line })
    } else {
      const key = line.slice(0, eqIdx).trim()
      const value = line.slice(eqIdx + 1)
      rows.push({ id: nextEnvRowId(), key, value, comment: false, raw: line })
    }
  }
  return rows
}

export function serializeEnvRows(rows: EnvRow[]): string {
  const lines: string[] = []
  for (const row of rows) {
    if (row.comment) {
      if (row.raw.trim()) lines.push(row.raw)
    } else {
      const k = row.key.trim()
      if (!k && !row.value) continue
      lines.push(`${k}=${row.value}`)
    }
  }
  return lines.join('\n')
}

export function countEnvEntries(envText: string): number {
  if (!envText) return 0
  return envText
    .replace(/\r\n/g, '\n')
    .split('\n')
    .filter((l) => {
      const t = l.trim()
      return t.length > 0 && !t.startsWith('#') && t.includes('=')
    }).length
}

export function isSensitiveEnvKey(key: string): boolean {
  return /(secret|token|password|passwd|pwd|api_?key|private|auth|cookie|credential)/i.test(key)
}

// --- Safe ANSI log parser (no innerHTML / XSS-safe) ---

export interface AnsiSegment {
  text: string
  color?: string
  bold?: boolean
  dim?: boolean
}

export interface ParsedLogLine {
  lineNo: number
  raw: string
  plain: string
  segments: AnsiSegment[]
  level: 'normal' | 'error' | 'warn' | 'info'
}

const ANSI_FG: Record<number, string> = {
  30: '#64748b',
  31: '#fb7185',
  32: '#34d399',
  33: '#fbbf24',
  34: '#60a5fa',
  35: '#c084fc',
  36: '#22d3ee',
  37: '#e2e8f0',
  90: '#94a3b8',
  91: '#fda4af',
  92: '#6ee7b7',
  93: '#fde68a',
  94: '#93c5fd',
  95: '#d8b4fe',
  96: '#67e8f9',
  97: '#f8fafc',
}

// eslint-disable-next-line no-control-regex
const ANSI_REGEX = /\x1b\[([0-9;]*)m/g
// eslint-disable-next-line no-control-regex
const ANSI_STRIP_REGEX = /\x1b\[[0-9;?]*[a-zA-Z]/g

export function parseAnsiLine(raw: string, lineNo: number): ParsedLogLine {
  const segments: AnsiSegment[] = []
  let color: string | undefined
  let bold = false
  let dim = false
  let lastIndex = 0
  let match: RegExpExecArray | null

  ANSI_REGEX.lastIndex = 0
  while ((match = ANSI_REGEX.exec(raw)) !== null) {
    if (match.index > lastIndex) {
      const text = raw.slice(lastIndex, match.index).replace(ANSI_STRIP_REGEX, '')
      if (text) segments.push({ text, color, bold, dim })
    }
    const codes = match[1]
      ? match[1].split(';').map((n) => parseInt(n, 10))
      : [0]
    for (const code of codes) {
      if (Number.isNaN(code) || code === 0) {
        color = undefined
        bold = false
        dim = false
      } else if (code === 1) {
        bold = true
      } else if (code === 2) {
        dim = true
      } else if (code === 22) {
        bold = false
        dim = false
      } else if (code === 39) {
        color = undefined
      } else if (ANSI_FG[code]) {
        color = ANSI_FG[code]
      }
    }
    lastIndex = ANSI_REGEX.lastIndex
  }

  if (lastIndex < raw.length) {
    const text = raw.slice(lastIndex).replace(ANSI_STRIP_REGEX, '')
    if (text) segments.push({ text, color, bold, dim })
  }

  if (segments.length === 0) {
    segments.push({ text: '' })
  }

  const plain = raw.replace(ANSI_STRIP_REGEX, '')
  let level: ParsedLogLine['level'] = 'normal'
  if (/\b(error|err|fatal|panic|exception|failed)\b/i.test(plain)) {
    level = 'error'
  } else if (/\b(warn|warning)\b/i.test(plain)) {
    level = 'warn'
  } else if (/\b(ready|listening|started|success|http:\/\/|https:\/\/)\b/i.test(plain)) {
    level = 'info'
  }

  return { lineNo, raw, plain, segments, level }
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // fallback below
  }
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.focus()
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch {
    return false
  }
}
