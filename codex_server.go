package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"

	"slices"
	"strings"
	"time"
)

type rpcFields map[string]any
type codexRPC struct {
	scan *bufio.Scanner
	out  *json.Encoder
}
type codexFrame struct {
	ID             json.RawMessage
	Method         string
	Params, Result json.RawMessage
	Error          *struct{ Message string }
}
type codexModel struct {
	InputModalities, AdditionalSpeedTiers []string
	ServiceTiers                          []struct{ ID string }

	Model                     string
	SupportedReasoningEfforts []struct{ ReasoningEffort string }
}

// connectCodex 使用官方 stdio 协议握手，不读取客户端凭据。
func connectCodex(r io.Reader, w io.Writer) (*codexRPC, error) {
	c := &codexRPC{bufio.NewScanner(r), json.NewEncoder(w)}
	c.scan.Buffer(make([]byte, 65536), 16<<20)
	err := c.request(1, "initialize", rpcFields{"clientInfo": rpcFields{"name": "devdeck", "title": "DevDeck", "version": "1.0.0"}}, nil)
	if err == nil {
		err = c.out.Encode(rpcFields{"method": "initialized"})
	}
	return c, err
}

// read 解码一条协议消息，限制单帧大小。
func (c *codexRPC) read() (codexFrame, error) {
	var frame codexFrame
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			return frame, err
		}
		return frame, fmt.Errorf("Codex App Server 已断开，请检查 CLI 版本和登录状态")
	}
	err := json.Unmarshal(c.scan.Bytes(), &frame)
	return frame, err
}

