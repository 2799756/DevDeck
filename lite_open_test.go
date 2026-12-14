package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultOpener 验证普通目录、前端、Java 混合工程和用户覆盖。
func TestDefaultOpener(t *testing.T) {
	p := Project{Dir: t.TempDir()}
	if defaultOpener(p) != "folder" {
		t.Fatal("普通目录应打开文件夹")
	}
	for _, item := range []struct{ name, key string }{{"package.json", "code"}, {"pom.xml", "idea"}} {
		if err := os.WriteFile(filepath.Join(p.Dir, item.name), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if defaultOpener(p) != item.key {
			t.Fatal(item.name)
		}
	}
	p.Opener = "t3"
	if defaultOpener(p) != "t3" {
		t.Fatal("未保留手动选择")
	}
}
