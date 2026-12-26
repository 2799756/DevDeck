package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const historySchema = `
CREATE TABLE sessions(id INTEGER PRIMARY KEY, project TEXT NOT NULL, dir TEXT NOT NULL, header TEXT NOT NULL, message_count INTEGER NOT NULL);
CREATE TABLE messages(session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, seq INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(session_id,seq)) WITHOUT ROWID;
CREATE TABLE daily_usage(day TEXT, project TEXT, agent TEXT, model TEXT, data TEXT NOT NULL, PRIMARY KEY(day,project,agent,model));
CREATE TABLE preferences(id INTEGER PRIMARY KEY CHECK(id=1), parallelism INTEGER NOT NULL);
INSERT INTO preferences VALUES(1,3);
` + imageSchema

const imageSchema = `
CREATE TABLE chat_images(session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE, id TEXT NOT NULL, url TEXT NOT NULL, PRIMARY KEY(session_id,id));
PRAGMA user_version=2;`

// migrateChatImages 一次性分离旧消息的原图和容量信息，失败时保留旧库。
func migrateChatImages(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(imageSchema + `
INSERT INTO chat_images(session_id,id,url)
SELECT m.session_id,json_extract(m.data,'$.ImageIDs['||img.key||']'),img.value
FROM messages m, json_each(m.data,'$.Images') img
WHERE instr(m.data,'"Images":[')>0
ON CONFLICT(session_id,id) DO NOTHING;
UPDATE messages SET data=json_set(json_remove(data,'$.Images'),'$.ImageBytes',
 (SELECT sum(length(value)) FROM json_each(messages.data,'$.Images')))
WHERE instr(data,'"Images":[')>0;`); err != nil {
		return err
	}
	return tx.Commit()
}

// openHistory 限制连接数和页缓存，外键约束应用于每次重新连接。
func openHistory(file string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return nil, err
	}
	path := strings.TrimSuffix(file, ".json") + ".sqlite"
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(3000)&_pragma=cache_size(-2048)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

// loadChats 首次导入旧记录，后续仅加载摘要与统计。
func loadChats(file string) (*chatStore, error) {
	store := &chatStore{file: file, jobs: agentSessions{}}
	db, err := openHistory(file)
	if err != nil {
		return store, err
	}
	store.db = db
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return store, err
	}
	switch version {
	case 0:
		legacy, err := legacyChats(file)
		if err != nil {
			return store, err
		}
		if legacy.skippedSessions != 0 {
			return store, fmt.Errorf("旧历史中有 %d 个异常会话，迁移未提交", legacy.skippedSessions)
		}
		legacy.initUsage()
		if err = legacy.persist(db, true); err != nil {
			return store, fmt.Errorf("迁移会话：%w", err)
		}
	case 1:
		if err := migrateChatImages(db); err != nil {
			return store, fmt.Errorf("迁移会话图片：%w", err)
		}
	case 2:
	default:
		return store, fmt.Errorf("不支持的会话数据库版本 %d", version)
	}
	if err := store.loadIndex(); err != nil {
		return store, fmt.Errorf("读取会话摘要：%w", err)
	}
	return store, nil
}

