import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import { formatCompactTokens, type createApi } from './api'
import { confirmAction } from './confirm'
import { formatModelName } from './format'
import type { createChat } from './chat'
import type { PanelState } from './panel'
import type { createSettings } from './settings'
import type { createUsage } from './usage'
import {
  type AgyAccount,
  type CodexProviderInput,
  type DialogResult,
  type Model,
  type Profile,
  type Relay,
} from './types'

type LocalProvider = 'Codex' | 'Claude Code'
type CLIProvider = LocalProvider | 'Antigravity'
type AddProvider = LocalProvider | 'API'
type ProviderID = CLIProvider | 'API'
type AddMode = 'choose' | 'provider' | 'mount'

export type HubView =
  | { kind: 'profile'; provider: LocalProvider; id: string }
  | { kind: 'agy'; id: string }
  | { kind: 'relay'; id: string }
  | { kind: 'add'; provider: AddProvider; mode?: AddMode }
  | { kind: 'setup'; provider: CLIProvider }

const agyCurrentSlot = '__current__'

type QuotaWindow = { label: string; remaining: number; reset: number; time: string; expired: boolean; low: boolean }
type AuthBadge = { kind: 'chatgpt' | 'apikey' | 'relay' | 'custom'; text: string; title: string }
type Account = {
  id: string; key: string; provider: LocalProvider; name: string; model: string; effort?: string; info: string; plan?: string
  p: Profile; current: boolean; preferred: boolean; disabled: boolean
  missing: boolean; checking?: boolean; authenticating?: boolean; loggedIn: boolean; needsLogin: boolean
  running: number; windows: QuotaWindow[]; queued: boolean; quota?: string; problem: boolean
  authMode: 'chatgpt' | 'apikey' | 'custom' | ''
  providerName: string; serviceHost: string; baseURL: string; managed?: boolean
  authBadge?: AuthBadge
  probeStatus?: { status: 'ok' | 'err'; label: string; detail: string; at: number }
}
type RailItem = {
  key: string
  kind: 'profile' | 'agy' | 'relay'
  provider: ProviderID
  id: string
  name: string
  sub: string
  subClass: '' | 'warn' | 'err'
  statusClass: 'ok' | 'warn' | 'err' | 'idle' | 'saved'
  disabled: boolean
  current: boolean
  title: string
}
type RailGroup = {
  id: ProviderID
  label: string
  uninstalled: boolean
  hasError: boolean
  canAdd: boolean
  addDisabled?: boolean
  addTitle?: string
  emptyLabel?: string
  title: string
  items: RailItem[]
}
type CatalogModelRow = {
  id: string
  label: string
  context: string
  image: boolean
  fast: boolean
  starred: boolean
}
type CodexProviderPresetID = 'openai' | 'openrouter' | 'custom'
type CodexProviderDraft = {
  Profile: string
  Label: string
  BaseURL: string
  OriginalBaseURL: string
  ProviderName: string
  Model: string
  Effort: string
}
type EditingProviderDraft = {
  Profile: string
  preset: CodexProviderPresetID
  BaseURL: string
  OriginalBaseURL: string
  ProviderName: string
}
type CommittedProviderSnapshot = {
  Profile: string
  preset: CodexProviderPresetID
  BaseURL: string
  ProviderName: string
}

const claudePresetModels = ['sonnet', 'opus', 'haiku']
// Codex API Key / 第三方 Responses 中转站常用预设。
const codexProviderPresets: { id: CodexProviderPresetID; label: string; base: string; providerName: string; defaultLabel: string; readonlyBase: boolean }[] = [
  { id: 'openai', label: 'OpenAI 官方 API', base: 'https://api.openai.com/v1', providerName: 'OpenAI', defaultLabel: 'OpenAI API', readonlyBase: true },
  { id: 'openrouter', label: 'OpenRouter', base: 'https://openrouter.ai/api/v1', providerName: 'OpenRouter', defaultLabel: 'OpenRouter', readonlyBase: true },
  { id: 'custom', label: '自定义 Responses 中转站', base: '', providerName: '', defaultLabel: '', readonlyBase: false },
]

// 规范化接口根地址用于比较是否更换端点。
function normalizeCodexBase(url = '') {
  return url.trim().replace(/\/+$/, '').toLowerCase()
}

// 根据接口地址识别对应的 Codex 服务预设。
function detectCodexPreset(rawBase = ''): { preset: CodexProviderPresetID; base: string } {
  const norm = normalizeCodexBase(rawBase)
  if (!norm || norm === 'https://api.openai.com/v1') {
    return { preset: 'openai', base: 'https://api.openai.com/v1' }
  }
  if (norm === 'https://openrouter.ai/api/v1') {
    return { preset: 'openrouter', base: 'https://openrouter.ai/api/v1' }
  }
  return { preset: 'custom', base: rawBase.trim() }
}

// 提取 URL 主机名用于左侧账户精简副标显示。
function shortHost(base = '') {
  if (!base) return ''
  try {
    return new URL(base).host || base
  } catch {
    return base
  }
}

// 将冗长错误压缩为适合侧栏副标的简短状态文案。
function compactStatusError(text = '') {
  if (!text) return '连接异常'
  if (text.includes('超时')) return '连接超时'
  if (text.includes('未登录')) return '需登录'
  if (text.includes('失效') || text.includes('过期')) return '登录过期'
  const head = text.split(/[，。]/)[0].trim()
  return head.length > 14 ? head.slice(0, 13) + '…' : (head || '连接异常')
}

