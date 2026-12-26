import type { Selection } from './models'
import { computed, ref, watch, type Ref } from 'vue'

export type Message = { role: 'user' | 'assistant'; text: string; time: string }
export type ProjectOption = { id: string; name: string }
export type Session = {
  id: string
  title: string
  project: string
  status: string
  summary: string
  time: string
  messages: Message[]
  selection?: Selection
  canControl?: boolean
  writes?: boolean
  version?: string
  approvalId?: string
  approval?: string
  questions?: string[]
  hasChanges?: boolean
  before?: number
  historyKey?: string
}
type Service = { id: string; name: string; running: boolean; status: string }
type Change = { path: string; patch: string }
export type Boot = {
  images?: boolean
  canWrite?: boolean
  allowWrite?: boolean
  changes?: boolean
  respond?: boolean
  approve?: boolean
  logs?: boolean
  services?: boolean
  pushKey?: string
  subscribed?: boolean
}
type Env = {
  demo: boolean
  active: Ref<Session | null>
  page: Ref<string>
  online: Ref<boolean>
  notice: Ref<string>
  projectId: Ref<string>
  url: (path: string, params?: Record<string, string>, proj?: string) => string
  post: (action: string, data: object, proj?: string) => Promise<Response>
}

async function read<T>(fullUrl: string, signal?: AbortSignal): Promise<T> {
  const controller = new AbortController()
  const onAbort = () => controller.abort()
  signal?.addEventListener('abort', onAbort, { once: true })
  const timer = window.setTimeout(() => controller.abort(), 12000)
  try {
    const res = await fetch(fullUrl, { cache: 'no-store', signal: controller.signal })
    if (!res.ok) throw Error('读取失败，请刷新后重试')
    return await res.json()
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onAbort)
  }
}

function savedHosts(): string[] {
  try {
    const stored = JSON.parse(localStorage.getItem('orvixHosts') || '[]')
    return stored.filter((s: unknown) => typeof s === 'string' && new URL(s).origin === s && s.startsWith('https://')).slice(0, 12)
  } catch {
    return []
  }
}

