package main

import (
	"fmt"
	w "github.com/lxn/win"
	"golang.org/x/sys/windows"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	emExGetSel         = 0x0434
	emExLimitText      = 0x0435
	emExSetSel         = 0x0437
	emSetBkgndColor    = 0x0443
	emSetCharFormat    = 0x0444
	emSetEventMask     = 0x0445
	emSetTargetDevice  = 0x0448
	emGetTextRange     = 0x044B
	emAutoURLDetect    = 0x045B
	emGetScrollPos     = 0x04DD
	emSetScrollPos     = 0x04DE
	emReplaceSel       = 0x00C2
	emSetMargins       = 0x00D3
	emGetFirstVisLine  = 0x00CE
	emLineScroll       = 0x00B6
	wmSetRedraw        = 0x000B
	wmNotify           = 0x004E
	enLinkCode         = 0x070B
	enmLink            = 0x04000000
	scfDefault         = 0x0000
	scfSelection       = 0x0001
	scfAll             = 0x0004
	cfmBold            = 0x00000001
	cfmUnderline       = 0x00000004
	cfmColor           = 0x40000000
	cfmFace            = 0x20000000
	cfmSize            = 0x80000000
	cfeBold            = 0x00000001
	esSaveSel          = 0x00008000
	sbBottom           = 7
	maxRichRenderSpans = 2400
)

var (
	msfteditOnce       bool
	msfteditLoaded     bool
	uxthemeDLL         = windows.NewLazySystemDLL("uxtheme.dll")
	procSetWindowTheme = uxthemeDLL.NewProc("SetWindowTheme")
	procGetScrollInfo  = user32.NewProc("GetScrollInfo")
)

type scrollInfo struct {
	Size     uint32
	Mask     uint32
	Min      int32
	Max      int32
	Page     uint32
	Pos      int32
	TrackPos int32
}

// charFormatW 对应 Windows CHARFORMATW（4 字节对齐，总大小 92 字节）。
type charFormatW struct {
	Size           uint32
	Mask           uint32
	Effects        uint32
	Height         int32
	Offset         int32
	TextColor      w.COLORREF
	CharSet        byte
	PitchAndFamily byte
	FaceName       [32]uint16
	_              uint16
}

type charRange struct {
	Min int32
	Max int32
}

type textRangeW struct {
	Chrg charRange
	Text *uint16
}

type nmHdr struct {
	HwndFrom uintptr
	IdFrom   uintptr
	Code     uint32
}

// enLink 对应 Windows richedit.h 中 #pragma pack(4) 下的 ENLINK 结构布局。
type enLink struct {
	Hdr      nmHdr
	Msg      uint32
	WParamLo uint32
	WParamHi uint32
	LParamLo uint32
	LParamHi uint32
	Chrg     charRange
}

type ansiState struct {
	hasColor bool
	color    w.COLORREF
	bold     bool
	dim      bool
}

type logSpan struct {
	text  string
	color w.COLORREF
	bold  bool
}

type logRenderState struct {
	taskID      string
	seq         uint64
	query       string
	errorsOnly  bool
	rawRendered string
	ansi        ansiState
	isEmptyHint bool
}

type savedLogScroll struct {
	pt       w.POINT
	atBottom bool
}

type logSession struct {
	project  Project
	task     Task
	label    string
	running  bool
	failed   bool
	hasError bool
}

type logPane struct {
	project    Project
	task       Task
	ctrl       w.HWND
	isRich     bool
	filterEdit w.HWND
	searchOpen bool
	errorsOnly bool
	paused     bool
	totalLines int
	errorCount int
	matchCount int
	copiedAt   time.Time
	state      logRenderState
}

var (
	logPanes         [2]logPane
	activePane       int
	logSplit         bool
	logSplitHoriz    bool
	logSplitRatio    = 0.5
	prefSecondTaskID string
	logScrollMem     = map[string]savedLogScroll{}
	splitterRect     w.RECT
	splitAreaRect    w.RECT
	draggingSplit    bool
)

// visiblePaneCount 返回当前实际显示的日志分栏数量（仅刷新可见分栏）。
func visiblePaneCount() int {
	if logSplit {
		return 2
	}
	return 1
}

// paneIndexForCtrl 查找句柄所属的日志内容控件分栏索引，未命中返回 -1。
func paneIndexForCtrl(h w.HWND) int {
	if mode != "log" || h == 0 {
		return -1
	}
	for i := 0; i < visiblePaneCount(); i++ {
		if logPanes[i].ctrl == h {
			return i
		}
	}
	return -1
}

// paneIndexForFilter 查找句柄所属的日志搜索框分栏索引，未命中返回 -1。
func paneIndexForFilter(h w.HWND) int {
	if mode != "log" || h == 0 {
		return -1
	}
	for i := 0; i < visiblePaneCount(); i++ {
		if logPanes[i].filterEdit == h {
			return i
		}
	}
	return -1
}

