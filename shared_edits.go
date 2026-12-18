package main

import (
	"crypto/sha256"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type writtenLine struct {
	pos  int
	hash [32]byte
}

type sharedEdit struct {
	path, kind     string
	removed, added []writtenLine
}

// sharedEdits 在事件循环外提取行号和摘要，不保留补丁正文。
func sharedEdits(dir string, changes []reportedChange) []sharedEdit {
	var edits []sharedEdit
	budget := maxRoundBytes
	for _, c := range changes[:min(len(changes), 1024)] {
		name := c.Path
		if filepath.IsAbs(name) {
			rel, err := filepath.Rel(dir, name)
			if err != nil {
				continue
			}
			name = rel
		}
		name = filepath.ToSlash(filepath.Clean(name))
		if len(name) > 1024 || !reviewable(name) {
			continue
		}
		e := sharedEdit{path: name, kind: c.Kind.Type}
		budget -= len(c.Diff)
		if c.Kind.MovePath != nil || budget < 0 || len(c.Diff) > maxReviewFile || !e.parse(c.Diff) {
			// 无法可靠定位时清除旧行号，不因同名文件报警。
			e = sharedEdit{path: name}
		}
		edits = append(edits, e)
	}
	return edits
}

// parse 只记录真正增删的行，忽略统一差异中的上下文。
func (e *sharedEdit) parse(diff string) bool {
	if e.kind == "delete" {
		return true
	}
	if e.kind != "add" && e.kind != "update" {
		return false
	}
	if e.kind == "add" {
		diff = strings.TrimSuffix(diff, "\n")
	}
	old, newPos, left, right := 0, 0, 0, 0
	seen := false
	for line := range strings.SplitSeq(diff, "\n") {
		if len(e.added)+len(e.removed) >= 16384 {
			return false
		}
		if e.kind == "add" {
			e.added = append(e.added, writtenLine{len(e.added), sha256.Sum256([]byte(strings.TrimSuffix(line, "\r")))})
			continue
		}
		if strings.HasPrefix(line, "@@") {
			m := patchHeader.FindStringSubmatch(line)
			if m == nil || left != 0 || right != 0 {
				return false
			}
			i, n := patchRange(m[1], m[2])
			j, k := patchRange(m[3], m[4])
			if i < old || j < newPos || i-old != j-newPos || n < 0 || k < 0 {
				return false
			}
			old, newPos, left, right = i, j, n, k
			seen = true
			continue
		}
		if !seen || line == "" || strings.HasPrefix(line, "\\ No newline") {
			continue
		}
		switch line[0] {
		case '-':
			e.removed = append(e.removed, writtenLine{old, sha256.Sum256([]byte(strings.TrimSuffix(line[1:], "\r")))})
		case '+':
			e.added = append(e.added, writtenLine{newPos, sha256.Sum256([]byte(strings.TrimSuffix(line[1:], "\r")))})
		case ' ':
		default:
			return false
		}
		if line[0] != '+' {
			old++
			left--
		}
		if line[0] != '-' {
			newPos++
			right--
		}
	}
	return e.kind == "add" || seen && left == 0 && right == 0
}

// patchRange 将统一差异的行范围转换为从零开始的位置和行数。
func patchRange(start, count string) (int, int) {
	i, err := strconv.Atoi(start)
	if err != nil {
		return -1, -1
	}
	n := 1
	if count != "" {
		n, err = strconv.Atoi(count[1:])
		if err != nil {
			return -1, -1
		}
	}
	if n > 0 {
		i--
	}
	return i, n
}

// advance 顺序更新历史行号，仅在被移除的行内容也一致时判定覆盖。
func (e sharedEdit) advance(lines []writtenLine) ([]writtenLine, bool) {
	if e.kind != "update" {
		return nil, e.kind == "delete" && len(lines) > 0
	}
	kept := lines[:0]
	removed, added := 0, 0
	hit := false
	for _, line := range lines {
		for removed < len(e.removed) && e.removed[removed].pos < line.pos {
			removed++
		}
		if removed < len(e.removed) && e.removed[removed].pos == line.pos {
			if e.removed[removed].hash == line.hash {
				hit = true
			}
			continue
		}
		line.pos += added - removed
		for added < len(e.added) && e.added[added].pos <= line.pos {
			added++
			line.pos++
		}
		kept = append(kept, line)
	}
	return kept, hit
}

// noteSharedFiles 只在同一工作目录的并行任务覆盖已有改动时提醒双方。
func (store *chatStore) noteSharedFiles(s *chatSession, edits []sharedEdit) {
	job := store.jobs[s.ID]
	if job == nil || !s.Write {
		return
	}
	if job.edited == nil {
		job.edited = make(map[string][]writtenLine)
	}
	root := writeRoot(job.dir)
	for _, e := range edits {
		key := strings.ToUpper(e.path)
		for id, other := range store.jobs {
			lines, ok := other.edited[key]
			if !ok || other != job && root != writeRoot(other.dir) {
				continue
			}
			kept, hit := e.advance(lines)
			if len(kept) == 0 {
				delete(other.edited, key)
			} else {
				other.edited[key] = kept
			}
			if hit && id != s.ID {
				if peer := store.find(id); peer != nil {
					s.SharedFile, peer.SharedFile = e.path, e.path
					s.saved, peer.saved = false, false
				}
			}
		}
		if len(e.added) > 0 && (len(job.edited) < 1024 || job.edited[key] != nil) {
			lines := append(job.edited[key], e.added...)
			slices.SortFunc(lines, func(a, b writtenLine) int { return a.pos - b.pos })
			job.edited[key] = lines
		}
	}
}
