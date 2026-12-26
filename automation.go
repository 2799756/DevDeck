package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type automation struct {
	ID                          int64
	Project, Name, Prompt, Lead string
	Dir                         string
	Frequency, Clock            string
	Weekday                     int
	Paused, Write               bool
	Next, Last                  int64
	Session                     int
	Error                       string
}

type automationBook struct {
	Tasks   []automation
	file    string
	loadErr error
}
type automationCommand struct {
	Op    string
	Task  automation
	reply chan automationResult
}
type automationResult struct {
	tasks []automation
	err   error
}

func (d *dashboard) automations(r *http.Request) (any, error) {
	c := automationCommand{reply: make(chan automationResult, 1)}
	if r.Method == http.MethodPost {
		if err := decodeBody(r, &c); err != nil {
			return nil, err
		}
	}
	select {
	case d.window.commands <- chatCommand{automation: &c}:
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-d.window.done:
		return nil, errors.New("工作台已关闭")
	}
	select {
	case result := <-c.reply:
		return result.tasks, result.err
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-d.window.done:
		return nil, errors.New("工作台已关闭")
	}
}

func (a automation) validate() error {
	if a.Project == "" || a.Project == standaloneChat || strings.TrimSpace(a.Name) == "" || len(a.Name) > 400 || strings.TrimSpace(a.Prompt) == "" || len(a.Prompt) > 128*1024 {
		return errors.New("请检查项目、任务名称和提示词")
	}
	if !slices.Contains([]string{"Codex", "Claude Code", "Antigravity"}, a.Lead) {
		return errors.New("请选择可用的 Agent")
	}
	if _, err := time.Parse("15:04", a.Clock); err != nil || !slices.Contains([]string{"daily", "weekdays", "weekly", "hourly"}, a.Frequency) || a.Weekday < 0 || a.Weekday > 6 {
		return errors.New("请检查执行时间和重复周期")
	}
	return nil
}

// 使用本地日历计算下一个时刻，跨周末和夏令时保持当地钟点。
func (a automation) next(now time.Time) int64 {
	if a.Paused {
		return 0
	}
	clock, _ := time.Parse("15:04", a.Clock)
	if a.Frequency == "hourly" {
		next := now.Truncate(time.Minute).Add(time.Duration(clock.Minute()-now.Minute()) * time.Minute)
		if !next.After(now) {
			next = next.Add(time.Hour)
		}
		return next.UnixMilli()
	}
	// 每个日期都用原始钟点构造。夏令时跳过的时刻不提前执行，也不改变后续日期的钟点。
	for offset := 0; ; offset++ {
		next := time.Date(now.Year(), now.Month(), now.Day()+offset, clock.Hour(), clock.Minute(), 0, 0, now.Location())
		if !next.After(now) || next.Hour() != clock.Hour() || next.Minute() != clock.Minute() {
			continue
		}
		if a.Frequency == "weekly" && int(next.Weekday()) != a.Weekday || a.Frequency == "weekdays" && (next.Weekday() == time.Saturday || next.Weekday() == time.Sunday) {
			continue
		}
		return next.UnixMilli()
	}
}

func loadAutomations(history string, now time.Time) automationBook {
	var b automationBook
	if history == "" {
		return b
	}
	return readAutomationBook(filepath.Join(filepath.Dir(history), "automations.json"), now)
}

func readAutomationBook(file string, now time.Time) automationBook {
	b := automationBook{file: file}
	raw, err := os.ReadFile(b.file)
	if errors.Is(err, os.ErrNotExist) {
		return b
	}
	if err == nil {
		err = json.Unmarshal(raw, &b.Tasks)
	}
	seen := map[int64]bool{}
	if err == nil {
		for i, a := range b.Tasks {
			if a.ID <= 0 || seen[a.ID] || a.validate() != nil {
				err = errors.New("任务配置无效或编号重复")
				break
			}
			seen[a.ID] = true
			b.Tasks[i].Next = a.next(now)
		}
	}
	if err != nil {
		b.Tasks = nil
		b.loadErr = fmt.Errorf("读取自动化任务失败：%w", err)
	}
	return b
}

func (b *automationBook) save(tasks []automation) error {
	raw, err := json.Marshal(tasks)
	if err == nil {
		err = atomicWrite(b.file, raw)
	}
	if err != nil {
		return fmt.Errorf("保存自动化任务失败：%w", err)
	}
	b.Tasks = tasks
	return nil
}

