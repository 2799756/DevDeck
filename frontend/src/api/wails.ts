import type { AppState, Project, RunInfo, Task } from '../types/devdeck'
import type { WailsMainApp } from '../vite-env'
import { normalizeStatus } from '../utils/format'

function normalizeTask(raw: Partial<Task> | null | undefined): Task {
  return {
    id: String(raw?.id ?? ''),
    name: String(raw?.name ?? ''),
    command: String(raw?.command ?? ''),
    service: Boolean(raw?.service),
  }
}

export function normalizeProject(raw: Partial<Project> | null | undefined): Project {
  return {
    id: String(raw?.id ?? ''),
    name: String(raw?.name ?? ''),
    dir: String(raw?.dir ?? ''),
    env: typeof raw?.env === 'string' ? raw.env : '',
    tasks: Array.isArray(raw?.tasks) ? raw.tasks.map(normalizeTask) : [],
  }
}

function normalizeRun(raw: Partial<RunInfo> | null | undefined): RunInfo {
  const portsRaw = Array.isArray(raw?.ports) ? raw.ports : []
  const ports = portsRaw
    .map((p) => Number(p))
    .filter((p) => Number.isFinite(p) && p > 0)
  return {
    status: normalizeStatus(raw?.status),
    pid: Number(raw?.pid) || 0,
    cpu: Number(raw?.cpu) || 0,
    memory: Number(raw?.memory) || 0,
    seconds: Number(raw?.seconds) || 0,
    ports,
    error: typeof raw?.error === 'string' ? raw.error : '',
  }
}

function normalizeState(raw: Partial<AppState> | null | undefined): AppState {
  const projects = Array.isArray(raw?.projects)
    ? raw.projects.map(normalizeProject)
    : []
  const runs: Record<string, RunInfo> = {}
  if (raw?.runs && typeof raw.runs === 'object') {
    for (const [taskId, info] of Object.entries(raw.runs)) {
      runs[taskId] = normalizeRun(info)
    }
  }
  return { projects, runs }
}

function toPlainProject(p: Project): Project {
  return {
    id: String(p.id),
    name: String(p.name),
    dir: String(p.dir),
    env: String(p.env ?? ''),
    tasks: (p.tasks ?? []).map((t) => ({
      id: String(t.id),
      name: String(t.name),
      command: String(t.command),
      service: Boolean(t.service),
    })),
  }
}

export function hasWailsApp(): boolean {
  return Boolean(window.go?.main?.App)
}

function getWailsApp(): WailsMainApp | null {
  return window.go?.main?.App ?? null
}

// --- Lightweight browser-only fallback (never used inside Wails) ---
const mockListeners = new Set<(compact: boolean) => void>()

const mockState: AppState = {
  projects: [
    {
      id: 'proj_demo_api',
      name: 'OrderHub API',
      dir: 'D:\\Projects\\orderhub-api',
      env: 'APP_ENV=development\nPORT=8080\nDB_URL=postgres://localhost:5432/orderhub\nAPI_SECRET=dev-secret-9410',
      tasks: [
        { id: 'task_api_srv', name: 'Go HTTP 服务', command: 'go run ./cmd/server', service: true },
        { id: 'task_api_worker', name: '异步队列 Worker', command: 'go run ./cmd/worker', service: true },
        { id: 'task_api_test', name: '单元测试', command: 'go test ./...', service: false },
      ],
    },
    {
      id: 'proj_demo_web',
      name: 'Console Web',
      dir: 'D:\\Projects\\console-web',
      env: 'VITE_API_BASE=http://127.0.0.1:8080\nNODE_ENV=development',
      tasks: [
        { id: 'task_web_dev', name: 'Vite 开发服务', command: 'npm run dev', service: true },
        { id: 'task_web_build', name: '生产构建', command: 'npm run build', service: false },
      ],
    },
  ],
  runs: {
    task_api_srv: {
      status: 'running',
      pid: 14820,
      cpu: 1.8,
      memory: 64.5,
      seconds: 1940,
      ports: [8080],
      error: '',
    },
    task_api_worker: {
      status: 'failed',
      pid: 0,
      cpu: 0,
      memory: 0,
      seconds: 0,
      ports: [],
      error: 'dial tcp 127.0.0.1:6379: connectex: No connection could be made',
    },
    task_web_dev: {
      status: 'running',
      pid: 22104,
      cpu: 3.4,
      memory: 186.2,
      seconds: 812,
      ports: [5173],
      error: '',
    },
  },
}

const mockLogs: Record<string, string> = {
  task_api_srv:
    '\x1b[32m[INFO]\x1b[0m 11:10:02 OrderHub API starting in development mode\n' +
    '\x1b[36m[HTTP]\x1b[0m 11:10:02 Listening on http://127.0.0.1:8080\n' +
    '\x1b[90m[REQ]\x1b[0m  11:12:41 GET /api/v1/health 200 1.2ms\n',
  task_api_worker:
    '\x1b[33m[WARN]\x1b[0m 11:10:05 Connecting to redis://127.0.0.1:6379...\n' +
    '\x1b[31m[ERROR]\x1b[0m 11:10:07 dial tcp 127.0.0.1:6379: connectex: No connection could be made\n',
  task_web_dev:
    '\x1b[32m  VITE v6.2.6\x1b[0m  ready in 312 ms\n' +
    '  ➜  Local:   \x1b[36mhttp://localhost:5173/\x1b[0m\n',
}

