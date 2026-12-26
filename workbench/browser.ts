import { computed, getCurrentScope, nextTick, onScopeDispose, ref, watch, type Ref } from 'vue'
import type {
  BrowserConsoleEntry,
  BrowserNetworkEntry,
  BrowserPickedElement,
  BrowserState,
  DesktopSnapshot,
  Project,
} from './types'
import type { PanelState } from './panel'
import type { createApi } from './api'

type BrowserDeps = {
  attach: (file: Blob) => Promise<boolean>
  framed: Ref<boolean>
  frameAction: (op: string, extra?: Record<string, unknown>) => boolean
  obscured: Ref<boolean>
  taskMap: Ref<DesktopSnapshot['Tasks']>
  projects: Ref<Project[]>
}

// 管理工作台右侧原生内置 WebView2 交互式浏览器面板、布局同步、元素拾取、日志面板与一键截屏。
export function createBrowser(state: PanelState, api: ReturnType<typeof createApi>, deps: BrowserDeps) {
  const { isBrowser, mockHost, active, draft, editor, project } = state
  const { apiRequest, showToast } = api
  const { framed, frameAction, obscured, taskMap, projects } = deps

  const browserOpen = ref(false)
  const htmlDemo = ref<{path:string; name:string; url:string; version:number}>()
  function openDemo(session:number, path:string) {
    const url = '/api/chat-demo?session=' + session + '&path=' + encodeURIComponent(path)
    if (htmlDemo.value?.url === url) return
    htmlDemo.value = {path, name:path.split(/[\\/]/).pop() || path, url, version:0}
  }
  watch(state.current, () => { htmlDemo.value = undefined }, {flush:'sync'})
  const browserWidth = ref(540)
  const browserResizing = ref(false)
  const browserViewportEl = ref<HTMLElement>()
  const browserUrlInput = ref('')
  const browserUrlFocused = ref(false)
  const browserBusy = ref(false)
  const browserError = ref('')
  const browserLogsOpen = ref(false)
  const browserLogsTab = ref<'console' | 'network'>('console')
  const browserOnlyErrors = ref(false)
  const browserConsoleLogs = ref<BrowserConsoleEntry[]>([])
  const browserNetworkLogs = ref<BrowserNetworkEntry[]>([])

  const browserState = ref<BrowserState>({
    open: false,
    tabs: [],
    activeTabId: '',
    agentBusy: false,
    agentLabel: '',
    pickerActive: false,
    consoleErrors: 0,
    networkErrors: 0,
  })

  try {
    const savedW = Number(localStorage.getItem('orvix.browserWidth'))
    if (Number.isFinite(savedW) && savedW >= 240 && savedW <= 1080) {
      browserWidth.value = Math.round(savedW)
    }
  } catch {}
  watch(browserWidth, w => {
    try { localStorage.setItem('orvix.browserWidth', String(Math.round(w))) } catch {}
  })

  const browserActiveTab = computed(() =>
    browserState.value.tabs.find(t => t.id === browserState.value.activeTabId) || browserState.value.tabs[0] || null,
  )
  const browserErrorTotal = computed(() =>
    browserActiveTab.value ? (browserState.value.consoleErrors || 0) + (browserState.value.networkErrors || 0) : 0,
  )

  // 汇总运行中的本地服务端口，优先显示当前项目，便于在内置浏览器空态一键直达。
  const browserQuickPorts = computed(() => {
    const out: { port: number; url: string; label: string; current: boolean }[] = []
    const seen = new Set<number>()
    const curProjID = project.value?.ID || ''
    const ordered = [...projects.value].sort((a, b) => (a.ID === curProjID ? -1 : b.ID === curProjID ? 1 : 0))
    for (const p of ordered) {
      for (const t of taskMap.value[p.ID] || []) {
        if (!t.Info?.pid) continue
        for (const port of t.Info.ports || []) {
          if (port > 0 && !seen.has(port)) {
            seen.add(port)
            out.push({
              port,
              url: `http://localhost:${port}`,
              label: p.ID === curProjID ? `${t.Name} :${port}` : `${p.Name} / ${t.Name} :${port}`,
              current: p.ID === curProjID,
            })
          }
        }
      }
    }
    return out
  })

  const filteredBrowserConsole = computed(() =>
    browserOnlyErrors.value
      ? browserConsoleLogs.value.filter(e => e.level === 'error' || e.level === 'warn')
      : browserConsoleLogs.value,
  )
  const filteredBrowserNetwork = computed(() =>
    browserOnlyErrors.value
      ? browserNetworkLogs.value.filter(e => e.failed)
      : browserNetworkLogs.value,
  )

  // 非聚焦状态下自动同步地址栏，保留用户正在编辑的草稿网址。
  watch(() => browserActiveTab.value?.url || '', url => {
    if (!browserUrlFocused.value) {
      browserUrlInput.value = url && url !== 'about:blank' ? url : ''
    }
  }, { immediate: true })

  let lastLayoutKey = ''
  // 将右侧视口占位盒子的物理像素坐标同步给原生 WebView2 宿主，有遮罩弹窗或拖拽时自动让位。
  function syncBrowserLayout(force = false) {
    if (!framed.value) return
    const el = browserViewportEl.value
    const hasActivePage = !!browserActiveTab.value && !!browserActiveTab.value.url && browserActiveTab.value.url !== 'about:blank'
    const shouldShow = browserOpen.value && hasActivePage && !obscured.value && !browserResizing.value && !!el
    let left = 0, top = 0, right = 0, bottom = 0
    if (shouldShow && el) {
      const r = el.getBoundingClientRect()
      const dpr = window.devicePixelRatio || 1
      left = Math.round(r.left * dpr)
      top = Math.round(r.top * dpr)
      right = Math.round(r.right * dpr)
      bottom = Math.round(r.bottom * dpr)
    }
    const visible = shouldShow && right - left >= 80 && bottom - top >= 80
    const key = `${visible ? 1 : 0}:${browserOpen.value ? 1 : 0}:${left}:${top}:${right}:${bottom}`
    if (!force && key === lastLayoutKey) return
    lastLayoutKey = key
    frameAction('browserLayout', { visible, paneOpen: browserOpen.value, left, top, right, bottom })
  }

  let ro: ResizeObserver | null = null
  const onWindowResize = () => syncBrowserLayout()
  if (isBrowser) {
    window.addEventListener('resize', onWindowResize)
  }
  watch(browserViewportEl, el => {
    if (ro) {
      ro.disconnect()
      ro = null
    }
    if (el && typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(() => syncBrowserLayout())
      ro.observe(el)
    }
    void nextTick(() => syncBrowserLayout(true))
  })
  watch([browserOpen, obscured, browserResizing, browserLogsOpen, browserWidth, () => browserActiveTab.value?.url], () => {
    void nextTick(() => syncBrowserLayout(true))
  })
  if (getCurrentScope()) {
    onScopeDispose(() => {
      if (ro) ro.disconnect()
      if (isBrowser) window.removeEventListener('resize', onWindowResize)
    })
  }

  // 统一调用主进程内置浏览器控制接口，在纯前端预览模式下自动降级为本地模拟状态。
  async function browserAction<T = any>(payload: Record<string, unknown>): Promise<T | null> {
    browserError.value = ''
    if (!isBrowser || mockHost) {
      simulateBrowserAction(payload)
      return null
    }
    try {
      return await apiRequest<T>('/api/browser/action', 'POST', payload)
    } catch (e: any) {
      browserError.value = String(e?.message || e)
      return null
    }
  }

  // 在无原生宿主（如本地预览页或单测）时维持基础交互响应，便于视觉走查与单测验证。
  function simulateBrowserAction(payload: Record<string, unknown>) {
    const op = String(payload.op || '')
    const st = browserState.value
    if (op === 'open' || op === 'navigate' || op === 'newTab') {
      const rawUrl = String(payload.url || '').trim()
      const url = rawUrl ? (/^https?:\/\//i.test(rawUrl) ? rawUrl : `http://${rawUrl}`) : 'about:blank'
      if (op === 'newTab' || payload.newTab || !st.tabs.length) {
        const id = `tab-${st.tabs.length + 1}`
        st.tabs = [...st.tabs, { id, url, title: url === 'about:blank' ? '新标签页' : url.replace(/^https?:\/\//, ''), loading: false, canGoBack: false, canGoForward: false }]
        st.activeTabId = id
      } else {
        st.tabs = st.tabs.map(t => t.id === st.activeTabId ? { ...t, url, title: url.replace(/^https?:\/\//, '') } : t)
      }
      st.open = true
      browserOpen.value = true
    } else if (op === 'selectTab') {
      st.activeTabId = String(payload.tabId || '')
    } else if (op === 'closeTab') {
      const id = String(payload.tabId || st.activeTabId)
      st.tabs = st.tabs.filter(t => t.id !== id)
      if (st.activeTabId === id) st.activeTabId = st.tabs[st.tabs.length - 1]?.id || ''
    } else if (op === 'closePane') {
      st.open = false
      browserOpen.value = false
    } else if (op === 'openPane') {
      st.open = true
      browserOpen.value = true
    } else if (op === 'startPicker') {
      st.pickerActive = true
    } else if (op === 'stopPicker') {
      st.pickerActive = false
    } else if (op === 'clearLogs') {
      browserConsoleLogs.value = []
      browserNetworkLogs.value = []
      st.consoleErrors = 0
      st.networkErrors = 0
    }
  }

  function applyState(next?: Partial<BrowserState> | null) {
    if (!next || typeof next !== 'object') return
    const prevOpen = browserState.value.open
    browserState.value = {
      open: !!next.open,
      tabs: Array.isArray(next.tabs) ? next.tabs : [],
      activeTabId: next.activeTabId || '',
      agentBusy: !!next.agentBusy,
      agentLabel: next.agentLabel || '',
      pickerActive: !!next.pickerActive,
      consoleErrors: Number(next.consoleErrors || 0),
      networkErrors: Number(next.networkErrors || 0),
    }
    // Agent 通过 MCP 首次打开页面时自动展开右侧内置浏览器，让用户实时看到并可直接点击。
    if (browserState.value.open && !prevOpen && !browserOpen.value) {
      browserOpen.value = true
    }
    if (!browserState.value.tabs.length && browserLogsOpen.value) {
      browserLogsOpen.value = false
    }
    if (browserLogsOpen.value) {
      void refreshBrowserLogs()
    }
    void nextTick(() => syncBrowserLayout(true))
  }

  // 接收 SSE 推送的浏览器最新状态。
  function receiveBrowserState(next: BrowserState) {
    applyState(next)
  }

  // 接收用户在内置浏览器中点选的元素上下文，直接插入当前会话输入框便于追问 Agent。
  function receiveBrowserPicked(el: BrowserPickedElement) {
    if (!el || el.cancelled) return
    const d = draft.value
    const lines = [
      `[页面元素] ${el.url || browserActiveTab.value?.url || ''}`,
      `- 选择器: \`${el.selector || el.tag}\``,
    ]
    if (el.text) lines.push(`- 文本: ${el.text}`)
    if (el.width || el.height) lines.push(`- 位置/尺寸: (${Math.round(el.x)}, ${Math.round(el.y)}) ${Math.round(el.width)}×${Math.round(el.height)}`)
    if (el.html) lines.push(`- HTML: \`${el.html.slice(0, 260)}\``)
    const snippet = lines.join('\n')
    if (d) {
      d.text = d.text ? `${d.text.trimEnd()}\n\n${snippet}\n` : `${snippet}\n`
      void nextTick(() => editor.value?.focus())
      showToast('已将选中元素插入输入框')
    } else {
      void api.copyPlainText(snippet, '已复制选中元素信息')
    }
  }

  async function openBrowser(url?: string, newTab = false) {
    htmlDemo.value = undefined
    browserOpen.value = true
    browserError.value = ''
    await nextTick()
    syncBrowserLayout(true)
    const target = (url || '').trim()
    if (!target) {
      if (!browserState.value.open && framed.value) {
        const res = await browserAction<BrowserState>({ op: 'openPane' })
        if (res && 'tabs' in res) applyState(res)
      }
      return
    }
    browserBusy.value = true
    try {
      browserUrlInput.value = target
      const res = await browserAction<any>({ op: 'open', url: target, newTab })
      if (res && 'tabs' in res) applyState(res)
    } finally {
      browserBusy.value = false
      syncBrowserLayout(true)
    }
  }

  async function closeBrowser() {
    browserOpen.value = false
    browserLogsOpen.value = false
    syncBrowserLayout(true)
    const res = await browserAction<BrowserState>({ op: 'closePane' })
    if (res && 'tabs' in res) applyState(res)
  }

  function toggleBrowser() {
    if (htmlDemo.value) {
      htmlDemo.value = undefined
      if (!browserOpen.value) void openBrowser()
      return
    }
    if (browserOpen.value) {
      void closeBrowser()
    } else {
      void openBrowser()
    }
  }

  async function browserNavigate(raw?: string) {
    const target = (raw ?? browserUrlInput.value).trim()
    if (!target) return
    browserUrlFocused.value = false
    browserBusy.value = true
    try {
      const res = await browserAction<any>({ op: 'navigate', url: target, tabId: browserActiveTab.value?.id || '' })
      if (res && 'tabs' in res) applyState(res)
    } finally {
      browserBusy.value = false
      syncBrowserLayout(true)
    }
  }

  async function browserNewTab(url = '') {
    browserOpen.value = true
    const res = await browserAction<BrowserState>({ op: 'newTab', url })
    if (res && 'tabs' in res) applyState(res)
  }

  async function browserSelectTab(tabId: string) {
    const res = await browserAction<BrowserState>({ op: 'selectTab', tabId })
    if (res && 'tabs' in res) applyState(res)
  }

  async function browserCloseTab(tabId: string) {
    const res = await browserAction<BrowserState>({ op: 'closeTab', tabId })
    if (res && 'tabs' in res) applyState(res)
  }

  async function browserBack() {
    const res = await browserAction<BrowserState>({ op: 'back', tabId: browserActiveTab.value?.id || '' })
    if (res && 'tabs' in res) applyState(res)
  }

  async function browserForward() {
    const res = await browserAction<BrowserState>({ op: 'forward', tabId: browserActiveTab.value?.id || '' })
    if (res && 'tabs' in res) applyState(res)
  }

  async function browserReload() {
    const tab = browserActiveTab.value
    if (!tab) return
    const res = await browserAction<BrowserState>({ op: tab.loading ? 'stop' : 'reload', tabId: tab.id })
    if (res && 'tabs' in res) applyState(res)
  }

  async function browserOpenDevTools() {
    await browserAction({ op: 'devtools', tabId: browserActiveTab.value?.id || '' })
  }

  async function browserOpenExternal() {
    const url = browserActiveTab.value?.url || browserUrlInput.value.trim()
    if (!url || url === 'about:blank') return
    await browserAction({ op: 'openExternal', url })
  }

  async function browserTogglePicker() {
    const op = browserState.value.pickerActive ? 'stopPicker' : 'startPicker'
    const res = await browserAction<BrowserState>({ op, tabId: browserActiveTab.value?.id || '' })
    if (res && 'tabs' in res) applyState(res)
    if (op === 'startPicker' && !browserError.value) {
      showToast('请在右侧页面点击要引用的元素（按 Esc 取消）')
    }
  }

  // 一键截取内置浏览器当前画面并直接附到当前对话输入框。
  async function browserCaptureToChat(annotate?: (url:string, page:string)=>void) {
    const owner=draft.value
    const tab = browserActiveTab.value
    if (!tab || !tab.url || tab.url === 'about:blank') {
      showToast('请先在内置浏览器中打开页面')
      return
    }
    browserBusy.value = true
    try {
      const res = await browserAction<{ dataUrl: string; path: string; url: string; title: string }>({
        op: 'screenshot',
        tabId: tab.id,
      })
      if (!res?.dataUrl || owner!==draft.value) return
      if(annotate){annotate(res.dataUrl,res.url || tab.url);return}
      const d = draft.value
      const lead = active.value?.Lead
      if (d && (lead === 'Codex' || lead === 'Antigravity') && !active.value?.Helper) {
        // 截图与粘贴共用缩放和容量检查。
        const bytes = Uint8Array.from(atob(res.dataUrl.split(',')[1]), c => c.charCodeAt(0))
        const blob = new Blob([bytes], {type: 'image/png'})
        if (draft.value !== d || !await deps.attach(blob)) return
        showToast('已将当前浏览器截图附加到输入框')
        void nextTick(() => editor.value?.focus())
      } else if (d && res.path) {
        const line = `页面截图：\`${res.path}\`（${res.url || tab.url}）`
        d.text = d.text ? `${d.text.trimEnd()}\n${line}\n` : `${line}\n`
        showToast('已将截图路径填入输入框')
        void nextTick(() => editor.value?.focus())
      }
    } finally {
      browserBusy.value = false
    }
  }

  async function refreshBrowserLogs() {
    const tab = browserActiveTab.value
    if (!tab) {
      browserConsoleLogs.value = []
      browserNetworkLogs.value = []
      return
    }
    const res = await browserAction<{ console?: BrowserConsoleEntry[]; network?: BrowserNetworkEntry[] }>({
      op: 'logs',
      tabId: tab.id,
    })
    if (res) {
      browserConsoleLogs.value = Array.isArray(res.console) ? res.console : []
      browserNetworkLogs.value = Array.isArray(res.network) ? res.network : []
    }
  }

  async function toggleBrowserLogs() {
    browserLogsOpen.value = !browserLogsOpen.value
    if (browserLogsOpen.value) {
      await refreshBrowserLogs()
    }
  }

  async function clearBrowserLogs() {
    await browserAction({ op: 'clearLogs', tabId: browserActiveTab.value?.id || '' })
    browserConsoleLogs.value = []
    browserNetworkLogs.value = []
  }

  // 一键把当前页面的控制台异常和失败请求整理进输入框，直接让 Agent 排查。
  function sendBrowserErrorsToChat() {
    const errs = browserConsoleLogs.value.filter(c => c.level === 'error' || c.level === 'warn').slice(-10)
    const nets = browserNetworkLogs.value.filter(n => n.failed).slice(-10)
    if (!errs.length && !nets.length) {
      showToast('当前页面没有捕获到报错或失败请求')
      return
    }
    const lines = [`请帮我排查内置浏览器页面（${browserActiveTab.value?.url || ''}）中的异常：`]
    if (errs.length) {
      lines.push('', 'Console 报错：')
      for (const e of errs) {
        lines.push(`- [${e.level}] ${e.text}${e.url ? ` (${e.url}:${e.line || 0})` : ''}`)
      }
    }
    if (nets.length) {
      lines.push('', '失败的网络请求：')
      for (const n of nets) {
        lines.push(`- ${n.method} ${n.url} → ${n.status || n.errorText || 'FAILED'}`)
      }
    }
    const text = lines.join('\n')
    if (draft.value) {
      draft.value.text = draft.value.text ? `${draft.value.text.trimEnd()}\n\n${text}\n` : `${text}\n`
      void nextTick(() => editor.value?.focus())
      showToast('已将报错信息填入输入框')
    }
  }

  // 拖动左侧分隔条调整内置浏览器面板宽度，拖动期间暂隐原生子窗口防止指针被拦截。
  function resizeBrowserPane(e: PointerEvent) {
    if (!isBrowser || e.button !== 0) return
    const handle = e.currentTarget as HTMLElement
    const pane = handle.parentElement!
    // 从实际显示宽度起拖，沿用当前布局的宽度限制。
    const startX = e.clientX
    const startW = pane.getBoundingClientRect().width
    const style = getComputedStyle(pane)
    const parsedMin = parseFloat(style.minWidth)
    const parsedMax = parseFloat(style.maxWidth)
    const minW = Number.isFinite(parsedMin) ? parsedMin : 240
    const maxW = Number.isFinite(parsedMax) ? parsedMax : Math.max(minW, window.innerWidth - 340)
    handle.setPointerCapture(e.pointerId)
    browserResizing.value = true
    syncBrowserLayout(true)
    handle.onpointermove = ev => {
      if (ev.pointerId !== e.pointerId) return
      browserWidth.value = Math.round(Math.min(maxW, Math.max(minW, startW + startX - ev.clientX)))
    }
    handle.onlostpointercapture = () => {
      handle.onpointermove = handle.onlostpointercapture = null
      browserResizing.value = false
      void nextTick(() => syncBrowserLayout(true))
    }
  }

  return {
    htmlDemo, openDemo,
    browserOpen,
    browserWidth,
    browserResizing,
    browserViewportEl,
    browserUrlInput,
    browserUrlFocused,
    browserBusy,
    browserError,
    browserState,
    browserActiveTab,
    browserErrorTotal,
    browserQuickPorts,
    browserLogsOpen,
    browserLogsTab,
    browserOnlyErrors,
    browserConsoleLogs,
    browserNetworkLogs,
    filteredBrowserConsole,
    filteredBrowserNetwork,
    syncBrowserLayout,
    receiveBrowserState,
    receiveBrowserPicked,
    openBrowser,
    closeBrowser,
    toggleBrowser,
    browserNavigate,
    browserNewTab,
    browserSelectTab,
    browserCloseTab,
    browserBack,
    browserForward,
    browserReload,
    browserOpenDevTools,
    browserOpenExternal,
    browserTogglePicker,
    browserCaptureToChat,
    refreshBrowserLogs,
    toggleBrowserLogs,
    clearBrowserLogs,
    sendBrowserErrorsToChat,
    resizeBrowserPane,
  }
}
