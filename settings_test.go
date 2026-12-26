package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestSettingsDefaults 检查各组默认值和集合隔离。
func TestSettingsDefaults(t *testing.T) {
	d := defaultGlobalSettings()
	s, err := normalizeSettings(globalSettings{})
	if err != nil || !reflect.DeepEqual(s, d) {
		t.Fatal("零值未恢复默认设置", err)
	}
	if s.General.TrayResident || s.General.CloseBehavior != "exit" || s.General.StartView != "chat" || s.General.DefaultOpener != "" || s.Appearance.Theme != "system" || s.Appearance.FontSize != "md" || s.Appearance.Density != "normal" || !s.Workbench.RememberLayout || !s.Workbench.SidebarOpen || s.Workbench.SidebarWidth != 256 || s.Workbench.DockHeight != 220 {
		t.Fatal("界面默认值异常")
	}
	if s.Agent.DefaultLead != "Codex" || s.Agent.SendKey != "enter" || !s.Agent.SteerByDefault || s.Agent.DefaultWrite || s.Agent.ParallelLimit != 3 || s.Context.Warn70 != 70 || s.Context.Warn85 != 85 || s.Context.Warn95 != 95 || !s.Context.AutoCompactHint || !s.Context.DetectRuleFiles || s.Usage.DefaultRange != "本月" || s.Usage.QuotaLowPercent != 20 || s.Git.BranchPrefix != "feat/" {
		t.Fatal("工作流默认值异常")
	}
	if s.Terminal.DefaultShell != "cmd" || s.Terminal.FontSize != 12 || s.Terminal.HistoryLimit != 100 || !s.Terminal.PersistHistory || !s.Notifications.OnApproval || !s.Notifications.OnComplete || !s.Notifications.OnFailure || !s.Notifications.FlashTaskbar || s.Notifications.SoundEnabled || !s.Shortcuts.Enabled || len(s.Shortcuts.Bindings) != 7 || s.Privacy.MaxSessions != 100 || s.Advanced.PollIntervalMs != 1200 || s.Advanced.DiagnosticLevel != "normal" {
		t.Fatal("系统默认值异常")
	}
	s.Shortcuts.Bindings["dock"] = "Alt+D"
	if d.Shortcuts.Bindings["dock"] != "Ctrl+L" {
		t.Fatal("默认快捷键被共享")
	}
}

// TestCLIPathSettings 仅保存对应供应商的本地绝对路径，安装文件移走后仍能恢复自动查找。
func TestCLIPathSettings(t *testing.T) {
	for _, path := range []string{"codex.exe", `D:\bin\claude.exe`, `\\server\share\codex.exe`, "//server/share/codex.exe", "D:/bin/codex.cmd"} {
		s := defaultGlobalSettings()
		s.Agent.CLIPaths = map[string]string{"Codex": path}
		if _, err := normalizeSettings(s); err == nil {
			t.Errorf("不应允许路径 %q", path)
		}
	}
	file := filepath.Join(t.TempDir(), "settings.json")
	s := defaultGlobalSettings()
	s.Agent.CLIPaths = map[string]string{"Codex": `D:\工具\codex.exe`, "Claude Code": `D:\bin\Claude.exe`, "Antigravity": `D:\bin\agy.exe`}
	if _, err := saveGlobalSettings(file, s); err != nil {
		t.Fatal(err)
	}
	got, err := loadGlobalSettings(file)
	if err != nil || !reflect.DeepEqual(got.Agent.CLIPaths, s.Agent.CLIPaths) {
		t.Fatal("CLI 路径未恢复", err)
	}
}

