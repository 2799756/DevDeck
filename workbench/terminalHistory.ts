import { computed, nextTick, reactive, ref, watch, type Ref } from 'vue'
import type { GlobalSettings } from './types'

const historyStorage = 'orvix.shellHistory'
const sensitiveInput = /(?:password|passwd|secret|api[_-]?key|token|authorization|cookie|credential)["']?\s*(?:[=:]|\s+\S)|\bbearer\s+\S|(?:sk-|gh[pousr]_|github_pat_)[\w-]{8,}|:\/\/[^/\s]+@|private key/i

const passwordAssignment = /(?:^|[\s_:."'-])(?:pass|pwd)["']?\s*[=:]/i
const httpCredentials = /(?:^|\s)(?:-u\s*|--(?:proxy-)?user[=\s]+)["']?[^\s:]+:\S/

// 过滤不适合写入历史或收藏的输入，包括旧版本已保存的敏感命令。
export function canKeepCommand(line: string) {
  return !!line.trim() && !/[\0\r\n]/.test(line) && !sensitiveInput.test(line) &&
    !passwordAssignment.test(line) && !httpCredentials.test(line)
}

// 隔离每个项目、工作树和标签页的历史位置，搜索结果只回填命令行。
export function createTerminalHistory(key: Ref<string>, input: Ref<Record<string,string>>,
  field: Ref<HTMLInputElement | undefined>, terminal: Ref<GlobalSettings['terminal']>, offline: boolean) {
  const records = reactive<Record<string,string[]>>(Object.create(null))
  const positions = new Map<string,{index:number; draft:string}>()
  const historyOpen = ref(false), historyQuery = ref(''), historyIndex = ref(0)
  const historyField = ref<HTMLInputElement>(), historyList = ref<HTMLElement>()
  const historyRows = computed(() => {
    const q = historyQuery.value.trim().toLowerCase()
    const lines = records[key.value] || []
    return [...new Set(lines.slice().reverse().filter(s => s.toLowerCase().includes(q)))]
  })

  // 历史条数受设置限制，关闭持久化时移除本地副本。
  function persist() {
    try {
      if (terminal.value.persistHistory && Object.keys(records).length)
        localStorage.setItem(historyStorage, JSON.stringify(records))
      else localStorage.removeItem(historyStorage)
    } catch { /* 浏览器存储不可用时仍保留当前窗口的历史。 */ }
  }
  // 浏览器等真实设置返回后再加载，避免默认上限提前裁剪。
  watch(() => [terminal.value.persistHistory, terminal.value.historyLimit], () => {
    const limit = terminal.value.historyLimit
    if (terminal.value.persistHistory) {
      try {
        const data = JSON.parse(localStorage.getItem(historyStorage) || '{}')
        for (const [id, lines] of Object.entries(data)) {
          if (!Array.isArray(lines) || records[id]) continue
          const safe = lines.filter(s => typeof s === 'string' && canKeepCommand(s))
          if (safe.length) records[id] = safe.slice(-limit)
        }
      } catch { /* 跳过无效历史。 */ }
    }
    for (const id of Object.keys(records)) records[id] = records[id].slice(-limit)
    positions.clear()
    persist()
  }, {immediate:offline, flush:'sync'})
  watch(historyQuery, () => { historyIndex.value = 0 }, {flush:'sync'})

  // 相邻的相同输入只保留一份。
  function rememberCommand(id:string, line:string) {
    positions.delete(id)
    if (!canKeepCommand(line)) return
    const lines = records[id] ??= []
    if (lines.at(-1) !== line) lines.push(line)
    lines.splice(0, Math.max(0, lines.length - terminal.value.historyLimit))
    persist()
  }
  // 允许只清空当前标签，设置页仍可一次清空全部。
  function clearHistory(all = false) {
    if (all) {
      for (const id of Object.keys(records)) delete records[id]
      positions.clear()
    } else {
      delete records[key.value]
      positions.delete(key.value)
    }
    persist()
    toggleHistory(false)
  }
  // 打开历史时清空上次检索词，关闭后回到输入框。
  function toggleHistory(open = !historyOpen.value) {
    historyOpen.value = open
    historyQuery.value = ''
    historyIndex.value = 0
    nextTick(() => (open ? historyField.value : field.value)?.focus())
  }
  // 只回填选择项，需用户再按一次回车才会执行。
  function recallCommand(line?:string) {
    if (!line) return
    input.value[key.value] = line
    positions.delete(key.value)
    toggleHistory(false)
  }
  // 在历史列表内用方向键选择，保留中文输入法的选词操作。
  function historyKeydown(e:KeyboardEvent) {
    if (e.isComposing) return
    if (e.key === 'Escape') toggleHistory(false)
    else if (e.key === 'Enter') recallCommand(historyRows.value[historyIndex.value])
    else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      historyIndex.value = Math.max(0, Math.min(historyRows.value.length - 1, historyIndex.value + (e.key === 'ArrowDown' ? 1 : -1)))
      nextTick(() => historyList.value?.children[historyIndex.value]?.scrollIntoView({block:'nearest'}))
    } else return
    e.preventDefault()
  }
  // 在历史末端恢复开始翻阅之前的未提交输入。
  function shellKeydown(e:KeyboardEvent) {
    const id = key.value
    if (!id || e.isComposing || e.keyCode === 229) return
    if (e.ctrlKey && e.key.toLowerCase() === 'r' && !e.altKey && !e.shiftKey) {
      e.preventDefault()
      e.stopPropagation()
      toggleHistory(true)
      return
    }
    const lines = records[id]
    if (!lines?.length || e.ctrlKey || e.altKey || e.shiftKey || e.metaKey || !['ArrowUp','ArrowDown'].includes(e.key)) return
    e.preventDefault()
    const pos = positions.get(id) || {index:lines.length, draft:input.value[id] || ''}
    pos.index = Math.max(0, Math.min(lines.length, pos.index + (e.key === 'ArrowUp' ? -1 : 1)))
    input.value[id] = lines[pos.index] ?? pos.draft
    if (pos.index === lines.length) positions.delete(id)
    else positions.set(id, pos)
  }
  // 用户开始编辑后，下一次翻阅以新的草稿为准。
  function editCommand() { positions.delete(key.value) }
  return {historyOpen, historyField, historyList, historyQuery, historyIndex, commandRows:historyRows, historyKeydown,
    toggleHistory, recallCommand, shellKeydown, editCommand, clearHistory, rememberCommand}
}
