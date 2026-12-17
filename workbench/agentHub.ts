import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import type { createChat } from './chat'
import type { AccountTasks } from './instances'
import type { PanelState } from './panel'
import type { createSettings } from './settings'
import type { createUsage } from './usage'
import { standaloneChat, type Profile, type Relay } from './types'

type QuotaWindow = { label: string; remaining: number; reset: number; time: string; expired: boolean; low: boolean }
type Account = AccountTasks & {
  id: string; key: string; name: string; model: string; info: string; plan?: string
  p?: Profile; api?: Relay; current: boolean; preferred: boolean; disabled: boolean
  missing?: boolean; checking?: boolean; authenticating?: boolean; loggedIn?: boolean; needsLogin?: boolean
  running: number; windows: QuotaWindow[]; remaining?: number; quota?: string; problem?: boolean
}
type AccountGroup = { provider: string; label: string; items: Account[] }

// 将账号、模型和客户端配置留在同一个管理弹窗内，导航不会改动会话。
export function createAgentHub(state: PanelState, chat: ReturnType<typeof createChat>,
  usage: ReturnType<typeof createUsage>, settings: ReturnType<typeof createSettings>) {
  const { instances } = chat
  const { relay } = chat.controls
  const { agentHubCards, agentHubOpen } = usage
  const hubProvider = ref('Codex')
  const hubTab = ref<'accounts' | 'models' | 'diagnostics'>('models')
  const hubSearch = ref(''), accountFilter = ref(''), accountSort = ref('')
  const hubModelSearch = ref(''), starredOnly = ref(false), projectScope = ref(false)
  const addProvider = ref('')
  const hubLocked = computed(() => !!(addProvider.value || instances.form || instances.preview ||
    instances.saving || instances.dialogBusy || relay.form))
  const provider = computed(() => relay.open ? 'API' : hubProvider.value)
  const hubCard = computed(() => agentHubCards.value.find(c => c.name === provider.value))
  const showAccounts = computed(() => relay.open || hubTab.value === 'accounts' || hubCard.value?.installed === false)
  const hubRoot = ref<HTMLElement>()
  const refreshingAccounts = ref(false)
  const now = ref(Date.now())

  // 给每个周期标注本地重置时间，已到期的余量不参加告警和排序。
  function quotaWindows(p: Profile): QuotaWindow[] {
    return instances.quotaWindows(p).map(w => {
      const reset = w.reset > 0 && Number.isFinite(new Date(w.reset).getTime()) ? w.reset : 0
      const expired = reset > 0 && reset <= now.value
      const time = reset ? new Date(reset).toLocaleString('zh-CN',
        {month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', hour12:false}) : ''
      return { ...w, reset, time, expired, low:!expired && w.remaining <= settings.globalSettings.value.usage.quotaLowPercent }
    })
  }

  // 仅索引公开字段，默认账号按提供商分别推导，当前会话以显式绑定优先。
  const accountGroups = computed(() => {
    const active = state.active.value
    const groups: AccountGroup[] = []
    for (const name of instances.agents) {
      if (provider.value !== 'all' && provider.value !== name) continue
      const claude = name === 'Claude Code'
      const rows = instances.allRows.filter(row => !!row.p.Claude === claude)
      const preferred = rows.find(row => !row.p.Disabled)?.p.Name
      const bound = (claude ? active?.ClaudeProfile : active?.Profile) || preferred
      const missing = agentHubCards.value.some(c => c.name === name && c.installed === false)
      const items = rows.map(({p, count, login, ...row}): Account => {
        const status = instances.health[p.Name]
        const windows = quotaWindows(p)
        const valid = windows.filter(w => !w.expired)
        const problem = !p.Disabled && (missing || !!(login && !status?.Checking && !row.loggedIn))
        return {
          ...row, p, id:p.Name, key:p.Name, name:p.Label || p.Name, disabled:!!p.Disabled,
          current:active?.Lead === name && bound === p.Name, preferred:p.Name === preferred,
          plan:status?.Plan, missing, checking:status?.Checking, authenticating:status?.Authenticating,
          info:p.Disabled ? '已禁用' : missing ? '未安装 CLI' : login || '待检测',
          model:p.Model || '跟随 CLI', running:count, windows, problem,
          remaining:valid.length ? Math.min(...valid.map(w => w.remaining)) : undefined,
          quota:!p.Disabled && !windows.length && !status?.Windows?.length && row.loggedIn ? status?.Quota : ''
        }
      })
      if (items.length) groups.push({provider:name, label:name, items})
    }
    if (provider.value === 'all' || provider.value === 'API') {
      for (const group of relay.groups) {
        const items = group.items.map((api): Account => {
          const tasks = instances.taskSummary(api.ID)
          return {
            ...tasks, api, id:api.ID, key:'api:' + api.ID, name:api.Name, model:api.Model, disabled:false,
            current:active?.Lead === 'API' && active.RelayID === api.ID, preferred:false,
            info:relay.protocols[api.Protocol] || api.Protocol, windows:[],
            running:tasks.list.filter(s => state.busy(s)).length
          }
        })
        groups.push({provider:'API', label:group.label, items})
      }
    }
    return groups
  })

  // 只在最近一次窗口重置时重新标记过期状态，不自动发起网络请求。
  if (typeof document !== 'undefined') {
    const visible = ref(!document.hidden)
    // 恢复窗口时校准时间，隐藏期间取消待触发的计时器。
    function syncVisibility() {
      visible.value = !document.hidden
      if (visible.value) now.value = Date.now()
    }
    document.addEventListener('visibilitychange', syncVisibility)
    onScopeDispose(() => document.removeEventListener('visibilitychange', syncVisibility))
    const nextReset = computed(() => {
      if (!agentHubOpen.value || !visible.value || !showAccounts.value) return 0
      const times = accountGroups.value.flatMap(g => g.items.flatMap(a =>
        a.windows.filter(w => w.reset && !w.expired).map(w => w.reset)))
      return times.length ? Math.min(...times) : 0
    })
    watch(nextReset, (time, _, onCleanup) => {
      if (!time) return
      const timer = window.setTimeout(() => { now.value = Date.now() }, Math.max(1, Math.min(time - Date.now(), 2147483647)))
      onCleanup(() => window.clearTimeout(timer))
    })
  }

  // 未知和已重置的窗口排在有有效额度的账号之后，排序不改变默认账号。
  function compareAccounts(a: Account, b: Account) {
    if (accountSort.value === 'name') return a.name.localeCompare(b.name, 'zh-CN', { numeric:true })
    if (a.remaining === undefined || b.remaining === undefined) return Number(a.remaining === undefined) - Number(b.remaining === undefined)
    return accountSort.value === 'low' ? a.remaining - b.remaining : b.remaining - a.remaining
  }

  // 状态筛选可与多个关键词组合，不搜索目录、角色指令或任何密钥。
  function matches(a: Account, filter: string) {
    switch (filter) {
      case 'current': return a.current
      case 'default': return a.preferred
      case 'running': return a.running > 0
      case 'pending': return a.pending > 0
      case 'attention': return a.problem || a.pending || a.errors || a.windows.some(w => w.low)
      case 'low': return a.windows.some(w => w.low)
      case 'disabled': return a.disabled
      case 'login': return a.needsLogin
      case 'unchecked': return a.info === '待检测' || a.windows.some(w => w.expired)
      default: return true
    }
  }
  const searched = computed(() => {
    const terms = hubSearch.value.trim().toLowerCase().split(/\s+/)
    return accountGroups.value.map(g => ({...g, items:g.items.filter(a => {
      const text = [g.provider, g.label, a.name, a.id, a.model, a.info, a.plan, a.api?.Base].join(' ').toLowerCase()
      return terms.every(t => text.includes(t))
    })}))
  })
  const directory = computed(() => searched.value.map(g => {
    const items = g.items.filter(a => matches(a, accountFilter.value))
    if (accountSort.value) items.sort(compareAccounts)
    return {...g, items}
  }).filter(g => g.items.length))
  const quickFilters = computed(() => {
    const rows = searched.value.flatMap(g => g.items)
    const options = [['', '全部'], ['attention', '待处理'], ['running', '运行中']]
    if (provider.value === 'all' || provider.value === 'Codex') options.push(['low', '低额度'])
    return options.map(([id,label]) => ({id, label, count:rows.filter(a => matches(a,id)).length}))
  })

  // 单个账号检测中时仍可刷新其他账号，正在提交整个批次时阻止重复点击。
  const checkable = computed(() => directory.value.flatMap(g =>
    g.items.filter(a => a.p && !a.disabled && !a.missing && !a.checking && !a.authenticating)))
  const checkingAccounts = computed(() => refreshingAccounts.value || (!checkable.value.length &&
    directory.value.some(g => g.items.some(a => a.checking && !a.authenticating))))
  // 按点击时的列表发起检测，每次发送前再次校验账号归属和最新状态。
  async function refreshAccounts() {
    if (refreshingAccounts.value || hubLocked.value || !checkable.value.length) return
    const targets = checkable.value
    refreshingAccounts.value = true
    try {
      for (const a of targets) {
        const status = instances.health[a.id]
        const p = instances.config(a.id)
        if (p && !p.Disabled && !!p.Claude === !!a.p?.Claude && !status?.Checking && !status?.Authenticating) {
          await state.command('probeProfile', 0, {Profile:a.id})
        }
      }
    } finally {
      refreshingAccounts.value = false
    }
  }

  // 清空当前列表的限制，保留用户选定的排序。
  function clearAccountFilters() {
    accountFilter.value = hubSearch.value = ''
  }

  // 换页时清理行内操作，避免在另一个账号上留下移除确认。
  function clearAccountActions() {
    instances.expanded = instances.removing = instances.exporting = relay.remove = ''
    instances.includeRole = false
  }
  watch([hubSearch, accountFilter, hubTab], clearAccountActions)

  // 按提供商切换管理范围，表单和系统选择器打开时禁止跳转。
  function chooseProvider(name: string) {
    if (hubLocked.value) return
    clearAccountFilters()
    clearAccountActions()
    hubModelSearch.value = accountSort.value = ''
    starredOnly.value = projectScope.value = false
    hubProvider.value = name
    relay.open = name === 'API'
    instances.claudeTab = name === 'Claude Code'
    hubTab.value = name === 'all' || name === 'API' || (instances.ready && instances.agents.includes(name)) ? 'accounts' : 'models'
    instances.feedback = relay.notice = ''
  }

  // 直接从供应商行进入登录、已有目录或 API 表单，不再连续选择两次。
  function startAccount(method: string, name = addProvider.value) {
    addProvider.value = ''
    if (hubLocked.value) return
    if (method === 'template') {
      void instances.dialog('import')
      return
    }
    chooseProvider(name)
    if (name === 'API') {
      if (!relay.busy && !relay.error) relay.edit()
    } else if (instances.ready && instances.agents.includes(name) && hubCard.value?.installed !== false) {
      instances.editProfile(undefined, method === 'login')
    }
  }

  // 保留总览的搜索、筛选和滚动位置，编辑独立副本后原地返回。
  function editDirectoryAccount(name: string, id: string) {
    if (hubLocked.value) return
    clearAccountActions()
    if (name === 'API') {
      const a = relay.accounts.find(a => a.ID === id)
      if (a && !relay.busy && !relay.error) relay.edit(a)
    } else {
      const p = instances.config(id)
      if (p && !!p.Claude === (name === 'Claude Code')) instances.editProfile(p)
    }
  }

  // 已发送、运行中和带不兼容附件的对话要单独新建，不能转移历史。
  function needsNewSession(a: Account) {
    const s = state.active.value, d = state.draft.value
    return !s || s.Detached || chat.controls.pickerLocked.value || !!(a.api && (d?.files.length || d?.images.length || d?.loading))
  }

  // 无活动项目时使用独立对话，任务执行期间始终保留原会话。
  function useDirectoryAccount(name: string, a: Account) {
    if (hubLocked.value || a.disabled || a.missing || a.authenticating) return
    if (a.api) {
      if (name !== 'API' || !relay.accounts.some(r => r.ID === a.id) || relay.error) return
    } else {
      const p = instances.config(a.id)
      if (!instances.agents.includes(name) || usage.missing.value.includes(name) ||
          agentHubCards.value.some(c => c.name === name && c.installed === false)) return
      if (!p || p.Disabled || !!p.Claude !== (name === 'Claude Code') || instances.health[a.id]?.Authenticating) return
    }
    const s = state.active.value
    if (!s || s.Detached) chat.create(standaloneChat, '', '', false)
    else if (state.busy(s)) chat.create(s.Project, '', '', false)
    if (a.api) relay.choose(a.id)
    else chat.controls.useHubAccount(a.id, name)
  }

  // 模型使用与对话选择器相同的检索规则，账号搜索不会影响此处。
  const hubModels = computed(() => {
    const name = provider.value
    if (!hubCard.value) return []
    const models = usage.modelGroups(name, hubModelSearch.value).flatMap(g => g.items)
    return starredOnly.value ? models.filter(m => usage.favorite(name, m.id)) : models
  })
  // 活动项目变更后重新选择作用范围，避免沿用上一个项目的选择。
  watch(() => state.project.value?.ID, () => { projectScope.value = false })
  const scopedModel = computed(() => projectScope.value && state.project.value ? usage.projectDefaultModel(provider.value) :
    settings.globalSettings.value.agent.defaultModels[provider.value] || '')
  const scopedEffort = computed(() => projectScope.value && state.project.value ? usage.projectDefaultEffort(provider.value) :
    settings.globalSettings.value.agent.defaultEfforts[provider.value] || '')
  const scopedEfforts = computed(() => (projectScope.value && state.project.value ? hubCard.value?.projectEfforts : hubCard.value?.efforts) || [])
  // 模型和推理强度都按所选作用范围保存，避免连点造成回执乱序。
  const modelSaving = ref(false)
  async function saveModelPreference(value: string, effort = false) {
    if (modelSaving.value || !hubCard.value || hubLocked.value || (projectScope.value && !state.project.value)) return
    const save = projectScope.value ?
      (effort ? usage.setProjectDefaultEffort : usage.setProjectDefaultModel) :
      (effort ? usage.setGlobalDefaultEffort : usage.setGlobalDefaultModel)
    modelSaving.value = true
    try { await save(provider.value, value) }
    finally { modelSaving.value = false }
  }

  // 键盘查找只作用于弹窗，退出时先关闭行内操作或清除本页检索。
  function hubKey(e: KeyboardEvent) {
    if (e.isComposing) return
    if (hubLocked.value) {
      if (e.key === 'Escape') e.stopPropagation()
      return
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
      const search = hubRoot.value?.querySelector<HTMLInputElement>('input[type=search]')
      if (search) {
        e.preventDefault()
        search.focus()
        search.select()
      }
    }
    if (e.key !== 'Escape') return
    if (instances.removing || instances.exporting || relay.remove || instances.expanded) clearAccountActions()
    else if (showAccounts.value && (hubSearch.value || accountFilter.value)) clearAccountFilters()
    else if (hubTab.value === 'models' && (hubModelSearch.value || starredOnly.value)) {
      hubModelSearch.value = ''
      starredOnly.value = false
    } else return
    e.preventDefault()
    e.stopPropagation()
  }

  // 打开时定位到当前接入方式；模板跨提供商应用后恢复原页的目录类型。
  watch(agentHubOpen, open => {
    if (open) {
      now.value = Date.now()
      chooseProvider(state.active.value?.Lead || 'Codex')
      nextTick(() => hubRoot.value?.focus())
    } else {
      clearAccountFilters()
      addProvider.value = ''
      clearAccountActions()
    }
  }, {flush:'sync'})
  watch(() => !!(instances.form || instances.preview), editing => {
    if (!editing) instances.claudeTab = provider.value === 'Claude Code'
  })
  watch(() => instances.ready, ready => {
    if (ready && agentHubOpen.value && instances.agents.includes(provider.value)) hubTab.value = 'accounts'
  })
  return {
    directory, accountGroups, hubProvider, hubCard, hubTab, hubRoot, hubKey, hubLocked, chooseProvider,
    showAccounts, accountFilter, accountSort, hubSearch, quickFilters, clearAccountFilters,
    checkingAccounts, checkable, refreshAccounts, addProvider, startAccount, editDirectoryAccount,
    useDirectoryAccount, needsNewSession, hubModelSearch, hubModels, starredOnly, projectScope,
    scopedModel, scopedEffort, scopedEfforts, modelSaving, saveModelPreference,
  }
}
