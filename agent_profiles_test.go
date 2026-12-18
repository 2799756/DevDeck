package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestProfileSelection 检查名单、目录失效和子进程环境隔离。
func TestProfileSelection(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "profiles.json")
	profiles := agentProfiles{{Name: "Blue", Home: dir}, {Name: "Green", Home: t.TempDir()}}
	for _, bad := range []agentProfiles{nil, {{Name: "Blue", Home: "relative"}}, {profiles[0], {Name: "blue", Home: dir}}} {
		data, _ := json.Marshal(bad)
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadProfiles(file); err == nil {
			t.Fatal("无效配置被接受")
		}
	}
	data, _ := json.Marshal(profiles)
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadProfiles(file)
	if err != nil || !slices.Equal(got, profiles) {
		t.Fatal("实例顺序或配置错误", err)
	}
	if _, err = got.resolve("unknown"); err == nil {
		t.Fatal("未拒绝名单外实例")
	}
	got[1].Home = filepath.Join(dir, "missing")
	if _, err = got.resolve("Green"); err == nil {
		t.Fatal("失效目录被接受")
	}
	base := []string{"A=B", "codex_home=old", "CODEX_HOME=other", "OpenAI_API_KEY=mock", "codex_api_key=mock", "ANTHROPIC_API_KEY=mock", "CLAUDE_CONFIG_DIR=mock"}
	if !slices.Equal(profileEnv(base, dir), []string{"A=B", "CODEX_HOME=" + dir}) || base[1] != "codex_home=old" {
		t.Fatal("实例环境串用")
	}
}

// TestProfileOwnership 确保旧记录、切换实例和替换目录都无法复用原会话。
func TestProfileOwnership(t *testing.T) {
	dir := t.TempDir()
	profiles := agentProfiles{{Name: "Blue", Home: dir}, {Name: "Green", Home: t.TempDir()}}
	s := &chatSession{ID: 1, Project: "p", Dir: dir, Lead: "Codex", Thread: "original"}
	store := chatStore{profiles: profiles, items: []*chatSession{s}, jobs: agentSessions{}}
	cmd := chatCommand{Action: "send", ID: 1, Request: agentRequest{Project: "p", Lead: "Codex", Prompt: "test", Profile: "Blue"}}
	for _, p := range []agentProfile{{}, profiles[1], {Name: "Blue", Home: profiles[1].Home}} {
		s.Profile = p.Name
		s.ProfileKey = p.binding()
		if err := store.handle(cmd, map[string]string{"p": dir}); err == nil || len(store.jobs) != 0 {
			t.Fatal("错误绑定未被拦截")
		}
	}
}

// TestFirstRunProfiles 验证首次使用识别默认目录，显式配置、移除记录和本机限制始终优先。
func TestFirstRunProfiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	for _, name := range []string{".codex", ".claude"} {
		if err := os.Mkdir(filepath.Join(home, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		files map[string]agentProfiles
		want  []string
	}{
		{"首次使用", nil, []string{"Codex", "Claude"}},
		{"显式移除", map[string]agentProfiles{"codex-profiles.json": {}, "claude-profiles.json": {}}, nil},
		{"受限目录", map[string]agentProfiles{"codex-allowed.json": {{Name: "Work", Home: t.TempDir()}}}, []string{"Claude"}},
		{"已有配置", map[string]agentProfiles{"codex-profiles.json": {{Name: "Work", Home: t.TempDir()}}}, []string{"Work", "Claude"}},
		{"跨平台重名", map[string]agentProfiles{"claude-profiles.json": {{Name: "Codex", Home: t.TempDir()}}}, []string{"Codex"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for file, profiles := range tc.files {
				if err := writeProfileJSON(filepath.Join(dir, file), profiles); err != nil {
					t.Fatal(err)
				}
			}
			store := chatStore{file: filepath.Join(dir, "sessions.json")}
			if err := store.loadInstances(); err != nil || store.claudeError != "" {
				t.Fatal(err, store.claudeError)
			}
			var names []string
			for _, p := range store.profiles {
				names = append(names, p.Name)
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("账号 %v，期望 %v", names, tc.want)
			}
			if tc.files == nil {
				if store.profiles[0].Home != filepath.Join(home, ".codex") || store.profiles[0].Claude || !store.profiles[1].Claude {
					t.Fatal("默认账号目录或类型错误")
				}
				if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
					t.Fatal("自动识别不应写入配置", err)
				}
			}
		})
	}
}

