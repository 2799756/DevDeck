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
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-check-'))
  for(const ext of ['js','css'])fs.copyFileSync(path.join(__dirname,'assets/ui.'+ext),path.join(dir,'ui.'+ext))
  const html=path.join(dir,'preview.html')
  const defaults=require('esbuild').buildSync({stdin:{contents:"import {defaultGlobalSettings} from './settings';window.previewSettings=defaultGlobalSettings()",resolveDir:__dirname},bundle:true,write:false,format:'iife',minify:true}).outputFiles[0].text
  fs.writeFileSync(path.join(dir,'defaults.js'),defaults)
  fs.writeFileSync(html,`<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="ui.css"><div id="app"></div>
  <script src="defaults.js"></script><script>
  let sends=[]
  if(location.hash==='#paneSend')window.previewSettings.agent.permissions={Antigravity:'review'}
  const logo='data:image/png;base64,${fs.readFileSync(path.join(__dirname,'assets/mascot.png')).toString('base64')}'
  window.__orvixShell=true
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
    if(url.startsWith('/api/files/list?'))return new Response(JSON.stringify([{Name:'main.go',Path:'main.go'}]))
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
    const Chats=['登录页交互','检查服务启动','校验权限','整理接口文档'].map((Title,i)=>({Title,Partial:'',ID:i+1,SendID:10+i,Project:'p',Lead:'Codex',Status:['已完成','进行中','待确认','失败'][i],Model:'gpt-5',Messages:[{User:true,Body:Title},{Label:'Codex',Body:['已调整登录页表单，等待验收。','正在检查前端启动命令和后端健康检查。','需要你确认操作。','服务启动失败。'][i]}]}))
    if(['#permission','#models','#paneSend'].includes(location.hash)){
      Object.assign(Chats[1],{Lead:'Antigravity',AgyModel:'gemini-helium',Status:location.hash==='#paneSend'?'失败':'进行中'})
      Chats[1].Messages[1].Label='Antigravity'
    }
    window.receiveWorkspace({Chats,AgyCatalog:{Models:['gemini-helium','gemini-4-hydrogen'],DefaultModel:'gemini-helium'},State:{Projects:[{ID:'p',Name:'Orvix'}]},Models:[{Model:'gpt-5',InputModalities:['text','image']}],Selected:1})
    await wait();document.querySelectorAll('.brandLogo img').forEach(i=>i.src=logo);await click('Agent 收件箱')
    if($('.deskInbox .deskRow')===null)throw Error('收件箱为空')
    if(location.hash==='#inbox')return
    await click('已完成')
    $('.deskInbox .deskRow').click();await wait()
    const box=$('.composerInput')
    // 校验实际命中元素，避免脚本 click 穿透窗口按钮或停靠面板。
    function reachable(selector){
      const el=$(selector),r=el?.getBoundingClientRect()
      if(!r?.width||!r.height)throw Error(selector+' 不可见')
      const hit=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2)
      if(!el.contains(hit))throw Error(selector+' 被遮挡 '+(hit?.closest('button')?.getAttribute('aria-label')||hit?.className))
      return el
    }
    if(location.hash.startsWith('#splitPicker')){
      await dragSession(1)
      reachable('.deskSplit>.chatMain .modelTrigger').click();await wait()
      if($('.modelPicker').getBoundingClientRect().top<$('.windowButtons').getBoundingClientRect().bottom)throw Error('模型菜单侵入窗口按钮区域')
      reachable('.pickerRefreshBtn')
      reachable('.modelOption')
      return
    }
    if(location.hash==='#shortTerminal'){
      await click('项目终端')
      input(box,'第一行\\n第二行\\n第三行\\n第四行');await wait()
      await Promise.all(box.getAnimations().map(a=>a.finished))
      if($('.composerCard').getBoundingClientRect().bottom>$('.dockPanel').getBoundingClientRect().top)throw Error('终端遮挡输入栏')
      for(const selector of ['.sendBtn','.modelTrigger','.permissionTrigger','[aria-label="添加附件"]','.shellBar input'])reachable(selector)
      return
    }
    if(location.hash.startsWith('#fileDrawer')){
      await click('项目文件')
      // 后台窗口可能尚未绘制首帧，等 Vue 完成入场再测量右边界。
      const drawer=$('.fileDrawer')
      if(drawer.classList.contains('drawerRight-enter-active'))await new Promise(resolve=>{
        const observer=new MutationObserver(()=>{
          if(!drawer.classList.contains('drawerRight-enter-active')){observer.disconnect();resolve()}
        })
        observer.observe(drawer,{attributes:true,attributeFilter:['class']})
      })
      if(drawer.getBoundingClientRect().right>innerWidth+.5)throw Error('文件栏超出窗口')
      for(const name of ['收起文件栏','刷新目录','筛选文件名'])reachable('[aria-label="'+name+'"]')
      reachable('.fileTreeRow')
      reachable('.sendBtn')
      return
    }
    if(location.hash==='#snip'||location.hash==='#snipNew'){
      const png=sample.toDataURL().split(',')[1]
      input(box,'保留原草稿')
      await click('Agent 收件箱')
      await window.receiveScreenshot(png,false)
      await window.receiveScreenshot(png,false)
      await wait()
      if($('.composerInput').value!=='保留原草稿'||document.querySelectorAll('.attachStrip img').length!==2||document.activeElement!==$('.composerInput')||sends.length)throw Error('连续截图未保留草稿或焦点')
      if(location.hash==='#snip')return
      await window.receiveScreenshot(png,true)
      await wait()
      if($('.startSymbol img'))$('.startSymbol img').src=logo
      if($('.composerInput').value||document.querySelectorAll('.attachStrip img').length!==1||document.activeElement!==$('.composerInput')||sends.length)throw Error('新对话截图未隔离草稿')
      return
    }
    if(location.hash==='#replyImage'||location.hash==='#replySmall'){
      input(box,'保留原草稿');await wait()
      const row=$('.chatScroll .msgItem')
      for(const src of [logo,sample.toDataURL()]){
        const link=document.createElement('button'),img=new Image()
        link.className='chatPreview';img.src=src;link.append(img);row.append(link)
      }
      row.querySelector('.chatPreview img').click();await wait()
      const zoom=async deltaY=>{
        const img=$('.lightboxImg'),r=img.getBoundingClientRect()
        img.dispatchEvent(new WheelEvent('wheel',{deltaY,bubbles:true,cancelable:true,clientX:r.left+r.width/2,clientY:r.top+r.height/2}))
        await wait()
      }
      await zoom(-100)
      if($('.lightboxImg').getBoundingClientRect().width<=$('.lightboxImg').offsetWidth)throw Error('对话图片滚轮未放大')
      await click('下一张')
      if(Math.abs($('.lightboxImg').getBoundingClientRect().width-$('.lightboxImg').offsetWidth)>1)throw Error('切图未重置缩放')
      await zoom(-100);await zoom(100)
      if(!$('.previewScale').textContent.includes('100%'))throw Error('缩小未恢复')
      const add=$('.lightboxVeil [aria-label="添加到对话"]')
      const rect=add.getBoundingClientRect()
      if(!add.contains(document.elementFromPoint(rect.left+rect.width/2,rect.top+rect.height/2)))throw Error('添加按钮被遮挡')
      if(location.hash==='#replySmall')return
      await click('放大')
      add.click();add.click()
      for(let i=0;i<15&&$('.lightboxVeil');i++)await wait()
      const attached=document.querySelectorAll('.attachStrip .attachThumb img')
      if(attached.length!==1||box.value!=='保留原草稿'||sends.length)throw Error('预览图未正确加入草稿')
      await attached[0].decode()
      if(attached[0].naturalWidth!==840||attached[0].naturalHeight!==390)throw Error('添加的不是当前原尺寸图片')
      return
    }
    if(['#paste','#gallery','#gallerySmall','#gallerySave'].includes(location.hash)){
      // 隔离系统剪贴板，验证菜单粘贴与快捷键共用输入框的处理逻辑。
      const png=await new Promise(resolve=>sample.toBlob(resolve))
      let value='修改'
      Object.defineProperty(navigator,'clipboard',{value:{
        readText:async()=>value,
        read:async()=>[new ClipboardItem(value?{'text/plain':new Blob([value],{type:'text/plain'})}:{'image/png':png})]
      }})
      async function paste(){
        box.focus()
        box.dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,clientX:250,clientY:300}))
        await wait()
        const button=[...document.querySelectorAll('.ctxItem')].find(b=>b.querySelector('.ctxLabel').textContent==='粘贴')
        button.focus();button.click();await wait()
      }
      input(box,'请检查页面');box.setSelectionRange(1,3)
      await paste()
      if(box.value!=='请修改页面'||box.selectionStart!==3)throw Error('粘贴未替换选区')
      value='';await paste()
      for(let i=0;i<12&&!$('.attachThumb');i++)await wait()
      if(!$('.attachThumb')||box.value!=='请修改页面')throw Error('右键粘贴截图失败')
      if(location.hash!=='#paste'){
        await paste()
        const thumbs=document.querySelectorAll('.attachStrip .attachThumb img')
        if(thumbs.length!==2)throw Error('第二张图片未附加')
        thumbs[1].click();await wait()
        if(!$('.deskArt')||$('.deskPen')||$('.artPosition').textContent.trim()!=='2 / 2')throw Error('未直接打开第二张图片编辑器')
        await click('上一张')
        const canvas=$('#deskCanvas'),width=canvas.getBoundingClientRect().width
        canvas.dispatchEvent(new WheelEvent('wheel',{bubbles:true,cancelable:true,deltaY:-100}))
        await wait()
        if(canvas.getBoundingClientRect().width<=width)throw Error('滚轮未放大')
        canvas.dispatchEvent(new WheelEvent('wheel',{bubbles:true,cancelable:true,deltaY:100}))
        await wait()
        if(Math.abs(canvas.getBoundingClientRect().width-width)>1)throw Error('滚轮未缩小')
        await click('批注')
        const r=canvas.getBoundingClientRect()
        canvas.dispatchEvent(new PointerEvent('pointerdown',{clientX:r.left+r.width*.24,clientY:r.top+r.height*.45,button:0}))
        await wait();input($('#deskNote'),'调整卡片间距');await wait()
        await click('下一张')
        if($('#deskNote')||$('.artPosition').textContent.trim()!=='2 / 2')throw Error('切换后批注串图')
        $('.deskArt').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowLeft',bubbles:true}))
        await wait()
        if($('#deskNote')?.value!=='调整卡片间距')throw Error('切图丢失批注')
        if(location.hash==='#gallerySave'){
          const original=thumbs[0].src
          await click('下一张')
          const rect=canvas.getBoundingClientRect()
          canvas.dispatchEvent(new PointerEvent('pointerdown',{clientX:rect.left+rect.width*.7,clientY:rect.top+rect.height*.4,button:0}))
          await wait();input($('#deskNote'),'调整标题');await wait()
          await click('保存修改')
          for(let i=0;i<15&&$('.deskArt');i++)await wait()
          if($('.deskArt')||thumbs[0].src===original||thumbs[1].src===original||thumbs[0].src===thumbs[1].src||
             !box.value.includes('图 1\\n1. 调整卡片间距\\n图 2\\n1. 调整标题'))throw Error('多图保存失败 '+box.value)
        }
        return
      }
      navigator.clipboard.read=async()=>{throw Error('不支持图片读取')}
      value='。';box.setSelectionRange(5,5);await paste()
      if(box.value!=='请修改页面。')throw Error('纯文本粘贴回退失败')
      value='';await paste()
      if(!$('.toastBubble')?.textContent.includes('没有可粘贴'))throw Error('空剪贴板缺少提示')
      return
    }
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
      for(const type of ['dragover','drop'])box.dispatchEvent(new DragEvent(type,{bubbles:true,cancelable:true,dataTransfer}))
      await wait()
      if($('.deskDialog')||!$('.deskSides .composerInput'))throw Error('拖到输入区没有直接分屏')
      return
    }
    if($('button[aria-label="引用其他对话"]'))throw Error('仍有独立引用按钮')
    input(box,'保留这段需求@');await wait()
    const row=[...document.querySelectorAll('.suggestRow')].find(el=>el.textContent.trim()==='引用其他对话')
    if(!row)throw Error('缺少对话引用选项')
    if(location.hash==='#mention')return
    if(location.hash==='#small'){
      input(box,'保留这段需求@对话');await wait()
      box.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}))
    }else row.click()
    await wait()
    if(box.value!=='保留这段需求')throw Error('引用未保留原文')
    $('.deskList .deskRow').click();await wait();await click('加入草稿')
    if(!$('.attachFileChip'))throw Error('引用未添加')
    async function dragSession(index,cancel=false){
      const dataTransfer=new DataTransfer(),row=document.querySelectorAll('.sessionRow')[index]
      const drag=(el,type)=>el.dispatchEvent(new DragEvent(type,{bubbles:true,cancelable:true,dataTransfer}))
      drag(row,'dragstart');await wait()
      if(drag($('.chatMain'),'dragover'))throw Error('无法拖入分屏')
      await wait()
      if($('.deskDropHint').getBoundingClientRect().left<$('.workspaceStage').getBoundingClientRect().left)throw Error('分屏提示超出工作区')
      if(['#drag','#dragNarrow'].includes(location.hash))return
      if(!cancel)drag($('.chatMain'),'drop')
      drag(row,'dragend');await wait()
      if($('.deskDropHint'))throw Error('拖动提示未清除')
    }
    if($('.composerCard [aria-label="分屏查看对话"]'))throw Error('输入框仍有分屏按钮')
    await dragSession(1,true)
    if(['#drag','#dragNarrow'].includes(location.hash))return
    if($('.deskSides'))throw Error('取消拖动仍然分屏')
    await dragSession(1)
    await dragSession(1)
    if(!$('.deskSides .chatScroll')?.textContent.includes('启动命令'))throw Error('分屏失败')
    if($('.deskSides>section>footer,.sessionSplitAction'))throw Error('仍有分屏操作栏')
    for(const selector of ['.modelTrigger','.permissionTrigger','[aria-label="添加附件"]','.chatCanvas']){
      if(!$('.deskSides '+selector))throw Error('副屏缺少主对话控件 '+selector)
    }
    input($('.deskSides .composerInput'),'副屏独立草稿');await wait()
    if(location.hash==='#replyPane'){
      const link=document.createElement('button'),img=new Image()
      link.className='chatPreview';img.src=sample.toDataURL();link.append(img)
      $('.deskSides .msgItem').append(link);img.click();await wait()
      await click('添加到对话')
      for(let i=0;i<15&&$('.lightboxVeil');i++)await wait()
      if(!$('.deskSides .attachStrip img')||document.querySelectorAll('.attachStrip img').length!==1||
         box.value!=='保留这段需求'||$('.deskSides .composerInput').value!=='副屏独立草稿'||sends.length)throw Error('图片未添加到来源分屏')
      return
    }
    $('.deskTitle').click();await wait()
    if($('.composerInput').value!=='副屏独立草稿')throw Error('副屏草稿丢失')
    $('.deskTitle').click();await wait()
    if($('.composerInput').value!=='保留这段需求')throw Error('分屏草稿错位')
    if(location.hash==='#split'||location.hash==='#narrow')return
    if(location.hash==='#paneSend'){
      const pane=$('.deskBody'),field=pane.querySelector('.composerInput')
      if(!pane.querySelector('.permissionTrigger').textContent.includes('审核'))throw Error('既有会话未恢复权限')
      pane.querySelector('.modelTrigger').click();await wait()
      const hydrogen=[...pane.querySelectorAll('.modelOption')].find(el=>el.textContent.includes('Hydrogen'))
      hydrogen.click();await wait()
      const dataTransfer=new DataTransfer()
      dataTransfer.items.add(new File(['副屏附件'],'side.txt',{type:'text/plain'}))
      field.dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer}));await wait()
      if(!pane.querySelector('.attachFileChip')||$('.chatMain:not(.deskBody) .attachStrip')?.textContent.includes('side.txt'))throw Error('附件归属错误')
      const requests=[]
      window.workbenchCommand=async cmd=>{if(cmd.Action==='send')requests.push(cmd)}
      field.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));await wait()
      const cmd=requests[0],r=cmd?.Request
      if(requests.length!==1||cmd.ID!==2||!cmd.KeepSelection||r.AgyModel!=='gemini-4-hydrogen'||r.Lead!=='Antigravity'||!r.Review||r.Write||r.UploadedFiles?.[0]?.Name!=='side.txt'||r.Prompt!=='副屏独立草稿'||box.value!=='保留这段需求')throw Error('副屏请求参数不匹配 '+JSON.stringify(requests))
      return
    }
    if(location.hash==='#models'){
      $('.deskSides .modelTrigger').click();await wait()
      if(!$('.deskSides .modelPicker')?.textContent.includes('Hydrogen'))throw Error('副屏缺少模型目录')
      return
    }
    if(location.hash==='#permission'){
      const trigger=$('.deskSides .permissionTrigger')
      if(!trigger.textContent.includes('只读'))throw Error('未保存权限时应保持只读')
      trigger.click();await wait()
      const review=[...document.querySelectorAll('.deskSides .permissionOptionRow')].find(row=>row.textContent.includes('审核'))
      review.click();await wait()
      if(!trigger.textContent.includes('审核'))throw Error('副屏权限未应用')
      trigger.click();await wait()
      if(!$('.deskSides .permissionPopover'))throw Error('副屏权限菜单不可用')
      return
    }
    if(['#four','#fourNarrow'].includes(location.hash)){
      await dragSession(2);await dragSession(3)
      if(document.querySelectorAll('.deskSides>section').length!==3)throw Error('四会话分屏失败')
      window.receiveDelta(2,'端口已就绪，正在核对返回结果。')
      await wait()
      if(!$('.deskSides .chatScroll').textContent.includes('端口已就绪'))throw Error('分屏未实时更新')
      async function reorder(source,target){
        const dataTransfer=new DataTransfer()
        for(const type of ['dragstart','dragover','drop','dragend']){
          const el=type==='dragstart'||type==='dragend'?source:target
          el.dispatchEvent(new DragEvent(type,{bubbles:true,cancelable:true,dataTransfer,clientY:target.getBoundingClientRect().top+1}))
        }
        await wait()
      }
      await reorder(document.querySelectorAll('.deskTitle')[2],$('.deskSides>section'))
      if($('.deskTitle').textContent!=='整理接口文档')throw Error('副屏排序失败')
      await reorder(document.querySelectorAll('.sessionRow')[3],$('.sessionItem'))
      if(!$('.sessionRow').textContent.includes('整理接口文档'))throw Error('侧栏排序失败')
      if(location.hash==='#fourNarrow'){
        document.querySelectorAll('.deskTitle')[1].click();await wait()
        if(!document.querySelectorAll('.deskSides .composerCard')[1].offsetHeight)throw Error('窄窗未展开')
        return
      }
      const sent=[],original=window.workbenchCommand
      window.workbenchCommand=async cmd=>{sent.push(cmd)}
      const fields=document.querySelectorAll('.deskSides .composerInput')
      input(fields[0],'只发往第四个对话');await wait()
      for(const field of [fields[0],fields[0],fields[1]])field.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}))
      await wait()
      window.workbenchCommand=original
      if(sent.length!==2||sent[0].ID!==4||!sent[0].KeepSelection||sent[0].Request.Prompt!=='只发往第四个对话'||sent[1].ID!==2||sent[1].Action!=='enqueueFollow'||box.value!=='保留这段需求')throw Error('分屏发送路由错误 '+JSON.stringify(sent))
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
    if(!$('.attachStrip img'))await new Promise(resolve=>{
      const observer=new MutationObserver(()=>{if($('.attachStrip img')||$('.deskDialog footer button:enabled')){observer.disconnect();resolve()}})
      observer.observe(document.body,{subtree:true,childList:true,attributes:true})
    })
    if(!$('.composerInput').value.includes('2. 调整按钮间距')||!$('.attachStrip img'))throw Error('批注未附加 '+$('.deskDialog footer')?.textContent)
    $('.attachStrip img').click();await wait();await click('关闭面板')
    if(sends.length)throw Error('意外调用模型')
  }
  check().then(()=>{if(!document.title.startsWith('ERROR'))document.title='CHECK_OK'}).catch(e=>document.title='ERROR '+e.message)
  </script>`)
  for(const [name,size] of [
    ['splitPicker','640,540'],['splitPickerWide','720,540'],['shortTerminal','640,480'],['fileDrawer','640,480'],['fileDrawerTall','680,720'],
    ['snip','1180,800'],['snipNew','760,740'],['replyImage','1280,840'],['replySmall','570,700'],['replyPane','1360,850'],['gallery','1280,840'],['gallerySmall','570,700'],['gallerySave','1060,760'],['paste','1060,760'],['paneSend','1440,900'],['permission','1240,820'],['models','1440,900'],['fourNarrow','720,800'],['four','1440,920'],['drag','1120,760'],['dragNarrow','720,800'],['mention','960,760'],['split','1440,900'],['inbox','1000,720'],['markup','1280,840'],['small','610,760'],['narrow','720,800'],['quote','1060,760'],['stash','1060,760']]){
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
