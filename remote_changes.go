package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

type remoteChange struct {
	Path  string `json:"path"`
	Patch string `json:"patch"`
}

type remoteRoundRequest struct {
	id                             int
	project, dir, version, roundID string
	reply                          chan []remotePair
}

type remotePair struct {
	path string
	pair filePair
}

// read 在工作区循环中仅冻结已验证的文件对，不在循环中读取磁盘或运行 Git。
func (q *remoteRoundRequest) read(store *chatStore, dirs map[string]string) {
	var result []remotePair
	defer func() { q.reply <- result }()
	s := store.find(q.id)
	if s == nil || q.project == "" || q.dir == "" || dirs[q.project] != q.dir || s.Project != q.project || !s.belongsTo(dirs) || s.ParentID != 0 || s.Status == "已归档" || remoteVersion(s) != q.version {
		return
	}
	r := store.findRound(q.id, q.project, s.Dir)
	if r == nil || r.id == "" || r.id != q.roundID {
		return
	}
	result = []remotePair{}
	for _, path := range r.roundPaths() {
		p := r.files[path]
		if p == nil || !p.verified || p.undone || !reviewable(path) || len(path) > 512 || !utf8.ValidString(path) || redactExcerpt(path) != path {
			continue
		}
		if p.archive != "" && (r.cache == "" || p.archive != filepath.Join(r.cache, "images") || p.offset < 0 || p.split < 0 || p.total < p.split) {
			continue
		}
		result = append(result, remotePair{path, *p})
		if len(result) == 24 {
			break
		}
	}
}

// preview 只读取主机已归档的快照，手机不能指定目录或文件名。
func (p remotePair) preview(ctx context.Context) string {
	const limit = 256 << 10
	if p.pair.total > limit || len(p.pair.before.data)+len(p.pair.after.data) > limit {
		return "文件过大，请在主机查看"
	}
	pair, err := p.pair.loaded()
	if err != nil {
		return "快照已失效"
	}
	for _, image := range []fileImage{pair.before, pair.after} {
		if !image.mode.IsRegular() || bytes.IndexByte(image.data, 0) >= 0 || !utf8.Valid(image.data) {
			return "二进制或非文本文件"
		}
		// 差异片段可能只包含私钥中间几行，需要在计算差异前检查完整快照。
		if bytes.Contains(bytes.ToUpper(image.data), []byte("PRIVATE KEY")) {
			return "包含敏感内容，请在主机查看"
		}
	}
	patch, err := pairDiff(ctx, pair.before, pair.after)
	if err != nil {
		return "无法生成差异"
	}
	if start := strings.Index(patch, "\n@@ "); start >= 0 {
		patch = patch[start+1:]
	}
	patch = remoteText(patch)
	if len(patch) > 32<<10 {
		patch = truncateUTF8Bytes(patch, 32<<10) + "\n（仅显示前部）"
	}
	return patch
}

func (d *dashboard) remoteChangesView(ctx context.Context, project, dir, id, version string) ([]remoteChange, error) {
	s, _, err := d.remoteSnapshot(project, dir, id)
	if err != nil || version == "" || remoteVersion(&s) != version || !s.HasReview || s.remoteRoundID == "" || d.window == nil {
		return nil, errRemoteSessionChanged
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req := &remoteRoundRequest{id: s.ID, project: project, dir: dir, version: version, roundID: s.remoteRoundID, reply: make(chan []remotePair, 1)}
	select {
	case d.window.commands <- chatCommand{remoteRound: req}:
	case <-d.window.done:
		return nil, errRemoteSessionChanged
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var pairs []remotePair
	select {
	case pairs = <-req.reply:
		if pairs == nil {
			return nil, errRemoteSessionChanged
		}
	case <-d.window.done:
		return nil, errRemoteSessionChanged
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out := []remoteChange{}
	budget := 128 << 10
	for _, p := range pairs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		patch := p.preview(ctx)
		if len(patch) > budget {
			break
		}
		out = append(out, remoteChange{Path: p.path, Patch: patch})
		budget -= len(patch)
	}
	current, _, err := d.remoteSnapshot(project, dir, id)
	if err != nil || current.remoteRoundID != s.remoteRoundID || remoteVersion(&current) != version || ctx.Err() != nil {
		return nil, errRemoteSessionChanged
	}
	return out, nil
}
