const {test}=require('node:test')
const assert=require('node:assert/strict')
const fs=require('node:fs')
const path=require('node:path')
const os=require('node:os')
const {spawn}=require('node:child_process')

// 使用独立浏览器配置和模拟工作台，不连接真实账号、项目或模型。
test('工作台分屏、引用、暂存和批注浏览器走查',async()=>{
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
  let sends=[],commands=[],fileLists=0
  if(location.hash==='#paneSend')window.previewSettings.agent.permissions={Antigravity:'review'}
  const logo='data:image/png;base64,${fs.readFileSync(path.join(__dirname,'assets/mascot.png')).toString('base64')}'
  window.__orvixShell=true
  window.chrome=window.chrome||{}
  window.chrome.webview={postMessage(){}}
  window.EventSource=class {constructor(){setTimeout(()=>this.onopen?.(),1)} addEventListener(){} close(){}}
  let automations=[
    {ID:1,Project:'p',Name:'每日代码巡检',Prompt:'检查改动',Lead:'Codex',Frequency:'weekdays',Clock:'09:00',Next:Date.now()+3600000,Last:Date.now()-86000000,Session:1,Write:false,Paused:false},
    {ID:2,Project:'p',Name:'汇总测试报告',Prompt:'汇总测试结果',Lead:'Claude Code',Frequency:'weekly',Weekday:5,Clock:'18:00',Paused:true,Write:true},
    {ID:3,Project:'q',Name:'检查依赖版本',Prompt:'检查依赖',Lead:'Codex',Frequency:'daily',Clock:'11:00',Next:Date.now()+7200000,Error:'项目已移除或目录不可用',Write:false,Paused:false}
  ]
  const stashes=new Map(),promptReads=[]
  const sample=document.createElement('canvas')
  sample.width=840;sample.height=390
  const ctx=sample.getContext('2d')
  ctx.fillStyle='#f3f5f9';ctx.fillRect(0,0,840,390)
  ctx.fillStyle='#263957';ctx.font='bold 24px sans-serif';ctx.fillText('服务概览',40,60)
  for(let i=0;i<3;i++){ctx.fillStyle='white';ctx.fillRect(40+i*260,100,240,226);ctx.fillStyle='#243652';ctx.fillText(['前端工作台','业务接口','消息服务'][i],64+i*260,152);ctx.fillStyle='#2073db';ctx.fillRect(64+i*260,239,120,46);ctx.fillStyle='white';ctx.fillText('启动',98+i*260,270)}
  const singleChild=location.hash==='#childrenSingle'
  const idleChildren=location.hash==='#childrenIdle'
  const worker='12345678-abcd-4321-abcd-123456789abc'
  window.fetch=async(url,opt={})=>{
    if(String(url).startsWith('/api/agy-children?'))return new Response(JSON.stringify(singleChild?[{ID:worker,Role:'SVG Illustrator',Status:'进行中'}]:[
      {ID:worker,Role:'检查工作区目录',Model:'gemini-4-hydrogen-high',Status:'已完成',Steps:url.endsWith(worker)?[
        {At:'2026-12-26T10:59:40Z',Title:'主代理派发',Detail:'检查工作区根目录，列出文件和子目录。'},
        {At:'2026-12-26T10:59:42Z',Title:'运行命令',Detail:'Get-ChildItem -Force'},
        {At:'2026-12-26T10:59:46Z',Title:'工具结果',Detail:'目录为空，退出码 0'},
        {At:'2026-12-26T10:59:54Z',Title:'发送消息',Detail:'已检查工作区根目录，未发现文件或子目录。'},
      ]:null},{ID:'second',Role:'复核巡检结果',Model:'gemini-helium',Status:idleChildren?'已完成':'进行中',Steps:[]}
    ]))
    if(url==='/api/remote'){
      const body=JSON.parse(opt.body)
      const {action}=body
      if(action==='discover'){
        const port=body.port||17836
        return new Response(JSON.stringify({routes:[
          {mode:'lan',origin:'https://192.168.1.24:'+port,label:'WLAN · 192.168.1.24'},
          {mode:'tailscale',origin:'https://pc.example.ts.net',label:'Tailscale · MagicDNS'}
        ]}))
      }
      if(action==='services')return new Response(JSON.stringify([{id:'svc',name:'预览服务'}]))
      const qr=location.hash==='#remoteSettingsQR'||location.hash==='#remoteSettingsDark'
      if(!window.__remoteMock){
        window.__remoteMock=qr
          ? {enabled:false,paired:false,mode:'lan',origin:'',port:17836,project:'p',projects:['p'],remember:true,fingerprint:'',code:'',invite:''}
          : {enabled:true,paired:false,mode:'tailscale',origin:'https://pc.example.ts.net',port:17836,project:'p',projects:['p','q'],remember:true,fingerprint:'',code:'192837',invite:''}
      }
      if(action==='start'){
        window.__remoteMock={
          enabled:true,paired:false,mode:body.mode,origin:body.origin,port:body.port,
          project:body.project,projects:body.projects,remember:body.remember,grants:body.grants,
          fingerprint:body.mode==='lan'?'3A:91:F0:88:2C:7E:11:4D:B9:0A:55:E2:44:7C:81:99':'',
          code:'',pin:'12345678',invite:'demo-test-invitation'
        }
        return new Response(JSON.stringify(window.__remoteMock))
      }
      if(action==='transfer')window.__remoteMock={...window.__remoteMock,pin:'12345678'}
      if(action==='cancel')window.__remoteMock={...window.__remoteMock,pin:'',code:''}
      if(action==='approve'){
        window.__remoteMock={...window.__remoteMock,code:'',paired:true}
      }
      if(action==='stop'){
        window.__remoteMock={...window.__remoteMock,enabled:false,paired:false,code:'',fingerprint:'',invite:''}
      }
      if(action==='revoke'){
        window.__remoteMock={...window.__remoteMock,paired:false,code:'',invite:''}
      }
      return new Response(JSON.stringify({...window.__remoteMock,invite:action==='invite'?'demo-test-invitation':''}))
    }
    if(url==='/api/automations'){
      if(opt.body){
        const {Op,Task}=JSON.parse(opt.body)
        if(Op!=='save')throw Error('意外操作')
        automations=automations.map(t=>t.ID===Task.ID?Task:t)
      }
      return new Response(JSON.stringify(automations))
    }
    if(url.startsWith('/api/chat/history?')){
      const before=Number(new URLSearchParams(url.split('?')[1]).get('before'))
      const Start=Math.max(0,before-60)
      const Messages=Array.from({length:before-Start},(_,i)=>({Label:'Codex',Body:Start+i===1?'早期记录':'第 '+(Start+i+1)+' 条消息'}))
      return new Response(JSON.stringify({Start,Total:125,Key:'sample',Messages}))
    }
    if(url.startsWith('/api/files/read?'))return new Response(JSON.stringify({Path:'main.go',Size:1500,Lines:90,Content:Array.from({length:90},(_,i)=>'// line '+(i+1)).join('\\n')}))
    if(url==='/api/settings')return new Response(JSON.stringify({settings:window.previewSettings}))
    if(url.startsWith('/api/files/list?')){
      fileLists++
      return new Response(JSON.stringify([{Name:'main.go',Path:'main.go'}]))
    }
    let v={}
    if(url==='/api/command')commands.push(JSON.parse(opt.body))
    if(url==='/api/command' && JSON.parse(opt.body).Action==='openAgyChild')window.openWorker(JSON.parse(opt.body))
    if(url==='/api/command' && JSON.parse(opt.body).Action==='send')sends.push(opt.body)
    if(url.startsWith('/api/prompts')){
      const q=new URLSearchParams(url.split('?')[1])
      const p=q.get('project'),id=q.get('id'),list=stashes.get(p)||[]
      if(opt.method==='POST'){
        if(id)stashes.set(p,list.filter(x=>x.ID!==id))
        else stashes.set(p,[{...JSON.parse(opt.body),ID:'x',Count:0,At:Date.now()},...list])
        v=stashes.get(p)
      }else{
        if(!id)promptReads.push(p)
        v=id?list.find(x=>x.ID===id):list
      }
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
    if(location.hash.startsWith('#children')){
      if(!singleChild)Chats.push({ID:7,ParentID:1,Project:'p',Title:'审查项目配置',SubTask:'审查项目配置',Lead:'Codex',Model:'gpt-5',Status:idleChildren?'已完成':'进行中',Messages:[]})
      window.openWorker=cmd=>{
        if(cmd.ID!==1)throw Error('主对话归属错误')
        const first=cmd.Text===worker
        Chats.push({ID:first?5:6,ParentID:1,AgyChild:cmd.Text,AgyModel:'gemini-4-hydrogen',Project:'p',Title:first?'检查工作区目录':'复核巡检结果',Lead:'Antigravity',Status:'已完成',Native:true,Messages:[]})
        window.receiveWorkspace({Chats:[...Chats],AgyCatalog:{Models:['gemini-helium','gemini-4-hydrogen'],DefaultModel:'gemini-helium'},State:{Projects:[{ID:'p',Name:'Orvix'}]},Selected:1})
      }
      Object.assign(Chats[0],{Title:'工作区巡检',Lead:'Antigravity',Native:true,Model:'gemini-helium',Messages:[
        {User:true,Body:'让 Gemini Hydrogen 检查一下工作区。'},
        {Label:'Antigravity',Body:'**Gemini Hydrogen (High)**（[\x60'+worker+'\x60](conversation://'+worker+')）已完成巡检。\\n\\n**工作区根目录**：\x60C:/Users/Test/AppData/Roaming/Orvix/chat-workspaces/123456789\x60 为空。'}
      ]})
    }
    if(location.hash.startsWith('#htmlDemo'))Chats[0].Messages[1].Body='已完成交互原型。 **[打开完整交互演示](D:/repo/build/demo.html)**'
    if(location.hash==='#fileLine')Chats[0].Messages[1].Body='请检查 [启动入口](main.go:42:3)。'
    if(location.hash==='#searchReply'){
      Chats[0].Lead='Antigravity'
      Chats[0].Messages[1]={Label:'Antigravity',Millis:118000,At:Date.now(),
        Activities:['"fxtransit" us nova','fxtransit nova 测评 线路','"3折云" site:nodeseek.com'].map((q,i)=>({
          ID:'search'+i,Kind:'search',Title:JSON.stringify(q)+' on Web',Status:'done',Millis:4500})),
        Body:'这是 NodeSeek 社区上的二手 VPS 转让帖。\\n\\n产品与价格\\n\\n- 商家：FxTransit\\n- 套餐：US NOVA\\n\\n### 风险与口碑\\n\\n- 核实 **流量周期** 和 **续费金额**。'}
    }
    if(location.hash==='#sentImages')Chats[0].Messages=[
      {User:true,Body:'这是纯文字消息',ImageIDs:[]},
      {User:true,Body:'',ImageIDs:['a','b','c','d','e']},
      {User:true,Body:'搜一下这个',ImageIDs:['f']}
    ]
    if(location.hash.startsWith('#historyFind'))Object.assign(Chats[0],{Messages:[],HistoryKey:'sample',HistoryCount:125})
    if(location.hash==='#typography'){
      const Activities=[{ID:'note',Kind:'commentary',Status:'done',Detail:'正在核对配置和启动日志。'}]
      Chats[0].Messages=[
        {User:true,Body:'检查一下工作台的启动情况。'},
        {Label:'Codex',Body:'已检查 **工作台** 和本地服务。\\n\\n- 正文字号 **14px**\\n- 行高 **1.625 倍**\\n- **\`正文\`** 和 **\`14px\`**\\n\\n| 项目 | 状态 |\\n| --- | --- |\\n| 工作台 | 正常 |\\n| 本地服务 | 正常 |',Activities},
        {Role:'subtask-sync',Label:'子线程同步',Body:'已验证窄窗口下的消息换行。',Subtasks:[5]},
      ]
      Chats.push({ID:5,ParentID:1,Project:'p',Lead:'Codex',SubTask:'检查窄窗口',Title:'检查窄窗口',Status:'进行中',
        Messages:[{Label:'Codex',Body:'已检查侧栏和正文区域。',Activities}],Partial:'正在检查长代码的横向滚动。'})
    }
    if(['#permission','#models','#paneSend'].includes(location.hash)){
      Object.assign(Chats[1],{Lead:'Antigravity',AgyModel:'gemini-helium',Status:location.hash==='#paneSend'?'失败':'进行中'})
      Chats[1].Messages[1].Label='Antigravity'
    }
    window.receiveWorkspace({Chats,InstanceReady:location.hash.startsWith('#hub'),AgyCatalog:{Models:['gemini-helium','gemini-4-hydrogen'],DefaultModel:'gemini-helium'},State:{Projects:[{ID:'p',Name:'Orvix'}]},Models:[{Model:'gpt-5',InputModalities:['text','image']}],Selected:1})
    await wait();document.querySelectorAll('.brandLogo img').forEach(i=>i.src=logo)
    if(location.hash.startsWith('#children')){
      const link=$('[data-conversation]')
      if(link?.textContent!=='查看过程'||$('.chatCanvas').innerText.includes(worker))throw Error('子代理链接异常')
      const main=$('.chatMainColumn'),width=main.offsetWidth
      if($('.subtaskTopBtn')||!$('.childList'))throw Error('子代理列表应直接悬浮显示')
      const list=$('[aria-label="子代理列表"]'),rect=list.getBoundingClientRect()
      if(main.offsetWidth!==width||rect.right>innerWidth||rect.left<0||rect.bottom>innerHeight||rect.height>=main.offsetHeight)throw Error('悬浮列表挤压主屏或超出窗口')
      main.dispatchEvent(new PointerEvent('pointerdown',{bubbles:true}));await wait()
      if(!$('.childList'))throw Error('操作主对话不应隐藏子代理列表')
      const rows=document.querySelectorAll('.childRow')
      if(rect.bottom>$('.chatCanvas .isUser').getBoundingClientRect().top)throw Error('列表挡住首条消息')
      if(singleChild){
        if(rows.length!==1||!rows[0].innerText.includes('SVG Illustrator')||!rows[0].innerText.includes('执行中'))throw Error('单个子代理显示错误')
        return
      }
      if(rows.length!==3||!rows[0].querySelector('[data-agent="Antigravity"] svg')||!rows[0].innerText.includes('已完成')||!rows[2].querySelector('[data-agent="Codex"] svg')||!rows[2].innerText.includes(idleChildren?'已完成':'执行中'))throw Error('子代理列表身份或状态错误')
      if($('.sessionSubtasksBadge,.sessionItem .subtaskLiveDot'))throw Error('侧栏不应显示子代理信息')
      if(rows[0].querySelector('.agentIcon').innerHTML===rows[2].querySelector('.agentIcon').innerHTML)throw Error('不同代理图标相同')
      if(idleChildren||location.hash==='#childrenList')return
      rows[2].click();await wait()
      if(!$('.subtaskHeadRow [data-agent="Codex"] svg')||!$('.subtaskHeadRow').innerText.includes('审查项目配置')||!$('.subtaskHeadRow').innerText.includes('执行中'))throw Error('GPT 子代理分屏信息错误')
      $('[aria-label="收起子线程"]').click();await wait()
      $('.childRow').click();await wait();await wait()
      if(!$('.subtaskHeadRow [data-agent="Antigravity"] svg')||!$('.subtaskHeadRow').innerText.includes('检查工作区目录')||!$('.subtaskHeadRow').innerText.includes('已完成'))throw Error('Antigravity 子代理分屏信息错误')
      if(!$('.subtaskOriginBadge')||!$('.subtaskDrawer .composerInput'))throw Error('缺少委派消息或输入框 '+document.body.innerText.slice(-180))
      if(document.activeElement!==$('.subtaskDrawer .composerInput'))throw Error('子代理输入框未聚焦')
      $('.subtaskDrawer .replyToggle').click();await wait()
      $('.subtaskDrawer .workSteps summary').click();await wait()
      $('.subtaskDrawer .workStep summary').click();await wait()
      if(!$('.subtaskDrawer .chatScroll').innerText.includes('退出码 0'))throw Error('缺少工具输出')
      if($('.childPopover'))throw Error('子代理列表遮挡分屏')
      const input=$('.subtaskDrawer .composerInput')
      input.value='还检查了隐藏文件吗？';input.dispatchEvent(new Event('input',{bubbles:true}))
      await wait()
      $('[aria-label="收起子线程"]').click();await wait()
      document.querySelectorAll('.childRow')[1].click();await wait();await wait()
      if($('.subtaskDrawer .composerInput').value)throw Error('草稿串到了另一子代理')
      $('[aria-label="收起子线程"]').click();await wait()
      if(!$('.childList'))throw Error('关闭分屏后未恢复列表')
      $('[data-conversation]').click();await wait()
      if($('.subtaskDrawer .composerInput').value!=='还检查了隐藏文件吗？')throw Error('子代理草稿丢失')
      $('.subtaskDrawer .composerInput').dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));await wait()
      const sent=JSON.parse(sends.at(-1))
      window.receiveWorkspace({Chats:Chats.map(c=>c.ID!==5?c:{...c,SendID:sent.SendID,Messages:[{User:true,Body:sent.Request.Prompt},{Label:'Antigravity',Millis:2400,Body:'检查了。命令带有 **-Force** 参数，隐藏文件也会显示。'}]}),ProcessedSend:sent.SendID,Selected:1,State:{Projects:[{ID:'p',Name:'Orvix'}]},AgyCatalog:{Models:['gemini-helium','gemini-4-hydrogen'],DefaultModel:'gemini-helium'}})
      await wait()
      if(!$('.subtaskDrawer .chatScroll').innerText.includes('隐藏文件也会显示'))throw Error('子代理回复缺失')
      if(sent.ID!==5||!sent.KeepSelection||sent.Request.AgyModel!=='gemini-4-hydrogen'||sent.Request.Write||sent.Request.Prompt!=='还检查了隐藏文件吗？')throw Error('发送目标错误')
      if($('.subtaskDrawer .chatScroll').scrollWidth>$('.subtaskDrawer .chatScroll').clientWidth)throw Error('子代理面板溢出')
      return
    }
    if(document.querySelector('[aria-label="Agent 收件箱"]'))throw Error('仍有收件箱入口')
    if(location.hash==='#sentImages'){
      const [text,images,mixed]=document.querySelectorAll('.msgItem.isUser')
      if(!text.querySelector('.userBubble')||text.querySelector('.sentImages')||images.querySelector('.userBubble'))throw Error('Unexpected bubble')
      const strip=mixed.querySelector(':scope > .sentImages').getBoundingClientRect()
      const bubble=mixed.querySelector(':scope > .userBubble').getBoundingClientRect()
      if(strip.bottom>=bubble.top||Math.abs(strip.right-bubble.right)>1||images.querySelectorAll('.attachThumb').length!==5)throw Error('Image layout')
      await Promise.all([...document.querySelectorAll('.sentImages img')].map((img,i)=>{img.src=i%2?logo:sample.toDataURL();return img.decode()}))
      return
    }
    if(location.hash==='#typography'){
      $('.chatCanvas .replyToggle[aria-expanded="false"]')?.click()
      $('.subtaskSyncJump').click();await wait()
      $('.subtaskDrawer .replyToggle[aria-expanded="false"]')?.click();await wait()
      const selectors=['.chatCanvas .workNote p','.chatCanvas .mdTable th','.chatCanvas .mdTable td','.subtaskSyncBody p','.subtaskDrawer .workNote p','.subtaskDrawer .isAgent > .mdBody p']
      if(document.querySelectorAll('.subtaskDrawer .isAgent > .mdBody p').length!==2)throw Error('子线程历史或实时回复缺失')
      for(const size of ['sm','lg','md']){
        document.documentElement.dataset.fontSize=size
        const body=getComputedStyle($('.chatCanvas .isAgent > .mdBody p'))
        const emphasis=document.querySelectorAll('.chatCanvas .isAgent > .mdBody .mdList strong')
        if(body.fontWeight!=='400'||emphasis.length!==4||[...emphasis].some(el=>getComputedStyle(el.firstElementChild||el).fontWeight!=='700'))throw Error('正文与强调文字的字重异常')
        const px={sm:13,md:14,lg:15}[size]
        if(parseFloat(body.fontSize)!==px || Math.abs(parseFloat(body.lineHeight)-px*1.625)>.01)throw Error('回复字号或行高异常 '+size+' '+body.fontSize+' / '+body.lineHeight)
        const matches=el=>['fontSize','lineHeight','fontFamily','letterSpacing'].every(key=>getComputedStyle(el)[key]===body[key])
        const bad=selectors.filter(s=>!$(s)||![...document.querySelectorAll(s)].every(matches))
        if(bad.length)throw Error(size+' 回复排版不一致 '+bad.join(', '))
      }
      return
    }
    if(location.hash==='#searchReply'){
      $('.chatCanvas .replyToggle').click();await wait()
      $('.workSteps summary').click();await wait()
      const reply=$('.chatCanvas .isAgent')
      const rows=reply.querySelectorAll('.workStep')
      const body=reply.querySelector(':scope > .mdBody').getBoundingClientRect()
      if(body.width!==728 || Math.abs(body.left-reply.getBoundingClientRect().left-4)>0.5)throw Error('正文未按 46rem 内容栏对齐')
      if(reply.querySelector('.replyTime').textContent!=='工作了 1 分 58 秒'||!reply.querySelector('.workHeading').textContent.includes('已搜索 3 次'))throw Error('搜索耗时或完成状态丢失')
      if(rows.length!==3||rows[0].querySelector('span').textContent!=='"fxtransit" us nova'||!rows[0].querySelector('.workIcon'))throw Error('网页搜索明细格式不正确')
      if(reply.querySelectorAll('h3').length!==1||reply.querySelectorAll('.mdList strong').length!==2)throw Error('普通文本被自动加粗或 Markdown 标记丢失')
      await document.fonts.ready
      if(![...document.fonts].some(f=>f.family.includes('Orvix Inter')&&f.status==='loaded'))throw Error('对话字体未加载')
      if(reply.scrollWidth>reply.clientWidth+1)throw Error('执行过程横向溢出')
      return
    }
    if(location.hash==='#chat')return
    if(location.hash.startsWith('#remoteSettings')){
      await click('手机控制')
      await wait()
      const board=reachable('.remoteBoard')
      if(location.hash==='#remoteSettingsQR'||location.hash==='#remoteSettingsDark'){
        if(board.querySelectorAll('.remoteRouteCard').length<3)throw Error('未展示局域网、Tailscale 与手动地址选项')
        await click('开启并生成二维码')
        await wait()
        const qr=board.querySelector('.remoteQrFrame img')
        if(!qr)throw Error('一键开启未直接生成二维码')
        await qr.decode()
        qr.scrollIntoView({block:'center'})
        const link=board.querySelector('input[readonly]')
        if(link.offsetHeight>48||link.offsetWidth<150)throw Error('邀请链接输入框尺寸异常 '+link.offsetWidth+'×'+link.offsetHeight)
        if(!qr.naturalWidth||board.scrollWidth>board.clientWidth+1||!link.value.endsWith('#invite=demo-test-invitation'))throw Error('配对二维码或邀请链接异常')
        if(!board.textContent.includes('3A:91:F0:88'))throw Error('局域网自签证书指纹未展示')
        return
      }
      if(location.hash==='#remoteSettingsTransfer'){
        await click('核对一致，授权')
        await click('主屏幕配对')
        if(!board.textContent.includes('12345678')||board.scrollWidth>board.clientWidth+1)throw Error('切换配对码显示异常')
        await click('取消配对')
        if(!board.textContent.includes('已配对一台手机设备'))throw Error('取消后丢失原授权')
        await click('主屏幕配对')
        return
      }
      if(!board.textContent.includes('192837')||board.scrollWidth>board.clientWidth+1)throw Error('远程授权信息异常或横向溢出')
      return
    }
    if(location.hash.startsWith('#settings')){
      await click('设置')
      await find()
      const search=reachable('.settingsSearch input')
      if(document.activeElement!==search)throw Error('未聚焦设置查找')
      input(search,'不存在的选项');await wait()
      await click('清除筛选')
      input(search,'启动时显示');await wait()
      $('.settingsBody .segTabs button:last-child').click();await wait()
      if(!$('.settingsPending'))throw Error('未显示未保存设置')
      await click('撤销本页修改')
      if($('.settingsPending'))throw Error('撤销设置失败')
      input(search,'');await wait()
      reachable('[aria-label="关闭设置"]')
      const nav=$('.globalSettingsLayout .settingsNav')
      if(nav.scrollWidth>nav.clientWidth+1)throw Error('设置分类被截断')
      if($('.globalSettingsLayout').scrollWidth>$('.globalSettingsLayout').clientWidth+1)throw Error('设置横向溢出')
      return
    }
    if(location.hash.startsWith('#hub')){
      await click('Agent 管理')
      const add=reachable('.railAddSelect')
      add.value='Codex';add.dispatchEvent(new Event('change',{bubbles:true}));await wait()
      reachable('[aria-label="关闭 Agent 管理"]')
      if(!$('.hubDetailBody').textContent.includes('登录官方账号')||sends.length)throw Error('未打开账号添加方式')
      for(const sel of ['.hubLayout','.hubDetailBody'])if($(sel).scrollWidth>$(sel).clientWidth+1)throw Error(sel+' 横向溢出')
      return
    }
    if(location.hash.startsWith('#automation')){
      await click('自动化任务')
      if(!$('.autoRow:last-child .planSecondary').disabled)throw Error('已移除项目仍允许执行')
      await click('编辑')
      input($('.automationBoard textarea'),'检'.repeat(5400));await wait()
      if(!$('.autoLimit') || !$('.planEditor .planPrimary').disabled)throw Error('未提示超长输入')
      input($('.automationBoard textarea'),'检查服务启动和日志');await wait()
      await click('返回对话');await click('自动化任务')
      if($('.automationBoard textarea').value!=='检查服务启动和日志')throw Error('切换后丢失草稿')
      if($('.planBody').scrollWidth>$('.planBody').clientWidth+1)throw Error('表单溢出')
      if(location.hash==='#automationSmall')return
      await click('保存修改')
      await find()
      input($('.planTools input'),'Orvix 启动');await wait()
      if(document.querySelectorAll('.autoRow').length!==1 || sends.length)throw Error('自动化检索或提交异常')
      input($('.planTools input'),'');await wait()
      return
    }
    async function find(){document.dispatchEvent(new KeyboardEvent('keydown',{key:'f',ctrlKey:true,bubbles:true,cancelable:true}));await wait()}
    if(location.hash.startsWith('#htmlDemo')){
      await click('打开完整交互演示')
      const frame=reachable('.demoPane iframe')
      const url=new URL(frame.src)
      if(url.searchParams.get('session')!=='1'||url.searchParams.get('path')!=='D:/repo/build/demo.html'||frame.getAttribute('sandbox')!=='allow-scripts')throw Error('演示路径或隔离异常')
      await click('重新加载演示')
      if(frame.isConnected)throw Error('重新加载没有重建预览')
      await click('关闭交互预览')
      if($('.demoPane'))throw Error('演示未关闭')
      await click('打开完整交互演示')
      const preview=reachable('.demoPane iframe')
      preview.srcdoc='<meta charset="utf-8"><style>body{font:15px system-ui;padding:24px;color:#242635}button{border:none;border-radius:8px;background:#2463eb;color:white;padding:10px 18px}</style><h2>交互原型</h2><button>试一试</button><script>document.querySelector("button").onclick=e=>e.target.textContent="已完成";document.querySelector("button").click();parent.postMessage("demo-ok","*")<'+'/script>'
      await new Promise((resolve,reject)=>{
        const timer=setTimeout(()=>reject(Error('演示脚本未运行')),2000)
        window.addEventListener('message',e=>{if(e.source===preview.contentWindow&&e.origin==='null'&&e.data==='demo-ok'){clearTimeout(timer);resolve()}})
      })
      return
    }
    if(location.hash==='#fileLine'){
      $('.chatCanvas [data-file-line="42"]').click();await wait();await wait()
      reachable('.filePreviewModal .targetLine[data-line="42"]')
      return
    }
    if(location.hash.startsWith('#historyFind')){
      await find()
      input($('.chatSearchBar input'),'早期记录');await wait();await wait()
      if($('.chatSearchCount')?.textContent.trim()!=='1 / 1')throw Error('长对话搜索遗漏首屏以外的消息')
      reachable('.chatCanvas .highlightJump')
      reachable('[aria-label="关闭查找"]')
      const jump=$('.chatSearchBar').querySelectorAll('button.textBtn')
      if(Math.abs(jump[0].offsetTop-jump[1].offsetTop)>2)throw Error('查找跳转按钮换行分离')
      return
    }
    if(location.hash.startsWith('#services')){
      const Projects=[{ID:'p',Name:'Orvix',Group:'工作台'},{ID:'q',Name:'订单中心',Group:'业务服务'}]
      window.receiveWorkspace({Chats,State:{Projects},Selected:1})
      const live={pid:2,cpu:1.3,memory:96,seconds:154,healthStatus:'healthy'}
      const Tasks={p:[
        {ID:'ui',Name:'前端开发',Service:true,Command:'npm run dev',Info:{...live,ports:[5173]}},
        {ID:'test',Name:'单元测试',Command:'npm test',Info:{status:'stopped'}}],
        q:[{ID:'api',Name:'订单接口',Service:true,Command:'go run .',Info:{...live,ports:[8080],healthStatus:'unhealthy',healthDetail:'HTTP 503 异常'}},
        {ID:'job',Name:'事件队列',Service:true,Info:{pid:0,status:'failed',phase:'restarting',restartAt:Date.now()+7000}}]}
      window.receiveDesktop({Tasks})
      await wait()
      $('.sideQuickNav .navItem:last-child').click();await wait()
      reachable('[aria-label="查找服务"]')
      await find()
      if(document.activeElement!==$('.serviceFind input'))throw Error('快捷键未聚焦服务搜索')
      input(document.activeElement,'Orvix npm 5173');await wait()
      if(!$('.spcCmdLine') || document.querySelectorAll('.spcRow').length!==1)throw Error('服务检索错误')
      document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}));await wait()
      if($('.serviceFind')||!$('.servicesPage'))throw Error('退出查找关闭了服务总览')
      await click('表格')
      if(!$('.svcTable')?.textContent.includes('取消重启'))throw Error('表格缺少取消重启')
      if(!$('.liveTask [data-health="unhealthy"]'))throw Error('侧栏未反映健康检查异常')
      if(location.hash!=='#servicesTable')await click('卡片')
      if(location.hash==='#servicesFind'){await find();input(document.activeElement,'订单');await wait()}
      for(const sel of ['.servicesPage','.serviceToolbar','.servicesBody']){
        if($(sel).scrollWidth>$(sel).clientWidth+1)throw Error(sel+' 横向溢出')
      }
      return
    }
    const box=$('.composerInput')
    // 校验实际命中元素，避免脚本 click 穿透窗口按钮或停靠面板。
    function reachable(selector){
      const el=$(selector),r=el?.getBoundingClientRect()
      if(!r?.width||!r.height)throw Error(selector+' 不可见')
      const hit=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2)
      if(!el.contains(hit))throw Error(selector+' 被遮挡 '+(hit?.closest('button')?.getAttribute('aria-label')||hit?.className))
      return el
    }
    if(location.hash.startsWith('#fullAccess')){
      const model=reachable('.modelTrigger')
      const key=key=>document.activeElement.dispatchEvent(new KeyboardEvent('keydown',{key,bubbles:true,cancelable:true}))
      model.click();await wait()
      reachable('.permissionTrigger').click();await wait()
      if(!document.activeElement.matches('.permissionOptionRow.active'))throw Error('未聚焦当前权限')
      key('Escape');await wait()
      if(document.activeElement!==model)throw Error('权限菜单关闭后焦点未回到模型按钮')
      model.click();await wait()
      reachable('.permissionTrigger').click();await wait()
      if(!document.activeElement.matches('.permissionOptionRow.active'))throw Error('重新打开未恢复权限焦点')
      key('ArrowUp')
      if(document.activeElement!==$('.permissionOptionRow'))throw Error('未从审核移到只读')
      key('ArrowUp')
      if(!document.activeElement.matches('.permissionOptionRow.full'))throw Error('方向键未循环到完全访问')
      document.activeElement.click();await wait()
      if(model.querySelector('.fullAccessShield, .chevIcon')||model.textContent.includes('完全访问')||!model.title.includes('完全访问'))throw Error('完全访问标识错误')
      const row=reachable('.permissionTrigger')
      if(!row.textContent.includes('完全访问')||row.offsetHeight>48)throw Error('菜单权限行显示异常')
      if(location.hash!=='#fullAccessMenu'){
        key('Escape');await wait()
        if(document.activeElement!==model)throw Error('模型菜单关闭后焦点未回到模型按钮')
      }
      return
    }
    if(location.hash.startsWith('#splitPicker')){
      await dragSession(1)
      reachable('.deskSplit>.chatMain .modelTrigger').click();await wait()
      if($('.modelPicker').getBoundingClientRect().top<$('.windowButtons').getBoundingClientRect().bottom)throw Error('模型菜单侵入窗口按钮区域')
      reachable('.pickerRefreshBtn')
      reachable('.modelOption')
      reachable('.permissionTrigger')
      return
    }
    if(location.hash==='#shortTerminal'){
      await click('切换输出面板')
      await click('终端')
      input(box,'第一行\\n第二行\\n第三行\\n第四行');await wait()
      await Promise.all(box.getAnimations().map(a=>a.finished))
      if($('.composerCard').getBoundingClientRect().bottom>$('.dockPanel').getBoundingClientRect().top)throw Error('终端遮挡输入栏')
      for(const selector of ['.sendBtn','.modelTrigger','[aria-label="添加附件"]','.shellBar input'])reachable(selector)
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
      for(const name of ['收起文件栏','项目文件，刷新目录','筛选文件名'])reachable('[aria-label="'+name+'"]')
      const before=fileLists
      await click('项目文件，刷新目录')
      if(fileLists!==before+1||drawer.querySelectorAll('.fileDrawerActions > button').length!==2)throw Error('文件栏标题刷新异常')
      if(location.hash==='#fileDrawerTall'){
        await click('收起文件栏')
        if(fileLists!==before+1||(!drawer.classList.contains('drawerRight-leave-active')&&drawer.isConnected))throw Error('关闭文件栏异常')
        return
      }
      reachable('.fileTreeRow')
      reachable('.sendBtn')
      return
    }
    if(location.hash==='#snip'||location.hash==='#snipNew'){
      const png=sample.toDataURL().split(',')[1]
      input(box,'保留原草稿')
      await click('需求管理')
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
    if(!promptReads.includes('p'))throw Error('初始化未查询项目暂存')
    if($('button[aria-label="暂存草稿"]'))throw Error('无暂存时仍显示按钮')
    input(box,'保留这段需求');await wait()
    box.dispatchEvent(new KeyboardEvent('keydown',{key:'s',ctrlKey:true,bubbles:true,cancelable:true}));await wait()
    if(box.value)throw Error('未暂存')
    if(!$('button[aria-label="暂存草稿"]'))throw Error('有暂存时未显示按钮')
    await click('暂存草稿')
    if(location.hash==='#stash')return
    $('.deskList .deskRow').click();await wait()
    if(box.value!=='保留这段需求')throw Error('恢复失败')
    $('button[aria-label="暂存草稿"]').dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true}));await wait()
    $('.deskDangerBtn').click();await wait()
    if($('button[aria-label="暂存草稿"]'))throw Error('删除最后一条暂存后未隐藏按钮')
    await click('关闭面板')
    if(box.value!=='保留这段需求')throw Error('删除暂存影响了当前草稿')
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
    for(const selector of ['.modelTrigger','[aria-label="添加附件"]','.chatCanvas']){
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
      pane.querySelector('.modelTrigger').click();await wait()
      if(!pane.querySelector('.permissionTrigger').textContent.includes('审核'))throw Error('既有会话未恢复权限')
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
      const model=$('.deskSides .modelTrigger')
      model.click();await wait()
      const trigger=$('.deskSides .permissionTrigger')
      if(!trigger.textContent.includes('只读'))throw Error('未保存权限时应保持只读')
      trigger.click();await wait()
      const review=[...document.querySelectorAll('.deskSides .permissionOptionRow')].find(row=>row.textContent.includes('审核'))
      review.click();await wait()
      if(!model.title.includes('审核'))throw Error('副屏权限未应用')
      if(!$('.deskSides .permissionTrigger').textContent.includes('审核'))throw Error('副屏权限未返回主菜单')
      $('.deskSides .permissionTrigger').click();await wait()
      if(!$('.deskSides .pickerPermView'))throw Error('副屏权限菜单不可用')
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
    ['remoteSettingsTransfer','900,720'],['remoteSettingsQR','900,720'],['remoteSettingsDark','560,640'],['remoteSettings','900,720'],['remoteSettingsSmall','560,640'],['settingsSmall','560,610'],['settings','1120,795'],['hubSmall','560,610'],['hub','1120,795'],['historyFindSmall','540,600'],
    ['automation','1110,740'],['automationSmall','540,650'],
    ['htmlDemo','1280,760'],['htmlDemoSmall','540,640'],
    ['services','1210,790'],['servicesFind','590,690'],['servicesTable','1120,720'],['fileLine','1050,730'],['historyFind','1120,720'],
    ['sentImages','710,710'],
    ['childrenSingle','1280,760'],['childrenIdle','1440,820'],['childrenList','1440,820'],['children','1440,820'],['childrenSmall','570,660'],['typography','1360,840'],['searchReply','1200,920'],
    ['fullAccess','900,690'],['fullAccessMenu','570,620'],
    ['splitPicker','640,540'],['splitPickerWide','720,540'],['shortTerminal','640,480'],['fileDrawer','640,480'],['fileDrawerTall','680,720'],['fileDrawerWide','1320,800'],
    ['snip','1180,800'],['snipNew','760,740'],['replyImage','1280,840'],['replySmall','570,700'],['replyPane','1360,850'],['gallery','1280,840'],['gallerySmall','570,700'],['gallerySave','1060,760'],['paste','1060,760'],['paneSend','1440,900'],['permission','1240,820'],['models','1440,900'],['fourNarrow','720,800'],['four','1440,920'],['drag','1120,760'],['dragNarrow','720,800'],['mention','960,760'],['split','1440,900'],['chat','1150,810'],['markup','1280,840'],['small','610,760'],['narrow','720,800'],['quote','1060,760'],['stash','1060,760']]){
    if(process.env.ORVIX_DESK_CASES&&!process.env.ORVIX_DESK_CASES.split(',').includes(name))continue
    const shot=path.join(dir,name+'.png')
    // 私有管道等待真实图片解码与编码，不依赖浏览器虚拟时钟。
    const child=spawn(exe,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--disable-sync','--remote-debugging-pipe',...(['markup','servicesFind','automationSmall','hubSmall','settingsSmall','remoteSettingsDark'].includes(name)?['--force-dark-mode']:[]),'--user-data-dir='+path.join(dir,'profile-'+name),'about:blank'],{windowsHide:true,stdio:['ignore','ignore','ignore','pipe','pipe']})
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
      if(['split','children','childrenSmall'].includes(name)&&status==='CHECK_OK'){
        // 从分隔条边缘按下，验证首帧跟手、连续移动和松手后的定位。
        const grip=async()=> (await request('Runtime.evaluate',{expression:"document.querySelector('.deskGrip').getBoundingClientRect().left"})).result.value
        const start=await grip()
        const mouse=(type,dx)=>request('Input.dispatchMouseEvent',{type,x:start+1+dx,y:300,button:'left',buttons:type==='mouseReleased'?0:1,clickCount:1})
        await mouse('mousePressed',0)
        for(const dx of (name==='childrenSmall'?[2,24,12,0]:[2,36,-42,0])){
          await mouse('mouseMoved',dx)
          await request('Runtime.evaluate',{expression:'new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(()=>r(0))))',awaitPromise:true})
          const moved=(await grip())-start
          console.log({dx,moved})
          assert.ok(Math.abs(moved-dx)<1.1,`鼠标移动 ${dx}px，分隔条移动 ${moved}px`)
        }
        await mouse('mouseReleased',0)
        await mouse('mouseMoved',30)
        assert.ok(Math.abs(await grip()-start)<1.1)
        if(name!=='split'){
          await mouse('mousePressed',0);await mouse('mouseMoved',20);await mouse('mouseReleased',20)
          await request('Runtime.evaluate',{expression:"document.querySelector('.deskGrip').dispatchEvent(new MouseEvent('dblclick',{bubbles:true}))"})
          assert.ok(Math.abs(await grip()-start)<1.1,'双击未恢复子代理分屏宽度')
        }
      }
      fs.writeFileSync(shot,Buffer.from((await request('Page.captureScreenshot')).data,'base64'))
      if(name==='chat'&&status==='CHECK_OK'){
        const evaluate=async expression=>(await request('Runtime.evaluate',{expression,returnByValue:true})).result.value
        const [x,y]=await evaluate("(()=>{const r=document.querySelector('.sessionItem.active .sessionRow').getBoundingClientRect();return [r.x+12,r.y+r.height/2]})()")
        for(const type of ['mouseMoved','mousePressed','mouseReleased']){
          await request('Input.dispatchMouseEvent',{type,x,y,button:'left',clickCount:1})
        }
        await request('Input.dispatchMouseEvent',{type:'mouseMoved',x:400,y:300})
        const visible="document.querySelector('.sessionItem.active .sessionActions').checkVisibility({opacityProperty:true})"
        assert.equal(await evaluate(visible),false,'鼠标移开后操作按钮仍挤占会话标题')
        for(const type of ['keyDown','keyUp'])await request('Input.dispatchKeyEvent',{type,key:'Tab',code:'Tab',windowsVirtualKeyCode:9})
        assert.equal(await evaluate(visible+" && document.activeElement.matches('.sessionActions button')"),true,'Tab 未显示并聚焦会话操作')
      }
      console.log(shot)
      assert.equal(status,'CHECK_OK')
    }finally{sessionId=undefined;await request('Browser.close').catch(()=>child.kill())}
    assert.ok(fs.statSync(shot).size>1000)
  }
})
