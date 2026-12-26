package main

import (
	"context"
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
	t.Parallel()
	root := worktreeFixture(t)
	dirs := map[string]string{"p": root}
	store := &chatStore{jobs: agentSessions{}, file: filepath.Join(t.TempDir(), "agent-sessions.json")}
	cmd := chatCommand{Action: "send", ID: 1, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", Write: true, DevelopmentMode: "smart"}}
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

// TestParallelAutoFinish 验证缺少补丁记录仍可自动应用，轮次结束后的编辑仍会拦截。
func TestParallelAutoFinish(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"empty", "verified", "unverified", "foreign", "edited", "manual", "failed", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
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
			if mode == "verified" || mode == "unverified" || mode == "foreign" || mode == "edited" || mode == "conflict" {
				before := boundedTree(t.Context(), tree.Path)
				writePreviewFixture(t, tree.Path, "src/base.go", "changed\n")
				r = compareRound(tree.Path, agentRequest{ID: 1, Project: "p"}, before, boundedTree(t.Context(), tree.Path))
				for _, file := range r.files {
					file.verified = mode != "unverified" && mode != "edited"
				}
				r.archiveFiles()
				defer r.discard()
				if mode == "foreign" {
					writePreviewFixture(t, tree.Path, "other.txt", "external")
				}
				if mode == "edited" {
					writePreviewFixture(t, tree.Path, "src/base.go", "external\n")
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
				other := &chatSession{ID: 2, Dir: root, Status: "进行中", Write: true}
				store.items = append(store.items, other)
				if store.completeTrees(dirs, 0, func(int) { t.Fatal("排队期间不应开始应用") }) || len(store.treeQueue) != 1 {
					t.Fatal("未等待主目录任务结束")
				}
				other.Status = "已完成"
			}
			applying := false
			store.completeTrees(dirs, 0, func(id int) {
				applying = id == s.ID && s.Status == "已完成" && s.Parallel != nil
			})
			if applying != (mode != "manual" && mode != "failed") {
				t.Fatal("工作树应用进度不正确", mode)
			}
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
				if mode == "edited" && !strings.Contains(s.TreeIssue, "本轮之后变化") {
					t.Fatal(s.TreeIssue)
				}
				if mode == "conflict" && (!strings.Contains(s.TreeIssue, "冲突") || !strings.Contains(s.TreeIssue, "base.go")) {
					t.Fatal(s.TreeIssue)
				}
			}
		})
	}
}

