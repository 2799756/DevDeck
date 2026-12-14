import { ref } from 'vue'
import type { ToastItem } from '../types/devdeck'

const toasts = ref<ToastItem[]>([])
let nextId = 1

export function useToast() {
  function push(type: ToastItem['type'], message: string, detail?: string, durationMs = 3400) {
    const id = nextId++
    toasts.value = [...toasts.value.slice(-3), { id, type, message, detail }]
    if (durationMs > 0) {
      window.setTimeout(() => {
        dismiss(id)
      }, durationMs)
    }
  }

  function dismiss(id: number) {
    toasts.value = toasts.value.filter((t) => t.id !== id)
  }

  return {
    toasts,
    dismiss,
    info: (msg: string, detail?: string) => push('info', msg, detail, 2800),
    success: (msg: string, detail?: string) => push('success', msg, detail, 2600),
    warning: (msg: string, detail?: string) => push('warning', msg, detail, 4000),
    error: (msg: string, detail?: string) => push('error', msg, detail, 5000),
  }
}
