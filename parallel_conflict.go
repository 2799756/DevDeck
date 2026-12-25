package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

type treeResolution struct {
	Stamp   string
	Results map[string][]string
}

type treeConflict struct {
	Path, Issue string
	Blocks      []treeBlock
}

type treeBlock struct {
	Left, Right, Before, After string
	Line                       int
	start, end                 int
}

var treeMarkers = regexp.MustCompile(`(?m)^<<<<<<< [^\n]*\n([\s\S]*?)(?:^\|{7} [^\n]*\n[\s\S]*?)?^=======\r?\n([\s\S]*?)^>>>>>>> [^\n]*(?:\n|$)`)
var unresolvedMarker = regexp.MustCompile(`(?m)^(?:<<<<<<< |>>>>>>> |=======\r?$)`)

type conflictBlob struct {
	mode, hash string
	size       int
	data       []byte
}

// conflictEntries 按路径分批读取对象元数据，控制 Windows 命令行长度。
func conflictEntries(ctx context.Context, root, tree string, paths []string) (map[string]conflictBlob, error) {
	objects := make(map[string]conflictBlob)
	for len(paths) > 0 {
		n, size := 0, 0
		for n < len(paths) && size < 12000 {
			size += len(paths[n]) + 3
			n++
		}
		args := append([]string{"ls-tree", "-lz", tree, "--"}, paths[:n]...)
		raw, err := runGit(ctx, root, args...)
		if err != nil {
			return nil, err
		}
		paths = paths[n:]
		for row := range strings.SplitSeq(string(raw), "\x00") {
			meta, path, ok := strings.Cut(row, "\t")
			fields := strings.Fields(meta)
			if !ok || len(fields) != 4 || (fields[0] != "100644" && fields[0] != "100755") {
				continue
			}
			length, err := strconv.Atoi(fields[3])
			if err != nil || length < 0 {
				return nil, fmt.Errorf("无法读取冲突文件大小：%s", path)
			}
			objects[path] = conflictBlob{mode: fields[0], hash: fields[2], size: length}
		}
	}
	return objects, nil
}

