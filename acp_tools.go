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
	ToolCallID, Kind, Status, Title, Name string
	Locations                             []struct{ Path string }
	Content                               []struct {
		Type, Path       string
		OldText, NewText *string
		Content          struct{ Type, Text string }
	}
	RawInput, Args, RawOutput json.RawMessage
}

type acpTool struct {
	activity     agentActivity
	preview      *fileApproval
	name         string
	input        json.RawMessage
	exitCode     *int
	command, cwd string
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
		oldLine, newLine := start+1, start+1
		if len(before) == 0 {
			oldLine = start
		}
		if len(after) == 0 {
			newLine = start
		}
		fmt.Fprintf(&diff, "@@ -%d,%d +%d,%d @@\n", oldLine, len(before), newLine, len(after))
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

// acpPath 兼容 agy 返回的 /C:/dir/file，路径仍须通过项目内检查。
func acpPath(path string) string {
	if strings.HasPrefix(path, "/") && len(filepath.VolumeName(path[1:])) == 2 && filepath.IsAbs(path[1:]) {
		return path[1:]
	}
	return path
}

// preview 仅从成功终帧提取完整文本凭据，授权预览不计入已执行变更。
func (v acpToolCall) preview(dir string, report func([]reportedChange)) *fileApproval {
	var changes []reportedChange
	var write struct {
		Path    string
		Content *string
		Append  bool
	}
	if report != nil && v.Name == "write_file" {
		if json.Unmarshal(v.RawInput, &write) != nil {
			write.Content = nil
		}
	}
	total := 0
	for _, part := range v.Content {
		if part.Type == "diff" {
			total++
			path := acpPath(part.Path)
			if len(changes) < maxEditFiles && activityPath(dir, path) != "" {
				after := part.NewText
				// write_file 覆盖旧文件时，agy 可能仅在 diff 补行末换行，以同路径的完整写入参数校正。
				if after != nil && write.Content != nil && !write.Append && filepath.Clean(write.Path) == filepath.Clean(path) &&
					*after == *write.Content+"\n" {
					after = write.Content
				}
				change := acpChange(path, part.OldText, after)
				if report != nil && change.Kind.Type != "" {
					change.images = &reportedImages{reportedText(part.OldText), reportedText(after)}
				}
				changes = append(changes, change)
			}
		}
	}
	if total == 0 {
		return nil
	}
	if report != nil && total == len(changes) {
		report(changes)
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
	if v.Name != "" {
		if tool.name != "" && tool.name != v.Name {
			return fmt.Errorf("Antigravity ACP 工具名称发生变化")
		}
		tool.name = v.Name
	}
	input := v.RawInput
	if len(input) == 0 {
		input = v.Args
	}
	if len(input) > 0 && len(input) <= 65536 && (tool.name == "ask_question" || tool.name == "update_steps") {
		tool.input = input
	}
	if tool.name == "ask_question" {
		if v.Status == "failed" || v.Status == "completed" {
			if t.question != nil && t.question.toolID == v.ToolCallID {
				t.question = nil
			}
		} else {
			if t.question != nil && t.question.toolID != v.ToolCallID {
				return fmt.Errorf("Antigravity 同时提交了多组提问，已暂停任务")
			}
			questions, err := parseAgyQuestions(tool.input)
			if err != nil {
				return err
			}
			t.question = &acpQuestion{toolID: v.ToolCallID, questions: questions}
			return nil
		}
	}
	if v.Kind != "" {
		a.Kind = acpKind(v.Kind)
	}
	if v.Title != "" {
		a.Title = activityText(v.Title, 256)
	}
	if a.Kind == "stage" {
		a.Title = "模型推理处理"
	}
	var report func([]reportedChange)
	if t.q.Write && t.q.Lead == "Antigravity" && v.Status == "completed" && a.Kind == "edit" {
		// 仅用成功终帧的原始差异核实写入来源并检测并发覆盖。
		report = func(changes []reportedChange) {
			if t.q.report != nil {
				t.q.report(changes)
			}
			if edits := sharedEdits(t.dir, changes); len(edits) > 0 {
				t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", edited: edits})
			}
		}
	}
	if p := v.preview(t.dir, report); p != nil {
		tool.preview = p
		a.Kind = "edit"
	}
	if a.Kind == "command" || tool.name == "run_command" {
		a.Kind = "command"
		tool.commandUpdate(input, v.RawOutput)
		for _, part := range v.Content {
			if part.Type == "content" && part.Content.Type == "text" {
				a.Detail = commandTail(part.Content.Text)
			}
		}
	}
	if v.Status == "completed" || v.Status == "failed" || v.Status == "cancelled" || v.Status == "declined" {
		delete(t.tools, v.ToolCallID)
		done := a.finish(nil)
		event := agentEvent{ID: t.q.ID, Agent: "Antigravity", ActivityItem: done}
		if a.Kind == "command" {
			if tool.exitCode != nil {
				done.Detail = activityText(fmt.Sprintf("退出码 %d\n%s", *tool.exitCode, done.Detail), 2048)
			}
			if t.q.Helper == "" || t.q.verifyTests {
				cwd := tool.cwd
				if cwd == "" && tool.name == "run_command" {
					// agy 的 run_command 每次从 ACP 会话工作目录启动。
					cwd = t.dir
				}
				t.tests.verify(&event, t.dir, cwd, tool.command, v.Status, done.Detail, tool.exitCode)
			}
		}
		if v.Status != "completed" || tool.exitCode != nil && *tool.exitCode != 0 {
			done.Status = "failed"
		} else if tool.name == "update_steps" && t.q.Lead == "Antigravity" && !t.q.Plan {
			t.updateSteps(tool.input)
		} else if tool.preview != nil {
			done.Files = tool.preview.Files
		}
		t.emit(event)
		return nil
	}
	snapshot := *a
	t.emit(agentEvent{ID: t.q.ID, Agent: "Antigravity", Activity: a.Title, ActivityItem: &snapshot})
	return nil
}

// commandUpdate 只信任结构化命令与退出码，不从命令输出、标题推断成功。
func (tool *acpTool) commandUpdate(input, output json.RawMessage) {
	var args struct{ CommandLine, Command, Cwd string }
	if len(input) <= 16384 && json.Unmarshal(input, &args) == nil {
		if args.CommandLine != "" {
			tool.command = args.CommandLine
		} else if args.Command != "" {
			tool.command = args.Command
		}
		if args.Cwd != "" {
			tool.cwd = args.Cwd
		}
	}
	var result struct {
		Output   string
		Code     *int `json:"exit_code"`
		ExitCode *int
	}
	if json.Unmarshal(output, &result) == nil {
		if result.Code != nil {
			tool.exitCode = result.Code
		} else if result.ExitCode != nil {
			tool.exitCode = result.ExitCode
		}
		if result.Output != "" {
			tool.activity.Detail = commandTail(result.Output)
		}
	}
}

// updateSteps 只接收已完成工具的完整清单，保留跳过和失败状态。
func (t *acpTurn) updateSteps(raw json.RawMessage) {
	var input struct {
		Steps []struct{ Title, Status string }
	}
	if json.Unmarshal(raw, &input) != nil || input.Steps == nil || len(input.Steps) > 60 {
		return
	}
	tasks := make([]agentTask, len(input.Steps))
	for i, step := range input.Steps {
		if step.Status == "done" {
			step.Status = "completed"
		}
		tasks[i] = agentTask{Step: step.Title, Status: step.Status}
	}
	emitTasks(t.q.ID, "Antigravity", tasks, t.emit)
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
	p.preview = v.preview(t.dir, nil)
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
