import { computed, nextTick, reactive, ref, shallowRef, watch } from 'vue'
import { renderAnsiLogs, stripAnsiText } from './format'

type OutputLevel = 'all' | 'err' | 'warn' | 'info'

// 每个输出栏单独管理筛选、跟随和定位，暂停时只保留一份最新快照。
export function createOutputPane(id: 1 | 2 | 3) {
  const terminal = id === 3
  const label = terminal ? '终端输出' : id === 2 ? '第二栏日志' : '主栏日志'
  const pageSize = terminal ? 1500 : 2500
  const text = ref(''), query = ref(''), level = ref<OutputLevel>('all')
  const since = ref(0), fold = ref(false), wrap = ref(true), searchOpen = ref(false)
  const paused = ref(false), truncated = ref(false), seq = ref(0), cursor = ref(0)
  const limit = ref(pageSize), clock = ref(Date.now())
  const box = shallowRef<HTMLElement>(), search = shallowRef<HTMLInputElement>()
  const pending = shallowRef<{text:string; truncated:boolean}>()
  let hold = false
  const errorsOnly = computed({
    get: () => level.value === 'err',
    set: enabled => { level.value = enabled ? 'err' : 'all' },
  })
  const filtered = computed(() => !!query.value.trim() || level.value !== 'all' || !!since.value || fold.value)
  const rendered = computed(() => renderAnsiLogs(text.value, query.value, false, limit.value, {
    levelFilter:level.value, sinceMinutes:since.value, foldDuplicates:fold.value, linkFiles:true,
    nowMs:since.value ? clock.value : undefined,
  }))
  const plain = computed(() => rendered.value.plain)
  const full = computed(() => stripAnsiText(text.value))
  const more = computed(() => rendered.value.matched - rendered.value.visible)

  // 仅当画布仍在跟随时调整位置，避免覆盖用户刚刚进行的滚动。
  function follow() {
    const el = box.value
    if (el && !paused.value) el.scrollTop = el.scrollHeight
  }
  // 模板循环通过函数引用绑定单个节点。
  function bindBox(el: HTMLElement | null) { box.value = el || undefined }
  // 记录当前栏的查找输入框。
  function bindSearch(el: HTMLInputElement | null) { search.value = el || undefined }
  watch(box, (el, _, cleanup) => {
    if (!el) return
    follow()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(follow)
    observer.observe(el)
    cleanup(() => observer.disconnect())
  }, {flush:'post'})

  // 清除当前命中行，保留筛选条件。
  function clearCursor() {
    cursor.value = 0
    box.value?.querySelector('[data-current]')?.removeAttribute('data-current')
  }
  watch([query,level,since,fold], () => {
    clearCursor()
    limit.value = pageSize
    clock.value = Date.now()
  }, {flush:'sync'})
  watch([text,query,level,since,fold,wrap,clock], follow, {flush:'post'})

  // 暂停时不替换 DOM，保证正在选取或阅读的文本稳定。
  function pause() {
    hold = true
    paused.value = true
  }
  // 立即应用累积的最新输出，恢复自动滚动。
  function latest() {
    hold = false
    paused.value = false
    clearCursor()
    if (pending.value) {
      text.value = pending.value.text
      truncated.value = pending.value.truncated
      pending.value = undefined
    }
    if (since.value) clock.value = Date.now()
    limit.value = pageSize
    nextTick(follow)
  }
  // 手动上滚时暂停，滚回底部时自动恢复；搜索定位和显式暂停保持锁定。
  function onScroll() {
    const el = box.value
    if (!el || hold) return
    if (el.scrollHeight - el.scrollTop - el.clientHeight > 8) paused.value = true
    else if (paused.value) latest()
  }
  // 只接收当前版本之后的输出，时间筛选沿用已有的前台刷新节奏。
  function receive(value: string | null | undefined, version?: number, cut = false) {
    const updateTime = since.value && !paused.value && Date.now() - clock.value >= 15000
    if (updateTime && !selectedRange()) clock.value = Date.now()
    if (value == null || version && version <= seq.value) return
    seq.value = version || 0
    if (value && !paused.value && selectedRange()) pause()
    if (paused.value && value) {
      pending.value = {text:value, truncated:cut}
      return
    }
    if (!value && paused.value) latest()
    text.value = value
    truncated.value = cut
  }
  // 在已渲染的匹配行间循环，定位时固定当前快照。
  function jump(step: number) {
    const el = box.value
    if (!el || !query.value.trim()) return
    const rows = el.querySelectorAll<HTMLElement>('.logLine')
    if (!rows.length) return
    const from = cursor.value ? cursor.value - 1 : step > 0 ? -1 : 0
    clearCursor()
    const index = (from + step + rows.length) % rows.length
    cursor.value = index + 1
    pause()
    rows[index].dataset.current = '1'
    rows[index].scrollIntoView({block:'center',inline:'nearest'})
  }
  // 按页展开更早的匹配行并保留当前阅读位置。
  function showEarlier() {
    const el = box.value
    if (!el || !more.value) return
    const offset = el.scrollHeight - el.scrollTop
    pause()
    clearCursor()
    limit.value += pageSize
    nextTick(() => { if (box.value === el) el.scrollTop = el.scrollHeight - offset })
  }
  // 重置本栏筛选，恢复最新输出。
  function resetFilters() {
    query.value = ''
    level.value = 'all'
    since.value = 0
    fold.value = false
    latest()
  }
  // 更换任务或终端时清除上一来源的状态。
  function reset() {
    seq.value = 0
    pending.value = undefined
    truncated.value = false
    text.value = ''
    searchOpen.value = false
    resetFilters()
  }
  // 打开查找时选中旧关键词，关闭时撤销筛选以避免隐藏新输出。
  function find(open = true) {
    searchOpen.value = open
    if (open) nextTick(() => { search.value?.focus(); search.value?.select() })
    else {
      resetFilters()
      box.value?.focus({preventScroll:true})
    }
  }
  // 新内容到达时保护本栏的非空选区，跨栏选择不用于复制或排查。
  function selectedRange() {
    const sel = window.getSelection?.()
    if (sel?.anchorNode && !sel.isCollapsed && box.value?.contains(sel.anchorNode) && box.value.contains(sel.focusNode)) return sel
  }
  // 只在用户执行复制或排查时读取选中文本。
  function selection() { return selectedRange()?.toString() || '' }
  return reactive({
    id, terminal, label, text, seq, query, level, errorsOnly, since, fold, wrap, searchOpen, filtered,
    paused, pending, truncated, rendered, plain, full, more, cursor, box,
    bindBox, bindSearch, receive, pause, latest, onScroll, jump, showEarlier, resetFilters, reset, find, selection,
  })
}

export type OutputPane = ReturnType<typeof createOutputPane>