// request 等待对应响应，对未支持的反向请求显式拒绝。
func (c *codexRPC) request(id int, method string, params rpcFields, dest any) error {
	if err := c.out.Encode(rpcFields{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		f, err := c.read()
		if err != nil {
			return err
		}
		if f.Method != "" && len(f.ID) > 0 {
			if err = c.reject(f.ID); err != nil {
				return err
			}
			continue
		}
		if string(f.ID) != fmt.Sprint(id) {
			continue
		}
		if f.Error != nil {
			return fmt.Errorf("%s：%s", method, f.Error.Message)
		}
		if dest != nil {
			return json.Unmarshal(f.Result, dest)
		}
		return nil
	}
}

// reject 拒绝当前工作台尚未实现的协议操作。
func (c *codexRPC) reject(id json.RawMessage) error {
	return c.out.Encode(rpcFields{"id": id, "error": rpcFields{"code": -32601, "message": "Unsupported request"}})
}

// listCodexModels 从本机已登录客户端获取可用模型与推理选项。
func listCodexModels(ctx context.Context, dir string) ([]codexModel, error) {
	ctx, cancel := context.WithCancel(ctx)
	h := newCodexHelper(ctx, 30*time.Second, startCodexProbe(dir))
	defer func() { cancel(); <-h.done }()
	return h.models(ctx)
}

// models 分页读取模型，重连后从第一页重新开始。
func (h *codexHelper) models(ctx context.Context) ([]codexModel, error) {
	var models []codexModel
	err := h.query(ctx, func(c *codexRPC) error {
		models = nil
		var page struct {
			Data       []codexModel
			NextCursor string
		}
		params := rpcFields{"limit": 100}
		for id := 2; id < 12; id++ {
			page.NextCursor = ""
			if err := c.request(id, "model/list", params, &page); err != nil {
				return err
			}
			models = append(models, page.Data...)
			if page.NextCursor == "" {
				break
			}
			params["cursor"] = page.NextCursor
		}
		return nil
	})
	return models, err
}

// codexTurn 独立会话恢复原生线程，跨 Agent 协作使用隔离的临时线程。
func codexTurn(ctx context.Context, r io.Reader, w io.Writer, q agentRequest, dir, prompt string, decisions <-chan string, emit func(agentEvent)) (string, error) {
	c, err := connectCodex(r, w)
	if err != nil {
		return "", err
	}
	method := "thread/start"
	params := rpcFields{"cwd": dir, "sandbox": "read-only", "approvalPolicy": "never"}
	if q.Helper != "" {
		params["ephemeral"] = true
	} else {
		if q.Thread != "" {
			method = "thread/resume"
			params["threadId"] = q.Thread
			params["excludeTurns"] = true
		}

	}
	if q.Write {
		params["sandbox"] = "workspace-write"
		params["approvalPolicy"] = "on-request"
	}
	if q.Model != "" {
		params["model"] = q.Model
	}
	var started struct {
		Thread                 struct{ ID, Cwd string }
		Model, ReasoningEffort string
		Sandbox                struct{ Type string }
	}
	if err = c.request(2, method, params, &started); err != nil {
		return "", err
	}
	expected := "readOnly"
	if q.Write {
		expected = "workspaceWrite"
	}
	if started.Sandbox.Type != expected {
		return "", fmt.Errorf("Codex 实际沙箱 %q 与请求不符，已停止", started.Sandbox.Type)
	}
	if started.Thread.Cwd != "" && writeRoot(started.Thread.Cwd) != writeRoot(dir) {
		return "", fmt.Errorf("Codex 会话目录与项目不符，请新建会话")
	}
	thread := started.Thread.ID
	if thread == "" || q.Thread != "" && q.Thread != thread {
		return "", fmt.Errorf("Codex 线程不匹配")
	}
	if q.Model != "" && started.Model != q.Model {
		return "", fmt.Errorf("Codex 返回模型 %s，与选择不符，已停止", started.Model)
	}
	meta := agentEvent{ID: q.ID, Agent: "Codex", Model: started.Model, Effort: started.ReasoningEffort}
	if q.Helper == "" {
		meta.Thread = thread
	}
	if q.Compact {
		if q.Thread == "" || q.Write || q.Helper != "" {
			return "", fmt.Errorf("压缩需要独立只读原生会话")
		}
		emit(meta)
		return c.compact(thread, q.ID, emit)
	}
	input := []rpcFields{{"type": "text", "text": prompt, "text_elements": []string{}}}
	if q.ImageURL != "" {
		input = append(input, rpcFields{"type": "image", "url": q.ImageURL})
	}
	turn := rpcFields{"threadId": thread, "input": input, "serviceTierForTurn": "default"}
	if q.FastTier != "" {
		turn["serviceTierForTurn"] = q.FastTier
	}
	if q.Effort != "" {
		turn["effort"] = q.Effort
		meta.Effort = q.Effort
	}
	emit(meta)
	var response struct{ Turn struct{ ID string } }
	if err = c.request(3, "turn/start", turn, &response); err != nil {
		return "", err
	}
	if response.Turn.ID == "" {
		return "", fmt.Errorf("Codex 未返回轮次编号")
	}
	var answer, partial strings.Builder
	var last time.Time
	for {
		f, err := c.read()
		if err != nil {
			return "", err
		}
		if f.Method == "account/rateLimits/updated" && len(f.ID) == 0 {
			var update codexUsage
			if json.Unmarshal(f.Params, &update) == nil {
				if limits := update.allowances(); len(limits) > 0 {
					emit(agentEvent{ID: q.ID, Agent: "Codex", limits: limits})
				}
			}
			continue
		}
		var p struct {
			ThreadID, TurnID, Delta, Command, Cwd, Reason, GrantRoot string
			TokenUsage                                               *codexTokens
			Item                                                     struct {
				Type, Text, Phase, Status string
				Changes                   []reportedChange
			}
			Turn struct {
				ID, Status string
				Error      *struct{ Message string }
			}
		}
		if err = json.Unmarshal(f.Params, &p); err != nil {
			continue
		}
		if len(f.ID) > 0 {
			allowed := q.Write && p.ThreadID == thread && p.TurnID == response.Turn.ID
			if !allowed || (f.Method != "item/commandExecution/requestApproval" && f.Method != "item/fileChange/requestApproval") {
				if err = c.reject(f.ID); err != nil {
					return "", err
				}
				continue
			}
			action := "运行命令"
			if f.Method == "item/fileChange/requestApproval" {
				action = "修改文件"
			}
			detail := strings.Join([]string{action, p.Command, p.Cwd, p.GrantRoot, p.Reason}, "\n")
			emit(agentEvent{ID: q.ID, Agent: "Codex", Approval: detail})
			var decision string
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case decision = <-decisions:
			}
			if decision != "accept" {
				decision = "decline"
			}
			if err = c.out.Encode(rpcFields{"id": f.ID, "result": rpcFields{"decision": decision}}); err != nil {
				return "", err
			}
			continue
		}
		if p.ThreadID != thread || p.TurnID != "" && p.TurnID != response.Turn.ID {
			continue
		}
		switch f.Method {
		case "thread/tokenUsage/updated":
			if p.TurnID == response.Turn.ID && p.TokenUsage != nil {
				emit(agentEvent{ID: q.ID, Agent: "Codex", Meter: p.TokenUsage})
			}
		case "item/agentMessage/delta":
			partial.WriteString(p.Delta)
			if partial.Len() > maxLogBytes {
				return "", fmt.Errorf("回复超出容量限制")
			}
			if time.Since(last) >= 80*time.Millisecond {
				emit(agentEvent{ID: q.ID, Agent: "Codex", Delta: partial.String()})
				partial.Reset()
				last = time.Now()
			}
		case "item/started":
			// 只展示当前轮的活动类别，不记录工具参数和命令内容。
			if p.TurnID == response.Turn.ID {
				label := map[string]string{"commandExecution": "执行命令", "fileChange": "处理文件变更", "mcpToolCall": "调用工具", "webSearch": "搜索资料", "reasoning": "思考中", "agentMessage": "生成回复"}[p.Item.Type]
				if label != "" {
					emit(agentEvent{ID: q.ID, Agent: "Codex", Activity: label})
				}
			}
		case "item/completed":
			if q.Write && q.report != nil && p.TurnID == response.Turn.ID && p.Item.Type == "fileChange" && p.Item.Status == "completed" {
				q.report(p.Item.Changes)
			}
			if p.Item.Type == "agentMessage" {
				if p.Item.Phase == "final_answer" {
					answer.Reset()
				}
				if answer.Len() > 0 {
					answer.WriteString("\n\n")
				}
				answer.WriteString(p.Item.Text)
				if answer.Len() > maxLogBytes {
					return "", fmt.Errorf("回复超出容量限制")
				}
			}
		case "turn/completed":
			if p.Turn.ID != response.Turn.ID {
				continue
			}
			if p.Turn.Error != nil {
				return "", fmt.Errorf("Codex：%s", p.Turn.Error.Message)
			}
			if p.Turn.Status != "completed" || answer.Len() == 0 {
				return "", fmt.Errorf("Codex 未返回完整回答（%s）", p.Turn.Status)
			}
			return answer.String(), nil
		}
	}
}

