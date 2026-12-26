package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"time"
)

type acpTurn struct {
	q            agentRequest
	dir, session string
	stat         *callStat
	emit         func(agentEvent)
	answer       strings.Builder
	sent         int
	last         time.Time
	tools        map[string]*acpTool
	thinking     *agentActivity
	declined     bool
	tests        codexTests
	question     *acpQuestion
	priorUsage   tokenCount
	messageStart int64
	warningStart int
}

type acpUsage struct {
	InputTokens, OutputTokens, CachedReadTokens, ThoughtTokens, TotalTokens int64
}

// counts 校验 ACP 的单轮计数，调用方只保留最新快照。
func (u acpUsage) counts() *tokenCount {
	return cliTokens{Input: u.InputTokens, Output: u.OutputTokens, Cache: u.CachedReadTokens, Thinking: u.ThoughtTokens, Total: u.TotalTokens}.counts(false)
}

type acpResult struct {
	StopReason string
	Usage      *acpUsage
}

// checkResult 问答会产生多个原生请求，每个请求只计最后一次用量。
func (t *acpTurn) checkResult(result acpResult) error {
	if u := result.Usage; u != nil {
		t.recordUsage(u)
	}
	switch result.StopReason {
	case "end_turn":
		return nil
	case "cancelled":
		return fmt.Errorf("Antigravity 已取消本轮任务")
	case "max_tokens", "max_turn_requests":
		return fmt.Errorf("Antigravity 达到本轮生成或请求上限，任务未完成")
	case "refusal":
		return fmt.Errorf("Antigravity 拒绝了本轮请求")
	default:
		return fmt.Errorf("Antigravity ACP 未确认本轮完成")
	}
}

// recordUsage 将当前原生请求的用量快照与已回答问题的用量合计。
func (t *acpTurn) recordUsage(usage *acpUsage) {
	if count := usage.counts(); count != nil {
		p := t.priorUsage
		t.stat.Tokens = &tokenCount{Input: p.Input + count.Input, Output: p.Output + count.Output,
			Cache: p.Cache + count.Cache, Thinking: p.Thinking + count.Thinking, Total: p.Total + count.Total}
	}
}

// finish 只在服务端确认结束并返回有效答复后关联会话。
func (t *acpTurn) finish() (string, error) {
	if t.q.Compact {
		if strings.TrimSpace(t.answer.String()) != "" {
			return "", fmt.Errorf("Antigravity 未确认原生压缩结果，已保留对话")
		}
		t.stat.nativeID = t.session
		return "Antigravity 已压缩原生上下文，本地聊天记录保留。", nil
	}
	// 官方 CLI 在用户拒绝后可能直接返回 end_turn，没有后续文本块。
	if t.declined && strings.TrimSpace(t.answer.String()) == "" {
		t.answer.WriteString("已拒绝本次操作，Antigravity 已结束本轮。")
	}
	t.flush()
	if strings.TrimSpace(t.answer.String()) == "" {
		return "", fmt.Errorf("Antigravity ACP 未返回文本回复")
	}
	if t.q.Helper == "" {
		t.stat.nativeID = t.session
	}
	return t.answer.String(), nil
}

// commentary 将实际工具调用前的说明固定在时间线上，普通连续文本仍拼为一条。
func (t *acpTurn) commentary() {
	body, _ := splitChatTitle(t.answer.String())
	if body = strings.TrimSpace(body); body != "" {
		a := beginActivity(id(), "commentary", "进展")
		a.StartedAt, a.Detail = t.messageStart, activityText(body, 2048)
		t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: a.finish(nil)})
	}
	t.answer.Reset()
	t.warningStart = 0
	t.sent, t.last = 0, time.Time{}
}

const acpTextInterval = 50 * time.Millisecond

// flush 合并相邻文本增量，审批或轮次结束时立即补齐最后一段。
func (t *acpTurn) flush() {
	if t.sent < t.answer.Len() {
		t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", Delta: t.answer.String()[t.sent:]})
		t.sent = t.answer.Len()
		t.last = time.Now()
	}
}

