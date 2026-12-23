package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxReviewFile  = 1 << 20
	maxRoundBytes  = 32 << 20
	maxReviewPaths = 30000
)

type fileImage struct {
	data    []byte
	mode    fs.FileMode
	present bool
}
type treeImage struct {
	files          map[string]fileImage
	skipped        map[string]bool
	bytes, limited int
	excluded       map[string]bool
	problem        string
	root           fs.FileInfo
}
type filePair struct {
	archive          string
	offset           int64
	split, total     int
	digest           [32]byte
	before, after    fileImage
	undone, verified bool
}
type roundChanges struct {
	beforeDirty            bool
	autoBase, verifiedTree string
	id                     string
	cache                  string
	dir, project           string
	session                int
	at                     int64
	files                  map[string]*filePair
	root                   fs.FileInfo
	size, skipped          int
	notice                 string
}

// reviewable 只接受项目相对路径，排除元数据、密钥和常见本地凭证。
func reviewable(name string) bool {
	if !fs.ValidPath(name) || name == "." || !filepath.IsLocal(filepath.FromSlash(name)) || strings.ContainsAny(name, "\\:\x00\r\n") {
		return false
	}
	for part := range strings.SplitSeq(strings.ToLower(name), "/") {
		switch part {
		case ".git", ".svn", ".hg", ".ssh", ".aws", ".gnupg", ".npmrc", ".netrc", "id_rsa", "id_ed25519", "credentials.json", "auth.json", "node_modules", ".venv", ".tools":
			return false
		}
		if strings.TrimRight(part, " .") != part || strings.HasPrefix(part, ".env") || strings.HasSuffix(part, ".env") {
			return false
		}
		switch filepath.Ext(part) {
		case ".key", ".pem", ".pfx", ".p12", ".jks":
			return false
		}
	}
	return true
}

// readImage 逐层拒绝链接及特殊文件，读取后再次核对文件身份与修改时间。
func readImage(root *os.Root, name string) (fileImage, error) {
	return readLimitedImage(root, name, maxReviewFile)
}

// readLimitedImage 按用途限制读取大小，保留路径与文件一致性检查。
func readLimitedImage(root *os.Root, name string, limit int) (fileImage, error) {
	var zero fileImage
	if !reviewable(name) {
		return zero, fmt.Errorf("路径不在可预览范围")
	}
	path := ""
	for part := range strings.SplitSeq(name, "/") {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return zero, nil
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return zero, fmt.Errorf("跳过链接或特殊文件")
		}
		if info.IsDir() {
			continue
		}
		if info.Size() > int64(limit) {
			return zero, fmt.Errorf("文件超过 %d MiB", limit>>20)
		}
	}
	f, err := root.Open(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return zero, fmt.Errorf("不是普通文件")
	}
	if info.Size() > int64(limit) {
		return zero, fmt.Errorf("文件超过 %d MiB", limit>>20)
	}
	data := make([]byte, int(info.Size()))
	_, err = io.ReadFull(f, data)
	if err != nil {
		return zero, err
	}
	end, err := root.Lstat(path)
	if err != nil || !os.SameFile(info, end) || !info.ModTime().Equal(end.ModTime()) || int64(len(data)) != end.Size() || len(data) > limit {
		return zero, fmt.Errorf("文件读取期间已变化")
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return zero, fmt.Errorf("二进制或非 UTF-8 文件")
	}
	return fileImage{data, info.Mode().Perm(), true}, nil
}

