import type { Ref } from 'vue'

export type Status = '等待中' | '超时' | '已停止' | '进行中' | '待确认' | '已完成' | '失败' | '已归档'
export type OpenerInfo = { key: string; label: string }
export type ServicePhase = 'stopped' | 'starting' | 'running' | 'restarting' | 'failed'
export type ServiceHealthStatus = 'unknown' | 'healthy' | 'unhealthy'
export type ServiceInfo = {
  readySeconds?: number; restartCount?: number; portConflict?: number; conflictPID?: number
  phase?: ServicePhase | string
  healthStatus?: ServiceHealthStatus | string
  healthDetail?: string
  healthAt?: number
  restartAt?: number
  lastErrorLine?: string
  conflictName?: string
  conflictTaskID?: string
  pid: number
  status: string
  seconds: number
  ports: number[] | null
  cpu: number
  memory: number
  error: string
}
export type ServiceTask = {
  DependsOn?: string[]; HealthURL?: string; AutoRestart?: boolean; MaxRestarts?: number
  Dir?: string
  Command?: string
  ReadyTimeoutSec?: number
  HasPrevLog?: boolean
  ErrorCount?: number
  ID: string
  Name: string
  Service: boolean
  Favorite: boolean
  HasLog?: boolean
  HasError?: boolean
  Info: ServiceInfo
}
export type DesktopProjectMeta = {
  Group?: string
  LastUsed?: number
  Dir?: string
  Opener?: string
  RuntimeSummary?: string
}
export type ShellSlotMeta = {
  Slot: number
  Shell: string
  Running: boolean
  LastCmd?: string
  WorktreeDir?: string
}
export type DesktopSnapshot = {
  Revision?: number
  Shells?: ShellOption[]; ShellKind?: string; Projects?: Record<string, DesktopProjectMeta>
  ShellSlots?: ShellSlotMeta[]
  Health?: string
  Pinned?: boolean
  Dark?: boolean
  WorktreeDir?: string
  Console?: string
  Slot?: number
  Output?: string
  ShellRunning?: boolean
  ShellSeq?: number
  ShellTruncated?: boolean
  Tasks: Record<string, ServiceTask[]>
  Watch: string
  Watch2?: string
  Log: string | null
  Log2?: string | null
  LogSeq?: number
  LogSeq2?: number
  LogTruncated?: boolean
  LogTruncated2?: boolean
  Error: string
}
export type LogStreamKind = 'stdout' | 'stderr' | 'system'
export type LogLevelKind = 'info' | 'warn' | 'error'
export type LogEntry = {
  id: number
  atMs: number
  stream: LogStreamKind
  level: LogLevelKind
  raw: string
  taskId?: string
  projectId?: string
  taskName?: string
  continuation?: boolean
}
export type LogSnapshotEvent = {
  entries: LogEntry[]
  hasPrev?: boolean
  truncated?: boolean
  lastId: number
}
export type LogAppendEvent = {
  entries: LogEntry[]
  lastId: number
}
export type LogResetEvent = {
  taskId: string
}
export type DockPlacement = 'auto' | 'bottom' | 'right'
export type DockMode = 'log' | 'terminal' | 'split-term'
export type LogTab = {
  id: string
  projectId?: string
  label: string
  prev?: boolean
}
export type LogTabItem = LogTab & {
  projectName: string
  running: boolean
  failed: boolean
  phase: string
  errorCount: number
  hasPrevLog: boolean
  ports: number[]
}
export type ServiceAction = { op: string; project: string; task: string; group?: string }
export type DesktopExtra = {
  Text?: string
  Opener?: string
  Slot?: number
  Group?: string
  SkipDeps?: boolean
  ForceLog?: boolean
}
export type ProjectEnvFile = {
  name: string
  path?: string
  content?: string
  entries?: { key: string; value: string; secret?: boolean }[]
}
export type ProjectSort = 'manual' | 'recent' | 'name' | 'running'
export type ServiceOverviewExtras = {
  projectMeta: Ref<DesktopSnapshot['Projects']>
  projectSort: Ref<ProjectSort>
  projectGitStatuses: Ref<Record<string, GitRemoteStatus>>
  pendingTasks: Ref<Set<string>>
  taskPendingOp: Ref<Record<string, string>>
  isTaskPending: (taskID: string, projectID?: string) => boolean
  isProjectPending: (projectID: string) => boolean
  isGroupPending: (group: string) => boolean
  isGlobalPending: Ref<boolean>
  focusedProjectID: Ref<string>
  reorderProjects: (ids: string[]) => Promise<boolean>
  openServiceLog: (projectID: string, taskID: string, opts?: { focus?: boolean; prev?: boolean; split?: boolean }) => void
  openAllLogs: () => void
  refreshBranches: (force?: boolean) => Promise<void>
}
export type Project = { ID: string; Name: string; Group?: string; LastUsed?: number; FixedContext?: string; DefaultModels?: Record<string, string>; DefaultEfforts?: Record<string, string> }
export type Model = {
  ContextWindow?: number; ContextSize?: number
  InputModalities?: string[]
  ServiceTiers?: { ID: string }[]
  AdditionalSpeedTiers?: string[]
  Model: string
  DefaultReasoningEffort?: string
  IsDefault?: boolean
  SupportedReasoningEfforts: { ReasoningEffort: string }[]
}
export type ActivityFile = { Path:string; Kind:'add'|'delete'|'update'|'move'; Patch:string; Added:number; Deleted:number; Limited?:boolean }
export type Activity = { ID:string; Kind:'read'|'image'|'edit'|'command'|'tool'|'search'|'approval'|'stage'|'reply'|'commentary'; Title:string; Status:'running'|'done'|'failed'|'waiting'; Detail:string; StartedAt:number; Millis:number; Files?:ActivityFile[] }
export type AgentTask = { Step:string; Status:'pending'|'inProgress'|'completed'|'skipped'|'failed' }
export type Verification = { Status:'passed'|'failed'|'unverified'; Command?:string; ExitCode?:number; Hint?:string }
export type Message = { At?:number; Millis?:number; LocalMillis?:number; Verification?:Verification; Tasks?:AgentTask[]; Activities?:Activity[]; ImageIDs?:string[]; Subtasks?:number[]; Context?: boolean; Maintenance?: boolean; Steer?:boolean; Fallback?:string; Role?:string; Done?:boolean; Label: string; Body: string; User: boolean }
// 优先使用结构化标记，旧消息兼容带文件名和清理标记的引导标签。
export function isSteer(m?:Message) {
  return !!m?.User && (m.Steer === true || m.Label==='你 · 引导' || m.Label?.startsWith('你 · 引导 · ') || m.Label?.startsWith('你 · 引导（图片已清理）'))
}
export type Stat = {
  Agent: string
  Model: string
  Stage: string
  At: number
  Millis: number
  USD: number | null
  Failed: boolean
  Project: string
  Session: number
  ContextSize: number
  ContextUsed: number
  Tokens: null | {
    inputTokens: number
    outputTokens: number
    cachedInputTokens: number
    reasoningOutputTokens: number
    totalTokens: number
  }
}
export type Quota = { Agent: string; Name: string; Remaining: number; Reset: number; WindowMins?: number }
export type QuotaProviderStatus = { Checking?: boolean; UpdatedAt?: number; Error?: string }
export type Change = { Blocked?: string; Path: string; Kind: string; Added: number; Removed: number; Counted: boolean; Binary: boolean; Undone: boolean }
export type GitHistoryCommit = {
  ID:string; Short:string; Parents:string[]|null; Refs:string; Author:string; Date:string; Subject:string
}

