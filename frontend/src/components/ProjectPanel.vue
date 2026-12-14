<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  Copy,
  Cpu,
  ExternalLink,
  FolderOpen,
  FolderSearch,
  HardDrive,
  KeyRound,
  Layers,
  Loader2,
  Play,
  Plus,
  RefreshCw,
  Save,
  Settings,
  Square,
  Trash2,
} from 'lucide-vue-next'
import { devdeckApi } from '../api/wails'
import { useDevDeck } from '../composables/useDevDeck'
import { useToast } from '../composables/useToast'
import type { Project, Task } from '../types/devdeck'
import {
  copyToClipboard,
  countEnvEntries,
  extractErrorMessage,
  formatCpu,
  formatMemory,
  generateUniqueId,
} from '../utils/format'
import EnvEditor from './EnvEditor.vue'
import TaskRow from './TaskRow.vue'

const props = defineProps<{
  project: Project
}>()

const emit = defineEmits<{
  (e: 'add-task', project: Project): void
  (e: 'edit-task', project: Project, task: Task): void
}>()

const {
  projectTab,
  normalizedQuery,
  busyBatchKeys,
  getProjectStats,
  getAllTaskIds,
  taskMatchesQuery,
  startProjectServices,
  stopProjectTasks,
  saveProject,
  removeProject,
  openDir,
  openPort,
  askConfirm,
} = useDevDeck()

const toast = useToast()

const savingEnv = ref(false)
const savingSettings = ref(false)
const detecting = ref(false)

// Settings form state
const editName = ref('')
const editDir = ref('')

watch(
  () => props.project,
  (p) => {
    editName.value = p.name
    editDir.value = p.dir
  },
  { immediate: true, deep: true }
)

const stats = computed(() => getProjectStats(props.project))
const envCount = computed(() => countEnvEntries(props.project.env))

const filteredTasks = computed(() => {
  const q = normalizedQuery.value
  if (!q) return props.project.tasks
  return props.project.tasks.filter((t) => taskMatchesQuery(props.project, t, q))
})

const serviceTasks = computed(() => filteredTasks.value.filter((t) => t.service))
const customTasks = computed(() => filteredTasks.value.filter((t) => !t.service))

const settingsDirty = computed(() => {
  return (
    editName.value.trim() !== props.project.name ||
    editDir.value.trim() !== props.project.dir
  )
})

async function handleCopyDir() {
  const ok = await copyToClipboard(props.project.dir)
  if (ok) toast.info('已复制目录路径')
}

async function handleSaveEnv(envText: string) {
  savingEnv.value = true
  try {
    await saveProject({ ...props.project, env: envText })
  } finally {
    savingEnv.value = false
  }
}

async function handleDeleteTask(task: Task) {
  const ok = await askConfirm({
    title: '删除任务',
    message: `确定从「${props.project.name}」删除任务「${task.name}」吗？`,
    confirmText: '确认删除',
    danger: true,
  })
  if (!ok) return
  const nextTasks = props.project.tasks.filter((t) => t.id !== task.id)
  await saveProject({ ...props.project, tasks: nextTasks })
}

async function handleRedetect() {
  const dir = (projectTab.value === 'settings' ? editDir.value : props.project.dir).trim()
  if (!dir) {
    toast.warning('项目目录不能为空')
    return
  }
  detecting.value = true
  try {
    const detected = await devdeckApi.detect(dir)
    const detectedTasks = detected.tasks ?? []
    if (detectedTasks.length === 0) {
      toast.info('未在目录中识别到新任务')
      return
    }

    // Merge newly detected tasks that don't share the same command with existing ones
    const existingCmds = new Set(props.project.tasks.map((t) => t.command.trim()))
    const allIds = getAllTaskIds()
    const newTasks: Task[] = []
    for (const dt of detectedTasks) {
      const cmd = dt.command.trim()
      if (!cmd || existingCmds.has(cmd)) continue
      const tid = dt.id && !allIds.has(dt.id) ? dt.id : generateUniqueId('task', allIds)
      allIds.add(tid)
      existingCmds.add(cmd)
      newTasks.push({
        id: tid,
        name: dt.name || '识别任务',
        command: cmd,
        service: Boolean(dt.service),
      })
    }

    if (newTasks.length === 0) {
      toast.info(`已扫描目录，识别到的 ${detectedTasks.length} 个任务均已存在`)
      return
    }

    const ok = await askConfirm({
      title: '合并新识别的任务',
      message: `自动扫描发现 ${newTasks.length} 个新任务（${newTasks.map((t) => t.name).join('、')}），是否追加到当前项目？`,
      confirmText: '追加保存',
    })
    if (!ok) return

    await saveProject({
      ...props.project,
      dir,
      tasks: [...props.project.tasks, ...newTasks],
    })
  } catch (err) {
    toast.error('重新检测失败', extractErrorMessage(err))
  } finally {
    detecting.value = false
  }
}

