const {test}=require('node:test')
const assert=require('node:assert/strict')
const {execFileSync}=require('node:child_process')
const fs=require('node:fs')
const os=require('node:os')
const path=require('node:path')
const {pathToFileURL}=require('node:url')

test('手机工作台筛选、草稿隔离、新建、停止和配对',()=>{
  const browser=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(dir=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(dir,p))).find(p=>fs.existsSync(p))
  assert.ok(browser,'未找到 Chrome 或 Edge')
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-mobile-'))
  execFileSync(process.execPath,[path.join(__dirname,'build.cjs'),'--demo'])
  const demo=fs.readFileSync(path.join(__dirname,'../../build/Orvix-Mobile.html'),'utf8')
  const preview=path.join(dir,'preview.html')
  const checks=async()=>{
    const el=selector=>document.querySelector(selector)
    const click=async selector=>{if(!el(selector))throw Error('缺少按钮 '+selector);el(selector).click();await Promise.resolve()}
    const input=async(selector,text)=>{
      const field=el(selector)
      field.value=text
      field.dispatchEvent(new Event('input',{bubbles:true}))
      await Promise.resolve()
    }
    const check=(value,step)=>{if(!value)throw Error(step)}
    check(!el('.feature, .summary, .foot, nav'),'首页出现多余内容')
    await click('.search')
    const filters=el('nav')
    filters.style.width='320px'
    check(filters.scrollWidth<=filters.clientWidth,'窄屏筛选项未完整显示')
    filters.style.width=''
    await click('.m-filter-chip:nth-child(2)')
    check(document.querySelectorAll('.m-session-card').length===2,'运行中筛选')
    await input('input','不存在')
    await click('.m-empty button')
    await click('.search')
    await click('.m-session-card')
    await input('textarea','保留追问')
    await click('.m-back-btn')
    await click('.m-title-row button')
    check(!el('textarea').value,'草稿串到新会话')
    await input('textarea','新任务')
    await click('.model-trigger')
    check(el('.model-choice[aria-current=true]').dataset.modelId==='codex','新任务未选择默认模型')
    await input('.model-search input','工作账号')
    check(document.querySelectorAll('.model-choice').length===2,'跨供应商搜索账号')
    await click('[data-model-id=work]')
    await click('[data-effort=xhigh]')
    await click('[data-write=true]')
    await click('[data-group="Claude Code"]')
    await click('[data-model-id=opus]')
    await click('[data-effort=max]')
    await click('[data-model-id=opus] + .model-star')
    await click('[data-group="收藏"]')
    check(el('[data-model-id=opus][aria-current=true]'),'收藏或选择状态丢失')
    await click('[data-group="Antigravity"]')
    await click('[data-model-id=neon]')
    await click('[data-effort=xhigh]')
    await click('[data-group="Codex"]')
    await click('[data-model-id=work]')
    check(el('[data-effort=xhigh]').getAttribute('aria-checked')==='true','没有记住账号的推理强度')
    await click('.model-close')
    check(el('textarea').value==='新任务'&&el('.model-trigger').textContent.includes('超高'),'切换丢失草稿或强度')
    await click('.m-form-footer button')
    await click('.model-trigger')
    check(el('[data-model-id=work][aria-current=true]')&&el('[data-write=true]').disabled&&el('[data-write=true]').getAttribute('aria-checked')==='true','续聊必须继承模型和权限')
    await click('.model-close')
    window.confirm=()=>true
    await click('.m-stop-pill')
    check(!el('.m-stop-pill'),'停止失败')
    await click('.m-back-btn')
    await click('.m-title-row button')
    await click('.model-trigger')
    check(el('[data-model-id=work][aria-current=true]')&&el('[data-write=false]').getAttribute('aria-checked')==='true','新任务应记住模型，不能沿用写入权限')
    await click('.model-close')
    await click('.m-back-btn')
    await click('.m-session-card.waiting')
    check(el('textarea').value==='保留追问','原会话草稿丢失')
    await click('.m-composer-btn')
    check(el('.m-stop-pill'),'追问未发送')
    await click('.m-back-btn')
    await click('.m-session-card:nth-child(3)')
    await click('.changes-link')
    check(el('.patches pre')?.textContent.includes('append'),'无法预览变更')
    await click('.m-back-btn')
    await click('.m-host-trigger')
    await click('.m-btn-danger-ghost')
    await input('#m-pair-invite','demo')
    await click('.m-btn-block')
    check(el('.m-session-card'),'演示配对失败')
    document.title='MOBILE_OK'
  }
  fs.writeFileSync(preview,demo.replace('</body>',()=>'<script>('+checks+')().catch(e=>document.title=String(e))</script></body>'))
  const html=execFileSync(browser,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--user-data-dir='+path.join(dir,'profile'),'--dump-dom',pathToFileURL(preview).href],{windowsHide:true,encoding:'utf8',timeout:30000,stdio:['ignore','pipe','pipe']})
  assert.equal(html.match(/<title>(.*?)<\/title>/)?.[1],'MOBILE_OK')
})

