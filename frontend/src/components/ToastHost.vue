<script setup lang="ts">
import { AlertCircle, AlertTriangle, CheckCircle2, Info, X } from 'lucide-vue-next'
import { useToast } from '../composables/useToast'

const { toasts, dismiss } = useToast()
</script>

<template>
  <Teleport to="body">
    <div class="toast-stack" aria-live="polite">
      <TransitionGroup name="toast">
        <div
          v-for="item in toasts"
          :key="item.id"
          class="toast-card"
          :class="`toast-${item.type}`"
        >
          <CheckCircle2 v-if="item.type === 'success'" :size="15" class="toast-ic" />
          <AlertCircle v-else-if="item.type === 'error'" :size="15" class="toast-ic" />
          <AlertTriangle v-else-if="item.type === 'warning'" :size="15" class="toast-ic" />
          <Info v-else :size="15" class="toast-ic" />

          <div class="toast-content">
            <div class="toast-msg">{{ item.message }}</div>
            <div v-if="item.detail" class="toast-detail mono">{{ item.detail }}</div>
          </div>

          <button
            type="button"
            class="toast-close"
            title="关闭提示"
            @click="dismiss(item.id)"
          >
            <X :size="13" />
          </button>
        </div>
      </TransitionGroup>
    </div>
  </Teleport>
</template>

<style scoped>
.toast-stack {
  position: fixed;
  right: 14px;
  bottom: 14px;
  z-index: 90;
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-width: 340px;
  pointer-events: none;
}

.toast-card {
  pointer-events: auto;
  display: flex;
  align-items: flex-start;
  gap: 9px;
  padding: 9px 11px;
  border-radius: 9px;
  background: var(--bg-surface);
  border: 1px solid var(--border-default);
  box-shadow: var(--shadow-lg);
  color: var(--text-primary);
}

.toast-success {
  border-left: 3px solid var(--emerald);
}

.toast-success .toast-ic {
  color: var(--emerald-text);
}

.toast-error {
  border-left: 3px solid var(--rose);
}

.toast-error .toast-ic {
  color: var(--rose-text);
}

.toast-warning {
  border-left: 3px solid var(--amber);
}

.toast-warning .toast-ic {
  color: var(--amber-text);
}

.toast-info {
  border-left: 3px solid var(--sky);
}

.toast-info .toast-ic {
  color: var(--sky-text);
}

.toast-ic {
  flex-shrink: 0;
  margin-top: 1px;
}

.toast-content {
  flex: 1;
  min-width: 0;
}

.toast-msg {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
}

.toast-detail {
  margin-top: 2px;
  font-size: 11px;
  color: var(--text-secondary);
  word-break: break-word;
}

.toast-close {
  border: none;
  background: transparent;
  color: var(--text-muted);
  cursor: pointer;
  padding: 2px;
  border-radius: 4px;
  display: flex;
}

.toast-close:hover {
  color: var(--text-primary);
  background: var(--bg-hover);
}

.toast-enter-active,
.toast-leave-active {
  transition: all 0.18s ease;
}

.toast-enter-from,
.toast-leave-to {
  opacity: 0;
  transform: translateY(8px);
}
</style>
