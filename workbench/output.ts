import { computed, nextTick, reactive, ref, shallowRef, watch } from 'vue'
import {
  compileLogSearch,
  createAnsiState,
  errorSignature,
  formatJsonLogPretty,
  highlightCode,
  parseJsonLogLine,
  renderAnsiLineHtml,
  renderAnsiLogs,
  stripAnsiText,
  withoutTimestamp,
  type ErrorGroup,
  type ParsedJsonLog,
  type RenderedLogs,
} from './format'
import type { LogAppendEvent, LogEntry, LogResetEvent, LogSnapshotEvent } from './types'

export type OutputLevel = 'all' | 'err' | 'warn' | 'warnOnly' | 'info'
export type OutputStreamFilter = 'all' | 'stdout' | 'stderr'
export type OutputSearchMode = 'filter' | 'find'

export type StructuredLogRow = {
  id: number
  no: number
  atMs: number
  timeStr: string
  deltaStr: string
  stream: 'stdout' | 'stderr' | 'system'
  level: '' | 'err' | 'warn'
  continuation: boolean
  raw: string
  clean: string
  repeat: number
  taskId: string
  projectId: string
  taskName: string
  serviceTone: number
  json: ParsedJsonLog | null
  html: string
  matched: boolean
}

export type OverviewRulerMark = {
  pos: number
  kind: 'err' | 'warn' | 'hit'
  rowIdx: number
}

const MAX_STRUCTURED_ENTRIES = 10000
const EST_ROW_HEIGHT = 22
const VIRTUAL_THRESHOLD = 180

// 格式化毫秒时间戳为本地 HH:mm:ss.SSS。
function formatEntryTime(atMs: number): string {
  if (!atMs) return ''
  const d = new Date(atMs)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  const ms = String(d.getMilliseconds()).padStart(3, '0')
  return `${hh}:${mm}:${ss}.${ms}`
}

// 计算相邻日志行的时间差，便于排查启动慢或接口耗时。
function formatEntryDelta(diffMs: number): string {
  if (diffMs <= 0 || !Number.isFinite(diffMs)) return ''
  if (diffMs < 1000) return `+${Math.round(diffMs)}ms`
  if (diffMs < 60_000) return `+${(diffMs / 1000).toFixed(1)}s`
  return `+${Math.floor(diffMs / 60_000)}m`
}

// 按任务 ID 生成稳定色板编号（0–7），用于多服务聚合流的彩色前缀徽章。
function serviceToneIndex(taskId: string): number {
  let h = 0
  for (let i = 0; i < taskId.length; i++) {
    h = ((h << 5) - h + taskId.charCodeAt(i)) | 0
  }
  return Math.abs(h) % 8
}

