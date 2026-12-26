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
	base := []string{"Path=old", "JAVA_HOME=old", "PORT=3000"}
	p.Env = "port=4000\nCUSTOM_A=from-project"
	env, err := buildChildEnvironment(base, p, plan, "PORT=5000\nFORCE_COLOR=0")
	if err != nil || !slices.Contains(env, "JAVA_HOME="+j17.home) || !slices.Contains(env, "PATH="+filepath.Join(j17.home, "bin")+";old") || base[0] != "Path=old" {
		t.Fatal(err, env)
	}
	// 验证 Windows 环境变量按大小写无关去重，且后写入（任务 > 项目 > 默认 > 系统）胜出。
	if slices.Contains(env, "Path=old") || slices.Contains(env, "JAVA_HOME=old") || slices.Contains(env, "PORT=3000") || slices.Contains(env, "port=4000") {
		t.Fatalf("存在未去重的旧环境变量：%v", env)
	}
	if !slices.Contains(env, "PORT=5000") || !slices.Contains(env, "CUSTOM_A=from-project") || !slices.Contains(env, "FORCE_COLOR=0") || !slices.Contains(env, "PYTHONUNBUFFERED=1") {
		t.Fatalf("变量优先级或默认值错误：%v", env)
	}
	p.Env = ""
	c.java = c.java[:1]
	if _, err = buildChildEnvironment(base, p, projectRuntime(p, c)); err == nil || !strings.Contains(err.Error(), "17") {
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
	env, err := buildChildEnvironment([]string{"PATH=old"}, p, projectRuntime(p, c))
	if err != nil || !slices.Contains(env, "PATH="+node16.home+";old") || slices.Contains(env, "PATH=old") || os.Getenv("PATH") != before {
		t.Fatal(err, env)
	}
	if !slices.Contains(env, "FORCE_COLOR=1") || !slices.Contains(env, "PYTHONUNBUFFERED=1") {
		t.Fatalf("缺少默认终端变量：%v", env)
	}
	writeMavenFile(t, dir, ".nvmrc", "18")
	if _, err := buildChildEnvironment(nil, p, projectRuntime(p, c)); err == nil {
		t.Fatal("缺少 Node 18 应提示")
	}
	// 验证 1 参/2 参 childEnvironment 签名兼容与任务变量覆盖。
	goDir := t.TempDir()
	writeMavenFile(t, goDir, "go.mod", "module demo\n")
	goProj := Project{Dir: goDir, Env: "APP_MODE=dev"}
	got1, _, err := childEnvironment(goProj)
	if err != nil || !slices.Contains(got1, "APP_MODE=dev") || !slices.Contains(got1, "FORCE_COLOR=1") {
		t.Fatalf("单参 childEnvironment 异常：%v %v", err, got1)
	}
	got2, _, err := childEnvironment(goProj, "app_mode=prod")
	if err != nil || !slices.Contains(got2, "app_mode=prod") || slices.Contains(got2, "APP_MODE=dev") {
		t.Fatalf("任务覆盖 childEnvironment 异常：%v %v", err, got2)
	}
	if summary := projectRuntimeSummary(goProj); summary != "Go" {
		t.Fatalf("运行时摘要错误：%q", summary)
	}
}

func TestChildEnvironmentLineEndings(t *testing.T) {
	p := Project{Env: "PORT=3000\rJAVA_HOME=D:\\jdk17\rAPP=demo"}
	if err := validateEnvText(p.Env); err != nil {
		t.Fatal(err)
	}
	env, err := buildChildEnvironment([]string{"Path=old"}, p, runtimePlan{javaSource: "未匹配"}, "Port=4000\rMODE=dev\r\nFLAG=1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Port=4000", "MODE=dev", "FLAG=1", "APP=demo", "JAVA_HOME=D:\\jdk17", "PATH=D:\\jdk17\\bin;old"} {
		if !slices.Contains(env, want) {
			t.Errorf("缺少 %q", want)
		}
	}
}

func TestRuntimeVersionFileFormat(t *testing.T) {
	dir := t.TempDir()
	writeMavenFile(t, dir, "package.json", "\ufeff"+`{"engines":{"node":"20.x"},"packageManager":"pnpm@9"}`)
	node := installation{filepath.Join(dir, "node20"), "20.19.0"}
	c := runtimeCatalog{node: []installation{node}}
	if plan := projectRuntime(Project{Dir: dir}, c); plan.node != node || plan.packageManager != "pnpm@9" {
		t.Fatal("未识别带 UTF-8 BOM 的 package.json", plan)
	}
	writeMavenFile(t, dir, ".nvmrc", "\ufeff# 项目版本\r\nv20 # LTS\r\n")
	if plan := projectRuntime(Project{Dir: dir}, c); plan.node != node || plan.nodeSpec != "v20" {
		t.Fatal("未识别带注释的 .nvmrc", plan)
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

// TestProjectRuntimeSummaryCacheAndInvalidation 验证运行时摘要 30 秒缓存命中与显式失效刷新。
func TestProjectRuntimeSummaryCacheAndInvalidation(t *testing.T) {
	invalidateProjectRuntimeSummaryCache()
	dir := t.TempDir()
	writeMavenFile(t, dir, "go.mod", "module cached\n")
	p := Project{Dir: dir}
	if got := projectRuntimeSummary(p); got != "Go" {
		t.Fatalf("首次摘要异常：%q", got)
	}
	if err := os.Remove(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatal(err)
	}
	writeMavenFile(t, dir, "Cargo.toml", "[package]\nname=\"cached\"\n")
	if got := projectRuntimeSummary(p); got != "Go" {
		t.Fatalf("短期缓存未生效：%q", got)
	}
	invalidateProjectRuntimeSummaryCache()
	if got := projectRuntimeSummary(p); got != "Rust" {
		t.Fatalf("缓存失效后未重新识别：%q", got)
	}
}
