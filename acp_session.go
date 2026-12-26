package main

import (
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"strings"
)

var errAgySessionMissing = fmt.Errorf("Antigravity 原会话不存在，请检查登录账号或切换到本地历史")
var errAgyResumeInternal = errors.New("Antigravity 未能恢复原会话")

// ACP 会话编号由服务端分配，允许非 UUID 的不透明编号，不接受路径或命令行选项。
var acpSessionID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,159}$`)

type acpChoice struct {
	Value, Name string
	Options     []acpChoice
}

type acpOption struct {
	ID, Category string
	CurrentValue any
	Options      []acpChoice
}

type acpSession struct {
	SessionID, Cwd string
	ConfigOptions  []acpOption
	Models         struct {
		AvailableModels []struct{ ModelID string }
	}
	Modes struct {
		CurrentModeID  string
		AvailableModes []struct{ ID string }
	}
}

// option 按配置标识查找，兼容服务端为标准类别分配独立标识的情况。
func (s *acpSession) option(key string) acpOption {
	for _, opt := range s.ConfigOptions {
		if opt.ID == key || opt.Category == key {
			return opt
		}
	}
	return acpOption{}
}

// values 展平 ACP 的分组选择列表，保留服务端值供后续回传。
func (o acpOption) values() []acpChoice {
	var values []acpChoice
	for _, v := range o.Options {
		if v.Value != "" {
			values = append(values, v)
		} else {
			values = append(values, v.Options...)
		}
	}
	return values
}

// current 只读取枚举配置，忽略无关的布尔配置。
func (o acpOption) current() string {
	v, _ := o.CurrentValue.(string)
	return v
}

// selection 将界面推理等级映射到当前模型实际公布的选项。
func (o acpOption) selection(key, want string) string {
	choices := o.values()
	for _, v := range choices {
		if v.Value == want {
			return v.Value
		}
	}
	if key == "thought_level" {
		for _, v := range choices {
			if strings.EqualFold(v.Name, want) || strings.EqualFold(v.Value, want) ||
				want == "xhigh" && (strings.EqualFold(v.Name, "extra") || strings.EqualFold(v.Value, "extra")) {
				return v.Value
			}
		}
	}
	return ""
}

// setOption 每次使用服务端返回的完整配置，切换模型后重新核对可选强度。
func (c *acpClient) setOption(s *acpSession, key, want string) error {
	opt := s.option(key)
	if want == "" || opt.current() == want {
		return nil
	}
	value := opt.selection(key, want)
	if opt.ID == "" || value == "" {
		return fmt.Errorf("Antigravity 当前模型不支持所选配置 %s，请刷新模型或使用默认值", key)
	}
	if value == opt.current() {
		return nil
	}
	params := rpcFields{"sessionId": s.SessionID, "configId": opt.ID, "value": value}
	var reply acpSession
	if err := c.request("session/set_config_option", params, &reply); err != nil {
		return err
	}
	if reply.option(key).current() != value {
		return fmt.Errorf("Antigravity 未采用所选模型配置 %s", key)
	}
	s.ConfigOptions = reply.ConfigOptions
	return nil
}

// agyMode 每轮显式限定会话模式，避免续聊时沿用上一轮的写入权限。
func agyMode(q agentRequest) string {
	switch {
	case q.Plan:
		return "plan"
	case q.Lead == "Antigravity" && q.Write && q.Permission == "auto":
		return "auto"
	case q.Lead == "Antigravity" && q.Write && q.Permission == "accept-edits":
		return "accept-edits"
	default:
		return "default"
	}
}

// setMode 即使恢复了原会话，也必须在发送提示前确认本轮执行模式。
func (c *acpClient) setMode(s *acpSession, mode string) error {
	if s.option("mode").ID != "" {
		if (mode == "auto" || mode == "accept-edits") && s.option("mode").selection("mode", mode) == "" {
			return fmt.Errorf("Antigravity 当前未提供 %s 权限模式，请检查 Windows 沙箱或选择审核模式", mode)
		}
		return c.setOption(s, "mode", mode)
	}
	if s.Modes.CurrentModeID == mode {
		return nil
	}
	for _, m := range s.Modes.AvailableModes {
		if m.ID == mode {
			return c.request("session/set_mode", rpcFields{"sessionId": s.SessionID, "modeId": mode}, nil)
		}
	}
	return fmt.Errorf("Antigravity ACP 未提供 %s 权限模式，请检查 CLI 版本及沙箱设置", mode)
}

// closeSession 只关闭服务端资源，不删除对话历史。
func (c *acpClient) closeSession(session string) error {
	if c.caps.SessionCapabilities.Close == nil {
		return nil
	}
	return c.request("session/close", rpcFields{"sessionId": session}, nil)
}

// openSession 仅在发送正文前收到明确的恢复错误时尝试一次新会话，校验通过后再交接。
func (c *acpClient) openSession(dir string, q agentRequest) (acpSession, error) {
	var s acpSession
	if !filepath.IsAbs(dir) {
		return s, fmt.Errorf("ACP 工作目录无效")
	}
	method := "session/new"
	mcpServers := []any{}
	if q.browserMCP != nil && q.browserMCP.URL != "" && c.caps.MCPCapabilities.HTTP {
		mcpServers = append(mcpServers, rpcFields{
			"type": "http",
			"name": "orvix_browser",
			"url":  q.browserMCP.URL,
			"headers": []rpcFields{
				{"name": "Authorization", "value": "Bearer " + q.browserMCP.Token},
			},
		})
	}
	params := rpcFields{"cwd": dir, "mcpServers": mcpServers}
	if q.Helper == "" && q.Thread != "" {
		if !acpSessionID.MatchString(q.Thread) {
			return s, fmt.Errorf("Antigravity 原会话编号无效")
		}
		switch {
		case c.caps.SessionCapabilities.Resume != nil:
			method = "session/resume"
		case c.caps.LoadSession:
			method = "session/load"
		default:
			return s, fmt.Errorf("当前 Antigravity ACP 不支持恢复原会话")
		}
		params["sessionId"] = q.Thread
		s.SessionID = q.Thread
	}
	recovering := false
	if err := c.request(method, params, &s); err != nil {
		if method == "session/new" || q.requireOriginal || q.Compact || q.onMissingThread == nil ||
			(err != errAgySessionMissing && !errors.Is(err, errAgyResumeInternal)) {
			return s, err
		}
		log.Printf("Antigravity 会话 %d 尝试自动交接：%v", q.ID, err)
		delete(params, "sessionId")
		s = acpSession{}
		method = "session/new"
		if createErr := c.request(method, params, &s); createErr != nil {
			return s, fmt.Errorf("%w；自动新建会话失败：%w", err, createErr)
		}
		if s.SessionID == q.Thread {
			return s, fmt.Errorf("Antigravity 自动新建会话返回了原会话编号")
		}
		recovering = true
	}
	if !acpSessionID.MatchString(s.SessionID) || method != "session/new" && s.SessionID != q.Thread {
		return s, fmt.Errorf("Antigravity ACP 原会话编号不匹配")
	}
	if s.Cwd != "" && writeRoot(s.Cwd) != writeRoot(dir) {
		return s, fmt.Errorf("Antigravity ACP 会话目录与项目不符")
	}
	s, err := c.configureSession(s, q)
	if err == nil && recovering {
		q.onMissingThread()
	}
	return s, err
}

// configureSession 首轮和续聊切换模型共用配置回执校验，失败时不发送正文。
func (c *acpClient) configureSession(s acpSession, q agentRequest) (acpSession, error) {
	// 旧版模型 id 自带推理等级，直接恢复和重启后继续队列也要兼容。
	if q.AgyModel != "" && s.option("model").selection("model", q.AgyModel) == "" {
		catalog, _ := s.catalog(false)
		q.AgyModel, q.AgyEffort = catalog.selection(q.AgyModel, q.AgyEffort)
	}
	if err := c.setOption(&s, "model", q.AgyModel); err != nil {
		return s, err
	}
	if err := c.setOption(&s, "thought_level", q.AgyEffort); err != nil {
		return s, err
	}
	if err := c.setMode(&s, agyMode(q)); err != nil {
		return s, err
	}
	if q.AgyModel != "" && s.option("model").current() != q.AgyModel {
		return s, fmt.Errorf("Antigravity 会话模型与选择不符")
	}
	return s, nil
}
