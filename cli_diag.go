package main

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"
)

const cliDiagTimeoutAdvice = "程序已就绪，登录状态检测超时（可在对应账号页重试）"

// cliDiagnoseTimeout 为单个 CLI 诊断分配独立超时，避免慢接口影响其余客户端检测。
var cliDiagnoseTimeout = 15 * time.Second

// 以下探测入口默认指向真实实现，便于单元测试隔离外部进程验证超时降级逻辑。
var (
	cliRun           = runAgentCLI
	cliProbeClaude   = probeClaude
	cliDiagnoseAgent = diagnoseAgent
)

type cliDiagnostic struct {
	Agent, Binary, Path, Version, ServiceHost, LoginStatus, AccountHint, Error, Advice string
	Installed, Compatible                                                              bool
	CheckedAt                                                                          int64
}

var cliVersion = regexp.MustCompile(`(?i)\bv?([0-9]+\.[0-9]+\.[0-9]+(?:[-+][a-z0-9.-]+)?)\b`)

// parseCLIVersion 只提取版本号，避免回显终端原文。
func parseCLIVersion(output string) string {
	if m := cliVersion.FindStringSubmatch(output); m != nil {
		return m[1]
	}
	return ""
}

// diagnosticFailure 只报告明确的认证错误，隐藏原始 CLI 输出。
func diagnosticFailure(d *cliDiagnostic, err error) {
	d.Error = "无法验证 CLI 兼容性"
	d.Advice = "请更新客户端并在终端检查 --version，再重试诊断。"
	msg := strings.ToLower(err.Error())
	for _, hint := range []string{"unauthorized", "not logged in", "请检查 cli 登录状态", "unauthenticated", "invalid api key"} {
		if strings.Contains(msg, hint) {
			d.LoginStatus = "unauthenticated"
			d.Error = "CLI 尚未通过身份验证"
			d.Advice = "请在终端完成该客户端的登录后重试。"
			return
		}
	}
}

