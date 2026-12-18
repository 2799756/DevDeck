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
	"unsafe"

	"golang.org/x/sys/windows"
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
		return cliResult{Message: "无法读取本机版本，请检查 CLI 路径"}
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

var agyTerminalOpen atomic.Bool

// agySwitchPath 只识别用户已安装的控制台程序，不自动下载或读取其凭据。
func agySwitchPath() string {
	path, err := exec.LookPath("agy-swap.exe")
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	return path
}

// openAgyTerminal 仅由用户点击后进入官方登录或本机的账号选择器。
func openAgyTerminal(switching bool) error {
	path, err := resolveAgentCLI("agy.exe")
	if err != nil {
		return fmt.Errorf("请先安装 Antigravity CLI：%w", err)
	}
	if switching {
		path = agySwitchPath()
		if path == "" {
			return fmt.Errorf("未找到 agy-swap，请使用官方终端登录")
		}
	}
	if !agyTerminalOpen.CompareAndSwap(false, true) {
		return fmt.Errorf("请在已打开的 Antigravity 终端中继续")
	}
	cwd, err := os.MkdirTemp("", "devdeck-agy-")
	if err != nil {
		agyTerminalOpen.Store(false)
		return fmt.Errorf("创建登录目录失败：%w", err)
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err = windows.CreateProcess(u(path), u(windows.ComposeCommandLine([]string{path})), nil, nil, false, windows.CREATE_NEW_CONSOLE, nil, u(cwd), &si, &pi); err != nil {
		agyTerminalOpen.Store(false)
		_ = os.Remove(cwd)
		return fmt.Errorf("启动 Antigravity CLI 失败：%w", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	// 调用方已在后台执行，关闭后再刷新账号目录，不在交互时提前解除切号保护。
	defer agyTerminalOpen.Store(false)
	defer windows.CloseHandle(pi.Process)
	_, err = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	_ = os.Remove(cwd)
	return err
}

// manageCLI 后台执行包管理，输出只提取公开版本号。
func manageCLI(parent context.Context, dir, agent, action string) (cliResult, error) {
	source, ok := cliSources[agent]
	if !ok {
		return cliResult{}, fmt.Errorf("未知客户端")
	}
	if action == "downloadCLI" {
		return cliResult{}, openURL(source.url)
	}
	if (action == "openCLI" || action == "switchAgy") && agent == "Antigravity" {
		return cliResult{Message: "已关闭账号终端，正在刷新登录和模型"}, openAgyTerminal(action == "switchAgy")
	}
	args, err := cliPackageArgs(agent, action)
	if err != nil {
		return cliResult{}, err
	}
	if action != "checkCLI" && currentSettings().Agent.CLIPaths[agent] != "" {
		return cliResult{}, fmt.Errorf("已指定 CLI 路径，请在原安装位置更新或恢复自动查找")
	}
	// 使用 Windows 应用执行别名，避免安装时误调用项目中的同名程序。
	winget := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WindowsApps", "winget.exe")
	if !filepath.IsAbs(winget) {
		return cliResult{}, fmt.Errorf("无法定位 Windows 应用目录，请使用官方下载")
	}
	if args[0], err = exec.LookPath(winget); err != nil {
		return cliResult{}, fmt.Errorf("未找到 WinGet，请使用官方下载")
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
			return cliResult{}, fmt.Errorf("WinGet 操作超时或已取消：%w", ctx.Err())
		}
		return cliResult{}, fmt.Errorf("WinGet 未完成操作，请检查网络、安装来源或使用官方下载")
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
		return cliResult{Message: "已完成安装，请选择 CLI 路径或重启 DevDeck"}, nil
	}
	return cliResult{Message: "已完成，正在重新检测"}, nil
}

// profileAuth 按账号隔离官方登录和退出，不将认证输出传给界面。
func profileAuth(parent context.Context, dir string, p agentProfile, logout bool) error {
	if !p.Claude && !logout {
		return loginCodex(parent, dir, p.Home)
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	args := []string{"codex.exe", "logout"}
	if p.Claude {
		ctx = withInstances(ctx, "", p.Home)
		args = []string{"claude.exe", "auth", "logout"}
		if !logout {
			args[2] = "login"
		}
	} else {
		ctx = withInstances(ctx, p.Home, "")
	}
	_, err := agentTransport(ctx, args, filepath.Clean(dir), false, func(r, w *os.File) (string, error) {
		w.Close()
		_, err := io.Copy(io.Discard, r)
		return "", err
	})
	return err
}
