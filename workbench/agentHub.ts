import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import { confirmAction } from './confirm'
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

// 管理账号和首次登录，切换页面不改变会话。
export function createAgentHub(state: PanelState, chat: ReturnType<typeof createChat>,
  usage: ReturnType<typeof createUsage>, settings: ReturnType<typeof createSettings>) {
  const { instances } = chat
  const { relay } = chat.controls
  const { agentHubCards, agentHubOpen } = usage
  const hubProvider = ref('Codex')
  const hubSearch = ref('')
  const hubBusy = computed(() => !!(instances.saving || relay.busy && relay.form || chat.cliPicking.value))
  const hubLocked = computed(() => hubBusy.value || relay.formDirty)
  const provider = computed(() => relay.open ? 'API' : hubProvider.value)
  const hubCard = computed(() => agentHubCards.value.find(c => c.name === provider.value))
  const showAccounts = computed(() => relay.open || (instances.ready && instances.agents.includes(provider.value)))
  const hubRoot = ref<HTMLElement>()
  const refreshingAccounts = ref('')
  const rename = ref<{id:string; label:string}>()
  const origin = ref<{session:number; lead:string; name:string; id:string}>()
  const pendingLogin = ref('')
  const visible = ref(typeof document === 'undefined' || !document.hidden)
  const installRequest = ref(0)
  let serial = Date.now()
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
      const rows = instances.accountRows
      const preferred = rows.find(row => !row.p.Disabled)?.p.Name
      const bound = instances.accountFor(name)
      const missing = agentHubCards.value.some(c => c.name === name && c.installed === false)
      const items = rows.map(({p, count, login, ...row}): Account => {
        const status = instances.health[p.Name]
        const windows = quotaWindows(p)
        const problem = !p.Disabled && (missing || !!(login && !status?.Checking && !row.loggedIn))
        return {
          ...row, p, id:p.Name, key:p.Name, name:p.Label || p.Name, disabled:!!p.Disabled,
          current:active?.Lead === name && bound === p.Name, preferred:p.Name === preferred,
          plan:status?.Plan, missing, checking:status?.Checking, authenticating:status?.Authenticating,
          info:p.Disabled ? '已禁用' : missing ? '尚未连接' : login || '',
          model:p.Model || '', running:count, windows, problem,
          quota:!p.Disabled && !p.Claude && !missing && !windows.length && !status?.Windows?.length && row.loggedIn ? status?.Quota : ''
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
  const checkingAccounts = computed(() => refreshingAccounts.value===provider.value || (!checkable.value.length &&
    directory.value.some(g => g.items.some(a => a.checking && !a.authenticating))))
  // 进入页面只补查未知或过期的账号，手动刷新仍只作用于筛选结果。
  async function refreshAccounts(automatic=false) {
    if (refreshingAccounts.value===provider.value || hubLocked.value || !checkable.value.length) return
    const name = provider.value
    const targets = checkable.value.filter(a => {
      const h = instances.health[a.id]
      return !automatic || !h?.Login || !!h.CheckedAt && Date.now()/1000 - h.CheckedAt > 300
    })
    if (!targets.length) return
    refreshingAccounts.value = name
    try {
      for (const a of targets) {
        if (!agentHubOpen.value || !visible.value || provider.value !== name || hubCard.value?.installed === false) break
        const status = instances.health[a.id]
        const p = instances.config(a.id)
        if (p && !p.Disabled && !!p.Claude === !!a.p?.Claude && !status?.Checking && !status?.Authenticating) {
          await instances.probe(a.id, automatic)
        }
      }
    } finally {
      if(refreshingAccounts.value===name)refreshingAccounts.value = ''
    }
  }

  // 仅在打开或切换到可见的账号页时查询一次，不随后台快照反复请求。
  watch(() => agentHubOpen.value && visible.value && (showAccounts.value || provider.value==='Antigravity') && !relay.open &&
    hubCard.value?.installed !== false ? provider.value : '', name => {
    if (name==='Antigravity') void state.command('agyModels')
    else if (name) void refreshAccounts(true)
  })

  // 新账号使用隔离登录，受限设备先识别所选账号是否已有授权。
  async function addHubAccount(id='') {
    if(hubLocked.value || chat.cliBusy.value || hubCard.value?.installed===false)return
    const source=origin.value
    const name=provider.value
    const needsProbe=name==='Codex' && !!instances.allowed
    const added=await instances.addAccount(id)
    if(!added || !agentHubOpen.value || name!==provider.value)return
    if(source && source===origin.value)source.id=added
    if(needsProbe)pendingLogin.value=added
  }

  // 已安装的提供商直接进入登录，只有首次安装需要确认来源。
  async function connectProvider() {
    const name = provider.value
    if (!agentHubOpen.value || hubLocked.value || !hubCard.value || chat.cliBusy.value || installRequest.value) return
    if (hubCard.value.installed === false) {
      if (settings.globalSettings.value.agent.cliPaths?.[name]) {
        await chat.restoreAgent(name)
        return
      }
      const request = ++serial
      installRequest.value = request
      if (!await chat.manageCLI(name,'installCLI',request) && installRequest.value === request) {
        installRequest.value = 0
        origin.value = undefined
      }
    } else if (name === 'Antigravity') {
      if(!chat.agyChecking.value && !chat.agyCurrent.value)await chat.manageCLI(name,'openCLI')
    } else if (!accountGroups.value.length) {
      await addHubAccount()
    }
  }

  // 安装回执必须匹配当前请求，失败、换页和关闭窗口后都不再启动登录。
  watch([chat.cliSeq, chat.cliBusy], ([id,busy]) => {
    if (!installRequest.value || id !== installRequest.value || busy) return
    installRequest.value = 0
    // 准备失败仍停留在原入口，用户点击重试成功后可以回到同一份草稿。
    if (hubCard.value?.installed === false && chat.cliAgent.value === provider.value) return
    if (chat.cliMessage.value || chat.cliAgent.value !== provider.value) {
      origin.value=undefined
      return
    }
    if(provider.value==='Antigravity')pendingLogin.value='Antigravity'
    else if (!accountGroups.value.length)void connectProvider()
    else {
      // 已有多个账号时不代选身份，除非从绑定了该账号的草稿进入。
      const available=accountGroups.value[0].items.filter(a=>!a.disabled)
      const selected=instances.accountFor(provider.value)
      if(origin.value?.id===selected || available.length===1 && available[0].id===selected)pendingLogin.value=selected
    }
  })
  watch([agentHubOpen,provider], () => {
    installRequest.value=0
    origin.value=undefined
    rename.value=undefined
    pendingLogin.value=''
  }, {flush:'sync'})

  // 只在明确未登录时继续授权，不覆盖已有身份，也不在检测失败后反复弹窗。
  watch(() => {
    const id=pendingLogin.value
    if(!id || instances.saving || chat.cliBusy.value)return
    if(provider.value==='Antigravity') {
      if(chat.agyChecking.value)return
      return chat.agyNeedsLogin.value ? 'login' : 'done'
    }
    const a=accountGroups.value.flatMap(g=>g.items).find(a=>a.id===id)
    if(a && !a.disabled && !a.missing && (!a.info || a.checking))return
    return a?.needsLogin && !a.running && !a.queued ? 'login' : 'done'
  }, outcome=>{
    if(!outcome)return
    const id=pendingLogin.value
    pendingLogin.value=''
    if(outcome!=='login' || hubLocked.value || !agentHubOpen.value)return
    if(provider.value==='Antigravity')void connectProvider()
    else void state.command('loginProfile',0,{Profile:id})
  })

  // 从对话发起时记住原稿和账号，不改变已绑定的会话。
  async function connectFromChat(name:string, id='') {
    const s=state.active.value
    if(!s || !chat.team.value.includes(name) || agentHubOpen.value)return
    usage.openAgentHub()
    chooseProvider(name)
    if (hubLocked.value || provider.value !== name) return
    const selected=instances.accountFor(name)
    if(id && selected!==id)return
    origin.value={session:s.ID,lead:s.Lead,name,id:name==='Antigravity'?s.AgyProfile || '':selected}
    if (hubCard.value?.installed === false || !id) {
      await connectProvider()
      return
    }
    const a = accountGroups.value.flatMap(g => g.items).find(a => a.id === id)
    if (a?.needsLogin && !a.queued && !a.running && !a.authenticating) await state.command('loginProfile',0,{Profile:id})
  }

  // 登录成功只把焦点还给原对话，不发送草稿，也不关闭用户手动打开的账号页。
  watch(() => {
    const source=origin.value,s=state.active.value
    if(!source)return
    if(s?.ID!==source.session || s.Lead!==source.lead || !chat.team.value.includes(source.name))return 'cancel'
    if(installRequest.value || chat.cliBusy.value || instances.saving || hubCard.value?.installed===false)return
    if(source.name==='Antigravity') {
      if(chat.agyChecking.value || !chat.agyCurrent.value || state.agyError.value)return
      return !source.id || source.id===chat.agyCurrent.value ? 'ready' : 'cancel'
    }
    if(!source.id)return
    if(source.id!==instances.accountFor(source.name))return 'cancel'
    const h=instances.health[source.id]
    if(h?.Login?.startsWith('已登录') && !h.Checking && !h.Authenticating)return 'ready'
  }, status=>{
    if(!status)return
    const source=origin.value
    origin.value=undefined
    if(status==='ready' && source && !hubLocked.value) {
      // 首次登录前创建的草稿没有账号，固定这次选择，之后改默认值不会带走草稿。
      const s=state.active.value
      if(s?.ID===source.session && !usage.providers.value.has(s.ID) && source.id) {
        if(source.name==='Codex')s.Profile ||= source.id
        if(source.name==='Claude Code')s.ClaudeProfile ||= source.id
      }
      agentHubOpen.value=false
      nextTick(()=>{ if(!agentHubOpen.value && state.current.value===source.session)state.editor.value?.focus() })
    }
  })

  // 行内改名只更新显示名称，回车或失焦保存，Esc 恢复原值。
  function renameAccount(a:Account) {
    const draft=rename.value
    if(!draft || draft.id!==a.id)return
    rename.value=undefined
    const p=instances.config(a.id)
    const label=draft.label.trim()
    if(!p || !a.p || p.Home!==a.p.Home || !!p.Claude!==!!a.p.Claude || label===a.name || (!label && !p.Label))return
    void instances.changeProfile('saveProfile',{...p,Label:label})
  }

  // 确认前后都按稳定标识和实时任务状态检查账号归属。
  function canRemoveAccount(a:Account) {
    return !hubLocked.value && !a.running && !a.queued && !a.checking && !a.authenticating &&
      (a.api ? !relay.busy && !relay.error : !instances.groupError)
  }
  // 仅提交已保存的账号，移除不会夹带未保存的密钥或修改。
  async function removeDirectoryAccount(a:Account) {
    if (!canRemoveAccount(a)) return
    const message = a.api ? '移除后，原会话仅可查看。' : '本地登录和历史会话会保留。'
    if (!await confirmAction('移除账号', '移除「' + a.name + '」？' + message, true)) return
    const current=accountGroups.value.flatMap(g=>g.items).find(b=>b.key===a.key)
    if (!agentHubOpen.value || !current || current.p?.Home!==a.p?.Home || current.api?.Base!==a.api?.Base || !canRemoveAccount(current)) return
    if (current.api) await relay.submit('deleteRelay', current.api)
    else if (current.p) await instances.changeProfile('removeProfile', current.p)
  }

  // 切换提供商时清空检索与上次提示，保留当前对话。
  function chooseProvider(name: string) {
    if (hubLocked.value) return
    hubSearch.value = ''
    hubProvider.value = name
    relay.open = name === 'API'
    instances.claudeTab = name === 'Claude Code'
    instances.feedback = relay.notice = ''
  }

  // 已发送、运行中和带不兼容附件的对话要单独新建，不能转移历史。
  function needsNewSession(a: Account) {
    const s = state.active.value, d = state.draft.value
    return !s || s.Detached || chat.controls.pickerLocked.value || !!(a.api && (d?.files.length || d?.images.length || d?.loading))
  }

  // 无活动项目时使用独立对话，任务执行期间始终保留原会话。
  function useDirectoryAccount(name: string, a: Account) {
    if (hubLocked.value || a.disabled || a.missing || a.authenticating || a.problem || a.checking) return
    if (a.api) {
      if (name !== 'API' || !relay.accounts.some(r => r.ID === a.id) || relay.error) return
    } else {
      const p = instances.config(a.id)
      if (!instances.agents.includes(name) || usage.missing.value.includes(name) ||
          agentHubCards.value.some(c => c.name === name && c.installed === false)) return
      const health=instances.health[a.id]
      if (!p || p.Disabled || !!p.Claude !== (name === 'Claude Code') || health?.Authenticating || health?.Checking || health?.Login==='未登录') return
    }
    const s = state.active.value
    if (!s || s.Detached) chat.create(standaloneChat, '', '', false)
    else if (state.busy(s)) chat.create(s.Project, '', '', false)
    if (a.api) relay.choose(a.id)
    else chat.controls.useHubAccount(a.id, name)
  }

  // 表单直接放在账号页，关闭页面时确认是否放弃尚未提交的密钥。
  async function closeHub() {
    if(hubBusy.value)return
    if(relay.formDirty)await relay.closeEditor()
    if(!hubLocked.value)agentHubOpen.value=false
  }

  // 键盘查找只作用于弹窗，退出时先清除本页检索。
  function hubKey(e: KeyboardEvent) {
    if (e.isComposing) return
    if (hubLocked.value) {
      if (e.key === 'Escape') {
        e.stopPropagation()
        void closeHub()
      }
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
    if (e.key !== 'Escape' || !hubSearch.value) return
    hubSearch.value = ''
    e.preventDefault()
    e.stopPropagation()
  }

  // 打开时定位到当前对话使用的提供商。
  watch(agentHubOpen, open => {
    if (open) {
      now.value = Date.now()
      chooseProvider(state.active.value?.Lead || 'Codex')
      nextTick(() => hubRoot.value?.focus())
    } else {
      hubSearch.value = ''
    }
  }, {flush:'sync'})
  return {
    directory, accountGroups, hubProvider, hubCard, hubRoot, hubKey, hubBusy, hubLocked, closeHub, chooseProvider,
    showAccounts, hubSearch, installRequest, connectProvider, connectFromChat,
    checkingAccounts, checkable, refreshAccounts, addHubAccount, rename, renameAccount, canRemoveAccount, removeDirectoryAccount,
    useDirectoryAccount, needsNewSession,
  }
}
