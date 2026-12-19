package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

var (
	envSecretKeyRe  = regexp.MustCompile(`(?i)key|token|secret|pass|pwd|auth|cookie|credential`)
	allowedEnvFiles = []string{".env", ".env.local", ".env.development", ".env.development.local", ".env.example"}
)

// installationJSON 转换运行时路径及版本信息。
func installationJSON(i installation) object { return object{"home": i.home, "version": i.version} }

// runtimeDetails 复用实际启动时的版本选择逻辑并刷新本机运行时缓存。
func runtimeDetails(p Project) object {
	c := installedRuntimes()
	runtimeCacheMu.Lock()
	runtimeCached = c
	runtimeCacheAt = time.Now()
	runtimeCacheMu.Unlock()
	invalidateProjectRuntimeSummaryCache()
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
		tasks = append(tasks, object{
			"id":              t.ID,
			"name":            t.Name,
			"command":         t.Command,
			"dir":             t.Dir,
			"env":             t.Env,
			"service":         t.Service,
			"dependsOn":       t.DependsOn,
			"healthURL":       t.HealthURL,
			"autoRestart":     t.AutoRestart,
			"maxRestarts":     t.MaxRestarts,
			"readyTimeoutSec": t.ReadyTimeoutSec,
			"followTree":      t.FollowTree,
			"favorite":        p.favorite(t),
			"isScript":        script != "",
		})
	}
	if p.Scripts == nil {
		p.Scripts = map[string]Task{}
	}
	if p.Favorites == nil {
		p.Favorites = map[string]bool{}
	}
	return object{"group": p.Group, "lastUsed": p.LastUsed, "fixedContext": p.FixedContext, "defaultModels": p.DefaultModels, "defaultEfforts": p.DefaultEfforts, "id": p.ID, "name": p.Name, "dir": p.Dir, "env": p.Env, "opener": p.Opener, "runtime": object{"java": p.Runtime.Java, "node": p.Runtime.Node, "manager": p.Runtime.Manager}, "scripts": p.Scripts, "favorites": p.Favorites, "tasks": tasks}
}

// detail 返回单个项目的可编辑配置和各任务运行态。
func (d *dashboard) detail(p Project) object {
	v := runtimeDetails(p)
	v["rules"] = detectProjectRuleFiles(p.Dir)
	v["project"] = projectJSON(p)
	v["openers"], _ = availableOpeners()
	v["runtimeSummary"] = projectRuntimeSummary(p)
	runningTasks := map[string]bool{}
	d.app.mu.Lock()
	for _, t := range p.Tasks {
		if r := d.app.runs[t.ID]; r != nil && r.active() {
			runningTasks[t.ID] = true
		}
	}
	d.app.mu.Unlock()
	v["runningTasks"] = runningTasks
	v["hasRunning"] = len(runningTasks) > 0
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

// importDirs 对目录去重并一次性保存可识别项目，同时记录被跳过目录及原因。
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
	skippedDirs := []object{}
	recordSkip := func(dir, reason string) {
		name := filepath.Base(filepath.Clean(dir))
		if name == "." || name == "" {
			name = dir
		}
		skippedDirs = append(skippedDirs, object{"dir": dir, "name": name, "reason": reason})
	}
	for _, dir := range dirs {
		if !validDir(dir) {
			recordSkip(dir, "目录不存在或无法访问")
			continue
		}
		k := key(dir)
		if seen[k] {
			recordSkip(dir, "项目已存在")
			continue
		}
		seen[k] = true
		p := a.Detect(filepath.Clean(dir))
		if len(p.Tasks) == 0 {
			if len(dirs) == 1 {
				return object{"added": added, "skipped": 0, "skippedDirs": skippedDirs, "needSetup": true, "draft": d.detail(p)}, nil
			}
			recordSkip(dir, "未识别到可运行命令")
			continue
		}
		items = append(items, p)
		added = append(added, object{"id": p.ID, "name": p.Name})
	}
	if len(added) > 0 {
		a.mu.Lock()
		lastUsedByID := make(map[string]int64, len(a.projects))
		for _, cur := range a.projects {
			if cur.LastUsed > 0 {
				lastUsedByID[cur.ID] = cur.LastUsed
			}
		}
		for i := range items {
			if ts := lastUsedByID[items[i].ID]; ts > items[i].LastUsed {
				items[i].LastUsed = ts
			}
		}
		err := persistProjects(a.file, items)
		if err == nil {
			a.projects = items
			a.cancelPersistProjects()
			invalidateProjectRuntimeSummaryCache()
		}
		a.mu.Unlock()
		if err != nil {
			return nil, err
		}
		d.refresh(true)
	}
	n := len(skippedDirs)
	msg := fmt.Sprintf("已添加 %d 个项目，跳过 %d 个目录", len(added), n)
	if n > 0 {
		var notes []string
		for _, item := range skippedDirs[:min(3, n)] {
			notes = append(notes, fmt.Sprintf("%s（%s）", item["name"], item["reason"]))
		}
		if n > 3 {
			notes = append(notes, fmt.Sprintf("等 %d 项", n))
		}
		msg += "：" + strings.Join(notes, "、")
	}
	return object{"added": added, "skipped": n, "skippedDirs": skippedDirs, "skippedItems": skippedDirs, "needSetup": false, "message": msg}, nil
}