// TestParallelContinuation 验证连续改同一文件可自动收尾，轮次间的外部修改仍会拦截。
func TestParallelContinuation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"continued", "between", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			root := worktreeFixture(t)
			tree, err := newParallelTree(root, 1)
			if err != nil {
				t.Fatal(err)
			}
			tree.Auto = true
			s := &chatSession{ID: 1, Project: "p", Dir: tree.Path, WorktreeDir: tree.Path, ProjectRoot: root, Parallel: tree, Write: true}
			store := &chatStore{items: []*chatSession{s}}
			for turn := 1; turn <= 2; turn++ {
				s.SendID++
				s.Status = "进行中"
				if turn == 2 && mode == "between" {
					writePreviewFixture(t, tree.Path, "first.txt", "external\n")
				}
				base := roundBase(t.Context(), tree.Path, tree.Start, s.verifiedTree)
				before := boundedTree(t.Context(), tree.Path)
				if turn == 1 {
					writePreviewFixture(t, tree.Path, "first.txt", "first\n")
					writePreviewFixture(t, tree.Path, "src/base.go", "first\n")
				} else if mode != "unchanged" {
					writePreviewFixture(t, tree.Path, "src/base.go", "second\n")
				}
				r := compareRound(tree.Path, agentRequest{ID: 1, Project: "p"}, before, boundedTree(t.Context(), tree.Path))
				r.verifyRound(t.Context(), base)
				store.update(agentEvent{ID: 1, Done: true, Stage: "回答", Body: "ok", changes: r})
				if turn == 1 && s.verifiedTree == "" {
					t.Fatal("首轮未保留核验结果")
				}
			}
			store.completeTrees(map[string]string{"p": root}, 0, func(int) {})
			if mode == "between" {
				if s.Parallel == nil || s.TreeIssue == "" {
					t.Fatal("未拦截轮次间的修改")
				}
				if _, err := os.Stat(filepath.Join(root, "first.txt")); !os.IsNotExist(err) {
					t.Fatal("主目录被修改")
				}
				return
			}
			want := "second\n"
			if mode == "unchanged" {
				want = "first\n"
			}
			if !s.TreeApplied || s.Parallel != nil {
				t.Fatal("未自动应用", s.TreeIssue)
			}
			for path, content := range map[string]string{"first.txt": "first\n", "src/base.go": want} {
				if data, err := os.ReadFile(filepath.Join(root, path)); err != nil || strings.ReplaceAll(string(data), "\r\n", "\n") != content {
					t.Fatalf("%s 内容为 %q，读取错误：%v", path, data, err)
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
	t.Parallel()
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
	t.Parallel()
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

// TestParallelIgnored 验证混合忽略项仅提示需保留的路径，清理前重新检查。
func TestParallelIgnored(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	writePreviewFixture(t, root, ".gitignore", "private.tmp\n.env\nnode_modules/\n")
	writePreviewFixture(t, root, "workbench/package.json", "{}")
	commitParallelFixture(t, root)
	tree, err := newParallelTree(root, 9)
	if err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "workbench/node_modules/pkg/index.js", "dependency")
	writePreviewFixture(t, tree.Path, "private.tmp", "keep")
	writePreviewFixture(t, tree.Path, "workbench/.env", "keep")
	writePreviewFixture(t, tree.Path, "node_modules/private.txt", "keep")
	p, err := inspectParallel(t.Context(), root, tree.Path)
	if err != nil || p.Blocked != "" || !strings.Contains(p.Retain, "private.tmp") || !strings.Contains(p.Retain, "workbench/.env") ||
		!strings.Contains(p.Retain, "node_modules/") || strings.Contains(p.Retain, "workbench/node_modules") {
		t.Fatal("忽略项提示不正确", p, err)
	}
	tree.discardUnused(root)
	if !validDir(tree.Path) {
		t.Fatal("清理了仍有忽略文件的工作树")
	}
}

// TestParallelDependencies 验证依赖不进入补丁，预览后新增的配置仍会阻止清理。
func TestParallelDependencies(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	ctx := t.Context()
	writePreviewFixture(t, root, ".gitignore", "node_modules/\n.env\n")
	writePreviewFixture(t, root, "workbench/package.json", "{}")
	commitParallelFixture(t, root)
	tree, err := newParallelTree(root, 10)
	if err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "workbench/node_modules/pkg/index.js", "dependency")
	writePreviewFixture(t, tree.Path, "task.txt", "task")
	p, err := prepareApplication(ctx, root, tree.Path)
	defer p.patch.close()
	if err != nil || p.Blocked != "" {
		t.Fatal(p.Blocked, err)
	}
	if err = applyPatch(ctx, root, p.patch); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, ".env", "keep")
	if err = clearAppliedTree(ctx, root, tree, p); err == nil || !strings.Contains(err.Error(), ".env") {
		t.Fatal("未保护新增配置", err)
	}
	if err = os.Remove(filepath.Join(tree.Path, ".env")); err != nil {
		t.Fatal(err)
	}
	if err = clearAppliedTree(ctx, root, tree, p); err != nil {
		t.Fatal(err)
	}
	if validDir(tree.Path) || validDir(filepath.Join(root, "workbench/node_modules")) {
		t.Fatal("依赖目录未随工作树清理或被复制到了主目录")
	}
	if data, e := os.ReadFile(filepath.Join(root, "task.txt")); e != nil || string(data) != "task" {
		t.Fatal("任务改动未应用", e)
	}
}

