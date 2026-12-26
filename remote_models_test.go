package main

import (
	"encoding/json"
	"orvix/internal/mobilemodel"
	"strings"
	"testing"
)

func TestRemoteModelChoice(t *testing.T) {
	store, p, c := remoteCommandFixture(t)
	p.Configs = agentProfiles{{Name: "local-a", Home: t.TempDir(), Label: "工作"}, {Name: "local-b", Home: t.TempDir(), Label: "mail@example.org"}, {Name: "off", Disabled: true}, {Name: "claude-main", Claude: true, Home: t.TempDir(), Label: "研发"}}
	store.profiles = p.Configs
	p.Profiles = []string{"local-a", "local-b"}
	m := codexModel{Model: "model-a", SupportedReasoningEfforts: []struct{ ReasoningEffort string }{{"high"}, {"xhigh"}}}
	p.Models = []codexModel{m}
	p.Catalogs = map[string]instanceCatalog{"local-b": {Models: []codexModel{m}}}
	p.AgyCurrent = "custom"
	p.AgyCatalog = &agyCatalog{Models: []string{"gemini-4-neon"}, Efforts: map[string][]string{"gemini-4-neon": {"high", "xhigh"}}, DefaultModel: "gemini-4-neon"}
	catalog := p.remoteModels("p")
	raw, _ := json.Marshal(catalog)
	for _, secret := range []string{"local-a", "local-b", "mail@example.org", "claude-main", p.Configs[0].Home} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("目录暴露实例信息 %s", raw)
		}
	}
	pick := mobilemodel.Selection{ID: mobilemodel.ID("Codex", "local-b", "model-a"), Effort: "xhigh"}
	c.request.Selection = &pick
	for _, bad := range []mobilemodel.Selection{{ID: "invalid"}, {ID: pick.ID, Effort: "low"}, {ID: pick.ID, Write: true}} {
		c.request.Selection = &bad
		if _, err := c.execute(store, p, true); err == nil || len(store.queue) != 0 {
			t.Fatal("接受越权选择", bad)
		}
	}
	c.request.Selection = &pick
	p.Configs[1].Disabled = true
	if _, err := c.execute(store, p, true); err == nil {
		t.Fatal("接受已停用账号")
	}
	p.Configs[1].Disabled = false
	id, err := c.execute(store, p, true)
	if err != nil {
		t.Fatal(err)
	}
	req := store.queue[0]
	if req.Profile != "local-b" || req.Effort != "xhigh" || req.Model != "model-a" || req.Write || req.AllowSwitch || !req.remote {
		t.Fatalf("模型未传递 %s", req.Lead)
	}
	s := store.items[0]
	for _, next := range []struct{ lead, profile, model, effort string }{{"Claude Code", "claude-main", "sonnet", "medium"}, {"Antigravity", "custom", "gemini-4-neon", "xhigh"}, {"Codex", "local-a", "model-a", "high"}} {
		c.request = remoteCommandRequest{ID: id, Action: "stop", RequestID: "stop", Version: remoteVersion(s)}
		if _, err := c.execute(store, p, true); err != nil {
			t.Fatal(err)
		}
		choice := mobilemodel.Selection{ID: mobilemodel.ID(next.lead, next.profile, next.model), Effort: next.effort}
		c.request = remoteCommandRequest{ID: id, Action: "send", RequestID: "switch", Version: remoteVersion(s), Text: "继续", Selection: &choice}
		if _, err := c.execute(store, p, true); err != nil {
			t.Fatal(next.lead, err)
		}
		if remotePick(s) != choice || !store.queue[0].AllowSwitch || !store.queue[0].remote || !remoteSafeSession(s) || p.Selected != 88 {
			t.Fatal("切换未保留会话、权限或桌面选择", s.Lead, remotePick(s), choice)
		}
	}
}
