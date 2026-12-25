package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultOpener 验证普通目录、前端、Java 混合工程、全局默认与项目覆盖。
func TestDefaultOpener(t *testing.T) {
	old := currentSettings()
	defer storeSettings(old)
	storeSettings(defaultGlobalSettings())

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
	s := defaultGlobalSettings()
	s.General.DefaultOpener = "code"
	storeSettings(s)
	if defaultOpener(p) != "code" {
		t.Fatal("未应用全局默认打开工具")
	}
	p.Opener = "fork"
	if defaultOpener(p) != "fork" {
		t.Fatal("未保留项目手动选择")
	}
}
