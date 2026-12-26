import { computed, nextTick, reactive, ref, watch, type Ref } from 'vue'
import { formatModelName } from '../format'
import type { Session } from './tools'

export type Selection = { id: string; effort: string; write: boolean }
type Model = { id: string; agent: string; account: string; name: string; efforts: string[]; default: string; favorite?: boolean; readOnly?: boolean }
type Catalog = { models: Model[]; default: string }
type Memory = { stars: Record<string, boolean>; efforts: Record<string, string>; projects: Record<string, string> }
const sample: Catalog = {
  default: 'codex',
  models: [
    { id: 'codex', agent: 'Codex', account: '主账号', name: 'GPT-5.5', efforts: ['low', 'medium', 'high', 'xhigh'], default: 'high', favorite: true },
    { id: 'mini', agent: 'Codex', account: '主账号', name: 'GPT-5.4 Mini', efforts: ['low', 'medium', 'high'], default: 'medium' },
    { id: 'work', agent: 'Codex', account: '工作账号', name: 'GPT-5.5', efforts: ['medium', 'high', 'xhigh'], default: 'medium' },
    { id: 'sonnet', agent: 'Claude Code', account: '个人', name: 'Sonnet', efforts: ['low', 'medium', 'high'], default: 'high' },
    { id: 'opus', agent: 'Claude Code', account: '个人', name: 'Opus', efforts: ['medium', 'high', 'max'], default: 'high' },
    { id: 'neon', agent: 'Antigravity', account: '工作账号', name: 'Gemini Neon', efforts: ['low', 'medium', 'high', 'xhigh'], default: 'high' },
  ],
}

