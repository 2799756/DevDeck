import { createSettings } from './settings'
import { createChat } from './chat'
import { createServices } from './services'
import { createUsage } from './usage'
import { createGit } from './git'
import { createApi } from './api'
import { computed, nextTick, ref } from 'vue'
import type { Status, OpenerInfo, Project, Model, Session, Draft, ChatActions } from './types'
import { renderMarkdown, agentIconSvg, agentMeta, formatEffortLabel, formatEffortShort, formatModelName, stripAnsiText } from './format'
import { agentBadge, formatDuration } from './api'
import { createApp } from 'vue'
declare function render(): unknown

// 集中维护多个面板共用的响应式状态和命令通道。
function createState() {
  const isBrowser = typeof window !== 'undefined' && typeof document !== 'undefined' && typeof fetch === 'function'
  const mockHost = typeof window.workbenchCommand === 'function'

  const connectionState = ref<'online' | 'reconnecting' | 'unauthorized'>('online')
  const darkTheme = ref(false)
  const sidebarOpen = ref(true)
  const pinned = ref(false)
  const hasFork = ref(false)
  const openers = ref<OpenerInfo[]>([])
  const agentPopover = ref(false)
  const projects = ref<Project[]>([])
  const saved = ref<Session[]>([])
  const empty = ref<Session[]>([])
  const sessions = computed(() => [...empty.value, ...saved.value])
  const drafts = ref<Record<number, Draft>>({})
  const current = ref(0)
  const filter = ref<Status | '全部' | '任务' | '草稿'>('全部')
  const statuses: Status[] = ['等待中', '已停止', '超时', '进行中', '待确认', '已完成', '失败', '已归档']
  const active = computed(() => sessions.value.find(s => s.ID === current.value))
  const project = computed(() => projects.value.find(p => p.ID === active.value?.Project))
  const draft = computed(() => drafts.value[current.value])
  const models = ref<Model[]>([])
  const efforts = computed(() => models.value.find(m => m.Model === draft.value?.model)?.SupportedReasoningEfforts ?? [])
  const history = ref<HTMLElement>()
  const editor = ref<HTMLTextAreaElement>()
  const notice = ref('')
  const modelError = ref('')
  const pending = ref(new Map<number, { seq: number; text: string; files?: string[]; images?: string[] }>())
  const deleting = ref(0)
  const limit = ref(3)
  const targetProject = ref('')
  const selectedIDs = ref<number[]>([])
  const query = ref('')
  const center=ref(false)
  const alerts=ref(false)
  const shortcuts=ref(true)
  const stars = ref<string[]>([])
  const agy = ref<string[]>([])
  const agyError = ref('')
  const contextOpen = ref(false)
  // 判断会话是否正在处理或等待回执。
  function busy(s: Session) {
    return s.Status === '等待中' || s.Status === '进行中' || s.Status === '待确认' || pending.value.has(s.ID)
  }

  // 统一发送命令，失败时解除发送锁。
  async function command(Action: string, ID = current.value, Request?: object, ApprovalID?: string, SendID?: number) {
    try {
      await window.workbenchCommand({ Action, ID, Request, ApprovalID, SendID })
    } catch (err) {
      if (SendID && pending.value.get(ID)?.seq === SendID) {
        pending.value.delete(ID)
      }
      notice.value = String((err as Error)?.message || err)
    }
  }

  // 等待消息渲染后滚动到底部。
  const scrollLocked=ref(false), atBottom=ref(true)
  // 只在跟随模式下自动滚动。
  function scroll() {
    nextTick(() => {
      if (!scrollLocked.value && history.value) history.value.scrollTop = history.value.scrollHeight
    })
  }
  return {
    isBrowser, mockHost, connectionState, darkTheme, sidebarOpen, pinned,
    hasFork, openers, agentPopover, projects, saved, empty,
    sessions, drafts, current, filter, statuses, active,
    project, draft, models, efforts, history, editor,
    notice, modelError, pending, deleting, limit, targetProject,
    selectedIDs, query, center, alerts, shortcuts, stars,
    agy, agyError, contextOpen, busy, command, scroll, scrollLocked, atBottom,
  }
}

export type PanelState = ReturnType<typeof createState>