export type Review = ReviewRound & {
  ForkPath?: string; ForkBranch?: string
  Git?: {Branch:string; Clean:boolean; Branches:string[]; Recent:GitHistoryCommit[]|null; Stamp:string; Version?:string; CanCommit:boolean}
  Skipped?: number
  Before?: string | null
  After?: string | null
  Project: string
  Session: number
  Mode: string
  Files: Change[] | null
  Path: string
  Token: string
  Busy: boolean
  Message: string
  Patch: string
  At: number
}
export type Relay={Effort?:string;FallbackID?:string;Rotate?:boolean;KeyCount?:number;ExtraKeys?:string[];ID:string;Name:string;Model:string;Base:string;Protocol:string}
export type Session = {
  Suggestion?: string
  Verification?: Verification
  RelayID?:string
  AwaitingInput?:boolean
  Interaction?: {Agent?:string; TurnPermission:boolean; FileChange?:{Files:ActivityFile[]|null; Total:number}; Questions: {ID:string; Header:string; Question:string; IsOther:boolean; Multi?:boolean; Options:{Label:string; Description:string}[]|null}[]|null}
  CallMillis?: number
  InstanceTokens?: Record<string,number>; Profile?:string; ClaudeProfile?:string; Started?:number; Diagnosis?:string; FailedAgent?:string
  Pinned?: boolean; LastMessageAt?: number
  TreeIssue?: string; TreeWaiting?: boolean; TreeApplied?: boolean
  Finish?: {At:number;Millis:number;Checking:boolean}; TreeApplying?: boolean
  DevelopmentMode?: string; Parallel?: {Auto?:boolean;Path:string;Branch:string;Base:string;Start:string}
  WorktreeDir?: string; Compactions?: { At: number; Before: number; After: number; Saved: number }[]
  Activities?: Activity[]
  Tasks?: AgentTask[]
  Follows?: FollowItem[] | null
  ForkOf?: number
  ParentID?: number
  SubTask?: string
  ActiveSubtasks?: number[]
  PlanID?: string
  Steps?: { Text: string; Done: boolean }[]
  ClaudeEffort?: string
  AgyEffort?: string
  AgyProfile?: string
  Native?: boolean
  ReviewCount?: number
  HasReview?: boolean
  Second: string
  ClaudeModel: string
  AgyModel: string
  Today?: {Start:number; Calls:number; Known:number; Tokens:number; HasUSD:boolean; USD:number}
  Stats?: Stat[]
  Detached?: boolean
  ID: number
  Project: string
  Title: string
  Status: Status
  Lead: string
  Helper: string
  Model: string
  Effort: string
  Write: boolean
  SendID: number
  CanSteer?: boolean
  SharedFile?: string
  SteerID?: number
  SteerError?: string
  ApprovalID: string
  Actual: string
  Progress: string
  Partial: string
  Approval: string
  Messages: Message[] | null
  HistoryKey?: string
  HistoryCount?: number
}
// 已保存 CLI 会话在发送前的待生效原位切换目标，发送前可无损撤销且不被 SSE 快照覆盖。
export type PendingSwitch = {
  lead: 'Codex' | 'Claude Code' | 'Antigravity'
  profile?: string
  claudeProfile?: string
  agyProfile?: string
}
// 记录原位切换前的草稿模型与权限状态，取消或切回原账号时原样恢复。
export type SwitchDraftBackup = {
  model: string
  effort: string
  claude: string
  ce: string
  agy: string
  ae: string
  write: boolean
  readOnly?: boolean
  review?: boolean
  acceptEdits?: boolean
  fullFor?: string
  fast?: boolean
}
export type Draft = {
  readOnly?: boolean
  acceptEdits?:boolean
  review?: boolean
  fullFor?: string
  plan?: boolean
  pendingSwitch?: PendingSwitch
  switchBackup?: SwitchDraftBackup
  dismissedCollaborators?: string[]
  ce: string
  ae: string
  images: string[]
  files: (string | {Name:string; Text:string})[]
  image?: string
  fast?: boolean
  loading?: boolean
  claude: string
  agy: string
  text: string
  model: string
  effort: string
  write: boolean
}
// 子线程右侧抽屉专用草稿与权限配置，与主对话草稿严格隔离。
export type SubtaskDraft = {
  text: string
  mode: string
}
export type Profile = {
  Claude?:boolean
  Name:string; Home:string; Label:string; Color:string; Role:string; Model:string; Effort:string
  Disabled:boolean; Limit:number; Timeout:number
}
// 账号便携模板与原生对话框返回结构，与后端 agent_transfer.go 保持一致。
export type ProfileTemplate = {
  Version: number
  Provider: string
  Label: string
  Color: string
  Model: string
  Effort: string
  Role: string
  Limit: number
  Timeout: number
}
export type DialogResult = {
  Kind: string
  Folder: string
  Error: string
  Template?: ProfileTemplate | null
  Canceled: boolean
}
export type Health = {
  QuotaUpdatedAt?: number
  Plan?: string; CheckedAt?: number; Windows?: { Label: string; Remaining: number; ResetsAt: number; WindowMins?: number }[]
  Login: string; Quota: string; Checking: boolean; Authenticating?: boolean; Checked: string
  AuthMode?: 'chatgpt' | 'apikey' | 'custom' | ''
  Provider?: string
  ServiceHost?: string
  BaseURL?: string
  DefaultModel?: string
  DefaultEffort?: string
  DefaultFast?: boolean
  Managed?: boolean
}
// Codex API Key / 第三方 Responses 中转站提交参数（仅临时进内存，绝不落盘到快照）。
export type CodexProviderInput = {
  Independent?: boolean
  ResourceHome?: string
  Profile?: string
  Label?: string
  Color?: string
  BaseURL?: string
  ProviderName?: string
  Key?: string
  Model?: string
  Effort?: string
}

