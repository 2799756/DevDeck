const { mockDialog } = require('./dialog.fixture.cjs')
const test = require('node:test')
const assert = require('node:assert/strict')
const vue = require('vue')
const { ref, nextTick } = vue
const { buildSync } = require('esbuild')
const { compile } = require('@vue/compiler-dom')
const { renderToString } = require('vue/server-renderer')

test('提交图在合并处分轨、共同祖先处汇合并保留引用', async () => {
  const { g } = await fixture()
  assert.deepEqual(g.commitGraph.value.rows, [])
  g.review.value.Git.Recent = [
    { ID:'m', Parents:['a','b'], Refs:'HEAD -> main, tag: v1' },
    { ID:'a', Parents:['root'] },
    { ID:'b', Parents:['root'] },
    { ID:'root', Parents:null },
  ]
  const { rows } = g.commitGraph.value
  assert.deepEqual(rows.map(row => row.lane), [0,0,1,0])
  assert.deepEqual(rows[0].refs, ['HEAD -> main','tag: v1'])
  assert.equal(rows[0].merge, true)
  assert.equal(rows[2].paths.at(-1).lane, 0)
  assert.equal(rows[3].paths.length, 1)
})
const code = buildSync({
  entryPoints: [require.resolve('./git.ts')], bundle: true, external: ['vue'], format: 'cjs', write: false,
}).outputFiles[0].text

// 独立运行逻辑层，所有命令与 HTTP 请求均由测试捕获。
async function fixture(handler = () => ({}), root = '', clock) {
  const calls = [], commands = [], messages = [], prompts = []
  const host = {
    document: mockDialog(text => host.confirm(text)),
    confirm(text) { prompts.push(text); return true },
    async workbenchCommand(cmd) { commands.push(cmd) },
  }
  const mod = { exports: {} }
  if (clock) Object.assign(host, clock)
  new Function('module', 'require', 'window', 'document', 'Date', 'EventSource', code)(mod, require, host, clock?.document, clock || Date, clock?.EventSource)
  const state = {
    current: ref('s'), active: ref({ ID: 's', Project: 'p' }), notice: ref(''),
    draft: ref({ text: '', write: true }), editor: ref(null),
    command: action => commands.push({ Action: action }),
  }
  const api = {
    showToast: msg => messages.push(msg),
    async apiRequest(path, method = 'GET', body) {
      calls.push({ path, method, body })
      return handler(path, method, body)
    },
  }
  const g = mod.exports.createGit(state, api, { globalSettings: ref({ git: { worktreeDir: root } }) })
  g.review.value = { Project: 'p', Session: 's', Mode: 'work', Git: { Branch: 'main', Branches: [] },
    Path: 'a.ts', Patch: '@@ -1 +1 @@\n-old\n+new\n', Files: [] }
  await nextTick()
  calls.length = 0
  return { g, state, host, calls, commands, messages, prompts }
}

test('后台获取按五分钟调度，聚焦限频，隐藏暂停，失败保留数字', async () => {
  let now = 0, timer, count = 0
  const clock = {
    document: { hidden: false }, now: () => now,
    setTimeout(fn, delay) { timer = { fn, delay }; return 1 },
    clearTimeout() { timer = undefined },
  }
  const status = { IsRepo: true, Upstream: 'origin/main', Behind: 0 }
  const { g, messages, state } = await fixture((path, method, body) => {
    if (path.startsWith('/api/git/status?')) return { ...status }
    assert.equal(body.op, 'autoFetch')
    if (++count === 3) throw Error('offline')
    status.Behind = count
    return { status: { ...status } }
  }, '', clock)
  // 等待本地状态请求与 Vue 监听器完成。
  const settle = () => new Promise(resolve => setImmediate(resolve))
  await settle()
  assert.equal(timer.delay, 0)
  timer.fn()
  await settle()
  assert.equal(g.gitQuickStatus.value.Behind, 1)
  assert.equal(timer.delay, 300000)
  now = 59000
  g.syncGitVisibility()
  await settle()
  assert.equal(timer.delay, 241000)
  clock.document.hidden = true
  g.syncGitVisibility()
  assert.equal(timer, undefined)
  now = 61000
  clock.document.hidden = false
  g.syncGitVisibility()
  await settle()
  assert.equal(timer.delay, 0)
  timer.fn()
  await settle()
  assert.equal(g.gitQuickStatus.value.Behind, 2)
  now += 300000
  timer.fn()
  await settle()
  assert.equal(count, 3)
  assert.equal(g.gitQuickStatus.value.Behind, 2)
  assert.deepEqual(messages, [])
  assert.equal(timer.delay, 300000)
  state.active.value.Project = ''
  await settle()
  assert.equal(timer, undefined)
})

