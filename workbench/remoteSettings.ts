import qrCode from 'qrcode-generator'
import {computed,ref,watch,type Ref} from 'vue'
import type {createApi} from './api'

const grants=()=>({execute:false,write:false,respond:false,changes:false,logs:false,services:[] as string[]})
interface RemoteState {
  grants:ReturnType<typeof grants>
  enabled:boolean
  paired:boolean
  origin:string
  project:string
  port:number
  invite:string
  code:string
}

export function remoteSettings(api:ReturnType<typeof createApi>,open:Ref<boolean>,tab:Ref<string>){
  const remote=ref<RemoteState>({grants:grants(),enabled:false,paired:false,origin:'',project:'',port:17836,invite:'',code:''})
  const remoteBusy=ref(false),remoteError=ref(''),remoteLink=ref('')
  const remoteQR=computed(()=>{
    if(!remoteLink.value)return ''
    try{
      const code=qrCode(0,'M')
      code.addData(remoteLink.value)
      code.make()
      return code.createDataURL(4)
    }catch{return ''}
  })
  const remoteServices=ref<{id:string,name:string}[]>([])
  watch([open,tab,()=>remote.value.project],async([shown,key,project],_,cleanup)=>{
    let stale=false
    cleanup(()=>{stale=true})
    remoteServices.value=[]
    if(!shown||key!=='system'||!project)return
    if(!remote.value.enabled)remote.value.grants.services=[]
    try{
      const result=await api.apiRequest('/api/remote','POST',{action:'services',project})
      if(!stale&&Array.isArray(result))remoteServices.value=result
    }catch{if(!stale)remoteError.value='服务列表不可用'}
  })
  let until=0
  async function remoteAction(action:string){
    if(remoteBusy.value)return
    remoteBusy.value=true
    remoteError.value=''
    try{
      const {origin,project,port,code,grants:permissions}=remote.value
      const data=await api.apiRequest<RemoteState>('/api/remote','POST',{action,origin,project,port,code,grants:permissions})
      data.grants??=grants()
      data.grants.services??=[]
      if(action==='status'&&!data.enabled)Object.assign(data,{origin,project,port})
      if(data.invite){
        until=Date.now()+120000
        remoteLink.value=data.origin+'/#invite='+data.invite
        data.invite=''
      }
      if(!data.enabled||data.code||data.paired||action==='revoke'||Date.now()>=until||!open.value||tab.value!=='system')remoteLink.value=''
      remote.value=data
    }catch(err){remoteError.value=String(err instanceof Error?err.message:err)}
    finally{remoteBusy.value=false}
  }
  watch([open,tab],([shown,key],_,cleanup)=>{
    if(!shown||key!=='system')return
    void remoteAction('status')
    const poll=window.setInterval(()=>{
      if(!document.hidden&&(remoteLink.value||remote.value.code))void remoteAction('status')
    },2500)
    cleanup(()=>{clearInterval(poll);remoteLink.value='';remote.value.code=''})
  })
  async function copyRemoteLink(){
    await api.copyPlainText(remoteLink.value,'已复制一次性邀请链接')
  }
  return {remote,remoteQR,remoteServices,remoteError,remoteBusy,remoteAction,remoteLink,copyRemoteLink}
}