test('正式手机入口按主机授权发送模型选择，模型下线时保留草稿',()=>{
  const browser=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(root=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(root,p))).find(p=>fs.existsSync(p))
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-pick-'))
  execFileSync(process.execPath,[path.join(__dirname,'build.cjs')])
  const app=path.join(dir,'mobile.js')
  fs.copyFileSync(path.join(__dirname,'../assets/mobile.js'),app)
  const mock=()=>{
    window.catalog={default:'a',models:['a','b'].map(id=>({id,agent:'Codex',name:id,account:'测试',efforts:['low','high'],default:'low'}))}
    window.fetch=async(url,init)=>{
      if(url.endsWith('bootstrap'))return {ok:true,status:200,json:async()=>({canWrite:true,images:true,allowWrite:false,host:'PC',project:'测试',catalog:structuredClone(window.catalog),csrf:'test'})}
      if(url.endsWith('commands')){
        window.sent=JSON.parse(init.body)
        return {ok:false,status:400,json:async()=>({error:'模型已停用'})}
      }
      throw Error('意外请求 '+url)
    }
    window.EventSource=class{
      addEventListener(name,cb){if(name==='snapshot')queueMicrotask(()=>cb({data:'[]'}))}
      close(){}
    }
  }
  const check=async()=>{
    const el=s=>document.querySelector(s)
    const tick=async()=>{for(let i=0;i<25;i++)await Promise.resolve()}
    const click=async s=>{if(!el(s))throw Error(s+' '+document.body.innerText.slice(0,100));el(s).click();await tick()}
    await tick()
    await click('.m-title-row button')
    if(!el('.photo-add')||!el('input[type=file][multiple]'))throw Error('缺少图片入口')
    const photo=document.createElement('canvas')
    photo.width=photo.height=20
    const bytes=Uint8Array.from(atob(photo.toDataURL().split(',')[1]),c=>c.charCodeAt(0))
    const dt=new DataTransfer()
    dt.items.add(new File([bytes],'截图.png',{type:'image/png'}))
    el('textarea').dispatchEvent(new ClipboardEvent('paste',{clipboardData:dt,bubbles:true,cancelable:true}))
    for(let i=0;i<100&&!el('.photo-item');i++)await new Promise(resolve=>setTimeout(resolve,10))
    if(!el('.photo-item')||el('.m-form-footer button').disabled)throw Error('粘贴图片后无法单独发送')
    await click('.photo-item button')
    await click('.photo-preview button')
    el('textarea').value='保留此草稿'
    el('textarea').dispatchEvent(new Event('input',{bubbles:true}))
    await click('.model-trigger')
    if(!el('[data-write=true]').disabled)throw Error('越权写入')
    await click('[data-model-id=b]')
    await click('[data-effort=high]')
    await click('.model-close')
    await click('.m-form-footer button')
    if(!window.sent?.images?.[0]?.startsWith('data:image/png;base64,')||!el('.photo-item'))throw Error('图片发送或失败保留异常')
    await click('.photo-remove')
    if(el('.photo-item'))throw Error('未移除图片')
    const choice=window.sent?.selection
    if(choice?.id!=='b'||choice.effort!=='high'||choice.write!==false)throw Error('请求与选择不一致')
    window.catalog.models.pop()
    await click('.model-trigger')
    await click('.model-refresh')
    await click('.model-close')
    if(!el('.model-error')||!el('.m-form-footer button').disabled||el('textarea').value!=='保留此草稿')throw Error('失效模型未拦截或草稿丢失')
    await click('.model-trigger')
    await click('[data-model-id=a]')
    await click('.model-close')
    if(el('.m-form-footer button').disabled)throw Error('重选后没有恢复发送')
    document.title='PICK_OK'
  }
  const preview=path.join(dir,'pick.html')
  fs.writeFileSync(preview,'<!doctype html><meta charset="utf-8"><div id="app"></div><script>('+mock+')()</script><script src="mobile.js"></script><script>window.addEventListener("pageshow",()=>('+check+')().catch(e=>document.title=String(e)))</script>')
  const html=execFileSync(browser,['--headless=new','--virtual-time-budget=5000','--disable-gpu','--no-first-run','--disable-background-networking','--user-data-dir='+path.join(dir,'profile'),'--dump-dom',pathToFileURL(preview).href],{windowsHide:true,encoding:'utf8',timeout:30000,stdio:['ignore','pipe','pipe']})
  assert.equal(html.match(/<title>(.*?)<\/title>/)?.[1],'PICK_OK')
})

