package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestCaptureTreeBatches 验证跨批次、尾批、二进制跳过及取消处理。
func TestCaptureTreeBatches(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 19; i++ {
		name := fmt.Sprintf("file%02d.go", i)
		body := name
		if i == 5 {
			body = "\x00"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tree := captureTree(t.Context(), dir)
	if tree.problem != "" || len(tree.files) != 18 || tree.limited != 1 || !tree.skipped["file05.go"] || tree.bytes != 18*len("file00.go") {
		t.Fatal(tree.problem, len(tree.files), tree.limited, tree.skipped, tree.bytes)
	}
	for path, img := range tree.files {
		if string(img.data) != path {
			t.Fatal("文件内容错位", path)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if captureTree(ctx, dir).problem == "" {
		t.Fatal("已取消快照不能用于撤销")
	}
}

// TestMultiRoundCheckpoints 验证检查点淘汰、归属和跨轮文件冲突保护。
func TestMultiRoundCheckpoints(t *testing.T) {
	dir := t.TempDir()
	q := agentRequest{ID: 1, Project: "p"}
	var s chatStore
	defer func() {
		for _, r := range s.rounds {
			r.discard()
		}
	}()
	before := boundedTree(t.Context(), dir)
	write := func(name, body string) *roundChanges {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		after := boundedTree(t.Context(), dir)
		r := compareRound(dir, q, before, after)
		if len(r.files) != 1 || r.files[name] == nil {
			t.Fatal(r.notice, r.roundPaths())
		}
		r.files[name].verified = true
		s.rounds = keepRound(s.rounds, r)
		before = after
		return r
	}
	first := write("a", "one")
	write("b", "other")
	older := s.findRoundByID(1, "p", dir, first.id)
	if first.id == "" || older != first || s.findRoundByID(2, "p", dir, first.id) != nil {
		t.Fatal("检查点归属错误")
	}
	if err := older.restoreFile("a"); err != nil {
		t.Fatal(err)
	}
	if items := s.listCheckpoints(1, "p", dir); len(items) != 2 || items[1].Undone != 1 {
		t.Fatal(items)
	}
	if err := older.restoreFile("a"); err != nil {
		t.Fatal(err)
	}
	write("a", "two")
	if root, err := older.checkCurrent("a"); err == nil {
		root.Close()
		t.Fatal("未阻止覆盖后续编辑")
	}
	for i := 3; i < 9; i++ {
		write("b", strings.Repeat("x", i))
	}
	items := s.listCheckpoints(1, "p", dir)
	if len(items) != 8 || len(s.rounds) != 8 || s.findRoundByID(1, "p", dir, first.id) != nil || s.findRoundByID(1, "p", dir, "") != s.rounds[0] {
		t.Fatal(items)
	}
	for i, item := range items {
		r := s.rounds[i]
		if item.ID != r.id || item.At != r.at || item.Files != 1 || item.Undone != 0 || s.findRoundByID(1, "p", dir, item.ID) != r {
			t.Fatal(item)
		}
	}
	if first.cache != "" {
		if _, err := os.Stat(first.cache); !os.IsNotExist(err) {
			t.Fatal("旧检查点未清理", err)
		}
	}
	var rounds []*roundChanges
	for i := range 25 {
		rounds = keepRound(rounds, &roundChanges{session: i, size: 1 << 20})
	}
	if len(rounds) != 24 || rounds[23].session != 1 {
		t.Fatal("全局数量限制失效")
	}
	rounds = keepRound(rounds, &roundChanges{session: 25, size: 62 << 20})
	if len(rounds) != 3 || rounds[2].session != 23 {
		t.Fatal("全局容量限制失效")
	}
}

// TestRoundReversal 用临时目录验证新增、删除、修改、空文件和多字节路径的撤销及重做。
func TestRoundReversal(t *testing.T) {
	dir := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("中文 a.go", "local edits\nkeep\n")
	write("old", "old")
	write("secret.env", "abc")
	write("binary", "\x00\x01")
	write("large", strings.Repeat("x", maxReviewFile+1))
	before := boundedTree(t.Context(), dir)
	write("中文 a.go", "local edits\nnew\n")
	write("new", "added")
	write("empty", "")
	write("binary", "\x00\x02")
	write("secret.env", "new secret")
	if err := os.Remove(filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	v := compareRound(dir, agentRequest{ID: 1}, before, boundedTree(t.Context(), dir))
	if len(v.files) != 4 {
		t.Fatal(v.roundPaths(), v.notice)
	}
	for _, path := range v.roundPaths() {
		v.files[path].verified = true
		preview := inspectReview(t.Context(), dir, reviewRequest{Path: path, Mode: "round"}, 1, v)
		if preview.Token == "" {
			t.Fatal(path, preview.Message)
		}
		if path == "中文 a.go" && (!strings.Contains(preview.Patch, "-keep") || !strings.Contains(preview.Patch, "+new")) {
			t.Fatal(preview.Patch)
		}
		for _, expected := range []fileImage{v.files[path].before, v.files[path].after} {
			if err := v.restoreFile(path); err != nil {
				t.Fatal(path, err)
			}
			data, err := os.ReadFile(filepath.Join(dir, path))
			if expected.present != (err == nil) || string(data) != string(expected.data) {
				t.Fatal(path, string(data), err)
			}
		}
	}
	write("new", "newer user edit")
	if v.restoreFile("new") == nil {
		t.Fatal("覆盖了后续修改")
	}
	if v.restoreFile("../outside") == nil {
		t.Fatal("越界路径被接受")
	}
}

// TestReviewSymlink 防止替换父目录时跟随链接写入外部路径。
func TestReviewSymlink(t *testing.T) {
	d := t.TempDir()
	dir := filepath.Join(d, "sub")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	a := boundedTree(t.Context(), d)
	if e := os.WriteFile(filepath.Join(dir, "a"), []byte("x"), 0600); e != nil {
		t.Fatal(e)
	}
	v := compareRound(d, agentRequest{}, a, boundedTree(t.Context(), d))
	v.files["sub/a"].verified = true
	outside := filepath.Join(t.TempDir(), "copy")
	if e := os.Rename(dir, outside); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, dir); e != nil {
		t.Skip(e)
	}
	if v.restoreFile("sub/a") == nil {
		t.Fatal("链接替换后允许撤销")
	}
	if _, err := os.Stat(filepath.Join(outside, "a")); err != nil {
		t.Fatal(err)
	}
}

// TestLiveReadOnlyDiff 只读取当前仓库的变更，拒绝清单外的路径。
func TestLiveReadOnlyDiff(t *testing.T) {
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("未安装 Git")
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Skip("无仓库")
	}
	for _, mode := range []string{"work", "index"} {
		list, err := gitFiles(context.Background(), dir, mode)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			continue
		}
		r := inspectReview(t.Context(), dir, reviewRequest{Mode: mode, Path: list[0].Path}, 1, nil)
		if r.Token != "" || r.Path != list[0].Path || r.Message != "" {
			t.Fatal(mode, r.Message)
		}
		r = inspectReview(t.Context(), dir, reviewRequest{Mode: mode, Path: "../outside"}, 1, nil)
		if r.Patch != "" || r.Token != "" {
			t.Fatal("越界预览")
		}
	}
}

// TestMissingParentAndRedoConflict 删除目录后恢复文件，重做前拒绝覆盖后续编辑。
func TestMissingParentAndRedoConflict(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "part")
	if e := os.Mkdir(nested, 0700); e != nil {
		t.Fatal(e)
	}
	name := filepath.Join(nested, "a")
	if e := os.WriteFile(name, []byte("draft"), 0600); e != nil {
		t.Fatal(e)
	}
	a := boundedTree(t.Context(), dir)
	if e := os.RemoveAll(nested); e != nil {
		t.Fatal(e)
	}
	v := compareRound(dir, agentRequest{}, a, boundedTree(t.Context(), dir))
	v.files["part/a"].verified = true
	if e := v.restoreFile("part/a"); e != nil {
		t.Fatal(e)
	}
	if data, e := os.ReadFile(name); e != nil || string(data) != "draft" {
		t.Fatal(e)
	}
	if err := os.WriteFile(name, []byte("new manual edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if v.restoreFile("part/a") == nil {
		t.Fatal("重做覆盖了后续编辑")
	}
}

// TestReviewPrivacy 拒绝外部和常见凭据路径；无论文件名如何均按字面量处理。
func TestReviewPrivacy(t *testing.T) {
	for _, s := range []string{"../foo", "a/../b", "/tmp/data", "C:/data", "x:secret", "x/.GIT/config", "project/.env.local", "a.key", "secret.pem", "a\\b", "config/.npmrc"} {
		if reviewable(s) {
			t.Fatal(s)
		}
	}
	if !reviewable("前端/带 空格[1].ts") {
		t.Fatal("合法路径被过滤")
	}
}

// TestMixedEditsPreventUndo 验证上报补丁以外的人工编辑阻止撤销。
func TestMixedEditsPreventUndo(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a\nb\nc\n")
	before := boundedTree(t.Context(), dir)
	write("a\nB\nmanual\n")
	round := compareRound(dir, agentRequest{}, before, boundedTree(t.Context(), dir))
	verify, report := changeReports(dir)
	c := reportedChange{Path: path, Diff: "@@ -2 +2 @@\n-b\n+B\n"}
	c.Kind.Type = "update"
	report([]reportedChange{c})
	p := round.files["a"]
	p.verified = verify("a", p)
	if p.verified || round.restoreFile("a") == nil {
		t.Fatal("不应覆盖手动修改")
	}
	write("a\nB\nc\n")
	round = compareRound(dir, agentRequest{}, before, boundedTree(t.Context(), dir))
	p = round.files["a"]
	p.verified = verify("a", p)
	if err := round.restoreFile("a"); err != nil {
		t.Fatal(err)
	}
	report([]reportedChange{c})
	if verify("a", p) {
		t.Fatal("重复上报未降级")
	}
	if !matchesPatch("a\nb\nc\n", "x\na\nc\n", "@@ -0,0 +1 @@\n+x\n@@ -2 +2,0 @@\n-b\n") {
		t.Fatal("多段补丁")
	}
}

// TestTrimReviewPatch 验证行数截断和多字节字符边界。
func TestTrimReviewPatch(t *testing.T) {
	lines := strings.Repeat("x\n", 6000)
	if got := trimReviewPatch(lines + "more\n"); got != lines[:len(lines)-1] {
		t.Fatal("行数截断错误")
	}
	prefix := strings.Repeat("x", (512<<10)-1)
	if got := trimReviewPatch(prefix + "中"); got != prefix {
		t.Fatal("截断留下不完整字符")
	}
}
