package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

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
	recovered                bool
	missingThread            bool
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
	if r.IsError && claudeMissingSession(r.Result) {
		stat.missingThread = true
		return "", fmt.Errorf("Claude Code 原会话不存在，下次发送将使用本地历史")
	}
	if r.IsError || strings.TrimSpace(r.Result) == "" {
		return "", fmt.Errorf("Claude Code 未完成请求，请检查授权与模型")
	}
	stat.nativeID = r.SessionID
	return r.Result, nil
}

var nativeUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

// sessionArgs 构造每次调用的进程参数，Antigravity 的会话和模型通过 ACP 设置。
func sessionArgs(name string, q agentRequest) ([]string, error) {
	args := agentArgs(name)
	if name == "Antigravity" {
		if q.Helper == "" && q.Thread != "" && !acpSessionID.MatchString(q.Thread) {
			return nil, fmt.Errorf("Antigravity 原会话编号无效")
		}
		if q.Write && q.Lead == name && !q.Plan && q.Permission == "full" {
			return []string{"agy.exe", "acp", "--dangerously-skip-permissions"}, nil
		}
		return args, nil
	}
	if name != "Claude Code" {
		return args, nil
	}
	// 仅为明确授权的主 Agent 开放写入，计划保留只读工具限制。
	if q.Plan {
		for i, flag := range args {
			if flag == "--permission-mode" {
				args[i+1] = "plan"
				break
			}
		}
	} else if q.Write && name == q.Lead && (q.Permission == "auto" || q.Permission == "full") {
		mode := "auto"
		if q.Permission == "full" {
			mode = "bypassPermissions"
		}
		args = []string{"claude.exe", "-p", "--output-format", "json", "--permission-mode", mode}
	}
	if q.ClaudeEffort != "" {
		args = append(args, "--effort", q.ClaudeEffort)
	}
	if q.Helper != "" {
		return append(args, "--no-session-persistence"), nil
	}
	if q.Thread == "" {
		return args, nil
	}
	if !nativeUUID.MatchString(q.Thread) {
		return nil, fmt.Errorf("原生会话编号无效，请新建会话")
	}
	return append(args, "--resume", q.Thread), nil
}

var (
	sensitiveLog     = regexp.MustCompile(`(?i)(authorization|cookie|password|passwd|secret|api[_-]?key|token|bearer\s|sk-[a-z0-9]|gh[pousr]_|github_pat_|://[^/\s]+@|private key)`)
	redactURLCreds   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@`)
	redactCookieHdr  = regexp.MustCompile(`(?i)(\b(?:set-)?cookie\s*:\s*).+$`)
	redactAuthHdr    = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\s*[:=]\s*)(?:(bearer|basic|token|digest)\s+)?("[^"\r\n]*"|'[^'\r\n]*'|[^\s,;'"` + "`" + `}\]\r\n][^,;'"` + "`" + `}\]\r\n]*)`)
	redactBearerTok  = regexp.MustCompile(`(?i)(\bbearer\s+)([^\s,;'"` + "`" + `]+)`)
	redactSecretPref = regexp.MustCompile(`\b(?:sk-[a-zA-Z0-9_-]{8,}|gh[pousr]_[a-zA-Z0-9_]{8,}|github_pat_[a-zA-Z0-9_]{8,}|AKIA[0-9A-Z]{16}|eyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{6,})\b`)
	redactKVSecret   = regexp.MustCompile(`(?i)(["']?[a-z0-9_.-]*(?:(?:proxy-)?authorization|password|passwd|pwd|secret|api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|x-api-key|x-auth-token|token|cookie|credential)[a-z0-9_.-]*["']?\s*[:=]\s*)("[^"\r\n]*"|'[^'\r\n]*'|(?:(?:bearer|basic|token|digest)\s+)?\[已脱敏\]|(?:[^\s,&;}\]]|\[已脱敏\])+)`)
	redactCLIFlag    = regexp.MustCompile(`(?i)(--?(?:password|passwd|secret|api[_-]?key|token)\s+)("[^"\r\n]*"|'[^'\r\n]*'|[^\s]+)`)
)

// redactMatchedValue 保留引号样式，仅将凭据值替换为脱敏标记。
func redactMatchedValue(prefix, val string) string {
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return prefix + val[:1] + "[已脱敏]" + val[len(val)-1:]
	}
	return prefix + "[已脱敏]"
}

// redactExcerpt 局部遮盖日志中的常见凭据值，保留报错上下文，拒绝把多行私钥带入草稿。
func redactExcerpt(raw string) string {
	if strings.Contains(strings.ToUpper(raw), "PRIVATE KEY") {
		return "（选区含私钥标记，已隐藏全部内容）"
	}
	// URL、请求头和键值规则都要求冒号或等号，其余三类仍按原规则检查。
	if !strings.ContainsAny(raw, ":=\r\n") && !redactBearerTok.MatchString(raw) && !redactSecretPref.MatchString(raw) && !redactCLIFlag.MatchString(raw) {
		return strings.TrimSpace(raw)
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		line = redactURLCreds.ReplaceAllString(line, "${1}[已脱敏]@")
		line = redactCookieHdr.ReplaceAllString(line, "${1}[已脱敏]")
		line = redactAuthHdr.ReplaceAllStringFunc(line, func(m string) string {
			sub := redactAuthHdr.FindStringSubmatch(m)
			if len(sub) < 4 {
				return m
			}
			prefix := sub[1]
			if sub[2] != "" {
				prefix += sub[2] + " "
			}
			return redactMatchedValue(prefix, strings.TrimSpace(sub[3]))
		})
		line = redactBearerTok.ReplaceAllString(line, "${1}[已脱敏]")
		line = redactSecretPref.ReplaceAllString(line, "[已脱敏]")
		line = redactKVSecret.ReplaceAllStringFunc(line, func(m string) string {
			sub := redactKVSecret.FindStringSubmatch(m)
			if len(sub) < 3 {
				return m
			}
			val := sub[2]
			if val == "[已脱敏]" || strings.EqualFold(val, "bearer [已脱敏]") || strings.EqualFold(val, "basic [已脱敏]") || strings.EqualFold(val, "token [已脱敏]") || strings.EqualFold(val, "digest [已脱敏]") {
				return m
			}
			return redactMatchedValue(sub[1], val)
		})
		line = redactCLIFlag.ReplaceAllStringFunc(line, func(m string) string {
			sub := redactCLIFlag.FindStringSubmatch(m)
			if len(sub) < 3 {
				return m
			}
			return redactMatchedValue(sub[1], sub[2])
		})
		lines[i] = line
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

// claudeMissingSession 只识别 CLI 明确报告会话不存在的错误，不将登录失败视为历史失效。
func claudeMissingSession(message string) bool {
	msg := strings.ToLower(message)
	return strings.Contains(msg, "no conversation found with session id") || strings.Contains(msg, "no session found with session id")
}
