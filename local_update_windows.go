package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const localUpdateFlag = "--apply-local-update"

// localBuildPath 仅允许开发运行目录读取对应的本地编译产物。
func localBuildPath(exe string) (string, error) {
	dir := filepath.Dir(exe)
	build := filepath.Dir(dir)
	if !strings.EqualFold(filepath.Base(dir), "run") || !strings.EqualFold(filepath.Base(build), "build") ||
		!strings.EqualFold(filepath.Base(exe), "DevDeck-Lite.exe") {
		return "", fmt.Errorf("请先运行 local-update.ps1，再从 build\\run 打开 DevDeck-Lite.exe")
	}
	return filepath.Join(build, filepath.Base(exe)), nil
}

// startLocalUpdate 让新版程序独立等待，启动失败时保留当前窗口。
func startLocalUpdate() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := localBuildPath(exe)
	if err != nil {
		return err
	}
	old, err := os.Stat(exe)
	if err != nil {
		return err
	}
	next, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("读取本地编译版本失败：%w", err)
	}
	if !next.Mode().IsRegular() || !next.ModTime().After(old.ModTime()) {
		return fmt.Errorf("没有新的本地编译版本，请先运行 local-update.ps1")
	}
	cmd := exec.Command(src, localUpdateFlag, strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动更新程序失败：%w", err)
	}
	_ = cmd.Process.Release()
	return nil
}

// applyLocalUpdate 在单实例检查前等待旧主进程完成正常退出，再启动运行副本。
func applyLocalUpdate(parent string) error {
	pid, err := strconv.ParseUint(parent, 10, 32)
	if err != nil || pid == 0 {
		return fmt.Errorf("无效的主进程编号")
	}
	src, err := os.Executable()
	if err != nil {
		return err
	}
	dst := filepath.Join(filepath.Dir(src), "run", filepath.Base(src))
	if _, err := localBuildPath(dst); err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err == nil {
		defer windows.CloseHandle(h)
		status, err := windows.WaitForSingleObject(h, 30000)
		if err != nil {
			return err
		}
		if status != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("等待旧版退出超时，未替换程序")
		}
	} else if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return fmt.Errorf("等待旧版退出：%w", err)
	}
	if err := replaceLocalExe(src, dst); err != nil {
		return fmt.Errorf("替换失败，原程序仍在 %s：%w", dst, err)
	}
	cmd := exec.Command(dst)
	cmd.Dir = filepath.Dir(dst)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("请手动启动 %s：%w", dst, err)
	}
	return cmd.Process.Release()
}

// replaceLocalExe 完整写入同目录临时文件后替换，短暂等待窗口子进程释放文件。
func replaceLocalExe(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), "devdeck-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, copyErr := io.Copy(out, in)
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		err := os.Rename(out.Name(), dst)
		if attempt >= 30 || (!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION)) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}