// captureTree 仅缓存普通文本，Git 项目按索引和未忽略路径选取，记录被排除的路径以防误判为新增。
func captureTree(ctx context.Context, dir string) treeImage {
	t := treeImage{excluded: map[string]bool{}, files: map[string]fileImage{}, skipped: map[string]bool{}}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.problem = "无法打开项目目录"
		return t
	}
	defer root.Close()
	t.root, err = root.Stat(".")
	if err != nil {
		t.problem = "无法确认项目目录"
		return t
	}
	var eligible map[string]bool
	dirs := map[string]bool{}
	ignored := map[string]bool{}
	// 正常仓库直接取清单，仅在失败时区分非 Git 目录与清单读取异常。
	raw, listErr := runGit(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ".")
	if listErr != nil {
		if _, e := runGit(ctx, dir, "rev-parse", "--is-inside-work-tree"); e == nil {
			t.problem = "无法取得 Git 文件清单"
			return t
		}
	} else {
		if ignoredRaw, e := runGit(ctx, dir, "ls-files", "--others", "--ignored", "--directory", "--exclude-standard", "-z", "--", "."); e == nil {
			for name := range strings.SplitSeq(string(ignoredRaw), "\x00") {
				if strings.HasSuffix(name, "/") {
					ignored[strings.TrimSuffix(name, "/")] = true
				}
			}
		}
		eligible = map[string]bool{}
		for _, p := range bytes.Split(raw, []byte{0}) {
			if len(p) > 0 {
				name := string(p)
				eligible[name] = true
				for i := strings.LastIndexByte(name, '/'); i >= 0; i = strings.LastIndexByte(name, '/') {
					name = name[:i]
					if dirs[name] {
						break
					}
					dirs[name] = true
				}
			}
		}
	}
	// 每批最多四个文件并行读取，按遍历顺序计入预算，避免大文件挤掉更早的路径。
	type candidate struct {
		path  string
		image fileImage
	}
	var batch [4]candidate
	var readers sync.WaitGroup
	count := 0
	collect := func() {
		readers.Wait()
		for _, item := range batch[:count] {
			img := item.image
			if !img.present || t.bytes+cap(img.data) > maxRoundBytes {
				t.limited++
				t.skipped[item.path] = true
				continue
			}
			t.bytes += cap(img.data)
			t.files[item.path] = img
		}
		clear(batch[:count])
		count = 0
	}
	n := 0
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, e error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e != nil {
			return e
		}
		if path == "." {
			return nil
		}
		if !reviewable(path) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		n++
		if n > maxReviewPaths {
			return fmt.Errorf("文件数量过多")
		}
		if d.IsDir() {
			if ignored[path] && !dirs[path] {
				t.excluded[path] = true
				return fs.SkipDir
			}
			t.skipped[path] = true
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			t.excluded[path] = true
			return nil
		}
		if eligible != nil && !eligible[path] {
			t.skipped[path] = true
			return nil
		}
		item := &batch[count]
		item.path = path
		readers.Go(func() {
			if ctx.Err() == nil {
				item.image, _ = readImage(root, path)
			}
		})
		count++
		if count == len(batch) {
			collect()
		}
		return nil
	})
	collect()
	if err != nil || ctx.Err() != nil {
		t.problem = "快照不完整（目录不可读、超时或超过 3 万项），已停用本轮撤销"
	}
	return t
}

// sameImage 同时比较内容、权限和存在状态，区分空文件和文件缺失。
func sameImage(a, b fileImage) bool {
	return a.present == b.present && a.mode == b.mode && bytes.Equal(a.data, b.data)
}

type checkpointSummary struct {
	ID            string
	At            int64
	Files, Undone int
}

// compareRound 为每轮分配独立标识，仅保留两端可核实的变更。
func compareRound(dir string, q agentRequest, a, b treeImage) *roundChanges {
	v := &roundChanges{id: id(), dir: dir, session: q.ID, project: q.Project, at: time.Now().UnixMilli(), files: map[string]*filePair{}, root: a.root}
	v.skipped = max(a.limited, b.limited)
	if a.problem != "" {
		v.notice = a.problem
		return v
	}
	if b.problem != "" {
		v.notice = b.problem
		return v
	}
	if !os.SameFile(a.root, b.root) {
		v.notice = "项目目录已替换，无法撤销"
		return v
	}
	add := func(path string) {
		x, y := a.files[path], b.files[path]
		for parent := path; parent != ""; {
			if a.excluded[parent] || b.excluded[parent] {
				return
			}
			i := strings.LastIndexByte(parent, '/')
			if i < 0 {
				break
			}
			parent = parent[:i]
		}
		if a.skipped[path] || b.skipped[path] || sameImage(x, y) {
			return
		}
		v.files[path] = &filePair{before: x, after: y}
		v.size += cap(x.data) + cap(y.data)
	}
	for k := range a.files {
		add(k)
	}
	for k := range b.files {
		if _, ok := a.files[k]; !ok {
			add(k)
		}
	}
	return v
}

