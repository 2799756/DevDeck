<script setup lang="ts">
import { ref } from 'vue'
import {
  Activity,
  AlertTriangle,
  Cpu,
  HardDrive,
  Loader2,
  Minimize2,
  Moon,
  Play,
  Plus,
  Search,
  Square,
  Sun,
  X,
} from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'
import { formatCpu, formatMemory } from '../utils/format'

const emit = defineEmits<{
  (e: 'add-project'): void
}>()

const {
  searchQuery,
  globalStats,
  busyBatchKeys,
  theme,
  isPreviewMode,
  toggleTheme,
  startAllServices,
  stopAllRunning,
  setCompactMode,
} = useDevDeck()

const searchInputRef = ref<HTMLInputElement | null>(null)

function focusSearch() {
  searchInputRef.value?.focus()
  searchInputRef.value?.select()
}

defineExpose({ focusSearch })
</script>

<template>
  <header class="topbar wails-drag">
    <div class="topbar-left wails-no-drag">
      <div class="brand">
        <div class="brand-logo" aria-hidden="true">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none">
            <rect x="3" y="3" width="8" height="8" rx="2" fill="currentColor" opacity="0.95" />
            <rect x="13" y="3" width="8" height="8" rx="2" fill="currentColor" opacity="0.45" />
            <rect x="3" y="13" width="8" height="8" rx="2" fill="currentColor" opacity="0.45" />
            <rect x="13" y="13" width="8" height="8" rx="2" fill="#34d399" />
          </svg>
        </div>
        <span class="brand-name">DevDeck</span>
        <span v-if="isPreviewMode" class="preview-tag" title="未检测到 Wails 宿主，当前为本地预览模式">
          预览
        </span>
      </div>

      <div class="search-box">
        <Search :size="14" class="search-icon" />
        <input
          ref="searchInputRef"
          v-model="searchQuery"
          type="text"
          class="search-input"
          placeholder="搜索项目、服务、命令或端口…"
        />
        <button
          v-if="searchQuery"
          type="button"
          class="search-clear"
          title="清除搜索"
          @click="searchQuery = ''"
        >
          <X :size="13" />
        </button>
        <span v-else class="kbd search-kbd">Ctrl+K</span>
      </div>
    </div>

    <div class="topbar-metrics wails-no-drag">
      <div class="metric-pill" :class="{ active: globalStats.active > 0 }" title="运行中任务数">
        <Activity :size="13" />
        <span class="num">{{ globalStats.active }}</span>
        <span class="metric-label">运行</span>
      </div>

      <div v-if="globalStats.failed > 0" class="metric-pill failed" title="失败任务数">
        <AlertTriangle :size="13" />
        <span class="num">{{ globalStats.failed }}</span>
        <span class="metric-label">异常</span>
      </div>

      <div class="metric-pill subtle" title="活跃任务总 CPU 占用">
        <Cpu :size="13" />
        <span class="num">{{ formatCpu(globalStats.cpu) }}</span>
      </div>

      <div class="metric-pill subtle" title="活跃任务总内存占用">
        <HardDrive :size="13" />
        <span class="num">{{ formatMemory(globalStats.memory) }}</span>
      </div>
    </div>

    <div class="topbar-actions wails-no-drag">
      <button
        type="button"
        class="btn btn-sm btn-success"
        :disabled="busyBatchKeys.has('start:all')"
        title="按序启动所有项目的常驻服务 (service=true)"
        @click="startAllServices"
      >
        <Loader2 v-if="busyBatchKeys.has('start:all')" :size="13" class="spin" />
        <Play v-else :size="13" />
        <span>启动服务</span>
      </button>

      <button
        type="button"
        class="btn btn-sm btn-danger"
        :disabled="busyBatchKeys.has('stop:all') || globalStats.active === 0"
        title="按序停止所有运行中的任务"
        @click="stopAllRunning"
      >
        <Loader2 v-if="busyBatchKeys.has('stop:all')" :size="13" class="spin" />
        <Square v-else :size="12" />
        <span>全停</span>
      </button>

      <div class="divider" />

      <button type="button" class="btn btn-sm btn-primary" @click="emit('add-project')">
        <Plus :size="14" />
        <span>添加项目</span>
      </button>

      <button
        type="button"
        class="btn btn-sm btn-icon"
        :title="theme === 'dark' ? '切换浅色主题' : '切换深色主题'"
        @click="toggleTheme"
      >
        <Sun v-if="theme === 'dark'" :size="14" />
        <Moon v-else :size="14" />
      </button>

      <button
        type="button"
        class="btn btn-sm"
        title="切换到悬浮精简模式 (Ctrl+Alt+D)"
        @click="setCompactMode(true)"
      >
        <Minimize2 :size="13" />
        <span>精简悬浮</span>
      </button>
    </div>
  </header>
</template>

<style scoped>
.topbar {
  height: 48px;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 0 14px;
  background: var(--bg-sidebar);
  border-bottom: 1px solid var(--border-subtle);
}

.topbar-left {
  display: flex;
  align-items: center;
  gap: 14px;
  min-width: 0;
  flex: 1;
}

.brand {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.brand-logo {
  width: 26px;
  height: 26px;
  border-radius: 7px;
  background: linear-gradient(135deg, var(--accent), #3b82f6);
  color: #ffffff;
  display: flex;
  align-items: center;
  justify-content: center;
  box-shadow: 0 2px 10px rgba(99, 102, 241, 0.35);
}

.brand-name {
  font-size: 14px;
  font-weight: 700;
  letter-spacing: -0.02em;
  color: var(--text-primary);
}

.preview-tag {
  font-size: 10px;
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--amber-soft);
  color: var(--amber-text);
  font-weight: 600;
}

.search-box {
  position: relative;
  display: flex;
  align-items: center;
  width: 100%;
  max-width: 310px;
  min-width: 160px;
}

.search-icon {
  position: absolute;
  left: 9px;
  color: var(--text-muted);
  pointer-events: none;
}

.search-input {
  width: 100%;
  height: 30px;
  padding: 0 54px 0 30px;
  border-radius: 7px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-input);
  color: var(--text-primary);
  font-size: 12px;
  font-family: inherit;
  outline: none;
  transition: border-color 0.14s ease, box-shadow 0.14s ease;
}

.search-input:focus {
  border-color: var(--accent);
  box-shadow: 0 0 0 2px var(--accent-soft);
}

.search-input::placeholder {
  color: var(--text-muted);
}

.search-clear {
  position: absolute;
  right: 6px;
  width: 20px;
  height: 20px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--text-muted);
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}

.search-clear:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.search-kbd {
  position: absolute;
  right: 7px;
  pointer-events: none;
}

.topbar-metrics {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.metric-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 8px;
  border-radius: 6px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
  color: var(--text-secondary);
  font-size: 11.5px;
  font-weight: 500;
}

.metric-pill.active {
  background: var(--emerald-soft);
  border-color: rgba(16, 185, 129, 0.25);
  color: var(--emerald-text);
}

.metric-pill.failed {
  background: var(--rose-soft);
  border-color: rgba(244, 63, 94, 0.25);
  color: var(--rose-text);
}

.metric-label {
  opacity: 0.85;
}

.topbar-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.divider {
  width: 1px;
  height: 18px;
  background: var(--border-subtle);
  margin: 0 2px;
}

@media (max-width: 960px) {
  .topbar-metrics .subtle {
    display: none;
  }
}
</style>
