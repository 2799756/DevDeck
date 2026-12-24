package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// relayInfo 是可发给界面的连接摘要，密钥只进入加密文件和授权请求头。
type relayInfo struct {
	ID, Name, Base, Model, Protocol string
	FallbackID                      string `json:",omitempty"`
	Effort                          string `json:",omitempty"`
	Rotate                          bool
	KeyCount                        int
}
type relayAccount struct {
	grant func(context.Context, json.RawMessage) (string, error)
	relayInfo
	Key       string
	ExtraKeys []string `json:",omitempty"`
	nextKey   int
	backup    *relayAccount
	idle      *agentIdle
}

type relayUnavailable struct{ reason string }

// Error 只返回可公开的故障原因。
func (e relayUnavailable) Error() string { return e.reason }

// probeAccount 允许保存前测试，已有密钥严格绑定原始接口。
func (s *chatStore) probeAccount(a relayAccount) (relayAccount, error) {
	a.Base = strings.TrimRight(strings.TrimSpace(a.Base), "/")
	a.Key = strings.TrimSpace(a.Key)
	if a.ID != "" {
		i := slices.IndexFunc(s.relays, func(x relayAccount) bool { return x.ID == a.ID })
		if i < 0 {
			return a, fmt.Errorf("账号不存在")
		}
		saved := s.relays[i]
		if a.Base == "" {
			a = saved
		} else if a.Base != saved.Base || a.Protocol != saved.Protocol {
			return a, fmt.Errorf("接口已变化，请新建账号")
		} else if a.Key == "" {
			a.Key = saved.Key
		}
	}
	if a.Name == "" {
		a.Name = "连接测试"
	}
	a.ExtraKeys = nil
	a.Rotate = false
	return a, a.validateEndpoint()
}

// probe 将目录读取与会产生用量的实际模型测试分开，不回传响应原文。
func (a relayAccount) probe(parent context.Context, action string) ([]string, string) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	start := time.Now()
	if action == "testRelay" {
		if strings.TrimSpace(a.Model) == "" {
			return nil, "请先选择模型"
		}
		if _, err := a.turn(ctx, "Reply only with OK.", &callStat{}); err != nil {
			return nil, err.Error()
		}
		return nil, fmt.Sprintf("%s · 调用成功 · %d ms", a.Model, time.Since(start).Milliseconds())
	}
	var res struct{ Data []struct{ ID string } }
	if err := a.call(ctx, "/models", nil, &res); err != nil {
		return nil, err.Error() + "，可手动填写模型 ID"
	}
	var models []string
	for _, item := range res.Data {
		id := strings.TrimSpace(item.ID)
		if id != "" && len(id) <= 200 && !strings.ContainsAny(id, "\r\n\x00") && !strings.Contains(id, a.Key) {
			models = append(models, id)
		}
	}
	slices.Sort(models)
	models = slices.Compact(models)
	msg := fmt.Sprintf("%d 个模型 · %d ms", len(models), time.Since(start).Milliseconds())
	if len(models) == 0 {
		msg = "没有可用的模型列表，可手动填写模型 ID"
	}
	if action == "probeRelay" {
		if len(models) > 0 && !slices.Contains(models, a.Model) {
			msg += " · 未找到所填模型"
		}
		return nil, a.Name + " · " + msg
	}
	return models, msg
}

// validate 拒绝在非本机明文连接、URL 凭据及重定向中传递密钥。
func (a relayAccount) validate() error {
	if strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.Model) == "" {
		return fmt.Errorf("请填写账号名称和模型")
	}
	return a.validateEndpoint()
}

