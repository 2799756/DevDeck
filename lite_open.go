package main

import (
	"context"
	"fmt"

	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

type opener struct{ key, label, path string }

var openers = sync.OnceValue(detectOpeners)

// firstProgram 从系统安装路径及 PATH 中挑选存在的程序，不搜索项目目录。
func firstProgram(paths ...string) string {
	for _, path := range paths {
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			continue
		}
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

// lookupProgram 忽略当前目录中的同名可执行文件。
func lookupProgram(name string) string {
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		return ""
	}
	return path
}

// detectOpeners 启动时检查编辑器，绘制列表时不扫描磁盘。
func detectOpeners() []opener {
	local := os.Getenv("LOCALAPPDATA")
	pf := os.Getenv("ProgramFiles")
	code := lookupProgram("code.cmd")
	if code != "" {
		code = filepath.Join(filepath.Dir(code), "..", "Code.exe")
	}
	idea := lookupProgram("idea.exe")
	idea64 := lookupProgram("idea64.exe")
	if idea64 == "" && idea != "" {
		idea64 = firstProgram(filepath.Join(filepath.Dir(idea), "idea64.exe"))
	}
	if idea == "" && idea64 == "" {
		for _, root := range []string{filepath.Join(pf, "JetBrains"), filepath.Join(local, "Programs")} {
			matches, _ := filepath.Glob(filepath.Join(root, "IntelliJ IDEA*", "bin", "idea64.exe"))
			if len(matches) > 0 {
				idea64 = matches[len(matches)-1]
				break
			}
		}
	}
	options := []opener{{"folder", "打开目录", ""},
		{"fork", "Fork", firstProgram(filepath.Join(local, "Fork", "Fork.exe"), filepath.Join(local, "Fork", "current", "Fork.exe"), lookupProgram("Fork.exe"))},
		{"code", "VS Code", firstProgram(code, lookupProgram("Code.exe"), filepath.Join(local, "Programs", "Microsoft VS Code", "Code.exe"), filepath.Join(pf, "Microsoft VS Code", "Code.exe"))},
		{"idea", "IntelliJ IDEA", firstProgram(idea64, idea)},
		{"terminal", "终端", ""}}
	var result []opener
	for _, o := range options {
		if o.path != "" || o.key == "folder" || o.key == "terminal" {
			result = append(result, o)
		}
	}
	return result
}

// defaultOpener 依次采用项目偏好、全局默认打开工具，最后按根目录构建文件推断。
func defaultOpener(p Project) string {
	if p.Opener != "" {
		return p.Opener
	}
	if pref := currentSettings().General.DefaultOpener; pref != "" {
		return pref
	}
	for _, name := range []string{"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"} {
		if _, err := os.Stat(filepath.Join(p.Dir, name)); err == nil {
			return "idea"
		}
	}
	if _, err := os.Stat(filepath.Join(p.Dir, "package.json")); err == nil {
		return "code"
	}
	return "folder"
}

// startExternal 启动独立桌面程序，先移交前台焦点并在退出 Orvix 时保留外部应用。
func startExternal(path string, args ...string) error {
	allowShellForeground()
	c := exec.Command(path, args...)
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

// openWithTool 校验项目目录并按偏好启动，缺少编辑器时回退到资源管理器。
func openWithTool(p Project) error {
	if st, err := os.Stat(p.Dir); err != nil || !st.IsDir() || !filepath.IsAbs(p.Dir) {
		return fmt.Errorf("项目目录不可用：%s", p.Dir)
	}
	key := defaultOpener(p)
	for _, o := range openers() {
		if o.key != key {
			continue
		}
		switch key {
		case "folder":
			return deck.OpenDir(p.Dir)
		case "terminal":
			return deck.OpenTerminal(p.Dir)
		default:
			if err := startExternal(o.path, p.Dir); err != nil {
				return fmt.Errorf("打开 %s：%w", o.label, err)
			}
			return nil
		}
	}
	if err := deck.OpenDir(p.Dir); err != nil {
		return err
	}
	return fmt.Errorf("未找到默认工具 %s，已打开项目目录", key)
}

type openerInfo struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// availableOpeners 仅向浏览器发送工具标识和显示名称。
func availableOpeners() ([]openerInfo, bool) {
	list := []openerInfo{}
	fork := false
	for _, o := range openers() {
		list = append(list, openerInfo{o.key, o.label})
		fork = fork || o.key == "fork"
	}
	return list, fork
}

// chatLocalPath 只接受本机磁盘上的普通文件，逐级检查链接和特殊路径。
func chatLocalPath(name string) (string, error) {
	path := filepath.ToSlash(name)
	if len(path) < 4 || path[1:3] != ":/" || !strings.Contains("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", path[:1]) || !reviewable(path[3:]) {
		return "", fmt.Errorf("无效的本地文件路径")
	}
	dir := filepath.FromSlash(path[:3])
	drive, err := windows.UTF16PtrFromString(dir)
	if err != nil || windows.GetDriveType(drive) != windows.DRIVE_FIXED {
		return "", fmt.Errorf("仅支持本机固定磁盘")
	}
	root, err := openProjectRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := projectEntryInfo(root, path[3:])
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("请选择普通文件")
	}
	return filepath.FromSlash(path), nil
}

// openChatLocalFile 直接打开图片和文档，运行程序前由现代系统对话框展示真实路径。
func openChatLocalFile(ctx context.Context, name string) error {
	path, err := chatLocalPath(name)
	if err != nil {
		return err
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".svg":
		// 文件名入口查看源码，避免通过浏览器直接执行本地 SVG。
		system, err := windows.GetSystemDirectory()
		if err != nil {
			return err
		}
		return startExternal(filepath.Join(system, "notepad.exe"), path)
	case ".exe":
		if !requestConfirmExec(ctx, path) {
			return nil
		}
		fallthrough
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".pdf", ".txt", ".md", ".log":
		return shellExecuteOpen(path)
	}
	return revealLocalFile(path)
}

// projectFilePath 校验项目内普通文件，供复制路径和定位共用。
func projectFilePath(p Project, rel string) (string, error) {
	root, err := openProjectRoot(p.Dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := projectEntryInfo(root, rel)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("请选择普通文件")
	}
	return filepath.Join(p.Dir, rel), nil
}

// revealProjectFile 只定位已校验的项目文件。
func revealProjectFile(p Project, rel string) error {
	path, err := projectFilePath(p, rel)
	if err != nil {
		return err
	}
	return revealLocalFile(path)
}

// revealLocalFile 在资源管理器中置前并选中已校验的文件。
func revealLocalFile(path string) error {
	return revealPathInExplorer(path)
}

var procAllowSetForegroundWindow = user32.NewProc("AllowSetForegroundWindow")

// openExplorer 通过独立启动路径调用资源管理器（startExternal 内部负责先移交前台焦点）。
func openExplorer(args ...string) error {
	dir, err := windows.GetWindowsDirectory()
	if err != nil {
		return fmt.Errorf("获取 Windows 目录失败：%w", err)
	}
	return startExternal(filepath.Join(dir, "explorer.exe"), args...)
}

// openFileAtLine 校验项目内普通文件，使用配置的编辑器定位行号。
func openFileAtLine(p Project, rel string, line int) error {
	root, err := openProjectRoot(p.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := projectEntryInfo(root, rel)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("请选择普通文件")
	}
	path := filepath.Join(p.Dir, rel)
	line = max(1, line)
	preferred := defaultOpener(p)
	for _, key := range []string{preferred, "code", "idea"} {
		for _, o := range openers() {
			if o.key != key || o.path == "" {
				continue
			}
			switch o.key {
			case "code":
				return startExternal(o.path, "-g", fmt.Sprintf("%s:%d", path, line))
			case "idea":
				return startExternal(o.path, "--line", fmt.Sprint(line), path)
			}
		}
	}
	return openWithTool(p)
}
