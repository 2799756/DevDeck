package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// parallelTree 记录自动创建时的来源，手动选择的工作树不授予自动清理权限。
type parallelTree struct {
	Path, Branch, Base, Start string
	Auto                      bool
}

// projectBusy 包括排队及等待确认的会话，避免连续发送时复用同一目录。
func (store *chatStore) projectBusy(project string) bool {
	for _, s := range store.items {
		if s.Project == project && (s.interrupted() || store.jobs[s.ID] != nil) {
			return true
		}
	}
	return false
}

// newParallelTree 从当前分支已提交的版本创建唯一的独立工作树。
func newParallelTree(root string, id int) (*parallelTree, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	trees, err := listGitWorktrees(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("并行开发需要 Git 仓库，请初始化并提交或选择本地开发：%w", err)
	}
	var base gitWorktree
	for _, w := range trees {
		if strings.EqualFold(w.Path, filepath.Clean(root)) {
			base = w
		}
	}
	if base.Branch == "" || base.Bare || strings.Trim(base.Head, "0") == "" {
		return nil, fmt.Errorf("请打开仓库根目录并切到已有提交的分支后再使用并行开发")
	}
	cfg := currentSettings().Git
	parent := strings.TrimSpace(cfg.WorktreeDir)
	if parent == "" {
		parent = filepath.Dir(root)
	}
	name := fmt.Sprintf("dd-%d-%s", id, strings.ToLower(rand.Text()[:6]))
	target := filepath.Join(parent, filepath.Base(root)+"-"+name)
	for _, w := range trees {
		if strings.HasPrefix(strings.ToLower(target), strings.ToLower(w.Path+string(filepath.Separator))) {
			return nil, fmt.Errorf("请将工作树父目录设在项目之外")
		}
	}
	w, err := createGitWorktree(ctx, root, target, cfg.BranchPrefix+name, true)
	if err != nil {
		return nil, fmt.Errorf("并行开发创建失败：%w", err)
	}
	t := &parallelTree{w.Path, w.Branch, base.Branch, w.Head, false}
	if w.Head != base.Head {
		t.discardUnused(root)
		return nil, fmt.Errorf("创建时项目分支已变化，请重试")
	}
	return t, nil
}

// cleanTree 同时检查暂存、未跟踪和可能在清理时丢失的忽略文件。
func cleanTree(ctx context.Context, dir string, removing bool) error {
	args := []string{"status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none"}
	if removing {
		args = append(args, "--ignored=matching")
	}
	raw, err := runGit(ctx, dir, args...)
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		if removing {
			return fmt.Errorf("独立工作树还有未提交、未跟踪或被忽略的文件，请先提交或移出需保留的文件")
		}
		return fmt.Errorf("目标目录有未提交的修改，请先处理再合并")
	}
	return nil
}

// discardUnused 只删除仍在起点且未写入文件的自动工作树。
func (t *parallelTree) discardUnused(root string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	trees, err := listGitWorktrees(ctx, root)
	if err != nil {
		return
	}
	for _, w := range trees {
		if w.Path == t.Path && w.Head == t.Start && w.Branch == t.Branch && !w.IsMain && !w.Locked && cleanTree(ctx, w.Path, true) == nil {
			if removeGitWorktree(ctx, root, w.Path) == nil {
				_, _ = runGit(ctx, root, "branch", "-d", "--", w.Branch)
			}
		}
	}
}

type treePreview struct{ Base, Branch, Stamp, Summary, Patch, Blocked string }

// inspectParallel 在确认窗口展示已提交的补丁，未提交文件交给现有审查流程处理。
func inspectParallel(ctx context.Context, root, path string) (treePreview, error) {
	p, err := previewParallel(ctx, root, path)
	if err != nil {
		return p, err
	}
	if err = cleanTree(ctx, path, true); err != nil {
		p.Blocked = err.Error()
	} else if err = cleanTree(ctx, root, false); err != nil {
		p.Blocked = err.Error()
	}
	base, head, _ := strings.Cut(p.Stamp, ":")
	diff, err := runGit(ctx, root, "diff", "--no-ext-diff", "--no-textconv", base+"..."+head)
	if err != nil {
		p.Patch = "无法显示补丁，请在终端查看完整差异。"
	} else {
		p.Patch = string(diff)
	}
	return p, nil
}

