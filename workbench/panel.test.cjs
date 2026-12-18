const { mockDialog } = require('./dialog.fixture.cjs')
const assert = require('node:assert/strict')
const { test } = require('node:test')
const { readFileSync } = require('node:fs')
const { runInNewContext } = require('node:vm')
const { transformSync } = require('esbuild')
const vue = require('vue')

// 使用真实 Vue 响应式逻辑和模拟的窗口管道，避免启动外部模型。
function panel(fetch) {
  const actions = []
  const window = { document: mockDialog(text => window.confirm(text)), workbenchCommand: async cmd => actions.push(cmd) }
  let vm
  const runtime = { ...vue, createApp: ({setup}) => ({mount() { vm = vue.proxyRefs(setup()) }}) }
  const code = require('esbuild').buildSync({
    entryPoints: [require.resolve('./panel.ts')], bundle: true, external: ['vue'], format: 'cjs', write: false,
  }).outputFiles[0].text
  const sandbox = {
    window, fetch, module: { exports: {} },
    render() {},
    require(name) {
      assert.equal(name, 'vue')
      return runtime
    },
  }
  runInNewContext(code, sandbox)
  const push = (Chats, ProcessedSend = 0) => window.receiveWorkspace({
    Chats, ProcessedSend, State:{Projects:[{ID:'p', Name:'项目'}], Select:''},
    Models:[], Notice:'', ModelError:'', Selected:0
  })
  push([])
  return {vm, actions, push, window, sandbox}
}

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

test('Codex 测试失败在折叠回复、侧栏、任务中心和暂停队列中可见', async () => {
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
  vm.taskCenterTab='failed'
  assert.equal(vm.filteredTaskCards[0]?.statusLabel,'测试失败')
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
  assert.equal(vm.filteredTaskCards.length,0)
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
  assert.match(html,/更多操作 · 项目/)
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
  assert.equal(actions.at(-1).ID,chat.ID)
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
  assert.equal(count(), 2)
  push([{...s}])
  await vue.nextTick()
  assert.equal(count(), 2)
  vm.create('p')
  vm.checking = true
  await vue.nextTick()
  assert.equal(count(), 2)
})

test('反复打开用量中心只读取快照，进入账号额度自动刷新', async () => {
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
  vm.usageTab = '概览'
  await vue.nextTick()
  vm.usageTab = '账号额度'
  await vue.nextTick()
  assert.equal(actions.filter(a => a.Action === 'refreshUsage').length, 2)
  assert.match(readFileSync(require.resolve('./panel.html'), 'utf8'), /@click="command\('refreshUsage'\)"/)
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
  assert.match(await renderPanel(vm), /class="userText">\/首条</)
  const SendID = actions.at(-1).SendID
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
 assert.equal(vm.draft.fast,false)
 assert.equal(vm.draft.image,'')
})

test('输入框主按钮按轮次切换，停止保留草稿且双击不误停', () => {
  const {vm, push, actions} = panel()
  assert.equal(vm.composerAction.kind, 'send')
  assert.equal(vm.composerAction.disabled, true)
  const a = {...vm.active, Status:'进行中', SendID:8}
  push([a])
  assert.equal(vm.composerAction.kind, 'stop')
  const count = actions.length
  vm.runComposerAction({detail:2})
  assert.equal(actions.length, count)
  vm.runComposerAction({})
  assert.equal(actions.at(-1).Action, 'stop')
  vm.draft.text = '保留草稿'
  assert.equal(vm.composerAction.kind, 'append')
  vm.runComposerAction({shiftKey:true})
  assert.equal(actions.at(-1).SendID, 8)
  assert.equal(vm.draft.text, '保留草稿')
  vm.runComposerAction({})
  assert.equal(actions.at(-1).Action, 'enqueueFollow')
  push([{...a,Progress:'正在停止'}])
  assert.equal(vm.composerAction.disabled, true)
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
    assert.equal(vm.followHint,'Enter 排队 · Ctrl + Enter 立即补充')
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
  assert.match(html,/工作了 00:10.*进度1.*a\.txt.*第一段.*继续工作了 00:15.*进度16.*b\.txt.*第二段.*进度30/s)
  assert.equal(vm.timeline.started,start+25000)
  push([{...vm.active,Status:'已完成',Activities:[],Messages:[...Messages,{At:start+45000,Label:'Codex',Body:'结束'}]}])
  assert.match(await renderPanel(vm),/继续工作了 00:20/)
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
    vm.runComposerAction({})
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
    assert.match(html,/开始.*>工作了 00:10.*第一次.*>继续工作了 00:20.*第二次.*>继续工作了 00:33/s)
  }
})

test('点击立即引导，确认前保留草稿，失败后可改为排队', async () => {
  const {vm, push, actions} = panel()
  const a = {...vm.active, Status:'进行中', SendID:8, CanSteer:true}
  push([a])
  // 等待切换会话触发的额度刷新，避免把它当成点击后的引导命令。
  await vue.nextTick()
  vm.chooseMode('auto')
  vm.draft.text='调整方向'
  await vm.runComposerAction({})
  assert.match(vm.followHint,/正在发送给当前任务/)
  const cmd = actions.at(-1)
  assert.equal(cmd.Action,'steer')
  assert.equal(cmd.SendID,8)
  assert.equal(vm.draft.text,'调整方向')
  push([{...a,SteerID:cmd.FollowID,SteerError:'未确认'}])
  assert.equal(vm.draft.text,'调整方向')
  await vm.runComposerAction({altKey:true})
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
  vm.openContext(vm.active)
  vm.compact(vm.active)
  const cmd=actions.at(-1)
  assert.equal(cmd.Request.Compact,true)
  assert.equal(cmd.Request.Write,false)
  assert.equal(cmd.Request.Prompt,undefined)
  assert.equal(vm.selectedPermission.id,'accept-edits')
  assert.equal(vm.draft.text,'保留我的草稿')
})

test('Antigravity 新会话跟随当前账号偏好，切号不发送原会话草稿',async()=>{
  const {vm,window,actions}=panel()
  const account={ID:'a',Label:'工作',Model:'gemini',Effort:'high'}
  const packet={Chats:[],State:{Projects:[{ID:'p'}]},AgyAccounts:[account],AgyCurrent:'a',
    AgyCatalog:{Models:['gemini'],Efforts:{gemini:['high']},Auto:false,AcceptEdits:true}}
  window.receiveWorkspace(packet)
  vm.create('p','','',false,'Antigravity')
  assert.equal(vm.draft.agy,'gemini')
  assert.equal(vm.draft.ae,'high')
  assert.equal(vm.agyName,'工作')
  vm.openAgentHub()
  const hub=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
  assert.match(hub,/账号名称.*工作.*当前账号.*切换账号/s)
  assert.doesNotMatch(hub,/全部账号|模型偏好|hubNav|检查更新|官方终端登录|更多设置|CLI|<details|保存当前账号/)
  vm.agentHubOpen=false
  vm.agyName='工作2'
  await vm.saveAgyAccount()
  assert.equal(actions.at(-1).AgyAccount.Label,'工作2')
  const old={...vm.active,SendID:4,AgyProfile:'a',Native:true}
  window.receiveWorkspace({...packet,Chats:[old],AgyCurrent:'b'})
  vm.select(old)
  vm.draft.text='不能发给新账号'
  vm.send(vm.active)
  assert.match(vm.notice,/请切回.*工作/)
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
      vm.agentPopover=true
      const html=await renderPanel(vm)
      const badge=html.match(/class="permissionBadge full"[^]*?<\/span>/)?.[0] || ''
      assert.match(badge,/<svg[^>]+aria-hidden="true"[^]*?<\/svg>\s*完全访问/)
      const picker=html.match(/class="pickerPermissions"[^]*?<\/div>/)?.[0] || ''
      assert.match(picker,/<span>权限<\/span>.*完全访问/s)
      assert.doesNotMatch(picker,/disabled/)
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
  vm.draft.text = '编译'
  assert.match(vm.composerAction.title, /完全访问/)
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

test('侧栏隐藏今日用量和趋势，保留账号额度和运行数',async()=>{
  const {vm,window}=panel()
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},Selected:1,Chats:[{...vm.active,ID:1,Lead:'Codex',Project:'p',Status:'进行中'}],
    WeekTokens:[0,100,0,0,0,4000,2000],Limits:[
      {Agent:'Codex',Name:'每周',Remaining:80},{Agent:'Codex',Name:'5 小时',Remaining:1}
    ]})
  vm.current=1
  assert.equal(vm.topUsage.tokens,2000)
  assert.equal(vm.runningAgents,1)
  assert.equal(vm.agentUsage.quota.remaining,1)
  assert.match(vm.agentUsage.quota.title,/每周 80%/)
  const html=await renderPanel(vm)
  assert.doesNotMatch(html.match(/class="sideFooter"[^]*?<\/aside>/)[0],/今日|sideTrend|weekBars/)
  assert.match(html,/sideQuota low/)
  assert.match(html,/sideRunning/)
  vm.active.RelayID='relay'
  assert.equal(vm.agentUsage.quota,null)
  vm.saved[0].Status='待确认'
  assert.equal(vm.runningAgents,0)
  assert.doesNotMatch(await renderPanel(vm),/sideRunning|sideQuota|sideUsage/)
})

