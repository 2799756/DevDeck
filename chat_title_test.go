package main

import "testing"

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
