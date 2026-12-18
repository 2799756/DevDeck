package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// writeMavenFile 创建临时模块，不调用 Maven 或下载依赖。
func writeMavenFile(t *testing.T, dir, name, content string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

// TestMavenReactor 验证普通库、嵌套模块和父 POM 中的插件不会干扰启动模块选择。
func TestMavenReactor(t *testing.T) {
	d := t.TempDir()
	writeMavenFile(t, d, "pom.xml", `<project xmlns="http://maven.apache.org/POM/4.0.0"><packaging>pom</packaging><modules><module>lib</module><module>apps</module><module>apps/api</module><module>../outside</module><module>bad&amp;name</module></modules><build><plugins><plugin><artifactId>spring-boot-maven-plugin</artifactId></plugin></plugins></build></project>`)
	writeMavenFile(t, d, "lib/pom.xml", "<project/>")
	writeMavenFile(t, d, "lib/src/test/java/Test.java", "@SpringBootApplication")
	writeMavenFile(t, d, "apps/pom.xml", "<project><packaging>pom</packaging><modules><module>api</module><module>..</module></modules></project>")
	writeMavenFile(t, d, "apps/api/pom.xml", "<project/>")
	writeMavenFile(t, d, "apps/api/src/main/java/example/Server.java", "package example;\n@SpringBootApplication\nclass Server {}")
	a := &App{}
	p := a.Detect(d)
	want := "mvn -pl apps/api -am install -DskipTests && mvn -pl apps/api spring-boot:run"
	if len(p.Tasks) != 3 || p.Tasks[0].Command != want || !p.Tasks[0].Service || p.Tasks[1].Command != "mvn compile" || p.Tasks[2].Command != "mvn package" {
		t.Fatal(p.Tasks)
	}
	old := Task{ID: "old", Name: "启动后端", Service: true, Command: "mvn spring-boot:run"}
	manual := Task{ID: "mine", Name: "启动后端", Service: true, Command: "mvn -Pdev spring-boot:run"}
	p.Tasks = []Task{old, manual}
	p.toggleFavorite(old)
	p.upgradeMavenStart()
	p.upgradeMavenStart()
	if len(p.Tasks) != 2 || p.Tasks[0].Command != want || p.Tasks[0].ID != "old" || p.favorite(p.Tasks[0]) || !reflect.DeepEqual(p.Tasks[1], manual) {
		t.Fatal(p.Tasks)
	}
}

// TestMavenMultipleServices 验证包装器、多服务、纯聚合及单模块项目。
func TestMavenMultipleServices(t *testing.T) {
	d := t.TempDir()
	a := &App{}
	writeMavenFile(t, d, "mvnw.cmd", "")
	writeMavenFile(t, d, "pom.xml", "<project/>")
	if p := a.Detect(d); p.Tasks[0].Command != "mvnw.cmd spring-boot:run" {
		t.Fatal(p.Tasks)
	}
	writeMavenFile(t, d, "pom.xml", "<project><packaging>pom</packaging><modules><module>gateway</module><module>worker</module></modules></project>")
	if p := a.Detect(d); len(p.Tasks) != 2 || p.Tasks[0].Service {
		t.Fatal(p.Tasks)
	}
	writeMavenFile(t, d, "gateway/pom.xml", `<project><build><plugins><plugin><artifactId>spring-boot-maven-plugin</artifactId><executions><execution><goals><goal>repackage</goal></goals></execution></executions></plugin></plugins></build></project>`)
	writeMavenFile(t, d, "worker/pom.xml", "<project/>")
	writeMavenFile(t, d, "worker/src/main/kotlin/Start.kt", "@SpringBootApplication\nclass Start")
	p := a.Detect(d)
	if len(p.Tasks) != 4 || p.Tasks[0].Command != "mvnw.cmd -pl gateway -am install -DskipTests && mvnw.cmd -pl gateway spring-boot:run" || p.Tasks[1].Name != "启动后端 · worker" || p.favorite(p.Tasks[1]) || !p.favorite(p.Tasks[0]) {
		t.Fatal(p.Tasks)
	}
}
