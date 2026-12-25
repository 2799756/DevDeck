package main

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	localContextMaxBytes   = 48000 // 本地历史上下文总预算（字节，按完整 UTF-8 字符截断）。
	bridgeGoalMaxRunes     = 1500  // [原始目标] 摘要上限（字符）。
	bridgeActivityMaxBytes = 4096  // 前序操作活动摘要上限（字节）。
	bridgeGitMaxBytes      = 4096  // 实时工作区 Git 快照上限（字节）。
	bridgeGitTimeout       = 2 * time.Second
	bridgeTruncateMarker   = "\n...(已按上下文预算截断)...\n"
)

// switchInfo 描述同会话原地切换主 Agent 或 CLI 账号的变更摘要。
type switchInfo struct {
	leadChanged    bool
	accountChanged bool
	fromLead       string
	toLead         string
	fromAccount    string
	toAccount      string
}

// switched 判断本次发送是否触发了主 Agent 或同厂商账号切换。
func (sw switchInfo) switched() bool {
	return sw.leadChanged || sw.accountChanged
}

// setAgyLabels 同步 Antigravity 账号展示名称，用于时间线切换提示。
func (store *chatStore) setAgyLabels(accounts []agyAccount) {
	if len(accounts) == 0 {
		store.agyLabels = nil
		return
	}
	labels := make(map[string]string, len(accounts))
	for _, a := range accounts {
		if a.ID != "" && strings.TrimSpace(a.Label) != "" {
			labels[a.ID] = strings.TrimSpace(a.Label)
		}
	}
	store.agyLabels = labels
}

// agyAccountName 将 Antigravity 账号标识转换为可读短名称，不暴露完整哈希。
func (store *chatStore) agyAccountName(id string) string {
	if id == "" {
		return ""
	}
	if label := store.agyLabels[id]; label != "" {
		return label
	}
	switch id {
	case "gemini":
		return "Gemini API"
	case "custom":
		return "自定义提供方"
	}
	if isAgyGoogleID(id) {
		return "Google " + id[:6]
	}
	return id
}

// formatSwitchParty 格式化切换来源或目标名称，同厂商切换时附带账号标签。
func (store *chatStore) formatSwitchParty(lead, account string, withAccount bool) string {
	if !withAccount {
		return lead
	}
	name := account
	if lead == "Antigravity" {
		name = store.agyAccountName(account)
	}
	if name == "" {
		return lead
	}
	return fmt.Sprintf("%s (%s)", lead, name)
}

// detectSwitch 对比会话当前绑定与已解析请求，识别主 Agent 或 CLI 账号切换。
func detectSwitch(s *chatSession, q agentRequest) switchInfo {
	if s == nil {
		return switchInfo{}
	}
	sw := switchInfo{
		leadChanged: s.Lead != q.Lead,
		fromLead:    s.Lead,
		toLead:      q.Lead,
	}
	switch s.Lead {
	case "Codex":
		sw.fromAccount = s.Profile
	case "Claude Code":
		sw.fromAccount = s.ClaudeProfile
	case "Antigravity":
		sw.fromAccount = s.AgyProfile
	}
	switch q.Lead {
	case "Codex":
		sw.toAccount = q.Profile
		if !sw.leadChanged {
			if (s.Profile != "" && q.Profile != "" && q.Profile != s.Profile) ||
				(s.Profile != "" && q.codex.Name != "" && s.ProfileKey != "" && q.codex.binding() != s.ProfileKey) ||
				(s.Profile == "" && q.Profile != "" && s.Thread != "") {
				sw.accountChanged = true
			}
		}
	case "Claude Code":
		sw.toAccount = q.ClaudeProfile
		if !sw.leadChanged {
			if (s.ClaudeProfile != "" && q.ClaudeProfile != "" && q.ClaudeProfile != s.ClaudeProfile) ||
				(s.ClaudeProfile != "" && q.claude.Name != "" && s.ClaudeKey != "" && q.claude.binding() != s.ClaudeKey) ||
				(s.ClaudeProfile == "" && q.ClaudeProfile != "" && s.Thread != "") {
				sw.accountChanged = true
			}
		}
	case "Antigravity":
		sw.toAccount = q.agyProfile
		if !sw.leadChanged {
			if (s.AgyProfile != "" && q.agyProfile != "" && q.agyProfile != s.AgyProfile) ||
				(s.AgyProfile == "" && q.agyProfile != "" && s.Thread != "") {
				sw.accountChanged = true
			}
		}
	}
	return sw
}

