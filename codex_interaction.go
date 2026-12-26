package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

type inputOption struct{ Label, Description string }
type inputQuestion struct {
	ID, Header, Question string
	IsOther, IsSecret    bool
	Multi                bool `json:",omitempty"`
	Options              []inputOption
}
type codexInteraction struct {
	singleCommand  bool   // 只允许完整、单次的命令请求进入手机审批。
	Agent          string `json:",omitempty"`
	Questions      []inputQuestion
	TurnPermission bool
	FileChange     *fileApproval `json:",omitempty"`
}
type fileApproval struct {
	Files []activityFile
	Total int
}
type codexApproval struct {
	Command, Cwd, GrantRoot, Reason string
	preview                         *fileApproval
}
type requestedAccess struct {
	Network *struct {
		Enabled bool `json:"enabled"`
	} `json:"network,omitempty"`
	Files *struct {
		Read    []string `json:"read,omitempty"`
		Write   []string `json:"write,omitempty"`
		Entries []struct {
			Path struct {
				Type string `json:"type"`
				Path string `json:"path"`
			} `json:"path"`
			Access string `json:"access"`
		} `json:"entries,omitempty"`
	} `json:"fileSystem,omitempty"`
}

// describeAccess 仅显示可逐项确认的网络和绝对路径授权，未知能力不授权。
func describeAccess(raw json.RawMessage) (requestedAccess, string, bool) {
	var access requestedAccess
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 16384 || dec.Decode(&access) != nil {
		return requestedAccess{}, "", false
	}
	var lines []string
	if access.Network != nil && access.Network.Enabled {
		lines = append(lines, "允许网络访问")
	}
	valid := func(path string) bool { return filepath.IsAbs(path) && !strings.ContainsAny(path, "\x00\r\n") }
	if fs := access.Files; fs != nil {
		for _, p := range fs.Read {
			if !valid(p) {
				return requestedAccess{}, "", false
			}
			lines = append(lines, "读取 "+p)
		}
		for _, p := range fs.Write {
			if !valid(p) {
				return requestedAccess{}, "", false
			}
			lines = append(lines, "写入 "+p)
		}
		for _, e := range fs.Entries {
			if e.Path.Type != "path" || !valid(e.Path.Path) || (e.Access != "read" && e.Access != "write") {
				return requestedAccess{}, "", false
			}
			lines = append(lines, map[string]string{"read": "读取 ", "write": "写入 "}[e.Access]+e.Path.Path)
		}
	}
	return access, strings.Join(lines, "\n"), len(lines) > 0 && len(lines) <= 64
}

// parseQuestions 过滤秘密输入、重复标识以及超出界面容量的问题。
func parseQuestions(raw json.RawMessage) []inputQuestion {
	var p struct{ Questions []inputQuestion }
	if len(raw) > 65536 || json.Unmarshal(raw, &p) != nil || len(p.Questions) > 12 {
		return nil
	}
	seen := map[string]bool{}
	for _, q := range p.Questions {
		if q.IsSecret || q.ID == "" || seen[q.ID] || strings.TrimSpace(q.Question) == "" || len(q.Options) > 32 {
			return nil
		}
		seen[q.ID] = true
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == "" || len(o.Label) > 2048 {
				return nil
			}
		}
	}
	return p.Questions
}

// inputResult 依据原问题顺序核对选择，只有允许自由输入时接受自定义答案。
func inputResult(questions []inputQuestion, answers []string) (string, error) {
	if len(answers) != len(questions) {
		return "", fmt.Errorf("请回答所有问题")
	}
	result := rpcFields{}
	for i, q := range questions {
		a := answers[i]
		if strings.TrimSpace(a) == "" || len(a) > 8192 {
			return "", fmt.Errorf("回答为空或过长")
		}
		ok := q.IsOther || len(q.Options) == 0
		for _, o := range q.Options {
			if a == o.Label {
				ok = true
			}
		}
		if !ok {
			return "", fmt.Errorf("请使用当前问题的选项")
		}
		result[q.ID] = rpcFields{"answers": []string{a}}
	}
	data, err := json.Marshal(rpcFields{"answers": result})
	return string(data), err
}

