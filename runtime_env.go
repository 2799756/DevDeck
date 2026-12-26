package main

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type runtimePrefs struct {
	Java    string `json:"java,omitempty"`
	Node    string `json:"node,omitempty"`
	Manager string `json:"manager,omitempty"`
}
type installation struct{ home, version string }
type runtimeCatalog struct {
	java, node             []installation
	systemJava, systemNode installation
}
type runtimePlan struct {
	java, node               installation
	javaSource, nodeSource   string
	javaSpec, nodeSpec       string
	javaProject, nodeProject bool
	hasPackageJSON           bool
	packageManager           string
}

var versionPart = regexp.MustCompile(`[0-9]+(?:\.[0-9]+){0,2}`)
var comparatorSpace = regexp.MustCompile(`([<>=~^]+)\s+([vV]?[0-9])`)
var versionRule = regexp.MustCompile(`^(>=|<=|>|<|=|\^|~)?[vV]?([0-9]+(?:\.[0-9]+){0,2})(?:\.[xX*])?$`)

// versionNumber 将版本号转换成可比较的三段数值。
func versionNumber(s string) int {
	parts := strings.Split(s, ".")
	n := 0
	for i := 0; i < 3; i++ {
		n *= 10000
		if i < len(parts) {
			v, _ := strconv.Atoi(parts[i])
			n += v
		}
	}
	return n
}

