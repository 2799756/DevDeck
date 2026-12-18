package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// installationJSON 转换运行时路径及版本信息。
func installationJSON(i installation) object { return object{"home": i.home, "version": i.version} }

// runtimeDetails 复用实际启动时的版本选择逻辑。
func runtimeDetails(p Project) object {
	c := installedRuntimes()
	plan := projectRuntime(p, c)
	list := func(items []installation) []object {
		out := []object{}
		for _, i := range items {
			out = append(out, installationJSON(i))
		}
		return out
	}
	return object{"runtimes": object{"java": list(c.java), "node": list(c.node), "systemJava": installationJSON(c.systemJava), "systemNode": installationJSON(c.systemNode)},
		"plan": object{"javaProject": plan.javaProject, "nodeProject": plan.nodeProject, "java": installationJSON(plan.java), "node": installationJSON(plan.node), "javaSource": plan.javaSource, "nodeSource": plan.nodeSource, "javaSpec": plan.javaSpec, "nodeSpec": plan.nodeSpec}}
}

// projectJSON 补全设置表单需要的默认值和每项任务的有效偏好。
func projectJSON(p Project) object {
	tasks := []object{}
	for _, t := range p.Tasks {
		_, script := p.favoriteKey(t)
		tasks = append(tasks, object{"id": t.ID, "name": t.Name, "command": t.Command, "service": t.Service, "dependsOn": t.DependsOn, "healthURL": t.HealthURL, "autoRestart": t.AutoRestart, "maxRestarts": t.MaxRestarts, "followTree": t.FollowTree, "favorite": p.favorite(t), "isScript": script != ""})
	}
	if p.Scripts == nil {
		p.Scripts = map[string]Task{}
	}
	if p.Favorites == nil {
		p.Favorites = map[string]bool{}
	}
	return object{"group": p.Group, "lastUsed": p.LastUsed, "fixedContext": p.FixedContext, "defaultModels": p.DefaultModels, "defaultEfforts": p.DefaultEfforts, "id": p.ID, "name": p.Name, "dir": p.Dir, "env": p.Env, "opener": p.Opener, "runtime": object{"java": p.Runtime.Java, "node": p.Runtime.Node, "manager": p.Runtime.Manager}, "scripts": p.Scripts, "favorites": p.Favorites, "tasks": tasks}
}

// detail 返回单个项目的可编辑配置和运行状态。
func (d *dashboard) detail(p Project) object {
	v := runtimeDetails(p)
	v["rules"] = detectProjectRuleFiles(p.Dir)
	v["project"] = projectJSON(p)
	v["openers"], _ = availableOpeners()
	running := false
	d.app.mu.Lock()
	for _, t := range p.Tasks {
		if r := d.app.runs[t.ID]; r != nil && r.active() {
			running = true
			break
		}
	}
	d.app.mu.Unlock()
	v["hasRunning"] = running
	return v
}

// findProject 按项目编号读取已保存配置。
func (d *dashboard) findProject(key string) (Project, error) {
	d.app.mu.Lock()
	defer d.app.mu.Unlock()
	for _, p := range d.app.projects {
		if p.ID == key {
			return p, nil
		}
	}
	return Project{}, fmt.Errorf("项目不存在")
}

