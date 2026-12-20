package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// TestCodexProviderConfigGeneration 验证官方与中转站 config.toml 与 auth.json 合规生成且不含废弃字段。
func TestCodexProviderConfigGeneration(t *testing.T) {
	deprecated := []string{
		`wire_api = "chat"`,
		"disable_response_storage",
		"preferred_auth_method",
		"experimental_bearer_token",
	}

	official := string(renderCodexConfigTOML(codexOfficialBaseURL, true, "", "gpt-5.3-codex", "high"))
	if !strings.Contains(official, `cli_auth_credentials_store = "file"`) ||
		!strings.Contains(official, `model = "gpt-5.3-codex"`) ||
		!strings.Contains(official, `model_reasoning_effort = "high"`) ||
		strings.Contains(official, "model_provider") {
		t.Fatalf("官方 config.toml 生成异常：\n%s", official)
	}
	for _, bad := range deprecated {
		if strings.Contains(official, bad) {
			t.Fatalf("官方配置包含废弃字段 %q", bad)
		}
	}

	relay := string(renderCodexConfigTOML("https://openrouter.ai/api/v1", false, `OpenRouter "Pro"`, "openai/gpt-5.3-codex", "xhigh"))
	for _, want := range []string{
		`cli_auth_credentials_store = "file"`,
		`model_provider = "custom"`,
		`model = "openai/gpt-5.3-codex"`,
		`model_reasoning_effort = "xhigh"`,
		`[model_providers.custom]`,
		`name = "OpenRouter \"Pro\""`,
		`base_url = "https://openrouter.ai/api/v1"`,
		`wire_api = "responses"`,
		`requires_openai_auth = true`,
	} {
		if !strings.Contains(relay, want) {
			t.Fatalf("中转站 config.toml 缺少 %q：\n%s", want, relay)
		}
	}
	for _, bad := range deprecated {
		if strings.Contains(relay, bad) {
			t.Fatalf("中转站配置包含废弃字段 %q", bad)
		}
	}

	// 验证公开摘要能无损解析转义后的提供方名称和端点。
	home := t.TempDir()
	if err := atomicWrite(filepath.Join(home, "config.toml"), []byte(relay)); err != nil {
		t.Fatal(err)
	}
	summary := readCodexConfigPublic(home)
	if summary.Provider != `OpenRouter "Pro"` || summary.ServiceHost != "openrouter.ai" || summary.BaseURL != "https://openrouter.ai/api/v1" {
		t.Fatalf("公开摘要解析异常：%+v", summary)
	}

	rawAuth, err := renderCodexAuthJSON("sk-live-example-key")
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]string
	if err := json.Unmarshal(rawAuth, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["auth_mode"] != "apikey" || parsed["OPENAI_API_KEY"] != "sk-live-example-key" {
		t.Fatalf("auth.json 格式异常：%v", parsed)
	}
}

