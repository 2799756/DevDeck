package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// terminalKey 按项目和工作树隔离终端进程，保留本地项目原键。
func terminalKey(id, tree string) string {
	if tree == "" {
		return id
	}
	return id + "\x00" + strings.ToLower(filepath.Clean(tree))
}

// shellSlotMeta 描述单个项目终端槽位的活跃状态，供前端在刷新后同步槽位列表。
type shellSlotMeta struct {
	Slot        uint8  `json:"Slot"`
	Shell       string `json:"Shell"`
	Running     bool   `json:"Running"`
	LastCmd     string `json:"LastCmd,omitempty"`
	WorktreeDir string `json:"WorktreeDir,omitempty"`
}

type projectShell struct {
	root        string
	shellKind   string
	app         *App
	dir         string
	worktreeDir string
	lastCmd     string
	input       chan string
}
type terminalSet map[string]*projectShell

// closeAll 在工作台进程退出时仅回收其创建的终端。
func (shells terminalSet) closeAll() {
	for key, s := range shells {
		id, _, _ := strings.Cut(key, "\x00")
		_ = s.app.Stop(id)
		releaseAppExtras(s.app)
	}
}

// command 只接受显式提交的单行输入，项目目录从受信任的配置中取得。
func (shells terminalSet) command(a *App, q desktopRequest) error {
	id := q.Project
	if id == "" || strings.ContainsRune(id, 0) || (q.Console != "" && q.Console != id) {
		return fmt.Errorf("终端不属于当前项目")
	}
	key := terminalKey(id, q.WorktreeDir)
	s := shells[key]
	if q.Op == "clearShell" {
		if s != nil {
			s.app.Clear(id)
		}
		return nil
	}
	if q.Op == "endShell" || q.Op == "stopShell" {
		if s != nil {
			if err := s.app.Stop(id); err != nil {
				return err
			}
			// 结束进程后仍可查阅输出，关闭标签时再回收缓冲。
			if q.Op == "endShell" {
				releaseAppExtras(s.app)
				delete(shells, key)
			}
		}
		return nil
	}
	if q.Op != "input" || q.Console != id || len(q.Line) > 8191 || strings.ContainsAny(q.Line, "\x00\r\n") {
		return fmt.Errorf("请输入单行命令")
	}
	rawLine := strings.TrimSpace(q.Line)
	a.mu.Lock()
	items := a.projects
	a.mu.Unlock()
	for _, p := range items {
		if p.ID != id {
			continue
		}
		root := p.Dir
		if !validDir(root) {
			return fmt.Errorf("项目目录不可用")
		}
		if q.WorktreeDir != "" {
			tree, err := registeredWorktree(root, q.WorktreeDir)
			if err != nil {
				return err
			}
			p.Dir = tree
		}
		if s != nil && (s.root != root || s.dir != p.Dir) {
			return fmt.Errorf("项目路径已更改，请重新打开终端")
		}
		if s != nil && s.running(id) && q.Shell != "" && q.Shell != s.shellKind {
			return fmt.Errorf("请先关闭当前终端")
		}
		if q.Shell == "" && s != nil {
			q.Shell = s.shellKind
		}
		if q.Shell == "" || q.Shell == "cmd" {
			line, err := cmdInput(q.Line)
			if err != nil {
				return err
			}
			q.Line = line
		}
		if s == nil || !s.running(id) {
			old := s
			var err error
			s, err = newProjectShell(p, q.Shell, q.WorktreeDir)
			if err != nil {
				return err
			}
			s.root = root
			shells[key] = s
			if old != nil {
				releaseAppExtras(old.app)
			}
		}
		if rawLine != "" {
			s.lastCmd = compactTerminalCmd(redactExcerpt(rawLine))
		}
		select {
		case s.input <- q.Line:
			return nil
		default:
			return fmt.Errorf("终端正在处理之前的输入")
		}
	}
	return fmt.Errorf("项目已移除")
}

// compactTerminalCmd 截断脱敏后的终端命令摘要，避免标签元数据过长。
func compactTerminalCmd(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= 64 {
		return s
	}
	return string(runes[:64]) + "…"
}

// newProjectShell 为项目建立独立的标准输入管道，避免等待命令时阻塞工作台。
func newProjectShell(p Project, kind, worktreeDir string) (*projectShell, error) {
	if kind == "" {
		kind = "cmd"
	}
	env, _, err := childEnvironment(p)
	if err != nil {
		return nil, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	app := &App{runs: map[string]*run{}}
	app.mu.Lock()
	err = app.startWithInput(p, Task{ID: p.ID, Name: "项目终端"}, p.Dir, env, reader, kind)
	r := app.runs[p.ID]
	app.mu.Unlock()
	if err != nil {
		releaseAppExtras(app)
		writer.Close()
		return nil, err
	}
	s := &projectShell{
		root:        p.Dir,
		shellKind:   kind,
		app:         app,
		dir:         p.Dir,
		worktreeDir: worktreeDir,
		input:       make(chan string, 4),
	}
	go func() {
		defer writer.Close()
		ending := "\r\n"
		if kind == "gitbash" {
			ending = "\n"
		}
		for {
			select {
			case <-r.done:
				return
			case line := <-s.input:
				if _, e := writer.WriteString(line + ending); e != nil {
					return
				}
			}
		}
	}()
	return s, nil
}

// running 检查当前终端的进程树是否仍由应用托管。
func (s *projectShell) running(id string) bool {
	if s == nil {
		return false
	}
	s.app.mu.Lock()
	defer s.app.mu.Unlock()
	r := s.app.runs[id]
	return r != nil && r.active()
}

// slotMeta 返回指定项目与工作树在当前槽位集合中的摘要信息。
func (shells terminalSet) slotMeta(projectID, worktreeDir string, slot uint8) (shellSlotMeta, bool) {
	if projectID == "" || len(shells) == 0 {
		return shellSlotMeta{}, false
	}
	term := shells[terminalKey(projectID, worktreeDir)]
	if term == nil {
		return shellSlotMeta{}, false
	}
	return shellSlotMeta{
		Slot:        slot,
		Shell:       term.shellKind,
		Running:     term.running(projectID),
		LastCmd:     term.lastCmd,
		WorktreeDir: term.worktreeDir,
	}, true
}

// snapshot 回收已移除项目的终端，复用客户端传入的版本以跳过未变化的输出。
func (shells terminalSet) snapshot(a *App, id string, s *desktopSnapshot) {
	prev := s.ShellSeq
	s.ShellSeq, s.ShellRunning, s.ShellTruncated, s.Output = 0, false, false, ""
	s.Console = id
	s.ShellKind = "cmd"
	if len(shells) == 0 {
		return
	}
	a.mu.Lock()
	dirs := map[string]string{}
	for _, p := range a.projects {
		dirs[p.ID] = p.Dir
	}
	a.mu.Unlock()
	target := terminalKey(id, s.WorktreeDir)
	for key, term := range shells {
		project, _, linked := strings.Cut(key, "\x00")
		root := term.dir
		if linked {
			root = term.root
		}
		if dirs[project] != root || (linked && !validDir(term.dir)) {
			_ = term.app.Stop(project)
			releaseAppExtras(term.app)
			delete(shells, key)
			continue
		}
		if key == target {
			s.ShellKind = term.shellKind
			s.ShellRunning = term.running(project)
			var text *string
			s.ShellSeq, text, s.ShellTruncated = term.app.logSnapshot(project, prev, 64<<10)
			if text != nil {
				s.Output = *text
			}
		}
	}
}
