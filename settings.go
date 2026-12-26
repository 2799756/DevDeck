package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/windows/registry"
)

type customPrompt struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Content string `json:"content"`
}
type favCommand struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Command string `json:"command"`
	Project string `json:"project"`
}
type projectRuleFile struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Size      int64    `json:"size"`
	NativeCLI []string `json:"nativeCLI"`
}
type globalSettings struct {
	General struct {
		Autostart     bool   `json:"autostart"`
		TrayResident  bool   `json:"trayResident"`
		CloseBehavior string `json:"closeBehavior"`
		StartView     string `json:"startView"`
		DefaultOpener string `json:"defaultOpener"` // 空字符串对应下拉框的“自动”选项。
	} `json:"general"`
	Appearance struct {
		Theme    string `json:"theme"`
		FontSize string `json:"fontSize"`
		FontSans string `json:"fontSans"`
		FontMono string `json:"fontMono"`
		Density  string `json:"density"`
	} `json:"appearance"`
	Workbench struct {
		ProjectSort    string `json:"projectSort,omitempty"`
		SidebarOpen    bool   `json:"sidebarOpen"`
		SidebarWidth   int    `json:"sidebarWidth"`
		DockOpen       bool   `json:"dockOpen"`
		DockHeight     int    `json:"dockHeight"`
		FileDrawerOpen bool   `json:"fileDrawerOpen"`
		WindowW        int    `json:"windowW"`
		WindowH        int    `json:"windowH"`
		WindowX        int    `json:"windowX"`
		WindowY        int    `json:"windowY"`
		RememberLayout bool   `json:"rememberLayout"`
	} `json:"workbench"`
	Agent struct {
		CLIPaths          map[string]string   `json:"cliPaths,omitempty"`
		ModelOrder        map[string][]string `json:"modelOrder,omitempty"`
		ModelEfforts      map[string]string   `json:"modelEfforts,omitempty"`
		ModelFast         map[string]bool     `json:"modelFast,omitempty"`
		Permissions       map[string]string   `json:"permissions,omitempty"`
		DefaultLead       string              `json:"defaultLead"`
		DefaultModels     map[string]string   `json:"defaultModels"`
		DefaultEfforts    map[string]string   `json:"defaultEfforts"`
		DefaultFast       string              `json:"defaultFast,omitempty"`
		SendKey           string              `json:"sendKey,omitempty"`
		PromptSuggestions bool                `json:"promptSuggestions"`
		SteerByDefault    bool                `json:"steerByDefault"`
		DefaultFull       bool                `json:"defaultFull"`
		DefaultWrite      bool                `json:"defaultWrite"`
		ParallelLimit     int                 `json:"parallelLimit"`
		CustomPrompts     []customPrompt      `json:"customPrompts"`
		RecentModels      map[string][]string `json:"recentModels"`
	} `json:"agent"`
	Context struct {
		Warn70          int  `json:"warn70"`
		Warn85          int  `json:"warn85"`
		Warn95          int  `json:"warn95"`
		AutoCompactHint bool `json:"autoCompactHint"`
		DetectRuleFiles bool `json:"detectRuleFiles"`
	} `json:"context"`
	Usage struct {
		DefaultRange    string  `json:"defaultRange"`
		DailyTokenWarn  int64   `json:"dailyTokenWarn"`
		MonthlyUSDWarn  float64 `json:"monthlyUSDWarn"`
		QuotaLowPercent int     `json:"quotaLowPercent"`
	} `json:"usage"`
	Git struct {
		DevelopmentMode string `json:"developmentMode"`
		BranchPrefix    string `json:"branchPrefix"`
		CommitTemplate  string `json:"commitTemplate"`
		WorktreeDir     string `json:"worktreeDir"`
	} `json:"git"`
	Terminal struct {
		DefaultShell     string       `json:"defaultShell"`
		FontSize         int          `json:"fontSize"`
		HistoryLimit     int          `json:"historyLimit"`
		PersistHistory   bool         `json:"persistHistory"`
		FavoriteCommands []favCommand `json:"favoriteCommands"`
	} `json:"terminal"`
	Notifications struct {
		OnApproval   bool `json:"onApproval"`
		OnComplete   bool `json:"onComplete"`
		OnFailure    bool `json:"onFailure"`
		FlashTaskbar bool `json:"flashTaskbar"`
		SoundEnabled bool `json:"soundEnabled"`
	} `json:"notifications"`
	Shortcuts struct {
		Enabled  bool              `json:"enabled"`
		Bindings map[string]string `json:"bindings"`
	} `json:"shortcuts"`
	Privacy struct {
		MaxSessions          int `json:"maxSessions"`
		HistoryRetentionDays int `json:"historyRetentionDays"`
	} `json:"privacy"`
	Advanced struct {
		PollIntervalMs  int    `json:"pollIntervalMs"`
		DiagnosticLevel string `json:"diagnosticLevel"`
	} `json:"advanced"`
}

