package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// parallelTree 记录自动创建时的来源，手动选择的工作树不授予自动清理权限。
type parallelTree struct {
	Path, Branch, Base, Start string
	Auto                      bool
	Snapshot                  string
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

// newParallelTree 从当前分支创建独立工作树并带入本地修改。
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
	t := &parallelTree{Path: w.Path, Branch: w.Branch, Base: base.Branch, Start: w.Head}
	if w.Head != base.Head {
		t.discardUnused(root)
		return nil, fmt.Errorf("创建时项目分支已变化，请重试")
	}
	if err = seedParallel(ctx, root, t); err != nil {
		t.discardUnused(root)
		return nil, fmt.Errorf("复制项目当前修改失败：%w", err)
	}
	return t, nil
}

// parallelIgnoredNotice 列出需保留的忽略项，仅放行有同级包清单的依赖目录。
func parallelIgnoredNotice(ctx context.Context, dir string) (string, error) {
	raw, err := runGit(ctx, dir, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return "", err
	}
	var paths []string
	count := 0
	for name := range strings.SplitSeq(string(raw), "\x00") {
		if name == "" {
			continue
		}
		if name == "node_modules/" || strings.HasSuffix(name, "/node_modules/") {
			deps := filepath.Join(dir, name)
			info, e := os.Lstat(deps)
			manifest, m := os.Lstat(filepath.Join(filepath.Dir(deps), "package.json"))
			if e == nil && info.IsDir() && m == nil && manifest.Mode().IsRegular() {
				continue
			}
		}
		count++
		if len(paths) < 5 {
			paths = append(paths, name)
		}
	}
	if count == 0 {
		return "", nil
	}
	list := strings.Join(paths, "、")
	if count > len(paths) {
		list += fmt.Sprintf(" 等 %d 项", count)
	}
	return "工作树有被忽略的文件或目录：" + list + "，请先移出需保留的内容", nil
}

