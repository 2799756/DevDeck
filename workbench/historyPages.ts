import { computed, ref, watch, type Ref } from 'vue'
import type { Session, Message } from './types'
import type { createApi } from './api'

type Page = {Key:string; Start:number; Total:number; Messages:Message[]}

// 最近十个会话仅在本窗口内缓存，按落盘版本隔离预读和翻页请求。
export function useHistoryPages(active:Ref<Session|undefined>, api:ReturnType<typeof createApi>, scroll:()=>void, hidden:Ref<boolean>, query:Ref<string>){
  const recent=new Map<string,Message[]>()
  const requests=new Map<string,Promise<Page>>()
  const error=ref(''), fetching=ref(false)
  const offset=computed(()=>Math.max(0,(active.value?.HistoryCount||0)-(active.value?.Messages?.length||0)))
  let hover:number|undefined
  let generation=0
  let available=new Set<string>()

  // 去重同一页的悬停和打开请求，拒绝与当前会话版本不符的响应。
  function read(s:Session,before:number){
    const key=s.HistoryKey!
    const token=key+':'+before
    let pending=requests.get(token)
    if(!pending){
      pending=api.apiRequest<Page>('/api/chat/history?id='+s.ID+'&key='+encodeURIComponent(key)+'&before='+before).then(p=>{
        if(p.Key!==key||p.Total!==s.HistoryCount||p.Start!==Math.max(0,before-60)||p.Messages.length!==before-p.Start)
          throw Error('历史消息已变化，请重新加载')
        return p
      }).finally(()=>requests.delete(token))
      requests.set(token,pending)
    }
    return pending
  }

  // 只保留最近一页，翻阅过的旧页随离开对话释放。
  function remember(key:string,messages:Message[]){
    recent.delete(key)
    recent.set(key,messages.slice(-60))
    if(recent.size>10)recent.delete(recent.keys().next().value!)
  }

  // 工作台推送新摘要时保留已展开的历史，删除或换版立即淘汰。
  function reconcile(chats:Session[]){
    available=new Set(chats.flatMap(s=>s.HistoryKey?[s.HistoryKey]:[]))
    for(const k of recent.keys())if(!available.has(k))recent.delete(k)
    const s=active.value
    if(!s?.HistoryKey || !s.Messages?.length)return
    const incoming=chats.find(t=>t.ID===s.ID && t.HistoryKey===s.HistoryKey)
    if(incoming && (incoming.Messages?.length||0)<=s.Messages.length)incoming.Messages=s.Messages
  }

  // 同步展示缓存，未命中时独立读取，忽略切换前的旧响应。
  async function open(){
    const s=active.value,key=s?.HistoryKey
    const ticket=++generation
    error.value=''
    fetching.value=false
    if(!s || !key || !s.HistoryCount)return
    const cached=s.Messages?.length?s.Messages:recent.get(key)
    if(cached){
      remember(key,cached)
      if(!s.Messages?.length)s.Messages=cached
      return
    }
    try{
      const page=await read(s,s.HistoryCount)
      const current=active.value
      if(ticket!==generation||current?.HistoryKey!==key||current.ID!==s.ID||current.Messages?.length)return
      current.Messages=page.Messages
      remember(key,page.Messages)
      scroll()
    }catch(e){if(ticket===generation)error.value=String(e)}
  }
  watch(()=>active.value?.HistoryKey,()=>void open(),{flush:'sync'})

  // 短暂掠过不发请求，停留后预读首屏，不改变会话选择。
  function cancelHover(){
    if(hover!==undefined)window.clearTimeout(hover)
    hover=undefined
  }
  // 预读失败不打断当前对话，点击时重新请求。
  function prefetch(s:Session){
    cancelHover()
    const key=s.HistoryKey,total=s.HistoryCount
    if(!key||!total||hidden.value||s.ID===active.value?.ID||recent.has(key)||!window.setTimeout)return
    hover=window.setTimeout(()=>{
      hover=undefined
      if(!hidden.value && active.value?.ID!==s.ID && available.has(key))
        void read(s,total).then(p=>{if(available.has(key))remember(key,p.Messages)}).catch(()=>{})
    },120)
  }

  // 搜索中切换到新版本时，等首屏就绪再补页。失败后由用户手动重试。
  watch([query,()=>active.value?.HistoryKey,()=>!!active.value?.Messages?.length],()=>{
    if(query.value.trim() && active.value?.Messages?.length && offset.value && !fetching.value && !error.value)void earlier()
  })

  // 翻页过程中也可开始或结束查找，每页完成时按最新查询状态决定是否继续。
  async function earlier(){
    const s=active.value,key=s?.HistoryKey,ticket=generation
    if(!s||!key||!offset.value)return true
    error.value=''
    fetching.value=true
    try{
      do {
        const before=offset.value
        const page=await read(s,before)
        const current=active.value
        if(ticket!==generation||current?.ID!==s.ID||current.HistoryKey!==key)return false
        if(offset.value===before)current.Messages=page.Messages.concat(current.Messages||[])
      }while(query.value.trim() && offset.value)
      return true
    }catch(e){
      if(ticket===generation)error.value=String(e)
      return false
    }finally{if(ticket===generation)fetching.value=false}
  }
  return {offset,fetching,error,open,earlier,reconcile,prefetch,cancelHover}
}