// update 只消费本会话本轮事件，忽略历史、用户消息及未声明的扩展。
func (t *acpTurn) update(params json.RawMessage) error {
	var p struct {
		SessionID string
		Update    struct {
			SessionUpdate, CurrentModeID, Title string
			Content                             json.RawMessage
			Entries                             []struct{ Content, Status string }
			Used, Size                          int64
			ConfigOptions                       []acpOption
			Meta                                struct {
				Antigravity struct{ TurnUsage *acpUsage }
			} `json:"_meta"`
		}
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return fmt.Errorf("读取 Antigravity ACP 会话更新失败：%w", err)
	}
	if p.SessionID != t.session {
		return nil
	}
	u := p.Update
	if u.SessionUpdate != "agent_thought_chunk" && t.thinking != nil {
		t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: t.thinking.finish(nil)})
		t.thinking = nil
	}
	switch u.SessionUpdate {
	case "session_info_update":
		if t.q.firstTurn && t.q.Helper == "" && u.Title != "" {
			t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", nativeTitle: u.Title})
		}
	case "agent_thought_chunk":
		// 只显示推理状态，不把思考文本拼入回复或落盘。
		t.q.idle.activity("", false)
		if t.thinking == nil {
			a := beginActivity(id(), "stage", "模型推理处理")
			t.thinking = &a
			t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: &a})
		}
	case "agent_message_chunk":
		var block struct{ Type, Text string }
		if err := json.Unmarshal(u.Content, &block); err != nil {
			return fmt.Errorf("读取 ACP 回复失败：%w", err)
		}
		if block.Type != "text" || block.Text == "" {
			return nil
		}
		// agy 会把执行器错误当成正常文本并返回 end_turn，不把原始服务端信息传给界面。
		if err := agyExecutorError(block.Text); err != nil {
			return err
		}
		if t.q.Compact && strings.TrimSpace(block.Text) != "" {
			return fmt.Errorf("Antigravity 未确认原生压缩结果，已保留对话")
		}
		if t.question != nil {
			// 提问工具的文本副本不重复展示，也不落入历史正文。
			return nil
		}
		if t.answer.Len() == 0 {
			t.messageStart = time.Now().UnixMilli()
			block.Text = strings.TrimLeft(block.Text, "\r\n")
		}
		if t.answer.Len()+len(block.Text) > maxLogBytes {
			return fmt.Errorf("Antigravity 回复超出容量限制")
		}
		if t.warningStart == 0 && possibleAgyError(block.Text) {
			t.warningStart = t.answer.Len() + 1
		}
		t.answer.WriteString(block.Text)
		if t.warningStart != 0 {
			candidate := t.answer.String()[t.warningStart-1:]
			if err := agyExecutorError(candidate); err != nil {
				return err
			}
			if possibleAgyError(candidate) {
				return nil
			}
			t.warningStart = 0
		}
		t.q.idle.activity("", false)
		if time.Since(t.last) >= acpTextInterval {
			t.flush()
		}
	case "tool_call", "tool_call_update":
		if t.q.Compact {
			return fmt.Errorf("Antigravity 压缩期间出现额外工具调用，已停止")
		}
		var tool struct{ Update acpToolCall }
		if err := json.Unmarshal(params, &tool); err != nil {
			return fmt.Errorf("读取 ACP 工具事件失败：%w", err)
		}
		if t.tools[tool.Update.ToolCallID] == nil && t.answer.Len() > 0 {
			t.commentary()
		}
		return t.toolUpdate(tool.Update)
	case "plan":
		if !t.q.Plan && t.q.Lead == "Antigravity" && u.Entries != nil && len(u.Entries) <= 60 {
			tasks := make([]agentTask, len(u.Entries))
			for i, e := range u.Entries {
				tasks[i] = agentTask{Step: e.Content, Status: e.Status}
			}
			emitTasks(t.q.ID, "Antigravity", tasks, t.emit)
		}
	case "usage_update":
		if u.Size > 0 && u.Used >= 0 && max(u.Size, u.Used) <= 1<<53 {
			t.stat.ContextUsed, t.stat.ContextSize = u.Used, u.Size
		}
		if usage := u.Meta.Antigravity.TurnUsage; usage != nil {
			t.recordUsage(usage)
		}
	case "current_mode_update", "config_option_update":
		mode := u.CurrentModeID
		if u.ConfigOptions != nil {
			s := acpSession{ConfigOptions: u.ConfigOptions}
			mode = s.option("mode").current()
		}
		if mode != "" && mode != agyMode(t.q) {
			return fmt.Errorf("Antigravity ACP 运行期间权限模式发生变化，已停止")
		}
	}
	return nil
}

