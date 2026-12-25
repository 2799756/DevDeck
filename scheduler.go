package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// capacity 限制并发进程数，默认允许三个会话。
func (store *chatStore) capacity() int {
	if store.limit == 0 {
		return 3
	}
	return store.limit
}

// stop 支持取消排队和运行中的任务，并立即撤销待确认操作；协作期子线程则停止所属主会话。
func (store *chatStore) stop(s *chatSession) {
	if job := store.jobs[s.ID]; job != nil {
		job.stopping = true
		job.cancel()
		s.Progress, s.Status = "正在停止", "进行中"
		s.Approval, s.ApprovalID = "", ""
		s.Interaction = nil
		s.saved = false
		return
	}
	for i, q := range store.queue {
		if q.ID == s.ID {
			store.queue = slices.Delete(store.queue, i, i+1)
			store.update(agentEvent{ID: s.ID, Stage: "已停止", Done: true})
			return
		}
	}
	if s.ParentID > 0 {
		if parent := store.find(s.ParentID); parent != nil && slices.Contains(parent.ActiveSubtasks, s.ID) && store.jobs[parent.ID] != nil {
			store.stop(parent)
		}
	}
}

// writeRoot 解析目录别名，按 Windows 不区分大小写的路径边界比较。
func writeRoot(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return strings.TrimRight(strings.ToUpper(filepath.Clean(dir)), string(filepath.Separator)) + string(filepath.Separator)
}

// writeConflict 撤销和审查写入须等待目录内所有写入会话结束。
func (store *chatStore) writeConflict(dir string) bool {
	return store.overlappingWrite(dir, false)
}

// overlappingWrite 普通会话允许共用同一目录，嵌套项目仍需互斥。
func (store *chatStore) overlappingWrite(dir string, allowSame bool) bool {
	var target string
	for id, job := range store.jobs {
		if s := store.find(id); s != nil && s.Write {
			if target == "" {
				target = writeRoot(dir)
			}
			active := writeRoot(job.dir)
			if allowSame && active == target {
				continue
			}
			if strings.HasPrefix(active, target) || strings.HasPrefix(target, active) {
				return true
			}
		}
	}
	return false
}

// schedule 在串行事件循环中按顺序启动符合条件的任务，启动前重新检查目录。
func (store *chatStore) schedule(dirs map[string]string, start func(agentRequest, string) error) bool {
	changed := false
	pending := store.queue[:0]
	for _, q := range store.queue {
		s := store.find(q.ID)
		if s == nil {
			continue
		}
		if !s.belongsTo(dirs) || q.Project != s.Project {
			store.update(agentEvent{ID: q.ID, Stage: "已停止", Done: true})
			changed = true
			continue
		}
		conflict := q.Write && (store.overlappingWrite(s.Dir, true) || store.hasFamilyWriteBusy(s, s.Dir))
		free := store.capacity() - len(store.jobs)
		for _, job := range store.jobs {
			if job.parallel {
				free--
			}
		}
		q.parallel = q.Second != "" && free >= 2
		limited := false
		for _, p := range []agentProfile{q.codex, q.claude} {
			if p.Name != "" && store.running(p.Name) >= p.capacity() {
				limited = true
			}
		}
		if free <= 0 || conflict || limited {
			q.waited = true
			s.Progress = "等待可用执行名额"
			if limited {
				s.Progress = "等待实例并发名额"
			}
			if conflict {
				s.Progress = "等待父目录或子目录的写入任务结束"
			}
			pending = append(pending, q)
			continue
		}
		changed = true
		s.saved = false
		if q.Helper != "" {
			q.createSubtasks = func(specs []subtaskSpec) []int {
				return store.createSubtasks(q.ID, q, specs)
			}
		}
		if err := s.startChecked(q, dirs, start); err != nil {
			store.update(agentEvent{ID: q.ID, Stage: "启动", Body: err.Error(), Done: true, Failed: true})
			continue
		}
		// CLI 等待协议就绪再计时，API、压缩和协作流程保留任务级计时。
		s.Started = 0
		if q.Lead == "API" || q.Compact || q.Helper != "" {
			s.Started = time.Now().UnixMilli()
		}
		s.Status, s.Progress = "进行中", "正在工作中"
	}
	clear(store.queue[len(pending):])
	store.queue = pending
	return changed
}

// workspaceChats 为完整工作区读取选中会话的全部消息。
func (store *chatStore) workspaceChats(dirs map[string]string, selected int) ([]chatSession, error) {
	return store.workspaceList(dirs, selected, false)
}

// workspaceList 失关联记录沿用完整读取，选中主会话及其直属子线程加载完整正文。
func (store *chatStore) workspaceList(dirs map[string]string, selected int, paged bool) ([]chatSession, error) {
	s := store.find(selected)
	if s != nil && (!paged || !s.belongsTo(dirs) || !s.canPageHistory() || s.ParentID > 0) {
		if err := store.ensureBody(s); err != nil {
			return nil, err
		}
	}
	if selected > 0 {
		for _, c := range store.childSessions(selected) {
			if c.belongsTo(dirs) {
				if err := store.ensureBody(c); err != nil {
					return nil, err
				}
			}
		}
	}
	list := store.sessionSummaries(dirs, selected, paged)
	for _, s := range store.items {
		if s.belongsTo(dirs) {
			continue
		}
		item := chatSession{ID: s.ID, ParentID: s.ParentID, SubTask: s.SubTask, Title: s.Title, Lead: s.Lead, Helper: s.Helper, Status: s.Status, Detached: true}
		if len(s.Stats) > 0 {
			daily := s.dailyUsage()
			item.Today = &daily
		}
		if s.ID == selected || (selected > 0 && s.ParentID == selected) {
			item.Messages = s.Messages
		}
		list = append(list, item)
	}
	return list, nil
}

// releaseBodies 释放后台已落盘会话的正文，保留当前主会话及其直属子线程正文。
func (store *chatStore) releaseBodies(selected int) {
	for _, s := range store.items {
		if s.ID != selected && !(selected > 0 && s.ParentID == selected) && s.saved && !s.interrupted() && !s.lazy {
			s.Messages = nil
			s.lazy = true
		}
	}
}

// batch 在归档或删除前复核整批编号，避免部分执行后才发现重复项，并兼容父会话级联删除子线程。
func (store *chatStore) batch(ids []int, action string, dirs map[string]string) error {
	if len(ids) == 0 {
		return fmt.Errorf("请先选择会话")
	}
	seen := make(map[int]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			return fmt.Errorf("重复的会话编号：%d", id)
		}
		seen[id] = true
		s := store.find(id)
		if s == nil || s.interrupted() || store.jobs[id] != nil || action == "delete" && s.Status != "已归档" {
			return fmt.Errorf("所选会话状态已改变")
		}
		if action == "archive" && s.ParentID == 0 {
			for _, c := range store.childSessions(s.ID) {
				if c.interrupted() || store.jobs[c.ID] != nil {
					return fmt.Errorf("所选会话状态已改变")
				}
			}
		}
	}
	for _, id := range ids {
		if action == "delete" && store.find(id) == nil {
			continue
		}
		if err := store.handle(chatCommand{ID: id, Action: action}, dirs); err != nil {
			return err
		}
	}
	return nil
}
