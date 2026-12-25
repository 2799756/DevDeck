package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type agyHomeKey struct{}

// withAgyHome 将身份检查、ACP 和额度查询绑定到同一个账号，不改变宿主环境。
func withAgyHome(ctx context.Context, home string) context.Context {
	if home == "" {
		return ctx
	}
	return context.WithValue(ctx, agyHomeKey{}, home)
}

// agyContextHome 只信任工作台根据账号指纹生成的内部路径。
func agyContextHome(ctx context.Context) string {
	home, _ := ctx.Value(agyHomeKey{}).(string)
	return home
}

// agyProfileEnv 排除宿主的认证覆盖项，强制使用账号目录中的文件凭据。
func agyProfileEnv(env []string, home string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "HOME", "USERPROFILE", "GEMINI_HOME", "AGY_ADC_AUTH", "GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE", "AGY_ACP_FORCE_FILE_STORAGE", "AGY_CLI_DISABLE_AUTO_UPDATE", "AGY_UNIFIED_LOGIN":
			return true
		}
		return false
	})
	return append(env, "HOME="+home, "USERPROFILE="+home, "GEMINI_HOME="+filepath.Join(home, ".gemini"), "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1", "AGY_ACP_FORCE_FILE_STORAGE=1", "AGY_CLI_DISABLE_AUTO_UPDATE=true", "AGY_UNIFIED_LOGIN=false")
}

// agyProfileHome 只接受已校验的账号指纹，账号目录不可由前端指定。
func agyProfileHome(dir, id string) string {
	if !filepath.IsAbs(dir) || !isAgyGoogleID(id) {
		return ""
	}
	return filepath.Join(dir, "agy-profiles", id)
}

// profileToken 校验账号目录层级，拒绝链接到其他账号或本机 CLI 的路径。
func profileToken(home string, create bool) (string, error) {
	if !filepath.IsAbs(home) || !isAgyGoogleID(filepath.Base(home)) {
		return "", fmt.Errorf("Antigravity 账号目录无效")
	}
	root := filepath.Join(home, ".gemini")
	cli := filepath.Join(root, "antigravity-cli")
	for _, dir := range []string{filepath.Dir(home), home, root, cli} {
		if create {
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("Antigravity 账号目录不能是链接")
		}
	}
	path, _, err := agyTokenPath(cli)
	return path, err
}

// installAgyLogin 只写入所选账号的凭据，不替换其他账号的登录或历史。
func installAgyLogin(home string, snap *agyCredSnapshot) error {
	if !snap.valid() {
		return errAgyLogin
	}
	path, err := profileToken(home, true)
	if err != nil {
		return fmt.Errorf("准备独立登录目录失败：%w", err)
	}
	drainAgents("Antigravity", home)
	if err := atomicWrite(path, snap.Blob); err != nil {
		return fmt.Errorf("写入独立凭据失败：%w", err)
	}
	return nil
}

// removeAgyLogin 只删除应用管理的登录文件，保留原生对话目录。
func removeAgyLogin(home string) error {
	path, err := profileToken(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	drainAgents("Antigravity", home)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("移除登录失败：%w", err)
	}
	return nil
}

// agyInUse 只保护待移除账号自己的运行和排队任务。
func (store *chatStore) agyInUse(id string) bool {
	for key, job := range store.jobs {
		if job.agy {
			if s := store.find(key); s == nil || s.AgyProfile == "" || s.AgyProfile == id {
				return true
			}
		}
	}
	return slices.ContainsFunc(store.queue, func(q agentRequest) bool { return q.usesAgy() && (q.agyProfile == "" || q.agyProfile == id) })
}
