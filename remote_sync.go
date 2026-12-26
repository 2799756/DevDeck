package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"sync"
)

// 仅缓存行摘要。断线期间的多次修改在重连时合并为最终状态，不保留对话副本。
type remoteBaseline struct {
	cursor, project, selected string
	rows                      map[string][32]byte
	order                     []string
}
type remoteSync struct {
	mu     sync.Mutex
	recent []remoteBaseline
}

func (s *remoteSync) frame(project, selected, cursor string, rows []remoteSession, initial bool) (string, []byte) {
	next := remoteBaseline{project: project, selected: selected, rows: make(map[string][32]byte, len(rows)), order: make([]string, 0, len(rows))}
	for i := range rows {
		b, _ := json.Marshal(&rows[i])
		next.rows[rows[i].ID] = sha256.Sum256(b)
		next.order = append(next.order, rows[i].ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var prev remoteBaseline
	for _, item := range s.recent {
		if item.cursor == cursor && item.project == project && item.selected == selected {
			prev = item
			break
		}
	}
	var frame []byte
	if prev.rows == nil {
		frame = eventBytes("snapshot", rows)
	} else {
		remove, upsert := []string{}, []remoteSession{}
		reordered := false
		for i, id := range next.order {
			if i >= len(prev.order) || prev.order[i] != id {
				reordered = true
			}
			if prev.rows[id] != next.rows[id] {
				upsert = append(upsert, rows[i])
			}
		}
		for _, id := range prev.order {
			if _, ok := next.rows[id]; !ok {
				remove = append(remove, id)
			}
		}
		if !initial && !reordered && len(remove)+len(upsert) == 0 {
			return cursor, nil
		}
		frame = eventBytes("delta", object{"remove": remove, "upsert": upsert, "order": next.order})
	}
	next.cursor = remoteToken()
	if len(s.recent) >= 32 {
		s.recent = s.recent[1:]
	}
	s.recent = append(s.recent, next)
	// 保留事件名为首行，浏览器在分发事件前更新 lastEventId。
	return next.cursor, bytes.Replace(frame, []byte("\ndata: "), []byte("\nid: "+next.cursor+"\ndata: "), 1)
}
