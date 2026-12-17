package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// acpToolCall 的增量通知可能只有编号和状态，未上报的字段沿用原调用。
type acpToolCall struct {
	ToolCallID, Kind, Status, Title string
	Locations                       []struct{ Path string }
	Content                         []struct {
		Type, Path       string
		OldText, NewText *string
		Content          struct{ Type, Text string }
	}
	RawInput json.RawMessage
}

type acpTool struct {
	activity agentActivity
	preview  *fileApproval
}

// acpChange 去除首尾相同的整行，只生成供界面展示的前后对照，不作为撤销凭据。
func acpChange(path string, oldText, newText *string) reportedChange {
	c := reportedChange{Path: path}
	switch {
	case oldText == nil && newText != nil:
		c.Kind.Type, c.Diff = "add", *newText
	case oldText != nil && newText == nil:
		c.Kind.Type, c.Diff = "delete", *oldText
	case oldText != nil && newText != nil:
		c.Kind.Type = "update"
		if len(*oldText)+len(*newText) > 2<<20 {
			return c
		}
		before, after := slices.Collect(strings.Lines(*oldText)), slices.Collect(strings.Lines(*newText))
		start := 0
		for start < min(len(before), len(after)) && before[start] == after[start] {
			start++
		}
		before, after = before[start:], after[start:]
		for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
			before, after = before[:len(before)-1], after[:len(after)-1]
		}
		var diff strings.Builder
		fmt.Fprintf(&diff, "@@ -%d,%d +%d,%d @@\n", start+1, len(before), start+1, len(after))
		for i, group := range [][]string{before, after} {
			for _, line := range group {
				diff.WriteByte("-+"[i])
				diff.WriteString(line)
				if !strings.HasSuffix(line, "\n") {
					diff.WriteString("\n\\ No newline at end of file\n")
				}
			}
		}
		c.Diff = diff.String()
	}
	return c
}

// preview 复用现有文件路径、敏感信息和容量限制，只保留可审查的变更。
func (v acpToolCall) preview(dir string) *fileApproval {
	var changes []reportedChange
	total := 0
	for _, part := range v.Content {
		if part.Type == "diff" {
			total++
			// agy 完成编辑后可能把 C:\dir\file 写成 /C:/dir/file，仍须通过项目内路径检查。
			path := part.Path
			if strings.HasPrefix(path, "/") && len(filepath.VolumeName(path[1:])) == 2 && filepath.IsAbs(path[1:]) {
				path = path[1:]
			}
			if len(changes) < maxEditFiles && activityPath(dir, path) != "" {
				changes = append(changes, acpChange(path, part.OldText, part.NewText))
			}
		}
	}
	if total == 0 {
		return nil
	}
	return &fileApproval{Files: codexActivityFiles(dir, changes), Total: total}
}

// acpKind 将 ACP 工具类型映射到现有活动与空闲计时分类。
func acpKind(kind string) string {
	switch kind {
	case "read", "search":
		return kind
	case "execute":
		return "command"
	case "edit", "delete", "move":
		return "edit"
	case "think":
		return "stage"
	default:
		return "tool"
	}
}

// toolUpdate 以服务端工具编号关联更新，界面使用本地唯一编号，隔离协作阶段。
func (t *acpTurn) toolUpdate(v acpToolCall) error {
	if v.ToolCallID == "" || len(v.ToolCallID) > 512 {
		return fmt.Errorf("Antigravity ACP 工具编号无效")
	}
	tool := t.tools[v.ToolCallID]
	if tool == nil {
		if len(t.tools) >= 256 {
			return fmt.Errorf("Antigravity 并行工具调用过多")
		}
		tool = &acpTool{activity: beginActivity(id(), acpKind(v.Kind), "Antigravity 工具")}
		t.tools[v.ToolCallID] = tool
	}
	a := &tool.activity
	if v.Kind != "" {
		a.Kind = acpKind(v.Kind)
	}
	if v.Title != "" {
		a.Title = activityText(v.Title, 256)
	}
	if a.Kind == "stage" {
		a.Title = "模型推理处理"
	}
	if p := v.preview(t.dir); p != nil {
		tool.preview = p
		a.Kind = "edit"
	}
	if a.Kind == "command" {
		for _, part := range v.Content {
			if part.Type == "content" && part.Content.Type == "text" {
				a.Detail = commandTail(part.Content.Text)
			}
		}
	}
	if v.Status == "completed" || v.Status == "failed" {
		delete(t.tools, v.ToolCallID)
		done := a.finish(nil)
		if v.Status == "failed" {
			done.Status = "failed"
		} else if tool.preview != nil {
			done.Files = tool.preview.Files
			var paths []string
			for _, file := range done.Files {
				paths = append(paths, file.Path)
			}
			if len(paths) > 0 {
				t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", edited: paths})
			}
		}
		t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: done})
		return nil
	}
	snapshot := *a
	t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", Activity: a.Title, ActivityItem: &snapshot})
	return nil
}

