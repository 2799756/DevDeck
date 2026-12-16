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
			if v := strings.TrimSpace(string(b)); v != "" {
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
		var pkg struct{ Volta, Engines struct{ Node string } }
		_ = json.Unmarshal([]byte(first("package.json")), &pkg)
		spec := first(".nvmrc", ".node-version")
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

// childEnvironment 在子进程中设置工具路径，显式配置的环境变量最终生效。
func childEnvironment(base []string, p Project, plan runtimePlan) ([]string, error) {
	var dirs []string
	env := append([]string(nil), base...)
	if plan.javaSource == "手动" && plan.java.home == "" {
		return nil, fmt.Errorf("所选 JDK 目录不可用，请检查运行环境")
	}
	if plan.nodeSource == "手动" && plan.node.home == "" {
		return nil, fmt.Errorf("所选 Node 目录不可用，请检查运行环境")
	}
	var path, javaHome string
	for _, line := range base {
		key, v, _ := strings.Cut(line, "=")
		if strings.EqualFold(key, "PATH") {
			path = v
		}
	}
	for line := range strings.SplitSeq(p.Env, "\n") {
		key, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		if strings.EqualFold(key, "JAVA_HOME") {
			javaHome = v
		}
	}
	if javaHome == "" && plan.javaSource == "未匹配" {
		return nil, fmt.Errorf("未找到匹配的 JDK（%s），请安装或在项目设置中手动选择", plan.javaSpec)
	}
	if plan.nodeSource == "未匹配" {
		return nil, fmt.Errorf("未找到匹配的 Node（%s），请安装或在项目设置中手动选择", plan.nodeSpec)
	}
	if javaHome == "" && (plan.javaSource == "项目" || plan.javaSource == "手动") {
		javaHome = plan.java.home
	}
	if javaHome != "" {
		env = append(env, "JAVA_HOME="+javaHome)
		dirs = append(dirs, filepath.Join(javaHome, "bin"))
	}
	if plan.node.home != "" && (plan.nodeSource == "项目" || plan.nodeSource == "手动") {
		dirs = append(dirs, plan.node.home)
	}
	if len(dirs) > 0 {
		if path != "" {
			dirs = append(dirs, path)
		}
		env = append(env, "PATH="+strings.Join(dirs, ";"))
	}
	for v := range strings.SplitSeq(p.Env, "\n") {
		if v = strings.TrimSpace(v); v != "" {
			env = append(env, v)
		}
	}
	return env, nil
}

var gradleJDK = regexp.MustCompile(`(?:JavaLanguageVersion\.of\(|sourceCompatibility\s*=\s*(?:JavaVersion\.VERSION_)?['"]?)(?:1[._])?([0-9]+)`)

// gradleVersion 读取常用 Gradle 工具链或源码版本声明。
func gradleVersion(text string) string {
	if m := gradleJDK.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}
