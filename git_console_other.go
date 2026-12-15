//go:build !windows

package main

import "os/exec"

// hideGit 非 Windows 测试环境无控制台窗口配置。
func hideGit(*exec.Cmd) {}
