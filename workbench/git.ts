import { confirmAction } from './confirm'
import { pathSearchTerm } from './format'
import { standaloneChat } from './types'
import { computed, nextTick, ref, watch } from 'vue'
import type { GitHistoryCommit, Change, GitRemoteStatus, GitWorktree, PRCheck, PRInfo, Review } from './types'
import type { createSettings } from './settings'
import type { PanelState } from './panel'
import type { createApi } from './api'

// 管理变更预览与用户确认的 Git 操作。
export function createGit(state: PanelState, api: ReturnType<typeof createApi>, settings?: ReturnType<typeof createSettings>) {
  const {
    current, active, draft, editor, notice,
    command,
  } = state
  const {
    showToast, apiRequest,
  } = api

  // ============ 变更审查（Diff） ============
  const review = ref<Review | null>(null)
  const commitGraph = computed(() => historyGraph(review.value?.Git?.Recent || []))
  const recentWork = ref<Review | null>(null)
  const reviewDismissed = ref(false)
  const side = ref<'Patch' | 'Before' | 'After'>('Patch')
  const findPath = ref('')
  const confirming = ref('')
  const waiting = ref(false)
  const gitMenu = ref<'' | 'repo'>('')
  const gitPanel = ref<'' | 'branch' | 'history' | 'pr' | 'trees'>('')
  let treeManagerSession=0
  // 等待审查数据到达再展开工作树，避免初次加载重置面板。
  function openTreeManager(){
    treeManagerSession=current.value
    void openChanges('work')
  }
  // 切换审查范围时收起旧菜单与管理视图。
  watch([current, () => review.value?.Project, () => review.value?.Mode, () => review.value?.Git?.Branch], () => {
    gitMenu.value = ''
    gitPanel.value = ''
    if(treeManagerSession && treeManagerSession!==current.value) treeManagerSession=0
    if(treeManagerSession && review.value?.Session===treeManagerSession && review.value.Git){
      treeManagerSession=0
      gitPanel.value='trees'
      void loadWorktrees()
    }
  })
  watch(() => review.value?.Path, () => { gitMenu.value = '' })

  const tabs = [
    ['work', '工作区', '比较暂存区与工作区，查看尚未暂存的修改'],
    ['index', '暂存区', '比较 HEAD 与暂存区，查看将要提交的修改'],
    ['checkpoint', '检查点', '比较不同轮次的修改前状态，恢复文件或从检查点创建工作树'],
    ['round', '会话快照', '比较当前会话中某轮可写任务开始和结束时的文件内容'],
  ]
  const changeNames: Record<string, string> = { A: '新增', M: '修改', D: '删除', '?': '未跟踪', T: '类型', U: '冲突' }
  // 宿主反复推送完整快照，文件未变时复用原列表，避免重建目录树。
  const fileList = computed<Change[]>((previous) => {
    const files = review.value?.Files ?? []
    if (files === previous) return files
    if (previous && previous.length === files.length && files.every((f, i) => {
      const p = previous[i]
      return f.Path === p.Path && f.Kind === p.Kind && f.Added === p.Added && f.Removed === p.Removed &&
        f.Counted === p.Counted && f.Binary === p.Binary && f.Undone === p.Undone && f.Blocked === p.Blocked
    })) return previous
    return files
  })
  const visibleFiles = computed(() => {
    const query = pathSearchTerm(findPath.value)
    return query ? fileList.value.filter(f => f.Path.toLowerCase().includes(query)) : fileList.value
  })
  const groupByDirectory = ref(true)
  const foldedDirs = ref(new Set<string>())
  // 关闭弹窗不清空折叠目录，切换会话或比较范围时再清理。
  watch([current, () => review.value?.Mode ?? recentWork.value?.Mode], () => foldedDirs.value.clear())

  // 目录按完整路径独立折叠，搜索时临时平铺命中路径。
  function toggleDirectory(path: string) {
    const dirs = foldedDirs.value
    if (dirs.has(path)) dirs.delete(path)
    else dirs.add(path)
  }

  type Folder = { path: string; children: Map<string, Folder>; files: Change[]; count: number }
  type FileRow = { path: string; depth: number; file: Change } |
    { path: string; depth: number; name: string; count: number; folded: boolean }
  // 将匹配的文件按目录优先排列，保留原始路径用于请求差异。
  const reviewRows = computed<FileRow[]>(() => {
    if (!groupByDirectory.value || findPath.value) {
      return visibleFiles.value.map(file => ({ path: file.Path, depth: 0, file }))
    }
    const root: Folder = { path: '', children: new Map(), files: [], count: 0 }
    for (const file of visibleFiles.value) {
      let parent = root
      for (const name of file.Path.split('/').slice(0, -1)) {
        let child = parent.children.get(name)
        if (!child) {
          child = { path: parent.path + name + '/', children: new Map(), files: [], count: 0 }
          parent.children.set(name, child)
        }
        child.count++
        parent = child
      }
      parent.files.push(file)
    }
    const rows: FileRow[] = []
    // 按展开状态输出可见行，目录计数包含所有子目录。
    function append(folder: Folder, depth: number) {
      for (const [name, child] of folder.children) {
        const folded = foldedDirs.value.has(child.path)
        rows.push({ path: child.path, depth, name, count: child.count, folded })
        if (!folded) append(child, depth + 1)
      }
      for (const file of folder.files) rows.push({ path: file.Path, depth, file })
    }
    append(root, 0)
    return rows
  })
  const selectedFile = computed(() => fileList.value.find(f => f.Path === review.value?.Path))
  const fileSummary = computed(() => {
    const counts = new Map<string, number>()
    for (const f of fileList.value) {
      const label = f.Undone ? '已撤销' : changeNames[f.Kind] || f.Kind
      counts.set(label, (counts.get(label) || 0) + 1)
    }
    return [...counts].map(([label, count]) => label + ' ' + count).join(' · ')
  })
  const diffTotals = computed(() =>
    fileList.value.reduce(
      (v, f) => ({ add: v.add + f.Added, remove: v.remove + f.Removed, known: v.known + Number(f.Counted) }),
      { add: 0, remove: 0, known: 0 },
    ),
  )

  const diffLines = computed(() => {
    let old = 0
    let now = 0
    let inside = false
    const lines = (review.value?.[side.value] || '').split('\n')
    if (side.value !== 'Patch') {
      if (lines.at(-1) === '') lines.pop()
      if (!lines.length) return [{ text: '空文件', kind: 'meta', left: '', right: '' }]
      return lines.map((text, i) => ({
        text,
        kind: 'context',
        left: side.value === 'Before' ? i + 1 : '',
        right: side.value === 'After' ? i + 1 : '',
      }))
    }
    if (lines.at(-1) === '') lines.pop()
    return lines.map(text => {
      const m = text.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/)
      if (m) {
        old = Number(m[1])
        now = Number(m[2])
        inside = true
      }
      const kind = !inside || m ? 'meta' : text[0] === '+' ? 'add' : text[0] === '-' ? 'del' : text[0] === ' ' ? 'context' : 'meta'
      return {
        text,
        kind,
        left: kind === 'context' || kind === 'del' ? old++ : '',
        right: kind === 'context' || kind === 'add' ? now++ : '',
      }
    })
  })

  // 有新旧两侧内容时优先并排，单侧文件保留完整阅读宽度。
  const diffLayout = ref<'split' | 'inline' | 'raw' | null>(null)
  const firstHunk = computed(() => side.value === 'Patch'
    ? diffLines.value.findIndex(l => l.text.startsWith('@@ ') && l.kind === 'meta') : -1)
  const splitDiff = computed(() => firstHunk.value >= 0 && (diffLayout.value === 'split' ||
    (!diffLayout.value && diffLines.value.some(l => l.left) && diffLines.value.some(l => l.right))))

  // 只配对相邻的删除和新增行，保留原补丁索引供引用和评注使用。
  const diffStart = computed(() => diffLayout.value === 'raw' ? 0 : Math.max(0, firstHunk.value))
  const pairedRows = computed(() => {
    const lines = diffLines.value
    const rows: number[][] = []
    if (firstHunk.value < 0 || diffLayout.value === 'raw') return rows
    for (let i = diffStart.value; i < lines.length;) {
      const kind = lines[i].kind
      if (kind === 'meta') {
        rows.push([i++])
      } else if (kind === 'context') {
        rows.push([i, i])
        i++
      } else {
        const left = i
        while (lines[i]?.kind === 'del') i++
        const right = i
        while (lines[i]?.kind === 'add') i++
        for (let n = 0; n < Math.max(right - left, i - right); n++) {
          rows.push([left + n < right ? left + n : -1, right + n < i ? right + n : -1])
        }
      }
    }
    return rows
  })

  // 单栏按补丁原始顺序展示，保留替换配对供字符高亮使用。
  const diffRows = computed(() => splitDiff.value ? pairedRows.value :
    Array.from({ length: diffLines.value.length - diffStart.value }, (_, i) => [diffStart.value + i]))

  // 按 Unicode 码点剔除相同前后缀，整行替换沿用行底色。
  const diffMarks = computed(() => {
    const marks: Record<number, string[]> = {}
    for (const [left, right] of pairedRows.value) {
      if (left < 0 || right == null || right < 0 || left === right) continue
      const a = Array.from(diffLines.value[left].text.slice(1))
      const b = Array.from(diffLines.value[right].text.slice(1))
      let start = 0, end = 0
      const limit = Math.min(a.length, b.length)
      while (start < limit && a[start] === b[start]) start++
      while (end < limit - start && a[a.length - 1 - end] === b[b.length - 1 - end]) end++
      if (!start && !end) continue
      for (const idx of [left, right]) {
        const chars = idx === left ? a : b
        const stop = chars.length - end
        if (stop > start) marks[idx] = [chars.slice(0, start).join(''), chars.slice(start, stop).join(''), chars.slice(stop).join('')]
      }
    }
    return marks
  })

  const branchName=ref('')
  const commitSubjects=ref<Record<string,string>>({})
  // 写入需明确确认，绑定当前项目、文件和预览版本，不自动重试。
  async function gitAction(op:'stage'|'unstage'|'commit'|'branch'|'switch',name=''){
    const r=review.value
    if(!r?.Git?.Stamp||r.Busy||waiting.value||gitRemoteBusy.value||r.Session!==current.value||r.Project!==active.value?.Project)return
    const subject=commitSubjects.value[r.Project]?.trim()||''
    if(op==='commit'&&(!subject||!r.Git.CanCommit))return
    const branch=op==='branch'||op==='switch'
    if(branch&&(!name.trim()||!r.Git.Clean))return
    const label=branch?(op==='branch'?'新建并切换到 ':'切换到 ')+name+'？将更新工作区。':op==='commit'?'提交全部 '+r.Files?.length+' 个暂存文件到本地分支 '+r.Git.Branch+'？\n'+subject+'\n将执行仓库配置的 Git 钩子，不推送。':(op==='stage'?'暂存整个文件（包括尚未暂存的改动）':'取消整个文件的暂存，保留工作区')+'？\n'+r.Path
    if (!await confirmAction('确认 Git 操作', label) || review.value !== r || r.Session !== current.value || waiting.value) return
    waiting.value=true
    try{
      await window.workbenchCommand({Action:'gitAction',ID:r.Session,...(active.value?.WorktreeDir && {Request:{WorktreeDir:active.value.WorktreeDir}}),Review:{Project:r.Project,Path:r.Path,Mode:r.Mode,Token:'',Stamp:r.Git.Stamp,Op:op,Subject:branch?name:op==='commit'?subject:''}})
    }catch(e){waiting.value=false;showToast(String(e))}
  }

  // 先读取目标文件的预览凭据，再执行原有暂存确认。
  let pendingStage=''
  function stageFromMenu(path:string){
    const r=review.value
    if(!r || r.Busy || waiting.value || !['work','index'].includes(r.Mode))return
    if(r.Path===path)return gitAction(r.Mode==='index'?'unstage':'stage')
    pendingStage=JSON.stringify([r.Session,r.Project,r.Mode,path])
    return openChanges(r.Mode,path,'review','',true)
  }
  watch(review,r=>{
    if(!pendingStage || r?.Busy)return
    const expected=pendingStage
    pendingStage=''
    if(r && expected===JSON.stringify([r.Session,r.Project,r.Mode,r.Path]) && r.Git?.Stamp)
      void gitAction(r.Mode==='index'?'unstage':'stage')
  })

  // 首次打开立即显示读取状态，撤销操作只使用已预览的检查点。
  async function openChanges(mode: string, path = '', action = 'review', roundID = '', fileOnly = false, compareID?: string) {
    const s = active.value
    const r = review.value
    if (!s || s.Detached || (waiting.value && action === 'undoFile')) return
    if (
      action === 'undoFile' &&
      (!r?.Token ||
        r.Token !== confirming.value ||
        mode !== 'round' || r.Mode !== 'round' ||
        r.Path !== path ||
        r.Session !== s.ID ||
        r.Project !== s.Project)
    ) {
      return
    }
    const previous = r?.Session === s.ID && r.Project === s.Project ? r.RoundID : ''
    reviewDismissed.value = false
    const checkpoint = mode === 'checkpoint'
    const compare = checkpoint ? compareID ?? (r?.Mode === mode ? r.CompareID : '') : ''
    const round = (checkpoint || mode === 'round') && (action === 'undoFile' ? previous : roundID || previous)
    side.value = 'Patch'
    if ((r ?? recentWork.value)?.Mode !== mode) findPath.value = ''
    confirming.value = ''
    waiting.value = true
    if (!r && action === 'review') {
      const last = recentWork.value
      const cached = !path && last?.Mode===mode && last.Session===s.ID && last.Project===s.Project ? last : null
      review.value = cached ? {...cached,Busy:true,Message:'',Git:cached.Git && {...cached.Git,Stamp:''}} : {
        Session: s.ID, Project: s.Project, Mode: mode, Path: path, Busy: true,
        Files: null, Token: '', Message: '', Patch: '', At: 0,
      }
    }
    const pendingReview = review.value
    const detail = gitPanel.value
    try {
      await window.workbenchCommand({
        Action: action,
        ID: s.ID,
        ...(s.WorktreeDir && {Request:{WorktreeDir:s.WorktreeDir}}),
        Review: {
          Project: s.Project, Mode: mode, Path: path, Token: action === 'undoFile' ? r!.Token : '',
          ...(round && { RoundID: round }),
          ...(compare && { CompareID: compare }),
          ...((detail === 'branch' || detail === 'history') && { Detail: detail }),
          ...(fileOnly && !checkpoint && mode !== 'round' && { FileOnly: true }),
        },
      })
    } catch (err) {
      if (review.value !== pendingReview) return
      if (!r) review.value = null
      pendingStage=''
      notice.value = String(err)
      waiting.value = false
    }
  }

  // 收起管理页无需等待读取完成，展开时才请求当前文件对应的详情。
  function toggleGitDetail(detail: 'branch' | 'history') {
    if (gitPanel.value === detail) {
      gitPanel.value = ''
      return
    }
    const r = review.value
    if (!r?.Git || r.Busy || waiting.value) return
    gitPanel.value = detail
    void openChanges(r.Mode, r.Path)
  }

  // 一次关闭所有 Git 子视图，忽略关闭前已排队的预览快照。
  function closeChanges() {
    const r=review.value
    if(r?.Git && r.Mode!=='round' && !r.Busy && !waiting.value) recentWork.value=r
    pendingStage=''
    mergeDraft.value=null
    reviewDismissed.value = true
    gitMenu.value = ''
    gitPanel.value = ''
    confirming.value = ''
    review.value = null
    waiting.value = false
    void command('closeReview')
  }
  function quoteLine(n: number) {
    const r = review.value
    const s = active.value
    const d = draft.value
    const l = diffLines.value[n]
    if (!s || !r || !d || r.Session !== s.ID || r.Project !== s.Project || s.Detached || s.Status === '已归档' || !l || l.kind === 'meta' || r.Busy || waiting.value) {
      return
    }
    const text = [
      d.text,
      '请检查以下代码（仅供参考）：',
      JSON.stringify(r.Path) + ' · ' + (l.right ? '新' : '旧') + '第 ' + (l.right || l.left) + ' 行',
      l.text,
    ]
      .filter(Boolean)
      .join('\n')
    if (text.length > 4000) {
      r.Message = '引用后超过 4000 字，请先缩短草稿或手动复制。'
      return
    }
    d.text = text
    d.write = false
    closeChanges()
    nextTick(() => editor.value?.focus())
  }


  const gitQuickStatus = ref<GitRemoteStatus | null>(null)
  // 顶栏复用项目状态，非 Git 项目仍可直接查看会话快照。
  const gitEntry = computed(() => {
    const s = gitQuickStatus.value
    if (!s?.IsRepo) {
      const snapshot = s?.IsRepo === false && active.value?.HasReview
      return { mode: snapshot ? 'round' : 'work', title: snapshot ? '查看会话快照' : '查看文件变更', dot: '' }
    }
    const conflicts = s.Conflicts?.length || 0
    const changes = [`未暂存 ${s.Dirty}`, `已暂存 ${s.Staged}`]
    if (conflicts) changes.push(`冲突 ${conflicts}`)
    const sync = s.Upstream ? `${s.Upstream} · 领先 ${s.Ahead} · 落后 ${s.Behind}` : '未设置上游分支'
    return {
      mode: recentWork.value?.Mode==='index' ? 'index' : 'work',
      title: `查看工作区变更 · ${s.Branch || 'HEAD'}\n${changes.join(' · ')}\n${sync}`,
      dot: conflicts ? 'err' : s.Dirty || s.Staged ? 'warn' : '',
    }
  })
  const gitRemoteBusy = ref(false)
  const aiCommitBusy = ref(false)
  const prInfo = ref<PRInfo | null>(null)
  const prLoading = ref(false)
  const prCreating = ref(false)
  const emptyPR = { title: '', body: '', base: '', draft: false }
  const prForm = ref({ ...emptyPR })
  const worktrees = ref<GitWorktree[]>([])
  const worktreeLoading = ref(false)
  const emptyTree = { branch: '', targetDir: '', newBranch: true }
  const worktreeForm = ref({ ...emptyTree })
  const selectedRoundID = ref('')
  const diffComments = ref<{ id: string; path: string; line: number | string; code: string; body: string }[]>([])
  const activeCommentIdx = ref(-1)
  const diffCommentDraft = ref('')
  // 所有仓库操作沿用会话目录，工作树列表仍从项目根目录读取。
  const treeDir=computed(()=>active.value?.WorktreeDir||'')
  const treeQuery=computed(()=>treeDir.value?'&worktreeDir='+encodeURIComponent(treeDir.value):'')
  const treeBody=computed(()=>treeDir.value?{worktreeDir:treeDir.value}:{})
  const projectID = computed(() => active.value?.Project === standaloneChat ? undefined : active.value?.Project)
  let statusVersion = 0
  let scope = 0
  let commentID = 0
  let treesLoaded = false

  // 只允许操作当前会话所属的项目。
  function reviewProject() {
    const r = review.value
    return r && r.Session === current.value && r.Project === projectID.value && !active.value?.Detached ? r.Project : ''
  }

  // 切换会话或分支时隔离表单和异步响应。
  watch([current, projectID, treeDir, () => review.value?.Git?.Branch], () => {
    scope++
    prInfo.value = null
    prForm.value = { ...emptyPR }
    worktreeForm.value = { ...emptyTree }
    worktrees.value = []
    treesLoaded = false
    prLoading.value = prCreating.value = worktreeLoading.value = aiCommitBusy.value = false
  }, { flush: 'sync' })
  // 评注和冲突草稿只属于当前会话的工作目录。
  watch([current, projectID, treeDir], () => {
    clearDiffComments()
    mergeDraft.value = null
  }, { flush: 'sync' })
  watch([side, () => review.value?.Path, () => review.value?.Mode, () => review.value?.RoundID, () => review.value?.Patch], () => {
    selectedRoundID.value = review.value?.RoundID || ''
    activeCommentIdx.value = -1
    diffCommentDraft.value = ''
  }, { flush: 'sync' })
  const fetchInterval = 5 * 60_000
  const lastFetch = new Map<string, number>()
  const fetching = new Set<string>()
  const fetchKey = computed(() => {
    const s = gitQuickStatus.value
    return projectID.value && s?.IsRepo && s.Upstream
      ? JSON.stringify([projectID.value, treeDir.value, s.Upstream]) : ''
  })
  let fetchTimer: number | undefined

  // 按上次尝试时间安排下一次获取，隐藏时取消计时。
  function scheduleFetch(onFocus = false) {
    if (typeof document === 'undefined') return
    window.clearTimeout(fetchTimer)
    const key = fetchKey.value
    if (!key || document.hidden || state.mockHost || fetching.has(key)) return
    const elapsed = Date.now() - (lastFetch.get(key) ?? -Infinity)
    const due = elapsed >= (onFocus ? 60_000 : fetchInterval)
    const delay = due ? (gitRemoteBusy.value ? 10_000 : 0) : Math.min(fetchInterval, fetchInterval - elapsed)
    fetchTimer = window.setTimeout(() => void autoFetch(key), delay)
  }

  // 后台只更新当前仓库状态，不打断预览或覆盖较新的操作结果。
  async function autoFetch(key: string) {
    if (document.hidden || key !== fetchKey.value || fetching.has(key)) return
    if (gitRemoteBusy.value) return scheduleFetch()
    fetching.add(key)
    const version = statusVersion
    try {
      const { status } = await apiRequest<{ status: GitRemoteStatus }>('/api/git/op', 'POST',
        { project: projectID.value, op: 'autoFetch', ...treeBody.value })
      if (key !== fetchKey.value || document.hidden || gitRemoteBusy.value) return
      if (version === statusVersion && status.IsRepo) gitQuickStatus.value = status
      else await refreshGitQuickStatus(projectID.value, true)
    } catch {
      // 离线或凭据不可用时保留原数字，按正常间隔重试。
    } finally {
      lastFetch.set(key, Date.now())
      fetching.delete(key)
      if (key === fetchKey.value) scheduleFetch()
    }
  }

  // 恢复可见或焦点时同时检查本地状态和远程获取间隔。
  function syncGitVisibility() {
    scheduleFetch(true)
    if (document.hidden) monitorGit(false)
    else void refreshGitQuickStatus(projectID.value,false,true)
  }

  watch(fetchKey, () => scheduleFetch())
  // 仅为当前可见项目预读，窗口隐藏时释放监听。
  function monitorGit(enabled: boolean) {
    const s = active.value
    if (!s || state.mockHost || typeof EventSource === 'undefined') return
    void window.workbenchCommand({
      Action: enabled ? 'watchGit' : 'pauseGit', ID: s.ID,
      ...(s.WorktreeDir && { Request: { WorktreeDir: s.WorktreeDir } }),
      Review: { Project: s.Project, Mode: 'work', Path: '', Token: '' },
    }).catch(() => { /* 重连或恢复焦点时重新订阅。 */ })
  }

  watch([current,projectID,treeDir], () => {
    recentWork.value=null
    foldedDirs.value.clear()
    statusVersion++
    gitQuickStatus.value = null
    void refreshGitQuickStatus(projectID.value,false,true)
  }, { immediate: true, flush: 'sync' })
  // 宿主回传新的预览版本时同步本地 Git 写入结果。
  watch(() => review.value?.Git?.Version ?? review.value?.Git?.Stamp, stamp => {
    if (stamp && reviewProject() && !gitRemoteBusy.value) void refreshGitQuickStatus()
  })

  // 只接收当前项目最后一次查询结果。
  async function refreshGitQuickStatus(project = projectID.value, silent = false, monitor = false) {
    if (!project || project !== projectID.value || state.mockHost || (typeof document !== 'undefined' && document.hidden)) return
    const version = ++statusVersion
    try {
      const result = await apiRequest<GitRemoteStatus>('/api/git/status?project=' + encodeURIComponent(project)+treeQuery.value)
      if (version === statusVersion) {
        gitQuickStatus.value = result
        if(monitor && typeof document!=='undefined' && !document.hidden)monitorGit(!!result.IsRepo)
      }
    } catch (err) {
      if (version === statusVersion && !silent) {
        gitQuickStatus.value = null
        showToast(String(err))
      }
    }
  }

  // 解析标准和 diff3 冲突块，保留其他已自动合并的文本。
  function parseMerge(text:string){
    const blocks:{start:number;end:number;left:string;right:string;leftName:string;rightName:string;result:string;done:boolean}[]=[]
    const re=/^<<<<<<< ([^\n]*)\n([\s\S]*?)(?:^\|{7} [^\n]*\n[\s\S]*?)?^=======\r?\n([\s\S]*?)^>>>>>>> ([^\n]*)(?:\n|$)/gm
    for(const m of text.matchAll(re)){
      const [block, leftName, left, right, rightName] = m
      blocks.push({leftName:leftName.trim(), rightName:rightName.trim(), start:m.index!, end:m.index!+block.length, left, right, result:'', done:false})
    }
    if(!blocks.length || blocks.length!==(text.match(/^<<<<<<< /gm)||[]).length)
      throw Error('没有标准文本冲突块，请使用外部编辑器处理')
    return blocks
  }
  const mergeDraft=ref<{path:string;project:string;stamp:string;text:string;blocks:ReturnType<typeof parseMerge>;index:number;error:string}|null>(null)
  const mergeBlock=computed(()=>mergeDraft.value?.blocks[mergeDraft.value.index])
  // 只接受当前项目和会话的冲突内容。
  async function openMerge(path:string){
    const project=reviewProject(),version=scope
    if(!project||gitRemoteBusy.value)return
    gitRemoteBusy.value=true
    try{
      const {text,stamp}=await apiRequest<{text:string;stamp:string}>('/api/git/conflict','POST',{project,path,...treeBody.value})
      if(version===scope && reviewProject()===project)
        mergeDraft.value={path,project,stamp,text,blocks:parseMerge(text),index:0,error:''}
    }catch(e){showToast(String(e))}
    finally{gitRemoteBusy.value=false}
  }
  // 仅替换已核对的冲突块，保留工作区换行风格。
  async function saveMerge(){
    const d=mergeDraft.value
    if(!d||gitRemoteBusy.value||d.blocks.some(b=>!b.done)||d.project!==reviewProject())return
    const parts:string[]=[]
    let offset=0
    for(const b of d.blocks){
      const newline=d.text.slice(b.start,b.end).includes('\r\n')?'\r\n':'\n'
      const result=b.result.replace(/\r?\n/g,newline)
      parts.push(d.text.slice(offset,b.start),result)
      if(result && !result.endsWith('\n') && b.end<d.text.length)parts.push(newline)
      offset=b.end
    }
    const text=parts.join('')+d.text.slice(offset)
    gitRemoteBusy.value=true
    try{
      await apiRequest('/api/git/conflict','POST',{...treeBody.value,project:d.project,path:d.path,stamp:d.stamp,result:text})
      if (mergeDraft.value !== d) return
      mergeDraft.value=null
      showToast('已保存合并结果并暂存 '+d.path)
      await refreshReviewAndGit()
    }catch(e){d.error=String(e)}
    finally{gitRemoteBusy.value=false}
  }

  // 同步刷新当前文件和仓库状态。
  async function refreshReviewAndGit() {
    const r = review.value
    await Promise.all([refreshGitQuickStatus(), r && openChanges(r.Mode, r.Path)])
  }

  // 确认操作后刷新预览，上游合并无冲突时静默完成。
  async function runGitRemoteOp(op: 'mergeUpstream' | 'abortMerge' | 'stageAll' | 'unstageAll' | 'discardFile' | 'resolveConflict' | 'fetch' | 'pull' | 'push', path = '') {
    const version=scope
    const project = review.value ? reviewProject() : projectID.value
    if (!project || state.mockHost || gitRemoteBusy.value || waiting.value || review.value?.Busy) return
    if ((op === 'discardFile' || op === 'resolveConflict') && !path) return
    const prompts = {
      mergeUpstream:'将已获取的上游分支合并到当前分支？合并后请检查并手动提交。',
      abortMerge:'中止当前合并？未提交的冲突解决结果可能丢失。',
      stageAll: '暂存全部修改？', unstageAll: '取消全部暂存？',
      discardFile: '将永久丢弃该文件未提交的修改，确认继续？\n' + path,
      resolveConflict: '确认已解决冲突并暂存此文件？\n' + path,
      pull: '从远端拉取并更新工作区？', push: '将本地提交推送到远端？',
    }
    if (op !== 'fetch' && (!await confirmAction(op === 'abortMerge'?'中止合并':op === 'discardFile' ? '丢弃修改' : '确认 Git 操作', prompts[op], op === 'discardFile'||op==='abortMerge') || project !== reviewProject() || version!==scope)) return
    gitRemoteBusy.value = true
    try {
      const result = await apiRequest<{ status: GitRemoteStatus; output: string }>('/api/git/op', 'POST', { project, op, path,...treeBody.value })
      if (project !== projectID.value || version!==scope) return
      statusVersion++
      gitQuickStatus.value = result.status
      if ((op === 'fetch' || op === 'pull') && fetchKey.value) {
        lastFetch.set(fetchKey.value, Date.now())
        scheduleFetch()
      }
      if (op !== 'mergeUpstream' || result.status.Conflicts?.length) {
        showToast(result.output?.trim().slice(0, 180) || 'Git 操作完成')
      }
      const r = review.value
      if (r && reviewProject()) await openChanges(r.Mode, op === 'discardFile' ? '' : r.Path)
    } catch (err) {
      showToast(String(err))
      await refreshGitQuickStatus(project)
    } finally {
      gitRemoteBusy.value = false
    }
  }

  // 统一处理面板请求的忙碌状态和过期结果。
  async function requestSection<T>(busy: typeof prLoading, request: () => Promise<T>, apply: (result: T) => void) {
    if (busy.value || state.mockHost || !reviewProject()) return
    const version = scope
    busy.value = true
    try {
      const result = await request()
      if (version === scope) apply(result)
    } catch (err) {
      if (version === scope) showToast(String(err))
    } finally {
      if (version === scope) busy.value = false
    }
  }

  // 仅填充标题，不触发提交。
  function generateCommitMessage() {
    const project = reviewProject()
    const original = commitSubjects.value[project]
    return requestSection(aiCommitBusy, () => apiRequest<{ subject: string }>('/api/git/commit-suggest', 'POST', { project,...treeBody.value }), result => {
      if (original !== commitSubjects.value[project]) return showToast('标题已编辑，保留当前输入')
      commitSubjects.value[project] = result.subject
      showToast('已生成提交标题，请核对后提交')
    })
  }

  // 查询当前分支的 PR 和检查结果。
  function loadGitPR() {
    if (prCreating.value) return
    return requestSection(prLoading, () => apiRequest<PRInfo>('/api/git/pr?project=' + encodeURIComponent(reviewProject())+treeQuery.value), result => {
      prInfo.value = result
    })
  }

  // 首次展开时查询 PR。
  function onPRSectionToggle(e: Event) {
    if ((e.target as HTMLDetailsElement).open && !prInfo.value) return loadGitPR()
  }

  // 确认后向远端创建 PR。
  async function submitCreatePR() {
    const project = reviewProject()
    const form = { ...prForm.value, title: prForm.value.title.trim(), base: prForm.value.base.trim() }
    if (!project || !form.title || prLoading.value || prCreating.value || prInfo.value?.GHAvailable === false) return
    if (!await confirmAction('创建 PR', '确认向远端创建' + (form.draft ? '草稿' : '') + ' PR？\n' + form.title + '\n目标：' + (form.base || '默认分支')) || project !== reviewProject()) return
    return requestSection(prCreating, () => apiRequest<PRInfo>('/api/git/pr', 'POST', { project, ...form,...treeBody.value }), result => {
      prInfo.value = result
      if (!result.GHAvailable || result.Error) return showToast(result.Error || 'GitHub CLI 不可用')
      prForm.value = { ...emptyPR }
      showToast('已创建 PR')
    })
  }

  // 兼容检查结论和提交状态两种字段。
  function prCheckClass(c: PRCheck) {
    const status = (c.Conclusion || c.State || '').toUpperCase()
    if (['SUCCESS', 'PASS', 'PASSED'].includes(status)) return 'pass'
    if (['FAILURE', 'FAILED', 'FAIL', 'ERROR', 'CANCELLED', 'TIMED_OUT', 'ACTION_REQUIRED', 'STARTUP_FAILURE'].includes(status)) return 'fail'
    return 'pending'
  }

  // 合并只读提示，超过输入上限时保留原草稿和评注。
  function appendAnalysis(prompt: string) {
    const d = draft.value
    const r = review.value
    if (!reviewProject() || !d || !r || active.value?.Status === '已归档' || r.Busy || waiting.value) return false
    const text = [d.text, prompt].filter(Boolean).join('\n\n')
    if (text.length > 4000) {
      r.Message = '合并后超过 4000 字，请先缩短草稿或评注。'
      showToast(r.Message)
      return false
    }
    d.text = text
    d.write = false
    closeChanges()
    nextTick(() => editor.value?.focus())
    return true
  }

  // 将冲突路径作为只读分析材料放入草稿。
  function sendConflictsToAgent() {
    const paths = gitQuickStatus.value?.Conflicts
    if (paths?.length) appendAnalysis('请只读分析以下合并冲突，逐文件给出解决建议，不要修改文件或执行写操作。\n' + paths.map(p => '- ' + JSON.stringify(p)).join('\n'))
  }

  // 区分替换前后相同行号的代码。
  function commentLine(line: typeof diffLines.value[number]) {
    return line.right || (line.left ? '旧' + line.left : '')
  }

  // 仅在有效代码行打开评注框。
  function openDiffCommentBox(idx: number) {
    const line = diffLines.value[idx]
    if (!reviewProject() || !review.value?.Path || !line || line.kind === 'meta') return
    activeCommentIdx.value = idx
    diffCommentDraft.value = ''
  }

  // 保存行号、原文及评注。
  function submitDiffComment(idx: number) {
    const line = diffLines.value[idx]
    const body = diffCommentDraft.value.trim()
    const path = review.value?.Path
    if (!reviewProject() || !path || !body || idx !== activeCommentIdx.value || !line || line.kind === 'meta') return
    diffComments.value.push({ id: String(++commentID), path, line: commentLine(line), code: line.text, body })
    activeCommentIdx.value = -1
    diffCommentDraft.value = ''
  }

  // 按路径与行号查找评注。
  function commentsAtLine(path: string, line: number | string) {
    return diffComments.value.filter(c => c.path === path && c.line === line)
  }

  // 删除单条评注。
  function removeDiffComment(id: string) {
    diffComments.value = diffComments.value.filter(c => c.id !== id)
  }

  // 重置当前会话的评注。
  function clearDiffComments() {
    diffComments.value = []
    activeCommentIdx.value = -1
    diffCommentDraft.value = ''
  }

  // 仅在成功写入草稿后清空已转交的评注。
  function sendDiffCommentsToAgent() {
    const items = diffComments.value.map((c, i) => (i + 1) + '. ' + JSON.stringify(c.path) + ':' + c.line + '\n代码：' + c.code + '\n评注：' + c.body)
    if (items.length && appendAnalysis('请只读审查以下代码和评注，逐项给出修改建议，不要修改文件。\n' + items.join('\n\n'))) clearDiffComments()
  }

  // 查询项目工作树列表。
  function loadWorktrees() {
    return requestSection(worktreeLoading, () => apiRequest<GitWorktree[]>('/api/git/worktrees?project=' + encodeURIComponent(reviewProject())), result => {
      worktrees.value = result || []
      treesLoaded = true
    })
  }

  // 首次展开时查询工作树。
  function onWorktreeSectionToggle(e: Event) {
    if ((e.target as HTMLDetailsElement).open && !treesLoaded) return loadWorktrees()
  }

  // 使用绝对目录和单段安全文件名生成目标路径。
  function defaultTreePath(branch: string) {
    const main = worktrees.value.find(w => w.IsMain)?.Path.replace(/[\\/]+$/, '') || ''
    const root = settings?.globalSettings.value.git.worktreeDir.trim() || main.slice(0, Math.max(main.lastIndexOf('/'), main.lastIndexOf('\\')) + 1)
    const name = branch.replace(/[\\/]+/g, '-')
    if (!/^(?:[a-z]:[\\/]|\/|\\\\[^\\]+\\[^\\]+)/i.test(root) || /[<>:"|?*\x00-\x1f]|[. ]$|^\.git$|^(con|prn|aux|nul|com\d|lpt\d)(\.|$)/i.test(name)) return ''
    return root.replace(/[\\/]+$/, '') + (root.includes('\\') ? '\\' : '/') + name
  }

  // 工作树变更完成后重新读取列表。
  async function changeTree(body: { op: 'create' | 'remove'; targetDir: string; branch?: string; newBranch?: boolean }) {
    const project = reviewProject()
    let changed = false
    await requestSection(worktreeLoading, () => apiRequest('/api/git/worktrees', 'POST', { project, ...body }), () => {
      if (body.op === 'create') worktreeForm.value = { ...emptyTree }
      changed = true
      treesLoaded = false
      showToast(body.op === 'create' ? '已创建工作树' : '已移除工作树')
    })
    if (changed && project === reviewProject()) await loadWorktrees()
  }

  // 核对分支与目标目录后创建工作树。
  async function submitCreateWorktree() {
    const project = reviewProject()
    const branch = worktreeForm.value.branch.trim()
    const newBranch = worktreeForm.value.newBranch
    if (!branch || worktreeLoading.value || !reviewProject()) return
    const targetDir = worktreeForm.value.targetDir.trim() || defaultTreePath(branch)
    if (!targetDir) return showToast('无法推导安全路径，请填写目标目录')
    if (await confirmAction('创建工作树', '确认创建工作树？\n' + (newBranch ? '新建分支 ' : '使用分支 ') + branch + '\n' + targetDir) && project === reviewProject()) {
      return changeTree({ op: 'create', targetDir, branch, newBranch })
    }
  }

  // 仅提示疑似残留目录，名称匹配不授予自动清理权限。
  function worktreeState(wt:GitWorktree){
    if(wt.IsMain)return '主工作树'
    if(wt.Locked)return '已锁定'
    const normalize=(path:string)=>path.replaceAll('\\','/').toLowerCase()
    const path=normalize(wt.Path)
    if(state.sessions?.value.some(s=>s.WorktreeDir && normalize(s.WorktreeDir)===path && s.Status!=='已归档'))return '会话使用中'
    const name=wt.Branch?.match(/dd-\d+-[a-z0-9]{6}$/)?.[0]
    return name && path.endsWith('-'+name) ? '未关联会话' : ''
  }

  // 禁止删除主工作树或当前列表之外的目录。
  async function removeWorktree(wt: GitWorktree) {
    const project = reviewProject()
    if (wt.IsMain || wt.Locked || worktreeState(wt)==='会话使用中' || worktreeLoading.value || !worktrees.value.some(w => w.Path === wt.Path && !w.IsMain)) return
    if (project && await confirmAction('移除工作树', '确认移除工作树及其目录？\n' + wt.Path, true) && project === reviewProject()) return changeTree({ op: 'remove', targetDir: wt.Path })
  }

  // 将工作树交给会话创建入口，缺少接线时不宣称创建成功。
  function createWorktreeSession(wt: GitWorktree, onCreate?: (projectID: string, worktreeDir: string, branch: string) => void) {
    const project = reviewProject()
    if (!project || !wt.Path || wt.Bare) return
    closeChanges()
    if (onCreate) onCreate(project, wt.IsMain ? '' : wt.Path, wt.Branch)
    else showToast('独立会话入口尚未接入，工作树：' + wt.Path)
  }

  // 同一预览内可切换文件。切换轮次、工作树或磁盘内容后必须重新选择。
  const checkpointPaths = ref<string[]>([])
  const restorable = computed(() => fileList.value.filter(f => !f.Blocked).map(f => f.Path))
  let previewKey = ''
  watch([review, treeDir], ([r, dir]) => {
    if (r?.Busy) return
    const key = r?.Mode === 'checkpoint' && r.Token
      ? JSON.stringify([r.Project, r.Session, dir, r.RoundID, r.CompareID || '', r.Token]) : ''
    if (!key || previewKey !== key) checkpointPaths.value = []
    previewKey = key
  }, {flush:'sync'})

  function compareCheckpoint(id: string, compare = '') {
    if (!id || id === compare || !reviewProject() || waiting.value || review.value?.Busy) return
    return openChanges('checkpoint', '', 'review', id, false, compare)
  }
  function checkpointLabel(cp: { At:number }, index: number) {
    const time = new Date(cp.At).toLocaleString('zh-CN', {month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false})
    return (index === 0 ? '最近一轮前' : '倒数第' + (index+1) + '轮前') + ' · ' + time
  }

  async function checkpointAction(op: 'restore' | 'fork') {
    const r = review.value
    if (!r || r.Mode !== 'checkpoint' || r.Busy || waiting.value || r.CompareID || !r.Token || !r.RoundID || !reviewProject()) return
    const fork = op === 'fork'
    const paths = fork ? fileList.value.map(f => f.Path) : [...checkpointPaths.value]
    const allowed = new Set(restorable.value)
    if (!paths.length || (!fork && paths.some(path => !allowed.has(path)))) return
    const point = r.Checkpoints?.findIndex(cp => cp.ID === r.RoundID) ?? -1
    if (point < 0) return
    const target = checkpointLabel(r.Checkpoints![point], point)
    const message = (fork
      ? '在新分支的工作树中恢复全部差异文件，包括有外部修改的文件。原目录不变。'
      : '将所选文件恢复到此轮开始前，之后新增的文件会删除。恢复前会保留检查点。') +
      '\n' + target + '\n' + (treeDir.value || '项目主目录') + ' · ' + paths.length + ' 个文件\n' + paths.join('\n')
    const key = previewKey
    if (!await confirmAction(fork ? '从检查点创建工作树' : '确认恢复文件', message, !fork)) return
    const live = review.value
    if (!key || key !== previewKey || !live || !reviewProject() || waiting.value || live.Busy || live.Token !== r.Token) return
    waiting.value = true
    try {
      await window.workbenchCommand({
        Action:'checkpointAction', ID:r.Session, ...(treeDir.value && {Request:{WorktreeDir:treeDir.value}}),
        Review:{Project:r.Project, Mode:r.Mode, RoundID:r.RoundID, Token:r.Token, Path:r.Path, Op:op,
          ...(!fork && {Paths:paths})},
      })
    } catch (err) {
      if (previewKey === key && review.value) {
        review.value.Message = String(err)
        waiting.value = false
      }
    }
  }

  // 切换到指定检查点并重新选择文件。
  function selectCheckpoint(roundID: string) {
    if (!roundID || waiting.value || !reviewProject()) return
    selectedRoundID.value = roundID
    return openChanges('round', '', 'review', roundID)
  }

  return {
    checkpointAction, checkpointPaths, restorable, compareCheckpoint, checkpointLabel,
    stageFromMenu, openMerge, mergeDraft, mergeBlock, saveMerge,
    gitQuickStatus, gitEntry, gitRemoteBusy, refreshGitQuickStatus, syncGitVisibility, runGitRemoteOp, refreshReviewAndGit,
    aiCommitBusy, generateCommitMessage, prInfo, prLoading, prCreating, prForm, loadGitPR,
    onPRSectionToggle, submitCreatePR, prCheckClass, sendConflictsToAgent,
    diffComments, activeCommentIdx, diffCommentDraft, commentLine, openDiffCommentBox, submitDiffComment,
    commentsAtLine, removeDiffComment, clearDiffComments, sendDiffCommentsToAgent,
    worktrees, worktreeLoading, worktreeForm, loadWorktrees, onWorktreeSectionToggle,
    submitCreateWorktree, removeWorktree, worktreeState, createWorktreeSession, selectedRoundID, selectCheckpoint,
    review, reviewDismissed, side, findPath, confirming, waiting, tabs,
    changeNames, fileList, visibleFiles, groupByDirectory, toggleDirectory, reviewRows, selectedFile, fileSummary, diffTotals,
    commitGraph, gitMenu, gitPanel, toggleGitDetail, openTreeManager, diffMarks, diffLines, diffRows, diffLayout, splitDiff, firstHunk, branchName, commitSubjects, gitAction, openChanges, closeChanges,
    quoteLine,
  }
}

// 第一父提交沿用原轨，已有的父提交直接汇入对应轨道。
export function historyGraph(commits: GitHistoryCommit[]) {
  const lanes: string[] = []
  const x = (lane: number) => 10 + lane * 14
  const freeLane = () => lanes.includes('') ? lanes.indexOf('') : lanes.length
  const rows = commits.map(commit => {
    const incoming = lanes.indexOf(commit.ID)
    const lane = incoming >= 0 ? incoming : freeLane()
    const paths: { lane:number; d:string }[] = []
    lanes.forEach((id, i) => {
      if (id) paths.push({ lane:i, d:`M${x(i)} 0V${i === lane ? 18 : 36}` })
    })
    lanes[lane] = ''
    const parents = commit.Parents || []
    parents.forEach((id, index) => {
      let target = lanes.indexOf(id)
      if (target < 0) {
        target = index === 0 ? lane : freeLane()
        lanes[target] = id
      }
      paths.push({ lane:target, d:`M${x(lane)} 18C${x(lane)} 29 ${x(target)} 25 ${x(target)} 36` })
    })
    const refs = commit.Refs ? commit.Refs.split(', ') : []
    return { ...commit, refs, paths, lane, cx:x(lane), merge:parents.length > 1 }
  })
  return { rows, width:x(lanes.length - 1) + 10 }
}
