import { computed, ref, watch, type Ref } from 'vue'

const batch = 60

// 默认跟随末尾，跨页定位时只挂载目标附近的一批消息。
export function useHistoryWindow<T extends { i: number }>(rows: Ref<T[]>, current: Ref<number>, query: Ref<string>, filtered: Ref<boolean>) {
  const size = ref(batch)
  const start = ref<number | null>(null)
  const historyOffset = computed(() => Math.min(start.value ?? Infinity, Math.max(0, rows.value.length - size.value)))
  const historyRows = computed(() => rows.value.slice(historyOffset.value, historyOffset.value + size.value))
  const newerCount = computed(() => Math.max(0, rows.value.length - historyOffset.value - size.value))

  // 恢复最新一页，避免沿用其他会话的滚动范围。
  function latest() {
    start.value = null
    size.value = batch
  }

  // 通过原始消息下标定位，兼容审批折叠以及仅显示匹配项。
  function reveal(i: number) {
    const index = rows.value.findIndex(row => row.i === i)
    if (index < 0 || (index >= historyOffset.value && index < historyOffset.value + size.value)) return
    size.value = batch
    start.value = Math.max(0, index - batch / 2)
    if (!newerCount.value) start.value = null
  }

  // 向前扩展时保持当前末尾不动。
  function prepend() {
    const count = Math.min(batch, historyOffset.value)
    if (start.value !== null) start.value = historyOffset.value - count
    size.value += count
  }

  // 读到最新消息后恢复末尾跟随。
  function loadNewer() {
    size.value += Math.min(batch, newerCount.value)
    if (!newerCount.value) start.value = null
  }

  watch([current, query, filtered], () => {
    latest()
    if (query.value.trim()) start.value = 0
  }, { flush: 'sync' })
  return { historyOffset, historyRows, newerCount, reveal, prepend, loadNewer, latest }
}
