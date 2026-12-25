import { computed, reactive, ref } from 'vue'
import type { createServices } from './services'
import type { PanelState } from './panel'
import type { createApi } from './api'
import type { createChat } from './chat'
import type { createSettings } from './settings'

type Item = {ID:string; Text:string; State:string; Session:number; Exploration:number}
type Plan = {Version:number; Items:Item[]; Preferences:string[]}

// 项目切换只加载当前需求，不在记录、排期或查看时调用模型。
export function createWorkflow(state:PanelState, api:ReturnType<typeof createApi>, chat:ReturnType<typeof createChat>, settings:ReturnType<typeof createSettings>, services:ReturnType<typeof createServices>) {
  const visible=computed(()=>services.workspaceView.value==='workflow'), busy=ref(false), ready=ref(false), error=ref('')
  const project=ref(''), tab=ref('需求'), text=ref(''), editing=ref(''), prefs=ref(''), lead=ref('')
  const leads=['Codex','Antigravity','Claude Code']
  const plan=ref<Plan>({Version:0,Items:[],Preferences:[]})
  const dirty=computed(()=>!!text.value || prefs.value!==plan.value.Preferences.join('\n'))
  const search=ref(''), stage=ref('全部')
  // 已应用的工作树随会话自动归档，无需用户再标记一次。
  function archived(i:Item){
    return i.State==='已完成' || i.State==='已放弃' || i.State==='已合并' || !!session(i.Session)?.TreeApplied
  }
  // 按会话进度统计，失败和失效关联保留在待处理列表。
  function bucket(i:Item){
    if(archived(i))return '归档'
    if(i.State==='稍后')return '稍后'
    const value=status(i)
    if(['待验收','方案待确认','测试失败','需检查工作树','待确认'].includes(value))return '待查看'
    if(['进行中','等待中','发送中'].includes(value))return '进行中'
    return '待处理'
  }
  const activeRows=computed(()=>plan.value.Items.filter(i=>!archived(i)&&i.State!=='稍后'))
  const stages=computed(()=>['全部','待处理','进行中','待查看'].map(name=>({
    name,count:activeRows.value.filter(i=>name==='全部'||bucket(i)===name).length
  })))
  const rows=computed(()=>plan.value.Items.filter(i=>{
    const type=bucket(i)
    if(tab.value==='需求' ? type==='稍后'||type==='归档'||(stage.value!=='全部' && type!==stage.value) : type!==tab.value)return false
    return i.Text.toLowerCase().includes(search.value.trim().toLowerCase())
  }))
  // 已删除、已重新关联到其他项目的会话不可跳转。
  function session(id:number) {
    return state.sessions.value.find(s=>s.ID===id && s.Project===project.value && !s.Detached)
  }
  // 进度直接读取会话，避免把任务结束等同于用户验收通过。
  function status(i:Item) {
    const id=i.Session||i.Exploration
    if(i.State==='已合并' || session(i.Session)?.TreeApplied)return '已合并'
    if(!id || ['已完成','已放弃','稍后'].includes(i.State))return i.State
    const s=session(id)
    if(!s)return '会话不可用'
    if(state.pending.value.has(id))return '发送中'
    if(!s.SendID && !s.Messages?.length)return '草稿'
    if(s.Verification?.Status==='failed')return '测试失败'
    if(s.TreeIssue)return '需检查工作树'
    return s.Status==='已完成' ? (i.Session ? '待验收':'方案待确认') : s.Status
  }
  // 映射需求状态语义色，区分失败阻断、待关注、进行中、待验收、已完成与中性态。
  function tone(i:Item) {
    const value=status(i)
    if(['测试失败','失败','超时','会话不可用'].includes(value))return 'danger'
    if(['需检查工作树','待确认','等待中','草稿'].includes(value))return 'warn'
    if(['进行中','发送中'].includes(value))return 'live'
    if(['待验收','方案待确认','待执行'].includes(value))return 'brand'
    if(['已合并','已完成'].includes(value))return 'done'
    return 'muted'
  }
  // API 使用项目编号和版本号隔离并发写入。
  function path(id=project.value){return '/api/plan?project='+encodeURIComponent(id)}
  // 切换项目时清理旧列表，失败时不允许用空数据覆盖已有记录。
  async function load(id:string){
    if(busy.value)return
    if(project.value!==id){
      tab.value='需求';stage.value='全部';search.value=''
    }
    project.value=id
    ready.value=false
    plan.value={Version:0,Items:[],Preferences:[]}
    error.value=editing.value=text.value=prefs.value=''
    if(!id)return
    busy.value=true
    try{
      const p=await api.apiRequest<Plan>(path())
      plan.value={Version:p.Version,Items:p.Items||[],Preferences:p.Preferences||[]}
      prefs.value=plan.value.Preferences.join('\n')
      ready.value=true
    }catch(e){error.value=String(e)}
    finally{busy.value=false}
  }
  // 切换主工作面时保留未完成的需求草稿和筛选。
  async function open(){
    if(visible.value)return
    services.expanded.value=false
    services.workspaceView.value='workflow'
    if(dirty.value || busy.value)return
    if(!lead.value){
      const preferred=settings.globalSettings.value.agent.defaultLead
      lead.value=leads.includes(preferred)?preferred:leads[0]
    }
    const id=state.project.value?.ID||state.projects.value.find(p=>p.ID===project.value)?.ID||state.projects.value[0]?.ID||''
    await load(id)
  }
  const undo=ref<{id:string; previous:string[]; version:number}>()
  let timer=0
  // 只保存用户选中或明确要求记住的内容，不切换页面。
  async function capture(id:string,text:string){
    if(!state.projects.value.some(p=>p.ID===id))return
    try{
      const before=await api.apiRequest<Plan>(path(id))
      const previous=before.Preferences||[]
      const Preferences=[...new Set([...previous,...text.split(/\r?\n/).map(v=>v.trim()).filter(Boolean)])]
      if(Preferences.length===previous.length){api.showToast('这条偏好已记住');return}
      const next=await api.apiRequest<Plan>(path(id),'POST',{...before,Items:before.Items||[],Preferences})
      sync(id,next)
      undo.value={id,previous,version:next.Version}
      if(window.setTimeout){
        window.clearTimeout(timer)
        timer=window.setTimeout(()=>{undo.value=undefined},6500)
      }
    }catch(e){api.showToast('偏好保存失败 · '+String(e))}
  }
  // 使用最新列表更新偏好，不覆盖其他项目草稿。
  function sync(id:string,next:Plan){
    if(project.value!==id || !ready.value)return
    if(prefs.value===plan.value.Preferences.join('\n'))prefs.value=next.Preferences.join('\n')
    plan.value=next
  }
  // 撤销只接受刚写入的版本，避免回滚后续编辑。
  async function revert(){
    const item=undo.value
    if(!item)return
    undo.value=undefined
    try{
      const latest=await api.apiRequest<Plan>(path(item.id))
      if(latest.Version!==item.version)throw new Error('内容已更新，请在项目偏好里编辑')
      sync(item.id,await api.apiRequest<Plan>(path(item.id),'POST',{...latest,Preferences:item.previous}))
      api.showToast('已撤销')
    }catch(e){api.showToast('撤销失败 · '+String(e))}
  }
  // 持久化成功后才更新界面或开始发送。
  async function save(items:Item[],preferences=plan.value.Preferences){
    if(!ready.value || busy.value)return false
    busy.value=true
    error.value=''
    try{
      plan.value=await api.apiRequest<Plan>(path(),'POST',{Version:plan.value.Version,Items:items,Preferences:preferences})
      prefs.value=plan.value.Preferences.join('\n')
      return true
    }catch(e){error.value=String(e);return false}
    finally{busy.value=false}
  }
  // 一行一条，去除空白和完全重复的偏好。
  function remember(){return save(plan.value.Items,[...new Set(prefs.value.split(/\r?\n/).map(v=>v.trim()).filter(Boolean))])}
  // 原地修改单条需求，保留关联对话和其余需求顺序。
  function update(i:Item,patch:Partial<Item>){return save(plan.value.Items.map(v=>v.ID===i.ID?{...v,...patch}:v))}
  // 补充描述只修改需求原文，不向执行中的会话追加消息。
  function edit(i?:Item){editing.value=i?.ID||'';text.value=i?.Text||''}
  // 新记录初始待处理，记录本身不消耗额度。
  async function record(){
    const Text=text.value.trim()
    if(!Text)return
    const row=plan.value.Items.find(i=>i.ID===editing.value)
    if(row ? await update(row,{Text}) : await save([newItem(Text),...plan.value.Items])){
      edit();stage.value='全部';search.value=''
    }
  }
  // 记录和直接启动共用需求结构。
  function newItem(Text:string):Item{
    return {ID:crypto.randomUUID(),Text,State:'待处理',Session:0,Exploration:0}
  }
  // 直接启动时只写一次需求和会话关联，不需要先保存或排期。
  function start(explore=false){
    if(text.value.trim() && !editing.value)return launch(newItem(text.value.trim()),explore,true)
  }
  // 反馈和验收复用原会话已有的继续发送与工作树应用操作。
  function jump(id:number){
    const s=session(id)
    if(!s || busy.value || dirty.value)return
    state.filter.value=s.Status==='已归档'?'已归档':'全部'
    state.query.value=''
    chat.select(s)
  }
  // 探索走只读计划；正式开发独立开树，保留模型权限和手动验收。
  async function launch(i:Item, explore=false, fresh=false){
    if(busy.value || !ready.value || !visible.value || tab.value!=='需求' || (!fresh && (dirty.value || !rows.value.includes(i))) || i.Session || (explore && session(i.Exploration)))return
    const id=chat.reserveSession(), agent=lead.value
    const patch=explore?{Exploration:id}:{Session:id,State:'待执行'}
    if(!await (fresh?save([{...i,...patch},...plan.value.Items]):update(i,patch)))return
    if(fresh){edit();stage.value='全部';search.value=''}
    if(!visible.value){
      await update(i,{Session:i.Session,Exploration:i.Exploration,State:i.State})
      return
    }
    chat.create(project.value,'','',true,agent,undefined,false,id)
    const s=state.active.value!, d=state.draft.value!
    s.DevelopmentMode=explore?'local':'parallel'
    d.plan=explore
    d.text=(explore?'探索方案 · ':'开发需求 · ')+i.Text+'\n\n'+(explore?'结合现有实现，给出可比较的方案、简短交互示例和待确认的关键决策，先不要修改项目。':'请实现需求，并验证相关行为。')
    // 需求分配只启动指定助手，避免原文里的模型名称额外触发协作。
    d.dismissedCollaborators=leads.filter(l=>l!==agent)
    if(!explore && chat.selectedPermission.value.id==='read'){
      state.notice.value='当前助手只有只读权限。需求已填入草稿，请选择编辑权限后发送。'
      return
    }
    // 保留权限限制及账号异常时的原生提示和草稿。
    chat.send(s)
  }
  return reactive({visible,busy,ready,error,project,tab,text,editing,prefs,lead,leads,dirty,rows,session,status,tone,load,open,search,stage,stages,start,undo,capture,revert,remember,update,edit,record,jump,launch})
}
