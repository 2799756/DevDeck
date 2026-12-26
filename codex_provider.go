package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	codexOfficialBaseURL = "https://api.openai.com/v1"
	codexCustomProvider  = "custom"
)

// codexProviderInput 承载单次 Codex API 密钥或中转站配置与测通请求，密钥仅在原生进程内存使用，绝不进入快照或日志。
type codexProviderInput struct {
	Independent  bool
	ResourceHome string
	Profile      string
	Label        string
	Color        string
	BaseURL      string
	ProviderName string
	Key          string
	Model        string
	Effort       string
}

// codexConfigSummary 表示从 Codex 配置提取的脱敏公开摘要，不含任何密钥或查询参数。
type codexConfigSummary struct {
	Provider      string
	ServiceHost   string
	BaseURL       string
	DefaultModel  string
	DefaultEffort string
	DefaultFast   bool
}

// isCodexFastTier 判断 Codex 配置的 service_tier 是否开启 Fast 快速模式。
func isCodexFastTier(raw string) bool {
	tier := strings.ToLower(strings.TrimSpace(raw))
	return tier == "fast" || tier == "priority"
}

// sanitizeCodexConfigEffort 校验 Codex 配置中的默认推理强度标识。
func sanitizeCodexConfigEffort(raw string) string {
	effort := strings.ToLower(strings.TrimSpace(raw))
	if effort == "" || len(effort) > 32 || !validSlug(effort) {
		return ""
	}
	return effort
}

type codexAuthFile struct {
	AuthMode     string `json:"auth_mode"`
	OpenAIAPIKey string `json:"OPENAI_API_KEY"`
}

// validCodexModel 校验 Codex 模型标识非空、长度受限且不含空白与控制字符。
func validCodexModel(model string) bool {
	if model == "" || len(model) > 128 || strings.TrimSpace(model) != model {
		return false
	}
	for _, r := range model {
		if r < 0x21 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) || r == '"' || r == '\'' || r == '\\' {
			return false
		}
	}
	return true
}

// validCodexEffort 校验 Codex 基础推理强度档位。
func validCodexEffort(effort string) bool {
	return slices.Contains([]string{"", "low", "medium", "high", "xhigh"}, effort)
}

// validateCodexKey 校验单次提交的 API 密钥格式，报错不包含任何密钥原文。
func validateCodexKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("请填写 API 密钥")
	}
	if len(key) > 4096 || strings.ContainsAny(key, " \r\n\t\x00") {
		return fmt.Errorf("API 密钥格式无效")
	}
	return nil
}

// isLoopbackHost 判断主机名是否为本机回环地址，仅回环地址允许 HTTP 明文连接。
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// normalizeCodexBaseURL 规范化并校验接口根地址，拒绝非本机 HTTP、URL 凭据、查询参数和片段。
func normalizeCodexBaseURL(raw string) (baseURL string, official bool, err error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return codexOfficialBaseURL, true, nil
	}
	u, e := url.Parse(trimmed)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(trimmed, "#\\ \r\n\t\x00") || len(trimmed) > 1024 ||
		(u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
		return "", false, fmt.Errorf("请使用 HTTPS 接口根地址，不含凭据、查询或片段。本机可用 HTTP")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	path := strings.TrimRight(u.EscapedPath(), "/")
	if scheme == "https" && host == "api.openai.com" && (path == "" || path == "/v1") {
		return codexOfficialBaseURL, true, nil
	}
	return scheme + "://" + host + path, false, nil
}

// sanitizeCodexPublicURL 提取可安全回传界面的主机名与无凭据根地址，剥离用户信息、查询和片段。
func sanitizeCodexPublicURL(raw string) (host, cleanURL string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return "", ""
	}
	host = u.Hostname()
	clean := &url.URL{
		Scheme: strings.ToLower(u.Scheme),
		Host:   u.Host,
		Path:   strings.TrimRight(u.Path, "/"),
	}
	out := clean.String()
	if len(out) > 1024 {
		out = ""
	}
	return host, out
}

