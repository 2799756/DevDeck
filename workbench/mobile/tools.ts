import {computed,ref,watch,type Ref} from 'vue'

export type Message={role:'user'|'assistant',text:string,time:string}
export type Session={
  id:string,title:string,project:string,status:string,summary:string,time:string,messages:Message[],
  canControl?:boolean,writes?:boolean,version?:string,approvalId?:string,questions?:string[],hasChanges?:boolean,before?:number,historyKey?:string
}
type Service={id:string,name:string,running:boolean,status:string}
type Change={path:string,patch:string}
type Boot={canWrite?:boolean,allowWrite?:boolean,changes?:boolean,respond?:boolean,logs?:boolean,services?:boolean,pushKey?:string,subscribed?:boolean}
type Env={
  demo:boolean,active:Ref<Session|null>,page:Ref<string>,online:Ref<boolean>,notice:Ref<string>,
  post:(action:string,data:object)=>Promise<Response>
}

async function read<T>(path:string):Promise<T>{
  const res=await fetch('/remote/v1/'+path,{cache:'no-store',signal:AbortSignal.timeout(12000)})
  if(!res.ok)throw Error('读取失败，请刷新后重试')
  return res.json()
}
function savedHosts():string[]{
  try{
    const stored=JSON.parse(localStorage.getItem('orvixHosts')||'[]')
    return stored.filter((s:unknown)=>typeof s==='string'&&new URL(s).origin===s&&s.startsWith('https://')).slice(0,12)
  }catch{return []}
}

