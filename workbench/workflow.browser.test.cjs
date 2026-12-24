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
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'devdeck-check-'))
  for(const ext of ['js','css'])fs.copyFileSync(path.join(__dirname,'assets/ui.'+ext),path.join(dir,'ui.'+ext))
  const html=path.join(dir,'preview.html')
  fs.writeFileSync(html,`<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="ui.css"><div id="app"></div>
  <script>
  let data={Version:0}, sends=[]
  window.__devdeckShell=true
  window.chrome=window.chrome||{}
  window.chrome.webview={postMessage(){}}
  window.workbenchCommand=async c=>{if(c.Action==='send')sends.push(c)}
  window.fetch=async(url,opt={})=>{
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
    window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'DevDeck'}]},Models:[],Selected:0})
    await wait()
    await click('需求管理')
    if(!document.querySelector('.workspaceStage > main.planBoard') || document.querySelector('dialog[open]'))throw Error('未进入需求主页面')
    checkHeader()
    await input('切换账号后保留列表滚动位置')
    await click('记录需求');await click('移到稍后');await click('稍后');await click('恢复')
    await click('项目偏好');await input('常用操作直接平铺');await click('保存偏好')
    await click('需求');await click('列为待执行')
    await input('窄窗口下优化工作树的状态提示和文件名显示')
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
