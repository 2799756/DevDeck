package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"orvix/internal/mobilemodel"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 远程端只接收文本，不序列化原始消息、工具调用、审批参数或项目配置。
type remoteMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
	Time string `json:"time"`
}

type remoteSession struct {
	Selection  *mobilemodel.Selection `json:"selection,omitempty"`
	ID         string                 `json:"id"`
	Title      string                 `json:"title"`
	Project    string                 `json:"project"`
	Status     string                 `json:"status"`
	Summary    string                 `json:"summary"`
	Time       string                 `json:"time"`
	Messages   []remoteMessage        `json:"messages"`
	Version    string                 `json:"version"`
	CanControl bool                   `json:"canControl"`
	Writes     bool                   `json:"writes"`
	ApprovalID string                 `json:"approvalId"`
	Approval   string                 `json:"approval"`
	Questions  []string               `json:"questions"`
	HasChanges bool                   `json:"hasChanges"`
	Before     int                    `json:"before"`
	HistoryKey string                 `json:"historyKey"`
}

type remoteHistoryPage struct {
	Messages []remoteMessage `json:"messages"`
	Before   int             `json:"before"`
}

var errRemoteSessionChanged = errors.New("会话已更新或不可访问")

// 对包含空格的路径也隐藏至行尾或引号。先脱敏再截断，避免截断导致凭据规则失效。
var remoteAbsolutePath = regexp.MustCompile(`(?i)(?:[a-z]:[\\/]|\\\\|/[^/\s])[^"'\r\n]*`)

func remoteText(s string) string {
	return remoteAbsolutePath.ReplaceAllString(redactExcerpt(s), "[路径]")
}

func remoteTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).Format("01-02 15:04")
}

