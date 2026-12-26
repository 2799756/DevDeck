package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// worktreeFixture 只在临时仓库生成初始提交。
func worktreeFixture(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未安装 Git")
	}
	d := t.TempDir()
	writePreviewFixture(t, d, "src/base.go", "base\n")
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=NUL", "commit", "-m", "initial"}} {
		if _, err := runGit(t.Context(), d, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	return d
}

// TestGitWorktree 检查新增、主树保护、脏目录保护及安全移除。
func TestGitWorktree(t *testing.T) {
	t.Parallel()
	d := worktreeFixture(t)
	ctx := t.Context()
	target := filepath.Join(t.TempDir(), "中文 tree")
	for _, p := range []string{d, "relative", filepath.Join(d, ".git", "bad")} {
		if _, err := createGitWorktree(ctx, d, p, "feature", true); err == nil {
			t.Fatal(p)
		}
	}
	if _, err := createGitWorktree(ctx, d, target, "-bad", true); err == nil {
		t.Fatal("接受无效分支")
	}
	w, err := createGitWorktree(ctx, d, target, "feature", true)
	if err != nil || w.IsMain || w.Branch != "feature" || w.Head == "" {
		t.Fatal(w, err)
	}
	trees, err := listGitWorktrees(ctx, d)
	if err != nil || len(trees) != 2 || !trees[0].IsMain {
		t.Fatal(trees, err)
	}
	if removeGitWorktree(ctx, d, d) == nil {
		t.Fatal("允许移除主树")
	}
	writePreviewFixture(t, target, "extra", "dirty")
	if removeGitWorktree(ctx, d, target) == nil {
		t.Fatal("允许移除脏工作树")
	}
	if err := os.Remove(filepath.Join(target, "extra")); err != nil {
		t.Fatal(err)
	}
	if err := removeGitWorktree(ctx, d, target); err != nil {
		t.Fatal(err)
	}
	if _, err := createGitWorktree(ctx, d, target, "feature", false); err != nil {
		t.Fatal(err)
	}
	if err := removeGitWorktree(ctx, d, target); err != nil {
		t.Fatal(err)
	}
}

// TestGitQuickStatus 检查分支、重命名、冲突及未跟踪项。
func TestGitQuickStatus(t *testing.T) {
	t.Parallel()
	s := parseGitQuickStatus("# branch.head main\x00# branch.upstream origin/main\x00# branch.ab +3 -2\x002 R. rest\x00? old\x00u UU N... 1 2 3 4 a b c 中文 路径\x00? new\x00")
	if s.Branch != "main" || s.Upstream != "origin/main" || s.Ahead != 3 || s.Behind != 2 || s.Dirty != 2 || s.Staged != 1 || len(s.Conflicts) != 1 || s.Conflicts[0] != "中文 路径" {
		t.Fatal(s)
	}
	d := worktreeFixture(t)
	writePreviewFixture(t, d, "new", "x")
	s = readGitQuickStatus(t.Context(), d)
	if !s.IsRepo || s.Branch != "main" || s.Dirty != 1 {
		t.Fatal(s)
	}
}

