import { reactive } from 'vue'
import { formatModelName as defaultName } from './format'

// 和模型收藏采用相同的提供商与模型 ID 范围，所有分屏共用显示名。
const names = reactive(new Map<string, string>())
const prefix = 'orvix.modelName.'

export function formatModelName(id: string, agent = '') {
  if (!agent || !id) return defaultName(id, agent)
  const key = prefix + agent + '|' + id
  if (!names.has(key)) {
    let saved = ''
    try { saved = window.localStorage?.getItem(key) || '' } catch {}
    names.set(key, saved)
  }
  return names.get(key) || defaultName(id, agent)
}

export function saveModelName(agent: string, id: string, value: string) {
  const key = prefix + agent + '|' + id
  const name = value.trim() === defaultName(id, agent) ? '' : value.trim()
  if (name) window.localStorage.setItem(key, name)
  else window.localStorage.removeItem(key)
  names.set(key, name)
}
