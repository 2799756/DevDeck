<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  ArrowDown,
  ChevronDown,
  ChevronUp,
  Copy,
  Eraser,
  Filter,
  Loader2,
  Play,
  RotateCw,
  Search,
  Square,
  Terminal,
  WrapText,
  X,
} from 'lucide-vue-next'
import { devdeckApi } from '../api/wails'
import { useDevDeck } from '../composables/useDevDeck'
import { useToast } from '../composables/useToast'
import { copyToClipboard, extractErrorMessage, parseAnsiLine } from '../utils/format'

const LOG_POLL_MS = 1500
const MAX_RENDER_LINES = 2500

const {
  projects,
  activeLogTaskId,
  logDrawerOpen,
  busyTaskIds,
  getRun,
  findTaskWithProject,
  runTask,
  stopTask,
  restartTask,
  closeLogs,
} = useDevDeck()

const toast = useToast()

const drawerHeight = ref(260)
const isMaximized = ref(false)
const rawLogs = ref('')
const logLoading = ref(false)
const logSearch = ref('')
const onlyMatches = ref(false)
const wrapLines = ref(true)
const autoScroll = ref(true)
const logContainerRef = ref<HTMLElement | null>(null)

let logPollTimer: number | null = null
let logFetchInFlight = false
let resizing = false
let resizeStartY = 0
let resizeStartH = 260

const activePair = computed(() => {
  if (!activeLogTaskId.value) return null
  return findTaskWithProject(activeLogTaskId.value)
})

const activeRun = computed(() => {
  return activeLogTaskId.value ? getRun(activeLogTaskId.value) : null
})

const isBusy = computed(() => {
  return activeLogTaskId.value ? busyTaskIds.value.has(activeLogTaskId.value) : false
})

const isRunning = computed(() => {
  const st = activeRun.value?.status
  return st === 'running' || st === 'starting'
})

// Quick switcher tabs: all running/starting/failed tasks + currently selected task
const switcherTasks = computed(() => {
  const items: Array<{ id: string; label: string; project: string; status: string }> = []
  const seen = new Set<string>()
  for (const p of projects.value) {
    for (const t of p.tasks) {
      const r = getRun(t.id)
      if (r.status === 'running' || r.status === 'starting' || r.status === 'failed' || t.id === activeLogTaskId.value) {
        seen.add(t.id)
        items.push({ id: t.id, label: t.name, project: p.name, status: r.status })
      }
    }
  }
  if (activeLogTaskId.value && !seen.has(activeLogTaskId.value) && activePair.value) {
    items.unshift({
      id: activePair.value.task.id,
      label: activePair.value.task.name,
      project: activePair.value.project.name,
      status: getRun(activePair.value.task.id).status,
    })
  }
  return items
})

const parsedLines = computed(() => {
  if (!rawLogs.value) return []
  const split = rawLogs.value.replace(/\r\n/g, '\n').split('\n')
  // Remove trailing empty line caused by final newline
  if (split.length > 0 && split[split.length - 1] === '') {
    split.pop()
  }
  const startIdx = Math.max(0, split.length - MAX_RENDER_LINES)
  const slice = split.slice(startIdx)
  return slice.map((line, i) => parseAnsiLine(line, startIdx + i + 1))
})

const queryLower = computed(() => logSearch.value.trim().toLowerCase())

const matchCount = computed(() => {
  const q = queryLower.value
  if (!q) return 0
  return parsedLines.value.filter((l) => l.plain.toLowerCase().includes(q)).length
})

const visibleLines = computed(() => {
  const q = queryLower.value
  if (!q || !onlyMatches.value) return parsedLines.value
  return parsedLines.value.filter((l) => l.plain.toLowerCase().includes(q))
})

function scrollToBottom() {
  nextTick(() => {
    const el = logContainerRef.value
    if (!el) return
    el.scrollTop = el.scrollHeight
  })
}

function onLogScroll() {
  const el = logContainerRef.value
  if (!el) return
  const distFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
  autoScroll.value = distFromBottom < 28
}