// TestSettingsValidation 验证边界、枚举、快捷键冲突及集合上限。
func TestSettingsValidation(t *testing.T) {
	for _, raw := range []string{
		`{"general":{"closeBehavior":"hide"}}`, `{"general":{"startView":"web"}}`, `{"general":{"defaultOpener":"vim"}}`,
		`{"appearance":{"theme":"blue"}}`, `{"appearance":{"density":"large"}}`, `{"appearance":{"fontSize":"xl"}}`,
		`{"workbench":{"sidebarWidth":179}}`, `{"workbench":{"dockHeight":601}}`, `{"workbench":{"projectSort":"unknown"}}`,
		`{"agent":{"parallelLimit":9}}`, `{"agent":{"defaultLead":"unknown"}}`, `{"agent":{"sendKey":"alt+enter"}}`,
		`{"context":{"warn70":85}}`, `{"context":{"warn95":101}}`,
		`{"usage":{"dailyTokenWarn":-1}}`, `{"usage":{"monthlyUSDWarn":-1}}`, `{"usage":{"quotaLowPercent":101}}`, `{"usage":{"defaultRange":"昨天"}}`,
		`{"git":{"worktreeDir":"relative"}}`, `{"terminal":{"defaultShell":"bash"}}`, `{"terminal":{"fontSize":9}}`, `{"terminal":{"historyLimit":501}}`,
		`{"shortcuts":{"bindings":{"dock":"ctrl+k"}}}`, `{"shortcuts":{"bindings":{"files":"Ctrl+Ctrl+A"}}}`, `{"shortcuts":{"bindings":{"files":"Ctrl+Bad"}}}`,
		`{"privacy":{"maxSessions":19}}`, `{"privacy":{"historyRetentionDays":366}}`, `{"advanced":{"pollIntervalMs":499}}`, `{"advanced":{"diagnosticLevel":"trace"}}`,
	} {
		s := defaultGlobalSettings()
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatal(err)
		}
		if _, err := normalizeSettings(s); err == nil {
			t.Errorf("未拒绝 %s", raw)
		}
	}
	s := defaultGlobalSettings()
	s.Agent.CustomPrompts = make([]customPrompt, 50)
	s.Agent.CustomPrompts[0].Content = strings.Repeat("汉", 2000)
	s.Terminal.FavoriteCommands = make([]favCommand, 100)
	s.Agent.RecentModels["Codex"] = make([]string, 8)
	s.Shortcuts.Bindings = map[string]string{"files": "shift+ctrl+b", "tasks": "Ctrl+Shift+J", "dock": "shift+ctrl+j"}
	s.Git.WorktreeDir = t.TempDir()
	got, err := normalizeSettings(s)
	if err != nil || got.Shortcuts.Bindings["files"] != "Ctrl+Shift+B" || got.Shortcuts.Bindings["dock"] != "Ctrl+Shift+J" || len(got.Shortcuts.Bindings) != 7 {
		t.Fatal("边界或快捷键补齐失败", err)
	}
	if _, ok := got.Shortcuts.Bindings["tasks"]; ok {
		t.Fatal("旧版已移除的任务中心快捷键未被忽略")
	}
	s.Agent.CustomPrompts[0].Content += "字"
	if _, err = normalizeSettings(s); err == nil {
		t.Fatal("未限制提示词长度")
	}
	s.Agent.CustomPrompts = make([]customPrompt, 51)
	if _, err = normalizeSettings(s); err == nil {
		t.Fatal("未限制提示词数量")
	}
	s.Agent.CustomPrompts = nil
	s.Terminal.FavoriteCommands = make([]favCommand, 101)
	if _, err = normalizeSettings(s); err == nil {
		t.Fatal("未限制命令数量")
	}
	s.Terminal.FavoriteCommands = nil
	s.Agent.RecentModels["Codex"] = make([]string, 9)
	if _, err = normalizeSettings(s); err == nil {
		t.Fatal("未限制最近模型")
	}
}

