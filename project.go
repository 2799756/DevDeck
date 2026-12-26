package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

type Task struct {
	DependsOn       []string `json:"dependsOn,omitempty"`
	HealthURL       string   `json:"healthURL,omitempty"`
	AutoRestart     bool     `json:"autoRestart,omitempty"`
	MaxRestarts     int      `json:"maxRestarts,omitempty"`
	ReadyTimeoutSec int      `json:"readyTimeoutSec,omitempty"`
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Command         string   `json:"command"`
	Dir             string   `json:"dir,omitempty"`
	Env             string   `json:"env,omitempty"`
	FollowTree      bool     `json:"followTree,omitempty"`
	Service         bool     `json:"service"`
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
	mu     sync.Mutex
	extras atomic.Pointer[appLogExtras]

	stateRevision uint64
	projects      []Project
	runs          map[string]*run
	file          string
}

// Detect 识别项目中的构建和启动命令。
func (a *App) Detect(dir string) Project { return detectProject(dir, "") }

var (
	makeTargetLine = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)\s*:`)
	envKeyRe       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
)

// validEnvKey 校验环境变量键名合法性，拒绝控制字符、空白与注释前缀。
func validEnvKey(key string) bool {
	return envKeyRe.MatchString(key)
}

// detectProject 重新识别时沿用手动选择的包管理器。
func detectProject(dir, manager string) Project {
	p := Project{ID: id(), Name: filepath.Base(dir), Dir: dir, Tasks: []Task{}, Runtime: runtimePrefs{Manager: manager}}
	seenCmd := map[string]bool{}
	hasService := func() bool {
		for _, t := range p.Tasks {
			if t.Service {
				return true
			}
		}
		return false
	}
	add := func(n, c string, s bool) Task {
		key := strings.ToLower(strings.TrimSpace(c))
		if seenCmd[key] {
			return Task{}
		}
		seenCmd[key] = true
		t := Task{ID: id(), Name: n, Command: c, Service: s}
		p.Tasks = append(p.Tasks, t)
		return t
	}
	has := func(n string) bool { _, e := os.Stat(filepath.Join(dir, n)); return e == nil }
	if has("pom.xml") {
		m := "mvn"
		if has("mvnw.cmd") {
			m = "mvnw.cmd"
		}
		for i, start := range mavenStarts(dir, m) {
			seenCmd[strings.ToLower(strings.TrimSpace(start.Command))] = true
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
		for _, t := range p.Tasks {
			seenCmd[strings.ToLower(strings.TrimSpace(t.Command))] = true
		}
	}
	if has("go.mod") {
		if has("main.go") {
			add("启动 Go", "go run .", true)
		}
		add("Go 测试", "go test ./...", false)
	}
	if has("Cargo.toml") {
		cargoRaw, _ := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
		if has(filepath.Join("src", "main.rs")) || bytes.Contains(cargoRaw, []byte("[[bin]]")) {
			add("启动 Rust", "cargo run", true)
		}
		add("Rust 构建", "cargo build", false)
		add("Rust 测试", "cargo test", false)
	}
	if csproj, _ := filepath.Glob(filepath.Join(dir, "*.csproj")); len(csproj) > 0 {
		add("启动 .NET", "dotnet run", true)
		add(".NET 构建", "dotnet build", false)
		add(".NET 测试", "dotnet test", false)
	}
	detectPython(dir, has, add)
	for _, compose := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
		if has(compose) {
			hadSvc := hasService()
			if t := add("Docker Compose", "docker compose up", true); t.ID != "" && hadSvc {
				p.toggleFavorite(t)
			}
			break
		}
	}
	if has("Makefile") {
		detectMakefile(&p, dir, hasService, add)
	}
	return p
}

// detectPython 识别常见 Python Web 服务与 pytest 命令，避免误判普通脚本仓库。
func detectPython(dir string, has func(string) bool, add func(string, string, bool) Task) {
	if has("manage.py") {
		add("启动 Django", "python manage.py runserver", true)
	}
	if !has("pyproject.toml") {
		return
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "pyproject.toml"))
	lower := strings.ToLower(string(raw))
	hasPyService := has("manage.py")
	if !hasPyService && (strings.Contains(lower, "uvicorn") || strings.Contains(lower, "fastapi")) {
		if has(filepath.Join("app", "main.py")) {
			add("启动 FastAPI", "uvicorn app.main:app --reload", true)
			hasPyService = true
		} else if has("main.py") {
			add("启动 FastAPI", "uvicorn main:app --reload", true)
			hasPyService = true
		}
	}
	if !hasPyService {
		if has("app.py") {
			add("启动 Python", "python app.py", true)
		} else if has("main.py") {
			add("启动 Python", "python main.py", true)
		}
	}
	if has("pytest.ini") || has("tests") || strings.Contains(lower, "pytest") {
		add("Python 测试", "pytest", false)
	}
}

// detectMakefile 仅提取常用开发/构建目标，避免导入大量内部规则。
func detectMakefile(p *Project, dir string, hasService func() bool, add func(string, string, bool) Task) {
	raw, err := os.ReadFile(filepath.Join(dir, "Makefile"))
	if err != nil {
		return
	}
	known := map[string]struct {
		label   string
		service bool
	}{
		"dev":   {"Make dev", true},
		"run":   {"Make run", true},
		"start": {"Make start", true},
		"serve": {"Make serve", true},
		"build": {"Make build", false},
		"test":  {"Make test", false},
	}
	found := map[string]bool{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		m := makeTargetLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		target := m[1]
		if _, ok := known[target]; ok {
			found[target] = true
		}
	}
	for _, target := range []string{"dev", "run", "start", "serve", "build", "test"} {
		if !found[target] {
			continue
		}
		spec := known[target]
		hadSvc := hasService()
		if t := add(spec.label, "make "+target, spec.service); t.ID != "" && spec.service && hadSvc {
			p.toggleFavorite(t)
		}
	}
}

// validateEnvText 校验多行 KEY=value 环境变量格式，统一换行并拒绝空字符与非法键名。
func validateEnvText(raw string) error {
	if strings.ContainsRune(raw, 0) {
		return fmt.Errorf("变量格式为 KEY=value")
	}
	text := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for l := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			continue
		}
		k, _, ok := strings.Cut(trimmed, "=")
		if !ok || !validEnvKey(k) {
			return fmt.Errorf("变量格式为 KEY=value")
		}
	}
	return nil
}

// resolveTaskDir 校验并解析任务级工作目录，相对路径必须位于项目目录内。
func resolveTaskDir(projectDir, taskDir string) (string, error) {
	base := filepath.Clean(projectDir)
	taskDir = strings.TrimSpace(taskDir)
	if taskDir == "" {
		return base, nil
	}
	if strings.ContainsRune(taskDir, 0) {
		return "", fmt.Errorf("任务工作目录包含非法字符")
	}
	var target string
	if filepath.IsAbs(taskDir) {
		target = filepath.Clean(taskDir)
	} else {
		target = filepath.Clean(filepath.Join(base, taskDir))
		rel, err := filepath.Rel(base, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("相对任务目录不能超出项目根目录：%s", taskDir)
		}
	}
	st, err := os.Stat(target)
	if err != nil || !st.IsDir() {
		return "", fmt.Errorf("任务工作目录不存在：%s", taskDir)
	}
	return target, nil
}

// taskReadyTimeout 返回任务就绪等待超时时间，未配置时默认 30 秒。
func taskReadyTimeout(t Task) time.Duration {
	if t.ReadyTimeoutSec <= 0 {
		return 30 * time.Second
	}
	return time.Duration(min(300, max(3, t.ReadyTimeoutSec))) * time.Second
}

// SaveProject 验证并保存项目配置。
func (a *App) SaveProject(p Project) error {
	if strings.TrimSpace(p.Name) == "" || !filepath.IsAbs(p.Dir) {
		return fmt.Errorf("请输入名称和绝对路径")
	}
	if st, e := os.Stat(p.Dir); e != nil || !st.IsDir() {
		return fmt.Errorf("项目目录不存在")
	}
	if err := validateEnvText(p.Env); err != nil {
		return err
	}
	if p.ID == "" {
		p.ID = id()
	}
	nameByID := make(map[string]string, len(p.Tasks))
	nodes := make([]depNode, 0, len(p.Tasks))
	for _, t := range p.Tasks {
		if err := validateEnvText(t.Env); err != nil {
			return fmt.Errorf("任务「%s」%w", t.Name, err)
		}
		if _, err := resolveTaskDir(p.Dir, t.Dir); err != nil {
			return fmt.Errorf("任务「%s」：%w", t.Name, err)
		}
		if t.ReadyTimeoutSec != 0 && (t.ReadyTimeoutSec < 3 || t.ReadyTimeoutSec > 300) {
			return fmt.Errorf("任务「%s」的就绪等待时间须在 3 到 300 秒之间", t.Name)
		}
		if t.MaxRestarts != 0 && (t.MaxRestarts < 1 || t.MaxRestarts > 10) {
			return fmt.Errorf("任务「%s」的最大自动重启次数须在 1 到 10 次之间", t.Name)
		}
		if strings.TrimSpace(t.HealthURL) != "" {
			if _, err := validateLoopbackHealthURL(strings.TrimSpace(t.HealthURL)); err != nil {
				return fmt.Errorf("任务「%s」：%w", t.Name, err)
			}
		}
		nameByID[t.ID] = t.Name
		nodes = append(nodes, depNode{ID: t.ID, DependsOn: t.DependsOn})
	}
	if len(nodes) > 0 {
		if _, err := topoOrderNodes(nodes); err != nil {
			for id, name := range nameByID {
				if name != "" && strings.HasSuffix(err.Error(), " "+id) {
					return fmt.Errorf("检测到循环依赖，无法保存 %s", name)
				}
			}
			return err
		}
	}
	return a.change(p.ID, &p)
}

// RemoveProject 移除项目配置并保留源文件。
func (a *App) RemoveProject(k string) error { return a.change(k, nil) }

// taskExecChanged 判断变更是否会影响正在运行中任务的进程环境或执行命令。
func taskExecChanged(oldTask, newTask Task) bool {
	return oldTask.Command != newTask.Command ||
		strings.TrimSpace(oldTask.Dir) != strings.TrimSpace(newTask.Dir) ||
		oldTask.Env != newTask.Env ||
		oldTask.Service != newTask.Service ||
		oldTask.FollowTree != newTask.FollowTree
}

// 配置落盘后再撤销旧任务的重启，避免启动刚修改的命令，也不影响仅改名的任务。
func (a *App) reconcileRestartsLocked(old Project, next *Project) {
	for _, task := range old.Tasks {
		r := a.runs[task.ID]
		if r == nil || r.Phase != "restarting" {
			continue
		}
		if next != nil && old.Dir == next.Dir && old.Env == next.Env && old.Runtime == next.Runtime &&
			slices.ContainsFunc(next.Tasks, func(t Task) bool {
				return t.ID == task.ID && t.AutoRestart && r.RestartCount < restartLimit(t) && !taskExecChanged(task, t)
			}) {
			continue
		}
		r.cancelRestart()
	}
}

// change 校验任务归属、仅拦截受影响的运行中任务、原位更新项目并原子替换配置文件。
func (a *App) change(k string, p *Project) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := make([]Project, 0, len(a.projects)+1)
	seen := map[string]bool{}
	insertAt := -1
	for _, q := range a.projects {
		if q.ID == k {
			var blocked []string
			if p == nil {
				for _, t := range q.Tasks {
					if r := a.runs[t.ID]; r != nil && r.active() {
						blocked = append(blocked, t.Name)
					}
				}
				if len(blocked) > 0 {
					return fmt.Errorf("请先停止正在运行的任务：%s", strings.Join(blocked, "、"))
				}
			} else {
				nextByID := make(map[string]Task, len(p.Tasks))
				for _, t := range p.Tasks {
					nextByID[t.ID] = t
				}
				dirChanged := filepath.Clean(p.Dir) != filepath.Clean(q.Dir)
				envChanged := p.Env != q.Env
				runtimeChanged := p.Runtime != q.Runtime
				for _, oldTask := range q.Tasks {
					r := a.runs[oldTask.ID]
					if r == nil || !r.active() {
						continue
					}
					newTask, exists := nextByID[oldTask.ID]
					taskDirAffected := dirChanged && !filepath.IsAbs(strings.TrimSpace(oldTask.Dir))
					if !exists || taskDirAffected || envChanged || runtimeChanged || taskExecChanged(oldTask, newTask) {
						blocked = append(blocked, oldTask.Name)
					}
				}
				if len(blocked) > 0 {
					return fmt.Errorf("请先停止以下正在运行的任务再修改其目录、命令或运行环境：%s", strings.Join(blocked, "、"))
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
	if insertAt >= 0 {
		a.reconcileRestartsLocked(a.projects[insertAt], p)
	}
	a.projects = list
	a.cancelPersistProjects()
	invalidateProjectRuntimeSummaryCache()

	if a == deck {
		updateWorkbenchLocked("", false)
	}
	for key := range a.runs {
		if !seen[key] {
			delete(a.runs, key)
		}
	}
	a.pruneTaskExtrasLocked(seen)
	return nil
}

// ReorderProjects 按给定顺序持久化项目列表，未提及的项目按原顺序追加在后。
func (a *App) ReorderProjects(ids []string) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	byID := make(map[string]Project, len(a.projects))
	for _, p := range a.projects {
		byID[p.ID] = p
	}
	next := make([]Project, 0, len(a.projects))
	used := make(map[string]bool, len(a.projects))
	for _, pid := range ids {
		if used[pid] {
			continue
		}
		p, ok := byID[pid]
		if !ok {
			continue
		}
		used[pid] = true
		next = append(next, p)
	}
	for _, p := range a.projects {
		if !used[p.ID] {
			next = append(next, p)
		}
	}
	same := len(next) == len(a.projects)
	if same {
		for i := range next {
			if next[i].ID != a.projects[i].ID {
				same = false
				break
			}
		}
	}
	finalIDs := make([]string, len(next))
	for i, p := range next {
		finalIDs[i] = p.ID
	}
	if same {
		return finalIDs, nil
	}
	if err := persistProjects(a.file, next); err != nil {
		return nil, err
	}
	a.projects = next
	a.cancelPersistProjects()
	if a == deck {
		updateWorkbenchLocked("", false)
	}
	return finalIDs, nil
}

// PersistProjectsSnapshot 在持锁期间串行原子持久化最新项目快照，避免异步写盘覆盖配置。
func (a *App) PersistProjectsSnapshot() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := persistProjects(a.file, a.projects); err != nil {
		return err
	}
	a.cancelPersistProjects()
	return nil
}

// OpenDir 使用资源管理器置前打开项目目录。
func (a *App) OpenDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("路径无效")
	}
	return openDirInExplorer(filepath.Clean(dir))
}

// OpenTerminal 在项目目录中打开本地终端窗口，先移交前台焦点避免窗口被遮挡。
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
	allowShellForeground()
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