export type AgyAccount={ID:string;Label:string;Model:string;Effort:string;SignedIn?:boolean;Default?:boolean}
export type SecretRequest = { ID:string; Mode:'https'|'file'; Reason:string; URL:string; Method:string; Auth:string; Body:string }
export type Packet = {
  SecretHosts?:Record<string,string>
  SecretRequests?:Record<number,SecretRequest>
  SecretNames?:string[]; SecretError?:string; SecretSeq?:number
  AgyAccounts?:AgyAccount[];AgyCurrent?:string;AgyProfileError?:string
 RelayModels?:string[]; Relays?:Relay[]; RelaySeq?:number;RelayNotice?:string;RelayError?:string;RelayBusy?:boolean
 InstanceReady?:boolean; Catalogs?:Record<string,{Models:Model[]|null; Error:string}>
 Configs?:Profile[]; Health?:Record<string,Health>; CLIDefaults?:Record<string,{Model?:string; Effort?:string; Fast?:boolean}>; Running?:Record<string,number>
 Changed?:number; ChangeError?:string; ProfileError?:string; ClaudeError?:string
 CodexProviderBusy?:boolean; CodexProviderSeq?:number; CodexProviderNotice?:string; CodexProviderModels?:string[]
  DailyBuckets?: DailyBucket[] | null
  WeekTokens?: number[]
  TotalTokens?: number
  CLIUpdate?:boolean;CLIBusy?:string; CLIMessage?:string; CLIAgent?:string; CLISeq?:number; CLICanceled?:boolean
  Diagnostics?: CLIDiagnostic[] | null
  Diagnosing?: boolean
  Dark?: boolean
  Openers?: OpenerInfo[]
  HasFork?: boolean
  MissingCLI?: string[]
  MentionFiles?: string[]
  MentionDirs?: string[]
  MentionProject?: string
  MentionQuery?: string
  Review?: Review | null
  Stars?: string[]
  AgyPreview?: boolean
  AgyCatalog?: {Models: string[]; Efforts: Record<string, string[] | null>; DefaultModel?: string; DefaultEffort?: string; Image: boolean; Auto: boolean; AcceptEdits?:boolean}
  AgyError?: string; AgyChecking?: boolean; AgyNeedsLogin?: boolean
  Limits?: Quota[]
  ProfileLimits?: Record<string,Quota[]>
  QuotaStatus?: Record<string,QuotaProviderStatus>
  Rows?: Stat[]
  Checking?: boolean
  Limit?: number
  TreeFailed?: number
  TreeSetup?: { ID:number; Seq:number; Stage:string }
  ProcessedSend: number
  State: { LogDraft?: string; Projects: Project[]; Select: string }
  Selected: number
  Chats: Session[]
  Models: Model[] | null
  Notice: string
  ModelError: string
}

