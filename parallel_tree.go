package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// parallelTree 记录自动创建时的来源，手动选择的工作树不授予自动清理权限。
type parallelTree struct {
	Path, Branch, Base, Start string
	Auto                      bool
	Snapshot                  string
}

// newParallelTree 从当前分支创建独立工作树并带入本地修改。
func newParallelTree(root string, id int) (*parallelTree, error) {
	return createSessionTree(root, chatCommand{ID: id})
}

// 同一窗口的发送命令串行处理，取消请求通过 HTTP 独立到达。
type treeSend struct {
	id  int
	seq int64
}

var treeCancels sync.Map

func createSessionTree(root string, cmd chatCommand) (tree *parallelTree, err error) {
	id := cmd.ID
	parentCtx, stop := context.WithCancel(context.Background())
	defer stop()
	key := treeSend{id, cmd.SendID}
	if cmd.treeProgress != nil {
		treeCancels.Store(key, stop)
		defer treeCancels.Delete(key)
	}
	stage := ""
	report := func(name string) {
		stage = name
		if cmd.treeProgress != nil {
			cmd.treeProgress(name)
		}
	}
	defer func() {
		if err == nil {
			return
		}
		if parentCtx.Err() != nil || errors.Is(err, context.Canceled) {
			err = fmt.Errorf("已取消工作树准备（%s）：%w", stage, err)
		} else if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%s超时：%w", stage, err)
		} else {
			err = fmt.Errorf("%s失败：%w", stage, err)
		}
	}()
	report("检查 Git 仓库")
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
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
	cancel()
	report("创建独立工作树")
	ctx, cancel = context.WithTimeout(parentCtx, 3*time.Minute)
	defer cancel()
	w, err := createGitWorktree(ctx, root, target, cfg.BranchPrefix+name, true)
	if err != nil {
		return nil, fmt.Errorf("%w，请检查 %s（%s）", err, target, cfg.BranchPrefix+name)
	}
	t := &parallelTree{Path: w.Path, Branch: w.Branch, Base: base.Branch, Start: w.Head}
	if w.Head != base.Head {
		err = fmt.Errorf("创建时项目分支已变化，请重试")
	} else {
		err = seedParallel(parentCtx, root, t, report)
	}
	if err != nil {
		if cleanup := t.discardUnused(root); cleanup != nil {
			return nil, fmt.Errorf("%w；请在工作树管理中检查 %s（%s）：%v", err, t.Path, t.Branch, cleanup)
		}
		return nil, err
	}
	return t, nil
}

// devDeckBuildFile 仅识别本项目本地编译生成的普通文件。
func devDeckBuildFile(dir, name string) bool {
	switch name {
	case "workbench/assets/heic.js", "workbench/assets/ui.css", "workbench/assets/ui.js",
		"build/DevDeck-Lite.exe", "build/WebView2Loader.dll",
		"build/run/DevDeck-Lite.exe", "build/run/WebView2Loader.dll":
		info, err := os.Lstat(filepath.Join(dir, name))
		return err == nil && info.Mode().IsRegular()
	}
	return false
}

