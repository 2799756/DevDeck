import { createApp, computed, ref, nextTick, onUnmounted, type RenderFunction } from 'vue'
declare const __DEMO__: boolean
declare const render: RenderFunction
import { usePhotos } from './photos'
import { modelPicker } from './models'
import { mobileTools, type ProjectOption, type Session } from './tools'

const PROJECT_STORAGE_KEY = 'orvix.mobile.project'

type EventDelta = {
  remove?: string[]
  upsert?: Session[]
  order?: string[]
}

function examples(): Session[] {
  return [
    ['给结算页增加优惠券入口', 'Storefront', '待回复', '有多张可用券时，默认选优惠金额最大的一张吗？', '14:32', '把优惠券放在订单金额下面，用户可以手动换券。'],
    ['修复断线重连后消息重复', 'Orvix', '运行中', '已复现重复消息，正在验证重连后的去重逻辑。', '14:28', '切换网络后偶尔会看到两条相同的回复，帮我排查。'],
    ['优化首页图片加载', 'Storefront', '运行中', '已生成响应式图片，正在检查移动端首屏。', '14:12', '提升移动端首屏加载速度，保留图片清晰度。'],
    ['整理本周迭代记录', 'Orvix', '已完成', '已按功能、修复和已知问题整理了 12 条记录。', '13:40', '整理本周发布说明。'],
    ['检查订单接口回归', 'Storefront', '失败', '测试数据库连接超时，未写入订单数据。', '11:06', '跑一次订单接口回归。'],
    ['调整侧栏快捷键', 'Orvix', '已完成', '已验证深浅主题和键盘导航。', '昨天', '完善侧栏的键盘操作。'],
  ].map(([title, project, status, summary, time, prompt], i) => ({
    id: String(i + 1),
    title,
    project,
    status,
    summary,
    time,
    hasChanges: i === 1,
    messages: [{ role: 'user', text: prompt, time }, { role: 'assistant', text: summary, time }],
  }))
}

function readSavedProject(demo: boolean): string {
  if (demo) return ''
  try {
    return localStorage.getItem(PROJECT_STORAGE_KEY) || ''
  } catch {
    return ''
  }
}

function writeSavedProject(demo: boolean, id: string) {
  if (demo) return
  try {
    if (id) localStorage.setItem(PROJECT_STORAGE_KEY, id)
    else localStorage.removeItem(PROJECT_STORAGE_KEY)
  } catch {}
}

