package main

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

type Task struct {
	DependsOn   []string `json:"dependsOn,omitempty"`
	HealthURL   string   `json:"healthURL,omitempty"`
	AutoRestart bool     `json:"autoRestart,omitempty"`
	MaxRestarts int      `json:"maxRestarts,omitempty"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Command     string   `json:"command"`
	FollowTree  bool     `json:"followTree,omitempty"`
	Service     bool     `json:"service"`
}
type Project struct {
	Group          string            `json:"group,omitempty"`
	LastUsed       int64             `json:"lastUsed,omitempty"`
	FixedContext   string            `json:"fixedContext,omitempty"`
	DefaultModels  map[string]string `json:"defaultModels,omitempty"`
	DefaultEfforts map[string]string `json:"defaultEfforts,omitempty"`
	Runtime        runtimePrefs      `json:"runtime,omitzero"`
	Opener         string            `json:"opener,omitempty"`
	Favorites      map[string]bool   `json:"favorites,omitempty"`
	Scripts        map[string]Task   `json:"scripts,omitempty"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Dir            string            `json:"dir"`
	Env            string            `json:"env"`
	Tasks          []Task            `json:"tasks"`
}
type App struct {
	mu         sync.Mutex
	trayNotify func(int)
	projects   []Project
	runs       map[string]*run
	file       string
}

// Detect 识别项目中的构建和启动命令。
func (a *App) Detect(dir string) Project { return detectProject(dir, "") }

// detectProject 重新识别时沿用手动选择的包管理器。
func detectProject(dir, manager string) Project {
	p := Project{ID: id(), Name: filepath.Base(dir), Dir: dir, Tasks: []Task{}, Runtime: runtimePrefs{Manager: manager}}
	add := func(n, c string, s bool) { p.Tasks = append(p.Tasks, Task{ID: id(), Name: n, Command: c, Service: s}) }
	has := func(n string) bool { _, e := os.Stat(filepath.Join(dir, n)); return e == nil }
	if has("pom.xml") {
		m := "mvn"
		if has("mvnw.cmd") {
			m = "mvnw.cmd"
		}
		for i, start := range mavenStarts(dir, m) {
			p.Tasks = append(p.Tasks, start)
			if i > 0 {
				p.toggleFavorite(start)
			}
		}
		add("编译", m+" compile", false)
		add("打包", m+" package", false)
	}
	if has("build.gradle") || has("build.gradle.kts") {
		g := "gradle"
		if has("gradlew.bat") {
			g = "gradlew.bat"
		}
		add("启动", g+" bootRun", true)
		add("构建", g+" build", false)
	}
	if scripts, ok := readScripts(dir, manager); ok {
		mergeScripts(&p, scripts, nil)
	}
	if has("go.mod") && len(p.Tasks) == 0 {
		if has("main.go") {
			add("启动 Go", "go run .", true)
		}
		add("Go 测试", "go test ./...", false)
	}
	return p
}

// SaveProject 验证并保存项目配置。
func (a *App) SaveProject(p Project) error {
	if strings.TrimSpace(p.Name) == "" || !filepath.IsAbs(p.Dir) {
		return fmt.Errorf("请输入名称和绝对路径")
	}
	if st, e := os.Stat(p.Dir); e != nil || !st.IsDir() {
		return fmt.Errorf("项目目录不存在")
	}
	for _, l := range strings.Split(p.Env, "\n") {
		if strings.TrimSpace(l) != "" && (strings.Index(strings.TrimSpace(l), "=") < 1 || strings.ContainsRune(l, 0)) {
			return fmt.Errorf("变量格式为 KEY=value")
		}
	}
	if p.ID == "" {
		p.ID = id()
	}
	return a.change(p.ID, &p)
}

// RemoveProject 移除项目配置并保留源文件。
func (a *App) RemoveProject(k string) error { return a.change(k, nil) }

// change 校验任务归属、原位更新项目并原子替换配置文件。
func (a *App) change(k string, p *Project) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := make([]Project, 0, len(a.projects)+1)
	seen := map[string]bool{}
	insertAt := -1
	for _, q := range a.projects {
		if q.ID == k {
			for _, t := range q.Tasks {
				if r := a.runs[t.ID]; r != nil && r.active() && (p == nil || p.Dir != q.Dir || p.Name != q.Name || p.Env != q.Env || p.Runtime != q.Runtime || !reflect.DeepEqual(p.Tasks, q.Tasks) || !reflect.DeepEqual(p.Scripts, q.Scripts)) {
					return fmt.Errorf("请先停止该项目的任务")
				}
			}
			insertAt = len(list)
			continue
		}
		list = append(list, q)
		for _, t := range q.Tasks {
			seen[t.ID] = true
		}
	}
	if p != nil {
		for _, t := range p.Tasks {
			if seen[t.ID] || t.ID == "" || strings.TrimSpace(t.Command) == "" {
				return fmt.Errorf("请检查任务编号和命令")
			}
			seen[t.ID] = true
		}
		if insertAt >= 0 && insertAt <= len(list) {
			list = append(list, Project{})
			copy(list[insertAt+1:], list[insertAt:])
			list[insertAt] = *p
		} else {
			list = append(list, *p)
		}
	}
	if e := persistProjects(a.file, list); e != nil {
		return e
	}
	a.projects = list
	a.notifyTrayLocked()
	if a == deck {
		updateWorkbenchLocked("", false)
	}
	for key := range a.runs {
		if !seen[key] {
			delete(a.runs, key)
		}
	}
	return nil
}

// OpenDir 使用资源管理器打开项目目录。
func (a *App) OpenDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("路径无效")
	}
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		return fmt.Errorf("获取 Windows 目录失败：%w", err)
	}
	c := exec.Command(filepath.Join(root, "explorer.exe"), filepath.Clean(dir))
	if e := c.Start(); e != nil {
		return e
	}
	go c.Wait()
	return nil
}

// OpenTerminal 在项目目录中打开本地终端窗口。
func (a *App) OpenTerminal(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("路径无效")
	}
	clean := filepath.Clean(dir)
	var c *exec.Cmd
	if wt, err := exec.LookPath("wt.exe"); err == nil {
		c = exec.Command(wt, "-d", clean)
	} else {
		system, err := windows.GetSystemDirectory()
		if err != nil {
			return fmt.Errorf("获取系统目录失败：%w", err)
		}
		c = exec.Command(filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoExit")
		c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}
		c.Dir = clean
	}
	if e := c.Start(); e != nil {
		return e
	}
	go c.Wait()
	return nil
}

// favoriteKey 按脚本名保存偏好，重新识别或切换包管理器时沿用。
func (p Project) favoriteKey(t Task) (string, string) {
	for k, s := range p.Scripts {
		if s.ID == t.ID {
			return "script:" + k, k
		}
	}
	return "task:" + t.ID, ""
}

// favorite 默认显示启动、常用构建及手动命令，其他脚本由用户选择。
func (p Project) favorite(t Task) bool {
	key, k := p.favoriteKey(t)
	if v, ok := p.Favorites[key]; ok {
		return v
	}
	return k == "" || t.Service || k == "build" || (k == "build:prod" && p.Scripts["build"].ID == "")
}

// toggleFavorite 复制偏好后修改草稿，取消设置时不影响已保存项目。
func (p *Project) toggleFavorite(t Task) {
	key, _ := p.favoriteKey(t)
	prefs := maps.Clone(p.Favorites)
	if prefs == nil {
		prefs = make(map[string]bool)
	}
	prefs[key] = !p.favorite(t)
	p.Favorites = prefs
}
