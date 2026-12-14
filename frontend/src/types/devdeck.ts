export type RunStatus = 'running' | 'stopped' | 'failed' | 'starting'

export interface RunInfo {
  status: RunStatus
  pid: number
  cpu: number
  memory: number // MB
  seconds: number
  ports: number[]
  error: string
}

export interface Task {
  id: string
  name: string
  command: string
  service: boolean
}

export interface Project {
  id: string
  name: string
  dir: string
  env: string // KEY=value lines
  tasks: Task[]
}

export interface AppState {
  projects: Project[]
  runs: Record<string, RunInfo>
}

export interface MetricPoint {
  ts: number
  cpu: number
  memory: number
  running: number
}

export interface ActivePortItem {
  port: number
  projectId: string
  projectName: string
  taskId: string
  taskName: string
}

export type SidebarFilter = 'all' | 'running' | 'failed'
export type ProjectTab = 'tasks' | 'env' | 'settings'
export type ThemeMode = 'dark' | 'light'

export interface ToastItem {
  id: number
  type: 'info' | 'success' | 'warning' | 'error'
  message: string
  detail?: string
}

export interface ConfirmOptions {
  title: string
  message: string
  confirmText?: string
  cancelText?: string
  danger?: boolean
}
