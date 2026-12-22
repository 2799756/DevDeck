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

// agyAccount 记录登录身份指纹与本地偏好；快照状态由内存凭据库派生下发，不写入 agy-accounts.json。
type agyAccount struct {
	ID, Label, Model, Effort string
	HasSnapshot              bool
	SnapshotAt               int64
}

// agyAccountRecord 仅包含落盘到 agy-accounts.json 的公开字段，保证旧版配置完全兼容。
type agyAccountRecord struct {
	ID, Label, Model, Effort string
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
			return "", ctx.Err()
		}
		var exit *agentExitError
		if errors.As(err, &exit) && exit.code == 1 {
			return "", errAgyLogin
		}
		return "", fmt.Errorf("暂时无法确认 Antigravity 登录状态，请重试")
	}
	return agyIdentity(raw)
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
	var records []agyAccountRecord
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &records) != nil || len(records) > 64 {
		return nil, fmt.Errorf("Antigravity 账号设置读取失败，原文件已保留")
	}
	items := make([]agyAccount, 0, len(records))
	seen := map[string]bool{}
	for _, r := range records {
		p := agyAccount{ID: r.ID, Label: r.Label, Model: r.Model, Effort: r.Effort}
		if seen[p.ID] || !p.valid() {
			return nil, fmt.Errorf("Antigravity 账号设置无效，原文件已保留")
		}
		seen[p.ID] = true
		items = append(items, p)
	}
	return items, nil
}

// writeAgyAccounts 仅将公开字段原子写入 agy-accounts.json，避免落盘内存派生快照字段。
func writeAgyAccounts(file string, items []agyAccount) error {
	records := make([]agyAccountRecord, len(items))
	for i, item := range items {
		records[i] = agyAccountRecord{
			ID:     item.ID,
			Label:  item.Label,
			Model:  item.Model,
			Effort: item.Effort,
		}
	}
	return writeProfileJSON(file, records)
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

// ensureAgyAccount 为新保存快照的 Google 账号补建或更新名称，不清空已保存的模型偏好。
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
		if len(items) >= 64 {
			return fmt.Errorf("最多保存 64 组账号设置")
		}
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

// syncAgyAccounts 将内存凭据库中的快照只读元数据同步到下发给前端的账号列表。
func (p *workspacePacket) syncAgyAccounts(vault *agyVault) {
	if len(p.AgyAccounts) == 0 {
		return
	}
	items := slices.Clone(p.AgyAccounts)
	for i := range items {
		if vault != nil {
			items[i].HasSnapshot, items[i].SnapshotAt = vault.snapshotMeta(items[i].ID)
		} else {
			items[i].HasSnapshot = false
			items[i].SnapshotAt = 0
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
		a.HasSnapshot = false
		a.SnapshotAt = 0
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
				a.HasSnapshot, a.SnapshotAt = items[index].HasSnapshot, items[index].SnapshotAt
				items[index] = a
			} else if len(items) < 64 {
				items = append(items, a)
			} else {
				return fmt.Errorf("最多保存 64 组账号设置")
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