// conflictBlobs 同时核对三棵树的文件模式，再按对象大小批量读取预合并内容。
func (p *treeApplication) conflictBlobs(ctx context.Context, root string) (map[string]conflictBlob, error) {
	var entries [3]map[string]conflictBlob
	var errs [3]error
	var wg sync.WaitGroup
	for i, tree := range []string{p.target, p.source, p.result} {
		wg.Go(func() { entries[i], errs[i] = conflictEntries(ctx, root, tree, p.conflictPaths) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	// 冲突草稿绑定全部冲突路径和主目录对应版本，忽略无关文件变更。
	h := sha256.New()
	for _, name := range p.conflictPaths {
		entry := entries[0][name]
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", name, entry.mode, entry.hash)
	}
	p.Stamp += fmt.Sprintf(":%x", h.Sum(nil))
	merged := entries[2]
	var paths []string
	for name, obj := range merged {
		if !reviewable(name) || entries[0][name].mode != obj.mode || entries[1][name].mode != obj.mode {
			delete(merged, name)
		} else if obj.size <= maxReviewFile {
			paths = append(paths, name)
		}
	}
	for len(paths) > 0 {
		var input strings.Builder
		n, size := 0, 0
		for n < len(paths) && size < 4<<20 {
			obj := merged[paths[n]]
			input.WriteString(obj.hash + "\n")
			size += obj.size + 96
			n++
		}
		raw, err := runGitInput(ctx, root, "", []byte(input.String()), "cat-file", "--batch")
		if err != nil {
			return nil, err
		}
		for _, name := range paths[:n] {
			obj := merged[name]
			header, rest, ok := bytes.Cut(raw, []byte("\n"))
			if !ok || string(header) != fmt.Sprintf("%s blob %d", obj.hash, obj.size) || len(rest) <= obj.size || rest[obj.size] != '\n' {
				return nil, fmt.Errorf("读取冲突对象失败：%s", name)
			}
			obj.data = rest[:obj.size]
			merged[name] = obj
			raw = rest[obj.size+1:]
		}
		paths = paths[n:]
	}
	return merged, nil
}

// parseTreeConflict 提取文本冲突及上下文，禁止编辑结构冲突和二进制内容。
func parseTreeConflict(name string, obj conflictBlob) (treeConflict, string) {
	c := treeConflict{Path: name, Issue: "此冲突需在外部处理，请核对文件类型、删除或重命名情况"}
	if obj.mode == "" {
		return c, ""
	}
	c.Issue = "仅支持 1 MiB 以内、带标准冲突标记的 UTF-8 文本"
	raw := obj.data
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return c, ""
	}
	text := string(raw)
	matches := treeMarkers.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 || len(unresolvedMarker.FindAllStringIndex(text, -1)) != 3*len(matches) {
		return c, ""
	}
	line, last := 1, 0
	for i, m := range matches {
		next := len(text)
		if i+1 < len(matches) {
			next = matches[i+1][0]
		}
		before := text[last:m[0]]
		line += strings.Count(before, "\n")
		left, right := text[m[2]:m[3]], text[m[4]:m[5]]
		prefix := strings.Split(strings.TrimSuffix(before, "\n"), "\n")
		suffix := strings.SplitN(text[m[1]:next], "\n", 11)
		c.Blocks = append(c.Blocks, treeBlock{Left: left, Right: right, Line: line, start: m[0], end: m[1],
			Before: strings.Join(prefix[max(0, len(prefix)-10):], "\n"), After: strings.Join(suffix[:min(10, len(suffix))], "\n")})
		line += strings.Count(left, "\n")
		last = m[1]
	}
	c.Issue = ""
	return c, text
}

// resolve 只允许替换本次预合并中的冲突块，使用临时索引生成待确认结果。
func (p *treeApplication) resolve(ctx context.Context, root string, r *treeResolution) error {
	if r != nil && (len(p.conflictPaths) == 0 || len(r.Results) != len(p.conflictPaths)) {
		return fmt.Errorf("冲突或文件已变化，请重新预览")
	}
	objects, err := p.conflictBlobs(ctx, root)
	if err != nil {
		return err
	}
	if r != nil && r.Stamp != p.Stamp {
		return fmt.Errorf("冲突或文件已变化，请重新预览")
	}
	var entries bytes.Buffer
	for _, name := range p.conflictPaths {
		c, text := parseTreeConflict(name, objects[name])
		if r == nil {
			p.Conflicts = append(p.Conflicts, c)
			continue
		}
		results := r.Results[name]
		if c.Issue != "" || len(results) != len(c.Blocks) {
			return fmt.Errorf("文件 %s 仍有未处理的冲突", name)
		}
		var out strings.Builder
		last := 0
		for i, b := range c.Blocks {
			out.WriteString(text[last:b.start])
			result := strings.ReplaceAll(results[i], "\r\n", "\n")
			if result != "" && !strings.HasSuffix(result, "\n") && b.end < len(text) {
				result += "\n"
			}
			if strings.Contains(text[b.start:b.end], "\r\n") {
				result = strings.ReplaceAll(result, "\n", "\r\n")
			}
			out.WriteString(result)
			last = b.end
		}
		out.WriteString(text[last:])
		if out.Len() > maxReviewFile || strings.ContainsRune(out.String(), 0) || unresolvedMarker.MatchString(out.String()) {
			return fmt.Errorf("%s 结果过大、包含二进制内容或仍有冲突标记", name)
		}
		hash, err := runGitInput(ctx, root, "", []byte(out.String()), "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		fmt.Fprintf(&entries, "%s %s\t%s\x00", objects[name].mode, strings.TrimSpace(string(hash)), name)
	}
	if r == nil {
		return nil
	}
	tmp, err := os.MkdirTemp("", "devdeck-merge-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	if _, err = runGitInput(ctx, root, index, nil, "read-tree", p.result); err != nil {
		return err
	}
	if _, err = runGitInput(ctx, root, index, entries.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return err
	}
	raw, err := runGitInput(ctx, root, index, nil, "write-tree")
	if err != nil {
		return err
	}
	p.result = strings.TrimSpace(string(raw))
	p.Blocked = ""
	p.patch.close()
	p.patch, err = parallelPatch(ctx, root, p.target, p.result)
	p.Stamp += fmt.Sprintf(":%x", p.patch.digest)
	return err
}
