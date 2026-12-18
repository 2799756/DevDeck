package main

import (
	"context"
	"strings"
	"testing"
)

// TestChatHints 验证首轮语义标题、追问与正文分离，续聊保留原名。
func TestChatHints(t *testing.T) {
	store := &chatStore{}
	dir := t.TempDir()
	q := agentRequest{Project: "p", Lead: "Codex", Prompt: "怎么又出错了？请分析启动时的端口冲突"}
	if err := store.handle(chatCommand{Action: "send", ID: 1, Request: q}, map[string]string{"p": dir}); err != nil {
		t.Fatal(err)
	}
	s := store.find(1)
	answer := "正文\n<!--devdeck:" + `{"title":"排查启动端口冲突","next":"如何避免再次冲突？"}-->`
	runAgentFlow(t.Context(), store.queue[0], dir, func(_ context.Context, _, _, prompt string) (string, error) {
		if !strings.Contains(prompt, hintMarker) || !strings.Contains(prompt, "核心目标") {
			t.Fatal(prompt)
		}
		return answer, nil
	}, store.update)
	if s.Title != "排查启动端口冲突" || s.NextPrompt != "如何避免再次冲突？" || s.Messages[len(s.Messages)-1].Body != "正文" {
		t.Fatal(s)
	}
	s.Title = "手动标题"
	store.update(agentEvent{ID: 1, Done: true, Body: "续答", title: "覆盖"})
	if s.Title != "手动标题" || s.NextPrompt != "" {
		t.Fatal(s)
	}
	for i := 0; i <= len(answer); i++ {
		var pending string
		if got := visibleDelta(&pending, answer[:i]) + visibleDelta(&pending, answer[i:]); got != "正文" {
			t.Fatal(i, got)
		}
	}
}

// TestChatHintsFallback 验证缺少提示、错误格式和命令建议时的回退。
func TestChatHintsFallback(t *testing.T) {
	for _, suffix := range []string{"", "\n<!--devdeck:bad-->", "\n<!--devdeck:" + `{"next":"/review"}-->`} {
		if body, title, next := splitChatHints("正文" + suffix); body != "正文" || title != "" || next != "" {
			t.Fatal(body, title, next)
		}
	}
}

// TestChatTitle 验证标题跳过口语引导，保留主题和技术名称。
func TestChatTitle(t *testing.T) {
	for prompt, want := range map[string]string{
		"对话里的的执行过程。在执行中是展开的":           "对话里的执行过程",
		"这个，每次我点击模型了还没选择":              "点击模型后未选择",
		"这块修改一下。点击文件直接打开":              "点击文件直接打开",
		"右键不需要置顶了吧。左边都有":               "取消右键置顶",
		"这个对话摘要感觉不够简洁呢？怎么还有半句话的。":      "对话摘要",
		"请帮我修复 main.go 然后重新运行单元测试":     "修复 main.go",
		"请求超时，检查网络":                    "请求超时",
		"Update Go 1.24.1. Run tests.": "Update Go 1.24.1",
		"你好":                           "你好",
	} {
		if got := chatTitle(prompt); got != want {
			t.Errorf("%q 标题为 %q，期望 %q", prompt, got, want)
		}
	}
}

// TestPlanChatTitle 验证计划提示不会进入新会话标题。
func TestPlanChatTitle(t *testing.T) {
	store := &chatStore{}
	q := agentRequest{Project: "p", Lead: "Codex", Prompt: "优化侧栏布局。保留搜索框", Plan: true}
	if err := store.handle(chatCommand{Action: "send", ID: 1, Request: q}, map[string]string{"p": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if got := store.find(1).Title; got != "优化侧栏布局" {
		t.Fatal(got)
	}
}