// isManagedCodexHome 仅将 Orvix 数据目录下非符号链接的 agent-homes/codex-* 目录视为托管目录。
func isManagedCodexHome(dataDir, home string) bool {
	if dataDir == "" || home == "" || !filepath.IsAbs(dataDir) || !filepath.IsAbs(home) {
		return false
	}
	managedRoot := filepath.Clean(filepath.Join(dataDir, "agent-homes"))
	cleanHome := filepath.Clean(home)
	parent := filepath.Dir(cleanHome)
	base := strings.ToLower(filepath.Base(cleanHome))
	if !strings.EqualFold(parent, managedRoot) || !strings.HasPrefix(base, "codex-") || len(base) <= len("codex-") {
		return false
	}
	if info, err := os.Lstat(cleanHome); err == nil {
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return false
		}
	}
	return true
}

// tomlString 将字符串转义为合法的 TOML 基础字符串，防止配置注入。
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// renderCodexConfigTOML 按 Codex 官方最新规范生成 config.toml，显式使用文件凭据存储并杜绝任何废弃字段。
func renderCodexConfigTOML(baseURL string, official bool, providerName, model, effort string) []byte {
	var b strings.Builder
	b.WriteString("cli_auth_credentials_store = \"file\"\n")
	if !official {
		b.WriteString("model_provider = " + tomlString(codexCustomProvider) + "\n")
	}
	if model != "" {
		b.WriteString("model = " + tomlString(model) + "\n")
	}
	if effort != "" {
		b.WriteString("model_reasoning_effort = " + tomlString(effort) + "\n")
	}
	if !official {
		name := strings.TrimSpace(providerName)
		if name == "" {
			host, _ := sanitizeCodexPublicURL(baseURL)
			name = host
			if name == "" {
				name = "Custom Provider"
			}
		}
		b.WriteString("\n[model_providers." + codexCustomProvider + "]\n")
		b.WriteString("name = " + tomlString(name) + "\n")
		b.WriteString("base_url = " + tomlString(baseURL) + "\n")
		b.WriteString("wire_api = \"responses\"\n")
		b.WriteString("requires_openai_auth = true\n")
	}
	return []byte(b.String())
}

