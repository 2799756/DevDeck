<script setup lang="ts">
import { computed } from 'vue'
import {
  AlertCircle,
  Clock,
  Copy,
  Cpu,
  ExternalLink,
  HardDrive,
  Loader2,
  Pencil,
  Play,
  RotateCw,
  Square,
  Terminal,
  Trash2,
} from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'
import { useToast } from '../composables/useToast'
import type { Project, Task } from '../types/devdeck'
import {
  copyToClipboard,
  formatCpu,
  formatDuration,
  formatMemory,
  getStatusLabel,
} from '../utils/format'

const props = withDefaults(
  defineProps<{
    project: Project
    task: Task
    showProjectName?: boolean
    editable?: boolean
  }>(),
  {
    showProjectName: false,
    editable: true,
  }
)

const emit = defineEmits<{
  (e: 'edit', task: Task): void
  (e: 'delete', task: Task): void
}>()

const {
  getRun,
  busyTaskIds,
  activeLogTaskId,
  logDrawerOpen,
  runTask,
  stopTask,
  restartTask,
  openLogs,
  openPort,
} = useDevDeck()

const toast = useToast()

const run = computed(() => getRun(props.task.id))
const isBusy = computed(() => busyTaskIds.value.has(props.task.id))
const isActive = computed(() => run.value.status === 'running' || run.value.status === 'starting')
const isLogFocused = computed(() => logDrawerOpen.value && activeLogTaskId.value === props.task.id)

async function handleCopyCmd() {
  const ok = await copyToClipboard(props.task.command)
  if (ok) toast.info('已复制命令')
}
</script>

<template>
  <div
    class="task-card"
    :class="[
      `state-${run.status}`,
      { 'log-focused': isLogFocused },
    ]"
  >
    <div class="task-top">
      <div class="task-left">
        <span class="status-dot" :class="run.status" />
        <div class="task-identity">
          <div class="task-title-line">
            <span v-if="showProjectName" class="task-project-chip">{{ project.name }}</span>
            <span class="task-name">{{ task.name }}</span>
            <span class="badge" :class="`badge-${run.status}`">
              {{ getStatusLabel(run.status) }}
            </span>
            <span v-if="task.service" class="badge badge-service">常驻服务</span>
            <span v-else class="badge badge-task">自定义任务</span>
          </div>

          <div class="task-cmd-line">
            <code class="task-cmd mono" :title="task.command">{{ task.command || '（未设置命令）' }}</code>
            <button
              v-if="task.command"
              type="button"
              class="copy-cmd-btn"
              title="复制命令"
              @click="handleCopyCmd"
            >
              <Copy :size="11" />
            </button>
          </div>
        </div>
      </div>

      <div class="task-controls">
        <button
          v-if="!isActive"
          type="button"
          class="btn btn-sm btn-success"
          :disabled="isBusy || !task.command"
          title="运行此任务"
          @click="runTask(project.id, task.id)"
        >
          <Loader2 v-if="isBusy" :size="13" class="spin" />
          <Play v-else :size="12" />
          <span>启动</span>
        </button>

        <template v-else>
          <button
            type="button"
            class="btn btn-sm"
            :disabled="isBusy"
            title="重启任务"
            @click="restartTask(project.id, task.id)"
          >
            <Loader2 v-if="isBusy" :size="13" class="spin" />
            <RotateCw v-else :size="12" />
            <span>重启</span>
          </button>

          <button
            type="button"
            class="btn btn-sm btn-danger"
            :disabled="isBusy"
            title="停止任务"
            @click="stopTask(task.id)"
          >
            <Square :size="11" />
            <span>停止</span>
          </button>
        </template>

        <button
          type="button"
          class="btn btn-sm"
          :class="{ 'btn-active-log': isLogFocused }"
          title="查看实时日志"
          @click="openLogs(task.id)"
        >
          <Terminal :size="12" />
          <span>日志</span>
        </button>

        <template v-if="editable">
          <button
            type="button"
            class="btn btn-ghost btn-icon btn-sm"
            title="编辑任务"
            @click="emit('edit', task)"
          >
            <Pencil :size="12" />
          </button>
          <button
            type="button"
            class="btn btn-ghost btn-icon btn-sm delete-btn"
            title="删除任务"
            @click="emit('delete', task)"
          >
            <Trash2 :size="12" />
          </button>
        </template>
      </div>
    </div>

    <!-- Live Metrics & Ports Strip -->
    <div v-if="isActive || run.ports.length > 0" class="task-metrics">
      <div v-if="run.pid > 0" class="metric-item num">
        <span class="metric-k">PID</span>
        <span class="metric-v mono">{{ run.pid }}</span>
      </div>

      <div class="metric-item num">
        <Cpu :size="12" class="metric-ic" />
        <span class="metric-v">{{ formatCpu(run.cpu) }}</span>
        <span class="mini-bar">
          <span class="mini-bar-fill cpu" :style="{ width: `${Math.min(100, run.cpu)}%` }" />
        </span>
      </div>

      <div class="metric-item num">
        <HardDrive :size="12" class="metric-ic" />
        <span class="metric-v">{{ formatMemory(run.memory) }}</span>
      </div>

      <div class="metric-item num">
        <Clock :size="12" class="metric-ic" />
        <span class="metric-v">{{ formatDuration(run.seconds) }}</span>
      </div>

      <div v-if="run.ports.length > 0" class="ports-group">
        <button
          v-for="port in run.ports"
          :key="port"
          type="button"
          class="port-chip num"
          :title="`在浏览器打开 http://127.0.0.1:${port}`"
          @click="openPort(port)"
        >
          <span>:{{ port }}</span>
          <ExternalLink :size="10" />
        </button>
      </div>
    </div>

    <!-- Error Banner -->
    <div v-if="run.error" class="task-error">
      <AlertCircle :size="13" class="err-icon" />
      <span class="err-text mono selectable">{{ run.error }}</span>
      <button type="button" class="err-log-link" @click="openLogs(task.id)">查看日志</button>
    </div>
  </div>
