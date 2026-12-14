<script setup lang="ts">
import { AlertTriangle, X } from 'lucide-vue-next'
import { useDevDeck } from '../composables/useDevDeck'

const { confirmState, settleConfirm } = useDevDeck()
</script>

<template>
  <Teleport to="body">
    <div
      v-if="confirmState.open"
      class="modal-backdrop"
      @click.self="settleConfirm(false)"
    >
      <div class="modal-card modal-sm" role="alertdialog" aria-modal="true">
        <div class="modal-header">
          <div class="confirm-title-row">
            <AlertTriangle
              v-if="confirmState.options.danger"
              :size="16"
              class="danger-ic"
            />
            <h2 class="modal-title">{{ confirmState.options.title }}</h2>
          </div>
          <button
            type="button"
            class="btn btn-ghost btn-icon btn-sm"
            @click="settleConfirm(false)"
          >
            <X :size="15" />
          </button>
        </div>

        <div class="modal-body">
          <p class="confirm-msg">{{ confirmState.options.message }}</p>
        </div>

        <div class="modal-footer">
          <button type="button" class="btn" @click="settleConfirm(false)">
            {{ confirmState.options.cancelText || '取消' }}
          </button>
          <button
            type="button"
            class="btn"
            :class="confirmState.options.danger ? 'btn-danger-solid' : 'btn-primary'"
            @click="settleConfirm(true)"
          >
            {{ confirmState.options.confirmText || '确定' }}
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
.confirm-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.danger-ic {
  color: var(--rose-text);
}

.confirm-msg {
  margin: 0;
  font-size: 13px;
  line-height: 1.6;
  color: var(--text-secondary);
}
</style>
