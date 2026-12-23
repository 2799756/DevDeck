package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestModelCache 验证跨启动恢复、账号隔离、过期清理和损坏回退。
func TestModelCache(t *testing.T) {
	dir := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	key := codexCacheKey(dir)
	cache, finish := openModelCache(dir, true)
	for _, id := range []string{a, b} {
		cache.LastGoogle = id
		cache.Entries[id] = modelSnapshot{Saved: time.Now(), Google: &agyCatalog{Models: []string{id}}}
		cache.save()
	}
	cache.Entries[key] = modelSnapshot{Saved: time.Now(), Codex: []codexModel{{Model: "sample"}}}
	cache.Entries["expired"] = modelSnapshot{Saved: time.Now().Add(-8 * 24 * time.Hour), Codex: []codexModel{{Model: "old"}}}
	cache.save()
	finish()
	got, _ := openModelCache(dir, false)
	if got.LastGoogle != b || len(got.Entries) != 3 || got.Entries[a].Google.Models[0] != a || got.Entries[b].Google.Models[0] != b || got.Entries[key].Codex[0].Model != "sample" {
		t.Fatal("模型缓存隔离失败")
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if codexCacheKey(dir) == key {
		t.Fatal("切换登录后仍复用旧目录")
	}
	if err := os.WriteFile(filepath.Join(dir, "model-catalogs.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	got, _ = openModelCache(dir, false)
	if len(got.Entries) != 0 {
		t.Fatal("损坏的缓存未清空")
	}
}

// TestAgyAccountIsolation 验证登录识别、独立偏好、换号后原生会话及排队保护。
func TestAgyAccountIsolation(t *testing.T) {
	a, err := agyIdentity("Signed in as Alice@example.invalid (Google OAuth).")
	b, _ := agyIdentity("Signed in as bob@example.invalid (Google OAuth).")
	same, _ := agyIdentity("Signed in as alice@example.invalid (Other).")
	if err != nil || a != same || b == a || b == "" || strings.Contains(a, "@") {
		t.Fatal("身份校验错误")
	}
	if _, err := agyIdentity("unexpected response"); err == nil {
		t.Fatal("未识别的登录回执不应通过")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "agy-accounts.json")
	p := workspacePacket{AgyCurrent: a, AgyCatalog: &agyCatalog{Models: []string{"sample"}, Efforts: map[string][]string{"sample": {"high"}}}}
	pref := agyAccount{ID: a, Label: "工作", Model: "sample", Effort: "high"}
	if err := p.changeAgyAccount(file, pref, false); err != nil {
		t.Fatal(err)
	}
	p.AgyCurrent = b
	c, _ := agyIdentity("Signed in as carol@example.invalid (Google OAuth).")
	if p.changeAgyAccount(file, agyAccount{ID: c, Label: "未保存非活跃"}, false) == nil {
		t.Fatal("跨账号新建设置")
	}
	if p.changeAgyAccount(file, agyAccount{ID: a, Label: "工作", Model: "other", Effort: "low"}, false) == nil {
		t.Fatal("跨账号修改模型与推理强度")
	}
	savedCatalog := p.AgyCatalog
	p.AgyCatalog = nil
	if err := p.changeAgyAccount(file, agyAccount{ID: a, Label: "工作重命名"}, false); err != nil {
		t.Fatal("非活跃已保存账号应允许改名", err)
	}
	if p.AgyAccounts[0].Label != "工作重命名" || p.AgyAccounts[0].Model != "sample" || p.AgyAccounts[0].Effort != "high" {
		t.Fatal("非活跃改名应保留原模型偏好")
	}
	if err := p.changeAgyAccount(file, agyAccount{ID: a, Label: "工作"}, false); err != nil {
		t.Fatal(err)
	}
	p.AgyCatalog = savedCatalog
	if err := p.changeAgyAccount(file, agyAccount{ID: b, Label: "私人"}, false); err != nil {
		t.Fatal(err)
	}
	items, err := loadAgyAccounts(file)
	if err != nil || len(items) != 2 || items[0] != pref {
		t.Fatal("账号偏好未恢复")
	}
	if err := p.changeAgyAccount(file, pref, true); err != nil || len(p.AgyAccounts) != 1 {
		t.Fatal("移除偏好异常")
	}
	st := chatStore{jobs: agentSessions{}}
	s := &chatSession{ID: 1, Lead: "Antigravity", Thread: "session-A", Project: "p", Dir: dir, AgyProfile: a}
	st.items = []*chatSession{s}
	q := agentRequest{Lead: s.Lead, Project: "p", Prompt: "current", agyProfile: b}
	if st.bindInstances(&q, s) == nil || matchAgyAccount(a, b) == nil {
		t.Fatal("旧会话错误续聊")
	}
	q.agyProfile = ""
	if err := st.bindInstances(&q, s); err != nil || q.agyProfile != a {
		t.Fatal("丢失原账号")
	}
	s.Follows = []followEntry{{ID: 1, Prompt: "queued", AgyProfile: b}}
	if st.sendFollow(s) == nil || len(s.Follows) != 1 {
		t.Fatal("换号后队列错误推进")
	}
	st.queue = []agentRequest{{Lead: "Codex", Helper: "Antigravity"}}
	if !st.agyInUse(a) {
		t.Fatal("协作排队期间不能移除相关账号")
	}
}

// TestLocalAgyIdentity 仅检查本机官方登录回执，不写入账号或发出对话。
func TestLocalAgyIdentity(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_AGY_STATUS") != "1" {
		t.Skip("只在本机显式检查登录状态")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	base = filepath.Join(base, "DevDeck")
	accounts, err := loadAgyAccounts(filepath.Join(base, "agy-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var home string
	for _, a := range accounts {
		if a.Default && a.SignedIn {
			home = agyProfileHome(base, a.ID)
		}
	}
	if home == "" {
		t.Skip("未授权独立默认账号")
	}
	id, err := currentAgyAccount(withAgyHome(ctx, home), t.TempDir())
	if err != nil || len(id) != 64 {
		t.Fatal("无法确认当前 Google 登录", err)
	}
}
