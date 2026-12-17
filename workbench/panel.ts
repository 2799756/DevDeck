import { standaloneChat } from './types'
import { defineComponent, h } from 'vue'
import { highlightCode } from './format'
import { createSettings } from './settings'
import { createChat } from './chat'
import { createServices } from './services'
import { createUsage } from './usage'
import { createGit } from './git'
import { createApi } from './api'
import { computed, nextTick, onScopeDispose, ref, watch } from 'vue'
import type { Activity, Status, OpenerInfo, Project, Model, Session, Draft, ChatActions, ContextMenuItem } from './types'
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
    sessions, drafts, current, filter, active,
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
    const group={key:a.ID,steps:[a],icon,expandable:command || (!!a.Detail && !a.Files?.length)}
    groups.push(group)
    if(compact || command) batch=group
  }
  return groups
}

// 仅展开时生成差异高亮，收起后释放长补丁对应的页面节点。
const FileDiff = defineComponent({
  props: { patch: String },
  setup(props, { slots }) {
    const open = ref(false)
    return () => h('details', {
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

// 在操作标题显示文件数或命令数。
function workLabel(steps:Activity[]){
  if(steps[0].Files?.length) return steps[0].Detail || '已变更 '+steps[0].Files.length+' 个文件'
  if(steps[0].Kind==='command') return steps.length===1?'执行命令':'执行命令 · '+steps.length+' 条'
  if(steps.length===1) return steps[0].Title
  const searches=steps.filter(a=>a.Kind==='search').length
  const reads=steps.length-searches
  return [searches && '搜索 '+searches+' 次', reads && '读取 '+reads+' 次'].filter(Boolean).join('，')
}

// 组合工作台状态与操作。
function setup() {
  const state = createState()
  // 仅拆分当前轮次的实时活动，按引导时间保留显示顺序。
  const timeline = computed(() => {
    const session = state.active.value
    const messages = session?.Messages || []
    const before = new Map<number, Activity[]>()
    const cuts: number[] = []
    for (let i = messages.length - 1; i >= 0; i--) {
      const m = messages[i]
      if (!m.User && m.Label === '权限审批') continue
      if (!m.User || m.Label !== '你 · 引导') break
      cuts.push(i)
      before.set(i, [])
    }
    cuts.reverse()
    const live:Activity[] = []
    for (const item of session?.Activities || []) {
      const index = cuts.find(i => item.StartedAt && item.StartedAt <= (messages[i].At || 0))
      if (index === undefined) live.push(item)
      else before.get(index)!.push(item)
    }
    return { before, live }
  })
  // 推理阶段只在标题显示，避免重复列入步骤。
  const liveGroups = computed(() => workGroups(timeline.value.live.filter(a =>
    !(a.Kind === 'stage' && a.Title === '模型推理处理' && a.Status === 'running'))))
  // 同一轮更新保留折叠状态，切换会话或开始新一轮时恢复展开。
  const liveExpanded = ref(true)
  watch([state.current, () => state.active.value?.Started], () => {
    liveExpanded.value = true
  }, {flush:'sync'})
  // 正文出现后隐藏常规进度，保留停止和确认提示。
  const liveStatus = computed(() => {
    const s = state.active.value
    if (!s || !state.busy(s)) return ''
    if (s.Progress === '正在停止') return s.Progress
    if (s.Status === '待确认' || s.Approval || timeline.value.live.some(a => a.Status === 'waiting')) return '待确认'
    if (s.Partial) return ''
    if (s.Status === '等待中') return '排队中'
    if (liveGroups.value.some(g => g.steps.some(a => a.Status === 'running'))) return '执行中'
    if (timeline.value.live.some(a => a.Title === '模型推理处理' && a.Status === 'running')) return '推理中'
    const progress = s.Progress?.replace(s.Lead + ' · ', '')
    if (progress === '正在启动' && !chat.controls.showLiveHead.value) return '正在启动 ' + s.Lead
    return progress === '回答' ? '正在工作中' : progress || '正在提交'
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
    newSession: id => chat.newSession(id),
    openContext: s => chat.openContext(s),
    closeDraft: s => chat.closeDraft(s),
    forkAt: i => chat.forkAt(i),
    togglePalette: () => chat.togglePalette(),
    openGit: () => void git.openChanges(git.gitEntry.value.mode),
    findMessages: () => chat.controls.toggleFind(true),
    resetSession: () => chat.resetSession(),
    relink: id => { state.targetProject.value = id; chat.relink() },
  }
  const api = createApi(state)
  const settings = createSettings(state, api)
  const git = createGit(state, api, settings)
  const usage = createUsage(state, api, settings)
  const services = createServices(state, api, usage, actions, settings)
  // 菜单始终绑定触发操作的文件。
  function openGitFileMenu(e:MouseEvent,path:string,button=false){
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
    if(r.Mode!=='round' && r.Git && !git.gitRemoteBusy.value){
      items.push({divider:true})
      if(conflict && local)items.push({label:'解决冲突…',run:()=>git.openMerge(path)})
      else if(!conflict){
        items.push({label:r.Mode==='index'?'取消暂存':'暂存文件',run:()=>git.stageFromMenu(path)})
        if(local && r.Mode==='work' && file && ['M','D'].includes(file.Kind))
          items.push({divider:true},{label:'丢弃修改…',danger:true,run:()=>git.runGitRemoteOp('discardFile',path)})
      }
    }
    const rect=button?(e.currentTarget as HTMLElement).getBoundingClientRect():null
    services.showContextMenu(rect?.left??e.clientX,rect?rect.bottom+4:e.clientY,items,path)
  }
  // 切换预览时关闭旧菜单。
  watch(()=>[git.review.value?.Session,git.review.value?.Mode,git.review.value?.Path] as const,([session,mode,path],[oldSession,oldMode,oldPath])=>{
    if(session!==oldSession||mode!==oldMode||path!==oldPath)services.ctxMenu.value.open=false
  },{flush:'sync'})
  const ready = settings.initSettings(services)
  const chat = createChat(state, api, git, usage, services, settings, ready)
  const expandedPrompts = ref(new Set<number>())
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
  // 只为已挂载的回复分组，过滤无可见步骤的空入口。
  const replyRows = computed(() => chat.historyRows.value.map(row => ({
    ...row, groups:workGroups(row.m.Activities),
    preview:row.m.User ? promptPreview(row.m.Body) : undefined,
    files:row.m.User ? row.m.Label?.match(/ · 附件 (.+)$/)?.[1].replace(/ · Fast 请求$/, '') : undefined
  })))
  const hubProvider=ref('Codex'), hubSearch=ref('')
  const hubTab=ref<'accounts'|'models'|'diagnostics'>('models')
  const addProvider=ref('')
  const accountFilter=ref('')
  // 统一索引只使用公开账号字段，保留供应商和会话绑定标识。
  const directory=computed(()=>{
    const i=chat.instances, api=chat.controls.relay
    const terms=hubSearch.value.trim().toLowerCase().split(/\s+/)
    const active=state.active.value
    const groups=i.agents.map(provider=>{
      const profiles=i.configs.filter(p=>!!p.Claude===(provider==='Claude Code'))
      const preferred=profiles.find(p=>!p.Disabled)
      const bound=provider==='Claude Code'?active?.ClaudeProfile:active?.Profile
      return {provider,label:provider,items:profiles.map(p=>({
        id:p.Name,name:p.Label||p.Name,model:p.Model||'跟随 CLI',disabled:p.Disabled,
        current:active?.Lead===provider && (bound||preferred?.Name)===p.Name,
        preferred:p===preferred,info:p.Disabled?'已禁用':i.health[p.Name]?.Login||(i.health[p.Name]?.Checking?'检测中…':'待检测'),
        quota:p.Disabled?'':i.health[p.Name]?.Quota||'',running:i.running[p.Name]||0
      }))}
    })
    for(const g of api.groups)groups.push({provider:'API',label:g.label,items:g.items.map(a=>({
      id:a.ID,name:a.Name,model:a.Model,disabled:false,current:active?.Lead==='API' && api.selected?.ID===a.ID,
      preferred:false,info:api.protocols[a.Protocol]+(a.Rotate?' · 密钥轮询':''),quota:'',running:state.saved.value.filter(s=>s.RelayID===a.ID && state.busy(s)).length
    }))})
    return groups.map(g=>({...g,items:g.items.filter(a=>{
      const text=[g.provider,g.label,a.name,a.id,a.model,a.info].join(' ').toLowerCase()
      if(!terms.every(t=>text.includes(t)))return false
      switch(accountFilter.value){
        case 'default':return a.preferred
        case 'running':return a.running>0
        case 'disabled':return a.disabled
        case 'login':return a.info==='未登录'
        default:return true
      }
    })})).filter(g=>g.items.length)
  })
  // 选定接入方式后复用原有目录校验和保存流程。
  function startAccount(method:string){
    const provider=addProvider.value
    addProvider.value=''
    chooseProvider(provider)
    if(provider==='API'){chat.controls.relay.edit();return}
    if(method==='template'){void chat.instances.dialog('import');return}
    chat.instances.editProfile(undefined,method==='login')
  }
  // 从总览进入对应供应商的独立编辑器。
  function editDirectoryAccount(provider:string,id:string){
    if(hubLocked.value)return
    chooseProvider(provider)
    if(provider==='API')chat.controls.relay.edit(chat.controls.relay.accounts.find(a=>a.ID===id))
    else chat.instances.editProfile(chat.instances.config(id))
  }
  const hubLocked=computed(()=>!!(chat.instances.form||chat.instances.preview||chat.instances.saving||chat.instances.dialogBusy||chat.controls.relay.form))
  // 切换提供商时同步实例类型，避免跨提供商沿用表单。
  function chooseProvider(name:string){
    if(hubLocked.value)return
    accountFilter.value=''
    hubSearch.value=''
    hubProvider.value=name
    chat.controls.relay.open=name==='API'
    chat.instances.claudeTab=name==='Claude Code'
    hubTab.value=chat.instances.ready && chat.instances.agents.includes(name)?'accounts':'models'
    chat.instances.expanded=''
    chat.instances.feedback=chat.instances.removing=chat.instances.exporting=''
  }
  // 导入模板可能由用户选择另一个提供商。
  watch(()=>chat.instances.claudeTab,claude=>{
    if(hubTab.value==='accounts' && chat.instances.preview)hubProvider.value=claude?'Claude Code':'Codex'
  })
  watch(usage.agentHubOpen,open=>{
    if(!open){hubSearch.value='';addProvider.value=''}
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
    openGitFileMenu, directory, accountFilter, addProvider, startAccount, editDirectoryAccount, hubProvider, hubTab, hubSearch, hubModels, hubLocked, chooseProvider, standaloneChat,
    replyRows, expandedPrompts, togglePrompt, workGroups, workLabel, timeline, liveGroups, liveExpanded, liveStatus, RunTime, replies, questions, complete, answerQuestions,
    renderMarkdown, FileDiff, toggleFileDiffs, stripAnsiText, agentBadge, agentMeta, agentIconSvg, formatModelName,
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
