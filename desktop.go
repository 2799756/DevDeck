package main

import (
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"
)

var desktopDark atomic.Bool

type desktopRequest struct {
	Slot                                                          uint8
	Op, Project, Task, Watch, Line, Console, Watch2, Text, Opener string
	LogSeq, LogSeq2                                               uint64
	ForceLog                                                      bool
}
type desktopTask struct {
	ID, Name          string
	Service, Favorite bool
	Info              Info
	HasLog, HasError  bool
}
type desktopSnapshot struct {
	Health          string `json:",omitempty"`
	Slot            uint8
	Dark            bool
	Console, Output string
	ShellRunning    bool
	Tasks           map[string][]desktopTask
	Watch, Error    string
	Watch2          string
	Log, Log2       *string
	LogSeq, LogSeq2 uint64
}

// desktopAction 只允许操作指定项目已有的任务，命令和环境始终由本机配置提供。
func (a *App) desktopAction(q desktopRequest) error {
	if q.Op == "theme" {
		return toggleTheme()
	}
	if q.Op == "sync" || q.Op == "health" {
		return nil
	}
	a.mu.Lock()
	items := a.projects
	a.mu.Unlock()
	if q.Op == "startAll" || q.Op == "stopAll" {
		var errs []string
		for _, p := range items {
			if q.Project != "" && q.Project != p.ID {
				continue
			}
			for _, t := range p.Tasks {
				a.mu.Lock()
				active := a.runs[t.ID] != nil && a.runs[t.ID].active()
				a.mu.Unlock()
				var err error
				if q.Op == "startAll" && t.Service && p.favorite(t) && !active {
					err = a.Run(p.ID, t.ID)
				}
				if q.Op == "stopAll" && active {
					err = a.Stop(t.ID)
				}
				if err != nil {
					errs = append(errs, p.Name+" / "+t.Name+" · "+err.Error())
					if q.Project != "" && q.Op == "startAll" {
						break
					}
				}
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("%s", strings.Join(errs, "\n"))
		}
		return nil
	}
	for _, p := range items {
		if p.ID != q.Project {
			continue
		}
		switch q.Op {
		case "folder", "terminal", "fork", "editor", "open":
			key := q.Op
			if key == "open" {
				key = q.Opener
			}
			if key != "" && key != "editor" {
				for _, o := range openers {
					if o.key == key {
						p.Opener = key
						return openWithTool(p)
					}
				}
				return fmt.Errorf("未找到指定工具")
			}
			return openWithTool(p)
		}
		for _, t := range p.Tasks {
			if t.ID != q.Task {
				continue
			}
			switch q.Op {
			case "start":
				return a.Run(p.ID, t.ID)
			case "stop":
				return a.Stop(t.ID)
			case "restart":
				return a.Restart(p.ID, t.ID)
			case "appendLog":
				if q.Text == "" {
					q.Text = "\n"
				}
				if !a.AppendLog(t.ID, q.Text) {
					return fmt.Errorf("日志会话不存在")
				}
				return nil
			case "clear":
				a.Clear(t.ID)
				return nil
			}
		}
	}
	return fmt.Errorf("项目或任务已变更，请重新选择")
}

// desktopCursor 避免重复传输未变动的日志，重启任务时重新读取。
type desktopCursor struct {
	task     string
	instance *run
	seq      uint64
}

// desktopState 仅返回任务摘要和当前可见日志，限制单次渲染的文本长度。
func (a *App) desktopState(watch string, c *desktopCursor) *desktopSnapshot {
	a.mu.Lock()
	r := a.runs[watch]
	a.mu.Unlock()
	q := desktopRequest{Watch: watch}
	if c.instance == r && c.task == watch {
		q.LogSeq = c.seq
	}
	s := a.snapshot(q)
	*c = desktopCursor{s.Watch, r, s.LogSeq}
	return s
}

// snapshot 按两个独立版本号读取客户端关注的日志。
func (a *App) snapshot(q desktopRequest) *desktopSnapshot {
	state := a.State()
	runs := state["runs"].(map[string]Info)
	s := &desktopSnapshot{Dark: desktopDark.Load(), Tasks: map[string][]desktopTask{}}
	for _, p := range state["projects"].([]Project) {
		for _, t := range p.Tasks {
			s.Tasks[p.ID] = append(s.Tasks[p.ID], desktopTask{t.ID, t.Name, t.Service, p.favorite(t), runs[t.ID], a.HasLog(t.ID), a.HasLogError(t.ID)})
			if q.Op == "health" && p.ID == q.Project && t.ID == q.Task {
				s.Health = t.Name + " · " + checkLocalService(runs[t.ID])
			}
			if t.ID == q.Watch {
				s.Watch = t.ID
				s.LogSeq, s.Log = a.logTail(t.ID, q.LogSeq, q.ForceLog)
			}
			if t.ID == q.Watch2 {
				s.Watch2 = t.ID
				s.LogSeq2, s.Log2 = a.logTail(t.ID, q.LogSeq2, q.ForceLog)
			}
		}
	}
	return s
}

// logTail 限制单栏输出大小，未变化时省略正文。
func (a *App) logTail(k string, prev uint64, force bool) (uint64, *string) {
	seq := a.LogSeq(k)
	if !force && prev != 0 && seq == prev {
		return seq, nil
	}
	log := a.Logs(k)
	if len(log) > 128<<10 {
		log = log[len(log)-(128<<10):]
		if i := strings.IndexByte(log, '\n'); i >= 0 && i < len(log)-1 {
			log = log[i+1:]
		}
	}
	return seq, &log
}

// checkLocalService 仅按需连接受管进程实际监听的首个本地端口，不发送业务数据。
func checkLocalService(info Info) string {
	if info.PID <= 0 {
		return "进程未运行"
	}
	if len(info.Ports) == 0 {
		return "进程运行中，尚未发现监听端口"
	}
	address := fmt.Sprintf("127.0.0.1:%d", info.Ports[0])
	conn, err := net.DialTimeout("tcp4", address, 400*time.Millisecond)
	if err != nil {
		return address + " TCP 连接失败"
	}
	conn.Close()
	return address + " TCP 可连接"
}
