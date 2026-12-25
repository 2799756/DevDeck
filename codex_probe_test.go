package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCodexProbeStatus 验证仅发出握手和查询请求，显示脱敏后的双窗口额度与端点摘要。
func TestCodexProbeStatus(t *testing.T) {
	const replies = `{"id":1,"result":{}}
{"id":2,"result":{"account":{"type":"chatgpt","planType":"plus","email":"private@example.invalid"}}}
{"id":3,"result":{"rateLimits":{"limitId":"private","primary":{"usedPercent":24,"windowDurationMins":300,"resetsAt":1800000000},"secondary":{"usedPercent":100,"windowDurationMins":10080}}}}
{"id":21,"result":{"config":{"model_provider":"openai"}}}`
	var out strings.Builder
	got, err := readCodexHealth(strings.NewReader(replies), &out)
	want := "5 小时剩余 76%（" + time.Unix(1800000000, 0).Format("01-02 15:04") + " 重置） · 7 天剩余 0%"
	if err != nil || got.AuthMode != "chatgpt" || got.Login != "已登录（ChatGPT）" || got.Quota != want || got.Plan != "plus" || got.Provider != "openai" || got.ServiceHost != "Codex 默认服务" || got.BaseURL != "" || len(got.Windows) != 2 || got.Windows[1].Remaining != 0 || got.CheckedAt == 0 {
		t.Fatalf("状态异常：%+v %v", got, err)
	}
	var methods []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var frame codexFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		methods = append(methods, frame.Method)
	}
	if strings.Join(methods, ",") != "initialize,initialized,account/read,account/rateLimits/read,config/read" {
		t.Fatalf("请求异常：%v", methods)
	}
}

// TestCodexProbeFraction 保留官方返回的小数余量，单个非法窗口不影响其他周期。
func TestCodexProbeFraction(t *testing.T) {
	const replies = `{"id":1,"result":{}}
{"id":2,"result":{"account":{"type":"chatgpt"}}}
{"id":3,"result":{"rateLimits":{"primary":{"usedPercent":24.5,"windowDurationMins":300},"secondary":{"usedPercent":111}}}}
{"id":21,"result":{"config":{"model_provider":"openai"}}}`
	var out strings.Builder
	got, err := readCodexHealth(strings.NewReader(replies), &out)
	if err != nil || len(got.Windows) != 1 || got.Windows[0].Remaining != 75.5 || got.Quota != "5 小时剩余 75.5%" {
		t.Fatalf("小数额度解析错误：%+v %v", got, err)
	}
}

// TestCodexProbeFallback 验证未登录、自定义提供方、API 密钥、额度缺失和服务报错时的安全文案。
func TestCodexProbeFallback(t *testing.T) {
	const initReply = `{"id":1,"result":{}}` + "\n"
	const cfgReply = `{"id":21,"result":{"config":{"model_provider":"openai"}}}` + "\n"
	const chatgpt = `{"id":2,"result":{"account":{"type":"chatgpt"}}}` + "\n"
	for _, tc := range []struct {
		reply, login, authMode, quota string
		wantLimits, fail              bool
	}{
		{`{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}` + "\n" + cfgReply, "未登录", "", "", false, false},
		{`{"id":2,"result":{"account":null,"requiresOpenaiAuth":false}}` + "\n" + cfgReply, "已配置（自定义提供方）", "custom", "", false, false},
		{`{"id":2,"result":{"account":{"type":"apiKey"}}}` + "\n" + cfgReply, "已登录（API 密钥）", "apikey", "", false, false},
		{chatgpt + `{"id":3,"error":{"message":"private"}}` + "\n" + cfgReply, "已登录（ChatGPT）", "chatgpt", "额度暂不可用", true, false},
		{chatgpt + `{"id":3,"result":{"rateLimits":{"primary":{},"secondary":{"usedPercent":-1}}}}` + "\n" + cfgReply, "已登录（ChatGPT）", "chatgpt", "额度暂不可用", true, false},
		{`{"id":2,"error":{"message":"private"}}`, "", "", "", false, true},
	} {
		var out strings.Builder
		got, err := readCodexHealth(strings.NewReader(initReply+tc.reply), &out)
		if (err != nil) != tc.fail || err != nil && strings.Contains(err.Error(), "private") || got.Login != tc.login || got.AuthMode != tc.authMode || !tc.fail && got.Quota != tc.quota {
			t.Fatalf("回退异常：%+v %v", got, err)
		}
		if strings.Contains(out.String(), "account/rateLimits/read") != tc.wantLimits {
			t.Fatalf("额度查询时机异常：reply=%s out=%s", tc.reply, out.String())
		}
	}
}

