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
	lastTurn string
	scan     *bufio.Scanner
	out      *json.Encoder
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
	DefaultReasoningEffort    string `json:"defaultReasoningEffort,omitempty"`
	IsDefault                 bool   `json:"isDefault,omitempty"`
	SupportedReasoningEfforts []struct{ ReasoningEffort string }
}

// connectCodex 使用官方 stdio 协议握手，不读取客户端凭据。
func connectCodex(r io.Reader, w io.Writer) (*codexRPC, error) {
	return initializeCodex(r, w, false)
}

// initializeCodex 仅为启用预测的会话协商实验接口。
func initializeCodex(r io.Reader, w io.Writer, predict bool) (*codexRPC, error) {
	c := &codexRPC{scan: bufio.NewScanner(r), out: json.NewEncoder(w)}
	c.scan.Buffer(make([]byte, 65536), 16<<20)
	init := rpcFields{"clientInfo": rpcFields{"name": "devdeck", "title": "DevDeck", "version": "1.0.0"}}
	if predict {
		init["capabilities"] = rpcFields{"experimentalApi": true}
	}
	err := c.request(1, "initialize", init, nil)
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
			return fmt.Errorf("%s：%s", method, activityText(f.Error.Message, 1024))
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

// codexInput 为新轮次和即时引导生成相同的图文输入。
func codexInput(prompt string, images []string) []rpcFields {
	input := []rpcFields{{"type": "text", "text": prompt, "text_elements": []string{}}}
	for _, url := range images {
		input = append(input, rpcFields{"type": "image", "url": url})
	}
	return input
}

// configureWindowsSandbox 只为未选沙箱的当前线程补上兼容配置，保留实例和组织的显式选择。
func (c *codexRPC) configureWindowsSandbox(dir string, config, features rpcFields) error {
	var settings struct {
		Config struct {
			Windows struct {
				Sandbox  string
				AllowMXC *bool `json:"allow_mxc"`
			}
			Features struct {
				PreferMXC *bool `json:"prefer_mxc"`
			}
		}
	}
	if err := c.request(4, "config/read", rpcFields{"cwd": dir, "includeLayers": false}, &settings); err != nil {
		return fmt.Errorf("读取 Codex Windows 沙箱设置失败：%w", err)
	}
	windows := settings.Config.Windows
	if windows.Sandbox == "" {
		// 由 CLI 检测本机是否支持 MXC，不支持时仍在受限令牌沙箱中执行。
		if settings.Config.Features.PreferMXC == nil && (windows.AllowMXC == nil || *windows.AllowMXC) {
			features["prefer_mxc"] = true
		}
		config["windows"] = rpcFields{"sandbox": "unelevated"}
	}
	return nil
}

// codexTurn 独立会话恢复原生线程，跨 Agent 协作使用隔离的临时线程。
func codexTurn(ctx context.Context, r io.Reader, w io.Writer, q agentRequest, dir, prompt string, decisions <-chan string, emit func(agentEvent)) (string, error) {
	c, meta, err := openCodexThread(r, w, q, dir)
	if err != nil {
		return "", err
	}
	return c.runTurn(ctx, meta, q, dir, prompt, decisions, emit)
}

// openCodexThread 完成握手和权限校验，仅在新建连接时执行。
func openCodexThread(r io.Reader, w io.Writer, q agentRequest, dir string) (*codexRPC, agentEvent, error) {
	c, err := initializeCodex(r, w, q.predict)
	if err != nil {
		return nil, agentEvent{}, err
	}
	method := "thread/start"
	params := rpcFields{"cwd": dir, "sandbox": "read-only", "approvalPolicy": "never"}
	// 只对工作台当前线程声明交互工具，保持用户全局配置不变。
	features := rpcFields{"default_mode_request_user_input": true}
	if q.Write {
		features["request_permissions_tool"] = true
	}
	config := rpcFields{"features": features}
	params["config"] = config
	role := q.codex.Role
	if !q.Plan && !q.Compact && q.Lead == "Codex" {
		if hint := browserMCPInstruction(q.browserMCP); hint != "" {
			role = strings.TrimSpace(role + "\n" + hint)
		}
	}
	if role != "" {
		params["developerInstructions"] = role
	}
	if q.Helper != "" {
		params["ephemeral"] = true
	} else {
		if q.Thread != "" {
			method = "thread/resume"
			params["threadId"] = q.Thread
			params["excludeTurns"] = true
		}

	}
	expected := "readOnly"
	if q.Write && q.Permission == "full" {
		expected = "dangerFullAccess"
		params["sandbox"] = "danger-full-access"
		params["approvalPolicy"] = "never"
	} else if q.Write && q.Review {
		params["approvalPolicy"] = "untrusted"
	} else if !q.Compact {
		if err := c.configureWindowsSandbox(dir, config, features); err != nil {
			return nil, agentEvent{}, err
		}
		if q.Write {
			expected = "workspaceWrite"
			params["sandbox"] = "workspace-write"
			params["approvalPolicy"] = "on-request"
		}
	}
	if q.Model != "" {
		params["model"] = q.Model
	}
	var started struct {
		Thread                 struct{ ID, Cwd string }
		Model, ReasoningEffort string
		Sandbox                struct{ Type string }
		ApprovalPolicy         json.RawMessage
	}
	if err = c.request(2, method, params, &started); err != nil {
		msg := strings.ToLower(err.Error())
		if method != "thread/resume" || q.onMissingThread == nil || !strings.HasPrefix(msg, "thread/resume：") ||
			!(strings.Contains(msg, "no rollout found") || strings.Contains(msg, "thread not found")) {
			return nil, agentEvent{}, err
		}
		delete(params, "threadId")
		delete(params, "excludeTurns")
		if err = c.request(5, "thread/start", params, &started); err != nil {
			return nil, agentEvent{}, err
		}
		q.Thread = ""
		q.onMissingThread()
	}
	if len(started.ApprovalPolicy) != 0 && string(started.ApprovalPolicy) != fmt.Sprintf("%q", params["approvalPolicy"]) {
		return nil, agentEvent{}, fmt.Errorf("Codex 未采用所选审核策略，请检查实例配置")
	}
	if started.Sandbox.Type != expected {
		if expected == "workspaceWrite" && started.Sandbox.Type == "readOnly" {
			return nil, agentEvent{}, fmt.Errorf("Codex 仅提供只读沙箱，请切换到审核模式或检查 Windows 沙箱配置")
		}
		return nil, agentEvent{}, fmt.Errorf("Codex 实际沙箱 %q 与请求不符，已停止", started.Sandbox.Type)
	}
	if started.Thread.Cwd != "" && writeRoot(started.Thread.Cwd) != writeRoot(dir) {
		return nil, agentEvent{}, fmt.Errorf("Codex 会话目录与项目不符，请新建会话")
	}
	thread := started.Thread.ID
	if thread == "" || q.Thread != "" && q.Thread != thread {
		return nil, agentEvent{}, fmt.Errorf("Codex 线程不匹配")
	}
	if q.Model != "" && started.Model != q.Model {
		return nil, agentEvent{}, fmt.Errorf("Codex 返回模型 %s，与选择不符，已停止", started.Model)
	}
	meta := agentEvent{ID: q.ID, Agent: "Codex", Model: started.Model, Effort: started.ReasoningEffort}
	meta.Thread = thread
	return c, meta, nil
}

// runTurn 复用已校验的线程，每轮单独收集审批、用量和输出。
func (c *codexRPC) runTurn(ctx context.Context, meta agentEvent, q agentRequest, dir, prompt string, decisions <-chan string, emit func(agentEvent)) (string, error) {
	thread := meta.Thread
	if q.Helper != "" {
		meta.Thread = ""
	}
	if q.Compact {
		if q.Thread == "" || q.Write || q.Helper != "" {
			return "", fmt.Errorf("压缩需要独立只读原生会话")
		}
		emit(meta)
		return c.compact(thread, q.ID, emit)
	}
	input := codexInput(prompt, q.images())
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
	if err := c.request(3, "turn/start", turn, &response); err != nil {
		return "", err
	}
	if response.Turn.ID == "" {
		return "", fmt.Errorf("Codex 未返回轮次编号")
	}
	if q.Helper == "" && !q.Compact {
		emit(turnStarted(q.ID, "Codex"))
	}
	read := c.read
	if q.steer != nil {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		read = c.steerReader(ctx, q, thread, response.Turn.ID, emit)
		defer emit(agentEvent{ID: q.ID, steering: &steerResult{}})
	}
	// 仅缓存当前轮未结束的项目，输出增量按项目合并。
	type pendingItem struct {
		activity     agentActivity
		command, cwd string
	}
	pendingItems := map[string]pendingItem{}
	var tests codexTests
	// 待审批的补丁仅在本轮按操作编号暂存，未批准的内容不进入活动和历史。
	pendingEdits := map[string]*fileApproval{}
	// 分片可能把凭证标记和值拆开，保留有界原始行供下一次脱敏。
	tails := map[string]string{}
	discardLine := map[string]bool{}
	var outputAt time.Time
	var answer, partial strings.Builder
	var last time.Time
	// 等待用户前刷出最后一批文字，避免问题卡片缺失前文。
	flushText := func() {
		if partial.Len() == 0 {
			return
		}
		emit(agentEvent{ID: q.ID, Agent: "Codex", Delta: partial.String()})
		partial.Reset()
		last = time.Now()
	}
	for {
		f, err := read()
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
			codexApproval
			ItemID, ThreadID, TurnID, Delta, ThreadName string
			TokenUsage                                  *codexTokens
			WillRetry                                   *bool
			Error                                       *struct{ Message, CodexErrorInfo string }
			Item                                        struct {
				ID, Type, Text, Phase, Status, Command, Cwd, AggregatedOutput, Tool, Server, Query, Path string
				ExitCode                                                                                 *int
				DurationMs                                                                               *int64
				Changes                                                                                  []reportedChange
			}
			Turn struct {
				ID, Status string
				Items      []struct{ Type, Text, Phase string }
				Error      *struct{ Message string }
			}
		}
		if err = json.Unmarshal(f.Params, &p); err != nil {
			if len(f.ID) > 0 {
				if err := c.reject(f.ID); err != nil {
					return "", err
				}
			}
			continue
		}
		if len(f.ID) > 0 {
			owner := p.ThreadID == thread && p.TurnID == response.Turn.ID
			if owner {
				flushText()
			}
			if owner && f.Method == "item/fileChange/requestApproval" {
				p.preview = pendingEdits[p.ItemID]
			}
			if err = c.interact(ctx, f, q, owner, p.codexApproval, decisions, emit); err != nil {
				return "", err
			}
			continue
		}
		if p.ThreadID != thread || p.TurnID != "" && p.TurnID != response.Turn.ID {
			continue
		}
		switch f.Method {
		case "thread/name/updated":
			if q.firstTurn && q.Helper == "" && p.ThreadName != "" {
				emit(agentEvent{ID: q.ID, Agent: "Codex", nativeTitle: p.ThreadName})
			}
		case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta", "item/plan/delta", "item/fileChange/outputDelta":
			if p.Delta != "" {
				q.idle.activity("", false)
			}
		case "turn/plan/updated":
			var update struct{ Plan []agentTask }
			if p.TurnID == response.Turn.ID && !q.Plan && json.Unmarshal(f.Params, &update) == nil && update.Plan != nil {
				emitTasks(q.ID, "Codex", update.Plan, emit)
			}
		case "error":
			// 由服务端决定是否重试，客户端绝不重发同一轮的工具操作。
			if p.TurnID != response.Turn.ID || p.Error == nil {
				continue
			}
			if p.WillRetry == nil || !*p.WillRetry {
				return "", fmt.Errorf("Codex：%s", agentDiagnosis("", p.Error.Message+" "+p.Error.CodexErrorInfo))
			}
			emit(agentEvent{ID: q.ID, Agent: "Codex", Activity: "连接异常，Codex 正在重试"})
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
				flushText()
			}
		case "item/commandExecution/outputDelta":
			pending, ok := pendingItems[p.ItemID]
			a := pending.activity
			if !ok || a.Kind != "command" || p.TurnID != response.Turn.ID {
				continue
			}
			raw := tails[p.ItemID] + p.Delta
			if len(raw) > 8192 || discardLine[p.ItemID] {
				raw = raw[max(0, len(raw)-8192):]
				_, after, ok := strings.Cut(raw, "\n")
				discardLine[p.ItemID] = !ok
				raw = after
			}
			tails[p.ItemID] = raw
			a.Detail = commandTail(raw)
			pending.activity = a
			pendingItems[p.ItemID] = pending
			if time.Since(outputAt) >= 150*time.Millisecond {
				outputAt = time.Now()
				emit(agentEvent{ID: q.ID, Agent: "Codex", ActivityItem: &a})
			}
		case "item/started", "item/completed":
			if p.TurnID != response.Turn.ID {
				continue
			}
			it := p.Item
			delete(pendingEdits, it.ID)
			kind, title := "", ""
			switch it.Type {
			case "imageView":
				kind, title = "image", "读取图片"
			case "commandExecution":
				kind, title = "command", "执行命令"
			case "fileChange":
				kind, title = "edit", "处理文件变更"
			case "mcpToolCall":
				kind, title = "tool", "调用工具"
			case "webSearch":
				kind, title = "search", "搜索资料"
			case "agentMessage":
				kind, title = "reply", "生成回复"
				// 首段增量到达前标明进展，避免先按最终正文显示。
				if it.Phase == "commentary" {
					kind, title = "commentary", "进展"
				}
			case "reasoning":
				kind, title = "stage", "模型推理处理"
			}
			if kind != "" {
				key := it.ID
				if key == "" {
					key = it.Type
				}
				pending, ok := pendingItems[key]
				a := pending.activity
				if !ok || a.Kind != kind || f.Method == "item/started" {
					activityID := it.ID
					if activityID == "" || len(activityID) > 128 {
						activityID = id()
					}
					a = beginActivity(activityID, kind, title)
				}
				switch kind {
				case "image":
					// 完成帧可能省略路径，保留开始时收到的图片位置。
					if it.Path != "" {
						a.Detail = activityText(it.Path, 2048)
					}
				case "commentary":
					if f.Method == "item/completed" {
						partial.Reset()
						a.Detail = activityText(it.Text, 2048)
					}
				case "command":
					if it.Command != "" {
						a.Title = activityText("执行命令 · "+it.Command, 256)
					}
					if it.AggregatedOutput != "" {
						a.Detail = commandTail(it.AggregatedOutput)
					}
					if it.ExitCode != nil {
						a.Detail = activityText(fmt.Sprintf("退出码 %d\n%s", *it.ExitCode, a.Detail), 2048)
					}
				case "edit":
					if f.Method == "item/started" && q.Write && it.ID != "" && len(pendingEdits) < maxChatPreviewBytes/maxEditPreviewBytes {
						pendingEdits[it.ID] = &fileApproval{Files: codexActivityFiles(dir, it.Changes), Total: len(it.Changes)}
					}
					if f.Method == "item/completed" && it.Status == "completed" {
						a.Files = codexActivityFiles(dir, it.Changes)
						if len(a.Files) == maxEditFiles && len(it.Changes) > maxEditFiles {
							a.Detail = fmt.Sprintf("仅列出前 %d 个文件", maxEditFiles)
						}
					}
				case "tool":
					if it.Tool != "" {
						a.Detail = activityText(it.Server+" · "+it.Tool, 2048)
					}
				case "search":
					if it.Query != "" {
						a.Detail = activityText(it.Query, 2048)
					}
				}
				if f.Method == "item/started" {
					if len(pendingItems) < 60 {
						item := pendingItem{activity: a}
						if kind == "command" && it.ID != "" && len(it.Command)+len(it.Cwd) <= 16384 {
							item.command, item.cwd = it.Command, it.Cwd
						}
						pendingItems[key] = item
					}
				} else {
					delete(pendingItems, key)
					delete(tails, key)
					delete(discardLine, key)
					a = *a.finish(nil)
					if it.DurationMs != nil {
						a.Millis = max(0, *it.DurationMs)
					}
					if it.Status == "failed" || it.Status == "declined" || it.Status == "cancelled" || it.ExitCode != nil && *it.ExitCode != 0 {
						a.Status = "failed"
					}
				}
				event := agentEvent{ID: q.ID, Agent: "Codex", Activity: title, ActivityItem: &a}
				if kind == "command" && f.Method == "item/completed" && (q.Helper == "" || q.verifyTests) {
					cmd, cwd := it.Command, it.Cwd
					// 部分 CLI 终帧只含退出码，使用同一操作的起始帧补齐展示信息。
					if cmd == "" {
						cmd = pending.command
					}
					if cwd == "" {
						cwd = pending.cwd
					}
					tests.verify(&event, dir, cwd, cmd, it.Status, a.Detail, it.ExitCode)
				}
				emit(event)
			}
			if f.Method == "item/started" {
				continue
			}
			if q.Write && q.report != nil && p.TurnID == response.Turn.ID && p.Item.Type == "fileChange" && p.Item.Status == "completed" {
				q.report(p.Item.Changes)
				if edits := sharedEdits(dir, p.Item.Changes); len(edits) > 0 {
					emit(agentEvent{ID: q.ID, Agent: "Codex", edited: edits})
				}
			}
			if p.Item.Type == "agentMessage" && p.Item.Phase != "commentary" {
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
				return "", fmt.Errorf("Codex：%s", activityText(p.Turn.Error.Message, 1024))
			}
			// 兼容只在终帧携带最终答案的服务端，不把进度说明当成结果。
			if p.Turn.Status == "completed" {
				c.lastTurn = p.Turn.ID
				for i := len(p.Turn.Items) - 1; i >= 0; i-- {
					item := p.Turn.Items[i]
					if item.Type != "agentMessage" || item.Phase == "commentary" || strings.TrimSpace(item.Text) == "" {
						continue
					}
					if item.Phase == "final_answer" || answer.Len() == 0 {
						if len(item.Text) > maxLogBytes {
							return "", fmt.Errorf("回复超出容量限制")
						}
						return item.Text, nil
					}
				}
			}
			if p.Turn.Status != "completed" || strings.TrimSpace(answer.String()) == "" {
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
			Turn             struct {
				ID, Status string
				Error      *struct {
					Message        string `json:"message"`
					CodexErrorInfo string `json:"codexErrorInfo"`
				}
			}
			Error *struct {
				Message        string `json:"message"`
				CodexErrorInfo string `json:"codexErrorInfo"`
			}
			WillRetry  bool
			TokenUsage *codexTokens
		}
		if json.Unmarshal(f.Params, &p) != nil || p.ThreadID != thread {
			continue
		}
		switch f.Method {
		case "turn/started":
			if turn == "" {
				turn = p.Turn.ID
			}
		case "error":
			if !p.WillRetry && p.Error != nil && turn != "" && p.TurnID == turn {
				return "", fmt.Errorf("Codex 压缩失败：%s", agentDiagnosis("", p.Error.Message+" "+p.Error.CodexErrorInfo))
			}
		case "thread/tokenUsage/updated":
			if p.TokenUsage != nil && turn != "" && p.TurnID == turn {
				emit(agentEvent{ID: id, Agent: "Codex", Meter: p.TokenUsage})
			}
		case "turn/completed":
			if turn == "" || p.Turn.ID != turn {
				continue
			}
			if p.Turn.Status != "completed" || p.Turn.Error != nil {
				return "", fmt.Errorf("Codex 压缩未完成")
			}
			done = true
		}
	}
	return "Codex 已压缩原生上下文，本地聊天记录保留。", nil
}

