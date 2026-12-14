<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  AlertCircle,
  Cpu,
  ExternalLink,
  HardDrive,
  Loader2,
  Maximize2,
  Play,
  RotateCw,
  Search,
  Square,
  Terminal,
  X,
} from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'
import type { Project, Task } from '../types/devdeck'
import { formatCpu, formatDuration, formatMemory } from '../utils/format'

const {
  projects,
  globalStats,
  busyTaskIds,
  busyBatchKeys,
  getRun,
  runTask,
  stopTask,
  restartTask,
  startAllServices,
  stopAllRunning,
  openPort,
  setCompactMode,
  openLogsFromCompact,
} = useDevDeck()

const compactQuery = ref('')
const onlyActive = ref(false)

interface FlatTaskRow {
  project: Project
  task: Task
  priority: number
}

const flatTasks = computed<FlatTaskRow[]>(() => {
  const q = compactQuery.value.trim().toLowerCase()
  const rows: FlatTaskRow[] = []

  for (const p of projects.value) {
    for (const t of p.tasks) {
      const r = getRun(t.id)
      const active = r.status === 'running' || r.status === 'starting'
      if (onlyActive.value && !active && r.status !== 'failed') continue

      if (q) {
        const hit =
          t.name.toLowerCase().includes(q) ||
          p.name.toLowerCase().includes(q) ||
          t.command.toLowerCase().includes(q) ||
          r.ports.some((port) => String(port).includes(q))
        if (!hit) continue
      }

      let priority = 4
      if (r.status === 'running') priority = 0
      else if (r.status === 'starting') priority = 1
      else if (r.status === 'failed') priority = 2
      else if (t.service) priority = 3

      rows.push({ project: p, task: t, priority })
    }
  }

  return rows.sort((a, b) => a.priority - b.priority)
})
</script>

