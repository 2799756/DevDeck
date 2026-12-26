package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

// checkpointRange 仅冻结同一会话、同一目录两个轮次起点之间的差异，旧轮在前。
func (s *chatStore) checkpointRange(session int, dir string, q reviewRequest) ([]*roundChanges, bool, error) {
	var history []*roundChanges
	start, end := -1, -1
	for _, r := range s.rounds {
		if r.session != session || r.project != q.Project || r.dir != dir {
			continue
		}
		if r.id == q.RoundID || q.RoundID == "" && len(history) == 0 {
			start = len(history)
		}
		if q.CompareID != "" && r.id == q.CompareID {
			end = len(history)
		}
		history = append(history, r)
	}
	if start == end || start < 0 || q.CompareID != "" && end < 0 {
		return nil, false, fmt.Errorf("检查点已失效，请刷新")
	}
	reverse := start < end
	if reverse {
		start, end = end, start
	}
	var rounds []*roundChanges
	for i := start; i > end; i-- {
		r := *history[i]
		r.files = make(map[string]*filePair, len(history[i].files))
		for path, p := range history[i].files {
			f := *p
			r.files[path] = &f
		}
		rounds = append(rounds, &r)
	}
	return rounds, reverse, nil
}

type checkpointDelta struct {
	files   map[string]*filePair
	blocked map[string]string
	stamp   string
	skipped int
}

// buildCheckpoint 将相邻增量串起来。轮间手改、磁盘漂移和无法归属的修改只允许对比或在副本中恢复。
func buildCheckpoint(ctx context.Context, dir string, rounds []*roundChanges, current, reverse bool) (checkpointDelta, error) {
	d := checkpointDelta{files: map[string]*filePair{}, blocked: map[string]string{}}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return d, err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return d, err
	}
	h := sha256.New()
	for _, r := range rounds {
		if r.notice != "" {
			return d, fmt.Errorf("检查点不完整：%s", r.notice)
		}
		if r.root == nil || !os.SameFile(info, r.root) {
			return d, fmt.Errorf("工作目录已被替换")
		}
		fmt.Fprintln(h, r.id)
		d.skipped = max(d.skipped, r.skipped)
		for name, entry := range r.files {
			if err := ctx.Err(); err != nil {
				return d, err
			}
			p, err := entry.loaded()
			if err != nil {
				return d, err
			}
			f := d.files[name]
			if f == nil {
				f = &filePair{before: p.before}
				d.files[name] = f
			} else if !sameImage(f.after, p.before) {
				d.blocked[name] = "轮次之间存在其他修改"
			}
			f.after = p.after
			if !p.verified {
				d.blocked[name] = "无法核实该文件的全部修改来源"
			}
		}
	}
	var bytes int
	for _, name := range slices.Sorted(maps.Keys(d.files)) {
		if err := ctx.Err(); err != nil {
			return d, err
		}
		f := d.files[name]
		if current {
			now, err := readImage(root, name)
			if err != nil {
				return d, fmt.Errorf("%s：%w", name, err)
			}
			if !sameImage(f.after, now) {
				d.blocked[name] = "当前文件与最近一次记录不一致"
			}
			f.after = now
		}
		bytes += len(f.before.data) + len(f.after.data)
		if bytes > 64<<20 {
			return d, fmt.Errorf("文件变化超过 64 MiB，请选择更近的检查点")
		}
		if reverse {
			f.before, f.after = f.after, f.before
		}
		if sameImage(f.before, f.after) {
			delete(d.files, name)
			continue
		}
		fmt.Fprintf(h, "%q %q ", name, d.blocked[name])
		for _, img := range []fileImage{f.before, f.after} {
			fmt.Fprintf(h, "%t %d %x\n", img.present, img.mode, sha256.Sum256(img.data))
		}
	}
	d.stamp = fmt.Sprintf("%x", h.Sum(nil))
	return d, nil
}

func (d checkpointDelta) preview(ctx context.Context, q reviewRequest, v *reviewView) {
	v.Skipped = d.skipped
	if d.skipped > 0 {
		v.Message = "快照采集范围受限，仅展示和恢复已记录的文件。"
	}
	v.Files = []reviewFile{}
	for _, path := range slices.Sorted(maps.Keys(d.files)) {
		f := d.files[path]
		kind := "M"
		if !f.before.present {
			kind = "A"
		} else if !f.after.present {
			kind = "D"
		}
		v.Files = append(v.Files, reviewFile{Path: path, Kind: kind, Blocked: d.blocked[path]})
	}
	if len(v.Files) == 0 {
		v.Message = "所选范围内没有可比较的文件变化"
		return
	}
	v.Path = q.Path
	if d.files[v.Path] == nil {
		v.Path = v.Files[0].Path
	}
	p := d.files[v.Path]
	patch, err := pairDiff(ctx, p.before, p.after)
	if err != nil {
		v.Message = err.Error()
		return
	}
	v.Before, v.After = previewText(p.before), previewText(p.after)
	v.Patch = patch
	if len(patch) > 512<<10 || strings.Count(patch, "\n") > 6000 {
		v.Message = "差异过长，仅显示前部。恢复操作针对完整文件。"
		v.Patch = trimReviewPatch(patch)
	}
	if q.CompareID == "" {
		v.Token = d.stamp
	}
}

