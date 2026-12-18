package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestCLIManager 验证安装命令仅使用固定来源，不实际安装程序。
func TestCLIManager(t *testing.T) {
	for agent, source := range cliSources {
		for _, action := range []string{"checkCLI", "installCLI", "updateCLI"} {
			args, err := cliPackageArgs(agent, action)
			if err != nil || !strings.Contains(strings.Join(args, " "), "--exact --id "+source.pkg+" --source winget") {
				t.Fatal(agent, args, err)
			}
		}
	}
	if _, err := cliPackageArgs("未知", "installCLI"); err == nil {
		t.Fatal("接受了未知包")
	}
	if _, err := cliPackageArgs("Codex", "remove"); err == nil {
		t.Fatal("接受了未知操作")
	}
	for _, tc := range []struct {
		local, latest string
		update        bool
	}{
		{"0.99.1", "0.100.0", true},
		{"2.1.81", "2.1.345", true},
		{"1.2.3+build.7", "1.2.3", false},
		{"1.2.3-beta.1", "1.2.3", true},
		{"2.1.81", "2.1.80", false},
		{"", "2.1.80", false},
		{"1.2.3", "", false},
	} {
		got := compareCLI(tc.local, tc.latest)
		if got.UpdateAvailable != tc.update || got.Message == "" {
			t.Errorf("版本检查错误 %s / %s: %v", tc.local, tc.latest, got)
		}
	}
}

// TestLocalCLIVersions 仅在显式启用时读取已安装的 CLI 和 WinGet 版本，不触发安装或登录。
func TestLocalCLIVersions(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_CLI_VERSIONS") != "1" {
		t.Skip("需要本机 CLI 和 WinGet 官方源")
	}
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, agent := range []string{"Codex", "Claude Code"} {
		t.Run(agent, func(t *testing.T) {
			if _, err := resolveAgentCLI(agentArgs(agent)[0]); err != nil {
				t.Skip("本机未安装该 CLI")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
			defer cancel()
			d := diagnoseAgent(withInstances(ctx, "", ""), dir, agent, nil)
			if !d.Installed || d.Version == "" || d.LoginStatus != "unknown" {
				t.Fatal("无账号环境未能识别版本", d.Error)
			}
			res, err := manageCLI(ctx, dir, agent, "checkCLI")
			if err != nil || !strings.Contains(res.Message, d.Version) {
				t.Fatalf("WinGet 版本查询失败 %v，%s", err, res.Message)
			}
			t.Log(res.Message)
		})
	}
}