type acpPermission struct {
	id            json.RawMessage
	allow, reject string
	detail        string
	preview       *fileApproval
	activity      agentActivity
}

// permission 只将本轮主 Agent 的一次性授权交给用户，拒绝越权、跨会话和持久授权。
func (t *acpTurn) permission(f acpFrame) *acpPermission {
	var req struct {
		SessionID string
		ToolCall  acpToolCall
		Options   []struct{ OptionID, Kind string }
	}
	if !t.q.Write || t.q.Lead != "Antigravity" || t.q.Plan || t.q.Compact ||
		json.Unmarshal(f.Params, &req) != nil || req.SessionID != t.session || req.ToolCall.ToolCallID == "" {
		return nil
	}
	p := &acpPermission{id: f.ID}
	seen := make(map[string]bool)
	for _, opt := range req.Options {
		if opt.OptionID == "" || len(opt.OptionID) > 256 || seen[opt.OptionID] {
			return nil
		}
		seen[opt.OptionID] = true
		switch opt.Kind {
		case "allow_once":
			p.allow = opt.OptionID
		case "reject_once":
			p.reject = opt.OptionID
		}
	}
	if p.allow == "" {
		return nil
	}
	v := req.ToolCall
	p.preview = v.preview(t.dir)
	if tool := t.tools[v.ToolCallID]; tool != nil {
		if v.Title == "" {
			v.Title = tool.activity.Title
		}
		if p.preview == nil {
			p.preview = tool.preview
		}
	}
	if p.preview == nil && acpKind(v.Kind) == "edit" {
		p.preview = &fileApproval{Total: len(v.Locations)}
	}
	var input struct{ Command, CommandLine, FilePath string }
	_ = json.Unmarshal(v.RawInput, &input)
	detail := []string{v.Title}
	for _, field := range []string{input.Command, input.CommandLine, input.FilePath} {
		if field != "" && field != v.Title {
			detail = append(detail, field)
		}
	}
	for _, l := range v.Locations {
		if l.Path != "" && len(detail) < 16 {
			detail = append(detail, l.Path)
		}
	}
	p.detail = activityText(strings.Join(detail, "\n"), 2048)
	if p.detail == "" {
		return nil
	}
	p.activity = beginActivity(id(), "approval", "Antigravity 请求授权")
	p.activity.Status = "waiting"
	return p
}

// show 同一时刻只展示一个确认框，复用工作台的审批编号和超时暂停逻辑。
func (p *acpPermission) show(t *acpTurn) {
	t.flush()
	t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", Approval: p.detail,
		Interaction: &codexInteraction{FileChange: p.preview}, ActivityItem: &p.activity})
}

// respond 仅在明确接受时允许本次操作，其余决定统一拒绝或取消。
func (p *acpPermission) respond(c *acpClient, t *acpTurn, choice string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	option := p.reject
	if choice == "accept" {
		option = p.allow
	}
	if err := c.replyPermission(p.id, option); err != nil {
		return fmt.Errorf("回复 ACP 审批失败：%w", err)
	}
	done := p.activity.finish(nil)
	if choice != "accept" {
		t.declined = true
		done.Status = "failed"
	}
	t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: done})
	return nil
}