export function modelPicker(
  demo: boolean,
  page: Ref<string>,
  projectKey: Ref<string>,
  active: Ref<Session | null>,
  maySend: Ref<boolean>,
  canWrite: Ref<boolean>,
  allow: () => boolean,
  refreshHost: () => Promise<void>,
  switching?: Ref<boolean>,
) {
  const storage = demo ? 'orvix.demo.models' : 'orvix.mobile.models'
  const memory = reactive<Memory>({ stars: {}, efforts: {}, projects: {} })
  try {
    const saved = JSON.parse(localStorage.getItem(storage) || '{}')
    for (const key of ['stars', 'efforts', 'projects'] as const) {
      if (saved[key] && typeof saved[key] === 'object') memory[key] = saved[key]
    }
  } catch { /* 浏览器禁用存储时仅保留本次选择 */ }
  const save = () => { try { localStorage.setItem(storage, JSON.stringify(memory)) } catch {} }
  const catalog = ref<Catalog | undefined>(demo ? sample : undefined)
  const open = ref(false)
  const query = ref('')
  const group = ref('')
  const loading = ref(false)
  const locked = computed(() => page.value !== 'new')
  const hasCatalog = computed(() => demo || catalog.value !== undefined)
  const visible = computed(() => hasCatalog.value && (page.value === 'new' ? canWrite.value : page.value === 'detail' && maySend.value))
  const allowWrite = computed(() => (demo || allow()) && !current.value?.readOnly)
  const models = computed(() => (catalog.value?.models || []).map(row => ({
    ...row,
    raw: row.name,
    name: demo ? row.name : formatModelName(row.name, row.agent),
  })))
  const groups = computed(() => ['收藏', ...new Set(models.value.map(m => m.agent))])
  const starred = (m: Model) => memory.stars[m.id] ?? !!m.favorite
  const rows = computed(() => {
    const normalize = (text: string) => text.toLowerCase().replace(/[\s._-]+/g, '')
    const q = normalize(query.value)
    if (!q) return models.value.filter(m => group.value === '收藏' ? starred(m) : m.agent === group.value)
    const rank = (text: string) => { const v = normalize(text); return v === q ? 0 : v.startsWith(q) ? 1 : v.includes(q) ? 2 : 3 }
    return models.value.map(m => ({ m, score: Math.min(...[m.name, m.raw, m.account, m.agent, m.agent + m.name].map(rank)) }))
      .filter(v => v.score < 3).sort((a, b) => a.score - b.score || Number(starred(b.m)) - Number(starred(a.m))).map(v => v.m)
  })
  const key = computed(() => locked.value
    ? (projectKey.value ? projectKey.value + ':' : '') + 'session:' + active.value?.id
    : 'new:' + projectKey.value)
  const edits = ref<Record<string, Selection>>({})
  const remembered = (m: Model) => {
    const old = memory.efforts[m.id]
    return m.efforts.includes(old) ? old : m.default
  }
  const selection = computed<Selection | undefined>(() => {
    if (!hasCatalog.value) return undefined
    if (edits.value[key.value]) return edits.value[key.value]
    if (locked.value && (!demo || active.value?.selection)) return active.value?.selection
    const id = (!locked.value && memory.projects[key.value]) || catalog.value?.default
    const m = models.value.find(row => row.id === id)
    return id ? { id, effort: m ? remembered(m) : '', write: false } : undefined
  })
  const current = computed(() => {
    const row = models.value.find(m => m.id === selection.value?.id)
    if (!row) return null
    if (row.efforts.length && !row.default) return { ...row, efforts: ['', ...row.efforts] }
    return row
  })
  const error = computed(() => {
    if (!visible.value || loading.value || switching?.value) return ''
    if (!models.value.length) return '主机暂无可用模型，请检查登录或刷新'
    if (!current.value) return '原模型或账号不可用，请重新选择'
    const s = selection.value!
    if (s.effort && !current.value.efforts.includes(s.effort)) return '推理强度已变更，请重新选择'
    if (s.write && !allowWrite.value) return current.value.readOnly ? '该模型只支持只读任务' : '主机已关闭写入权限'
    return ''
  })
  function remember(s: Selection) {
    edits.value[key.value] = s
    memory.efforts[s.id] = s.effort
    if (!locked.value) memory.projects[key.value] = s.id
    save()
  }
  const effort = computed({
    get: () => selection.value?.effort || '',
    set: (value: string) => {
      if (selection.value && current.value?.efforts.includes(value)) remember({ ...selection.value, effort: value })
    },
  })
  const write = computed({
    get: () => !!selection.value?.write,
    set: (value: boolean) => {
      if (!locked.value && allowWrite.value && selection.value) edits.value[key.value] = { ...selection.value, write: value }
    },
  })
  function choose(m: Model) {
    remember({ id: m.id, effort: m.id === current.value?.id && !error.value ? effort.value : remembered(m), write: locked.value ? !!active.value?.writes : !m.readOnly && allowWrite.value && write.value })
    if (query.value) { query.value = ''; group.value = m.agent }
  }
  function star(m: Model) { memory.stars[m.id] = !starred(m); save() }
  function close() {
    if (!open.value) return
    open.value = false
    void nextTick(() => document.querySelector<HTMLElement>('.model-trigger')?.focus({ preventScroll: true }))
  }
  function show() {
    query.value = ''
    group.value = current.value?.agent || groups.value[1] || '收藏'
    open.value = true
    void nextTick(() => document.querySelector<HTMLElement>('.model-close')?.focus({ preventScroll: true }))
  }
  async function refresh() {
    if (loading.value) return
    loading.value = true
    try { if (!demo) await refreshHost() } finally { loading.value = false }
  }
  function effortLabel(v: string) {
    return ({ low: '低', medium: '中', high: '高', xhigh: '超高', max: '最高', minimal: '最低', none: '关闭' } as Record<string, string>)[v] || v || '默认'
  }
  watch([key, visible], () => { open.value = false }, { flush: 'sync' })
  watch(() => active.value?.selection, (value, old) => {
    if (value && old && locked.value && (value.id !== old.id || value.effort !== old.effort || value.write !== old.write)) delete edits.value[key.value]
  })
  watch(models, () => { if (!groups.value.includes(group.value)) group.value = current.value?.agent || groups.value[1] || '收藏' })
  watch([query, group], () => { if (open.value) document.querySelector('.model-list')?.scrollTo(0, 0) }, { flush: 'post' })
  function resetProject() {
    open.value = false
    if (!demo) catalog.value = undefined
  }
  function reset() {
    edits.value = {}
    resetProject()
  }
  const label = computed(() => {
    const m = current.value
    if (!m) return ''
    return m.account && models.value.some(row => row.agent === m.agent && row.name === m.name && row.id !== m.id) ? m.name + ' · ' + m.account : m.name
  })
  const pick = reactive({ label, visible, open, show, close, current, effort, write, allowWrite, error, query, groups, group, rows, choose, star, starred, effortLabel, refresh, loading, locked })
  return { pick, key, catalog, selection, reset, resetProject, accepted: (k: string) => { delete edits.value[k] } }
}