test('上游合并成功静默刷新，冲突时仍提示', async () => {
  for (const conflict of [false, true]) {
    const status = { Conflicts: conflict ? ['a.ts'] : [] }
    const output = conflict ? '合并出现冲突，请逐个解决' : 'Auto-merging a.ts'
    const { g, messages, commands } = await fixture(() => ({ status, output }))
    await g.runGitRemoteOp('mergeUpstream')
    assert.deepEqual(messages, conflict ? [output] : [])
    assert.deepEqual(g.gitQuickStatus.value, status)
    assert.equal(commands.at(-1).Review.Path, 'a.ts')
  }
})

test('批量与远端操作确认、状态更新及文件刷新', async () => {
  const { g, calls, commands, host, prompts } = await fixture((path, method, body) => ({ status: { Branch: body?.op }, output: 'ok' }))
  const confirm = host.confirm
  host.confirm = () => false
  for (const op of ['stageAll', 'unstageAll', 'discardFile', 'push', 'pull', 'resolveConflict']) await g.runGitRemoteOp(op, 'a.ts')
  assert.equal(calls.length, 0)
  host.confirm = confirm
  for (const op of ['stageAll', 'discardFile', 'fetch', 'push']) {
    g.waiting.value = false
    const path = op === 'discardFile' ? 'a.ts' : ''
    await g.runGitRemoteOp(op, path)
    assert.deepEqual(calls.at(-1), { path: '/api/git/op', method: 'POST', body: { project: 'p', op, path } })
    assert.equal(g.gitQuickStatus.value.Branch, op)
    assert.equal(commands.at(-1).Review.Path, path ? '' : 'a.ts')
  }
  assert.equal(prompts.length, 3)
  assert.match(prompts[1], /永久丢弃/)
})

test('切换项目后忽略旧状态响应，模拟宿主不请求状态', async () => {
  const pending = []
  const { g, state, calls } = await fixture(() => new Promise(resolve => pending.push(resolve)))
  const old = g.refreshGitQuickStatus()
  state.active.value.Project = 'next'
  pending.at(-1)({ Branch: 'new' })
  pending.at(-2)({ Branch: 'old' })
  await old
  assert.equal(g.gitQuickStatus.value.Branch, 'new')
  state.mockHost = true
  calls.length = 0
  await g.refreshGitQuickStatus()
  assert.equal(calls.length, 0)
})

test('生成标题仅填入项目草稿', async () => {
  const { g, calls, commands } = await fixture(() => ({ subject: 'feat: 示例' }))
  await g.generateCommitMessage()
  assert.deepEqual(calls, [{ path: '/api/git/commit-suggest', method: 'POST', body: { project: 'p' } }])
  assert.equal(g.commitSubjects.value.p, 'feat: 示例')
  assert.equal(commands.length, 0)
})

test('PR 按需加载、无 gh 降级、创建与 CI 状态', async () => {
  let available = false
  const { g, calls } = await fixture((_, method) => ({ GHAvailable: available, Number: method === 'POST' ? 42 : 0 }))
  for (const open of [false, true, true]) await g.onPRSectionToggle({ target: { open } })
  assert.equal(g.prInfo.value.GHAvailable, false)
  g.prForm.value = { title: '标题', body: '内容', draft: true, base: 'main' }
  await g.submitCreatePR()
  assert.equal(calls.length, 1)
  available = true
  await g.loadGitPR()
  await g.submitCreatePR()
  assert.deepEqual(calls.at(-1).body, { project: 'p', title: '标题', body: '内容', draft: true, base: 'main' })
  assert.equal(g.prInfo.value.Number, 42)
  assert.equal(g.prForm.value.title, '')
  assert.equal(g.prCheckClass({ Conclusion: 'SUCCESS' }), 'pass')
  assert.equal(g.prCheckClass({ State: 'failure' }), 'fail')
  assert.equal(g.prCheckClass({ State: 'IN_PROGRESS' }), 'pending')
})