// TestCodexProviderCRUDAndProtection 验证托管账号增改、留空保钥与非托管只读保护。
func TestCodexProviderCRUDAndProtection(t *testing.T) {
	dir := t.TempDir()
	s := chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}

	// 1. 新建官方 OpenAI API 账号（自动分配名称与托管目录）。
	p1, err := s.addCodexProvider(codexProviderInput{
		Label:  "官方 API",
		Color:  "#0f7b55",
		Key:    "sk-original-official",
		Model:  "gpt-5.3-codex",
		Effort: "medium",
	})
	if err != nil {
		t.Fatalf("新建官方 API 账号失败：%v", err)
	}
	if p1.Name != "Codex" || !isManagedCodexHome(dir, p1.Home) || p1.Label != "官方 API" || p1.Color != "#0f7b55" {
		t.Fatalf("新建账号信息异常：%+v", p1)
	}
	if gotKey, err := readCodexAuthAPIKey(p1.Home); err != nil || gotKey != "sk-original-official" {
		t.Fatalf("读取官方账号密钥异常：%v", err)
	}

	// 2. 编辑同一官方账号：Key 留空保留原 Key，更新模型与推理强度。
	p1Updated, err := s.saveCodexProvider(codexProviderInput{
		Profile: p1.Name,
		Label:   "官方 API 升级",
		BaseURL: codexOfficialBaseURL,
		Key:     "",
		Model:   "gpt-5.4",
		Effort:  "high",
	})
	if err != nil {
		t.Fatalf("留空密钥更新托管账号失败：%v", err)
	}
	if p1Updated.Model != "gpt-5.4" || p1Updated.Effort != "high" || p1Updated.Label != "官方 API 升级" || p1Updated.Color != "#0f7b55" {
		t.Fatalf("更新后字段异常：%+v", p1Updated)
	}
	if gotKey, err := readCodexAuthAPIKey(p1.Home); err != nil || gotKey != "sk-original-official" {
		t.Fatalf("留空后原密钥丢失：%v", err)
	}

	// 3. 更换 BaseURL 时留空密钥必须拦截，防止旧密钥被发往新站点。
	if _, err := s.saveCodexProvider(codexProviderInput{
		Profile: p1.Name,
		Label:   "换站无新密钥",
		BaseURL: "https://relay.example.com/v1",
		Key:     "",
	}); err == nil {
		t.Fatal("更换接口地址时留空密钥未被拦截")
	}

	// 4. 更换 BaseURL 并提供新密钥时同步更新 config.toml 与 auth.json。
	if _, err := s.saveCodexProvider(codexProviderInput{
		Profile:      p1.Name,
		Label:        "中转站",
		BaseURL:      "https://relay.example.com/v1/",
		ProviderName: "MyRelay",
		Key:          "sk-new-relay-key",
		Model:        "openai/gpt-5.3-codex",
		Effort:       "low",
	}); err != nil {
		t.Fatalf("换站并更换密钥失败：%v", err)
	}
	if gotKey, err := readCodexAuthAPIKey(p1.Home); err != nil || gotKey != "sk-new-relay-key" {
		t.Fatalf("新密钥未写入：%v", err)
	}
	cfgSummary := readCodexConfigPublic(p1.Home)
	if cfgSummary.Provider != "MyRelay" || cfgSummary.BaseURL != "https://relay.example.com/v1" || cfgSummary.ServiceHost != "relay.example.com" {
		t.Fatalf("更新后的配置摘要异常：%+v", cfgSummary)
	}

	// 5. 运行中账号禁止修改配置。
	s.jobs[1] = &agentJob{profile: p1.Name}
	if _, err := s.saveCodexProvider(codexProviderInput{
		Profile: p1.Name,
		BaseURL: "https://relay.example.com/v1",
		Label:   "运行中修改",
	}); err == nil {
		t.Fatal("运行中账号未被禁止修改")
	}
	delete(s.jobs, 1)

	// 6. 挂载非托管用户目录：严禁 saveCodexProvider 覆写原 config.toml。
	unmanagedHome := t.TempDir()
	originalTOML := "# user custom config\nmodel = \"user-model\"\n"
	if err := os.WriteFile(filepath.Join(unmanagedHome, "config.toml"), []byte(originalTOML), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.profileChange("addProfile", agentProfile{Name: "Mounted", Home: unmanagedHome}); err != nil {
		t.Fatal(err)
	}
	if isManagedCodexHome(dir, unmanagedHome) {
		t.Fatal("非托管目录被误判为托管目录")
	}
	if _, err := s.saveCodexProvider(codexProviderInput{
		Profile: "Mounted",
		BaseURL: "https://relay.example.com/v1",
		Key:     "sk-should-not-write",
	}); err == nil || !strings.Contains(err.Error(), "手动挂载") {
		t.Fatalf("未拦截对非托管目录的覆写：%v", err)
	}
	afterRaw, err := os.ReadFile(filepath.Join(unmanagedHome, "config.toml"))
	if err != nil || string(afterRaw) != originalTOML {
		t.Fatalf("非托管目录原 config.toml 被改动：%q", string(afterRaw))
	}

	// 7. agent-homes/claude-* 不属于托管 Codex 目录。
	claudeDir := filepath.Join(dir, "agent-homes", "claude-123")
	if err := os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if isManagedCodexHome(dir, claudeDir) {
		t.Fatal("Claude 托管目录被误判为 Codex 托管目录")
	}
}

