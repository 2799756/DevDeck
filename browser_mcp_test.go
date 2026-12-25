package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeBrowserExec struct {
	origin    string
	shotDir   string
	calls     []browserShellReq
	handler   func(req browserShellReq) (any, error)
	curState  browserSnapshotState
	lastSaved string
}

func (f *fakeBrowserExec) call(_ context.Context, req browserShellReq) (json.RawMessage, error) {
	f.calls = append(f.calls, req)
	if f.handler != nil {
		v, err := f.handler(req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}
	return []byte(`{"ok":true}`), nil
}

func (f *fakeBrowserExec) state() browserSnapshotState { return f.curState }
func (f *fakeBrowserExec) forbiddenOrigin() string     { return f.origin }
func (f *fakeBrowserExec) saveScreenshot(base64PNG string) (string, error) {
	b := &browserBridge{screenshotDir: f.shotDir}
	p, err := b.saveScreenshot(base64PNG)
	f.lastSaved = p
	return p, err
}

// TestValidateBrowserURL 验证网址规范化、危险协议拦截以及当前工作台自身端口防护。
func TestValidateBrowserURL(t *testing.T) {
	hostOrigin := "http://127.0.0.1:41234/"
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"localhost:5173", "http://localhost:5173", false},
		{":3000/app", "http://127.0.0.1:3000/app", false},
		{"127.0.0.1:18765", "http://127.0.0.1:18765", false},
		{"https://example.com/demo", "https://example.com/demo", false},
		{"about:blank", "about:blank", false},
		{"http://127.0.0.1:41234/", "", true},
		{"http://localhost:41234/api/settings", "", true},
		{"file:///C:/Windows/win.ini", "", true},
		{"javascript:alert(1)", "", true},
		{"chrome://settings", "", true},
		{"", "", true},
	}
	for _, tc := range cases {
		got, err := validateBrowserURL(tc.raw, hostOrigin)
		if (err != nil) != tc.wantErr {
			t.Fatalf("validateBrowserURL(%q) err = %v, wantErr = %v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("validateBrowserURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// TestParseCDPKey 验证快捷键组合和常见功能键到 CDP 按键描述的转换。
func TestParseCDPKey(t *testing.T) {
	k := parseCDPKey("Control+K")
	if k.modifiers != 2 || k.vk != 'K' || k.code != "KeyK" || k.text != "" {
		t.Fatalf("Control+K 解析异常: %+v", k)
	}
	enter := parseCDPKey("Enter")
	if enter.vk != 13 || enter.text != "\r" || enter.key != "Enter" {
		t.Fatalf("Enter 解析异常: %+v", enter)
	}
	esc := parseCDPKey("Esc")
	if esc.vk != 27 || esc.key != "Escape" {
		t.Fatalf("Esc 解析异常: %+v", esc)
	}
}

// TestBrowserMCPProtocolAndTools 验证 MCP 鉴权、握手、工具清单、导航防护和截图回传。
func TestBrowserMCPProtocolAndTools(t *testing.T) {
	pngData := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake-png-payload"))
	exec := &fakeBrowserExec{
		origin:  "http://127.0.0.1:45555/",
		shotDir: t.TempDir(),
		handler: func(req browserShellReq) (any, error) {
			switch req.Op {
			case "open":
				return map[string]any{"tabId": "tab-1", "url": req.URL, "title": "Preview", "consoleErrors": 0}, nil
			case "snapshot":
				return map[string]any{"tree": "Page: Preview\n- [e1] button \"Submit\""}, nil
			case "screenshot":
				return map[string]any{"data": pngData, "url": "http://localhost:5173/", "title": "Preview"}, nil
			case "eval":
				return map[string]any{"value": true}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	}
	srv := newBrowserMCPServer(exec, "secret-token-123")
	post := func(token string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/browser-mcp", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. 鉴权失败与方法检查。
	if rec := post("wrong", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未授权应返回 401，实际 %d", rec.Code)
	}
	getReq := httptest.NewRequest(http.MethodGet, "/api/browser-mcp", nil)
	getReq.Header.Set("Authorization", "Bearer secret-token-123")
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应返回 405，实际 %d", getRec.Code)
	}

	// 2. initialize + notifications/initialized + tools/list。
	initRec := post("secret-token-123", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if initRec.Code != http.StatusOK || initRec.Header().Get("Mcp-Session-Id") == "" || !strings.Contains(initRec.Body.String(), `"devdeck_browser"`) {
		t.Fatalf("initialize 响应异常: %d %s", initRec.Code, initRec.Body.String())
	}
	notifRec := post("secret-token-123", `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("通知应返回 202，实际 %d", notifRec.Code)
	}
	listRec := post("secret-token-123", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var listResp struct {
		Result struct {
			Tools []mcpToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Result.Tools) != 11 {
		t.Fatalf("tools/list 异常: %v count=%d", err, len(listResp.Result.Tools))
	}

	// 3. browser_open 拒绝工作台自身端口，放行其他本地端口。
	blockedRec := post("secret-token-123", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_open","arguments":{"url":"http://127.0.0.1:45555/"}}}`)
	if !strings.Contains(blockedRec.Body.String(), `"isError":true`) {
		t.Fatalf("访问宿主机自身端口应被拦截: %s", blockedRec.Body.String())
	}
	openRec := post("secret-token-123", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_open","arguments":{"url":"localhost:5173"}}}`)
	if !strings.Contains(openRec.Body.String(), `http://localhost:5173`) || strings.Contains(openRec.Body.String(), `"isError":true`) {
		t.Fatalf("browser_open 失败: %s", openRec.Body.String())
	}

	// 4. browser_snapshot 返回精简文本树，browser_screenshot 同时返回图片块与临时路径。
	snapRec := post("secret-token-123", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"browser_snapshot","arguments":{}}}`)
	if !strings.Contains(snapRec.Body.String(), `[e1] button`) {
		t.Fatalf("browser_snapshot 输出异常: %s", snapRec.Body.String())
	}
	shotRec := post("secret-token-123", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"browser_screenshot","arguments":{}}}`)
	if !strings.Contains(shotRec.Body.String(), `"type":"image"`) || exec.lastSaved == "" {
		t.Fatalf("browser_screenshot 输出异常: %s", shotRec.Body.String())
	}
	if _, err := os.Stat(exec.lastSaved); err != nil {
		t.Fatalf("截图文件未落盘: %v", err)
	}

	// 5. browser_wait 条件满足时立即返回；可选 MCP 探测接口返回空列表不报错。
	waitRec := post("secret-token-123", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"browser_wait","arguments":{"text":"Done","timeout_ms":1000}}}`)
	if !strings.Contains(waitRec.Body.String(), `Condition satisfied`) {
		t.Fatalf("browser_wait 输出异常: %s", waitRec.Body.String())
	}
	resListRec := post("secret-token-123", `{"jsonrpc":"2.0","id":8,"method":"resources/templates/list"}`)
	if !strings.Contains(resListRec.Body.String(), `"resourceTemplates":[]`) {
		t.Fatalf("resources/templates/list 响应异常: %s", resListRec.Body.String())
	}
	// 6. Codex OAuth 刷新令牌被撤销时返回明确的重登诊断，而非泛化提示。
	diag := agentDiagnosis("", "Your access token could not be refreshed because your refresh token was revoked. Please log out and sign in again. unauthorized")
	if !strings.Contains(diag, "重新登录") {
		t.Fatalf("token_revoked 诊断提示不明确: %s", diag)
	}
}

// TestBrowserBridgeIPCAndClients 验证桥接 RPC、事件回传及三家 CLI 的 MCP 注入配置。
func TestBrowserBridgeIPCAndClients(t *testing.T) {
	var events []string
	bridge := newBrowserBridge("http://127.0.0.1:41000/", func(name string, _ any) {
		events = append(events, name)
	})
	bridge.sendFn = func(d shellDirective) error {
		go func() {
			raw, _ := json.Marshal(shellOutbound{Kind: "resp", ID: d.ID, Result: json.RawMessage(`{"open":true}`)})
			bridge.handleShellFrame(raw)
		}()
		return nil
	}
	res, err := bridge.call(t.Context(), browserShellReq{Op: "status"})
	if err != nil || !strings.Contains(string(res), `"open":true`) {
		t.Fatalf("bridge.call 失败: %v %s", err, res)
	}
	stEvt, _ := json.Marshal(shellOutbound{Kind: "event", Event: "state", Result: json.RawMessage(`{"open":true,"activeTabId":"tab-1","tabs":[{"id":"tab-1","url":"http://localhost:5173","title":"App"}]}`)})
	bridge.handleShellFrame(stEvt)
	pickEvt, _ := json.Marshal(shellOutbound{Kind: "event", Event: "picked", Result: json.RawMessage(`{"url":"http://localhost:5173","tag":"button","selector":"#save"}`)})
	bridge.handleShellFrame(pickEvt)
	if !bridge.state().Open || len(bridge.state().Tabs) != 1 || len(events) != 2 {
		t.Fatalf("桥接事件处理异常: state=%+v events=%v", bridge.state(), events)
	}

	// Codex CLI 参数不含明文令牌，令牌仅放进子进程环境。
	cfg := &browserMCPConfig{URL: "http://127.0.0.1:42000/api/browser-mcp", Token: "tok-xyz"}
	cArgs, cEnv := codexBrowserMCPArgs(cfg)
	if len(cArgs) != 4 || strings.Contains(strings.Join(cArgs, " "), "tok-xyz") || len(cEnv) != 1 || cEnv[0] != "DEVDECK_BROWSER_MCP_TOKEN=tok-xyz" {
		t.Fatalf("Codex MCP 参数生成异常: args=%v env=%v", cArgs, cEnv)
	}

	// Claude Code 临时 MCP JSON 正确落盘并在清理后删除。
	mcpFile, cleanup, err := writeClaudeBrowserMCPConfig(cfg)
	if err != nil || mcpFile == "" {
		t.Fatalf("writeClaudeBrowserMCPConfig 失败: %v", err)
	}
	rawCfg, err := os.ReadFile(mcpFile)
	if err != nil || !strings.Contains(string(rawCfg), cfg.URL) || !strings.Contains(string(rawCfg), "Bearer tok-xyz") {
		t.Fatalf("Claude MCP 临时文件内容异常: %v %s", err, rawCfg)
	}
	cleanup()
	if _, err := os.Stat(mcpFile); !os.IsNotExist(err) {
		t.Fatalf("Claude MCP 临时文件未清理: %v", err)
	}

	// Antigravity ACP 在服务端声明 mcpCapabilities.http 时自动注入 devdeck_browser。
	dir := t.TempDir()
	var out bytes.Buffer
	initHTTP := `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"mcpCapabilities":{"http":true},"sessionCapabilities":{"close":{}}}}}`
	sessNew := `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s-browser","cwd":` + jsonString(dir) + `,"configOptions":[{"id":"mode","category":"mode","currentValue":"auto","options":[{"value":"auto","name":"Auto"}]}]}}`
	promptEnd := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-browser","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ok"}}}}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}` + "\n" +
		`{"jsonrpc":"2.0","id":4,"result":{}}`
	frames := strings.Join([]string{initHTTP, sessNew, promptEnd}, "\n") + "\n"
	q := agentRequest{ID: 1, Lead: "Antigravity", Write: true, Permission: "auto", Prompt: "检查页面", browserMCP: cfg}
	var stat callStat
	body, err := agyTurn(t.Context(), strings.NewReader(frames), &out, q, dir, q.Prompt, &stat, nil, func(agentEvent) {})
	if err != nil || body != "ok" {
		t.Fatalf("agyTurn 注入 MCP 失败: %v body=%q", err, body)
	}
	if !strings.Contains(out.String(), `"devdeck_browser"`) || !strings.Contains(out.String(), cfg.URL) {
		t.Fatalf("ACP session/new 未包含 devdeck_browser MCP: %s", out.String())
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(filepath.Clean(s))
	return string(b)
}

var _ io.Reader = (*strings.Reader)(nil)

// TestBrowserMCPInstruction 验证提示与本轮开放的浏览器和凭据工具一致。
func TestBrowserMCPInstruction(t *testing.T) {
	cfg := browserMCPConfig{URL: "http://localhost", Token: "test", ServiceURLs: []string{"http://localhost:1234"}}
	if browserMCPInstruction(nil) != "" || browserMCPInstruction(&browserMCPConfig{URL: cfg.URL}) != "" {
		t.Fatal("无连接时不应提示工具")
	}
	hint := browserMCPInstruction(&cfg)
	if !strings.Contains(hint, "devdeck_browser") || !strings.Contains(hint, cfg.ServiceURLs[0]) || strings.Contains(hint, "request_secret") || strings.Contains(hint, "browser_open") {
		t.Fatal(hint)
	}
	for _, readOnly := range []bool{false, true} {
		bound := cfg
		release := bindSecretScope(&bound, 42, &secretScope{readOnly: readOnly, ctx: t.Context()})
		got := browserMCPInstruction(&bound)
		release()
		if !strings.Contains(got, "request_secret") || strings.Contains(got, "devdeck_browser") == readOnly || strings.Contains(got, "GET/HEAD") != readOnly || strings.Contains(got, cfg.ServiceURLs[0]) == readOnly {
			t.Fatal(got)
		}
		if strings.Contains(browserMCPInstruction(&bound), "request_secret") {
			t.Fatal("授权解绑后仍提示密钥工具")
		}
	}
}
