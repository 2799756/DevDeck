package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type projectFileEntry struct {
	Name, Path string
	IsDir      bool
	Size       int64
	GitStatus  string `json:",omitempty"`
}
type filePreview struct {
	Path, Content string
	Lines, Size   int
	Truncated     bool
}

// openProjectRoot 限定项目根目录为已有绝对目录。
func openProjectRoot(dir string) (*os.Root, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("项目目录必须是绝对路径")
	}
	return os.OpenRoot(dir)
}

// projectEntryInfo 逐级检查相对路径，拒绝链接和特殊文件。
func projectEntryInfo(root *os.Root, rel string) (os.FileInfo, error) {
	if !reviewable(rel) {
		return nil, fmt.Errorf("路径不在可访问范围")
	}
	var info os.FileInfo
	var err error
	p := ""
	for part := range strings.SplitSeq(rel, "/") {
		p = filepath.Join(p, part)
		info, err = root.Lstat(p)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !(info.IsDir() || info.Mode().IsRegular()) {
			return nil, fmt.Errorf("不支持链接或特殊文件")
		}
	}
	return info, nil
}

// listProjectDir 按需读取单层目录，目录优先排列。
func listProjectDir(dir, rel string) ([]projectFileEntry, error) {
	root, err := openProjectRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return projectDirEntries(root, rel, -1)
}

// markProjectFileStatus 只查询本层可见文件，Git 不可用或超时时保留默认配色。
func markProjectFileStatus(ctx context.Context, dir string, rows []projectFileEntry) {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	// Windows 命令行最多 32767 个 UTF-16 单元。按文件名的 UTF-8 字节数保守分批，
	// 预留 Git 路径、固定选项和引号，所有批次共享同一个超时。
	const budget = 24 << 10
	size, start := 0, 0
	for i := range rows {
		if rows[i].IsDir {
			continue
		}
		cost := len(rows[i].Name) + 3
		if size > 0 && size+cost > budget {
			markFileStatusBatch(ctx, dir, rows[start:i])
			if ctx.Err() != nil {
				return
			}
			start, size = i, 0
		}
		size += cost
	}
	if size > 0 {
		markFileStatusBatch(ctx, dir, rows[start:])
	}
}

func markFileStatusBatch(ctx context.Context, dir string, rows []projectFileEntry) {
	args := []string{"status", "--porcelain=v1", "-z", "--no-renames", "--ignored=traditional", "--untracked-files=all", "--"}
	files := make(map[string]*projectFileEntry)
	for i := range rows {
		if !rows[i].IsDir {
			files[rows[i].Name] = &rows[i]
			args = append(args, rows[i].Name)
		}
	}
	data, err := runGit(ctx, dir, args...)
	if err != nil {
		return
	}
	for record := range strings.SplitSeq(string(data), "\x00") {
		if len(record) < 4 {
			continue
		}
		// porcelain 路径从仓库根目录开始，查询范围已限定在同一层。
		if file := files[path.Base(record[3:])]; file != nil {
			file.GitStatus = projectFileGitStatus(record[:2])
		}
	}
}

// projectFileGitStatus 将索引和工作区状态合并为文件树提示，冲突优先。
func projectFileGitStatus(xy string) string {
	switch xy {
	case "DD", "AU", "UD", "UA", "DU", "AA", "UU":
		return "冲突"
	case "??":
		return "未跟踪"
	case "!!":
		return "已忽略"
	case "A ", "AM", " A":
		return "已添加"
	default:
		return "已修改"
	}
}

// projectDirEntries 手动浏览时读取完整单层目录，后台补全按预算枚举。
func projectDirEntries(root *os.Root, rel string, limit int) ([]projectFileEntry, error) {
	name := "."
	if rel != "" {
		info, err := projectEntryInfo(root, rel)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("目标不是目录")
		}
		name = filepath.FromSlash(rel)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(limit)
	if err != nil && err != io.EOF {
		return nil, err
	}
	out := make([]projectFileEntry, 0, len(entries))
	for _, e := range entries {
		p := path.Join(rel, e.Name())
		if !reviewable(p) || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := e.Info()
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			continue
		}
		out = append(out, projectFileEntry{Name: e.Name(), Path: p, IsDir: info.IsDir(), Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// readProjectFilePreview 保留原始字节数和行数，在字符边界截断显示文本。
func readProjectFilePreview(dir, rel string) (filePreview, error) {
	root, err := openProjectRoot(dir)
	if err != nil {
		return filePreview{}, err
	}
	defer root.Close()
	img, err := readImage(root, rel)
	if err != nil {
		return filePreview{}, err
	}
	if !img.present {
		return filePreview{}, os.ErrNotExist
	}
	s := string(img.data)
	end := min(len(s), 256<<10)
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end--
	}
	lines := 0
	for i, c := range s {
		if c == '\n' {
			lines++
			if lines == 4000 {
				end = min(end, i+1)
			}
		}
	}
	if len(s) > 0 && !strings.HasSuffix(s, "\n") {
		lines++
	}
	return filePreview{rel, s[:end], lines, len(s), end < len(s)}, nil
}

// listProjectMentionCandidates 优先使用 Git 忽略规则，普通项目最多查看三层。
func listProjectMentionCandidates(ctx context.Context, dir, needle string, limit int) ([]string, []string) {
	if limit <= 0 || ctx.Err() != nil {
		return nil, nil
	}
	root, err := openProjectRoot(dir)
	if err != nil {
		return nil, nil
	}
	defer root.Close()
	var files, dirs []string
	seen := map[string]bool{}
	needle = strings.TrimPrefix(strings.ToLower(filepath.ToSlash(needle)), "./")
	dirLimit := min(24, limit)
	add := func(p string, isDir bool) {
		if seen[p] || !strings.Contains(strings.ToLower(p), needle) {
			return
		}
		seen[p] = true
		if isDir {
			if len(dirs) < dirLimit {
				dirs = append(dirs, p)
			}
		} else if len(files) < limit {
			files = append(files, p)
		}
	}
	done := func() bool { return ctx.Err() != nil || len(files) >= limit && len(dirs) >= dirLimit }
	raw, err := runGit(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ".")
	if err == nil {
		for p := range strings.SplitSeq(string(raw), "\x00") {
			if done() {
				break
			}
			if !reviewable(p) {
				continue
			}
			match := len(files) < limit && strings.Contains(strings.ToLower(p), needle)
			parent := path.Dir(p)
			if !match && (parent == "." || len(dirs) >= dirLimit || seen[parent] || !strings.Contains(strings.ToLower(parent), needle)) {
				continue
			}
			info, err := projectEntryInfo(root, p)
			if err != nil {
				continue
			}
			add(p, info.IsDir())
			for ; parent != "."; parent = path.Dir(parent) {
				add(parent, true)
			}
		}
	} else {
		if _, err := runGit(ctx, dir, "rev-parse", "--git-dir"); err == nil {
			return nil, nil
		}
		queue := []string{""}
		for budget := 64; budget > 0 && len(queue) > 0 && !done(); budget-- {
			rel := queue[0]
			queue = queue[1:]
			entries, _ := projectDirEntries(root, rel, 500)
			for _, e := range entries {
				if done() {
					break
				}
				add(e.Path, e.IsDir)
				if e.IsDir && strings.Count(e.Path, "/") < 2 {
					queue = append(queue, e.Path)
				}
			}
		}
	}
	return files, dirs
}
