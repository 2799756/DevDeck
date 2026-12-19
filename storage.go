package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
)

const (
	maxLogBytes    = 256 * 1024
	maxRunLogBytes = 2 * 1024 * 1024
	maxRunLogLines = 10000
)

// id 生成项目、任务和审批标识。
func id() string { b := make([]byte, 12); rand.Read(b); return fmt.Sprintf("%x", b) }

// atomicWrite 仅在写入和关闭成功后替换目标，失败保留原文件。
func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "deck-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
