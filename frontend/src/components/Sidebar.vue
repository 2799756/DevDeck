<script setup lang="ts">
import {
  FolderKanban,
  Keyboard,
  LayoutDashboard,
  Loader2,
  Play,
  Plus,
  Square,
} from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'
import type { Project, SidebarFilter } from '../types/devdeck'
import { shortenPath } from '../utils/format'

const emit = defineEmits<{
  (e: 'add-project'): void
}>()

const {
  projects,
  filteredProjects,
  selectedProjectId,
  projectTab,
  sidebarFilter,
  globalStats,
  busyBatchKeys,
  connectionError,
  getProjectStats,
  startProjectServices,
  stopProjectTasks,
} = useDevDeck()

const filterTabs: Array<{ key: SidebarFilter; label: string }> = [
  { key: 'all', label: '全部' },
  { key: 'running', label: '运行中' },
  { key: 'failed', label: '异常' },
]

function selectOverview() {
  selectedProjectId.value = null
}

function selectProject(p: Project) {
  selectedProjectId.value = p.id
  projectTab.value = 'tasks'
}

function getProjectDotClass(p: Project): string {
  const st = getProjectStats(p)
  if (st.running > 0) return 'running'
  if (st.starting > 0) return 'starting'
  if (st.failed > 0) return 'failed'
  return 'stopped'
}
</script>

<template>
  <aside class="sidebar">
    <div class="sidebar-top">
      <button
        type="button"
        class="nav-item overview-item"
        :class="{ active: selectedProjectId === null }"
        @click="selectOverview"
      >
        <LayoutDashboard :size="15" />
        <span class="nav-label">工作台总览</span>
        <span class="nav-count num">{{ globalStats.active }}/{{ globalStats.totalTasks }}</span>
      </button>

      <div class="section-head">
        <span class="section-title">本地项目 ({{ projects.length }})</span>
        <button
          type="button"
          class="btn btn-ghost btn-icon btn-xs"
          title="添加项目"
          @click="emit('add-project')"
        >
          <Plus :size="14" />
        </button>
      </div>

      <div class="filter-bar">
        <button
          v-for="tab in filterTabs"
          :key="tab.key"
          type="button"
          class="filter-pill"
          :class="{ active: sidebarFilter === tab.key }"
          @click="sidebarFilter = tab.key"
        >
          {{ tab.label }}
        </button>
      </div>
    </div>

    <div class="project-list">
      <div
        v-for="proj in filteredProjects"
        :key="proj.id"
        class="project-item"
        :class="{ active: selectedProjectId === proj.id }"
        @click="selectProject(proj)"
      >
        <div class="project-item-main">
          <span class="status-dot" :class="getProjectDotClass(proj)" />
          <div class="project-info">
            <div class="project-name-row">
              <span class="project-name" :title="proj.name">{{ proj.name }}</span>
              <span class="project-ratio num" :class="{ active: getProjectStats(proj).active > 0 }">
                {{ getProjectStats(proj).active }}/{{ getProjectStats(proj).total }}
              </span>
            </div>
            <div class="project-dir mono" :title="proj.dir">{{ shortenPath(proj.dir, 28) }}</div>
          </div>
        </div>

        <div class="project-quick-actions" @click.stop>
          <button
            v-if="getProjectStats(proj).active === 0"
            type="button"
            class="quick-btn start"
            :disabled="busyBatchKeys.has(`start:${proj.id}`)"
            title="启动该项目全部常驻服务"
            @click="startProjectServices(proj)"
          >
            <Loader2 v-if="busyBatchKeys.has(`start:${proj.id}`)" :size="12" class="spin" />
            <Play v-else :size="12" />
          </button>
          <button
            v-else
            type="button"
            class="quick-btn stop"
            :disabled="busyBatchKeys.has(`stop:${proj.id}`)"
            title="停止该项目所有运行中任务"
            @click="stopProjectTasks(proj)"
          >
            <Loader2 v-if="busyBatchKeys.has(`stop:${proj.id}`)" :size="12" class="spin" />
            <Square v-else :size="11" />
          </button>
        </div>
      </div>

      <div v-if="filteredProjects.length === 0" class="sidebar-empty">
        <FolderKanban :size="20" class="sidebar-empty-icon" />
        <span v-if="projects.length === 0">还没有添加项目</span>
        <span v-else>无匹配项目</span>
        <button
          v-if="projects.length === 0"
          type="button"
          class="btn btn-sm btn-primary"
          @click="emit('add-project')"
        >
          <Plus :size="13" />
          添加第一个项目
        </button>
      </div>
    </div>

    <div class="sidebar-footer">
      <div class="hotkey-row" title="全局快捷键：呼出 / 隐藏或切换工作台">
        <Keyboard :size="13" />
        <span>全局快捷键</span>
        <span class="kbd">Ctrl+Alt+D</span>
      </div>
      <div class="sync-row">
        <span class="sync-dot" :class="{ err: Boolean(connectionError) }" />
        <span>{{ connectionError ? '轮询异常，重试中…' : '本地实时监控 · 2s' }}</span>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.sidebar {
  width: 246px;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--bg-sidebar);
  border-right: 1px solid var(--border-subtle);
  overflow: hidden;
}

