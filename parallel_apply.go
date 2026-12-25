package main

import (
	"context"

	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// checkSnapshotIndex 检查真实索引中是否有未解决的冲突。
func checkSnapshotIndex(ctx context.Context, dir string) error {
	raw, err := runGit(ctx, dir, "ls-files", "-u")
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		return fmt.Errorf("目录中已有未解决的 Git 冲突")
	}
	return nil
}

// parallelSnapshot 用临时索引记录可见工作区，包括未跟踪文件，保留真实暂存区。
func parallelSnapshot(ctx context.Context, dir string) (string, error) {
	if err := checkSnapshotIndex(ctx, dir); err != nil {
		return "", err
	}
	return snapshotFiles(ctx, dir)
}

// snapshotFiles 只操作临时索引，允许调用方同时检查真实索引。
func snapshotFiles(ctx context.Context, dir string) (string, error) {
	tmp, err := os.MkdirTemp("", "devdeck-index-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	var raw []byte
	for _, args := range [][]string{{"read-tree", "HEAD"}, {"add", "-A", "--", "."}, {"write-tree"}} {
		raw, err = runGitInput(ctx, dir, index, nil, args...)
		if err != nil {
			return "", fmt.Errorf("读取工作区快照失败：%w", err)
		}
	}
	return strings.TrimSpace(string(raw)), nil
}

// parallelBase 工作树专属引用让初始快照随工作树保存和回收。
func parallelBase(ctx context.Context, dir string) (string, error) {
	raw, err := runGit(ctx, dir, "rev-parse", "--verify", "refs/worktree/devdeck-base^{tree}")
	if err != nil {
		return "", fmt.Errorf("缺少工作树初始快照，请保留目录并手动处理：%w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// seedParallel 复制启动时的工作区内容，不暂存主目录或任务目录中的文件。
func seedParallel(parent context.Context, root string, t *parallelTree, report func(string)) error {
	report("记录主目录快照")
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	base, err := parallelSnapshot(ctx, root)
	if err != nil {
		return err
	}
	cancel()
	report("复制项目当前修改")
	ctx, cancel = context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	patch, err := parallelPatch(ctx, root, t.Start, base)
	defer patch.close()
	if err != nil {
		return err
	}
	if _, err = runGit(ctx, t.Path, "update-ref", "refs/worktree/devdeck-base", base); err != nil {
		return err
	}
	// .gitattributes 也可能未提交。新目录尚未写入规则时，按初始快照转换换行。
	if patch.attributes {
		patch.attrSource = base
	}
	if err = applyPatch(ctx, t.Path, patch); err != nil {
		return err
	}
	cancel()
	report("校验工作树内容")
	ctx, cancel = context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	actual, err := parallelSnapshot(ctx, t.Path)
	if err != nil {
		return err
	}
	if actual != base {
		return fmt.Errorf("工作树内容与初始快照不一致，已保留 %s", t.Path)
	}
	t.Snapshot = base
	return parent.Err()
}

type treeApplication struct {
	legacy          bool
	index, headTree string
	treePreview
	conflictPaths                                           []string
	initial, source, target, sourceHead, targetHead, result string
	patch                                                   diskPatch
}

// prepareApplication 将起点、当前主目录和任务结果三方预合并，冲突时不触碰工作区。
func prepareApplication(ctx context.Context, root, path string) (treeApplication, error) {
	return prepareMerge(ctx, root, path, false)
}

// prepareMerge 预览时并行生成展示文本和应用补丁，正式应用只生成补丁。
func prepareMerge(ctx context.Context, root, path string, preview bool) (p treeApplication, err error) {
	trees, err := listGitWorktrees(ctx, root)
	if err != nil {
		return p, err
	}
	for _, w := range trees {
		if strings.EqualFold(w.Path, root) {
			p.Base, p.targetHead = w.Branch, w.Head
		}
		if strings.EqualFold(w.Path, path) && !w.IsMain && !w.Locked {
			p.Branch, p.sourceHead = w.Branch, w.Head
		}
	}
	if p.Base == "" || p.Branch == "" || p.Base == p.Branch {
		return p, fmt.Errorf("工作树已变更、锁定或未绑定分支")
	}
	// 分支归属核实后再访问任务目录，独立读取起点、索引和两端文件。
	var wg sync.WaitGroup
	var sourceErr, targetErr, ignoredErr, stagedErr, rootErr, baseErr error

	wg.Go(func() {
		raw, e := runGit(ctx, path, "rev-parse", p.sourceHead+"^{tree}", "refs/worktree/devdeck-base^{tree}")
		baseErr = e
		if e == nil {
			p.headTree, p.initial, _ = strings.Cut(strings.TrimSpace(string(raw)), "\n")
		}
	})
	wg.Go(func() { p.source, sourceErr = snapshotFiles(ctx, path) })
	wg.Go(func() { p.target, targetErr = snapshotFiles(ctx, root) })
	wg.Go(func() { rootErr = checkSnapshotIndex(ctx, root) })
	wg.Go(func() { p.Retain, ignoredErr = parallelIgnoredNotice(ctx, path) })
	wg.Go(func() {
		// write-tree 遇到未合并的索引会失败，无需再单独执行 ls-files。
		raw, e := runGit(ctx, path, "write-tree")
		if e != nil {
			if conflict := checkSnapshotIndex(ctx, path); conflict != nil {
				e = conflict
			}
		}
		p.index, stagedErr = strings.TrimSpace(string(raw)), e
	})
	wg.Wait()
	for _, e := range []error{rootErr, stagedErr, sourceErr, targetErr, ignoredErr} {
		if e != nil {
			return p, e
		}
	}
	if baseErr != nil || p.initial == "" {
		// 旧工作树从已提交版本创建，确认应用时再用会话记录核对起点。
		base, e := runGit(ctx, root, "merge-base", p.targetHead, p.sourceHead)
		if e != nil {
			return p, e
		}
		raw, e := runGit(ctx, root, "rev-parse", "--verify", strings.TrimSpace(string(base))+"^{tree}")
		if e != nil {
			return p, e
		}
		p.legacy, p.initial = true, strings.TrimSpace(string(raw))
	}
	// 确认范围包括任务来源及是否清理，主目录只核对涉及的内容。
	p.Stamp = fmt.Sprintf("%s:%s:%s:%t", p.sourceHead, p.initial, p.source, p.Retain != "")
	if p.index != p.headTree {
		if err = p.checkIndex(ctx, path); err != nil {
			return p, err
		}
	}
	p.result = p.source
	if p.source == p.initial || p.target == p.source {
		p.result = p.target
	} else if p.target != p.initial {
		raw, e := runGit(ctx, root, "merge-tree", "--write-tree", "--name-only", "-z", "--no-messages", "--merge-base="+p.initial, p.target, p.source)
		if e != nil {
			if p.Blocked != "" {
				return p, nil
			}
			p.Blocked = "预合并失败，请检查 Git 版本和仓库状态"
			if tree, names, ok := strings.Cut(string(raw), "\x00"); ok && strings.TrimRight(names, "\x00") != "" {
				p.result = tree
				p.conflictPaths = strings.Split(strings.TrimRight(names, "\x00"), "\x00")
				p.Blocked = "工作树与主目录存在冲突：" + strings.Join(p.conflictPaths, "、")
			}
			return p, nil
		}
		p.result = strings.TrimRight(string(raw), "\x00\r\n")
	}
	var previewErr error
	if p.target != p.result {
		if preview && p.Blocked == "" {
			wg.Go(func() { previewErr = p.readPreviewDiff(ctx, root, p.target, p.result) })
		}
		p.patch, err = parallelPatch(ctx, root, p.target, p.result)
		wg.Wait()
		if err == nil {
			err = previewErr
		}
	}
	// 主目录无关变化不影响确认，仍绑定任务来源和完整二进制补丁。
	p.Stamp += fmt.Sprintf(":%x", p.patch.digest)
	return p, err
}

// checkIndex 仅拦截同一路径在暂存区和工作区存在不同改动的情况。
func (p *treeApplication) checkIndex(ctx context.Context, path string) error {
	if p.index == p.source {
		return nil
	}
	changed, err := runGit(ctx, path, "diff", "--no-renames", "--name-only", "-z", p.sourceHead, p.index, "--")
	if err != nil || len(changed) == 0 {
		return err
	}
	dirty, err := runGit(ctx, path, "diff", "--no-renames", "--name-only", "-z", p.index, p.source, "--")
	if err != nil {
		return err
	}
	staged := map[string]bool{}
	for name := range strings.SplitSeq(string(changed), "\x00") {
		staged[name] = true
	}
	for name := range strings.SplitSeq(string(dirty), "\x00") {
		if name != "" && staged[name] {
			p.Blocked = "工作树暂存版本与当前文件不同，请先检查：" + name
			break
		}
	}
	return nil
}

// inspectParallel 预演任务应用，冲突时只读取合并对象。
func inspectParallel(ctx context.Context, root, path string) (treePreview, error) {
	return previewParallel(ctx, root, path, nil)
}

// previewParallel 以相同快照预览冲突选择或最终补丁。
func previewParallel(ctx context.Context, root, path string, resolution *treeResolution) (treePreview, error) {
	p, err := prepareMerge(ctx, root, path, resolution == nil)
	defer func() { p.patch.close() }()
	if err != nil {
		return p.treePreview, err
	}
	if resolution != nil || len(p.conflictPaths) > 0 {
		if err = p.resolve(ctx, root, resolution); err != nil || resolution == nil {
			return p.treePreview, err
		}
	}
	if p.Blocked != "" {
		err = p.readPreviewDiff(ctx, root, p.initial, p.source)
	} else if resolution != nil {
		err = p.readPreviewDiff(ctx, root, p.target, p.result)
	}
	return p.treePreview, err
}

// readPreviewDiff 读取供用户核对的变更统计和文本差异。
func (p *treeApplication) readPreviewDiff(ctx context.Context, root, from, to string) error {
	raw, err := boundedTreePreview(ctx, root, from, to)
	if err != nil {
		return err
	}
	p.Summary, p.Patch, _ = strings.Cut(string(raw), "\n\n")
	return nil
}

// retainedTree 表示两端内容已核实，仅因忽略文件保留工作树。
type retainedTree struct{ notice string }

// Error 返回保留工作树的具体原因。
func (r *retainedTree) Error() string { return r.notice }

// clearAppliedTree 复核两端后仅撤回已应用的工作区差异，使用非强制移除。
func clearAppliedTree(ctx context.Context, root string, t *parallelTree, p treeApplication) (err error) {
	// 两端使用独立临时索引，可并行复核，清理前必须都通过。
	var wg sync.WaitGroup
	var source, target string
	var sourceErr, targetErr error
	wg.Go(func() { source, sourceErr = parallelSnapshot(ctx, t.Path) })
	wg.Go(func() { target, targetErr = parallelSnapshot(ctx, root) })
	wg.Wait()
	if err = errors.Join(sourceErr, targetErr); err != nil {
		return err
	}
	if source != p.source || target != p.result {
		return fmt.Errorf("应用期间文件发生变化")
	}
	head, err := runGit(ctx, t.Path, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != p.sourceHead {
		return fmt.Errorf("任务分支已变化")
	}
	index, err := runGit(ctx, t.Path, "write-tree")
	if err != nil || strings.TrimSpace(string(index)) != p.index {
		return fmt.Errorf("应用期间工作树暂存区已变化")
	}
	notice, err := parallelIgnoredNotice(ctx, t.Path)
	if err != nil {
		return err
	}
	if notice == "" {
		notice = p.Retain
	}
	if notice != "" {
		return &retainedTree{notice}
	}
	// 已核对的 HEAD 树无需再生成空补丁。
	cleanupBase := p.headTree
	if cleanupBase == "" {
		cleanupBase = p.sourceHead
	}
	undo, err := parallelPatch(ctx, t.Path, p.source, cleanupBase)
	defer undo.close()
	if err != nil {
		return err
	}
	// 仅撤回已核实的任务暂存差异，清理失败时还原原始暂存版本。
	unstage, err := parallelPatch(ctx, t.Path, p.index, cleanupBase)
	defer unstage.close()
	if err != nil {
		return err
	}
	if unstage.files > 0 {
		if err = unstage.apply(ctx, t.Path, "--cached", "--whitespace=nowarn", "-"); err != nil {
			return err
		}
		defer func() {
			if err != nil {
				if restore := unstage.apply(ctx, t.Path, "--cached", "-R", "--whitespace=nowarn", "-"); restore != nil {
					err = errors.Join(err, fmt.Errorf("恢复暂存快照 %s：%w", p.index, restore))
				}
			}
		}()
	}
	if err = applyPatch(ctx, t.Path, undo); err != nil {
		return err
	}
	if err = cleanTree(ctx, t.Path, true); err == nil {
		err = removeGitWorktree(ctx, root, t.Path)
	}
	if err != nil && undo.files > 0 {
		if restore := undo.apply(ctx, t.Path, "-R", "--whitespace=nowarn", "-"); restore != nil {
			return fmt.Errorf("清理失败，任务快照 %s：%w", p.source, restore)
		}
	}
	return err
}