function tickMockRuns() {
  for (const run of Object.values(mockState.runs)) {
    if (run.status === 'running') {
      run.seconds += 2
      run.cpu = Math.max(0.2, +(run.cpu + (Math.random() - 0.5) * 0.9).toFixed(1))
      run.memory = Math.max(24, +(run.memory + (Math.random() - 0.5) * 4).toFixed(1))
    }
  }
}

export const devdeckApi = {
  async state(): Promise<AppState> {
    const app = getWailsApp()
    if (app) {
      const res = await app.State()
      return normalizeState(res)
    }
    tickMockRuns()
    return normalizeState(JSON.parse(JSON.stringify(mockState)))
  },

  async saveProject(project: Project): Promise<void> {
    const payload = toPlainProject(project)
    const app = getWailsApp()
    if (app) {
      await app.SaveProject(payload)
      return
    }
    const idx = mockState.projects.findIndex((p) => p.id === payload.id)
    if (idx >= 0) {
      mockState.projects[idx] = payload
    } else {
      mockState.projects.push(payload)
    }
  },

  async removeProject(id: string): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.RemoveProject(id)
      return
    }
    const proj = mockState.projects.find((p) => p.id === id)
    if (proj) {
      for (const t of proj.tasks) {
        delete mockState.runs[t.id]
      }
    }
    mockState.projects = mockState.projects.filter((p) => p.id !== id)
  },

  async pickDir(): Promise<string> {
    const app = getWailsApp()
    if (app) {
      const dir = await app.PickDir()
      return typeof dir === 'string' ? dir : ''
    }
    return 'D:\\Projects\\sample-service'
  },

  async detect(dir: string): Promise<Project> {
    const app = getWailsApp()
    if (app) {
      const res = await app.Detect(dir)
      return normalizeProject(res)
    }
    const baseName = dir.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || 'New Project'
    return {
      id: '',
      name: baseName,
      dir,
      env: 'NODE_ENV=development',
      tasks: [
        { id: '', name: '开发服务', command: 'npm run dev', service: true },
        { id: '', name: '构建', command: 'npm run build', service: false },
      ],
    }
  },

  async run(projectId: string, taskId: string): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.Run(projectId, taskId)
      return
    }
    mockState.runs[taskId] = {
      status: 'running',
      pid: 10000 + Math.floor(Math.random() * 40000),
      cpu: 1.5,
      memory: 88,
      seconds: 1,
      ports: [3000 + Math.floor(Math.random() * 500)],
      error: '',
    }
    mockLogs[taskId] =
      (mockLogs[taskId] || '') +
      `\x1b[32m[START]\x1b[0m ${new Date().toLocaleTimeString()} Process started (preview)\n`
  },

  async stop(taskId: string): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.Stop(taskId)
      return
    }
    mockState.runs[taskId] = {
      status: 'stopped',
      pid: 0,
      cpu: 0,
      memory: 0,
      seconds: 0,
      ports: [],
      error: '',
    }
    mockLogs[taskId] =
      (mockLogs[taskId] || '') +
      `\x1b[90m[STOP]\x1b[0m ${new Date().toLocaleTimeString()} Process stopped\n`
  },

  async restart(projectId: string, taskId: string): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.Restart(projectId, taskId)
      return
    }
    await this.stop(taskId)
    await this.run(projectId, taskId)
  },

  async logs(taskId: string): Promise<string> {
    const app = getWailsApp()
    if (app) {
      const res = await app.Logs(taskId)
      return typeof res === 'string' ? res : ''
    }
    return mockLogs[taskId] || ''
  },

  async clear(taskId: string): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.Clear(taskId)
      return
    }
    mockLogs[taskId] = ''
  },

  async openDir(dir: string): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.OpenDir(dir)
      return
    }
    // Browser preview fallback: no-op
  },

  async openPort(port: number): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.OpenPort(port)
      return
    }
    window.open(`http://127.0.0.1:${port}`, '_blank', 'noopener,noreferrer')
  },

  async compact(enabled: boolean): Promise<void> {
    const app = getWailsApp()
    if (app) {
      await app.Compact(enabled)
      return
    }
    for (const cb of mockListeners) cb(enabled)
  },

  onCompact(callback: (enabled: boolean) => void): () => void {
    const runtime = window.runtime
    if (runtime?.EventsOn) {
      const cancel = runtime.EventsOn('compact', (value: unknown) => {
        callback(Boolean(value))
      })
      return () => {
        if (typeof cancel === 'function') {
          cancel()
        } else {
          runtime.EventsOff?.('compact')
        }
      }
    }
    mockListeners.add(callback)
    return () => {
      mockListeners.delete(callback)
    }
  },
}
