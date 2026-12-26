package main

import (
	"context"
	"encoding/json"
	"orvix/internal/mobilemodel"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCachedMobileModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	fixture := `{"models":[{"slug":"alpha","visibility":"list","default_reasoning_level":"high","supported_reasoning_levels":[{"effort":"high"},{"effort":"bogus"}]},{"slug":"beta","visibility":"hide"}]}`
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := serverConfig{cachedModels: cachedCodexModels(t.TempDir())}
	c := cfg.modelCatalog()
	if len(c.Models) != 2 || c.Models[1].Name != "alpha" || c.Models[1].Default != "high" || len(c.Models[1].Efforts) != 1 {
		t.Fatal(c)
	}
	if len(cachedCodexModels(home)) != 0 {
		t.Fatal("意外使用项目中的模型缓存")
	}
}

func TestMobileModelCommands(t *testing.T) {
	got := make(chan codexTurnRequest, 2)
	env := newRemoteTestEnv(t, true, &stubTurnRunner{fn: func(_ context.Context, req codexTurnRequest) (codexTurnResult, error) {
		got <- req
		return codexTurnResult{ThreadID: "th_test", Text: "done"}, nil
	}})
	env.srv.cfg.CodexModels = "alpha,beta"
	env.engine.cfg.CodexModels = env.srv.cfg.CodexModels
	cookie, csrf, _ := env.pairAndApprove(t, true)
	boot := env.call("GET", "/remote/v1/bootstrap", "", cookie, "")
	var data struct{ Catalog mobilemodel.Catalog }
	if err := json.Unmarshal(boot.Body.Bytes(), &data); err != nil || len(data.Catalog.Models) != 2 {
		t.Fatal("目录错误", boot.Body.String())
	}
	pick := mobilemodel.Selection{ID: data.Catalog.Models[1].ID, Effort: "xhigh"}
	send := func(id string, p mobilemodel.Selection) int {
		b, _ := json.Marshal(commandRequest{Action: "new", RequestID: id, Text: "测试", Selection: &p})
		return env.call("POST", "/remote/v1/commands", string(b), cookie, csrf).Code
	}
	if send("req-invalid", mobilemodel.Selection{ID: "injected"}) != 400 {
		t.Fatal("未拦截无效选择")
	}
	if code := send("req-model", pick); code != 200 {
		t.Fatal(code)
	}
	select {
	case req := <-got:
		if req.Model != "beta" || req.Effort != "xhigh" || req.Sandbox != "read-only" {
			t.Fatal("执行器参数错误")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未执行")
	}
	if send("req-model", pick) != 200 {
		t.Fatal("重试丢失回执")
	}
	pick.Write = true
	if send("req-model", pick) != 409 {
		t.Fatal("同编号改变权限被接受")
	}
	cfg := serverConfig{CodexSandbox: "read-only", CodexModels: "alpha,beta"}
	if _, err := cfg.modelFor(pick); err == nil {
		t.Fatal("越权写入")
	}
}