// defaultGlobalSettings 为每份配置单独分配集合。
func defaultGlobalSettings() globalSettings {
	var s globalSettings
	s.General.CloseBehavior = "exit"
	s.General.StartView = "chat"
	s.Appearance.Theme = "system"
	s.Appearance.FontSize = "md"
	s.Appearance.Density = "normal"
	s.Workbench.SidebarOpen = true
	s.Workbench.SidebarWidth = 256
	s.Workbench.DockHeight = 220
	s.Workbench.RememberLayout = true
	s.Agent.DefaultLead = "Codex"
	s.Agent.DefaultModels = map[string]string{}
	s.Agent.DefaultEfforts = map[string]string{}
	s.Agent.SendKey = "enter"
	s.Agent.SteerByDefault = true
	s.Agent.ParallelLimit = 3
	s.Agent.CustomPrompts = []customPrompt{}
	s.Agent.RecentModels = map[string][]string{}
	s.Context.Warn70 = 70
	s.Context.Warn85 = 85
	s.Context.Warn95 = 95
	s.Context.AutoCompactHint = true
	s.Context.DetectRuleFiles = true
	s.Usage.DefaultRange = "本月"
	s.Usage.QuotaLowPercent = 20
	s.Git.DevelopmentMode = "smart"
	s.Git.BranchPrefix = "feat/"
	s.Terminal.DefaultShell = "cmd"
	s.Terminal.FontSize = 12
	s.Terminal.HistoryLimit = 100
	s.Terminal.PersistHistory = true
	s.Terminal.FavoriteCommands = []favCommand{}
	s.Notifications.OnApproval = true
	s.Notifications.OnComplete = true
	s.Notifications.OnFailure = true
	s.Notifications.FlashTaskbar = true

	s.Shortcuts.Enabled = true
	s.Shortcuts.Bindings = map[string]string{"palette": "Ctrl+K", "dock": "Ctrl+L", "settings": "Ctrl+,", "newSession": "Ctrl+N", "files": "Ctrl+B", "snip": "Ctrl+Alt+S", "snipNew": "Ctrl+Alt+A"}
	s.Privacy.MaxSessions = 100
	s.Privacy.HistoryRetentionDays = 0
	s.Advanced.PollIntervalMs = 1200
	s.Advanced.DiagnosticLevel = "normal"

	return s
}