function resumeAutoScroll() {
  autoScroll.value = true
  scrollToBottom()
}

async function fetchLogs(isInitial = false) {
  const tid = activeLogTaskId.value
  if (!tid || !logDrawerOpen.value) return
  if (logFetchInFlight && !isInitial) return
  logFetchInFlight = true
  if (isInitial) logLoading.value = true
  try {
    const content = await devdeckApi.logs(tid)
    // Ignore stale response if user switched task while awaiting
    if (activeLogTaskId.value !== tid) return
    const changed = content !== rawLogs.value
    rawLogs.value = content
    if (changed && autoScroll.value) {
      scrollToBottom()
    }
  } catch (err) {
    if (isInitial) {
      toast.error('获取日志失败', extractErrorMessage(err))
    }
  } finally {
    logLoading.value = false
    logFetchInFlight = false
  }
}

function stopLogPolling() {
  if (logPollTimer !== null) {
    window.clearInterval(logPollTimer)
    logPollTimer = null
  }
}

function startLogPolling() {
  stopLogPolling()
  if (!logDrawerOpen.value || !activeLogTaskId.value) return
  fetchLogs(true)
  logPollTimer = window.setInterval(() => {
    fetchLogs(false)
  }, LOG_POLL_MS)
}

watch(
  () => [logDrawerOpen.value, activeLogTaskId.value],
  ([open, tid]) => {
    if (open && tid) {
      rawLogs.value = ''
      autoScroll.value = true
      startLogPolling()
    } else {
      stopLogPolling()
    }
  },
  { immediate: true }
)

async function handleClearLogs() {
  const tid = activeLogTaskId.value
  if (!tid) return
  try {
    await devdeckApi.clear(tid)
    rawLogs.value = ''
    toast.info('已清空日志')
  } catch (err) {
    toast.error('清空日志失败', extractErrorMessage(err))
  }
}

async function handleCopyLogs() {
  if (!rawLogs.value) {
    toast.info('当前暂无可复制的日志')
    return
  }
  const plainText = parsedLines.value.map((l) => l.plain).join('\n')
  const ok = await copyToClipboard(plainText)
  if (ok) toast.success('已复制日志到剪贴板')
}

function startResize(e: MouseEvent) {
  if (isMaximized.value) return
  resizing = true
  resizeStartY = e.clientY
  resizeStartH = drawerHeight.value
  document.body.style.cursor = 'ns-resize'
}

function onMouseMove(e: MouseEvent) {
  if (!resizing) return
  const delta = resizeStartY - e.clientY
  const maxH = Math.max(220, window.innerHeight - 180)
  drawerHeight.value = Math.min(maxH, Math.max(150, resizeStartH + delta))
}

function onMouseUp() {
  if (!resizing) return
  resizing = false
  document.body.style.cursor = ''
}

onMounted(() => {
  window.addEventListener('mousemove', onMouseMove)
  window.addEventListener('mouseup', onMouseUp)
})

onBeforeUnmount(() => {
  stopLogPolling()
  window.removeEventListener('mousemove', onMouseMove)
  window.removeEventListener('mouseup', onMouseUp)
})
</script>

