package main

import (
	"context"
	"time"
)

type reviewController struct {
	writing bool
	serial  int
	cancel  context.CancelFunc
	round   *roundChanges
}

// close 取消旧预览，迟到的后台结果不能覆盖新会话。
func (c *reviewController) close(p *workspacePacket) {
	c.serial++
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.round = nil
	p.Review = nil
}

// handle 将一次性撤销操作绑定到预览的检查点和文件，Git 写入需匹配预览摘要。
func (c *reviewController) handle(p *workspacePacket, s *chatStore, cmd chatCommand, dispatch func(func())) {
	if c.writing {
		// 关闭只隐藏预览，保留写入上下文和调度锁。
		if cmd.Action == "closeReview" {
			p.Review = nil
			return
		}
		p.Notice = "Git 操作进行中"
		return
	}
	if cmd.Action == "closeReview" {
		c.close(p)
		return
	}
	req := cmd.Review
	root := p.State.dirs[req.Project]
	dir := root
	item := s.find(cmd.ID)
	if req.Project == standaloneChat || cmd.ID <= 0 || cmd.ID != p.Selected || dir == "" || item != nil && (item.Project != req.Project || !item.belongsTo(p.State.dirs)) {
		c.close(p)
		p.Notice = "项目或会话已变化，请重新打开变更"
		return
	}
	// 尚未发送的草稿也可选择已有工作树，审查必须与文件树指向同一目录。
	if item == nil && cmd.Request.WorktreeDir != "" {
		tree, err := registeredWorktree(root, cmd.Request.WorktreeDir)
		if err != nil {
			c.close(p)
			p.Notice = err.Error()
			return
		}
		dir = tree
	}
	if item != nil {
		dir = item.Dir
		if item.WorktreeDir != "" {
			if _, err := registeredWorktree(root, dir); err != nil {
				c.close(p)
				p.Notice = err.Error()
				return
			}
		}
	}
	round := s.findRoundByID(cmd.ID, req.Project, dir, req.RoundID)
	message := ""
	if cmd.Action == "gitAction" {
		v := p.Review
		if (req.Op == "branch" || req.Op == "switch") && (len(s.jobs) > 0 || len(s.queue) > 0) {
			p.Notice = "请等待 Agent 任务结束后切换分支"
			return
		}
		if v == nil || v.Busy || v.Git == nil || v.Git.Stamp == "" || v.Git.Stamp != req.Stamp || v.Session != cmd.ID || v.Mode != req.Mode || v.Project != req.Project || v.Path != req.Path || s.writeConflict(dir) {
			p.Notice = "预览已失效或存在写入任务，请刷新"
			return
		}
		c.writing = true
	}
	if cmd.Action == "undoFile" {
		v := p.Review
		if v == nil || v.Busy || v.Token == "" || req.Token != v.Token || v.Mode != "round" || req.Mode != v.Mode || v.Session != cmd.ID || v.Project != req.Project || req.Path != v.Path || round == nil || round != c.round {
			c.close(p)
			p.Notice = "撤销请求已过期，请重新查看文件"
			return
		}
		if s.writeConflict(dir) {
			message = "该目录有写入任务，请等任务结束后再操作"
		} else if err := round.restoreFile(req.Path); err != nil {
			message = err.Error()
		} else if round.files[req.Path].undone {
			message = "已撤销此文件的本轮变更，暂存区未修改"
		} else {
			message = "已重做此文件的变更，暂存区未修改"
		}
	}
	var previous *reviewView
	if cmd.Action == "review" && req.FileOnly {
		previous = p.Review
	}
	c.close(p)
	seq := c.serial
	c.round = round
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	c.cancel = cancel
	p.Review = &reviewView{Session: cmd.ID, Project: req.Project, Mode: req.Mode, Path: req.Path, Busy: true}
	// 冻结撤销状态供异步读取，文件正文为不可变切片。
	var snapshot *roundChanges
	if round != nil && req.Mode == "round" {
		copyRound := *round
		copyRound.files = make(map[string]*filePair, len(round.files))
		for k, pair := range round.files {
			f := *pair
			copyRound.files[k] = &f
		}
		snapshot = &copyRound
	}
	go func() {
		defer cancel()
		if cmd.Action == "gitAction" {
			message = applyGit(ctx, dir, req, cmd.ID)
			req.Path = ""
		}
		var result reviewView
		if req.Mode == "work" || req.Mode == "index" {
			result = previewGit(ctx, dir, req, cmd.ID, previous)
		} else {
			result = inspectReview(ctx, dir, req, cmd.ID, snapshot)
		}
		if message != "" {
			result.Message = message + " " + result.Message
		}
		dispatch(func() {
			if cmd.Action == "gitAction" {
				c.writing = false
			}
			if c.serial != seq || p.Selected != cmd.ID || p.State.dirs[req.Project] != root || s.find(cmd.ID) != item || item != nil && item.Dir != dir {
				return
			}
			// 写入期间已关闭弹窗时，仅通知结果。
			if cmd.Action == "gitAction" && p.Review == nil {
				p.Notice = message
				return
			}
			if req.Mode == "round" {
				result.Checkpoints = s.listCheckpoints(cmd.ID, req.Project, dir)
			}
			if s.writeConflict(dir) || round != s.findRoundByID(cmd.ID, req.Project, dir, req.RoundID) {
				result.Token = ""
			}
			p.Review = &result
		})
	}()
}
