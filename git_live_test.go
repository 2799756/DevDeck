package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGitLivePreview 在临时仓库验证预读、同步命中、自动刷新及停止监听。
func TestGitLivePreview(t *testing.T) {
	if watchGitDirectory == nil {
		t.Skip("需要 Windows 目录通知")
	}
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if _, err := runGit(t.Context(), dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "first")
	p := workspacePacket{Selected: 7, State: workspaceState{dirs: map[string]string{"p": dir}}}
	var c reviewController
	defer c.stopLive()
	queue := make(chan func(), 16)
	dispatch := func(f func()) { queue <- f }
	wait := func(ready func() bool) {
		timeout := time.After(20 * time.Second)
		for !ready() {
			select {
			case f := <-queue:
				f()
			case <-timeout:
				t.Fatal("未收到预期的预览更新")
			}
		}
	}
	cmd := chatCommand{Action: "watchGit", ID: 7, Review: reviewRequest{Mode: "work", Project: "p"}}
	s := &chatStore{}
	c.handle(&p, s, cmd, dispatch)
	wait(func() bool { return c.live.last != nil })
	if p.Review != nil || c.live.last.Git.Recent != nil || c.live.last.Git.Branches != nil {
		t.Fatal("后台预读打开了弹窗或查询了菜单")
	}
	cmd.Action = "review"
	start := time.Now()
	c.handle(&p, s, cmd, dispatch)
	t.Log("从预读缓存返回预览耗时", time.Since(start))
	if p.Review != c.live.last || !strings.Contains(p.Review.Patch, "first") {
		t.Fatal("首次打开没有直接命中预读")
	}
	if len(c.live.refresh) != 0 {
		t.Fatal("短时间重开不应重复扫描")
	}
	write("a.txt", "second")
	write("b.txt", "another")
	wait(func() bool { return len(p.Review.Files) == 2 && strings.Contains(p.Review.Patch, "second") })
	cmd.Action = "closeReview"
	c.handle(&p, s, cmd, dispatch)
	cmd.Action = "review"
	c.handle(&p, s, cmd, dispatch)
	if p.Review == nil || p.Review.Busy || len(p.Review.Files) != 2 {
		t.Fatal("重新打开时丢失缓存")
	}
	cmd.Action = "pauseGit"
	c.handle(&p, s, cmd, dispatch)
	if c.live != nil {
		t.Fatal("隐藏时未停止监听")
	}
}

// TestGitHistoryParents 验证多条提交的字段边界和合并父节点顺序。
func TestGitHistoryParents(t *testing.T) {
	log := []byte("merge\x00abc\x00left right\x00HEAD -> main\x00Test\x002026-12-23\x00merge topic\x00left\x00def\x00\x00\x00Test\x002026-12-22\x00first\x00")
	rows := parseGitHistory(log)
	if len(rows) != 2 || strings.Join(rows[0].Parents, " ") != "left right" || rows[1].ID != "left" || rows[1].Subject != "first" {
		t.Fatalf("提交边界或父节点错误: %+v", rows)
	}
}

// TestGitLiveDetails 只有展开的菜单才读取对应的仓库详情。
func TestGitLiveDetails(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "first"}} {
		if _, err := runGit(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, detail := range []string{"", "branch", "history"} {
		v := inspectReview(t.Context(), dir, reviewRequest{Mode: "work", Detail: detail}, 1, nil)
		if v.Git == nil || (len(v.Git.Branches) > 0) != (detail == "branch") || (len(v.Git.Recent) > 0) != (detail == "history") {
			t.Fatalf("菜单 %q 加载错误: %+v", detail, v.Git)
		}
		if detail == "history" {
			c := v.Git.Recent[0]
			if c.Subject != "first" || c.Author != "Test" || len(c.Parents) != 0 || c.Short == "" || c.ID == c.Short || c.Refs == "" || c.Date == "" {
				t.Fatalf("提交信息错误: %+v", c)
			}
		}
	}
}

// TestGitLiveMerge 验证删除目录、同名前缀及新增文件的增量合并。
func TestGitLiveMerge(t *testing.T) {
	files := mergeGitFiles([]reviewFile{{Path: "src/a"}, {Path: "src2/a"}, {Path: "b"}}, []reviewFile{{Path: "a"}}, []string{"src", "b", "a"})
	if len(files) != 2 || files[0].Path != "a" || files[1].Path != "src2/a" {
		t.Fatal(files)
	}
}
