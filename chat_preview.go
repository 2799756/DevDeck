package main

import (
	"bytes"
	"image"
	_ "image/gif"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// projectLinkPath 将项目内的绝对路径转换为可逐级校验的相对路径。
func projectLinkPath(dir, name string) string {
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return ""
		}
		name = rel
	}
	return filepath.ToSlash(name)
}

// serveChatPreview 只在当前会话的项目和系统临时目录内读取受限图片。
func (d *dashboard) serveChatPreview(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	id, err := strconv.Atoi(q.Get("session"))
	if err != nil {
		return false
	}
	d.mu.Lock()
	var session *chatSession
	for i := range d.latest.Chats {
		s := &d.latest.Chats[i]
		if s.ID == id && id == d.latest.Selected {
			copy := *s
			session = &copy
			break
		}
	}
	d.mu.Unlock()
	if session == nil {
		return false
	}
	name := q.Get("path")
	dir := ""
	if !session.Detached && session.Project != standaloneChat {
		if p, err := d.findProject(session.Project); err == nil {
			dir = p.Dir
			if session.WorktreeDir != "" {
				dir = session.WorktreeDir
			}
		}
	}
	if filepath.IsAbs(name) && reviewable(projectLinkPath(os.TempDir(), name)) {
		dir = os.TempDir()
	}
	rel := projectLinkPath(dir, name)
	if dir == "" || !reviewable(rel) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(rel))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
	default:
		return false
	}
	root, err := openProjectRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := projectEntryInfo(root, rel)
	const limit = 12 << 20
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return false
	}
	f, err := root.Open(rel)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return false
	}
	mime := http.DetectContentType(data)
	if ext == ".jpg" {
		ext = ".jpeg"
	}
	if mime != "image/"+ext[1:] {
		return false
	}
	if ext != ".webp" {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || int64(cfg.Width)*int64(cfg.Height) > 32000000 {
			return false
		}
	}
	w.Header().Set("Content-Type", mime)
	w.Write(data)
	return true
}
