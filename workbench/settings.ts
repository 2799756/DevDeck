import { remoteSettings } from './remoteSettings'
import { confirmAction } from './confirm'
import { computed, nextTick, ref, shallowRef, watch } from 'vue'
import type { GlobalSettings, OpenerInfo, ProjectSort, ShellOption } from './types'
import type { createApi } from './api'
import type { createServices } from './services'
import type { PanelState } from './panel'

// 与 Go 默认配置保持一致，每次独立分配可编辑集合。
export function defaultGlobalSettings(): GlobalSettings {
  return {
    general: { autostart:false, trayResident:false, closeBehavior:'exit', startView:'chat', defaultOpener:'' },
    appearance: { theme:'system', fontSize:'md', fontSans:'', fontMono:'', density:'normal' },
    workbench: { sidebarOpen:true, sidebarWidth:256, dockOpen:false, dockHeight:220, fileDrawerOpen:false,
      windowW:0, windowH:0, windowX:0, windowY:0, rememberLayout:true },
    agent: { defaultLead:'Codex', defaultModels:{}, defaultEfforts:{}, defaultFast:'', sendKey:'enter', defaultWrite:false, defaultFull:false, steerByDefault:true, promptSuggestions:false, parallelLimit:3, customPrompts:[], recentModels:{} },
    context: { warn70:70, warn85:85, warn95:95, autoCompactHint:true, detectRuleFiles:true },
    usage: { defaultRange:'本月', dailyTokenWarn:0, monthlyUSDWarn:0, quotaLowPercent:20 },
    git: { developmentMode:'smart', branchPrefix:'feat/', commitTemplate:'', worktreeDir:'' },
    terminal: { defaultShell:'cmd', fontSize:12, historyLimit:100, persistHistory:true, favoriteCommands:[] },
    notifications: { onApproval:true, onComplete:true, onFailure:true, flashTaskbar:true, soundEnabled:false },
    shortcuts: { enabled:true, bindings:{ palette:'Ctrl+K', dock:'Ctrl+L', settings:'Ctrl+,', newSession:'Ctrl+N', files:'Ctrl+B', snip:'Ctrl+Alt+S', snipNew:'Ctrl+Alt+A' } },
    privacy: { maxSessions:100, historyRetentionDays:0 },
    advanced: { pollIntervalMs:1200, diagnosticLevel:'normal' },
  }
}

type TabKey = 'general' | 'agent' | 'git' | 'notifications' | 'shortcuts' | 'system'
type FieldSpec = {
  id: string
  section?: keyof GlobalSettings
  prop?: string
  keywords: string
  isModified?: (draft: GlobalSettings, base: GlobalSettings) => boolean
  reset?: (draft: GlobalSettings, source: GlobalSettings) => void
}
type TabSpec = { key: TabKey; label: string; fields: FieldSpec[] }

const defaults = defaultGlobalSettings()
// 兼容旧分类标识，外部入口或斜杠命令仍可准确定位到合并后的分类。
const tabAliases: Record<string, TabKey> = {
  general: 'general', appearance: 'general', workbench: 'general', context: 'general',
  agent: 'agent',
  git: 'git', terminal: 'git',
  notifications: 'notifications', usage: 'notifications',
  shortcuts: 'shortcuts',
  system: 'system', privacy: 'system', advanced: 'system',
}

