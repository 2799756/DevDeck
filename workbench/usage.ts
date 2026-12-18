import type { createSettings } from './settings'
import type { createApi } from './api'
import { agentMeta, formatModelName } from './format'
import { computed, ref, watch } from 'vue'
import type { DailyBucket, Stat, Quota, CLIDiagnostic, ProjectRuleFile, ProjectSettingsPayload } from './types'
import { formatCompactTokens } from './api'
import type { PanelState } from './panel'

// OpenAI 标准 API 每百万 Token 美元价，依次为输入、输出、缓存读取。
// https://developers.openai.com/api/docs/pricing/
const codexRates = new Map<string, [number, number, number]>([
  ['gpt-6.3-astra', [8, 40, 0.4]],
  ['gpt-6.2-sol', [2, 10, 0.1]],
  ['gpt-6.1-terra', [1, 5, 0.05]],
  ['gpt-6-luna', [0.1, 0.5, 0.01]],
  ['gpt-5.5', [5, 30, 0.5]],
  ['gpt-5.4', [2.5, 15, 0.25]],
  ['gpt-5.4-mini', [0.75, 4.5, 0.075]],
  ['gpt-5.4-nano', [0.2, 1.25, 0.02]],
  ...['gpt-5.3-codex','gpt-5.2-codex','gpt-5.2'].map(id => [id, [1.75, 14, 0.175]] as [string, [number,number,number]]),
  ...['gpt-5.1-codex-max','gpt-5.1-codex','gpt-5.1','gpt-5-codex','gpt-5'].map(id => [id, [1.25, 10, 0.125]] as [string, [number,number,number]]),
  ['gpt-5.1-codex-mini', [0.25, 2, 0.025]],
  ['gpt-5-mini', [0.25, 2, 0.025]],
])