// writeProjectJSON 统一写入独立 HTTP 处理函数的 JSON 响应。
func writeProjectJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// handleProjectReorder 处理 POST /api/projects/reorder，持久化项目展示顺序。
func (d *dashboard) handleProjectReorder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeProjectJSON(w, http.StatusMethodNotAllowed, object{"error": "请求方法无效"})
		return
	}
	var q struct {
		IDs []string `json:"ids"`
	}
	if err := decodeBody(r, &q); err != nil {
		writeProjectJSON(w, http.StatusBadRequest, object{"error": err.Error()})
		return
	}
	res, err := d.reorderProjects(q.IDs)
	if err != nil {
		writeProjectJSON(w, http.StatusBadRequest, object{"error": err.Error()})
		return
	}
	writeProjectJSON(w, http.StatusOK, res)
}

// reorderProjects 更新并持久化项目顺序后广播工作区刷新。
func (d *dashboard) reorderProjects(ids []string) (any, error) {
	finalIDs, err := d.app.ReorderProjects(ids)
	if err != nil {
		return nil, err
	}
	d.refresh(true)
	return object{"ok": true, "ids": finalIDs}, nil
}

// handleProjectEnvFile 处理 GET /api/projects/env-file，安全读取项目 .env 文件供导入预览。
func (d *dashboard) handleProjectEnvFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeProjectJSON(w, http.StatusMethodNotAllowed, object{"error": "请求方法无效"})
		return
	}
	projectID := r.URL.Query().Get("project")
	if projectID == "" {
		projectID = r.URL.Query().Get("id")
	}
	res, err := d.readProjectEnvFiles(projectID, r.URL.Query().Get("dir"), r.URL.Query().Get("file"))
	if err != nil {
		writeProjectJSON(w, http.StatusBadRequest, object{"error": err.Error()})
		return
	}
	writeProjectJSON(w, http.StatusOK, res)
}

// isUNCPath 判断路径是否为 Windows UNC 网络共享或设备命名空间路径。
func isUNCPath(dir string) bool {
	trimmed := strings.TrimSpace(dir)
	return strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, `//`)
}

// hasEnvControlChar 检查环境变量值是否包含空字节或非法控制字符。
func hasEnvControlChar(s string) bool {
	for _, r := range s {
		if r == 0 || (r != '\t' && (r < 0x20 || r == 0x7f || unicode.IsControl(r))) {
			return true
		}
	}
	return false
}

// isEnvEntrySecret 综合变量名与值特征判定敏感项，遮盖含凭据的连接串与常见密钥前缀。
func isEnvEntrySecret(key, val string) bool {
	if envSecretKeyRe.MatchString(key) {
		return true
	}
	if val == "" {
		return false
	}
	return redactURLCreds.MatchString(val) || redactSecretPref.MatchString(val) || sensitiveLog.MatchString(val)
}

