package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// agyAccount 仅记录登录身份指纹与本地偏好，不保存邮箱、令牌或登录输出。
type agyAccount struct {
	ID, Label, Model, Effort string
}

// agyIdentity 将官方登录回执转换为稳定标识，避免方案名称变化导致原会话失效。
func agyIdentity(status string) (string, error) {
	text, ok := strings.CutPrefix(strings.TrimSpace(status), "Signed in as ")
	if !ok || len(text) > 512 || strings.ContainsAny(text, "\r\n") {
		return "", fmt.Errorf("无法识别 agy 登录身份，请更新 CLI 后重新检测")
	}
	email, _, _ := strings.Cut(text, " ")
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" || strings.ContainsAny(domain, "@\t") {
		return "", fmt.Errorf("无法确认 Antigravity 账号，请检查官方登录状态")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte("agy:"+strings.ToLower(email)))), nil
}

// currentAgyAccount 非交互查询，显式配置的 Gemini 提供方不借用系统 Google 登录。
func currentAgyAccount(parent context.Context, dir string) (string, error) {
	root, err := agyRoot()
	if err != nil {
		return "", err
	}
	data, err := restrictedAgyPolicy(filepath.Join(root, "antigravity-cli"), "read")
	if err != nil {
		return "", err
	}
	var cfg agyPolicy
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", err
	}
	if cfg.ModelProvider == "gemini" {
		if os.Getenv("GEMINI_API_KEY") == "" {
			return "", fmt.Errorf("已配置 Gemini API，缺少 GEMINI_API_KEY")
		}
		return "gemini", nil
	}
	if cfg.ModelProvider != "" || strings.EqualFold(os.Getenv("AGY_ADC_AUTH"), "true") {
		return "custom", nil
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	raw, err := agentTransport(ctx, []string{"agy.exe", "login", "--status"}, dir, false, func(r, w *os.File) (string, error) {
		w.Close()
		data, err := io.ReadAll(io.LimitReader(r, 4097))
		if len(data) > 4096 {
			return "", fmt.Errorf("登录回执过长")
		}
		return string(data), err
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var exit *agentExitError
		if errors.As(err, &exit) && exit.code == 1 {
			return "", errAgyLogin
		}
		return "", fmt.Errorf("无法查询 Antigravity 登录，请确认 CLI 支持 login --status")
	}
	return agyIdentity(raw)
}

var errAgyLogin = errors.New("Antigravity 未登录，请在官方终端登录后刷新")

// usesAgy 覆盖独立调用、协作者和原生上下文维护。
func (q agentRequest) usesAgy() bool {
	return q.Lead == "Antigravity" || q.Helper == "Antigravity" || q.Second == "Antigravity"
}

// matchAgyAccount 同时校验排队时的身份、会话原有绑定和启动时的实际登录。
func matchAgyAccount(bound, current string) error {
	if bound != "" && current != "" && current != bound {
		return fmt.Errorf("Antigravity 登录账号已改变，请切回原账号或新建会话")
	}
	return nil
}

// agyBusy 切换共享登录前检查全部运行中、待审批和已排队的任务。
func (store *chatStore) agyBusy() bool {
	for _, job := range store.jobs {
		if job.agy {
			return true
		}
	}
	return slices.ContainsFunc(store.queue, func(q agentRequest) bool { return q.usesAgy() })
}

// loadAgyAccounts 与官方登录数据分开保存，不以损坏的配置覆盖已有偏好。
func loadAgyAccounts(file string) ([]agyAccount, error) {
	raw, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	var items []agyAccount
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &items) != nil || len(items) > 64 {
		return nil, fmt.Errorf("Antigravity 账号设置读取失败，原文件已保留")
	}
	seen := map[string]bool{}
	for _, p := range items {
		if seen[p.ID] || !p.valid() {
			return nil, fmt.Errorf("Antigravity 账号设置无效，原文件已保留")
		}
		seen[p.ID] = true
	}
	return items, nil
}

// valid 拒绝异常标识与不适合展示的账号设置。
func (p agyAccount) valid() bool {
	return (p.ID == "gemini" || p.ID == "custom" || len(p.ID) == 64 && strings.Trim(p.ID, "0123456789abcdef") == "") &&
		p.Label != "" && len(p.Label) <= 96 && !strings.ContainsAny(p.Label, "\r\n\x00") &&
		(p.Model == "" && p.Effort == "" || validSlug(p.Model) && slices.Contains([]string{"", "none", "low", "medium", "high", "xhigh", "max"}, p.Effort))
}

// changeAgyAccount 只有本次检测到的身份能保存新偏好，移除偏好不会退出或删除官方登录。
func (p *workspacePacket) changeAgyAccount(file string, a agyAccount, remove bool) error {
	if p.AgyProfileError != "" {
		return errors.New(p.AgyProfileError)
	}
	items := slices.Clone(p.AgyAccounts)
	index := slices.IndexFunc(items, func(item agyAccount) bool { return a.ID == item.ID })
	if remove {
		if index < 0 {
			return fmt.Errorf("账号设置已移除")
		}
		items = slices.Delete(items, index, index+1)
	} else {
		a.Label = strings.TrimSpace(a.Label)
		if !a.valid() || a.ID != p.AgyCurrent || p.AgyCatalog == nil {
			return fmt.Errorf("请刷新登录，核对账号名称后重试")
		}
		if a.Model != "" && (!slices.Contains(p.AgyCatalog.Models, a.Model) || a.Effort != "" && !slices.Contains(p.AgyCatalog.Efforts[a.Model], a.Effort)) {
			return fmt.Errorf("该账号不支持此模型或推理强度")
		}
		if index >= 0 {
			items[index] = a
		} else if len(items) < 64 {
			items = append(items, a)
		} else {
			return fmt.Errorf("最多保存 64 组账号设置")
		}
	}
	if err := writeProfileJSON(file, items); err != nil {
		return fmt.Errorf("保存 Antigravity 账号设置失败：%w", err)
	}
	p.AgyAccounts = items
	return nil
}
