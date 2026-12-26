import { computed, nextTick, ref, watch, type Ref } from 'vue'
import { confirmAction } from './confirm'
import type {
  DesktopExtra, DesktopProjectMeta, DesktopSnapshot, GitRemoteStatus,
  Project, ServiceAction, ServiceHealthStatus, ServiceOverviewExtras, ServiceTask,
} from './types'

const filters = [
  { key: 'all', label: '全部', title: '所有服务和脚本', empty: '没有匹配的命令' },
  { key: 'running', label: '运行中', title: '正在运行的服务和脚本', empty: '没有正在运行的任务' },
  { key: 'issue', label: '异常', title: '运行失败、端口冲突、健康异常或日志包含错误', empty: '没有发现异常' },
] as const
type ServiceFilter = typeof filters[number]['key']
type OverviewMode = 'cards' | 'table'
// 筛选器中空串表示全部，单个空格永远不会与去除首尾空白后的真实组名相同。
const ungroupedFilter = ' '

const progress: Record<string, string> = {
  start: '启动中', stop: '停止中', restart: '重启中', health: '检查中',
  favoriteService: '保存中', unfavoriteService: '保存中',
}

// 标星的构建和测试脚本不参与后端的批量启动。
function isFavoriteService(task: ServiceTask) {
  return task.Service && task.Favorite
}

// 规范化任务健康状态枚举，便于界面统一着色。
function normalizeHealth(raw?: string): ServiceHealthStatus {
  if (raw === 'healthy' || raw === 'unhealthy') return raw
  return 'unknown'
}

export type ServiceRowModel = {
  task: ServiceTask
  label: string
  phase: string
  busy: boolean
  running: boolean
  starting: boolean
  restarting: boolean
  failed: boolean
  favorite: boolean
  issue: boolean
  pending: boolean
  health: ServiceHealthStatus
  healthDetail: string
  statusTitle: string
  metaTitle: string
  errorCount: number
  lastErrorLine: string
  restartSeconds: number
  conflictTaskID: string
  conflictProjectID: string
  conflictLabel: string
  showCommand: boolean
}

export type ServiceCardModel = {
  project: Project
  group: string
  meta?: DesktopProjectMeta
  git?: GitRemoteStatus
  rows: ServiceRowModel[]
  serviceRows: ServiceRowModel[]
  scriptRows: ServiceRowModel[]
  running: number
  readyToStart: number
  issueCount: number
  failedCount: number
  cpu: number
  memory: number
  total: number
  pending: boolean
}

export type ServiceGroupModel = {
  key: string
  name: string
  cards: ServiceCardModel[]
  running: number
  readyToStart: number
  issueCount: number
  pending: boolean
}

export type ServiceFlatRow = {
  project: Project
  group: string
  meta?: DesktopProjectMeta
  git?: GitRemoteStatus
  row: ServiceRowModel
}

export function hasServiceIssue(task: ServiceTask) {
  const info = task.Info
  return !!task.HasError || (task.ErrorCount || 0) > 0 || info.status === 'failed' ||
    info.phase === 'failed' || !!info.portConflict || !!info.error || (info.pid > 0 && info.healthStatus === 'unhealthy')
}

function waitingRestart(task: ServiceTask) {
  return !task.Info.pid && (task.Info.phase === 'restarting' || (task.Info.restartAt || 0) > Date.now())
}

