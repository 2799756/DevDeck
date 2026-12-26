// 从本轮路径匹配局部回归组。可独立运行，不依赖模型或远程服务。
const fs=require('node:fs')
const path=require('node:path')
const {execFileSync,spawnSync}=require('node:child_process')
const root=__dirname
// 真机 CLI 测试单独按需运行，不能因修改同名源码而启动。
const integration=new Set(['AgentCLIHelp','LocalCodexHandshake','CodexLocalThread'])
const groups=[
  [/^chat_preview(_test)?\.go$|^workbench\/(browser\.ts|browser_pane\.html|styles\/browser\.css)$/,['ChatDemo','ChatPreview','ChatSVGPreview','SplitObserve'],'聊天 HTML|聊天文件|右侧内置浏览器'],
  [/^remote_.*\.go$|^workbench\/(remoteSettings\.ts|remote_settings\.html|mobile\/)/,['Remote.*','SplitObserve'],'手机控制'],
  [/^(project|scripts|process)\.go$/,['RestartConfigChange','Lifecycle','ScriptSyncRelease','ConfigAndScriptSync'],''],
  [/^history_(db|page)\.go$|^workbench\/(historyPages\.ts|styles\/chat-tools\.css)$/,['HistoryPage.*'],'历史分页|长对话|搜索循环跳转'],
  [/^workbench\/composer\.html$/,[],'供应商首次使用'],
  [/^workbench\/(serviceOverview\.ts|service_overview\.html|styles\/services\.css)$/,[],'服务总览|服务卡片|细粒度操作锁'],
  [/^workbench\/terminalHistory\.ts$/,[],'终端历史'],
  [/^automation|^workbench\/automation\./,['Automation.*'],'自动化任务'],
  [/^checkpoint|^(review_controller|git_review)\.go$|^workbench\/(git|review_overlay)\./,['Checkpoint.*','MultiRoundCheckpoints','RoundReversal','ReviewSymlink','ReviewPrivacy','MixedEditsPreventUndo','TrimReviewPatch','CloseReviewDuringWrite','ReviewWorkspaceUpdate'],'检查点'],
  [/^workbench\/(styles\/)?desk\./,['ObserveSubtask','SplitObserve'],'分屏与标注'],
  [/^project\.go$/,['ProjectOrderAndDetect','ProjectManagementStage1','DesktopIsolation'],''],
  [/^(desktop|metrics)\.go$/,['DesktopIsolation','WaitReady.*'],'服务快照|空闲态停止桌面轮询'],
  [/^workbench\/(services|types)\.ts$/,[],'服务快照|服务总览|服务卡片|细粒度操作锁|空闲态停止桌面轮询|SSE 日志流|统一观测区|项目终端|双栏日志'],
  [/^workflow|^workbench\/(styles\/)?workflow/,['Workflow.*','ReplyGuidance'],'需求管理|项目偏好只记录|并行开发随首次发送'],
  [/^(agents|agent_history|chat_title|codex_verification|codex_server)\.go$/,['ReplyGuidance','AgentValidation','CodexVerification.*'],'Codex 测试失败|侧栏收尾'],
  [/^parallel_/,['Parallel.*'],'工作树准备|工作树直接应用|工作树冲突|并行开发随首次发送'],
  [/^workbench\/(chat|panel|composer|types|session_list|services|verification)\./,[],'需求管理|并行开发随首次发送|Codex 测试失败|新会话优先采用项目模型'],
  [/^workbench\/(settings|settings_modal)\./,[],'设置搜索|设置支持'],
  [/^workbench\/(git|review_overlay)\./,[],'工作树标记|工作树推导|工作树冲突|提交图|上游合并|批量与远端'],
  [/^workbench\/format\./,[],'Markdown|流式|代码围栏'],
  [/^workbench\/(usage|account_list|agentHub)\./,[],'账号偏好|额度|用量'],
  [/^dashboard\.go$/,['DashboardProjectRoutes','WorkflowPlan'],''],
]
// 未提供路径时同时考虑暂存、工作区和新增文件。
function changed(){
  return [['diff','--name-only','-z','HEAD','--'],['ls-files','-z','--others','--exclude-standard']].flatMap(args=>
    execFileSync('git',args,{cwd:root,encoding:'utf8'}).split('\0').filter(Boolean))
}
// 精确匹配同名测试文件的顶层用例，避免误触全仓测试。
function select(files){
  const go=new Set(), node=new Set(), missing=[]
  for(const input of files){
    const file=path.relative(root,path.resolve(root,input)).replaceAll('\\','/')
    let found=false
    for(const [pattern,names,terms] of groups)if(pattern.test(file)){
      found=true
      names.forEach(name=>go.add(name))
      if(terms)node.add(terms)
    }
    if(/^[\w-]+\.go$/.test(file)){
      const source=path.join(root,file.replace(/(_test)?\.go$/,'_test.go'))
      if(fs.existsSync(source))for(const [,name] of fs.readFileSync(source,'utf8').matchAll(/^func Test(\w+)\(/gm)){
        if(integration.has(name))continue
        found=true
        go.add(name)
      }
    }
    if(!found && /\.(go|ts|cjs|html)$/.test(file))missing.push(file)
  }
  return {go:[...go],node:[...node],missing}
}
// 透传失败退出码，禁止将没有匹配到用例的执行报告为通过。
function run(bin,args){
  const result=spawnSync(bin,args,{cwd:root,encoding:'utf8',windowsHide:true,maxBuffer:16<<20})
  if(result.error)throw result.error
  const output=result.stdout+result.stderr
  const emptyNode=bin===process.execPath && args.includes('--test') && !/^# Subtest: (?!.*\.test\.cjs\s*$)/m.test(output)
  if(result.status!==0 || emptyNode || /\[no tests to run\]|^# pass 0$|^ℹ pass 0$/m.test(output)){
    console.error(output)
    process.exitCode=1
  }else console.log(output.split(/\r?\n/).filter(line=>/^(ok\s|[#ℹ] (pass|fail|duration_ms))/.test(line) && !line.includes('# SKIP') && !line.endsWith('.test.cjs')).join('\n'))
}
// 默认仅执行命中的局部组，保留未映射路径供人工补测。
function main(files){
  const paths=files.length?files:changed()
  const sources=paths.filter(file=>!/^regression(\.test)?\.cjs$/.test(path.relative(root,path.resolve(root,file))))
  if(sources.length!==paths.length){
    run(process.execPath,['--test','--test-reporter=tap','regression.test.cjs'])
    if(!sources.length)return
  }
  const mobile=sources.some(file=>path.relative(root,path.resolve(root,file)).replaceAll('\\','/').startsWith('workbench/mobile/'))
  if(mobile){
    run(process.execPath,['workbench/mobile/build.cjs'])
    run(process.execPath,['--test','--test-reporter=tap','workbench/mobile/mobile.browser.test.cjs'])
  }
  const {go,node,missing}=select(sources)
  if(missing.length)console.warn('未映射，需另选相关测试：'+missing.join('、'))
  if(!go.length&&!node.length){console.warn('没有匹配的回归组');process.exitCode=2;return}
  if(go.length){
    const local=path.join(root,'.tools/go/bin/go.exe')
    console.log('Go 回归：'+go.join('、'))
    run(fs.existsSync(local)?local:'go',['test','-run','^Test('+go.join('|')+')$','.'])
  }
  if(node.length){
    console.log('前端回归：'+node.join('、'))
    run(process.execPath,['--test','--test-reporter=tap','--test-name-pattern='+node.join('|'),'workbench/panel.test.cjs','workbench/git.test.cjs','workbench/format.test.cjs'])
  }
}
if(require.main===module)main(process.argv.slice(2))
module.exports={select}
