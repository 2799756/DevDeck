package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

// agyPolicy 只保留模型来源、云项目和权限限制，凭据仍由 CLI 自行读取。
type agyPolicy struct {
	ModelProvider string `json:"modelProvider,omitempty"`
	GCP           *struct {
		Project  string `json:"project,omitempty"`
		Location string `json:"location,omitempty"`
	} `json:"gcp,omitempty"`
	CustomModelsConfig *struct {
		CustomModels []struct {
			ModelName string `json:"modelName"`
			Label     string `json:"label,omitempty"`
		} `json:"customModels"`
	} `json:"customModelsConfig,omitempty"`
	ToolPermission          string `json:"toolPermission"`
	AllowNonWorkspaceAccess bool   `json:"allowNonWorkspaceAccess"`
	Permissions             struct {
		Deny []string `json:"deny,omitempty"`
		Ask  []string `json:"ask,omitempty"`
	} `json:"permissions"`
}

// restrictedAgyPolicy 保留已有拒绝和询问规则，只读任务在工具执行前禁止写入、命令和外部工具。
func restrictedAgyPolicy(base string, mode string) ([]byte, error) {
	var policy agyPolicy
	file, err := os.Open(filepath.Join(base, "settings.json"))
	if err == nil {
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 2<<20+1))
		if err != nil {
			return nil, fmt.Errorf("读取 Antigravity 权限失败：%w", err)
		}
		if len(data) > 2<<20 {
			return nil, fmt.Errorf("Antigravity 配置过大，无法确认权限")
		}
		if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &policy); err != nil {
			return nil, fmt.Errorf("解析 Antigravity 权限失败：%w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("打开 Antigravity 权限失败：%w", err)
	}
	policy.AllowNonWorkspaceAccess = false
	if policy.ToolPermission != "strict" {
		policy.ToolPermission = "request-review"
	}
	tools := []string{"write_file(*)", "command(*)", "unsandboxed(*)", "mcp(*)", "read_url(*)", "execute_url(*)"}
	if mode == "accept-edits" {
		// 项目内编辑由 CLI 的 accept-edits 模式决定，命令及外部工具仍逐次审批。
		policy.Permissions.Ask = append(policy.Permissions.Ask, tools[1:]...)
	} else if mode == "review" {
		policy.Permissions.Ask = append(policy.Permissions.Ask, tools...)
	} else {
		policy.Permissions.Deny = append(policy.Permissions.Deny, tools...)
	}
	return json.Marshal(policy)
}

// agyRoot 校验官方 CLI 的配置根目录，避免依赖项目当前路径。
func agyRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("读取 Antigravity 用户目录失败：%w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("Antigravity 用户目录无效")
	}
	return filepath.Join(home, ".gemini"), nil
}

// agyRestrictedArgs ACP 子命令没有 --settings，使用独立临时配置子目录，不改变登录态和原生会话目录。
func agyRestrictedArgs(args []string, review bool) ([]string, func(), error) {
	mode := "read"
	if review {
		mode = "review"
	}
	root, err := agyRoot()
	if err != nil {
		return nil, nil, err
	}
	return agyPolicyArgs(args, root, mode)
}

// agyPolicyArgs 将读写策略限定在指定账号的临时配置，不写入原始设置。
func agyPolicyArgs(args []string, root, mode string) ([]string, func(), error) {
	if !filepath.IsAbs(root) {
		return nil, nil, fmt.Errorf("Antigravity 账号目录无效")
	}
	base := filepath.Join(root, "antigravity-cli")
	data, err := restrictedAgyPolicy(base, mode)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, nil, fmt.Errorf("创建 Antigravity 配置目录失败：%w", err)
	}
	tmp, err := os.MkdirTemp(base, "devdeck-acp-")
	if err != nil {
		return nil, nil, fmt.Errorf("创建 ACP 临时配置失败：%w", err)
	}
	cleanup := func() {
		if err := os.RemoveAll(tmp); err != nil {
			log.Printf("清理 Antigravity ACP 临时配置失败：%v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, "settings.json"), data, 0600); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("写入 ACP 临时权限失败：%w", err)
	}
	return append(args, "--gemini-dir", root, "--cli_dir_name", filepath.Base(tmp)), cleanup, nil
}
