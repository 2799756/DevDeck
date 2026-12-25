package main

import "strings"

type diagnosticTail []byte

// Write 只保留标准错误最后 16 KiB，持续排空管道以免阻塞 CLI。
func (t *diagnosticTail) Write(data []byte) (int, error) {
	const limit = 16 << 10
	size := len(data)
	if size >= limit {
		*t = append((*t)[:0], data[size-limit:]...)
		return size, nil
	}
	if drop := len(*t) + size - limit; drop > 0 {
		*t = (*t)[:copy(*t, (*t)[drop:])]
	}
	*t = append(*t, data...)
	return size, nil
}

// summary 只返回已知错误分类，不把可能包含令牌、用户输入的原文写入历史。
func (t diagnosticTail) summary() string {
	text := strings.ToLower(string(t))
	for _, group := range [][]string{
		{"CLI 参数不兼容，请检查版本", "unexpected argument", "unknown option", "unrecognized option"},
		{"请检查 CLI 登录状态", "unauthorized", "not logged", "401", "authentication", "invalid api key"},
		{"模型不可用，请切换模型", "model not found", "unsupported model", "model_not_found"},
		{"请求受限，请检查额度或稍后重试", "429", "rate limit", "quota"},
		{"配置文件无法读取或解析", "config.toml", "invalid config", "failed to load config"},
		{"请检查项目访问权限", "permission denied", "access is denied", "forbidden", "403"},
		{"请检查网络连接", "timed out", "timeout", "connection refused", "network", "dns"},
	} {
		for _, key := range group[1:] {
			if strings.Contains(text, key) {
				return " · " + group[0]
			}
		}
	}
	if len(t) > 0 {
		return " · CLI 返回未识别的诊断信息，原文已隐藏"
	}
	return ""
}
