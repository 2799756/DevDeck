package main

import (
	"crypto/sha256"
	"path/filepath"
	"regexp"
	"strings"
)

// testVerification 记录本轮实际执行的测试，与模型是否成功回复分开保存。
type testVerification struct {
	Status   string
	Command  string `json:",omitempty"`
	ExitCode *int   `json:",omitempty"`
	Hint     string `json:",omitempty"`
}

// testsFailed 判断本轮是否仍有未通过的测试。
func (s *chatSession) testsFailed() bool {
	return s.Verification != nil && s.Verification.Status == "failed"
}

// codexTests 只在本轮暂存未解决的失败，命令和目录的原文不进入历史。
type codexTests struct {
	failures map[[32]byte]failedTest
	overflow *testVerification
}

type failedTest struct {
	result *testVerification
	scope  [32]byte
	names  []string
}

var testSelector = regexp.MustCompile(`^([^\s'"]+ (?:test|--test)(?: -v)?) (-run|--test-name-pattern)[ =](?:"([\pL\pN_ |]+)"|'([\pL\pN_ |]+)'|([\pL\pN_]+))((?: [^\s'"]+)*)$`)

// 只推断纯文本名称和简单分支的包含关系，复杂正则仍要求原命令复测。
func testScope(root, name, cmd string) ([32]byte, []string) {
	var names []string
	if name == "go" || name == "node" {
		m := testSelector.FindStringSubmatch(cmd)
		if m != nil && (name == "go" && m[2] == "-run" || name == "node" && m[2] == "--test-name-pattern") &&
			!strings.Contains(m[6], " -") {
			names = strings.Split(m[3]+m[4]+m[5], "|")
			cmd = m[1] + m[6]
		}
	}
	return sha256.Sum256([]byte(root + "\x00" + cmd)), names
}

// Go 和 Node 的未锚定筛选按子串匹配，复测必须覆盖原筛选的每个分支。
func (f failedTest) coveredBy(scope [32]byte, names []string) bool {
	if f.scope != scope || len(f.names) == 0 {
		return false
	}
	for _, old := range f.names {
		covered := len(names) == 0
		for _, name := range names {
			if strings.Contains(old, name) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

// verify 使用同一调用的命令和目录更新结果，严格区分显示用的摘要与直接测试。
func (tests *codexTests) verify(event *agentEvent, dir, cwd, command, status, output string, exitCode *int) {
	event.verification = tests.record(dir, cwd, command, status, output, exitCode)
	event.testPassed = event.verification != nil && event.verification.Status == "passed" && isTestCommand(command) && cwd != "" && writeRoot(cwd) == writeRoot(dir)
}

// sandboxProblem 识别沙箱初始化和子进程创建受阻的常见提示。
func sandboxProblem(raw string) bool {
	s := strings.ToLower(raw)
	return strings.Contains(s, "spawn eperm") || strings.Contains(s, "windows sandbox") ||
		strings.Contains(s, "windows 沙箱") || strings.Contains(s, "sandbox setup") ||
		strings.Contains(s, "createprocessasuser") || strings.Contains(s, "blocked by policy")
}

var (
	checkPrefix = regexp.MustCompile(`(?i)^git\s+diff\s+--check\s*;\s*`)
	tailFilter  = regexp.MustCompile(`(?i)\s*(?:2>&1\s*)?\|\s*Select-Object\s+-Last\s+[1-9][0-9]*$`)
	plainTest   = regexp.MustCompile(`^(?:[^'"\x60$;&|<>(){}#\r\n]+|'[^'\r\n]*'|"[^"$\x60\r\n]*")+$`)
	nodeSummary = regexp.MustCompile(`(?m)^[#ℹ] pass (\d+)\r?\n[#ℹ] fail (\d+)\r?\n[#ℹ] cancelled (\d+)\r?$`)
)

// verificationCommand 只拆除已知检查前缀和末尾过滤器，保留引号内的测试正则。
func verificationCommand(command string) (string, bool) {
	if cmd := directCommand(command); cmd != "" {
		return cmd, false
	}
	body := checkPrefix.ReplaceAllString(commandBody(command), "")
	cmd := tailFilter.ReplaceAllString(body, "")
	if !plainTest.MatchString(cmd) {
		return "", false
	}
	return cmd, cmd != body
}

// record 根据退出码或测试摘要更新结果，只清除同目录内被复测覆盖的失败。
func (tests *codexTests) record(dir, cwd, command, status, output string, exitCode *int) *testVerification {
	cmd, filtered := verificationCommand(command)
	program, args, ok := strings.Cut(cmd, " ")
	if !ok {
		return nil
	}
	// 显示结果时也识别仓库内的 go.exe 等本地工具，不扩大自动合并的认可范围。
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(program)), ".exe")
	if !testCommand.MatchString(name + " " + args) {
		return nil
	}
	root := ""
	if cwd != "" {
		root = writeRoot(cwd)
		if !strings.HasPrefix(root, writeRoot(dir)) {
			return nil
		}
	}
	result := &testVerification{Status: "unverified", Command: activityText(cmd, 512), ExitCode: exitCode}
	// 管道退出码可能只代表过滤器，不作为测试进程的退出码展示。
	summaryFailed, uncertain := false, false
	if filtered {
		if name != "node" {
			return nil
		}
		result.ExitCode = nil
		summary := nodeSummary.FindStringSubmatch(output)
		if summary != nil {
			summaryFailed = summary[2] != "0" || summary[3] != "0"
		}
		uncertain = !summaryFailed && (summary == nil || summary[1] == "0" || status == "failed" || exitCode != nil && *exitCode != 0)
		if !uncertain {
			result.Hint = "通过 " + summary[1] + " 项，失败 " + summary[2] + " 项，取消 " + summary[3] + " 项。"
		}
	}
	key := sha256.Sum256([]byte(root + "\x00" + cmd))
	switch {
	case status == "declined" || status == "cancelled":
		result.Hint = "测试未执行或已取消。"
	case uncertain:
		result.Hint = "无法从管道结果确认测试通过，请直接运行测试。"
	case summaryFailed || status == "failed" || exitCode != nil && *exitCode != 0:
		result.Status = "failed"
		if sandboxProblem(output) {
			result.Hint = "测试进程可能受到 Windows 沙箱限制。请检查实例的沙箱配置，或切换到审核模式后仅重试测试。"
		}
		if tests.failures == nil {
			tests.failures = make(map[[32]byte]failedTest)
		}
		if _, exists := tests.failures[key]; len(tests.failures) < 64 || exists {
			scope, names := testScope(root, name, cmd)
			tests.failures[key] = failedTest{result, scope, names}
		} else {
			tests.overflow = result
		}
		return result
	case root != "" && exitCode != nil && *exitCode == 0 && (status == "completed" || status == ""):
		result.Status = "passed"
		delete(tests.failures, key)
		if len(tests.failures) > 0 {
			scope, names := testScope(root, name, cmd)
			for k, failed := range tests.failures {
				if failed.coveredBy(scope, names) {
					delete(tests.failures, k)
				}
			}
		}
	}
	for _, failed := range tests.failures {
		return failed.result
	}
	if tests.overflow != nil {
		return tests.overflow
	}
	return result
}
