package main

import (
	"context"
	"time"
)

type reviewController struct {
	serial int
	cancel context.CancelFunc
	round  *roundChanges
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

// handle 仅对已预览的同一文件签发一次性操作；普通 Git 视图始终只读。
func (c *reviewController) handle(p *workspacePacket, s *chatStore, cmd chatCommand, dispatch func(func())) {
	if cmd.Action == "closeReview" {
		c.close(p)
		return
	}
	req := cmd.Review
	dir := p.State.dirs[req.Project]
	item := s.find(cmd.ID)
	if cmd.ID <= 0 || cmd.ID != p.Selected || dir == "" || item != nil && (item.Project != req.Project || item.Dir != dir) {
		c.close(p)
		p.Notice = "项目或会话已变化，请重新打开变更"
		return
	}
	round := s.findRound(cmd.ID, req.Project, dir)
	message := ""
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
		result := inspectReview(ctx, dir, req, cmd.ID, snapshot)
		if message != "" {
			result.Message = message + " " + result.Message
		}
		dispatch(func() {
			if c.serial != seq || p.Selected != cmd.ID || p.State.dirs[req.Project] != dir {
				return
			}
			if s.writeConflict(dir) || round != s.findRound(cmd.ID, req.Project, dir) {
				result.Token = ""
			}
			p.Review = &result
		})
	}()
}