// ensureRichEditDLL 按需加载 Windows 系统内置 msftedit.dll。
func ensureRichEditDLL() bool {
	if !msfteditOnce {
		msfteditOnce = true
		if _, err := windows.LoadLibraryEx("msftedit.dll", 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err == nil {
			msfteditLoaded = true
		}
	}
	return msfteditLoaded
}

// applyDarkScrollbar 为子控件启用 Windows 深色滚动条主题。
func applyDarkScrollbar(h w.HWND) {
	if h == 0 {
		return
	}
	if procSetWindowTheme.Find() == nil {
		procSetWindowTheme.Call(uintptr(h), uintptr(unsafe.Pointer(u("DarkMode_Explorer"))), 0)
	}
}

// makeLogCharFormat 构造用于 RichEdit 的等宽着色字符格式。
func makeLogCharFormat(color w.COLORREF, bold, includeFace bool) charFormatW {
	var cf charFormatW
	cf.Size = uint32(unsafe.Sizeof(cf))
	cf.Mask = cfmColor | cfmBold | cfmUnderline
	if bold {
		cf.Effects = cfeBold
	}
	cf.TextColor = color
	if includeFace {
		cf.Mask |= cfmFace | cfmSize
		cf.Height = 190 // 9.5pt，RichEdit 按系统 DPI 自动缩放
		copy(cf.FaceName[:], syscall.StringToUTF16("Consolas"))
	}
	return cf
}

// createLogControl 创建支持 ANSI 彩色、自动 URL 识别与深色滚动条的日志视图控件。
func createLogControl(parent w.HWND, wrap bool) (w.HWND, bool) {
	inst := w.GetModuleHandle(nil)
	if ensureRichEditDLL() {
		style := uint32(w.WS_CHILD | w.WS_VISIBLE | w.WS_TABSTOP | w.WS_VSCROLL | w.WS_HSCROLL |
			w.ES_MULTILINE | w.ES_AUTOVSCROLL | w.ES_AUTOHSCROLL | w.ES_READONLY | esSaveSel)
		h := w.CreateWindowEx(0, u("RichEdit50W"), u(""), style, 0, 0, 1, 1, parent, 0, inst, nil)
		if h != 0 {
			applyDarkScrollbar(h)
			w.SendMessage(h, emExLimitText, 0, 1024*1024)
			w.SendMessage(h, emSetBkgndColor, 0, uintptr(palette().termBg))
			w.SendMessage(h, emAutoURLDetect, 1, 0)
			w.SendMessage(h, emSetEventMask, 0, enmLink)
			pad := uintptr(px(8))
			w.SendMessage(h, emSetMargins, 3, (pad<<16)|pad)
			cf := makeLogCharFormat(logDefaultColor(), false, true)
			w.SendMessage(h, emSetCharFormat, scfDefault, uintptr(unsafe.Pointer(&cf)))
			w.SendMessage(h, emSetCharFormat, scfAll, uintptr(unsafe.Pointer(&cf)))
			applyLogWrap(h, true, wrap)
			return h, true
		}
	}
	h := editWithFont("", true, true, monoFont)
	applyDarkScrollbar(h)
	return h, false
}

// applyLogWrap 切换 RichEdit 日志视图的自动换行状态。
func applyLogWrap(h w.HWND, isRich, wrap bool) {
	if h == 0 || !isRich {
		return
	}
	if wrap {
		w.SendMessage(h, emSetTargetDevice, 0, 0)
	} else {
		w.SendMessage(h, emSetTargetDevice, 0, 1)
	}
}

// ensurePaneControls 按需创建指定分栏的日志控件与独立搜索输入框。
func ensurePaneControls(idx int) {
	if idx < 0 || idx >= len(logPanes) {
		return
	}
	pn := &logPanes[idx]
	if pn.ctrl == 0 {
		pn.ctrl, pn.isRich = createLogControl(wnd, true)
	}
	if pn.filterEdit == 0 {
		pn.filterEdit = edit("", false, false)
		w.ShowWindow(pn.filterEdit, w.SW_HIDE)
	}
}

// destroyPaneControls 保存滚动位置并销毁指定分栏的原生子控件以释放内存。
func destroyPaneControls(idx int) {
	if idx < 0 || idx >= len(logPanes) {
		return
	}
	pn := &logPanes[idx]
	savePaneScroll(pn)
	if pn.ctrl != 0 {
		w.DestroyWindow(pn.ctrl)
		pn.ctrl = 0
	}
	if pn.filterEdit != 0 {
		w.DestroyWindow(pn.filterEdit)
		pn.filterEdit = 0
	}
	*pn = logPane{}
}

// destroyLogPanes 销毁所有日志分栏子控件并重置拖拽状态。
func destroyLogPanes() {
	destroyPaneControls(0)
	destroyPaneControls(1)
	logProject = Project{}
	draggingSplit = false
	splitterRect = w.RECT{}
	splitAreaRect = w.RECT{}
}

// syncLogTheme 在切换明暗主题时同步全部可见日志分栏背景色。
func syncLogTheme() {
	if mode != "log" {
		return
	}
	bg := uintptr(palette().termBg)
	for i := 0; i < visiblePaneCount(); i++ {
		if logPanes[i].ctrl != 0 {
			if logPanes[i].isRich {
				w.SendMessage(logPanes[i].ctrl, emSetBkgndColor, 0, bg)
			}
			w.InvalidateRect(logPanes[i].ctrl, nil, true)
		}
		if logPanes[i].filterEdit != 0 {
			w.InvalidateRect(logPanes[i].filterEdit, nil, true)
		}
	}
}

// savePaneScroll 记录当前任务滚动位置，切换标签回来时无缝还原。
func savePaneScroll(pn *logPane) {
	if pn == nil || pn.ctrl == 0 || pn.task.ID == "" || pn.state.isEmptyHint {
		return
	}
	if pn.errorsOnly || (pn.filterEdit != 0 && strings.TrimSpace(value(pn.filterEdit)) != "") {
		return
	}
	if pn.isRich {
		var pt w.POINT
		w.SendMessage(pn.ctrl, emGetScrollPos, 0, uintptr(unsafe.Pointer(&pt)))
		logScrollMem[pn.task.ID] = savedLogScroll{pt: pt, atBottom: isLogAtBottom(pn.ctrl)}
	}
}

// collectLogSessions 汇总跨项目运行中、异常或已有日志的任务标签（过滤空闲无日志项避免杂乱）。
func collectLogSessions(includeTaskID string) []logSession {
	deck.mu.Lock()
	projects := append([]Project(nil), deck.projects...)
	deck.mu.Unlock()

	var sessions []logSession
	projCounts := map[string]int{}
	for _, p := range projects {
		for _, t := range p.Tasks {
			info := state[t.ID]
			running := info.PID > 0
			failed := !running && info.Status == "failed"
			if !running && !failed && t.ID != includeTaskID && (!p.favorite(t) || !deck.HasLog(t.ID)) {
				continue
			}
			sessions = append(sessions, logSession{project: p, task: t, running: running, failed: failed, hasError: failed || deck.HasLogError(t.ID)})
			projCounts[p.ID]++
		}
	}

	// 同状态下维持原项目和命令顺序。
	for i := range sessions {
		s := &sessions[i]
		s.label = s.project.Name
		if projCounts[s.project.ID] > 1 {
			s.label += " · " + s.task.Name
		}
	}
	slices.SortStableFunc(sessions, func(a, b logSession) int {
		if a.running != b.running {
			if a.running {
				return -1
			}
			return 1
		}
		if a.failed != b.failed {
			if a.failed {
				return -1
			}
			return 1
		}
		return 0
	})
	return sessions
}

// pickSecondPaneTask 优先联调其他项目正在运行的收藏命令，同等条件沿用上次选择。
func pickSecondPaneTask(primary Project, excludeTaskID string) (Project, Task, bool) {
	deck.mu.Lock()
	projects := append([]Project(nil), deck.projects...)
	deck.mu.Unlock()
	var chosen Project
	var task Task
	best := -1
	for _, p := range projects {
		for _, t := range p.Tasks {
			if t.ID == excludeTaskID {
				continue
			}
			info := state[t.ID]
			fav := p.favorite(t)
			if !fav && info.PID == 0 && info.Status != "failed" {
				continue
			}
			score := 0
			if p.ID != primary.ID {
				score += 64
			}
			if info.PID > 0 {
				score += 32
			}
			if fav {
				score += 16
			}
			if t.ID == prefSecondTaskID {
				score += 8
			}
			if info.Status == "failed" || deck.HasLog(t.ID) {
				score += 4
			}
			if t.Service {
				score += 2
			}
			if score > best {
				best = score
				chosen = p
				task = t
			}
		}
	}
	return chosen, task, best >= 0
}

// openLogView 进入日志页，自动恢复上次分栏布局（单栏或上下/左右双栏）。
func openLogView(p Project, t Task) {
	logProject = p
	current = t
	activePane = 0
	logPanes[0] = logPane{project: p, task: t}
	logPanes[1] = logPane{}

	if logSplit {
		if p2, t2, ok := pickSecondPaneTask(p, t.ID); ok && t2.ID != "" {
			logPanes[1] = logPane{project: p2, task: t2}
			prefSecondTaskID = t2.ID
		} else {
			logPanes[1] = logPane{project: p, task: t}
		}
	}

	page("log")
	ensurePaneControls(0)
	if logSplit {
		ensurePaneControls(1)
	}
	updateVisibleLogs()
	syncLogTimer()
	sample()
	draw()
}

// switchPaneTask 切换指定日志分栏的任务，保留原任务滚动位置并还原新任务历史位置。
func switchPaneTask(idx int, p Project, t Task) {
	if idx < 0 || idx >= len(logPanes) {
		return
	}
	pn := &logPanes[idx]
	if pn.task.ID == t.ID {
		return
	}
	savePaneScroll(pn)
	pn.project = p
	pn.task = t
	pn.errorsOnly = false
	pn.paused = false
	pn.searchOpen = false
	pn.copiedAt = time.Time{}
	pn.totalLines = 0
	pn.errorCount = 0
	pn.matchCount = 0
	pn.state = logRenderState{}
	if pn.filterEdit != 0 {
		w.SendMessage(pn.filterEdit, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
		w.ShowWindow(pn.filterEdit, w.SW_HIDE)
	}
	if idx == 0 {
		logProject = p
		current = t
	} else {
		prefSecondTaskID = t.ID
		savePrefs()
	}
	updateLogPane(idx, false)
	draw()
}

// toggleLogSplit 切换单栏与双栏对照模式并持久化偏好；关闭分栏时立即销毁第二分栏控件。
func toggleLogSplit() {
	logSplit = !logSplit
	if logSplit {
		if p2, t2, ok := pickSecondPaneTask(logPanes[0].project, logPanes[0].task.ID); ok && t2.ID != "" {
			logPanes[1] = logPane{project: p2, task: t2}
			prefSecondTaskID = t2.ID
		} else {
			logPanes[1] = logPane{project: logPanes[0].project, task: logPanes[0].task}
		}
		ensurePaneControls(1)
		updateLogPane(1, false)
	} else {
		destroyPaneControls(1)
		activePane = 0
	}
	savePrefs()
	draw()
}

// toggleLogSplitDirection 切换双栏上下布局与左右布局并持久化。
func toggleLogSplitDirection() {
	logSplitHoriz = !logSplitHoriz
	savePrefs()
	draw()
}

// cycleLogTab 在单栏模式下使用 Ctrl+Tab 快速循环切换跨项目活跃标签。
func cycleLogTab(forward bool) {
	if mode != "log" || logSplit {
		return
	}
	sessions := collectLogSessions(logPanes[0].task.ID)
	if len(sessions) <= 1 {
		return
	}
	cur := 0
	for i, s := range sessions {
		if s.task.ID == logPanes[0].task.ID {
			cur = i
			break
		}
	}
	next := (cur + 1) % len(sessions)
	if !forward {
		next = (cur - 1 + len(sessions)) % len(sessions)
	}
	switchPaneTask(0, sessions[next].project, sessions[next].task)
}

// logDefaultColor 返回日志终端默认前景色。
func logDefaultColor() w.COLORREF { return rgb(218, 224, 234) }

// logMutedColor 返回次要/系统消息颜色。
func logMutedColor() w.COLORREF { return rgb(132, 144, 162) }

// logStackColor 返回堆栈跟踪行颜色。
func logStackColor() w.COLORREF { return rgb(148, 160, 178) }

// logErrorColor 返回错误日志高亮颜色。
func logErrorColor() w.COLORREF { return rgb(248, 113, 113) }

// logWarnColor 返回警告日志高亮颜色。
func logWarnColor() w.COLORREF { return rgb(251, 191, 36) }

// logSuccessColor 返回成功与启动就绪高亮颜色。
func logSuccessColor() w.COLORREF { return rgb(74, 222, 128) }

// logMatchColor 返回搜索命中词的高亮颜色。
func logMatchColor() w.COLORREF { return rgb(253, 224, 71) }

// ansi16Color 将标准与高亮 16 色 ANSI 码映射为深色终端高可读配色。
func ansi16Color(code int) (w.COLORREF, bool) {
	switch code {
	case 30:
		return rgb(110, 118, 129), true
	case 31:
		return rgb(248, 113, 113), true
	case 32:
		return rgb(74, 222, 128), true
	case 33:
		return rgb(251, 191, 36), true
	case 34:
		return rgb(96, 165, 250), true
	case 35:
		return rgb(192, 132, 252), true
	case 36:
		return rgb(56, 189, 248), true
	case 37:
		return rgb(218, 224, 234), true
	case 90:
		return rgb(132, 144, 162), true
	case 91:
		return rgb(252, 165, 165), true
	case 92:
		return rgb(134, 239, 172), true
	case 93:
		return rgb(253, 224, 71), true
	case 94:
		return rgb(147, 197, 253), true
	case 95:
		return rgb(216, 180, 254), true
	case 96:
		return rgb(103, 232, 249), true
	case 97:
		return rgb(248, 250, 252), true
	default:
		return 0, false
	}
}

// ansi256Color 将 xterm 256 色编号转为近似 RGB 颜色。
func ansi256Color(n int) (w.COLORREF, bool) {
	if n < 0 || n > 255 {
		return 0, false
	}
	if n < 8 {
		return ansi16Color(30 + n)
	}
	if n < 16 {
		return ansi16Color(90 + n - 8)
	}
	if n < 232 {
		v := n - 16
		levels := [6]byte{0, 95, 135, 175, 215, 255}
		r := levels[v/36]
		g := levels[(v/6)%6]
		b := levels[v%6]
		return rgb(r, g, b), true
	}
	gray := byte(8 + (n-232)*10)
	return rgb(gray, gray, gray), true
}

// applySGR 根据 CSI ...m 参数更新当前 ANSI 颜色和粗体状态。
func (s *ansiState) applySGR(params string) {
	if params == "" {
		*s = ansiState{}
		return
	}
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		code := 0
		if parts[i] != "" {
			v, err := strconv.Atoi(parts[i])
			if err != nil {
				continue
			}
			code = v
		}
		switch {
		case code == 0:
			*s = ansiState{}
		case code == 1:
			s.bold = true
		case code == 2:
			s.dim = true
		case code == 22:
			s.bold = false
			s.dim = false
		case code == 39:
			s.hasColor = false
			s.color = 0
		case (code >= 30 && code <= 37) || (code >= 90 && code <= 97):
			if c, ok := ansi16Color(code); ok {
				s.hasColor = true
				s.color = c
			}
		case code == 38 && i+2 < len(parts) && parts[i+1] == "5":
			if n, err := strconv.Atoi(parts[i+2]); err == nil {
				if c, ok := ansi256Color(n); ok {
					s.hasColor = true
					s.color = c
				}
			}
			i += 2
		case code == 38 && i+4 < len(parts) && parts[i+1] == "2":
			r, e1 := strconv.Atoi(parts[i+2])
			g, e2 := strconv.Atoi(parts[i+3])
			b, e3 := strconv.Atoi(parts[i+4])
			if e1 == nil && e2 == nil && e3 == nil {
				s.hasColor = true
				s.color = rgb(byte(clampInt(r, 0, 255)), byte(clampInt(g, 0, 255)), byte(clampInt(b, 0, 255)))
			}
			i += 4
		}
	}
}

// clampInt 将整数限制在 [lo, hi] 区间内。
func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// isErrorLogLine 判断日志行是否属于错误、异常或构建失败信息。
func isErrorLogLine(trimmed, upper string) bool {
	if strings.HasPrefix(trimmed, "[DevDeck] 运行失败") {
		return true
	}
	for _, tok := range []string{
		"[ERROR]", " ERROR ", "\tERROR ", "ERROR:", "[FATAL]", " FATAL ", "FATAL:",
		"[SEVERE]", " SEVERE ", "BUILD FAILURE", "COMPILATION ERROR",
		"EXCEPTION", "CAUSED BY:", "ERR!", "PANIC:", "UNHANDLED", "SYNTAXERROR",
		"TYPEERROR", "REFERENCEERROR", "FAILED TO ", "EXIT STATUS",
	} {
		if strings.Contains(upper, tok) {
			return true
		}
	}
	if strings.HasPrefix(upper, "ERROR ") || strings.HasPrefix(upper, "FATAL ") || strings.HasPrefix(upper, "FAIL ") {
		return true
	}
	return false
}

// isWarnLogLine 判断日志行是否属于警告信息。
func isWarnLogLine(upper string) bool {
	if upper == "" {
		return false
	}
	for _, tok := range []string{"[WARN]", "[WARNING]", " WARN ", "\tWARN ", "WARN:", "WARNING:", "DEPRECATED"} {
		if strings.Contains(upper, tok) {
			return true
		}
	}
	return strings.HasPrefix(upper, "WARN ") || strings.HasPrefix(upper, "WARNING ")
}

// isAbnormalLogLine 判断日志行是否应在「仅异常」筛选中保留。
func isAbnormalLogLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	upper := strings.ToUpper(trimmed)
	if isErrorLogLine(trimmed, upper) || isWarnLogLine(upper) {
		return true
	}
	return strings.HasPrefix(trimmed, "at ") && strings.Contains(trimmed, "(") && strings.Contains(trimmed, ")")
}