// validateEndpoint 获取目录前仅要求合法的接口和凭据，模型可稍后选择。
func (a relayAccount) validateEndpoint() error {
	if len(a.ExtraKeys) > 15 || a.Rotate && len(a.ExtraKeys) == 0 {
		return fmt.Errorf("轮询需配置 2 至 16 个密钥")
	}
	seen := map[string]bool{a.Key: true}
	for _, key := range a.ExtraKeys {
		if key == "" || len(key) > 4096 || strings.ContainsAny(key, " \r\n\t") || seen[key] {
			return fmt.Errorf("请检查额外密钥是否重复、为空或格式无效")
		}
		seen[key] = true
	}
	u, e := url.Parse(a.Base)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(a.Base, "#\\ \r\n") || len(a.Base) > 1024 || u.Scheme != "https" && !(u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost")) {
		return fmt.Errorf("请使用 HTTPS 接口根地址，不含凭据、查询或片段。本机可用 HTTP")
	}
	if len(a.Name) > 96 || len(a.Model) > 200 || strings.ContainsAny(a.Model+a.Name, "\r\n\x00") || a.Key == "" || len(a.Key) > 4096 || strings.ContainsAny(a.Key, " \r\n\t") || !slices.Contains([]string{"chat", "responses", "messages"}, a.Protocol) {
		return fmt.Errorf("请检查账号名称、协议、模型和 API Key")
	}
	if a.Effort != "" && (a.Protocol == "messages" || !slices.Contains([]string{"minimal", "low", "medium", "high", "xhigh"}, a.Effort)) {
		return fmt.Errorf("当前协议不支持所选推理强度")
	}
	return nil
}

// relayFile 按本机用户隔离 API 账号。
func (s *chatStore) relayFile() string {
	return filepath.Join(filepath.Dir(s.file), "api-accounts.dpapi")
}

// loadRelays 加载失败时保留文件并禁止覆盖。
func (s *chatStore) loadRelays() error {
	raw, err := os.ReadFile(s.relayFile())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := projectCipher(raw, false)
	if err != nil {
		return err
	}
	var list []relayAccount
	if json.Unmarshal(data, &list) != nil {
		return fmt.Errorf("账号数据损坏")
	}
	for _, a := range list {
		if a.ID == "" || a.validate() != nil {
			return fmt.Errorf("账号配置无效")
		}
	}
	s.relays = list
	return nil
}

// relayList 复制公开字段，避免快照保留密钥。
func (s *chatStore) relayList() []relayInfo {
	out := []relayInfo{}
	for _, a := range s.relays {
		info := a.relayInfo
		info.KeyCount = 1 + len(a.ExtraKeys)
		out = append(out, info)
	}
	return out
}