// agyTurn 每次使用独立 ACP 连接，只有明确续聊的单人会话复用服务端历史。
func agyTurn(ctx context.Context, r io.Reader, w io.Writer, q agentRequest, dir, prompt string, stat *callStat, decisions <-chan string, emit func(agentEvent)) (string, error) {
	if q.Compact && (q.Thread == "" || q.Helper != "" || q.Lead != "Antigravity" || q.Write || q.Plan || q.Review || len(q.images()) != 0 || q.fileCount() != 0) {
		return "", fmt.Errorf("压缩需要独立只读 Antigravity 原生会话")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c, err := connectACP(ctx, r, w)
	if err != nil {
		return "", err
	}
	if len(q.images()) > 0 && !c.caps.PromptCapabilities.Image {
		return "", fmt.Errorf("当前 Antigravity ACP 未声明图片支持")
	}
	s, err := c.openSession(dir, q)
	if err != nil {
		return "", err
	}
	if q.Compact {
		if err := c.requireCompact(s.SessionID); err != nil {
			return "", err
		}
		prompt = "/compact"
	}
	body, err := c.runSession(s, q, dir, prompt, stat, decisions, emit)
	if err == nil {
		// 关闭超时只回收本进程，不重试已经执行完的任务。
		timeout := time.AfterFunc(2*time.Second, cancel)
		if closeErr := c.closeSession(s.SessionID); closeErr != nil && ctx.Err() == nil {
			log.Printf("Antigravity ACP 会话 %d 关闭失败：%v", q.ID, closeErr)
		}
		timeout.Stop()
	}
	return body, err
}

// runSession 在已确认的 ACP 会话中为每条消息建立独立轮次。
func (c *acpClient) runSession(s acpSession, q agentRequest, dir, prompt string, stat *callStat, decisions <-chan string, emit func(agentEvent)) (string, error) {
	if model := s.option("model").current(); validSlug(model) {
		stat.Model = model
	}
	effort := s.option("thought_level").current()
	if !validSlug(effort) {
		effort = q.AgyEffort
	}
	emit(agentEvent{ID: q.ID, Agent: "Antigravity", Model: stat.Model, Effort: effort, agySession: s.SessionID})
	t := &acpTurn{q: q, dir: dir, session: s.SessionID, stat: stat, emit: emit, tools: make(map[string]*acpTool)}
	return c.prompt(t, prompt, decisions)
}

// prompt 同一事件循环串行处理回复、审批和运行中引导，始终按请求编号区分回执。
func (c *acpClient) prompt(t *acpTurn, prompt string, decisions <-chan string) (answer string, err error) {
	q := t.q
	requestID, err := c.send("session/prompt", acpPrompt(t.session, prompt, q.images()))
	if err != nil {
		return "", err
	}
	var waiting []*acpPermission
	defer func() {
		if err != nil {
			for _, p := range waiting {
				_ = c.replyPermission(p.id, "")
			}
			_ = c.out.Encode(rpcFields{"jsonrpc": "2.0", "method": "session/cancel", "params": rpcFields{"sessionId": t.session}})
		}
	}()
	var steer <-chan steerInput
	if q.Helper == "" && !q.Compact {
		t.emit(turnStarted(q.ID, "Antigravity"))
		steer = q.steer
	}
	if steer != nil {
		t.emit(agentEvent{ID: q.ID, steering: &steerResult{ready: true}})
		defer t.emit(agentEvent{ID: q.ID, steering: &steerResult{}})
	}
	var pending steerInput
	var steerID string
	// agy 接收引导后会先结束旧请求，后续增量和终态用量由新请求承接。
	confirmSteer := func(problem string) {
		t.emit(agentEvent{ID: q.ID, steering: &steerResult{steerInput: pending, ready: true, problem: problem}})
		pending, steerID, steer = steerInput{}, "", q.steer
	}
	// 只在有待发文字时计时，后续分片停顿也能刷新，疑似错误前缀仍需等候判定。
	var flushAt <-chan time.Time
	for {
		if t.sent == t.answer.Len() || t.warningStart != 0 {
			flushAt = nil
		} else if flushAt == nil {
			flushAt = time.After(acpTextInterval - time.Since(t.last))
		}
		var decision <-chan string
		if len(waiting) > 0 {
			decision = decisions
		}
		select {
		case <-flushAt:
			flushAt = nil
			t.flush()
		case <-c.ctx.Done():
			return "", c.ctx.Err()
		case choice := <-decision:
			p := waiting[0]
			if err := p.respond(c, t, choice); err != nil {
				return "", err
			}
			waiting = waiting[1:]
			if len(waiting) > 0 {
				waiting[0].show(t)
			}
		case msg := <-steer:
			if len(waiting) > 0 || t.question != nil {
				t.emit(agentEvent{ID: q.ID, steering: &steerResult{steerInput: msg, problem: "请先处理当前审批或提问"}})
				continue
			}
			if len(msg.images) > 0 && !c.caps.PromptCapabilities.Image {
				t.emit(agentEvent{ID: q.ID, steering: &steerResult{steerInput: msg, ready: true, problem: "当前 ACP 会话不支持图片"}})
				continue
			}
			steerID, err = c.send("session/prompt", acpPrompt(t.session, msg.block+msg.text, msg.images))
			if err != nil {
				return "", err
			}
			pending, steer = msg, nil
		case f, open := <-c.frames:
			if err := f.check(open); err != nil {
				return "", err
			}
			switch {
			case f.Method == "session/request_permission" && len(f.ID) != 0:
				for _, p := range waiting {
					if string(p.id) == string(f.ID) {
						return "", fmt.Errorf("Antigravity ACP 重复提交了待审批编号")
					}
				}
				p := t.permission(f)
				if p == nil || decisions == nil || len(waiting) >= 16 {
					if err := c.reject(f); err != nil {
						return "", err
					}
					continue
				}
				waiting = append(waiting, p)
				if len(waiting) == 1 {
					p.show(t)
				}
			case f.Method != "" && len(f.ID) != 0:
				if err := c.reject(f); err != nil {
					return "", err
				}
			case f.Method == "session/update":
				asking := t.question != nil
				if err := t.update(f.Params); err != nil {
					return "", err
				}
				if steer != nil && asking != (t.question != nil) {
					t.emit(agentEvent{ID: q.ID, steering: &steerResult{ready: t.question == nil}})
				}
			case f.Method != "":
				continue
			case steerID != "" && string(f.ID) == steerID:
				var result acpResult
				if f.response(steerID, "session/prompt", &result) != nil || result.StopReason != "end_turn" {
					confirmSteer("Antigravity 未确认接收本轮引导")
				} else {
					confirmSteer("")
				}
			default:
				var result acpResult
				if err := f.response(requestID, "session/prompt", &result); err != nil {
					return "", err
				}
				if steerID != "" && result.StopReason == "end_turn" {
					requestID = steerID
					confirmSteer("")
					continue
				}
				if len(waiting) != 0 {
					return "", fmt.Errorf("Antigravity 在审批完成前结束了任务")
				}
				if err := t.checkResult(result); err != nil {
					return "", err
				}
				if t.question != nil {
					requestID, err = c.answerQuestion(t, decisions)
					if err != nil {
						return "", err
					}
					if steer != nil {
						t.emit(agentEvent{ID: q.ID, steering: &steerResult{ready: true}})
					}
					continue
				}
				return t.finish()
			}
		}
	}
}