const (
	maxImageBytes        = 10 << 20
	maxMessageImageBytes = 80 << 20
	// 历史和队列按 Data URL 长度统计，预留 Base64 填充和格式前缀。
	maxEncodedImages = maxMessageImageBytes*4/3 + maxAttachments*32
)

// checkAttachment 仅接受有界的本地图片数据，禁止外部地址和本机路径。
func checkAttachment(url string) error {
	head, data, ok := strings.Cut(url, ",")
	if !ok || (head != "data:image/png;base64" && head != "data:image/jpeg;base64") {
		return fmt.Errorf("图片须转换为 PNG 或 JPEG")
	}
	if len(data) > base64.StdEncoding.EncodedLen(maxImageBytes) {
		return fmt.Errorf("单张图片不能超过 10 MiB")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return fmt.Errorf("图片编码无效")
	}
	if len(raw) > maxImageBytes {
		return fmt.Errorf("单张图片不能超过 10 MiB")
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || head != "data:image/"+kind+";base64" || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 {
		return fmt.Errorf("图片格式或尺寸无效")
	}
	return nil
}

// checkModelOptions 仅使用当前 CLI 报告的能力；自定义目录外模型放行合法基础推理强度，仍拦截未声明的 Fast 档位。
func checkModelOptions(q agentRequest, models []codexModel) error {
	if q.FastTier == "" && len(q.images()) == 0 && q.Effort == "" {
		return nil
	}
	for _, m := range models {
		if m.Model != q.Model {
			continue
		}
		if len(q.images()) > 0 && !slices.Contains(m.InputModalities, "image") {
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
	if !validCodexModel(q.Model) {
		return fmt.Errorf("请刷新并选择支持该选项的 Codex 模型")
	}
	if q.FastTier != "" {
		return fmt.Errorf("此模型未声明 Fast 支持")
	}
	if q.Effort != "" && !validCodexEffort(q.Effort) {
		return fmt.Errorf("请重新选择思考等级")
	}
	return nil
}

// commandTail 对命令输出脱敏，仅保留末尾完整字符。
func commandTail(raw string) string {
	s := redactExcerpt(raw)
	if len(s) > 1500 {
		s = s[len(s)-1500:]
		for len(s) > 0 && s[0]&0xc0 == 0x80 {
			s = s[1:]
		}
	}
	return s
}
