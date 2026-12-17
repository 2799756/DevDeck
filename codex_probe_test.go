package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestCodexProbeStatus 验证仅发出握手和查询请求，显示脱敏后的双窗口额度。
func TestCodexProbeStatus(t *testing.T) {
	const replies = `{"id":1,"result":{}}
{"id":2,"result":{"account":{"type":"chatgpt","planType":"plus","email":"private@example.invalid"}}}
{"id":3,"result":{"rateLimits":{"limitId":"private","primary":{"usedPercent":24,"windowDurationMins":300,"resetsAt":1800000000},"secondary":{"usedPercent":100,"windowDurationMins":10080}}}}`
	var out strings.Builder
	got, err := readCodexHealth(strings.NewReader(replies), &out)
	want := "5 小时剩余 76%（" + time.Unix(1800000000, 0).Format("01-02 15:04") + " 重置） · 7 天剩余 0%"
	if err != nil || got.Login != "已登录（ChatGPT）" || got.Quota != want || got.Plan != "plus" || len(got.Windows) != 2 || got.Windows[1].Remaining != 0 || got.CheckedAt == 0 {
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
	if strings.Join(methods, ",") != "initialize,initialized,account/read,account/rateLimits/read" {
		t.Fatalf("请求异常：%v", methods)
	}
}

// TestCodexProbeFraction 保留官方返回的小数余量，单个非法窗口不影响其他周期。
func TestCodexProbeFraction(t *testing.T) {
	const replies = `{"id":1,"result":{}}
{"id":2,"result":{"account":{"type":"chatgpt"}}}
{"id":3,"result":{"rateLimits":{"primary":{"usedPercent":24.5,"windowDurationMins":300},"secondary":{"usedPercent":111}}}}`
	var out strings.Builder
	got, err := readCodexHealth(strings.NewReader(replies), &out)
	if err != nil || len(got.Windows) != 1 || got.Windows[0].Remaining != 75.5 || got.Quota != "5 小时剩余 75.5%" {
		t.Fatalf("小数额度解析错误：%+v %v", got, err)
	}
}

// TestCodexProbeFallback 验证未登录、额度缺失和服务报错时的安全文案。
func TestCodexProbeFallback(t *testing.T) {
	const initReply = `{"id":1,"result":{}}` + "\n"
	const loggedIn = `{"id":2,"result":{"account":{"type":"apiKey"}}}` + "\n"
	for _, tc := range []struct {
		reply, login string
		fail         bool
	}{
		{`{"id":2,"result":{"account":null}}`, "未登录", false},
		{loggedIn + `{"id":3,"error":{"message":"private"}}`, "已登录（API 密钥）", false},
		{loggedIn + `{"id":3,"result":{"rateLimits":{"primary":{},"secondary":{"usedPercent":-1}}}}`, "已登录（API 密钥）", false},
		{`{"id":2,"error":{"message":"private"}}`, "", true},
	} {
		var out strings.Builder
		got, err := readCodexHealth(strings.NewReader(initReply+tc.reply), &out)
		if (err != nil) != tc.fail || err != nil && strings.Contains(err.Error(), "private") || got.Login != tc.login || !tc.fail && got.Quota != "额度暂不可用" {
			t.Fatalf("回退异常：%+v %v", got, err)
		}
		if strings.Contains(out.String(), "account/rateLimits/read") != strings.HasPrefix(tc.reply, loggedIn) {
			t.Fatal("额度查询时机异常")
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
