package main

import (
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// serveAsset 直接输出已通过鉴权的静态资源，避免逐请求拼接页面与脚本。
func (d *dashboard) serveAsset(out http.ResponseWriter, path string) {
	h := out.Header()
	switch path {
	case "/":
		path = "/index.html"
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; font-src 'self' data:; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	case "/ui.js", "/heic.js":
		h.Set("Content-Type", "application/javascript; charset=utf-8")
	case "/ui.css":
		h.Set("Content-Type", "text/css; charset=utf-8")
	case "/mascot.png":
		h.Set("Content-Type", "image/png")
	case "/wallpaper.jpg":
		h.Set("Content-Type", "image/jpeg")
		if f := d.openWallpaper(); f != nil {
			defer f.Close()
			io.Copy(out, f)
			return
		}
	default:
		http.NotFound(out, nil)
		return
	}
	f, err := workbenchFiles.Open("workbench/assets" + path)
	if err != nil {
		http.Error(out, "缺少工作台资源", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	io.Copy(out, f)
}

// openWallpaper 只读取配置目录中的普通 JPEG，限制文件大小和像素数。
func (d *dashboard) openWallpaper() *os.File {
	if d.app == nil || !filepath.IsAbs(d.app.file) {
		return nil
	}
	path := filepath.Join(filepath.Dir(d.app.file), "wallpaper.jpg")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	cfg, err := jpeg.DecodeConfig(f)
	if err == nil && int64(cfg.Width)*int64(cfg.Height) <= 16_000_000 {
		if _, err = f.Seek(0, io.SeekStart); err == nil {
			return f
		}
	}
	f.Close()
	return nil
}
