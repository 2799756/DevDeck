//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

type instanceLock struct {
	handle syscall.Handle
	path   string
}

func acquireInstanceLock(dataDir string) (*instanceLock, error) {
	if err := ensurePrivateDir(dataDir); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(dataDir, "orvix.lock")
	if info, err := os.Lstat(lockPath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("锁文件不可为符号链接")
	}
	p, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, err
	}
	// sharemode = 0 acquires an exclusive OS handle released automatically on exit or crash.
	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		if errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return nil, errors.New("数据目录正被另一个 orvix 实例使用")
		}
		return nil, fmt.Errorf("获取实例锁失败：%w", err)
	}
	var written uint32
	_ = syscall.WriteFile(h, []byte(strconv.Itoa(os.Getpid())+"\n"), &written, nil)
	return &instanceLock{handle: h, path: lockPath}, nil
}

func (l *instanceLock) Release() error {
	if l == nil || l.handle == 0 || l.handle == syscall.InvalidHandle {
		return nil
	}
	h := l.handle
	l.handle = syscall.InvalidHandle
	return syscall.CloseHandle(h)
}
