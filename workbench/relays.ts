import { computed, nextTick, onScopeDispose, reactive, ref, watch, type Ref } from 'vue'
import { confirmAction } from './confirm'
import type { Packet, Relay } from './types'
import type { PanelState } from './panel'

export type RelayProbeState = {
  status: 'ok' | 'warn' | 'err'
  kind: 'probe' | 'test'
  label: string
  detail: string
  at: number
}

type RelayAction = 'saveRelay' | 'listRelayModels' | 'deleteRelay' | 'probeRelay' | 'testRelay'

const maxExtraKeys = 15

// 账号目录只保存公开字段，密钥和额外密钥在提交、取消、切页或关闭时立刻清空。
export function createRelays(state: PanelState, hub: Ref<boolean>, create: (project: string) => void) {
  const models = ref<string[]>([])
  const modelsFetched = ref(false)
  const modelMenuOpen = ref(false)
  const modelFiltering = ref(false)
  const modelHighlight = ref(-1)
  const preset = ref('')
  const protocols: Record<string, string> = {
    chat: 'Chat Completions',
    responses: 'Responses',
    messages: 'Anthropic Messages',
  }
  const protocolShorts: Record<string, string> = {
    chat: 'Chat',
    responses: 'Responses',
    messages: 'Messages',
  }
  const effortLevels = ['minimal', 'low', 'medium', 'high', 'xhigh'] as const
  const accounts = ref<Relay[]>([])
  const form = ref<Relay>()
  const formTitle = ref('')
  const key = ref('')
  const extraKeys = ref<string[]>([])
  const replaceKeys = ref(false)
  const advancedOpen = ref(false)
  const notice = ref('')
  const noticeTone = ref<'' | 'ok' | 'warn' | 'err'>('')
  const error = ref('')
  const open = ref(false)
  const pending = ref(0)
  const checking = ref(false)
  const checkingId = ref('')
  const checkingAction = ref<'' | RelayAction>('')
  const probeStatus = ref<Record<string, RelayProbeState>>({})
  const collapsedGroups = ref<Record<string, boolean>>({})
  const selected = computed(() => accounts.value.find(a => a.ID === state.active.value?.RelayID))
  let original = ''
  let seq = Date.now()
  let pendingAction: '' | RelayAction = ''
  let pendingTargetId = ''
  let pendingFromForm = false
  let pendingModelChanged = false

  const formDirty = computed(() =>
    !!form.value && (
      !!key.value ||
      replaceKeys.value ||
      extraKeys.value.some(k => k.length > 0) ||
      JSON.stringify(form.value) !== original
    )
  )

  const presets = [
    { name: 'OpenAI', base: 'https://api.openai.com/v1' },
    { name: 'Anthropic', base: 'https://api.anthropic.com/v1' },
    { name: 'DeepSeek', base: 'https://api.deepseek.com/v1' },
    { name: 'OpenRouter', base: 'https://openrouter.ai/api/v1' },
    { name: '通义千问', base: 'https://dashscope.aliyuncs.com/compatible-mode/v1' },
    { name: '智谱', base: 'https://open.bigmodel.cn/api/paas/v4' },
    { name: 'Kimi', base: 'https://api.moonshot.cn/v1' },
    { name: '硅基流动', base: 'https://api.siliconflow.cn/v1' },
    { name: 'Gemini', base: 'https://generativelanguage.googleapis.com/v1beta/openai' },
    { name: 'Groq', base: 'https://api.groq.com/openai/v1' },
    { name: '自定义', base: '' },
  ]

  // 返回紧凑的协议短标签，用于摘要行和只读元信息。
  function protocolShort(proto: string) {
    return protocolShorts[proto] || proto
  }

  // 提取接口地址的主机名，自定义中转站用主机作为分组主标题。
  function hostLabel(base: string) {
    if (!base) return ''
    try {
      return new URL(base).host || base
    } catch {
      return base
    }
  }

  // 按 ID 查找已保存的 API 账号名称。
  function accountName(id?: string) {
    if (!id) return ''
    return accounts.value.find(a => a.ID === id)?.Name || ''
  }

  // 统计该 API 账号当前运行中的会话数量。
  function runningCount(id: string) {
    return state.saved.value.filter(s => s.RelayID === id && state.busy(s)).length
  }

  // 生成不与现有账号重名的候选名称，限制在 64 字符内。
  function uniqueName(baseLabel: string) {
    const clean = baseLabel.trim().slice(0, 60) || 'API 账号'
    let name = clean
    for (let n = 2; accounts.value.some(a => a.Name.toLowerCase() === name.toLowerCase()); n++) {
      const suffix = ' ' + n
      name = clean.slice(0, 64 - suffix.length) + suffix
    }
    return name
  }

  // 为常用供应商或同站新增生成不重名的初始名称，保留手动输入的名称。
  function suggestName(base: string, fallbackHost = false) {
    const label = presets.find(p => p.base === base)?.name
    if (label && base) return uniqueName(label)
    if (fallbackHost && base) return uniqueName(hostLabel(base))
    return ''
  }

  // 将冗长的网络报错压缩为适合胶囊展示的短文案，完整原文保留在 title 中。
  function shortError(msg: string) {
    const clean = msg.replace(/，可手动填写模型 ID$/, '').trim()
    const http = clean.match(/HTTP\s*\d{3}/i)?.[0]
    const head = clean.split(/[，。]/)[0].trim()
    if (http && !head.includes(http)) return `${http} ${head}`.slice(0, 26)
    return head.length > 26 ? head.slice(0, 25) + '…' : (head || '连接失败')
  }

  // 解析后端 probeRelay / testRelay 回执，供对应账号行持久展示状态和延迟。
  function parseProbeNotice(action: 'probeRelay' | 'testRelay', msg: string): RelayProbeState {
    const at = Date.now()
    if (action === 'testRelay') {
      if (msg.includes('调用成功')) {
        const ms = msg.match(/(\d+)\s*ms/)?.[1]
        return {
          status: 'ok',
          kind: 'test',
          label: ms ? `✓ 调用成功 · ${ms} ms` : '✓ 调用成功',
          detail: msg,
          at,
        }
      }
      return { status: 'err', kind: 'test', label: '✗ ' + shortError(msg), detail: msg, at }
    }
    const match = msg.match(/(\d+)\s*个模型\s*·\s*(\d+)\s*ms/)
    if (match) {
      if (msg.includes('未找到所填模型')) {
        return {
          status: 'warn',
          kind: 'probe',
          label: `! ${match[1]} 模型 · ${match[2]} ms · 未含所填模型`,
          detail: msg,
          at,
        }
      }
      return {
        status: 'ok',
        kind: 'probe',
        label: `✓ ${match[1]} 模型 · ${match[2]} ms`,
        detail: msg,
        at,
      }
    }
    if (msg.includes('没有可用的模型列表')) {
      return { status: 'warn', kind: 'probe', label: '! 无模型目录', detail: msg, at }
    }
    return { status: 'err', kind: 'probe', label: '✗ ' + shortError(msg), detail: msg, at }
  }

  // 模型列表只对应本次选择的接口和凭据。
  function clearModels() {
    models.value = []
    modelsFetched.value = false
    modelMenuOpen.value = false
    modelFiltering.value = false
    modelHighlight.value = -1
    notice.value = ''
    noticeTone.value = ''
  }

  // 更换接口后必须重新填写密钥，避免跨站发送。
  function clearKeys() {
    clearModels()
    key.value = ''
    extraKeys.value = []
    replaceKeys.value = false
    if (form.value && !form.value.ID) form.value.Rotate = false
  }

  // 离开当前行时立即清除尚未提交的密钥、额外密钥和模型列表。
  function cancel() {
    original = preset.value = key.value = formTitle.value = ''
    extraKeys.value = []
    replaceKeys.value = false
    advancedOpen.value = false
    models.value = []
    modelsFetched.value = false
    modelMenuOpen.value = false
    modelFiltering.value = false
    modelHighlight.value = -1
    form.value = undefined
  }

  // 取消变更需确认，空列表保留可以直接填写的新账号。
  async function closeEditor() {
    const draft = form.value
    if (!draft || pending.value || checking.value) return
    if (formDirty.value) {
      if (!await confirmAction('放弃修改', '放弃本次修改并清空刚输入的密钥？', true)) return
      if (draft !== form.value || pending.value || checking.value) return
    }
    notice.value = ''
    noticeTone.value = ''
    cancel()
    if (open.value && !accounts.value.length && !error.value) edit()
  }

  // 滚动并聚焦当前编辑表单的名称或密钥输入框。
  function focusEditor(prefer: 'auto' | 'name' | 'key' = 'auto') {
    nextTick(() => {
      if (typeof document === 'undefined') return
      const root = document.querySelector<HTMLElement>('.relayFormActive')
      if (!root) return
      const reduced = typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
      root.scrollIntoView?.({ behavior: reduced ? 'auto' : 'smooth', block: 'nearest' })
      const nameInput = root.querySelector<HTMLInputElement>('input[data-relay-focus="name"]')
      const keyInput = root.querySelector<HTMLInputElement>('input[data-relay-focus="key"]')
      const target = prefer === 'key'
        ? (keyInput || nameInput)
        : prefer === 'name'
          ? (nameInput || keyInput)
          : (!nameInput?.value.trim() ? nameInput : (keyInput || nameInput))
      target?.focus?.()
    })
  }

  watch(hub, v => {
    if (!v) open.value = false
  }, { flush: 'sync' })
  watch(open, v => {
    if (!v) cancel()
  }, { flush: 'sync' })
  watch(() => open.value && !accounts.value.length && !error.value, empty => {
    if (empty && !form.value) edit()
  })

  if (typeof document !== 'undefined') {
    // 点击组件外部时关闭模型候选浮层。
    const onDocClick = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null
      if (modelMenuOpen.value && !target?.closest?.('.relayModelCombo')) {
        modelMenuOpen.value = false
        modelHighlight.value = -1
      }
    }
    document.addEventListener('click', onDocClick)
    onScopeDispose(() => document.removeEventListener('click', onDocClick))
  }

  // 切换供应商时清空旧密钥和模型，仍允许在表单中自由调整请求协议。
  function applyPreset(base: string) {
    const a = form.value
    if (!a || a.ID || !presets.some(p => p.base === base) || checking.value || pending.value) return
    if (!a.Name || a.Name === suggestName(preset.value)) a.Name = suggestName(base)
    preset.value = base
    clearKeys()
    Object.assign(a, {
      Base: base,
      Model: '',
      Effort: '',
      Protocol: base === 'https://api.anthropic.com/v1' ? 'messages' : 'chat',
    })
  }

  // 切换请求协议时清空已拉取的模型目录，Anthropic Messages 自动清空推理强度。
  function setProtocol(proto: string) {
    const a = form.value
    if (!a || a.ID || !(proto in protocols) || checking.value || pending.value) return
    a.Protocol = proto
    if (proto === 'messages') a.Effort = ''
    clearModels()
  }

  // 按完整接口根地址分组，同一主机上的不同网关保持独立。
  const groups = computed(() => {
    const byBase = new Map<string, Relay[]>()
    for (const a of accounts.value) {
      if (!byBase.has(a.Base)) byBase.set(a.Base, [])
      byBase.get(a.Base)!.push(a)
    }
    return [...byBase].map(([base, items]) => ({
      base,
      items,
      host: hostLabel(base),
      label: presets.find(p => p.base === base)?.name || hostLabel(base),
      defaultProtocol: items[0]?.Protocol || 'chat',
    }))
  })

  // 按名称、模型、协议、供应商、备用账号或接口地址过滤分组。
  function filteredGroups(query: string) {
    const terms = (query || '').trim().toLowerCase().split(/\s+/).filter(Boolean)
    if (!terms.length) return groups.value
    return groups.value.map(g => ({
      ...g,
      items: g.items.filter(a => {
        const text = [
          g.label,
          g.host,
          a.Name,
          a.Model,
          a.Protocol,
          protocols[a.Protocol] || a.Protocol,
          protocolShort(a.Protocol),
          a.Base,
          a.Effort || '',
          a.FallbackID ? accountName(a.FallbackID) : '',
        ].join(' ').toLowerCase()
        return terms.every(t => text.includes(t))
      }),
    })).filter(g => g.items.length > 0)
  }

  // 切换单个接口分组的折叠/展开状态。
  function toggleGroup(base: string) {
    collapsedGroups.value[base] = !collapsedGroups.value[base]
  }

  // 判断分组是否处于折叠态，搜索中或组内有正在编辑的账号时自动保持展开。
  function isGroupCollapsed(base: string, searching = false) {
    if (searching) return false
    if (form.value?.ID && form.value.Base === base) return false
    return !!collapsedGroups.value[base]
  }

  // 首次修改或新建时复制公开字段，不向界面取回原密钥。
  function edit(a?: Relay, seedBase?: string, seedProtocol?: string) {
    cancel()
    notice.value = ''
    noticeTone.value = ''
    if (a) {
      preset.value = presets.some(p => p.base === a.Base) ? a.Base : ''
      form.value = { ...a }
      formTitle.value = ''
      collapsedGroups.value[a.Base] = false
    } else {
      const base = seedBase !== undefined ? seedBase : presets[0].base
      preset.value = presets.some(p => p.base === base) ? base : ''
      const protocol = seedProtocol && seedProtocol in protocols
        ? seedProtocol
        : (base === 'https://api.anthropic.com/v1' ? 'messages' : 'chat')
      form.value = {
        ID: '',
        Name: suggestName(base, seedBase !== undefined && !!base),
        Base: base,
        Model: '',
        Protocol: protocol,
      }
      formTitle.value = seedBase ? '同站新增 API 账号' : '添加 API 账号'
    }
    advancedOpen.value = !!(
      form.value.Effort ||
      form.value.FallbackID ||
      form.value.Rotate ||
      (form.value.KeyCount || 1) > 1
    )
    original = JSON.stringify(form.value)
  }

  // 打开新建表单（可预填同站 Base 和协议），自动滚动并聚焦名称或密钥框。
  async function startAdd(seedBase?: string, seedProtocol?: string) {
    if (error.value || pending.value || checking.value) return
    if (form.value && formDirty.value) {
      if (!await confirmAction('放弃修改', '放弃本次修改并清空刚输入的密钥？', true)) return
      if (error.value || pending.value || checking.value) return
    }
    edit(undefined, seedBase, seedProtocol)
    focusEditor(seedBase ? 'key' : 'auto')
  }

  // 展开或收起单行原位编辑表单，同时间仅展开一行。
  async function toggleEdit(a: Relay) {
    if (error.value || pending.value || checking.value) return
    if (form.value?.ID === a.ID) {
      await closeEditor()
      return
    }
    if (form.value && formDirty.value) {
      if (!await confirmAction('放弃修改', '放弃本次修改并清空刚输入的密钥？', true)) return
      if (error.value || pending.value || checking.value) return
    }
    edit(a)
    focusEditor('name')
  }

  // 复制已有账号的公开配置生成新建草稿，不复制任何密钥。
  async function duplicate(a: Relay) {
    if (error.value || pending.value || checking.value) return
    if (form.value && formDirty.value) {
      if (!await confirmAction('放弃修改', '放弃本次修改并清空刚输入的密钥？', true)) return
      if (error.value || pending.value || checking.value) return
    }
    cancel()
    preset.value = presets.some(p => p.base === a.Base) ? a.Base : ''
    form.value = {
      ID: '',
      Name: uniqueName((a.Name || 'API 账号').trim() + ' 副本'),
      Base: a.Base,
      Model: a.Model,
      Protocol: a.Protocol,
      ...(a.Protocol !== 'messages' && a.Effort ? { Effort: a.Effort } : {}),
      ...(a.FallbackID ? { FallbackID: a.FallbackID } : {}),
      Rotate: false,
    }
    formTitle.value = '复制配置（不含密钥）'
    advancedOpen.value = !!(form.value.Effort || form.value.FallbackID)
    original = JSON.stringify(form.value)
    notice.value = '已复制配置（不含密钥），请填写 API 密钥后保存'
    noticeTone.value = ''
    focusEditor('key')
  }

  // 只有正在填写的账号使用草稿，其余行显示已保存的内容。
  function draftFor(a: Relay) {
    return form.value?.ID === a.ID ? form.value : a
  }

  // 一次只提交一个账号，避免密钥和回执串到其他行。
  function locked(a: Relay) {
    return !!(
      error.value ||
      pending.value ||
      checking.value ||
      form.value && form.value.ID !== a.ID && (!form.value.ID || formDirty.value)
    )
  }

  // 直接更新当前行的副本，未保存前不影响已有会话。
  function change(a: Relay, values: Partial<Relay>) {
    if (locked(a)) return
    if (form.value?.ID !== a.ID) edit(a)
    Object.assign(form.value!, values)
    if (form.value!.Protocol === 'messages' && form.value!.Effort) {
      form.value!.Effort = ''
    }
  }

  // 密钥只在对应账号的草稿中暂存，更新时丢弃上一份模型列表。
  function changeKey(a: Relay, value: string) {
    if (locked(a)) return
    if (form.value?.ID !== a.ID) edit(a)
    key.value = value
    clearModels()
  }

  // 计算该账号在当前草稿下的有效密钥总数（主密钥 + 额外密钥）。
  function effectiveKeyCount(a: Relay) {
    const saved = a.KeyCount || 1
    if (form.value?.ID !== a.ID) return saved
    const typed = extraKeys.value.filter(k => k.trim()).length
    if (!a.ID) return 1 + typed
    if (saved > 1 && !replaceKeys.value) return saved
    return 1 + typed
  }

  // 切换“替换或清空全部额外密钥”模式，取消时立刻清空临时额外密钥。
  function setReplaceKeys(enabled: boolean) {
    if (!form.value || checking.value || pending.value) return
    replaceKeys.value = enabled
    if (!enabled) extraKeys.value = []
  }

  // 新增一个额外密钥输入框（最多 15 个额外密钥，合计 16 个）。
  function addExtraKey() {
    if (!form.value || checking.value || pending.value || extraKeys.value.length >= maxExtraKeys) return
    if (form.value.ID && (form.value.KeyCount || 1) > 1 && !replaceKeys.value) {
      replaceKeys.value = true
    }
    extraKeys.value = [...extraKeys.value, '']
  }

  // 更新指定序号的额外密钥临时值。
  function updateExtraKey(index: number, value: string) {
    if (!form.value || checking.value || pending.value || index < 0 || index >= extraKeys.value.length) return
    const next = [...extraKeys.value]
    next[index] = value
    extraKeys.value = next
  }

  // 删除指定序号的额外密钥输入框。
  function removeExtraKey(index: number) {
    if (!form.value || checking.value || pending.value || index < 0 || index >= extraKeys.value.length) return
    extraKeys.value = extraKeys.value.filter((_, i) => i !== index)
  }

  // 返回可选的备用账号列表（排除当前账号自身）。
  function fallbackOptions(id?: string) {
    return accounts.value.filter(a => a.ID !== id)
  }

  // 为高级设置折叠头生成简短摘要。
  function advancedSummary(a: Relay) {
    const parts: string[] = []
    if (a.Effort && a.Protocol !== 'messages') parts.push('推理 ' + a.Effort)
    if (a.FallbackID) parts.push('备用 ' + (accountName(a.FallbackID) || '已选'))
    const count = effectiveKeyCount(a)
    if (a.Rotate && count > 1) parts.push(`轮询 ${count} 密钥`)
    else if (count > 1) parts.push(`${count} 密钥`)
    return parts.join(' · ')
  }

  // 可搜索模型选择列表：输入时按空格分词过滤，首次展开显示全部已拉取模型。
  const filteredModels = computed(() => {
    if (!models.value.length) return []
    const q = (form.value?.Model || '').trim().toLowerCase()
    if (!modelFiltering.value || !q) return models.value
    const terms = q.split(/\s+/).filter(Boolean)
    return models.value.filter(m => {
      const lower = m.toLowerCase()
      return terms.every(t => lower.includes(t))
    })
  })

  // 已拉取目录但当前手填模型 ID 不在其中时，给出温和提示但不阻断保存。
  const modelUnlisted = computed(() =>
    modelsFetched.value &&
    models.value.length > 0 &&
    !!form.value?.Model.trim() &&
    !models.value.includes(form.value.Model.trim())
  )

  // 模型输入框输入时更新草稿并实时过滤候选模型列表。
  function onModelInput(a: Relay, value: string) {
    change(a, { Model: value })
    modelFiltering.value = true
    modelHighlight.value = -1
    if (models.value.length) modelMenuOpen.value = true
  }

  // 模型输入框获焦时如已有目录则展示完整模型候选浮层。
  function onModelFocus() {
    if (!models.value.length) return
    modelFiltering.value = false
    modelHighlight.value = -1
    modelMenuOpen.value = true
  }

  // 模型输入框失焦时收起候选浮层。
  function onModelBlur() {
    modelMenuOpen.value = false
    modelHighlight.value = -1
  }

  // 切换模型候选浮层的展开/收起状态。
  function toggleModelMenu() {
    if (!models.value.length) return
    modelMenuOpen.value = !modelMenuOpen.value
    if (modelMenuOpen.value) {
      modelFiltering.value = false
      modelHighlight.value = -1
    }
  }

  // 从候选列表中选中一个模型 ID 并收起浮层。
  function pickModel(a: Relay, model: string) {
    change(a, { Model: model })
    modelMenuOpen.value = false
    modelFiltering.value = false
    modelHighlight.value = -1
  }

  // 支持模型候选浮层的上下键选择、回车确认与 Esc 优先关闭浮层。
  function onModelKeydown(a: Relay, e: KeyboardEvent) {
    if (!models.value.length) return
    const visible = filteredModels.value.slice(0, 150)
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      if (!modelMenuOpen.value) {
        modelMenuOpen.value = true
        modelHighlight.value = visible.length ? 0 : -1
      } else if (visible.length) {
        modelHighlight.value = (modelHighlight.value + 1) % visible.length
      }
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      if (!modelMenuOpen.value) {
        modelMenuOpen.value = true
        modelHighlight.value = visible.length - 1
      } else if (visible.length) {
        modelHighlight.value = modelHighlight.value <= 0 ? visible.length - 1 : modelHighlight.value - 1
      }
    } else if (e.key === 'Enter' && modelMenuOpen.value) {
      if (modelHighlight.value >= 0 && visible[modelHighlight.value]) {
        e.preventDefault()
        pickModel(a, visible[modelHighlight.value])
      } else {
        modelMenuOpen.value = false
      }
    } else if (e.key === 'Escape' && modelMenuOpen.value) {
      e.preventDefault()
      e.stopPropagation()
      modelMenuOpen.value = false
      modelHighlight.value = -1
    }
  }

  // 切换已发送会话时新开草稿，避免将历史发给其他站点。
  function choose(id: string) {
    const s = state.active.value
    if (!s || !accounts.value.some(a => a.ID === id)) return
    if (
      state.saved.value.some(t => t.ID === s.ID) ||
      state.busy(s) ||
      state.draft.value?.files.length ||
      state.draft.value?.image ||
      state.draft.value?.loading
    ) {
      create(s.Project)
    }
    const target = state.active.value
    if (!target || state.saved.value.some(t => t.ID === target.ID)) return
    Object.assign(target, { Lead: 'API', RelayID: id, Profile: undefined, ClaudeProfile: undefined, Helper: '', Second: '' })
    Object.assign(state.draft.value, { fast: false, write: false, plan: false, effort: '' })
    state.agentPopover.value = false
    hub.value = false
  }

  // 摘要行一键免费测通（GET /models），结果写入对应账号的会话内状态徽标。
  async function probeRow(a: Relay) {
    if (!a.ID || error.value || pending.value || checking.value) return
    if (form.value && (!form.value.ID || formDirty.value)) return
    await submit('probeRelay', a)
  }

  // 摘要行发起真实调用测试（可能产生少量费用），结果写入对应账号状态徽标。
  async function testRow(a: Relay) {
    if (!a.ID || error.value || pending.value || checking.value) return
    if (form.value && (!form.value.ID || formDirty.value)) return
    await submit('testRelay', a)
  }

  // 统一提交保存、删除、目录拉取、免费测通和实测调用命令，严格隔离临时密钥。
  async function submit(Action: RelayAction, a: Relay) {
    const inForm = !!form.value && form.value.ID === a.ID
    if (Action === 'probeRelay' || (Action === 'testRelay' && !inForm)) {
      if (!a.ID || error.value || pending.value || checking.value) return
      if (form.value && (!form.value.ID || formDirty.value)) return
    } else {
      if (locked(a)) return
      if (Action === 'listRelayModels' && !inForm) edit(a)
      if (Action === 'saveRelay' && (!form.value || form.value.ID !== a.ID || !form.value.Name.trim())) return
      if (Action === 'testRelay' && (!form.value || !form.value.Base.trim() || !form.value.Model.trim())) return
    }

    let RelayPayload: Partial<Relay> & { Key?: string; ExtraKeys?: string[] }
    let modelChanged = false

    if (Action === 'deleteRelay' || Action === 'probeRelay' || (Action === 'testRelay' && !inForm)) {
      RelayPayload = { ID: a.ID }
    } else if (Action === 'saveRelay') {
      const draft = { ...form.value! }
      if (draft.Protocol === 'messages' && draft.Effort) draft.Effort = ''
      const saved = draft.ID ? accounts.value.find(x => x.ID === draft.ID) : undefined
      modelChanged = !!saved && saved.Model !== draft.Model
      const hasSavedExtras = (draft.KeyCount || 1) > 1
      const cleanedExtras = extraKeys.value.map(k => k.trim()).filter(Boolean)
      const sendExtras = draft.ID
        ? (hasSavedExtras ? replaceKeys.value : cleanedExtras.length > 0)
        : cleanedExtras.length > 0
      const finalCount = draft.ID && hasSavedExtras && !replaceKeys.value ? (draft.KeyCount || 1) : (1 + cleanedExtras.length)
      if (finalCount < 2 && draft.Rotate) draft.Rotate = false
      RelayPayload = {
        ...draft,
        Key: key.value,
        ...(sendExtras ? { ExtraKeys: cleanedExtras } : {}),
      }
      // 安全红线：构造请求后立即清空所有临时密钥状态。
      key.value = ''
      extraKeys.value = []
      replaceKeys.value = false
    } else {
      RelayPayload = { ...draftFor(a), Key: key.value }
    }

    pending.value = ++seq
    pendingAction = Action
    pendingTargetId = a.ID || '__new__'
    pendingFromForm = inForm && Action !== 'probeRelay' && Action !== 'deleteRelay'
    pendingModelChanged = modelChanged
    checkingId.value = pendingTargetId
    checkingAction.value = Action
    if (pendingFromForm || Action === 'deleteRelay') {
      notice.value = ''
      noticeTone.value = ''
    }
    if (Action === 'listRelayModels') {
      models.value = []
      modelsFetched.value = false
      modelMenuOpen.value = false
    }
    try {
      await window.workbenchCommand({ Action, Relay: RelayPayload, ID: 0, SendID: seq })
    } catch {
      pending.value = 0
      pendingAction = ''
      pendingTargetId = ''
      pendingFromForm = false
      pendingModelChanged = false
      checkingId.value = ''
      checkingAction.value = ''
      notice.value = '操作失败，请检查工作台连接'
      noticeTone.value = 'err'
    }
  }

  // 快照永远不回填凭据，同时按序列号回写表单提示和行级测通状态。
  function receive(p: Packet) {
    const list = p.Relays || []
    accounts.value = list
    error.value = p.RelayError || ''
    checking.value = !!p.RelayBusy

    const validIds = new Set(list.map(a => a.ID))
    for (const id of Object.keys(probeStatus.value)) {
      if (!validIds.has(id)) delete probeStatus.value[id]
    }

    if (pending.value && p.RelaySeq === pending.value) {
      const msg = p.RelayNotice || ''
      if (form.value && p.RelayModels) {
        models.value = p.RelayModels
        modelsFetched.value = true
        modelFiltering.value = false
        modelHighlight.value = -1
        if (!form.value.Model && models.value.length === 1) {
          form.value.Model = models.value[0]
        } else if (!form.value.Model && models.value.length > 1) {
          modelMenuOpen.value = true
        }
      }
      if (pendingFromForm || pendingAction === 'deleteRelay' || pendingAction === 'saveRelay') {
        notice.value = msg
        if (!checking.value && msg) {
          if (pendingAction === 'testRelay') {
            noticeTone.value = msg.includes('调用成功') ? 'ok' : 'err'
          } else if (pendingAction === 'listRelayModels') {
            noticeTone.value = p.RelayModels?.length ? 'ok' : msg.includes('没有可用') ? 'warn' : 'err'
          } else {
            noticeTone.value = 'err'
          }
        } else {
          noticeTone.value = ''
        }
      }
      if (!checking.value) {
        const doneAction = pendingAction
        const doneTarget = pendingTargetId
        const clearStaleProbe = pendingModelChanged
        pending.value = 0
        pendingAction = ''
        pendingTargetId = ''
        pendingFromForm = false
        pendingModelChanged = false
        checkingId.value = ''
        checkingAction.value = ''
        if ((doneAction === 'probeRelay' || doneAction === 'testRelay') && doneTarget && doneTarget !== '__new__' && msg) {
          probeStatus.value[doneTarget] = parseProbeNotice(doneAction, msg)
        }
        if (doneAction === 'saveRelay' && !msg) {
          if (clearStaleProbe && doneTarget && doneTarget !== '__new__') {
            delete probeStatus.value[doneTarget]
          }
          cancel()
        } else if (doneAction === 'deleteRelay' && !msg) {
          cancel()
        }
      }
    }
  }

  return reactive({
    preset,
    protocols,
    protocolShort,
    effortLevels,
    clearModels,
    models,
    modelsFetched,
    modelMenuOpen,
    filteredModels,
    modelUnlisted,
    modelHighlight,
    onModelInput,
    onModelFocus,
    onModelBlur,
    onModelKeydown,
    pickModel,
    toggleModelMenu,
    groups,
    filteredGroups,
    toggleGroup,
    isGroupCollapsed,
    clearKeys,
    presets,
    applyPreset,
    setProtocol,
    accounts,
    accountName,
    runningCount,
    selected,
    open,
    form,
    formTitle,
    formDirty,
    key,
    extraKeys,
    replaceKeys,
    setReplaceKeys,
    addExtraKey,
    updateExtraKey,
    removeExtraKey,
    effectiveKeyCount,
    fallbackOptions,
    advancedOpen,
    advancedSummary,
    notice,
    noticeTone,
    error,
    probeStatus,
    checkingId,
    checkingAction,
    edit,
    startAdd,
    toggleEdit,
    duplicate,
    probeRow,
    testRow,
    change,
    changeKey,
    draftFor,
    locked,
    choose,
    submit,
    receive,
    cancel,
    closeEditor,
    busy: computed(() => !!pending.value || checking.value),
  })
}