func (b *automationBook) change(c *automationCommand, now time.Time, dirs map[string]string, run func(*automation) error) error {
	if c.Op == "" && b.loadErr != nil {
		*b = readAutomationBook(b.file, now)
	}
	if b.loadErr != nil {
		return b.loadErr
	}
	if c.Op == "" {
		return nil
	}
	tasks := slices.Clone(b.Tasks)
	a := c.Task
	i := slices.IndexFunc(tasks, func(t automation) bool { return t.ID == a.ID })
	if i < 0 && (c.Op != "save" || a.ID != 0) {
		return errors.New("任务已删除，请刷新列表")
	}
	switch c.Op {
	case "save":
		a.Name = strings.TrimSpace(a.Name)
		a.Prompt = strings.TrimSpace(a.Prompt)
		// 与新会话发送限制一致；旧文件里的长提示仍可打开、精简或删除。
		if len(a.Prompt) > maxChatPromptBytes {
			return fmt.Errorf("提示词超过 %d 字节，请精简后保存", maxChatPromptBytes)
		}
		if err := a.validate(); err != nil {
			return err
		}
		if dirs[a.Project] == "" {
			return errors.New("项目已移除")
		}
		a.Dir = filepath.Clean(dirs[a.Project])
		a.Session, a.Last, a.Error = 0, 0, ""
		if i < 0 {
			a.ID = now.UnixMilli()
			for _, t := range tasks {
				a.ID = max(a.ID, t.ID+1)
			}
			tasks = append(tasks, automation{})
			i = len(tasks) - 1
		} else {
			old := tasks[i]
			a.Paused = old.Paused
			if old.Project == a.Project {
				a.Session, a.Last, a.Error = old.Session, old.Last, old.Error
			}
		}
		a.Next = a.next(now)
		tasks[i] = a
	case "delete":
		tasks = slices.Delete(tasks, i, i+1)
	case "pause", "resume":
		tasks[i].Paused = c.Op == "pause"
		tasks[i].Next = tasks[i].next(now)
	case "run":
		if err := run(&tasks[i]); err != nil {
			return err
		}
		// 入队后即使持久化失败，也保留会话关联，阻止再次点击造成重复执行。
		b.Tasks = tasks
		if err := b.save(tasks); err != nil {
			return fmt.Errorf("任务已入队，%w", err)
		}
		return nil
	default:
		return errors.New("未知任务操作")
	}
	return b.save(tasks)
}

func (a *automation) enqueue(now time.Time, store *chatStore, p *workspacePacket, writable bool) error {
	if !writable {
		return errors.New("历史读取失败，已暂停执行")
	}
	if s := store.find(a.Session); s != nil && (s.interrupted() || store.jobs[s.ID] != nil) {
		return errors.New("上次任务仍在执行")
	}
	dir := p.State.dirs[a.Project]
	if dir != "" && !strings.EqualFold(filepath.Clean(dir), a.Dir) {
		return errors.New("项目目录已变更，请核对项目后重新保存任务")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return errors.New("项目已移除或目录不可用")
	}
	q := agentRequest{Project: a.Project, Lead: a.Lead, Prompt: a.Prompt, Write: a.Write}
	if q.Write {
		q.Permission = "auto"
	}
	defaults := currentSettings().Agent
	model, effort := defaults.DefaultModels[a.Lead], defaults.DefaultEfforts[a.Lead]
	if a.Lead == "Antigravity" {
		for _, account := range p.AgyAccounts {
			if account.ID == p.AgyCurrent && account.Model != "" {
				model, effort = account.Model, account.Effort
				break
			}
		}
	} else {
		for _, profile := range p.Configs {
			if !profile.Disabled && profile.Claude == (a.Lead == "Claude Code") {
				if profile.Model != "" {
					model, effort = profile.Model, profile.Effort
				}
				break
			}
		}
	}
	for _, project := range p.State.Projects {
		if project.ID == a.Project {
			if v := project.DefaultModels[a.Lead]; v != "" {
				model, effort = v, project.DefaultEfforts[a.Lead]
			}
			break
		}
	}
	switch a.Lead {
	case "Antigravity":
		id, err := p.resolveAgyAccount(nil, "", false)
		if err != nil {
			return err
		}
		q.agyProfile = id
		q.AgyModel, q.AgyEffort = p.AgyCatalog.selection(model, effort)
		store.setAgyLabels(p.AgyAccounts)
	case "Claude Code":
		q.ClaudeModel, q.ClaudeEffort = model, effort
	case "Codex":
		q.Model, q.Effort = model, effort
	}
	if err := p.checkAgentAccounts(q, nil); err != nil {
		return err
	}
	id := store.nextSubtaskID()
	if err := store.handle(chatCommand{Action: "send", ID: id, SendID: now.UnixMilli(), Request: q, KeepSelection: true}, p.State.dirs); err != nil {
		return err
	}
	a.Last, a.Session, a.Error = now.UnixMilli(), id, ""
	return nil
}

// 调度与用户操作都在会话循环内串行执行。休眠错过的分钟不补发。
func (b *automationBook) tick(now time.Time, run func(*automation) error) error {
	var tasks []automation
	for i, a := range b.Tasks {
		if a.Next == 0 || a.Next > now.UnixMilli() {
			continue
		}
		if tasks == nil {
			tasks = slices.Clone(b.Tasks)
		}
		if now.Sub(time.UnixMilli(a.Next)) < time.Minute {
			if err := run(&a); err != nil {
				a.Error = err.Error()
			}
		}
		a.Next = a.next(now)
		tasks[i] = a
	}
	if tasks == nil {
		return nil
	}
	b.Tasks = tasks
	return b.save(tasks)
}
