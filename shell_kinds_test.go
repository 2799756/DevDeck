package main

import (
	"path/filepath"
	"testing"
)

// TestShellOptions 验证终端顺序、绝对路径和启动命令。
func TestShellOptions(t *testing.T) {
	opts := detectShellOptions()
	if len(opts) != 3 || !opts[0].Available {
		t.Fatal(opts)
	}
	for i, key := range []string{"cmd", "powershell", "gitbash"} {
		opt := opts[i]
		if opt.Key != key || opt.Label == "" || opt.Available != (opt.Path != "") {
			t.Fatal(opt)
		}
		exe, line, err := resolveShellLaunch(key)
		if !opt.Available {
			if err == nil || exe != "" || line != "" {
				t.Errorf("不可用终端 %s", key)
			}
			continue
		}
		want := []string{"cmd.exe /d /q /k chcp 65001 >nul", `"` + filepath.Base(exe) + `" -NoLogo -NoProfile -NoExit -Command "[Console]::OutputEncoding=[Text.Encoding]::UTF8; [Console]::InputEncoding=[Text.Encoding]::UTF8"`, `"bash.exe" --login -i`}[i]
		if err != nil || !filepath.IsAbs(exe) || firstProgram(exe) != opt.Path || line != want {
			t.Errorf("%s: %q %q %v", key, exe, line, err)
		}
	}
	if exe, line, err := resolveShellLaunch(""); err != nil || exe != opts[0].Path || line != "cmd.exe /d /q /k chcp 65001 >nul" {
		t.Fatal(exe, line, err)
	}
	if _, _, err := resolveShellLaunch("unknown"); err == nil {
		t.Error("接受未知终端")
	}
}

// TestShellUnavailable 验证缺失 Git Bash 时禁止回退到其他终端。
func TestShellUnavailable(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ProgramFiles", "LocalAppData", "PATH"} {
		t.Setenv(name, dir)
	}
	if _, _, err := resolveShellLaunch("gitbash"); err == nil {
		t.Error("未安装 Git Bash")
	}
}
