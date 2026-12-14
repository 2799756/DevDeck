// Package webviewloader 为 DevDeck 提供磁盘加载器，替代上游内存回退实现。
package webviewloader

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 固定微软官方 Microsoft.Web.WebView2 1.0.4402.50 NuGet 包中的原生加载器。
var hashes = map[string]string{
	"amd64": "AAB9CEDC175F7C4173A864E4D8B5708CCDE7A2BD5FD07EA7365E85944E6AAFF3",
	"386":   "7782C66AE298078F23AC495E3A764B893C2188EE2D228504D1162C46349A2516",
	"arm64": "D5F5467191F52532241655DE80558723EB6301C4BC6277CB3B4C5589EDA9E8F6",
}

var load = sync.OnceValues(openLoader)

// openLoader 只加载程序目录中的已知版本，并限制依赖搜索目录。
func openLoader() (*windows.Proc, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(filepath.Dir(exe), "WebView2Loader.dll")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 WebView2 加载器失败: %w", err)
	}
	if fmt.Sprintf("%X", sha256.Sum256(data)) != hashes[runtime.GOARCH] {
		return nil, fmt.Errorf("WebView2Loader.dll 校验失败，请使用随程序发布的版本")
	}
	h, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32|windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR)
	if err != nil {
		return nil, fmt.Errorf("加载 WebView2Loader.dll 失败: %w", err)
	}
	dll := &windows.DLL{Name: path, Handle: h}
	proc, err := dll.FindProc("CreateCoreWebView2EnvironmentWithOptions")
	if err != nil {
		dll.Release()
		return nil, err
	}
	return proc, nil
}

// Check 在创建窗口前报告加载器缺失或损坏。
func Check() error { _, err := load(); return err }

// CreateCoreWebView2EnvironmentWithOptions 调用微软 SDK 初始化浏览器环境。
func CreateCoreWebView2EnvironmentWithOptions(browser, data *uint16, options, callback uintptr) (uintptr, error) {
	proc, err := load()
	if err != nil {
		return 0, err
	}
	result, _, _ := proc.Call(uintptr(unsafe.Pointer(browser)), uintptr(unsafe.Pointer(data)), options, callback)
	return result, nil
}