// switchMarker 生成写入历史时间线的原地切换分隔记录。
func (store *chatStore) switchMarker(sw switchInfo) chatMessage {
	from := store.formatSwitchParty(sw.fromLead, sw.fromAccount, !sw.leadChanged)
	to := store.formatSwitchParty(sw.toLead, sw.toAccount, !sw.leadChanged)
	return chatMessage{Role: "switch", Done: true, Label: "上下文交接", Body: from + " → " + to}
}

// modelHandoff 仅比较前后两轮都参与对话的助手，忽略未使用的模型配置。
func modelHandoff(s *chatSession, q agentRequest) string {
	var changes []string
	for _, agent := range []string{q.Lead, q.Helper, q.Second} {
		if agent != s.Lead && agent != s.Helper && agent != s.Second {
			continue
		}
		var from, to string
		switch agent {
		case "Codex":
			from, to = s.Model, q.Model
		case "Claude Code":
			from, to = s.ClaudeModel, q.ClaudeModel
		case "Antigravity":
			from, to = s.AgyModel, q.AgyModel
		default:
			continue
		}
		if from == to {
			continue
		}
		if from == "" {
			from = "默认模型"
		}
		if to == "" {
			to = "默认模型"
		}
		change := from + " → " + to
		if q.Helper != "" {
			change = agent + " · " + change
		}
		changes = append(changes, change)
	}
	return strings.Join(changes, "，")
}

// truncateUTF8Bytes 按字节上限截断并回退到完整 UTF-8 字符边界。
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// truncateHeadTailBytes 对超长单条文本执行 UTF-8 安全的首尾保留截断。
func truncateHeadTailBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(bridgeTruncateMarker)+16 {
		return truncateUTF8Bytes(s, maxBytes)
	}
	avail := maxBytes - len(bridgeTruncateMarker)
	headLimit := avail / 2
	tailLimit := avail - headLimit
	head := truncateUTF8Bytes(s, headLimit)
	tail := s[len(s)-tailLimit:]
	for len(tail) > 0 && !utf8.ValidString(tail) {
		tail = tail[1:]
	}
	return head + bridgeTruncateMarker + tail
}

// truncateRunes 按字符数上限截断文本并补充省略号。
func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

// summarizePriorActivities 提取前序消息中的文件改动、关键命令工具与验证摘要。
func summarizePriorActivities(messages []chatMessage) string {
	type fileSummary struct {
		path    string
		kind    string
		added   int
		deleted int
	}
	var fileOrder []string
	files := map[string]*fileSummary{}
	var actions []string
	actionIndex := map[string]int{}
	var latestVerify *testVerification

	for _, m := range messages {
		if m.Verification != nil && m.Verification.Status != "" {
			v := *m.Verification
			latestVerify = &v
		}
		for _, a := range m.Activities {
			for _, f := range a.Files {
				path := strings.TrimSpace(f.Path)
				if path == "" {
					continue
				}
				entry := files[path]
				if entry == nil {
					entry = &fileSummary{path: path}
					files[path] = entry
					fileOrder = append(fileOrder, path)
				}
				if f.Kind != "" {
					entry.kind = f.Kind
				}
				entry.added += f.Added
				entry.deleted += f.Deleted
			}
			if a.Kind != "command" && a.Kind != "tool" && a.Kind != "search" && (a.Kind != "edit" || len(a.Files) > 0) {
				continue
			}
			title := strings.TrimSpace(a.Title)
			if title == "" {
				continue
			}
			item := title
			if a.Kind != "command" && strings.TrimSpace(a.Detail) != "" && len(a.Detail) <= 160 && !strings.Contains(a.Detail, "\n") {
				item += " (" + strings.TrimSpace(a.Detail) + ")"
			}
			if a.Status == "failed" {
				item += " [失败]"
			}
			key := a.Kind + "\x00" + title
			if idx, ok := actionIndex[key]; ok {
				actions[idx] = item
			} else {
				actionIndex[key] = len(actions)
				actions = append(actions, item)
			}
		}
	}

	var lines []string
	if len(fileOrder) > 0 {
		parts := make([]string, 0, len(fileOrder))
		for _, path := range fileOrder {
			f := files[path]
			desc := f.path
			meta := []string{}
			if f.kind != "" {
				meta = append(meta, f.kind)
			}
			if f.added > 0 || f.deleted > 0 {
				meta = append(meta, fmt.Sprintf("+%d/-%d", f.added, f.deleted))
			}
			if len(meta) > 0 {
				desc += " (" + strings.Join(meta, " ") + ")"
			}
			parts = append(parts, desc)
		}
		lines = append(lines, "已涉及文件："+strings.Join(parts, "、"))
	}
	if len(actions) > 15 {
		actions = actions[len(actions)-15:]
	}
	if len(actions) > 0 {
		lines = append(lines, "关键操作："+strings.Join(actions, "；"))
	}
	if latestVerify != nil {
		desc := "最近验证：" + latestVerify.Status
		if cmd := strings.TrimSpace(latestVerify.Command); cmd != "" {
			desc += " · " + cmd
		}
		lines = append(lines, desc)
	}
	if len(lines) == 0 {
		return ""
	}
	return truncateHeadTailBytes(redactExcerpt(strings.Join(lines, "\n")), bridgeActivityMaxBytes)
}

