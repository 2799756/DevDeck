package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type reviewFile struct {
	Blocked                 string `json:",omitempty"`
	Path, Kind              string
	Added, Removed          int
	Counted, Undone, Binary bool
}
type reviewView struct {
	CompareID                                  string `json:",omitempty"`
	ForkPath                                   string `json:",omitempty"`
	ForkBranch                                 string `json:",omitempty"`
	detail                                     string
	cache                                      *gitPreviewCache
	RoundID                                    string              `json:",omitempty"`
	Checkpoints                                []checkpointSummary `json:",omitempty"`
	Git                                        *gitSummary
	Skipped                                    int
	Before, After                              *string
	Session                                    int
	Project, Mode, Path, Patch, Message, Token string
	At                                         int64
	Files                                      []reviewFile
	Busy                                       bool
}
type reviewRequest struct {
	CompareID                  string
	Paths                      []string
	Detail                     string
	paths                      []string
	base                       []reviewFile
	FileOnly                   bool
	RoundID                    string `json:",omitempty"`
	Stamp, Op, Subject         string
	Project, Mode, Path, Token string
}

// runGit 使用参数数组、字面路径和只读命令，不执行外部 diff 或 textconv。
func runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return runGitInput(ctx, dir, "", nil, args...)
}

// runGitInput 在隔离索引中生成快照，或通过标准输入传递二进制补丁。
func runGitInput(ctx context.Context, dir, index string, input []byte, args ...string) ([]byte, error) {
	return runGitWithEnv(ctx, dir, index, input, nil, args...)
}

var gitPathCache struct {
	sync.Mutex
	path, ext, exe string
	until          time.Time
}

// 同一批 Git 查询复用已解析的绝对路径，环境变化或文件消失时立即重新查找。
func gitExecutable() string {
	path, ext := os.Getenv("PATH"), os.Getenv("PATHEXT")
	c := &gitPathCache
	c.Lock()
	defer c.Unlock()
	if c.path == path && c.ext == ext && time.Now().Before(c.until) {
		if info, err := os.Stat(c.exe); err == nil && info.Mode().IsRegular() {
			return c.exe
		}
	}
	exe, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(exe) {
		return "git"
	}
	c.path, c.ext, c.exe, c.until = path, ext, exe, time.Now().Add(5*time.Second)
	return exe
}

// gitCommand 统一普通读取和流式补丁的环境与参数。
func gitCommand(ctx context.Context, dir, index string, env []string, args ...string) *exec.Cmd {
	flags := []string{"--no-pager", "--literal-pathspecs", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "color.ui=false", "-c", "core.quotePath=false"}
	cmd := exec.CommandContext(ctx, gitExecutable(), append(flags, args...)...)
	cmd.Dir = dir
	hideGit(cmd)
	envVars := os.Environ()
	cmd.Env = envVars[:0]
	for _, v := range envVars {
		if len(v) < 4 || !strings.EqualFold(v[:4], "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1")
	cmd.Env = append(cmd.Env, env...)
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	return cmd
}

func runGitWithEnv(ctx context.Context, dir, index string, input []byte, env []string, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, dir, index, env, args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("无法运行 Git，请检查安装及 PATH")
	}
	data, err := io.ReadAll(io.LimitReader(out, (6<<20)+1))
	if len(data) > 6<<20 || err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, fmt.Errorf("读取 Git 输出失败：%w", err)
		}
		return nil, fmt.Errorf("Git 输出超过 6 MiB 限制")
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var status *exec.ExitError
	if err != nil && !(slices.Contains(args, "--no-index") && errors.As(err, &status) && status.ExitCode() == 1) {
		if len(args) > 0 && args[0] == "merge-tree" && errors.As(err, &status) && status.ExitCode() == 1 {
			return data, fmt.Errorf("Git 预合并存在冲突：%w", err)
		}
		return nil, fmt.Errorf("Git 读取失败，请检查仓库、权限或文件状态")
	}
	return data, nil
}

// diffArgs 工作区相对索引，暂存区相对 HEAD，重命名展开为删除与新增。
func diffArgs(mode string) []string {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--relative"}
	if mode == "index" {
		args = append(args, "--cached")
	}
	return args
}

// startGitRead 并行执行独立的只读查询，返回等待结果的函数。
func startGitRead(ctx context.Context, dir string, args ...string) func() ([]byte, error) {
	done := make(chan struct{})
	var data []byte
	var err error
	go func() {
		defer close(done)
		data, err = runGit(ctx, dir, args...)
	}()
	return func() ([]byte, error) {
		<-done
		return data, err
	}
}

