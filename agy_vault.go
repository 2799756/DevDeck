package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// isolatedAgyLogin 为官方登录创建一次性用户目录，不读取或清空当前 CLI 登录。
func isolatedAgyLogin(ctx context.Context) (string, *agyCredSnapshot, error) {
	var email string
	id, snap, err := loginInAgyHome(ctx, func(ctx context.Context, dir string) (string, error) {
		account, address, e := agyLoginDetails(ctx, dir)
		email = address
		return account, e
	}, runAgyLogin)
	if err == nil && len(email) <= 96 {
		snap.Email = email
	}
	return id, snap, err
}

// loginInAgyHome 让授权前后两次身份检查与登录使用同一临时目录。
func loginInAgyHome(ctx context.Context, status func(context.Context, string) (string, error), login func(context.Context) error) (string, *agyCredSnapshot, error) {
	home, err := os.MkdirTemp("", "devdeck-agy-login-")
	if err != nil {
		return "", nil, fmt.Errorf("创建独立登录目录失败：%w", err)
	}
	defer os.RemoveAll(home)
	root := filepath.Join(home, ".gemini")
	cli := filepath.Join(root, "antigravity-cli")
	if err := os.MkdirAll(cli, 0700); err != nil {
		return "", nil, fmt.Errorf("创建登录配置目录失败：%w", err)
	}
	ctx = withAgyHome(ctx, home)
	if _, err := status(ctx, home); !errors.Is(err, errAgyLogin) {
		return "", nil, fmt.Errorf("无法确认登录目录已隔离，请检查 Antigravity CLI 版本")
	}
	if err := login(ctx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", nil, fmt.Errorf("Antigravity 登录超时")
		}
		return "", nil, fmt.Errorf("Antigravity 登录未完成")
	}
	id, err := status(ctx, home)
	if err != nil {
		return "", nil, fmt.Errorf("确认新登录账号失败：%w", err)
	}
	path, exists, err := agyTokenPath(cli)
	if err != nil {
		return "", nil, err
	}
	if !exists {
		return "", nil, fmt.Errorf("未找到独立登录凭据，请检查 Antigravity CLI 版本")
	}
	snap, err := readAgyToken(path)
	if err != nil {
		return "", nil, err
	}

	return id, snap, err
}
