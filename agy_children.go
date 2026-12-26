package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type agyChild struct {
	ID, Role, Model, Status string
	Steps                   []agyChildStep
	Unavailable             bool
}

type agyChildStep struct {
	At            time.Time
	Title, Detail string
}

// 只从当前账号的父会话登记表发现子会话，正文链接不能指定日志路径。
func agyChildren(home, parent, selected string) []agyChild {
	children := []agyChild{}
	if home == "" || !nativeUUID.MatchString(parent) {
		return children
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return children
	}
	defer root.Close()
	base := filepath.Join(".gemini", "antigravity-cli", "brain")
	dir := filepath.Join(base, parent, ".system_generated", "subagents")
	entries, err := root.Open(dir)
	if err != nil {
		return children
	}
	defer entries.Close()
	names, err := entries.ReadDir(256)
	if err != nil && err != io.EOF {
		return children
	}
	for _, entry := range names {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !nativeUUID.MatchString(id) || id == parent {
			continue
		}
		f, err := root.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var meta struct {
			ConversationID, State string
			SubagentDescriptor    struct{ Role string }
		}
		err = json.NewDecoder(io.LimitReader(f, 64<<10)).Decode(&meta)
		f.Close()
		if err != nil || meta.ConversationID != id {
			continue
		}
		child := agyChild{ID: id, Role: activityText(meta.SubagentDescriptor.Role, 128)}
		file, err := root.Open(filepath.Join(base, id, ".system_generated", "logs", "transcript.jsonl"))
		if err != nil {
			child.Unavailable = true
		} else {
			child.Steps, err = agyChildSteps(file, parent, &child, selected == id)
			child.Unavailable = err != nil
			file.Close()
		}
		if meta.State == "SUBAGENT_STATE_KILLED" {
			child.Status = "已停止"
		}
		children = append(children, child)
	}
	return children
}

// 仅读取近期公开操作和回复，仅提取主代理发来的任务，忽略其他系统消息和思考字段。
func agyChildSteps(f *os.File, parent string, child *agyChild, detail bool) ([]agyChildStep, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	limit := 512 << 10
	// 列表只读日志尾部判断最近一轮状态，不传输任务正文。
	if !detail {
		limit = 32 << 10
	}
	start := max(0, info.Size()-int64(limit))
	scanner := bufio.NewScanner(io.NewSectionReader(f, start, int64(limit)))
	scanner.Buffer(nil, limit+1)
	if start > 0 {
		scanner.Scan()
	}
	var steps []agyChildStep
	direct := false
	for scanner.Scan() {
		var row struct {
			Type, Content, Model, Status string
			At                           time.Time `json:"created_at"`
			Calls                        []struct {
				Name string
				Args map[string]json.RawMessage
			} `json:"tool_calls"`
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil {
			continue
		}
		add := func(title, detail string) {
			steps = append(steps, agyChildStep{row.At, activityText(title, 128), activityText(detail, 16<<10)})
		}
		// 用户直接续聊的轮次由 Orvix 自身存储，避免重复显示。
		if row.Type == "USER_INPUT" {
			direct = true
			child.Status = ""
		}
		if row.Type == "SYSTEM_MESSAGE" {
			_, body, ok := strings.Cut(row.Content, "<SYSTEM_MESSAGE>\n[Message] timestamp=")
			head, task, hasTask := strings.Cut(body, " content=")
			if ok && hasTask && strings.Contains(head, " sender="+parent+" priority=") {
				task, _, _ = strings.Cut(task, "</SYSTEM_MESSAGE>")
				if detail {
					add("主代理派发", task)
				}
				child.Status = "进行中"
				direct = false
			}
			if strings.HasPrefix(task, "[Notice] All your subagents and background tasks have been stopped") && child.Status == "进行中" {
				child.Status = "已停止"
			}
		}
		if direct {
			continue
		}
		if row.Type == "PLANNER_RESPONSE" {
			if validSlug(row.Model) {
				child.Model = row.Model
			}
			child.Status = "进行中"
			if row.Status == "DONE" && len(row.Calls) == 0 && row.Content != "" {
				child.Status = "已完成"
			}
		}
		switch row.Status {
		case "FAILED", "ERROR":
			child.Status = "失败"
		case "CANCELED", "CANCELLED", "STOPPED":
			child.Status = "已停止"
		}
		if !detail {
			continue
		}
		switch row.Type {
		case "PLANNER_RESPONSE":
			if row.Content != "" {
				add("回复", row.Content)
			}
			for _, call := range row.Calls {
				arg := func(key string) string {
					var value, decoded string
					_ = json.Unmarshal(call.Args[key], &value)
					if json.Unmarshal([]byte(value), &decoded) == nil {
						return decoded
					}
					return value
				}
				switch call.Name {
				case "send_message":
					add("发送消息", arg("Message"))
				case "run_command":
					add("运行命令", arg("CommandLine"))
				default:
					add(call.Name, arg("toolSummary"))
				}
			}
		case "GENERIC":
			if row.Content != "" {
				add("工具结果", row.Content)
			}
		}
	}
	return steps[max(0, len(steps)-100):], scanner.Err()
}

// 将主代理登记的原生子会话接入标准子线程发送、审批和历史流程。
func (store *chatStore) openAgyChild(parent *chatSession, id string, dirs map[string]string) error {
	if parent.ParentID != 0 || parent.Lead != "Antigravity" || parent.Status == "已归档" || !parent.belongsTo(dirs) || !nativeUUID.MatchString(id) {
		return fmt.Errorf("子代理所属对话已失效")
	}
	thread := parent.agySession
	if thread == "" {
		thread = parent.Thread
	}
	home := agyProfileHome(filepath.Dir(store.file), parent.AgyProfile)
	for _, worker := range agyChildren(home, thread, id) {
		if worker.ID != id {
			continue
		}
		for _, s := range store.items {
			if s.Lead == "Antigravity" && s.Thread == id {
				if s.ParentID == parent.ID && s.AgyChild == id && s.AgyProfile == parent.AgyProfile {
					return nil
				}
				return fmt.Errorf("子代理会话已绑定其他对话")
			}
		}
		title := worker.Role
		if title == "" {
			title = "子代理"
		}
		child := &chatSession{
			ID: store.nextSubtaskID(), ParentID: parent.ID, Project: parent.Project,
			Dir: parent.Dir, ProjectRoot: parent.ProjectRoot, WorktreeDir: parent.WorktreeDir,
			Title: title, SubTask: title, Lead: "Antigravity", AgyProfile: parent.AgyProfile,
			AgyChild: id, Thread: id, AgyModel: worker.Model, Status: "已完成",
		}
		store.items = append([]*chatSession{child}, store.items...)
		return nil
	}
	return fmt.Errorf("未找到此对话的子代理记录")
}