// gitFiles 并行读取文件清单和行数，使用 NUL 分隔保留特殊路径。
func gitFiles(ctx context.Context, dir, mode string, paths ...string) ([]reviewFile, error) {
	if len(paths) == 0 {
		paths = []string{"."}
	}
	args := diffArgs(mode)
	statsResult := startGitRead(ctx, dir, append(append(diffArgs(mode), "--numstat", "-z", "--"), paths...)...)
	defer statsResult()
	var others func() ([]byte, error)
	if mode == "work" {
		others = startGitRead(ctx, dir, append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, paths...)...)
		defer others()
	}
	raw, err := runGit(ctx, dir, append(append(args, "--name-status", "-z", "--"), paths...)...)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(string(raw), "\x00")
	files := []reviewFile{}
	for i := 0; i+1 < len(parts); i += 2 {
		if reviewable(parts[i+1]) {
			files = append(files, reviewFile{Path: parts[i+1], Kind: parts[i]})
		}
	}
	if mode == "work" {
		raw, err = others()
		if err != nil {
			return nil, err
		}
		for path := range strings.SplitSeq(string(raw), "\x00") {
			if reviewable(path) {
				files = append(files, reviewFile{Path: path, Kind: "?"})
			}
		}
	}
	if len(files) > 5000 {
		return nil, fmt.Errorf("变更超过 5000 项，请在更小的项目中查看")
	}
	stats, err := statsResult()
	if err != nil {
		return nil, err
	}
	index := map[string]*reviewFile{}
	for i := range files {
		index[files[i].Path] = &files[i]
	}
	for _, line := range bytes.Split(stats, []byte{0}) {
		fields := strings.SplitN(string(line), "\t", 3)
		if len(fields) != 3 {
			continue
		}
		f := index[fields[2]]
		if f == nil {
			continue
		}
		if fields[0] == "-" {
			f.Binary = true
			continue
		}
		f.Added, _ = strconv.Atoi(fields[0])
		f.Removed, _ = strconv.Atoi(fields[1])
		f.Counted = true
	}
	slices.SortFunc(files, func(a, b reviewFile) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

// pairDiff 使用隔离的临时目录比较内存快照，不创建 Git 对象或修改项目文件。
func pairDiff(ctx context.Context, a, b fileImage) (string, error) {
	dir, err := os.MkdirTemp("", "orvix-diff-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for _, folder := range []string{"before", "after"} {
		if err = os.Mkdir(filepath.Join(dir, folder), 0700); err != nil {
			return "", err
		}
	}
	for file, img := range map[string]fileImage{"before/file": a, "after/file": b} {
		if img.present {
			if err = os.WriteFile(filepath.Join(dir, file), img.data, 0600); err != nil {
				return "", err
			}
		}
	}
	raw, err := runGit(ctx, dir, "diff", "--no-index", "--no-textconv", "--no-ext-diff", "--no-color", "--no-renames", "--", "before", "after")
	if err != nil {
		if _, missing := exec.LookPath("git"); missing != nil {
			return plainDiff(a, b), nil
		}
		return "", err
	}
	if len(raw) == 0 {
		return "内容一致，仅权限或文件状态变化", nil
	}
	return string(raw), nil
}

// inspectReview 路径必须先在服务端清单中出现，前端不能指定任意文件读取。
func inspectReview(ctx context.Context, dir string, req reviewRequest, session int, round *roundChanges) (v reviewView) {
	return inspectWithCache(ctx, dir, req, session, round, nil)
}

// inspectWithCache 完整加载清单，仅为交互式 Git 预览保留首个差异。
func inspectWithCache(ctx context.Context, dir string, req reviewRequest, session int, round *roundChanges, cache *gitPreviewCache) (v reviewView) {
	if req.Mode == "work" || req.Mode == "index" {
		overview := startGitOverview(ctx, dir, req)
		defer func() { v.detail = req.Detail; v.Git = overview(v) }()
	}
	v = reviewView{Project: req.Project, Session: session, Mode: req.Mode, Files: []reviewFile{}}
	var err error
	if req.Mode == "round" {
		if round == nil {
			if req.RoundID != "" {
				v.Message = "检查点已失效，请重新选择。"
				return v
			}
			v.Message = "还没有可用的写入快照。完成一次项目可写任务后再查看。"
			return v
		}
		v.RoundID = round.id
		v.At = round.at
		v.Skipped = round.skipped
		if round.notice != "" {
			v.Message = round.notice
			return v
		}
		for _, path := range round.roundPaths() {
			p := round.files[path]
			kind := "M"
			if !p.before.present {
				kind = "A"
			} else if !p.after.present {
				kind = "D"
			}
			v.Files = append(v.Files, reviewFile{Path: path, Kind: kind, Undone: p.undone})
		}
	} else if req.Mode == "work" || req.Mode == "index" {
		v.Files, err = gitFiles(ctx, dir, req.Mode, req.paths...)
		if err == nil && len(req.paths) > 0 {
			v.Files = mergeGitFiles(req.base, v.Files, req.paths)
			if len(v.Files) > 5000 {
				v.Files = nil
				err = fmt.Errorf("变更超过 5000 项，请在更小的项目中查看")
			}
		}
		if err != nil {
			v.Message = err.Error()
			return v
		}
	} else {
		v.Message = "不支持的比较模式"
		return v
	}
	if req.base != nil && !slices.ContainsFunc(v.Files, func(f reviewFile) bool { return f.Path == req.Path }) {
		req.Path = ""
	}
	if cache != nil && len(v.Files) > 0 {
		if req.Path == "" {
			req.Path = v.Files[0].Path
		}
		return cache.read(ctx, req, v)
	}
	return readReviewFile(ctx, dir, req, round, v)
}

// readReviewFile 仅在已校验的变更清单中读取指定文件。
func readReviewFile(ctx context.Context, dir string, req reviewRequest, round *roundChanges, v reviewView) reviewView {
	var err error
	if len(v.Files) == 0 {
		return v
	}
	pos := 0
	if req.Path != "" {
		pos = slices.IndexFunc(v.Files, func(f reviewFile) bool { return f.Path == req.Path })
		if pos < 0 {
			v.Message = "文件已不在变更列表中，请刷新"
			return v
		}
	}
	f := &v.Files[pos]
	v.Path = f.Path
	if f.Binary {
		v.Message = "二进制文件，仅显示状态"
		return v
	}
	if req.Mode == "round" {
		pair, e := round.files[v.Path].loaded()
		if e != nil {
			v.Message = e.Error()
			return v
		}
		v.Patch, err = pairDiff(ctx, pair.before, pair.after)
		v.Before = previewText(pair.before)
		v.After = previewText(pair.after)
		if err == nil {
			root, e := round.checkCurrent(v.Path)
			if e != nil {
				v.Message = e.Error()
			} else {
				root.Close()
				v.Token = id()
			}
		}
	} else if f.Kind == "?" {
		var root *os.Root
		root, err = os.OpenRoot(dir)
		if err == nil {
			defer root.Close()
			var img fileImage
			img, err = readImage(root, v.Path)
			if err == nil && img.present {
				v.Patch, err = pairDiff(ctx, fileImage{}, img)
			}
		}
	} else {
		var raw []byte
		raw, err = runGit(ctx, dir, append(diffArgs(req.Mode), "--patch", "--", v.Path)...)
		v.Patch = string(raw)
	}
	if err != nil {
		v.Message = err.Error()
		v.Token = ""
		return v
	}
	if !utf8.ValidString(v.Patch) || strings.IndexByte(v.Patch, 0) >= 0 {
		v.Patch = ""
		v.Message = "非 UTF-8 文本，无法显示"
		v.Token = ""
		return v
	}
	if !f.Counted {
		inHunk := false
		for line := range strings.SplitSeq(v.Patch, "\n") {
			if strings.HasPrefix(line, "@@ ") {
				inHunk = true
			}
			if !inHunk {
				continue
			}
			if strings.HasPrefix(line, "+") {
				f.Added++
			}
			if strings.HasPrefix(line, "-") {
				f.Removed++
			}
		}
		f.Counted = true
	}
	if len(v.Patch) > 512<<10 || strings.Count(v.Patch, "\n") > 6000 {
		v.Message = "Diff 过长，仅显示前部，已禁止不完整预览的撤销"
		v.Token = ""
		v.Patch = trimReviewPatch(v.Patch)
	}
	return v
}

// trimReviewPatch 对已校验的超长差异按字节和行数截断，避免拆分再拼接全文。
func trimReviewPatch(patch string) string {
	end := min(len(patch), 512<<10)
	for end < len(patch) && !utf8.RuneStart(patch[end]) {
		end--
	}
	lines := 0
	for i := range end {
		if patch[i] == '\n' {
			lines++
			if lines == 6000 {
				end = i
				break
			}
		}
	}
	return strings.Clone(patch[:end])
}

// previewText 仅按需传输所选文件的有限正文；空文件与缺失文件分开表示。
func previewText(img fileImage) *string {
	if !img.present || len(img.data) > 512<<10 || bytes.Count(img.data, []byte{'\n'}) > 6000 {
		return nil
	}
	text := string(img.data)
	return &text
}

// plainDiff 未安装 Git 时提供整文件前后对照，不将其伪装成 Git 补丁。
func plainDiff(a, b fileImage) string {
	var out strings.Builder
	out.WriteString("未找到 Git，以下为完整文件前后对照\n@@ -1 +1 @@\n")
	for i, img := range []fileImage{a, b} {
		for line := range strings.SplitAfterSeq(string(img.data), "\n") {
			if line == "" {
				continue
			}
			out.WriteByte("-+"[i])
			out.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	return out.String()
}