// 项目设置完整数据结构（仅按需从后端加载，不随常规广播传输）。
export type RuntimeInstall = { home: string; version: string }
export type RuntimeCatalog = {
  java: RuntimeInstall[]
  node: RuntimeInstall[]
  systemJava: RuntimeInstall
  systemNode: RuntimeInstall
}
export type RuntimePlan = {
  javaProject: boolean
  nodeProject: boolean
  java: RuntimeInstall
  javaSource: string
  javaSpec: string
  node: RuntimeInstall
  nodeSource: string
  nodeSpec: string
}
export type ProjectTaskEdit = {
  dependsOn?: string[]; healthURL?: string; autoRestart?: boolean; maxRestarts?: number
  dir?: string
  env?: string
  readyTimeoutSec?: number
  id: string
  name: string
  command: string
  service: boolean
  followTree: boolean
  favorite: boolean
  isScript?: boolean
}
export type ProjectDetail = {
  group?: string; fixedContext?: string; defaultModels?: Record<string, string>; defaultEfforts?: Record<string, string>
  id: string
  name: string
  dir: string
  env: string
  opener: string
  runtime: { java: string; node: string; manager: string }
  favorites?: Record<string, boolean>
  scripts?: Record<string, { id: string; name: string; command: string; service: boolean; followTree?: boolean }>
  tasks: ProjectTaskEdit[]
}
export type ProjectSettingsPayload = {
  rules?: ProjectRuleFile[]
  project: ProjectDetail
  hasRunning: boolean
  runningTasks?: Record<string, boolean>
  openers: OpenerInfo[]
  runtimes: RuntimeCatalog
  plan: RuntimePlan
}
export type EnvRow = { key: string; value: string; secret: boolean; revealed: boolean }
export type ContextMenuItem =
  | { divider: true }
  | {
      divider?: false
      label: string
      shortcut?: string
      danger?: boolean
      disabled?: boolean
      checked?: boolean
      run: () => void
    }