// interact 对当前线程和轮次的反向请求逐项确认，拒绝不支持的操作。
func (c *codexRPC) interact(ctx context.Context, f codexFrame, q agentRequest, owner bool, info codexApproval, decisions <-chan string, emit func(agentEvent)) error {
	if !owner {
		return c.reject(f.ID)
	}
	ui := codexInteraction{Agent: "Codex"}
	action := "运行命令"
	var detail string
	var grant requestedAccess
	switch f.Method {
	case "item/tool/requestUserInput":
		ui.Questions = parseQuestions(f.Params)
		if len(ui.Questions) == 0 {
			return c.reject(f.ID)
		}
		// 非阻塞请求允许模型继续执行，不能占住读取循环等待已过期的答案。
		var timing struct{ IsBlocking *bool }
		if json.Unmarshal(f.Params, &timing) == nil && timing.IsBlocking != nil && !*timing.IsBlocking {
			a := beginActivity(id(), "approval", "已跳过非阻塞提问")
			emit(agentEvent{ID: q.ID, Agent: "Codex", ActivityItem: a.finish(nil)})
			return c.out.Encode(rpcFields{"id": f.ID, "result": rpcFields{"answers": rpcFields{}}})
		}
		action = "回答问题"
		detail = fmt.Sprintf("Codex 有 %d 个问题", len(ui.Questions))
	case "item/permissions/requestApproval":
		var p struct {
			Permissions json.RawMessage
			Reason, Cwd string
		}
		if !q.Write || json.Unmarshal(f.Params, &p) != nil {
			return c.reject(f.ID)
		}
		var description string
		var ok bool
		grant, description, ok = describeAccess(p.Permissions)
		if !ok {
			return c.reject(f.ID)
		}
		ui.TurnPermission = true
		action = "本轮临时授权"
		detail = description + "\n工作目录 " + p.Cwd + "\n原因 " + p.Reason
	case "item/fileChange/requestApproval", "item/commandExecution/requestApproval":
		if !q.Write {
			return c.reject(f.ID)
		}
		ui.singleCommand = f.Method == "item/commandExecution/requestApproval" && strings.TrimSpace(info.Command) != "" && info.GrantRoot == ""
		detail = strings.TrimSpace(strings.Join([]string{info.Command, info.Cwd, info.GrantRoot, info.Reason}, "\n"))
		if f.Method == "item/fileChange/requestApproval" {
			action = "修改文件"
			ui.FileChange = info.preview
			if ui.FileChange == nil {
				ui.FileChange = &fileApproval{}
			}
			if ui.FileChange.Total > 0 {
				action = fmt.Sprintf("修改文件 · %d 个文件", ui.FileChange.Total)
			}
		}
		detail = strings.TrimSpace(action + "\n" + detail)
	default:
		a := beginActivity(id(), "approval", "已拒绝未支持的 Codex 请求")
		a.Status = "failed"
		if len(f.Method) <= 120 && strings.IndexFunc(f.Method, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '/' || r == '_') }) < 0 {
			a.Detail = f.Method
		}
		emit(agentEvent{ID: q.ID, Agent: "Codex", ActivityItem: &a})
		return c.reject(f.ID)
	}
	a := beginActivity(id(), "approval", action)
	a.Status = "waiting"
	emit(agentEvent{ID: q.ID, Agent: "Codex", Approval: detail, Interaction: &ui, ActivityItem: &a})
	var decision string
	select {
	case <-ctx.Done():
		return ctx.Err()
	case decision = <-decisions:
	}
	accepted := decision == "accept"
	var result any
	switch {
	case len(ui.Questions) > 0:
		result = rpcFields{"answers": rpcFields{}}
		if strings.HasPrefix(decision, "{") && json.Valid([]byte(decision)) {
			result = json.RawMessage(decision)
			accepted = true
		}
	case ui.TurnPermission:
		if !accepted {
			grant = requestedAccess{}
		}
		result = rpcFields{"permissions": grant, "scope": "turn"}
	default:
		if !accepted {
			decision = "decline"
		}
		result = rpcFields{"decision": decision}
	}
	if err := c.out.Encode(rpcFields{"id": f.ID, "result": result}); err != nil {
		return err
	}
	done := a.finish(nil)
	if !accepted {
		done.Status = "failed"
	}
	emit(agentEvent{ID: q.ID, Agent: "Codex", ActivityItem: done})
	return nil
}