test('手机端多项目切换、持久化恢复、增量重连、单次执行审批与异步隔离',()=>{
  const browser=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(root=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(root,p))).find(p=>fs.existsSync(p))
  assert.ok(browser,'未找到 Chrome 或 Edge')
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-mobile-v2-'))
  execFileSync(process.execPath,[path.join(__dirname,'build.cjs')])
  fs.copyFileSync(path.join(__dirname,'../assets/mobile.js'),path.join(dir,'mobile.js'))
  fs.copyFileSync(path.join(__dirname,'../assets/mobile.css'),path.join(dir,'mobile.css'))
  const mock=()=>{
    const projectList=[{id:'p1',name:'Orvix'},{id:'p2',name:'Storefront'}]
    const catalogs={
      p1:{default:'m1',models:[{id:'m1',agent:'Codex',name:'GPT-5.5',account:'主账号',efforts:['low','high'],default:'high'}]},
      p2:{default:'m2',models:[{id:'m2',agent:'Claude Code',name:'Sonnet',account:'工作',efforts:['medium','high'],default:'medium'}]},
    }
    const baseSessions={
      p1:[
        {id:'10',title:'执行命令审批测试',project:'Orvix',status:'待回复',summary:'等待审批',time:'14:30',version:'v10',canControl:true,writes:true,approvalId:'ap-1',approval:'执行命令：go test ./...',questions:[],hasChanges:true,messages:[{role:'user',text:'跑一下单测',time:'14:29'}],selection:{id:'m1',effort:'high',write:true}},
        {id:'11',title:'普通问答会话',project:'Orvix',status:'待回复',summary:'等待回答',time:'14:20',version:'v11',canControl:true,writes:false,approvalId:'q-1',approval:'等待回答',questions:['是否保留旧配置？'],messages:[{role:'user',text:'更新配置',time:'14:19'}],selection:{id:'m1',effort:'high',write:false}},
      ],
      p2:[
        {id:'20',title:'商店结算优化',project:'Storefront',status:'已完成',summary:'已完成优化',time:'13:10',version:'v20',canControl:true,writes:false,hasChanges:false,messages:[{role:'user',text:'优化结算',time:'13:00'},{role:'assistant',text:'已完成优化',time:'13:10'}],selection:{id:'m2',effort:'medium',write:false}},
      ],
    }
    window.__log={fetches:[],streams:[],commands:[]}
    window.__pendingSlowChanges=null
    window.__sources=[]
    window.EventSource=class MockES{
      constructor(url){
        this.url=url
        this.listeners={}
        this.closed=false
        window.__log.streams.push(url)
        window.__sources.push(this)
        const u=new URL(url,'https://mock.local')
        const proj=u.searchParams.get('project')||'p1'
        const sess=u.searchParams.get('session')||''
        const cur=u.searchParams.get('cursor')||''
        queueMicrotask(()=>{
          if(this.closed)return
          if(cur){
            this.emit('delta',{
              remove:[],
              upsert:[{...baseSessions[proj][0],status:'运行中',approvalId:'',approval:'',summary:'继续执行中',messages:[...baseSessions[proj][0].messages,{role:'assistant',text:'增量重连恢复的输出',time:'14:35'}]}],
              order:baseSessions[proj].map(s=>s.id)
            },String(Number(cur)+1))
          }else{
            const rows=structuredClone(baseSessions[proj])
            this.emit('snapshot',rows,proj==='p1'?(sess?'20':'10'):'30')
          }
        })
      }
      addEventListener(name,cb){(this.listeners[name]??=[]).push(cb)}
      emit(name,data,lastEventId=''){
        if(this.closed)return
        for(const cb of this.listeners[name]||[])cb({data:JSON.stringify(data),lastEventId})
      }
      triggerError(){if(!this.closed)this.onerror?.()}
      close(){this.closed=true}
    }
    window.fetch=async(url,init)=>{
      window.__log.fetches.push(url)
      const u=new URL(url,'https://mock.local')
      const proj=u.searchParams.get('project')||'p1'
      if(u.pathname==='/remote/v1/bootstrap'){
        if(u.searchParams.get('project')==='revoked'){
          return {ok:false,status:403,json:async()=>({error:'未授权'})}
        }
        return {ok:true,status:200,json:async()=>({
          host:'DeskPC',project:proj==='p2'?'Storefront':'Orvix',projectId:proj,projects:projectList,
          csrf:'csrf-tok',canWrite:true,allowWrite:true,respond:true,approve:true,changes:true,
          services:proj==='p1',logs:proj==='p1',pushKey:'BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U',subscribed:false,
          catalog:structuredClone(catalogs[proj])
        })}
      }
      if(u.pathname==='/remote/v1/commands'){
        const body=JSON.parse(init.body)
        window.__log.commands.push({url,body})
        return {ok:true,status:200,json:async()=>({id:body.id||'10'})}
      }
      if(u.pathname==='/remote/v1/changes'){
        if(window.__holdChanges){
          return await new Promise(resolve=>{window.__pendingSlowChanges=()=>resolve({ok:true,status:200,json:async()=>[{path:'stale-p1.ts',patch:'+stale'}]})})
        }
        return {ok:true,status:200,json:async()=>[{path:'remote.go',patch:'@@ -1 +1 @@\n-old\n+new'}]}
      }
      if(u.pathname==='/remote/v1/services'){
        return {ok:true,status:200,json:async()=>[{id:'svc1',name:'首选服务',running:true,status:'运行中'}]}
      }
      throw Error('意外请求 '+url)
    }
  }
  const check=async()=>{
    const el=s=>document.querySelector(s)
    const tick=async()=>{for(let i=0;i<30;i++)await Promise.resolve()}
    const click=async s=>{if(!el(s))throw Error('缺少元素 '+s+' | '+document.body.innerText.slice(0,120));el(s).click();await tick()}
    await tick()
    // 1. 验证多项目切换条出现且请求带 ?project=p1
    if(document.querySelectorAll('.m-project-chip').length!==2)throw Error('未显示多项目切换条')
    if(window.__log.streams[0]!=='/remote/v1/events?project=p1')throw Error('首连流未带项目参数 '+window.__log.streams[0])

    // 2. 验证列表 delta 事件更新（追加与排序）
    window.__sources.at(-1).emit('delta',{
      remove:[],
      upsert:[{id:'12',title:'增量新增会话',project:'Orvix',status:'运行中',summary:'刚启动',time:'14:33',version:'v12',canControl:true,writes:false,messages:[]}],
      order:['12','10','11']
    },'11')
    await tick()
    if(document.querySelectorAll('.m-session-card').length!==3)throw Error('列表 delta 未更新')

    // 3. 进入执行审批会话：验证单次执行审批卡片（非问答卡片）并点击允许一次、拒绝、查看差异
    await click('.m-session-card.waiting')
    if(window.__log.streams.at(-1)!=='/remote/v1/events?project=p1&session=10')throw Error('切入详情不应携带旧列表 cursor '+window.__log.streams.at(-1))
    if(!el('.approval-card')||!el('.approval-detail')?.textContent.includes('go test'))throw Error('未显示单次执行审批卡')
    if(el('.questions textarea'))throw Error('执行审批误显示问答输入框')
    window.confirm=()=>true
    await click('.m-reject-btn')
    const rej=window.__log.commands.at(-1)
    if(rej.url!=='/remote/v1/commands?project=p1'||rej.body.action!=='reject'||rej.body.approvalId!=='ap-1'||rej.body.version!=='v10'||rej.body.id!=='10')throw Error('拒绝命令参数异常 '+JSON.stringify(rej))
    await click('.m-approve-btn')
    const app=window.__log.commands.at(-1)
    if(app.body.action!=='approve'||app.body.approvalId!=='ap-1'||app.body.id!=='10')throw Error('允许命令参数异常 '+JSON.stringify(app))
    await click('.changes-link')
    if(!el('.patches pre')?.textContent.includes('+new'))throw Error('差异查看失败')
    await click('.changes-link')

    // 4. 模拟断线重连：同项目同会话带 cursor=20，接收 delta 增量恢复正文
    const beforeCount=window.__sources.length
    window.__sources.at(-1).triggerError()
    await new Promise(r=>setTimeout(r,2200))
    await tick()
    if(window.__sources.length<=beforeCount)throw Error('断线未自动重连')
    const reconnectedUrl=window.__log.streams.at(-1)
    if(reconnectedUrl!=='/remote/v1/events?project=p1&session=10&cursor=20')throw Error('增量重连未携带正确 cursor '+reconnectedUrl)
    if(!el('#messages')?.textContent.includes('增量重连恢复的输出'))throw Error('delta 增量消息未合入会话')

    // 5. 触发一个慢速 p1 changes 请求后立刻切到 p2：旧订阅关闭、迟到响应被隔离丢弃、不带 cursor
    window.__holdChanges=true
    const oldStream=window.__sources.at(-1)
    await click('.changes-link')
    await click('.m-back-btn')
    await click('.m-project-chip:nth-child(2)')
    if(!oldStream.closed)throw Error('切换项目未关闭旧 SSE 订阅')
    window.__pendingSlowChanges?.()
    await tick()
    if(window.__log.streams.at(-1)!=='/remote/v1/events?project=p2')throw Error('切换项目流 URL 异常 '+window.__log.streams.at(-1))
    if(localStorage.getItem('orvix.mobile.project')!=='p2')throw Error('未持久化已选项目')
    if(!el('.m-session-card')?.textContent.includes('商店结算优化'))throw Error('切换项目未刷新会话列表')
    if(el('.patches'))throw Error('旧项目的异步响应污染了新项目')

    // 6. 验证非首选项目 p2 在主机页不暴露首选项目服务，切回 p1 可见服务且保留推送按钮
    await click('.m-host-trigger')
    if(el('.group-card summary')?.textContent.includes('项目服务'))throw Error('非首选项目不应展示服务管理')
    const hostSel=el('.host-project-select')
    hostSel.value='p1'
    hostSel.dispatchEvent(new Event('change',{bubbles:true}))
    await tick()
    if(!document.body.innerText.includes('项目服务'))throw Error('首选项目应展示服务管理')
    document.title='MOBILE_V2_OK'
  }
  const preview=path.join(dir,'v2.html')
  fs.writeFileSync(preview,'<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="mobile.css"><div id="app"></div><script>('+mock+')()</script><script src="mobile.js"></script><script>window.addEventListener("pageshow",()=>('+check+')().catch(e=>document.title=String(e)))</script>')
  const html=execFileSync(browser,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--virtual-time-budget=6000','--user-data-dir='+path.join(dir,'profile'),'--dump-dom',pathToFileURL(preview).href],{windowsHide:true,encoding:'utf8',timeout:30000,stdio:['ignore','pipe','pipe']})
  assert.equal(html.match(/<title>(.*?)<\/title>/)?.[1],'MOBILE_V2_OK')
})

