// 从本轮路径匹配局部回归组。可独立运行，不依赖模型或远程服务。
const fs=require('node:fs')
const path=require('node:path')
const {execFileSync,spawnSync}=require('node:child_process')
const root=__dirname
const groups=[
  [/^workflow|^workbench\/(styles\/)?workflow/,['WorkflowPlan','WorkflowApply','ReplyGuidance'],'需求管理|项目偏好只记录|并行开发随首次发送'],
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
    if(/^[\w-]+\.go$/.test(file) && (!found || file.endsWith('_test.go'))){
      const source=path.join(root,file.replace(/(_test)?\.go$/,'_test.go'))
      if(fs.existsSync(source))for(const [,name] of fs.readFileSync(source,'utf8').matchAll(/^func Test(\w+)\(/gm)){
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
  const emptyNode=bin===process.execPath && !/^# Subtest: (?!.*\.test\.cjs\s*$)/m.test(output)
  if(result.status!==0 || emptyNode || /\[no tests to run\]|^# pass 0$|^ℹ pass 0$/m.test(output)){
    console.error(output)
    process.exitCode=1
  }else console.log(output.split(/\r?\n/).filter(line=>/^(ok\s|[#ℹ] (fail|duration_ms))/.test(line) && !line.endsWith('.test.cjs')).join('\n'))
}
// 默认仅执行命中的局部组，保留未映射路径供人工补测。
function main(files){
  const {go,node,missing}=select(files.length?files:changed())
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
