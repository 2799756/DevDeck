package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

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

// probeClaude 仅解析登录标志，未登录时 CLI 也可能以非零状态退出。
func probeClaude(ctx context.Context, dir, home string) (agentHealth, error) {
	raw, err := runAgentCLI(withInstances(ctx, "", home), []string{"claude.exe", "auth", "status", "--json"}, dir, "")
	var status struct{ LoggedIn *bool }
	if json.Unmarshal([]byte(raw), &status) != nil || status.LoggedIn == nil || (*status.LoggedIn && err != nil) {
		return agentHealth{}, fmt.Errorf("无法读取 Claude Code 登录状态")
	}
	login := "未登录"
	if *status.LoggedIn {
		login = "已登录"
	}
	return agentHealth{Login: login, Quota: "CLI 未提供剩余额度"}, nil
}
