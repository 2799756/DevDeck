package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestServiceOverviewFavorite 验证只修改当前项目的常驻服务，并沿用自动脚本的偏好键。
func TestServiceOverviewFavorite(t *testing.T) {
	dir := t.TempDir()
	service := Task{ID: "dev", Name: "开发服务", Command: "npm run dev", Service: true}
	p := Project{
		ID: "p", Name: "示例", Dir: dir, Scripts: map[string]Task{"dev": service},
		Tasks:     []Task{service, {ID: "build", Command: "npm run build"}},
		Favorites: map[string]bool{"task:build": true},
	}
	a := &App{file: filepath.Join(dir, "projects.json"), projects: []Project{p, {ID: "q"}}}
	for _, q := range []desktopRequest{
		{Op: "unfavoriteService", Project: "q", Task: "dev"},
		{Op: "favoriteService", Project: "p", Task: "build"},
		{Op: "favoriteService", Project: "p", Task: "removed"},
	} {
		if err := a.desktopAction(q); err == nil {
			t.Fatalf("不应接受错误归属或脚本：%+v", q)
		}
	}
	q := desktopRequest{Op: "unfavoriteService", Project: "p", Task: "dev"}
	for range 2 {
		if err := a.desktopAction(q); err != nil {
			t.Fatal(err)
		}
	}
	if !p.favorite(service) || a.snapshot(desktopRequest{}).Tasks["p"][0].Favorite {
		t.Fatal("重复请求不应反转星标，也不能污染之前的项目快照")
	}
	raw, err := os.ReadFile(a.file)
	if err != nil {
		t.Fatal(err)
	}
	var saved []Project
	if err := decodeProjects(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || saved[1].ID != "q" || saved[0].favorite(service) || !saved[0].Favorites["task:build"] {
		t.Fatal("偏好没有完整保存")
	}
	q.Op = "favoriteService"
	a.file = filepath.Join(dir, "missing", "projects.json")
	if err := a.desktopAction(q); err == nil || a.projects[0].favorite(service) {
		t.Fatal("写入失败后应保持原偏好")
	}
	a.file = filepath.Join(dir, "projects.json")
	if err := a.desktopAction(q); err != nil || !a.projects[0].Favorites["script:dev"] {
		t.Fatal("重新标星失败", err)
	}
}

// TestServiceOverviewBatch 通过桌面接口验证星标即时生效，项目和全局启停范围互不混淆。
func TestServiceOverviewBatch(t *testing.T) {
	d := testDashboard(t)
	const hold = `node -e "setInterval(function(){},60000)"`
	d.app.projects = []Project{
		{ID: "p", Name: "前端", Dir: t.TempDir(), Tasks: []Task{
			{ID: "dev", Name: "开发", Service: true, Command: hold},
			{ID: "build", Name: "构建", Command: "exit /b 0"},
		}},
		{ID: "q", Name: "后端", Dir: t.TempDir(), Tasks: []Task{
			{ID: "api", Name: "接口", Service: true, Command: hold},
		}},
	}
	defer d.app.desktopAction(desktopRequest{Op: "stopAll"})
	// 使用与服务总览相同的请求及回包，始终订阅前端日志。
	request := func(op, project, task string) desktopSnapshot {
		t.Helper()
		q := desktopRequest{Op: op, Project: project, Task: task, Watch: "dev"}
		var s desktopSnapshot
		if err := json.Unmarshal(callDashboard(t, d, "/api/desktop", q, 200), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	callDashboard(t, d, "/api/desktop", desktopRequest{Op: "favoriteService", Project: "p", Task: "api"}, 400)
	if request("unfavoriteService", "q", "api").Tasks["q"][0].Favorite {
		t.Fatal("取消常用后快照仍显示星标")
	}
	s := request("startAll", "", "")
	pid := s.Tasks["p"][0].Info.PID
	if pid == 0 || s.Tasks["p"][1].HasLog || s.Tasks["q"][0].Info.PID != 0 || s.Log == nil || *s.Log == "" {
		t.Fatal("批量启动应只运行标星常驻服务并返回订阅的日志")
	}
	request("favoriteService", "q", "api")
	s = request("startAll", "q", "")
	if s.Tasks["p"][0].Info.PID != pid || s.Tasks["q"][0].Info.PID == 0 {
		t.Fatal("项目启动范围错误")
	}
	s = request("stopAll", "q", "")
	if s.Tasks["p"][0].Info.PID != pid || s.Tasks["q"][0].Info.PID != 0 {
		t.Fatal("停止项目影响了其他项目")
	}
	if request("stopAll", "", "").Tasks["p"][0].Info.PID != 0 {
		t.Fatal("全部停止后仍有任务在运行")
	}
}