// previewParallel 读取两端实际分支和提交，预览仅包含任务分支引入的差异。
func previewParallel(ctx context.Context, root, path string) (treePreview, error) {
	var dst, src gitWorktree
	trees, err := listGitWorktrees(ctx, root)
	if err != nil {
		return treePreview{}, err
	}
	for _, w := range trees {
		if strings.EqualFold(w.Path, root) {
			dst = w
		}
		if strings.EqualFold(w.Path, path) {
			src = w
		}
	}
	if dst.Branch == "" || src.Branch == "" || src.Locked || src.IsMain || src.Path == dst.Path {
		return treePreview{}, fmt.Errorf("工作树已变更、锁定或未绑定分支")
	}
	raw, err := runGit(ctx, root, "diff", "--no-ext-diff", "--no-textconv", "--stat", dst.Head+"..."+src.Head)
	if err != nil {
		return treePreview{}, err
	}
	return treePreview{Base: dst.Branch, Branch: src.Branch, Stamp: dst.Head + ":" + src.Head, Summary: strings.TrimSpace(string(raw))}, nil
}

// finishParallel 串行复核会话和预览版本，仅合并已提交的内容，失败保留现场。
func (store *chatStore) finishParallel(s *chatSession, dirs map[string]string, stamp string) error {
	return store.mergeParallel(s, dirs, stamp, false)
}

// mergeParallel 复用手动与自动合并的分支、版本和冲突检查。
func (store *chatStore) mergeParallel(s *chatSession, dirs map[string]string, stamp string, automatic bool) error {
	t := s.Parallel
	root := dirs[s.Project]
	if t == nil || t.Path != s.WorktreeDir || !s.belongsTo(dirs) || s.Status == "已归档" || len(s.Follows) > 0 {
		return fmt.Errorf("会话归属已变化或仍有待发送消息")
	}
	for _, other := range store.items {
		if other != s && strings.EqualFold(other.Dir, t.Path) {
			return fmt.Errorf("其他会话仍关联此工作树，请保留目录并手动合并")
		}
		if (strings.EqualFold(other.Dir, root) || strings.EqualFold(other.Dir, t.Path)) && (other.interrupted() || store.jobs[other.ID] != nil) {
			return fmt.Errorf("请等待源目录和目标目录的任务结束")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	p, err := previewParallel(ctx, root, t.Path)
	if err != nil {
		return err
	}
	if p.Stamp != stamp || p.Base != t.Base || p.Branch != t.Branch {
		return fmt.Errorf("分支或提交已变化，请切回 %s 并重新预览", t.Base)
	}
	_, head, _ := strings.Cut(stamp, ":")
	if _, err := runGit(ctx, root, "merge-base", "--is-ancestor", t.Start, head); err != nil {
		return fmt.Errorf("任务分支历史已改变，请手动检查")
	}
	if err := cleanTree(ctx, root, false); err != nil {
		return err
	}
	if err := cleanTree(ctx, t.Path, true); err != nil {
		return err
	}
	if _, err := runGit(ctx, root, "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
		if _, err = runGit(ctx, root, "merge-tree", "--write-tree", "HEAD", head); err != nil {
			return fmt.Errorf("预合并失败，可能存在冲突，请在独立工作树处理后重试：%w", err)
		}
		latest, checkErr := previewParallel(ctx, root, t.Path)
		if checkErr != nil || latest.Stamp != stamp || latest.Base != t.Base || latest.Branch != t.Branch {
			return fmt.Errorf("预合并期间分支已变化，请重新预览")
		}
		if _, err = runGit(ctx, root, "merge", "--no-edit", "--no-overwrite-ignore", head); err != nil {
			return fmt.Errorf("合并失败，已保留工作树，请检查目标仓库：%w", err)
		}
	}
	after, err := previewParallel(ctx, root, t.Path)
	if err != nil || after.Branch != t.Branch || after.Base != t.Base || !strings.HasSuffix(after.Stamp, ":"+head) {
		return fmt.Errorf("合并后分支已变化，保留工作树")
	}
	if _, err = runGit(ctx, root, "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
		return fmt.Errorf("无法确认合并结果，保留工作树")
	}
	if err = cleanTree(ctx, t.Path, true); err != nil {
		return err
	}
	if err = removeGitWorktree(ctx, root, t.Path); err != nil {
		return fmt.Errorf("已合并，请关闭占用目录的终端后重试清理：%w", err)
	}
	return releaseParallel(ctx, s, root, automatic)
}

// releaseParallel 工作树移除后解除会话绑定，自动模式保留对话。
func releaseParallel(ctx context.Context, s *chatSession, root string, automatic bool) error {
	t := s.Parallel
	if !automatic {
		s.Status, s.Previous = "已归档", s.Status
	}
	s.saved, s.TreeIssue = false, ""
	s.Dir, s.ProjectRoot, s.WorktreeDir, s.Thread, s.Parallel = root, "", "", "", nil
	s.Baseline = nil
	if _, err := runGit(ctx, root, "branch", "-d", "--", t.Branch); err != nil {
		return fmt.Errorf("已合并并移除工作树，临时分支 %s 仍保留：%w", t.Branch, err)
	}
	return nil
}
