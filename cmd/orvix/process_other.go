//go:build !unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"
)

func configureChildProcess(cmd *exec.Cmd) {
	// Non-Unix platforms (used for Windows dev/tests) fall back to standard process termination.
}

func terminateProcessGroup(cmd *exec.Cmd, done <-chan struct{}, grace time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if grace <= 0 {
		grace = 500 * time.Millisecond
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}
	_ = cmd.Process.Kill()
}

func checkPrivateDirPermissions(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("目录不可为符号链接：%s", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("路径不是目录：%s", path)
	}
	return nil
}

func checkPrivateFilePermissions(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("文件不可为符号链接：%s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("路径不是普通文件：%s", path)
	}
	return nil
}

func chmodPrivateSocket(path string) error {
	return nil
}

func isExecutableFile(info os.FileInfo) bool {
	return info.Mode().IsRegular()
}

func sdNotify(state string) {}

func systemdSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

func isAddrInUse(err error) bool {
	return false
}
