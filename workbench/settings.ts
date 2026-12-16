import { confirmAction } from './confirm'
import { computed, ref, watch } from 'vue'
import type { GlobalSettings, ShellOption } from './types'
import type { createApi } from './api'
import type { createServices } from './services'
import type { PanelState } from './panel'

// 与 Go 默认配置保持一致，每次独立分配可编辑集合。
export function defaultGlobalSettings(): GlobalSettings {
  return {
    general: { autostart:false, trayResident:false, closeBehavior:'exit', startView:'chat' },
    appearance: { theme:'system', fontSize:'md', fontSans:'', fontMono:'', density:'normal' },
    workbench: { sidebarOpen:true, sidebarWidth:256, dockOpen:false, dockHeight:220, fileDrawerOpen:false,
      windowW:0, windowH:0, windowX:0, windowY:0, rememberLayout:true },
    agent: { defaultLead:'Codex', defaultModels:{}, defaultEfforts:{}, defaultWrite:false, steerByDefault:true, parallelLimit:3, customPrompts:[], recentModels:{} },
    context: { warn70:70, warn85:85, warn95:95, autoCompactHint:true, detectRuleFiles:true },
    usage: { defaultRange:'本月', dailyTokenWarn:0, monthlyUSDWarn:0, quotaLowPercent:20 },
    git: { branchPrefix:'feat/', commitTemplate:'', worktreeDir:'' },
    terminal: { defaultShell:'cmd', fontSize:12, historyLimit:100, persistHistory:true, favoriteCommands:[] },
    notifications: { onApproval:true, onComplete:true, onFailure:true, soundEnabled:false },
    shortcuts: { enabled:true, bindings:{ palette:'Ctrl+K', tasks:'Ctrl+Shift+J', dock:'Ctrl+L', settings:'Ctrl+,', newSession:'Ctrl+N', files:'Ctrl+B' } },
    privacy: { maxSessions:100, historyRetentionDays:0 },
    advanced: { pollIntervalMs:1200, diagnosticLevel:'normal' },
  }
}

const defaults = defaultGlobalSettings()
// 仅索引设置名称与常用别名，避免读取用户的命令、路径和提示词内容。
const settingsCategories = [
  ['general','通用','应用','Windows 开机自启动 登录 后台 默认启动视图 最小化 任务栏 关闭窗口 退出 服务'],
  ['appearance','外观','应用','主题模式 深色 浅色 跟随系统 字号 字体 排版 密度 等宽'],
  ['workbench','工作台','应用','记忆布局 左侧边栏 宽度 文件树 终端 日志 抽屉 高度 窗口'],
  ['notifications','通知','应用','审批 完成 失败 超时 提示音 声音 提醒'],
  ['shortcuts','快捷键','应用','键盘 组合键 绑定 搜索历史对话 任务中心 新建会话 项目文件'],
  ['agent','Agent 与提示词','开发','模型 Codex 权限 自动 审核 写入 只读 并行任务 并发 快捷提示词 模板'],
  ['context','上下文','开发','阈值 占用 压缩 提醒 项目规则文件'],
  ['usage','用量','开发','Token 统计周期 额度 费用 预警 每日 每月 美元'],
  ['git','Git','开发','分支 前缀 提交信息 模板 Worktree 目录'],
  ['terminal','终端','开发','Shell 字号 历史 命令 收藏 持久化'],
  ['privacy','隐私','系统','历史保留 会话数量 加密 凭据 清理 临时数据'],
  ['advanced','高级','系统','性能 采样间隔 轮询 诊断报告 日志级别 导出 脱敏'],
] as const
const shortcutDefs = Object.entries(defaults.shortcuts.bindings).map(([key,value],i)=>({
  key, label:['搜索历史对话','任务中心','底部面板','设置中心','新建独立对话','项目文件'][i], desc:'默认 '+value,
}))
type Response = { settings: GlobalSettings; shells: ShellOption[]; autostartSupported: boolean }

