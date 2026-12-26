package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

const historyPageSize = 60

// refreshHistoryKey 为尚未带版本的旧记录生成进程内标识。
func (s *chatSession) refreshHistoryKey() { s.historyKey = id() }

type historyWindow struct {
	Key          string
	Start, Total int
	Messages     []chatMessage
}

// historyPage 仅从已发布会话定位数据库记录，按消息主键读取指定位置之前的一页。
func (d *dashboard) historyPage(r *http.Request) (historyWindow, error) {
	var page historyWindow
	q := r.URL.Query()
	session, err := strconv.Atoi(q.Get("id"))
	if err != nil || session <= 0 || q.Get("key") == "" {
		return page, fmt.Errorf("会话参数无效")
	}
	d.mu.Lock()
	db := d.history
	var s chatSession
	for i := range d.latest.Chats {
		v := &d.latest.Chats[i]
		if v.ID == session && v.HistoryKey == q.Get("key") && !v.Detached {
			s = *v
			break
		}
	}
	d.mu.Unlock()
	if db == nil || s.historyDir == "" || s.HistoryCount < 1 {
		return page, fmt.Errorf("会话已更新，请重新加载")
	}
	end, err := strconv.Atoi(q.Get("before"))
	if err != nil || end < 1 || end > s.HistoryCount {
		return page, fmt.Errorf("历史消息位置无效")
	}
	page.Key, page.Total, page.Start = s.HistoryKey, s.HistoryCount, max(0, end-historyPageSize)
	rows, err := db.QueryContext(r.Context(), `SELECT m.seq,m.data FROM sessions s JOIN messages m ON m.session_id=s.id
 WHERE s.id=? AND s.project=? AND s.dir=? AND s.message_count=?
 AND coalesce(json_extract(s.header,'$.LastMessageAt'),0)=?
 AND (json_extract(s.header,'$.HistoryKey') IS NULL OR json_extract(s.header,'$.HistoryKey')=?)
 AND m.seq>=? AND m.seq<? ORDER BY m.seq`, s.ID, s.Project, s.historyDir, s.HistoryCount, s.LastMessageAt, s.HistoryKey, page.Start, end)
	if err != nil {
		return page, fmt.Errorf("读取历史消息失败：%w", err)
	}
	defer rows.Close()
	page.Messages = make([]chatMessage, 0, end-page.Start)
	for rows.Next() {
		var seq int
		var raw []byte
		var m chatMessage
		if err = rows.Scan(&seq, &raw); err != nil {
			return page, err
		}
		if seq != page.Start+len(page.Messages) || json.Unmarshal(raw, &m) != nil {
			return page, fmt.Errorf("历史消息异常")
		}
		page.Messages = append(page.Messages, m)
	}
	if err = rows.Err(); err != nil {
		return page, err
	}
	if len(page.Messages) != end-page.Start {
		return page, fmt.Errorf("历史消息已变更或缺失，请重新加载")
	}
	return page, nil
}
