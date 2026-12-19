package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var desktopDark atomic.Bool

type desktopRequest struct {
	WorktreeDir                                                   string
	Shell                                                         string
	Group                                                         string
	Slot                                                          uint8
	Op, Project, Task, Watch, Line, Console, Watch2, Text, Opener string
	LogSeq, LogSeq2                                               uint64
	ShellSeq                                                      uint64
	ForceLog                                                      bool
	SkipDeps                                                      bool
}

type desktopTask struct {
	DependsOn         []string
	HealthURL         string
	AutoRestart       bool
	MaxRestarts       int
	ReadyTimeoutSec   int
	Dir               string
	Command           string
	HasPrevLog        bool
	ErrorCount        int
	ID, Name          string
	Service, Favorite bool
	Info              Info
	HasLog, HasError  bool
}

type desktopProject struct {
	Group          string
	LastUsed       int64
	Dir            string
	Opener         string
	RuntimeSummary string
}

type desktopSnapshot struct {
	WorktreeDir     string `json:",omitempty"`
	Shells          []shellOption
	ShellSlots      []shellSlotMeta `json:",omitempty"`
	ShellKind       string
	Projects        map[string]desktopProject
	Health          string `json:",omitempty"`
	Slot            uint8
	Dark            bool
	Console, Output string
	ShellRunning    bool
	ShellSeq        uint64
	ShellTruncated  bool `json:",omitempty"`
	Tasks           map[string][]desktopTask
	Watch, Error    string
	Watch2          string
	Log, Log2       *string
	LogSeq, LogSeq2 uint64
	LogTruncated    bool `json:",omitempty"`
	LogTruncated2   bool `json:",omitempty"`
}

// matchesProjectGroup 统一比较项目分组，支持空分组与“未分组”别名。
func matchesProjectGroup(p Project, group string) bool {
	target := strings.TrimSpace(group)
	current := strings.TrimSpace(p.Group)
	if target == "" || target == "未分组" {
		return current == ""
	}
	return strings.EqualFold(current, target)
}

// schedulePersistProjects 防抖持久化最近使用时间等项目元数据，避免频繁写盘并与配置修改串行化。
func (a *App) schedulePersistProjects() {
	if a.file == "" {
		return
	}
	ex := appExtras(a)
	ex.mu.Lock()
	ex.touchGen++
	gen := ex.touchGen
	if ex.touchTimer != nil {
		ex.touchTimer.Stop()
	}
	ex.touchTimer = time.AfterFunc(1500*time.Millisecond, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		cur := lookupAppExtras(a)
		if cur == nil {
			return
		}
		cur.mu.Lock()
		if cur.touchGen != gen {
			cur.mu.Unlock()
			return
		}
		cur.touchTimer = nil
		cur.mu.Unlock()
		_ = persistProjects(a.file, a.projects)
	})
	ex.mu.Unlock()
}

// desktopAction 只允许操作指定项目已有的任务，命令和环境始终由本机配置提供。
func (a *App) desktopAction(q desktopRequest) error {
	return a.desktopActionContext(context.Background(), q)
}

