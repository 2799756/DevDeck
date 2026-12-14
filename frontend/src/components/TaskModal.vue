<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Loader2, X } from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'
import { useToast } from '../composables/useToast'
import type { Project, Task } from '../types/devdeck'
import { generateUniqueId } from '../utils/format'

const props = defineProps<{
  open: boolean
  project: Project | null
  task: Task | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const { getAllTaskIds, saveProject } = useDevDeck()
const toast = useToast()

const name = ref('')
const command = ref('')
const service = ref(true)
const saving = ref(false)

const isEdit = computed(() => Boolean(props.task))

watch(
  () => [props.open, props.task],
  () => {
    if (!props.open) return
    if (props.task) {
      name.value = props.task.name
      command.value = props.task.command
      service.value = props.task.service
    } else {
      name.value = ''
      command.value = ''
      service.value = true
    }
  },
  { immediate: true }
)

async function handleSubmit() {
  if (!props.project) return
  if (!name.value.trim()) {
    toast.warning('请输入任务名称')
    return
  }
  if (!command.value.trim()) {
    toast.warning('请输入启动或执行命令')
    return
  }

  saving.value = true
  try {
    let nextTasks: Task[]
    if (props.task) {
      nextTasks = props.project.tasks.map((t) =>
        t.id === props.task!.id
          ? {
              ...t,
              name: name.value.trim(),
              command: command.value.trim(),
              service: service.value,
            }
          : t
      )
    } else {
      const existingIds = getAllTaskIds()
      const newTask: Task = {
        id: generateUniqueId('task', existingIds),
        name: name.value.trim(),
        command: command.value.trim(),
        service: service.value,
      }
      nextTasks = [...props.project.tasks, newTask]
    }

    const ok = await saveProject({ ...props.project, tasks: nextTasks })
    if (ok) emit('close')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Teleport to="body">
    <div v-if="open && project" class="modal-backdrop" @click.self="emit('close')">
      <div class="modal-card modal-sm" role="dialog" aria-modal="true">
        <div class="modal-header">
          <h2 class="modal-title">
            {{ isEdit ? '编辑任务' : `新建任务 · ${project.name}` }}
          </h2>
          <button type="button" class="btn btn-ghost btn-icon btn-sm" @click="emit('close')">
            <X :size="15" />
          </button>
        </div>

        <form class="modal-body" @submit.prevent="handleSubmit">
          <div class="form-field">
            <label class="form-label">任务名称</label>
            <input
              v-model="name"
              type="text"
              class="input"
              placeholder="例如：API 服务 / 前端热更新 / 单元测试"
              autofocus
            />
          </div>

          <div class="form-field">
            <label class="form-label">执行命令</label>
            <input
              v-model="command"
              type="text"
              class="input mono"
              placeholder="例如：npm run dev 或 go run ./cmd/server"
            />
          </div>

          <label class="service-card">
            <input v-model="service" type="checkbox" />
            <div class="service-card-text">
              <div class="service-card-title">标记为常驻服务 (service)</div>
              <div class="service-card-desc">
                启用后，点击项目或全局「启动服务」时将自动按序拉起此任务
              </div>
            </div>
          </label>
        </form>

        <div class="modal-footer">
          <button type="button" class="btn" @click="emit('close')">取消</button>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="saving"
            @click="handleSubmit"
          >
            <Loader2 v-if="saving" :size="13" class="spin" />
            <span>{{ isEdit ? '保存修改' : '添加任务' }}</span>
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.service-card {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--bg-base);
  border: 1px solid var(--border-subtle);
  cursor: pointer;
  margin-top: 4px;
}

.service-card input {
  margin-top: 2px;
  accent-color: var(--accent);
  cursor: pointer;
}

.service-card-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
}

.service-card-desc {
  font-size: 11.5px;
  color: var(--text-muted);
  margin-top: 2px;
}
</style>