// loadIndex 先释放查询游标，再按需读取中断会话，避免占用唯一连接。
func (store *chatStore) loadIndex() error {
	if err := store.db.QueryRow("SELECT parallelism FROM preferences WHERE id=1").Scan(&store.limit); err != nil {
		return err
	}
	if store.limit < 1 || store.limit > 8 {
		return fmt.Errorf("并发设置无效")
	}
	store.storedLimit = store.limit
	rows, err := store.db.Query("SELECT id,project,dir,header,message_count FROM sessions ORDER BY id DESC")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var project, dir string
		var raw []byte
		var count int
		if err := rows.Scan(&id, &project, &dir, &raw, &count); err != nil {
			return err
		}
		s := new(chatSession)
		if json.Unmarshal(raw, s) != nil || s.ID != id || id <= 0 || s.Project != project || s.Dir != dir {
			store.skippedSessions++
			continue
		}
		s.lazy, s.saved = true, true
		s.historyCount = count
		// 旧库没有持久化版本号，首次改写前仍使用窗口内的随机标识。
		s.historyKey, s.HistoryKey = s.HistoryKey, ""
		if s.historyKey == "" {
			s.refreshHistoryKey()
		}
		s.CanSteer = false
		store.items = append(store.items, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range store.items {
		if s.interrupted() || len(s.Follows) > 0 {
			if err := store.ensureBody(s); err != nil {
				return err
			}
			s.recoverInterrupted()
		}
	}
	stats, err := store.db.Query("SELECT data FROM daily_usage ORDER BY rowid")
	if err != nil {
		return err
	}
	defer stats.Close()
	u := &store.usage
	u.index = make(map[[4]string]int)
	for stats.Next() {
		var raw []byte
		if err := stats.Scan(&raw); err != nil {
			return err
		}
		var b dailyBucket
		if err := json.Unmarshal(raw, &b); err != nil {
			return err
		}
		u.index[[4]string{b.Date, b.Project, b.Agent, b.Model}] = len(u.rows)
		u.rows = append(u.rows, b)
	}
	return stats.Err()
}

// readMessages 校验项目、序号和总数，禁止用不完整的正文覆盖原记录。
func (store *chatStore) readMessages(s *chatSession) error {
	rows, err := store.db.Query(`SELECT s.message_count,m.seq,m.data FROM sessions s LEFT JOIN messages m ON s.id=m.session_id WHERE s.id=? AND s.project=? AND s.dir=? ORDER BY m.seq`, s.ID, s.Project, s.Dir)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := -1
	var messages []chatMessage
	for rows.Next() {
		var seq sql.NullInt64
		var data []byte
		if err := rows.Scan(&count, &seq, &data); err != nil {
			return err
		}
		if !seq.Valid {
			continue
		}
		var m chatMessage
		if seq.Int64 != int64(len(messages)) || json.Unmarshal(data, &m) != nil {
			return fmt.Errorf("会话 %d 消息异常", s.ID)
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != len(messages) {
		return fmt.Errorf("会话 %d 归属异常或消息缺失", s.ID)
	}
	s.Messages, s.lazy = messages, false
	return nil
}

// save 仅在事务提交成功后清除变更标记。
func (store *chatStore) save() error {
	if store.file == "" {
		return nil
	}
	store.initUsage()
	if store.db == nil {
		db, err := openHistory(store.file)
		if err != nil {
			return err
		}
		if err = store.persist(db, true); err != nil {
			db.Close()
			return err
		}
		store.db = db
		return nil
	}
	return store.persist(store.db, false)
}

// persist 迁移逐个读取旧正文，平时仅保存有变动的会话。
func (store *chatStore) persist(db *sql.DB, initial bool) error {
	u := &store.usage
	if u.err != nil {
		return fmt.Errorf("读取每日用量：%w", u.err)
	}
	var dirty []*chatSession
	for _, s := range store.items {
		if initial || !s.saved {
			if !initial {
				if err := store.ensureBody(s); err != nil {
					return err
				}
			}
			dirty = append(dirty, s)
		}
	}
	if !initial && len(dirty) == 0 && len(u.dirty) == 0 && store.limit == store.storedLimit {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if initial {
		if _, err = tx.Exec(historySchema); err != nil {
			return err
		}
	}
	// 版本与正文同一事务写入，提交失败时仍保留原来的可见版本。
	type revision struct {
		key   string
		count int
	}
	revisions := make([]revision, len(dirty))
	for i, s := range dirty {
		lazy := s.lazy
		if err := store.ensureBody(s); err != nil {
			return err
		}
		revisions[i] = revision{id(), len(s.Messages)}
		if err := writeSession(tx, s, revisions[i].key); err != nil {
			return fmt.Errorf("保存会话 %d：%w", s.ID, err)
		}
		if lazy {
			s.Messages = nil
			s.lazy = true
		}
	}
	if initial || store.limit != store.storedLimit {
		if _, err = tx.Exec("UPDATE preferences SET parallelism=? WHERE id=1", store.capacity()); err != nil {
			return err
		}
	}
	if initial || len(u.dirty) > 0 {
		for i, b := range u.rows {
			if !initial && !u.dirty[i] {
				continue
			}
			raw, err := json.Marshal(b)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(`INSERT INTO daily_usage VALUES(?,?,?,?,?) ON CONFLICT(day,project,agent,model) DO UPDATE SET data=excluded.data WHERE data<>excluded.data`, b.Date, b.Project, b.Agent, b.Model, string(raw)); err != nil {
				return err
			}
		}
	}
	if initial {
		var count int
		if err = tx.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil {
			return err
		}
		var missing int
		if err = tx.QueryRow("SELECT count(*) FROM sessions s WHERE message_count<>(SELECT count(*) FROM messages m WHERE m.session_id=s.id)").Scan(&missing); err != nil {
			return err
		}
		if missing != 0 {
			return fmt.Errorf("迁移消息数量不符")
		}
		if count != len(dirty) {
			return fmt.Errorf("迁移会话数量不符")
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for i, s := range dirty {
		s.saved = true
		s.historyKey, s.historyCount = revisions[i].key, revisions[i].count
		for i := range s.Messages {
			s.Messages[i].images = nil
		}
		for i := range s.Follows {
			s.Follows[i].images = nil
		}
	}
	store.storedLimit = store.limit
	clear(u.dirty)
	return nil
}

// writeSession 摘要剔除临时交互和流式文本，正文按消息独立保存。
func writeSession(tx *sql.Tx, s *chatSession, key string) error {
	meta := *s
	meta.HistoryKey = key
	meta.Messages = nil
	meta.Interaction = nil
	meta.CanSteer = false
	meta.Approval, meta.ApprovalID, meta.Partial = "", "", ""
	header, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO sessions VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET project=excluded.project,dir=excluded.dir,header=excluded.header,message_count=excluded.message_count`, s.ID, s.Project, s.Dir, string(header), len(s.Messages)); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM messages WHERE session_id=? AND seq>=?", s.ID, len(s.Messages)); err != nil {
		return err
	}
	ids := make([]string, 0)
	// 队列与已发消息共用图片表，删除时保留仍被引用的图片。
	saveImages := func(m chatImages) error {
		ids = append(ids, m.ImageIDs...)
		for j, url := range m.images {
			if _, err := tx.Exec("INSERT INTO chat_images VALUES(?,?,?) ON CONFLICT DO NOTHING", s.ID, m.ImageIDs[j], url); err != nil {
				return err
			}
		}
		return nil
	}
	for _, f := range s.Follows {
		if err := saveImages(f.chatImages); err != nil {
			return err
		}
	}
	for i, m := range s.Messages {
		if err := saveImages(m.chatImages); err != nil {
			return err
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO messages VALUES(?,?,?) ON CONFLICT(session_id,seq) DO UPDATE SET data=excluded.data WHERE data<>excluded.data`, s.ID, i, string(raw)); err != nil {
			return err
		}
	}
	// 分支独立持有引用的图片，原会话被删除后仍能查看。
	keys, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if s.ForkOf != 0 && len(ids) > 0 {
		if _, err = tx.Exec(`INSERT INTO chat_images SELECT ?,id,url FROM chat_images AS src
WHERE session_id=? AND id IN (SELECT value FROM json_each(?))
AND NOT EXISTS (SELECT 1 FROM chat_images WHERE session_id=? AND id=src.id)`, s.ID, s.ForkOf, string(keys), s.ID); err != nil {
			return err
		}
	}
	_, err = tx.Exec("DELETE FROM chat_images WHERE session_id=? AND id NOT IN (SELECT value FROM json_each(?))", s.ID, string(keys))
	return err
}

// sessionExists 查询失败时也拒绝复用编号，保护异常记录。
func (store *chatStore) sessionExists(id int) bool {
	if store.db == nil {
		return false
	}
	var found int
	return store.db.QueryRow("SELECT 1 FROM sessions WHERE id=?", id).Scan(&found) != sql.ErrNoRows
}

// deleteSession 通过外键级联删除正文，保留独立的每日统计。
func (store *chatStore) deleteSession(id int) error {
	forgetAgent(id)
	if store.db == nil {
		return nil
	}
	_, err := store.db.Exec("DELETE FROM sessions WHERE id=?", id)
	return err
}
