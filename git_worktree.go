package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// suggestCommit 仅读取暂存区状态和统计，不将路径、内容或模板原文返回给客户端。
func suggestCommit(parent context.Context, dir string) (object, error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	raw, err := runGit(ctx, dir, "diff", "--cached", "--name-status", "-z", "--no-ext-diff", "--no-textconv", "--no-renames")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("暂存区为空，请先暂存变更")
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("暂存区状态不完整")
	}
	files := len(fields) / 2
	tests, docs, added, deleted := 0, 0, 0, 0
	for i := 0; i < len(fields); i += 2 {
		path := strings.ToLower(fields[i+1])
		switch fields[i] {
		case "A":
			added++
		case "D":
			deleted++
		}
		switch {
		case strings.HasSuffix(path, "_test.go"), strings.Contains(path, ".test."), strings.Contains(path, ".spec."), strings.HasPrefix(path, "tests/"):
			tests++
		case strings.HasSuffix(path, ".md"), strings.HasPrefix(path, "docs/"):
			docs++
		}
	}
	stats, err := runGit(ctx, dir, "diff", "--cached", "--stat", "--no-ext-diff", "--no-textconv", "--no-renames")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(stats)), "\n")
	summary := lines[len(lines)-1]
	kind, title := "refactor", "更新项目实现"
	switch {
	case tests == files:
		kind, title = "test", "更新测试用例"
	case docs == files:
		kind, title = "docs", "更新项目文档"
	case deleted == files:
		title = "移除项目文件"
	case added > deleted:
		kind, title = "feat", "新增项目功能"
	case strings.Contains(summary, "(-)") && !strings.Contains(summary, "(+)"):
		title = "精简项目实现"
	case strings.Contains(summary, "(+)") && strings.Contains(summary, "(-)"):
		kind, title = "fix", "修正项目实现"
	}
	// 仅采用模板的标准类型，避免回显用户配置中的敏感文本。
	prefix, _, ok := strings.Cut(strings.TrimSpace(currentSettings().Git.CommitTemplate), ":")
	if ok {
		switch prefix {
		case "feat", "fix", "test", "refactor", "docs", "chore", "perf", "build", "ci", "style", "revert":
			kind = prefix
		}
	}
	return object{"subject": fmt.Sprintf("%s: %s（%d 个文件）", kind, title, files), "files": files, "source": "local"}, nil
}

type gitWorktree struct {
	Path, Branch, Head             string
	Bare, Detached, Locked, IsMain bool
}

// listGitWorktrees 使用零分隔记录保留路径中的空格和中文。
func listGitWorktrees(ctx context.Context, dir string) ([]gitWorktree, error) {
	raw, err := runGit(ctx, dir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var out []gitWorktree
	var w *gitWorktree
	for field := range strings.SplitSeq(string(raw), "\x00") {
		key, v, _ := strings.Cut(field, " ")
		if key == "worktree" {
			out = append(out, gitWorktree{Path: filepath.Clean(v), IsMain: len(out) == 0})
			w = &out[len(out)-1]
		} else if w != nil {
			switch key {
			case "HEAD":
				w.Head = v
			case "branch":
				w.Branch = strings.TrimPrefix(v, "refs/heads/")
			case "bare":
				w.Bare = true
			case "detached":
				w.Detached = true
			case "locked":
				w.Locked = true
			}
		}
	}
	return out, nil
}

// worktreeTargetOK 排除元数据目录及 Windows 尾部空格和点别名。
func worktreeTargetOK(p string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		if strings.EqualFold(strings.TrimRight(part, " ."), ".git") {
			return false
		}
	}
	return filepath.IsAbs(p) && filepath.Clean(p) == p
}

// createGitWorktree 检查分支和新路径，创建后读取实际工作树信息。
func createGitWorktree(ctx context.Context, dir, targetDir, branch string, newBranch bool) (gitWorktree, error) {
	var zero gitWorktree
	if !worktreeTargetOK(targetDir) {
		return zero, fmt.Errorf("工作树路径无效")
	}
	if _, err := os.Lstat(targetDir); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return zero, err
		}
		return zero, os.ErrExist
	}
	for parent := filepath.Dir(targetDir); ; parent = filepath.Dir(parent) {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			if !worktreeTargetOK(resolved) {
				return zero, fmt.Errorf("工作树父目录无效")
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) || parent == filepath.Dir(parent) {
			return zero, err
		}
	}
	checked, err := runGit(ctx, dir, "check-ref-format", "--branch", branch)
	if err != nil || strings.TrimRight(string(checked), "\r\n") != branch || strings.HasPrefix(branch, "-") {
		return zero, fmt.Errorf("分支名无效")
	}
	args := []string{"worktree", "add"}
	if newBranch {
		args = append(args, "-b", branch, targetDir)
	} else {
		args = append(args, targetDir, branch)
	}
	if _, err := runGit(ctx, dir, args...); err != nil {
		return zero, fmt.Errorf("创建工作树失败: %w", err)
	}
	trees, err := listGitWorktrees(ctx, dir)
	if err != nil {
		return zero, err
	}
	for _, w := range trees {
		if strings.EqualFold(w.Path, targetDir) {
			return w, nil
		}
	}
	return zero, fmt.Errorf("已创建工作树，未能匹配路径")
}