// renderCodexAuthJSON 生成标准 Codex API Key 凭据文件内容，仅用于原子落盘。
func renderCodexAuthJSON(apiKey string) ([]byte, error) {
	data, err := json.MarshalIndent(codexAuthFile{
		AuthMode:     "apikey",
		OpenAIAPIKey: apiKey,
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("编码 auth.json 失败：%w", err)
	}
	return append(data, '\n'), nil
}

// readCodexAuthAPIKey 仅在原生进程内部读取托管目录中的 OPENAI_API_KEY，不向界面或日志暴露原文。
func readCodexAuthAPIKey(home string) (string, error) {
	f, err := os.Open(filepath.Join(home, "auth.json"))
	if err != nil {
		return "", fmt.Errorf("读取 auth.json 失败：%w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 256<<10+1))
	if err != nil || len(raw) > 256<<10 {
		return "", fmt.Errorf("读取 auth.json 失败")
	}
	var auth codexAuthFile
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &auth) != nil {
		return "", fmt.Errorf("auth.json 格式无效")
	}
	key := strings.TrimSpace(auth.OpenAIAPIKey)
	if key == "" {
		return "", fmt.Errorf("auth.json 未包含 API 密钥")
	}
	return key, nil
}

type parsedCodexConfig struct {
	top       map[string]string
	providers map[string]map[string]string
}

// stripTOMLComment 去除 TOML 引号外的注释内容，保留引号内原始文本。
func stripTOMLComment(line string) string {
	inDouble, inSingle, escaped := false, false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inDouble {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return line[:i]
		}
	}
	return line
}

// parseTOMLValue 解析单行 TOML 基础字符串、字面量字符串或简单标量值。
func parseTOMLValue(raw string) string {
	v := strings.TrimSpace(raw)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if unq, err := strconv.Unquote(v); err == nil {
			return unq
		}
		return v[1 : len(v)-1]
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	return v
}

// parseProviderSection 从 TOML 表头提取 [model_providers.<id>] 中的提供方标识。
func parseProviderSection(header string) (string, bool) {
	const prefix = "model_providers."
	if !strings.HasPrefix(header, prefix) {
		return "", false
	}
	rest := strings.TrimSpace(header[len(prefix):])
	if rest == "" {
		return "", false
	}
	if len(rest) >= 2 && ((rest[0] == '"' && rest[len(rest)-1] == '"') || (rest[0] == '\'' && rest[len(rest)-1] == '\'')) {
		return parseTOMLValue(rest), true
	}
	if strings.Contains(rest, ".") {
		return "", false
	}
	return rest, true
}

// parseCodexConfigTOML 轻量解析 config.toml 中的顶层与 model_providers 公开键值，避免引入额外依赖。
func parseCodexConfigTOML(raw string) parsedCodexConfig {
	res := parsedCodexConfig{
		top:       map[string]string{},
		providers: map[string]map[string]string{},
	}
	raw = strings.TrimPrefix(raw, "\xef\xbb\xbf")
	section := ""
	providerID := ""
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		clean := strings.TrimSpace(stripTOMLComment(line))
		if clean == "" {
			continue
		}
		if strings.HasPrefix(clean, "[") && strings.HasSuffix(clean, "]") && !strings.HasPrefix(clean, "[[") {
			section = strings.TrimSpace(clean[1 : len(clean)-1])
			providerID = ""
			if id, ok := parseProviderSection(section); ok {
				providerID = id
				if res.providers[id] == nil {
					res.providers[id] = map[string]string{}
				}
			}
			continue
		}
		k, v, ok := strings.Cut(clean, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		val := parseTOMLValue(v)
		if section == "" {
			res.top[key] = val
		} else if providerID != "" {
			res.providers[providerID][key] = val
		}
	}
	return res
}

// sanitizeProviderLabel 清洗可公开展示的提供方名称，屏蔽潜在敏感片段并按 UTF-8 字符边界限制长度。
func sanitizeProviderLabel(name string) string {
	clean := strings.TrimSpace(name)
	if clean == "" || strings.ContainsAny(clean, "\r\n\x00") {
		return ""
	}
	redacted := redactExcerpt(clean)
	if sensitiveLog.MatchString(clean) || redacted != clean {
		return ""
	}
	if len(redacted) > 64 {
		cut := 64
		for cut > 0 && (!utf8.RuneStart(redacted[cut]) || !utf8.ValidString(redacted[:cut])) {
			cut--
		}
		redacted = redacted[:cut]
	}
	return redacted
}

// readCodexConfigPublic 只读提取 config.toml 的公开端点与提供方摘要，用于编辑校验和探测失败兜底。
func readCodexConfigPublic(home string) codexConfigSummary {
	if home == "" {
		return codexConfigSummary{}
	}
	f, err := os.Open(filepath.Join(codexResourceHome(home), "config.toml"))
	if err != nil {
		return codexConfigSummary{}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return codexConfigSummary{}
	}
	parsed := parseCodexConfigTOML(string(raw))
	defaultModel := strings.TrimSpace(parsed.top["model"])
	if !validCodexModel(defaultModel) {
		defaultModel = ""
	}
	defaultEffort := sanitizeCodexConfigEffort(parsed.top["model_reasoning_effort"])
	defaultFast := isCodexFastTier(parsed.top["service_tier"])
	provider := strings.TrimSpace(parsed.top["model_provider"])
	var endpoint, providerLabel string
	if provider == "" || provider == "openai" {
		providerLabel = "openai"
		if sec := parsed.providers[provider]; sec != nil {
			endpoint = sec["base_url"]
		}
		if endpoint == "" {
			endpoint = parsed.top["openai_base_url"]
		}
		if endpoint == "" {
			return codexConfigSummary{Provider: providerLabel, ServiceHost: "Codex 默认服务", DefaultModel: defaultModel, DefaultEffort: defaultEffort, DefaultFast: defaultFast}
		}
	} else {
		providerLabel = sanitizeProviderLabel(provider)
		if sec := parsed.providers[provider]; sec != nil {
			endpoint = sec["base_url"]
			if n := sanitizeProviderLabel(sec["name"]); n != "" {
				providerLabel = n
			}
		}
	}
	host, cleanURL := sanitizeCodexPublicURL(endpoint)
	return codexConfigSummary{
		Provider:      providerLabel,
		ServiceHost:   host,
		BaseURL:       cleanURL,
		DefaultModel:  defaultModel,
		DefaultEffort: defaultEffort,
		DefaultFast:   defaultFast,
	}
}

// inspectCodexConfigIssues 在 app-server 异常时检查 config.toml 中已知的不兼容或废弃字段，不暴露文件原文。
func inspectCodexConfigIssues(home string) string {
	if home == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(codexResourceHome(home), "config.toml"))
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return ""
	}
	parsed := parseCodexConfigTOML(string(raw))
	for _, sec := range parsed.providers {
		if wire := strings.TrimSpace(sec["wire_api"]); wire != "" && !strings.EqualFold(wire, "responses") {
			if strings.EqualFold(wire, "chat") {
				return `config.toml 配置不兼容：Codex 已移除 wire_api = "chat"，仅支持 responses`
			}
			return `config.toml 配置不兼容：wire_api 仅支持 "responses"`
		}
		for _, deprecated := range []string{"disable_response_storage", "preferred_auth_method", "experimental_bearer_token"} {
			if _, ok := sec[deprecated]; ok {
				return "config.toml 包含已废弃字段（" + deprecated + "），请清理后重试"
			}
		}
	}
	for _, deprecated := range []string{"disable_response_storage", "preferred_auth_method", "experimental_bearer_token"} {
		if _, ok := parsed.top[deprecated]; ok {
			return "config.toml 包含已废弃字段（" + deprecated + "），请清理后重试"
		}
	}
	return ""
}

