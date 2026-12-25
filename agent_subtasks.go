package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const subtaskIDFloor = 4_000_000_000_000 // 与前端 Date.now() 编号空间完全隔离的子线程起始编号。

type subtaskTargetKey struct{}

// subtaskSpec 描述协作分派阶段为单个协作者生成的持久子线程规格。
type subtaskSpec struct {
	Agent   string
	Role    string
	SubTask string
	Prompt  string
}

// withSubtaskTarget 将持久子线程会话编号绑定到本次调用上下文，不改动 agentCall 签名。
func withSubtaskTarget(ctx context.Context, childID int) context.Context {
	if childID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, subtaskTargetKey{}, childID)
}

// subtaskTarget 读取当前调用绑定的持久子线程编号，未绑定时返回 0。
func subtaskTarget(ctx context.Context) int {
	id, _ := ctx.Value(subtaskTargetKey{}).(int)
	return id
}

var assignmentSeparator = regexp.MustCompile(`(?i)[；;。][ \t]*((?:claude(?: code)?|codex|antigravity|agy)[ \t]*[：:])`)

// delegatedAssignment 按独立标题拆分分派文本，避免向协作者转发其他人的任务。
func delegatedAssignment(agent string, names []string, task, fallback string) string {
	var lines []string
	owner := ""
	// 兼容一行多段、Markdown 标题以及列表格式。
	task = assignmentSeparator.ReplaceAllString(task, "\n$1")
	for _, raw := range strings.Split(task, "\n") {
		line := strings.TrimLeft(strings.TrimSpace(raw), "#*-+•>0123456789.、)）[]【】 ")
		for _, name := range names {
			aliases := []string{name}
			switch name {
			case "Claude Code":
				aliases = append(aliases, "Claude")
			case "Antigravity":
				aliases = append(aliases, "agy")
			}
			for _, alias := range aliases {
				if len(line) < len(alias) || !strings.EqualFold(line[:len(alias)], alias) {
					continue
				}
				tail := strings.TrimLeft(line[len(alias):], "* ]】")
				if tail != "" && !strings.HasPrefix(tail, "：") && !strings.HasPrefix(tail, ":") {
					continue
				}
				owner = name
				raw = strings.TrimLeft(tail, "：:* ")
				break
			}
		}
		if owner == agent {
			lines = append(lines, raw)
		}
	}
	body := strings.TrimSpace(strings.Join(lines, "\n"))
	if owner == "" && len(names) > 1 {
		// 无署名的公共任务只在不含其他助手名时可共用。
		common := true
		for _, name := range names {
			if strings.Contains(strings.ToLower(task), strings.ToLower(name)) {
				common = false
			}
		}
		if common {
			body = fallback + "。共同目标：" + strings.TrimSpace(task)
		}
	}
	if owner == "" && len(names) == 1 {
		body = strings.TrimSpace(task)
	}
	if body == "" {
		body = fallback
	}
	return truncateHeadTailBytes(body, 16000)
}

// familyRoot 返回会话所属家族的主会话编号（主会话返回自身 ID，子线程返回 ParentID）。
func (s *chatSession) familyRoot() int {
	if s == nil {
		return 0
	}
	if s.ParentID > 0 {
		return s.ParentID
	}
	return s.ID
}

// hasFamilyWriteBusy 检查同一主会话家族在同一目录中是否已有其他线程处于写入执行或排队状态。
func (store *chatStore) hasFamilyWriteBusy(s *chatSession, dir string) bool {
	if s == nil || dir == "" {
		return false
	}
	root := s.familyRoot()
	target := writeRoot(dir)
	for _, other := range store.items {
		if other == nil || other == s || other.familyRoot() != root {
			continue
		}
		if !other.Write || other.Dir == "" {
			continue
		}
		if !other.interrupted() && store.jobs[other.ID] == nil {
			continue
		}
		if writeRoot(other.Dir) == target {
			return true
		}
	}
	return false
}

// childSessions 返回指定主会话下的全部直属子线程。
func (store *chatStore) childSessions(parentID int) []*chatSession {
	if parentID <= 0 {
		return nil
	}
	var out []*chatSession
	for _, item := range store.items {
		if item.ParentID == parentID {
			out = append(out, item)
		}
	}
	return out
}

// nextSubtaskID 分配与前端时间戳编号不冲突且在内存与数据库中均唯一的子线程编号。
func (store *chatStore) nextSubtaskID() int {
	candidate := subtaskIDFloor
	for _, item := range store.items {
		if item.ID >= candidate {
			candidate = item.ID + 1
		}
	}
	for store.find(candidate) != nil || (store.file != "" && store.sessionExists(candidate)) {
		candidate++
	}
	return candidate
}

