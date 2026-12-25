package main

import (
	"context"
	"encoding/json"
	"golang.org/x/sys/windows"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSecretRelay 三种协议仅向原账号提交一次代调结果。
func TestSecretRelay(t *testing.T) {
	for _, protocol := range []string{"chat", "responses", "messages"} {
		t.Run(protocol, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "HTTP 200") {
					if strings.Contains(string(body), "\"tools\"") {
						t.Error("重复声明工具")
					}
					io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"content":[{"type":"text","text":"ok"}],"output":[{"content":[{"type":"output_text","text":"ok"}]}],"usage":{"total_tokens":4}}`)
					return
				}
				if !strings.Contains(string(body), "request_secret") {
					t.Error("缺少授权工具")
				}
				switch protocol {
				case "messages":
					io.WriteString(w, `{"content":[{"type":"tool_use","id":"a","name":"request_secret","input":{"mode":"https"}}],"usage":{"total_tokens":3}}`)
				case "responses":
					io.WriteString(w, `{"output":[{"type":"function_call","call_id":"a","name":"request_secret","arguments":"{\"mode\":\"https\"}"}],"usage":{"total_tokens":3}}`)
				default:
					io.WriteString(w, `{"choices":[{"message":{"tool_calls":[{"id":"a","function":{"name":"request_secret","arguments":"{\"mode\":\"https\"}"}}]}}],"usage":{"total_tokens":3}}`)
				}
			}))
			defer srv.Close()
			a := relayAccount{relayInfo: relayInfo{Name: "test", Base: srv.URL, Model: "model", Protocol: protocol}, Key: "demo-key"}
			a.grant = func(_ context.Context, raw json.RawMessage) (string, error) {
				if !strings.Contains(string(raw), "https") {
					t.Fatal("参数缺失")
				}
				return "HTTP 200", nil
			}
			var stat callStat
			ans, err := a.turn(t.Context(), "test", &stat)
			if err != nil || ans != "ok" || stat.Tokens == nil || stat.Tokens.Total != 7 {
				t.Fatal("代调结果异常", err)
			}
		})
	}
}

// TestSecretDomain 验证保存后精确绑定域名并阻止文件授权降级。
func TestSecretDomain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.dpapi")
	v, err := openSecretVault(path)
	if err != nil {
		t.Fatal(err)
	}
	request := func(mode, addr string) *agentJob {
		return &agentJob{secret: &secretRequest{ID: "a", Mode: mode, URL: addr, ctx: t.Context(), reply: make(chan secretGrant, 1)}}
	}
	grant := chatCommand{ApprovalID: "a", Action: "allowSecret", Text: "test-key", SecretLabel: "test", SaveSecret: true}
	if err = request("https", "https://example.org/test").resolveSecret(grant, v); err != nil {
		t.Fatal(err)
	}
	v, err = openSecretVault(path)
	if err != nil {
		t.Fatal(err)
	}
	grant = chatCommand{ApprovalID: "a", Action: "allowSecret", SecretName: "test", AllowSecretFile: true}
	if request("file", "").resolveSecret(grant, v) == nil || request("https", "https://example.org.evil.net/").resolveSecret(grant, v) == nil {
		t.Fatal("域名限制失效")
	}
	if err = request("https", "https://example.org/").resolveSecret(grant, v); err != nil {
		t.Fatal(err)
	}
}

// TestSecretMCPCancel 通过真实 MCP 请求验证会话令牌、取消与撤销。
func TestSecretMCPCancel(t *testing.T) {
	srv := newBrowserMCPServer(nil, "root")
	cfg := &browserMCPConfig{Token: "root"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	scope := &secretScope{ctx: t.Context(), ask: func(r *secretRequest) {
		calls++
		if r.ctx.Err() == nil {
			cancel()
		}
	}}
	unbind := bindSecretScope(cfg, 5, scope)
	defer unbind()
	run := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"request_secret","arguments":{"mode":"https","url":"https://example.org","reason":"测试"}}}`)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		return res
	}
	if res := run("root"); calls != 0 || !strings.Contains(res.Body.String(), "不支持密钥授权") {
		t.Fatal("普通连接不应访问保险箱")
	}
	if res := run(cfg.Token); calls != 2 || !strings.Contains(res.Body.String(), "已取消") {
		t.Fatal("取消未清理请求")
	}
	unbind()
	if run(cfg.Token).Code != http.StatusUnauthorized {
		t.Fatal("令牌未撤销")
	}
}

