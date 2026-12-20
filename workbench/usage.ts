import type { createSettings } from './settings'
import type { createApi } from './api'
import { formatModelName } from './format'
import { computed, onScopeDispose, ref, watch } from 'vue'
import type {
  AgyAccount,
  CLIDiagnostic,
  DailyBucket,
  Health,
  Profile,
  ProjectSettingsPayload,
  Quota,
  QuotaProviderStatus,
  Stat,
} from './types'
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

// 将额度重置时间戳格式化为简洁的中文相对倒计时（保留前两级非零单位，如「45分钟后」「3小时10分后」「3天50分后」「6天22小时后」）。
export function formatResetCountdown(resetMs: number, nowMs = Date.now()): string {
  if (!(resetMs > 0) || !Number.isFinite(resetMs)) return ''
  const diff = resetMs - nowMs
  if (diff <= 0) return '已重置'
  const totalMin = Math.ceil(diff / 60_000)
  const days = Math.floor(totalMin / 1440)
  const hours = Math.floor((totalMin % 1440) / 60)
  const mins = totalMin % 60
  if (days > 0) {
    if (hours > 0) return `${days}天${hours}小时后`
    if (mins > 0) return `${days}天${mins}分后`
    return `${days}天后`
  }
  if (hours > 0) return mins > 0 ? `${hours}小时${mins}分后` : `${hours}小时后`
  return `${mins}分钟后`
}

// 从显式周期或窗口名称推导额度周期时长（分钟），无法识别时返回 0。
export function parseQuotaWindowMins(name = '', explicit?: number): number {
  if (explicit && Number.isFinite(explicit) && explicit > 0) return Math.round(explicit)
  const s = name.trim().toLowerCase()
  if (!s) return 0
  if (s.includes('weekly') || s.includes('每周')) return 10080
  if (s.includes('daily') || s.includes('每日')) return 1440
  if (s.includes('hourly') || s.includes('每小时')) return 60
  const m = /(\d+)\s*(weeks?|wks?|w|days?|d|hours?|hrs?|h|mins?|minutes?|m|周|天|小时|分钟)/i.exec(s)
  if (!m) return 0
  const n = Number(m[1])
  if (!Number.isFinite(n) || n <= 0) return 0
  const unit = m[2].toLowerCase()
  if (unit === 'w' || unit.startsWith('wk') || unit.startsWith('week') || unit === '周') return n * 10080
  if (unit === 'd' || unit.startsWith('day') || unit === '天') return n * 1440
  if (unit === 'h' || unit.startsWith('hr') || unit.startsWith('hour') || unit === '小时') return n * 60
  return n
}

// 将重置时间戳格式化为简洁本地时间（同年显示 M/D HH:mm，跨年补齐年份）。
function formatResetClock(resetMs: number, nowMs: number): string {
  if (!(resetMs > 0)) return ''
  const d = new Date(resetMs)
  if (!Number.isFinite(d.getTime())) return ''
  const sameYear = d.getFullYear() === new Date(nowMs).getFullYear()
  return d.toLocaleString('zh-CN', sameYear
    ? { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }
    : { year: 'numeric', month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })
}

// 将最近更新时间戳（兼容秒或毫秒）格式化为简短本地时钟。
function formatUpdatedClock(rawTs: number, nowMs: number): string {
  if (!(rawTs > 0) || !Number.isFinite(rawTs)) return ''
  const ms = rawTs < 1e12 ? rawTs * 1000 : rawTs
  const d = new Date(ms)
  if (!Number.isFinite(d.getTime())) return ''
  const now = new Date(nowMs)
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  return d.toLocaleString('zh-CN', sameDay
    ? { hour: '2-digit', minute: '2-digit', hour12: false }
    : { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })
}

// 将百分比规范化为最多一位小数并去掉多余的 .0。
function formatRemainingPct(value: number): string {
  const rounded = Math.round(value * 10) / 10
  return Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(1)
}

export type QuotaPaceView = {
  label: string
  tone: 'ok' | 'steady' | 'warn' | 'danger' | ''
  detail: string
  title: string
  tickPct: number
  showTick: boolean
}

export type QuotaWindowView = {
  name: string
  remaining: number
  remainingText: string
  reset: number
  resetText: string
  countdown: string
  expired: boolean
  low: boolean
  critical: boolean
  tier: 'ok' | 'low' | 'critical' | 'expired'
  pace: QuotaPaceView | null
}

export type QuotaAction = {
  label: string
  kind: 'refresh' | 'hub' | 'overview' | 'link'
  primary?: boolean
  agent?: string
  profile?: string
  href?: string
}

export type QuotaBadge = {
  text: string
  tone: 'brand' | 'ok' | 'warn' | 'muted'
}

export type QuotaAccountView = {
  key: string
  id: string
  label: string
  color: string
  isDefault: boolean
  badges: QuotaBadge[]
  checking: boolean
  updatedAt: number
  updatedText: string
  error: string
  canRefresh: boolean
  windows: QuotaWindowView[]
  empty: {
    tone: 'loading' | 'info' | 'warn' | 'err' | 'muted'
    title: string
    detail: string
    actions: QuotaAction[]
  } | null
  footerNote?: {
    text: string
    actions: QuotaAction[]
  }
}

export type QuotaCardView = {
  agent: 'Codex' | 'Claude Code' | 'Antigravity'
  headerTag?: string
  accounts: QuotaAccountView[]
}

export type QuotaOverviewInput = {
  configs: Profile[]
  profiles: string[]
  health: Record<string, Health>
  instanceReady: boolean
  agyCurrent: string
  agyAccounts: AgyAccount[]
  agyChecking: boolean
  agyNeedsLogin: boolean
  agyError: string
}

