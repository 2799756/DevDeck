<script setup lang="ts">
import { ref, watch } from 'vue'
import {
  FolderSearch,
  Loader2,
  Plus,
  Sparkles,
  Trash2,
  X,
} from 'lucide-vue-next'
import { devdeckApi } from '../api/wails'
import { useDevDeck } from '../composables/useDevDeck'
import { useToast } from '../composables/useToast'
import type { Project, Task } from '../types/devdeck'
import { extractErrorMessage, generateUniqueId } from '../utils/format'

const props = defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const { getAllProjectIds, getAllTaskIds, saveProject } = useDevDeck()
const toast = useToast()

const name = ref('')
const dir = ref('')
const env = ref('')
const tasks = ref<Task[]>([])
const picking = ref(false)
const detecting = ref(false)
const saving = ref(false)

function resetForm() {
  name.value = ''
  dir.value = ''
  env.value = ''
  tasks.value = []
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) resetForm()
  }
)

function makeUniqueTaskId(): string {
  const existing = getAllTaskIds()
  for (const t of tasks.value) {
    if (t.id) existing.add(t.id)
  }
  return generateUniqueId('task', existing)
}

async function runDetect(targetDir: string) {
  const cleanDir = targetDir.trim()
  if (!cleanDir) {
    toast.warning('请先选择或填写项目目录')
    return
  }
  detecting.value = true
  try {
    const detected = await devdeckApi.detect(cleanDir)
    if (detected.name && !name.value.trim()) {
      name.value = detected.name
    } else if (detected.name) {
      name.value = detected.name
    }
    if (detected.dir) {
      dir.value = detected.dir
    }
    if (detected.env) {
      env.value = detected.env
    }

    const usedIds = getAllTaskIds()
    const normalizedTasks: Task[] = (detected.tasks ?? []).map((t) => {
      const tid = t.id && !usedIds.has(t.id) ? t.id : generateUniqueId('task', usedIds)
      usedIds.add(tid)
      return {
        id: tid,
        name: t.name || '任务',
        command: t.command || '',
        service: Boolean(t.service),
      }
    })
    tasks.value = normalizedTasks

    if (normalizedTasks.length > 0) {
      toast.success(`已自动识别 ${normalizedTasks.length} 个任务`)
    } else {
      toast.info('已扫描目录，未发现预设脚本，可手动添加任务')
    }
  } catch (err) {
    toast.error('自动识别目录失败', extractErrorMessage(err))
  } finally {
    detecting.value = false
  }
}

async function handlePickDir() {
  picking.value = true
  try {
    const picked = await devdeckApi.pickDir()
    if (!picked) return // User canceled directory dialog
    dir.value = picked
    if (!name.value.trim()) {
      const fallbackName = picked.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || ''
      name.value = fallbackName
    }
    await runDetect(picked)
  } catch (err) {
    toast.error('打开目录选择器失败', extractErrorMessage(err))
  } finally {
    picking.value = false
  }
}

function addEmptyTask() {
  tasks.value.push({
    id: makeUniqueTaskId(),
    name: '',
    command: '',
    service: true,
  })
}

function removeTaskAt(idx: number) {
  tasks.value.splice(idx, 1)
}