export function mobileTools({ demo, active, page, online, notice, projectId, url, post }: Env) {
  const caps = ref<Boot>(demo ? { canWrite: true, allowWrite: true, changes: true, respond: true, approve: true, logs: true, services: true } : {})
  const busy = ref(false)
  const loading = ref(false)
  const answers = ref<string[]>([])
  const changes = ref<Change[] | null>(null)
  const older = ref<Message[]>([])
  const cursor = ref<number>()
  const services = ref<Service[]>([])
  const before = computed(() => cursor.value ?? active.value?.before ?? 0)
  const serviceLog = ref<{ id: string; text: string }>()
  const hosts = ref(demo ? [] : savedHosts())
  const address = ref('')
  const pushAvailable = computed(() => !!caps.value.pushKey && 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window)

  const pendingMap = ref<Record<string, { requestId: string; done?: (id: string) => void }>>({})
  const pending = computed(() => pendingMap.value[projectId.value]?.requestId || '')

  let generation = 0
  let loadingID = 0
  let loadAbort: AbortController | undefined

  function abortLoad() {
    loadAbort?.abort()
    loadAbort = undefined
    loadingID++
    loading.value = false
  }

  function resetProject() {
    generation++
    abortLoad()
    services.value = []
    changes.value = null
    older.value = []
    answers.value = []
    cursor.value = undefined
    serviceLog.value = undefined
    busy.value = false
  }

  function clear() {
    resetProject()
    caps.value = {}
    pendingMap.value = {}
  }

  watch(() => active.value?.approvalId, () => { answers.value = [] })
  watch(() => [projectId.value, active.value?.id, active.value?.historyKey] as const, ([proj, id, key], [prevProj, prev, prevKey]) => {
    if (proj !== prevProj || id !== prev || key !== prevKey) {
      older.value = []
      cursor.value = undefined
    }
  })
  watch(() => active.value?.version, () => { changes.value = null })
  watch(page, () => {
    serviceLog.value = undefined
    changes.value = null
    abortLoad()
  })

  async function command(action: string, data: object, done: (id: string) => void) {
    const reqProject = projectId.value
    if (busy.value || pendingMap.value[reqProject]?.requestId || !online.value) return
    const requestId = crypto.randomUUID()
    const seq = generation
    busy.value = true
    notice.value = ''
    try {
      let res: Response | undefined
      try {
        res = await post('commands', { ...data, action, requestId }, reqProject)
      } catch {
        /* 断网后仅查询结果 */
      }
      if (seq !== generation || projectId.value !== reqProject) return
      if (!res || res.status === 202 || res.status >= 500) {
        pendingMap.value = { ...pendingMap.value, [reqProject]: { requestId, done } }
        await checkResult(reqProject)
        return
      }
      const out = await res.json().catch(() => ({}))
      if (seq !== generation || projectId.value !== reqProject) return
      if (!res.ok) {
        notice.value = out.error || '主机拒绝了操作，请刷新'
        return
      }
      done(out.id)
    } finally {
      if (seq === generation) busy.value = false
    }
  }

  async function checkResult(targetProject = projectId.value) {
    const entry = pendingMap.value[targetProject]
    if (!entry?.requestId) return
    const key = entry.requestId
    const seq = generation
    try {
      const res = await fetch(url('operations/' + encodeURIComponent(key), undefined, targetProject), {
        cache: 'no-store',
        signal: AbortSignal.timeout(8000),
      })
      const out = await res.json()
      if (seq !== generation || projectId.value !== targetProject || pendingMap.value[targetProject]?.requestId !== key) return
      if (res.status === 200 && !out.pending && out.status !== 'unknown' && out.id) {
        const next = { ...pendingMap.value }
        delete next[targetProject]
        pendingMap.value = next
        entry.done?.(out.id)
      } else if (res.status === 409) {
        const next = { ...pendingMap.value }
        delete next[targetProject]
        pendingMap.value = next
        notice.value = out.error || '操作未执行'
      }
    } catch {
      /* 保留请求编号，绝不自动重发 */
    }
  }

  function dismissPending() {
    const targetProject = projectId.value
    if (!pendingMap.value[targetProject]) return
    if (confirm('请先在主机上核对执行记录。清除后重新提交可能产生重复任务。')) {
      const next = { ...pendingMap.value }
      delete next[targetProject]
      pendingMap.value = next
    }
  }

  async function load<T>(path: string, params: Record<string, string> | undefined, apply: (data: T) => void) {
    if (loading.value) return
    const seq = generation
    const reqProject = projectId.value
    const token = ++loadingID
    loadAbort?.abort()
    const controller = loadAbort = new AbortController()
    loading.value = true
    try {
      const out = await read<T>(url(path, params, reqProject), controller.signal)
      if (seq === generation && token === loadingID && projectId.value === reqProject) apply(out)
    } catch {
      if (seq === generation && token === loadingID && projectId.value === reqProject) {
        notice.value = '加载失败，请刷新后重试'
      }
    } finally {
      if (token === loadingID) {
        loading.value = false
        if (loadAbort === controller) loadAbort = undefined
      }
    }
  }

  async function historyPage() {
    const s = active.value
    if (!s?.historyKey || !before.value) return
    await load<{ messages: Message[]; before: number }>('history', { id: s.id, key: s.historyKey, before: String(before.value) }, out => {
      if (active.value?.id !== s.id || active.value.historyKey !== s.historyKey) return
      const box = document.getElementById('messages')
      const height = box?.scrollHeight || 0
      older.value = [...out.messages, ...older.value]
      cursor.value = out.before
      requestAnimationFrame(() => { if (box) box.scrollTop += box.scrollHeight - height })
    })
  }

  function showChanges() {
    const s = active.value
    if (!s) return
    if (changes.value) {
      changes.value = null
      return
    }
    if (demo) {
      changes.value = [{ path: 'src/reconnect.ts', patch: '- append(message)\n+ if (!seen.has(message.id)) append(message)' }]
      return
    }
    void load<Change[]>('changes', { id: s.id, version: s.version || '' }, items => {
      if (active.value?.version === s.version && active.value?.id === s.id) changes.value = items || []
    })
  }

  function respond(action: 'answer' | 'deny') {
    const s = active.value
    if (!s?.approvalId || !caps.value.respond || (action === 'deny' && !confirm('拒绝这次请求？'))) return
    void command(action, { id: s.id, version: s.version, approvalId: s.approvalId, answers: action === 'answer' ? answers.value : [] }, () => {
      answers.value = []
      notice.value = '已提交答复'
    })
  }

  function decide(action: 'approve' | 'reject') {
    const s = active.value
    if (!s?.approvalId || !s.approval || s.questions?.length || !caps.value.approve) return
    if (action === 'reject' && !confirm('拒绝这次执行请求？')) return
    if (demo) {
      s.approvalId = ''
      s.approval = ''
      s.status = action === 'approve' ? '运行中' : '已停止'
      s.summary = action === 'approve' ? '已允许单次执行' : '已拒绝执行请求'
      notice.value = action === 'approve' ? '已允许单次执行' : '已拒绝执行'
      return
    }
    void command(action, { id: s.id, version: s.version, approvalId: s.approvalId }, () => {
      notice.value = action === 'approve' ? '已允许单次执行' : '已拒绝执行'
    })
  }

  function listServices() {
    if (demo) {
      if (!services.value.length) services.value = [{ id: 'app', name: '工作台预览', running: true, status: '运行中' }]
      return
    }
    void load<Service[]>('services', undefined, items => { services.value = items || [] })
  }

  function showLog(id: string) {
    if (serviceLog.value?.id === id) {
      serviceLog.value = undefined
      return
    }
    if (demo) {
      serviceLog.value = { id, text: '工作台预览已启动' }
      return
    }
    void load<string>('service-log', { id }, text => { serviceLog.value = { id, text: text || '暂无日志' } })
  }

  function control(item: Service, action: string) {
    const label = action === 'stopService' ? '停止' : action === 'restart' ? '重启' : '启动'
    if (!confirm(label + '「' + item.name + '」？')) return
    if (demo) {
      item.running = action !== 'stopService'
      item.status = item.running ? '运行中' : '已停止'
      return
    }
    void command(action, { id: item.id }, () => { if (page.value === 'host') listServices() })
  }

  function saveHost(value: string, remove = false) {
    if (demo) return
    try {
      const parsed = new URL(value.trim())
      if (parsed.protocol !== 'https:' || parsed.username || parsed.password || parsed.pathname !== '/' || parsed.hash || parsed.search) throw Error()
      const next = hosts.value.filter(s => s !== parsed.origin)
      if (!remove) next.unshift(parsed.origin)
      localStorage.setItem('orvixHosts', JSON.stringify(next.slice(0, 12)))
      hosts.value = next.slice(0, 12)
      address.value = ''
    } catch {
      notice.value = '请填写有效的 HTTPS 主机地址，并允许本地存储'
    }
  }

  async function togglePush() {
    if (busy.value || !pushAvailable.value) return
    const seq = generation
    const reqProject = projectId.value
    busy.value = true
    try {
      const enable = !caps.value.subscribed
      if (enable && await Notification.requestPermission() !== 'granted') throw Error()
      const reg = await Promise.race([navigator.serviceWorker.ready, new Promise<never>((_, reject) => setTimeout(reject, 8000))])
      let sub = await reg.pushManager.getSubscription()
      if (enable) {
        if (sub) await sub.unsubscribe()
        const key = caps.value.pushKey!.replace(/-/g, '+').replace(/_/g, '/')
        sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: Uint8Array.from(atob(key), c => c.charCodeAt(0)) })
      }
      if (seq !== generation || projectId.value !== reqProject) return
      const res = await post(enable ? 'push' : 'unsubscribe', enable ? sub!.toJSON() : {}, reqProject)
      if (!res.ok) throw Error()
      if (seq === generation && projectId.value === reqProject) caps.value.subscribed = enable
      if (!enable && sub) await sub.unsubscribe()
    } catch {
      if (seq === generation) notice.value = '通知设置失败，请检查浏览器权限及主屏幕安装状态'
    } finally {
      if (seq === generation) busy.value = false
    }
  }

  return {
    serviceLog,
    showLog,
    caps,
    busy,
    pending,
    checkResult,
    dismissPending,
    loading,
    changes,
    answers,
    older,
    before,
    services,
    hosts,
    address,
    resetProject,
    clear,
    command,
    historyPage,
    showChanges,
    respond,
    decide,
    listServices,
    control,
    saveHost,
    pushAvailable,
    togglePush,
  }
}