// readCodexConfigSummary 从 config/read 提取脱敏的提供方名称、主机、无凭据根地址与默认模型/推理强度。
func readCodexConfigSummary(c *codexRPC) codexConfigSummary {
	var result struct {
		Config struct {
			Model       string `json:"model"`
			Effort      string `json:"model_reasoning_effort"`
			ServiceTier string `json:"service_tier"`
			Provider    string `json:"model_provider"`
			OpenAI      string `json:"openai_base_url"`
			Providers   map[string]struct {
				Name    string `json:"name"`
				BaseURL string `json:"base_url"`
			} `json:"model_providers"`
		}
	}
	if c.request(21, "config/read", rpcFields{"includeLayers": false}, &result) != nil {
		return codexConfigSummary{}
	}
	cfg := result.Config
	defaultModel := strings.TrimSpace(cfg.Model)
	if !validCodexModel(defaultModel) {
		defaultModel = ""
	}
	defaultEffort := sanitizeCodexConfigEffort(cfg.Effort)
	defaultFast := isCodexFastTier(cfg.ServiceTier)
	provider := strings.TrimSpace(cfg.Provider)
	var providerLabel, endpoint string
	if provider == "" || provider == "openai" {
		providerLabel = "openai"
		endpoint = cfg.Providers[provider].BaseURL
		if endpoint == "" {
			endpoint = cfg.OpenAI
		}
		if endpoint == "" {
			return codexConfigSummary{Provider: providerLabel, ServiceHost: "Codex 默认服务", DefaultModel: defaultModel, DefaultEffort: defaultEffort, DefaultFast: defaultFast}
		}
	} else {
		providerLabel = sanitizeProviderLabel(provider)
		if sec, ok := cfg.Providers[provider]; ok {
			endpoint = sec.BaseURL
			if n := sanitizeProviderLabel(sec.Name); n != "" {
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

// codexServiceHost 只返回当前提供商主机，不向界面传输原始配置或认证字段。
func codexServiceHost(c *codexRPC) string {
	return readCodexConfigSummary(c).ServiceHost
}

// applyCodexAccountDiag 根据账户存在性与 requiresOpenaiAuth 标志更新诊断登录状态。
func applyCodexAccountDiag(d *cliDiagnostic, hasAccount bool, requiresOpenaiAuth *bool) {
	switch {
	case hasAccount:
		d.LoginStatus = "ready"
		d.Advice = "已识别账户并读取模型列表，未发送对话。"
	case requiresOpenaiAuth != nil && !*requiresOpenaiAuth:
		d.LoginStatus = "ready"
		d.Advice = "已配置自定义模型提供方并读取模型列表，未发送对话。"
	case requiresOpenaiAuth != nil && *requiresOpenaiAuth:
		d.LoginStatus = "unauthenticated"
		d.Advice = "请运行 codex login 后重试。"
	}
}

// finalizeAgentDiagnostic 收口 CLI 探测错误与超时状态，已识别版本时将后续超时降级为柔和提示。
func finalizeAgentDiagnostic(d *cliDiagnostic, err, ctxErr error) {
	if ctxErr != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		if d.Installed && d.Version != "" {
			d.Error = ""
			d.Compatible = true
			d.Advice = cliDiagTimeoutAdvice
			return
		}
		d.Error = "诊断超时或已取消"
		d.Advice = "请检查网络和客户端响应后重试。"
		return
	}
	if err != nil {
		diagnosticFailure(d, err)
		d.Compatible = d.LoginStatus == "unauthenticated"
	}
}

// diagnoseAgent 在后台检测程序和登录状态，已识别版本时后续超时降级为提示而非整体报错。
func diagnoseAgent(ctx context.Context, dir, agent string, h *codexHelper) cliDiagnostic {
	d := cliDiagnostic{Agent: agent, Binary: agentArgs(agent)[0], LoginStatus: "unknown", CheckedAt: time.Now().UnixMilli()}
	path, err := resolveAgentCLI(d.Binary)
	if err != nil {
		d.Error = "未找到客户端"
		d.Advice = "请安装 CLI 或选择本机的 " + d.Binary + "。"
		return d
	}
	d.Installed, d.Path = true, path
	// 首次安装尚无账号，版本检测不依赖登录目录；隐藏桌面隔离由 agentTransport 统一保障。
	raw, err := cliRun(context.WithValue(ctx, instanceContext{}, struct{}{}), []string{path, "--version"}, dir, "")
	if err != nil {
		diagnosticFailure(&d, err)
		return d
	}
	d.Version = parseCLIVersion(raw)
	if d.Version == "" {
		d.Error = "无法识别版本"
		d.Advice = "请检查 PATH 中的客户端并更新版本。"
		return d
	}
	d.Compatible = true
	d.Advice = "版本可读取，登录状态未验证。"
	if pair, ok := ctx.Value(instanceContext{}).(instanceHomes); ok &&
		(agent == "Codex" && pair.codex == "" || agent == "Claude Code" && pair.claude == "") {
		d.Advice = "已安装，请添加账号。"
		return d
	}
	switch agent {
	case "Codex":
		if h != nil {
			_, err = h.models(ctx)
			if err == nil {
				// 仅请求账户是否存在，不刷新令牌或读取账户详情。
				var status struct {
					Account            *struct{}
					RequiresOpenaiAuth *bool
				}
				probeErr := h.query(ctx, func(c *codexRPC) error {
					d.ServiceHost = codexServiceHost(c)
					return c.request(20, "account/read", rpcFields{"refreshToken": false}, &status)
				})
				if probeErr == nil {
					applyCodexAccountDiag(&d, status.Account != nil, status.RequiresOpenaiAuth)
				}
			}
		}
	case "Claude Code":
		if pair, ok := ctx.Value(instanceContext{}).(instanceHomes); ok && pair.claude != "" {
			if status, e := cliProbeClaude(ctx, dir, pair.claude); e == nil {
				d.Advice = status.Login
				d.LoginStatus = "unauthenticated"
				if strings.HasPrefix(status.Login, "已登录") {
					d.LoginStatus = "ready"
				}
			}
		}
	case "Antigravity":
		// 协议兼容与账号登录分开检测，不把未登录误报为版本过旧。
		probe, cancel := context.WithCancel(ctx)
		defer cancel()
		_, err = agyTransport(probe, agentArgs(agent), dir, func(r, w *os.File) (string, error) {
			_, err := connectACP(probe, r, w)
			return "", err
		})
		if err == nil {
			id, loginErr := currentAgyAccount(ctx, dir)
			switch {
			case loginErr == errAgyLogin:
				d.LoginStatus, d.Advice = "unauthenticated", "请先登录 Antigravity"
			case errors.Is(loginErr, context.DeadlineExceeded) || errors.Is(loginErr, context.Canceled):
				d.Advice = cliDiagTimeoutAdvice
			case loginErr != nil:
				d.Advice = "ACP v1 握手成功。" + loginErr.Error()
			case id == "gemini" || id == "custom":
				d.Advice = "ACP v1 握手成功，使用独立模型提供方，未发送推理请求。"
			default:
				d.LoginStatus, d.Advice = "ready", "ACP v1 握手成功，已确认 Google 登录，未发送推理请求。"
			}
		} else if ctx.Err() == nil {
			d.Compatible = false
			d.Error = "Antigravity ACP 握手失败"
			d.Advice = "请更新 Antigravity CLI，确认 agy acp --help 可用后重新检测。"
			return d
		}
	}
	finalizeAgentDiagnostic(&d, err, ctx.Err())
	return d
}

// diagnoseCLI 仅为 Antigravity 传入所选账号目录，三个客户端并行探测，各自使用独立的 15 秒超时并固定展示顺序。
func diagnoseCLI(parent context.Context, dir string, h *codexHelper, agyHomes ...string) []cliDiagnostic {
	agents := []string{"Codex", "Claude Code", "Antigravity"}
	results := make([]cliDiagnostic, len(agents))
	done := make(chan int, len(agents))
	for i, name := range agents {
		go func() {
			ctx, cancel := context.WithTimeout(parent, cliDiagnoseTimeout)
			defer cancel()
			if name == "Antigravity" && len(agyHomes) > 0 {
				ctx = withAgyHome(ctx, agyHomes[0])
			}
			results[i] = cliDiagnoseAgent(ctx, dir, name, h)
			done <- i
		}()
	}
	for range agents {
		<-done
	}
	return results
}