// TestSettingsStorage 验证缺失、部分配置、往返及损坏保护。
func TestSettingsStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s, err := loadGlobalSettings(path)
	if err != nil || !reflect.DeepEqual(s, defaultGlobalSettings()) {
		t.Fatal("缺失文件应使用默认值", err)
	}
	if err = os.WriteFile(path, []byte(`{"general":{"trayResident":true,"closeBehavior":"tray"},"future":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err = loadGlobalSettings(path)
	if err != nil || s.General.TrayResident || s.General.CloseBehavior != "exit" || !s.Workbench.RememberLayout {
		t.Fatal("部分配置加载失败", err)
	}
	s.General.DefaultOpener = "code"
	s.Workbench.WindowX = -1920
	s.Workbench.ProjectSort = "recent"
	s.Agent.DefaultModels["Codex"] = "model"
	s.Agent.DefaultFast = "fast"
	s.Agent.ModelOrder = map[string][]string{"favorites": {"Antigravity|gemini", "Codex|model"}}
	s.Agent.ModelEfforts = map[string]string{"Antigravity|gemini": "high"}
	s.Agent.ModelFast = map[string]bool{"model": false}
	s.Agent.Permissions = map[string]string{"Antigravity": "full"}
	s.Agent.SendKey = "ctrl+enter"
	s.Notifications.FlashTaskbar = false
	s.Agent.CustomPrompts = []customPrompt{{"1", "说明", "正文"}}
	s.Terminal.FavoriteCommands = []favCommand{{"2", "测试", "go test", "项目"}}
	saved, err := saveGlobalSettings(path, s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := loadGlobalSettings(path)
	if err != nil || !reflect.DeepEqual(saved, got) {
		t.Fatal("往返配置不一致", err)
	}
	for _, raw := range []string{"{", "null", `{"agent":{"parallelLimit":99}}`, `{"agent":{"defaultFast":"turbo"}}`} {
		if err = os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = loadGlobalSettings(path); err == nil {
			t.Fatal("损坏配置未报错")
		}
		s.Agent.ParallelLimit = -1
		if _, err = saveGlobalSettings(path, s); err == nil {
			t.Fatal("保存了无效配置")
		}
		if b, e := os.ReadFile(path); e != nil || string(b) != raw {
			t.Fatal("原文件被覆盖", e)
		}
	}
}

func TestSettingsRecovery(t *testing.T) {
	legacy := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(legacy, []byte("\uFEFF"+`{"appearance":{"theme":"dark"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadGlobalSettings(legacy); err != nil || got.Appearance.Theme != "dark" {
		t.Fatal("未识别带 UTF-8 BOM 的旧设置", err)
	}
	for _, raw := range []string{"{", "null", `{"agent":{"parallelLimit":99}}`, `{"agent":{"cliPaths":{"Codex":"invalid.cmd"}}}`} {
		path := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		fallback, err := loadGlobalSettings(path)
		if err == nil || !reflect.DeepEqual(fallback, defaultGlobalSettings()) {
			t.Error("损坏设置不应生效")
		}
		s := defaultGlobalSettings()
		for _, theme := range []string{"dark", "light"} {
			s.Appearance.Theme = theme
			if _, err := saveGlobalSettings(path, s); err != nil {
				t.Fatal(err)
			}
		}
		files, err := filepath.Glob(path + ".invalid-*.bak")
		if err != nil || len(files) != 1 {
			t.Fatal("首次恢复应保留一份损坏设置", files, err)
		}
		if data, err := os.ReadFile(files[0]); err != nil || string(data) != raw {
			t.Fatal("原设置未完整保留", err)
		}
		if got, err := loadGlobalSettings(path); err != nil || !reflect.DeepEqual(got, s) {
			t.Fatal("恢复后应能继续修改设置", err)
		}
	}
}

// TestRuleFiles 检查固定路径、文件大小和原生归属。
func TestRuleFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".cursorrules", ".github/copilot-instructions.md", "GEMINI.md", "nested/AGENTS.md"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := detectProjectRuleFiles(dir)
	if len(files) != 5 || !slices.Contains(files[0].NativeCLI, "Codex") || !slices.Contains(files[1].NativeCLI, "Claude Code") {
		t.Fatal(files)
	}
	for _, f := range files {
		if f.Size != 3 || f.Path != filepath.Join(dir, f.Name) {
			t.Fatal(f)
		}
	}
	if len(detectProjectRuleFiles("")) != 0 {
		t.Fatal("空路径不应扫描当前目录")
	}
}

// TestDiagnosticReportPrivacy 防止设置、环境和异常 CLI 文本泄漏。
func TestDiagnosticReportPrivacy(t *testing.T) {
	const secret = "SENSITIVE_SENTINEL"
	t.Setenv("ORVIX_TEST_SECRET", secret)
	s := defaultGlobalSettings()
	s.Agent.CustomPrompts = []customPrompt{{Content: secret}}
	s.Git.WorktreeDir = filepath.Join(t.TempDir(), secret)
	s.Terminal.FavoriteCommands = []favCommand{{Command: secret}}
	s.Appearance.FontSans = secret
	s.Agent.DefaultLead = secret
	r := buildDiagnosticReport(s, 4, 7, []string{"Codex", secret, "Codex"})
	b, err := json.Marshal(r)
	if err != nil || strings.Contains(string(b), secret) || r["maxSessions"] != s.Privacy.MaxSessions || r["flashTaskbar"] != s.Notifications.FlashTaskbar || r["projectCount"] != 4 || r["sessionCount"] != 7 || !reflect.DeepEqual(r["missingCLI"], []string{"Codex"}) {
		t.Fatal("诊断内容或脱敏异常", err)
	}
}
