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
    agent: { defaultLead:'Codex', defaultModels:{}, defaultEfforts:{}, defaultWrite:false, defaultFull:false, steerByDefault:true, parallelLimit:3, customPrompts:[], recentModels:{} },
    context: { warn70:70, warn85:85, warn95:95, autoCompactHint:true, detectRuleFiles:true },
    usage: { defaultRange:'本月', dailyTokenWarn:0, monthlyUSDWarn:0, quotaLowPercent:20 },
    git: { developmentMode:'smart', branchPrefix:'feat/', commitTemplate:'', worktreeDir:'' },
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
  ['general','通用','应用',{autostart:'Windows 开机自启 登录 自启动',startView:'启动时显示 默认启动视图 本地服务 对话'}],
  ['appearance','外观','应用',{theme:'主题模式 深色 浅色 跟随系统',fontSize:'界面字号 大小',density:'界面密度 紧凑 舒展',fontSans:'正文字体',fontMono:'等宽代码字体'}],
  ['workbench','工作台','应用',{rememberLayout:'记忆面板与窗口布局',sidebarOpen:'默认展开左侧边栏',sidebarWidth:'左侧边栏宽度',fileDrawerOpen:'默认展开右侧文件树',dockOpen:'默认展开底部日志终端抽屉',dockHeight:'底部日志终端抽屉高度'}],
  ['notifications','通知','应用',{onApproval:'等待审批提示音',onComplete:'任务完成提示音',onFailure:'任务失败与超时提示音',soundEnabled:'提示音 声音 开关 试听'}],
  ['shortcuts','快捷键','应用',{enabled:'启用全局工作台快捷键',bindings:'键盘 组合键 绑定 搜索历史对话 任务中心 底部面板 设置中心 新建独立对话 项目文件'}],
  ['agent','Agent 与提示词','开发',{defaultLead:'默认主 Agent',defaultWrite:'Codex 默认权限 自动 审核 完全访问 写入 只读',steerByDefault:'任务运行时点击发送 排队 立即补充',parallelLimit:'并行任务上限 并发',customPrompts:'常用提示词 快捷 模板'}],
  ['context','上下文','开发',{warn70:'关注提醒阈值',warn85:'高占用预警阈值',warn95:'临近上限警告阈值',autoCompactHint:'自动压缩建议提醒',detectRuleFiles:'自动识别项目规则文件 AGENTS.md CLAUDE.md GEMINI.md'}],
  ['usage','用量','开发',{defaultRange:'默认统计周期 时间范围',dailyTokenWarn:'每日 Token 预警线',monthlyUSDWarn:'每月费用预警 USD 美元',quotaLowPercent:'官方额度低余量提醒'}],
  ['git','Git','开发',{developmentMode:'默认开发模式 自动 智能选择 当前目录 本地开发 并行开发 独立工作树',branchPrefix:'新建分支默认前缀',commitTemplate:'提交信息规范提示 模板',worktreeDir:'Worktree 默认父目录 工作树'}],
  ['terminal','终端','开发',{defaultShell:'默认终端 Shell 命令行 PowerShell cmd',fontSize:'终端字号 Shell',historyLimit:'命令历史保留条数',persistHistory:'持久化命令历史',favoriteCommands:'常用命令收藏'}],
  ['privacy','隐私','系统',{maxSessions:'活跃会话保留上限 数量',protection:'本地加密与凭据保护',cleanup:'清理本地临时数据 清空终端历史 归档会话 保留'}],
  ['advanced','高级','系统',{pollIntervalMs:'前台状态采样间隔 性能 轮询',diagnosticLevel:'诊断报告详细程度 级别',report:'复制导出脱敏诊断报告'}],
] as const

// 右栏沿用导航中的短标题，说明文字不参与设置搜索。
const settingsDescriptions: Record<typeof settingsCategories[number][0], string> = {
  general: '配置系统启动行为与默认打开的工作台视图',
  appearance: '调节深浅主题、字号、界面密度与正文字体/等宽字体',
  workbench: '自定义侧栏、底部面板及文件树默认展开状态与尺寸',
  notifications: '设置审批请求和任务完成、失败时的提示音',
  shortcuts: '点击按钮录制新按键组合，自动检测冲突',
  agent: '设置新会话的默认 Agent、权限和常用提示词',
  context: '配置 70% / 85% / 95% 三级预警与 AGENTS.md / CLAUDE.md 自动识别',
  usage: '设置默认统计范围、自定义消耗阈值与官方低额度提醒',
  git: '配置新建分支前缀、AI 提交信息参考规范及 Worktree 目录',
  terminal: '选择默认 Shell（CMD / PowerShell / Git Bash）、字号及收藏命令',
  privacy: '达到上限后需先归档会话。调低上限不会删除已有记录。',
  advanced: '控制前台采样周期（隐藏时自动暂停）并导出脱敏诊断报告',
}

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

// Go 返回的映射按键名排序，比较时忽略对象属性顺序并保留数组顺序。
function settingsSignature(value:unknown):string {
  return JSON.stringify(value,(_,item)=>item && typeof item==='object' && !Array.isArray(item)
    ? Object.fromEntries(Object.keys(item).sort().map(key=>[key,item[key]])) : item)
}