// TestParallelPatchCheck 验证新增路径被占用时整份补丁被拒绝，重试时同时应用新增与删除。
func TestParallelPatchCheck(t *testing.T) {
	t.Parallel()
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
	defer p.patch.close()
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
	t.Parallel()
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
		if roundBase(t.Context(), tr.Path, tr.Start, "") == "" {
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

// TestParallelResolve 验证逐块解决、保留自动合并与暂存内容，拒绝过期结果。
func TestParallelResolve(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	ctx := t.Context()
	dirs := map[string]string{"p": root}
	store := &chatStore{}
	if err := store.handle(chatCommand{Action: "send", ID: 4, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", DevelopmentMode: "parallel"}}, dirs); err != nil {
		t.Fatal(err)
	}
	s := store.find(4)
	s.Status = "已完成"
	store.queue = nil
	tree := s.Dir
	writePreviewFixture(t, root, "src/base.go", "main\n")
	writePreviewFixture(t, root, "local.txt", "local")
	if _, err := runGit(ctx, root, "add", "local.txt"); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree, "src/base.go", "task\n")
	writePreviewFixture(t, tree, "extra.txt", "extra")
	direct := chatCommand{Action: "applyTree", ID: 4, Request: agentRequest{Project: "p", WorktreeDir: tree}}
	result := store.applyTreeNow(direct, dirs)
	p := result.Conflict
	if result.err != nil || p == nil || len(p.Conflicts) != 1 || len(p.Conflicts[0].Blocks) != 1 {
		t.Fatal(result.err, p)
	}
	b := p.Conflicts[0].Blocks[0]
	if b.Left != "main\n" || b.Right != "task\n" {
		t.Fatal(b)
	}
	r := &treeResolution{Stamp: p.Stamp, Results: map[string][]string{"src/base.go": {"both\n"}}}
	resolved, err := previewParallel(ctx, root, tree, r)
	if err != nil || resolved.Blocked != "" || !strings.Contains(resolved.Patch, "+both") || !strings.Contains(resolved.Patch, "extra.txt") {
		t.Fatal(err, resolved)
	}
	cmd := chatCommand{Action: "finishTree", ID: 4, ApprovalID: resolved.Stamp, Resolution: r}
	r.Results["src/base.go"][0] = "changed"
	if err = store.handle(cmd, dirs); err == nil {
		t.Fatal("未拦截未预览的编辑")
	}
	r.Results["src/base.go"][0] = "both\n"
	writePreviewFixture(t, root, "src/base.go", "changed\n")
	direct.Resolution = r
	if result = store.applyTreeNow(direct, dirs); result.err == nil {
		t.Fatal("直接应用未拦截过期冲突")
	}
	if err = store.handle(cmd, dirs); err == nil {
		t.Fatal("未拦截过期预览")
	}
	writePreviewFixture(t, root, "src/base.go", "main\n")
	writePreviewFixture(t, root, "unrelated.txt", "keep")
	if result = store.applyTreeNow(direct, dirs); result.err != nil || result.Files != 2 || result.Conflict != nil {
		t.Fatal(result)
	}
	staged, err := runGit(ctx, root, "diff", "--cached", "--name-only")
	if err != nil || strings.TrimSpace(string(staged)) != "local.txt" || validDir(tree) {
		t.Fatal(err, string(staged))
	}
	for path, want := range map[string]string{"src/base.go": "both", "extra.txt": "extra"} {
		data, e := os.ReadFile(filepath.Join(root, path))
		if e != nil || strings.TrimSpace(string(data)) != want {
			t.Fatal(path, e, string(data))
		}
	}
}

// TestParallelConflictBlocks 验证多处冲突之间的自动合并，以及删除冲突保护。
func TestParallelConflictBlocks(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	ctx := t.Context()
	const file = "src/多处 冲突.txt"
	const gap = "1\n2\n3\n4\n5\n"
	writePreviewFixture(t, root, file, "first\n"+gap+"center\n"+gap+"last\n")
	commitParallelFixture(t, root)
	tree, err := newParallelTree(root, 28)
	if err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, root, file, "main\n"+gap+"center\n"+gap+"main-end\n")
	writePreviewFixture(t, tree.Path, file, "task\n"+gap+"auto\n"+gap+"task-end\n")
	p, err := inspectParallel(ctx, root, tree.Path)
	if err != nil || len(p.Conflicts) != 1 || len(p.Conflicts[0].Blocks) != 2 {
		t.Fatal(err, p)
	}
	blocks := p.Conflicts[0].Blocks
	r := &treeResolution{Stamp: p.Stamp, Results: map[string][]string{file: {blocks[0].Left, blocks[1].Right}}}
	resolved, err := previewParallel(ctx, root, tree.Path, r)
	if err != nil || !strings.Contains(resolved.Patch, "+auto") || !strings.Contains(resolved.Patch, "+task-end") || strings.Contains(resolved.Patch, "+task\n") {
		t.Fatal(err, resolved)
	}
	if err = os.Remove(filepath.Join(tree.Path, "src/base.go")); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, root, "src/base.go", "changed")
	p, err = inspectParallel(ctx, root, tree.Path)
	if err != nil || len(p.Conflicts) != 2 || p.Conflicts[0].Path != "src/base.go" || p.Conflicts[0].Issue == "" {
		t.Fatal(err, p)
	}
	r.Stamp = p.Stamp
	r.Results["src/base.go"] = []string{"unsafe"}
	if _, err = previewParallel(ctx, root, tree.Path, r); err == nil {
		t.Fatal("不能用文本片段覆盖删除冲突")
	}
}

