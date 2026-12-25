package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const hintMarker = "<!--devdeck:"

// titleInstruction 仅在首轮请求侧栏标题。
const titleInstruction = "\n\n[DevDeck 界面] 仅在回答末尾另起一行按模板填写会话标题。用用户的语言概括核心目标，突出对象和动作或问题，保留关键技术名，中文 6 至 16 字。省略寒暄、编号、引号和凭据。严格输出格式时跳过。\n" + hintMarker + `{"title":""}-->`

// splitChatTitle 提取末行标题，兼容旧会话返回的界面数据。
func splitChatTitle(answer string) (body, title string) {
	i := strings.LastIndex(answer, "\n"+hintMarker)
	if i < 0 || strings.TrimSpace(answer[:i]) == "" {
		return answer, ""
	}
	raw := strings.TrimSpace(answer[i+1+len(hintMarker):])
	if strings.ContainsAny(raw, "\r\n") {
		return answer, ""
	}
	body = strings.TrimRight(answer[:i], "\r\n")
	var data struct{ Title string }
	if len(raw) > 1024 || json.Unmarshal([]byte(strings.TrimSuffix(raw, "-->")), &data) != nil {
		return body, ""
	}
	return body, cleanChatTitle(data.Title)
}

// cleanChatTitle 统一校验原生标题与首轮生成标题，拒绝多行内容和敏感信息。
func cleanChatTitle(title string) string {
	title = strings.Trim(strings.TrimSpace(title), "“”\"《》`。！？， ")
	if title == "" || utf8.RuneCountInString(title) > 48 || strings.IndexFunc(title, unicode.IsControl) >= 0 || redactExcerpt(title) != title || strings.Contains(title, hintMarker) || strings.HasPrefix(title, "[DevDeck") {
		return ""
	}
	return title
}

// visibleDelta 缓存跨片段的标记前缀，防止界面数据闪入流式正文。
func visibleDelta(pending *string, delta string) string {
	text := *pending + delta
	*pending = ""
	marker := "\n" + hintMarker
	if before, _, found := strings.Cut(text, marker); found {
		*pending = marker
		return before
	}
	for n := min(len(text), len(marker)-1); n > 0; n-- {
		if strings.HasSuffix(text, marker[:n]) {
			*pending = marker[:n]
			return text[:len(text)-n]
		}
	}
	return text
}

var (
	titleBullet  = regexp.MustCompile(`(?m)^[ \t]*(?:[-*+] |#{1,6} |[0-9]+(?:[.)、][ \t]+|、))+`)
	titleImage   = regexp.MustCompile(`(?i)\[image:[^\]\r\n]*\]`)
	titleBreak   = regexp.MustCompile("[，。！？；、\\r\\n]+|[.,!?;]([ \\t]+|$)")
	titleIntro   = regexp.MustCompile("^(麻烦你|麻烦|能不能|可以帮我|请帮我|帮我|我想要|我想|请你|请问|这个|这块|这里|每次我|你好)+")
	titleFiller  = regexp.MustCompile("^(修改|调整|优化|改|看|检查|处理)一下$")
	titleSuffix  = regexp.MustCompile("(可以吗|好吗|行吗|一下|呢|吧|啊)$")
	titleRemoval = regexp.MustCompile("^(.{1,6})不需要(.{1,8})了$")
	titlePending = regexp.MustCompile("^点击(.{1,8})了还没(有)?(.{1,6})$")
)

// chatTitle 从用户原文中选取首个有内容的短句，保留文件名和版本号。
func chatTitle(prompt string) string {
	prompt = titleBullet.ReplaceAllString(titleImage.ReplaceAllString(redactExcerpt(prompt), ""), "")
	for _, part := range titleBreak.Split(prompt, -1) {
		part = strings.Join(strings.Fields(part), " ")
		if strings.HasPrefix(part, "<") || strings.HasPrefix(part, "```") || strings.HasPrefix(part, "[项目固定上下文]") {
			continue
		}
		topic := strings.TrimSpace(titleIntro.ReplaceAllString(part, ""))
		if topic == "" || titleFiller.MatchString(topic) || topic == "看一下" {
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
	// 长句优先在分词处结束，避免侧栏展示过长的原始请求。
	if len(chars) > 36 {
		for i := 35; i >= 18; i-- {
			if unicode.IsSpace(chars[i]) {
				return string(chars[:i]) + "…"
			}
		}
		return string(chars[:35]) + "…"
	}
	return topic
}