// desktopActionContext 透传请求上下文执行桌面任务与批量操作，支持停止和取消及时打断就绪等待。
func (a *App) desktopActionContext(ctx context.Context, q desktopRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if q.Op == "theme" {
		return toggleTheme()
	}
	if q.Op == "sync" || q.Op == "health" {
		return nil
	}
	if q.Op == "favoriteService" || q.Op == "unfavoriteService" {
		return a.setServiceFavorite(q.Project, q.Task, q.Op == "favoriteService")
	}
	a.mu.Lock()
	if q.Op == "touchProject" {
		for i, p := range a.projects {
			if p.ID == q.Project {
				a.projects = slices.Clone(a.projects)
				a.projects[i].LastUsed = time.Now().UnixMilli()
				a.schedulePersistProjects()
				a.mu.Unlock()
				return nil
			}
		}
		a.mu.Unlock()
		return fmt.Errorf("项目不存在")
	}
	items := a.projects
	a.mu.Unlock()

	switch q.Op {
	case "startAll", "stopAll", "restartAll":
		return a.runBatchOp(ctx, items, q.Op, q.Project, "", false)
	case "startGroup", "stopGroup":
		op := "startAll"
		if q.Op == "stopGroup" {
			op = "stopAll"
		}
		return a.runBatchOp(ctx, items, op, "", q.Group, true)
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
			if key == "terminal" && q.WorktreeDir != "" {
				dir, err := registeredWorktree(p.Dir, q.WorktreeDir)
				if err != nil {
					return err
				}
				p.Dir = dir
			}
			if key != "" && key != "editor" {
				for _, o := range openers() {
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
				if !q.SkipDeps && t.Service && len(t.DependsOn) > 0 {
					return a.startTaskWithDeps(ctx, p, t)
				}
				mu := a.taskLock(t.ID)
				mu.Lock()
				err := a.Run(p.ID, t.ID)
				mu.Unlock()
				return err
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

// runBatchOp 按项目或分组范围批量启动、停止或重启受管服务；分组模式始终严格过滤匹配分组。
func (a *App) runBatchOp(ctx context.Context, items []Project, op, projectID, group string, byGroup bool) error {
	var errs []string
	for _, p := range items {
		if projectID != "" && projectID != p.ID {
			continue
		}
		if byGroup && !matchesProjectGroup(p, group) {
			continue
		}
		switch op {
		case "startAll":
			if err := a.startFavorites(ctx, p); err != nil {
				errs = append(errs, p.Name+" / "+err.Error())
			}
		case "stopAll":
			for _, t := range p.Tasks {
				if err := a.Stop(t.ID); err != nil {
					errs = append(errs, p.Name+" / "+t.Name+" · "+err.Error())
				}
			}
		case "restartAll":
			for _, t := range p.Tasks {
				a.mu.Lock()
				active := a.runs[t.ID] != nil && a.runs[t.ID].active()
				a.mu.Unlock()
				if !active {
					continue
				}
				if err := a.Restart(p.ID, t.ID); err != nil {
					errs = append(errs, p.Name+" / "+t.Name+" · "+err.Error())
				}
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

// setServiceFavorite 仅更新指定项目常驻服务的星标，落盘成功后再替换快照。
func (a *App) setServiceFavorite(project, task string, favorite bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, p := range a.projects {
		if p.ID != project || project == "" {
			continue
		}
		for _, t := range p.Tasks {
			if t.ID != task || task == "" || !t.Service {
				continue
			}
			if p.favorite(t) == favorite {
				return nil
			}
			p.toggleFavorite(t)
			items := slices.Clone(a.projects)
			items[i] = p
			if err := persistProjects(a.file, items); err != nil {
				return fmt.Errorf("保存常用服务「%s / %s」失败：%w", p.Name, t.Name, err)
			}
			a.projects = items
			a.cancelPersistProjects()
			return nil
		}
		break
	}
	return fmt.Errorf("未找到该项目的常驻服务，请刷新后重试")
}

// normalizeTaskPhase 在读取运行态快照时补全兼容缺省阶段。
func normalizeTaskPhase(info Info) string {
	if info.Phase != "" {
		return info.Phase
	}
	if info.PID > 0 {
		return "running"
	}
	if info.Status == "failed" {
		return "failed"
	}
	return "stopped"
}

// snapshot 汇总项目、服务状态、健康探活和两个独立版本的兼容日志快照。
func (a *App) snapshot(q desktopRequest) *desktopSnapshot {
	if q.ForceLog {
		q.LogSeq, q.LogSeq2 = 0, 0
	}
	state := a.State()
	runs := state["runs"].(map[string]Info)
	s := &desktopSnapshot{
		Projects:  map[string]desktopProject{},
		ShellKind: "cmd",
		Shells:    shellOptions(),
		Dark:      desktopDark.Load(),
		Tasks:     map[string][]desktopTask{},
	}
	for _, p := range state["projects"].([]Project) {
		s.Projects[p.ID] = desktopProject{
			Group:          p.Group,
			LastUsed:       p.LastUsed,
			Dir:            p.Dir,
			Opener:         p.Opener,
			RuntimeSummary: projectRuntimeSummary(p),
		}
		for _, t := range p.Tasks {
			info := runs[t.ID]
			info.LastErrorLine = a.LastErrorLine(t.ID)
			info.Phase = normalizeTaskPhase(info)

			// 首次发现常驻服务监听端口时，推进阶段为 running 并异步探活一次。
			if info.PID > 0 && len(info.Ports) > 0 {
				var probeRun *run
				phaseChanged := false
				a.mu.Lock()
				if r := a.runs[t.ID]; r != nil && r.active() {
					if r.Phase == "starting" || r.Phase == "" {
						r.Phase = "running"
						info.Phase = "running"
						phaseChanged = true
					}
					if t.Service && !r.healthProbed {
						r.healthProbed = true
						probeRun = r
					}
				}
				a.mu.Unlock()
				if phaseChanged {
					a.notifyDirty()
				}
				if probeRun != nil {
					a.triggerInitialHealthProbe(t, probeRun, slices.Clone(info.Ports))
				}
			}

			if q.Op == "health" && p.ID == q.Project && t.ID == q.Task {
				a.mu.Lock()
				targetRun := a.runs[t.ID]
				a.mu.Unlock()
				status := "unknown"
				detail := checkLocalService(info)
				if info.PID > 0 {
					status, detail = probeTaskHealth(context.Background(), t, info.Ports)
				}
				now := time.Now().UnixMilli()
				info.HealthStatus = status
				info.HealthDetail = detail
				info.HealthAt = now
				updated := false
				a.mu.Lock()
				if r := a.runs[t.ID]; r != nil && r == targetRun && r.active() {
					r.HealthStatus = status
					r.HealthDetail = detail
					r.HealthAt = now
					if status == "healthy" {
						r.Phase = "running"
						info.Phase = "running"
					}
					updated = true
				}
				a.mu.Unlock()
				if updated {
					a.notifyDirty()
				}
				s.Health = t.Name + " · " + detail
			}

			s.Tasks[p.ID] = append(s.Tasks[p.ID], desktopTask{
				ID:              t.ID,
				Name:            t.Name,
				Service:         t.Service,
				Favorite:        p.favorite(t),
				Dir:             t.Dir,
				Command:         redactExcerpt(t.Command),
				ReadyTimeoutSec: t.ReadyTimeoutSec,
				Info:            info,
				HasLog:          a.HasLog(t.ID),
				HasError:        a.HasLogError(t.ID),
				HasPrevLog:      a.HasPrevLog(t.ID),
				ErrorCount:      a.LogErrorCount(t.ID),
				DependsOn:       t.DependsOn,
				HealthURL:       t.HealthURL,
				AutoRestart:     t.AutoRestart,
				MaxRestarts:     t.MaxRestarts,
			})
			if t.ID == q.Watch {
				s.Watch = t.ID
				s.LogSeq, s.Log, s.LogTruncated = a.logSnapshot(t.ID, q.LogSeq, 128<<10)
			}
			if t.ID == q.Watch2 {
				s.Watch2 = t.ID
				s.LogSeq2, s.Log2, s.LogTruncated2 = a.logSnapshot(t.ID, q.LogSeq2, 128<<10)
			}
		}
	}
	return s
}

// checkLocalService 仅按需连接受管进程实际监听的首个本地端口，支持 IPv4 与 IPv6 回环。
func checkLocalService(info Info) string {
	if info.PID <= 0 {
		return "进程未运行"
	}
	if len(info.Ports) == 0 {
		return "进程运行中，尚未发现监听端口"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	conn, address, err := dialLoopback(ctx, "", strconv.Itoa(info.Ports[0]))
	if err != nil {
		return address + " TCP 连接失败"
	}
	_ = conn.Close()
	return address + " TCP 可连接"
}

// startOrderedTasks 按拓扑顺序依次拉起未启动任务，仅在瞬时启动阶段持任务锁，锁外等待上游就绪。
func (a *App) startOrderedTasks(ctx context.Context, p Project, order []Task) error {
	if ctx == nil {
		ctx = context.Background()
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	taskIDs := make([]string, 0, len(order))
	needed := make(map[string]bool, len(order))
	for _, t := range order {
		taskIDs = append(taskIDs, t.ID)
		for _, dep := range t.DependsOn {
			needed[dep] = true
		}
	}
	unregister := a.registerWaitCancel(taskIDs, cancel)
	defer unregister()

	for _, t := range order {
		if err := waitCtx.Err(); err != nil {
			return fmt.Errorf("%s 已取消启动", t.Name)
		}
		mu := a.taskLock(t.ID)
		mu.Lock()
		var runErr error
		if waitCtx.Err() != nil {
			runErr = fmt.Errorf("%s 已取消启动", t.Name)
		} else {
			a.mu.Lock()
			active := a.runs[t.ID] != nil && a.runs[t.ID].active()
			a.mu.Unlock()
			if !active {
				if err := a.Run(p.ID, t.ID); err != nil {
					runErr = fmt.Errorf("%s · %w", t.Name, err)
				}
			}
		}
		mu.Unlock()
		if runErr != nil {
			return runErr
		}
		if needed[t.ID] || t.HealthURL != "" {
			if err := a.waitReady(waitCtx, t); err != nil {
				return err
			}
		}
	}
	return nil
}

// startTaskWithDeps 单点启动带依赖的服务时自动拉起未启动的同项目上游依赖。
func (a *App) startTaskWithDeps(ctx context.Context, p Project, root Task) error {
	order, err := collectStartOrder(p, []Task{root}, true)
	if err != nil {
		return err
	}
	return a.startOrderedTasks(ctx, p, order)
}

// startFavorites 按拓扑顺序拉起全部常用服务及其必要的同项目上游依赖。
func (a *App) startFavorites(ctx context.Context, p Project) error {
	var roots []Task
	for _, t := range p.Tasks {
		if t.Service && p.favorite(t) {
			roots = append(roots, t)
		}
	}
	order, err := collectStartOrder(p, roots, true)
	if err != nil {
		return err
	}
	return a.startOrderedTasks(ctx, p, order)
}

// waitReady 按任务配置的超时时间探测上游依赖就绪，支持停止与请求取消秒级打断。
func (a *App) waitReady(parent context.Context, t Task) error {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, taskReadyTimeout(t))
	defer cancel()
	unregister := a.registerWaitCancel([]string{t.ID}, cancel)
	defer unregister()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
				return fmt.Errorf("%s 就绪超时", t.Name)
			}
			return fmt.Errorf("%s 已取消启动", t.Name)
		}
		a.mu.Lock()
		r := a.runs[t.ID]
		var doneCh <-chan struct{}
		if r != nil {
			doneCh = r.done
		}
		a.mu.Unlock()
		info := a.State()["runs"].(map[string]Info)[t.ID]
		if info.PID <= 0 {
			return fmt.Errorf("%s 已退出", t.Name)
		}
		if t.HealthURL == "" && len(info.Ports) > 0 {
			a.mu.Lock()
			if cur := a.runs[t.ID]; cur != nil && (r == nil || cur == r) && cur.active() {
				cur.Phase = "running"
			}
			a.mu.Unlock()
			a.notifyDirty()
			return nil
		}
		if t.HealthURL != "" {
			status, detail := probeTaskHealth(ctx, t, info.Ports)
			if status == "healthy" {
				now := time.Now().UnixMilli()
				a.mu.Lock()
				if cur := a.runs[t.ID]; cur != nil && (r == nil || cur == r) && cur.active() {
					cur.HealthStatus = status
					cur.HealthDetail = detail
					cur.HealthAt = now
					cur.Phase = "running"
					cur.healthProbed = true
				}
				a.mu.Unlock()
				a.notifyDirty()
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
				return fmt.Errorf("%s 就绪超时", t.Name)
			}
			return fmt.Errorf("%s 已取消启动", t.Name)
		case <-doneCh:
			return fmt.Errorf("%s 已退出", t.Name)
		case <-tick.C:
		}
	}
}