test('新旧行评注独立，超长保留草稿，成功仅关闭审查', async () => {
  const { g, state, commands } = await fixture()
  g.openDiffCommentBox(0)
  assert.equal(g.activeCommentIdx.value, -1)
  for (const idx of [1, 2, 2]) {
    g.openDiffCommentBox(idx)
    g.diffCommentDraft.value = '检查' + idx
    g.submitDiffComment(idx)
  }
  assert.equal(g.commentsAtLine('a.ts', 1).length, 2)
  assert.equal(g.commentsAtLine('b.ts', 1).length, 0)
  g.removeDiffComment(g.diffComments.value[2].id)
  state.draft.value.text = '长'.repeat(4000)
  g.sendDiffCommentsToAgent()
  assert.equal(state.draft.value.text.length, 4000)
  assert.equal(g.diffComments.value.length, 2)
  assert.equal(commands.length, 0)
  state.draft.value.text = '原文'
  g.sendDiffCommentsToAgent()
  assert.match(state.draft.value.text, /原文.*a.ts.*检查1.*检查2/s)
  assert.equal(state.draft.value.write, false)
  assert.deepEqual(commands, [{ Action: 'closeReview' }])
})

test('冲突分析只填写草稿', async () => {
  const { g, state, commands } = await fixture()
  g.gitQuickStatus.value = { Conflicts: ['a.ts', 'b.ts'] }
  g.sendConflictsToAgent()
  assert.match(state.draft.value.text, /a.ts.*b.ts/s)
  assert.equal(state.draft.value.write, false)
  assert.deepEqual(commands, [{ Action: 'closeReview' }])
})

test('工作树审查、状态查询和暂存使用同一会话目录',async()=>{
  const {g,state,calls,commands}=await fixture(()=>({status:{IsRepo:true}}))
  const tree='D:/tasks/demo'
  state.active.value.WorktreeDir=tree
  await nextTick()
  assert.ok(calls.some(c=>c.path.includes('worktreeDir='+encodeURIComponent(tree))))
  await g.runGitRemoteOp('stageAll')
  assert.equal(calls.find(c=>c.path==='/api/git/op').body.worktreeDir,tree)
  assert.equal(commands.at(-1).Request.WorktreeDir,tree)
})

test('工作树推导、主树保护、移除及独立会话回调', async () => {
  const main = { IsMain: true, Path: 'D:\\src\\repo' }
  const wt = { IsMain: false, Path: 'D:\\src\\other', Branch: 'other' }
  for (const root of ['', 'D:\\trees']) {
    const { g, calls } = await fixture(() => [main, wt], root)
    await g.loadWorktrees()
    await g.removeWorktree(main)
    assert.equal(calls.length, 1)
    g.worktreeForm.value.branch = 'feat/demo'
    await g.submitCreateWorktree()
    assert.deepEqual(calls[1].body, { project: 'p', op: 'create', targetDir: (root || 'D:\\src') + '\\feat-demo', branch: 'feat/demo', newBranch: true })
    await g.removeWorktree(wt)
    assert.deepEqual(calls[3].body, { project: 'p', op: 'remove', targetDir: wt.Path })
    assert.equal(calls[4].method, 'GET')
    let created
    g.createWorktreeSession(wt, (...args) => { created = args })
    assert.deepEqual(created, ['p', wt.Path, wt.Branch])
  }
})

test('检查点比较保留双侧轮次，历史对照只读', async () => {
  const {g, commands} = await fixture()
  g.review.value = {Project:'p',Session:'s',Mode:'checkpoint',RoundID:'before',CompareID:'after',Token:'t',Files:[{Path:'a'}]}
  await g.openChanges('checkpoint','a','review','',true)
  assert.deepEqual(commands.at(-1).Review,{Project:'p',Mode:'checkpoint',Path:'a',RoundID:'before',CompareID:'after',Token:''})
  g.waiting.value=false
  await g.checkpointAction('fork')
  await g.compareCheckpoint('before','before')
  assert.equal(commands.length,1)
  await g.compareCheckpoint('before')
  assert.equal(commands.at(-1).Review.CompareID,undefined)
})