// changeRelay 原子保存账号，既有连接的地址不可更改，避免密钥或历史被转发。
func (s *chatStore) changeRelay(action string, a relayAccount) error {
	list := slices.Clone(s.relays)
	i := slices.IndexFunc(list, func(x relayAccount) bool { return x.ID == a.ID })
	if a.ID != "" && i < 0 {
		return fmt.Errorf("账号不存在")
	}
	if action == "deleteRelay" {
		if i < 0 {
			return fmt.Errorf("请先选择账号")
		}
		for _, c := range s.items {
			if c.RelayID == a.ID && (c.interrupted() || s.jobs[c.ID] != nil) {
				return fmt.Errorf("请先停止该账号的任务")
			}
		}
		for _, other := range list {
			if other.FallbackID == a.ID {
				return fmt.Errorf("请先移除 %s 的备用账号设置", other.Name)
			}
		}
		list = slices.Delete(list, i, i+1)
	} else {
		a.Name = strings.TrimSpace(a.Name)
		a.Model = strings.TrimSpace(a.Model)
		a.Base = strings.TrimRight(strings.TrimSpace(a.Base), "/")
		a.Key = strings.TrimSpace(a.Key)
		if i >= 0 {
			if a.Base != list[i].Base || a.Protocol != list[i].Protocol {
				return fmt.Errorf("更换地址或协议请添加新账号")
			}
			if a.ExtraKeys == nil {
				a.ExtraKeys = list[i].ExtraKeys
			}
			if a.Key == "" {
				a.Key = list[i].Key
			}
		} else {
			if len(list) >= 64 {
				return fmt.Errorf("最多保存 64 个 API 账号")
			}
			a.ID = id()
		}
		if a.FallbackID != "" && (a.ID == a.FallbackID || !slices.ContainsFunc(list, func(b relayAccount) bool { return b.ID == a.FallbackID })) {
			return fmt.Errorf("备用账号无效")
		}
		if err := a.validate(); err != nil {
			return err
		}
		for j, x := range list {
			if j != i && strings.EqualFold(x.Name, a.Name) {
				return fmt.Errorf("账号名称已使用")
			}
		}
		if i < 0 {
			list = append(list, a)
		} else {
			list[i] = a
		}
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	raw, err := projectCipher(data, true)
	if err != nil {
		return err
	}
	if err = atomicWrite(s.relayFile(), raw); err != nil {
		return err
	}
	s.relays = list
	return nil
}

// bindRelay 仅允许独立文本聊天，禁止从其他账号、项目配置或线程引入上下文。
func (s *chatStore) bindRelay(q *agentRequest, c *chatSession) error {
	if q.Lead != "API" {
		if q.RelayID != "" {
			return fmt.Errorf("账号类型不匹配")
		}
		return nil
	}
	if c != nil {
		if c.Lead != "API" || c.RelayID == "" || q.RelayID != "" && q.RelayID != c.RelayID {
			return fmt.Errorf("更换账号请新建会话")
		}
		q.RelayID = c.RelayID
	}
	for i, a := range s.relays {
		if a.ID == q.RelayID {
			// 同一账号按发送顺序选密钥，任务副本不携带其余密钥。
			if a.Rotate && len(a.ExtraKeys) > 0 {
				if a.nextKey > 0 {
					a.Key = a.ExtraKeys[a.nextKey-1]
				}
				s.relays[i].nextKey = (a.nextKey + 1) % (len(a.ExtraKeys) + 1)
			}
			a.ExtraKeys = nil
			a.Rotate = false
			for _, b := range s.relays {
				if a.FallbackID != "" && b.ID == a.FallbackID && b.ID != a.ID {
					b.ExtraKeys = nil
					b.Rotate = false
					a.backup = &b
					break
				}
			}
			q.relay = a
			q.Model = a.Model
			q.timeout = defaultIdleMinutes
			return nil
		}
	}
	return fmt.Errorf("API 账号已移除，请新建会话")
}

// call 请求指定账号的兼容端点，错误响应正文不进入日志或会话。
func (a relayAccount) call(ctx context.Context, path string, payload any, out any) error {
	if err := a.validateEndpoint(); err != nil {
		return err
	}
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		method = http.MethodPost
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.Base+path, body)
	if err != nil {
		return fmt.Errorf("接口地址无效")
	}
	if a.Protocol == "messages" {
		req.Header.Set("x-api-key", a.Key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+a.Key)
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if a.idle != nil {
		client.Timeout = 0
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return relayUnavailable{"API 连接失败，请检查地址和证书"}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return fmt.Errorf("密钥无效或已过期（HTTP 401）")
		case http.StatusForbidden:
			return fmt.Errorf("没有访问权限，请检查账号和模型授权（HTTP 403）")
		case http.StatusNotFound:
			return fmt.Errorf("找不到接口或模型，请检查地址、协议和模型 ID（HTTP 404）")
		case http.StatusTooManyRequests:
			return relayUnavailable{"请求受限，请检查额度或稍后再试（HTTP 429）"}
		}
		if resp.StatusCode >= 500 {
			return relayUnavailable{fmt.Sprintf("服务暂不可用（HTTP %d）", resp.StatusCode)}
		}
		return fmt.Errorf("API 请求失败（HTTP %d）", resp.StatusCode)
	}
	bodyReader := io.LimitReader(resp.Body, 2<<20+1)
	if a.idle != nil {
		a.idle.activity("", false)
		bodyReader = io.TeeReader(bodyReader, a.idle)
	}
	raw, err := io.ReadAll(bodyReader)
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("API 返回格式异常或内容过长")
	}
	return nil
}

