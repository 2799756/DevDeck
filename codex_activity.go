package main

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

type activityFile struct {
	Path, Kind, Patch string
	Added, Deleted    int
	Limited           bool `json:",omitempty"`
}

const (
	maxFilePreviewBytes = 128 << 10
	maxEditPreviewBytes = 512 << 10
	maxChatPreviewBytes = 2 << 20
	maxEditFiles        = 128
)

// limitActivityFiles 按文件保留近期补丁，超限仍可查看路径和行数。
func limitActivityFiles(items []agentActivity, budget int) int {
	for i := len(items) - 1; i >= 0; i-- {
		a := &items[i]
		if len(a.Files) == 0 {
			continue
		}
		cloned := false
		for j := range a.Files {
			f := &a.Files[j]
			if len(f.Patch) > budget {
				if f.Patch == "此文件的历史差异已清理" {
					continue
				}
				if !cloned {
					a.Files = slices.Clone(a.Files)
					cloned = true
				}
				a.Files[j].Patch = "此文件的历史差异已清理"
				continue
			}
			budget -= len(f.Patch)
		}
	}
	return budget
}

// activityPath 只保留项目内可审查的相对路径。
func activityPath(dir, path string) string {
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return ""
		}
		path = rel
	}
	path = filepath.ToSlash(path)
	if !reviewable(path) {
		return ""
	}
	return activityText(path, 512)
}

// codexActivityFiles 为审批和已完成的编辑生成脱敏预览，不改变撤销校验使用的原始补丁。
func codexActivityFiles(dir string, changes []reportedChange) []activityFile {
	var files []activityFile
	budget := maxEditPreviewBytes
	for _, c := range changes {
		f := activityFile{Path: activityPath(dir, c.Path), Kind: c.Kind.Type}
		if f.Path == "" {
			continue
		}
		if c.Kind.MovePath != nil {
			to := activityPath(dir, *c.Kind.MovePath)
			if to == "" {
				continue
			}
			f.Path += " → " + to
			f.Kind = "move"
		}
		var prefix string
		switch c.Kind.Type {
		case "add":
			prefix = "+"
		case "delete":
			prefix = "-"
		case "update":
		default:
			continue
		}
		raw := strings.ReplaceAll(c.Diff, "\r\n", "\n")
		hidden := strings.Contains(strings.ToUpper(raw), "PRIVATE KEY") || strings.ContainsRune(raw, 0)
		var patch strings.Builder
		limit := min(budget, maxFilePreviewBytes)
		truncated := false
		inHunk := false
		for line := range strings.SplitSeq(strings.TrimSuffix(raw, "\n"), "\n") {
			if raw == "" {
				break
			}
			line = prefix + line
			switch {
			case strings.HasPrefix(line, "@@"):
				inHunk = true
			case strings.HasPrefix(line, "+") && (prefix != "" || inHunk || !strings.HasPrefix(line, "+++ ")):
				f.Added++
			case strings.HasPrefix(line, "-") && (prefix != "" || inHunk || !strings.HasPrefix(line, "--- ")):
				f.Deleted++
			}
			if hidden || truncated {
				continue
			}
			if sensitiveLog.MatchString(line) {
				line = "[已隐藏]"
				f.Limited = true
			}
			if remaining := limit - patch.Len(); len(line)+1 > remaining {
				for remaining > 0 && !utf8.ValidString(line[:remaining]) {
					remaining--
				}
				patch.WriteString(line[:remaining])
				truncated = true
				continue
			}
			patch.WriteString(line)
			patch.WriteByte('\n')
		}
		f.Limited = f.Limited || hidden || truncated || raw == "" && f.Kind == "update"
		if hidden {
			f.Patch = "敏感或二进制内容已隐藏"
		} else {
			f.Patch = patch.String()
			if truncated {
				f.Patch += "\n… 差异已截断"
			}
		}
		budget = max(0, budget-len(f.Patch))
		files = append(files, f)
		if len(files) == maxEditFiles {
			break
		}
	}
	return files
}
