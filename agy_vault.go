package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// needsLegacyAgyLogin 仅迁移尚未建立独立目录的账号，避免恢复已清除的登录。
func needsLegacyAgyLogin(dir string, a agyAccount) bool {
	home := agyProfileHome(dir, a.ID)
	if home == "" || a.SignedIn {
		return false
	}
	_, err := os.Lstat(home)
	return errors.Is(err, os.ErrNotExist)
}

// restoreLegacyAgyLogin 在工作台线程复核账号仍存在，优先保留用户刚完成的登录。
func (p *workspacePacket) restoreLegacyAgyLogin(dir, id string, snap *agyCredSnapshot) (bool, error) {
	i := slices.IndexFunc(p.AgyAccounts, func(a agyAccount) bool { return a.ID == id })
	if i < 0 || !needsLegacyAgyLogin(dir, p.AgyAccounts[i]) {
		return false, nil
	}
	if err := installAgyLogin(agyProfileHome(dir, id), snap); err != nil {
		return false, err
	}
	p.AgyAccounts = slices.Clone(p.AgyAccounts)
	p.AgyAccounts[i].SignedIn = true
	return true, nil
}

// legacyAgyLogins 只读取旧版当前用户加密的 Google 登录，不导入缓存和系统凭据。
func legacyAgyLogins(dir string) (map[string]*agyCredSnapshot, error) {
	f, err := os.Open(filepath.Join(dir, "agy-vault.dpapi"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, errors.New("旧版 Antigravity 登录库过大")
	}
	plain, err := projectCipher(raw, false)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	var vault struct {
		Version   int
		Snapshots map[string]struct {
			TargetName string
			Type       uint32
			Blob       []byte
		}
	}
	if json.Unmarshal(plain, &vault) != nil || vault.Version != 1 || len(vault.Snapshots) > 64 {
		return nil, errors.New("旧版 Antigravity 登录库格式无效")
	}
	logins := make(map[string]*agyCredSnapshot)
	for id, record := range vault.Snapshots {
		snap := &agyCredSnapshot{Blob: record.Blob}
		if isAgyGoogleID(id) && record.TargetName == "gemini:antigravity" && record.Type == 1 && snap.valid() {
			logins[id] = snap
		}
	}
	return logins, nil
}

// verifyLegacyAgyLogin 在一次性目录核对旧凭据，并保留 CLI 刷新后的登录文件。
func verifyLegacyAgyLogin(ctx context.Context, id string, snap *agyCredSnapshot, status func(context.Context, string) (string, error)) (*agyCredSnapshot, error) {
	got, refreshed, err := loginInAgyHome(ctx, status, func(ctx context.Context) error {
		return atomicWrite(filepath.Join(agyContextHome(ctx), ".gemini", "antigravity-cli", agyTokenFile), snap.Blob)
	})
	if err != nil {
		return nil, err
	}
	if got != id || !refreshed.valid() {
		return nil, errAgyLogin
	}
	return refreshed, nil
}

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
