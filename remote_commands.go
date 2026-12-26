package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"orvix/internal/mobilemodel"
	"slices"
	"strconv"
	"strings"
	"time"
)

const remoteImageLimit = 6
const remoteImagePayload = 16 << 20 // 12 MiB 原始图片的 Base64 编码

type remoteCommandRequest struct {
	Images                                []string               `json:"images,omitempty"`
	Selection                             *mobilemodel.Selection `json:"selection,omitempty"`
	RequestID                             string                 `json:"requestId"`
	Action, ID, Version, Text, ApprovalID string
	Answers                               []string
	AllowApprove                          bool `json:"-"`
	AllowWrite                            bool `json:"-"`
}

type remoteCommand struct {
	ctx          context.Context
	project, dir string
	request      remoteCommandRequest
	reply        chan remoteCommandResult
}

type remoteCommandResult struct {
	id  string
	err error
}

func (d *dashboard) runRemoteCommand(ctx context.Context, project, dir string, q remoteCommandRequest) (string, error) {
	win := d.window
	if win == nil {
		return "", errors.New("工作台未就绪")
	}
	c := &remoteCommand{ctx: ctx, project: project, dir: dir, request: q, reply: make(chan remoteCommandResult, 1)}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-win.done:
		return "", errors.New("工作台已退出")
	case win.commands <- chatCommand{remoteCommand: c}:
	}
	// 入队后由工作区核对撤权，已被接受的操作即使手机断网也应留下确定回执。
	select {
	case <-win.done:
		return "", errors.New("工作台已退出，操作结果待核对")
	case result := <-c.reply:
		return result.id, result.err
	}
}

// 只基于完整会话与工作区快照共有的字段，增量输出不改变轮次标识。
func remoteVersion(s *chatSession) string {
	data := fmt.Sprintf("%d:%d:%d:%s", s.ID, s.SendID, s.LastMessageAt, s.Status)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
}

func remoteSafeSession(s *chatSession) bool {
	return s != nil && (s.Lead == "Codex" || s.Lead == "Claude Code" || s.Lead == "Antigravity") && s.Project != standaloneChat && s.Status != "已归档" && !s.Detached &&
		s.ParentID == 0 && s.ForkOf == 0 && s.Parallel == nil && s.WorktreeDir == "" && !s.TreeApplying && !s.TreeWaiting &&
		s.Helper == "" && s.Second == "" && len(s.ActiveSubtasks) == 0 && len(s.Follows) == 0 &&
		(s.remoteTurn || !s.remoteMixedHistory && len(s.Parked) == 0 && s.PendingSummary == "") && !s.fullAccess && (!s.Write || s.RemoteWritable)
}

// 手机只能确认可完整展示的单次命令。敏感命令、密钥、文件与本轮授权留在主机。
func remoteApproval(s *chatSession) bool {
	if !remoteSafeSession(s) || !s.Write || s.Status != "待确认" || s.ApprovalID == "" || !strings.HasPrefix(s.Approval, "运行命令\n") || len(s.Approval) > 8192 || redactExcerpt(s.Approval) != s.Approval {
		return false
	}
	i := s.Interaction
	return i != nil && i.Agent == "Codex" && i.singleCommand && !i.TurnPermission && i.FileChange == nil && len(i.Questions) == 0
}

func remoteQuestion(s *chatSession) bool {
	if !remoteSafeSession(s) || s.Status != "待确认" || s.ApprovalID == "" || s.Approval == "" {
		return false
	}
	i := s.Interaction
	if i == nil || i.Agent != "Codex" || i.TurnPermission || i.FileChange != nil || len(i.Questions) == 0 || len(i.Questions) > 12 {
		return false
	}
	for _, q := range i.Questions {
		if q.IsSecret || q.Multi || q.ID == "" || strings.TrimSpace(q.Question) == "" || len(q.Options) > 0 && !q.IsOther {
			return false
		}
	}
	return true
}