<template>
  <section
    v-if="logDrawerOpen && activeLogTaskId"
    class="log-drawer"
    :style="{ height: isMaximized ? '62vh' : `${drawerHeight}px` }"
  >
    <div class="resize-handle" title="上下拖动调整日志面板高度" @mousedown="startResize" />

    <!-- Header -->
    <div class="log-header">
      <div class="log-tabs">
        <Terminal :size="13" class="log-term-ic" />
        <button
          v-for="item in switcherTasks"
          :key="item.id"
          type="button"
          class="log-tab"
          :class="{ active: item.id === activeLogTaskId }"
          :title="`${item.project} / ${item.label}`"
          @click="activeLogTaskId = item.id"
        >
          <span class="status-dot" :class="item.status" />
          <span class="log-tab-name">{{ item.label }}</span>
        </button>
      </div>

      <div class="log-toolbar">
        <div class="log-search">
          <Search :size="12" class="log-search-ic" />
          <input
            v-model="logSearch"
            type="text"
            class="log-search-input"
            placeholder="过滤日志…"
          />
          <span v-if="queryLower" class="log-match-cnt num">{{ matchCount }}</span>
        </div>

        <button
          v-if="queryLower"
          type="button"
          class="btn btn-ghost btn-xs"
          :class="{ 'toggle-on': onlyMatches }"
          title="仅显示匹配行"
          @click="onlyMatches = !onlyMatches"
        >
          <Filter :size="12" />
          <span>仅匹配</span>
        </button>

        <template v-if="activePair">
          <button
            v-if="!isRunning"
            type="button"
            class="btn btn-xs btn-success"
            :disabled="isBusy"
            title="启动任务"
            @click="runTask(activePair.project.id, activePair.task.id)"
          >
            <Loader2 v-if="isBusy" :size="11" class="spin" />
            <Play v-else :size="11" />
          </button>
          <template v-else>
            <button
              type="button"
              class="btn btn-xs"
              :disabled="isBusy"
              title="重启任务"
              @click="restartTask(activePair.project.id, activePair.task.id)"
            >
              <Loader2 v-if="isBusy" :size="11" class="spin" />
              <RotateCw v-else :size="11" />
            </button>
            <button
              type="button"
              class="btn btn-xs btn-danger"
              :disabled="isBusy"
              title="停止任务"
              @click="stopTask(activePair.task.id)"
            >
              <Square :size="10" />
            </button>
          </template>
        </template>

        <div class="log-sep" />

        <button
          type="button"
          class="btn btn-ghost btn-icon btn-xs"
          :class="{ 'toggle-on': wrapLines }"
          title="自动换行"
          @click="wrapLines = !wrapLines"
        >
          <WrapText :size="13" />
        </button>

        <button
          type="button"
          class="btn btn-ghost btn-icon btn-xs"
          title="复制全部日志"
          @click="handleCopyLogs"
        >
          <Copy :size="13" />
        </button>

        <button
          type="button"
          class="btn btn-ghost btn-icon btn-xs"
          title="清空日志"
          @click="handleClearLogs"
        >
          <Eraser :size="13" />
        </button>

        <button
          type="button"
          class="btn btn-ghost btn-icon btn-xs"
          :title="isMaximized ? '恢复高度' : '放大面板'"
          @click="isMaximized = !isMaximized"
        >
          <ChevronDown v-if="isMaximized" :size="14" />
          <ChevronUp v-else :size="14" />
        </button>

        <button
          type="button"
          class="btn btn-ghost btn-icon btn-xs"
          title="关闭日志面板"
          @click="closeLogs"
        >
          <X :size="14" />
        </button>
      </div>
    </div>

    <!-- Terminal Body -->
    <div
      ref="logContainerRef"
      class="log-body mono selectable"
      :class="{ wrap: wrapLines }"
      @scroll="onLogScroll"
    >
      <div v-if="logLoading && parsedLines.length === 0" class="log-placeholder">
        <Loader2 :size="15" class="spin" />
        <span>正在读取日志…</span>
      </div>

      <div v-else-if="visibleLines.length === 0" class="log-placeholder">
        <span>{{ queryLower ? '没有匹配该关键字的日志行' : '暂无日志输出，启动任务后将实时显示。' }}</span>
      </div>

      <template v-else>
        <div
          v-for="line in visibleLines"
          :key="line.lineNo"
          class="log-line"
          :class="[
            `lvl-${line.level}`,
            { 'is-match': queryLower && line.plain.toLowerCase().includes(queryLower) },
          ]"
        >
          <span class="line-no num">{{ line.lineNo }}</span>
          <span class="line-content">
            <span
              v-for="(seg, idx) in line.segments"
              :key="idx"
              :style="{
                color: seg.color,
                fontWeight: seg.bold ? 600 : undefined,
                opacity: seg.dim ? 0.65 : undefined,
              }"
            >{{ seg.text }}</span>
          </span>
        </div>
      </template>

      <button
        v-if="!autoScroll && visibleLines.length > 0"
        type="button"
        class="scroll-bottom-pill"
        @click="resumeAutoScroll"
      >
        <ArrowDown :size="12" />
        <span>回到底部</span>
      </button>
    </div>
  </section>
