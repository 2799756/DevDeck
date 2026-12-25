package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// TestProjectManagementStage1 验证混合技术栈识别、精细化运行态保存、排序及 .env 安全读取。
func TestProjectManagementStage1(t *testing.T) {
	// 1. Go + 前端混合项目不再漏检 Go 命令，同时识别 bun / Python / Rust / .NET / Compose / Makefile。
	mixed := t.TempDir()
	writeMavenFile(t, mixed, "package.json", `{"scripts":{"dev":"vite"}}`)
	writeMavenFile(t, mixed, "bun.lock", "")
	writeMavenFile(t, mixed, "go.mod", "module demo\n")
	writeMavenFile(t, mixed, "main.go", "package main\nfunc main(){}\n")
	writeMavenFile(t, mixed, "Cargo.toml", "[package]\nname=\"demo\"\n[[bin]]\nname=\"demo\"\n")
	writeMavenFile(t, mixed, "demo.csproj", "<Project/>")
	writeMavenFile(t, mixed, "pyproject.toml", "[project]\ndependencies=[\"fastapi\",\"uvicorn\",\"pytest\"]\n")
	writeMavenFile(t, mixed, "app/main.py", "app = None\n")
	writeMavenFile(t, mixed, "compose.yaml", "services:\n  db:\n    image: postgres\n")
	writeMavenFile(t, mixed, "Makefile", "dev:\n\techo dev\ntest:\n\techo test\n")

	a := &App{file: filepath.Join(t.TempDir(), "projects.json"), runs: map[string]*run{}}
	detected := a.Detect(mixed)
	cmds := map[string]bool{}
	for _, task := range detected.Tasks {
		cmds[task.Command] = true
	}
	for _, want := range []string{"bun run dev", "go run .", "go test ./...", "cargo run", "dotnet run", "uvicorn app.main:app --reload", "pytest", "docker compose up", "make dev", "make test"} {
		if !cmds[want] {
			t.Fatalf("缺少自动识别命令 %q，实际：%v", want, cmds)
		}
	}

	// 2. 精细化保存校验：允许改项目名、分组、新增/改未运行任务；仅拦截受影响的运行中任务。
	subDir := filepath.Join(mixed, "apps")
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}
	p := Project{
		ID: "p1", Name: "服务A", Dir: mixed, Env: "BASE=1",
		Tasks: []Task{
			{ID: "run1", Name: "后端", Command: "echo run", Service: true, ReadyTimeoutSec: 20},
			{ID: "idle1", Name: "构建", Command: "echo build", Dir: "apps", Env: "SUB=1"},
		},
	}
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	a.runs["run1"] = &run{job: 1}
	pAllowed := p
	pAllowed.Name = "服务A-重命名"
	pAllowed.Group = "核心"
	pAllowed.Tasks = []Task{
		{ID: "run1", Name: "后端(新名)", Command: "echo run", Service: true, ReadyTimeoutSec: 45, HealthURL: "http://127.0.0.1:8080/health"},
		{ID: "idle1", Name: "构建(改)", Command: "echo build2", Dir: "apps", Env: "SUB=2"},
		{ID: "idle2", Name: "新脚本", Command: "echo new"},
	}
	if err := a.SaveProject(pAllowed); err != nil {
		t.Fatalf("修改项目名/未运行任务/新增脚本不应被拦截：%v", err)
	}
	pBlocked := pAllowed
	pBlocked.Tasks = append([]Task(nil), pAllowed.Tasks...)
	pBlocked.Tasks[0].Command = "echo changed-running"
	if err := a.SaveProject(pBlocked); err == nil {
		t.Fatal("修改正在运行任务的命令应被拦截")
	}
	pBadDir := pAllowed
	pBadDir.Tasks = append([]Task(nil), pAllowed.Tasks...)
	pBadDir.Tasks[1].Dir = "..\\outside"
	if err := a.SaveProject(pBadDir); err == nil {
		t.Fatal("越界相对任务目录应被拦截")
	}
	delete(a.runs, "run1")

	// 3. 项目排序持久化 & .env 安全读取与过滤。
	p2 := Project{ID: "p2", Name: "服务B", Dir: mixed, Tasks: []Task{{ID: "t2", Name: "脚本", Command: "echo 2"}}}
	if err := a.SaveProject(p2); err != nil {
		t.Fatal(err)
	}
	ids, err := a.ReorderProjects([]string{"p2", "p1"})
	if err != nil || len(ids) != 2 || ids[0] != "p2" || ids[1] != "p1" {
		t.Fatalf("项目排序失败：%v %v", err, ids)
	}
	writeMavenFile(t, mixed, ".env", "# comment\nPORT=8080\nexport API_TOKEN=\"secret-val\"\n")
	d := &dashboard{app: a}
	res, err := d.readProjectEnvFiles("p1", "", "")
	if err != nil {
		t.Fatalf("读取 .env 失败：%v", err)
	}
	envObj := res.(object)
	if envObj["file"] != ".env" || envObj["content"] != "PORT=8080\nAPI_TOKEN=secret-val" {
		t.Fatalf(".env 解析结果异常：%#v", envObj)
	}
	if _, err := d.readProjectEnvFiles("p1", "", "../secret.env"); err == nil {
		t.Fatal("应拒绝非白名单 .env 文件名")
	}
}