// 每个输出栏单独管理结构化 SSE 缓冲、虚拟滚动、筛选搜索、错误跳转与暂停跟随。
export function createOutputPane(id: 1 | 2 | 3) {
  const terminal = id === 3
  const label = terminal ? '终端输出' : id === 2 ? '第二栏日志' : '主栏日志'
  const pageSize = terminal ? 1500 : 2500

  const rawText = ref('')
  const structured = ref(false)
  const entries = shallowRef<LogEntry[]>([])
  const lastId = ref(0)
  const hasPrev = ref(false)

  const query = ref('')
  const exclude = ref('')
  const caseSensitive = ref(false)
  const regex = ref(false)
  const filterMode = ref<OutputSearchMode>('filter')
  const level = ref<OutputLevel>('all')
  const streamFilter = ref<OutputStreamFilter>('all')
  const since = ref(0)
  const fold = ref(false)
  const wrap = ref(true)
  const showTime = ref(false)
  const projectDir = ref('')
  const searchOpen = ref(false)
  const excludeEditorOpen = ref(false)

  const paused = ref(false)
  const truncated = ref(false)
  const seq = ref(0)
  const cursor = ref(0)
  const errCursor = ref(0)
  const activeRowId = ref(0)
  const limit = ref(pageSize)
  const clock = ref(Date.now())

  const box = shallowRef<HTMLElement>()
  const search = shallowRef<HTMLInputElement>()
  const excludeInput = shallowRef<HTMLInputElement>()
  const pending = shallowRef<{ text: string; truncated: boolean }>()
  const pendingCount = ref(0)
  const pendingErrors = ref(0)
  let pendingEntries: LogEntry[] = []
  let hold = false
  let autoScrolling = false
  let lastProgramScrollTop = 0
  let autoScrollFrame = 0

  // 聚合流中的单服务静音/聚焦与 JSON 展开集合。
  const mutedTasks = ref<Set<string>>(new Set())
  const soloTask = ref('')
  const expandedJson = ref<Set<number>>(new Set())
  // 按日志条目 ID 缓存已展开 JSON 的语法高亮 HTML，避免滚动或增量流反复高亮。
  const jsonHtmlCache = new Map<number, string>()

  // 虚拟滚动视口位置与高度。
  const scrollTop = ref(0)
  const viewportH = ref(360)

  // 按条目 ID 缓存纯文本、时间戳与 JSON 解析结果，避免增量追加时重复解析历史行。
  const parseCache = new Map<number, { clean: string; timeStr: string; json: ParsedJsonLog | null }>()
  function getParsed(e: LogEntry) {
    let hit = parseCache.get(e.id)
    if (!hit) {
      const clean = stripAnsiText(e.raw)
      hit = { clean, timeStr: formatEntryTime(e.atMs), json: parseJsonLogLine(clean) }
      parseCache.set(e.id, hit)
      if (parseCache.size > MAX_STRUCTURED_ENTRIES + 2000) {
        const excess = parseCache.size - MAX_STRUCTURED_ENTRIES
        let n = 0
        for (const key of parseCache.keys()) {
          parseCache.delete(key)
          if (++n >= excess) break
        }
      }
    }
    return hit
  }

  // 兼容读写 pane.text：结构化模式下按需拼接，不在实时流渲染路径中主动触发。
  const text = computed({
    get: () => (structured.value ? (entries.value.length ? entries.value.map(e => e.raw).join('\n') : '') : rawText.value),
    set: (v: string) => {
      structured.value = false
      rawText.value = v
    },
  })

  const hasContent = computed(() =>
    structured.value ? entries.value.length > 0 || pendingCount.value > 0 : !!rawText.value || !!pending.value,
  )

  const errorsOnly = computed({
    get: () => level.value === 'err',
    set: enabled => {
      level.value = enabled ? 'err' : 'all'
    },
  })

  const filtered = computed(
    () =>
      !!query.value.trim() ||
      !!exclude.value.trim() ||
      level.value !== 'all' ||
      streamFilter.value !== 'all' ||
      !!since.value ||
      fold.value ||
      !!soloTask.value ||
      mutedTasks.value.size > 0,
  )

  const matcher = computed(() =>
    compileLogSearch(query.value, {
      caseSensitive: caseSensitive.value,
      regex: regex.value,
      exclude: exclude.value,
    }),
  )

  const regexError = computed(() => matcher.value.error)

  // 结构化模式下的完整筛选索引（不含未进入视口的 HTML 渲染）。
  const structuredMeta = computed(() => {
    if (!structured.value) {
      return {
        rows: [] as Omit<StructuredLogRow, 'html'>[],
        errorIndices: [] as number[],
        matchIndices: [] as number[],
        errorCount: 0,
        warnCount: 0,
        errorGroups: [] as ErrorGroup[],
        services: [] as { taskId: string; taskName: string; tone: number; count: number; errors: number }[],
        rulerMarks: [] as OverviewRulerMark[],
        plainLines: [] as string[],
      }
    }
    const list = entries.value
    const m = matcher.value
    const lvlFilter = level.value
    const stFilter = streamFilter.value
    const foldDup = fold.value
    const mode = filterMode.value
    const cutoffMs = since.value > 0 ? clock.value - since.value * 60_000 : 0
    const muted = mutedTasks.value
    const solo = soloTask.value

    const rows: Omit<StructuredLogRow, 'html'>[] = []
    const errorIndices: number[] = []
    const matchIndices: number[] = []
    const plainLines: string[] = []
    const groupMap = new Map<string, ErrorGroup>()
    const serviceMap = new Map<string, { taskId: string; taskName: string; tone: number; count: number; errors: number }>()
    let errorCount = 0
    let warnCount = 0
    let prevAtMs = 0

    for (let i = 0; i < list.length; i++) {
      const e = list[i]
      if (cutoffMs && e.atMs > 0 && e.atMs < cutoffMs) continue
      const parsed = getParsed(e)
      const clean = parsed.clean
      const lvl: '' | 'err' | 'warn' = e.level === 'error' ? 'err' : e.level === 'warn' ? 'warn' : ''
      const cont = !!e.continuation

      if (e.taskId) {
        let svc = serviceMap.get(e.taskId)
        if (!svc) {
          svc = { taskId: e.taskId, taskName: e.taskName || e.taskId, tone: serviceToneIndex(e.taskId), count: 0, errors: 0 }
          serviceMap.set(e.taskId, svc)
        }
        svc.count++
        if (lvl === 'err' && !cont) svc.errors++
      }

      if (lvl === 'err' && !cont) {
        errorCount++
        const sig = errorSignature(clean) || clean.slice(0, 80)
        const hit = groupMap.get(sig)
        if (hit) hit.count++
        else if (groupMap.size < 32) groupMap.set(sig, { signature: sig, count: 1, sample: clean.slice(0, 180) })
      } else if (lvl === 'warn' && !cont) {
        warnCount++
      }

      if (solo && e.taskId && e.taskId !== solo) continue
      if (!solo && e.taskId && muted.has(e.taskId)) continue
      if (stFilter !== 'all' && e.stream !== stFilter) continue
      if (m.excluded(clean)) continue
      if (lvlFilter === 'err' && lvl !== 'err') continue
      if (lvlFilter === 'warn' && lvl !== 'warn' && lvl !== 'err') continue
      if (lvlFilter === 'warnOnly' && lvl !== 'warn') continue
      if (lvlFilter === 'info' && (lvl === 'err' || lvl === 'warn')) continue

      const isHit = m.active ? m.test(clean) : false
      if (mode === 'filter' && m.active && !isHit) continue

      if (foldDup && rows.length > 0 && clean.trim() !== '') {
        const prev = rows[rows.length - 1]
        if (
          prev.no + prev.repeat === i + 1 &&
          prev.level === lvl &&
          prev.taskId === (e.taskId || '') &&
          withoutTimestamp(prev.clean) === withoutTimestamp(clean)
        ) {
          prev.repeat++
          continue
        }
      }

      const rowIdx = rows.length
      if (lvl === 'err' && !cont) errorIndices.push(rowIdx)
      if (isHit) matchIndices.push(rowIdx)
      const deltaStr = prevAtMs > 0 && e.atMs >= prevAtMs ? formatEntryDelta(e.atMs - prevAtMs) : ''
      if (e.atMs > 0) prevAtMs = e.atMs

      rows.push({
        id: e.id,
        no: i + 1,
        atMs: e.atMs,
        timeStr: parsed.timeStr,
        deltaStr,
        stream: e.stream,
        level: lvl,
        continuation: cont,
        raw: e.raw,
        clean,
        repeat: 1,
        taskId: e.taskId || '',
        projectId: e.projectId || '',
        taskName: e.taskName || '',
        serviceTone: e.taskId ? serviceToneIndex(e.taskId) : 0,
        json: parsed.json,
        matched: isHit,
      })
      plainLines.push(clean)
    }

    // 生成右侧 Overview Ruler 热力标记（最多采样 80 个点，避免 DOM 膨胀）。
    const rulerMarks: OverviewRulerMark[] = []
    const totalRows = rows.length
    if (totalRows > 0) {
      const bucketed = new Map<number, OverviewRulerMark>()
      const pushMark = (rowIdx: number, kind: 'err' | 'warn' | 'hit') => {
        const pos = totalRows === 1 ? 50 : Math.round((rowIdx / (totalRows - 1)) * 100)
        const bucket = Math.min(99, Math.floor((pos / 100) * 64))
        const existing = bucketed.get(bucket)
        const priority = { err: 3, hit: 2, warn: 1 }
        if (!existing || priority[kind] > priority[existing.kind]) {
          bucketed.set(bucket, { pos, kind, rowIdx })
        }
      }
      for (let i = 0; i < rows.length; i++) {
        const r = rows[i]
        if (r.level === 'err' && !r.continuation) pushMark(i, 'err')
        else if (r.matched) pushMark(i, 'hit')
        else if (r.level === 'warn' && !r.continuation) pushMark(i, 'warn')
      }
      rulerMarks.push(...bucketed.values())
    }

    const errorGroups = [...groupMap.values()].sort((a, b) => b.count - a.count).slice(0, 8)
    const services = [...serviceMap.values()].sort((a, b) => b.errors - a.errors || a.taskName.localeCompare(b.taskName))
    return { rows, errorIndices, matchIndices, errorCount, warnCount, errorGroups, services, rulerMarks, plainLines }
  })

  // 仅对当前视口附近窗口渲染 HTML，避免 10,000 行全量重建 DOM。
  const virtualWindow = computed(() => {
    const meta = structuredMeta.value
    const rows = meta.rows
    const total = rows.length
    if (!structured.value || total === 0) {
      return { items: [] as StructuredLogRow[], start: 0, end: 0, topSpacer: 0, bottomSpacer: 0 }
    }
    let start = 0
    let end = total
    let topSpacer = 0
    let bottomSpacer = 0
    if (total > VIRTUAL_THRESHOLD) {
      const visibleCount = Math.max(24, Math.ceil(viewportH.value / EST_ROW_HEIGHT))
      start = Math.max(0, Math.floor(scrollTop.value / EST_ROW_HEIGHT) - 40)
      end = Math.min(total, start + visibleCount + 85)
      if (end === total) start = Math.max(0, total - visibleCount - 85)
      topSpacer = start * EST_ROW_HEIGHT
      bottomSpacer = Math.max(0, (total - end) * EST_ROW_HEIGHT)
    }
    const m = matcher.value
    const dir = projectDir.value
    const items: StructuredLogRow[] = new Array(end - start)
    const ansiState = createAnsiState()
    for (let i = start; i < end; i++) {
      const r = rows[i]
      items[i - start] = {
        ...r,
        html: renderAnsiLineHtml(r.raw, r.clean, m, true, dir, ansiState),
      }
    }
    return { items, start, end, topSpacer, bottomSpacer }
  })

  // 兼容统一 rendered 视图（供顶部角标、统计、复制与旧单测无缝使用）。
  const rendered = computed<RenderedLogs>(() => {
    if (structured.value) {
      const meta = structuredMeta.value
      return {
        html: '',
        plain: meta.plainLines.join('\n'),
        total: entries.value.length,
        matched: meta.rows.length,
        visible: meta.rows.length,
        errorCount: meta.errorCount,
        warnCount: meta.warnCount,
        errorGroups: meta.errorGroups,
        regexError: regexError.value || undefined,
      }
    }
    return renderAnsiLogs(rawText.value, query.value, false, limit.value, {
      levelFilter: level.value,
      sinceMinutes: since.value,
      foldDuplicates: fold.value,
      linkFiles: true,
      nowMs: since.value ? clock.value : undefined,
      caseSensitive: caseSensitive.value,
      regex: regex.value,
      exclude: exclude.value,
      filterMode: filterMode.value,
      projectDir: projectDir.value,
    })
  })

  const plain = computed(() => rendered.value.plain)
  const full = computed(() =>
    structured.value ? entries.value.map(e => getParsed(e).clean).join('\n') : stripAnsiText(rawText.value),
  )
  const more = computed(() => (structured.value ? 0 : rendered.value.matched - rendered.value.visible))
  const matchCount = computed(() =>
    structured.value
      ? matcher.value.active
        ? structuredMeta.value.matchIndices.length
        : structuredMeta.value.rows.length
      : rendered.value.matched,
  )
  const rulerMarks = computed(() => structuredMeta.value.rulerMarks)
  const aggregateServices = computed(() => structuredMeta.value.services)

  // 释放程序吸底滚动保护，若折行撑高画布则在未暂停时再贴底一次。
  function releaseAutoScroll(el: HTMLElement, allowRealign: boolean) {
    autoScrolling = false
    autoScrollFrame = 0
    if (allowRealign && box.value === el && !paused.value && el.scrollHeight - el.scrollTop - el.clientHeight > 2) {
      alignBottom(el, false)
    }
  }

  // 程序化贴底并短暂屏蔽由虚拟窗口折行高度差引起的误暂停。
  function alignBottom(el: HTMLElement, allowRealign = true) {
    if (paused.value) return
    autoScrolling = true
    el.scrollTop = el.scrollHeight
    lastProgramScrollTop = el.scrollTop
    scrollTop.value = el.scrollTop
    if (typeof requestAnimationFrame === 'function') {
      if (autoScrollFrame && typeof cancelAnimationFrame === 'function') cancelAnimationFrame(autoScrollFrame)
      autoScrollFrame = requestAnimationFrame(() => releaseAutoScroll(el, allowRealign))
    } else {
      void Promise.resolve().then(() => releaseAutoScroll(el, allowRealign))
    }
  }

  // 仅当画布仍在跟随时滚动到底部，避免覆盖用户手动阅读位置。
  function follow() {
    const el = box.value
    if (el && !paused.value) alignBottom(el, true)
  }

  function bindBox(el: HTMLElement | null) {
    box.value = el || undefined
  }
  function bindSearch(el: HTMLInputElement | null) {
    search.value = el || undefined
  }
  // 绑定紧凑模式下的排除词输入框引用，便于菜单一键聚焦。
  function bindExclude(el: HTMLInputElement | null) {
    excludeInput.value = el || undefined
  }

  watch(
    box,
    (el, _, cleanup) => {
      if (!el) return
      viewportH.value = el.clientHeight || 360
      follow()
      if (typeof ResizeObserver === 'undefined') return
      const observer = new ResizeObserver(() => {
        viewportH.value = el.clientHeight || 360
        follow()
      })
      observer.observe(el)
      cleanup(() => observer.disconnect())
    },
    { flush: 'post' },
  )

  // 清除当前命中高亮，保留筛选条件。
  function clearCursor() {
    cursor.value = 0
    errCursor.value = 0
    activeRowId.value = 0
    box.value?.querySelector('[data-current]')?.removeAttribute('data-current')
  }

  watch(
    [query, exclude, caseSensitive, regex, filterMode, level, streamFilter, since, fold, soloTask, mutedTasks],
    () => {
      clearCursor()
      limit.value = pageSize
      clock.value = Date.now()
    },
    { flush: 'sync' },
  )
  watch([rawText, entries, query, exclude, level, streamFilter, since, fold, wrap, showTime, clock], follow, { flush: 'post' })
  // 虚拟窗口更新并渲染真实折行后，自动跟随态下对齐真实 scrollHeight 防止假暂停。
  watch(
    virtualWindow,
    () => {
      const el = box.value
      if (!el || paused.value) return
      if (el.scrollHeight - el.scrollTop - el.clientHeight > 2) alignBottom(el, false)
    },
    { flush: 'post' },
  )

  // 暂停时不替换 DOM，保证正在选取或阅读的文本稳定。
  function pause() {
    hold = true
    paused.value = true
  }

  // 立即应用暂停期间积压的新日志并恢复自动跟随。
  function latest() {
    hold = false
    paused.value = false
    clearCursor()
    if (structured.value && pendingEntries.length > 0) {
      const merged = entries.value.concat(pendingEntries)
      if (merged.length > MAX_STRUCTURED_ENTRIES) {
        entries.value = merged.slice(merged.length - MAX_STRUCTURED_ENTRIES)
        truncated.value = true
      } else {
        entries.value = merged
      }
      pendingEntries = []
      pendingCount.value = 0
      pendingErrors.value = 0
      pending.value = undefined
    } else if (pending.value) {
      rawText.value = pending.value.text
      truncated.value = pending.value.truncated
      pending.value = undefined
      pendingCount.value = 0
      pendingErrors.value = 0
    }
    if (since.value) clock.value = Date.now()
    limit.value = pageSize
    nextTick(follow)
  }

  // 同步虚拟滚动偏移，手动上滚自动暂停，滚回底部自动恢复。
  function onScroll() {
    const el = box.value
    if (!el) return
    scrollTop.value = el.scrollTop
    viewportH.value = el.clientHeight || viewportH.value
    if (hold) return
    if (autoScrolling && el.scrollTop >= lastProgramScrollTop - 4) return
    if (el.scrollHeight - el.scrollTop - el.clientHeight > 8) paused.value = true
    else if (paused.value) latest()
  }

  // 兼容旧版全量快照接收（用于终端输出与 Mock 测试）。
  function receive(value: string | null | undefined, version?: number, cut = false) {
    const updateTime = since.value && !paused.value && Date.now() - clock.value >= 15000
    if (updateTime && !selectedRange()) clock.value = Date.now()
    if (value == null || (version && version <= seq.value)) return
    structured.value = false
    seq.value = version || 0
    if (value && !paused.value && selectedRange()) pause()
    if (paused.value && value) {
      pending.value = { text: value, truncated: cut }
      pendingCount.value = Math.max(1, value.split('\n').length - rawText.value.split('\n').length)
      return
    }
    if (!value && paused.value) latest()
    rawText.value = value
    truncated.value = cut
  }

  // 接收结构化 SSE 初始快照（log-snapshot）；带游标续传时自动合并为增量追加。
  function receiveSnapshot(snap: LogSnapshotEvent) {
    structured.value = true
    hasPrev.value = !!snap.hasPrev
    const list = Array.isArray(snap.entries) ? snap.entries : []
    if (lastId.value > 0 && (entries.value.length > 0 || pendingEntries.length > 0)) {
      if (snap.truncated) truncated.value = true
      if (list.length > 0) {
        receiveAppend({ entries: list, lastId: snap.lastId || list[list.length - 1].id })
      } else if (snap.lastId > lastId.value) {
        lastId.value = snap.lastId
      }
      return
    }
    lastId.value = snap.lastId || (list.length ? list[list.length - 1].id : 0)
    pendingEntries = []
    pendingCount.value = 0
    pendingErrors.value = 0
    pending.value = undefined
    truncated.value = !!snap.truncated
    entries.value = list.length > MAX_STRUCTURED_ENTRIES ? list.slice(list.length - MAX_STRUCTURED_ENTRIES) : list
    if (since.value) clock.value = Date.now()
    nextTick(follow)
  }

  // 接收结构化 SSE 增量帧（log-append），暂停期间只计数与暂存，不打扰当前阅读。
  function receiveAppend(ev: LogAppendEvent) {
    structured.value = true
    const updateTime = since.value && !paused.value && Date.now() - clock.value >= 15000
    if (updateTime && !selectedRange()) clock.value = Date.now()
    const rawList = Array.isArray(ev.entries) ? ev.entries : []
    if (!rawList.length) return
    const incoming = rawList.filter(e => e.id > lastId.value)
    if (!incoming.length) return
    lastId.value = Math.max(lastId.value, ev.lastId || incoming[incoming.length - 1].id)

    if (!paused.value && selectedRange()) pause()
    if (paused.value) {
      pendingEntries.push(...incoming)
      if (pendingEntries.length > MAX_STRUCTURED_ENTRIES) {
        pendingEntries = pendingEntries.slice(pendingEntries.length - MAX_STRUCTURED_ENTRIES)
      }
      pendingCount.value += incoming.length
      for (const e of incoming) {
        if (e.level === 'error' && !e.continuation) pendingErrors.value++
      }
      pending.value = { text: '1', truncated: truncated.value }
      return
    }
    const merged = entries.value.concat(incoming)
    if (merged.length > MAX_STRUCTURED_ENTRIES) {
      entries.value = merged.slice(merged.length - MAX_STRUCTURED_ENTRIES)
      truncated.value = true
    } else {
      entries.value = merged
    }
  }

  // 接收任务清空或重启重置事件（log-reset），聚合流按任务局部清理并同步重算待应用计数。
  function receiveReset(ev?: string | LogResetEvent) {
    if (!structured.value) return
    const taskId = typeof ev === 'string' ? ev : ev?.taskId
    const hasOtherTask =
      !!taskId &&
      (entries.value.some(e => !!e.taskId && e.taskId !== taskId) ||
        pendingEntries.some(e => !!e.taskId && e.taskId !== taskId))
    if (taskId && hasOtherTask) {
      const removedIds = new Set<number>()
      entries.value = entries.value.filter(e => {
        if (e.taskId === taskId) {
          removedIds.add(e.id)
          return false
        }
        return true
      })
      pendingEntries = pendingEntries.filter(e => {
        if (e.taskId === taskId) {
          removedIds.add(e.id)
          return false
        }
        return true
      })
      if (removedIds.size) {
        const nextExpanded = new Set(expandedJson.value)
        for (const rid of removedIds) {
          parseCache.delete(rid)
          jsonHtmlCache.delete(rid)
          nextExpanded.delete(rid)
        }
        expandedJson.value = nextExpanded
        if (activeRowId.value && removedIds.has(activeRowId.value)) clearCursor()
      }
      pendingCount.value = pendingEntries.length
      let errs = 0
      for (const e of pendingEntries) {
        if (e.level === 'error' && !e.continuation) errs++
      }
      pendingErrors.value = errs
      pending.value = pendingEntries.length > 0 ? { text: '1', truncated: truncated.value } : undefined
      return
    }
    entries.value = []
    pendingEntries = []
    pendingCount.value = 0
    pendingErrors.value = 0
    pending.value = undefined
    truncated.value = false
    lastId.value = 0
    expandedJson.value = new Set()
    parseCache.clear()
    jsonHtmlCache.clear()
    clearCursor()
    if (paused.value) latest()
  }

  // 将虚拟列表或静态列表滚动定位到指定筛选行索引。
  function jumpToRow(rowIdx: number) {
    const el = box.value
    if (!el || !structured.value) return
    const rows = structuredMeta.value.rows
    if (rowIdx < 0 || rowIdx >= rows.length) return
    const target = rows[rowIdx]
    pause()
    activeRowId.value = target.id
    if (rows.length > VIRTUAL_THRESHOLD) {
      const approxTop = Math.max(0, rowIdx * EST_ROW_HEIGHT - (el.clientHeight || 360) / 2)
      el.scrollTop = approxTop
      scrollTop.value = approxTop
    }
    nextTick(() => {
      const node = el.querySelector<HTMLElement>(`[data-entry-id="${target.id}"]`)
      node?.scrollIntoView({ block: 'center', inline: 'nearest' })
    })
  }

  // 在匹配搜索行之间循环定位，支持查找模式（保留上下文）与过滤模式。
  function jump(step: number) {
    const el = box.value
    if (!el || !query.value.trim()) return
    if (structured.value) {
      const hits = structuredMeta.value.matchIndices
      if (!hits.length) return
      const from = cursor.value ? cursor.value - 1 : step > 0 ? -1 : 0
      const index = (from + step + hits.length) % hits.length
      cursor.value = index + 1
      jumpToRow(hits[index])
      return
    }
    const allRows = Array.from(el.querySelectorAll<HTMLElement>('.logLine'))
    const rows = filterMode.value === 'find' ? allRows.filter(row => !!row.querySelector('.logHit')) : allRows
    if (!rows.length) return
    const from = cursor.value ? cursor.value - 1 : step > 0 ? -1 : 0
    clearCursor()
    const index = (from + step + rows.length) % rows.length
    cursor.value = index + 1
    pause()
    rows[index].dataset.current = '1'
    rows[index].scrollIntoView({ block: 'center', inline: 'nearest' })
  }

  // 在完整上下文中直接跳转到上一处或下一处根错误行，不强行切到仅看错误模式。
  function jumpError(step: 1 | -1) {
    const el = box.value
    if (!el) return
    if (structured.value) {
      const errs = structuredMeta.value.errorIndices
      if (!errs.length) return
      const from = errCursor.value ? errCursor.value - 1 : step > 0 ? -1 : 0
      const index = (from + step + errs.length) % errs.length
      errCursor.value = index + 1
      jumpToRow(errs[index])
      return
    }
    const rows = el.querySelectorAll<HTMLElement>('.logLine.log-err:not(.log-cont)')
    if (!rows.length) return
    const from = errCursor.value ? errCursor.value - 1 : step > 0 ? -1 : 0
    clearCursor()
    const index = (from + step + rows.length) % rows.length
    errCursor.value = index + 1
    pause()
    rows[index].dataset.current = '1'
    rows[index].scrollIntoView({ block: 'center', inline: 'nearest' })
  }

  // 切换聚合流中某服务的静音状态（Alt+点击或单选聚焦某服务）。
  function toggleMuteTask(taskId: string, solo = false) {
    if (!taskId) return
    if (solo) {
      soloTask.value = soloTask.value === taskId ? '' : taskId
      return
    }
    soloTask.value = ''
    const next = new Set(mutedTasks.value)
    if (next.has(taskId)) next.delete(taskId)
    else next.add(taskId)
    mutedTasks.value = next
  }

  // 切换单条结构化 JSON 日志的就地美化展开状态。
  function toggleJsonRow(entryId: number) {
    const next = new Set(expandedJson.value)
    if (next.has(entryId)) {
      next.delete(entryId)
      jsonHtmlCache.delete(entryId)
    } else {
      next.add(entryId)
    }
    expandedJson.value = next
  }

  // 按日志条目 ID 惰性计算并缓存已展开 JSON 的美化高亮 HTML。
  function jsonPrettyHtml(entryId: number, clean?: string): string {
    const cached = jsonHtmlCache.get(entryId)
    if (cached !== undefined) return cached
    const source = clean ?? parseCache.get(entryId)?.clean ?? ''
    const pretty = formatJsonLogPretty(source)
    const html = highlightCode(pretty, 'json')
    jsonHtmlCache.set(entryId, html)
    if (jsonHtmlCache.size > 512) {
      const oldest = jsonHtmlCache.keys().next().value
      if (oldest !== undefined) jsonHtmlCache.delete(oldest)
    }
    return html
  }

  // 从点击事件提取本机回环链接的端口号，交由宿主在默认浏览器中安全打开。
  function clickLocalPort(e: MouseEvent): number {
    const el = (e.target as Element | null)?.closest?.<HTMLElement>('.logUrlLink[data-open-url]')
    const url = el?.dataset.openUrl || ''
    const m = /^http:\/\/(?:localhost|127\.0\.0\.1):([1-9]\d{0,4})(?:\/|$)/.exec(url)
    if (!m) return 0
    e.preventDefault()
    e.stopPropagation()
    return Number(m[1]) || 0
  }

  // 统一分发画布内本机链接与项目源码路径点击，避免重复解析事件。
  function handleCanvasClick(e: MouseEvent, onFile: (ev: MouseEvent) => void, onPort: (port: number) => void) {
    const port = clickLocalPort(e)
    if (port > 0) {
      onPort(port)
      return
    }
    onFile(e)
  }

  // 点击错误聚合条时筛选并定位到该错误，便于快速排查。
  function focusErrorGroup(group: ErrorGroup) {
    searchOpen.value = true
    filterMode.value = 'find'
    regex.value = false
    query.value = group.sample.slice(0, 60).trim()
    nextTick(() => jump(1))
  }

  // 按页展开更早的匹配行并保留当前阅读位置（兼容旧模式）。
  function showEarlier() {
    const el = box.value
    if (!el || !more.value) return
    const offset = el.scrollHeight - el.scrollTop
    pause()
    clearCursor()
    limit.value += pageSize
    nextTick(() => {
      if (box.value === el) el.scrollTop = el.scrollHeight - offset
    })
  }

  // 重置本栏所有筛选与服务静音状态，恢复最新输出。
  function resetFilters() {
    query.value = ''
    exclude.value = ''
    caseSensitive.value = false
    regex.value = false
    filterMode.value = 'filter'
    level.value = 'all'
    streamFilter.value = 'all'
    since.value = 0
    fold.value = false
    soloTask.value = ''
    mutedTasks.value = new Set()
    latest()
  }

  // 更换任务或终端时清除上一来源的日志与订阅游标。
  function reset() {
    seq.value = 0
    lastId.value = 0
    hasPrev.value = false
    structured.value = false
    entries.value = []
    pendingEntries = []
    pending.value = undefined
    pendingCount.value = 0
    pendingErrors.value = 0
    truncated.value = false
    rawText.value = ''
    searchOpen.value = false
    excludeEditorOpen.value = false
    expandedJson.value = new Set()
    parseCache.clear()
    jsonHtmlCache.clear()
    resetFilters()
  }

  // 窄栏筛选菜单触发的排除词编辑入口，展开查找栏并聚焦排除词输入框。
  function openExcludeEditor() {
    searchOpen.value = true
    excludeEditorOpen.value = true
    nextTick(() => {
      excludeInput.value?.focus()
      excludeInput.value?.select()
    })
  }

  // 打开查找时选中旧关键词；关闭查找仅清理关键词与查找暂停，保留等级/时间/折叠筛选。
  function find(open = true) {
    searchOpen.value = open
    if (open) {
      nextTick(() => {
        search.value?.focus()
        search.value?.select()
      })
    } else {
      excludeEditorOpen.value = false
      query.value = ''
      exclude.value = ''
      clearCursor()
      latest()
      box.value?.focus({ preventScroll: true })
    }
  }

  // 新内容到达时保护本栏的非空选区，跨栏选择不用于复制或排查。
  function selectedRange() {
    const sel = window.getSelection?.()
    if (sel?.anchorNode && !sel.isCollapsed && box.value?.contains(sel.anchorNode) && box.value.contains(sel.focusNode)) return sel
  }

  // 只在用户执行复制或排查时读取选中文本。
  function selection() {
    return selectedRange()?.toString() || ''
  }

  return reactive({
    id,
    terminal,
    label,
    text,
    hasContent,
    structured,
    entries,
    lastId,
    hasPrev,
    seq,
    query,
    exclude,
    caseSensitive,
    regex,
    regexError,
    filterMode,
    level,
    streamFilter,
    errorsOnly,
    since,
    fold,
    wrap,
    showTime,
    projectDir,
    searchOpen,
    excludeEditorOpen,
    filtered,
    paused,
    pending,
    pendingCount,
    pendingErrors,
    truncated,
    rendered,
    virtualWindow,
    rulerMarks,
    aggregateServices,
    mutedTasks,
    soloTask,
    expandedJson,
    plain,
    full,
    more,
    matchCount,
    cursor,
    errCursor,
    activeRowId,
    box,
    bindBox,
    bindSearch,
    bindExclude,
    openExcludeEditor,
    receive,
    receiveSnapshot,
    receiveAppend,
    receiveReset,
    pause,
    latest,
    onScroll,
    jump,
    jumpError,
    jumpToRow,
    toggleMuteTask,
    toggleJsonRow,
    jsonPrettyHtml,
    handleCanvasClick,
    focusErrorGroup,
    showEarlier,
    resetFilters,
    reset,
    find,
    selection,
  })
}

export type OutputPane = ReturnType<typeof createOutputPane>
