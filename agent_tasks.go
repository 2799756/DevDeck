package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// emitTasks 校验完整快照并脱敏，空清单表示主动清除。
func emitTasks(id int, agent string, tasks []agentTask, emit func(agentEvent)) {
	if len(tasks) > 60 {
		return
	}
	snapshot := make([]agentTask, len(tasks))
	for i, t := range tasks {
		t.Step = activityText(t.Step, 512)
		if strings.TrimSpace(t.Step) == "" {
			return
		}
		switch t.Status {
		case "in_progress":
			t.Status = "inProgress"
		case "pending", "inProgress", "completed":
		case "skipped", "failed":
			if agent != "Antigravity" {
				return
			}
		default:
			return
		}
		snapshot[i] = t
	}
	emit(agentEvent{ID: id, Agent: agent, tasks: snapshot})
}

// claudeTaskStream 只采纳主会话成功的任务工具回执，最终回复与用量沿用原解析器。
func claudeTaskStream(r io.Reader, q agentRequest, stat *callStat, emit func(agentEvent)) (string, error) {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 65536), 4<<20)
	var ids []string
	var tasks []agentTask
	var result string
	for scan.Scan() {
		var f struct {
			Type    string
			Session string `json:"session_id"`
			Message struct{ Content json.RawMessage }
			Parent  string          `json:"parent_tool_use_id"`
			Result  json.RawMessage `json:"tool_use_result"`
		}
		if json.Unmarshal(scan.Bytes(), &f) != nil {
			return "", fmt.Errorf("Claude Code 消息格式异常")
		}
		if f.Type == "assistant" || f.Type == "user" || f.Type == "stream_event" {
			q.idle.activity("", false)
			var parts []struct {
				Type, ID, Name string
				ToolID         string `json:"tool_use_id"`
			}
			if json.Unmarshal(f.Message.Content, &parts) == nil {
				for _, part := range parts {
					if part.Type == "tool_use" && part.Name == "Bash" && part.ID != "" {
						q.idle.activity("Claude Code:bash:"+part.ID, true)
					} else if part.Type == "tool_result" && part.ToolID != "" {
						q.idle.activity("Claude Code:bash:"+part.ToolID, false)
					}
				}
			}
		}
		if f.Parent != "" {
			continue
		}
		if q.Thread != "" && f.Session != "" && f.Session != q.Thread {
			return "", fmt.Errorf("Claude Code 会话不匹配")
		}
		if f.Type == "result" {
			if len(scan.Bytes()) > maxLogBytes {
				return "", fmt.Errorf("Claude Code 回复超出容量限制")
			}
			result = scan.Text()
			continue
		}
		if f.Type != "user" || len(f.Result) == 0 {
			continue
		}
		var data struct {
			Task         struct{ ID, Subject string }
			TaskID       string
			Success      bool
			StatusChange struct{ To string }
			NewTodos     []struct{ Content, Status string }
		}
		if json.Unmarshal(f.Result, &data) != nil {
			continue
		}
		switch {
		case data.NewTodos != nil:
			if len(data.NewTodos) > 60 {
				continue
			}
			list := make([]agentTask, len(data.NewTodos))
			for i, t := range data.NewTodos {
				list[i] = agentTask{t.Content, t.Status}
			}
			emitTasks(q.ID, "Claude Code", list, emit)
			continue
		case data.Task.ID != "" && len(data.Task.ID) <= 128 && strings.TrimSpace(data.Task.Subject) != "" && len(ids) < 60 && !slices.Contains(ids, data.Task.ID):
			ids = append(ids, data.Task.ID)
			tasks = append(tasks, agentTask{activityText(data.Task.Subject, 512), "pending"})
		case data.Success && data.TaskID != "":
			i := slices.Index(ids, data.TaskID)
			if i < 0 {
				continue
			}
			switch data.StatusChange.To {
			case "pending", "in_progress", "completed":
				tasks[i].Status = data.StatusChange.To
			case "deleted":
				ids = slices.Delete(ids, i, i+1)
				tasks = slices.Delete(tasks, i, i+1)
			default:
				continue
			}
		default:
			continue
		}
		emitTasks(q.ID, "Claude Code", tasks, emit)
	}
	if err := scan.Err(); err != nil {
		return "", fmt.Errorf("读取 Claude Code 事件失败：%w", err)
	}
	return parseClaude(result, stat)
}
