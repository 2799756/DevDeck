package main

import (
	"bytes"
	"encoding/base64"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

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
		req.Header.Set("X-DevDeck-Token", "test")
		out := httptest.NewRecorder()
		d.ServeHTTP(out, req)
		if out.Code != tc.code || tc.code == 200 && (!bytes.Equal(out.Body.Bytes(), pic) || out.Header().Get("Content-Type") != "image/png") {
			t.Errorf("%s: %d", tc.path, out.Code)
		}
	}
}