// matchesVersion 匹配常用 Node 版本范围、主版本号及精确版本。
func matchesVersion(version, spec string) bool {
	if version == "" {
		return false
	}
	v := versionNumber(version)
	for branch := range strings.SplitSeq(spec, "||") {
		fields := strings.Fields(comparatorSpace.ReplaceAllString(branch, "$1$2"))
		ok := len(fields) > 0
		for _, token := range fields {
			if token == "*" || token == "x" {
				continue
			}
			m := versionRule.FindStringSubmatch(token)
			if m == nil {
				ok = false
				break
			}
			n := versionNumber(m[2])
			unit := []int{100000000, 10000, 1}[strings.Count(m[2], ".")]
			switch m[1] {
			case ">=":
				ok = v >= n
			case ">":
				ok = v >= n+unit
			case "<":
				ok = v < n
			case "<=":
				ok = v < n+unit
			case "^":
				if n >= 100000000 {
					unit = 100000000
				} else if n >= 10000 {
					unit = max(unit, 10000)
				}
				ok = v >= n && v < n-n%unit+unit
			case "~":
				unit = max(unit, 10000)
				ok = v >= n && v < n-n%unit+unit
			default:
				ok = v >= n && v < n+unit
			}
			if !ok {
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// nodeFileVersion 仅读取文件版本资源，不执行项目中的程序。
func nodeFileVersion(file string) string {
	n, err := windows.GetFileVersionInfoSize(file, nil)
	if err != nil || n == 0 || n > 4<<20 {
		return ""
	}
	buf := make([]byte, n)
	ptr := unsafe.Pointer(&buf[0])
	if windows.GetFileVersionInfo(file, 0, n, ptr) != nil {
		return ""
	}
	var info *windows.VS_FIXEDFILEINFO
	var size uint32
	if windows.VerQueryValue(ptr, "\\", unsafe.Pointer(&info), &size) != nil || info == nil || uintptr(size) < unsafe.Sizeof(*info) {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d", info.FileVersionMS>>16, info.FileVersionMS&65535, info.FileVersionLS>>16)
}

// readInstallation 校验 JDK 或 Node 安装目录并读取版本。
func readInstallation(home string, java bool) installation {
	if !filepath.IsAbs(home) {
		return installation{}
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	if java {
		if firstProgram(filepath.Join(home, "bin", "java.exe")) == "" || firstProgram(filepath.Join(home, "bin", "javac.exe")) == "" {
			return installation{}
		}
		b, _ := os.ReadFile(filepath.Join(home, "release"))
		for line := range strings.SplitSeq(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "JAVA_VERSION="); ok {
				v = versionPart.FindString(v)
				return installation{home, strings.TrimPrefix(v, "1.")}
			}
		}
		return installation{home, ""}
	}
	file := firstProgram(filepath.Join(home, "node.exe"))
	if file == "" {
		return installation{}
	}
	return installation{home, nodeFileVersion(file)}
}

// installedRuntimes 优先收录当前环境，再查询常用版本管理器。
func installedRuntimes() runtimeCatalog {
	var c runtimeCatalog
	user, _ := os.UserHomeDir()
	add := func(dir string, java bool) {
		if !filepath.IsAbs(dir) {
			return
		}
		list := &c.node
		if java {
			list = &c.java
		}
		for _, v := range *list {
			if strings.EqualFold(v.home, filepath.Clean(dir)) {
				return
			}
		}
		v := readInstallation(dir, java)
		if v.home == "" {
			return
		}
		for _, old := range *list {
			if strings.EqualFold(old.home, v.home) {
				return
			}
		}
		*list = append(*list, v)
	}
	add(os.Getenv("JAVA_HOME"), true)
	add(filepath.Dir(filepath.Dir(lookupProgram("java.exe"))), true)
	add(filepath.Dir(lookupProgram("node.exe")), false)
	if len(c.java) > 0 {
		c.systemJava = c.java[0]
	}
	if len(c.node) > 0 {
		c.systemNode = c.node[0]
	}
	scan := func(base, pattern string, java bool) {
		if !filepath.IsAbs(base) {
			return
		}
		paths, _ := filepath.Glob(filepath.Join(base, pattern))
		for _, dir := range paths {
			add(dir, java)
		}
	}
	scan(user, ".jdks/*", true)
	for _, vendor := range []string{"Java", "Eclipse Adoptium", "Microsoft", "BellSoft"} {
		scan(os.Getenv("ProgramFiles"), vendor+"/*", true)
	}
	if home := os.Getenv("JAVA_HOME"); home != "" {
		scan(filepath.Dir(filepath.Clean(home)), "jdk*", true)
	}
	scan(os.Getenv("NVM_HOME"), "v*", false)
	scan(filepath.Join(os.Getenv("APPDATA"), "nvm"), "v*", false)
	scan(os.Getenv("FNM_DIR"), "node-versions/*/installation", false)
	scan(filepath.Join(os.Getenv("APPDATA"), "fnm"), "node-versions/*/installation", false)
	scan(os.Getenv("VOLTA_HOME"), "tools/image/node/*", false)
	scan(filepath.Join(os.Getenv("LOCALAPPDATA"), "Volta"), "tools/image/node/*", false)
	return c
}

// chooseRuntime 优先手动指定，自动模式先试系统版本，再查其他已安装版本。
func chooseRuntime(list []installation, system installation, manual, spec string, java bool) (installation, string) {
	if manual == "system" {
		return system, "系统"
	}
	if manual != "" {
		for _, v := range list {
			if strings.EqualFold(v.home, manual) {
				return v, "手动"
			}
		}
		return readInstallation(manual, java), "手动"
	}
	if spec != "" {
		for _, v := range list {
			if matchesVersion(v.version, spec) {
				return v, "项目"
			}
		}
		return installation{}, "未匹配"
	}
	return system, "系统"
}

// projectRuntime 解析项目约束，所有选择只在当前项目生效。
func projectRuntime(p Project, c runtimeCatalog) runtimePlan {
	var plan runtimePlan
	exists := func(name string) bool { _, err := os.Stat(filepath.Join(p.Dir, name)); return err == nil }
	plan.javaProject = p.Runtime.Java != "" || exists("pom.xml") || exists("build.gradle") || exists("build.gradle.kts") || exists(".java-version")
	plan.nodeProject = p.Runtime.Node != "" || exists("package.json") || exists(".nvmrc") || exists(".node-version")
	first := func(files ...string) string {
		for _, name := range files {
			b, _ := os.ReadFile(filepath.Join(p.Dir, name))
			if v := strings.TrimSpace(strings.TrimPrefix(string(b), "\uFEFF")); v != "" {
				return v
			}
		}
		return ""
	}
	if plan.javaProject {
		spec := first(".java-version")
		if spec == "" {
			var pom struct {
				Java    string `xml:"properties>java.version"`
				Release string `xml:"properties>maven.compiler.release"`
				Source  string `xml:"properties>maven.compiler.source"`
			}
			_ = xml.Unmarshal([]byte(first("pom.xml")), &pom)
			for _, v := range []string{pom.Java, pom.Release, pom.Source} {
				if versionPart.MatchString(v) && !strings.Contains(v, "$") {
					spec = versionPart.FindString(v)
					break
				}
			}
			if spec == "" {
				spec = gradleVersion(first("build.gradle", "build.gradle.kts"))
			}
		}
		plan.javaSpec = spec
		plan.java, plan.javaSource = chooseRuntime(c.java, c.systemJava, p.Runtime.Java, strings.TrimPrefix(spec, "1."), true)
	}
	if plan.nodeProject {
		var pkg struct {
			Volta, Engines struct{ Node string }
			PackageManager string
		}
		if rawPkg := first("package.json"); rawPkg != "" {
			plan.hasPackageJSON = true
			_ = json.Unmarshal([]byte(rawPkg), &pkg)
			plan.packageManager = pkg.PackageManager
		}
		// nvm 允许空行、整行注释与版本后的行尾注释。
		var versions []string
		for line := range strings.SplitSeq(first(".nvmrc"), "\n") {
			value, _, _ := strings.Cut(line, "#")
			if value = strings.TrimSpace(value); value != "" {
				versions = append(versions, value)
			}
		}
		spec := strings.Join(versions, " ")
		if spec == "" {
			spec = first(".node-version")
		}
		if spec == "" {
			spec = pkg.Volta.Node
		}
		if spec == "" {
			spec = pkg.Engines.Node
		}
		spec = strings.TrimSpace(spec)
		plan.nodeSpec = spec
		plan.node, plan.nodeSource = chooseRuntime(c.node, c.systemNode, p.Runtime.Node, spec, false)
	}
	return plan
}

type runtimeSummaryKey struct {
	dir     string
	runtime runtimePrefs
}

type runtimeSummaryEntry struct {
	summary string
	at      time.Time
}

var (
	runtimeCacheMu      sync.Mutex
	runtimeCacheAt      time.Time
	runtimeCached       runtimeCatalog
	runtimeSummaryMu    sync.Mutex
	runtimeSummaryCache = map[runtimeSummaryKey]runtimeSummaryEntry{}
)

// invalidateProjectRuntimeSummaryCache 清空项目运行时摘要短期缓存，在配置变更或刷新本机运行时后失效。
func invalidateProjectRuntimeSummaryCache() {
	runtimeSummaryMu.Lock()
	clear(runtimeSummaryCache)
	runtimeSummaryMu.Unlock()
}

// cachedRuntimes 短期缓存本机运行时扫描结果，避免快照轮询高频扫描磁盘。
func cachedRuntimes() runtimeCatalog {
	runtimeCacheMu.Lock()
	if !runtimeCacheAt.IsZero() && time.Since(runtimeCacheAt) < 30*time.Second {
		c := runtimeCached
		runtimeCacheMu.Unlock()
		return c
	}
	runtimeCacheMu.Unlock()
	c := installedRuntimes()
	runtimeCacheMu.Lock()
	runtimeCached = c
	runtimeCacheAt = time.Now()
	runtimeCacheMu.Unlock()
	return c
}

// projectRuntimeSummary 输出精简的 JDK / Node / 包管理器或语言运行时摘要，并按 (目录, 运行时配置) 做 30 秒短期缓存。
func projectRuntimeSummary(p Project) string {
	if !validDir(p.Dir) {
		return ""
	}
	key := runtimeSummaryKey{
		dir:     strings.ToLower(filepath.Clean(p.Dir)),
		runtime: p.Runtime,
	}
	runtimeSummaryMu.Lock()
	if cached, ok := runtimeSummaryCache[key]; ok && time.Since(cached.at) < 30*time.Second {
		runtimeSummaryMu.Unlock()
		return cached.summary
	}
	runtimeSummaryMu.Unlock()

	plan := projectRuntime(p, cachedRuntimes())
	var parts []string
	if plan.javaProject {
		if plan.java.version != "" {
			parts = append(parts, "JDK "+plan.java.version)
		} else if plan.javaSource == "未匹配" && plan.javaSpec != "" {
			parts = append(parts, "JDK "+plan.javaSpec+"(缺失)")
		} else if plan.java.home != "" {
			parts = append(parts, "JDK")
		}
	}
	if plan.nodeProject {
		if plan.node.version != "" {
			parts = append(parts, "Node "+plan.node.version)
		} else if plan.nodeSource == "未匹配" && plan.nodeSpec != "" {
			parts = append(parts, "Node "+plan.nodeSpec+"(缺失)")
		} else if plan.node.home != "" {
			parts = append(parts, "Node")
		}
		if mgr := detectNodeManagerFromPlan(p.Dir, p.Runtime.Manager, plan.packageManager, plan.hasPackageJSON); mgr != "" {
			parts = append(parts, mgr)
		}
	}
	if len(parts) == 0 {
		exists := func(name string) bool { _, err := os.Stat(filepath.Join(p.Dir, name)); return err == nil }
		if exists("go.mod") {
			parts = append(parts, "Go")
		}
		if exists("Cargo.toml") {
			parts = append(parts, "Rust")
		}
		if exists("pyproject.toml") || exists("manage.py") {
			parts = append(parts, "Python")
		}
		if csproj, _ := filepath.Glob(filepath.Join(p.Dir, "*.csproj")); len(csproj) > 0 {
			parts = append(parts, ".NET")
		}
	}
	summary := strings.Join(parts, " · ")
	runtimeSummaryMu.Lock()
	if len(runtimeSummaryCache) >= 256 {
		clear(runtimeSummaryCache)
	}
	runtimeSummaryCache[key] = runtimeSummaryEntry{summary: summary, at: time.Now()}
	runtimeSummaryMu.Unlock()
	return summary
}

// detectNodeManagerFromPlan 复用已解析的 packageManager 识别 Node 包管理器，避免重复读取 package.json。
func detectNodeManagerFromPlan(dir, manual, pkgManager string, hasPkg bool) string {
	if manual == "npm" || manual == "pnpm" || manual == "yarn" || manual == "bun" {
		return manual
	}
	if !hasPkg {
		return ""
	}
	if pkgManager != "" {
		pm, _, _ := strings.Cut(pkgManager, "@")
		if pm == "npm" || pm == "pnpm" || pm == "yarn" || pm == "bun" {
			return pm
		}
	}
	for _, item := range []struct{ file, name string }{
		{"pnpm-lock.yaml", "pnpm"},
		{"yarn.lock", "yarn"},
		{"bun.lock", "bun"},
		{"bun.lockb", "bun"},
	} {
		if _, err := os.Stat(filepath.Join(dir, item.file)); err == nil {
			return item.name
		}
	}
	return "npm"
}

// childEnvironment 生成子进程环境变量，支持任务级额外覆盖并按大小写无关去重。
func childEnvironment(p Project, extraEnv ...string) ([]string, runtimePlan, error) {
	plan := projectRuntime(p, cachedRuntimes())
	env, err := buildChildEnvironment(os.Environ(), p, plan, extraEnv...)
	return env, plan, err
}

// buildChildEnvironment 按优先级合并系统、默认、运行时、项目与任务变量，后写入覆盖前值。
func buildChildEnvironment(base []string, p Project, plan runtimePlan, extraEnv ...string) ([]string, error) {
	if plan.javaSource == "手动" && plan.java.home == "" {
		return nil, fmt.Errorf("所选 JDK 目录不可用，请检查运行环境")
	}
	if plan.nodeSource == "手动" && plan.node.home == "" {
		return nil, fmt.Errorf("所选 Node 目录不可用，请检查运行环境")
	}
	var path, javaHome string
	for _, line := range base {
		key, v, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(key, "PATH") {
			path = v
		}
	}
	// 与项目保存校验一致，兼容 CR、LF、CRLF 混用，避免后一项混入前一项的值。
	blocks := append([]string{p.Env}, extraEnv...)
	for i, raw := range blocks {
		blocks[i] = strings.ReplaceAll(raw, "\r", "\n")
		for line := range strings.SplitSeq(blocks[i], "\n") {
			key, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && strings.EqualFold(key, "JAVA_HOME") {
				javaHome = v
			}
		}
	}
	if javaHome == "" && plan.javaSource == "未匹配" {
		return nil, fmt.Errorf("未找到匹配的 JDK（%s），请安装或在项目设置中手动选择", plan.javaSpec)
	}
	if plan.nodeSource == "未匹配" {
		return nil, fmt.Errorf("未找到匹配的 Node（%s），请安装或在项目设置中手动选择", plan.nodeSpec)
	}

	var order []string
	values := make(map[string]string, len(base)+8)
	set := func(entry string) {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return
		}
		upper := strings.ToUpper(key)
		if _, exists := values[upper]; !exists {
			order = append(order, upper)
		}
		values[upper] = entry
	}
	for _, line := range base {
		set(line)
	}
	// 默认开启颜色输出与 Python 无缓冲日志，置于项目/任务自定义之前以便按需覆盖。
	set("FORCE_COLOR=1")
	set("PYTHONUNBUFFERED=1")

	var dirs []string
	if javaHome == "" && (plan.javaSource == "项目" || plan.javaSource == "手动") {
		javaHome = plan.java.home
	}
	if javaHome != "" {
		set("JAVA_HOME=" + javaHome)
		dirs = append(dirs, filepath.Join(javaHome, "bin"))
	}
	if plan.node.home != "" && (plan.nodeSource == "项目" || plan.nodeSource == "手动") {
		dirs = append(dirs, plan.node.home)
	}
	if len(dirs) > 0 {
		if path != "" {
			dirs = append(dirs, path)
		}
		set("PATH=" + strings.Join(dirs, ";"))
	}
	for _, raw := range blocks {
		for line := range strings.SplitSeq(raw, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				set(trimmed)
			}
		}
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, values[k])
	}
	return out, nil
}

var gradleJDK = regexp.MustCompile(`(?:JavaLanguageVersion\.of\(|sourceCompatibility\s*=\s*(?:JavaVersion\.VERSION_)?['"]?)(?:1[._])?([0-9]+)`)

// gradleVersion 读取常用 Gradle 工具链或源码版本声明。
func gradleVersion(text string) string {
	if m := gradleJDK.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}
