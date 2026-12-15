const assert = require('node:assert/strict')
const { test } = require('node:test')
const { readFileSync } = require('node:fs')
const { runInNewContext } = require('node:vm')
const { transformSync } = require('esbuild')
const vue = require('vue')

// 使用真实 Vue 响应式逻辑和模拟的窗口管道，避免启动外部模型。
function panel(fetch) {
  const actions = []
  const window = { workbenchCommand: async cmd => actions.push(cmd) }
  let vm
  const runtime = { ...vue, createApp: ({setup}) => ({mount() { vm = vue.proxyRefs(setup()) }}) }
  const formatModule = { exports: {} }
  const formatCode = transformSync(readFileSync(require.resolve('./format.ts'), 'utf8'), { loader: 'ts', format: 'cjs' }).code
  runInNewContext(formatCode, { exports: formatModule.exports, module: formatModule })
  const source = readFileSync(require.resolve('./panel.ts'), 'utf8')
  const { code } = transformSync(source, { loader: 'ts', format: 'cjs' })
  runInNewContext(code, {
    window, fetch,
    render() {},
    require(name) {
      if (name === './format') return formatModule.exports
      assert.equal(name, 'vue')
      return runtime
    },
  })
  const push = (Chats, ProcessedSend = 0) => window.receiveWorkspace({
    Chats, ProcessedSend, State:{Projects:[{ID:'p', Name:'项目'}], Select:''},
    Models:[], Notice:'', ModelError:'', Selected:0
  })
  push([])
  return {vm, actions, push, window}
}

test('反复打开用量中心只读取快照，刷新按钮单独请求额度', () => {
  const {vm, actions} = panel()
  actions.length = 0
  vm.showUsage(true)
  vm.showUsage(false)
  vm.showUsage(true)
  assert.deepEqual(actions.map(a => a.Action), ['usage', 'hideUsage', 'usage'])
  assert.equal(vm.checking, false)
  assert.match(readFileSync(require.resolve('./panel.html'), 'utf8'), /@click="command\('refreshUsage'\)"/)
})

test('旧快照不会确认下一轮消息，合并回执保留新草稿', () => {
  const {vm, actions, push} = panel()
  const a = {...vm.active, Messages:[{User:false, Body:'上轮回答'}]}
  push([a])
  vm.draft.text = '问题一'
  vm.send(vm.active)
  const first = actions.at(-1).SendID
  push([a], first - 1)
  assert.equal(vm.draft.text, '问题一')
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
  vm.selectedIDs=[b.ID]
  await vm.batch('archiveMany')
  assert.equal(actions.at(-1).Action,'archiveMany')
  assert.equal(actions.at(-1).IDs[0],b.ID)
})