// parallelIgnoredNotice 列出需保留的忽略项，跳过已确认的依赖和本项目构建产物。
func parallelIgnoredNotice(ctx context.Context, dir string) (string, error) {
	raw, err := runGit(ctx, dir, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return "", err
	}
	var paths []string
	count := 0
	devDeck := false
	if strings.Contains(string(raw), "build/") || strings.Contains(string(raw), "workbench/assets/ui.") {
		mod, e := os.ReadFile(filepath.Join(dir, "go.mod"))
		line, _, _ := strings.Cut(string(mod), "\n")
		devDeck = e == nil && strings.TrimSpace(line) == "module devdeck"
	}
	var checkIgnored func(string)
	checkIgnored = func(name string) {
		if devDeck && devDeckBuildFile(dir, name) {
			return
		}
		// Git 会折叠整个忽略目录，仅展开已知层级，未知内容仍阻止清理。
		if devDeck && (name == "build/" || name == "build/run/") {
			path := filepath.Join(dir, name)
			if info, e := os.Lstat(path); e == nil && info.IsDir() {
				if entries, e := os.ReadDir(path); e == nil {
					for _, entry := range entries {
						child := name + entry.Name()
						if entry.IsDir() {
							child += "/"
						}
						checkIgnored(child)
					}
					return
				}
			}
		}
		count++
		if len(paths) < 5 {
			paths = append(paths, name)
		}
	}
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
		checkIgnored(name)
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
func (t *parallelTree) discardUnused(root string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	trees, err := listGitWorktrees(ctx, root)
	if err != nil {
		return err
	}
	for _, w := range trees {
		if w.Path != t.Path {
			continue
		}
		if w.Head != t.Start || w.Branch != t.Branch || w.IsMain || w.Locked {
			return fmt.Errorf("工作树状态已变化")
		}
		if err = cleanTree(ctx, w.Path, true); err != nil {
			return err
		}
		if err = removeGitWorktree(ctx, root, w.Path); err != nil {
			return err
		}
		_, err = runGit(ctx, root, "branch", "-d", "--", w.Branch)
		return err
	}
	return fmt.Errorf("工作树未登记")
}

type treePreview struct {
	Base, Branch, Stamp, Summary, Patch, Blocked, Retain string
	Conflicts                                            []treeConflict `json:",omitempty"`
}

type treeApplyResult struct {
	Files    int
	Retained string
	Conflict *treePreview `json:",omitempty"`
	err      error
}

// applyTreeNow 绑定点击时的工作树，直接返回应用结果或待编辑的冲突。
func (store *chatStore) applyTreeNow(cmd chatCommand, dirs map[string]string) (out treeApplyResult) {
	s := store.find(cmd.ID)
	if s == nil || s.Parallel == nil || s.WorktreeDir == "" || s.WorktreeDir != cmd.Request.WorktreeDir || s.Project != cmd.Request.Project {
		out.err = fmt.Errorf("会话或工作树已变化，请重新检查")
		return
	}
	if out.err = store.ensureBody(s); out.err == nil {
		out.err = store.applyParallelResult(s, dirs, "", nil, cmd.Resolution, &out)
	}
	return
}

// finishParallel 串行复核会话和预览版本，仅应用预览中的内容，失败保留现场。
func (store *chatStore) finishParallel(s *chatSession, dirs map[string]string, stamp string) error {
	return store.applyParallel(s, dirs, stamp, nil, nil)
}

// applyParallel 复用手动与自动应用的分支、版本和冲突检查，子线程不得直接应用工作树。
func (store *chatStore) applyParallel(s *chatSession, dirs map[string]string, stamp string, completion *treeCompletion, resolution *treeResolution) error {
	return store.applyParallelResult(s, dirs, stamp, completion, resolution, nil)
}

// applyParallelResult 共用归属、预合并和清理校验，直接应用时复用本次生成的完整补丁。
func (store *chatStore) applyParallelResult(s *chatSession, dirs map[string]string, stamp string, completion *treeCompletion, resolution *treeResolution, out *treeApplyResult) error {
	if s.ParentID > 0 {
		return fmt.Errorf("子线程不支持应用工作树，请在主会话操作")
	}
	automatic := completion != nil
	t := s.Parallel
	root := dirs[s.Project]
	if t == nil || t.Start == "" || t.Path != s.Dir || t.Path != s.WorktreeDir || !s.belongsTo(dirs) || s.Status == "已归档" || len(s.Follows) > 0 {
		return fmt.Errorf("会话归属已变化或仍有待发送消息")
	}
	if store.targetRunning(root) {
		return fmt.Errorf("请等待主目录写入任务结束")
	}
	for _, other := range store.items {
		if !strings.EqualFold(other.Dir, t.Path) {
			continue
		}
		if other.interrupted() || store.jobs[other.ID] != nil || len(other.Follows) > 0 {
			return fmt.Errorf("请等待工作树任务结束")
		}
		if other != s && other.ParentID != s.ID && (other.Parallel != nil || other.Project != s.Project || (other.Status != "已完成" && other.Status != "已归档")) {
			return fmt.Errorf("其他会话仍关联此工作树，请保留目录并手动检查")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	p, err := prepareApplication(ctx, root, t.Path)
	defer func() { p.patch.close() }()
	if err != nil {
		return err
	}
	if out != nil && (p.Base != t.Base || p.Branch != t.Branch) {
		return fmt.Errorf("工作树分支已变化，请重新检查")
	}
	if out != nil && resolution == nil && len(p.conflictPaths) > 0 {
		if err = p.resolve(ctx, root, nil); err != nil {
			return err
		}
		out.Conflict = &p.treePreview
		return nil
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
	if (!automatic && out == nil && p.Stamp != stamp) || p.Base != t.Base || p.Branch != t.Branch {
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

	writeCtx, stopWrite := context.WithTimeout(context.Background(), 3*time.Minute)
	defer stopWrite()
	ctx = writeCtx
	if err = applyPatch(ctx, root, p.patch); err != nil {
		return fmt.Errorf("应用到主目录失败，请重新预览：%w", err)
	}
	if out != nil {
		out.Files = p.patch.files
	}
	cleanupCtx, stopCleanup := context.WithTimeout(context.Background(), 3*time.Minute)
	defer stopCleanup()
	ctx = context.WithValue(cleanupCtx, lockedAgentTree{}, writeRoot(t.Path))
	err = clearAppliedTree(ctx, root, t, p)
	if retained, ok := err.(*retainedTree); ok {
		// 保留工作树时推进已核实的基线，后续只应用新增改动。
		old := p.initial
		if p.legacy {
			old = ""
		}
		if _, e := runGit(ctx, t.Path, "update-ref", "refs/worktree/devdeck-base", p.source, old); e != nil {
			return fmt.Errorf("已应用，工作树保留，更新任务基线失败：%w", e)
		}
		t.Snapshot = p.source
		s.TreeApplied, s.saved = true, false
		s.TreeIssue = "已应用到主目录，已保留工作树。" + retained.notice
		store.archiveAppliedPlan(s)
		if out != nil {
			out.Retained = retained.notice
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("已应用，工作树保留：%w", err)
	}
	s.TreeApplied = s.TreeApplied || p.source != p.initial
	if err = store.releaseParallel(ctx, s, root, automatic); err != nil {
		return err
	}
	store.archiveAppliedPlan(s)
	return nil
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
	s.Parked, s.NativeProgress = nil, nil
	s.Baseline, s.ClaudeCost = nil, nil
	for _, c := range store.items {
		// 清理后解除同项目历史会话的失效目录绑定，保留其归档状态。
		if c.ParentID != s.ID && !strings.EqualFold(c.Dir, t.Path) {
			continue
		}
		if c.ParentID == s.ID && !automatic && c.Status != "已归档" {
			c.Status, c.Previous = "已归档", c.Status
		}
		c.Dir, c.ProjectRoot, c.WorktreeDir, c.Thread = root, "", "", ""
		c.Parked, c.NativeProgress = nil, nil
		c.Baseline, c.ClaudeCost = nil, nil
		c.saved = false
	}
	if _, err := runGit(ctx, root, "branch", "-d", "--", t.Branch); err != nil {
		return fmt.Errorf("已应用并移除工作树，临时分支 %s 仍保留：%w", t.Branch, err)
	}
	return nil
}