// 日志报错不等于进程退出，结合精细阶段、健康态和任务级挂起态生成单行模型。
function serviceRow(
  projectID: string,
  task: ServiceTask,
  taskProjectLookup: Map<string, { projectID: string; projectName: string; taskName: string }>,
  action?: ServiceAction,
  extras?: ServiceOverviewExtras,
): ServiceRowModel {
  const info = task.Info
  const running = info.pid > 0
  const phase = info.phase || ''
  const restartSeconds = info.restartAt && info.restartAt > Date.now()
    ? Math.max(1, Math.ceil((info.restartAt - Date.now()) / 1000))
    : 0
  const restarting = waitingRestart(task)
  const starting = running && phase === 'starting'
  const hasFailure = info.status === 'failed' || phase === 'failed' || !!info.portConflict || !!info.error
  const failed = !running && !restarting && hasFailure
  const health = normalizeHealth(info.healthStatus)
  const errorCount = task.ErrorCount || 0

  let state = ''
  if (running) state = starting ? '启动中' : '运行中'
  else if (restarting) state = restartSeconds ? `等待重启 (${restartSeconds}s)` : '等待重启'
  else if (failed) state = '失败'
  else if (info.status === 'stopped') state = task.Service ? '已停止' : '已结束'
  else state = task.Service ? '未启动' : '脚本'

  const taskOp = extras?.taskPendingOp.value['task:' + task.ID] || (action?.task === task.ID ? action.op : '')
  const busyText = taskOp ? progress[taskOp] : ''
  const pending = extras ? extras.isTaskPending(task.ID, projectID) : !!action
  const healthDetail = (info.healthDetail || '').trim()
  const readyHint = info.readySeconds && info.readySeconds > 0 ? `就绪 ${info.readySeconds}s` : ''
  const healthNote = healthDetail || (running && health === 'unhealthy' ? '健康异常' : '')
  const statusTitle = [busyText || state, healthNote, readyHint, !running && info.error ? info.error : ''].filter(Boolean).join(' · ')
  const metaTitle = running ? [`进程 PID ${info.pid}`, readyHint, healthDetail].filter(Boolean).join(' · ') : ''

  const conflictTaskID = info.conflictTaskID || ''
  const conflictOwner = conflictTaskID ? taskProjectLookup.get(conflictTaskID) : undefined
  let conflictLabel = ''
  if (info.portConflict && info.portConflict > 0) {
    const ownerDesc = conflictOwner
      ? `${conflictOwner.projectName} / ${conflictOwner.taskName}`
      : info.conflictName
        ? `${info.conflictName}${info.conflictPID ? ` (PID ${info.conflictPID})` : ''}`
        : info.conflictPID
          ? `PID ${info.conflictPID}`
          : ''
    conflictLabel = `端口 :${info.portConflict} 冲突${ownerDesc ? ' · ' + ownerDesc : ''}`
  }

  return {
    task,
    label: busyText || state,
    phase: running ? (starting ? 'starting' : 'running') : restarting ? 'restarting' : failed ? 'failed' : 'stopped',
    busy: !!busyText,
    running,
    starting,
    restarting,
    failed,
    favorite: isFavoriteService(task),
    issue: hasServiceIssue(task),
    pending,
    health,
    healthDetail,
    statusTitle,
    metaTitle,
    errorCount,
    lastErrorLine: info.lastErrorLine || (!running && info.error ? info.error : ''),
    restartSeconds,
    conflictTaskID,
    conflictProjectID: conflictOwner?.projectID || '',
    conflictLabel,
    showCommand: false,
  }
}

