package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestValidateLoopbackHealthURL 验证回环地址白名单及端口边界。
func TestValidateLoopbackHealthURL(t *testing.T) {
	for _, raw := range []string{"http://localhost:1", "http://127.0.0.1:65535/status?q=1"} {
		if got, err := validateLoopbackHealthURL(raw); err != nil || got != raw {
			t.Errorf("%s: %q %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "//localhost:80", "https://localhost:80", "file:///localhost:80", "http://localhost", "http://localhost:0", "http://localhost:65536", "http://localhost:-1", "http://localhost:abc", "http://localhost:80@evil.com:80", "http://user@localhost:80", "http://localhost.example:80", "http://127.0.0.2:80", "http://[::1]:80", "http://[localhost]:80", "http://169.254.169.254:80", "http://2130706433:80"} {
		if _, err := validateLoopbackHealthURL(raw); err == nil {
			t.Errorf("接受非法地址 %q", raw)
		}
	}
}

// TestCheckServiceHealth 验证进程状态、HTTP 响应、重定向和 TCP 回退。
func TestCheckServiceHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("method %s", r.Method)
		}
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(204)
		case "/redirect":
			http.Redirect(w, r, "/failed", http.StatusFound)
		default:
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	info := Info{PID: os.Getpid()}
	for _, tc := range []struct {
		info   Info
		url    string
		ok     bool
		detail string
	}{
		{Info{}, srv.URL, false, "进程未运行"},
		{info, "", false, "进程运行中，尚未发现监听端口"},
		{info, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/ok", true, "HTTP 204 正常"},
		{info, srv.URL + "/redirect", true, "HTTP 302 正常"},
		{info, srv.URL, false, "HTTP 503 异常"},
	} {
		if ok, msg := checkServiceHealth(t.Context(), tc.info, tc.url); ok != tc.ok || msg != tc.detail {
			t.Errorf("%s: %v %s", tc.url, ok, msg)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ok, _ := checkServiceHealth(ctx, info, srv.URL+"/ok"); ok {
		t.Error("取消后仍成功")
	}
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	info.Ports = []int{port}
	if found, pid := findListeningPortOwner(port); !found || pid != uint32(info.PID) {
		t.Errorf("端口 %d 归属 %d", port, pid)
	}
	if ok, msg := checkServiceHealth(t.Context(), info, ""); !ok {
		t.Error(msg)
	}
	srv.Close()
	if ok, _ := checkServiceHealth(t.Context(), info, ""); ok {
		t.Error("端口已关闭")
	}
}

// TestExtractPortConflict 验证常见服务日志与无关日志。
func TestExtractPortConflict(t *testing.T) {
	for line, want := range map[string]int{
		"12:34:56 EADDRINUSE": 0, "EADDRINUSE 5173": 5173,
		"listen tcp 127.0.0.1:8080: bind: address already in use":            8080,
		"Error: listen EADDRINUSE: address already in use :::3000":           3000,
		"Port 9090 was already in use.":                                      9090,
		"listen tcp [::]:65535: bind: Only one usage of each socket address": 65535,
		"port 65536 was already in use":                                      0, "EADDRINUSE :0": 0, "localhost:3000\nEADDRINUSE": 0, "listening on :80": 0,
	} {
		if got := extractPortConflictHint(line); got != want {
			t.Errorf("%q: %d != %d", line, got, want)
		}
	}
}

// TestTopoOrder 验证稳定顺序、缺失依赖及循环依赖。
func TestTopoOrder(t *testing.T) {
	got, err := topoOrderNodes([]depNode{{"api", []string{"db", "cache"}}, {"cache", nil}, {"db", []string{"unknown"}}, {"ui", nil}})
	if err != nil || !slices.Equal(got, []string{"cache", "db", "api", "ui"}) {
		t.Fatal(got, err)
	}
	for _, nodes := range [][]depNode{{{"a", []string{"a"}}}, {{"a", []string{"b"}}, {"b", []string{"a"}}}} {
		if _, err := topoOrderNodes(nodes); err == nil || !strings.Contains(err.Error(), "循环依赖") {
			t.Errorf("循环依赖: %v", err)
		}
	}
}

// TestProbeTaskHealthAndStartOrder 验证任务健康探活、依赖补齐及循环依赖识别。
func TestProbeTaskHealthAndStartOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	if st, _ := probeTaskHealth(t.Context(), Task{}, nil); st != "unknown" {
		t.Fatalf("无端口应为 unknown，实际 %s", st)
	}
	if st, _ := probeTaskHealth(t.Context(), Task{}, []int{port}); st != "healthy" {
		t.Fatalf("TCP 监听端口应为 healthy，实际 %s", st)
	}
	if st, _ := probeTaskHealth(t.Context(), Task{HealthURL: srv.URL + "/ok"}, nil); st != "healthy" {
		t.Fatalf("HTTP 200 应为 healthy，实际 %s", st)
	}
	if st, _ := probeTaskHealth(t.Context(), Task{HealthURL: srv.URL + "/fail"}, nil); st != "unhealthy" {
		t.Fatalf("HTTP 500 应为 unhealthy，实际 %s", st)
	}

	p := Project{Tasks: []Task{
		{ID: "db", Name: "数据库", Service: true},
		{ID: "api", Name: "接口", Service: true, DependsOn: []string{"db"}},
		{ID: "web", Name: "前端", Service: true, DependsOn: []string{"api"}},
	}}
	// 单服务启动包含未标星的同项目依赖。
	seq, err := collectStartOrder(p, []Task{p.Tasks[2]}, true)
	if err != nil || len(seq) != 3 || seq[0].ID != "db" || seq[1].ID != "api" || seq[2].ID != "web" {
		t.Fatalf("依赖补齐顺序异常：%v %+v", err, seq)
	}
	// SkipDeps 时仅启动目标任务自身。
	only, err := collectStartOrder(p, []Task{p.Tasks[2]}, false)
	if err != nil || len(only) != 1 || only[0].ID != "web" {
		t.Fatalf("跳过依赖结果异常：%v %+v", err, only)
	}
	// 循环依赖提示任务名称。
	cyclic := Project{Tasks: []Task{
		{ID: "a", Name: "服务A", DependsOn: []string{"b"}},
		{ID: "b", Name: "服务B", DependsOn: []string{"a"}},
	}}
	if _, err := collectStartOrder(cyclic, []Task{cyclic.Tasks[0]}, true); err == nil || !strings.Contains(err.Error(), "循环依赖") {
		t.Fatalf("未拦截循环依赖：%v", err)
	}
	if name := processImageName(uint32(os.Getpid())); name == "" {
		t.Fatal("未能读取当前进程镜像名")
	}
}

// TestDialLoopbackIPv6Fallback 验证纯 IPv6 [::1] 监听服务的 TCP 与 HTTP(localhost) 探活及显式 127.0.0.1 隔离。
func TestDialLoopbackIPv6Fallback(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("当前环境未启用 IPv6 回环：%v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	if st, detail := probeTaskHealth(t.Context(), Task{}, []int{port}); st != "healthy" || !strings.Contains(detail, "[::1]") {
		t.Fatalf("纯 IPv6 TCP 探活失败：status=%s detail=%q", st, detail)
	}
	if detail := checkLocalService(Info{PID: os.Getpid(), Ports: []int{port}}); !strings.Contains(detail, "TCP 可连接") || !strings.Contains(detail, "[::1]") {
		t.Fatalf("纯 IPv6 本地服务检测失败：%q", detail)
	}
	if st, detail := probeTaskHealth(t.Context(), Task{HealthURL: fmt.Sprintf("http://localhost:%d/ok", port)}, nil); st != "healthy" || detail != "HTTP 200 正常" {
		t.Fatalf("纯 IPv6 localhost HTTP 探活失败：status=%s detail=%q", st, detail)
	}
	if st, _ := probeTaskHealth(t.Context(), Task{HealthURL: fmt.Sprintf("http://127.0.0.1:%d/ok", port)}, nil); st != "unhealthy" {
		t.Fatalf("显式 127.0.0.1 不应回退 IPv6：status=%s", st)
	}
}
