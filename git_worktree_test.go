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

// TestGitRemoteOrBatch 验证批量操作和冲突标记拦截。
func TestGitRemoteOrBatch(t *testing.T) {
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
