package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// validClaudeModel 保存账号和发送时统一接受 CLI 别名、完整模型 ID 和长上下文后缀。
func validClaudeModel(model string) bool {
	return model == "" || len(model) <= 128 && validSlug(strings.TrimSuffix(model, "[1m]"))
}

// readClaudeConfigDefaults 只读提取 Claude 配置目录中用户设置的默认模型与推理强度。
func readClaudeConfigDefaults(home string) (model, effort string) {
	if home == "" {
		return "", ""
	}
	for _, name := range []string{"settings.json", "settings.local.json"} {
		f, err := os.Open(filepath.Join(home, name))
		if err != nil {
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, 64<<10))
		_ = f.Close()
		if readErr != nil {
			continue
		}
		var cfg struct {
			Model       string `json:"model"`
			EffortLevel string `json:"effortLevel"`
		}
		if json.Unmarshal(raw, &cfg) != nil {
			continue
		}
		if m := strings.TrimSpace(cfg.Model); m != "" && validClaudeModel(m) {
			model = m
		}
		if e := strings.ToLower(strings.TrimSpace(cfg.EffortLevel)); slices.Contains([]string{"low", "medium", "high", "xhigh", "max"}, e) {
			effort = e
		}
	}
	return model, effort
}

// claudeEnv 清除可能覆盖实例认证和模型的父进程设置。
func claudeEnv(base []string, home string) []string {
	env := make([]string, 0, len(base)+1)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_") || key == "CLAUDECODE" || key == "CODEX_HOME" || key == "OPENAI_API_KEY" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "CLAUDE_CONFIG_DIR="+home)
}

// probeClaude 仅解析登录标志与本地默认配置，未登录时 CLI 也可能以非零状态退出。
func probeClaude(ctx context.Context, dir, home string) (agentHealth, error) {
	model, effort := readClaudeConfigDefaults(home)
	raw, err := runAgentCLI(withInstances(ctx, "", home), []string{"claude.exe", "auth", "status", "--json"}, dir, "")
	var status struct{ LoggedIn *bool }
	if json.Unmarshal([]byte(raw), &status) != nil || status.LoggedIn == nil || (*status.LoggedIn && err != nil) {
		return agentHealth{DefaultModel: model, DefaultEffort: effort}, fmt.Errorf("无法读取 Claude Code 登录状态")
	}
	login := "未登录"
	if *status.LoggedIn {
		login = "已登录"
	}
	return agentHealth{Login: login, Quota: "CLI 未提供剩余额度", DefaultModel: model, DefaultEffort: effort}, nil
}
