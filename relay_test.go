package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestRelayFailover 验证限流仅重试指定的备用账号一次，不跨站发送密钥。
func TestRelayFailover(t *testing.T) {
	var hits atomic.Int32
	var status atomic.Int32
	status.Store(429)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary/models":
			io.WriteString(w, `{"data":[{"id":"b"},{"id":"a"},{"id":"a"},{"id":"fake-primary"}]}`)
		case "/primary/chat/completions":
			if r.Header.Get("Authorization") != "Bearer fake-primary" {
				t.Error("主账号密钥不匹配")
			}
			w.WriteHeader(int(status.Load()))
		case "/backup/responses":
			hits.Add(1)
			if r.Header.Get("Authorization") != "Bearer fake-backup" {
				t.Error("备用账号密钥不匹配")
			}
			io.WriteString(w, `{"output":[{"content":[{"type":"output_text","text":"ok"}]}]}`)
		default:
			t.Error("意外地址")
		}
	}))
	defer server.Close()
	a := relayAccount{relayInfo: relayInfo{ID: "a", Base: server.URL + "/primary", Name: "主", Model: "a", Protocol: "chat", FallbackID: "b", Rotate: true}, Key: "fake-primary", ExtraKeys: []string{"other"}}
	b := relayAccount{relayInfo: relayInfo{ID: "b", Base: server.URL + "/backup", Name: "备用", Model: "b", Protocol: "responses"}, Key: "fake-backup"}
	s := chatStore{relays: []relayAccount{a, b}}
	if _, err := s.probeAccount(relayAccount{relayInfo: relayInfo{ID: "a", Base: b.Base, Protocol: "chat"}}); err == nil {
		t.Fatal("不应复用其他地址的凭据")
	}
	models, msg := a.probe(t.Context(), "listRelayModels")
	if strings.Join(models, ",") != "a,b" {
		t.Fatal(msg)
	}
	q := agentRequest{Lead: "API", RelayID: "a"}
	if err := s.bindRelay(&q, nil); err != nil {
		t.Fatal(err)
	}
	var stat callStat
	answer, err := q.relay.turn(t.Context(), "hello", &stat)
	if err != nil || answer != "ok" || stat.Model != "b" || stat.fallback != "备用 · b" || hits.Load() != 1 {
		t.Fatal(err, answer)
	}
	status.Store(401)
	if _, err = q.relay.turn(t.Context(), "hello", &stat); err == nil || !strings.Contains(err.Error(), "密钥") || hits.Load() != 1 {
		t.Fatal("认证失败不应转发")
	}
	status.Store(503)
	q.relay.backup = nil
	if _, err = q.relay.turn(t.Context(), "hello", &stat); err == nil || hits.Load() != 1 {
		t.Fatal("未启用备用账号时不应转发")
	}
}