// removeGitWorktree 只允许移除已登记的附加工作树，由 Git 保护未提交修改。
func removeGitWorktree(ctx context.Context, dir, targetDir string) error {
	trees, err := listGitWorktrees(ctx, dir)
	if err != nil {
		return err
	}
	for _, w := range trees {
		if strings.EqualFold(w.Path, filepath.Clean(targetDir)) {
			if w.IsMain {
				return fmt.Errorf("不能移除主工作树")
			}
			unlock, err := lockAgentTree(ctx, w.Path)
			if err != nil {
				return err
			}
			defer unlock()
			_, err = runGit(ctx, dir, "worktree", "remove", w.Path)
			return err
		}
	}
	return fmt.Errorf("未找到工作树")
}

type gitRemoteStatus struct {
	Branch, Upstream             string
	Ahead, Behind, Dirty, Staged int
	Conflicts                    []string
	IsRepo, Merging              bool
}

// readGitQuickStatus 用一次状态查询统计分支、变更与冲突。
func readGitQuickStatus(ctx context.Context, dir string) gitRemoteStatus {
	raw, err := runGit(ctx, dir, "status", "--porcelain=v2", "--branch", "--untracked-files=normal", "-z")
	if err != nil {
		return gitRemoteStatus{}
	}
	status := parseGitQuickStatus(string(raw))
	_, err = runGit(ctx, dir, "rev-parse", "--verify", "-q", "MERGE_HEAD")
	status.Merging = err == nil
	return status
}

// parseGitQuickStatus 跳过重命名来源，分别统计工作区与索引。
func parseGitQuickStatus(raw string) gitRemoteStatus {
	s := gitRemoteStatus{IsRepo: true}
	skip := false
	for line := range strings.SplitSeq(raw, "\x00") {
		if skip {
			skip = false
			continue
		}
		switch {
		case strings.HasPrefix(line, "# branch.head "):
			s.Branch = strings.TrimPrefix(line, "# branch.head ")
		case strings.HasPrefix(line, "# branch.upstream "):
			s.Upstream = strings.TrimPrefix(line, "# branch.upstream ")
		case strings.HasPrefix(line, "# branch.ab "):
			fmt.Sscanf(line, "# branch.ab +%d -%d", &s.Ahead, &s.Behind)
		case strings.HasPrefix(line, "? "):
			s.Dirty++
		case strings.HasPrefix(line, "u "):
			s.Dirty++
			if fields := strings.SplitN(line, " ", 11); len(fields) == 11 {
				s.Conflicts = append(s.Conflicts, fields[10])
			}
		case len(line) >= 4 && (strings.HasPrefix(line, "1 ") || strings.HasPrefix(line, "2 ")):
			skip = line[0] == '2'
			if line[2] != '.' {
				s.Staged++
			}
			if line[3] != '.' {
				s.Dirty++
			}
		}
	}
	return s
}