// turn 使用所选协议请求文本，备用账号始终使用自己的密钥和模型。
func (a relayAccount) turn(ctx context.Context, prompt string, stat *callStat) (string, error) {
	if err := a.validate(); err != nil {
		return "", err
	}
	payload := rpcFields{"model": a.Model, "stream": false}
	path := "/chat/completions"
	if a.Protocol == "responses" {
		path = "/responses"
		payload["input"] = prompt
		payload["store"] = false
		if a.Effort != "" {
			payload["reasoning"] = rpcFields{"effort": a.Effort}
		}
	} else {
		payload["messages"] = []rpcFields{{"role": "user", "content": prompt}}
		if a.Protocol == "messages" {
			path = "/messages"
			payload["max_tokens"] = 4096
		} else if a.Effort != "" {
			payload["reasoning_effort"] = a.Effort
		}
	}
	// 只给面向用户的回答传递独立指令，连通性探测保持原样。
	if stat.Stage == "回答" || stat.Stage == "汇总" {
		switch a.Protocol {
		case "responses":
			payload["instructions"] = replyGuidance
		case "messages":
			payload["system"] = replyGuidance
		default:
			payload["messages"] = []rpcFields{{"role": "system", "content": replyGuidance}, {"role": "user", "content": prompt}}
		}
	}
	var r struct {
		Choices []struct {
			Message struct{ Content string }
			Finish  string `json:"finish_reason"`
		}
		Output     []struct{ Content []struct{ Type, Text string } }
		Content    []struct{ Type, Text string }
		StopReason string `json:"stop_reason"`
		Status     string
		Usage      struct {
			Input      int64 `json:"input_tokens"`
			Output     int64 `json:"output_tokens"`
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
			Total      int64 `json:"total_tokens"`
		}
	}
	prior, callErr := a.callWithSecret(ctx, path, payload, &r)
	if err := callErr; err != nil {
		if _, retry := err.(relayUnavailable); retry && a.backup != nil && ctx.Err() == nil {
			stat.Model = a.backup.Model
			backup := *a.backup
			backup.idle = a.idle
			answer, fail := backup.turn(ctx, prompt, stat)
			if fail != nil {
				return "", fmt.Errorf("备用账号 %s：%w", a.backup.Name, fail)
			}
			// 本机账号名仅用于回复标记，不混入下轮发送的对话正文。
			stat.fallback = a.backup.Name + " · " + a.backup.Model
			return answer, nil
		}
		return "", err
	}
	var answer string
	if a.Protocol == "responses" {
		if r.Status != "" && r.Status != "completed" {
			return "", fmt.Errorf("API 未完成本轮回答")
		}
		for _, item := range r.Output {
			for _, part := range item.Content {
				if part.Type == "output_text" {
					answer += part.Text
				}
			}
		}
	} else if a.Protocol == "messages" {
		if r.StopReason != "" && r.StopReason != "end_turn" && r.StopReason != "stop_sequence" {
			return "", fmt.Errorf("API 回答被截断或需要工具")
		}
		for _, part := range r.Content {
			if part.Type == "text" {
				answer += part.Text
			}
		}
	} else if len(r.Choices) > 0 {
		if f := r.Choices[0].Finish; f != "" && f != "stop" {
			return "", fmt.Errorf("API 回答被截断或需要工具")
		}
		answer = r.Choices[0].Message.Content
	}
	if strings.TrimSpace(answer) == "" || len(answer) > maxLogBytes {
		return "", fmt.Errorf("API 未返回有效文本，请核对模型和协议")
	}
	u := r.Usage
	if u.Total == 0 {
		u.Total = max(u.Input, u.Prompt) + max(u.Output, u.Completion)
	}
	if u.Total > 0 {
		stat.Tokens = &tokenCount{Input: max(u.Input, u.Prompt), Output: max(u.Output, u.Completion), Total: u.Total}
	}
	if prior.Total > 0 {
		if stat.Tokens == nil {
			stat.Tokens = &tokenCount{}
		}
		stat.Tokens.Input += prior.Input
		stat.Tokens.Output += prior.Output
		stat.Tokens.Total += prior.Total
	}
	return strings.ReplaceAll(answer, a.Key, "[已隐藏]"), nil
}
