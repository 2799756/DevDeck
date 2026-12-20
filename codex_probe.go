package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type agentHealth struct {
	Login         string
	Quota         string
	Plan          string
	Windows       []accountQuota
	CheckedAt     int64
	AuthMode      string `json:",omitempty"`
	Provider      string `json:",omitempty"`
	ServiceHost   string `json:",omitempty"`
	BaseURL       string `json:",omitempty"`
	DefaultModel  string `json:",omitempty"`
	DefaultEffort string `json:",omitempty"`
	DefaultFast   bool   `json:",omitempty"`
	Managed       bool   `json:",omitempty"`
}

// accountQuota 仅传递官方返回的有效额度窗口。
type accountQuota struct {
	Label      string
	Remaining  float64
	ResetsAt   int64
	WindowMins int64 `json:",omitempty"`
}

// applyCodexConfigSummary 将配置摘要写入健康状态，官方 API 密钥默认端点展示为 api.openai.com。
func applyCodexConfigSummary(h *agentHealth, cfg codexConfigSummary) {
	h.Provider = cfg.Provider
	h.ServiceHost = cfg.ServiceHost
	h.BaseURL = cfg.BaseURL
	if cfg.DefaultModel != "" {
		h.DefaultModel = cfg.DefaultModel
	}
	if cfg.DefaultEffort != "" {
		h.DefaultEffort = cfg.DefaultEffort
	}
	if cfg.DefaultFast {
		h.DefaultFast = true
	}
	if h.AuthMode == "apikey" && h.BaseURL == "" && (h.ServiceHost == "" || h.ServiceHost == "Codex 默认服务") {
		h.ServiceHost = "api.openai.com"
	}
}

// probeFallbackLogin 在探测失败且缺少明确登录文案时返回脱敏中文提示，区分连接超时与一般连接异常。
func probeFallbackLogin(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "连接超时，请检查网络/代理或重新登录"
	}
	return "暂时无法连接，请重试"
}

// probeCodex 通过指定实例的应用服务器查询状态，补齐托管标记并在超时或配置异常时返回脱敏错误。
func probeCodex(ctx context.Context, dir, home string) (agentHealth, error) {
	var health agentHealth
	managed := isManagedCodexHome(dir, home)
	_, err := agentTransport(withInstances(ctx, home, ""), agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
		var err error
		health, err = readCodexHealth(r, w)
		return "", err
	})
	health.Managed = managed
	if health.Provider == "" && health.ServiceHost == "" && health.BaseURL == "" {
		applyCodexConfigSummary(&health, readCodexConfigPublic(home))
	} else if health.DefaultModel == "" || health.DefaultEffort == "" || !health.DefaultFast {
		pub := readCodexConfigPublic(home)
		if health.DefaultModel == "" {
			health.DefaultModel = pub.DefaultModel
		}
		if health.DefaultEffort == "" {
			health.DefaultEffort = pub.DefaultEffort
		}
		if !health.DefaultFast && pub.DefaultFast {
			health.DefaultFast = true
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return health, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return health, context.DeadlineExceeded
		}
		if hint := diagnoseCodexProbeFailure(home, err); hint != "" {
			if health.AuthMode == "chatgpt" && (quotaAuthHint(hint) || quotaAuthHint(err.Error())) {
				hint = "登录已失效或被撤销，请重新登录"
			}
			health.Login = hint
			if quotaAuthHint(hint) || quotaAuthHint(err.Error()) {
				health.Windows = nil
				health.Quota = ""
			}
			return health, errors.New(hint)
		}
		return health, errors.New("无法查询 Codex 登录状态")
	}
	return health, nil
}

// readCodexHealth 同时读取账户认证模式、配置端点与 ChatGPT 额度，避免 API 密钥和自定义提供方误报。
func readCodexHealth(r io.Reader, w io.Writer) (agentHealth, error) {
	c, err := connectCodex(r, w)
	if err != nil {
		return agentHealth{}, errors.New("无法连接 Codex 服务")
	}
	var result struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenaiAuth *bool           `json:"requiresOpenaiAuth"`
	}
	if err := c.request(2, "account/read", rpcFields{"refreshToken": false}, &result); err != nil {
		return agentHealth{}, errors.New("无法读取登录状态")
	}
	h := agentHealth{Login: "未登录"}
	rawAccount := strings.TrimSpace(string(result.Account))
	if rawAccount == "" || rawAccount == "null" {
		if result.RequiresOpenaiAuth != nil && !*result.RequiresOpenaiAuth {
			h.AuthMode = "custom"
			h.Login = "已配置（自定义提供方）"
			h.CheckedAt = time.Now().Unix()
		}
		applyCodexConfigSummary(&h, readCodexConfigSummary(c))
		return h, nil
	}
	var account struct{ Type, PlanType string }
	if json.Unmarshal(result.Account, &account) != nil || account.Type == "" {
		return agentHealth{}, errors.New("登录状态无效")
	}
	h.CheckedAt = time.Now().Unix()
	h.Plan = account.PlanType
	h.Login = "已登录"
	switch {
	case strings.EqualFold(account.Type, "chatgpt"):
		h.AuthMode = "chatgpt"
		h.Login = "已登录（ChatGPT）"
		h.Quota = "额度暂不可用"
	case strings.EqualFold(account.Type, "apiKey"):
		h.AuthMode = "apikey"
		h.Login = "已登录（API 密钥）"
	default:
		h.AuthMode = "custom"
	}
	if h.AuthMode == "chatgpt" {
		var limits codexUsage
		if err := c.request(3, "account/rateLimits/read", nil, &limits); err == nil {
			var parts []string
			for i, window := range []*usageWindow{limits.RateLimits.Primary, limits.RateLimits.Secondary} {
				if window == nil || window.UsedPercent == nil || *window.UsedPercent < 0 || *window.UsedPercent > 100 {
					continue
				}
				label := []string{"主要额度", "次要额度"}[i]
				if mins := window.WindowDurationMins; mins > 0 {
					switch {
					case mins%1440 == 0:
						label = fmt.Sprintf("%d 天", mins/1440)
					case mins%60 == 0:
						label = fmt.Sprintf("%d 小时", mins/60)
					default:
						label = fmt.Sprintf("%d 分钟", mins)
					}
				}
				h.Windows = append(h.Windows, accountQuota{
					Label:      label,
					Remaining:  100 - *window.UsedPercent,
					ResetsAt:   window.ResetsAt,
					WindowMins: window.WindowDurationMins,
				})
				part := fmt.Sprintf("%s剩余 %.4g%%", label, 100-*window.UsedPercent)
				if window.ResetsAt > 0 {
					part += "（" + time.Unix(window.ResetsAt, 0).Format("01-02 15:04") + " 重置）"
				}
				parts = append(parts, part)
			}
			if len(parts) > 0 {
				h.Quota = strings.Join(parts, " · ")
			}
		} else if quotaAuthHint(err.Error()) {
			h.Windows = nil
			h.Quota = ""
			return h, err
		}
	}
	applyCodexConfigSummary(&h, readCodexConfigSummary(c))
	return h, nil
}
