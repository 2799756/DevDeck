const {test}=require('node:test')
const assert=require('node:assert/strict')
const fs=require('node:fs')
const path=require('node:path')
const os=require('node:os')
const {spawnSync}=require('node:child_process')

// 使用独立浏览器配置和模拟工作台，不连接真实账号、项目或模型。
test('需求管理浏览器走查',()=>{
  const exe=[process.env.PROGRAMFILES,process.env['PROGRAMFILES(X86)']].filter(Boolean)
    .flatMap(root=>['Google/Chrome/Application/chrome.exe','Microsoft/Edge/Application/msedge.exe'].map(p=>path.join(root,p))).find(p=>fs.existsSync(p))
  assert.ok(exe,'未找到 Chrome 或 Edge')
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'orvix-check-'))
  for(const ext of ['js','css'])fs.copyFileSync(path.join(__dirname,'assets/ui.'+ext),path.join(dir,'ui.'+ext))
  fs.copyFileSync(path.join(__dirname,'assets/mascot.png'),path.join(dir,'mascot.png'))
  const bundle=path.join(dir,'ui.js')
  fs.writeFileSync(bundle,fs.readFileSync(bundle,'utf8').replaceAll('/mascot.png','./mascot.png'))
  const html=path.join(dir,'preview.html')
  fs.writeFileSync(html,`<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="ui.css"><div id="app"></div>
  <script>
  let data={Version:0}, sends=[], page
  window.__orvixShell=true
  window.chrome=window.chrome||{}
  window.chrome.webview={postMessage(){}}
  window.workbenchCommand=async c=>{if(c.Action==='send')sends.push(c)}
  window.fetch=async(url,opt={})=>{
    if(url.startsWith('/api/chat/history?'))return new Response(JSON.stringify(page))
    if(url.startsWith('/api/plan?') && opt.body)data=JSON.parse(opt.body)
    return new Response(JSON.stringify(url.startsWith('/api/plan?')?data:{}))
  }
  </script><script src="ui.js"></script><script>
  const wait=()=>new Promise(resolve=>setTimeout(resolve,70))
  const click=async name=>{
    const b=[...document.querySelectorAll('button')].find(b=>(b.textContent.trim()===name || b.getAttribute('aria-label')===name) && !b.disabled && b.getClientRects().length)
    if(!b)throw Error('找不到 '+name)
    b.click();await wait()
  }
  const rowMenu=async name=>{
    document.querySelector('.planInfo').dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,clientX:innerWidth-10,clientY:innerHeight-10}))
    await wait()
    await click(name)
  }
  const toggle=async()=>{document.querySelector('.planInfo').click();await wait()}
  const input=async text=>{
    let field=document.querySelector('.planBoard textarea')
    field.value=text;field.dispatchEvent(new Event('input',{bubbles:true}));await wait()
  }
  // 在桌面无边框模式检查真实命中位置，防止窗口三键遮住需求页操作。
  const checkHeader=()=>{
    const controls=document.querySelector('.windowButtons').getBoundingClientRect()
    for(const el of document.querySelectorAll('.planHeader > :is(button,select,h2)')){
      const r=el.getBoundingClientRect()
      if(r.right>controls.left && r.top<controls.bottom && r.bottom>controls.top)throw Error('需求顶栏与窗口按钮重叠')
      if(r.left<0 || r.right>innerWidth)throw Error('需求顶栏横向溢出')
      const hit=document.elementFromPoint(r.x+r.width/2,r.y+r.height/2)
      if(el.matches('button,select') && !el.contains(hit))throw Error('需求顶栏操作被遮挡：'+el.textContent.trim())
    }
  }
  async function check(){
    window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'Orvix'}]},Models:[],Selected:0})
    await wait()
    if(document.querySelector('.chatMain .workspaceSwitch'))throw Error('侧栏已展开，顶栏重复展示服务入口')
    await click('收起侧边栏')
    await click('服务总览')
    if(!document.querySelector('.servicesPage'))throw Error('侧栏收起时无法从顶栏进入服务总览')
    await click('对话工作台')
    await click('展开侧边栏')
    await click('需求管理')
    if(!document.querySelector('.workspaceStage > main.planBoard') || document.querySelector('dialog[open]'))throw Error('未进入需求主页面')
    checkHeader()
    await input('切换账号后保留列表滚动位置')
    await click('记录需求');await rowMenu('移到稍后');await click('稍后');await click('恢复')
    await click('项目偏好');await input('常用操作直接平铺');await click('保存偏好')
    await click('需求');await rowMenu('设为 P1')
    if(data.Items[0].Priority!=='P1'||document.querySelector('.planDetails'))throw Error('优先级或默认收起异常')
    await input('窄窗口下优化工作树的状态提示和文件名显示。保留完整路径')
    await click('记录需求')
    if(sends.length || data.Items.length!==2 || data.Preferences.length!==1)throw Error('保存异常')
    await input('切换页面后保留这条需求草稿')
    await click('返回对话')
    if(document.querySelector('.planBoard'))throw Error('返回后仍停留在需求管理')
    await click('需求管理')
    if(document.querySelector('.planBoard textarea').value!=='切换页面后保留这条需求草稿')throw Error('返回后丢失需求草稿')
    await click('取消')
    checkHeader()
    await click('收起侧边栏')
    checkHeader()
    await click('展开侧栏')
    checkHeader()
    const board=document.querySelector('.planBody')
    if(board.scrollWidth>board.clientWidth+1 || board.getBoundingClientRect().right>innerWidth)throw Error('横向溢出')
    if(location.hash==='#small'){
      await input('试一试不同的导航布局');await click('探索方案')
      if(sends.length!==1 || !sends[0].Request.Plan || sends[0].Request.Write)throw Error('探索权限异常')
      await click('需求管理')
    }
    if(location.hash!=='#small'){
      await click('返回对话')
      const explored={ID:21,Project:'p',Title:'探索',Lead:'Codex',Status:'已完成',SendID:10,Messages:[{Label:'Codex',User:false,Body:'支持键盘切换。\\n【验收】Tab 可聚焦\\n【任务】调整布局\\n【任务】验证键盘操作'}]}
      if(location.hash==='#dark-small'){
        page={Key:'x',Start:0,Total:1,Messages:explored.Messages}
        Object.assign(explored,{HistoryKey:'x',HistoryCount:1,Messages:null})
      }
      data.Items[0].Exploration=21
      data.Items[0].Checks=[{Text:'原有检查项',Done:false}]
      const refresh=chats=>window.receiveWorkspace({Chats:chats,ProcessedSend:sends.at(-1)?.SendID,State:{Projects:[{ID:'p',Name:'Orvix'}]},Models:[],Selected:21})
      refresh([explored]);await wait()
      await click('需求管理')
      if(document.querySelector('.planCheck')||document.querySelector('.planTitle').textContent.includes('完整路径'))throw Error('未收起详情')
      await toggle()
      if(!document.querySelector('.planTitle').textContent.includes('完整路径'))throw Error('未展开描述')
      await click('采纳探索')
      const solution=document.querySelector('.planConfig textarea')
      if(solution.value!=='支持键盘切换。')throw Error('未正确读取探索回复')
      solution.value='保留键盘切换及焦点。';solution.dispatchEvent(new Event('input',{bubbles:true}))
      if(location.hash==='#dark'){
        solution.value+='长'.repeat(3970)
        solution.dispatchEvent(new Event('input',{bubbles:true}))
      }
      const after=document.querySelector('[aria-label=前置任务]')
      after.value='1';after.dispatchEvent(new Event('change',{bubbles:true}))
      const priority=document.querySelector('[aria-label=需求优先级]')
      priority.value='P0';priority.dispatchEvent(new Event('change',{bubbles:true}))
      await wait()
      if(location.hash!=='#dark-small'){
        await click('确认方案')
        const i=data.Items[0]
        if(i.Priority!=='P0'||i.Tasks[1].After!==1||i.Checks.length!==2 || i.Checks[0].Text!=='原有检查项'||sends.length)throw Error('方案保存丢失或提前发送')
        if([...document.querySelectorAll('.planTask button')].filter(b=>b.textContent==='启动任务').length!==1)throw Error('未阻止前置任务')
        const filter=document.querySelector('[aria-label=按优先级筛选]')
        filter.value='P0';filter.dispatchEvent(new Event('change',{bubbles:true}));await wait()
        if(document.querySelector('.planStages span').textContent!=='1'||document.querySelectorAll('.planRows fieldset').length!==1)throw Error('阶段计数与优先级不一致')
        await click('启动任务')
        const request=sends.at(-1)?.Request
        const brief=location.hash==='#dark'?request?.UploadedFiles?.[0]?.Text:request?.Prompt
        if(!brief?.includes('保留键盘切换及焦点。') || !brief.includes('Tab 可聚焦') || !request.Prompt.includes('调整布局') || request.DevelopmentMode!=='parallel')throw Error('开发内容未带入')
        const id=data.Items[0].Tasks[0].Session
        const dev={...explored,ID:id,Title:'调整布局',CallMillis:24390,InstanceTokens:{Codex:12304},ReviewCount:3,SendID:sends.at(-1).SendID,Messages:[{Label:'Codex',User:false,Body:'已完成'}]}
        refresh([explored,dev]);await wait()
        await click('需求管理')
        document.querySelector('.planCheck input').click();await wait()
        if(!data.Items[0].Checks[0].Done||!document.querySelector('.planCheck input').checked)throw Error('验收未保存')
        await toggle()
        if(document.querySelector('.planCheck')||document.querySelector('.planInfo small')?.textContent!=='1/2'||i.State!=='待处理')throw Error('收起后验收进度或状态异常')
        if(location.hash==='#board'){
          const current=document.querySelector('[aria-label=按优先级筛选]')
          current.value='';current.dispatchEvent(new Event('change',{bubbles:true}));await wait()
        }
        if(location.hash==='#dark'){
          await toggle()
          await click('打回修改')
          const field=document.querySelector('[aria-label=验收反馈]')
          field.value='聚焦时缺少描边';field.dispatchEvent(new Event('input',{bubbles:true}));await wait()
          await click('发回原会话')
          if(sends.length!==2 || sends.at(-1).ID!==id || !sends.at(-1).Request.Prompt.includes('聚焦时缺少描边'))throw Error('反馈未回到原会话')
          await click('需求管理')
          await toggle()
          await input('全新需求');await click('记录需求')
          if(document.querySelector('[aria-label=按优先级筛选]').value || document.querySelector('.planStages span').textContent!=='3')throw Error('新增需求后仍保留优先级筛选')
        }
      }
      const openBoard=document.querySelector('.planBody')
      if(openBoard.scrollWidth>openBoard.clientWidth+1)throw Error('方案横向溢出')
      document.querySelector('.planRows').scrollIntoView()
    }
    document.title='CHECK_OK'
  }
  check().catch(e=>document.title='ERROR '+e.message)
  </script>`)
  for(const [name,size] of [['board','1060,760'],['small','540,560'],['dark','1060,760'],['dark-small','540,560']]){
    const shot=path.join(dir,name+'.png')
    const result=spawnSync(exe,['--headless=new','--disable-gpu','--no-first-run','--disable-background-networking','--disable-sync',...(name.startsWith('dark')?['--force-dark-mode']:[]),'--user-data-dir='+path.join(dir,'profile-'+name),'--window-size='+size,'--virtual-time-budget=6500','--dump-dom','--screenshot='+shot,require('node:url').pathToFileURL(html).href+'#'+name],{encoding:'utf8',timeout:30000,windowsHide:true,maxBuffer:8<<20})
    console.log(shot)
    assert.equal(result.status,0,result.error?.message||result.stderr.slice(-400))
    assert.equal(result.stdout.match(/<title>(.*?)<\/title>/)?.[1],'CHECK_OK',result.stderr.slice(-400))
    assert.ok(fs.statSync(shot).size>1000)
  }
})