// parseEnvFileContent 解析常见 .env 文件内容，统一换行、过滤非法键与控制字符并标记敏感项。
func parseEnvFileContent(raw string) ([]object, string) {
	entries := []object{}
	var lines []string
	text := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if len(trimmed) > 6 && strings.HasPrefix(trimmed, "export") && (trimmed[6] == ' ' || trimmed[6] == '\t') {
			trimmed = strings.TrimSpace(trimmed[6:])
		}
		k, v, ok := strings.Cut(trimmed, "=")
		k = strings.TrimSpace(k)
		if !ok || !validEnvKey(k) || hasEnvControlChar(v) {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if hasEnvControlChar(v) {
			continue
		}
		entries = append(entries, object{"key": k, "value": v, "secret": isEnvEntrySecret(k, v)})
		lines = append(lines, k+"="+v)
	}
	return entries, strings.Join(lines, "\n")
}

// readProjectEnvFiles 仅在白名单内读取项目根目录中的普通 .env 文件，拒绝 UNC 目录并按需解析单文件。
func (d *dashboard) readProjectEnvFiles(projectID, dirParam, fileParam string) (any, error) {
	var dir string
	if projectID != "" {
		p, err := d.findProject(projectID)
		if err != nil {
			return nil, err
		}
		dir = p.Dir
	} else {
		if isUNCPath(dirParam) || isUNCPath(filepath.Clean(dirParam)) {
			return nil, fmt.Errorf("不支持从网络共享目录读取环境变量文件")
		}
		if !validDir(dirParam) {
			return nil, fmt.Errorf("请指定有效的项目或目录")
		}
		dir = filepath.Clean(dirParam)
	}
	if fileParam != "" && !slices.Contains(allowedEnvFiles, fileParam) {
		return nil, fmt.Errorf("不支持读取该环境变量文件")
	}
	root, err := openProjectRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	available := []string{}
	files := []object{}
	for _, name := range allowedEnvFiles {
		info, err := root.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		available = append(available, name)
		// 未指定 file 时仅解析首个命中的白名单文件，其余仅在 available 列出供按需拉取。
		if fileParam != "" {
			if name != fileParam {
				continue
			}
		} else if len(files) > 0 {
			continue
		}
		f, err := root.Open(name)
		if err != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, 256<<10))
		_ = f.Close()
		if readErr != nil {
			continue
		}
		entries, normalized := parseEnvFileContent(string(data))
		files = append(files, object{"name": name, "path": name, "content": normalized, "entries": entries})
	}
	firstFile := ""
	firstContent := ""
	firstEntries := []object{}
	if len(files) > 0 {
		firstFile, _ = files[0]["name"].(string)
		firstContent, _ = files[0]["content"].(string)
		if list, ok := files[0]["entries"].([]object); ok {
			firstEntries = list
		}
	}
	return object{
		"file":      firstFile,
		"available": available,
		"files":     files,
		"content":   firstContent,
		"env":       firstContent,
		"entries":   firstEntries,
	}, nil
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
		t.Dir = strings.TrimSpace(t.Dir)
		t.HealthURL = strings.TrimSpace(t.HealthURL)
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
		summary, err := d.app.syncAndSaveScriptsWithSummary()
		if summary.Changed {
			d.refresh(true)
		}
		var details []string
		for _, pc := range summary.Projects {
			var parts []string
			if len(pc.Added) > 0 {
				parts = append(parts, "新增 "+strings.Join(pc.Added, "、"))
			}
			if len(pc.Updated) > 0 {
				parts = append(parts, "更新 "+strings.Join(pc.Updated, "、"))
			}
			if len(pc.Removed) > 0 {
				parts = append(parts, "移除 "+strings.Join(pc.Removed, "、"))
			}
			if len(parts) > 0 {
				details = append(details, pc.ProjectName+"："+strings.Join(parts, "；"))
			}
		}
		return object{
			"changed":  summary.Changed,
			"added":    summary.Added,
			"updated":  summary.Updated,
			"removed":  summary.Removed,
			"projects": summary.Projects,
			"summary":  summary.Message,
			"message":  summary.Message,
			"details":  details,
		}, err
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
