package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode/utf8"
)

// gitConflict 仅读写索引中未合并的文本，保存时校验索引各阶段和工作区版本。
func gitConflict(ctx context.Context, dir, path, stamp string, result *string) (object, error) {
	if !reviewable(path) {
		return nil, fmt.Errorf("文件路径无效")
	}
	root, err := openProjectRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	stages, err := runGit(ctx, dir, "ls-files", "-u", "-z", "--", path)
	if err != nil {
		return nil, err
	}
	if len(stages) == 0 {
		return nil, fmt.Errorf("文件已无冲突，请刷新")
	}
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(stages), "\x00"), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || name != path || !strings.HasPrefix(meta, "100") {
			return nil, fmt.Errorf("仅支持单个普通文件")
		}
	}
	img, err := readImage(root, path)
	if err != nil {
		return nil, err
	}
	if !img.present || !utf8.Valid(img.data) || bytes.IndexByte(img.data, 0) >= 0 {
		return nil, fmt.Errorf("请在外部工具中处理删除、二进制或非 UTF-8 冲突")
	}
	version := fmt.Sprintf("%x", sha256.Sum256(append(stages, img.data...)))
	if result == nil {
		return object{"text": string(img.data), "stamp": version}, nil
	}
	if stamp != version {
		return nil, fmt.Errorf("文件或索引已变化，请重新打开冲突")
	}
	if len(*result) > maxReviewFile || strings.ContainsRune(*result, 0) {
		return nil, fmt.Errorf("结果过大或包含二进制内容")
	}
	for line := range strings.SplitSeq(*result, "\n") {
		if strings.HasPrefix(line, "<<<<<<< ") || strings.HasPrefix(line, ">>>>>>> ") || strings.TrimSuffix(line, "\r") == "=======" {
			return nil, fmt.Errorf("仍有冲突标记，请检查结果")
		}
	}
	next := img
	next.data = []byte(*result)
	if err = replaceCheckedImage(root, path, img, next, nil); err != nil {
		return nil, err
	}
	if _, err = runGit(ctx, dir, "add", "--", path); err != nil {
		return nil, fmt.Errorf("合并结果已保存，暂存失败：%w", err)
	}
	return object{"ok": true}, nil
}
