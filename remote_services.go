package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

type remoteService struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Running bool   `json:"running"`
}

// 远程授权只在本次进程内有效。带密钥的标识绑定启动配置，不下发命令、环境变量及目录。
var remoteServiceKey = []byte(remoteToken())
var errRemoteService = errors.New("服务未获授权或配置已变化，请在电脑端重新选择")

func remoteServiceID(p Project, t Task, workDir string) string {
	mac := hmac.New(sha256.New, remoteServiceKey)
	if err := json.NewEncoder(mac).Encode([]any{p.ID, p.Dir, p.Runtime, p.Env, t, workDir}); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// 服务可以配置绝对路径，但远程入口只接受实际位于授权项目内的目录。
func remoteServiceDir(p Project, t Task) string {
	if !t.Service || t.ID == "" || strings.TrimSpace(t.Command) == "" || !filepath.IsAbs(p.Dir) {
		return ""
	}
	root, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		return ""
	}
	dir, err := resolveTaskDir(p.Dir, t.Dir)
	if err != nil {
		return ""
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	return dir
}

// nil 仅用于桌面勾选列表。手机传入空列表时不显示任何服务。
func (d *dashboard) remoteServices(project, dir string, allowed []string) ([]remoteService, error) {
	out := []remoteService{}
	if d.app == nil || project == "" || dir == "" {
		return nil, errRemoteService
	}
	p, err := d.findProject(project)
	if err != nil || p.Dir != dir {
		return nil, errRemoteService
	}
	if allowed != nil && len(allowed) == 0 {
		return out, nil
	}
	for _, t := range p.Tasks {
		workDir := remoteServiceDir(p, t)
		if workDir == "" {
			continue
		}
		id := remoteServiceID(p, t, workDir)
		if id == "" || allowed != nil && !slices.Contains(allowed, id) {
			continue
		}
		item := remoteService{ID: id, Name: truncateRunes(remoteText(t.Name), 80), Status: "已停止"}
		d.app.mu.Lock()
		r := d.app.runs[t.ID]
		if r != nil && r.projectID == p.ID && r.taskID == t.ID {
			item.Running = r.active() || r.Phase == "restarting"
			switch {
			case r.Phase == "restarting":
				item.Status = "重启中"
			case r.active() && r.stop:
				item.Status = "停止中"
			case r.active() && r.Phase == "starting" && r.ReadySeconds == 0:
				item.Status = "启动中"
			case r.active():
				item.Status = "运行中"
			case r.Status == "failed":
				item.Status = "失败"
			}
		}
		d.app.mu.Unlock()
		// 托盘模式下桌面不采样，手机主动查看时仍可识别已监听的服务。
		if item.Status == "启动中" && d.app.runHasListener(r) {
			item.Status = "运行中"
		}
		out = append(out, item)
	}
	return out, nil
}

// 配置校验和进程操作在同一把 App 锁内完成，防止授权后同 ID 的命令被替换。
func (a *App) verifyRemoteServiceLocked(project string, t Task, id, workDir string) error {
	for _, p := range a.projects {
		if p.ID != project {
			continue
		}
		for _, current := range p.Tasks {
			if current.ID == t.ID && remoteServiceID(p, current, workDir) == id {
				if r := a.runs[t.ID]; r != nil && (r.projectID != project || r.taskID != t.ID) {
					return errRemoteService
				}
				return nil
			}
		}
	}
	return errRemoteService
}

func (d *dashboard) remoteServiceAction(ctx context.Context, project, dir string, allowed []string, id, action string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.app == nil || project == "" || dir == "" || id == "" || !slices.Contains(allowed, id) {
		return errRemoteService
	}
	if action != "start" && action != "stop" && action != "restart" {
		return errors.New("不支持的服务操作")
	}
	p, err := d.findProject(project)
	if err != nil || p.Dir != dir {
		return errRemoteService
	}
	for _, t := range p.Tasks {
		workDir := remoteServiceDir(p, t)
		if workDir == "" || remoteServiceID(p, t, workDir) != id {
			continue
		}
		guard := d.app.taskLock(t.ID)
		if !guard.TryLock() {
			return errors.New("服务正在操作，请稍后刷新")
		}
		defer guard.Unlock()
		return d.app.applyRemoteService(ctx, p, t, id, workDir, action)
	}
	return errRemoteService
}

func (a *App) applyRemoteService(ctx context.Context, p Project, t Task, id, workDir, action string) error {
	var env []string
	if action != "stop" {
		var err error
		env, _, err = childEnvironment(p, t.Env)
		if err != nil {
			return errors.New("运行环境不可用，请在电脑端检查")
		}
	}
	// 不因启动一个已授权服务而隐式执行未授权的上游命令。
	validate := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.verifyRemoteServiceLocked(p.ID, t, id, workDir); err != nil {
			return err
		}
		if action != "stop" {
			for _, dep := range t.DependsOn {
				r := a.runs[dep]
				if r == nil || !r.active() || r.stop || r.projectID != p.ID || r.taskID != dep {
					return errors.New("请先在电脑端启动依赖服务")
				}
			}
		}
		return nil
	}
	a.mu.Lock()
	if err := validate(); err != nil {
		a.mu.Unlock()
		return err
	}
	r := a.runs[t.ID]
	if action != "start" {
		a.cancelTaskWaits(t.ID)
		if r != nil && r.active() {
			job := r.duplicateJobLocked()
			if job == 0 {
				a.mu.Unlock()
				return errors.New("无法确认服务进程，请刷新状态")
			}
			defer windows.CloseHandle(job)
			owners := make(map[uint32]bool)
			visitJobPIDs(job, func(pid uint32) { owners[pid] = true })
			if err := windows.TerminateJobObject(r.job, 1); err != nil {
				a.mu.Unlock()
				return errors.New("服务停止失败，请在电脑端检查")
			}
			r.cancelRestart()
			a.mu.Unlock()
			if err := waitRemoteServiceExit(ctx, r.done, job, owners); err != nil {
				return err
			}
		} else {
			changed := r != nil && r.cancelRestart()
			a.mu.Unlock()
			if changed {
				a.notifyDirty()
			}
		}
		if action == "stop" {
			return nil
		}
		a.mu.Lock()
		if err := validate(); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if current := a.runs[t.ID]; current != r || current != nil && (current.active() || current.Phase == "restarting") {
		a.mu.Unlock()
		return errors.New("服务已在运行或状态已变化，请刷新")
	}
	err := a.start(p, t, workDir, env)
	a.mu.Unlock()
	if err != nil {
		return errors.New("服务启动失败，请在电脑端检查")
	}
	a.notifyDirty()
	return nil
}

// 启动器退出时子进程仍可能占用端口。等到所属 Job 全部退出，才允许同端口重启。
func waitRemoteServiceExit(ctx context.Context, done <-chan struct{}, job windows.Handle, owners map[uint32]bool) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return errors.New("等待服务停止超时，请刷新状态")
	}
	for {
		info, err := accounting(job)
		if err != nil {
			return errors.New("无法确认服务进程是否退出，请刷新状态")
		}
		if info.Active == 0 && !visitListeningPorts(func(pid uint32, _ int) bool { return owners[pid] }) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("服务进程尚未全部退出，请刷新状态")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// 固定已验证的进程引用，避免取日志时相同任务 ID 已被其他项目复用。
func (d *dashboard) remoteServiceLog(project, dir string, allowed []string, id string) (string, error) {
	if d.app == nil || dir == "" || !slices.Contains(allowed, id) {
		return "", errRemoteService
	}
	p, err := d.findProject(project)
	if err != nil || p.Dir != dir {
		return "", errRemoteService
	}
	for _, task := range p.Tasks {
		wd := remoteServiceDir(p, task)
		if wd == "" || remoteServiceID(p, task, wd) != id {
			continue
		}
		d.app.mu.Lock()
		err := d.app.verifyRemoteServiceLocked(project, task, id, wd)
		run := d.app.runs[task.ID]
		d.app.mu.Unlock()
		if err != nil {
			return "", err
		}
		if run == nil {
			return "", nil
		}
		_, text, _ := run.logTailSnapshot(0, 32<<10)
		return remoteText(*text), nil
	}
	return "", errRemoteService
}
