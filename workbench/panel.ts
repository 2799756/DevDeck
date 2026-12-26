import { isSteer, standaloneChat } from './types'
import { createStaticVNode, defineComponent, h, type Component, type PropType } from 'vue'
import { confirmOpen, showNoticeDialog } from './confirm'
import { highlightCode } from './format'
import { createSettings } from './settings'
import { remoteSettings } from './remoteSettings'
import { createChat } from './chat'
import { createDesk } from './desk'
import { createWorkflow } from './workflow'
import { createAutomation } from './automation'
import { createServices } from './services'
import { createUsage, type QuotaAction } from './usage'
import { createAgentHub } from './agentHub'
import { createGit } from './git'
import { createApi } from './api'
import { createBrowser } from './browser'
import { computed, nextTick, onScopeDispose, ref, watch, shallowReactive, shallowRef } from 'vue'
import type { Message, Activity, Status, OpenerInfo, Project, Model, Session, Draft, ChatActions, ContextMenuItem, GitHistoryCommit, Packet, WorkbenchCmd } from './types'
import { renderMarkdown, agentIconSvg, agentMeta, formatEffortLabel, formatEffortShort, stripAnsiText } from './format'
import { formatModelName } from './modelNames'
import { agentBadge, formatDuration } from './api'
import { createApp, onMounted } from 'vue'
import { mountSegmentThumbs } from './motion'
declare function render(): unknown
declare function renderPane(): unknown

// 在元素插入 DOM 前同步挂入 selectedcontent 按钮，既能单独裁剪长名称避免覆盖箭头，又避免 Chromium base-select 挂载后补插导致重复文本。
function mountSelectLabel(select: HTMLSelectElement | null | undefined) {
  if (!select || !('HTMLSelectedContentElement' in window) || select.multiple || select.size > 1) return
  if (select.firstElementChild?.tagName === 'BUTTON') return
  const doc = select.ownerDocument || document
  const label = doc.createElement('button')
  label.type = 'button'
  label.append(doc.createElement('selectedcontent'))
  select.prepend(label)
}

// 打开或切换分类时只滚动导航，保留搜索框和表单的焦点。
function revealModalTab(page: HTMLElement) {
  const tab = page.parentElement?.querySelector<HTMLElement>('.modalSide :is([aria-current=page], [aria-pressed=true])')
  tab?.scrollIntoView({block:'nearest', inline:'nearest'})
}

// 集中维护多个面板共用的响应式状态和命令通道。
function createChannel(){
  const isBrowser = typeof window !== 'undefined' && typeof document !== 'undefined' && typeof fetch === 'function'
  const mockHost = typeof window.workbenchCommand === 'function'
  const projects = ref<Project[]>([])
  const saved = ref<Session[]>([])
  const empty = ref<Session[]>([])
  const drafts = ref<Record<number, Draft>>({})
  const pending = ref(new Map<number, { seq: number; text: string; prompt?: string; files?: Draft['files']; images?: string[]; prevMsgCount?: number }>())
  const cliDefaults = ref<Record<string, { Model?: string; Effort?: string; Fast?: boolean }>>({})
  const agyCatalog = ref<Packet['AgyCatalog']>()
  const agyError = ref('')
  const stars = ref<string[]>([])
  const limit = ref(3)
  const connectionState = ref<'loading' | 'online' | 'reconnecting' | 'unauthorized'>(isBrowser && !mockHost ? 'loading' : 'online')
  const darkTheme = ref(false)
  const hasFork = ref(false)
  const openers = ref<OpenerInfo[]>([])
  const sidebarOpen = ref(true)
  const pinned = ref(false)
  const packet=shallowRef<Packet>()
  const submitting=shallowReactive(new Map<number,{id:number;text:string;images:string[];files:Draft['files'];steer:boolean;promoteTurn?:number;queued?:boolean}>())
  const previewAttach=shallowRef<(image:HTMLImageElement)=>Promise<void>>()
  return {previewAttach,previewImages:ref<string[]>([]),previewIndex:ref(0),isBrowser,mockHost,packet,submitting,projects,saved,empty,drafts,pending,cliDefaults,agyCatalog,agyError,stars,limit,connectionState,darkTheme,hasFork,openers,sidebarOpen,pinned}
}

