package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// 统一串行化工作树收尾和工作台的需求写入。
var planMu sync.Mutex

// 项目需求只引用会话编号，不复制消息或凭证。
type projectPlan struct {
	Version     int64
	Items       []planItem
	Preferences []string
}
type planItem struct {
	ID          string
	Text        string
	State       string
	Session     int
	Exploration int
	Priority    string      `json:",omitempty"`
	Solution    string      `json:",omitempty"`
	Checks      []planCheck `json:",omitempty"`
	Tasks       []planTask  `json:",omitempty"`
	Applied     bool        `json:",omitempty"`
}

type planCheck struct {
	Text string
	Done bool
}

// After 表示前置任务序号，0 表示独立任务。
type planTask struct {
	Text    string
	After   int
	Session int
	Applied bool
}

// planPath 与项目清单和会话库同目录，项目标识不直接参与路径拼接。
func planPath(file, project string) string {
	return filepath.Join(filepath.Dir(file), fmt.Sprintf("plan-%x.json", sha256.Sum256([]byte(project))))
}

// readPlan 区分空项目与已有数据损坏，避免读取失败后覆盖。
func readPlan(file, project string) (projectPlan, error) {
	var plan projectPlan
	raw, err := os.ReadFile(planPath(file, project))
	if errors.Is(err, os.ErrNotExist) {
		return plan, nil
	}
	if err != nil {
		return plan, fmt.Errorf("读取需求失败：%w", err)
	}
	if err = json.Unmarshal(raw, &plan); err != nil {
		return plan, fmt.Errorf("解析需求失败：%w", err)
	}
	plan.normalizeStates()
	return plan, plan.validate()
}

// 兼容旧版需求文件和仍在运行的旧窗口。
func (p projectPlan) normalizeStates() {
	for j := range p.Items {
		if p.Items[j].State == "待执行" {
			p.Items[j].State = "待处理"
		}
	}
}

// validate 限制长期上下文大小并拒绝重复、无效的任务标识。
func (p projectPlan) validate() error {
	seen := map[string]bool{}
	linked := map[int]bool{}
	for _, item := range p.Items {
		if item.ID == "" || len(item.ID) > 100 || seen[item.ID] || strings.TrimSpace(item.Text) == "" || utf8.RuneCountInString(item.Text) > 3600 || item.Session < 0 || item.Exploration < 0 || !slices.Contains([]string{"待处理", "稍后", "已完成", "已放弃", "已合并"}, item.State) {
			return fmt.Errorf("需求内容或状态无效")
		}
		seen[item.ID] = true
		if !slices.Contains([]string{"", "P0", "P1"}, item.Priority) || utf8.RuneCountInString(item.Solution) > 4000 || len(item.Checks) > 40 || len(item.Tasks) > 16 || (len(item.Tasks) > 0 && item.Session != 0) || item.Applied && item.Session <= 0 {
			return fmt.Errorf("优先级、方案长度或任务数量无效")
		}
		for _, check := range item.Checks {
			if strings.TrimSpace(check.Text) == "" || utf8.RuneCountInString(check.Text) > 500 {
				return fmt.Errorf("验收项应为 1 至 500 字")
			}
		}
		if item.Session > 0 {
			if linked[item.Session] {
				return fmt.Errorf("开发会话重复关联")
			}
			linked[item.Session] = true
		}
		for j, task := range item.Tasks {
			if task.Session > 0 {
				if linked[task.Session] {
					return fmt.Errorf("开发会话重复关联")
				}
				linked[task.Session] = true
			}
			if strings.TrimSpace(task.Text) == "" || utf8.RuneCountInString(task.Text) > 1000 || task.After < 0 || task.After > j || task.Session < 0 || task.Applied && task.Session == 0 {
				return fmt.Errorf("子任务内容、前置任务或关联会话无效")
			}
		}
	}
	if utf8.RuneCountInString(strings.Join(p.Preferences, "\n")) > 1200 {
		return fmt.Errorf("项目偏好合计不能超过 1200 字")
	}
	for _, v := range p.Preferences {
		if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("请每行填写一条偏好")
		}
	}
	return nil
}

// projectPlan 只读写已登记项目，版本不匹配时保留磁盘上的修改。
func (d *dashboard) projectPlan(r *http.Request) (any, error) {
	key := r.URL.Query().Get("project")
	var next projectPlan
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
			return nil, fmt.Errorf("读取需求内容失败：%w", err)
		}
		next.normalizeStates()
		if err := next.validate(); err != nil {
			return nil, err
		}
	}
	a := d.app
	a.mu.Lock()
	defer a.mu.Unlock()
	if key == "" || a.file == "" || !slices.ContainsFunc(a.projects, func(p Project) bool { return p.ID == key }) {
		return nil, fmt.Errorf("项目不存在")
	}
	planMu.Lock()
	defer planMu.Unlock()
	current, err := readPlan(a.file, key)
	if err != nil || r.Method == http.MethodGet {
		return current, err
	}
	if current.Version != next.Version {
		return nil, fmt.Errorf("需求已在其他窗口更新，请重新打开后再试")
	}
	return writePlan(a.file, key, next)
}

// writePlan 在持有 planMu 时更新版本并原子替换项目文件。
func writePlan(file, key string, next projectPlan) (projectPlan, error) {
	next.Version++
	raw, err := json.Marshal(next)
	if err != nil {
		return projectPlan{}, err
	}
	if err = atomicWrite(planPath(file, key), raw); err != nil {
		return projectPlan{}, fmt.Errorf("保存需求失败：%w", err)
	}
	return next, nil
}

// archiveAppliedPlan 只在成功应用后写回关联需求，不因归档失败重复应用代码。
func (store *chatStore) archiveAppliedPlan(s *chatSession) {
	if store.file == "" || !s.TreeApplied || s.ID <= 0 || s.Project == "" {
		return
	}
	planMu.Lock()
	defer planMu.Unlock()
	p, err := readPlan(store.file, s.Project)
	if err == nil {
		for i := range p.Items {
			item := &p.Items[i]
			matched := false
			if item.Session == s.ID {
				item.Applied = true
				matched = true
			}
			for j := range item.Tasks {
				if item.Tasks[j].Session == s.ID {
					item.Tasks[j].Applied = true
					matched = true
				}
			}
			if !matched {
				continue
			}
			// 保留未完成的人工验收。
			if (item.Applied || len(item.Tasks) > 0 && !slices.ContainsFunc(item.Tasks, func(t planTask) bool { return !t.Applied })) && !slices.ContainsFunc(item.Checks, func(c planCheck) bool { return !c.Done }) {
				item.State = "已合并"
			}
			_, err = writePlan(store.file, s.Project, p)
			break
		}
	}
	if err != nil {
		warn(fmt.Errorf("会话 %d 已应用，需求归档失败：%w", s.ID, err))
		s.TreeIssue = strings.TrimSpace(s.TreeIssue + " 需求归档失败，请检查项目数据。")
	}
}

// preferenceContext 仅加载用户保存的当前项目偏好，需求原文不进入其他会话。
func preferenceContext(file, project string) string {
	if file == "" || project == "" || project == standaloneChat {
		return ""
	}
	plan, err := readPlan(file, project)
	if err != nil {
		warn(err)
		return ""
	}
	if len(plan.Preferences) == 0 {
		return ""
	}
	return "[用户确认的项目偏好，当前要求优先]\n" + strings.Join(plan.Preferences, "\n") + "\n\n"
}
