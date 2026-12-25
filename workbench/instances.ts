import {computed, ref, reactive, watch} from 'vue'
import type {CodexProviderInput, Health, Packet, Profile} from './types'
import type {PanelState} from './panel'
import type {createUsage} from './usage'

// 账号由原生端校验并保存，列表上的操作只修改对应的公开字段。
export function createInstances(state:PanelState, usageState:ReturnType<typeof createUsage>) {
  const {saved, command, active, draft}=state
  const agents=['Codex','Claude Code']
  const ready=ref(false)
  let serial=Date.now()
  const profiles = ref<string[]>([])
  const profileError = ref('')
  const catalogs = ref<NonNullable<Packet['Catalogs']>>({})
  const claudeError = ref('')
  const claudeTab = ref(false)
  const configs = ref<Profile[]>([])
  const group = computed(() => configs.value.filter(p=>!!p.Claude===claudeTab.value))
  const claudes = computed(() => configs.value.filter(p=>p.Claude && !p.Disabled))
  const groupError = computed(() => claudeTab.value ? claudeError.value : profileError.value)
  const health = ref<NonNullable<Packet["Health"]>>({})
  const running = ref<Record<string,number>>({})
  const saving = ref(0)
  const feedback = ref('')
  // Codex API Key / 第三方 Responses 中转站配置与测通回执状态（绝不保存明文密钥）。
  const codexProviderBusy = ref(false)
  const codexProviderPending = ref(0)
  const codexProviderNotice = ref('')
  const codexProviderModels = ref<string[]>([])
  const codexProbeTarget = ref('')
  const codexProbeStatus = ref<Record<string, { status: 'ok' | 'err'; label: string; detail: string; at: number }>>({})
  let codexPendingAction: '' | 'addCodexProvider' | 'saveCodexProvider' | 'probeCodexProvider' = ''
  let codexPendingProfile = ''
  let codexPendingFromForm = false
  const autoSwitch = ref(false)
  const switchKey = 'devdeck.codex.newSessionFallback'
  try { autoSwitch.value = window.localStorage?.getItem(switchKey)==='1' } catch {}
  watch(autoSwitch,on=>{
    try { window.localStorage?.setItem(switchKey,on?'1':'0') } catch { feedback.value='仅本次启动生效' }
  })

  // 判断账号健康态是否可直接使用（兼容 ChatGPT、API 密钥和无需 OpenAI 登录的自定义提供方）。
  function isReadyHealth(status?: Health) {
    if (!status) return false
    return !!(status.Login?.startsWith('已登录') || status.Login?.startsWith('已配置') || status.AuthMode === 'custom')
  }

  // 判断实例健康态是否已明确指向未登录或认证失效，排除探测超时文案，避免误清额度或误阻断发送。
  function isAuthInvalidHealth(status?: Health) {
    if (!status || status.Checking || isReadyHealth(status)) return false
    const login = status.Login || ''
    if (/超时/.test(login)) return false
    return login === '未登录' || /身份验证失败|密钥无效|授权已过期|授权失效|登录已失效|重新登录|401/.test(login)
  }

  // 管理页和新会话换号共用账号窗口；API 密钥、自定义提供方与认证失效账号不展示订阅额度窗口。
  function quotaWindows(p:Profile) {
    const status=health.value[p.Name]
    if(p.Claude || p.Disabled || status?.Authenticating || isAuthInvalidHealth(status) || status?.AuthMode==='apikey' || status?.AuthMode==='custom')return []
    const source=p.Name===profiles.value[0] ? usageState.knownLimits.value : usageState.profileLimits.value[p.Name] ?? []
    const live=source.filter(q=>q.Agent==='Codex' && Number.isFinite(q.Remaining) && q.Remaining>=0 && q.Remaining<=100)
    if(live.length)return live.map(q=>({label:q.Name,remaining:q.Remaining,reset:q.Reset}))
    return (status?.Windows||[]).filter(w=>Number.isFinite(w.Remaining) && w.Remaining>=0 && w.Remaining<=100)
      .map(w=>({label:w.Label==='7 天'?'每周':w.Label,remaining:w.Remaining,reset:w.ResetsAt*1000}))
  }

  // 仅对新建会话使用近期检测的有效额度，不沿用已重置的窗口。
  function newSessionProfile() {
    const first = profiles.value[0]
    if (!first || !autoSwitch.value) return first
    const now = Date.now()/1000
    const remaining = (name:string) => {
      const h=health.value[name],p=config(name)
      if (!p || !h?.CheckedAt || now-h.CheckedAt>300 || h.CheckedAt>now || !h.Login.startsWith('已登录') || h.Checking) return -1
      const windows=quotaWindows(p)
      if(!windows.length || windows.some(w=>w.reset>0 && w.reset<=now*1000))return -1
      return Math.min(...windows.map(w=>w.remaining))
    }
    if (remaining(first)!==0) return first
    return profiles.value.find(name=>remaining(name)>0 && (running.value[name]||0)<(config(name)?.Limit||3)) || first
  }

  // 只使用当前会话生效的绑定账号（优先读取待生效的原位切换目标），未绑定的新草稿才回退到默认账号。
  function accountFor(provider:string) {
    if(provider==='Codex')return selected.value
    if(provider==='Claude Code'){
      const sw=draft.value?.pendingSwitch
      if(sw?.lead==='Claude Code' && sw.claudeProfile)return sw.claudeProfile
      return active.value?.ClaudeProfile || claudes.value[0]?.Name || ''
    }
    return ''
  }

  // 查找稳定标识对应的账号。
  function config(name:string) {
    return configs.value.find(p => p.Name===name)
  }

  // 账号快照在五分钟内复用，额度跨过重置点则立即补查一次。
  function quotaFresh(updated:number, resets:number[], now=Date.now()) {
    return updated>0 && updated<=now && now-updated<300_000 &&
      !resets.some(reset=>reset>updated && reset<=now)
  }
  // 登录状态与额度分别计时，实时用量不替代身份检查。
  function needsHealthCheck(name:string) {
    const h=health.value[name]
    return !h?.Checking && !h?.Authenticating && (!h?.Login || !quotaFresh((h.CheckedAt||0)*1000,[]))
  }
  // 次账号使用本账号的实时上报或最近一次探测时间。
  function refreshSecondaryQuota(name:string) {
    const p=config(name), h=health.value[name]
    if(!p || p.Claude || p.Disabled || h?.AuthMode==='apikey' || h?.AuthMode==='custom')return
    const updated=Math.max(h?.QuotaUpdatedAt||0,(h?.CheckedAt||0)*1000)
    if(!quotaFresh(updated,quotaWindows(p).map(w=>w.reset))) void probe(name,true)
  }
  // 列表与对话共用检测入口，短时间内的重复自动请求合并为一次。
  const probes = new Map<string,number>()
  async function probe(name:string, automatic=false) {
    const p=config(name), status=health.value[name]
    if(!p || p.Disabled || status?.Checking || status?.Authenticating || usageState.missing.value.includes(agents[Number(!!p.Claude)]))return
    const now=Date.now()
    if(automatic && now-(probes.get(name)||0)<5000)return
    probes.set(name,now)
    await command('probeProfile',0,{Profile:name})
  }

  // 登录状态、运行任务与排队保护直接显示在账号所在行。
  const accountRows = computed(() => group.value.map(p => {
    const status = health.value[p.Name]
    const login = status?.Checking && !status.Authenticating ? '检测中…' : status?.Login
    return {
      p, count:running.value[p.Name] || 0, login,
      queued:saved.value.some(s=>s.Status==='等待中' && (p.Claude?s.ClaudeProfile:s.Profile)===p.Name),
      needsLogin: !p.Disabled && !status?.Checking && login==='未登录',
      loggedIn: !status?.Checking && isReadyHealth(status),
    }
  }))
  const canAdd = computed(() => configs.value.length < 64)
  const canMountExisting = computed(() => configs.value.length < 64)
  const addingBlocked = computed(() => !ready.value || !canAdd.value || !!groupError.value || !!saving.value ||
    group.value.some(p=>health.value[p.Name]?.Authenticating))
  let afterSave: { name:string; claude:boolean; login:boolean } | undefined

  // 为新增或挂载的本地账号生成不重复的稳定标识。
  function nextAccountId(claude: boolean) {
    const base = claude ? 'Claude' : 'Codex'
    let id = base
    for (let n = 2; configs.value.some(c => c.Name.toLowerCase() === id.toLowerCase()); n++) id = base + n
    return id
  }

  // 自动分配不重名标识并创建独立登录账号。
  async function addAccount() {
    if (addingBlocked.value) return
    const id=nextAccountId(claudeTab.value)
    const p:Profile={Name:id,Home:'',Label:'',Role:'',Model:'',Effort:'',Disabled:false,Limit:3,Timeout:3,
      Color:claudeTab.value?'#bf6342':'#365bce',Claude:claudeTab.value}
    await changeProfile('addLoginProfile',p)
    if(!feedback.value)return p.Name
  }

  // 添加或重新启用账号后检测登录，改名和切换默认值不会启动授权。
  async function changeProfile(Action:'addLoginProfile'|'addProfile'|'saveProfile'|'defaultProfile'|'removeProfile', Config:Profile) {
    if (saving.value) return
    const enabling=Action==='saveProfile' && !Config.Disabled && config(Config.Name)?.Disabled
    afterSave = Action==='addLoginProfile' || Action==='addProfile' || enabling
      ? {name:Config.Name, claude:!!Config.Claude, login:Action==='addLoginProfile'} : undefined
    saving.value = ++serial
    feedback.value = ''
    try { await window.workbenchCommand({Action, Config, ID:0, SendID:saving.value}) }
    catch { afterSave=undefined; feedback.value = '无法保存，请检查工作台连接'; saving.value = 0 }
  }

  // 发起 Codex API Key / 第三方中转站的新建、编辑或免费测通请求。
  async function submitCodexProvider(
    Action: 'addCodexProvider' | 'saveCodexProvider' | 'probeCodexProvider',
    CodexProvider: CodexProviderInput,
    rowTarget = '',
  ) {
    if (codexProviderPending.value || codexProviderBusy.value) return false
    const seq = ++serial
    codexProviderPending.value = seq
    codexPendingAction = Action
    codexPendingProfile = rowTarget || CodexProvider.Profile || ''
    codexPendingFromForm = !rowTarget
    codexProbeTarget.value = Action === 'probeCodexProvider' ? (rowTarget || '__form__') : ''
    if (!rowTarget) {
      codexProviderNotice.value = ''
      if (Action === 'probeCodexProvider') codexProviderModels.value = []
    }
    try {
      await window.workbenchCommand({ Action, CodexProvider, ID: 0, SendID: seq })
      return true
    } catch {
      if (!rowTarget) codexProviderNotice.value = '操作失败，请检查工作台连接'
      if (Action === 'probeCodexProvider' && rowTarget) {
        codexProbeStatus.value = {
          ...codexProbeStatus.value,
          [rowTarget]: { status: 'err', label: '连接失败', detail: '操作失败，请检查工作台连接', at: Date.now() },
        }
      }
      codexPendingAction = ''
      codexPendingProfile = ''
      codexPendingFromForm = false
      codexProbeTarget.value = ''
      codexProviderBusy.value = false
      codexProviderPending.value = 0
      return false
    }
  }

  // 清除 Codex 中转站表单临时提示与已拉取模型候选，不影响行级已保存测通徽标。
  function clearCodexProviderState() {
    codexProviderNotice.value = ''
    codexProviderModels.value = []
  }

  // 保存后只更新列表，新增账号在确认归属后登录或检测已有授权。
  function receive(p:Packet){
    ready.value=!!p.InstanceReady
    configs.value=p.Configs||[]
    profiles.value=configs.value.filter(c=>!c.Disabled&&!c.Claude).map(c=>c.Name)
    running.value=p.Running||{}
    health.value=p.Health||{}
    profileError.value=p.ProfileError||''
    claudeError.value=p.ClaudeError||''
    catalogs.value=p.Catalogs||{}
    const validIds = new Set(configs.value.map(c => c.Name))
    for (const key of Object.keys(codexProbeStatus.value)) {
      if (!validIds.has(key)) delete codexProbeStatus.value[key]
    }
    // 首屏只有默认账号的模型时，切换会话也应读到这份快照。
    const first=profiles.value[0]
    if(first && !catalogs.value[first] && (p.Models?.length || p.ModelError)){
      catalogs.value={...catalogs.value,[first]:{Models:p.Models||[],Error:p.ModelError||''}}
    }
    // 处理 Codex API Key / 中转站的新建、保存与测通回执（先写文案与模型，再释放 pending 锁）。
    if (codexProviderPending.value && p.CodexProviderSeq === codexProviderPending.value) {
      codexProviderBusy.value = !!p.CodexProviderBusy
      if (!p.CodexProviderBusy) {
        const msg = p.CodexProviderNotice || ''
        const list = p.CodexProviderModels || []
        const action = codexPendingAction
        const target = codexPendingProfile
        const fromForm = codexPendingFromForm
        if (fromForm) {
          codexProviderNotice.value = msg
          if (action === 'probeCodexProvider') codexProviderModels.value = list
        }
        if (action === 'probeCodexProvider' && target) {
          const ok = list.length > 0 || /\d+\s*ms/i.test(msg)
          codexProbeStatus.value = {
            ...codexProbeStatus.value,
            [target]: {
              status: ok ? 'ok' : 'err',
              label: ok ? '✓ ' + (msg || '连接正常') : '测通失败',
              detail: msg || (ok ? '接口连通' : '无法连接目标接口'),
              at: Date.now(),
            },
          }
        }
        codexPendingAction = ''
        codexPendingProfile = ''
        codexPendingFromForm = false
        codexProbeTarget.value = ''
        codexProviderPending.value = 0
      }
    } else if (!codexProviderPending.value) {
      codexProviderBusy.value = !!p.CodexProviderBusy
    }
    if(!saving.value || saving.value!==p.Changed)return
    const added=afterSave
    afterSave=undefined
    feedback.value=p.ChangeError||''
    saving.value=0
    if(!added || p.ChangeError)return
    const account=config(added.name)
    if(!account || account.Disabled || !!account.Claude!==added.claude)return
    probes.delete(added.name)
    if(added.login)void command('loginProfile',0,{Profile:added.name})
    else void probe(added.name)
  }

  // 选择不同实例时重置对应的可选模型，不更改另一提供方。
  function choose(name:string,claude:boolean,defaults?:{model:string;effort:string}){
    const s=active.value,d=draft.value,p=config(name)
    if(!s || !d || !p || p.Disabled || !!p.Claude!==claude || health.value[name]?.Authenticating || usageState.providers.value.has(s.ID))return
    const model=defaults?.model ?? (p.Model||''),effort=defaults?.effort ?? (p.Effort||'')
    if(claude){s.ClaudeProfile=name;d.claude=s.ClaudeModel=model;d.ce=s.ClaudeEffort=effort}
    else{s.Profile=name;d.model=s.Model=model;d.effort=s.Effort=effort;d.fast=undefined}
  }
  // 当前生效的 Codex 账号，存在待生效的原位切换目标时优先反映目标账号。
  const selected=computed(()=>{
    const sw=draft.value?.pendingSwitch
    if(sw?.lead==='Codex' && sw.profile)return sw.profile
    return active.value?.Profile||profiles.value[0]||''
  })
  // 即时清除旧实例的模型选项，随后按当前实例加载。
  function refresh(){
    const name=selected.value
    if(ready.value && name && profiles.value.includes(name) && !health.value[name]?.Authenticating) void command('instanceModels',0,{Profile:name})
  }
  watch(selected,name=>{
    if(!ready.value)return
    state.models.value=catalogs.value[name]?.Models||[]
    state.modelError.value=catalogs.value[name]?.Error||''
    refresh()
  })
  // 指明需要登录或重新认证的账号，未配置、认证失效或正在授权时保留原会话草稿。
  function issue(team:string[]):{
    provider:string
    message:string
    login?:string
    relogin?:boolean
    manageId?:string
    probeId?:string
    tone?:'info'|'warn'|'err'
    waiting?:boolean
  }|undefined{
    if(!ready.value)return
    for(const provider of team){
      if(!agents.includes(provider))continue
      const claude=provider==='Claude Code'
      const name=accountFor(provider)
      if(!name){
        if(configs.value.some(p=>!!p.Claude===claude))return {provider,message:'请先启用 '+provider+' 账号'}
        if(claude ? claudeError.value : profileError.value)return {provider,message:provider+' 账号不可用'}
        return {provider,message:'登录 '+provider+' 后即可开始对话',login:''}
      }
      const p=config(name)
      if(!p||p.Disabled||!!p.Claude!==claude)return {provider,message:provider+' 账号不可用'}
      const status=health.value[name]
      if(status?.Authenticating)return {provider,message:provider+' · '+status.Login,waiting:true}
      if(status?.Login==='未登录')return {provider,message:provider+' 账号未登录',login:name}
      if(isAuthInvalidHealth(status)){
        const label=p.Label?.trim()||name
        if(!claude && (status?.AuthMode==='apikey' || status?.Managed)){
          return {provider,message:`${label} 认证失败或密钥无效，请更新配置`,manageId:name,probeId:name,tone:'err'}
        }
        return {provider,message:`${label} 登录已失效或被撤销，请重新登录`,login:name,relogin:true,probeId:name,tone:'err'}
      }
    }
  }
  return reactive({
    autoSwitch, newSessionProfile, isReadyHealth, isAuthInvalidHealth, quotaWindows, accountRows, accountFor, probe,
    ready, issue, refresh, agents, receive, choose, selected, catalogs, saving, feedback,
    quotaFresh, needsHealthCheck, refreshSecondaryQuota,
    codexProviderBusy, codexProviderPending, codexProviderNotice, codexProviderModels, codexProbeTarget, codexProbeStatus,
    submitCodexProvider, clearCodexProviderState,
    claudeTab, group, groupError, claudes, configs, canAdd, canMountExisting, addingBlocked,
    health, running, config, nextAccountId, addAccount, changeProfile, profiles, profileError, claudeError,
  })
}