// validDir 拒绝相对路径和不存在的目录。
func validDir(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

// projectGET 读取项目或生成新目录草稿。
func (d *dashboard) projectGET(r *http.Request) (any, error) {
	key, ok := strings.CutPrefix(r.URL.Path, "/api/projects/")
	if !ok {
		return nil, fmt.Errorf("接口不存在")
	}
	if key == "new" {
		dir := r.URL.Query().Get("dir")
		if !validDir(dir) {
			return nil, fmt.Errorf("项目目录无效")
		}
		return d.detail(d.app.Detect(dir)), nil
	}
	key, rules := strings.CutSuffix(key, "/rules")
	p, err := d.findProject(key)
	if err != nil {
		return nil, err
	}
	if rules {
		return detectProjectRuleFiles(p.Dir), nil
	}
	return d.detail(p), nil
}

// importDirs 对目录去重并一次性保存可识别项目。
func (d *dashboard) importDirs(dirs []string) (any, error) {
	a := d.app
	a.mu.Lock()
	items := append([]Project(nil), a.projects...)
	a.mu.Unlock()
	seen := map[string]bool{}
	key := func(dir string) string {
		if real, e := filepath.EvalSymlinks(dir); e == nil {
			dir = real
		}
		return strings.ToLower(filepath.Clean(dir))
	}
	for _, p := range items {
		seen[key(p.Dir)] = true
	}
	added := []object{}
	for _, dir := range dirs {
		if !validDir(dir) {
			continue
		}
		k := key(dir)
		if seen[k] {
			continue
		}
		seen[k] = true
		p := a.Detect(filepath.Clean(dir))
		if len(p.Tasks) == 0 {
			if len(dirs) == 1 {
				return object{"added": added, "skipped": 0, "needSetup": true, "draft": d.detail(p)}, nil
			}
			continue
		}
		items = append(items, p)
		added = append(added, object{"id": p.ID, "name": p.Name})
	}
	if len(added) > 0 {
		a.mu.Lock()
		err := persistProjects(a.file, items)
		if err == nil {
			a.projects = items
		}
		a.mu.Unlock()
		if err != nil {
			return nil, err
		}
		d.refresh(true)
	}
	n := len(dirs) - len(added)
	return object{"added": added, "skipped": n, "needSetup": false, "message": fmt.Sprintf("已添加 %d 个项目，跳过 %d 个目录", len(added), n)}, nil
}

type projectForm struct {
	Project
	Tasks []struct {
		Task
		Favorite *bool
	} `json:"tasks"`
}

// saveForm 为新任务生成编号，按脚本名或任务编号保存常用偏好。
func (d *dashboard) saveForm(form projectForm) (any, error) {
	p := form.Project
	if p.ID == "" {
		p.ID = id()
	}
	if p.Favorites == nil {
		p.Favorites = map[string]bool{}
	}
	p.Tasks = []Task{}
	for _, t := range form.Tasks {
		if t.ID == "" {
			t.ID = id()
		}
		if t.HealthURL != "" {
			if _, err := validateLoopbackHealthURL(t.HealthURL); err != nil {
				return nil, err
			}
		}
		if t.Favorite != nil {
			k, _ := p.favoriteKey(t.Task)
			p.Favorites[k] = *t.Favorite
		}
		p.Tasks = append(p.Tasks, t.Task)
	}
	if err := d.app.SaveProject(p); err != nil {
		return nil, err
	}
	d.refresh(false)
	return object{"ok": true, "id": p.ID}, nil
}

// projectPOST 处理项目识别、运行时检查、保存及删除。
func (d *dashboard) projectPOST(r *http.Request) (any, error) {
	var q struct {
		Dir, Kind, Manager string
		Dirs               []string
		Runtime            runtimePrefs
		Project            projectForm
		StopFirst          bool
	}
	path := r.URL.Path
	if path == "/api/projects/sync-scripts" {
		changed, err := d.app.syncAndSaveScripts()
		if changed {
			d.refresh(true)
		}
		return object{"changed": changed}, err
	}
	if err := decodeBody(r, &q); err != nil {
		return nil, err
	}
	switch path {
	case "/api/projects/import":
		return d.importDirs(q.Dirs)
	case "/api/projects/save":
		return d.saveForm(q.Project)
	case "/api/projects/detect", "/api/projects/inspect-runtime":
		if !validDir(q.Dir) {
			return nil, fmt.Errorf("项目目录无效")
		}
		if path == "/api/projects/detect" {
			return projectJSON(detectProject(q.Dir, q.Manager)), nil
		}
		return runtimeDetails(Project{Dir: q.Dir, Runtime: q.Runtime}), nil
	case "/api/runtimes/validate":
		if q.Kind != "java" && q.Kind != "node" {
			return nil, fmt.Errorf("运行时类型无效")
		}
		if q.Kind == "java" && strings.EqualFold(filepath.Base(q.Dir), "bin") {
			q.Dir = filepath.Dir(filepath.Clean(q.Dir))
		}
		i := readInstallation(q.Dir, q.Kind == "java")
		if i.home == "" {
			return nil, fmt.Errorf("未找到有效的运行时")
		}
		return installationJSON(i), nil
	}
	raw, ok := strings.CutPrefix(path, "/api/projects/")
	key, del := strings.CutSuffix(raw, "/delete")
	if !ok || !del {
		return nil, fmt.Errorf("接口不存在")
	}
	p, err := d.findProject(key)
	if err != nil {
		return nil, err
	}
	if q.StopFirst {
		for _, t := range p.Tasks {
			if err = d.app.Stop(t.ID); err != nil {
				return nil, err
			}
		}
	}
	if err = d.app.RemoveProject(key); err != nil {
		return nil, err
	}
	d.refresh(false)
	return object{"ok": true}, nil
}
