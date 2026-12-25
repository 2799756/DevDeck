package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// diskPatch 保持同一个文件句柄，预检、写入和失败恢复均从头读取。
type diskPatch struct {
	attributes bool
	attrSource string
	file       *os.File
	digest     [32]byte
	files      int
}

func (p diskPatch) close() {
	if p.file != nil {
		p.file.Close()
		os.Remove(p.file.Name())
	}
}

// parallelPatch 将完整的二进制补丁写到临时目录，逐块计算确认指纹。
func parallelPatch(ctx context.Context, dir, from, to string) (p diskPatch, err error) {
	if from == to {
		return p, nil
	}
	f, err := os.CreateTemp("", "devdeck-patch-*")
	if err != nil {
		return p, fmt.Errorf("创建补丁临时文件失败：%w", err)
	}
	p.file = f
	defer func() {
		if err != nil {
			p.close()
			p = diskPatch{}
		}
	}()
	cmd := gitCommand(ctx, dir, "", nil, "diff", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", from, to, "--")
	cmd.Stdout = f
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return p, ctx.Err()
		}
		return p, fmt.Errorf("生成 Git 补丁失败，请检查磁盘空间和仓库状态：%w", err)
	}
	if _, err = f.Seek(0, 0); err != nil {
		return p, err
	}
	hash := sha256.New()
	r := bufio.NewReaderSize(io.TeeReader(f, hash), 64<<10)
	// 超长文本行分段读取，只在行首统计文件头。
	start := true
	for {
		if ctx.Err() != nil {
			return p, ctx.Err()
		}
		line, e := r.ReadSlice('\n')
		if start && bytes.HasPrefix(line, []byte("diff --git ")) {
			p.files++
			if bytes.HasSuffix(line, []byte("/.gitattributes\n")) {
				p.attributes = true
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil && e != bufio.ErrBufferFull {
			return p, e
		}
		start = e == nil
	}
	copy(p.digest[:], hash.Sum(nil))
	return p, nil
}

func (p diskPatch) apply(ctx context.Context, dir string, args ...string) error {
	if _, err := p.file.Seek(0, 0); err != nil {
		return err
	}
	cmd := gitCommand(ctx, dir, "", nil, append([]string{"apply"}, args...)...)

	if p.attrSource != "" {
		cmd.Env = append(cmd.Env, "GIT_ATTR_SOURCE="+p.attrSource)
	}
	cmd.Stdin = p.file
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// applyPatch 先预检完整补丁，禁止部分应用。
func applyPatch(ctx context.Context, dir string, p diskPatch) error {
	if p.file == nil {
		return nil
	}
	info, err := p.file.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	if err = p.apply(ctx, dir, "--check", "--whitespace=nowarn", "-"); err != nil {
		return fmt.Errorf("补丁预检失败，未写入工作目录：%w", err)
	}
	if err = p.apply(ctx, dir, "--whitespace=nowarn", "-"); err != nil {
		return fmt.Errorf("写入补丁失败，请核对目录状态：%w", err)
	}
	return nil
}

// boundedTreePreview 只截断界面文本，确认指纹始终来自完整补丁。
func boundedTreePreview(ctx context.Context, dir, from, to string) ([]byte, error) {
	cmd := gitCommand(ctx, dir, "", nil, "diff", "--no-ext-diff", "--no-textconv", "--stat", "--patch", from, to, "--")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(out, limit+1))
	if err != nil || len(data) > limit {
		out.Close()
		cmd.Wait()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		return append(data[:limit], []byte("\n\n… 预览仅显示前 1 MiB，应用时包含全部改动。")...), nil
	}
	return data, cmd.Wait()
}