test('检查点恢复排除外部改动，预览变化或取消时不写盘', async () => {
  const {g, state, host, commands, prompts} = await fixture()
  state.active.value.WorktreeDir='D:/sample'
  g.review.value = {Project:'p',Session:'s',Mode:'checkpoint',RoundID:'r1',Token:'t',Path:'a',Checkpoints:[{ID:'r1',At:1000}],
    Files:[{Path:'a'}, {Path:'b',Blocked:'外部修改'}]}
  assert.deepEqual(g.restorable.value,['a'])
  g.checkpointPaths.value=['b']
  await g.checkpointAction('restore')
  assert.equal(prompts.length,0)
  g.checkpointPaths.value=['a']
  g.review.value={...g.review.value,Path:'b'}
  assert.deepEqual(g.checkpointPaths.value,['a'])
  host.confirm=()=>false
  await g.checkpointAction('restore')
  host.confirm=()=>{g.review.value={...g.review.value,Token:'new'};return true}
  await g.checkpointAction('restore')
  assert.deepEqual(g.checkpointPaths.value,[])
  assert.equal(commands.length,0)
  g.checkpointPaths.value=['a']
  host.confirm=()=>true
  await g.checkpointAction('restore')
  await g.checkpointAction('restore')
  assert.equal(commands.length,1)
  assert.deepEqual(commands[0],{Action:'checkpointAction',ID:'s',Request:{WorktreeDir:'D:/sample'},
    Review:{Mode:'checkpoint',Project:'p',RoundID:'r1',Token:'new',Path:'b',Op:'restore',Paths:['a']}})
  g.waiting.value=false
  await g.checkpointAction('fork')
  assert.equal(commands[1].Review.Op,'fork')
  assert.equal(commands[1].Review.Paths,undefined)
})

test('切换、文件预览及撤销绑定同一检查点', async () => {
  const { g, commands } = await fixture()
  await g.selectCheckpoint('chosen')
  Object.assign(g.review.value, { Mode: 'round', RoundID: 'chosen', Token: 'token' })
  await g.openChanges('round', 'a.ts')
  g.waiting.value = false
  g.confirming.value = 'token'
  await g.openChanges('round', 'a.ts', 'undoFile', 'wrong')
  assert.deepEqual(commands.map(c => c.Review.RoundID), ['chosen', 'chosen', 'chosen'])
  assert.equal(commands.at(-1).Review.Token, 'token')
})

test('并排差异对齐不等长替换，跨区块保持评注位置', async () => {
  const { g } = await fixture()
  g.review.value.Patch = 'diff --git a/a b/a\n@@ -1,3 +1,2 @@\n-a\n-b\n+c\n d\n@@ -9 +8,2 @@\n e\n+f\n'
  assert.deepEqual(g.diffRows.value, [[1], [2,4], [3,-1], [5,5], [6], [7,7], [-1,8]])
  g.openDiffCommentBox(3)
  g.diffCommentDraft.value = '检查删除'
  g.diffLayout.value = 'inline'
  g.submitDiffComment(3)
  assert.equal(g.commentsAtLine('a.ts', '旧2')[0].code, '-b')
  assert.deepEqual(g.diffRows.value[0], [1])
  g.diffLayout.value = 'raw'
  assert.deepEqual(g.diffRows.value[0], [0])
})

test('单侧文件默认单栏，非文本差异保留说明', async () => {
  const { g } = await fixture()
  for (const patch of ['@@ -0,0 +1 @@\n+x', '@@ -1 +0,0 @@\n-x']) {
    g.review.value.Patch = 'diff --git a/after/file b/after/file\n' + patch
    assert.equal(g.splitDiff.value, false)
    assert.deepEqual(g.diffRows.value, [[1], [2]])
  }
  g.review.value.Patch = 'Binary files differ'
  assert.deepEqual(g.diffRows.value, [[0]])
})

