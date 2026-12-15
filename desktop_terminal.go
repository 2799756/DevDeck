package main

import (
	"fmt"
	"os"
	"strings"
)

type projectShell struct {
	shellKind string
	app       *App
	dir       string
	input     chan string
}
type terminalSet map[string]*projectShell

// closeAll 在工作台进程退出时仅回收其创建的终端。
func (shells terminalSet) closeAll() {
	for id, s := range shells {
		_ = s.app.Stop(id)
	}
}

// command 只接受显式提交的单行输入，项目目录从受信任的配置中取得。
func (shells terminalSet) command(a *App, q desktopRequest) error {
	id := q.Project
	s := shells[id]
	if q.Op == "clearShell" {
		if s != nil {
			s.app.Clear(id)
		}
		return nil
	}
	if q.Op == "endShell" {
		if s != nil {
			if err := s.app.Stop(id); err != nil {
				return err
			}
			delete(shells, id)
		}
		return nil
	}
	if id == "" || q.Console != id || len(q.Line) > 8191 || strings.ContainsAny(q.Line, "\x00\r\n") {
		return fmt.Errorf("请输入单行命令")
	}
	a.mu.Lock()
	items := a.projects
	a.mu.Unlock()
	for _, p := range items {
		if p.ID != id {
			continue
		}
		if s != nil && s.dir != p.Dir {
			return fmt.Errorf("项目路径已更改，请重新打开终端")
		}
		if s != nil && s.running(id) && q.Shell != "" && q.Shell != s.shellKind {
			return fmt.Errorf("请先关闭当前终端")
		}
		if s == nil || !s.running(id) {
			var err error
			s, err = newProjectShell(p, q.Shell)
			if err != nil {
				return err
			}
			shells[id] = s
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

// newProjectShell 为项目建立独立的标准输入管道，避免等待命令时阻塞工作台。
func newProjectShell(p Project, kind string) (*projectShell, error) {
	if kind == "" {
		kind = "cmd"
	}
	env, err := childEnvironment(os.Environ(), p, projectRuntime(p, installedRuntimes()))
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
	err = app.startWithInput(p, Task{ID: p.ID, Name: "项目终端"}, env, reader, kind)
	r := app.runs[p.ID]
	app.mu.Unlock()
	if err != nil {
		writer.Close()
		return nil, err
	}
	s := &projectShell{kind, app, p.Dir, make(chan string, 4)}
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
	return s.app.runs[id].active()
}

// snapshot 回收已移除项目的终端，只传输正在查看的有限输出。
func (shells terminalSet) snapshot(a *App, id string, s *desktopSnapshot) {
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
	for key, term := range shells {
		if dirs[key] != term.dir {
			_ = term.app.Stop(key)
			delete(shells, key)
			continue
		}
		if key == id {
			s.ShellKind = term.shellKind
			s.ShellRunning = term.running(key)
			s.Output = term.app.Logs(key)
			if len(s.Output) > 65536 {
				s.Output = s.Output[len(s.Output)-65536:]
			}
		}
	}
}