// 分屏共享会话、草稿和回执，选中项、滚动位置、菜单和 DOM 引用各自独立。
function createState(channel=createChannel(),paneID=0, displayMessages?:()=>Message[] | undefined) {
  const {isBrowser,mockHost,projects,saved,empty,drafts,pending,cliDefaults,agyCatalog,agyError,stars,limit,connectionState,darkTheme,hasFork,openers,sidebarOpen,pinned}=channel
  const agentPopover = ref(false)
  const permissionPopoverOpen = ref(false)

  const sessions = computed(() => [...empty.value, ...saved.value])

  const current = ref(paneID)
  const filter = ref<Status | '全部' | '任务' | '草稿'>('全部')
  const active = computed(() => {
    const session = sessions.value.find(s => s.ID === current.value)
    const messages = displayMessages?.()
    return session && messages ? {...session, Messages:messages} : session
  })
  // 主动关闭最后一份草稿后，项目仍可选中，无需创建占位会话。
  const idleProjectID = ref('')
  const project = computed(() => projects.value.find(p => p.ID === (active.value?.Project ?? idleProjectID.value)))
  const draft = computed(() => drafts.value[current.value])
  const models = ref<Model[]>([])
  const efforts = computed(() => models.value.find(m => m.Model === draft.value?.model)?.SupportedReasoningEfforts ?? [])
  const history = ref<HTMLElement>()
  const editor = ref<HTMLTextAreaElement>()
  const notice = ref('')
  const modelError = ref('')
  const deleting = ref(0)
  const targetProject = ref('')
  const query = ref('')
  const shortcuts=ref(true)

  const agy = computed(() => agyCatalog.value?.Models ?? [])

  // 回执前展示当前会话的发送内容，跳过压缩等无正文请求。
  const outgoing = computed(() => {
    const request = pending.value.get(current.value)
    if (!request?.prompt || request.seq === active.value?.SendID) return
    return {
      text: request.prompt,
      images: request.images,
      files: request.files?.map(f => typeof f === 'string' ? f : f.Name).join('、'),
    }
  })

  // 发送未被接受时恢复主会话或子线程原文，避免覆盖等待期间输入的新草稿。
  function rejectSend(id: number) {
    const request = pending.value.get(id)
    const d = drafts.value[id]
    if (request?.text && d && !d.text) d.text = request.text
    pending.value.delete(id)
  }
  // 自动应用期间也锁定会话，避免向即将清理的工作树发送任务。
  function busy(s: Session) {
    return !!s.TreeApplying || s.Status === '等待中' || s.Status === '进行中' || s.Status === '待确认' || pending.value.has(s.ID)
  }

  // 统一发送命令，失败时解除发送锁；支持附带原位切换等顶层控制字段。
  async function command(Action: string, ID = current.value, Request?: object, ApprovalID?: string, SendID?: number, extra?: Partial<WorkbenchCmd>) {
    try {
      await window.workbenchCommand({ Action, ID, Request, ApprovalID, SendID, ...(paneID && Action==='send'?{KeepSelection:true}:{}), ...extra })
    } catch (err) {
      if (SendID && pending.value.get(ID)?.seq === SendID) {
        rejectSend(ID)
      }
      notice.value = String((err as Error)?.message || err)
    }
  }

  // 等待消息渲染后滚动到底部。
  const scrollLocked=ref(false), atBottom=ref(true)
  // 只在跟随模式下自动滚动。
  function scroll() {
    nextTick(() => {
      if (!scrollLocked.value && history.value) history.value.scrollTop = history.value.scrollHeight
    })
  }
  return {
    channel, paneID, isBrowser, mockHost, connectionState, darkTheme, sidebarOpen, pinned,
    hasFork, openers, agentPopover, permissionPopoverOpen, projects, saved, empty,
    sessions, drafts, current, filter, active,
    project, idleProjectID, draft, models, efforts, history, editor,
    notice, modelError, pending, outgoing, rejectSend, deleting, limit, targetProject,
    query, shortcuts, stars, cliDefaults,
    agy, agyCatalog, agyError, busy, command, scroll, scrollLocked, atBottom,
  }
}

export type PanelState = ReturnType<typeof createState>

// 线性图标只使用本地路径，普通阶段用圆点表示。
const workIcons = {
  read:'M5 3h9l5 5v13H5z M13 3v6h6 M9 13h6 M9 17h5',
  search:'M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0 M15 15l6 6',
  edit:'M12 4H5a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2h13a2 2 0 0 0 2-2v-7 M9 15l1-4 9-9 3 3-9 9z',
  command:'M4 5l7 7-7 7 M13 19h8',
  tool:'M21 6a6 6 0 0 1-8 8l-7 7a2.8 2.8 0 0 1-4-4l7-7a6 6 0 0 1 8-8l-4 4 4 4z',
  approval:'M12 2l8 3v6q0 7-8 11-8-4-8-11V5z M8 12l3 3 5-6',
  thinking:'M12 5a3 3 0 0 0-6 0Q2 6 4 11q-4 5 1 7a3.5 3.5 0 0 0 7 0V5a3 3 0 0 1 6 0q4 1 2 6 4 5-1 7a3.5 3.5 0 0 1-7 0 M4 11q4 0 4 3 M20 11q-4 0-4 3',
}

// 组标题优先提示失败和待确认，不让已结束的首行遮住后续进度。
const workPriority = { done: 0, running: 1, waiting: 2, failed: 3 }

