import { computed, ref } from 'vue'
import { devdeckApi, hasWailsApp } from '../api/wails'
import type {
  ActivePortItem,
  ConfirmOptions,
  MetricPoint,
  Project,
  ProjectTab,
  RunInfo,
  SidebarFilter,
  Task,
  ThemeMode,
} from '../types/devdeck'
import { createEmptyRun, extractErrorMessage, generateUniqueId } from '../utils/format'
import { useToast } from './useToast'

const POLL_INTERVAL_MS = 2000
const MAX_HISTORY_POINTS = 36

const projects = ref<Project[]>([])
const runs = ref<Record<string, RunInfo>>({})
const metricsHistory = ref<MetricPoint[]>([])

const isCompact = ref(false)
const isLoading = ref(true)
const connectionError = ref('')
const isPreviewMode = ref(!hasWailsApp())
const lastSyncTime = ref<number>(0)

// Selection & UI navigation
const selectedProjectId = ref<string | null>(null) // null = Global Overview
const projectTab = ref<ProjectTab>('tasks')
const searchQuery = ref('')
const sidebarFilter = ref<SidebarFilter>('all')

// Log drawer state
const activeLogTaskId = ref<string | null>(null)
const logDrawerOpen = ref(false)

// Busy indicators
const busyTaskIds = ref<Set<string>>(new Set())
const busyBatchKeys = ref<Set<string>>(new Set())

// Theme
const savedTheme = (typeof localStorage !== 'undefined' && localStorage.getItem('devdeck-theme')) as ThemeMode | null
const theme = ref<ThemeMode>(savedTheme === 'light' ? 'light' : 'dark')

// Confirm dialog state
const confirmState = ref<{
  open: boolean
  options: ConfirmOptions
  resolve: ((accepted: boolean) => void) | null
}>({
  open: false,
  options: { title: '', message: '' },
  resolve: null,
})

let pollTimer: number | null = null
let pollingInFlight = false
let pollingActive = false
let unsubCompact: (() => void) | null = null

function setTaskBusy(taskId: string, busy: boolean) {
  const next = new Set(busyTaskIds.value)
  if (busy) next.add(taskId)
  else next.delete(taskId)
  busyTaskIds.value = next
}

function setBatchBusy(key: string, busy: boolean) {
  const next = new Set(busyBatchKeys.value)
  if (busy) next.add(key)
  else next.delete(key)
  busyBatchKeys.value = next
}