// 仅索引设置名称与常用别名，避免读取用户的命令、路径和提示词内容。
const settingsTabSpecs: TabSpec[] = [
  {
    key: 'general', label: '通用与外观',
    fields: [
      { id:'autostart', section:'general', keywords:'开机自启 Windows 登录 自启动' },
      { id:'startView', section:'general', keywords:'启动时显示 默认页面 对话工作台 服务总览' },
      { id:'defaultOpener', section:'general', keywords:'默认外部打开 编辑器 工具 VS Code IDEA Fork 打开目录' },
      { id:'rememberLayout', section:'workbench', keywords:'记忆窗口与面板布局 重置布局 侧栏 抽屉 文件树' },
      { id:'theme', section:'appearance', keywords:'主题 主题模式 深色 浅色 跟随系统' },
      { id:'fontSize', section:'appearance', keywords:'界面字号 大小 小 标准 大' },
      { id:'density', section:'appearance', keywords:'界面密度 紧凑 适中 舒展' },
      { id:'fontSans', section:'appearance', keywords:'正文字体 字体' },
      { id:'fontMono', section:'appearance', keywords:'等宽代码字体 代码字体 字体' },
    ],
  },
  {
    key: 'agent', label: 'Agent',
    fields: [
      { id:'sendKey', section:'agent', keywords:'发送快捷键 Enter Ctrl+Enter 换行 发送' },
      { id:'promptSuggestions', section:'agent', keywords:'下一句建议 预测 对话 补全 Tab Codex Claude Code' },
      { id:'steerByDefault', section:'agent', keywords:'运行中点击发送 排队 立即补充' },
      { id:'parallelLimit', section:'agent', keywords:'并行任务上限 并发' },
      { id:'customPrompts', section:'agent', keywords:'常用提示词 快捷 模板' },
    ],
  },
  {
    key: 'git', label: 'Git 与终端',
    fields: [
      { id:'developmentMode', section:'git', keywords:'默认开发模式 自动 当前目录 独立工作树 并行开发' },
      { id:'branchPrefix', section:'git', keywords:'新建分支前缀 分支 feat' },
      { id:'worktreeDir', section:'git', keywords:'Worktree 父目录 工作树 目录 浏览' },
      { id:'defaultShell', section:'terminal', keywords:'默认 Shell 终端 命令行 CMD PowerShell Git Bash' },
      { id:'termFontSize', section:'terminal', prop:'fontSize', keywords:'终端字号 Shell 字体 大小' },
      { id:'favoriteCommands', section:'terminal', keywords:'常用命令收藏 终端 快捷命令' },
    ],
  },
  {
    key: 'notifications', label: '通知与用量',
    fields: [
      { id:'flashTaskbar', section:'notifications', keywords:'后台任务栏闪烁 任务栏 提醒 通知 后台' },
      { id:'soundEnabled', section:'notifications', keywords:'提示音 声音 开关 试听 通知' },
      { id:'onApproval', section:'notifications', keywords:'等待审批 审批 提醒 提示音' },
      { id:'onComplete', section:'notifications', keywords:'任务完成 完成 提醒 提示音' },
      { id:'onFailure', section:'notifications', keywords:'任务失败 超时 失败 提醒 提示音' },
      { id:'dailyTokenWarn', section:'usage', keywords:'每日 Token 预警 用量 阈值' },
      { id:'monthlyUSDWarn', section:'usage', keywords:'每月费用预警 USD 美元 用量 阈值' },
      { id:'quotaLowPercent', section:'usage', keywords:'官方低额度提醒 额度 百分比 用量' },
    ],
  },
  {
    key: 'shortcuts', label: '快捷键',
    fields: [
      { id:'enabled', section:'shortcuts', keywords:'启用全局快捷键 键盘' },
      { id:'bindings', section:'shortcuts', keywords:'组合键 绑定 搜索历史对话 底部面板 设置中心 新建独立对话 项目文件 截图' },
    ],
  },
  {
    key: 'system', label: '数据与系统',
    fields: [
      { id:'remoteAccess', keywords:'手机 远程访问 配对 授权 邀请 HTTPS' },
      { id:'maxSessions', section:'privacy', keywords:'活跃会话上限 数量 归档 隐私' },
      { id:'pollIntervalMs', section:'advanced', keywords:'前台采样间隔 性能 轮询 ms' },
      { id:'openDataDir', keywords:'配置数据目录 本地配置 文件夹 打开目录' },
      { id:'report', keywords:'脱敏诊断报告 复制 导出 诊断' },
      { id:'cleanup', keywords:'清理本地数据 清空终端历史 清理归档会话' },
    ],
  },
]

const shortcutDefs = Object.entries(defaults.shortcuts.bindings).map(([key,value],i)=>({
  key, label:['搜索历史对话','底部面板','设置中心','新建独立对话','项目文件','截图到当前对话（全局）','截图到新对话（全局）'][i], default:value, desc:'默认 '+value,
}))
type Response = { settings: GlobalSettings; shells: ShellOption[]; autostartSupported: boolean; openers?: OpenerInfo[] }

