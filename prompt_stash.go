package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

var stashMu sync.Mutex

type promptEntry struct {
	ID     string
	At     int64
	Text   string
	Images []string
	Files  []json.RawMessage
}

// 暂存内容按项目隔离，用当前用户 DPAPI 保护，窗口端口变化后仍可恢复。
func (d *dashboard) promptStash(r *http.Request) (any, error) {
	a := d.app
	q := r.URL.Query()
	project, key := q.Get("project"), q.Get("id")
	a.mu.Lock()
	ok := a.file != "" && project != "" && (project == standaloneChat || slices.ContainsFunc(a.projects, func(p Project) bool { return p.ID == project }))
	file := filepath.Join(filepath.Dir(a.file), fmt.Sprintf("prompts-%x.bin", sha256.Sum256([]byte(project))))
	a.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("项目不存在")
	}
	var entry promptEntry
	if r.Method == "POST" && key == "" {
		if err := json.NewDecoder(r.Body).Decode(&entry); err != nil || (entry.Text == "" && len(entry.Images)+len(entry.Files) == 0) {
			return nil, fmt.Errorf("暂存内容无效")
		}
		entry.ID = id()
		entry.At = time.Now().UnixMilli()
	}
	stashMu.Lock()
	defer stashMu.Unlock()
	rows := []promptEntry{}
	data, err := os.ReadFile(file)
	if err == nil {
		raw, e := projectCipher(data, false)
		if e != nil {
			return nil, e
		}
		if e = json.Unmarshal(raw, &rows); e != nil {
			return nil, fmt.Errorf("读取暂存失败：%w", e)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if key != "" {
		i := slices.IndexFunc(rows, func(p promptEntry) bool { return p.ID == key })
		if i < 0 {
			return nil, fmt.Errorf("暂存已移除，请刷新")
		}
		if r.Method == "GET" {
			return rows[i], nil
		}
		rows = slices.Delete(rows, i, i+1)
	} else if r.Method == "POST" {
		rows = append([]promptEntry{entry}, rows...)
	}
	if r.Method == "POST" {
		raw, e := json.Marshal(rows)
		if e != nil {
			return nil, e
		}
		if len(rows) > 100 || len(raw) > 128<<20 {
			return nil, fmt.Errorf("本项目暂存上限为 100 条或 128 MiB，请先清理旧条目")
		}
		enc, e := projectCipher(raw, true)
		if e != nil {
			return nil, e
		}
		if e = atomicWrite(file, enc); e != nil {
			return nil, e
		}
	}
	// 列表不传输大图和附件正文。
	list := make([]map[string]any, 0, len(rows))
	for _, p := range rows {
		list = append(list, map[string]any{"ID": p.ID, "At": p.At, "Text": string(slicePreview(p.Text)), "Count": len(p.Images) + len(p.Files)})
	}
	return list, nil
}

func slicePreview(text string) []rune {
	chars := []rune(text)
	return chars[:min(96, len(chars))]
}