// cleanTree 检查暂存和未跟踪内容，移除前重新核对忽略项。
func cleanTree(ctx context.Context, dir string, removing bool) error {
	raw, err := runGit(ctx, dir, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		if removing {
			return fmt.Errorf("独立工作树还有未提交或未跟踪的文件，请先提交或移出需保留的文件")
		}
		return fmt.Errorf("目标目录有未提交的修改，请先处理再合并")
	}
	if removing {
		notice, err := parallelIgnoredNotice(ctx, dir)
		if err != nil {
			return err
		}
		if notice != "" {
			return fmt.Errorf("%s", notice)
		}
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

type treePreview struct {
	Base, Branch, Stamp, Summary, Patch, Blocked string
	Conflicts                                    []treeConflict `json:",omitempty"`
}

// finishParallel 串行复核会话和预览版本，仅应用预览中的内容，失败保留现场。
func (store *chatStore) finishParallel(s *chatSession, dirs map[string]string, stamp string) error {
	return store.applyParallel(s, dirs, stamp, nil, nil)
}

// applyParallel 复用手动与自动应用的分支、版本和冲突检查，子线程不得直接应用工作树。
func (store *chatStore) applyParallel(s *chatSession, dirs map[string]string, stamp string, completion *treeCompletion, resolution *treeResolution) error {
	if s.ParentID > 0 {
		return fmt.Errorf("子线程不支持应用工作树，请在主会话操作")
	}
	automatic := completion != nil
	t := s.Parallel
	root := dirs[s.Project]
	if t == nil || t.Start == "" || t.Path != s.Dir || t.Path != s.WorktreeDir || !s.belongsTo(dirs) || s.Status == "已归档" || len(s.Follows) > 0 {
		return fmt.Errorf("会话归属已变化或仍有待发送消息")
	}
	for _, other := range store.items {
		if other != s && other.ParentID != s.ID && strings.EqualFold(other.Dir, t.Path) {
			return fmt.Errorf("其他会话仍关联此工作树，请保留目录并手动检查")
		}
		if (strings.EqualFold(other.Dir, root) || strings.EqualFold(other.Dir, t.Path)) && (other.interrupted() || store.jobs[other.ID] != nil) {
			return fmt.Errorf("请等待源目录和目标目录的任务结束")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	p, err := prepareApplication(ctx, root, t.Path)
	if err != nil {
		return err
	}
	if !automatic && resolution != nil {
		if err = p.resolve(ctx, root, resolution); err != nil {
			return err
		}
	}
	if p.Blocked != "" {
		return fmt.Errorf("%s", p.Blocked)
	}
	if t.Snapshot == "" && p.legacy {
		original, e := runGit(ctx, root, "rev-parse", "--verify", t.Start+"^{tree}")
		if e != nil || strings.TrimSpace(string(original)) != p.initial {
			return fmt.Errorf("旧工作树起点已变化，已保留目录")
		}
	} else if t.Snapshot != p.initial || p.legacy {
		return fmt.Errorf("初始快照已变化，请检查工作树")
	}
	if (!automatic && p.Stamp != stamp) || p.Base != t.Base || p.Branch != t.Branch {
		return fmt.Errorf("分支或文件已变化，请重新预览")
	}
	if automatic && p.initial != p.source {
		if !s.Write {
			return fmt.Errorf("本次会话无写入权限，请检查工作树修改")
		}
		if err = completion.verifyFiles(ctx, p.initial, p.source); err != nil {
			return err
		}
	}
	for _, head := range []string{p.sourceHead, p.targetHead} {
		if _, err = runGit(ctx, root, "merge-base", "--is-ancestor", t.Start, head); err != nil {
			return fmt.Errorf("分支历史已变化，请重新检查")
		}
	}
	// 校验期间用户可能切换了分支，应用前再次核对两侧工作树。
	latest, e := listGitWorktrees(ctx, root)
	if e != nil {
		return e
	}
	var sourceOK, targetOK bool
	for _, w := range latest {
		if strings.EqualFold(w.Path, root) {
			targetOK = w.Head == p.targetHead && w.Branch == p.Base
		}
		if strings.EqualFold(w.Path, t.Path) {
			sourceOK = w.Head == p.sourceHead && w.Branch == p.Branch && !w.Locked
		}
	}
	if !sourceOK || !targetOK {
		return fmt.Errorf("应用前分支已变化，请重新预览")
	}
	// 应用前先释放任务工作树内的主线程和子线程，避免写入主目录后才发现进程占用。
	unlock, err := lockAgentTree(ctx, t.Path)
	if err != nil {
		return err
	}
	defer unlock()
	ctx = context.WithValue(ctx, lockedAgentTree{}, writeRoot(t.Path))
	if err = applyPatch(ctx, root, p.patch); err != nil {
		return fmt.Errorf("主目录已变化，未能应用，请重新预览：%w", err)
	}
	if err = clearAppliedTree(ctx, root, t, p); err != nil {
		return fmt.Errorf("已应用，工作树保留：%w", err)
	}
	s.TreeApplied = p.source != p.initial
	return store.releaseParallel(ctx, s, root, automatic)
}

// releaseParallel 工作树移除后解除主会话及其子线程绑定，自动模式保留对话。
func (store *chatStore) releaseParallel(ctx context.Context, s *chatSession, root string, automatic bool) error {
	t := s.Parallel
	if !automatic {
		s.Status, s.Previous = "已归档", s.Status
	}
	s.saved, s.TreeIssue = false, ""
	s.verifiedTree = ""
	s.Dir, s.ProjectRoot, s.WorktreeDir, s.Thread, s.Parallel = root, "", "", "", nil
	s.Baseline, s.ClaudeCost = nil, nil
	for _, c := range store.childSessions(s.ID) {
		if !automatic && c.Status != "已归档" {
			c.Status, c.Previous = "已归档", c.Status
		}
		c.Dir, c.ProjectRoot, c.WorktreeDir, c.Thread = root, "", "", ""
		c.Baseline, c.ClaudeCost = nil, nil
		c.saved = false
	}
	if _, err := runGit(ctx, root, "branch", "-d", "--", t.Branch); err != nil {
		return fmt.Errorf("已应用并移除工作树，临时分支 %s 仍保留：%w", t.Branch, err)
	}
	return nil
}
