package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strings"
)

// gitSummary 仅按打开的变更面板查询本地引用，不联网。
type gitSummary struct {
	Branch    string
	Branches  []string
	Clean     bool
	Recent    []gitHistoryCommit
	Stamp     string
	Version   string
	CanCommit bool
}

type gitHistoryCommit struct {
	ID, Short, Refs, Author, Date, Subject string
	Parents                                []string
}

// parseGitHistory 按固定数量的 NUL 分隔字段读取提交，保留空引用和根提交。
func parseGitHistory(log []byte) []gitHistoryCommit {
	fields := strings.Split(string(log), "\x00")
	var commits []gitHistoryCommit
	for len(fields) >= 7 {
		commits = append(commits, gitHistoryCommit{
			ID: fields[0], Short: fields[1], Parents: strings.Fields(fields[2]),
			Refs: fields[3], Author: fields[4], Date: fields[5], Subject: fields[6],
		})
		fields = fields[7:]
	}
	return commits
}

// startGitOverview 仅展开菜单时读取历史或分支，分支写入仍复核引用清单。
func startGitOverview(ctx context.Context, dir string, req reviewRequest) func(reviewView) *gitSummary {
	statusResult := startGitRead(ctx, dir, "status", "--porcelain=v2", "--branch", "--untracked-files=normal", "--ignore-submodules=none")
	var logResult, refsResult func() ([]byte, error)
	if req.Detail == "history" {
		logResult = startGitRead(ctx, dir, "log", "-150", "--date-order", "--branches", "--remotes", "--tags", "HEAD",
			"--no-show-signature", "--no-color", "--decorate=short", "-z", "--format=%H%x00%h%x00%P%x00%D%x00%an%x00%cs%x00%s", "--")
	}
	prefixResult := startGitRead(ctx, dir, "rev-parse", "--show-prefix")
	if req.Detail == "branch" || req.Op == "branch" || req.Op == "switch" {
		refsResult = startGitRead(ctx, dir, "for-each-ref", "--count=100", "--format=%(refname:short)", "refs/heads")
	}
	rawResult := startGitRead(ctx, dir, "diff", "--cached", "--raw", "--no-abbrev", "--no-renames", "--no-ext-diff", "-z", "--")
	return func(v reviewView) *gitSummary {
		status, err := statusResult()
		var log, refs []byte
		if logResult != nil {
			log, _ = logResult()
		}
		prefix, prefixErr := prefixResult()
		if refsResult != nil {
			refs, _ = refsResult()
		}
		raw, rawErr := rawResult()
		if err != nil {
			return nil
		}
		g := &gitSummary{}
		for _, line := range strings.Split(string(status), "\n") {
			if name, ok := strings.CutPrefix(line, "# branch.head "); ok {
				g.Branch = name
			}
			if ab, ok := strings.CutPrefix(line, "# branch.ab "); ok {
				g.Branch += " · " + ab
			}
		}
		g.Recent = parseGitHistory(log)
		if v.Message != "" || strings.Contains(string(status), "\nu ") {
			return g
		}
		if prefixErr != nil || len(prefix) > 1 {
			return g
		}
		if len(refs) > 0 {
			g.Branches = strings.Split(strings.TrimSpace(string(refs)), "\n")
		}
		if refsResult == nil || len(refs) > 0 {
			g.Clean = !strings.Contains(string(status), "# branch.oid (initial)")
			for _, line := range strings.Split(string(status), "\n") {
				if line != "" && !strings.HasPrefix(line, "# ") {
					g.Clean = false
				}
			}
		}
		if v.Path == "" && !g.Clean {
			return g
		}
		if rawErr != nil {
			return g
		}
		if v.Mode == "index" {
			parts := strings.Split(string(raw), "\x00")
			if len(parts) != 2*len(v.Files)+1 {
				return g
			}
			for i, f := range v.Files {
				if parts[2*i+1] != f.Path {
					return g
				}
			}
			g.CanCommit = len(v.Files) > 0
		}
		hash := sha256.New()
		for _, part := range []string{string(status), string(refs), string(raw), v.Mode} {
			fmt.Fprintf(hash, "%d:%s", len(part), part)
		}
		g.Version = fmt.Sprintf("%x", hash.Sum(nil))
		g.bindPreview(v)
		return g
	}
}

// bindPreview 将仓库摘要与当前文件绑定，写入前仍由 applyGit 完整复核。
func (g *gitSummary) bindPreview(v reviewView) {
	g.Stamp = ""
	if g.Version != "" && v.Message == "" {
		g.Stamp = fmt.Sprintf("%x", sha256.Sum256([]byte(g.Version+"\x00"+v.Path+"\x00"+v.Patch)))
	}
}

// applyGit 只接受已预览的文件或完整索引，拒绝过期操作，不推送。
func applyGit(ctx context.Context, dir string, r reviewRequest, session int) string {
	v := inspectReview(ctx, dir, r, session, nil)
	if v.Git == nil || r.Stamp == "" || v.Git.Stamp != r.Stamp || v.Path != r.Path || (v.Path != "" && !reviewable(v.Path)) {
		return "变更已过期或存在冲突，请重新检查"
	}
	var args []string
	switch {
	case (r.Op == "switch" || r.Op == "branch") && v.Git.Clean:
		name := strings.TrimSpace(r.Subject)
		if name == "" || len(name) > 180 || strings.HasPrefix(name, "-") || strings.Contains(name, "@{") || name == "HEAD" {
			return "分支名无效"
		}
		if _, err := runGit(ctx, dir, "check-ref-format", "--branch", name); err != nil {
			return "分支名无效"
		}
		args = []string{"checkout", "--no-overwrite-ignore", "--no-guess"}
		if r.Op == "branch" {
			args = append(args, "-b")
		} else if !slices.Contains(v.Git.Branches, name) {
			return "只能切换已列出的本地分支"
		}
		args = append(args, name, "--")
	case r.Op == "stage" && r.Mode == "work" && v.Path != "":
		root, err := os.OpenRoot(dir)
		if err != nil {
			return "无法检查文件"
		}
		defer root.Close()
		if _, err := readImage(root, v.Path); err != nil {
			return "文件不可安全暂存，请在外部工具检查"
		}
		args = []string{"add", "--", v.Path}
	case r.Op == "unstage" && r.Mode == "index" && v.Path != "":
		args = []string{"reset", "-q", "--", v.Path}
	case r.Op == "commit" && r.Mode == "index" && v.Git.CanCommit:
		msg := strings.TrimSpace(r.Subject)
		if msg == "" || len(msg) > 800 || strings.ContainsAny(msg, "\r\n\x00") {
			return "请填写单行提交说明"
		}
		args = []string{"commit", "-m", msg}
	default:
		return "不支持的 Git 操作"
	}
	if _, err := runGit(ctx, dir, args...); err != nil {
		return "Git 操作未确认成功，请刷新检查文件、身份配置及仓库钩子"
	}
	return map[string]string{"switch": "已切换本地分支", "branch": "已创建并切换本地分支", "stage": "已暂存", "unstage": "已取消暂存，工作区未修改", "commit": "已在本地提交，未推送"}[r.Op]
}
