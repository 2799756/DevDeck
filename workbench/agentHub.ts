import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import type { createChat } from './chat'
import type { PanelState } from './panel'
import type { createSettings } from './settings'
import type { createUsage } from './usage'
import { standaloneChat, type Profile, type Relay } from './types'

type QuotaWindow = { label: string; remaining: number; reset: number; time: string; expired: boolean; low: boolean }
type Account = {
  id: string; key: string; name: string; model: string; info: string; plan?: string
  p?: Profile; api?: Relay; current: boolean; preferred: boolean; disabled: boolean
  missing?: boolean; checking?: boolean; authenticating?: boolean; loggedIn?: boolean; needsLogin?: boolean
  running: number; windows: QuotaWindow[]; queued?: boolean; quota?: string; problem?: boolean
}
type AccountGroup = { provider: string; label: string; items: Account[] }

// 将账号和客户端配置留在同一个管理弹窗内，导航不会改动会话。
export function createAgentHub(state: PanelState, chat: ReturnType<typeof createChat>,
  usage: ReturnType<typeof createUsage>, settings: ReturnType<typeof createSettings>) {
  const { instances } = chat
  const { relay } = chat.controls
  const { agentHubCards, agentHubOpen } = usage
  const hubProvider = ref('Codex')
  const hubSearch = ref('')
  const hubLocked = computed(() => !!(instances.form || instances.preview ||
    instances.saving || instances.dialogBusy || relay.form))
  const provider = computed(() => relay.open ? 'API' : hubProvider.value)
  const hubCard = computed(() => agentHubCards.value.find(c => c.name === provider.value))
  const showAccounts = computed(() => relay.open || (instances.ready && instances.agents.includes(provider.value)))
  const hubRoot = ref<HTMLElement>()
  const refreshingAccounts = ref(false)
  const now = ref(Date.now())

  // 给每个周期标注本地重置时间，已到期的余量不参加告警。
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
      if (provider.value !== name) continue
      const claude = name === 'Claude Code'
      const rows = instances.allRows.filter(row => !!row.p.Claude === claude)
      const preferred = rows.find(row => !row.p.Disabled)?.p.Name
      const bound = (claude ? active?.ClaudeProfile : active?.Profile) || preferred
      const missing = agentHubCards.value.some(c => c.name === name && c.installed === false)
      const items = rows.map(({p, count, login, ...row}): Account => {
        const status = instances.health[p.Name]
        const windows = quotaWindows(p)
        const problem = !p.Disabled && (missing || !!(login && !status?.Checking && !row.loggedIn))
        return {
          ...row, p, id:p.Name, key:p.Name, name:p.Label || p.Name, disabled:!!p.Disabled,
          current:active?.Lead === name && bound === p.Name, preferred:p.Name === preferred,
          plan:status?.Plan, missing, checking:status?.Checking, authenticating:status?.Authenticating,
          info:p.Disabled ? '已禁用' : missing ? '未安装 CLI' : login || '待检测',
          model:p.Model || '跟随 CLI', running:count, windows, problem,
          quota:!p.Disabled && !windows.length && !status?.Windows?.length && row.loggedIn ? status?.Quota : ''
        }
      })
      if (items.length) groups.push({provider:name, label:name, items})
    }
    if (provider.value === 'API') {
      for (const group of relay.groups) {
        const items = group.items.map((api): Account => {
          return {
            api, id:api.ID, key:'api:' + api.ID, name:api.Name, model:api.Model, disabled:false,
            current:active?.Lead === 'API' && active.RelayID === api.ID, preferred:false,
            info:relay.protocols[api.Protocol] || api.Protocol, windows:[],
            running:state.saved.value.filter(s => s.RelayID === api.ID && state.busy(s)).length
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

  // 仅搜索账号公开信息，按原始顺序显示匹配项。
  const directory = computed(() => {
    const terms = hubSearch.value.trim().toLowerCase().split(/\s+/)
    return accountGroups.value.map(g => ({...g, items:g.items.filter(a => {
      const text = [g.provider, g.label, a.name, a.id, a.model, a.info, a.plan, a.api?.Base].join(' ').toLowerCase()
      return terms.every(t => text.includes(t))
    })})).filter(g => g.items.length)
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

  // 换页时清理行内操作，避免在另一个账号上留下移除确认。
  function clearAccountActions() {
    instances.removing = instances.exporting = relay.remove = ''
    instances.includeRole = false
  }
  watch(hubSearch, clearAccountActions)

  // 按提供商切换管理范围，表单和系统选择器打开时禁止跳转。
  function chooseProvider(name: string) {
    if (hubLocked.value) return
    hubSearch.value = ''
    clearAccountActions()
    hubProvider.value = name
    relay.open = name === 'API'
    instances.claudeTab = name === 'Claude Code'
    instances.feedback = relay.notice = ''
  }

  // 保留当前提供商的搜索和滚动位置，编辑独立副本后原地返回。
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
    if (instances.removing || instances.exporting || relay.remove) clearAccountActions()
    else if (hubSearch.value) hubSearch.value = ''
    else return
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
      hubSearch.value = ''
      clearAccountActions()
    }
  }, {flush:'sync'})
  watch(() => !!(instances.form || instances.preview), editing => {
    if (!editing) instances.claudeTab = provider.value === 'Claude Code'
  })
  return {
    directory, accountGroups, hubProvider, hubCard, hubRoot, hubKey, hubLocked, chooseProvider,
    showAccounts, hubSearch,
    checkingAccounts, checkable, refreshAccounts, editDirectoryAccount,
    useDirectoryAccount, needsNewSession,
  }
}
