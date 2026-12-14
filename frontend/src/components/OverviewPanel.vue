<script setup lang="ts">
import { computed } from 'vue'
import {
  Activity,
  ChevronRight,
  Cpu,
  ExternalLink,
  FolderOpen,
  FolderPlus,
  Globe,
  HardDrive,
  Layers,
  Loader2,
  Play,
  Square,
} from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'
import type { Project, Task } from '../types/devdeck'
import { formatCpu, formatMemory, shortenPath } from '../utils/format'
import Sparkline from './Sparkline.vue'
import TaskRow from './TaskRow.vue'

const emit = defineEmits<{
  (e: 'add-project'): void
}>()

const {
  projects,
  globalStats,
  metricsHistory,
  normalizedQuery,
  busyBatchKeys,
  selectedProjectId,
  projectTab,
  getProjectStats,
  taskMatchesQuery,
  projectMatchesQuery,
  startProjectServices,
  stopProjectTasks,
  openDir,
  openPort,
} = useDevDeck()

const cpuSeries = computed(() => metricsHistory.value.map((m) => m.cpu))
const memSeries = computed(() => metricsHistory.value.map((m) => m.memory))

const visibleGroups = computed(() => {
  const q = normalizedQuery.value
  const list: Array<{ project: Project; tasks: Task[] }> = []
  for (const p of projects.value) {
    if (!projectMatchesQuery(p, q)) continue
    const tasks = q
      ? p.tasks.filter((t) => taskMatchesQuery(p, t, q))
      : p.tasks
    // If query matches project name/dir directly, still show all its tasks
    const displayTasks = tasks.length > 0 ? tasks : p.tasks
    list.push({ project: p, tasks: displayTasks })
  }
  return list
})

function enterProject(projectId: string) {
  selectedProjectId.value = projectId
  projectTab.value = 'tasks'
}
</script>

<template>
  <div class="overview">
    <!-- KPI Metrics Grid -->
    <section class="kpi-grid">
      <div class="kpi-card">
        <div class="kpi-head">
          <span class="kpi-label">本地项目</span>
          <Layers :size="15" class="kpi-icon accent" />
        </div>
        <div class="kpi-value num">{{ globalStats.projectCount }}</div>
        <div class="kpi-sub num">
          共 {{ globalStats.totalTasks }} 个任务 · {{ globalStats.totalServices }} 个常驻服务
        </div>
      </div>

      <div class="kpi-card">
        <div class="kpi-head">
          <span class="kpi-label">服务运行状态</span>
          <Activity :size="15" class="kpi-icon emerald" />
        </div>
        <div class="kpi-value num">
          <span class="val-emerald">{{ globalStats.active }}</span>
          <span class="val-slash">/ {{ globalStats.totalServices }}</span>
        </div>
        <div class="kpi-sub">
          <span v-if="globalStats.failed > 0" class="sub-failed">
            {{ globalStats.failed }} 个异常失败
          </span>
          <span v-else>所有活跃进程状态正常</span>
        </div>
      </div>

      <div class="kpi-card">
        <div class="kpi-head">
          <span class="kpi-label">实时 CPU 合计</span>
          <Cpu :size="15" class="kpi-icon sky" />
        </div>
        <div class="kpi-metric-row">
          <div class="kpi-value num">{{ formatCpu(globalStats.cpu) }}</div>
          <Sparkline :values="cpuSeries" color="var(--sky)" :min-max="20" :width="96" :height="26" />
        </div>
        <div class="kpi-sub">每 2 秒自动采集进程占用</div>
      </div>

      <div class="kpi-card">
        <div class="kpi-head">
          <span class="kpi-label">实时内存合计</span>
          <HardDrive :size="15" class="kpi-icon accent" />
        </div>
        <div class="kpi-metric-row">
          <div class="kpi-value num">{{ formatMemory(globalStats.memory) }}</div>
          <Sparkline :values="memSeries" color="var(--accent)" :min-max="128" :width="96" :height="26" />
        </div>
        <div class="kpi-sub">活跃本地服务总内存占用</div>
      </div>
    </section>

    <!-- Active Listening Ports Strip -->
    <section v-if="globalStats.activePorts.length > 0" class="ports-banner">
      <div class="ports-banner-title">
        <Globe :size="14" />
        <span>活跃监听端口 ({{ globalStats.activePorts.length }})</span>
      </div>
      <div class="ports-banner-list">
        <button
          v-for="item in globalStats.activePorts"
          :key="`${item.taskId}-${item.port}`"
          type="button"
          class="port-chip num"
          :title="`${item.projectName} · ${item.taskName} — 点击在浏览器打开`"
          @click="openPort(item.port)"
        >
          <span class="port-num">:{{ item.port }}</span>
          <span class="port-owner">{{ item.taskName }}</span>
          <ExternalLink :size="10" />
        </button>
      </div>
    </section>

    <!-- Empty Workbench Onboarding -->
    <div v-if="projects.length === 0" class="empty-state">
      <div class="empty-icon">
        <FolderPlus :size="22" />
      </div>
      <div class="empty-title">欢迎使用 DevDeck 本地工作台</div>
      <div class="empty-desc">
        添加本地项目目录，自动识别前端/后端服务与自定义脚本，统一管理进程启停、实时日志、端口跳转与环境变量。
      </div>
      <button type="button" class="btn btn-primary" @click="emit('add-project')">
        <FolderPlus :size="14" />
        <span>添加第一个本地项目</span>
      </button>
    </div>

    <!-- Search No Match -->
    <div v-else-if="visibleGroups.length === 0" class="empty-state">
      <div class="empty-title">未找到匹配「{{ normalizedQuery }}」的项目或任务</div>
      <div class="empty-desc">可以按项目名称、目录路径、任务名、命令或监听端口进行检索</div>
    </div>

    <!-- Grouped Projects & Tasks -->
    <section v-else class="groups-stack">
      <div v-for="group in visibleGroups" :key="group.project.id" class="project-group">
        <div class="group-header">
          <div class="group-title-area" @click="enterProject(group.project.id)">
            <span class="group-name">{{ group.project.name }}</span>
            <span class="group-dir mono" :title="group.project.dir">
              {{ shortenPath(group.project.dir, 46) }}
            </span>
            <ChevronRight :size="14" class="group-arrow" />
          </div>

          <div class="group-meta">
            <span v-if="getProjectStats(group.project).active > 0" class="group-usage num">
              {{ formatCpu(getProjectStats(group.project).cpu) }} ·
              {{ formatMemory(getProjectStats(group.project).memory) }}
            </span>

            <button
              type="button"
              class="btn btn-ghost btn-xs"
              title="打开项目目录"
              @click="openDir(group.project.dir)"
            >
              <FolderOpen :size="12" />
              <span>目录</span>
            </button>

            <button
              type="button"
              class="btn btn-xs btn-success"
              :disabled="busyBatchKeys.has(`start:${group.project.id}`)"
              title="启动该项目全部常驻服务"
              @click="startProjectServices(group.project)"
            >
              <Loader2 v-if="busyBatchKeys.has(`start:${group.project.id}`)" :size="11" class="spin" />
              <Play v-else :size="11" />
              <span>启动服务</span>
            </button>

            <button
              v-if="getProjectStats(group.project).active > 0"
              type="button"
              class="btn btn-xs btn-danger"
              :disabled="busyBatchKeys.has(`stop:${group.project.id}`)"
              title="停止该项目全部运行中任务"
              @click="stopProjectTasks(group.project)"
            >
              <Loader2 v-if="busyBatchKeys.has(`stop:${group.project.id}`)" :size="11" class="spin" />
              <Square v-else :size="10" />
              <span>停止</span>
            </button>
          </div>
        </div>

        <div v-if="group.tasks.length === 0" class="group-empty-tasks">
          该项目暂无任务，点击项目名进入配置添加服务或脚本。
        </div>
        <div v-else class="group-tasks">
          <TaskRow
            v-for="task in group.tasks"
            :key="task.id"
            :project="group.project"
            :task="task"
            :editable="false"
          />
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.overview {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.kpi-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 12px;
}