// TestParallelConflictBatch 覆盖同批多文件、中文路径、重复对象和二进制冲突。
func TestParallelConflictBatch(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	tree, err := newParallelTree(root, 52)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go", "目录/中文 文件.go"} {
		writePreviewFixture(t, root, name, "main\n")
		writePreviewFixture(t, tree.Path, name, "task\n")
	}
	writePreviewFixture(t, root, "blob.bin", "main\x00")
	writePreviewFixture(t, tree.Path, "blob.bin", "task\x00")
	p, e := inspectParallel(t.Context(), root, tree.Path)
	if e != nil || len(p.Conflicts) != 9 {
		t.Fatal(e, p.Blocked)
	}
	for _, c := range p.Conflicts {
		if c.Path == "blob.bin" {
			if c.Issue == "" {
				t.Fatal("二进制冲突不可直接编辑")
			}
		} else if len(c.Blocks) != 1 || c.Blocks[0].Left != "main\n" || c.Blocks[0].Right != "task\n" {
			t.Fatal(c)
		}
	}
}

// TestParallelOrvixBuild 验证仅本项目的已知产物可随工作树清理。
func TestParallelOrvixBuild(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	ctx := t.Context()
	writePreviewFixture(t, root, ".gitignore", "build/\nworkbench/assets/ui.css\nworkbench/assets/ui.js\n")
	writePreviewFixture(t, root, "workbench/assets/index.html", "<html>")
	writePreviewFixture(t, root, "go.mod", "module orvix\r\n")
	commitParallelFixture(t, root)
	tree, err := newParallelTree(root, 11)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"workbench/assets/ui.css", "workbench/assets/ui.js", "build/Orvix.exe", "build/WebView2Loader.dll", "build/run/Orvix.exe", "build/run/WebView2Loader.dll"} {
		writePreviewFixture(t, tree.Path, name, "generated")
	}
	writePreviewFixture(t, tree.Path, "task.txt", "task")
	p, err := prepareApplication(ctx, root, tree.Path)
	defer p.patch.close()
	if err != nil || p.Blocked != "" {
		t.Fatal(p.Blocked, err)
	}
	if err = applyPatch(ctx, root, p.patch); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "build/run/private.txt", "keep")
	if err = clearAppliedTree(ctx, root, tree, p); err == nil || !strings.Contains(err.Error(), "build/run/private.txt") {
		t.Fatal("未保护构建目录内新增文件", err)
	}
	if err = os.Remove(filepath.Join(tree.Path, "build/run/private.txt")); err != nil {
		t.Fatal(err)
	}
	if err = clearAppliedTree(ctx, root, tree, p); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, root, "go.mod", "module other\n")
	writePreviewFixture(t, root, "build/Orvix.exe", "keep")
	writePreviewFixture(t, root, "workbench/assets/ui.js", "keep")
	notice, err := parallelIgnoredNotice(ctx, root)
	if err != nil || !strings.Contains(notice, "build/") || !strings.Contains(notice, "workbench/assets/ui.js") {
		t.Fatal("未保护其他项目同名路径", notice, err)
	}
}