// classifyPlainLogLine 对不带 ANSI 颜色的普通日志行进行语义配色。
func classifyPlainLogLine(line string) (w.COLORREF, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return logDefaultColor(), false
	}
	if strings.HasPrefix(trimmed, "[DevDeck] 运行失败") {
		return logErrorColor(), true
	}
	if strings.HasPrefix(trimmed, "[DevDeck]") {
		return logMutedColor(), false
	}
	upper := strings.ToUpper(trimmed)
	if isErrorLogLine(trimmed, upper) {
		bold := !strings.HasPrefix(trimmed, "Caused by:")
		return logErrorColor(), bold
	}
	if strings.HasPrefix(trimmed, "at ") && strings.Contains(trimmed, "(") {
		return logStackColor(), false
	}
	if strings.HasPrefix(trimmed, "... ") && strings.HasSuffix(trimmed, " more") {
		return logStackColor(), false
	}
	if isWarnLogLine(upper) {
		return logWarnColor(), false
	}
	lower := strings.ToLower(trimmed)
	for _, tok := range []string{
		"build success", "started ", "listening on", "ready in ",
		"compiled successfully", "local:", "server running", "running on http",
	} {
		if strings.Contains(lower, tok) {
			return logSuccessColor(), false
		}
	}
	return logDefaultColor(), false
}

