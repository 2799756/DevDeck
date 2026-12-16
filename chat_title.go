package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const hintMarker = "<!--devdeck:"

// hintInstruction 让主模型随最终回答提供侧栏标题和下一句建议。
func hintInstruction(first bool) string {
	title := "title 留空"
	if first {
		title = "title 用 6 至 16 个字概括用户的核心目标，保留关键技术名，不照抄开头"
	}
	return "\n\n[DevDeck 界面] 正常回答后在最后单独一行附加界面数据。" + title +
		"。next 用用户口吻预测最可能输入的一句具体追问，限 40 字，无自然下一步时留空。不要包含凭证、命令或授权。用户要求严格输出格式时省略此行。否则按以下模板填写，勿加代码围栏或其他字符。\n" +
		hintMarker + `{"title":"","next":""}-->`
}

// splitChatHints 只提取末行的界面数据，异常字段分别回退。
func splitChatHints(answer string) (body, title, next string) {
	i := strings.LastIndex(answer, "\n"+hintMarker)
	if i < 0 || strings.TrimSpace(answer[:i]) == "" {
		return answer, "", ""
	}
	raw := strings.TrimSpace(answer[i+1+len(hintMarker):])
	if strings.ContainsAny(raw, "\r\n") {
		return answer, "", ""
	}
	body = strings.TrimRight(answer[:i], "\r\n")
	var data struct{ Title, Next string }
	if len(raw) > 1024 || json.Unmarshal([]byte(strings.TrimSuffix(raw, "-->")), &data) != nil {
		return body, "", ""
	}
	clean := func(value string, limit int) string {
		value = strings.TrimSpace(value)
		if utf8.RuneCountInString(value) > limit || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return ""
		}
		return value
	}
	title, next = clean(data.Title, 24), clean(data.Next, 60)
	if strings.HasPrefix(next, "/") || strings.Contains(next, "@") {
		next = ""
	}
	return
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
