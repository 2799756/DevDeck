import {createApp,computed,ref,nextTick,onUnmounted,type RenderFunction} from 'vue'
declare const __DEMO__:boolean
declare const render:RenderFunction
import {mobileTools,type Session} from './tools'

function examples():Session[]{
  return [
    ['给结算页增加优惠券入口','Storefront','待回复','有多张可用券时，默认选优惠金额最大的一张吗？','14:32','把优惠券放在订单金额下面，用户可以手动换券。'],
    ['修复断线重连后消息重复','Orvix','运行中','已复现重复消息，正在验证重连后的去重逻辑。','14:28','切换网络后偶尔会看到两条相同的回复，帮我排查。'],
    ['优化首页图片加载','Storefront','运行中','已生成响应式图片，正在检查移动端首屏。','14:12','提升移动端首屏加载速度，保留图片清晰度。'],
    ['整理本周迭代记录','Orvix','已完成','已按功能、修复和已知问题整理了 12 条记录。','13:40','整理本周发布说明。'],
    ['检查订单接口回归','Storefront','失败','测试数据库连接超时，未写入订单数据。','11:06','跑一次订单接口回归。'],
    ['调整侧栏快捷键','Orvix','已完成','已验证深浅主题和键盘导航。','昨天','完善侧栏的键盘操作。']
  ].map(([title,project,status,summary,time,prompt],i)=>({id:String(i+1),title,project,status,summary,time,hasChanges:i===1,
    messages:[{role:'user',text:prompt,time},{role:'assistant',text:summary,time}]}))
}
function setup(){
  const demo=__DEMO__, paired=ref(demo), online=ref(demo), canWrite=ref(demo)
  const host=ref(demo?'Studio PC':location.hostname),page=ref(demo?'list':'host')
  const rows=ref<Session[]>(demo?examples():[]),id=ref(''),notice=ref(''),query=ref(''),filter=ref('全部')
  const projects=ref(demo?['Orvix','Storefront']:[]),project=ref(projects.value[0]||''),invite=ref('')
  const drafts=ref<Record<string,string>>({})
  const active=computed(()=>rows.value.find(s=>s.id===id.value)??null)
  const tools=mobileTools({demo,active,page,online,notice,post})
  const controllable=computed(()=>active.value?.canControl!==false && (!active.value?.writes||tools.caps.value.allowWrite))
  const maySend=computed(()=>canWrite.value && controllable.value && (demo||active.value?.status!=='待回复'))
  const mayAnswer=computed(()=>tools.caps.value.respond && controllable.value && active.value?.approvalId && active.value.questions?.length)
  const draftKey=()=>page.value==='new'?'new:'+project.value:id.value
  const draft=computed({get:()=>drafts.value[draftKey()]||'',set:v=>{drafts.value[draftKey()]=v}})
  const sessions=computed(()=>rows.value.filter(s=>(filter.value==='全部'||s.status===filter.value)&&
    [s.title,s.project,s.summary].join(' ').toLowerCase().includes(query.value.trim().toLowerCase()))
    .sort((a,b)=>Number(b.status==='待回复')-Number(a.status==='待回复')))
  const tabs=['全部','运行中','待回复','已完成','失败','已停止']
  function displayTime(value:string){
    if(!/^\d{2}-\d{2} \d{2}:\d{2}$/.test(value))return value
    const now=new Date(),today=[now.getMonth()+1,now.getDate()].map(n=>String(n).padStart(2,'0')).join('-')
    return value.startsWith(today)?value.slice(-5):value.slice(0,5)
  }
  const tones:Record<string,string>={'运行中':'running','已完成':'done','待回复':'waiting','失败':'failed'}
  const tone=(status:string)=>tones[status]||'stopped'
  const searching=ref(false),searchInput=ref<HTMLInputElement>(),feed=ref<HTMLElement>()
  let scrollTop=0
  function toggleSearch(){
    searching.value=!searching.value
    if(searching.value)void nextTick(()=>searchInput.value?.focus())
    else query.value=''
  }
  function setFilter(tab:string){
    filter.value=tab
    if(feed.value)feed.value.scrollTop=0
  }
  let resumePage='',revealID=''
  let source:EventSource|undefined, timer=0, epoch=0, csrf='', waiting='', expires=0
  function close(){
    epoch++
    clearTimeout(timer)
    source?.close()
    source=undefined
  }
  function reset(){
    close()
    paired.value=online.value=false
    if(!demo){canWrite.value=false;tools.clear()}
    rows.value=[]
    drafts.value={}
    id.value=query.value=csrf=waiting=invite.value=resumePage=''
    projects.value=[]
    searching.value=false
    filter.value='全部'
    scrollTop=0
    revealID=''
    page.value='host'
  }
  function bottom(){
    void nextTick(()=>{const el=document.getElementById('messages');if(el)el.scrollTop=el.scrollHeight})
  }
  function stream(){
    close()
    const conn=source=new EventSource('/remote/v1/events?session='+encodeURIComponent(id.value))
    conn.addEventListener('snapshot',event=>{
      if(source!==conn)return
      const el=document.getElementById('messages')
      const follow=!el||el.scrollHeight-el.clientHeight-el.scrollTop<64
      const updates:Session[]=JSON.parse(event.data)
      const previous=rows.value
      if(!tools.caps.value.subscribed && previous.some(s=>updates.some(u=>u.id===s.id&&u.status!==s.status&&['待回复','已完成','失败'].includes(u.status))))notice.value='任务状态已更新'
      if(notice.value==='连接中断，正在重新连接'||notice.value==='主机暂时离线，正在重试')notice.value=''
      rows.value=updates
      if(resumePage){page.value=resumePage;resumePage=''}
      online.value=true
      if(revealID&&page.value==='list'&&updates.some(row=>row.id===revealID)){openSession(revealID);return}
      if(page.value==='detail'&&!active.value){go('list');notice.value='会话已不可用'}
      if(follow)bottom()
    })
    conn.onerror=()=>{
      if(source!==conn)return
      close()
      online.value=false
      rows.value=[]
      if(!resumePage)resumePage=page.value
      page.value='host'
      notice.value='连接中断，正在重新连接'
      timer=window.setTimeout(refresh,2000)
    }
  }
  function go(to:string){
    if(!paired.value&&to!=='host'||to==='new'&&!canWrite.value)return
    resumePage=revealID=''
    if(page.value==='list')scrollTop=feed.value?.scrollTop||0
    page.value=to
    if(to==='list')void nextTick(()=>{if(feed.value)feed.value.scrollTop=scrollTop})
    if(to==='new')void nextTick(()=>document.querySelector<HTMLTextAreaElement>('.prompt textarea')?.focus())
    notice.value=''
    if(to!=='detail')id.value=''
    if(!demo&&paired.value)stream()
  }
  function openSession(key:string){id.value=key;go('detail');bottom()}
  function send(){
    const text=draft.value.trim()
    if(!paired.value||!online.value||!text||!canWrite.value)return
    if(!demo){
      const item=active.value,isNew=page.value==='new',key=draftKey()
      if(!isNew&&(!maySend.value||!item||item.status==='运行中'))return
      void tools.command(isNew?'new':'send',{text,id:item?.id||'',version:item?.version||''},result=>{
        if(drafts.value[key]?.trim()===text)drafts.value[key]=''
        if(isNew&&page.value==='new'){
          query.value=''
          filter.value='全部'
          searching.value=false
          scrollTop=0
          go('list')
          if(rows.value.some(row=>row.id===result))openSession(result)
          else revealID=result
        }else if(active.value?.id===item?.id)bottom()
      })
      return
    }
    const time=new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})
    let item=active.value
    if(page.value==='new'){
      item={id:String(Date.now()),title:text.slice(0,32),project:project.value,status:'运行中',summary:'',time,messages:[]}
      rows.value.unshift(item)
    }
    if(!item||item.status==='运行中'&&item.messages.length)return
    draft.value=''
    item.messages.push({role:'user',text,time})
    item.status='运行中'
    item.time=time
    item.summary='演示任务已接收，未调用模型'
    item.messages.push({role:'assistant',text:item.summary,time})
    query.value=''
    filter.value='全部'
    searching.value=false
    scrollTop=0
    openSession(item.id)
  }
  function stop(){
    if(!online.value||!canWrite.value||!controllable.value||active.value?.status!=='运行中'||!confirm('停止当前任务？'))return
    if(!demo){
      void tools.command('stop',{id:active.value.id,version:active.value.version},()=>{notice.value='已提交停止请求'})
      return
    }
    active.value.status='已停止'
    active.value.summary='已手动停止'
  }
  async function post(action:string,data:object){
    return fetch('/remote/v1/'+action,{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},
      body:JSON.stringify(data),signal:AbortSignal.timeout(10000)})
  }
  async function refresh(){
    if(demo){notice.value='演示数据已刷新';return}
    close()
    const seq=epoch
    try{
      const res=await fetch('/remote/v1/bootstrap',{cache:'no-store',signal:AbortSignal.timeout(10000)})
      if(seq!==epoch)return
      if(res.status===401||res.status===403){
        if(waiting&&Date.now()<expires){
          notice.value='请在电脑上核对并确认校验码 '+waiting
          timer=window.setTimeout(refresh,2000)
        }else{
          const expired=!!waiting||paired.value
          if(expired)reset()
          notice.value=expired?'授权已失效，请重新配对':''
        }
        return
      }
      if(!res.ok)throw Error()
      const data=await res.json()
      if(seq!==epoch)return
      host.value=data.host
      projects.value=[data.project]
      csrf=data.csrf
      project.value=data.project
      canWrite.value=!!data.canWrite
      tools.caps.value={canWrite:data.canWrite,allowWrite:data.allowWrite,changes:data.changes,respond:data.respond,services:data.services,logs:data.logs,pushKey:data.pushKey,subscribed:data.subscribed}
      if(waiting)notice.value=''
      if(tools.pending.value)void tools.checkResult()
      waiting=''
      if(!paired.value)page.value='list'
      paired.value=true
      stream()
    }catch{
      if(seq!==epoch)return
      online.value=false
      notice.value='主机暂时离线，正在重试'
      timer=window.setTimeout(refresh,5000)
    }
  }
  async function pair(){
    if(demo){paired.value=online.value=true;rows.value=examples();projects.value=['Orvix','Storefront'];go('list');return}
    if(!invite.value.trim()||waiting)return
    close()
    const seq=epoch
    waiting='…'
    try{
      let token=invite.value.trim()
      if(token.startsWith('https://')){
        const link=new URL(token)
        if(link.origin!==location.origin)throw Error()
        token=new URLSearchParams(link.hash.slice(1)).get('invite')||''
      }
      const res=await post('pair',{invite:token})
      if(!res.ok)throw Error()
      const data=await res.json()
      if(seq!==epoch)return
      invite.value=''
      waiting=data.code
      expires=Date.now()+120000
      await refresh()
    }catch{if(seq===epoch){waiting='';notice.value='配对失败，请检查网络并获取新邀请'}}
  }
  async function logout(){
    if(!demo){
      try{const res=await post('logout',{});if(!res.ok&&res.status!==401)throw Error()}
      catch{notice.value='注销失败，请重试或在电脑上撤销授权';return}
    }
    reset()
  }
  if(!demo){
    if('serviceWorker' in navigator)void navigator.serviceWorker.register('/mobile-sw.js').catch(()=>{tools.caps.value.pushKey=''})
    invite.value=new URLSearchParams(location.hash.slice(1)).get('invite')||''
    if(location.hash)history.replaceState(null,'',location.pathname)
    const hide=()=>{
      close()
      online.value=false
      if(paired.value){
        if(!resumePage)resumePage=page.value
        rows.value=[]
        page.value='host'
      }
    }
    const show=()=>{if(!document.hidden)void refresh();else hide()}
    document.addEventListener('visibilitychange',show)
    window.addEventListener('pagehide',hide)
    window.addEventListener('pageshow',show)
    onUnmounted(()=>{close();document.removeEventListener('visibilitychange',show);window.removeEventListener('pagehide',hide);window.removeEventListener('pageshow',show)})
    if(document.readyState==='complete')show()
  }
  return {...tools,controllable,maySend,mayAnswer,page,host,online,demo,canWrite,paired,notice,query,filter,draft,project,invite,projects,sessions,active,
    go,openSession,send,stop,pair,logout,refresh,displayTime,tone,tabs,searching,searchInput,feed,toggleSearch,setFilter}
}
createApp({setup,render}).mount('#app')
