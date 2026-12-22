package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// 安装包和官网固定在原生侧，不接受前端传入命令或下载地址。
var cliSources = map[string]struct{ pkg, url string }{
	"Codex":       {"OpenAI.Codex", "https://developers.openai.com/codex/cli/"},
	"Claude Code": {"Anthropic.ClaudeCode", "https://code.claude.com/docs/en/setup"},
	"Antigravity": {"Google.AntigravityCLI", "https://antigravity.google/download?platform=windows"},
}

// cliPackageArgs 仅允许通过 WinGet 官方源管理指定的客户端。
func cliPackageArgs(agent, action string) ([]string, error) {
	source, ok := cliSources[agent]
	op := map[string]string{"installCLI": "install", "updateCLI": "upgrade", "checkCLI": "show"}[action]
	if !ok || op == "" {
		return nil, fmt.Errorf("未知的 CLI 操作")
	}
	args := []string{"winget.exe", op, "--exact", "--id", source.pkg, "--source", "winget", "--disable-interactivity", "--accept-source-agreements"}
	if op != "show" {
		args = append(args, "--silent", "--accept-package-agreements")
	}
	return args, nil
}

type cliResult struct {
	Message         string
	UpdateAvailable bool
}

// compareCLI 将版本号按数值比较，避免将非 WinGet 安装的新版降级。
func compareCLI(local, latest string) cliResult {
	if local == "" {
		return cliResult{Message: "无法读取本机版本，请重新连接"}
	}
	if latest == "" {
		return cliResult{Message: "未能读取 WinGet 版本"}
	}
	current, _, _ := strings.Cut(local, "+")
	available, _, _ := strings.Cut(latest, "+")
	current, _, prerelease := strings.Cut(current, "-")
	available, _, preview := strings.Cut(available, "-")
	if versionNumber(current) > versionNumber(available) {
		return cliResult{Message: "本机版本 " + local + " 高于 WinGet 版本 " + latest}
	}
	if versionNumber(current) == versionNumber(available) && (!prerelease || preview) {
		return cliResult{Message: "已是最新版本 " + local}
	}
	return cliResult{Message: local + " → " + latest, UpdateAvailable: true}
}

var agyAccountBusy atomic.Bool

// runAgyLogin 在独立临时目录启动官方浏览器授权登录，不暴露项目路径。
func runAgyLogin(parent context.Context) error {
	cwd, err := os.MkdirTemp("", "devdeck-agy-")
	if err != nil {
		return fmt.Errorf("创建登录目录失败：%w", err)
	}
	defer os.Remove(cwd)
	return runAccountAuth(parent, cwd, []string{"agy.exe", "login"}, true)
}

// authorizeAgy 通过官方浏览器授权登录 Antigravity。
func authorizeAgy(parent context.Context) error {
	if !agyAccountBusy.CompareAndSwap(false, true) {
		return fmt.Errorf("请先完成 Antigravity 账号操作")
	}
	defer agyAccountBusy.Store(false)
	drainAgents("Antigravity", "")
	if err := runAgyLogin(parent); err != nil {
		return fmt.Errorf("Antigravity 登录未完成，请重试")
	}
	return nil
}

// manageCLI 重试前先识别已安装的程序，后台安装完成后再次确认是否可用。
func manageCLI(parent context.Context, dir, agent, action string) (cliResult, error) {
	source, ok := cliSources[agent]
	if !ok {
		return cliResult{}, fmt.Errorf("未知客户端")
	}
	if action == "downloadCLI" {
		return cliResult{}, openURL(source.url)
	}
	if action == "openCLI" && agent == "Antigravity" {
		return cliResult{}, authorizeAgy(parent)
	}
	if action == "installCLI" {
		if _, err := resolveAgentCLI(agentArgs(agent)[0]); err == nil {
			return cliResult{}, nil
		}
	}
	args, err := cliPackageArgs(agent, action)
	if err != nil {
		return cliResult{}, err
	}
	if action != "checkCLI" && currentSettings().Agent.CLIPaths[agent] != "" {
		return cliResult{}, fmt.Errorf("请在原安装位置更新或恢复自动查找")
	}
	// 使用 Windows 应用执行别名，避免安装时误调用项目中的同名程序。
	winget := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WindowsApps", "winget.exe")
	if !filepath.IsAbs(winget) {
		return cliResult{}, fmt.Errorf("无法定位 Windows 应用目录，请使用官方下载")
	}
	if args[0], err = exec.LookPath(winget); err != nil {
		return cliResult{}, fmt.Errorf("系统不支持自动安装，请从官网下载")
	}
	timeout := 8 * time.Minute
	if action == "checkCLI" {
		timeout = 40 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	raw, err := runAgentCLI(ctx, args, dir, "")
	if err != nil {
		if ctx.Err() != nil {
			return cliResult{}, fmt.Errorf("操作超时或已取消：%w", ctx.Err())
		}
		return cliResult{}, fmt.Errorf("操作未完成，请检查网络后重试或从官网下载")
	}
	if action == "checkCLI" {
		latest := parseCLIVersion(raw)
		if latest == "" {
			return cliResult{}, fmt.Errorf("未能读取 WinGet 版本")
		}
		local, _ := runAgentCLI(ctx, []string{agentArgs(agent)[0], "--version"}, dir, "")
		result := compareCLI(parseCLIVersion(local), latest)
		if result.UpdateAvailable && currentSettings().Agent.CLIPaths[agent] != "" {
			result.Message += "，请在原安装位置更新"
			result.UpdateAvailable = false
		}
		return result, nil
	}
	if _, err = resolveAgentCLI(agentArgs(agent)[0]); err != nil {
		return cliResult{}, fmt.Errorf("安装后仍未找到 %s，请重新打开 DevDeck 再试", agent)
	}
	return cliResult{}, nil
}

// profileAuth 只向官方程序传入当前账号的独立配置目录；仅登录流程保留当前桌面以唤起浏览器。
func profileAuth(parent context.Context, dir string, p agentProfile, logout bool) error {
	action := "login"
	if logout {
		action = "logout"
	}
	if p.Claude {
		drainAgents("Claude Code", p.Home)
		return runAccountAuth(withInstances(parent, "", p.Home), dir, []string{"claude.exe", "auth", action}, !logout)
	}
	drainAgents("Codex", p.Home)
	return runAccountAuth(withInstances(parent, p.Home, ""), dir, []string{"codex.exe", action}, !logout)
}

// runAccountAuth 在受控进程中执行账号登录或退出，非交互退出自动隔离到隐藏桌面。
func runAccountAuth(parent context.Context, dir string, args []string, interactive bool) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	if interactive {
		ctx = withInteractiveDesktop(ctx)
	}
	_, err := agentTransport(ctx, args, filepath.Clean(dir), false, func(r, w *os.File) (string, error) {
		w.Close()
		_, err := io.Copy(io.Discard, r)
		return "", err
	})
	return err
}
