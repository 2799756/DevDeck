package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// commitParallelFixture 仅在临时仓库创建测试提交。
func commitParallelFixture(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=NUL", "commit", "-m", "test"}} {
		if _, err := runGit(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
}

// TestParallelLifecycle 检查连续发起、持久化、目录隔离、预览过期与归档清理。
func TestParallelLifecycle(t *testing.T) {
	root := worktreeFixture(t)
	dirs := map[string]string{"p": root}
	store := &chatStore{jobs: agentSessions{}, file: filepath.Join(t.TempDir(), "agent-sessions.json")}
	cmd := chatCommand{Action: "send", ID: 1, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", DevelopmentMode: "smart"}}
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	if store.find(1).Dir != root {
		t.Fatal("首个任务应使用本地目录")
	}
	cmd.ID = 2
	if err := store.handle(cmd, dirs); err != nil {
		t.Fatal(err)
	}
	s := store.find(2)
	if s.Parallel == nil || !s.Parallel.Auto || s.Dir == root || s.Parallel.Base != "main" {
		t.Fatal("未隔离第二个任务")
	}
	tree := s.Dir
	cmd.ID = 3
	cmd.Request.DevelopmentMode = "local"
	if err := store.handle(cmd, dirs); err != nil || store.find(3).Dir != root {
		t.Fatal("手动选择本地未生效", err)
	}
	store.queue = nil
	for _, item := range store.items {
		item.Status = "已完成"
	}
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadChats(store.file)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.db != nil {
		defer loaded.db.Close()
	}
	s = loaded.find(2)
	if s == nil || s.Parallel == nil || !s.Parallel.Auto || s.Dir != tree {
		t.Fatal("工作树绑定丢失")
	}
	preview, err := inspectParallel(t.Context(), root, tree)
	if err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree, "src/base.go", "isolated\n")
	d := testDashboard(t)
	d.app.projects = []Project{{ID: "p", Dir: root}}
	query := "?project=p&path=src/base.go&worktreeDir=" + url.QueryEscape(tree)
	if !strings.Contains(string(callDashboard(t, d, "/api/files/read"+query, nil, 200)), "isolated") {
		t.Fatal("文件预览读取了主目录")
	}
	callDashboard(t, d, "/api/files/list?project=p&worktreeDir="+url.QueryEscape(t.TempDir()), nil, 400)
	finish := chatCommand{Action: "finishTree", ID: 2, ApprovalID: preview.Stamp}
	if err := loaded.handle(finish, dirs); err == nil {
		t.Fatal("不应删除未提交文件")
	}
	writePreviewFixture(t, tree, "src/base.go", "isolated again\n")
	if err := loaded.handle(finish, dirs); err == nil {
		t.Fatal("不应接受过期预览")
	}
	preview, err = inspectParallel(t.Context(), root, tree)
	if err != nil || !strings.Contains(preview.Summary, "base.go") {
		t.Fatal(preview, err)
	}
	finish.ApprovalID = preview.Stamp
	if err := loaded.handle(finish, dirs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tree); !os.IsNotExist(err) || s.Status != "已归档" || s.WorktreeDir != "" {
		t.Fatal("清理或归档失败")
	}
	if b, err := os.ReadFile(filepath.Join(root, "src/base.go")); err != nil || strings.TrimSpace(string(b)) != "isolated again" {
		t.Fatalf("主分支内容不符 %q %v", b, err)
	}
	if _, err := runGit(t.Context(), root, "show-ref", "--verify", "refs/heads/"+preview.Branch); err == nil {
		t.Fatal("临时分支仍存在")
	}
}

// TestParallelAutoFinish 在临时仓库验证自动收尾、待处理改动和会话保留。
func TestParallelAutoFinish(t *testing.T) {
	for _, mode := range []string{"empty", "verified", "unverified", "foreign", "manual", "failed", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			root := worktreeFixture(t)
			for _, kv := range []string{"user.name=Test", "user.email=test@example.invalid", "commit.gpgSign=false", "core.hooksPath=NUL"} {
				key, value, _ := strings.Cut(kv, "=")
				if _, err := runGit(t.Context(), root, "config", "--local", key, value); err != nil {
					t.Fatal(err)
				}
			}
			dirs := map[string]string{"p": root}
			tree, err := newParallelTree(root, 1)
			if err != nil {
				t.Fatal(err)
			}
			tree.Auto = mode != "manual"
			s := &chatSession{ID: 1, Status: "进行中", Dir: tree.Path, WorktreeDir: tree.Path, ProjectRoot: root, Project: "p", Parallel: tree, Write: true}
			store := &chatStore{items: []*chatSession{s}}
			var r *roundChanges
			if mode == "verified" || mode == "unverified" || mode == "foreign" || mode == "conflict" {
				before := boundedTree(t.Context(), tree.Path)
				writePreviewFixture(t, tree.Path, "src/base.go", "changed\n")
				r = compareRound(tree.Path, agentRequest{ID: 1, Project: "p"}, before, boundedTree(t.Context(), tree.Path))
				for _, file := range r.files {
					file.verified = true
				}
				r.archiveFiles()
				defer r.discard()
				if mode == "foreign" {
					writePreviewFixture(t, tree.Path, "other.txt", "external")
				}
				if mode == "conflict" {
					writePreviewFixture(t, root, "src/base.go", "other\n")
					commitParallelFixture(t, root)
				}
				if mode != "unverified" {
					cwd, _ := json.Marshal(tree.Path)
					frames := `{"id":1,"result":{}}
{"id":4,"result":{"config":{}}}
{"id":2,"result":{"thread":{"id":"a"},"model":"m","sandbox":{"type":"readOnly"}}}
{"id":3,"result":{"turn":{"id":"t"}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"commandExecution","id":"test","command":"go test .","status":"completed","cwd":` + string(cwd) + `,"exitCode":0}}}
{"method":"item/completed","params":{"threadId":"a","turnId":"t","item":{"type":"agentMessage","text":"ok"}}}
{"method":"turn/completed","params":{"threadId":"a","turn":{"id":"t","status":"completed"}}}
`
					var out strings.Builder
					if _, err := codexTurn(t.Context(), strings.NewReader(frames), &out, agentRequest{ID: 1, Model: "m"}, tree.Path, "test", nil, store.update); err != nil || !s.testsPassed {
						t.Fatal("测试结果未识别", err)
					}
				}
			}
			if mode == "empty" {
				writePreviewFixture(t, root, "local.txt", "local")
			}
			store.update(agentEvent{ID: 1, Done: true, Stage: "回答", Body: "ok", Failed: mode == "failed", changes: r})
			if mode == "verified" {
				other := &chatSession{ID: 2, Dir: root, Status: "进行中"}
				store.items = append(store.items, other)
				if store.completeTrees(dirs, 0) || len(store.treeQueue) != 1 {
					t.Fatal("未等待主目录任务结束")
				}
				other.Status = "已完成"
			}
			store.completeTrees(dirs, 0)
			if mode == "empty" || mode == "verified" || mode == "unverified" {
				if s.TreeIssue != "" || s.Parallel != nil || s.Dir != root || s.Status != "已完成" {
					t.Fatalf("未自动收尾：%s", s.TreeIssue)
				}
				if _, err := os.Stat(tree.Path); !os.IsNotExist(err) {
					t.Fatal("未清理工作树")
				}
				if mode == "verified" || mode == "unverified" {
					if !s.TreeApplied {
						t.Fatal("缺少已应用状态")
					}
					data, _ := os.ReadFile(filepath.Join(root, "src/base.go"))
					if strings.TrimSpace(string(data)) != "changed" {
						t.Fatal("未合并")
					}
				}
			} else {
				if s.Parallel == nil || s.Dir != tree.Path {
					t.Fatal("误清理工作树")
				}
				if mode != "manual" && mode != "failed" && s.TreeIssue == "" {
					t.Fatal("缺少手动处理提示")
				}
				if mode == "conflict" && (!strings.Contains(s.TreeIssue, "冲突") || !strings.Contains(s.TreeIssue, "base.go")) {
					t.Fatal(s.TreeIssue)
				}
			}
		})
	}
}

