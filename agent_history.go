package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type chatMessage struct {
	Label, Body   string
	User, Context bool
}
type chatSession struct {
	ApprovalID                                                                               string
	SendID                                                                                   int64
	ID                                                                                       int
	Project, Title, Status, Lead, Helper, Model, Effort, Actual, Progress, Approval, Partial string
	Write                                                                                    bool
	Messages                                                                                 []chatMessage
	Thread                                                                                   string
	Dir                                                                                      string
}

type chatCommand struct {
	ApprovalID string
	SendID     int64
	Action     string
	Request    agentRequest
	ID         int
}

type chatStore struct {
	file  string
	items []*chatSession
	jobs  agentSessions
}

// loadChats 恢复本地会话，进程退出前未结束的任务不会自动重新执行。
func loadChats(file string) (*chatStore, error) {
	store := &chatStore{file: file, jobs: agentSessions{}}
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return store, nil
	}
	if err != nil {
		return store, err
	}
	var items []*chatSession
	if err = json.Unmarshal(data, &items); err != nil {
		return store, err
	}
	for _, s := range items {
		if s == nil || s.ID <= 0 || store.find(s.ID) != nil {
			continue
		}
		if s.Status == "进行中" || s.Status == "待确认" {
			s.Status = "失败"
			s.Approval, s.ApprovalID = "", ""
			s.Partial = ""
			s.append(chatMessage{Label: "DevDeck", Body: "上次运行已中断，未自动重试。"})
		}
		store.items = append(store.items, s)
	}
	return store, nil
}

// save 通过同目录临时文件原子替换历史，避免写入半份记录。
func (store *chatStore) save() error {
	data, err := json.Marshal(store.items)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(store.file), "agent-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), store.file)
}