// TestConfiguredProbe 仅在指定实例的本地集成测试中检查脱敏结果。
func TestConfiguredProbe(t *testing.T) {
	if os.Getenv("DEVDECK_TEST_CODEX") != "1" || os.Getenv("CODEX_HOME") == "" {
		t.Skip("仅在显式指定实例时运行")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	h, err := probeCodex(ctx, t.TempDir(), os.Getenv("CODEX_HOME"))
	if err != nil || h.Login == "" || h.Quota == "" {
		t.Fatal("状态查询未完成", err)
	}
	t.Logf("返回额度窗口：%t", strings.Contains(h.Quota, "%"))
}

// TestProbeCodexTimeoutPreservesSummary 验证 probeCodex 在超时或取消早退时仍保留托管标记与端点摘要。
func TestProbeCodexTimeoutPreservesSummary(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "agent-homes", "codex-timeout")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	tomlData := renderCodexConfigTOML("https://relay.example.com/v1", false, "TimeoutRelay", "gpt-5.3-codex", "")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), tomlData, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h, err := probeCodex(ctx, dir, home)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("预期返回 context.Canceled，实际：%v", err)
	}
	if !h.Managed || h.Provider != "TimeoutRelay" || h.ServiceHost != "relay.example.com" || h.BaseURL != "https://relay.example.com/v1" {
		t.Fatalf("取消早退清空了端点摘要：%+v", h)
	}
}

// TestCodexProbeDeadlineExceededLoginFallback 验证 probeCodex 超时保留摘要并映射为明确超时文案。
func TestCodexProbeDeadlineExceededLoginFallback(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "agent-homes", "codex-deadline")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	tomlData := renderCodexConfigTOML("https://relay.example.com/v1", false, "DeadlineRelay", "gpt-5.3-codex", "")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), tomlData, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	h, err := probeCodex(ctx, dir, home)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("预期返回 context.DeadlineExceeded，实际：%v", err)
	}
	if h.Login != "" {
		t.Fatalf("超时早退不应预设模糊登录状态：%q", h.Login)
	}
	if err != nil && h.Login == "" {
		h.Login = probeFallbackLogin(err)
	}
	if h.Login != "连接超时，请检查网络/代理或重新登录" {
		t.Fatalf("超时登录文案不匹配：%q", h.Login)
	}
	if !h.Managed || h.Provider != "DeadlineRelay" || h.ServiceHost != "relay.example.com" || h.BaseURL != "https://relay.example.com/v1" {
		t.Fatalf("超时文案映射丢失了托管或端点摘要：%+v", h)
	}
	if got := probeFallbackLogin(fmt.Errorf("probe: %w", context.DeadlineExceeded)); got != "连接超时，请检查网络/代理或重新登录" {
		t.Fatalf("包装超时错误映射异常：%q", got)
	}
	if got := probeFallbackLogin(context.Canceled); got != "暂时无法连接，请重试" {
		t.Fatalf("取消错误兜底文案异常：%q", got)
	}
	if got := probeFallbackLogin(errors.New("无法查询 Codex 登录状态")); got != "暂时无法连接，请重试" {
		t.Fatalf("普通连接错误兜底文案异常：%q", got)
	}
}

// TestReadCodexHealthRevokedToken 验证额度接口返回 401 token_revoked 时立即上报认证错误且不保留旧窗口。
func TestReadCodexHealthRevokedToken(t *testing.T) {
	frames := strings.Join([]string{
		`{"id":1,"result":{}}`,
		`{"id":2,"result":{"account":{"type":"chatgpt","planType":"plus"}}}`,
		`{"id":3,"error":{"message":"GET wham/usage failed: 401 Unauthorized token_revoked"}}`,
	}, "\n") + "\n"
	var out strings.Builder
	h, err := readCodexHealth(strings.NewReader(frames), &out)
	if err == nil || !quotaAuthHint(err.Error()) || len(h.Windows) != 0 || h.Quota != "" {
		t.Fatalf("令牌撤销时应返回认证失败并清空额度窗口：h=%+v err=%v", h, err)
	}
	if hint := diagnoseCodexProbeFailure(t.TempDir(), err); !strings.Contains(hint, "重新登录") {
		t.Fatalf("令牌撤销诊断应明确提示重新登录：%q", hint)
	}
}

// TestAuthDiagnosisAndTimeoutBoundary 验证 CLI 登录提示正确映射为认证失败，且探测超时不被误判为认证失效。
func TestAuthDiagnosisAndTimeoutBoundary(t *testing.T) {
	if got := agentDiagnosis("", "Codex：调用未完成。请检测实例连接，打开会话查看具体错误。 · 请检查 CLI 登录状态"); !strings.Contains(got, "身份验证失败") || !strings.Contains(got, "重新登录") {
		t.Fatalf("附带 CLI 登录提示的报错应归类为身份验证失败：%q", got)
	}
	if got := agentDiagnosis("", "unknown failure"); strings.Contains(got, "打开会话查看具体错误") {
		t.Fatalf("默认诊断不应在会话内提示打开会话查看具体错误：%q", got)
	}
	if quotaAuthHint("连接超时，请检查网络/代理或重新登录") {
		t.Fatal("探测超时文案不应误判为明确认证失效")
	}
	if !quotaAuthHint("Codex：调用未完成 · 请检查 CLI 登录状态") {
		t.Fatal("附带请检查 CLI 登录状态的报错应识别为认证提示")
	}
}
