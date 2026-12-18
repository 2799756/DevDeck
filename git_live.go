package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var watchGitDirectory func(context.Context, string, func(string))

// gitLive 只保留当前会话最近一次预览，所有字段由工作台事件循环读写。
type gitLive struct {
	id                 int
	project, root, dir string
	cancel             context.CancelFunc
	refresh            chan struct{}
	reading            bool
	refreshed          time.Time
	last               *reviewView
}

// stopLive 切换项目或隐藏窗口时取消监听及预读。
func (c *reviewController) stopLive() {
	if c.live != nil {
		c.live.cancel()
		c.live = nil
	}
}

// mergeGitFiles 替换变动路径及子目录，保留其余文件的统计信息。
func mergeGitFiles(base, changed []reviewFile, paths []string) []reviewFile {
	for _, f := range base {
		match := false
		for _, path := range paths {
			if strings.EqualFold(path, f.Path) || len(f.Path) > len(path) && f.Path[len(path)] == '/' && strings.EqualFold(path, f.Path[:len(path)]) {
				match = true
				break
			}
		}
		if !match {
			changed = append(changed, f)
		}
	}
	slices.SortFunc(changed, func(a, b reviewFile) int { return strings.Compare(a.Path, b.Path) })
	return changed
}

// watch 合并连续写入，索引、引用、忽略规则变化或事件溢出时重建清单。
func (l *gitLive) watch(ctx context.Context, refresh func([]string)) {
	events := make(chan string, 128)
	if watchGitDirectory != nil {
		notify := func(name string) {
			select {
			case events <- filepath.ToSlash(name):
			case <-ctx.Done():
			}
		}
		go watchGitDirectory(ctx, l.dir, notify)
		// 独立工作树的索引与引用存放在主仓库，单独接收元数据通知。
		if l.dir != l.root {
			go watchGitDirectory(ctx, filepath.Join(l.root, ".git"), func(name string) {
				path := filepath.ToSlash(name)
				if path == "" || path == "packed-refs" || strings.HasPrefix(path, "refs/heads/") || strings.HasPrefix(path, "worktrees/") && (filepath.Base(path) == "index" || filepath.Base(path) == "HEAD") {
					notify("")
				}
			})
		}
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	full := true
	var paths []string
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.refresh:
			full = true
		case path := <-events:
			if strings.HasPrefix(path, ".git/") && path != ".git/index" && path != ".git/HEAD" && path != ".git/packed-refs" && path != ".git/info/exclude" && !strings.HasPrefix(path, ".git/refs/heads/") {
				continue
			}
			if path == "" || path == ".git" || strings.HasPrefix(path, ".git/") || filepath.Base(path) == ".gitignore" || filepath.Base(path) == ".gitattributes" || len(paths) >= 32 || len(path) > 240 {
				full = true
			} else if !full && !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		case <-timer.C:
			if full {
				paths = nil
			}
			refresh(paths)
			paths = nil
			full = false
			continue
		}
		timer.Reset(750 * time.Millisecond)
	}
}

// requestRefresh 请求一次完整校验，连续请求仅保留一次。
func (l *gitLive) requestRefresh() {
	select {
	case l.refresh <- struct{}{}:
	default:
	}
}

// startLive 在后台预读并串行合并文件变更，旧结果不能覆盖前台操作。
func (c *reviewController) startLive(p *workspacePacket, root, dir, project string, dispatch func(func())) {
	if l := c.live; l != nil && l.id == p.Selected && l.project == project && l.dir == dir && l.root == root {
		l.requestRefresh()
		return
	}
	c.stopLive()
	ctx, cancel := context.WithCancel(context.Background())
	l := &gitLive{id: p.Selected, project: project, root: root, dir: dir, cancel: cancel, refresh: make(chan struct{}, 1)}
	c.live = l
	go l.watch(ctx, func(paths []string) {
		dispatch(func() {
			if c.live != l || p.Selected != l.id {
				return
			}
			old := l.last
			visible := p.Review
			if visible != nil && visible.Mode != "round" {
				old = visible
			}
			if c.writing || visible != nil && visible.Busy || l.reading {
				l.requestRefresh()
				return
			}
			req := reviewRequest{Mode: "work", Project: project}
			if old != nil {
				req.Mode, req.Path, req.Detail = old.Mode, old.Path, old.detail
				if visible == nil {
					req.Detail = ""
				}
				req.base = old.Files
				if old.Mode == "work" && old.Git != nil && old.Message == "" {
					req.paths = paths
				}
			}
			seq := c.serial
			l.reading = true
			go func() {
				readCtx, stop := context.WithTimeout(ctx, 20*time.Second)
				defer stop()
				v := previewGit(readCtx, dir, req, l.id, old)
				dispatch(func() {
					l.reading = false
					if c.live != l || p.Selected != l.id {
						return
					}
					if seq != c.serial {
						l.requestRefresh()
						return
					}
					if v.Git == nil {
						l.last = nil
						return
					}
					l.last = &v
					l.refreshed = time.Now()
					if visible != nil && visible.Mode != "round" {
						p.Review = &v
					}
				})
			}()
		})
	})
}
