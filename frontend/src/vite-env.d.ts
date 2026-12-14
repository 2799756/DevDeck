/// <reference types="vite/client" />

import type { AppState, Project } from './types/devdeck'

export interface WailsMainApp {
  State(): Promise<AppState>
  SaveProject(p: Project): Promise<void>
  RemoveProject(id: string): Promise<void>
  PickDir(): Promise<string>
  Detect(dir: string): Promise<Project>
  Run(projectId: string, taskId: string): Promise<void>
  Stop(taskId: string): Promise<void>
  Restart(projectId: string, taskId: string): Promise<void>
  Logs(taskId: string): Promise<string>
  Clear(taskId: string): Promise<void>
  OpenDir(dir: string): Promise<void>
  OpenPort(port: number): Promise<void>
  Compact(enabled: boolean): Promise<void>
}

export interface WailsRuntime {
  EventsOn?(eventName: string, callback: (...data: unknown[]) => void): (() => void) | void
  EventsOff?(eventName: string, ...additionalEventNames: string[]): void
  EventsEmit?(eventName: string, ...data: unknown[]): void
}

declare global {
  interface Window {
    go?: {
      main?: {
        App?: WailsMainApp
      }
    }
    runtime?: WailsRuntime
  }
}

export {}