// 将键盘事件转为后端支持的组合键。
function chord(e: KeyboardEvent) {
  const key = e.key === ' ' ? 'Space' : e.key.replace(/^Arrow/,'').replace(/^Escape$/,'Esc')
  return [e.ctrlKey && 'Ctrl', e.altKey && 'Alt', e.shiftKey && 'Shift', e.metaKey && 'Win',
    key.length===1 ? key.toUpperCase() : key].filter(Boolean).join('+')
}

// 克隆配置，避免取消编辑时污染运行状态。
function clone(s: GlobalSettings): GlobalSettings { return JSON.parse(JSON.stringify(s)) }

// 集中处理设置草稿、持久化与系统交互。
export function createSettings(state: PanelState, api: ReturnType<typeof createApi>) {
  const { apiRequest, showToast, copyPlainText } = api
  const offline = state.mockHost || !state.isBrowser
  const globalSettings = ref(defaultGlobalSettings()), globalDraft = ref(defaultGlobalSettings())
  const globalSettingsOpen = ref(false), globalTab = ref('general'), globalSaving = ref(false)
  const settingsQuery = ref('')
  const customFont = ref({fontSans:false, fontMono:false})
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
      {key:'fontSans' as const, label:'正文字体', options:['微软雅黑','Microsoft YaHei UI','等线','宋体','楷体','思源黑体 CN','Segoe UI Variable Text','Segoe UI','Inter','Arial','Calibri','Verdana'].filter(available)},
      {key:'fontMono' as const, label:'等宽代码字体', options:['Cascadia Code','Cascadia Mono','Consolas','JetBrains Mono','Fira Code','Source Code Pro','Maple Mono','Sarasa Mono SC','Lucida Console','Courier New'].filter(available)}
    ]
  })
  // 自定义模式保留当前值，避免输入过程中切回预设。
  function selectFont(key:'fontSans'|'fontMono', value:string) {
    customFont.value[key] = value === 'custom'
    if(!customFont.value[key]) globalDraft.value.appearance[key] = value
  }
  // 按分类标出尚未保存的修改，恢复原值时自动清除。
  const changedTabs = computed(() => new Set<string>(settingsCategories
    .filter(([key]) => JSON.stringify(globalDraft.value[key]) !== JSON.stringify(globalSettings.value[key]))
    .map(([key]) => key)))
  const settingsDirty = computed(() => changedTabs.value.size > 0)
  const matchingTabs = computed(() => {
    const terms = settingsQuery.value.trim().toLowerCase().split(/\s+/)
    return settingsCategories.filter(row => {
      const text = row.join(' ').toLowerCase()
      return terms.every(term => text.includes(term))
    }).map(([key,label,group]) => ({key,label,group}))
  })
  // 搜索自动定位到首个匹配分类，切换页面时结束快捷键录制。
  watch(matchingTabs, tabs => {
    if (tabs.length && !tabs.some(tab => tab.key === globalTab.value)) globalTab.value = tabs[0].key
  }, {flush:'sync'})
  watch(globalTab, () => { capturingShortcut.value = '' })
  const capturingShortcut = ref(''), diagExportBusy = ref(false), autostartSupported = ref(false)
  const shells = ref<ShellOption[]>([]), fileDrawerOpen = ref(false)
  let services: ReturnType<typeof createServices>
  const media = window.matchMedia?.('(prefers-color-scheme: dark)')
  // 同步页面样式与原生标题栏。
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
    for(const [key,font] of [['--font-sans',a.fontSans],['--font-mono',a.fontMono]]) {
      if(font.trim()) root.style.setProperty(key,font)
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
  let loaded=offline
  // 启动时加载设置，读取失败时禁止用默认值覆盖磁盘。
  async function initSettings(svc: ReturnType<typeof createServices>) {
    services=svc
    if(!offline) {
      try {
        const r=await apiRequest<Response>('/api/settings')
        globalSettings.value=r.settings
        shells.value=r.shells??[]
        autostartSupported.value=r.autostartSupported
        loaded=true
      } catch(err) { showToast('读取设置失败：'+err); return }
    }
    applySettings()
    services.servicesOpen.value=globalSettings.value.general.startView==='services'
    let timer=0
    watch([state.sidebarOpen,svc.dock,svc.dockSize,fileDrawerOpen],([sidebarOpen,dockOpen,dockHeight,drawer])=>{
      const w=globalSettings.value.workbench
      if(!w.rememberLayout || (sidebarOpen===w.sidebarOpen && dockOpen===w.dockOpen && dockHeight===w.dockHeight && drawer===w.fileDrawerOpen)) return
      Object.assign(w,{sidebarOpen,dockOpen,dockHeight,fileDrawerOpen:drawer})
      if(offline) return
      window.clearTimeout(timer)
      timer=window.setTimeout(()=>{ if(!globalSaving.value) void persistSettings() },400)
    })
  }
  let queue=Promise.resolve(true)
  // 串行写入快照，防止快速切换模型导致旧请求覆盖新配置。
  function persistSettings(s=globalSettings.value) {
    const snapshot=clone(s)
    queue=queue.then(async()=>{
      if(!loaded){ showToast('设置尚未加载，请重新打开工作台'); return false }
      try {
        if(!offline) {
          const r=await apiRequest<Response>('/api/settings','POST',snapshot)
          if(s!==globalSettings.value) globalSettings.value=r.settings
        } else if(s!==globalSettings.value) globalSettings.value=snapshot
        return true
      } catch(err) { showToast('保存设置失败：'+err); return false }
    })
    return queue
  }
  // 切换并保存显式主题。
  function switchTheme(){
    globalSettings.value.appearance.theme=state.darkTheme.value?'light':'dark'
    refreshAppearance()
    void persistSettings()
  }
  // 打开独立的全局设置草稿。
  function openGlobalSettings(tab='general') {
    settingsQuery.value=''
    globalDraft.value=clone(globalSettings.value)
    customFont.value={fontSans:false,fontMono:false}
    globalTab.value=tab
    globalSettingsOpen.value=true
  }
  // 撤销未保存的外观预览。
  function closeGlobalSettings() {
    if(globalSaving.value) return
    globalSettingsOpen.value=false
    capturingShortcut.value=''
    refreshAppearance()
  }
  // 保存成功后再应用配置。
  async function saveGlobalSettings() {
    if(globalSaving.value) return
    globalSaving.value=true
    const ok=await persistSettings(globalDraft.value)
    globalSaving.value=false
    if(ok){ closeGlobalSettings(); applySettings() }
  }
  // 仅重置草稿，允许取消。
  function resetGlobalSettingsToDefault(){
    customFont.value={fontSans:false,fontMono:false}
    globalDraft.value=defaultGlobalSettings()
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
  // 仅对已启用的事件播放短促渐弱音。
  function playNotificationTone(kind:'approval'|'complete'|'failure'){
    const n=globalSettings.value.notifications
    if(!n.soundEnabled || !window.AudioContext || !{approval:n.onApproval,complete:n.onComplete,failure:n.onFailure}[kind]) return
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
  return { fontFields, customFont, selectFont, resizeSidebar, switchTheme, globalSettings, globalDraft, globalSettingsOpen, globalTab, globalSaving, settingsDirty, settingsCategories:matchingTabs, settingsQuery, changedTabs,
    shortcutDefs, capturingShortcut, diagExportBusy, autostartSupported, shells, fileDrawerOpen, applyAppearance,
    refreshAppearance, initSettings, persistSettings, openGlobalSettings, closeGlobalSettings, saveGlobalSettings,
    resetGlobalSettingsToDefault, startShortcutCapture, recordShortcutKey, resetShortcutBindings, matchesShortcut,
    playNotificationTone, runPrivacyCleanup, exportDiagnosticReport, addCustomPrompt, removeCustomPrompt,
    addFavoriteCommand, removeFavoriteCommand }
}
