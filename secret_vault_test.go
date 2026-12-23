package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestSecretVault 验证加密落盘、重载和删除。
func TestSecretVault(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.dpapi")
	v, err := openSecretVault(file)
	if err != nil {
		t.Fatal(err)
	}
	const key = "fake-secret-value-9876"
	if err = v.update("测试", key, false); err != nil {
		t.Fatal(err)
	}
	if v.update("测试", "another", false) == nil {
		t.Fatal("重复名称覆盖")
	}
	raw, err := os.ReadFile(file)
	if err != nil || bytes.Contains(raw, []byte(key)) {
		t.Fatal("加密存储失败")
	}
	v, err = openSecretVault(file)
	if err != nil || len(v.names()) != 1 {
		t.Fatal("重载失败", err)
	}
	if err = v.update("测试", "", true); err != nil {
		t.Fatal(err)
	}
	v, err = openSecretVault(file)
	if err != nil || len(v.names()) != 0 {
		t.Fatal("删除失败")
	}
	if err = os.WriteFile(file, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = openSecretVault(file); err == nil {
		t.Fatal("应拒绝损坏的文件")
	}
}