test('目录折叠按路径隔离，筛选与平铺保留同名文件及原始路径', async () => {
  const { g } = await fixture()
  const paths = ['a.ts', 'src/ui/a.ts', 'src/b.ts', 'test/ui/a.ts']
  g.review.value.Files = paths.map(Path => ({ Path, Kind: 'M' }))
  assert.equal(g.reviewRows.value[0].count, 2)
  assert.equal(g.reviewRows.value[2].depth, 2)
  g.toggleDirectory('src/ui/')
  assert.deepEqual(g.reviewRows.value.filter(r => r.file).map(r => r.path), ['src/b.ts', 'test/ui/a.ts', 'a.ts'])
  g.findPath.value = 'UI/A'
  assert.deepEqual(g.reviewRows.value.map(r => r.path), ['src/ui/a.ts', 'test/ui/a.ts'])
  g.findPath.value = ' .\\SRC\\ui\\a.ts '
  assert.deepEqual(g.reviewRows.value.map(r => r.path), ['src/ui/a.ts'])
  g.findPath.value = ''
  assert.equal(g.reviewRows.value[1].folded, true)
  g.groupByDirectory.value = false
  assert.deepEqual(g.reviewRows.value.map(r => r.path), paths)
  g.groupByDirectory.value = true
  g.review.value.Mode = 'index'
  await nextTick()
  assert.equal(g.reviewRows.value[1].folded, false)
})

test('Git 预读随窗口可见性启停并绑定工作树', async () => {
  const clock={document:{hidden:false},EventSource:class {},clearTimeout(){}}
  const {g,state,commands}=await fixture(()=>({IsRepo:true}), '', clock)
  const settle=()=>new Promise(resolve=>setImmediate(resolve))
  await settle()
  assert.equal(commands.at(-1).Action,'watchGit')
  clock.document.hidden=true
  g.syncGitVisibility()
  state.active.value.WorktreeDir='tree'
  await settle()
  assert.equal(commands.at(-1).Action,'pauseGit')
  clock.document.hidden=false
  g.syncGitVisibility()
  await settle()
  assert.equal(commands.at(-1).Action,'watchGit')
  assert.equal(commands.at(-1).Request.WorktreeDir,'tree')
})

test('Git 重开立即展示上次差异，后台确认前不得写入', async () => {
  const {g,commands,state}=await fixture()
  g.review.value.Git.Stamp='old'
  g.closeChanges()
  await g.openChanges('work')
  assert.match(g.review.value.Patch,/new/)
  assert.equal(g.review.value.Git.Stamp,'')
  assert.equal(g.review.value.Busy,true)
  await g.gitAction('stage')
  assert.equal(commands.at(-1).Action,'review')
  state.active.value.WorktreeDir='other'
  g.closeChanges()
  await g.openChanges('work')
  assert.equal(g.review.value.Patch,'')
})

test('Git 分支与历史仅在展开时请求',async()=>{
  const {g,commands}=await fixture()
  g.toggleGitDetail('history')
  assert.equal(commands.at(-1).Review.Detail,'history')
  g.waiting.value=false
  g.toggleGitDetail('history')
  assert.equal(commands.length,1)
  g.toggleGitDetail('branch')
  assert.equal(commands.at(-1).Review.Detail,'branch')
  assert.equal(g.waiting.value,true)
  g.review.value.Busy=true
  g.toggleGitDetail('branch')
  assert.equal(g.gitPanel.value,'')
  assert.equal(commands.length,2)
})