// diagnoseCodexProbeFailure 仅按固定关键词分类错误与 config.toml 问题，始终返回静态中文提示，绝不透传原始 stderr 或密钥。
func diagnoseCodexProbeFailure(home string, err error) string {
	if hint := inspectCodexConfigIssues(home); hint != "" {
		return hint
	}
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "wire_api"):
		return `config.toml 配置不兼容：Codex 仅支持 wire_api = "responses"`
	case strings.Contains(msg, "配置文件无法读取或解析") || strings.Contains(msg, "config.toml") ||
		strings.Contains(msg, "invalid config") || strings.Contains(msg, "failed to load config") ||
		strings.Contains(msg, "toml"):
		return "config.toml 配置解析失败，请检查格式与字段"
	case strings.Contains(msg, "cli 参数不兼容"):
		return "Codex CLI 版本不兼容，请更新后重试"
	case strings.Contains(msg, "token_revoked") || strings.Contains(msg, "refresh token"):
		return "登录已失效或被撤销，请重新登录"
	case strings.Contains(msg, "请检查 cli 登录状态") || strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "invalid api key"):
		return "API 密钥无效或身份验证失败，请检查配置"
	default:
		return ""
	}
}

// probeCodexProviderModels 通过免费 GET /models 测通接口与延迟，禁用重定向并过滤潜在密钥回显。
func probeCodexProviderModels(parent context.Context, baseURL, apiKey string) ([]string, string) {
	normURL, _, err := normalizeCodexBaseURL(baseURL)
	if err != nil {
		return nil, err.Error()
	}
	if err := validateCodexKey(apiKey); err != nil {
		return nil, err.Error()
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, normURL+"/models", nil)
	if err != nil {
		return nil, "接口地址无效"
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	client := http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "连接超时或已取消，请检查网络和代理设置"
		}
		return nil, "API 连接失败，请检查地址和证书"
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Sprintf("接口发生重定向（HTTP %d），已出于安全原因拦截，请填写直连地址", resp.StatusCode)
	}
	if resp.StatusCode/100 != 2 {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return nil, "密钥无效或已过期（HTTP 401）"
		case http.StatusForbidden:
			return nil, "没有访问权限，请检查账号和模型授权（HTTP 403）"
		case http.StatusNotFound:
			return nil, "找不到模型目录接口（HTTP 404），请确认地址含 /v1，也可手动填写模型 ID"
		case http.StatusTooManyRequests:
			return nil, "请求受限，请检查额度或稍后再试（HTTP 429）"
		}
		if resp.StatusCode >= 500 {
			return nil, fmt.Sprintf("服务暂不可用（HTTP %d）", resp.StatusCode)
		}
		return nil, fmt.Sprintf("接口请求失败（HTTP %d）", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20+1))
	if err != nil || len(raw) > 2<<20 {
		return nil, "模型目录返回异常或内容过长"
	}
	var res struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return nil, "模型目录格式异常，可手动填写模型 ID"
	}
	models := make([]string, 0, len(res.Data))
	for _, item := range res.Data {
		id := strings.TrimSpace(item.ID)
		if id != "" && len(id) <= 200 && !strings.ContainsAny(id, "\r\n\x00") && !strings.Contains(id, apiKey) {
			models = append(models, id)
		}
	}
	slices.Sort(models)
	models = slices.Compact(models)
	ms := time.Since(start).Milliseconds()
	if len(models) == 0 {
		return []string{}, fmt.Sprintf("连接成功 · %d ms · 无可用模型列表，可手动填写模型 ID", ms)
	}
	return models, fmt.Sprintf("%d 个模型 · %d ms", len(models), ms)
}

