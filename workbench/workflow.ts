import type { ContextMenuItem } from './types'
import { computed, nextTick, reactive, ref } from 'vue'
import type { createServices } from './services'
import type { PanelState } from './panel'
import type { createApi } from './api'
import type { createChat } from './chat'
import type { createSettings } from './settings'

type Task = {Text:string; After:number; Session:number; Applied?:boolean}
type Check = {Text:string; Done:boolean}
type Item = {ID:string; Text:string; State:string; Session:number; Exploration:number; Priority?:string; Solution?:string; Tasks?:Task[]; Checks?:Check[]; Applied?:boolean}
type Plan = {Version:number; Items:Item[]; Preferences:string[]}

// 项目切换只加载当前需求，不在记录、排期或查看时调用模型。
export function createWorkflow(state:PanelState, api:ReturnType<typeof createApi>, chat:ReturnType<typeof createChat>, settings:ReturnType<typeof createSettings>, services:ReturnType<typeof createServices>) {
  const visible=computed(()=>services.workspaceView.value==='workflow'), busy=ref(false), ready=ref(false), error=ref('')
  const project=ref(''), tab=ref('需求'), text=ref(''), editing=ref(''), prefs=ref(''), lead=ref('')
  const leads=['Codex','Antigravity','Claude Code']
  const plan=ref<Plan>({Version:0,Items:[],Preferences:[]})
  const editor=ref(''), solution=ref(''), checks=ref(''), tasks=ref<Task[]>([]), priority=ref(''), priorityFilter=ref('')
  const feedback=ref(0), reason=ref('')
  const dirty=computed(()=>!!editor.value || !!feedback.value || !!editing.value || !!text.value || prefs.value!==plan.value.Preferences.join('\n'))
  const expanded=ref('')
  const search=ref(''), stage=ref('全部')
  function applied(t:Task|Item){return !!t.Applied || !!session(t.Session)?.TreeApplied}
  function merged(i:Item){return i.State==='已合并'||(i.Tasks?.length ? i.Tasks.every(applied) : applied(i))}
  function accepted(i:Item){return !i.Checks?.some(c=>!c.Done)}
  function started(i:Item){return !!i.Session || !!i.Tasks?.some(t=>t.Session)}
  // 保留未验收的已合并需求。
  function archived(i:Item){
    return i.State==='已完成' || i.State==='已放弃' || i.State==='已合并' || (merged(i) && accepted(i))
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
  function matchesPriority(i:Item){return !priorityFilter.value || i.Priority===priorityFilter.value}
  const filtered=computed(()=>{
    const q=search.value.trim().toLowerCase()
    return plan.value.Items.filter(i=>matchesPriority(i) && (!q ||
      [i.Text,i.Solution,i.Priority,...(i.Tasks||[]).map(t=>t.Text),...(i.Checks||[]).map(c=>c.Text)].join(' ').toLowerCase().includes(q)))
  })
  const activeRows=computed(()=>filtered.value.filter(i=>!archived(i)&&i.State!=='稍后'))
  const stages=computed(()=>['全部','待处理','进行中','待查看'].map(name=>({
    name,count:activeRows.value.filter(i=>name==='全部'||bucket(i)===name).length
  })))
  const rows=computed(()=>filtered.value.filter(i=>{
    // 正在编辑的行不随会话状态改变而消失，保留取消入口。
    if(editor.value===i.ID || returning(i))return true
    const type=bucket(i)
    if(tab.value==='需求' ? type==='稍后'||type==='归档'||(stage.value!=='全部' && type!==stage.value) : type!==tab.value)return false
    return true
  }))
  // 已删除、已重新关联到其他项目的会话不可跳转。
  const sessions=computed(()=>new Map(state.sessions.value.filter(s=>s.Project===project.value && !s.Detached).map(s=>[s.ID,s])))
  function session(id:number) {
    return sessions.value.get(id)
  }
  // 进度直接读取会话，避免把任务结束等同于用户验收通过。
  function status(i:Item) {
    if(merged(i))return accepted(i)?'已合并':'待验收'
    if(['已完成','已放弃','稍后'].includes(i.State))return i.State
    if(i.Tasks?.length){
      const statuses:string[]=i.Tasks.map(t=>taskStatus(i,t))
      return ['待确认','测试失败','需检查工作树','会话不可用','失败','超时','待验收','进行中','发送中','等待中','草稿','已停止','待处理','已归档'].find(v=>statuses.includes(v))||'待处理'
    }
    if(i.Session)return progress(i.Session,false)
    if(i.Solution || !i.Exploration)return i.State
    return progress(i.Exploration,true)
  }
  function blocked(i:Item,t:Task){return !!t.After && !applied(i.Tasks![t.After-1])}
  function taskStatus(i:Item,t:Task){
    return applied(t)?'已合并':t.Session?progress(t.Session,false):blocked(i,t)?'等待前置合并':'待处理'
  }
  function progress(id:number,explore:boolean){
    const s=session(id)
    if(!s)return '会话不可用'
    if(state.pending.value.has(id))return '发送中'
    if(!s.SendID && !s.Messages?.length && !s.HistoryCount)return '草稿'
    if(s.Verification?.Status==='failed')return '测试失败'
    if(s.TreeIssue)return '需检查工作树'
    return s.Status==='已完成' ? (explore ? '方案待确认':'待验收') : s.Status
  }
  // 映射需求状态语义色，区分失败阻断、待关注、进行中、待验收、已完成与中性态。
  function tone(i:Item) {
    const value=status(i)
    if(['测试失败','失败','超时','会话不可用'].includes(value))return 'danger'
    if(['需检查工作树','待确认','等待中','草稿'].includes(value))return 'warn'
    if(['进行中','发送中'].includes(value))return 'live'
    if(['待验收','方案待确认'].includes(value))return 'brand'
    if(['已合并','已完成'].includes(value))return 'done'
    return 'muted'
  }
  // API 使用项目编号和版本号隔离并发写入。
  function path(id=project.value){return '/api/plan?project='+encodeURIComponent(id)}
  // 切换项目时清理旧列表，失败时不允许用空数据覆盖已有记录。
  async function load(id:string){
    if(busy.value)return
    if(project.value!==id){
      expanded.value='';tab.value='需求';stage.value='全部';search.value=priorityFilter.value=''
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
    if(prefs.value===plan.value.Preferences.join('\n'))prefs.value=(next.Preferences||[]).join('\n')
    plan.value={...next,Preferences:next.Preferences||[],Items:next.Items||[]}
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
  function discardPreferences(){prefs.value=plan.value.Preferences.join('\n');error.value=''}
  // 原地修改单条需求，保留关联对话和其余需求顺序。
  function update(i:Item,patch:Partial<Item>){return save(plan.value.Items.map(v=>v.ID===i.ID?{...v,...patch}:v))}
  function title(i:Item){
    return i.Text.split(/[。\n]/,1)[0].trim() || i.Text
  }
  function progressLabel(i:Item){
    const done=i.Checks?.filter(c=>c.Done).length
    return done ? done+'/'+i.Checks!.length : ''
  }
  function menu(e:MouseEvent,i:Item){
    if(busy.value || dirty.value || tab.value==='归档')return
    const items:ContextMenuItem[]=[]
    if(tab.value==='需求' && !started(i)){
      items.push({label:'补充描述',run:()=>edit(i)},{label:'移到稍后',run:()=>update(i,{State:'稍后'})})
    }
    for(const Priority of ['P0','P1','']){
      if(Priority!==(i.Priority||''))items.push({label:Priority?'设为 '+Priority:'清除优先级',run:()=>update(i,{Priority})})
    }
    if(!started(i))items.push({divider:true},{label:'放弃',danger:true,run:()=>update(i,{State:'已放弃'})})
    services.showContextMenu(e.clientX,e.clientY,items)
  }
  // 补充描述只修改需求原文，不向执行中的会话追加消息。
  function edit(i?:Item){
    editing.value=i?.ID||'';text.value=i?.Text||''
    if(i)nextTick(()=>document.querySelector<HTMLTextAreaElement>('.planEditor textarea')?.focus())
  }
  // 新记录初始待处理，记录本身不消耗额度。
  async function record(){
    const Text=text.value.trim()
    if(!Text)return
    const row=plan.value.Items.find(i=>i.ID===editing.value)
    if(row ? await update(row,{Text}) : await save([newItem(Text),...plan.value.Items])){
      edit();stage.value='全部';search.value=priorityFilter.value=''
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
  // 只读取本项目探索的最终回复。分页历史按快照校验，模型输出经用户确认才会发送。
  async function configure(i:Item,importAnswer=false){
    if(dirty.value || busy.value || started(i))return
    solution.value=i.Solution||''
    checks.value=(i.Checks||[]).map(c=>c.Text).join('\n')
    tasks.value=(i.Tasks||[]).map(t=>({...t}))
    priority.value=i.Priority||''
    error.value=''
    if(importAnswer){
      const s=session(i.Exploration)
      if(!s || !['已完成','已归档'].includes(s.Status))return
      busy.value=true
      try{
        let messages=s.Messages
        if(s.HistoryKey && s.HistoryCount){
          const page=await api.apiRequest<{Key:string;Messages:typeof messages}>('/api/chat/history?id='+s.ID+'&key='+encodeURIComponent(s.HistoryKey)+'&before='+s.HistoryCount)
          if(page.Key!==s.HistoryKey || session(s.ID)?.HistoryKey!==s.HistoryKey)throw new Error('探索已更新，请重新读取')
          messages=page.Messages
        }
        const lastTurn=[...(messages||[])].reverse()
        const prompt=lastTurn.findIndex(m=>m.User)
        const replies=lastTurn.slice(0,prompt<0?lastTurn.length:prompt).filter(m=>!m.Maintenance && !m.Role && m.Body?.trim())
        const answer=replies.find(m=>m.Context) || replies[0]
        if(!answer)throw new Error('未找到探索回复，请查看探索或手动填写方案')
        const lines=answer.Body.trim().split(/\r?\n/)
        const extract=(prefix:string)=>lines.filter(l=>l.startsWith(prefix)).map(l=>l.slice(prefix.length).trim()).filter(Boolean)
        solution.value=lines.filter(l=>!/^【(任务|验收)】/.test(l)).join('\n').trim()
        checks.value=[...new Set([...(i.Checks||[]).map(c=>c.Text),...extract('【验收】')])].join('\n')
        const parts=[...new Set(extract('【任务】'))]
        const additions=parts.filter(Text=>!tasks.value.some(t=>t.Text===Text))
        if(additions.length+tasks.value.length<=16)tasks.value.push(...additions.map(Text=>({Text,After:0,Session:0})))
        else solution.value=answer.Body
      }catch(e){error.value=String(e);return}
      finally{busy.value=false}
    }
    expanded.value=editor.value=i.ID
  }
  function removeTask(index:number){
    tasks.value.splice(index,1)
    for(const t of tasks.value)if(t.After>index)t.After=t.After===index+1?0:t.After-1
  }
  async function confirmPlan(i:Item){
    if(editor.value!==i.ID||started(i))return
    if(solution.value.length>4000){error.value='请将开发方案精简至 4000 字以内';return}
    const Checks=checks.value.split(/\r?\n/).map(s=>s.trim()).filter(Boolean).map(Text=>({Text,Done:!!i.Checks?.find(c=>c.Text===Text)?.Done}))
    const Tasks=tasks.value.map(t=>({...t,Text:t.Text.trim()}))
    if(Checks.length>40 || Checks.some(c=>c.Text.length>500)){error.value='最多 40 个验收项，每项不超过 500 字';return}
    if(Tasks.some(t=>t.Text.length>1000)){error.value='每个子任务不超过 1000 字';return}
    if(Tasks.some(t=>!t.Text)){error.value='请补全子任务或移除空白项';return}
    if(await update(i,{Solution:solution.value.trim(),Checks,Tasks,Priority:priority.value,State:'待处理'})){
      editor.value=priorityFilter.value=search.value='';stage.value='全部'
    }
  }
  function toggleCheck(i:Item,index:number){
    const Checks=i.Checks!.map((c,j)=>index===j?{...c,Done:!c.Done}:c)
    return update(i,{Checks,...(merged(i)&&Checks.every(c=>c.Done)?{State:'已合并'}:{})})
  }
  function unlinkTask(i:Item,index:number){
    return update(i,{Tasks:i.Tasks!.map((t,j)=>index===j?{...t,Session:0}:t)})
  }
  function canReturn(id:number){
    const s=session(id)
    return !!s && !s.TreeApplying && !s.TreeApplied && !s.Follows?.length && !s.Interaction && !state.pending.value.has(id) && ['已完成','失败','超时','已停止'].includes(s.Status)
  }
  // 保留原会话草稿和附件，避免顺带发出其他内容。
  function returning(i:Item){return !!feedback.value && (feedback.value===i.Session || !!i.Tasks?.some(t=>t.Session===feedback.value))}
  function sendBack(i:Item){
    const id=feedback.value,s=session(id)
    if(!visible.value || !s || !canReturn(id) || !reason.value.trim() || busy.value || !returning(i))return
    const d=chat.ensureDraft(s)
    if(chat.hasDraftContent(s)||d.pendingSwitch||d.plan){error.value='原会话已有草稿或待切换设置，请先处理';return}
    const feedbackText='验收未通过，请在原任务中修正并重新验证。\n'+reason.value.trim()
    feedback.value=0;reason.value='';error.value=''
    jump(id)
    d.text=feedbackText
    d.dismissedCollaborators=leads.filter(l=>l!==s.Lead)
    if(chat.selectedPermission.value.id==='read'){state.notice.value='已填入反馈，请选择编辑权限后发送。';return}
    chat.send(s)
  }
  function usage(i:Item){
    const related=[i.Exploration,i.Session,...(i.Tasks||[]).map(t=>t.Session)].filter(Boolean).map(session)
    const tokens=related.flatMap(s=>Object.values(s?.InstanceTokens||{})).reduce((a,b)=>a+b,0)
    const millis=related.reduce((n,s)=>n+(s?.CallMillis||0),0)
    const files=related.reduce((n,s)=>n+(s?.ReviewCount||0),0)
    return [tokens?tokens.toLocaleString()+' tokens':'',millis?'累计调用 '+Math.ceil(millis/1000)+' 秒':'',files?'各会话最近改动 '+files+' 个文件':''].filter(Boolean).join(' · ')
  }
  // 探索走只读计划；正式开发独立开树，保留模型权限和手动验收。
  async function launch(i:Item, explore=false, fresh=false,index=-1){
    const task=i.Tasks?.[index]
    if(index>=0 && !task)return
    if(task ? (explore || task.Session || blocked(i,task)) : !!i.Tasks?.length)return
    if(busy.value || !ready.value || !visible.value || tab.value!=='需求' || (!fresh && (dirty.value || !rows.value.includes(i))) || i.Session || (explore && session(i.Exploration)))return
    const id=chat.reserveSession(), agent=lead.value
    const patch=explore?{Exploration:id}:task?{Tasks:i.Tasks!.map((t,j)=>j===index?{...t,Session:id}:t),State:'待处理'}:{Session:id,State:'待处理'}
    if(!await (fresh?save([{...i,...patch},...plan.value.Items]):update(i,patch)))return
    if(fresh){edit();stage.value='全部';search.value=priorityFilter.value=''}
    if(!visible.value){
      await update(i,{Session:i.Session,Tasks:i.Tasks,Exploration:i.Exploration,State:i.State})
      return
    }
    chat.create(project.value,'','',true,agent,undefined,false,id)
    const s=state.active.value!, d=state.draft.value!
    s.DevelopmentMode=explore?'local':'parallel'
    d.plan=explore
    if(explore){
      d.text='探索方案 · '+i.Text+'\n\n结合现有实现，给出可比较的方案、简短交互示例和待确认的关键决策，先不要修改项目。最后逐行列出验收标准，每行以【验收】开头。如果有可独立交付的并行任务，逐行用【任务】开头列出，每项不超过 1000 字，最多 16 项。'
    }else{
      const scope=task?'仅实现子任务 '+(index+1)+'：'+task.Text+'\n不要修改其他子任务范围内的代码，验证相关行为。':'请实现需求，并验证相关行为。'
      const brief=['开发需求 · '+i.Text,i.Solution?'已确认方案\n'+i.Solution:'',i.Checks?.length?'验收标准\n'+i.Checks.map(c=>'- '+c.Text).join('\n'):''].filter(Boolean).join('\n\n')
      d.text=brief+'\n\n'+scope
      if(d.text.length>4000){
        d.files.push({Name:'需求与方案.txt',Text:brief})
        d.text='请按附件中的需求、已确认方案及验收标准开发。\n'+scope
      }
    }
    // 需求分配只启动指定助手，避免原文里的模型名称额外触发协作。
    d.dismissedCollaborators=leads.filter(l=>l!==agent)
    if(!explore && chat.selectedPermission.value.id==='read'){
      state.notice.value='当前助手只有只读权限。需求已填入草稿，请选择编辑权限后发送。'
      return
    }
    // 保留权限限制及账号异常时的原生提示和草稿。
    chat.send(s)
  }
  return reactive({discardPreferences,expanded,title,progressLabel,menu,editor,solution,checks,tasks,priority,priorityFilter,feedback,reason,configure,confirmPlan,removeTask,unlinkTask,started,merged,accepted,applied,taskStatus,blocked,toggleCheck,canReturn,returning,sendBack,usage,visible,busy,ready,error,project,tab,text,editing,prefs,lead,leads,dirty,rows,session,status,tone,load,open,search,stage,stages,start,undo,capture,revert,remember,update,edit,record,jump,launch})
}
