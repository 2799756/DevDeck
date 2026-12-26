package main

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

var (
	errorHints = [][]byte{
		[]byte("ERROR"), []byte("FATAL"), []byte("SEVERE"),
		[]byte("Exception"), []byte("Caused by:"), []byte("BUILD FAILURE"),
		[]byte("ERR!"), []byte("panic:"), []byte("SyntaxError"), []byte("TypeError"),
	}
	logEntryCounter atomic.Uint64

	ansiStripRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

	jsonLevelRe    = regexp.MustCompile(`(?i)"level"\s*:\s*"?(fatal|crit(?:ical)?|error|err|warn(?:ing)?|info|debug|trace|10|20|30|40|50|60)"?`)
	kvLevelRe      = regexp.MustCompile(`(?i)(?:^|\s)(?:level|lvl)\s*=\s*"?(fatal|crit(?:ical)?|error|err|warn(?:ing)?|info|debug|trace)"?(?:\s|$)`)
	bracketLevelRe = regexp.MustCompile(`(?i)^\s*(?:\[?(?:\d{4}[-/]\d{2}[-/]\d{2}[T ])?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\]?\s*)?[\[\(<]?\s*(FATAL|CRIT(?:ICAL)?|SEVERE|ERROR|ERR!|WARN(?:ING)?|INFO|DEBUG|TRACE)\s*[\]\)>:]?(?:\s|$)`)
	tsPrefixRe     = regexp.MustCompile(`^\s*\[?(?:\d{4}[-/]\d{2}[-/]\d{2}[T ])?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\]?\s+`)

	benignCandidateRe = regexp.MustCompile(`(?i)err|warn|fail|exception`)
	benignZeroRe      = regexp.MustCompile(`(?i)\b(?:0\s+(?:errors?|err|warnings?|warns?|failed|failures?|exceptions?)|(?:errors?|err|warnings?|failed|failures?|(?:error|err|fail(?:ure)?|warn(?:ing)?)_(?:count|num|total))\s*[:=]\s*0|no\s+(?:errors?|warnings?|failures?|exceptions?)|(?:without|zero)\s+(?:errors?|warnings?))\b`)
	benignSymbolRe    = regexp.MustCompile(`\b[A-Za-z0-9_]*Error(?:Boundary|Handler|Fallback|Page|View|Modal|Toast|Icon|Codes?|Types?|Message|Schema|Config)\b`)
	benignCodeRe      = regexp.MustCompile(`(?i)\bif\s+err\s*!=\s*nil\b`)
	benignHTTP2xxRe   = regexp.MustCompile(`(?i)\b(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+/\S*error\S*\s+(?:HTTP/\S+\s+)?[23]\d\d\b`)
	fatalOverrideRe   = regexp.MustCompile(`(?i)panic:|build failure|caused by:|traceback \(most recent call last\)|Exception\s*:`)
	heuristicErrRe    = regexp.MustCompile(`(?i)Exception\b|\b(?:fatal|severe|panic|critical|error|err!|failed|SyntaxError|TypeError|ReferenceError|RangeError|URIError|EvalError|AggregateError|AssertionError|RuntimeError|ValueError|KeyError|ImportError|ModuleNotFoundError|AttributeError|OSError|IOError|FileNotFoundError)\b|build failure|caused by:|traceback \(most recent call last\)|失败|错误|异常`)
	heuristicWarnRe   = regexp.MustCompile(`(?i)\bwarn(?:ing)?\b|警告`)
	continuationRe    = regexp.MustCompile(`^(?:Caused by:|Suppressed:|\.\.\.\s+\d+\s+(?:more|common frames omitted)|During handling of the above exception|The above exception was the direct cause|goroutine\s+\d+\s+\[|created by\s+|at\s+[A-Za-z0-9_$.<>]+\()`)
)

