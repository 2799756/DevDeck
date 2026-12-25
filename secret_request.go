package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// secretRequest 仅把用途和目标推送到工作台，授权值通过私有通道返回。
type secretRequest struct {
	ID, Mode, Reason, URL, Method, Auth, Body string
	ctx                                       context.Context
	reply                                     chan secretGrant
}
type secretGrant struct {
	value    string
	response bool
}
type secretScope struct {
	history     *handoffHistory
	historyOnly bool
	api         bool
	readOnly    bool
	ctx         context.Context
	ask         func(*secretRequest)
	mask        *secretMask
}
type secretScopeKey struct{}

const secretGuidance = " 需要凭据时用 request_secret，禁止索取、回显、复制或保存明文。"

var secretScopes sync.Map

// 进程内独立随机值不传给 CLI，普通浏览器令牌不能推导其他会话的授权令牌。
var secretScopeSeed = rand.Text()

// secretMask 仅在授权文件后遮盖本轮已知的明文回显。
type secretMask struct {
	mu     sync.RWMutex
	values []string
}

// add 在交付文件路径之前登记需要隐藏的值。
func (m *secretMask) add(value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values = append(m.values, value)
}

// clean 同时处理同一轮内授权的多个值。
func (m *secretMask) clean(s string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, v := range m.values {
		s = strings.ReplaceAll(s, v, "[密钥已隐藏]")
	}
	return s
}

// active 判断本轮是否应等待完整回复后再脱敏。
func (m *secretMask) active() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.values) > 0
}

// bindSecretScope 复用同一会话的 CLI 连接，令牌仅在实际执行期间有效。
func bindSecretScope(cfg *browserMCPConfig, id int, scope *secretScope) func() {
	cfg.SecretOnly = scope.readOnly
	token := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/secret/%d/%t/%t", secretScopeSeed+cfg.Token, id, scope.readOnly, scope.historyOnly))))
	cfg.Token = token
	secretScopes.Store(token, scope)
	return func() { secretScopes.CompareAndDelete(token, scope) }
}

// secretTool 仅对绑定了主会话的 MCP 连接公布授权工具。
func secretTool() mcpToolDef {
	field := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	return mcpToolDef{Name: "request_secret", Description: "需要 API Key 或密码时请求用户授权，禁止在聊天中索要明文。首选 https 代调，只有确需本地命令读取时才用 file。每次单独授权，拒绝后停止。", InputSchema: map[string]any{
		"type": "object", "required": []string{"mode", "reason"}, "additionalProperties": false,
		"properties": map[string]any{
			"mode":   map[string]any{"type": "string", "enum": []string{"https", "file"}},
			"reason": field("说明用途、服务和操作，禁止包含密钥"),
			"url":    field("https 模式的完整公网 HTTPS URL，不包含凭据"),
			"method": field("GET、HEAD、POST、PUT、PATCH、DELETE，默认 GET"),
			"body":   field("请求的 JSON 文本"),
			"auth":   field("bearer（默认）、x-api-key、api-key、x-goog-api-key、private-token、token 或 query:key 等查询参数名"),
		}}}
}

// request 绑定工具连接与任务生命周期，拒绝、超时或停止后不再执行。
func (s *secretScope) request(parent context.Context, raw json.RawMessage) (string, error) {
	var r secretRequest
	if json.Unmarshal(raw, &r) != nil || strings.TrimSpace(r.Reason) == "" || len(r.Reason) > 600 {
		return "", errors.New("请简要说明密钥用途")
	}
	if r.Mode == "https" {
		if err := r.validateHTTPS(); err != nil {
			return "", err
		}
	} else if r.Mode != "file" || r.URL != "" || r.Method != "" || r.Body != "" || r.Auth != "" {
		return "", errors.New("文件模式仅接受 mode 和 reason")
	}
	if s.api && r.Mode != "https" {
		return "", errors.New("API 会话只允许 HTTPS 代调")
	}
	if s.readOnly && (r.Mode != "https" || r.Method != "GET" && r.Method != "HEAD") {
		return "", errors.New("只读会话仅支持 GET 和 HEAD 代调")
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	r.ID = rand.Text()
	r.ctx = ctx
	r.reply = make(chan secretGrant, 1)
	defer func() { cancel(); s.ask(&r) }()
	s.ask(&r)
	select {
	case <-ctx.Done():
		return "", errors.New("密钥请求已取消或过期")
	case g := <-r.reply:
		if g.value == "" || ctx.Err() != nil || s.ctx.Err() != nil {
			return "", errors.New("未授权，请停止使用密钥")
		}
		if r.Mode == "file" {
			s.mask.add(g.value)
			return secretFile(s.ctx, g.value)
		}
		return r.executeHTTPS(ctx, g)
	}
}

// resolveSecret 仅消费匹配本会话、仍在等待的请求，旧回执无法重放。
func (job *agentJob) resolveSecret(cmd chatCommand, v *secretVault) error {
	if job == nil || job.stopping || job.secret == nil || job.secret.ID != cmd.ApprovalID || job.secret.ctx.Err() != nil {
		return errors.New("密钥请求已失效")
	}
	r := job.secret
	var g secretGrant
	if cmd.Action == "allowSecret" {
		host := ""
		if r.Mode == "https" {
			u, err := url.Parse(r.URL)
			if err != nil {
				return errors.New("目标无效")
			}
			host = strings.ToLower(u.Hostname())
		}
		if cmd.SecretName != "" {
			if v != nil {
				if bound := v.hosts[cmd.SecretName]; bound != "" && bound != host {
					return errors.New("密钥已绑定其他域名，不允许本次使用")
				}
				g.value = v.entries[cmd.SecretName]
			}
		} else {
			g.value = cmd.Text
		}
		if strings.TrimSpace(g.value) == "" || len(g.value) > 16384 || strings.ContainsAny(g.value, "\r\n\x00") {
			return errors.New("密钥不可用，请重新选择")
		}
		if r.Mode == "file" && !cmd.AllowSecretFile {
			return errors.New("请确认文件读取风险")
		}
		if cmd.SaveSecret && cmd.SecretName == "" {
			if v == nil {
				return errors.New("保险箱不可用")
			}
			if err := v.store(cmd.SecretLabel, g.value, false, host); err != nil {
				return err
			}
		}
		if cmd.BindSecret && host != "" && cmd.SecretName != "" && v.hosts[cmd.SecretName] == "" {
			if err := v.store(cmd.SecretName, "", false, host); err != nil {
				return err
			}
		}
		g.response = cmd.SecretResponse
	}
	job.secret = nil
	r.reply <- g
	return nil
}

// scopedContext 从已注册的会话令牌恢复请求归属。
func scopedContext(r *http.Request) (*secretScope, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, false
	}
	v, ok := secretScopes.Load(token)
	if !ok {
		return nil, false
	}
	s := v.(*secretScope)
	return s, s.ctx.Err() == nil
}
