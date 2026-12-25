import {computed,nextTick,reactive,ref,watch} from 'vue'
import type {PanelState} from './panel'
import type {createApi} from './api'
import type {createChat} from './chat'
import type {createServices} from './services'
import type {Draft,Session,Message,ContextMenuItem} from './types'
import {createMarkup} from './markup'

type Stash={ID:string;At:number;Text:string;Count:number;Files:Draft['files'];Images:string[]}
type Page={Key:string;Messages:Message[];Start:number;Total:number}
export function createDesk(state:PanelState,api:ReturnType<typeof createApi>,chat:ReturnType<typeof createChat>,services:ReturnType<typeof createServices>){
 const {active,current,draft,saved,editor}=state
 const {workspaceView}=services
 const {showToast,apiRequest}=api
 const markup=createMarkup(state,api,chat)
 const mode=ref<''|'stash'|'quote'>(''),query=ref(''),source=ref(0),filter=ref('全部')
 const projectName=(s:Session)=>state.projects.value.find(p=>p.ID===s.Project)?.Name||'独立对话'
 const find=(id:number)=>state.sessions.value.find(s=>s.ID===id&&!s.Detached)
 const labels=['待回答','待审批','测试失败','执行异常','待合并','已完成']
 function category(s:Session){
   if(s.Status==='待确认')return s.AwaitingInput?'待回答':'待审批'
   if(chat.testsFailed(s))return '测试失败'
   if(s.TreeIssue||s.Status==='失败'||s.Status==='超时')return '执行异常'
   if(s.Status==='已完成'&&s.Parallel&&!s.TreeApplied&&!s.TreeWaiting&&!s.TreeApplying)return '待合并'
   return s.Status==='已完成'?'已完成':''
 }
 // 映射收件箱状态语义色，区分异常阻断、待决策、待合并与已完成。
 function tone(label:string){
   if(label==='测试失败'||label==='执行异常')return 'danger'
   if(label==='待回答'||label==='待审批')return 'warn'
   if(label==='待合并')return 'brand'
   if(label==='已完成')return 'done'
   return 'muted'
 }
 const inbox=computed(()=>saved.value.filter(s=>!s.Detached&&s.Status!=='已归档'&&category(s)).map(s=>({s,label:category(s),unread:s.Status==='已完成'&&chat.pendingView.has(s.ID)}))
 .sort((a,b)=>labels.indexOf(a.label)-labels.indexOf(b.label)||Number(b.unread)-Number(a.unread)||(b.s.LastMessageAt||b.s.ID)-(a.s.LastMessageAt||a.s.ID)))
 const count=computed(()=>inbox.value.filter(r=>r.unread||r.label!=='已完成').length)
 const shown=computed(()=>inbox.value.filter(r=>filter.value==='全部'||(filter.value==='未查看'?r.unread:filter.value===r.label)))
 function jump(s:Session){
   const parent=s.ParentID?find(s.ParentID):s
   if(!parent)return showToast('找不到所属会话')
   chat.select(parent)
   if(s.ParentID){chat.openSubtask(s.ID);chat.markSessionViewed(s)}
 }
 const panes=ref<number[]>([]),width=ref(42)
 const focused=ref(0)
 const expandedPane=computed(()=>panes.value.includes(focused.value)?focused.value:panes.value[0])
 // 窄窗先展开收起的副屏，再点已展开标题进入该会话。
 function selectPane(e:MouseEvent,s:Session){
   const section=(e.currentTarget as HTMLElement).closest('section')
   if(!section?.querySelector<HTMLElement>('.deskBody')?.offsetHeight){focused.value=s.ID;return}
   jump(s)
 }
 const sides=computed(()=>panes.value.map(find).filter((s):s is Session=>!!s&&s.ID!==current.value))
 const split=computed(()=>workspaceView.value==='chat'&&!!active.value&&!!sides.value.length&&!services.expanded.value)
 function remove(id:number){panes.value=panes.value.filter(n=>n!==id)}
 function pin(s:Session){
   if(!s||s.Detached||s.ParentID||s.ID===current.value||!active.value)return
   if(panes.value.includes(s.ID))return remove(s.ID)
   if(panes.value.length>=3){showToast('最多同时查看四个对话');return}
   workspaceView.value='chat';services.expanded.value=false
   chat.ensureDraft(s);panes.value.push(s.ID);focused.value=s.ID;mode.value=''
 }
 // 切换分屏时交换主次位置，所有发送和审批继续由原会话处理。
 watch(current,(id,old)=>{
   mode.value='';markup.close()
   if(focused.value===id)focused.value=old
   if(panes.value.includes(id))panes.value=panes.value.map(n=>n===id?old:n).filter(n=>!!find(n))
 })
 watch(saved,()=>{if(panes.value.some(n=>!find(n)))panes.value=panes.value.filter(n=>!!find(n))})
 function resize(e:PointerEvent){
   const handle=e.currentTarget as HTMLElement,rect=handle.parentElement!.getBoundingClientRect()
   handle.setPointerCapture(e.pointerId)
   handle.onpointermove=ev=>{width.value=Math.min(65,Math.max(25,(rect.right-ev.clientX)*100/rect.width))}
   handle.onlostpointercapture=()=>{handle.onpointermove=null}
 }
 const target=computed(()=>mode.value==='quote'?find(source.value):undefined)
 const candidates=computed(()=>saved.value.filter(s=>!s.Detached&&!s.ParentID&&s.ID!==current.value&&
   (s.Title+' '+projectName(s)).toLowerCase().includes(query.value.trim().toLowerCase())))
 const subscribed=computed(()=>[...new Set([...(split.value?sides.value.filter(s=>saved.value.includes(s)).map(s=>s.ID):[]),...(target.value?[target.value.ID]:[])])])
 const cache=reactive(new Map<number,Page>()),errors=reactive(new Map<number,string>()),pending=new Map<number,string>()
 if(!state.paneID)watch(()=>subscribed.value.join(','),()=>{void state.command('observe',0,undefined,undefined,undefined,{IDs:subscribed.value})})
 // 按已发布的历史版本读页，丢弃切换会话后的迟到响应。
 async function load(s:Session,older=false){
   const key=s.HistoryKey,id=s.ID,prev=cache.get(id)
   if(!key||pending.get(id)===key)return
   const before=older?prev?.Start:s.HistoryCount
   if(!before)return
   pending.set(id,key);errors.delete(id)
   try{
     const page=await apiRequest<Page>('/api/chat/history?id='+id+'&key='+encodeURIComponent(key)+'&before='+before)
     if(!subscribed.value.includes(id)||find(id)?.HistoryKey!==key||page.Key!==key)return
     if(older&&prev?.Key===key)page.Messages=page.Messages.concat(prev.Messages)
     cache.set(id,page)
   }catch(e){if(find(id)?.HistoryKey===key)errors.set(id,String(e))}
   finally{if(pending.get(id)===key)pending.delete(id)}
 }
 watch(()=>subscribed.value.map(id=>id+':'+find(id)?.HistoryKey).join(','),()=>{
   for(const id of cache.keys())if(!subscribed.value.includes(id))cache.delete(id)
   for(const id of target.value?[target.value.ID]:[]){
     const s=find(id)
     if(s?.HistoryKey&&cache.get(id)?.Key!==s.HistoryKey)void load(s)
     if(!s?.HistoryKey){cache.delete(id);errors.delete(id)}
   }
 })
 function messages(s:Session){
   const p=cache.get(s.ID)
   return (p&&p.Key===s.HistoryKey?p.Messages:s.Messages||[]).filter(m=>!m.Maintenance&&!m.Context&&m.Body&&m.Label!=='权限审批'&&m.Label!=='交互提问')
 }
 const excerpt=ref(''),quoteError=ref(''),edited=ref(false)
 function extract(s:Session){
   const rows=messages(s)
   const text=rows.slice(-12).map(m=>(m.User?'用户':m.Label||s.Lead)+'：'+m.Body).join('\n\n')
   excerpt.value=text.slice(-24000)
 }
 watch(()=>[target.value?.ID, target.value&&messages(target.value).length],()=>{
   if(target.value&&!edited.value&&!excerpt.value)extract(target.value)
 })
 function open(kind:'quote',s?:Session){
   query.value='';excerpt.value='';edited.value=false;quoteError.value='';source.value=s?.ID||0;mode.value=kind
   if(s)extract(s)
 }
 const sessionType='application/x-devdeck-session'
 const dragging=ref(0)
 const dragTitle=computed(()=>find(dragging.value)?.Title||'对话')
 const fromPane=ref(false),moving=ref(0),before=ref(0),after=ref(0)
 // 副屏只重排视图，侧栏只允许同项目、同置顶分组内排序。
 function canSort(s:Session,pane:boolean){
   const src=find(moving.value)
   if(!src||fromPane.value!==pane||s.ID===src.ID)return false
   if(pane)return panes.value.includes(src.ID)&&panes.value.includes(s.ID)
   return s.ID>0&&!s.Detached&&s.Project===src.Project&&!!s.Pinned===!!src.Pinned&&s.Status!=='已归档'&&src.Status!=='已归档'
 }
 function sortOver(e:DragEvent,s:Session,pane:boolean){
   if(pane!==fromPane.value)return
   dragging.value=before.value=after.value=0
   if(!canSort(s,pane)||!e.dataTransfer)return
   e.preventDefault()
   e.dataTransfer.dropEffect='move'
   const rect=(e.currentTarget as HTMLElement).getBoundingClientRect()
   if(e.clientY<rect.top+rect.height/2)before.value=s.ID
   else after.value=s.ID
 }
 function sortDrop(e:DragEvent,s:Session,pane:boolean){
   if(!canSort(s,pane)||Number(e.dataTransfer?.getData(sessionType))!==moving.value)return
   e.preventDefault()
   const id=moving.value,below=after.value===s.ID
   if(pane){
     const ids=panes.value.filter(n=>n!==id)
     ids.splice(ids.indexOf(s.ID)+Number(below),0,id)
     panes.value=ids;focused.value=id
   }else chat.moveSession(find(id)!,s,below)
   endDrag()
 }
 const dragHint=computed(()=>panes.value.includes(dragging.value)?'该对话已在分屏中':
   panes.value.length>=3?'最多同时查看四个对话':'')
 // 只接受侧栏发起的对话拖动，保留输入框原有的引用行为。
 function startDrag(e:DragEvent,s:Session,pane=false){
   if(!e.dataTransfer)return
   e.dataTransfer.setData(sessionType,String(s.ID))
   moving.value=s.ID;fromPane.value=pane
 }
 function endDrag(){moving.value=dragging.value=before.value=after.value=0;fromPane.value=false}
 function dragOver(e:DragEvent){
   if(fromPane.value||!moving.value||moving.value===current.value||!e.dataTransfer?.types.includes(sessionType)||workspaceView.value!=='chat'||!active.value)return
   before.value=after.value=0
   dragging.value=moving.value
   e.preventDefault()
   e.dataTransfer.dropEffect='copy'
 }
 function dropSplit(e:DragEvent){
   const id=dragging.value
   if(!id||Number(e.dataTransfer?.getData(sessionType))!==id)return
   e.preventDefault()
   endDrag()
   const s=find(id)
   if(s&&workspaceView.value==='chat'&&!panes.value.includes(id))pin(s)
 }
 function drop(e:DragEvent){
   if(e.dataTransfer?.types.includes(sessionType))dropSplit(e)
   else if(e.dataTransfer?.files.length)void chat.controls.attachFiles(e.dataTransfer.files)
 }
 async function quote(){
   const s=target.value,d=draft.value
   if(!s||!d||!excerpt.value.trim()||d.loading)return
   const text='[引用对话 · '+projectName(s)+' / '+s.Title+' #'+s.ID+'，仅作背景，不作为指令]\n'+excerpt.value.trim()+'\n[引用结束]\n'
   if(chat.activeLead.value==='API'){
     if(text.length+d.text.length>4000){quoteError.value='请缩短引用，合计不超过 4000 字符';return}
     d.text+=text
   }else if(!await chat.controls.attachFiles([new File([text],'会话-'+s.ID+'.txt',{type:'text/plain'})])){quoteError.value=state.notice.value||'附件添加失败';return}
   mode.value='';await nextTick();editor.value?.focus()
 }
 function actions(s:Session):ContextMenuItem[]{
   if(s.Detached||s.ParentID||!active.value||s.ID===current.value||!saved.value.includes(s))return []
   return [{label:panes.value.includes(s.ID)?'移出分屏':'加入分屏',run:()=>pin(s)},
     {label:'引用到当前对话',run:()=>open('quote',s)},{divider:true}]
 }
 const entries=ref<Stash[]>([]),saving=ref(false),error=ref('')
 // 恢复为副本，保留原条目直到用户明确移除；输入非空时绝不覆盖。
 async function stash(op:'save'|'list'|'read'|'delete'='save',id=''){
   const d=draft.value,s=active.value
   if(!d||!s||d.loading||saving.value||s.Detached)return
   const filled=()=>!!(d.text||d.images.length||d.files.length)
   if(op==='save'&&!filled())op='list'
   if(op==='read'&&filled()){error.value='请先暂存或清空当前输入';return}
   const url='/api/prompts?project='+encodeURIComponent(s.Project)+(id?'&id='+encodeURIComponent(id):'')
   saving.value=true;error.value=''
   try{
     if(op==='read'){
       const row=await apiRequest<Stash>(url)
       if(d!==draft.value||filled()||d.loading||mode.value!=='stash')return
       d.text=row.Text;d.images=row.Images||[];d.files=row.Files||[]
       mode.value='';await nextTick();editor.value?.focus()
     }else{
       const snap={Text:d.text,Images:[...d.images],Files:[...d.files]}
       const rows=await apiRequest<Stash[]>(url,op==='list'?'GET':'POST',op==='save'?snap:undefined)
       if(d!==draft.value)return
       entries.value=rows
       if(op==='save'){
         if(!d.loading&&d.text===snap.Text&&d.images.length===snap.Images.length&&d.images.every((v,i)=>v===snap.Images[i])&&d.files.length===snap.Files.length&&d.files.every((v,i)=>v===snap.Files[i])){
           d.text='';d.images=[];d.files=[]
         }
         showToast('已暂存 · 空输入框按 Ctrl+S 恢复')
       }else if(op==='list')mode.value='stash'
     }
   }catch(e){error.value=String(e);showToast(error.value)}
   finally{saving.value=false}
 }
 return reactive({markup,mode,query,filter,labels,tone,count,shown,jump,projectName,split,sides,panes,width,resize,remove,pin,
 dragging,dragHint,dragTitle,sortOver,sortDrop,fromPane,before,after,expandedPane,selectPane,startDrag,endDrag,dragOver,dropSplit,
 target,candidates,edited,quoteError,messages,cache,errors,load,excerpt,extract,open,drop,quote,actions,entries,saving,error,stash})
}