// 延迟转发用户操作，避免服务菜单和聊天模块循环初始化。
function setup() {
  const state = createState()
  const actions: ChatActions = {
    visible: id => chat.visible(id),
    select: s => chat.select(s),
    create: id => chat.create(id),
    openContext: s => chat.openContext(s),
    closeDraft: s => chat.closeDraft(s),
    forkAt: i => chat.forkAt(i),
    togglePalette: () => chat.togglePalette(),
  }
  const api = createApi(state)
  const settings = createSettings(state, api)
  const git = createGit(state, api, settings)
  const usage = createUsage(state, api, settings)
  const services = createServices(state, api, git, usage, actions, settings)
  const ready = settings.initSettings(services)
  const chat = createChat(state, api, git, usage, services, settings, ready)
  const {
    connectionState, darkTheme, sidebarOpen, pinned, hasFork, openers,
    agentPopover, projects, saved, current, filter, statuses,
    active, project, draft, models, efforts, history,
    editor, notice, modelError, pending, deleting, limit,
    targetProject, selectedIDs, query, center, alerts, shortcuts,
    agyError, contextOpen, busy, command,
  } = state
  const {
    toast, showToast, copyPlainText,
  } = api
  const {
    limits, dashboard, checking, range, provider, scope,
    modelFilter, providers, lastCall, topUsage, modelKeys, filtered,
    totals, trend, showUsage, keyOf, favorite, choices,
  } = usage
  const {
    framed, maximized, frameAction, frameTarget, startFrameDrag,
    taskMap, dock, expanded, dockSize, servicesOpen, projectMenuId,
    headerMenuOpen, filterMenuOpen, toolsOpen, svcPickerOpen, ctxMenu, logQuery, errorsOnly,
    logPaused, logBox, logSplit, secondTaskID, logQuery2, errorsOnly2,
    logPaused2, logBox2, serviceError, pendingService, collapsed, taskFor,
    currentTask, allTasks, secondTask, live, totalCPU, totalMemory,
    renderedLog1, renderedLog2, logText, logText2, consoleOpen, shellInput,
    shellText, shellRunning, shellBox, renderedShell, slot, shellKey,
    switchSlot, jumpLog, submitLine, shellKeydown, toggleLogSplit, selectSecondTask,
    desktop, focusProject, closePopovers, showContextMenu, runContextItem, openProjectContextMenu,
    openTaskContextMenu, openSessionContextMenu, openMessageContextMenu, openLogContextMenu, openGlobalContextMenu, toggleProjectMenu,
    inspectProject, toggleDock, resizeDock, explainLog, appendLogDivider, openLocalPort,
    settingsOpen, settingsLoading, settingsSaving, settingsTab, settingsError, settingsHasRunning,
    settingsIsNew, settingsDeleteConfirm, settingsStopBeforeDelete, settingsDraft, settingsRuntimes, settingsPlan,
    editingTaskIdx, envMode, envRows, syncEnvToText, switchEnvMode, addEnvRow,
    removeEnvRow, addProjects, openProjectSettings, closeProjectSettings, refreshSettingsRuntime, browseProjectDir,
    browseRuntimeDir, redetectProjectTasks, addSettingsTask, removeSettingsTask, saveProjectSettings, deleteCurrentProject,
    syncAllScripts, clearCommands,
  } = services
  const {
    detached, running, centerTasks, gotoTask, queued, picked,
    filteredProjects, batch, relink, agents, team,
    toggleAgentPopover, visible, backups, backupProject, flushBackup, scheduleBackup,
    listBackups, closeBackups, restoreBackup, removeBackup, messageQuery, historyHTML,
    matchingMessages, reuseMessage, select, reconcile, create, resetSession,
    quickPrompt, transfer, destination, changeModel, modelChanged, openContext,
    transferDraft, compact, closeDraft, retryPrompt, resetAgent, selectLead,
    activeEffort, fastTier, canImage, attachment, attach, pasteImage,
    paths, cursor, commandHints, suffix, options, suggest,
    choose, send, keydown, unavailable, palette, search,
    pick, paletteInput, hits, togglePalette, paletteKey, forkAt,
    stepAt, onHistoryClick,
    followBlock, follow, enqueueFollow, removeFollow, resumeFollow, diagnostics, diagnosing, diagnoseCLI,
  } = chat

  return {
    ...services, ...settings, ...usage, ...chat.controls, ...git,
    isBrowser: state.isBrowser,
    // 从审查页进入独立的只读工作树会话。
    createWorktreeSession(wt: Parameters<typeof git.createWorktreeSession>[0]) {
      git.createWorktreeSession(wt, (projectID, worktreeDir, branch) => chat.create(projectID, worktreeDir, branch))
    },
    worktreeLabel: chat.worktreeLabel, ...chat.taskCenter,
    center, alerts, shortcuts, centerTasks, gotoTask, clearCommands,
    historyHTML, messageQuery, matchingMessages, reuseMessage, scheduleBackup, flushBackup,
    listBackups, backups, backupProject, closeBackups, restoreBackup, removeBackup,
    framed, maximized, frameAction, frameTarget, startFrameDrag, connectionState,
    darkTheme, sidebarOpen, pinned, hasFork, openers, toast,
    showToast, renderMarkdown, stripAnsiText, agentBadge, agentMeta, agentIconSvg,
    formatModelName, formatEffortLabel, formatEffortShort, activeEffort, selectLead, formatDuration,
    onHistoryClick, agentPopover, toggleAgentPopover, resetSession, quickPrompt, commandHints,
    groupedProjects: computed(() => services.groupProjects(filteredProjects.value)),
    filteredProjects, servicesOpen, projectMenuId, headerMenuOpen,
    filterMenuOpen, toolsOpen, svcPickerOpen, ctxMenu, showContextMenu, runContextItem, openProjectContextMenu,
    openTaskContextMenu, openSessionContextMenu, openMessageContextMenu, openLogContextMenu, openGlobalContextMenu, focusProject,
    closePopovers, toggleProjectMenu, consoleOpen, slot, switchSlot, shellKey,
    jumpLog, shellInput, shellText, shellRunning, shellBox, renderedShell,
    submitLine, shellKeydown, taskMap, taskFor, currentTask, allTasks,
    secondTask, secondTaskID, logSplit, toggleLogSplit, selectSecondTask, live,
    totalCPU, totalMemory, dock, expanded, dockSize, logText,
    logText2, renderedLog1, renderedLog2, logQuery, logQuery2, errorsOnly,
    errorsOnly2, logPaused, logPaused2, logBox, logBox2, serviceError,
    pendingService, collapsed, desktop, inspectProject, toggleDock,
    resizeDock, explainLog, appendLogDivider, copyPlainText, openLocalPort, settingsOpen, settingsLoading, settingsSaving, settingsTab, settingsError,
    settingsHasRunning, settingsIsNew, settingsDeleteConfirm, settingsStopBeforeDelete, settingsDraft, settingsRuntimes,
    settingsPlan, editingTaskIdx, envMode, envRows, switchEnvMode, addEnvRow,
    removeEnvRow, syncEnvToText, addProjects, openProjectSettings, closeProjectSettings, refreshSettingsRuntime,
    browseProjectDir, browseRuntimeDir, redetectProjectTasks, addSettingsTask, removeSettingsTask, saveProjectSettings,
    deleteCurrentProject, syncAllScripts, forkAt, stepAt, palette, search, pick,
    hits, paletteInput, togglePalette, paletteKey, unavailable,
    followBlock, follow, resumeFollow, diagnostics, diagnosing, diagnoseCLI, pending, enqueueFollow, removeFollow, attach, attachment,
    pasteImage, canImage, fastTier, choose, suggest, options,
    cursor, suffix, paths, team, providers, lastCall,
    topUsage, modelKeys, agyError, choices, favorite,
    keyOf, dashboard, checking, showUsage, limits, range,
    scope, provider, modelFilter, totals, filtered, trend,
    limit, targetProject, query, selectedIDs, detached, running,
    queued, picked, batch, relink, deleting, projects,
    saved, current, active, project, filter, statuses,
    draft, models, efforts, agents, changeModel, contextOpen,
    transfer, destination, modelChanged, openContext, transferDraft, compact,
    closeDraft, retryPrompt, history, editor, notice, modelError,
    visible, busy, select, create, command, reconcile,
    resetAgent, send, keydown,
  }
}

createApp({ setup, render }).mount('#app')
void window.workbenchCommand({ Action: 'ready', ID: 0 })