// TestParallelRetainAndRetry 验证忽略文件只阻止清理，重试不会覆盖主目录后续修改。
func TestParallelRetainAndRetry(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	writePreviewFixture(t, root, ".gitignore", ".env\n")
	commitParallelFixture(t, root)
	tree, err := newParallelTree(root, 12)
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"p": root}
	s := &chatSession{ID: 12, Project: "p", Dir: tree.Path, WorktreeDir: tree.Path, ProjectRoot: root, Parallel: tree, Status: "已完成"}
	history := &chatSession{ID: 13, Project: "p", Dir: tree.Path, WorktreeDir: tree.Path, ProjectRoot: root, Status: "已归档"}
	reader := &chatSession{ID: 14, Dir: root, Status: "进行中"}
	store := &chatStore{items: []*chatSession{s, history, reader}}
	writePreviewFixture(t, tree.Path, ".env", "private")
	writePreviewFixture(t, tree.Path, "task.txt", "first")
	p, err := inspectParallel(t.Context(), root, tree.Path)
	if err != nil || p.Blocked != "" || !strings.Contains(p.Retain, ".env") {
		t.Fatal(p, err)
	}
	writePreviewFixture(t, root, "other.txt", "unrelated")
	cmd := chatCommand{Action: "applyTree", ID: s.ID, Request: agentRequest{Project: "p", WorktreeDir: root}}
	if result := store.applyTreeNow(cmd, dirs); result.err == nil {
		t.Fatal("未拦截错误的工作树目录")
	}
	cmd.Request.WorktreeDir = tree.Path
	if result := store.applyTreeNow(cmd, dirs); result.err != nil || result.Files != 1 || !strings.Contains(result.Retained, ".env") {
		t.Fatal(result)
	}
	if !s.TreeApplied || s.Parallel == nil || !strings.Contains(s.TreeIssue, ".env") {
		t.Fatal(s.TreeIssue)
	}
	for name, want := range map[string]string{filepath.Join(root, "task.txt"): "first", filepath.Join(tree.Path, ".env"): "private", filepath.Join(tree.Path, "task.txt"): "first"} {
		if b, e := os.ReadFile(name); e != nil || string(b) != want {
			t.Fatal(name, e)
		}
	}
	if _, e := os.Stat(filepath.Join(root, ".env")); !os.IsNotExist(e) {
		t.Fatal("配置进入主目录")
	}
	writePreviewFixture(t, root, "task.txt", "later")
	if err = os.Remove(filepath.Join(tree.Path, ".env")); err != nil {
		t.Fatal(err)
	}
	p, err = inspectParallel(t.Context(), root, tree.Path)
	if err != nil || p.Patch != "" || p.Blocked != "" || p.Retain != "" {
		t.Fatal(p, err)
	}
	if result := store.applyTreeNow(cmd, dirs); result.err != nil || result.Files != 0 || result.Retained != "" {
		t.Fatal(result)
	}
	if validDir(tree.Path) || history.Status != "已归档" || history.Dir != root {
		t.Fatal("未释放历史会话")
	}
	if b, e := os.ReadFile(filepath.Join(root, "task.txt")); e != nil || string(b) != "later" {
		t.Fatal("重复应用", e)
	}
}

// TestParallelStageMatch 验证部分暂存受保护，其他路径未暂存不影响应用。
func TestParallelStageMatch(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	tree, err := newParallelTree(root, 15)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	writePreviewFixture(t, tree.Path, "task.txt", "staged\n")
	if _, err = runGit(ctx, tree.Path, "add", "task.txt"); err != nil {
		t.Fatal(err)
	}
	writePreviewFixture(t, tree.Path, "task.txt", "edited\n")
	p, err := inspectParallel(ctx, root, tree.Path)
	if err != nil || !strings.Contains(p.Blocked, "task.txt") {
		t.Fatal(p, err)
	}
	writePreviewFixture(t, tree.Path, "task.txt", "staged\n")
	writePreviewFixture(t, tree.Path, "other.txt", "other")
	p, err = inspectParallel(ctx, root, tree.Path)
	if err != nil || p.Blocked != "" {
		t.Fatal(p, err)
	}
	s := &chatSession{ID: 15, Project: "p", Dir: tree.Path, WorktreeDir: tree.Path, ProjectRoot: root, Parallel: tree, Status: "已完成"}
	store := &chatStore{items: []*chatSession{s}}
	if err = store.finishParallel(s, map[string]string{"p": root}, p.Stamp); err != nil {
		t.Fatal(err)
	}
	if validDir(tree.Path) {
		t.Fatal("工作树未清理")
	}
	if raw, e := runGit(ctx, root, "diff", "--cached"); e != nil || len(raw) > 0 {
		t.Fatal("主目录暂存区变化", e)
	}
	for _, name := range []string{"task.txt", "other.txt"} {
		if _, e := os.Stat(filepath.Join(root, name)); e != nil {
			t.Fatal(e)
		}
	}
}