// applyGitBatchOrRemote 按白名单执行已确认的批量或远端操作。
func applyGitBatchOrRemote(ctx context.Context, dir, op, path string) (string, error) {
	var args []string
	switch op {
	case "stageAll":
		args = []string{"add", "-A"}
	case "unstageAll":
		args = []string{"reset", "-q"}
	case "discardFile", "resolveConflict":
		if !reviewable(path) {
			return "", fmt.Errorf("文件路径无效")
		}
		root, err := openProjectRoot(dir)
		if err != nil {
			return "", err
		}
		defer root.Close()
		if op == "resolveConflict" {
			img, err := readImage(root, path)
			if err != nil {
				return "", err
			}
			if !img.present || bytes.Contains(img.data, []byte("<<<<<<<")) {
				return "", fmt.Errorf("文件缺失或仍有冲突标记")
			}
			args = []string{"add", "--", path}
		} else {
			info, err := projectEntryInfo(root, path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			if info != nil && info.IsDir() {
				return "", fmt.Errorf("不能丢弃整个目录")
			}
			raw, err := runGit(ctx, dir, "ls-files", "-z", "--", path)
			if err != nil {
				return "", err
			}
			if string(raw) != path+"\x00" {
				return "", fmt.Errorf("请选择单个已跟踪文件")
			}
			args = []string{"checkout", "--", path}
		}
	case "mergeUpstream":
		s := readGitQuickStatus(ctx, dir)
		if s.Merging || s.Upstream == "" || s.Ahead == 0 || s.Behind == 0 || s.Dirty+s.Staged > 0 {
			return "", fmt.Errorf("请先刷新并确认工作区干净且分支已分叉")
		}
		out, e := runGit(ctx, dir, "merge", "--no-commit", "--no-ff", "@{upstream}")
		if e != nil && len(readGitQuickStatus(ctx, dir).Conflicts) > 0 {
			return "合并出现冲突，请逐个解决", nil
		}
		return strings.TrimSpace(string(out)), e
	case "abortMerge":
		if !readGitQuickStatus(ctx, dir).Merging {
			return "", fmt.Errorf("没有进行中的合并")
		}
		args = []string{"merge", "--abort"}
	case "fetch":
		args = []string{"fetch", "--prune"}
	case "autoFetch":
		// 禁用交互认证，保留手动获取的 FETCH_HEAD 和本地标签。
		_, err := runGitWithEnv(ctx, dir, "", nil, []string{
			"GCM_INTERACTIVE=never", "GIT_ASKPASS=", "SSH_ASKPASS=", "SSH_ASKPASS_REQUIRE=never",
		}, "-c", "credential.interactive=false", "-c", "core.askPass=", "fetch",
			"--quiet", "--no-write-fetch-head", "--no-prune", "--no-tags", "--no-recurse-submodules")
		return "", err
	case "pull":
		args = []string{"pull", "--ff-only"}
	case "push":
		args = []string{"push"}
	default:
		return "", fmt.Errorf("不支持的 Git 操作")
	}
	raw, err := runGit(ctx, dir, args...)
	return strings.TrimSpace(string(raw)), err
}

type prInfo struct {
	GHAvailable       bool
	Number            int
	Title, URL, State string
	Draft             bool
	ChecksSummary     string
	Checks            []prCheck
	Error             string
}
type prCheck struct{ Name, State, Conclusion, URL string }

// projectGH 禁止交互提示，参数直接传递给 GitHub CLI。
func projectGH(ctx context.Context, exe, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0", "GH_NO_UPDATE_NOTIFIER=1")
	hideGit(cmd)
	return cmd
}

// readGitPRStatus 限时查询当前分支的拉取请求和检查结果。
func readGitPRStatus(ctx context.Context, dir string) prInfo {
	exe, err := exec.LookPath("gh")
	if err != nil {
		return prInfo{}
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	p := prInfo{GHAvailable: true}
	raw, err := projectGH(ctx, exe, dir, "pr", "view", "--json", "number,title,url,state,isDraft,statusCheckRollup").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(strings.ToLower(string(exit.Stderr)), "no pull requests found") {
			return p
		}
		p.Error = "无法查询拉取请求"
		return p
	}
	return parseProjectPR(raw)
}

// parseProjectPR 统一解析工作流检查和传统提交状态。
func parseProjectPR(raw []byte) prInfo {
	var data struct {
		Number            int
		Title, URL, State string
		IsDraft           bool
		StatusCheckRollup []struct{ Name, Context, Status, State, Conclusion, DetailsURL, TargetURL string }
	}
	p := prInfo{GHAvailable: true}
	if json.Unmarshal(raw, &data) != nil {
		p.Error = "拉取请求数据无效"
		return p
	}
	p.Number, p.Title, p.URL, p.State, p.Draft = data.Number, data.Title, data.URL, data.State, data.IsDraft
	passed, failed := 0, 0
	for _, c := range data.StatusCheckRollup {
		if c.Name == "" {
			c.Name = c.Context
		}
		if c.Status == "" {
			c.Status = c.State
		}
		if c.DetailsURL == "" {
			c.DetailsURL = c.TargetURL
		}
		p.Checks = append(p.Checks, prCheck{c.Name, c.Status, c.Conclusion, c.DetailsURL})
		result := c.Conclusion
		if result == "" {
			result = c.Status
		}
		switch result {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			passed++
		case "FAILURE", "ERROR", "CANCELLED", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE":
			failed++
		}
	}
	if n := len(p.Checks); n > 0 {
		p.ChecksSummary = fmt.Sprintf("%d 通过，%d 失败，%d 待定", passed, failed, n-passed-failed)
	}
	return p
}

// createGitPR 使用独立参数创建拉取请求并返回链接。
func createGitPR(ctx context.Context, dir, title, body, base string, draft bool) (prInfo, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return prInfo{}, fmt.Errorf("标题不能为空")
	}
	exe, err := exec.LookPath("gh")
	if err != nil {
		return prInfo{}, err
	}
	args := []string{"pr", "create", "--title", title, "--body", body}
	if base != "" {
		args = append(args, "--base", base)
	}
	if draft {
		args = append(args, "--draft")
	}
	raw, err := projectGH(ctx, exe, dir, args...).Output()
	if err != nil {
		return prInfo{GHAvailable: true}, fmt.Errorf("创建拉取请求失败: %w", err)
	}
	p := prInfo{GHAvailable: true, Title: title, Draft: draft, State: "OPEN", URL: strings.TrimSpace(string(raw))}
	fmt.Sscanf(filepath.Base(p.URL), "%d", &p.Number)
	return p, nil
}
