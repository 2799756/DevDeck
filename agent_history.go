package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

type chatMessage struct {
	Label, Body   string
	User, Context bool
	Maintenance   bool `json:",omitempty"`
}
type planStep struct {
	Text string
	Done bool
}
type chatSession struct {
	Today                               *dailyUsage `json:",omitempty"`
	ForkOf                              int         `json:",omitempty"`
	Steps                               []planStep  `json:",omitempty"`
	PlanID                              string      `json:",omitempty"`
	planning                            bool
	ClaudeEffort, AgyEffort             string
	ClaudeCost                          *float64 `json:",omitempty"`
	Native                              bool     `json:",omitempty"`
	ReviewCount                         int      `json:",omitempty"`
	HasReview                           bool     `json:",omitempty"`
	Second, ClaudeModel, AgyModel       string
	Stats                               []callStat
	Baseline                            *tokenCount
	stream                              *strings.Builder
	lazy, saved                         bool
	Previous                            string
	Detached                            bool
	ApprovalID                          string
	SendID                              int64
	ID                                  int
	Project, Title, Status              string
	Lead, Helper, Model, Effort         string
	Actual, Progress, Approval, Partial string
	Write                               bool
	Messages                            []chatMessage
	Thread                              string
	Dir                                 string
}

type chatCommand struct {
	Desktop       *desktopRequest
	Index, ForkID int
	PlanID        string
	Review        reviewRequest
	IDs           []int
	ApprovalID    string
	SendID        int64
	Action        string
	Request       agentRequest
	ID            int
}