// 按当前筛选条件计算用量和模型选项。
export function createUsage(state: PanelState, api: ReturnType<typeof createApi>, settings: ReturnType<typeof createSettings>) {
  const {
    saved, current, active, draft, models,
    stars, agy, command,
  } = state

  const dailyBuckets = ref<DailyBucket[]>([])
  const weekTokens = ref<number[]>([])
  const allTimeTokens = ref(0)
  const runningAgents = computed(()=>saved.value.filter(s=>s.Status==='进行中').length)
  const rows = ref<Stat[]>([])
  const limits = ref<Quota[]>([])
  const profileLimits = ref<Record<string,Quota[]>>({})
  const quotaStatus = ref<Record<string,QuotaProviderStatus>>({})
  const nowTick = ref(Date.now())
  // ============ 用量中心 ============
  const dashboard = ref(false)
  const usageTab = ref('概览')
  if (typeof document !== 'undefined') {
    const hasResetCountdown = computed(() =>
      (dashboard.value && usageTab.value === '账号额度') ||
      limits.value.some(q => validQuota(q) && q.Reset > 0) ||
      Object.values(profileLimits.value).some(list => list.some(q => validQuota(q) && q.Reset > 0))
    )
    let timer: number | undefined
    // 存在官方重置时间戳或停留在账号额度页且窗口可见时按分钟刷新相对倒计时，隐藏窗口时暂停定时器。
    function syncCountdownClock() {
      window.clearInterval(timer)
      if (!document.hidden && hasResetCountdown.value) {
        nowTick.value = Date.now()
        timer = window.setInterval(() => { nowTick.value = Date.now() }, 60_000)
      }
    }
    watch(hasResetCountdown, syncCountdownClock, { immediate: true })
    document.addEventListener('visibilitychange', syncCountdownClock)
    onScopeDispose(() => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', syncCountdownClock)
    })
  }
  const checking = ref(false)
  const usageRangeKey = 'devdeck.usageRange'
  const validRanges = new Set(['今日', '本周', '本月', '全部'])
  const savedRange = (() => {
    try { const v = localStorage.getItem(usageRangeKey); return v && validRanges.has(v) ? v : '' } catch { return '' }
  })()
  const range = ref(savedRange || '本月')
  watch(range, v => {
    if (!validRanges.has(v)) return
    try { localStorage.setItem(usageRangeKey, v) } catch {}
  })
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
  const contextMeter=computed(()=>{
    const used=lastCall.value?.ContextUsed??0, size=lastCall.value?.ContextSize??0
    const percent=size>0?used*100/size:0
    const {warn70,warn85,warn95}=globalSettings.value.context
    const level=percent>=warn95?3:percent>=warn85?2:percent>=warn70?1:0
    return {used,size,remaining:Math.max(0,size-used),percent:Math.floor(percent),
      tier:['','tier70','tier85','tier95'][level],warning:['','关注','建议压缩','临近上限'][level]}
  })
  const compactions=computed(()=>[...(active.value?.Compactions??[])].reverse())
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
  // 按当前生效账号（含待生效的原位切换目标）隔离额度，未上报时展示会话内已记录的消耗；底栏仅保留倒计时，完整重置时间收进提示，超过两个周期时优先展示最紧张的两项。
  function composerUsage(defaultProfile:string) {
    const sw=draft.value?.pendingSwitch
    const agent=sw?.lead || active.value?.Lead
    const profile=sw?.lead==='Codex' && sw.profile ? sw.profile : active.value?.Profile
    const separate=agent==='Codex' && profile && profile!==defaultProfile
    const source=separate ? profileLimits.value[profile] ?? [] : limits.value
    const now=Math.max(nowTick.value, Date.now())
    const windows=active.value?.RelayID ? [] : source.filter(q=>q.Agent===agent && validQuota(q)).map(q=>{
      const reset=new Date(q.Reset)
      const validReset=q.Reset>0 && Number.isFinite(reset.getTime())
      const expired=validReset && q.Reset<=now
      const time=validReset
        ? reset.toLocaleString('zh-CN',{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}) : ''
      const countdown=validReset ? formatResetCountdown(q.Reset, now) : ''
      const remaining=Math.round(q.Remaining*10)/10
      const low=!expired && q.Remaining<=globalSettings.value.usage.quotaLowPercent
      const critical=!expired && q.Remaining<=5
      const title=expired
        ? `${agent} · ${q.Name} 已到重置时间`+(time?`（${time}）`:'')+' · 点击查看或刷新'
        : `${agent} · ${q.Name} 余 ${remaining}%`+(countdown?` · ${countdown}重置`:'')+(time?`（${time}）`:'')
      return {name:q.Name, remaining, time, countdown, expired, low, critical, title}
    })
    const visibleWindows=windows.length<=2
      ? windows
      : [...windows]
          .map((w,i)=>({w,i}))
          .sort((a,b)=>Number(a.w.expired)-Number(b.w.expired) || a.w.remaining-b.w.remaining || a.i-b.i)
          .slice(0,2)
          .sort((a,b)=>a.i-b.i)
          .map(x=>x.w)
    const hiddenWindowsCount=Math.max(0, windows.length-visibleWindows.length)
    const tokens=activeStats.value.reduce((sum,s)=>sum+(s.Tokens?.totalTokens??0),0)
    const liveWindows=windows.filter(q=>!q.expired)
    const metricWindows=liveWindows.length ? liveWindows : windows
    // 底栏显示当前账号最紧张的周期，中转会话不借用官方账号余量。
    const quota = !active.value?.RelayID && windows.length ? {
      remaining: Math.min(...metricWindows.map(q=>q.remaining)),
      low: windows.some(q=>q.low),
      critical: windows.some(q=>q.critical),
      title: [
        agent+' · 剩余额度',
        ...windows.map(q=>q.expired
          ? q.name+' 已到重置时间'+(q.time?'（'+q.time+'）':'')
          : q.name+' '+q.remaining+'%'+(q.countdown?' · '+q.countdown:'')+(q.time?'（'+q.time+' 重置）':'')),
        '点击查看账号额度',
      ].join('\n'),
    } : null
    return {
      windows,
      visibleWindows,
      hiddenWindowsCount,
      quota,
      tokens:tokens?formatCompactTokens(tokens):'',
      refresh:agent==='Antigravity'||(agent==='Codex'&&!separate),
    }
  }
  // 将官方额度窗口转换为含倒计时、危急分级与消耗节奏参考线的展示结构。
  function buildQuotaWindow(q: Quota, now: number): QuotaWindowView {
    const reset = q.Reset > 0 && Number.isFinite(new Date(q.Reset).getTime()) ? q.Reset : 0
    const expired = reset > 0 && reset <= now
    const remaining = Math.round(q.Remaining * 10) / 10
    const critical = !expired && remaining <= 5
    const low = !expired && !critical && remaining <= globalSettings.value.usage.quotaLowPercent
    const tier: QuotaWindowView['tier'] = expired ? 'expired' : critical ? 'critical' : low ? 'low' : 'ok'
    const countdown = reset ? formatResetCountdown(reset, now) : ''
    const resetText = reset ? formatResetClock(reset, now) : ''
    let pace: QuotaPaceView | null = null
    const windowMins = parseQuotaWindowMins(q.Name, q.WindowMins)
    const windowMs = windowMins * 60_000
    if (!expired && reset > now && windowMs > 0) {
      const timeLeft = reset - now
      if (timeLeft > 0 && timeLeft < windowMs) {
        const elapsedMs = windowMs - timeLeft
        const elapsedPct = Math.min(100, Math.max(0, (elapsedMs / windowMs) * 100))
        const remainingTimePct = 100 - elapsedPct
        const usedPct = Math.min(100, Math.max(0, 100 - remaining))
        const showTick = remainingTimePct >= 3 && remainingTimePct <= 97
        const elapsedRound = Math.round(elapsedPct)
        const usedRound = Math.round(usedPct)
        const tickTitle = `均匀节奏参考线：周期已过 ${elapsedRound}%，剩余时间 ${Math.round(remainingTimePct)}%`
        if (remaining <= 0) {
          pace = { label: '已耗尽', tone: 'danger', detail: '等待本周期重置', title: `${tickTitle} · 当前已耗尽`, tickPct: remainingTimePct, showTick }
        } else if (elapsedPct >= 5 && usedPct > 0) {
          const delta = usedPct - elapsedPct
          if (delta >= 20) {
            const etaMs = remaining / (usedPct / elapsedMs)
            const etaText = etaMs < timeLeft ? formatResetCountdown(now + etaMs, now).replace(/后$/, '') : ''
            pace = {
              label: '消耗偏快',
              tone: critical ? 'danger' : 'warn',
              detail: etaText ? `按当前速率约 ${etaText}后耗尽` : `窗口已过 ${elapsedRound}%`,
              title: `${tickTitle} · 已用 ${usedRound}%` + (etaText ? ` · 按当前速率约 ${etaText}后耗尽` : ''),
              tickPct: remainingTimePct,
              showTick,
            }
          } else if (delta >= 8) {
            pace = {
              label: '略偏快',
              tone: 'warn',
              detail: `窗口已过 ${elapsedRound}%`,
              title: `${tickTitle} · 已用 ${usedRound}%`,
              tickPct: remainingTimePct,
              showTick,
            }
          } else if (delta <= -15) {
            pace = {
              label: '节奏充裕',
              tone: 'ok',
              detail: `窗口已过 ${elapsedRound}%`,
              title: `${tickTitle} · 仅用 ${usedRound}%，余量充裕`,
              tickPct: remainingTimePct,
              showTick,
            }
          } else {
            pace = {
              label: '节奏平稳',
              tone: 'steady',
              detail: `窗口已过 ${elapsedRound}%`,
              title: `${tickTitle} · 已用 ${usedRound}%`,
              tickPct: remainingTimePct,
              showTick,
            }
          }
        } else {
          pace = {
            label: '',
            tone: '',
            detail: elapsedRound >= 1 ? `窗口已过 ${elapsedRound}%` : '新周期刚开始',
            title: tickTitle,
            tickPct: remainingTimePct,
            showTick,
          }
        }
      }
    }
    return {
      name: q.Name,
      remaining,
      remainingText: formatRemainingPct(remaining),
      reset,
      resetText,
      countdown,
      expired,
      low,
      critical,
      tier,
      pace,
    }
  }

  // 汇总 Claude Code 在 DevDeck 本机的今日与本月调用，用于补充无官方额度接口时的上下文参考。
  function claudeLocalSummary(nowMs: number) {
    const now = new Date(nowMs)
    const monthStart = new Date(now.getFullYear(), now.getMonth(), 1).getTime()
    const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
    let todayCalls = 0, todayTokens = 0, monthCalls = 0, monthTokens = 0, monthUSD = 0, hasMonthUSD = false
    if (dailyBuckets.value.length) {
      for (const b of dailyBuckets.value) {
        if (b.Agent !== 'Claude Code') continue
        const ts = new Date(b.Date + 'T00:00:00').getTime()
        if (ts >= monthStart && ts <= todayStart) {
          monthCalls += b.Calls || 0
          monthTokens += b.Total || 0
          if (b.Costs > 0 || b.USD > 0) { hasMonthUSD = true; monthUSD += b.USD || 0 }
        }
        if (ts === todayStart) {
          todayCalls += b.Calls || 0
          todayTokens += b.Total || 0
        }
      }
    } else {
      for (const s of saved.value) {
        for (const st of s.Stats || []) {
          if (st.Agent !== 'Claude Code') continue
          if (st.At >= monthStart) {
            monthCalls++
            monthTokens += st.Tokens?.totalTokens ?? 0
            if (st.USD != null) { hasMonthUSD = true; monthUSD += st.USD }
          }
          if (st.At >= todayStart) {
            todayCalls++
            todayTokens += st.Tokens?.totalTokens ?? 0
          }
        }
      }
    }
    return { todayCalls, todayTokens, monthCalls, monthTokens, monthUSD, hasMonthUSD }
  }

  // 将各平台账号、官方额度、分平台刷新状态与错误原因整理为账号额度页视图模型。
  function buildQuotaOverview(input: QuotaOverviewInput) {
    const now = Math.max(nowTick.value, Date.now())
    const statusMap = quotaStatus.value
    const hasPerProviderStatus = Object.keys(statusMap).length > 0
    const isAuthError = (msg: string) => /登录|授权|unauth/i.test(msg)
    const capitalize = (s: string) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : '')
    const healthWindows = (h?: Health): Quota[] =>
      (h?.Windows || [])
        .filter(w => Number.isFinite(w.Remaining) && w.Remaining >= 0 && w.Remaining <= 100)
        .map(w => ({
          Agent: 'Codex',
          Name: w.Label === '7 天' ? '每周' : w.Label,
          Remaining: w.Remaining,
          Reset: w.ResetsAt > 0 ? w.ResetsAt * 1000 : 0,
          WindowMins: w.WindowMins,
        }))

    const cards: QuotaCardView[] = []

    // 1. Codex（支持多账号展示与独立状态/刷新）
    const codexMissing = missing.value.includes('Codex')
    const codexConfigs = input.configs.filter(p => !p.Claude)
    const enabledCodex = codexConfigs.filter(p => !p.Disabled)
    const codexAccounts: QuotaAccountView[] = []
    if (codexMissing) {
      codexAccounts.push({
        key: 'codex:missing', id: '', label: 'Codex', color: '', isDefault: true, badges: [],
        checking: false, updatedAt: 0, updatedText: '', error: '', canRefresh: false, windows: [],
        empty: {
          tone: 'muted', title: '未安装 Codex CLI', detail: '安装并登录 Codex CLI 后可在此查看 5 小时与每周订阅额度。',
          actions: [{ label: '前往安装', kind: 'hub', primary: true, agent: 'Codex' }],
        },
      })
    } else if (input.instanceReady && codexConfigs.length > 0 && enabledCodex.length === 0) {
      codexAccounts.push({
        key: 'codex:disabled', id: '', label: 'Codex', color: '', isDefault: true, badges: [],
        checking: false, updatedAt: 0, updatedText: '', error: '', canRefresh: false, windows: [],
        empty: {
          tone: 'muted', title: '已配置的 Codex 账号均已禁用', detail: '启用任意 ChatGPT 官方账号后可自动监测剩余额度。',
          actions: [{ label: '管理账号', kind: 'hub', agent: 'Codex' }],
        },
      })
    } else if (enabledCodex.length > 0) {
      const multi = enabledCodex.length > 1
      const defaultName = input.profiles[0] || enabledCodex[0].Name
      for (const p of enabledCodex) {
        const isDefault = p.Name === defaultName
        const h = input.health[p.Name]
        const pStatus = isDefault ? statusMap.Codex : undefined
        const authMode = h?.AuthMode || ''
        const authenticating = !!h?.Authenticating
        const needsLogin = !h?.Checking && h?.Login === '未登录'
        const isReadyHealth = !!(h && (h.Login?.startsWith('已登录') || h.Login?.startsWith('已配置') || authMode === 'custom'))
        const healthProblem = !h?.Checking && !authenticating && !needsLogin && !!h?.Login && !isReadyHealth
        const authProblem = (healthProblem && !/超时/.test(h?.Login || '') && /身份验证失败|密钥无效|授权已过期|授权失效|登录已失效|重新登录|401/.test(h?.Login || '')) ||
          (isDefault && !/超时/.test(pStatus?.Error || '') && /未登录|授权已过期|授权失效|登录已失效|身份验证失败|重新登录/.test(pStatus?.Error || ''))
        const accChecking = isDefault
          ? !!(pStatus?.Checking || h?.Checking || (!hasPerProviderStatus && checking.value))
          : !!h?.Checking
        const liveSource = isDefault
          ? knownLimits.value.filter(q => q.Agent === 'Codex')
          : (profileLimits.value[p.Name] ?? []).filter(q => q.Agent === 'Codex' && validQuota(q))
        const rawWindows = authMode === 'apikey' || authMode === 'custom' || needsLogin || authProblem || authenticating
          ? []
          : (liveSource.length ? liveSource : healthWindows(h))
        const windows = rawWindows.map(q => buildQuotaWindow(q, now))
        const canHaveQuota = authMode !== 'apikey' && authMode !== 'custom' && !needsLogin && !authProblem && !authenticating
        const updatedAt = canHaveQuota
          ? Math.max(
              isDefault ? (pStatus?.UpdatedAt || 0) : 0,
              windows.length && h?.CheckedAt ? h.CheckedAt * 1000 : 0,
            )
          : 0
        const error = (isDefault ? pStatus?.Error : '') || (healthProblem ? h?.Login || '' : '')
        const badges: QuotaBadge[] = []
        if (multi && isDefault) badges.push({ text: '默认', tone: 'brand' })
        if (authMode === 'chatgpt') {
          badges.push({ text: h?.Plan ? `ChatGPT · ${capitalize(h.Plan)}` : 'ChatGPT', tone: 'ok' })
        } else if (authMode === 'apikey') {
          const host = h?.ServiceHost && h.ServiceHost !== 'Codex 默认服务' ? h.ServiceHost : ''
          badges.push({ text: host ? `API 密钥 · ${host}` : 'API 密钥', tone: 'muted' })
        } else if (authMode === 'custom') {
          badges.push({ text: h?.ServiceHost ? `自定义 · ${h.ServiceHost}` : '自定义提供方', tone: 'muted' })
        }
        const canRefresh = !authenticating && authMode !== 'apikey' && authMode !== 'custom'
        let empty: QuotaAccountView['empty'] = null
        if (!windows.length) {
          if (authenticating) {
            empty = { tone: 'info', title: h?.Login || '正在完成授权…', detail: '登录完成后将自动刷新该账号额度。', actions: [] }
          } else if (authMode === 'apikey' || authMode === 'custom') {
            empty = {
              tone: 'muted',
              title: authMode === 'apikey' ? 'API 密钥模式无订阅额度窗口' : '自定义提供方无订阅额度窗口',
              detail: '当前按调用量计费，不占用 ChatGPT 5 小时或每周订阅额度。',
              actions: [{ label: '查看消耗概览', kind: 'overview', agent: 'Codex' }],
            }
          } else if (needsLogin) {
            empty = {
              tone: 'warn', title: '尚未登录 ChatGPT 账号', detail: '完成官方授权登录后即可实时查看 5 小时与每周额度。',
              actions: [{ label: '前往登录', kind: 'hub', primary: true, agent: 'Codex', profile: p.Name }],
            }
          } else if (accChecking) {
            empty = { tone: 'loading', title: '正在读取官方额度…', detail: '', actions: [] }
          } else if (error) {
            const actions: QuotaAction[] = [{ label: '重试', kind: 'refresh', agent: 'Codex', profile: p.Name }]
            if (isAuthError(error)) actions.push({ label: '前往登录', kind: 'hub', primary: true, agent: 'Codex', profile: p.Name })
            empty = { tone: 'err', title: error, detail: '', actions }
          } else if (!isDefault && !h) {
            empty = {
              tone: 'info', title: '尚未检测此账号额度', detail: '点击右侧或下方按钮单独检测该账号的订阅余量。',
              actions: [{ label: '检测额度', kind: 'refresh', agent: 'Codex', profile: p.Name }],
            }
          } else {
            empty = {
              tone: 'muted', title: '官方接口暂未返回额度窗口', detail: '可能是账号尚未开启订阅额度或接口暂不可用。',
              actions: [{ label: '重试', kind: 'refresh', agent: 'Codex', profile: p.Name }],
            }
          }
        }
        codexAccounts.push({
          key: `codex:${p.Name}`,
          id: p.Name,
          label: p.Label?.trim() || p.Name,
          color: p.Color || '',
          isDefault,
          badges,
          checking: accChecking,
          updatedAt,
          updatedText: formatUpdatedClock(updatedAt, now),
          error,
          canRefresh,
          windows,
          empty,
        })
      }
    } else {
      const pStatus = statusMap.Codex
      const accChecking = !!(pStatus?.Checking || (!hasPerProviderStatus && checking.value))
      const windows = knownLimits.value.filter(q => q.Agent === 'Codex').map(q => buildQuotaWindow(q, now))
      const updatedAt = pStatus?.UpdatedAt || 0
      const error = pStatus?.Error || ''
      let empty: QuotaAccountView['empty'] = null
      if (!windows.length) {
        if (accChecking) {
          empty = { tone: 'loading', title: '正在读取官方额度…', detail: '', actions: [] }
        } else if (error) {
          const actions: QuotaAction[] = [{ label: '重试', kind: 'refresh', agent: 'Codex' }]
          if (isAuthError(error)) actions.push({ label: '前往登录', kind: 'hub', primary: true, agent: 'Codex' })
          empty = { tone: 'err', title: error, detail: '', actions }
        } else {
          empty = {
            tone: 'muted', title: '暂无订阅额度数据', detail: '请确认已登录 ChatGPT 官方账号，或点击刷新重新读取。',
            actions: [{ label: '刷新', kind: 'refresh', agent: 'Codex' }, { label: '管理账号', kind: 'hub', agent: 'Codex' }],
          }
        }
      }
      codexAccounts.push({
        key: 'codex:default', id: '', label: 'Codex', color: '', isDefault: true, badges: [],
        checking: accChecking, updatedAt, updatedText: formatUpdatedClock(updatedAt, now), error,
        canRefresh: true, windows, empty,
      })
    }
    cards.push({ agent: 'Codex', accounts: codexAccounts })

    // 2. Antigravity（Google 官方订阅额度 + 当前账号标识 + 已保存快照提示）
    const agyMissing = missing.value.includes('Antigravity')
    const agyStatus = statusMap.Antigravity
    const agyMatched = input.agyAccounts.find(a => a.ID === input.agyCurrent)
    const otherSnapshots = input.agyAccounts.filter(a => a.HasSnapshot && a.ID !== input.agyCurrent).length
    const agyBadges: QuotaBadge[] = []
    let agyLabel = 'Antigravity'
    if (input.agyCurrent === 'gemini') {
      agyLabel = 'Gemini API'
      agyBadges.push({ text: 'Gemini API', tone: 'muted' })
    } else if (input.agyCurrent === 'custom') {
      agyLabel = '自定义提供方'
      agyBadges.push({ text: '自定义提供方', tone: 'muted' })
    } else if (input.agyCurrent) {
      agyLabel = agyMatched?.Label?.trim() || 'Google 账号'
      agyBadges.push({ text: agyLabel, tone: 'ok' })
    }
    const agyCheckingNow = !!(agyStatus?.Checking || input.agyChecking || (!hasPerProviderStatus && checking.value))
    const agyWindows = (input.agyCurrent === 'gemini' || input.agyCurrent === 'custom')
      ? []
      : knownLimits.value.filter(q => q.Agent === 'Antigravity').map(q => buildQuotaWindow(q, now))
    const agyUpdatedAt = agyStatus?.UpdatedAt || 0
    const agyErr = agyStatus?.Error || (!input.agyNeedsLogin ? input.agyError : '')
    const agyCanRefresh = !agyMissing && input.agyCurrent !== 'gemini' && input.agyCurrent !== 'custom'
    let agyEmpty: QuotaAccountView['empty'] = null
    if (agyMissing) {
      agyEmpty = {
        tone: 'muted', title: '未安装 Antigravity CLI', detail: '安装并登录 Antigravity CLI 后可在此查看各模型组剩余额度。',
        actions: [{ label: '前往安装', kind: 'hub', primary: true, agent: 'Antigravity' }],
      }
    } else if (input.agyCurrent === 'gemini' || input.agyCurrent === 'custom') {
      agyEmpty = {
        tone: 'muted',
        title: input.agyCurrent === 'gemini' ? 'Gemini API 鉴权无 Google 订阅额度' : '自定义提供方无 Google 订阅额度',
        detail: '当前不共享本机 Google 账号订阅周期，可在概览查看实际消耗。',
        actions: [{ label: '查看消耗概览', kind: 'overview', agent: 'Antigravity' }],
      }
    } else if (!agyWindows.length) {
      if (input.agyNeedsLogin && !input.agyCurrent) {
        agyEmpty = {
          tone: 'warn', title: '尚未登录 Antigravity', detail: '登录 Google 账号后即可读取各模型组剩余额度与重置倒计时。',
          actions: [{ label: '前往登录', kind: 'hub', primary: true, agent: 'Antigravity' }],
        }
      } else if (agyCheckingNow) {
        agyEmpty = { tone: 'loading', title: '正在读取 Antigravity 额度…', detail: '', actions: [] }
      } else if (agyErr) {
        const actions: QuotaAction[] = [{ label: '重试', kind: 'refresh', agent: 'Antigravity' }]
        if (isAuthError(agyErr)) actions.push({ label: '前往登录', kind: 'hub', primary: true, agent: 'Antigravity' })
        agyEmpty = { tone: 'err', title: agyErr, detail: '', actions }
      } else {
        agyEmpty = {
          tone: 'muted', title: '暂未返回 Antigravity 额度窗口', detail: '可点击刷新重试，或在 Agent 管理中核对当前登录状态。',
          actions: [{ label: '重试', kind: 'refresh', agent: 'Antigravity' }, { label: '管理账号', kind: 'hub', agent: 'Antigravity' }],
        }
      }
    }
    cards.push({
      agent: 'Antigravity',
      accounts: [{
        key: 'agy:current',
        id: input.agyCurrent || '',
        label: agyLabel,
        color: '',
        isDefault: true,
        badges: agyBadges,
        checking: agyCheckingNow,
        updatedAt: agyUpdatedAt,
        updatedText: formatUpdatedClock(agyUpdatedAt, now),
        error: agyErr,
        canRefresh: agyCanRefresh,
        windows: agyWindows,
        empty: agyEmpty,
        footerNote: otherSnapshots > 0 ? {
          text: `另有 ${otherSnapshots} 个已保存凭据快照账号`,
          actions: [{ label: '切换账号', kind: 'hub', agent: 'Antigravity' }],
        } : undefined,
      }],
    })

    // 3. Claude Code（明确区分未安装/未登录/CLI 不提供剩余额度，并补充本机消耗与官网直达）
    const claudeMissing = missing.value.includes('Claude Code')
    const enabledClaudes = input.configs.filter(p => p.Claude && !p.Disabled)
    const checkedClaudes = enabledClaudes.filter(p => !!input.health[p.Name] && !input.health[p.Name].Checking)
    const allClaudeLoggedOut = enabledClaudes.length > 0 && checkedClaudes.length === enabledClaudes.length &&
      checkedClaudes.every(p => input.health[p.Name]?.Login === '未登录')
    const claudeStats = claudeLocalSummary(now)
    const claudeParts: string[] = []
    if (claudeStats.todayCalls > 0) {
      claudeParts.push(`今日 ${claudeStats.todayCalls} 次${claudeStats.todayTokens ? ' · ' + formatCompactTokens(claudeStats.todayTokens) + ' Token' : ''}`)
    }
    if (claudeStats.monthCalls > 0) {
      claudeParts.push(`本月 ${claudeStats.monthCalls} 次${claudeStats.monthTokens ? ' · ' + formatCompactTokens(claudeStats.monthTokens) + ' Token' : ''}${claudeStats.hasMonthUSD ? ' · $' + claudeStats.monthUSD.toFixed(2) : ''}`)
    }
    let claudeHeaderTag = 'CLI 暂不提供剩余额度'
    let claudeEmpty: QuotaAccountView['empty']
    if (claudeMissing) {
      claudeHeaderTag = ''
      claudeEmpty = {
        tone: 'muted', title: '未安装 Claude Code CLI', detail: '安装 Claude Code CLI 后可在此查看本机调用摘要与账号状态。',
        actions: [{ label: '前往安装', kind: 'hub', primary: true, agent: 'Claude Code' }],
      }
    } else if (allClaudeLoggedOut) {
      claudeHeaderTag = '未登录'
      claudeEmpty = {
        tone: 'warn', title: '尚未登录 Claude Code 账号', detail: '登录后即可使用对话并在用量中心追踪本机 Token 与费用。',
        actions: [{ label: '前往登录', kind: 'hub', primary: true, agent: 'Claude Code' }],
      }
    } else {
      claudeEmpty = {
        tone: 'info',
        title: claudeParts.length ? `本机记录：${claudeParts.join(' / ')}` : 'Claude Code CLI 目前未开放官方剩余额度查询接口',
        detail: claudeParts.length
          ? 'Claude Code CLI 暂未暴露 5 小时与每周订阅余量接口，可打开官网用量页查看实时窗口。'
          : '可打开 Anthropic 官网用量页查看实时 5 小时与每周窗口，或在概览查看 DevDeck 内的调用统计。',
        actions: [
          { label: '查看消耗概览', kind: 'overview', agent: 'Claude Code' },
          { label: '官网用量页 ↗', kind: 'link', href: 'https://claude.ai/settings/usage' },
          { label: '管理账号', kind: 'hub', agent: 'Claude Code' },
        ],
      }
    }
    cards.push({
      agent: 'Claude Code',
      headerTag: claudeHeaderTag,
      accounts: [{
        key: 'claude:info', id: '', label: 'Claude Code', color: '', isDefault: true, badges: [],
        checking: false, updatedAt: 0, updatedText: '', error: '', canRefresh: false, windows: [],
        empty: claudeEmpty,
      }],
    })

    // 顶部简洁汇总条：只提炼最紧张窗口或整体健康状态 + 最近更新时间，不重复念所有数字。
    const allLive: Array<{ accountLabel: string; w: QuotaWindowView }> = []
    let liveAccountCount = 0
    let expiredCount = 0
    let latestUpdated = 0
    let anyChecking = false
    for (const card of cards) {
      for (const acc of card.accounts) {
        if (acc.checking) anyChecking = true
        if (acc.updatedAt > latestUpdated) latestUpdated = acc.updatedAt
        const activeWins = acc.windows.filter(w => !w.expired)
        const expWins = acc.windows.filter(w => w.expired)
        expiredCount += expWins.length
        if (activeWins.length) {
          liveAccountCount++
          const accLabel = card.accounts.length > 1 ? `${card.agent}（${acc.label}）` : card.agent
          for (const w of activeWins) allLive.push({ accountLabel: accLabel, w })
        }
      }
    }
    allLive.sort((a, b) => a.w.remaining - b.w.remaining)
    const tightest = allLive[0]
    const fastBurn = allLive.find(item => item.w.pace?.tone === 'warn')
    let summaryTone: 'danger' | 'warn' | 'ok' | 'idle' = 'idle'
    let summaryText = '显示官方接口最近一次返回的订阅额度'
    if (tightest && tightest.w.critical) {
      summaryTone = 'danger'
      summaryText = `最紧张：${tightest.accountLabel} · ${tightest.w.name} 余 ${tightest.w.remainingText}%` +
        (tightest.w.countdown ? `（${tightest.w.countdown}重置）` : '')
    } else if (tightest && tightest.w.low) {
      summaryTone = 'warn'
      summaryText = `低余量提醒：${tightest.accountLabel} · ${tightest.w.name} 余 ${tightest.w.remainingText}%` +
        (tightest.w.countdown ? `（${tightest.w.countdown}重置）` : '')
    } else if (fastBurn && fastBurn.w.pace) {
      summaryTone = 'warn'
      summaryText = `消耗偏快：${fastBurn.accountLabel} · ${fastBurn.w.name} 余 ${fastBurn.w.remainingText}%（${fastBurn.w.pace.detail}）`
    } else if (allLive.length) {
      summaryTone = 'ok'
      summaryText = `已监测 ${liveAccountCount} 个订阅账号、${allLive.length} 个有效窗口，整体余量充足` +
        (expiredCount > 0 ? ` · ${expiredCount} 个已到重置时间待刷新` : '')
    } else if (expiredCount > 0) {
      summaryTone = 'warn'
      summaryText = `${expiredCount} 个额度窗口已到重置时间，可点击刷新获取最新余量`
    } else if (anyChecking) {
      summaryTone = 'idle'
      summaryText = '正在读取各平台官方订阅额度…'
    }

    return {
      summary: {
        tone: summaryTone,
        text: summaryText,
        updatedText: formatUpdatedClock(latestUpdated, now),
        anyChecking,
      },
      cards,
    }
  }

  const quotaForecast = computed(() => {
    const now = Math.max(nowTick.value, Date.now())
    return knownLimits.value
      .filter(q => q.Reset > now && spending.value.agents.has(q.Agent))
      .map(q => {
        const remaining = formatRemainingPct(q.Remaining)
        const countdown = formatResetCountdown(q.Reset, now)
        return `${q.Agent} ${q.Name} 余 ${remaining}%（${countdown}重置）`
      })
      .join(' · ')
  })
  // 只在模型选择器中计算能力标签。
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
  // 默认值只提供当前模型可用的等级；Codex 目录外自定义模型与后端一致支持基础四档。
  function effortOptions(a:string,id:string){
    if(a==='Antigravity') return state.agyCatalog.value?.Efforts?.[id] ?? []
    if(a!=='Codex') return ['low','medium','high','xhigh','max']
    if(!id) return []
    const found=models.value.find(m=>m.Model===id)
    if(found) return found.SupportedReasoningEfforts?.map(e=>e.ReasoningEffort)??[]
    return ['low','medium','high','xhigh']
  }
  // 查看当前项目的显式模型覆盖。
  const projectDefaultModel=(a:string)=>modelSelection(a,state.project.value?.DefaultModels?.[a]).model
  // 查看当前项目的显式等级覆盖。
  const projectDefaultEffort=(a:string)=>modelSelection(a,state.project.value?.DefaultModels?.[a],state.project.value?.DefaultEfforts?.[a]).effort
  // 汇总每个本地 CLI 的安装、版本、路径、主机与诊断建议，供侧栏状态和环境状态条共用。
  const agentHubCards=computed(()=>['Codex','Claude Code','Antigravity'].map(name=>{
    const d=diagnostics.value.find(d=>d.Agent===name)
    const installed=missing.value.includes(name)?false:d?.Installed
    const connectionError=d?.Compatible===false || !!d?.Error
    const customPath=globalSettings.value.agent.cliPaths?.[name] || ''
    const version=d?.Version || ''
    const path=d?.Path || ''
    const serviceHost=d?.ServiceHost || ''
    const loginStatus=d?.LoginStatus || 'unknown'
    const advice=d?.Advice || ''
    const error=d?.Error || ''
    const binary=d?.Binary || ''
    const checkedAt=d?.CheckedAt || 0
    const badgeClass=installed===false || connectionError ? 'err'
      : loginStatus==='unauthenticated' ? 'warn'
      : d?.Installed ? 'ok' : 'idle'
    const statusLabel=installed===false ? '未安装'
      : connectionError ? (error || '连接异常')
      : loginStatus==='unauthenticated' ? '待登录'
      : d?.Installed ? '已就绪' : '已安装'
    return {
      name, installed, connectionError, version, path, serviceHost,
      loginStatus, advice, error, binary, checkedAt, customPath,
      badgeClass, statusLabel,
    }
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
  // 进入管理页后按所选账号查询，避免同时启动其他提供商。
  function openAgentHub(){
    agentHubOpen.value=true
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
  watch(()=>globalSettings.value.usage.defaultRange,v=>{ if(!savedRange && validRanges.has(v)) range.value=v })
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
    const now = Math.max(nowTick.value, Date.now())
    const allActiveLimits = [
      ...knownLimits.value,
      ...Object.values(profileLimits.value).flat().filter(validQuota),
    ].filter(q => !q.Reset || q.Reset > now)
    const minQuota = allActiveLimits.length ? Math.round(Math.min(...allActiveLimits.map(q => q.Remaining))) : null
    const {dailyTokenWarn,monthlyUSDWarn,quotaLowPercent}=globalSettings.value.usage
    tokens=Math.max(tokens,spending.value.tokens,weekTokens.value[6]??0)
    let bucketTotal=0
    for(const b of dailyBuckets.value) bucketTotal+=b.Total||0
    let weekTotal=0
    for(const v of weekTokens.value) weekTotal+=v||0
    let savedTotal=0
    for(const s of saved.value){
      if(s.Stats?.length){
        for(const st of s.Stats) savedTotal+=st.Tokens?.totalTokens??0
      } else if(s.Today?.Start===cutoff){
        savedTotal+=s.Today.Tokens
      }
    }
    const totalTokens=Math.max(allTimeTokens.value,bucketTotal,weekTotal,savedTotal,tokens)
    const totalLabel=`历史 ${formatCompactTokens(totalTokens)}`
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
    // 底部状态栏固定展示今日用量与全部 Agent 历史总量，未上报 Token 时今日显示调用次数。
    const byCalls = Boolean(calls && !knownCalls && !tokens)
    const todayCompact = byCalls ? `今日 ${calls} 次` : `今日 ${formatCompactTokens(tokens)}`
    const todayLabel = byCalls ? todayCompact : todayCompact+' Token'
    const tip = [
      `今日调用 ${calls} 次`,
      knownCalls ? '今日 Token '+tokens.toLocaleString()+'（已上报 '+knownCalls+'/'+calls+'）':'今日 Token 暂无上报',
      `历史总计 ${totalTokens.toLocaleString()} Token（全部 Agent）`,
      hasUsd ? `估算费用 $${usd.toFixed(4)}` : '',
      ctx > 0 ? `当前上下文 ${ctx}%` : '',
      minQuota !== null ? `最低额度余量 ${minQuota}%` : '',
      '点击打开用量中心',
    ]
      .filter(Boolean)
      .join(' · ')
    return {
      todayLabel,
      todayCompact,
      byCalls,
      totalTokens,
      totalLabel,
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
    dailyBuckets, weekTokens, allTimeTokens, runningAgents, rows, limits, dashboard, usageTab, checking, range, provider,
    scope, modelFilter, providers, lastCall, topUsage, modelKeys,
    filtered, recentCalls, recentCallLimit, totals, trend, trendMetric, showUsage, keyOf, favorite, modelSelection, globalDefault,
    pickerQuery,
    choices, modelInfo, diagnostics, missing, agentHubCards, agentHubOpen, openAgentHub, refreshAgentHub, modelGroups, modelSearch, rememberModel,
    effortOptions, projectDefaultModel, projectDefaultEffort, contextMeter, compactions,
    quotaForecast, knownLimits, profileLimits, quotaStatus, composerUsage, buildQuotaOverview,
    setGlobalDefaultModel:(a:string,v:string)=>setGlobal(a,v,true),
    setGlobalDefaultEffort:(a:string,v:string)=>setGlobal(a,v,false),
    setProjectDefaultModel:(a:string,v:string)=>setProject(a,v,true),
    setProjectDefaultEffort:(a:string,v:string)=>setProject(a,v,false),
  }
}
