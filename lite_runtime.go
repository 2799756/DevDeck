package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

var editCatalog runtimeCatalog
var editPlan runtimePlan

// refreshRuntimePlan 在打开设置或修改目录后计算标签，避免绘制时访问磁盘。
func refreshRuntimePlan() {
	editPlan = projectRuntime(draft, editCatalog)
}

// runtimeCaption 展示有效版本，未匹配时直接标明缺少的版本。
func runtimeCaption(kind string, v installation, source, spec string) string {
	if source == "未匹配" {
		return "缺少 " + kind + " " + spec
	}
	if source == "手动" && v.home == "" {
		return kind + " 目录无效"
	}
	if v.version != "" {
		return kind + " " + v.version
	}
	return kind + " · " + source
}

// runtimeButtonLabel 按项目类型显示运行环境入口。
func runtimeButtonLabel() string {
	if editPlan.javaProject && !editPlan.nodeProject {
		return runtimeCaption("JDK", editPlan.java, editPlan.javaSource, editPlan.javaSpec)
	}
	if editPlan.nodeProject && !editPlan.javaProject {
		return runtimeCaption("Node", editPlan.node, editPlan.nodeSource, editPlan.nodeSpec)
	}
	return "运行环境"
}

// showRuntimeMenu 按项目类型列出可选环境，只修改设置草稿。
func showRuntimeMenu() {
	capture()
	editCatalog = installedRuntimes()
	refreshRuntimePlan()
	var items []menuItem
	auto := draft
	auto.Runtime = runtimePrefs{}
	detected := projectRuntime(auto, editCatalog)
	section := func(java bool) {
		if len(items) > 0 {
			items = append(items, menuItem{label: "-"})
		}
		kind, list, choice := "Node", editCatalog.node, &draft.Runtime.Node

		label := runtimeCaption(kind, detected.node, detected.nodeSource, detected.nodeSpec)
		src := detected.nodeSource
		if java {
			kind, list, choice = "JDK", editCatalog.java, &draft.Runtime.Java
			label = runtimeCaption(kind, detected.java, detected.javaSource, detected.javaSpec)
			src = detected.javaSource
		}
		choose := func(home string) { *choice = home; refreshRuntimePlan(); draw() }
		items = append(items, menuItem{label: kind + " · 自动", hint: label + " · " + src, checked: *choice == "", fn: func() { choose("") }},
			menuItem{label: kind + " · 使用系统版本", checked: *choice == "system", fn: func() { choose("system") }})
		known := false
		for _, v := range list {
			selected := strings.EqualFold(*choice, v.home)
			known = known || selected
			items = append(items, menuItem{label: kind + " " + v.version, hint: v.home, checked: selected, fn: func() { choose(v.home) }})
		}
		hint := ""
		if !known && *choice != "" && *choice != "system" {
			hint = *choice
		}
		items = append(items, menuItem{label: "选择 " + kind + " 目录…", hint: hint, checked: hint != "", fn: func() {
			dir := pickFolder("选择 " + kind + " 安装目录")
			if dir == "" {
				return
			}
			if java && strings.EqualFold(filepath.Base(dir), "bin") {
				dir = filepath.Dir(dir)
			}
			v := readInstallation(dir, java)
			if v.home == "" {
				warn(fmt.Errorf("目录中未找到有效的 %s", kind))
				return
			}
			choose(v.home)
		}})
	}
	if editPlan.javaProject || !editPlan.nodeProject {
		section(true)
	}
	if editPlan.nodeProject || !editPlan.javaProject {
		section(false)
	}
	if editPlan.nodeProject {
		items = append(items, menuItem{label: "-"})
		for _, manager := range []string{"", "npm", "pnpm", "yarn"} {
			label := manager
			if label == "" {
				label = "自动"
			}
			items = append(items, menuItem{label: "包管理器 · " + label, checked: draft.Runtime.Manager == manager, fn: func() {
				draft.Runtime.Manager = manager
				if scripts, ok := readScripts(draft.Dir, manager); ok {
					mergeScripts(&draft, scripts, nil)
				}
				draw()
			}})
		}
	}
	showFluentMenu(items)
}