// remoteSessionViews 从一个已发布版本取数，不修改桌面选择。只为当前手机会话读取正文。
func (d *dashboard) remoteSessionViews(project, selected string) []remoteSession {
	out := []remoteSession{}
	d.mu.Lock()
	state := d.latest.State
	var chats []chatSession
	if project != "" && state.dirs[project] != "" {
		for i := range d.latest.Chats {
			s := &d.latest.Chats[i]
			// sessionSummaries 已校验工作树归属并清空 Dir；失联项由 workspaceList 另行标记。
			if s.Project != project || s.ParentID != 0 || s.Detached || s.ID <= 0 || s.Status == "已归档" {
				continue
			}
			chats = append(chats, *s)
		}
	}
	db := d.history
	d.mu.Unlock()
	p := slices.IndexFunc(state.Projects, func(p workspaceProject) bool { return p.ID == project })
	if p < 0 {
		return out
	}
	name := truncateRunes(remoteText(state.Projects[p].Name), 64)
	slices.SortStableFunc(chats, func(a, b chatSession) int {
		if (a.Status == "待确认") != (b.Status == "待确认") {
			if a.Status == "待确认" {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.LastMessageAt, a.LastMessageAt)
	})
	for _, s := range chats[:min(300, len(chats))] {
		v := remoteSession{
			ID: strconv.Itoa(s.ID), Project: name, Title: truncateRunes(remoteText(s.Title), 80),
			Time: remoteTime(s.LastMessageAt), Messages: []remoteMessage{}, Questions: []string{},
			Version: remoteVersion(&s), HasChanges: s.HasReview && s.ReviewCount > 0 && s.remoteRoundID != "",
			CanControl: remoteSafeSession(&s), Writes: s.Write,
		}
		switch s.Status {
		case "待确认":
			v.Status = "待回复"
		case "进行中", "等待中":
			v.Status = "运行中"
		case "已完成", "已停止":
			v.Status = s.Status
		default:
			v.Status = "失败"
		}
		v.Summary = v.Status
		switch s.Status {
		case "等待中", "已停止", "超时":
			v.Summary = s.Status
		}
		if v.ID == selected {
			if v.CanControl {
				pick := remotePick(&s)
				v.Selection = &pick
			}
			if remoteApproval(&s) {
				v.ApprovalID, v.Approval = s.ApprovalID, s.Approval
			} else if remoteQuestion(&s) {
				v.ApprovalID, v.Approval = s.ApprovalID, "等待回答"
				for _, q := range s.Interaction.Questions {
					v.Questions = append(v.Questions, truncateRunes(remoteText(q.Question), 2048))
				}
			}
			v.HistoryKey = remoteHistoryKey(&s)
			end := max(s.HistoryCount, len(s.Messages))
			if len(s.Messages) == 0 && s.HistoryCount > 0 && s.HistoryKey != "" {
				page, err := remoteSavedMessages(context.Background(), db, s, end)
				if err == nil {
					s.Messages = page
				} else {
					v.Summary = "历史暂不可用"
					end = 0
				}
			}
			v.Messages, v.Before = remoteMessages(s, end)
			if n := len(v.Messages); n > 0 && v.Summary == v.Status {
				v.Summary = truncateRunes(strings.Join(strings.Fields(v.Messages[n-1].Text), " "), 80)
			}
		}
		out = append(out, v)
	}
	return out
}

// remoteSavedMessages 仅将已核对的会话交给已有历史分页逻辑，不再从实时列表按编号查找。
func remoteSavedMessages(ctx context.Context, db *sql.DB, s chatSession, before int) ([]chatMessage, error) {
	snapshot := &dashboard{history: db, latest: workspacePacket{Chats: []chatSession{s}}}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	q := url.Values{"id": {strconv.Itoa(s.ID)}, "key": {s.HistoryKey}, "before": {strconv.Itoa(before)}}
	req := (&http.Request{URL: &url.URL{RawQuery: q.Encode()}}).WithContext(ctx)
	page, err := snapshot.historyPage(req)
	return page.Messages, err
}

func remoteHistoryKey(s *chatSession) string {
	if s.HistoryKey != "" {
		return s.HistoryKey
	}
	return remoteVersion(s)
}

func (d *dashboard) remoteSnapshot(project, dir, id string) (chatSession, *sql.DB, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if project != "" && dir != "" && d.latest.State.dirs[project] == dir && slices.ContainsFunc(d.latest.State.Projects, func(p workspaceProject) bool { return p.ID == project }) {
		for i := range d.latest.Chats {
			s := &d.latest.Chats[i]
			if s.ID > 0 && strconv.Itoa(s.ID) == id && s.Project == project && s.ParentID == 0 && !s.Detached && s.Status != "已归档" {
				return *s, d.history, nil
			}
		}
	}
	return chatSession{}, nil, errRemoteSessionChanged
}

func (d *dashboard) remoteHistory(ctx context.Context, project, dir, id, key string, before int) (any, error) {
	s, db, err := d.remoteSnapshot(project, dir, id)
	if err != nil || key == "" || remoteHistoryKey(&s) != key || before < 1 {
		return nil, errRemoteSessionChanged
	}
	if s.HistoryKey != "" {
		s.Messages, err = remoteSavedMessages(ctx, db, s, before)
		if err != nil {
			return nil, errRemoteSessionChanged
		}
	} else if before <= len(s.Messages) {
		s.Messages = s.Messages[:before]
	} else {
		return nil, errRemoteSessionChanged
	}
	s.Partial = ""
	messages, next := remoteMessages(s, before)
	current, _, err := d.remoteSnapshot(project, dir, id)
	if err != nil || remoteHistoryKey(&current) != key || ctx.Err() != nil {
		return nil, errRemoteSessionChanged
	}
	return remoteHistoryPage{Messages: messages, Before: next}, nil
}

func remoteMessages(s chatSession, end int) ([]remoteMessage, int) {
	out := []remoteMessage{}
	remaining := 64 << 10
	appendText := func(role, body string, at int64) bool {
		text := remoteText(body)
		// 单条过长可截断，整页装不下的下一条留给前页。
		if len(text) > remaining && len(out) > 0 {
			return false
		}
		text = truncateHeadTailBytes(text, remaining)
		if text != "" {
			out = append(out, remoteMessage{Role: role, Text: text, Time: remoteTime(at)})
			remaining -= len(text)
		}
		return true
	}
	appendText("assistant", s.Partial, 0)
	for i := len(s.Messages) - 1; i >= max(0, len(s.Messages)-historyPageSize) && remaining > 0; i-- {
		m := s.Messages[i]
		if m.Role != "" || m.Maintenance || (!m.User && !m.Context) {
			end--
			continue
		}
		role := "assistant"
		if m.User {
			role = "user"
		}
		body := m.Body
		if m.User && len(m.ImageIDs) > 0 {
			body = "〔附图 " + strconv.Itoa(len(m.ImageIDs)) + " 张〕\n" + body
		}
		if !appendText(role, body, m.At) {
			break
		}
		end--
	}
	slices.Reverse(out)
	return out, end
}
