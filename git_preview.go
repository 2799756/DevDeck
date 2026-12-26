package main

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type cachedPatch struct {
	path, patch    string
	digest         [32]byte
	added, removed int
}

type gitPreviewCache struct {
	dir      string
	metadata map[string]os.FileInfo
	entries  []cachedPatch
}

// newGitPreviewCache 定位当前工作树的索引、HEAD 和共享引用，无法定位时回退到完整预览。
func newGitPreviewCache(ctx context.Context, dir string) *gitPreviewCache {
	gitDir := filepath.Join(dir, ".git")
	common := gitDir
	if info, err := os.Stat(gitDir); err != nil || !info.IsDir() {
		raw, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
		paths := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if err != nil || len(paths) != 2 {
			return nil
		}
		gitDir, common = paths[0], paths[1]
	}
	head := filepath.Join(gitDir, "HEAD")
	info, err := os.Stat(head)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil
	}
	data, err := os.ReadFile(head)
	if err != nil {
		return nil
	}
	paths := []string{head, filepath.Join(gitDir, "index"), filepath.Join(common, "packed-refs")}
	if ref, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: "); ok {
		if !filepath.IsLocal(ref) || !strings.HasPrefix(ref, "refs/") {
			return nil
		}
		paths = append(paths, filepath.Join(common, ref))
	}
	c := &gitPreviewCache{dir: dir, metadata: make(map[string]os.FileInfo)}
	for _, path := range paths {
		fi, err := os.Stat(path)
		if err != nil && !os.IsNotExist(err) {
			return nil
		}
		c.metadata[path] = fi
	}
	return c
}

// valid 仅在切换文件时检查仓库元数据，暂存或切换分支后重新加载清单。
func (c *gitPreviewCache) valid() bool {
	for path, old := range c.metadata {
		now, err := os.Stat(path)
		if old == nil && os.IsNotExist(err) {
			continue
		}
		if err != nil || old == nil || old.Size() != now.Size() || !old.ModTime().Equal(now.ModTime()) || !os.SameFile(old, now) {
			return false
		}
	}
	return true
}

// digest 工作区以文件内容校验，暂存区由索引及 HEAD 校验。
func (c *gitPreviewCache) digest(req reviewRequest) ([32]byte, bool) {
	if req.Mode == "index" {
		return [32]byte{}, true
	}
	root, err := os.OpenRoot(c.dir)
	if err != nil {
		return [32]byte{}, false
	}
	defer root.Close()
	img, err := readImage(root, req.Path)
	if err != nil || !img.present {
		return [32]byte{}, false
	}
	return sha256.Sum256(img.data), true
}

// remember 按最近使用顺序保留最多十条差异，正文总量限制为 4 MiB。
func (c *gitPreviewCache) remember(entry cachedPatch) {
	if len(entry.patch) == 0 || len(entry.patch) > 512<<10 {
		return
	}
	next := []cachedPatch{entry}
	size := len(entry.patch)
	for _, old := range c.entries {
		if old.path == entry.path {
			continue
		}
		size += len(old.patch)
		if len(next) == 10 || size > 4<<20 {
			break
		}
		next = append(next, old)
	}
	c.entries = next
}

// read 只缓存稳定且完整的差异，缓存命中时不启动 Git。
func (c *gitPreviewCache) read(ctx context.Context, req reviewRequest, v reviewView) reviewView {
	v.cache = c
	pos := slices.IndexFunc(v.Files, func(f reviewFile) bool { return f.Path == req.Path })
	if pos < 0 || v.Files[pos].Binary {
		return readReviewFile(ctx, c.dir, req, nil, v)
	}
	digest, ok := c.digest(req)
	if ok {
		for _, entry := range c.entries {
			if entry.path == req.Path && entry.digest == digest {
				// 未跟踪文件没有 Git 行数统计，重建清单后仍需恢复预览时的计数。
				if !v.Files[pos].Counted {
					v.Files = slices.Clone(v.Files)
					v.Files[pos].Added, v.Files[pos].Removed, v.Files[pos].Counted = entry.added, entry.removed, true
				}
				v.Path, v.Patch = req.Path, entry.patch
				c.remember(entry)
				return v
			}
		}
	}
	if v.Git != nil {
		v.Files = slices.Clone(v.Files)
		v.Files[pos] = reviewFile{Path: req.Path, Kind: v.Files[pos].Kind}
	}
	v = readReviewFile(ctx, c.dir, req, nil, v)
	if ok && v.Message == "" && v.Patch != "" {
		if after, stable := c.digest(req); stable && after == digest {
			f := v.Files[pos]
			c.remember(cachedPatch{path: req.Path, patch: v.Patch, digest: digest, added: f.Added, removed: f.Removed})
		}
	}
	return v
}

// previewGit 复用同一项目和视图的清单，刷新与写入始终重建预览。
func previewGit(ctx context.Context, dir string, req reviewRequest, session int, old *reviewView) reviewView {
	if req.FileOnly && req.Path != "" && old != nil && old.cache != nil && old.cache.dir == dir && old.Git != nil &&
		old.Project == req.Project && old.Session == session && old.Mode == req.Mode && old.cache.valid() {
		i := slices.IndexFunc(old.Files, func(f reviewFile) bool { return f.Path == req.Path })
		if i >= 0 && !old.Files[i].Binary {
			cache, g := *old.cache, *old.Git
			v := cache.read(ctx, req, reviewView{Project: req.Project, Session: session, Mode: req.Mode, Files: old.Files, Git: &g, detail: old.detail})
			if v.Patch != "" && cache.valid() {
				g.bindPreview(v)
				v.Git = &g
				return v
			}
		}
	}
	cache := newGitPreviewCache(ctx, dir)
	if req.base != nil && old != nil && old.cache != nil && old.cache.dir == dir && old.Mode == req.Mode && old.cache.valid() && cache != nil {
		cache.entries = old.cache.entries
	} else {
		req.paths = nil
	}
	return inspectWithCache(ctx, dir, req, session, nil, cache)
}