// 将键盘事件转为后端支持的组合键。
function chord(e: KeyboardEvent) {
  const key = e.key === ' ' ? 'Space' : e.key.replace(/^Arrow/,'').replace(/^Escape$/,'Esc')
  return [e.ctrlKey && 'Ctrl', e.altKey && 'Alt', e.shiftKey && 'Shift', e.metaKey && 'Win',
    key.length===1 ? key.toUpperCase() : key].filter(Boolean).join('+')
}

// 克隆配置，避免取消编辑时污染运行状态。
function clone(s: GlobalSettings): GlobalSettings { return JSON.parse(JSON.stringify(s)) }

// Go 返回的映射按键名排序，比较时忽略对象属性顺序并保留数组顺序。
function settingsSignature(value:unknown):string {
  return JSON.stringify(value,(_,item)=>item && typeof item==='object' && !Array.isArray(item)
    ? Object.fromEntries(Object.keys(item).sort().map(key=>[key,item[key]])) : item)
}

// 判断单个字段相对基准配置是否有变动，纯操作项始终视为未修改。
function fieldDiffers(field: FieldSpec, draft: GlobalSettings, base: GlobalSettings): boolean {
  if (field.isModified) return field.isModified(draft, base)
  if (!field.section) return false
  const prop = field.prop || field.id
  const d = draft[field.section] as Record<string, unknown>
  const b = base[field.section] as Record<string, unknown>
  return settingsSignature(d[prop]) !== settingsSignature(b[prop])
}

// 将单个字段还原为指定来源值，跳过仅供触发动作的条目。
function resetField(field: FieldSpec, draft: GlobalSettings, source: GlobalSettings) {
  if (field.reset) { field.reset(draft, source); return }
  if (!field.section) return
  const prop = field.prop || field.id
  const target = draft[field.section] as Record<string, unknown>
  const values = source[field.section] as Record<string, unknown>
  if (prop in values) target[prop] = values[prop]
}