test('编译并渲染真实审查模板', async () => {
  const template = require('node:fs').readFileSync(require.resolve('./review_overlay.html'), 'utf8')
  const render = new Function('Vue', compile(template, { mode: 'function', prefixIdentifiers: true }).code)(vue)
  const { g } = await fixture()
  g.prInfo.value = { GHAvailable: false }
  g.review.value.Files = [{ Path: 'src/a.ts', Kind: 'M', Counted: true, Added: 2, Removed: 1 }]
  const view = () => renderToString(vue.createSSRApp({ render, setup: () => ({
    ...g, project: null, hasFork: false, globalSettings: { git: {} },
  }) }))
  const html = await view()
  assert.doesNotMatch(html, /未检测到 GitHub CLI|新建并切换|丢弃修改|<code>@@/)
  assert.match(html, /hunkRule/)
  g.gitPanel.value = 'branch'
  const branch = await view()
  assert.match(branch, /新建并切换/)
  assert.doesNotMatch(branch, /reviewGrid|patchCanvas/)
  g.gitPanel.value = 'pr'
  assert.match(await view(), /未检测到 GitHub CLI/)
  g.gitPanel.value = ''
  assert.match(await view(), /patchCanvas/)
  assert.doesNotMatch(html, /文件操作/)
  assert.match(html, /差异原文/)
  g.gitMenu.value = 'repo'
  assert.match(await view(), /PR 与检查/)
  assert.match(html, /会话快照/)
  assert.match(html, /folderRow/)
  assert.match(html, /src\/a.ts · 修改/)
  assert.match(html, /仓库操作/)
  assert.match(html, /diffPair/)
  assert.match(html, /<code>old<\/code>/)
  assert.match(html, /<code>new<\/code>/)
  g.review.value.Patch = '@@ -1 +1 @@\n-前😀后\n+前😁后\n'
  assert.match(await view(), /<code>前<mark>😁<\/mark>后/)
  g.diffLayout.value = 'inline'
  assert.match(await view(), /<code>-前<mark>😀<\/mark>后/)
  g.diffLayout.value = 'raw'
  const raw = await view()
  assert.match(raw, /<code>@@ -1/)
  assert.doesNotMatch(raw, /<mark>|hunkRule/)
})

test('Git 三栏合并保留上下文和换行，所有冲突均处理后才保存',async()=>{
 const text='head\r\n<<<<<<< HEAD\r\na\r\n||||||| base\r\nx\r\n=======\r\nb\r\n>>>>>>> upstream\r\nmid\r\n<<<<<<< HEAD\r\nc\r\n=======\r\nd\r\n>>>>>>> upstream\r\n'
 const {g,calls}=await fixture(()=>({text,stamp:'v'}))
 await g.openMerge('a.ts')
 const [a,b]=g.mergeDraft.value.blocks
 assert.equal(a.leftName,'HEAD')
 assert.equal(b.rightName,'upstream')
 assert.equal(a.left,'a\r\n')
 assert.equal(a.right,'b\r\n')
 Object.assign(a,{done:true,result:'edit'})
 await g.saveMerge()
 assert.equal(calls.length,1)
 Object.assign(b,{done:true,result:b.right})
 await g.saveMerge()
 assert.equal(calls[1].body.result,'head\r\nedit\r\nmid\r\nd\r\n')
})

test('同一会话切换工作树时隔离冲突草稿和差异评注', async () => {
  const text = '<<<<<<< HEAD\na\n=======\nb\n>>>>>>> feature branch'
  const {g,state,calls} = await fixture(() => ({text,stamp:'v'}))
  await g.openMerge('a.ts')
  assert.equal(g.mergeBlock.value.rightName,'feature branch')
  Object.assign(g.mergeBlock.value,{done:true,result:'a'})
  g.diffCommentDraft.value = '仅属于原目录'
  state.active.value.WorktreeDir = 'D:/trees/demo'
  assert.equal(g.mergeDraft.value,null)
  assert.equal(g.diffCommentDraft.value,'')
  await g.saveMerge()
  assert.equal(calls.filter(c => c.path === '/api/git/conflict').length,1)
})

test('Git 右键暂存等待目标文件凭据，原文件不受影响',async()=>{
 const {g,commands}=await fixture()
 await g.stageFromMenu('b.ts')
 assert.equal(commands[0].Review.Path,'b.ts')
 g.review.value={...g.review.value,Path:'b.ts',Git:{Stamp:'b'}}
 g.waiting.value=false
 await new Promise(resolve=>setImmediate(resolve))
 assert.equal(commands.at(-1).Review.Op,'stage')
 assert.equal(commands.at(-1).Review.Stamp,'b')
})

test('工作树标记未关联的临时目录并保护已绑定会话',async()=>{
 const wt={Path:'D:/trees/demo-dd-18-abcdef',Branch:'feat/dd-18-abcdef'}
 const {g,state,calls}=await fixture(()=>[wt])
 await g.loadWorktrees()
 assert.equal(g.worktreeState(wt),'未关联会话')
 state.sessions={value:[{WorktreeDir:wt.Path.toUpperCase(),Status:'进行中'}]}
 assert.equal(g.worktreeState(wt),'会话使用中')
 await g.removeWorktree(wt)
 assert.equal(calls.length,1)
})