// 连续读图逐行展示，完成后按路径合并预览，其他操作保留原有折叠分组。
function workGroups(items?:Activity[]){
  const groups:{key:string,note?:string,images?:Set<string>,steps:Activity[],icon?:string,expandable?:boolean,tree?:boolean,status?:Activity['Status']}[]=[]
  let batch:typeof groups[number] | undefined
  for(const a of items||[]){
    const lookup=a.Kind==='read'||a.Kind==='search'
    const thinking=a.Kind==='stage' && a.Title==='模型推理处理'
    if(a.Kind==='reply'||(thinking && (!a.Status || a.Status==='done')))continue
    if(a.Kind==='image'){
      batch=undefined
      let group=groups.at(-1)
      if(!group?.images){
        group={key:a.ID,steps:[],images:new Set<string>()}
        groups.push(group)
      }
      group.steps.push(a)
      if(a.Status==='done' && a.Detail) group.images?.add(a.Detail)
      continue
    }
    const command=a.Kind==='command'
    if((!lookup && !command) || command !== (batch?.steps[0].Kind==='command')) batch=undefined
    if(a.Kind==='commentary'){
      if(a.Detail) groups.push({key:a.ID,note:a.Detail,steps:[]})
      continue
    }
    if(batch){
      batch.steps.push(a)
      if(!batch.status || workPriority[a.Status]>workPriority[batch.status]) batch.status=a.Status
      if(a.Kind==='search') batch.icon=workIcons.search
      continue
    }
    const icon=thinking ? workIcons.thinking : workIcons[a.Kind as keyof typeof workIcons]
    const tree=lookup || command
    const group={key:a.ID,steps:[a],icon,tree,status:a.Status,expandable:tree || !!a.Detail || !!a.Files?.length}
    groups.push(group)
    if(tree) batch=group
  }
  return groups
}

// 每个已转义的 Markdown 块对应一个根节点，增量到达时保留未变化的代码块和交互状态。
const StreamBody = defineComponent({
  props: { blocks: { type: Array as PropType<string[]>, required: true } },
  setup(props) {
    return () => h('div', {class:'mdBody'}, props.blocks.map((html, index) => {
      const node = createStaticVNode(html, 1)
      node.key = index + ':' + html
      return node
    }))
  }
})

// 仅展开时生成差异高亮，单文件审批默认打开，收起后释放长补丁节点。
const FileDiff = defineComponent({
  props: { patch: String, expanded: Boolean },
  setup(props, { slots }) {
    const open = ref(!!props.expanded)
    return () => h('details', {
      open: open.value,
      onToggle: (event: Event) => { open.value = (event.currentTarget as HTMLDetailsElement).open }
    }, [
      slots.default?.(),
      open.value ? h('pre', { class:'activityDetail', innerHTML:highlightCode(props.patch || '无文本差异','diff') }) : null
    ])
  }
})

// 切换当前编辑操作下的全部文件差异。
function toggleFileDiffs(event:MouseEvent){
  const rows = (event.currentTarget as HTMLElement).parentElement!.querySelectorAll('details')
  const open = Array.from(rows).some(row => !row.open)
  rows.forEach(row => row.open = open)
}

// ACP 的网页搜索标题可能是 JSON 字符串加工具后缀，原文保留在提示中。
function workStepTitle(a:Activity) {
  if (a.Kind !== 'search') return a.Title
  const raw = a.Title === '搜索资料' && a.Detail ? a.Detail : a.Title
  const match = /^(".*") on Web$/.exec(raw)
  if (!match) return raw
  try { return JSON.parse(match[1]) || raw } catch { return raw }
}

// 搜索和读取从第一条开始显示次数，标题始终位于明细上方。
function workLabel(steps:Activity[]){
  if(steps[0].Files?.length) return steps[0].Detail || '已变更 '+steps[0].Files.length+' 个文件'
  if(steps[0].Kind==='command') {
    if(steps.every(a=>a.Status==='done')) return '已运行 '+steps.length+' 条命令'
    return steps.length===1?'执行命令':'执行命令 · '+steps.length+' 条'
  }
  if(steps[0].Kind!=='search' && steps[0].Kind!=='read') return steps[0].Title
  const searches=steps.filter(a=>a.Kind==='search').length
  const reads=steps.length-searches
  const done=steps.every(a=>a.Status==='done')
  return [searches && (done?'已搜索 ':'搜索 ')+searches+' 次', reads && (done?'已读取 ':'读取 ')+reads+' 次'].filter(Boolean).join('，')
}

// 只显示工具类别，避免在计时栏重复命令、路径和执行参数。
const runningLabels: Partial<Record<Activity['Kind'], string>> = {
  command: '正在执行命令', read: '正在读取文件', image: '正在查看图片',
  edit: '正在修改文件', search: '正在搜索', tool: '正在调用工具',
}

