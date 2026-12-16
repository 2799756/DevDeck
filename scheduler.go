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

// stop 支持取消排队和运行中的任务，并立即撤销待确认操作。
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

// noteSharedFiles 只比较并行任务主动上报的文件，不把整目录快照当作写入证据。
func (store *chatStore) noteSharedFiles(s *chatSession, paths []string) {
	job := store.jobs[s.ID]
	if job == nil || !s.Write {
		return
	}
	if job.edited == nil {
		job.edited = make(map[string]bool)
	}
	root := writeRoot(job.dir)
	for _, name := range paths {
		if filepath.IsAbs(name) {
			rel, err := filepath.Rel(job.dir, name)
			if err != nil {
				continue
			}
			name = rel
		}
		name = filepath.ToSlash(filepath.Clean(name))
		if len(name) > 1024 || !reviewable(name) {
			continue
		}
		key := strings.ToUpper(name)
		if len(job.edited) < 1024 {
			job.edited[key] = true
		}
		for id, other := range store.jobs {
			if id == s.ID || !other.edited[key] || root != writeRoot(other.dir) {
				continue
			}
			if peer := store.find(id); peer != nil {
				s.SharedFile, peer.SharedFile = name, name
				s.saved, peer.saved = false, false
			}
		}
	}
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
		conflict := q.Write && store.overlappingWrite(s.Dir, true)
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
		if err := s.startChecked(q, dirs, start); err != nil {
			store.update(agentEvent{ID: q.ID, Stage: "启动", Body: err.Error(), Done: true, Failed: true})
			continue
		}
		// 从实际启动时计时，排除等待并发名额的时间。
		s.Started = time.Now().UnixMilli()
		s.Status, s.Progress = "进行中", "正在启动"
	}
	clear(store.queue[len(pending):])
	store.queue = pending
	return changed
}

// workspaceChats 向独立分组提供失关联记录，禁止直接对原目录执行操作。
func (store *chatStore) workspaceChats(dirs map[string]string, selected int) ([]chatSession, error) {
	if err := store.ensureBody(store.find(selected)); err != nil {
		return nil, err
	}
	list := store.snapshot(dirs, selected)
	for _, s := range store.items {
		if s.belongsTo(dirs) {
			continue
		}
		item := chatSession{ID: s.ID, Title: s.Title, Lead: s.Lead, Helper: s.Helper, Status: s.Status, Detached: true}
		if len(s.Stats) > 0 {
			daily := s.dailyUsage()
			item.Today = &daily
		}
		if s.ID == selected {
			item.Messages = s.Messages
		}
		list = append(list, item)
	}
	return list, nil
}

// releaseBodies 释放后台已落盘会话的正文，保持摘要可用。
func (store *chatStore) releaseBodies(selected int) {
	for _, s := range store.items {
		if s.ID != selected && s.saved && !s.interrupted() && !s.lazy {
			s.Messages = nil
			s.lazy = true
		}
	}
}

// batch 在归档或删除前复核整批编号，避免部分执行后才发现重复项。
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
	}
	for _, id := range ids {
		if err := store.handle(chatCommand{ID: id, Action: action}, dirs); err != nil {
			return err
		}
	}
	return nil
}
