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
	"unicode/utf8"
)

type projectFileEntry struct {
	Name, Path string
	IsDir      bool
	Size       int64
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
	return projectDirEntries(root, rel)
}

// projectDirEntries 在已打开的项目内限制单次枚举数量。
func projectDirEntries(root *os.Root, rel string) ([]projectFileEntry, error) {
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
	entries, err := f.ReadDir(500)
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
		out = append(out, projectFileEntry{e.Name(), p, info.IsDir(), info.Size()})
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
	needle = strings.ToLower(needle)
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
			entries, _ := projectDirEntries(root, rel)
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