// normalizeSettings 补齐缺省项并校验设置，保留显式关闭的开关。
func normalizeSettings(s globalSettings) (globalSettings, error) {
	d := defaultGlobalSettings()
	if reflect.DeepEqual(s, globalSettings{}) {
		return d, nil
	}
	// 兼容旧版常驻设置，关闭窗口始终退出。
	s.General.TrayResident = false
	if s.General.CloseBehavior == "" || s.General.CloseBehavior == "tray" {
		s.General.CloseBehavior = d.General.CloseBehavior
	}
	if s.General.CloseBehavior != "exit" {
		return d, fmt.Errorf("General.CloseBehavior 设置无效")
	}
	if s.General.StartView == "" {
		s.General.StartView = d.General.StartView
	}
	if !slices.Contains([]string{"chat", "services"}, s.General.StartView) {
		return d, fmt.Errorf("General.StartView 设置无效")
	}
	if !slices.Contains([]string{"", "folder", "fork", "code", "idea", "terminal"}, s.General.DefaultOpener) {
		return d, fmt.Errorf("General.DefaultOpener 设置无效")
	}
	if s.Appearance.Theme == "" {
		s.Appearance.Theme = d.Appearance.Theme
	}
	if !slices.Contains([]string{"system", "light", "dark"}, s.Appearance.Theme) {
		return d, fmt.Errorf("Appearance.Theme 设置无效")
	}
	if s.Appearance.FontSize == "" {
		s.Appearance.FontSize = d.Appearance.FontSize
	}
	if !slices.Contains([]string{"md", "sm", "lg"}, s.Appearance.FontSize) {
		return d, fmt.Errorf("Appearance.FontSize 设置无效")
	}
	if s.Appearance.Density == "" {
		s.Appearance.Density = d.Appearance.Density
	}
	if !slices.Contains([]string{"normal", "compact", "comfortable"}, s.Appearance.Density) {
		return d, fmt.Errorf("Appearance.Density 设置无效")
	}
	if !slices.Contains([]string{"", "manual", "recent", "name", "running"}, s.Workbench.ProjectSort) {
		return d, fmt.Errorf("Workbench.ProjectSort 设置无效")
	}
	if s.Workbench.SidebarWidth == 0 {
		s.Workbench.SidebarWidth = d.Workbench.SidebarWidth
	}
	if s.Workbench.SidebarWidth < 180 || s.Workbench.SidebarWidth > 420 {
		return d, fmt.Errorf("Workbench.SidebarWidth 设置无效")
	}
	if s.Workbench.DockHeight == 0 {
		s.Workbench.DockHeight = d.Workbench.DockHeight
	}
	if s.Workbench.DockHeight < 140 || s.Workbench.DockHeight > 600 {
		return d, fmt.Errorf("Workbench.DockHeight 设置无效")
	}
	for agent, path := range s.Agent.CLIPaths {
		args := agentArgs(agent)
		if len(args) == 0 || !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || !strings.EqualFold(filepath.Base(path), args[0]) || strings.ContainsAny(path, "\x00\r\n") {
			return d, fmt.Errorf("请选择对应 CLI 的本地可执行文件")
		}
	}
	if s.Agent.DefaultLead == "" {
		s.Agent.DefaultLead = d.Agent.DefaultLead
	}
	if !slices.Contains([]string{"Codex", "Claude Code", "Antigravity"}, s.Agent.DefaultLead) {
		return d, fmt.Errorf("Agent.DefaultLead 设置无效")
	}
	if s.Agent.DefaultModels == nil {
		s.Agent.DefaultModels = d.Agent.DefaultModels
	}
	if s.Agent.DefaultEfforts == nil {
		s.Agent.DefaultEfforts = d.Agent.DefaultEfforts
	}
	if !slices.Contains([]string{"", "standard", "fast"}, s.Agent.DefaultFast) {
		return d, fmt.Errorf("Agent.DefaultFast 设置无效")
	}
	if s.Agent.SendKey == "" {
		s.Agent.SendKey = d.Agent.SendKey
	}
	if !slices.Contains([]string{"enter", "ctrl+enter"}, s.Agent.SendKey) {
		return d, fmt.Errorf("Agent.SendKey 设置无效")
	}
	if s.Agent.ParallelLimit == 0 {
		s.Agent.ParallelLimit = d.Agent.ParallelLimit
	}
	if s.Agent.ParallelLimit < 1 || s.Agent.ParallelLimit > 8 {
		return d, fmt.Errorf("Agent.ParallelLimit 设置无效")
	}
	if s.Agent.CustomPrompts == nil {
		s.Agent.CustomPrompts = d.Agent.CustomPrompts
	}
	if s.Agent.RecentModels == nil {
		s.Agent.RecentModels = d.Agent.RecentModels
	}
	if s.Context.Warn70 == 0 {
		s.Context.Warn70 = d.Context.Warn70
	}
	if s.Context.Warn70 < 1 || s.Context.Warn70 > 100 {
		return d, fmt.Errorf("Context.Warn70 设置无效")
	}
	if s.Context.Warn85 == 0 {
		s.Context.Warn85 = d.Context.Warn85
	}
	if s.Context.Warn85 < 1 || s.Context.Warn85 > 100 {
		return d, fmt.Errorf("Context.Warn85 设置无效")
	}
	if s.Context.Warn95 == 0 {
		s.Context.Warn95 = d.Context.Warn95
	}
	if s.Context.Warn95 < 1 || s.Context.Warn95 > 100 {
		return d, fmt.Errorf("Context.Warn95 设置无效")
	}
	if s.Usage.DefaultRange == "" {
		s.Usage.DefaultRange = d.Usage.DefaultRange
	}
	if !slices.Contains([]string{"本月", "今日", "本周", "全部"}, s.Usage.DefaultRange) {
		return d, fmt.Errorf("Usage.DefaultRange 设置无效")
	}
	if s.Usage.QuotaLowPercent < 0 || s.Usage.QuotaLowPercent > 100 {
		return d, fmt.Errorf("Usage.QuotaLowPercent 设置无效")
	}
	if s.Terminal.DefaultShell == "" {
		s.Terminal.DefaultShell = d.Terminal.DefaultShell
	}
	if !slices.Contains([]string{"cmd", "powershell", "gitbash"}, s.Terminal.DefaultShell) {
		return d, fmt.Errorf("Terminal.DefaultShell 设置无效")
	}
	if s.Terminal.FontSize == 0 {
		s.Terminal.FontSize = d.Terminal.FontSize
	}
	if s.Terminal.FontSize < 10 || s.Terminal.FontSize > 18 {
		return d, fmt.Errorf("Terminal.FontSize 设置无效")
	}
	if s.Terminal.HistoryLimit == 0 {
		s.Terminal.HistoryLimit = d.Terminal.HistoryLimit
	}
	if s.Terminal.HistoryLimit < 10 || s.Terminal.HistoryLimit > 500 {
		return d, fmt.Errorf("Terminal.HistoryLimit 设置无效")
	}
	if s.Terminal.FavoriteCommands == nil {
		s.Terminal.FavoriteCommands = d.Terminal.FavoriteCommands
	}
	if s.Privacy.MaxSessions == 0 {
		s.Privacy.MaxSessions = d.Privacy.MaxSessions
	}
	if s.Privacy.MaxSessions < 20 || s.Privacy.MaxSessions > 300 {
		return d, fmt.Errorf("Privacy.MaxSessions 设置无效")
	}
	if s.Privacy.HistoryRetentionDays < 0 || s.Privacy.HistoryRetentionDays > 365 {
		return d, fmt.Errorf("Privacy.HistoryRetentionDays 设置无效")
	}
	if s.Advanced.PollIntervalMs == 0 {
		s.Advanced.PollIntervalMs = d.Advanced.PollIntervalMs
	}
	if s.Advanced.PollIntervalMs < 500 || s.Advanced.PollIntervalMs > 5000 {
		return d, fmt.Errorf("Advanced.PollIntervalMs 设置无效")
	}
	if s.Advanced.DiagnosticLevel == "" {
		s.Advanced.DiagnosticLevel = d.Advanced.DiagnosticLevel
	}
	if !slices.Contains([]string{"normal", "verbose"}, s.Advanced.DiagnosticLevel) {
		return d, fmt.Errorf("Advanced.DiagnosticLevel 设置无效")
	}
	if s.Workbench.WindowW < 0 || s.Workbench.WindowH < 0 {
		return d, errors.New("窗口尺寸不能为负")
	}
	if s.Context.Warn70 >= s.Context.Warn85 || s.Context.Warn85 >= s.Context.Warn95 {
		return d, errors.New("上下文阈值必须递增")
	}
	if s.Usage.DailyTokenWarn < 0 || s.Usage.MonthlyUSDWarn < 0 || math.IsNaN(s.Usage.MonthlyUSDWarn) || math.IsInf(s.Usage.MonthlyUSDWarn, 0) {
		return d, errors.New("用量阈值无效")
	}
	if s.Git.DevelopmentMode == "" {
		s.Git.DevelopmentMode = d.Git.DevelopmentMode
	}
	if !slices.Contains([]string{"local", "smart", "parallel"}, s.Git.DevelopmentMode) {
		return d, fmt.Errorf("默认开发模式无效")
	}
	if dir := s.Git.WorktreeDir; dir != "" && (!filepath.IsAbs(dir) || strings.ContainsRune(dir, 0)) {
		return d, errors.New("工作树目录必须为绝对路径")
	}
	if len(s.Agent.CustomPrompts) > 50 || len(s.Terminal.FavoriteCommands) > 100 {
		return d, errors.New("提示词或常用命令数量超限")
	}
	for _, p := range s.Agent.CustomPrompts {
		for _, v := range []string{p.ID, p.Name, p.Content} {
			if utf8.RuneCountInString(v) > 2000 {
				return d, errors.New("提示词字段超过 2000 字符")
			}
		}
	}
	for _, models := range s.Agent.RecentModels {
		if len(models) > 8 {
			return d, errors.New("每个代理最多保留 8 个最近模型")
		}
	}
	bindings := maps.Clone(d.Shortcuts.Bindings)
	for action, key := range s.Shortcuts.Bindings {
		if strings.TrimSpace(action) == "" {
			return d, errors.New("快捷键操作不能为空")
		}
		// 兼容旧配置中已移除的任务中心快捷键，避免升级后冲突报错。
		if action == "tasks" {
			continue
		}
		bindings[action] = key
	}
	seen := map[string]bool{}
	for action, key := range bindings {
		normalized := normalizeSettingsShortcut(key)
		if normalized == "" || seen[normalized] {
			return d, errors.New("快捷键格式错误或重复")
		}
		seen[normalized] = true
		bindings[action] = normalized
	}
	s.Shortcuts.Bindings = bindings
	return s, nil
}