// Master-Detail Agent 管理状态控制器：按具体账户一页平铺展示配置、状态与模型收藏，切换浏览不改变当前对话。
export function createAgentHub(
  state: PanelState,
  chat: ReturnType<typeof createChat>,
  usage: ReturnType<typeof createUsage>,
  settings: ReturnType<typeof createSettings>,
  api?: ReturnType<typeof createApi>,
) {
  const { instances } = chat
  const { relay } = chat.controls
  const { agentHubCards, agentHubOpen } = usage

  // 统一选中视图模型：精准定位到某个具体账号、新增页或未安装引导页。
  const hubView = ref<HubView>({ kind: 'add', provider: 'Codex', mode: 'choose' })
  const hubViewProvider = computed<ProviderID>(() => {
    const v = hubView.value
    if (v.kind === 'agy') return 'Antigravity'
    if (v.kind === 'relay') return 'API'
    return v.provider
  })
  const hubProvider = computed<string>(() => hubViewProvider.value)
  const hubCard = computed(() => agentHubCards.value.find(c => c.name === hubProvider.value))
  const showAccounts = computed(() => hubViewProvider.value === 'API' || (instances.ready && instances.agents.includes(hubViewProvider.value)))
  const hubDetailKey = computed(() => {
    const v = hubView.value
    if (v.kind === 'profile') return `profile:${v.provider}:${v.id}`
    if (v.kind === 'relay') return `relay:${v.id}`
    if (v.kind === 'add') return `add:${v.provider}`
    if (v.kind === 'setup') return `setup:${v.provider}`
    return `agy:${v.id || agyCurrentSlot}`
  })

  const hubSearch = ref('')
  const dialogBusy = ref(false)
  const hubRoot = ref<HTMLElement>()
  const rename = ref<{ id: string; label: string }>()
  const origin = ref<{ session: number; lead: string; name: string; id: string }>()
  const pendingLogin = ref('')
  const visible = ref(typeof document === 'undefined' || !document.hidden)
  const installRequest = ref(0)
  let serial = Date.now()
  const now = ref(Date.now())
  let autoDiagnosed = false
  let pendingOpenView: HubView | null = null
  const autoCatalogFetched = new Map<string, number>()

  // 页脚新版本提示解析。
  const cliUpdateVersion = computed(() => {
    if (!chat.cliUpdate.value || chat.cliAgent.value !== hubProvider.value) return ''
    const parts = chat.cliMessage.value.split('→')
    return parts.length > 1 ? parts[1].trim() : ''
  })

  // 托管 Codex API / 中转站接口与密钥草稿（仅对托管 API 账号启用，普通账号零保存负担）。
  const editingProvider = ref<EditingProviderDraft | null>(null)
  const editingProviderOriginal = ref('')
  const editingProviderKey = ref('')
  let pendingCommittedProvider: CommittedProviderSnapshot | null = null

  // 新建账号相关表单状态（挂载已有目录、新建 Codex API/中转站）。
  const mountOpen = ref(false)
  const mountForm = ref({ Label: '', Home: '' })
  let pendingCloseMount = false
  let pendingSelectProfile: { provider: LocalProvider; id: string } | null = null

  // 新建 Codex API Key / 第三方 Responses 中转站表单（密钥仅暂存独立 ref，提交/取消/切页即刻清空）。
  const codexProviderForm = ref<CodexProviderDraft | null>(null)
  const codexProviderOriginal = ref('')
  const codexProviderKey = ref('')
  const codexProviderPreset = ref<CodexProviderPresetID>('openai')
  const codexModelMenuOpen = ref(false)
  let pendingCloseCodexProvider: '' | 'add' | 'save' = ''
  let pendingAddedCodexId = ''
  let pendingAddedCodexSnapshot = new Set<string>()

  // 底部「可用模型与收藏」筛选状态。
  const modelsQuery = ref('')
  const modelsFavOnly = ref(false)

  // 判断当前托管 Codex 接口配置或新建 Codex 接口表单是否有未保存改动。
  const editingProfileDirty = computed(() => !!editingProvider.value && (
    !!editingProviderKey.value ||
    JSON.stringify(editingProvider.value) !== editingProviderOriginal.value
  ))
  const editingProviderBaseChanged = computed(() => {
    const ep = editingProvider.value
    if (!ep) return false
    return normalizeCodexBase(ep.BaseURL) !== normalizeCodexBase(ep.OriginalBaseURL)
  })

  const codexProviderDirty = computed(() => !!codexProviderForm.value && (
    !!codexProviderKey.value ||
    JSON.stringify(codexProviderForm.value) !== codexProviderOriginal.value
  ))
  const codexProviderBaseChanged = computed(() => {
    const f = codexProviderForm.value
    if (!f?.Profile) return false
    return normalizeCodexBase(f.BaseURL) !== normalizeCodexBase(f.OriginalBaseURL)
  })
  const codexProviderNeedKey = computed(() => {
    const f = codexProviderForm.value
    if (!f) return false
    return !f.Profile || codexProviderBaseChanged.value
  })
  const codexProviderFilteredModels = computed(() => {
    const list = instances.codexProviderModels
    if (!list.length) return []
    const q = (codexProviderForm.value?.Model || '').trim().toLowerCase()
    if (!q) return list
    const terms = q.split(/\s+/).filter(Boolean)
    return list.filter(m => terms.every(t => m.toLowerCase().includes(t)))
  })
  const codexProviderNoticeOk = computed(() =>
    instances.codexProviderModels.length > 0 || /\d+\s*ms/i.test(instances.codexProviderNotice),
  )

  const hubBusy = computed(() => !!(
    instances.saving ||
    instances.codexProviderPending ||
    instances.codexProviderBusy ||
    (relay.busy && relay.form) ||
    chat.cliPicking.value ||
    chat.agySaving.value ||
    dialogBusy.value
  ))
  const hubLocked = computed(() => hubBusy.value || relay.formDirty || codexProviderDirty.value || !!editingProviderKey.value)

  // 判断指定 CLI 提供商是否处于未安装状态。
  function isUninstalled(name: CLIProvider) {
    return agentHubCards.value.some(c => c.name === name && c.installed === false)
  }

  // 给每个额度周期标注本地重置时间，已到期的余量不参加告警。
  function quotaWindows(p: Profile): QuotaWindow[] {
    return instances.quotaWindows(p).map(w => {
      const reset = w.reset > 0 && Number.isFinite(new Date(w.reset).getTime()) ? w.reset : 0
      const expired = reset > 0 && reset <= now.value
      const time = reset ? new Date(reset).toLocaleString('zh-CN',
        { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) : ''
      return { ...w, reset, time, expired, low: !expired && w.remaining <= settings.globalSettings.value.usage.quotaLowPercent }
    })
  }

  // 整理 Antigravity 官方额度周期，与 Codex 额度条复用同一提醒阈值。
  const agyLimits = computed<QuotaWindow[]>(() => {
    return usage.knownLimits.value
      .filter(q => q.Agent === 'Antigravity')
      .map(q => {
        const reset = q.Reset > 0 && Number.isFinite(new Date(q.Reset).getTime()) ? q.Reset : 0
        const expired = reset > 0 && reset <= now.value
        const time = reset ? new Date(reset).toLocaleString('zh-CN',
          { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }) : ''
        return {
          label: q.Name,
          remaining: Math.round(q.Remaining * 10) / 10,
          reset,
          time,
          expired,
          low: !expired && q.Remaining <= settings.globalSettings.value.usage.quotaLowPercent,
        }
      })
  })

  // 按 Antigravity 账号标识计算登录来源胶囊与 CLI 单活隔离说明。
  function agySourceInfoFor(id = '') {
    if (id === 'gemini') {
      return { kind: 'gemini', label: 'Gemini API', shortLabel: 'Gemini API', shared: false, hint: 'GEMINI_API_KEY · 不支持快照' }
    }
    if (id === 'custom') {
      return { kind: 'custom', label: '自定义提供方', shortLabel: '自定义', shared: false, hint: '不支持快照' }
    }
    return { kind: 'google', label: 'Google', shortLabel: 'Google', shared: true, hint: '' }
  }
  // 将后端秒级快照时间戳格式化为简短本地时间（MM-DD HH:mm）。
  function formatAgySnapshotTime(ts?: number) {
    if (!ts || !Number.isFinite(ts) || ts <= 0) return ''
    const ms = ts < 1e12 ? ts * 1000 : ts
    const d = new Date(ms)
    if (!Number.isFinite(d.getTime())) return ''
    const pad = (n: number) => String(n).padStart(2, '0')
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
  }
  // 计算当前活跃 Antigravity 登录来源与提示文案。
  const agySourceInfo = computed(() => agySourceInfoFor(chat.agyCurrent.value))
  // 当前右侧 Antigravity 视图对应的目标账号标识、已保存条目与活跃态判断。
  const selectedAgyId = computed(() => {
    const v = hubView.value
    if (v.kind !== 'agy') return ''
    return !v.id || v.id === agyCurrentSlot ? chat.agyCurrent.value : v.id
  })
  const selectedAgyAccount = computed<AgyAccount | undefined>(() => {
    const v = hubView.value
    if (v.kind !== 'agy') return undefined
    const id = !v.id || v.id === agyCurrentSlot ? chat.agyCurrent.value : v.id
    return id ? chat.agyAccounts.value.find(a => a.ID === id) : undefined
  })
  const agySelectedIsCurrent = computed(() => {
    const v = hubView.value
    if (v.kind !== 'agy' || !chat.agyCurrent.value) return false
    return !v.id || v.id === agyCurrentSlot || v.id === chat.agyCurrent.value
  })
  const agySelectedCanSnapshot = computed(() => agySelectedIsCurrent.value && chat.isAgyGoogleAccount(chat.agyCurrent.value))
  const agySelectedSourceInfo = computed(() => agySourceInfoFor(selectedAgyId.value))
  const agySelectedSnapshotTime = computed(() => formatAgySnapshotTime(selectedAgyAccount.value?.SnapshotAt))
  const agyRecoverableAccounts = computed(() => chat.agyAccounts.value.filter(a => !!a.HasSnapshot))
  const agyInactiveName = ref('')
  const agyAddDisabled = computed(() => hubBusy.value || !!chat.agyVaultError.value || chat.agyBusy.value || !!chat.cliBusy.value || chat.agyAccounts.value.length >= 64)
  const agyAddTitle = computed(() => {
    if (chat.agyVaultError.value) return '凭据库异常，暂不可添加账号：' + chat.agyVaultError.value
    if (chat.agyBusy.value) return '请先等待当前 Antigravity 任务结束后再添加账号'
    if (chat.cliBusy.value) return '当前有账号或 CLI 操作进行中，请稍候'
    if (chat.agyAccounts.value.length >= 64) return '最多保存 64 个 Antigravity 账号'
    return '添加并登录新的 Antigravity Google 账号'
  })
  const agySnapshotActionTitle = computed(() => {
    if (chat.agyVaultError.value) return '凭据库异常：' + chat.agyVaultError.value
    if (chat.agyBusy.value) return '请先等待当前 Antigravity 任务结束后再保存快照'
    if (chat.cliBusy.value) return '当前有账号或 CLI 操作进行中，请稍候'
    if (selectedAgyAccount.value?.HasSnapshot) return '重新读取本机 agy CLI 凭据并更新本地快照'
    return '加密保存当前登录快照至本机凭据库，支持一键切号'
  })
  // 判断指定已保存 Antigravity 账号当前是否禁止发起切号操作。
  function agySwitchDisabled(acc?: AgyAccount) {
    return hubLocked.value || !!chat.cliBusy.value || !!chat.agyVaultError.value || chat.agyBusy.value || !acc?.HasSnapshot
  }
  // 返回 Antigravity 切号按钮的悬停提示文案。
  function agySwitchTitle(acc?: AgyAccount) {
    if (!acc?.HasSnapshot) return '无可用快照，需重新登录此账号后才可切换'
    if (chat.agyVaultError.value) return '凭据库异常：' + chat.agyVaultError.value
    if (chat.agyBusy.value) return '请先等待当前 Antigravity 任务结束后再切号'
    if (chat.cliBusy.value) return '当前有账号或 CLI 操作进行中，请稍候'
    return '静默切换本机 agy CLI 至此账号（不影响桌面 App）'
  }
  // 切换选中的非活跃已保存 Antigravity 账号时同步行内改名输入框。
  watch([hubView, () => selectedAgyAccount.value?.ID, () => selectedAgyAccount.value?.Label], () => {
    if (hubView.value.kind === 'agy' && !agySelectedIsCurrent.value && selectedAgyAccount.value) {
      agyInactiveName.value = selectedAgyAccount.value.Label || ''
    } else {
      agyInactiveName.value = ''
    }
  }, { immediate: true, flush: 'sync' })
  // 为非活跃已保存 Antigravity 账号提交行内改名保存，空值或未改动时还原原名。
  function renameInactiveAgyAccount() {
    const acc = selectedAgyAccount.value
    if (!acc || agySelectedIsCurrent.value) return
    const next = agyInactiveName.value.trim()
    if (!next || next === acc.Label) {
      agyInactiveName.value = acc.Label || ''
      return
    }
    void chat.saveAgyAccount(acc.ID, next)
  }

  // 根据 Codex 健康态构造认证模式与端点主机徽标。
  function buildCodexAuthBadge(p: Profile, disabled: boolean, missing: boolean): AuthBadge | undefined {
    if (p.Claude || disabled || missing) return undefined
    const status = instances.health[p.Name]
    const mode = status?.AuthMode || ''
    const host = status?.ServiceHost || ''
    const base = status?.BaseURL || ''
    const prov = status?.Provider || ''
    if (mode === 'chatgpt') {
      const planText = status?.Plan ? status.Plan.charAt(0).toUpperCase() + status.Plan.slice(1) : ''
      return {
        kind: 'chatgpt',
        text: planText ? 'ChatGPT · ' + planText : 'ChatGPT',
        title: 'ChatGPT 官方 OAuth 登录' + (host ? ' · ' + host : ''),
      }
    }
    if (mode === 'apikey') {
      const official = !base || normalizeCodexBase(base) === 'https://api.openai.com/v1' || host === 'api.openai.com' || host === 'Codex 默认服务'
      if (official) {
        return {
          kind: 'apikey',
          text: 'API 密钥 · ' + (host && host !== 'Codex 默认服务' ? host : 'api.openai.com'),
          title: 'OpenAI API 密钥 · ' + (base || 'https://api.openai.com/v1'),
        }
      }
      const label = prov && prov.toLowerCase() !== 'custom' && prov.toLowerCase() !== 'openai' ? prov : '中转站'
      return {
        kind: 'relay',
        text: host ? label + ' · ' + host : label,
        title: [prov, base || host].filter(Boolean).join(' · '),
      }
    }
    if (mode === 'custom') {
      return {
        kind: 'custom',
        text: host ? '自定义 · ' + host : '自定义提供方',
        title: [prov, base || host].filter(Boolean).join(' · '),
      }
    }
    return undefined
  }

  // 将单个本地 CLI Profile 构造为完整的详情与导航视图对象。
  function buildLocalAccount(p: Profile, providerName: LocalProvider, preferredId: string, boundId: string, missing: boolean): Account {
    const status = instances.health[p.Name]
    const login = status?.Checking && !status.Authenticating ? '检测中…' : (status?.Login || '')
    const loggedIn = !status?.Checking && instances.isReadyHealth(status)
    const needsLogin = !p.Disabled && !status?.Checking && login === '未登录'
    const windows = quotaWindows(p)
    const problem = !p.Disabled && (missing || !!(login && !status?.Checking && !loggedIn))
    const authMode = !p.Claude ? (status?.AuthMode || '') : ''
    const authBadge = buildCodexAuthBadge(p, !!p.Disabled, missing)
    const isQuotaMode = !p.Disabled && !p.Claude && !missing && authMode !== 'apikey' && authMode !== 'custom'
    const queued = state.saved.value.some(s => s.Status === '等待中' && (p.Claude ? s.ClaudeProfile : s.Profile) === p.Name)
    return {
      p,
      provider: providerName,
      id: p.Name,
      key: providerName + ':' + p.Name,
      name: p.Label || p.Name,
      disabled: !!p.Disabled,
      current: chat.activeLead.value === providerName && boundId === p.Name,
      preferred: p.Name === preferredId,
      plan: status?.Plan,
      missing,
      checking: status?.Checking,
      authenticating: status?.Authenticating,
      loggedIn,
      needsLogin,
      queued,
      info: p.Disabled ? '已禁用' : missing ? '程序未安装' : login || '',
      model: p.Model || '',
      effort: p.Effort || '',
      running: instances.running[p.Name] || 0,
      windows,
      problem,
      authMode,
      providerName: !p.Claude ? (status?.Provider || '') : '',
      serviceHost: !p.Claude ? (status?.ServiceHost || '') : '',
      baseURL: !p.Claude ? (status?.BaseURL || '') : '',
      managed: !p.Claude ? status?.Managed : undefined,
      authBadge,
      probeStatus: !p.Claude ? instances.codexProbeStatus[p.Name] : undefined,
      quota: isQuotaMode && !windows.length && !status?.Windows?.length && loggedIn ? status?.Quota : '',
    }
  }

  // 按提供商分别汇总全部 Codex 与 Claude Code 账号（同时在左侧导航树中展开）。
  const codexAccounts = computed<Account[]>(() => {
    const list = instances.configs.filter(p => !p.Claude)
    const preferred = list.find(p => !p.Disabled)?.Name || ''
    const bound = instances.accountFor('Codex')
    const missing = isUninstalled('Codex')
    return list.map(p => buildLocalAccount(p, 'Codex', preferred, bound, missing))
  })
  const claudeAccounts = computed<Account[]>(() => {
    const list = instances.configs.filter(p => !!p.Claude)
    const preferred = list.find(p => !p.Disabled)?.Name || ''
    const bound = instances.accountFor('Claude Code')
    const missing = isUninstalled('Claude Code')
    return list.map(p => buildLocalAccount(p, 'Claude Code', preferred, bound, missing))
  })

  // 当前右侧正在查看的具体本地 CLI 账号或 API 账号。
  const selectedAccount = computed<Account | undefined>(() => {
    const v = hubView.value
    if (v.kind !== 'profile') return undefined
    const pool = v.provider === 'Claude Code' ? claudeAccounts.value : codexAccounts.value
    return pool.find(a => a.id === v.id)
  })
  const selectedRelay = computed<Relay | undefined>(() => {
    const v = hubView.value
    if (v.kind !== 'relay') return undefined
    return relay.accounts.find(r => r.ID === v.id)
  })

  // 为单个本地账号生成左侧栏精简副标与状态圆点颜色。
  function buildLocalRailItem(a: Account): RailItem {
    let statusClass: 'ok' | 'warn' | 'err' | 'idle' = 'idle'
    let sub = ''
    let subClass: '' | 'warn' | 'err' = ''
    if (a.disabled) {
      statusClass = 'idle'
      sub = '已禁用'
    } else if (a.missing) {
      statusClass = 'err'
    } else if (a.authenticating) {
      statusClass = 'warn'
      sub = '登录中…'
      subClass = 'warn'
    } else if (a.checking) {
      statusClass = 'idle'
      sub = '检测中…'
    } else if (a.needsLogin) {
      statusClass = 'warn'
      sub = '需登录'
      subClass = 'warn'
    } else if (a.problem) {
      statusClass = 'err'
      sub = compactStatusError(a.info)
      subClass = 'err'
    } else if (a.loggedIn) {
      const lowQuota = a.windows.some(w => w.low)
      statusClass = lowQuota ? 'warn' : 'ok'
      const parts: string[] = []
      if (a.preferred) parts.push('默认')
      if (a.provider === 'Codex') {
        if (a.authMode === 'chatgpt') parts.push('ChatGPT')
        else if (a.authMode === 'apikey') {
          const host = a.serviceHost && a.serviceHost !== 'Codex 默认服务' ? a.serviceHost : shortHost(a.baseURL)
          parts.push(host && host !== 'api.openai.com' ? host : 'OpenAI API')
        } else if (a.authMode === 'custom') {
          parts.push(a.serviceHost || a.providerName || '自定义')
        }
      } else {
        parts.push('已登录')
      }
      sub = parts.join(' · ')
    } else {
      statusClass = 'idle'
      sub = a.preferred ? '默认' : ''
    }
    const title = [a.name, sub || a.info, a.serviceHost || a.baseURL].filter(Boolean).join(' · ')
    return {
      key: a.key,
      kind: 'profile',
      provider: a.provider,
      id: a.id,
      name: a.name,
      sub,
      subClass,
      statusClass,
      disabled: a.disabled,
      current: a.current,
      title,
    }
  }

  // 构建左侧 Master 导航树的 4 个提供商分组（Codex / Claude Code / Antigravity / API 账号），支持搜索过滤。
  const totalRailAccounts = computed(() => {
    const agyCount = isUninstalled('Antigravity')
      ? 0
      : chat.agyAccounts.value.length + (chat.agyCurrent.value && !chat.agyAccounts.value.some(a => a.ID === chat.agyCurrent.value) ? 1 : 0)
    return codexAccounts.value.length + claudeAccounts.value.length + agyCount + relay.accounts.length
  })
  const railSearchVisible = computed(() => totalRailAccounts.value > 8 || !!hubSearch.value.trim())

  const railSearchTerms = computed(() => hubSearch.value.trim().toLowerCase().split(/\s+/).filter(Boolean))
  const providerGroups = computed<RailGroup[]>(() => {
    const terms = railSearchTerms.value
    const matchItem = (groupLabel: string, item: RailItem, extra = '') => {
      if (!terms.length) return true
      const text = [groupLabel, item.provider, item.name, item.id, item.sub, extra].join(' ').toLowerCase()
      return terms.every(t => text.includes(t))
    }

    const codexCard = agentHubCards.value.find(c => c.name === 'Codex')
    const codexUninstalled = codexCard?.installed === false
    const codexItems = codexAccounts.value
      .map(a => ({ item: buildLocalRailItem(a), extra: [a.baseURL, a.serviceHost, a.providerName, a.info].join(' ') }))
      .filter(({ item, extra }) => matchItem('Codex', item, extra))
      .map(({ item }) => item)

    const claudeCard = agentHubCards.value.find(c => c.name === 'Claude Code')
    const claudeUninstalled = claudeCard?.installed === false
    const claudeItems = claudeAccounts.value
      .map(a => ({ item: buildLocalRailItem(a), extra: a.info }))
      .filter(({ item, extra }) => matchItem('Claude Code', item, extra))
      .map(({ item }) => item)

    const agyCard = agentHubCards.value.find(c => c.name === 'Antigravity')
    const agyUninstalled = agyCard?.installed === false
    const curAgy = chat.agyCurrent.value
    const savedAgy = chat.agyAccounts.value
    const curInSaved = !!curAgy && savedAgy.some(a => a.ID === curAgy)
    const rawAgyItems: { item: RailItem; extra: string }[] = []

    if (!agyUninstalled) {
      // 当前活跃登录尚未保存到 agyAccounts 时，置顶展示一行当前登录项。
      if (curAgy && !curInSaved) {
        const src = agySourceInfoFor(curAgy)
        const isGoogle = chat.isAgyGoogleAccount(curAgy)
        const statusClass: RailItem['statusClass'] = agyCard?.connectionError || (state.agyError.value && !chat.agyNeedsLogin.value)
          ? 'err'
          : agyLimits.value.some(w => w.low) ? 'warn' : 'ok'
        const sub = chat.agyChecking.value
          ? '检测中…'
          : (isGoogle ? '当前登录 · 未保存' : '当前登录 · ' + src.shortLabel)
        rawAgyItems.push({
          item: {
            key: 'agy:' + agyCurrentSlot,
            kind: 'agy',
            provider: 'Antigravity',
            id: agyCurrentSlot,
            name: chat.agyName.value || chat.agyDefaultLabel(curAgy),
            sub,
            subClass: statusClass === 'err' ? 'err' : (isGoogle || statusClass === 'warn' ? 'warn' : ''),
            statusClass,
            disabled: false,
            current: chat.activeLead.value === 'Antigravity',
            title: 'Antigravity · ' + src.label + (isGoogle ? '（尚未保存凭据快照）' : ''),
          },
          extra: [src.label, '当前登录', isGoogle ? '未保存' : ''].join(' '),
        })
      }

      // 像 Codex 一样平铺列出全部已保存的 Antigravity 账号，点击仅展示详情不自动切号。
      for (const acc of savedAgy) {
        const isCurrent = !!curAgy && acc.ID === curAgy
        const isGoogle = chat.isAgyGoogleAccount(acc.ID)
        const src = agySourceInfoFor(acc.ID)
        const isSwitchingThis = chat.cliBusy.value === 'switchAgyAccount' && chat.agySwitchingId.value === acc.ID
        const statusClass: RailItem['statusClass'] = isCurrent
          ? (agyCard?.connectionError || (state.agyError.value && !chat.agyNeedsLogin.value)
            ? 'err'
            : agyLimits.value.some(w => w.low) ? 'warn' : 'ok')
          : isSwitchingThis
            ? 'warn'
            : acc.HasSnapshot ? 'saved' : 'idle'
        const sub = isCurrent
          ? (chat.agyChecking.value
            ? '检测中…'
            : (isGoogle ? (acc.HasSnapshot ? '当前登录' : '当前登录 · 未保存') : '当前登录 · ' + src.shortLabel))
          : isSwitchingThis
            ? '切换中…'
            : acc.HasSnapshot
              ? '已保存快照'
              : '无快照'
        rawAgyItems.push({
          item: {
            key: 'agy:' + acc.ID,
            kind: 'agy',
            provider: 'Antigravity',
            id: acc.ID,
            name: acc.Label || chat.agyDefaultLabel(acc.ID),
            sub,
            subClass: statusClass === 'err' ? 'err' : (statusClass === 'warn' || (isCurrent && isGoogle && !acc.HasSnapshot) ? 'warn' : ''),
            statusClass,
            disabled: false,
            current: chat.activeLead.value === 'Antigravity' && isCurrent,
            title: ['Antigravity', acc.Label || chat.agyDefaultLabel(acc.ID), sub, src.label].filter(Boolean).join(' · '),
          },
          extra: [src.label, acc.HasSnapshot ? '已保存快照' : '无快照', isCurrent ? '当前登录' : '', isCurrent && isGoogle && !acc.HasSnapshot ? '未保存' : ''].join(' '),
        })
      }
    }
    const agyItems = rawAgyItems
      .filter(({ item, extra }) => matchItem('Antigravity', item, extra))
      .map(({ item }) => item)
    const agyTotalCount = savedAgy.length + (curAgy && !curInSaved ? 1 : 0)

    const apiItems: RailItem[] = relay.accounts
      .map((r): { item: RailItem; extra: string } => {
        const probe = relay.probeStatus[r.ID]
        const statusClass: 'ok' | 'warn' | 'err' | 'idle' = relay.error || probe?.status === 'err'
          ? 'err'
          : probe?.status === 'warn'
            ? 'warn'
            : 'ok'
        const host = shortHost(r.Base)
        const sub = r.Model || host || relay.protocolShort(r.Protocol)
        return {
          item: {
            key: 'relay:' + r.ID,
            kind: 'relay',
            provider: 'API',
            id: r.ID,
            name: r.Name,
            sub,
            subClass: statusClass === 'err' ? 'err' : statusClass === 'warn' ? 'warn' : '',
            statusClass,
            disabled: false,
            current: state.active.value?.Lead === 'API' && state.active.value.RelayID === r.ID,
            title: [r.Name, r.Model, host, relay.protocols[r.Protocol] || r.Protocol].filter(Boolean).join(' · '),
          },
          extra: [r.Base, host, r.Model, r.Protocol, relay.protocols[r.Protocol] || ''].join(' '),
        }
      })
      .filter(({ item, extra }) => matchItem('API 账号', item, extra))
      .map(({ item }) => item)

    const groups: RailGroup[] = [
      {
        id: 'Codex',
        label: 'Codex',
        uninstalled: codexUninstalled,
        hasError: !!codexCard?.connectionError || !!instances.profileError,
        canAdd: !codexUninstalled && (instances.canAdd || instances.canMountExisting),
        title: codexUninstalled ? 'Codex 未安装，点击查看安装引导' : 'Codex（' + codexAccounts.value.length + ' 个账号）',
        items: codexItems,
      },
      {
        id: 'Claude Code',
        label: 'Claude Code',
        uninstalled: claudeUninstalled,
        hasError: !!claudeCard?.connectionError || !!instances.claudeError,
        canAdd: !claudeUninstalled && (instances.canAdd || instances.canMountExisting),
        title: claudeUninstalled ? 'Claude Code 未安装，点击查看安装引导' : 'Claude Code（' + claudeAccounts.value.length + ' 个账号）',
        items: claudeItems,
      },
      {
        id: 'Antigravity',
        label: 'Antigravity',
        uninstalled: agyUninstalled,
        hasError: !!agyCard?.connectionError || !!chat.agyProfileError.value || !!chat.agyVaultError.value,
        canAdd: !agyUninstalled,
        addDisabled: agyAddDisabled.value,
        addTitle: agyAddTitle.value,
        emptyLabel: '+ 登录 Antigravity',
        title: agyUninstalled ? 'Antigravity 未安装，点击查看安装引导' : 'Antigravity（' + agyTotalCount + ' 个账号）',
        items: agyItems,
      },
      {
        id: 'API',
        label: 'API 账号',
        uninstalled: false,
        hasError: !!relay.error,
        canAdd: !relay.error,
        title: 'API 账号（' + relay.accounts.length + ' 个）',
        items: apiItems,
      },
    ]

    return groups
  })

  // 搜索只过滤导航列表，添加入口始终保留所有可添加的平台。
  const addGroups = computed(() => providerGroups.value.filter(group => group.canAdd))
  const railGroups = computed(() => {
    const groups = providerGroups.value
    const terms = railSearchTerms.value
    if (!terms.length) return groups
    return groups.filter(g => g.items.length > 0 || g.label.toLowerCase().includes(terms.join(' ')))
  })

  const railFilteredCount = computed(() => railGroups.value.reduce((n, g) => n + g.items.length, 0))

  // 判断左侧账户行是否对应当前选中的 Detail 页面。
  function isRailItemActive(item: RailItem) {
    const v = hubView.value
    if (item.kind === 'profile') return v.kind === 'profile' && v.provider === item.provider && v.id === item.id
    if (item.kind === 'agy') return v.kind === 'agy' && (v.id || agyCurrentSlot) === item.id
    return v.kind === 'relay' && v.id === item.id
  }

  // 详情页头标明所属平台，账号名称和认证信息由概览卡展示。
  const detailHeaderTitle = computed(() => {
    const v = hubView.value
    if (v.kind === 'profile' || v.kind === 'agy' || v.kind === 'relay') return hubViewProvider.value + ' 账号'
    if (v.kind === 'setup') return '安装 ' + v.provider
    if (v.provider === 'API') return relay.formTitle || '添加 API 账号'
    return '添加 ' + v.provider + ' 账号'
  })

  // 只在最近一次额度窗口重置时重新标记过期状态，不自动发起网络请求。
  if (typeof document !== 'undefined') {
    // 恢复窗口时校准时间，隐藏期间取消待触发的计时器。
    function syncVisibility() {
      visible.value = !document.hidden
      if (visible.value) now.value = Date.now()
    }
    // 点击弹窗空白处收起 Codex 模型候选浮层。
    function dismissHubMenu(e: MouseEvent) {
      const target = e.target as HTMLElement | null
      if (codexModelMenuOpen.value && !target?.closest?.('.codexModelCombo')) codexModelMenuOpen.value = false
    }
    document.addEventListener('visibilitychange', syncVisibility)
    document.addEventListener('click', dismissHubMenu)
    onScopeDispose(() => {
      document.removeEventListener('visibilitychange', syncVisibility)
      document.removeEventListener('click', dismissHubMenu)
    })
    const nextReset = computed(() => {
      if (!agentHubOpen.value || !visible.value) return 0
      const times = [
        ...codexAccounts.value.flatMap(a => a.windows.filter(w => w.reset && !w.expired).map(w => w.reset)),
        ...agyLimits.value.filter(w => w.reset && !w.expired).map(w => w.reset),
      ]
      return times.length ? Math.min(...times) : 0
    })
    watch(nextReset, (time, _, onCleanup) => {
      if (!time) return
      const timer = window.setTimeout(() => { now.value = Date.now() }, Math.max(1, Math.min(time - Date.now(), 2147483647)))
      onCleanup(() => window.clearTimeout(timer))
    })
  }

  // 计算当前选中账号对应的模型目录与收藏状态（Codex 按具体账号隔离目录，星标置顶）。
  const activeCatalogModels = computed<CatalogModelRow[]>(() => {
    const v = hubView.value
    if (hubCard.value?.installed === false) return []
    if (v.kind === 'profile' && v.provider === 'Codex') {
      // 默认账号快照已按名称归档，其他账号等待查询时不能借用当前会话的目录。
      const entries: Model[] = instances.catalogs[v.id]?.Models || []
      const byId = new Map<string, Model>()
      for (const m of entries) byId.set(m.Model, m)
      const starredIds = state.stars.value.filter(s => s.startsWith('Codex|')).map(s => s.slice('Codex|'.length))
      const probedIds = instances.codexProviderModels
      const ids = [...new Set([...entries.map(m => m.Model), ...probedIds, ...starredIds].filter(Boolean))]
      return ids.map(id => {
        const entry = byId.get(id)
        if (entry) {
          const size = entry.ContextWindow || entry.ContextSize
          return {
            id,
            label: formatModelName(id, 'Codex'),
            context: size ? formatCompactTokens(size) : '',
            image: !!entry.InputModalities?.includes('image'),
            fast: !!(entry.ServiceTiers?.some(t => ['fast', 'priority'].includes(t.ID)) || entry.AdditionalSpeedTiers?.includes('fast')),
            starred: usage.favorite('Codex', id),
          }
        }
        return { ...usage.modelInfo('Codex', id), starred: usage.favorite('Codex', id) }
      }).sort((x, y) => Number(y.starred) - Number(x.starred))
    }
    if (v.kind === 'profile' && v.provider === 'Claude Code') {
      const starredIds = state.stars.value.filter(s => s.startsWith('Claude Code|')).map(s => s.slice('Claude Code|'.length))
      const ids = [...new Set([...claudePresetModels, ...starredIds].filter(Boolean))]
      return ids
        .map(id => ({ ...usage.modelInfo('Claude Code', id), starred: usage.favorite('Claude Code', id) }))
        .sort((x, y) => Number(y.starred) - Number(x.starred))
    }
    if (v.kind === 'agy') {
      if (!agySelectedIsCurrent.value || !chat.agyCurrent.value) return []
      const starredIds = state.stars.value.filter(s => s.startsWith('Antigravity|')).map(s => s.slice('Antigravity|'.length))
      const ids = [...new Set([...state.agy.value, ...starredIds].filter(Boolean))]
      return ids
        .map(id => ({ ...usage.modelInfo('Antigravity', id), starred: usage.favorite('Antigravity', id) }))
        .sort((x, y) => Number(y.starred) - Number(x.starred))
    }
    return []
  })

  const activeAccountTotalModels = computed(() => activeCatalogModels.value.length)
  const activeAccountStarCount = computed(() => activeCatalogModels.value.filter(m => m.starred).length)
  const activeAccountModels = computed<CatalogModelRow[]>(() => {
    let list = activeCatalogModels.value
    if (modelsFavOnly.value) list = list.filter(m => m.starred)
    const terms = modelsQuery.value.trim().toLowerCase().split(/\s+/).filter(Boolean)
    if (terms.length) {
      list = list.filter(m => {
        const text = (m.label + ' ' + m.id).toLowerCase()
        return terms.every(t => text.includes(t))
      })
    }
    return list
  })
  const activeAccountModelError = computed(() => {
    const v = hubView.value
    if (v.kind === 'profile' && v.provider === 'Codex') {
      return instances.catalogs[v.id]?.Error || ''
    }
    if (v.kind === 'agy') return agySelectedIsCurrent.value && chat.agyCurrent.value ? state.agyError.value : ''
    return ''
  })

  // 账号详情已展示的错误不再通过 CLI、全局通知或浮层重复提示。
  const hubDetailMessages = computed(() => {
    if (hubView.value.kind === 'agy') {
      return [chat.agyVaultError.value, chat.agyProfileError.value || chat.agyFeedback.value,
        activeAccountModelError.value]
    }
    if (hubProvider.value === 'API') return [relay.error || relay.notice]
    if (hubView.value.kind === 'setup') return []
    return [instances.feedback, instances.groupError, instances.codexProviderNotice, activeAccountModelError.value]
  })
  const hubCliMessage = computed(() => chat.cliAgent.value === hubProvider.value &&
    !hubDetailMessages.value.includes(chat.cliMessage.value) ? chat.cliMessage.value : '')
  // 更新和切号进度由对应按钮显示。
  const showHubCli = computed(() => chat.cliAgent.value === hubProvider.value && (chat.cliBusy.value
    ? !['updateCLI', 'checkCLI', 'switchAgyAccount'].includes(chat.cliBusy.value)
    : !!hubCliMessage.value))
  // 连接异常优先在带重试操作的提示条展示。
  const hubFooterError = computed(() => {
    const card = hubCard.value
    if (!card?.error || hubDetailMessages.value.includes(card.error) || card.error === hubCliMessage.value) return ''
    return card.connectionError && !showHubCli.value ? '' : card.error
  })
  const hubMessages = computed(() => [...hubDetailMessages.value, hubCliMessage.value, hubCard.value?.error])

  // 清除已在管理页展示的浮动提示，避免切换账号后再次弹出。
  if (api) watch([api.toast, hubMessages, agentHubOpen], ([toast, messages, open]) => {
    if (open && toast && (messages.includes(toast) || toast === state.notice.value)) api.toast.value = ''
  })

  // 切换模型星标收藏，收藏后在外面对话栏的模型列表中优先置顶显示。
  function toggleModelFavorite(providerName: string, modelId: string) {
    if (!providerName || !modelId) return
    void state.command('favorite', 0, { Lead: providerName, Model: modelId })
  }

  // 刷新当前选中账号的模型目录。
  async function refreshActiveAccountModels() {
    if (hubLocked.value) return
    const v = hubView.value
    if (v.kind === 'profile' && v.provider === 'Codex') {
      const a = selectedAccount.value
      if (!a || a.disabled || a.missing || a.authenticating) return
      autoCatalogFetched.set(a.id, Date.now())
      await state.command('instanceModels', 0, { Profile: a.id }, undefined, undefined, { Force: true })
    } else if (v.kind === 'profile' && v.provider === 'Claude Code') {
      if (selectedAccount.value && !selectedAccount.value.disabled && !selectedAccount.value.missing) {
        await instances.probe(v.id)
      }
    } else if (v.kind === 'agy') {
      await refreshAgy()
    }
  }

  // 手动刷新 Antigravity 登录状态、模型目录与官方剩余额度。
  async function refreshAgy() {
    if (hubLocked.value || chat.agyChecking.value || chat.cliBusy.value) return
    await state.command('refreshAgyModels')
    await state.command('refreshUsage', 0, { Lead: 'Antigravity' })
  }

  // 按当前选中账号装载托管 Codex API / 中转站接口草稿；普通非托管账号不渲染配置表单。
  function hydrateEditingProvider(p: Profile) {
    editingProviderKey.value = ''
    pendingCommittedProvider = null

    const h = instances.health[p.Name]
    if (!p.Claude && h?.AuthMode === 'apikey' && h.Managed) {
      const detected = detectCodexPreset(h.BaseURL || '')
      const providerDraft: EditingProviderDraft = {
        Profile: p.Name,
        preset: detected.preset,
        BaseURL: detected.base,
        OriginalBaseURL: detected.base,
        ProviderName: h.Provider && !['openai', 'custom'].includes(h.Provider.toLowerCase())
          ? h.Provider
          : (detected.preset === 'openrouter' ? 'OpenRouter' : ''),
      }
      editingProvider.value = providerDraft
      editingProviderOriginal.value = JSON.stringify(providerDraft)
    } else {
      editingProvider.value = null
      editingProviderOriginal.value = ''
    }
  }

  // 放弃托管 Codex 接口配置卡的未保存改动并清空临时密钥，还原为已保存快照。
  function discardProfileEdits() {
    editingProviderKey.value = ''
    pendingCommittedProvider = null
    instances.clearCodexProviderState()
    const v = hubView.value
    if (v.kind === 'profile') {
      const latest = instances.config(v.id)
      if (latest) {
        hydrateEditingProvider(latest)
        return
      }
    }
    editingProvider.value = null
    editingProviderOriginal.value = ''
  }

  // 重置当前页的临时表单状态，并立即清空所有临时密钥。
  function resetTransientForms() {
    editingProvider.value = null
    editingProviderOriginal.value = ''
    editingProviderKey.value = ''
    pendingCommittedProvider = null
    mountOpen.value = false
    codexProviderKey.value = ''
    codexProviderForm.value = null
    codexProviderOriginal.value = ''
    codexModelMenuOpen.value = false
    instances.clearCodexProviderState()
    modelsQuery.value = ''
    modelsFavOnly.value = false
    rename.value = undefined
    pendingCloseMount = false
    pendingCloseCodexProvider = ''
  }

  // 检查是否存在未保存的表单改动或临时密钥。
  function hasDirtyDraft() {
    return relay.formDirty || codexProviderDirty.value || editingProfileDirty.value
  }

  // 切换侧栏视图或关闭弹窗前统一检查并确认放弃未保存改动与临时密钥。
  async function confirmDiscardChanges(): Promise<boolean> {
    if (hubBusy.value) return false
    if (relay.formDirty) {
      await relay.closeEditor()
      if (relay.formDirty || hubBusy.value) return false
    }
    if (codexProviderDirty.value) {
      await closeCodexProviderForm()
      if (codexProviderDirty.value || hubBusy.value) return false
    }
    if (editingProfileDirty.value) {
      const msg = editingProviderKey.value
        ? '放弃本次修改并清空刚输入的密钥？'
        : '放弃当前接口配置的未保存修改？'
      if (!await confirmAction('放弃修改', msg, true)) return false
      if (hubBusy.value) return false
      discardProfileEdits()
    }
    return true
  }

  // 将目标视图写入 hubView，并同步底层 relay / instances 视图标志与表单初始状态。
  function applyHubView(target: HubView, opts?: { preserveRelayForm?: boolean; seedBase?: string; seedProtocol?: string }) {
    resetTransientForms()
    instances.feedback = ''
    if (!opts?.preserveRelayForm) relay.notice = ''
    hubView.value = target
    const isApiView = target.kind === 'relay' || (target.kind === 'add' && target.provider === 'API')
    relay.open = isApiView
    instances.claudeTab = (target.kind === 'profile' || target.kind === 'add' || target.kind === 'setup') && target.provider === 'Claude Code'

    if (target.kind === 'profile') {
      const p = instances.config(target.id)
      if (p) {
        hydrateEditingProvider(p)
        triggerProfileAutoChecks(p)
      }
    } else if (target.kind === 'agy') {
      if (hubCard.value?.installed !== false && (!chat.agyCurrent.value || !state.agy.value.length || !!state.agyError.value)) {
        void state.command('agyModels')
      }
    } else if (target.kind === 'relay') {
      const acc = relay.accounts.find(a => a.ID === target.id)
      if (acc) relay.edit(acc)
    } else if (target.kind === 'add' && target.provider === 'API') {
      if (!opts?.preserveRelayForm) relay.edit(undefined, opts?.seedBase, opts?.seedProtocol)
    }
  }

  // 切换到指定本地账号时按需轻触发一次健康检测与 Codex 独立模型目录拉取。
  function triggerProfileAutoChecks(p: Profile) {
    if (!agentHubOpen.value || !visible.value || p.Disabled) return
    const prov: LocalProvider = p.Claude ? 'Claude Code' : 'Codex'
    if (isUninstalled(prov)) return
    const h = instances.health[p.Name]
    if (instances.needsHealthCheck(p.Name)) {
      void instances.probe(p.Name, true)
    }
    if (!p.Claude && !instances.catalogs[p.Name] && !h?.Authenticating) {
      const last = autoCatalogFetched.get(p.Name) || 0
      if (Date.now() - last > 5000) {
        autoCatalogFetched.set(p.Name, Date.now())
        void state.command('instanceModels', 0, { Profile: p.Name })
      }
    }
  }

  // 弹窗打开后按顺序补查其余尚未检测或超过 5 分钟未更新的已启用本地账号，确保左侧状态点及时准确。
  async function refreshUnknownAccounts(skipId = '') {
    const targets = instances.configs.filter(p => {
      if (p.Disabled || p.Name === skipId) return false
      const prov: LocalProvider = p.Claude ? 'Claude Code' : 'Codex'
      if (isUninstalled(prov)) return false
      return instances.needsHealthCheck(p.Name)
    })
    for (const p of targets) {
      if (!agentHubOpen.value || !visible.value) break
      const latest = instances.config(p.Name)
      const h = instances.health[p.Name]
      const prov: LocalProvider = p.Claude ? 'Claude Code' : 'Codex'
      if (latest && !latest.Disabled && !isUninstalled(prov) && !h?.Checking && !h?.Authenticating) {
        await instances.probe(latest.Name, true)
      }
    }
    if (!state.mockHost && state.isBrowser && !isUninstalled('Antigravity') && !chat.agyCurrent.value && !chat.agyChecking.value && !chat.agyNeedsLogin.value && !state.agyError.value) {
      void state.command('agyModels')
    }
  }

  // 带脏表单保护地切换右侧视图；干净态同步切换，避免微任务竞态覆盖后续操作。
  async function navigateToView(target: HubView, opts?: { preserveRelayForm?: boolean; seedBase?: string; seedProtocol?: string }) {
    if (hubBusy.value) return false
    const cur = hubView.value
    const same = cur.kind === target.kind &&
      ((cur.kind === 'agy' && target.kind === 'agy' && (cur.id || agyCurrentSlot) === (target.id || agyCurrentSlot)) ||
        (cur.kind === 'profile' && target.kind === 'profile' && cur.provider === target.provider && cur.id === target.id) ||
        (cur.kind === 'relay' && target.kind === 'relay' && cur.id === target.id) ||
        (cur.kind === 'setup' && target.kind === 'setup' && cur.provider === target.provider) ||
        (cur.kind === 'add' && target.kind === 'add' && cur.provider === target.provider && !opts?.seedBase && !opts?.preserveRelayForm))
    if (same) return true
    if (hasDirtyDraft()) {
      if (!await confirmDiscardChanges()) return false
      if (!agentHubOpen.value) return false
    }
    applyHubView(target, opts)
    return true
  }

  // 计算指定提供商的默认落点视图（未安装优先进入安装引导页，已安装优先定位目标或当前会话绑定账号）。
  function resolveProviderView(name: string, specificId = ''): HubView {
    if (name === 'API') {
      if (specificId && relay.accounts.some(r => r.ID === specificId)) return { kind: 'relay', id: specificId }
      const activeId = state.active.value?.Lead === 'API' ? state.active.value.RelayID : ''
      if (activeId && relay.accounts.some(r => r.ID === activeId)) return { kind: 'relay', id: activeId }
      if (relay.accounts.length) return { kind: 'relay', id: relay.accounts[0].ID }
      return { kind: 'add', provider: 'API' }
    }
    if (name === 'Antigravity') {
      if (isUninstalled('Antigravity')) return { kind: 'setup', provider: 'Antigravity' }
      if (specificId && chat.agyAccounts.value.some(a => a.ID === specificId)) return { kind: 'agy', id: specificId }
      if (chat.agyCurrent.value) {
        return {
          kind: 'agy',
          id: chat.agyAccounts.value.some(a => a.ID === chat.agyCurrent.value) ? chat.agyCurrent.value : agyCurrentSlot,
        }
      }
      return { kind: 'agy', id: agyCurrentSlot }
    }
    const prov: LocalProvider = name === 'Claude Code' ? 'Claude Code' : 'Codex'
    const isClaude = prov === 'Claude Code'
    if (isUninstalled(prov)) return { kind: 'setup', provider: prov }
    if (specificId && instances.configs.some(p => p.Name === specificId && !!p.Claude === isClaude)) {
      return { kind: 'profile', provider: prov, id: specificId }
    }
    const bound = instances.accountFor(prov)
    if (bound && instances.configs.some(p => p.Name === bound && !!p.Claude === isClaude)) {
      return { kind: 'profile', provider: prov, id: bound }
    }
    const first = instances.configs.find(p => !!p.Claude === isClaude)
    if (first) return { kind: 'profile', provider: prov, id: first.Name }
    return { kind: 'add', provider: prov, mode: 'choose' }
  }

  // 根据当前活动对话生效的具体账号（含待生效原位切换目标）计算打开 Agent 管理时的精准默认视图。
  function resolveActiveHubView(): HubView {
    const s = state.active.value
    const sw = chat.pendingSwitch.value
    const lead = chat.activeLead.value || 'Codex'
    if (lead === 'API') return resolveProviderView('API', s?.RelayID || '')
    if (lead === 'Antigravity') return resolveProviderView('Antigravity', (sw?.lead === 'Antigravity' ? sw.agyProfile : s?.AgyProfile) || '')
    if (lead === 'Claude Code') return resolveProviderView('Claude Code', instances.accountFor('Claude Code'))
    return resolveProviderView('Codex', instances.accountFor('Codex'))
  }

  // 点击左侧具体账户行，右侧整页切换到该账号详情（不自动触发切号或改变当前对话）。
  async function selectRailItem(item: RailItem) {
    if (item.kind === 'profile') {
      await navigateToView({ kind: 'profile', provider: item.provider as LocalProvider, id: item.id })
    } else if (item.kind === 'agy') {
      await navigateToView({ kind: 'agy', id: item.id })
    } else {
      await navigateToView({ kind: 'relay', id: item.id })
    }
  }

  // 点击左侧提供商分组头：未安装时进入安装引导页，已安装时定位该组默认账号或新增页。
  async function onRailGroupClick(group: RailGroup) {
    if (group.uninstalled && group.id !== 'API') {
      await navigateToView({ kind: 'setup', provider: group.id })
      return
    }
    await navigateToView(resolveProviderView(group.id))
  }

  // 从添加账号菜单或无快照引导发起添加并登录新 Antigravity Google 账号。
  async function triggerAddAgyAccount() {
    if (agyAddDisabled.value) return
    if (hubView.value.kind !== 'agy') {
      const ok = await navigateToView(resolveProviderView('Antigravity'))
      if (!ok) return
    }
    await chat.addAgyAccount()
  }

  // 在 Agent 管理详情或未登录恢复区发起 Antigravity 静默切号（不改变当前会话）。
  async function switchToAgyAccount(id: string) {
    if (hubLocked.value) return
    await chat.switchAgyAccount(id)
  }

  // 选择平台后立即复位，取消或返回后仍可再次选择同一平台。
  async function onRailAddClick(select: HTMLSelectElement) {
    const group = addGroups.value.find(item => item.id === select.value)
    select.value = ''
    if (!group || group.addDisabled || hubBusy.value) return
    if (group.id === 'Antigravity') {
      await triggerAddAgyAccount()
      return
    }
    await openAddView(group.id)
  }

  // 点击左侧空组引导按钮：Antigravity 定位空态并按需发起登录，其余提供商切到添加页。
  async function onRailEmptyClick(group: RailGroup) {
    if (group.id === 'Antigravity') {
      const ok = await navigateToView({ kind: 'agy', id: agyCurrentSlot })
      if (ok && !chat.agyCurrent.value && (!state.agyError.value || chat.agyNeedsLogin.value)) {
        await connectProvider()
      }
      return
    }
    await openAddView(group.id)
  }

  // 打开指定平台的添加账号页。
  async function openAddView(prov: AddProvider, seedBase?: string, seedProtocol?: string) {
    await navigateToView({ kind: 'add', provider: prov, mode: 'choose' }, { seedBase, seedProtocol })
  }

  // 兼容调用：切换到指定提供商的默认视图。
  async function chooseProvider(name: string) {
    await navigateToView(resolveProviderView(name))
  }

  // 供外部（如主对话栏外置账户切换弹层）一键打开 Agent 管理并精准定位到某个具体账号。
  function openHubAccount(providerName: string, id = '') {
    chat.closePopovers()
    const target = resolveProviderView(providerName, id)
    if (agentHubOpen.value) {
      void navigateToView(target)
      return
    }
    pendingOpenView = target
    usage.openAgentHub()
  }

  // 为当前提供商分配独立目录并引导官方账号登录，创建成功后自动选中该新账号。
  async function addHubAccount() {
    if (hubLocked.value || chat.cliBusy.value || hubCard.value?.installed === false) return
    const prov = hubViewProvider.value
    if (prov !== 'Codex' && prov !== 'Claude Code') return
    instances.claudeTab = prov === 'Claude Code'
    const source = origin.value
    const nextId = instances.nextAccountId(prov === 'Claude Code')
    pendingSelectProfile = { provider: prov, id: nextId }
    const added = await instances.addAccount()
    if (!added) {
      pendingSelectProfile = null
      return
    }
    if (source && source === origin.value) source.id = added
    if (agentHubOpen.value && instances.config(added)) {
      pendingSelectProfile = null
      applyHubView({ kind: 'profile', provider: prov, id: added })
    }
  }

  // 已安装的提供商直接进入登录，未安装时执行安装或恢复自定义路径。
  async function connectProvider() {
    const name = hubViewProvider.value
    if (!agentHubOpen.value || hubLocked.value || !hubCard.value || chat.cliBusy.value || installRequest.value) return
    if (hubCard.value.installed === false) {
      if (settings.globalSettings.value.agent.cliPaths?.[name]) {
        await chat.restoreAgent(name)
        return
      }
      const request = ++serial
      installRequest.value = request
      if (!await chat.manageCLI(name, 'installCLI', request) && installRequest.value === request) {
        installRequest.value = 0
        origin.value = undefined
      }
    } else if (name === 'Antigravity') {
      if (!chat.agyChecking.value && !chat.agyCurrent.value) await chat.manageCLI(name, 'openCLI')
    } else if (name === 'Codex' || name === 'Claude Code') {
      await addHubAccount()
    }
  }

  // 安装回执必须匹配当前请求，安装完成后自动离开 setup 页并按需继续登录。
  watch([chat.cliSeq, chat.cliBusy], ([id, busy]) => {
    if (!installRequest.value || id !== installRequest.value || busy) return
    installRequest.value = 0
    const prov = hubViewProvider.value
    if (hubCard.value?.installed === false && chat.cliAgent.value === prov) return
    if (chat.cliMessage.value || chat.cliAgent.value !== prov) {
      origin.value = undefined
      return
    }
    if (prov === 'Antigravity') {
      applyHubView(resolveProviderView('Antigravity'))
      pendingLogin.value = 'Antigravity'
    } else if (prov === 'Codex' || prov === 'Claude Code') {
      const list = prov === 'Claude Code' ? claudeAccounts.value : codexAccounts.value
      if (!list.length) {
        applyHubView({ kind: 'add', provider: prov, mode: 'choose' })
        void connectProvider()
      } else {
        const selected = instances.accountFor(prov) || list[0].id
        applyHubView({ kind: 'profile', provider: prov, id: selected })
        const available = list.filter(a => !a.disabled)
        if (origin.value?.id === selected || (available.length === 1 && available[0].id === selected)) {
          pendingLogin.value = selected
        }
      }
    }
  })

  // 当前 CLI 安装就绪后（含仅清空 MissingCLI 尚未诊断的场景），同步离开安装引导页。
  watch(() => hubView.value.kind === 'setup' ? isUninstalled(hubView.value.provider) : false, uninstalled => {
    if (hubView.value.kind === 'setup' && !uninstalled && !installRequest.value) {
      applyHubView(resolveProviderView(hubView.value.provider))
    }
  }, { flush: 'sync' })

  // 切换提供商时同步重置安装与回跳会话上下文，防止旧提供商后台登录完成后误关弹窗。
  watch(hubViewProvider, () => {
    installRequest.value = 0
    origin.value = undefined
    pendingLogin.value = ''
  }, { flush: 'sync' })

  // 监听新增登录与挂载目录保存完成：成功时关闭表单并自动选中新账号。
  watch(() => instances.saving, (saving, prev) => {
    if (!prev || saving) return
    if (!instances.feedback) {
      if (pendingCloseMount) {
        mountOpen.value = false
        api?.showToast('已导入配置目录')
      }
      if (pendingSelectProfile && agentHubOpen.value) {
        const target = pendingSelectProfile
        if (instances.config(target.id)) {
          applyHubView({ kind: 'profile', provider: target.provider, id: target.id })
        }
      }
    }
    pendingCloseMount = false
    pendingSelectProfile = null
  }, { flush: 'sync' })

  // 托管接口落盘成功后同步本地基线，清除脏态并防止后续误判接口地址变化。
  function syncCommittedEditingProvider(committed: CommittedProviderSnapshot | null) {
    const ep = editingProvider.value
    if (!ep || (committed && ep.Profile !== committed.Profile)) return
    const committedBase = committed
      ? committed.BaseURL
      : (ep.preset === 'openai' ? 'https://api.openai.com/v1' : ep.BaseURL.trim())
    if (committed) {
      ep.preset = committed.preset
      ep.ProviderName = committed.ProviderName
    }
    ep.BaseURL = committedBase
    ep.OriginalBaseURL = committedBase
    editingProviderOriginal.value = JSON.stringify(ep)
  }

  // 监听托管 Codex API 账号新建/保存/测通回执：新增后自动选中新账号，编辑保存后刷新基线。
  watch(() => instances.codexProviderPending, (pending, prev) => {
    if (!prev || pending) return
    if (pendingCloseCodexProvider) {
      const mode = pendingCloseCodexProvider
      const committed = pendingCommittedProvider
      const addedId = pendingAddedCodexId
      const prevIds = pendingAddedCodexSnapshot
      pendingCloseCodexProvider = ''
      pendingCommittedProvider = null
      pendingAddedCodexId = ''
      pendingAddedCodexSnapshot = new Set()
      if (!instances.codexProviderNotice) {
        if (mode === 'add') {
          codexProviderForm.value = null
          codexProviderOriginal.value = ''
          codexProviderKey.value = ''
          codexModelMenuOpen.value = false
          api?.showToast('已添加 Codex 接口账号')
          const created = (addedId && instances.config(addedId))
            ? addedId
            : instances.configs.find(c => !c.Claude && !prevIds.has(c.Name))?.Name
          if (created && agentHubOpen.value) {
            applyHubView({ kind: 'profile', provider: 'Codex', id: created })
          }
        } else {
          syncCommittedEditingProvider(committed)
          api?.showToast('接口配置已保存')
        }
      }
    } else if (codexProviderForm.value && instances.codexProviderModels.length) {
      codexModelMenuOpen.value = true
    }
  }, { flush: 'sync' })

  // 后端快照回传后，若当前托管接口表单干净则同步最新的托管接口元数据（如首次探测到 apikey+Managed）。
  watch(() => {
    const v = hubView.value
    if (!agentHubOpen.value || v.kind !== 'profile') return ''
    const p = instances.config(v.id)
    const h = instances.health[v.id]
    return JSON.stringify({
      name: p?.Name || '',
      claude: !!p?.Claude,
      mode: h?.AuthMode || '',
      managed: !!h?.Managed,
      base: h?.BaseURL || '',
      prov: h?.Provider || '',
    })
  }, () => {
    const v = hubView.value
    if (!agentHubOpen.value || v.kind !== 'profile' || editingProfileDirty.value || instances.saving || instances.codexProviderPending) return
    const latest = instances.config(v.id)
    if (latest) hydrateEditingProvider(latest)
  })

  // 当前选中的本地账号被删除时，自动落回同组其余账号或该组新增页。
  watch(() => instances.configs.map(c => c.Name), () => {
    if (!agentHubOpen.value || hubView.value.kind !== 'profile') return
    const v = hubView.value
    if (instances.config(v.id)) return
    const remaining = instances.configs.filter(c => !!c.Claude === (v.provider === 'Claude Code'))
    if (remaining.length) applyHubView({ kind: 'profile', provider: v.provider, id: remaining[0].Name })
    else applyHubView({ kind: 'add', provider: v.provider, mode: 'choose' })
  }, { flush: 'sync' })

  // Antigravity 账号列表或当前活跃登录变化时，保持右侧视图与左侧树精准对齐。
  watch(() => [agentHubOpen.value, chat.agyCurrent.value, chat.agyAccounts.value.map(a => a.ID).join(',')] as const,
    ([open, cur], [, prevCur]) => {
      if (!open || hubView.value.kind !== 'agy') return
      const viewId = hubView.value.id || agyCurrentSlot
      const exists = (id: string) => !!id && chat.agyAccounts.value.some(a => a.ID === id)
      if (cur && cur !== prevCur) {
        applyHubView({ kind: 'agy', id: exists(cur) ? cur : agyCurrentSlot })
        return
      }
      if (viewId === agyCurrentSlot && cur && exists(cur)) {
        applyHubView({ kind: 'agy', id: cur })
        return
      }
      if (viewId !== agyCurrentSlot && !exists(viewId)) {
        if (cur) applyHubView({ kind: 'agy', id: exists(cur) ? cur : agyCurrentSlot })
        else if (chat.agyAccounts.value.length) applyHubView({ kind: 'agy', id: chat.agyAccounts.value[0].ID })
        else applyHubView({ kind: 'agy', id: agyCurrentSlot })
      }
    }, { flush: 'sync' })

  // 监听 API 账号增删与表单保存：同步记录已加载列表，新增后自动选中新账号、删除后自动切换。
  watch(() => relay.accounts.map(a => a.ID), (nextIds, prevIds = []) => {
    if (!agentHubOpen.value) return
    const v = hubView.value
    if (v.kind === 'add' && v.provider === 'API') {
      const addedId = nextIds.find(id => !prevIds.includes(id))
      if (addedId) {
        api?.showToast('已添加 API 账号')
        applyHubView({ kind: 'relay', id: addedId })
      }
    } else if (v.kind === 'relay' && !nextIds.includes(v.id)) {
      if (nextIds.length) applyHubView({ kind: 'relay', id: nextIds[0] })
      else applyHubView({ kind: 'add', provider: 'API' })
    }
  }, { flush: 'sync' })

  watch(() => [agentHubOpen.value, hubView.value.kind, hubView.value.kind === 'relay' ? hubView.value.id : '', !!relay.form, relay.busy, !!relay.error] as const,
    ([open, kind, id, hasForm, busy, hasErr], [, prevKind, prevId, prevHasForm, prevBusy]) => {
      if (!open || busy || hasErr) return
      if (kind === 'relay') {
        const acc = relay.accounts.find(a => a.ID === id)
        if (acc && (!hasForm || relay.form?.ID !== acc.ID)) {
          if (prevKind === 'relay' && prevId === id && prevHasForm && !hasForm && prevBusy && !relay.notice) {
            api?.showToast('API 账号已保存')
          }
          relay.edit(acc)
        }
      } else if (kind === 'add' && hubView.value.kind === 'add' && hubView.value.provider === 'API') {
        if (!hasForm || relay.form?.ID) relay.edit()
      }
    })

  // 只在明确未登录时继续授权，不覆盖已有身份，也不在检测失败后反复弹窗。
  watch(() => {
    const id = pendingLogin.value
    if (!id || instances.saving || chat.cliBusy.value) return
    if (hubViewProvider.value === 'Antigravity') {
      if (chat.agyChecking.value) return
      return chat.agyNeedsLogin.value ? 'login' : 'done'
    }
    const a = [...codexAccounts.value, ...claudeAccounts.value].find(item => item.id === id)
    if (a && !a.disabled && !a.missing && (!a.info || a.checking)) return
    return a?.needsLogin && !a.running && !a.queued ? 'login' : 'done'
  }, outcome => {
    if (!outcome) return
    const id = pendingLogin.value
    pendingLogin.value = ''
    if (outcome !== 'login' || hubLocked.value || !agentHubOpen.value) return
    if (hubViewProvider.value === 'Antigravity') void connectProvider()
    else void state.command('loginProfile', 0, { Profile: id })
  })

  // 从对话发起时记住原稿和具体账号，不改变已绑定的会话。
  async function connectFromChat(name: string, id = '') {
    const s = state.active.value
    if (!s || !chat.team.value.includes(name) || agentHubOpen.value) return
    pendingOpenView = resolveProviderView(name, id)
    usage.openAgentHub()
    if (hubLocked.value || hubViewProvider.value !== name) return
    const selected = id || instances.accountFor(name)
    const lead = chat.activeLead.value
    const agyBound = chat.pendingSwitch.value?.lead === 'Antigravity' ? (chat.pendingSwitch.value.agyProfile || '') : (s.AgyProfile || '')
    origin.value = { session: s.ID, lead, name, id: name === 'Antigravity' ? agyBound : selected }
    if (hubCard.value?.installed === false || !id) {
      await connectProvider()
      return
    }
    const a = [...codexAccounts.value, ...claudeAccounts.value].find(item => item.id === id)
    const canRelogin = !!a && (a.needsLogin || (instances.isAuthInvalidHealth(instances.health[id]) && a.authMode !== 'apikey' && a.authMode !== 'custom'))
    if (canRelogin && !a.queued && !a.running && !a.authenticating) {
      await state.command('loginProfile', 0, { Profile: id })
    }
  }

  // 登录成功只把焦点还给原对话，不发送草稿，也不关闭用户手动打开的账号页。
  watch(() => {
    const source = origin.value
    const s = state.active.value
    if (!source) return
    if (s?.ID !== source.session || chat.activeLead.value !== source.lead || !chat.team.value.includes(source.name)) return 'cancel'
    if (installRequest.value || chat.cliBusy.value || instances.saving || hubCard.value?.installed === false) return
    if (source.name === 'Antigravity') {
      if (chat.agyChecking.value || !chat.agyCurrent.value || state.agyError.value) return
      return !source.id || source.id === chat.agyCurrent.value ? 'ready' : 'cancel'
    }
    if (!source.id) return
    if (source.id !== instances.accountFor(source.name)) return 'cancel'
    const h = instances.health[source.id]
    if (instances.isReadyHealth(h) && !h?.Checking && !h?.Authenticating) return 'ready'
  }, status => {
    if (!status) return
    const source = origin.value
    origin.value = undefined
    if (status === 'ready' && source && !hubLocked.value) {
      const s = state.active.value
      if (s?.ID === source.session && !usage.providers.value.has(s.ID) && source.id) {
        if (source.name === 'Codex') s.Profile ||= source.id
        if (source.name === 'Claude Code') s.ClaudeProfile ||= source.id
      }
      agentHubOpen.value = false
      nextTick(() => { if (!agentHubOpen.value && state.current.value === source.session) state.editor.value?.focus() })
    }
  })

  // 行内改名只更新显示名称，回车或失焦保存，Esc 恢复原值。
  function renameAccount(a: Account) {
    const draft = rename.value
    if (!draft || draft.id !== a.id) return
    rename.value = undefined
    const p = instances.config(a.id)
    const label = draft.label.trim()
    if (!p || p.Home !== a.p.Home || !!p.Claude !== !!a.p.Claude || label === a.name || (!label && !p.Label)) return
    void instances.changeProfile('saveProfile', { ...p, Label: label })
  }

  // 直接切换单个本地账号的启用/禁用状态。
  async function toggleAccountEnabled(a: Account, enabled: boolean) {
    if (hubBusy.value || (!enabled && (a.running || a.queued))) return
    const current = instances.config(a.id)
    if (!current || !!current.Disabled === !enabled) return
    await instances.changeProfile('saveProfile', { ...current, Disabled: !enabled })
  }

  // 切换托管 Codex API 账号的服务预设，立即清空临时密钥防跨站发送。
  function applyEditingPreset(id: CodexProviderPresetID) {
    const ep = editingProvider.value
    const preset = codexProviderPresets.find(item => item.id === id)
    if (!ep || !preset || hubBusy.value) return
    ep.preset = id
    ep.BaseURL = preset.base
    ep.ProviderName = preset.providerName
    editingProviderKey.value = ''
    instances.clearCodexProviderState()
  }

  // 编辑托管 Codex API 账号的接口根地址时清理旧模型目录与探测状态。
  function onEditingBaseInput(value: string) {
    const ep = editingProvider.value
    if (!ep) return
    ep.BaseURL = value
    instances.clearCodexProviderState()
  }

  // 在平铺配置卡内发起免费 GET /models 测通并拉取可用模型。
  async function probeEditingProvider() {
    const ep = editingProvider.value
    if (!ep || hubBusy.value) return
    const base = ep.preset === 'openai' ? '' : ep.BaseURL.trim()
    if (ep.preset === 'custom' && !base) {
      instances.codexProviderNotice = '请先填写接口根地址（HTTPS 或本机 HTTP）'
      return
    }
    const key = editingProviderKey.value.trim()
    if (editingProviderBaseChanged.value && !key) {
      instances.codexProviderNotice = '更换接口地址后请重新填写 API 密钥'
      return
    }
    await instances.submitCodexProvider('probeCodexProvider', {
      Profile: ep.Profile,
      BaseURL: base,
      ...(key ? { Key: key } : {}),
    })
  }

  // 校验并保存托管 Codex API / 中转站接口与密钥配置（保留后端其余账号字段，提交后立即清空前端临时密钥）。
  async function saveProfileConfig() {
    const ep = editingProvider.value
    if (!ep || hubBusy.value) return
    const current = instances.config(ep.Profile)
    if (!current || current.Claude) return
    const base = ep.preset === 'openai' ? '' : ep.BaseURL.trim()
    if (ep.preset === 'custom' && !base) {
      instances.codexProviderNotice = '请填写接口根地址（HTTPS 或本机 HTTP）'
      return
    }
    const key = editingProviderKey.value.trim()
    const baseChanged = editingProviderBaseChanged.value
    if (baseChanged && !key) {
      instances.codexProviderNotice = '更换接口地址后请重新填写 API 密钥'
      return
    }
    const providerChanged = JSON.stringify(ep) !== editingProviderOriginal.value || !!key
    if (!providerChanged) return
    const committedBase = ep.preset === 'openai' ? 'https://api.openai.com/v1' : base
    const nextModel = baseChanged ? '' : (current.Model || '')
    const nextEffort = nextModel ? (current.Effort || '') : ''
    const payload: CodexProviderInput = {
      Profile: current.Name,
      Label: current.Label || '',
      Color: /^#[a-fA-F0-9]{6}$/.test(current.Color || '') ? current.Color : '#365bce',
      BaseURL: base,
      ProviderName: ep.ProviderName.trim() || (ep.preset === 'openrouter' ? 'OpenRouter' : ''),
      ...(key ? { Key: key } : {}),
      Model: nextModel,
      Effort: nextEffort,
    }
    // 安全红线：构造请求后立即清空前端临时密钥。
    editingProviderKey.value = ''
    pendingCommittedProvider = {
      Profile: current.Name,
      preset: ep.preset,
      BaseURL: committedBase,
      ProviderName: ep.ProviderName.trim(),
    }
    pendingCloseCodexProvider = 'save'
    const sent = await instances.submitCodexProvider('saveCodexProvider', payload)
    if (!sent) {
      pendingCloseCodexProvider = ''
      pendingCommittedProvider = null
    }
  }

  // 在「添加 Codex 账号」页原地展开 API Key / 第三方中转站表单。
  async function openCodexProviderForm(presetId: CodexProviderPresetID = 'openai') {
    if (hubBusy.value || !instances.canAdd) return
    if (hubView.value.kind === 'add' && hubView.value.provider === 'Codex' && hubView.value.mode === 'provider' && codexProviderForm.value) return
    if (hubView.value.kind !== 'add' || hubView.value.provider !== 'Codex') {
      const ok = await navigateToView({ kind: 'add', provider: 'Codex', mode: 'provider' })
      if (!ok) return
    } else {
      hubView.value = { kind: 'add', provider: 'Codex', mode: 'provider' }
    }
    mountOpen.value = false
    instances.clearCodexProviderState()
    codexProviderKey.value = ''
    codexModelMenuOpen.value = false
    const preset = codexProviderPresets.find(p => p.id === presetId) || codexProviderPresets[0]
    codexProviderPreset.value = preset.id
    const draft: CodexProviderDraft = {
      Profile: '',
      Label: preset.defaultLabel,
      BaseURL: preset.base,
      OriginalBaseURL: preset.base,
      ProviderName: preset.providerName,
      Model: '',
      Effort: '',
    }
    codexProviderForm.value = draft
    codexProviderOriginal.value = JSON.stringify(draft)
  }

  // 切换新建 Codex 接口表单的预设时清空旧密钥与已拉取模型，防止密钥跨站发送。
  function applyCodexPreset(id: CodexProviderPresetID) {
    const f = codexProviderForm.value
    const preset = codexProviderPresets.find(p => p.id === id)
    if (!f || !preset || hubBusy.value) return
    const prevPreset = codexProviderPresets.find(p => p.id === codexProviderPreset.value)
    codexProviderPreset.value = id
    codexProviderKey.value = ''
    codexModelMenuOpen.value = false
    instances.clearCodexProviderState()
    if (!f.Profile && (!f.Label || f.Label === prevPreset?.defaultLabel)) {
      f.Label = preset.defaultLabel
    }
    f.BaseURL = preset.base
    f.ProviderName = preset.providerName
    f.Model = ''
    f.Effort = ''
  }

  // 更新新建 Codex 自定义接口根地址时清理旧模型目录与探测提示。
  function onCodexBaseInput(value: string) {
    const f = codexProviderForm.value
    if (!f) return
    f.BaseURL = value
    codexModelMenuOpen.value = false
    instances.clearCodexProviderState()
  }

  // 更新新建 Codex 接口表单的模型 ID，清空模型时同步清除推理强度。
  function onCodexProviderModelInput(value: string) {
    const f = codexProviderForm.value
    if (!f) return
    f.Model = value
    if (!value.trim()) f.Effort = ''
    if (instances.codexProviderModels.length) codexModelMenuOpen.value = true
  }

  // 从已拉取的 Codex 中转站模型候选列表中选中模型。
  function pickCodexProviderModel(model: string) {
    const f = codexProviderForm.value
    if (!f) return
    f.Model = model
    codexModelMenuOpen.value = false
  }

  // 在新建表单内发起免费 GET /models 测通并拉取模型候选。
  async function probeCodexProviderForm() {
    const f = codexProviderForm.value
    if (!f || hubBusy.value) return
    const base = codexProviderPreset.value === 'openai' ? '' : f.BaseURL.trim()
    if (codexProviderPreset.value === 'custom' && !base) {
      instances.codexProviderNotice = '请先填写接口根地址（HTTPS 或本机 HTTP）'
      return
    }
    const key = codexProviderKey.value.trim()
    if (codexProviderNeedKey.value && !key) {
      instances.codexProviderNotice = '请先填写 API 密钥'
      return
    }
    await instances.submitCodexProvider('probeCodexProvider', {
      BaseURL: base,
      ...(key ? { Key: key } : {}),
    })
  }

  // 对当前 Codex API 账号直接免费测通（原生进程内读取托管目录凭据，前端不接触密钥）。
  async function probeCodexAccountRow(a: Account) {
    if (hubLocked.value || a.p.Claude || a.disabled || a.missing) return
    await instances.submitCodexProvider('probeCodexProvider', { Profile: a.id }, a.id)
  }

  // 提交新建 Codex API Key / Responses 中转站账号，并即刻清空临时密钥。
  async function submitCodexProviderForm() {
    const f = codexProviderForm.value
    if (!f || hubBusy.value) return
    const base = codexProviderPreset.value === 'openai' ? '' : f.BaseURL.trim()
    if (codexProviderPreset.value === 'custom' && !base) {
      instances.codexProviderNotice = '请填写接口根地址（HTTPS 或本机 HTTP）'
      return
    }
    const key = codexProviderKey.value.trim()
    if (codexProviderNeedKey.value && !key) {
      instances.codexProviderNotice = '请填写 API 密钥'
      return
    }
    const model = f.Model.trim()
    const preset = codexProviderPresets.find(p => p.id === codexProviderPreset.value)
    const profileId = f.Profile || instances.nextAccountId(false)
    const payload: CodexProviderInput = {
      Profile: profileId,
      Label: f.Label.trim() || preset?.defaultLabel || '',
      Color: '#365bce',
      BaseURL: base,
      ProviderName: f.ProviderName.trim() || (preset?.id === 'openrouter' ? 'OpenRouter' : ''),
      ...(key ? { Key: key } : {}),
      Model: model,
      Effort: model ? f.Effort : '',
    }
    // 安全红线：构造请求后立即清空前端临时密钥。
    codexProviderKey.value = ''
    codexModelMenuOpen.value = false
    pendingAddedCodexId = profileId
    pendingAddedCodexSnapshot = new Set(instances.configs.filter(c => !c.Claude).map(c => c.Name))
    pendingCloseCodexProvider = 'add'
    await instances.submitCodexProvider('addCodexProvider', payload)
  }

  // 关闭新建 Codex API / 中转站表单，有未提交修改或密钥时先二次确认并彻底清空临时密钥。
  async function closeCodexProviderForm(force = false) {
    if (!codexProviderForm.value || hubBusy.value) return
    if (!force && codexProviderDirty.value) {
      if (!await confirmAction('放弃修改', '放弃本次 Codex 接口配置并清空刚输入的密钥？', true)) return
    }
    codexProviderKey.value = ''
    codexProviderForm.value = null
    codexProviderOriginal.value = ''
    codexModelMenuOpen.value = false
    pendingCloseCodexProvider = ''
    instances.clearCodexProviderState()
    if (hubView.value.kind === 'add' && hubView.value.provider === 'Codex') {
      hubView.value = { kind: 'add', provider: 'Codex', mode: 'choose' }
    }
  }

  // 调用后端原生对话框接口，统一处理取消和错误反馈。
  async function requestInstanceDialog(payload: { Kind: 'folder' | 'cli' }) {
    if (dialogBusy.value || !api) return null
    dialogBusy.value = true
    try {
      const res = await api.apiRequest<DialogResult>('/api/dialog/instance', 'POST', payload)
      if (res.Canceled) return null
      if (res.Error) {
        api.showToast(res.Error)
        return null
      }
      return res
    } catch (err) {
      api.showToast(String(err))
      return null
    } finally {
      dialogBusy.value = false
    }
  }

  // 在「添加账号」页原地展开「导入电脑里已有的配置目录」表单。
  async function openMountForm() {
    if (hubBusy.value || !instances.canMountExisting) return
    const prov: LocalProvider = hubViewProvider.value === 'Claude Code' ? 'Claude Code' : 'Codex'
    if (hubView.value.kind === 'add' && hubView.value.provider === prov && hubView.value.mode === 'mount' && mountOpen.value) return
    if (hubView.value.kind !== 'add' || hubView.value.provider !== prov) {
      const ok = await navigateToView({ kind: 'add', provider: prov, mode: 'mount' })
      if (!ok) return
    } else {
      if (codexProviderDirty.value) {
        await closeCodexProviderForm()
        if (codexProviderDirty.value) return
      } else if (codexProviderForm.value) {
        await closeCodexProviderForm(true)
      }
      hubView.value = { kind: 'add', provider: prov, mode: 'mount' }
    }
    mountForm.value = { Label: '', Home: '' }
    mountOpen.value = true
  }

  // 选择已有本地配置目录填入导入表单。
  async function pickMountFolder() {
    if (hubLocked.value) return
    const res = await requestInstanceDialog({ Kind: 'folder' })
    if (res?.Folder) mountForm.value.Home = res.Folder
  }

  // 关闭「导入已有目录」表单，返回添加方式选择卡片。
  function closeMountForm() {
    mountOpen.value = false
    if (hubView.value.kind === 'add' && (hubView.value.provider === 'Codex' || hubView.value.provider === 'Claude Code')) {
      hubView.value = { kind: 'add', provider: hubView.value.provider, mode: 'choose' }
    }
  }

  // 提交「导入已有目录」创建绑定已有目录的本地账号，内部标识自动分配不重名 ID，成功后自动选中该账号。
  async function submitMountForm() {
    if (hubBusy.value || !mountOpen.value) return
    const prov: LocalProvider = hubViewProvider.value === 'Claude Code' ? 'Claude Code' : 'Codex'
    const claude = prov === 'Claude Code'
    const home = mountForm.value.Home.trim()
    if (!home) {
      instances.feedback = '请选择已有的配置目录'
      return
    }
    const name = instances.nextAccountId(claude)
    const p: Profile = {
      Name: name,
      Home: home,
      Label: mountForm.value.Label.trim(),
      Color: claude ? '#bf6342' : '#365bce',
      Role: '',
      Model: '',
      Effort: '',
      Disabled: false,
      Limit: 3,
      Timeout: 3,
      Claude: claude,
    }
    pendingCloseMount = true
    pendingSelectProfile = { provider: prov, id: name }
    await instances.changeProfile('addProfile', p)
  }

  // 移除已保存的 Antigravity 账号记录与本地凭据快照。
  async function removeSavedAgyAccount(acc: AgyAccount) {
    if (hubLocked.value) return
    await chat.removeAgyAccount(acc)
  }

  // 复制现有 API 账号公开配置（不含密钥）并切到添加 API 账号整页表单。
  async function duplicateRelayAccount(item: Relay) {
    if (hubBusy.value || relay.busy || !!relay.error) return
    if (relay.formDirty) {
      if (!await confirmDiscardChanges()) return
    }
    hubView.value = { kind: 'add', provider: 'API' }
    relay.open = true
    await relay.duplicate(item)
  }

  // 在 API 账号表单中点击取消/放弃修改：新增态返回首个已有账号，编辑态还原为已保存配置。
  async function cancelRelayForm() {
    if (hubBusy.value || relay.busy) return
    await relay.closeEditor()
    if (relay.formDirty) return
    const v = hubView.value
    if (v.kind === 'add' && v.provider === 'API' && relay.accounts.length) {
      applyHubView({ kind: 'relay', id: relay.accounts[0].ID })
    } else if (v.kind === 'relay') {
      const acc = relay.accounts.find(a => a.ID === v.id)
      if (acc) relay.edit(acc)
    }
  }

  // 处理 API 表单内按下 Esc：有未保存修改时确认放弃，表单干净时优雅关闭弹窗。
  function handleRelayEsc() {
    if (hubBusy.value) return
    if (relay.formDirty) {
      void cancelRelayForm()
    } else if (hubView.value.kind === 'add' && hubView.value.provider === 'API' && relay.accounts.length) {
      applyHubView({ kind: 'relay', id: relay.accounts[0].ID })
    } else {
      void closeHub()
    }
  }

  // 确认前后都按稳定标识和实时任务状态检查本地账号归属与可删除性。
  function canRemoveAccount(a: Account) {
    const groupErr = a.provider === 'Claude Code' ? instances.claudeError : instances.profileError
    return !hubLocked.value && !a.running && !a.queued && !a.checking && !a.authenticating && !groupErr
  }

  // 移除当前本地 CLI 账号（保留本地登录目录和历史会话），确认后重查实时运行态防误删。
  async function removeDirectoryAccount(a: Account) {
    if (!canRemoveAccount(a)) return
    if (!await confirmAction('移除账号', '移除「' + a.name + '」？本地登录和历史会话会保留。', true)) return
    if (!agentHubOpen.value) return
    const pool = a.provider === 'Claude Code' ? claudeAccounts.value : codexAccounts.value
    const fresh = pool.find(item => item.id === a.id)
    if (!fresh || fresh.p.Home !== a.p.Home || !canRemoveAccount(fresh)) return
    await instances.changeProfile('removeProfile', fresh.p)
  }

  // 带确认地移除当前 API 账号，确认后复核最新运行与锁定状态。
  async function removeRelayAccount(apiItem: Relay) {
    if (hubLocked.value || relay.busy || !!relay.error || relay.runningCount(apiItem.ID) > 0) return
    if (!await confirmAction('移除账号', '移除「' + apiItem.Name + '」？移除后，原会话仅可查看。', true)) return
    if (!agentHubOpen.value) return
    const savedApi = relay.accounts.find(r => r.ID === apiItem.ID)
    if (!savedApi || savedApi.Base !== apiItem.Base || hubLocked.value || relay.busy || !!relay.error || relay.runningCount(savedApi.ID) > 0) return
    await relay.submit('deleteRelay', savedApi)
  }

  // 从全局设置跳转至 Agent 管理前先安全关闭设置中心。
  async function openAgentHubFromSettings() {
    await settings.requestCloseSettings()
    if (!settings.globalSettingsOpen.value) usage.openAgentHub()
  }

  // 从输入框账户浮层快捷跳转至 Agent 管理（自动定位当前会话账户并收起全部输入栏浮层）。
  function openAgentHubFromPicker() {
    chat.closePopovers()
    usage.openAgentHub()
  }

  // 从 Agent 管理快捷跳转至「用量中心 → 账号额度」前先安全关闭当前弹窗。
  async function openUsageQuotaFromHub() {
    await closeHub()
    if (agentHubOpen.value) return
    usage.scope.value = ''
    usage.showUsage(true)
    usage.usageTab.value = '账号额度'
  }

  // 关闭弹窗前统一执行脏表单与临时密钥安全确认；干净态同步即时关闭。
  async function closeHub() {
    if (hubBusy.value) return
    if (hasDirtyDraft()) {
      if (!await confirmDiscardChanges()) return
    }
    if (!hubLocked.value && !editingProfileDirty.value) agentHubOpen.value = false
  }

  // 键盘快捷键：Ctrl+F 聚焦左侧账号搜索或模型筛选框，Esc 按层级优雅退出。
  function hubKey(e: KeyboardEvent) {
    if (e.isComposing) return
    if (e.key === 'Escape' && (codexModelMenuOpen.value || relay.modelMenuOpen)) {
      codexModelMenuOpen.value = false
      relay.modelMenuOpen = false
      e.preventDefault()
      e.stopPropagation()
      return
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
      const search = hubRoot.value?.querySelector<HTMLInputElement>('.railSearch input[type=search]')
      if (search) {
        e.preventDefault()
        search.focus()
        search.select()
      }
      return
    }
    if (e.key !== 'Escape') return
    e.preventDefault()
    e.stopPropagation()
    if (hubBusy.value) return
    if (relay.formDirty) {
      void cancelRelayForm()
      return
    }
    if (codexProviderDirty.value) {
      void closeCodexProviderForm()
      return
    }
    if (editingProfileDirty.value) {
      void confirmDiscardChanges()
      return
    }
    if (hubSearch.value) {
      hubSearch.value = ''
      return
    }
    if (modelsQuery.value) {
      modelsQuery.value = ''
      return
    }
    if (codexProviderForm.value) {
      void closeCodexProviderForm(true)
      return
    }
    if (mountOpen.value) {
      closeMountForm()
      return
    }
    void closeHub()
  }

  // 打开 Agent 管理时精准定位到当前对话使用的具体账号（或外部显式指定目标），首次缺少诊断数据时轻探测一次。
  watch(agentHubOpen, open => {
    if (open) {
      now.value = Date.now()
      hubSearch.value = ''
      const target = pendingOpenView || resolveActiveHubView()
      pendingOpenView = null
      applyHubView(target)
      if (!autoDiagnosed && !state.mockHost && state.isBrowser && !usage.diagnostics.value.length && !chat.diagnosing.value) {
        autoDiagnosed = true
        void chat.diagnoseCLI()
      }
      void refreshUnknownAccounts(target.kind === 'profile' ? target.id : '')
      nextTick(() => hubRoot.value?.focus())
    } else {
      void chat.cancelAgyLogin()
      installRequest.value = 0
      origin.value = undefined
      pendingLogin.value = ''
      pendingOpenView = null
      hubSearch.value = ''
      resetTransientForms()
    }
  }, { flush: 'sync' })

  return {
    // Master-Detail 核心视图与导航
    hubView, hubViewProvider, hubProvider, hubCard, showHubCli, hubDetailMessages, hubMessages, hubCliMessage, hubFooterError, hubDetailKey, hubRoot, hubKey, hubBusy, hubLocked, showAccounts,
    hubSearch, railSearchVisible, addGroups, railGroups, railFilteredCount, totalRailAccounts, isRailItemActive,
    selectRailItem, onRailGroupClick, onRailAddClick, onRailEmptyClick, openAddView, chooseProvider, openHubAccount, selectHubAccount: openHubAccount, closeHub,
    detailHeaderTitle,

    // 具体选中账户与操作
    codexAccounts, claudeAccounts, selectedAccount, selectedRelay,
    installRequest, connectProvider, connectFromChat,
    refreshAgy, addHubAccount, rename, renameAccount, toggleAccountEnabled,
    canRemoveAccount, removeDirectoryAccount,
    duplicateRelayAccount, cancelRelayForm, handleRelayEsc, removeRelayAccount,

    // 页脚版本升级
    cliUpdateVersion,

    // 托管 Codex API 接口与密钥配置
    editingProfileDirty, editingProvider, editingProviderKey, editingProviderBaseChanged,
    applyEditingPreset, onEditingBaseInput, probeEditingProvider, saveProfileConfig, discardProfileEdits,

    // 添加账号（Codex API/中转站、导入已有目录）
    codexProviderPresets, codexProviderForm, codexProviderKey, codexProviderPreset, codexProviderDirty,
    codexProviderBaseChanged, codexProviderNeedKey, codexProviderFilteredModels, codexProviderNoticeOk, codexModelMenuOpen,
    openCodexProviderForm, applyCodexPreset, onCodexBaseInput, onCodexProviderModelInput, pickCodexProviderModel,
    probeCodexProviderForm, probeCodexAccountRow, submitCodexProviderForm, closeCodexProviderForm,
    mountOpen, mountForm, openMountForm, pickMountFolder, closeMountForm, submitMountForm,

    // Antigravity
    agyLimits, agySourceInfo, selectedAgyId, selectedAgyAccount, agySelectedIsCurrent, agySelectedCanSnapshot,
    agySelectedSourceInfo, agySelectedSnapshotTime, agyRecoverableAccounts, agyInactiveName, renameInactiveAgyAccount,
    agyAddDisabled, agyAddTitle, agySnapshotActionTitle, agySwitchDisabled, agySwitchTitle,
    formatAgySnapshotTime, triggerAddAgyAccount, switchToAgyAccount, removeSavedAgyAccount,

    // 模型列表与收藏（极简核心）
    modelsQuery, modelsFavOnly, activeAccountModels, activeAccountTotalModels, activeAccountStarCount, activeAccountModelError,
    toggleModelFavorite, refreshActiveAccountModels,

    // 外部快捷入口
    openAgentHubFromSettings, openAgentHubFromPicker, openUsageQuotaFromHub,
  }
}
