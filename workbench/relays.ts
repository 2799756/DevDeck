import {computed,reactive,ref,watch,type Ref} from 'vue'
import {confirmAction} from './confirm'
import type {Packet,Relay} from './types'
import type {PanelState} from './panel'

// 账号目录只保存公开字段，密钥在提交、取消或关闭时清空。
export function createRelays(state:PanelState,hub:Ref<boolean>,create:(project:string)=>void){
 const models=ref<string[]>([])
 const preset=ref('')
 const protocols:Record<string,string>={chat:'Chat Completions',responses:'Responses',messages:'Anthropic Messages'}
 const accounts=ref<Relay[]>([]),form=ref<Relay>(),key=ref(''),notice=ref(''),error=ref('')
 const open=ref(false),pending=ref(0),checking=ref(false)
 const selected=computed(()=>accounts.value.find(a=>a.ID===state.active.value?.RelayID))
 let original=''
 const formDirty=computed(()=>!!form.value && (!!key.value || JSON.stringify(form.value)!==original))
 let seq=Date.now()

 // 离开当前行时清除尚未提交的密钥和模型列表。
 function cancel(){
   original=preset.value=key.value=''
   models.value=[]
   form.value=undefined
 }
 // 取消变更需确认，空列表保留可以直接填写的新账号。
 async function closeEditor(){
   const draft=form.value
   if(!draft||pending.value||checking.value)return
   if(formDirty.value){
     if(!await confirmAction('放弃修改','放弃本次修改并清空刚输入的密钥？',true))return
     if(draft!==form.value || pending.value || checking.value)return
   }
   notice.value=''
   cancel()
   if(open.value && !accounts.value.length && !error.value)edit()
 }
 watch(hub,v=>{if(!v)open.value=false},{flush:'sync'})
 watch(open,v=>{if(!v)cancel()},{flush:'sync'})
 watch(()=>open.value && !accounts.value.length && !error.value, empty=>{
   if(empty && !form.value)edit()
 })
 const presets=[
  {name:'OpenAI',base:'https://api.openai.com/v1'},
  {name:'Anthropic',base:'https://api.anthropic.com/v1'},
  {name:'DeepSeek',base:'https://api.deepseek.com/v1'},
  {name:'OpenRouter',base:'https://openrouter.ai/api/v1'},
  {name:'通义千问',base:'https://dashscope.aliyuncs.com/compatible-mode/v1'},
  {name:'智谱',base:'https://open.bigmodel.cn/api/paas/v4'},
  {name:'Kimi',base:'https://api.moonshot.cn/v1'},
  {name:'硅基流动',base:'https://api.siliconflow.cn/v1'},
  {name:'Gemini',base:'https://generativelanguage.googleapis.com/v1beta/openai'},
  {name:'Groq',base:'https://api.groq.com/openai/v1'},
  {name:'自定义',base:''}
 ]
 // 为常用供应商生成不重名的初始名称，保留手动输入的名称。
 function suggestName(base:string){
   const label=presets.find(p=>p.base===base)?.name
   if(!label || !base)return ''
   let name=label
   for(let n=2;accounts.value.some(a=>a.Name.toLowerCase()===name.toLowerCase());n++)name=label+' '+n
   return name
 }
 // 切换供应商时清空旧密钥、模型和跨站转发设置。
 function applyPreset(base:string){
   const a=form.value
   if(!a || a.ID || !presets.some(p=>p.base===base) || checking.value || pending.value)return
   if(!a.Name || a.Name===suggestName(preset.value))a.Name=suggestName(base)
   preset.value=base
   clearKeys()
   Object.assign(a,{Base:base,Model:'',Effort:'',Protocol:base==='https://api.anthropic.com/v1'?'messages':'chat'})
 }
 // 模型列表只对应本次选择的接口和凭据。
 function clearModels(){
   models.value=[]
   notice.value=''
 }
 // 按完整接口根地址分组，同一主机上的不同网关保持独立。
 const groups=computed(()=>{
   const byBase=new Map<string,Relay[]>()
   for(const a of accounts.value){
     if(!byBase.has(a.Base))byBase.set(a.Base,[])
     byBase.get(a.Base)!.push(a)
   }
   return [...byBase].map(([base,items])=>({base,items,label:presets.find(p=>p.base===base)?.name||base}))
 })
 // 更换接口后必须重新填写密钥，避免跨站发送。
 function clearKeys(){clearModels();key.value=''}

 // 首次修改时复制公开字段，不向界面取回原密钥。
 function edit(a?:Relay){
   cancel();notice.value=''
   preset.value=a?(presets.some(p=>p.base===a.Base)?a.Base:''):presets[0].base
   form.value=a?{...a}:{ID:'',Name:suggestName(preset.value),Base:preset.value,Model:'',Protocol:'chat'}
   original=JSON.stringify(form.value)
 }
 // 只有正在填写的账号使用草稿，其余行显示已保存的内容。
 function draftFor(a:Relay){return form.value?.ID===a.ID?form.value:a}
 // 一次只提交一个账号，避免密钥和回执串到其他行。
 function locked(a:Relay){
   return !!(error.value || pending.value || checking.value || form.value && form.value.ID!==a.ID && (!form.value.ID || formDirty.value))
 }
 // 直接更新当前行的副本，未保存前不影响已有会话。
 function change(a:Relay,values:Partial<Relay>){
   if(locked(a))return
   if(form.value?.ID!==a.ID)edit(a)
   Object.assign(form.value!,values)
 }
 // 密钥只在对应账号的草稿中暂存，更新时丢弃上一份模型列表。
 function changeKey(a:Relay,value:string){
   if(locked(a))return
   if(form.value?.ID!==a.ID)edit(a)
   key.value=value
   clearModels()
 }
 // 切换已发送会话时新开草稿，避免将历史发给其他站点。
 function choose(id:string){
  const s=state.active.value
  if(!s||!accounts.value.some(a=>a.ID===id))return
  if(state.saved.value.some(t=>t.ID===s.ID)||state.busy(s)||state.draft.value?.files.length||state.draft.value?.image||state.draft.value?.loading)create(s.Project)
  const target=state.active.value
  if(!target||state.saved.value.some(t=>t.ID===target.ID))return
  Object.assign(target,{Lead:'API',RelayID:id,Profile:undefined,ClaudeProfile:undefined,Helper:'',Second:''})
  Object.assign(state.draft.value,{fast:false,write:false,plan:false,effort:''})
  state.agentPopover.value=false;hub.value=false
 }
 // 获取模型不发起计费对话，删除请求始终只携带已保存的标识。
 async function submit(Action:'saveRelay'|'listRelayModels'|'deleteRelay',a:Relay){
   if(locked(a))return
   if(Action==='listRelayModels' && form.value?.ID!==a.ID)edit(a)
   if(Action==='saveRelay' && (form.value?.ID!==a.ID || !form.value.Name.trim()))return
   const Relay=Action==='deleteRelay'?{ID:a.ID}:{...draftFor(a),Key:key.value}
   pending.value=++seq;notice.value=''
   if(Action==='saveRelay')key.value=''
   if(Action==='listRelayModels')models.value=[]
   try{await window.workbenchCommand({Action,Relay,ID:0,SendID:seq})}
   catch{pending.value=0;notice.value='操作失败，请检查工作台连接'}
 }
 // 快照永远不回填凭据。
 function receive(p:Packet){
  accounts.value=p.Relays||[]
  error.value=p.RelayError||''
  checking.value=!!p.RelayBusy
  if(pending.value&&p.RelaySeq===pending.value){
   notice.value=p.RelayNotice||''
   if(form.value&&p.RelayModels){
     models.value=p.RelayModels
     if(!form.value.Model && models.value.length===1)form.value.Model=models.value[0]
   }
   if(!checking.value){pending.value=0;if(!p.RelayNotice)cancel()}
  }
 }
 return reactive({preset,protocols,clearModels,models,groups,clearKeys,presets,applyPreset,accounts,selected,open,form,formDirty,
   key,notice,error,edit,change,changeKey,draftFor,locked,choose,submit,receive,cancel,closeEditor,busy:computed(()=>!!pending.value||checking.value)})
}
