import {computed,reactive,ref,watch,type Ref} from 'vue'
import type {Packet,Relay} from './types'
import type {PanelState} from './panel'

// 账号目录只保存公开字段，密钥在提交、取消或关闭时清空。
export function createRelays(state:PanelState,hub:Ref<boolean>,create:(project:string)=>void){
 const extraKeys=ref<string[]>([]), replaceKeys=ref(false)
 const accounts=ref<Relay[]>([]),form=ref<Relay>(),key=ref(''),notice=ref(''),error=ref('')
 const open=ref(false),pending=ref(0),remove=ref(''),checking=ref(false)
 const selected=computed(()=>accounts.value.find(a=>a.ID===state.active.value?.RelayID))
 let seq=Date.now()
 // 离开表单时销毁未提交密钥。
 function cancel(){key.value='';extraKeys.value=[];replaceKeys.value=false;form.value=undefined;remove.value=''}
 watch(hub,v=>{if(!v){cancel();open.value=false}},{flush:'sync'})
 watch(open,v=>{if(!v)cancel()},{flush:'sync'})
 const presets=[
  {name:'OpenAI',base:'https://api.openai.com/v1'},
  {name:'DeepSeek',base:'https://api.deepseek.com/v1'},
  {name:'OpenRouter',base:'https://openrouter.ai/api/v1'},
  {name:'自定义',base:''}
 ]
 // 服务预设只填入公开地址，切换时清除旧密钥和模型。
 function applyPreset(base:string){
  if(!form.value||form.value.ID||!presets.some(p=>p.base===base))return
  clearKeys()
  Object.assign(form.value,{Base:base,Model:'',Protocol:'chat'})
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
 function clearKeys(){key.value='';extraKeys.value=[];replaceKeys.value=false;if(form.value)form.value.Rotate=false}

 // 编辑时不向前端读取原密钥。
 function edit(a?:Relay){
  cancel();notice.value=''
  form.value=a?{...a}:{ID:'',Name:'',Base:presets[0].base,Model:'',Protocol:'chat'}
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
  const Relay=Action==='saveRelay'?{...a,Key:key.value,ExtraKeys:extras}:{ID:a.ID}
  key.value='';extraKeys.value=[];replaceKeys.value=false
  try{await window.workbenchCommand({Action,Relay,ID:0,SendID:seq})}
  catch{pending.value=0;notice.value='操作失败，请检查工作台连接'}
 }
 // 快照永远不回填凭据。
 function receive(p:Packet){
  accounts.value=p.Relays||[]
  error.value=p.RelayError||''
  checking.value=!!p.RelayBusy
  if(pending.value&&p.RelaySeq===pending.value){
   notice.value=p.RelayNotice||'已保存'
   if(!checking.value){pending.value=0;if(!p.RelayNotice)cancel()}
  }
 }
 return reactive({groups,extraKeys,replaceKeys,clearKeys,presets,applyPreset,accounts,selected,open,form,key,notice,error,remove,edit,choose,submit,receive,cancel,busy:computed(()=>!!pending.value||checking.value)})
}