// LogEntry 表示带时间戳、流来源与精准级别的结构化日志行。
type LogEntry struct {
	ID           uint64 `json:"id"`
	AtMs         int64  `json:"atMs"`
	Stream       string `json:"stream"`
	Level        string `json:"level"`
	Raw          string `json:"raw"`
	TaskID       string `json:"taskId,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
	TaskName     string `json:"taskName,omitempty"`
	Continuation bool   `json:"continuation,omitempty"`
}

// streamPartial 保存单条未遇换行符的半行缓冲，避免跨块拆词和双流串行。
type streamPartial struct {
	buf []byte
	at  time.Time
}

// runLogArchive 保存任务上一次运行的结构化日志快照，避免重启或自动重启后丢失崩溃现场。
type runLogArchive struct {
	Entries   []LogEntry
	Truncated bool
	EndedAt   int64
	Status    string
	Error     string
}

// logSubscriber 表示一个 SSE 日志订阅者，使用合帧信号避免慢客户端阻塞进程输出。
type logSubscriber struct {
	all    bool
	tasks  map[string]bool
	ch     chan struct{}
	mu     sync.Mutex
	resets map[string]uint64
}

// matches 判断某任务日志是否命中当前订阅范围。
func (s *logSubscriber) matches(taskID string) bool {
	return s.all || s.tasks[taskID]
}

// signal 非阻塞唤醒订阅循环，自动合并高频写入。
func (s *logSubscriber) signal() {
	select {
	case s.ch <- struct{}{}:
	default:
	}
}

// markReset 记录需要向客户端广播 log-reset 的任务编号及对应单调重置序号。
func (s *logSubscriber) markReset(taskID string, seq uint64) {
	s.mu.Lock()
	if s.resets == nil {
		s.resets = map[string]uint64{}
	}
	if seq > s.resets[taskID] {
		s.resets[taskID] = seq
	}
	s.mu.Unlock()
	s.signal()
}

func (s *logSubscriber) discardResetsUpTo(maxSeq uint64) { s.takeResetsUpTo(maxSeq) }

func (s *logSubscriber) takeResets() []string { return s.takeResetsUpTo(^uint64(0)) }

// takeResetsUpTo 取出并删除序号不超过 maxSeq 的重置任务列表，用于续传首帧前对齐状态。
func (s *logSubscriber) takeResetsUpTo(maxSeq uint64) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.resets) == 0 {
		return nil
	}
	var out []string
	for id, seq := range s.resets {
		if seq <= maxSeq {
			out = append(out, id)
			delete(s.resets, id)
		}
	}
	slices.Sort(out)
	return out
}

// logHub 管理单个 App 实例的全部日志订阅者。
type logHub struct {
	mu   sync.Mutex
	subs map[*logSubscriber]bool
}

// subscribe 注册日志订阅并返回取消函数。
func (h *logHub) subscribe(taskIDs []string, all bool) (*logSubscriber, func()) {
	sub := &logSubscriber{
		all:   all,
		tasks: make(map[string]bool, len(taskIDs)),
		ch:    make(chan struct{}, 1),
	}
	for _, id := range taskIDs {
		if id != "" {
			sub.tasks[id] = true
		}
	}
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[*logSubscriber]bool{}
	}
	h.subs[sub] = true
	h.mu.Unlock()
	return sub, func() {
		h.mu.Lock()
		delete(h.subs, sub)
		h.mu.Unlock()
	}
}

// notifyAppend 在任务产生新日志行时非阻塞通知匹配订阅者。
func (h *logHub) notifyAppend(taskID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.matches(taskID) {
			sub.signal()
		}
	}
}

// notifyReset 在任务清空或重新启动时通知匹配订阅者重置画布并附带重置序号。
func (h *logHub) notifyReset(taskID string, seq uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.matches(taskID) {
			sub.markReset(taskID, seq)
		}
	}
}

// 日志归档、订阅和任务锁随所属 App 一起回收。
type appLogExtras struct {
	mu          sync.Mutex
	prevRuns    map[string]*runLogArchive
	hub         *logHub
	onDirty     func()
	touchTimer  *time.Timer
	touchGen    uint64
	taskLocks   map[string]*sync.Mutex
	waitCancels map[string]map[uint64]context.CancelFunc
	waitSeq     uint64
}

func lookupAppExtras(a *App) *appLogExtras {
	if a == nil {
		return nil
	}
	return a.extras.Load()
}

func appExtras(a *App) *appLogExtras {
	for {
		if ex := a.extras.Load(); ex != nil {
			return ex
		}
		ex := &appLogExtras{
			prevRuns:    map[string]*runLogArchive{},
			hub:         &logHub{},
			taskLocks:   map[string]*sync.Mutex{},
			waitCancels: map[string]map[uint64]context.CancelFunc{},
		}
		if a.extras.CompareAndSwap(nil, ex) {
			return ex
		}
	}
}

// releaseAppExtras 回收已关闭临时终端 App 对应的扩展状态，防止内存泄漏。
func releaseAppExtras(a *App) {
	if a == nil {
		return
	}
	if ex := a.extras.Swap(nil); ex != nil {
		var cancels []context.CancelFunc
		ex.mu.Lock()
		if ex.touchTimer != nil {
			ex.touchTimer.Stop()
			ex.touchTimer = nil
		}
		ex.touchGen++
		for _, m := range ex.waitCancels {
			for _, fn := range m {
				cancels = append(cancels, fn)
			}
		}
		clear(ex.waitCancels)
		ex.mu.Unlock()
		for _, fn := range cancels {
			fn()
		}
	}
}

// cancelPersistProjects 停止并清空待执行的防抖持久化定时器，避免覆盖最新落盘配置。
func (a *App) cancelPersistProjects() {
	ex := lookupAppExtras(a)
	if ex == nil {
		return
	}
	ex.mu.Lock()
	if ex.touchTimer != nil {
		ex.touchTimer.Stop()
		ex.touchTimer = nil
	}
	ex.touchGen++
	ex.mu.Unlock()
}

// pruneTaskExtrasLocked 清理已删除任务残留的历史日志快照、任务锁与等待取消登记。
func (a *App) pruneTaskExtrasLocked(seen map[string]bool) {
	ex := lookupAppExtras(a)
	if ex == nil {
		return
	}
	var cancels []context.CancelFunc
	ex.mu.Lock()
	for key := range ex.prevRuns {
		if !seen[key] {
			delete(ex.prevRuns, key)
		}
	}
	for key := range ex.taskLocks {
		if !seen[key] {
			delete(ex.taskLocks, key)
		}
	}
	for key, m := range ex.waitCancels {
		if !seen[key] {
			for _, fn := range m {
				cancels = append(cancels, fn)
			}
			delete(ex.waitCancels, key)
		}
	}
	ex.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// registerWaitCancel 登记任务就绪等待的取消函数，便于停止操作立即打断等待。
func (a *App) registerWaitCancel(taskIDs []string, cancel context.CancelFunc) func() {
	if cancel == nil || len(taskIDs) == 0 {
		return func() {}
	}
	ex := appExtras(a)
	ex.mu.Lock()
	ex.waitSeq++
	token := ex.waitSeq
	if ex.waitCancels == nil {
		ex.waitCancels = map[string]map[uint64]context.CancelFunc{}
	}
	unique := make([]string, 0, len(taskIDs))
	for _, id := range taskIDs {
		if id == "" || slices.Contains(unique, id) {
			continue
		}
		unique = append(unique, id)
		if ex.waitCancels[id] == nil {
			ex.waitCancels[id] = map[uint64]context.CancelFunc{}
		}
		ex.waitCancels[id][token] = cancel
	}
	ex.mu.Unlock()
	return func() {
		ex := lookupAppExtras(a)
		if ex == nil {
			return
		}
		ex.mu.Lock()
		for _, id := range unique {
			if m := ex.waitCancels[id]; m != nil {
				delete(m, token)
				if len(m) == 0 {
					delete(ex.waitCancels, id)
				}
			}
		}
		ex.mu.Unlock()
	}
}

// cancelTaskWaits 触发指定任务关联的全部就绪等待取消函数。
func (a *App) cancelTaskWaits(taskID string) {
	if taskID == "" {
		return
	}
	ex := lookupAppExtras(a)
	if ex == nil {
		return
	}
	var cancels []context.CancelFunc
	ex.mu.Lock()
	if m := ex.waitCancels[taskID]; len(m) > 0 {
		cancels = make([]context.CancelFunc, 0, len(m))
		for _, fn := range m {
			cancels = append(cancels, fn)
		}
		delete(ex.waitCancels, taskID)
	}
	ex.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// taskLock 返回按任务粒度隔离的操作锁，避免单个慢服务阻塞其他任务与只读查询。
func (a *App) taskLock(taskID string) *sync.Mutex {
	ex := appExtras(a)
	ex.mu.Lock()
	defer ex.mu.Unlock()
	mu := ex.taskLocks[taskID]
	if mu == nil {
		mu = &sync.Mutex{}
		ex.taskLocks[taskID] = mu
	}
	return mu
}

// SetDirtyCallback 注册运行态变化通知，用于触发 /events SSE 的 desktop-dirty 事件。
func (a *App) SetDirtyCallback(fn func()) {
	if fn == nil {
		if ex := lookupAppExtras(a); ex != nil {
			ex.mu.Lock()
			ex.onDirty = nil
			ex.mu.Unlock()
		}
		return
	}
	ex := appExtras(a)
	ex.mu.Lock()
	ex.onDirty = fn
	ex.mu.Unlock()
}

// notifyDirty 非阻塞触发桌面运行态变更广播，未注册扩展状态时直接跳过避免重新插入 map。
func (a *App) notifyDirty() {
	ex := lookupAppExtras(a)
	if ex == nil {
		return
	}
	ex.mu.Lock()
	fn := ex.onDirty
	ex.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// runStreamWriter 将标准输出或标准错误管道定向写入同一任务的结构化日志流。
type runStreamWriter struct {
	r      *run
	stream string
}

// Write 将管道字节按来源流写入任务日志缓冲。
func (w runStreamWriter) Write(b []byte) (int, error) {
	return w.r.writeStream(w.stream, b)
}

var _ io.Writer = runStreamWriter{}

// active 判断任务是否仍持有进程组。
func (r *run) active() bool { return r.job != 0 }

// stripANSI 去除控制序列以供级别判断、错误摘要与纯文本导出使用。
func stripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	return ansiStripRe.ReplaceAllString(s, "")
}

// normalizeLevelToken 将日志框架级别名或 Pino 数值映射为 info/warn/error。
func normalizeLevelToken(tok string) string {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "fatal", "crit", "critical", "severe", "error", "err", "err!", "50", "60":
		return "error"
	case "warn", "warning", "40":
		return "warn"
	default:
		return "info"
	}
}

// classifyLogLevel 优先识别结构化级别，再过滤良性误报词执行启发式分类。
func classifyLogLevel(clean, stream string) (string, bool) {
	trimmed := strings.TrimSpace(clean)
	if trimmed == "" {
		return "info", false
	}
	if stream == "system" {
		if strings.Contains(trimmed, "运行失败") || strings.Contains(trimmed, "自动重启失败") {
			return "error", true
		}
		return "info", true
	}
	var match []string
	if strings.Contains(trimmed, "\"") {
		match = jsonLevelRe.FindStringSubmatch(trimmed)
	}
	if match == nil && strings.Contains(trimmed, "=") {
		match = kvLevelRe.FindStringSubmatch(trimmed)
	}
	if match == nil {
		match = bracketLevelRe.FindStringSubmatch(trimmed)
	}
	if match != nil {
		lvl := normalizeLevelToken(match[1])
		if lvl == "info" && fatalOverrideRe.MatchString(trimmed) {
			return "error", true
		}
		return lvl, true
	}
	scrubbed := trimmed
	if benignCandidateRe.MatchString(trimmed) {
		for _, re := range []*regexp.Regexp{benignZeroRe, benignSymbolRe, benignCodeRe, benignHTTP2xxRe} {
			scrubbed = re.ReplaceAllString(scrubbed, " ")
		}
	}
	if heuristicErrRe.MatchString(scrubbed) {
		return "error", false
	}
	if heuristicWarnRe.MatchString(scrubbed) {
		return "warn", false
	}
	return "info", false
}

// isLogContinuation 判断日志行是否为前一条记录的堆栈或缩进续行。
func isLogContinuation(clean string, explicit bool, prev *LogEntry) bool {
	if prev == nil || explicit || strings.TrimSpace(clean) == "" {
		return false
	}
	if tsPrefixRe.MatchString(clean) {
		return false
	}
	if strings.HasPrefix(clean, "\t") || strings.HasPrefix(clean, "  ") {
		return true
	}
	return continuationRe.MatchString(strings.TrimSpace(clean))
}

// compactErrorSummary 压缩单行错误摘要，供任务状态卡与健康面板直接展示。
func compactErrorSummary(clean string) string {
	return truncateRunes(strings.Join(strings.Fields(clean), " "), 200)
}

// decodeRawLine 处理单行回车覆盖并按需用目标代码页转为 UTF-8。
func decodeRawLine(line []byte, codePage uint32) string {
	line = bytes.TrimRight(line, "\r")
	if i := bytes.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	if utf8.Valid(line) {
		return string(line)
	}
	return decodeLine(line, codePage)
}

// activeEntriesLocked 返回当前有效的结构化日志切片视图（调用方需持有 r.mu）。
func (r *run) activeEntriesLocked() []LogEntry {
	if r.entryHead >= len(r.entries) {
		return nil
	}
	return r.entries[r.entryHead:]
}

// compactEntriesLocked 在头部空洞累积到阈值或容量将满时批量压缩日志缓冲，将单行淘汰均摊降至 O(1)。
func (r *run) compactEntriesLocked() {
	if r.entryHead == 0 {
		return
	}
	n := copy(r.entries, r.entries[r.entryHead:])
	clear(r.entries[n:])
	r.entries = r.entries[:n]
	r.entryHead = 0
}

// appendEntryLocked 将解码后的单行加入结构化环形缓冲，维护错误计数与容量上限。
func (r *run) appendEntryLocked(stream string, rawLine []byte, nowMs int64) {
	raw := decodeRawLine(rawLine, r.logCodePage)
	clean := stripANSI(raw)
	active := r.activeEntriesLocked()
	var prev *LogEntry
	if n := len(active); n > 0 {
		prev = &active[n-1]
	}
	level, explicit := classifyLogLevel(clean, stream)
	cont := isLogContinuation(clean, explicit, prev)
	if cont && prev != nil && level == "info" && prev.Level != "info" {
		level = prev.Level
	}
	entry := LogEntry{
		ID:           logEntryCounter.Add(1),
		AtMs:         nowMs,
		Stream:       stream,
		Level:        level,
		Raw:          raw,
		TaskID:       r.taskID,
		ProjectID:    r.projectID,
		TaskName:     r.taskName,
		Continuation: cont,
	}
	// 满载淘汰前留出批量压缩余量，避免每行搬移或底层切片重复扩容。
	const compactBatch = 1024
	if len(r.entries) == cap(r.entries) && r.entryHead > 0 {
		if r.entryHead < compactBatch && cap(r.entries) < maxRunLogLines+compactBatch {
			n := len(r.entries) - r.entryHead
			grown := make([]LogEntry, n, max(cap(r.entries), min(maxRunLogLines+compactBatch, n+compactBatch)))
			copy(grown, r.entries[r.entryHead:])
			r.entries = grown
			r.entryHead = 0
		} else {
			r.compactEntriesLocked()
		}
	}
	r.entries = append(r.entries, entry)
	r.entryBytes += len(raw) + 64
	if level == "error" && !cont {
		summary := compactErrorSummary(clean)
		if stream == "system" {
			// 系统退出提示仅在尚无进程输出错误时兜底，不覆盖真实根因也不重复计入错误数。
			if r.lastErrLine == "" && summary != "" {
				r.lastErrLine = summary
			}
		} else {
			r.errCount++
			if summary != "" {
				r.lastErrLine = summary
			}
		}
	}
	// 超出条数或字节上限时通过推进 head 指针 O(1) 淘汰，并同步扣减被淘汰的进程错误计数。
	evicted := false
	evictedProcErr := false
	for len(r.entries)-r.entryHead > maxRunLogLines || (r.entryBytes > maxRunLogBytes && len(r.entries)-r.entryHead > 1) {
		old := r.entries[r.entryHead]
		r.entries[r.entryHead] = LogEntry{}
		r.entryHead++
		r.entryBytes -= len(old.Raw) + 64
		if old.Stream != "system" && old.Level == "error" && !old.Continuation && r.errCount > 0 {
			r.errCount--
			evictedProcErr = true
		}
		evicted = true
	}
	if evicted {
		r.entriesDropped = true
		if evictedProcErr && r.errCount == 0 {
			r.lastErrLine = ""
		}
		if r.entryHead >= compactBatch || (r.entryHead > 0 && r.entryHead*2 >= cap(r.entries)) {
			r.compactEntriesLocked()
		}
	}
}

// flushIdlePartialsLocked 将停留超过阈值的无换行半行提前落入结构化列表，保证交互提示可见。
func (r *run) flushIdlePartialsLocked(now time.Time, force bool) bool {
	if len(r.partials) == 0 {
		return false
	}
	flushed := false
	nowMs := now.UnixMilli()
	for _, stream := range []string{"stdout", "stderr", "system"} {
		p := r.partials[stream]
		if p == nil || len(p.buf) == 0 {
			continue
		}
		if !force && now.Sub(p.at) < 100*time.Millisecond {
			continue
		}
		r.appendEntryLocked(stream, p.buf, nowMs)
		p.buf = p.buf[:0]
		flushed = true
	}
	return flushed
}

// flushStreams 在子进程管道关闭时排空所有未换行的残余文本并通知订阅者。
func (r *run) flushStreams() {
	r.mu.Lock()
	flushed := r.flushIdlePartialsLocked(time.Now(), true)
	notify := r.onLog
	taskID := r.taskID
	r.mu.Unlock()
	if flushed && notify != nil {
		notify(taskID)
	}
}

// Write 保留向后兼容的默认标准输出写入入口。
func (r *run) Write(b []byte) (int, error) {
	return r.writeStream("stdout", b)
}

// writeSystem 写入由 Orvix 生成的生命周期或分隔日志行。
func (r *run) writeSystem(text string) {
	if text == "" {
		return
	}
	_, _ = r.writeStream("system", []byte(text))
}

// writeStream 同时维护兼容原始缓冲与 2 MiB 结构化日志流，并异步唤醒 SSE 订阅者。
func (r *run) writeStream(stream string, b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if stream == "" {
		stream = "stdout"
	}
	now := time.Now()
	nowMs := now.UnixMilli()

	r.mu.Lock()
	// 1. 维护兼容原始字节环形缓冲（保留 256 KiB 上限供既有 logSnapshot 与回归测试兼容）。
	tail := b
	if drop := len(r.log) + len(b) - maxLogBytes; drop > 0 {
		r.logDropped = true
		var kept []byte
		if drop >= len(r.log) {
			tail = b[drop-len(r.log):]
		} else {
			kept = r.log[drop:]
		}
		if i := bytes.IndexByte(kept, '\n'); i >= 0 {
			kept = kept[i+1:]
		} else if i := bytes.IndexByte(tail, '\n'); i >= 0 && i+1 < len(tail) {
			kept = nil
			tail = tail[i+1:]
		}
		r.lastHint = max(0, r.lastHint-(len(r.log)-len(kept)))
		r.log = r.log[:copy(r.log, kept)]
	}
	if len(r.log)+len(tail) > cap(r.log) {
		next := make([]byte, len(r.log), min(maxLogBytes, max(64, 2*cap(r.log), len(r.log)+len(tail))))
		copy(next, r.log)
		r.log = next
	}
	r.log = append(r.log, tail...)
	start := max(0, len(r.log)-len(tail)-15)
	for _, pat := range errorHints {
		if i := bytes.LastIndex(r.log[start:], pat); i >= 0 {
			r.hasErr = true
			r.lastHint = max(r.lastHint, start+i+1)
		}
	}
	r.seq = logSeqCounter.Add(1)

	// 2. 按流切分结构化日志行，保留未遇换行的半行缓冲。
	if r.partials == nil {
		r.partials = map[string]*streamPartial{}
	}
	sp := r.partials[stream]
	if sp == nil {
		sp = &streamPartial{}
		r.partials[stream] = sp
	}
	rem := b
	for len(rem) > 0 {
		idx := bytes.IndexByte(rem, '\n')
		if idx < 0 {
			sp.buf = append(sp.buf, rem...)
			sp.at = now
			// 超长无换行单行按 32 KiB 强制切段，防止半行无限膨胀。
			if len(sp.buf) >= 32<<10 {
				r.appendEntryLocked(stream, sp.buf, nowMs)
				sp.buf = sp.buf[:0]
			}
			break
		}
		var line []byte
		if len(sp.buf) > 0 {
			sp.buf = append(sp.buf, rem[:idx]...)
			line = sp.buf
		} else {
			line = rem[:idx]
		}
		r.appendEntryLocked(stream, line, nowMs)
		sp.buf = sp.buf[:0]
		rem = rem[idx+1:]
	}
	notify := r.onLog
	taskID := r.taskID
	r.mu.Unlock()

	if notify != nil {
		notify(taskID)
	}
	return len(b), nil
}

// snapshotArchive 克隆当前运行的结构化日志，供下次重启后回看。
func (r *run) snapshotArchive(status, errMsg string) *runLogArchive {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	r.flushIdlePartialsLocked(time.Now(), true)
	active := r.activeEntriesLocked()
	if len(active) == 0 {
		r.mu.Unlock()
		return nil
	}
	entries := slices.Clone(active)
	truncated := r.entriesDropped
	r.mu.Unlock()
	return &runLogArchive{
		Entries:   entries,
		Truncated: truncated,
		EndedAt:   time.Now().UnixMilli(),
		Status:    status,
		Error:     errMsg,
	}
}

// archiveRun 保存任务旧运行的日志快照，仅在存在输出时替换历史快照。
func (a *App) archiveRun(taskID string, old *run) {
	if old == nil || taskID == "" {
		return
	}
	arch := old.snapshotArchive(old.Status, old.Error)
	if arch == nil {
		return
	}
	ex := appExtras(a)
	ex.mu.Lock()
	ex.prevRuns[taskID] = arch
	ex.mu.Unlock()
}

// HasPrevLog 以 O(1) 开销判断任务是否存在可回看的上次运行日志。
func (a *App) HasPrevLog(taskID string) bool {
	ex := lookupAppExtras(a)
	if ex == nil {
		return false
	}
	ex.mu.Lock()
	arch := ex.prevRuns[taskID]
	ex.mu.Unlock()
	return arch != nil && len(arch.Entries) > 0
}

type logSummary struct {
	seq              uint64
	hasLog, hasError bool
	errorCount       int
	lastError        string
}

// 服务卡片的各项日志指标取自同一次读取，避免重复加锁和跨版本拼接。
func (a *App) logSummary(id string) logSummary {
	a.mu.Lock()
	r := a.runs[id]
	failed := r != nil && r.Status == "failed"
	a.mu.Unlock()
	if r == nil {
		return logSummary{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	hasEntries := len(r.activeEntriesLocked()) > 0
	hasError := r.errCount > 0
	if !hasEntries {
		hasError = r.lastHint > 0
	}
	return logSummary{seq: r.seq, hasLog: hasEntries || len(r.log) > 0, hasError: failed || hasError, errorCount: r.errCount, lastError: r.lastErrLine}
}

func (a *App) LogErrorCount(id string) int    { return a.logSummary(id).errorCount }
func (a *App) LastErrorLine(id string) string { return a.logSummary(id).lastError }
func (a *App) LogSeq(id string) uint64        { return a.logSummary(id).seq }
func (a *App) HasLog(id string) bool          { return a.logSummary(id).hasLog }
func (a *App) HasLogError(id string) bool     { return a.logSummary(id).hasError }

// SubscribeLogs 注册结构化日志实时订阅，支持多任务及 all 聚合流。
func (a *App) SubscribeLogs(taskIDs []string, all bool) (*logSubscriber, func()) {
	return appExtras(a).hub.subscribe(taskIDs, all)
}

// notifyLogAppend 通知所有匹配订阅者拉取新增日志，仅在存在扩展状态时通知。
func (a *App) notifyLogAppend(taskID string) {
	if ex := lookupAppExtras(a); ex != nil {
		ex.hub.notifyAppend(taskID)
	}
}

// notifyLogResetSeq 携带单调重置序号通知所有匹配订阅者当前任务已清空或重启。
func (a *App) notifyLogResetSeq(taskID string, seq uint64) {
	if ex := lookupAppExtras(a); ex != nil {
		ex.hub.notifyReset(taskID, seq)
	}
}

// notifyLogReset 通知所有匹配订阅者当前任务已清空或重启。
func (a *App) notifyLogReset(taskID string) {
	a.notifyLogResetSeq(taskID, logEntryCounter.Add(1))
}

// LogEntriesSnapshot 按任务范围与游标读取结构化日志条目，支持历史快照与多服务时间线聚合。
func (a *App) LogEntriesSnapshot(taskIDs []string, all bool, since uint64, prev bool) (entries []LogEntry, hasPrev bool, truncated bool, lastID uint64) {
	entries, hasPrev, truncated, lastID, _, _ = a.logEntriesSnapshotBounded(taskIDs, all, since, prev)
	return entries, hasPrev, truncated, lastID
}

func logsAfter(entries []LogEntry, since uint64) []LogEntry {
	if since == 0 {
		return entries
	}
	return entries[sort.Search(len(entries), func(i int) bool { return entries[i].ID > since }):]
}

// logEntriesSnapshotBounded 以统一 highWater 上界采集多任务一致快照，避免多任务交错写入导致丢行。
func (a *App) logEntriesSnapshotBounded(taskIDs []string, all bool, since uint64, prev bool) (entries []LogEntry, hasPrev bool, truncated bool, lastID uint64, highWater uint64, hasMore bool) {
	if prev && !all && len(taskIDs) == 1 {
		ex := lookupAppExtras(a)
		if ex == nil {
			return nil, false, false, since, since, false
		}
		id := taskIDs[0]
		ex.mu.Lock()
		arch := ex.prevRuns[id]
		ex.mu.Unlock()
		if arch == nil {
			return nil, false, false, since, since, false
		}
		hasPrev = len(arch.Entries) > 0
		truncated = arch.Truncated
		entries = append(entries, logsAfter(arch.Entries, since)...)
		lastID = since
		if len(entries) > 0 {
			lastID = entries[len(entries)-1].ID
		}
		return entries, hasPrev, truncated, lastID, lastID, false
	}

	collectTargets := func() []*run {
		a.mu.Lock()
		defer a.mu.Unlock()
		var list []*run
		if all {
			list = make([]*run, 0, len(a.runs))
			for _, r := range a.runs {
				if r != nil {
					list = append(list, r)
				}
			}
		} else {
			seen := map[string]bool{}
			for _, id := range taskIDs {
				if r := a.runs[id]; id != "" && !seen[id] && r != nil {
					list = append(list, r)
					seen[id] = true
				}
			}
		}
		return list
	}

	// 先短促刷出各目标停留超时的半行缓冲，再取全局 highWater 作为本帧一致 ID 上界。
	now := time.Now()
	for _, r := range collectTargets() {
		r.mu.Lock()
		r.flushIdlePartialsLocked(now, false)
		r.mu.Unlock()
	}
	highWater = logEntryCounter.Load()
	targets := collectTargets()

	if !all && len(taskIDs) == 1 {
		hasPrev = a.HasPrevLog(taskIDs[0])
	}
	lastID = since
	for _, r := range targets {
		r.mu.Lock()
		truncated = truncated || r.entriesDropped
		batch := logsAfter(r.activeEntriesLocked(), since)
		if n := len(batch); n > 0 && batch[n-1].ID > highWater {
			hasMore = true
			batch = batch[:sort.Search(n, func(i int) bool { return batch[i].ID > highWater })]
		}
		if n := len(batch); n > 0 {
			entries = append(entries, batch...)
			lastID = max(lastID, batch[n-1].ID)
		}
		r.mu.Unlock()
	}
	if len(targets) > 1 {
		slices.SortFunc(entries, func(a, b LogEntry) int {
			return cmp.Or(cmp.Compare(a.AtMs, b.AtMs), cmp.Compare(a.ID, b.ID))
		})
	}
	return entries, hasPrev, truncated, lastID, highWater, hasMore
}

// ExportLogs 将指定任务当前或上次运行的日志格式化为纯文本文件以供下载。
func (a *App) ExportLogs(taskID string, prev bool) (string, string, bool) {
	if taskID == "" {
		return "", "", false
	}
	taskName := taskID
	a.mu.Lock()
	for _, p := range a.projects {
		for _, t := range p.Tasks {
			if t.ID == taskID {
				taskName = p.Name + "-" + t.Name
				break
			}
		}
	}
	a.mu.Unlock()

	entries, _, _, _ := a.LogEntriesSnapshot([]string{taskID}, false, 0, prev)
	if len(entries) == 0 && !prev {
		raw := a.Logs(taskID)
		if raw == "" {
			return "", "", false
		}
		return sanitizeLogFilename(taskName, prev), stripANSI(raw), true
	}
	if len(entries) == 0 {
		return "", "", false
	}
	var b strings.Builder
	for _, e := range entries {
		ts := time.UnixMilli(e.AtMs).Format("2006-01-02 15:04:05.000")
		fmt.Fprintf(&b, "%s [%s] %s\n", ts, e.Stream, stripANSI(e.Raw))
	}
	return sanitizeLogFilename(taskName, prev), b.String(), true
}

// sanitizeLogFilename 过滤下载文件名中的非法路径字符。
func sanitizeLogFilename(name string, prev bool) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' || r < 32:
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	base := strings.Trim(b.String(), " .")
	if base == "" {
		base = "orvix"
	}
	if prev {
		base += "-prev"
	}
	return base + "-" + time.Now().Format("20060102-150405") + ".log"
}

// decodeLine 使用指定 Windows 代码页解码非 UTF-8 日志，默认使用系统 ANSI 代码页。
func decodeLine(line []byte, codePage uint32) string {
	if len(line) == 0 {
		return ""
	}
	n, err := windows.MultiByteToWideChar(codePage, 0, &line[0], int32(len(line)), nil, 0)
	if err == nil && n > 0 {
		buf := make([]uint16, n)
		if got, err := windows.MultiByteToWideChar(codePage, 0, &line[0], int32(len(line)), &buf[0], n); err == nil && got > 0 {
			return windows.UTF16ToString(buf[:got])
		}
	}
	return strings.ToValidUTF8(string(line), "")
}

// decodeLogBytes 规范化终端回车进度覆盖并按行解码日志字节流。
func decodeLogBytes(raw []byte, codePage uint32) string {
	if len(raw) == 0 {
		return ""
	}

	var out strings.Builder
	out.Grow(len(raw))
	for {
		line, rest, found := bytes.Cut(raw, []byte{'\n'})
		line = bytes.TrimRight(line, "\r")
		if i := bytes.LastIndexByte(line, '\r'); i >= 0 {
			line = line[i+1:]
		}
		if utf8.Valid(line) {
			out.Write(line)
		} else {
			out.WriteString(decodeLine(line, codePage))
		}
		if !found {
			break
		}
		out.WriteByte('\n')
		raw = rest
	}
	return out.String()
}

// 超出上限时优先保留完整行，单行过长则从 UTF-8 字符边界开始。
func logTailStart(raw []byte, limit int) int {
	if limit <= 0 || len(raw) <= limit {
		return 0
	}
	start := len(raw) - limit
	if raw[start-1] == '\n' {
		return start
	}
	if i := bytes.IndexByte(raw[start:], '\n'); i >= 0 && start+i+1 < len(raw) {
		return start + i + 1
	}
	for start < len(raw) && !utf8.RuneStart(raw[start]) {
		start++
	}
	return start
}

// 普通 UTF-8 日志只复制可见尾部，回车覆盖和代码页转换仍在锁外完成。
func (a *App) logSnapshot(k string, prev uint64, limit int) (uint64, *string, bool) {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return 0, new(string), false
	}
	return r.logTailSnapshot(prev, limit)
}

func (r *run) logTailSnapshot(prev uint64, limit int) (uint64, *string, bool) {
	r.mu.Lock()
	seq, truncated := r.seq, r.logDropped
	if prev != 0 && prev == seq {
		r.mu.Unlock()
		return seq, nil, truncated
	}
	raw := r.log
	if truncated {
		for len(raw) > 0 && !utf8.RuneStart(raw[0]) {
			raw = raw[1:]
		}
	}
	if bytes.IndexByte(raw, '\r') < 0 && utf8.Valid(raw) {
		start := logTailStart(raw, limit)
		text := string(raw[start:])
		r.mu.Unlock()
		return seq, &text, truncated || start > 0
	}
	snap := bytes.Clone(raw)
	r.mu.Unlock()
	text := decodeLogBytes(snap, r.logCodePage)
	start := logTailStart([]byte(text), limit)
	text = text[start:]
	return seq, &text, truncated || start > 0
}

// Logs 读取完整内存日志并自动处理编码与回车覆盖。
func (a *App) Logs(k string) string {
	_, text, _ := a.logSnapshot(k, 0, 0)
	return *text
}

// Clear 清空任务的当前运行日志并广播日志重置事件。
func (a *App) Clear(k string) {
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r != nil {
		r.mu.Lock()
		r.log = nil
		r.logDropped = false
		r.hasErr = false
		r.lastHint = 0
		r.entries = nil
		r.entryHead = 0
		r.entryBytes = 0
		r.entriesDropped = false
		r.errCount = 0
		r.lastErrLine = ""
		r.partials = nil
		r.seq = logSeqCounter.Add(1)
		resetSeq := logEntryCounter.Add(1)
		r.mu.Unlock()
		a.notifyLogResetSeq(k, resetSeq)
		a.notifyDirty()
	}
}

// AppendLog 向已有日志会话追加系统分隔文本（如在日志视图中插入分隔行）。
func (a *App) AppendLog(k, text string) bool {
	if text == "" {
		return false
	}
	a.mu.Lock()
	r := a.runs[k]
	a.mu.Unlock()
	if r == nil {
		return false
	}
	r.writeSystem(text)
	return true
}