type chatStore struct {
	skippedSessions    int
	rounds             []*roundChanges
	queue              []agentRequest
	limit, storedLimit int
	file               string
	items              []*chatSession
	jobs               agentSessions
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
		if s.ID == selected {
			if store.ensureBody(s) != nil {
				continue
			}
		}
		item := *s
		item.Steps = nil
		if selected == s.ID {
			item.Steps = slices.Clone(s.Steps)
		}
		item.Baseline = nil
		item.ClaudeCost = nil
		if r := store.findRound(s.ID, s.Project, s.Dir); r != nil {
			item.HasReview = true
			item.ReviewCount = len(r.files)
		}
		if len(item.Stats) > 0 {
			daily := s.dailyUsage()
			item.Today = &daily
			item.Stats = slices.Clone(item.Stats[len(item.Stats)-1:])
		}
		item.stream = nil
		item.Dir = ""
		item.Native = s.Thread != "" && s.Helper == ""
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
	if e.Activity != "" {
		s.Progress = e.Agent + " · " + e.Activity
		return
	}
	if e.Delta == "" {
		s.saved = false
	}
	if e.Thread != "" {
		s.Thread = e.Thread
	}
	if e.Stat != nil {
		stat := *e.Stat
		stat.OriginProject = s.Project
		if stat.Agent == "Claude Code" && s.Helper == "" {
			total := stat.USD
			if stat.resumed {
				stat.USD = nil
				if total != nil && s.ClaudeCost != nil && *total >= *s.ClaudeCost {
					delta := *total - *s.ClaudeCost
					stat.USD = &delta
				}
			}
			s.ClaudeCost = total
		}
		daily := s.dailyUsage()
		daily.add(stat)
		s.Today = &daily
		s.Stats = append(s.Stats, stat)
		if len(s.Stats) > 256 {
			s.Stats = slices.Clone(s.Stats[len(s.Stats)-256:])
		}
		if e.Stat.Agent == "Codex" && s.Helper == "" {
			s.Baseline = nil
			if e.Meter != nil {
				s.Baseline = e.Meter.Total
			}
		}
	}
	if e.Stage != "" && e.Body == "" && !e.Done {
		s.Actual = ""
	}
	if e.Model != "" {
		s.Actual = strings.TrimSpace(e.Agent + " · " + e.Model + " " + e.Effort)
	}
	if e.Delta != "" {
		if len(s.Partial)+len(e.Delta) <= maxLogBytes {
			if s.stream == nil {
				s.stream = new(strings.Builder)
				s.stream.WriteString(s.Partial)
			}
			s.stream.WriteString(e.Delta)
			s.Partial = s.stream.String()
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
		s.Progress = e.Stage
		if e.Agent != "" {
			s.Progress = e.Agent + " · " + e.Stage
		}
		s.stream = nil
		s.Partial = ""
	}
	if e.Body != "" || e.Done {
		body := e.Body
		if body == "" {
			body = e.Stage
		}
		s.append(chatMessage{Label: s.Progress, Body: body, Context: e.Done && !e.Failed && e.Body != "" && e.Stage != "压缩上下文"})
	}
	if e.Done {
		if s.planning && !e.Failed && e.Stage != "已停止" && e.Stage != "超时" {
			if steps := parsePlan(e.Body); len(steps) > 0 {
				s.Steps = steps
				s.PlanID = id()
			}
		}
		s.planning = false
		s.Status = "已完成"
		s.Approval, s.ApprovalID = "", ""
		if e.Failed {
			s.Status = "失败"
		}
		if e.Stage == "已停止" || e.Stage == "超时" {
			s.Status = e.Stage
		}
		if e.Failed || e.Body == "" {
			// 中断时无法确认最后一帧计数，避免把未观察到的费用归给下一轮。
			s.Baseline = nil
			s.ClaudeCost = nil
			s.excludeLastPrompt()
		}
	}
}

// handle 在后台串行校验任务归属并处理启动、停止、审批和归档。
func (store *chatStore) handle(cmd chatCommand, dirs map[string]string) error {
	if cmd.Action == "archiveMany" {
		return store.batch(cmd.IDs, "archive", dirs)
	}
	if cmd.Action == "deleteMany" {
		return store.batch(cmd.IDs, "delete", dirs)
	}
	s := store.find(cmd.ID)
	if cmd.Action == "limit" {
		if cmd.ID < 1 || cmd.ID > 8 {
			return fmt.Errorf("并发数应为 1 到 8")
		}
		store.limit = cmd.ID
		return nil
	}
	if cmd.Action == "stopAll" || cmd.Action == "stopProject" {
		if cmd.Action == "stopProject" && dirs[cmd.Request.Project] == "" {
			return fmt.Errorf("项目已失效")
		}
		for _, item := range store.items {
			if cmd.Action == "stopAll" || item.Project == cmd.Request.Project {
				store.stop(item)
			}
		}
		return nil
	}
	if err := store.ensureBody(s); err != nil {
		return err
	}
	if cmd.Action != "send" {
		if s == nil {
			return fmt.Errorf("会话已失效")
		}
		detached := dirs[s.Project] != s.Dir || s.Dir == ""
		if (cmd.Action == "relink" && s.Status != "已归档" || cmd.Action == "restore" && s.Status == "已归档") && store.activeCount(dirs) >= 100 {
			return fmt.Errorf("已达 100 个活跃会话，请先归档")
		}
		if cmd.Action == "relink" {
			dir := dirs[cmd.Request.Project]
			if !detached || dir == "" || s.interrupted() || store.jobs[s.ID] != nil {
				return fmt.Errorf("无法重新关联")
			}
			s.Project, s.Dir = cmd.Request.Project, dir
			s.Steps, s.PlanID, s.ForkOf = nil, "", 0
			s.Baseline = nil
			s.ClaudeCost = nil
			s.Thread, s.Actual, s.Write = "", "", false
			for i := range s.Messages {
				s.Messages[i].Context = false
			}
			s.saved = false
			return nil
		}
		if detached && cmd.Action != "delete" && cmd.Action != "archive" {
			return fmt.Errorf("会话已失效")
		}
		s.saved = false
		job := store.jobs[s.ID]
		switch cmd.Action {
		case "fork":
			if s.interrupted() || job != nil || cmd.SendID != s.SendID || cmd.ForkID <= 0 || store.find(cmd.ForkID) != nil || cmd.Index < 0 || cmd.Index >= len(s.Messages) || !s.Messages[cmd.Index].Context || store.activeCount(dirs) >= 100 {
				return fmt.Errorf("分支位置已失效或会话已达上限")
			}
			if store.file != "" {
				if _, err := os.Lstat(store.sessionPath(cmd.ForkID)); !os.IsNotExist(err) {
					return fmt.Errorf("分支编号不可用")
				}
			}
			branch := &chatSession{ID: cmd.ForkID, ForkOf: s.ID, Project: s.Project, Dir: s.Dir, Title: "分支 · " + strings.TrimPrefix(s.Title, "分支 · "), Lead: s.Lead, Helper: s.Helper, Second: s.Second, Model: s.Model, ClaudeModel: s.ClaudeModel, AgyModel: s.AgyModel, Status: "已完成"}
			for _, m := range s.Messages[:cmd.Index+1] {
				if m.Context {
					branch.append(m)
				}
			}
			store.items = append([]*chatSession{branch}, store.items...)
		case "step":
			if cmd.PlanID == "" || cmd.PlanID != s.PlanID || cmd.Index < 0 || cmd.Index >= len(s.Steps) || s.Status == "已归档" {
				return fmt.Errorf("任务清单已更新，请刷新")
			}
			s.Steps[cmd.Index].Done = !s.Steps[cmd.Index].Done
		case "stop":
			store.stop(s)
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
			if store.file != "" {
				if err := os.Remove(store.sessionPath(s.ID)); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			for i, item := range store.items {
				if item == s {
					store.items = slices.Delete(store.items, i, i+1)
					break
				}
			}
		case "archive", "restore":
			if job != nil || s.interrupted() {
				return fmt.Errorf("请先停止任务")
			}
			if cmd.Action == "archive" && s.Status != "已归档" {
				s.Previous, s.Status = s.Status, "已归档"
			}
			if cmd.Action == "restore" && s.Status == "已归档" {
				s.Status = s.Previous
				if s.Status == "" {
					s.Status = "已完成"
				}
				s.Previous = ""
			}
		default:
			return fmt.Errorf("未知会话操作")
		}
		return nil
	}
	q := cmd.Request
	q.ID = cmd.ID
	q.Thread = ""
	if s != nil && cmd.SendID != 0 && s.SendID >= cmd.SendID {
		return fmt.Errorf("该请求已处理，请勿重复发送")
	}
	if s != nil && s.Thread != "" {
		for _, other := range store.items {
			if other != s && other.Thread == s.Thread && s.Lead == other.Lead {
				return fmt.Errorf("多个会话引用了同一原生线程，请新开会话")
			}
		}
	}
	if q.ImageURL != "" {
		total := len(q.ImageURL)
		for _, item := range store.queue {
			total += len(item.ImageURL)
		}
		if total > 12<<20 {
			return fmt.Errorf("待发送图片过多，请等待队列释放")
		}
	}
	if q.Compact {
		if s == nil || s.Lead != "Codex" || s.Thread == "" || s.Helper != "" || q.Write {
			return fmt.Errorf("仅可压缩已有的独立 Codex 会话")
		}
		q.Prompt = "压缩原生上下文"
		q.Model, q.Effort = s.Model, s.Effort
		q.ClaudeModel, q.AgyModel = s.ClaudeModel, s.AgyModel
		q.ClaudeEffort, q.AgyEffort = s.ClaudeEffort, s.AgyEffort
	}
	dir := dirs[q.Project]
	if err := q.validate(dir); err != nil {
		return err
	}

	if len(q.Prompt) > 16000 {
		return fmt.Errorf("消息过长")
	}
	if q.Plan {
		q.Prompt = "请只读分析，不要修改文件。列出目标、风险与验证方法。实现步骤必须逐行使用 Markdown 清单格式 - [ ] 具体操作，等待确认后再执行。\n" + q.Prompt
	}
	body := q.Prompt
	if s != nil {
		if s.interrupted() || store.jobs[s.ID] != nil {
			return fmt.Errorf("会话已在运行或排队")
		}
		if s.Project != q.Project || s.Dir != dir || s.Lead != q.Lead || s.Helper != q.Helper || s.Second != q.Second || s.Status == "已归档" {
			return fmt.Errorf("会话归属或状态错误")
		}
		if q.Helper == "" && s.Thread != "" {
			q.Thread = s.Thread
			q.baseline = s.Baseline
		} else {
			prior := ""
			for i := len(s.Messages) - 1; i >= 0; i-- {
				m := s.Messages[i]
				if !m.Context {
					continue
				}
				if len(prior)+len(m.Body)+len(m.Label)+6 > 48000 {
					if prior == "" && s.ForkOf != 0 {
						return fmt.Errorf("分支最后一条消息过长，请使用精简交接")
					}
					break
				}
				prior = m.Label + "：" + m.Body + "\n" + prior
			}
			if prior != "" {
				q.Prompt = "历史对话，仅供参考：\n" + prior + "\n当前请求：\n" + body
			}
		}
	} else {
		if store.file != "" {
			if _, err := os.Lstat(store.sessionPath(q.ID)); !os.IsNotExist(err) {
				return fmt.Errorf("会话编号已占用或不可访问，请新建会话")
			}
		}
		if store.activeCount(dirs) >= 100 {
			return fmt.Errorf("已达 100 个活跃会话，请先归档")
		}
		title := []rune(body)
		s = &chatSession{ID: q.ID, Project: q.Project, Dir: dir, Title: string(title[:min(len(title), 26)]), Lead: q.Lead, Helper: q.Helper, Second: q.Second}
		store.items = append([]*chatSession{s}, store.items...)
	}
	s.saved = false
	store.queue = append(store.queue, q)
	s.planning = q.Plan
	s.SendID = cmd.SendID
	s.ClaudeEffort, s.AgyEffort = q.ClaudeEffort, q.AgyEffort
	s.ClaudeModel, s.AgyModel = q.ClaudeModel, q.AgyModel
	s.Model = q.Model
	s.Effort = q.Effort
	s.Write = q.Write
	s.Status = "等待中"
	s.Progress = "等待可用执行名额"
	s.Actual = ""
	if q.Compact {
		s.append(chatMessage{Label: "DevDeck", Body: body, User: true, Maintenance: true})
	} else {
		label := "你"
		if q.ImageURL != "" {
			label += " · 附图 1 张（本地未保存）"
		}
		if q.FastTier != "" {
			label += " · Fast 请求"
		}
		s.append(chatMessage{Label: label, Body: body, User: true, Context: true})
	}
	return nil
}

// activeCount 仅统计当前项目中尚未归档的会话。
func (store *chatStore) activeCount(dirs map[string]string) int {
	n := 0
	for _, s := range store.items {
		if s.Status != "已归档" && s.Dir != "" && dirs[s.Project] == s.Dir {
			n++
		}
	}
	return n
}

var stepPattern = regexp.MustCompile(`^\s*(?:[-*+]\s+\[[ xX]\]|[0-9]{1,2}[.)、])\s*(.+)$`)

// parsePlan 仅解析代码块外的任务，完成状态由用户确认。
func parsePlan(body string) []planStep {
	var steps []planStep
	code := false
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "\x60\x60\x60") || strings.HasPrefix(line, "~~~") {
			code = !code
			continue
		}
		if code {
			continue
		}
		if match := stepPattern.FindStringSubmatch(line); match != nil {
			text := strings.TrimSpace(match[1])
			if text != "" && len(text) <= 1500 {
				steps = append(steps, planStep{Text: text})
			}
			if len(steps) == 30 {
				break
			}
		}
	}
	return steps
}