// 消息渲染、执行过程和审批表单在每个对话内独立维护。
function createChatView(state:PanelState,chat:ReturnType<typeof createChat>){
  // 审批和交互提问都属于当前工作段。
  function isInteraction(m: Message) {
    return !m.User && (m.Label === '权限审批' || m.Label === '交互提问')
  }
  // 分页后仍用原始消息序号匹配引导和活动。
  function splitTimeline(end:number, items?:Activity[], visible?:Set<number>) {
    const session = state.active.value
    const messages = session?.Messages || []
    const offset=Math.max(0,(session?.HistoryCount||0)-messages.length)
    const before = new Map<number, Activity[]>()
    const cuts: number[] = []
    for (let i = end - 1; i >= offset; i--) {
      const m = messages[i-offset]
      if (isInteraction(m)) continue
      if (!isSteer(m)) break
      if (visible && !visible.has(i)) continue
      cuts.push(i)
      before.set(i, [])
    }
    cuts.reverse()
    const live:Activity[] = []
    for (const item of items || []) {
      const index = cuts.find(i => item.StartedAt && item.StartedAt <= (messages[i-offset].At || 0))
      if (index === undefined) live.push(item)
      else before.get(index)!.push(item)
    }
    const last = messages[cuts[cuts.length - 1]-offset]
    return { before, live, started: last?.At || session?.Started, continued: !!last }
  }
  const timeline = computed(() => {
    const session = state.active.value
    // 回执前隐藏上轮的计时与执行过程。
    if (state.outgoing.value) return { before: new Map<number, Activity[]>(), live: [] as Activity[], started: 0, continued: false }
    return splitTimeline(session?.HistoryCount || session?.Messages?.length || 0, session?.Activities)
  })
  // 流式进展直接填入原位置，完成后由同一条活动的完整说明接替。
  const liveNote = computed(() => timeline.value.live.find(a => a.Kind === 'commentary' && a.Status === 'running'))
  const liveGroups = computed(() => workGroups(timeline.value.live.filter(a =>
    !(a.Kind === 'stage' && a.Title === '模型推理处理' && a.Status === 'running'))
    .map(a => a === liveNote.value ? {...a, Detail: state.active.value?.Partial || ''} : a)))
  // 同一轮更新保留折叠状态，切换会话或开始新一轮时恢复展开。
  const liveExpanded = ref(true)
  // 整轮重新展开时只显示分组摘要。
  const hasLiveProcess = computed(() => liveGroups.value.length > 0 ||
    Array.from(timeline.value.before.values()).some(items => workGroups(items).length > 0))
  watch([state.current, () => state.active.value?.Started], () => {
    liveExpanded.value = true
  }, {flush:'sync'})
  // 等待用户时，标题与进度条使用同一个状态来源。
  const waitingStatus = computed(() => {
    const s = state.active.value
    if (s?.AwaitingInput || s?.Interaction?.Questions?.length) return '待回答'
    return s?.Status === '待确认' || s?.Approval || s?.Activities?.some(a => a.Status === 'waiting') ? '待确认' : ''
  })
  // 按真实活动切换阶段；工具可能跨越补充消息，不能只看最后一段时间线。
  const liveStatus = computed(() => {
    const s = state.active.value
    if (!s || !state.busy(s)) return ''
    if (state.outgoing.value) return '发送中'
    if (s.Progress === '正在停止') return s.Progress
    if (s.Finish) return s.Finish.Checking ? '正在检查文件改动…' : '正在整理结果'
    if (waitingStatus.value) return waitingStatus.value
    if (s.Status === '等待中') return '排队中'
    const activities = s.Activities || []
    for (let i = activities.length - 1; i >= 0; i--) {
      const a = activities[i]
      const label = runningLabels[a.Kind]
      if (a.Status === 'running' && label) return label
    }
    if (s.Partial) return liveNote.value ? '正在更新进展' : '正在生成回复'
    if (activities.some(a => a.Title === '模型推理处理' && a.Status === 'running')) return '正在推理'
    const progress = s.Progress?.replace(s.Lead + ' · ', '')
    if (progress === '正在启动' && !chat.controls.showLiveHead.value) return '正在启动 ' + s.Lead
    if (progress === '汇总') return '正在汇总结果'
    if (progress && progress !== '回答' && progress !== '正在工作中') return progress
    return s.Started ? '等待模型响应' : '正在准备'
  })
  // 执行中展示流光推进轨道，待确认或待回答时暂停，其余状态恢复静态线。
  const liveTrack = computed<'running' | 'waiting' | ''>(() => {
    const s = state.active.value
    if (!s || !state.busy(s) || s.Progress === '正在停止') return ''
    if (!state.outgoing.value && !s.Finish && waitingStatus.value) return 'waiting'
    if (s.Status === '等待中') return ''
    return 'running'
  })
  const now = ref(Date.now())
  // 侧栏和回复标题共用分秒格式，短回复保留十分之一秒。
  function replyDuration(millis:number, live=false) {
    if (!live && millis < 10000) return millis < 100 ? '<0.1s' : (millis/1000).toFixed(1)+'s'
    const seconds = Math.max(0, Math.floor(millis / 1000))
    const parts = [Math.floor(seconds / 60) % 60, seconds % 60]
    if (seconds >= 3600) parts.unshift(Math.floor(seconds / 3600))
    return parts.map(n => String(n).padStart(2, '0')).join(':')
  }
  // 完成后使用自然时长，进行中仍用固定宽度的时钟。
  function elapsedLabel(millis:number) {
    if (millis < 10000) return replyDuration(millis).replace('s',' 秒')
    const total=Math.floor(millis/1000)
    const hours=Math.floor(total/3600), minutes=Math.floor(total/60)%60
    return [hours && hours+' 小时', minutes && minutes+' 分', total%60 && total%60+' 秒'].filter(Boolean).join(' ')
  }
  // 引导截断上一段计时，审批记录不改变分段，切换与子线程同步标记不计耗时。普通回复沿用后端耗时。
  function segmentTime(m: Message, i: number) {
    if (m.Role === 'switch' || m.Role === 'subtask-sync' || (m.User && !isSteer(m))) return ''
    const messages = state.active.value?.Messages || []
    i-=Math.max(0,(state.active.value?.HistoryCount||0)-messages.length)
    let prev = messages[--i]
    while (prev && isInteraction(prev)) prev = messages[--i]
    const continued = isSteer(prev)
    let millis = m.Millis || 0
    if ((m.User || continued) && m.At && prev?.User && prev.At && m.At >= prev.At) {
      millis = m.At - prev.At
    } else if (m.User || millis <= 0) return ''
    return (continued ? '继续工作了 ' : '工作了 ') + elapsedLabel(millis)
  }
  // 引导后只展示最后一段，普通回答直接使用模型结束时的耗时。
  const finishedTime = computed(() => {
    const f = state.active.value?.Finish
    if (!f) return ''
    const {continued, started} = timeline.value
    return elapsedLabel(continued && started ? Math.max(0,f.At-started) : f.Millis)
  })
  // 仅计时组件订阅时钟，避免每秒重绘整段对话。
  function RunTime({started}: {started:number}) {
    return replyDuration(now.value - started, true)
  }
  if (typeof document !== 'undefined') {
    const running = computed(() => state.saved.value.some(s => s.Status === '进行中' && s.Started && !s.Finish))
    let timer: number | undefined
    // 多个会话共用一个时钟，隐藏窗口或任务结束时停止。
    function syncClock() {
      window.clearInterval(timer)
      if (!document.hidden && running.value) {
        now.value = Date.now()
        timer = window.setInterval(() => { now.value = Date.now() }, 1000)
      }
    }
    watch(running, syncClock, {immediate:true})
    document.addEventListener('visibilitychange', syncClock)
    onScopeDispose(() => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', syncClock)
    })
  }
  // 回答只保存在当前请求中，切换问题或会话时清除。
  const replies=ref<string[]>([])
  const checkedReplies=ref<string[][]>([])
  const questions=computed(()=>state.active.value?.Interaction?.Questions||[])
  const fileApproval=computed(()=>state.active.value?.Interaction?.FileChange)
  // 按题目合并多选与补充说明，不把回答留在草稿或历史记录里。
  const replyValues=computed(()=>questions.value.map((q,i)=>q.Multi
    ? [...(checkedReplies.value[i] || []), replies.value[i]?.trim()].filter(Boolean).join('、')
    : replies.value[i] || ''))
  const complete=computed(()=>replyValues.value.length>0 && replyValues.value.every(value=>value.trim()))
  watch([state.current, () => state.active.value?.ApprovalID], () => {
    replies.value = []
    checkedReplies.value = questions.value.map(()=>[])
  }, {flush:'sync', immediate:true})
  // 按请求编号提交，重复或过期的提交由后台拦截。
  async function answerQuestions(){
    const s=state.active.value
    if(!s || !complete.value || !s.ApprovalID)return
    try{await window.workbenchCommand({Action:'answer',ID:s.ID,ApprovalID:s.ApprovalID,Answers:replyValues.value})}
    catch(err){state.notice.value=String(err)}
  }
  const expandedPrompts = ref(new Set<number>())
  const expandedProcesses = ref(new Set<number>())
  watch(state.current, () => expandedProcesses.value.clear(), {flush:'sync'})
  // 完成后默认收起，按回复独立展开整轮过程，正文始终可见。
  function toggleProcess(i:number) {
    if (!expandedProcesses.value.delete(i)) expandedProcesses.value.add(i)
  }
  watch(state.current, () => expandedPrompts.value.clear(), {flush:'sync'})
  // 按消息独立切换正文，保留原文供复制和重发。
  function togglePrompt(i:number) {
    if (!expandedPrompts.value.delete(i)) expandedPrompts.value.add(i)
  }
  // 最多预览 300 个字符或 8 行，按码点遍历避免截断代理对。
  function promptPreview(body = '') {
    let end = 0, count = 0, lines = 1
    for (const char of body) {
      if (count++ === 300 || (char === '\n' && ++lines > 8)) return body.slice(0,end).trimEnd() + '…'
      end += char.length
    }
  }
  // 历史回复沿用实时顺序，分页或搜索隐藏引导时保留回复中的说明。
  const replyRows = computed(() => {
    const rows = chat.historyRows.value
    const visible = new Set(rows.map(row => row.i))
    const before = new Map<number, Activity[]>()
    const replies = rows.map(row => {
      const segment = row.m.Activities?.length ? splitTimeline(row.i, row.m.Activities, visible) : undefined
      const groups = workGroups(segment?.live)
      let hasProcess = groups.length > 0
      segment?.before.forEach((items, i) => {
        if (workGroups(items).length) hasProcess = true
        if (expandedProcesses.value.has(row.i)) before.set(i, items)
      })
      return {
        ...row, time:segmentTime(row.m, row.i), groups, hasProcess,
        preview:row.m.User ? promptPreview(row.m.Body) : undefined,
        files:row.m.User ? row.m.Label?.match(/ · 附件 (.+)$/)?.[1].replace(/ · Fast 请求$/, '') : undefined
      }
    })
    return replies.map(row => ({...row, prior:before.get(row.i) || (liveExpanded.value ? timeline.value.before.get(row.i) : undefined)}))
  })
  return {
    replyRows, isSteer, expandedPrompts, togglePrompt, expandedProcesses, toggleProcess, workGroups, workLabel, workStepTitle, workIcons, timeline, liveGroups, liveNote, hasLiveProcess, liveExpanded, liveStatus, liveTrack, RunTime, replies, checkedReplies, questions, complete, answerQuestions,
    renderMarkdown, StreamBody, FileDiff, toggleFileDiffs, fileApproval, stripAnsiText, agentBadge, agentMeta, agentIconSvg, formatModelName,
    formatEffortLabel, formatEffortShort, formatDuration, replyDuration, finishedTime,
  }
}