func (c *remoteCommand) execute(store *chatStore, p *workspacePacket, writable bool) (string, error) {
	q := c.request
	dirs := p.State.dirs
	if err := c.ctx.Err(); err != nil {
		return "", err
	}
	if c.project == "" || c.project == standaloneChat || c.dir == "" || dirs[c.project] != c.dir {
		return "", errors.New("授权项目已失效")
	}
	if !writable && q.Action != "stop" {
		return "", errors.New("历史只读，已暂停操作")
	}
	if q.RequestID == "" || len(q.RequestID) > 128 {
		return "", errors.New("请求编号无效")
	}
	var s *chatSession
	cmd := chatCommand{KeepSelection: true}
	if q.Action != "new" {
		id, err := strconv.Atoi(q.ID)
		if err != nil || id <= 0 || strconv.Itoa(id) != q.ID {
			return "", errors.New("会话编号无效")
		}
		s = store.find(id)
		// 单次审批与发起写入任务分别授权，审批设备不能借此发送或停止任务。
		decision := q.AllowApprove && (q.Action == "approve" || q.Action == "reject")
		if !remoteSafeSession(s) || s.Project != c.project || !s.belongsTo(dirs) || s.Write && !q.AllowWrite && !decision {
			return "", errors.New("此会话仅支持在主机操作")
		}
		if q.Version != remoteVersion(s) {
			return "", errors.New("会话状态已改变，请刷新")
		}
		cmd.ID = id
	}
	switch q.Action {
	case "new", "send":
		if p.CLIBusy != "" || !validDir(c.dir) {
			return "", errors.New("主机 CLI 或项目目录暂不可用")
		}
		if q.ApprovalID != "" || len(q.Answers) != 0 {
			return "", errors.New("发送参数无效")
		}
		prompt := strings.TrimSpace(q.Text)
		if prompt == "" || len(prompt) > maxChatPromptBytes || strings.HasPrefix(prompt, "/") || strings.ContainsRune(prompt, 0) {
			return "", errors.New("请输入有效的普通文本消息")
		}
		cmd.Action = "send"
		cmd.SendID = time.Now().UnixMilli()
		req := agentRequest{Project: c.project, Prompt: prompt, remote: true}
		if s == nil {
			if q.ID != "" || q.Version != "" {
				return "", errors.New("新建任务不能指定会话或轮次")
			}
			cmd.ID = store.nextSubtaskID()
		} else {
			if s.interrupted() || store.jobs[s.ID] != nil {
				return "", errors.New("会话正在运行，请等待本轮完成")
			}
			cmd.SendID = max(cmd.SendID, s.SendID+1)
		}
		if err := p.applyRemotePick(store, &req, s, q); err != nil {
			return "", err
		}
		if len(q.Images) > 0 {
			if req.Lead != "Codex" && req.Lead != "Antigravity" {
				return "", errors.New("图片仅支持 Codex 和 Antigravity")
			}
			req.ImageURLs = q.Images
		}
		cmd.Request = req
	case "stop":
		job := store.jobs[s.ID]
		if !s.interrupted() || job != nil && (job.stopping || job.project != c.project || job.dir != c.dir) ||
			job == nil && !slices.ContainsFunc(store.queue, func(item agentRequest) bool { return item.ID == s.ID && item.Project == c.project }) {
			return "", errors.New("目标轮次已结束或正在停止")
		}
		cmd.Action, cmd.SendID = "stop", s.SendID
	case "approve", "reject":
		job := store.jobs[s.ID]
		if !q.AllowApprove || !remoteApproval(s) || s.ApprovalID != q.ApprovalID || job == nil || job.stopping || job.project != c.project || job.dir != c.dir || job.secret != nil {
			return "", errors.New("审批已失效或需在主机处理")
		}
		cmd.Action, cmd.ApprovalID = "decline", q.ApprovalID
		if q.Action == "approve" {
			cmd.Action = "accept"
		}
	case "answer", "deny":
		job := store.jobs[s.ID]
		if !remoteQuestion(s) || s.ApprovalID != q.ApprovalID || job == nil || job.stopping || job.project != c.project || job.dir != c.dir || job.secret != nil {
			return "", errors.New("问题已失效或需在主机处理")
		}
		cmd.Action, cmd.ApprovalID = "decline", q.ApprovalID
		if q.Action == "answer" {
			if _, err := inputResult(s.Interaction.Questions, q.Answers); err != nil {
				return "", err
			}
			cmd.Action, cmd.Answers = "answer", q.Answers
		}
	default:
		return "", errors.New("不支持该远程操作，请在主机处理")
	}
	if err := c.ctx.Err(); err != nil {
		return "", err
	}
	if err := store.handle(cmd, dirs); err != nil {
		return "", errors.New("主机未接受此操作，请检查会话状态、账号和项目设置")
	}
	return strconv.Itoa(cmd.ID), nil
}
