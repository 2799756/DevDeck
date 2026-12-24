import {nextTick,reactive,ref,watch} from 'vue'
import type {PanelState} from './panel'
import type {createApi} from './api'
import type {createChat} from './chat'
import {imageBytes,maxMessageImageBytes,prepareImage} from './images'

type Point={x:number;y:number}
type Stroke={kind:string;color:string;points:Point[];note:string}
export function createMarkup(state:PanelState,api:ReturnType<typeof createApi>,chat:ReturnType<typeof createChat>){
 const tools=['批注','箭头','矩形','圆圈','画笔','文字']
 const src=ref(''),page=ref(''),tool=ref('批注'),color=ref('#ed394c'),marks=ref<Stroke[]>([])
 const saving=ref(false),error=ref(''),selected=ref(-1),ready=ref(false)
 let canvas:HTMLCanvasElement|null=null,image:HTMLImageElement|undefined,index=-1,drag=-1
 function close(){
   src.value='';image=undefined;canvas=null;marks.value=[];ready.value=false;drag=-1;selected.value=-1;error.value=''
 }
 // 在原图坐标中重绘，缩放或高 DPI 不影响输出位置。
 function paint(){
   if(!canvas||!image||!ready.value)return
   const c=canvas.getContext('2d')!,unit=Math.max(2,Math.max(canvas.width,canvas.height)/420)
   c.drawImage(image,0,0)
   let n=0
   for(const m of marks.value){
     const a=m.points[0],b=m.points.at(-1)!,dx=b.x-a.x,dy=b.y-a.y
     c.strokeStyle=c.fillStyle=m.color;c.lineWidth=unit;c.lineCap='round';c.lineJoin='round'
     c.beginPath();c.moveTo(a.x,a.y)
     if(m.kind==='批注'){
       c.beginPath();c.arc(a.x,a.y,unit*5,0,Math.PI*2);c.fill()
       c.strokeStyle='white';c.lineWidth=unit*.55;c.stroke()
       c.fillStyle='white';c.textBaseline='middle';c.textAlign='center';c.font='bold '+unit*5.5+'px sans-serif';c.fillText(String(++n),a.x,a.y)
     }else if(m.kind==='文字'){
       c.textBaseline='top';c.textAlign='left';c.font='bold '+unit*6+'px sans-serif'
       c.strokeStyle='white';c.strokeText(m.note,a.x,a.y);c.fillText(m.note,a.x,a.y)
     }else if(m.kind==='矩形')c.strokeRect(a.x,a.y,dx,dy)
     else if(m.kind==='圆圈'){
       c.beginPath();c.ellipse(a.x+dx/2,a.y+dy/2,Math.abs(dx/2),Math.abs(dy/2),0,0,Math.PI*2);c.stroke()
     }else{
       for(const p of m.points)c.lineTo(p.x,p.y)
       if(m.kind==='箭头'){
         const angle=Math.atan2(dy,dx)
         for(const offset of [-.5,.5]){c.moveTo(b.x,b.y);c.lineTo(b.x-unit*6*Math.cos(angle+offset),b.y-unit*6*Math.sin(angle+offset))}
       }
       c.stroke()
     }
   }
 }
 async function open(url:string,location='',i=-1){
   close();index=i;page.value=location;src.value=url;tool.value='批注'
   const img=image=new Image()
   img.src=url
   try{
     await img.decode();await nextTick()
     if(image!==img)return
     canvas=document.querySelector('#deskCanvas')
     if(!canvas)throw Error()
     canvas.width=img.naturalWidth;canvas.height=img.naturalHeight;ready.value=true;paint()
   }catch{if(image===img)error.value='图片加载失败，请重新截图'}
 }
 function point(e:PointerEvent){
   const r=canvas!.getBoundingClientRect()
   return {x:(e.clientX-r.left)*canvas!.width/r.width,y:(e.clientY-r.top)*canvas!.height/r.height}
 }
 function start(e:PointerEvent){
   if(!canvas||!ready.value||saving.value||drag!==-1||e.button!==0)return
   marks.value.push({kind:tool.value,color:color.value,points:[point(e)],note:''})
   selected.value=marks.value.length-1
   if(['文字','批注'].includes(tool.value))void nextTick(()=>document.querySelector<HTMLInputElement>('#deskNote')?.focus())
   else{drag=e.pointerId;canvas.setPointerCapture(drag)}
   paint()
 }
 function move(e:PointerEvent){
   if(e.pointerId!==drag||!canvas)return
   const m=marks.value.at(-1)!
   if(m.kind==='画笔')m.points.push(point(e))
   else m.points[1]=point(e)
   paint()
 }
 function stop(){drag=-1}
 function undo(){stop();marks.value.pop();selected.value=marks.value.length-1;paint()}
 watch(()=>marks.value[selected.value]?.note,paint)
 // 先校验所有文字和图片，再一次性更新草稿，不直接发送。
 async function apply(){
   const d=state.draft.value,original=src.value
   if(!canvas||!ready.value||!d||d.loading||saving.value||!marks.value.length)return
   if(marks.value.some(m=>m.kind==='文字'&&!m.note.trim())){error.value='请填写文字或撤销空文字';return}
   const notes=marks.value.filter(m=>m.kind==='批注').map((m,i)=>(i+1)+'. '+(m.note.trim()||'见图中标记'))
   const extra=[page.value?'[网页批注] '+page.value:'',...notes].filter(Boolean).join('\n')
   const text=[d.text,extra].filter(Boolean).join('\n')
   if(text.length>4000){error.value='批注与草稿合计超过 4000 字，请缩短';return}
   saving.value=true
   try{
     const blob=await new Promise<Blob>((ok,no)=>canvas!.toBlob(b=>b?ok(b):no(Error('无法导出图片')),'image/png'))
     if(index>=0){
       const prepared=await prepareImage(blob)
       const url=await new Promise<string>((ok,no)=>{const r=new FileReader();r.onload=()=>ok(String(r.result));r.onerror=()=>no(Error('读取标注失败'));r.readAsDataURL(prepared)})
       if(src.value!==original||state.draft.value!==d||d.loading)return
       if(d.images[index]!==original)throw Error('原图已更改，请重新打开')
       if(d.images.reduce((n,v,i)=>n+(i===index?0:imageBytes(v)),prepared.size)>maxMessageImageBytes)throw Error('图片合计过大')
       d.images[index]=url
     }else{
       if(src.value!==original||state.draft.value!==d||d.loading)return
       if(!await chat.attach(blob)){error.value=state.notice.value||'当前会话不支持图片';return}
     }
     if(state.draft.value!==d)return
     d.text=text;close();api.showToast('标注已放入草稿')
   }catch(e){error.value=String(e)}finally{saving.value=false}
 }
 return reactive({src,page,tools,tool,color,marks,selected,open,close,start,move,stop,undo,apply,saving,error,ready})
}