// TestRelayFailoverHistory 从真实调度流程验证备用账号只标记当前回复，不污染后续请求。
func TestRelayFailoverHistory(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), "local-backup") || strings.Contains(string(data), "fake-key") {
			t.Error("请求含本机路由信息或密钥")
		}
		switch r.URL.Path {
		case "/main/chat/completions":
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if !strings.Contains(string(data), "backup-answer") {
				t.Error("续聊丢失了之前的模型回答")
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"main-answer"}}]}`)
		case "/backup/chat/completions":
			io.WriteString(w, `{"choices":[{"message":{"content":"backup-answer"}}]}`)
		default:
			t.Error("请求路径错误")
		}
	}))
	defer server.Close()
	s := chatStore{jobs: agentSessions{}, relays: []relayAccount{
		{relayInfo: relayInfo{ID: "one", Name: "main", Base: server.URL + "/main", Model: "m1", Protocol: "chat", FallbackID: "two"}, Key: "fake-key-one"},
		{relayInfo: relayInfo{ID: "two", Name: "local-backup", Base: server.URL + "/backup", Model: "m2", Protocol: "chat"}, Key: "fake-key-two"},
	}}
	dirs := map[string]string{"p": t.TempDir()}
	events := make(chan func(), 16)
	for i, want := range []string{"backup-answer", "main-answer"} {
		cmd := chatCommand{ID: 1, SendID: int64(i + 1), Action: "send", Request: agentRequest{Lead: "API", Project: "p", RelayID: "one", Prompt: "hello"}}
		if err := s.handle(cmd, dirs); err != nil {
			t.Fatal(err)
		}
		s.schedule(dirs, func(q agentRequest, dir string) error {
			return s.jobs.start(q, dir, func(f func()) { events <- f }, s.update)
		})
		for len(s.jobs) > 0 {
			select {
			case f := <-events:
				f()
			case <-time.After(4 * time.Second):
				t.Fatal("等待 API 回复超时")
			}
		}
		c := s.find(1)
		msg := c.Messages[len(c.Messages)-1]
		if c.Status != "已完成" || msg.Body != want || msg.Fallback != []string{"local-backup · m2", ""}[i] || c.RelayID != "one" {
			t.Fatal("备用账号影响了会话绑定、回答正文或下一轮", c.Status, msg.Fallback)
		}
	}
}

// TestRelayMessages 用临时服务检查模型目录、请求头、推理等级、用量与真实调用探测。
func TestRelayMessages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			io.WriteString(w, `{"data":[{"id":"one"}]}`)
			return
		}
		var payload struct {
			Model, ReasoningEffort      string
			System, Instructions, Input string
			Messages                    []struct{ Role, Content string }
			Reasoning                   struct{ Effort string }
			Max                         int `json:"max_tokens"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(raw, &payload) != nil || payload.Model != "one" {
			t.Error("请求格式无效")
		}
		if strings.Contains(string(raw), "用户原文") {
			switch r.URL.Path {
			case "/responses":
				if payload.Instructions != replyGuidance || payload.Input != "用户原文" {
					t.Error("Responses 回复偏好与正文未分离")
				}
			case "/messages":
				if payload.System != replyGuidance || len(payload.Messages) != 1 || payload.Messages[0].Content != "用户原文" {
					t.Error("Messages 回复偏好与正文未分离")
				}
			case "/chat/completions":
				if len(payload.Messages) != 2 || payload.Messages[0].Role != "system" || payload.Messages[0].Content != replyGuidance || payload.Messages[1].Content != "用户原文" {
					t.Error("Chat 回复偏好与正文未分离")
				}
			}
		} else if strings.Contains(string(raw), "DevDeck 回复偏好") {
			t.Error("探测请求不应包含回复偏好")
		}
		switch r.URL.Path {
		case "/messages":
			if r.Header.Get("X-Api-Key") != "test-key" || r.Header.Get("Authorization") != "" || r.Header.Get("Anthropic-Version") == "" || payload.Max == 0 {
				t.Error("Messages 认证或参数错误")
			}
			io.WriteString(w, `{"content":[{"type":"thinking","text":"skip"},{"type":"text","text":"done"}],"usage":{"input_tokens":2,"output_tokens":3}}`)
		case "/responses":
			if payload.Reasoning.Effort != "low" {
				t.Error("未传递推理等级")
			}
			io.WriteString(w, `{"output":[{"content":[{"type":"output_text","text":"done"}]}]}`)
		case "/chat/completions":
			if !strings.Contains(string(raw), `"reasoning_effort":"low"`) {
				t.Error("错误的推理等级")
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"done"}}]}`)
		default:
			t.Error("请求地址错误")
		}
	}))
	defer srv.Close()
	a := relayAccount{relayInfo: relayInfo{Name: "test", Protocol: "messages", Base: srv.URL}, Key: "test-key"}
	s := chatStore{}
	probe, err := s.probeAccount(a)
	if err != nil {
		t.Fatal(err)
	}
	models, msg := probe.probe(t.Context(), "listRelayModels")
	if len(models) != 1 || models[0] != "one" {
		t.Fatal(msg)
	}
	if _, msg := probe.probe(t.Context(), "testRelay"); !strings.Contains(msg, "选择模型") {
		t.Fatal(msg)
	}
	a.Model = "one"
	for _, protocol := range []string{"chat", "responses", "messages"} {
		account := a
		account.Protocol = protocol
		if protocol != "messages" {
			account.Effort = "low"
		}
		if _, err := account.turn(t.Context(), "用户原文", &callStat{Stage: "回答"}); err != nil {
			t.Fatal(protocol, err)
		}
	}
	var stat callStat
	reply, err := a.turn(t.Context(), "test", &stat)
	if err != nil || reply != "done" || stat.Tokens == nil || stat.Tokens.Total != 5 {
		t.Fatal("Messages 返回值错误", err)
	}
	a.Effort = "low"
	if a.validate() == nil {
		t.Fatal("未拒绝不支持的协议组合")
	}
	for _, protocol := range []string{"chat", "responses"} {
		a.Protocol = protocol
		if _, msg := a.probe(t.Context(), "testRelay"); !strings.Contains(msg, "调用成功") {
			t.Fatal(msg)
		}
	}
}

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