</template>

<style scoped>
.log-drawer {
  position: relative;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--bg-terminal);
  border-top: 1px solid var(--border-default);
  min-height: 140px;
}

.resize-handle {
  position: absolute;
  top: -3px;
  left: 0;
  right: 0;
  height: 6px;
  cursor: ns-resize;
  z-index: 4;
}

.resize-handle:hover {
  background: var(--accent);
  opacity: 0.45;
}

.log-header {
  height: 36px;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 0 10px;
  background: var(--bg-sidebar);
  border-bottom: 1px solid var(--border-subtle);
}

.log-tabs {
  display: flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  flex: 1;
  overflow-x: auto;
}

.log-term-ic {
  color: var(--text-muted);
  flex-shrink: 0;
  margin-right: 4px;
}

.log-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 24px;
  padding: 0 9px;
  border-radius: 5px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-secondary);
  font-size: 11.5px;
  font-family: inherit;
  cursor: pointer;
  white-space: nowrap;
  flex-shrink: 0;
}

.log-tab:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.log-tab.active {
  background: var(--bg-surface);
  border-color: var(--border-default);
  color: var(--text-primary);
  font-weight: 600;
}

.log-tab-name {
  max-width: 150px;
  overflow: hidden;
  text-overflow: ellipsis;
}

.log-toolbar {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.log-search {
  position: relative;
  display: flex;
  align-items: center;
  width: 156px;
}

.log-search-ic {
  position: absolute;
  left: 7px;
  color: var(--text-muted);
  pointer-events: none;
}

.log-search-input {
  width: 100%;
  height: 23px;
  padding: 0 28px 0 23px;
  border-radius: 5px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-input);
  color: var(--text-primary);
  font-size: 11px;
  font-family: inherit;
  outline: none;
}

.log-search-input:focus {
  border-color: var(--accent);
}

.log-match-cnt {
  position: absolute;
  right: 6px;
  font-size: 10px;
  color: var(--accent-text);
  font-weight: 600;
}

.log-sep {
  width: 1px;
  height: 15px;
  background: var(--border-subtle);
  margin: 0 2px;
}

.toggle-on {
  background: var(--accent-soft) !important;
  color: var(--accent-text) !important;
}

.log-body {
  position: relative;
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: auto;
  padding: 8px 0 14px;
  font-size: 11.8px;
  line-height: 1.55;
  color: #d6deeb;
}

.log-body.wrap .line-content {
  white-space: pre-wrap;
  word-break: break-all;
}

.log-body:not(.wrap) .line-content {
  white-space: pre;
}

.log-line {
  display: flex;
  padding: 0 12px 0 6px;
}

.log-line:hover {
  background: rgba(148, 163, 184, 0.06);
}

.log-line.is-match {
  background: rgba(99, 102, 241, 0.22);
}

.log-line.lvl-error {
  background: rgba(244, 63, 94, 0.08);
}

.log-line.lvl-warn {
  background: rgba(245, 158, 11, 0.06);
}

.line-no {
  width: 40px;
  flex-shrink: 0;
  text-align: right;
  padding-right: 12px;
  color: #4b5870;
  user-select: none;
  font-size: 10.5px;
}

.line-content {
  flex: 1;
  min-width: 0;
}

.log-placeholder {
  height: 100%;
  min-height: 80px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: #64748b;
  font-family: inherit;
  font-size: 12px;
}

.scroll-bottom-pill {
  position: sticky;
  bottom: 10px;
  float: right;
  margin-right: 16px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid rgba(99, 102, 241, 0.45);
  background: rgba(15, 23, 42, 0.92);
  color: #c7d2fe;
  font-size: 11px;
  cursor: pointer;
  box-shadow: var(--shadow-sm);
}

.scroll-bottom-pill:hover {
  background: var(--accent);
  color: #fff;
}
</style>