// parseAnsiLine 解析单行中的 ANSI 颜色转义，并无显式颜色时回退语义高亮。
func parseAnsiLine(line string, st *ansiState) []logSpan {
	if line == "" {
		return nil
	}
	if !st.hasColor && !st.dim && !strings.ContainsRune(line, 0x1b) {
		color, bold := classifyPlainLogLine(line)
		return []logSpan{{text: line, color: color, bold: bold}}
	}
	var rawSpans []logSpan
	usedAnsiColor := false
	var plain strings.Builder
	plain.Grow(len(line))

	flush := func(seg string) {
		if seg == "" {
			return
		}
		plain.WriteString(seg)
		col := logDefaultColor()
		if st.hasColor {
			col = st.color
			usedAnsiColor = true
		} else if st.dim {
			col = logMutedColor()
			usedAnsiColor = true
		}
		rawSpans = append(rawSpans, logSpan{text: seg, color: col, bold: st.bold})
	}

	n := len(line)
	segStart := 0
	for i := 0; i < n; i++ {
		if line[i] != 0x1b {
			continue
		}
		if i > segStart {
			flush(line[segStart:i])
		}
		if i+1 < n && line[i+1] == '[' {
			j := i + 2
			for j < n && !((line[j] >= 'A' && line[j] <= 'Z') || (line[j] >= 'a' && line[j] <= 'z')) {
				j++
			}
			if j < n && line[j] == 'm' {
				st.applySGR(line[i+2 : j])
			}
			i = j
			segStart = i + 1
			continue
		}
		if i+1 < n && line[i+1] == ']' {
			j := i + 2
			for j < n && line[j] != 0x07 && !(line[j] == 0x1b && j+1 < n && line[j+1] == '\\') {
				j++
			}
			if j+1 < n && line[j] == 0x1b && line[j+1] == '\\' {
				j++
			}
			i = j
			segStart = i + 1
			continue
		}
		segStart = i + 1
	}
	if segStart < n {
		flush(line[segStart:])
	}

	if !usedAnsiColor {
		col, bold := classifyPlainLogLine(plain.String())
		return []logSpan{{text: plain.String(), color: col, bold: bold}}
	}
	return rawSpans
}

