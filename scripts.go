package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

// 仅允许能作为 cmd 单个参数传递的脚本名，避免执行拼接的命令。
var safeScript = regexp.MustCompile(`^[\p{L}0-9_@./][\p{L}0-9_@./:+-]*$`)

// readScripts 按包管理器和脚本名生成可执行命令，文件写入中保留旧列表。
func readScripts(dir, manager string) (map[string]Task, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	var pkg struct {
		Scripts        map[string]string
		PackageManager string
	}
	if err != nil || json.Unmarshal(b, &pkg) != nil {
		return nil, false
	}
	pm, _, _ := strings.Cut(pkg.PackageManager, "@")
	if manager == "npm" || manager == "pnpm" || manager == "yarn" {
		pm = manager
	}
	if pm != "npm" && pm != "pnpm" && pm != "yarn" {
		pm = "npm"
		if _, err := os.Stat(filepath.Join(dir, "pnpm-lock.yaml")); err == nil {
			pm = "pnpm"
		} else if _, err := os.Stat(filepath.Join(dir, "yarn.lock")); err == nil {
			pm = "yarn"
		}
	}
	prefix := pm + " run "
	primary := ""
	for _, k := range []string{"dev", "start", "serve"} {
		if strings.TrimSpace(pkg.Scripts[k]) != "" {
			primary = k
			break
		}
	}
	out := map[string]Task{}
	for k, v := range pkg.Scripts {
		if strings.TrimSpace(v) == "" || !safeScript.MatchString(k) {
			continue
		}
		label := k
		switch k {
		case primary:
			label = "启动前端"
		case "build":
			label = "构建前端"
		case "build:prod":
			label = "编译（生产环境）"
		case "build:stage":
			label = "编译（预发布环境）"
		}
		out[k] = Task{Name: label, Command: prefix + k, Service: k == primary}
	}
	return out, true
}

// buildScript 区分编译命令和其他可选脚本。
func buildScript(k string) bool { return k == "build" || strings.HasPrefix(k, "build:") }

// mergeScripts 用上次识别的快照区分自动命令、手动修改和用户删除。
func mergeScripts(p *Project, next map[string]Task, runs map[string]*run) {
	byID := map[string]string{}
	for k, t := range p.Scripts {
		byID[t.ID] = k
	}
	tasks := make([]Task, 0, len(p.Tasks)+len(next))
	used := map[string]bool{}
	for _, t := range p.Tasks {
		if k, auto := byID[t.ID]; auto {
			old := p.Scripts[k]
			n, exists := next[k]
			if r := runs[t.ID]; r != nil && r.active() {
				next[k] = old
			} else if reflect.DeepEqual(t, old) {
				if !exists {
					// 已停止且未被手动保留的脚本随列表移除，释放对应日志。
					delete(runs, t.ID)
					continue
				}
				n.ID = t.ID
				t = n
			}
			if exists || next[k].ID != "" {
				n = next[k]
				n.ID = t.ID
				next[k] = n
			}
		}
		tasks = append(tasks, t)
		used[t.Command] = true
	}
	keys := make([]string, 0, len(next))
	for k, n := range next {
		if n.ID != "" {
			continue
		}
		if old, ok := p.Scripts[k]; ok {
			n.ID = old.ID
			next[k] = n
			continue
		}
		if used[n.Command] {
			for _, t := range tasks {
				if t.Command == n.Command {
					n.ID = t.ID
					break
				}
			}
			next[k] = n
			continue
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if next[a].Service != next[b].Service {
			return next[a].Service
		}
		if buildScript(a) != buildScript(b) {
			return buildScript(a)
		}
		return a < b
	})
	for _, k := range keys {
		n := next[k]
		n.ID = id()
		next[k] = n
		tasks = append(tasks, n)
	}
	p.Tasks = tasks
	p.Scripts = next
}

// syncScripts 返回本次是否成功合并配置。
func (a *App) syncScripts() bool { changed, _ := a.syncAndSaveScripts(); return changed }

// syncAndSaveScripts 锁外读取各项目，批量落盘成功后再替换任务列表和日志索引。
func (a *App) syncAndSaveScripts() (bool, error) {
	a.mu.Lock()
	items := append([]Project(nil), a.projects...)
	a.mu.Unlock()
	updates := make([]map[string]Task, len(items))
	for i, p := range items {
		updates[i], _ = readScripts(p.Dir, p.Runtime.Manager)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var list []Project
	var runs map[string]*run
	for idx, item := range items {
		next := updates[idx]
		if next == nil {
			continue
		}
		for i, p := range a.projects {
			if p.ID != item.ID || p.Dir != item.Dir || p.Runtime.Manager != item.Runtime.Manager {
				continue
			}
			if maps.EqualFunc(p.Scripts, next, func(old, fresh Task) bool { old.ID = ""; return reflect.DeepEqual(old, fresh) }) {
				break
			}
			if list == nil {
				list = append([]Project(nil), a.projects...)
				runs = maps.Clone(a.runs)
			}
			mergeScripts(&p, next, runs)
			list[i] = p
			break
		}
	}
	if list == nil {
		return false, nil
	}
	if err := persistProjects(a.file, list); err != nil {
		return false, err
	}
	a.projects, a.runs = list, runs
	return true, nil
}
