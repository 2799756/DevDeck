package main

import (
	"fmt"
	w "github.com/lxn/win"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	mode         string
	fields       []w.HWND
	draft        Project
	current      Task
	logProject   Project
	quickAddMode bool
	index        int
)

// edit 创建与当前主题字体匹配的原生编辑控件。
func edit(s string, multi, ro bool) w.HWND {
	return editWithFont(s, multi, ro, font)
}

// editWithFont 创建指定字体的原生编辑控件。
func editWithFont(s string, multi, ro bool, f w.HFONT) w.HWND {
	style := uint32(w.WS_CHILD | w.WS_VISIBLE | w.WS_TABSTOP | w.ES_AUTOHSCROLL)
	if multi {
		style = uint32(w.WS_CHILD | w.WS_VISIBLE | w.WS_TABSTOP | w.ES_MULTILINE | w.ES_AUTOVSCROLL | w.WS_VSCROLL | w.ES_WANTRETURN)
	}
	if ro {
		style |= w.ES_READONLY
	}
	h := w.CreateWindowEx(0, u("EDIT"), u(s), style, 0, 0, 1, 1, wnd, 0, w.GetModuleHandle(nil), nil)
	w.SendMessage(h, w.WM_SETFONT, uintptr(f), 1)
	w.SendMessage(h, w.EM_SETLIMITTEXT, 524288, 0)
	return h
}

// value 读取原生编辑框文本。
func value(h w.HWND) string {
	if h == 0 {
		return ""
	}
	n := w.SendMessage(h, w.WM_GETTEXTLENGTH, 0, 0)
	b := make([]uint16, n+1)
	w.SendMessage(h, w.WM_GETTEXT, n+1, uintptr(unsafe.Pointer(&b[0])))
	return syscall.UTF16ToString(b)
}

// pos 按逻辑像素定位并调整子控件尺寸。
func pos(h w.HWND, x, y, l, d int32) {
	if h != 0 {
		w.MoveWindow(h, px(x), px(y), px(l), px(d), true)
	}
}

// pickFolder 打开现代单文件夹选择对话框。
func pickFolder(title string) string {
	dirs := pickFolders(title, false)
	if len(dirs) == 0 {
		return ""
	}
	return dirs[0]
}

// findProjectByDir 按目录查找是否已存在同名路径项目。
func findProjectByDir(dir string) *Project {
	target := filepath.Clean(dir)
	deck.mu.Lock()
	defer deck.mu.Unlock()
	for i := range deck.projects {
		if strings.EqualFold(filepath.Clean(deck.projects[i].Dir), target) {
			p := deck.projects[i]
			return &p
		}
	}
	return nil
}

// importFolders 自动识别并导入一个或多个项目目录，有命令时直接入列减少确认步骤。
func importFolders(dirs []string) {
	if len(dirs) == 0 {
		return
	}
	if len(dirs) == 1 {
		dir := filepath.Clean(dirs[0])
		if exist := findProjectByDir(dir); exist != nil {
			home()
			flashNotice("已在列表中：" + exist.Name)
			return
		}
		detected := deck.Detect(dir)
		if len(detected.Tasks) == 0 {
			settings(detected)
			return
		}
		if err := deck.SaveProject(detected); err != nil {
			warn(err)
			return
		}
		home()
		flashNotice(fmt.Sprintf("已添加 %s（识别 %d 个命令）", detected.Name, len(detected.Tasks)))
		return
	}

	added, skipped := 0, 0
	for _, raw := range dirs {
		dir := filepath.Clean(raw)
		if findProjectByDir(dir) != nil {
			skipped++
			continue
		}
		detected := deck.Detect(dir)
		if err := deck.SaveProject(detected); err != nil {
			warn(err)
			continue
		}
		added++
	}
	home()
	if added > 0 && skipped > 0 {
		flashNotice(fmt.Sprintf("已导入 %d 个项目，跳过 %d 个已存在目录", added, skipped))
	} else if added > 0 {
		flashNotice(fmt.Sprintf("已导入 %d 个项目", added))
	} else if skipped > 0 {
		flashNotice("所选目录均已在列表中")
	}
}

// page 切换子页面并销毁旧表单或日志分栏控件。
func page(s string) {
	if mode == "log" && s != "log" {
		destroyLogPanes()
	}
	for _, f := range fields {
		w.DestroyWindow(f)
	}
	fields = nil
	mode = s
	hoverKey = ""
	pressedKey = ""
	hideTooltip()
	closeFluentMenu()
	if s != "" {
		w.ShowWindow(search, w.SW_HIDE)
	}
	syncLogTimer()
	targets = nil
	draw()
}

// home 返回主项目列表并刷新运行状态。
func home() {
	quickAddMode = false
	page("")
	if len(deck.projects) > 0 {
		w.ShowWindow(search, w.SW_SHOW)
	}
	sample()
	draw()
}

// add 打开现代多选目录选择器并直接导入选中的项目目录。
func add() {
	dirs := pickFolders("选择项目文件夹（支持粘贴路径与 Ctrl 多选）", true)
	if len(dirs) > 0 {
		importFolders(dirs)
	}
}