// highlightQueryInSpans 在筛选结果中对命中的关键词附加高亮粗体。
func highlightQueryInSpans(spans []logSpan, query string) []logSpan {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || len(spans) == 0 {
		return spans
	}
	out := make([]logSpan, 0, len(spans))
	for _, sp := range spans {
		lower := strings.ToLower(sp.text)
		if !strings.Contains(lower, q) {
			out = append(out, sp)
			continue
		}
		if len(lower) != len(sp.text) {
			out = append(out, logSpan{text: sp.text, color: logMatchColor(), bold: true})
			continue
		}
		pos := 0
		for {
			idx := strings.Index(lower[pos:], q)
			if idx < 0 {
				if pos < len(sp.text) {
					out = append(out, logSpan{text: sp.text[pos:], color: sp.color, bold: sp.bold})
				}
				break
			}
			if idx > 0 {
				out = append(out, logSpan{text: sp.text[pos : pos+idx], color: sp.color, bold: sp.bold})
			}
			end := pos + idx + len(q)
			out = append(out, logSpan{text: sp.text[pos+idx : end], color: logMatchColor(), bold: true})
			pos = end
		}
	}
	return out
}

// parseAnsiSpans 逐行合并相邻同样式片段，避免同时保存全部行和未合并的片段。
func parseAnsiSpans(raw string, st *ansiState, query string) []logSpan {
	if raw == "" {
		return nil
	}
	var merged []logSpan
	var text strings.Builder
	var cur logSpan
	flush := func() {
		if text.Len() != 0 {
			cur.text = text.String()
			text.Reset()
		}
		merged = append(merged, cur)
	}
	have := false
	add := func(sp logSpan) {
		if !have {
			cur = sp
			have = true
			return
		}
		if sp.color != cur.color || sp.bold != cur.bold {
			flush()
			cur = sp
			return
		}
		if text.Len() == 0 {
			text.WriteString(cur.text)
		}
		text.WriteString(sp.text)
	}
	for {
		line, rest, more := strings.Cut(raw, "\n")
		ls := parseAnsiLine(line, st)
		if query != "" {
			ls = highlightQueryInSpans(ls, query)
		}
		for _, sp := range ls {
			add(sp)
		}
		if !more {
			break
		}
		color := logDefaultColor()
		if len(ls) > 0 {
			color = ls[len(ls)-1].color
		}
		add(logSpan{text: "\r\n", color: color})
		raw = rest
	}
	if have {
		flush()
	}
	if len(merged) <= maxRichRenderSpans {
		return merged
	}
	splitAt := len(merged) - maxRichRenderSpans + 1
	var head strings.Builder
	for _, sp := range merged[:splitAt] {
		head.WriteString(sp.text)
	}
	compact := make([]logSpan, 1, maxRichRenderSpans)
	compact[0] = logSpan{text: head.String(), color: logDefaultColor()}
	return append(compact, merged[splitAt:]...)
}

