package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// textBackup 只保留未发送文字及归属，不保存图片、执行选项或原生线程。
type textBackup struct {
	Project, Dir string
	ID           int
	Text         string
	Updated      int64
}

// draftAPI 串行更新当前用户的加密文件，解密失败时绝不回写。
func (d *dashboard) draftAPI(op, project string, session int, body string) (any, error) {
	d.draftMu.Lock()
	defer d.draftMu.Unlock()
	d.app.mu.Lock()
	dir := ""
	for _, p := range d.app.projects {
		if p.ID == project {
			dir = p.Dir
			break
		}
	}
	file := filepath.Join(filepath.Dir(d.app.file), "drafts.dpapi")
	if project == standaloneChat {
		dir = filepath.Join(filepath.Dir(file), "chat-workspaces")
	}
	d.app.mu.Unlock()
	if dir == "" || project == "" {
		return nil, fmt.Errorf("草稿项目不可用")
	}
	var rows []textBackup
	raw, err := os.ReadFile(file)
	if err == nil {
		plain, e := projectCipher(raw, false)
		if e != nil || json.Unmarshal(plain, &rows) != nil {
			return nil, fmt.Errorf("无法解密草稿，已保留原文件")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if op == "list" {
		out := []object{}
		for _, r := range rows {
			if r.Project == project && r.Dir == dir {
				out = append(out, object{"ID": r.ID, "Text": r.Text, "Updated": r.Updated})
			}
		}
		return out, nil
	}
	if session <= 0 || len(body) > 16000 || (op != "save" && op != "remove") {
		return nil, fmt.Errorf("无效草稿请求")
	}
	next := make([]textBackup, 0, len(rows)+1)
	if op == "save" && strings.TrimSpace(body) != "" {
		next = append(next, textBackup{project, dir, session, body, time.Now().UnixMilli()})
	}
	for _, r := range rows {
		if r.Project == project && r.Dir == dir && r.ID == session {
			if op == "remove" && r.Text != body {
				return nil, fmt.Errorf("草稿已在其他窗口修改，请重新查看")
			}
			continue
		}
		next = append(next, r)
	}
	if len(next) == 0 {
		if e := os.Remove(file); e != nil && !os.IsNotExist(e) {
			return nil, e
		}
	} else {
		if len(next) > 50 {
			return nil, fmt.Errorf("本地草稿已达 50 条，请先清理旧草稿")
		}
		plain, e := json.Marshal(next)
		if e != nil {
			return nil, e
		}
		encrypted, e := projectCipher(plain, true)
		if e != nil {
			return nil, e
		}
		if e = atomicWrite(file, encrypted); e != nil {
			return nil, e
		}
	}
	return object{"ok": true}, nil
}
