package main

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// treeCompletion 仅在本次进程保留成功轮次的收尾资格，重启后交给用户确认。
type treeCompletion struct {
	session *chatSession
	round   *roundChanges
	sendID  int64
}

// completeTrees 在调度线程串行收尾，目标仍在执行时等待下一次状态变更。
func (store *chatStore) completeTrees(dirs map[string]string, reviewed int) bool {
	pending := store.treeQueue[:0]
	changed := false
	for _, c := range store.treeQueue {
		s := c.session
		if store.find(s.ID) != s || s.SendID != c.sendID || s.Parallel == nil || !s.Parallel.Auto || s.Status != "已完成" || !s.belongsTo(dirs) || len(s.Follows) > 0 || store.jobs[s.ID] != nil {
			continue
		}
		if reviewed == s.ID || store.targetRunning(dirs[s.Project]) {
			pending = append(pending, c)
			continue
		}
		if err := store.ensureBody(s); err != nil {
			s.TreeIssue = "无法读取会话，请手动检查"
			continue
		}
		if err := store.completeTree(c, dirs); err != nil {
			s.TreeIssue = err.Error()
		}
		s.saved = false
		changed = true
	}
	clear(store.treeQueue[len(pending):])
	store.treeQueue = pending
	return changed
}

// targetRunning 避免在其他任务使用主目录期间更新其文件。
func (store *chatStore) targetRunning(root string) bool {
	for _, other := range store.items {
		if strings.EqualFold(other.Dir, root) && (other.interrupted() || store.jobs[other.ID] != nil) {
			return true
		}
	}
	return false
}

// cleanStart 避免将任务开始前已有的提交或同文件修改带回主目录。
func cleanStart(ctx context.Context, dir, start string) bool {
	head, err := runGit(ctx, dir, "rev-parse", "HEAD")
	return err == nil && strings.TrimSpace(string(head)) == start && cleanTree(ctx, dir, true) == nil
}

// completeTree 仅处理自动创建且独占的工作树，空树无需修改目标目录。
func (store *chatStore) completeTree(c treeCompletion, dirs map[string]string) error {
	s := c.session
	t, root := s.Parallel, dirs[s.Project]
	if t.Path != s.Dir || t.Start == "" {
		return fmt.Errorf("工作树归属已变化")
	}
	for _, other := range store.items {
		if other != s && strings.EqualFold(other.Dir, t.Path) {
			return fmt.Errorf("其他会话仍在使用工作树")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, err := previewParallel(ctx, root, t.Path)
	if err != nil {
		return err
	}
	if p.Branch != t.Branch || p.Base != t.Base {
		return fmt.Errorf("分支已变化，请手动检查")
	}
	base, head, _ := strings.Cut(p.Stamp, ":")
	clean := cleanTree(ctx, t.Path, true) == nil
	if clean && head == t.Start {
		if _, err = runGit(ctx, root, "merge-base", "--is-ancestor", head, base); err != nil {
			return fmt.Errorf("目标分支历史已变化")
		}
		if err = removeGitWorktree(ctx, root, t.Path); err != nil {
			return fmt.Errorf("工作树清理失败：%w", err)
		}
		return releaseParallel(ctx, s, root, true)
	}
	if !s.Write || !s.testsPassed {
		return fmt.Errorf("未确认测试通过，请手动检查")
	}
	if err = cleanTree(ctx, root, false); err != nil {
		return err
	}
	if _, err = runGit(ctx, root, "merge-base", "--is-ancestor", t.Start, base); err != nil {
		return fmt.Errorf("目标分支历史已变化")
	}
	if err = c.verifyFiles(ctx, clean); err != nil {
		return err
	}
	if !clean {
		if head != t.Start {
			return fmt.Errorf("工作树同时包含提交和未提交改动")
		}
		if _, err = runGit(ctx, t.Path, "diff", "--cached", "--quiet"); err != nil {
			return fmt.Errorf("已有暂存内容，请手动检查")
		}
		paths := c.round.roundPaths()
		if _, err = runGit(ctx, t.Path, append([]string{"add", "--"}, paths...)...); err != nil {
			return fmt.Errorf("暂存失败：%w", err)
		}
		if err = c.verifyFiles(ctx, false); err != nil {
			return err
		}
		if _, err = runGit(ctx, t.Path, "diff", "--cached", "--check"); err != nil {
			return fmt.Errorf("提交前差异检查未通过")
		}
		if _, err = runGit(ctx, t.Path, append([]string{"commit", "--only", "-m", fmt.Sprintf("chore: 应用会话 %d 的修改", s.ID), "--"}, paths...)...); err != nil {
			return fmt.Errorf("自动提交失败，请手动提交：%w", err)
		}
		p, err = previewParallel(ctx, root, t.Path)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(p.Stamp, base+":") {
			return fmt.Errorf("目标提交已变化")
		}
		if err = c.verifyFiles(ctx, true); err != nil {
			return err
		}
	}
	return store.mergeParallel(s, dirs, p.Stamp, true)
}

// verifyFiles 将 Git 差异与 Agent 补丁、会话快照及当前文件逐一核对。
func (c treeCompletion) verifyFiles(ctx context.Context, committed bool) error {
	r, s := c.round, c.session
	if r == nil || r.beforeDirty || r.session != s.ID || r.project != s.Project || r.dir != s.Dir || r.notice != "" || len(r.files) == 0 {
		return fmt.Errorf("无法核实本轮改动，请手动检查")
	}
	raw, err := runGit(ctx, s.Dir, "diff", "--no-renames", "--name-only", "-z", s.Parallel.Start, "--")
	if err != nil {
		return err
	}

	if !committed {
		extra, err := runGit(ctx, s.Dir, "ls-files", "--others", "-z")
		if err != nil {
			return err
		}
		raw = append(raw, extra...)
	}
	paths := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	slices.Sort(paths)
	if !slices.Equal(paths, r.roundPaths()) {
		return fmt.Errorf("工作树包含额外改动，请手动检查")
	}
	for _, path := range paths {
		if r.files[path].undone {
			return fmt.Errorf("部分改动已撤销")
		}
		root, err := r.checkCurrent(path)
		if err != nil {
			return err
		}
		root.Close()
	}
	return nil
}

var testCommand = regexp.MustCompile(`(?i)^(?:go test|node --test|(?:npm|pnpm|yarn|cargo|dotnet|bun) (?:run )?test|(?:python3? -m )?pytest|mvn test)(?:\s|$)`)

// isTestCommand 只识别直接执行的测试，排除组合命令和输出文本。
func isTestCommand(command string) bool {
	command = strings.TrimSpace(command)
	if shell, tail, ok := strings.Cut(command, " -Command "); ok {
		name := strings.ToLower(filepath.Base(strings.Trim(shell, "\"' ")))
		if name != "powershell.exe" && name != "pwsh.exe" && name != "powershell" && name != "pwsh" {
			return false
		}
		command = strings.Trim(tail, " \"'")
	}
	return !strings.ContainsAny(command, ";|&\r\n") && testCommand.MatchString(command)
}