test('手机端兼容 Linux 旧协议（无 projects、projectId、approve 与 catalog，无 cursor）',()=>{
  const browser=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(root=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(root,p))).find(p=>fs.existsSync(p))
  assert.ok(browser,'未找到 Chrome 或 Edge')
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-mobile-linux-'))
  execFileSync(process.execPath,[path.join(__dirname,'build.cjs')])
  fs.copyFileSync(path.join(__dirname,'../assets/mobile.js'),path.join(dir,'mobile.js'))
  const mock=()=>{
    window.__urls=[]
    window.__sent=[]
    window.EventSource=class{
      constructor(url){
        window.__urls.push(url)
        this.listeners={}
        queueMicrotask(()=>{
          for(const cb of this.listeners.snapshot||[])cb({data:JSON.stringify([{id:'1',title:'Linux 任务',project:'LegacyLinux',status:'已完成',summary:'OK',time:'10:00',version:'v1',messages:[{role:'assistant',text:'OK',time:'10:00'}]}]),lastEventId:''})
        })
      }
      addEventListener(n,cb){(this.listeners[n]??=[]).push(cb)}
      close(){}
    }
    window.fetch=async(url,init)=>{
      window.__urls.push(url)
      if(url==='/remote/v1/bootstrap')return {ok:true,status:200,json:async()=>({host:'linux-box',project:'LegacyLinux',csrf:'c',canWrite:true,allowWrite:false})}
      if(url==='/remote/v1/commands'){
        window.__sent.push(JSON.parse(init.body))
        return {ok:true,status:200,json:async()=>({id:'2'})}
      }
      throw Error('Linux 旧协议收到意外 URL '+url)
    }
  }
  const check=async()=>{
    const el=s=>document.querySelector(s)
    const tick=async()=>{for(let i=0;i<25;i++)await Promise.resolve()}
    const click=async s=>{if(!el(s))throw Error('缺少 '+s);el(s).click();await tick()}
    await tick()
    if(el('.project-strip'))throw Error('单项目旧协议不应展示项目切换条')
    if(window.__urls.some(u=>u.includes('project=')||u.includes('cursor=')))throw Error('旧协议不应带 project 或 cursor 参数 '+window.__urls.join(','))
    await click('.m-title-row button')
    if(el('.model-trigger'))throw Error('无 catalog 时不应显示模型选择器')
    el('textarea').value='旧协议新建任务'
    el('textarea').dispatchEvent(new Event('input',{bubbles:true}))
    await tick()
    await click('.m-form-footer button')
    if(!window.__sent.length||'selection' in window.__sent[0])throw Error('无 catalog 时不应发送 selection '+JSON.stringify(window.__sent[0]))
    document.title='LINUX_LEGACY_OK'
  }
  const preview=path.join(dir,'linux.html')
  fs.writeFileSync(preview,'<!doctype html><meta charset="utf-8"><div id="app"></div><script>('+mock+')()</script><script src="mobile.js"></script><script>window.addEventListener("pageshow",()=>('+check+')().catch(e=>document.title=String(e)))</script>')
  const html=execFileSync(browser,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--user-data-dir='+path.join(dir,'profile'),'--dump-dom',pathToFileURL(preview).href],{windowsHide:true,encoding:'utf8',timeout:30000,stdio:['ignore','pipe','pipe']})
  assert.equal(html.match(/<title>(.*?)<\/title>/)?.[1],'LINUX_LEGACY_OK')
})

