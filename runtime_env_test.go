package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestJavaRuntimePriority 验证指定 17 时不会自动替换成系统的 20。
func TestJavaRuntimePriority(t *testing.T) {
	dir := t.TempDir()
	writeMavenFile(t, dir, "pom.xml", "<project><properties><java.version>17</java.version></properties></project>")
	p := Project{Dir: dir}
	sys := installation{filepath.Join(dir, "jdk20"), "20.0.2"}
	j17 := installation{filepath.Join(dir, "jdk17"), "17.0.14"}
	c := runtimeCatalog{java: []installation{sys, j17}, systemJava: sys}
	plan := projectRuntime(p, c)
	if plan.java != j17 || plan.javaSource != "项目" {
		t.Fatal(plan)
	}
	base := []string{"Path=old", "JAVA_HOME=old"}
	env, err := childEnvironment(base, p, plan)
	if err != nil || !slices.Contains(env, "JAVA_HOME="+j17.home) || !slices.Contains(env, "PATH="+filepath.Join(j17.home, "bin")+";old") || base[0] != "Path=old" {
		t.Fatal(err)
	}
	c.java = c.java[:1]
	if _, err = childEnvironment(base, p, projectRuntime(p, c)); err == nil || !strings.Contains(err.Error(), "17") {
		t.Fatal("缺少指定版本应阻止启动")
	}
	p.Runtime.Java = "system"
	if got := projectRuntime(p, c); got.java != sys || got.javaSource != "系统" {
		t.Fatal(got)
	}
	writeMavenFile(t, dir, "jdk20/bin/java.exe", "")
	writeMavenFile(t, dir, "jdk20/bin/javac.exe", "")
	writeMavenFile(t, dir, "jdk20/release", "JAVA_VERSION=\"20.0.2\"")
	p.Runtime.Java = sys.home
	if got := projectRuntime(p, c); got.java.version != "20.0.2" || got.javaSource != "手动" {
		t.Fatal(got)
	}
	p.Runtime.Java = ""
	writeMavenFile(t, dir, "pom.xml", "<project/>")
	if got := projectRuntime(p, c); got.java != sys || got.javaSource != "系统" {
		t.Fatal(got)
	}
}

// TestNodeRuntimePriority 验证版本文件覆盖范围、项目环境隔离及包管理器覆盖。
func TestNodeRuntimePriority(t *testing.T) {
	dir := t.TempDir()
	writeMavenFile(t, dir, "package.json", `{"engines":{"node":"^18.0.0 || >=20.10.0"},"scripts":{"dev":"vite"},"packageManager":"pnpm@9.0.0"}`)
	node16 := installation{filepath.Join(dir, "node16"), "16.20.0"}
	node22 := installation{filepath.Join(dir, "node22"), "22.11.0"}
	c := runtimeCatalog{node: []installation{node22, node16}, systemNode: node22}
	p := detectProject(dir, "npm")
	if p.Tasks[0].Command != "npm run dev" || projectRuntime(p, c).node != node22 {
		t.Fatal(p.Tasks)
	}
	writeMavenFile(t, dir, ".nvmrc", "v16\n")
	before := os.Getenv("PATH")
	env, err := childEnvironment([]string{"PATH=old"}, p, projectRuntime(p, c))
	if err != nil || !slices.Contains(env, "PATH="+node16.home+";old") || os.Getenv("PATH") != before {
		t.Fatal(err)
	}
	writeMavenFile(t, dir, ".nvmrc", "18")
	if _, err := childEnvironment(nil, p, projectRuntime(p, c)); err == nil {
		t.Fatal("缺少 Node 18 应提示")
	}
}

// TestVersionRanges 检查常用范围边界及 Java 主版本匹配。
func TestVersionRanges(t *testing.T) {
	for _, v := range []struct {
		version, spec string
		ok            bool
	}{
		{"20.0.2", "17", false}, {"17.0.14", "17", true}, {"16.20.0", "16.x", true}, {"20.1.0", "^18.0.0", false}, {"22.11.0", ">= 20 < 23", true}, {"20.9.0", ">=20.10.0", false}, {"22.11.0", "~22.10.0", false},
	} {
		if matchesVersion(v.version, v.spec) != v.ok {
			t.Fatal(v)
		}
	}
}