function setup() {
  const demo = __DEMO__
  const paired = ref(demo)
  const online = ref(demo)
  const canWrite = ref(demo)
  const host = ref(demo ? 'Studio PC' : location.hostname)
  const page = ref(demo ? 'list' : 'host')
  const rows = ref<Session[]>(demo ? examples() : [])
  const id = ref('')
  const notice = ref('')
  const query = ref('')
  const filter = ref('全部')
  const projects = ref<ProjectOption[]>(demo ? [{ id: 'Orvix', name: 'Orvix' }, { id: 'Storefront', name: 'Storefront' }] : [])
  const projectId = ref(demo ? 'Orvix' : readSavedProject(demo))
  const demoProjectFilter = ref('')
  const switchingProject = ref(false)
  const invite = ref('')
  const drafts = ref<Record<string, string>>({})

  const project = computed(() => projects.value.find(p => p.id === projectId.value)?.name || projects.value[0]?.name || '')
  const projectKey = computed(() => projectId.value || project.value)
  const activeProjectChip = computed(() => demo ? demoProjectFilter.value : projectId.value)
  const active = computed(() => rows.value.find(s => s.id === id.value) ?? null)

  function remoteUrl(path: string, params?: Record<string, string>, proj = projectId.value) {
    const q = new URLSearchParams()
    if (proj) q.set('project', proj)
    if (params) {
      for (const [k, v] of Object.entries(params)) {
        if (v !== undefined && v !== '') q.set(k, v)
      }
    }
    const qs = q.toString()
    return '/remote/v1/' + path + (qs ? '?' + qs : '')
  }

  let source: EventSource | undefined
  let timer = 0
  let epoch = 0
  let bootAbort: AbortController | undefined
  let csrf = ''
  const waiting = ref('')
  const pinPairing = ref(false)
  const standalone = window.matchMedia?.('(display-mode: standalone)').matches || (navigator as Navigator & { standalone?: boolean }).standalone === true
  let expires = 0
  let cursor = ''
  let baselineKey = ''
  let hasBaseline = false
  let loadedProjectId = ''
  let resumePage = ''
  let revealID = ''

  async function post(action: string, data: object, proj = projectId.value) {
    const target = action === 'pair' ? '/remote/v1/pair' : remoteUrl(action, undefined, proj)
    const headers: Record<string, string> = { 'Content-Type': 'application/json' }
    if (action !== 'pair') headers['X-CSRF-Token'] = csrf
    return fetch(target, {
      method: 'POST',
      headers,
      body: JSON.stringify(data),
      signal: AbortSignal.timeout('images' in data ? 45000 : 10000),
    })
  }

  const tools = mobileTools({ demo, active, page, online, notice, projectId, url: remoteUrl, post })
  const controllable = computed(() => active.value?.canControl !== false && (!active.value?.writes || !!tools.caps.value.allowWrite))
  const maySend = computed(() => canWrite.value && controllable.value && (demo || active.value?.status !== '待回复'))
  const picker = modelPicker(demo, page, projectKey, active, maySend, canWrite, () => !!tools.caps.value.allowWrite, () => refresh(false), switchingProject)
  const { pick } = picker
  const mayAnswer = computed(() => !!tools.caps.value.respond && controllable.value && !!active.value?.approvalId && !!active.value.questions?.length)
  const mayApprove = computed(() =>
    !!tools.caps.value.approve &&
    active.value?.canControl !== false &&
    !!active.value?.approvalId &&
    !!active.value?.approval &&
    !active.value?.questions?.length
  )
  const permissionSummary = computed(() => {
    const parts: string[] = []
    if (canWrite.value) parts.push(tools.caps.value.allowWrite ? '执行与写入' : '只读执行')
    if (tools.caps.value.approve) parts.push('执行审批')
    if (tools.caps.value.respond) parts.push('问答')
    if (tools.caps.value.changes) parts.push('差异')
    return parts.length ? parts.join(' · ') : '仅查看'
  })

  const draftKey = () => page.value === 'new'
    ? 'new:' + projectKey.value
    : (projectKey.value ? projectKey.value + ':' : '') + id.value
  const supportsPhotos = computed(() => (demo || !!tools.caps.value.images) && ['Codex', 'Antigravity'].includes(pick.current?.agent || ''))
  const attachment = usePhotos(draftKey, () => supportsPhotos.value && !tools.busy.value && !tools.pending.value, notice)
  const readyToSend = computed(() => !attachment.processing.value && (attachment.photos.value.length ? supportsPhotos.value : !!draft.value.trim()))
  const draft = computed({
    get: () => drafts.value[draftKey()] || '',
    set: v => { drafts.value[draftKey()] = v },
  })
  const sessions = computed(() => rows.value.filter(s =>
    (!demo || !demoProjectFilter.value || s.project === demoProjectFilter.value) &&
    (filter.value === '全部' || s.status === filter.value) &&
    [s.title, s.project, s.summary].join(' ').toLowerCase().includes(query.value.trim().toLowerCase())
  ).sort((a, b) => Number(b.status === '待回复') - Number(a.status === '待回复')))
  const tabs = ['全部', '运行中', '待回复', '已完成', '失败', '已停止']

  function displayTime(value: string) {
    if (!/^\d{2}-\d{2} \d{2}:\d{2}$/.test(value)) return value
    const now = new Date()
    const today = [now.getMonth() + 1, now.getDate()].map(n => String(n).padStart(2, '0')).join('-')
    return value.startsWith(today) ? value.slice(-5) : value.slice(0, 5)
  }

  const tones: Record<string, string> = { '运行中': 'running', '已完成': 'done', '待回复': 'waiting', '失败': 'failed' }
  const tone = (status: string) => tones[status] || 'stopped'
  function diffTone(line: string) {
    if (line.startsWith('+++') || line.startsWith('---')) return 'diff-meta'
    if (line.startsWith('+')) return 'diff-add'
    if (line.startsWith('-')) return 'diff-del'
    if (line.startsWith('@@')) return 'diff-hunk'
    return ''
  }

  const searching = ref(false)
  const searchInput = ref<HTMLInputElement>()
  const feed = ref<HTMLElement>()
  let scrollTop = 0

  function toggleSearch() {
    searching.value = !searching.value
    if (searching.value) void nextTick(() => searchInput.value?.focus())
    else query.value = ''
  }
  function setFilter(tab: string) {
    filter.value = tab
    if (feed.value) feed.value.scrollTop = 0
  }

  function resetStreamBaseline() {
    cursor = ''
    baselineKey = ''
    hasBaseline = false
  }

  function close() {
    epoch++
    clearTimeout(timer)
    bootAbort?.abort()
    bootAbort = undefined
    source?.close()
    source = undefined
  }

  function reset() {
    close()
    resetStreamBaseline()
    paired.value = online.value = false
    switchingProject.value = false
    if (!demo) {
      canWrite.value = false
      tools.clear()
      writeSavedProject(demo, '')
    }
    rows.value = []
    drafts.value = {}
    attachment.clearPhotos()
    picker.reset()
    id.value = query.value = csrf = waiting.value = invite.value = resumePage = loadedProjectId = ''
    projectId.value = ''
    demoProjectFilter.value = ''
    projects.value = []
    searching.value = false
    filter.value = '全部'
    scrollTop = 0
    revealID = ''
    page.value = 'host'
  }

  function bottom() {
    void nextTick(() => {
      const el = document.getElementById('messages')
      if (el) el.scrollTop = el.scrollHeight
    })
  }

  function applyUpdates(updates: Session[], targetKey: string, nextCursor: string, isSnapshot: boolean) {
    const el = document.getElementById('messages')
    const follow = !el || el.scrollHeight - el.clientHeight - el.scrollTop < 64
    const previous = rows.value
    if (!tools.caps.value.subscribed && previous.some(s => updates.some(u => u.id === s.id && u.status !== s.status && ['待回复', '已完成', '失败'].includes(u.status)))) {
      notice.value = '任务状态已更新'
    }
    if (notice.value === '连接中断，正在重新连接' || notice.value === '主机暂时离线，正在重试') notice.value = ''
    if (isSnapshot) {
      hasBaseline = true
      baselineKey = targetKey
      cursor = nextCursor
    } else if (nextCursor) {
      cursor = nextCursor
    }
    rows.value = updates
    if (resumePage) { page.value = resumePage; resumePage = '' }
    online.value = true
    if (revealID && page.value === 'list' && updates.some(row => row.id === revealID)) {
      openSession(revealID)
      return
    }
    if (page.value === 'detail' && !active.value) {
      go('list')
      notice.value = '会话已不可用'
      return
    }
    if (follow) bottom()
  }

  function applyDelta(raw: string, eventId: string, targetKey: string) {
    if (!hasBaseline || baselineKey !== targetKey) {
      resetStreamBaseline()
      stream()
      return
    }
    let delta: EventDelta
    try {
      delta = JSON.parse(raw)
    } catch {
      resetStreamBaseline()
      stream()
      return
    }
    const map = new Map<string, Session>(rows.value.map(s => [s.id, s]))
    if (Array.isArray(delta.remove)) {
      for (const rid of delta.remove) map.delete(rid)
    }
    if (Array.isArray(delta.upsert)) {
      for (const row of delta.upsert) {
        if (row && row.id) map.set(row.id, row)
      }
    }
    let next: Session[]
    if (Array.isArray(delta.order)) {
      if (delta.order.some(oid => !map.has(oid))) {
        resetStreamBaseline()
        stream()
        return
      }
      const seen = new Set<string>()
      next = []
      for (const oid of delta.order) {
        if (seen.has(oid)) continue
        seen.add(oid)
        const item = map.get(oid)
        if (item) next.push(item)
      }
      for (const [oid, item] of map) {
        if (!seen.has(oid)) next.push(item)
      }
    } else {
      next = [...map.values()]
    }
    applyUpdates(next, targetKey, eventId || cursor, false)
  }

  function stream() {
    close()
    const targetKey = projectId.value + '\0' + id.value
    const canResume = hasBaseline && !!cursor && baselineKey === targetKey
    if (!canResume) {
      resetStreamBaseline()
    }
    const params: Record<string, string> = {}
    if (id.value) params.session = id.value
    if (canResume) params.cursor = cursor
    const conn = source = new EventSource(remoteUrl('events', params))
    conn.addEventListener('snapshot', event => {
      if (source !== conn) return
      const me = event as MessageEvent
      let updates: Session[]
      try {
        updates = JSON.parse(me.data)
      } catch {
        return
      }
      applyUpdates(Array.isArray(updates) ? updates : [], targetKey, me.lastEventId || '', true)
    })
    conn.addEventListener('delta', event => {
      if (source !== conn) return
      const me = event as MessageEvent
      applyDelta(me.data, me.lastEventId || '', targetKey)
    })
    conn.onerror = () => {
      if (source !== conn) return
      close()
      online.value = false
      notice.value = '连接中断，正在重新连接'
      timer = window.setTimeout(() => void refresh(false), 2000)
    }
  }

  function switchProject(nextId: string) {
    if (demo) {
      if (page.value === 'list') {
        demoProjectFilter.value = demoProjectFilter.value === nextId ? '' : nextId
        if (nextId) projectId.value = nextId
        if (feed.value) feed.value.scrollTop = 0
      } else {
        projectId.value = nextId
      }
      return
    }
    if (!nextId || (nextId === projectId.value && !switchingProject.value && loadedProjectId === nextId)) return
    close()
    resetStreamBaseline()
    projectId.value = nextId
    writeSavedProject(demo, nextId)
    switchingProject.value = true
    rows.value = []
    id.value = ''
    revealID = ''
    scrollTop = 0
    query.value = ''
    filter.value = '全部'
    searching.value = false
    if (page.value === 'detail') page.value = 'list'
    tools.resetProject()
    picker.resetProject()
    notice.value = ''
    void refresh(true, { explicitProject: true })
  }

  function go(to: string) {
    if ((!paired.value && to !== 'host') || (to === 'new' && !canWrite.value)) return
    resumePage = revealID = ''
    if (page.value === 'list') scrollTop = feed.value?.scrollTop || 0
    page.value = to
    if (to === 'list') void nextTick(() => { if (feed.value) feed.value.scrollTop = scrollTop })
    if (to === 'new') void nextTick(() => document.querySelector<HTMLTextAreaElement>('.prompt textarea')?.focus())
    notice.value = ''
    if (to !== 'detail') id.value = ''
    if (!demo && paired.value && !switchingProject.value) stream()
  }

  function openSession(key: string) {
    id.value = key
    go('detail')
    bottom()
  }

  function send() {
    const pictures = attachment.photos.value
    const original = draft.value.trim()
    const text = original || (pictures.length ? '请分析所附图片。' : '')
    const selection = picker.selection.value
    if (!paired.value || !online.value || switchingProject.value || !readyToSend.value || !canWrite.value || pick.loading || pick.error || pick.open || (pick.visible && !selection)) return
    if (!demo) {
      const item = active.value
      const isNew = page.value === 'new'
      const key = draftKey()
      const editKey = picker.key.value
      if (!isNew && (!maySend.value || !item || item.status === '运行中')) return
      const payload: Record<string, unknown> = { text, id: item?.id || '', version: item?.version || '' }
      if (pictures.length) payload.images = pictures
      if (selection) payload.selection = selection
      void tools.command(isNew ? 'new' : 'send', payload, result => {
        attachment.sentPhotos(key, pictures)
        if (drafts.value[key]?.trim() === original) drafts.value[key] = ''
        picker.accepted(editKey)
        if (isNew && page.value === 'new') {
          query.value = ''
          filter.value = '全部'
          searching.value = false
          scrollTop = 0
          go('list')
          if (rows.value.some(row => row.id === result)) openSession(result)
          else revealID = result
        } else if (active.value?.id === item?.id) bottom()
      })
      return
    }
    const time = new Date().toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })
    let item = active.value
    if (page.value === 'new') {
      item = { id: String(Date.now()), title: text.slice(0, 32), project: project.value, status: '运行中', summary: '', time, messages: [] }
      rows.value.unshift(item)
    }
    if (!item || (item.status === '运行中' && item.messages.length)) return
    if (selection) {
      item.selection = { ...selection }
      item.writes = selection.write
    }
    picker.accepted(picker.key.value)
    attachment.sentPhotos(draftKey(), pictures)
    draft.value = ''
    item.messages.push({ role: 'user', text: pictures.length ? '〔附图 ' + pictures.length + ' 张〕\n' + text : text, time })
    item.status = '运行中'
    item.time = time
    item.summary = '演示任务已接收，未调用模型'
    item.messages.push({ role: 'assistant', text: item.summary, time })
    query.value = ''
    filter.value = '全部'
    searching.value = false
    scrollTop = 0
    openSession(item.id)
  }

  function stop() {
    if (!online.value || !canWrite.value || !controllable.value || active.value?.status !== '运行中' || !confirm('停止当前任务？')) return
    if (!demo) {
      void tools.command('stop', { id: active.value.id, version: active.value.version }, () => { notice.value = '已提交停止请求' })
      return
    }
    active.value.status = '已停止'
    active.value.summary = '已手动停止'
  }

  async function refresh(full = false, opts?: { explicitProject?: boolean }) {
    if (demo) { notice.value = '演示数据已刷新'; return }
    close()
    if (full) resetStreamBaseline()
    const seq = epoch
    const requestedProject = projectId.value
    const controller = bootAbort = new AbortController()
    const timeoutId = window.setTimeout(() => controller.abort(), 10000)
    try {
      let res = await fetch(remoteUrl('bootstrap', undefined, requestedProject), { cache: 'no-store', signal: controller.signal })
      if (seq !== epoch) return
      let fellBack = false
      if ((res.status === 403 || res.status === 404) && requestedProject) {
        res = await fetch('/remote/v1/bootstrap', { cache: 'no-store', signal: controller.signal })
        if (seq !== epoch) return
        fellBack = res.ok
      }
      if (res.status === 401 || res.status === 403) {
        switchingProject.value = false
        pinPairing.value = res.headers?.get?.('X-Orvix-Pairing') === 'pin'
        const code = res.headers?.get?.('X-Orvix-Verify')
        const wasWaiting = !!waiting.value
        if (pinPairing.value) waiting.value = code || ''
        if (waiting.value && (code || Date.now() < expires)) {
          notice.value = ''
          timer = window.setTimeout(() => void refresh(false), 2000)
        } else {
          const expired = wasWaiting || paired.value
          if (expired) reset()
          notice.value = wasWaiting ? '配对已取消或超时，请重新获取配对码' : expired ? '此窗口的授权已结束' : ''
        }
        return
      }
      if (!res.ok) throw Error()
      const data = await res.json()
      if (seq !== epoch) return
      host.value = data.host
      csrf = data.csrf
      const incomingProjects: ProjectOption[] = Array.isArray(data.projects) && data.projects.length
        ? data.projects
          .filter((p: unknown): p is { id: string; name: string } => !!p && typeof p === 'object' && typeof (p as { id?: unknown }).id === 'string')
          .map((p: { id: string; name?: string }) => ({ id: p.id, name: String(p.name || p.id) }))
        : (data.project ? [{ id: typeof data.projectId === 'string' ? data.projectId : '', name: String(data.project) }] : [])
      projects.value = incomingProjects
      const nextProjectId = typeof data.projectId === 'string' && data.projectId
        ? data.projectId
        : (incomingProjects[0]?.id || '')
      const projectChanged = loadedProjectId !== '' && loadedProjectId !== nextProjectId
      projectId.value = nextProjectId
      loadedProjectId = nextProjectId
      writeSavedProject(demo, nextProjectId)
      if (projectChanged) {
        resetStreamBaseline()
        rows.value = []
        tools.resetProject()
        if (page.value === 'detail') {
          id.value = ''
          page.value = 'list'
        }
      }
      canWrite.value = !!data.canWrite
      picker.catalog.value = data.catalog
      tools.caps.value = {
        images: !!data.images,
        canWrite: data.canWrite,
        allowWrite: data.allowWrite,
        changes: data.changes,
        respond: data.respond,
        approve: !!data.approve,
        services: data.services,
        logs: data.logs,
        pushKey: data.pushKey,
        subscribed: data.subscribed,
      }
      switchingProject.value = false
      if (page.value === 'new' && !canWrite.value) page.value = 'list'
      if (waiting.value) notice.value = ''
      else if (fellBack && opts?.explicitProject) notice.value = '所选项目已取消授权，已切换到默认项目'
      if (tools.pending.value) void tools.checkResult()
      waiting.value = ''
      if (!paired.value) page.value = 'list'
      paired.value = true
      stream()
    } catch {
      if (seq !== epoch) return
      switchingProject.value = false
      online.value = false
      notice.value = '主机暂时离线，正在重试'
      timer = window.setTimeout(() => void refresh(false), 5000)
    } finally {
      clearTimeout(timeoutId)
      if (bootAbort === controller) bootAbort = undefined
    }
  }

  async function pair() {
    if (demo) {
      paired.value = online.value = true
      rows.value = examples()
      projects.value = [{ id: 'Orvix', name: 'Orvix' }, { id: 'Storefront', name: 'Storefront' }]
      projectId.value = 'Orvix'
      go('list')
      return
    }
    if (!invite.value.trim() || waiting.value) return
    close()
    resetStreamBaseline()
    projectId.value = ''
    loadedProjectId = ''
    writeSavedProject(demo, '')
    const seq = epoch
    waiting.value = '…'
    try {
      let token = invite.value.trim()
      if (token.startsWith('https://')) {
        const link = new URL(token)
        if (link.origin !== location.origin) throw Error()
        token = new URLSearchParams(link.hash.slice(1)).get('invite') || ''
      }
      const res = await post('pair', { invite: token })
      if (seq !== epoch) return
      if (!res.ok) {
        waiting.value = ''
        if (res.status === 409) { await refresh(true); return }
        notice.value = res.status === 429 ? '尝试次数过多，请稍后再试' :
          res.status === 401 ? '邀请已使用或过期，请从电脑获取新的配对码' : '配对失败，请重新获取邀请'
        if (res.status === 401) invite.value = ''
        return
      }
      const data = await res.json()
      if (seq !== epoch) return
      invite.value = ''
      waiting.value = data.code
      expires = Date.now() + 120000
      await refresh(true)
    } catch {
      if (seq === epoch) {
        waiting.value = ''
        notice.value = '配对失败，请检查网络并获取新邀请'
      }
    }
  }

  async function logout() {
    if (!demo) {
      try {
        const res = await post('logout', {})
        if (!res.ok && res.status !== 401) throw Error()
      } catch {
        notice.value = '注销失败，请重试或在电脑上撤销授权'
        return
      }
    }
    reset()
  }

  if (!demo) {
    if ('serviceWorker' in navigator) {
      void navigator.serviceWorker.register('/mobile-sw.js').catch(() => { tools.caps.value.pushKey = '' })
    }
    if (!standalone) invite.value = new URLSearchParams(location.hash.slice(1)).get('invite') || ''
    if (location.hash) history.replaceState(null, '', location.pathname)
    const hide = () => {
      close()
      online.value = false
    }
    const show = () => { if (!document.hidden) void refresh(false); else hide() }
    document.addEventListener('visibilitychange', show)
    window.addEventListener('pagehide', hide)
    window.addEventListener('pageshow', show)
    onUnmounted(() => {
      close()
      document.removeEventListener('visibilitychange', show)
      window.removeEventListener('pagehide', hide)
      window.removeEventListener('pageshow', show)
    })
    if (document.readyState === 'complete') show()
  }

  // iOS 键盘会改变可见视口的位置和高度，保持输入区在其上方。
  const viewport = window.visualViewport
  if (viewport) {
    const align = () => {
      if (viewport.scale !== 1) return
      document.documentElement.style.setProperty('--screen-height', viewport.height + 'px')
      document.documentElement.style.setProperty('--screen-top', viewport.offsetTop + 'px')
    }
    align()
    viewport.addEventListener('resize', align)
    viewport.addEventListener('scroll', align)
    onUnmounted(() => {
      viewport.removeEventListener('resize', align)
      viewport.removeEventListener('scroll', align)
    })
  }
  return {
    ...tools,
    ...attachment,
    readyToSend,
    supportsPhotos,
    pick,
    controllable,
    maySend,
    mayAnswer,
    mayApprove,
    permissionSummary,
    page,
    host,
    online,
    demo,
    canWrite,
    paired,
    notice,
    query,
    filter,
    draft,
    project,
    projectId,
    activeProjectChip,
    switchingProject,
    switchProject,
    invite,
    waiting,
    pinPairing,
    projects,
    sessions,
    active,
    go,
    openSession,
    send,
    stop,
    pair,
    logout,
    refresh,
    displayTime,
    tone,
    diffTone,
    tabs,
    searching,
    searchInput,
    feed,
    toggleSearch,
    setFilter,
  }
}

createApp({ setup, render }).mount('#app')