// createSubtasks 在主会话分派完成后创建真实持久子线程，并立即挂入主会话的 ActiveSubtasks。
func (store *chatStore) createSubtasks(parentID int, q agentRequest, specs []subtaskSpec) []int {
	parent := store.find(parentID)
	if parent == nil || len(specs) == 0 {
		return nil
	}
	now := time.Now().UnixMilli()
	ids := make([]int, 0, len(specs))
	for i, spec := range specs {
		childID := store.nextSubtaskID()
		status, progress := "等待中", "等待前序子线程"
		if q.parallel || i == 0 {
			status, progress = "进行中", "正在启动"
		}
		child := &chatSession{
			ID:           childID,
			ParentID:     parent.ID,
			SubTask:      spec.SubTask,
			Project:      parent.Project,
			Dir:          parent.Dir,
			WorktreeDir:  parent.WorktreeDir,
			ProjectRoot:  parent.ProjectRoot,
			Title:        spec.Agent + " · " + spec.SubTask,
			Lead:         spec.Agent,
			Status:       status,
			Progress:     progress,
			Model:        q.Model,
			Effort:       q.Effort,
			ClaudeModel:  q.ClaudeModel,
			ClaudeEffort: q.ClaudeEffort,
			AgyModel:     q.AgyModel,
			AgyEffort:    q.AgyEffort,
		}
		switch spec.Agent {
		case "Codex":
			if q.codex.Name != "" {
				child.Profile, child.ProfileKey = q.Profile, q.codex.binding()
			} else if parent.Profile != "" {
				child.Profile, child.ProfileKey = parent.Profile, parent.ProfileKey
			}
		case "Claude Code":
			if q.claude.Name != "" {
				child.ClaudeProfile, child.ClaudeKey = q.ClaudeProfile, q.claude.binding()
			} else if parent.ClaudeProfile != "" {
				child.ClaudeProfile, child.ClaudeKey = parent.ClaudeProfile, parent.ClaudeKey
			}
		case "Antigravity":
			if q.agyProfile != "" {
				child.AgyProfile = q.agyProfile
			} else if parent.AgyProfile != "" {
				child.AgyProfile = parent.AgyProfile
			}
		}
		child.append(chatMessage{
			Label:   "委派任务",
			Body:    spec.Prompt,
			User:    true,
			Context: true,
			At:      now,
		})
		child.saved = false
		store.items = append([]*chatSession{child}, store.items...)
		ids = append(ids, childID)
	}
	parent.ActiveSubtasks = slices.Clone(ids)
	parent.saved = false
	return ids
}

// syncSubtask 将子线程最新有效结论写入主对话并保留主对话原生线程，供主对话下一轮自动衔接。
func (store *chatStore) syncSubtask(cmd chatCommand, dirs map[string]string) error {
	child := store.find(cmd.ID)
	if child == nil || child.ParentID <= 0 {
		return fmt.Errorf("未找到对应的子线程")
	}
	if !child.belongsTo(dirs) {
		return fmt.Errorf("子线程已失效")
	}
	if child.interrupted() || store.jobs[child.ID] != nil {
		return fmt.Errorf("子线程仍在运行，请等待完成后再同步")
	}
	parent := store.find(child.ParentID)
	if parent == nil || !parent.belongsTo(dirs) {
		return fmt.Errorf("所属主会话不存在或已失效")
	}
	if parent.Status == "已归档" {
		return fmt.Errorf("主会话已归档，请先恢复后再同步")
	}
	if parent.interrupted() || store.jobs[parent.ID] != nil {
		return fmt.Errorf("主会话正在运行，请等待完成后再同步")
	}
	if err := store.ensureBody(child); err != nil {
		return err
	}
	if err := store.ensureBody(parent); err != nil {
		return err
	}
	var latest string
	for i := len(child.Messages) - 1; i >= 0; i-- {
		m := child.Messages[i]
		if m.Context && !m.User && strings.TrimSpace(m.Body) != "" {
			latest = strings.TrimSpace(m.Body)
			break
		}
	}
	if latest == "" {
		return fmt.Errorf("子线程尚无已完成的回复可同步")
	}
	body := strings.TrimSpace(cmd.Text)
	if body == "" {
		body = strings.TrimSpace(cmd.Request.Prompt)
	}
	if body == "" {
		body = latest
	}
	if len(body) > 16000 {
		body = truncateHeadTailBytes(body, 16000)
	}
	// 双击同步或重复提交同一结论时不再追加相同的上下文。
	for i := len(parent.Messages) - 1; i >= 0; i-- {
		m := parent.Messages[i]
		if m.Role == "subtask-sync" && slices.Contains(m.Subtasks, child.ID) {
			if m.Context && m.Body == body {
				return nil
			}
			break
		}
	}
	if parent.Thread != "" && parent.NativeProgress == nil {
		parent.NativeProgress = &nativeProgress{Seen: len(parent.Messages)}
	}
	parent.append(chatMessage{
		Role:     "subtask-sync",
		Done:     true,
		Label:    "子线程同步 · " + child.Lead,
		Body:     body,
		User:     false,
		Context:  true,
		Subtasks: []int{child.ID},
	})
	parent.saved = false
	return nil
}