export function mobileTools({demo,active,page,online,notice,post}:Env){
  const caps=ref<Boot>(demo?{canWrite:true,changes:true,logs:true,services:true}:{})
  const busy=ref(false),loading=ref(false),answers=ref<string[]>([]),changes=ref<Change[]|null>(null)
  const older=ref<Message[]>([]),cursor=ref<number>(),services=ref<Service[]>([])
  const before=computed(()=>cursor.value??active.value?.before??0)
  const serviceLog=ref<{id:string,text:string}>()
  const hosts=ref(demo?[]:savedHosts()),address=ref('')
  const pushAvailable=computed(()=>!!caps.value.pushKey&&'serviceWorker' in navigator&&'PushManager' in window&&'Notification' in window)
  let generation=0,loadingID=0
  function clear(){
    generation++
    caps.value={}
    services.value=[]
    changes.value=null
    older.value=[]
    answers.value=[]
    cursor.value=undefined
    pending.value=''
    onResult=undefined
    serviceLog.value=undefined
    busy.value=false
  }
  watch(()=>active.value?.approvalId,()=>{answers.value=[]})
  watch(()=>[active.value?.id,active.value?.historyKey] as const,([id,key],[prev,prevKey])=>{
    if(id!==prev||key!==prevKey){older.value=[];cursor.value=undefined}
  })
  watch(()=>active.value?.version,()=>{changes.value=null})
  watch(page,()=>{serviceLog.value=undefined;changes.value=null;loadingID++;loading.value=false})
  const pending=ref('')
  let onResult:((id:string)=>void)|undefined
  async function command(action:string,data:object,done:(id:string)=>void){
    if(busy.value||pending.value||!online.value)return
    const requestId=crypto.randomUUID(),seq=generation
    busy.value=true
    notice.value=''
    try{
      let res:Response|undefined
      try{res=await post('commands',{...data,action,requestId})}catch{/* 断网后仅查询结果 */}
      if(seq!==generation)return
      if(!res||res.status===202||res.status>=500){
        pending.value=requestId
        onResult=done
        await checkResult()
        return
      }
      const out=await res.json().catch(()=>({}))
      if(seq!==generation)return
      if(!res.ok){notice.value=out.error||'主机拒绝了操作，请刷新';return}
      done(out.id)
    }finally{if(seq===generation)busy.value=false}
  }
  async function checkResult(){
    const key=pending.value
    if(!key)return
    try{
      const res=await fetch('/remote/v1/operations/'+encodeURIComponent(key),{cache:'no-store',signal:AbortSignal.timeout(8000)})
      const out=await res.json()
      if(pending.value!==key)return
      if(res.status===200&&!out.pending&&out.status!=='unknown'&&out.id){
        pending.value=''
        onResult?.(out.id)
        onResult=undefined
      }else if(res.status===409){pending.value='';notice.value=out.error||'操作未执行'}
    }catch{/* 保留请求编号，绝不自动重发 */}
  }
  function dismissPending(){
    if(confirm('请先在主机上核对执行记录。清除后重新提交可能产生重复任务。')){
      pending.value=''
      onResult=undefined
    }
  }
  async function load<T>(path:string,apply:(data:T)=>void){
    if(loading.value)return
    const seq=generation,token=++loadingID
    loading.value=true
    try{
      const out=await read<T>(path)
      if(seq===generation&&token===loadingID)apply(out)
    }catch{if(seq===generation&&token===loadingID)notice.value='加载失败，请刷新后重试'}
    finally{if(token===loadingID)loading.value=false}
  }
  async function historyPage(){
    const s=active.value
    if(!s?.historyKey||!before.value)return
    const q=new URLSearchParams({id:s.id,key:s.historyKey,before:String(before.value)})
    await load<{messages:Message[],before:number}>('history?'+q,out=>{
      if(active.value?.id!==s.id||active.value.historyKey!==s.historyKey)return
      const box=document.getElementById('messages')
      const height=box?.scrollHeight||0
      older.value=[...out.messages,...older.value]
      cursor.value=out.before
      requestAnimationFrame(()=>{if(box)box.scrollTop+=box.scrollHeight-height})
    })
  }
  function showChanges(){
    const s=active.value
    if(!s)return
    if(changes.value){changes.value=null;return}
    if(demo){changes.value=[{path:'src/reconnect.ts',patch:'- append(message)\n+ if (!seen.has(message.id)) append(message)'}];return}
    const q=new URLSearchParams({id:s.id,version:s.version||''})
    void load<Change[]>('changes?'+q,items=>{
      if(active.value?.version===s.version&&active.value?.id===s.id)changes.value=items||[]
    })
  }
  function respond(action:'answer'|'deny'){
    const s=active.value
    if(!s?.approvalId||!caps.value.respond||action==='deny'&&!confirm('拒绝这次请求？'))return
    void command(action,{id:s.id,version:s.version,approvalId:s.approvalId,answers:action==='answer'?answers.value:[]},()=>{
      answers.value=[]
      notice.value='已提交答复'
    })
  }
  function listServices(){
    if(demo){
      if(!services.value.length)services.value=[{id:'app',name:'工作台预览',running:true,status:'运行中'}]
      return
    }
    void load<Service[]>('services',items=>{services.value=items||[]})
  }
  function showLog(id:string){
    if(serviceLog.value?.id===id){serviceLog.value=undefined;return}
    if(demo){serviceLog.value={id,text:'工作台预览已启动'};return}
    void load<string>('service-log?id='+encodeURIComponent(id),text=>{serviceLog.value={id,text:text||'暂无日志'}})
  }
  function control(item:Service,action:string){
    const label=action==='stopService'?'停止':action==='restart'?'重启':'启动'
    if(!confirm(label+'「'+item.name+'」？'))return
    if(demo){item.running=action!=='stopService';item.status=item.running?'运行中':'已停止';return}
    void command(action,{id:item.id},()=>{if(page.value==='host')listServices()})
  }
  function saveHost(value:string,remove=false){
    if(demo)return
    try{
      const url=new URL(value.trim())
      if(url.protocol!=='https:'||url.username||url.password||url.pathname!=='/'||url.hash||url.search)throw Error()
      const next=hosts.value.filter(s=>s!==url.origin)
      if(!remove)next.unshift(url.origin)
      localStorage.setItem('orvixHosts',JSON.stringify(next.slice(0,12)))
      hosts.value=next.slice(0,12)
      address.value=''
    }catch{notice.value='请填写有效的 HTTPS 主机地址，并允许本地存储'}
  }
  async function togglePush(){
    if(busy.value||!pushAvailable.value)return
    const seq=generation
    busy.value=true
    try{
      const enable=!caps.value.subscribed
      if(enable&&await Notification.requestPermission()!=='granted')throw Error()
      const reg=await Promise.race([navigator.serviceWorker.ready,new Promise<never>((_,reject)=>setTimeout(reject,8000))])
      let sub=await reg.pushManager.getSubscription()
      if(enable){
        if(sub)await sub.unsubscribe()
        const key=caps.value.pushKey!.replace(/-/g,'+').replace(/_/g,'/')
        sub=await reg.pushManager.subscribe({userVisibleOnly:true,applicationServerKey:Uint8Array.from(atob(key),c=>c.charCodeAt(0))})
      }
      if(seq!==generation)return
      const res=await post(enable?'push':'unsubscribe',enable?sub!.toJSON():{})
      if(!res.ok)throw Error()
      if(seq===generation)caps.value.subscribed=enable
      if(!enable&&sub)await sub.unsubscribe()
    }catch{notice.value='通知设置失败，请检查浏览器权限及主屏幕安装状态'}
    finally{if(seq===generation)busy.value=false}
  }
  return {serviceLog,showLog,caps,busy,pending,checkResult,dismissPending,loading,changes,answers,older,before,services,hosts,address,
    clear,command,historyPage,showChanges,respond,listServices,control,saveHost,pushAvailable,togglePush}
}