// restore 预检全选范围，再逐文件隔离并核实。失败时仅撤回本次写入，绝不覆盖并发修改。
func (d checkpointDelta) restore(dir string, paths []string, source *roundChanges, fork bool) (*roundChanges, error) {
	if len(paths) == 0 || len(paths) > len(d.files) {
		return nil, fmt.Errorf("请选择要恢复的文件")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !fork && !os.SameFile(info, source.root) {
		return nil, fmt.Errorf("目录已变化")
	}
	r := &roundChanges{id: id(), session: source.session, project: source.project, dir: dir, root: info, at: time.Now().UnixMilli(), files: map[string]*filePair{}}
	for _, path := range paths {
		p := d.files[path]
		if p == nil || r.files[path] != nil || !fork && d.blocked[path] != "" {
			return nil, fmt.Errorf("文件不可恢复：%s", path)
		}
		now, e := readImage(root, path)
		if e != nil || !sameImage(now, p.after) {
			return nil, fmt.Errorf("文件已变化或副本不一致：%s", path)
		}
		r.files[path] = &filePair{before: now, after: p.before, verified: true}
		r.size += len(now.data) + len(p.before.data)
	}
	var done []string
	for _, path := range paths {
		p := r.files[path]
		err = replaceCheckedImage(root, path, p.before, p.after, func() { done = append(done, path) })
		if err != nil {
			var failures []string
			for _, name := range slices.Backward(done) {
				f := r.files[name]
				if e := replaceCheckedImage(root, name, f.after, f.before, nil); e != nil {
					failures = append(failures, name+"："+e.Error())
				}
			}
			if len(failures) > 0 {
				return nil, fmt.Errorf("恢复失败：%w，回滚未完成，请检查 %s", err, strings.Join(failures, "，"))
			}
			return nil, fmt.Errorf("恢复已取消：%w", err)
		}
	}
	return r, nil
}

func (c *reviewController) checkpoint(p *workspacePacket, s *chatStore, cmd chatCommand, dir string, dispatch func(func())) {
	q := cmd.Review
	write := cmd.Action == "checkpointAction"
	prev := p.Review
	if write && (q.Mode != "checkpoint" || prev == nil || prev.Busy || prev.Mode != q.Mode || prev.Session != cmd.ID || prev.Project != q.Project || prev.RoundID != q.RoundID || q.CompareID != "" || prev.CompareID != "" || prev.Token == "" || prev.Token != q.Token || s.writeConflict(dir) || q.Op != "restore" && q.Op != "fork") {
		p.Notice = "检查点已失效或目录正在写入，请刷新"
		return
	}
	rounds, reverse, err := s.checkpointRange(cmd.ID, dir, q)
	if err != nil {
		c.close(p)
		v := &reviewView{Session: cmd.ID, Project: q.Project, Mode: "checkpoint", Checkpoints: s.listCheckpoints(cmd.ID, q.Project, dir)}
		if len(v.Checkpoints) > 0 || write {
			v.Message = err.Error()
		}
		p.Review = v
		return
	}
	if q.RoundID == "" {
		q.RoundID = rounds[0].id
	}
	c.close(p)
	seq := c.serial
	c.writing = write
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	if !write {
		c.cancel = cancel
	}
	v := reviewView{Mode: "checkpoint", Project: q.Project, Session: cmd.ID, RoundID: q.RoundID, CompareID: q.CompareID, Path: q.Path, Checkpoints: s.listCheckpoints(cmd.ID, q.Project, dir)}
	busy := v
	busy.Busy = true
	p.Review = &busy
	go func() {
		defer cancel()
		delta, e := buildCheckpoint(ctx, dir, rounds, q.CompareID == "", reverse)
		var restored *roundChanges
		if e == nil && write {
			switch {
			case delta.stamp != q.Token:
				e = fmt.Errorf("检查点或磁盘内容已变化，请刷新后再操作")
			case q.Op == "restore":
				restored, e = delta.restore(dir, q.Paths, rounds[0], false)
			case q.Op == "fork":
				var tree *parallelTree
				tree, e = newParallelTree(dir, cmd.ID)
				if e == nil {
					_, e = delta.restore(tree.Path, slices.Sorted(maps.Keys(delta.files)), rounds[0], true)
					if e != nil {
						e = fmt.Errorf("新工作树恢复失败，已保留 %s：%w", tree.Path, e)
					} else {
						v.ForkPath, v.ForkBranch = tree.Path, tree.Branch
					}
				}
			}
		}
		if restored != nil {
			rounds = append(rounds, restored)
			delta, e = buildCheckpoint(ctx, dir, rounds, true, false)
		}
		if e == nil {
			delta.preview(ctx, q, &v)
		} else {
			v.Message = e.Error()
		}
		if restored != nil {
			v.Message = fmt.Sprintf("已恢复 %d 个文件，暂存区未修改。", len(restored.files)) + v.Message
		}
		if v.ForkPath != "" {
			v.Message = "已创建工作树 " + v.ForkPath
		}
		dispatch(func() {
			if write {
				c.writing = false
			}
			if restored != nil {
				s.rounds = keepRound(s.rounds, restored)
			}
			if c.serial != seq || p.Selected != cmd.ID || p.Review == nil {
				if write {
					p.Notice = v.Message
				}
				return
			}
			v.Checkpoints = s.listCheckpoints(cmd.ID, q.Project, dir)
			if s.writeConflict(dir) {
				v.Token = ""
				if v.Message == "" {
					v.Message = "该目录有写入任务，请在结束后刷新再操作"
				}
			} else if s.findRoundByID(cmd.ID, q.Project, dir, q.RoundID) == nil {
				v.Token = ""
				v.Message += " 原检查点已过期，请选择其他轮次。"
			}
			p.Review = &v
		})
	}()
}
