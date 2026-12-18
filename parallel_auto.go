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

// completeTrees 在实际应用前通知页面，等待目标空闲的时间不计入本地耗时。
func (store *chatStore) completeTrees(dirs map[string]string, reviewed int, applying func(int)) bool {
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
		if applying != nil {
			applying(s.ID)
		}
		started := time.Now()
		if err := store.applyParallel(s, dirs, "", &c, nil); err != nil {
			s.TreeIssue = err.Error()
		}
		if n := len(s.Messages); n > 0 && !s.Messages[n-1].User {
			s.Messages[n-1].LocalMillis += time.Since(started).Milliseconds()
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
	base, err := parallelBase(ctx, dir)
	if err != nil {
		return false
	}
	current, err := parallelSnapshot(ctx, dir)
	head, e := runGit(ctx, dir, "rev-parse", "HEAD")
	return err == nil && e == nil && strings.TrimSpace(string(head)) == start && current == base
}

// verifyFiles 以独立工作树的本轮快照核对 Git 差异和当前文件，允许脚本修改。
func (c treeCompletion) verifyFiles(ctx context.Context, base, source string) error {
	r, s := c.round, c.session
	if r == nil || r.beforeDirty || r.session != s.ID || r.project != s.Project || r.dir != s.Dir || r.notice != "" || len(r.files) == 0 {
		return fmt.Errorf("无法核实本轮改动，请手动检查")
	}
	raw, err := runGit(ctx, s.Dir, "diff", "--no-renames", "--name-only", "-z", base, source, "--")
	if err != nil {
		return err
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
		root, err := r.checkSnapshot(path)
		if err != nil {
			return err
		}
		root.Close()
	}
	return nil
}

var testCommand = regexp.MustCompile(`(?i)^(?:go test|node --test|(?:npm|pnpm|yarn|cargo|dotnet|bun) (?:run )?test|(?:python3? -m )?pytest|mvn test)(?:\s|$)`)

// commandBody 去掉 CLI 生成的 PowerShell 外壳。
func commandBody(command string) string {
	command = strings.TrimSpace(command)
	if shell, tail, ok := strings.Cut(command, " -Command "); ok {
		name := strings.ToLower(filepath.Base(strings.Trim(shell, "\"' ")))
		if name != "powershell.exe" && name != "pwsh.exe" && name != "powershell" && name != "pwsh" {
			return ""
		}
		command = strings.TrimSpace(tail)
		if len(command) >= 2 && (command[0] == '"' || command[0] == '\'') && command[0] == command[len(command)-1] {
			command = strings.TrimSpace(command[1 : len(command)-1])
		}
	}
	return command
}

// directCommand 排除组合命令和输出管道，保持自动合并的判定范围。
func directCommand(command string) string {
	command = commandBody(command)
	if strings.ContainsAny(command, ";|&\r\n") {
		return ""
	}
	return command
}

// isTestCommand 自动合并仍只认可直接执行的测试命令。
func isTestCommand(command string) bool {
	return testCommand.MatchString(directCommand(command))
}
