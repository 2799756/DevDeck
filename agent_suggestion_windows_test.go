package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestPromptSuggestionLive 验证受管管道在异步采样后仍能原地续聊。
func TestPromptSuggestionLive(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	q := agentRequest{ID: 7981, Lead: "Codex", predict: true}
	defer forgetAgent(q.ID)
	args := []string{os.Args[0], "-test.run=^TestLiveAgentCLI$", "--", "fake-agent"}
	for _, want := range []string{"round1", "round2"} {
		got, err := liveAgentTurn(ctx, args, dir, q, "请求", &callStat{}, nil, func(agentEvent) {}, nil)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
		if q.Thread == "" {
			q.Thread = "thread"
			ch := make(chan string, 1)
			startSuggestion(q.ID, q.Thread, func(s string) { ch <- s })
			select {
			case text := <-ch:
				if text != "验证第1轮" {
					t.Fatal(text)
				}
			case <-ctx.Done():
				t.Fatal("预测超时")
			}
		}
	}
}

// TestPromptSuggestionCodex 校验实验握手、独立采样和旧版本回退。
func TestPromptSuggestionCodex(t *testing.T) {
	for _, tc := range []struct{ frame, want string }{
		{`{"id":6,"result":{"sourceTurnId":"t1","text":"  怎么验证？ "}}`, "怎么验证？"},
		{`{"id":6,"result":{"sourceTurnId":"old","text":"过期建议"}}`, ""},
		{`{"id":6,"error":{"message":"unsupported"}}`, ""},
	} {
		var out strings.Builder
		c, err := initializeCodex(strings.NewReader("{\"id\":1,\"result\":{}}\n"+tc.frame), &out, true)
		if err != nil {
			t.Fatal(err)
		}
		c.lastTurn = "t1"
		if got := c.samplePrompt("a"); got != tc.want {
			t.Fatal(got)
		}
		for _, part := range []string{`"experimentalApi":true`, `"method":"thread/sample"`, `"threadId":"a"`, `"expectedTurnId":"t1"`, `"effort":"low"`} {
			if !strings.Contains(out.String(), part) {
				t.Fatal(out.String())
			}
		}
	}
}

// TestPromptSuggestionClaude 验证预测缺席或来自其他会话时不吞下一轮消息。
func TestPromptSuggestionClaude(t *testing.T) {
	const frame = `{"type":"result","session_id":"a","result":"下一轮"}`
	for _, extra := range []string{"", `{"type":"prompt_suggestion","session_id":"other","suggestion":"旧消息"}`, `{"type":"prompt_suggestion","session_id":"a","suggestion":"继续检查"}`} {
		scan := &claudeStream{Scanner: bufio.NewScanner(strings.NewReader(strings.TrimPrefix(extra+"\n"+frame, "\n")))}
		ch := make(chan string, 1)
		scan.awaitSuggestion("a", func(s string) { ch <- s })
		if !scan.Scan() || scan.Text() != frame {
			t.Fatal("丢失下一轮首帧")
		}
		if strings.Contains(extra, "继续检查") {
			select {
			case got := <-ch:
				if got != "继续检查" {
					t.Fatal(got)
				}
			case <-time.After(time.Second):
				t.Fatal("未收到建议")
			}
		} else if len(ch) > 0 {
			t.Fatal("接收了错误建议")
		}
	}
}

// TestPromptSuggestionMemory 校验建议仅出现在当前会话的界面快照。
func TestPromptSuggestionMemory(t *testing.T) {
	dir := t.TempDir()
	s := &chatSession{ID: 1, Project: "p", Dir: dir, Lead: "Codex", Status: "已完成", Thread: "native", suggestion: "再验证一次"}
	store := chatStore{items: []*chatSession{s}}
	dirs := map[string]string{"p": dir}
	raw, _ := json.Marshal(s)
	if !s.canSuggest() || strings.Contains(string(raw), s.suggestion) || store.snapshot(dirs, 1)[0].Suggestion != s.suggestion || store.snapshot(dirs, 2)[0].Suggestion != "" {
		t.Fatal("建议隔离失败")
	}
	for _, v := range []string{"/review", "@foo", "a\nb", "token=private", strings.Repeat("字", 121)} {
		if cleanSuggestion(v) != "" {
			t.Fatal(v)
		}
	}
}

// TestNativeTitle 验证原生标题限定首轮和所属会话，手动名称优先。
func TestNativeTitle(t *testing.T) {
	s := &chatSession{ID: 1, Lead: "Antigravity", Title: "默认标题", awaitingTitle: true}
	store := chatStore{items: []*chatSession{s}}
	turn := acpTurn{q: agentRequest{ID: 1, firstTurn: true}, session: "a", emit: store.update}
	for _, msg := range []string{`{"sessionId":"a","update":{"sessionUpdate":"session_info_update","title":" 修复窗口缩放 "}}`, `{"sessionId":"b","update":{"sessionUpdate":"session_info_update","title":"别的会话"}}`} {
		if err := turn.update([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	store.update(agentEvent{ID: 1, Agent: s.Lead, Body: "完成", Done: true})
	if s.Title != "修复窗口缩放" {
		t.Fatal(s.Title)
	}
	s.Title = "手动标题"
	store.update(agentEvent{ID: 1, Agent: s.Lead, nativeTitle: "新标题"})
	store.update(agentEvent{ID: 1, Agent: s.Lead, Body: "续答", Done: true})
	if s.Title != "手动标题" {
		t.Fatal(s.Title)
	}
	if got := chatTitle("1. 修复窗口缩放。2. 补测试"); got != "修复窗口缩放" {
		t.Fatal(got)
	}
}
