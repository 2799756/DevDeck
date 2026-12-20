package main

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// hideGit 后台预览不创建或弹出控制台窗口。
func hideGit(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
