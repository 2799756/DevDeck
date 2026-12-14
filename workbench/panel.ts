import { createApp, computed, nextTick, ref } from 'vue'

declare function render(): unknown
type Status = '进行中' | '待确认' | '已完成' | '失败' | '已归档'
type Project = { ID: string; Name: string }
type Model = { Model: string; SupportedReasoningEfforts: { ReasoningEffort: string }[] }
type Message = { Label: string; Body: string; User: boolean }
type Session = {
  ID: number; Project: string; Title: string; Status: Status
  Lead: string; Helper: string; Model: string; Effort: string; Write: boolean
  SendID: number; ApprovalID: string; Actual: string; Progress: string; Partial: string; Approval: string; Messages: Message[] | null
}
type Draft = { text: string; model: string; effort: string; write: boolean }
type Packet = {
  ProcessedSend: number; State: { Projects: Project[]; Select: string }; Selected: number; Chats: Session[]
  Models: Model[] | null; Notice: string; ModelError: string
}
declare global {
  interface Window {
    workbenchCommand(cmd: {Action:string; ID:number; Request?:object; ApprovalID?:string; SendID?:number}): Promise<void>
    receiveWorkspace(packet:Packet): void
  }
}

// 维护页面草稿，运行状态和历史记录以原生后台为准。
function setup() {
  const projects = ref<Project[]>([])
  const saved = ref<Session[]>([])
  const empty = ref<Session[]>([])
  const sessions = computed(() => [...empty.value, ...saved.value])
  const drafts = ref<Record<number,Draft>>({})
  const current = ref(0)
  const filter = ref<Status | '全部'>('全部')
  const statuses: Status[] = ['进行中', '待确认', '已完成', '失败', '已归档']
  const active = computed(() => sessions.value.find(s => s.ID === current.value))
  const project = computed(() => projects.value.find(p => p.ID === active.value?.Project))
  const draft = computed(() => drafts.value[current.value])
  const models = ref<Model[]>([])
  const efforts = computed(() => models.value.find(m => m.Model === draft.value?.model)?.SupportedReasoningEfforts ?? [])
  const history = ref<HTMLElement>()
  const editor = ref<HTMLTextAreaElement>()
  const notice = ref('')
  const modelError = ref('')
  const pending = ref(new Map<number, {seq:number; text:string}>())
  const deleting = ref(0)
  const agents = ['Codex', 'Claude Code']
  let serial = Date.now()
  let first = true

  // 仅展示当前项目与状态下的会话。
  function visible(id: string) {
    return sessions.value.filter(s => s.Project === id &&
      (filter.value === '全部' ? s.Status !== '已归档' : s.Status === filter.value))
  }

  // 归档、运行和审批期间禁止重复提交。
  function busy(s: Session) {
    return s.Status === '进行中' || s.Status === '待确认' || pending.value.has(s.ID)
  }

  // 向原生后台提交单个操作。
  async function command(Action:string, ID=current.value, Request?:object, ApprovalID?:string, SendID?:number) {
    try { await window.workbenchCommand({Action, ID, Request, ApprovalID, SendID}) }
    catch (err) {
      if (SendID && pending.value.get(ID)?.seq === SendID) pending.value.delete(ID)
      notice.value = String(err)
    }
  }

  // 仅在用户跟随最新消息时滚动。
  function scroll() {
    nextTick(() => { if (history.value) history.value.scrollTop = history.value.scrollHeight })
  }

  // 切换会话时按需获取正文，保留各自的编辑内容。
  function select(s:Session) {
    deleting.value = 0
    current.value = s.ID
    drafts.value[s.ID] ??= {text:'', model:s.Model, effort:s.Effort, write:s.Write}
    void command('select',s.ID)
    scroll()
  }

  // 重新匹配侧边栏筛选条件。
  function reconcile() {
    const list = projects.value.flatMap(p => visible(p.ID))
    if (!list.some(s => s.ID === current.value)) {
      if (list.length) select(list[0])
      else current.value = 0
    }
  }

  // 同一项目可同时创建多个独立草稿。
  function create(id:string) {
    filter.value = '全部'
    const s:Session = {ID:++serial, Project:id, Title:'新会话', Status:'已完成', Lead:agents[0],
      SendID:0, ApprovalID:'', Helper:'', Model:'', Effort:'', Actual:'', Progress:'', Approval:'', Partial:'', Write:false, Messages:[]}
    empty.value.unshift(s)
    select(s)
    nextTick(() => editor.value?.focus())
  }

  // 恢复后台任务和历史，避免其他会话的流式消息抢走焦点。
  window.receiveWorkspace = ({State, Chats, Selected, Models, Notice, ModelError, ProcessedSend}) => {
    const el = history.value
    const follow = !el || el.scrollHeight - el.scrollTop - el.clientHeight < 60
    projects.value = State.Projects
    models.value = Models ?? []
    notice.value = Notice
    modelError.value = ModelError
    const ids = new Set(State.Projects.map(p => p.ID))
    saved.value = Chats
    empty.value = empty.value.filter(s => ids.has(s.Project) && !Chats.some(c => c.ID === s.ID))
    // 管道按序处理请求，合并快照后仍可分别确认多个会话的发送结果。
    for (const [id, request] of pending.value) {
      if (!ProcessedSend || ProcessedSend < request.seq) continue
      const sent = Chats.find(c => c.ID === id && c.SendID === request.seq)
      if (sent && sent.Status !== '失败' && drafts.value[id]?.text === request.text) drafts.value[id].text = ''
      pending.value.delete(id)
    }
    if (first || ids.has(State.Select)) {
      first = false
      filter.value = '全部'
      const last = Chats.find(s => s.ID === Selected && s.Status !== '已归档')
      const id = ids.has(State.Select) ? State.Select : last?.Project ?? State.Projects[0]?.ID
      if (!id) { current.value = 0; return }
      const target = last?.Project === id ? last : visible(id)[0]
      if (target) select(target)
      else create(id)
    } else if (active.value && filter.value !== '全部' && active.value.Status !== filter.value) {
      reconcile()
    } else if (!active.value || (active.value.Status === '已归档' && filter.value === '全部')) reconcile()
    if (follow || active.value?.Approval) scroll()
  }

  // 切换主 Agent 时清空不适用的执行配置。
  function resetAgent(s:Session) {
    s.Helper = ''
    draft.value.model = ''
    draft.value.effort = ''
    draft.value.write = false
  }

  // 仅提交当前输入，线程恢复和上下文拼接由后台处理。
  function send(s:Session) {
    const d = draft.value
    if (!d.text.trim() || busy(s) || s.Status === '已归档') return
    filter.value = '全部'
    const seq = ++serial
    pending.value.set(s.ID,{seq, text:d.text})
    void command('send',s.ID,{Project:s.Project, Lead:s.Lead, Helper:s.Helper, Prompt:d.text.trim(),
      Model:d.model, Effort:d.effort, Write:d.write && !s.Helper && s.Lead === 'Codex'}, undefined, seq)
    scroll()
  }

  // 中文输入法选词期间不触发发送。
  function keydown(e:KeyboardEvent) {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && active.value) {
      e.preventDefault()
      send(active.value)
    }
  }

  return {deleting, projects, saved, current, active, project, filter, statuses, draft, models, efforts, agents,
    history, editor, notice, modelError, visible, busy, select, create, command, reconcile, resetAgent, send, keydown}
}

createApp({ setup, render }).mount('#app')
window.workbenchCommand({Action:'ready',ID:0})