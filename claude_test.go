package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"testing"
	"time"
)

// TestClaudeEnvironment 验证配置目录、认证隔离、只读参数与用量解析。
func TestClaudeEnvironment(t *testing.T) {
	dir := t.TempDir()
	env := claudeEnv([]string{"Path=ok", "claude_config_dir=test", "ANTHROPIC_API_KEY=mock", "CLAUDE_CODE_OAUTH_TOKEN=mock", "CODEX_HOME=mock"}, dir)
	if !slices.Equal(env, []string{"Path=ok", "CLAUDE_CONFIG_DIR=" + dir}) {
		t.Fatal("继承了其他实例的设置")
	}
}

// TestClaudeProfileModel 确保保存和发送使用同一套模型标识规则。
func TestClaudeProfileModel(t *testing.T) {
	dir := t.TempDir()
	for _, model := range []string{"", "sonnet", "opus[1m]", "claude-sonnet-4-6", "claude-opus-4-7[1m]", "--flag", "bad value", "[1m]"} {
		profiles := agentProfiles{{Name: "a", Home: dir, Claude: true, Model: model}}
		q := agentRequest{ID: 1, Lead: "Claude Code", Project: "p", Prompt: "hello", ClaudeModel: model}
		want := model != "--flag" && model != "bad value" && model != "[1m]"
		if (profiles.validate() == nil) != want || (q.validate(dir) == nil) != want {
			t.Errorf("模型保存与发送状态错误 %q", model)
		}
	}
}

// TestClaudeConfigDefaults 验证从 Claude settings.json 与 settings.local.json 读取默认模型与推理强度。
func TestClaudeConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	if m, e := readClaudeConfigDefaults(dir); m != "" || e != "" {
		t.Fatalf("空目录应返回空默认值：%q %q", m, e)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"opus","effortLevel":"high"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if m, e := readClaudeConfigDefaults(dir); m != "opus" || e != "high" {
		t.Fatalf("读取 settings.json 默认值失败：%q %q", m, e)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.local.json"), []byte(`{"effortLevel":"max"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if m, e := readClaudeConfigDefaults(dir); m != "opus" || e != "max" {
		t.Fatalf("settings.local.json 覆盖异常：%q %q", m, e)
	}
}

// TestClaudeProfileLifecycle 验证两类实例的独立存储、并发占用和历史归属。
func TestClaudeProfileLifecycle(t *testing.T) {
	dir := t.TempDir()
	a := agentProfile{Name: "A", Home: t.TempDir()}
	b := agentProfile{Claude: true, Name: "B", Home: t.TempDir(), Limit: 1}
	c := agentProfile{Claude: true, Name: "C", Home: t.TempDir()}
	s := chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	for _, p := range []agentProfile{a, b, c} {
		if err := s.profileChange("addProfile", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.profileChange("defaultProfile", c); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]agentProfiles{"codex-profiles.json": {a}, "claude-profiles.json": {c, b}} {
		got, err := loadProfiles(filepath.Join(dir, file))
		if err != nil || !slices.Equal(got, want) {
			t.Fatal("独立存储异常", file, err)
		}
	}
	forged := b
	forged.Claude = false
	if s.profileChange("saveProfile", forged) == nil {
		t.Fatal("允许跨类型变更")
	}
	s.jobs[99] = &agentJob{profile: a.Name, claude: b.Name}
	if s.running("B") != 1 || s.running("A") != 1 || s.profileChange("removeProfile", b) == nil {
		t.Fatal("协作任务保护无效")
	}
	q := agentRequest{Project: "p", Lead: "Claude Code", Helper: "Codex", ClaudeProfile: b.Name, Profile: a.Name, Prompt: "mock"}
	dirs := map[string]string{"p": dir}
	reject := func(q agentRequest) {
		t.Helper()
		if s.handle(chatCommand{Action: "send", ID: 1, Request: q}, dirs) == nil {
			t.Fatal("未拦截不允许的请求")
		}
	}
	if err := s.handle(chatCommand{Action: "send", ID: 1, Request: q}, dirs); err != nil {
		t.Fatal(err)
	}
	s.schedule(dirs, func(agentRequest, string) error { t.Fatal("超出实例上限不应启动"); return nil })
	if len(s.queue) != 1 {
		t.Fatal("满载应排队")
	}
	s.stop(s.items[0])
	delete(s.jobs, 99)
	s.items = []*chatSession{{ID: 1, Project: "p", Dir: dir, Lead: q.Lead, Helper: q.Helper, Profile: a.Name, ProfileKey: a.binding(), ClaudeProfile: c.Name, ClaudeKey: c.binding()}}
	reject(q)
	q.Profile = b.Name
	reject(q)
	q.Profile = a.Name
	q.ClaudeProfile = a.Name
	reject(q)
	view := s.snapshot(dirs, 1)[0]
	if view.ClaudeKey != "" || view.ProfileKey != "" {
		t.Fatal("快照用量或实例隔离异常")
	}
}

// TestLocalClaudeStatus 按需测试真实 CLI 状态，避免调用推理或回显账号。
func TestLocalClaudeStatus(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_CLAUDE") != "1" {
		t.Skip("仅在显式开启时运行")
	}
	if _, err := exec.LookPath("claude.exe"); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	h, err := probeClaude(ctx, t.TempDir(), filepath.Join(home, ".claude"))
	if err != nil || h.Login == "" {
		t.Fatal("登录检测失败", err)
	}
	t.Log(h.Login)
}