// 集中处理设置草稿、持久化与系统交互。
export function createSettings(state: PanelState, api: ReturnType<typeof createApi>) {
  const { apiRequest, showToast, copyPlainText } = api
  const offline = state.mockHost || !state.isBrowser
  const globalSettings = ref(defaultGlobalSettings()), globalDraft = ref(defaultGlobalSettings())
  const draftBase = shallowRef(defaultGlobalSettings())
  const globalSettingsOpen = ref(false), globalTab = ref<string>('general'), globalSaving = ref(false)
  const settingsQuery = ref('')
  const customFont = ref({fontSans:false, fontMono:false})
  const browsingWorktreeDir = ref(false)
  // 首次显示外观设置时，用两种回退字体测量常用字体是否可用。
  const fontFields = computed(() => {
    const ctx = typeof document === 'undefined' ? null : document.createElement?.('canvas')?.getContext?.('2d')
    // 已安装的字体在不同回退设置下应得到相同的拉丁字符宽度。
    function available(name:string) {
      if(!ctx) return true
      ctx.font = '32px "' + name + '", monospace'
      const width = ctx.measureText('WiM0123').width
      ctx.font = '32px "' + name + '", sans-serif'
      return width === ctx.measureText('WiM0123').width
    }
    return [
      {key:'fontSans' as const, label:'正文字体', options:['SF Pro Text','Inter','PingFang SC','HarmonyOS Sans SC','MiSans','Noto Sans SC','思源黑体 CN','Segoe UI Variable Text','Segoe UI Variable','Segoe UI','微软雅黑','Microsoft YaHei UI','等线','宋体','楷体','Arial','Calibri','Verdana'].filter(available)},
      {key:'fontMono' as const, label:'等宽代码字体', options:['SF Mono','JetBrains Mono','Cascadia Mono','Cascadia Code','Fira Code','Maple Mono','Sarasa Mono SC','Source Code Pro','Consolas','Lucida Console','Courier New'].filter(available)}
    ]
  })
  // 自定义模式保留当前值，避免输入过程中切回预设。
  function selectFont(key:'fontSans'|'fontMono', value:string) {
    customFont.value[key] = value === 'custom'
    if(!customFont.value[key]) globalDraft.value.appearance[key] = value
  }
  // 按合并后的分类标出尚未保存的修改，恢复原值时自动清除。
  const changedTabs = computed(() => new Set<string>(settingsTabSpecs
    .filter(tab => tab.fields.some(field => fieldDiffers(field, globalDraft.value, draftBase.value)))
    .map(tab => tab.key)))
  const settingsDirty = computed(() => changedTabs.value.size > 0)
  const modifiedOnly = ref(false)
  // 只比较界面管理的字段，跳过 CLI 路径、窗口坐标和仅供操作的按钮。
  const matchingTabs = computed(() => {
    const terms = settingsQuery.value.trim().toLowerCase().split(/\s+/).filter(Boolean)
    return settingsTabSpecs.map(tab => {
      const matches = tab.fields.filter(field => {
        if (modifiedOnly.value && !fieldDiffers(field, globalDraft.value, defaults)) return false
        if (!terms.length) return true
        const text = [tab.key, tab.label, field.id, field.prop || '', field.keywords].join(' ').toLowerCase()
        return terms.every(term => text.includes(term))
      })
      return { key: tab.key, label: tab.label, fields: new Set(matches.map(f => f.id)) }
    }).filter(tab => tab.fields.size)
  })
  // 页头和可见字段使用同一条筛选结果，无匹配项时保留搜索框。
  const settingsPage = computed(()=>matchingTabs.value.find(t=>t.key===globalTab.value))
  const visibleSettings = computed(()=>settingsPage.value?.fields ?? new Set<string>())
  // 判断当前分组卡片内是否至少有一个可见设置项，搜索时自动隐藏空卡片。
  function hasVisibleSettings(...ids: string[]) {
    const set = visibleSettings.value
    return ids.some(id => set.has(id))
  }
  // 保留当前分类，清除所有筛选条件。
  function clearSettingsSearch(){
    settingsQuery.value=''
    modifiedOnly.value=false
  }
  // 逐项还原界面可编辑的偏好，保留其他入口管理的数据。
  function restoreSettings(all:boolean, undo=false){
    const tab=globalTab.value
    const source=undo ? clone(globalSettings.value) : defaultGlobalSettings()
    for(const spec of settingsTabSpecs){
      if(!all && spec.key!==tab) continue
      for(const field of spec.fields) resetField(field, globalDraft.value, source)
      if(spec.key==='general') customFont.value={fontSans:false,fontMono:false}
    }
    capturingShortcut.value=''
  }
  // 一键复位侧栏、文件树与底栏位置尺寸，不改动其他未保存草稿。
  async function resetWorkbenchLayout() {
    if (globalSaving.value) return
    const def = defaultGlobalSettings().workbench
    const reset = {
      sidebarOpen: def.sidebarOpen, sidebarWidth: def.sidebarWidth,
      dockOpen: def.dockOpen, dockHeight: def.dockHeight, fileDrawerOpen: def.fileDrawerOpen,
    }
    globalSaving.value=true
    const resetLayout = (s:GlobalSettings) => Object.assign(s.workbench, reset)
    const ok=await writeSettings(resetLayout, () => resetLayout(globalSettings.value))
    globalSaving.value=false
    if(!ok) return
    Object.assign(globalDraft.value.workbench, reset)
    services?.setDockPlacement?.('bottom')
    if (services?.dockRightSize) services.dockRightSize.value = 460
    if (services?.fileDrawerWidth) services.fileDrawerWidth.value = 0
    applySettings()
    if(globalSettingsOpen.value) refreshAppearance()
    showToast('已恢复默认布局')
  }
  // 搜索自动定位到首个匹配分类，切换页面时结束快捷键录制。
  watch(matchingTabs, tabs => {
    if (tabs.length && !tabs.some(tab => tab.key === globalTab.value)) globalTab.value = tabs[0].key
  }, {flush:'sync'})
  watch(globalTab, () => { capturingShortcut.value = '' })
  const capturingShortcut = ref(''), diagExportBusy = ref(false), autostartSupported = ref(false)
  const shells = ref<ShellOption[]>([]), fileDrawerOpen = ref(false)
  let services: ReturnType<typeof createServices>
  const media = window.matchMedia?.('(prefers-color-scheme: dark)')
  // 同步页面和标题栏，用户字体只覆盖首选项，保留中英文回退。
  function applyAppearance(s: GlobalSettings) {
    if(typeof document==='undefined') return
    const root=document.documentElement, a=s.appearance
    if(a.theme==='system') delete root.dataset.theme
    else root.dataset.theme=a.theme
    const dark=a.theme==='system' ? !!media?.matches : a.theme==='dark'
    state.darkTheme.value=dark
    services?.frameAction('theme',{dark})
    root.dataset.fontSize=a.fontSize
    root.dataset.density=a.density
    for(const [key,font] of [['--custom-sans',a.fontSans],['--custom-mono',a.fontMono]]) {
      if(font.trim()) root.style.setProperty(key,JSON.stringify(font.trim()))
      else root.style.removeProperty(key)
    }
    root.style.setProperty('--side-w',s.workbench.sidebarWidth+'px')
    root.style.setProperty('--fs-term',s.terminal.fontSize+'px')
  }
  // 拖动时仅预览宽度，松手后按布局偏好保存一次。
  function resizeSidebar(e: PointerEvent) {
    if (e.button !== 0) return
    const handle = e.currentTarget as HTMLElement
    const left = handle.parentElement!.getBoundingClientRect().left
    const layout = globalSettings.value.workbench
    let width = layout.sidebarWidth
    handle.setPointerCapture(e.pointerId)
    handle.onpointermove = ev => {
      width = Math.max(180, Math.min(420, Math.round(ev.clientX-left)))
      document.documentElement.style.setProperty('--side-w', width+'px')
    }
    handle.onlostpointercapture = () => {
      handle.onpointermove = handle.onlostpointercapture = null
      if (layout.rememberLayout && width !== layout.sidebarWidth) {
        layout.sidebarWidth = width
        void persistSettings()
      }
    }
  }
  // 关闭预览后恢复已保存的配置。
  function refreshAppearance() { applyAppearance(globalSettingsOpen.value ? globalDraft.value : globalSettings.value) }
  media?.addEventListener?.('change',refreshAppearance)
  watch(()=>[globalDraft.value.appearance,globalDraft.value.workbench.sidebarWidth,globalDraft.value.terminal.fontSize],
    ()=>{ if(globalSettingsOpen.value) refreshAppearance() },{deep:true})
  // 应用布局并同步旧快捷键开关。
  function applySettings() {
    const s=globalSettings.value, w=s.workbench
    state.shortcuts.value=s.shortcuts.enabled
    state.sidebarOpen.value=w.sidebarOpen
    services.dock.value=w.dockOpen
    services.dockSize.value=w.dockHeight
    fileDrawerOpen.value=w.fileDrawerOpen
    applyAppearance(s)
  }
  let loaded=offline, layoutTimer:number|undefined
  // 侧栏与服务总览共用排序偏好，不受窗口布局记忆开关影响。
  const projectSort = computed<ProjectSort>({
    get: () => globalSettings.value.workbench.projectSort ?? 'manual',
    set(mode) {
      if (globalSettings.value.workbench.projectSort === mode) return
      globalSettings.value.workbench.projectSort = mode
      if (globalSettingsOpen.value) globalDraft.value.workbench.projectSort = mode
      void persistSettings()
    },
  })
  // 启动时加载设置，读取失败时禁止用默认值覆盖磁盘。
  async function initSettings(svc: ReturnType<typeof createServices>) {
    services=svc
    if(!offline) {
      try {
        const r=await apiRequest<Response>('/api/settings')
        if(!r?.settings) throw Error('未收到全局设置')
        globalSettings.value=r.settings
        shells.value=r.shells??[]
        autostartSupported.value=r.autostartSupported
        if (state.openers && !state.openers.value.length && r.openers?.length) state.openers.value = r.openers
        loaded=true
      } catch(err) { showToast('读取设置失败：'+err); return }
    }
    // 仅在没有持久化偏好时尝试迁移当前端口可读的旧版排序。
    if (!globalSettings.value.workbench.projectSort) {
      try {
        const old = window.localStorage.getItem('orvix.projectSort')
        if (old === 'recent' || old === 'name' || old === 'running') projectSort.value = old
      } catch {}
    }
    applySettings()
    services.servicesOpen.value=globalSettings.value.general.startView==='services'
    watch([state.sidebarOpen,svc.dock,svc.dockSize,fileDrawerOpen],([sidebarOpen,dockOpen,dockHeight,drawer])=>{
      const w=globalSettings.value.workbench
      if(!w.rememberLayout || (sidebarOpen===w.sidebarOpen && dockOpen===w.dockOpen && dockHeight===w.dockHeight && drawer===w.fileDrawerOpen)) return
      Object.assign(w,{sidebarOpen,dockOpen,dockHeight,fileDrawerOpen:drawer})
      if(offline) return
      window.clearTimeout(layoutTimer)
      layoutTimer=window.setTimeout(()=>{ layoutTimer=undefined; void persistSettings() },400)
    })
  }
  let queue=Promise.resolve(true)
  // 重启前先提交防抖中的布局，不提交弹窗中的未保存修改。
  async function waitForSettings() {
    await nextTick()
    if(layoutTimer!==undefined){
      window.clearTimeout(layoutTimer)
      layoutTimer=undefined
      return persistSettings()
    }
    return queue
  }
  // 排到队首时才读取最新配置，显式保存成功后只回写本次提交的字段。
  function writeSettings(prepare?:(s:GlobalSettings)=>void, commit?:(saved:GlobalSettings)=>void) {
    queue=queue.then(async()=>{
      if(!loaded){ showToast('设置尚未加载，请重新打开工作台'); return false }
      try {
        const snapshot=clone(globalSettings.value)
        prepare?.(snapshot)
        const saved=offline?snapshot:(await apiRequest<Response>('/api/settings','POST',snapshot))?.settings
        if(!saved) throw Error('未收到已保存的全局设置')
        commit?.(saved)
        return true
      } catch(err) { showToast('保存设置失败：'+err); return false }
    })
    return queue
  }
  function persistSettings() { return writeSettings() }
  // 切换并保存显式主题。
  function switchTheme(){
    globalSettings.value.appearance.theme=state.darkTheme.value?'light':'dark'
    refreshAppearance()
    void persistSettings()
  }
  // 打开独立的全局设置草稿，自动兼容旧分类名。
  function openGlobalSettings(tab='general') {
    clearSettingsSearch()
    draftBase.value=clone(globalSettings.value)
    globalDraft.value=clone(globalSettings.value)
    customFont.value={fontSans:false,fontMono:false}
    globalTab.value=tabAliases[tab] || 'general'
    globalSettingsOpen.value=true
  }
  // 撤销未保存的外观预览。
  function closeGlobalSettings() {
    if(globalSaving.value) return
    globalSettingsOpen.value=false
    capturingShortcut.value=''
    refreshAppearance()
  }
  // 防止误点背景或按 Esc 丢失多页修改。
  async function requestCloseSettings(){
    if(globalSaving.value) return
    if(!settingsDirty.value || await confirmAction('放弃修改','尚未保存的设置将丢失。确定放弃修改？',true)) closeGlobalSettings()
  }
  // 搜索和保存仅在设置窗口内响应，录制快捷键时不拦截。
  function settingsKey(e:KeyboardEvent){
    if(capturingShortcut.value || e.isComposing || !e.ctrlKey || e.altKey || e.shiftKey) return
    const key=e.key.toLowerCase()
    if(key!=='s' && key!=='f') return
    e.preventDefault()
    e.stopPropagation()
    if(key==='f'){
      const search=document.querySelector<HTMLInputElement>('.settingsSearch input')
      search?.focus()
      search?.select()
    }
    else if(settingsDirty.value) void saveGlobalSettings()
  }
  // 跨分类校验数值，避免隐藏页面中的空值导致整份设置保存失败。
  const settingsIssue=computed(()=>{
    const {agent:a,usage:u,terminal:t,privacy:p,advanced:d}=globalDraft.value
    const ranges:[TabKey,string,number,number,number][]=[
      ['agent','并行任务上限',a.parallelLimit,1,8],
      ['git','终端字号',t.fontSize,10,18],
      ['notifications','低额度提醒',u.quotaLowPercent,0,100],
      ['system','活跃会话上限',p.maxSessions,20,300],
      ['system','采样间隔',d.pollIntervalMs,500,5000],
    ]
    for(const [tab,name,value,min,max] of ranges){
      if(!Number.isInteger(value) || value<min || value>max) return {tab,message:name+'需为 '+min+'–'+max+' 的整数'}
    }
    if(!Number.isSafeInteger(u.dailyTokenWarn) || u.dailyTokenWarn<0) return {tab:'notifications',message:'每日 Token 预警需为非负整数'}
    if(!Number.isFinite(u.monthlyUSDWarn) || u.monthlyUSDWarn<0) return {tab:'notifications',message:'每月费用预警需为非负数'}
  })
  // 清除筛选后定位到需要修正的分类。
  function locateSettingsIssue(){
    const issue=settingsIssue.value
    if(!issue) return
    clearSettingsSearch()
    globalTab.value=issue.tab
  }
  // 保存成功后再应用配置。
  async function saveGlobalSettings() {
    if(globalSaving.value) return
    if(settingsIssue.value) return locateSettingsIssue()
    globalSaving.value=true
    const draft=clone(globalDraft.value)
    const fields=settingsTabSpecs.flatMap(tab=>tab.fields).filter(field=>fieldDiffers(field,draft,draftBase.value))
    const copyChanges=(target:GlobalSettings,source:GlobalSettings)=>{
      for(const field of fields) resetField(field,target,source)
    }
    const ok=await writeSettings(s=>copyChanges(s,draft),saved=>copyChanges(globalSettings.value,saved))
    globalSaving.value=false
    if(ok){
      draftBase.value=draft
      closeGlobalSettings()
      applySettings()
      showToast('设置已保存')
    }
  }
  // 仅重置草稿，允许取消。
  function resetGlobalSettingsToDefault(){
    restoreSettings(true)
  }
  // 开始录制指定操作。
  function startShortcutCapture(key:string){ capturingShortcut.value=key }
  // 拒绝重复绑定和不支持的组合。
  function recordShortcutKey(e:KeyboardEvent,key=capturingShortcut.value) {
    if(!key || key!==capturingShortcut.value) return
    e.preventDefault?.()
    e.stopPropagation?.()
    if(e.key==='Escape'){ capturingShortcut.value=''; return }
    if(['Control','Alt','Shift','Meta'].includes(e.key)) return
    const value=chord(e), bindings=globalDraft.value.shortcuts.bindings
    if(!/^(?:(?:Ctrl|Alt|Shift|Win)\+)*(?:F(?:[1-9]|1\d|2[0-4])|[A-Z0-9,./;=-]|Enter|Space|Tab|Delete|Backspace|Up|Down|Left|Right|Home|End)$/.test(value) ||
       (!value.includes('+')&&!/^F\d+$/.test(value))) return showToast('请使用组合键或功能键')
    if(Object.entries(bindings).some(([k,v])=>k!==key && v===value)) return showToast('快捷键冲突，请重新录制')
    bindings[key]=value
    capturingShortcut.value=''
  }
  // 恢复默认组合键。
  function resetShortcutBindings(){ capturingShortcut.value=''; globalDraft.value.shortcuts.bindings=defaultGlobalSettings().shortcuts.bindings }
  // 精确匹配全部修饰键。
  function matchesShortcut(e:KeyboardEvent,key:string){
    const s=globalSettings.value.shortcuts
    return s.enabled && state.shortcuts.value && !e.repeat && !e.isComposing && s.bindings[key]===chord(e)
  }
  // 手动试听独立于通知开关，实际事件遵循已保存的偏好。
  function playNotificationTone(kind:'approval'|'complete'|'failure',preview=false){
    const n=globalSettings.value.notifications
    if(!window.AudioContext || (!preview && (!n.soundEnabled || !{approval:n.onApproval,complete:n.onComplete,failure:n.onFailure}[kind]))) return
    try {
      const ctx=new AudioContext(), osc=ctx.createOscillator(), gain=ctx.createGain()
      osc.frequency.value={approval:660,complete:520,failure:260}[kind]
      gain.gain.value=0.035
      gain.gain.exponentialRampToValueAtTime(0.0001,ctx.currentTime+0.16)
      osc.connect(gain).connect(ctx.destination)
      osc.onended=()=>void ctx.close().catch(()=>{})
      osc.start()
      osc.stop(ctx.currentTime+0.17)
    } catch { /* 浏览器可能限制音频 */ }
  }
  // 任务状态切换时按偏好触发后台任务栏闪烁与提示音。
  function notifyTaskEvent(kind:'approval'|'complete'|'failure'){
    const n=globalSettings.value.notifications
    if(!{approval:n.onApproval,complete:n.onComplete,failure:n.onFailure}[kind]) return
    if(n.flashTaskbar) services?.frameAction('flash')
    if(n.soundEnabled) playNotificationTone(kind,false)
  }
  // 清理前明确提示范围。
  async function runPrivacyCleanup(target:'history'|'archived'){
    if(!await confirmAction('清空数据', '确认清空'+{history:'终端命令历史',archived:'归档会话'}[target]+'？此操作无法撤销。', true)) return
    if(target==='history') return services.clearCommands()
    if(offline) return showToast('离线时无法清理')
    try {
      const r=await apiRequest('/api/privacy/cleanup','POST',{target})
      showToast(r?.message || '清理完成')
    } catch(err){ showToast('清理失败：'+err) }
  }
  // 调用原生目录对话框选取 Git Worktree 默认父目录。
  async function browseWorktreeDir(){
    if(offline || browsingWorktreeDir.value) return
    browsingWorktreeDir.value=true
    try {
      const r=await apiRequest<{dirs?:string[]}>('/api/dialog/folders','POST',{Title:'选择 Git Worktree 父目录',Multi:false})
      if(r?.dirs?.[0]) globalDraft.value.git.worktreeDir=r.dirs[0]
    } catch(err){ showToast('选择目录失败：'+err) }
    finally { browsingWorktreeDir.value=false }
  }
  // 在系统资源管理器中打开 Orvix 本地配置与数据目录。
  async function openDataDir(){
    if(offline) return showToast('离线时无法打开目录')
    try { await apiRequest('/api/settings/open-data-dir','POST',{}) }
    catch(err){ showToast('打开配置目录失败：'+err) }
  }
  // 只复制服务端已脱敏的报告。
  async function exportDiagnosticReport(){
    if(offline || diagExportBusy.value) return
    diagExportBusy.value=true
    try { await copyPlainText(JSON.stringify(await apiRequest('/api/diagnostic-report'),null,2),'脱敏诊断报告已复制') }
    catch(err){ showToast('导出失败：'+err) }
    finally { diagExportBusy.value=false }
  }
  // 为新条目创建本地标识。
  function newID(){ return Date.now().toString(36)+Math.random().toString(36).slice(2) }
  // 添加提示词草稿。
  function addCustomPrompt(){ globalDraft.value.agent.customPrompts.push({id:newID(),name:'',content:''}) }
  // 移除提示词草稿。
  function removeCustomPrompt(i:number){ globalDraft.value.agent.customPrompts.splice(i,1) }
  // 添加收藏命令草稿。
  function addFavoriteCommand(){ globalDraft.value.terminal.favoriteCommands.push({id:newID(),label:'',command:'',project:''}) }
  // 移除收藏命令草稿。
  function removeFavoriteCommand(i:number){ globalDraft.value.terminal.favoriteCommands.splice(i,1) }
  return { ...remoteSettings(api,globalSettingsOpen,globalTab), resetWorkbenchLayout, browseWorktreeDir, browsingWorktreeDir, openDataDir, settingsIssue, locateSettingsIssue, visibleSettings, hasVisibleSettings, modifiedOnly, clearSettingsSearch, restoreSettings, requestCloseSettings, settingsKey, fontFields, customFont, selectFont, resizeSidebar, switchTheme, globalSettings, globalDraft, globalSettingsOpen, globalTab, globalSaving, settingsDirty, settingsCategories:matchingTabs, settingsPage, settingsQuery, changedTabs,
    shortcutDefs, capturingShortcut, diagExportBusy, autostartSupported, shells, fileDrawerOpen, applyAppearance,
    refreshAppearance, initSettings, persistSettings, waitForSettings, projectSort, openGlobalSettings, closeGlobalSettings, saveGlobalSettings,
    resetGlobalSettingsToDefault, startShortcutCapture, recordShortcutKey, resetShortcutBindings, matchesShortcut,
    playNotificationTone, notifyTaskEvent, runPrivacyCleanup, exportDiagnosticReport, addCustomPrompt, removeCustomPrompt,
    addFavoriteCommand, removeFavoriteCommand }
}
