package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLocalUpdate 验证运行路径、替换失败保留旧版及成功后清理临时文件。
func TestLocalUpdate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "build")
	run := filepath.Join(dir, "run")
	if err := os.MkdirAll(run, 0700); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(run, "DevDeck-Lite.exe")
	src, err := localBuildPath(dst)
	if err != nil || src != filepath.Join(dir, "DevDeck-Lite.exe") {
		t.Fatal(src, err)
	}
	if _, err := localBuildPath(src); err == nil {
		t.Fatal("不应从编译目录直接更新")
	}
	if err := os.WriteFile(dst, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceLocalExe(src, dst); err == nil {
		t.Fatal("缺少新版时应拒绝替换")
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "old" {
		t.Fatal(string(b), err)
	}
	if err := os.WriteFile(src, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replaceLocalExe(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "new" {
		t.Fatal(string(b), err)
	}
	if files, err := os.ReadDir(run); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
}