.sidebar-top {
  padding: 10px 10px 6px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.nav-item {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  height: 34px;
  padding: 0 10px;
  border-radius: 8px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--text-secondary);
  font-size: 12.5px;
  font-weight: 500;
  font-family: inherit;
  cursor: pointer;
  transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
}

.nav-item:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.nav-item.active {
  background: var(--bg-active);
  border-color: rgba(99, 102, 241, 0.24);
  color: var(--text-primary);
}

.nav-label {
  flex: 1;
  text-align: left;
}

.nav-count {
  font-size: 11px;
  color: var(--text-muted);
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--bg-surface);
}

.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 4px;
}

.section-title {
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.03em;
  color: var(--text-muted);
  text-transform: uppercase;
}

.filter-bar {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 3px;
  padding: 3px;
  border-radius: 7px;
  background: var(--bg-base);
  border: 1px solid var(--border-subtle);
}

.filter-pill {
  height: 22px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--text-muted);
  font-size: 11px;
  font-weight: 500;
  font-family: inherit;
  cursor: pointer;
  transition: background 0.12s ease, color 0.12s ease;
}

.filter-pill:hover {
  color: var(--text-primary);
}

.filter-pill.active {
  background: var(--bg-surface);
  color: var(--text-primary);
  box-shadow: var(--shadow-sm);
}

.project-list {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 4px 10px 10px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.project-item {
  position: relative;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 8px 9px;
  border-radius: 8px;
  border: 1px solid transparent;
  cursor: pointer;
  transition: background 0.14s ease, border-color 0.14s ease;
}

.project-item:hover {
  background: var(--bg-hover);
}

.project-item.active {
  background: var(--bg-active);
  border-color: rgba(99, 102, 241, 0.25);
}

.project-item-main {
  display: flex;
  align-items: center;
  gap: 9px;
  min-width: 0;
  flex: 1;
}

.project-info {
  min-width: 0;
  flex: 1;
}

.project-name-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.project-name {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.project-ratio {
  font-size: 10.5px;
  color: var(--text-muted);
  flex-shrink: 0;
}

.project-ratio.active {
  color: var(--emerald-text);
  font-weight: 600;
}

.project-dir {
  font-size: 10.5px;
  color: var(--text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  margin-top: 2px;
}

.project-quick-actions {
  opacity: 0;
  flex-shrink: 0;
  transition: opacity 0.12s ease;
}

.project-item:hover .project-quick-actions,
.project-item.active .project-quick-actions {
  opacity: 1;
}

.quick-btn {
  width: 24px;
  height: 24px;
  border-radius: 6px;
  border: 1px solid transparent;
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  background: var(--bg-surface);
}

.quick-btn.start {
  color: var(--emerald-text);
  border-color: rgba(16, 185, 129, 0.28);
}

.quick-btn.start:hover:not(:disabled) {
  background: var(--emerald-soft);
}

.quick-btn.stop {
  color: var(--rose-text);
  border-color: rgba(244, 63, 94, 0.28);
}

.quick-btn.stop:hover:not(:disabled) {
  background: var(--rose-soft);
}

.sidebar-empty {
  padding: 28px 12px;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  color: var(--text-muted);
  font-size: 12px;
  text-align: center;
}

.sidebar-empty-icon {
  opacity: 0.55;
}

.sidebar-footer {
  padding: 9px 12px;
  border-top: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 5px;
  background: var(--bg-sidebar);
}

.hotkey-row {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--text-secondary);
}

.hotkey-row .kbd {
  margin-left: auto;
}

.sync-row {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 10.5px;
  color: var(--text-muted);
}

.sync-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--emerald);
  opacity: 0.85;
}

.sync-dot.err {
  background: var(--rose);
}
</style>