async function handlePickDirInSettings() {
  try {
    const picked = await devdeckApi.pickDir()
    if (picked) {
      editDir.value = picked
    }
  } catch (err) {
    toast.error('选择目录失败', extractErrorMessage(err))
  }
}

async function handleSaveSettings() {
  if (!editName.value.trim()) {
    toast.warning('请输入项目名称')
    return
  }
  if (!editDir.value.trim()) {
    toast.warning('请输入项目目录')
    return
  }
  savingSettings.value = true
  try {
    await saveProject({
      ...props.project,
      name: editName.value.trim(),
      dir: editDir.value.trim(),
    })
  } finally {
    savingSettings.value = false
  }
}
</script>

<template>
  <div class="project-view">
    <!-- Project Header Card -->
    <section class="project-hero">
      <div class="hero-top">
        <div class="hero-info">
          <div class="hero-title-row">
            <h1 class="hero-name">{{ project.name }}</h1>
            <span class="badge" :class="stats.active > 0 ? 'badge-running' : 'badge-stopped'">
              {{ stats.active > 0 ? `${stats.active} 运行中` : '全部已停止' }}
            </span>
            <span v-if="stats.failed > 0" class="badge badge-failed">
              {{ stats.failed }} 异常
            </span>
          </div>

          <div class="hero-dir-row">
            <button
              type="button"
              class="dir-chip mono"
              title="在资源管理器中打开目录"
              @click="openDir(project.dir)"
            >
              <FolderOpen :size="13" />
              <span>{{ project.dir }}</span>
            </button>
            <button
              type="button"
              class="btn btn-ghost btn-icon btn-xs"
              title="复制路径"
              @click="handleCopyDir"
            >
              <Copy :size="12" />
            </button>
          </div>
        </div>

        <div class="hero-actions">
          <button
            type="button"
            class="btn btn-sm btn-success"
            :disabled="busyBatchKeys.has(`start:${project.id}`)"
            title="依次启动本项目所有常驻服务"
            @click="startProjectServices(project)"
          >
            <Loader2 v-if="busyBatchKeys.has(`start:${project.id}`)" :size="13" class="spin" />
            <Play v-else :size="12" />
            <span>启动服务</span>
          </button>

          <button
            type="button"
            class="btn btn-sm btn-danger"
            :disabled="busyBatchKeys.has(`stop:${project.id}`) || stats.active === 0"
            title="依次停止本项目所有运行中任务"
            @click="stopProjectTasks(project)"
          >
            <Loader2 v-if="busyBatchKeys.has(`stop:${project.id}`)" :size="13" class="spin" />
            <Square v-else :size="11" />
            <span>停止全部</span>
          </button>

          <button
            type="button"
            class="btn btn-sm"
            :disabled="detecting"
            title="重新扫描项目目录中的可运行任务"
            @click="handleRedetect"
          >
            <Loader2 v-if="detecting" :size="13" class="spin" />
            <RefreshCw v-else :size="12" />
            <span>重新识别</span>
          </button>

          <button
            type="button"
            class="btn btn-sm btn-primary"
            @click="emit('add-task', project)"
          >
            <Plus :size="13" />
            <span>新建任务</span>
          </button>
        </div>
      </div>

      <!-- Metrics & Active Ports Bar -->
      <div class="hero-metrics">
        <div class="hero-stat num">
          <Cpu :size="13" />
          <span>CPU {{ formatCpu(stats.cpu) }}</span>
        </div>
        <div class="hero-stat num">
          <HardDrive :size="13" />
          <span>内存 {{ formatMemory(stats.memory) }}</span>
        </div>
        <div class="hero-stat num">
          <Layers :size="13" />
          <span>常驻服务 {{ stats.runningServices }}/{{ stats.services }}</span>
        </div>

        <div v-if="stats.ports.length > 0" class="hero-ports">
          <button
            v-for="port in stats.ports"
            :key="port"
            type="button"
            class="port-chip num"
            :title="`打开 http://127.0.0.1:${port}`"
            @click="openPort(port)"
          >
            <span>:{{ port }}</span>
            <ExternalLink :size="10" />
          </button>
        </div>
      </div>
    </section>

    <!-- Project Sub-navigation Tabs -->
    <div class="subtabs">
      <button
        type="button"
        class="subtab-btn"
        :class="{ active: projectTab === 'tasks' }"
        @click="projectTab = 'tasks'"
      >
        <Layers :size="14" />
        <span>服务与任务</span>
        <span class="tab-count num">{{ project.tasks.length }}</span>
      </button>

      <button
        type="button"
        class="subtab-btn"
        :class="{ active: projectTab === 'env' }"
        @click="projectTab = 'env'"
      >
        <KeyRound :size="14" />
        <span>环境变量</span>
        <span class="tab-count num">{{ envCount }}</span>
      </button>

      <button
        type="button"
        class="subtab-btn"
        :class="{ active: projectTab === 'settings' }"
        @click="projectTab = 'settings'"
      >
        <Settings :size="14" />
        <span>项目设置</span>
      </button>
    </div>

    <!-- Tab 1: Services & Tasks -->
    <template v-if="projectTab === 'tasks'">
      <div v-if="project.tasks.length === 0" class="empty-state">
        <div class="empty-title">该项目还没有配置任何任务</div>
        <div class="empty-desc">你可以点击「重新识别」自动发现脚本，或手动添加常驻服务与自定义命令</div>
        <div class="empty-actions">
          <button type="button" class="btn btn-sm" :disabled="detecting" @click="handleRedetect">
            <RefreshCw :size="13" />
            <span>重新识别任务</span>
          </button>
          <button type="button" class="btn btn-sm btn-primary" @click="emit('add-task', project)">
            <Plus :size="13" />
            <span>新建任务</span>
          </button>
        </div>
      </div>

      <div v-else-if="filteredTasks.length === 0" class="empty-state">
        <div class="empty-title">当前项目中没有匹配「{{ normalizedQuery }}」的任务</div>
        <div class="empty-desc">可以清除顶部搜索词查看全部任务</div>
      </div>

      <div v-else class="tasks-sections">
        <div v-if="serviceTasks.length > 0" class="task-section">
          <div class="section-bar">
            <span class="section-heading">常驻服务</span>
            <span class="section-caption">随项目「启动服务」一键拉起 ({{ serviceTasks.length }})</span>
          </div>
          <div class="task-list">
            <TaskRow
              v-for="task in serviceTasks"
              :key="task.id"
              :project="project"
              :task="task"
              @edit="(t) => emit('edit-task', project, t)"
              @delete="handleDeleteTask"
            />
          </div>
        </div>

        <div v-if="customTasks.length > 0" class="task-section">
          <div class="section-bar">
            <span class="section-heading">自定义任务</span>
            <span class="section-caption">按需手动触发的脚本、构建或工具命令 ({{ customTasks.length }})</span>
          </div>
          <div class="task-list">
            <TaskRow
              v-for="task in customTasks"
              :key="task.id"
              :project="project"
              :task="task"
              @edit="(t) => emit('edit-task', project, t)"
              @delete="handleDeleteTask"
            />
          </div>
        </div>
      </div>
    </template>

    <!-- Tab 2: Env Editor -->
    <EnvEditor
      v-else-if="projectTab === 'env'"
      :project="project"
      :saving="savingEnv"
      :has-active-tasks="stats.active > 0"
      @save="handleSaveEnv"
      @stop-project="stopProjectTasks(project)"
    />

    <!-- Tab 3: Project Settings -->
    <section v-else class="settings-stack">
      <div class="settings-card">
        <h3 class="settings-title">基础信息</h3>

        <div class="form-field">
          <label class="form-label">项目名称</label>
          <input v-model="editName" type="text" class="input" placeholder="输入项目显示名称" />
        </div>

        <div class="form-field">
          <label class="form-label">本地工作目录</label>
          <div class="dir-input-row">
            <input v-model="editDir" type="text" class="input mono" placeholder="例如 D:\Projects\my-app" />
            <button type="button" class="btn" @click="handlePickDirInSettings">
              <FolderSearch :size="14" />
              <span>浏览目录</span>
            </button>
          </div>
        </div>

        <div class="settings-footer">
          <span v-if="stats.active > 0" class="settings-warn">
            当前有 {{ stats.active }} 个运行中任务，保存配置前请先停止项目任务
          </span>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="!settingsDirty || savingSettings || stats.active > 0"
            @click="handleSaveSettings"
          >
            <Loader2 v-if="savingSettings" :size="13" class="spin" />
            <Save v-else :size="13" />
            <span>保存更改</span>
          </button>
        </div>
      </div>

      <div class="settings-card danger-card">
        <div class="danger-info">
          <h3 class="settings-title danger-title">移除项目</h3>
          <p class="danger-desc">
            仅从 DevDeck 配置中移除该项目并停止关联进程，不会删除磁盘上的任何源代码文件。
          </p>
        </div>
        <button type="button" class="btn btn-danger" @click="removeProject(project)">
          <Trash2 :size="13" />
          <span>移除该项目</span>
        </button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.project-view {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.project-hero {
  padding: 15px 16px;
  border-radius: 11px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.hero-top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px;
}

.hero-info {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  flex: 1;
}

.hero-title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.hero-name {
  margin: 0;
  font-size: 17px;
  font-weight: 700;
  letter-spacing: -0.015em;
  color: var(--text-primary);
}

.hero-dir-row {
  display: flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
}

.dir-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  max-width: 100%;
  padding: 2px 8px;
  border-radius: 6px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-base);
  color: var(--text-secondary);
  font-size: 11.5px;
  cursor: pointer;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition: border-color 0.14s ease, color 0.14s ease;
}

