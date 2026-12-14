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
  return {vm, actions, push}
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