// 组合工作台状态与操作。
function setup() {
  const state = createState()
  const actions: ChatActions = {
    visible: id => chat.visible(id),
    select: s => chat.select(s),
    create: id => chat.create(id),
    newSession: id => chat.newSession(id),
    canCompact: s => chat.canCompact(s),
    compact: s => chat.compact(s),
    closeDraft: s => chat.closeDraft(s),
    forkAt: i => chat.forkAt(i),
    togglePalette: () => chat.togglePalette(),
    openGit: () => void git.openChanges(git.gitEntry.value.mode),
    openCheckpoint: async s => {
      if (state.current.value !== s.ID) await chat.select(s)
      if (state.current.value === s.ID && state.active.value?.Project === s.Project)
        await git.openChanges('checkpoint')
    },
    openSecrets: () => chat.openSecrets(),
    findMessages: () => chat.controls.toggleFind(true),
    rememberPreference: (id,text) => void workflow.capture(id,text),
    resetSession: () => chat.resetSession(),
    relink: id => { state.targetProject.value = id; chat.relink() },
  }
  const api = createApi(state)
  const settings = createSettings(state, api)
  const git = createGit(state, api, settings)
  const usage = createUsage(state, api, settings)
  const services = createServices(state, api, usage, actions, settings)
  // 复制右键命中的提交，避免刷新列表后取到其他行。
  function openGitCommitMenu(e: MouseEvent, { ID, Short, Subject }: GitHistoryCommit) {
    git.gitMenu.value = ''
    const items: ContextMenuItem[] = [
      { label: '复制完整哈希', run: () => api.copyPlainText(ID, '已复制完整哈希') },
      { label: '复制短哈希', run: () => api.copyPlainText(Short, '已复制短哈希') },
    ]
    if (Subject) items.push({ label: '复制提交标题', run: () => api.copyPlainText(Subject, '已复制提交标题') })
    services.showContextMenu(e.clientX, e.clientY, items, Short)
  }
  // 在右键位置显示对应文件的操作菜单。
  function openGitFileMenu(e:MouseEvent,path:string){
    const r=git.review.value
    if(!r || r.Busy || git.waiting.value)return
    const file=r.Files?.find(f=>f.Path===path)
    const conflict=file?.Kind==='U'||git.gitQuickStatus.value?.Conflicts?.includes(path)
    const local=!state.active.value?.Detached
    const items:ContextMenuItem[]=[]
    git.gitMenu.value=''
    if(path!==r.Path)items.push({label:'查看差异',run:()=>git.openChanges(r.Mode,path,'review','',true)})
    if(local && file?.Kind!=='D')items.push({label:'在编辑器中打开',run:()=>services.openEditorFile(r.Project,path,0)})
    items.push({label:'复制相对路径',run:()=>api.copyPlainText(path)})
    if(['work','index'].includes(r.Mode) && r.Git && !git.gitRemoteBusy.value){
      items.push({divider:true})
      if(conflict && local)items.push({label:'解决冲突…',run:()=>git.openMerge(path)})
      else if(!conflict){
        items.push({label:r.Mode==='index'?'取消暂存':'暂存文件',run:()=>git.stageFromMenu(path)})
        if(local && r.Mode==='work' && file && ['M','D'].includes(file.Kind))
          items.push({divider:true},{label:'丢弃修改…',danger:true,run:()=>git.runGitRemoteOp('discardFile',path)})
      }
    }
    services.showContextMenu(e.clientX,e.clientY,items,path)
  }
  // 切换预览时关闭旧菜单。
  watch(()=>[git.review.value?.Session,git.review.value?.Mode,git.review.value?.Path] as const,([session,mode,path],[oldSession,oldMode,oldPath])=>{
    if(session!==oldSession||mode!==oldMode||path!==oldPath)services.ctxMenu.value.open=false
  },{flush:'sync'})
  const ready = settings.initSettings(services)
  const chat = createChat(state, api, git, usage, services, settings, ready, () => desk.open('quote'))
  const desk = createDesk(state,api,chat,services)
  const workflow = createWorkflow(state,api,chat,settings,services)
  const automation = createAutomation(state,api,chat,settings,services)
  const remoteControl = remoteSettings(state,api,services)
  async function openRemoteFromSettings() {
    await settings.requestCloseSettings()
    if (!settings.globalSettingsOpen.value) remoteControl.openRemote()
  }
  chat.setPreferenceRecorder(workflow.capture)
  const hub = createAgentHub(state, chat, usage, settings, api)
  chat.setAgentHubCloser(() => { void hub.closeHub() })
  // 任意全屏弹层、模态确认框、菜单或图片灯箱打开时自动暂隐右侧原生 WebView2，避免原生子窗口穿透覆盖弹层。
  const browserObscured = computed(() =>
    !!desk.mode || !!desk.markup.src || workflow.visible || automation.visible || remoteControl.remoteVisible.value || confirmOpen.value || chat.secretOpen.value || services.filePreviewOpen.value || settings.globalSettingsOpen.value || usage.agentHubOpen.value ||
    chat.palette.value || usage.dashboard.value || !!git.review.value || services.settingsOpen.value ||
    !!chat.controls.lightbox.value || chat.treePicker.value || !!chat.treePreview.value || services.ctxMenu.value.open ||
    services.svcPickerOpen.value || services.filterMenuOpen.value,
  )
  const browser = createBrowser(state, api, {
    attach: chat.attach,
    framed: services.framed,
    frameAction: services.frameAction,
    obscured: browserObscured,
    taskMap: services.taskMap,
    projects: state.projects,
  })
  services.setBrowserOpener(url => { void browser.openBrowser(url) }, browser.openDemo)
  if (typeof window !== 'undefined') {
    window.receiveBrowserState = browser.receiveBrowserState
    window.receiveBrowserPicked = browser.receiveBrowserPicked
    window.receiveHostNotice = notice => {
      const message = String(notice?.message || '').trim()
      if (!message) return
      const title = String(notice?.title || '').trim() || '提示'
      const actionLabel = notice?.action === 'shortcuts' ? '前往设置' : ''
      void showNoticeDialog(title, message, actionLabel).then(go => {
        if (go && notice?.action === 'shortcuts') {
          void settings.openGlobalSettings('shortcuts')
        }
      })
    }
  }
  // 聚合各平台多账号额度、分平台刷新态与消耗节奏，供「用量中心 → 账号额度」展示。
  const quotaOverview = computed(() => usage.buildQuotaOverview({
    configs: chat.instances.configs,
    profiles: chat.instances.profiles,
    health: chat.instances.health,
    instanceReady: chat.instances.ready,
    agyCurrent: chat.agyCurrent.value,
    agyAccounts: chat.agyAccounts.value,
    agyChecking: chat.agyChecking.value,
    agyNeedsLogin: chat.agyNeedsLogin.value,
    agyError: state.agyError.value,
  }))
  // 刷新单个平台或指定 Codex 账号的官方额度，不阻塞其余平台。
  function refreshQuotaAccount(agent: string, profile = '') {
    if (agent === 'Codex') {
      if (profile && profile !== chat.instances.profiles[0]) {
        void chat.instances.probe(profile)
        return
      }
      void state.command('refreshUsage', 0, { Lead: 'Codex' })
      return
    }
    if (agent === 'Antigravity') {
      void state.command('refreshUsage', 0, { Lead: 'Antigravity' })
    }
  }
  // 一键刷新全部可查询额度的官方账号（默认通道流式更新 + 非默认 Codex 账号并发探测）。
  function refreshQuotaAll() {
    const defaultCodex = chat.instances.profiles[0]
    for (const p of chat.instances.configs) {
      if (p.Claude || p.Disabled || p.Name === defaultCodex) continue
      const h = chat.instances.health[p.Name]
      if (h?.AuthMode === 'apikey' || h?.AuthMode === 'custom' || h?.Authenticating || h?.Checking) continue
      void chat.instances.probe(p.Name)
    }
    void state.command('refreshUsage')
  }
  // 执行账号额度卡片中的快捷操作（重试刷新、切回该平台消耗概览、直达 Agent 管理）。
  function runQuotaAction(action: QuotaAction) {
    if (action.kind === 'refresh') {
      refreshQuotaAccount(action.agent || '', action.profile || '')
    } else if (action.kind === 'overview') {
      usage.provider.value = action.agent || ''
      usage.modelFilter.value = ''
      usage.usageTab.value = '概览'
    } else if (action.kind === 'hub') {
      usage.showUsage(false)
      hub.openHubAccount(action.agent || 'Codex', action.profile || '')
    }
  }
  // 进入额度页只补查缺失、过期或已跨过重置时间的账号。
  watch(() => usage.dashboard.value && usage.usageTab.value === '账号额度', open => {
    if (!open) return
    const defaultCodex = chat.instances.profiles[0]
    chat.refreshDueQuota()
    for (const p of chat.instances.configs) {
      if (!p.Claude && p.Name !== defaultCodex) chat.instances.refreshSecondaryQuota(p.Name)
    }
  })
  // 模板复用各模块已导出的状态，避免重复维护整套解构和返回清单。
  const { controls, ...chatBindings } = chat
  // 输入框可见时就近显示反馈，弹窗或其他页面使用居中浮层。
  const chatToast=computed(()=>!chat.controls.lightbox.value && state.active.value && state.draft.value && !state.active.value.Detached &&
    services.workspaceView.value==='chat' && !services.expanded.value && !services.filePreviewOpen.value &&
    !settings.globalSettingsOpen.value && !usage.agentHubOpen.value &&
    !chat.palette.value && !usage.dashboard.value && !git.review.value && !services.settingsOpen.value)
  if (typeof document !== 'undefined') {
    let disposeThumbs: (() => void) | undefined
    onMounted(() => {
      disposeThumbs = mountSegmentThumbs(document.getElementById('app') || document.body)
    })
    onScopeDispose(() => {
      disposeThumbs?.()
    })
  }
  const bindings = {
    ...state, ...services, ...settings, ...remoteControl, openRemoteFromSettings, ...usage, ...git, ...controls, ...chatBindings, ...browser,
    mountSelectLabel, revealModalTab, toast: api.toast, chatToast, showToast: api.showToast, copyPlainText: api.copyPlainText,
    openGitFileMenu, openGitCommitMenu, ...hub, standaloneChat, workflow, automation, desk, mark:desk.markup,
    quotaOverview, refreshQuotaAll, refreshQuotaAccount, runQuotaAction,
    ...createChatView(state,chat),
    groupedProjects: computed(() => services.groupProjects(chat.filteredProjects.value)),
    // 从审查页进入独立的只读工作树会话。
    createWorktreeSession(wt: Parameters<typeof git.createWorktreeSession>[0]) {
      git.createWorktreeSession(wt, (projectID, worktreeDir, branch) => chat.create(projectID, worktreeDir, branch))
    },
  }
  // 每个副屏使用与主屏相同的模板和命令处理，后台连接只由主工作台持有。
  const ChatPane: Component = defineComponent({
    props:{sessionId:{type:Number,required:true},displayMessages:Array as PropType<Message[]>},
    setup(props){
      const local=createState(state.channel,props.sessionId,()=>props.displayMessages)
      const {modelInfo,modelGroups,choices,effortOptions,contextMeter,composerUsage,lastCall,compactions,projectDefaultModel,projectDefaultEffort}=createUsage(local,api,settings,usage.snapshot)
      const paneUsage={...usage,modelInfo,modelGroups,choices,effortOptions,contextMeter,composerUsage,lastCall,compactions,projectDefaultModel,projectDefaultEffort}
      // 保险箱是窗口级原生对话框，先核对并选中发起授权的会话。
      const openPaneSecrets=(review:boolean,paste?:ClipboardEvent)=>{
        const session=local.active.value
        if(!session||session.ID!==props.sessionId)return
        chat.select(session)
        if(paste)chat.pasteImage(paste)
        else chat.openSecrets(review)
      }
      const pane=createChat(local,api,git,paneUsage,services,settings,ready,()=>tools.open('quote'),openPaneSecrets)
      const tools=createDesk(local,api,pane,services)
      if (local.active.value?.ParentID) {
        onMounted(() => nextTick(() => local.editor.value?.focus({preventScroll:true})))
      }
      const {controls,...actions}=pane
      const dismiss=(event:PointerEvent)=>{
        if(!(event.target as Element)?.closest('[data-pane="'+props.sessionId+'"]')){
          local.agentPopover.value=local.permissionPopoverOpen.value=controls.filePicker.value=false
        }
        else controls.dismissComposerMenus(event)
      }
      window.addEventListener?.('pointerdown',dismiss,true)
      onScopeDispose(()=>window.removeEventListener?.('pointerdown',dismiss,true))
      return {...bindings,...local,...paneUsage,...controls,...actions,...createChatView(local,pane),
        openMessageContextMenu:(e:MouseEvent,m?:Message,i?:number)=>services.openMessageContextMenu(e,m,i,{session:local.active.value,find:()=>controls.toggleFind(true),compact:()=>pane.compact(local.active.value!),canCompact:pane.canCompact}),
        desk:tools,mark:tools.markup,chatToast:false,dropSession:desk.dropSplit,ChatPane}
    },
    render:typeof renderPane==='function'?renderPane:undefined
  })
  return {...bindings,ChatPane,dropSession:desk.dropSplit}
}

createApp({ setup, render }).mount('#app')
void window.workbenchCommand({ Action: 'ready', ID: 0 })