// detachChildRef 删除单个子线程后，从主会话的活跃列表与历史消息引用中移除其编号。
func (store *chatStore) detachChildRef(parent *chatSession, childID int) {
	if parent == nil || childID <= 0 {
		return
	}
	changed := false
	if slices.Contains(parent.ActiveSubtasks, childID) {
		parent.ActiveSubtasks = slices.DeleteFunc(parent.ActiveSubtasks, func(id int) bool { return id == childID })
		changed = true
	}
	if store.ensureBody(parent) == nil {
		for i := range parent.Messages {
			if slices.Contains(parent.Messages[i].Subtasks, childID) {
				parent.Messages[i].Subtasks = slices.DeleteFunc(parent.Messages[i].Subtasks, func(id int) bool { return id == childID })
				changed = true
			}
		}
	}
	if changed {
		parent.saved = false
	}
}

// removeSessionRecord 从持久化存储和内存列表中移除单条会话记录。
func (store *chatStore) removeSessionRecord(s *chatSession) error {
	forgetAgent(s.ID)
	if store.file != "" {
		if err := store.deleteSession(s.ID); err != nil {
			return err
		}
	}
	for i, item := range store.items {
		if item == s {
			store.items = slices.Delete(store.items, i, i+1)
			break
		}
	}
	return nil
}

// stopAndDeleteSession 删除主会话时级联停止并清理全部子线程；删除子线程时保留主会话并清理引用。
func (store *chatStore) stopAndDeleteSession(s *chatSession, sendID int64) error {
	if store.jobs[s.ID] != nil || s.interrupted() || (s.Status != "已归档" && sendID != s.SendID) {
		return fmt.Errorf("会话正在执行或已更新，请停止任务后再删除")
	}
	if s.ParentID > 0 {
		parent := store.find(s.ParentID)
		if err := store.removeSessionRecord(s); err != nil {
			return err
		}
		store.detachChildRef(parent, s.ID)
		return nil
	}
	children := store.childSessions(s.ID)
	for _, c := range children {
		store.stop(c)
		delete(store.jobs, c.ID)
		if err := store.removeSessionRecord(c); err != nil {
			return err
		}
	}
	return store.removeSessionRecord(s)
}

// archiveCascade 归档或恢复主会话时同步级联所有子线程状态。
func (store *chatStore) archiveCascade(s *chatSession, action string) error {
	if store.jobs[s.ID] != nil || s.interrupted() {
		return fmt.Errorf("请先停止任务")
	}
	var children []*chatSession
	if s.ParentID == 0 {
		children = store.childSessions(s.ID)
		for _, c := range children {
			if store.jobs[c.ID] != nil || c.interrupted() {
				return fmt.Errorf("请先停止子线程任务")
			}
		}
	}
	applyOne := func(item *chatSession) {
		if action == "archive" && item.Status != "已归档" {
			forgetAgent(item.ID)
			item.suggestion = ""
			item.Previous, item.Status = item.Status, "已归档"
			item.saved = false
		}
		if action == "restore" && item.Status == "已归档" {
			item.Status = item.Previous
			if item.Status == "" {
				item.Status = "已完成"
			}
			item.Previous = ""
			item.saved = false
		}
	}
	applyOne(s)
	for _, c := range children {
		applyOne(c)
	}
	return nil
}

// relinkChildren 主会话重新关联项目时同步迁移子线程归属并清空原上下文。
func (store *chatStore) relinkChildren(parent *chatSession) {
	for _, c := range store.childSessions(parent.ID) {
		if store.ensureBody(c) == nil {
			for i := range c.Messages {
				c.Messages[i].Context = false
			}
		}
		c.Follows = nil
		c.Verification, c.testsPassed = nil, false
		c.Project, c.Dir = parent.Project, parent.Dir
		c.WorktreeDir, c.ProjectRoot, c.Parallel = "", "", nil
		c.Steps, c.PlanID, c.ForkOf = nil, "", 0
		c.Parked, c.NativeProgress = nil, nil
		c.Baseline, c.ClaudeCost = nil, nil
		forgetAgent(c.ID)
		c.Thread, c.Actual, c.Write = "", "", false
		c.saved = false
	}
}
