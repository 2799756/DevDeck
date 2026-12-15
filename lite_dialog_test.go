package main

import (
	w "github.com/lxn/win"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// TestModernFolderDialogCOM 验证 IFileOpenDialog COM 创建、选项设置与释放正常。
func TestModernFolderDialogCOM(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	w.OleInitialize()
	defer w.OleUninitialize()

	dlg, err := newFileOpenDialog()
	if err != nil {
		t.Fatalf("newFileOpenDialog failed: %v", err)
	}
	defer dlg.release()
	if err = configureFolderDialog(dlg, "测试选择文件夹", true); err != nil {
		t.Fatalf("configureFolderDialog failed: %v", err)
	}
}

// TestStripAnsi 验证日志 ANSI 颜色转义清理结果。
func TestStripAnsi(t *testing.T) {
	in := "\x1b[32m[INFO]\x1b[0m Listening on \x1b[36mhttp://localhost:5173\x1b[0m"
	want := "[INFO] Listening on http://localhost:5173"
	if got := stripAnsi(in); got != want {
		t.Fatalf("stripAnsi = %q, want %q", got, want)
	}
}

// TestFilterLogText 验证日志关键字过滤与计数。
func TestFilterLogText(t *testing.T) {
	text := "[INFO] Booting\n[ERROR] Port 8080 occupied\n[WARN] Retrying\n[error] Failed"
	got, n := filterLogText(text, "ERROR")
	if n != 2 || !strings.Contains(got, "8080") || !strings.Contains(got, "Failed") {
		t.Fatalf("filterLogText = (%q, %d)", got, n)
	}
}

// TestProjectOrderAndDetect 验证项目原位更新顺序以及 pnpm/go.mod 自动识别。
func TestProjectOrderAndDetect(t *testing.T) {
	root := t.TempDir()
	d1 := filepath.Join(root, "web-pnpm")
	d2 := filepath.Join(root, "api-go")
	_ = os.MkdirAll(d1, 0700)
	_ = os.MkdirAll(d2, 0700)
	_ = os.WriteFile(filepath.Join(d1, "package.json"), []byte(`{"scripts":{"dev":"vite","build":"vite build"}}`), 0600)
	_ = os.WriteFile(filepath.Join(d1, "pnpm-lock.yaml"), []byte("lockfileVersion: 9"), 0600)
	_ = os.WriteFile(filepath.Join(d2, "go.mod"), []byte("module demo\n"), 0600)
	_ = os.WriteFile(filepath.Join(d2, "main.go"), []byte("package main\nfunc main(){}\n"), 0600)

	a := &App{file: filepath.Join(root, "projects.json"), runs: map[string]*run{}}
	p1 := a.Detect(d1)
	if len(p1.Tasks) != 2 || p1.Tasks[0].Command != "pnpm run dev" || p1.Tasks[1].Command != "pnpm run build" {
		t.Fatalf("unexpected pnpm detect: %+v", p1.Tasks)
	}
	p2 := a.Detect(d2)
	if len(p2.Tasks) != 2 || p2.Tasks[0].Command != "go run ." {
		t.Fatalf("unexpected go detect: %+v", p2.Tasks)
	}
	if err := a.SaveProject(p1); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveProject(p2); err != nil {
		t.Fatal(err)
	}
	// 更新第一个项目后应保持在原位，不跳到末尾。
	p1.Name = "web-pnpm-renamed"
	if err := a.SaveProject(p1); err != nil {
		t.Fatal(err)
	}
	if len(a.projects) != 2 || a.projects[0].ID != p1.ID || a.projects[0].Name != "web-pnpm-renamed" {
		t.Fatalf("project order shifted after save: %+v", a.projects)
	}
}

// TestBuildVariants 验证旧项目补齐生产和预发布命令，并尊重后续删除。
func TestBuildVariants(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "package.json"), []byte(`{"scripts":{"dev":"vite","build:stage":"vite build","build:prod":"vite build","preview":"vite preview"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{projects: []Project{{Dir: d, Tasks: []Task{{ID: "old", Service: true, Command: "npm run dev"}}}}}
	a.syncScripts()
	p := &a.projects[0]
	if len(p.Tasks) != 4 || p.Tasks[3].Command != "npm run preview" || p.Tasks[0].ID != "old" || p.Tasks[1].Command != "npm run build:prod" || p.Tasks[2].Command != "npm run build:stage" || p.Tasks[1].Service || p.Tasks[2].Service {
		t.Fatal(p.Tasks)
	}
	p.Tasks = p.Tasks[:1]
	a.syncScripts()
	if len(p.Tasks) != 1 {
		t.Fatal("恢复了已删除命令")
	}
}

// TestCustomScripts 验证自定义脚本增删、包管理器切换与手动编辑保留。
func TestCustomScripts(t *testing.T) {
	d := t.TempDir()
	save := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(d, "package.json"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(`{"packageManager":"yarn@4","scripts":{"dev":"vite","start":"vite","build:qa":"vite build","lint:fix":"eslint","bad&name":"bad"}}`)
	a := &App{}
	p := a.Detect(d)
	if len(p.Tasks) != 4 || !p.Tasks[0].Service || p.Tasks[1].Command != "yarn run build:qa" || p.Scripts["start"].Service {
		t.Fatal(p.Tasks)
	}
	p.Tasks[0].Command = "npm run dev -- --host"
	p.Tasks = append(p.Tasks, Task{ID: "manual", Command: "echo hi"})
	a.projects = []Project{p}
	save(`{"scripts":{"dev":"vite","build:qa":"vite build","test:unit":"test"}}`)
	a.syncScripts()
	q := a.projects[0]
	if len(q.Tasks) != 4 || !reflect.DeepEqual(q.Tasks[0], p.Tasks[0]) || q.Tasks[1].Command != "npm run build:qa" || q.Tasks[2].ID != "manual" || q.Tasks[3].Command != "npm run test:unit" {
		t.Fatal(q.Tasks)
	}
}

// TestScriptSyncRelease 检查未变化的脚本跳过刷新，并只回收已移除脚本的日志。
func TestScriptSyncRelease(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "package.json")
	if err := os.WriteFile(path, []byte(`{"scripts":{"dev":"vite","lint":"lint"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{runs: map[string]*run{}}
	p := a.Detect(dir)
	a.projects = []Project{p}
	for _, task := range p.Tasks {
		a.runs[task.ID] = &run{}
	}
	if a.syncScripts() {
		t.Fatal("相同脚本不应触发重绘")
	}
	if err := os.WriteFile(path, []byte(`{"scripts":{"dev":"vite"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !a.syncScripts() || a.runs[p.Scripts["lint"].ID] != nil || a.runs[p.Scripts["dev"].ID] == nil {
		t.Fatal("日志回收范围错误")
	}
}
