package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

type Task struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Command string `json:"command"`
	Service bool   `json:"service"`
}
type Project struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Dir   string `json:"dir"`
	Env   string `json:"env"`
	Tasks []Task `json:"tasks"`
}
type App struct {
	mu       sync.Mutex
	ctx      context.Context
	projects []Project
	runs     map[string]*run
	file     string
	compact  bool
}

func id() string { b := make([]byte, 12); rand.Read(b); return fmt.Sprintf("%x", b) }
func (a *App) PickDir() (string, error) {
	return runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: "选择项目目录"})
}
func (a *App) Detect(dir string) Project {
	p := Project{id(), filepath.Base(dir), dir, "", []Task{}}
	add := func(n, c string, s bool) { p.Tasks = append(p.Tasks, Task{id(), n, c, s}) }
	has := func(n string) bool { _, e := os.Stat(filepath.Join(dir, n)); return e == nil }
	if has("pom.xml") {
		m := "mvn"
		if has("mvnw.cmd") {
			m = "mvnw.cmd"
		}
		add("启动后端", m+" spring-boot:run", true)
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
	b, _ := os.ReadFile(filepath.Join(dir, "package.json"))
	var pkg struct{ Scripts map[string]string }
	json.Unmarshal(b, &pkg)
	for _, k := range []string{"dev", "start", "serve"} {
		if pkg.Scripts[k] != "" {
			add("启动前端", "npm run "+k, true)
			break
		}
	}
	if pkg.Scripts["build"] != "" {
		add("构建前端", "npm run build", false)
	}
	return p
}
func (a *App) SaveProject(p Project) error {
	if strings.TrimSpace(p.Name) == "" || !filepath.IsAbs(p.Dir) {
		return fmt.Errorf("请输入名称和绝对路径")
	}
	if st, e := os.Stat(p.Dir); e != nil || !st.IsDir() {
		return fmt.Errorf("项目目录不存在")
	}
	for _, l := range strings.Split(p.Env, "\n") {
		if strings.TrimSpace(l) != "" && strings.Index(l, "=") < 1 {
			return fmt.Errorf("变量格式为 KEY=value")
		}
	}
	if p.ID == "" {
		p.ID = id()
	}
	return a.change(p.ID, &p)
}
func (a *App) RemoveProject(k string) error { return a.change(k, nil) }
func (a *App) change(k string, p *Project) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := []Project{}
	seen := map[string]bool{}
	for _, q := range a.projects {
		if q.ID == k {
			for _, t := range q.Tasks {
				if r := a.runs[t.ID]; r != nil && r.active() {
					return fmt.Errorf("请先停止该项目的任务")
				}
			}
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
		list = append(list, *p)
	}
	b, e := json.MarshalIndent(list, "", "  ")
	if e != nil {
		return e
	}
	if e = os.WriteFile(a.file+".tmp", b, 0600); e != nil {
		return e
	}
	if e = os.Rename(a.file+".tmp", a.file); e != nil {
		return e
	}
	a.projects = list
	for key := range a.runs {
		if !seen[key] {
			delete(a.runs, key)
		}
	}
	return nil
}
func (a *App) OpenDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("路径无效")
	}
	c := exec.Command("explorer.exe", filepath.Clean(dir))
	if e := c.Start(); e != nil {
		return e
	}
	go c.Wait()
	return nil
}
func (a *App) OpenPort(port int) {
	if port > 0 && port < 65536 {
		runtime.BrowserOpenURL(a.ctx, fmt.Sprintf("http://localhost:%d", port))
	}
}