// compact 只在当前线程的压缩轮次明确结束后报告成功，拒绝额外工具请求。
func (c *codexRPC) compact(thread string, id int, emit func(agentEvent)) (string, error) {
	if err := c.out.Encode(rpcFields{"id": 3, "method": "thread/compact/start", "params": rpcFields{"threadId": thread}}); err != nil {
		return "", err
	}
	accepted, done := false, false
	var turn string
	for !accepted || !done {
		f, err := c.read()
		if err != nil {
			return "", fmt.Errorf("未确认压缩结果：%w", err)
		}
		if len(f.ID) > 0 {
			if f.Method != "" {
				if err = c.reject(f.ID); err != nil {
					return "", err
				}
				continue
			}
			if string(f.ID) == "3" {
				if f.Error != nil {
					return "", fmt.Errorf("Codex 压缩失败：%s", f.Error.Message)
				}
				accepted = true
			}
			continue
		}
		var p struct {
			ThreadID, TurnID string
			Turn             struct{ ID, Status string }
			TokenUsage       *codexTokens
		}
		if json.Unmarshal(f.Params, &p) != nil || p.ThreadID != thread {
			continue
		}
		switch f.Method {
		case "turn/started":
			turn = p.Turn.ID
		case "thread/tokenUsage/updated":
			if p.TokenUsage != nil && turn != "" && p.TurnID == turn {
				emit(agentEvent{ID: id, Agent: "Codex", Meter: p.TokenUsage})
			}
		case "turn/completed":
			if turn == "" || p.Turn.ID != turn {
				continue
			}
			if p.Turn.Status != "completed" {
				return "", fmt.Errorf("Codex 压缩未完成")
			}
			done = true
		}
	}
	return "Codex 已压缩原生上下文，本地聊天记录保留。", nil
}

// checkAttachment 仅接受有界的本地图片数据，禁止外部地址和本机路径。
func checkAttachment(url string) error {
	head, data, ok := strings.Cut(url, ",")
	if !ok || len(data) > 3<<20 || (head != "data:image/png;base64" && head != "data:image/jpeg;base64") {
		return fmt.Errorf("仅支持 2 MiB 内的 PNG 或 JPEG")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(raw) > 2<<20 {
		return fmt.Errorf("图片过大或编码无效")
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || head != "data:image/"+kind+";base64" || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 {
		return fmt.Errorf("图片格式或尺寸无效")
	}
	return nil
}

// checkModelOptions 仅使用当前 CLI 报告的能力，避免在不支持的模型上提交高成本请求。
func checkModelOptions(q agentRequest, models []codexModel) error {
	if q.FastTier == "" && q.ImageURL == "" && q.Effort == "" {
		return nil
	}
	for _, m := range models {
		if m.Model != q.Model {
			continue
		}
		if q.ImageURL != "" && !slices.Contains(m.InputModalities, "image") {
			return fmt.Errorf("此模型未声明图片支持")
		}
		if q.Effort != "" && !slices.ContainsFunc(m.SupportedReasoningEfforts, func(v struct{ ReasoningEffort string }) bool { return v.ReasoningEffort == q.Effort }) {
			return fmt.Errorf("请重新选择思考等级")
		}
		if q.FastTier != "" && !slices.ContainsFunc(m.ServiceTiers, func(v struct{ ID string }) bool { return v.ID == q.FastTier }) && !(q.FastTier == "priority" && slices.Contains(m.AdditionalSpeedTiers, "fast")) {
			return fmt.Errorf("此模型未声明 Fast 支持")
		}
		return nil
	}
	return fmt.Errorf("请刷新并选择支持该选项的 Codex 模型")
}