// TestCodexProviderURLAndHTTPProbe 验证 HTTPS/loopback 校验、禁止 302 重定向防泄密及模型拉取过滤。
func TestCodexProviderURLAndHTTPProbe(t *testing.T) {
	for _, bad := range []string{
		"http://relay.example.com/v1",
		"http://192.168.1.10:8080/v1",
		"https://user:pass@relay.example.com/v1",
		"https://relay.example.com/v1?api_key=123",
		"https://relay.example.com/v1#frag",
		"file:///etc/passwd",
		"ftp://relay.example.com/v1",
	} {
		if _, _, err := normalizeCodexBaseURL(bad); err == nil {
			t.Fatalf("非法地址未被拒绝：%q", bad)
		}
	}
	for _, tc := range []struct {
		in, want string
		official bool
	}{
		{"", codexOfficialBaseURL, true},
		{"https://api.openai.com/v1/", codexOfficialBaseURL, true},
		{"https://API.OPENAI.COM", codexOfficialBaseURL, true},
		{"https://OpenRouter.ai/api/v1/", "https://openrouter.ai/api/v1", false},
		{"http://127.0.0.1:8080/v1/", "http://127.0.0.1:8080/v1", false},
		{"http://localhost:3000/v1", "http://localhost:3000/v1", false},
	} {
		got, off, err := normalizeCodexBaseURL(tc.in)
		if err != nil || got != tc.want || off != tc.official {
			t.Fatalf("规范化失败 %q -> (%q, %v, %v)", tc.in, got, off, err)
		}
	}

	const secretKey = "sk-probe-super-secret"
	var leaked atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	var authHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.3-codex"},{"id":"openai/gpt-5.3-codex"},{"id":"gpt-5.3-codex"},{"id":"leak-` + secretKey + `"}]}`))
		case "/redirect/models":
			http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
		case "/unauth/models":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"raw secret ` + secretKey + `"}`))
		case "/empty/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	models, notice := probeCodexProviderModels(context.Background(), srv.URL+"/v1", secretKey)
	if authHeader != "Bearer "+secretKey {
		t.Fatalf("Authorization 请求头异常：%q", authHeader)
	}
	if !slices.Equal(models, []string{"gpt-5.3-codex", "openai/gpt-5.3-codex"}) || !strings.Contains(notice, "2 个模型") || !strings.Contains(notice, "ms") {
		t.Fatalf("模型探测结果异常：models=%v notice=%q", models, notice)
	}

	// 禁止 302 重定向防密钥泄露到第三方站点。
	rModels, rNotice := probeCodexProviderModels(context.Background(), srv.URL+"/redirect", secretKey)
	if len(rModels) != 0 || leaked.Load() != 0 || !strings.Contains(rNotice, "重定向") || !strings.Contains(rNotice, "302") {
		t.Fatalf("重定向未拦截或泄露密钥：leaked=%d notice=%q", leaked.Load(), rNotice)
	}

	// 401 报错不得泄露响应原文或密钥。
	_, unauthNotice := probeCodexProviderModels(context.Background(), srv.URL+"/unauth", secretKey)
	if !strings.Contains(unauthNotice, "401") || strings.Contains(unauthNotice, secretKey) {
		t.Fatalf("401 错误提示异常：%q", unauthNotice)
	}

	// 空模型目录仍提示连接成功。
	eModels, eNotice := probeCodexProviderModels(context.Background(), srv.URL+"/empty", secretKey)
	if eModels == nil || len(eModels) != 0 || !strings.Contains(eNotice, "连接成功") {
		t.Fatalf("空目录探测异常：models=%v notice=%q", eModels, eNotice)
	}

	// 验证 prepareCodexProviderProbe 托管读取与换站拦阻。
	dir := t.TempDir()
	s := chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	p, err := s.addCodexProvider(codexProviderInput{
		BaseURL: srv.URL + "/v1",
		Key:     secretKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotBase, gotKey, err := s.prepareCodexProviderProbe(codexProviderInput{Profile: p.Name})
	if err != nil || gotBase != srv.URL+"/v1" || gotKey != secretKey {
		t.Fatalf("托管账号行内测通参数准备失败：%q %v", gotBase, err)
	}
	if _, _, err := s.prepareCodexProviderProbe(codexProviderInput{
		Profile: p.Name,
		BaseURL: "https://other.example.com/v1",
		Key:     "",
	}); err == nil {
		t.Fatal("测通更换接口地址时留空密钥未被拦截")
	}
	mounted := t.TempDir()
	if err := s.profileChange("addProfile", agentProfile{Name: "Manual", Home: mounted}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.prepareCodexProviderProbe(codexProviderInput{Profile: "Manual"}); err == nil {
		t.Fatal("非托管目录未填密钥时应拦截")
	}
}

// TestCodexProbeThreeStatesAndConfigErrors 验证 readCodexHealth 三态、cli_diag 自定义提供方就绪及 config.toml 诊断。
func TestCodexProbeThreeStatesAndConfigErrors(t *testing.T) {
	// 1. 第三方中转站 API Key（大写 APIKEY 兼容）且剥离 URL 凭据与查询参数，同时读取默认模型、推理强度与速度模式，不查 rateLimits。
	const relayReplies = `{"id":1,"result":{}}
{"id":2,"result":{"account":{"type":"APIKEY"}}}
{"id":21,"result":{"config":{"model":"gpt-5.4","model_reasoning_effort":"high","service_tier":"fast","model_provider":"custom","model_providers":{"custom":{"name":"OpenRouter","base_url":"https://user:secret@openrouter.ai/api/v1?token=hide#top"}}}}}`
	var out strings.Builder
	h, err := readCodexHealth(strings.NewReader(relayReplies), &out)
	if err != nil || h.AuthMode != "apikey" || h.Login != "已登录（API 密钥）" || h.Quota != "" ||
		h.Provider != "OpenRouter" || h.ServiceHost != "openrouter.ai" || h.BaseURL != "https://openrouter.ai/api/v1" ||
		h.DefaultModel != "gpt-5.4" || h.DefaultEffort != "high" || !h.DefaultFast {
		t.Fatalf("中转站 API Key 探测异常：%+v %v", h, err)
	}
	tomlHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(tomlHome, "config.toml"), []byte("model = \"gpt-6.3-astra\"\nmodel_reasoning_effort = \"xhigh\"\nservice_tier = \"priority\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pub := readCodexConfigPublic(tomlHome)
	if pub.DefaultModel != "gpt-6.3-astra" || pub.DefaultEffort != "xhigh" || !pub.DefaultFast {
		t.Fatalf("config.toml 默认模型、强度或速度模式读取异常：%+v", pub)
	}
	if strings.Contains(out.String(), "account/rateLimits/read") {
		t.Fatal("API Key 模式不应查询 account/rateLimits/read")
	}

	// 2. 官方 OpenAI API Key（无自定义 base_url）展示 api.openai.com。
	const openaiKeyReplies = `{"id":1,"result":{}}
{"id":2,"result":{"account":{"type":"apiKey"}}}
{"id":21,"result":{"config":{"model_provider":"openai"}}}`
	out.Reset()
	h, err = readCodexHealth(strings.NewReader(openaiKeyReplies), &out)
	if err != nil || h.AuthMode != "apikey" || h.ServiceHost != "api.openai.com" || h.BaseURL != "" || h.Quota != "" {
		t.Fatalf("官方 API Key 探测异常：%+v %v", h, err)
	}

	// 3. 自定义提供方（account=null && requiresOpenaiAuth=false）不再误报未登录。
	const customReplies = `{"id":1,"result":{}}
{"id":2,"result":{"account":null,"requiresOpenaiAuth":false}}
{"id":21,"result":{"config":{"model_provider":"gateway","model_providers":{"gateway":{"name":"Corp GW","base_url":"https://gw.example.com/v1"}}}}}`
	out.Reset()
	h, err = readCodexHealth(strings.NewReader(customReplies), &out)
	if err != nil || h.AuthMode != "custom" || h.Login != "已配置（自定义提供方）" || h.Quota != "" || h.CheckedAt == 0 ||
		h.Provider != "Corp GW" || h.ServiceHost != "gw.example.com" || h.BaseURL != "https://gw.example.com/v1" {
		t.Fatalf("自定义提供方探测异常：%+v %v", h, err)
	}
	if strings.Contains(out.String(), "account/rateLimits/read") {
		t.Fatal("自定义提供方不应查询 account/rateLimits/read")
	}

	// 4. cli_diag 自定义提供方（account=nil && !requiresOpenaiAuth）标为 ready。
	f, tr := false, true
	dCustom := cliDiagnostic{Agent: "Codex", LoginStatus: "unknown"}
	applyCodexAccountDiag(&dCustom, false, &f)
	if dCustom.LoginStatus != "ready" {
		t.Fatalf("自定义提供方诊断应为 ready：%+v", dCustom)
	}
	dUnauth := cliDiagnostic{Agent: "Codex", LoginStatus: "unknown"}
	applyCodexAccountDiag(&dUnauth, false, &tr)
	if dUnauth.LoginStatus != "unauthenticated" {
		t.Fatalf("需要登录时诊断应为 unauthenticated：%+v", dUnauth)
	}

	// 5. config.toml 与 stderr 关键词脱敏识别。
	badHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(badHome, "config.toml"), []byte("[model_providers.custom]\nwire_api = \"chat\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if hint := diagnoseCodexProbeFailure(badHome, errors.New("exit 1")); !strings.Contains(hint, "wire_api") || !strings.Contains(hint, "responses") {
		t.Fatalf("未识别 wire_api = chat 错误：%q", hint)
	}

	// 注释里的 wire_api = "chat" 不应误报。
	okHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(okHome, "config.toml"), []byte("# wire_api = \"chat\"\n[model_providers.custom]\nwire_api = \"responses\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if hint := inspectCodexConfigIssues(okHome); hint != "" {
		t.Fatalf("注释中的 wire_api 误报：%q", hint)
	}

	// 废弃字段识别。
	depHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(depHome, "config.toml"), []byte("disable_response_storage = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if hint := diagnoseCodexProbeFailure(depHome, errors.New("failed")); !strings.Contains(hint, "已废弃字段") {
		t.Fatalf("未识别废弃字段：%q", hint)
	}

	// stderr 含密钥时绝不泄露密钥原文。
	const secret = "sk-must-never-leak-999"
	hint := diagnoseCodexProbeFailure(t.TempDir(), errors.New("failed to load config.toml: bearer "+secret))
	if hint == "" || strings.Contains(hint, secret) {
		t.Fatalf("脱敏失败或未给出配置提示：%q", hint)
	}
}

// TestCodexCheckModelOptionsCustomModels 验证自定义目录外模型放行基础推理强度并严格拦截 FastTier。
func TestCodexCheckModelOptionsCustomModels(t *testing.T) {
	catalog := []codexModel{
		{
			Model: "gpt-5.3-codex",
			SupportedReasoningEfforts: []struct{ ReasoningEffort string }{
				{ReasoningEffort: "medium"},
				{ReasoningEffort: "high"},
			},
			InputModalities: []string{"text"},
		},
	}

	// 目录外合法自定义模型：允许基础推理强度 low/medium/high/xhigh。
	for _, effort := range []string{"low", "medium", "high", "xhigh"} {
		q := agentRequest{Lead: "Codex", Model: "openai/gpt-5.3-codex", Effort: effort}
		if err := checkModelOptions(q, catalog); err != nil {
			t.Fatalf("自定义模型推理强度 %q 被误拦截：%v", effort, err)
		}
		if err := checkModelOptions(q, nil); err != nil {
			t.Fatalf("空目录下自定义模型推理强度 %q 被误拦截：%v", effort, err)
		}
	}

	// 目录外模型非法推理强度拦截。
	if err := checkModelOptions(agentRequest{Lead: "Codex", Model: "openai/gpt-5.3-codex", Effort: "max"}, catalog); err == nil {
		t.Fatal("非法推理强度 max 未被拦截")
	}

	// 目录外模型严格拦截 FastTier。
	for _, tier := range []string{"fast", "priority"} {
		if err := checkModelOptions(agentRequest{Lead: "Codex", Model: "openai/gpt-5.3-codex", FastTier: tier}, catalog); err == nil {
			t.Fatalf("自定义模型 FastTier=%q 未被拦截", tier)
		}
	}

	// 空模型或含控制字符的模型 ID 拦截。
	for _, badModel := range []string{"", "bad\nmodel", "bad model", "bad\"model"} {
		if err := checkModelOptions(agentRequest{Lead: "Codex", Model: badModel, Effort: "high"}, catalog); err == nil {
			t.Fatalf("非法模型 ID %q 未被拦截", badModel)
		}
	}

	// 目录内模型仍严格校验声明能力。
	if err := checkModelOptions(agentRequest{Lead: "Codex", Model: "gpt-5.3-codex", Effort: "low"}, catalog); err == nil {
		t.Fatal("目录内未声明的 low 档位未被拦截")
	}
	if err := checkModelOptions(agentRequest{Lead: "Codex", Model: "gpt-5.3-codex", FastTier: "priority"}, catalog); err == nil {
		t.Fatal("目录内未声明的 FastTier 未被拦截")
	}
}

// TestCodexProviderWorkspaceLoop 验证工作台事件循环中的测通、新建与更新回执且快照零明文密钥。
func TestCodexProviderWorkspaceLoop(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"PATH", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(key, dir)
	}
	original := currentSettings()
	defer storeSettings(original)
	settings := original
	settings.Agent.CLIPaths = nil
	storeSettings(settings)

	const secretKey = "sk-workspace-secret-never-in-packet"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+secretKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"custom-codex-1"}]}`))
	}))
	defer srv.Close()

	store := &chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	win := &workbenchWindow{make(chan chatCommand, 4), make(chan workspacePacket, 4), make(chan struct{})}
	updates := make(chan workspaceState, 1)
	updates <- workspaceState{Activate: true}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runWorkspaceLoop(store, nil, updates, func() (*workbenchWindow, error) { return win, nil }, nil)
	}()
	defer func() {
		close(updates)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("工作台未正常退出")
		}
	}()

	await := func(ready func(workspacePacket) bool) workspacePacket {
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		for {
			select {
			case p := <-win.packets:
				raw, _ := json.Marshal(p)
				if strings.Contains(string(raw), secretKey) {
					t.Fatal("workspacePacket 泄露了 API 密钥")
				}
				if ready(p) {
					return p
				}
			case <-timer.C:
				t.Fatal("等待工作台回执超时")
			}
		}
	}

	await(func(p workspacePacket) bool { return p.InstanceReady })

	// 1. probeCodexProvider 测通并返回模型列表。
	win.commands <- chatCommand{
		Action: "probeCodexProvider",
		SendID: 201,
		CodexProvider: codexProviderInput{
			BaseURL: srv.URL + "/v1",
			Key:     secretKey,
		},
	}
	probed := await(func(p workspacePacket) bool { return p.CodexProviderSeq == 201 && !p.CodexProviderBusy })
	if !slices.Equal(probed.CodexProviderModels, []string{"custom-codex-1"}) || !strings.Contains(probed.CodexProviderNotice, "1 个模型") {
		t.Fatalf("probeCodexProvider 回执异常：models=%v notice=%q", probed.CodexProviderModels, probed.CodexProviderNotice)
	}

	// 2. addCodexProvider 新建托管账号。
	win.commands <- chatCommand{
		Action: "addCodexProvider",
		SendID: 202,
		CodexProvider: codexProviderInput{
			Label:        "测试中转",
			BaseURL:      srv.URL + "/v1",
			ProviderName: "LocalRelay",
			Key:          secretKey,
			Model:        "custom-codex-1",
			Effort:       "high",
		},
	}
	added := await(func(p workspacePacket) bool { return p.CodexProviderSeq == 202 && !p.CodexProviderBusy })
	if added.CodexProviderNotice != "" || len(added.Configs) != 1 || added.Configs[0].Name != "Codex" || added.Configs[0].Model != "custom-codex-1" {
		t.Fatalf("addCodexProvider 回执异常：notice=%q configs=%+v", added.CodexProviderNotice, added.Configs)
	}

	// 等待首次自动 check 结束（因测试目录无 codex.exe，仍应补齐 Managed 与公开摘要）。
	checked := await(func(p workspacePacket) bool {
		h, ok := p.Health["Codex"]
		return ok && !h.Checking
	})
	if !checked.Health["Codex"].Managed || checked.Health["Codex"].BaseURL != srv.URL+"/v1" || checked.Health["Codex"].Provider != "LocalRelay" {
		t.Fatalf("探测后托管标记或公开摘要缺失：%+v", checked.Health["Codex"])
	}

	// 3. saveCodexProvider 留空密钥更新模型与名称。
	win.commands <- chatCommand{
		Action: "saveCodexProvider",
		SendID: 203,
		CodexProvider: codexProviderInput{
			Profile:      "Codex",
			Label:        "测试中转-改",
			BaseURL:      srv.URL + "/v1",
			ProviderName: "LocalRelay",
			Key:          "",
			Model:        "custom-codex-2",
			Effort:       "medium",
		},
	}
	updated := await(func(p workspacePacket) bool { return p.CodexProviderSeq == 203 && !p.CodexProviderBusy })
	if updated.CodexProviderNotice != "" || updated.Configs[0].Label != "测试中转-改" || updated.Configs[0].Model != "custom-codex-2" {
		t.Fatalf("saveCodexProvider 回执异常：notice=%q configs=%+v", updated.CodexProviderNotice, updated.Configs)
	}

	// 4. 用空 Key 行内测通已保存的托管账号。
	win.commands <- chatCommand{
		Action:        "probeCodexProvider",
		SendID:        204,
		CodexProvider: codexProviderInput{Profile: "Codex"},
	}
	rowProbed := await(func(p workspacePacket) bool { return p.CodexProviderSeq == 204 && !p.CodexProviderBusy })
	if !slices.Equal(rowProbed.CodexProviderModels, []string{"custom-codex-1"}) {
		t.Fatalf("行内托管测通异常：models=%v notice=%q", rowProbed.CodexProviderModels, rowProbed.CodexProviderNotice)
	}
}