// TestProfileManagedHome 验证首次登录自动分配独立目录，并遵守已有账号限制。
func TestProfileManagedHome(t *testing.T) {
	dir := t.TempDir()
	s := chatStore{file: filepath.Join(dir, "history.json")}
	for _, p := range []agentProfile{{Name: "A"}, {Name: "B", Claude: true}} {
		if err := s.profileChange("addLoginProfile", p); err != nil {
			t.Fatal(err)
		}
		got, err := s.profiles.resolve(p.Name)
		if err != nil || filepath.Dir(got.Home) != filepath.Join(dir, "agent-homes") {
			t.Fatal(got, err)
		}
	}
	if s.profiles[0].Home == s.profiles[1].Home {
		t.Fatal("账号目录未隔离")
	}
	if err := s.profileChange("addLoginProfile", agentProfile{Name: "A"}); err == nil {
		t.Fatal("允许重名")
	}
	s.allowed = agentProfiles{}
	if err := s.profileChange("addLoginProfile", agentProfile{Name: "C"}); err == nil {
		t.Fatal("绕过了账号限制")
	}
	files, err := os.ReadDir(filepath.Join(dir, "agent-homes"))
	if err != nil || len(files) != 2 {
		t.Fatal("失败后残留空目录", err)
	}
}

// TestProfileManagement 验证受限实例的增删改、运行保护和磁盘持久化。
func TestProfileManagement(t *testing.T) {
	dir := t.TempDir()
	a, b := agentProfile{Name: "A", Home: t.TempDir()}, agentProfile{Name: "B", Home: t.TempDir()}
	s := chatStore{file: filepath.Join(dir, "history.json"), allowed: agentProfiles{a, b}, jobs: agentSessions{}}
	if s.profileChange("addProfile", agentProfile{Name: "A", Home: b.Home}) == nil {
		t.Fatal("未拦截错误目录")
	}
	for _, p := range s.allowed {
		if err := s.profileChange("addProfile", p); err != nil {
			t.Fatal(err)
		}
	}
	b.Label = "Review"
	b.Role = "review"
	b.Model = "test"
	b.Effort = "medium"
	b.Limit = 1
	b.Timeout = 10
	if err := s.profileChange("saveProfile", b); err != nil {
		t.Fatal(err)
	}
	if err := s.profileChange("defaultProfile", b); err != nil {
		t.Fatal(err)
	}
	saved, err := loadProfiles(filepath.Join(dir, "codex-profiles.json"))
	if err != nil || !slices.Equal(saved, agentProfiles{b, a}) {
		t.Fatal("配置没有持久化", err)
	}
	s.jobs[9] = &agentJob{profile: "B"}
	cmd := chatCommand{Action: "send", ID: 2, Request: agentRequest{Project: "p", Lead: "Claude Code", Helper: "Codex", Profile: "B", Prompt: "check"}}
	if s.handle(cmd, map[string]string{"p": dir}) == nil || len(s.items) != 0 {
		t.Fatal("协作任务未受并发限制")
	}
	b.Disabled = true
	if s.profileChange("saveProfile", b) == nil || s.profileChange("removeProfile", b) == nil {
		t.Fatal("运行实例被禁用或移除")
	}
	delete(s.jobs, 9)
	if err := s.profileChange("saveProfile", b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.profiles.resolve("B"); err == nil {
		t.Fatal("禁用后仍可调用")
	}
	for _, p := range s.allowed {
		if err := s.profileChange("removeProfile", p); err != nil {
			t.Fatal(err)
		}
	}
	saved, err = loadProfiles(filepath.Join(dir, "codex-profiles.json"))
	if err != nil || saved == nil || len(saved) != 0 {
		t.Fatal("空配置恢复失败")
	}
}

// TestProfileLimits 验证切换默认实例后，旧实例不能覆盖当前额度。
func TestProfileLimits(t *testing.T) {
	p := agentProfiles{{Name: "a", Home: "one"}, {Name: "b", Home: "two"}}
	if !p.matchesCodex("a", "one") || p.matchesCodex("b", "one") || p.matchesCodex("a", "two") {
		t.Fatal("额度实例不匹配")
	}
	p[0].Disabled = true
	if p.matchesCodex("a", "one") {
		t.Fatal("禁用实例仍更新额度")
	}
}
