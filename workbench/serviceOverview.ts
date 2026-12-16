import { computed, ref, type Ref } from 'vue'
import { confirmAction } from './confirm'
import type { DesktopSnapshot, Project, ServiceTask } from './types'

const filters = [
  { key: 'all', label: '全部', title: '所有服务和脚本', empty: '没有匹配的命令' },
  { key: 'running', label: '运行中', title: '正在运行的服务和脚本', empty: '没有正在运行的任务' },
  { key: 'favorite', label: '常用', title: '参与批量启动的标星常驻服务', empty: '还没有常用服务' },
  { key: 'issue', label: '异常', title: '运行失败、端口冲突或日志包含错误', empty: '没有发现异常' },
] as const
type ServiceFilter = typeof filters[number]['key']
type ServiceAction = { op: string; project: string; task: string }
const progress: Record<string, string> = {
  start: '启动中', stop: '停止中', restart: '重启中', health: '检查中',
  favoriteService: '保存中', unfavoriteService: '保存中',
}

// 标星的构建和测试脚本不参与后端的批量启动。
function isFavoriteService(task: ServiceTask) {
  return task.Service && task.Favorite
}

// 日志报错不等于进程退出，保留真实的运行状态和停止入口。
function serviceRow(task: ServiceTask, action?: ServiceAction) {
  const info = task.Info
  const running = info.pid > 0
  const hasFailure = info.status === 'failed' || !!info.portConflict || !!info.error
  const failed = !running && hasFailure
  const state = running ? '运行中' : failed ? '失败' : info.status === 'stopped'
    ? (task.Service ? '已停止' : '已结束') : (task.Service ? '未启动' : '脚本')
  const busy = action?.task === task.ID && progress[action.op]
  return { task, label: busy || state, running, failed, favorite: isFavoriteService(task), issue: hasFailure || !!task.HasError }
}

// 只用已有桌面快照筛选，保留项目及其命令的配置顺序。
export function createServiceOverview(projects: Ref<Project[]>, taskMap: Ref<DesktopSnapshot['Tasks']>,
  action: Ref<ServiceAction | undefined>, desktop: (op: string, project?: string) => void) {
  const serviceSearch = ref<HTMLInputElement>()
  const serviceQuery = ref('')
  const serviceFilter = ref<ServiceFilter>('all')
  const serviceOverview = computed(() => {
    const terms = serviceQuery.value.toLowerCase().trim().split(/\s+/).filter(Boolean)
    const filter = serviceFilter.value
    const counts = { all: 0, running: 0, favorite: 0, issue: 0 }
    let startable = 0
    const cards = []
    for (const project of projects.value) {
      const tasks = taskMap.value[project.ID] || []
      const name = project.Name.toLowerCase()
      const rows = []
      let running = 0, readyToStart = 0
      for (const task of tasks) {
        const row = serviceRow(task, action.value?.project === project.ID ? action.value : undefined)
        if (row.running) running++
        else if (row.favorite) readyToStart++
        if (terms.length) {
          const ports = [...(task.Info.ports || []), task.Info.portConflict].filter(Boolean)
          const text = [name, task.Name.toLowerCase(), ...ports.map(p => ':' + p)].join(' ')
          if (!terms.every(term => text.includes(term))) continue
        }
        counts.all++
        if (row.running) counts.running++
        if (row.favorite) counts.favorite++
        if (row.issue) counts.issue++
        if (filter === 'all' || row[filter]) rows.push(row)
      }
      startable += readyToStart
      if (rows.length || (!tasks.length && filter === 'all' && terms.every(term => name.includes(term)))) {
        cards.push({ project, rows, running, readyToStart, total: tasks.length })
      }
    }
    const empty = terms.length ? '没有匹配的项目或命令' : filters.find(f => f.key === filter)!.empty
    return { cards, startable, empty, filters: filters.map(f => ({ ...f, count: counts[f.key] })) }
  })

  // 清除总览条件，不影响左侧会话搜索。
  function resetServiceFilters() {
    serviceQuery.value = ''
    serviceFilter.value = 'all'
  }

  // 批量操作始终作用于完整项目，筛选隐藏了启动目标时先明确范围。
  async function runServiceBatch(op: 'startAll' | 'stopAll', project?: Project) {
    if (action.value) return
    const scope = project ? projects.value.filter(p => p.ID === project.ID) : projects.value
    const starting = op === 'startAll'
    const targets = scope.flatMap(p => taskMap.value[p.ID] || []).filter(t =>
      starting ? isFavoriteService(t) && !t.Info.pid : t.Info.pid > 0)
    if (!targets.length) return
    const subject = project ? '项目「' + project.Name + '」' : '所有项目'
    if (starting) {
      const visible = new Set(serviceOverview.value.cards.flatMap(c => c.rows.map(r => r.task)))
      if (targets.some(t => !visible.has(t)) && !await confirmAction('启动常用服务',
        '将启动' + subject + '中尚未运行的 ' + targets.length + ' 个常用服务，包含当前筛选隐藏的服务。')) return
    } else if (!await confirmAction(project ? '停止项目任务' : '全部停止',
      '将停止' + subject + '中正在运行的 ' + targets.length + ' 个任务，包括正在执行的脚本。此操作不受筛选条件影响。', true)) return
    if (!action.value && (!project || projects.value.some(p => p.ID === project.ID))) desktop(op, project?.ID)
  }

  return { serviceSearch, serviceQuery, serviceFilter, serviceOverview, resetServiceFilters, runServiceBatch }
}