export type ContextMenuState = {
  open: boolean
  x: number
  y: number
  title: string
  items: ContextMenuItem[]
}

export type WorkbenchCmd = {
  SecretName?:string
  SecretLabel?:string
  AllowSecretFile?:boolean
  SecretResponse?:boolean
  SaveSecret?:boolean
  BindSecret?:boolean
  Force?: boolean
  AgyAccount?:Partial<AgyAccount>
 Relay?:Partial<Relay>&{Key?:string;ExtraKeys?:string[]}
  CodexProvider?:CodexProviderInput
  Answers?:string[]
 Config?:Profile
  FollowID?: number
  QueuedID?: number
  NextPermission?: string
  Action: string
  Desktop?: {
    Op: string
    Project?: string
    Task?: string
    Group?: string
    SkipDeps?: boolean
    ForceLog?: boolean
    Watch?: string
    Watch2?: string
    LogSeq?: number
    LogSeq2?: number
    Shell?: string
    ShellSeq?: number
    Line?: string
    WorktreeDir?: string
    Console?: string
    Slot?: number
    Text?: string
    Opener?: string
  }
  Index?: number
  ForkID?: number
  PlanID?: string
  ID: number
  KeepSelection?: boolean
  AllowSwitch?: boolean
  Text?: string
  Request?: object
  ApprovalID?: string
  Resolution?: {Stamp:string; Results:Record<string,string[]>}
  SendID?: number
  IDs?: number[]
  Review?: ReviewRound & { Paths?: string[]; Project: string; Mode: string; Path: string; Token: string; Op?:string; Stamp?:string; Subject?:string; FileOnly?:boolean; Detail?:string }
}

export type BrowserTab = {
  id: string
  url: string
  title: string
  loading: boolean
  canGoBack: boolean
  canGoForward: boolean
}

export type BrowserConsoleEntry = {
  level: string
  text: string
  url?: string
  line?: number
  at: number
}

export type BrowserNetworkEntry = {
  id?: string
  method: string
  url: string
  status: number
  statusText?: string
  mimeType?: string
  durationMs?: number
  errorText?: string
  failed: boolean
  at: number
}

export type BrowserPickedElement = {
  url: string
  tag: string
  selector: string
  role?: string
  text?: string
  html?: string
  x: number
  y: number
  width: number
  height: number
  cancelled?: boolean
}

export type BrowserState = {
  open: boolean
  tabs: BrowserTab[]
  activeTabId: string
  agentBusy: boolean
  agentLabel?: string
  pickerActive: boolean
  consoleErrors: number
  networkErrors: number
}

export type HostNotice = {
  title?: string
  message: string
  action?: string
}

declare global {
  interface Window {
    pauseDesktop(): void
    resumeDesktop(): void
    receiveDesktop(s: DesktopSnapshot, fromSSE?: boolean, gen?: number): void
    receiveBrowserState?: (s: BrowserState) => void
    receiveBrowserPicked?: (el: BrowserPickedElement) => void
    receiveHostNotice?: (notice: HostNotice) => void
    receiveScreenshot?: (png:string, fresh:boolean) => Promise<void>
    receiveWindowState?: (maximized: boolean) => void
    receiveWindowActive?: (active: boolean) => void
    __orvixShell?: boolean
    chrome?: { webview?: { postMessage(msg: string): void } }
    workbenchCommand(cmd: WorkbenchCmd): Promise<void>
    receiveWorkspace(packet: Packet): void
    receiveDelta(id: number, text: string): void
  }
}