// 日汇总无法拆分已上报费用对应的 Token，仅估算完全未上报费用的记录。
function estimateCost(r: Pick<DailyBucket,'Agent'|'Model'|'Costs'|'Known'|'Input'|'Output'|'Cache'>) {
  if (r.Agent !== 'Codex' || r.Costs || !r.Known) return
  const rates = codexRates.get(r.Model?.toLowerCase().replace(/^openai\//,'').replace(/-\d{4}-\d{2}-\d{2}$/,''))
  const {Input, Output, Cache = 0} = r
  if (!rates || !(Input + Output > 0) || Cache < 0 || Cache > Input || Output < 0) return
  const [input, output, cached] = rates
  return ((Input - Cache) * input + Output * output + Cache * cached) / 1_000_000
}

// 按当前筛选条件计算用量和模型选项。
export function createUsage(state: PanelState, api: ReturnType<typeof createApi>, settings: ReturnType<typeof createSettings>) {
  const {
    saved, current, active, draft, models,
    stars, agy, command,
  } = state

  const dailyBuckets = ref<DailyBucket[]>([])
  const weekTokens = ref<number[]>([])
  const runningAgents = computed(()=>saved.value.filter(s=>s.Status==='进行中').length)
  const rows = ref<Stat[]>([])
  const limits = ref<Quota[]>([])
  const profileLimits = ref<Record<string,Quota[]>>({})
  // ============ 用量中心 ============
  const dashboard = ref(false)
  const usageTab = ref('概览')
  const checking = ref(false)
  const range = ref('本月')
  const provider = ref('')
  const scope = ref('')
  const modelFilter = ref('')
  const providers = computed(() => new Set(saved.value.map(s => s.ID)))
  // 多 Agent 协作时只展示主 Agent 的上下文。
  const activeStats = computed(() => active.value?.Stats?.filter(s=>!s.Agent || s.Agent===active.value?.Lead) ?? [])
  const lastCall = computed(() => activeStats.value.at(-1))

  const agentHubOpen=ref(false), diagnostics=ref<CLIDiagnostic[]>([]), missing=ref<string[]>([])
  const modelSearch=ref<Record<string,string>>({})
  const {globalSettings,persistSettings}=settings
  // 旧 agy 将推理等级拼在模型 id 末尾，仅拆分当前目录明确支持的组合。
  function modelSelection(agent:string, model='', effort='') {
    const catalog=state.agyCatalog.value
    if(agent!=='Antigravity' || !catalog?.Models?.length) return {model,effort}
    const i=model.lastIndexOf('-')
    if(i>0 && !catalog.Models.includes(model)){
      const base=model.slice(0,i), level=model.slice(i+1)
      const levels=catalog.Efforts?.[base]
      if(catalog.Models.includes(base) && levels?.includes(level)){
        model=base
        if(!levels.includes(effort))effort=level
      }
    }
    if(effort && (model==='' || catalog.Models.includes(model)) && !catalog.Efforts?.[model]?.includes(effort))effort=''
    return {model,effort}
  }
  // 偏好随下次设置保存迁移，不为一次目录查询改写用户配置文件。
  function globalDefault(agent:string) {
    const pref=globalSettings.value.agent
    return modelSelection(agent,pref.defaultModels[agent],pref.defaultEfforts[agent])
  }
  const {apiRequest,showToast}=api
  const rules=ref<ProjectRuleFile[]>([]), ruleStatus=ref('')
  let ruleRequest=0
  // 只显示本次打开的项目规则，忽略过期响应。
  async function loadRules(id:string){
    const seq=++ruleRequest
    rules.value=[]
    ruleStatus.value='规则检测已关闭'
    if(!id || !globalSettings.value.context.detectRuleFiles) return
    ruleStatus.value='正在检测…'
    try {
      const files=state.mockHost ? [] : await apiRequest<ProjectRuleFile[]>('/api/projects/'+encodeURIComponent(id)+'/rules')
      if(seq!==ruleRequest) return
      rules.value=files??[]
      ruleStatus.value=rules.value.length?'原生 CLI 自动加载，不重复注入':'未检测到规则文件'
    } catch { if(seq===ruleRequest) ruleStatus.value='规则文件读取失败' }
  }
  const contextMeter=computed(()=>{
    const used=lastCall.value?.ContextUsed??0, size=lastCall.value?.ContextSize??0
    const percent=size>0?used*100/size:0
    const {warn70,warn85,warn95}=globalSettings.value.context
    const level=percent>=warn95?3:percent>=warn85?2:percent>=warn70?1:0
    return {used,size,remaining:Math.max(0,size-used),percent:Math.floor(percent),
      tier:['','tier70','tier85','tier95'][level],warning:['','关注','建议压缩','临近上限'][level]}
  })
  const compactions=computed(()=>[...(active.value?.Compactions??[])].reverse())
  const compactSaved=computed(()=>compactions.value.reduce((n,c)=>n+c.Saved,0))
  const attachmentCount=computed(()=>(draft.value?.images.length??0)+(draft.value?.files.length??0))
  // 消耗预警始终按本机全部项目统计，不受报表筛选影响。
  const spending=computed(()=>{
    const now=new Date(), start=new Date(now.getFullYear(),now.getMonth(),1).getTime()
    const today=now.setHours(0,0,0,0)
    let tokens=0, usd=0
    const agents=new Set<string>()
    for(const b of dailyBuckets.value){
      const date=new Date(b.Date+'T00:00:00').getTime()
      if(date>=start && date<=today) usd+=b.USD||0
      if(date===today){tokens+=b.Total||0; if(b.Total>0 || b.USD>0) agents.add(b.Agent)}
    }
    let recentUSD=0
    for(const s of saved.value) for(const st of s.Stats??[]){
      if(st.At>=start) recentUSD+=st.USD??0
      if(st.At>=today && (st.Tokens?.totalTokens || st.USD)) agents.add(st.Agent)
    }
    return {tokens,usd:Math.max(usd,recentUSD),agents}
  })
  // 缺失官方数据时不推算额度。
  function validQuota(q:Quota){return Number.isFinite(q.Remaining)&&q.Remaining>=0&&q.Remaining<=100}
  const knownLimits=computed(()=>limits.value.filter(validQuota))
  // 按当前账号隔离额度，未上报时展示会话内已记录的消耗。
  function composerUsage(defaultProfile:string) {
    const agent=active.value?.Lead, profile=active.value?.Profile
    const separate=agent==='Codex' && profile && profile!==defaultProfile
    const source=separate ? profileLimits.value[profile] ?? [] : limits.value
    const windows=source.filter(q=>q.Agent===agent && validQuota(q)).map(q=>{
      const reset=new Date(q.Reset)
      const time=q.Reset>0 && Number.isFinite(reset.getTime())
        ? reset.toLocaleString('zh-CN',{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}) : ''
      return {name:q.Name, remaining:Math.round(q.Remaining*10)/10, time,
        low:q.Remaining<=globalSettings.value.usage.quotaLowPercent}
    })
    const tokens=activeStats.value.reduce((sum,s)=>sum+(s.Tokens?.totalTokens??0),0)
    // 底栏显示当前账号最紧张的周期，中转会话不借用官方账号余量。
    const quota = !active.value?.RelayID && windows.length ? {
      remaining: Math.min(...windows.map(q=>q.remaining)),
      low: windows.some(q=>q.low),
      title: [agent+' · 剩余额度', ...windows.map(q=>q.name+' '+q.remaining+'%'+(q.time?' · '+q.time+' 重置':''))].join('\n'),
    } : null
    return {windows, quota, tokens:tokens?formatCompactTokens(tokens):'', refresh:agent==='Antigravity'||(agent==='Codex'&&!separate)}
  }
  const quotaForecast=computed(()=>knownLimits.value.filter(q=>q.Reset>Date.now()&&spending.value.agents.has(q.Agent))
    .map(q=>q.Agent+' '+q.Name+' 余 '+q.Remaining+'%，距重置约 '+Math.ceil((q.Reset-Date.now())/60000)+' 分钟').join(' · '))
  // 根据目录数据生成选择器和管理中心共用的能力标签。
  function modelInfo(a:string,id:string){
    const m=a==='Codex'?models.value.find(m=>m.Model===id):undefined
    const size=m?.ContextWindow||m?.ContextSize||rows.value.find(r=>r.Agent===a && r.Model===id && r.ContextSize>0)?.ContextSize
    return {id,label:formatModelName(id,a),image:a==='Antigravity'?!!state.agyCatalog.value?.Image:!!m?.InputModalities?.includes('image'),
      fast:!!(m?.ServiceTiers?.some(t=>['fast','priority'].includes(t.ID))||m?.AdditionalSpeedTiers?.includes('fast')),
      context:size?formatCompactTokens(size):''}
  }
  // 为跨提供商搜索复用模型名称和能力信息。
  const pickerQuery = ref('')

  // 忽略版本分隔符，优先精确和前缀匹配，未搜索时按收藏和最近使用分组。
  function modelGroups(a:string, query = modelSearch.value[a] || ''){
    const normalize=(s:string)=>s.toLowerCase().replace(/[\s._-]+/g,'')
    const needle=normalize(query)
    const list=choices(a).map(id=>modelInfo(a,id))
    if(query.trim()){
      const items=list.map(m=>{
        const names=[normalize(m.id),normalize(m.label)]
        return {m,rank:Math.min(...names.map(n=>n===needle?0:n.startsWith(needle)?1:n.includes(needle)?2:3))}
      }).filter(x=>needle && x.rank<3).sort((x,y)=>x.rank-y.rank).map(x=>x.m)
      return [{title:items.length?'':'没有匹配的模型',items}]
    }
    const recent=[...new Set((globalSettings.value.agent.recentModels[a]??[]).map(id=>modelSelection(a,id).model))]
    const rest=list.filter(m=>!favorite(a,m.id))
    return [
      {title:'★ 收藏模型',items:list.filter(m=>favorite(a,m.id))},
      {title:'最近使用',items:recent.flatMap(id=>rest.filter(m=>m.id===id))},
      {title:'全部可用',items:rest.filter(m=>!recent.includes(m.id))},
    ].filter(g=>g.items.length)
  }
  // 记录每个 Agent 最近五个非空选择。
  function rememberModel(a:string,id:string){
    const recent=globalSettings.value.agent.recentModels
    if(!id || recent[a]?.[0]===id) return
    recent[a]=[...new Set([id,...(recent[a]??[]).map(m=>modelSelection(a,m).model)])].slice(0,5)
    void persistSettings()
  }
  // 默认值只提供当前模型可用的等级。
  function effortOptions(a:string,id:string){
    if(a==='Antigravity') return state.agyCatalog.value?.Efforts?.[id] ?? []
    if(a!=='Codex') return ['low','medium','high','xhigh','max']
    return models.value.find(m=>m.Model===id)?.SupportedReasoningEfforts?.map(e=>e.ReasoningEffort)??[]
  }
  // 查看当前项目的显式模型覆盖。
  const projectDefaultModel=(a:string)=>modelSelection(a,state.project.value?.DefaultModels?.[a]).model
  // 查看当前项目的显式等级覆盖。
  const projectDefaultEffort=(a:string)=>modelSelection(a,state.project.value?.DefaultModels?.[a],state.project.value?.DefaultEfforts?.[a]).effort
  const agentHubCards=computed(()=>['Codex','Claude Code','Antigravity'].map(name=>{
    const d=diagnostics.value.find(d=>d.Agent===name)
    const installed=d?.Installed??(missing.value.includes(name)?false:undefined)
    const quotas=knownLimits.value.filter(q=>q.Agent===name)
    const error=d?.Error||(name==='Codex'?state.modelError.value:name==='Antigravity'?state.agyError.value:'')
    const model=globalDefault(name).model
    return {name,installed,version:d?.Version,vendor:agentMeta(name).vendor,path:d?.Path,serviceHost:d?.ServiceHost,accountHint:d?.AccountHint,error,
      advice:d?.Advice||(installed===false?'请安装官方 CLI 并检查 PATH':error?'检查 CLI 登录和网络连接后重新诊断':''),
      installedLabel:installed===undefined?'未知':installed?'已安装':'未安装',versionLabel:d?.Version||'未知',
      badgeClass:installed===false?'err':!d?'unknown':d.Compatible?'ok':'warn',
      statusLabel:installed===false?'未安装':!d?'待诊断':d.Compatible?'兼容':'请检查版本',
      loginLabel:d?.LoginStatus==='ready'?'已登录':d?.LoginStatus==='unauthenticated'?'未登录':'状态未知',
      quotaText:quotas.map(q=>q.Name+' 剩余 '+q.Remaining+'%').join(' · '),
      quotaPercent:quotas.length?Math.min(...quotas.map(q=>q.Remaining)):null,
      models:choices(name).map(id=>modelInfo(name,id)),efforts:effortOptions(name,model),
      projectEfforts:effortOptions(name,projectDefaultModel(name)||model)}
  }))
  // 官方额度查询要求先启用统计，月度预警也需要完整日汇总。
  const monthlyReporting=computed(()=>globalSettings.value.usage.monthlyUSDWarn>0)
  watch([agentHubOpen,monthlyReporting],([hub,monthly])=>{
    if(!dashboard.value) void command(hub||monthly?'usage':'hideUsage')
  },{flush:'sync'})
  // 刷新当前账号的模型列表，避免默认目录的旧数据掩盖新结果。
  async function refreshAgentHub(profile='',agent='Codex'){
    if(agent==='Antigravity')await command('refreshAgyModels')
    else if(profile)await command('instanceModels',0,{Profile:profile})
    else await command('models')
    await command('refreshUsage')
  }
  // 打开时只请求缺失的模型目录。
  function openAgentHub(){
    agentHubOpen.value=true
    if(!models.value.length || !agy.value.length) void command('models')
  }
  // 写入全局偏好，模型切换时清除旧等级。
  async function setGlobal(a:string,value:string,model:boolean){
    const agent=globalSettings.value.agent
    const oldModel=agent.defaultModels[a], oldEffort=agent.defaultEfforts[a]
    agent.defaultModels[a]=model?value:globalDefault(a).model
    agent.defaultEfforts[a]=model?'':value
    if(!await persistSettings()){
      agent.defaultModels[a]=oldModel
      agent.defaultEfforts[a]=oldEffort
    }
  }
  let projectQueue=Promise.resolve()
  // 串行读取完整项目后只修改目标偏好，避免覆盖其他属性。
  function setProject(a:string,value:string,model:boolean){
    const id=state.project.value?.ID
    if(!id) return
    projectQueue=projectQueue.then(async()=>{
      const p=state.projects.value.find(p=>p.ID===id)
      if(!p) return
      const detail=state.mockHost?undefined:(await apiRequest<ProjectSettingsPayload>('/api/projects/'+encodeURIComponent(id))).project
      const defaultModels={...(detail?detail.defaultModels:p.DefaultModels)}
      const defaultEfforts={...(detail?detail.defaultEfforts:p.DefaultEfforts)}
      defaultModels[a]=model?value:modelSelection(a,defaultModels[a]).model
      defaultEfforts[a]=model?'':value
      if(detail) await apiRequest('/api/projects/save','POST',{project:{...detail,defaultModels,defaultEfforts}})
      const current=state.projects.value.find(p=>p.ID===id)
      if(current) Object.assign(current,{DefaultModels:defaultModels,DefaultEfforts:defaultEfforts})
    }).catch(err=>{showToast('保存项目偏好失败：'+err)})
    return projectQueue
  }
  watch(()=>globalSettings.value.usage.defaultRange,v=>{range.value=v})
  // 顶栏实时用量摘要：直接聚合本地会话今日 Token/费用、当前上下文占比及已知最低额度，无需额外轮询。
  const topUsage = computed(() => {
    const start = new Date()
    start.setHours(0, 0, 0, 0)
    const cutoff = start.getTime()
    let knownCalls=0
    let calls = 0
    let tokens = 0
    let usd = 0
    let hasUsd = false
    for (const s of saved.value) {
      if(s.Today){
        if(s.Today.Start===cutoff){
          calls+=s.Today.Calls
          knownCalls+=s.Today.Known
          tokens+=s.Today.Tokens
          if(s.Today.HasUSD){hasUsd=true;usd+=s.Today.USD}
        }
        continue
      }
      for (const st of s.Stats || []) {
        if (st.At >= cutoff) {
          calls++
          if(st.Tokens){knownCalls++;tokens+=st.Tokens.totalTokens}
          if (st.USD != null) {
            usd += st.USD
            hasUsd = true
          }
        }
      }
    }
    const ctx = contextMeter.value.percent
    const minQuota = knownLimits.value.length ? Math.round(Math.min(...knownLimits.value.map(q => q.Remaining))) : null
    const {dailyTokenWarn,monthlyUSDWarn,quotaLowPercent}=globalSettings.value.usage
    tokens=Math.max(tokens,spending.value.tokens,weekTokens.value[6]??0)
    const warning=[
      dailyTokenWarn>0 && tokens>=dailyTokenWarn ? '今日 Token 累计消耗 '+tokens.toLocaleString()+'，已达到预警值':'',
      monthlyUSDWarn>0 && spending.value.usd>=monthlyUSDWarn ? '本月估算费用 $'+spending.value.usd.toFixed(2)+'，已达到预警值':'',
    ].filter(Boolean).join(' · ')
    const parts: string[] = []
    if (tokens > 0) parts.push(`今日 ${formatCompactTokens(tokens)}`)
    else if (calls > 0) parts.push(`今日 ${calls} 次`)
    if (ctx > 0) parts.push(`上下文 ${ctx}%`)
    if (minQuota !== null) parts.push(`余量 ${minQuota}%`)
    const label = parts.length ? parts.join(' · ') : '今日 0'
    // 输入框固定展示今日用量，未上报 Token 时显示调用次数。
    const byCalls = calls && !knownCalls && !tokens
    const compactToday = byCalls ? `今日 ${calls} 次` : `今日 ${formatCompactTokens(tokens)}`
    const todayLabel = byCalls ? compactToday : compactToday+' Token'
    const tip = [
      `今日调用 ${calls} 次`,
      knownCalls ? 'Token '+tokens.toLocaleString()+'（已上报 '+knownCalls+'/'+calls+'）':'Token 暂无上报',
      hasUsd ? `估算费用 $${usd.toFixed(4)}` : '',
      ctx > 0 ? `当前上下文 ${ctx}%` : '',
      minQuota !== null ? `最低额度余量 ${minQuota}%` : '',
      '点击打开用量中心',
    ]
      .filter(Boolean)
      .join(' · ')
    return {
      todayLabel,
      calls,
      tokens,
      ctx,
      minQuota,
      warning, danger:!!warning,
      warn: !!contextMeter.value.tier || (minQuota !== null && minQuota <= quotaLowPercent),
      label,
      title: [warning,tip].filter(Boolean).join(' · '),
    }
  })
  const modelKeys = computed(() =>
    Array.from(new Set([...rows.value, ...dailyBuckets.value].filter(r => !provider.value || provider.value === r.Agent).map(r => r.Model).filter(Boolean))),
  )
  const startTime = computed(() => {
    const start = new Date()
    start.setHours(0, 0, 0, 0)
    if (range.value === '本周') start.setDate(start.getDate() - ((start.getDay() + 6) % 7))
    if (range.value === '本月') start.setDate(1)
    return start.getTime()
  })
  const filtered = computed(() => {
    return rows.value
      .filter(
        r =>
          (range.value === '全部' || r.At >= startTime.value) &&
          (!provider.value || r.Agent === provider.value) &&
          (!modelFilter.value || r.Model === modelFilter.value) &&
          (!scope.value || (scope.value === 'current' ? r.Session === current.value : r.Project === scope.value)),
      )
      .sort((a, b) => b.At - a.At)
  })
  // 仅截取筛选后的最近调用，概览仍统计全部匹配记录。
  const recentCallLimit = 30
  const recentCalls = computed(() => filtered.value.slice(0, recentCallLimit))
  // 日期按本地午夜解析，避免 UTC 偏移导致跨日统计错误。
  const summary = computed(() => {
    if (scope.value !== 'current' && dailyBuckets.value.length) {
      return dailyBuckets.value.map(b => ({ ...b, At: new Date(b.Date + 'T00:00:00').getTime() }))
        .filter(b => (range.value === '全部' || b.At >= startTime.value) &&
          (!provider.value || provider.value === b.Agent) &&
          (!modelFilter.value || modelFilter.value === b.Model) &&
          (!scope.value || scope.value === b.Project))
    }
    return filtered.value.map(r => ({
      CompactSaved:0, At: r.At, Agent: r.Agent, Model: r.Model, Calls: 1, Known: Number(!!r.Tokens),
      Input: r.Tokens?.inputTokens ?? 0, Output: r.Tokens?.outputTokens ?? 0,
      Cache: r.Tokens?.cachedInputTokens ?? 0, Thinking: r.Tokens?.reasoningOutputTokens ?? 0,
      Total: r.Tokens?.totalTokens ?? 0, USD: r.USD ?? 0, Costs: Number(r.USD != null),
    }))
  })
  // 先按模型估价，再按筛选范围汇总费用和缓存占比。
  const totals = computed(() => {
    const stats = summary.value
    const sum = (key: 'CompactSaved' | 'Calls' | 'Known' | 'Input' | 'Output' | 'Cache' | 'Thinking' | 'Total' | 'USD' | 'Costs') =>
      stats.reduce((n, r) => n + (r[key] ?? 0), 0)
    const known = sum('Known')
    const input = sum('Input'), cache = sum('Cache')
    let costs = sum('Costs'), usd = sum('USD'), estimated = 0
    for (const r of stats) {
      const amount = estimateCost(r)
      if (amount == null) continue
      estimated += r.Known
      usd += amount
    }
    costs += estimated
    return {
      compactSaved:scope.value==='current'?compactions.value.filter(c=>range.value==='全部'||c.At>=startTime.value).reduce((n,c)=>n+c.Saved,0):sum('CompactSaved'), calls: sum('Calls'), known, costs,
      input: known ? input.toLocaleString() : '—',
      output: known ? sum('Output').toLocaleString() : '—',
      total: known ? sum('Total').toLocaleString() : '—',
      cache: known ? cache.toLocaleString() : '—',
      cacheRatio: known && input > 0 && cache >= 0 && cache <= input ? (100 * cache / input).toFixed(2) + '%' : '—',
      thinking: stats.some(r => r.Known && r.Agent !== 'Claude Code') ? sum('Thinking').toLocaleString() : '—',
      estimated, cost: costs ? '$' + usd.toFixed(4) : '—',
    }
  })
  const trendMetric = ref('Token')
  // 只切换图表指标，保留未上报和部分上报的区别。
  const trend = computed(() => {
    const today = new Date()
    const n =
      range.value === '今日'
        ? 1
        : range.value === '本周'
          ? ((today.getDay() + 6) % 7) + 1
          : range.value === '本月'
            ? Math.min(7, today.getDate())
            : 7
    const days = Array.from({ length: n }, (_, i) => {
      const day = new Date(today.getFullYear(), today.getMonth(), today.getDate() - n + 1 + i)
      return {
        date: day.toLocaleDateString(),
        shortDate: (day.getMonth() + 1) + '/' + day.getDate(),
        count: 0, known: 0, calls: 0,
      }
    })
    for (const r of summary.value) {
      const date = new Date(r.At).toLocaleDateString()
      const day = days.find(d => d.date === date)
      if (!day) continue
      day.calls += r.Calls
      day.known += r.Known
      day.count += r.Total
    }
    const byCalls = trendMetric.value === '调用次数'
    const top = Math.max(1, ...days.map(d => byCalls ? d.calls : d.count))
    return days.map(d => ({
      ...d,
      shortLabel: byCalls ? formatCompactTokens(d.calls) : d.calls && !d.known ? '—' : formatCompactTokens(d.count) + (d.known < d.calls ? '*' : ''),
      height: ((byCalls ? d.calls : d.count) * 100) / top,
      label: byCalls ? d.calls.toLocaleString() : d.calls && !d.known ? '—' : d.count.toLocaleString() + (d.known < d.calls ? '*' : ''),
    }))
  })

  // 侧栏直达和面板内切换到账号额度时都刷新一次。
  watch(() => dashboard.value && usageTab.value === '账号额度', open => {
    if (open && !checking.value) void command('refreshUsage')
  })

  // 打开用量中心时默认显示概览并读取快照。
  function showUsage(open: boolean) {
    if (open) usageTab.value = '概览'
    dashboard.value = open
    void command(open || agentHubOpen.value || monthlyReporting.value ? 'usage' : 'hideUsage')
  }

  // ============ 模型选择与收藏 ============
  function keyOf(a: string): 'model' | 'claude' | 'agy' {
    return a === 'Codex' ? 'model' : a === 'Claude Code' ? 'claude' : 'agy'
  }
  function favorite(a: string, m: string) {
    return stars.value.includes(a + '|' + m)
  }
  function choices(a: string) {
    const list = a === 'Codex' ? models.value.map(m => m.Model) : a === 'Claude Code' ? ['sonnet', 'opus', 'haiku'] : agy.value
    const currentModel = draft.value?.[keyOf(a)]
    return [
      ...new Set([
        ...list,
        currentModel,
        ...stars.value.filter(s => s.startsWith(a + '|')).map(s => s.slice(a.length + 1)),
      ].filter(Boolean)),
    ].sort((x, y) => Number(favorite(a, y)) - Number(favorite(a, x)))
  }
  return {
    dailyBuckets, weekTokens, runningAgents, rows, limits, dashboard, usageTab, checking, range, provider,
    scope, modelFilter, providers, lastCall, topUsage, modelKeys,
    filtered, recentCalls, recentCallLimit, totals, trend, trendMetric, showUsage, keyOf, favorite, modelSelection, globalDefault,
    pickerQuery,
    choices, diagnostics, missing, agentHubCards, agentHubOpen, openAgentHub, refreshAgentHub, modelGroups, modelSearch, rememberModel,
    effortOptions, projectDefaultModel, projectDefaultEffort, rules, ruleStatus, loadRules, contextMeter, compactions,
    compactSaved, attachmentCount, quotaForecast, knownLimits, profileLimits, composerUsage,
    setGlobalDefaultModel:(a:string,v:string)=>setGlobal(a,v,true),
    setGlobalDefaultEffort:(a:string,v:string)=>setGlobal(a,v,false),
    setProjectDefaultModel:(a:string,v:string)=>setProject(a,v,true),
    setProjectDefaultEffort:(a:string,v:string)=>setProject(a,v,false),
  }
}