test('手机端恢复本地已选项目、失权回退、乱序 bootstrap 隔离与无法增量补齐回退 snapshot',()=>{
  const browser=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(root=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(root,p))).find(p=>fs.existsSync(p))
  assert.ok(browser,'未找到 Chrome 或 Edge')
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-mobile-iso-'))
  execFileSync(process.execPath,[path.join(__dirname,'build.cjs')])
  fs.copyFileSync(path.join(__dirname,'../assets/mobile.js'),path.join(dir,'mobile.js'))
  const mock=()=>{
    const mode=window.__mode=location.hash
    if(mode==='#restore')localStorage.setItem('orvix.mobile.project','p2')
    if(mode==='#revoked')localStorage.setItem('orvix.mobile.project','gone')
    window.__boots=[]
    window.__streams=[]
    window.__sources=[]
    window.__lateBoot=null
    const projects=[{id:'p1',name:'Orvix'},{id:'p2',name:'Storefront'},{id:'p3',name:'Docs'}]
    window.EventSource=class{
      constructor(url){
        this.url=url;this.listeners={};this.closed=false
        window.__streams.push(url);window.__sources.push(this)
        const u=new URL(url,'https://mock.local')
        const proj=u.searchParams.get('project')||'p1'
        const cur=u.searchParams.get('cursor')||''
        queueMicrotask(()=>{
          if(this.closed)return
          // 模拟服务端无法按 cursor 补齐时下发完整 snapshot
          const title=cur?'全量补齐快照-'+proj:'任务-'+proj
          for(const cb of this.listeners.snapshot||[]){
            cb({data:JSON.stringify([{id:'1',title,project:proj,status:'已完成',summary:'OK',time:'10:00',version:'v1',messages:[]}]),lastEventId:cur?'99':'10'})
          }
        })
      }
      addEventListener(n,cb){(this.listeners[n]??=[]).push(cb)}
      triggerError(){if(!this.closed)this.onerror?.()}
      close(){this.closed=true}
    }
    window.fetch=async url=>{
      window.__boots.push(url)
      const u=new URL(url,'https://mock.local')
      const proj=u.searchParams.get('project')||''
      if(proj==='gone')return {ok:false,status:403,json:async()=>({error:'已取消授权'})}
      if(proj==='p2'&&window.__slowP2){
        return await new Promise(resolve=>{
          window.__lateBoot=()=>resolve({ok:true,status:200,json:async()=>({host:'PC',project:'Storefront',projectId:'p2',projects,csrf:'c',canWrite:true,allowWrite:false})})
        })
      }
      const chosen=proj||'p1'
      const name=projects.find(p=>p.id===chosen)?.name||'Orvix'
      return {ok:true,status:200,json:async()=>({host:'PC',project:name,projectId:chosen,projects,csrf:'c',canWrite:true,allowWrite:false})}
    }
  }
  const check=async()=>{
    const el=s=>document.querySelector(s)
    const tick=async()=>{for(let i=0;i<30;i++)await Promise.resolve()}
    const click=async s=>{if(!el(s))throw Error('缺少 '+s);el(s).click();await tick()}
    await tick()
    if(window.__mode==='#restore'){
      if(window.__boots[0]!=='/remote/v1/bootstrap?project=p2')throw Error('未按本地记录恢复已选项目 '+window.__boots[0])
      if(!el('.m-session-card')?.textContent.includes('任务-p2'))throw Error('恢复项目后未加载对应列表')
      // 模拟断线重连带 cursor=10，服务端回退下发 snapshot
      window.__sources.at(-1).triggerError()
      await new Promise(r=>setTimeout(r,2200))
      await tick()
      if(window.__streams.at(-1)!=='/remote/v1/events?project=p2&cursor=10')throw Error('重连未带 cursor '+window.__streams.at(-1))
      if(!el('.m-session-card')?.textContent.includes('全量补齐快照-p2'))throw Error('服务端回退 snapshot 未覆盖列表')
      // 连续快速切 p1 -> p2(慢) -> p3，p2 迟到响应必须丢弃
      window.__slowP2=true
      await click('.m-project-chip:nth-child(2)') // already p2? switch to p1 first
      await click('.m-project-chip:nth-child(1)')
      el('.m-project-chip:nth-child(2)').click()
      await Promise.resolve()
      await click('.m-project-chip:nth-child(3)')
      window.__lateBoot?.()
      await tick()
      if(localStorage.getItem('orvix.mobile.project')!=='p3'||!el('.m-session-card')?.textContent.includes('任务-p3'))throw Error('迟到的 p2 bootstrap 覆盖了 p3')
      document.title='ISO_RESTORE_OK'
      return
    }
    if(window.__mode==='#revoked'){
      if(window.__boots[0]!=='/remote/v1/bootstrap?project=gone'||window.__boots[1]!=='/remote/v1/bootstrap')throw Error('失权项目未回退默认 bootstrap '+window.__boots.join(','))
      if(localStorage.getItem('orvix.mobile.project')!=='p1'||!el('.m-session-card')?.textContent.includes('任务-p1'))throw Error('回退后未恢复默认首选项目')
      document.title='ISO_REVOKED_OK'
    }
  }
  const preview=path.join(dir,'iso.html')
  fs.writeFileSync(preview,'<!doctype html><meta charset="utf-8"><div id="app"></div><script>('+mock+')()</script><script src="mobile.js"></script><script>window.addEventListener("pageshow",()=>('+check+')().catch(e=>document.title=String(e)))</script>')
  for(const [hash,expected] of [['#restore','ISO_RESTORE_OK'],['#revoked','ISO_REVOKED_OK']]){
    const html=execFileSync(browser,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--virtual-time-budget=6000','--user-data-dir='+path.join(dir,'profile-'+hash.slice(1)),'--dump-dom',pathToFileURL(preview).href+hash],{windowsHide:true,encoding:'utf8',timeout:30000,stdio:['ignore','pipe','pipe']})
    assert.equal(html.match(/<title>(.*?)<\/title>/)?.[1],expected)
  }
})