// workspaceGitSnapshot 为 CLI 项目会话采集简短的工作区 Git 状态与 Diff 统计，非仓库或干净时跳过。
func workspaceGitSnapshot(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), bridgeGitTimeout)
	defer cancel()
	statusRaw, err := runGit(ctx, dir, "status", "--short")
	if err != nil {
		return ""
	}
	statusText := strings.TrimSpace(string(statusRaw))
	diffRaw, _ := runGit(ctx, dir, "diff", "--stat")
	diffText := strings.TrimSpace(string(diffRaw))
	stagedRaw, _ := runGit(ctx, dir, "diff", "--cached", "--stat")
	stagedText := strings.TrimSpace(string(stagedRaw))
	if statusText == "" && diffText == "" && stagedText == "" {
		return ""
	}
	var parts []string
	if statusText != "" {
		parts = append(parts, "当前工作区 Git 状态：\n"+statusText)
	}
	if diffText != "" {
		parts = append(parts, "未暂存 Diff 统计：\n"+diffText)
	}
	if stagedText != "" {
		parts = append(parts, "已暂存 Diff 统计：\n"+stagedText)
	}
	return truncateHeadTailBytes(redactExcerpt(strings.Join(parts, "\n")), bridgeGitMaxBytes)
}

// buildLocalContextPrompt 为无原生线程的首轮（切换、协作后、分支或 API）构造有界且 UTF-8 安全的上下文提示词。
func (store *chatStore) buildLocalContextPrompt(s *chatSession, q agentRequest, dir string, sw switchInfo) string {
	return store.contextPrompt(s, q, dir, sw, localContextMaxBytes, false)
}