// TestEnvPreviewValueMaskingAndValidation 验证 .env 值敏感检测、按需单文件解析、UNC 拒绝及键名/重启次数校验。
func TestEnvPreviewValueMaskingAndValidation(t *testing.T) {
	dir := t.TempDir()
	envBody := strings.Join([]string{
		"# COMMENT=1",
		"DATABASE_URL=postgres://admin:superpass@127.0.0.1:5432/app",
		"REDIS_URL=redis://:redispass@127.0.0.1:6379/0",
		"PLAIN_URL=https://api.example.com/v1",
		"CUSTOM_A=sk-proj-1234567890abcdef",
		"CUSTOM_B=ghp_1234567890abcdef",
		"BAD KEY=ignored",
		"BAD\x01KEY=ignored",
		"VAL_CTRL=a\x02b",
		"MAC_CR=ok\rSECOND_CR=val",
	}, "\n")
	writeMavenFile(t, dir, ".env", envBody)
	writeMavenFile(t, dir, ".env.local", "LOCAL_ONLY=1\n")

	a := &App{file: filepath.Join(t.TempDir(), "projects.json"), runs: map[string]*run{}}
	p := Project{
		ID: "p1", Name: "demo", Dir: dir,
		Tasks: []Task{{ID: "t1", Name: "srv", Command: "echo ok", Service: true}},
	}
	if err := a.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{app: a}

	// 1. file=="" 仅解析首个命中文件，其余仅在 available 列出；含密连接串与密钥前缀标为 secret: true。
	res, err := d.readProjectEnvFiles("p1", "", "")
	if err != nil {
		t.Fatalf("读取 .env 失败：%v", err)
	}
	obj := res.(object)
	files := obj["files"].([]object)
	avail := obj["available"].([]string)
	if len(files) != 1 || files[0]["name"] != ".env" || !slices.Equal(avail, []string{".env", ".env.local"}) {
		t.Fatalf("未按需仅解析首文件或 available 异常：files=%v avail=%v", files, avail)
	}
	secrets := map[string]bool{}
	seenKeys := map[string]bool{}
	for _, item := range obj["entries"].([]object) {
		k := item["key"].(string)
		seenKeys[k] = true
		secrets[k] = item["secret"].(bool)
	}
	for _, wantSecret := range []string{"DATABASE_URL", "REDIS_URL", "CUSTOM_A", "CUSTOM_B"} {
		if !secrets[wantSecret] {
			t.Fatalf("敏感值 %s 未标为 secret=true：%v", wantSecret, secrets)
		}
	}
	if secrets["PLAIN_URL"] || !seenKeys["MAC_CR"] || !seenKeys["SECOND_CR"] {
		t.Fatalf("普通变量或 \\r 换行解析异常：seen=%v secrets=%v", seenKeys, secrets)
	}
	for _, bad := range []string{"BAD KEY", "BAD\x01KEY", "VAL_CTRL", "# COMMENT"} {
		if seenKeys[bad] {
			t.Fatalf("非法条目 %q 未被过滤", bad)
		}
	}

	// 2. 指定 file=".env.local" 按需拉取。
	resLocal, err := d.readProjectEnvFiles("p1", "", ".env.local")
	if err != nil {
		t.Fatal(err)
	}
	if resLocal.(object)["file"] != ".env.local" || resLocal.(object)["content"] != "LOCAL_ONLY=1" {
		t.Fatalf("按需读取 .env.local 失败：%#v", resLocal)
	}

	// 3. 拒绝 UNC dirParam。
	for _, unc := range []string{`\\evil-host\share`, `//evil-host/share`} {
		if _, err := d.readProjectEnvFiles("", unc, ""); err == nil {
			t.Fatalf("未拒绝 UNC 目录 %q", unc)
		}
	}

	// 4. validateEnvText 拒绝非法键名并支持 \r 换行。
	if err := validateEnvText("PORT=8080\rHOST=127.0.0.1\r\nAPP_ENV=dev"); err != nil {
		t.Fatalf("合法变量校验失败：%v", err)
	}
	for _, badEnv := range []string{"BAD KEY=1", "# KEY=1", "KEY=a\x00b", "1BAD=1", "=val"} {
		if err := validateEnvText(badEnv); err == nil {
			t.Fatalf("非法环境变量 %q 未被拦截", badEnv)
		}
	}

	// 5. SaveProject 校验 MaxRestarts（允许 0 或 1-10，拒绝负数与越界值）。
	for _, badRestarts := range []int{-1, 11} {
		badProj := p
		badProj.Tasks = []Task{{ID: "t1", Name: "srv", Command: "echo ok", Service: true, MaxRestarts: badRestarts}}
		if err := a.SaveProject(badProj); err == nil {
			t.Fatalf("非法 MaxRestarts=%d 未被拦截", badRestarts)
		}
	}
	for _, okRestarts := range []int{0, 1, 10} {
		okProj := p
		okProj.Tasks = []Task{{ID: "t1", Name: "srv", Command: "echo ok", Service: true, MaxRestarts: okRestarts}}
		if err := a.SaveProject(okProj); err != nil {
			t.Fatalf("合法 MaxRestarts=%d 被误拦：%v", okRestarts, err)
		}
	}
}
