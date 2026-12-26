const { mockDialog } = require('./dialog.fixture.cjs')
const assert = require('node:assert/strict')
const { test } = require('node:test')
const { readFileSync } = require('node:fs')
const { Script } = require('node:vm')
const { buildSync, transformSync } = require('esbuild')
const vue = require('vue')

// 进程内按入口复用编译结果，每次仍在新上下文中初始化模块和 Vue 状态。
const moduleScripts = new Map()
function moduleScript(entry) {
  if (!moduleScripts.has(entry)) {
    const { outputFiles } = buildSync({
      entryPoints: [require.resolve(entry)], bundle: true, external: ['vue'], format: 'cjs', write: false,
    })
    moduleScripts.set(entry, new Script(outputFiles[0].text, { filename: entry }))
  }
  return moduleScripts.get(entry)
}

// 使用真实 Vue 响应式逻辑和模拟的窗口管道，避免启动外部模型。
function panel(fetch, windowExtra, initialWorkspace) {
  const actions = []
  const window = { document: mockDialog(text => window.confirm(text)), workbenchCommand: async cmd => actions.push(cmd), ...windowExtra }
  let vm
  const runtime = { ...vue, createApp: ({setup}) => ({mount() { vm = vue.proxyRefs(setup()) }}) }
  const sandbox = {
    window, fetch, module: { exports: {} },
    render() {},
    renderPane(...args) {
      if (!paneRender) {
        const expand = require('./template.cjs')
        const body = expand().split('<!-- chat-body-start -->')[1].split('<!-- chat-body-end -->')[0]
        paneRender = vue.compile('<div class="chatMain deskBody">'+body+expand('desk_dialog.html')+'</div>')
      }
      return paneRender.apply(this,args)
    },
    require(name) {
      assert.equal(name, 'vue')
      return runtime
    },
  }
  moduleScript('./panel.ts').runInNewContext(sandbox)
  const push = (Chats, ProcessedSend = 0) => window.receiveWorkspace({
    Chats, ProcessedSend, State:{Projects:[{ID:'p', Name:'项目'}], Select:''},
    Models:[], Notice:'', ModelError:'', Selected:0
  })
  if (initialWorkspace) initialWorkspace(vm, window)
  else push([])
  return {vm, actions, push, window, sandbox}
}

test('密钥授权按域名过滤，切换请求立即清空',async()=>{
  const {vm,window,sandbox}=panel()
  sandbox.URL=URL
  const packet={Chats:[],State:{Projects:[{ID:'p'}]},SecretNames:['其他','通用','匹配'],SecretHosts:{其他:'other.org',匹配:'api.example.org'}}
  const id=vm.current
  window.receiveWorkspace({...packet,SecretRequests:{[id]:{ID:'r',Mode:'https',URL:'https://api.example.org/v1'}}})
  vm.secretReview='r'
  assert.deepEqual([...vm.secretEligible],['匹配','通用'])
  vm.secretChoice='匹配'
  window.receiveWorkspace({...packet,SecretRequests:{[id]:{ID:'f',Mode:'file',URL:''}}})
  assert.equal(vm.secretChoice,'')
  vm.secretReview='f'
  assert.deepEqual([...vm.secretEligible],['通用'])
})

test('密钥授权只提交本轮名称，拒绝不携带密码，普通消息不复用', async () => {
  const {vm,actions,window}=panel()
  const r={ID:'abc',Mode:'https',URL:'https://example.org/api',Reason:'测试接口'}
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'项目'}]},SecretNames:['测试环境'],SecretRequests:{[vm.current]:r}})
  vm.secretReview=r.ID
  vm.secretChoice='测试环境'
  await vm.resolveSecret(true)
  const grant=actions.find(c=>c.Action==='allowSecret')
  assert.equal(grant.Action,'allowSecret')
  assert.equal(grant.SecretName,'测试环境')
  assert.equal(grant.ApprovalID,'abc')
  assert.equal(grant.Text,'')
  await vm.resolveSecret(false)
  assert.equal(actions.find(c=>c.Action==='denySecret').SecretName,undefined)
  vm.draft.text='下一条'
  vm.send(vm.active)
  assert.equal(actions.find(c=>c.Action==='send').SecretName,undefined)
})

test('Codex 文件差异按操作分组并支持全部展开', async () => {
  const {vm,push} = panel()
  const edit = {Kind:'edit', Status:'done', Files:[
    {Path:'a.go',Kind:'add',Added:1,Deleted:0,Patch:'+<script>'},
    {Path:'b.go',Kind:'delete',Added:0,Deleted:1,Patch:'-old'}
  ]}
  const groups = vm.workGroups([{...edit, ID:'one'}, {...edit, ID:'two'}])
  assert.equal(groups.length, 2)
  assert.equal(vm.workLabel(groups[0].steps), '已变更 2 个文件')
  const rows = [{open:true}, {open:false}]
  const event = {currentTarget:{parentElement:{querySelectorAll:()=>rows}}}
  vm.toggleFileDiffs(event)
  assert.ok(rows.every(row=>row.open))
  vm.toggleFileDiffs(event)
  assert.ok(rows.every(row=>!row.open))
  const Activities=[{...edit,ID:'one'}]
  const s={...vm.active,ID:22,Status:'进行中',Activities}
  push([s])
  vm.select(s)
  const expected=/已变更 2 个文件.*新增.*a\.go.*删除.*b\.go/s
  const html=await renderPanel(vm)
  assert.match(html,expected)
  assert.doesNotMatch(html,/&lt;script&gt;|-old/)
  const render=vm.FileDiff.setup({patch:'+<script>'},{slots:{}})
  render().props.onToggle({currentTarget:{open:true}})
  assert.match(render().children[1].props.innerHTML,/tok-add.*&lt;script&gt;/)
  render().props.onToggle({currentTarget:{open:false}})
  assert.equal(render().children[1],null)
  push([{...s,Status:'已完成',Activities:[],Messages:[{Label:'Codex',Body:'完成',Activities}]}])
  vm.toggleProcess(0)
  const history=await renderPanel(vm)
  assert.match(history,expected)
  assert.match(history,/<details class="workSteps"[^>]*>.*已变更 2 个文件/s)
})

test('Codex 文件审批在决定前显示脱敏差异，缺失内容明确提示', async () => {
  const {vm,push,actions}=panel()
  const file={Path:'src/a.go',Kind:'update',Added:1,Deleted:1,Patch:'@@ -1 +1 @@\n-old\n+<script>',Limited:true}
  const s={...vm.active,Status:'待确认',ApprovalID:'a',Approval:'修改文件 · 2 个文件',
    Interaction:{FileChange:{Total:2,Files:[file]}}}
  push([s])
  const html=await renderPanel(vm)
  const card=html.match(/<article[^>]*class="approvalCard"[^>]*>[\s\S]*?<\/article>/)?.[0]||''
  assert.match(card,/另有 1 个文件无法预览.*<details open.*src\/a\.go.*预览不完整.*\+1.*−1.*-old.*&lt;script&gt;.*拒绝.*允许一次/s)
  assert.doesNotMatch(card,/<script>|已变更/)
  assert.ok(!actions.some(a=>a.Action==='accept'))
  push([{...s,ApprovalID:'b',Interaction:{FileChange:{Total:0,Files:null}}}])
  const fallback=await renderPanel(vm)
  assert.match(fallback,/没有可预览的差异/)
  assert.doesNotMatch(fallback,/src\/a\.go/)
})

test('项目偏好只记录已发送消息的明确首行，不额外调用模型',async()=>{
  let data={Version:0}
  const {vm,actions,push}=panel(async(url,opts)=>{
    if(url.startsWith('/api/plan?') && opts.body)data=JSON.parse(opts.body)
    return {ok:true,text:async()=>JSON.stringify(data)}
  })
  vm.draft.text='记住：常用操作直接平铺\n这次调整菜单'
  vm.send(vm.active)
  const sent=actions.at(-1)
  assert.equal(data.Preferences,undefined)
  push([{...vm.active,SendID:sent.SendID,Status:'进行中'}],sent.SendID)
  await new Promise(resolve=>setImmediate(resolve))
  assert.deepEqual(data.Preferences,['常用操作直接平铺'])
  assert.equal(actions.filter(a=>a.Action==='send').length,1)
  assert.equal(vm.workspaceView,'chat')
})

test('需求管理重新进入同步外部更新，保留原筛选',async()=>{
  let data={Version:0,Items:[],Preferences:[]}
  const {vm}=panel(async()=>({ok:true,text:async()=>JSON.stringify(data)}))
  const w=vm.workflow
  await w.open()
  w.stage='待处理'
  vm.workspaceView='chat'
  data={...data,Version:1,Items:[{ID:'1',Text:'另一窗口新增',State:'待处理'}]}
  await w.open()
  assert.equal(w.stage,'待处理')
  assert.equal(w.rows[0]?.Text,'另一窗口新增')
})

test('需求管理已合并记录不依赖原会话是否存在',async()=>{
  const data={Version:1,Preferences:[],Items:[{ID:'1',Text:'已应用',Session:123,State:'已合并'}]}
  const {vm}=panel(async()=>({ok:true,text:async()=>JSON.stringify(data)}))
  const w=vm.workflow
  await w.open()
  assert.equal(w.rows.length,0)
  w.tab='归档'
  assert.equal(w.status(w.rows[0]),'已合并')
})

test('自动化任务旧刷新晚到不覆盖新保存，编辑期间保持可输入',async()=>{
  let resolveRead
  const {vm,sandbox}=panel(async(url,opts)=>{
    const tasks=opts.body ? [{...JSON.parse(opts.body).Task,ID:2}] : await new Promise(resolve=>{resolveRead=resolve})
    return {ok:true,text:async()=>JSON.stringify(tasks)}
  })
  sandbox.document={querySelector:()=>null}
  const a=vm.automation
  a.edit()
  Object.assign(a.draft,{Name:'早报',Prompt:'输出报告'})
  const refresh=a.request()
  assert.equal(a.busy,false)
  await a.request('save',a.draft)
  resolveRead([])
  await refresh
  assert.equal(a.tasks[0].Name,'早报')
  assert.equal(a.draft,undefined)
})

test('需求管理检索覆盖验收项并同步计数，读取失败可原地重试',async()=>{
  let fail=true
  const {vm}=panel(async()=>{
    if(fail)throw Error('断开连接')
    return {ok:true,text:async()=>JSON.stringify({Items:[{ID:'1',Text:'登录',State:'待处理',Checks:[{Text:'Tab 聚焦'}]},{ID:'2',Text:'切换',State:'待处理'}]})}
  })
  await vm.workflow.open()
  assert.ok((await renderPanel(vm)).includes('重试'))
  fail=false
  await vm.workflow.load('p')
  vm.workflow.search='tab'
  assert.equal(vm.workflow.rows[0]?.ID,'1')
  assert.equal(vm.workflow.stages[0].count,1)
})

test('自动化任务保存不发送，失败保留草稿，手动执行不重复提交',async()=>{
  let fail=true, runs=0
  const {vm,actions,sandbox}=panel(async(url,opts)=>{
    if(url!=='/api/automations')return {ok:true,text:async()=>'{}'}
    const {Op,Task}=JSON.parse(opts.body)
    if(fail)throw Error('保存失败')
    if(Op==='run')runs++
    return {ok:true,text:async()=>JSON.stringify([{...Task,ID:1}])}
  })
  sandbox.document={querySelector:()=>null}
  const a=vm.automation
  a.edit()
  assert.equal(a.draft.Project,'p')
  assert.equal(a.draft.Write,false)
  Object.assign(a.draft,{Name:'巡检',Prompt:'检查日志'})
  await a.request('save',a.draft)
  assert.equal(a.draft.Prompt,'检查日志')
  assert.match(a.error,/保存失败/)
  fail=false
  await a.request('save',a.draft)
  assert.equal(a.draft,undefined)
  assert.equal(a.tasks[0].Name,'巡检')
  assert.equal(runs,0)
  assert.ok(!actions.some(c=>c.Action==='send'))
  await Promise.all([a.request('run',a.tasks[0]),a.request('run',a.tasks[0])])
  assert.equal(runs,1)
})

test('需求管理仅在明确启动后发送，探索只读、开发独立、重复点击不重发',async()=>{
  let data={Version:0}, fail=false
  const {vm,actions,sandbox}=panel(async(url,opts)=>{
    if(!url.startsWith('/api/plan?'))return {ok:true,text:async()=>'{}'}
    if(fail)throw new Error('保存失败')
    if(opts.body)data=JSON.parse(opts.body)
    return {ok:true,text:async()=>JSON.stringify(data)}
  })
  sandbox.crypto=require('node:crypto')
  const w=vm.workflow
  await w.open()
  w.text='切换列表'
  await w.record()
  await w.update(w.rows[0],{State:'待执行'})
  assert.equal(actions.filter(a=>a.Action==='send').length,0)
  fail=true
  await w.launch(w.rows[0],true)
  assert.equal(w.visible,true)
  assert.match(w.error,/保存失败/)
  fail=false
  await w.launch(w.rows[0],true)
  const first=actions.at(-1)
  assert.equal(first.Request.Plan,true)
  assert.equal(first.Request.Write,false)
  assert.equal(first.Request.DevelopmentMode,'local')
  await w.open()
  await Promise.all([w.launch(w.rows[0]),w.launch(w.rows[0])])
  const last=actions.at(-1)
  assert.equal(last.Request.DevelopmentMode,'parallel')
  assert.equal(last.Request.Plan,false)
  assert.equal(last.ID,data.Items[0].Session)
  assert.equal(first.ID,data.Items[0].Exploration)
  assert.notEqual(last.ID,first.ID)
  assert.equal(actions.filter(a=>a.Action==='send').length,2)
  await w.capture('p','保留键盘操作')
  assert.equal(vm.workspaceView,'chat')
  assert.deepEqual(data.Preferences,['保留键盘操作'])
  await w.revert()
  assert.deepEqual(data.Preferences,[])
  await w.open()
  w.text='直接开发'
  await w.start()
  assert.equal(actions.at(-1).ID,data.Items[0].Session)
  assert.equal(actions.filter(a=>a.Action==='send').length,3)
  assert.equal(vm.workspaceView,'chat')
  await w.open()
  w.text='未完成草稿'
  vm.servicesOpen=true
  await w.open()
  assert.equal(vm.workspaceView,'workflow')
  assert.equal(w.text,'未完成草稿')
  vm.active.TreeApplied=true
  assert.equal(w.rows.some(i=>i.Session===vm.active.ID),false)
  w.tab='归档'
  assert.equal(w.status(w.rows[0]),'已合并')
})

test('侧栏收尾和应用期间优先显示单个状态，结束后恢复测试失败', async () => {
  const {vm,push}=panel()
  const s={...vm.active,Status:'已完成',Verification:{Status:'failed'}}
  for (const [state,label] of [[{Finish:{At:Date.now()}},'收尾中'],[{TreeApplying:true},'应用中'],[{},'测试失败']]) {
    push([{...s,...state}])
    const html=await renderPanel(vm)
    const tags=Array.from(html.matchAll(/class="sessionSubTag"[^>]*>([^<]*)/g), match=>match[1])
    assert.deepEqual(tags,[label])
  }
})

test('Codex 测试失败在折叠回复、侧栏和暂停队列中可见', async () => {
  const {vm,push,actions}=panel()
  const Verification={Status:'failed',Command:'node --test sum.test.cjs',ExitCode:1,Hint:'请检查沙箱配置'}
  const msg={Label:'Codex',Body:'已回复',Verification,Context:true}
  const s={...vm.active,Status:'已完成',Verification,Messages:[msg],Follows:[{ID:88,Prompt:'下一项',Paused:true}]}
  push([s])
  const html=await renderPanel(vm)
  assert.match(html,/sessionSubTag[^>]*>测试失败/)
  assert.match(html,/class="testResult".*测试失败.*node --test sum\.test\.cjs.*退出码 1.*请检查沙箱配置.*已回复/s)
  assert.match(html,/测试失败，已暂停.*继续发送/s)
  assert.doesNotMatch(html,/class="sessionDone"/)
  vm.filter='失败'
  assert.equal(vm.visible('p')[0]?.ID,s.ID)
  vm.filter='已完成'
  assert.equal(vm.visible('p').length,0)
  assert.ok(!actions.some(a=>a.Action==='resumeFollow'||a.Action==='send'))
  vm.filter='全部'
  const passed={...Verification,Status:'passed',ExitCode:0,Hint:''}
  const unknown={Status:'unverified'}
  push([{...s,Verification:passed,Follows:[],Messages:[
    {...msg,Verification:unknown},
    {...msg,Verification:{...unknown,Command:'go test .'}},
    {...msg,Verification:passed},
  ]}])
  vm.filter='失败'
  assert.equal(vm.visible('p').length,0)
  vm.filter='全部'
  assert.doesNotMatch(await renderPanel(vm),/class="testResult"/)
})

test('按项目复用会话筛选结果，关键字和置顶状态变化后重新分组', () => {
  const {vm, push} = panel()
  const base = {...vm.active, Status:'已完成', Lead:'Codex'}
  push([{...base, ID:41, Title:'design'}, {...base, ID:42, Title:'review', Pinned:true},
    {...base, ID:43, Title:'archived', Status:'已归档'}, {...base, ID:44, Detached:true}])
  const ids = id => Array.from(vm.visible(id), s => s.ID)
  vm.filter='已完成'
  assert.deepEqual(ids('p'), [42,41])
  assert.deepEqual(ids(''), [44])
  assert.equal(vm.visible('p'), vm.visible('p'))
  vm.query='  DESIGN '
  assert.deepEqual(ids('p'), [41])
  vm.query='项目'
  vm.saved.find(s => s.ID===42).Pinned=false
  assert.deepEqual(ids('p'), [41,42])
  vm.filter='已归档'
  assert.deepEqual(ids('p'), [43])
})

test('切换会话时相同的审批编号也要清空未提交答案', () => {
  const {vm, push} = panel()
  const base = {...vm.active, Status:'待确认', ApprovalID:'same', AwaitingInput:true}
  push([{...base, ID:41}, {...base, ID:42}])
  vm.select(vm.saved[0])
  vm.replies=['上一个会话的回复']
  vm.select(vm.saved[1])
  assert.equal(vm.replies.length, 0)
})

test('项目新建会话与快捷键只复用本项目空白草稿', async () => {
  const {vm}=panel()
  vm.newSession('p')
  const html=await renderPanel(vm)
  assert.match(html,/projectAdd.*添加项目/s)
  assert.match(html,/新建会话 · 项目/)
  assert.match(html,/class="projRow[^>]*>[\s\S]*class="projName" title="项目"/)
  const first=vm.current
  const key={key:'n',ctrlKey:true,preventDefault(){}}
  vm.paletteKey(key)
  assert.equal(vm.current,first)
  vm.draft.files.push('main.go')
  vm.paletteKey(key)
  assert.equal(vm.active.Project,'p')
  assert.notEqual(vm.current,first)
  const second=vm.current
  vm.newSession(vm.standaloneChat)
  vm.newSession('p')
  assert.equal(vm.current,second)
  vm.draft.text='保留'
  vm.newSession('p')
  assert.notEqual(vm.current,second)
  assert.notEqual(vm.current,first)
  const loading=vm.current
  vm.draft.loading=true
  vm.paletteKey(key)
  assert.notEqual(vm.current,loading)
  vm.create('p','D:/tmp/wt','feature')
  const treeID=vm.current
  vm.paletteKey(key)
  assert.notEqual(vm.current,treeID)
})

test('无项目时独立对话保留草稿，发送后可切换项目并回到历史', () => {
  const {vm,actions,window,push}=panel()
  const empty=()=>window.receiveWorkspace({Chats:[],State:{Projects:[],Select:''},Models:[],Selected:0})
  empty()
  vm.paletteKey({key:'n',ctrlKey:true,preventDefault(){}})
  assert.equal(vm.active.Project,vm.standaloneChat)
  const id=vm.current
  vm.draft.text='你好'
  empty()
  assert.equal(vm.active.ID,id)
  assert.equal(vm.project,undefined)
  assert.equal(vm.projects.length,0)
  assert.equal(vm.draft.text,'你好')
  vm.send(vm.active)
  const sent=actions.at(-1)
  assert.equal(sent.Action,'send')
  assert.equal(sent.Request.Project,':chat')
  assert.equal(sent.Request.Write,false)
  push([{...vm.active,Title:'你好',Messages:[{Body:'你好'}],SendID:sent.SendID}],sent.SendID)
  vm.create('p')
  assert.equal(vm.project.ID,'p')
  vm.select(vm.visible(vm.standaloneChat)[0])
  assert.equal(vm.active.Title,'你好')
  assert.equal(vm.project,undefined)
})

test('Git 菜单和管理视图按层级响应 Esc', () => {
  const {vm} = panel()
  vm.review = {Mode:'work'}
  vm.gitPanel = 'branch'
  vm.gitMenu = 'repo'
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.gitMenu, '')
  assert.equal(vm.gitPanel, 'branch')
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.gitPanel, '')
  assert.ok(vm.review)
})

test('发送消息后点击 Git 可立即查看加载状态并接收预览', async () => {
  const {vm,window,actions,push}=panel()
  const chat={...vm.active,SendID:1,Status:'已完成',Messages:[{User:true,Body:'测试'},{Label:'Codex',Body:'收到'}]}
  push([chat],1)
  await vm.openChanges(vm.gitEntry.mode)
  // 额度刷新也可能在同一轮发出，只核对 Git 预览请求。
  assert.equal(actions.findLast(cmd=>cmd.Action==='review')?.ID,chat.ID)
  assert.match(await renderPanel(vm),/正在读取变更/)
  const Review={Session:chat.ID,Project:'p',Mode:'work',Busy:false,Git:{Branch:'main'}}
  window.receiveWorkspace({Chats:[chat],Selected:chat.ID,State:{Projects:[{ID:'p'}]},Review})
  assert.match(await renderPanel(vm),/变更与 Git 工作流/)
  assert.equal(vm.review.Git.Branch,'main')
})

test('Git 一次关闭子视图和弹窗，迟到的快照不能重新打开', async () => {
  const {vm,window,actions}=panel()
  const Review={Session:vm.current,Project:'p',Mode:'work',Busy:true}
  const packet={Review,Chats:[],Models:[],State:{Projects:[{ID:'p'}]}}
  vm.review=Review
  vm.gitPanel='branch'
  vm.gitMenu='repo'
  vm.closeChanges()
  assert.equal(vm.gitPanel,'')
  assert.equal(vm.gitMenu,'')
  assert.equal(actions.at(-1).Action,'closeReview')
  window.receiveWorkspace(packet)
  assert.equal(vm.review,null)
  assert.equal(vm.waiting,false)
  vm.create('p')
  await vm.openChanges('work')
  window.receiveWorkspace({...packet,Review:{...Review,Session:vm.current}})
  assert.equal(vm.review.Mode,'work')
})

test('Git 弹窗点外部关闭，Esc 优先取消撤销确认', () => {
  const {vm, actions} = panel()
  const html = readFileSync(require.resolve('./review_overlay.html'), 'utf8')
  assert.ok(html.includes('v-if="review" class="modalVeil" @click.self="closeChanges()"'))
  vm.review = {Token:'undo', Mode:'round'}
  vm.confirming = 'undo'
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.confirming, '')
  assert.ok(vm.review)
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.review, null)
  assert.equal(actions.at(-1).Action, 'closeReview')
})

test('用量中心遮罩仅响应外部点击，Esc 关闭后重开回到概览', () => {
  const {vm, actions} = panel()
  const html = readFileSync(require.resolve('./panel.html'), 'utf8')
  assert.ok(html.includes('v-if="dashboard" class="modalVeil" @click.self="showUsage(false)"'))
  vm.showUsage(true)
  vm.usageTab = '调用记录'
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.dashboard, false)
  assert.equal(actions.at(-1).Action, 'hideUsage')
  vm.showUsage(true)
  assert.equal(vm.usageTab, '概览')
})

test('用量中心筛选后只显示最近 30 条调用，概览保留全部匹配记录', () => {
  const {vm} = panel()
  vm.range = '全部'
  vm.rows = Array.from({length: 70}, (_, At) => ({At, Agent: At % 2 ? 'Codex' : 'Claude'}))
  vm.provider = 'Codex'
  assert.deepEqual(Array.from(vm.recentCalls, r => r.At), Array.from({length: 30}, (_, i) => 69 - i * 2))
  assert.equal(vm.totals.calls, 35)
  vm.provider = 'Claude'
  assert.equal(vm.recentCalls[0].At, 68)
})

test('打开对话自动刷新额度，快照更新和查询中切换不重复请求', async () => {
  const {vm, actions, push} = panel()
  await vue.nextTick()
  const count = () => actions.filter(a => a.Action === 'refreshUsage').length
  assert.equal(count(), 1)
  const s = {...vm.active, ID:22, Lead:'Codex'}
  push([s])
  vm.select(s)
  await vue.nextTick()
  assert.equal(count(), 1)
  push([{...s}])
  await vue.nextTick()
  assert.equal(count(), 1)
  vm.create('p')
  vm.checking = true
  await vue.nextTick()
  assert.equal(count(), 1)
})

test('反复打开用量中心只读取快照，进入账号额度只补查未请求的平台', async () => {
  const {vm, actions} = panel()
  await vue.nextTick()
  actions.length = 0
  vm.showUsage(true)
  vm.showUsage(false)
  vm.showUsage(true)
  assert.deepEqual(actions.map(a => a.Action), ['usage', 'hideUsage', 'usage'])
  assert.equal(vm.checking, false)
  vm.usageTab = '账号额度'
  await vue.nextTick()
  assert.equal(actions.at(-1).Action, 'refreshUsage')
  assert.equal(actions.at(-1).Request.Lead, 'Antigravity')
  vm.usageTab = '概览'
  await vue.nextTick()
  vm.usageTab = '账号额度'
  await vue.nextTick()
  assert.equal(actions.filter(a => a.Action === 'refreshUsage').length, 1)
  assert.match(readFileSync(require.resolve('./panel.html'), 'utf8'), /@click="refreshQuotaAll\(\)"/)
  vm.refreshQuotaAll()
  assert.equal(actions.at(-1).Action, 'refreshUsage')
  assert.equal(actions.filter(a => a.Action === 'refreshUsage').length, 2)
})

test('账号额度按平台复用五分钟，跨重置点、次账号实时更新及手动刷新独立处理', async () => {
  const { vm, actions, window } = panel()
  const now = Date.now()
  const packet = {
    State: { Projects: [{ ID:'p' }] }, Chats: [], InstanceReady: true,
    Configs: [{Name:'Main'}, {Name:'Other'}], AgyCurrent: 'google',
    Health: {
      Main: {Login:'已登录', CheckedAt:Math.floor(now/1000)},
      Other: {Login:'已登录', CheckedAt:Math.floor(now/1000)-600, QuotaUpdatedAt:now-1000}
    },
    QuotaStatus: {Codex:{UpdatedAt:now-60000}, Antigravity:{UpdatedAt:now-60000}},
    Limits: [{Agent:'Codex', Remaining:75, Reset:now+60000}],
    ProfileLimits:{Other:[{Agent:'Codex',Remaining:63,Reset:now+60000}]}
  }
  const enter = async () => {
    vm.showUsage(true)
    await vue.nextTick()
    vm.usageTab = '账号额度'
    await vue.nextTick()
  }
  window.receiveWorkspace(packet)
  await vue.nextTick()
  actions.length = 0
  await enter()
  await enter()
  const calls = () => actions.filter(a=>a.Action==='refreshUsage').map(a=>a.Request?.Lead)
  assert.deepEqual(calls(), [])
  assert.equal(actions.some(a=>a.Action==='probeProfile'),false)
  window.receiveWorkspace({...packet, Limits:[{...packet.Limits[0],Reset:now-2000}]})
  await enter()
  assert.deepEqual(calls(), ['Codex'])
  window.receiveWorkspace({...packet, QuotaStatus:{Codex:{Checking:true}, Antigravity:{UpdatedAt:now-301000}}, Checking:true})
  await enter()
  assert.deepEqual(calls(), ['Codex','Antigravity'])
  window.receiveWorkspace(packet)
  vm.refreshQuotaAccount('Codex')
  assert.deepEqual(calls(), ['Codex','Antigravity','Codex'])
})

test('用量中心与设置弹框统一采用双栏大窗布局，切换用量分页保持外框与样式稳定', async () => {
  const {vm} = panel()
  vm.limits = [{Agent:'Codex', Name:'5 小时', Remaining:20, Reset:Date.now() + 60_000}]
  vm.showUsage(true)
  const overview = await renderPanel(vm)
  assert.match(overview, /<section class="modalCard usageModal"[^>]*>\s*<div class="usageLayout">\s*<aside class="modalSide">/)
  assert.match(overview, /class="settingsNav usageNav"/)
  assert.match(overview, /aria-current="page"[^>]*>[\s\S]*?<span>概览<\/span>/)
  assert.match(overview, /class="settingsCount low"[^>]*>余 20%<\/span>/)
  assert.match(overview, /<header class="modalPageHead"><h4>概览<\/h4>/)
  assert.match(overview, /class="filterBar"/)
  assert.match(overview, /class="usageEmpty"/)
  assert.doesNotMatch(overview, /class="usageTabs"|class="headIcon"/)

  vm.usageTab = '账号额度'
  const quota = await renderPanel(vm)
  assert.match(quota, /aria-current="page"[^>]*>[\s\S]*?<span>账号额度<\/span>/)
  assert.match(quota, /<header class="modalPageHead"><h4>账号额度<\/h4><div class="modalPageActions"><button[^>]*refreshAccounts[^>]*>[\s\S]*?刷新额度/)
  assert.doesNotMatch(quota, /class="filterBar"/)
  assert.match(quota, /class="usageAccount"/)

  vm.usageTab = '调用记录'
  const history = await renderPanel(vm)
  assert.match(history, /aria-current="page"[^>]*>[\s\S]*?<span>调用记录<\/span>/)
  assert.match(history, /<header class="modalPageHead"><h4>调用记录<\/h4>/)
  assert.match(history, /class="filterBar"/)
  assert.match(history, /class="usageEmpty"/)

  const dialogsCSS = readFileSync(require.resolve('./styles/dialogs.css'), 'utf8')
  const settingsCSS = readFileSync(require.resolve('./styles/settings.css'), 'utf8')
  const accountsCSS = readFileSync(require.resolve('./styles/accounts.css'), 'utf8')
  assert.match(dialogsCSS, /\.modalCard:is\(\.agentPage,\s*\.globalSettingsModal,\s*\.settingsModal,\s*\.usageModal\)\s*\{[\s\S]*?width:\s*min\(1160px,[\s\S]*?height:\s*min\(840px,/)
  assert.match(dialogsCSS, /\.settingsLayout,\s*\.globalSettingsLayout,\s*\.hubLayout,\s*\.usageLayout\s*\{/)
  assert.doesNotMatch(dialogsCSS, /\.usageTabs\b|\.settingsModal\s*\{[^}]*840px/)
  assert.doesNotMatch(settingsCSS, /\.globalSettingsModal\s*\{/)
  assert.doesNotMatch(accountsCSS, /\.modalCard\.agentPage\s*\{/)
})

test('归档续聊直接发送，拒绝时保留草稿，确认后留在原会话', () => {
  const {vm, actions, push} = panel()
  const a = {...vm.active, ID:42, Status:'已归档', Messages:[{Body:'历史'}]}
  push([a])
  vm.filter = '已归档'
  vm.select(a)
  vm.draft.text = '继续'
  actions.length = 0
  vm.send(vm.active)
  assert.deepEqual(actions.map(c => c.Action), ['send'])
  push([a], actions[0].SendID)
  assert.equal(vm.filter, '已归档')
  assert.equal(vm.draft.text, '继续')
  vm.send(vm.active)
  const SendID = actions.at(-1).SendID
  push([a], SendID - 1)
  push([{...a, Status:'等待中', SendID}], SendID)
  assert.equal(vm.filter, '全部')
  assert.equal(vm.active.ID, a.ID)
  assert.equal(vm.draft.text, '')
})

test('旧快照不会确认下一轮消息，合并回执保留新草稿', () => {
  const {vm, actions, push} = panel()
  const a = {...vm.active, Messages:[{User:false, Body:'上轮回答'}]}
  push([a])
  vm.draft.text = '问题一'
  vm.send(vm.active)
  const first = actions.at(-1).SendID
  push([a], first - 1)
  assert.equal(vm.draft.text, '')
  assert.equal(vm.outgoing.text, '问题一')
  assert.ok(vm.busy(vm.active))
  vm.draft.text = '下一轮草稿'
  vm.create('p')
  const b = {...vm.active}
  vm.draft.text = '问题二'
  vm.send(vm.active)
  const second = actions.at(-1).SendID
  push([{...a, SendID:first, Messages:null}, {...b, SendID:second, Status:'进行中'}], second)
  assert.equal(vm.draft.text, '')
  vm.select(vm.saved[0])
  assert.equal(vm.draft.text, '下一轮草稿')
  assert.equal(vm.busy(vm.active), false)
})

test('发送首条和续聊立即显示气泡，回执替换气泡，通信失败恢复原文', async () => {
  const {vm,actions,push,window} = panel()
  vm.draft.text = '//首条'
  vm.send(vm.active)
  assert.equal(vm.draft.text, '')
  assert.equal(actions.at(-1).Request.Prompt, '/首条')
  const SendID = actions.at(-1).SendID
  assert.match(await renderPanel(vm), /class="userText">\/首条</)
  push([{...vm.active, SendID, Status:'已完成', Messages:[{User:true,Label:'你',Body:'/首条'}]}], SendID)
  assert.equal(vm.outgoing, undefined)
  assert.equal((await renderPanel(vm)).match(/class="userText"/g)?.length, 1)
  window.workbenchCommand = async () => { throw Error('断开连接') }
  vm.draft.text = '继续'
  vm.send(vm.active)
  assert.equal(vm.outgoing.text, '继续')
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(vm.outgoing, undefined)
  assert.equal(vm.draft.text, '继续')
})

test('发送失败保留输入，审批操作带有当前请求编号', () => {
  const {vm, actions, push} = panel()
  vm.draft.text = '请检查'
  vm.send(vm.active)
  push([], actions.at(-1).SendID)
  assert.equal(vm.draft.text, '请检查')
  assert.equal(vm.busy(vm.active), false)
  const a = {...vm.active, Status:'待确认', ApprovalID:'approval-2'}
  push([a])
  vm.command('decline', a.ID, undefined, a.ApprovalID)
  assert.equal(actions.at(-1).ApprovalID, 'approval-2')
  assert.equal(actions.at(-1).ID, a.ID)
})

test('流式片段只追加到运行中会话，保留草稿和历史引用', () => {
  const {vm,push,window}=panel()
  const a={...vm.active,Status:'进行中',Partial:'开'}
  push([a])
  const history=vm.active.Messages
  vm.draft.text='下一条'
  window.receiveDelta(a.ID,'始')
  window.receiveDelta(a.ID+1,'错误会话')
  assert.equal(vm.active.Partial,'开始')
  assert.equal(vm.active.Messages,history)
  assert.equal(vm.draft.text,'下一条')
  push([{...a,Status:'已完成',Partial:''}])
  window.receiveDelta(a.ID,'迟到消息')
  assert.equal(vm.active.Partial,'')
})

test('排队不可重复发送，未关联记录仅允许查看和管理', async () => {
  const {vm,actions,push}=panel()
  const a={...vm.active,Status:'等待中'}
  const b={...a,ID:a.ID+2,Status:'已停止',Project:'',Detached:true,Title:'历史记录'}
  push([a,b])
  assert.equal(vm.running,1)
  assert.ok(vm.busy(a))
  vm.query='历史'
  vm.reconcile()
  assert.equal(vm.active.ID,b.ID)
  vm.draft.text='不能发送'
  const before=actions.length
  vm.send(vm.active)
  assert.equal(actions.length,before)
  vm.openSessionContextMenu({clientX:30,clientY:40},b)
  vm.ctxMenu.items.find(item=>item.label==='归档会话').run()
  assert.equal(actions.at(-1).Action,'archive')
  assert.equal(actions.at(-1).ID,b.ID)
})

test('三方自由组合、分开选模型、收藏置顶',()=>{
 const {vm,actions,window}=panel()
 window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},Stars:['Claude Code|haiku'],AgyCatalog:{Models:['demo']},Models:[{Model:'m'}]})
 vm.draft.text='@Antigravity 分析接口，测试任务让 Claude Code 做'
 assert.equal(vm.team.join('/'),'Codex/Antigravity/Claude Code')
 assert.equal(vm.choices('Claude Code')[0],'haiku')
 assert.equal(vm.favorite('Antigravity','haiku'),false)
 Object.assign(vm.draft,{model:'m',claude:'opus',agy:'demo',write:true})
 vm.send(vm.active)
 const q=actions.at(-1).Request
 assert.equal(q.Second,'Claude Code')
 assert.equal(q.Helper,'Antigravity')
 assert.equal(q.ClaudeModel,'opus')
 assert.equal(q.AgyModel,'demo')
 assert.equal(q.Write,true)
})

test('按项目与 Agent 筛选用量，缺失数据不当零',()=>{
 const {vm,window}=panel()
 const base={At:Date.now(),Project:'p',Model:'m',Session:vm.active.ID}
 window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},Rows:[
 {...base,Agent:'Antigravity',Tokens:{totalTokens:10,inputTokens:7,outputTokens:3,cachedInputTokens:4,reasoningOutputTokens:2}},
 {...base,Agent:'Codex',Tokens:null}
 ]})
 assert.equal(vm.totals.calls,2)
 assert.equal(vm.totals.total,'10')
 assert.equal(vm.totals.known,1)
 vm.provider='Codex'
 assert.equal(vm.totals.total,'—')
 vm.scope='elsewhere'
 assert.equal(vm.totals.calls,0)
})

test('Git 切换文件时保留目录与分支，清除旧差异，切换视图不沿用列表', () => {
  const {vm,window}=panel()
  const s={...vm.active,HasReview:true}
  const base={Session:s.ID,Project:'p',Mode:'work',Path:'src/b.ts'}
  const push=r=>window.receiveWorkspace({Chats:[s],State:{Projects:[{ID:'p'}]},Review:{...base,...r}})
  const Files=['src/a.ts','src/b.ts'].map(Path=>({Path,Kind:'M'}))
  push({Files,Path:'src/a.ts',Git:{Branch:'main'},Patch:'old',Token:'old'})
  const rows=vm.reviewRows
  push({Busy:true})
  assert.equal(vm.reviewRows,rows)
  assert.equal(vm.review.Git.Branch,'main')
  assert.equal(vm.review.Path,'src/b.ts')
  assert.ok(!vm.review.Token && !vm.review.Patch)
  push({Files:structuredClone(Files),Patch:'new'})
  assert.equal(vm.reviewRows,rows)
  push({Files:[Files[0]]})
  assert.equal(vm.fileList.length,1)
  push({Busy:true,Mode:'index'})
  assert.equal(vm.reviewRows.length,0)
})

test('Diff 行号、整文件对照和单文件二次确认绑定',async()=>{
 const {vm,window,actions}=panel()
 const s={...vm.active,HasReview:true}
 const Review={Project:'p',Session:s.ID,Mode:'round',Files:[{Path:'src/a.ts',Kind:'M',Added:1,Removed:1,Counted:true}],Path:'src/a.ts',Token:'current-key',Patch:'@@ -4,2 +9,2 @@\n keep\n-old\n+new\n',Before:'old',After:'new'}
 const pushReview=r=>window.receiveWorkspace({Chats:[s],State:{Projects:[{ID:'p'}]},Review:r})
 pushReview(Review)
 await vue.nextTick()
 assert.equal(vm.diffLines[2].left,5)
 assert.equal(vm.diffLines[2].right,'')
 assert.equal(vm.diffLines[3].right,10)
 vm.side='Before'
 assert.equal(vm.diffLines[0].text,'old')
 const n=actions.length
 await vm.openChanges('round','src/a.ts','undoFile')
 assert.equal(actions.length,n)
 vm.confirming='current-key'
 await vm.openChanges('round','src/b.ts','undoFile')
 assert.equal(actions.length,n)
 await vm.openChanges('round','src/a.ts','undoFile')
 assert.equal(actions.at(-1).Review.Token,'current-key')
 assert.equal(vm.confirming,'')
 pushReview({...Review,Mode:'index',Token:''})
 await vm.openChanges('index','src/a.ts','undoFile')
 assert.equal(actions.length,n+1)
})

test('切换会话标记未发送草稿，保留任务状态并支持草稿筛选', async () => {
  const {vm,push} = panel()
  const a = {...vm.active,ID:31,Status:'进行中',Title:'历史任务'}
  const b = {...a,ID:32,Status:'已完成',Title:'其他对话'}
  push([a,b])
  vm.select(a)
  vm.draft.text = '稍后追加'
  vm.select(b)
  assert.match(await renderPanel(vm), /历史任务<\/span>.*?data-status="草稿"[^>]*>草稿<.*?进行中/s)
  vm.filter = '草稿'
  assert.ok(vm.visible('p').some(s => s.ID === a.ID))
  vm.select(a)
  assert.equal(vm.draft.text, '稍后追加')
  vm.draft.text = '  '
  vm.select(b)
  assert.ok(!vm.visible('p').some(s => s.ID === a.ID))
  vm.drafts[a.ID].files.push('demo.go')
  assert.equal(vm.hasDraftContent(a), true)
  vm.drafts[a.ID].files = []
  vm.drafts[a.ID].image = 'data:image/png;base64,AA=='
  assert.equal(vm.hasDraftContent(a), true)
})

test('活动任务区分排队、草稿和完成，支持按模型和项目搜索',()=>{
 const {vm,push}=panel()
 const a={...vm.active,ID:1,Status:'等待中',Model:'Demo-X',Write:true}
 push([a])
 vm.filter='任务'
 vm.reconcile()
 assert.equal(vm.queued,1)
 assert.equal(vm.draft.write,false)
 for(const q of ['demo-x','项目','codex']){
   vm.query=q
   assert.equal(vm.visible('p').length,1)
 }
 vm.query=''
 vm.filter='已完成'
 assert.equal(vm.visible('p').length,0)
 vm.filter='草稿'
 assert.equal(vm.visible('p').length,1)
})

test('丢弃非空草稿需要确认，回填失败问题不自动发送',()=>{
 const {vm,push,actions}=panel()
 vm.draft.text='未完成'
 vm.closeDraft(vm.active)
 assert.equal(vm.draft.text,'未完成')
 const a={...vm.active,ID:2,Status:'失败',Messages:[{User:true,Body:'原问题'}]}
 push([a])
 vm.closeDraft(vm.active)
 assert.equal(vm.active.ID,2)
 vm.draft.write=true
 vm.retryPrompt(vm.active)
 assert.equal(vm.draft.text,'原问题')
 assert.equal(vm.draft.write,false)
 assert.ok(!actions.some(a=>a.Action==='send'))
})

test('趋势补齐自然日，区分没有调用与未上报',()=>{
 const {vm,window}=panel()
 window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},Rows:[{At:Date.now(),Tokens:null}]})
 vm.range='全部'
 assert.equal(vm.trend.length,7)
 assert.equal(vm.trend.at(-1).label,'—')
 assert.equal(vm.trend.at(-2).label,'0')
 vm.trendMetric='调用次数'
 assert.equal(vm.trend.at(-1).label,'1')
 assert.equal(vm.trend.at(-1).height,100)
 assert.equal(vm.trend.at(-2).height,0)
 vm.trendMetric='Token'
 assert.equal(vm.trend.at(-1).height,0)
 assert.equal(vm.trend.at(-1).label,'—')
})

test('斜杠 /compact 一步压缩，底栏确认后压缩，右键仅在支持时显示压缩项',async()=>{
  const {vm,push,actions,window}=panel()
  let allowConfirm=false
  const prompts=[]
  window.confirm=msg=>{prompts.push(msg);return allowConfirm}
  const a={...vm.active,Native:true,Stats:[{Agent:'Codex',ContextSize:100000,ContextUsed:86000}],Messages:[
    {User:true,Body:'目标',Context:true},
    {User:false,Body:'保留结果',Context:true}
  ]}
  push([a])
  // 移除 /context 与 /handoff，/compact 保留且模糊输入先补全再执行。
  assert.equal('/context' in vm.commandHints,false)
  assert.equal('/handoff' in vm.commandHints,false)
  assert.equal('/compact' in vm.commandHints,true)
  vm.draft.text='/comp'
  vm.send(vm.active)
  assert.equal(vm.draft.text,'/compact')
  assert.equal(actions.some(x=>x.Request?.Compact),false)

  // 底栏点击压缩取消确认不发送，同意后发起压缩。
  await vm.confirmCompact(vm.active)
  assert.equal(prompts.length,1)
  assert.match(prompts[0],/86%.*86,000 \/ 100,000/)
  assert.equal(actions.some(x=>x.Request?.Compact),false)
  allowConfirm=true
  await vm.confirmCompact(vm.active)
  assert.equal(actions.at(-1).Request.Compact,true)
  assert.equal(actions.at(-1).Request.Write,false)

  // 确认完成回执后，精确 /compact 直接一步执行，无需弹窗。
  push([{...a,SendID:actions.at(-1).SendID}],actions.at(-1).SendID)
  const beforeDirect=actions.length
  vm.draft.text='/compact'
  vm.send(vm.active)
  assert.equal(actions.length,beforeDirect+1)
  assert.equal(actions.at(-1).Request.Compact,true)

  // 右键菜单在支持原生压缩时展示直接压缩项，不支持原生压缩的会话不展示。
  push([{...a,SendID:actions.at(-1).SendID}],actions.at(-1).SendID)
  vm.openMessageContextMenu({clientX:20,clientY:20})
  assert.ok(vm.ctxMenu.items.some(i=>i.label==='压缩原生上下文'))
  push([{...a,Lead:'Claude Code',Native:true}])
  vm.openMessageContextMenu({clientX:20,clientY:20})
  assert.ok(!vm.ctxMenu.items.some(i=>i.label==='压缩原生上下文'))
  vm.draft.text='/compact'
  vm.send(vm.active)
  assert.match(vm.notice,/不支持原生上下文压缩/)
})

test('压缩只发送控制请求，切换模型不会提前发送',async ()=>{
  const {vm,push,actions}=panel()
  const a={...vm.active,Native:true,Messages:[]}
  push([a])
  vm.draft.text='私人草稿'
  vm.draft.model='m2'
  assert.doesNotMatch(await renderPanel(vm),/下次发送将切换模型/)
  vm.compact(vm.active)
  const cmd=actions.at(-1)
  assert.equal(cmd.Request.Compact,true)
  assert.equal(cmd.Request.Write,false)
  assert.equal(cmd.Request.Prompt,undefined)
  push([{...a,SendID:cmd.SendID}],cmd.SendID)
  assert.equal(vm.draft.text,'私人草稿')
})

test('切换模型保留权限并重置推理强度，项目失联后禁止压缩和切换本地历史',()=>{
  const {vm,push}=panel()
  const a={...vm.active,Native:true,Messages:[{User:true,Body:'内部记录',Context:true}]}
  push([a])
  Object.assign(vm.draft,{write:true,effort:'high'})
  vm.changeModel('Codex')
  assert.equal(vm.draft.write,true)
  assert.equal(vm.draft.effort,'')
  assert.equal(vm.canCompact(vm.active),true)
  assert.equal(vm.canSwitchLocalHistory(vm.active),true)
  push([{...a,Detached:true,Project:''}])
  assert.equal(vm.canCompact(vm.active),false)
  assert.equal(vm.canSwitchLocalHistory(vm.active),false)
})

test('斜杠模板、未知命令和路径引用不会隐式调用 Agent',()=>{
 const {vm,actions,window}=panel()
 vm.draft.text='/review'
 vm.draft.write=true
 vm.send(vm.active)
 assert.equal(vm.draft.write,false)
 assert.match(vm.draft.text,/Git/)
 vm.draft.text='/unknown'
 vm.send(vm.active)
 vm.draft.text='分析 @src'
 vm.suggest()
 assert.equal(actions.at(-1).Action,'mentions')
 window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'项目'}]},MentionProject:'p',MentionFiles:['src/a b.ts','.gitignore']})
 assert.equal(vm.options[0],'src/a b.ts')
 vm.choose(vm.options[0])
 assert.equal(vm.draft.text,'分析 @"src/a b.ts" ')
 assert.equal(actions.filter(a=>a.Action==='send').length,0)
})

test('后台加载提示和历史图片按需显示',async()=>{
 const {vm,window}=panel()
 vm.connectionState='loading'
 assert.match(await renderPanel(vm),/正在加载会话和配置/)
 vm.connectionState='online'
 const s={...vm.active,Messages:[{User:true,Label:'你',Body:'附图',ImageIDs:['abc']}]}
 window.receiveWorkspace({State:{Projects:[{ID:'p',Name:'项目'}]},Chats:[s],Selected:s.ID})
 const html=await renderPanel(vm)
 assert.doesNotMatch(html,/正在加载会话和配置/)
 assert.match(html,/<img[^>]+chat-image\?id=abc[^>]+loading="lazy"/)
})

test('图片与 Fast 请求仅用于支持的本轮模型，回执清空附件',()=>{
 const {vm,actions,window}=panel()
 const a={...vm.active}
 const packet={State:{Projects:[{ID:'p',Name:'项目'}]},Models:[{Model:'m',InputModalities:['image'],ServiceTiers:[{ID:'priority'}]}]}
 window.receiveWorkspace({...packet,Chats:[a]})
 Object.assign(vm.draft,{model:'m',image:'data:image/png;base64,abc',fast:true,text:'描述图片'})
 vm.send(vm.active)
 const cmd=actions.at(-1)
 assert.equal(cmd.Request.FastTier,'priority')
 assert.match(cmd.Request.ImageURL,/png/)
 window.receiveWorkspace({...packet,Chats:[{...a,SendID:cmd.SendID}],ProcessedSend:cmd.SendID})
 assert.equal(vm.effectiveFast,false)
 assert.equal(vm.draft.image,'')
})

test('输入框主按钮按轮次切换，运行中有草稿也只显示停止按钮并保留草稿', async () => {
  const {vm, push, actions} = panel()
  assert.equal(vm.composerAction.kind, 'send')
  assert.equal(vm.composerAction.disabled, true)
  const a = {...vm.active, Status:'进行中', SendID:8, CanSteer:true}
  push([a])
  assert.equal(vm.composerAction.kind, 'stop')
  const count = actions.length
  vm.runComposerAction({detail:2})
  assert.equal(actions.length, count)
  vm.runComposerAction({})
  assert.equal(actions.at(-1).Action, 'stop')
  vm.draft.text = '保留草稿'
  assert.equal(vm.composerAction.kind, 'stop')
  assert.match(vm.composerAction.title, /保留草稿/)
  const html = await renderPanel(vm)
  assert.equal((html.match(/class="sendBtn"/g) || []).length, 1)
  assert.doesNotMatch(html, /aria-label="停止当前任务"/)
  assert.doesNotMatch(html, /M2 4h8m-8 4h5m-5 4h4/)
  vm.runComposerAction({})
  assert.equal(actions.at(-1).Action, 'stop')
  assert.equal(actions.at(-1).SendID, 8)
  assert.equal(vm.draft.text, '保留草稿')
  push([{...a,Progress:'正在停止'}])
  assert.equal(vm.composerAction.kind, 'stop')
  assert.equal(vm.composerAction.disabled, true)
})

test('运行中可通过 /queue、/steer、/append 命令追加消息，任务结束后发送自动剥离前缀', async () => {
  const {vm, push, actions} = panel()
  const running = {...vm.active, Status:'进行中', SendID:8, CanSteer:true}
  push([running])

  // 运行中键入 / 时，/queue、/steer、/stop 排在最前；支持 /append 与 /追加 模糊匹配。
  vm.draft.text = '/'
  assert.deepEqual(Array.from(vm.options.slice(0, 3)), ['/queue', '/steer', '/stop'])
  vm.draft.text = '/append'
  assert.deepEqual(Array.from(vm.options), ['/queue', '/steer'])
  vm.draft.text = '/追加'
  assert.deepEqual(Array.from(vm.options), ['/queue', '/steer'])

  // 选中 /queue 自动补入前缀空格，空正文提交给出提示。
  vm.choose('/queue')
  assert.equal(vm.draft.text, '/queue ')
  assert.equal(vm.followHint, '')
  const enter = (opts = {}) => vm.keydown({key:'Enter', preventDefault(){}, ...opts})
  enter()
  assert.match(vm.notice, /请输入要追加的内容/)
  assert.equal(actions.filter(a => a.Action === 'enqueueFollow').length, 0)

  // /queue + 正文按排队提交且剥离前缀，回执确认后清空草稿。
  vm.draft.text = '/queue 顺便补上回归测试'
  enter({ctrlKey:true})
  const queued = actions.at(-1)
  assert.equal(queued.Action, 'enqueueFollow')
  assert.equal(queued.Request.Prompt, '顺便补上回归测试')
  assert.equal(vm.draft.text, '/queue 顺便补上回归测试')
  push([{...running, Follows:[{ID:queued.FollowID, Prompt:'顺便补上回归测试'}]}])
  assert.equal(vm.draft.text, '')

  // /steer + 正文即使按普通 Enter 也直接立即补充且剥离前缀。
  vm.choose('/steer')
  assert.equal(vm.draft.text, '/steer ')
  vm.draft.text = '/steer 先别改样式，只改逻辑'
  enter()
  const steered = actions.at(-1)
  assert.equal(steered.Action, 'steer')
  assert.equal(steered.Request.Prompt, '先别改样式，只改逻辑')
  push([{...running, SteerID:steered.FollowID}])
  assert.equal(vm.draft.text, '')

  // /append 别名可按快捷键决定排队或补充。
  vm.draft.text = '/append 补充一条检查'
  enter()
  const appended = actions.at(-1)
  assert.equal(appended.Action, 'enqueueFollow')
  assert.equal(appended.Request.Prompt, '补充一条检查')
  push([{...running, Follows:[{ID:appended.FollowID, Prompt:'补充一条检查'}]}])

  // 不支持立即补充时，/ 列表自动隐藏 /steer，直接输入 /steer 提示改用排队。
  push([{...running, CanSteer:false}])
  vm.draft.text = '/'
  assert.deepEqual(Array.from(vm.options.slice(0, 2)), ['/queue', '/stop'])
  assert.equal(vm.options.includes('/steer'), false)
  vm.draft.text = '/steer 强行补充'
  enter()
  assert.match(vm.notice, /暂不支持立即补充/)
  assert.equal(actions.filter(a => a.Action === 'steer').length, 1)

  // Ctrl+Enter 发送模式下，占位提示显示键盘切换而非已移除的 Alt+点击。
  push([running])
  vm.globalSettings.agent.sendKey = 'ctrl+enter'
  assert.equal(vm.followKeys, 'Ctrl + Enter 立即补充 · Ctrl + Alt + Enter 排队')
  vm.globalSettings.agent.steerByDefault = false
  assert.equal(vm.followKeys, 'Ctrl + Enter 排队 · Ctrl + Alt + Enter 立即补充')
  vm.globalSettings.agent.sendKey = 'enter'
  vm.globalSettings.agent.steerByDefault = true

  // 任务在输入 /queue 正文期间意外结束时，直接发送自动剥离命令前缀，不报未知命令。
  push([{...running, Status:'已完成'}])
  vm.draft.text = '/queue 继续下一步'
  vm.send(vm.active)
  const sent = actions.at(-1)
  assert.equal(sent.Action, 'send')
  assert.equal(sent.Request.Prompt, '继续下一步')
  assert.equal(vm.draft.text, '')

  // 空闲时执行无正文 /queue 或 /steer 给出明确提示。
  push([{...running, Status:'已完成', SendID:sent.SendID}], sent.SendID)
  vm.choose('/queue')
  assert.match(vm.notice, /没有运行中的任务/)
})

test('排队后 Ctrl + Enter 只追加最新消息，支持连续按键',()=>{
  for(const fast of [false,true]){
    const {vm,push,actions}=panel()
    const older={ID:6,Prompt:'之前'}
    push([{...vm.active,Status:'进行中',SendID:8,CanSteer:true,Follows:[older]}])
    vm.draft.text='刚排队'
    const enter=ctrlKey=>vm.keydown({key:'Enter',ctrlKey,preventDefault(){}})
    enter(false)
    const id=actions.at(-1).FollowID
    if(fast)enter(true)
    push([{...vm.active,Follows:[older,{ID:id,Prompt:'刚排队'}]}])
    assert.equal(vm.draft.text,'')
    if(!fast)enter(true)
    enter(true)
    assert.deepEqual(actions.filter(c=>c.Action==='steer').map(c=>c.QueuedID),[id])
  }
})

test('运行中 Enter 排队、Ctrl + Enter 立即补充，不受点击偏好影响',()=>{
  for(const steer of [false,true]) for(const ctrlKey of [false,true]){
    const {vm,push,actions}=panel()
    push([{...vm.active,Status:'进行中',SendID:8,CanSteer:true}])
    if(!steer)vm.globalSettings.agent.steerByDefault=false
    vm.draft.text='继续'
    vm.pickModel('Codex','next-model')
    vm.pickEffort('high')
    assert.equal(vm.followHint,'')
    assert.equal(vm.composerAction.kind,'stop')
    assert.match(vm.followKeys,/Enter 排队 · Ctrl \+ Enter 立即补充/)
    vm.keydown({key:'Enter',ctrlKey,preventDefault(){}})
    const cmd=actions.at(-1)
    assert.equal(cmd.Action,ctrlKey?'steer':'enqueueFollow')
    assert.equal(cmd.Request.Model,ctrlKey?undefined:'next-model')
    assert.equal(cmd.Request.Effort,ctrlKey?undefined:'high')
  }
})

test('引导前后的进度说明在运行和完成后均保持顺序',async()=>{
  const {vm,push}=panel()
  const events=[1,3,5].map(n=>({ID:String(n),Kind:'commentary',Detail:'进度'+n,StartedAt:n,Status:'done'}))
  const messages=[{At:0,Label:'你',User:true,Body:'初始问题'},...[2,4].map(n=>({At:n,Label:'你 · 引导',User:true,Body:'补充'+n}))]
  for(const live of [true,false]){
    push([{...vm.active,Status:live?'进行中':'已完成',Activities:live?events:[],Messages:live?messages:[...messages,{Label:'Codex',Body:'完成',Activities:events}]}])
    if(!live) vm.toggleProcess(3)
    const html=await renderPanel(vm)
    const offsets=['进度1','补充2','进度3','补充4','进度5'].map(text=>html.indexOf(text))
    assert.equal((html.match(/class="steerBadge"/g)||[]).length,2)
    assert.match(html,/引导<\/span>补充2/)
    assert.doesNotMatch(html,/你 · 引导/)
    assert.doesNotMatch(html,/<summary>执行过程/)
    assert.ok(offsets.every((offset,i)=>offset>=0&&(!i||offset>offsets[i-1])),String(offsets))
    assert.match(html,/replyToggle.*收起执行过程/s)
    if(live) vm.liveExpanded=false
    else vm.toggleProcess(3)
    const folded=await renderPanel(vm)
    assert.doesNotMatch(folded,/进度[135]/)
    assert.match(folded,/补充2.*补充4.*展开执行过程/s)
  }
})

test('带附件的引导兼容旧历史，分段计时与活动和审批顺序保持一致',async()=>{
  const {vm,push}=panel()
  const start=Date.now()-45000
  const Messages=[
    {At:start,Label:'你',User:true,Body:'开始'},
    {At:start+5000,Label:'权限审批',Body:'允许'},
    {At:start+10000,Label:'你 · 引导 · 附件 a.txt',User:true,Body:'第一段'},
    {At:start+25000,Label:'你 · 附件 b.txt',User:true,Body:'第二段',Steer:true}
  ]
  const Activities=[1,16,30].map(n=>({Kind:'commentary',ID:String(n),Detail:'进度'+n,StartedAt:start+n*1000,Status:'done'}))
  push([{...vm.active,Status:'进行中',Started:start,Messages,Activities}])
  const html=await renderPanel(vm)
  assert.equal((html.match(/class="steerBadge"/g)||[]).length,2)
  assert.match(html,/工作了 10 秒.*进度1.*a\.txt.*第一段.*继续工作了 15 秒.*进度16.*b\.txt.*第二段.*进度30/s)
  assert.equal(vm.timeline.started,start+25000)
  push([{...vm.active,Status:'已完成',Activities:[],Messages:[...Messages,{At:start+45000,Label:'Codex',Body:'结束'}]}])
  assert.match(await renderPanel(vm),/继续工作了 20 秒/)
})

test('排队按新消息点名协作者，审批时忽略过期的立即补充能力',async()=>{
  for(const Lead of ['Codex','Antigravity']){
    const {vm,push,actions}=panel()
    const s={...vm.active,Lead,SendID:5,CanSteer:true,Status:'待确认',Approval:'等待操作',ApprovalID:'a'}
    push([s])
    vm.draft.text='补充'
    assert.equal(vm.defaultSteer,false)
    assert.doesNotMatch(vm.composerAction.title+vm.followKeys,/立即补充/)
    vm.keydown({key:'Enter',ctrlKey:true,preventDefault(){}})
    assert.ok(!actions.some(a=>a.Action==='steer'))
    push([{...s,Status:'进行中',Approval:'',ApprovalID:''}])
    const agent=Lead==='Codex'?'Antigravity':'Codex'
    vm.draft.text='@'+agent+' 和 @Claude Code 请协助'
    assert.equal(vm.defaultSteer,false)
    vm.keydown({key:'Enter',preventDefault(){}})
    assert.equal(actions.at(-1).Action,'enqueueFollow')
    assert.equal(actions.at(-1).Request.Helper,agent)
    assert.equal(actions.at(-1).Request.Second,'Claude Code')
    assert.equal(actions.at(-1).Request.Lead,Lead)
  }
})

test('多次引导按段计时，审批不重置耗时，完成后保留各段时间',async()=>{
  const {vm,push}=panel()
  const start=Date.now()-63500
  const messages=[
    {At:start,Label:'你',User:true,Body:'开始'},
    {At:start+10000,Label:'你 · 引导',User:true,Body:'第一次'},
    {Label:'权限审批',Body:'允许'},
    {At:start+30000,Label:'你 · 引导',User:true,Body:'第二次'},
    {Label:'交互提问',Body:'已回答'}
  ]
  const s={...vm.active,Started:start,Status:'进行中',Messages:messages,Activities:[]}
  push([s])
  for(const live of [true,false]){
    if(!live) push([{...s,Status:'已完成',Messages:[...messages,{At:start+63500,Millis:63500,Label:'Codex',Body:'完成'}]}])
    const html=await renderPanel(vm)
    assert.match(html,/开始.*>工作了 10 秒.*第一次.*>继续工作了 20 秒.*第二次/s)
    assert.match(html,live ? /第二次.*class="replyTime live" title="本次补充后的耗时">00:33</s : /第二次.*>继续工作了 33 秒</s)
  }
})

test('立即引导确认前保留草稿，失败后可改为排队', async () => {
  const {vm, push, actions} = panel()
  const a = {...vm.active, Status:'进行中', SendID:8, CanSteer:true}
  push([a])
  // 等待切换会话触发的额度刷新，避免把它当成提交后的引导命令。
  await vue.nextTick()
  vm.chooseMode('auto')
  vm.draft.text='调整方向'
  vm.keydown({key:'Enter',ctrlKey:true,preventDefault(){}})
  assert.match(vm.followHint,/正在发送给当前任务/)
  const cmd = actions.at(-1)
  assert.equal(cmd.Action,'steer')
  assert.equal(cmd.SendID,8)
  assert.equal(vm.draft.text,'调整方向')
  push([{...a,SteerID:cmd.FollowID,SteerError:'未确认'}])
  assert.equal(vm.draft.text,'调整方向')
  vm.keydown({key:'Enter',preventDefault(){}})
  assert.match(vm.followHint,/正在加入队列/)
  assert.equal(actions.at(-1).Action,'enqueueFollow')
  assert.equal(actions.at(-1).NextPermission,'auto')
  assert.equal(actions.at(-1).Request.Permission,'auto')
  assert.equal(actions.at(-1).Request.Write,true)
})

test('权限菜单按主 Agent 收窄，计划不会继承完全访问', () => {
  for (const lead of ['Codex','Claude Code','Antigravity']) {
    const {vm,actions}=panel()
    vm.active.Lead=lead
    assert.deepEqual(Array.from(vm.permissionOptions,x=>x.id),lead==='Claude Code'?['read','auto','full']:['read','review','auto','full'])
    vm.chooseMode('full')
    vm.draft.text='修改项目'
    vm.send(vm.active)
    assert.equal(actions.at(-1).Request.Permission,'full')
    assert.equal(actions.at(-1).Request.Write,true)
  }
  const {vm,actions}=panel()
  vm.chooseMode('full')
  vm.draft.plan=true
  vm.draft.text='制定计划'
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.Permission,'')
  assert.equal(actions.at(-1).Request.Write,false)
})

test('Antigravity 选中预热不发送草稿，离开时撤销未触发的预热',async()=>{
  const timers=new Map()
  const {vm,actions,window}=panel(undefined,{
    setTimeout(fn,ms){timers.set(ms,fn);return ms},
    clearTimeout(id){timers.delete(id)},
  })
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},AgyCurrent:'a'.repeat(64)})
  vm.active.Lead='Antigravity'
  vm.draft.text='这是草稿'
  await vue.nextTick()
  assert.ok(timers.has(300))
  vm.active.Lead='Codex'
  await vue.nextTick()
  assert.equal(timers.has(300),false)
  vm.active.Lead='Antigravity'
  await vue.nextTick()
  timers.get(300)()
  const cmd=actions.find(v=>v.Action==='warmAgy')
  assert.equal(cmd.ID,vm.active.ID)
  assert.equal(cmd.Request.Project,vm.active.Project)
  assert.equal('Prompt' in cmd.Request,false)
  assert.equal(actions.some(v=>v.Action==='send'),false)
})

test('Antigravity ACP 只展示服务端可用的模型能力，保留只读默认与独立审核',async()=>{
  const {vm,window,actions}=panel()
  const catalog={Models:['gemini-4-hydrogen'],Image:true,Auto:false,Efforts:{'':['low','high'],'gemini-4-hydrogen':['low','high']}}
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},AgyCatalog:catalog})
  vm.active.Lead='Antigravity'
  assert.equal(vm.selectedPermission.id,'read')
  assert.equal(vm.canImage,true)
  assert.deepEqual(Array.from(vm.choices('Antigravity')),catalog.Models)
  assert.deepEqual(Array.from(vm.effortOptions('Antigravity','')),['low','high'])
  assert.deepEqual(Array.from(vm.effortOptions('Antigravity','unknown')),[])
  vm.chooseMode('auto')
  assert.equal(vm.selectedPermission.id,'read')
  vm.chooseMode('review')
  assert.equal(vm.selectedPermission.id,'review')
  vm.draft.text='@Codex 只读协作'
  assert.equal(vm.canImage,false)
  vm.draft.text='检查当前文件'
  vm.draft.images.push('data:image/png;base64,abc')
  vm.draft.ae='high'
  vm.send(vm.active)
  const q=actions.at(-1).Request
  assert.equal(q.Review,true)
  assert.equal(q.Write,false)
  assert.equal(q.AgyEffort,'high')
  assert.equal(q.ImageURL,'data:image/png;base64,abc')
  assert.equal(q.FastTier,'')
})

test('Antigravity 自动编辑需要对应能力，压缩保留草稿与当前权限',()=>{
  const {vm,window,actions}=panel()
  const catalog={Models:['m'],Image:true,Auto:false,AcceptEdits:true,Efforts:{}}
  const s={...vm.active,Lead:'Antigravity',Native:true,Messages:[],SendID:1}
  const push=()=>window.receiveWorkspace({Chats:[s],State:{Projects:[{ID:'p'}]},AgyCatalog:{...catalog}})
  push()
  vm.chooseMode('accept-edits')
  assert.equal(vm.selectedPermission.id,'accept-edits')
  vm.draft.text='保留我的草稿'
  catalog.AcceptEdits=false
  push()
  assert.equal(vm.selectedPermission.disabled,true)
  vm.send(vm.active)
  assert.ok(!actions.some(a=>a.Action==='send'))
  assert.equal(vm.draft.text,'保留我的草稿')
  catalog.AcceptEdits=true
  push()
  vm.compact(vm.active)
  const cmd=actions.at(-1)
  assert.equal(cmd.Request.Compact,true)
  assert.equal(cmd.Request.Write,false)
  assert.equal(cmd.Request.Prompt,undefined)
  assert.equal(vm.selectedPermission.id,'accept-edits')
  assert.equal(vm.draft.text,'保留我的草稿')
})

test('Google 账号目录移除 Neon 后忽略旧置顶，输入框和发送都使用 Helium',async()=>{
  for(const delayed of [false,true]){
    const {vm,window,actions}=panel()
    const neon='gemini-4-neon', helium='gemini-helium'
    const packet={Chats:[],State:{Projects:[{ID:'p'}]},AgyCurrent:'a',AgyAccounts:[{ID:'a',Label:'Google 账号 2'}],
      Stars:['Antigravity|'+helium],AgyCatalog:{Models:[helium,'gemini-4-hydrogen'],DefaultModel:helium}}
    window.receiveWorkspace(delayed?{...packet,AgyCatalog:undefined}:packet)
    Object.assign(vm.globalSettings.agent,{defaultLead:'Antigravity',defaultModels:{Antigravity:neon},
      defaultEfforts:{Antigravity:'high'},modelOrder:{favorites:['Antigravity|'+neon,'Codex|gpt-6.2-sol']}})
    vm.create('p')
    vm.draft.text='检查当前文件'
    if(delayed)window.receiveWorkspace(packet)
    assert.equal(vm.draft.agy,helium)
    assert.equal(vm.draft.ae,'')
    assert.match(await renderPanel(vm),/class="modelTriggerName">Gemini Helium</)
    vm.send(vm.active)
    assert.equal(actions.at(-1).Request.AgyModel,helium)
  }
})

test('Antigravity 新草稿优先可用收藏，目录迟到也生效，手选模型不被刷新覆盖',()=>{
  for(const delayed of [false,true]){
    const {vm,window}=panel()
    const neon='gemini-4-neon', helium='gemini-helium'
    const packet={Chats:[],State:{Projects:[{ID:'p'}]},Stars:['Antigravity|missing','Antigravity|'+helium],
      AgyCatalog:{Models:[neon,helium],DefaultModel:neon}}
    window.receiveWorkspace(delayed?{...packet,AgyCatalog:undefined}:packet)
    vm.create('p','','',false,'Antigravity')
    if(delayed)window.receiveWorkspace(packet)
    assert.equal(vm.draft.agy,helium)
    assert.equal(vm.effectiveModel('Antigravity'),helium)
    vm.pickModel('Antigravity',neon)
    window.receiveWorkspace(packet)
    assert.equal(vm.draft.agy,neon)
    window.receiveWorkspace({...packet,Stars:['Antigravity|missing']})
    vm.create('p','','',false,'Antigravity')
    assert.equal(vm.draft.agy,neon)
  }
})

test('Antigravity 新会话跟随当前账号偏好，切号不发送原会话草稿',async()=>{
  const {vm,window,actions}=panel()
  const account={ID:'a',Label:'工作',Model:'gemini',Effort:'high'}
  const packet={Chats:[],State:{Projects:[{ID:'p'}]},AgyAccounts:[account],AgyCurrent:'a',
    Stars:['Antigravity|other'],
    AgyCatalog:{Models:['other','gemini'],Efforts:{gemini:['high']},Auto:false,AcceptEdits:true}}
  window.receiveWorkspace(packet)
  vm.create('p','','',false,'Antigravity')
  assert.equal(vm.draft.agy,'gemini')
  assert.equal(vm.draft.ae,'high')
  assert.equal(vm.agyName,'工作')
  vm.openAgentHub()
  const hub=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
  assert.match(hub,/账号名称[\s\S]*工作[\s\S]*已登录[\s\S]*可用模型/)
  assert.doesNotMatch(hub,/Google 共享|当前会话|全部账号|hubNav|官方终端登录|更多设置|agyConfigPanel|<details|<dialog|保存当前账号|默认模型与收藏|全局默认模型|用此账号新建会话|agy-swap/)
  vm.agentHubOpen=false
  vm.agyName='工作2'
  await vm.saveAgyAccount()
  assert.equal(actions.at(-1).AgyAccount.Label,'工作2')
  const old={...vm.active,SendID:4,AgyProfile:'a',Native:true}
  window.receiveWorkspace({...packet,Chats:[old],AgyCurrent:'b'})
  vm.select(old)
  vm.draft.text='不能发给新账号'
  vm.send(vm.active)
  assert.match(vm.notice,/请重新登录.*工作/)
  assert.equal(vm.draft.text,'不能发给新账号')
  assert.ok(!actions.some(a=>a.Action==='send'))
  window.receiveWorkspace({...packet,Chats:[old]})
  vm.chooseMode('accept-edits')
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.Permission,'accept-edits')
  assert.equal(actions.at(-1).Request.Write,true)
  assert.equal(actions.at(-1).Request.Review,false)
})

test('Antigravity 和 Codex 重置后保持只读，不能继承完全访问',()=>{
  for (const lead of ['Antigravity','Codex']) {
    const {vm,actions}=panel()
    Object.assign(vm.globalSettings.agent,{defaultLead:'Codex',defaultWrite:true,defaultFull:true})
    vm.active.Lead=lead
    vm.chooseMode('read')
    const old=vm.active.ID
    vm.resetSession()
    assert.notEqual(vm.active.ID,old)
    assert.equal(vm.active.Lead,lead)
    assert.equal(vm.selectedPermission.id,'read')
    assert.equal(vm.draft.fullFor,undefined)
    vm.draft.text='只读查看'
    vm.send(vm.active)
    const q=actions.at(-1).Request
    assert.equal(q.Write,false)
    assert.equal(q.Review,false)
    assert.equal(q.Permission,'')
  }
})

test('Antigravity 旧模型的会话、收藏、最近和偏好按目录合并，独立同名模型优先',()=>{
  const {vm,window,actions}=panel()
  const base='gemini-4-neon', old=base+'-high'
  const AgyCatalog={Models:[base,'carbon','custom','custom-low'],Efforts:{[base]:['low','high'],carbon:['low'],custom:['low']},Auto:false}
  const pref=vm.globalSettings.agent
  pref.defaultLead='Antigravity'
  pref.defaultModels.Antigravity=old
  pref.recentModels.Antigravity=[old,base]
  const s={...vm.active,Lead:'Antigravity',AgyModel:old,Native:true,SendID:11}
  vm.draft.agy=old
  const p={ID:'p',DefaultModels:{Antigravity:'carbon'}}
  window.receiveWorkspace({Chats:[s],State:{Projects:[p]},AgyCatalog, Stars:['Antigravity|'+old,'Antigravity|'+base,'Antigravity|custom-low']})
  assert.equal(vm.draft.agy,base)
  assert.equal(vm.draft.ae,'high')
  assert.equal(vm.favorite('Antigravity',base),true)
  assert.equal(vm.favorite('Antigravity','custom-low'),true)
  assert.equal(vm.choices('Antigravity').includes(old),false)
  vm.draft.text='继续'
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.AgyModel,base)
  vm.create('p')
  assert.equal(vm.draft.agy,'carbon')
  assert.equal(vm.draft.ae,'')
  vm.create('other')
  assert.equal(vm.draft.agy,base)
  assert.equal(vm.draft.ae,'high')
})

test('Antigravity 多选问题与自由补充按题号提交，切换问题后清空选择',async()=>{
  const {vm,push,actions}=panel()
  const item={...vm.active,Lead:'Antigravity',Status:'待确认',Approval:'问题',ApprovalID:'ask-1',
    Interaction:{Questions:[{ID:'q1',Header:'颜色',Question:'选择',Multi:true,IsOther:true,Options:[{Label:'红'},{Label:'蓝'}]},{ID:'q2',Question:'备注'}]}}
  push([item])
  const html=await renderPanel(vm)
  assert.match(html,/Antigravity 等待你的回答/)
  assert.match(html,/可多选/)
  vm.checkedReplies[0].push('红','蓝')
  assert.equal(vm.complete,false)
  vm.replies[0]='绿'
  vm.replies[1]='下一题'
  await vm.answerQuestions()
  assert.deepEqual(Array.from(actions.at(-1).Answers),['红、蓝、绿','下一题'])
  push([{...item,ApprovalID:'ask-2'}])
  assert.equal(vm.complete,false)
  assert.equal(vm.checkedReplies[0].length,0)
})

test('Antigravity ACP 刷新后自动模式不可用时保留草稿，不改变已有权限',()=>{
  const {vm,window,actions}=panel()
  const catalog={Models:['gemini'],Image:false,Auto:true,Efforts:{}}
  const refresh=()=>window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},AgyCatalog:{...catalog}})
  refresh()
  vm.active.Lead='Antigravity'
  vm.chooseMode('auto')
  vm.draft.text='修改文件'
  assert.equal(vm.selectedPermission.id,'auto')
  catalog.Auto=false
  refresh()
  assert.ok(!vm.permissionOptions.some(o=>o.id==='auto'))
  assert.ok(!vm.subtaskPermissionOptions(vm.active).some(o=>o.id==='auto'))
  assert.equal(vm.selectedPermission.disabled,true)
  assert.equal(vm.canImage,false)
  vm.send(vm.active)
  assert.match(vm.notice,/未提供自动模式/)
  assert.equal(vm.draft.text,'修改文件')
  assert.ok(!actions.some(a=>a.Action==='send'))
  vm.chooseMode('review')
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.Review,true)
})

test('Antigravity ACP 审批显示正确来源，当前轮次可立即补充',async()=>{
  const {vm,push,actions}=panel()
  const s={...vm.active,Lead:'Antigravity',SendID:7,Status:'待确认',ApprovalID:'1',Approval:'允许操作',Interaction:{FileChange:{Files:[],Total:1}}}
  push([s])
  const html=await renderPanel(vm)
  assert.match(html,/Antigravity 请求修改文件/)
  assert.doesNotMatch(html,/Codex 请求修改文件/)
  push([{...s,Status:'进行中',Approval:'',Interaction:null,CanSteer:true}])
  vm.draft.text='先看测试'
  await vm.enqueueFollow(vm.active,true)
  assert.equal(actions.at(-1).Action,'steer')
  assert.equal(actions.at(-1).SendID,7)
  assert.equal(actions.at(-1).Request.Prompt,'先看测试')
})

test('Codex 只读不占写入权限，审核和自动可以切回', () => {
  for (const mode of ['read','review','auto']) {
    const {vm,actions}=panel()
    vm.chooseMode('read')
    vm.chooseMode(mode)
    vm.draft.text='查看文件'
    vm.send(vm.active)
    assert.equal(actions.at(-1).Request.Write,mode==='auto')
    assert.equal(actions.at(-1).Request.Review,mode==='review')
  }
})

test('运行中修改权限按新排队消息生效',async()=>{
  for(const mode of ['read','review','auto','full']){
    const {vm,push,actions}=panel()
    push([{...vm.active,Status:'进行中',SendID:8}])
    vm.chooseMode('auto')
    vm.chooseMode(mode)
    assert.equal(vm.selectedPermission.id,mode)
    if(mode==='full'){
      const closed=await renderPanel(vm)
      assert.doesNotMatch(closed,/class="permissionTrigger"/)
      const trigger=closed.match(/class="chipBtn modelTrigger[^]*?<\/button>/)[0]
      assert.doesNotMatch(trigger,/fullAccessShield|chevIcon/)
      vm.toggleAgentPopover()
      assert.match(await renderPanel(vm),/class="agentPopover modelPicker"[^]*?class="permissionTrigger"[^]*?访问权限[^]*?完全访问/)
      vm.togglePermissionPopover()
      const html=await renderPanel(vm)
      const pop=html.match(/class="pickerPermView"[^]*?<\/section>/)?.[0] || ''
      assert.match(pop,/pickerBackBtn[\s\S]*permissionOptionRow active full[\s\S]*完全访问/)
      assert.doesNotMatch(pop,/disabled|permissionBusyHint|仅影响后续新任务/)
      assert.doesNotMatch(html,/class="pickerPermissions"|class="permissionBadge|class="permissionPopover"/)
      vm.closePopovers()
    }
    vm.draft.text='下一轮'
    await vm.enqueueFollow(vm.active)
    // 用量刷新可能紧随入队命令，只校验本次排队消息的权限。
    const cmd=actions.findLast(a=>a.Action==='enqueueFollow')
    assert.ok(cmd)
    assert.equal(cmd.NextPermission,mode)
    assert.equal(cmd.Request.Write,['auto','full'].includes(mode))
    assert.equal(cmd.Request.Review,mode==='review')
  }
})

test('排队消息继承完全访问并显示权限', async () => {
  const {vm, push, actions} = panel()
  vm.chooseMode('full')
  vm.draft.text = '开始'
  vm.send(vm.active)
  const {SendID} = actions.at(-1)
  push([{...vm.active, Status:'进行中', SendID}], SendID)
  await vue.nextTick()
  vm.draft.text = '编译'
  assert.equal(vm.queueMode, '完全访问')
  await vm.enqueueFollow(vm.active)
  assert.equal(actions.at(-1).Action, 'enqueueFollow')
  assert.equal(actions.at(-1).Request.Write, true)
  assert.equal(actions.at(-1).Request.Permission, 'full')
})

test('追加任务只提交一次，切走仍由后台调度且保留新草稿', () => {
  const {vm, push, actions} = panel()
  const a = {...vm.active, Status:'进行中', SendID:8}
  push([a])
  vm.draft.text = '接着复核'
  vm.enqueueFollow(vm.active)
  const cmd = actions.at(-1)
  assert.equal(cmd.Action, 'enqueueFollow')
  assert.equal(cmd.Request.Write, false)
  assert.equal(cmd.Request.Prompt, '接着复核')
  vm.draft.text = '之后的草稿'
  vm.create('p')
  push([{...a, Follows:[{ID:cmd.FollowID, Prompt:cmd.Request.Prompt, Paused:false}]}])
  assert.equal(vm.follow[a.ID][0].Paused, false)
  push([{...a, Status:'等待中', SendID:cmd.FollowID}])
  assert.equal(actions.filter(c => c.Action === 'send').length, 0)
  vm.select(vm.saved[0])
  assert.equal(vm.draft.text, '之后的草稿')
})

test('失败、停止、超时后仅手动恢复或取消队首', () => {
  for (const Status of ['失败','超时','已停止']) {
    const {vm, push, actions} = panel()
    const a = {...vm.active, Status, SendID:8, Follows:[{ID:9, Paused:true, Prompt:'继续'}]}
    push([a])
    assert.equal(vm.follow[a.ID][0].Paused, true)
    vm.resumeFollow(a.ID)
    assert.equal(actions.at(-1).Action, 'resumeFollow')
    vm.removeFollow(a.ID, true)
    assert.equal(actions.at(-1).Action, 'cancelFollow')
    assert.equal(actions.at(-1).FollowID, 9)
    assert.equal(vm.draft.text, '继续')
  }
})

test('引用 Diff 行不自动发送',()=>{
 const {vm,actions,window}=panel()
 const s={...vm.active}
 window.receiveWorkspace({Chats:[s],State:{Projects:[{ID:'p'}]},Review:{Session:s.ID,Project:'p',Mode:'work',Path:'a.ts',Patch:'@@ -1 +4 @@\n-old\n+new\n'}})
 vm.draft.text='保留'
 vm.quoteLine(2)
 assert.match(vm.draft.text,/保留.*a.ts.*第 4 行.*new/s)
 assert.equal(actions.filter(c=>c.Action==='send').length,0)
})

test('分支请求绑定消息位置，返回后选择新会话，保留原草稿',async()=>{
 const {vm,push,actions}=panel()
 const s={...vm.active,SendID:9,Messages:[{User:true,Body:'问题',Context:true}]}
 push([s])
 await vue.nextTick()
 vm.draft.text='原草稿'
 await vm.forkAt(0)
 const cmd=actions.at(-1)
 assert.equal(cmd.Action,'fork')
 assert.equal(cmd.SendID,9)
 push([s,{...s,ID:cmd.ForkID,ForkOf:s.ID,SendID:0}])
 assert.equal(vm.current,cmd.ForkID)
 assert.equal(vm.draft.write,false)
 vm.select(s)
 assert.equal(vm.draft.text,'原草稿')
})

test('任务只填入草稿，勾选进度发送清单版本',async()=>{
 const {vm,push,actions}=panel()
 push([{...vm.active,PlanID:'v1',Steps:[{Text:'检查依赖',Done:false}]}])
 vm.draft.write=true
 await vm.stepAt(0,true)
 assert.match(vm.draft.text,/检查依赖/)
 assert.equal(vm.draft.write,false)
 await vm.stepAt(0)
 assert.equal(actions.at(-1).PlanID,'v1')
 assert.equal(actions.filter(a=>a.Action==='send').length,0)
})

test('日志在对应项目新建独立只读草稿，不会自动发送',()=>{
 const {vm,window,actions}=panel()
 const prev=vm.active.ID
 vm.draft.text='保留'
 window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'},{ID:'q'}],Select:'q',LogDraft:'error 42'}})
 assert.notEqual(vm.active.ID,prev)
 assert.equal(vm.active.Project,'q')
 assert.equal(vm.draft.write,false)
 assert.match(vm.draft.text,/error 42/)
 assert.equal(actions.filter(a=>a.Action==='send').length,0)
})

test('切换任务丢弃过期日志，关闭面板后停止订阅',()=>{
  const {vm,window,actions}=panel()
  const Tasks={p:[{ID:'dev',Name:'运行',Service:true,Favorite:true,Info:{}},{ID:'build',Name:'构建',Service:false,Info:{}}]}
  window.receiveDesktop({Tasks})
  vm.inspectProject('p','','start')
  assert.equal(actions.at(-1).Desktop.Task,'dev')
  vm.inspectProject('p','build')
  window.receiveDesktop({Tasks,Watch:'dev',Log:'other'})
  assert.equal(vm.logText,'')
  window.receiveDesktop({Tasks,Watch:'build',Log:'OK\nERROR: test'})
  vm.errorsOnly=true
  assert.equal(vm.logText,'ERROR: test')
  vm.toggleDock()
  assert.equal(actions.at(-1).Desktop.Watch,'')
})

test('项目终端仅在明确提交时发送命令，切换时保留各自输入',()=>{
  const {vm,actions}=panel()
  vm.inspectProject('p','','console')
  assert.equal(actions.at(-1).Desktop.Op,'sync')
  vm.shellInput.p='echo sample'
  vm.submitLine()
  assert.equal(actions.at(-1).Desktop.Line,'echo sample')
  assert.equal(actions.at(-1).Desktop.Console,'p')
  assert.equal(vm.shellInput.p,'')
})

test('Markdown 渲染支持代码块与表格，并严格拦截 HTML 和脚本注入', () => {
  const { vm } = panel()
  const md = '# 标题\n\n<script>alert(1)</script>\n\n[危险](javascript:alert(1)) [安全](https://example.com)\n\n```ts\nconst x = 1 < 2\n```\n\n| 列A | 列B |\n|---|---|\n| 值1 | 值2 |'
  const html = vm.renderMarkdown(md)
  assert.match(html, /<h1 class="mdH1">标题<\/h1>/)
  assert.doesNotMatch(html, /<script>/)
  assert.match(html, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/)
  assert.doesNotMatch(html, /href="javascript:/i)
  assert.match(html, /href="https:\/\/example\.com"/)
  assert.match(html, /codeCopyBtn/)
  assert.match(html, /<table class="mdTable">/)
  assert.match(html, /class="tableCopyBtn [^"]+" title="复制表格" aria-label="复制表格"><svg .*?<\/svg><\/button>/)
})

// 验证点击表格按钮时只复制所在表格的显示内容。
test('对话复制表格保留表头和空列，按制表符分列', async () => {
  const { vm, sandbox } = panel()
  let copied
  sandbox.navigator = { clipboard: { writeText: async text => { copied = text } } }
  const rows = [['名称', '备注', '数量'], ['苹果', '', '2'], ['梨', '第一行\n第二行', '3']]
    .map(values => ({ cells: values.map(innerText => ({ innerText })) }))
  const block = { querySelector: s => s === 'table' ? { rows } : null }
  const button = { closest: s => s === '.mdTableBlock' ? block : null }
  await vm.onHistoryClick({ target: { closest: s => s === '.tableCopyBtn' ? button : null } })
  assert.equal(copied, '名称\t备注\t数量\n苹果\t\t2\n梨\t第一行 第二行\t3')
})

test('ANSI 日志渲染着色、错误高亮和双栏分屏独立刷新', () => {
  const { vm, window, actions } = panel()
  const Tasks = {
    p: [
      { ID: 'dev', Name: '前端', Service: true, Favorite: true, Info: { pid: 100, cpu: 1, memory: 20, seconds: 10, ports: [5173] } },
      { ID: 'api', Name: '后端', Service: true, Favorite: true, Info: { pid: 101, cpu: 2, memory: 40, seconds: 20, ports: [8080] } },
    ],
  }
  window.receiveDesktop({ Tasks })
  vm.inspectProject('p', 'dev')
  vm.toggleLogSplit()
  assert.equal(vm.logSplit, true)
  assert.equal(vm.secondTaskID, 'api')
  assert.equal(actions.at(-1).Desktop.Watch2, 'api')
  window.receiveDesktop({ Tasks, Watch: 'dev', Log: '\x1b[32mREADY\x1b[0m\n\x1b[31mERROR: boom\x1b[0m', LogSeq: 5, Watch2: 'api', Log2: 'API OK', LogSeq2: 2 })
  assert.equal(vm.renderedLog1.errorCount, 1)
  assert.match(vm.renderedLog1.html, /ansi-green/)
  assert.match(vm.renderedLog1.html, /log-err/)
  assert.equal(vm.logText2, 'API OK')
  // SSE 推送不应提前解除正在进行的服务按钮锁定状态。
  vm.inspectProject('p', 'dev', 'restart')
  assert.equal(vm.pendingService, true)
  window.receiveDesktop({ Tasks }, true)
  assert.equal(vm.pendingService, true)
})

test('一键重置会话保留原主 Agent，并正确维护环境变量脱敏与双向同步', () => {
  const { vm } = panel()
  vm.active.Lead = 'Claude Code'
  const prevID = vm.active.ID
  vm.resetSession()
  assert.notEqual(vm.active.ID, prevID)
  assert.equal(vm.active.Lead, 'Claude Code')
  assert.equal(vm.draft.text, '')
  vm.settingsDraft = { id: 'p', name: 'Demo', dir: 'D:\\demo', env: 'API_TOKEN=secret123\nPORT=3000', opener: '', runtime: { java: '', node: '', manager: '' }, tasks: [] }
  vm.envMode = 'raw'
  vm.switchEnvMode('table')
  assert.equal(vm.envRows.length, 2)
  assert.equal(vm.envRows[0].secret, true)
  assert.equal(vm.envRows[0].revealed, false)
  assert.equal(vm.envRows[1].secret, false)
  vm.addEnvRow()
  vm.envRows[2].key = 'NODE_ENV'
  vm.envRows[2].value = 'development'
  vm.switchEnvMode('raw')
  assert.match(vm.settingsDraft.env, /NODE_ENV=development/)
})

test('对话空白处右键在搜索前提供当前项目操作', () => {
  for (const pid of [0,123]) {
    const {vm,window,actions}=panel()
    vm.create('p')
    window.receiveDesktop({Tasks:{p:[{ID:'dev',Name:'启动前端',Info:{pid}}]}})
    vm.openGlobalContextMenu({clientX:10,clientY:10,preventDefault(){}})
    const labels=Array.from(vm.ctxMenu.items.filter(i=>!i.divider),i=>i.label)
    assert.deepEqual(labels.slice(0,4),[pid?'停止':'运行','终端','Git','搜索历史对话'])
    vm.runContextItem(vm.ctxMenu.items[0])
    const cmd=actions.at(-1).Desktop
    assert.deepEqual([cmd.Project,cmd.Task,cmd.Op],['p','dev',pid?'stop':'start'])
  }
})

test('项目、会话和消息右键菜单分别绑定对应操作',()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'甲'},{ID:'q',Name:'乙'}]}})
  vm.create('p')
  const e={clientX:12,clientY:20}
  const item=label=>vm.ctxMenu.items.find(i=>i.label===label)
  vm.openProjectContextMenu(e,{ID:'q',Name:'乙'})
  assert.ok(item('Git') && item('查看运行日志') && item('项目设置…'))
  assert.ok(!item('草稿箱'))
  vm.runContextItem(item('项目文件'))
  assert.equal(vm.project.ID,'q')
  assert.equal(vm.fileDrawerOpen,true)
  vm.openSessionContextMenu(e,vm.active)
  assert.ok(item('关闭草稿') && !item('项目文件'))
  const msg={Body:'内容',User:true}
  vm.active.Messages=[msg]
  vm.openMessageContextMenu(e,msg,0)
  assert.ok(item('复制整条消息') && item('查找会话') && !item('项目设置…'))
  vm.openMessageContextMenu(e)
  assert.ok(!item('草稿箱') && !item('复制整条消息'))
  vm.runContextItem(item('查找会话'))
  assert.equal(vm.findOpen,true)
})

test('自定义右键菜单按项目、任务、全局场景生成动作，支持边角防溢出与 Esc 关闭', () => {
  const { vm, window, actions } = panel()
  window.innerWidth = 800
  window.innerHeight = 600
  const Tasks = {
    p: [
      { ID: 'dev', Name: '启动前端', Service: true, Favorite: true, HasLog: true, Info: { pid: 123, ports: [5173], cpu: 1, memory: 20, seconds: 10 } },
      { ID: 'build', Name: '编译', Service: false, HasLog: false, Info: {} },
    ],
  }
  window.receiveDesktop({ Tasks })
  // 项目右键在右下角边缘应自动回弹不溢出视口。
  vm.openProjectContextMenu({ clientX: 790, clientY: 590 }, { ID: 'p', Name: '项目' })
  assert.equal(vm.ctxMenu.open, true)
  assert.ok(vm.ctxMenu.x <= 800 - 228)
  assert.ok(vm.ctxMenu.y <= 600 - 40)
  assert.ok(vm.ctxMenu.items.some(i => !i.divider && i.label === '停止 启动前端'))
  // 任务右键仅保留低频上下文操作（不重复行内启停、重启与左键查看日志），多任务时包含分栏对比。
  vm.openTaskContextMenu({ clientX: 120, clientY: 120 }, 'p', Tasks.p[0])
  const taskLabels = vm.ctxMenu.items.filter(i => !i.divider).map(i => i.label)
  for (const dup of ['停止任务', '重启任务', '在主日志栏查看']) {
    assert.ok(!taskLabels.includes(dup), `任务右键不应重复行内明显操作：${dup}`)
  }
  const splitItem = vm.ctxMenu.items.find(i => !i.divider && i.label === '分栏对比日志')
  assert.ok(splitItem)
  assert.ok(vm.ctxMenu.items.some(i => !i.divider && i.label === '在浏览器打开 :5173'))
  assert.ok(vm.ctxMenu.items.some(i => !i.divider && i.label === '清空日志'))
  vm.runContextItem(splitItem)
  assert.equal(vm.ctxMenu.open, false)
  assert.equal(vm.logSplit, true)
  assert.equal(vm.secondTaskID, 'dev')
  // 全局右键应拦截原生浏览器菜单并允许 Esc 关闭。
  vm.servicesOpen = true
  let prevented = false
  vm.openGlobalContextMenu({ clientX: 50, clientY: 50, preventDefault() { prevented = true } })
  assert.deepEqual(Array.from(vm.ctxMenu.items.filter(i=>!i.divider),i=>i.label),['搜索历史对话','添加项目…',vm.servicesOpen?'返回对话工作台':'服务总览'])
  assert.equal(prevented, true)
  assert.equal(vm.ctxMenu.open, true)
  vm.paletteKey({ key: 'Escape', preventDefault() {} })
  assert.equal(vm.ctxMenu.open, false)
  assert.ok(actions.length > 0)
})

test('侧栏底部去除用量和重复运行胶囊，统一展示 Agent 管理与设置入口',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({State:{Projects:[{ID:'p',Name:'示例项目'}]},Selected:1,Chats:[{...vm.active,ID:1,Lead:'Codex',Project:'p',Status:'进行中'}],
    WeekTokens:[0,100,0,0,0,4000,2000],Limits:[
      {Agent:'Codex',Name:'每周',Remaining:80},{Agent:'Codex',Name:'5 小时',Remaining:1}
    ]})
  window.receiveDesktop({Tasks:{p:[{ID:'t1',Name:'dev',Info:{pid:1234,cpu:12.4,memory:256,ports:[8080]}}]}})
  vm.current=1
  assert.equal(vm.topUsage.tokens,2000)
  assert.equal(vm.runningAgents,1)
  assert.equal(vm.agentUsage.quota.remaining,1)
  assert.match(vm.agentUsage.quota.title,/每周 80%/)
  const html=await renderPanel(vm)
  const footer=html.match(/class="sideFooter"[^]*?<\/aside>/)[0]
  assert.doesNotMatch(footer,/今日|sideTrend|weekBars|sideUsage|sideQuota|sideRunning|agentEntry|settingsRow/)
  assert.match(footer,/class="navItem"[^>]*aria-label="Agent 管理"[^>]*>[\s\S]*?>\s*Agent 管理\s*</)
  assert.match(footer,/class="navItem"[^>]*aria-label="设置"[^>]*>[\s\S]*?>\s*设置\s*<[\s\S]*?class="sideFooterKbd"/)
  assert.doesNotMatch(html,/class="sideBottom"/)
  assert.match(html,/class="liveList"[\s\S]*?class="sideMetrics"[^>]*>12% · 256M</)
  vm.openAgentHub()
  assert.match((await renderPanel(vm)).match(/class="sideFooter"[^]*?<\/aside>/)[0],/class="navItem active"[^>]*aria-label="Agent 管理"/)
  vm.agentHubOpen=false
  vm.openGlobalSettings()
  assert.match((await renderPanel(vm)).match(/class="sideFooter"[^]*?<\/aside>/)[0],/class="navItem active"[^>]*aria-label="设置"/)
  vm.active.RelayID='relay'
  assert.equal(vm.agentUsage.quota,null)
  vm.saved[0].Status='待确认'
  assert.equal(vm.runningAgents,0)
})

test('底部状态栏用量按主 Agent 和账号隔离，仅展示倒计时并支持独立额度入口与次账号刷新',async()=>{
  const {vm,window,actions}=panel()
  const now=Date.now()
  window.receiveWorkspace({
    State:{Projects:[{ID:'p',Name:'示例项目'}]},Selected:1,
    Chats:[{...vm.active,ID:1,Lead:'Codex',Project:'p',Profile:'primary'}],
    WeekTokens:[0,0,0,0,0,0,1600000],
    TotalTokens:48200000,
    Configs:[
      {Name:'primary',Label:'主账号',Home:'C:/codex1'},
      {Name:'second',Label:'次账号',Home:'C:/codex2'},
    ],
  })
  vm.current=1
  vm.instances.profiles=['primary','second']
  vm.gitQuickStatus={IsRepo:true,Branch:'feat/sidebar-footer',Dirty:3,Staged:1,Ahead:2,Behind:0}
  vm.active.Stats=[
    {Agent:'Codex',ContextSize:100,ContextUsed:85},
    {Agent:'Claude Code',Tokens:{totalTokens:480}}
  ]
  vm.limits=[
    {Agent:'Codex',Name:'5 小时',Remaining:4,Reset:now+45*60_000-5000},
    {Agent:'Codex',Name:'每周',Remaining:97,Reset:now+(3*1440+50)*60_000-5000},
    {Agent:'Antigravity',Name:'Gemini Pro',Remaining:92,Reset:now+2*3600_000},
    {Agent:'Antigravity',Name:'Claude',Remaining:14,Reset:now+3600_000},
    {Agent:'Antigravity',Name:'Flash',Remaining:56,Reset:0},
    {Agent:'Antigravity',Name:'Claude 5h',Remaining:100,Reset:0}
  ]
  assert.equal(vm.topUsage.totalTokens,48200000)
  assert.equal(vm.topUsage.todayCompact,'今日 1.6M')
  assert.equal(vm.topUsage.totalLabel,'历史 48.2M')
  assert.equal(vm.agentUsage.windows[0].countdown,'45分钟后')
  assert.equal(vm.agentUsage.windows[0].critical,true)
  assert.equal(vm.agentUsage.windows[1].countdown,'3天50分后')
  assert.equal(vm.agentUsage.windows[1].critical,false)
  assert.match(vm.agentUsage.windows[0].title,/45分钟后重置（/)
  const html=await renderPanel(vm)
  assert.doesNotMatch(html,/class="composerUsage"/)
  const bar=html.split('class="appStatusBar"')[1].split('</footer>')[0]
  assert.match(bar,/class="statusGitBranch">feat\/sidebar-footer<[^]*?\+4[^]*?↑2[^]*?ctxBarFill tier85[^]*?85%/)
  const usageBtn=bar.split('class="usageDetails"')[1].split('</button>')[0]
  assert.match(usageBtn.replace(/<[^>]*>/g,''),/今日 1\.6M\s*历史 48\.2M\s*Token/)
  const quotaBtn=bar.split('class="quotaSummary"')[1].split('</button>')[0]
  assert.match(quotaBtn,/quotaRing low critical[^]*?class="quotaName">5 小时<[^]*?class="low critical">余 4%<[^]*?class="quotaTime">45分钟后<[^]*?class="quotaName">每周<[^]*?余 97%[^]*?class="quotaTime">3天50分后</)
  // 状态栏仅保留相对倒计时，不再渲染绝对日期时间和冗长“重置”后缀（绝对时间收在 title 中）。
  assert.doesNotMatch(quotaBtn,/quotaExact|quotaCountdown/)
  assert.equal(vm.agentUsage.windows.length,2)
  assert.equal(vm.canRefreshQuota,true)

  // 切换到次账号：隔离额度、到期窗口取消低额告警且不显示旧百分比，并支持点击刷新探测次账号。
  vm.active.Profile='second'
  assert.equal(vm.agentUsage.windows.length,0)
  assert.equal(vm.canRefreshQuota,true)
  vm.profileLimits={second:[
    {Agent:'Codex',Name:'每周',Remaining:70,Reset:now+(6*1440+22*60)*60_000-5000},
    {Agent:'Codex',Name:'已过期',Remaining:10,Reset:now-60_000},
  ]}
  assert.equal(vm.agentUsage.windows[0].remaining,70)
  assert.equal(vm.agentUsage.windows[0].countdown,'6天22小时后')
  assert.equal(vm.agentUsage.windows[1].countdown,'已重置')
  assert.equal(vm.agentUsage.windows[1].expired,true)
  assert.equal(vm.agentUsage.windows[1].low,false)
  assert.equal(vm.agentUsage.quota.remaining,70)
  const secondBar=(await renderPanel(vm)).split('class="quotaSummary"')[1].split('</button>')[0]
  assert.match(secondBar,/class="usageWindow expired"[^]*?class="quotaExpired">已重置</)
  assert.doesNotMatch(secondBar,/余 10%/)
  actions.length=0
  vm.refreshActiveQuota()
  assert.equal(actions.at(-1)?.Action,'probeProfile')
  assert.equal(actions.at(-1)?.Request?.Profile,'second')

  // Antigravity 存在 3 个及以上周期时全部直接平铺展示，不再折叠为 +N 徽标。
  vm.active.Lead='Antigravity'
  assert.equal(vm.agentUsage.windows.length,4)
  assert.deepEqual(Array.from(vm.agentUsage.windows,w=>w.name),['Gemini Pro','Claude','Flash','Claude 5h'])
  assert.equal(vm.agentUsage.windows[2].remaining,56)
  assert.equal(vm.agentUsage.windows[2].time,'')
  assert.equal(vm.agentUsage.windows[2].countdown,'')
  const agyBar=(await renderPanel(vm)).split('class="quotaSummary"')[1].split('</button>')[0]
  assert.match(agyBar,/class="quotaName">Gemini Pro<[^]*?class="quotaName">Claude<[^]*?class="quotaName">Flash<[^]*?class="quotaName">Claude 5h</)
  assert.doesNotMatch(agyBar,/quotaMore/)
  const chatToolsCSS=readFileSync(require.resolve('./styles/chat-tools.css'),'utf8')
  assert.match(chatToolsCSS,/\.appStatusBar:has\(\.usageWindow:nth-child\(3\)\)/)
  assert.match(chatToolsCSS,/grid-template-columns:\s*repeat\(2,\s*auto\)/)
  assert.doesNotMatch(chatToolsCSS,/\.quotaMore\b/)

  // Claude Code 无官方额度窗口时展示本会话消耗，未上报上下文用量时隐藏底栏上下文胶囊与多余分隔线。
  vm.active.Lead='Claude Code'
  assert.equal(vm.contextMeter.size,0)
  assert.equal(vm.agentUsage.windows.length,0)
  assert.equal(vm.canRefreshQuota,false)
  const claudeBar=(await renderPanel(vm)).split('class="appStatusBar"')[1].split('</footer>')[0]
  assert.doesNotMatch(claudeBar,/ctxMiniChip/)
  const leftBar=claudeBar.split('class="statusBarRight"')[0]
  assert.doesNotMatch(leftBar,/statusSep/)
  const usage=claudeBar.split('class="usageDetails"')[1].split('</button>')[0]
  assert.match(usage.replace(/<[^>]*>/g,''),/本会话 480\s*今日 1\.6M\s*历史 48\.2M\s*Token/)

  // 切换至服务总览时隐藏单会话分支、上下文与账号额度，保留全机今日与历史总量入口。
  vm.active.Lead='Codex'
  vm.active.Profile='primary'
  vm.servicesOpen=true
  const svcBar=(await renderPanel(vm)).split('class="appStatusBar"')[1].split('</footer>')[0]
  assert.doesNotMatch(svcBar,/statusGit|ctxMiniChip|quotaSummary|usageWindow|quotaRefresh/)
  assert.match(svcBar,/class="usageToday">今日 1\.6M</)
  assert.match(svcBar,/class="usageTotal">历史 48\.2M</)
})

test('顶栏实时用量摘要聚合今日 Token、上下文占比与额度告警', () => {
  const { vm, window } = panel()
  const now = Date.now()
  window.receiveWorkspace({
    State: { Projects: [{ ID: 'p1', Name: 'demo' }], Select: 'p1' },
    Selected: 10,
    Chats: [
      {
        ID: 10,
        Project: 'p1',
        Title: '排查问题',
        Status: '已完成',
        Lead: 'Codex',
        Stats: [
          {
            Agent: 'Codex',
            Model: 'gpt-5',
            Stage: 'run',
            At: now,
            Millis: 1200,
            USD: 0.045,
            Failed: false,
            Project: 'p1',
            Session: 10,
            ContextSize: 100000,
            ContextUsed: 84000,
            Tokens: { inputTokens: 10000, outputTokens: 2400, cachedInputTokens: 0, reasoningOutputTokens: 0, totalTokens: 12400 },
          },
        ],
        Messages: [{ Label: 'Codex', Body: 'ok', User: false }],
      },
    ],
    Limits: [{ Agent: 'Codex', Name: '5h', Remaining: 78.4, Reset: now + 3600000 }],
    Models: [],
    ProcessedSend: 0,
    Notice: '',
    ModelError: '',
  })
  assert.equal(vm.topUsage.tokens, 12400)
  assert.equal(vm.topUsage.ctx, 84)
  assert.equal(vm.topUsage.minQuota, 78)
  assert.equal(vm.topUsage.warn, true)
  assert.match(vm.topUsage.label, /今日 12\.4K/)
  assert.match(vm.topUsage.label, /上下文 84%/)
  assert.match(vm.topUsage.label, /余量 78%/)
})

test('原生窗口状态回调同步最大化标志并清理旧轮询依赖', async () => {
  const { vm, window } = panel()
  assert.equal(vm.framed, false)
  assert.equal(vm.maximized, false)
  assert.equal(typeof window.receiveWindowState, 'function')
  window.receiveWindowState(true)
  assert.equal(vm.maximized, true)
  window.receiveWindowState(false)
  assert.equal(vm.maximized, false)

  // 无边框非最大化时挂载顶部透明缩放热区，最大化时移除。
  vm.framed = true
  assert.match(await renderPanel(vm), /class="windowTopResize"/)
  window.receiveWindowState(true)
  assert.doesNotMatch(await renderPanel(vm), /class="windowTopResize"/)
})

test('模型名称格式化、思考强度文案与三方矢量图标展示专业一致', () => {
  const { vm } = panel()
  // OpenAI / Codex
  assert.equal(vm.formatModelName('gpt-5.3-codex', 'Codex'), 'GPT-5.3 Codex')
  assert.equal(vm.formatModelName('gpt-5.4-mini', 'Codex'), 'GPT-5.4 Mini')
  assert.equal(vm.formatModelName('gpt-6.3-astra', 'Codex'), 'GPT-6.3 Astra')
  assert.equal(vm.formatModelName('o4-mini', 'Codex'), 'o4-mini')
  assert.equal(vm.formatModelName('o3-pro', 'Codex'), 'o3 Pro')
  // Anthropic / Claude Code
  assert.equal(vm.formatModelName('sonnet', 'Claude Code'), 'Claude Sonnet')
  assert.equal(vm.formatModelName('opus', 'Claude Code'), 'Claude Opus')
  assert.equal(vm.formatModelName('claude-sonnet-4-6', 'Claude Code'), 'Claude Sonnet 4.6')
  assert.equal(vm.formatModelName('claude-3-7-sonnet-20250219', 'Claude Code'), 'Claude 3.7 Sonnet')
  // Google / Antigravity
  assert.equal(vm.formatModelName('gemini-3.1-pro-high', 'Antigravity'), 'Gemini 3.1 Pro (High)')
  assert.equal(vm.formatModelName('gemini-4-neon', 'Antigravity'), 'Gemini 4 Neon')
  // Effort labels & icons
  assert.equal(vm.formatEffortLabel('xhigh'), 'Extra High · 极深')
  assert.equal(vm.formatEffortLabel('xhigh', false), 'Extra High')
  assert.equal(vm.formatEffortLabel('ultra', false), 'Ultra')
  assert.equal(vm.formatEffortShort('medium'), 'Med')
  for (const name of ['Codex', 'Claude Code', 'Antigravity']) {
    assert.match(vm.agentIconSvg(name), /^<svg viewBox="0 0 24 24"/)
    assert.ok(vm.agentMeta(name).vendor)
  }
  // 切换主 Agent 卡片时重置协作者与草稿强度
  vm.selectLead(vm.active, 'Claude Code')
  assert.equal(vm.active.Lead, 'Claude Code')
})

test('搜索保留分支位置，编辑与引用不会发送或覆盖草稿',()=>{
 const {vm,actions,push}=panel()
 push([{...vm.active,Messages:[{Body:'one'},{Body:'Two'}]}])
 vm.messageQuery='TWO'
 assert.equal(vm.matchingMessages[0].i,1)
 vm.draft.write=true
 vm.reuseMessage('编辑')
 vm.reuseMessage('替换')
 vm.reuseMessage('回复\n第二行',true)
 assert.equal(vm.draft.text,'编辑\n> 回复\n> 第二行\n')
 assert.equal(vm.draft.write,false)
 assert.ok(!actions.some(a=>a.Action==='send'))
})

test('同项目多终端隔离命令与迟到的快照',()=>{
 const {vm,actions,window}=panel()
 vm.inspectProject('p','','console')
 vm.shellInput.p='保留'
 vm.switchSlot(1)
 vm.shellInput[vm.shellKey]='echo test'
 vm.submitLine()
 assert.equal(actions.at(-1).Desktop.Slot,1)
 window.receiveDesktop({Console:'p',Slot:0,Output:'旧内容'})
 assert.equal(vm.shellText,'')
 vm.switchSlot(0)
 assert.equal(vm.shellInput[vm.shellKey],'保留')
})

test('顶栏使用每日累计，不重复累加最后一次调用',()=>{
 const {vm,push}=panel()
 const Today={Start:new Date().setHours(0,0,0,0),Calls:300,Known:295,Tokens:42000,HasUSD:false}
 push([{...vm.active,Today,Stats:[{At:Date.now(),Tokens:{totalTokens:12}}]}])
 assert.equal(vm.topUsage.tokens,42000)
 assert.equal(vm.topUsage.calls,300)
 assert.match(vm.topUsage.title,/295\/300/)
})

test('队列至多三条且只在确认入队后清空原草稿', () => {
  const {vm, push, actions} = panel()
  const a = {...vm.active, Status:'进行中', SendID:8, Follows:[]}
  push([a])
  for (const text of ['一','二','三']) {
    vm.draft.text = text
    vm.enqueueFollow(vm.active)
    const cmd = actions.at(-1)
    assert.equal(cmd.Action, 'enqueueFollow')
    a.Follows = [...a.Follows, {ID:cmd.FollowID, Prompt:text, Paused:false}]
    push([{...a}])
    assert.equal(vm.draft.text, '')
  }
  vm.draft.text = '四'
  vm.enqueueFollow(vm.active)
  assert.equal(vm.draft.text, '四')
  assert.equal(actions.filter(c => c.Action === 'enqueueFollow').length, 3)
})

test('预估费用区分缓存和输出，缓存占比随筛选汇总', () => {
  const {vm} = panel()
  vm.range = '全部'
  const base = {Agent:'Codex', Model:'gpt-5.4', Known:1, Calls:1, Input:1000000,
    Cache:800000, Output:100000, Thinking:10000, Costs:0, USD:0, Date:'2026-01-01'}
  vm.dailyBuckets = [base, {...base, Model:'unknown', Input:3000000, Cache:0},
    {...base, Model:'gpt-5', Costs:1, Calls:2, Known:2, USD:1}]
  assert.equal(vm.totals.cost,'$3.2000')
  assert.equal(vm.totals.costs,2)
  assert.equal(vm.totals.cacheRatio,'32.00%')
  vm.modelFilter = 'unknown'
  assert.equal(vm.totals.cost,'—')
  assert.equal(vm.totals.cacheRatio,'0.00%')
  vm.modelFilter = ''
  vm.scope = 'current'
  const row = {Agent:'Codex', Model:'gpt-6.3-astra', Session:vm.current, At:Date.now(),
    Tokens:{inputTokens:1000000, cachedInputTokens:1000000, outputTokens:100000}}
  vm.rows = [row, {...row, USD:0}]
  assert.equal(vm.totals.cost,'$4.4000')
  assert.equal(vm.totals.estimated,1)
  assert.equal(vm.totals.cacheRatio,'100.00%')
  vm.rows = [{...row, Tokens:{inputTokens:0}}]
  assert.equal(vm.totals.cacheRatio,'—')
})

test('跨会话汇总读取完整日桶，当前会话仍按明细计算', () => {
  const {vm, window} = panel()
  const a = {...vm.active}
  const now = new Date()
  const date = [now.getFullYear(), now.getMonth()+1, now.getDate()].map(v => String(v).padStart(2,'0')).join('-')
  const base = {Project:'p', Agent:'Codex', Model:'m'}
  window.receiveWorkspace({Chats:[a], State:{Projects:[{ID:'p'}]},
    Rows:[{...base, Session:a.ID, At:Date.now(), Tokens:{totalTokens:2}}],
    DailyBuckets:[{...base, Date:date, Calls:301, Known:300, Total:900, Costs:2, USD:1.25}]})
  for (const r of ['今日','本周','本月','全部']) {
    vm.range = r
    assert.equal(vm.totals.calls,301)
    assert.equal(vm.totals.cost,'$1.2500')
    assert.equal(vm.trend.at(-1).label,'900*')
  }
  vm.scope = 'other'
  assert.equal(vm.totals.calls,0)
  vm.scope = 'current'
  assert.equal(vm.totals.total,'2')
})

test('诊断由用户触发，重复请求被锁定，快照返回后解锁', () => {
  const {vm, window, actions} = panel()
  vm.diagnoseCLI()
  vm.diagnoseCLI()
  assert.equal(actions.filter(c => c.Action === 'diagnoseCLI').length,1)
  window.receiveWorkspace({Chats:[], State:{Projects:[{ID:'p'}]}, Diagnostics:[{Agent:'Codex'}], Diagnosing:false})
  assert.equal(vm.diagnostics[0].Agent,'Codex')
  assert.equal(vm.diagnosing,false)
})

test('编译后的共享输入框与历史消息均可渲染',async()=>{
 const {vm,push}=panel()
 assert.match(await renderPanel(vm),/消息输入框/)
 push([{...vm.active,Messages:[{Body:'用户',User:true,Label:'提问'},{Body:'收到',Label:'Codex'}]}])
 const html = await renderPanel(vm)
 assert.match(html,/编辑重发/)
 assert.doesNotMatch(html,/任务与通知中心|Windows 托盘提醒/)
})

test('日志脱敏失败保留原草稿，成功时前缀与正文共不超过 4000 字符',async()=>{
 let ok=false
 const {vm,window,actions}=panel(async()=>({ok,status:ok?200:500,text:async()=>JSON.stringify({text:'安全'.repeat(3000)})}))
 const Tasks={p:[{ID:'dev',Name:'运行',Service:true,Favorite:true,Info:{}}]}
 window.receiveDesktop({Tasks})
 vm.inspectProject('p','dev')
 window.receiveDesktop({Tasks,Watch:'dev',Log:'token=private'})
 vm.draft.text='保留'
 const id=vm.current
 await vm.explainLog()
 assert.equal(vm.current,id)
 assert.equal(vm.draft.text,'保留')
 assert.match(vm.toast,/脱敏失败/)
 ok=true
 await vm.explainLog()
 assert.notEqual(vm.current,id)
 assert.equal(vm.draft.text.length,4000)
 assert.doesNotMatch(vm.draft.text,/private/)
 assert.equal(actions.some(x=>x.Action==='send'),false)
})

test('Git 写操作必须确认并绑定当前文件和预览版本',async()=>{
 const {vm,actions,window}=panel()
 const s={...vm.active}
 const Review={Project:'p',Session:s.ID,Mode:'work',Path:'file.txt',Files:[{Path:'file.txt'}],Git:{Stamp:'v1',Branch:'main'}}
 window.receiveWorkspace({Chats:[s],State:{Projects:[{ID:'p'}]},Review})
 await vue.nextTick()
 actions.length=0
 window.confirm=()=>false
 await vm.gitAction('stage')
 assert.equal(actions.length,0)
 window.confirm=()=>true
 await vm.gitAction('stage')
 await vm.gitAction('stage')
 assert.equal(actions.length,1)
 assert.equal(actions[0].Review.Stamp,'v1')
 assert.equal(actions[0].Review.Path,'file.txt')
 assert.equal(actions[0].Action,'gitAction')
})

test('搜索循环跳转保留上下文，编辑重发只回填只读草稿',async()=>{
 const {vm,push,actions}=panel()
 push([{...vm.active,Messages:[{User:true,Body:'问题'},{Body:'答复'},{User:true,Body:'问题二'},{Body:'回答'}]}])
 let target=''
 vm.history={querySelector(q){return {scrollIntoView(){target=q}}}}
 vm.messageQuery='问题'
 vm.jumpMessage(-1)
 await vue.nextTick()
 assert.match(target,/2/)
 assert.equal(vm.visibleMessages.length,4)
 vm.onlyMatches=true
 assert.equal(vm.visibleMessages.length,2)
 vm.jumpMessage(1)
 assert.equal(vm.highlightJump,0)
 vm.draft.write=true
 vm.reuseMessage(vm.active.Messages[2].Body,false)
 assert.equal(vm.draft.text,'问题二')
 assert.equal(vm.draft.write,false)
 assert.ok(!actions.some(a=>a.Action==='send'))
})

test('回复图片按点击位置打开，方向键循环切换，单图不沿用上次列表',()=>{
  const {vm}=panel()
  const group={querySelectorAll:()=>images}
  const images=['a','b','a'].map(src=>({src,closest:()=>group}))
  vm.onHistoryClick({target:{closest:selector=>selector==='.chatPreview'?{querySelector:()=>images[2]}:null}})
  assert.equal(vm.previewIndex,2)
  const key=key=>vm.paletteKey({key,preventDefault(){}})
  key('ArrowRight')
  assert.equal(vm.previewIndex,0)
  key('ArrowLeft')
  assert.equal(vm.previewIndex,2)
  vm.stepPreview(-1)
  assert.equal(vm.lightbox,'b')
  key('Escape')
  assert.equal(vm.previewImages.length,0)
  vm.lightbox='single'
  key('ArrowRight')
  assert.equal(vm.lightbox,'single')
  assert.equal(vm.previewImages.length,1)
})

test('图片右键只显示复制和下载，首次退出仅关闭菜单',()=>{
  const {vm}=panel()
  vm.lightbox='photo.png'
  let stopped=false
  vm.previewContextMenu({target:{closest:()=>({querySelector:()=>({src:vm.lightbox})})},
    clientX:10,clientY:20,preventDefault(){},stopPropagation(){stopped=true}})
  assert.ok(stopped)
  assert.deepEqual(Array.from(vm.ctxMenu.items,item=>item.label),['复制图片','下载图片'])
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.ctxMenu.open,false)
  assert.equal(vm.lightbox,'photo.png')
})

test('多图预览、目录引用及文件附件独立提交',()=>{
 const {vm,window,actions}=panel()
 window.receiveWorkspace({Chats:[{...vm.active}],State:{Projects:[{ID:'p',Name:'项目'}]},MentionProject:'p',MentionDirs:['src'],MentionFiles:['src/a.ts'],Models:[{Model:'m',InputModalities:['image']}]})
 Object.assign(vm.draft,{model:'m',images:['a','b'],text:'@src'})
 assert.equal(vm.draft.image,'a')
 vm.lightbox=vm.draft.images[1]
 assert.equal(vm.lightbox,'b')
 vm.paletteKey({key:'Escape'})
 assert.equal(vm.lightbox,'')
 vm.choose('src/')
 assert.match(vm.draft.text,/src\//)
 vm.attachFile('src/a.ts')
 vm.send(vm.active)
 assert.equal(actions.at(-1).Request.ImageURLs.length,2)
 assert.equal(actions.at(-1).Request.AttachedFiles[0],'src/a.ts')
})

test('快捷提示可持久化并按子序列或描述检索，历史保留多行草稿',()=>{
 const {vm,window}=panel()
 let saved=''
 window.localStorage={setItem(_,v){saved=v}}
 vm.addPrompt('分析调用链')
 assert.match(saved,/调用链/)
 vm.draft.text='/rvw'
 assert.ok(vm.options.includes('/review'))
 vm.draft.text='/调用'
 vm.choose(vm.options[0])
 assert.equal(vm.draft.text,'分析调用链')
 vm.send(vm.active)
 vm.draft.text='第一行\n第二行'
 const key=key=>vm.keydown({key,altKey:true,preventDefault(){}})
 key('ArrowUp')
 assert.equal(vm.draft.text,'分析调用链')
 key('ArrowDown')
 assert.equal(vm.draft.text,'第一行\n第二行')
 vm.deletePrompt(0)
 assert.equal(saved,'[]')
})

test('滚动锁阻止增量抢占，恢复跟随后返回底部',async()=>{
 const {vm,window,push}=panel()
 push([{...vm.active,Status:'进行中'}])
 vm.history={scrollTop:900,scrollHeight:1000,clientHeight:100}
 vm.scrollLocked=true
 window.receiveDelta(vm.current,'a')
 await vue.nextTick()
 assert.equal(vm.history.scrollTop,900)
 vm.scrollBottom()
 await vue.nextTick()
 assert.equal(vm.history.scrollTop,1000)
 assert.equal(vm.scrollLocked,false)
})

test('字体下拉支持正文和代码预设、自定义及恢复默认',async()=>{
  const {vm}=panel()
  vm.openGlobalSettings('appearance')
  const html=await renderPanel(vm)
  assert.match(html,/id="fontSans"[^>]*>[\s\S]*?微软雅黑/)
  assert.match(html,/id="fontMono"[^>]*>[\s\S]*?Consolas/)
  vm.selectFont('fontSans','微软雅黑')
  vm.selectFont('fontMono','Consolas')
  vm.selectFont('fontMono','custom')
  assert.match(await renderPanel(vm),/自定义等宽代码字体/)
  assert.equal(vm.globalDraft.appearance.fontMono,'Consolas')
  vm.selectFont('fontMono','')
  assert.equal(vm.globalDraft.appearance.fontMono,'')
  assert.equal(vm.globalDraft.appearance.fontSans,'微软雅黑')
})

test('全局设置独立预览外观，取消恢复系统主题并清除字体覆盖',async()=>{
  const {vm,sandbox}=panel(()=>assert.fail('模拟宿主不应访问网络'))
  const css=new Map(),dataset={}
  sandbox.document={documentElement:{dataset,style:{setProperty:(k,v)=>css.set(k,v),removeProperty:k=>css.delete(k)}}}
  assert.equal(vm.settingsCategories.length,6)
  assert.equal(Object.keys(vm.globalSettings).length,12)
  vm.openGlobalSettings('appearance')
  assert.equal(vm.globalTab,'general')
  Object.assign(vm.globalDraft.appearance,{theme:'dark',fontSize:'lg',density:'compact',fontSans:' Example Sans ',fontMono:'Cascadia Mono'})
  await vue.nextTick()
  assert.deepEqual(dataset,{theme:'dark',fontSize:'lg',density:'compact'})
  assert.equal(css.get('--custom-sans'),'"Example Sans"')
  assert.equal(css.get('--custom-mono'),'"Cascadia Mono"')
  assert.equal(css.get('--side-w'),'256px')
  assert.equal(css.get('--fs-term'),'12px')
  vm.closeGlobalSettings()
  assert.equal(dataset.theme,undefined)
  assert.equal(css.has('--custom-sans'),false)
  assert.equal(css.has('--custom-mono'),false)
})

test('快捷键阻止冲突，保存后精确匹配修饰键',async()=>{
  const {vm}=panel()
  vm.paletteKey({ctrlKey:true,key:',',preventDefault(){}})
  assert.equal(vm.globalSettingsOpen,true)
  vm.startShortcutCapture('settings')
  vm.recordShortcutKey({ctrlKey:true,key:'k'})
  assert.match(vm.toast,/冲突/)
  assert.equal(vm.globalDraft.shortcuts.bindings.settings,'Ctrl+,')
  vm.recordShortcutKey({ctrlKey:true,altKey:true,key:'p'})
  await vm.saveGlobalSettings()
  assert.ok(vm.matchesShortcut({ctrlKey:true,altKey:true,key:'p'},'settings'))
  assert.ok(!vm.matchesShortcut({ctrlKey:true,key:'p'},'settings'))
})

test('诊断合并官方数据，模型能力和最近收藏分组无重复',()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({State:{Projects:vm.projects},Chats:[],Stars:['Codex|m0'],
    Diagnostics:[{Agent:'Codex',Installed:true,Compatible:true,LoginStatus:'ready',ServiceHost:'relay.example',AccountHint:'示例'}],
    MissingCLI:['Antigravity'], Limits:[{Agent:'Codex',Remaining:32,Name:'5h'}],
    Models:Array.from({length:7},(_,i)=>({Model:'m'+i,ContextWindow:128000,InputModalities:['image'],ServiceTiers:[{ID:'priority'}]}))})
  const [card,,agy]=vm.agentHubCards
  assert.equal(card.installed,true)
  assert.equal(card.connectionError,false)
  assert.equal(agy.installed,false)
  assert.equal(vm.diagnostics[0].ServiceHost,'relay.example')
  assert.equal(vm.knownLimits[0].Remaining,32)
  const first=vm.modelGroups('Codex')[0].items[0]
  assert.ok(first.image && first.fast && first.context==='128K')
  for(let i=0;i<7;i++){vm.draft.model='m'+i;vm.changeModel('Codex')}
  assert.deepEqual(Array.from(vm.globalSettings.agent.recentModels.Codex),['m6','m5','m4','m3','m2'])
  assert.deepEqual(Array.from(vm.modelGroups('Codex'),g=>g.items.length),[1,5,1])
  vm.modelSearch.Codex='M4'
  assert.equal(vm.modelGroups('Codex')[0].items[0].id,'m4')
  vm.models=[{Model:'gpt-5.4-mini'},{Model:'gpt-5.4'}]
  vm.modelSearch.Codex='GPT 54'
  assert.deepEqual(Array.from(vm.modelGroups('Codex')[0].items,m=>m.id),['gpt-5.4','gpt-5.4-mini'])
  vm.modelSearch.Codex='unknown'
  assert.equal(vm.modelGroups('Codex')[0].items.length,0)
})

test('按消息识别协作者，排除自己、重复点名、代码、路径和普通讨论',()=>{
  const {vm}=panel()
  vm.draft.text='@Claude 看一下，@Claude Code 复核 @Codex 汇总'
  assert.equal(vm.team.join('/'),'Codex/Claude Code')
  vm.draft.text='讨论 Claude，不让 Claude 做，`@Claude` @"@Claude" user@codex.com'
  assert.equal(vm.team.join('/'),'Codex')
})

test('输入区仅保留统一附件入口，Fast 可直接切换',async()=>{
  const {vm}=panel()
  vm.models=[{Model:'demo',InputModalities:['image'],ServiceTiers:[{ID:'priority'}]}]
  vm.draft.model='demo'
  const html=await renderPanel(vm)
  assert.match(html,/aria-label="添加附件"/)
  assert.doesNotMatch(html,/附件与快捷提示|退出全屏|输入常用提示词/)
  assert.match(html,/切换到 Fast 模式/)
  vm.toggleAgentPopover()
  assert.equal((await renderPanel(vm)).match(/切换到 Fast 模式/g)?.length,1)
  vm.toggleAgentPopover()
  vm.pickFiles()
  const picker=await renderPanel(vm)
  assert.match(picker,/上传文件<.*上传文件夹</s)
  assert.match(picker,/webkitdirectory/)
  assert.doesNotMatch(picker,/选择图片|搜索项目文本文件/)
  vm.dismissComposerMenus({target:{closest:()=>({})}})
  assert.equal(vm.filePicker,true)
  vm.dismissComposerMenus({target:{closest:()=>null}})
  assert.equal(vm.filePicker,false)
})

test('运行中附件引导失败后可排队并恢复编辑',async()=>{
  const {vm,push,actions,sandbox}=panel()
  Object.assign(sandbox,{TextDecoder,TextEncoder})
  const a={...vm.active,Status:'进行中',SendID:8,CanSteer:true}
  push([a])
  vm.draft.text='检查'
  await vm.attachFiles([new File(['正文'],'a.txt')])
  vm.draft.files.push('b.go')
  vm.keydown({key:'Enter',ctrlKey:true,preventDefault(){}})
  const cmd=actions.at(-1)
  assert.equal(cmd.Action,'steer')
  assert.equal(cmd.Request.UploadedFiles[0].Text,'正文')
  push([{...a,SteerID:cmd.FollowID,SteerError:'失败'}])
  assert.equal(vm.draft.files.length,2)
  vm.keydown({key:'Enter',preventDefault(){}})
  const queued=actions.at(-1)
  assert.equal(queued.Action,'enqueueFollow')
  push([{...a,Follows:[{...queued.Request,ID:queued.FollowID}]}])
  assert.equal(vm.draft.files.length,0)
  await vm.removeFollow(a.ID,true)
  assert.equal(vm.draft.files[0],'b.go')
  assert.equal(vm.draft.files[1].Text,'正文')
})

test('文本附件最多 100 个，分批上传合计 8 MiB',async()=>{
  const {vm,sandbox}=panel()
  Object.assign(sandbox,{TextDecoder,TextEncoder})
  await vm.attachFiles([new File(['x'.repeat(8*1024*1024)],'big.txt')])
  assert.equal(vm.draft.files.length,1)
  await vm.attachFiles([new File(['x'],'extra.txt')])
  assert.equal(vm.draft.files.length,1)
  vm.draft.files=[]
  await vm.attachFiles(Array.from({length:100},(_,i)=>new File(['a'],i+'.txt')))
  assert.equal(vm.draft.files.length,100)
  await vm.attachFiles([new File(['x'],'extra.txt')])
  assert.equal(vm.draft.files.length,100)
})

test('回形针不查询项目，上传文件夹与项目引用分开发送',async()=>{
  const {vm,actions,sandbox}=panel()
  Object.assign(sandbox,{TextDecoder,TextEncoder})
  const count=actions.length
  vm.pickFiles()
  assert.equal(actions.length,count)
  vm.pickFiles()
  const file=new File(['本地文本'],'a.txt')
  Object.defineProperty(file,'webkitRelativePath',{value:'docs/a.txt'})
  await vm.attachFiles([file])
  vm.draft.files.push('src/a.ts')
  vm.draft.text='对照'
  vm.send(vm.active)
  const request=actions.at(-1).Request
  assert.deepEqual([...request.AttachedFiles],['src/a.ts'])
  assert.equal(request.UploadedFiles[0].Name,'docs/a.txt')
  assert.equal(request.UploadedFiles[0].Text,'本地文本')
})

// 验证方向始终锁定在触发按钮上方、靠右保留边距，并将选中的推理强度滚入视野。
test('模型菜单根据实际宽度定位并显示当前强度',async()=>{
  const {vm,window}=panel()
  window.innerWidth=800
  window.innerHeight=800
  // 即使按钮处于上半屏（下方剩余空间大于上方），方向依然锁定向上展开，不跳到下方。
  vm.pickerTrigger={getBoundingClientRect:()=>({left:720,top:260,bottom:288})}
  let visible=false
  vm.pickerRoot={offsetWidth:480,querySelector:selector=>selector==='.pickerEffort [aria-pressed=true]'?{
    scrollIntoView:()=>{visible=true}
  }:null}
  vm.toggleAgentPopover()
  await new Promise(resolve=>setImmediate(resolve))
  assert.equal(vm.pickerStyle.left,'312px')
  assert.equal(vm.pickerStyle.top,'auto')
  assert.equal(vm.pickerStyle.bottom,'546px')
  assert.equal(vm.pickerStyle.maxHeight,'246px')
  assert.equal(visible,true)
})

test('模型菜单仅展示当前主 Agent 模型，左栏顶部独立收藏汇总全部 Agent 收藏模型，无搜索框并支持刷新与滑块',async()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({
    InstanceReady:true,
    Configs:[
      {Name:'Codex',Label:'工作 Codex',Home:'D:/c1'},
      {Name:'Claude',Label:'审阅 Claude',Claude:true,Home:'D:/cl1'},
    ],
    Health:{Codex:{Login:'已登录'},Claude:{Login:'已登录'}},
    State:{Projects:[{ID:'p',Name:'项目'}]},
    Chats:[],
    Models:[{Model:'gpt-5',ContextWindow:200000},{Model:'gpt-5-mini',ContextWindow:128000}],
    AgyCurrent:'g1',
    AgyCatalog:{Models:['gemini-pro']},
    Stars:[],
  })
  vm.toggleAgentPopover()
  assert.equal(vm.pickerFavoritesOnly,false)
  assert.equal(vm.pickerRows[0].id,'gpt-5')
  assert.ok(vm.pickerRows.every(r=>r.agent==='Codex' && r.id!==''))
  // 普通视图下 pickModel 不跨提供商切换主 Agent。
  vm.pickModel('Claude Code','sonnet')
  assert.equal(vm.active.Lead,'Codex')
  assert.equal(vm.draft.claude,'')
  const html=await renderPanel(vm)
  assert.match(html,/class="pickerTopBar"[\s\S]*pickerFavTile[\s\S]*pickerRefreshBtn[\s\S]*accountSwitchManageBtn[\s\S]*pickerEffort/)
  assert.doesNotMatch(html,/class="pickerAccountRail"|class="pickerActiveMeta"|class="pickerRail"|class="pickerPermissions"|class="pickerAccounts"|class="pickerManageBtn"|class="pickerSearch"|搜索模型|自动（Codex 默认）/)

  // 左侧顶部独立收藏视图汇总 Agent 管理中全部提供商已收藏的模型；空收藏提供直达 Agent 管理引导。
  vm.openPickerFavorites()
  assert.equal(vm.pickerFavoritesOnly,true)
  assert.equal(vm.pickerRows.length,0)
  assert.match(await renderPanel(vm),/暂无收藏模型[\s\S]*前往 Agent 管理收藏…/)
  window.receiveWorkspace({
    InstanceReady:true,
    Configs:[
      {Name:'Codex',Label:'工作 Codex',Home:'D:/c1'},
      {Name:'Claude',Label:'审阅 Claude',Claude:true,Home:'D:/cl1'},
    ],
    Health:{Codex:{Login:'已登录'},Claude:{Login:'已登录'}},
    State:{Projects:[{ID:'p',Name:'项目'}]},
    Chats:[],
    Models:[{Model:'gpt-5',ContextWindow:200000},{Model:'gpt-5-mini',ContextWindow:128000}],
    AgyCurrent:'g1',
    AgyCatalog:{Models:['gemini-pro']},
    Stars:['Codex|gpt-5','Claude Code|sonnet','Antigravity|gemini-pro'],
  })
  assert.deepEqual(Array.from(vm.pickerRows,r=>r.agent+'|'+r.id),['Codex|gpt-5','Claude Code|sonnet','Antigravity|gemini-pro'])
  const favHtml=await renderPanel(vm)
  assert.match(favHtml,/pickerFavTile active[\s\S]*收藏[\s\S]*pickerList favMode[\s\S]*pickerRowAgent[\s\S]*GPT-5[\s\S]*Claude Sonnet[\s\S]*Gemini Pro/)
  assert.doesNotMatch(favHtml,/个已收藏/)

  // 收藏视图中点击其他 Agent 的已收藏模型会自动切至该 Agent 并应用模型，保留面板以便调节滑块。
  vm.pickModel('Claude Code','sonnet')
  assert.equal(vm.active.Lead,'Claude Code')
  assert.equal(vm.draft.claude,'sonnet')
  assert.equal(vm.agentPopover,true)

  // 收藏视图刷新同时触发 Codex 与 Antigravity；有收藏模型时重开浮层默认进入收藏视图，点当前账号再切回完整列表；打开 Agent Hub 自动收起浮层。
  const beforeFavRefresh=actions.length
  vm.refreshPickerModels()
  assert.ok(actions.slice(beforeFavRefresh).some(a=>a.Action==='models' && a.Force))
  assert.ok(actions.slice(beforeFavRefresh).some(a=>a.Action==='agyModels' && a.Force))
  vm.selectLead(vm.active,'Codex')
  vm.openAgentHub()
  assert.equal(vm.agentPopover,false)
  vm.agentHubOpen=false
  vm.toggleAgentPopover()
  assert.equal(vm.pickerFavoritesOnly,true)
  assert.deepEqual(Array.from(vm.pickerRows,r=>r.agent+'|'+r.id),['Codex|gpt-5','Claude Code|sonnet','Antigravity|gemini-pro'])
  vm.selectComposerAccount('Codex','Codex')
  assert.equal(vm.pickerFavoritesOnly,false)
  assert.ok(vm.pickerRows.some(r=>r.id==='gpt-5-mini'))

  // 直接读取并应用本地 CLI 配置的默认模型与推理强度，列表与设置均不再单独展示伪默认项。
  window.receiveWorkspace({
    InstanceReady:true,
    Configs:[
      {Name:'Codex',Label:'工作 Codex',Home:'D:/c1'},
      {Name:'Claude',Label:'审阅 Claude',Claude:true,Home:'D:/cl1'},
    ],
    Health:{Codex:{Login:'已登录',DefaultModel:'gpt-5',DefaultEffort:'high'},Claude:{Login:'已登录',DefaultModel:'opus',DefaultEffort:'high'}},
    CLIDefaults:{Codex:{Model:'gpt-5',Effort:'high'},Claude:{Model:'opus',Effort:'high'}},
    State:{Projects:[{ID:'p',Name:'项目'}]},
    Chats:[],
    Models:[
      {Model:'gpt-5',IsDefault:true,DefaultReasoningEffort:'medium',SupportedReasoningEfforts:[{ReasoningEffort:'low'},{ReasoningEffort:'medium'},{ReasoningEffort:'high'},{ReasoningEffort:'xhigh'}]},
      {Model:'gpt-5-mini',SupportedReasoningEfforts:[]},
    ],
    Stars:['Codex|gpt-5','Claude Code|sonnet'],
  })
  vm.draft.model=''
  vm.draft.effort=''
  assert.equal(vm.agentPopover,true)
  assert.equal(vm.effectiveModel('Codex'),'gpt-5')
  assert.equal(vm.effectiveEffort('Codex'),'high')
  assert.deepEqual([...vm.pickerEffortLevels],['low','medium','high','xhigh'])
  assert.equal(vm.pickerEffortIndex,2)
  assert.equal(vm.pickerEffortTier,'high')
  vm.setEffort('xhigh')
  assert.equal(vm.draft.model,'gpt-5')
  assert.equal(vm.draft.effort,'xhigh')
  assert.deepEqual(Array.from(vm.effortOptions('Codex','custom-codex')),['low','medium','high','xhigh'])

  // 切换主 Agent 到 Claude Code 后，一体化分段滑块直接读取 CLI 默认（opus / high），支持拖拽、切换保留档位与设置页默认配置。
  vm.draft.claude=''
  vm.draft.ce=''
  vm.selectLead(vm.active,'Claude Code')
  assert.equal(vm.pickerRows[0].agent,'Claude Code')
  assert.equal(vm.effectiveModel('Claude Code'),'opus')
  assert.equal(vm.effectiveEffort('Claude Code'),'high')
  vm.pickModel('Claude Code','sonnet')
  assert.equal(vm.active.Lead,'Claude Code')
  assert.equal(vm.draft.claude,'sonnet')
  assert.equal(vm.agentPopover,true)
  assert.deepEqual([...vm.pickerEffortLevels],['low','medium','high','xhigh','max'])
  assert.equal(vm.pickerEffortIndex,2)
  assert.equal(vm.pickerEffortTier,'high')
  const track={getBoundingClientRect:()=>({left:0,width:250}),setPointerCapture(){}}
  vm.onEffortPointerDown({button:0,pointerId:1,clientX:10,currentTarget:track})
  vm.onEffortPointerMove({pointerId:1,clientX:75,currentTarget:track})
  vm.onEffortPointerUp({pointerId:1})
  assert.equal(vm.draft.ce,'medium')
  assert.equal(vm.pickerEffortIndex,1)
  assert.equal(vm.pickerEffortTier,'mid')
  assert.equal(vm.agentPopover,true)
  // 切换同提供商另一支持 medium 的模型时保留当前滑块档位。
  vm.pickModel('Claude Code','opus')
  assert.equal(vm.draft.claude,'opus')
  assert.equal(vm.draft.ce,'medium')
  assert.equal(vm.pickerEffortIndex,1)
  const sliderHtml=await renderPanel(vm)
  assert.match(sliderHtml,/class="pickerEffort"[^>]*data-tier="mid"[\s\S]*class="effortSegmented"[\s\S]*class="effortSegmentThumb"[\s\S]*class="effortSegmentBtn"[\s\S]*Max/)
  assert.doesNotMatch(sliderHtml,/默认 · 跟随模型|自动（Claude 默认）/)
  vm.setEffort('max')
  assert.equal(vm.pickerEffortIndex,4)
  assert.equal(vm.pickerEffortTier,'max')
  assert.equal(vm.agentPopover,true)
  vm.pickEffort('high')
  assert.equal(vm.draft.ce,'high')
  assert.equal(vm.agentPopover,false)

  vm.openGlobalSettings('agent')
  assert.doesNotMatch(await renderPanel(vm),/默认主 Agent|默认推理强度|Codex 速度模式|Codex 默认权限/)
  // 返回 Codex 时，新会话沿用此前单独选择的档位。
  vm.globalSettingsOpen=false
  vm.create('p')
  assert.equal(vm.draft.model,'gpt-5')
  assert.equal(vm.draft.effort,'xhigh')
  assert.ok(actions.length>=0)
})

test('模型选中后可继续选强度，Fast 在模型按钮旁显示当前模式',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({State:{Projects:[{ID:'p',Name:'项目'}]},Chats:[{...vm.active}],
    Models:[{Model:'m',ServiceTiers:[{ID:'priority'}],SupportedReasoningEfforts:[{ReasoningEffort:'low'}]}]})
  vm.toggleAgentPopover()
  vm.pickModel('Codex','m')
  vm.pickModel('Codex','m')
  assert.equal(vm.agentPopover,true)
  assert.match(await renderPanel(vm),/modelTrigger[^>]*>[\s\S]*?<\/button>\s*<button[^>]*aria-pressed="false"[^>]*切换到 Fast 模式[^>]*>\s*<svg[^>]*aria-hidden="true"[^>]*>[^]*?<\/svg>\s*<span>标准<\/span>/)
  vm.pickEffort('low')
  assert.equal(vm.draft.effort,'low')
  assert.equal(vm.agentPopover,false)
  vm.draft.fast=true
  assert.match(await renderPanel(vm),/class="chipBtn speedPick"[^>]*aria-pressed="true"[^>]*切换到标准模式[^>]*>\s*<svg[^>]*aria-hidden="true"[^>]*>[^]*?<\/svg>\s*<span>Fast<\/span>/)
  // 在对话栏点击切换 Fast/标准 自动持久化为默认速度模式，新建会话与跨轮发送持续保留。
  vm.draft.fast=undefined
  vm.toggleFast()
  assert.equal(vm.effectiveFast,true)
  assert.equal(vm.globalSettings.agent.modelFast.m,true)
  vm.create('p')
  assert.equal(vm.effectiveFast,true)
  vm.toggleFast()
  assert.equal(vm.globalSettings.agent.modelFast.m,false)
})

test('拖动收藏模型设为默认，复用空白草稿时按 Agent 恢复权限和模型档位',()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},Chats:[],Models:[{Model:'a'},{Model:'b'}],
    AgyCurrent:'g',AgyCatalog:{Models:['gemini','other'],Efforts:{gemini:['low','high'],other:['low','high']}},
    Stars:['Codex|a','Antigravity|gemini']})
  vm.pickPermission('read')
  vm.openPickerFavorites()
  vm.moveModel(1,0)
  assert.equal(vm.activeLead,'Codex')
  vm.newSession('p')
  assert.equal(vm.activeLead,'Antigravity')
  assert.equal(vm.draft.agy,'gemini')
  vm.pickPermission('full')
  vm.setEffort('high')
  vm.pickModel('Antigravity','other')
  vm.setEffort('low')
  vm.pickModel('Antigravity','gemini')
  assert.equal(vm.draft.ae,'high')
  assert.equal(vm.selectedPermission.id,'full')
  vm.newSession('p')
  assert.equal(vm.selectedPermission.id,'full')
  assert.equal(vm.draft.ae,'high')
  vm.selectLead(vm.active,'Codex')
  assert.equal(vm.selectedPermission.id,'read')
  vm.selectLead(vm.active,'Antigravity')
  assert.equal(vm.selectedPermission.id,'full')
  vm.draft.plan=true
  assert.equal(vm.selectedPermission.id,'read')
})

test('模型排序独立于单击选择，Fast 按模型记忆',()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},Chats:[],Models:['a','b','c'].map(Model=>({Model,ServiceTiers:[{ID:'priority'}]}))})
  vm.moveModel(0,3)
  vm.pickModel('Codex','a')
  vm.toggleFast()
  vm.pickModel('Codex','b')
  assert.equal(vm.effectiveFast,false)
  vm.pickModel('Codex','a')
  assert.equal(vm.effectiveFast,true)
  assert.deepEqual(Array.from(vm.pickerRows,m=>m.id),['b','c','a'])
  vm.create('p')
  assert.equal(vm.draft.model,'b')
  assert.equal(vm.effectiveFast,false)
})

test('选完模型后点击输入框收起菜单并保留选择',()=>{
  const {vm}=panel()
  vm.selectLead(vm.active,'Claude Code')
  vm.toggleAgentPopover()
  vm.pickModel('Claude Code','sonnet')
  const press=cls=>vm.dismissComposerMenus({target:{closest:selector=>selector.split(', ').includes(cls)?{}:null}})
  press('.modelPicker')
  assert.equal(vm.agentPopover,true)
  press('.modelTrigger')
  assert.equal(vm.agentPopover,true)
  press('.composerInput')
  assert.equal(vm.agentPopover,false)
  assert.equal(vm.draft.claude,'sonnet')
})

test('模型列表支持方向键循环导航与 Esc 收起',async()=>{
  const {vm}=panel()
  let focused
  const optA={focus(){focused=optA},closest:()=>null}
  const optB={focus(){focused=optB},closest:()=>null}
  const box={querySelectorAll(){return [optA,optB]},querySelector(){return optA}}
  vm.pickerRoot=box
  vm.toggleAgentPopover()
  await new Promise(resolve=>setImmediate(resolve))
  assert.equal(focused,optA)
  const key=k=>vm.modelKeysDown({currentTarget:box,target:focused,key:k,preventDefault(){}})
  key('ArrowDown')
  assert.equal(focused,optB)
  key('ArrowUp')
  assert.equal(focused,optA)
  key('Escape')
  assert.equal(vm.agentPopover,false)
})

test('新会话优先采用项目模型与等级，清空后继承全局偏好',async()=>{
  const {vm}=panel()
  await vm.setGlobalDefaultModel('Claude Code','sonnet')
  await vm.setGlobalDefaultEffort('Claude Code','medium')
  await vm.setProjectDefaultModel('Claude Code','opus')
  await vm.setProjectDefaultEffort('Claude Code','high')
  vm.create('p')
  assert.equal(vm.draft.claude,'opus')
  assert.equal(vm.draft.ce,'high')
  await vm.setProjectDefaultModel('Claude Code','')
  vm.create('p')
  assert.equal(vm.draft.claude,'sonnet')
  assert.equal(vm.draft.ce,'medium')
})

test('上下文阈值按原始占比判断，压缩节省计入当前会话用量',async()=>{
  const {vm,push}=panel()
  push([{...vm.active,Native:true,Stats:[{ContextSize:1000,ContextUsed:699}],Compactions:[{At:1,Before:99,After:44,Saved:55}]}])
  assert.equal(vm.contextMeter.warning,'')
  for(const [used,label] of [[700,'关注'],[850,'建议压缩'],[950,'临近上限']]){
    vm.lastCall.ContextUsed=used
    assert.equal(vm.contextMeter.warning,label)
  }
  vm.globalSettings.context.warn95=96
  assert.equal(vm.contextMeter.tier,'tier85')
  assert.equal(vm.contextMeter.remaining,50)
  vm.scope='current'
  vm.range='全部'
  assert.equal(vm.totals.compactSaved,55)
  const html=await renderPanel(vm)
  assert.match(html,/class="ctxMiniChip tier85"/)
  assert.match(html,/95%/)
})

test('压缩节省受筛选影响，全局预警不受影响，缺少官方重置时间不预测',()=>{
  const {vm}=panel()
  const now=new Date(),date=[now.getFullYear(),String(now.getMonth()+1).padStart(2,'0'),String(now.getDate()).padStart(2,'0')].join('-')
  vm.dailyBuckets=[{Date:date,Agent:'Codex',CompactSaved:111,Total:900,USD:2,Known:1,Calls:1}]
  assert.equal(vm.totals.compactSaved,111)
  vm.provider='Claude Code'
  assert.equal(vm.totals.compactSaved,0)
  Object.assign(vm.globalSettings.usage,{dailyTokenWarn:800,monthlyUSDWarn:1})
  assert.ok(vm.topUsage.danger)
  assert.match(vm.topUsage.warning,/今日.*本月/)
  vm.limits=[{Agent:'Codex',Name:'5h',Remaining:0}]
  assert.equal(vm.quotaForecast,'')
  vm.limits[0].Reset=Date.now()+60000
  assert.match(vm.quotaForecast,/余 0%/)
  vm.limits[0].Remaining=null
  assert.equal(vm.quotaForecast,'')
})

// 按需编译生产模板，渲染函数和静态节点随每次 SSR 独立创建。
let templateScript, paneRender
async function renderPanel(vm){
  if (!templateScript) {
    const template = require('./template.cjs')()
    const compiled = require('@vue/compiler-dom').compile(template, { mode: 'module', hoistStatic: true }).code
    const { code } = transformSync(compiled, { loader: 'ts', format: 'cjs' })
    templateScript = new Script(code, { filename: 'panel.render.js' })
  }
  const mod={exports:{}}
  templateScript.runInNewContext({module:mod,exports:mod.exports,require:()=>vue})
  return require('vue/server-renderer').renderToString(vue.createSSRApp({setup:()=>vm,render:mod.exports.render}))
}

test('设置搜索仅展示匹配项，筛选非默认后可单页撤销且保留外部管理偏好',async()=>{
  const {vm}=panel()
  vm.globalSettings.shortcuts.bindings=Object.fromEntries(Object.entries(vm.globalSettings.shortcuts.bindings).reverse())
  vm.globalSettings.agent.cliPaths={Codex:'D:/bin/codex.exe'}
  vm.globalSettings.agent.recentModels={Codex:['gpt-5']}
  vm.openGlobalSettings()
  vm.settingsQuery='终端 字号'
  assert.equal(vm.globalTab,'git')
  const html=await renderPanel(vm)
  assert.match(html,/终端字号/)
  assert.doesNotMatch(html,/默认 Shell/)
  vm.globalDraft.terminal.fontSize=15
  vm.globalDraft.appearance.theme='dark'
  vm.globalDraft.agent.parallelLimit=4
  vm.settingsQuery=''
  vm.modifiedOnly=true
  assert.deepEqual(Array.from(vm.settingsCategories,t=>t.key),['general','agent','git'])
  vm.globalTab='git'
  vm.restoreSettings(false,true)
  assert.equal(vm.globalDraft.terminal.fontSize,12)
  assert.equal(vm.globalDraft.appearance.theme,'dark')
  assert.equal(vm.globalDraft.agent.parallelLimit,4)
  vm.resetGlobalSettingsToDefault()
  assert.equal(vm.globalDraft.agent.cliPaths.Codex,'D:/bin/codex.exe')
  assert.deepEqual([...vm.globalDraft.agent.recentModels.Codex],['gpt-5'])
  assert.equal(vm.globalDraft.agent.parallelLimit,3)
  assert.equal(vm.settingsDirty,false)
  assert.match(await renderPanel(vm),/所有设置均为默认值/)
})

test('设置跨页保存定位无效数值，修正后保存，Esc 优先清除筛选',async()=>{
  const {vm}=panel()
  vm.openGlobalSettings()
  vm.settingsQuery='深色'
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.settingsQuery,'')
  assert.equal(vm.globalSettingsOpen,true)
  vm.globalDraft.privacy.maxSessions=''
  vm.settingsQuery='字号'
  await vm.saveGlobalSettings()
  assert.equal(vm.globalTab,'system')
  assert.ok(vm.settingsIssue)
  assert.equal(vm.globalSettings.privacy.maxSessions,100)
  vm.globalDraft.privacy.maxSessions=35
  await vm.saveGlobalSettings()
  assert.equal(vm.globalSettings.privacy.maxSessions,35)
  assert.equal(vm.globalSettingsOpen,false)
})

test('设置按关键词定位分类，切换时保留草稿并标记改动', async () => {
  const {vm} = panel()
  vm.openGlobalSettings()
  assert.doesNotMatch(await renderPanel(vm), /窗口行为|最小化到任务栏|调节深浅主题/)
  vm.globalDraft.general.startView = 'services'
  vm.settingsQuery = 'shell 字号'
  assert.equal(vm.globalTab, 'git')
  assert.equal(vm.settingsCategories.length, 1)
  vm.settingsQuery = '不存在的分类'
  assert.match(await renderPanel(vm), /没有匹配的设置分类/)
  vm.settingsQuery = ''
  assert.equal(vm.settingsCategories.length, 6)
  assert.ok(vm.changedTabs.has('general'))
  assert.equal(vm.globalDraft.general.startView, 'services')
  vm.globalDraft.general.startView = 'chat'
  assert.equal(vm.settingsDirty, false)
})

test('Agent 管理在弹框中切换提供商，Esc 关闭后保留当前对话',async()=>{
  const {vm}=panel()
  const id=vm.current
  vm.openAgentHub()
  const html=await renderPanel(vm)
  assert.match(html,/class="modalVeil"[^>]*>\s*<section class="modalCard agentPage"[^>]*role="dialog"/)
  assert.match(html,/关闭 Agent 管理/)
  assert.doesNotMatch(html,/fullOverlay agentPage|sessionBrowser|>Agent 会话</)
  vm.chooseProvider('API')
  assert.match(await renderPanel(vm),/关闭 Agent 管理/)
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.agentHubOpen,false)
  assert.equal(vm.current,id)
})

test('管理中心与设置模板可在真实 Vue 渲染器中展开',async()=>{
  const {vm}=panel()
  vm.openAgentHub()
  vm.openGlobalSettings('shortcuts')
  const html=await renderPanel(vm)
  assert.match(html,/Agent 管理/)
  assert.doesNotMatch(html,/本页恢复默认|全部恢复默认|仅看非默认/)
  assert.match(html,/Ctrl\+,/)
})

test('管理中心先开启额度统计，关闭时保留月度预警需要的统计',async()=>{
  const {vm,actions}=panel()
  actions.length=0
  vm.openAgentHub()
  await vm.refreshAgentHub()
  assert.equal(actions[0].Action,'usage')
  assert.equal(actions.at(-1).Action,'refreshUsage')
  vm.globalSettings.usage.monthlyUSDWarn=5
  vm.agentHubOpen=false
  assert.notEqual(actions.at(-1).Action,'hideUsage')
  vm.globalSettings.usage.monthlyUSDWarn=0
  assert.equal(actions.at(-1).Action,'hideUsage')
})

test('设置中心提示词按名称搜索且只填入只读草稿，布局可取消记忆',async()=>{
  const {vm}=panel()
  vm.globalSettings.agent.customPrompts=[{id:'p',name:'术语检查',content:'核对专业词汇'}]
  vm.draft.text='/术语'
  vm.choose(vm.options[0])
  assert.equal(vm.draft.text,'核对专业词汇')
  assert.equal(vm.draft.write,false)
  vm.sidebarOpen=false
  await vue.nextTick()
  assert.equal(vm.globalSettings.workbench.sidebarOpen,false)
  vm.globalSettings.workbench.rememberLayout=false
  vm.sidebarOpen=true
  await vue.nextTick()
  assert.equal(vm.globalSettings.workbench.sidebarOpen,false)
})

// 独立加载模块，用可控的接口响应覆盖在线路径。
function loadModule(entry,window={}){
  const mod={exports:{}}
  moduleScript(entry).runInNewContext({window,module:mod,exports:mod.exports,require:()=>vue})
  return mod.exports
}

async function onlineSettings(save, init = () => {}) {
  const messages=[]
  const {createSettings,defaultGlobalSettings}=loadModule('./settings.ts',{setTimeout,clearTimeout})
  const initial=defaultGlobalSettings()
  init(initial)
  const state={isBrowser:true,sidebarOpen:vue.ref(true),shortcuts:vue.ref(true)}
  const services={dock:vue.ref(false),dockSize:vue.ref(220),dockRightSize:vue.ref(530),servicesOpen:vue.ref(false)}
  const settings=createSettings(state,{
    showToast:message=>messages.push(message),
    async apiRequest(path,method,body){
      assert.equal(path,'/api/settings')
      return {settings:method==='POST'?await save(body):initial}
    },
  })
  await settings.initSettings(services)
  return {settings,state,services,messages}
}

test('设置支持重置布局失败后保留原布局与草稿，重试成功再应用',async()=>{
  let fail=true
  const {settings,services,messages}=await onlineSettings(body=>{
    if(fail) throw Error('写入失败')
    return body
  },s=>{s.workbench.sidebarWidth=320;s.workbench.dockHeight=333})
  settings.openGlobalSettings()
  settings.globalDraft.value.appearance.theme='dark'
  await settings.resetWorkbenchLayout()
  assert.match(messages.at(-1),/写入失败/)
  assert.equal(settings.globalSettings.value.workbench.sidebarWidth,320)
  assert.equal(settings.globalDraft.value.workbench.sidebarWidth,320)
  assert.equal(services.dockSize.value,333)
  assert.equal(services.dockRightSize.value,530)
  fail=false
  await settings.resetWorkbenchLayout()
  assert.equal(services.dockSize.value,220)
  assert.equal(settings.globalDraft.value.appearance.theme,'dark')
  assert.equal(settings.globalSettings.value.appearance.theme,'system')
})

test('设置支持弹窗与后台写入串行合并，不回滚布局、模型和已保存的设置',async()=>{
  const writes=[]
  let resume
  const {settings}=await onlineSettings(async body=>{
    writes.push(body)
    if(writes.length===1)await new Promise(resolve=>{resume=resolve})
    return body
  })
  settings.openGlobalSettings()
  settings.globalDraft.value.appearance.theme='dark'
  settings.globalSettings.value.workbench.sidebarWidth=307
  const saved=settings.saveGlobalSettings()
  await new Promise(resolve=>setImmediate(resolve))
  settings.globalSettings.value.agent.recentModels.Codex=['example']
  const background=settings.persistSettings()
  resume()
  await Promise.all([saved,background])
  assert.equal(writes[0].workbench.sidebarWidth,307)
  for(const s of [writes[1],settings.globalSettings.value]){
    assert.equal(s.appearance.theme,'dark')
    assert.equal(s.workbench.sidebarWidth,307)
    assert.deepEqual([...s.agent.recentModels.Codex],['example'])
  }
})

test('设置支持重启前提交防抖中的布局，不带出未保存的设置草稿',async()=>{
  const writes=[]
  const {settings,state}=await onlineSettings(body=>{writes.push(body);return body})
  settings.openGlobalSettings()
  settings.globalDraft.value.appearance.theme='dark'
  state.sidebarOpen.value=false
  await vue.nextTick()
  await settings.waitForSettings()
  assert.equal(writes.length,1)
  assert.equal(writes[0].workbench.sidebarOpen,false)
  assert.equal(writes[0].appearance.theme,'system')
})

test('设置接口直接提交配置，隐私清理确认后才调用，导出仅复制脱敏响应',async()=>{
  let confirmed=false, copied='', cleared=0
  const calls=[]
  const {createSettings,defaultGlobalSettings}=loadModule('./settings.ts',{document:mockDialog(()=>confirmed)})
  const initial=defaultGlobalSettings()
  initial.appearance.theme='dark'
  const settings=createSettings({isBrowser:true,sidebarOpen:vue.ref(true),shortcuts:vue.ref(true)},{
    showToast(){},copyPlainText(text){copied=text},
    async apiRequest(path,method='GET',body){
      calls.push({path,method,body})
      if(path==='/api/diagnostic-report') return {os:'windows',projectCount:3}
      return {settings:body||initial,autostartSupported:true,shells:[{Key:'cmd'}]}
    },
  })
  await settings.initSettings({dock:vue.ref(false),dockSize:vue.ref(220),servicesOpen:vue.ref(false),clearCommands(){cleared++}})
  assert.equal(calls[0].path,'/api/settings')
  assert.equal(settings.globalSettings.value.appearance.theme,'dark')
  assert.equal(settings.shells.value[0].Key,'cmd')
  settings.openGlobalSettings()
  settings.globalDraft.value.appearance.theme='light'
  await settings.saveGlobalSettings()
  assert.equal(calls[1].method,'POST')
  assert.equal(calls[1].body.appearance.theme,'light')
  assert.equal(calls[1].body.settings,undefined)
  await settings.runPrivacyCleanup('archived')
  assert.equal(calls.length,2)
  confirmed=true
  await settings.runPrivacyCleanup('history')
  assert.equal(cleared,1)
  assert.equal(calls.length,2)
  await settings.runPrivacyCleanup('archived')
  assert.equal(calls[2].path,'/api/privacy/cleanup')
  assert.equal(calls[2].body.target,'archived')
  await settings.exportDiagnosticReport()
  assert.equal(copied,JSON.stringify({os:'windows',projectCount:3},null,2))
})

test('设置支持发送快捷键切换、后台闪烁提醒、重置布局、浏览工作树与打开数据目录',async()=>{
  const {vm,actions}=panel()
  actions.length=0
  vm.draft.text='多行提问测试'
  vm.globalSettings.agent.sendKey='ctrl+enter'
  assert.equal(vm.composerAction.title,'发送 (Ctrl+Enter)')
  let prevented=false
  vm.keydown({key:'Enter',shiftKey:false,ctrlKey:false,isComposing:false,preventDefault(){prevented=true}})
  assert.equal(prevented,false)
  assert.equal(actions.some(a=>a.Action==='send'),false)
  vm.keydown({key:'Enter',shiftKey:false,ctrlKey:true,isComposing:false,preventDefault(){prevented=true}})
  assert.equal(prevented,true)
  assert.equal(actions.some(a=>a.Action==='send'),true)

  const frameOps=[]
  const calls=[]
  const {createSettings}=loadModule('./settings.ts',{document:mockDialog(()=>true)})
  const settings=createSettings({isBrowser:true,sidebarOpen:vue.ref(false),shortcuts:vue.ref(true),darkTheme:vue.ref(false),openers:vue.ref([])},{
    showToast(){},copyPlainText(){},
    async apiRequest(path,method='GET',body){
      calls.push({path,method,body})
      if(path==='/api/dialog/folders') return {dirs:['D:/worktrees']}
      if(path==='/api/settings/open-data-dir') return {ok:true}
      return {settings:body||settings.globalSettings.value,autostartSupported:true,shells:[{Key:'cmd',Label:'CMD',Available:true}],openers:[{key:'code',label:'VS Code'}]}
    },
  })
  const dockRightSize=vue.ref(520)
  let placement='right'
  await settings.initSettings({dock:vue.ref(true),dockSize:vue.ref(340),dockRightSize,setDockPlacement(m){placement=m},servicesOpen:vue.ref(false),clearCommands(){},frameAction(op){frameOps.push(op)}})
  settings.notifyTaskEvent('approval')
  assert.ok(frameOps.includes('flash'))
  frameOps.length=0
  settings.globalSettings.value.notifications.onApproval=false
  settings.notifyTaskEvent('approval')
  assert.equal(frameOps.includes('flash'),false)
  settings.globalSettings.value.notifications.flashTaskbar=false
  settings.notifyTaskEvent('complete')
  assert.equal(frameOps.includes('flash'),false)

  settings.openGlobalSettings('git')
  settings.globalDraft.value.appearance.theme='dark'
  await settings.resetWorkbenchLayout()
  assert.equal(settings.globalSettings.value.workbench.sidebarOpen,true)
  assert.equal(settings.globalSettings.value.workbench.sidebarWidth,256)
  assert.equal(placement,'bottom')
  assert.equal(dockRightSize.value,460)
  assert.equal(settings.globalDraft.value.appearance.theme,'dark')
  await settings.browseWorktreeDir()
  assert.equal(settings.globalDraft.value.git.worktreeDir,'D:/worktrees')
  await settings.openDataDir()
  assert.ok(calls.some(c=>c.path==='/api/settings/open-data-dir'))
})

// 为前端接口测试生成真实 JSON 响应。
function waveResponse(data) {
  return {ok:true,status:200,text:async()=>JSON.stringify(data)}
}

test('点击项目行可反复收起和展开，收起时不切换会话',()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'Alpha'}]}})
  const before=actions.length
  vm.toggleProjectRow('p')
  assert.equal(vm.collapsed.p,true)
  assert.equal(actions.length,before)
  vm.toggleProjectRow('p')
  assert.equal(vm.collapsed.p,false)
  vm.toggleProjectRow('p')
  assert.equal(vm.collapsed.p,true)
})

test('项目排序跨端口恢复，快速切换后重启读取最后一次选择',async()=>{
  let disk
  // 每次启动使用独立浏览器存储，只共享设置接口保存的数据。
  async function boot(legacy) {
    const {createSettings,defaultGlobalSettings}=loadModule('./settings.ts',{localStorage:{getItem:()=>legacy}})
    disk ??= defaultGlobalSettings()
    disk.workbench.rememberLayout=false
    const settings=createSettings({isBrowser:true,sidebarOpen:vue.ref(true),shortcuts:vue.ref(true)},{
      showToast:assert.fail,
      async apiRequest(path,method,body){
        assert.equal(path,'/api/settings')
        if(method==='POST') disk=structuredClone(body)
        return {settings:structuredClone(disk)}
      },
    })
    await settings.initSettings({dock:vue.ref(false),dockSize:vue.ref(220),servicesOpen:vue.ref(false)})
    return settings
  }
  const first=await boot('name')
  assert.equal(first.projectSort.value,'name')
  first.projectSort.value='running'
  first.projectSort.value='recent'
  assert.equal(await first.waitForSettings(),true)
  const second=await boot(null)
  assert.equal(second.projectSort.value,'recent')
  second.projectSort.value='manual'
  await second.waitForSettings()
  assert.equal((await boot('recent')).projectSort.value,'manual')
})

test('启动按侧栏首项选中项目，保留明确指定的项目和后续用户选择',()=>{
  const old = {...panel().vm.active, ID:42, Project:'old'}
  const first = {ID:'first', Name:'Beta'}
  const previous = {ID:'old', Name:'Alpha'}
  for (const [mode, Select, expected] of [['manual','','first'],['name','','old'],['manual','old','old']]) {
    const Projects = [first, previous]
    const {vm,window} = panel(undefined, undefined, (vm,win) => {
      vm.globalSettings.workbench.projectSort = mode
      win.receiveWorkspace({State:{Projects,Select}, Chats:mode==='manual'?[old]:[], Selected:mode==='manual'?42:0})
    })
    assert.equal(vm.active.Project, expected)
    if (!Select) assert.equal(vm.groupedProjects[0].projects[0].ID, expected)
    window.receiveWorkspace({State:{Projects:[previous,first]}, Chats:[old], Selected:42})
    assert.equal(vm.active.Project, expected)
  }
})

test('项目排序保留组内顺序，聚焦访问去重并接收桌面分组',()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[
    {ID:'p',Name:'Beta',LastUsed:3,Group:'应用'}, {ID:'q',Name:'Alpha'}, {ID:'r',Name:'Other'},
  ]}})
  window.receiveDesktop({Projects:{q:{Group:'应用',LastUsed:1}},Tasks:{q:[{Info:{pid:1}}]}})
  assert.deepEqual(Array.from(vm.groupedProjects,g=>g.name),['应用','未分组'])
  for(const [mode,first] of [['name','q'],['recent','p'],['running','q']]){
    vm.projectSort=mode
    assert.equal(vm.groupedProjects.find(g=>g.name==='应用').projects[0].ID,first)
  }
  vm.focusProject('q')
  vm.inspectProject('q')
  assert.deepEqual(actions.filter(a=>a.Desktop?.Op==='touchProject').map(a=>a.Desktop.Project),['q'])
})

test('服务总览快捷查找支持组合检索，侧栏定位解除遮挡并展开项目',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'Web',Group:'应用'},{ID:'q',Name:'后台',Group:'服务'}]}})
  window.receiveDesktop({Tasks:{p:[{ID:'ui',Name:'前端',Service:true,Command:'npm run dev',Info:{pid:2,ports:[5173]}}],q:[{ID:'api',Name:'接口',Service:true,Info:{}}]}})
  vm.servicesOpen=true
  vm.paletteKey({key:'f',ctrlKey:true,preventDefault(){}})
  assert.equal(vm.serviceFindOpen,true)
  vm.serviceQuery='web 5173 npm'
  assert.deepEqual(Array.from(vm.serviceOverview.flatRows,x=>x.row.task.ID),['ui'])
  assert.match(await renderPanel(vm),/class="spcCmdLine".*npm run dev/)
  vm.paletteKey({key:'Escape',preventDefault(){}})
  assert.equal(vm.serviceQuery,'')
  assert.equal(vm.servicesOpen,true)
  vm.serviceGroup='应用'
  vm.toggleCardCollapse('q')
  vm.toggleGroupCollapse('服务')
  vm.toggleProjectRow('q')
  assert.equal(vm.serviceGroup,'')
  assert.ok(!vm.collapsedCards.q && !vm.collapsedGroups['服务'])
  vm.serviceGroup='应用'
  window.receiveDesktop({Projects:{p:{Group:'新版'}}})
  await vue.nextTick()
  assert.equal(vm.serviceGroup,'')
})

test('服务总览健康异常计数统一，表格和批量操作均可取消等待重启',async()=>{
  const {vm,window,actions}=panel()
  const task={ID:'api',Name:'接口',Service:true,Info:{pid:1,healthStatus:'unhealthy'}}
  window.receiveDesktop({Tasks:{p:[task]}})
  assert.equal(vm.totalIssueCount,1)
  assert.equal(vm.projectErrorCount('p'),1)
  window.receiveDesktop({Tasks:{p:[{...task,Info:{pid:0,status:'failed',phase:'restarting',restartAt:Date.now()+6000}}]}})
  vm.servicesOpen=true
  vm.overviewMode='table'
  const html=await renderPanel(vm)
  assert.ok(html.includes('取消重启') && html.includes('全部停止'))
  window.confirm=message=>{assert.match(message,/重启/);return true}
  await vm.runServiceBatch('stopAll')
  assert.equal(actions.at(-1).Desktop.Op,'stopAll')
})

test('服务总览分组名称与空分组占位符不冲突',()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'前端',Group:'__ungrouped'},{ID:'q',Name:'接口'},{ID:'r',Name:'文档',Group:'未分组'}]}})
  const overview=vm.serviceOverview
  assert.equal(overview.groups.length,3)
  assert.equal(new Set(overview.groupTabs.map(g=>g.key)).size,4)
  assert.equal(new Set(overview.groupTabs.map(g=>g.label)).size,4)
})

test('服务总览分组操作在完成前锁住组内任务，不影响其他组',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'前端',Group:'本地'},{ID:'q',Name:'接口'}]}})
  vm.desktop('stopGroup','','','',{Group:'本地'})
  assert.equal(vm.isTaskPending('web','p'),true)
  assert.equal(vm.isProjectPending('p'),true)
  assert.equal(vm.isTaskPending('api','q'),false)
  window.receiveDesktop({})
  assert.equal(vm.isTaskPending('web','p'),false)
})

test('服务总览按项目、命令和端口组合搜索，区分进程失败与日志错误',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'Web-App'},{ID:'q',Name:'空项目'}]}})
  window.receiveDesktop({Tasks:{p:[
    {ID:'web',Name:'前端',Service:true,Favorite:true,HasError:true,Info:{pid:4,ports:[5173,8888],cpu:1.2,memory:36}},
    {ID:'api',Name:'后端',Service:true,Favorite:false,Info:{status:'failed',portConflict:8080}},
    {ID:'build',Name:'构建',Service:false,Favorite:true,Info:{status:'stopped'}},
  ]}})
  vm.servicesOpen=true
  const ids=()=>Array.from(vm.serviceOverview.cards.flatMap(c=>c.rows),r=>r.task.ID)
  assert.deepEqual(Array.from(vm.serviceOverview.filters,f=>[f.key,f.count]),[['all',3],['running',1],['issue',2]])
  assert.equal(vm.serviceOverview.cards.length,2)
  const html=await renderPanel(vm)
  assert.doesNotMatch(html,/topUsagePill|serviceSearch|startFavorites|spcStar|spcSubHead|构建与脚本 \(/)
  assert.match(html,/配置命令/)
  assert.match(html,/停止 · 前端/)
  // 所有服务与构建脚本直接平铺展示，不渲染分组小标题栏。
  assert.match(html,/执行 · 构建/)
  vm.serviceFilter='issue'
  assert.deepEqual(ids(),['web','api'])
  assert.deepEqual(Array.from(vm.serviceOverview.cards[0].rows,r=>r.label),['运行中','失败'])
  vm.serviceFilter='running'
  assert.deepEqual(ids(),['web'])
  vm.resetServiceFilters()
  assert.deepEqual(ids(),['web','api','build'])
})

test('服务总览极简顶栏、脚本默认折叠、渐进日志按钮、更多菜单与表格脚本汇总',async()=>{
  const {vm,window}=panel()
  window.innerWidth=1280
  window.innerHeight=800
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'Web-App'},{ID:'q',Name:'CLI-Tool'}]}})
  window.receiveDesktop({
    Projects:{
      p:{Dir:'D:/work/web',RuntimeSummary:'Node 20.19.0 · npm'},
      q:{Dir:'D:/work/cli'},
    },
    Tasks:{
      p:[
        {ID:'dev',Name:'开发',Command:'npm run dev',Service:true,Favorite:false,Info:{}},
        {ID:'api',Name:'接口',Command:'go run .',Service:true,Favorite:false,ErrorCount:3,Info:{status:'failed',lastErrorLine:'listen tcp :8080: bind: address already in use'}},
        {ID:'build',Name:'构建',Command:'npm run build',Service:false,Info:{status:'stopped'}},
        {ID:'lint',Name:'检查',Command:'npm run lint',Service:false,Info:{}},
      ],
      q:[
        {ID:'check',Name:'校验',Command:'go test ./...',Service:false,Info:{}},
      ],
    },
  })
  vm.projectGitStatuses={p:{IsRepo:true,Branch:'feat/agent-workbench-review',Dirty:82}}
  vm.servicesOpen=true

  // 1. 空闲态顶栏与卡片不渲染三个点按钮、重复日志图标按钮、独立第二行元数据；默认停靠底部。
  assert.equal(vm.effectiveDockPlacement, 'bottom')
  const idleHtml=await renderPanel(vm)
  const overviewStart=idleHtml.indexOf('<section class="servicesPage"')
  assert.ok(overviewStart>=0)
  const idleOverview=idleHtml.slice(overviewStart)
  assert.doesNotMatch(idleOverview,/topUsagePill|dockLayoutToggle|serviceIssuePill|spcProjectIcon|runtimeChip|overviewMoreBtn|spcMoreBtn|spcRowMoreBtn|spcLogBtn|spcProjectMeta|serviceSearch|startFavorites|spcStar|spcSubHead|构建与脚本 \(|data-filter="favorite"/)
  assert.match(idleOverview,/>2 个项目</)
  assert.doesNotMatch(idleOverview,/0 运行中|CPU 0\.0%|内存 0 MB/)
  assert.doesNotMatch(idleOverview,/startFavorites|stopServices/)
  assert.match(idleOverview,/aria-label="同步所有脚本"/)
  assert.match(idleOverview,/class="iconBtn sm overviewDockBtn"[^>]*aria-label="切换输出面板"/)
  assert.match(idleOverview,/class="iconBtn sm spcHeadTool spcSettingsBtn"[^>]*aria-label="项目设置 · Web-App"/)
  // 工具栏仅保留 3 档筛选：全部 / 运行中 / 异常（无常用与搜索框）。
  assert.match(idleOverview,/data-filter="all"[^>]*title="全部任务（2 个常驻服务，3 条构建与脚本）"[^>]*>全部(?:<!--v-if-->)?<\/button>/)
  assert.match(idleOverview,/data-filter="running"[^>]*>运行中(?:<!--v-if-->)?<\/button>/)
  assert.match(idleOverview,/data-filter="issue"[^>]*>异常<span class="nonzero">1<\/span><\/button>/)
  // Git 分支并入卡片标题单行，保留可截断分支名与独立不截断脏数；失败行有 lastErrorLine 时不再重复渲染失败徽标。
  assert.match(idleOverview,/class="gitBranchName">feat\/agent-workbench-review<\/span><b class="gitDirty">\+82<\/b>/)
  assert.doesNotMatch(idleOverview,/class="spcState[^"]*">未启动<\/span>/)
  assert.doesNotMatch(idleOverview,/class="spcState[^"]*failed"/)
  assert.match(idleOverview,/class="spcErrorLine"/)
  // 异常任务的错误数直接在行内以紧凑红徽章提示，不堆叠重复的 ≡ 日志图标按钮。
  assert.match(idleOverview,/class="spcErrBadge"[^>]*>3 错误<\/span>/)
  // 默认隐藏命令行。
  assert.doesNotMatch(idleOverview,/class="spcCmdLine"/)
  // 服务与构建脚本直接平铺展示，不渲染分组小标题栏。
  assert.match(idleOverview,/执行 · 构建/)
  assert.match(idleOverview,/执行 · 校验/)

  // 2. 顶栏输出面板按钮一键切换底部观测区显隐，整张项目卡片（卡片头与任务行）共享完全一致的右键菜单。
  vm.toggleDock()
  assert.equal(vm.dockVisible,true)
  assert.equal(vm.effectiveDockPlacement,'bottom')
  const openOverview=(await renderPanel(vm)).slice(overviewStart)
  assert.match(openOverview,/class="iconBtn sm overviewDockBtn active"/)
  vm.openServiceCardContextMenu({clientX:80,clientY:80}, vm.projects[0])
  const cardMenuA = Array.from(vm.ctxMenu.items.filter(i=>!i.divider), i=>i.label)
  vm.openServiceCardContextMenu({clientX:80,clientY:120}, vm.projects[0], vm.taskMap.p[0])
  const cardMenuB = Array.from(vm.ctxMenu.items.filter(i=>!i.divider), i=>i.label)
  assert.deepEqual(cardMenuA, cardMenuB)
  assert.deepEqual(cardMenuA, ['打开项目目录', '用默认编辑器打开', '打开外部终端', '同步项目脚本', '项目设置…'])
  vm.closePopovers()

  // 3. 运行态顶栏显示运行数与资源，运行行单行展示端口与轻量指标，无重复日志按钮。
  window.receiveDesktop({Tasks:{
    p:[
      {ID:'dev',Name:'开发',Command:'npm run dev',Service:true,Favorite:false,Info:{pid:99,cpu:2.5,memory:64,ports:[5173]}},
      {ID:'api',Name:'接口',Command:'go run .',Service:true,Favorite:false,Info:{}},
      {ID:'build',Name:'构建',Command:'npm run build',Service:false,Info:{pid:100,cpu:1.0,memory:32}},
    ],
    q:[
      {ID:'check',Name:'校验',Command:'go test ./...',Service:false,Info:{}},
    ],
  }})
  const liveHtml=await renderPanel(vm)
  assert.match(liveHtml,/class="serviceLiveCount active">2 运行中<\/span>/)
  assert.match(liveHtml,/CPU <b>3\.5%<\/b> · <b>96 MB<\/b>/)
  assert.match(liveHtml,/class="subtleBtn sm stopServices"/)
  assert.match(liveHtml,/class="spcRow selected"/)
  assert.match(liveHtml,/class="spcMeta spcInlineMeta"/)
  assert.doesNotMatch(liveHtml,/spcLogBtn|spcRowMoreBtn|spcMoreBtn|spcStar|spcSubHead/)
  assert.match(liveHtml,/停止 · 构建/)

  // 4. 紧凑表格视图直接平铺服务与脚本，不渲染每行 Git 胶囊或分组汇总行。
  window.receiveDesktop({Tasks:{
    p:[
      {ID:'dev',Name:'开发',Command:'npm run dev',Service:true,Favorite:false,Info:{}},
      {ID:'build',Name:'构建',Command:'npm run build',Service:false,Info:{}},
    ],
    q:[
      {ID:'check',Name:'校验',Command:'go test ./...',Service:false,Info:{}},
    ],
  }})
  vm.overviewMode='table'
  const tblHtml=await renderPanel(vm)
  assert.doesNotMatch(tblHtml,/构建与脚本 \(|svcTblScriptGroupRow|gitChip|spcStar/)
  assert.match(tblHtml,/执行 · 构建/)

  // 6. 全局设置「通知与用量」页已精简掉重复的「打开用量中心」跳转卡，仅保留核心预警项。
  const settingsModalHtml = async () => (await renderPanel(vm)).split('class="modalCard globalSettingsModal"')[1] || ''
  vm.openGlobalSettings('usage')
  assert.equal(vm.globalTab,'notifications')
  assert.match(await settingsModalHtml(),/每日 Token 预警/)
  assert.doesNotMatch(await settingsModalHtml(),/打开用量中心/)
})

test('服务总览批量停止需确认且不展示常用启动按钮',async()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'前端'},{ID:'q',Name:'后端'}]}})
  const Tasks={
    p:[{ID:'web',Name:'开发',Service:true,Info:{pid:11}},{ID:'build',Name:'编译',Service:false,Info:{pid:12}}],
    q:[{ID:'api',Name:'接口',Service:true,Info:{}}],
  }
  window.receiveDesktop({Tasks})
  vm.servicesOpen=true
  const card=(await renderPanel(vm)).match(/<article[^>]*class="serviceProjectCard"[^>]*>[\s\S]*?<\/article>/)?.[0]
  assert.doesNotMatch(card,/启动常用/)
  assert.match(card,/停止项目/)
  const messages=[]
  window.confirm=message=>{messages.push(message);return false}
  await vm.runServiceBatch('stopAll')
  assert.match(messages[0],/2 个任务/)
  assert.ok(!actions.some(a=>a.Desktop?.Op.endsWith('All')))
  window.confirm=()=>true
  await vm.runServiceBatch('stopAll')
  assert.equal(actions.at(-1).Desktop.Op,'stopAll')
  assert.equal(actions.at(-1).Desktop.Project,'')
})

test('服务总览原地切换日志与项目终端，跨视图保留统一观测区、对话与工作树隔离',async()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'前端'},{ID:'q',Name:'后端'}]}})
  const Tasks={p:[{ID:'dev',Name:'开发',Service:true,Info:{}}],q:[{ID:'api',Name:'接口',Service:true,Info:{}}]}
  window.receiveDesktop({Tasks})
  vm.active.WorktreeDir='D:/trees/local'
  vm.draft.text='保留输入'
  vm.inspectProject('p','','console')
  const chatID=vm.current, chatKey=vm.shellKey
  vm.shellInput[chatKey]='未提交的命令'
  vm.servicesOpen=true
  await vue.nextTick()
  // 统一观测区跨视图保持展开，不销毁当前日志/终端状态。
  assert.equal(vm.dockVisible,true)
  vm.inspectProject('q','api')
  assert.equal(vm.servicesOpen,true)
  assert.equal(vm.dockProject.ID,'q')
  assert.equal(vm.project.ID,'p')
  assert.equal(actions.at(-1).Desktop.Watch,'api')
  window.receiveDesktop({Tasks,Watch:'api',Log:'api log'})
  assert.equal(vm.logText,'api log')
  vm.inspectProject('p','','console')
  assert.equal(vm.shellKey,'p')
  assert.equal(actions.at(-1).Desktop.WorktreeDir,undefined)
  vm.inspectProject('q','','console')
  vm.shellInput[vm.shellKey]='echo ok'
  await vm.submitLine()
  assert.equal(actions.at(-1).Desktop.Project,'q')
  assert.equal(actions.at(-1).Desktop.Console,'q')
  assert.equal(actions.at(-1).Desktop.WorktreeDir,undefined)
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.dockVisible,false)
  assert.equal(actions.at(-1).Desktop.Console,'')
  vm.paletteKey({key:'Escape'})
  await vue.nextTick()
  assert.equal(vm.servicesOpen,false)
  assert.equal(vm.current,chatID)
  assert.equal(vm.draft.text,'保留输入')
  // 返回对话视图后，切回本项目终端仍恢复工作树隔离草稿。
  vm.inspectProject('p','','console')
  assert.equal(vm.consoleOpen,true)
  assert.equal(vm.dockVisible,true)
  assert.equal(vm.shellInput[vm.shellKey],'未提交的命令')
  assert.equal(actions.at(-1).Desktop.WorktreeDir,'D:/trees/local')
})

test('跨视图统一保留双栏对比与跨项目日志标签，运行时端口冲突仍能停止',async()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'前端'},{ID:'q',Name:'后端'}]}})
  window.receiveDesktop({Tasks:{
    p:[{ID:'dev',Name:'开发',Service:true,Info:{}},{ID:'test',Name:'测试',Info:{}}],
    q:[{ID:'api',Name:'接口',Service:true,Info:{pid:20,portConflict:3000}}],
  }})
  vm.inspectProject('p','test')
  vm.toggleLogSplit()
  assert.equal(vm.secondTaskID,'dev')
  vm.servicesOpen=true
  await vue.nextTick()
  // 切换到服务总览保留原双栏选择，不再重置为单栏。
  assert.equal(vm.logSplit,true)
  assert.equal(vm.secondTaskID,'dev')
  vm.serviceFilter='issue'
  assert.match(await renderPanel(vm),/停止 · 接口/)
  vm.inspectProject('q','api')
  vm.selectSecondTask('test')
  assert.equal(actions.at(-1).Desktop.Watch,'api')
  assert.equal(actions.at(-1).Desktop.Watch2,'test')
  vm.servicesOpen=false
  await vue.nextTick()
  assert.equal(vm.logSplit,true)
  const lastDesktop=actions.findLast(a=>a.Desktop)?.Desktop
  assert.equal(lastDesktop?.Watch,'api')
  assert.equal(lastDesktop?.Watch2,'test')
  assert.ok(vm.logTabItems.some(t => t.id === 'test') && vm.logTabItems.some(t => t.id === 'api'))
})

test('服务总览退出快捷键只处理当前页面，空项目可直接添加',async()=>{
  const {vm,window}=panel()
  vm.servicesOpen=true
  vm.query='保留会话筛选'
  vm.serviceFilter='running'
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.serviceFilter,'all')
  assert.equal(vm.servicesOpen,true)
  assert.equal(vm.query,'保留会话筛选')
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.servicesOpen,false)
  vm.servicesOpen=true
  window.receiveWorkspace({Chats:[],State:{Projects:[]}})
  const html=await renderPanel(vm)
  assert.match(html,/选择项目文件夹/)
  assert.doesNotMatch(html,/class="serviceToolbar"/)
})

test('服务卡片展示依赖、就绪、重启和端口冲突，轮询受全局设置及可见性约束',async()=>{
  const {vm,window,sandbox}=panel()
  const info={pid:1,cpu:0,memory:0,seconds:2,readySeconds:1.2,restartCount:2,portConflict:8080,conflictPID:42,healthStatus:'healthy',healthDetail:'127.0.0.1:8080 TCP 可连接'}
  const healthyInfo={pid:2,cpu:0.2,memory:42,seconds:36,ports:[80],readySeconds:2,restartCount:0,healthStatus:'healthy',healthDetail:'127.0.0.1:80 TCP 可连接'}
  const badInfo={pid:3,cpu:0.5,memory:64,seconds:10,healthStatus:'unhealthy',healthDetail:'GET /health 503'}
  window.receiveDesktop({Tasks:{p:[
    {ID:'dev',Name:'服务',Service:true,Info:info,AutoRestart:true,DependsOn:['db']},
    {ID:'web',Name:'前端',Service:true,Info:healthyInfo,AutoRestart:true},
    {ID:'api',Name:'异常接口',Service:true,Info:badInfo},
    {ID:'db',Name:'数据库',Info:{}},
  ]}})
  vm.servicesOpen=true
  const html=await renderPanel(vm)
  // 诊断徽标区仅保留依赖、实际重启（琥珀色）、端口冲突与健康异常明细；就绪时长与健康正常详情收入 tooltip。
  const devRow=html.split('<div class="spcRow">').find(part=>part.includes('停止 · 服务')) || ''
  assert.ok(devRow, '应渲染带诊断徽标的常驻服务行')
  const badgeRow=devRow.match(/<div class="svcBadgeRow">([\s\S]*?)<\/div>/)?.[1] || ''
  for(const text of ['依赖 数据库','已重启 2 次','端口 :8080 冲突 (PID 42)']) assert.ok(badgeRow.includes(text), `徽标区应包含 ${text}`)
  assert.match(badgeRow,/class="svcAutoTag restarting"/)
  assert.ok(!badgeRow.includes('就绪 1.2s'), '就绪时长不应常驻徽标行')
  assert.ok(!badgeRow.includes('TCP 可连接'), '健康正常详情不应常驻徽标行')
  assert.match(devRow,/class="svcPhaseDot"[^>]*title="[^"]*就绪 1\.2s[^"]*"/)
  assert.match(devRow,/class="svcPhaseDot"[^>]*title="[^"]*127\.0\.0\.1:8080 TCP 可连接[^"]*"/)
  assert.match(devRow,/class="spcMeta spcInlineMeta"[^>]*title="[^"]*就绪 1\.2s[^"]*"/)
  // 正常健康服务（即使开启 AutoRestart 且带 readySeconds/healthDetail）徽标为空，彻底消除第 3 行噪声。
  const healthyTask=vm.taskMap.p.find(t=>t.ID==='web')
  assert.deepEqual(Array.from(vm.serviceBadges('p',healthyTask)),[])
  // 健康异常服务在主行显示「健康异常」胶囊并在徽标区补充失败详情。
  assert.match(html,/class="spcHealthPill unhealthy"[^>]*>健康异常<\/span>/)
  assert.match(html,/class="svcHealthTag unhealthy">GET \/health 503<\/span>/)
  const delays=[]
  sandbox.document={hidden:false}
  window.setTimeout=(_,ms)=>delays.push(ms)
  for(const ms of [20,2333,9999]){
    vm.globalSettings.advanced.pollIntervalMs=ms
    window.receiveDesktop({})
  }
  sandbox.document.hidden=true
  window.receiveDesktop({})
  assert.deepEqual(delays,[500,2333,5000])
})

test('运行态单服务卡片极简收敛、多服务或折叠恢复卡片头汇总，紧凑表格无双绿胶囊',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'RuoYi-Vue3'}]}})
  window.receiveDesktop({Tasks:{p:[
    {ID:'web',Name:'启动前端',Service:true,Favorite:true,AutoRestart:true,Info:{pid:10,cpu:0,memory:42,seconds:36,ports:[80],readySeconds:2,healthStatus:'healthy',healthDetail:'127.0.0.1:80 TCP 可连接'}},
    {ID:'api',Name:'启动后端',Service:true,Info:{}},
  ]}})
  vm.servicesOpen=true

  // 1. 单健康运行服务（展开、无筛选）：卡片头不渲染 1 运行中 / 停止项目 / spcResInfo，服务行不渲染稳态胶囊、健康绿胶囊、第 3 行徽标与隐形占位按钮。
  const singleHtml=await renderPanel(vm)
  const card=singleHtml.match(/<article[^>]*class="serviceProjectCard"[^>]*>[\s\S]*?<\/article>/)?.[0] || ''
  assert.ok(card)
  assert.equal(vm.showCardRunningHeader(vm.serviceOverview.cards[0]),false)
  assert.match(card,/<strong title="RuoYi-Vue3 · 1 运行中 · CPU 0\.0% · 42 MB">RuoYi-Vue3<\/strong>/)
  assert.doesNotMatch(card,/class="live"[^>]*>1 运行中|停止项目|spcResInfo|spcHealthPill|svcBadgeRow|spcHoverMetaBtn/)
  assert.doesNotMatch(card,/class="spcState[^"]*">运行中<\/span>/)
  assert.match(card,/class="svcPhaseDot"[^>]*title="运行中 · 127\.0\.0\.1:80 TCP 可连接 · 就绪 2s"/)
  assert.match(card,/class="spcMeta spcInlineMeta"[^>]*title="进程 PID 10 · 就绪 2s · 127\.0\.0\.1:80 TCP 可连接"/)

  // 2. 折叠卡片时恢复卡片头汇总与停止项目入口。
  vm.toggleCardCollapse('p')
  assert.equal(vm.showCardRunningHeader(vm.serviceOverview.cards[0]),true)
  const collapsedCard=(await renderPanel(vm)).match(/<article[^>]*class="serviceProjectCard"[^>]*>[\s\S]*?<\/article>/)?.[0] || ''
  assert.match(collapsedCard,/1 运行中/)
  assert.match(collapsedCard,/停止项目/)
  vm.toggleCardCollapse('p')

  // 3. 多服务同时运行：卡片头显示 2 运行中 与 停止项目；紧凑表格视图单态呈现且不渲染双绿胶囊或隐形健康检查占位按钮。
  window.receiveDesktop({Tasks:{p:[
    {ID:'web',Name:'启动前端',Service:true,Favorite:true,Info:{pid:10,cpu:0,memory:42,seconds:36,ports:[80],healthStatus:'healthy',healthDetail:'127.0.0.1:80 TCP 可连接'}},
    {ID:'api',Name:'启动后端',Service:true,Info:{pid:20,cpu:1.5,memory:128,seconds:12,healthStatus:'unhealthy',healthDetail:'503'}},
  ]}})
  assert.equal(vm.showCardRunningHeader(vm.serviceOverview.cards[0]),true)
  const multiCard=(await renderPanel(vm)).match(/<article[^>]*class="serviceProjectCard"[^>]*>[\s\S]*?<\/article>/)?.[0] || ''
  assert.match(multiCard,/2 运行中/)
  assert.match(multiCard,/停止项目/)

  vm.overviewMode='table'
  const tblHtml=await renderPanel(vm)
  assert.doesNotMatch(tblHtml,/spcHealthPill|svcHoverAct/)
  assert.match(tblHtml,/class="spcState running">运行中<\/span>/)
  assert.match(tblHtml,/class="spcState unhealthy">健康异常<\/span>/)
})

test('观测区右侧独立工具栏、渐进隐藏空态按钮、单多日志标签收敛与更多菜单完整项',async()=>{
  const {vm,window}=panel(undefined,{innerWidth:1440})
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'RuoYi-Vue3'},{ID:'q',Name:'Orvix'}]}})
  window.receiveDesktop({Tasks:{
    p:[
      {ID:'web',Name:'前端',Service:true,Info:{pid:10}},
      {ID:'api',Name:'后端',Service:true,Info:{}},
    ],
    q:[
      {ID:'go',Name:'服务',Service:true,Info:{pid:20}},
    ],
  }})
  vm.servicesOpen=true
  vm.setDockPlacement('right')

  // 1. 空终端：右侧分栏单栏将 .paneTools 独立于 .dockBar 外，无三个点更多按钮，直接平铺查找/外部终端/最大化，不渲染空态清空与交给 Agent。
  vm.inspectProject('p','','console')
  const emptyTermHtml=await renderPanel(vm)
  const dockStart=emptyTermHtml.indexOf('<section class="dockPanel')
  const dockHtml=emptyTermHtml.slice(dockStart)
  const barBlock=dockHtml.match(/<div class="dockBar">[\s\S]*?<div class="dockWindowActions">[\s\S]*?<\/div>\s*<\/div>/)?.[0] || ''
  assert.ok(barBlock)
  assert.match(barBlock,/class="dockModeSwitch"/)
  assert.doesNotMatch(barBlock,/class="paneTools"/)
  assert.match(barBlock,/class="iconBtn xs dockMaxBtn"[^>]*title="最大化面板"/)
  assert.match(dockHtml,/<div class="paneTools">/)
  assert.doesNotMatch(dockHtml,/panePause|paneTime|paneCopy|paneExport|paneClear|paneAgent|dockDots|更多操作/)
  assert.match(dockHtml,/aria-label="查找终端输出"/)
  assert.match(dockHtml,/class="iconBtn xs paneExternal"[^>]*title="打开外部终端"/)

  vm.shellPane.receive('hello world\n',1,false)
  const liveTermHtml=(await renderPanel(vm)).slice(emptyTermHtml.indexOf('<section class="dockPanel'))
  assert.match(liveTermHtml,/class="iconBtn xs paneClear"/)
  assert.match(liveTermHtml,/class="textBtn paneAgent"[^>]*>交给 Agent<\/button>/)

  // 2. 底部停靠单栏时将 .paneTools 内联在 .dockBar 中，最大化时移出到独立次栏并展示还原按钮。
  vm.setDockPlacement('bottom')
  const bottomDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  const bottomBar=bottomDock.match(/<div class="dockBar">[\s\S]*?<div class="dockWindowActions">[\s\S]*?<\/div>\s*<\/div>/)?.[0] || ''
  assert.match(bottomBar,/class="paneTools"/)
  vm.expanded=true
  const maxDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  const maxBar=maxDock.match(/<div class="dockBar">[\s\S]*?<div class="dockWindowActions">[\s\S]*?<\/div>\s*<\/div>/)?.[0] || ''
  assert.doesNotMatch(maxBar,/class="paneTools"/)
  assert.match(maxBar,/dockRestoreBtn/)
  vm.expanded=false
  vm.setDockPlacement('right')

  // 3. 单日志标签渲染单个统一胶囊且不渲染 .dockTaskPills / .logTabStrip（单任务隐藏下拉箭头）；多标签在 .dockTaskPills 内平铺多个同款胶囊，双栏第二栏保留对比下拉。
  vm.inspectProject('q','go')
  const singleTaskDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.doesNotMatch(singleTaskDock,/aria-label="当前任务"/)
  assert.match(singleTaskDock,/class="runSplitPill dockRunPill active running single"[\s\S]*class="runSplitName">服务<\/span>/)
  if(vm.logTabItems[0]) vm.closeLogTab(vm.logTabItems[0].id)

  vm.inspectProject('p','web')
  const oneTabDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.doesNotMatch(oneTabDock,/class="logTabStrip"/)
  assert.doesNotMatch(oneTabDock,/class="dockTaskPills"/)
  assert.match(oneTabDock,/aria-label="当前任务"/)
  assert.match(oneTabDock,/class="iconBtn xs paneRestart"/)
  // 正常运行稳态不渲染重复的「运行中」状态文字。
  assert.doesNotMatch(oneTabDock,/class="dockStatus"[^>]*>运行中<\/span>/)

  vm.openLogTab('q','go')
  const twoTabDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.doesNotMatch(twoTabDock,/class="logTabStrip"/)
  assert.match(twoTabDock,/class="dockTaskPills"/)
  assert.equal((twoTabDock.match(/class="runSplitPill dockRunPill/g) || []).length, 2)
  assert.match(twoTabDock,/aria-label="当前任务"/)

  vm.toggleLogSplit()
  const splitDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.match(splitDock,/class="dockActiveChip"[^>]*>双栏 ×<\/button>/)
  assert.match(splitDock,/aria-label="对比任务"/)
  vm.toggleLogSplit()

  // 4. 精简右键菜单：不重复顶栏明显按钮（交给 Agent/清空/外部终端）与快捷键，收纳折叠重复行等低频偏好，空态无禁用占位项。
  vm.mainLog.receiveSnapshot({entries:[],hasPrev:false,truncated:false,lastId:0})
  vm.openOutputMenu({type:'contextmenu',clientX:24,clientY:24},vm.mainLog)
  const emptyItems=vm.ctxMenu.items.filter(i=>!i.divider)
  const emptyLabels=emptyItems.map(i=>i.label)
  for(const label of ['显示时间戳','折叠重复行','全部服务聚合日志','日志+终端并排']){
    assert.ok(emptyLabels.includes(label),`空态右键菜单应包含：${label}`)
  }
  for(const removed of ['查找与筛选','最大化面板','自动换行','暂停跟随','仅看错误','复制全部输出','清空日志','交给 Agent 排查','加入待排查片段','双栏日志对比']){
    assert.ok(!emptyLabels.includes(removed),`空态右键菜单不应堆叠：${removed}`)
  }
  assert.ok(emptyItems.every(i=>!i.disabled),'空态右键菜单不应渲染禁用占位项')

  vm.mainLog.receiveSnapshot({entries:[{id:1,atMs:Date.now(),stream:'stdout',level:'error',raw:'ERROR boom'}],hasPrev:false,truncated:false,lastId:1})
  // 单处错误不渲染多余的上下跳转箭头；点击错误数仅切换仅看错误，不强行弹出筛选栏且不堆叠重复筛选提示条。
  const singleErrDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.match(singleErrDock,/class="logErrorCount"[^>]*>1 错误<\/button>/)
  assert.doesNotMatch(singleErrDock,/class="iconBtn xs logErrJump"/)
  vm.mainLog.errorsOnly=true
  assert.equal(vm.mainLog.searchOpen,false)
  assert.equal(vm.mainLog.hasHiddenFilter,false)
  const soloErrDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.doesNotMatch(soloErrDock,/class="logActiveFilterStrip"/)
  vm.mainLog.errorsOnly=false

  // 打开查找条后仅渲染单行搜索框（Aa/.*）与 3 档等级下拉，无独立排除词框、stdout/stderr、时间下拉与第三层红色错误聚合条。
  vm.mainLog.find(true)
  const searchDock=(await renderPanel(vm)).match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.match(searchDock,/class="logSearchBar"/)
  assert.doesNotMatch(searchDock,/logExcludeField|logErrBanner|logSnippetBar|compactFilters|全部输出|全部时间|仅警告|普通日志/)
  vm.mainLog.find(false)

  vm.openOutputMenu({type:'contextmenu',clientX:24,clientY:24},vm.mainLog)
  const liveLabels=vm.ctxMenu.items.filter(i=>!i.divider).map(i=>i.label)
  for(const label of ['复制全部输出','显示时间戳','折叠重复行','全部服务聚合日志','日志+终端并排']){
    assert.ok(liveLabels.includes(label),`有输出时右键菜单应包含：${label}`)
  }
  for(const removed of ['交给 Agent 排查','加入待排查片段','清空日志','双栏日志对比','查找与筛选','最大化面板','自动换行','暂停跟随','仅看错误']){
    assert.ok(!liveLabels.includes(removed),`右键菜单不应重复顶栏按钮或混入冗余项：${removed}`)
  }
  const timeItem=vm.ctxMenu.items.find(i=>i.label==='显示时间戳')
  assert.equal(timeItem.checked,false)
  vm.runContextItem(timeItem)
  assert.equal(vm.mainLog.showTime,true)
  const foldItem=vm.ctxMenu.items.find(i=>i.label==='折叠重复行')
  assert.equal(foldItem.checked,false)
  vm.runContextItem(foldItem)
  assert.equal(vm.mainLog.fold,true)
  assert.equal(vm.mainLog.filtered,false)
})

test('日志按等级与排除词筛选，交给 Agent 仅使用脱敏结果并关联只读会话',async()=>{
  const requests=[]
  const {vm,window,actions}=panel(async(path,opt)=>{
    requests.push([path,JSON.parse(opt.body)])
    return waveResponse({text:'[已脱敏]'})
  })
  window.receiveDesktop({Tasks:{p:[{ID:'dev',Name:'开发',Service:true,Info:{}}]}})
  vm.inspectProject('p','dev')
  window.receiveDesktop({Watch:'dev',Log:'WARN slow query\nERROR healthcheck noise\nERROR boom token=secret\nINFO ok'})
  // 主搜索框直接支持 -排除词，与等级筛选叠加生效。
  vm.logQuery='-healthcheck'
  vm.logLevel='err'
  assert.equal(vm.errorsOnly,true)
  assert.match(vm.logText,/ERROR boom/)
  assert.doesNotMatch(vm.logText,/healthcheck|WARN|INFO/)
  vm.logLevel='warn'
  assert.match(vm.logText,/WARN slow query/)
  assert.match(vm.logText,/ERROR boom/)
  assert.doesNotMatch(vm.logText,/INFO ok/)
  vm.errorsOnly=true
  assert.equal(vm.logLevel,'err')
  await vm.explainLog(1,'new')
  assert.equal(requests[0][0],'/api/desktop')
  assert.equal(requests[0][1].Op,'redact')
  assert.match(requests[0][1].Text,/ERROR boom token=secret/)
  assert.match(vm.draft.text,/已脱敏/)
  assert.doesNotMatch(vm.draft.text,/token=secret/)
  assert.equal(vm.draft.write,false)
  assert.equal(vm.logFixLinks.dev,vm.current)
  assert.match(await renderPanel(vm),/logFixBadge/)
  assert.equal(actions.some(a=>a.Action==='send'),false)
})

test('五个终端隔离输入与 Shell，收藏直接执行，搜索及清屏仅操作当前槽位',async()=>{
  const {vm,actions,window}=panel()
  vm.inspectProject('p','','console')
  vm.globalSettings.terminal.defaultShell='powershell'
  for(let i=0;i<5;i++){
    vm.switchSlot(i)
    vm.shellInput[vm.shellKey]='echo '+i
  }
  vm.addTermTab()
  assert.equal(vm.termTabs.length,5)
  vm.shellKind='gitbash'
  await vm.favoriteInput()
  vm.runFavorite(vm.favoriteCommands[0].command)
  assert.equal(actions.at(-1).Desktop.Shell,'gitbash')
  assert.equal(actions.at(-1).Desktop.Line,'echo 4')
  window.receiveDesktop({Slot:4,Console:'p',ShellKind:'gitbash',ShellRunning:true,Output:'foo\nbar'})
  vm.termQuery='bar'
  assert.equal(vm.renderedShell.plain,'bar')
  vm.clearShell()
  assert.equal(actions.at(-1).Desktop.Op,'clearShell')
  assert.equal(vm.shellText,'')
  vm.switchSlot(2)
  assert.equal(vm.shellKind,'powershell')
  assert.equal(vm.shellInput[vm.shellKey],'echo 2')
  vm.closeTermTab(4)
  assert.equal(actions.at(-1).Desktop.Slot,4)
  assert.equal(vm.termTabs.length,4)
})

test('文件树按层展开并复用缓存，定位代码后引用和附加不发送',async()=>{
  const urls=[]
  const {vm,actions}=panel(async url=>{
    if(!url.startsWith('/api/files/')) return waveResponse([])
    urls.push(url)
    if(url.includes('/read?')) return waveResponse({Path:'src/a.ts',Content:'// note\nconst n = 1 < 2',Lines:2,Size:23})
    return waveResponse(url.endsWith('path=src')?[{Name:'a.ts',Path:'src/a.ts',IsDir:false}]:[{Name:'src',Path:'src',IsDir:true}])
  })
  assert.equal(urls.length,0)
  await vm.toggleFileDrawer(true)
  assert.equal(urls.length,1)
  await vm.toggleFileDir('src')
  vm.toggleFileDir('src')
  await vm.toggleFileDir('src')
  assert.equal(urls.length,2)
  assert.equal(vm.visibleFileRows[1].depth,1)
  await vm.openFilePreview('src/a.ts',2)
  assert.equal(vm.filePreviewTargetLine,2)
  assert.match(vm.filePreviewLines[1].html,/&lt;/)
  vm.draft.write=true
  vm.quotePreviewLine(2,vm.filePreviewLines[1].raw)
  vm.attachPreviewFileToDraft()
  vm.attachPreviewFileToDraft()
  assert.equal(vm.draft.files.length,1)
  assert.match(vm.draft.text,/src\/a.ts:2 const n/)
  assert.equal(vm.draft.write,false)
  vm.draft.text='a'.repeat(3999)
  vm.draft.write=true
  vm.quotePreviewLine(2,vm.filePreviewLines[1].raw)
  assert.equal(vm.draft.text,'a'.repeat(3999))
  assert.equal(vm.draft.write,true)
  assert.equal(actions.some(a=>a.Action==='send'),false)
})

test('生产模板真实 Vue SSR 展开文件抽屉与目标代码行',async()=>{
  const {vm}=panel(async url=>waveResponse(url.includes('/read?')?
    {Path:'demo.js',Content:'const x = "<unsafe>"',Lines:1,Size:20}:[{Name:'demo.js',Path:'demo.js',IsDir:false}]))
  await vm.toggleFileDrawer(true)
  await vm.openFilePreview('demo.js',1)
  const html=await renderPanel(vm)
  assert.match(html,/class="fileDrawer"/)
  assert.match(html,/codeLine targetLine/)
  assert.doesNotMatch(html,/<unsafe>/)
})

test('项目设置完整保存分组、固定上下文及新建任务之间的依赖',async()=>{
  let saved
  const {vm}=panel(async(_,opt)=>{saved=JSON.parse(opt.body).project;return waveResponse({})})
  vm.openDraftInSettings({id:'p',name:'项目',dir:'D:\\demo',group:'本地',fixedContext:'约束',tasks:[]})
  vm.addSettingsTask()
  vm.addSettingsTask()
  const [a,b]=vm.settingsDraft.tasks
  Object.assign(a,{name:'依赖',command:'echo db'})
  Object.assign(b,{name:'主服务',command:'echo start',dependsOn:[a.id],healthURL:'http://127.0.0.1:8080/health',autoRestart:true,maxRestarts:4})
  await vm.saveProjectSettings()
  assert.equal(saved.group,'本地')
  assert.equal(saved.fixedContext,'约束')
  assert.deepEqual(saved.tasks[1].dependsOn,[saved.tasks[0].id])
  assert.equal(saved.tasks[1].healthURL,b.healthURL)
  assert.equal(saved.tasks[1].maxRestarts,4)
  assert.equal(saved.tasks[1].autoRestart,true)
})

test('双栏日志分别暂停和查找，恢复时只采用最新快照，切换任务清除旧筛选',async()=>{
  const {vm,window,actions}=panel()
  const Tasks={p:[{ID:'dev',Name:'前端',Info:{}},{ID:'api',Name:'后端',Info:{}}]}
  window.receiveDesktop({Tasks})
  vm.inspectProject('p','dev')
  vm.toggleLogSplit()
  const push=(version,log,other)=>window.receiveDesktop({Tasks,Watch:'dev',Watch2:'api',LogSeq:version,Log:log,Log2:other,LogSeq2:version})
  push(2,'first\nERROR A','WARN b\nok')
  vm.mainLog.pause()
  vm.secondLog.find()
  vm.secondLog.level='warn'
  push(5,'latest','WARN B\nINFO ok')
  push(3,'stale','stale')
  assert.equal(vm.logText,'first\nERROR A')
  assert.equal(vm.logText2,'WARN B')
  assert.match(await renderPanel(vm),/有(?:\s*\d+\s*条)?新输出/)
  vm.desktop()
  assert.equal(actions.at(-1).Desktop.LogSeq,5)
  assert.equal(actions.at(-1).Desktop.LogSeq2,5)
  vm.mainLog.latest()
  assert.equal(vm.logText,'latest')
  vm.secondLog.pause()
  vm.selectSecondTask('dev')
  assert.equal(vm.secondLog.paused,false)
  assert.equal(vm.secondLog.level,'all')
  assert.equal(vm.secondLog.text,'')
  assert.equal(actions.at(-1).Desktop.LogSeq2,0)
})

test('日志手动上滚后固定内容，查找支持双向循环并能回到底部',async()=>{
  const {vm}=panel()
  const view=vm.mainLog, scrolled=[]
  const rows=[0,1].map(i=>({dataset:{},scrollIntoView(){scrolled.push(i)},removeAttribute(){delete this.dataset.current}}))
  const box={scrollTop:0,scrollHeight:700,clientHeight:120,querySelectorAll:()=>rows,querySelector:()=>rows.find(r=>r.dataset.current),
    focus(options){this.focusedWithoutScroll=options.preventScroll}}
  view.bindBox(box)
  view.receive('match 1\nmatch 2',10)
  await vue.nextTick()
  box.scrollTop=150
  view.onScroll()
  view.receive('match 1\nmatch 2\nok',11)
  assert.equal(view.paused,true)
  assert.doesNotMatch(view.plain,/ok/)
  box.scrollTop=580
  view.onScroll()
  assert.equal(view.paused,false)
  assert.match(view.plain,/ok/)
  view.query='match'
  view.jump(-1)
  view.jump(1)
  assert.deepEqual(scrolled,[1,0])
  assert.equal(view.cursor,1)
  view.onScroll()
  assert.equal(view.paused,true)
  view.find(false)
  assert.equal(box.focusedWithoutScroll,true)
  assert.equal(view.cursor,0)
  assert.equal(view.paused,false)
  assert.equal(view.filtered,false)
})

test('日志和终端选中文本时保留原文，其他栏仍能更新',async()=>{
  const {vm,window}=panel()
  const panes=[vm.mainLog,vm.shellPane]
  const nodes=panes.map(()=>({}))
  for(const [i,pane] of panes.entries()){
    pane.bindBox({contains:node=>node===nodes[i],querySelector:()=>null})
    pane.receive('原文',1)
  }
  await vue.nextTick()
  const range={anchorNode:nodes[0],focusNode:nodes[0],isCollapsed:false,toString:()=>'原文'}
  window.getSelection=()=>range
  for(const [i,pane] of panes.entries()){
    range.anchorNode=range.focusNode=nodes[i]
    const other=panes[1-i], version=i+2
    pane.receive('追加输出',version)
    other.receive('继续刷新',version)
    assert.equal(pane.selection(),'原文')
    assert.equal(other.selection(),'')
    assert.equal(pane.paused,true)
    assert.equal(pane.plain,i===0?'原文':'继续刷新')
    assert.equal(other.paused,false)
    assert.equal(other.plain,'继续刷新')
    pane.latest()
    assert.equal(pane.plain,'追加输出')
  }
  range.focusNode=nodes[0]
  for(const pane of panes)assert.equal(pane.selection(),'')
  range.isCollapsed=true
  range.focusNode=range.anchorNode
  vm.shellPane.receive('未选中',4)
  assert.equal(vm.shellPane.plain,'未选中')
})

test('项目终端接收增量快照并区分清空、暂停与未更新',async()=>{
  const {vm,window,actions}=panel()
  vm.inspectProject('p','','console')
  const push=(version,Output,ShellRunning=true)=>window.receiveDesktop({Console:'p',ShellSeq:version,Output,ShellRunning})
  push(30,'abc')
  vm.desktop()
  assert.equal(actions.at(-1).Desktop.ShellSeq,30)
  push(30,'')
  push(29,'旧输出',false)
  assert.equal(vm.shellText,'abc')
  assert.equal(vm.shellRunning,true)
  vm.shellPane.pause()
  push(31,'def')
  assert.equal(vm.shellText,'abc')
  vm.shellPane.latest()
  assert.equal(vm.shellText,'def')
  vm.shellPane.find()
  vm.termQuery='not-found'
  assert.match(await renderPanel(vm),/没有匹配的输出/)
  vm.switchSlot(2)
  assert.equal(actions.at(-1).Desktop.ShellSeq,0)
  assert.equal(vm.termQuery,'')
  assert.equal(vm.shellText,'')
  vm.switchSlot(0)
  push(32,'finished',false)
  assert.match(vm.shellText,/finished/)
  push(33,'',false)
  assert.equal(vm.shellText,'')
})

test('终端历史过滤口令和 HTTP 凭证，保留普通命令',()=>{
  const {vm,window,actions}=panel()
  vm.inspectProject('p','','console')
  for(const a of actions) if(a.Desktop)window.receiveDesktop({})
  for(const line of ['echo a','git push -u origin main','curl -u demo:example https://localhost','set PWD_SECRET=sample','set DB_PASS=sample','mysql --password=sample','curl --user=demo:example localhost','set DB_PWD=sample']){
    vm.shellInput.p=line
    vm.submitLine()
    window.receiveDesktop({})
  }
  assert.deepEqual(Array.from(vm.commandRows),['git push -u origin main','echo a'])
})

test('终端历史翻阅保留草稿，搜索回填不执行，跳过敏感命令与多行粘贴',async()=>{
  const {vm,actions,window}=panel()
  vm.inspectProject('p','','console')
  for(const a of actions) if(a.Desktop)window.receiveDesktop({})
  for(const cmd of ['git status','echo sample','set API_KEY=demo','curl -H "Authorization: Bearer demo"']) {
    vm.shellInput.p=cmd
    vm.submitLine()
    window.receiveDesktop({})
  }
  assert.deepEqual(Array.from(vm.commandRows),['echo sample','git status'])
  vm.shellInput.p='草稿'
  const press=(key,isComposing=false)=>vm.shellKeydown({key,isComposing,preventDefault(){}})
  press('ArrowUp',true)
  assert.equal(vm.shellInput.p,'草稿')
  press('ArrowUp')
  assert.equal(vm.shellInput.p,'echo sample')
  press('ArrowDown')
  assert.equal(vm.shellInput.p,'草稿')
  const prevDesktop=actions.filter(a=>a.Action==='desktop').length
  vm.toggleHistory(true)
  vm.historyQuery='STATUS'
  const html=await renderPanel(vm)
  assert.match(html,/class="historyList".*git status/s)
  assert.doesNotMatch(html,/API_KEY|Bearer demo/)
  vm.historyKeydown({key:'Enter',preventDefault(){}})
  assert.equal(vm.shellInput.p,'git status')
  assert.equal(vm.historyOpen,false)
  let blocked=false
  vm.pasteShell({clipboardData:{getData:()=> 'first\nsecond'},preventDefault(){blocked=true}})
  assert.equal(blocked,true)
  assert.equal(actions.filter(a=>a.Action==='desktop').length,prevDesktop)
  vm.switchSlot(1)
  assert.equal(vm.commandRows.length,0)
  vm.switchSlot(0)
  vm.clearHistory()
  assert.equal(vm.commandRows.length,0)
  assert.equal(vm.shellInput.p,'git status')
})

test('终端拒绝输入时恢复原命令，不覆盖后续编辑和其他标签',async()=>{
  const {vm,window,actions}=panel()
  vm.inspectProject('p','','console')
  for(const a of actions) if(a.Desktop)window.receiveDesktop({})
  window.workbenchCommand=async()=>{throw Error('提交失败')}
  vm.shellInput.p='echo old'
  await vm.submitLine()
  assert.equal(vm.shellInput.p,'echo old')
  assert.equal(vm.serviceError,'提交失败')
  const sent=vm.submitLine()
  vm.shellInput.p='echo newer'
  vm.switchSlot(1)
  vm.shellInput[vm.shellKey]='other'
  await sent
  assert.equal(vm.shellInput.p,'echo newer')
  assert.equal(vm.shellInput[vm.shellKey],'other')
})

test('终端按上限持久化，关闭持久化及清空命令会删除存储',()=>{
  const {vm,sandbox,actions}=panel()
  const storage=new Map()
  sandbox.localStorage={
    getItem:key=>storage.get(key),setItem:(key,value)=>storage.set(key,value),removeItem:key=>storage.delete(key),
  }
  vm.inspectProject('p','','console')
  for (const action of actions) if (action.Desktop) sandbox.window.receiveDesktop({})
  vm.globalSettings.terminal.historyLimit=10
  for(let i=0;i<12;i++){
    vm.shellInput.p='echo '+i
    vm.submitLine()
    sandbox.window.receiveDesktop({})
  }
  const history=JSON.parse(storage.get('orvix.shellHistory')).p
  assert.equal(history.length,10)
  assert.equal(history[0],'echo 2')
  vm.globalSettings.terminal.persistHistory=false
  assert.equal(storage.size,0)
  vm.globalSettings.terminal.persistHistory=true
  assert.equal(storage.size,1)
  vm.clearCommands()
  assert.equal(storage.size,0)
})

test('日志脱敏失败保留当前草稿，不建立排查会话关联',async()=>{
  const {vm,window}=panel(async()=>({ok:false,status:500,text:async()=>''}))
  window.receiveDesktop({Tasks:{p:[{ID:'svc',Name:'服务',Info:{}}]}})
  vm.inspectProject('p','svc')
  window.receiveDesktop({Watch:'svc',Log:'token=hidden'})
  vm.draft.text='保留'
  const id=vm.current
  await vm.explainLog(1,'append')
  assert.equal(vm.current,id)
  assert.equal(vm.draft.text,'保留')
  assert.equal(vm.logFixLinks.svc,undefined)
})

test('聊天文件悬停仅显示项目或工作树完整路径',()=>{
  const {vm}=panel()
  vm.create('p')
  vm.projectMeta={p:{Dir:'D:/repo/'}}
  const link={dataset:{projectFile:'src/app.ts'}}
  const event={target:{closest:()=>link}}
  vm.showChatFilePath(event)
  assert.equal(link.title,'D:\\repo\\src\\app.ts')
  vm.active.WorktreeDir='D:/tree'
  vm.showChatFilePath(event)
  assert.equal(link.title,'D:\\tree\\src\\app.ts')
})

test('聊天 HTML 默认隔离预览，右键查看源码，指定行号直接定位源码',async()=>{
  const {vm}=panel(async()=>waveResponse({Path:'demo.html',Content:'<p>演示</p>',Lines:1,Size:13}))
  vm.create('p')
  const event=dataset=>({clientX:2,clientY:3,target:{closest:s=>s.includes('data-local-file')?{dataset}:null}})
  const link=event({projectFile:'演示/demo.html'})
  await vm.onHistoryClick(link)
  assert.equal(vm.htmlDemo.name,'demo.html')
  assert.equal(vm.htmlDemo.url,'/api/chat-demo?session='+vm.active.ID+'&path='+encodeURIComponent('演示/demo.html'))
  assert.equal(vm.filePreviewOpen,false)
  vm.openMessageContextMenu(link)
  await vm.ctxMenu.items.find(i=>i.label==='查看源码').run()
  assert.equal(vm.filePreviewData.Content,'<p>演示</p>')
  vm.htmlDemo=undefined
  await vm.onHistoryClick(event({localFile:'D:/repo/demo.htm',fileLine:'1'}))
  assert.equal(vm.htmlDemo,undefined)
  assert.equal(vm.filePreviewTargetLine,1)
})

test('聊天文件点击预览，右键复制完整路径，程序只在打开时交给宿主',async()=>{
  const calls=[]
  const {vm,sandbox}=panel(async(url,options)=>{
    if(url.startsWith('/api/prompts?'))return waveResponse([])
    calls.push([url,options.body])
    return waveResponse({Path:'D:\\repo\\AGENTS.md',Content:'第一行\n正文',Lines:2,Size:16})
  })
  vm.create('p')
  let copied=''
  sandbox.navigator={clipboard:{writeText:async text=>{copied=text}}}
  sandbox.URLSearchParams=URLSearchParams
  const event=dataset=>({clientX:2,clientY:3,target:{closest:s=>s.includes('data-local-file')?{dataset}:null}})
  const doc=event({projectFile:'AGENTS.md',fileLine:'2'})
  await vm.onHistoryClick(doc)
  assert.equal(vm.filePreviewData.Content,'第一行\n正文')
  assert.equal(vm.filePreviewTargetLine,2)
  assert.match(calls[0][0],/files\/read\?project=p&path=AGENTS.md/)
  vm.openMessageContextMenu(doc)
  await vm.ctxMenu.items.find(i=>i.label==='复制路径').run()
  assert.equal(copied,'D:\\repo\\AGENTS.md')
  const app=event({localFile:'D:/app.exe'})
  vm.openMessageContextMenu(app)
  await vm.ctxMenu.items.find(i=>i.label==='复制路径').run()
  assert.equal(copied,'D:\\app.exe')
  assert.equal(calls.length,2)
  await vm.onHistoryClick(app)
  assert.equal(calls[2][0],'/api/chat/open-local')
  assert.equal(JSON.parse(calls[2][1]).path,copied)
  vm.openMessageContextMenu(app)
  await vm.ctxMenu.items.find(i=>i.label==='在文件资源管理器中打开').run()
  assert.equal(calls[3][0],'/api/chat/reveal-local')
  assert.equal(JSON.parse(calls[3][1]).path,copied)
})

test('聊天文件不存在时显示中文提示',async()=>{
  const {vm,sandbox}=panel(async()=>{throw new Error('statat explorer.exe: The system cannot find the file specified.')})
  sandbox.URLSearchParams=URLSearchParams
  vm.create('p')
  await vm.onHistoryClick({target:{closest:s=>s.includes('data-local-file')?{dataset:{projectFile:'explorer.exe'}}:null}})
  assert.match(vm.toast,/^找不到文件/)
})

test('日志文件链接普通点击定位，修饰键点击仅交给外部编辑器',async()=>{
  const calls=[]
  const {vm}=panel(async(url,options)=>{
    calls.push([url,options.body])
    return waveResponse({Path:'a.ts',Content:'x',Lines:1,Size:1})
  })
  const event={target:{closest:()=>({dataset:{openFile:'a.ts',openLine:'1'}})},preventDefault(){},stopPropagation(){}}
  await vm.onLogClick(event)
  assert.equal(vm.filePreviewTargetLine,1)
  vm.filePreviewOpen=false
  await vm.onLogClick({...event,ctrlKey:true})
  assert.equal(vm.filePreviewOpen,false)
  assert.equal(calls[1][0],'/api/projects/open-file')
  assert.deepEqual(JSON.parse(calls[1][1]),{project:'p',path:'a.ts',line:1})
})

test('Codex 对话区分自动、审核与仅限只读的计划', () => {
  for (const [write, plan] of [[true,false],[false,false],[false,true]]) {
    const {vm, actions} = panel()
    Object.assign(vm.draft, {write,plan,text:'检查项目'})
    vm.send(vm.active)
    const {Request} = actions.at(-1)
    assert.equal(Request.Write, write)
    assert.equal(Request.Review, !write && !plan)
  }
})

// 验证关闭范围和查看改动时传递的文件路径。
test('并行修改提示按会话、轮次和文件独立关闭', () => {
  const {vm, actions, push} = panel()
  const base = {...vm.active, ID:41, SendID:10, SharedFile:'src/a.go'}
  const other = {...base, ID:42}
  push([base, other])
  vm.select(vm.saved[0])
  assert.equal(vm.sharedFileNotice, 'src/a.go')
  vm.dismissSharedFile()
  assert.equal(vm.sharedFileNotice, '')
  vm.select(vm.saved[1])
  assert.equal(vm.sharedFileNotice, 'src/a.go')
  vm.select(vm.saved[0])
  push([{...base, SharedFile:'src/b.go'}, other])
  assert.equal(vm.sharedFileNotice, 'src/b.go')
  vm.dismissSharedFile(true)
  assert.equal(actions.at(-1).Review.Path, 'src/b.go')
  assert.equal(vm.sharedFileNotice, '')
  push([{...base, SharedFile:'SRC/A.go'}, other])
  assert.equal(vm.sharedFileNotice, '')
  push([{...base, SendID:11}, other])
  assert.equal(vm.sharedFileNotice, 'src/a.go')
})

test('并行开发随首次发送选择模式，工作树绑定后续聊不再新建',async()=>{
  const {vm,actions,push}=panel()
  assert.equal(vm.globalSettings.git.developmentMode,'smart')
  const draft = await renderPanel(vm)
  assert.match(draft,/本次会话开发模式/)
  assert.match(draft,/>自动<\/option>/)
  assert.doesNotMatch(draft,/sessionWorktree|class="sessionSubTag">(智能|本地|并行)/)
  vm.chooseDevelopment(vm.active,{target:{value:'parallel'}})
  vm.draft.text='并行处理'
  vm.send(vm.active)
  const cmd=actions.at(-1)
  assert.equal(cmd.Request.DevelopmentMode,'parallel')
  assert.equal(cmd.Request.WorktreeDir,'')
  const tree='D:/trees/one'
  push([{...vm.active,WorktreeDir:tree,SendID:cmd.SendID,Status:'已完成',Messages:[{Label:'Codex',Body:'ok'}],Parallel:{Base:'main',Branch:'feat/test'}}],cmd.SendID)
  const bound = await renderPanel(vm)
  assert.match(bound,/class="treeResult"[^]*?>查看改动<[^]*?>应用并清理</)
  assert.doesNotMatch(bound,/class="worktreeBadge"/)
  assert.match(bound,/class="sessionWorktree"[^>]*独立工作树 · 待应用\s+feat\/test\s+D:\/trees\/one/)
  vm.active.TreeWaiting=true
  const waiting = await renderPanel(vm)
  assert.match(waiting,/class="topCrumb"[^]*?class="treeProgress"[^>]*等待应用到主目录[^]*?>等待应用</)
  assert.doesNotMatch(waiting,/class="treeResult"|>应用并清理</)
  vm.active.TreeWaiting=false
  vm.active.TreeIssue='工作树与主目录存在冲突'
  assert.match(await renderPanel(vm),/工作树与主目录存在冲突/)
  vm.draft.text='继续'
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.WorktreeDir,tree)
  assert.equal(actions.at(-1).Request.DevelopmentMode,'')
  push([{...vm.active,Status:'已完成',Parallel:undefined,WorktreeDir:'',TreeIssue:'',TreeApplied:true,SendID:actions.at(-1).SendID}],actions.at(-1).SendID)
  assert.doesNotMatch(await renderPanel(vm),/class="treeResult"|已应用到主目录/)
})

test('工作树直接应用只提交一次，查看改动直接进入审查',async()=>{
  const requests=[]
  const {vm,actions,push}=panel(async(path,options)=>{
    requests.push([path,JSON.parse(options.body)])
    return {ok:true,text:async()=>JSON.stringify({Files:3})}
  })
  push([{...vm.active,WorktreeDir:'D:/tree',SendID:1,Status:'已完成',Parallel:{Base:'main',Branch:'feat/test'}}])
  await Promise.all([vm.finishTree(vm.active),vm.finishTree(vm.active)])
  assert.equal(requests.length,1)
  assert.equal(requests[0][0],'/api/command')
  assert.equal(requests[0][1].Action,'applyTree')
  assert.equal(requests[0][1].Request.WorktreeDir,'D:/tree')
  assert.equal(vm.treePreview,undefined)
  assert.match(vm.toast,/已应用 3 个文件/)
  await vm.reviewTree(vm.active)
  assert.equal(requests.length,1)
  assert.ok(actions.some(a=>a.Action==='review'))
})

test('工作树切换隔离同一项目的终端输入和文件树',async()=>{
  const calls=[]
  const {vm}=panel(async path=>{calls.push(path);return {ok:true,text:async()=>'[]'}})
  vm.shellInput[vm.shellKey]='local'
  vm.bindTree(vm.active,'D:/trees/demo')
  assert.equal(vm.shellInput[vm.shellKey],undefined)
  await vm.loadFileDir()
  assert.ok(calls.some(p=>p.includes('worktreeDir=D%3A%2Ftrees%2Fdemo')))
  vm.chooseDevelopment(vm.active,{target:{value:'local'}})
  assert.equal(vm.shellInput[vm.shellKey],'local')
})

test('Codex 默认完全访问可用于新建普通项目会话', () => {
  const {vm, actions} = panel()
  vm.draft.text = 'existing draft'
  vm.pickPermission('full')
  vm.newSession('p')
  vm.draft.text = '检查修改'
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.Permission, 'full')
})

test('Worktree 会话默认审核，发送与追加均保留工作目录', async () => {
  const {vm, actions, push} = panel()
  vm.globalSettings.agent.defaultWrite = true
  vm.globalSettings.agent.defaultFull = true
  vm.review = {Session:vm.current, Project:'p', Mode:'work'}
  const Path = 'D:\\trees\\demo\\'
  vm.createWorktreeSession({Path, Branch:'feature/demo'})
  assert.equal(vm.active.WorktreeDir, Path)
  assert.equal(vm.active.Title, 'Worktree · feature/demo')
  assert.equal(vm.worktreeLabel(Path), 'demo')
  assert.equal(vm.draft.write, false)
  vm.draft.text = '检查修改'
  vm.send(vm.active)
  const cmd = actions.at(-1)
  assert.equal(cmd.Action, 'send')
  assert.equal(cmd.Request.WorktreeDir, Path)
  assert.equal(cmd.Request.Write, false)
  push([{...vm.active, Status:'进行中', SendID:cmd.SendID}], cmd.SendID)
  await vue.nextTick()
  vm.draft.text = '继续检查'
  await vm.enqueueFollow(vm.active)
  assert.equal(actions.at(-1).Action, 'enqueueFollow')
  assert.equal(actions.at(-1).Request.WorktreeDir, Path)
})

test('待审批只在会话上提示，侧栏不保留任务中心入口', async () => {
  const {vm,push} = panel()
  push([{...vm.active,Status:'进行中'}])
  push([{...vm.active,Status:'待确认',Title:'检查依赖'}])
  const html = await renderPanel(vm)
  assert.doesNotMatch(html,/approvalBanner|toastBubble/)
  assert.match(html,/待审批/)
  const tools = html.match(/class="sideTools"([\s\S]*?)<\/div>/)[1]
  assert.equal(tools.match(/<button/g).length, 2)
  assert.match(tools,/搜索历史对话.*收起侧边栏/s)
  assert.match(html,/class="sideQuickNav".*新建对话.*服务总览/s)
  assert.doesNotMatch(html,/任务中心|taskCenterModal/)
  vm.filterMenuOpen = true
  const menus = await renderPanel(vm)
  const footer = html.split('class="sideFooter"')[1].split('class="sideResize"')[0]
  assert.doesNotMatch(footer,/connDot|sideUsage|sideQuota|sideRunning/)
  assert.match(footer,/aria-label="Agent 管理".*aria-label="设置"/s)
  assert.match(footer,/>\s*Agent 管理\s*</)
  assert.match(footer,/>\s*设置\s*</)
  assert.doesNotMatch(footer,/>\s*(用量中心|已连接)\s*</)
  assert.doesNotMatch(footer,/更多工具|并发上限|同步全部项目脚本|切换[浅深]色主题/)
  assert.doesNotMatch(html,/>\s*本地引擎\s*</)
  assert.match(menus,/filterPopover.*已归档/s)
  assert.doesNotMatch(menus,/headerMore|更多会话与项目操作|title="更多操作"/)
  assert.doesNotMatch(tools,/badgeDot err|待审批/)
})

test('续聊立即反馈，排队和启动期间不计时，协议就绪后按后端时间计时',async()=>{
  const {vm,actions,push}=panel()
  const s={...vm.active,Status:'已完成',Started:Date.now()-60000,Messages:[{Label:'Codex',Body:'上轮'}]}
  push([s])
  vm.draft.text='继续'
  vm.send(vm.active)
  const SendID=actions.at(-1).SendID
  assert.equal(vm.liveStatus,'发送中')
  assert.equal(vm.timeline.started,0)
  assert.doesNotMatch(await renderPanel(vm),/class="replyTime live"/)
  const running={...s,SendID,Started:0,Status:'进行中',Progress:'Codex · 正在启动'}
  push([{...running,Status:'等待中'}],SendID)
  assert.equal(vm.liveStatus,'排队中')
  push([{...running,Progress:'Codex · 回答'}],SendID)
  assert.equal(vm.liveStatus,'正在准备')
  push([running],SendID)
  assert.doesNotMatch(await renderPanel(vm),/class="replyTime live"/)
  const start=Date.now()
  push([{...running,Started:start,Progress:'Codex · 正在工作中'}],SendID)
  assert.equal(vm.timeline.started,start)
  assert.match(await renderPanel(vm),/class="replyStatus"[^>]*>等待模型响应<\/span>\s*<small class="replyTime live"[^>]*>\d+:\d\d<\/small>/)
})

test('回复标题区分启动、模型等待和工具结束，确认与停止优先',()=>{
  for (const Lead of ['Codex','Antigravity']) {
    const {vm,push}=panel()
    const s={...vm.active,Lead,Status:'进行中',Messages:[{Label:Lead,Body:'上轮回复'}]}
    push([{...s,Progress:Lead+' · 正在启动'}])
    assert.equal(vm.liveStatus,'正在启动 '+Lead)
    for (const stage of ['回答','正在工作中']) {
      push([{...s,Started:Date.now(),Progress:Lead+' · '+stage}])
      assert.equal(vm.liveStatus,'等待模型响应')
      push([{...s,Started:Date.now(),Progress:Lead+' · '+stage,Activities:[{ID:'cmd',Kind:'command',Title:'git status',Status:'done'}]}])
      assert.equal(vm.liveStatus,'等待模型响应')
    }
    push([{...s,Partial:'正文',Approval:'允许操作？'}])
    assert.equal(vm.liveStatus,'待确认')
    push([{...s,Partial:'正文',Progress:'正在停止'}])
    assert.equal(vm.liveStatus,'正在停止')
  }
})

test('运行状态跟随工具、进展、等待用户和收尾，折叠步骤不影响提示',()=>{
  const {vm,push}=panel()
  const s={...vm.active,Status:'进行中',Started:Date.now(),Partial:'已输出部分内容'}
  for (const [Kind,label] of Object.entries({command:'正在执行命令',read:'正在读取文件',image:'正在查看图片',edit:'正在修改文件',search:'正在搜索',tool:'正在调用工具',commentary:'正在更新进展'})) {
    push([{...s,Activities:[{ID:'a',Kind,Status:'running',Title:'操作'}]}])
    vm.liveExpanded=false
    assert.equal(vm.liveStatus,label)
    assert.equal(vm.liveTrack,'running')
  }
  push([{...s,AwaitingInput:true}])
  assert.equal(vm.liveStatus,'待回答')
  assert.equal(vm.liveTrack,'waiting')
  push([{...s,Finish:{At:Date.now(),Millis:1200}}])
  assert.equal(vm.liveStatus,'正在整理结果')
  push([{...s,Status:'已完成'}])
  assert.equal(vm.liveStatus,'')
  assert.equal(vm.liveTrack,'')
})

test('流式回复标题保留计时，步骤直接显示在下方',async()=>{
  const {vm,push}=panel()
  const s={...vm.active,Status:'进行中',Started:Date.now(),Messages:[{Label:'权限审批',Body:'已允许一次'}],
    Activities:[{ID:'1',Kind:'read',Status:'done',Title:'读取'},{ID:'2',Kind:'stage',Status:'running',Title:'模型推理处理'}]}
  push([s])
  assert.equal(vm.liveStatus,'正在推理')
  push([{...s,Partial:'流式正文',Progress:'模型推理中',Actual:'Codex · gpt 6.3 Astra medium'}])
  const html=await renderPanel(vm)
  assert.match(html,/class="replyStatus"[^>]*>正在生成回复<\/span>/)
  assert.match(html,/replyTime live.*replyToggle.*aria-expanded="true".*<div class="workProcess">.*workSteps.*流式正文/s)
  vm.liveExpanded=false
  push([{...s,Partial:'继续输出'}])
  const folded=await renderPanel(vm)
  assert.match(folded,/replyTime live.*aria-expanded="false".*展开执行过程.*继续输出/s)
  assert.doesNotMatch(folded,/workProcess|workSteps/)
  vm.liveExpanded=true
  assert.match(await renderPanel(vm),/收起执行过程.*workSteps/s)
  vm.liveExpanded=false
  push([{...s,Started:s.Started+1000}])
  assert.equal(vm.liveExpanded,true)
  assert.doesNotMatch(html,/typingRow|模型推理处理|approvalHistory|<summary>执行过程|class="softTag" title="Codex · gpt 6.3 Astra medium"/)
  push([{...s,Status:'已完成',Activities:[],Messages:[...s.Messages,{Label:'Codex',Millis:12000,Body:'完成正文',Activities:s.Activities.slice(0,1)}]}])
  const done=await renderPanel(vm)
  assert.match(done,/replyTime.*replyToggle.*完成正文.*replyTools.*msgHoverBar/s)
  assert.doesNotMatch(done,/approvalHistory/)
  assert.doesNotMatch(done,/workProcess|workSteps/)
  vm.toggleProcess(1)
  assert.match(await renderPanel(vm),/workProcess.*workSteps.*完成正文/s)
  vm.toggleReplyDetails(1)
  const expanded=await renderPanel(vm)
  assert.match(expanded,/replyToggle.*aria-expanded="true".*已允许一次.*workSteps.*完成正文/s)
  assert.doesNotMatch(expanded,/权限审批 ·/)
  vm.toggleReplyDetails(1)
  assert.doesNotMatch(await renderPanel(vm),/approvalHistory/)
})

test('长提问默认收起，按字符和行数限制预览并独立展开',async()=>{
  const {vm,push}=panel()
  const limit='字'.repeat(299)+'😀'
  push([{...vm.active,Messages:[limit,limit+'末尾','行\n'.repeat(8)+'第九行'].map(Body=>({User:true,Label:'你',Body}))}])
  const folded=await renderPanel(vm)
  assert.equal(folded.match(/class="promptToggle"/g)?.length,2)
  assert.ok(folded.includes(limit+'…'))
  assert.doesNotMatch(folded,/class="userText">[^<]*(末尾|第九行)/)
  vm.togglePrompt(1)
  const open=await renderPanel(vm)
  assert.ok(open.includes(limit+'末尾'))
  assert.match(open,/promptToggle" aria-expanded="true">收起/)
  assert.doesNotMatch(open,/class="userText">[^<]*第九行/)
  vm.togglePrompt(1)
  assert.ok((await renderPanel(vm)).includes(limit+'…'))
  assert.equal(vm.active.Messages[1].Body,limit+'末尾')
})

test('用户附件常显且双方操作栏位于正文下方，空回复详情无箭头',async()=>{
  const {vm,push}=panel()
  push([{...vm.active,Messages:[
    {User:true,Label:'你 · 附图 1 张 · 附件 src/a.ts、b.txt · Fast 请求',ImageIDs:['abc'],Body:'用户正文'},
    {Label:'Codex',Body:'回复正文',Millis:1200,Context:true}
  ]}])
  const html=await renderPanel(vm)
  assert.match(html,/sentImages.*attachThumb.*userBubble.*sentFiles.*src\/a.ts、b.txt.*用户正文.*userTools.*msgHoverBar.*Fast 请求.*编辑重发.*回复正文.*replyTools.*引用.*从此处分支/s)
  assert.equal(html.split('src/a.ts、b.txt').length,2)
  assert.doesNotMatch(html,/replyToggle/)
})

test('连续审批默认隐藏并保留原始消息定位', async () => {
  const {vm,push} = panel()
  const a={Label:'权限审批',Body:'已允许一次 · 命令'}
  push([{...vm.active,Messages:[a,{...a,Body:'已拒绝 · 修改'},{Label:'Codex',Body:'回复'},a]}])
  assert.equal(vm.visibleMessages.length,1)
  assert.doesNotMatch(await renderPanel(vm),/approvalHistory/)
  vm.messageQuery='拒绝'
  vm.highlightJump=1
  assert.match(await renderPanel(vm),/<div class="approvalHistory"[^>]*>[\s\S]*?data-message="1"/)
})

test('Escape 优先关闭文件预览', () => {
  const {vm} = panel()
  vm.filePreviewOpen = vm.globalSettingsOpen = true
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.filePreviewOpen, false)
  assert.equal(vm.globalSettingsOpen, true)
})

test('五个生产片段完整展开并通过真实 Vue SSR 渲染', async () => {
  const {vm} = panel()
  const template = require('./template.cjs')
  const full = template()
  for (const name of ['composer','agent_hub','settings_modal','file_drawer','review_overlay']) {
    assert.ok(full.includes(template(name+'.html')), name)
  }
  assert.doesNotMatch(full,/<!--\s*(include:|shared-composer)/)
  vm.agentHubOpen = vm.globalSettingsOpen = vm.fileDrawerOpen = true
  vm.review = {Session:vm.current,Project:'p',Mode:'work',Git:{Branch:'main',Branches:[]}}
  vm.active.WorktreeDir = 'D:/trees/demo'
  // 切换工作树会同步清空上个目录的状态。
  vm.gitQuickStatus = {IsRepo:true,Branch:'main',Dirty:1,Staged:0,Upstream:'origin/main',Ahead:2,Behind:1}
  const html = await renderPanel(vm)
  assert.doesNotMatch(html.split('class="modalCard reviewModal"')[0], /<button[^>]*topBranchPill/)
  assert.match(html, /class="modalHead reviewHead"[^]*?topBranchPill[^]*?关闭 Git 弹窗/)
  assert.match(html, /class="topRightActs"[^]*?项目文件[^]*?切换输出面板[^]*?gitToggle[^]*?badgeDot warn[^]*?<\/header>/)
  assert.doesNotMatch(html, /terminalToggle/)
  for (const text of ['消息输入框','Agent 管理','全局设置','fileDrawer','变更与 Git 工作流','badgeDot warn','sessionWorktree','origin/main · 领先 2 · 落后 1']) {
    assert.ok(html.includes(text), text)
  }
})

test('快捷提示点击发送和回车都执行高亮项',()=>{
 for(const click of [true,false]){
  const {vm}=panel()
  vm.draft.text='/des'
  if(click)vm.send(vm.active)
  else vm.keydown({key:'Enter',preventDefault(){}})
  assert.match(vm.draft.text,/项目结构/)
  assert.equal(vm.draft.plan,true)
 }
})

test('图片与文本共享 100 个名额，超限和解码失败保留原草稿',async()=>{
  const {vm,window,sandbox}=panel()
  window.receiveWorkspace({State:{Projects:[{ID:'p',Name:'项目'}]},Models:[{Model:'m',InputModalities:['image']}],Chats:[{...vm.active}]})
  Object.assign(vm.draft,{model:'m',files:['a.txt']})
  Object.assign(sandbox,{TextEncoder,createImageBitmap:async file=>{
    if(!file.size)throw Error()
    return {width:1,height:1,close(){}}
  },FileReader:class {readAsDataURL(){this.result='data:image/png;base64,AAAA';this.onload()}}})
  const file={type:'image/png',size:3}
  assert.equal(await vm.attachFiles([file,{...file,size:0}]),false)
  assert.equal(vm.draft.images.length,0)
  assert.match(vm.notice,/解码/)
  assert.equal(await vm.attachFiles(Array(99).fill(file)),true)
  assert.equal(await vm.attach(file),false)
  assert.equal(vm.draft.images.length,99)
  assert.match(vm.notice,/100/)
  assert.equal(vm.draft.loading,false)
})

test('运行中图片支持引导、排队和移回，确认只移除已发图片',async()=>{
 for(const steer of [true,false]){
  const pic='data:image/png;base64,abc'
  const {vm,window,sandbox,actions}=panel(async()=>({ok:true,blob:async()=>({})}))
  Object.assign(sandbox,{TextEncoder,createImageBitmap:async()=>({width:1,height:1,close(){}}),
   FileReader:class {readAsDataURL(){this.result=pic;this.onload()}}})
  const s={...vm.active,Status:'进行中',SendID:8,CanSteer:steer}
  const packet={State:{Projects:[{ID:'p',Name:'项目'}]},Models:[{Model:'m',InputModalities:['image']}]}
  window.receiveWorkspace({...packet,Chats:[s]})
  Object.assign(vm.draft,{model:'m',text:'看图'})
  await vm.attachFiles([{type:'image/png',size:3}])
  assert.equal(vm.draft.image,pic)
  vm.keydown({key:'Enter',ctrlKey:steer,preventDefault(){}})
  const cmd=actions.at(-1)
  assert.equal(cmd.Action,steer?'steer':'enqueueFollow')
  assert.equal(cmd.Request.ImageURLs[0],pic)
  assert.equal(vm.draft.image,pic)
  vm.draft.images.push('new')
  const ack=steer?{SteerID:cmd.FollowID}:{Follows:[{ID:cmd.FollowID,Prompt:'看图',ImageIDs:['abc']}]}
  window.receiveWorkspace({...packet,Chats:[{...s,...ack}]})
  assert.equal(vm.draft.image,'new')
  if(!steer){
   vm.draft.images=[]
   await vm.removeFollow(s.ID,true)
   assert.equal(vm.draft.image,pic)
   assert.equal(actions.at(-1).Action,'cancelFollow')
  }
 }
})

test('下一句建议仅填入当前空草稿，Esc 忽略且不自动发送',()=>{
 const {vm,push,actions}=panel()
 const base={...vm.active,Lead:'Codex',Status:'已完成',Suggestion:'能补上边界测试吗？',SendID:8}
 push([base])
 assert.equal(vm.promptSuggestion,'')
 vm.globalSettings.agent.promptSuggestions=true
 assert.equal(vm.promptSuggestion,base.Suggestion)
 const key={key:'Tab',preventDefault(){assert.fail('应放行')}}
 vm.keydown({...key,isComposing:true})
 vm.keydown({...key,shiftKey:true})
 vm.draft.files.push('a.go')
 assert.equal(vm.promptSuggestion,'')
 vm.draft.files=[]
 vm.draft.text='草稿'
 vm.keydown(key)
 assert.equal(vm.draft.text,'草稿')
 vm.draft.text=''
 const count=actions.length
 vm.keydown({key:'Tab',preventDefault(){}})
 assert.equal(vm.draft.text,base.Suggestion)
 assert.equal(actions.length,count)
 vm.draft.text=''
 assert.equal(vm.promptSuggestion,'')
 push([{...base,SendID:9}])
 vm.keydown({key:'Escape',preventDefault(){}})
 assert.equal(vm.promptSuggestion,'')
 assert.equal(vm.draft.text,'')
 push([{...base,SendID:10,Lead:'Claude Code'}])
 vm.keydown({key:'ArrowRight',preventDefault(){}})
 assert.equal(vm.draft.text,base.Suggestion)
 vm.draft.text=''
 for(const state of [{Status:'进行中'},{Lead:'API'},{Lead:'Antigravity'},{ParentID:42},{Approval:'确认'}]){
  push([{...base,SendID:11,...state}])
  assert.equal(vm.promptSuggestion,'')
 }
})

test('Tab 忽略旧会话追问，不覆盖草稿或拦截输入法',()=>{
 const {vm,push,actions}=panel()
 const NextPrompt='如何验证标题更新？'
 push([{...vm.active,Status:'已完成',NextPrompt,SendID:8}])
 const key={key:'Tab',preventDefault(){assert.fail('应放行')}}
 vm.keydown({...key,isComposing:true})
 vm.keydown({...key,shiftKey:true})
 const count=actions.length
 vm.keydown(key)
 assert.equal(vm.draft.text,'')
 assert.equal(actions.length,count)
 vm.draft.text='自己的草稿'
 vm.keydown(key)
 assert.equal(vm.draft.text,'自己的草稿')
 vm.draft.text=''
 push([{...vm.active,Status:'进行中'}])
 vm.keydown(key)
})

test('进行中回车携带文件只追加一次，输入法确认不入队',()=>{
 const {vm,push,actions}=panel()
 push([{...vm.active,Status:'进行中',SendID:8}])
 vm.draft.text='继续检查'
 const key={key:'Enter',preventDefault(){}}
 vm.keydown({...key,shiftKey:true,preventDefault(){assert.fail('Shift + 回车应换行')}})
 vm.keydown({...key,ctrlKey:true})
 assert.equal(vm.draft.text,'继续检查')
 assert.equal(actions.some(a=>a.Action==='enqueueFollow'),false)
 vm.keydown({...key,isComposing:true})
 vm.draft.files=['a.go']
 assert.equal(vm.followBlock,'')
 vm.keydown(key)
 const cmd=actions.find(a=>a.Action==='enqueueFollow')
 assert.equal(cmd.Request.AttachedFiles[0],'a.go')
 vm.keydown(key)
 vm.keydown(key)
 assert.equal(actions.filter(a=>a.Action==='enqueueFollow').length,1)
})

test('历史对话只匹配已保存的标题，支持多词和回车打开归档对话', () => {
  const {vm, push} = panel()
  vm.togglePalette()
  assert.equal(vm.hits.length, 0)
  const chat = {...vm.active, ID:42, Title:'修复 Portal 登录', Lead:'Codex', Status:'已归档'}
  push([chat])
  assert.equal(vm.hits.length, 1)
  for (const term of ['项目', 'Codex', '已归档', '全局设置中心']) {
    vm.search = term
    assert.equal(vm.hits.length, 0)
  }
  vm.search = '登录 portal'
  assert.equal(vm.hits[0].label, chat.Title)
  vm.paletteKey({key:'Enter', preventDefault(){}})
  assert.equal(vm.current, 42)
  assert.equal(vm.filter, '已归档')
  assert.equal(vm.palette, false)
})

// 验证键盘高亮与读屏指向同一条历史记录。
test('历史搜索方向键同步当前选项和搜索框指向', async () => {
  const {vm,push}=panel()
  push([1,2].map(ID=>({...vm.active,ID,Title:'历史记录'+ID})))
  vm.togglePalette()
  vm.paletteKey({key:'ArrowDown',preventDefault(){}})
  assert.equal(vm.pick,1)
  const html=await renderPanel(vm)
  const id='historyHit-'+vm.hits[1].id
  assert.ok(html.includes('aria-activedescendant="'+id+'"'))
  assert.ok(html.includes('id="'+id+'" role="option" aria-selected="true"'))
  const paletteHtml = html.split('class="paletteCard"')[1].split('</section>')[0]
  assert.match(paletteHtml, /class="iconBtn sm"[^>]*aria-label="关闭历史搜索"[^>]*title="关闭 \(Esc\)"/)
  assert.equal((paletteHtml.match(/>Esc</g) || []).length, 1)
})

test('历史对话高亮重复和重叠关键词，保留大小写并转义标题', async () => {
  const {vm, push} = panel()
  push([{...vm.active, ID:42, Title:'<b> Portal portal 登录'}])
  vm.togglePalette()
  vm.search = 'port tal 登录'
  const html = (await renderPanel(vm)).split('class="paletteLabel"')[1].split('</span>')[0]
  assert.match(html, /&lt;b&gt;.*<mark>Portal<\/mark>.*<mark>portal<\/mark>.*<mark>登录<\/mark>/s)
  vm.search = ' '
  assert.equal(vm.hits[0].parts[0].match, false)
})

test('历史对话最多显示 50 条，仍能检索后面的标题', () => {
  const {vm, push} = panel()
  push(Array.from({length:55}, (_, i) => ({...vm.active, ID:i+1, Title:'记录'+i})))
  assert.equal(vm.hits.length, 50)
  vm.search = '记录54'
  assert.equal(vm.hits.length, 1)
  assert.equal(vm.hits[0].label, '记录54')
})

test('发送失败保留原附件，成功后仅移除本轮文件',()=>{
  for (const failed of [true,false]) {
    const {vm,push,actions}=panel()
    vm.draft.files=['a.go']
    vm.draft.text='检查文件'
    vm.send(vm.active)
    const SendID=actions.at(-1).SendID
    assert.ok(SendID)
    vm.draft.files.push('b.go')
    vm.draft.text='下一条'
    push([{...vm.active,SendID,Status:failed?'失败':'进行中'}],SendID)
    assert.deepEqual([...vm.draft.files],failed?['a.go','b.go']:['b.go'])
    assert.equal(vm.draft.text,'下一条')
  }
})

test('仅有附件的草稿关闭前需要确认',()=>{
  const {vm}=panel()
  vm.draft.files=['a.go']
  const id=vm.active.ID
  vm.closeDraft(vm.active)
  assert.equal(vm.deleting,id)
  assert.deepEqual([...vm.draft.files],['a.go'])
})

test('使用快捷提示保留已有正文，斜杠候选只替换命令',()=>{
  const {vm}=panel()
  vm.draft.text='使用现有接口'
  vm.usePrompt('生成测试')
  assert.equal(vm.draft.text,'使用现有接口\n生成测试')
  vm.draft.text='/提示1'
  vm.usePrompt('生成测试')
  assert.equal(vm.draft.text,'生成测试')
})

test('文件候选只接受当前会话和当前查询的回包',()=>{
  const {vm,window}=panel()
  const id=vm.active.ID
  vm.draft.text='查看 @src'
  const reply=(Selected,MentionQuery)=>window.receiveWorkspace({
    Chats:[],State:{Projects:[{ID:'p',Name:'项目'}]},Selected,MentionQuery,
    MentionProject:'p',MentionFiles:['src/main.go']
  })
  reply(id,'old')
  assert.equal(vm.paths,null)
  reply(id+1,'src')
  assert.equal(vm.paths,null)
  reply(id,'src')
  assert.deepEqual([...vm.paths],['src/main.go'])
  vm.draft.text='@.\\src\\ma'
  reply(id,'.\\src\\ma')
  assert.ok(vm.options.includes('src/main.go'))
})

test('斜杠 clear 隔离历史和附件，保留当前模型与账号，支持独立对话',()=>{
  for (const Project of ['p', ':chat']) {
    const {vm,actions,push}=panel()
    const s={...vm.active,ID:51,Project,Lead:'Claude Code',ClaudeProfile:'work',Messages:[{Body:'历史',Context:true}]}
    push([s])
    vm.select(s)
    Object.assign(vm.draft,{text:'/cle',claude:'sonnet',files:['a.go'],write:true})
    const enter=()=>vm.keydown({key:'Enter',preventDefault(){}})
    enter()
    assert.equal(vm.draft.text,'/clear')
    assert.equal(vm.current,s.ID)
    enter()
    assert.notEqual(vm.current,s.ID)
    assert.equal(vm.active.Project,Project)
    assert.equal(vm.active.Lead,s.Lead)
    assert.equal(vm.active.ClaudeProfile,'work')
    assert.equal(vm.draft.claude,'sonnet')
    assert.equal(vm.active.Messages.length,0)
    assert.equal(vm.draft.files.length,0)
    assert.equal(vm.draft.write,false)
    assert.equal(vm.draft.text,'')
    assert.equal(vm.saved.find(item=>item.ID===s.ID).Messages[0].Body,'历史')
    assert.ok(!actions.some(a=>['send','delete','stop'].includes(a.Action)))
  }
})

test('斜杠 clear 不复用原会话管理的临时工作树',()=>{
  const {vm}=panel()
  Object.assign(vm.active,{WorktreeDir:'temp-tree',Parallel:{Auto:true}})
  vm.choose('/clear')
  assert.equal(vm.active.WorktreeDir,'')
  assert.equal(vm.active.DevelopmentMode,'parallel')
})

test('斜杠帮助列出可用操作，模型选择与刷新分开，状态直达额度',()=>{
  const {vm,actions}=panel()
  vm.choose('/help')
  for (const name of ['/clear','/resume','/model','/permissions','/status','/settings','/fork','/agents','/search','/rename','/shortcuts']) {
    assert.ok(vm.options.includes(name),name)
  }
  vm.draft.text='/model'
  vm.send(vm.active)
  assert.equal(vm.agentPopover,true)
  vm.agentPopover=false
  vm.draft.text='/models'
  vm.send(vm.active)
  assert.equal(actions.at(-1).Action,'models')
  vm.choose('/resume')
  assert.equal(vm.palette,true)
  vm.togglePalette()
  vm.choose('/status')
  assert.equal(vm.dashboard,true)
  assert.equal(vm.usageTab,'账号额度')
  assert.ok(!actions.some(a=>a.Action==='send'))
})

test('停止任务的模糊命令先补全，再确认停止',()=>{
  const {vm,actions,push}=panel()
  push([{...vm.active,Status:'进行中',SendID:8}])
  vm.draft.text='/sto'
  const enter=()=>vm.keydown({key:'Enter',preventDefault(){}})
  enter()
  assert.equal(vm.draft.text,'/stop')
  assert.equal(actions.filter(a=>a.Action==='stop').length,0)
  enter()
  assert.equal(actions.filter(a=>a.Action==='stop').length,1)
})

test('顶栏切换终端与日志保留会话草稿，重复点击收起',()=>{
  const {vm}=panel()
  vm.draft.text='继续开发'
  vm.togglePanel(true)
  assert.ok(vm.dock && vm.consoleOpen)
  vm.togglePanel(false)
  assert.ok(vm.dock && !vm.consoleOpen)
  vm.togglePanel(false)
  assert.equal(vm.dock,false)
  assert.equal(vm.draft.text,'继续开发')
})

test('顶栏合并输出按钮记忆上次模式并保留错误红点',async()=>{
  const storage=new Map([['orvix.dockMode','terminal']])
  const mockStorage={getItem:k=>storage.get(k)??null,setItem:(k,v)=>storage.set(k,v)}
  let vm
  const window={document:mockDialog(()=>true),workbenchCommand:async()=>{}}
  const runtime={...vue,createApp:({setup})=>({mount(){vm=vue.proxyRefs(setup())}})}
  moduleScript('./panel.ts').runInNewContext({window,localStorage:mockStorage,module:{exports:{}},render(){},require:()=>runtime})
  window.receiveWorkspace({
    Chats:[],ProcessedSend:0,
    State:{Projects:[{ID:'p',Name:'项目'}],Select:''},
    Models:[],Notice:'',ModelError:'',Selected:0,
  })
  window.receiveDesktop({Tasks:{p:[{ID:'t1',Name:'服务',HasError:true,Info:{}}]}})
  assert.equal(vm.dockMode,'terminal')
  assert.equal(vm.dock,false)
  let html=await renderPanel(vm)
  assert.match(html,/aria-label="切换输出面板"/)
  assert.doesNotMatch(html,/terminalToggle/)
  assert.match(html,/aria-label="切换输出面板"[^>]*>[^]*?class="errDot"/)
  vm.toggleDock()
  assert.equal(vm.dock,true)
  assert.equal(vm.dockMode,'terminal')
  html=await renderPanel(vm)
  assert.match(html,/class="topBtn active"[^>]*aria-label="切换输出面板"[^>]*>[^]*?class="errDot"/)
  vm.dockMode='split-term'
  await vue.nextTick()
  assert.equal(storage.get('orvix.dockMode'),'split-term')
  html=await renderPanel(vm)
  assert.doesNotMatch(html,/aria-label="切换输出面板"[^>]*>[^]*?class="errDot"/)
  vm.toggleDock()
  assert.equal(vm.dock,false)
  vm.toggleDock()
  assert.equal(vm.dock,true)
  assert.equal(vm.dockMode,'split-term')
  vm.dockMode='log'
  await vue.nextTick()
  assert.equal(storage.get('orvix.dockMode'),'log')
})

test('实例管理保留开发分支的三方协作，提交两侧账号绑定', async () => {
  const {vm,window,actions}=panel()
  const Configs=[{Name:'Blue',Model:'demo',Home:'D:/test',Limit:1},{Claude:true,Name:'Review',Model:'sonnet',Home:'D:/mock'}]
  const packet={InstanceReady:true,State:{Projects:[{ID:'p',Name:'Project'}]},Configs,Chats:[],Models:[],Notice:'',ModelError:''}
  window.receiveWorkspace(packet)
  vm.create('p')
  vm.draft.text='@Claude Code @Antigravity check'
  vm.send(vm.active)
  const send=actions.findLast(x=>x.Action==='send')
  assert.equal(send.Request.Profile,'Blue')
  assert.equal(send.Request.ClaudeProfile,'Review')
  assert.equal(send.Request.Second,'Antigravity')
  const row={...vm.active,SendID:send.SendID,Status:'等待中',InstanceTokens:{Codex:55}}
  window.receiveWorkspace({...packet,Chats:[row],ProcessedSend:send.SendID})
  vm.openAgentHub()
  const html=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
  assert.match(html,/账号名称 · Blue[\s\S]*detailHomeLine[\s\S]*配置目录[\s\S]*D:\/test[\s\S]*可用模型/)
  assert.doesNotMatch(html,/CODEX_HOME|已有配置目录的绝对路径|accountConfigPanel|accountConfigCard|configAdvanced|<details[^>]*open|<dialog|用此账号新建会话/)
})

test('编辑另一实例不覆盖会话模型列表，禁用后阻止错误发送',async()=>{
  const {vm,window,actions}=panel()
  const Configs=[{Name:'Blue',Home:'D:/A'},{Name:'Green',Home:'D:/B'}]
  const Catalogs={Blue:{Models:[{Model:'a'}]},Green:{Models:[{Model:'b'}]}}
  const packet={InstanceReady:true,State:{Projects:[{ID:'p',Name:'Project'}]},Configs,Chats:[],Models:[],Catalogs}
  window.receiveWorkspace(packet)
  vm.create('p')
  await vue.nextTick()
  vm.openAgentHub()
  vm.rename={id:'Green',label:'备用'}
  vm.renameAccount(vm.codexAccounts[1])
  assert.equal(actions.find(a=>a.Action==='saveProfile').Config.Label,'备用')
  window.receiveWorkspace(packet)
  assert.equal(vm.instances.catalogs.Green.Models[0].Model,'b')
  assert.equal(vm.models[0].Model,'a')
  vm.instances.choose('Green',false)
  await vue.nextTick()
  assert.equal(vm.models[0].Model,'b')
  window.receiveWorkspace({...packet,Configs:Configs.slice(0,1)})
  vm.draft.text='mock'
  vm.send(vm.active)
  assert.ok(!actions.some(x=>x.Action==='send'))
})

test('交互问题支持多题选项与自由输入，切换编号清空旧答案',async()=>{
 const {vm,push,actions}=panel()
 const item={...vm.active,Status:'待确认',Approval:'问题',ApprovalID:'ask-1',
    Interaction:{Questions:[{ID:'style',Header:'类型',Question:'选择',Options:[{Label:'蓝色',Description:'色调'}]},{ID:'text',Question:'备注'}]}}
 push([item])
 assert.match(await renderPanel(vm),/Codex 等待你的回答/)
 vm.replies[0]='蓝色'
 assert.equal(vm.complete,false)
 vm.replies[1]='test'
 await vm.answerQuestions()
 assert.equal(actions.at(-1).ApprovalID,'ask-1')
 assert.deepEqual(Array.from(actions.at(-1).Answers),['蓝色','test'])
 push([{...item,ApprovalID:'ask-2'}])
 assert.equal(vm.replies.length,0)
})

test('切换本地历史从报错条直达、二次确认绑定当前轮次，保留草稿且不自动发送', async()=>{
 const {vm,push,actions,window}=panel()
 let allowConfirm=false
 window.confirm=()=>allowConfirm
 const s={...vm.active,ID:33,SendID:41,Status:'失败',Diagnosis:'无法恢复原生线程。检查绑定的实例，或切换到本地历史继续对话。',Native:true,Messages:[{User:true,Body:'问题',Context:false}]}
 push([s])
 vm.select(s)
 vm.draft.text='继续'
 vm.draft.write=vm.draft.fast=true
 const html=await renderPanel(vm)
 assert.match(html,/class="diagnosisBar"[\s\S]*切换到本地历史/)
 assert.doesNotMatch(html,/上下文管理/)
 await vm.localHistory(vm.active)
 assert.equal(actions.some(a=>a.Action==='localHistory'),false)
 allowConfirm=true
 await vm.localHistory(vm.active)
 assert.equal(actions.at(-1).Action,'localHistory')
 assert.equal(actions.at(-1).SendID,41)
 assert.equal(vm.draft.text,'继续')
 assert.equal(vm.draft.write||vm.draft.fast,false)
 assert.equal(actions.some(a=>a.Action==='send'),false)
})

test('失败回填不取压缩之前的问题或混入现有附件',()=>{
 const {vm,push}=panel()
 const s={...vm.active,ID:21,Status:'失败',Messages:[{User:true,Body:'问题'},{User:true,Body:'压缩',Maintenance:true}]}
 push([s])
 vm.select(s)
 vm.retryPrompt(vm.active)
 assert.equal(vm.draft.text,'')
 push([{...s,Messages:s.Messages.slice(0,1)}])
 vm.draft.files=['a']
 vm.retryPrompt(vm.active)
 assert.equal(vm.draft.text,'')
 vm.draft.files=[]
 vm.draft.fast=vm.draft.plan=true
 vm.retryPrompt(vm.active)
 assert.equal(vm.draft.text,'问题')
 assert.equal(vm.draft.fast||vm.draft.plan,false)
})

test('实时任务清单按进度展开，全部完成后折叠，中断历史保留未完成项',async()=>{
 const {vm,push}=panel()
 const Tasks=[{Step:'分析',Status:'completed'},{Step:'验证',Status:'inProgress'}]
 push([{...vm.active,Status:'进行中',Tasks,Activities:[{ID:'1',Kind:'read',Title:'读取',Status:'done'}]}])
 let html=await renderPanel(vm)
 assert.match(html,/<details class="taskProgress" open>.*1 \/ 2.*分析.*已完成.*验证.*进行中/s)
 push([{...vm.active,Tasks:Tasks.map(t=>({...t,Status:'completed'}))}])
 assert.match(await renderPanel(vm),/<details class="taskProgress">.*2 \/ 2.*全部完成/s)
 push([{...vm.active,Status:'已停止',Tasks:[],Activities:[],Messages:[{Label:'Codex',Tasks,Body:'已停止'}]}])
 html=await renderPanel(vm)
 assert.match(html,/<details class="taskProgress">.*1 \/ 2.*未全部完成.*验证.*未完成/s)
 assert.doesNotMatch(html,/class="current">验证/)
})

test('流式进展从首字起使用进展样式，最终回答仍用正文样式',async()=>{
 const {vm,push}=panel()
 const note={ID:'n',Kind:'commentary',Status:'running',Detail:''}
 push([{...vm.active,Status:'进行中',Activities:[note],Partial:'先'}])
 const html=await renderPanel(vm)
 assert.match(html,/class="workNote mdBody"><p class="mdP">先<\/p>/)
 assert.equal(html.split('>先<').length,2)
 push([{...vm.active,Activities:[{...note,Status:'done',Detail:'先检查'}],Partial:'完成'}])
 assert.match(await renderPanel(vm),/class="workNote mdBody">.*先检查.*class="mdBody"><p class="mdP">完成<\/p>/s)
})

test('连续命令默认折叠，展开列表后再展开输出',async()=>{
 const {vm,push}=panel()
 const Activities=['done','failed','running'].map((Status,i)=>({ID:String(i),Kind:'command',Status,Title:'命令'+i,Detail:'输出'+i}))
 push([{...vm.active,Status:'进行中',Activities}])
 const html=await renderPanel(vm)
 assert.equal(vm.liveGroups.length,1)
 assert.match(html,/执行命令 · 3 条.*执行中.*失败.*<details><summary>命令0<\/summary>.*输出0.*命令1.*命令2/s)
 assert.doesNotMatch(html,/<summary>执行过程/)
 assert.doesNotMatch(html,/<details(?! class="workProcess")[^>]* open/)
})

test('执行结束自动收起过程，展开后保留失败命令摘要',async()=>{
 const {vm,push}=panel()
 const Activities=[{ID:'1',Kind:'command',Status:'failed',Title:'检查'}]
 for(const Status of ['进行中','待确认','已完成']){
  const finished=Status==='已完成'
  push([{...vm.active,Status,Activities:finished?[]:Activities,Messages:finished?[{Label:'Codex',Body:'完成',Activities}]:[]}])
  if(finished){
   const done=await renderPanel(vm)
   assert.equal(done.includes('class="workProcess"'),false)
   assert.match(done,/展开执行过程.*完成/s)
   vm.toggleProcess(0)
  }
  const html=await renderPanel(vm)
  assert.doesNotMatch(html,/<summary>执行过程/)
  assert.match(html,/<details class="workSteps" data-status="failed">.*失败.*检查/s)
 }
})

test('过程说明隔开工具组，单条命令也折叠，普通回复不显示空步骤',async()=>{
 const {vm,push}=panel()
 const events=[
  {ID:'1',Kind:'reply',Title:'生成回复'},
  {ID:'2',Kind:'stage',Title:'模型推理处理'},
  {ID:'3',Kind:'commentary',Detail:'先核对配置'},
  {ID:'4',Kind:'command',Status:'done',Title:'检查命令',Detail:'测试通过'},
  {ID:'5',Kind:'commentary',Detail:'接着读取结果'},
  {ID:'6',Kind:'read',Status:'done',Title:'读取文件'},
 ]
 assert.equal(vm.workGroups(events.slice(0,2)).length,0)
 const s={...vm.active,ID:22,Status:'进行中',Activities:events}
 push([s]);vm.select(s)
 const html=await renderPanel(vm)
 assert.match(html,/先核对配置.*检查命令.*测试通过.*接着读取结果.*读取文件/s)
 // 命令和读取各自折叠，说明文字留在两组之间。
 const steps=html.match(/<details class="workSteps"[^>]*>/g)||[]
 assert.equal(steps.length,2)
 assert.ok(steps.every(tag=>!tag.includes(' open')))
 assert.match(html,/<details class="workSteps"[^>]*>.*检查命令.*<\/details>.*接着读取结果.*<details class="workSteps"[^>]*>.*读取文件/s)
 assert.doesNotMatch(html,/生成回复|模型推理处理|查找本会话消息|跟随滚动/)
 vm.liveExpanded=false
 const folded=await renderPanel(vm)
 assert.doesNotMatch(folded,/先核对配置|接着读取结果|workSteps/)
 push([{...s,Status:'已完成',Activities:[],Messages:[{Label:'Codex',Body:'完成正文',Activities:events}]}])
 vm.toggleProcess(0)
 const history=await renderPanel(vm)
 assert.match(history,/先核对配置.*<details class="workSteps" data-status="done">.*已运行 1 条命令.*<\/details>.*接着读取结果.*完成正文/s)
 assert.match(history,/replyToggle.*aria-expanded="true".*收起执行过程/s)
 vm.toggleProcess(0)
 const collapsed=await renderPanel(vm)
 assert.match(collapsed,/replyToggle.*aria-expanded="false".*展开执行过程.*完成正文/s)
 assert.doesNotMatch(collapsed,/workProcess|先核对配置|已运行 1 条命令/)
 vm.toggleProcess(0)
 assert.match(await renderPanel(vm),/先核对配置.*已运行 1 条命令.*接着读取结果.*完成正文/s)
})

test('读图完成即展示预览，连续重复路径去重，失败和进行中不加载',async()=>{
 const {vm,push}=panel()
 const img={ID:'1',Kind:'image',Status:'running',Detail:'C:\\Temp\\a & b.png'}
 const s={...vm.active,ID:22,Status:'进行中',Activities:[img]}
 push([s]);vm.select(s)
 assert.doesNotMatch(await renderPanel(vm),/chat-preview/)
 const done={...img,Status:'done'}
 push([{...s,Activities:[done,{...done,ID:'2'},{...img,ID:'3',Status:'failed',Detail:'bad.png'},
   {ID:'4',Kind:'command',Status:'running',Title:'测试'}]}])
 const html=await renderPanel(vm)
 assert.equal((html.match(/chat-preview/g)||[]).length,1)
 assert.match(html,/已读取.*读取失败.*chat-preview\?session=22&amp;path=C%3A%5CTemp%5Ca%20%26%20b.png.*执行命令/s)
})

test('网页搜索清理工具包装并保留原始查询与普通搜索',()=>{
 const {vm}=panel()
 const raw=JSON.stringify('"fxtransit" us nova')+' on Web'
 const a={Kind:'search',Title:raw}
 assert.equal(vm.workStepTitle(a),'"fxtransit" us nova')
 assert.equal(a.Title,raw)
 assert.equal(vm.workStepTitle({Kind:'command',Title:raw}),raw)
 assert.equal(vm.workStepTitle({Kind:'search',Title:'搜索资料',Detail:'site:example.org'}),'site:example.org')
})

test('搜索和读取从第一条开始分组，乱序完成与失败只更新原行',async()=>{
 const {vm,push}=panel()
 for(const Kind of ['search','read']){
  const label=Kind==='search'?'搜索':'读取'
  const items=[]
  for(let i=1;i<=4;i++){
   items.push({ID:String(i),Kind,Title:'条目'+i,Status:'running'})
   push([{...vm.active,Status:'进行中',Activities:items.slice()}])
   const groups=vm.liveGroups
   assert.equal(groups.length,1)
   assert.equal(groups[0].key,'1')
   assert.equal(vm.workLabel(groups[0].steps),label+' '+i+' 次')
   const html=await renderPanel(vm)
   assert.doesNotMatch(html,/<details[^>]*class="workSteps"[^>]* open/)
   assert.ok(html.indexOf(label+' '+i+' 次')<html.indexOf('条目1'))
   assert.equal((html.match(/class="workStep"/g)||[]).length,i)
  }
  const updated=items.map((a,i)=>({...a,Status:['done','running','failed','done'][i]}))
  push([{...vm.active,Activities:updated}])
  assert.match(await renderPanel(vm),/条目1.*条目2.*执行中.*条目3.*失败.*条目4/s)
  assert.equal(vm.liveGroups.length,1)
  assert.deepEqual(vm.liveWorkGroups(vm.active),vm.workGroups(updated))
 }
})

test('重新展开执行过程时命令和大量文件只显示分组摘要',async()=>{
 const {vm,push}=panel()
 const Activities=[{ID:'cmd',Kind:'command',Title:'git status',Status:'done'},
  ...Array.from({length:29},(_,i)=>({ID:String(i),Kind:'read',Title:'File '+i,Status:'done'}))]
 push([{...vm.active,Status:'进行中',Activities}])
 vm.liveExpanded=false
 assert.doesNotMatch(await renderPanel(vm),/读取 29 次/)
 vm.liveExpanded=true
 const html=await renderPanel(vm)
 assert.match(html,/已运行 1 条命令.*读取 29 次/s)
 assert.equal((html.match(/<details class="workSteps" data-status="done">/g)||[]).length,2)
})

test('连续读取搜索合并，修改、命令、异常和授权独立显示',async()=>{
 const {vm,push}=panel()
 const events=['read','search','read','edit','command','search','approval','stage'].map((Kind,i)=>({
  ID:String(i),Kind,Title:i===7?'模型推理处理':'操作'+i,
  Status:['done','done','done','done','done','failed','waiting','running'][i],
  Detail:i===1?'搜索详情':''
 }))
 const groups=vm.workGroups(events)
 assert.deepEqual(Array.from(groups,g=>g.steps.length),[3,1,1,1,1,1])
 assert.ok(groups.every(g=>g.icon))
 const s={...vm.active,ID:22,Status:'进行中',Activities:events}
 push([s]);vm.select(s)
 const html=await renderPanel(vm)
 assert.match(html,/已搜索 1 次，已读取 2 次.*workTree.*搜索详情.*操作3.*操作4.*操作5.*失败.*操作6.*待确认/s)
 assert.equal((html.match(/class="workHeading[^"]*"[^>]*>\s*<svg class="workIcon"/g)||[]).length,5)
 assert.equal((html.match(/class="workStep">\s*<svg class="workIcon"/g)||[]).length,5)
})

test('对话锚点按提问定位，筛选后保留消息索引，回看时暂停跟随',async()=>{
 const {vm,push}=panel()
 const s={...vm.active,ID:22,Messages:[
  {User:true,Label:'我',Body:'第一问'}, {Label:'Codex',Body:'回答'},
  {User:true,Label:'我',Body:'第二问'}, {User:true,Label:'我',Body:'第三问'}
 ]}
 push([s]);vm.select(s)
 assert.equal(((await renderPanel(vm)).match(/class="turnDot"/g)||[]).length,3)
 vm.messageQuery='第二问';vm.onlyMatches=true
 assert.equal(vm.turnAnchors[0].i,2)
 assert.doesNotMatch(await renderPanel(vm),/class="turnNav"/)
 vm.onlyMatches=false
 const el={scrollHeight:1000,clientHeight:200,scrollTop:800,getBoundingClientRect:()=>({top:50})}
 const nodes=[0,2,3].map((i,n)=>({dataset:{message:String(i)},getBoundingClientRect:()=>({top:60+n*320-el.scrollTop})}))
 el.querySelectorAll=()=>nodes
 el.querySelector=q=>q.includes('data-message="2"')?nodes[1]:null
 vm.history=el
 await Promise.resolve()
 vm.jumpTurn(2)
 assert.equal(vm.history.scrollTop,318)
 assert.equal(vm.currentTurn,2)
 assert.equal(vm.scrollLocked,true)
 vm.history.scrollTop=800;vm.trackScroll()
 assert.equal(vm.currentTurn,3)
 assert.equal(vm.scrollLocked,false)
})

test('会话搜索按需出现，手动回到底部解除滚动锁',async()=>{
 const {vm,push}=panel()
 const s={...vm.active,ID:32,Status:'已完成',Messages:[{Label:'Codex',Body:'ok'}]}
 push([s]);vm.select(s)
 assert.doesNotMatch(await renderPanel(vm),/aria-label="查找会话"/)
 vm.paletteKey({key:'f',ctrlKey:true,preventDefault(){}})
 assert.match(await renderPanel(vm),/查找本会话消息/)
 vm.messageQuery='ok';vm.onlyMatches=true
 vm.dismissComposerMenus({target:{closest:selector=>selector==='.chatSearchBar'?{}:null}})
 assert.equal(vm.findOpen,true)
 assert.equal(vm.messageQuery,'ok')
 vm.dismissComposerMenus({target:{closest:()=>null}})
 assert.equal(vm.findOpen,false)
 assert.equal(vm.messageQuery,'')
 assert.equal(vm.onlyMatches,false)
 vm.history={scrollTop:40,scrollHeight:900,clientHeight:200}
 vm.trackScroll()
 assert.equal(vm.scrollLocked,true)
 vm.history.scrollTop=700
 vm.trackScroll()
 assert.equal(vm.scrollLocked,false)
 assert.equal(vm.atBottom,true)
})

test('快捷主题不会被后续桌面状态覆盖',async()=>{
 const {vm,sandbox,window}=panel()
 const dataset={}
 sandbox.document={documentElement:{dataset,style:{setProperty(){},removeProperty(){}}}}
 vm.switchTheme()
 assert.equal(dataset.theme,'dark')
 window.setTimeout=()=>0
 window.receiveDesktop({Dark:false,Tasks:{}})
 assert.equal(dataset.theme,'dark')
 vm.switchTheme()
 assert.equal(dataset.theme,'light')
})

test('API 账号选择与切换不会把已发送会话交给另一个账号',async()=>{
 const {vm,window,actions}=panel()
 const Relays=['first','second'].map(ID=>({ID,Name:ID,Base:'https://example.invalid/v1',Protocol:'chat',Model:'test'}))
 const state={State:{Projects:[{ID:'p',Name:'项目'}]},Relays,Chats:[],Models:[],InstanceReady:true,Configs:[]}
 window.receiveWorkspace(state)
 vm.openAgentHub()
 await vm.openAddView('API')
 vm.relay.key='fake-key'
 assert.match(await renderPanel(vm),/接口根地址/)
 vm.relay.choose('first')
 assert.equal(vm.relay.key,'')
 assert.equal(vm.active.Lead,'API')
 vm.draft.text='hello'
 vm.send(vm.active)
 const send=actions.find(a=>a.Action==='send')
 assert.equal(send.Request.RelayID,'first')
 assert.equal(send.Request.Write,false)
 const saved={...vm.active,SendID:send.SendID,Status:'已完成',Messages:[{User:true,Body:'hello'}]}
 window.receiveWorkspace({...state,Chats:[saved],ProcessedSend:send.SendID,Selected:saved.ID})
 vm.relay.choose('second')
 assert.notEqual(vm.active.ID,saved.ID)
 assert.equal(vm.active.RelayID,'second')
 assert.equal(vm.draft.text,'')
 assert.equal(vm.saved[0].RelayID,'first')
})

test('长文件按行分块，保留行号、转义和末块高度',()=>{
 const {vm}=panel()
 vm.filePreviewData={Path:'a.ts',Content:Array.from({length:4000},(_,i)=>'const v'+i+' = "<x>"').join('\r\n')+'\r\n'}
 assert.equal(vm.previewBlocks.length,84)
 assert.equal(vm.previewBlocks[1].rows[0].no,49)
 assert.equal(vm.previewBlocks[0].height,48*vm.previewLineHeight)
 assert.equal(vm.previewBlocks.at(-1).rows.at(-1).no,4000)
 assert.equal(vm.previewBlocks.reduce((n,b)=>n+b.height,0),84000)
 assert.match(vm.previewBlocks[40].rows[10].html,/&lt;/)
})

test('账号编辑直接在原行改名，只改标签，收到对应回执后解锁',async()=>{
 const {vm,window,actions}=panel()
 const p={Name:'Blue',Home:'D:/blue',Model:'dev',Limit:4,Role:'原指令',Timeout:27}
 const packet={InstanceReady:true,Configs:[p],Chats:[],Models:[],State:{Projects:[]}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 const row=vm.codexAccounts[0]
 const html=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
 assert.match(html,/class="accountLabel detailTitleInput"[\s\S]*账号名称 · Blue/)
 assert.doesNotMatch(html,/accountEditorForm|<details[^>]*open|<dialog|用此账号新建会话|>使用此账号</)
 vm.rename={id:'Blue',label:' Blue '}
 vm.renameAccount(row)
 assert.equal(vm.hubLocked,false)
 vm.rename={id:'Blue',label:' 工作 '}
 vm.renameAccount(row)
 const cmd=actions.find(a=>a.Action==='saveProfile')
 assert.deepEqual({...cmd.Config},{...p,Label:'工作'})
 assert.equal(p.Label,undefined)
 assert.equal(vm.hubLocked,true)
 window.receiveWorkspace({...packet,Changed:cmd.SendID-1})
 assert.equal(vm.hubLocked,true)
 window.receiveWorkspace({...packet,Changed:cmd.SendID,ChangeError:'保存失败'})
 assert.equal(vm.instances.feedback,'保存失败')
 assert.equal(vm.codexAccounts[0].name,'Blue')
 assert.equal(vm.hubLocked,false)
 vm.rename={id:'Blue',label:'工作'}
 vm.renameAccount(row)
 window.receiveWorkspace({...packet,Changed:vm.instances.saving,Configs:[cmd.Config]})
 assert.equal(vm.codexAccounts[0].name,'工作')
 assert.equal(vm.agentHubOpen,true)
})

test('Agent 管理按账号隔离实时额度，过期窗口不参与额度提醒',async()=>{
  const {vm,window}=panel()
  const reset=Date.now()+3600000
  const Configs=[{Name:'One'},{Name:'Two'},{Name:'Old'},{Name:'Off',Disabled:true},{Name:'Review',Claude:true}]
  const health=Remaining=>({Login:'已登录',CheckedAt:Math.floor(Date.now()/1000),Windows:[{Label:'5 小时',Remaining,ResetsAt:Math.floor(reset/1000)}]})
  const packet={State:{Projects:[{ID:'p'}]},InstanceReady:true,Configs,Chats:[],
    Limits:[{Agent:'Antigravity',Name:'其他平台',Remaining:0},{Agent:'Codex',Name:'5 小时',Remaining:75,Reset:reset}],
    ProfileLimits:{Two:[{Agent:'Codex',Name:'每周',Remaining:12.5,Reset:reset}]},
    Health:{One:health(0),Two:health(90),Off:health(5),Review:health(3),Old:{Login:'已登录',Windows:[{Label:'每周',Remaining:0,ResetsAt:1}]}}}
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  const [first,second,old,off]=vm.codexAccounts
  assert.equal(first.windows[0].remaining,75)
  assert.equal(second.windows[0].remaining,12.5)
  assert.equal(old.windows[0].low,false)
  assert.equal(off.windows.length,0)
  assert.equal(second.windows[0].low,true)
  assert.match(await renderPanel(vm),/aria-label="One 5 小时 剩余额度" aria-valuenow="75"/)
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.match(await renderPanel(vm),/accountQuotaItem low[\s\S]*每周[\s\S]*12\.5%/)
  await vm.selectRailItem(vm.railGroups[0].items[2])
  assert.match(await renderPanel(vm),/已到重置时间，刷新/)
  vm.globalSettings.usage.quotaLowPercent=10
  assert.equal(vm.codexAccounts[1].windows[0].low,false)
  assert.equal(vm.claudeAccounts[0].windows.length,0)
  vm.instances.autoSwitch=true
  assert.equal(vm.instances.newSessionProfile(),'One')
  window.receiveWorkspace({...packet,Limits:[{Agent:'Codex',Name:'5 小时',Remaining:0,Reset:reset}]})
  assert.equal(vm.instances.newSessionProfile(),'Two')
})

test('Agent 管理连续打开复用账号检测，过期时只补查对应账号',async()=>{
  const {vm,window,actions}=panel()
  const now=Math.floor(Date.now()/1000)
  const packet={
    State:{Projects:[{ID:'p'}]},InstanceReady:true,Chats:[],
    Configs:[{Name:'One'},{Name:'Two'}],MissingCLI:['Antigravity'],
    Health:{One:{Login:'已登录',CheckedAt:now-30},Two:{Login:'已登录',CheckedAt:now-10}},
    Catalogs:{One:{Models:[{Model:'sample'}]}}
  }
  window.receiveWorkspace(packet)
  await vue.nextTick()
  actions.length=0
  const open=async()=>{
    vm.agentHubOpen=false
    vm.openAgentHub()
    await new Promise(r=>setImmediate(r))
  }
  await open()
  await open()
  const probes=()=>actions.filter(a=>a.Action==='probeProfile').map(a=>a.Request.Profile)
  assert.deepEqual(probes(),[])
  assert.equal(actions.some(a=>a.Action==='refreshUsage'),false)
  window.receiveWorkspace({...packet,Health:{...packet.Health,Two:{Login:'已登录',CheckedAt:now-301}}})
  await open()
  await open()
  assert.deepEqual(probes(),['Two'])
})

test('Agent 管理打开时仅探测可检测的未检本地账号，跳过禁用、检测中、登录中与未安装提供商',async()=>{
  const {vm,window,actions}=panel()
  const Configs=['One','Two','Off','Busy','Login','Ignore','Review'].map(Name=>({
    Name,Label:Name==='Ignore'?'无关':'开发 '+Name,Disabled:Name==='Off',Claude:Name==='Review'}))
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},InstanceReady:true,Configs,Chats:[],MissingCLI:['Claude Code'],
    Health:{Busy:{Checking:true},Login:{Authenticating:true}},Relays:[{ID:'api',Base:'https://example.invalid',Name:'开发 API',Protocol:'chat',Model:'test'}]})
  vm.openAgentHub()
  await new Promise(r=>setImmediate(r))
  const probed=actions.filter(a=>a.Action==='probeProfile').map(a=>a.Request.Profile)
  assert.deepEqual(probed,['One','Two','Ignore'])
  assert.equal(actions.some(a=>['testRelay','probeRelay','loginProfile'].includes(a.Action)),false)
  vm.hubSearch='开发'
  assert.deepEqual(vm.railGroups.find(g=>g.id==='Codex').items.map(i=>i.id),['One','Two','Off','Busy','Login'])
  assert.deepEqual(vm.railGroups.find(g=>g.id==='API').items.map(i=>i.id),['api'])
  vm.hubSearch='开发 One'
  assert.equal(vm.railFilteredCount,1)
})

test('Agent 管理在连接失效时仍可查看账号，点击左栏不会新建草稿',async()=>{
  const {vm,window}=panel()
  const packet={InstanceReady:true,Configs:[{Name:'One'}],Chats:[],State:{Projects:[]}}
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  assert.equal(vm.hubView.kind,'profile')
  window.receiveWorkspace({...packet,MissingCLI:['Codex']})
  assert.equal(vm.showAccounts,true)
  assert.equal(vm.selectedAccount.missing,true)
  const html=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
  assert.match(html,/Codex 未安装[\s\S]*安装引导[\s\S]*账号名称 · One/)
  assert.doesNotMatch(html,/用此账号新建会话|>使用此账号</)
  await vm.selectRailItem(vm.railGroups[0].items[0])
  assert.equal(vm.active,undefined)
  assert.equal(vm.agentHubOpen,true)
  await vm.chooseProvider('Codex')
  assert.deepEqual({...vm.hubView},{kind:'setup',provider:'Codex'})
})

test('Agent 管理分组仅展示，统一添加会先安装缺失组件再继续添加',async()=>{
  for (const provider of ['Codex','Claude Code','Antigravity']) {
    const {vm,window,actions}=panel()
    const packet={InstanceReady:true,Configs:[{Name:'One'}],Chats:[],State:{Projects:[]}}
    window.receiveWorkspace({...packet,MissingCLI:[provider]})
    vm.openAgentHub()
    const heads=(await renderPanel(vm)).match(/<div class="railGroupHead">[^]*?<\/div>/g)
    assert.equal(heads.length,provider === 'Codex' ? 1 : 2)
    assert.equal(vm.addGroups.length,4)
    for (const head of heads) assert.doesNotMatch(head,/<button| title=| tabindex=|aria-pressed/)
    window.confirm=()=>false
    await vm.onRailAddClick({value:provider})
    assert.equal(vm.hubView.kind,'setup')
    assert.ok(!actions.some(a=>a.Action==='installCLI'))
    window.confirm=()=>true
    await vm.onRailAddClick({value:provider})
    const CLISeq=actions.find(a=>a.Action==='installCLI').SendID
    window.receiveWorkspace({...packet,CLIAgent:provider,CLISeq})
    await vue.nextTick()
    await vue.nextTick()
    if (provider==='Antigravity') assert.ok(actions.some(a=>a.Action==='addAgyAccount'))
    else assert.deepEqual({...vm.hubView},{kind:'add',provider,mode:'choose'})
  }
})

test('Agent 管理编辑账号保留左侧搜索，API 临时密钥取消时先确认并清空',async()=>{
  const {vm,window}=panel()
  const Configs=[{Name:'One'},{Name:'Review',Label:'开发',Claude:true,Home:'D:/mock',Model:'opus'}]
  const Relays=[{ID:'api',Base:'https://example.invalid',Name:'开发 API',Protocol:'chat',Model:'model'}]
  const packet={State:{Projects:[{ID:'p'}]},InstanceReady:true,Configs,Relays,Chats:[]}
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  await vm.chooseProvider('Claude Code')
  vm.hubSearch='开发'
  vm.rename={id:'Review',label:'开发二组'}
  vm.renameAccount(vm.claudeAccounts[0])
  window.receiveWorkspace({...packet,Changed:vm.instances.saving,Configs:[Configs[0],{...Configs[1],Label:'开发二组'}]})
  assert.equal(vm.hubProvider,'Claude Code')
  assert.equal(vm.hubSearch,'开发')
  assert.equal(vm.claudeAccounts[0].name,'开发二组')
  await vm.chooseProvider('API')
  assert.equal(vm.hubSearch,'开发')
  vm.relay.changeKey(Relays[0],'temporary-value')
  assert.equal(vm.relay.form.ID,'api')
  assert.match(await renderPanel(vm),/账号名称 · 开发 API.*获取模型/s)
  window.confirm=message=>{assert.doesNotMatch(message,/temporary-value/);return false}
  await vm.relay.closeEditor()
  assert.equal(vm.relay.key,'temporary-value')
  window.confirm=()=>true
  await vm.relay.closeEditor()
  assert.equal(vm.relay.key,'')
  assert.equal(vm.hubSearch,'开发')
  assert.equal(vm.hubProvider,'API')
})

test('Agent 管理按提供商展示账号，不展示任务操作',async()=>{
  const {vm,actions,window}=panel()
  const Configs=[{Name:'One'},{Name:'Review',Claude:true}]
  const Relays=[{ID:'api',Base:'https://example.invalid',Name:'接口',Protocol:'chat',Model:'model'}]
  const Chats=[{ID:7,Project:'p',Title:'待回答任务',Status:'待确认',Lead:'Codex',Profile:'One',AwaitingInput:true,Messages:[]},
    {ID:8,Project:'p',Title:'接口任务',Status:'失败',Lead:'API',RelayID:'api',Messages:[]}]
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},InstanceReady:true,Chats,Configs,Relays})
  vm.openAgentHub()
  assert.deepEqual(Array.from(vm.railGroups,g=>g.id),['Codex','Claude Code','API'])
  assert.ok(vm.addGroups.some(g=>g.id==='Antigravity'))
  for(const name of ['Codex','Claude Code','API']){
    vm.chooseProvider(name)
    assert.equal(vm.hubProvider,name)
    const body=(await renderPanel(vm)).split('class="providerBody hubDetailBody"').at(-1).split('</main>')[0]
    assert.doesNotMatch(body,/taskToggle|taskList|去审批|查看错误|去回答|用此账号新建会话/)
  }
  assert.ok(!actions.some(a=>['stop','accept','answer'].includes(a.Action)))
})

test('外置账户切换在运行中换号新建草稿，采用项目优先级并保留历史和任务',async()=>{
  const {vm,window,actions}=panel()
  const Configs=[{Name:'One'},{Name:'Two',Model:'account',Effort:'low'}]
  const Chats=[{ID:21,Project:'p',Lead:'Codex',Profile:'One',Status:'进行中',SendID:33,Messages:[{User:true,Body:'之前的消息'}]}]
  window.receiveWorkspace({InstanceReady:true,Configs,Chats,Selected:21,State:{Projects:[{ID:'p',DefaultModels:{Codex:'project'},DefaultEfforts:{Codex:'high'}}]}})
  vm.select(vm.saved[0])
  vm.draft.text='原会话草稿'
  vm.openAgentHub()
  assert.doesNotMatch(await renderPanel(vm),/用此账号新建会话|>使用此账号</)
  vm.agentHubOpen=false
  vm.selectComposerAccount('Codex','Two')
  assert.notEqual(vm.current,21)
  assert.equal(vm.active.Project,'p')
  assert.equal(vm.active.Profile,'Two')
  assert.equal(vm.draft.model,'project')
  assert.equal(vm.draft.effort,'high')
  assert.equal(vm.active.Messages.length,0)
  assert.equal(vm.draft.text,'')
  assert.equal(vm.drafts[21].text,'原会话草稿')
  assert.equal(vm.saved[0].Profile,'One')
  assert.equal(vm.saved[0].Status,'进行中')
  assert.ok(!actions.some(a=>a.Action==='send'||a.Action==='stop'))
})

test('外置账户切换无项目时新建独立对话，有附件时切 API 不转移内容',()=>{
  const {vm,window}=panel()
  const Configs=[{Name:'One'}]
  const Relays=[{ID:'api',Base:'https://example.invalid',Name:'接口',Protocol:'chat',Model:'model'}]
  window.receiveWorkspace({InstanceReady:true,Configs,Relays,Chats:[],State:{Projects:[]}})
  assert.equal(vm.active,undefined)
  vm.selectComposerAccount('Codex','One')
  assert.equal(vm.active.Project,vm.standaloneChat)
  const old=vm.current
  vm.draft.files=['示例.txt']
  vm.draft.text='原始附件'
  vm.selectComposerAccount('API','api')
  assert.notEqual(vm.current,old)
  assert.equal(vm.active.RelayID,'api')
  assert.equal(vm.draft.files.length,0)
  assert.equal(vm.draft.text,'')
  assert.equal(vm.drafts[old].files[0],'示例.txt')
})

test('Agent 管理 Master-Detail 左栏逐账号、右侧平铺详情与模型收藏卡片，不展示默认模型或管理页使用按钮',async()=>{
  const {vm,window}=panel()
  const Configs=[{Name:'One',Label:'测试'}]
  const Models=['gpt-5.4','gpt-5.4-mini'].map(Model=>({Model,SupportedReasoningEfforts:[{ReasoningEffort:'medium'}]}))
  window.receiveWorkspace({InstanceReady:true,Configs,Models,Stars:['Codex|gpt-5.4'],State:{Projects:[{ID:'p',Name:'示例'}]},Chats:[]})
  await vue.nextTick()
  vm.openAgentHub()
  const hub=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
  assert.match(hub,/railAddSelect[\s\S]*railAccountItem[\s\S]*测试[\s\S]*cliVersionBar[\s\S]*检查更新[\s\S]*刷新[\s\S]*移除[\s\S]*账号名称 · 测试[\s\S]*modelCatalogCard[\s\S]*可用模型[\s\S]*modelFavFilterBtn/)
  assert.doesNotMatch(hub,/全局默认模型|项目默认模型|生效顺序|管理收藏模型|accountMoreBtn|accountMoreMenu|relayMoreMenu|accountConfigCard|configAdvanced|cliEnvCard|cliEnvAdvice|cliFooterToggle|cliHostPill|cliCustomBadge|程序位置|选择本地 \.exe|<dialog|用此账号新建会话|>使用此账号</)
  assert.equal(vm.instances.catalogs.One.Models.length,2)
})

test('Agent 管理的 API 账号整页平铺编辑获取模型，忽略过期结果并隔离密钥',async()=>{
 const {vm,window,actions}=panel()
 const Relays=['a','b'].map(ID=>({ID,Name:ID,Base:'https://example.invalid',Model:'demo',Protocol:'chat'}))
 const packet={InstanceReady:true,Configs:[],Chats:[],Relays,State:{Projects:[{ID:'p'}]}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 vm.chooseProvider('API')
 const r=vm.relay
 const pageA=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
 assert.equal((pageA.match(/class="relayForm\b/g)||[]).length,1)
 assert.equal((pageA.match(/>检查连通</g)||[]).length,1)
 assert.equal((pageA.match(/>获取模型</g)||[]).length,1)
 assert.doesNotMatch(pageA,/<dialog|>编辑</)
 await vm.selectRailItem(vm.railGroups.find(g=>g.id==='API').items[1])
 r.changeKey(Relays[1],'temporary-b')
 await r.submit('listRelayModels',Relays[0])
 assert.ok(!actions.some(a=>a.Action==='listRelayModels'))
 await r.submit('listRelayModels',Relays[1])
 const cmd=actions.findLast(a=>a.Action==='listRelayModels')
 assert.equal(cmd.Relay.ID,'b')
 assert.equal(cmd.Relay.Key,'temporary-b')
 r.receive({...packet,RelaySeq:cmd.SendID-1,RelayModels:['old']})
 assert.equal(r.models.length,0)
 r.receive({...packet,RelaySeq:cmd.SendID,RelayModels:['new'],RelayNotice:'获得 1 个模型'})
 assert.equal(r.models[0],'new')
 assert.equal(r.draftFor(Relays[0]).Name,'a')
 assert.equal(r.draftFor(Relays[1]).ID,'b')
 assert.ok(!actions.some(a=>a.Action==='testRelay'))
})

test('Agent 管理左栏按多个关键词搜索，区分默认与显式绑定',async()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'Blue'},{Name:'Red',Model:'demo'},{Name:'Off',Disabled:true},{Name:'Review',Claude:true}]
 window.receiveWorkspace({InstanceReady:true,Configs,Running:{Red:1},Health:{Red:{Login:'未登录'}},Chats:[],Models:[],State:{Projects:[{ID:'p'}]}})
 vm.create('p')
 Object.assign(vm.active,{Lead:'Codex',Profile:''})
 vm.openAgentHub()
 assert.equal(vm.codexAccounts[0].current,true)
 vm.active.Profile='Red'
 assert.equal(vm.codexAccounts[0].current,false)
 assert.equal(vm.codexAccounts[1].current,true)
 assert.equal(vm.codexAccounts[0].preferred,true)
 vm.hubSearch='Red codex'
 assert.equal(vm.railGroups[0].items[0].name,'Red')
 await vm.selectRailItem(vm.railGroups[0].items[0])
 assert.doesNotMatch(await renderPanel(vm),/设为默认/)
 vm.instances.health.Red={Login:'已登录'}
 assert.match(await renderPanel(vm),/设为默认/)
})

test('API 账号单页修改只提交对应行，保留已保存的轮询和备用账号',async()=>{
 const {vm,window,actions}=panel()
 const a={Name:'原账号',ID:'one',Base:'https://example.org/v1',Protocol:'responses',Model:'demo',KeyCount:2,Rotate:true,FallbackID:'two'}
 const b={...a,ID:'two',Name:'备用',FallbackID:''}
 window.receiveWorkspace({State:{Projects:[]},Relays:[a,b],Chats:[]})
 vm.openAgentHub()
 vm.chooseProvider('API')
 vm.relay.change(a,{Model:'new'})
 vm.relay.change(b,{Model:'bad'})
 assert.equal(vm.relay.form.ID,'one')
 assert.equal(vm.relay.form.Model,'new')
 assert.equal(vm.relay.accounts[0].Model,'demo')
 const html=await renderPanel(vm)
 assert.match(html,/轮询 2 密钥/)
 assert.match(html,/备用 → 备用/)
 assert.match(html,/替换额外密钥（1 个）/)
 await vm.relay.submit('saveRelay',vm.relay.form)
 const sent=actions.at(-1).Relay
 assert.deepEqual({...sent},{...a,Model:'new',Key:''})
 assert.equal(sent.ExtraKeys,undefined)
})

test('Agent 管理 API 分组搜索，新账号按保存回执登录，密钥按接口隔离',async()=>{
 const {vm,window,actions}=panel()
 const Configs=[{Name:'Local'},{Name:'Reviewer',Claude:true}]
 const Relays=['one','two'].map(ID=>({ID,Base:'https://api.deepseek.com/v1',Model:'demo',Name:ID,Protocol:'chat'}))
 const packet={InstanceReady:true,Configs,Relays,Chats:[],Models:[],State:{Projects:[{ID:'p'}]}}
 window.receiveWorkspace(packet)
 vm.create('p')
 vm.openAgentHub()
 vm.chooseProvider('API')
 vm.hubSearch='deepseek'
 assert.equal(vm.railGroups.find(g=>g.id==='API').items.length,2)
 assert.equal(vm.railGroups.some(g=>g.id==='Claude Code'),false)
 assert.doesNotMatch((await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0],/Reviewer/)
 vm.hubSearch=''
 vm.chooseProvider('Codex')
 await vm.addHubAccount()
 const added=actions.find(a=>a.Action==='addLoginProfile')
 vm.instances.receive({...packet,Changed:added.SendID,Configs:[...Configs,added.Config]})
 assert.ok(actions.some(a=>a.Action==='loginProfile' && a.Request.Profile===added.Config.Name))
 vm.openAddView('API')
 vm.relay.key='fake-one'
 vm.relay.addExtraKey()
 vm.relay.updateExtraKey(0,'fake-extra')
 vm.relay.applyPreset(Relays[0].Base)
 assert.equal(vm.relay.key,'')
 assert.equal(vm.relay.extraKeys.length,0)
 const relayHtml=await renderPanel(vm)
 assert.match(relayHtml,/API 密钥[\s\S]*添加额外密钥[\s\S]*relayModelField[\s\S]*测试调用/)
 assert.doesNotMatch(relayHtml,/relayAdvanced/)
 assert.equal(vm.relay.effortLevelsFor({Protocol:'messages',Model:'custom'}).length,0)
 assert.ok(vm.relay.effortLevelsFor({Protocol:'responses',Model:'custom'}).includes('high'))
 vm.relay.key='fake-primary'
 await vm.relay.submit('saveRelay',vm.relay.form)
 assert.equal(actions.at(-1).Relay.Key,'fake-primary')
 assert.equal(vm.relay.key,'')
})

test('额度切换仅影响新会话，跳过过期、满载和未确认账号',()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'One'},{Name:'Two',Model:'demo',Limit:1}]
 const status=Remaining=>({Login:'已登录',CheckedAt:Math.floor(Date.now()/1000),Windows:[{Remaining,ResetsAt:0}]})
 window.receiveWorkspace({InstanceReady:true,Configs,Chats:[],Models:[],State:{Projects:[{ID:'p'}]},Health:{One:status(0),Two:status(80)}})
 const i=vm.instances
 vm.create('p')
 const original=vm.active
 assert.equal(original.Profile,'One')
 i.autoSwitch=true
 vm.create('p')
 assert.equal(vm.active.Profile,'Two')
 assert.equal(vm.active.Model,'demo')
 assert.equal(original.Profile,'One')
 i.running.Two=1
 assert.equal(i.newSessionProfile(),'One')
 i.running.Two=0
 i.health.Two.CheckedAt-=310
 assert.equal(i.newSessionProfile(),'One')
 i.health.Two=status(50)
 i.health.One.Windows[0].ResetsAt=1
 assert.equal(i.newSessionProfile(),'One')
})

test('Agent 管理保留排队账号的登录保护',async()=>{
  const {vm,window}=panel()
  const Chats=[{ID:1,Profile:'Blue',Status:'等待中',Messages:[]}]
  window.receiveWorkspace({InstanceReady:true,Configs:[{Name:'Blue'}],Chats,State:{Projects:[]},Health:{Blue:{Login:'未登录'}}})
  vm.openAgentHub()
  assert.equal(vm.codexAccounts[0].queued,true)
  assert.match(await renderPanel(vm),/<button [^>]*disabled[^>]*title="任务结束后可登录"[^>]*>\s*登录\s*<\/button>/)
})

test('Agent 管理常用按钮直接平铺无三点菜单，异常提供重试与登录双入口',async()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'Blue',Home:'D:/blue'},{Name:'Red',Home:'D:/red'}]
 const Chats=['待确认','失败'].map((Status,i)=>({ID:'task'+i,Profile:'Blue',Title:'任务'+i,Project:'p',Status,Messages:[]}))
 window.receiveWorkspace({InstanceReady:true,Configs,Chats,Models:[],State:{Projects:[{ID:'p',Name:'项目'}]},
   Health:{Blue:{Login:'已登录（ChatGPT）'},Red:{Login:'未登录'}}})
 vm.openAgentHub()
 const [blue,red]=vm.codexAccounts
 assert.equal(blue.loggedIn,true)
 assert.equal(red.needsLogin,true)
 const blueHtml=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
 assert.match(blueHtml,/已登录（ChatGPT）/)
 assert.match(blueHtml,/重新登录[\s\S]*退出登录/)
 assert.equal((blueHtml.match(/class="removeAccount"/g)||[]).length,1)
 assert.doesNotMatch(blueHtml,/taskList|taskToggle|accountConfigPanel|accountMoreBtn|accountMoreMenu|cliEnvBar|cliEnvCard|<dialog/)
 await vm.selectRailItem(vm.railGroups[0].items[1])
 const redHtml=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
 assert.match(redHtml,/detailAlertBanner[\s\S]*此账号尚未登录[\s\S]*重试[\s\S]*登录/)
 assert.doesNotMatch(redHtml,/退出登录/)
 window.receiveWorkspace({InstanceReady:true,Configs,Chats,Models:[],State:{Projects:[{ID:'p',Name:'项目'}]},
   Diagnostics:[{Agent:'Codex',Installed:true,Version:'0.179.0',Path:'C:/codex.exe',Error:'诊断超时'}]})
 const warn=await renderPanel(vm)
 assert.equal(vm.cliEnvOpen,undefined)
 assert.match(warn,/class="diagNotice"[\s\S]*诊断超时[\s\S]*重新检查/)
 assert.equal(warn.match(/诊断超时/g)?.length,1)
 assert.match(warn,/class="cliVersionBar"[\s\S]*Codex[\s\S]*v0\.179\.0[\s\S]*检查更新/)
 assert.doesNotMatch(warn,/C:\/codex\.exe|程序位置|cliEnvCard|cliFooterToggle/)
})

test('提供商管理区分当前账号与默认值，空闲 CLI 会话外置切换走原位暂存且不改动历史快照',async()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'Blue',Home:'D:/blue'},{Name:'Red',Disabled:true},{Name:'Review',Claude:true,Model:'sonnet'}]
 const packet={InstanceReady:true,Configs,Chats:[],Models:[],State:{Projects:[{ID:'p',Name:'项目'}]}}
 window.receiveWorkspace(packet)
 vm.create('p')
 vm.openAgentHub()
 assert.equal(vm.codexAccounts.find(a=>a.current).id,'Blue')
 const list=await renderPanel(vm)
 assert.doesNotMatch(list,/class="accountBadge current">当前会话<\/small>|class="accountBadge default"[^>]*>默认<\/small>/)
 assert.doesNotMatch(list,/用此账号新建会话|>使用此账号</)
 vm.agentHubOpen=false
 vm.selectComposerAccount('Codex','Red')
 assert.equal(vm.active.Profile,'Blue')
 assert.equal(vm.claudeAccounts.some(a=>a.current),false)
 vm.selectComposerAccount('Claude Code','Review')
 assert.equal(vm.active.Lead,'Claude Code')
 assert.equal(vm.draft.claude,'sonnet')
 const saved={...vm.active,Status:'已完成',Messages:[{User:true,Body:'hello'}]}
 window.receiveWorkspace({...packet,Chats:[saved],Selected:saved.ID})
 vm.selectComposerAccount('Codex','Blue')
 assert.equal(vm.active.ID,saved.ID)
 assert.equal(vm.activeLead,'Codex')
 assert.equal(vm.instances.selected,'Blue')
 assert.deepEqual({...vm.pendingSwitch},{lead:'Codex',profile:'Blue'})
 assert.equal(saved.Lead,'Claude Code')
 vm.cancelPendingSwitch()
 assert.equal(vm.pendingSwitch,undefined)
 assert.equal(vm.activeLead,'Claude Code')
})

test('供应商首次使用从对话直接登录，授权期间不发送或清空原稿',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[],ModelError:'还没有模型'}
 window.receiveWorkspace({...packet,MissingCLI:['Codex']})
 vm.create('p')
 vm.draft.text='hello'
 assert.equal(vm.composerAction.disabled,true)
 const html=await renderPanel(vm)
 assert.match(html,/Codex 尚未连接[\s\S]*开始使用/)
 assert.doesNotMatch(html,/安装或选择路径|未找到 Codex CLI|还没有模型/)
 window.receiveWorkspace(packet)
 assert.equal(vm.accountIssue.provider,'Codex')
 const loginHtml=await renderPanel(vm)
 assert.match(loginHtml,/登录 Codex 后即可开始对话/)
 assert.doesNotMatch(loginHtml.match(/class="chipBtn modelTrigger[^]*?<\/button>/)[0],/accountSwitchWarnDot| title=/)
 vm.connectFromChat('Codex')
 const empty=await renderPanel(vm)
 assert.doesNotMatch(empty,/使用已有目录|已有配置目录的绝对路径|账号标识|accountEditorForm/)
 await vm.connectProvider()
 assert.equal(actions.filter(a=>a.Action==='addLoginProfile').length,1)
 const cmd=actions.find(a=>a.Action==='addLoginProfile')
 const name=cmd.Config.Name
 assert.equal(cmd.Config.Home,'')
 window.receiveWorkspace({...packet,Changed:cmd.SendID-1})
 assert.ok(!actions.some(a=>a.Action==='loginProfile'))
 const saved={...packet,Changed:cmd.SendID,Configs:[{Name:name,Home:'D:/mock'}]}
 window.receiveWorkspace(saved)
 window.receiveWorkspace({...saved,Health:{[name]:{Checking:true,Authenticating:true,Login:'等待浏览器登录'}}})
 assert.equal(actions.filter(a=>a.Action==='loginProfile').length,1)
 assert.equal(vm.composerAction.disabled,true)
 vm.send(vm.active)
 assert.ok(!actions.some(a=>a.Action==='send'))
 assert.equal(vm.draft.text,'hello')
 window.receiveWorkspace({...saved,Health:{[name]:{Login:'未登录'}}})
 assert.equal(vm.accountIssue.login,name)
 assert.equal(vm.composerAction.disabled,true)
 assert.match(await renderPanel(vm),/Codex 账号未登录/)
 window.receiveWorkspace({...saved,Health:{[name]:{Login:'已登录'}},Models:[{Model:'demo'}],ModelError:''})
 await vue.nextTick()
 assert.equal(vm.agentHubOpen,false)
 assert.equal(vm.draft.text,'hello')
 assert.equal(vm.models[0].Model,'demo')
 assert.equal(vm.composerAction.disabled,false)
 vm.send(vm.active)
 assert.equal(actions.find(a=>a.Action==='send').Request.Lead,'Codex')
})

test('Codex 已有多个账号时统一添加入口仍可用并展示全部 3 种方式，达到 64 上限后隐藏',async()=>{
 const {vm,window,actions}=panel()
 const existing=[
  {Name:'Codex',Label:'工作',Home:'D:/codex-1'},
  {Name:'Codex2',Label:'个人',Home:'D:/codex-2'},
 ]
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:existing,Health:{Codex:{Login:'已登录'},Codex2:{Login:'已登录'}}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 assert.equal(vm.instances.canAdd,true)
 assert.equal(vm.instances.canMountExisting,true)
 const hubBefore=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
 assert.equal(hubBefore.split('class="railAddSelect"').length - 1, 1)
 assert.doesNotMatch(hubBefore,/railAddBtn/)
 assert.match(hubBefore,/<option value="Codex"/)
 vm.hubSearch='无匹配账号'
 assert.ok(vm.addGroups.some(group=>group.id==='Codex'))
 const select={value:'Codex'}
 await vm.onRailAddClick(select)
 assert.equal(select.value,'')
 vm.hubSearch=''
 const hubAdd=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
 assert.match(hubAdd,/class="addModeGrid threeCol"[\s\S]*登录官方账号[\s\S]*填 API Key \/ 中转站[\s\S]*导入 \.codex 目录/)
 await vm.addHubAccount()
 const cmd=actions.find(a=>a.Action==='addLoginProfile')
 assert.ok(cmd)
 assert.equal(cmd.Config.Name,'Codex3')
 assert.equal(cmd.Config.Home,'')
 assert.equal(cmd.Config.Claude,false)
 window.receiveWorkspace({...packet,Changed:cmd.SendID,Configs:[...existing,{...cmd.Config,Home:'D:/codex-3'}]})
 assert.equal(actions.filter(a=>a.Action==='loginProfile' && a.Request.Profile==='Codex3').length,1)
 assert.equal(vm.hubView.kind,'profile')
 assert.equal(vm.hubView.id,'Codex3')
 const full=Array.from({length:64},(_,i)=>({Name:'Codex'+(i+1),Home:'D:/c'+(i+1)}))
 window.receiveWorkspace({...packet,Configs:full})
 assert.equal(vm.instances.canAdd,false)
 assert.equal(vm.instances.canMountExisting,false)
 const hubFull=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0].replace(/<!--[\s\S]*?-->/g,'')
 assert.doesNotMatch(hubFull,/<option value="Codex"/)
})

test('首次连接只有匹配的安装成功回执能继续登录，重发和过期消息无效',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[],MissingCLI:['Codex']}
 window.receiveWorkspace(packet)
 vm.create('p')
 vm.draft.text='保留内容'
 window.confirm=()=>true
 vm.connectFromChat('Codex')
 await vm.connectProvider()
 await vue.nextTick()
 const install=actions.filter(a=>a.Action==='installCLI')
 assert.equal(install.length,1)
 const CLISeq=install[0].SendID
 assert.ok(CLISeq>0)
 const result={...packet,MissingCLI:[],CLIAgent:'Codex',CLISeq}
 window.receiveWorkspace({...result,CLISeq:CLISeq-1})
 await vue.nextTick()
 assert.equal(vm.installRequest,CLISeq)
 window.receiveWorkspace({...result,CLIBusy:'installCLI'})
 await vue.nextTick()
 assert.ok(!actions.some(a=>a.Action==='addLoginProfile'))
 window.receiveWorkspace(result)
 await vue.nextTick()
 window.receiveWorkspace(result)
 await vue.nextTick()
 assert.equal(vm.installRequest,0)
 const add=actions.filter(a=>a.Action==='addLoginProfile')
 assert.equal(add.length,1)
 const account=add[0].Config
 const saved={...result,Changed:add[0].SendID,Configs:[account]}
 window.receiveWorkspace(saved)
 await vue.nextTick()
 assert.equal(actions.filter(a=>a.Action==='loginProfile').length,1)
 assert.equal(vm.agentHubOpen,true)
 window.receiveWorkspace({...saved,Health:{[account.Name]:{Login:'已登录（ChatGPT）'}}})
 await vue.nextTick()
 assert.equal(vm.agentHubOpen,false)
 assert.equal(vm.draft.text,'保留内容')
 assert.ok(!actions.some(a=>a.Action==='send'))
})

test('首次连接取消、失败、关闭页面和切换提供商都不继续登录',async()=>{
 for(const kind of ['cancel','fail','close','switch','agent','missing']){
   const {vm,window,actions}=panel()
   const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[],MissingCLI:['Codex']}
   window.receiveWorkspace(packet)
   vm.openAgentHub()
   window.confirm=()=>kind!=='cancel'
   await vm.connectProvider()
   const install=actions.find(a=>a.Action==='installCLI')
   if(kind==='cancel')assert.equal(install,undefined)
   else assert.ok(install)
   if(kind==='close'){vm.agentHubOpen=false;vm.openAgentHub()}
   if(kind==='switch'){vm.chooseProvider('Claude Code');vm.chooseProvider('Codex')}
   window.receiveWorkspace({...packet,CLISeq:install?.SendID,CLIAgent:kind==='agent'?'Claude Code':'Codex',
     MissingCLI:kind==='missing'?['Codex']:[],CLIMessage:kind==='fail'?'下载中断':''})
   await vue.nextTick()
   assert.equal(vm.installRequest,0,kind)
   assert.ok(!actions.some(a=>['addLoginProfile','loginProfile','openCLI'].includes(a.Action)),kind)
 }
})

test('首次连接识别已有登录，手动打开和中途换页不自动关闭',async()=>{
 const {vm,window,actions}=panel()
 const p={Name:'Work',Home:'D:/work'}
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[p]}
 const logged={...packet,Health:{Work:{Login:'已登录'}}}
 window.receiveWorkspace({...packet,MissingCLI:['Codex']})
 window.confirm=()=>true
 vm.create('p')
 await vm.connectFromChat('Codex')
 const CLISeq=actions.find(a=>a.Action==='installCLI').SendID
 window.receiveWorkspace({...packet,CLIAgent:'Codex',CLISeq})
 await vue.nextTick()
 assert.equal(actions.filter(a=>a.Action==='probeProfile').length,1)
 window.receiveWorkspace({...logged,CLISeq,CLIAgent:'Codex'})
 await vue.nextTick()
 assert.ok(!actions.some(a=>a.Action==='loginProfile'||a.Action==='addLoginProfile'))
 assert.equal(vm.agentHubOpen,false)
 vm.openAgentHub()
 window.receiveWorkspace(logged)
 await vue.nextTick()
 assert.equal(vm.agentHubOpen,true)
 vm.agentHubOpen=false
 window.receiveWorkspace({...packet,Health:{Work:{Login:'未登录'}}})
 await vm.connectFromChat('Codex','Work')
 assert.equal(actions.filter(a=>a.Action==='loginProfile').length,1)
 vm.chooseProvider('Claude Code')
 window.receiveWorkspace(logged)
 await vue.nextTick()
 assert.equal(vm.hubProvider,'Claude Code')
 assert.equal(vm.agentHubOpen,true)
})

test('同提供商存在授权中的账号时阻止并发新增，切换到 Claude Code 仍可独立添加',async()=>{
 const {vm,window,actions}=panel()
 const existing=[{Name:'Codex',Home:'D:/a'}]
 const packet={State:{Projects:[{ID:'p'}]},InstanceReady:true,Chats:[],Configs:existing,Health:{Codex:{Login:'等待浏览器登录',Checking:true,Authenticating:true}}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 await vm.addHubAccount()
 assert.equal(actions.filter(a=>a.Action==='addLoginProfile').length,0)
 vm.chooseProvider('Claude Code')
 await vm.addHubAccount()
 const other=actions.find(a=>a.Action==='addLoginProfile')
 assert.ok(other)
 assert.equal(other.Config.Claude,true)
 assert.equal(other.Config.Home,'')
})

test('账号管理移除前确认并重新检查任务，删除 API 只提交标识',async()=>{
 const {vm,window,actions}=panel()
 const Configs=[{Name:'A',Label:'工作',Home:'D:/mock'}]
 const Relays=[{ID:'demo',Name:'API 工作',Base:'https://example.invalid',Protocol:'chat',Model:'demo'}]
 const packet={State:{Projects:[]},InstanceReady:true,Chats:[],Configs,Relays,Health:{A:{Login:'已登录'}}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 const row=vm.codexAccounts[0]
 window.confirm=()=>false
 await vm.removeDirectoryAccount(row)
 window.confirm=()=>{window.receiveWorkspace({...packet,Running:{A:1}});return true}
 await vm.removeDirectoryAccount(row)
 assert.ok(!actions.some(a=>a.Action==='removeProfile'))
 window.receiveWorkspace(packet)
 window.confirm=message=>message.includes('工作')
 await vm.removeDirectoryAccount(row)
 assert.equal(actions.find(a=>a.Action==='removeProfile').Config.Name,'A')
 window.receiveWorkspace({...packet,Configs:[],Changed:vm.instances.saving})
 vm.chooseProvider('API')
 await vm.removeRelayAccount(vm.selectedRelay)
 assert.deepEqual({...actions.find(a=>a.Action==='deleteRelay').Relay},{ID:'demo'})
})

test('首次连接 Antigravity 只在确认未登录后引导浏览器授权，登录后回到草稿',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:[{ID:'p'}]},InstanceReady:true,Chats:[],Configs:[],AgyNeedsLogin:true,AgyError:'请先登录 Antigravity'}
 window.receiveWorkspace(packet)
 vm.create('p','','',false,'Antigravity')
 vm.draft.text='继续写'
 assert.equal(vm.accountIssue.login,'')
 vm.connectFromChat('Antigravity')
 await vue.nextTick()
 assert.equal(actions.filter(a=>a.Action==='openCLI').length,1)
 window.receiveWorkspace({...packet,CLIAgent:'Antigravity',CLIBusy:'openCLI'})
 assert.equal(vm.composerAction.disabled,true)
 window.receiveWorkspace({...packet,AgyNeedsLogin:false,AgyChecking:true,AgyError:''})
 await vue.nextTick()
 assert.equal(vm.agentHubOpen,true)
 window.receiveWorkspace({...packet,AgyNeedsLogin:false,AgyCurrent:'a',AgyError:'',AgyCatalog:{Models:['demo']}})
 await vue.nextTick()
 assert.equal(vm.agentHubOpen,false)
 assert.equal(vm.draft.text,'继续写')
 assert.ok(!actions.some(a=>a.Action==='send'))
})

test('供应商管理刷新模型及重选路径后沿用当前账号',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[{Name:'one'},{Name:'two'}]}
 window.receiveWorkspace(packet)
 vm.create('p')
 vm.instances.choose('two',false)
 await vue.nextTick()
 actions.length=0
 await vm.refreshAgentHub(vm.instances.selected)
 assert.equal(actions[0].Action,'instanceModels')
 assert.equal(actions[0].Request.Profile,'two')
 await vm.refreshAgentHub('two','Antigravity')
 assert.equal(actions.at(-2).Action,'refreshAgyModels')
 vm.globalSettings.agent.cliPaths={Codex:'D:/old/codex.exe','Claude Code':'D:/other/claude.exe'}
 await vm.restoreAgent('Codex')
 assert.equal(vm.globalSettings.agent.cliPaths.Codex,undefined)
 assert.equal(vm.globalSettings.agent.cliPaths['Claude Code'],'D:/other/claude.exe')
 assert.equal(actions.at(-1).Action,'refreshCLI')
 assert.equal(actions.at(-1).Request.Profile,'two')
})

test('供应商空目录只提供开始使用，首次安装确认，更新直接执行',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[],MissingCLI:['Codex','Claude Code','Antigravity']}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 const html=await renderPanel(vm)
 assert.match(html,/开始使用 Codex[\s\S]*将安装官方组件[\s\S]*class="primaryBtn sm"[^>]*>\s*开始使用\s*<\/button>/)
 assert.doesNotMatch(html,/选择本地 \.exe|重新检测|官网下载|aria-label="搜索账号"/)
 window.confirm=()=>false
 await vm.connectProvider()
 assert.equal(vm.installRequest,0)
 assert.ok(!actions.some(a=>a.Action==='installCLI'))
 window.confirm=msg=>msg.includes('Windows 程序包管理器') && msg.includes('Codex') && msg.includes('许可协议')
 await vm.manageCLI('Codex','installCLI')
 assert.equal(actions.at(-1).Action,'installCLI')
 vm.chooseProvider('Codex')
 window.receiveWorkspace({...packet,MissingCLI:[],CLIUpdate:true,CLIAgent:'Codex',CLIMessage:'1.2.0 → 1.2.1'})
 assert.match(await renderPanel(vm),/class="textBtn cliUpdateBtn"[^>]*title="更新至 v1\.2\.1"[^>]*>\s*立即更新\s*<\/button>/)
 window.confirm=()=>assert.fail('更新无需确认')
 await vm.manageCLI('Codex','updateCLI')
 assert.equal(actions.at(-1).Action,'updateCLI')
})

test('API 备用账号仅在回复旁标明，未写入回答正文',async()=>{
 const {vm,window}=panel()
 const a={ID:'a',Name:'主账号',Base:'https://example.invalid',Model:'a',Protocol:'chat'}
 const Messages=[{User:true,Label:'你',Body:'你好'},{User:false,Label:'API · 回答',Body:'收到',Fallback:'备用 · b'}]
 const s={...vm.active,Lead:'API',RelayID:'a',Status:'已完成',Messages}
 window.receiveWorkspace({State:{Projects:[{ID:'p'}]},Chats:[s],Selected:s.ID,Relays:[a]})
 assert.match(await renderPanel(vm),/本轮使用备用账号 · 备用 · b/)
 assert.equal(vm.active.Messages[1].Body,'收到')
})

test('供应商管理未安装仅保留自动安装与失败兜底，已安装标题栏仅展示版本与检查更新',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:vm.projects},Chats:[],InstanceReady:true,MissingCLI:['Antigravity'],Diagnostics:[{Agent:'Codex',Version:'1.2.3',Installed:true,Path:'D:/bin/codex.exe',ServiceHost:'chatgpt.com'}]}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 vm.chooseProvider('Antigravity')
 const missing=await renderPanel(vm)
 assert.match(missing,/开始使用 Antigravity[\s\S]*将安装官方组件[\s\S]*class="primaryBtn sm"[^>]*>\s*开始使用\s*<\/button>/)
 assert.doesNotMatch(missing,/选择本地 \.exe|重新检测|官网下载/)
 window.receiveWorkspace({...packet,CLIAgent:'Antigravity',CLIMessage:'系统不支持自动安装'})
 assert.match(await renderPanel(vm),/系统不支持自动安装[\s\S]*重试[\s\S]*官网下载/)
 await vm.manageCLI('Antigravity','downloadCLI')
 assert.equal(actions.at(-1).Request.Lead,'Antigravity')
 vm.chooseProvider('Codex')
 const ready=await renderPanel(vm)
 assert.match(ready,/cliVersionBar[\s\S]*v1\.2\.3[\s\S]*检查更新[\s\S]*登录官方账号[\s\S]*填 API Key \/ 中转站/)
 assert.doesNotMatch(ready,/cliEnvBar|cliEnvCard|cliEnvAdvice|cliFooterToggle|cliHostPill|cliCustomBadge|程序位置|chatgpt\.com|D:\/bin\/codex\.exe|选择本地 \.exe/)
})

test('供应商管理在保存前获取模型并保留本次密钥，关闭时清空',async()=>{
 const {vm,actions}=panel()
 vm.openAgentHub()
 vm.chooseProvider('API')
 const r=vm.relay
 r.edit()
 r.key='fake-model-key'
 await r.submit('listRelayModels',r.form)
 const cmd=actions.find(a=>a.Action==='listRelayModels')
 assert.equal(cmd.Relay.Key,'fake-model-key')
 r.receive({RelaySeq:cmd.SendID,RelayModels:['test/model'],RelayNotice:'1 个模型'})
 assert.equal(r.models[0],'test/model')
 assert.equal(r.key,'fake-model-key')
 assert.match(await renderPanel(vm),/可用模型/)
 r.cancel()
 assert.equal(r.key,'')
 assert.equal(r.models.length,0)
})

test('API 账号切换预设清除旧密钥和模型，已有账号锁定地址',()=>{
 const {vm}=panel()
 const r=vm.relay
 r.edit()
 r.key='test'
 r.form.Model='old'
 r.applyPreset('https://api.deepseek.com/v1')
 assert.equal(r.form.Base,'https://api.deepseek.com/v1')
 assert.equal(r.key,'')
 assert.equal(r.form.Model,'')
 r.edit({...r.form,ID:'saved'})
 r.applyPreset('')
 assert.equal(r.form.Base,'https://api.deepseek.com/v1')
})

test('提供商切换只显示对应账号，编辑中保护草稿',async()=>{
 const {vm,window}=panel()
 vm.instances.ready=true
 vm.instances.configs=[{Name:'A1',Model:'demo'},{Name:'B2',Claude:true}]
 vm.openAgentHub()
 assert.match(await renderPanel(vm),/detailHeroCard[\s\S]*账号名称 · A1/)
 vm.chooseProvider('Claude Code')
 assert.equal(vm.instances.group[0].Name,'B2')
 assert.doesNotMatch((await renderPanel(vm)).replace(/<!--[\s\S]*?-->/g,''),/账号名称 · A1/)
 vm.chooseProvider('API')
 assert.equal(vm.relay.open,true)
 await vue.nextTick()
 assert.match(await renderPanel(vm),/添加账号/)
 vm.relay.key='draft-key'
 window.confirm=()=>false
 await vm.chooseProvider('Codex')
 assert.equal(vm.relay.open,true)
 vm.relay.key=''
 vm.chooseProvider('Codex')
 assert.equal(vm.relay.open,false)
 assert.equal(vm.relay.form,undefined)
})

test('归档入口可检索和恢复旧对话，返回时保留原草稿', () => {
  const {vm,push}=panel()
  const initial=vm.current
  const row={ID:9,Project:'p',Title:'历史记录',Status:'已归档',Lead:'Codex'}
  push([row])
  assert.equal(vm.archiveCount,1)
  assert.equal(vm.visible('p').some(s=>s.ID===9),false)
  vm.toggleArchive()
  assert.equal(vm.current,9)
  vm.query='无匹配'
  vm.reconcile()
  assert.equal(vm.filteredProjects.length,0)
  vm.toggleArchive()
  assert.equal(vm.current,initial)
  vm.toggleArchive()
  push([{...row,Status:'已完成'}])
  assert.equal(vm.filter,'全部')
  assert.equal(vm.current,9)
  assert.equal(vm.archiveCount,0)
})

test('会话行只操作本行，运行时隐藏按钮，已归档时只提供恢复', () => {
  const html=require('./template.cjs')()
  const actions=html.match(/<div v-if="[^"]+" class="sessionActions">[\s\S]*?<\/div>/)[0]
  const render=vue.compile(actions)
  const calls=[]
  const s={ID:9,Title:'历史记录',Status:'已完成'}
  // 隐藏操作时 Vue 返回注释节点。
  function buttons() {
    const node=render({s,editingSession:0,providers:new Set([9]),busy:()=>s.Status==='进行中',
      command:(action,id)=>calls.push([action,id])},[])
    return node.type===vue.Comment ? [] : node.children.filter(v=>v.type==='button')
  }
  buttons().forEach(button=>button.props.onClick())
  s.Status='进行中'
  assert.equal(buttons().length,0)
  s.Status='已归档'
  buttons().forEach(button=>button.props.onClick())
  assert.deepEqual(calls,[['pin',9],['archive',9],['restore',9]])
})

test('会话菜单直接删除需确认，运行中只可停止', async () => {
  const {vm,push,actions,window}=panel()
  const row={...vm.active,ID:42,SendID:9,Status:'已完成'}
  push([row])
  await vue.nextTick()
  const open=()=>vm.openSessionContextMenu({clientX:30,clientY:40},row)
  open()
  const labels=()=>Array.from(vm.ctxMenu.items.filter(i=>!i.divider),i=>i.label)
  assert.deepEqual(labels(),['重命名','归档会话','删除会话'])
  const remove=vm.ctxMenu.items.at(-1)
  window.confirm=()=>false
  const count=actions.length
  await remove.run()
  assert.equal(actions.length,count)
  window.confirm=()=>true
  await remove.run()
  assert.equal(actions.at(-1).Action,'delete')
  assert.equal(actions.at(-1).ID,42)
  assert.equal(actions.at(-1).SendID,9)
  row.Status='等待中'
  open()
  assert.deepEqual(labels(),['停止任务'])
})

test('项目内置顶会话优先，菜单操作使用目标会话编号', () => {
  const {vm,push,actions,sandbox}=panel()
  const row={ID:9,Project:'p',Title:'历史记录',Status:'已完成',Lead:'Codex',Pinned:true}
  push([{...row,ID:10,Pinned:false},row])
  assert.equal(vm.visible('p')[0].ID,9)
  vm.openSessionContextMenu({clientX:30,clientY:40},row)
  assert.deepEqual(Array.from(vm.ctxMenu.items.filter(i=>!i.divider),i=>i.label),['重命名','归档会话','删除会话'])
  vm.ctxMenu.items.find(item=>item.label==='归档会话').run()
  assert.equal(actions.at(-1).Action,'archive')
  assert.equal(actions.at(-1).ID,9)
  vm.startRename({...row,Status:'已归档'})
  assert.equal(vm.editingSession,0)
  sandbox.document={querySelector:()=>null}
  vm.startRename(row)
  assert.equal(vm.editingSession,9)
  assert.equal(vm.sessionName,row.Title)
  vm.sessionName=' 新标题 '
  vm.finishRename(row)
  assert.equal(actions.at(-1).Request.Prompt,'新标题')
})

test('输入框 Codex 模型按钮显示模型名或默认模型，回复标题保留账号名称', async () => {
  const {vm}=panel()
  vm.active.Lead='Codex'
  vm.active.Profile='Codex3'
  vm.draft.model='gpt-5'
  vm.active.Messages=[{Body:'完成',Label:'Codex · 回答'}]
  for (const [Label,expected] of [['','Codex'],[' 工作号 ','工作号'],['   ','Codex']]) {
    vm.instances.configs=[{Name:'Codex3',Label}]
    const html=await renderPanel(vm)
    assert.equal(html.match(/class="agentName">([^<]+)/)[1],expected)
    const button=html.match(/class="chipBtn modelTrigger[^]*?<\/button>/)[0]
    assert.equal(button.match(/title="([^"]+)"/)[1],(Label.trim()||'Codex3')+' · 访问权限：审核')
    assert.doesNotMatch(button,/accountSwitchLabel|modelTriggerSep/)
    assert.equal(button.match(/class="modelTriggerName">([^<]+)/)[1],'GPT-5')
    assert.doesNotMatch(button,/permissionBadge|miniNum/)
  }
  vm.draft.model=''
  const defaultBtn=(await renderPanel(vm)).match(/class="chipBtn modelTrigger[^]*?<\/button>/)[0]
  assert.equal(defaultBtn.match(/class="modelTriggerName">([^<]+)/)[1],'默认模型')
  assert.doesNotMatch(defaultBtn,/permissionBadge|miniNum/)
  vm.active.Lead='Claude Code'
  const claudeBtn=(await renderPanel(vm)).match(/class="chipBtn modelTrigger[^]*?<\/button>/)[0]
  assert.equal(claudeBtn.match(/class="modelTriggerName">([^<]+)/)[1],'Claude Sonnet')
  assert.match(claudeBtn,/agentIcon sm/)
  vm.active.Lead='Antigravity'
  const agyBtn=(await renderPanel(vm)).match(/class="chipBtn modelTrigger[^]*?<\/button>/)[0]
  assert.equal(agyBtn.match(/class="modelTriggerName">([^<]+)/)[1],'默认模型')
  assert.match(agyBtn,/agentIcon sm/)
  vm.active.Lead='Codex'
  vm.active.Messages=[{Body:'开始',Label:'你',User:true}]
  vm.active.Status='进行中'
  vm.instances.configs=[{Name:'Codex3',Label:'工作号'}]
  assert.match(await renderPanel(vm),/class="agentName"[^>]*>工作号</)
})

test('侧栏模型图标优先显示执行记录，缺失时标注会话配置', async () => {
  const {vm,push}=panel()
  const s={...vm.active,ID:77,Lead:'Codex',Model:'gpt-5',Actual:'Claude Code · opus high',Status:'已完成'}
  push([s])
  assert.match(await renderPanel(vm),/sessionModel"[^>]*data-agent="Claude Code"[^>]*title="Claude Code · opus high"[^>]*><svg/)
  assert.equal(vm.sessionModelIcon({...s,Actual:''}).title,'会话配置：Codex · gpt-5')
})

test('侧栏完成提醒在主动查看后清除，新一轮完成再次提醒', async () => {
  const {vm,push,window}=panel()
  let stored
  window.localStorage={setItem(key,value){if(key==='orvix.pendingView.v1') stored=JSON.parse(value)}}
  const done={...vm.active,ID:77,Status:'已完成',SendID:1,Pinned:true}
  push([done])
  assert.match(await renderPanel(vm),/已完成，已查看/)
  const running={...done,Status:'进行中',SendID:2}
  push([running]);vm.select(running)
  const result={...running,Status:'已完成'}
  push([result])
  assert.deepEqual(stored,[77])
  assert.match(await renderPanel(vm),/已完成，未查看/)
  vm.select(result);push([result])
  assert.deepEqual(stored,[])
  assert.doesNotMatch(await renderPanel(vm),/已完成，未查看/)
  push([{...result,SendID:3}])
  assert.deepEqual(stored,[77])
})

test('对话页查看只清除当前已完成会话的提醒', () => {
  const {vm,push}=panel()
  const first={...vm.active,ID:77,Status:'进行中',SendID:2}
  const other={...first,ID:78}
  push([first,other])
  vm.select(first)
  vm.markSessionViewed(vm.active)
  assert.ok(vm.pendingView.has(77))
  const done={...first,Status:'已完成'}
  push([done,{...other,Status:'已完成'}])
  vm.markSessionViewed(vm.active)
  assert.deepEqual([...vm.pendingView],[78])
  assert.equal(vm.active.ID,77)
})

test('侧栏显示运行时长，进展与命令在同一回复标题下', async () => {
  const {vm,push}=panel()
  const s={...vm.active,ID:77,Title:'检查目录',Lead:'Codex',Status:'进行中',Started:Date.now()-83500,
    Activities:[{ID:'n',Kind:'commentary',Detail:'先检查目录结构'},
      {ID:'c',Kind:'command',Status:'running',Title:'列出项目文件',Detail:'dir'}]}
  push([s]);vm.select(s)
  const html=await renderPanel(vm)
  assert.ok(/class="sessionSubTag" data-status="进行中"[^>]*>进行中 01:23/.test(html))
  assert.match(html,/class="replyTime live"[^>]*>01:23<\/small>/)
  assert.ok(/class="agentHead"[\s\S]*?先检查目录结构[\s\S]*?列出项目文件/.test(html))
  assert.ok(!html.includes('class="typingRow"'))
  push([{...s,Status:'已完成',Activities:[],LastMessageAt:Date.now()}])
  const done=await renderPanel(vm)
  assert.ok(!done.includes('进行中 01:23'))
  assert.ok(done.includes('class="sessionDone"'))
  assert.ok(done.includes('class="sessionSubTag">刚刚'))
  assert.ok(!done.includes('Agent 任务 · 已完成'))
})

test('单条追加使用紧凑预览，暂停后显示恢复操作并保护输入中的草稿',async()=>{
  const {vm,push}=panel()
  const item={ID:12,Prompt:'先检查依赖\n再验证构建'}
  const s={...vm.active,ID:76,Lead:'Codex',Status:'进行中',SendID:1,Follows:[item]}
  push([s]);vm.select(s)
  const html=await renderPanel(vm)
  assert.match(html,/排队中 · 等待本轮完成/)
  assert.ok(!html.includes('class="followHead"'))
  assert.match(html,/<details class="followText">[\s\S]*先检查依赖\n再验证构建/)
  push([{...s,Status:'已完成',Follows:[{...item,Paused:true}]}])
  vm.draft.text='保留草稿'
  const paused=await renderPanel(vm)
  assert.match(paused,/followPaused">已暂停[\s\S]*继续发送/)
  assert.match(paused,/disabled[^>]*aria-label="将第 1 条消息移回输入框"/)
  assert.ok(!paused.includes('class="followBadge"'))
})

test('对话提示和丢弃确认跟随输入框，失联项目仍保留提示',async()=>{
  const {vm,push}=panel()
  for(const [Messages,Detached] of [[[],false],[[{User:true,Body:'你好'}],false],[[],true]]){
    const s={...vm.active,ID:76,Lead:'Codex',Status:'完成',Messages,Detached}
    push([s]);vm.select(s)
    vm.notice='提示位置测试'
    vm.deleting=vm.current
    const html=await renderPanel(vm)
    assert.equal(html.split('提示位置测试').length,2)
    if(Detached) assert.ok(!html.includes('class="composerWrap'))
    else assert.match(html,/class="composerWrap[^"]*"[\s\S]*提示位置测试[\s\S]*确认丢弃[\s\S]*class="composerCard"/)
  }
})

test('队列逐条展示并按编号移回，连续回答省略重复身份，复制提示跟随输入框',async()=>{
  const {vm,push,actions,sandbox}=panel()
  const s={...vm.active,ID:76,Lead:'Codex',Status:'进行中',SendID:1,
    Messages:[{Label:'Codex · 回答',Body:'首次',Millis:1230},{User:true,Body:'追问'},{Label:'Codex · 回答',Body:'再次',Context:true,Millis:83000}],
    Follows:[{ID:12,Prompt:'先检查依赖'},{ID:13,Prompt:'再验证构建'}]}
  push([s]);vm.select(s)
  sandbox.navigator={clipboard:{writeText:async()=>{}}}
  await vm.copyPlainText('再次','已复制回复',true)
  const html=await renderPanel(vm)
  assert.ok(html.includes('class="toastBubble chatToast"'))
  assert.equal((html.match(/class="agentHead"/g)||[]).length,1)
  assert.match(html,/class="agentHead"[\s\S]*?>工作了 1\.2 秒<\/small>[\s\S]*?首次[\s\S]*?class="replyHead"[\s\S]*?>工作了 1 分 23 秒<\/small>[\s\S]*?再次/)
  for(const label of ['编辑重发','引用','复制']) assert.ok(html.includes('aria-label="'+label+'"'))
  assert.doesNotMatch(html,/>(编辑重发|引用|复制|从此处分支)<\/button>/)
  assert.ok(!html.includes('重新生成'))
  assert.ok(/先检查依赖[\s\S]*移回输入框[\s\S]*再验证构建/.test(html))
  assert.ok(html.includes('待发送 · 2'))
  assert.ok(html.includes('aria-label="移除第 2 条消息"'))
  await vm.removeFollow(s.ID,true,13)
  assert.equal(vm.draft.text,'再验证构建')
  assert.equal(actions.at(-1).FollowID,13)
})

test('首次打开历史对话等待正文，自动重试且迟到摘要不会清空正文', async () => {
  const {vm, window, actions} = panel()
  const timers = new Set()
  window.setTimeout = fn => { timers.add(fn); return fn }
  window.clearTimeout = fn => timers.delete(fn)
  const a = {...vm.active, Status:'已完成', Messages:[{User:true,Body:'旧会话'}]}
  const b = {...a, ID:a.ID+1, Messages:null}
  const receive = (Selected, Chats) => window.receiveWorkspace({
    Selected, Chats, State:{Projects:[{ID:'p',Name:'项目'}]}, Models:[], Notice:''
  })
  receive(a.ID,[a,b])
  vm.select(b)
  await vue.nextTick()
  assert.match(await renderPanel(vm), /正在加载历史消息/)
  assert.equal(timers.size,1)
  const count = actions.length
  for (const retry of timers) retry()
  assert.equal(actions.length,count+1)
  assert.equal(actions.at(-1).Action,'select')
  assert.equal(actions.at(-1).ID,b.ID)
  receive(b.ID,[{...a,Messages:null},{...b,Messages:[{User:true,Body:'历史正文'}]}])
  await vue.nextTick()
  assert.equal(timers.size,0)
  receive(a.ID,[a,{...b}])
  assert.equal(vm.historyRows[0].m.Body,'历史正文')
  receive(b.ID,[a,{...b,Messages:[]}])
  assert.equal(vm.historyRows.length,0)
  assert.equal(vm.loadingHistory,0)
})

test('长对话分批加载，搜索仍能命中最早的消息', async () => {
  const {vm,push} = panel()
  const Messages = Array.from({length:125}, (_,i)=>({User:i%2===0,Body:'消息'+i}))
  push([{...vm.active,Messages}])
  assert.equal(vm.historyRows.length,60)
  assert.equal(vm.historyRows[0].i,65)
  vm.loadOlder()
  assert.equal(vm.historyRows[0].i,5)
  vm.messageQuery='消息0'
  assert.equal(vm.historyRows[0].i,0)
  assert.equal(vm.matchingMessages.length,1)
})

test('长对话跨页搜索和跳转只加载目标附近的消息', async () => {
  const {vm,push} = panel()
  const Messages = Array.from({length:1000}, (_,i)=>({User:true,Body:'消息'+i}))
  push([{...vm.active,Messages}])
  vm.messageQuery='消息500'
  vm.jumpMessage(1)
  assert.equal(vm.highlightJump,500)
  assert.equal(vm.historyRows.length,60)
  assert.equal(vm.historyRows[30].i,500)
  vm.loadOlder()
  assert.equal(vm.historyRows[0].i,410)
  vm.loadNewer()
  assert.equal(vm.historyRows.at(-1).i,589)
  vm.messageQuery=''
  vm.jumpTurn(20)
  await vue.nextTick()
  assert.equal(vm.historyRows.length,60)
  assert.equal(vm.historyRows[20].i,20)
  vm.scrollBottom()
  assert.equal(vm.historyRows[0].i,940)
  assert.equal(vm.newerCount,0)
})

test('Git 提交记录右键只复制当前提交的信息',async()=>{
 const {vm,sandbox}=panel()
 let copied=''
 sandbox.navigator={clipboard:{writeText:async text=>{copied=text}}}
 const row={Short:'abcdef1',ID:'abcdef1'.padEnd(40,'0'),Subject:'修复菜单'}
 vm.openGitCommitMenu({clientX:25,clientY:50},row)
 assert.equal(vm.ctxMenu.items.map(i=>i.label).join(','),'复制完整哈希,复制短哈希,复制提交标题')
 for(const [i,value] of [row.ID,row.Short,row.Subject].entries()){
   await vm.ctxMenu.items[i].run()
   assert.equal(copied,value)
 }
 vm.openGitCommitMenu({clientX:25,clientY:50},{...row,Subject:''})
 assert.equal(vm.ctxMenu.items.length,2)
})

test('会话菜单从有快照的会话打开修改检查点，写入目标绑定该会话',async()=>{
  const {vm,actions,push}=panel()
  const s={...vm.active,ID:77,Project:'p',HasReview:true,Status:'已完成',SendID:4,WorktreeDir:'D:/tree'}
  push([s])
  await vue.nextTick()
  vm.openSessionContextMenu({clientX:30,clientY:40},s)
  await vm.ctxMenu.items.find(i=>i.label==='修改检查点').run()
  const cmd=actions.findLast(c=>c.Action==='review')
  assert.equal(cmd.ID,s.ID)
  assert.equal(cmd.Review.Mode,'checkpoint')
  assert.equal(cmd.Request.WorktreeDir,s.WorktreeDir)
})

test('Git 文件菜单区分工作区、暂存区、冲突和快照',async()=>{
 const {vm}=panel()
 vm.review={Session:vm.current,Project:'p',Mode:'work',Path:'a',Files:[{Path:'b',Kind:'M'}],Git:{Stamp:'v'}}
 const labels=()=>{
   vm.openGitFileMenu({clientX:25,clientY:50},'b')
   return vm.ctxMenu.items.map(i=>i.label).join(',')
 }
 assert.match(labels(),/查看差异.*暂存文件.*丢弃修改/)
 vm.paletteKey({key:'Escape'})
 assert.equal(vm.ctxMenu.open,false)
 assert.ok(vm.review)
 vm.review.Mode='index'
 assert.match(labels(),/取消暂存/)
 assert.doesNotMatch(labels(),/丢弃修改/)
 vm.review.Files[0].Kind='U'
 assert.match(labels(),/解决冲突/)
 vm.review.Mode='round'
 assert.doesNotMatch(labels(),/暂存|丢弃修改|解决冲突/)
 vm.review.Mode='checkpoint'
 assert.doesNotMatch(labels(),/暂存|丢弃修改|解决冲突/)
})

test('工作树冲突按文件切换，全部处理后直接应用，失败保留草稿',async()=>{
  const initial={Base:'main',Branch:'feat/test',Stamp:'initial',Blocked:'工作树与主目录存在冲突',Conflicts:[
    {Path:'a.ts',Blocks:[{Left:'main code',Right:'task code',Before:'context',After:'tail'}]},
    {Path:'b.ts',Blocks:[{Left:'other',Right:'another'}]}
  ]}
  const requests=[]
  const {vm,actions,push}=panel(async(path,options)=>{
    const req=JSON.parse(options.body)
    requests.push(req)
    if(requests.length===2)return {ok:false,text:async()=>JSON.stringify({error:'冲突已变化'})}
    return {ok:true,text:async()=>JSON.stringify(req.Resolution?{Files:2}:{Conflict:initial})}
  })
  push([{...vm.active,Messages:[{Label:'Codex',Body:'ok'}],WorktreeDir:'D:/tree',TreeIssue:initial.Blocked,SendID:1,Status:'已完成',Parallel:{Base:'main',Branch:'feat/test'}}])
  assert.match(await renderPanel(vm),/查看冲突/)
  await vm.finishTree(vm.active)
  const html=await renderPanel(vm)
  for(const s of ['a.ts','b.ts','main code','task code','保留主目录','保留工作树','剩余 2 处未处理'])assert.ok(html.includes(s),s)
  vm.treeStep.block.result=vm.treeStep.block.Left
  await vm.finishTree(vm.active)
  assert.equal(requests.length,1)
  vm.selectTreeConflict(vm.treePreview.Conflicts[1])
  assert.equal(vm.treeIndex,1)
  vm.treeStep.block.result='manual'
  await vm.finishTree(vm.active)
  assert.match(vm.treeError,/冲突已变化/)
  assert.equal(vm.treeStep.block.result,'manual')
  vm.treeStep.block.result=''
  await vm.finishTree(vm.active)
  assert.equal(vm.treePreview,undefined)
  assert.equal(requests.length,3)
  assert.deepEqual(requests.at(-1).Resolution,{Stamp:'initial',Results:{'a.ts':['main code'],'b.ts':['']}})
})

test('模型返回后本地收尾停表，保留正文并区分自动应用与等待',async()=>{
  const {vm,push}=panel()
  const now=Date.now()
  const s={...vm.active,Status:'进行中',Started:now-30000,Messages:[{User:true,Label:'你',Body:'测试',At:now-30000}],
    Partial:'完整正文',Finish:{At:now-5000,Millis:25000,Checking:true},SendID:1}
  push([s])
  assert.equal(vm.liveStatus,'正在检查文件改动…')
  let html=await renderPanel(vm)
  assert.match(html,/正在检查文件改动….*工作了 25 秒.*完整正文/s)
  assert.doesNotMatch(html,/replyTime live/)
  push([{...s,Messages:[...s.Messages,{User:true,Label:'你 · 引导',Body:'引导',At:now-18000}]}])
  assert.match(await renderPanel(vm),/继续工作了 13 秒/)
  const done={...s,Finish:undefined,Partial:'',Status:'已完成',Messages:[...s.Messages,{Label:'Codex',Body:s.Partial,Millis:25000,At:s.Finish.At,LocalMillis:5000}],
    Parallel:{Base:'main',Branch:'feat/test'},TreeWaiting:true,TreeApplying:true}
  push([done])
  html=await renderPanel(vm)
  assert.match(html,/class="treeProgress applying"[^>]*正在应用到主目录….*>正在应用<.*本地收尾 5.0s.*工作了 25 秒.*完整正文/s)
  assert.doesNotMatch(html,/replyTime live|class="treeResult"|>查看改动</)
  assert.ok(vm.composerAction.disabled)
  push([{...done,TreeApplying:false}])
  assert.match(await renderPanel(vm),/等待应用到主目录…/)
})

test('冲突面板加载可关闭，三栏按文件联动，采纳和撤销保留手动内容',async()=>{
  let respond
  const {vm,push}=panel(()=>new Promise(resolve=>{respond=resolve}))
  const payload={Base:'main',Branch:'feature',Stamp:'v1',Blocked:'冲突',Conflicts:[
    {Path:'src/app.ts',Blocks:[{Left:'const x = 1\n',Right:'const x = 2\n',Line:8},{Left:'left2',Right:'right2',Line:22}]},
    {Path:'b.ts',Blocks:[{Left:'left3',Right:'right3',Line:2}]}
  ]}
  const reply=()=>respond({ok:true,text:async()=>JSON.stringify(payload)})
  push([{...vm.active,WorktreeDir:'D:/tree',TreeIssue:'冲突',Status:'已完成',SendID:1,Parallel:{Base:'main',Branch:'feature'}}])
  const first=vm.reviewTree(vm.active)
  assert.match(await renderPanel(vm),/正在比对主目录和工作树/)
  vm.treeOpening=false
  reply()
  await first
  assert.equal(vm.treePreview,undefined)
  const second=vm.reviewTree(vm.active)
  reply()
  await second
  const html=await renderPanel(vm)
  assert.match(html,/主目录.*合并结果.*工作树.*tree-block-0.*tree-block-1/s)
  assert.match(html,/tok-kw/)
  assert.doesNotMatch(html,/right3/)
  vm.treeStep.block.result='manual'
  vm.chooseTreeSide(0,'both')
  assert.equal(vm.treeStep.block.result,'const x = 1\nconst x = 2\n')
  vm.chooseTreeSide(0,'undo')
  assert.equal(vm.treeStep.block.result,'manual')
  vm.nextTreePending()
  assert.equal(vm.treeIndex,1)
  vm.treeMergeKey({key:'ArrowRight',altKey:true,preventDefault(){}})
  assert.equal(vm.treeStep.block.result,'right2')
  vm.treeMergeKey({key:'F7',preventDefault(){}})
  assert.equal(vm.treeStep.file.Path,'b.ts')
  vm.chooseTreeSide(2,'left')
  assert.equal(vm.treeRemaining,0)
  vm.chooseTreeSide(1,'reset')
  assert.equal(vm.treeRemaining,1)
})

// 模拟带有序号的历史分页，便于检查翻页及乱序切换。
function historyResponse(path,total=125) {
  const params=new URL(path,'http://localhost').searchParams
  const Key=params.get('key'), end=Number(params.get('before')), Start=Math.max(0,end-60)
  const Messages=Array.from({length:end-Start},(_,i)=>({Label:'Codex',Context:true,Body:Key+' 消息 '+(Start+i)}))
  return {ok:true,text:async()=>JSON.stringify({Key,Start,Total:total,Messages})}
}

test('历史分页翻页中查找和搜索中换版均会补齐早期匹配',async()=>{
  let release
  const {vm,push}=panel(async path=>{
    if(path.includes('key=a&before=65'))await new Promise(resolve=>{release=resolve})
    return historyResponse(path)
  })
  const row={...vm.active,Status:'已完成',HistoryKey:'a',HistoryCount:125,Messages:null}
  push([{...row}])
  await new Promise(setImmediate)
  const reading=vm.loadOlder()
  vm.messageQuery='消息 0'
  release()
  await reading
  await new Promise(setImmediate)
  assert.equal(vm.matchingMessages[0]?.m.Body,'a 消息 0')
  push([{...row,HistoryKey:'b'}])
  await new Promise(setImmediate)
  assert.equal(vm.matchingMessages[0]?.m.Body,'b 消息 0')
})

test('历史分页退出查找停止补页，读取失败不循环重试',async()=>{
  const calls=[]
  const {vm,push}=panel(path=>new Promise((resolve,reject)=>calls.push({path,resolve,reject})))
  const row={...vm.active,Status:'已完成',HistoryKey:'a',HistoryCount:125,Messages:null}
  push([{...row}])
  const finish=async()=>{const req=calls.at(-1);req.resolve(historyResponse(req.path));await new Promise(setImmediate)}
  await finish()
  vm.messageQuery='消息 0'
  await vue.nextTick()
  assert.equal(calls.length,2)
  vm.messageQuery=''
  await finish()
  assert.equal(calls.length,2)
  vm.messageQuery='消息 0'
  await vue.nextTick()
  calls.at(-1).reject(Error('无法读取'))
  await new Promise(setImmediate)
  assert.equal(calls.length,3)
  assert.match(vm.historyError,/无法读取/)
  const retry=vm.loadOlder()
  await finish()
  await retry
  assert.equal(vm.matchingMessages[0]?.i,0)
})

test('历史分页首屏只取最近六十条，翻页和分支保留索引，搜索补齐更早消息',async()=>{
  const calls=[]
  const {vm,push,actions}=panel(async path=>{calls.push(path);return historyResponse(path)})
  const row={...vm.active,Status:'已完成',HistoryKey:'a',HistoryCount:125,Messages:null}
  push([{...row}])
  await new Promise(setImmediate)
  assert.equal(vm.active.Messages.length,60)
  assert.equal(vm.historyOffset,65)
  assert.equal(vm.historyRows[0].i,65)
  assert.equal(calls.filter(x=>x.includes('/chat/history')).length,1)
  await vm.forkAt(70)
  assert.equal(actions.at(-1).Index,70)
  await vm.loadOlder()
  assert.equal(vm.historyRows[0].i,5)
  push([{...row}])
  assert.equal(vm.historyRows[0].i,5)
  vm.messageQuery='a 消息 0'
  await new Promise(setImmediate)
  assert.equal(vm.matchingMessages[0].i,0)
  assert.equal(vm.active.Messages.length,125)
})

test('悬停预读与点击共用请求，切换立即命中缓存，换版和迟到响应不串消息',async()=>{
  const calls=[]
  const {vm,window,push}=panel(path=>new Promise(resolve=>calls.push({path,resolve})))
  const timers=new Set()
  window.setTimeout=(fn,ms)=>{if(ms===120)timers.add(fn);return fn}
  window.clearTimeout=fn=>timers.delete(fn)
  const a={...vm.active,Status:'已完成',HistoryKey:'a',HistoryCount:125,Messages:null}
  const b={...a,ID:a.ID+1,HistoryKey:'b'}
  const send=(key='a')=>push([{...a,HistoryKey:key},{...b}])
  send()
  vm.prefetchHistory(b)
  for(const fire of timers)fire()
  vm.select(b)
  assert.equal(calls.length,2)
  calls[1].resolve(historyResponse(calls[1].path))
  await new Promise(setImmediate)
  assert.equal(vm.active.Messages[0].Body,'b 消息 65')
  calls[0].resolve(historyResponse(calls[0].path))
  await new Promise(setImmediate)
  assert.equal(vm.active.Messages[0].Body,'b 消息 65')
  vm.select(a)
  send()
  vm.select(b)
  assert.equal(vm.active.Messages[0].Body,'b 消息 65')
  send('new')
  vm.select({...a,HistoryKey:'new'})
  assert.equal(vm.active.Messages,null)
  const latest=calls.at(-1)
  latest.resolve(historyResponse(latest.path))
  await new Promise(setImmediate)
  assert.equal(vm.active.Messages[0].Body,'new 消息 65')
})

test('历史分页保留最近十个会话，读取失败可重试且不显示新建页',async()=>{
  let fail=true
  const requests=[]
  const {vm,push}=panel(async path=>{
    requests.push(path)
    if(fail)throw Error('读取异常')
    return historyResponse(path)
  })
  const rows=Array.from({length:11},(_,i)=>({...vm.active,ID:vm.active.ID+i,Status:'已完成',HistoryKey:'k'+i,HistoryCount:125,Messages:null}))
  const refresh=()=>push(rows.map(s=>({...s})))
  refresh()
  await new Promise(setImmediate)
  assert.match(await renderPanel(vm),/读取异常.*重新加载/s)
  assert.doesNotMatch(await renderPanel(vm),/今天想做什么/)
  fail=false
  for(const row of rows){
    vm.select(row)
    await new Promise(setImmediate)
    refresh()
    assert.equal(vm.active.Messages[0].Body,row.HistoryKey+' 消息 65')
  }
  const count=requests.length
  vm.select(rows[1])
  assert.equal(vm.active.Messages[0].Body,'k1 消息 65')
  assert.equal(requests.length,count)
  vm.select(rows[0])
  assert.equal(requests.length,count+1)
  await new Promise(setImmediate)
  assert.equal(vm.active.Messages[0].Body,'k0 消息 65')
})

test('执行状态行在运行中显示推进轨道与动画，等待时暂停，停止和完成后恢复静态', async () => {
  const {vm,push} = panel()
  const base = {...vm.active,ID:88,Lead:'Codex',Status:'进行中',Started:Date.now(),
    Messages:[{Label:'Codex · 回答',Body:'前一段'}]}
  push([base]); vm.select(base)
  let html = await renderPanel(vm)
  assert.match(html,/class="replyHead"[\s\S]*class="workTrack" data-state="running"[\s\S]*class="workTrackRail"><span class="workTrackBeam"><\/span><\/span>/)
  assert.equal(vm.liveTrack,'running')

  push([{...base,Status:'待确认',Approval:'允许执行命令？'}])
  html = await renderPanel(vm)
  assert.match(html,/class="workTrack" data-state="waiting"/)
  assert.equal(vm.liveTrack,'waiting')

  push([{...base,Status:'等待中'}])
  assert.equal(vm.liveTrack,'')
  assert.doesNotMatch(await renderPanel(vm),/class="workTrack"/)

  push([{...base,Progress:'正在停止'}])
  assert.equal(vm.liveTrack,'')
  assert.doesNotMatch(await renderPanel(vm),/class="workTrack"/)

  push([{...base,Status:'已完成',Activities:[{ID:'1',Kind:'command',Status:'failed',Title:'命令'}]}])
  assert.equal(vm.liveTrack,'')
  assert.doesNotMatch(await renderPanel(vm),/class="workTrack"/)
})

test('Agent 管理壳层分组导航状态圆点、全局提示上提、交叉入口与 Esc 逐层关闭保护脏表单', async () => {
  const {vm,window} = panel()
  const reset = Date.now() + 3600000
  const Configs = [{Name:'One',Home:'D:/one'},{Name:'Off',Disabled:true},{Name:'Cla',Claude:true,Home:'D:/cla'}]
  const Relays = [{ID:'r1',Name:'中转1',Base:'https://example.invalid/v1',Protocol:'chat',Model:'m1'}]
  window.receiveWorkspace({
    InstanceReady:true, Configs, Relays, Chats:[], Notice:'全局告警测试',
    MissingCLI:['Claude Code'],
    Diagnostics:[{Agent:'Codex',Installed:true,Compatible:true,LoginStatus:'ready',Version:'1.4.0'}],
    Health:{One:{Login:'已登录',CheckedAt:Math.floor(Date.now()/1000),Windows:[{Label:'5 小时',Remaining:8,ResetsAt:Math.floor(reset/1000)}]}},
    AgyCurrent:'g1', AgyCatalog:{Models:['gemini']},
    State:{Projects:[{ID:'p',Name:'项目'}]},
  })
  vm.openAgentHub()
  const [codexGroup, claudeGroup, agyGroup, apiGroup] = vm.railGroups
  assert.equal(codexGroup.items[0].statusClass, 'warn')
  assert.equal(codexGroup.items[1].statusClass, 'idle')
  assert.equal(codexGroup.items[1].disabled, true)
  assert.equal(claudeGroup.uninstalled, true)
  assert.equal(agyGroup.items[0].statusClass, 'ok')
  assert.equal(apiGroup.items[0].statusClass, 'ok')
  const hubHtml = await renderPanel(vm)
  assert.match(hubHtml, /Codex[\s\S]*Claude Code[\s\S]*未安装[\s\S]*Antigravity[\s\S]*API 账号/)

  // Antigravity 页也能看到全局 notice。
  vm.chooseProvider('Antigravity')
  assert.match(await renderPanel(vm), /class="hubNotice warning"[^>]*>全局告警测试</)

  // API 页无三点菜单，页头高频操作平铺、表单直接展开且无「使用」按钮。
  vm.chooseProvider('API')
  const apiHtml = await renderPanel(vm)
  assert.match(apiHtml, />\s*检查连通\s*<[\s\S]*>\s*试发消息\s*<[\s\S]*>\s*复制\s*<[\s\S]*>\s*移除\s*</)
  assert.doesNotMatch(apiHtml, /relayMoreWrap|relayMoreMenu|rowMoreBtn|用此账号新建会话|使用此账号/)

  // 修复 paletteKey Esc 绕过 closeHub() 脏表单保护的 Bug。
  vm.relay.changeKey(Relays[0], 'secret-unsaved')
  assert.equal(vm.relay.formDirty, true)
  window.confirm = msg => { assert.doesNotMatch(msg, /secret-unsaved/); return false }
  vm.paletteKey({key:'Escape'})
  await new Promise(r => setImmediate(r))
  assert.equal(vm.agentHubOpen, true)
  assert.equal(vm.relay.key, 'secret-unsaved')
  window.confirm = () => true
  vm.paletteKey({key:'Escape'})
  await new Promise(r => setImmediate(r))
  assert.equal(vm.agentHubOpen, false)
  assert.equal(vm.relay.key, '')

  // 设置页不重复提供账号与模型选择器已有的管理入口。
  vm.openGlobalSettings('agent')
  const settingsHTML = await renderPanel(vm)
  assert.match(settingsHTML, /并行任务上限/)
  assert.doesNotMatch(settingsHTML, /打开 Agent 管理/)
  await vm.requestCloseSettings()
  vm.toggleAgentPopover()
  assert.match(await renderPanel(vm), /pickerToolBtn accountSwitchManageBtn"[\s\S]*管理账号与模型…/)
  vm.openAgentHubFromPicker()
  assert.equal(vm.agentPopover, false)
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentHubOpen, true)
})

test('Agent 管理标题栏仅展示版本号与一键检查/升级，不展示路径、主机胶囊或程序位置展开框', async () => {
  const {vm,window,actions} = panel(async () => ({ok:true, status:200, text:async()=>JSON.stringify({ok:true})}))
  const baseDiag = {Agent:'Codex',Installed:true,Compatible:true,Version:'1.2.0',Path:'C:/tools/codex.exe',ServiceHost:'chatgpt.com',LoginStatus:'ready',Advice:'已识别账户并读取模型列表，未发送对话。'}
  const packet = {
    InstanceReady:true, Configs:[{Name:'One',Home:'D:/one'}], Chats:[],
    Diagnostics:[baseDiag],
    State:{Projects:[{ID:'p',Name:'项目'}]},
  }
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  assert.equal(vm.cliEnvOpen, undefined)
  const card = vm.agentHubCards.find(c => c.name === 'Codex')
  assert.equal(card.version, '1.2.0')
  assert.equal(card.badgeClass, 'ok')
  assert.equal(card.statusLabel, '已就绪')

  // 版本与更新紧跟标题，详情区不再渲染页脚。
  const idle = await renderPanel(vm)
  assert.match(idle, /class="hubPageTitle"[\s\S]*?<\/h2><div class="cliVersionBar"[\s\S]*class="cliVersion">v1\.2\.0<\/span>[\s\S]*检查更新[\s\S]*?<\/header>/)
  assert.doesNotMatch(idle, /cliFooterWrap|程序位置|cliFooterToggle|cliEnvCard|cliEnvError|cliEnvAdvice|cliHostPill|cliCustomBadge|chatgpt\.com|C:\/tools\/codex\.exe|选择本地 \.exe|已识别账户并读取模型列表/)

  // 检查更新中按钮显示「检查中…」并禁用。
  window.receiveWorkspace({...packet, CLIAgent:'Codex', CLIBusy:'checkCLI'})
  assert.match(await renderPanel(vm), /class="cliVersionBar"[\s\S]*disabled[^>]*>\s*检查中…\s*<\/button>/)

  // 检测到新版本时原地变为蓝色「立即更新」，直接派发 updateCLI 自动升级。
  window.receiveWorkspace({...packet, CLIUpdate:true, CLIAgent:'Codex', CLIMessage:'1.2.0 → 1.3.0'})
  const updatable = await renderPanel(vm)
  assert.match(updatable, /class="cliVersionBar"[\s\S]*v1\.2\.0[\s\S]*class="textBtn cliUpdateBtn"[^>]*title="更新至 v1\.3\.0"[^>]*>\s*立即更新\s*<\/button>/)
  assert.match(updatable, /v1\.2\.0 → v1\.3\.0/)
  assert.doesNotMatch(updatable, /class="cliInfo"/)
  await vm.manageCLI('Codex', 'updateCLI')
  assert.equal(actions.at(-1).Action, 'updateCLI')

  // 自动更新中标题栏按钮展示「正在更新…」。
  window.receiveWorkspace({...packet, CLIAgent:'Codex', CLIBusy:'updateCLI'})
  assert.match(await renderPanel(vm), /class="cliVersionBar"[\s\S]*class="textBtn cliUpdateBtn"[^>]*disabled[^>]*aria-busy="true"[^>]*>\s*正在更新…\s*<\/button>/)

  // 版本错误在详情区展示，仍不暴露路径或展开卡片。
  window.receiveWorkspace({
    ...packet,
    CLIUpdate:true, CLIAgent:'Codex', CLIMessage:'1.2.0 → 1.3.0',
    Diagnostics:[{...baseDiag, Error:'程序版本过低，请更新'}],
  })
  const errHtml = await renderPanel(vm)
  assert.match(errHtml, /class="cliVersionBar"[\s\S]*class="diagNotice"[^>]*><span>程序版本过低，请更新<\/span>/)
  assert.doesNotMatch(errHtml, /cliEnvCard|cliEnvError|C:\/tools\/codex\.exe/)

  // 旧配置残留失效 customPath 且 CLI 未安装时，引导页仅保留「恢复自动查找」防止老用户卡死。
  vm.globalSettings.agent.cliPaths = {Codex:'D:/old/codex.exe'}
  window.receiveWorkspace({...packet, MissingCLI:['Codex'], Diagnostics:[{...baseDiag, Installed:false}]})
  vm.chooseProvider('Codex')
  const staleHtml = await renderPanel(vm)
  assert.match(staleHtml, /指定路径下未找到程序[\s\S]*恢复自动查找/)
  assert.doesNotMatch(staleHtml, /选择本地 \.exe|重新检测/)
  await vm.connectProvider()
  assert.equal(vm.globalSettings.agent.cliPaths.Codex, undefined)
  assert.equal(actions.at(-1).Action, 'refreshCLI')
})

test('Agent 管理切到尚无目录的账号时不展示当前会话的模型和错误', async () => {
  const {vm,window} = panel()
  window.receiveWorkspace({InstanceReady:true, Configs:[{Name:'One'},{Name:'Two'}],
    Models:[{Model:'only-one'}], ModelError:'One 查询失败', Chats:[], State:{Projects:[{ID:'p'}]}})
  vm.openAgentHub()
  assert.equal(vm.activeAccountTotalModels, 1)
  assert.equal(vm.activeAccountModelError, 'One 查询失败')
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.equal(vm.activeAccountTotalModels, 0)
  assert.equal(vm.activeAccountModelError, '')
})

test('Agent 管理普通本地账号零空壳配置卡，概览卡底部展示 1 行只读目录、多账号直出自动换号开关与启停切换', async () => {
  const {vm,window,actions} = panel()
  const Configs = [
    {Name:'One',Label:'主力',Home:'D:/one',Color:'#365bce',Model:'gpt-5.4',Effort:'medium',Limit:4,Timeout:15,Role:'严格审计代码'},
    {Name:'Two',Label:'备用',Home:'D:/two'},
    {Name:'Cla',Label:'审阅',Claude:true,Home:'D:/cla',Model:'sonnet',Effort:'low'},
  ]
  const Catalogs = {One:{Models:[{Model:'gpt-5.4',SupportedReasoningEfforts:[{ReasoningEffort:'medium'},{ReasoningEffort:'high'}]},{Model:'gpt-5.4-mini',SupportedReasoningEfforts:[]}]}}
  const packet = {InstanceReady:true,Configs,Catalogs,Running:{One:2},Chats:[],State:{Projects:[{ID:'p',Name:'项目'}]},Health:{One:{Login:'已登录'},Two:{Login:'已登录'},Cla:{Login:'已登录'}}}
  window.receiveWorkspace(packet)
  vm.openAgentHub()

  // 普通 Codex 账号零空壳配置卡：概览卡底部直出 1 行只读配置目录，多账号直出自动换号开关，无高级设置/彩球/导出模板。
  assert.equal(vm.editingProvider, null)
  const summary = await renderPanel(vm)
  assert.match(summary, /accountColorDot[\s\S]*启用此账号[\s\S]*角色指令[\s\S]*运行中 2\/4[\s\S]*detailHomeLine[\s\S]*配置目录[\s\S]*D:\/one[\s\S]*复制[\s\S]*autoSwitchRow[\s\S]*额度用完时，新会话自动换号/)
  assert.doesNotMatch(summary, /accountConfigCard|configAdvanced|colorPalette|colorSwatch|导出模板|并发任务上限|空闲超时/)

  // 运行中账号禁止直接停用，空闲账号可直接切换启用开关并反馈后端错误。
  const before = actions.length
  await vm.toggleAccountEnabled(vm.selectedAccount, false)
  assert.equal(actions.length, before)

  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.equal(vm.editingProvider, null)
  const twoHtml = await renderPanel(vm)
  assert.match(twoHtml, /detailHomeLine[\s\S]*D:\/two/)
  assert.doesNotMatch(twoHtml, /accountConfigCard|configAdvanced/)

  await vm.toggleAccountEnabled(vm.selectedAccount, false)
  const cmd = actions.findLast(a => a.Action === 'saveProfile')
  assert.equal(cmd.Config.Name, 'Two')
  assert.equal(cmd.Config.Disabled, true)
  window.receiveWorkspace({...packet, Changed:cmd.SendID, ChangeError:'无法禁用该账号'})
  assert.equal(vm.instances.feedback, '无法禁用该账号')
  window.receiveWorkspace({...packet, Changed:cmd.SendID, ChangeError:'', Configs:[Configs[0], {...Configs[1], Disabled:true}, Configs[2]]})
  assert.equal(vm.selectedAccount.disabled, true)

  // Claude Code 账号同样零空壳配置卡与高级设置，概览卡底部直出只读目录，不显示 Codex 自动换号条。
  await vm.chooseProvider('Claude Code')
  assert.equal(vm.editingProvider, null)
  const claudeHtml = await renderPanel(vm)
  assert.match(claudeHtml, /启用此账号[\s\S]*detailHomeLine[\s\S]*配置目录[\s\S]*D:\/cla[\s\S]*复制/)
  assert.doesNotMatch(claudeHtml, /accountConfigCard|configAdvanced|autoSwitchRow|导出模板/)
})

test('Agent 管理支持导入已有本地目录并自动生成内部标识，无标识色与模板导入导出入口', async () => {
  const {vm,window,actions} = panel(async (url, init) => {
    const body = init?.body ? JSON.parse(init.body) : null
    if (body?.Kind === 'folder') return {ok:true, status:200, text:async()=>JSON.stringify({Kind:'folder', Folder:'D:/existing/.codex', Canceled:false, Error:''})}
    return {ok:true, status:200, text:async()=>JSON.stringify({})}
  })
  const packet = {InstanceReady:true, Configs:[{Name:'Codex',Home:'D:/c1'}], Chats:[], State:{Projects:[]}}
  window.receiveWorkspace(packet)
  vm.openAgentHub()

  // 导入已有目录表单仅需选择目录与可选显示名称，无彩球与内部标识输入框。
  await vm.openMountForm()
  assert.equal(vm.mountOpen, true)
  assert.deepEqual({...vm.mountForm}, {Label:'', Home:''})
  const mountHtml = await renderPanel(vm)
  assert.match(mountHtml, /已有配置目录[\s\S]*选择文件夹…[\s\S]*显示名称（可选）/)
  assert.doesNotMatch(mountHtml, /colorPalette|colorSwatch|内部标识|导出模板|导入账号模板/)

  await vm.pickMountFolder()
  assert.equal(vm.mountForm.Home, 'D:/existing/.codex')
  vm.mountForm.Label = '已有目录'
  await vm.submitMountForm()
  const mountCmd = actions.findLast(a => a.Action === 'addProfile')
  assert.equal(mountCmd.Config.Name, 'Codex2')
  assert.equal(mountCmd.Config.Home, 'D:/existing/.codex')
  assert.equal(mountCmd.Config.Label, '已有目录')
  assert.equal(mountCmd.Config.Color, '#365bce')
  window.receiveWorkspace({...packet, Changed:mountCmd.SendID, ChangeError:'目录不可读写'})
  assert.equal(vm.mountOpen, true)

  await vm.submitMountForm()
  const mountOk = actions.findLast(a => a.Action === 'addProfile')
  window.receiveWorkspace({...packet, Changed:mountOk.SendID, ChangeError:'', Configs:[...packet.Configs, mountOk.Config]})
  assert.equal(vm.mountOpen, false)
  assert.equal(vm.hubView.kind, 'profile')
  assert.equal(vm.hubView.id, 'Codex2')

  // 已精简掉的便携模板导入导出入口不再暴露。
  assert.equal(vm.exportProfileTemplate, undefined)
  assert.equal(vm.startImportTemplate, undefined)
  assert.equal(vm.importTemplate, undefined)
})

test('Antigravity 整页详情展示来源胶囊、官方额度、模型列表收藏与多账号移除', async () => {
  const {vm,window,actions} = panel()
  const reset = Date.now() + 3600000
  const savedOther = {ID:'b'.repeat(64),Label:'历史号',Model:'gemini-pro',Effort:'medium',SignedIn:true}
  const curId = 'a'.repeat(64)
  const packet = {
    InstanceReady:true, Configs:[], Chats:[], State:{Projects:[{ID:'p',Name:'项目'}]},
    AgyCurrent:curId, AgyAccounts:[savedOther],
    AgyCatalog:{Models:['gemini-pro','gemini-flash'],Efforts:{'gemini-pro':['medium','high'],'gemini-flash':[]}},
    Limits:[{Agent:'Antigravity',Name:'每日额度',Remaining:18,Reset:reset}],
  }
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  const agyActionsBefore = actions.length
  vm.chooseProvider('Antigravity')
  // 已登录且已有模型目录时，从 Codex 切到 Google 不重复触发 agyModels 探测。
  assert.equal(actions.slice(agyActionsBefore).some(a => a.Action === 'agyModels'), false)

  const html = await renderPanel(vm)
  assert.match(html, /历史号[\s\S]*已登录[\s\S]*剩余额度[\s\S]*每日额度[\s\S]*18%[\s\S]*查看详情[\s\S]*modelCatalogCard[\s\S]*gemini-pro/)
  assert.doesNotMatch(html, /Google 共享|accountBadge current|切号只作用于本机 agy CLI|全局默认模型|项目默认模型|默认推理强度|用此账号新建会话|agy-swap/)
  await vm.refreshAgy()
  assert.deepEqual(actions.slice(-2).map(a => a.Action), ['refreshAgyModels', 'refreshUsage'])

  // 行内改名保存与已保存账号记录移除。
  vm.agyName = '我的 Google'
  await vm.saveAgyAccount()
  const saveAgy = actions.at(-1)
  assert.equal(saveAgy.Action, 'saveAgyAccount')
  assert.equal(saveAgy.AgyAccount.Label, '我的 Google')
  window.receiveWorkspace({...packet, Changed:saveAgy.SendID, ChangeError:'', AgyAccounts:[{...saveAgy.AgyAccount, SignedIn:false}, savedOther]})
  window.confirm = () => true
  await vm.removeSavedAgyAccount(savedOther)
  assert.equal(actions.at(-1).Action, 'removeAgyAccount')
  assert.equal(actions.at(-1).AgyAccount.ID, savedOther.ID)

  // Gemini API 来源不展示保存快照按钮或共享切号提示。
  window.receiveWorkspace({...packet, AgyCurrent:'gemini', AgyAccounts:[]})
  const geminiHtml = await renderPanel(vm)
  assert.match(geminiHtml, /Gemini API[\s\S]*GEMINI_API_KEY/)
  assert.doesNotMatch(geminiHtml, /使用 agy-swap 切号|保存此账号|刷新快照/)
})

test('Agent 管理模型改名按提供商保存，保留原始 ID 并可恢复默认名', async () => {
  const data = new Map()
  const localStorage = { getItem:k=>data.get(k), setItem:(k,v)=>data.set(k,v), removeItem:k=>data.delete(k) }
  const id = 'gpt-5.4'
  function open() {
    const {vm,window} = panel(undefined, {localStorage})
    window.receiveWorkspace({InstanceReady:true, Configs:[{Name:'One'}], Chats:[],
      Catalogs:{One:{Models:[{Model:id}]}}, State:{Projects:[{ID:'p',Name:'项目'}]}})
    vm.create('p')
    vm.openAgentHub()
    return vm
  }
  let vm = open()
  const original = vm.formatModelName(id, 'Codex')
  const other = vm.formatModelName(id, 'Claude Code')
  vm.modelRename = {agent:'Codex',id,label:'  主力模型  '}
  vm.finishModelRename(id)
  assert.equal(vm.activeAccountModels[0].label, '主力模型')
  assert.equal(vm.activeAccountModels[0].id, id)
  assert.equal(vm.formatModelName(id, 'Claude Code'), other)
  vm = open()
  assert.equal(vm.formatModelName(id, 'Codex'), '主力模型')
  vm.modelsQuery = '主力'
  assert.equal(vm.activeAccountModels[0].id, id)
  vm.modelRename = {agent:'Codex',id,label:' '}
  vm.finishModelRename(id)
  assert.equal(open().formatModelName(id, 'Codex'), original)
})

test('Agent 管理保留模型收藏、搜索与复制，不展示全局与项目默认模型设置', async () => {
  const {vm,window,actions} = panel(async () => ({ok:true, status:200, text:async()=>JSON.stringify({ok:true})}))
  window.receiveWorkspace({
    InstanceReady:true, Configs:[{Name:'One'},{Name:'Two'}], Chats:[],
    Stars:['Codex|gpt-5.4-mini'],
    Catalogs:{
      One:{Models:[
        {Model:'gpt-5.4',ContextWindow:200000,InputModalities:['image'],ServiceTiers:[{ID:'priority'}],SupportedReasoningEfforts:[{ReasoningEffort:'medium'},{ReasoningEffort:'high'}]},
        {Model:'gpt-5.4-mini',ContextWindow:128000,SupportedReasoningEfforts:[{ReasoningEffort:'low'}]},
      ]},
      Two:{Models:[{Model:'o3-pro',ContextWindow:200000}]},
    },
    State:{Projects:[{ID:'p',Name:'核心服务',DefaultModels:{Codex:'gpt-5.4'},DefaultEfforts:{Codex:'high'}}]},
  })
  vm.create('p')
  vm.openAgentHub()

  // 展示可复制的模型 ID 与能力，少量模型不显示搜索框。
  const html = await renderPanel(vm)
  assert.match(html, /图片输入 · Fast[\s\S]*复制模型 ID gpt-5\.4"/)
  assert.doesNotMatch(html, /最近会话/)
  assert.match(html, /class="modelCatalogCard"[\s\S]*可用模型[\s\S]*class="modelFavFilterBtn"[^>]*仅看已收藏（1）[\s\S]*modelCatalogCtx">200K/)
  assert.doesNotMatch(html, /<span>仅看已收藏|modelCatalogSearch|筛选模型/)
  assert.doesNotMatch(html, /class="modelCatalogCaps"|class="capBadge img"|class="capBadge fast"|class="modelCatalogId"/)
  assert.doesNotMatch(html, /点亮星标收藏，外面对话栏优先显示/)
  assert.doesNotMatch(html, /全局默认模型|项目默认模型|生效顺序：|管理收藏模型|modelPrefsCard/)
  assert.equal(vm.activeAccountModels[0].id, 'gpt-5.4-mini')
  assert.equal(vm.activeAccountModels[0].starred, true)
  vm.modelsQuery = '5.4-mini'
  assert.deepEqual(Array.from(vm.activeAccountModels, m => m.id), ['gpt-5.4-mini'])
  vm.modelsQuery = 'no-match'
  assert.match(await renderPanel(vm), /没有匹配的模型[\s\S]*清空搜索/)
  vm.modelsQuery = ''
  vm.modelsFavOnly = true
  assert.deepEqual(Array.from(vm.activeAccountModels, m => m.id), ['gpt-5.4-mini'])
  vm.modelsFavOnly = false

  // 点击星标提交 favorite 命令；切到 Two 展示 Two 的独立目录。
  vm.toggleModelFavorite('Codex', 'gpt-5.4')
  assert.equal(actions.at(-1).Action, 'favorite')
  assert.deepEqual({...actions.at(-1).Request}, {Lead:'Codex', Model:'gpt-5.4'})
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.deepEqual(Array.from(vm.activeAccountModels, m => m.id), ['gpt-5.4-mini', 'o3-pro'])
})

test('API 账号支持折叠分组、同站新增、测通与实测延迟徽标、可搜索模型、多密钥与复制配置', async () => {
  const {vm,window,actions} = panel()
  const a1 = {ID:'a1',Name:'主站',Base:'https://api.openai.com/v1',Protocol:'responses',Model:'gpt-5.4',Effort:'high',KeyCount:3,Rotate:true,FallbackID:'a2'}
  const a2 = {ID:'a2',Name:'备用站',Base:'https://relay.example.com/v1',Protocol:'chat',Model:'deepseek-chat',KeyCount:1}
  const packet = {InstanceReady:true,Configs:[],Chats:[],Relays:[a1,a2],State:{Projects:[{ID:'p',Name:'项目'}]}}
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  vm.chooseProvider('API')
  const r = vm.relay

  // 折叠分组工具函数保持可用（对未在编辑中的站点生效），搜索时自动展开。
  assert.equal(r.isGroupCollapsed(a2.Base, false), false)
  r.toggleGroup(a2.Base)
  assert.equal(r.isGroupCollapsed(a2.Base, false), true)
  assert.equal(r.isGroupCollapsed(a2.Base, true), false)
  r.toggleGroup(a2.Base)

  // 一键免费测通与实测调用延迟徽标分别在各自整页详情展示。
  await r.probeRow(a1)
  const probeCmd = actions.findLast(a => a.Action === 'probeRelay')
  assert.deepEqual({...probeCmd.Relay}, {ID:'a1'})
  r.receive({...packet, RelaySeq:probeCmd.SendID, RelayBusy:false, RelayNotice:'主站 · 18 个模型 · 142 ms'})
  assert.equal(r.probeStatus.a1.status, 'ok')
  assert.equal(r.probeStatus.a1.label, '✓ 18 模型 · 142 ms')
  assert.match(await renderPanel(vm), /✓ 18 模型 · 142 ms/)

  await vm.selectRailItem(vm.railGroups.find(g => g.id === 'API').items[1])
  await r.testRow(a2)
  const testCmd = actions.findLast(a => a.Action === 'testRelay')
  assert.equal(testCmd.Relay.ID, 'a2')
  r.receive({...packet, RelaySeq:testCmd.SendID, RelayBusy:false, RelayNotice:'deepseek-chat · 调用成功 · 380 ms'})
  assert.equal(r.probeStatus.a2.status, 'ok')
  assert.equal(r.probeStatus.a2.label, '✓ 调用成功 · 380 ms')
  assert.match(await renderPanel(vm), /✓ 调用成功 · 380 ms/)

  // 同站新增预填 Base 与协议，且预设不再锁死协议，切 messages 自动清空 Effort。
  await vm.openAddView('API', 'https://api.openai.com/v1', 'responses')
  assert.equal(r.form.Base, 'https://api.openai.com/v1')
  assert.equal(r.form.Protocol, 'responses')
  r.change(r.form, {Effort:'high'})
  r.setProtocol('messages')
  assert.equal(r.form.Protocol, 'messages')
  assert.equal(r.form.Effort, '')
  r.setProtocol('responses')

  // 可搜索模型选择 + 键盘选择 + 未列名提示。
  r.key = 'sk-primary'
  await r.submit('listRelayModels', r.form)
  const listCmd = actions.findLast(a => a.Action === 'listRelayModels')
  r.receive({...packet, RelaySeq:listCmd.SendID, RelayBusy:false, RelayModels:['gpt-5.4','gpt-5.4-mini','o3'], RelayNotice:'3 个模型 · 95 ms'})
  r.onModelInput(r.form, 'mini')
  assert.deepEqual(Array.from(r.filteredModels), ['gpt-5.4-mini'])
  assert.equal(r.modelUnlisted, true)
  r.onModelKeydown(r.form, {key:'ArrowDown',preventDefault(){}})
  r.onModelKeydown(r.form, {key:'Enter',preventDefault(){}})
  assert.equal(r.form.Model, 'gpt-5.4-mini')
  assert.equal(r.modelUnlisted, false)

  // 新建带额外密钥与轮询提交后立即清空所有临时密钥。
  r.addExtraKey()
  r.updateExtraKey(0, 'sk-extra-1')
  r.change(r.form, {Rotate:true, FallbackID:'a2', Effort:'medium'})
  await r.submit('saveRelay', r.form)
  const saveNew = actions.findLast(a => a.Action === 'saveRelay')
  assert.equal(saveNew.Relay.Key, 'sk-primary')
  assert.deepEqual(Array.from(saveNew.Relay.ExtraKeys), ['sk-extra-1'])
  assert.equal(saveNew.Relay.Rotate, true)
  assert.equal(saveNew.Relay.FallbackID, 'a2')
  assert.equal(saveNew.Relay.Effort, 'medium')
  assert.equal(r.key, '')
  assert.equal(r.extraKeys.length, 0)
  assert.equal(r.replaceKeys, false)
  r.receive({...packet, RelaySeq:saveNew.SendID, RelayBusy:false, RelayNotice:''})

  // 编辑已有 3 密钥账号：不勾选替换时 ExtraKeys 为 undefined；勾选替换留空时发送 [] 并关 Rotate；改模型后清除过期延迟徽标。
  await vm.selectRailItem(vm.railGroups.find(g => g.id === 'API').items[0])
  r.change(a1, {Model:'gpt-5.4-mini'})
  await r.submit('saveRelay', r.form)
  const keepKeys = actions.findLast(a => a.Action === 'saveRelay')
  assert.equal(keepKeys.Relay.ExtraKeys, undefined)
  r.receive({...packet, RelaySeq:keepKeys.SendID, RelayBusy:false, RelayNotice:''})
  await vue.nextTick()
  assert.equal(r.probeStatus.a1, undefined)

  r.setReplaceKeys(true)
  await r.submit('saveRelay', r.form)
  const clearKeys = actions.findLast(a => a.Action === 'saveRelay')
  assert.deepEqual(Array.from(clearKeys.Relay.ExtraKeys), [])
  assert.equal(clearKeys.Relay.Rotate, false)
  r.receive({...packet, RelaySeq:clearKeys.SendID, RelayBusy:false, RelayNotice:''})
  await vue.nextTick()

  // 复制配置不含密钥，切到新建 API 表单且名称自动去重。
  await vm.duplicateRelayAccount(a1)
  assert.equal(vm.hubView.kind, 'add')
  assert.equal(r.form.ID, '')
  assert.equal(r.form.Base, a1.Base)
  assert.equal(r.form.Protocol, a1.Protocol)
  assert.equal(r.form.Model, a1.Model)
  assert.equal(r.form.Effort, a1.Effort)
  assert.equal(r.form.FallbackID, a1.FallbackID)
  assert.equal(r.form.Rotate, false)
  assert.equal(r.key, '')
  assert.equal(r.extraKeys.length, 0)
  assert.match(r.form.Name, /^主站 副本/)
})

test('Agent 管理通过统一添加入口与空组进入三选一添加页，Esc 优先收起子表单', async () => {
  const {vm,window} = panel()
  window.receiveWorkspace({InstanceReady:true, Configs:[], Chats:[], State:{Projects:[{ID:'p',Name:'项目'}]}})
  vm.openAgentHub()

  // Codex 0 账号默认落入添加页，直接展示 3 张大卡片（无底部导入模板链接），左栏统一添加，不再重复堆叠「+ 添加第一个账号」虚线框。
  const codexEmpty = await renderPanel(vm)
  assert.match(codexEmpty, /class="railAddSelect"[^>]*aria-label="添加账号"/)
  assert.doesNotMatch(codexEmpty, /railEmptyBtn|添加第一个账号/)
  assert.match(codexEmpty, /class="addModeGrid threeCol"[\s\S]*登录官方账号[\s\S]*填 API Key \/ 中转站[\s\S]*导入 \.codex 目录/)
  assert.doesNotMatch(codexEmpty, /导入账号配置|导入 JSON 模板|addFooterLink/)
  assert.match(codexEmpty, /class="addModeCard primary"/)
  const checkMode = async expected => {
    const html = await renderPanel(vm)
    assert.deepEqual([...html.matchAll(/class="addModeCard([^"]*)"/g)].map(m => m[1].trim()), expected)
    assert.doesNotMatch(html, /colorPalette|colorSwatch/)
  }

  // 展开 API 表单与导入目录表单时均无标识色彩球，按 Esc 优先收起子表单不关闭弹窗。
  await vm.openCodexProviderForm()
  assert.ok(vm.codexProviderForm)
  await checkMode(['', 'active', ''])
  vm.hubKey({key:'Escape',preventDefault(){},stopPropagation(){}})
  assert.equal(vm.codexProviderForm, null)
  assert.equal(vm.agentHubOpen, true)

  await vm.openMountForm()
  assert.equal(vm.mountOpen, true)
  await checkMode(['', '', 'active'])
  vm.hubKey({key:'Escape',preventDefault(){},stopPropagation(){}})
  assert.equal(vm.mountOpen, false)
  assert.equal(vm.agentHubOpen, true)
  await checkMode(['primary', '', ''])

  // Claude Code 提供 2 种主方式（无 Codex API/中转站项）。
  vm.chooseProvider('Claude Code')
  const claudeEmpty = await renderPanel(vm)
  assert.match(claudeEmpty, /class="addModeGrid"[\s\S]*登录新账号[\s\S]*导入 \.claude 目录/)
  assert.doesNotMatch(claudeEmpty, /填 API Key \/ 中转站/)
})

test('Codex API Key 账号与第三方 Responses 中转站保留接口与密钥配置卡、支持保存清密钥、失败保稿与外部目录只读保护', async () => {
  const {vm,window,actions} = panel()
  const managed = {Name:'CodexAPI',Label:'官方 API',Home:'D:/app/agent-homes/codex-1',Color:'#365bce',Model:'gpt-5.4',Effort:'medium',Limit:3,Timeout:3,Role:''}
  const mounted = {Name:'Mounted',Label:'本机目录',Home:'D:/users/me/.codex'}
  const packet = {
    InstanceReady:true, Configs:[managed, mounted], Chats:[], State:{Projects:[{ID:'p',Name:'项目'}]},
    Health:{
      CodexAPI:{Login:'已登录（API 密钥）',AuthMode:'apikey',Provider:'openai',ServiceHost:'api.openai.com',BaseURL:'',Managed:true,Quota:''},
      Mounted:{Login:'已登录（API 密钥）',AuthMode:'apikey',Provider:'custom',ServiceHost:'relay.local',BaseURL:'https://relay.local/v1',Managed:false,Quota:''},
    },
  }
  window.receiveWorkspace(packet)
  vm.openAgentHub()

  // 新建表单：切换预设立刻清密钥；自定义模式可填 BaseURL 与提供方名；明确提示仅支持 Responses API。
  await vm.openCodexProviderForm()
  assert.match(await renderPanel(vm), /OpenAI Responses API[\s\S]*\/v1\/responses/)
  assert.equal(vm.codexProviderForm.Independent, false)
  vm.codexProviderForm.ResourceHome = 'D:/custom/.codex'
  vm.codexProviderForm.Independent = true
  assert.doesNotMatch(await renderPanel(vm), /aria-label="Codex 资源来源"/)
  vm.codexProviderForm.Independent = false
  vm.codexProviderKey = 'sk-old-openai'
  vm.applyCodexPreset('openrouter')
  assert.equal(vm.codexProviderKey, '')
  assert.equal(vm.codexProviderForm.BaseURL, 'https://openrouter.ai/api/v1')
  vm.applyCodexPreset('custom')
  assert.equal(vm.codexProviderForm.BaseURL, '')
  vm.onCodexBaseInput('https://relay.example.com/v1')
  vm.codexProviderForm.ProviderName = '团队网关'
  vm.codexProviderForm.Label = '中转主力'
  vm.codexProviderKey = 'sk-relay-secret'

  // 表单内免费测通拉取模型候选，自动打开下拉并支持搜索过滤和 Esc 优先关闭下拉。
  await vm.probeCodexProviderForm()
  const probeCmd = actions.findLast(a => a.Action === 'probeCodexProvider')
  assert.equal(probeCmd.CodexProvider.BaseURL, 'https://relay.example.com/v1')
  assert.equal(probeCmd.CodexProvider.Key, 'sk-relay-secret')
  window.receiveWorkspace({
    ...packet, CodexProviderSeq:probeCmd.SendID, CodexProviderBusy:false,
    CodexProviderModels:['gpt-5.4','gpt-5.4-mini','o3-pro'], CodexProviderNotice:'3 个模型 · 118 ms',
  })
  assert.equal(vm.codexModelMenuOpen, true)
  vm.onCodexProviderModelInput('mini')
  assert.deepEqual(Array.from(vm.codexProviderFilteredModels), ['gpt-5.4-mini'])
  vm.hubKey({key:'Escape',preventDefault(){},stopPropagation(){}})
  assert.equal(vm.codexModelMenuOpen, false)
  assert.ok(vm.codexProviderForm)
  vm.pickCodexProviderModel('gpt-5.4-mini')
  vm.codexProviderForm.Effort = 'high'

  // 提交新建：立刻清空临时密钥；失败保稿，成功后自动选中刚建好的新账号。
  await vm.submitCodexProviderForm()
  const addCmd = actions.findLast(a => a.Action === 'addCodexProvider')
  assert.equal(vm.codexProviderKey, '')
  assert.equal(addCmd.CodexProvider.ResourceHome, 'D:/custom/.codex')
  assert.equal(addCmd.CodexProvider.Key, 'sk-relay-secret')
  assert.equal(addCmd.CodexProvider.BaseURL, 'https://relay.example.com/v1')
  assert.equal(addCmd.CodexProvider.ProviderName, '团队网关')
  assert.equal(addCmd.CodexProvider.Model, 'gpt-5.4-mini')
  assert.equal(addCmd.CodexProvider.Effort, 'high')
  window.receiveWorkspace({...packet, CodexProviderSeq:addCmd.SendID, CodexProviderBusy:false, CodexProviderNotice:'密钥无效'})
  assert.ok(vm.codexProviderForm)
  assert.equal(vm.instances.codexProviderNotice, '密钥无效')

  vm.codexProviderKey = 'sk-relay-valid'
  await vm.submitCodexProviderForm()
  const addOk = actions.findLast(a => a.Action === 'addCodexProvider')
  assert.equal(vm.codexProviderKey, '')
  const created = {Name:addOk.CodexProvider.Profile, Label:'中转主力', Home:'D:/app/agent-homes/codex-new'}
  window.receiveWorkspace({...packet, Configs:[...packet.Configs, created], CodexProviderSeq:addOk.SendID, CodexProviderBusy:false, CodexProviderNotice:''})
  assert.equal(vm.codexProviderForm, null)
  assert.equal(vm.hubView.kind, 'profile')
  assert.equal(vm.hubView.id, created.Name)

  // 选中托管账号保留清爽平铺的「接口与密钥配置」卡（无高级设置套娃），保存后保留后端既有字段并即刻清空临时密钥。
  await vm.selectRailItem(vm.railGroups[0].items[0])
  assert.equal(vm.editingProvider?.Profile, 'CodexAPI')
  assert.equal(vm.editingProviderBaseChanged, false)
  const managedHtml = await renderPanel(vm)
  assert.match(managedHtml, /detailHomeLine[\s\S]*D:\/app\/agent-homes\/codex-1[\s\S]*accountConfigCard[\s\S]*接口与密钥配置[\s\S]*获取模型 \/ 检查连通[\s\S]*>保存</)
  assert.doesNotMatch(managedHtml, /configAdvanced|colorPalette|colorSwatch|外部目录 · 只读/)
  vm.editingProviderKey = 'sk-rotated'
  await vm.saveProfileConfig()
  const saveProv = actions.findLast(a => a.Action === 'saveCodexProvider')
  assert.equal(vm.editingProviderKey, '')
  assert.equal(saveProv.CodexProvider.Key, 'sk-rotated')
  assert.equal(saveProv.CodexProvider.Label, '官方 API')
  assert.equal(saveProv.CodexProvider.Color, '#365bce')
  assert.equal(saveProv.CodexProvider.Model, 'gpt-5.4')
  assert.equal(saveProv.CodexProvider.Effort, 'medium')
  window.receiveWorkspace({...packet, CodexProviderSeq:saveProv.SendID, CodexProviderBusy:false, CodexProviderNotice:''})
  assert.equal(vm.editingProfileDirty, false)

  // 平铺配置内更换 BaseURL 强制重填密钥，按 Esc 脏关闭确认不泄露密钥并清空 Key。
  vm.applyEditingPreset('openrouter')
  assert.equal(vm.editingProviderBaseChanged, true)
  assert.match(await renderPanel(vm), /更换接口地址后需重新填写新站点密钥/)
  vm.editingProviderKey = 'sk-dirty-secret'
  assert.equal(vm.hubLocked, true)
  window.confirm = msg => { assert.doesNotMatch(msg, /sk-dirty-secret/); return false }
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.equal(vm.editingProvider?.Profile, 'CodexAPI')
  assert.equal(vm.editingProviderKey, 'sk-dirty-secret')
  window.confirm = () => true
  vm.paletteKey({key:'Escape'})
  await new Promise(r => setImmediate(r))
  assert.equal(vm.agentHubOpen, false)
  assert.equal(vm.editingProviderKey, '')

  // 非托管手动挂载目录零空壳配置卡，仅在概览卡底部 1 行展示只读路径与「外部目录 · 只读」轻标。
  vm.openAgentHub()
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.equal(vm.editingProvider, null)
  const mountedHtml = await renderPanel(vm)
  assert.match(mountedHtml, /detailHomeLine[\s\S]*配置目录[\s\S]*D:\/users\/me\/\.codex[\s\S]*外部目录 · 只读[\s\S]*复制/)
  assert.doesNotMatch(mountedHtml, /accountConfigCard|configProviderSection|externalHomeCard/)
})

test('Codex 账号按认证模式差异化展示、独立额度行、行内测通与模型收藏联动', async () => {
  const {vm,window,actions} = panel()
  const reset = Date.now() + 3600000
  const Configs = [
    {Name:'OAuth',Label:'官方号',Home:'D:/h/oauth'},
    {Name:'OpenAIKey',Label:'按量号',Home:'D:/h/codex-api'},
    {Name:'RelayKey',Label:'中转号',Home:'D:/h/codex-relay'},
    {Name:'CustomProv',Label:'自建号',Home:'D:/h/custom'},
  ]
  const packet = {
    InstanceReady:true, Configs, Chats:[], State:{Projects:[{ID:'p',Name:'项目'}]},
    Health:{
      OAuth:{Login:'已登录（ChatGPT）',AuthMode:'chatgpt',Plan:'plus',ServiceHost:'Codex 默认服务',Managed:true,CheckedAt:Math.floor(Date.now()/1000),Windows:[{Label:'5 小时',Remaining:82,ResetsAt:Math.floor(reset/1000)}]},
      OpenAIKey:{Login:'已登录（API 密钥）',AuthMode:'apikey',Provider:'openai',ServiceHost:'api.openai.com',BaseURL:'',Managed:true,Quota:'额度暂不可用'},
      RelayKey:{Login:'已登录（API 密钥）',AuthMode:'apikey',Provider:'OpenRouter',ServiceHost:'openrouter.ai',BaseURL:'https://openrouter.ai/api/v1',Managed:true,Quota:'额度暂不可用'},
      CustomProv:{Login:'已配置（自定义提供方）',AuthMode:'custom',Provider:'gateway',ServiceHost:'gateway.corp',BaseURL:'https://gateway.corp/v1',Managed:false,Quota:'额度暂不可用'},
    },
  }
  window.receiveWorkspace(packet)
  vm.openAgentHub()

  // custom 与 apikey 均视为就绪（左栏状态绿灯 ok，不误报未登录或告警）；OAuth 额度独占独立宽敞行。
  assert.ok(vm.railGroups[0].items.every(i => i.statusClass === 'ok'))
  const [oauth, apiRow, relayRow, customRow] = vm.codexAccounts
  assert.equal(oauth.authBadge.kind, 'chatgpt')
  assert.equal(apiRow.authBadge.kind, 'apikey')
  assert.equal(relayRow.authBadge.kind, 'relay')
  assert.equal(customRow.authBadge.kind, 'custom')
  assert.equal(customRow.loggedIn, true)
  assert.equal(customRow.needsLogin, false)
  assert.equal(apiRow.windows.length, 0)
  assert.equal(apiRow.quota, '')
  assert.equal(customRow.quota, '')

  const oauthHtml = await renderPanel(vm)
  assert.match(oauthHtml, /ChatGPT · Plus[\s\S]*accountQuotaRow/)
  assert.doesNotMatch(oauthHtml, /额度暂不可用|accountMoreBtn|accountMoreMenu/)

  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.match(await renderPanel(vm), /API 密钥 · api\.openai\.com/)

  // apikey 免费测通仅提交 Profile（前端不接触密钥），回执写入测通徽标；配置区内拉取模型则同步至下方模型目录，且不误露重新登录/退出登录。
  await vm.selectRailItem(vm.railGroups[0].items[2])
  await vm.probeCodexAccountRow(relayRow)
  const rowProbe = actions.findLast(a => a.Action === 'probeCodexProvider')
  assert.deepEqual({...rowProbe.CodexProvider}, {Profile:'RelayKey'})
  window.receiveWorkspace({...packet, CodexProviderSeq:rowProbe.SendID, CodexProviderBusy:false, CodexProviderModels:['gpt-5.4'], CodexProviderNotice:'16 个模型 · 120 ms'})
  const relayHtml = (await renderPanel(vm)).replace(/<!--[\s\S]*?-->/g, '')
  assert.match(relayHtml, /OpenRouter · openrouter\.ai[\s\S]*class="codexProbeBadge ok"[^>]*>✓ 16 个模型 · 120 ms<[\s\S]*configProviderSection[\s\S]*modelCatalogCard/)
  assert.doesNotMatch(relayHtml, /重新登录|退出登录/)
  await vm.probeEditingProvider()
  const formProbe = actions.findLast(a => a.Action === 'probeCodexProvider')
  window.receiveWorkspace({...packet, CodexProviderSeq:formProbe.SendID, CodexProviderBusy:false, CodexProviderModels:['gpt-5.4'], CodexProviderNotice:'1 个模型 · 80 ms'})
  assert.equal(vm.activeAccountModels[0]?.id, 'gpt-5.4')

  // 自定义提供方账号不误露 OAuth 登录或接口覆写。
  await vm.selectRailItem(vm.railGroups[0].items[3])
  const customHtml = (await renderPanel(vm)).replace(/<!--[\s\S]*?-->/g, '')
  assert.match(customHtml, /自定义 · gateway\.corp/)
  assert.doesNotMatch(customHtml, /重新登录|退出登录|configProviderSection/)
})

test('侧栏在服务总览模式下就地聚焦项目不跳回对话，双状态灯与顶栏全项目错误角标同时可见', async () => {
  const { vm, window } = panel()
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  window.receiveDesktop({
    Tasks: {
      p: [
        { ID: 'web', Name: '前端', Service: true, Favorite: true, Info: { pid: 101 } },
        { ID: 'worker', Name: '构建', Service: false, HasError: true, ErrorCount: 3, Info: { status: 'failed' } },
      ],
      q: [{ ID: 'api', Name: '接口', Service: true, Info: {} }],
    },
  })
  assert.equal(vm.projectRunningCount('p'), 1)
  assert.equal(vm.projectErrorCount('p'), 3)
  assert.equal(vm.totalIssueCount, 1)
  // 对话顶栏与侧栏项目行同时呈现运行绿灯、错误红灯与全项目错误提示。
  const chatHtml = await renderPanel(vm)
  assert.match(chatHtml, /class="projLamp on"[\s\S]*class="projLamp err"/)
  assert.match(chatHtml, /class="errDot"/)
  assert.match(chatHtml, /class="navIssueBadge"[^>]*>1</)
  // 切入服务总览后点击侧栏项目只聚焦高亮，不再强行踢回对话页。
  vm.servicesOpen = true
  vm.toggleProjectRow('q')
  assert.equal(vm.servicesOpen, true)
  assert.equal(vm.focusedProjectID, 'q')
})

test('统一观测区支持跨项目多标签日志、聚合全部流、历史运行切换、左日志右终端并排与停靠位置切换', async () => {
  const { vm, window, actions } = panel()
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  window.receiveDesktop({
    Tasks: {
      p: [{ ID: 'dev', Name: '开发', Service: true, HasPrevLog: true, Info: { pid: 10 } }],
      q: [{ ID: 'api', Name: '接口', Service: true, HasError: true, ErrorCount: 2, Info: { pid: 20 } }],
    },
  })
  vm.openLogTab('p', 'dev')
  vm.openLogTab('q', 'api')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['dev', 'api'])
  assert.equal(vm.activeLogTabId, 'api')
  assert.equal(vm.dockProject.ID, 'q')
  // 打开全部服务聚合日志流。
  vm.openAllLogs()
  assert.equal(vm.isAllLogs, true)
  assert.equal(vm.activeLogTabId, 'all')
  assert.equal(vm.logTabItems[0].id, 'all')
  // 切换标签与关闭标签自动落到相邻标签。
  vm.selectLogTab('dev')
  assert.equal(vm.activeLogTabId, 'dev')
  assert.equal(vm.dockProject.ID, 'p')
  vm.togglePrevLog(1)
  assert.equal(vm.logPrevMode[1], true)
  vm.closeLogTab('dev')
  assert.notEqual(vm.activeLogTabId, 'dev')
  // 开启左日志 + 右终端并排模式，两栏同时挂载且日志切回自动退出并排。
  vm.toggleTermSplit()
  assert.equal(vm.termSplit, true)
  assert.equal(vm.dockMode, 'split-term')
  assert.equal(vm.outputPanes.length, 2)
  assert.equal(vm.outputPanes[0].id, 1)
  assert.equal(vm.outputPanes[1].terminal, true)
  assert.equal(actions.at(-1).Desktop.Console, vm.dockProject.ID)
  vm.toggleTermSplit()
  assert.equal(vm.termSplit, false)
  // 停靠位置切换支持 auto / bottom / right，并退出最大化。
  vm.expanded = true
  vm.setDockPlacement('bottom')
  assert.equal(vm.dockPlacement, 'bottom')
  assert.equal(vm.effectiveDockPlacement, 'bottom')
  assert.equal(vm.expanded, false)
})

test('对话命令只在项目回复中提供单行执行，按工作树打开终端并保留草稿', () => {
  const {vm,push,actions,window} = panel()
  const s = {...vm.active, ID:22, Project:'p', WorktreeDir:'D:\\tree', Status:'已完成'}
  push([s])
  vm.select(s)
  const line = 'tailscale ping 100.102.171.69'
  const body = '```powershell\n' + line + '\n```'
  assert.match(vm.historyHTML({Body:body}), /codeRunBtn" data-shell="powershell"/)
  for (const Body of [body.slice(0,-3), body.replace(line,'echo a\necho b'), body.replace('powershell','js'),
    body.replace(line,'# 注释'), body.replace(line,'echo a\u202eb')]) {
    assert.doesNotMatch(vm.historyHTML({Body}), /codeRunBtn/)
  }
  const run = {dataset:{session:'22',shell:'powershell'}, closest:() => ({querySelector:() => ({dataset:{copyCode:line}})})}
  const click = () => vm.onHistoryClick({target:{closest:sel => sel === '.codeRunBtn' ? run : null}})
  vm.shellInput[vm.shellKey] = '未提交'
  click()
  click()
  const inputs = actions.filter(a => a.Desktop?.Op === 'input')
  assert.equal(inputs.length,1)
  const d = inputs[0].Desktop
  assert.deepEqual([d.Project,d.Console,d.WorktreeDir,d.Shell,d.Line],['p','p',s.WorktreeDir,'powershell',line])
  assert.equal(vm.shellInput[vm.shellKey],'未提交')
  assert.ok(vm.consoleOpen && vm.dockVisible)
  window.receiveDesktop({Console:'p',WorktreeDir:s.WorktreeDir,ShellRunning:true,ShellKind:'powershell'})
  vm.runChatCommand('echo hi','cmd')
  assert.equal(actions.at(-1).Desktop.Slot,1)
  assert.equal(actions.at(-1).Desktop.Shell,'cmd')
})

test('细粒度操作锁按任务与终端槽位隔离，代际号拦截旧快照并自动补齐后端运行中终端槽位', () => {
  const { vm, window, actions } = panel()
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  const Tasks = {
    p: [{ ID: 'web', Name: '前端', Service: true, Info: {} }, { ID: 'lint', Name: '检查', Info: {} }],
    q: [{ ID: 'api', Name: '接口', Service: true, Info: {} }],
  }
  window.receiveDesktop({ Tasks })
  // 启动 web 只锁定 web，不阻塞 lint、跨项目 api 或终端提交命令。
  vm.desktop('start', 'p', 'web')
  assert.equal(vm.isTaskPending('web', 'p'), true)
  assert.equal(vm.isTaskPending('lint', 'p'), false)
  assert.equal(vm.isTaskPending('api', 'q'), false)
  assert.equal(vm.isShellPending(), false)
  // 终端输入在服务启动期间仍可正常执行且有独立槽位锁。
  vm.inspectProject('p', '', 'console')
  vm.shellInput[vm.shellKey] = 'echo hi'
  vm.submitLine()
  assert.equal(actions.at(-1).Desktop.Op, 'input')
  assert.equal(vm.isShellPending(), true)
  // 后端返回 ShellSlots 时自动将运行中的其他槽位合入 termTabs。
  window.receiveDesktop({
    Tasks, Console: 'p', Slot: 0, ShellRunning: true, ShellSeq: 1, Output: 'hi\n',
    ShellSlots: [{ Slot: 0, Shell: 'cmd', Running: true }, { Slot: 2, Shell: 'powershell', Running: true }],
  })
  assert.deepEqual(Array.from(vm.termTabs), [0, 2])
  // 切换槽位后带旧代际号的乱序快照被拦截，不污染新终端画布。
  vm.switchSlot(2)
  window.receiveDesktop({ Tasks, Console: 'p', Slot: 2, ShellRunning: true, ShellSeq: 99, Output: 'stale-from-old-gen' }, false, 1)
  assert.equal(vm.shellText, '')
})

test('服务快照乱序不回退启动状态，保留错误反馈、解锁和轮询', () => {
  const {vm, window, sandbox} = panel()
  const delays = []
  sandbox.document = {hidden:false}
  window.setTimeout = (_, ms) => delays.push(ms)
  window.clearTimeout = () => {}
  const snap = pid => ({Tasks:{p:[{ID:'web', Service:true, Info:{pid}}]}})
  vm.desktop()
  vm.desktop('start','p','web')
  window.receiveDesktop(snap(88), false, 2)
  window.receiveDesktop({...snap(0), Error:'旧请求反馈'}, false, 1)
  assert.equal(vm.taskMap.p[0].Info.pid, 88)
  assert.equal(vm.isTaskPending('web','p'), false)
  assert.equal(vm.serviceError, '旧请求反馈')
  assert.equal(delays.at(-1), vm.pollInterval)
})

test('服务快照按后端采集顺序合并慢操作和 SSE，不依赖请求发起顺序', () => {
  const {vm, window} = panel()
  const snap = (Revision,pid) => ({Revision,Tasks:{p:[{ID:'web',Service:true,Info:{pid}}]},Projects:{p:{LastUsed:Revision}}})
  vm.desktop('start','p','web')
  vm.desktop()
  window.receiveDesktop(snap(1,0), false, 2)
  window.receiveDesktop(snap(3,88), false, 1)
  assert.equal(vm.taskMap.p[0].Info.pid,88)
  window.receiveDesktop(snap(2,0), true)
  assert.equal(vm.taskMap.p[0].Info.pid,88)
  window.receiveDesktop(snap(5,0), true)
  window.receiveDesktop(snap(4,88), false, 3)
  assert.equal(vm.taskMap.p[0].Info.pid,0)
  assert.equal(vm.projectMeta.p.LastUsed,5)
})

test('空闲态停止桌面轮询实现 0 RPS 节能，失焦降频且 desktop-dirty 可唤醒刷新', () => {
  const { vm, window, sandbox, actions } = panel()
  const delays = []
  sandbox.document = { hidden: false }
  window.setTimeout = (fn, ms) => { delays.push(ms); return delays.length }
  window.clearTimeout = () => {}
  // 无运行服务且终端未打开时，receiveDesktop 不再安排下一次定时轮询。
  window.receiveDesktop({ Tasks: { p: [{ ID: 'dev', Name: '服务', Service: true, Info: { pid: 0 } }] } })
  assert.deepEqual(delays, [])
  // 有运行服务时恢复按 pollInterval 轮询；窗口失焦后降频为 4 倍（下限 5000ms）。
  vm.globalSettings.advanced.pollIntervalMs = 1500
  window.receiveDesktop({ Tasks: { p: [{ ID: 'dev', Name: '服务', Service: true, Info: { pid: 88 } }] } })
  assert.equal(delays.at(-1), 1500)
  vm.onWindowBlur()
  assert.equal(delays.at(-1), 6000)
  // 收到 desktop-dirty 唤醒信号安排防抖刷新（80ms）。
  const before = delays.length
  vm.onDesktopDirty()
  assert.equal(delays.length, before + 1)
  assert.equal(delays.at(-1), 80)
  assert.ok(actions.length >= 0)
})

test('日志交给 Agent 支持新建与追加双模式并保持观测区开启', async () => {
  const redacted = []
  const { vm, window } = panel(async (path, opt) => {
    redacted.push([path, JSON.parse(opt.body)])
    return waveResponse({ text: '[脱敏日志]' })
  })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'proj-1', Name: '电商后台' }] } })
  window.receiveDesktop({ Tasks: { 'proj-1': [{ ID: 'api', Name: '订单服务', Service: true, Info: {} }] } })
  vm.inspectProject('proj-1', 'api')
  window.receiveDesktop({ Watch: 'api', Log: 'ERROR db timeout', LogSeq: 1 })
  await vm.explainLog(1, 'new')
  assert.match(redacted[0][1].Text, /ERROR db timeout/)
  assert.equal(vm.dock, true)
  assert.equal(vm.draft.write, false)
  // 追加模式直接拼接到同项目当前草稿末尾，保留原有提问且不新开会话。
  const currentSessionID = vm.current
  vm.draft.text = '请结合下面报错继续定位'
  await vm.explainLog(1, 'append')
  assert.equal(vm.current, currentSessionID)
  assert.match(vm.draft.text, /请结合下面报错继续定位[\s\S]*---[\s\S]*\[脱敏日志\]/)
  assert.equal(vm.dock, true)
})

test('项目设置实时跟踪运行中任务、支持复制命令、环依赖与超时校验及 .env 导入预览合并', async () => {
  let savedProject = null
  const { vm, window } = panel(async (url, opt) => {
    if (url.startsWith('/api/projects/env-file')) {
      return waveResponse({
        file: '.env',
        files: [{
          name: '.env',
          entries: [
            { key: 'PORT', value: '8080', secret: false },
            { key: 'API_SECRET', value: 's3cr3t', secret: true },
          ],
        }],
      })
    }
    if (url === '/api/projects/save') {
      savedProject = JSON.parse(opt.body).project
      return waveResponse({ ok: true })
    }
    return waveResponse({})
  })
  window.receiveDesktop({ Tasks: { p: [{ ID: 't1', Name: 'API', Service: true, Info: { pid: 55 } }] } })
  vm.openDraftInSettings({
    id: 'p', name: '示例', dir: 'D:\\demo', env: 'PORT=3000', opener: '',
    runtime: { java: '', node: '', manager: '' },
    tasks: [
      { id: 't1', name: 'API', command: 'go run .', dir: 'apps/api', env: 'GIN_MODE=debug', service: true, favorite: true, readyTimeoutSec: 30, dependsOn: [] },
    ],
  }, { hasRunning: true, runningTasks: ['t1'] })
  assert.equal(vm.isSettingsTaskRunning('t1'), true)
  assert.equal(vm.settingsHasRunning, true)
  // 任务停止后实时解除锁定，无需重开设置弹窗。
  window.receiveDesktop({ Tasks: { p: [{ ID: 't1', Name: 'API', Service: true, Info: { pid: 0 } }] } })
  assert.equal(vm.isSettingsTaskRunning('t1'), false)
  assert.equal(vm.settingsHasRunning, false)
  // 复制任务生成独立 ID 与副本名称。
  vm.duplicateSettingsTask(0)
  assert.equal(vm.settingsDraft.tasks.length, 2)
  assert.notEqual(vm.settingsDraft.tasks[1].id, 't1')
  assert.match(vm.settingsDraft.tasks[1].name, /副本/)
  // 环依赖即时检出并阻断保存。
  const [a, b] = vm.settingsDraft.tasks
  a.dependsOn = [b.id]
  b.dependsOn = [a.id]
  assert.match(vm.settingsDepCycle, /依赖存在循环/)
  await vm.saveProjectSettings()
  assert.equal(savedProject, null)
  assert.match(vm.settingsError, /依赖存在循环/)
  // 解除环依赖但填写非法超时（<3）仍被拦截。
  b.dependsOn = []
  a.dependsOn = []
  a.readyTimeoutSec = 1
  await vm.saveProjectSettings()
  assert.equal(savedProject, null)
  assert.match(vm.settingsError, /3–300/)
  a.readyTimeoutSec = 45
  // .env 导入预览标记同名覆盖、默认遮罩密钥并合并到环境变量表。
  await vm.loadProjectEnvFile()
  assert.equal(vm.envImportOpen, true)
  assert.equal(vm.envImportRows.length, 2)
  assert.equal(vm.envImportRows[0].exists, true)
  assert.equal(vm.envImportRows[1].secret, true)
  vm.applyEnvImport()
  assert.equal(vm.envImportOpen, false)
  assert.match(vm.settingsDraft.env, /PORT=8080/)
  assert.match(vm.settingsDraft.env, /API_SECRET=s3cr3t/)
  assert.equal(vm.envRows.find(r => r.key === 'API_SECRET').revealed, false)
  await vm.saveProjectSettings()
  assert.ok(savedProject)
  assert.equal(savedProject.tasks[0].dir, 'apps/api')
  assert.equal(savedProject.tasks[0].env, 'GIN_MODE=debug')
  assert.equal(savedProject.tasks[0].readyTimeoutSec, 45)
})

test('项目设置兼容后端 runningTasks 对象映射，聚合流与并排终端源码跳转及历史态重启切回当前流', async () => {
  const fileCalls = []
  const { vm, window } = panel(async url => {
    fileCalls.push(url)
    return waveResponse({ Path: 'src/app.ts', Content: 'export const ok = 1\n', Lines: 1, Size: 20 })
  })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  // 未收桌面任务快照前，runningTasks 映射（map[string]bool）可准确识别单条运行中任务。
  vm.openDraftInSettings({
    id: 'q', name: '后端', dir: 'D:\\backend', env: '', opener: '',
    runtime: { java: '', node: '', manager: 'bun' },
    tasks: [
      { id: 't1', name: 'API', command: 'bun run dev', service: true, favorite: true, dependsOn: [] },
      { id: 't2', name: 'Worker', command: 'bun run worker', service: true, favorite: false, dependsOn: [] },
    ],
  }, { hasRunning: true, runningTasks: { t1: true, t2: false } })
  assert.equal(vm.isSettingsTaskRunning('t1'), true)
  assert.equal(vm.isSettingsTaskRunning('t2'), false)
  assert.equal(vm.settingsHasRunning, true)
  vm.closeProjectSettings()
  assert.match(readFileSync(require.resolve('./panel.html'), 'utf8'), /<option value="bun">bun<\/option>/)

  // 聚合流点击来自项目 q 的日志行链接时，按 data-project-id 精确打开项目 q 源码。
  window.receiveDesktop({
    Tasks: {
      p: [{ ID: 'web', Name: '前端', Service: true, HasPrevLog: true, Info: { pid: 10 } }],
      q: [{ ID: 'api', Name: '接口', Service: true, Info: { pid: 20 } }],
    },
  })
  vm.active.WorktreeDir = 'D:/trees/wt-1'
  vm.openAllLogs()
  const makeLink = (file, line, projectId, inShell) => {
    const link = {
      dataset: { openFile: file, openLine: String(line) },
      closest(sel) {
        if (sel.includes('logFileLink')) return link
        if (sel.includes('data-project-id')) return projectId ? { dataset: { projectId } } : null
        if (sel.includes('shellCanvas')) return inShell ? {} : null
        return null
      },
    }
    return { target: link, preventDefault() {}, stopPropagation() {} }
  }
  await vm.onLogClick(makeLink('src/api.go', 12, 'q', false), false)
  assert.match(fileCalls.at(-1), /project=q&path=src%2Fapi\.go/)
  assert.doesNotMatch(fileCalls.at(-1), /worktreeDir=/)

  // 日志+终端并排模式下，点击终端画布内的文件链接正确携带当前工作树目录。
  vm.openLogTab('p', 'web')
  vm.toggleTermSplit()
  await vm.onLogClick(makeLink('src/app.ts', 3, '', true), false)
  assert.match(fileCalls.at(-1), /project=p&path=src%2Fapp\.ts&worktreeDir=D%3A%2Ftrees%2Fwt-1/)

  // 处于历史运行日志（prev）时点击重启，自动切回当前流并在结构化模式下保留筛选词。
  vm.toggleTermSplit()
  vm.togglePrevLog(1)
  assert.equal(vm.logPrevMode[1], true)
  vm.mainLog.receiveSnapshot({
    entries: [{ id: 1, atMs: Date.now(), stream: 'stdout', level: 'error', raw: 'ERROR boom', taskId: 'web', projectId: 'p', taskName: '前端' }],
    hasPrev: true, truncated: false, lastId: 1,
  })
  vm.mainLog.query = 'boom'
  vm.paneAction(vm.mainLog, 'restart')
  assert.equal(vm.logPrevMode[1], false)
  assert.equal(vm.mainLog.query, 'boom')
})

test('托管 Codex API 更换接口地址时清空旧模型、失败保留草稿且成功即同步基线解除脏态', async () => {
  const { vm, window, actions } = panel()
  const managed = {
    Name: 'CodexAPI', Label: '官方 API', Home: 'D:/app/agent-homes/codex-1', Color: '#365bce',
    Model: 'gpt-5.4', Effort: 'medium', Limit: 3, Timeout: 3, Role: '', Disabled: false,
  }
  const packet = {
    InstanceReady: true, Configs: [managed], Chats: [], State: { Projects: [{ ID: 'p', Name: '项目' }] },
    Health: {
      CodexAPI: { Login: '已登录（API 密钥）', AuthMode: 'apikey', Provider: 'openai', ServiceHost: 'api.openai.com', BaseURL: '', Managed: true, Quota: '' },
    },
  }
  window.receiveWorkspace(packet)
  await vue.nextTick()
  vm.openAgentHub()
  assert.equal(vm.editingProvider?.Profile, 'CodexAPI')
  assert.equal(vm.editingProviderBaseChanged, false)

  // 更换 BaseURL 未填新密钥时拦截提交；填写新密钥后清空旧 Model/Effort 发起 saveCodexProvider。
  vm.applyEditingPreset('openrouter')
  assert.equal(vm.editingProviderBaseChanged, true)
  const countBefore = actions.filter(a => a.Action === 'saveCodexProvider').length
  await vm.saveProfileConfig()
  assert.equal(actions.filter(a => a.Action === 'saveCodexProvider').length, countBefore)
  assert.match(vm.instances.codexProviderNotice, /更换接口地址后请重新填写 API 密钥/)

  vm.editingProviderKey = 'sk-openrouter-new'
  await vm.saveProfileConfig()
  const firstSave = actions.findLast(a => a.Action === 'saveCodexProvider')
  assert.ok(firstSave)
  assert.equal(vm.editingProviderKey, '')
  assert.equal(firstSave.CodexProvider.BaseURL, 'https://openrouter.ai/api/v1')
  assert.equal(firstSave.CodexProvider.ProviderName, 'OpenRouter')
  assert.equal(firstSave.CodexProvider.Model, '')
  assert.equal(firstSave.CodexProvider.Effort, '')

  // 保存失败：保留草稿与 BaseURL 变更状态，不覆盖基线。
  window.receiveWorkspace({
    ...packet,
    CodexProviderSeq: firstSave.SendID,
    CodexProviderBusy: false,
    CodexProviderNotice: '密钥验证失败',
  })
  assert.equal(vm.editingProvider?.preset, 'openrouter')
  assert.equal(vm.editingProviderBaseChanged, true)
  assert.equal(vm.editingProfileDirty, true)

  // 重试成功：立即同步本地基线并解除脏态，后续不再触发旧 BaseURL 变更告警。
  vm.editingProviderKey = 'sk-openrouter-ok'
  await vm.saveProfileConfig()
  const retrySave = actions.findLast(a => a.Action === 'saveCodexProvider')
  assert.notEqual(retrySave.SendID, firstSave.SendID)
  assert.equal(vm.editingProviderKey, '')
  const updatedHealth = {
    CodexAPI: { Login: '已登录（API 密钥）', AuthMode: 'apikey', Provider: 'OpenRouter', ServiceHost: 'openrouter.ai', BaseURL: 'https://openrouter.ai/api/v1', Managed: true, Quota: '' },
  }
  window.receiveWorkspace({
    ...packet,
    Health: updatedHealth,
    CodexProviderSeq: retrySave.SendID,
    CodexProviderBusy: false,
    CodexProviderNotice: '',
  })
  assert.equal(vm.editingProviderBaseChanged, false)
  assert.equal(vm.editingProfileDirty, false)
  assert.equal(vm.editingProvider?.OriginalBaseURL, 'https://openrouter.ai/api/v1')

  // 修改草稿后点「还原」可恢复已保存快照并清空临时密钥。
  vm.applyEditingPreset('custom')
  vm.editingProviderKey = 'sk-discard-me'
  assert.equal(vm.editingProfileDirty, true)
  vm.discardProfileEdits()
  assert.equal(vm.editingProfileDirty, false)
  assert.equal(vm.editingProviderKey, '')
  assert.equal(vm.editingProvider?.preset, 'openrouter')
})

test('SSE 日志流在窗口隐藏与快速恢复后按 since 增量续传并保留筛选上下文，关闭观测区不泄漏连接', async () => {
  const streams = []
  class MockEventSource {
    constructor(url) {
      this.url = url
      this.closed = false
      this.listeners = {}
      this.onopen = null
      this.onerror = null
      streams.push(this)
    }
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
    emit(type, data) { for (const fn of this.listeners[type] || []) fn({ data: JSON.stringify(data) }) }
    close() { this.closed = true }
  }
  const winListeners = {}
  const docListeners = {}
  const doc = {
    ...mockDialog(() => true),
    hidden: false,
    addEventListener(type, fn) { (docListeners[type] ||= []).push(fn) },
    removeEventListener() {},
  }
  const windowObj = {
    document: doc,
    addEventListener(type, fn) { (winListeners[type] ||= []).push(fn) },
    removeEventListener() {},
    setTimeout() { return 1 },
    clearTimeout() {},
    setInterval() { return 1 },
    clearInterval() {},
    requestAnimationFrame(fn) { fn(0); return 1 },
  }
  let vm
  const runtime = { ...vue, createApp: ({ setup }) => ({ mount() { vm = vue.proxyRefs(setup()) } }) }
  const mockFetch = async url => {
    if (String(url).startsWith('/api/settings')) return { ok: false, status: 500, text: async () => '' }
    return waveResponse({
      Chats: [], State: { Projects: [{ ID: 'p', Name: '后端' }] }, Models: [],
      Tasks: { p: [{ ID: 'api', Name: '接口', Service: true, Info: { pid: 101 } }] },
    })
  }
  moduleScript('./panel.ts').runInNewContext({
    window: windowObj, document: doc, fetch: mockFetch, EventSource: MockEventSource,
    module: { exports: {} }, render() {},
    require(name) { assert.equal(name, 'vue'); return runtime },
  })
  await new Promise(r => setImmediate(r))
  windowObj.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '后端' }] }, Models: [] })
  windowObj.receiveDesktop({ Tasks: { p: [{ ID: 'api', Name: '接口', Service: true, Info: { pid: 101 } }] } })
  vm.inspectProject('p', 'api')
  await vue.nextTick()

  const logStreams = () => streams.filter(s => s.url.startsWith('/api/logs/stream'))
  assert.equal(logStreams().length, 1)
  assert.match(logStreams()[0].url, /tasks=api&since=0&prev=0/)

  // 收到快照后设置搜索、排除词、等级筛选与暂停状态。
  logStreams()[0].emit('log-snapshot', {
    entries: [
      { id: 1, atMs: 1000, stream: 'stdout', level: 'info', raw: 'health ok', taskId: 'api', projectId: 'p', taskName: '接口' },
      { id: 2, atMs: 2000, stream: 'stderr', level: 'error', raw: 'ERROR timeout db', taskId: 'api', projectId: 'p', taskName: '接口' },
    ],
    hasPrev: false, truncated: false, lastId: 2,
  })
  vm.mainLog.query = 'timeout'
  vm.mainLog.exclude = 'health'
  vm.mainLog.level = 'err'
  vm.mainLog.paused = true

  // 先获焦再 250ms 内隐藏并立刻恢复：lastResumeAt 已在隐藏时清零，恢复必须按 since=2 增量续传且不丢失上下文。
  for (const fn of winListeners.focus || []) fn()
  doc.hidden = true
  for (const fn of docListeners.visibilitychange || []) fn()
  assert.equal(logStreams()[0].closed, true)

  doc.hidden = false
  for (const fn of docListeners.visibilitychange || []) fn()
  await vue.nextTick()
  assert.equal(logStreams().length, 2)
  assert.match(logStreams()[1].url, /tasks=api&since=2&prev=0/)
  assert.equal(vm.mainLog.query, 'timeout')
  assert.equal(vm.mainLog.exclude, 'health')
  assert.equal(vm.mainLog.level, 'err')
  assert.equal(vm.mainLog.paused, true)
  assert.equal(vm.mainLog.lastId, 2)

  // 切到独立对话（关闭观测区）时自动断开 SSE，防止后台泄漏。
  vm.create(vm.standaloneChat)
  await vue.nextTick()
  assert.equal(logStreams()[1].closed, true)
})

test('全部日志聚合流隔离单任务回退，右键菜单不暴露无关服务操作且按行归属项目排查', async () => {
  const redacted = []
  const { vm, window } = panel(async (path, opt) => {
    redacted.push([path, JSON.parse(opt.body)])
    return waveResponse({ text: '[聚合脱敏]' })
  })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  window.receiveDesktop({
    Tasks: {
      p: [{ ID: 'web', Name: '前端服务', Service: true, HasLog: true, HasPrevLog: true, Info: { pid: 10 } }],
      q: [{ ID: 'api', Name: '订单接口', Service: true, HasLog: true, Info: { pid: 20 } }],
    },
  })
  await vue.nextTick()
  // 先看 p/web（使 dockProject 停留在 p），再切到「全部日志」。
  vm.inspectProject('p', 'web')
  vm.openAllLogs()
  assert.equal(vm.isAllLogs, true)
  assert.equal(vm.paneTask(vm.mainLog), undefined)

  // 注入来自 q/api 的聚合日志行并模拟在该行上右键。
  vm.mainLog.receiveSnapshot({
    entries: [{ id: 1, atMs: Date.now(), stream: 'stderr', level: 'error', raw: 'ERROR q-db-fail', taskId: 'api', projectId: 'q', taskName: '订单接口' }],
    hasPrev: false, truncated: false, lastId: 1,
  })
  // 激活项目 q 的当前草稿，在聚合流来自 q/api 的日志行上右键应提供「附加到当前对话」并归属项目 q。
  vm.create('q')
  vm.draft.text = '先看看后端报错'
  const qSessionID = vm.current
  const rowTarget = {
    closest(sel) {
      if (sel.includes('data-project-id')) return { dataset: { projectId: 'q', entryId: '1' } }
      return null
    },
  }
  vm.openOutputMenu({ type: 'contextmenu', clientX: 24, clientY: 24, target: rowTarget }, vm.mainLog)
  const labels = Array.from(vm.ctxMenu.items.filter(i => !i.divider), i => i.label)
  assert.equal(vm.ctxMenu.title, '日志 · 全部服务聚合')
  for (const forbidden of ['重启任务', '清空日志', '查看上次运行日志', '插入分隔行', '导出日志 (.log)', '加入待排查片段', '交给 Agent 排查']) {
    assert.ok(!labels.includes(forbidden), `聚合流不应暴露单任务或重复菜单项：${forbidden}`)
  }
  const appendItem = vm.ctxMenu.items.find(i => i.label === '附加到当前对话')
  assert.ok(appendItem && !appendItem.disabled)
  appendItem.run()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(vm.current, qSessionID)
  assert.equal(redacted[0][1].Op, 'redact')
  assert.match(vm.draft.text, /先看看后端报错[\s\S]*---[\s\S]*\[聚合脱敏\]/)
})

test('Agent 管理支持左栏空组引导、editingProfileDirty 切号确认、relay.formDirty Esc 分层还原与状态绿灯同步', async () => {
  const { vm, window } = panel()
  const one = { Name: 'One', Label: '主力', Home: 'D:/one', Limit: 3, Timeout: 3, Role: '' }
  const two = { Name: 'Two', Label: '备用', Home: 'D:/two', Limit: 3, Timeout: 3, Role: '' }
  window.receiveWorkspace({
    InstanceReady: true, Configs: [one, two], Relays: [], Chats: [],
    // Diagnostics 仍残留陈旧 unauthenticated，但全部已启用账号均已就绪。
    Diagnostics: [{ Agent: 'Codex', Installed: true, Compatible: true, LoginStatus: 'unauthenticated', Version: '1.4.0' }],
    Health: {
      One: { Login: '已登录（API 密钥）', AuthMode: 'apikey', Provider: 'custom', BaseURL: 'https://relay.example/v1', Managed: true, CheckedAt: Math.floor(Date.now() / 1000) },
      Two: { Login: '已登录', CheckedAt: Math.floor(Date.now() / 1000) },
    },
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  })
  await vue.nextTick()
  vm.openAgentHub()

  // 1. 已启用账号全部就绪时，左栏每个账号状态点为绿灯 ok，不被陈旧诊断覆盖。
  assert.ok(vm.railGroups[0].items.every(i => i.statusClass === 'ok'))

  // 2. editingProfileDirty（无新密钥仅改托管接口提供方名称）：切页/切账号均触发脏确认，拒绝时保留修改，确认后切到普通账号零配置卡。
  vm.editingProvider.ProviderName = '团队网关'
  assert.equal(vm.editingProfileDirty, true)
  window.confirm = () => false
  await vm.chooseProvider('Claude Code')
  assert.equal(vm.hubProvider, 'Codex')
  assert.equal(vm.editingProvider?.Profile, 'One')
  assert.equal(vm.editingProvider?.ProviderName, '团队网关')
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.equal(vm.editingProvider?.Profile, 'One')
  window.confirm = () => true
  await vm.selectRailItem(vm.railGroups[0].items[1])
  assert.equal(vm.hubView.kind, 'profile')
  assert.equal(vm.hubView.id, 'Two')
  assert.equal(vm.editingProvider, null)
  await vm.chooseProvider('API')

  // 3. API 0 账号时左栏仅保留统一添加入口（不再重复展示「+ 添加第一个账号」），右侧直接展示添加 API 账号表单。
  const emptyApiHtml = await renderPanel(vm)
  assert.match(emptyApiHtml, /class="railAddSelect"[^>]*aria-label="添加账号"[\s\S]*添加 API 账号/)
  assert.doesNotMatch(emptyApiHtml, /railEmptyBtn|添加第一个账号/)

  // 4. relay.formDirty 时在弹窗内按 Esc（hubKey）优先确认还原脏表单并清空密钥，再按 Esc 才关闭整个 Agent 管理弹窗。
  const r1 = { ID: 'r1', Name: '中转', Base: 'https://example.invalid/v1', Protocol: 'chat', Model: 'm1' }
  window.receiveWorkspace({ InstanceReady: true, Configs: [one, two], Relays: [r1], Chats: [], State: { Projects: [{ ID: 'p', Name: '项目' }] } })
  await vue.nextTick()
  assert.equal(vm.hubView.kind, 'relay')
  vm.relay.changeKey(r1, 'sk-temp-unsaved')
  assert.equal(vm.relay.formDirty, true)
  window.confirm = () => false
  vm.hubKey({ key: 'Escape', preventDefault() {}, stopPropagation() {} })
  await new Promise(r => setImmediate(r))
  assert.equal(vm.agentHubOpen, true)
  assert.equal(vm.relay.key, 'sk-temp-unsaved')
  window.confirm = () => true
  vm.hubKey({ key: 'Escape', preventDefault() {}, stopPropagation() {} })
  await new Promise(r => setImmediate(r))
  assert.equal(vm.agentHubOpen, true)
  assert.equal(vm.relay.formDirty, false)
  assert.equal(vm.relay.key, '')
  // 表单干净后再次按 Esc 才关闭整个 Agent 管理弹窗。
  vm.hubKey({ key: 'Escape', preventDefault() {}, stopPropagation() {} })
  assert.equal(vm.agentHubOpen, false)
})

test('主对话栏外置账户切换胶囊：4 组平铺、状态提示、未登录直达定位、跨提供商安全切换与互斥收起', async () => {
  const { vm, window } = panel()
  const Configs = [
    { Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1', Color: '#365bce' },
    { Name: 'Codex2', Label: '未登录号', Home: 'D:/c2', Color: '#0f7b55' },
    { Name: 'CodexOff', Label: '禁用号', Home: 'D:/c3', Disabled: true },
    { Name: 'Claude', Label: '审阅 Claude', Claude: true, Home: 'D:/cl1', Color: '#bf6342', Model: 'sonnet' },
  ]
  const Relays = [{ ID: 'r1', Name: 'DeepSeek 主力', Base: 'https://api.deepseek.com/v1', Protocol: 'chat', Model: 'deepseek-chat' }]
  const packet = {
    InstanceReady: true, Configs, Relays, Chats: [],
    AgyCurrent: 'google-1', AgyAccounts: [{ ID: 'google-1', Label: 'Google 账号' }], AgyCatalog: { Models: ['gemini'] },
    Health: {
      Codex: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt', Plan: 'plus' },
      Codex2: { Login: '未登录' },
      Claude: { Login: '已登录' },
    },
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  }
  window.receiveWorkspace(packet)
  vm.create('p')

  // 1. 外置胶囊始终展示当前具体账户与标识色，不再出现旧版 .relayChoice 原生 select。
  assert.equal(vm.currentAccount.provider, 'Codex')
  assert.equal(vm.currentAccount.name, '工作 Codex')
  assert.equal(vm.currentAccount.color, '#365bce')

  // 2. 打开统一选择器，左栏纯图标 4 组分隔、过滤禁用项，同提供方多账号展示颜色与短角标，单账号不显示多余文字标题。
  vm.toggleAgentPopover()
  assert.equal(vm.agentPopover, true)
  assert.deepEqual(Array.from(vm.accountSwitchGroups, g => g.provider), ['Codex', 'Claude Code', 'Antigravity', 'API'])
  const codexItems = vm.accountSwitchGroups[0].items
  assert.deepEqual(Array.from(codexItems, i => i.id), ['Codex', 'Codex2'])
  assert.deepEqual(Array.from(codexItems, i => [i.accent, i.badge]), [['#365bce', '工'], ['#0f7b55', '未']])
  assert.equal(vm.accountSwitchGroups[1].items[0].badge, '')
  assert.equal(codexItems[1].statusLabel, '未登录')
  assert.equal(codexItems[1].action, 'hub')

  const popHtml = await renderPanel(vm)
  assert.match(popHtml, /class="agentPopover modelPicker"[\s\S]*class="pickerTopBar"[\s\S]*工作 Codex[\s\S]*accountTileBadge[^>]*>未<[\s\S]*accountTileStatus warn[\s\S]*title="管理账号与模型…"[\s\S]*class="chipBtn modelTrigger[\s\S]*工作 Codex/)
  assert.doesNotMatch(popHtml, /class="pickerAccountRail"|class="relayChoice"|class="accountSwitchPopover"|class="chipBtn accountSwitchBtn|class="accountSwitchGroupHead"/)

  // 3. 点击未登录项通过 openHubAccount 精准打开 Agent 管理并定位至 Codex2。
  vm.openHubAccount('Codex', 'Codex2')
  assert.equal(vm.agentHubOpen, true)
  assert.equal(vm.agentPopover, false)
  assert.deepEqual({ ...vm.hubView }, { kind: 'profile', provider: 'Codex', id: 'Codex2' })
  vm.agentHubOpen = false

  // 4. 在统一浮层打开时，左栏切号保持浮层展开并立即联动右栏模型（Codex → Claude → Antigravity）；切换至固定模型的 API 自动收起。
  vm.draft.text = '待发送草稿'
  const draftId = vm.current
  vm.toggleAgentPopover()
  assert.equal(vm.agentPopover, true)
  vm.selectComposerAccount('Claude Code', 'Claude')
  assert.equal(vm.current, draftId)
  assert.equal(vm.active.Lead, 'Claude Code')
  assert.equal(vm.currentAccount.name, '审阅 Claude')
  assert.equal(vm.draft.text, '待发送草稿')
  assert.equal(vm.agentPopover, true)
  assert.ok(vm.pickerRows.every(r => r.agent === 'Claude Code'))

  vm.selectComposerAccount('Antigravity', 'google-1')
  assert.equal(vm.current, draftId)
  assert.equal(vm.active.Lead, 'Antigravity')
  assert.equal(vm.currentAccount.name, 'Google 账号')
  assert.equal(vm.draft.text, '待发送草稿')
  assert.equal(vm.agentPopover, true)
  assert.ok(vm.pickerRows.every(r => r.agent === 'Antigravity'))

  vm.selectComposerAccount('API', 'r1')
  assert.equal(vm.current, draftId)
  assert.equal(vm.active.Lead, 'API')
  assert.equal(vm.currentAccount.name, 'DeepSeek 主力')
  assert.equal(vm.currentAccount.modelHint, 'deepseek-chat')
  assert.equal(vm.agentPopover, false)
  assert.doesNotMatch(await renderPanel(vm), /class="relayChoice"/)

  // 5. API 会话下即使已收藏 CLI 模型，点击统一按钮或执行 /model 仍默认展示 API 说明面板（左栏可切收藏视图）。
  window.receiveWorkspace({ ...packet, Stars: ['Codex|gpt-5'] })
  vm.toggleAgentPopover()
  assert.equal(vm.agentPopover, true)
  assert.equal(vm.pickerFavoritesOnly, false)
  assert.match(await renderPanel(vm), /class="pickerBody pickerApiPane"[\s\S]*DeepSeek 主力[\s\S]*deepseek-chat[\s\S]*在 Agent 管理中修改…/)
  vm.closePopovers()

  // 6. 已发送会话在统一浮层打开时切号：安全新建草稿保留历史绑定，同时保持浮层展开并联动右栏模型。
  const sent = { ...vm.active, ID: 99, Status: '已完成', Messages: [{ User: true, Body: '历史消息' }] }
  window.receiveWorkspace({ ...packet, Chats: [sent], Selected: 99 })
  vm.select(vm.saved.find(s => s.ID === 99))
  assert.equal(vm.active.ID, 99)
  vm.toggleAgentPopover()
  assert.equal(vm.agentPopover, true)
  vm.selectComposerAccount('Codex', 'Codex')
  assert.notEqual(vm.active.ID, 99)
  assert.equal(vm.active.Lead, 'Codex')
  assert.equal(vm.active.Profile, 'Codex')
  assert.equal(vm.agentPopover, true)
  assert.ok(vm.pickerRows.every(r => r.agent === 'Codex'))
  assert.equal(vm.saved[0].Lead, 'API')
  assert.equal(vm.saved[0].RelayID, 'r1')

  // 7. 顶部栏左右方向键循环移动焦点，下方向键落入模型列表，Esc 收起弹层并还原焦点；未安装提供商通过 openHubAccount 落入 setup 引导页。
  let focused = null
  const topTabA = { focus() { focused = topTabA }, closest: sel => sel === '.pickerTopBar' ? {} : null }
  const topTabB = { focus() { focused = topTabB }, closest: sel => sel === '.pickerTopBar' ? {} : null }
  const firstOpt = { focus() { focused = firstOpt } }
  const topBox = { querySelectorAll: () => [topTabA, topTabB], querySelector: () => firstOpt }
  vm.modelKeysDown({ key: 'ArrowRight', currentTarget: topBox, target: topTabA, preventDefault() {} })
  assert.equal(focused, topTabB)
  vm.modelKeysDown({ key: 'ArrowLeft', currentTarget: topBox, target: topTabA, preventDefault() {} })
  assert.equal(focused, topTabB)
  vm.modelKeysDown({ key: 'ArrowDown', currentTarget: topBox, target: topTabA, preventDefault() {} })
  assert.equal(focused, firstOpt)
  vm.modelKeysDown({ key: 'Escape', preventDefault() {} })
  assert.equal(vm.agentPopover, false)
  window.receiveWorkspace({ ...packet, MissingCLI: ['Codex'] })
  vm.openHubAccount('Codex', 'Codex')
  assert.deepEqual({ ...vm.hubView }, { kind: 'setup', provider: 'Codex' })
})

test('Agent 管理 Master-Detail 回归：精准定位当前账号、超时双恢复入口、超 8 号搜索与删号自动回退', async () => {
  const { vm, window, actions } = panel()
  const Configs = Array.from({ length: 9 }, (_, i) => ({
    Name: i === 0 ? 'Codex' : 'Codex' + (i + 1),
    Label: i === 2 ? '超时号' : '账号 ' + (i + 1),
    Home: 'D:/c/' + (i + 1),
  }))
  const packet = {
    InstanceReady: true, Configs, Chats: [],
    Health: {
      Codex: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' },
      Codex3: { Login: '连接超时，请检查网络/代理或重新登录', AuthMode: 'chatgpt' },
    },
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  }
  window.receiveWorkspace(packet)
  vm.create('p')
  vm.active.Profile = 'Codex3'

  // 1. 打开 Agent 管理精准自动定位当前对话绑定的 Codex3，且 >8 个账号显示左侧搜索框。
  vm.openAgentHub()
  assert.deepEqual({ ...vm.hubView }, { kind: 'profile', provider: 'Codex', id: 'Codex3' })
  assert.equal(vm.railSearchVisible, true)
  assert.ok(actions.some(a => a.Action === 'instanceModels' && a.Request.Profile === 'Codex3'))

  // 2. 连接超时账号展示清晰原因，同时提供「重试」与「重新登录」双入口。
  const html = await renderPanel(vm)
  assert.match(html, /class="railSearch"[\s\S]*class="detailAlertBanner err"[\s\S]*连接超时，请检查网络\/代理或重新登录[\s\S]*重试[\s\S]*重新登录/)

  // 3. 删除当前选中账号 Codex3 后自动回退至同组首个可用账号（不残留空详情页）。
  const remaining = Configs.filter(c => c.Name !== 'Codex3')
  window.receiveWorkspace({ ...packet, Configs: remaining })
  await vue.nextTick()
  assert.deepEqual({ ...vm.hubView }, { kind: 'profile', provider: 'Codex', id: 'Codex' })

  // 4. 删除该组最后一个账号后自动回退至该组添加页。
  window.receiveWorkspace({ ...packet, Configs: [] })
  await vue.nextTick()
  assert.deepEqual({ ...vm.hubView }, { kind: 'add', provider: 'Codex', mode: 'choose' })
})

test('Antigravity 登录超时只显示一次，独立的更新消息仍可见', async () => {
  const { vm, window, actions } = panel()
  const packet = { InstanceReady: true, Configs: [], Chats: [], State: { Projects: [{ ID: 'p' }] }, AgyCurrent: '1'.repeat(64) }
  window.receiveWorkspace(packet)
  vm.create('p')
  vm.openAgentHub()
  await vm.chooseProvider('Antigravity')
  await vm.triggerAddAgyAccount()
  const message = 'Antigravity 登录超时，已恢复原账号'
  const result = { ...packet, CLIAgent: 'Antigravity', CLISeq: actions.at(-1).SendID, CLIMessage: message }
  window.receiveWorkspace(result)
  await vue.nextTick()
  assert.equal(vm.toast, '')
  assert.equal((await renderPanel(vm)).split(message).length - 1, 1)
  window.receiveWorkspace({ ...result, CLIMessage: '发现新版本' })
  const html = await renderPanel(vm)
  assert.match(html, /发现新版本/)
  assert.equal(html.split(message).length - 1, 1)
})

test('Antigravity 运行期间独立添加账号，不阻断当前登录', async () => {
  const { vm, window, actions } = panel()
  const id = '1'.repeat(64)
  const packet = { InstanceReady: true, Configs: [], Chats: [{ ID: 1, Project: 'p', Lead: 'Antigravity', Status: '进行中', AgyProfile: id, Messages: [] }], State: { Projects: [{ ID: 'p' }] }, AgyCurrent: id }
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  await vm.chooseProvider('Antigravity')
  assert.equal(vm.agyBusy, true)
  assert.equal(vm.agyAddDisabled, false)
  await vm.triggerAddAgyAccount()
  const add = actions.at(-1)
  assert.equal(add.Action, 'addAgyAccount')
  const busy = { ...packet, CLIAgent: 'Antigravity', CLISeq: add.SendID, CLIBusy: 'addAgyAccount' }
  window.receiveWorkspace(busy)
  assert.equal(vm.agyOperating, false)
  assert.equal(vm.agyAddDisabled, true)
  window.receiveWorkspace({ ...busy, CLIBusy: '', CLIMessage: '' })
  assert.equal(vm.toast, '已更新此账号的登录')
  assert.equal(vm.agyCurrent, id)
  assert.equal(vm.agyCanSwitch, true)
})

test('Antigravity 取消登录和关闭管理页均停止授权，恢复后可再次添加', async () => {
  const { vm, window, actions } = panel()
  const packet = { InstanceReady: true, Configs: [], Chats: [], State: { Projects: [{ ID: 'p' }] }, AgyCurrent: '1'.repeat(64) }
  window.receiveWorkspace(packet)
  vm.create('p')
  vm.openAgentHub()
  await vm.chooseProvider('Antigravity')
  await vm.triggerAddAgyAccount()
  const seq = actions.at(-1).SendID
  const busy = { ...packet, CLIAgent: 'Antigravity', CLISeq: seq, CLIBusy: 'addAgyAccount' }
  window.receiveWorkspace(busy)
  assert.match(await renderPanel(vm), /请在浏览器中登录新账号[\s\S]*取消登录/)
  await vm.cancelAgyLogin()
  await vm.cancelAgyLogin()
  assert.equal(actions.filter(a => a.Action === 'cancelAgyLogin' && a.SendID === seq).length, 1)
  assert.match(await renderPanel(vm), /正在取消登录/)
  window.receiveWorkspace({ ...busy, CLIBusy: '', CLICanceled: true })
  assert.equal(vm.agyAddDisabled, false)
  assert.equal(vm.toast, '已取消登录')
  assert.doesNotMatch(await renderPanel(vm), /请在浏览器中登录新账号|正在取消登录/)
  await vm.triggerAddAgyAccount()
  const next = actions.at(-1).SendID
  assert.notEqual(next, seq)
  await vm.closeHub()
  await vue.nextTick()
  assert.ok(!actions.some(a => a.Action === 'cancelAgyLogin' && a.SendID === next))
  window.receiveWorkspace({ ...busy, CLISeq: next })
  assert.ok(actions.some(a => a.Action === 'cancelAgyLogin' && a.SendID === next))
})

test('Antigravity 原生多账号管理：左侧账号树、统一添加、非活跃改名与切号、未登录恢复', async () => {
  const { vm, window, actions } = panel()
  const curId = '1'.repeat(64)
  const accBId = '2'.repeat(64)
  const accNoSnapId = '3'.repeat(64)
  const accNewId = '4'.repeat(64)
  const accB = { ID: accBId, Label: '副号 B', Model: 'gemini-pro', Effort: 'high', SignedIn: true }
  const accNoSnap = { ID: accNoSnapId, Label: '旧号 C', Model: 'gemini-flash', Effort: '', SignedIn: false }
  const basePacket = {
    InstanceReady: true, Configs: [{ Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1' }], Chats: [],
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
    AgyCurrent: curId,
    AgyAccounts: [accB, accNoSnap],
    AgyCatalog: { Models: ['gemini-pro', 'gemini-flash'], Efforts: { 'gemini-pro': ['medium', 'high'], 'gemini-flash': [] } },
    Limits: [{ Agent: 'Antigravity', Name: '每日额度', Remaining: 62, Reset: Date.now() + 3600000 }],
  }
  window.receiveWorkspace(basePacket)
  vm.create('p')
  const origSessionId = vm.current
  vm.openAgentHub()
  await vm.chooseProvider('Antigravity')

  // 1. 左侧 Antigravity 分组展示未保存当前登录（置顶）+ 已保存快照 + 无快照。
  const agyGroup = () => vm.railGroups.find(g => g.id === 'Antigravity')
  assert.equal(agyGroup().canAdd, true)
  assert.equal(agyGroup().addDisabled, false)
  assert.deepEqual(Array.from(agyGroup().items, i => [i.id, i.statusClass, i.sub]), [
    ['__current__', 'ok', '当前登录'],
    [accBId, 'saved', '已登录'],
    [accNoSnapId, 'idle', '未登录'],
  ])
  const activeHtml = await renderPanel(vm)
  assert.doesNotMatch(activeHtml, /railAccountTag|hubPageSubBadge/)
  const rail = activeHtml.split('class="providerRail"')[1].split('</nav>')[0]
  assert.doesNotMatch(rail, /badgeDot|railCurrentMark|>已登录<|>当前登录</)
  assert.match(rail, /副号 B[\s\S]*旧号 C[\s\S]*>未登录</)
  assert.match(activeHtml, /modelCatalogCard/)

  assert.doesNotMatch(activeHtml, /保存此账号|刷新快照|凭据快照/)
  const accA = { ID: curId, Label: '主力 Google', Model: '', Effort: '', SignedIn: true }
  window.receiveWorkspace({ ...basePacket, AgyAccounts: [accA, accB, accNoSnap] })
  await vue.nextTick()
  // 3. 选择添加菜单中的 Antigravity发起 addAgyAccount，进行中禁用添加并展示登录提示，成功后自动选中新账号，失败展示提示。
  await vm.onRailAddClick({value:'Antigravity'})
  const addCmd = actions.at(-1)
  assert.equal(addCmd.Action, 'addAgyAccount')
  window.receiveWorkspace({
    ...basePacket, AgyAccounts: [accA, accB, accNoSnap],
    CLIBusy: 'addAgyAccount', CLIAgent: 'Antigravity', CLISeq: addCmd.SendID, CLIMessage: '',
  })
  assert.equal(vm.agyAddDisabled, true)
  assert.match(await renderPanel(vm), /请在浏览器中登录新账号/)
  const accNew = { ID: accNewId, Label: 'Google 账号 4', Model: '', Effort: '', SignedIn: true }
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accNewId, AgyAccounts: [accA, accB, accNoSnap, accNew],
    CLIBusy: '', CLIAgent: 'Antigravity', CLISeq: addCmd.SendID, CLIMessage: '',
  })
  await vue.nextTick()
  assert.deepEqual({ ...vm.hubView }, { kind: 'agy', id: accNewId })
  assert.match(vm.toast, /已添加并登录 Antigravity 账号/)

  // 4. 点击左侧非活跃账号：仅预览详情不切号也不改当前会话；不渲染活跃号模型目录与额度；支持行内改名并保留原 Model/Effort。
  await vm.selectRailItem(agyGroup().items.find(i => i.id === accBId))
  assert.deepEqual({ ...vm.hubView }, { kind: 'agy', id: accBId })
  assert.equal(vm.current, origSessionId)
  assert.equal(actions.some(a => a.Action === 'switchAgyAccount'), false)
  const inactiveHtml = await renderPanel(vm)
  assert.match(inactiveHtml, /切换为此账号[\s\S]*agyInactiveCard[\s\S]*已登录 · /)
  assert.doesNotMatch(inactiveHtml, /modelCatalogCard|accountQuotaRow/)
  // 全局用量按钮仍展示最低余量，只检查非活跃账号详情卡内的百分比。
  assert.doesNotMatch(inactiveHtml.match(/agyInactiveCard[\s\S]*?<\/section>/)[0], /62%/)
  vm.agyInactiveName = '副号 B 新名'
  vm.renameInactiveAgyAccount()
  const renameCmd = actions.at(-1)
  assert.equal(renameCmd.Action, 'saveAgyAccount')
  assert.deepEqual({ ...renameCmd.AgyAccount }, { ID: accBId, Label: '副号 B 新名', Model: 'gemini-pro', Effort: 'high' })
  const accBRenamed = { ...accB, Label: '副号 B 新名' }
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accNewId, AgyAccounts: [accA, accBRenamed, accNoSnap, accNew],
    Changed: renameCmd.SendID, ChangeError: '',
  })

  // 5. 无快照的非活跃账号展示告警且禁止点击「切换为此账号」。
  await vm.selectRailItem(agyGroup().items.find(i => i.id === accNoSnapId))
  assert.equal(vm.agySwitchDisabled(accNoSnap), true)
  const noSnapHtml = await renderPanel(vm)
  assert.match(noSnapHtml, /agyNoSnapshotBanner[\s\S]*请重新登录此账号[\s\S]*重新登录/)

  // 6. 在非活跃有快照账号页点击「切换为此账号」发起 switchAgyAccount，成功后右侧切至活跃视图且保留当前对话。
  await vm.selectRailItem(agyGroup().items.find(i => i.id === accBId))
  assert.equal(vm.agySwitchDisabled(accBRenamed), false)
  await vm.switchToAgyAccount(accBId)
  const swCmd = actions.at(-1)
  assert.equal(swCmd.Action, 'switchAgyAccount')
  assert.equal(swCmd.AgyAccount.ID, accBId)
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accNewId, AgyAccounts: [accA, accBRenamed, accNoSnap, accNew],
    CLIBusy: 'switchAgyAccount', CLIAgent: 'Antigravity', CLISeq: swCmd.SendID, CLIMessage: '',
  })
  assert.match(await renderPanel(vm), /切换中…/)
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accBId, AgyAccounts: [accA, accBRenamed, accNoSnap, accNew],
    CLIBusy: '', CLIAgent: 'Antigravity', CLISeq: swCmd.SendID, CLIMessage: '',
  })
  await vue.nextTick()
  assert.equal(vm.agySelectedIsCurrent, true)
  assert.equal(vm.current, origSessionId)
  assert.match(await renderPanel(vm), /已登录[\s\S]*modelCatalogCard/)

  // 7. 未登录空态保留已保存快照的一键恢复卡片（仅列出 SignedIn 账号），点击即可触发 switchAgyAccount 恢复登录。
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: '', AgyNeedsLogin: true,
    AgyAccounts: [accA, accBRenamed, accNoSnap],
  })
  await vm.chooseProvider('Antigravity')
  assert.deepEqual(Array.from(vm.agyRecoverableAccounts, a => a.ID), [curId, accBId])
  const blankHtml = await renderPanel(vm)
  assert.match(blankHtml, /agyBlankCard[\s\S]*未登录[\s\S]*登录 Antigravity[\s\S]*agyRestoreSection[\s\S]*已保存的账号[\s\S]*主力 Google[\s\S]*副号 B 新名[\s\S]*切换账号/)
  assert.doesNotMatch(blankHtml.split('agyRestoreSection')[1] || '', /旧号 C/)
  await vm.switchToAgyAccount(accBId)
  assert.equal(actions.at(-1).Action, 'switchAgyAccount')
  assert.equal(actions.at(-1).AgyAccount.ID, accBId)

})

test('外置账户切换胶囊 Antigravity 多账号并行切换、历史会话沿用原登录', async () => {
  const { vm, window, actions } = panel()
  const accAId = 'a'.repeat(64)
  const accBId = 'b'.repeat(64)
  const accNoSnapId = 'c'.repeat(64)
  const accA = { ID: accAId, Label: '工作主号', Model: 'gemini-pro', Effort: 'high', SignedIn: true }
  const accB = { ID: accBId, Label: '个人小号', Model: 'gemini-flash', Effort: '', SignedIn: true }
  const accNoSnap = { ID: accNoSnapId, Label: '无快照号', Model: '', Effort: '', SignedIn: false }
  const basePacket = {
    InstanceReady: true,
    Configs: [{ Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1', Color: '#365bce' }],
    Health: { Codex: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' } },
    Chats: [],
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
    AgyCurrent: accAId,
    AgyAccounts: [accA, accB, accNoSnap],
    AgyCatalog: { Models: ['gemini-pro', 'gemini-flash'], Efforts: { 'gemini-pro': ['medium', 'high'], 'gemini-flash': [] } },
  }
  window.receiveWorkspace(basePacket)
  vm.create('p')

  // 1. 统一选择器左栏展开 Antigravity 当前登录 + 其他 SignedIn 账号（不含无快照账号）。
  vm.toggleAgentPopover()
  const agyItems = vm.accountSwitchGroups.find(g => g.provider === 'Antigravity').items
  assert.deepEqual(Array.from(agyItems, i => [i.id, i.name, i.statusLabel, !!i.isSnapshot]), [
    [accAId, '工作主号', '当前登录', false],
    [accBId, '个人小号', '', true],
  ])
  const popHtml = await renderPanel(vm)
  assert.match(popHtml, /accountSwitchRow snapshot[^>]*个人小号[\s\S]*accountTileBadge[^>]*>个</)
  assert.doesNotMatch(popHtml, /无快照号/)

  // 2. 有运行中的 Antigravity 任务（主 Agent 或协作者）时，允许选择其他独立登录。
  const runningAgy = { ID: 88, Project: 'p', Title: '跑任务', Lead: 'Antigravity', Status: '进行中', AgyProfile: accAId, Messages: [{ User: true, Body: 'hi' }] }
  window.receiveWorkspace({ ...basePacket, Chats: [runningAgy] })
  assert.equal(vm.agyBusy, true)
  vm.selectComposerAccount('Antigravity', accBId)
  assert.equal(actions.at(-1).Action, 'switchAgyAccount')
  assert.equal(actions.at(-1).AgyAccount.ID, accBId)
  window.receiveWorkspace({ ...basePacket, Chats: [runningAgy], CLISeq: actions.at(-1).SendID, CLIMessage: '取消切换' })
  const runningHelper = { ID: 89, Project: 'p', Title: '协作任务', Lead: 'Codex', Helper: 'Antigravity', Status: '待确认', Messages: [{ User: true, Body: 'hi' }] }
  window.receiveWorkspace({ ...basePacket, Chats: [runningHelper] })
  assert.equal(vm.agyBusy, true)

  // 3. 空闲草稿点击其他 Antigravity 账号：先发 switchAgyAccount，切号中保持统一选择器展开展示「切换中…」；失败保留原会话与草稿并 toast 提示。
  window.receiveWorkspace(basePacket)
  vm.create('p')
  const draftId = vm.current
  vm.draft.text = '保留我的草稿'
  assert.equal(vm.active.Lead, 'Codex')
  vm.toggleAgentPopover()
  vm.selectComposerAccount('Antigravity', accBId)
  const failSw = actions.at(-1)
  assert.equal(failSw.Action, 'switchAgyAccount')
  assert.equal(failSw.AgyAccount.ID, accBId)
  assert.equal(vm.active.Lead, 'Codex')
  assert.equal(vm.agentPopover, true)
  window.receiveWorkspace({
    ...basePacket,
    CLIBusy: 'switchAgyAccount', CLIAgent: 'Antigravity', CLISeq: failSw.SendID, CLIMessage: '',
  })
  const switchingHtml = await renderPanel(vm)
  assert.match(switchingHtml, /accountSwitchRow[^"]*switching[\s\S]*accountTileStatus busy[\s\S]*modelTrigger[^"]*busy/)
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accAId,
    CLIBusy: '', CLIAgent: 'Antigravity', CLISeq: failSw.SendID, CLIMessage: '目标凭据快照验真失败，已回滚原登录',
  })
  assert.equal(vm.current, draftId)
  assert.equal(vm.active.Lead, 'Codex')
  assert.equal(vm.draft.text, '保留我的草稿')
  assert.match(vm.toast, /验真失败，已回滚原登录/)

  // 4. 空闲草稿静默切号成功：收到后端成功回执后再原地切至 Antigravity，保留草稿并加载新账号默认模型，同时保持浮层展开联动模型列表。
  vm.selectComposerAccount('Antigravity', accBId)
  const okSw = actions.at(-1)
  assert.equal(okSw.Action, 'switchAgyAccount')
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accBId,
    CLIBusy: '', CLIAgent: 'Antigravity', CLISeq: okSw.SendID, CLIMessage: '',
  })
  assert.equal(vm.current, draftId)
  assert.equal(vm.active.Lead, 'Antigravity')
  assert.equal(vm.draft.text, '保留我的草稿')
  assert.equal(vm.draft.agy, 'gemini-flash')
  assert.equal(vm.agentPopover, true)
  assert.match(vm.toast, /已切换至 个人小号/)

  // 5. 已发送空闲历史会话点击其他 Antigravity 账号：后端成功切号后原位暂存切换，不直接改写后端快照；取消后回到失配态。
  const oldSess = { ID: 200, Project: 'p', Title: '历史会话', Lead: 'Antigravity', Status: '已完成', AgyProfile: accBId, SendID: 7, Messages: [{ User: true, Body: '旧消息' }] }
  window.receiveWorkspace({ ...basePacket, AgyCurrent: accBId, Chats: [oldSess], Selected: 200 })
  vm.select(vm.saved.find(s => s.ID === 200))
  assert.equal(vm.active.ID, 200)
  vm.selectComposerAccount('Antigravity', accAId)
  const inPlaceSw = actions.at(-1)
  assert.equal(inPlaceSw.Action, 'switchAgyAccount')
  assert.equal(inPlaceSw.AgyAccount.ID, accAId)
  window.receiveWorkspace({
    ...basePacket, AgyCurrent: accAId, Chats: [oldSess], Selected: 200,
    CLIBusy: '', CLIAgent: 'Antigravity', CLISeq: inPlaceSw.SendID, CLIMessage: '',
  })
  assert.equal(vm.active.ID, 200)
  assert.equal(vm.activeLead, 'Antigravity')
  assert.deepEqual({ ...vm.pendingSwitch }, { lead: 'Antigravity', agyProfile: accAId })
  assert.equal(vm.accountIssue, undefined)
  assert.equal(vm.saved.find(s => s.ID === 200).AgyProfile, accBId)

  // 取消原位切换后直接沿用历史登录，即使此时没有默认账号。
  vm.cancelPendingSwitch()
  assert.equal(vm.accountIssue, undefined)
  assert.equal(vm.active.AgyProfile, accBId)
  const rail = vm.railGroups.find(g => g.id === 'Antigravity')
  assert.equal(rail.items.find(i => i.id === accBId).current, true)
  assert.equal(rail.items.find(i => i.id === accAId).current, false)
  window.receiveWorkspace({ ...basePacket, AgyCurrent: '', AgyNeedsLogin: true, Chats: [oldSess], Selected: 200 })
  assert.equal(vm.accountIssue, undefined)
  const noSnapSess = { ID: 201, Project: 'p', Title: '无快照历史', Lead: 'Antigravity', Status: '已完成', AgyProfile: accNoSnapId, SendID: 8, Messages: [{ User: true, Body: '旧' }] }
  window.receiveWorkspace({ ...basePacket, AgyCurrent: accAId, Chats: [noSnapSess], Selected: 201 })
  vm.select(vm.saved.find(s => s.ID === 201))
  assert.equal(vm.accountIssue.switchAgyId, undefined)
  assert.equal(vm.accountIssue.adoptAgyId, accAId)
  assert.match(vm.accountIssue.message, /无快照号/)
  const noSnapHtml = await renderPanel(vm)
  assert.match(noSnapHtml, /composerNote info accountIssueNote[\s\S]*用当前账号接手[\s\S]*管理账号/)
  vm.adoptCurrentAgyAccount()
  assert.equal(vm.accountIssue, undefined)
  assert.deepEqual({ ...vm.pendingSwitch }, { lead: 'Antigravity', agyProfile: accAId })
  vm.draft.text = '继续用当前账号处理'
  vm.send(vm.active)
  const adoptSend = actions.at(-1)
  assert.equal(adoptSend.Action, 'send')
  assert.equal(adoptSend.ID, 201)
  assert.equal(adoptSend.AllowSwitch, true)
  assert.equal(adoptSend.Request.Lead, 'Antigravity')
})

test('下拉框在插入 DOM 前挂载 selectedcontent 按钮且幂等，避免 base-select 重复文本', () => {
  const full = require('./template.cjs')()
  assert.match(full, /<select @vue:before-mount="mountSelectLabel\(\$event\.el\)"/)
  assert.doesNotMatch(full, /@vue:mounted="mountSelectLabel/)
  const created = []
  const doc = {
    createElement(tag) {
      const node = { tagName: tag.toUpperCase(), children: [], append(...els) { this.children.push(...els) } }
      created.push(node)
      return node
    },
  }
  const { vm } = panel(undefined, { HTMLSelectedContentElement: function () {}, document: doc })
  const children = []
  const fakeSelect = {
    multiple: false,
    size: 1,
    ownerDocument: doc,
    get firstElementChild() { return children[0] || null },
    prepend(el) { children.unshift(el) },
  }
  vm.mountSelectLabel(fakeSelect)
  vm.mountSelectLabel(fakeSelect)
  assert.equal(children.length, 1)
  assert.equal(children[0].tagName, 'BUTTON')
  assert.equal(children[0].children[0].tagName, 'SELECTEDCONTENT')
})

test('模型菜单内的权限子视图支持卡内切换、定位、键盘导航、互斥收起与 /permissions、/model 命令分流', async () => {
  const { vm, window } = panel()
  window.innerWidth = 800
  window.innerHeight = 600
  let focused = null
  const triggerEl = { getBoundingClientRect: () => ({ left: 620, top: 500, bottom: 528 }), focus() { focused = triggerEl } }
  const permTriggerEl = { focus() { focused = permTriggerEl } }
  const rowA = { focus() { focused = rowA } }
  const rowB = { focus() { focused = rowB } }
  const popEl = {
    offsetWidth: 352,
    querySelector: sel => sel.includes('.permissionTrigger') ? permTriggerEl : rowA,
    querySelectorAll: () => [rowA, rowB],
  }
  vm.pickerTrigger = triggerEl
  vm.pickerRoot = popEl
  vm.permissionPopoverRoot = popEl

  // 1. 从主浮层切入卡内权限子视图时不关闭主浮层；支持上下循环、左键返回主视图、Esc 收起并还原焦点，卡内点选后返回主视图。
  vm.toggleAgentPopover()
  assert.equal(vm.agentPopover, true)
  vm.togglePermissionPopover()
  assert.equal(vm.agentPopover, true)
  assert.equal(vm.permissionPopoverOpen, true)
  await new Promise(r => setImmediate(r))
  assert.equal(vm.pickerStyle.left, '440px')
  assert.equal(vm.pickerStyle.bottom, '106px')
  assert.equal(focused, rowA)

  vm.permissionKeysDown({ key: 'ArrowDown', currentTarget: popEl, target: rowA, preventDefault() {} })
  assert.equal(focused, rowB)
  vm.permissionKeysDown({ key: 'ArrowUp', currentTarget: popEl, target: rowB, preventDefault() {} })
  assert.equal(focused, rowA)
  vm.permissionKeysDown({ key: 'ArrowLeft', currentTarget: popEl, target: rowA, preventDefault() {} })
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, true)
  await new Promise(r => setImmediate(r))
  assert.equal(focused, permTriggerEl)

  vm.togglePermissionPopover()
  vm.permissionKeysDown({ key: 'Escape', currentTarget: popEl, target: rowA, preventDefault() {} })
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, false)
  assert.equal(focused, triggerEl)

  vm.toggleAgentPopover()
  vm.togglePermissionPopover()
  vm.pickPermission('full')
  assert.equal(vm.selectedPermission.id, 'full')
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, true)

  // 2. 外部点击、全局 Esc、打开 Agent 管理均同时收起主浮层与权限子视图。
  vm.togglePermissionPopover()
  assert.equal(vm.agentPopover, true)
  assert.equal(vm.permissionPopoverOpen, true)
  const press = cls => vm.dismissComposerMenus({ target: { closest: sel => sel.split(', ').includes(cls) ? {} : null } })
  press('.modelPicker')
  assert.equal(vm.permissionPopoverOpen, true)
  press('.modelTrigger')
  assert.equal(vm.permissionPopoverOpen, true)
  press('.composerInput')
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, false)

  vm.togglePermissionPopover(true)
  vm.paletteKey({ key: 'Escape' })
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, false)

  vm.togglePermissionPopover(true)
  vm.openAgentHubFromPicker()
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, false)
  assert.equal(vm.agentHubOpen, true)
  vm.agentHubOpen = false

  // 3. /permissions 直达权限子视图且点选后自动收起；/model 从权限子视图切回模型视图；只读计划和 API 会话隐藏权限入口并给出清晰提示。
  vm.choose('/permissions')
  assert.equal(vm.agentPopover, true)
  assert.equal(vm.permissionPopoverOpen, true)
  vm.choose('/model')
  assert.equal(vm.agentPopover, true)
  assert.equal(vm.permissionPopoverOpen, false)
  vm.closePopovers()

  vm.choose('/permissions')
  vm.pickPermission('review')
  assert.equal(vm.selectedPermission.id, 'review')
  assert.equal(vm.permissionPopoverOpen, false)
  assert.equal(vm.agentPopover, false)

  vm.draft.plan = true
  const planHtml = await renderPanel(vm)
  assert.match(planHtml, /<span>只读计划<\/span>/)
  assert.doesNotMatch(planHtml, /class="permissionTrigger"|fullAccessShield/)
  vm.choose('/permissions')
  assert.equal(vm.permissionPopoverOpen, false)
  assert.match(vm.notice, /只读计划模式/)
  vm.draft.plan = false

  window.receiveWorkspace({
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
    Chats: [],
    Relays: [{ ID: 'r1', Name: 'API 1', Base: 'https://api.example.com/v1', Model: 'gpt-4o', Protocol: 'chat' }],
  })
  vm.selectComposerAccount('API', 'r1')
  const apiHtml = await renderPanel(vm)
  assert.doesNotMatch(apiHtml, /class="permissionTrigger"|fullAccessShield/)
  assert.match(apiHtml, /class="chipBtn modelTrigger[\s\S]*API 1[\s\S]*gpt-4o/)
  vm.choose('/model')
  assert.equal(vm.agentPopover, true)
  vm.closePopovers()
  vm.notice = ''
  vm.choose('/permissions')
  assert.doesNotMatch(vm.notice, /API 账号栏/)
  assert.match(vm.notice, /不支持工具权限/)
})

test('协作者账号选择器内联至只读协作者条，且已发送会话切换协作者账号时保留原主 Agent 与非默认账号', async () => {
  const { vm, window } = panel()
  const packet = {
    InstanceReady: true,
    Configs: [
      { Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1', Model: 'gpt-5' },
      { Name: 'Codex2', Label: '副号 Codex', Home: 'D:/c2', Model: 'gpt-5-mini' },
      { Name: 'Claude', Label: '审阅 Claude', Home: 'D:/cl1', Claude: true, Model: 'sonnet' },
      { Name: 'Claude2', Label: '备用 Claude', Home: 'D:/cl2', Claude: true, Model: 'opus' },
    ],
    Health: {
      Codex: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' },
      Codex2: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' },
      Claude: { Login: '已登录' },
      Claude2: { Login: '已登录' },
    },
    Chats: [],
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  }
  window.receiveWorkspace(packet)
  vm.create('p')
  const draftId = vm.current

  // 1. 点名多账号协作者时，协作者条内联展示可关闭子线程胶囊与协作者账号下拉框；模型按钮与模型弹层不重复渲染。
  vm.draft.text = '@Claude Code 协助审查一下'
  vm.toggleAgentPopover()
  const html = await renderPanel(vm)
  assert.match(html, /class="composerNote info collaboratorNote"[\s\S]*将启动子线程：[\s\S]*class="collaboratorPill"[\s\S]*Claude Code[\s\S]*aria-label="取消派生 Claude Code 子线程"[\s\S]*aria-label="Claude Code 协作者账号"[\s\S]*审阅 Claude[\s\S]*备用 Claude/)
  assert.doesNotMatch(html, /class="pickerAccounts"|class="miniNum"/)
  vm.closePopovers()

  // 2. 未发送草稿切换协作者账号：就地更新 ClaudeProfile，保留 Codex 主 Agent 与原草稿。
  vm.switchAccount('Claude2', 'Claude Code')
  assert.equal(vm.current, draftId)
  assert.equal(vm.active.Lead, 'Codex')
  assert.equal(vm.active.ClaudeProfile, 'Claude2')
  assert.equal(vm.draft.claude, 'opus')

  // 3. 已发送会话使用非默认 Codex2 时切换协作者账号：新建草稿同时保留原主 Agent（Codex）与 Codex2 绑定，绝不回退默认号或覆盖 Lead。
  const sent = {
    ID: 301, Project: 'p', Title: '已发送会话', Lead: 'Codex', Profile: 'Codex2', ClaudeProfile: 'Claude',
    Status: '已完成', SendID: 3, Messages: [{ User: true, Body: '开始' }],
  }
  window.receiveWorkspace({ ...packet, Chats: [sent], Selected: 301 })
  vm.select(vm.saved.find(s => s.ID === 301))
  vm.draft.text = '@Claude Code 再看一眼'
  vm.switchAccount('Claude2', 'Claude Code')
  assert.notEqual(vm.active.ID, 301)
  assert.equal(vm.active.Lead, 'Codex')
  assert.equal(vm.active.Profile, 'Codex2')
  assert.equal(vm.draft.model, 'gpt-5-mini')
  assert.equal(vm.active.ClaudeProfile, 'Claude2')
  assert.equal(vm.draft.claude, 'opus')
  assert.equal(vm.saved.find(s => s.ID === 301).Lead, 'Codex')
  assert.equal(vm.saved.find(s => s.ID === 301).Profile, 'Codex2')
  assert.equal(vm.saved.find(s => s.ID === 301).ClaudeProfile, 'Claude')
})

test('统一分裂运行胶囊：观测区与顶栏下拉均支持切换日志与行内一键启停', async () => {
  const { vm, window, actions } = panel(undefined, { innerWidth: 1440 })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  window.receiveDesktop({
    Tasks: {
      p: [
        { ID: 'web', Name: '开发', Service: true, HasLog: true, Info: { pid: 10 } },
        { ID: 'build', Name: '编译（生产环境）', Service: false, HasLog: false, Info: {} },
        { ID: 'preview', Name: 'preview', Service: false, HasLog: true, Info: {} },
      ],
      q: [
        { ID: 'go', Name: '服务', Service: true, Info: { pid: 20 } },
      ],
    },
  })

  // 1. 单标签主栏渲染统一分裂胶囊，展开菜单后未运行行左侧直达启动、仅在 HasLog 时显示日志入口、无服务/脚本冗余标签。
  vm.inspectProject('p', 'web')
  let html = await renderPanel(vm)
  let dockHtml = html.match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.match(dockHtml, /class="runSplitPill dockRunPill active running"/)
  assert.match(dockHtml, /class="runSplitName">开发<\/span>/)
  assert.match(dockHtml, /aria-label="当前任务"/)
  assert.doesNotMatch(dockHtml, /<select[^>]*aria-label="当前任务"/)

  vm.toggleDockTaskPicker(1)
  assert.equal(vm.dockPickerPane, 1)
  html = await renderPanel(vm)
  dockHtml = html.match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.match(dockHtml, /class="menuPopover taskMenuPopover dockTaskMenu"/)
  assert.doesNotMatch(dockHtml, /class="taskMenuTag"/)
  assert.match(dockHtml, /class="taskMenuDot running"/)
  assert.match(dockHtml, /class="taskMenuIcon play"/)
  assert.match(dockHtml, /aria-label="重启 开发"/)
  assert.match(dockHtml, /aria-label="停止 开发"/)
  assert.doesNotMatch(dockHtml, /aria-label="仅查看 编译（生产环境） 日志"/)
  assert.match(dockHtml, /class="tinyBtn taskMenuAct taskMenuLog"[^>]*aria-label="仅查看 preview 日志"/)

  // 2. 菜单行内启动一步完成切日志与启动并关闭菜单；重启会退出历史快照并重置日志缓冲。
  vm.triggerTaskFromMenu('p', 'build', 'start')
  assert.equal(vm.dockPickerPane, 0)
  assert.equal(vm.currentTask?.ID, 'build')
  assert.equal(actions.at(-1).Desktop.Op, 'start')
  assert.equal(actions.at(-1).Desktop.Task, 'build')

  vm.inspectProject('p', 'web')
  vm.logPrevMode = { ...vm.logPrevMode, 1: true }
  vm.mainLog.receiveSnapshot({
    entries: [{ id: 1, atMs: Date.now(), stream: 'stdout', level: '', raw: 'old log' }],
    hasPrev: true, truncated: false, lastId: 1,
  })
  vm.triggerTaskFromMenu('p', 'web', 'restart')
  assert.equal(vm.logPrevMode[1], false)
  assert.equal(vm.mainLog.text, '')
  assert.equal(actions.at(-1).Desktop.Op, 'restart')
  assert.equal(actions.at(-1).Desktop.Task, 'web')

  // 3. 对比双栏菜单列出 allTasks，跨项目显示轻量项目名，行内重启一步切换 secondTaskID 且仅发送一次 Desktop 请求。
  vm.toggleLogSplit()
  vm.toggleDockTaskPicker(2)
  assert.equal(vm.dockPickerPane, 2)
  html = await renderPanel(vm)
  dockHtml = html.match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.match(dockHtml, /aria-label="对比任务"/)
  assert.match(dockHtml, /class="taskMenuTag">后端<\/small>/)
  assert.match(dockHtml, /aria-label="重启 服务"/)
  const beforeLen = actions.length
  vm.triggerSecondTask('q', 'go', 'restart')
  assert.equal(vm.dockPickerPane, 0)
  assert.equal(vm.secondTaskID, 'go')
  assert.equal(actions.length - beforeLen, 1)
  assert.equal(actions.at(-1).Desktop.Op, 'restart')
  assert.equal(actions.at(-1).Desktop.Task, 'go')
  vm.toggleLogSplit()

  // 4. 对话顶栏菜单与观测区菜单互斥，渲染统一任务行（无服务/脚本标签）且不含重复「重启当前服务」，Escape 可关闭。
  vm.toggleDockTaskPicker(1)
  assert.equal(vm.dockPickerPane, 1)
  vm.toggleSvcPicker()
  assert.equal(vm.dockPickerPane, 0)
  assert.equal(vm.svcPickerOpen, true)
  html = await renderPanel(vm)
  const topHtml = html.match(/<header class="mainTop[\s\S]*?<\/header>/)?.[0] || ''
  assert.match(topHtml, /class="menuPopover taskMenuPopover"/)
  assert.doesNotMatch(topHtml, /class="taskMenuTag"/)
  assert.match(topHtml, /class="taskMenuIcon play"/)
  assert.match(topHtml, /aria-label="重启 开发"/)
  assert.match(topHtml, /class="tinyBtn taskMenuAct taskMenuLog"[^>]*aria-label="仅查看 preview 日志"/)
  assert.doesNotMatch(topHtml, /aria-label="仅查看 编译（生产环境） 日志"/)
  assert.doesNotMatch(topHtml, /重启当前服务/)

  vm.toggleDockTaskPicker(1)
  assert.equal(vm.svcPickerOpen, false)
  assert.equal(vm.dockPickerPane, 1)
  vm.paletteKey({ key: 'Escape', preventDefault() {}, stopPropagation() {} })
  assert.equal(vm.dockPickerPane, 0)
})

test('多任务统一胶囊：空占位启动真实任务不残留，多任务并排显示同款胶囊并支持各自切输出与启停', async () => {
  const { vm, window, actions } = panel(undefined, { innerWidth: 1440 })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }] } })
  const tasks = (webPid, previewPid) => ({
    Tasks: {
      p: [
        { ID: 'build', Name: '编译（生产环境）', Service: false, HasLog: false, Info: {} },
        { ID: 'web', Name: '启动前端1', Service: true, HasLog: !!webPid, Info: webPid ? { pid: webPid } : {} },
        { ID: 'preview', Name: '启动前端2', Service: true, HasLog: !!previewPid, Info: previewPid ? { pid: previewPid } : {} },
      ],
    },
  })
  const flush = (webPid, previewPid) => {
    const snap = tasks(webPid, previewPid)
    for (let i = 0; i < 4; i++) window.receiveDesktop(snap)
  }
  window.receiveDesktop(tasks(0, 0))
  vm.inspectProject('p', 'build')
  vm.triggerTaskFromMenu('p', 'web', 'start')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['web'])
  assert.equal(actions.at(-1).Desktop.Op, 'start')
  assert.equal(actions.at(-1).Desktop.Task, 'web')

  flush(10, 0)
  vm.triggerTaskFromMenu('p', 'preview', 'start')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['web', 'preview'])
  flush(10, 20)
  const html = await renderPanel(vm)
  const dockHtml = html.match(/<section class="dockPanel[\s\S]*?<\/section>/)?.[0] || ''
  assert.doesNotMatch(dockHtml, /class="logTabStrip"/)
  assert.match(dockHtml, /class="dockTaskPills"/)
  assert.equal((dockHtml.match(/class="runSplitPill dockRunPill/g) || []).length, 2)
  assert.match(dockHtml, /aria-label="停止 启动前端1"/)
  assert.match(dockHtml, /aria-label="停止 启动前端2"/)

  // 点击各自名称切换到各自输出。
  vm.selectLogTab('web')
  assert.equal(vm.activeLogTabId, 'web')
  vm.selectLogTab('preview')
  assert.equal(vm.activeLogTabId, 'preview')
  flush(10, 20)

  // 点击运行中胶囊左侧开关就地停止，不切走当前输出。
  vm.toggleLogTabTask(vm.logTabItems.find(t => t.id === 'web'))
  assert.equal(vm.activeLogTabId, 'preview')
  assert.equal(actions.at(-1).Desktop.Op, 'stop')
  assert.equal(actions.at(-1).Desktop.Task, 'web')

  // 点击未运行胶囊左侧开关直接切换并启动。
  flush(0, 20)
  const before = actions.length
  vm.toggleLogTabTask(vm.logTabItems.find(t => t.id === 'web'))
  assert.equal(vm.activeLogTabId, 'web')
  assert.equal(actions.length - before, 1)
  assert.equal(actions.at(-1).Desktop.Op, 'start')
  assert.equal(actions.at(-1).Desktop.Task, 'web')
})

test('首次点击启动再点编译不会覆盖启动胶囊（兼容记忆布局展开与快照回传前连点）', async () => {
  // 1. 记忆布局展开抽屉（logTabs 为空）时直接点底部单胶囊启动，不等快照返回紧接点编译应并排保留两个胶囊。
  const { vm, window } = panel(undefined, { innerWidth: 1440 })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }] } })
  window.receiveDesktop({
    Tasks: {
      p: [
        { ID: 'run', Name: '启动', Service: true, HasLog: false, Info: {} },
        { ID: 'build', Name: '编译', Service: false, HasLog: false, Info: {} },
      ],
    },
  })
  vm.dock = true
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), [])
  vm.paneAction(vm.mainLog, 'start')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['run'])
  // 后端尚未返回 pid/HasLog 时紧接点击编译，不应把「启动」当空占位覆盖。
  vm.triggerTaskFromMenu('p', 'build', 'start')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['run', 'build'])
  assert.equal(vm.activeLogTabId, 'build')

  // 2. 对话顶栏启动后尚未回传快照时连点另一个任务，同样保留先启动的任务胶囊。
  const { vm: vm2, window: win2 } = panel(undefined, { innerWidth: 1440 })
  win2.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }] } })
  win2.receiveDesktop({
    Tasks: {
      p: [
        { ID: 'run', Name: '启动', Service: true, HasLog: false, Info: {} },
        { ID: 'build', Name: '编译', Service: false, HasLog: false, Info: {} },
      ],
    },
  })
  vm2.inspectProject('p', 'run', 'start')
  vm2.triggerTaskFromMenu('p', 'build', 'start')
  assert.deepEqual(Array.from(vm2.logTabItems, t => t.id), ['run', 'build'])
  assert.equal(vm2.activeLogTabId, 'build')
})

test('服务总览启动或重启脚本默认打开日志框，停止保持原面板状态且不残留跨项目空占位', async () => {
  // 1. 卡片与表格视图的任务启停和重启按钮均通过 runServiceTask 统一处理，不再绕过日志面板直接调用 desktop。
  const tpl = readFileSync(require.resolve('./service_overview.html'), 'utf8')
  assert.doesNotMatch(tpl, /desktop\((?:'restart'|row\.running|item\.row\.running)/)
  assert.equal((tpl.match(/runServiceTask\(/g) || []).length, 10)

  const { vm, window, actions } = panel(undefined, { innerWidth: 1440 })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  const makeTasks = (devPid = 0, buildPid = 0, apiPid = 0) => ({
    Tasks: {
      p: [
        { ID: 'dev', Name: '开发', Service: true, HasLog: !!devPid, Info: devPid ? { pid: devPid } : {} },
        { ID: 'build', Name: '编译', Service: false, HasLog: !!buildPid, Info: buildPid ? { pid: buildPid } : {} },
      ],
      q: [
        { ID: 'api', Name: '接口', Service: true, HasLog: !!apiPid, Info: apiPid ? { pid: apiPid } : {} },
      ],
    },
  })
  window.receiveDesktop(makeTasks(0, 0, 0))
  vm.servicesOpen = true
  await vue.nextTick()
  assert.equal(vm.dockVisible, false)

  // 2. 面板关闭时启动脚本，默认打开日志框并定位到该脚本输出，且留在服务总览视图。
  vm.runServiceTask('p', 'build', 'start')
  assert.equal(vm.servicesOpen, true)
  assert.equal(vm.dockVisible, true)
  assert.equal(vm.dockMode, 'log')
  assert.equal(vm.focusedProjectID, 'p')
  assert.equal(vm.dockProject?.ID, 'p')
  assert.equal(vm.activeLogTabId, 'build')
  assert.equal(vm.currentTask?.ID, 'build')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['build'])
  assert.equal(actions.at(-1).Desktop.Op, 'start')
  assert.equal(actions.at(-1).Desktop.Project, 'p')
  assert.equal(actions.at(-1).Desktop.Task, 'build')
  assert.equal(actions.at(-1).Desktop.Watch, 'build')

  // 3. 连续启动另一个项目的服务时，并排保留刚启动的脚本标签并切到新服务日志。
  vm.runServiceTask('q', 'api', 'start')
  assert.deepEqual(Array.from(vm.logTabItems, t => t.id), ['build', 'api'])
  assert.equal(vm.activeLogTabId, 'api')
  assert.equal(vm.focusedProjectID, 'q')
  assert.equal(actions.at(-1).Desktop.Op, 'start')
  assert.equal(actions.at(-1).Desktop.Task, 'api')

  // 4. 在终端模式或历史日志模式下重启任务，自动切回当前日志流并清空旧输出。
  for (let i = 0; i < 4; i++) window.receiveDesktop(makeTasks(10, 0, 20))
  vm.inspectProject('q', '', 'console')
  assert.equal(vm.dockMode, 'terminal')
  vm.logPrevMode = { ...vm.logPrevMode, 1: true }
  vm.mainLog.receiveSnapshot({
    entries: [{ id: 1, atMs: Date.now(), stream: 'stdout', level: '', raw: 'stale log' }],
    hasPrev: true, truncated: false, lastId: 1,
  })
  vm.runServiceTask('q', 'api', 'restart')
  assert.equal(vm.dockVisible, true)
  assert.equal(vm.dockMode, 'log')
  assert.equal(vm.activeLogTabId, 'api')
  assert.equal(vm.logPrevMode[1], false)
  assert.equal(vm.mainLog.text, '')
  assert.equal(actions.at(-1).Desktop.Op, 'restart')
  assert.equal(actions.at(-1).Desktop.Task, 'api')

  // 5. 停止运行中任务不打断当前查看的日志，也不在面板收起时强行撑开日志框。
  for (let i = 0; i < 4; i++) window.receiveDesktop(makeTasks(10, 0, 20))
  vm.runServiceTask('p', 'dev', 'stop')
  assert.equal(vm.activeLogTabId, 'api')
  assert.equal(actions.at(-1).Desktop.Op, 'stop')
  assert.equal(actions.at(-1).Desktop.Task, 'dev')

  for (let i = 0; i < 4; i++) window.receiveDesktop(makeTasks(0, 0, 20))
  vm.toggleDock()
  assert.equal(vm.dockVisible, false)
  vm.runServiceTask('q', 'api', 'stop')
  assert.equal(vm.dockVisible, false)
  assert.equal(actions.at(-1).Desktop.Op, 'stop')
  assert.equal(actions.at(-1).Desktop.Task, 'api')

  // 6. 空闲打开面板生成单项目空占位后，跨项目启动真实脚本不残留空占位标签。
  const { vm: vm2, window: win2 } = panel(undefined, { innerWidth: 1440 })
  win2.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: '前端' }, { ID: 'q', Name: '后端' }] } })
  win2.receiveDesktop(makeTasks(0, 0, 0))
  vm2.servicesOpen = true
  vm2.toggleDock()
  assert.deepEqual(Array.from(vm2.logTabItems, t => t.id), ['dev'])
  vm2.toggleDock()
  vm2.runServiceTask('q', 'api', 'start')
  assert.equal(vm2.dockVisible, true)
  assert.deepEqual(Array.from(vm2.logTabItems, t => t.id), ['api'])
  assert.equal(vm2.activeLogTabId, 'api')
})

test('侧栏项目行移除重复启动和三个点按钮，保留顶栏与服务总览启停及项目右键菜单', async () => {
  const { vm, window } = panel(undefined, { innerWidth: 1440 })
  window.receiveWorkspace({ Chats: [], State: { Projects: [{ ID: 'p', Name: 'RuoYi-Vue3' }] } })
  vm.create('p')
  window.receiveDesktop({
    Tasks: {
      p: [
        { ID: 'dev', Name: '启动前端', Service: true, Favorite: true, Info: {} },
      ],
    },
  })

  const chatHtml = await renderPanel(vm)
  const projRow = chatHtml.match(/<div class="projRow[^]*?<\/div>/)?.[0] || ''
  assert.ok(projRow, '应渲染侧栏项目行')
  assert.match(projRow, /class="tinyBtn projectNewChat"/)
  assert.doesNotMatch(projRow, /projHoverTools|projectMore|更多项目操作|启动 启动前端/)
  assert.match(chatHtml, /class="runSplitPill"[\s\S]*?title="启动 启动前端"/)

  vm.openProjectContextMenu({ clientX: 60, clientY: 80 }, { ID: 'p', Name: 'RuoYi-Vue3' })
  const menuLabels = vm.ctxMenu.items.filter(i => !i.divider).map(i => i.label)
  assert.ok(menuLabels.includes('启动 启动前端') && menuLabels.includes('项目设置…'))

  vm.servicesOpen = true
  const overviewHtml = await renderPanel(vm)
  assert.match(overviewHtml, /class="tinyBtn spcRun play"[^>]*aria-label="启动 · 启动前端"/)
})

test('账号额度页支持人性化倒计时、多账号展示、消耗节奏参考线、过期与缓存降级提示', async () => {
  const { vm, window, actions } = panel(undefined, { innerWidth: 1440 })
  const now = Date.now()
  const today = new Date(now)
  const todayStr = [today.getFullYear(), String(today.getMonth() + 1).padStart(2, '0'), String(today.getDate()).padStart(2, '0')].join('-')
  window.receiveWorkspace({
    State: { Projects: [{ ID: 'p1', Name: 'Orvix' }], Select: 'p1' },
    Selected: 0,
    Chats: [],
    InstanceReady: true,
    Configs: [
      { Name: 'CodexMain', Home: 'C:/c1', Label: '主力 Plus', Color: '#365bce', Role: '', Model: '', Effort: '', Disabled: false, Limit: 3, Timeout: 3 },
      { Name: 'CodexWork', Home: 'C:/c2', Label: '备用 Pro', Color: '#0e6e4d', Role: '', Model: '', Effort: '', Disabled: false, Limit: 3, Timeout: 3 },
      { Name: 'CodexApi', Home: 'C:/c3', Label: '中转站', Color: '#bf6342', Role: '', Model: '', Effort: '', Disabled: false, Limit: 3, Timeout: 3 },
      { Name: 'Claude1', Home: 'C:/cl', Label: 'Claude', Color: '#d97757', Role: '', Model: '', Effort: '', Disabled: false, Limit: 3, Timeout: 3, Claude: true },
    ],
    Health: {
      CodexMain: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt', Plan: 'plus', CheckedAt: Math.floor(now / 1000) - 30, Quota: '', Checking: false, Checked: '12:20' },
      CodexWork: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt', Plan: 'pro', CheckedAt: Math.floor(now / 1000) - 60, Quota: '', Checking: false, Checked: '12:19' },
      CodexApi: { Login: '已登录（API 密钥）', AuthMode: 'apikey', ServiceHost: 'relay.example.com', CheckedAt: Math.floor(now / 1000) - 60, Quota: '', Checking: false, Checked: '12:19' },
      Claude1: { Login: '已登录', CheckedAt: Math.floor(now / 1000) - 60, Quota: 'CLI 未提供剩余额度', Checking: false, Checked: '12:19' },
    },
    Limits: [
      { Agent: 'Codex', Name: '5 小时', Remaining: 63, Reset: now + 52 * 60_000, WindowMins: 300 },
      { Agent: 'Codex', Name: '每周', Remaining: 94, Reset: now + 9832 * 60_000, WindowMins: 10080 },
      { Agent: 'Antigravity', Name: 'Gemini Pro 5h', Remaining: 4, Reset: now + 3 * 3600_000, WindowMins: 300 },
    ],
    ProfileLimits: {
      CodexWork: [
        { Agent: 'Codex', Name: '5 小时', Remaining: 18, Reset: now + 2 * 3600_000, WindowMins: 300 },
        { Agent: 'Codex', Name: '每周', Remaining: 0, Reset: now - 5 * 60_000, WindowMins: 10080 },
      ],
    },
    QuotaStatus: {
      Codex: { Checking: false, UpdatedAt: now - 20_000, Error: '' },
      Antigravity: { Checking: false, UpdatedAt: now - 40_000, Error: '查询超时，请检查网络或稍后重试' },
    },
    AgyCurrent: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
    AgyAccounts: [
      { ID: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', Label: '工作 Google', Model: '', Effort: '', SignedIn: true },
      { ID: 'fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210', Label: '个人 Google', Model: '', Effort: '', SignedIn: true },
    ],
    DailyBuckets: [
      { Date: todayStr, Project: 'p1', Agent: 'Codex', Model: 'gpt-5.4', Calls: 2, Known: 2, Input: 1000, Output: 500, Cache: 0, Thinking: 0, Total: 1500, USD: 0, Costs: 0, Millis: 2000, Failed: 0, CompactSaved: 0 },
      { Date: todayStr, Project: 'p1', Agent: 'Claude Code', Model: 'sonnet', Calls: 3, Known: 3, Input: 8000, Output: 2000, Cache: 0, Thinking: 0, Total: 10000, USD: 0.45, Costs: 3, Millis: 5000, Failed: 0, CompactSaved: 0 },
    ],
    Models: [],
    ProcessedSend: 0,
    Notice: '',
    ModelError: '',
  })

  // 1. quotaForecast 改为人性化天/小时/分钟倒计时，不再出现 9832 分钟。
  assert.doesNotMatch(vm.quotaForecast, /9832\s*分钟/)
  assert.match(vm.quotaForecast, /52分钟后重置/)
  assert.match(vm.quotaForecast, /6天19小时后重置/)

  // 2. 侧栏最低余量排除已过期的 0% 窗口，保留有效危急窗口 4%。
  assert.equal(vm.topUsage.minQuota, 4)

  vm.showUsage(true)
  vm.usageTab = '账号额度'
  await vue.nextTick()
  const html = await renderPanel(vm)

  // 3. 侧栏徽标带 critical 类，不出现纯分钟数，顶部不再显示汇总状态条。
  assert.doesNotMatch(html, /9832\s*分钟/)
  assert.match(html, /class="settingsCount low critical"[^>]*>余 4%<\/span>/)
  assert.doesNotMatch(html, /quotaSummaryStrip|整体余量充足|最紧张：|低余量提醒：|上次更新/)

  // 4. Codex 多账号卡片展示主力 Plus、备用 Pro、API 密钥三块，包含节奏充裕/消耗偏快/已到期状态与参考线。
  assert.match(html, /3 个账号/)
  assert.match(html, /主力 Plus[\s\S]*?ChatGPT · Plus[\s\S]*?节奏充裕[\s\S]*?余 63%[\s\S]*?52分钟后重置[\s\S]*?6天19小时后重置/)
  assert.match(html, /备用 Pro[\s\S]*?ChatGPT · Pro[\s\S]*?消耗偏快[\s\S]*?余 18%[\s\S]*?已到重置时间[\s\S]*?立即刷新/)
  assert.match(html, /中转站[\s\S]*?API 密钥 · relay\.example\.com[\s\S]*?API 密钥模式无订阅额度窗口/)
  assert.match(html, /class="quotaPaceTick"/)

  // 5. Antigravity 刷新失败保留缓存窗口并展示内联缓存降级告警，附带已保存快照切号提示。
  assert.match(html, /工作 Google[\s\S]*?刷新失败：查询超时，请检查网络或稍后重试（当前显示上次缓存）[\s\S]*?余 4%[\s\S]*?另有 1 个已登录账号/)

  // 6. Claude Code 不再显示冷冰冰的「暂无数据」，展示明确说明、本机调用摘要与官网直达链接。
  assert.match(html, /CLI 暂不提供剩余额度[\s\S]*?本机记录：今日 3 次 · 10K Token[\s\S]*?https:\/\/claude\.ai\/settings\/usage/)
  assert.doesNotMatch(html, />暂无数据</)

  // 7. 定向刷新与全量刷新：单点 Codex/Antigravity/次账号分别发对应命令，全量刷新兼顾次账号探测。
  actions.length = 0
  vm.refreshQuotaAccount('Codex', 'CodexMain')
  assert.equal(actions.at(-1).Action, 'refreshUsage')
  assert.equal(actions.at(-1).Request.Lead, 'Codex')

  vm.refreshQuotaAccount('Codex', 'CodexWork')
  assert.equal(actions.at(-1).Action, 'probeProfile')
  assert.equal(actions.at(-1).Request.Profile, 'CodexWork')

  vm.refreshQuotaAccount('Antigravity')
  assert.equal(actions.at(-1).Action, 'refreshUsage')
  assert.equal(actions.at(-1).Request.Lead, 'Antigravity')

  actions.length = 0
  vm.refreshQuotaAll()
  assert.ok(actions.some(a => a.Action === 'probeProfile' && a.Request?.Profile === 'CodexWork'))
  assert.ok(!actions.some(a => a.Action === 'probeProfile' && a.Request?.Profile === 'CodexApi'))
  assert.equal(actions.at(-1).Action, 'refreshUsage')

  // 8. 快捷操作：查看消耗概览切到概览并筛选对应 Agent。
  vm.runQuotaAction({ label: '查看消耗概览', kind: 'overview', agent: 'Claude Code' })
  assert.equal(vm.usageTab, '概览')
  assert.equal(vm.provider, 'Claude Code')
})

test('同会话原位切换 CLI Agent 与账号：能力自适应、SSE 抗覆盖、AllowSwitch 发送与失败保稿撤销', async () => {
  const { vm, window, actions } = panel()
  const agyId = 'd'.repeat(64)
  const codexModels = [
    { Model: 'gpt-5', InputModalities: ['text', 'image'], ServiceTiers: [{ ID: 'fast' }], SupportedReasoningEfforts: [{ ReasoningEffort: 'high' }] },
    { Model: 'gpt-5-mini', InputModalities: ['text'], SupportedReasoningEfforts: [{ ReasoningEffort: 'medium' }] },
  ]
  const packet = {
    InstanceReady: true,
    Configs: [
      { Name: 'Codex', Label: '主力 Codex', Home: 'D:/c1', Model: 'gpt-5', Effort: 'high' },
      { Name: 'Codex2', Label: '副号 Codex', Home: 'D:/c2', Model: 'gpt-5-mini', Effort: 'medium' },
      { Name: 'Claude', Label: 'work', Home: 'D:/cl1', Claude: true, Model: 'sonnet', Effort: 'high' },
    ],
    Relays: [{ ID: 'r1', Name: 'API 账号', Base: 'https://api.example.com/v1', Protocol: 'chat', Model: 'm1' }],
    Health: {
      Codex: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' },
      Codex2: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' },
      Claude: { Login: '已登录' },
    },
    Models: codexModels,
    Catalogs: { Codex: { Models: codexModels }, Codex2: { Models: codexModels } },
    AgyCurrent: agyId,
    AgyAccounts: [{ ID: agyId, Label: 'Agy 主号', Model: 'gemini-pro', Effort: 'medium', SignedIn: true }],
    AgyCatalog: { Models: ['gemini-pro'], AcceptEdits: true, Auto: true, Image: true, Efforts: { 'gemini-pro': ['medium', 'high'] } },
    Chats: [{
      ID: 401, Project: 'p', Title: '长对话', Lead: 'Codex', Profile: 'Codex', ClaudeProfile: 'Claude',
      Model: 'gpt-5', Effort: 'high', ClaudeModel: 'sonnet', AgyModel: 'gemini-pro',
      Status: '已完成', Native: true, SendID: 10,
      Messages: [
        { User: true, Label: '你', Body: '先定位问题', Context: true },
        { User: false, Label: 'Codex', Body: '已定位到入口', Context: true },
      ],
    }],
    Selected: 401,
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  }
  window.receiveWorkspace(packet)
  vm.select(vm.saved.find(s => s.ID === 401))
  assert.equal(vm.active.ID, 401)

  // 1. 空闲 CLI 会话的账户胶囊提示区分原位切换与 API 新建草稿。
  const claudeItem = vm.accountSwitchGroups.find(g => g.provider === 'Claude Code').items[0]
  const agyItem = vm.accountSwitchGroups.find(g => g.provider === 'Antigravity').items[0]
  const apiItem = vm.accountSwitchGroups.find(g => g.provider === 'API').items[0]
  assert.match(claudeItem.title, /在当前对话切换并自动衔接上下文/)
  assert.match(agyItem.title, /在当前对话切换并自动衔接上下文/)
  assert.match(apiItem.title, /切换将新建草稿会话/)

  // 2. 切换至 Claude Code：留在同会话 ID、权限 review→read、清空 Fast 并支持撤销恢复、冲突 @Claude Code 去重、附图预警、禁用 /compact。
  vm.chooseMode('review')
  vm.draft.fast = true
  vm.selectComposerAccount('Claude Code', 'Claude')
  assert.equal(vm.draft.fast, false)
  assert.equal(vm.selectedPermission.id, 'read')
  vm.cancelPendingSwitch()
  assert.equal(vm.draft.fast, true)
  assert.equal(vm.selectedPermission.id, 'review')

  vm.draft.images = ['data:image/png;base64,AAAA']
  vm.draft.text = '@Claude Code 请继续修复'
  vm.selectComposerAccount('Claude Code', 'Claude')
  assert.equal(vm.active.ID, 401)
  assert.equal(vm.active.Lead, 'Codex')
  assert.equal(vm.activeLead, 'Claude Code')
  assert.equal(vm.currentAccount.provider, 'Claude Code')
  assert.equal(vm.currentAccount.name, 'work')
  assert.equal(vm.selectedPermission.id, 'read')
  assert.equal(vm.draft.fast, false)
  assert.deepEqual([...vm.team], ['Claude Code'])
  assert.match(vm.notice, /Claude Code 暂不支持图片附件/)
  assert.equal(vm.pickerRows.every(r => r.agent === 'Claude Code'), true)
  vm.pickModel('Claude Code', 'opus')
  assert.equal(vm.draft.claude, 'opus')

  const stagedHtml = await renderPanel(vm)
  assert.match(stagedHtml, /pendingSwitchNote[\s\S]*将切换至[\s\S]*Claude Code \(work\)[\s\S]*发送后自动衔接前文上下文[\s\S]*取消/)

  // 有图片附件时阻止发送到 Claude Code；/compact 在原位切换暂存期间不可发起，底栏胶囊同步禁用。
  const beforeBlocked = actions.length
  vm.send(vm.active)
  assert.equal(actions.length, beforeBlocked)
  assert.match(vm.notice, /Claude Code 暂不支持图片附件/)
  vm.draft.text = '/compact'
  vm.send(vm.active)
  assert.match(vm.notice, /取消切换或发送后再压缩原生上下文/)
  vm.active.Stats = [{ Agent: 'Codex', ContextSize: 100000, ContextUsed: 45000 }]
  const ctxHtml = await renderPanel(vm)
  assert.match(ctxHtml, /class="ctxMiniChip"[^>]*\bdisabled\b[^>]*title="[^"]*取消待生效原位切换后再压缩原生上下文"/)
  vm.compact(vm.active)
  assert.equal(actions.some(a => a.Action === 'send' && a.Request?.Compact), false)

  // 3. 常规 SSE Chats 推送绝不覆盖草稿中的 pendingSwitch 与修改后的目标模型。
  window.receiveWorkspace({ ...packet, Chats: [{ ...packet.Chats[0] }] })
  assert.equal(vm.active.ID, 401)
  assert.deepEqual({ ...vm.pendingSwitch }, { lead: 'Claude Code', claudeProfile: 'Claude' })
  assert.equal(vm.draft.claude, 'opus')

  // 4. 切换 Antigravity 开启 accept-edits 后再切换 Codex2：accept-edits→auto；切回原 Codex 主号自动无损还原备份。
  vm.draft.images = []
  vm.selectComposerAccount('Antigravity', agyId)
  assert.equal(vm.activeLead, 'Antigravity')
  vm.chooseMode('accept-edits')
  assert.equal(vm.selectedPermission.id, 'accept-edits')
  vm.selectComposerAccount('Codex', 'Codex2')
  assert.equal(vm.active.ID, 401)
  assert.equal(vm.activeLead, 'Codex')
  assert.equal(vm.instances.selected, 'Codex2')
  assert.equal(vm.draft.model, 'gpt-5-mini')
  assert.equal(vm.selectedPermission.id, 'auto')
  vm.selectComposerAccount('Codex', 'Codex')
  assert.equal(vm.pendingSwitch, undefined)
  assert.equal(vm.activeLead, 'Codex')
  assert.equal(vm.draft.model, 'gpt-5')
  assert.equal(vm.selectedPermission.id, 'review')

  // 5. 再次暂存切换 Claude Code 并发送：携带顶层 AllowSwitch: true；后端拒绝保留切换目标，后端接受后清理。
  vm.selectComposerAccount('Claude Code', 'Claude')
  vm.draft.text = '继续推进'
  vm.send(vm.active)
  const firstSend = actions.at(-1)
  assert.equal(firstSend.Action, 'send')
  assert.equal(firstSend.ID, 401)
  assert.equal(firstSend.AllowSwitch, true)
  assert.equal(firstSend.Request.Lead, 'Claude Code')
  assert.equal(firstSend.Request.ClaudeProfile, 'Claude')
  assert.equal(firstSend.Request.ClaudeModel, 'sonnet')
  assert.equal(firstSend.Request.Write, false)
  // 模拟拒绝（ProcessedSend 已前进但会话 SendID 未更新）：正文与 pendingSwitch 均保留。
  window.receiveWorkspace({ ...packet, ProcessedSend: firstSend.SendID })
  assert.equal(vm.draft.text, '继续推进')
  assert.deepEqual({ ...vm.pendingSwitch }, { lead: 'Claude Code', claudeProfile: 'Claude' })

  // 重发并模拟后端接受更新快照：pendingSwitch 清理且会话更新为 Claude Code。
  vm.send(vm.active)
  const okSend = actions.at(-1)
  assert.equal(okSend.AllowSwitch, true)
  window.receiveWorkspace({
    ...packet,
    ProcessedSend: okSend.SendID,
    Chats: [{
      ...packet.Chats[0],
      Lead: 'Claude Code', ClaudeProfile: 'Claude', SendID: okSend.SendID, Status: '进行中',
    }],
  })
  assert.equal(vm.pendingSwitch, undefined)
  assert.equal(vm.active.Lead, 'Claude Code')
  assert.equal(vm.activeLead, 'Claude Code')
})

test('原位切换边界隔离：API/忙碌/归档/失联/含待发队列会话仍新建草稿', async () => {
  const { vm, window } = panel()
  const base = {
    InstanceReady: true,
    Configs: [
      { Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1', Model: 'gpt-5' },
      { Name: 'Claude', Label: '审阅 Claude', Home: 'D:/cl1', Claude: true, Model: 'sonnet' },
    ],
    Relays: [{ ID: 'r1', Name: '中转', Base: 'https://api.example.com/v1', Protocol: 'chat', Model: 'm1' }],
    Health: { Codex: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' }, Claude: { Login: '已登录' } },
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  }
  const cases = [
    { ID: 501, Lead: 'Codex', Status: '进行中', desc: 'busy' },
    { ID: 502, Lead: 'Codex', Status: '已归档', desc: 'archived' },
    { ID: 503, Lead: 'Codex', Status: '已完成', Detached: true, desc: 'detached' },
    { ID: 504, Lead: 'Codex', Status: '已完成', Follows: [{ ID: 9, Prompt: '排队项', Paused: true }], desc: 'follows' },
    { ID: 505, Lead: 'API', RelayID: 'r1', Status: '已完成', desc: 'fromAPI' },
  ].map(c => ({ Project: 'p', Title: c.desc, Profile: 'Codex', Messages: [{ User: true, Body: 'hi' }], ...c }))

  window.receiveWorkspace({ ...base, Chats: cases, Selected: 501 })
  for (const c of cases) {
    vm.select(vm.saved.find(s => s.ID === c.ID))
    const claudeItem = vm.accountSwitchGroups.find(g => g.provider === 'Claude Code').items[0]
    assert.match(claudeItem.title, /切换将新建草稿会话/, c.desc)
    vm.selectComposerAccount('Claude Code', 'Claude')
    assert.notEqual(vm.active.ID, c.ID, c.desc + ' 应新建草稿')
    assert.equal(vm.active.Lead, 'Claude Code', c.desc)
  }

  // CLI 切往 API 依然新建草稿。
  const idleCli = {
    ID: 506, Project: 'p', Title: '空闲 CLI', Lead: 'Codex', Profile: 'Codex', Status: '已完成',
    WorktreeDir: 'D:/wt-manual',
    Messages: [{ User: true, Body: '原任务', Context: true }],
  }
  const autoTreeCli = {
    ID: 507, Project: 'p', Title: '并行 CLI', Lead: 'Codex', Profile: 'Codex', Status: '已完成',
    WorktreeDir: 'D:/wt-auto', Parallel: { Auto: true, Path: 'D:/wt-auto', Branch: 'b1', Base: 'main', Start: 'abc' },
    Messages: [{ User: true, Body: '并行任务', Context: true }],
  }
  window.receiveWorkspace({ ...base, Chats: [idleCli, autoTreeCli], Selected: 506 })
  vm.selectComposerAccount('API', 'r1')
  assert.notEqual(vm.active.ID, 506)
  assert.equal(vm.active.Lead, 'API')
})

test('时间线切换标记 Role=switch 渲染紧凑居中分隔胶囊、不计工作耗时并重置后续回复身份标题', async () => {
  const { vm, window } = panel()
  window.receiveWorkspace({
    InstanceReady: true,
    Configs: [{ Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1' }],
    Chats: [{
      ID: 601, Project: 'p', Title: '含切换记录', Lead: 'Codex', Profile: 'Codex', Status: '已完成',
      Messages: [
        { User: true, Label: '你', Body: '第一轮问题', Context: true, At: 1766100000000 },
        { User: false, Label: 'Codex', Body: '第一轮回答', Context: true, Millis: 1200, At: 1766100002000 },
        { User: false, Role: 'switch', Label: '切换账号', Body: 'Codex (主号) → Codex (副号)', Context: false, Done: true, At: 1766100005000 },
        { User: true, Label: '你', Body: '第二轮问题', Context: true, At: 1766100006000 },
        { User: false, Label: 'Codex', Body: '第二轮回答', Context: true, Millis: 1500, At: 1766100008000 },
      ],
    }],
    Selected: 601,
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  })
  vm.select(vm.saved.find(s => s.ID === 601))
  const switchRow = vm.replyRows.find(r => r.m.Role === 'switch')
  assert.ok(switchRow)
  assert.equal(switchRow.time, '')
  assert.equal(switchRow.showHead, false)
  // 切换标记后即使同为 Codex，也应重新展示 agentHead 标明身份。
  const secondReply = vm.replyRows.at(-1)
  assert.equal(secondReply.m.Body, '第二轮回答')
  assert.equal(secondReply.showHead, true)

  const html = await renderPanel(vm)
  assert.match(html, /class="msgSwitchDivider" role="separator" aria-label="切换账号：Codex \(主号\) → Codex \(副号\)"/)
  assert.match(html, /class="msgSwitchPill"[\s\S]*class="msgSwitchLabel">切换账号<\/span>[\s\S]*class="msgSwitchBody">Codex \(主号\) → Codex \(副号\)<\/span>/)
  // 当最新消息是切换标记时，流式头部需要重新展示新 Agent 身份。
  window.receiveWorkspace({
    InstanceReady: true,
    Configs: [{ Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1' }],
    Chats: [{
      ID: 601, Project: 'p', Title: '含切换记录', Lead: 'Claude Code', Status: '进行中',
      Messages: [
        { User: false, Label: 'Codex', Body: '前文回答', Context: true },
        { User: false, Role: 'switch', Label: '切换 Agent', Body: 'Codex → Claude Code', Context: false, Done: true },
      ],
    }],
    Selected: 601,
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  })
  assert.equal(vm.showLiveHead, true)
})

test('自然语言委派意图与 @Agent 识别：中英文多句式、@agy、否定防护、代码块隔离与胶囊一键关闭', async () => {
  const { vm, window } = panel()
  window.receiveWorkspace({
    InstanceReady: true,
    Configs: [
      { Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1' },
      { Name: 'Claude', Label: '审阅 Claude', Home: 'D:/cl1', Claude: true },
    ],
    AgyCurrent: 'google-1',
    AgyAccounts: [{ ID: 'google-1', Label: 'Agy' }],
    Chats: [],
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  })
  vm.create('p')
  assert.equal(vm.active.Lead, 'Codex')

  const positiveCases = [
    ['@agy 顺便看一下前端样式', ['Codex', 'Antigravity']],
    ['让 Claude 帮忙审查一下边界条件', ['Codex', 'Claude Code']],
    ['找 Antigravity 同步调研一下实现方案', ['Codex', 'Antigravity']],
    ['派 Claude 和 Antigravity 分别检查前端和后端', ['Codex', 'Claude Code', 'Antigravity']],
    ['和 Antigravity 一起排查这个问题', ['Codex', 'Antigravity']],
    ['与 Claude 并行协作完成评测', ['Codex', 'Claude Code']],
    ['ask claude to review this diff', ['Codex', 'Claude Code']],
    ['delegate to antigravity', ['Codex', 'Antigravity']],
    ['let claude code audit the lock', ['Codex', 'Claude Code']],
  ]
  for (const [text, expected] of positiveCases) {
    vm.draft.text = text
    assert.deepEqual([...vm.team], expected, '正向识别失败: ' + text)
  }

  const negativeCases = [
    '不要让 Claude 修改这里的实现',
    '别 @Antigravity，先只看本地日志',
    "don't ask claude to touch this file",
    '请分析 `ask claude to run` 与 strategy 字段的差异',
    '```\n@Claude Code 审查这段示例代码\n```',
    '检查 @"src/claude.ts" 里的导出函数',
    '单纯对比一下 Claude Code 和 Codex 的上下文窗口',
  ]
  for (const text of negativeCases) {
    vm.draft.text = text
    assert.deepEqual([...vm.team], ['Codex'], '否定/隔离防护失败: ' + text)
  }

  // 胶囊 × 一键取消派生协作者，不改写用户草稿，清空草稿后自动复位。
  vm.draft.text = '让 Claude 和 Antigravity 分别检查前端和后端'
  assert.deepEqual([...vm.team], ['Codex', 'Claude Code', 'Antigravity'])
  const pillsHtml = await renderPanel(vm)
  assert.match(pillsHtml, /将启动子线程：[\s\S]*aria-label="取消派生 Claude Code 子线程"[\s\S]*aria-label="取消派生 Antigravity 子线程"/)
  vm.dismissCollaborator('Claude Code')
  assert.deepEqual([...vm.team], ['Codex', 'Antigravity'])
  assert.equal(vm.draft.text, '让 Claude 和 Antigravity 分别检查前端和后端')
  vm.draft.text = ''
  vm.draft.text = '让 Claude 帮忙审查一下边界条件'
  assert.deepEqual([...vm.team], ['Codex', 'Claude Code'])
})

test('侧栏隐藏子线程和徽标，右侧直接悬浮显示子代理列表', async () => {
  const { vm, window } = panel()
  const parent = {
    ID: 700, Project: 'p', Title: '主对话 · 重构调度器', Lead: 'Codex', Profile: 'Codex',
    Status: '进行中', Started: Date.now() - 5000, ActiveSubtasks: [701, 702],
    Messages: [{ User: true, Label: '你', Body: '并行检查调度器', Context: true }],
  }
  const child1 = {
    ID: 701, ParentID: 700, SubTask: '审查后端锁逻辑', Project: 'p', Title: '审查后端锁逻辑',
    Lead: 'Claude Code', ClaudeProfile: 'Claude', Status: '进行中', Started: Date.now() - 3000,
    Messages: [{ User: true, Label: '委派', Body: '检查锁', Context: true }],
  }
  const child2 = {
    ID: 702, ParentID: 700, SubTask: '检查前端交互', Project: 'p', Title: '检查前端交互',
    Lead: 'Antigravity', Status: '待确认', ApprovalID: 'ap-702', Approval: '执行 npm test',
    Messages: [{ User: true, Label: '委派', Body: '检查交互', Context: true }],
  }
  const archivedChild = {
    ID: 703, ParentID: 700, SubTask: '已归档子任务', Project: 'p', Title: '已归档子任务',
    Lead: 'Claude Code', Status: '已归档', Messages: [],
  }
  window.receiveWorkspace({
    InstanceReady: true,
    Configs: [
      { Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1' },
      { Name: 'Claude', Label: '审阅 Claude', Home: 'D:/cl1', Claude: true },
    ],
    Chats: [parent, child1, child2, archivedChild],
    Selected: 700,
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  })
  vm.select(vm.saved.find(s => s.ID === 700))

  // 1. 左侧边栏和 Ctrl+K 仅展示顶层主会话，子线程不污染侧栏与归档计数。
  assert.equal(vm.visible('p').some(s => !!s.ParentID), false)
  assert.equal(vm.visible('p').some(s => s.ID === 700), true)
  assert.equal(vm.archiveCount, 0)
  assert.deepEqual(Array.from(vm.hits, h => h.id), [700])

  const list = await renderPanel(vm)
  assert.doesNotMatch(list, /sessionSubtasksBadge|sessionSubtasksIcon|subtaskTopBtn/)
  assert.doesNotMatch(list, /class="sessionTitle"[^>]*>审查后端锁逻辑/)
  assert.match(list,/class="childRow"[\s\S]*data-agent="Claude Code"[\s\S]*审查后端锁逻辑[\s\S]*执行中[\s\S]*data-agent="Antigravity"[\s\S]*检查前端交互[\s\S]*待确认/)
  vm.showChild('702')
  assert.equal(vm.active.ID, 700)
  assert.equal(vm.openSubtaskId, 702)
  assert.equal(vm.activeSubtask.ID, 702)
  vm.openSubtask(701)
  assert.equal(vm.openSubtaskId, 701)
  assert.equal(vm.activeSubtask.ID, 701)
  vm.closeSubtaskDrawer()
  assert.equal(vm.openSubtaskId, 0)
  assert.equal(vm.activeSubtask, undefined)
})

test('内联子线程卡片、右侧分栏抽屉直接续聊与审批、Esc 关闭及一键同步回主对话', async () => {
  const { vm, window, actions } = panel()
  const parentIdle = {
    ID: 800, Project: 'p', Title: '多模型协作主对话', Lead: 'Codex', Profile: 'Codex',
    Status: '已完成', SendID: 12,
    Messages: [
      { User: true, Label: '你', Body: '请联合排查', Context: true },
      { User: false, Label: 'Codex', Body: '已汇总各子线程结论', Context: true, Subtasks: [801, 802] },
    ],
  }
  const childClaude = {
    ID: 801, ParentID: 800, SubTask: '分析后端锁', Project: 'p', Title: '分析后端锁',
    Lead: 'Claude Code', ClaudeProfile: 'Claude', ClaudeModel: 'sonnet', Status: '待确认',
    ApprovalID: 'ap-801', Approval: '允许执行 go test ./...',
    Messages: [
      { User: true, Label: '委派', Body: '请审查并发锁', Context: true },
      { User: false, Label: 'Claude Code', Body: '发现一处潜在死锁', Context: true, Millis: 2100 },
    ],
  }
  const childAgy = {
    ID: 802, ParentID: 800, SubTask: '验证前端布局', Project: 'p', Title: '验证前端布局',
    Lead: 'Antigravity', AgyModel: 'gemini-pro', Status: '已完成', SendID: 5,
    Messages: [
      { User: true, Label: '委派', Body: '请检查响应式抽屉', Context: true },
      { User: false, Label: 'Antigravity', Body: '宽屏分栏与窄屏滑覆正常', Context: true, Millis: 1400 },
    ],
  }
  const basePacket = {
    InstanceReady: true,
    Configs: [
      { Name: 'Codex', Label: '工作 Codex', Home: 'D:/c1' },
      { Name: 'Claude', Label: '审阅 Claude', Home: 'D:/cl1', Claude: true, Model: 'sonnet' },
    ],
    AgyCurrent: 'google-1',
    AgyAccounts: [{ ID: 'google-1', Label: 'Agy' }],
    AgyCatalog: { Models: ['gemini-pro'], AcceptEdits: true, Auto: true },
    Chats: [parentIdle, childClaude, childAgy],
    Selected: 800,
    State: { Projects: [{ ID: 'p', Name: '项目' }] },
  }
  window.receiveWorkspace(basePacket)
  vm.select(vm.saved.find(s => s.ID === 800))

  // 1. 历史消息内渲染持久化子线程卡片；点击卡片在右侧分栏打开子线程抽屉，头栏对齐且独立副标题行支持省略号。
  const mainHtml = await renderPanel(vm)
  assert.match(mainHtml, /class="subtaskStrip"[\s\S]*分析后端锁[\s\S]*验证前端布局/)
  vm.openSubtask(802)
  assert.equal(vm.activeSubtask.ID, 802)
  assert.equal(vm.canSyncSubtask(vm.activeSubtask), true)
  const drawerHtml = await renderPanel(vm)
  assert.match(drawerHtml, /class="subtaskDrawer"[\s\S]*class="subtaskHeadRow"[\s\S]*data-agent="Antigravity"[\s\S]*验证前端布局[\s\S]*Antigravity · Gemini Pro[\s\S]*class="subtaskStatusBadge done"[\s\S]*已完成[\s\S]*同步回主对话[\s\S]*宽屏分栏与窄屏滑覆正常/)

  // 2. 子线程权限列表按目标 Agent 能力收窄（Claude Code 不含 review，Antigravity 含 accept-edits/auto）。
  assert.equal(vm.subtaskPermissionOptions(vm.saved.find(s => s.ID === 801)).some(o => o.id === 'review'), false)
  assert.equal(vm.subtaskPermissionOptions(vm.saved.find(s => s.ID === 802)).some(o => o.id === 'accept-edits'), true)

  // 3. 在右侧抽屉直接向子线程 802 发送续聊（Action: 'send', ID: 802），严格隔离主对话草稿；拒绝恢复原文，接受后保持清空。
  vm.draft.text = '主对话草稿保持原样'
  const scope = vue.effectScope()
  const pane = scope.run(()=>vue.proxyRefs(vm.ChatPane.setup({sessionId:802})))
  pane.draft.text = '请补充 980px 断点验证'
  pane.chooseMode('auto')
  pane.send(pane.active)
  const childSend = actions.at(-1)
  assert.equal(childSend.Action, 'send')
  assert.equal(childSend.ID, 802)
  assert.equal(childSend.KeepSelection,true)
  assert.equal(childSend.Request.Lead, 'Antigravity')
  assert.equal(childSend.Request.Prompt, '请补充 980px 断点验证')
  assert.equal(childSend.Request.Write, true)
  assert.equal(childSend.Request.Permission, 'auto')
  assert.equal(childSend.Request.Helper, '')
  assert.equal(vm.draft.text, '主对话草稿保持原样')
  assert.equal(pane.draft.text, '')
  assert.equal(vm.drafts[802].text, '')
  // 模拟拒绝（例如并发写入拦截）：自动恢复子线程原文。
  window.receiveWorkspace({ ...basePacket, ProcessedSend: childSend.SendID })
  assert.equal(pane.draft.text, '请补充 980px 断点验证')
  // 重新发送并收到后端接受回执（含 SendID 匹配）：子线程输入框与响应式草稿彻底清空。
  pane.send(pane.active)
  const okChildSend = actions.at(-1)
  assert.equal(pane.draft.text, '')
  window.receiveWorkspace({
    ...basePacket,
    ProcessedSend: okChildSend.SendID,
    Chats: [
      parentIdle,
      childClaude,
      {
        ...childAgy,
        SendID: okChildSend.SendID,
        Status: '已完成',
        Messages: [
          ...childAgy.Messages,
          { User: true, Label: '你', Body: '请补充 980px 断点验证', Context: true },
          { User: false, Label: 'Antigravity', Body: '980px 断点下抽屉滑覆正常', Context: true },
        ],
      },
    ],
  })
  assert.equal(pane.draft.text, '')
  assert.equal(vm.drafts[802].text, '')
  const afterSendHtml = await renderPanel(vm)
  assert.match(afterSendHtml, /class="subtaskDrawer"[\s\S]*class="composerInput[^"]*"[^>]*><\/textarea>/)
  // 即使预览/兼容快照未同步回写 child.SendID、但已落盘该用户消息，也不误触发 rejectSend 恢复旧文本。
  pane.draft.text = '二次追问'
  pane.send(pane.active)
  const compatSend = actions.at(-1)
  window.receiveWorkspace({
    ...basePacket,
    ProcessedSend: compatSend.SendID,
    Chats: [
      parentIdle,
      childClaude,
      {
        ...childAgy,
        SendID: okChildSend.SendID,
        Status: '已完成',
        Messages: [
          ...childAgy.Messages,
          { User: true, Label: '你', Body: '请补充 980px 断点验证', Context: true },
          { User: false, Label: 'Antigravity', Body: '980px 断点下抽屉滑覆正常', Context: true },
          { User: true, Label: '你', Body: '二次追问', Context: true },
        ],
      },
    ],
  })
  assert.equal(pane.draft.text, '')

  scope.stop()
  // 4. 切换到子线程 801 展示独立审批卡，并可直接触发 accept/decline。
  vm.openSubtask(801)
  const apHtml = await renderPanel(vm)
  assert.match(apHtml, /class="approvalCard[\s\S]*允许执行 go test/)

  // 5. 切回已完成子线程 802 一键「同步回主对话」，下发 Action: 'syncSubtask'；主对话时间线渲染 Role: 'subtask-sync' 卡片。
  vm.openSubtask(802)
  await vm.syncSubtask()
  const syncCmd = actions.at(-1)
  assert.deepEqual({ ...syncCmd }, { Action: 'syncSubtask', ID: 802 })
  assert.match(vm.toast, /已同步子线程结论到主对话/)
  window.receiveWorkspace({
    ...basePacket,
    Chats: [
      {
        ...parentIdle,
        Messages: [
          ...parentIdle.Messages,
          { User: false, Role: 'subtask-sync', Label: '子线程同步 · Antigravity', Body: '已确认 980px 窄屏滑覆无遮挡', Context: true, Done: true, Subtasks: [802] },
          { User: false, Label: 'Codex', Body: '收到子线程结论，继续收尾', Context: true, Millis: 900 },
        ],
      },
      childClaude,
      childAgy,
    ],
  })
  const syncRow = vm.replyRows.find(r => r.m.Role === 'subtask-sync')
  assert.ok(syncRow)
  assert.equal(syncRow.time, '')
  assert.equal(vm.replyRows.at(-1).showHead, true)
  const syncedHtml = (await renderPanel(vm)).replace(/<span class="mdGap"> +<\/span>/g, ' ')
  assert.match(syncedHtml, /class="subtaskSyncCard"[\s\S]*子线程同步 · Antigravity[\s\S]*查看子线程[\s\S]*已确认 980px 窄屏滑覆无遮挡/)

  // 6. 进行中的多模型协作主对话通过 ActiveSubtasks 渲染实时脉冲子线程卡片；Esc 关闭子线程抽屉。
  window.receiveWorkspace({
    ...basePacket,
    Chats: [{ ...parentIdle, Status: '进行中', ActiveSubtasks: [801] }, { ...childClaude, Status: '进行中', Started: Date.now() - 1000 }, childAgy],
  })
  const liveHtml = await renderPanel(vm)
  assert.match(liveHtml, /class="subtaskCard running"[\s\S]*执行中[\s\S]*分析后端锁/)
  vm.paletteKey({ key: 'Escape', isComposing: false, repeat: false, preventDefault() {} })
  assert.equal(vm.openSubtaskId, 0)
  assert.equal(vm.activeSubtask, undefined)
})

test('右侧内置浏览器面板支持顶栏切换、Agent 状态自动展开、元素拾取入稿与报错一键发给 Agent', async () => {
  const { vm, window } = panel()
  window.receiveWorkspace({
    State: { Projects: [{ ID: 'p1', Name: 'Demo', Dir: 'D:/demo' }] },
    Chats: [],
    InstanceReady: true,
    Configs: [{ Name: 'Codex1', Home: 'D:/c1' }],
    Health: { Codex1: { Login: '已登录' } },
  })
  window.receiveDesktop({
    Projects: { p1: { Dir: 'D:/demo' } },
    Tasks: { p1: [{ ID: 't1', Name: 'web', Service: true, Info: { pid: 1234, ports: [5173] } }] },
    Shells: [],
  })
  vm.create('p1')
  await vue.nextTick()

  // 1. 顶栏点击打开后展示空态与运行中本地服务快捷入口。
  vm.toggleBrowser()
  await vue.nextTick()
  assert.equal(vm.browserOpen, true)
  const emptyHtml = await renderPanel(vm)
  assert.match(emptyHtml, /class="browserPane"[\s\S]*内置调试浏览器[\s\S]*web :5173/)

  // 2. Agent 通过 MCP 打开网页并设置 Thinking 状态时自动更新标签与徽标。
  await vm.closeBrowser()
  assert.equal(vm.browserOpen, false)
  window.receiveBrowserState({
    open: true,
    activeTabId: 'tab-1',
    tabs: [{ id: 'tab-1', url: 'http://localhost:5173/', title: 'Demo App', loading: false, canGoBack: true, canGoForward: false }],
    agentBusy: true,
    agentLabel: 'Thinking...',
    pickerActive: false,
    consoleErrors: 2,
    networkErrors: 1,
  })
  await vue.nextTick()
  assert.equal(vm.browserOpen, true)
  assert.equal(vm.browserErrorTotal, 3)
  assert.equal(vm.browserUrlInput, 'http://localhost:5173/')
  const liveHtml = await renderPanel(vm)
  assert.match(liveHtml, /class="browserTab active"[\s\S]*Demo App[\s\S]*Thinking\.\.\.[\s\S]*browserErrCount">3</)

  // 3. 点选元素回传后直接插入当前草稿输入框；控制台错误可一键填入输入框。
  window.receiveBrowserPicked({
    url: 'http://localhost:5173/',
    tag: 'button',
    selector: '#submit-btn',
    text: '提交订单',
    html: '<button id="submit-btn">提交订单</button>',
    x: 120,
    y: 260,
    width: 96,
    height: 32,
  })
  assert.match(vm.draft.text, /#submit-btn[\s\S]*提交订单/)

  vm.browserConsoleLogs = [{ level: 'error', text: 'TypeError: boom', url: 'app.js', line: 12, at: Date.now() }]
  vm.browserNetworkLogs = [{ method: 'POST', url: 'http://localhost:5173/api/save', status: 500, failed: true, at: Date.now() }]
  vm.sendBrowserErrorsToChat()
  assert.match(vm.draft.text, /TypeError: boom[\s\S]*POST http:\/\/localhost:5173\/api\/save → 500/)
})

test('Codex 账号认证失效（401/令牌撤销）时隐藏过期额度条，避免同时显示连接异常与旧剩余额度', async () => {
  const { vm, window } = panel()
  const reset = Date.now() + 3 * 3600 * 1000
  window.receiveWorkspace({
    State: { Projects: [{ ID: 'p1', Name: 'Demo', Dir: 'D:/demo' }] },
    Chats: [],
    InstanceReady: true,
    Configs: [{ Name: 'Codex3', Home: 'D:/codex3' }],
    Profiles: ['Codex3'],
    Limits: [{ Agent: 'Codex', Name: '5 小时', Remaining: 100, Reset: reset }],
    ProfileLimits: { Codex3: [{ Agent: 'Codex', Name: '5 小时', Remaining: 100, Reset: reset }] },
    Health: {
      Codex3: {
        Login: 'API 密钥无效或身份验证失败，请检查配置',
        AuthMode: 'chatgpt',
        Windows: [{ Label: '5 小时', Remaining: 100, ResetsAt: Math.floor(reset / 1000) }],
      },
    },
  })
  await vue.nextTick()
  assert.equal(vm.instances.quotaWindows({ Name: 'Codex3', Home: 'D:/codex3' }).length, 0)
  const codexCard = vm.quotaOverview.cards.find(c => c.agent === 'Codex')
  assert.ok(codexCard)
  assert.equal(codexCard.accounts[0].windows.length, 0)
})

test('对话内账号认证失效时展示清晰重登或改配置提示，不显示无效的切换到本地历史红条，且超时不误阻断', async () => {
  const { vm, window, actions } = panel()
  const reset = Date.now() + 3 * 3600 * 1000
  const failedChat = {
    ID: 91,
    Project: 'p1',
    Title: '失效测试',
    Lead: 'Codex',
    Profile: 'Codex3',
    Native: true,
    Status: '失败',
    FailedAgent: 'Codex',
    Diagnosis: '调用未完成。请检测实例连接，打开会话查看具体错误。',
    Messages: [
      { User: true, Label: '你', Body: '测一下', Context: false },
      { User: false, Label: 'Codex', Body: 'Codex: 调用未完成。请检测实例连接，打开会话查看具体错误。 · 请检查 CLI 登录状态', Context: false },
    ],
  }
  const basePacket = {
    State: { Projects: [{ ID: 'p1', Name: 'Demo', Dir: 'D:/demo' }] },
    Chats: [failedChat],
    Selected: 91,
    InstanceReady: true,
    Configs: [
      { Name: 'Codex3', Home: 'D:/codex3' },
      { Name: 'CodexAPI', Label: '中转站', Home: 'D:/codex-api' },
    ],
    Profiles: ['Codex3', 'CodexAPI'],
  }

  // 1. OAuth 账号认证失效：展示红色 accountIssue（含重试检测与重新登录），隐藏旧 diagnosisBar，且一键重新登录直接触发 loginProfile。
  window.receiveWorkspace({
    ...basePacket,
    Health: {
      Codex3: { Login: '登录已失效或被撤销，请重新登录', AuthMode: 'chatgpt' },
      CodexAPI: { Login: 'API 密钥无效或身份验证失败，请检查配置', AuthMode: 'apikey', Managed: true },
    },
  })
  vm.select(vm.saved[0])
  vm.draft.text = '继续'
  await vue.nextTick()
  assert.equal(vm.accountIssue?.tone, 'err')
  assert.equal(vm.accountIssue?.relogin, true)
  assert.equal(vm.accountIssue?.login, 'Codex3')
  assert.equal(vm.composerAction.disabled, true)
  assert.equal(vm.diagnosisNotice, null)
  const oauthHtml = await renderPanel(vm)
  assert.match(oauthHtml, /composerNote err accountIssueNote[\s\S]*Codex3 登录已失效或被撤销，请重新登录[\s\S]*重试检测[\s\S]*重新登录/)
  assert.doesNotMatch(oauthHtml, /class="diagnosisBar"/)
  assert.doesNotMatch(oauthHtml, /切换到本地历史/)
  await vm.connectFromChat('Codex', 'Codex3')
  assert.equal(actions.filter(a => a.Action === 'loginProfile' && a.Request?.Profile === 'Codex3').length, 1)

  // 2. 托管 API Key 账号认证失效：提示更新配置并提供「修改配置」入口，不走 OAuth 登录。
  vm.agentHubOpen = false
  window.receiveWorkspace({
    ...basePacket,
    Chats: [{ ...failedChat, Profile: 'CodexAPI' }],
    Health: {
      Codex3: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' },
      CodexAPI: { Login: 'API 密钥无效或身份验证失败，请检查配置', AuthMode: 'apikey', Managed: true },
    },
  })
  await vue.nextTick()
  assert.equal(vm.accountIssue?.manageId, 'CodexAPI')
  assert.equal(vm.accountIssue?.relogin, undefined)
  const apiHtml = await renderPanel(vm)
  assert.match(apiHtml, /中转站 认证失败或密钥无效，请更新配置[\s\S]*重试检测[\s\S]*修改配置/)

  // 3. 历史旧失败会话尚无健康状态时，自动将「请检查 CLI 登录状态」升级为清晰认证提示与「重新登录」按钮，不显示「切换到本地历史」。
  window.receiveWorkspace({
    ...basePacket,
    Chats: [failedChat],
    Health: {},
  })
  await vue.nextTick()
  assert.equal(vm.accountIssue, undefined)
  assert.ok(vm.diagnosisNotice)
  assert.match(vm.diagnosisNotice.message, /身份验证失败/)
  assert.equal(vm.diagnosisNotice.action?.kind, 'relogin')
  const legacyHtml = await renderPanel(vm)
  assert.match(legacyHtml, /class="diagnosisBar"[\s\S]*身份验证失败[\s\S]*重新登录/)
  assert.doesNotMatch(legacyHtml, /切换到本地历史/)

  // 4. 探测超时文案（含「重新登录」字样）不应误判为认证失效，既保留额度也不阻断发送；重新登录恢复健康后旧认证失败条自动消失。
  window.receiveWorkspace({
    ...basePacket,
    Chats: [failedChat],
    Limits: [{ Agent: 'Codex', Name: '5 小时', Remaining: 80, Reset: reset }],
    ProfileLimits: { Codex3: [{ Agent: 'Codex', Name: '5 小时', Remaining: 80, Reset: reset }] },
    Health: {
      Codex3: { Login: '连接超时，请检查网络/代理或重新登录', AuthMode: 'chatgpt' },
    },
  })
  await vue.nextTick()
  assert.equal(vm.instances.isAuthInvalidHealth(vm.instances.health.Codex3), false)
  assert.equal(vm.accountIssue, undefined)
  assert.equal(vm.composerAction.disabled, false)
  assert.equal(vm.instances.quotaWindows({ Name: 'Codex3', Home: 'D:/codex3' }).length, 1)

  window.receiveWorkspace({
    ...basePacket,
    Chats: [failedChat],
    Health: { Codex3: { Login: '已登录（ChatGPT）', AuthMode: 'chatgpt' } },
  })
  await vue.nextTick()
  assert.equal(vm.diagnosisNotice, null)
})

test('Agent 管理中账号额度采用轻摘要行并支持一键直达用量中心账号额度页', async () => {
  const { vm, window } = panel()
  const futureReset = Date.now() + 2 * 3600_000
  window.receiveWorkspace({
    InstanceReady: true,
    Chats: [],
    State: { Projects: [{ ID: 'p', Name: 'Demo' }], Current: 'p' },
    AgyCurrent: 'user@example.com',
    AgyAccounts: [{ ID: 'user@example.com', Label: '工作号', SignedIn: true }],
    AgyCatalog: { Models: ['gemini-pro'] },
    Limits: [
      { Agent: 'Antigravity', Name: 'Gemini Models weekly', Remaining: 90, Reset: futureReset },
      { Agent: 'Antigravity', Name: 'Gemini Models 5h', Remaining: 80, Reset: futureReset },
      { Agent: 'Antigravity', Name: 'Claude and GPT models weekly', Remaining: 100, Reset: 0 },
      { Agent: 'Antigravity', Name: 'Claude and GPT models 5h', Remaining: 100, Reset: 0 },
    ],
  })
  vm.openAgentHub()
  await vm.chooseProvider('Antigravity')

  const html = await renderPanel(vm)
  assert.match(html, /class="agyQuotaSection accountQuotaRow"[\s\S]*?剩余额度[\s\S]*?accountQuotaList[\s\S]*?Claude and GPT models weekly[\s\S]*?100%[\s\S]*?查看详情/)
  assert.doesNotMatch(html, /class="accountWindows"|class="quotaBar"/)

  await vm.openUsageQuotaFromHub()
  assert.equal(vm.agentHubOpen, false)
  assert.equal(vm.dashboard, true)
  assert.equal(vm.usageTab, '账号额度')

  const accountsCSS = readFileSync(require.resolve('./styles/accounts.css'), 'utf8')
  assert.match(accountsCSS, /\.accountQuotaRow\s*\{[^}]*display:\s*flex/)
  assert.match(accountsCSS, /\.accountQuotaItem\s+strong\s*\{[^}]*white-space:\s*nowrap/)
  assert.doesNotMatch(accountsCSS, /\.accountWindows\b|\.quotaWindow\b/)
})

test('关闭当前项目最后的草稿不会选中首个项目的草稿', () => {
  const { vm, window } = panel()
  const packet = { Chats: [], State: { Projects: [{ID:'first'}, {ID:'orvix'}] } }
  window.receiveWorkspace(packet)
  vm.create('first')
  const first = vm.current
  vm.draft.text = '保留首个项目的输入'
  vm.create('orvix')
  const last = vm.active
  vm.openSessionContextMenu({clientX:20,clientY:20},last)
  vm.ctxMenu.items.find(i=>i.label==='关闭草稿').run()
  window.receiveWorkspace(packet)
  assert.equal(vm.project.ID, 'orvix')
  assert.equal(vm.current, 0)
  assert.equal(vm.visible('orvix').length, 0)
  assert.equal(vm.projectExpanded('orvix'),false)
  assert.equal(vm.projectExpanded('first'),true)
  assert.equal(vm.drafts[last.ID], undefined)
  assert.equal(vm.drafts[first].text, '保留首个项目的输入')
  vm.paletteKey({key:'n',ctrlKey:true,preventDefault(){}})
  assert.equal(vm.active.Project,'orvix')
  assert.equal(vm.visible('orvix').length,1)
  assert.equal(vm.projectExpanded('orvix'),true)
  vm.query='没有匹配项'
  assert.equal(vm.projectExpanded('orvix'),false)
  vm.query=''
  assert.equal(vm.projectExpanded('orvix'),true)
})

test('删除或归档当前项目的最后一个会话时收起空项目并保留选中状态', async () => {
  const { vm, window } = panel()
  const projects = [
    { ID: 'ruoyi_egg_vue', Name: 'ruoyi_egg_vue' },
    { ID: 'egg_ruoyi_api', Name: 'egg_ruoyi_api' },
    { ID: 'orvix', Name: 'Orvix' },
  ]
  const chat = (id, project, title, status = '已完成') => ({
    ID: id,
    Project: project,
    Title: title,
    Status: status,
    Lead: 'Codex',
    Messages: [{ User: true, Body: title }],
  })
  const pushAll = (Chats, Projects = projects, Selected = vm.current) =>
    window.receiveWorkspace({ Chats, Selected, State: { Projects } })

  // 1. 删除最后一个会话后选中原项目，保留终端输出。
  pushAll([chat(301, 'orvix', '唯一会话')])
  vm.create('ruoyi_egg_vue')
  const firstDraftID = vm.current
  vm.select(vm.saved.find(s => s.ID === 301))
  await vue.nextTick()
  vm.shellText = 'orvix shell output'
  assert.equal(vm.project.ID, 'orvix')

  pushAll([])
  assert.equal(vm.project?.ID, 'orvix')
  assert.equal(vm.active, undefined)
  assert.notEqual(vm.current, firstDraftID)
  assert.equal(vm.projectExpanded('orvix'), false)
  assert.equal(vm.shellText, 'orvix shell output')

  // 2. Orvix 存在多条会话时，删除中间会话优先留在 Orvix 并选中原邻近会话，不跳回首个项目。
  const list = [chat(101, 'ruoyi_egg_vue', '项目一会话'), chat(301, 'orvix', '第一条'), chat(302, 'orvix', '第二条'), chat(303, 'orvix', '第三条')]
  pushAll(list)
  vm.select(vm.saved.find(s => s.ID === 302))
  pushAll([list[0], list[1], list[3]])
  assert.equal(vm.project?.ID, 'orvix')
  assert.equal(vm.current, 303)

  // 3. 归档最后一个活动会话后同样收起项目。
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一会话'), chat(304, 'orvix', '待归档')])
  vm.select(vm.saved.find(s => s.ID === 304))
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一会话'), chat(304, 'orvix', '待归档', '已归档')])
  assert.equal(vm.project?.ID, 'orvix')
  assert.equal(vm.active, undefined)
  assert.equal(vm.projectExpanded('orvix'), false)

  // 4. 在服务总览页后台删除当前背景会话时，保留服务总览视图且背景会话仍停留在 Orvix。
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一会话'), chat(305, 'orvix', '后台会话')])
  vm.select(vm.saved.find(s => s.ID === 305))
  vm.servicesOpen = true
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一会话')])
  assert.equal(vm.servicesOpen, true)
  assert.equal(vm.project?.ID, 'orvix')

  // 5. 归档视图或存在搜索关键词时删除原项目最后一个匹配会话，不清空筛选也不误建活动草稿；同项目仍有归档时优先留在同项目。
  vm.servicesOpen = false
  vm.select(vm.saved.find(s => s.ID === 101))
  for (const d of vm.empty.slice()) vm.closeDraft(d)
  pushAll([
    chat(101, 'ruoyi_egg_vue', '项目一归档', '已归档'),
    chat(306, 'orvix', 'Orvix 归档一', '已归档'),
    chat(307, 'orvix', 'Orvix 归档二', '已归档'),
  ])
  vm.filter = '已归档'
  vm.select(vm.saved.find(s => s.ID === 306))
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一归档', '已归档'), chat(307, 'orvix', 'Orvix 归档二', '已归档')])
  assert.equal(vm.filter, '已归档')
  assert.equal(vm.current, 307)
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一归档', '已归档')])
  assert.equal(vm.filter, '已归档')
  assert.equal(vm.current, 101)
  assert.equal(vm.empty.some(s => s.Project === 'orvix'), false)

  vm.filter = '全部'
  pushAll([chat(102, 'ruoyi_egg_vue', '匹配项'), chat(309, 'orvix', '匹配项')])
  vm.select(vm.saved.find(s => s.ID === 309))
  vm.query = '匹配项'
  pushAll([chat(102, 'ruoyi_egg_vue', '匹配项')])
  assert.equal(vm.query, '匹配项')
  assert.equal(vm.current, 102)
  assert.equal(vm.empty.some(s => s.Project === 'orvix'), false)
  vm.query = ''

  // 6. 移除 Orvix 项目本身时不再为已删除项目重建草稿。
  vm.create('orvix')
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一会话')], projects.slice(0, 2))
  assert.equal(vm.project?.ID, 'ruoyi_egg_vue')
  assert.equal(vm.empty.some(s => s.Project === 'orvix'), false)

  // 7. 关闭其他项目的空白草稿不切走当前项目，非空草稿会切过去确认；关闭当前项目草稿优先留在同项目，关闭唯一草稿时不自动重生。
  pushAll([chat(308, 'orvix', 'Orvix 会话')], projects)
  vm.select(vm.saved.find(s => s.ID === 308))
  for (const d of vm.empty.slice()) vm.closeDraft(d)
  vm.create('ruoyi_egg_vue')
  const otherEmptyDraft = vm.active
  vm.select(vm.saved.find(s => s.ID === 308))
  vm.openSessionContextMenu({ clientX: 20, clientY: 20 }, otherEmptyDraft)
  vm.ctxMenu.items.find(i => i.label === '关闭草稿').run()
  assert.equal(vm.current, 308)
  assert.equal(vm.empty.some(s => s.ID === otherEmptyDraft.ID), false)

  vm.create('ruoyi_egg_vue')
  const otherDirtyDraft = vm.active
  vm.draft.text = '未发送内容'
  vm.select(vm.saved.find(s => s.ID === 308))
  vm.openSessionContextMenu({ clientX: 20, clientY: 20 }, otherDirtyDraft)
  vm.ctxMenu.items.find(i => i.label === '关闭草稿').run()
  assert.equal(vm.current, otherDirtyDraft.ID)
  assert.equal(vm.deleting, otherDirtyDraft.ID)
  vm.closeDraft(otherDirtyDraft)
  assert.equal(vm.empty.some(s => s.ID === otherDirtyDraft.ID), false)
  assert.equal(vm.current, 308)

  vm.create('orvix')
  const orvixDraft = vm.active
  vm.closeDraft(orvixDraft)
  assert.equal(vm.current, 308)

  pushAll([], projects)
  vm.newSession('orvix')
  const soleDraft = vm.active
  assert.equal(soleDraft.Project, 'orvix')
  vm.closeDraft(soleDraft)
  assert.equal(vm.empty.some(s => s.ID === soleDraft.ID), false)
  assert.equal(vm.current, 0)

  // 8. 在归档视图删光归档后返回活动会话，仍优先回到原项目而不是跳回首个项目。
  pushAll([chat(101, 'ruoyi_egg_vue', '项目一会话'), chat(310, 'orvix', 'Orvix 归档', '已归档')], projects)
  vm.select(vm.saved.find(s => s.ID === 310))
  vm.filter = '已归档'
  vm.toggleArchive()
  assert.equal(vm.filter, '全部')
  assert.equal(vm.project?.ID, 'orvix')
})

test('仅原生桌面主壳标记激活无边框模式，窄状态栏与窄内置浏览器不出现孤立分隔点或截断', async () => {
  const mountInBrowser = (extraWindow = {}) => {
    const posted = []
    let dialogEl
    const doc = {
      visibilityState: 'visible',
      hidden: false,
      documentElement: {
        dataset: {},
        style: { setProperty() {}, removeProperty() {} },
      },
      addEventListener() {},
      removeEventListener() {},
      getElementById(id) {
        if (id !== 'confirmDialog') return null
        return dialogEl
      },
    }
    dialogEl = {
      open: false,
      onclose: null,
      returnValue: '',
      querySelector() { return { textContent: '', className: '' } },
      showModal() { this.open = true },
      close(val = 'cancel') { this.open = false; this.returnValue = val; this.onclose?.() },
    }
    const window = {
      document: doc,
      devicePixelRatio: 1,
      innerWidth: 1280,
      innerHeight: 800,
      setInterval() { return 1 },
      clearInterval() {},
      setTimeout() { return 1 },
      clearTimeout() {},
      requestAnimationFrame(fn) { fn(); return 1 },
      cancelAnimationFrame() {},
      matchMedia() { return { matches: false, addEventListener() {}, removeEventListener() {} } },
      addEventListener() {},
      removeEventListener() {},
      workbenchCommand: async () => {},
      chrome: { webview: { postMessage(msg) { posted.push(JSON.parse(msg)) } } },
      ...extraWindow,
    }
    let vm
    const runtime = { ...vue, createApp: ({ setup }) => ({ mount() { vm = vue.proxyRefs(setup()) } }) }
    moduleScript('./panel.ts').runInNewContext({
      window,
      document: doc,
      requestAnimationFrame(fn) { fn(); return 1 },
      cancelAnimationFrame() {},
      fetch: async () => ({ ok: true, status: 200, text: async () => '{}' }),
      module: { exports: {} },
      render() {},
      require(name) { assert.equal(name, 'vue'); return runtime },
    })
    return { vm, posted, dialogEl, window }
  }

  // 1. 内置浏览器或普通 WebView2 虽暴露 chrome.webview，但缺少 __orvixShell 标记时不得误入无边框模式。
  const embedded = mountInBrowser()
  assert.equal(embedded.vm.framed, false)
  assert.equal(embedded.posted.length, 0)
  embedded.vm.receiveBrowserState({
    open: true,
    activeTabId: 'tab-1',
    tabs: [{ id: 'tab-1', url: 'http://127.0.0.1:41937/', title: 'Orvix', loading: false, canGoBack: false, canGoForward: false }],
    agentBusy: false,
    pickerActive: false,
    consoleErrors: 0,
    networkErrors: 0,
  })
  await vue.nextTick()
  const embeddedHtml = await renderPanel(embedded.vm)
  assert.doesNotMatch(embeddedHtml, /class="windowButtons"/)
  assert.match(embeddedHtml, /class="browserWebFallback"/)

  // 2. 带有原生主壳标记时正常进入无边框模式，打开模态确认框期间自动暂隐原生内置浏览器子窗口。
  const host = mountInBrowser({ __orvixShell: true })
  assert.equal(host.vm.framed, true)
  assert.equal(host.posted[0]?.op, 'sync')
  host.vm.browserViewportEl = {
    getBoundingClientRect: () => ({ left: 740, top: 84, right: 1280, bottom: 774, width: 540, height: 690 }),
  }
  host.vm.receiveBrowserState({
    open: true,
    activeTabId: 'tab-1',
    tabs: [{ id: 'tab-1', url: 'http://127.0.0.1:5173/', title: 'Demo', loading: false, canGoBack: false, canGoForward: false }],
    agentBusy: false,
    pickerActive: false,
    consoleErrors: 0,
    networkErrors: 0,
  })
  await vue.nextTick()
  const shownLayout = host.posted.filter(m => m.op === 'browserLayout').at(-1)
  assert.equal(shownLayout?.visible, true)

  host.window.receiveWorkspace({
    State: { Projects: [{ ID: 'p1', Name: 'Demo' }], Select: 'p1' },
    Selected: 11,
    Chats: [{
      ID: 11, Project: 'p1', Title: '压缩测试', Status: '已完成', Lead: 'Codex', Native: true,
      Stats: [{ Agent: 'Codex', Model: 'gpt-5', Stage: 'run', At: Date.now(), ContextSize: 100000, ContextUsed: 42000 }],
      Messages: [
        { User: true, Body: 'hi', Context: true },
        { User: false, Label: 'Codex', Body: 'ok', Context: true },
      ],
    }],
    Models: [], Notice: '', ModelError: '',
  })
  await vue.nextTick()
  assert.equal(host.vm.canCompact(host.vm.active), true)
  const confirmPromise = host.vm.confirmCompact(host.vm.active)
  await vue.nextTick()
  await vue.nextTick()
  assert.equal(host.dialogEl.open, true)
  assert.equal(host.posted.filter(m => m.op === 'browserLayout').at(-1)?.visible, false)
  host.dialogEl.close('cancel')
  await confirmPromise
  await vue.nextTick()
  await vue.nextTick()
  assert.equal(host.posted.filter(m => m.op === 'browserLayout').at(-1)?.visible, true)

  // 3. 窄状态栏隐藏“本会话”时同步隐藏前置分隔点，窄内置浏览器与顶栏具备防截断规则。
  const chatToolsCSS = readFileSync(require.resolve('./styles/chat-tools.css'), 'utf8')
  const browserCSS = readFileSync(require.resolve('./styles/browser.css'), 'utf8')
  const layoutCSS = readFileSync(require.resolve('./styles/layout.css'), 'utf8')
  assert.match(chatToolsCSS, /\.usageSession \+ \.usageToday::before\s*\{\s*display:\s*none;\s*\}/)
  assert.match(chatToolsCSS, /\.statusBarLeft\s*\{[^}]*overflow:\s*hidden;/)
  assert.match(browserCSS, /container:\s*browserPane\s*\/\s*inline-size;/)
  assert.match(browserCSS, /@container browserPane \(max-width:\s*390px\)/)
  assert.match(layoutCSS, /@container workspaceStage \(max-width:\s*480px\)/)
})


test('原生桌面壳失焦后收到聚焦、点击或按键应立即恢复激活态并同步宿主', () => {
  const listeners = new Map()
  const posted = []
  const classSet = new Set()
  const doc = {
    ...mockDialog(() => true),
    visibilityState: 'visible',
    hidden: false,
    documentElement: {
      dataset: {},
      style: { setProperty() {}, removeProperty() {} },
      classList: {
        toggle(name, force) {
          if (force) classSet.add(name)
          else classSet.delete(name)
        },
      },
    },
    addEventListener() {},
    removeEventListener() {},
  }
  const win = {
    __orvixShell: true,
    document: doc,
    devicePixelRatio: 1,
    innerWidth: 1280,
    innerHeight: 800,
    setInterval() { return 1 },
    clearInterval() {},
    setTimeout() { return 1 },
    clearTimeout() {},
    requestAnimationFrame(fn) { fn(); return 1 },
    cancelAnimationFrame() {},
    matchMedia() { return { matches: false, addEventListener() {}, removeEventListener() {} } },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, [])
      listeners.get(type).push(fn)
    },
    removeEventListener() {},
    workbenchCommand: async () => {},
    chrome: { webview: { postMessage: raw => posted.push(JSON.parse(raw)) } },
  }
  const runtime = { ...vue, createApp: ({ setup }) => ({ mount() { vue.proxyRefs(setup()) } }) }
  moduleScript('./panel.ts').runInNewContext({
    window: win,
    document: doc,
    requestAnimationFrame(fn) { fn(); return 1 },
    cancelAnimationFrame() {},
    fetch: async () => ({ ok: true, status: 200, text: async () => '{}' }),
    module: { exports: {} },
    render() {},
    require(name) { assert.equal(name, 'vue'); return runtime },
  })
  const emit = (type, ev = { isComposing: false, key: 'a', preventDefault() {} }) => (listeners.get(type) || []).forEach(fn => fn(ev))

  // 模拟启动同步或弹出子窗口把窗口标记为失焦。
  win.receiveWindowActive(false)
  assert.equal(classSet.has('windowInactive'), true)

  // 窗口内收到点击、按键或聚焦时必须立刻解除失焦态，并回告宿主同步外框。
  emit('pointerdown')
  assert.equal(classSet.has('windowInactive'), false)
  assert.ok(posted.some(msg => msg.op === 'active'))

  win.receiveWindowActive(false)
  assert.equal(classSet.has('windowInactive'), true)
  emit('keydown')
  assert.equal(classSet.has('windowInactive'), false)

  win.receiveWindowActive(false)
  assert.equal(classSet.has('windowInactive'), true)
  emit('focus')
  assert.equal(classSet.has('windowInactive'), false)
})

test('工作树准备进度按发送编号匹配，失败后恢复草稿并可切回主目录',async()=>{
  const {vm,actions,window}=panel()
  vm.draft.text='测试工作树'
  vm.send(vm.active)
  const {ID,SendID}=actions.at(-1)
  const packet={Chats:[],State:{Projects:[{ID:'p',Name:'项目'}]},Models:[],Selected:0}
  window.receiveWorkspace({...packet,TreeSetup:{ID,Seq:SendID,Stage:'复制项目当前修改'}})
  assert.match(await renderPanel(vm),/取消准备/)
  window.receiveWorkspace({...packet,ProcessedSend:SendID,Notice:'复制项目当前修改失败'})
  assert.equal(vm.draft.text,'测试工作树')
  assert.match(await renderPanel(vm),/在主目录执行/)
  vm.send(vm.active,true)
  assert.equal(actions.at(-1).Request.DevelopmentMode,'fallback')
})

test('需求管理、分屏与标注弹窗的语义色、窗口拖动与无边框避让回归', async () => {
  const { vm, window } = panel(async () => ({
    ok: true,
    text: async () => JSON.stringify({ Version: 1, Items: [], Preferences: [] }),
  }))
  // 1. 分屏与主窗口顶栏空白区允许拖动桌面窗口，内部按钮仍被排除。
  vm.framed = true
  const mkTarget = (matches) => ({
    closest(sel) {
      return matches.some(m => sel.split(',').map(s => s.trim()).includes(m)) ? {} : null
    },
  })
  assert.equal(vm.frameTarget({ button: 0, target: mkTarget(['.deskPaneHead']) }), true)
  assert.equal(vm.frameTarget({ button: 0, target: mkTarget(['.deskPaneHead', 'button']) }), false)
  assert.equal(vm.frameTarget({ button: 0, target: mkTarget(['.mainTop']) }), true)

  // 2. 需求管理状态语义色映射。

  window.receiveWorkspace({
    Chats: [
      { ID: 10, Project: 'p', Title: '失败会话', Lead: 'Codex', Status: '已完成', SendID: 1, Verification: { Status: 'failed' } },
      { ID: 11, Project: 'p', Title: '冲突会话', Lead: 'Codex', Status: '已完成', SendID: 2, TreeIssue: '存在冲突' },
      { ID: 12, Project: 'p', Title: '进行中会话', Lead: 'Codex', Status: '进行中', SendID: 3 },
      { ID: 13, Project: 'p', Title: '待验收会话', Lead: 'Codex', Status: '已完成', SendID: 4 },
      { ID: 14, Project: 'p', Title: '已合并会话', Lead: 'Codex', Status: '已完成', SendID: 5, TreeApplied: true },
    ],
    State: { Projects: [{ ID: 'p', Name: 'Orvix' }] },
    Models: [],
    Selected: 10,
  })
  vm.workflow.project = 'p'
  assert.equal(vm.workflow.tone({ ID: 'a', Text: 't', State: '待执行', Session: 10, Exploration: 0 }), 'danger')
  assert.equal(vm.workflow.tone({ ID: 'b', Text: 't', State: '待执行', Session: 11, Exploration: 0 }), 'warn')
  assert.equal(vm.workflow.tone({ ID: 'c', Text: 't', State: '待执行', Session: 12, Exploration: 0 }), 'live')
  assert.equal(vm.workflow.tone({ ID: 'd', Text: 't', State: '待执行', Session: 13, Exploration: 0 }), 'brand')
  assert.equal(vm.workflow.tone({ ID: 'e', Text: 't', State: '待执行', Session: 14, Exploration: 0 }), 'done')
  assert.equal(vm.workflow.tone({ ID: 'f', Text: 't', State: '待处理', Session: 0, Exploration: 0 }), 'muted')
  assert.equal(vm.workflow.tone({ ID: 'g', Text: 't', State: '待执行', Session: 999, Exploration: 0 }), 'danger')

  // 3. 核对模板图标统一与 CSS 避让/缩放/浅色灯箱规则。
  const splitHTML = readFileSync(require.resolve('./desk_split.html'), 'utf8')
  const browserHTML = readFileSync(require.resolve('./browser_pane.html'), 'utf8')
  const workflowCSS = readFileSync(require.resolve('./styles/workflow.css'), 'utf8')
  const deskCSS = readFileSync(require.resolve('./styles/desk.css'), 'utf8')
  const workspaceCSS = readFileSync(require.resolve('./styles/workspace.css'), 'utf8')
  assert.match(splitHTML, /<header class="deskPaneHead">/)
  assert.doesNotMatch(splitHTML, />×</)
  assert.doesNotMatch(browserHTML, />✎</)
  assert.doesNotMatch(deskCSS, /font-size:\s*\d+px/)
  assert.match(deskCSS, /:not\(:has\(\.browserPane\)\):not\(:has\(\.fileDrawer\)\)\s+\.workspace:not\(\.dockRight\)\s+\.deskSides/)
  assert.match(workflowCSS, /:not\(:has\(\.browserPane\)\):not\(:has\(\.fileDrawer\)\)\s+\.workspace:not\(\.dockRight\)\s+\.planBoard\s+\.planHeader/)
  assert.match(workspaceCSS, /\.appShell:has\(\.lightboxVeil\)\s+\.windowButtons\s+button/)
})

test('宿主提示通过统一玻璃弹框排队展示并支持快捷跳转设置', async () => {
  const titleEl = { textContent: '' }
  const msgEl = { textContent: '' }
  const cancelBtn = { hidden: false, textContent: '取消' }
  const acceptBtn = { textContent: '确认', className: '', focused: false, focus() { this.focused = true } }
  const dialogEl = {
    open: false,
    onclose: null,
    returnValue: '',
    querySelector(sel) {
      if (sel === '#confirmTitle') return titleEl
      if (sel === '#confirmMessage') return msgEl
      if (sel === '#confirmCancel' || sel === 'button[value="cancel"]') return cancelBtn
      if (sel === '#confirmAccept') return acceptBtn
      return null
    },
    showModal() { this.open = true },
    close(val = 'cancel') { this.open = false; this.returnValue = val; this.onclose?.() },
  }
  const doc = {
    visibilityState: 'visible',
    hidden: false,
    documentElement: {
      dataset: {},
      style: { setProperty() {}, removeProperty() {} },
    },
    addEventListener() {},
    removeEventListener() {},
    getElementById(id) {
      return id === 'confirmDialog' ? dialogEl : null
    },
  }
  const window = {
    document: doc,
    devicePixelRatio: 1,
    innerWidth: 1280,
    innerHeight: 800,
    setInterval() { return 1 },
    clearInterval() {},
    setTimeout() { return 1 },
    clearTimeout() {},
    requestAnimationFrame(fn) { fn(); return 1 },
    cancelAnimationFrame() {},
    matchMedia() { return { matches: false, addEventListener() {}, removeEventListener() {} } },
    addEventListener() {},
    removeEventListener() {},
    workbenchCommand: async () => {},
  }
  let vm
  const runtime = { ...vue, createApp: ({ setup }) => ({ mount() { vm = vue.proxyRefs(setup()) } }) }
  moduleScript('./panel.ts').runInNewContext({
    window,
    document: doc,
    requestAnimationFrame(fn) { fn(); return 1 },
    cancelAnimationFrame() {},
    fetch: async (url) => {
      if (url === '/api/settings') {
        return {
          ok: true,
          status: 200,
          text: async () => JSON.stringify({
            settings: {
              general: { autostart: false, defaultOpener: '' },
              appearance: { theme: 'dark', fontSize: 14, density: 'comfortable', background: '' },
              shortcuts: { enabled: true, bindings: { snip: 'Ctrl+Alt+A', snipNew: 'Ctrl+Alt+S', settings: 'Ctrl+,' } },
              git: { defaultDevMode: 'direct', worktreeRoot: '' },
              terminal: { defaultShell: 'cmd', historyLimit: 50 },
              privacy: { logRetentionDays: 14 },
            },
            autostartSupported: true,
            shells: ['cmd'],
            openers: [],
          }),
        }
      }
      return { ok: true, status: 200, text: async () => '{}' }
    },
    module: { exports: {} },
    render() {},
    require(name) { assert.equal(name, 'vue'); return runtime },
  })

  // 连续收到两条宿主提示（包含重复项）时，先展示第一条，去重并排队第二条。
  window.receiveHostNotice({ title: '快捷键冲突', message: '截图快捷键 Ctrl+Alt+A 注册失败，请在全局设置中更换组合键', action: 'shortcuts' })
  window.receiveHostNotice({ title: '快捷键冲突', message: '截图快捷键 Ctrl+Alt+A 注册失败，请在全局设置中更换组合键', action: 'shortcuts' })
  window.receiveHostNotice({ title: '快捷键提示', message: 'Ctrl+Alt+D 已被占用，仍可从任务栏打开窗口' })

  assert.equal(dialogEl.open, true)
  assert.equal(titleEl.textContent, '快捷键冲突')
  assert.equal(cancelBtn.hidden, false)
  assert.equal(cancelBtn.textContent, '知道了')
  assert.equal(acceptBtn.textContent, '前往设置')

  // 点击“前往设置”应打开全局设置快捷键分页，并自动弹出排队中的第二条单按钮提示。
  dialogEl.close('accept')
  await new Promise(resolve => setImmediate(resolve))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(vm.globalSettingsOpen, true)
  assert.equal(vm.globalTab, 'shortcuts')
  assert.equal(dialogEl.open, true)
  assert.equal(titleEl.textContent, '快捷键提示')
  assert.equal(cancelBtn.hidden, true)
  assert.equal(acceptBtn.textContent, '知道了')
  assert.equal(acceptBtn.focused, true)

  dialogEl.close('accept')
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(dialogEl.open, false)

  // 确认模板、样式和 SSE 绑定都保留了取消按钮 ID、隐藏规则与 host-notice 监听。
  const panelHTML = readFileSync(require.resolve('./panel.html'), 'utf8')
  const chatTS = readFileSync(require.resolve('./chat.ts'), 'utf8')
  const glassCSS = readFileSync(require.resolve('./styles/glass.css'), 'utf8')
  assert.match(panelHTML, /id="confirmCancel"/)
  assert.match(glassCSS, /\.confirmDialog \.modalFoot button\[hidden\]\s*\{\s*display:\s*none;\s*\}/)
  assert.match(chatTS, /addEventListener\('host-notice'/)
})

test('手机控制支持侧边栏进入、自动识别网络、多项目勾选、一键开启二维码与重启恢复', async () => {
  const requests = []
  let remoteState = {
    enabled: false, paired: false, mode: 'lan', origin: '', port: 17836,
    project: '', projects: [], remember: false, fingerprint: '', code: '', invite: '',
  }
  const { vm, window } = panel(async (url, opts) => {
    if (url !== '/api/remote') return { ok: true, status: 200, text: async () => '{}' }
    const body = JSON.parse(opts.body)
    requests.push(body)
    if (body.action === 'discover') {
      return {
        ok: true, status: 200,
        text: async () => JSON.stringify({
          routes: [
            { mode: 'tailscale', origin: 'https://pc.tail.ts.net', label: 'Tailscale' },
            { mode: 'lan', origin: `https://192.168.1.10:${body.port}`, label: 'WLAN · 192.168.1.10' },
          ],
        }),
      }
    }
    if (body.action === 'services') {
      const list = body.project === 'p1'
        ? [{ id: 'web', name: '前端服务' }]
        : [{ id: 'api', name: '后端接口' }]
      return { ok: true, status: 200, text: async () => JSON.stringify(list) }
    }
    if (body.action === 'start') {
      remoteState = {
        enabled: true, paired: false, mode: body.mode, origin: body.origin, port: body.port,
        project: body.project, projects: body.projects, remember: body.remember,
        fingerprint: body.mode === 'lan' ? 'AA:BB:CC:DD:EE:FF' : '',
        grants: body.grants, code: '', invite: 'start-invite-token',
      }
      return { ok: true, status: 200, text: async () => JSON.stringify(remoteState) }
    }
    if (body.action === 'stop') {
      remoteState = { ...remoteState, enabled: false, paired: false, fingerprint: '', code: '', invite: '' }
      return { ok: true, status: 200, text: async () => JSON.stringify(remoteState) }
    }
    return { ok: true, status: 200, text: async () => JSON.stringify({ ...remoteState, invite: '' }) }
  })
  window.receiveWorkspace({
    Chats: [], ProcessedSend: 0,
    State: { Projects: [{ ID: 'p1', Name: '主项目' }, { ID: 'p2', Name: '副项目' }], Select: 'p1' },
    Models: [], Notice: '', ModelError: '', Selected: 0,
  })
  const flush = async () => { for (let i = 0; i < 8; i++) await new Promise(r => setImmediate(r)) }

  vm.openRemote()
  await flush()
  assert.equal(vm.workspaceView, 'remote')
  assert.equal(vm.remoteVisible, true)
  // 自动识别路线并默认勾选首选项目及对应服务列表。
  assert.equal(vm.remoteRoutes.length, 2)
  assert.equal(vm.remote.mode, 'tailscale')
  assert.equal(vm.remote.origin, 'https://pc.tail.ts.net')
  assert.deepEqual([...vm.remote.projects], ['p1'])
  assert.equal(vm.remote.project, 'p1')
  assert.equal(vm.remoteServices[0]?.id, 'web')

  // 勾选多项目并切换首选项目后，服务列表仅跟随首选项目刷新且首选始终在 projects 内。
  vm.toggleRemoteProject('p2')
  assert.deepEqual([...vm.remote.projects], ['p1', 'p2'])
  vm.remote.grants.services = ['web']
  vm.setPrimaryRemoteProject('p2')
  await flush()
  assert.equal(vm.remote.project, 'p2')
  assert.deepEqual([...vm.remote.projects], ['p2', 'p1'])
  assert.deepEqual([...vm.remote.grants.services], [])
  assert.equal(vm.remoteServices[0]?.id, 'api')

  // 切换到局域网路线、开启执行审批与记住设备，一键开启直接返回邀请二维码和指纹。
  vm.selectRemoteRoute(vm.remoteRoutes[1])
  vm.remote.grants.execute = true
  vm.remote.grants.approve = true
  vm.remote.remember = true
  await vm.remoteAction('start')
  const startReq = requests.find(r => r.action === 'start')
  assert.equal(startReq.mode, 'lan')
  assert.equal(startReq.origin, 'https://192.168.1.10:17836')
  assert.equal(startReq.project, 'p2')
  assert.deepEqual(startReq.projects, ['p2', 'p1'])
  assert.equal(startReq.remember, true)
  assert.equal(startReq.grants.approve, true)
  assert.equal(vm.remoteLink, 'https://192.168.1.10:17836/#invite=start-invite-token')
  assert.ok(vm.remoteQR.startsWith('data:image/'))
  assert.equal(vm.remote.fingerprint, 'AA:BB:CC:DD:EE:FF')

  const html = await renderPanel(vm)
  assert.match(html, /手机控制/)
  assert.match(html, /AA:BB:CC:DD:EE:FF/)
  assert.match(html, /授权最长 30 天/)

  // 离开再返回页面时保留 2 分钟内有效的二维码，不丢失状态。
  vm.workspaceView = 'chat'
  await flush()
  vm.openRemote()
  await flush()
  assert.equal(vm.remoteLink, 'https://192.168.1.10:17836/#invite=start-invite-token')

  // 关闭服务后重新发现，手动地址模式不被发现覆盖。
  await vm.remoteAction('stop')
  await flush()
  assert.equal(vm.remote.enabled, false)
  assert.equal(vm.remoteLink, '')
  vm.selectManualRoute()
  vm.onManualOriginInput('https://custom.example.com')
  await vm.discoverRoutes()
  assert.equal(vm.remote.mode, 'manual')
  assert.equal(vm.remote.origin, 'https://custom.example.com')

  // 从全局设置跳转手机控制。
  vm.workspaceView = 'chat'
  vm.openGlobalSettings('system')
  assert.match(await renderPanel(vm), /前往手机控制/)
  await vm.openRemoteFromSettings()
  assert.equal(vm.globalSettingsOpen, false)
  assert.equal(vm.workspaceView, 'remote')
})
