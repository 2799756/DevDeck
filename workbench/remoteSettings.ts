import qrCode from 'qrcode-generator'
import { computed, ref, watch } from 'vue'
import type { createApi } from './api'
import type { PanelState } from './panel'
import type { createServices } from './services'

export type RemoteMode = 'lan' | 'tailscale' | 'manual'
export interface RemoteRoute {
  mode: 'lan' | 'tailscale'
  origin: string
  label: string
}

const defaultGrants = () => ({
  execute: false,
  write: false,
  respond: false,
  approve: false,
  changes: false,
  logs: false,
  services: [] as string[],
})

export interface RemoteState {
  grants: ReturnType<typeof defaultGrants>
  enabled: boolean
  paired: boolean
  mode: RemoteMode
  origin: string
  project: string
  projects: string[]
  port: number
  remember: boolean
  fingerprint: string
  invite: string
  pin: string
  code: string
}

const modeLabels: Record<RemoteMode, string> = {
  lan: '局域网',
  tailscale: 'Tailscale',
  manual: '手动地址',
}

export function remoteSettings(
  state: PanelState,
  api: ReturnType<typeof createApi>,
  services: ReturnType<typeof createServices>,
) {
  const remoteVisible = computed(() => services.workspaceView.value === 'remote')
  const remote = ref<RemoteState>({
    grants: defaultGrants(),
    enabled: false,
    paired: false,
    mode: 'lan',
    origin: '',
    project: '',
    projects: [],
    port: 17836,
    remember: true,
    fingerprint: '',
    invite: '',
    pin: '',
    code: '',
  })
  const remoteBusy = ref(false)
  const remoteError = ref('')
  const remoteLink = ref('')
  const remoteRoutes = ref<RemoteRoute[]>([])
  const remoteDiscovering = ref(false)
  const remoteServices = ref<{ id: string; name: string }[]>([])

  let until = 0
  let discoverSeq = 0
  let portTimer = 0
  let routePickedByUser = false
  let selectedRouteMode: RemoteMode | '' = ''
  let selectedRouteLabel = ''
  let manualOriginDraft = ''

  const remoteQR = computed(() => {
    if (!remoteLink.value) return ''
    try {
      const code = qrCode(0, 'M')
      code.addData(remoteLink.value)
      code.make()
      return code.createDataURL(4)
    } catch {
      return ''
    }
  })

  const projectNames = computed(() => new Map(state.projects.value.map(p => [p.ID, p.Name])))
  const preferredRemoteProjectName = computed(() => projectNames.value.get(remote.value.project) || '')
  const authorizedRemoteProjectNames = computed(() => {
    const ids = remote.value.projects.length
      ? remote.value.projects
      : (remote.value.project ? [remote.value.project] : [])
    return ids.map(id => projectNames.value.get(id) || id)
  })
  const canStartRemote = computed(() => {
    const r = remote.value
    return !r.enabled &&
      !!r.project &&
      r.projects.includes(r.project) &&
      !!r.origin.trim() &&
      Number.isInteger(r.port) &&
      r.port >= 1 &&
      r.port <= 65535
  })

  function remoteModeLabel(mode: string) {
    return modeLabels[mode as RemoteMode] || mode || '手动地址'
  }

  function openRemote() {
    services.expanded.value = false
    services.workspaceView.value = 'remote'
  }

  function syncDefaultProjects() {
    if (remote.value.enabled) return
    const validIds = new Set(state.projects.value.map(p => p.ID).filter(Boolean))
    const filtered = remote.value.projects.filter(id => validIds.has(id))
    let primary = validIds.has(remote.value.project) ? remote.value.project : ''
    if (!primary) {
      if (filtered.length) primary = filtered[0]
      else if (state.project.value?.ID && validIds.has(state.project.value.ID)) primary = state.project.value.ID
      else primary = state.projects.value[0]?.ID || ''
    }
    remote.value.project = primary
    remote.value.projects = primary ? [primary, ...filtered.filter(id => id !== primary)] : []
  }

  watch(() => state.projects.value, syncDefaultProjects, { immediate: true })

  function toggleRemoteProject(id: string) {
    if (remote.value.enabled || remoteBusy.value || !id) return
    const list = remote.value.projects
    if (list.includes(id)) {
      const remaining = list.filter(item => item !== id)
      remote.value.projects = remaining
      if (remote.value.project === id) remote.value.project = remaining[0] || ''
      return
    }
    const primary = remote.value.project || id
    remote.value.project = primary
    remote.value.projects = [primary, ...list.filter(item => item !== primary), ...(id === primary ? [] : [id])]
  }

  function setPrimaryRemoteProject(id: string) {
    if (remote.value.enabled || remoteBusy.value || !id) return
    const others = remote.value.projects.filter(item => item !== id)
    remote.value.project = id
    remote.value.projects = [id, ...others]
  }

  function selectAllRemoteProjects(all: boolean) {
    if (remote.value.enabled || remoteBusy.value) return
    const ids = state.projects.value.map(p => p.ID).filter(Boolean)
    if (!ids.length) return
    const primary = (remote.value.project && ids.includes(remote.value.project))
      ? remote.value.project
      : (state.project.value?.ID && ids.includes(state.project.value.ID) ? state.project.value.ID : ids[0])
    remote.value.project = primary
    remote.value.projects = all ? [primary, ...ids.filter(id => id !== primary)] : [primary]
  }

  function selectRemoteRoute(route: RemoteRoute) {
    if (remote.value.enabled || remoteBusy.value) return
    if (remote.value.mode === 'manual' && remote.value.origin.trim()) {
      manualOriginDraft = remote.value.origin.trim()
    }
    routePickedByUser = true
    remote.value.mode = route.mode
    remote.value.origin = route.origin
    selectedRouteMode = route.mode
    selectedRouteLabel = route.label
  }

  function selectManualRoute() {
    if (remote.value.enabled || remoteBusy.value) return
    routePickedByUser = true
    const wasDiscovered = remoteRoutes.value.some(r => r.origin === remote.value.origin)
    remote.value.mode = 'manual'
    if (wasDiscovered) remote.value.origin = manualOriginDraft
  }

  function onManualOriginInput(value: string) {
    remote.value.origin = value.trim()
    if (remote.value.mode === 'manual') manualOriginDraft = remote.value.origin
  }

  async function discoverRoutes() {
    if (remote.value.enabled) return
    const port = Number.isInteger(remote.value.port) && remote.value.port >= 1 && remote.value.port <= 65535
      ? remote.value.port
      : 17836
    const seq = ++discoverSeq
    remoteDiscovering.value = true
    try {
      const result = await api.apiRequest<{ routes?: RemoteRoute[] }>('/api/remote', 'POST', { action: 'discover', port })
      if (seq !== discoverSeq || remote.value.enabled) return
      const routes = Array.isArray(result?.routes)
        ? result.routes.filter((r): r is RemoteRoute =>
            !!r && (r.mode === 'lan' || r.mode === 'tailscale') && typeof r.origin === 'string' && !!r.origin.trim())
          .map(r => ({ mode: r.mode, origin: r.origin.trim(), label: String(r.label || modeLabels[r.mode]) }))
        : []
      remoteRoutes.value = routes
      if (remote.value.mode === 'manual' && (routePickedByUser || manualOriginDraft)) {
        return
      }
      if (!routes.length) {
        if (remote.value.mode !== 'manual') {
          remote.value.mode = 'manual'
          remote.value.origin = manualOriginDraft
        }
        return
      }
      const matched =
        (remote.value.origin ? routes.find(r => r.mode === remote.value.mode && r.origin === remote.value.origin) : undefined) ||
        (selectedRouteMode && selectedRouteLabel ? routes.find(r => r.mode === selectedRouteMode && r.label === selectedRouteLabel) : undefined) ||
        (routePickedByUser && selectedRouteMode ? routes.find(r => r.mode === selectedRouteMode) : undefined) ||
        routes[0]
      remote.value.mode = matched.mode
      remote.value.origin = matched.origin
      selectedRouteMode = matched.mode
      selectedRouteLabel = matched.label
    } catch {
      if (seq !== discoverSeq || remote.value.enabled) return
      remoteRoutes.value = []
      if (remote.value.mode !== 'manual') {
        remote.value.mode = 'manual'
        remote.value.origin = manualOriginDraft
      }
    } finally {
      if (seq === discoverSeq) remoteDiscovering.value = false
    }
  }

  watch([remoteVisible, () => remote.value.project], async ([shown, project], [, prevProject], cleanup) => {
    let stale = false
    cleanup(() => { stale = true })
    remoteServices.value = []
    if (!shown || !project) return
    if (!remote.value.enabled && prevProject && prevProject !== project) {
      remote.value.grants.services = []
      remote.value.grants.logs = false
    }
    try {
      const result = await api.apiRequest('/api/remote', 'POST', { action: 'services', project })
      if (!stale && Array.isArray(result)) remoteServices.value = result
    } catch {
      if (!stale) remoteError.value = '服务列表不可用'
    }
  })

  watch(() => remote.value.port, (port, oldPort) => {
    if (typeof window === 'undefined' || !remoteVisible.value || remote.value.enabled || port === oldPort) return
    window.clearTimeout?.(portTimer)
    if (!Number.isInteger(port) || port < 1 || port > 65535) return
    if (typeof window.setTimeout === 'function') {
      portTimer = window.setTimeout(() => {
        if (remoteVisible.value && !remote.value.enabled) void discoverRoutes()
      }, 220)
    }
  })

  async function remoteAction(action: string, options?: { silent?: boolean }) {
    if (remoteBusy.value) return
    remoteBusy.value = true
    if (!options?.silent) remoteError.value = ''
    try {
      const prev = remote.value
      const project = prev.project
      const projectList = project
        ? [project, ...prev.projects.filter(id => id && id !== project)]
        : [...prev.projects]
      const permissions = {
        execute: !!prev.grants.execute,
        write: !!prev.grants.execute && !!prev.grants.write,
        respond: !!prev.grants.respond,
        approve: !!prev.grants.approve,
        changes: !!prev.grants.changes,
        logs: !!prev.grants.logs && prev.grants.services.length > 0,
        services: [...prev.grants.services],
      }
      const raw = await api.apiRequest<Partial<RemoteState>>('/api/remote', 'POST', {
        action,
        mode: prev.mode,
        origin: prev.origin.trim(),
        port: prev.port,
        project,
        projects: projectList,
        remember: !!prev.remember,
        code: prev.code,
        grants: permissions,
      })
      const incomingGrants = raw?.grants
      const data: RemoteState = {
        grants: {
          ...defaultGrants(),
          ...(incomingGrants || {}),
          services: Array.isArray(incomingGrants?.services) ? [...incomingGrants.services] : [],
        },
        enabled: !!raw?.enabled,
        paired: !!raw?.paired,
        mode: raw?.mode === 'lan' || raw?.mode === 'tailscale' || raw?.mode === 'manual' ? raw.mode : prev.mode,
        origin: typeof raw?.origin === 'string' ? raw.origin : '',
        project: typeof raw?.project === 'string' ? raw.project : '',
        projects: Array.isArray(raw?.projects) ? raw.projects.filter((x): x is string => typeof x === 'string' && !!x) : [],
        port: typeof raw?.port === 'number' && raw.port > 0 ? raw.port : prev.port,
        remember: typeof raw?.remember === 'boolean' ? raw.remember : prev.remember,
        fingerprint: typeof raw?.fingerprint === 'string' ? raw.fingerprint : '',
        invite: typeof raw?.invite === 'string' ? raw.invite : '',
        pin: typeof raw?.pin === 'string' ? raw.pin : '',
        code: typeof raw?.code === 'string' ? raw.code : '',
      }
      if (data.enabled) {
        if (data.project && !data.projects.includes(data.project)) data.projects = [data.project, ...data.projects]
        if (!data.project && data.projects.length) data.project = data.projects[0]
      } else if (action === 'status' || action === 'stop') {
        const hasSaved = !!data.origin || !!data.project || data.projects.length > 0
        data.mode = hasSaved && raw?.mode ? data.mode : prev.mode
        data.origin = data.origin || prev.origin
        data.port = hasSaved && raw?.port ? data.port : prev.port
        data.project = data.project || prev.project
        data.projects = data.projects.length
          ? data.projects
          : (prev.projects.length ? prev.projects : (data.project ? [data.project] : []))
        if (data.project && !data.projects.includes(data.project)) data.projects = [data.project, ...data.projects]
        data.remember = hasSaved && typeof raw?.remember === 'boolean' ? data.remember : prev.remember
        if (!incomingGrants) data.grants = prev.grants
        data.fingerprint = ''
      }
      if (data.invite) {
        until = Date.now() + 120000
        remoteLink.value = data.origin + '/#invite=' + data.invite
        data.invite = ''
      }
      if (!data.enabled || data.code || data.paired || action === 'cancel' || action === 'revoke' || action === 'stop' || Date.now() >= until) {
        remoteLink.value = ''
        if (!data.enabled || action === 'revoke' || action === 'stop') until = 0
      }
      remote.value = data
      if (!data.enabled) {
        syncDefaultProjects()
        if (action === 'stop' && remoteVisible.value) void discoverRoutes()
      }
    } catch (err) {
      if (!options?.silent) remoteError.value = String(err instanceof Error ? err.message : err)
    } finally {
      remoteBusy.value = false
    }
  }

  watch(remoteVisible, async (shown, _, cleanup) => {
    if (!shown) return
    let active = true
    let poll = 0
    cleanup(() => {
      active = false
      if (typeof window !== 'undefined') {
        window.clearInterval?.(poll)
        window.clearTimeout?.(portTimer)
      }
    })
    syncDefaultProjects()
    await remoteAction('status')
    if (!active) return
    if (!remote.value.enabled) void discoverRoutes()
    if (typeof window !== 'undefined' && typeof window.setInterval === 'function') {
      poll = window.setInterval(() => {
        if (!document.hidden && (remoteLink.value || remote.value.code || remote.value.pin)) void remoteAction('status')
      }, 2500)
    }
  })

  if (state.isBrowser && !state.mockHost) {
    void remoteAction('status', { silent: true })
  }

  async function copyRemoteLink() {
    await api.copyPlainText(remoteLink.value, '已复制一次性邀请链接')
  }

  async function copyRemoteFingerprint() {
    if (!remote.value.fingerprint) return
    await api.copyPlainText(remote.value.fingerprint, '已复制证书指纹')
  }

  return {
    remote,
    remoteVisible,
    openRemote,
    remoteQR,
    remoteRoutes,
    remoteDiscovering,
    discoverRoutes,
    selectRemoteRoute,
    selectManualRoute,
    onManualOriginInput,
    remoteServices,
    remoteError,
    remoteBusy,
    remoteAction,
    remoteLink,
    copyRemoteLink,
    copyRemoteFingerprint,
    toggleRemoteProject,
    setPrimaryRemoteProject,
    selectAllRemoteProjects,
    canStartRemote,
    preferredRemoteProjectName,
    authorizedRemoteProjectNames,
    remoteModeLabel,
  }
}