export function useDevDeck() {
  const toast = useToast()

  function getRun(taskId: string): RunInfo {
    return runs.value[taskId] ?? createEmptyRun()
  }

  function isTaskActive(taskId: string): boolean {
    const st = getRun(taskId).status
    return st === 'running' || st === 'starting'
  }

  function getAllTaskIds(): Set<string> {
    const set = new Set<string>()
    for (const p of projects.value) {
      for (const t of p.tasks) {
        if (t.id) set.add(t.id)
      }
    }
    return set
  }

  function getAllProjectIds(): Set<string> {
    const set = new Set<string>()
    for (const p of projects.value) {
      if (p.id) set.add(p.id)
    }
    return set
  }

  function findTaskWithProject(taskId: string): { project: Project; task: Task } | null {
    for (const p of projects.value) {
      const t = p.tasks.find((item) => item.id === taskId)
      if (t) return { project: p, task: t }
    }
    return null
  }

  const selectedProject = computed<Project | null>(() => {
    if (!selectedProjectId.value) return null
    return projects.value.find((p) => p.id === selectedProjectId.value) ?? null
  })

  const normalizedQuery = computed(() => searchQuery.value.trim().toLowerCase())

  function taskMatchesQuery(project: Project, task: Task, q: string): boolean {
    if (!q) return true
    const run = getRun(task.id)
    const portsStr = run.ports.map(String).join(' ')
    return (
      task.name.toLowerCase().includes(q) ||
      task.command.toLowerCase().includes(q) ||
      project.name.toLowerCase().includes(q) ||
      project.dir.toLowerCase().includes(q) ||
      portsStr.includes(q)
    )
  }

  function projectMatchesQuery(project: Project, q: string): boolean {
    if (!q) return true
    if (project.name.toLowerCase().includes(q) || project.dir.toLowerCase().includes(q)) {
      return true
    }
    return project.tasks.some((t) => taskMatchesQuery(project, t, q))
  }

  function getProjectStats(project: Project) {
    let running = 0
    let starting = 0
    let failed = 0
    let services = 0
    let runningServices = 0
    let cpu = 0
    let memory = 0
    const ports: number[] = []
    for (const t of project.tasks) {
      const r = getRun(t.id)
      if (t.service) services++
      if (r.status === 'running') {
        running++
        if (t.service) runningServices++
      } else if (r.status === 'starting') {
        starting++
      } else if (r.status === 'failed') {
        failed++
      }
      if (r.status === 'running' || r.status === 'starting') {
        cpu += r.cpu
        memory += r.memory
        for (const p of r.ports) {
          if (!ports.includes(p)) ports.push(p)
        }
      }
    }
    return {
      total: project.tasks.length,
      services,
      runningServices,
      running,
      starting,
      failed,
      active: running + starting,
      cpu,
      memory,
      ports,
    }
  }

  const filteredProjects = computed(() => {
    const q = normalizedQuery.value
    return projects.value.filter((p) => {
      if (!projectMatchesQuery(p, q)) return false
      if (sidebarFilter.value === 'all') return true
      const st = getProjectStats(p)
      if (sidebarFilter.value === 'running') return st.active > 0
      if (sidebarFilter.value === 'failed') return st.failed > 0
      return true
    })
  })

  const globalStats = computed(() => {
    let totalTasks = 0
    let totalServices = 0
    let running = 0
    let starting = 0
    let failed = 0
    let cpu = 0
    let memory = 0
    const activePorts: ActivePortItem[] = []

    for (const p of projects.value) {
      for (const t of p.tasks) {
        totalTasks++
        if (t.service) totalServices++
        const r = getRun(t.id)
        if (r.status === 'running') running++
        else if (r.status === 'starting') starting++
        else if (r.status === 'failed') failed++

        if (r.status === 'running' || r.status === 'starting') {
          cpu += r.cpu
          memory += r.memory
          for (const port of r.ports) {
            activePorts.push({
              port,
              projectId: p.id,
              projectName: p.name,
              taskId: t.id,
              taskName: t.name,
            })
          }
        }
      }
    }

    return {
      projectCount: projects.value.length,
      totalTasks,
      totalServices,
      running,
      starting,
      failed,
      active: running + starting,
      cpu,
      memory,
      activePorts,
    }
  })

  function applyTheme(mode: ThemeMode) {
    theme.value = mode
    document.documentElement.setAttribute('data-theme', mode)
    try {
      localStorage.setItem('devdeck-theme', mode)
    } catch {
      // ignore
    }
  }

  function toggleTheme() {
    applyTheme(theme.value === 'dark' ? 'light' : 'dark')
  }

  async function refreshState(): Promise<void> {
    if (pollingInFlight) return
    pollingInFlight = true
    try {
      isPreviewMode.value = !hasWailsApp()
      const next = await devdeckApi.state()
      projects.value = next.projects
      runs.value = next.runs
      connectionError.value = ''
      lastSyncTime.value = Date.now()

      // Keep selectedProjectId valid if project was removed externally
      if (
        selectedProjectId.value &&
        !next.projects.some((p) => p.id === selectedProjectId.value)
      ) {
        selectedProjectId.value = null
      }

      // Record metrics snapshot
      let cpuSum = 0
      let memSum = 0
      let runCount = 0
      for (const r of Object.values(next.runs)) {
        if (r.status === 'running' || r.status === 'starting') {
          cpuSum += r.cpu
          memSum += r.memory
          runCount++
        }
      }
      const nextHist = [
        ...metricsHistory.value,
        { ts: Date.now(), cpu: +cpuSum.toFixed(1), memory: +memSum.toFixed(1), running: runCount },
      ]
      metricsHistory.value = nextHist.slice(-MAX_HISTORY_POINTS)
    } catch (err) {
      connectionError.value = extractErrorMessage(err)
    } finally {
      isLoading.value = false
      pollingInFlight = false
    }
  }

  function scheduleNextPoll() {
    if (!pollingActive) return
    pollTimer = window.setTimeout(async () => {
      await refreshState()
      scheduleNextPoll()
    }, POLL_INTERVAL_MS)
  }

  function startRuntime() {
    applyTheme(theme.value)
    if (!pollingActive) {
      pollingActive = true
      refreshState().then(() => scheduleNextPoll())
    }
    if (!unsubCompact) {
      unsubCompact = devdeckApi.onCompact((enabled) => {
        isCompact.value = Boolean(enabled)
      })
    }
  }

  function stopRuntime() {
    pollingActive = false
    if (pollTimer !== null) {
      window.clearTimeout(pollTimer)
      pollTimer = null
    }
    if (unsubCompact) {
      unsubCompact()
      unsubCompact = null
    }
  }

  // --- Confirmation modal helper ---
  function askConfirm(options: ConfirmOptions): Promise<boolean> {
    return new Promise((resolve) => {
      confirmState.value = {
        open: true,
        options,
        resolve,
      }
    })
  }

  function settleConfirm(accepted: boolean) {
    const fn = confirmState.value.resolve
    confirmState.value = {
      open: false,
      options: { title: '', message: '' },
      resolve: null,
    }
    fn?.(accepted)
  }

  // --- Task Actions ---
  async function runTask(projectId: string, taskId: string, silent = false) {
    setTaskBusy(taskId, true)
    try {
      await devdeckApi.run(projectId, taskId)
      await refreshState()
      if (!silent) {
        const pair = findTaskWithProject(taskId)
        toast.success(`已启动「${pair?.task.name || taskId}」`)
      }
    } catch (err) {
      const msg = extractErrorMessage(err)
      toast.error('启动任务失败', msg)
      await refreshState()
    } finally {
      setTaskBusy(taskId, false)
    }
  }

  async function stopTask(taskId: string, silent = false) {
    setTaskBusy(taskId, true)
    try {
      await devdeckApi.stop(taskId)
      await refreshState()
      if (!silent) {
        const pair = findTaskWithProject(taskId)
        toast.info(`已停止「${pair?.task.name || taskId}」`)
      }
    } catch (err) {
      const msg = extractErrorMessage(err)
      toast.error('停止任务失败', msg)
      await refreshState()
    } finally {
      setTaskBusy(taskId, false)
    }
  }

  async function restartTask(projectId: string, taskId: string) {
    setTaskBusy(taskId, true)
    try {
      await devdeckApi.restart(projectId, taskId)
      await refreshState()
      const pair = findTaskWithProject(taskId)
      toast.success(`已重启「${pair?.task.name || taskId}」`)
    } catch (err) {
      const msg = extractErrorMessage(err)
      toast.error('重启任务失败', msg)
      await refreshState()
    } finally {
      setTaskBusy(taskId, false)
    }
  }

  // --- Group Start / Stop via loop ---
  async function startProjectServices(project: Project) {
    const targets = project.tasks.filter((t) => t.service && !isTaskActive(t.id))
    if (targets.length === 0) {
      const hasServices = project.tasks.some((t) => t.service)
      toast.info(hasServices ? `「${project.name}」的常驻服务均已运行` : `「${project.name}」暂无常驻服务可启动`)
      return
    }
    const batchKey = `start:${project.id}`
    setBatchBusy(batchKey, true)
    let started = 0
    const errors: string[] = []
    try {
      for (const task of targets) {
        setTaskBusy(task.id, true)
        try {
          await devdeckApi.run(project.id, task.id)
          started++
        } catch (err) {
          errors.push(`${task.name}: ${extractErrorMessage(err)}`)
        } finally {
          setTaskBusy(task.id, false)
        }
      }
      await refreshState()
      if (errors.length === 0) {
        toast.success(`已启动「${project.name}」共 ${started} 个服务`)
      } else {
        toast.warning(`启动完成：成功 ${started}，失败 ${errors.length}`, errors[0])
      }
    } finally {
      setBatchBusy(batchKey, false)
    }
  }

  async function stopProjectTasks(project: Project) {
    const targets = project.tasks.filter((t) => isTaskActive(t.id))
    if (targets.length === 0) {
      toast.info(`「${project.name}」当前没有运行中的任务`)
      return
    }
    const batchKey = `stop:${project.id}`
    setBatchBusy(batchKey, true)
    let stopped = 0
    const errors: string[] = []
    try {
      for (const task of targets) {
        setTaskBusy(task.id, true)
        try {
          await devdeckApi.stop(task.id)
          stopped++
        } catch (err) {
          errors.push(`${task.name}: ${extractErrorMessage(err)}`)
        } finally {
          setTaskBusy(task.id, false)
        }
      }
      await refreshState()
      if (errors.length === 0) {
        toast.info(`已停止「${project.name}」共 ${stopped} 个任务`)
      } else {
        toast.warning(`停止完成：成功 ${stopped}，失败 ${errors.length}`, errors[0])
      }
    } finally {
      setBatchBusy(batchKey, false)
    }
  }

  async function startAllServices() {
    const items: Array<{ project: Project; task: Task }> = []
    for (const p of projects.value) {
      for (const t of p.tasks) {
        if (t.service && !isTaskActive(t.id)) {
          items.push({ project: p, task: t })
        }
      }
    }
    if (items.length === 0) {
      toast.info('所有常驻服务均已在运行中')
      return
    }
    setBatchBusy('start:all', true)
    let started = 0
    const errors: string[] = []
    try {
      for (const { project, task } of items) {
        setTaskBusy(task.id, true)
        try {
          await devdeckApi.run(project.id, task.id)
          started++
        } catch (err) {
          errors.push(`${project.name}/${task.name}: ${extractErrorMessage(err)}`)
        } finally {
          setTaskBusy(task.id, false)
        }
      }
      await refreshState()
      if (errors.length === 0) {
        toast.success(`已一键启动 ${started} 个服务`)
      } else {
        toast.warning(`批量启动：成功 ${started}，失败 ${errors.length}`, errors[0])
      }
    } finally {
      setBatchBusy('start:all', false)
    }
  }

  async function stopAllRunning() {
    const items: Array<{ project: Project; task: Task }> = []
    for (const p of projects.value) {
      for (const t of p.tasks) {
        if (isTaskActive(t.id)) {
          items.push({ project: p, task: t })
        }
      }
    }
    if (items.length === 0) {
      toast.info('当前没有正在运行的任务')
      return
    }
    setBatchBusy('stop:all', true)
    let stopped = 0
    const errors: string[] = []
    try {
      for (const { project, task } of items) {
        setTaskBusy(task.id, true)
        try {
          await devdeckApi.stop(task.id)
          stopped++
        } catch (err) {
          errors.push(`${project.name}/${task.name}: ${extractErrorMessage(err)}`)
        } finally {
          setTaskBusy(task.id, false)
        }
      }
      await refreshState()
      if (errors.length === 0) {
        toast.info(`已停止全部 ${stopped} 个运行中任务`)
      } else {
        toast.warning(`批量停止：成功 ${stopped}，失败 ${errors.length}`, errors[0])
      }
    } finally {
      setBatchBusy('stop:all', false)
    }
  }

  // --- Project CRUD ---
  async function saveProject(project: Project, selectAfter = false): Promise<boolean> {
    // Ensure unique project id and globally unique task ids across OTHER projects
    const otherProjectIds = new Set(
      projects.value.filter((p) => p.id !== project.id).map((p) => p.id)
    )
    const otherTaskIds = new Set<string>()
    for (const p of projects.value) {
      if (p.id === project.id) continue
      for (const t of p.tasks) {
        if (t.id) otherTaskIds.add(t.id)
      }
    }

    const usedTaskIds = new Set(otherTaskIds)
    const projectId =
      project.id && !otherProjectIds.has(project.id)
        ? project.id
        : generateUniqueId('proj', otherProjectIds)

    const sanitizedTasks: Task[] = project.tasks.map((t) => {
      let tid = t.id?.trim() || ''
      if (!tid || usedTaskIds.has(tid)) {
        tid = generateUniqueId('task', usedTaskIds)
      } else {
        usedTaskIds.add(tid)
      }
      return {
        id: tid,
        name: t.name.trim() || '未命名任务',
        command: t.command.trim(),
        service: Boolean(t.service),
      }
    })

    const payload: Project = {
      id: projectId,
      name: project.name.trim(),
      dir: project.dir.trim(),
      env: project.env ?? '',
      tasks: sanitizedTasks,
    }

    try {
      await devdeckApi.saveProject(payload)
      await refreshState()
      if (selectAfter) {
        selectedProjectId.value = payload.id
      }
      toast.success(`已保存项目「${payload.name}」`)
      return true
    } catch (err) {
      toast.error('保存项目失败', extractErrorMessage(err))
      return false
    }
  }

  async function removeProject(project: Project): Promise<boolean> {
    const activeTasks = project.tasks.filter((t) => isTaskActive(t.id))
    const ok = await askConfirm({
      title: '移除项目',
      message:
        activeTasks.length > 0
          ? `项目「${project.name}」有 ${activeTasks.length} 个任务正在运行。确认移除将先停止这些任务并从 DevDeck 配置中删除该项目（不会删除本地磁盘文件）。`
          : `确定从工作台移除项目「${project.name}」吗？（不会删除本地磁盘文件，仅移除 DevDeck 配置）`,
      confirmText: activeTasks.length > 0 ? '停止并移除' : '确认移除',
      cancelText: '取消',
      danger: true,
    })
    if (!ok) return false

    try {
      for (const t of activeTasks) {
        await devdeckApi.stop(t.id)
      }
      await devdeckApi.removeProject(project.id)
      if (selectedProjectId.value === project.id) {
        selectedProjectId.value = null
      }
      if (activeLogTaskId.value && project.tasks.some((t) => t.id === activeLogTaskId.value)) {
        activeLogTaskId.value = null
        logDrawerOpen.value = false
      }
      await refreshState()
      toast.info(`已移除项目「${project.name}」`)
      return true
    } catch (err) {
      toast.error('移除项目失败', extractErrorMessage(err))
      return false
    }
  }

  async function openDir(dir: string) {
    if (!dir) return
    try {
      await devdeckApi.openDir(dir)
    } catch (err) {
      toast.error('打开目录失败', extractErrorMessage(err))
    }
  }

  async function openPort(port: number) {
    if (!port) return
    try {
      await devdeckApi.openPort(port)
    } catch (err) {
      toast.error(`打开端口 :${port} 失败`, extractErrorMessage(err))
    }
  }

  async function setCompactMode(enabled: boolean) {
    try {
      await devdeckApi.compact(enabled)
      isCompact.value = enabled
    } catch (err) {
      toast.error(enabled ? '切换精简悬浮模式失败' : '恢复完整工作台失败', extractErrorMessage(err))
    }
  }

  function openLogs(taskId: string) {
    activeLogTaskId.value = taskId
    logDrawerOpen.value = true
  }

  async function openLogsFromCompact(taskId: string) {
    const pair = findTaskWithProject(taskId)
    if (pair) {
      selectedProjectId.value = pair.project.id
      projectTab.value = 'tasks'
    }
    activeLogTaskId.value = taskId
    logDrawerOpen.value = true
    await setCompactMode(false)
  }

  function closeLogs() {
    logDrawerOpen.value = false
  }

  return {
    // state
    projects,
    runs,
    metricsHistory,
    isCompact,
    isLoading,
    connectionError,
    isPreviewMode,
    lastSyncTime,
    selectedProjectId,
    selectedProject,
    projectTab,
    searchQuery,
    normalizedQuery,
    sidebarFilter,
    activeLogTaskId,
    logDrawerOpen,
    busyTaskIds,
    busyBatchKeys,
    theme,
    confirmState,

    // computed
    filteredProjects,
    globalStats,

    // helpers
    getRun,
    isTaskActive,
    getProjectStats,
    getAllTaskIds,
    getAllProjectIds,
    findTaskWithProject,
    taskMatchesQuery,
    projectMatchesQuery,

    // lifecycle
    startRuntime,
    stopRuntime,
    refreshState,
    toggleTheme,
    askConfirm,
    settleConfirm,

    // actions
    runTask,
    stopTask,
    restartTask,
    startProjectServices,
    stopProjectTasks,
    startAllServices,
    stopAllRunning,
    saveProject,
    removeProject,
    openDir,
    openPort,
    setCompactMode,
    openLogs,
    openLogsFromCompact,
    closeLogs,
  }
}
