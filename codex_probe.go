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
	Login     string
	Quota     string
	Plan      string
	Windows   []accountQuota
	CheckedAt int64
}

// accountQuota 仅传递官方返回的有效额度窗口。
type accountQuota struct {
	Label     string
	Remaining int
	ResetsAt  int64
}

type codexQuotaWindow struct {
	UsedPercent        *int
	WindowDurationMins int
	ResetsAt           int64
}

// probeCodex 通过指定实例的应用服务器查询状态，避免向界面传递路径和原始错误。
func probeCodex(ctx context.Context, dir, home string) (agentHealth, error) {
	var health agentHealth
	_, err := agentTransport(withInstances(ctx, home, ""), agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
		var err error
		health, err = readCodexHealth(r, w)
		return "", err
	})
	if err != nil {
		if ctx.Err() != nil {
			return health, ctx.Err()
		}
		return health, errors.New("无法查询 Codex 登录状态")
	}
	return health, nil
}

// readCodexHealth 只查询账户和额度，额度查询失败时保留登录状态。
func readCodexHealth(r io.Reader, w io.Writer) (agentHealth, error) {
	c, err := connectCodex(r, w)
	if err != nil {
		return agentHealth{}, errors.New("无法连接 Codex 服务")
	}
	var result struct{ Account json.RawMessage }
	if err := c.request(2, "account/read", rpcFields{"refreshToken": false}, &result); err != nil {
		return agentHealth{}, errors.New("无法读取登录状态")
	}
	h := agentHealth{Login: "未登录", Quota: "额度暂不可用"}
	if string(result.Account) == "null" {
		return h, nil
	}
	var account struct{ Type, PlanType string }
	if json.Unmarshal(result.Account, &account) != nil || account.Type == "" {
		return agentHealth{}, errors.New("登录状态无效")
	}
	h.CheckedAt = time.Now().Unix()
	h.Plan = account.PlanType
	h.Login = "已登录"
	switch account.Type {
	case "chatgpt":
		h.Login = "已登录（ChatGPT）"
	case "apiKey":
		h.Login = "已登录（API 密钥）"
	}
	var limits struct {
		RateLimits struct{ Primary, Secondary *codexQuotaWindow }
	}
	if err := c.request(3, "account/rateLimits/read", nil, &limits); err != nil {
		return h, nil
	}
	var parts []string
	for i, window := range []*codexQuotaWindow{limits.RateLimits.Primary, limits.RateLimits.Secondary} {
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
		h.Windows = append(h.Windows, accountQuota{label, 100 - *window.UsedPercent, window.ResetsAt})
		part := fmt.Sprintf("%s剩余 %d%%", label, 100-*window.UsedPercent)
		if window.ResetsAt > 0 {
			part += "（" + time.Unix(window.ResetsAt, 0).Format("01-02 15:04") + " 重置）"
		}
		parts = append(parts, part)
	}
	if len(parts) > 0 {
		h.Quota = strings.Join(parts, " · ")
	}
	return h, nil
}

// loginCodex 由官方 CLI 打开浏览器，登录输出不传入界面或历史记录。
func loginCodex(ctx context.Context, dir, home string) error {
	ctx, cancel := context.WithTimeout(withInstances(ctx, home, ""), 5*time.Minute)
	defer cancel()
	_, err := agentTransport(ctx, []string{"codex.exe", "login"}, dir, false, func(r, w *os.File) (string, error) {
		w.Close()
		_, err := io.Copy(io.Discard, r)
		return "", err
	})
	return err
}
