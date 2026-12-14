<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  AlertTriangle,
  Code2,
  Eye,
  EyeOff,
  List,
  Plus,
  RotateCcw,
  Save,
  Square,
  Trash2,
} from 'lucide-vue-next'
import { useToast } from '../composables/useToast'
import type { Project } from '../types/devdeck'
import {
  type EnvRow,
  isSensitiveEnvKey,
  parseEnvString,
  serializeEnvRows,
} from '../utils/format'

const props = defineProps<{
  project: Project
  saving?: boolean
  hasActiveTasks?: boolean
}>()

const emit = defineEmits<{
  (e: 'save', envText: string): void
  (e: 'stop-project'): void
}>()

const toast = useToast()

const mode = ref<'table' | 'raw'>('table')
const rows = ref<EnvRow[]>([])
const rawText = ref('')
const revealedIds = ref<Set<string>>(new Set())
const dirty = ref(false)
const lastProjectId = ref('')

function syncFromProps(force = false) {
  const incoming = props.project.env ?? ''
  if (!force && dirty.value && lastProjectId.value === props.project.id) {
    return
  }
  lastProjectId.value = props.project.id
  rawText.value = incoming
  rows.value = parseEnvString(incoming)
  dirty.value = false
  revealedIds.value = new Set()
}

watch(
  () => [props.project.id, props.project.env] as const,
  ([newId], oldVal) => {
    const oldId = oldVal?.[0]
    syncFromProps(newId !== oldId)
  },
  { immediate: true }
)

const editableRows = computed(() => rows.value.filter((r) => !r.comment))

function switchMode(next: 'table' | 'raw') {
  if (mode.value === next) return
  if (next === 'raw') {
    rawText.value = serializeEnvRows(rows.value)
  } else {
    rows.value = parseEnvString(rawText.value)
  }
  mode.value = next
}

function onTableChange() {
  rawText.value = serializeEnvRows(rows.value)
  dirty.value = rawText.value !== (props.project.env ?? '')
}

function onRawInput() {
  dirty.value = rawText.value !== (props.project.env ?? '')
}

function addRow() {
  rows.value.push({
    id: `env_new_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`,
    key: '',
    value: '',
    comment: false,
    raw: '',
  })
  dirty.value = true
}

function removeRow(id: string) {
  rows.value = rows.value.filter((r) => r.id !== id)
  onTableChange()
}

function toggleReveal(id: string) {
  const next = new Set(revealedIds.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  revealedIds.value = next
}

function resetChanges() {
  syncFromProps(true)
}

function handleSave() {
  const finalText = mode.value === 'table' ? serializeEnvRows(rows.value) : rawText.value
  const lines = finalText.replace(/\r\n/g, '\n').split('\n')
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim()
    if (trimmed && lines[i].indexOf('=') < 1) {
      toast.warning(`第 ${i + 1} 行格式无效`, '环境变量每行须为 KEY=value 格式，不支持注释行')
      return
    }
  }
  const normalized = lines
    .map((l) => l.trim())
    .filter(Boolean)
    .join('\n')
  rawText.value = normalized
  rows.value = parseEnvString(normalized)
  dirty.value = false
  emit('save', normalized)
}
</script>

