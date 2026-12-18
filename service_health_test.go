package main

import (
	"context"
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
