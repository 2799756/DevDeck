import {computed, ref, reactive, watch} from 'vue'
import type {Packet, Profile} from './types'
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
  const allowed = ref<Profile[] | null>(null)
  const addable = computed(() => allowed.value?.filter(a => !configs.value.some(c => c.Name.toLowerCase()===a.Name.toLowerCase() || c.Home?.toLowerCase()===a.Home?.toLowerCase())))
  const health = ref<NonNullable<Packet["Health"]>>({})
  const running = ref<Record<string,number>>({})
  const saving = ref(0)
  const feedback = ref('')
  const autoSwitch = ref(false)
  const switchKey = 'devdeck.codex.newSessionFallback'
  try { autoSwitch.value = window.localStorage?.getItem(switchKey)==='1' } catch {}
  watch(autoSwitch,on=>{
    try { window.localStorage?.setItem(switchKey,on?'1':'0') } catch { feedback.value='仅本次启动生效' }
  })

  // 管理页和新会话换号共用账号窗口；没有实时额度时才回退到该账号的检测结果。
  function quotaWindows(p:Profile) {
    const status=health.value[p.Name]
    if(p.Claude || p.Disabled || status?.Authenticating || status?.Login==='未登录')return []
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

  // 只使用当前会话绑定的账号，未绑定的新草稿才回退到默认账号。
  function accountFor(provider:string) {
    if(provider==='Codex')return selected.value
    if(provider==='Claude Code')return active.value?.ClaudeProfile || claudes.value[0]?.Name || ''
    return ''
  }

  // 查找稳定标识对应的账号。
  function config(name:string) {
    return configs.value.find(p => p.Name===name)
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
      loggedIn: login?.startsWith('已登录'),
    }
  }))
  const canAdd = computed(() => configs.value.length<64 && (claudeTab.value || !allowed.value || !!addable.value?.length))
  const addingBlocked = computed(() => !ready.value || !canAdd.value || !!groupError.value || !!saving.value ||
    group.value.some(p=>health.value[p.Name]?.Authenticating))
  const chooseAllowed = computed(() => !claudeTab.value && (addable.value?.length || 0)>1)
  let afterSave: { name:string; claude:boolean; login:boolean } | undefined

  // 有多个授权账号时只需选名字，其他情况自动命名并分配独立账号。
  async function addAccount(name='') {
    if (addingBlocked.value) return
    const managed=claudeTab.value || !allowed.value
    const seed=managed ? undefined : addable.value?.find(p=>p.Name===name || !name && !chooseAllowed.value)
    if(!managed && !seed)return
    const base=claudeTab.value?'Claude':'Codex'
    let id=base
    for(let n=2;configs.value.some(c=>c.Name.toLowerCase()===id.toLowerCase());n++)id=base+n
    const p:Profile={Name:id,Home:'',Label:'',Role:'',Model:'',Effort:'',Disabled:false,Limit:3,Timeout:3,
      Color:claudeTab.value?'#bf6342':'#365bce',...seed,Claude:claudeTab.value}
    await changeProfile(managed?'addLoginProfile':'addProfile',p)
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
    catch { saving.value = 0; afterSave=undefined; feedback.value = '无法保存，请检查工作台连接' }
  }

  // 保存后只更新列表，新增账号在确认归属后登录或检测已有授权。
  function receive(p:Packet){
    ready.value=!!p.InstanceReady
    configs.value=p.Configs||[]
    profiles.value=configs.value.filter(c=>!c.Disabled&&!c.Claude).map(c=>c.Name)
    allowed.value=p.Allowed??null
    running.value=p.Running||{}
    health.value=p.Health||{}
    profileError.value=p.ProfileError||''
    claudeError.value=p.ClaudeError||''
    catalogs.value=p.Catalogs||{}
    // 首屏只有默认账号的模型时，切换会话也应读到这份快照。
    const first=profiles.value[0]
    if(first && !catalogs.value[first] && (p.Models?.length || p.ModelError)){
      catalogs.value={...catalogs.value,[first]:{Models:p.Models||[],Error:p.ModelError||''}}
    }
    if(!saving.value || saving.value!==p.Changed)return
    const added=afterSave
    afterSave=undefined
    saving.value=0
    feedback.value=p.ChangeError||''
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
    else{s.Profile=name;d.model=s.Model=model;d.effort=s.Effort=effort;d.fast=false}
  }
  const selected=computed(()=>active.value?.Profile||profiles.value[0]||'')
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
  // 指明需要登录的账号，未配置或正在授权时保留原会话草稿。
  function issue(team:string[]):{provider:string;message:string;login?:string;waiting?:boolean}|undefined{
    if(!ready.value)return
    for(const provider of team){
      if(!agents.includes(provider))continue
      const claude=provider==='Claude Code'
      const name=accountFor(provider)
      if(!name){
        if(configs.value.some(p=>!!p.Claude===claude))return {provider,message:'请先启用 '+provider+' 账号'}
        if(claude ? claudeError.value : profileError.value || allowed.value && !addable.value?.length)return {provider,message:provider+' 账号不可用'}
        return {provider,message:'登录 '+provider+' 后即可开始对话',login:''}
      }
      const p=config(name)
      if(!p||p.Disabled||!!p.Claude!==claude)return {provider,message:provider+' 账号不可用'}
      const status=health.value[name]
      if(status?.Authenticating)return {provider,message:provider+' · '+status.Login,waiting:true}
      if(status?.Login==='未登录')return {provider,message:provider+' 账号未登录',login:name}
    }
  }
  return reactive({
    autoSwitch, newSessionProfile, quotaWindows, accountRows, accountFor, probe,
    ready, issue, refresh, agents, receive, choose, selected, catalogs, saving, feedback,
    claudeTab, group, groupError, claudes, configs, allowed, addable, canAdd, chooseAllowed, addingBlocked,
    health, running, config, addAccount, changeProfile, profiles, profileError,
  })
}
