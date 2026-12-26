package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestBrowseLargeDirectory 验证手动浏览不会遗漏补全预算以外的文件。
func TestBrowseLargeDirectory(t *testing.T) {
	dir := t.TempDir()
	for i := range 501 {
		writePreviewFixture(t, dir, strconv.Itoa(i)+".txt", "")
	}
	entries, err := listProjectDir(dir, "")
	if err != nil || len(entries) != 501 {
		t.Fatal(len(entries), err)
	}
}

// writePreviewFixture 在临时目录创建测试文件。
func writePreviewFixture(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

// TestProjectFileStatus 验证子目录、特殊文件名、忽略规则与冲突优先级。
func TestProjectFileStatus(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("未安装 Git")
	}
	dir := t.TempDir()
	writePreviewFixture(t, dir, ".gitignore", "*.tmp\n")
	writePreviewFixture(t, dir, "src/main.go", "before")
	writePreviewFixture(t, dir, "src/clean.go", "same")
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "initial"},
	} {
		if _, err := runGit(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	writePreviewFixture(t, dir, "src/main.go", "after")
	writePreviewFixture(t, dir, "src/新 文件.go", "new")
	writePreviewFixture(t, dir, "src/cache.tmp", "ignored")
	writePreviewFixture(t, dir, "src/added.go", "added")
	if _, err := runGit(t.Context(), dir, "add", "src/added.go"); err != nil {
		t.Fatal(err)
	}
	rows, err := listProjectDir(dir, "src")
	if err != nil {
		t.Fatal(err)
	}
	markProjectFileStatus(t.Context(), filepath.Join(dir, "src"), rows)
	want := map[string]string{"main.go": "已修改", "clean.go": "", "新 文件.go": "未跟踪", "cache.tmp": "已忽略", "added.go": "已添加"}
	if len(rows) != len(want) {
		t.Fatal(rows)
	}
	for _, row := range rows {
		if row.GitStatus != want[row.Name] {
			t.Errorf("%s: got %q, want %q", row.Name, row.GitStatus, want[row.Name])
		}
	}
	for _, code := range []string{"DD", "AU", "UD", "UA", "DU", "AA", "UU"} {
		if projectFileGitStatus(code) != "冲突" {
			t.Error(code)
		}
	}
}

// 同一层的文件名总长度超过 Windows 命令行上限时，首尾文件均应有状态。
func TestProjectFileStatusLongArguments(t *testing.T) {
	dir := worktreeFixture(t)
	for i := range 320 {
		name := strconv.Itoa(i) + " " + strings.Repeat("a", 108) + ".go"
		writePreviewFixture(t, dir, "src/"+name, "package main")
	}
	rows, err := listProjectDir(dir, "src")
	if err != nil || len(rows) != 321 {
		t.Fatal(err, len(rows))
	}
	markProjectFileStatus(t.Context(), filepath.Join(dir, "src"), rows)
	for _, row := range rows {
		if row.Name != "base.go" && row.GitStatus != "未跟踪" {
			t.Fatal(row.Name, row.GitStatus)
		}
	}
}

// TestListProjectDir 检查分层、排序及敏感路径过滤。
func TestListProjectDir(t *testing.T) {
	d := t.TempDir()
	for _, p := range []string{"z/a.go", "b", "a", ".env", ".git/config", "node_modules/x", "x.pem"} {
		writePreviewFixture(t, d, p, "ok")
	}
	entries, err := listProjectDir(d, "")
	if err != nil || len(entries) != 3 || !entries[0].IsDir || entries[1].Name != "a" || entries[2].Size != 2 {
		t.Fatal(entries, err)
	}
	entries, err = listProjectDir(d, "z")
	if err != nil || len(entries) != 1 || entries[0].Path != "z/a.go" {
		t.Fatal(entries, err)
	}
	for _, p := range []string{"../", ".git", "node_modules", "a", "z/.."} {
		if _, err := listProjectDir(d, p); err == nil {
			t.Fatal(p)
		}
	}
	if _, err := listProjectDir(".", ""); err == nil {
		t.Fatal("接受相对根目录")
	}
	if os.Symlink(filepath.Join(d, "z"), filepath.Join(d, "link")) == nil {
		if _, err := listProjectDir(d, "link"); err == nil {
			t.Fatal("接受链接")
		}
	}
}

// TestReadProjectFile 验证字符、行数限制和不安全文件拒绝。
func TestReadProjectFile(t *testing.T) {
	d := t.TempDir()
	for _, p := range []string{".env.local", "bad.key", "binary", "large", "missing", "../outside"} {
		switch p {
		case "binary":
			writePreviewFixture(t, d, p, "\x00")
		case "large":
			writePreviewFixture(t, d, p, strings.Repeat("x", maxReviewFile+1))
		case ".env.local", "bad.key":
			writePreviewFixture(t, d, p, "test")
		}
		if _, err := readProjectFilePreview(d, p); err == nil {
			t.Fatal(p)
		}
	}
	writePreviewFixture(t, d, "a", strings.Repeat("中", 90000))
	p, err := readProjectFilePreview(d, "a")
	if err != nil || !p.Truncated || p.Size != 270000 || len(p.Content) != 262143 || !utf8.ValidString(p.Content) {
		t.Fatal(err, p.Size)
	}
	writePreviewFixture(t, d, "a", strings.Repeat("x\n", 4001))
	p, err = readProjectFilePreview(d, "a")
	if err != nil || !p.Truncated || p.Lines != 4001 || len(p.Content) != 8000 {
		t.Fatal(err, p.Lines)
	}
}

// TestMentionCandidates 覆盖普通目录及 Git 忽略规则。
func TestMentionCandidates(t *testing.T) {
	d := t.TempDir()
	writePreviewFixture(t, d, "Src/sub/a.go", "a")
	writePreviewFixture(t, d, "Src/.env", "x")
	writePreviewFixture(t, d, "Src/sub/deep/b.go", "b")
	files, dirs := listProjectMentionCandidates(t.Context(), d, "SRC", 64)
	if !slices.Equal(files, []string{"Src/sub/a.go"}) || !slices.Contains(dirs, "Src/sub") {
		t.Fatal(files, dirs)
	}
	files, _ = listProjectMentionCandidates(t.Context(), d, ".\\Src\\sub\\a", 64)
	if !slices.Equal(files, []string{"Src/sub/a.go"}) {
		t.Fatal("Windows 路径未命中", files)
	}
	d = worktreeFixture(t)
	writePreviewFixture(t, d, "src/new.go", "x")
	writePreviewFixture(t, d, ".gitignore", "src/ignored.go\n")
	writePreviewFixture(t, d, "src/ignored.go", "x")
	files, dirs = listProjectMentionCandidates(t.Context(), d, "src", 64)
	if len(files) != 2 || !slices.Contains(files, "src/new.go") || !slices.Contains(files, "src/base.go") || !slices.Equal(dirs, []string{"src"}) {
		t.Fatal(files, dirs)
	}
}