// find 按会话编号查找所属记录。
func (store *chatStore) find(id int) *chatSession {
	for _, s := range store.items {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// append 限制单个会话的历史条数和文本容量。
func (s *chatSession) append(m chatMessage) {
	s.Messages = append(s.Messages, m)
	size := 0
	for i := len(s.Messages) - 1; i >= 0; i-- {
		size += len(s.Messages[i].Body)
		if size > 512<<10 || len(s.Messages)-i > 60 {
			s.Messages = append([]chatMessage(nil), s.Messages[i+1:]...)
			break
		}
	}
}

// snapshot 仅向页面传递当前选中会话的正文，隐藏本机目录和原生线程编号。
func (store *chatStore) snapshot(dirs map[string]string, selected int) []chatSession {
	list := []chatSession{}
	for _, s := range store.items {
		if s.Dir == "" || dirs[s.Project] != s.Dir {
			continue
		}
		item := *s
		item.Dir = ""
		item.Thread = ""
		if s.ID != selected {
			item.Messages = nil
			item.Partial = ""
			item.Approval, item.ApprovalID = "", ""
		}
		list = append(list, item)
	}
	return list
}

// update 将协议事件合并到对应会话，流式片段仅保留在内存中。
func (store *chatStore) update(e agentEvent) {
	s := store.find(e.ID)
	if s == nil {
		return
	}
	if e.Thread != "" {
		s.Thread = e.Thread
	}
	if e.Model != "" {
		s.Actual = strings.TrimSpace(e.Model + " " + e.Effort)
	}
	if e.Delta != "" {
		if len(s.Partial)+len(e.Delta) <= maxLogBytes {
			s.Partial += e.Delta
		}
		return
	}
	if e.Approval != "" {
		s.ApprovalID = id()
		s.Approval = e.Approval
		s.Status = "待确认"
		return
	}
	if e.Stage != "" {
		s.Progress = e.Agent + " · " + e.Stage
		s.Partial = ""
	}
	if e.Body != "" || e.Done {
		body := e.Body
		if body == "" {
			body = e.Stage
		}
		s.append(chatMessage{Label: s.Progress, Body: body, Context: e.Done && !e.Failed && e.Body != ""})
	}
	if e.Done {
		s.Status = "已完成"
		s.Approval, s.ApprovalID = "", ""
		if e.Failed {
			s.Status = "失败"
		}
		if e.Failed || e.Body == "" {
			for i := len(s.Messages) - 1; i >= 0; i-- {
				if s.Messages[i].User {
					s.Messages[i].Context = false
					break
				}
			}
		}
	}
}

// handle 在后台串行校验任务归属并处理启动、停止、审批和归档。
func (store *chatStore) handle(cmd chatCommand, dirs map[string]string, dispatch func(func()), publish func(agentEvent)) error {
	s := store.find(cmd.ID)
	if cmd.Action != "send" {
		if s == nil || dirs[s.Project] != s.Dir {
			return fmt.Errorf("会话已失效")
		}
		job := store.jobs[s.ID]
		switch cmd.Action {
		case "stop":
			if job != nil {
				job.cancel()
				s.Progress = "正在停止"
				s.Status = "进行中"
				s.Approval, s.ApprovalID = "", ""
			}
		case "accept", "decline":
			if job == nil || s.Status != "待确认" || s.Approval == "" || cmd.ApprovalID == "" || cmd.ApprovalID != s.ApprovalID {
				return fmt.Errorf("审批已失效")
			}
			select {
			case job.decisions <- cmd.Action:
			default:
				return fmt.Errorf("已提交审批")
			}
			s.Status = "进行中"
			decision := "已拒绝"
			if cmd.Action == "accept" {
				decision = "已允许一次"
			}
			s.append(chatMessage{Label: "权限审批", Body: decision + " · " + s.Approval})
			s.Approval, s.ApprovalID = "", ""
		case "delete":
			if job != nil || s.Status != "已归档" {
				return fmt.Errorf("仅可删除已归档的本地记录")
			}
			for i, item := range store.items {
				if item == s {
					store.items = append(store.items[:i], store.items[i+1:]...)
					break
				}
			}
		case "archive", "restore":
			if job != nil {
				return fmt.Errorf("请先停止任务")
			}
			s.Status = "已归档"
			if cmd.Action == "restore" {
				s.Status = "已完成"
			}
		default:
			return fmt.Errorf("未知会话操作")
		}
		return nil
	}
	q := cmd.Request
	q.ID = cmd.ID
	q.Thread = ""
	dir := dirs[q.Project]
	if err := q.validate(dir); err != nil {
		return err
	}
	if q.Write && (q.Lead != "Codex" || q.Helper != "") {
		return fmt.Errorf("仅单独使用 Codex 时支持项目写入")
	}
	if len(q.Prompt) > 16000 {
		return fmt.Errorf("消息过长")
	}
	body := q.Prompt
	if s != nil {
		if s.Project != q.Project || s.Dir != dir || s.Lead != q.Lead || s.Helper != q.Helper || s.Status == "已归档" {
			return fmt.Errorf("会话归属或状态错误")
		}
		if q.Lead == "Codex" && q.Helper == "" {
			q.Thread = s.Thread
		} else {
			prior := ""
			for i := len(s.Messages) - 1; i >= 0; i-- {
				m := s.Messages[i]
				if !m.Context {
					continue
				}
				if len(prior)+len(m.Body) > 48000 {
					break
				}
				prior = m.Label + "：" + m.Body + "\n" + prior
			}
			if prior != "" {
				q.Prompt = "历史对话，仅供参考：\n" + prior + "\n当前请求：\n" + body
			}
		}
	} else {
		if len(store.items) >= 100 {
			return fmt.Errorf("已达 100 个会话，请先删除不再需要的本地归档")
		}
		title := []rune(body)
		s = &chatSession{ID: q.ID, Project: q.Project, Dir: dir, Title: string(title[:min(len(title), 26)]), Lead: q.Lead, Helper: q.Helper}
		store.items = append([]*chatSession{s}, store.items...)
	}
	if err := store.jobs.start(q, dir, dispatch, publish); err != nil {
		return err
	}
	s.SendID = cmd.SendID
	s.Model = q.Model
	s.Effort = q.Effort
	s.Write = q.Write
	s.Status = "进行中"
	s.Progress = "正在启动"
	s.Actual = ""
	s.append(chatMessage{Label: "你", Body: body, User: true, Context: true})
	return nil
}
