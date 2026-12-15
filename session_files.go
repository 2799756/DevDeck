package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// sessionPath 每个会话独立存储，首行是摘要，第二行是按需加载的正文。
func (store *chatStore) sessionPath(id int) string {
	return filepath.Join(store.file+".d", fmt.Sprintf("%d.jsonl", id))
}

// loadChats 仅扫描摘要，首次升级时保留原始历史，标记迁移后不重复导入。
func loadChats(file string) (*chatStore, error) {
	store := &chatStore{file: file, jobs: agentSessions{}}
	dir := file + ".d"
	marker := filepath.Join(dir, "version")
	if version, err := os.ReadFile(marker); os.IsNotExist(err) {
		data, err := os.ReadFile(file)
		if os.IsNotExist(err) {
			return store, nil
		}
		if err != nil {
			return store, err
		}
		var legacy []*chatSession
		if err = json.Unmarshal(data, &legacy); err != nil {
			return store, err
		}
		for _, s := range legacy {
			if s == nil || s.ID <= 0 || store.find(s.ID) != nil {
				continue
			}
			s.recoverInterrupted()
			store.items = append(store.items, s)
		}
		if err = store.save(); err != nil {
			return store, err
		}
		return store, nil
	} else if err != nil {
		return store, err
	} else if string(version) != "1" {
		return store, fmt.Errorf("无法读取未知版本的会话记录")
	}
	if pref, e := os.ReadFile(filepath.Join(dir, "parallelism")); e == nil && len(pref) == 1 && pref[0] >= '1' && pref[0] <= '8' {
		store.limit = int(pref[0] - '0')
		store.storedLimit = store.limit
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return store, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		if !entry.Type().IsRegular() {
			store.skippedSessions++
			continue
		}
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			store.skippedSessions++
			continue
		}
		line, err := bufio.NewReader(f).ReadBytes('\n')
		f.Close()
		s := new(chatSession)
		if err != nil || json.Unmarshal(line, s) != nil || s.ID <= 0 || filepath.Base(store.sessionPath(s.ID)) != entry.Name() {
			store.skippedSessions++
			continue
		}
		s.lazy, s.saved = true, true
		if s.interrupted() || len(s.Follows) > 0 {
			if err := store.ensureBody(s); err != nil {
				store.skippedSessions++
				continue
			}
			s.recoverInterrupted()
		}
		store.items = append(store.items, s)
	}
	store.initUsage()
	sort.Slice(store.items, func(i, j int) bool { return store.items[i].ID > store.items[j].ID })
	return store, nil
}

// interrupted 判断退出时尚未结束的会话。
func (s *chatSession) interrupted() bool {
	return s.Status == "进行中" || s.Status == "待确认" || s.Status == "等待中"
}

// recoverInterrupted 保留中断记录，防止后续把未完成的问题当作有效上下文。
func (s *chatSession) recoverInterrupted() {
	if len(s.Follows) > 0 {
		s.Follows = s.Follows[:min(3, len(s.Follows))]
		s.Follows[0].Paused = true
		s.saved = false
	}
	if !s.interrupted() {
		return
	}
	s.Status = "失败"
	s.Interaction = nil
	s.Progress = "上次运行已中断"
	s.Diagnosis = "上次运行已中断。先检查已执行的操作，再决定是否回填问题。"
	s.Baseline = nil
	s.ClaudeCost = nil
	s.Approval, s.ApprovalID, s.Partial = "", "", ""
	s.excludeLastPrompt()
	s.append(chatMessage{Label: "DevDeck", Body: "上次运行已中断，未自动重试。"})
	s.saved = false
}

// excludeLastPrompt 排除未成功执行的上一条用户消息。
func (s *chatSession) excludeLastPrompt() {
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].User {
			s.Messages[i].Context = false
			return
		}
	}
}

// ensureBody 校验会话归属后读取正文，读取失败不覆盖原记录。
func (store *chatStore) ensureBody(s *chatSession) error {
	if s == nil || !s.lazy {
		return nil
	}
	f, err := os.Open(store.sessionPath(s.ID))
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var meta chatSession
	if dec.Decode(&meta) != nil || meta.ID != s.ID || meta.Dir != s.Dir || meta.Project != s.Project {
		return fmt.Errorf("历史记录归属异常")
	}
	var messages []chatMessage
	if err = dec.Decode(&messages); err != nil {
		return fmt.Errorf("无法读取会话正文：%w", err)
	}
	s.Messages, s.lazy = messages, false
	return nil
}

// save 每次只写有变更的会话，临时回复与待确认内容不落盘。
func (store *chatStore) save() error {
	dir := store.file + ".d"
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	for _, s := range store.items {
		if s.saved {
			continue
		}
		if err := store.ensureBody(s); err != nil {
			return err
		}
		meta := *s
		meta.Messages = nil
		meta.Interaction = nil
		meta.Approval, meta.ApprovalID, meta.Partial = "", "", ""
		header, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		body, err := json.Marshal(s.Messages)
		if err != nil {
			return err
		}
		if err = atomicWrite(store.sessionPath(s.ID), append(append(header, '\n'), body...)); err != nil {
			return err
		}
		s.saved = true
	}
	if store.limit != store.storedLimit {
		if err := atomicWrite(filepath.Join(dir, "parallelism"), []byte(fmt.Sprint(store.capacity()))); err != nil {
			return err
		}
		store.storedLimit = store.limit
	}
	if err := store.saveUsage(); err != nil {
		return err
	}
	marker := filepath.Join(dir, "version")
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		return atomicWrite(marker, []byte("1"))
	} else {
		return err
	}
}
