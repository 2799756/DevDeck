package main

import (
	"regexp"
	"strings"
)

var (
	titleBreak   = regexp.MustCompile("[，。！？；、\\r\\n]+|[.,!?;]([ \\t]+|$)")
	titleIntro   = regexp.MustCompile("^(麻烦你|麻烦|能不能|可以帮我|请帮我|帮我|我想要|我想|请你|请问|这个|这块|这里|每次我|你好)+")
	titleFiller  = regexp.MustCompile("^(修改|调整|优化|改|看|检查|处理)一下$")
	titleSuffix  = regexp.MustCompile("(可以吗|好吗|行吗|一下|呢|吧|啊)$")
	titleRemoval = regexp.MustCompile("^(.{1,6})不需要(.{1,8})了$")
	titlePending = regexp.MustCompile("^点击(.{1,8})了还没(有)?(.{1,6})$")
)

// chatTitle 从用户原文中选取首个有内容的短句，保留文件名和版本号。
func chatTitle(prompt string) string {
	for _, part := range titleBreak.Split(prompt, -1) {
		part = strings.Join(strings.Fields(part), " ")
		part = strings.TrimPrefix(part, "# ")
		topic := strings.TrimSpace(titleIntro.ReplaceAllString(part, ""))
		if topic == "" || titleFiller.MatchString(topic) {
			continue
		}
		topic = strings.ReplaceAll(titleSuffix.ReplaceAllString(topic, ""), "的的", "的")
		if topic == "" {
			continue
		}
		if subject, _, ok := strings.Cut(topic, "感觉"); ok && len([]rune(subject)) >= 3 {
			topic = subject
		}
		topic = titleRemoval.ReplaceAllString(topic, "取消$1$2")
		topic = titlePending.ReplaceAllString(topic, "点击${1}后未$3")
		return shortChatTitle(topic)
	}
	return shortChatTitle(strings.Join(strings.Fields(prompt), " "))
}

// shortChatTitle 优先在自然停顿处收尾，无法拆分时保留完整短句。
func shortChatTitle(topic string) string {
	if topic == "" {
		return "新对话"
	}
	chars := []rune(topic)
	if len(chars) <= 16 {
		return topic
	}
	for _, sep := range []string{"然后", "并且", "同时", "但是", "的时候", "之后"} {
		if first, _, ok := strings.Cut(topic, sep); ok && len([]rune(first)) >= 4 && len([]rune(first)) <= 16 {
			return strings.TrimSpace(first)
		}
	}
	// 与手动命名的长度上限一致，避免整段无标点内容进入会话索引。
	if len(chars) > 80 {
		return string(chars[:79]) + "…"
	}
	return topic
}
