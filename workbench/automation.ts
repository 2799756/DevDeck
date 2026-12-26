import { computed, nextTick, reactive, ref, watch } from 'vue'
import { confirmAction } from './confirm'
import type { PanelState } from './panel'
import type { createApi } from './api'
import type { createChat } from './chat'
import type { createServices } from './services'
import type { createSettings } from './settings'

type Task = {
  ID:number; Project:string; Name:string; Prompt:string; Lead:string; Write:boolean
  Frequency:string; Clock:string; Weekday:number; Paused:boolean
  Next:number; Last:number; Session:number; Error:string
}

export function createAutomation(state:PanelState, api:ReturnType<typeof createApi>, chat:ReturnType<typeof createChat>, settings:ReturnType<typeof createSettings>, services:ReturnType<typeof createServices>){
  const visible=computed(()=>services.workspaceView.value==='automation')
  const tasks=ref<Task[]>([]), draft=ref<Task>(), busy=ref(false), ready=ref(false), error=ref('')
  const readError=ref(''), search=ref(''), stage=ref('全部')
  const projects=computed(()=>new Map(state.projects.value.map(p=>[p.ID,p.Name])))
  const promptBytes=computed(()=>new TextEncoder().encode(draft.value?.Prompt.trim()||'').length)
  const matching=computed(()=>{
    const terms=search.value.toLowerCase().trim().split(/\s+/).filter(Boolean)
    if(!terms.length)return tasks.value
    return tasks.value.filter(t=>{
      const text=[t.Name,projects.value.get(t.Project),t.Lead,t.Prompt,schedule(t)].join(' ').toLowerCase()
      return terms.every(term=>text.includes(term))
    })
  })
  const stages=computed(()=>['全部','已启用','已暂停'].map(name=>({
    name,count:matching.value.filter(t=>name==='全部'||t.Paused===(name==='已暂停')).length
  })))
  const rows=computed(()=>matching.value.filter(t=>stage.value==='全部'||t.Paused===(stage.value==='已暂停')))
  const leads=['Codex','Claude Code','Antigravity']
  const days=['周日','周一','周二','周三','周四','周五','周六']
  const periods:Record<string,string>={daily:'每天',weekdays:'周一至周五',weekly:'每周',hourly:'每小时'}
  function open(){
    services.expanded.value=false
    services.workspaceView.value='automation'
  }
  function edit(t?:Task){
    const lead=settings.globalSettings.value.agent.defaultLead
    draft.value=t?{...t}:{ID:0,Name:'',Project:state.project.value?.ID||state.projects.value[0]?.ID||'',Prompt:'',Lead:leads.includes(lead)?lead:leads[0],Write:false,Frequency:'daily',Clock:'09:00',Weekday:1,Paused:false,Next:0,Last:0,Session:0,Error:''}
    error.value=''
    nextTick(()=>document.querySelector<HTMLInputElement>('.automationBoard input[type=text]')?.focus())
    document.querySelector('.automationBoard .planBody')?.scrollTo(0,0)
  }
  // 写操作互斥，后台读取不锁定编辑器，过期的响应不能覆盖刚保存的任务。
  let generation=0
  async function request(Op='',Task?:Task){
    if(busy.value)return
    const ticket=++generation
    if(Op){busy.value=true;error.value=''}
    try {
      const result=await api.apiRequest<Task[]>('/api/automations',Op?'POST':'GET',Op?{Op,Task}:undefined)
      if(ticket!==generation)return
      tasks.value=result||[]
      ready.value=true
      readError.value=''
      if(Op==='save'){
        draft.value=undefined
        search.value=''
        stage.value='全部'
      }
    }catch(e){
      if(ticket!==generation)return
      if(Op)error.value=(e as Error).message
      else readError.value=(e as Error).message
    }finally{if(Op)busy.value=false}
  }
  // 仅在页面可见且临近下次执行时刷新，运行结果随已有会话流更新。
  watch(visible,(show,_,cleanup)=>{
    if(!show)return
    let timer=0
    function scheduleRefresh(){
      window.clearTimeout(timer)
      if(document.hidden)return
      const next=Math.min(...tasks.value.map(t=>t.Next||Infinity))
      if(Number.isFinite(next))timer=window.setTimeout(refresh,Math.max(3000,next-Date.now()+1200))
    }
    function refresh(){
      window.clearTimeout(timer)
      if(!document.hidden)void request()
    }
    const stop=watch([tasks,busy,readError],()=>{
      if(!busy.value && !readError.value)scheduleRefresh()
    })
    document.addEventListener('visibilitychange',refresh)
    cleanup(()=>{stop();window.clearTimeout(timer);document.removeEventListener('visibilitychange',refresh)})
    refresh()
  })
  function session(t:Task){return state.sessions.value.find(s=>s.ID===t.Session && s.Project===t.Project && !s.Detached)}
  function jump(t:Task){
    const s=session(t)
    if(!s)return
    state.filter.value=s.Status==='已归档'?'已归档':'全部'
    state.query.value=''
    chat.select(s)
  }
  function menu(e:MouseEvent,t:Task){
    if(busy.value||draft.value)return
    services.showContextMenu(e.clientX,e.clientY,[{label:'删除任务',danger:true,run:async()=>{
      if(await confirmAction('删除自动化任务','删除「'+t.Name+'」？已创建的对话会保留。',true))await request('delete',t)
    }}])
  }
  function schedule(t:Task){
    if(t.Frequency==='hourly')return '每小时第 '+t.Clock.slice(3)+' 分钟'
    return (t.Frequency==='weekly'?days[t.Weekday]:periods[t.Frequency])+' '+t.Clock
  }
  function time(ms:number){return new Date(ms).toLocaleString('zh-CN',{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false})}
  return reactive({visible,tasks,rows,search,stage,stages,projects,promptBytes,draft,busy,ready,error,readError,days,leads,periods,open,edit,request,session,jump,menu,schedule,time})
}