<template>
  <div class="compact-shell">
    <!-- Draggable Compact Header -->
    <header class="compact-header wails-drag">
      <div class="compact-brand">
        <span class="compact-dot" :class="{ active: globalStats.active > 0 }" />
        <span class="compact-title">DevDeck</span>
        <span class="compact-stat num">
          {{ globalStats.active }}/{{ globalStats.totalServices }}
        </span>
      </div>

      <div class="compact-head-actions wails-no-drag">
        <button
          type="button"
          class="btn btn-icon btn-xs btn-success"
          :disabled="busyBatchKeys.has('start:all')"
          title="启动全部常驻服务"
          @click="startAllServices"
        >
          <Loader2 v-if="busyBatchKeys.has('start:all')" :size="11" class="spin" />
          <Play v-else :size="11" />
        </button>

        <button
          type="button"
          class="btn btn-icon btn-xs btn-danger"
          :disabled="busyBatchKeys.has('stop:all') || globalStats.active === 0"
          title="停止全部运行中任务"
          @click="stopAllRunning"
        >
          <Loader2 v-if="busyBatchKeys.has('stop:all')" :size="11" class="spin" />
          <Square v-else :size="10" />
        </button>

        <button
          type="button"
          class="btn btn-xs expand-btn"
          title="恢复完整工作台"
          @click="setCompactMode(false)"
        >
          <Maximize2 :size="11" />
          <span>展开</span>
        </button>
      </div>
    </header>

    <!-- Resource + Filter Bar -->
    <div class="compact-subbar">
      <div class="compact-search">
        <Search :size="11" class="c-search-ic" />
        <input
          v-model="compactQuery"
          type="text"
          class="c-search-input"
          placeholder="筛选服务或端口…"
        />
        <button
          v-if="compactQuery"
          type="button"
          class="c-search-clear"
          @click="compactQuery = ''"
        >
          <X :size="11" />
        </button>
      </div>

      <button
        type="button"
        class="filter-chip"
        :class="{ active: onlyActive }"
        title="仅查看运行中或异常任务"
        @click="onlyActive = !onlyActive"
      >
        仅活跃
      </button>
    </div>

    <!-- Dense Task List -->
    <div class="compact-list">
      <div v-if="flatTasks.length === 0" class="compact-empty">
        <span v-if="projects.length === 0">暂无项目，展开工作台添加</span>
        <span v-else-if="onlyActive">当前没有运行中或异常任务</span>
        <span v-else>无匹配的服务或任务</span>
      </div>

      <div
        v-for="{ project, task } in flatTasks"
        :key="task.id"
        class="compact-row"
        :class="`row-${getRun(task.id).status}`"
      >
        <div class="compact-row-left">
          <span class="status-dot" :class="getRun(task.id).status" />
          <div class="compact-row-info">
            <div class="compact-row-top">
              <span class="c-task-name" :title="`${project.name} · ${task.name}`">
                {{ task.name }}
              </span>
              <span class="c-proj-name">{{ project.name }}</span>
            </div>

            <div class="compact-row-meta num">
              <template v-if="getRun(task.id).status === 'running' || getRun(task.id).status === 'starting'">
                <span>{{ formatCpu(getRun(task.id).cpu) }}</span>
                <span>·</span>
                <span>{{ formatMemory(getRun(task.id).memory) }}</span>
                <span>·</span>
                <span>{{ formatDuration(getRun(task.id).seconds) }}</span>
              </template>
              <span
                v-else-if="getRun(task.id).error"
                class="c-err"
                :title="getRun(task.id).error"
              >
                <AlertCircle :size="10" />
                <span>{{ getRun(task.id).error }}</span>
              </span>
              <span v-else class="c-muted">
                {{ task.service ? '常驻服务 · 已停止' : '自定义任务' }}
              </span>

              <button
                v-for="port in getRun(task.id).ports"
                :key="port"
                type="button"
                class="c-port-chip"
                :title="`打开 :${port}`"
                @click="openPort(port)"
              >
                :{{ port }}
                <ExternalLink :size="9" />
              </button>
            </div>
          </div>
        </div>

        <div class="compact-row-actions">
          <button
            v-if="getRun(task.id).status !== 'running' && getRun(task.id).status !== 'starting'"
            type="button"
            class="btn btn-icon btn-xs btn-success"
            :disabled="busyTaskIds.has(task.id)"
            title="启动"
            @click="runTask(project.id, task.id)"
          >
            <Loader2 v-if="busyTaskIds.has(task.id)" :size="11" class="spin" />
            <Play v-else :size="11" />
          </button>

          <template v-else>
            <button
              type="button"
              class="btn btn-icon btn-xs"
              :disabled="busyTaskIds.has(task.id)"
              title="重启"
              @click="restartTask(project.id, task.id)"
            >
              <Loader2 v-if="busyTaskIds.has(task.id)" :size="11" class="spin" />
              <RotateCw v-else :size="11" />
            </button>
            <button
              type="button"
              class="btn btn-icon btn-xs btn-danger"
              :disabled="busyTaskIds.has(task.id)"
              title="停止"
              @click="stopTask(task.id)"
            >
              <Square :size="10" />
            </button>
          </template>

          <button
            type="button"
            class="btn btn-ghost btn-icon btn-xs"
            title="展开并查看日志"
            @click="openLogsFromCompact(task.id)"
          >
            <Terminal :size="11" />
          </button>
        </div>
      </div>
    </div>

    <!-- Compact Footer -->
    <footer class="compact-footer num">
      <div class="compact-foot-metrics">
        <span class="cf-item">
          <Cpu :size="11" />
          {{ formatCpu(globalStats.cpu) }}
        </span>
        <span class="cf-item">
          <HardDrive :size="11" />
          {{ formatMemory(globalStats.memory) }}
        </span>
      </div>
      <span class="cf-hotkey">Ctrl+Alt+D</span>
    </footer>
  </div>
</template>

<style scoped>
.compact-shell {
  width: 100%;
  height: 100%;
  display: flex;
  flex-direction: column;
  background: var(--bg-base);
  color: var(--text-primary);
  overflow: hidden;
  border: 1px solid var(--border-default);
}

