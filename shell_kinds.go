package main

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

type shellOption struct {
	Key       string
	Label     string
	Available bool
	Path      string
}

// detectShellOptions 从系统目录、安装目录及绝对 PATH 路径查找终端。
func detectShellOptions() []shellOption {
	cmd, _ := resolveComSpec()
	var ps string
	if dir, err := windows.GetSystemDirectory(); err == nil {
		ps = firstProgram(filepath.Join(dir, `WindowsPowerShell\v1.0\powershell.exe`))
	}
	if pwsh := lookupProgram("pwsh.exe"); pwsh != "" {
		ps = pwsh
	}
	bash := firstProgram(filepath.Join(os.Getenv("ProgramFiles"), `Git\bin\bash.exe`), filepath.Join(os.Getenv("LocalAppData"), `Programs\Git\bin\bash.exe`))
	if git := lookupProgram("git.exe"); bash == "" && git != "" {
		bash = firstProgram(filepath.Join(filepath.Dir(git), `..\bin\bash.exe`))
	}
	cmd = firstProgram(cmd)
	return []shellOption{
		{"cmd", "CMD", cmd != "", cmd},
		{"powershell", "PowerShell", ps != "", ps},
		{"gitbash", "Git Bash", bash != "", bash},
	}
}

// resolveShellLaunch 构造交互终端的可执行路径和固定启动参数。
func resolveShellLaunch(kind string) (exe string, cmdLine string, err error) {
	if kind == "" || kind == "cmd" {
		cmd, e := resolveComSpec()
		if e != nil {
			return "", "", fmt.Errorf("无法定位命令提示符：%w", e)
		}
		if firstProgram(cmd) == "" {
			return "", "", fmt.Errorf("命令提示符不可用")
		}
		return cmd, "cmd.exe /d /q /k chcp 65001 >nul", nil
	}
	for _, opt := range detectShellOptions() {
		if opt.Key != kind {
			continue
		}
		if !opt.Available {
			return "", "", fmt.Errorf("%s 未安装或不可用", opt.Label)
		}
		if kind == "powershell" {
			return opt.Path, fmt.Sprintf(`"%s" -NoLogo -NoProfile -NoExit -Command "[Console]::OutputEncoding=[Text.Encoding]::UTF8; [Console]::InputEncoding=[Text.Encoding]::UTF8"`, filepath.Base(opt.Path)), nil
		}
		return opt.Path, `"bash.exe" --login -i`, nil
	}
	return "", "", fmt.Errorf("未知终端类型 %q", kind)
}