async function handleSubmit() {
  const cleanDir = dir.value.trim()
  const cleanName =
    name.value.trim() ||
    cleanDir.replace(/[\\/]+$/, '').split(/[\\/]/).pop() ||
    ''

  if (!cleanDir) {
    toast.warning('请选择或填写项目本地目录')
    return
  }
  if (!cleanName) {
    toast.warning('请输入项目名称')
    return
  }

  const validTasks = tasks.value
    .filter((t) => t.name.trim() || t.command.trim())
    .map((t) => ({
      id: t.id || makeUniqueTaskId(),
      name: t.name.trim() || '未命名任务',
      command: t.command.trim(),
      service: Boolean(t.service),
    }))

  const invalidCmd = validTasks.find((t) => !t.command)
  if (invalidCmd) {
    toast.warning(`请填写任务「${invalidCmd.name}」的启动命令`)
    return
  }

  const envLines = env.value.replace(/\r\n/g, '\n').split('\n')
  for (let i = 0; i < envLines.length; i++) {
    const trimmed = envLines[i].trim()
    if (trimmed && envLines[i].indexOf('=') < 1) {
      toast.warning(`环境变量第 ${i + 1} 行格式无效`, '每行须为 KEY=value 格式')
      return
    }
  }
  const cleanEnv = envLines
    .map((l) => l.trim())
    .filter(Boolean)
    .join('\n')

  saving.value = true
  try {
    const projectIds = getAllProjectIds()
    const payload: Project = {
      id: generateUniqueId('proj', projectIds),
      name: cleanName,
      dir: cleanDir,
      env: cleanEnv,
      tasks: validTasks,
    }
    const ok = await saveProject(payload, true)
    if (ok) emit('close')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Teleport to="body">
    <div v-if="open" class="modal-backdrop" @click.self="emit('close')">
      <div class="modal-card" role="dialog" aria-modal="true" aria-label="添加本地项目">
        <div class="modal-header">
          <h2 class="modal-title">添加本地项目</h2>
          <button type="button" class="btn btn-ghost btn-icon btn-sm" @click="emit('close')">
            <X :size="15" />
          </button>
        </div>

        <div class="modal-body">
          <!-- Directory Picker + Detect -->
          <div class="form-field">
            <label class="form-label">
              <span>项目本地目录</span>
              <span class="form-hint">选择目录后将自动识别可运行的服务与脚本</span>
            </label>
            <div class="dir-action-row">
              <input
                v-model="dir"
                type="text"
                class="input mono"
                placeholder="例如 D:\Projects\my-service"
              />
              <button
                type="button"
                class="btn"
                :disabled="picking || detecting"
                @click="handlePickDir"
              >
                <Loader2 v-if="picking" :size="13" class="spin" />
                <FolderSearch v-else :size="14" />
                <span>选择目录</span>
              </button>
              <button
                type="button"
                class="btn"
                :disabled="!dir.trim() || detecting"
                title="扫描当前目录并自动填充项目名与任务"
                @click="runDetect(dir)"
              >
                <Loader2 v-if="detecting" :size="13" class="spin" />
                <Sparkles v-else :size="13" />
                <span>自动识别</span>
              </button>
            </div>
          </div>

          <!-- Project Name -->
          <div class="form-field">
            <label class="form-label">项目名称</label>
            <input
              v-model="name"
              type="text"
              class="input"
              placeholder="输入在工作台中展示的名称"
            />
          </div>

          <!-- Tasks List Editor -->
          <div class="form-field">
            <div class="form-label">
              <span>服务与任务 ({{ tasks.length }})</span>
              <button type="button" class="btn btn-xs" @click="addEmptyTask">
                <Plus :size="12" />
                <span>添加任务</span>
              </button>
            </div>

            <div v-if="tasks.length === 0" class="tasks-empty-box">
              选择目录自动识别，或点击上方「添加任务」手动配置启动命令。
            </div>

            <div v-else class="modal-tasks">
              <div v-for="(task, idx) in tasks" :key="task.id" class="modal-task-row">
                <input
                  v-model="task.name"
                  type="text"
                  class="input task-name-in"
                  placeholder="任务名称"
                />
                <input
                  v-model="task.command"
                  type="text"
                  class="input mono task-cmd-in"
                  placeholder="执行命令，如 npm run dev"
                />
                <label class="svc-toggle" title="勾选后随项目「启动服务」一键启动">
                  <input v-model="task.service" type="checkbox" />
                  <span>服务</span>
                </label>
                <button
                  type="button"
                  class="btn btn-ghost btn-icon btn-sm del-ic"
                  title="删除任务"
                  @click="removeTaskAt(idx)"
                >
                  <Trash2 :size="13" />
                </button>
              </div>
            </div>
          </div>

          <!-- Initial Env -->
          <div class="form-field">
            <label class="form-label">
              <span>环境变量（可选）</span>
              <span class="form-hint">每行一条 KEY=VALUE</span>
            </label>
            <textarea
              v-model="env"
              class="textarea mono"
              rows="4"
              spellcheck="false"
              placeholder="NODE_ENV=development&#10;PORT=8080"
            />
          </div>
        </div>

        <div class="modal-footer">
          <button type="button" class="btn" @click="emit('close')">取消</button>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="saving || detecting"
            @click="handleSubmit"
          >
            <Loader2 v-if="saving" :size="13" class="spin" />
            <span>保存并加入工作台</span>
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.dir-action-row {
  display: flex;
  gap: 6px;
}

.tasks-empty-box {
  padding: 14px;
  border-radius: 8px;
  border: 1px dashed var(--border-default);
  background: var(--bg-base);
  color: var(--text-muted);
  font-size: 12px;
  text-align: center;
}

.modal-tasks {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.modal-task-row {
  display: grid;
  grid-template-columns: 140px 1fr auto 28px;
  gap: 6px;
  align-items: center;
}

.task-name-in,
.task-cmd-in {
  height: 30px;
  font-size: 12px;
}

.svc-toggle {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--text-secondary);
  padding: 0 6px;
  cursor: pointer;
  white-space: nowrap;
}

.svc-toggle input {
  accent-color: var(--accent);
  cursor: pointer;
}

.del-ic:hover {
  color: var(--rose-text);
  background: var(--rose-soft);
}
</style>