.compact-header {
  height: 36px;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 0 9px;
  background: var(--bg-sidebar);
  border-bottom: 1px solid var(--border-subtle);
}

.compact-brand {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.compact-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--text-muted);
}

.compact-dot.active {
  background: var(--emerald);
  box-shadow: 0 0 0 3px var(--emerald-soft);
}

.compact-title {
  font-size: 12.5px;
  font-weight: 700;
  letter-spacing: -0.01em;
}

.compact-stat {
  font-size: 10.5px;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--bg-surface);
  color: var(--text-secondary);
  border: 1px solid var(--border-subtle);
}

.compact-head-actions {
  display: flex;
  align-items: center;
  gap: 4px;
}

.expand-btn {
  padding: 0 7px;
}

.compact-subbar {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 8px;
  border-bottom: 1px solid var(--border-subtle);
  background: var(--bg-base);
}

.compact-search {
  position: relative;
  flex: 1;
  display: flex;
  align-items: center;
}

.c-search-ic {
  position: absolute;
  left: 7px;
  color: var(--text-muted);
  pointer-events: none;
}

.c-search-input {
  width: 100%;
  height: 24px;
  padding: 0 22px 0 22px;
  border-radius: 5px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-input);
  color: var(--text-primary);
  font-size: 11px;
  font-family: inherit;
  outline: none;
}

.c-search-input:focus {
  border-color: var(--accent);
}

.c-search-clear {
  position: absolute;
  right: 4px;
  border: none;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
  display: flex;
  align-items: center;
  padding: 2px;
}

.filter-chip {
  height: 24px;
  padding: 0 7px;
  border-radius: 5px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-surface);
  color: var(--text-secondary);
  font-size: 10.5px;
  font-family: inherit;
  cursor: pointer;
  white-space: nowrap;
}

.filter-chip.active {
  background: var(--accent-soft);
  border-color: rgba(99, 102, 241, 0.4);
  color: var(--accent-text);
  font-weight: 600;
}

.compact-list {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 6px 8px;
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.compact-empty {
  padding: 22px 10px;
  text-align: center;
  font-size: 11.5px;
  color: var(--text-muted);
}

.compact-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 8px;
  border-radius: 8px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
}

.compact-row.row-running {
  border-left: 2.5px solid var(--emerald);
}

.compact-row.row-starting {
  border-left: 2.5px solid var(--amber);
}

.compact-row.row-failed {
  border-left: 2.5px solid var(--rose);
}

.compact-row-left {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  flex: 1;
}

.compact-row-info {
  min-width: 0;
  flex: 1;
}

.compact-row-top {
  display: flex;
  align-items: baseline;
  gap: 5px;
  min-width: 0;
}

.c-task-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.c-proj-name {
  font-size: 10.5px;
  color: var(--text-muted);
  flex-shrink: 0;
  max-width: 150px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.compact-row-meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  margin-top: 2px;
  font-size: 11px;
  color: var(--text-secondary);
}

.c-muted {
  color: var(--text-muted);
}

.c-err {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  color: var(--rose-text);
  max-width: 360px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.c-port-chip {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  height: 16px;
  padding: 0 4px;
  border-radius: 4px;
  border: 1px solid rgba(56, 189, 248, 0.28);
  background: var(--sky-soft);
  color: var(--sky-text);
  font-size: 10px;
  cursor: pointer;
}

.c-port-chip:hover {
  background: rgba(56, 189, 248, 0.26);
}

.compact-row-actions {
  display: flex;
  align-items: center;
  gap: 3px;
  flex-shrink: 0;
}

.compact-footer {
  height: 26px;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 9px;
  background: var(--bg-sidebar);
  border-top: 1px solid var(--border-subtle);
  font-size: 10.5px;
  color: var(--text-muted);
}

.compact-foot-metrics {
  display: flex;
  align-items: center;
  gap: 10px;
}

.cf-item {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.cf-hotkey {
  font-family: 'Cascadia Code', Consolas, monospace;
  font-size: 10px;
  opacity: 0.85;
}
</style>
