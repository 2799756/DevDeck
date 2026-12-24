const {test}=require('node:test')
const assert=require('node:assert/strict')
const fs=require('node:fs')
const path=require('node:path')
const os=require('node:os')
const {spawn}=require('node:child_process')

// 使用独立浏览器配置和模拟工作台，不连接真实账号、项目或模型。
test('工作台分屏、收件箱、引用、暂存和批注浏览器走查',async()=>{
  const exe=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(root=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(root,p))).find(p=>fs.existsSync(p))
  assert.ok(exe,'未找到 Chrome 或 Edge')
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'devdeck-check-'))
  for(const ext of ['js','css'])fs.copyFileSync(path.join(__dirname,'assets/ui.'+ext),path.join(dir,'ui.'+ext))
  const html=path.join(dir,'preview.html')
  const defaults=require('esbuild').buildSync({stdin:{contents:"import {defaultGlobalSettings} from './settings';window.previewSettings=defaultGlobalSettings()",resolveDir:__dirname},bundle:true,write:false,format:'iife',minify:true}).outputFiles[0].text
  fs.writeFileSync(path.join(dir,'defaults.js'),defaults)
  fs.writeFileSync(html,`<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="ui.css"><div id="app"></div>
  <script src="defaults.js"></script><script>
  let sends=[]
  const logo='data:image/png;base64,${fs.readFileSync(path.join(__dirname,'assets/mascot.png')).toString('base64')}'
  window.__devdeckShell=true
  window.chrome=window.chrome||{}
  window.chrome.webview={postMessage(){}}
  window.EventSource=class {constructor(){setTimeout(()=>this.onopen?.(),1)} addEventListener(){} close(){}}
  let item
  const sample=document.createElement('canvas')
  sample.width=840;sample.height=390
  const ctx=sample.getContext('2d')
  ctx.fillStyle='#f3f5f9';ctx.fillRect(0,0,840,390)
  ctx.fillStyle='#263957';ctx.font='bold 24px sans-serif';ctx.fillText('服务概览',40,60)
  for(let i=0;i<3;i++){ctx.fillStyle='white';ctx.fillRect(40+i*260,100,240,226);ctx.fillStyle='#243652';ctx.fillText(['前端工作台','业务接口','消息服务'][i],64+i*260,152);ctx.fillStyle='#2073db';ctx.fillRect(64+i*260,239,120,46);ctx.fillStyle='white';ctx.fillText('启动',98+i*260,270)}
  window.fetch=async(url,opt={})=>{
    if(url==='/api/settings')return new Response(JSON.stringify({settings:window.previewSettings}))
    let v={}
    if(url==='/api/command' && JSON.parse(opt.body).Action==='send')sends.push(opt.body)
    if(url.startsWith('/api/prompts')){
      if(opt.body)item={...JSON.parse(opt.body),ID:'x',Count:0,At:Date.now()}
      v=url.includes('&id=')?item:[item]
    }
    if(url==='/api/browser/action')v={dataUrl:sample.toDataURL(),url:'http://localhost:5173'}
    return new Response(JSON.stringify(v))
  }
  window.addEventListener('error',e=>{document.title='ERROR '+e.message})
  </script><script src="ui.js"></script><script>
  const wait=()=>new Promise(resolve=>setTimeout(resolve,110))
  const $=s=>document.querySelector(s)
  const click=async name=>{
    const b=[...document.querySelectorAll('button')].find(el=>(el.getAttribute('aria-label')===name||el.textContent.trim()===name)&&!el.disabled&&el.getClientRects().length)
    if(!b)throw Error('缺少按钮 '+name)
    b.click();await wait()
  }
  const input=(el,v)=>{el.value=v;el.dispatchEvent(new Event('input',{bubbles:true}))}
  async function check(){
    const Chats=['登录页交互','检查服务启动','校验权限','整理接口文档'].map((Title,i)=>({Title,Partial:'',ID:i+1,Project:'p',Lead:'Codex',Status:['已完成','进行中','待确认','失败'][i],Model:'gpt-5',Messages:[{User:true,Body:Title},{Label:'Codex',Body:['已调整登录页表单，等待验收。','正在检查前端启动命令和后端健康检查。','需要你确认操作。','服务启动失败。'][i]}]}))
    window.receiveWorkspace({Chats,State:{Projects:[{ID:'p',Name:'DevDeck'}]},Models:[{Model:'gpt-5',InputModalities:['text','image']}],Selected:1})
    await wait();document.querySelectorAll('.brandLogo img').forEach(i=>i.src=logo);await click('Agent 收件箱')
    if($('.deskInbox .deskRow')===null)throw Error('收件箱为空')
    if(location.hash==='#inbox')return
    await click('已完成')
    $('.deskInbox .deskRow').click();await wait()
    const box=$('.composerInput')
    input(box,'保留这段需求');await wait()
    box.dispatchEvent(new KeyboardEvent('keydown',{key:'s',ctrlKey:true,bubbles:true,cancelable:true}));await wait()
    if(box.value)throw Error('未暂存')
    await click('暂存草稿')
    if(location.hash==='#stash')return
    $('.deskList .deskRow').click();await wait()
    if(box.value!=='保留这段需求')throw Error('恢复失败')
    if(location.hash==='#quote'){
      const dataTransfer=new DataTransfer()
      document.querySelectorAll('.sessionRow')[1].dispatchEvent(new DragEvent('dragstart',{bubbles:true,dataTransfer}))
      box.dispatchEvent(new DragEvent('drop',{bubbles:true,dataTransfer}));await wait()
      if(!$('textarea[aria-label="引用内容"]')?.value.includes('启动命令'))throw Error('拖放引用失败')
      return
    }
    await click('引用其他对话');$('.deskList .deskRow').click();await wait();await click('加入草稿')
    if(!$('.attachFileChip'))throw Error('引用未添加')
    await click('分屏查看对话');$('.deskList .deskRow').click();await wait()
    if(!$('.deskStream')?.textContent.includes('启动命令'))throw Error('分屏失败')
    await click('切换回复');await click('切换回复')
    if($('.composerInput').value!=='保留这段需求')throw Error('分屏草稿错位')
    if(location.hash==='#split'||location.hash==='#narrow')return
    if(location.hash==='#four'){
      for(let i of [1,2]){
        await click('分屏查看对话');document.querySelectorAll('.deskList .deskRow')[i].click();await wait()
      }
      if(document.querySelectorAll('.deskSides section').length!==3)throw Error('四会话分屏失败')
      window.receiveDelta(2,'端口已就绪，正在核对返回结果。')
      await wait()
      if(!$('.deskStream').textContent.includes('端口已就绪'))throw Error('分屏未实时更新')
      return
    }
    await click('移出分屏')
    window.receiveBrowserState({open:true,tabs:[{id:'a',url:'http://localhost:5173',title:'预览'}],activeTabId:'a'})
    await wait()
    if(!$('.browserPane'))await click('内置调试浏览器')
    await click('网页多点批注')
    if($('#deskCanvas')?.width!==840)await new Promise(resolve=>{
      const observer=new MutationObserver(()=>{if($('#deskCanvas')?.width===840){observer.disconnect();resolve()}})
      observer.observe(document.body,{subtree:true,childList:true,attributes:true})
    })
    for(let i=0;i<2;i++){
      const canvas=$('#deskCanvas'),r=canvas.getBoundingClientRect()
      canvas.dispatchEvent(new PointerEvent('pointerdown',{clientX:r.left+r.width*(i?.52:.19),clientY:r.top+r.height*(i?.62:.4),button:0}))
      await wait();input($('#deskNote'),i?'调整按钮间距':'标题加粗');await wait()
    }
    if(location.hash==='#markup')return
    await click('放入草稿')
    if(!$('.deskPen'))await new Promise(resolve=>{
      const observer=new MutationObserver(()=>{if($('.deskPen')||$('.deskDialog footer button:enabled')){observer.disconnect();resolve()}})
      observer.observe(document.body,{subtree:true,childList:true,attributes:true})
    })
    if(!$('.composerInput').value.includes('2. 调整按钮间距')||!$('.deskPen'))throw Error('批注未附加 '+$('.deskDialog footer')?.textContent)
    await click('标注图片');await click('关闭面板')
    if(sends.length)throw Error('意外调用模型')
  }
  check().then(()=>{if(!document.title.startsWith('ERROR'))document.title='CHECK_OK'}).catch(e=>document.title='ERROR '+e.message)
  </script>`)
  for(const [name,size] of [['split','1440,900'],['inbox','1000,720'],['markup','1280,840'],['small','610,760'],['four','1440,920'],['narrow','720,800'],['quote','1060,760'],['stash','1060,760']]){
    const shot=path.join(dir,name+'.png')
    // 私有管道等待真实图片解码与编码，不依赖浏览器虚拟时钟。
    const child=spawn(exe,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--disable-sync','--remote-debugging-pipe',...(name==='markup'?['--force-dark-mode']:[]),'--user-data-dir='+path.join(dir,'profile-'+name),'about:blank'],{windowsHide:true,stdio:['ignore','ignore','ignore','pipe','pipe']})
    let seq=0,buffer='',sessionId
    const calls=new Map()
    child.stdio[4].setEncoding('utf8').on('data',data=>{
      const parts=(buffer+data).split('\0');buffer=parts.pop()
      for(const line of parts){const msg=JSON.parse(line);calls.get(msg.id)?.(msg);calls.delete(msg.id)}
    })
    function request(method,params={}){
      return new Promise((resolve,reject)=>{
        const id=++seq
        const timer=setTimeout(()=>reject(Error(method+' timeout')),12000)
        calls.set(id,msg=>{clearTimeout(timer);msg.error?reject(Error(msg.error.message)):resolve(msg.result)})
        child.stdio[3].write(JSON.stringify({id,method,params,sessionId})+'\0')
      })
    }
    try{
      const {targetId}=await request('Target.createTarget',{url:'about:blank'})
      sessionId=(await request('Target.attachToTarget',{targetId,flatten:true})).sessionId
      const [width,height]=size.split(',').map(Number)
      await request('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:false})
      await request('Page.navigate',{url:require('node:url').pathToFileURL(html).href+'#'+name})
      let status=''
      for(let i=0;i<100&&!status;i++){
        await new Promise(r=>setTimeout(r,100))
        status=(await request('Runtime.evaluate',{expression:'document.title'})).result.value
      }
      if(status==='CHECK_OK')await request('Runtime.evaluate',{expression:`new Promise(r=>{if(!document.querySelector('.toast,.chatToast'))return r();setTimeout(r,2900)})`,awaitPromise:true})
      fs.writeFileSync(shot,Buffer.from((await request('Page.captureScreenshot')).data,'base64'))
      console.log(shot)
      assert.equal(status,'CHECK_OK')
    }finally{sessionId=undefined;await request('Browser.close').catch(()=>child.kill())}
    assert.ok(fs.statSync(shot).size>1000)
  }
})
