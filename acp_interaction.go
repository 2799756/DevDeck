package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const agyExecutorPrefix = "⚠ agent executor error:"

var agyStatusCode = regexp.MustCompile(`(?i)\b(?:error|status(?: code)?|http)[: ]+([45][0-9]{2})\b`)

// possibleAgyError 暂存可能跨帧的执行器标识，避免向界面发送原始诊断。
func possibleAgyError(text string) bool {
	return len(text) <= 128 && strings.HasPrefix(agyExecutorPrefix, strings.TrimSpace(strings.ReplaceAll(text, "⚠️", "⚠")))
}

// agyExecutorError 只匹配 CLI 的执行器标记，普通回复中讨论 HTTP 错误不算失败。
func agyExecutorError(text string) error {
	line := strings.TrimSpace(text)
	if !strings.HasPrefix(line, agyExecutorPrefix) && !strings.HasPrefix(line, "⚠️ agent executor error:") {
		return nil
	}
	code := ""
	if m := agyStatusCode.FindStringSubmatch(line); m != nil {
		code = "（HTTP " + m[1] + "）"
	}
	return fmt.Errorf("Antigravity 模型调用失败%s：%s", code, agentDiagnosis("", line))
}

type acpQuestion struct {
	toolID    string
	questions []inputQuestion
}

// parseAgyQuestions 对已知提问工具做有界转换，缺少结构时不得让排队消息冒充回答。
func parseAgyQuestions(raw json.RawMessage) ([]inputQuestion, error) {
	var payload struct {
		Questions []struct {
			Question string
			Options  []string
			Multi    bool `json:"is_multi_select"`
			Secret   bool `json:"is_secret"`
			IsSecret bool
		}
	}
	invalid := fmt.Errorf("Antigravity 提问格式不支持，已暂停后续任务")
	if len(raw) > 65536 || json.Unmarshal(raw, &payload) != nil || len(payload.Questions) < 1 || len(payload.Questions) > 12 {
		return nil, invalid
	}
	var questions []inputQuestion
	for i, item := range payload.Questions {
		if item.Secret || item.IsSecret || strings.TrimSpace(item.Question) == "" || len(item.Question) > 8192 || len(item.Options) > 32 {
			return nil, invalid
		}
		q := inputQuestion{ID: fmt.Sprintf("q%d", i+1), Header: fmt.Sprintf("问题 %d", i+1), Question: item.Question, IsOther: true, Multi: item.Multi}
		for _, option := range item.Options {
			if strings.TrimSpace(option) == "" || len(option) > 2048 {
				return nil, invalid
			}
			q.Options = append(q.Options, inputOption{Label: option})
		}
		questions = append(questions, q)
	}
	return questions, nil
}

// agyAnswer 按原始问题顺序汇总用户输入。agy 将下一条文本作为整组问题的回答。
func agyAnswer(questions []inputQuestion, decision string) (string, error) {
	if decision == "decline" {
		return "用户跳过了本次提问，未授权任何额外操作。", nil
	}
	var result struct {
		Answers map[string]struct{ Answers []string }
	}
	if json.Unmarshal([]byte(decision), &result) != nil || len(result.Answers) != len(questions) {
		return "", fmt.Errorf("Antigravity 回答与当前问题不匹配")
	}
	var answers []string
	for i, q := range questions {
		values := result.Answers[q.ID].Answers
		if len(values) != 1 || strings.TrimSpace(values[0]) == "" || len(values[0]) > 8192 {
			return "", fmt.Errorf("Antigravity 问题 %d 的回答无效", i+1)
		}
		text := values[0]
		if len(questions) > 1 || strings.HasPrefix(strings.TrimSpace(text), "/") {
			text = fmt.Sprintf("第 %d 题：%s", i+1, text)
		}
		answers = append(answers, text)
	}
	return strings.Join(answers, "\n"), nil
}

// answerQuestion 仅收到用户明确回答或跳过后，才在原生会话中继续当前任务。
func (c *acpClient) answerQuestion(t *acpTurn, decisions <-chan string) (string, error) {
	ask := t.question
	if decisions == nil || t.q.Lead != "Antigravity" || t.q.Compact {
		return "", fmt.Errorf("Antigravity 需要用户回答，当前调用无法交互，已暂停任务")
	}
	tool := t.tools[ask.toolID]
	a := tool.activity
	a.Kind, a.Title, a.Status = "approval", "回答问题", "waiting"
	t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", Approval: fmt.Sprintf("Antigravity 有 %d 个问题", len(ask.questions)),
		Interaction: &codexInteraction{Agent: "Antigravity", Questions: ask.questions}, ActivityItem: &a})
	var decision string
	// 模型已经结束本次 prompt，仍要监听 CLI 退出和取消，不让会话永久停在待回答。
	for decision == "" {
		select {
		case <-c.ctx.Done():
			return "", c.ctx.Err()
		case msg := <-t.q.steer:
			t.emit(agentEvent{ID: t.q.ID, steering: &steerResult{steerInput: msg, problem: "请先回答当前问题"}})
		case f, open := <-c.frames:
			if err := f.check(open); err != nil {
				return "", err
			}
			if len(f.ID) > 0 {
				if f.Method == "" {
					return "", fmt.Errorf("等待用户回答时收到意外 ACP 响应")
				}
				if err := c.reject(f); err != nil {
					return "", err
				}
			} else if f.Method == "session/update" {
				if err := t.update(f.Params); err != nil {
					return "", err
				}
				if t.question == nil {
					return "", fmt.Errorf("Antigravity 已撤回本次提问")
				}
			}
		case decision = <-decisions:
			if decision == "" {
				return "", fmt.Errorf("Antigravity 回答已失效")
			}
		}
	}
	text, err := agyAnswer(ask.questions, decision)
	if err != nil {
		return "", err
	}
	if t.stat.Tokens != nil {
		t.priorUsage = *t.stat.Tokens
	}
	id, err := c.send("session/prompt", acpPrompt(t.session, text, nil))
	if err != nil {
		return "", err
	}
	delete(t.tools, ask.toolID)
	t.question = nil
	if decision == "decline" {
		a.Title = "已跳过提问"
	}
	t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: a.finish(nil), Activity: "正在工作中"})
	return id, nil
}
