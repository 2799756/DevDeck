<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    values: number[]
    color?: string
    height?: number
    width?: number
    minMax?: number
  }>(),
  {
    color: 'var(--accent)',
    height: 28,
    width: 112,
    minMax: 10,
  }
)

const points = computed(() => {
  const vals = props.values.length > 0 ? props.values : [0, 0]
  const data = vals.length === 1 ? [vals[0], vals[0]] : vals
  const max = Math.max(props.minMax, ...data)
  const w = props.width
  const h = props.height
  const pad = 2
  const step = w / Math.max(1, data.length - 1)

  const coords = data.map((v, i) => {
    const x = +(i * step).toFixed(1)
    const ratio = Math.min(1, Math.max(0, v / max))
    const y = +(h - pad - ratio * (h - pad * 2)).toFixed(1)
    return { x, y }
  })

  const line = coords.map((c) => `${c.x},${c.y}`).join(' ')
  const area = `0,${h} ${line} ${w},${h}`
  const last = coords[coords.length - 1]
  return { line, area, last }
})
</script>

<template>
  <svg
    class="sparkline"
    :width="width"
    :height="height"
    :viewBox="`0 0 ${width} ${height}`"
    preserveAspectRatio="none"
    aria-hidden="true"
  >
    <polygon :points="points.area" :fill="color" fill-opacity="0.14" />
    <polyline
      :points="points.line"
      fill="none"
      :stroke="color"
      stroke-width="1.6"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
    <circle :cx="points.last.x" :cy="points.last.y" r="2.2" :fill="color" />
  </svg>
</template>

<style scoped>
.sparkline {
  display: block;
  overflow: visible;
}
</style>