// 统一组织服务总览的筛选、分组、排序、双视图模型与拖拽重排。
export function createServiceOverview(
  projects: Ref<Project[]>,
  taskMap: Ref<DesktopSnapshot['Tasks']>,
  action: Ref<ServiceAction | undefined>,
  desktop: (op: string, project?: string, task?: string, line?: string, extra?: DesktopExtra) => unknown,
  extras?: ServiceOverviewExtras,
) {
  const serviceSearch = ref<HTMLInputElement>()
  const serviceFindOpen = ref(false)
  const serviceQuery = ref('')
  function findService(open = true) {
    serviceFindOpen.value = open
    if (!open) serviceQuery.value = ''
    else nextTick(() => {
      serviceSearch.value?.focus()
      serviceSearch.value?.select()
    })
  }
  const serviceFilter = ref<ServiceFilter>('all')
  const serviceGroup = ref('')
  const overviewMode = ref<OverviewMode>('cards')
  try {
    const saved = localStorage.getItem('orvix.overviewMode')
    if (saved === 'cards' || saved === 'table') overviewMode.value = saved
  } catch {}
  watch(overviewMode, mode => {
    try { localStorage.setItem('orvix.overviewMode', mode) } catch {}
  })

  const savedGroups = ref<Record<string, boolean>>(Object.create(null))
  const savedCards = ref<Record<string, boolean>>(Object.create(null))
  // 检索期间展开匹配项，退出后恢复原有折叠位置。
  const searchGroups = ref<Record<string, boolean>>(Object.create(null))
  const searchCards = ref<Record<string, boolean>>(Object.create(null))
  const collapsedGroups = computed(() => serviceQuery.value.trim() ? searchGroups.value : savedGroups.value)
  const collapsedCards = computed(() => serviceQuery.value.trim() ? searchCards.value : savedCards.value)
  watch(serviceQuery, () => {
    searchGroups.value = Object.create(null)
    searchCards.value = Object.create(null)
  }, {flush:'sync'})
  const draggingProjectID = ref('')
  const dragOverProjectID = ref('')

  // 仅在手动排序、未筛选状态且未输入搜索关键词时允许拖拽调整项目顺序。
  const canDragProjects = computed(() =>
    (extras?.projectSort.value ?? 'manual') === 'manual' &&
    serviceFilter.value === 'all' &&
    !serviceQuery.value.trim(),
  )

  // 解析项目当前所属分组标识，用于限制拖拽仅在同分组内生效。
  function projectGroupKey(projectID: string): string {
    const p = projects.value.find(item => item.ID === projectID)
    if (!p) return ''
    const metaMap = extras?.projectMeta.value || {}
    return (metaMap[projectID]?.Group ?? p.Group ?? '').trim()
  }

  const serviceOverview = computed(() => {
    const terms = serviceQuery.value.toLowerCase().trim().split(/\s+/).filter(Boolean)
    const filter = serviceFilter.value
    const groupFilter = serviceGroup.value
    const sortMode = extras?.projectSort.value ?? 'manual'
    const metaMap = extras?.projectMeta.value || {}
    const gitMap = extras?.projectGitStatuses.value || {}

    const taskProjectLookup = new Map<string, { projectID: string; projectName: string; taskName: string }>()
    for (const p of projects.value) {
      for (const t of taskMap.value[p.ID] || []) {
        taskProjectLookup.set(t.ID, { projectID: p.ID, projectName: p.Name, taskName: t.Name })
      }
    }

    // 按当前排序偏好排列项目。
    const orderedProjects = [...projects.value]
    if (sortMode === 'name') {
      orderedProjects.sort((a, b) => a.Name.localeCompare(b.Name, 'zh-CN'))
    } else if (sortMode === 'recent') {
      const recent = (p: Project) => metaMap[p.ID]?.LastUsed ?? p.LastUsed ?? 0
      orderedProjects.sort((a, b) => recent(b) - recent(a))
    } else if (sortMode === 'running') {
      const runCnt = (p: Project) => (taskMap.value[p.ID] || []).filter(t => t.Info.pid > 0).length
      orderedProjects.sort((a, b) => runCnt(b) - runCnt(a))
    }

    // 统计已命名的分组列表，用于顶部分组筛选胶囊。
    const groupProjectCount = new Map<string, number>()
    let hasNamedGroups = false
    for (const p of orderedProjects) {
      const g = (metaMap[p.ID]?.Group ?? p.Group ?? '').trim()
      if (g) hasNamedGroups = true
      groupProjectCount.set(g, (groupProjectCount.get(g) || 0) + 1)
    }

    const counts = { all: 0, running: 0, issue: 0 }
    let serviceCount = 0
    let scriptCount = 0
    let startable = 0
    let restartable = 0
    let restarting = 0
    let firstIssue: { projectID: string; taskID: string; projectName: string; taskName: string } | null = null
    const cards: ServiceCardModel[] = []
    const flatRows: ServiceFlatRow[] = []

    for (const project of orderedProjects) {
      const tasks = taskMap.value[project.ID] || []
      const meta = metaMap[project.ID]
      const git = gitMap[project.ID]
      const group = (meta?.Group ?? project.Group ?? '').trim()

      // 全局可启动常用服务与可重启任务计数始终跨全量项目统计。
      let projRunning = 0
      let projReadyToStart = 0
      let projIssueCount = 0
      let projFailedCount = 0
      let projCPU = 0
      let projMemory = 0
      const allRows: ServiceRowModel[] = []
      for (const task of tasks) {
        const row = serviceRow(
          project.ID,
          task,
          taskProjectLookup,
          action.value?.project === project.ID ? action.value : undefined,
          extras,
        )
        allRows.push(row)
        if (row.restarting) restarting++
        if (row.running) {
          projRunning++
          restartable++
          projCPU += task.Info.cpu || 0
          projMemory += task.Info.memory || 0
        } else if (row.favorite) {
          projReadyToStart++
        }
        if (row.issue) {
          projIssueCount++
          if (!firstIssue) {
            firstIssue = { projectID: project.ID, taskID: task.ID, projectName: project.Name, taskName: task.Name }
          }
        }
        if (row.failed) projFailedCount++
      }
      startable += projReadyToStart

      if (groupFilter && (group || ungroupedFilter) !== groupFilter) continue

      const nameLower = project.Name.toLowerCase()
      const projectSearchBase = [
        nameLower,
        group.toLowerCase(),
        (meta?.Dir || '').toLowerCase(),
        (meta?.RuntimeSummary || '').toLowerCase(),
        (git?.Branch || '').toLowerCase(),
      ].filter(Boolean)

      const nameCounts = new Map<string, number>()
      for (const task of tasks) {
        const key = task.Name.trim().toLowerCase()
        nameCounts.set(key, (nameCounts.get(key) || 0) + 1)
      }

      const matchedRows: ServiceRowModel[] = []
      for (const row of allRows) {
        const task = row.task
        let matchedByCommandOnly = false
        if (terms.length) {
          const ports = [...(task.Info.ports || []), task.Info.portConflict].filter(Boolean)
          const nonCmdText = [
            ...projectSearchBase,
            task.Name.toLowerCase(),
            (task.Dir || '').toLowerCase(),
            ...ports.map(port => ':' + port),
          ].join(' ')
          const text = task.Command ? `${nonCmdText} ${task.Command.toLowerCase()}` : nonCmdText
          if (!terms.every(term => text.includes(term))) continue
          matchedByCommandOnly = !!task.Command && !terms.every(term => nonCmdText.includes(term))
        }
        const hasDuplicateName = (nameCounts.get(task.Name.trim().toLowerCase()) || 0) > 1
        row.showCommand = !!task.Command && (matchedByCommandOnly || hasDuplicateName)
        counts.all++
        if (task.Service) serviceCount++
        else scriptCount++
        if (row.running) counts.running++
        if (row.issue) counts.issue++
        if (filter === 'all' || row[filter]) matchedRows.push(row)
      }

      const emptyMatch = !tasks.length && filter === 'all' && terms.every(term => projectSearchBase.join(' ').includes(term))
      if (matchedRows.length || emptyMatch) {
        const serviceRows = matchedRows.filter(r => r.task.Service)
        const scriptRows = matchedRows.filter(r => !r.task.Service)
        const card: ServiceCardModel = {
          project,
          group,
          meta,
          git,
          rows: matchedRows,
          serviceRows,
          scriptRows,
          running: projRunning,
          readyToStart: projReadyToStart,
          issueCount: projIssueCount,
          failedCount: projFailedCount,
          cpu: projCPU,
          memory: projMemory,
          total: tasks.length,
          pending: extras ? extras.isProjectPending(project.ID) : !!action.value,
        }
        cards.push(card)
        for (const row of matchedRows) {
          flatRows.push({ project, group, meta, git, row })
        }
      }
    }

    // 按分组聚合可见项目卡片，保留无分组项目的自然呈现。
    const groupMap = new Map<string, ServiceGroupModel>()
    for (const card of cards) {
      const key = card.group
      let g = groupMap.get(key)
      if (!g) {
        g = {
          key,
          name: card.group,
          cards: [],
          running: 0,
          readyToStart: 0,
          issueCount: 0,
          pending: card.group ? (extras ? extras.isGroupPending(card.group) : !!action.value) : false,
        }
        groupMap.set(key, g)
      }
      g.cards.push(card)
      g.running += card.running
      g.readyToStart += card.readyToStart
      g.issueCount += card.issueCount
    }
    const groups = Array.from(groupMap.values())
    const ungroupedLabel = groupProjectCount.has('未分组') ? '未设置分组' : '未分组'
    const showGroupHeaders = groups.length > 1 || (groups.length === 1 && !!groups[0].name)
    if (showGroupHeaders) {
      for (const g of groups) {
        if (!g.name) g.name = ungroupedLabel
      }
    }

    const groupTabs: { key: string; label: string; count: number }[] = []
    if (hasNamedGroups) {
      groupTabs.push({ key: '', label: '全部分组', count: orderedProjects.length })
      for (const [g, count] of groupProjectCount) {
        if (g) groupTabs.push({ key: g, label: g, count })
      }
      const ungrouped = groupProjectCount.get('') || 0
      if (ungrouped > 0) groupTabs.push({ key: ungroupedFilter, label: ungroupedLabel, count: ungrouped })
    }

    const empty = terms.length || groupFilter
      ? '没有匹配的项目或命令'
      : filters.find(f => f.key === filter)!.empty

    const flatServiceRows = flatRows.filter(item => item.row.task.Service)
    const flatScriptRows = flatRows.filter(item => !item.row.task.Service)

    return {
      cards,
      groups,
      showGroupHeaders,
      flatRows,
      flatServiceRows,
      flatScriptRows,
      serviceCount,
      scriptCount,
      groupTabs,
      startable,
      restartable,
      restarting,
      firstIssue,
      empty,
      filters: filters.map(f => ({
        ...f,
        count: counts[f.key],
        title: f.key === 'all' && (serviceCount || scriptCount)
          ? `全部任务（${serviceCount} 个常驻服务，${scriptCount} 条构建与脚本）`
          : f.title,
      })),
    }
  })

  watch(() => serviceGroup.value ? serviceOverview.value.groupTabs : [], tabs => {
    if (serviceGroup.value && !tabs.some(tab => tab.key === serviceGroup.value)) serviceGroup.value = ''
  })

  function revealProject(id: string) {
    if (!serviceOverview.value.cards.some(c => c.project.ID === id)) resetServiceFilters()
    if (overviewMode.value === 'table' && !taskMap.value[id]?.length) overviewMode.value = 'cards'
    delete collapsedGroups.value[projectGroupKey(id)]
    delete collapsedCards.value[id]
  }

  // 仅在多任务运行、卡片折叠或筛选隐藏时在卡片头显示运行汇总与停止项目入口。
  function showCardRunningHeader(card: ServiceCardModel): boolean {
    if (card.running <= 0) return false
    if (card.running > 1) return true
    return !!collapsedCards.value[card.project.ID] || card.rows.length < card.total
  }

  function toggleCardCollapse(projectID: string) {
    collapsedCards.value[projectID] = !collapsedCards.value[projectID]
  }

  function toggleGroupCollapse(groupKey: string) {
    collapsedGroups.value[groupKey] = !collapsedGroups.value[groupKey]
  }

  // 清除总览条件，不影响左侧会话搜索。
  function resetServiceFilters() {
    findService(false)
    serviceFilter.value = 'all'
    serviceGroup.value = ''
  }

  // 批量操作始终作用于完整项目，筛选隐藏了启动目标时先明确范围。
  async function runServiceBatch(op: 'startAll' | 'stopAll', project?: Project) {
    const blocked = project
      ? (extras ? extras.isProjectPending(project.ID) : !!action.value)
      : (extras ? extras.isGlobalPending.value || !!action.value : !!action.value)
    if (blocked) return
    const scope = project ? projects.value.filter(p => p.ID === project.ID) : projects.value
    const starting = op === 'startAll'
    const targets = scope.flatMap(p => taskMap.value[p.ID] || []).filter(t =>
      starting ? isFavoriteService(t) && !t.Info.pid : t.Info.pid > 0 || waitingRestart(t))
    if (!targets.length) return
    const subject = project ? '项目「' + project.Name + '」' : '所有项目'
    if (starting) {
      const visible = new Set(serviceOverview.value.cards.flatMap(c => c.rows.map(r => r.task)))
      if (targets.some(t => !visible.has(t)) && !await confirmAction('启动常用服务',
        '将启动' + subject + '中尚未运行的 ' + targets.length + ' 个常用服务，包含当前筛选隐藏的服务。')) return
    } else if (!await confirmAction(project ? '停止项目任务' : '全部停止',
      '将停止' + subject + '中的 ' + targets.length + ' 个任务，包括正在执行的脚本和等待重启的服务。此操作不受筛选条件影响。', true)) return
    const stillBlocked = project
      ? (extras ? extras.isProjectPending(project.ID) : !!action.value)
      : (extras ? extras.isGlobalPending.value || !!action.value : !!action.value)
    if (!stillBlocked && (!project || projects.value.some(p => p.ID === project.ID))) desktop(op, project?.ID)
  }

  // 按分组批量启动常用服务或停止运行中任务。
  async function runGroupBatch(op: 'startGroup' | 'stopGroup', groupName: string) {
    const normalized = groupName.trim()
    if (!normalized) return
    if (extras ? extras.isGroupPending(normalized) : !!action.value) return
    const metaMap = extras?.projectMeta.value || {}
    const scope = projects.value.filter(p => ((metaMap[p.ID]?.Group ?? p.Group ?? '').trim()) === normalized)
    const starting = op === 'startGroup'
    const targets = scope.flatMap(p => taskMap.value[p.ID] || []).filter(t =>
      starting ? isFavoriteService(t) && !t.Info.pid : t.Info.pid > 0 || waitingRestart(t))
    if (!targets.length) return
    if (starting) {
      const visible = new Set(serviceOverview.value.cards.flatMap(c => c.rows.map(r => r.task)))
      if (targets.some(t => !visible.has(t)) && !await confirmAction('启动分组常用服务',
        `将启动分组「${normalized}」中尚未运行的 ${targets.length} 个常用服务，包含当前筛选隐藏的服务。`)) return
    } else if (!await confirmAction('停止分组任务',
      `将停止分组「${normalized}」中的 ${targets.length} 个任务，包括等待重启的服务。`, true)) return
    if (extras?.isGroupPending(normalized)) return
    desktop(op, '', '', '', { Group: normalized })
  }

  // 确认后一键重启所有正在运行的任务。
  async function runRestartAll() {
    if (extras ? extras.isGlobalPending.value : !!action.value) return
    const targets = projects.value.flatMap(p => taskMap.value[p.ID] || []).filter(t => t.Info.pid > 0)
    if (!targets.length) return
    if (!await confirmAction('重启运行中任务', `将依次重启当前运行中的 ${targets.length} 个任务。`)) return
    desktop('restartAll')
  }

  // 定位或停止占用冲突端口的同应用受管服务。
  function locateConflictTask(row: ServiceRowModel) {
    if (!row.conflictProjectID || !row.conflictTaskID) return
    extras?.openServiceLog(row.conflictProjectID, row.conflictTaskID)
  }

  function stopConflictTask(row: ServiceRowModel) {
    if (!row.conflictProjectID || !row.conflictTaskID) return
    desktop('stop', row.conflictProjectID, row.conflictTaskID)
  }

  // 卡片拖拽排序（仅在手动排序且同分组内生效）。
  function onCardDragStart(e: DragEvent, projectID: string) {
    if (!canDragProjects.value) return
    draggingProjectID.value = projectID
    e.dataTransfer?.setData('text/plain', projectID)
    if (e.dataTransfer) e.dataTransfer.effectAllowed = 'move'
  }

  // 仅放行同分组内的卡片悬停排序，跨分组直接拒绝。
  function onCardDragOver(e: DragEvent, targetID: string) {
    if (!canDragProjects.value || !draggingProjectID.value || draggingProjectID.value === targetID) return
    if (projectGroupKey(draggingProjectID.value) !== projectGroupKey(targetID)) {
      if (dragOverProjectID.value === targetID) dragOverProjectID.value = ''
      return
    }
    e.preventDefault()
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'move'
    dragOverProjectID.value = targetID
  }

  // 同分组落点重排项目顺序并持久化，跨分组落点直接忽略。
  async function onCardDrop(e: DragEvent, targetID: string) {
    const sourceID = draggingProjectID.value || e.dataTransfer?.getData('text/plain') || ''
    draggingProjectID.value = ''
    dragOverProjectID.value = ''
    if (!canDragProjects.value || !sourceID || sourceID === targetID) return
    if (projectGroupKey(sourceID) !== projectGroupKey(targetID)) return
    e.preventDefault()
    const ids = projects.value.map(p => p.ID)
    const from = ids.indexOf(sourceID)
    const to = ids.indexOf(targetID)
    if (from < 0 || to < 0) return
    ids.splice(to, 0, ...ids.splice(from, 1))
    await extras?.reorderProjects(ids)
  }

  function onCardDragEnd() {
    draggingProjectID.value = ''
    dragOverProjectID.value = ''
  }

  return {
    serviceSearch,
    serviceFindOpen,
    findService,
    revealProject,
    serviceQuery,
    serviceFilter,
    serviceGroup,
    overviewMode,
    collapsedGroups,
    collapsedCards,
    draggingProjectID,
    dragOverProjectID,
    canDragProjects,
    serviceOverview,
    showCardRunningHeader,
    toggleCardCollapse,
    toggleGroupCollapse,
    resetServiceFilters,
    runServiceBatch,
    runGroupBatch,
    runRestartAll,
    locateConflictTask,
    stopConflictTask,
    onCardDragStart,
    onCardDragOver,
    onCardDrop,
    onCardDragEnd,
  }
}