// TestParallelTestCommand 只接受直接测试命令。
func TestParallelTestCommand(t *testing.T) {
	for cmd, want := range map[string]bool{"go test -run TestX .": true, "node --test a.cjs": true, "powershell.exe -Command \"npm test\"": true, "echo go test": false, "go test; echo ok": false, "git status": false} {
		if isTestCommand(cmd) != want {
			t.Error(cmd)
		}
	}
}

// TestParallelConflict 验证冲突不会污染主目录或清理源工作树。
func TestParallelConflict(t *testing.T) {
	root := worktreeFixture(t)
	dirs := map[string]string{"p": root}
	store := &chatStore{}
	if err := store.handle(chatCommand{Action: "send", ID: 4, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", DevelopmentMode: "parallel"}}, dirs); err != nil {
		t.Fatal(err)
	}
	s := store.find(4)
	s.Status = "已完成"
	store.queue = nil
	for dir, text := range map[string]string{root: "main", s.Dir: "task"} {
		writePreviewFixture(t, dir, "src/base.go", text)
		commitParallelFixture(t, dir)
	}
	p, err := inspectParallel(t.Context(), root, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.finishParallel(s, dirs, p.Stamp); err == nil || !strings.Contains(err.Error(), "冲突") {
		t.Fatal("未能识别冲突", err)
	}
	if !validDir(s.Dir) || cleanTree(t.Context(), root, false) != nil || readGitQuickStatus(t.Context(), root).Merging {
		t.Fatal("冲突现场异常")
	}
}

// TestParallelTerminal 验证同一项目槽位在不同工作树中启动独立终端。
func TestParallelTerminal(t *testing.T) {
	root := worktreeFixture(t)
	tree, err := newParallelTree(root, 8)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{projects: []Project{{ID: "p", Dir: root}}}
	shells := terminalSet{}
	defer shells.closeAll()
	for _, path := range []string{"", tree.Path} {
		q := desktopRequest{Op: "input", Project: "p", Console: "p", WorktreeDir: path, Line: "echo [%CD%]"}
		if err := shells.command(a, q); err != nil {
			t.Fatal(err)
		}
	}
	if len(shells) != 2 {
		t.Fatal("终端未隔离")
	}
	for _, path := range []string{"", tree.Path} {
		dir := path
		if path == "" {
			dir = root
		}
		s := desktopSnapshot{WorktreeDir: path}
		deadline := time.Now().Add(5 * time.Second)
		for {
			shells.snapshot(a, "p", &s)
			if strings.Contains(strings.ToLower(s.Output), "["+strings.ToLower(dir)+"]") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("终端工作目录不符")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if err := shells.command(a, desktopRequest{Op: "endShell", Project: "p", WorktreeDir: tree.Path}); err != nil || !shells["p"].running("p") {
		t.Fatal("关闭独立终端影响本地终端", err)
	}
}

// TestParallelIgnored 验证忽略文件及未登记目录不会被自动清理。
func TestParallelIgnored(t *testing.T) {
	root := worktreeFixture(t)
	writePreviewFixture(t, root, ".gitignore", "private.tmp\n")
	commitParallelFixture(t, root)
	tree, err := newParallelTree(root, 9)
	if err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "private.tmp", "keep")
	p, err := inspectParallel(t.Context(), root, tree.Path)
	if err != nil || p.Blocked == "" {
		t.Fatal("未提示忽略文件", err)
	}
	tree.discardUnused(root)
	if !validDir(tree.Path) {
		t.Fatal("清理了仍有忽略文件的工作树")
	}
}

// TestParallelPatchCheck 验证新增路径被占用时整份补丁被拒绝，重试时同时应用新增与删除。
func TestParallelPatchCheck(t *testing.T) {
	root := worktreeFixture(t)
	ctx := t.Context()
	tree, err := newParallelTree(root, 42)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(tree.Path, "src/base.go")); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "new.txt", "task")
	p, err := prepareApplication(ctx, root, tree.Path)
	if err != nil || p.Blocked != "" {
		t.Fatal(err, p.Blocked)
	}
	writePreviewFixture(t, root, "new.txt", "local")
	if err = applyPatch(ctx, root, p.patch); err == nil || !strings.Contains(err.Error(), "预检失败") {
		t.Fatal("未拦截过期补丁", err)
	}
	for name, want := range map[string]string{"new.txt": "local", "src/base.go": "base"} {
		data, e := os.ReadFile(filepath.Join(root, name))
		if e != nil || strings.TrimSpace(string(data)) != want {
			t.Fatal("预检失败后文件变化", name, e)
		}
	}
	if err = os.Remove(filepath.Join(root, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if err = applyPatch(ctx, root, p.patch); err != nil {
		t.Fatal(err)
	}
	if err = clearAppliedTree(ctx, root, tree, p); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "src/base.go")); !os.IsNotExist(err) {
		t.Fatal("未应用删除")
	}
	if data, e := os.ReadFile(filepath.Join(root, "new.txt")); e != nil || string(data) != "task" {
		t.Fatal("未应用新增", e)
	}
}

// TestParallelDirtyApplication 验证两棵工作树顺序应用，主目录既有暂存内容、未跟踪文件和提交保持不变。
func TestParallelDirtyApplication(t *testing.T) {
	root := worktreeFixture(t)
	git := func(args ...string) string {
		t.Helper()
		out, e := runGit(t.Context(), root, args...)
		if e != nil {
			t.Fatal(e)
		}
		return string(out)
	}
	file := "src/base.go"
	original := "staged\n1\n2\n3\n4\n5\n6\n7\n8\n9\nlocal\n"
	writePreviewFixture(t, root, file, "staged\n")
	git("add", file)
	head, index := git("rev-parse", "HEAD"), git("diff", "--cached")
	writePreviewFixture(t, root, file, original)
	writePreviewFixture(t, root, "new.txt", "untracked")
	dirs := map[string]string{"p": root}
	store := &chatStore{}
	for i := 1; i <= 2; i++ {
		tr, e := newParallelTree(root, i)
		if e != nil {
			t.Fatal(e)
		}
		if !cleanStart(t.Context(), tr.Path, tr.Start) {
			t.Fatal("带入修改不应判为外部编辑")
		}
		data, e := os.ReadFile(filepath.Join(tr.Path, "new.txt"))
		if e != nil || string(data) != "untracked" {
			t.Fatal("未复制未跟踪文件", e)
		}
		old, next := "staged", "first"
		if i == 2 {
			old, next = "local", "second"
		}
		writePreviewFixture(t, tr.Path, file, strings.Replace(original, old, next, 1))
		store.items = append(store.items, &chatSession{ID: i, Project: "p", Dir: tr.Path, ProjectRoot: root, WorktreeDir: tr.Path, Parallel: tr, Status: "已完成"})
	}
	for _, s := range store.items {
		p, e := inspectParallel(t.Context(), root, s.Dir)
		if e != nil || p.Blocked != "" {
			t.Fatal(e, p.Blocked)
		}
		if e = store.finishParallel(s, dirs, p.Stamp); e != nil {
			t.Fatal(e)
		}
	}
	data, _ := os.ReadFile(filepath.Join(root, file))
	if strings.ReplaceAll(string(data), "\r", "") != "first\n1\n2\n3\n4\n5\n6\n7\n8\n9\nsecond\n" || head != git("rev-parse", "HEAD") || index != git("diff", "--cached") {
		t.Fatalf("内容或暂存区被覆盖 %q", data)
	}
}
