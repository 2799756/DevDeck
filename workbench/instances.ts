import {computed,ref,reactive,watch} from 'vue'
import {confirmAction} from './confirm'
import type {Packet,Profile,Session,Template} from './types'
import type {PanelState} from './panel'
import type {createApi} from './api'
import type {createUsage} from './usage'

export type AccountTasks = {list:Session[]; pending:number; errors:number; queued:boolean}

// 实例设置复用工作台命令、会话和接口，保持目录由原生端校验。
export function createInstances(state:PanelState,api:ReturnType<typeof createApi>,usageState:ReturnType<typeof createUsage>,select:(s:Session)=>void) {
 const {saved,filter,command,active,draft}=state
 const agents=['Codex','Claude Code']
 const ready=ref(false)
  let serial=Date.now()
  const profiles = ref<string[]>([])
  const profileError = ref('')
  const catalogs = ref<NonNullable<Packet['Catalogs']>>({})
  const claudeError = ref('')
  const claudeTab = ref(false)
  const group = computed(() => configs.value.filter(p=>!!p.Claude===claudeTab.value))
  const claudes = computed(() => configs.value.filter(p=>p.Claude && !p.Disabled))
  const defaultName = computed(() => group.value.find(p=>!p.Disabled)?.Name)
  const groupError = computed(() => claudeTab.value ? claudeError.value : profileError.value)

   const configs = ref<Profile[]>([])
  const allowed = ref<Profile[] | null>(null)
  const addable = computed(() => allowed.value?.filter(a => !configs.value.some(c => c.Name.toLowerCase()===a.Name.toLowerCase() || c.Home?.toLowerCase()===a.Home?.toLowerCase())))
  const health = ref<NonNullable<Packet["Health"]>>({})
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

  const running = ref<Record<string,number>>({})
  const form = ref<Profile>()
  const adding = ref(false)
  const loginAfterSave = ref(false)
  const managedHome = computed(()=>adding.value && loginAfterSave.value && (claudeTab.value || !allowed.value))
  let original = ''
  const removing = ref('')
  const saving = ref(0)
  const feedback = ref('')
  const modelProfile=computed(()=>form.value?.Name||'')
  const formModels=computed(()=>catalogs.value[modelProfile.value]?.Models || [])
  const modelError=computed(()=>catalogs.value[modelProfile.value]?.Error||'')
  const formEfforts = computed(() => formModels.value.find(m=>m.Model===form.value?.Model)?.SupportedReasoningEfforts ?? [])

   const dialogBusy = ref(false)
  const exporting = ref('')
  const includeRole = ref(false)
  const preview = ref<Template>()
  const targetName = ref('')
  const canAdd = computed(() => claudeTab.value || !allowed.value || !!addable.value?.length)
  const targets = computed(() => group.value.filter(p=>p.Name!==copySource.value))
  const copySource = ref('')

  // 仅传递操作类型，读写路径由系统选择器决定。
  async function dialog(kind:string,name='') {
    if (dialogBusy.value) return
    dialogBusy.value = true
    feedback.value = ''
    try { receiveDialog(await api.apiRequest('/api/dialog/instance','POST',{Kind:kind,Name:name,WithRole:includeRole.value})) }
    catch (e) { feedback.value=String(e); dialogBusy.value=false }
  }


   // 接收原生选择结果，配置只进入预览，保留目标目录与启用状态。
  function receiveDialog(result:{Kind:string;Error:string;Canceled:boolean;Folder:string;Template?:Template}) {
    dialogBusy.value=false
    if (result.Error) { feedback.value=result.Error; return }
    if (result.Canceled) return
    if (result.Kind==='folder' && form.value) form.value.Home=result.Folder
    if (result.Kind==='export') {
      exporting.value=''
      includeRole.value=false
      feedback.value='已导出实例模板'
    }
    if (result.Template) stageTemplate(result.Template)
  }

  // 在同类型实例之间复制，避免复制绑定目录、标识和登录信息。
  function stageTemplate(t:Template,source='') {
    claudeTab.value=t.Provider==='Claude Code'
    copySource.value=source
    preview.value=t
    removing.value=exporting.value=feedback.value=''
    targetName.value=canAdd.value?'':targets.value[0]?.Name || ''
  }

  // 将模板应用到待编辑副本，保存前仍可核对角色和模型。
  function applyTemplate() {
    const t=preview.value
    if (!t) return
    const p=targets.value.find(p=>p.Name===targetName.value)
    if (!p && (!canAdd.value || targetName.value)) return
    editProfile(p)
    Object.assign(form.value!,{Label:p?p.Label:t.Label,Color:t.Color || '#365bce',Model:t.Model,
      Effort:t.Effort,Role:t.Role || p?.Role || '',Limit:t.Limit || 3,Timeout:t.Timeout || 3})
    preview.value=undefined
    feedback.value='请核对模型和角色指令，保存后生效'
  }

  // 按实际绑定提取任务，优先展示需要操作的会话。
  function tasks(p:Profile | string) {
    const provider=typeof p==='string'?'API':p.Claude?'Claude Code':'Codex'
    const priority:Record<string,number>={'待确认':0,'进行中':1,'等待中':2,'超时':3,'失败':3}
    return saved.value.filter(s=>{
      if(typeof p==='string' ? s.RelayID!==p : (p.Claude?s.ClaudeProfile:s.Profile)!==p.Name)return false
      return s.Status in priority && (s.Status!=='失败' || !s.FailedAgent || s.FailedAgent===provider)
    }).sort((a,b)=>priority[a.Status]-priority[b.Status] || (b.Started||0)-(a.Started||0))
  }

  // 总览和提供商页共用任务摘要，折叠时也能看到待确认和异常数量。
  function taskSummary(p:Profile | string):AccountTasks {
    const list=tasks(p)
    return {list, pending:list.filter(s=>s.Status==='待确认').length,
      errors:list.filter(s=>s.Status==='失败'||s.Status==='超时').length,
      queued:list.some(s=>s.Status==='等待中')}
  }

  // 账号状态与导航选择解耦，避免在总览中串用另一提供商的默认账号。
  const allRows = computed(() => configs.value.map(p => {
    const status = health.value[p.Name]
    const count = running.value[p.Name] || 0
    const login = status?.Checking && !status.Authenticating ? '检测中…' : status?.Login
    return {
      p, ...taskSummary(p), count, login,
      needsLogin: !p.Disabled && !status?.Checking && login==='未登录',
      loggedIn: login?.startsWith('已登录'),
    }
  }))
  const accountRows = computed(()=>allRows.value.filter(row=>!!row.p.Claude===claudeTab.value))

  // 定位原会话，解除不匹配的筛选。
  function openTask(s:Session) {
    filter.value='全部'
    state.query.value=''
    usageState.agentHubOpen.value=false
    select(s)
  }

  // 绑定当前发送编号，避免迟到的停止命令取消下一轮任务。
  function stopTask(s:Session) {
    if (s.SendID && s.Progress!=='正在停止') void command('stop',s.ID,undefined,undefined,s.SendID)
  }

  // 按账号类型统计本地会话，用量不依赖当前打开的提供商页。
  function usage(name:string) {
    const claude=!!config(name)?.Claude
    const list = saved.value.filter(s=>(claude?s.ClaudeProfile:s.Profile)===name)
    const tokens = list.reduce((sum,s)=>sum+(s.InstanceTokens?.[agents[Number(claude)]]||0),0)
    return list.length+' 个会话 · '+(tokens ? tokens.toLocaleString()+' tokens' : '暂无用量数据')
  }

  // 查找稳定标识对应的实例设置。
  function config(name:string) {
    return configs.value.find(p => p.Name===name)
  }

  // 编辑独立副本，取消操作不会修改会话。
  function editProfile(p?:Profile,login=false) {
    if(p)claudeTab.value=!!p.Claude
    if(!p && (!canAdd.value || groupError.value))return
    loginAfterSave.value=login
    adding.value = !p
    const seed = p || (claudeTab.value ? undefined : addable.value?.[0])
    form.value = {Name:'', Home:'', Label:'', Role:'', Model:'', Effort:'', Disabled:false,
      ...seed, Claude:claudeTab.value, Color:seed?.Color || (claudeTab.value?'#bf6342':'#365bce'), Limit:seed?.Limit || 3, Timeout:seed?.Timeout || 3}
    if(!seed){
      const base=claudeTab.value?'Claude':'Codex'
      let name=base
      for(let index=2;configs.value.some(c=>c.Name.toLowerCase()===name.toLowerCase());index++)name=base+index
      form.value.Name=name
    }
    original = JSON.stringify(form.value)
    feedback.value = removing.value = exporting.value = ''
    if (p && !p.Claude && !p.Disabled) void command('instanceModels',0,{Profile:p.Name})
  }

  // 退出编辑时仅对已修改的草稿确认，保留底层账号列表。
  async function closeEditor() {
    if (saving.value || dialogBusy.value) return
    const draft = form.value
    if (draft && JSON.stringify(draft) !== original) {
      if (!await confirmAction('放弃修改', '账号设置尚未保存，确定放弃本次修改？', true)) return
      if (form.value !== draft || saving.value || dialogBusy.value) return
    }
    form.value = preview.value = undefined
    adding.value = loginAfterSave.value = false
    feedback.value = original = ''
  }

  // 保存操作由后台确认，保留未通过校验的表单。
  async function changeProfile(Action:string, Config:Profile) {
    if (saving.value || dialogBusy.value) return
    if(Action==='addProfile' && managedHome.value)Action='addLoginProfile'
    saving.value = ++serial
    feedback.value = ''
    try { await window.workbenchCommand({Action, Config, ID:0, SendID:saving.value}) }
    catch { saving.value = 0; feedback.value = '无法保存，请检查工作台连接' }
  }


 // 使用工作台快照确认设置保存，避免旧回执覆盖编辑中的数据。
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
  // 首屏只有默认目录的模型时，切换监听和编辑器也应读到这份快照。
  const first=profiles.value[0]
  if(first && !catalogs.value[first] && (p.Models?.length || p.ModelError)){
    catalogs.value={...catalogs.value,[first]:{Models:p.Models||[],Error:p.ModelError||''}}
  }
  if(saving.value&&saving.value===p.Changed){
    saving.value=0;feedback.value=p.ChangeError||'已保存'
    if(!p.ChangeError){
      const added = adding.value && form.value?.Name
      const login = loginAfterSave.value
      form.value=undefined;removing.value='';adding.value=loginAfterSave.value=false
      if(added){
        feedback.value=''
        void command(login?'loginProfile':'probeProfile',0,{Profile:added})
      }
    }
  }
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
 // 仅标记主 Agent 实际使用的账号，区分新会话默认值。
 const currentAccount=computed(()=>{
   const s=active.value
   if(!s||s.Lead!==agents[Number(claudeTab.value)])return ''
   return claudeTab.value?s.ClaudeProfile||defaultName.value:selected.value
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
 // 找到本轮第一个需处理的账号，直接定位到对应供应商。
 function issue(team:string[]):{provider:string;message:string;warning?:boolean}|undefined{
   if(!ready.value)return
   let hint
   for(const provider of team){
     if(!agents.includes(provider))continue
     const claude=provider==='Claude Code'
     const name=claude?active.value?.ClaudeProfile||claudes.value[0]?.Name:selected.value
     if(!name)return {provider,message:'请先添加 '+provider+' 账号'}
     const p=config(name)
     if(!p||p.Disabled||!!p.Claude!==claude)return {provider,message:provider+' 账号不可用'}
     const status=health.value[name]
     if(status?.Authenticating)return {provider,message:provider+' · '+status.Login}
     // 用户也可在官方终端登录，旧的未登录快照只提示，不阻止新的尝试。
     if(!hint && status?.Login==='未登录')hint={provider,message:provider+' 账号未登录',warning:true}
   }
   return hint
 }
 return reactive({
   expanded:'', autoSwitch, managedHome, loginAfterSave, newSessionProfile, quotaWindows, allRows, accountRows,
   ready, issue, refresh, agents, receive, choose, selected, currentAccount, catalogs, dialogBusy, exporting,
   includeRole, preview, targetName, canAdd, targets, dialog, stageTemplate, applyTemplate, tasks, taskSummary,
   openTask, stopTask, claudeTab, group, groupError, defaultName, claudes, usage, configs, allowed, addable,
   health, running, form, adding, removing, saving, feedback, formModels, formEfforts, config, editProfile,
   closeEditor, changeProfile, profiles, profileError, modelProfile, modelError,
 })
}
