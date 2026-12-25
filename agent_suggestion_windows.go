package main

import (
	"bufio"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const predictionPrompt = "根据这次对话，预测用户接下来最可能输入的一句话。沿用用户的语言和口吻，只输出简短的消息正文。没有明确下一步时留空。不要调用工具，不要编造授权、凭据或命令。"

// canSuggest 只在主会话成功结束且没有排队消息时展示预测。
func (s *chatSession) canSuggest() bool {
	return s.ParentID == 0 && s.Thread != "" && s.Status == "已完成" && len(s.Follows) == 0 && !s.testsFailed() && (s.Lead == "Codex" || s.Lead == "Claude Code")
}

// cleanSuggestion 只接受简短、单行且不触发命令或引用的普通文本。
func cleanSuggestion(text string) string {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > 120 || strings.IndexFunc(text, unicode.IsControl) >= 0 || strings.HasPrefix(text, "/") || strings.ContainsAny(text, "@\u2028\u2029") || strings.Contains(text, hintMarker) || redactExcerpt(text) != text {
		return ""
	}
	return text
}

// samplePrompt 在已完成的原生轮次上独立采样，旧版本拒绝请求时保留原回答。
func (c *codexRPC) samplePrompt(thread string) string {
	var result struct{ Text, SourceTurnID string }
	if c.lastTurn == "" || c.request(6, "thread/sample", rpcFields{"threadId": thread, "expectedTurnId": c.lastTurn, "prompt": predictionPrompt, "effort": "low", "disableMcp": true}, &result) != nil || result.SourceTurnID != "" && result.SourceTurnID != c.lastTurn {
		return ""
	}
	return cleanSuggestion(result.Text)
}

// claudeStream 允许在 result 之后预读原生建议，未提供建议时交还下一轮首帧。
type claudeStream struct {
	*bufio.Scanner
	pending <-chan bool
}

// Scan 接管预读结果，保证同一管道始终只有一个读取者。
func (s *claudeStream) Scan() bool {
	if pending := s.pending; pending != nil {
		s.pending = nil
		if <-pending {
			return true
		}
	}
	return s.Scanner.Scan()
}

// awaitSuggestion 等待可选的建议事件，不阻塞本轮结束和下一轮发送。
func (s *claudeStream) awaitSuggestion(thread string, publish func(string)) {
	pending := make(chan bool, 1)
	s.pending = pending
	go func() {
		for s.Scanner.Scan() {
			var f struct {
				Type, Suggestion string
				Session          string `json:"session_id"`
				Parent           string `json:"parent_tool_use_id"`
			}
			if json.Unmarshal(s.Bytes(), &f) != nil {
				pending <- true
				return
			}
			// 限额通知可出现在 result 与建议之间，不消耗下一轮的消息。
			if f.Type == "rate_limit_event" {
				continue
			}
			if f.Type != "prompt_suggestion" {
				pending <- true
				return
			}
			if f.Session == thread && f.Parent == "" {
				text := cleanSuggestion(f.Suggestion)
				pending <- false
				if text != "" {
					publish(text)
				}
				return
			}
		}
		pending <- false
	}()
}

// startSuggestion 仅借用刚完成的空闲连接，超时或用户继续输入时让正常对话优先。
func startSuggestion(id int, thread string, publish func(string)) {
	idleAgents.Lock()
	defer idleAgents.Unlock()
	p := idleAgents.items[id]
	if p == nil || !p.predict || p.thread != thread || p.ctx.Err() != nil || p.sampling {
		return
	}
	if p.claude != nil {
		p.claude.awaitSuggestion(thread, func(text string) {
			if p.ctx.Err() == nil {
				publish(text)
			}
		})
		return
	}
	if p.codex == nil {
		return
	}
	p.sampling = true
	go func() {
		timeout := time.AfterFunc(30*time.Second, p.cancel)
		text := p.codex.samplePrompt(thread)
		ok := timeout.Stop()
		idleAgents.Lock()
		p.sampling = false
		valid := ok && idleAgents.items[id] == p && p.ctx.Err() == nil
		idleAgents.Unlock()
		if valid && text != "" {
			publish(text)
		}
	}()
}
