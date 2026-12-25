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

// agyAccount 保存公开偏好，登录状态只从独立账号目录派生。
type agyAccount struct {
	ID, Label, Model, Effort string
	Default                  bool `json:"Default,omitempty"`
	SignedIn                 bool `json:"SignedIn,omitempty"`
}

// isAgyGoogleID 校验账号标识是否为 64 位小写十六进制 Google OAuth 指纹（排除 gemini/custom/空）。
func isAgyGoogleID(id string) bool {
	return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == ""
}

// agyIdentity 将官方登录回执转换为稳定标识，避免方案名称变化导致原会话失效。
func agyIdentity(status string) (string, error) {
	text, ok := strings.CutPrefix(strings.TrimSpace(status), "Signed in as ")
	if !ok || len(text) > 512 || strings.ContainsAny(text, "\r\n") {
		return "", fmt.Errorf("无法识别 Antigravity 账号，请刷新后重试")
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
	if home := agyContextHome(parent); home != "" {
		path, err := profileToken(home, false)
		if err != nil {
			return "", errAgyLogin
		}
		if _, err := os.Stat(path); err != nil {
			return "", errAgyLogin
		}
		return verifyAgyProfile(parent, dir, agyGoogleStatus)
	}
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
	return "", errAgyLogin
}

// agyGoogleStatus 仅查询指定子进程环境中的官方 Google 登录身份。
func agyGoogleStatus(parent context.Context, dir string) (string, error) {
	id, _, err := agyLoginDetails(parent, dir)
	return id, err
}

// agyLoginDetails 只向账号管理返回经校验的邮箱，不记录原始登录回执。
func agyLoginDetails(parent context.Context, dir string) (string, string, error) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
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
			return "", "", ctx.Err()
		}
		var exit *agentExitError
		if errors.As(err, &exit) && exit.code == 1 {
			return "", "", errAgyLogin
		}
		return "", "", fmt.Errorf("暂时无法确认 Antigravity 登录状态，请重试")
	}
	id, err := agyIdentity(raw)
	if err != nil {
		return "", "", err
	}
	email, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(raw), "Signed in as "), " ")
	return id, email, nil
}

var errAgyLogin = errors.New("请先登录 Antigravity")

// usesAgy 覆盖独立调用、协作者和原生上下文维护。
func (q agentRequest) usesAgy() bool {
	return q.Lead == "Antigravity" || q.Helper == "Antigravity" || q.Second == "Antigravity"
}

// canReuseAgyLogin 只有直接续接已绑定的单人会话才允许延后登录检查。
func (q agentRequest) canReuseAgyLogin() bool {
	return q.Lead == "Antigravity" && q.Helper == "" && q.Second == "" && !q.Compact &&
		!q.waited && q.Thread != "" && q.agyProfile != ""
}

// matchAgyAccount 同时校验排队时的身份、会话原有绑定和启动时的实际登录。
func matchAgyAccount(bound, current string) error {
	if bound != "" && current != "" && current != bound {
		return fmt.Errorf("Antigravity 登录账号已改变，请切回原账号或新建会话")
	}
	return nil
}

// loadAgyAccounts 与官方登录数据分开保存，不以损坏的配置覆盖已有偏好。
func loadAgyAccounts(file string) ([]agyAccount, error) {
	raw, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	var records []agyAccount
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &records) != nil {
		return nil, fmt.Errorf("Antigravity 账号设置读取失败，原文件已保留")
	}
	items := make([]agyAccount, 0, len(records))
	seen := map[string]bool{}
	for _, r := range records {
		p := r
		p.SignedIn = false
		if home := agyProfileHome(filepath.Dir(file), p.ID); home != "" {
			if path, e := profileToken(home, false); e == nil {
				if info, e := os.Stat(path); e == nil && info.Size() > 0 && info.Size() <= agyMaxCredBlobBytes {
					p.SignedIn = true
				}
			}
		}
		if seen[p.ID] || !p.valid() {
			return nil, fmt.Errorf("Antigravity 账号设置无效，原文件已保留")
		}
		seen[p.ID] = true
		items = append(items, p)
	}
	return items, nil
}

// writeAgyAccounts 只持久化公开偏好，绝不将登录文件或运行状态写入账号清单。
func writeAgyAccounts(file string, items []agyAccount) error {
	records := slices.Clone(items)
	for i := range records {
		records[i].SignedIn = false
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return fmt.Errorf("编码 Antigravity 账号设置失败：%w", err)
	}
	if len(data) > 1<<20 {
		return fmt.Errorf("Antigravity 账号设置过大")
	}
	return atomicWrite(file, data)
}

// valid 拒绝异常标识与不适合展示的账号设置。
func (p agyAccount) valid() bool {
	return (p.ID == "gemini" || p.ID == "custom" || isAgyGoogleID(p.ID)) &&
		p.Label != "" && len(p.Label) <= 96 && !strings.ContainsAny(p.Label, "\r\n\x00") &&
		(p.Model == "" && p.Effort == "" || validSlug(p.Model) && slices.Contains([]string{"", "none", "low", "medium", "high", "xhigh", "max"}, p.Effort))
}