// 集中处理设置草稿、持久化与系统交互。
export function createSettings(state: PanelState, api: ReturnType<typeof createApi>) {
  const { apiRequest, showToast, copyPlainText } = api
  const offline = state.mockHost || !state.isBrowser
  const globalSettings = ref(defaultGlobalSettings()), globalDraft = ref(defaultGlobalSettings())
  const globalSettingsOpen = ref(false), globalTab = ref('general'), globalSaving = ref(false)
  const settingsQuery = ref('')
  const customFont = ref({fontSans:false, fontMono:false})
  // 保留旧版写入开关，仅在明确选择完全访问时启用额外权限。
  function setDefaultPermission(mode:string) {
    const agent = globalDraft.value.agent
    agent.defaultWrite = mode === 'auto' || mode === 'full'
    agent.defaultFull = mode === 'full'
  }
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
      {key:'fontSans' as const, label:'正文字体', options:['微软雅黑','Microsoft YaHei UI','Noto Sans SC','等线','宋体','楷体','思源黑体 CN','Segoe UI Variable Text','Segoe UI Variable','Segoe UI','Inter','Arial','Calibri','Verdana'].filter(available)},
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
    .filter(([key]) => settingsSignature(globalDraft.value[key]) !== settingsSignature(globalSettings.value[key]))
    .map(([key]) => key)))
  const settingsDirty = computed(() => changedTabs.value.size > 0)
  const modifiedOnly = ref(false)
  // 只比较界面管理的字段，跳过模型偏好、窗口坐标和仅供操作的按钮。
  const matchingTabs = computed(() => {
    const terms = settingsQuery.value.trim().toLowerCase().split(/\s+/)
    return settingsCategories.map(([key,label,group,fields]) => {
      const draft = globalDraft.value[key] as Record<string,unknown>
      const standard = defaults[key] as Record<string,unknown>
      const matches = Object.entries(fields).filter(([field,keywords]) => {
        if(modifiedOnly.value && settingsSignature(draft[field]) === settingsSignature(standard[field])) return false
        const text = [key,label,group,field,keywords].join(' ').toLowerCase()
        return terms.every(term => text.includes(term))
      })
      return {key,label,group,description:settingsDescriptions[key],fields:new Set(matches.map(([field])=>field))}
    }).filter(tab => tab.fields.size)
  })
  // 页头和可见字段使用同一条筛选结果，无匹配项时保留搜索框。
  const settingsPage = computed(()=>matchingTabs.value.find(t=>t.key===globalTab.value))
  const visibleSettings = computed(()=>settingsPage.value?.fields ?? new Set<string>())
  // 保留当前分类，清除所有筛选条件。
  function clearSettingsSearch(){
    settingsQuery.value=''
    modifiedOnly.value=false
  }
  // 逐项还原界面可编辑的偏好，保留其他入口管理的数据。
  function restoreSettings(all:boolean, undo=false){
    const tab=globalTab.value
    const source=undo ? clone(globalSettings.value) : defaultGlobalSettings()
    for(const [key,,,fields] of settingsCategories){
      if(!all && key!==tab) continue
      const values=source[key] as Record<string,unknown>
      for(const field of Object.keys(fields)){
        if(field in values) Object.assign(globalDraft.value[key],{[field]:values[field]})
      }
      if(key==='appearance') customFont.value={fontSans:false,fontMono:false}
    }
    capturingShortcut.value=''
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
    clearSettingsSearch()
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
    const {workbench:w,agent:a,context:c,usage:u,terminal:t,privacy:p,advanced:d}=globalDraft.value
    const ranges:[string,string,number,number,number][]=[
      ['workbench','侧边栏宽度',w.sidebarWidth,180,420],['workbench','底部面板高度',w.dockHeight,140,600],
      ['agent','并行任务上限',a.parallelLimit,1,8],['context','关注阈值',c.warn70,1,100],
      ['context','高占用阈值',c.warn85,1,100],['context','临近上限阈值',c.warn95,1,100],
      ['usage','额度提醒',u.quotaLowPercent,0,100],['terminal','终端字号',t.fontSize,10,18],
      ['terminal','历史条数',t.historyLimit,10,500],['privacy','会话上限',p.maxSessions,20,300],
      ['advanced','采样间隔',d.pollIntervalMs,500,5000],
    ]
    for(const [tab,name,value,min,max] of ranges){
      if(!Number.isInteger(value) || value<min || value>max) return {tab,message:name+'需为 '+min+'–'+max+' 的整数'}
    }
    if(c.warn70>=c.warn85 || c.warn85>=c.warn95) return {tab:'context',message:'三个提醒阈值应依次增大'}
    if(!Number.isSafeInteger(u.dailyTokenWarn) || u.dailyTokenWarn<0) return {tab:'usage',message:'每日 Token 预警需为非负整数'}
    if(!Number.isFinite(u.monthlyUSDWarn) || u.monthlyUSDWarn<0) return {tab:'usage',message:'每月费用预警需为非负数'}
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
    const ok=await persistSettings(globalDraft.value)
    globalSaving.value=false
    if(ok){ closeGlobalSettings(); applySettings(); showToast('设置已保存') }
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
  return { setDefaultPermission, settingsIssue, locateSettingsIssue, visibleSettings, modifiedOnly, clearSettingsSearch, restoreSettings, requestCloseSettings, settingsKey, fontFields, customFont, selectFont, resizeSidebar, switchTheme, globalSettings, globalDraft, globalSettingsOpen, globalTab, globalSaving, settingsDirty, settingsCategories:matchingTabs, settingsPage, settingsQuery, changedTabs,
    shortcutDefs, capturingShortcut, diagExportBusy, autostartSupported, shells, fileDrawerOpen, applyAppearance,
    refreshAppearance, initSettings, persistSettings, openGlobalSettings, closeGlobalSettings, saveGlobalSettings,
    resetGlobalSettingsToDefault, startShortcutCapture, recordShortcutKey, resetShortcutBindings, matchesShortcut,
    playNotificationTone, runPrivacyCleanup, exportDiagnosticReport, addCustomPrompt, removeCustomPrompt,
    addFavoriteCommand, removeFavoriteCommand }
}
