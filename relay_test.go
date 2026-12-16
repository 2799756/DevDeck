package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRelayAccounts 用本机服务验证两种协议、凭据隔离、持久化与调度。
func TestRelayAccounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), "private-project") || !strings.Contains(string(data), "hello") {
			t.Error("发送内容错误")
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer fake-one" {
				t.Error("账号一密钥错误")
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":12}}`)
		case "/v1/responses":
			if r.Header.Get("Authorization") != "Bearer fake-two" || !strings.Contains(string(data), `"store":false`) {
				t.Error("账号二请求错误")
			}
			io.WriteString(w, `{"output":[{"content":[{"type":"output_text","text":"ok"}]}]}`)
		default:
			t.Error("路径错误")
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	s := &chatStore{file: filepath.Join(dir, "sessions"), managed: true, jobs: agentSessions{}, fixed: map[string]string{"p": "private-project"}}
	for i, protocol := range []string{"chat", "responses"} {
		a := relayAccount{relayInfo: relayInfo{Name: protocol, Base: srv.URL + "/v1", Model: "demo", Protocol: protocol}, Key: []string{"fake-one", "fake-two"}[i]}
		if err := s.changeRelay("saveRelay", a); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(s.relayFile())
	if err != nil || strings.Contains(string(raw), "fake-") {
		t.Fatal("未加密")
	}
	s.relays = nil
	if err = s.loadRelays(); err != nil || len(s.relays) != 2 {
		t.Fatal(err)
	}
	snap, _ := json.Marshal(s.relayList())
	if strings.Contains(string(snap), "fake-") {
		t.Fatal("快照包含密钥")
	}
	dirs := map[string]string{"p": dir}
	for i, a := range s.relays {
		cmd := chatCommand{ID: i + 1, Action: "send", Request: agentRequest{Lead: "API", RelayID: a.ID, Project: "p", Prompt: "hello"}}
		if err := s.handle(cmd, dirs); err != nil {
			t.Fatal(err)
		}
		events := make(chan func(), 20)
		s.schedule(dirs, func(q agentRequest, d string) error {
			return s.jobs.start(q, d, func(f func()) { events <- f }, s.update)
		})
		for len(s.jobs) > 0 {
			select {
			case f := <-events:
				f()
			case <-time.After(4 * time.Second):
				t.Fatal("调度超时")
			}
		}
		c := s.find(i + 1)
		if c.Status != "已完成" || c.Messages[len(c.Messages)-1].Body != "ok" {
			t.Fatal(c.Status, c.Diagnosis)
		}
		cmd.Request.RelayID = s.relays[1-i].ID
		if s.handle(cmd, dirs) == nil {
			t.Fatal("允许跨账号续接")
		}
	}
}

// TestRelayReject 验证密钥不能经地址更新、重定向和错误信息外泄。
func TestRelayReject(t *testing.T) {
	a := relayAccount{relayInfo: relayInfo{Name: "test", Model: "m", Protocol: "chat"}, Key: "fake-secret"}
	for _, base := range []string{"http://remote.invalid", "https://a:b@example.com", "https://example.com/?key=test"} {
		a.Base = base
		if a.validate() == nil {
			t.Fatal("地址错误")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Error("跟随了重定向")
		}
		http.Redirect(w, r, "/fake-secret", http.StatusFound)
	}))
	defer srv.Close()
	a.Base = srv.URL
	if err := a.call(t.Context(), "/models", nil, &struct{}{}); err == nil || strings.Contains(err.Error(), "fake-secret") {
		t.Fatal("未拒绝重定向")
	}
	for _, q := range []agentRequest{{Write: true}, {AttachedFiles: []string{"a.txt"}}, {Helper: "Codex"}} {
		q.Lead = "API"
		q.ID = 1
		q.RelayID = "a"
		q.Project = "p"
		q.Prompt = "test"
		if q.validate(t.TempDir()) == nil {
			t.Fatal("API 可越权调用")
		}
	}
}

// TestRelayRotation 验证多密钥加密、轮询、编辑保留和会话隔离。
func TestRelayRotation(t *testing.T) {
	s := &chatStore{file: filepath.Join(t.TempDir(), "sessions")}
	a := relayAccount{relayInfo: relayInfo{Name: "team", Base: "https://example.invalid", Model: "m", Protocol: "chat", Rotate: true}, Key: "fake-a", ExtraKeys: []string{"fake-b"}}
	if err := s.changeRelay("saveRelay", a); err != nil {
		t.Fatal(err)
	}
	if err := s.loadRelays(); err != nil {
		t.Fatal(err)
	}
	info := s.relayList()[0]
	snap, _ := json.Marshal(info)
	if info.KeyCount != 2 || strings.Contains(string(snap), "fake-") {
		t.Fatal("公开摘要错误")
	}
	if err := s.changeRelay("saveRelay", relayAccount{relayInfo: info}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fake-a", "fake-b", "fake-a"} {
		q := agentRequest{Lead: "API", RelayID: info.ID}
		if s.bindRelay(&q, nil) != nil || q.relay.Key != want || len(q.relay.ExtraKeys) > 0 {
			t.Fatal("密钥选择错误")
		}
		if s.bindRelay(&q, &chatSession{Lead: "API", RelayID: "other"}) == nil {
			t.Fatal("跨账号复用会话")
		}
	}
	if s.changeRelay("saveRelay", relayAccount{relayInfo: info, ExtraKeys: []string{"fake-a"}}) == nil {
		t.Fatal("重复密钥")
	}
}