// checkCurrent 仅允许撤销或重做能由 Agent 补丁完整解释的改动。
func (v *roundChanges) checkCurrent(path string) (*os.Root, error) {
	if pair := v.files[path]; pair != nil && !pair.verified {
		return nil, fmt.Errorf("无法核实全部改动来自 Agent，可能包含手动编辑，仅供预览")
	}
	return v.checkSnapshot(path)
}

// checkSnapshot 核对项目身份和磁盘内容，防止覆盖本轮结束后的编辑。
func (v *roundChanges) checkSnapshot(path string) (*os.Root, error) {
	pair := v.files[path]
	if pair == nil || !reviewable(path) {
		return nil, fmt.Errorf("文件不在本轮清单中")
	}
	pair, e := pair.loaded()
	if e != nil {
		return nil, e
	}
	root, e := os.OpenRoot(v.dir)
	if e != nil {
		return nil, e
	}
	info, e := root.Stat(".")
	if e != nil || !os.SameFile(v.root, info) {
		root.Close()
		return nil, fmt.Errorf("项目目录已变化")
	}
	now, e := readImage(root, path)
	expected := pair.after
	if pair.undone {
		expected = pair.before
	}
	if e != nil || !sameImage(now, expected) {
		root.Close()
		return nil, fmt.Errorf("文件已在本轮之后变化，已阻止覆盖。请检查工作区 Diff")
	}
	return root, nil
}

// restoreFile 只替换指定工作区文件，保留暂存区；先隔离并复核旧内容，再以独占方式创建。
func (v *roundChanges) restoreFile(path string) error {
	root, err := v.checkCurrent(path)
	if err != nil {
		return err
	}
	defer root.Close()
	p, err := v.files[path].loaded()
	if err != nil {
		return err
	}
	from, to := p.after, p.before
	if p.undone {
		from, to = to, from
	}
	return replaceCheckedImage(root, path, from, to, func() { v.files[path].undone = !p.undone })
}

// replaceCheckedImage 隔离并复核原内容，独占写入后再清理备份。
func replaceCheckedImage(root *os.Root, path string, from, to fileImage, applied func()) error {
	var err error
	name := filepath.FromSlash(path)
	backup := filepath.Join(filepath.Dir(name), ".devdeck-"+id()+".tmp")
	if from.present {
		if err = root.Rename(name, backup); err != nil {
			return err
		}
		held, e := readImage(root, filepath.ToSlash(backup))
		if e != nil || !sameImage(held, from) {
			return rollbackFile(root, name, backup, fmt.Errorf("文件刚被修改，已停止写入"))
		}
	}
	if to.present {
		if !from.present {
			if err = root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				return err
			}
		}
		err = createImage(root, name, to)
		if err != nil {
			if from.present {
				return rollbackFile(root, name, backup, err)
			}
			return err
		}
	}
	if applied != nil {
		applied()
	}
	if from.present {
		if err = root.Remove(backup); err != nil {
			return fmt.Errorf("已恢复，临时副本未删除：%s", backup)
		}
	}
	return nil
}

// createImage 独占创建，避免覆盖并发写入者；失败时只清理本次创建的文件。
func createImage(root *os.Root, name string, img fileImage) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, img.mode)
	if err != nil {
		return err
	}
	info, _ := f.Stat()
	_, err = f.Write(img.data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		if now, e := root.Lstat(name); e == nil && os.SameFile(info, now) {
			_ = root.Remove(name)
		}
	}
	return err
}