// summarizeLogStats 统计日志总行数与异常/警告行数。
func summarizeLogStats(raw string) (totalLines, abnormalLines int) {
	if strings.TrimSpace(raw) == "" {
		return 0, 0
	}
	for line := range strings.SplitSeq(strings.TrimRight(raw, "\n"), "\n") {
		totalLines++
		plain := strings.TrimSpace(stripAnsi(line))
		upper := strings.ToUpper(plain)
		if isErrorLogLine(plain, upper) || isWarnLogLine(upper) {
			abnormalLines++
		}
	}
	return totalLines, abnormalLines
}

// appendedLogStats 统计完整行之后追加的内容，原末尾空行在有新正文时计入总数。
func appendedLogStats(prev, raw string, total, abnormal int) (int, int) {
	delta := raw[len(prev):]
	if strings.TrimSpace(delta) == "" {
		if strings.Trim(delta, "\n") == "" {
			return total, abnormal
		}
		return summarizeLogStats(raw)
	}
	n, e := summarizeLogStats(delta)
	blank := len(prev) - len(strings.TrimRight(prev, "\n")) - 1
	return total + blank + n, abnormal + e
}

// filterRawLogLines 按「仅异常」与关键字筛选原始日志行（保留 ANSI 以便继续着色）。
func filterRawLogLines(raw, query string, errorsOnly bool) (string, int) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" && !errorsOnly {
		return raw, 0
	}
	var matched strings.Builder
	count := 0
	for line := range strings.SplitSeq(strings.TrimRight(raw, "\n"), "\n") {
		plain := stripAnsi(line)
		if errorsOnly && !isAbnormalLogLine(plain) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(plain), q) {
			continue
		}
		if count > 0 {
			matched.WriteByte('\n')
		}
		matched.WriteString(line)
		count++
	}
	return matched.String(), count
}

// appendRichSpans 在 RichEdit 当前选区末尾批量写入带颜色的文本片段。
func appendRichSpans(h w.HWND, spans []logSpan) {
	end := charRange{Min: -1, Max: -1}
	for _, sp := range spans {
		if sp.text == "" {
			continue
		}
		w.SendMessage(h, emExSetSel, 0, uintptr(unsafe.Pointer(&end)))
		cf := makeLogCharFormat(sp.color, sp.bold, false)
		w.SendMessage(h, emSetCharFormat, scfSelection, uintptr(unsafe.Pointer(&cf)))
		w.SendMessage(h, emReplaceSel, 0, uintptr(unsafe.Pointer(u(sp.text))))
	}
}

// isLogAtBottom 检测日志控件垂直滚动条当前是否位于底部附近。
func isLogAtBottom(h w.HWND) bool {
	if h == 0 {
		return true
	}
	si := scrollInfo{Size: uint32(unsafe.Sizeof(scrollInfo{})), Mask: 0x17}
	ok, _, _ := procGetScrollInfo.Call(uintptr(h), 1, uintptr(unsafe.Pointer(&si)))
	if ok == 0 || si.Max <= si.Min {
		return true
	}
	if int32(si.Page) >= si.Max-si.Min+1 {
		return true
	}
	return si.Pos+int32(si.Page) >= si.Max-28
}