.dir-chip:hover {
  border-color: var(--border-strong);
  color: var(--text-primary);
}

.hero-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  flex-shrink: 0;
}

.hero-metrics {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 14px;
  padding-top: 10px;
  border-top: 1px solid var(--border-subtle);
}

.hero-stat {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.hero-ports {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-left: auto;
}

.subtabs {
  display: flex;
  align-items: center;
  gap: 4px;
  border-bottom: 1px solid var(--border-subtle);
  padding-bottom: 0;
}

.subtab-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 8px 12px;
  border: none;
  border-bottom: 2px solid transparent;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12.5px;
  font-weight: 500;
  font-family: inherit;
  cursor: pointer;
  margin-bottom: -1px;
  transition: color 0.14s ease, border-color 0.14s ease;
}

.subtab-btn:hover {
  color: var(--text-primary);
}

.subtab-btn.active {
  color: var(--accent-text);
  border-bottom-color: var(--accent);
}

.tab-count {
  font-size: 10.5px;
  padding: 0 6px;
  height: 17px;
  line-height: 17px;
  border-radius: 999px;
  background: var(--bg-elevated);
  color: var(--text-muted);
}

.subtab-btn.active .tab-count {
  background: var(--accent-soft);
  color: var(--accent-text);
}

.tasks-sections {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.task-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.section-bar {
  display: flex;
  align-items: baseline;
  gap: 8px;
}

.section-heading {
  font-size: 12.5px;
  font-weight: 700;
  color: var(--text-primary);
}

.section-caption {
  font-size: 11.5px;
  color: var(--text-muted);
}

.task-list {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.empty-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 4px;
}

.settings-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
  max-width: 680px;
}

.settings-card {
  padding: 16px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
}

.settings-title {
  margin: 0 0 12px;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.dir-input-row {
  display: flex;
  gap: 8px;
}

.settings-footer {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 12px;
  padding-top: 4px;
}

.settings-warn {
  margin-right: auto;
  font-size: 11.5px;
  color: var(--amber-text);
}

.danger-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  border-color: rgba(244, 63, 94, 0.25);
}

.danger-title {
  color: var(--rose-text);
  margin-bottom: 4px;
}

.danger-desc {
  margin: 0;
  font-size: 12px;
  color: var(--text-secondary);
}
</style>