</template>

<style scoped>
.task-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 11px 13px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  transition: border-color 0.14s ease, background 0.14s ease, box-shadow 0.14s ease;
}

.task-card:hover {
  border-color: var(--border-default);
}

.task-card.state-running {
  border-left: 3px solid var(--emerald);
}

.task-card.state-starting {
  border-left: 3px solid var(--amber);
}

.task-card.state-failed {
  border-left: 3px solid var(--rose);
}

.task-card.log-focused {
  border-color: rgba(99, 102, 241, 0.45);
  box-shadow: 0 0 0 1px rgba(99, 102, 241, 0.2);
}

.task-top {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

.task-left {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  min-width: 0;
  flex: 1;
}

.task-left .status-dot {
  margin-top: 6px;
}

.task-identity {
  min-width: 0;
  flex: 1;
}

.task-title-line {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.task-project-chip {
  font-size: 11px;
  font-weight: 600;
  color: var(--text-secondary);
  background: var(--bg-elevated);
  border: 1px solid var(--border-subtle);
  padding: 0 6px;
  border-radius: 4px;
  line-height: 18px;
}

.task-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.task-cmd-line {
  display: flex;
  align-items: center;
  gap: 5px;
  margin-top: 4px;
  min-width: 0;
}

.task-cmd {
  font-size: 11.5px;
  color: var(--text-secondary);
  background: var(--bg-base);
  border: 1px solid var(--border-subtle);
  padding: 2px 7px;
  border-radius: 5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 100%;
}

.copy-cmd-btn {
  width: 20px;
  height: 20px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--text-muted);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  flex-shrink: 0;
  opacity: 0;
  transition: opacity 0.12s ease, background 0.12s ease, color 0.12s ease;
}

.task-card:hover .copy-cmd-btn {
  opacity: 1;
}

.copy-cmd-btn:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.task-controls {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
}

.btn-active-log {
  background: var(--accent-soft);
  border-color: rgba(99, 102, 241, 0.36);
  color: var(--accent-text);
}

.delete-btn:hover:not(:disabled) {
  color: var(--rose-text);
  background: var(--rose-soft);
}

.task-metrics {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  padding-top: 7px;
  border-top: 1px dashed var(--border-subtle);
  font-size: 11.5px;
  color: var(--text-secondary);
}

.metric-item {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}

.metric-k {
  color: var(--text-muted);
  font-size: 10.5px;
  font-weight: 600;
}

.metric-v {
  color: var(--text-primary);
  font-weight: 500;
}

.metric-ic {
  color: var(--text-muted);
}

.mini-bar {
  width: 36px;
  height: 4px;
  border-radius: 999px;
  background: var(--bg-hover);
  overflow: hidden;
}

.mini-bar-fill {
  display: block;
  height: 100%;
  border-radius: 999px;
  transition: width 0.35s ease;
}

.mini-bar-fill.cpu {
  background: linear-gradient(90deg, var(--emerald), var(--sky));
}

.ports-group {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 5px;
  margin-left: auto;
}

.task-error {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 6px 9px;
  border-radius: 7px;
  background: var(--rose-soft);
  border: 1px solid rgba(244, 63, 94, 0.22);
  color: var(--rose-text);
  font-size: 11.5px;
}

.err-icon {
  flex-shrink: 0;
}

.err-text {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.err-log-link {
  flex-shrink: 0;
  border: none;
  background: transparent;
  color: var(--rose-text);
  font-size: 11.5px;
  font-weight: 600;
  text-decoration: underline;
  cursor: pointer;
  padding: 0 2px;
}
</style>