// quickAddTask 从主列表直接为项目新增一条命令。
func quickAddTask(p Project) {
	draft = p
	draft.Tasks = append([]Task{}, p.Tasks...)
	quickAddMode = true
	current = Task{ID: id(), Service: true}
	page("command")
	fields = []w.HWND{edit("", false, false), editWithFont("", false, false, monoFont)}
	w.SetFocus(fields[0])
}

// settings 复制项目配置进入设置页以支持取消编辑。
func settings(p Project) {
	quickAddMode = false
	draft = p
	draft.Tasks = append([]Task{}, p.Tasks...)
	index = 0
	settingsPage()
}

// settingsPage 打开项目基础设置与命令列表页。
func settingsPage() {
	editCatalog = installedRuntimes()
	refreshRuntimePlan()
	quickAddMode = false
	page("settings")
	fields = []w.HWND{edit(draft.Name, false, false), editWithFont(draft.Dir, false, false, monoFont)}
}

// capture 收集项目名称与目录输入框当前内容。
func capture() {
	if len(fields) >= 2 {
		draft.Name = value(fields[0])
		draft.Dir = value(fields[1])
	}
}

// command 进入单条命令的编辑页面。
func command(t Task) {
	capture()
	current = t
	page("command")
	fields = []w.HWND{edit(t.Name, false, false), editWithFont(t.Command, false, false, monoFont)}
	w.SetFocus(fields[0])
}

// logs 打开日志页并自动恢复上次单栏或双栏布局。
func logs(p Project, t Task) {
	openLogView(p, t)
}

// filterLogText 按关键字不区分大小写过滤日志行并返回匹配数。
func filterLogText(clean, query string) (string, int) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return clean, 0
	}
	lines := strings.Split(clean, "\n")
	var matched []string
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line), q) {
			matched = append(matched, line)
		}
	}
	return strings.Join(matched, "\n"), len(matched)
}