// rollbackFile 不覆盖并发生成的新文件，无法复位时明确告知保留的副本。
func rollbackFile(root *os.Root, name, backup string, cause error) error {
	if err := root.Link(backup, name); err == nil {
		_ = root.Remove(backup)
		return cause
	}
	return fmt.Errorf("%w；原内容已保留在 %s", cause, backup)
}

// keepRound 每会话保留最近八轮，再按全局数量和容量从最旧轮次淘汰。
func keepRound(rounds []*roundChanges, v *roundChanges) []*roundChanges {
	out := []*roundChanges{v}
	size := v.size
	count := 1
	for _, old := range rounds {
		if old == v {
			continue
		}
		if old.session == v.session {
			count++
			if count > 8 {
				old.discard()
				continue
			}
		}
		out = append(out, old)
		size += old.size
	}
	for len(out) > 24 || size > 64<<20 {
		last := len(out) - 1
		size -= out[last].size
		out[last].discard()
		out[last] = nil
		out = out[:last]
	}
	if len(out) > 0 {
		v.archiveFiles()
	}
	return out
}

// roundPaths 固定展示顺序，避免刷新时选择漂移。
func (v *roundChanges) roundPaths() []string {
	names := make([]string, 0, len(v.files))
	for name := range v.files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// boundedTree 约束每次快照的耗时，不因采集失败改变 Agent 的回复。
func boundedTree(ctx context.Context, dir string) treeImage {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return captureTree(ctx, dir)
}

// pruneRounds 项目变更、重关联、删除会话后释放旧目录快照。
func (s *chatStore) pruneRounds(dirs map[string]string) {
	s.rounds = slices.DeleteFunc(s.rounds, func(r *roundChanges) bool {
		c := s.find(r.session)
		remove := c == nil || c.Project != r.project || c.Dir != r.dir || !c.belongsTo(dirs)
		if remove {
			r.discard()
		}
		return remove
	})
}

// findRound 以会话、项目和目录三者核实快照归属。
func (s *chatStore) findRound(session int, project, dir string) *roundChanges {
	for _, r := range s.rounds {
		if r.session == session && r.project == project && r.dir == dir {
			return r
		}
	}
	return nil
}

// findRoundByID 仅在指定会话和项目目录内查找，未指定标识时取最新轮。
func (s *chatStore) findRoundByID(session int, project, dir, roundID string) *roundChanges {
	if roundID == "" {
		return s.findRound(session, project, dir)
	}
	for _, r := range s.rounds {
		if r.id == roundID && r.session == session && r.project == project && r.dir == dir {
			return r
		}
	}
	return nil
}

// listCheckpoints 按新到旧列出当前会话的检查点和已撤销文件数。
func (s *chatStore) listCheckpoints(session int, project, dir string) []checkpointSummary {
	var items []checkpointSummary
	for _, r := range s.rounds {
		if r.session != session || r.project != project || r.dir != dir {
			continue
		}
		item := checkpointSummary{ID: r.id, At: r.at, Files: len(r.files)}
		for _, p := range r.files {
			if p.undone {
				item.Undone++
			}
		}
		items = append(items, item)
	}
	return items
}

// reportedChange 仅接受当前轮次已完成的文件操作。
type reportedChange struct {
	Path, Diff string
	images     *reportedImages
	Kind       struct {
		Type     string
		MovePath *string
	}
}

// reportedImages 记录 ACP 完整文本的摘要，区分不存在和空文件，避免保留原始文本。
type reportedImages struct {
	before, after reportedImage
}

type reportedImage struct {
	present bool
	hash    [32]byte
}

// reportedText 将协议里的可选文本转成可连续核对的文件状态。
func reportedText(s *string) reportedImage {
	if s == nil {
		return reportedImage{}
	}
	return reportedImage{true, sha256.Sum256([]byte(*s))}
}

// matches 逐字节比对快照摘要，缺失的文件不能匹配空文件。
func (r reportedImage) matches(img fileImage) bool {
	return r.present == img.present && (!r.present || r.hash == sha256.Sum256(img.data))
}

// matches 只允许上报内容完整覆盖快照差异的文件撤销。
func (c reportedChange) matches(p *filePair) bool {
	a, b := p.before, p.after
	if c.images != nil {
		return (!a.present || !b.present || a.mode == b.mode) && c.images.before.matches(a) && c.images.after.matches(b)
	}
	switch c.Kind.Type {
	case "add":
		return !a.present && b.present && string(b.data) == c.Diff
	case "delete":
		return a.present && !b.present && string(a.data) == c.Diff
	case "update":
		return c.Kind.MovePath == nil && a.present && b.present && a.mode == b.mode && matchesPatch(string(a.data), string(b.data), c.Diff)
	}
	return false
}

var patchHeader = regexp.MustCompile(`^@@ -([0-9]+)(,[0-9]+)? \+([0-9]+)(,[0-9]+)? @@`)

// matchesPatch 在内存中重放补丁，要求快照中的未修改区段也逐字节一致。
func matchesPatch(before, after, diff string) bool {
	text, ok := replayPatch(before, diff)
	return ok && text == after
}

// replayPatch 严格校验新旧行号和上下文，支持连续编辑及文件末尾无换行标记。
func replayPatch(before, diff string) (string, bool) {
	if !strings.HasSuffix(diff, "\n") {
		return "", false
	}
	var out strings.Builder
	oldPos, newPos, oldLeft, newLeft := 0, 0, 0, 0
	seen, ended := false, false
	for diff != "" {
		var line string
		line, diff, _ = strings.Cut(diff, "\n")
		if strings.HasPrefix(line, "@@") {
			if oldLeft != 0 || newLeft != 0 {
				return "", false
			}
			m := patchHeader.FindStringSubmatch(line)
			if m == nil {
				return "", false
			}
			i, n := patchRange(m[1], m[2])
			j, k := patchRange(m[3], m[4])
			if i < oldPos || j < newPos || i-oldPos != j-newPos {
				return "", false
			}
			for oldPos < i {
				end := strings.IndexByte(before, '\n') + 1
				if end == 0 || ended {
					return "", false
				}
				out.WriteString(before[:end])
				before = before[end:]
				oldPos++
				newPos++
			}
			oldLeft, newLeft = n, k
			seen = true
			continue
		}
		if !seen && (strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ")) {
			continue
		}
		if !seen || len(line) == 0 || !strings.ContainsAny(line[:1], " +-") {
			return "", false
		}
		const marker = "\\ No newline at end of file\n"
		text := line[1:]
		noNewline := strings.HasPrefix(diff, marker)
		if noNewline {
			diff = diff[len(marker):]
		} else {
			text += "\n"
		}
		if line[0] != '+' {
			if oldLeft <= 0 || !strings.HasPrefix(before, text) || noNewline && (text == "" || text != before) {
				return "", false
			}
			before = before[len(text):]
			oldPos++
			oldLeft--
		}
		if line[0] != '-' {
			if newLeft <= 0 || ended || out.Len()+len(text) > maxReviewFile {
				return "", false
			}
			out.WriteString(text)
			ended = noNewline
			newPos++
			newLeft--
		}
	}
	if !seen || oldLeft != 0 || newLeft != 0 || ended && before != "" || out.Len()+len(before) > maxReviewFile {
		return "", false
	}
	out.WriteString(before)
	return out.String(), true
}

// matchReports 逐次核对同一文件的操作，任何一步缺少原文或涉及移动均保留为只读预览。
func matchReports(items []reportedChange, p *filePair) bool {
	if len(items) == 1 {
		return items[0].matches(p)
	}
	if len(items) == 0 || p.before.present && p.after.present && p.before.mode != p.after.mode {
		return false
	}
	if first := items[0].images; first != nil {
		if !first.before.matches(p.before) {
			return false
		}
		last := first.after
		for _, c := range items[1:] {
			if c.images == nil || c.images.before != last {
				return false
			}
			last = c.images.after
		}
		return last.matches(p.after)
	}
	present, content := p.before.present, string(p.before.data)
	for _, c := range items {
		if c.images != nil || c.Kind.MovePath != nil {
			return false
		}
		switch c.Kind.Type {
		case "add":
			if present || len(c.Diff) > maxReviewFile {
				return false
			}
			present, content = true, c.Diff
		case "delete":
			if !present || content != c.Diff {
				return false
			}
			present, content = false, ""
		case "update":
			if !present {
				return false
			}
			next, ok := replayPatch(content, c.Diff)
			if !ok {
				return false
			}
			content = next
		default:
			return false
		}
	}
	return present == p.after.present && content == string(p.after.data)
}

// changeReports 缓存有限的原生回执，只有连续的补丁或完整文本链才能通过来源核验。
func changeReports(dir string) (func(string, *filePair) bool, func([]reportedChange)) {
	reports := map[string][]reportedChange{}
	budget := maxRoundBytes
	record := func(items []reportedChange) {
		if reports == nil {
			return
		}
		for _, c := range items {
			path := c.Path
			if filepath.IsAbs(path) {
				var err error
				path, err = filepath.Rel(dir, path)
				if err != nil {
					continue
				}
			}
			path = filepath.ToSlash(filepath.Clean(path))
			if !reviewable(path) {
				continue
			}
			if c.images != nil {
				c.Diff = ""
			}
			if prev, exists := reports[path]; exists && (prev == nil || len(prev) >= 128) {
				reports[path] = nil
				continue
			}
			if len(reports) >= maxReviewPaths || len(c.Diff)+128 > budget {
				reports = nil
				return
			}
			budget -= len(c.Diff) + 128
			reports[path] = append(reports[path], c)
		}
	}
	return func(path string, p *filePair) bool { return matchReports(reports[path], p) }, record
}

// archiveFiles 按轮次写入临时文件，完整写入后才释放正文。
func (v *roundChanges) archiveFiles() {
	if v.cache != "" || len(v.files) == 0 {
		return
	}
	dir, err := os.MkdirTemp("", "devdeck-round-*")
	if err != nil {
		return
	}
	path := filepath.Join(dir, "images")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		os.RemoveAll(dir)
		return
	}
	var offset int64
	for _, p := range v.files {
		p.offset = offset
		p.split = len(p.before.data)
		p.total = p.split + len(p.after.data)
		h := sha256.New()
		for _, data := range [][]byte{p.before.data, p.after.data} {
			if _, err = f.Write(data); err != nil {
				f.Close()
				os.RemoveAll(dir)
				return
			}
			h.Write(data)
		}
		copy(p.digest[:], h.Sum(nil))
		offset += int64(p.total)
	}
	if f.Close() != nil {
		os.RemoveAll(dir)
		return
	}
	v.cache = dir
	for _, p := range v.files {
		p.archive = path
		p.before.data = nil
		p.after.data = nil
	}
}

// loaded 按需读取并校验单个文件的前后快照，不修改共享记录。
func (p *filePair) loaded() (*filePair, error) {
	if p.archive == "" {
		return p, nil
	}
	f, err := os.Open(p.archive)
	if err != nil {
		return nil, fmt.Errorf("读取变更快照：%w", err)
	}
	defer f.Close()
	data := make([]byte, p.total)
	if _, err = f.ReadAt(data, p.offset); err != nil {
		return nil, fmt.Errorf("读取变更快照：%w", err)
	}
	if sha256.Sum256(data) != p.digest {
		return nil, fmt.Errorf("变更快照校验失败")
	}
	out := *p
	out.before.data = data[:p.split:p.split]
	out.after.data = data[p.split:]
	return &out, nil
}

// discard 清理当前轮次独占的临时目录。
func (v *roundChanges) discard() {
	if v.cache != "" {
		_ = os.RemoveAll(v.cache)
	}
}