@media (max-width: 980px) {
  .kpi-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

.kpi-card {
  padding: 13px 14px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.kpi-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.kpi-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--text-secondary);
}

.kpi-icon.accent {
  color: var(--accent-text);
}

.kpi-icon.emerald {
  color: var(--emerald-text);
}

.kpi-icon.sky {
  color: var(--sky-text);
}

.kpi-metric-row {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 8px;
}

.kpi-value {
  font-size: 21px;
  font-weight: 700;
  letter-spacing: -0.02em;
  color: var(--text-primary);
  line-height: 1.15;
}

.val-emerald {
  color: var(--emerald-text);
}

.val-slash {
  font-size: 13px;
  font-weight: 500;
  color: var(--text-muted);
  margin-left: 3px;
}

.kpi-sub {
  font-size: 11px;
  color: var(--text-muted);
}

.sub-failed {
  color: var(--rose-text);
  font-weight: 500;
}

.ports-banner {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
  padding: 10px 13px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
}

.ports-banner-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  font-weight: 600;
  color: var(--text-secondary);
  flex-shrink: 0;
}

.ports-banner-list {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.port-owner {
  opacity: 0.78;
  font-weight: 400;
  max-width: 110px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.groups-stack {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.project-group {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.group-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  padding: 2px 2px;
}

.group-title-area {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  cursor: pointer;
  min-width: 0;
}

.group-name {
  font-size: 13.5px;
  font-weight: 700;
  color: var(--text-primary);
}

.group-title-area:hover .group-name {
  color: var(--accent-text);
}

.group-dir {
  font-size: 11px;
  color: var(--text-muted);
}

.group-arrow {
  color: var(--text-muted);
}

.group-meta {
  display: flex;
  align-items: center;
  gap: 6px;
}

.group-usage {
  font-size: 11px;
  color: var(--text-muted);
  margin-right: 4px;
}

.group-tasks {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.group-empty-tasks {
  padding: 14px;
  border-radius: 9px;
  border: 1px dashed var(--border-default);
  color: var(--text-muted);
  font-size: 12px;
}
</style>