// nextCodexProfileName 生成不与现有实例冲突的唯一 Codex 账号标识。
func (s *chatStore) nextCodexProfileName() string {
	base := "Codex"
	name := base
	for n := 2; slices.ContainsFunc(s.profiles, func(p agentProfile) bool { return strings.EqualFold(p.Name, name) }); n++ {
		name = fmt.Sprintf("%s%d", base, n)
	}
	return name
}

// validateCodexProviderFields 统一校验 Codex API/中转站表单的公开字段。
func validateCodexProviderFields(input codexProviderInput) (baseURL string, official bool, label, providerName, model, effort, color string, err error) {
	baseURL, official, err = normalizeCodexBaseURL(input.BaseURL)
	if err != nil {
		return "", false, "", "", "", "", "", err
	}
	label = strings.TrimSpace(input.Label)
	if len(label) > 96 || strings.ContainsAny(label, "\r\n\x00") {
		return "", false, "", "", "", "", "", fmt.Errorf("账号显示名称无效")
	}
	providerName = strings.TrimSpace(input.ProviderName)
	if len(providerName) > 96 || strings.ContainsAny(providerName, "\r\n\x00") {
		return "", false, "", "", "", "", "", fmt.Errorf("提供方名称无效")
	}
	model = strings.TrimSpace(input.Model)
	if model != "" && !validCodexModel(model) {
		return "", false, "", "", "", "", "", fmt.Errorf("默认模型 ID 无效")
	}
	effort = strings.TrimSpace(input.Effort)
	if !validCodexEffort(effort) {
		return "", false, "", "", "", "", "", fmt.Errorf("默认推理强度无效")
	}
	if effort != "" && model == "" {
		return "", false, "", "", "", "", "", fmt.Errorf("指定默认推理强度前请先填写默认模型")
	}
	color = strings.TrimSpace(input.Color)
	if color != "" && !profileColor.MatchString(color) {
		return "", false, "", "", "", "", "", fmt.Errorf("标识颜色格式无效")
	}
	return baseURL, official, label, providerName, model, effort, color, nil
}

// addCodexProvider 创建 Orvix 托管的独立 Codex API/中转站目录并原子写入合规配置与凭据。
func (s *chatStore) addCodexProvider(input codexProviderInput) (agentProfile, error) {
	if !filepath.IsAbs(s.file) {
		return agentProfile{}, fmt.Errorf("请检查账号数据目录状态")
	}
	baseURL, official, label, providerName, model, effort, color, err := validateCodexProviderFields(input)
	if err != nil {
		return agentProfile{}, err
	}
	apiKey := strings.TrimSpace(input.Key)
	if err := validateCodexKey(apiKey); err != nil {
		return agentProfile{}, err
	}
	name := strings.TrimSpace(input.Profile)
	if name == "" {
		name = s.nextCodexProfileName()
	} else {
		if len(name) > 96 || strings.ContainsAny(name, "\r\n\x00") {
			return agentProfile{}, fmt.Errorf("账号标识无效")
		}
		if slices.ContainsFunc(s.profiles, func(p agentProfile) bool { return strings.EqualFold(p.Name, name) }) {
			return agentProfile{}, fmt.Errorf("实例标识已存在")
		}
	}
	if color == "" {
		color = "#365bce"
	}
	resource := strings.TrimSpace(input.ResourceHome)
	if input.Independent {
		resource = "independent"
	} else if resource != "" {
		if err := validateCodexResourceDir(resource); err != nil {
			return agentProfile{}, err
		}
		resource = filepath.Clean(resource)
	}
	parent := filepath.Join(filepath.Dir(s.file), "agent-homes")
	if err := os.MkdirAll(parent, 0700); err != nil {
		return agentProfile{}, fmt.Errorf("创建账号目录失败：%w", err)
	}
	home, err := os.MkdirTemp(parent, "codex-")
	if err != nil {
		return agentProfile{}, fmt.Errorf("分配独立目录失败：%w", err)
	}
	cleanup := func() {
		_ = os.Remove(filepath.Join(home, codexResourceFile))
		_ = os.Remove(filepath.Join(home, "config.toml"))
		_ = os.Remove(filepath.Join(home, "auth.json"))
		_ = os.Remove(home)
	}
	if resource != "" {
		if err := atomicWrite(filepath.Join(home, codexResourceFile), []byte(resource)); err != nil {
			cleanup()
			return agentProfile{}, fmt.Errorf("保存资源目录失败：%w", err)
		}
	}
	tomlData := renderCodexConfigTOML(baseURL, official, providerName, model, effort)
	if err := atomicWrite(filepath.Join(home, "config.toml"), tomlData); err != nil {
		cleanup()
		return agentProfile{}, fmt.Errorf("写入 config.toml 失败：%w", err)
	}
	authData, err := renderCodexAuthJSON(apiKey)
	if err != nil {
		cleanup()
		return agentProfile{}, err
	}
	if err := atomicWrite(filepath.Join(home, "auth.json"), authData); err != nil {
		cleanup()
		return agentProfile{}, fmt.Errorf("写入 auth.json 失败：%w", err)
	}
	p := agentProfile{
		Name:    name,
		Home:    home,
		Label:   label,
		Color:   color,
		Model:   model,
		Effort:  effort,
		Limit:   3,
		Timeout: defaultIdleMinutes,
	}
	if err := s.profileChange("addProfile", p); err != nil {
		cleanup()
		return agentProfile{}, err
	}
	return p, nil
}