test('三方自由组合、分开选模型、收藏置顶',()=>{
 const {vm,actions,window}=panel()
 window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p'}]},Stars:['Claude Code|haiku'],AgyModels:['demo'],Models:[{Model:'m'}]})
 vm.toggleHelper(vm.active,'Antigravity')
 vm.toggleHelper(vm.active,'Claude Code')
 assert.equal(vm.team.join('/'),'Codex/Antigravity/Claude Code')
 assert.equal(vm.choices('Claude Code')[0],'haiku')
 assert.equal(vm.favorite('Antigravity','haiku'),false)
 Object.assign(vm.draft,{text:'分析',model:'m',claude:'opus',agy:'demo',write:true})
 vm.send(vm.active)
 const q=actions.at(-1).Request
 assert.equal(q.Second,'Claude Code')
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

test('Diff 行号、整文件对照和单文件二次确认绑定',async()=>{
 const {vm,window,actions}=panel()
 const s={...vm.active,HasReview:true}
 const Review={Project:'p',Session:s.ID,Mode:'round',Files:[{Path:'src/a.ts',Kind:'M',Added:1,Removed:1,Counted:true}],Path:'src/a.ts',Token:'current-key',Patch:'@@ -4,2 +9,2 @@\n keep\n-old\n+new\n',Before:'old',After:'new'}
 const pushReview=r=>window.receiveWorkspace({Chats:[s],State:{Projects:[{ID:'p'}]},Review:r})
 pushReview(Review)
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
})

test('交接只复制有效消息到只读草稿，不覆盖原文或自动发送',()=>{
  const {vm,push,actions}=panel()
  const a={...vm.active,Native:true,Messages:[
    {User:true,Body:'目标',Context:true},
    {User:false,Body:'失败详情',Context:false},
    {User:false,Body:'保留结果',Context:true}
  ]}
  push([a])
  vm.draft.text='未发送'
  vm.draft.write=true
  vm.openContext(vm.active)
  assert.match(vm.transfer,/目标/)
  assert.match(vm.transfer,/保留结果/)
  assert.doesNotMatch(vm.transfer,/失败详情|未发送/)
  vm.destination='Claude Code'
  vm.transfer='审核后的内容'
  vm.transferDraft(vm.active)
  assert.equal(vm.active.Lead,'Claude Code')
  assert.equal(vm.draft.text,'审核后的内容')
  assert.equal(vm.draft.write,false)
  assert.equal(actions.filter(a=>a.Action==='send').length,0)
  vm.select(a)
  assert.equal(vm.draft.text,'未发送')
})

test('压缩只发送控制请求，切换模型不会提前发送',()=>{
  const {vm,push,actions}=panel()
  const a={...vm.active,Native:true,Messages:[]}
  push([a])
  vm.draft.text='私人草稿'
  vm.draft.model='m2'
  assert.equal(vm.modelChanged,true)
  vm.openContext(vm.active)
  vm.compact(vm.active)
  const cmd=actions.at(-1)
  assert.equal(cmd.Request.Compact,true)
  assert.equal(cmd.Request.Write,false)
  assert.equal(cmd.Request.Prompt,undefined)
  push([{...a,SendID:cmd.SendID}],cmd.SendID)
  assert.equal(vm.draft.text,'私人草稿')
})

test('切换模型重置写入和推理强度，项目失联清空交接预览',()=>{
  const {vm,push}=panel()
  const a={...vm.active,Native:true,Messages:[{User:true,Body:'内部记录',Context:true}]}
  push([a])
  Object.assign(vm.draft,{write:true,effort:'high'})
  vm.changeModel('Codex')
  assert.equal(vm.draft.write,false)
  assert.equal(vm.draft.effort,'')
  vm.openContext(vm.active)
  push([{...a,Detached:true,Project:''}])
  assert.equal(vm.contextOpen,false)
  assert.equal(vm.transfer,'')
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
 assert.equal(vm.draft.fast,false)
 assert.equal(vm.draft.image,'')
})

test('追加任务仅对本轮成功回执发送一次，不会继承写权限',()=>{
 const {vm,push,actions}=panel()
 const a={...vm.active,Status:'进行中',SendID:8}
 push([a])
 vm.draft.text='接着复核'
 vm.enqueueFollow(vm.active)
 vm.draft.text='之后的草稿'
 push([{...a,Status:'已完成'}])
 push([{...a,Status:'已完成'}])
 const sends=actions.filter(c=>c.Action==='send')
 assert.equal(sends.length,1)
 assert.equal(sends[0].Request.Write,false)
 assert.equal(sends[0].Request.Prompt,'接着复核')
 assert.equal(vm.draft.text,'之后的草稿')
})

test('失败、切走、超时、发送编号变化时暂停追加',()=>{
 for(const status of ['失败','超时','已停止','切走','编号变化']){
  const {vm,push,actions}=panel()
  const a={...vm.active,Status:'进行中',SendID:8}
  push([a])
  vm.draft.text='下一项'
  vm.enqueueFollow(vm.active)
  if(status==='切走')vm.create('p')
  push([{...a,Status:status==='切走'||status==='编号变化'?'已完成':status,SendID:status==='编号变化'?9:8}])
  assert.equal(actions.filter(c=>c.Action==='send').length,0)
  assert.equal(vm.follow[a.ID].paused,true)
 }
})

test('命令面板只读规划和引用 Diff 行不自动发送',()=>{
 const {vm,actions,window}=panel()
 vm.draft.write=true
 vm.togglePalette()
 vm.search='只读规划'
 vm.paletteKey({key:'Enter',preventDefault(){}})
 assert.equal(vm.draft.plan,true)
 assert.equal(vm.draft.write,false)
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

test('自定义右键菜单按项目、任务、全局场景生成动作，支持边角防溢出与 Esc 关闭', () => {
  const { vm, window, actions } = panel()
  window.innerWidth = 800
  window.innerHeight = 600
  const Tasks = {
    p: [{ ID: 'dev', Name: '启动前端', Service: true, Favorite: true, HasLog: true, Info: { pid: 123, ports: [5173], cpu: 1, memory: 20, seconds: 10 } }],
  }
  window.receiveDesktop({ Tasks })
  // 项目右键在右下角边缘应自动回弹不溢出视口。
  vm.openProjectContextMenu({ clientX: 790, clientY: 590 }, { ID: 'p', Name: '项目' })
  assert.equal(vm.ctxMenu.open, true)
  assert.ok(vm.ctxMenu.x <= 800 - 228)
  assert.ok(vm.ctxMenu.y <= 600 - 40)
  assert.ok(vm.ctxMenu.items.some(i => !i.divider && i.label === '停止 启动前端'))
  // 任务右键应包含端口打开与第二分栏对比。
  vm.openTaskContextMenu({ clientX: 120, clientY: 120 }, 'p', Tasks.p[0])
  const splitItem = vm.ctxMenu.items.find(i => !i.divider && i.label === '在第二分栏对比日志')
  assert.ok(splitItem)
  assert.ok(vm.ctxMenu.items.some(i => !i.divider && i.label === '在浏览器打开 :5173'))
  vm.runContextItem(splitItem)
  assert.equal(vm.ctxMenu.open, false)
  assert.equal(vm.logSplit, true)
  assert.equal(vm.secondTaskID, 'dev')
  // 全局右键应拦截原生浏览器菜单并允许 Esc 关闭。
  let prevented = false
  vm.openGlobalContextMenu({ clientX: 50, clientY: 50, preventDefault() { prevented = true } })
  assert.equal(prevented, true)
  assert.equal(vm.ctxMenu.open, true)
  vm.paletteKey({ key: 'Escape', preventDefault() {} })
  assert.equal(vm.ctxMenu.open, false)
  assert.ok(actions.length > 0)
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

test('原生窗口状态回调同步最大化标志并清理旧轮询依赖', () => {
  const { vm, window } = panel()
  assert.equal(vm.framed, false)
  assert.equal(vm.maximized, false)
  assert.equal(typeof window.receiveWindowState, 'function')
  window.receiveWindowState(true)
  assert.equal(vm.maximized, true)
  window.receiveWindowState(false)
  assert.equal(vm.maximized, false)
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
  assert.equal(vm.formatEffortShort('medium'), 'Med')
  for (const name of ['Codex', 'Claude Code', 'Antigravity']) {
    assert.match(vm.agentIconSvg(name), /^<svg viewBox="0 0 24 24"/)
    assert.ok(vm.agentMeta(name).vendor)
  }
  // 切换主 Agent 卡片时重置协作者与草稿强度
  vm.selectLead(vm.active, 'Claude Code')
  assert.equal(vm.active.Lead, 'Claude Code')
})

test('恢复草稿只恢复文字，不继承权限、Fast 或计划，也不调用模型',()=>{
 const {vm,actions}=panel()
 const id=vm.current
 Object.assign(vm.draft,{write:true,plan:true,fast:true})
 vm.backupProject='p'
 vm.restoreBackup({ID:id,Text:'备份正文'})
 assert.equal(vm.draft.text,'备份正文')
 assert.equal(vm.draft.write,false)
 assert.equal(vm.draft.fast,false)
 assert.equal(vm.draft.plan,false)
 assert.equal(actions.filter(a=>a.Action==='send').length,0)
})

test('恢复草稿拒绝跨项目和覆盖未发送正文',()=>{
 const {vm}=panel()
 vm.draft.text='已有内容'
 vm.backupProject='p'
 vm.restoreBackup({ID:vm.current,Text:'覆盖'})
 assert.equal(vm.draft.text,'已有内容')
 vm.backupProject='q'
 const id=vm.current
 vm.restoreBackup({ID:999,Text:'跨项目'})
 assert.equal(vm.current,id)
 assert.equal(vm.draft.text,'已有内容')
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

test('任务中心优先列出审批且查看不会批准任务',()=>{
 const {vm,actions,push}=panel()
 const a={...vm.active,Status:'进行中'}
 push([a,{...a,ID:a.ID+1,Status:'待确认'}])
 assert.equal(vm.centerTasks[0].Status,'待确认')
 vm.gotoTask(vm.centerTasks[0])
 assert.equal(vm.active.Status,'待确认')
 assert.ok(!actions.some(a=>a.Action==='approve'||a.Action==='send'))
})

test('顶栏使用每日累计，不重复累加最后一次调用',()=>{
 const {vm,push}=panel()
 const Today={Start:new Date().setHours(0,0,0,0),Calls:300,Known:295,Tokens:42000,HasUSD:false}
 push([{...vm.active,Today,Stats:[{At:Date.now(),Tokens:{totalTokens:12}}]}])
 assert.equal(vm.topUsage.tokens,42000)
 assert.equal(vm.topUsage.calls,300)
 assert.match(vm.topUsage.title,/295\/300/)
})

test('多条追加逐个等待对应回执，失败时暂停剩余任务',()=>{
 const {vm,push,actions}=panel()
 const a={...vm.active,Status:'进行中',SendID:8}
 push([a])
 for(const text of ['一','二','三','四']){vm.draft.text=text;vm.enqueueFollow(vm.active)}
 assert.equal(vm.draft.text,'四')
 push([{...a,Status:'已完成'}],8)
 const first=actions.at(-1).SendID
 push([{...a,Status:'已完成'}],8)
 push([{...a,SendID:first,Status:'已完成'}],first)
 const second=actions.at(-1).SendID
 push([{...a,SendID:second,Status:'失败'}],second)
 assert.deepEqual(actions.filter(a=>a.Action==='send').map(a=>a.Request.Prompt),['一','二'])
 assert.equal(vm.follow[a.ID].paused,true)
 assert.equal(vm.draft.text,'四')
})

test('编译后的共享输入框、历史消息与任务中心均可渲染',async()=>{
 const {vm,push}=panel()
 const template=readFileSync('panel.html','utf8').replaceAll('<!-- shared-composer -->',()=>readFileSync('composer.html','utf8'))
 const compiled=require('@vue/compiler-dom').compile(template,{mode:'module',hoistStatic:true}).code
 const {code}=transformSync(compiled,{loader:'ts',format:'cjs'})
 const mod={exports:{}}
 runInNewContext(code,{module:mod,exports:mod.exports,require:()=>vue})
 const render=()=>require('vue/server-renderer').renderToString(vue.createSSRApp({setup:()=>vm,render:mod.exports.render}))
 assert.match(await render(),/消息输入框/)
 push([{...vm.active,Messages:[{Body:'用户',User:true,Label:'提问'},{Body:'收到',Label:'Codex'}]}])
 assert.match(await render(),/编辑重发/)
 vm.center=true
 assert.match(await render(),/Windows 托盘提醒/)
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