var settingsKeyPattern = regexp.MustCompile(`^([A-Z0-9,./;=-]|F([1-9]|1[0-9]|2[0-4])|ENTER|SPACE|TAB|ESC|DELETE|BACKSPACE|UP|DOWN|LEFT|RIGHT|HOME|END)$`)

// normalizeSettingsShortcut 统一修饰键顺序和大小写，拒绝重复修饰键。
func normalizeSettingsShortcut(key string) string {
	parts := strings.Split(strings.ToUpper(strings.TrimSpace(key)), "+")
	last := parts[len(parts)-1]
	if !settingsKeyPattern.MatchString(last) {
		return ""
	}
	mods := parts[:len(parts)-1]
	var result []string
	for _, mod := range []string{"Ctrl", "Alt", "Shift", "Win"} {
		if slices.Contains(mods, strings.ToUpper(mod)) {
			result = append(result, mod)
		}
	}
	if len(result) != len(mods) || len(mods) == 0 && !(len(last) > 1 && last[0] == 'F') {
		return ""
	}
	if len(last) > 1 && last[0] != 'F' {
		last = last[:1] + strings.ToLower(last[1:])
	}
	return strings.Join(append(result, last), "+")
}

// loadGlobalSettings 在默认配置上解析旧文件，读取失败时保留原文件。
func loadGlobalSettings(path string) (globalSettings, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultGlobalSettings(), nil
	}
	if err != nil {
		return defaultGlobalSettings(), fmt.Errorf("读取全局设置: %w", err)
	}
	return decodeGlobalSettings(data)
}

