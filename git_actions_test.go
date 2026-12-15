package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// BenchmarkGitOpen 测量有本地修改时从分支入口打开完整预览的耗时。
func BenchmarkGitOpen(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0600); err != nil {
		b.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "sample.txt"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial"}} {
		if _, err := runGit(b.Context(), dir, args...); err != nil {
			b.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte("after\n"), 0600); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		v := inspectReview(b.Context(), dir, reviewRequest{Mode: "work"}, 1, nil)
		if v.Git == nil || v.Git.Stamp == "" || v.Patch == "" {
			b.Fatal("预览不完整", v.Message)
		}
	}
}

// TestGitActions 使用无远端的临时仓库验证暂存、过期预览、取消暂存和本地提交。
func TestGitActions(t *testing.T) {
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("未安装 Git")
	}
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) string {
		b, e := runGit(t.Context(), dir, args...)
		if e != nil {
			t.Fatal(args, e)
		}
		return string(b)
	}
	git("init", "-q")
	git("config", "user.name", "DevDeck test")
	git("config", "user.email", "test@example.invalid")
	name := "示例 [1].txt"
	write := func(path, body string) {
		if e := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write(name, "one")
	req := reviewRequest{Mode: "work", Path: name, Op: "stage"}
	preview := func() {
		v := inspectReview(t.Context(), dir, req, 1, nil)
		if v.Git == nil || v.Git.Stamp == "" {
			t.Fatal(v.Message, v.Git)
		}
		req.Stamp = v.Git.Stamp
	}
	apply := func(expected string) {
		if msg := applyGit(t.Context(), dir, req, 1); !strings.Contains(msg, expected) {
			t.Fatal(msg)
		}
	}
	preview()
	write(name, "two")
	apply("过期")
	preview()
	apply("已暂存")
	req.Mode = "index"
	req.Op = "unstage"
	preview()
	apply("已取消")
	if git("ls-files") != "" {
		t.Fatal("暂存区未清空")
	}
	req.Mode = "work"
	req.Op = "stage"
	preview()
	apply("已暂存")
	req.Mode = "index"
	req.Op = "commit"
	req.Subject = "test: 测试"
	preview()
	write(".env", "dummy")
	git("add", "--", ".env")
	apply("过期")
	if v := inspectReview(t.Context(), dir, req, 1, nil); v.Git.CanCommit {
		t.Fatal("包含隐藏文件")
	}
	git("reset", "-q", "--", ".env")
	preview()
	apply("本地提交")
	req.Path = ""
	req.Op = "branch"
	req.Subject = "dev/test"
	if e := os.Remove(filepath.Join(dir, ".env")); e != nil {
		t.Fatal(e)
	}
	preview()
	original := strings.TrimSpace(git("branch", "--show-current"))
	apply("已创建")
	req.Op = "switch"
	req.Subject = original
	preview()
	write("untracked", "new")
	apply("过期")
	if e := os.Remove(filepath.Join(dir, "untracked")); e != nil {
		t.Fatal(e)
	}
	preview()
	apply("已切换")
	if git("show", "HEAD:"+name) != "two" {
		t.Fatal("错误的提交内容")
	}
}
