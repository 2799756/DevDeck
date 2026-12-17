package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
)

// 仅本次 CLI 进程生效，不改写用户权限配置，不请求跳过确认。
const agySettings = `{"agentMode":"","allowNonWorkspaceAccess":false,"toolPermission":"request-review","permissions":{"deny":["write_file(*)","command(*)","unsandboxed(*)","mcp(*)","read_url(*)","execute_url(*)"]}}`

var modelSlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/+-]{0,159}$`)

// validSlug 将命令行可选模型限制为普通模型标识。
func validSlug(s string) bool { return modelSlug.MatchString(s) }

// choice 按实际执行的 Agent 选择各自模型。
func (q agentRequest) choice(name string) string {
	switch name {
	case "Claude Code":
		return q.ClaudeModel
	case "Antigravity":
		return q.AgyModel
	}
	return q.Model
}

type tokenCount struct {
	Input    int64 `json:"inputTokens"`
	Output   int64 `json:"outputTokens"`
	Cache    int64 `json:"cachedInputTokens"`
	Thinking int64 `json:"reasoningOutputTokens"`
	Total    int64 `json:"totalTokens"`
}
type callStat struct {
	nativeID                 string
	fallback                 string
	resumed                  bool
	OriginProject            string `json:",omitempty"`
	Agent, Model, Stage      string
	At, Millis               int64
	Tokens                   *tokenCount
	USD                      *float64
	ContextSize, ContextUsed int64
	Failed                   bool
}
type codexTokens struct {
	Total, Last        *tokenCount
	ModelContextWindow int64
}

// difference 以累计值差额计算跨多次工具调用的轮次用量，计数回退时不猜测。
func (t tokenCount) difference(base tokenCount) *tokenCount {
	if min(t.Input, t.Output, t.Cache, t.Thinking, t.Total, base.Input, base.Output, base.Cache, base.Thinking, base.Total) < 0 {
		return nil
	}
	d := tokenCount{t.Input - base.Input, t.Output - base.Output, t.Cache - base.Cache, t.Thinking - base.Thinking, t.Total - base.Total}
	if d.Total <= 0 || min(d.Input, d.Output, d.Cache, d.Thinking) < 0 {
		return nil
	}
	return &d
}

type cliTokens struct {
	Input    int64 `json:"input_tokens"`
	Output   int64 `json:"output_tokens"`
	Cache    int64 `json:"cache_read_tokens"`
	Read     int64 `json:"cache_read_input_tokens"`
	Create   int64 `json:"cache_creation_input_tokens"`
	Thinking int64 `json:"thinking_tokens"`
	Total    int64 `json:"total_tokens"`
}

// counts Claude 的缓存读写单列，Google 的思考和缓存已包含在总量中。
func (c cliTokens) counts(claude bool) *tokenCount {
	if min(c.Input, c.Output, c.Read, c.Create, c.Cache, c.Thinking, c.Total) < 0 || max(c.Input, c.Output, c.Read, c.Create, c.Cache, c.Thinking, c.Total) > 1<<53 {
		return nil
	}
	if claude {
		c.Input += c.Read + c.Create
		c.Cache = c.Read
		c.Total = c.Input + c.Output
	}
	return tokenCount{c.Input, c.Output, c.Cache, c.Thinking, c.Total}.difference(tokenCount{})
}

// parseClaude 只取官方 JSON 结果和用量，不记录 CLI 的原始诊断。
func parseClaude(body string, stat *callStat) (string, error) {
	var r struct {
		SessionID  string `json:"session_id"`
		Result     string
		IsError    bool `json:"is_error"`
		Usage      cliTokens
		Cost       *float64 `json:"total_cost_usd"`
		ModelUsage map[string]json.RawMessage
	}
	if json.Unmarshal([]byte(body), &r) != nil {
		return "", fmt.Errorf("Claude Code 未返回有效 JSON，请检查版本")
	}
	stat.Tokens = r.Usage.counts(true)
	if r.Cost != nil && *r.Cost >= 0 {
		stat.USD = r.Cost
	}
	var names []string
	for k := range r.ModelUsage {
		if validSlug(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		stat.Model = strings.Join(names, ", ")
	}
	if r.IsError || strings.TrimSpace(r.Result) == "" {
		return "", fmt.Errorf("Claude Code 未完成请求，请检查授权与模型")
	}
	stat.nativeID = r.SessionID
	return r.Result, nil
}

// agyTurn 使用官方标准流协议，仅读取终态用量，避免重复累计中间步骤。
func agyTurn(r io.Reader, w io.WriteCloser, q agentRequest, prompt string, stat *callStat, emit func(agentEvent)) (answer string, turnErr error) {
	sent := make(chan error, 1)
	go func() {
		err := json.NewEncoder(w).Encode(map[string]any{"event": "user", "message": map[string]string{"content": prompt}})
		w.Close()
		sent <- err
	}()
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 65536), 4<<20)
	var step agentActivity
	var stepKind string
	// 连续同类增量合并，忽略所有非回复步骤的文本。
	finishStep := func(err error) {
		if stepKind != "" {
			emit(agentEvent{ID: q.ID, Agent: "Antigravity", ActivityItem: step.finish(err)})
			stepKind = ""
		}
	}
	defer func() { finishStep(turnErr) }()
	var conversation string
	size := 0
	var pending strings.Builder
	var last time.Time
	for scan.Scan() {
		var frame struct {
			Conversation string `json:"conversation_id"`
			Event        string
			Init         struct {
				Model      string
				Permission string `json:"permission_mode"`
			}
			Step struct {
				Text string `json:"text_delta"`
				Kind string `json:"step_type"`
			} `json:"step_update"`
			Result struct {
				Status, Response string
				Usage            cliTokens
			}
		}
		if json.Unmarshal(scan.Bytes(), &frame) != nil {
			return "", fmt.Errorf("Antigravity 消息格式异常")
		}
		if frame.Conversation != "" {
			if conversation != "" && conversation != frame.Conversation || q.Thread != "" && q.Thread != frame.Conversation {
				return "", fmt.Errorf("Antigravity 会话不匹配")
			}
			conversation = frame.Conversation
		}
		switch frame.Event {
		case "init":
			if frame.Init.Permission == "always-proceed" && !(q.Write && q.Permission == "full") {
				return "", fmt.Errorf("Antigravity 权限过宽，已停止")
			}
			if validSlug(frame.Init.Model) {
				stat.Model = frame.Init.Model
			}
			if q.Helper == "" && !q.Compact {
				emit(agentEvent{ID: q.ID, Agent: "Antigravity", Activity: "正在工作中"})
			}
		case "step_update":
			if frame.Step.Text != "" {
				q.idle.activity("", false)
			}
			if kind := frame.Step.Kind; kind != "" && kind != stepKind {
				finishStep(nil)
				if kind != "agent_response" {
					stepKind = kind
					title := kind
					if strings.Contains(strings.ToLower(kind), "reason") || strings.Contains(strings.ToLower(kind), "think") {
						title = "模型推理处理"
					}
					category := "tool"
					switch strings.ToLower(kind) {
					case "read", "read_file", "view_file":
						category = "read"
					case "search", "web_search", "grep_search":
						category = "search"
					case "run_command", "command":
						category = "command"
					default:
						if title == "模型推理处理" {
							category = "stage"
						}
					}
					step = beginActivity(id(), category, title)
					snapshot := step
					emit(agentEvent{ID: q.ID, Agent: "Antigravity", Activity: snapshot.Title, ActivityItem: &snapshot})
				}
			}
			if frame.Step.Kind != "agent_response" || frame.Step.Text == "" {
				continue
			}
			size += len(frame.Step.Text)
			if size > maxLogBytes {
				return "", fmt.Errorf("Antigravity 回复过长")
			}
			pending.WriteString(frame.Step.Text)
			if time.Since(last) >= 80*time.Millisecond {
				emit(agentEvent{ID: q.ID, Agent: "Antigravity", Delta: pending.String()})
				pending.Reset()
				last = time.Now()
			}
		case "result":
			stat.Tokens = frame.Result.Usage.counts(false)
			if frame.Result.Status != "SUCCESS" || strings.TrimSpace(frame.Result.Response) == "" || len(frame.Result.Response) > maxLogBytes {
				return "", fmt.Errorf("Antigravity 请求未完成，请检查官方 CLI 登录、模型及权限")
			}
			if err := <-sent; err != nil {
				return "", err
			}
			finishStep(nil)
			stat.nativeID = conversation
			return frame.Result.Response, nil
		}
	}
	return "", fmt.Errorf("Antigravity 未返回完整结果，请更新官方 agy CLI 并检查登录")
}

var nativeUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

// sessionArgs 只按后台保存的精确编号恢复独立会话，协作任务不继承线程。
func sessionArgs(name string, q agentRequest) ([]string, error) {
	args := agentArgs(name)
	// 仅为明确授权的主 Agent 开放写入，自动模式沿用厂商的风险判断。
	if q.Write && name == q.Lead && (q.Permission == "auto" || q.Permission == "full") {
		switch name {
		case "Claude Code":
			mode := "auto"
			if q.Permission == "full" {
				mode = "bypassPermissions"
			}
			args = []string{"claude.exe", "-p", "--output-format", "json", "--permission-mode", mode}
		case "Antigravity":
			args = []string{"agy.exe", "--input-format", "stream-json", "--output-format", "stream-json", "--disable-slash-commands"}
			if q.Permission == "full" {
				args = append(args, "--dangerously-skip-permissions")
			} else {
				args = append(args, "--mode", "auto", "--sandbox", "--settings", `{"allowNonWorkspaceAccess":false}`)
			}
		}
	}
	// 只读计划同时启用厂商原生模式，保留现有工具与沙箱限制。
	if q.Plan && (name == "Claude Code" || name == "Antigravity") {
		for i, flag := range args {
			if flag == "--permission-mode" || flag == "--mode" {
				args[i+1] = "plan"
				break
			}
		}
	}
	level := q.ClaudeEffort
	if name == "Antigravity" {
		level = q.AgyEffort
	}
	if name != "Codex" && level != "" {
		args = append(args, "--effort", level)
	}
	if q.Helper != "" {
		if name == "Claude Code" {
			args = append(args, "--no-session-persistence")
		}
		return args, nil
	}
	if q.Thread == "" || name == "Codex" {
		return args, nil
	}
	if !nativeUUID.MatchString(q.Thread) {
		return nil, fmt.Errorf("原生会话编号无效，请新建会话")
	}
	if name == "Claude Code" {
		return append(args, "--resume", q.Thread), nil
	}
	return append(args, "--conversation", q.Thread), nil
}

var sensitiveLog = regexp.MustCompile(`(?i)(authorization|cookie|password|passwd|secret|api[_-]?key|token|bearer\s|sk-[a-z0-9]|gh[pousr]_|github_pat_|://[^/\s]+@|private key)`)

// redactExcerpt 整行遮盖常见凭据，拒绝把多行私钥带入草稿。
func redactExcerpt(raw string) string {
	if strings.Contains(strings.ToUpper(raw), "PRIVATE KEY") {
		return "（选区含私钥标记，已隐藏全部内容）"
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		if sensitiveLog.MatchString(line) {
			lines[i] = "[已隐藏]"
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// dailyUsage 将当天累计与有界调用明细分开，未上报费用时保留未知状态。
type dailyUsage struct {
	Start        int64
	Calls, Known int
	Tokens       int64
	USD          float64
	HasUSD       bool
}

// add 只累加本地自然日内已结束的调用。
func (d *dailyUsage) add(v callStat) {
	if v.At < d.Start {
		return
	}
	d.Calls++
	if v.Tokens != nil {
		d.Known++
		d.Tokens += v.Tokens.Total
	}
	if v.USD != nil {
		d.HasUSD = true
		d.USD += *v.USD
	}
}

// dailyUsage 兼容旧版会话；跨日按本地午夜重置，不修改已发送的快照。
func (s *chatSession) dailyUsage() dailyUsage {
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).UnixMilli()
	if s.Today != nil && s.Today.Start == start {
		return *s.Today
	}
	d := dailyUsage{Start: start}
	for i := range s.Stats {
		d.add(s.Stats[i])
	}
	return d
}