// saveCodexProvider 更新 Orvix 托管 Codex 账号的接口、模型与密钥，严禁覆写用户手动挂载的非托管目录。
func (s *chatStore) saveCodexProvider(input codexProviderInput) (agentProfile, error) {
	name := strings.TrimSpace(input.Profile)
	if name == "" {
		return agentProfile{}, fmt.Errorf("请指定要修改的 Codex 账号")
	}
	idx := slices.IndexFunc(s.profiles, func(p agentProfile) bool { return p.Name == name && !p.Claude })
	if idx < 0 {
		return agentProfile{}, fmt.Errorf("Codex 账号不存在")
	}
	existing := s.profiles[idx]
	if !isManagedCodexHome(filepath.Dir(s.file), existing.Home) {
		return agentProfile{}, fmt.Errorf("仅允许修改 Orvix 托管的 Codex 账号，手动挂载的目录不可覆盖")
	}
	if s.running(name) > 0 || slices.ContainsFunc(s.queue, func(q agentRequest) bool { return q.codex.Name == name }) {
		return agentProfile{}, fmt.Errorf("请先结束该账号运行或排队中的任务")
	}
	info, err := os.Stat(existing.Home)
	if err != nil || !info.IsDir() {
		return agentProfile{}, fmt.Errorf("实例 %s 的配置目录不可用", name)
	}
	baseURL, official, label, providerName, model, effort, color, err := validateCodexProviderFields(input)
	if err != nil {
		return agentProfile{}, err
	}
	if color == "" {
		color = existing.Color
		if color == "" {
			color = "#365bce"
		}
	}
	apiKey := strings.TrimSpace(input.Key)
	writeAuth := false
	if apiKey == "" {
		savedCfg := readCodexConfigPublic(existing.Home)
		savedBase := savedCfg.BaseURL
		if savedBase == "" {
			savedBase = codexOfficialBaseURL
		}
		savedNorm, _, normErr := normalizeCodexBaseURL(savedBase)
		if normErr != nil || !strings.EqualFold(savedNorm, baseURL) {
			return agentProfile{}, fmt.Errorf("更换接口地址后请重新填写 API 密钥")
		}
		if _, err := readCodexAuthAPIKey(existing.Home); err != nil {
			return agentProfile{}, fmt.Errorf("未找到已保存的 API 密钥，请填写新的 API 密钥")
		}
	} else {
		if err := validateCodexKey(apiKey); err != nil {
			return agentProfile{}, err
		}
		writeAuth = true
	}
	updated := existing
	updated.Label = label
	updated.Color = color
	updated.Model = model
	updated.Effort = effort
	// 落盘前先校验完整实例列表，避免无效参数改动本地文件。
	next := slices.Clone(s.profiles)
	next[idx] = updated
	if err := next.validate(); err != nil {
		return agentProfile{}, err
	}
	codexShareMu.Lock()
	defer codexShareMu.Unlock()
	configPath := filepath.Join(existing.Home, "config.toml")
	authPath := filepath.Join(existing.Home, "auth.json")
	prevConfig, prevConfigErr := os.ReadFile(configPath)
	if prevConfigErr != nil && !errors.Is(prevConfigErr, os.ErrNotExist) {
		return agentProfile{}, fmt.Errorf("备份原 config.toml 失败：%w", prevConfigErr)
	}
	var prevAuth []byte
	var prevAuthErr error
	var authData []byte
	if writeAuth {
		prevAuth, prevAuthErr = os.ReadFile(authPath)
		if prevAuthErr != nil && !errors.Is(prevAuthErr, os.ErrNotExist) {
			return agentProfile{}, fmt.Errorf("备份原 auth.json 失败：%w", prevAuthErr)
		}
		authData, err = renderCodexAuthJSON(apiKey)
		if err != nil {
			return agentProfile{}, err
		}
	}
	// 落盘任一步骤失败时对称恢复或清理 config.toml 与 auth.json，防止站点地址与密钥错配。
	restoreFile := func(path string, prev []byte, prevErr error) {
		if prevErr == nil {
			_ = atomicWrite(path, prev)
		} else if errors.Is(prevErr, os.ErrNotExist) {
			_ = os.Remove(path)
		}
	}
	tomlData := renderCodexConfigTOML(baseURL, official, providerName, model, effort)
	if err := atomicWrite(configPath, tomlData); err != nil {
		return agentProfile{}, fmt.Errorf("写入 config.toml 失败：%w", err)
	}
	if writeAuth {
		if err := atomicWrite(authPath, authData); err != nil {
			restoreFile(configPath, prevConfig, prevConfigErr)
			return agentProfile{}, fmt.Errorf("写入 auth.json 失败：%w", err)
		}
	}
	if err := s.profileChange("saveProfile", updated); err != nil {
		restoreFile(configPath, prevConfig, prevConfigErr)
		if writeAuth {
			restoreFile(authPath, prevAuth, prevAuthErr)
		}
		return agentProfile{}, err
	}
	return updated, nil
}

