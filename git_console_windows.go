package main

import (
	"os/exec"
	"syscall"
)

// hideGit 后台预览不弹出控制台窗口。
func hideGit(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
