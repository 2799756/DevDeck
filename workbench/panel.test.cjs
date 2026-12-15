const assert = require('node:assert/strict')
const { test } = require('node:test')
const { readFileSync } = require('node:fs')
const { runInNewContext } = require('node:vm')
const { transformSync } = require('esbuild')
const vue = require('vue')

// 使用真实 Vue 响应式逻辑和模拟的窗口管道，避免启动外部模型。
function panel() {
  const actions = []
  const window = { workbenchCommand: async cmd => actions.push(cmd) }
  let vm
  const runtime = { ...vue, createApp: ({setup}) => ({mount() { vm = vue.proxyRefs(setup()) }}) }
  const source = readFileSync(require.resolve('./panel.ts'), 'utf8')
  const {code} = transformSync(source, {loader:'ts', format:'cjs'})
  runInNewContext(code, {window, render() {}, require(name) {
    assert.equal(name, 'vue')
    return runtime
  }})
  const push = (Chats, ProcessedSend = 0) => window.receiveWorkspace({
    Chats, ProcessedSend, State:{Projects:[{ID:'p', Name:'项目'}], Select:''},
    Models:[], Notice:'', ModelError:'', Selected:0
  })
  push([])
  return {vm, actions, push, window}
}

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