export type FollowItem = {
  Helper?:string; Second?:string; FastTier?:string
  AttachedFiles?: string[]
  UploadedFiles?: {Name:string; Text:string}[]
  ImageIDs?: string[]
  ID: number; Prompt: string; Plan: boolean; Paused: boolean; Full?: boolean
  Mode?: string
  Model: string; Effort: string; ClaudeModel: string; AgyModel: string; ClaudeEffort: string; AgyEffort: string
}
export type DailyBucket = {
  Date: string; Project: string; Agent: string; Model: string
  Calls: number; Known: number; Input: number; Output: number; Cache: number; Thinking: number
  Total: number; USD: number; Costs: number; Millis: number; Failed: number; CompactSaved: number
}
export type CLIDiagnostic = {
  Agent: string; Binary: string; Installed: boolean; Path: string; Version: string
  Compatible: boolean; LoginStatus: 'unknown' | 'ready' | 'unauthenticated'
  ServiceHost?: string; AccountHint: string; CheckedAt: number; Error: string; Advice: string
}
export interface ChatActions {
  visible(id: string): Session[]
  select(s: Session): void
  create(id: string): void
  newSession(id: string): void
  canCompact(s: Session): boolean
  compact(s: Session): void
  closeDraft(s: Session): void
  forkAt(index: number): Promise<void>
  togglePalette(): void
  openGit(): void
  openCheckpoint(s: Session): void
  openSecrets(): void
  findMessages(): void
  rememberPreference?(project:string,text:string): void
  resetSession(): void
  relink(id: string): void
}

type ReviewRound = { CompareID?: string; RoundID?: string; Checkpoints?: { ID: string; At: number; Files: number; Undone: number }[] }
export type CustomPrompt = { id: string; name: string; content: string }
export type FavCommand = { id: string; label: string; command: string; project: string }
export type ProjectRuleFile = { name: string; path: string; size: number; nativeCLI: string[] }
export type ShellOption = { Key: string; Label: string; Available: boolean; Path: string }
export type ProjectFileEntry = { Name: string; Path: string; IsDir: boolean; Size: number; GitStatus?: string }
export type FilePreview = { Path: string; Content: string; Lines: number; Size: number; Truncated: boolean }
export type GitWorktree = { Path: string; Branch: string; Head: string; Bare: boolean; Detached: boolean; Locked: boolean; IsMain: boolean }
export type GitRemoteStatus = { Merging?:boolean; Branch: string; Upstream: string; Ahead: number; Behind: number; Dirty: number; Staged: number; Conflicts: string[] | null; IsRepo: boolean }
export type PRCheck = { Name: string; State: string; Conclusion: string; URL: string }
export type PRInfo = { GHAvailable: boolean; Number: number; Title: string; URL: string; State: string; Draft: boolean; ChecksSummary: string; Checks: PRCheck[] | null; Error: string }
export type GlobalSettings = {
  general: { autostart: boolean; trayResident: boolean; closeBehavior: string; startView: string; defaultOpener: string }
  appearance: { theme: string; fontSize: string; fontSans: string; fontMono: string; density: string }
  workbench: { projectSort?: ProjectSort; sidebarOpen: boolean; sidebarWidth: number; dockOpen: boolean; dockHeight: number; fileDrawerOpen: boolean; windowW: number; windowH: number; windowX: number; windowY: number; rememberLayout: boolean }
  agent: { modelOrder?:Record<string,string[]>; modelEfforts?:Record<string,string>; modelFast?:Record<string,boolean>; permissions?:Record<string,string>
    cliPaths?:Record<string,string>; defaultLead: string; defaultModels: Record<string, string>; defaultEfforts: Record<string, string>; defaultFast?: string; sendKey?: string; defaultWrite: boolean; defaultFull: boolean; steerByDefault: boolean; promptSuggestions?: boolean; parallelLimit: number; customPrompts: CustomPrompt[]; recentModels: Record<string, string[]> }
  context: { warn70: number; warn85: number; warn95: number; autoCompactHint: boolean; detectRuleFiles: boolean }
  usage: { defaultRange: string; dailyTokenWarn: number; monthlyUSDWarn: number; quotaLowPercent: number }
  git: { developmentMode:string; branchPrefix: string; commitTemplate: string; worktreeDir: string }
  terminal: { defaultShell: string; fontSize: number; historyLimit: number; persistHistory: boolean; favoriteCommands: FavCommand[] }
  notifications: { onApproval: boolean; onComplete: boolean; onFailure: boolean; flashTaskbar: boolean; soundEnabled: boolean }
  shortcuts: { enabled: boolean; bindings: Record<string, string> }
  privacy: { maxSessions: number; historyRetentionDays: number }
  advanced: { pollIntervalMs: number; diagnosticLevel: string }
}

// 图片、上传文本和项目文件共用同一条消息的附件数量额度。
export const maxAttachments = 100
export const maxTextMiB = 8

// 内部对话归属标识，与后端保持一致，不加入项目列表。
export const standaloneChat = ':chat'
