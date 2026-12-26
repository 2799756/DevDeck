//go:build unix

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func configureChildProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

// terminateProcessGroup sends SIGTERM to the child's process group, waits briefly,
// and escalates to SIGKILL on the same group. It never kills by process name or port.
func terminateProcessGroup(cmd *exec.Cmd, done <-chan struct{}, grace time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return
	}
	// Negative PID targets the entire process group created by Setpgid: true.
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if grace <= 0 {
		grace = 3 * time.Second
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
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
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("目录权限过宽（当前 %04o，要求 0700）：%s", info.Mode().Perm(), path)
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
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("文件权限过宽（当前 %04o，要求 0600）：%s", info.Mode().Perm(), path)
	}
	return nil
}

func chmodPrivateSocket(path string) error {
	return os.Chmod(path, 0o600)
}

func isExecutableFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func sdNotify(state string) {
	socketPath := os.Getenv("NOTIFY_SOCKET")
	if socketPath == "" || state == "" {
		return
	}
	addr := &net.UnixAddr{Name: socketPath, Net: "unixgram"}
	conn, err := net.DialUnix("unixgram", nil, addr)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Write([]byte(state))
}

func systemdSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM}
}

func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}
