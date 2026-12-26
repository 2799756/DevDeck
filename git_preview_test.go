package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 写入期间允许收起预览，不取消已确认的操作。
func TestCloseReviewDuringWrite(t *testing.T) {
	cancelled := false
	c := reviewController{writing: true, cancel: func() { cancelled = true }}
	p := workspacePacket{Review: &reviewView{Busy: true}}
	c.handle(&p, nil, chatCommand{Action: "closeReview"}, nil)
	if p.Review != nil || !c.writing || cancelled || c.serial != 0 {
		t.Fatal("关闭弹窗应保留正在执行的 Git 写入")
	}
}

// TestGitPreviewCache 在临时仓库验证命中、修改、暂存、手动刷新及关闭。
func TestGitPreviewCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		if _, err := runGit(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("a", "one")
	write("b", "two")
	git("add", "a", "b")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "initial")
	write("a", "red")
	write("b", "blue")
	req := reviewRequest{Project: "p", Mode: "work"}
	first := previewGit(t.Context(), dir, req, 1, nil)
	if first.Path != "a" || first.cache == nil || !first.cache.valid() || first.Git == nil {
		t.Fatal("首次预览失败", first.Message)
	}
	req.Path, req.FileOnly = "b", true
	b := previewGit(t.Context(), dir, req, 1, &first)
	if b.Git == nil || b.Git.Version != first.Git.Version || !strings.Contains(b.Patch, "+blue") || len(b.cache.entries) != 2 {
		t.Fatal("未复用清单")
	}
	if fresh := inspectReview(t.Context(), dir, req, 1, nil); fresh.Git.Stamp != b.Git.Stamp {
		t.Fatal("单文件摘要不一致")
	}
	req.Path = "a"
	// 取消上下文禁止新 Git 进程，仍应能命中首个预览。
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	hit := previewGit(ctx, dir, req, 1, &b)
	if hit.Patch != first.Patch || hit.Files[0] != first.Files[0] {
		t.Fatal("缓存未命中或行数丢失")
	}
	write("a", "tan")
	changed := previewGit(t.Context(), dir, req, 1, &hit)
	if !strings.Contains(changed.Patch, "+tan") {
		t.Fatal("同长度修改未失效")
	}
	write("c", "new")
	req.FileOnly = false
	refreshed := previewGit(t.Context(), dir, req, 1, &changed)
	if len(refreshed.Files) != 3 || len(refreshed.cache.entries) != 1 {
		t.Fatal("手动刷新未重建清单")
	}
	git("add", "b")
	req.FileOnly = true
	staged := previewGit(t.Context(), dir, req, 1, &refreshed)
	if len(staged.Files) != 2 {
		t.Fatal("暂存后清单未失效")
	}
	req.Mode, req.Path = "index", "b"
	index := previewGit(t.Context(), dir, req, 1, &staged)
	if !strings.Contains(index.Patch, "+blue") {
		t.Fatal("暂存区差异错误")
	}
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "second")
	if index.cache.valid() {
		t.Fatal("提交后仍命中旧缓存")
	}
	p := workspacePacket{Review: &index}
	var controller reviewController
	controller.close(&p)
	if p.Review != nil {
		t.Fatal("关闭未释放预览")
	}
}

// 刷新清单后再次命中未跟踪文件的缓存，增删行数不能回到未知。
func TestGitPreviewUntrackedRefresh(t *testing.T) {
	dir := worktreeFixture(t)
	writePreviewFixture(t, dir, "新文件.go", "package main\n// 说明\n")
	req := reviewRequest{Project: "p", Mode: "work", Path: "新文件.go"}
	first := previewGit(t.Context(), dir, req, 1, nil)
	if len(first.Files) != 1 || !first.Files[0].Counted || first.Files[0].Added != 2 {
		t.Fatal(first.Files, first.Message)
	}
	req.base = first.Files
	next := previewGit(t.Context(), dir, req, 1, &first)
	if len(next.Files) != 1 || next.Files[0] != first.Files[0] || next.Patch != first.Patch {
		t.Fatal(next.Files, next.Message)
	}
}

// TestReviewWorkspaceUpdate 验证设置刷新不会打断读取，项目迁移时仍取消预览。
func TestReviewWorkspaceUpdate(t *testing.T) {
	state := workspaceState{dirs: map[string]string{"p": t.TempDir()}}
	p := workspacePacket{State: state, Selected: 7, Review: &reviewView{Project: "p", Session: 7, Busy: true}}
	var c reviewController
	c.onWorkspaceUpdate(&p, state)
	if p.Review == nil || c.serial != 0 {
		t.Fatal("设置刷新打断了 Git 预览")
	}
	c.onWorkspaceUpdate(&p, workspaceState{dirs: map[string]string{"p": t.TempDir()}})
	if p.Review != nil || c.serial == 0 {
		t.Fatal("目录变化后仍保留旧预览")
	}
}

// TestGitPreviewLimits 验证最近使用顺序、条目数和差异正文上限。
func TestGitPreviewLimits(t *testing.T) {
	var c gitPreviewCache
	for _, name := range strings.Split("abcdefghijk", "") {
		c.remember(cachedPatch{path: name, patch: "x"})
	}
	if len(c.entries) != 10 || c.entries[9].path != "b" {
		t.Fatal("未淘汰最早条目")
	}
	c.remember(c.entries[9])
	if c.entries[0].path != "b" || len(c.entries) != 10 {
		t.Fatal("最近使用顺序错误")
	}
	for _, name := range strings.Split("abcdefghi", "") {
		c.remember(cachedPatch{path: name, patch: strings.Repeat("x", 512<<10)})
	}
	c.remember(cachedPatch{path: "large", patch: strings.Repeat("x", 513<<10)})
	if len(c.entries) != 8 || c.entries[0].path != "i" {
		t.Fatal("容量限制失效")
	}
}