// prepareCodexProviderProbe 校验测通参数，仅在接口未变时允许从对应托管目录读取已有密钥用于本次探测。
func (s *chatStore) prepareCodexProviderProbe(input codexProviderInput) (baseURL, apiKey string, err error) {
	name := strings.TrimSpace(input.Profile)
	apiKey = strings.TrimSpace(input.Key)
	if name == "" {
		baseURL, _, err = normalizeCodexBaseURL(input.BaseURL)
		if err != nil {
			return "", "", err
		}
		if err := validateCodexKey(apiKey); err != nil {
			return "", "", err
		}
		return baseURL, apiKey, nil
	}
	idx := slices.IndexFunc(s.profiles, func(p agentProfile) bool { return p.Name == name && !p.Claude })
	if idx < 0 {
		return "", "", fmt.Errorf("Codex 账号不存在")
	}
	p := s.profiles[idx]
	managed := isManagedCodexHome(filepath.Dir(s.file), p.Home)
	savedCfg := readCodexConfigPublic(p.Home)
	savedBase := savedCfg.BaseURL
	if savedBase == "" {
		savedBase = codexOfficialBaseURL
	}
	savedNorm, _, savedErr := normalizeCodexBaseURL(savedBase)
	rawBase := strings.TrimSpace(input.BaseURL)
	if rawBase == "" {
		if savedErr != nil {
			return "", "", savedErr
		}
		baseURL = savedNorm
	} else {
		baseURL, _, err = normalizeCodexBaseURL(rawBase)
		if err != nil {
			return "", "", err
		}
	}
	if apiKey == "" {
		if !managed {
			return "", "", fmt.Errorf("非托管目录请填写 API 密钥后再测通")
		}
		if savedErr != nil || !strings.EqualFold(savedNorm, baseURL) {
			return "", "", fmt.Errorf("接口地址已变更，请重新填写 API 密钥后再测通")
		}
		apiKey, err = readCodexAuthAPIKey(p.Home)
		if err != nil {
			return "", "", fmt.Errorf("未找到已保存的 API 密钥，请填写后再测通")
		}
	} else if err := validateCodexKey(apiKey); err != nil {
		return "", "", err
	}
	return baseURL, apiKey, nil
}