// renderRichLog 向 RichEdit 控件增量追加或全量渲染彩色日志，支持自动跟随、暂停锁位与历史滚动还原。
func renderRichLog(h w.HWND, spans []logSpan, incremental, forceBottom, paused bool, restorePt *w.POINT) {
	var savedSel charRange
	var savedScroll w.POINT
	w.SendMessage(h, emExGetSel, 0, uintptr(unsafe.Pointer(&savedSel)))
	follow := forceBottom || (restorePt == nil && !paused && savedSel.Min == savedSel.Max && isLogAtBottom(h))
	if !follow && restorePt == nil {
		w.SendMessage(h, emGetScrollPos, 0, uintptr(unsafe.Pointer(&savedScroll)))
	}
	w.SendMessage(h, wmSetRedraw, 0, 0)
	if !incremental {
		w.SendMessage(h, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
		cf := makeLogCharFormat(logDefaultColor(), false, true)
		w.SendMessage(h, emSetCharFormat, scfAll, uintptr(unsafe.Pointer(&cf)))
	}
	appendRichSpans(h, spans)
	if follow {
		end := charRange{Min: -1, Max: -1}
		w.SendMessage(h, emExSetSel, 0, uintptr(unsafe.Pointer(&end)))
	} else if restorePt != nil {
		top := charRange{Min: 0, Max: 0}
		w.SendMessage(h, emExSetSel, 0, uintptr(unsafe.Pointer(&top)))
		w.SendMessage(h, emSetScrollPos, 0, uintptr(unsafe.Pointer(restorePt)))
	} else {
		w.SendMessage(h, emExSetSel, 0, uintptr(unsafe.Pointer(&savedSel)))
		w.SendMessage(h, emSetScrollPos, 0, uintptr(unsafe.Pointer(&savedScroll)))
	}
	w.SendMessage(h, wmSetRedraw, 1, 0)
	if follow {
		w.SendMessage(h, w.WM_VSCROLL, sbBottom, 0)
	}
	w.InvalidateRect(h, nil, false)
}

// scrollLogToBottom 将日志控件滚动到最底部。
func scrollLogToBottom(h w.HWND, isRich bool) {
	if h == 0 {
		return
	}
	if isRich {
		end := charRange{Min: -1, Max: -1}
		w.SendMessage(h, emExSetSel, 0, uintptr(unsafe.Pointer(&end)))
		w.SendMessage(h, w.WM_VSCROLL, sbBottom, 0)
	} else {
		w.SendMessage(h, w.EM_SETSEL, ^uintptr(0), ^uintptr(0))
		w.SendMessage(h, w.EM_SCROLLCARET, 0, 0)
	}
}

// insertLogNewline 在指定日志分栏中按回车追加空行分隔并立即滚到底部。
func insertLogNewline(idx int) {
	if mode != "log" || idx < 0 || idx >= visiblePaneCount() {
		return
	}
	pn := &logPanes[idx]
	if pn.ctrl == 0 || pn.totalLines == 0 {
		return
	}
	if pn.errorsOnly || (pn.filterEdit != 0 && strings.TrimSpace(value(pn.filterEdit)) != "") {
		return
	}
	if deck.AppendLog(pn.task.ID, "\n") {
		pn.paused = false
		updateLogPane(idx, true)
	}
}

// clearLogPane 清空指定分栏任务日志并复位滚动记忆。
func clearLogPane(idx int) {
	if idx < 0 || idx >= visiblePaneCount() {
		return
	}
	pn := &logPanes[idx]
	deck.Clear(pn.task.ID)
	delete(logScrollMem, pn.task.ID)
	pn.paused = false
	pn.state = logRenderState{}
	updateLogPane(idx, true)
	draw()
}

// copyLogPane 复制指定分栏当前显示（或筛选后）的纯文本日志。
func copyLogPane(idx int) {
	if idx < 0 || idx >= visiblePaneCount() {
		return
	}
	pn := &logPanes[idx]
	raw := deck.Logs(pn.task.ID)
	q := ""
	if pn.filterEdit != 0 {
		q = strings.TrimSpace(value(pn.filterEdit))
	}
	var text, tip string
	if q != "" || pn.errorsOnly {
		filtered, cnt := filterRawLogLines(raw, q, pn.errorsOnly)
		text = stripAnsi(filtered)
		tip = fmt.Sprintf("已复制 %d 行筛选日志", cnt)
	} else {
		text = stripAnsi(raw)
		tip = "已复制日志：" + pn.project.Name
	}
	if copyText(text) {
		pn.copiedAt = time.Now().Add(2000 * time.Millisecond)
		flashNotice(tip)
	}
}

// updateVisibleLogs 仅刷新当前可见的日志分栏（单栏 1 个、双栏 2 个），不解码后台隐藏项目日志。
func updateVisibleLogs() bool {
	if mode != "log" {
		return false
	}
	changed := false
	for i := 0; i < visiblePaneCount(); i++ {
		if updateLogPane(i, false) {
			changed = true
		}
	}
	return changed
}

// updateLogPane 使用版本号快路径与增量追加刷新单个日志分栏。
func updateLogPane(idx int, forceBottom bool) bool {
	if mode != "log" || idx < 0 || idx >= visiblePaneCount() {
		return false
	}
	pn := &logPanes[idx]
	if pn.ctrl == 0 || pn.task.ID == "" {
		return false
	}
	seq := deck.LogSeq(pn.task.ID)
	q := ""
	if pn.filterEdit != 0 {
		q = strings.TrimSpace(value(pn.filterEdit))
	}
	if pn.state.taskID == pn.task.ID && pn.state.seq == seq &&
		pn.state.query == q && pn.state.errorsOnly == pn.errorsOnly {
		return false
	}

	isInitialRender := pn.state.taskID != pn.task.ID || pn.state.isEmptyHint
	prevRaw := pn.state.rawRendered
	raw := deck.Logs(pn.task.ID)
	prevTotal, prevErr := pn.totalLines, pn.errorCount
	canIncremental := pn.isRich &&
		!pn.state.isEmptyHint &&
		pn.state.taskID == pn.task.ID &&
		pn.state.query == "" && q == "" &&
		!pn.state.errorsOnly && !pn.errorsOnly &&
		strings.HasSuffix(prevRaw, "\n") && strings.HasPrefix(raw, prevRaw)

	if canIncremental {
		delta := raw[len(prevRaw):]
		if delta != "" {
			pn.totalLines, pn.errorCount = appendedLogStats(prevRaw, raw, prevTotal, prevErr)
			st := pn.state.ansi
			spans := parseAnsiSpans(delta, &st, "")
			renderRichLog(pn.ctrl, spans, true, forceBottom, pn.paused, nil)
			pn.state.ansi = st
			pn.state.rawRendered = raw
		}
		pn.state.seq = seq
		return pn.totalLines != prevTotal || pn.errorCount != prevErr
	}

	pn.totalLines, pn.errorCount = summarizeLogStats(raw)
	pn.state = logRenderState{
		taskID:     pn.task.ID,
		seq:        seq,
		query:      q,
		errorsOnly: pn.errorsOnly,
	}

	if strings.TrimSpace(raw) == "" {
		pn.matchCount = 0
		pn.state.isEmptyHint = true
		hint := "暂无日志输出，启动任务后将实时显示。"
		if pn.isRich {
			renderRichLog(pn.ctrl, []logSpan{{text: hint, color: logMutedColor()}}, false, true, false, nil)
		} else {
			w.SendMessage(pn.ctrl, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(hint))))
		}
		return true
	}

	filtered, cnt := filterRawLogLines(raw, q, pn.errorsOnly)
	pn.matchCount = cnt
	if (q != "" || pn.errorsOnly) && cnt == 0 {
		pn.state.isEmptyHint = true
		var hint string
		if q != "" && pn.errorsOnly {
			hint = fmt.Sprintf("没有同时匹配异常且包含「%s」的日志行。", q)
		} else if pn.errorsOnly {
			hint = "当前日志中没有检测到错误或警告行。"
		} else {
			hint = fmt.Sprintf("没有包含「%s」的日志行。", q)
		}
		if pn.isRich {
			renderRichLog(pn.ctrl, []logSpan{{text: hint, color: logMutedColor()}}, false, true, false, nil)
		} else {
			w.SendMessage(pn.ctrl, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(hint))))
		}
		return true
	}

	if pn.isRich {
		var st ansiState
		spans := parseAnsiSpans(filtered, &st, q)
		newSession := prevRaw != "" && !strings.HasPrefix(raw, prevRaw)
		if newSession {
			delete(logScrollMem, pn.task.ID)
		}
		var restorePt *w.POINT
		if isInitialRender && !forceBottom && q == "" && !pn.errorsOnly {
			if mem, ok := logScrollMem[pn.task.ID]; ok && !mem.atBottom {
				pt := mem.pt
				restorePt = &pt
			}
		}
		shouldBottom := forceBottom || newSession || q != "" || pn.errorsOnly || (isInitialRender && restorePt == nil)
		renderRichLog(pn.ctrl, spans, false, shouldBottom, pn.paused, restorePt)
		if q == "" && !pn.errorsOnly {
			pn.state.rawRendered = raw
			pn.state.ansi = st
		}
		return true
	}

	// 降级为普通 EDIT 控件
	follow := forceBottom || isInitialRender || (!pn.paused && isLogAtBottom(pn.ctrl))
	firstVisible := 0
	if !follow {
		firstVisible = int(w.SendMessage(pn.ctrl, emGetFirstVisLine, 0, 0))
	}
	display := strings.ReplaceAll(stripAnsi(filtered), "\n", "\r\n")
	w.SendMessage(pn.ctrl, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(display))))
	if follow {
		scrollLogToBottom(pn.ctrl, false)
	} else if firstVisible > 0 {
		w.SendMessage(pn.ctrl, emLineScroll, 0, uintptr(firstVisible))
	}
	return true
}

