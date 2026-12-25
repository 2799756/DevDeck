package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	agyTokenFile        = "antigravity-oauth-token"
	agyMaxCredBlobBytes = 512 * 1024
)

// agyCredSnapshot 只在校验和授权交接时短暂持有不透明文件内容。
type agyCredSnapshot struct {
	Blob  []byte
	Email string
}

// valid 限制官方登录文件大小。
func (s *agyCredSnapshot) valid() bool {
	return s != nil && len(s.Blob) > 0 && len(s.Blob) <= agyMaxCredBlobBytes
}

// agyTokenPath 限定官方登录文件路径，拒绝链接和非常规文件。
func agyTokenPath(dir string) (string, bool, error) {
	path := filepath.Join(dir, agyTokenFile)
	for _, name := range []string{dir, path} {
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return path, false, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("检查 Antigravity 登录文件失败：%w", err)
		}
		if name == dir && !info.IsDir() || name == path && !info.Mode().IsRegular() {
			return "", false, fmt.Errorf("Antigravity 登录文件路径无效")
		}
	}
	return path, true, nil
}

// readAgyToken 限量读取官方文件凭据，不回退到系统凭据槽。
func readAgyToken(path string) (*agyCredSnapshot, error) {
	f, openErr := os.Open(path)
	if openErr != nil {
		return nil, fmt.Errorf("打开 Antigravity 登录文件失败：%w", openErr)
	}
	defer f.Close()
	data, readErr := io.ReadAll(io.LimitReader(f, agyMaxCredBlobBytes+1))
	if readErr != nil {
		return nil, fmt.Errorf("读取 Antigravity 登录文件失败：%w", readErr)
	}
	return &agyCredSnapshot{Blob: data}, nil
}
