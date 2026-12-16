import { standaloneChat } from './types'
import { createSettings } from './settings'
import { createChat } from './chat'
import { createServices } from './services'
import { createUsage } from './usage'
import { createGit } from './git'
import { createApi } from './api'
import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import type { Activity, Status, OpenerInfo, Project, Model, Session, Draft, ChatActions } from './types'
import { renderMarkdown, agentIconSvg, agentMeta, formatEffortLabel, formatEffortShort, formatModelName, stripAnsiText } from './format'
import { agentBadge, formatDuration } from './api'
import { createApp } from 'vue'
declare function render(): unknown

// 集中维护多个面板共用的响应式状态和命令通道。
function createState() {
  const isBrowser = typeof window !== 'undefined' && typeof document !== 'undefined' && typeof fetch === 'function'
  const mockHost = typeof window.workbenchCommand === 'function'

  const connectionState = ref<'loading' | 'online' | 'reconnecting' | 'unauthorized'>(isBrowser && !mockHost ? 'loading' : 'online')
  const darkTheme = ref(false)
  const sidebarOpen = ref(true)
  const pinned = ref(false)
  const hasFork = ref(false)
  const openers = ref<OpenerInfo[]>([])
  const agentPopover = ref(false)
  const projects = ref<Project[]>([])
  const saved = ref<Session[]>([])
  const empty = ref<Session[]>([])
  const sessions = computed(() => [...empty.value, ...saved.value])
  const drafts = ref<Record<number, Draft>>({})
  const current = ref(0)
  const filter = ref<Status | '全部' | '任务' | '草稿'>('全部')
  const statuses: Status[] = ['等待中', '已停止', '超时', '进行中', '待确认', '已完成', '失败', '已归档']
  const active = computed(() => sessions.value.find(s => s.ID === current.value))
  const project = computed(() => projects.value.find(p => p.ID === active.value?.Project))
  const draft = computed(() => drafts.value[current.value])
  const models = ref<Model[]>([])
  const efforts = computed(() => models.value.find(m => m.Model === draft.value?.model)?.SupportedReasoningEfforts ?? [])
  const history = ref<HTMLElement>()
  const editor = ref<HTMLTextAreaElement>()
  const notice = ref('')
  const modelError = ref('')
  const pending = ref(new Map<number, { seq: number; text: string; files?: Draft['files']; images?: string[] }>())
  const deleting = ref(0)
  const limit = ref(3)
  const targetProject = ref('')
  const query = ref('')
  const center=ref(false)
  const shortcuts=ref(true)
  const stars = ref<string[]>([])
  const agy = ref<string[]>([])
  const agyError = ref('')
  const contextOpen = ref(false)
  // 判断会话是否正在处理或等待回执。
  function busy(s: Session) {
    return s.Status === '等待中' || s.Status === '进行中' || s.Status === '待确认' || pending.value.has(s.ID)
  }

  // 统一发送命令，失败时解除发送锁。
  async function command(Action: string, ID = current.value, Request?: object, ApprovalID?: string, SendID?: number) {
    try {
      await window.workbenchCommand({ Action, ID, Request, ApprovalID, SendID })
    } catch (err) {
      if (SendID && pending.value.get(ID)?.seq === SendID) {
        pending.value.delete(ID)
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
    isBrowser, mockHost, connectionState, darkTheme, sidebarOpen, pinned,
    hasFork, openers, agentPopover, projects, saved, empty,
    sessions, drafts, current, filter, statuses, active,
    project, draft, models, efforts, history, editor,
    notice, modelError, pending, deleting, limit, targetProject,
    query, center, shortcuts, stars,
    agy, agyError, contextOpen, busy, command, scroll, scrollLocked, atBottom,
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

// 连续命令折叠为一组，已完成的读取和搜索单独合并。
function workGroups(items?:Activity[]){
  const groups:{key:string,note?:string,steps:Activity[],icon?:string,expandable?:boolean}[]=[]
  let batch:typeof groups[number] | undefined
  for(const a of items||[]){
    const compact=a.Status==='done' && (a.Kind==='read'||a.Kind==='search')
    const thinking=a.Kind==='stage' && a.Title==='模型推理处理'
    if(a.Kind==='reply'||(thinking && (!a.Status || a.Status==='done')))continue
    const command=a.Kind==='command'
    if(!compact && !command || command !== (batch?.steps[0].Kind==='command')) batch=undefined
    if(a.Kind==='commentary'&&a.Detail){
      groups.push({key:a.ID,note:a.Detail,steps:[]})
      continue
    }
    if(batch){
      batch.steps.push(a)
      batch.expandable=true
      if(a.Kind==='search') batch.icon=workIcons.search
      continue
    }
    const icon=thinking ? workIcons.thinking : workIcons[a.Kind as keyof typeof workIcons]
    const group={key:a.ID,steps:[a],icon,expandable:command || !!a.Detail}
    groups.push(group)
    if(compact || command) batch=group
  }
  return groups
}

// 汇总可见操作，过程说明不计入步数。
function workProcess(groups: ReturnType<typeof workGroups>, live = false) {
  let count = 0, failed = 0, waiting = false
  for (const group of groups) {
    count += group.steps.length
    for (const step of group.steps) {
      if (step.Status === 'failed') failed++
      if (step.Status === 'waiting') waiting = true
    }
  }
  return { groups, live, count, failed, waiting }
}

// 命令标题仅显示次数，具体命令在展开后展示。
function workLabel(steps:Activity[]){
  if(steps[0].Kind==='command') return steps.length===1?'执行命令':'执行命令 · '+steps.length+' 条'
  if(steps.length===1) return steps[0].Title
  const searches=steps.filter(a=>a.Kind==='search').length
  const reads=steps.length-searches
  return [searches && '搜索 '+searches+' 次', reads && '读取 '+reads+' 次'].filter(Boolean).join('，')
}

// 组合工作台状态与操作。
function setup() {
  const logOptions=ref(false)
  const state = createState()
  // 按引导时间划分活动，保留原始消息下标和活动状态，历史与实时视图共用。
  const timeline = computed(() => {
    const session = state.active.value
    const messages = session?.Messages || []
    const before = new Map<number, Activity[]>()
    const after = new Map<number, Activity[]>()
    const cuts: number[] = []
    // 已开始的操作留在引导之前，后续状态更新不改变位置。
    function split(items: Activity[] = []) {
      if (!cuts.length) return items
      const rest: Activity[] = []
      for (const item of items) {
        const index = cuts.find(i => item.StartedAt && item.StartedAt <= (messages[i].At || 0))
        if (index === undefined) rest.push(item)
        else before.get(index)!.push(item)
      }
      cuts.length = 0
      return rest
    }
    messages.forEach((m, i) => {
      if (m.User && m.Label === '你 · 引导') {
        cuts.push(i)
        before.set(i, [])
      } else if (m.User) cuts.length = 0
      else if (m.Label !== '权限审批') after.set(i, split(m.Activities))
    })
    // 仅尚未归入历史回复的引导片段跟随当前轮次展开。
    const liveBefore = new Set(cuts)
    return { before, after, liveBefore, live: split(session?.Activities) }
  })
  const liveGroups = computed(() => workGroups(timeline.value.live))
  const liveStep = computed(() => liveGroups.value.some(g => g.steps.some(a => a.Status === 'running' || a.Status === 'waiting')))
  const now = ref(Date.now())
  // 侧栏和回复标题共用分秒格式，短回复保留十分之一秒。
  function replyDuration(millis:number, live=false) {
    if (!live && millis < 10000) return millis < 100 ? '<0.1s' : (millis/1000).toFixed(1)+'s'
    const seconds = Math.max(0, Math.floor(millis / 1000))
    const parts = [Math.floor(seconds / 60) % 60, seconds % 60]
    if (seconds >= 3600) parts.unshift(Math.floor(seconds / 3600))
    return parts.map(n => String(n).padStart(2, '0')).join(':')
  }
  // 仅计时组件订阅时钟，避免每秒重绘整段对话。
  function RunTime({started}: {started:number}) {
    return replyDuration(now.value - started, true)
  }
  if (typeof document !== 'undefined') {
    const running = computed(() => state.saved.value.some(s => s.Status === '进行中' && s.Started))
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
  const questions=computed(()=>state.active.value?.Interaction?.Questions||[])
  const complete=computed(()=>questions.value.length>0 && questions.value.every((_,i)=>replies.value[i]?.trim()))
  watch([state.current, () => state.active.value?.ApprovalID], () => { replies.value = [] }, {flush:'sync'})
  // 按请求编号提交，重复或过期的提交由后台拦截。
  async function answerQuestions(){
    const s=state.active.value
    if(!s || !complete.value || !s.ApprovalID)return
    try{await window.workbenchCommand({Action:'answer',ID:s.ID,ApprovalID:s.ApprovalID,Answers:[...replies.value]})}
    catch(err){state.notice.value=String(err)}
  }
  const actions: ChatActions = {
    visible: id => chat.visible(id),
    select: s => chat.select(s),
    create: id => chat.create(id),
    openContext: s => chat.openContext(s),
    closeDraft: s => chat.closeDraft(s),
    forkAt: i => chat.forkAt(i),
    togglePalette: () => chat.togglePalette(),
    openGit: () => void git.openChanges(git.gitEntry.value.mode),
    findMessages: () => chat.controls.toggleFind(true),
    listBackups: () => void chat.listBackups(),
    resetSession: () => chat.resetSession(),
    relink: id => { state.targetProject.value = id; chat.relink() },
  }
  const api = createApi(state)
  const settings = createSettings(state, api)
  const git = createGit(state, api, settings)
  const usage = createUsage(state, api, settings)
  const services = createServices(state, api, usage, actions, settings)
  const ready = settings.initSettings(services)
  const chat = createChat(state, api, git, usage, services, settings, ready)
  const hubProvider=ref('Codex'), hubSearch=ref('')
  const hubLocked=computed(()=>!!(chat.instances.form||chat.instances.preview||chat.instances.saving||chat.instances.dialogBusy||chat.controls.relay.form))
  // 切换提供商时同步实例类型，避免跨提供商沿用表单。
  function chooseProvider(name:string){
    if(hubLocked.value)return
    hubSearch.value=''
    hubProvider.value=name
    chat.controls.relay.open=name==='API'
    chat.instances.claudeTab=name==='Claude Code'
    chat.instances.open=chat.instances.ready && chat.instances.agents.includes(name)
    chat.instances.feedback=chat.instances.removing=chat.instances.exporting=''
  }
  // 导入模板可能由用户选择另一个提供商。
  watch(()=>chat.instances.claudeTab,claude=>{
    if(chat.instances.open)hubProvider.value=claude?'Claude Code':'Codex'
  })
  watch(usage.agentHubOpen,open=>{
    if(!open)hubSearch.value=''
    else if(!hubLocked.value)chooseProvider(state.active.value?.Lead||'Codex')
  },{flush:'sync'})
  // 模型名称和服务端标识均可搜索。
  const hubModels=computed(()=>usage.agentHubCards.value.find(c=>c.name===hubProvider.value)?.models.filter(m=>
    (m.id+' '+m.label).toLowerCase().includes(hubSearch.value.trim().toLowerCase()))||[])
  // 模板复用各模块已导出的状态，避免重复维护整套解构和返回清单。
  const { controls, taskCenter, ...chatBindings } = chat
  // 输入框可见时就近显示反馈，弹窗或其他页面使用居中浮层。
  const chatToast=computed(()=>state.active.value && state.draft.value && !state.active.value.Detached &&
    !services.servicesOpen.value && !services.expanded.value && !services.filePreviewOpen.value &&
    !settings.globalSettingsOpen.value && !usage.agentHubOpen.value && !state.center.value &&
    !chat.palette.value && !usage.dashboard.value && !git.review.value && !services.settingsOpen.value && !state.contextOpen.value)
  return {
    ...state, ...services, ...settings, ...usage, ...git, ...controls, ...taskCenter, ...chatBindings,
    toast: api.toast, chatToast, showToast: api.showToast, copyPlainText: api.copyPlainText,
    hubProvider, hubSearch, hubModels, hubLocked, chooseProvider, logOptions, standaloneChat,
    workGroups, workProcess, workLabel, timeline, liveGroups, liveStep, RunTime, replies, questions, complete, answerQuestions,
    renderMarkdown, stripAnsiText, agentBadge, agentMeta, agentIconSvg, formatModelName,
    formatEffortLabel, formatEffortShort, formatDuration, replyDuration,
    groupedProjects: computed(() => services.groupProjects(chat.filteredProjects.value)),
    // 从审查页进入独立的只读工作树会话。
    createWorktreeSession(wt: Parameters<typeof git.createWorktreeSession>[0]) {
      git.createWorktreeSession(wt, (projectID, worktreeDir, branch) => chat.create(projectID, worktreeDir, branch))
    },
  }
}

createApp({ setup, render }).mount('#app')
void window.workbenchCommand({ Action: 'ready', ID: 0 })
