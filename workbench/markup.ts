import {computed,nextTick,reactive,ref,watch} from 'vue'
import type {PanelState} from './panel'
import type {createApi} from './api'
import type {createChat} from './chat'
import {imageBytes,maxMessageImageBytes,prepareImage} from './images'
import {createImageZoom} from './imageZoom'

type Point={x:number;y:number}
type Stroke={kind:string;color:string;points:Point[];note:string}
export function createMarkup(state:PanelState,api:ReturnType<typeof createApi>,chat:ReturnType<typeof createChat>){
 const tools={
   查看:'M2 12Q12-4 22 12 12 28 2 12ZM15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0',
   批注:'M21 11a9 9 0 0 1-9 9H4l1.6-3.2A9 9 0 1 1 21 11ZM8 11h8m-4-4v8',
   箭头:'M4 20 20 4M6 4h14v14',
   矩形:'M5 4h14q2 0 2 2v12q0 2-2 2H5q-2 0-2-2V6q0-2 2-2Z',
   圆圈:'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0Z',
   画笔:'m15 5 4 4M4 16 17 3q1-1 2 0l2 2q1 1 0 2L8 20l-5 1z',
   文字:'M4 7V4h16v3m-8-3v16m-4 0h8'
 }
 const src=ref(''),page=ref(''),tool=ref('批注'),color=ref('#ed394c')
 const sources=ref<string[]>([]),index=ref(0),layers=ref<Stroke[][]>([])
 const marks=computed(()=>layers.value[index.value]||[])
 const dirty=computed(()=>layers.value.some(list=>list.length))
 const {scale,x,y,reset,zoom}=createImageZoom(()=>ready.value?canvas:null)
 let attachment=false
 const saving=ref(false),error=ref(''),notice=ref(''),selected=ref(-1),ready=ref(false)
 let canvas:HTMLCanvasElement|null=null,image:HTMLImageElement|undefined,drag=-1
 function close(){
   src.value='';image=undefined;canvas=null;layers.value=[];sources.value=[];ready.value=false;stop();selected.value=-1;error.value='';notice.value=''
 }
 // 在原图坐标中重绘，缩放或高 DPI 不影响输出位置。
 function paint(){
   if(!canvas||!image||!ready.value)return
   render(canvas,image,marks.value)
 }
 function render(canvas:HTMLCanvasElement,image:HTMLImageElement,list:Stroke[]){
   const c=canvas.getContext('2d')!,unit=Math.max(2,Math.max(canvas.width,canvas.height)/420)
   c.clearRect(0,0,canvas.width,canvas.height)
   c.drawImage(image,0,0)
   let n=0
   for(const m of list){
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
   close();attachment=i>=0;page.value=location;tool.value=attachment?'查看':'批注'
   sources.value=attachment?[...state.draft.value!.images]:[url]
   layers.value=sources.value.map(()=>[])
   await show(Math.max(0,i))
 }
 // 切图只重置视口，批注按附件位置保留，相同图片也能独立编辑。
 async function show(i:number){
   stop();reset();ready.value=false;error.value='';notice.value=''
   index.value=i;src.value=sources.value[i];selected.value=marks.value.length-1
   const img=image=new Image()
   img.src=src.value
   try{
     await img.decode();await nextTick()
     if(image!==img)return
     canvas=document.querySelector('#deskCanvas')
     if(!canvas)throw Error()
     canvas.width=img.naturalWidth;canvas.height=img.naturalHeight;ready.value=true;paint()
   }catch{if(image===img)error.value='图片加载失败，请重新截图'}
 }
 function step(delta:number){
   const n=sources.value.length
   if(!saving.value&&n>1)void show((index.value+delta+n)%n)
 }
 function keydown(e:KeyboardEvent){
   if(!src.value||e.target instanceof HTMLInputElement||e.altKey||e.ctrlKey||e.metaKey)return
   if(e.key==='ArrowLeft'||e.key==='ArrowRight'){e.preventDefault();step(e.key==='ArrowLeft'?-1:1)}
 }
 // 从缩放后的显示区域换算为原图坐标。
 function point(e:PointerEvent){
   const r=canvas!.getBoundingClientRect()
   return {x:(e.clientX-r.left)*canvas!.width/r.width,y:(e.clientY-r.top)*canvas!.height/r.height}
 }
 function start(e:PointerEvent){
   if(!canvas||!ready.value||saving.value||drag!==-1||e.button!==0)return
   if(tool.value==='查看')return
   error.value='';notice.value=''
   marks.value.push({kind:tool.value,color:color.value,points:[point(e)],note:''})
   selected.value=marks.value.length-1
   if(['文字','批注'].includes(tool.value))void nextTick(()=>document.querySelector<HTMLInputElement>('#deskNote')?.focus())
   else{drag=e.pointerId;canvas.setPointerCapture(drag)}
   paint()
 }
 function move(e:PointerEvent){
   if(drag===-1||e.pointerId!==drag||!canvas)return

   const m=marks.value.at(-1)!
   if(m.kind==='画笔')m.points.push(point(e))
   else m.points[1]=point(e)
   paint()
 }
 function stop(){drag=-1}
 function undo(){stop();error.value='';notice.value='';marks.value.pop();selected.value=marks.value.length-1;paint()}
 watch(()=>marks.value[selected.value]?.note,paint)
 function encode(target:HTMLCanvasElement){
   return new Promise<Blob>((ok,no)=>target.toBlob(b=>b?ok(b):no(Error('无法导出图片')),'image/png'))
 }
 async function copy(){
   if(!canvas)return
   error.value='';notice.value=''
   try{
     await navigator.clipboard.write([new ClipboardItem({'image/png':encode(canvas)})])
     notice.value='图片已复制'
   }catch{error.value='复制失败，请检查剪贴板权限'}
 }
 function download(){
   if(!canvas)return
   const link=document.createElement('a')
   link.href=canvas.toDataURL();link.download='图片-'+(index.value+1)+'.png';link.click()
 }
 // 逐张导出有改动的图片，全部验证通过后才更新草稿。
 async function apply(){
   const d=state.draft.value,original=sources.value,edits=layers.value
   if(!canvas||!ready.value||!d||d.loading||saving.value||!dirty.value)return
   error.value='';notice.value=''
   const notes=page.value?['[网页批注] '+page.value]:[]
   for(const [i,list] of edits.entries()){
     if(list.some(m=>m.kind==='文字'&&!m.note.trim())){error.value='请填写第 '+(i+1)+' 张图片的文字或撤销空文字';return}
     const comments=list.filter(m=>m.kind==='批注')
     if(comments.length&&original.length>1)notes.push('图 '+(i+1))
     comments.forEach((m,n)=>notes.push((n+1)+'. '+(m.note.trim()||'见图中标记')))
   }
   const text=[d.text,...notes].filter(Boolean).join('\n')
   if(text.length>4000){error.value='批注与草稿合计超过 4000 字，请缩短';return}
   saving.value=true
   try{
     if(attachment){
       const result=[...original],output=document.createElement('canvas')
       for(const [i,list] of edits.entries()){
         if(!list.length)continue
         const img=new Image()
         img.src=original[i];await img.decode()
         output.width=img.naturalWidth;output.height=img.naturalHeight
         render(output,img,list)
         const prepared=await prepareImage(await encode(output))
         result[i]=await new Promise<string>((ok,no)=>{const r=new FileReader();r.onload=()=>ok(String(r.result));r.onerror=()=>no(Error('读取标注失败'));r.readAsDataURL(prepared)})
       }
       if(sources.value!==original||state.draft.value!==d||d.loading)return
       if(d.images.length!==original.length||original.some((url,i)=>d.images[i]!==url))throw Error('原图已更改，请重新打开')
       if(result.reduce((n,v)=>n+imageBytes(v),0)>maxMessageImageBytes)throw Error('图片合计过大')
       d.images.splice(0,d.images.length,...result)
     }else{
       const blob=await encode(canvas)
       if(sources.value!==original||state.draft.value!==d||d.loading)return
       if(!await chat.attach(blob)){error.value=state.notice.value||'当前会话不支持图片';return}
     }
     if(state.draft.value!==d)return
     d.text=text;close();api.showToast('标注已放入草稿')
   }catch(e){error.value=String(e)}finally{saving.value=false}
 }
 return reactive({src,page,tools,tool,color,marks,selected,open,close,start,move,stop,undo,apply,saving,error,notice,ready,
   sources,index,dirty,step,keydown,zoom,scale,x,y,reset,copy,download})
}
