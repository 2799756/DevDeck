import {computed,reactive,ref,watch,type Ref} from 'vue'
import {confirmAction} from './confirm'
import type {Packet,Relay} from './types'
import type {PanelState} from './panel'

// 账号目录只保存公开字段，密钥在提交、取消或关闭时清空。
export function createRelays(state:PanelState,hub:Ref<boolean>,create:(project:string)=>void){
 const models=ref<string[]>([])
 const preset=ref('')
 const protocols:Record<string,string>={chat:'Chat Completions',responses:'Responses',messages:'Anthropic Messages'}
 const extraKeys=ref<string[]>([]), replaceKeys=ref(false)
 const accounts=ref<Relay[]>([]),form=ref<Relay>(),key=ref(''),notice=ref(''),error=ref('')
 const open=ref(false),pending=ref(0),remove=ref(''),checking=ref(false)
 const selected=computed(()=>accounts.value.find(a=>a.ID===state.active.value?.RelayID))
 const probeID=ref(''),probeMessage=ref('')
 let original=''
 let seq=Date.now()
 // 离开表单时销毁未提交密钥。
 function cancel(){original=preset.value='';models.value=[];key.value='';extraKeys.value=[];replaceKeys.value=false;form.value=undefined;remove.value=''}
 // 比较公开设置，密钥只判断是否填写，不复制到原始快照或确认提示。
 async function closeEditor(){
   const draft=form.value
   if(!draft||pending.value||checking.value)return
   if(key.value || replaceKeys.value || JSON.stringify(draft)!==original){
     if(!await confirmAction('放弃修改','API 账号尚未保存，放弃后将清空本次输入的密钥。',true))return
     if(draft!==form.value || pending.value || checking.value)return
   }
   notice.value=''
   cancel()
 }
 watch(hub,v=>{if(!v){cancel();open.value=false;probeID.value=probeMessage.value=''}},{flush:'sync'})
 watch(open,v=>{if(!v)cancel()},{flush:'sync'})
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
 // 切换接口时清除所有待提交密钥。
 function clearKeys(){clearModels();key.value='';extraKeys.value=[];replaceKeys.value=false;if(form.value){form.value.Rotate=false;form.value.FallbackID=''}}

 // 编辑时不向前端读取原密钥。
 function edit(a?:Relay){
  cancel();notice.value=''
  preset.value=a?(presets.some(p=>p.base===a.Base)?a.Base:''):presets[0].base
  form.value=a?{...a}:{ID:'',Name:suggestName(preset.value),Base:preset.value,Model:'',Protocol:'chat'}
  original=JSON.stringify(form.value)
 }
 // 复用公开接口设置，新账号使用独立名称和密钥。
 function duplicate(a:Relay){
  if(pending.value||checking.value||error.value||form.value)return
  edit()
  preset.value=presets.some(p=>p.base===a.Base)?a.Base:''
  Object.assign(form.value!,{Name:'',Base:a.Base,Protocol:a.Protocol,Model:a.Model})
  if(a.Effort)form.value!.Effort=a.Effort
  original=JSON.stringify(form.value)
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
 // 使用回执编号区分保存、删除和模型检测。
 async function submit(Action:string,a:Relay){
  if(pending.value||checking.value||error.value)return
  const extras=replaceKeys.value?extraKeys.value.map(k=>k.trim()):undefined
  if(Action==='saveRelay' && (extras?.some(k=>!k) || (a.Rotate && !(extras?.length ?? ((a.KeyCount||1)-1))))){
    notice.value='请填写额外密钥，轮询至少需要两个密钥';return
  }
  pending.value=++seq;notice.value=''
  probeID.value=Action==='probeRelay'?a.ID:''
  probeMessage.value=probeID.value?'正在检测模型…':''
  const saving=Action==='saveRelay'
  const Relay=saving?{...a,Key:key.value,ExtraKeys:extras}:a===form.value?{...a,Key:key.value}:{ID:a.ID}
  if(saving){key.value='';extraKeys.value=[];replaceKeys.value=false}
  if(Action==='listRelayModels')models.value=[]
  try{await window.workbenchCommand({Action,Relay,ID:0,SendID:seq})}
  catch{pending.value=0;probeID.value=probeMessage.value='';notice.value='操作失败，请检查工作台连接'}
 }
 // 快照永远不回填凭据。
 function receive(p:Packet){
  accounts.value=p.Relays||[]
  error.value=p.RelayError||''
  checking.value=!!p.RelayBusy
  if(pending.value&&p.RelaySeq===pending.value){
   if(probeID.value){
     probeMessage.value=p.RelayNotice||'检测完成'
     if(!checking.value)pending.value=0
     return
   }
   notice.value=p.RelayNotice||'已保存'
   if(form.value&&p.RelayModels){
     models.value=p.RelayModels
     if(!form.value.Model && models.value.length===1)form.value.Model=models.value[0]
   }
   if(!checking.value){pending.value=0;if(!p.RelayNotice)cancel()}
  }
 }
 return reactive({preset,protocols,clearModels,models,groups,extraKeys,replaceKeys,clearKeys,presets,applyPreset,accounts,selected,open,form,key,notice,error,remove,edit,duplicate,choose,submit,receive,cancel,closeEditor,probeID,probeMessage,busy:computed(()=>!!pending.value||checking.value)})
}
