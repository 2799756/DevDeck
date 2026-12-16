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
	Rotate                          bool
	KeyCount                        int
}
type relayAccount struct {
	relayInfo
	Key       string
	ExtraKeys []string `json:",omitempty"`
	nextKey   int
}

// validate 拒绝在非本机明文连接、URL 凭据及重定向中传递密钥。
func (a relayAccount) validate() error {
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
	if a.Name == "" || len(a.Name) > 96 || a.Model == "" || len(a.Model) > 200 || strings.ContainsAny(a.Model+a.Name, "\r\n") || a.Key == "" || len(a.Key) > 4096 || strings.ContainsAny(a.Key, " \r\n\t") || a.Protocol != "chat" && a.Protocol != "responses" {
		return fmt.Errorf("请检查账号名称、协议、模型和 API Key")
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
			q.relay = a
			q.Model = a.Model
			q.timeout = 5
			return nil
		}
	}
	return fmt.Errorf("API 账号已移除，请新建会话")
}

// call 请求指定账号的兼容端点，错误响应正文不进入日志或会话。
func (a relayAccount) call(ctx context.Context, path string, payload any, out any) error {
	if err := a.validate(); err != nil {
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
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("API 连接失败，请检查地址和证书")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("API 请求失败（HTTP %d）", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20+1))
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("API 返回格式异常或内容过长")
	}
	return nil
}

// turn 支持 Chat Completions 和 Responses 的非流式文本与用量。
func (a relayAccount) turn(ctx context.Context, prompt string, stat *callStat) (string, error) {
	payload := rpcFields{"model": a.Model, "stream": false}
	path := "/chat/completions"
	if a.Protocol == "responses" {
		path = "/responses"
		payload["input"] = prompt
		payload["store"] = false
	} else {
		payload["messages"] = []rpcFields{{"role": "user", "content": prompt}}
	}
	var r struct {
		Choices []struct {
			Message struct{ Content string }
			Finish  string `json:"finish_reason"`
		}
		Output []struct{ Content []struct{ Type, Text string } }
		Status string
		Usage  struct {
			Input      int64 `json:"input_tokens"`
			Output     int64 `json:"output_tokens"`
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
			Total      int64 `json:"total_tokens"`
		}
	}
	if err := a.call(ctx, path, payload, &r); err != nil {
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
	if u.Total > 0 {
		stat.Tokens = &tokenCount{Input: max(u.Input, u.Prompt), Output: max(u.Output, u.Completion), Total: u.Total}
	}
	return strings.ReplaceAll(answer, a.Key, "[已隐藏]"), nil
}
