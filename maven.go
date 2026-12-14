package main

import (
	"bytes"
	"encoding/xml"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

type mavenPOM struct {
	Packaging string   `xml:"packaging"`
	Modules   []string `xml:"modules>module"`
	Plugins   []struct {
		Artifact  string   `xml:"artifactId"`
		MainClass string   `xml:"configuration>mainClass"`
		Goals     []string `xml:"executions>execution>goals>goal"`
	} `xml:"build>plugins>plugin"`
}

// 模块路径会传入 cmd 和 Maven 选择器，仅接受普通相对路径。
var modulePath = regexp.MustCompile(`^[\p{L}0-9_][\p{L}0-9_./-]*$`)
var bootEntry = regexp.MustCompile(`(?m)^\s*@(?:org\.springframework\.boot\.autoconfigure\.)?SpringBootApplication\b`)

// readPOM 只读取当前项目目录下的模块描述。
func readPOM(root fs.FS, dir string) (mavenPOM, bool) {
	var pom mavenPOM
	b, err := fs.ReadFile(root, path.Join(dir, "pom.xml"))
	if err != nil || xml.Unmarshal(b, &pom) != nil {
		return pom, false
	}
	pom.Packaging = strings.TrimSpace(pom.Packaging)
	return pom, true
}

// bootModule 识别显式入口和可执行打包配置，普通库模块不因继承插件而启动。
func bootModule(root fs.FS, dir string, pom mavenPOM) bool {
	for _, plugin := range pom.Plugins {
		if strings.TrimSpace(plugin.Artifact) != "spring-boot-maven-plugin" {
			continue
		}
		if strings.TrimSpace(plugin.MainClass) != "" || slices.Contains(plugin.Goals, "repackage") {
			return true
		}
	}
	for _, lang := range []string{"java", "kotlin"} {
		found := false
		_ = fs.WalkDir(root, path.Join(dir, "src/main", lang), func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() || (path.Ext(name) != ".java" && path.Ext(name) != ".kt") {
				return nil
			}
			b, err := fs.ReadFile(root, name)
			if err == nil && bytes.Contains(b, []byte("SpringBootApplication")) && bootEntry.Match(b) {
				found = true
				return fs.SkipAll
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

// bootModules 按 POM 声明顺序递归查找启动模块，跳过聚合层和重复引用。
func bootModules(root fs.FS, pom mavenPOM) []string {
	seen := map[string]bool{".": true}
	var result []string
	var visit func(string, mavenPOM)
	visit = func(parent string, p mavenPOM) {
		for _, raw := range p.Modules {
			rel := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
			if rel == "" || path.IsAbs(rel) {
				continue
			}
			dir := path.Join(parent, rel)
			if len(dir) > 1024 {
				continue
			}
			key := strings.ToLower(dir)
			if !modulePath.MatchString(dir) || !fs.ValidPath(dir) || seen[key] {
				continue
			}
			info, err := fs.Stat(root, dir)
			if err != nil || !info.IsDir() {
				continue
			}
			seen[key] = true
			child, ok := readPOM(root, dir)
			if !ok {
				continue
			}
			if child.Packaging != "pom" && bootModule(root, dir, child) {
				result = append(result, dir)
			}
			visit(dir, child)
		}
	}
	visit(".", pom)
	return result
}

// mavenStarts 保留单模块启动方式，多模块先安装依赖，再仅运行选中的子模块。
func mavenStarts(dir, mvn string) []Task {
	single := []Task{{ID: id(), Name: "启动后端", Command: mvn + " spring-boot:run", Service: true}}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return single
	}
	defer root.Close()
	pom, ok := readPOM(root.FS(), ".")
	if !ok || (len(pom.Modules) == 0 && pom.Packaging != "pom") {
		return single
	}
	modules := bootModules(root.FS(), pom)
	var starts []Task
	for _, module := range modules {
		name := "启动后端"
		if len(modules) > 1 {
			name += " · " + module
		}
		prefix := mvn + " -pl " + module
		starts = append(starts, Task{ID: id(), Name: name, Command: prefix + " -am install -DskipTests && " + prefix + " spring-boot:run", Service: true})
	}
	return starts
}

// upgradeMavenStart 仅替换旧版生成的根启动命令，沿用任务编号及收藏。
func (p *Project) upgradeMavenStart() {
	for i, t := range p.Tasks {
		if t.Name != "启动后端" || !t.Service || (t.Command != "mvn spring-boot:run" && t.Command != "mvnw.cmd spring-boot:run") {
			continue
		}
		starts := mavenStarts(p.Dir, strings.TrimSuffix(t.Command, " spring-boot:run"))
		if len(starts) == 0 || starts[0].Command == t.Command {
			return
		}
		starts[0].ID = t.ID
		updated := slices.Clone(p.Tasks[:i])
		for j, task := range starts {
			duplicate := false
			for _, q := range p.Tasks {
				if q.Command == task.Command {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			if j > 0 {
				p.toggleFavorite(task)
			}
			updated = append(updated, task)
		}
		p.Tasks = append(updated, p.Tasks[i+1:]...)
		return
	}
}