// TestSanitizeProviderLabelAndUTF8 验证敏感提供方名称被清空且长中文按 UTF-8 字符边界安全截断。
func TestSanitizeProviderLabelAndUTF8(t *testing.T) {
	for _, sensitive := range []string{
		"sk-1234567890abcdef",
		"Bearer topSecretToken",
		"MySecretRelay",
		"api_key=abc123",
		"https://user:pass@relay.example.com",
		"Authorization: Basic dXNlcjpwYXNz",
	} {
		if got := sanitizeProviderLabel(sensitive); got != "" {
			t.Fatalf("敏感提供方名称 %q 未被清空，实际 %q", sensitive, got)
		}
	}
	if got := sanitizeProviderLabel("OpenRouter 中文节点"); got != "OpenRouter 中文节点" {
		t.Fatalf("正常名称被误伤：%q", got)
	}
	longCN := strings.Repeat("中转站", 30)
	got := sanitizeProviderLabel(longCN)
	if len(got) == 0 || len(got) > 64 || !utf8.ValidString(got) {
		t.Fatalf("长中文截断破坏 UTF-8 或超长：len=%d valid=%v got=%q", len(got), utf8.ValidString(got), got)
	}
}

// TestSaveCodexProviderSymmetricRollback 验证 saveCodexProvider 落盘失败时对称回滚 config.toml 与 auth.json。
func TestSaveCodexProviderSymmetricRollback(t *testing.T) {
	dir := t.TempDir()
	s := chatStore{file: filepath.Join(dir, "history.json"), jobs: agentSessions{}}
	p, err := s.addCodexProvider(codexProviderInput{
		Label:   "初始官方",
		BaseURL: codexOfficialBaseURL,
		Key:     "sk-old-official-key",
		Model:   "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(p.Home, "config.toml")
	authPath := filepath.Join(p.Home, "auth.json")
	origConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	origAuth, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}

	// 将 codex-profiles.json 替换为同名目录，触发 profileChange 落盘失败，验证 config.toml 与 auth.json 均完整回滚。
	profilesPath := filepath.Join(dir, "codex-profiles.json")
	if err := os.Remove(profilesPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(profilesPath, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.saveCodexProvider(codexProviderInput{
		Profile:      p.Name,
		Label:        "失败的新中转站",
		BaseURL:      "https://new-relay.example.com/v1",
		ProviderName: "NewRelay",
		Key:          "sk-new-relay-key",
	}); err == nil {
		t.Fatal("预期 profileChange 失败")
	}
	afterConfig, err := os.ReadFile(configPath)
	if err != nil || string(afterConfig) != string(origConfig) {
		t.Fatalf("config.toml 未回滚：%v\n%s", err, string(afterConfig))
	}
	afterAuth, err := os.ReadFile(authPath)
	if err != nil || string(afterAuth) != string(origAuth) {
		t.Fatalf("auth.json 未回滚：%v\n%s", err, string(afterAuth))
	}

	// 原先不存在 auth.json 时，失败回滚应删除新写入的 auth.json。
	if err := os.Remove(authPath); err != nil {
		t.Fatal(err)
	}
	if _, err := s.saveCodexProvider(codexProviderInput{
		Profile:      p.Name,
		Label:        "失败的新密钥",
		BaseURL:      "https://new-relay.example.com/v1",
		ProviderName: "NewRelay",
		Key:          "sk-ephemeral-key",
	}); err == nil {
		t.Fatal("预期 profileChange 失败")
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("原不存在的 auth.json 回滚后未被删除：%v", err)
	}
	afterConfig2, err := os.ReadFile(configPath)
	if err != nil || string(afterConfig2) != string(origConfig) {
		t.Fatalf("第二次失败后 config.toml 未回滚：%v", err)
	}
}
