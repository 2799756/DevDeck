//go:build !unix && !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
)

type instanceLock struct {
	file *os.File
	path string
}

func acquireInstanceLock(dataDir string) (*instanceLock, error) {
	if err := ensurePrivateDir(dataDir); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(dataDir, "orvix.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errors.New("数据目录正被另一个 orvix 实例使用")
		}
		return nil, err
	}
	_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
	return &instanceLock{file: f, path: lockPath}, nil
}

func (l *instanceLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	_ = f.Close()
	return os.Remove(l.path)
}
