const test = require('node:test')
const assert = require('node:assert/strict')
const {select} = require('./regression.cjs')

test('显式回归组与同名 Go 测试取并集，排除真实 CLI 集成', () => {
  for (const [file, group, local] of [
    ['agents.go','ReplyGuidance','AgentIsolation'],
    ['dashboard.go','WorkflowPlan','DashboardEvents'],
    ['codex_server.go','AgentValidation','LocalAttachments'],
  ]) {
    const {go} = select([file])
    assert.ok(go.includes(group))
    assert.ok(go.includes(local), file)
    assert.ok(!go.some(name => ['AgentCLIHelp','LocalCodexHandshake','CodexLocalThread'].includes(name)))
  }
})

test('服务回归覆盖轮询、节能、乱序快照及日志恢复', () => {
  const {node} = select(['workbench/services.ts'])
  const pattern = new RegExp(node.join('|'))
  for (const name of ['服务卡片展示依赖','空闲态停止桌面轮询','服务快照乱序','SSE 日志流在窗口隐藏']) {
    assert.match(name, pattern)
  }
})