// nextAgyAccountLabel 为未指定名称的新 Google 账号生成不重复的默认名称。
func nextAgyAccountLabel(items []agyAccount) string {
	used := make(map[string]bool, len(items))
	for _, item := range items {
		used[strings.TrimSpace(item.Label)] = true
	}
	for n := 1; ; n++ {
		label := fmt.Sprintf("Google 账号 %d", n)
		if !used[label] {
			return label
		}
	}
}

// ensureAgyAccount 为新登录的 Google 账号补建或更新名称，不清空已保存的模型偏好。
func (p *workspacePacket) ensureAgyAccount(file, id, label string) error {
	if p.AgyProfileError != "" {
		return errors.New(p.AgyProfileError)
	}
	if !isAgyGoogleID(id) {
		return fmt.Errorf("仅支持保存 Google OAuth 登录账号")
	}
	label = strings.TrimSpace(label)
	if len(label) > 96 || strings.ContainsAny(label, "\r\n\x00") {
		return fmt.Errorf("账号名称无效，请核对后重试")
	}
	items := slices.Clone(p.AgyAccounts)
	index := slices.IndexFunc(items, func(item agyAccount) bool { return item.ID == id })
	if index >= 0 {
		if label == "" || items[index].Label == label {
			return nil
		}
		items[index].Label = label
	} else {
		if label == "" {
			label = nextAgyAccountLabel(items)
		}
		items = append(items, agyAccount{ID: id, Label: label})
	}
	if err := writeAgyAccounts(file, items); err != nil {
		return fmt.Errorf("保存 Antigravity 账号设置失败：%w", err)
	}
	p.AgyAccounts = items
	return nil
}

// selectAgyDefault 持久化默认账号，已绑定的会话仍使用原账号。
func (p *workspacePacket) selectAgyDefault(file, id string) error {
	items := slices.Clone(p.AgyAccounts)
	found := false
	for i := range items {
		items[i].Default = items[i].ID == id
		if items[i].Default {
			items[i].SignedIn = true
			found = true
		}
	}
	if !found {
		return errAgyLogin
	}
	if err := writeAgyAccounts(file, items); err != nil {
		return err
	}
	p.AgyAccounts = items
	return nil
}

// agySignedIn 判断历史会话能否使用自己的账号继续发送。
func (p *workspacePacket) agySignedIn(id string) bool {
	return isAgyGoogleID(id) && slices.ContainsFunc(p.AgyAccounts, func(a agyAccount) bool { return a.ID == id && a.SignedIn })
}

// resolveAgyAccount 优先绑定原会话，显式换号和新会话固定使用发送时选中的账号。
func (p *workspacePacket) resolveAgyAccount(session *chatSession, requested string, switching bool) (string, error) {
	id := requested
	if session != nil && !switching && session.AgyProfile != "" {
		id = session.AgyProfile
	}
	if id == "" {
		id = p.AgyCurrent
	}
	if p.agySignedIn(id) || id == p.AgyCurrent && (id == "gemini" || id == "custom") {
		return id, nil
	}
	return "", errAgyLogin
}

// markAgySignedOut 仅标记已确认失效的账号，网络故障不清空其他登录。
func (p *workspacePacket) markAgySignedOut(id string) {
	items := slices.Clone(p.AgyAccounts)
	for i := range items {
		if items[i].ID == id {
			items[i].SignedIn = false
		}
	}
	p.AgyAccounts = items
}

// changeAgyAccount 活跃账号可保存名称与模型偏好，非活跃已保存账号仅允许改名并保留原模型偏好。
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
		a.Model = strings.TrimSpace(a.Model)
		a.Effort = strings.TrimSpace(a.Effort)
		a.SignedIn = false
		a.Default = false
		if !a.valid() {
			return fmt.Errorf("请刷新登录，核对账号名称后重试")
		}
		if a.ID == p.AgyCurrent {
			if a.Model != "" || a.Effort != "" {
				if p.AgyCatalog == nil {
					return fmt.Errorf("请刷新登录，核对账号名称后重试")
				}
				if !slices.Contains(p.AgyCatalog.Models, a.Model) || a.Effort != "" && !slices.Contains(p.AgyCatalog.Efforts[a.Model], a.Effort) {
					return fmt.Errorf("该账号不支持此模型或推理强度")
				}
			}
			if index >= 0 {
				a.SignedIn, a.Default = items[index].SignedIn, items[index].Default
				items[index] = a
			} else {
				items = append(items, a)
			}
		} else {
			if index < 0 {
				return fmt.Errorf("请刷新登录，核对账号名称后重试")
			}
			existing := items[index]
			if (a.Model != "" && a.Model != existing.Model) || (a.Effort != "" && a.Effort != existing.Effort) {
				return fmt.Errorf("请切换为此账号后再修改默认模型或推理强度")
			}
			existing.Label = a.Label
			items[index] = existing
		}
	}
	if err := writeAgyAccounts(file, items); err != nil {
		return fmt.Errorf("保存 Antigravity 账号设置失败：%w", err)
	}
	p.AgyAccounts = items
	return nil
}