// stripAnsi 过滤终端 ANSI 控制序列，避免原生文本框出现转义乱码。
func stripAnsi(s string) string {
	if !strings.ContainsRune(s, 0x1b) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; i++ {
		if s[i] == 0x1b {
			if i+1 < n && s[i+1] == '[' {
				i += 2
				for i < n && !((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
					i++
				}
				continue
			}
			if i+1 < n && s[i+1] == ']' {
				i += 2
				for i < n && s[i] != 0x07 && !(s[i] == 0x1b && i+1 < n && s[i+1] == '\\') {
					i++
				}
				if i+1 < n && s[i] == 0x1b && s[i+1] == '\\' {
					i++
				}
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// projectActiveCount 统计项目当前正在运行的任务数量。
func projectActiveCount(p Project) int {
	n := 0
	for _, t := range p.Tasks {
		if state[t.ID].PID > 0 {
			n++
		}
	}
	return n
}

// saveSettingsForm 校验并保存项目设置表单。
func saveSettingsForm() {
	capture()
	if !filepath.IsAbs(draft.Dir) {
		warn(fmt.Errorf("请选择绝对路径"))
		return
	}
	if e := deck.SaveProject(draft); e != nil {
		warn(e)
		return
	}
	name := draft.Name
	home()
	flashNotice("已保存项目：" + name)
}

// saveCommandForm 校验并保存单条命令表单。
func saveCommandForm() {
	if len(fields) < 2 {
		return
	}
	current.Name = strings.TrimSpace(value(fields[0]))
	current.Command = strings.TrimSpace(value(fields[1]))
	if current.Name == "" || current.Command == "" {
		warn(fmt.Errorf("请填写名称和命令"))
		return
	}
	replaced := false
	for i, t := range draft.Tasks {
		if t.ID == current.ID {
			draft.Tasks[i] = current
			replaced = true
			break
		}
	}
	if !replaced {
		draft.Tasks = append(draft.Tasks, current)
	}
	if quickAddMode {
		if e := deck.SaveProject(draft); e != nil {
			warn(e)
			return
		}
		name := current.Name
		home()
		flashNotice("已添加命令：" + name)
		return
	}
	settingsPage()
}

// saveEnvForm 保存环境变量并返回项目设置页。
func saveEnvForm() {
	if len(fields) > 0 {
		draft.Env = value(fields[0])
	}
	settingsPage()
}

// countEnvLines 统计有效环境变量条数。
func countEnvLines(env string) int {
	n := 0
	for _, l := range strings.Split(env, "\n") {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") && strings.Contains(t, "=") {
			n++
		}
	}
	return n
}

// isSavedProject 判断草稿项目是否已保存在配置中。
func isSavedProject(id string) bool {
	deck.mu.Lock()
	defer deck.mu.Unlock()
	for _, pr := range deck.projects {
		if pr.ID == id {
			return true
		}
	}
	return false
}

// drawFormField 绘制带标题与统一样式边框的输入框行。
func drawFormField(n int, x, y, totalW int32, title string, rightPad int32) {
	p := palette()
	drawText(x, y, 76, 30, title, p.textSecondary, font, w.DT_LEFT)
	ix := x + 80
	iw := totalW - 80 - rightPad
	bd := p.border
	if n < len(fields) && w.GetFocus() == fields[n] {
		bd = p.accent
	}
	roundBox(ix, y, iw, 30, 6, p.inputBg, bd)
	if n < len(fields) {
		pos(fields[n], ix+8, y+7, max(int32(40), iw-16), 17)
	}
}

// drawSingleLogView 绘制默认单栏日志视图（顶栏已展示跨项目标签，这里只留一行极简搜索与图标控制）。
func drawSingleLogView() {
	p := palette()
	pn := &logPanes[0]
	info := state[pn.task.ID]
	on := info.PID > 0
	failed := !on && info.Status == "failed"
	barY := int32(48)

	// 右侧纯图标控制组（清空、复制 | 启停/重启 | 暂停跟随 | 仅异常）
	rx := width - 14
	rx -= 26
	iconBtn("log:clear", rx, barY, 26, icoTrash, btnGhost, "清空日志", p.bgBase, func() { clearLogPane(0) })
	rx -= 4
	copyIcon, copyStyle, copyTip := icoCopy, btnGhost, "复制日志"
	if time.Now().Before(pn.copiedAt) {
		copyIcon, copyStyle, copyTip = icoCheck, btnEmerald, "已复制"
	}
	rx -= 26
	iconBtn("log:agent", rx-30, barY, 26, icoLog, btnGhost, "选中日志到 Agent 草稿 · Ctrl+L", p.bgBase, func() { logToDraft(0) })
	iconBtn("log:copy", rx, barY, 26, copyIcon, copyStyle, copyTip, p.bgBase, func() { copyLogPane(0) })
	rx -= 30
	rx -= 6
	fillRect(rx, barY+6, 1, 14, p.border)
	rx -= 7
	if on {
		rx -= 26
		iconBtn("log:stop", rx, barY, 26, icoStop, btnDanger, "停止任务", p.bgBase, func() {
			action(func() error { return deck.Stop(pn.task.ID) })
		})
		if pn.task.Service {
			rx -= 30
			iconBtn("log:rst", rx, barY, 26, icoRestart, btnSubtle, "重启任务", p.bgBase, func() {
				action(func() error { return deck.Restart(pn.project.ID, pn.task.ID) })
			})
		}
	} else {
		runTip := "启动服务"
		if !pn.task.Service {
			runTip = "执行脚本"
		}
		rx -= 26
		iconBtn("log:run", rx, barY, 26, icoPlay, btnEmerald, runTip, p.bgBase, func() {
			action(func() error { return deck.Run(pn.project.ID, pn.task.ID) })
		})
	}
	rx -= 4
	pauseStyle, pauseTip := btnGhost, "暂停自动滚动"
	if pn.paused {
		pauseStyle, pauseTip = btnAccent, "已暂停滚动，点击恢复跟随"
	}
	rx -= 26
	iconBtn("log:pause", rx, barY, 26, icoPause, pauseStyle, pauseTip, p.bgBase, func() {
		pn.paused = !pn.paused
		if !pn.paused && pn.ctrl != 0 {
			scrollLogToBottom(pn.ctrl, pn.isRich)
		}
		draw()
	})
	rx -= 6
	fillRect(rx, barY+6, 1, 14, p.border)
	rx -= 7

	// 仅异常芯片
	toggleErr := func() {
		pn.errorsOnly = !pn.errorsOnly
		pn.state = logRenderState{}
		updateLogPane(0, true)
		draw()
	}
	if pn.errorCount > 0 {
		errTxt := strconv.Itoa(pn.errorCount)
		errW := max(int32(38), measureText(errTxt, smallFont)+22)
		rx -= errW
		errKey := "log:erronly"
		hov := hoverKey == errKey
		bg, bd := p.bgSurface, p.border
		if pn.errorsOnly {
			bg, bd = p.roseSoft, p.rose
		} else if hov {
			bg = p.roseSoft
		}
		roundBox(rx, barY, errW, 26, 6, bg, bd)
		drawDot(rx+8, barY+10, 6, p.rose, false)
		drawText(rx+17, barY, errW-21, 26, errTxt, p.roseFg, smallFont, w.DT_LEFT)
		tip := fmt.Sprintf("仅看异常/警告 (%d 行)", pn.errorCount)
		if pn.errorsOnly {
			tip = "已开启仅看异常，点击显示全部"
		}
		addHitTip(errKey, tip, rx, barY, errW, 26, toggleErr)
	} else {
		rx -= 26
		errStyle := btnGhost
		if pn.errorsOnly {
			errStyle = btnDanger
		}
		iconBtn("log:erronly", rx, barY, 26, icoAlert, errStyle, "仅看异常/警告", p.bgBase, toggleErr)
	}

	// 左侧搜索框
	fw := min(int32(250), max(int32(120), rx-26))
	fFocused := pn.filterEdit != 0 && w.GetFocus() == pn.filterEdit
	fbd := p.border
	if fFocused {
		fbd = p.accent
	}
	roundBox(14, barY, fw, 26, 6, p.inputBg, fbd)
	drawSearchGlyph(23, barY+8, p.textMuted)
	if pn.filterEdit != 0 {
		fq := strings.TrimSpace(value(pn.filterEdit))
		if fq == "" && !fFocused {
			w.ShowWindow(pn.filterEdit, w.SW_HIDE)
			phW := fw - 32
			if fw >= 148 {
				phW -= 42
				roundBox(14+fw-44, barY+4, 36, 18, 4, p.bgElevated, noColor)
				drawText(14+fw-44, barY+4, 36, 18, "Ctrl+F", p.textMuted, smallFont, w.DT_CENTER)
			}
			drawText(39, barY, max(int32(30), phW), 26, "搜索日志…", p.textMuted, font, w.DT_LEFT)
			addHit("log:flt-box", 14, barY, fw, 26, func() {
				activePane = 0
				w.ShowWindow(pn.filterEdit, w.SW_SHOW)
				w.SetFocus(pn.filterEdit)
				draw()
			})
		} else {
			editW := fw - 32
			if fq != "" {
				editW -= 20
				pillBtn("log:clear-flt", 14+fw-22, barY+2, 18, 22, "×", btnGhost, func() {
					w.SendMessage(pn.filterEdit, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
					pn.state = logRenderState{}
					w.SetFocus(wnd)
					updateLogPane(0, true)
					draw()
				})
			}
			w.ShowWindow(pn.filterEdit, w.SW_SHOW)
			pos(pn.filterEdit, 39, barY+5, max(int32(40), editW), 16)
		}
	}

	// 中间空间充足时展示紧凑运行指标或端口直达
	mx := 14 + fw + 8
	if mx < rx-56 {
		if on {
			if len(info.Ports) > 0 {
				port := info.Ports[0]
				pl := ":" + strconv.Itoa(port) + " ↗"
				pw := measureText(pl, monoFont) + 14
				if mx+pw <= rx-8 {
					pillBtn("log:port", mx, barY+2, pw, 22, pl, btnSky, func() {
						w.ShellExecute(wnd, u("open"), u(fmt.Sprintf("http://localhost:%d", port)), nil, nil, 1)
					})
					mx += pw + 6
				}
			}
			st := fmt.Sprintf("%s · %.0f%% · %s", formatMem(info.Memory), info.CPU, formatDur(info.Seconds))
			sw := measureText(st, smallFont) + 6
			if mx+sw <= rx-8 {
				drawText(mx, barY, sw, 26, st, p.textMuted, smallFont, w.DT_LEFT)
			}
		} else if failed {
			st := "运行异常"
			sw := measureText(st, smallFont) + 16
			if mx+sw <= rx-8 {
				roundBox(mx, barY+3, sw, 20, 10, p.roseSoft, noColor)
				drawText(mx+4, barY+3, sw-8, 20, st, p.roseFg, smallFont, w.DT_CENTER)
			}
		}
	}

	// 深色等宽彩色日志容器
	termY := barY + 34
	termH := max(int32(100), height-termY-36)
	roundBox(14, termY, width-28, termH, 8, p.termBg, p.border)
	if pn.ctrl != 0 {
		pos(pn.ctrl, 18, termY+7, width-36, termH-14)
	}
}

// drawSplitLogView 绘制双栏对照日志视图与可拖动分隔条（默认上下分栏，可切左右分栏）。
func drawSplitLogView() {
	p := palette()
	const gap int32 = 8
	ax, ay := int32(14), int32(48)
	aw := max(int32(240), width-28)
	ah := max(int32(160), height-ay-36)
	splitAreaRect = w.RECT{Left: px(ax), Top: px(ay), Right: px(ax + aw), Bottom: px(ay + ah)}

	if !logSplitHoriz {
		topH := max(int32(72), min(ah-gap-72, int32(float64(ah-gap)*logSplitRatio)))
		botH := ah - gap - topH
		drawSplitLogPane(0, ax, ay, aw, topH)
		sy := ay + topH
		splitterRect = w.RECT{Left: px(ax), Top: px(sy), Right: px(ax + aw), Bottom: px(sy + gap)}
		barCol := p.border
		if draggingSplit || hoverKey == "log:splitter" {
			barCol = p.accent
		}
		roundBox(ax+(aw-40)/2, sy+2, 40, 3, 2, barCol, noColor)
		drawSplitLogPane(1, ax, sy+gap, aw, botH)
	} else {
		leftW := max(int32(180), min(aw-gap-180, int32(float64(aw-gap)*logSplitRatio)))
		rightW := aw - gap - leftW
		drawSplitLogPane(0, ax, ay, leftW, ah)
		sx := ax + leftW
		splitterRect = w.RECT{Left: px(sx), Top: px(ay), Right: px(sx + gap), Bottom: px(ay + ah)}
		barCol := p.border
		if draggingSplit || hoverKey == "log:splitter" {
			barCol = p.accent
		}
		roundBox(sx+2, ay+(ah-40)/2, 3, 40, 2, barCol, noColor)
		drawSplitLogPane(1, sx+gap, ay, rightW, ah)
	}
}

// drawSplitLogPane 绘制双栏中的单个独立日志面板（独立选任务、搜索、仅异常、暂停、启停与清空）。
func drawSplitLogPane(idx int, x, y, l, h int32) {
	p := palette()
	pn := &logPanes[idx]
	info := state[pn.task.ID]
	on := info.PID > 0
	failed := !on && info.Status == "failed"
	pfx := fmt.Sprintf("p%d:", idx)

	bd := p.border
	if activePane == idx {
		bd = p.accent
	}
	roundBox(x, y, l, h, 8, p.bgSurface, bd)

	// 28px 独立面板顶条
	const hdrH int32 = 28
	hy := y + 3
	rx := x + l - 6

	rx -= 22
	iconBtn(pfx+"clr", rx, hy, 22, icoTrash, btnGhost, "清空此栏日志", p.bgSurface, func() {
		activePane = idx
		clearLogPane(idx)
	})
	rx -= 2
	if on {
		rx -= 22
		iconBtn(pfx+"stop", rx, hy, 22, icoStop, btnDanger, "停止任务", p.bgSurface, func() {
			activePane = idx
			action(func() error { return deck.Stop(pn.task.ID) })
		})
		if pn.task.Service {
			rx -= 24
			iconBtn(pfx+"rst", rx, hy, 22, icoRestart, btnGhost, "重启任务", p.bgSurface, func() {
				activePane = idx
				action(func() error { return deck.Restart(pn.project.ID, pn.task.ID) })
			})
		}
	} else {
		runTip := "启动服务"
		if !pn.task.Service {
			runTip = "执行脚本"
		}
		rx -= 22
		iconBtn(pfx+"run", rx, hy, 22, icoPlay, btnEmerald, runTip, p.bgSurface, func() {
			activePane = idx
			action(func() error { return deck.Run(pn.project.ID, pn.task.ID) })
		})
	}
	rx -= 2
	pauseStyle, pauseTip := btnGhost, "暂停此栏滚动"
	if pn.paused {
		pauseStyle, pauseTip = btnAccent, "已暂停，点击恢复跟随"
	}
	rx -= 22
	iconBtn(pfx+"pause", rx, hy, 22, icoPause, pauseStyle, pauseTip, p.bgSurface, func() {
		activePane = idx
		pn.paused = !pn.paused
		if !pn.paused && pn.ctrl != 0 {
			scrollLogToBottom(pn.ctrl, pn.isRich)
		}
		draw()
	})
	rx -= 2

	// 此栏独立「仅异常」筛选
	toggleErr := func() {
		activePane = idx
		pn.errorsOnly = !pn.errorsOnly
		pn.state = logRenderState{}
		updateLogPane(idx, true)
		draw()
	}
	if pn.errorCount > 0 {
		et := strconv.Itoa(pn.errorCount)
		ew := max(int32(32), measureText(et, smallFont)+18)
		rx -= ew
		ek := pfx + "err"
		bg, ebd := p.bgElevated, noColor
		if pn.errorsOnly {
			bg, ebd = p.roseSoft, p.rose
		} else if hoverKey == ek {
			bg = p.roseSoft
		}
		roundBox(rx, hy, ew, 22, 5, bg, ebd)
		drawDot(rx+6, hy+8, 5, p.rose, false)
		drawText(rx+14, hy, ew-17, 22, et, p.roseFg, smallFont, w.DT_LEFT)
		addHitTip(ek, fmt.Sprintf("此栏仅看异常 (%d 行)", pn.errorCount), rx, hy, ew, 22, toggleErr)
	} else {
		rx -= 22
		es := btnGhost
		if pn.errorsOnly {
			es = btnDanger
		}
		iconBtn(pfx+"err", rx, hy, 22, icoAlert, es, "此栏仅看异常", p.bgSurface, toggleErr)
	}
	rx -= 2

	// 此栏独立搜索开关
	fq := ""
	if pn.filterEdit != 0 {
		fq = strings.TrimSpace(value(pn.filterEdit))
	}
	srchStyle := btnGhost
	if pn.searchOpen || fq != "" {
		srchStyle = btnAccent
	}
	rx -= 22
	iconBtn(pfx+"srch", rx, hy, 22, icoSearch, srchStyle, "搜索此栏日志 (Ctrl+F)", p.bgSurface, func() {
		activePane = idx
		if pn.searchOpen && fq == "" {
			pn.searchOpen = false
			if pn.filterEdit != 0 {
				w.ShowWindow(pn.filterEdit, w.SW_HIDE)
			}
			w.SetFocus(wnd)
		} else {
			pn.searchOpen = true
			if pn.filterEdit != 0 {
				w.ShowWindow(pn.filterEdit, w.SW_SHOW)
				w.SetFocus(pn.filterEdit)
			}
		}
		draw()
	})
	rx -= 6

	// 左侧任务下拉选择框（显式 1px 描边 + 底色 + Fluent 下拉箭头，一眼可辨可切换）
	name := pn.project.Name
	if len(pn.project.Tasks) > 1 && pn.task.Name != "" {
		name += " · " + pn.task.Name
	}
	if name == "" {
		name = "选择项目"
	}
	pickX := x + 6
	titleW := min(measureText(name, fontMed)+44, max(int32(84), rx-pickX-4))
	pickKey := pfx + "pick"
	pickHov := hoverKey == pickKey
	pickPressed := pressedKey == pickKey && pickHov
	pickBg := p.bgBase
	if darkMode {
		pickBg = p.bgElevated
	}
	pickBd := p.border
	chevFg := p.textSecondary
	if pickPressed {
		pickBg = p.bgActive
		pickBd = p.accent
		chevFg = p.textPrimary
	} else if pickHov {
		pickBg = p.bgHover
		pickBd = p.accentBorder
		chevFg = p.textPrimary
	}
	roundBox(pickX, hy, titleW, 22, 6, pickBg, pickBd)
	dy := int32(0)
	if pickPressed {
		dy = 1
	}
	dotC, hollow, glow := p.textMuted, true, false
	if failed || deck.HasLogError(pn.task.ID) {
		dotC, hollow, glow = p.rose, false, true
	} else if on {
		dotC, hollow, glow = p.emerald, false, true
	}
	drawStatusDot(pickX+8, hy+8+dy, 6, dotC, hollow, glow)
	drawText(pickX+20, hy+dy, max(int32(24), titleW-42), 22, name, p.textPrimary, fontMed, w.DT_LEFT)
	if fluentIconsOK && captionFont != 0 {
		drawFluentGlyph(pickX+titleW-19, hy+dy, 16, 22, "\uE70D", chevFg, captionFont)
	} else {
		drawText(pickX+titleW-17, hy+dy, 14, 22, "▾", chevFg, font, w.DT_CENTER)
	}
	addHitTip(pickKey, "切换此栏显示的项目或任务", pickX, hy, titleW, 22, func() {
		activePane = idx
		showTaskPickerMenu(idx)
	})
	pxEnd := pickX + titleW + 6
	if on && len(info.Ports) > 0 {
		port := info.Ports[0]
		pl := ":" + strconv.Itoa(port) + " ↗"
		pw := measureText(pl, monoFont) + 12
		if pxEnd+pw <= rx {
			pillBtn(pfx+"port", pxEnd, hy+1, pw, 20, pl, btnSky, func() {
				w.ShellExecute(wnd, u("open"), u(fmt.Sprintf("http://localhost:%d", port)), nil, nil, 1)
			})
		}
	}

	fillRect(x+1, y+hdrH, l-2, 1, p.border)
	contentY := y + hdrH + 1

	// 展开此栏独立搜索条
	showSearch := pn.searchOpen || fq != "" || (pn.filterEdit != 0 && w.GetFocus() == pn.filterEdit)
	if showSearch && pn.filterEdit != 0 {
		const sBarH int32 = 26
		fillRect(x+1, contentY, l-2, sBarH, p.inputBg)
		fillRect(x+1, contentY+sBarH, l-2, 1, p.border)
		drawSearchGlyph(x+10, contentY+8, p.textMuted)
		rightBound := x + l - 24
		pillBtn(pfx+"clrflt", x+l-22, contentY+2, 18, 22, "×", btnGhost, func() {
			activePane = idx
			w.SendMessage(pn.filterEdit, w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(""))))
			pn.searchOpen = false
			pn.state = logRenderState{}
			w.ShowWindow(pn.filterEdit, w.SW_HIDE)
			w.SetFocus(wnd)
			updateLogPane(idx, true)
			draw()
		})
		if fq != "" {
			cntLbl := fmt.Sprintf("%d/%d", pn.matchCount, pn.totalLines)
			cw := measureText(cntLbl, smallFont) + 8
			rightBound -= cw
			drawText(rightBound, contentY, cw, sBarH, cntLbl, p.accentFg, smallFont, w.DT_RIGHT)
		}
		w.ShowWindow(pn.filterEdit, w.SW_SHOW)
		pos(pn.filterEdit, x+26, contentY+5, max(int32(40), rightBound-(x+30)), 16)
		contentY += sBarH + 1
	} else if pn.filterEdit != 0 {
		w.ShowWindow(pn.filterEdit, w.SW_HIDE)
	}

	// 深色日志内容区（贴合底部圆角）
	termH := max(int32(28), y+h-1-contentY)
	roundBox(x+1, contentY, l-2, termH, 6, p.termBg, noColor)
	if termH > 8 {
		fillRect(x+1, contentY, l-2, 6, p.termBg)
	}
	if pn.ctrl != 0 {
		pos(pn.ctrl, x+5, contentY+4, max(int32(40), l-10), max(int32(20), termH-8))
	}
}

// form 绘制日志、项目设置、命令编辑和环境变量子页。
func form() {
	p := palette()
	switch mode {
	case "log":
		if !logSplit {
			drawSingleLogView()
		} else {
			drawSplitLogView()
		}

	case "settings":
		// 若项目存在运行中任务，先给出清晰提示与一键停止按钮
		cardW := width - 28
		topY := int32(52)
		activeN := projectActiveCount(draft)
		if activeN > 0 {
			roundBox(14, topY, cardW, 30, 6, p.roseSoft, noColor)
			drawText(24, topY, cardW-110, 30, fmt.Sprintf("%d 个任务运行中，可直接保存收藏", activeN), p.roseFg, smallFont, w.DT_LEFT)
			pillBtn("set:stopproj", width-92, topY+4, 72, 22, "停止任务", btnDanger, func() { group(draft, false) })
			topY += 38
		}
		// 基础信息卡片
		roundBox(14, topY, cardW, 96, 8, p.bgSurface, p.border)
		drawFormField(0, 26, topY+12, cardW-24, "项目名称", 162)
		pillBtn("set:runtime", width-182, topY+12, 156, 30, runtimeButtonLabel()+" ▾", btnSubtle, showRuntimeMenu)
		drawFormField(1, 26, topY+52, cardW-24, "项目目录", 62)
		pillBtn("set:pick", width-82, topY+52, 56, 30, "浏览", btnSubtle, func() {
			dir := pickFolder("选择项目目录")
			if dir != "" {
				w.SendMessage(fields[1], w.WM_SETTEXT, 0, uintptr(unsafe.Pointer(u(dir))))
				capture()
				refreshRuntimePlan()
				draw()
			}
		})

		// 命令操作栏
		barY := topY + 108
		pillBtn("set:addcmd", 14, barY, 84, 26, "＋ 添加命令", btnSuccess, func() { command(Task{ID: id(), Service: true}) })
		envLabel := "环境变量"
		if ec := countEnvLines(draft.Env); ec > 0 {
			envLabel = fmt.Sprintf("环境变量 (%d)", ec)
		}
		ew := approxTextWidth(envLabel) + 18
		pillBtn("set:env", 104, barY, ew, 26, envLabel, btnSubtle, func() {
			capture()
			page("env")
			fields = []w.HWND{editWithFont(draft.Env, true, false, monoFont)}
			w.SetFocus(fields[0])
		})
		pillBtn("set:detect", 104+ew+6, barY, 74, 26, "重新识别", btnGhost, func() {
			capture()
			draft.upgradeMavenStart()
			refreshRuntimePlan()
			detected := detectProject(draft.Dir, draft.Runtime.Manager)
			for _, t := range detected.Tasks {
				found := false
				for _, q := range draft.Tasks {
					if q.Command == t.Command {
						for k, s := range detected.Scripts {
							if s.ID == t.ID {
								s.ID = q.ID
								detected.Scripts[k] = s
							}
						}
						found = true
					}
				}
				if !found {
					draft.Tasks = append(draft.Tasks, t)
					if v, ok := detected.Favorites["task:"+t.ID]; ok && !v {
						draft.toggleFavorite(t)
					}
				}
			}
			if detected.Scripts != nil {
				draft.Scripts = detected.Scripts
			}
			draw()
		})

		// 命令列表卡片
		listY := barY + 36
		listH := max(int32(76), height-listY-80)
		roundBox(14, listY, cardW, listH, 8, p.bgSurface, p.border)
		perPage := max(1, int((listH-4)/36))
		index = min(index, max(0, len(draft.Tasks)-perPage))
		if index > 0 {
			pillBtn("set:prev", width-146, barY, 62, 26, "上一页", btnGhost, func() { index = max(0, index-perPage); draw() })
		}
		if index+perPage < len(draft.Tasks) {
			pillBtn("set:next", width-78, barY, 62, 26, "下一页", btnGhost, func() { index += perPage; draw() })
		}

		if len(draft.Tasks) == 0 {
			drawText(24, listY, cardW-20, listH, "暂无命令，点击上方「＋ 添加命令」或「重新识别」", p.textMuted, font, w.DT_CENTER)
		} else {
			for j, task := range draft.Tasks[index:] {
				if j >= perPage {
					break
				}
				t := task
				realIdx := index + j
				ry := listY + 2 + int32(j*36)
				if strings.HasSuffix(hoverKey, ":cmd"+strconv.Itoa(realIdx)) {
					fillRect(15, ry, cardW-2, 35, p.bgHover)
				}
				tagText, tagBg, tagFg := "构建", p.bgElevated, p.textSecondary
				if t.Service {
					tagText, tagBg, tagFg = "启动", p.emeraldSoft, p.emeraldFg
				} else if _, k := draft.favoriteKey(t); k != "" && !buildScript(k) {
					tagText = "脚本"
				}
				roundBox(24, ry+9, 36, 18, 4, tagBg, noColor)
				drawText(24, ry+9, 36, 18, tagText, tagFg, smallFont, w.DT_CENTER)
				drawText(68, ry, 130, 36, t.Name, p.textPrimary, fontMed, w.DT_LEFT)
				drawText(204, ry, max(int32(60), width-366), 36, t.Command, p.textMuted, monoFont, w.DT_LEFT)
				star, style := "☆", btnGhost
				if draft.favorite(t) {
					star, style = "★", btnAccent
				}
				pillBtn("fav:cmd"+strconv.Itoa(realIdx), width-152, ry+6, 28, 24, star, style, func() { draft.toggleFavorite(t); draw() })
				pillBtn("ed:cmd"+strconv.Itoa(realIdx), width-120, ry+6, 46, 24, "编辑", btnGhost, func() { command(t) })
				pillBtn("rm:cmd"+strconv.Itoa(realIdx), width-70, ry+6, 46, 24, "移除", btnDanger, func() {
					draft.Tasks = append(draft.Tasks[:realIdx], draft.Tasks[realIdx+1:]...)
					draw()
				})
				if j < perPage-1 && realIdx < len(draft.Tasks)-1 {
					fillRect(24, ry+35, cardW-20, 1, p.borderSubtle)
				}
			}
		}

		// 底部操作栏
		footY := height - 68
		if isSavedProject(draft.ID) {
			pillBtn("set:remove", 14, footY, 82, 30, "移除项目", btnDanger, func() {
				if w.MessageBox(wnd, u("仅移除 DevDeck 配置并保留本地源代码，确认移除？"), u("移除项目"), w.MB_YESNO) == w.IDYES {
					if e := deck.RemoveProject(draft.ID); e != nil {
						warn(e)
						return
					}
					home()
				}
			})
		}
		pillBtn("set:opener", 104, footY, min(int32(178), width-298), 30, "默认打开 · "+openerLabel(draft.Opener), btnSubtle, func() { openMenu(draft, true) })
		pillBtn("set:cancel", width-186, footY, 68, 30, "取消", btnGhost, home)
		pillBtn("set:save", width-112, footY, 98, 30, "保存项目", btnPrimary, saveSettingsForm)

	case "command":
		cardW := width - 28
		topY := int32(52)
		if quickAddMode {
			if activeN := projectActiveCount(draft); activeN > 0 {
				roundBox(14, topY, cardW, 30, 6, p.roseSoft, noColor)
				drawText(24, topY, cardW-110, 30, fmt.Sprintf("项目有 %d 个运行中任务，保存前需先停止", activeN), p.roseFg, smallFont, w.DT_LEFT)
				pillBtn("cmd:stopproj", width-92, topY+4, 72, 22, "停止任务", btnDanger, func() { group(draft, false) })
				topY += 38
			}
		}
		roundBox(14, topY, cardW, 174, 8, p.bgSurface, p.border)
		drawFormField(0, 26, topY+14, cardW-24, "任务名称", 0)
		drawFormField(1, 26, topY+56, cardW-24, "执行命令", 0)

		// 复选框区域
		cx, cy := int32(106), topY+102
		ckKey := "cmd:svc"
		if hoverKey == ckKey {
			roundBox(cx-4, cy-2, 236, 30, 6, p.bgHover, noColor)
		}
		if current.Service {
			roundBox(cx, cy+5, 16, 16, 4, p.emerald, noColor)
			drawText(cx, cy+4, 16, 17, "✓", rgb(255, 255, 255), smallFont, w.DT_CENTER)
		} else {
			roundBox(cx, cy+5, 16, 16, 4, p.inputBg, p.border)
		}
		drawText(cx+24, cy, 210, 26, "标记为常驻服务（随项目一键启动）", p.textPrimary, font, w.DT_LEFT)
		addHit(ckKey, cx-4, cy-2, 236, 30, func() {
			current.Service = !current.Service
			draw()
		})
		treeLabel := "□  启动器退出后继续托管子进程"
		if current.FollowTree {
			treeLabel = "☑  启动器退出后继续托管子进程"
		}
		drawText(cx, topY+134, cardW-120, 24, treeLabel, p.textPrimary, font, w.DT_LEFT)
		addHit("cmd:tree", cx, topY+134, cardW-120, 24, func() { current.FollowTree = !current.FollowTree; draw() })

		footY := height - 68
		cancelFn := settingsPage
		if quickAddMode {
			cancelFn = home
		}
		pillBtn("cmd:cancel", width-186, footY, 68, 30, "取消", btnGhost, cancelFn)
		pillBtn("cmd:ok", width-112, footY, 98, 30, "确定", btnPrimary, saveCommandForm)

	case "env":
		drawText(16, 52, width-32, 22, "每行一条 KEY=value 格式，运行该项目命令时自动注入进程环境", p.textMuted, smallFont, w.DT_LEFT)
		boxY := int32(80)
		boxH := max(int32(120), height-boxY-82)
		roundBox(14, boxY, width-28, boxH, 8, p.inputBg, p.border)
		if len(fields) > 0 {
			pos(fields[0], 22, boxY+6, width-44, boxH-12)
		}
		footY := height - 68
		pillBtn("env:cancel", width-186, footY, 68, 30, "取消", btnGhost, settingsPage)
		pillBtn("env:ok", width-112, footY, 98, 30, "确定", btnPrimary, saveEnvForm)
	}
}