// TestGitAutoFetch 验证后台获取更新落后数且不改变本地文件和 HEAD。
func TestGitAutoFetch(t *testing.T) {
	t.Parallel()
	remote, local := worktreeFixture(t), t.TempDir()
	ctx := t.Context()
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", filepath.ToSlash(remote)}, {"fetch", "origin"}, {"checkout", "-B", "main", "--track", "origin/main"}} {
		if _, err := runGit(ctx, local, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	writePreviewFixture(t, local, "src/base.go", "local\n")
	if _, err := runGit(ctx, remote, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=NUL", "commit", "--allow-empty", "-m", "next"); err != nil {
		t.Fatal(err)
	}
	if _, err := applyGitBatchOrRemote(ctx, local, "autoFetch", ""); err != nil {
		t.Fatal(err)
	}
	s := readGitQuickStatus(ctx, local)
	data, err := os.ReadFile(filepath.Join(local, "src/base.go"))
	if err != nil || string(data) != "local\n" || s.Behind != 1 || s.Ahead != 0 || s.Dirty != 1 {
		t.Fatal(s, err)
	}
}

// TestGitRemoteOrBatch 验证批量操作和冲突标记拦截。
func TestGitRemoteOrBatch(t *testing.T) {
	t.Parallel()
	d := worktreeFixture(t)
	ctx := t.Context()
	p := "src/base.go"
	writePreviewFixture(t, d, p, "<<<<<<< HEAD\n")
	for op, name := range map[string]string{"resolveConflict": p, "discardFile": "src", "unknown": ""} {
		if _, err := applyGitBatchOrRemote(ctx, d, op, name); err == nil {
			t.Fatal(op)
		}
	}
	for _, op := range []string{"stageAll", "unstageAll", "discardFile"} {
		if _, err := applyGitBatchOrRemote(ctx, d, op, p); err != nil {
			t.Fatal(op, err)
		}
		s := readGitQuickStatus(ctx, d)
		if (s.Staged == 1) != (op == "stageAll") || (s.Dirty == 1) != (op == "unstageAll") {
			t.Fatal(op, s)
		}
	}
}

// TestGitQuickStatusPR 检查未安装 CLI 的回退及两种检查格式。
func TestGitQuickStatusPR(t *testing.T) {
	d := t.TempDir()
	t.Setenv("PATH", d)
	if p := readGitPRStatus(t.Context(), d); p.GHAvailable || p.Error != "" {
		t.Fatal(p)
	}
	if _, err := createGitPR(t.Context(), d, " ", "", "", false); err == nil {
		t.Fatal("接受空标题")
	}
	p := parseProjectPR([]byte("{\"number\":7,\"isDraft\":true,\"statusCheckRollup\":[{\"name\":\"unit\",\"conclusion\":\"SUCCESS\"},{\"context\":\"ci\",\"state\":\"FAILURE\",\"targetUrl\":\"link\"}]}"))
	if p.Number != 7 || !p.Draft || len(p.Checks) != 2 || p.Checks[1].URL != "link" || p.ChecksSummary == "" {
		t.Fatal(p)
	}
}

// TestGitConflictEditor 在临时分叉上验证中止、过期保护和解决后暂存。
func TestGitConflictEditor(t *testing.T) {
	t.Parallel()
	d := worktreeFixture(t)
	ctx := t.Context()
	path := "src/base.go"
	// 仅在临时目录操作测试分支。
	git := func(args ...string) {
		if _, err := runGit(ctx, d, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.invalid")
	git("config", "core.hooksPath", "NUL")
	git("config", "commit.gpgSign", "false")
	git("switch", "-c", "other")
	writePreviewFixture(t, d, path, "other\n")
	git("commit", "-am", "other")
	git("switch", "main")
	writePreviewFixture(t, d, path, "main\n")
	git("commit", "-am", "main")
	git("branch", "--set-upstream-to=other")
	for _, op := range []string{"mergeUpstream", "abortMerge", "mergeUpstream"} {
		if _, err := applyGitBatchOrRemote(ctx, d, op, ""); err != nil {
			t.Fatal(op, err)
		}
		if readGitQuickStatus(ctx, d).Merging != (op == "mergeUpstream") {
			t.Fatal(op)
		}
	}
	v, err := gitConflict(ctx, d, path, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	stamp := v["stamp"].(string)
	result := "both\n"
	if _, err = gitConflict(ctx, d, path, "old", &result); err == nil {
		t.Fatal("接受过期版本")
	}
	raw := v["text"].(string)
	if _, err = gitConflict(ctx, d, path, stamp, &raw); err == nil {
		t.Fatal("接受冲突标记")
	}
	writePreviewFixture(t, d, path, "manual\n")
	if _, err = gitConflict(ctx, d, path, stamp, &result); err == nil {
		t.Fatal("覆盖外部修改")
	}
	writePreviewFixture(t, d, path, raw)
	if _, err = gitConflict(ctx, d, path, stamp, &result); err != nil {
		t.Fatal(err)
	}
	s := readGitQuickStatus(ctx, d)
	if len(s.Conflicts) != 0 || s.Staged != 1 {
		t.Fatal(s)
	}
}

func TestGitExecutableRefresh(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "git.exe"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATHEXT", ".exe")
	t.Setenv("PATH", first)
	check := func(dir string) {
		t.Helper()
		if got := gitExecutable(); got != filepath.Join(dir, "git.exe") {
			t.Fatalf("Git 路径未更新: %s", got)
		}
	}
	check(first)
	t.Setenv("PATH", second+";"+first)
	check(second)
	if err := os.Remove(filepath.Join(second, "git.exe")); err != nil {
		t.Fatal(err)
	}
	check(first)
}