<template>
  <div class="env-panel">
    <div v-if="hasActiveTasks" class="active-guard">
      <AlertTriangle :size="13" />
      <span>当前项目有正在运行的任务，保存环境变量前需先停止项目任务。</span>
      <button type="button" class="btn btn-xs btn-danger" @click="emit('stop-project')">
        <Square :size="10" />
        <span>停止任务</span>
      </button>
    </div>

    <div class="env-toolbar">
      <div class="env-toolbar-left">
        <div class="mode-switch">
          <button
            type="button"
            class="mode-btn"
            :class="{ active: mode === 'table' }"
            @click="switchMode('table')"
          >
            <List :size="13" />
            <span>键值表</span>
          </button>
          <button
            type="button"
            class="mode-btn"
            :class="{ active: mode === 'raw' }"
            @click="switchMode('raw')"
          >
            <Code2 :size="13" />
            <span>.env 文本</span>
          </button>
        </div>

        <span class="env-hint">每行采用 <code>KEY=VALUE</code> 格式，运行任务时自动注入进程环境</span>
        <span v-if="dirty" class="dirty-pill">未保存</span>
      </div>

      <div class="env-toolbar-right">
        <button
          v-if="mode === 'table'"
          type="button"
          class="btn btn-sm"
          @click="addRow"
        >
          <Plus :size="13" />
          <span>新增变量</span>
        </button>

        <button
          v-if="dirty"
          type="button"
          class="btn btn-sm"
          @click="resetChanges"
        >
          <RotateCcw :size="12" />
          <span>还原</span>
        </button>

        <button
          type="button"
          class="btn btn-sm btn-primary"
          :disabled="!dirty || saving || hasActiveTasks"
          @click="handleSave"
        >
          <Save :size="13" />
          <span>保存环境变量</span>
        </button>
      </div>
    </div>

    <!-- Table Mode -->
    <div v-if="mode === 'table'" class="env-table-wrap">
      <div v-if="editableRows.length === 0" class="env-empty">
        <p>当前项目尚未配置环境变量</p>
        <button type="button" class="btn btn-sm btn-primary" @click="addRow">
          <Plus :size="13" />
          添加第一个环境变量
        </button>
      </div>

      <div v-else class="env-rows">
        <div class="env-row-head">
          <span>变量名 (KEY)</span>
          <span>变量值 (VALUE)</span>
          <span />
        </div>
        <div v-for="row in editableRows" :key="row.id" class="env-row">
          <input
            v-model="row.key"
            type="text"
            class="input mono env-key-input"
            placeholder="例如 PORT 或 NODE_ENV"
            @input="onTableChange"
          />
          <div class="env-val-wrap">
            <input
              v-model="row.value"
              :type="isSensitiveEnvKey(row.key) && !revealedIds.has(row.id) ? 'password' : 'text'"
              class="input mono env-val-input"
              placeholder="变量值"
              @input="onTableChange"
            />
            <button
              v-if="isSensitiveEnvKey(row.key)"
              type="button"
              class="val-eye-btn"
              :title="revealedIds.has(row.id) ? '隐藏明文' : '显示明文'"
              @click="toggleReveal(row.id)"
            >
              <EyeOff v-if="revealedIds.has(row.id)" :size="13" />
              <Eye v-else :size="13" />
            </button>
          </div>
          <button
            type="button"
            class="btn btn-ghost btn-icon btn-sm env-del-btn"
            title="删除此项"
            @click="removeRow(row.id)"
          >
            <Trash2 :size="13" />
          </button>
        </div>
      </div>
    </div>

    <!-- Raw Text Mode -->
    <div v-else class="env-raw-wrap">
      <textarea
        v-model="rawText"
        class="textarea mono env-textarea"
        rows="13"
        spellcheck="false"
        placeholder="NODE_ENV=development&#10;PORT=8080&#10;API_BASE=http://127.0.0.1:8080"
        @input="onRawInput"
      />
    </div>
  </div>
</template>

<style scoped>
.env-panel {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 14px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-subtle);
}

.active-guard {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 11px;
  border-radius: 8px;
  background: var(--amber-soft);
  border: 1px solid rgba(245, 158, 11, 0.28);
  color: var(--amber-text);
  font-size: 12px;
}

.active-guard .btn {
  margin-left: auto;
}

.env-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
}

.env-toolbar-left,
.env-toolbar-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.mode-switch {
  display: inline-flex;
  padding: 2px;
  border-radius: 7px;
  background: var(--bg-base);
  border: 1px solid var(--border-subtle);
}

.mode-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 24px;
  padding: 0 9px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--text-muted);
  font-size: 11.5px;
  font-family: inherit;
  cursor: pointer;
}

.mode-btn.active {
  background: var(--bg-surface);
  color: var(--text-primary);
  box-shadow: var(--shadow-sm);
}

.env-hint {
  font-size: 11.5px;
  color: var(--text-muted);
}

.env-hint code {
  font-family: 'Cascadia Code', Consolas, monospace;
  color: var(--text-secondary);
}

.dirty-pill {
  padding: 1px 7px;
  border-radius: 999px;
  background: var(--amber-soft);
  color: var(--amber-text);
  font-size: 11px;
  font-weight: 600;
}

.env-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  padding: 32px 16px;
  color: var(--text-muted);
  font-size: 12.5px;
}

.env-empty p {
  margin: 0;
}

.env-rows {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.env-row-head {
  display: grid;
  grid-template-columns: minmax(160px, 1fr) minmax(220px, 2fr) 28px;
  gap: 8px;
  padding: 0 2px;
  font-size: 11px;
  font-weight: 600;
  color: var(--text-muted);
}

.env-row {
  display: grid;
  grid-template-columns: minmax(160px, 1fr) minmax(220px, 2fr) 28px;
  gap: 8px;
  align-items: center;
}

.env-key-input {
  height: 30px;
  font-size: 12px;
}

.env-val-wrap {
  position: relative;
  display: flex;
  align-items: center;
}

.env-val-input {
  height: 30px;
  font-size: 12px;
  padding-right: 30px;
}

.val-eye-btn {
  position: absolute;
  right: 5px;
  width: 22px;
  height: 22px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--text-muted);
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}

.val-eye-btn:hover {
  color: var(--text-primary);
  background: var(--bg-hover);
}

.env-del-btn:hover {
  color: var(--rose-text);
  background: var(--rose-soft);
}

.env-textarea {
  min-height: 240px;
  font-size: 12px;
  line-height: 1.65;
}
</style>