func decodeGlobalSettings(data []byte) (globalSettings, error) {
	data = bytes.TrimPrefix(data, []byte("\uFEFF"))
	s := defaultGlobalSettings()
	// 先区分旧文件里未配置的截图键，避免默认组合与已有自定义键冲突。
	defaults := s.Shortcuts.Bindings
	s.Shortcuts.Bindings = map[string]string{}
	if err := json.Unmarshal(data, &s); err != nil {
		return defaultGlobalSettings(), fmt.Errorf("解析全局设置: %w", err)
	}
	if strings.TrimSpace(string(data)) == "null" {
		return defaultGlobalSettings(), errors.New("全局设置必须为对象")
	}
	if s.Shortcuts.Bindings != nil {
		used := map[string]bool{}
		for _, key := range s.Shortcuts.Bindings {
			used[normalizeSettingsShortcut(key)] = true
		}
		for _, action := range []string{"snip", "snipNew"} {
			if _, ok := s.Shortcuts.Bindings[action]; ok {
				continue
			}
			key := defaults[action]
			if used[key] {
				for _, mod := range []string{"Ctrl+Alt+Shift+", "Ctrl+Shift+", "Alt+Shift+", "Alt+", "Ctrl+", "Shift+"} {
					alt := mod + key[len(key)-1:]
					if !used[alt] {
						key = alt
						break
					}
				}
			}
			s.Shortcuts.Bindings[action] = key
		}
	}
	return normalizeSettings(s)
}