// TestSecretReadOnly 验证只读令牌不能调用浏览器、写请求或文件。
func TestSecretReadOnly(t *testing.T) {
	scope := &secretScope{ctx: t.Context(), readOnly: true}
	ctx := context.WithValue(t.Context(), secretScopeKey{}, scope)
	srv := newBrowserMCPServer(nil, "base")
	res := srv.dispatch(ctx, mcpRPCRequest{Method: "tools/list"})
	tools := res.Result.(map[string]any)["tools"].([]mcpToolDef)
	if len(tools) != 1 || tools[0].Name != "request_secret" {
		t.Fatal("只读工具范围错误")
	}
	if _, err := srv.callTool(ctx, "browser_open", nil); err == nil {
		t.Fatal("越权调用浏览器")
	}
	for _, raw := range []string{`{"mode":"file","reason":"test"}`, `{"mode":"https","reason":"test","url":"https://example.org/","method":"POST"}`} {
		if _, err := scope.request(ctx, json.RawMessage(raw)); err == nil {
			t.Fatal("越权调用")
		}
	}
}

// TestSecretHTTPS 验证地址限制、代调注入、回显遮盖和默认只返回状态。
func TestSecretHTTPS(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "::ffff:10.0.0.1", "169.254.169.254", "100.64.0.1", "fc00::1", "0.0.0.0", "192.168.0.2"} {
		if publicSecretIP(netip.MustParseAddr(ip)) {
			t.Fatal(ip)
		}
	}
	for _, u := range []string{"http://example.org/", "https://evil@example.org", "https://example.org:8000", "https://example.org/#x"} {
		if (&secretRequest{URL: u}).validateHTTPS() == nil {
			t.Fatal(u)
		}
	}
	const key = "fake-private-key"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key && r.URL.Query().Get("key") != key {
			t.Error("未注入凭据")
		}
		io.WriteString(w, "ok "+key)
	}))
	defer srv.Close()
	for _, auth := range []string{"bearer", "query:key"} {
		r := secretRequest{URL: "https://example.org", Auth: auth}
		if err := r.validateHTTPS(); err != nil {
			t.Fatal(err)
		}
		r.URL = srv.URL
		for _, body := range []bool{false, true} {
			got, err := r.sendHTTPS(t.Context(), srv.Client(), secretGrant{key, body})
			if err != nil || strings.Contains(got, key) || strings.Contains(got, "ok") != body {
				t.Fatal("代调返回异常", err)
			}
		}
	}
}

// TestSecretAuthorization 验证会话隔离、拒绝、一次性授权和文件清理。
func TestSecretAuthorization(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var job agentJob
	scope := &secretScope{ctx: ctx, mask: &secretMask{}}
	cfg := &browserMCPConfig{Token: "test-base"}
	unbind := bindSecretScope(cfg, 17, scope)
	defer unbind()
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	if got, ok := scopedContext(req); !ok || got != scope {
		t.Fatal("绑定失败")
	}
	const key = "fake-private-key"
	deny := true
	scope.ask = func(r *secretRequest) {
		if r.ctx.Err() != nil {
			return
		}
		job.secret = r
		cmd := chatCommand{Action: "allowSecret", Text: key, ApprovalID: "wrong", AllowSecretFile: true}
		if job.resolveSecret(cmd, nil) == nil {
			t.Fatal("未拒绝错误的请求")
		}
		cmd.ApprovalID = r.ID
		if deny {
			cmd.Action = "denySecret"
		}
		if err := job.resolveSecret(cmd, nil); err != nil {
			t.Fatal(err)
		}
		if job.resolveSecret(cmd, nil) == nil {
			t.Fatal("重复授权")
		}
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), key) {
			t.Fatal("快照泄露")
		}
	}
	raw := json.RawMessage(`{"mode":"file","reason":"test"}`)
	if _, err := scope.request(ctx, raw); err == nil {
		t.Fatal("拒绝仍返回文件")
	}
	deny = false
	msg, err := scope.request(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	_, path, ok := strings.Cut(msg, "路径：")
	if !ok || strings.Contains(msg, key) {
		t.Fatal("文件回执异常")
	}
	p, _ := windows.UTF16PtrFromString(path)
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	b, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(b) != key || scope.mask.clean(key) == key {
		t.Fatal("文件读取或脱敏失败")
	}
	cancel()
	if _, ok := scopedContext(req); ok {
		t.Fatal("已结束的会话仍有效")
	}
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("文件未清理")
}
