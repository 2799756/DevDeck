<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { AlertTriangle, Loader2 } from 'lucide-vue-next'
import CompactMode from './components/CompactMode.vue'
import ConfirmModal from './components/ConfirmModal.vue'
import LogDrawer from './components/LogDrawer.vue'
import OverviewPanel from './components/OverviewPanel.vue'
import ProjectModal from './components/ProjectModal.vue'
import ProjectPanel from './components/ProjectPanel.vue'
import Sidebar from './components/Sidebar.vue'
import TaskModal from './components/TaskModal.vue'
import ToastHost from './components/ToastHost.vue'
import TopBar from './components/TopBar.vue'
import { useDevDeck } from './composables/useDevDeck'
import type { Project, Task } from './types/devdeck'

const {
  isCompact,
  isLoading,
  connectionError,
  selectedProject,
  confirmState,
  startRuntime,
  stopRuntime,
  settleConfirm,
} = useDevDeck()

const topBarRef = ref<InstanceType<typeof TopBar> | null>(null)
const addProjectModalOpen = ref(false)
const taskModalOpen = ref(false)
const taskModalProject = ref<Project | null>(null)
const taskModalEditing = ref<Task | null>(null)

function openAddProject() {
  addProjectModalOpen.value = true
}

function openAddTask(project: Project) {
  taskModalProject.value = project
  taskModalEditing.value = null
  taskModalOpen.value = true
}

function openEditTask(project: Project, task: Task) {
  taskModalProject.value = project
  taskModalEditing.value = task
  taskModalOpen.value = true
}

function handleKeydown(e: KeyboardEvent) {
  // Ctrl+K -> focus search in full workbench
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k' && !isCompact.value) {
    e.preventDefault()
    topBarRef.value?.focusSearch()
    return
  }

  // Esc -> close active modal
  if (e.key === 'Escape') {
    if (confirmState.value.open) {
      settleConfirm(false)
    } else if (taskModalOpen.value) {
      taskModalOpen.value = false
    } else if (addProjectModalOpen.value) {
      addProjectModalOpen.value = false
    }
  }
}

onMounted(() => {
  startRuntime()
  window.addEventListener('keydown', handleKeydown)
})

onBeforeUnmount(() => {
  stopRuntime()
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <!-- Compact Floating HUD Mode -->
  <CompactMode v-if="isCompact" />

  <!-- Full Desktop Workbench Mode -->
  <div v-else class="workbench">
    <TopBar ref="topBarRef" @add-project="openAddProject" />

    <div v-if="connectionError" class="conn-banner">
      <AlertTriangle :size="13" />
      <span>无法获取本地状态：{{ connectionError }}（正在自动重试）</span>
    </div>

    <div class="workbench-body">
      <Sidebar @add-project="openAddProject" />

      <div class="workbench-center">
        <main class="workbench-content">
          <div v-if="isLoading" class="loading-box">
            <Loader2 :size="20" class="spin" />
            <span>正在加载本地工作台…</span>
          </div>

          <ProjectPanel
            v-else-if="selectedProject"
            :project="selectedProject"
            @add-task="openAddTask"
            @edit-task="openEditTask"
          />

          <OverviewPanel
            v-else
            @add-project="openAddProject"
          />
        </main>

        <LogDrawer />
      </div>
    </div>
  </div>

  <!-- Modals & Toasts -->
  <ProjectModal
    :open="addProjectModalOpen"
    @close="addProjectModalOpen = false"
  />
  <TaskModal
    :open="taskModalOpen"
    :project="taskModalProject"
    :task="taskModalEditing"
    @close="taskModalOpen = false"
  />
  <ConfirmModal />
  <ToastHost />
</template>

<style scoped>
.conn-banner {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 6px 14px;
  background: var(--rose-soft);
  border-bottom: 1px solid rgba(244, 63, 94, 0.28);
  color: var(--rose-text);
  font-size: 12px;
  flex-shrink: 0;
}

.loading-box {
  height: 100%;
  min-height: 240px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  color: var(--text-muted);
  font-size: 13px;
}
</style>
