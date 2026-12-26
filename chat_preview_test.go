package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestChatLocalPath 验证独立聊天中的本机文件和非法路径。
func TestChatLocalPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "长图 (1).png")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := chatLocalPath(filepath.ToSlash(path)); err != nil || got != path {
		t.Fatalf("%q: %v", got, err)
	}
	for _, bad := range []string{dir, path + ".missing", "//server/share/x.png", "C:/../x.png", "x.png", path + ":stream"} {
		if _, err := chatLocalPath(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestChatDemo(t *testing.T) {
	dir := t.TempDir()
	name := "交互 演示.HTML"
	body := "<!doctype html><button onclick='this.textContent=1'>运行</button>"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	root := chatDir(dir, 3)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.htm"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	d := dashboard{app: &App{projects: []Project{{ID: "p", Dir: dir}}}, port: "8080", sessionToken: "test",
		latest: workspacePacket{Selected: 1, State: workspaceState{dirs: map[string]string{standaloneChat: dir}}, Chats: []chatSession{
			{ID: 1, Project: "p"}, {ID: 2, Project: "p"},
			{ID: 3, Project: standaloneChat, deskObserved: true}, {ID: 4, Project: "p", ParentID: 1, WorktreeDir: root},
			{ID: 5, Project: "p", Detached: true, deskObserved: true},
		}}}
	for _, tc := range []struct {
		id, path, dest string
		code           int
	}{
		{"1", name, "iframe", 200}, {"1", filepath.ToSlash(filepath.Join(dir, name)), "iframe", 200},
		{"3", "index.htm", "iframe", 200}, {"4", "index.htm", "iframe", 200},
		{"5", name, "iframe", 404}, {"1", "index.htm", "iframe", 404},
		{"2", name, "iframe", 404}, {"1", name, "script", 404}, {"1", "../demo.htm", "iframe", 404}, {"1", "missing.html", "iframe", 404},
	} {
		req := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/chat-demo?session="+tc.id+"&path="+url.QueryEscape(tc.path), nil)
		req.Header.Set("X-Orvix-Token", "test")
		req.Header.Set("Sec-Fetch-Dest", tc.dest)
		out := httptest.NewRecorder()
		d.ServeHTTP(out, req)
		if out.Code != tc.code {
			t.Errorf("%s %s: %d", tc.path, tc.dest, out.Code)
			continue
		}
		if tc.code != 200 {
			continue
		}
		csp := out.Header().Get("Content-Security-Policy")
		if out.Body.String() != body || !strings.HasPrefix(out.Header().Get("Content-Type"), "text/html") || !strings.Contains(csp, "sandbox allow-scripts;") || !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "allow-same-origin") {
			t.Fatal("预览内容或脚本隔离异常", out.Header())
		}
	}
}

// TestChatPreview 验证项目图片、临时截图、会话隔离和无效文件处理。
func TestChatPreview(t *testing.T) {
	dir := t.TempDir()
	pic, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l7sAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(t.TempDir(), "demo.png")
	for name, data := range map[string][]byte{tmp: pic, filepath.Join(dir, "图 1.png"): pic, filepath.Join(dir, "fake.png"): []byte("text")} {
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	d := dashboard{app: &App{projects: []Project{{ID: "p", Dir: dir}}}, port: "8080", sessionToken: "test", latest: workspacePacket{Selected: 1, Chats: []chatSession{{ID: 1, Project: "p"}}}}
	for _, tc := range []struct {
		session, path string
		code          int
	}{
		{"1", "图 1.png", 200}, {"1", filepath.ToSlash(tmp), 200}, {"2", tmp, 404}, {"1", "../demo.png", 404}, {"1", "fake.png", 404}, {"1", "missing.png", 404}, {"1", ".git/test.png", 404},
	} {
		req := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/chat-preview?session="+tc.session+"&path="+url.QueryEscape(tc.path), nil)
		req.Header.Set("X-Orvix-Token", "test")
		out := httptest.NewRecorder()
		d.ServeHTTP(out, req)
		if out.Code != tc.code || tc.code == 200 && (!bytes.Equal(out.Body.Bytes(), pic) || out.Header().Get("Content-Type") != "image/png") {
			t.Errorf("%s: %d", tc.path, out.Code)
		}
	}
}

func TestChatSVGPreview(t *testing.T) {
	dir := t.TempDir()
	d := dashboard{latest: workspacePacket{Selected: 1, State: workspaceState{dirs: map[string]string{standaloneChat: dir}}, Chats: []chatSession{{ID: 1, Project: standaloneChat}}}}
	root := chatDir(dir, 1)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`<?xml version="1.0"?><!--图--><svg xmlns="http://www.w3.org/2000/svg"><path/></svg>`, true},
		{`<html/>`, false},
		{`<svg xmlns="http://www.w3.org/2000/svg"><path></svg>`, false},
		{`<svg xmlns="http://www.w3.org/2000/svg"/><html/>`, false},
	} {
		if err := os.WriteFile(filepath.Join(root, "drawing.SVG"), []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		ok := d.serveChatPreview(out, httptest.NewRequest("GET", "/api/chat-preview?session=1&path=drawing.SVG", nil))
		if ok != tc.ok || ok && (out.Body.String() != tc.body || out.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(out.Header().Get("Content-Security-Policy"), "default-src 'none'") || out.Header().Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("%q: %v %v", tc.body, ok, out.Header())
		}
	}
	out := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/chat-preview?session=1&path=drawing.SVG&resolve=1", nil)
	var result struct{ Path string }
	if !d.serveChatPreview(out, req) || json.Unmarshal(out.Body.Bytes(), &result) != nil || result.Path != filepath.Join(root, "drawing.SVG") {
		t.Fatalf("resolve: %s", out.Body)
	}
}