// 配置加载失败后仍可用默认值启动。首次有效保存前保留旧文件，避免布局自动保存覆盖原始内容。
func saveGlobalSettings(path string, s globalSettings) (globalSettings, error) {
	s, err := normalizeSettings(s)
	if err != nil {
		return s, err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return s, fmt.Errorf("编码全局设置: %w", err)
	}
	if old, readErr := os.ReadFile(path); readErr == nil {
		if _, decodeErr := decodeGlobalSettings(old); decodeErr != nil {
			if err := atomicWrite(path+".invalid-"+id()+".bak", old); err != nil {
				return s, fmt.Errorf("无法备份损坏的全局设置，原文件已保留: %w", err)
			}
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return s, fmt.Errorf("无法读取原全局设置: %w", readErr)
	}
	if err = atomicWrite(path, data); err != nil {
		return s, fmt.Errorf("保存全局设置: %w", err)
	}
	return s, nil
}

// syncWindowsAutostart 仅更新当前用户的 Orvix 启动项。
func syncWindowsAutostart(enable bool, exePath string) error {
	const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
	var key registry.Key
	var err error
	if enable {
		if !filepath.IsAbs(exePath) || !strings.EqualFold(filepath.Ext(exePath), ".exe") || strings.ContainsAny(exePath, "\"\r\n\x00") {
			return errors.New("启动程序路径无效")
		}
		key, _, err = registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	} else {
		key, err = registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("打开启动项: %w", err)
	}
	defer key.Close()
	if enable {
		err = key.SetStringValue("Orvix", `"`+exePath+`"`)
	} else {
		err = key.DeleteValue("Orvix")
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("更新 Orvix 启动项: %w", err)
	}
	return nil
}

// detectProjectRuleFiles 只检查固定位置的规则文件，不读取正文。
func detectProjectRuleFiles(dir string) []projectRuleFile {
	found := []projectRuleFile{}
	if dir == "" {
		return found
	}
	for _, rule := range []projectRuleFile{
		{Name: "AGENTS.md", NativeCLI: []string{"Codex"}},
		{Name: "CLAUDE.md", NativeCLI: []string{"Claude Code"}},
		{Name: ".cursorrules", NativeCLI: []string{"Cursor"}},
		{Name: ".github/copilot-instructions.md", NativeCLI: []string{"GitHub Copilot"}},
		{Name: "GEMINI.md", NativeCLI: []string{"Antigravity", "Gemini CLI"}},
	} {
		rule.Path = filepath.Join(dir, rule.Name)
		if info, err := os.Lstat(rule.Path); err == nil && info.Mode().IsRegular() {
			rule.Size = info.Size()
			found = append(found, rule)
		}
	}
	return found
}

// buildDiagnosticReport 只导出计数、开关和已知 CLI 名称，排除用户文本。
func buildDiagnosticReport(s globalSettings, projectCount, sessionCount int, missingCLI []string) map[string]any {
	missing := []string{}
	for _, name := range []string{"Codex", "Claude Code", "Antigravity"} {
		if slices.Contains(missingCLI, name) {
			missing = append(missing, name)
		}
	}
	return map[string]any{
		"os":                   runtime.GOOS,
		"arch":                 runtime.GOARCH,
		"projectCount":         projectCount,
		"sessionCount":         sessionCount,
		"missingCLI":           missing,
		"parallelLimit":        s.Agent.ParallelLimit,
		"pollIntervalMs":       s.Advanced.PollIntervalMs,
		"trayResident":         s.General.TrayResident,
		"shortcutsEnabled":     s.Shortcuts.Enabled,
		"maxSessions":          s.Privacy.MaxSessions,
		"rememberLayout":       s.Workbench.RememberLayout,
		"terminalHistoryLimit": s.Terminal.HistoryLimit,
		"soundEnabled":         s.Notifications.SoundEnabled,
		"flashTaskbar":         s.Notifications.FlashTaskbar,
	}
}