test('输入框用量按主 Agent 和账号隔离，显示上下文、剩余额度与重置时间',async()=>{
  const {vm}=panel()
  vm.instances.profiles=['primary','second']
  vm.active.Profile='primary'
  vm.active.Stats=[
    {Agent:'Codex',ContextSize:100,ContextUsed:85},
    {Agent:'Claude Code',Tokens:{totalTokens:480}}
  ]
  vm.limits=[
    {Agent:'Codex',Name:'5 小时',Remaining:12,Reset:new Date(2030,5,1,14,30).getTime()},
    {Agent:'Antigravity',Name:'daily',Remaining:56,Reset:0}
  ]
  const html=await renderPanel(vm)
  assert.match(html,/composerUsage[^]*?ctxBarFill tier85[^]*?85%[^]*?余 12%[^]*?14:30 重置/)
  assert.equal(vm.agentUsage.windows.length,1)
  vm.active.Profile='second'
  assert.equal(vm.agentUsage.windows.length,0)
  vm.profileLimits={second:[{Agent:'Codex',Name:'每周',Remaining:70,Reset:0}]}
  assert.equal(vm.agentUsage.windows[0].remaining,70)
  vm.active.Lead='Antigravity'
  assert.equal(vm.agentUsage.windows[0].remaining,56)
  assert.equal(vm.agentUsage.windows[0].time,'')
  vm.active.Lead='Claude Code'
  assert.equal(vm.contextMeter.size,0)
  assert.equal(vm.agentUsage.windows.length,0)
  const usage = (await renderPanel(vm)).split('class="usageDetails"')[1].split('</button>')[0]
  assert.match(usage.replace(/<[^>]*>/g,''),/本会话 480\s*· 今日 /)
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

test('任务中心优先列出审批且查看不会批准任务',()=>{
 const {vm,actions,push}=panel()
 const a={...vm.active,Status:'进行中'}
 push([a,{...a,ID:a.ID+1,Status:'待确认'}])
 assert.equal(vm.filteredTaskCards[0].statusKey,'approval')
 vm.jumpToTaskSession(vm.filteredTaskCards[0].id)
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

test('编译后的共享输入框、历史消息与任务中心均可渲染',async()=>{
 const {vm,push}=panel()
 const template = require('./template.cjs')()
 const compiled=require('@vue/compiler-dom').compile(template,{mode:'module',hoistStatic:true}).code
 const {code}=transformSync(compiled,{loader:'ts',format:'cjs'})
 const mod={exports:{}}
 runInNewContext(code,{module:mod,exports:mod.exports,require:()=>vue})
 const render=()=>require('vue/server-renderer').renderToString(vue.createSSRApp({setup:()=>vm,render:mod.exports.render}))
 assert.match(await render(),/消息输入框/)
 push([{...vm.active,Messages:[{Body:'用户',User:true,Label:'提问'},{Body:'收到',Label:'Codex'}]}])
 assert.match(await render(),/编辑重发/)
 vm.center=true
 const centerHTML = await render()
 assert.match(centerHTML,/任务与通知中心/)
 assert.doesNotMatch(centerHTML,/Windows 托盘提醒/)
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
  assert.match(html,/class="fontPreview"[\s\S]*?<code>const id/)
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
  assert.equal(vm.settingsCategories.length,12)
  assert.equal(Object.keys(vm.globalSettings).length,12)
  vm.openGlobalSettings('appearance')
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
  await vm.runComposerAction({})
  const cmd=actions.at(-1)
  assert.equal(cmd.Action,'steer')
  assert.equal(cmd.Request.UploadedFiles[0].Text,'正文')
  push([{...a,SteerID:cmd.FollowID,SteerError:'失败'}])
  assert.equal(vm.draft.files.length,2)
  await vm.runComposerAction({altKey:true})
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

// 验证靠右打开菜单时保留边距，并将选中的推理强度滚入视野。
test('模型菜单根据实际宽度定位并显示当前强度',async()=>{
  const {vm,window}=panel()
  window.innerWidth=800
  window.innerHeight=600
  vm.pickerTrigger={getBoundingClientRect:()=>({left:720,top:500,bottom:528})}
  let visible=false
  vm.pickerRoot={offsetWidth:480,querySelector:selector=>selector==='.pickerEffort [aria-pressed=true]'?{
    scrollIntoView:()=>{visible=true}
  }:null}
  vm.toggleAgentPopover()
  await new Promise(resolve=>setImmediate(resolve))
  assert.equal(vm.pickerStyle.left,'312px')
  assert.equal(visible,true)
})

test('模型菜单跨提供商搜索，浏览不修改主 Agent，确认后切换',async()=>{
  const {vm}=panel()
  vm.toggleAgentPopover()
  vm.browseModels('Claude Code')
  assert.equal(vm.active.Lead,'Codex')
  vm.pickerQuery='sonnet'
  assert.equal(vm.pickerRows[0].agent,'Claude Code')
  const html=await renderPanel(vm)
  assert.match(html,/pickerEffort/)
  assert.doesNotMatch(html,/class="pickerRail"/)
  vm.pickModel('Claude Code','sonnet')
  assert.equal(vm.active.Lead,'Claude Code')
  assert.equal(vm.draft.claude,'sonnet')
  assert.equal(vm.agentPopover,true)
  vm.pickEffort('high')
  assert.equal(vm.draft.ce,'high')
  assert.equal(vm.agentPopover,false)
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
})

test('选完模型后点击输入框收起菜单并保留选择',()=>{
  const {vm}=panel()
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

test('模型搜索支持方向键、回车选择和 Esc 收起',async()=>{
  const {vm}=panel()
  let focused,clicked=false
  const option={focus(){focused=option},click(){clicked=true},classList:{contains(){return false}}}
  const input={tagName:'INPUT',focus(){focused=input}}
  const box={closest(){return box},querySelectorAll(){return [option]},querySelector(s){return s==='input'?input:option}}
  const event={currentTarget:box,target:input,preventDefault(){}}
  await vue.nextTick()
  vm.pickerInput=input
  vm.toggleAgentPopover()
  await vue.nextTick()
  assert.equal(focused,input)
  vm.pickerQuery='gpt54'
  const key=k=>vm.modelKeysDown({...event,key:k,target:focused})
  key('ArrowDown')
  assert.equal(focused,option)
  key('ArrowUp')
  assert.equal(focused,input)
  key('Enter')
  assert.ok(clicked)
  key('Escape')
  assert.equal(vm.agentPopover,false)
  vm.toggleAgentPopover()
  assert.equal(vm.pickerQuery,'')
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

test('上下文阈值按原始占比判断，压缩节省和规则展示独立于用量',async()=>{
  const {vm,push}=panel()
  push([{...vm.active,Stats:[{ContextSize:1000,ContextUsed:699}],Compactions:[{At:1,Before:99,After:44,Saved:55}]}])
  vm.openContext(vm.active)
  assert.equal(vm.contextMeter.warning,'')
  for(const [used,label] of [[700,'关注'],[850,'建议压缩'],[950,'临近上限']]){
    vm.lastCall.ContextUsed=used
    assert.equal(vm.contextMeter.warning,label)
  }
  vm.globalSettings.context.warn95=96
  assert.equal(vm.contextMeter.tier,'tier85')
  assert.equal(vm.contextMeter.remaining,50)
  assert.equal(vm.compactSaved,55)
  vm.rules=[{name:'AGENTS.md',path:'AGENTS.md',nativeCLI:['Codex']}]
  const html=await renderPanel(vm)
  assert.match(html,/AGENTS.md/)
  assert.match(html,/99 → 44/)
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

// 用生产模板展开和编译路径验证所有覆盖层。
async function renderPanel(vm){
  const template=require('./template.cjs')()
  const compiled=require('@vue/compiler-dom').compile(template,{mode:'module',hoistStatic:true}).code
  const {code}=transformSync(compiled,{loader:'ts',format:'cjs'})
  const mod={exports:{}}
  runInNewContext(code,{module:mod,exports:mod.exports,require:()=>vue})
  return require('vue/server-renderer').renderToString(vue.createSSRApp({setup:()=>vm,render:mod.exports.render}))
}

test('设置搜索仅展示匹配项，筛选非默认后可单页撤销且保留模型偏好',async()=>{
  const {vm}=panel()
  vm.globalSettings.shortcuts.bindings=Object.fromEntries(Object.entries(vm.globalSettings.shortcuts.bindings).reverse())
  vm.globalSettings.agent.defaultModels.Codex='existing'
  vm.openGlobalSettings()
  vm.settingsQuery='终端 字号'
  assert.equal(vm.globalTab,'terminal')
  const html=await renderPanel(vm)
  assert.match(html,/终端字号/)
  assert.doesNotMatch(html,/命令历史保留条数/)
  vm.globalDraft.terminal.fontSize=15
  vm.globalDraft.appearance.theme='dark'
  vm.settingsQuery=''
  vm.modifiedOnly=true
  assert.deepEqual(Array.from(vm.settingsCategories,t=>t.key),['appearance','terminal'])
  vm.restoreSettings(false,true)
  assert.equal(vm.globalDraft.terminal.fontSize,12)
  assert.equal(vm.globalDraft.appearance.theme,'dark')
  vm.resetGlobalSettingsToDefault()
  assert.equal(vm.globalDraft.agent.defaultModels.Codex,'existing')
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
  assert.equal(vm.globalTab,'privacy')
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
  assert.doesNotMatch(await renderPanel(vm), /窗口行为|最小化到任务栏/)
  vm.globalDraft.general.startView = 'services'
  vm.settingsQuery = 'shell 字号'
  assert.equal(vm.globalTab, 'terminal')
  assert.equal(vm.settingsCategories.length, 1)
  vm.settingsQuery = '不存在的分类'
  assert.match(await renderPanel(vm), /没有匹配的设置分类/)
  vm.settingsQuery = ''
  assert.equal(vm.settingsCategories.length, 12)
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
  assert.match(html,/恢复默认快捷键/)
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
  const code=require('esbuild').buildSync({
    entryPoints:[require.resolve(entry)],bundle:true,external:['vue'],format:'cjs',write:false,
  }).outputFiles[0].text
  runInNewContext(code,{window,module:mod,exports:mod.exports,require:()=>vue})
  return mod.exports
}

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

test('规则读取按项目编码，旧请求晚到时不覆盖新项目，关闭检测不发请求',async()=>{
  const {createUsage}=loadModule('./usage.ts')
  const globalSettings=vue.ref(loadModule('./settings.ts').defaultGlobalSettings())
  const pending=new Map()
  const usage=createUsage({},{
    apiRequest:path=>new Promise(resolve=>pending.set(path,resolve)),
  },{globalSettings})
  const first=usage.loadRules('project A')
  const second=usage.loadRules('project B')
  pending.get('/api/projects/project%20B/rules')([{name:'CLAUDE.md'}])
  await second
  pending.get('/api/projects/project%20A/rules')([{name:'AGENTS.md'}])
  await first
  assert.equal(usage.rules.value[0].name,'CLAUDE.md')
  globalSettings.value.context.detectRuleFiles=false
  await usage.loadRules('project C')
  assert.equal(pending.size,2)
  assert.equal(usage.rules.value.length,0)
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
  assert.deepEqual(Array.from(vm.serviceOverview.filters,f=>[f.key,f.count]),[['all',3],['running',1],['favorite',1],['issue',2]])
  assert.equal(vm.serviceOverview.startable,0)
  assert.equal(vm.serviceOverview.cards.length,2)
  const html=await renderPanel(vm)
  assert.match(html,/配置命令/)
  assert.match(html,/停止 · 前端/)
  assert.match(html,/执行 · 构建/)
  assert.equal((html.match(/class="spcStar"/g)||[]).length,2)
  assert.match(html,/class="subtleBtn sm startFavorites" disabled/)
  vm.serviceFilter='issue'
  assert.deepEqual(ids(),['web','api'])
  assert.deepEqual(Array.from(vm.serviceOverview.cards[0].rows,r=>r.label),['运行中','失败'])
  vm.serviceQuery='  WEB   前端 :8888 '
  assert.deepEqual(ids(),['web'])
  vm.serviceQuery='8080'
  assert.deepEqual(ids(),['api'])
  assert.match(await renderPanel(vm),/显示 1\/3/)
  vm.serviceFilter='running'
  assert.deepEqual(ids(),[])
  assert.match(await renderPanel(vm),/没有匹配的项目或命令/)
  vm.resetServiceFilters()
  vm.serviceQuery='空项目'
  assert.deepEqual(Array.from(vm.serviceOverview.cards,c=>c.project.ID),['q'])
  vm.resetServiceFilters()
  assert.deepEqual(ids(),['web','api','build'])
})

test('服务总览按完整项目启动常用服务，隐藏目标与批量停止需确认且防止连点',async()=>{
  const {vm,window,actions}=panel()
  window.receiveWorkspace({Chats:[],State:{Projects:[{ID:'p',Name:'前端'},{ID:'q',Name:'后端'}]}})
  const Tasks={
    p:[{ID:'web',Name:'开发',Service:true,Favorite:true,Info:{}},{ID:'build',Name:'编译',Favorite:true,Service:false,Info:{pid:12}}],
    q:[{ID:'api',Name:'接口',Service:true,Favorite:true,Info:{}}],
  }
  window.receiveDesktop({Tasks})
  vm.servicesOpen=true
  vm.serviceQuery='开发'
  assert.equal(vm.serviceOverview.startable,2)
  const card=(await renderPanel(vm)).match(/<article[^>]*class="serviceProjectCard"[^>]*>[\s\S]*?<\/article>/)?.[0]
  assert.match(card,/启动常用/)
  assert.match(card,/停止项目/)
  const messages=[]
  window.confirm=message=>{messages.push(message);return false}
  await vm.runServiceBatch('startAll')
  await vm.runServiceBatch('stopAll')
  assert.match(messages[0],/2 个常用服务.*筛选/)
  assert.match(messages[1],/1 个任务/)
  assert.ok(!actions.some(a=>a.Desktop?.Op.endsWith('All')))
  await vm.runServiceBatch('startAll',vm.projects[0])
  await vm.runServiceBatch('startAll',vm.projects[0])
  assert.equal(actions.filter(a=>a.Desktop?.Op==='startAll').length,1)
  assert.equal(actions.at(-1).Desktop.Project,'p')
  window.receiveDesktop({Tasks})
  window.confirm=()=>true
  await vm.runServiceBatch('stopAll')
  assert.equal(actions.at(-1).Desktop.Op,'stopAll')
  assert.equal(actions.at(-1).Desktop.Project,'')
})

test('服务总览原地切换日志与项目终端，保留对话、工作树和抽屉选择',async()=>{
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
  assert.equal(vm.dockVisible,false)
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
  assert.equal(vm.consoleOpen,true)
  assert.equal(vm.dockVisible,true)
  assert.equal(vm.shellInput[vm.shellKey],'未提交的命令')
  assert.equal(actions.at(-1).Desktop.WorktreeDir,'D:/trees/local')
})

test('服务总览的双栏对比不覆盖工作台日志选择，运行时冲突仍能停止',async()=>{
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
  assert.equal(vm.logSplit,false)
  vm.serviceFilter='issue'
  assert.match(await renderPanel(vm),/停止 · 接口/)
  vm.inspectProject('q','api')
  vm.toggleLogSplit()
  vm.selectSecondTask('test')
  assert.equal(actions.at(-1).Desktop.Watch2,'test')
  vm.servicesOpen=false
  await vue.nextTick()
  assert.equal(vm.logSplit,true)
  assert.equal(actions.at(-1).Desktop.Watch,'test')
  assert.equal(actions.at(-1).Desktop.Watch2,'dev')
})

test('服务总览查找和退出快捷键只处理当前页面，空项目可直接添加',async()=>{
  const {vm,window}=panel()
  vm.servicesOpen=true
  vm.query='保留会话筛选'
  vm.serviceFilter='running'
  vm.serviceQuery='测试'
  let focused=false, selected=false
  vm.serviceSearch={focus(){focused=true},select(){selected=true}}
  vm.paletteKey({key:'f',ctrlKey:true,preventDefault(){}})
  assert.ok(focused && selected)
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.serviceQuery,'')
  assert.equal(vm.serviceFilter,'running')
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.serviceFilter,'all')
  assert.equal(vm.servicesOpen,true)
  assert.equal(vm.query,'保留会话筛选')
  window.receiveWorkspace({Chats:[],State:{Projects:[]}})
  const html=await renderPanel(vm)
  assert.match(html,/选择项目文件夹/)
  assert.doesNotMatch(html,/class="serviceToolbar"/)
})

test('服务卡片展示依赖、就绪、重启和端口冲突，轮询受全局设置及可见性约束',async()=>{
  const {vm,window,sandbox}=panel()
  const info={pid:1,cpu:0,memory:0,seconds:2,readySeconds:1.2,restartCount:2,portConflict:8080,conflictPID:42}
  window.receiveDesktop({Tasks:{p:[{ID:'dev',Name:'服务',Service:true,Info:info,AutoRestart:true,DependsOn:['db']},{ID:'db',Name:'数据库',Info:{}}]}})
  vm.servicesOpen=true
  const html=await renderPanel(vm)
  for(const text of ['依赖 数据库','就绪 1.2s','已重启 2 次','端口 :8080 冲突 (PID 42)']) assert.ok(html.includes(text))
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

test('日志按等级和时间筛选，合并片段仅使用脱敏结果并关联只读会话',async()=>{
  const requests=[]
  const {vm,window,actions}=panel(async(path,opt)=>{
    requests.push([path,JSON.parse(opt.body)])
    return waveResponse({text:'[已脱敏]'})
  })
  window.receiveDesktop({Tasks:{p:[{ID:'dev',Name:'开发',Service:true,Info:{}}]}})
  vm.inspectProject('p','dev')
  const now=new Date().toTimeString().slice(0,8)
  window.receiveDesktop({Watch:'dev',Log:'2000-01-01 10:00:00 ERROR old\n'+now+' ERROR boom\nERROR boom\nINFO ok'})
  vm.logSinceMinutes=5
  vm.logLevel='err'
  assert.equal(vm.errorsOnly,true)
  assert.equal(vm.renderedLog1.errorGroups[0].count,2)
  assert.doesNotMatch(vm.logText,/old|INFO/)
  vm.logLevel='info'
  assert.equal(vm.logText,'INFO ok')
  vm.errorsOnly=true
  assert.equal(vm.logLevel,'err')
  for(let i=0;i<7;i++) vm.collectLogSnippet('token='+i)
  assert.equal(vm.collectedLogs.length,6)
  await vm.explainSnippets()
  assert.equal(requests[0][0],'/api/desktop')
  assert.equal(requests[0][1].Op,'redact')
  assert.match(requests[0][1].Text,/token=0[\s\S]*token=5/)
  assert.match(vm.draft.text,/已脱敏/)
  assert.doesNotMatch(vm.draft.text,/token/)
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
  assert.match(await renderPanel(vm),/有新输出/)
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
  const prev=actions.length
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
  assert.equal(actions.length,prev)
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
  const history=JSON.parse(storage.get('devdeck.shellHistory')).p
  assert.equal(history.length,10)
  assert.equal(history[0],'echo 2')
  vm.globalSettings.terminal.persistHistory=false
  assert.equal(storage.size,0)
  vm.globalSettings.terminal.persistHistory=true
  assert.equal(storage.size,1)
  vm.clearCommands()
  assert.equal(storage.size,0)
})

test('合并日志脱敏失败保留选段和当前草稿，不建立关联',async()=>{
  const {vm,window}=panel(async()=>({ok:false,status:500,text:async()=>''}))
  window.receiveDesktop({Tasks:{p:[{ID:'svc',Name:'服务',Info:{}}]}})
  vm.collectLogSnippet('token=hidden')
  vm.draft.text='保留'
  const id=vm.current
  await vm.explainSnippets()
  assert.equal(vm.current,id)
  assert.equal(vm.draft.text,'保留')
  assert.equal(vm.collectedLogs.length,1)
  assert.equal(vm.logFixLinks.svc,undefined)
})

test('聊天文件点击预览，右键复制完整路径，程序只在打开时交给宿主',async()=>{
  const calls=[]
  const {vm,sandbox}=panel(async(url,options)=>{
    calls.push([url,options.body])
    return waveResponse({Path:'D:\\repo\\AGENTS.md',Content:'正文',Lines:1,Size:6})
  })
  vm.create('p')
  let copied=''
  sandbox.navigator={clipboard:{writeText:async text=>{copied=text}}}
  sandbox.URLSearchParams=URLSearchParams
  const event=dataset=>({clientX:2,clientY:3,target:{closest:s=>s.includes('data-local-file')?{dataset}:null}})
  const doc=event({projectFile:'AGENTS.md'})
  await vm.onHistoryClick(doc)
  assert.equal(vm.filePreviewData.Content,'正文')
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
  assert.match(bound,/class="treeResult"[^]*?>查看改动<[^]*?>应用到主目录</)
  assert.doesNotMatch(bound,/class="worktreeBadge"|>应用并清理</)
  assert.match(bound,/class="sessionWorktree"[^>]*独立工作树 · 待应用\s+feat\/test\s+D:\/trees\/one/)
  vm.active.TreeWaiting=true
  const waiting = await renderPanel(vm)
  assert.match(waiting,/class="topCrumb"[^]*?class="treeProgress"[^>]*等待应用到主目录[^]*?>等待应用</)
  assert.doesNotMatch(waiting,/class="treeResult"|>应用到主目录</)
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

test('工作树预览确认一次，预演冲突时禁止应用',async()=>{
  const preview={Base:'main',Branch:'feat/test',Stamp:'one:two',Patch:'sample patch',Summary:'a.go',Blocked:'有冲突'}
  const {vm,actions,push}=panel(async()=>({ok:true,text:async()=>JSON.stringify(preview)}))
  push([{...vm.active,WorktreeDir:'D:/tree',SendID:1,Status:'已完成',Parallel:{Base:'main',Branch:'feat/test'}}])
  await vm.finishTree(vm.active)
  assert.match(await renderPanel(vm),/sample patch/)
  vm.confirmTreeMerge()
  assert.ok(!actions.some(a=>a.Action==='finishTree'))
  preview.Blocked=''
  await vm.finishTree(vm.active)
  vm.confirmTreeMerge()
  vm.confirmTreeMerge()
  assert.equal(actions.filter(a=>a.Action==='finishTree').length,1)
  assert.equal(actions.at(-1).ApprovalID,preview.Stamp)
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
  vm.setDefaultPermission('full')
  Object.assign(vm.globalSettings.agent, vm.globalDraft.agent)
  vm.newSession('p')
  vm.draft.text = '检查修改'
  vm.send(vm.active)
  assert.equal(actions.at(-1).Request.Permission, 'full')
  vm.setDefaultPermission('auto')
  assert.equal(vm.globalDraft.agent.defaultFull, false)
  vm.setDefaultPermission('review')
  assert.equal(vm.globalDraft.agent.defaultWrite, false)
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
  vm.draft.text = '继续检查'
  await vm.enqueueFollow(vm.active)
  assert.equal(actions.at(-1).Action, 'enqueueFollow')
  assert.equal(actions.at(-1).Request.WorktreeDir, Path)
})

test('任务中心分类、统计和审批跳转不触发授权', () => {
  const {vm, push, actions} = panel()
  const statuses = ['已完成','失败','超时','等待中','进行中','待确认','已停止','已归档']
  push(statuses.map((Status,i) => ({...vm.active, ID:i+1, Status, Stats:[
    {Millis:12000, Tokens:{totalTokens:1000}}, {Millis:400, Tokens:{totalTokens:500}},
  ]})))
  vm.taskMap = {p:[{ID:'dev', Info:{pid:42}}, {ID:'off', Info:{pid:0}}]}
  assert.deepEqual(Array.from(vm.taskCenterTabs,t=>[t.key,t.count]), [
    ['all',7],['approval',1],['running',1],['queued',1],['done',1],['failed',2],['stopped',1],['services',1],
  ])
  assert.deepEqual(Array.from(vm.filteredTaskCards.slice(0,3), c=>c.id), [6,5,4])
  assert.equal(vm.filteredTaskCards[0].duration, '12.4s')
  assert.equal(vm.filteredTaskCards[0].tokens, '1.5K')
  vm.taskCenterTab = 'failed'
  assert.equal(vm.filteredTaskCards.length, 2)
  vm.center = true
  actions.length = 0
  vm.jumpToTaskSession(6)
  assert.equal(vm.current, 6)
  assert.equal(vm.center, false)
  assert.equal(vm.active.Status, '待确认')
  assert.ok(!actions.some(a=>/approv|allow/i.test(a.Action)))
})

test('待审批只在会话上提示，任务入口不重复提醒', async () => {
  const {vm,push} = panel()
  push([{...vm.active,Status:'进行中'}])
  push([{...vm.active,Status:'待确认',Title:'检查依赖'}])
  const html = await renderPanel(vm)
  assert.doesNotMatch(html,/approvalBanner|toastBubble/)
  assert.match(html,/待审批/)
  const tools = html.match(/class="sideTools"([\s\S]*?)<\/div>/)[1]
  assert.equal(tools.match(/<button/g).length, 2)
  assert.match(tools,/搜索历史对话.*收起侧边栏/s)
  assert.match(html,/class="sideQuickNav".*新建对话.*服务总览.*任务中心/s)
  vm.filterMenuOpen = true
  const menus = await renderPanel(vm)
  const footer = html.split('class="sideFooter"')[1].split('class="sideResize"')[0]
  assert.doesNotMatch(footer,/connDot/)
  assert.match(footer,/aria-label="Agent 管理".*aria-label="设置"/s)
  assert.match(footer,/>\s*Agent 管理\s*</)
  assert.doesNotMatch(footer,/>\s*(用量中心|设置|已连接)\s*</)
  assert.doesNotMatch(footer,/更多工具|并发上限|同步全部项目脚本|切换[浅深]色主题/)
  assert.doesNotMatch(html,/>\s*本地引擎\s*</)
  assert.match(menus,/filterPopover.*已归档/s)
  assert.doesNotMatch(menus,/headerMore|更多会话与项目操作|title="更多操作"/)
  assert.doesNotMatch(tools,/badgeDot err|待审批/)
})

test('回复标题区分启动和工作，正文出现后仅保留必要提醒',()=>{
  for (const Lead of ['Codex','Antigravity']) {
    const {vm,push}=panel()
    const s={...vm.active,Lead,Status:'进行中',Messages:[{Label:Lead,Body:'上轮回复'}]}
    push([{...s,Progress:Lead+' · 正在启动'}])
    assert.equal(vm.liveStatus,'正在启动 '+Lead)
    for (const stage of ['回答','正在工作中']) {
      push([{...s,Progress:Lead+' · '+stage}])
      assert.equal(vm.liveStatus,'正在工作中')
    }
    push([{...s,Partial:'正文',Approval:'允许操作？'}])
    assert.equal(vm.liveStatus,'待确认')
    push([{...s,Partial:'正文',Progress:'正在停止'}])
    assert.equal(vm.liveStatus,'正在停止')
  }
})

test('流式回复标题保留计时，步骤直接显示在下方',async()=>{
  const {vm,push}=panel()
  const s={...vm.active,Status:'进行中',Started:Date.now(),Messages:[{Label:'权限审批',Body:'已允许一次'}],
    Activities:[{ID:'1',Kind:'read',Status:'done',Title:'读取'},{ID:'2',Kind:'stage',Status:'running',Title:'模型推理处理'}]}
  push([s])
  assert.equal(vm.liveStatus,'推理中')
  push([{...s,Partial:'流式正文',Progress:'模型推理中',Actual:'Codex · gpt 6.3 Astra medium'}])
  const html=await renderPanel(vm)
  assert.doesNotMatch(html,/class="replyStatus"/)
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
  assert.match(done,/workProcess.*workSteps.*完成正文/s)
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
  assert.match(html,/userBubble.*attachThumb.*sentFiles.*src\/a.ts、b.txt.*用户正文.*userTools.*msgHoverBar.*Fast 请求.*编辑重发.*回复正文.*replyTools.*引用.*从此处分支/s)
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
  vm.filePreviewOpen = vm.center = true
  vm.paletteKey({key:'Escape'})
  assert.equal(vm.filePreviewOpen, false)
  assert.equal(vm.center, true)
})

test('六个生产片段完整展开并通过真实 Vue SSR 渲染', async () => {
  const {vm} = panel()
  const template = require('./template.cjs')
  const full = template()
  for (const name of ['composer','agent_hub','settings_modal','file_drawer','review_overlay','task_center']) {
    assert.ok(full.includes(template(name+'.html')), name)
  }
  assert.doesNotMatch(full,/<!--\s*(include:|shared-composer)/)
  vm.agentHubOpen = vm.globalSettingsOpen = vm.fileDrawerOpen = vm.center = true
  vm.review = {Session:vm.current,Project:'p',Mode:'work',Git:{Branch:'main',Branches:[]}}
  vm.active.WorktreeDir = 'D:/trees/demo'
  // 切换工作树会同步清空上个目录的状态。
  vm.gitQuickStatus = {IsRepo:true,Branch:'main',Dirty:1,Staged:0,Upstream:'origin/main',Ahead:2,Behind:1}
  const html = await renderPanel(vm)
  assert.doesNotMatch(html.split('class="modalCard reviewModal"')[0], /<button[^>]*topBranchPill/)
  assert.match(html, /class="modalHead reviewHead"[^]*?topBranchPill[^]*?关闭 Git 弹窗/)
  assert.match(html, /class="topRightActs"[^]*?项目文件[^]*?运行日志[^]*?terminalToggle[^]*?gitToggle[^]*?badgeDot warn[^]*?<\/header>/)
  for (const text of ['消息输入框','Agent 管理','全局设置','fileDrawer','变更与 Git 工作流','taskCenterModal','badgeDot warn','sessionWorktree','origin/main · 领先 2 · 落后 1']) {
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

test('Tab 填入 AI 追问但不发送，不覆盖草稿或拦截输入法',()=>{
 const {vm,push,actions}=panel()
 const NextPrompt='如何验证标题更新？'
 push([{...vm.active,Status:'已完成',NextPrompt,SendID:8}])
 assert.equal(vm.nextPrompt,NextPrompt)
 const key={key:'Tab',preventDefault(){assert.fail('应放行')}}
 vm.keydown({...key,isComposing:true})
 vm.keydown({...key,shiftKey:true})
 const count=actions.length
 vm.keydown({...key,preventDefault(){}})
 assert.equal(vm.draft.text,NextPrompt)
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
  for (const name of ['/clear','/resume','/model','/permissions','/status','/settings','/fork','/tasks','/agents','/search','/rename','/shortcuts']) {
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
  const html=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
  assert.match(html,/账号名称 · Blue/)
  assert.doesNotMatch(html,/CODEX_HOME|配置目录|已有配置目录的绝对路径|模板|运行参数|账号设置|<details|<dialog/)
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
  vm.renameAccount(vm.directory[0].items[1])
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

test('切换本地历史绑定当前轮次，保留草稿且不自动发送', async()=>{
 const {vm,push,actions}=panel()
 const s={...vm.active,ID:33,SendID:41,Status:'失败',Native:true,Messages:[{User:true,Body:'问题',Context:false}]}
 push([s])
 vm.select(s)
 vm.draft.text='继续'
 vm.draft.write=vm.draft.fast=true
 vm.openContext(vm.active)
 assert.match(await renderPanel(vm),/确认切换到本地历史/)
 vm.localHistory(vm.active)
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

test('运行和结束后均保留折叠的失败命令摘要',async()=>{
 const {vm,push}=panel()
 const Activities=[{ID:'1',Kind:'command',Status:'failed',Title:'检查'}]
 for(const Status of ['进行中','待确认','已完成']){
  const finished=Status==='已完成'
  push([{...vm.active,Status,Activities:finished?[]:Activities,Messages:finished?[{Label:'Codex',Body:'完成',Activities}]:[]}])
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
 assert.equal((html.match(/<details class="workSteps"/g)||[]).length,1)
 assert.doesNotMatch(html,/生成回复|模型推理处理|查找本会话消息|跟随滚动/)
 vm.liveExpanded=false
 const folded=await renderPanel(vm)
 assert.doesNotMatch(folded,/先核对配置|接着读取结果|workSteps/)
 push([{...s,Status:'已完成',Activities:[],Messages:[{Label:'Codex',Body:'完成正文',Activities:events}]}])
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
 assert.match(html,/搜索 1 次，读取 2 次.*workTree.*搜索详情.*操作3.*操作4.*操作5.*失败.*操作6.*待确认/s)
 assert.equal((html.match(/class="workIcon"/g)||[]).length,5)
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
 vm.relay.open=true
 vm.relay.edit()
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
 const row=vm.directory[0].items[0]
 const html=await renderPanel(vm)
 assert.match(html,/class="accountLabel".*账号名称 · Blue/s)
 assert.doesNotMatch(html,/accountEditorForm|运行参数|导入模板|D:\/blue|原指令/)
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
 assert.equal(vm.directory[0].items[0].name,'Blue')
 assert.equal(vm.hubLocked,false)
 vm.rename={id:'Blue',label:'工作'}
 vm.renameAccount(row)
 window.receiveWorkspace({...packet,Changed:vm.instances.saving,Configs:[cmd.Config]})
 assert.equal(vm.directory[0].items[0].name,'工作')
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
  const [first,second,old,off]=vm.directory[0].items
  assert.equal(first.windows[0].remaining,75)
  assert.equal(second.windows[0].remaining,12.5)
  assert.equal(old.windows[0].low,false)
  assert.equal(off.windows.length,0)
  assert.equal(second.windows[0].low,true)
  const html=await renderPanel(vm)
  assert.match(html,/aria-label="One 5 小时 剩余额度" aria-valuenow="75"/)
  assert.match(html,/剩余 12.5%/)
  assert.match(html,/已到重置时间，刷新/)
  vm.globalSettings.usage.quotaLowPercent=10
  assert.equal(vm.directory[0].items[1].windows[0].low,false)
  vm.chooseProvider('Claude Code')
  assert.equal(vm.directory[0].items[0].windows.length,0)
  vm.chooseProvider('Codex')
  vm.instances.autoSwitch=true
  assert.equal(vm.instances.newSessionProfile(),'One')
  window.receiveWorkspace({...packet,Limits:[{Agent:'Codex',Name:'5 小时',Remaining:0,Reset:reset}]})
  assert.equal(vm.instances.newSessionProfile(),'Two')
})

test('Agent 管理只刷新筛选出的可检测账号，批次执行中重复点击不重复提交',async()=>{
  const {vm,window,actions}=panel()
  const Configs=['One','Two','Off','Busy','Login','Ignore','Review'].map(Name=>({
    Name,Label:Name==='Ignore'?'无关':'开发 '+Name,Disabled:Name==='Off',Claude:Name==='Review'}))
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},InstanceReady:true,Configs,Chats:[],MissingCLI:['Claude Code'],
    Health:{Busy:{Checking:true},Login:{Authenticating:true}},Relays:[{ID:'api',Base:'https://example.invalid',Name:'开发 API',Protocol:'chat',Model:'test'}]})
  vm.openAgentHub()
  vm.hubSearch='Busy'
  assert.equal(vm.checkingAccounts,true)
  vm.hubSearch='开发 One'
  assert.equal(vm.checkingAccounts,false)
  vm.hubSearch='开发'
  assert.equal(vm.checkingAccounts,false)
  assert.equal(vm.checkable.length,2)
  assert.equal(actions.filter(a=>a.Action==='probeProfile').length,0)
  await Promise.all([vm.refreshAccounts(),vm.refreshAccounts()])
  assert.deepEqual(actions.filter(a=>a.Action==='probeProfile').map(a=>a.Request.Profile),['One','Two'])
  assert.equal(actions.some(a=>['testRelay','probeRelay','loginProfile'].includes(a.Action)),false)
  vm.chooseProvider('API')
  assert.equal(vm.checkable.length,0)
})

test('Agent 管理在连接失效时仍可查看账号，旧列表点击不会新建草稿',async()=>{
  const {vm,window}=panel()
  const packet={InstanceReady:true,Configs:[{Name:'One'}],Chats:[],State:{Projects:[]}}
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  vm.chooseProvider('Codex')
  const row=vm.directory[0].items[0]
  window.receiveWorkspace({...packet,MissingCLI:['Codex']})
  assert.equal(vm.showAccounts,true)
  assert.equal(vm.checkable.length,0)
  assert.match(await renderPanel(vm),/重新连接 Codex[\s\S]*账号名称 · One/)
  vm.useDirectoryAccount('Codex',row)
  assert.equal(vm.active,undefined)
  assert.equal(vm.agentHubOpen,true)
})

test('Agent 管理编辑账号保留搜索，切换提供商清空搜索',async()=>{
  const {vm,window}=panel()
  const Configs=[{Name:'One'},{Name:'Review',Label:'开发',Claude:true,Home:'D:/mock',Model:'opus'}]
  const Relays=[{ID:'api',Base:'https://example.invalid',Name:'开发 API',Protocol:'chat',Model:'model'}]
  const packet={State:{Projects:[{ID:'p'}]},InstanceReady:true,Configs,Relays,Chats:[]}
  window.receiveWorkspace(packet)
  vm.openAgentHub()
  vm.chooseProvider('Claude Code')
  vm.hubSearch='开发'
  vm.rename={id:'Review',label:'开发二组'}
  vm.renameAccount(vm.directory[0].items[0])
  window.receiveWorkspace({...packet,Changed:vm.instances.saving,Configs:[Configs[0],{...Configs[1],Label:'开发二组'}]})
  assert.equal(vm.hubProvider,'Claude Code')
  assert.equal(vm.hubSearch,'开发')
  assert.equal(vm.directory[0].items[0].name,'开发二组')
  vm.chooseProvider('API')
  assert.equal(vm.hubSearch,'')
  vm.hubSearch='开发'
  vm.relay.changeKey(Relays[0],'temporary-value')
  assert.equal(vm.relay.form.ID,'api')
  assert.match(await renderPanel(vm),/账号名称 · 开发 API.*获取模型/s)
  window.confirm=message=>{assert.doesNotMatch(message,/temporary-value/);return false}
  await vm.relay.closeEditor()
  assert.equal(vm.relay.key,'temporary-value')
  window.confirm=()=>true
  await vm.relay.closeEditor()
  assert.equal(vm.relay.key,'')
  assert.equal(vm.relay.form,undefined)
  assert.equal(vm.hubSearch,'开发')
  assert.equal(vm.hubProvider,'API')
  assert.equal(vm.directory.length,1)
})

test('Agent 管理按提供商展示账号，不展示任务操作',async()=>{
  const {vm,actions,window}=panel()
  const Configs=[{Name:'One'},{Name:'Review',Claude:true}]
  const Relays=[{ID:'api',Base:'https://example.invalid',Name:'接口',Protocol:'chat',Model:'model'}]
  const Chats=[{ID:7,Project:'p',Title:'待回答任务',Status:'待确认',Lead:'Codex',Profile:'One',AwaitingInput:true,Messages:[]},
    {ID:8,Project:'p',Title:'接口任务',Status:'失败',Lead:'API',RelayID:'api',Messages:[]}]
  window.receiveWorkspace({State:{Projects:[{ID:'p'}]},InstanceReady:true,Chats,Configs,Relays})
  vm.openAgentHub()
  for(const name of ['Codex','Claude Code','API']){
    vm.chooseProvider(name)
    assert.equal(vm.directory.length,1)
    assert.equal(vm.directory[0].provider,name)
    const body=(await renderPanel(vm)).split('class="providerBody"').at(-1).split('</main>')[0]
    assert.doesNotMatch(body,/taskToggle|taskList|去审批|查看错误|去回答/)
  }
  assert.ok(!actions.some(a=>['stop','accept','answer'].includes(a.Action)))
})

test('Agent 管理运行中换号新建草稿，采用项目优先级并保留历史和任务',async()=>{
  const {vm,window,actions}=panel()
  const Configs=[{Name:'One'},{Name:'Two',Model:'account',Effort:'low'}]
  const Chats=[{ID:21,Project:'p',Lead:'Codex',Profile:'One',Status:'进行中',SendID:33,Messages:[{User:true,Body:'之前的消息'}]}]
  window.receiveWorkspace({InstanceReady:true,Configs,Chats,Selected:21,State:{Projects:[{ID:'p',DefaultModels:{Codex:'project'},DefaultEfforts:{Codex:'high'}}]}})
  vm.select(vm.saved[0])
  vm.draft.text='原会话草稿'
  vm.openAgentHub()
  const row=vm.directory[0].items[1]
  assert.equal(vm.needsNewSession(row),true)
  vm.useDirectoryAccount('Codex',row)
  assert.equal(vm.agentHubOpen,false)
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

test('Agent 管理无项目时新建独立对话，有附件时使用 API 不转移内容',()=>{
  const {vm,window}=panel()
  const Configs=[{Name:'One'}]
  const Relays=[{ID:'api',Base:'https://example.invalid',Name:'接口',Protocol:'chat',Model:'model'}]
  window.receiveWorkspace({InstanceReady:true,Configs,Relays,Chats:[],State:{Projects:[]}})
  assert.equal(vm.active,undefined)
  vm.openAgentHub()
  vm.useDirectoryAccount('Codex',vm.directory[0].items[0])
  assert.equal(vm.active.Project,vm.standaloneChat)
  const old=vm.current
  vm.draft.files=['示例.txt']
  vm.draft.text='原始附件'
  vm.openAgentHub()
  vm.chooseProvider('API')
  const api=vm.directory[0].items[0]
  assert.equal(vm.needsNewSession(api),true)
  vm.useDirectoryAccount('API',api)
  assert.notEqual(vm.current,old)
  assert.equal(vm.active.RelayID,'api')
  assert.equal(vm.draft.files.length,0)
  assert.equal(vm.draft.text,'')
  assert.equal(vm.drafts[old].files[0],'示例.txt')
})

test('Agent 管理只显示账号和可用操作，不展示二级菜单或额外表单',async()=>{
  const {vm,window}=panel()
  const Configs=[{Name:'One',Label:'测试'}]
  const Models=['gpt-5.4','gpt-5.4-mini'].map(Model=>({Model,SupportedReasoningEfforts:[{ReasoningEffort:'medium'}]}))
  window.receiveWorkspace({InstanceReady:true,Configs,Models,Stars:['Codex|gpt-5.4'],State:{Projects:[{ID:'p',Name:'示例'}]},Chats:[]})
  await vue.nextTick()
  vm.openAgentHub()
  const hub=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
  assert.match(hub,/刷新状态[\s\S]*添加账号[\s\S]*账号名称 · 测试/)
  assert.doesNotMatch(hub,/全部账号|待处理|运行中|低额度|模型偏好|CLI|账号排序|筛选账号|搜索账号|检查更新|更多设置|更多操作|>编辑<|accountMenu|popovertarget|>管理<|<details|<dialog|模板|并发上限|空闲超时/)
  assert.equal(vm.instances.catalogs.One.Models.length,2)
})

test('Agent 管理的 API 模型在原行获取，忽略过期结果并隔离密钥',async()=>{
 const {vm,window,actions}=panel()
 const Relays=['a','b'].map(ID=>({ID,Name:ID,Base:'https://example.invalid',Model:'demo',Protocol:'chat'}))
 const packet={InstanceReady:true,Configs:[],Chats:[],Relays,State:{Projects:[{ID:'p'}]}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 vm.chooseProvider('API')
 const r=vm.relay
 const hub=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
 assert.equal((hub.match(/获取模型/g)||[]).length,2)
 assert.doesNotMatch(hub,/测试调用|复制设置|多密钥设置|<details|<dialog|>管理<|>编辑</)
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

test('Agent 管理按多个关键词搜索，区分默认与显式绑定',async()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'Blue'},{Name:'Red',Model:'demo'},{Name:'Off',Disabled:true},{Name:'Review',Claude:true}]
 window.receiveWorkspace({InstanceReady:true,Configs,Running:{Red:1},Health:{Red:{Login:'未登录'}},Chats:[],Models:[],State:{Projects:[{ID:'p'}]}})
 vm.create('p')
 Object.assign(vm.active,{Lead:'Codex',Profile:''})
 vm.openAgentHub()
 assert.equal(vm.directory[0].items[0].current,true)
 vm.active.Profile='Red'
 assert.equal(vm.directory[0].items[0].current,false)
 assert.equal(vm.directory[0].items[1].current,true)
 assert.equal(vm.directory[0].items[0].preferred,true)
 vm.hubSearch='DEMO codex'
 assert.equal(vm.directory[0].items[0].name,'Red')
 assert.doesNotMatch(await renderPanel(vm),/设为默认/)
 vm.instances.health.Red={Login:'已登录'}
 assert.match(await renderPanel(vm),/设为默认/)
 vm.chooseProvider('API')
 assert.equal(vm.hubSearch,'')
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
 assert.match(html,/轮流使用已保存的 2 个密钥/)
 assert.match(html,/失败时转发至 备用/)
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
 assert.equal(vm.directory.length,1)
 vm.hubSearch='deepseek'
 assert.equal(vm.directory[0].items.length,2)
 assert.doesNotMatch((await renderPanel(vm)).split('class="instancePane directory"').at(-1).split('</main>')[0],/Reviewer/)
 vm.chooseProvider('Codex')
 await vm.addHubAccount()
 const added=actions.find(a=>a.Action==='addLoginProfile')
 vm.instances.receive({...packet,Changed:added.SendID,Configs:[...Configs,added.Config]})
 assert.ok(actions.some(a=>a.Action==='loginProfile' && a.Request.Profile===added.Config.Name))
 vm.chooseProvider('API')
 vm.relay.edit()
 vm.relay.key='fake-one'
 vm.relay.applyPreset(Relays[0].Base)
 assert.equal(vm.relay.key,'')
 assert.doesNotMatch(await renderPanel(vm),/额外密钥|测试调用|复制设置/)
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
  assert.equal(vm.directory[0].items[0].queued,true)
  assert.match(await renderPanel(vm),/<button [^>]*disabled[^>]*title="任务结束后可登录"[^>]*>登录<\/button>/)
})

test('Agent 管理操作直接放在账号行，只有连接异常才显示恢复操作',async()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'Blue',Home:'D:/blue'},{Name:'Red',Home:'D:/red'}]
 const Chats=['待确认','失败'].map((Status,i)=>({ID:'task'+i,Profile:'Blue',Title:'任务'+i,Project:'p',Status,Messages:[]}))
 window.receiveWorkspace({InstanceReady:true,Configs,Chats,Models:[],State:{Projects:[{ID:'p',Name:'项目'}]},
   Health:{Blue:{Login:'已登录（ChatGPT）'},Red:{Login:'未登录'}}})
 vm.openAgentHub()
 const [blue,red]=vm.instances.accountRows
 assert.equal(blue.loggedIn,true)
 assert.equal(red.needsLogin,true)
 const html=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
 assert.match(html,/已登录（ChatGPT）/)
 assert.match(html,/>登录<\/button>/)
 assert.equal((html.match(/class="removeAccount"/g)||[]).length,2)
 assert.match(html,/退出登录/)
 assert.doesNotMatch(html,/taskList|taskToggle|更多设置|更多操作|编辑|accountMenu|诊断|检测登录|跟随 CLI|D:\/blue|D:\/red|模板|运行参数|设为默认|>管理<|<details|<dialog/)
 window.receiveWorkspace({InstanceReady:true,Configs,Chats,Models:[],State:{Projects:[{ID:'p',Name:'项目'}]},
   Diagnostics:[{Agent:'Codex',Installed:true,Version:'0.179.0',Path:'C:/codex.exe',Error:'诊断超时'}]})
 const warn=await renderPanel(vm)
 assert.match(warn,/class="diagNotice"[\s\S]*Codex 连接异常[\s\S]*重试/)
 assert.doesNotMatch(warn,/诊断超时|CLI 路径|C:\/codex\.exe|更多设置/)
})

test('提供商管理区分当前账号与默认值，切换已发送会话时隔离历史',async()=>{
 const {vm,window}=panel()
 const Configs=[{Name:'Blue',Home:'D:/blue'},{Name:'Red',Disabled:true},{Name:'Review',Claude:true,Model:'sonnet'}]
 const packet={InstanceReady:true,Configs,Chats:[],Models:[],State:{Projects:[{ID:'p',Name:'项目'}]}}
 window.receiveWorkspace(packet)
 vm.create('p')
 vm.openAgentHub()
 assert.equal(vm.directory[0].items.find(a=>a.current).id,'Blue')
 const list=await renderPanel(vm)
 assert.match(list,/当前会话 · 默认/)
 assert.doesNotMatch(list,/D:\/blue/)
 vm.useHubAccount('Red','Codex')
 assert.equal(vm.active.Profile,'Blue')
 vm.chooseProvider('Claude Code')
 assert.equal(vm.directory[0].items.some(a=>a.current),false)
 vm.useHubAccount('Review','Claude Code')
 assert.equal(vm.agentHubOpen,false)
 assert.equal(vm.active.Lead,'Claude Code')
 assert.equal(vm.draft.claude,'sonnet')
 const saved={...vm.active,Status:'已完成',Messages:[{User:true,Body:'hello'}]}
 window.receiveWorkspace({...packet,Chats:[saved],Selected:saved.ID})
 vm.openAgentHub()
 vm.chooseProvider('Codex')
 assert.match(await renderPanel(vm),/用此账号新建会话/)
 vm.useHubAccount('Blue','Codex')
 assert.notEqual(vm.active.ID,saved.ID)
 assert.equal(vm.active.Lead,'Codex')
 assert.equal(vm.active.Profile,'Blue')
 assert.equal(saved.Lead,'Claude Code')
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
 assert.match(await renderPanel(vm),/登录 Codex 后即可开始对话/)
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

test('受限账号自动使用唯一授权配置，全部添加后不再显示目录或添加入口',async()=>{
 const {vm,window,actions}=panel()
 const Allowed=[{Name:'Local',Home:'D:/local'}]
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Allowed,Configs:[]}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 await vm.connectProvider()
 const cmd=actions.find(a=>a.Action==='addProfile')
 assert.equal(cmd.Config.Name,'Local')
 assert.equal(cmd.Config.Home,Allowed[0].Home)
 assert.ok(!actions.some(a=>a.Action==='addLoginProfile'))
 window.receiveWorkspace({...packet,Changed:cmd.SendID,Configs:Allowed})
 assert.equal(vm.instances.canAdd,false)
 assert.equal(actions.filter(a=>a.Action==='probeProfile' && a.Request.Profile==='Local').length,1)
 assert.ok(!actions.some(a=>a.Action==='loginProfile'))
 const hub=(await renderPanel(vm)).split('class="hubLayout"').at(-1).split('</main>')[0]
 assert.match(hub,/账号名称 · Local/)
 assert.doesNotMatch(hub,/目录|添加账号|登录新账号|D:\/local/)
 await vm.instances.addAccount()
 assert.equal(actions.filter(a=>a.Action==='addProfile').length,1)
 vm.chooseProvider('Claude Code')
 await vm.addHubAccount()
 const other=actions.find(a=>a.Action==='addLoginProfile')
 assert.equal(other.Config.Claude,true)
 assert.equal(other.Config.Home,'')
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
 vm.connectFromChat('Codex','Work')
 assert.equal(actions.filter(a=>a.Action==='loginProfile').length,1)
 vm.chooseProvider('Claude Code')
 window.receiveWorkspace(logged)
 await vue.nextTick()
 assert.equal(vm.hubProvider,'Claude Code')
 assert.equal(vm.agentHubOpen,true)
})

test('首次使用多个受限账号只显示名字，确认未登录后再授权且不重复检测',async()=>{
 const {vm,window,actions}=panel()
 const Allowed=[{Name:'A',Label:'工作',Home:'D:/a'},{Name:'B',Label:'个人',Home:'D:/b'}]
 const packet={State:{Projects:[{ID:'p'}]},InstanceReady:true,Chats:[],Configs:[],Allowed}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 await vm.connectProvider()
 const html=await renderPanel(vm)
 assert.match(html,/选择账号.*工作.*个人/s)
 assert.doesNotMatch(html,/D:\/a|D:\/b|账号标识|accountEditor/)
 assert.ok(!actions.some(a=>a.Action==='addProfile'))
 await vm.addHubAccount('B')
 const add=actions.find(a=>a.Action==='addProfile')
 assert.equal(add.Config.Home,'D:/b')
 const result={...packet,Configs:[Allowed[1]],Changed:add.SendID}
 window.receiveWorkspace(result)
 await vue.nextTick()
 assert.equal(actions.filter(a=>a.Action==='probeProfile').length,1)
 assert.ok(!actions.some(a=>a.Action==='loginProfile'))
 window.receiveWorkspace({...result,Health:{B:{Login:'未登录'}}})
 await vue.nextTick()
 window.receiveWorkspace({...result,Health:{B:{Login:'未登录'}}})
 await vue.nextTick()
 assert.deepEqual(actions.filter(a=>a.Action==='loginProfile').map(a=>a.Request.Profile),['B'])
 window.receiveWorkspace({...result,Health:{B:{Login:'等待浏览器登录',Checking:true,Authenticating:true}}})
 await vm.addHubAccount()
 assert.equal(actions.filter(a=>a.Action==='addProfile').length,1)
})

test('账号管理移除前确认并重新检查任务，删除 API 只提交标识',async()=>{
 const {vm,window,actions}=panel()
 const Configs=[{Name:'A',Label:'工作',Home:'D:/mock'}]
 const Relays=[{ID:'demo',Name:'API 工作',Base:'https://example.invalid',Protocol:'chat',Model:'demo'}]
 const packet={State:{Projects:[]},InstanceReady:true,Chats:[],Configs,Relays,Health:{A:{Login:'已登录'}}}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 const row=vm.directory[0].items[0]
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
 const api=vm.directory[0].items[0]
 await vm.removeDirectoryAccount(api)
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

test('供应商空目录只提供开始使用，安装和更新必须确认',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:[{ID:'p'}]},Chats:[],InstanceReady:true,Configs:[],MissingCLI:['Codex','Claude Code','Antigravity']}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 const html=await renderPanel(vm)
 assert.match(html,/开始使用 Codex/)
 assert.doesNotMatch(html,/安装 CLI|官网下载|选择路径|aria-label="搜索账号"/)
 window.confirm=()=>false
 await vm.connectProvider()
 assert.equal(vm.installRequest,0)
 assert.ok(!actions.some(a=>a.Action==='installCLI'))
 window.confirm=msg=>msg.includes('Windows 程序包管理器') && msg.includes('Codex') && msg.includes('许可协议')
 await vm.manageCLI('Codex','installCLI')
 assert.equal(actions.at(-1).Action,'installCLI')
 vm.chooseProvider('Codex')
 window.receiveWorkspace({...packet,MissingCLI:[],CLIUpdate:true,CLIAgent:'Codex',CLIMessage:'1.2.0 → 1.2.1'})
 assert.match(await renderPanel(vm),/立即更新/)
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

test('供应商管理仅在准备失败时提供下载，正常使用不展示底层程序信息',async()=>{
 const {vm,window,actions}=panel()
 const packet={State:{Projects:vm.projects},Chats:[],InstanceReady:true,MissingCLI:['Antigravity'],Diagnostics:[{Agent:'Codex',Version:'1.2.3',Installed:true}]}
 window.receiveWorkspace(packet)
 vm.openAgentHub()
 vm.chooseProvider('Antigravity')
 const missing=await renderPanel(vm)
 assert.match(missing,/开始使用 Antigravity/)
 assert.doesNotMatch(missing,/安装 CLI|官网下载|选择路径/)
 window.receiveWorkspace({...packet,CLIAgent:'Antigravity',CLIMessage:'系统不支持自动安装'})
 assert.match(await renderPanel(vm),/系统不支持自动安装[\s\S]*重试[\s\S]*官网下载/)
 await vm.manageCLI('Antigravity','downloadCLI')
 assert.equal(actions.at(-1).Request.Lead,'Antigravity')
 vm.chooseProvider('Codex')
 const ready=await renderPanel(vm)
 assert.match(ready,/登录 Codex/)
 assert.doesNotMatch(ready,/v1\.2\.3|检查更新|安装 CLI|官网下载|选择路径/)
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
 const {vm}=panel()
 vm.instances.ready=true
 vm.instances.configs=[{Name:'A1',Model:'demo'},{Name:'B2',Claude:true}]
 vm.openAgentHub()
 assert.match(await renderPanel(vm),/accountTable/)
 vm.chooseProvider('Claude Code')
 assert.equal(vm.instances.group[0].Name,'B2')
 assert.doesNotMatch(await renderPanel(vm),/账号名称 · A1|运行参数|模板/)
 vm.chooseProvider('API')
 assert.equal(vm.relay.open,true)
 await vue.nextTick()
 assert.match(await renderPanel(vm),/添加账号/)
 vm.relay.key='draft-key'
 vm.chooseProvider('Codex')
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

test('输入框 Codex 按钮只显示账号自定义名称或 Codex', async () => {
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
    assert.equal(button.match(/class="modelTriggerName">([^<]+)/)[1],expected)
    assert.doesNotMatch(button,/accountHint|>Codex3</)
  }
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
  window.localStorage={setItem(key,value){if(key==='devdeck.pendingView.v1') stored=JSON.parse(value)}}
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

test('侧栏显示运行时长，进展与命令在同一回复标题下', async () => {
  const {vm,push}=panel()
  const s={...vm.active,ID:77,Title:'检查目录',Lead:'Codex',Status:'进行中',Started:Date.now()-83500,
    Activities:[{ID:'n',Kind:'commentary',Detail:'先检查目录结构'},
      {ID:'c',Kind:'command',Status:'running',Title:'列出项目文件',Detail:'dir'}]}
  push([s]);vm.select(s)
  const html=await renderPanel(vm)
  assert.ok(/class="sessionSubTag" data-status="进行中"[^>]*>进行中 01:23/.test(html))
  assert.match(html,/class="replyTime live"[^>]*>工作了 01:23<\/small>/)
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
  assert.match(html,/class="agentHead"[\s\S]*?>工作了 1\.2s<\/small>[\s\S]*?首次[\s\S]*?class="replyHead"[\s\S]*?>工作了 01:23<\/small>[\s\S]*?再次/)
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
})

test('工作树冲突按文件切换，全部处理后预览并确认，草稿可返回编辑',async()=>{
  const initial={Base:'main',Branch:'feat/test',Stamp:'initial',Blocked:'工作树与主目录存在冲突',Conflicts:[
    {Path:'a.ts',Blocks:[{Left:'main code',Right:'task code',Before:'context',After:'tail'}]},
    {Path:'b.ts',Blocks:[{Left:'other',Right:'another'}]}
  ]}
  const requests=[]
  const {vm,actions,push}=panel(async(path,options)=>{
    const req=JSON.parse(options.body)
    requests.push(req)
    return {ok:true,text:async()=>JSON.stringify(req.resolution?{Base:'main',Branch:'feat/test',Stamp:'resolved',Patch:'final patch'}:initial)}
  })
  push([{...vm.active,Messages:[{Label:'Codex',Body:'ok'}],WorktreeDir:'D:/tree',TreeIssue:initial.Blocked,SendID:1,Status:'已完成',Parallel:{Base:'main',Branch:'feat/test'}}])
  assert.match(await renderPanel(vm),/查看冲突/)
  await vm.finishTree(vm.active,true)
  const html=await renderPanel(vm)
  for(const s of ['a.ts','b.ts','main code','task code','保留主目录','保留工作树','剩余 2 处未处理'])assert.ok(html.includes(s),s)
  vm.treeStep.block.result=vm.treeStep.block.Left
  await vm.previewTreeResolution()
  assert.equal(requests.length,1)
  vm.selectTreeConflict(vm.treePreview.Conflicts[1])
  assert.equal(vm.treeIndex,1)
  vm.treeStep.block.result='manual'
  await vm.previewTreeResolution()
  assert.match(await renderPanel(vm),/final patch/)
  vm.treePreview=vm.treeDraft
  assert.equal(vm.treeStep.block.result,'manual')
  vm.treeStep.block.result=''
  await vm.previewTreeResolution()
  vm.confirmTreeMerge()
  assert.equal(actions.at(-1).ApprovalID,'resolved')
  assert.deepEqual(JSON.parse(JSON.stringify(actions.at(-1).Resolution)),{Stamp:'initial',Results:{'a.ts':['main code'],'b.ts':['']}})
})

test('模型返回后本地收尾停表，保留正文并区分自动应用与等待',async()=>{
  const {vm,push}=panel()
  const now=Date.now()
  const s={...vm.active,Status:'进行中',Started:now-30000,Messages:[{User:true,Label:'你',Body:'测试',At:now-30000}],
    Partial:'完整正文',Finish:{At:now-5000,Millis:25000,Checking:true},SendID:1}
  push([s])
  assert.equal(vm.liveStatus,'正在检查文件改动…')
  let html=await renderPanel(vm)
  assert.match(html,/正在检查文件改动….*工作了 00:25.*完整正文/s)
  assert.doesNotMatch(html,/replyTime live/)
  push([{...s,Messages:[...s.Messages,{User:true,Label:'你 · 引导',Body:'引导',At:now-18000}]}])
  assert.match(await renderPanel(vm),/继续工作了 00:13/)
  const done={...s,Finish:undefined,Partial:'',Status:'已完成',Messages:[...s.Messages,{Label:'Codex',Body:s.Partial,Millis:25000,At:s.Finish.At,LocalMillis:5000}],
    Parallel:{Base:'main',Branch:'feat/test'},TreeWaiting:true,TreeApplying:true}
  push([done])
  html=await renderPanel(vm)
  assert.match(html,/class="treeProgress applying"[^>]*正在应用到主目录….*>正在应用<.*本地收尾 5.0s.*工作了 00:25.*完整正文/s)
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
  push([{...vm.active,WorktreeDir:'D:/tree',Status:'已完成',SendID:1,Parallel:{Base:'main',Branch:'feature'}}])
  const first=vm.finishTree(vm.active,true)
  assert.match(await renderPanel(vm),/正在比对主目录和工作树/)
  vm.treeOpening=false
  reply()
  await first
  assert.equal(vm.treePreview,undefined)
  const second=vm.finishTree(vm.active,true)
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