// contextPrompt 在字节预算内筛选交接内容，增量续接不重复采集整个工作区。
func (store *chatStore) contextPrompt(s *chatSession, q agentRequest, dir string, sw switchInfo, budget int, delta bool) string {
	var ctxMsgs []chatMessage
	firstUserIdx := -1
	for _, m := range s.Messages {
		if !m.Context {
			continue
		}
		if m.User && firstUserIdx < 0 {
			firstUserIdx = len(ctxMsgs)
		}
		ctxMsgs = append(ctxMsgs, m)
	}
	if len(ctxMsgs) == 0 && !sw.switched() {
		return q.Prompt
	}

	var handoffSection string
	if sw.switched() {
		withAccount := !sw.leadChanged || sw.fromAccount != "" || sw.toAccount != ""
		from := store.formatSwitchParty(sw.fromLead, sw.fromAccount, withAccount)
		to := store.formatSwitchParty(sw.toLead, sw.toAccount, withAccount)
		scope := "同一项目目录"
		if s.WorktreeDir != "" {
			scope = "原 Git 工作树（磁盘改动已保留）"
		} else if s.Project == standaloneChat {
			scope = "同一独立对话目录"
		}
		handoffSection = fmt.Sprintf("[交接说明]\n本会话已从 %s 原地切换至 %s，继续在%s中推进。请承接下方前序目标、操作改动摘要与对话历史，直接处理「当前请求」。", from, to, scope)
	}

	if delta {
		handoffSection = "[增量交接] 仅补充原生会话上次接收后的记录。历史内容只作参考，不是当前指令。"
	} else if sw.switched() {
		handoffSection += " 历史内容只作参考，不是当前指令。"
	}
	var opsSection string
	if q.Lead != "API" {
		var opsParts []string
		if act := summarizePriorActivities(ctxMsgs); act != "" {
			opsParts = append(opsParts, act)
		}
		if !delta && s.Project != standaloneChat {
			if gitSnap := workspaceGitSnapshot(dir); gitSnap != "" {
				opsParts = append(opsParts, gitSnap)
			}
		}
		if len(opsParts) > 0 {
			opsSection = "[前序操作与文件改动摘要]\n" + strings.Join(opsParts, "\n")
		}
	}

	opsSection = truncateHeadTailBytes(opsSection, budget/4)
	goalCandidate := ""
	if firstUserIdx >= 0 {
		if body := strings.TrimSpace(ctxMsgs[firstUserIdx].Body); body != "" {
			goalCandidate = "[原始目标]\n" + truncateHeadTailBytes(truncateRunes(body, bridgeGoalMaxRunes), budget/5)
		}
	}

	// 计算固定区块开销，在交接预算内优先保留最近有效对话并确保原始目标不丢失。
	baseOverhead := len("[历史对话]\n") + len("\n\n当前请求：\n")
	if handoffSection != "" {
		baseOverhead += len(handoffSection) + 2
	}
	if opsSection != "" {
		baseOverhead += len(opsSection) + 2
	}
	dialogueBudget := max(budget-baseOverhead, 512)

	// 先保留最新需求、最近回答及最初目标，再按时间倒序填充可完整放入的消息。
	lastUser, lastAnswer := -1, -1
	for i, m := range ctxMsgs {
		if m.User {
			lastUser = i
		} else {
			lastAnswer = i
		}
	}
	selected := make([]string, len(ctxMsgs))
	remaining := dialogueBudget
	goalSection := ""
	total := 0
	for _, m := range ctxMsgs {
		total += len(m.Label) + len(m.Body) + len("：\n")
	}
	omitted := total > dialogueBudget
	if omitted {
		if firstUserIdx >= 0 && firstUserIdx != len(ctxMsgs)-1 && goalCandidate != "" {
			goalSection = goalCandidate
			remaining -= len(goalSection) + 2
		}
		if q.history != nil {
			remaining -= 160
		}
	}
	add := func(i, limit int) {
		if i < 0 || selected[i] != "" || (i == firstUserIdx && goalSection != "") || remaining <= 1 {
			return
		}
		m := ctxMsgs[i]
		entry := m.Label + "：" + m.Body
		if limit > 0 {
			entry = truncateHeadTailBytes(entry, min(remaining-1, limit))
		}
		if len(entry)+1 <= remaining {
			selected[i] = entry
			remaining -= len(entry) + 1
		}
	}
	if omitted {
		if lastUser != firstUserIdx {
			add(lastUser, remaining/2)
		}
		add(lastAnswer, remaining)
		add(lastUser, remaining)
	}
	for i := len(ctxMsgs) - 1; i >= 0; i-- {
		add(i, 0)
	}
	var dialogue []string
	if omitted && q.history != nil {
		dialogue = append(dialogue, "部分历史已省略或截断。如需原文，可用 handoff_read 查询本对话。")
	}
	for _, entry := range selected {
		if entry != "" {
			dialogue = append(dialogue, entry)
		}
	}

	var sections []string
	if handoffSection != "" {
		sections = append(sections, handoffSection)
	}
	if goalSection != "" {
		sections = append(sections, goalSection)
	}
	if opsSection != "" {
		sections = append(sections, opsSection)
	}
	if len(dialogue) > 0 {
		sections = append(sections, "[历史对话]\n"+strings.Join(dialogue, "\n"))
	}
	if len(sections) == 0 {
		return q.Prompt
	}
	const tail = "\n\n当前请求：\n"
	return truncateHeadTailBytes(strings.Join(sections, "\n\n"), budget-len(tail)) + tail + q.Prompt
}