func TestParallelSmartRouting(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	writePreviewFixture(t, root, "dirty.txt", "local")
	store := &chatStore{jobs: agentSessions{}}
	for i, write := range []bool{false, true, false, true} {
		cmd := chatCommand{Action: "send", ID: i + 1, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", Write: write, DevelopmentMode: "smart"}}
		if err := store.handle(cmd, map[string]string{"p": root}); err != nil {
			t.Fatal(err)
		}
		if (store.find(i+1).Parallel != nil) != (i == 3) {
			t.Fatalf("第 %d 个会话目录错误", i+1)
		}
	}
}

// 在创建工作树前固定换行策略，避免 Windows 自动转换测试数据。
func TestParallelLargePatch(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	writePreviewFixture(t, root, ".gitattributes", "*.txt -text\n")
	commitParallelFixture(t, root)
	data := strings.Repeat("large line\n", 650000)
	writePreviewFixture(t, root, "large.txt", data)
	tr, err := newParallelTree(root, 21)
	if err != nil {
		t.Fatal(err)
	}
	if b, e := os.ReadFile(filepath.Join(tr.Path, "large.txt")); e != nil || string(b) != data {
		t.Fatal("复制不完整", e)
	}
	writePreviewFixture(t, tr.Path, "second.txt", data)
	p, err := inspectParallel(t.Context(), root, tr.Path)
	if err != nil || p.Stamp == "" || !strings.Contains(p.Patch, "预览仅显示") {
		t.Fatal("预览失败", err)
	}
	app, err := prepareApplication(t.Context(), root, tr.Path)
	defer app.patch.close()
	if err != nil || app.Stamp != p.Stamp {
		t.Fatal("预览指纹不符", err)
	}
	if err = applyPatch(t.Context(), root, app.patch); err != nil {
		t.Fatal(err)
	}
	if b, e := os.ReadFile(filepath.Join(root, "second.txt")); e != nil || string(b) != data {
		t.Fatal("应用不完整", e)
	}
	if err = clearAppliedTree(t.Context(), root, tr, app); err != nil {
		t.Fatal(err)
	}
}

func TestParallelCancelAndFallback(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	cmd := chatCommand{ID: 17, SendID: 44, Action: "send", Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", Write: true, DevelopmentMode: "parallel"}}
	cmd.treeProgress = func(stage string) {
		if stage == "记录主目录快照" {
			cancel, ok := treeCancels.Load(treeSend{17, 44})
			if !ok {
				t.Fatal("缺少取消入口")
			}
			cancel.(context.CancelFunc)()
		}
	}
	store := &chatStore{jobs: agentSessions{}}
	dirs := map[string]string{"p": root}
	if err := store.handle(cmd, dirs); err == nil || !strings.Contains(err.Error(), "已取消") {
		t.Fatal(err)
	}
	trees, err := listGitWorktrees(t.Context(), root)
	if err != nil || len(trees) != 1 || store.find(17) != nil {
		t.Fatal("取消后残留", err)
	}
	cmd.Request.DevelopmentMode = "fallback"
	store.items = []*chatSession{{ID: 1, Project: "p", Dir: root, Write: true, Status: "待确认"}}
	if err = store.handle(cmd, dirs); err == nil || !strings.Contains(err.Error(), "主目录有写入任务") {
		t.Fatal(err)
	}
	store.items[0].Dir = t.TempDir()
	if err = store.handle(cmd, dirs); err != nil || store.find(17).Dir != root {
		t.Fatal(err)
	}
}

func TestParallelInterruptedRecovery(t *testing.T) {
	s := chatSession{Status: "进行中", Parallel: &parallelTree{Path: "tree", Auto: true}, WorktreeDir: "tree"}
	s.recoverInterrupted()
	if s.Status != "失败" || s.TreeIssue == "" || s.WorktreeDir != "tree" || s.Parallel == nil {
		t.Fatal("中断后应保留绑定并提示核对")
	}
}

func TestParallelPendingAttributes(t *testing.T) {
	t.Parallel()
	root := worktreeFixture(t)
	writePreviewFixture(t, root, ".gitattributes", "*.txt -text\n")
	writePreviewFixture(t, root, "pending.txt", "pending\n")
	tree, err := newParallelTree(root, 22)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(tree.Path, "pending.txt"))
	if err != nil || string(data) != "pending\n" {
		t.Fatal("未沿用待提交的换行规则", err)
	}
}