// handleLogNotify 处理全部可见日志分栏的 EN_LINK 通知，单击 http/https 链接打开浏览器。
func handleLogNotify(lParam uintptr) uintptr {
	if lParam == 0 || mode != "log" {
		return 0
	}
	// 先复制通知头，校验来源和类型后再读取完整链接事件。
	var hdr nmHdr
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&hdr)), lParam, unsafe.Sizeof(hdr))
	if hdr.Code != enLinkCode {
		return 0
	}
	idx := paneIndexForCtrl(w.HWND(hdr.HwndFrom))
	if idx < 0 || !logPanes[idx].isRich {
		return 0
	}
	ctrl := logPanes[idx].ctrl
	var link enLink
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&link)), lParam, unsafe.Sizeof(link))
	if link.Msg != w.WM_LBUTTONUP {
		return 0
	}
	var sel charRange
	w.SendMessage(ctrl, emExGetSel, 0, uintptr(unsafe.Pointer(&sel)))
	if sel.Min != sel.Max {
		return 0
	}
	span := link.Chrg.Max - link.Chrg.Min
	if span <= 0 || span > 2048 {
		return 0
	}
	buf := make([]uint16, span+1)
	tr := textRangeW{Chrg: link.Chrg, Text: &buf[0]}
	w.SendMessage(ctrl, emGetTextRange, 0, uintptr(unsafe.Pointer(&tr)))
	url := strings.TrimSpace(syscall.UTF16ToString(buf))
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		w.ShellExecute(wnd, u("open"), u(url), nil, nil, 1)
		return 1
	}
	return 0
}

// showTaskPickerMenu 弹出 Fluent 风格跨项目任务选择器（带光晕状态灯与勾选标识）。
func showTaskPickerMenu(idx int) {
	if idx < 0 || idx >= visiblePaneCount() {
		return
	}
	pal := palette()
	curID := logPanes[idx].task.ID
	sessions := collectLogSessions("")
	seen := map[string]bool{}
	var items []menuItem

	addEntry := func(p Project, t Task, dotCol w.COLORREF, dotKind int, hint string) {
		proj, task := p, t
		label := proj.Name
		if len(proj.Tasks) > 1 {
			label += " · " + task.Name
		}
		items = append(items, menuItem{
			label:   label,
			hint:    hint,
			dotCol:  dotCol,
			dotKind: dotKind,
			checked: task.ID == curID,
			fn: func() {
				activePane = idx
				switchPaneTask(idx, proj, task)
			},
		})
	}

	for _, s := range sessions {
		seen[s.task.ID] = true
		dotCol, dotKind, hint := pal.textMuted, menuDotHollow, ""
		if s.failed {
			dotCol, dotKind, hint = pal.rose, menuDotGlow, "异常"
		} else if s.running && s.hasError {
			dotCol, dotKind, hint = pal.rose, menuDotGlow, "有报错"
		} else if s.running {
			dotCol, dotKind, hint = pal.emerald, menuDotGlow, "运行中"
		}
		addEntry(s.project, s.task, dotCol, dotKind, hint)
	}

	deck.mu.Lock()
	projects := append([]Project(nil), deck.projects...)
	deck.mu.Unlock()
	addedSep := false
	for _, p := range projects {
		for _, t := range p.Tasks {
			if seen[t.ID] || !p.favorite(t) {
				continue
			}
			if !addedSep && len(items) > 0 {
				items = append(items, menuItem{label: "-"})
				addedSep = true
			}
			addEntry(p, t, pal.textMuted, menuDotHollow, "")
		}
	}
	if len(items) > 0 {
		showFluentMenu(items)
	}
}

// logToDraft 只读取当前分栏的选区，不访问剪贴板或自动调用模型。
func logToDraft(idx int) {
	if idx < 0 || idx >= visiblePaneCount() {
		return
	}
	p := &logPanes[idx]
	if p.ctrl == 0 || !p.isRich {
		flashNotice("当前日志控件不支持选区引用")
		return
	}
	var sel charRange
	w.SendMessage(p.ctrl, emExGetSel, 0, uintptr(unsafe.Pointer(&sel)))
	if sel.Min < 0 || sel.Max <= sel.Min || sel.Max-sel.Min > 3200 {
		flashNotice("请选择 1 至 3200 个字符的日志")
		return
	}
	buf := make([]uint16, 2*(sel.Max-sel.Min)+2)
	tr := textRangeW{Chrg: sel, Text: &buf[0]}
	w.SendMessage(p.ctrl, emGetTextRange, 0, uintptr(unsafe.Pointer(&tr)))
	text := redactExcerpt(syscall.UTF16ToString(buf))
	if text != "" {
		openLogDraft(p.project.ID, text)
	}
}
