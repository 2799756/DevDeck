package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/windows"
)

const codexLoginPrefix = "login-codex-"

var codexShareMu sync.Mutex

// codexResourceHome 仅让 Orvix 新建的登录账号使用默认资源，不接管外部挂载或 API 账号。
func codexResourceHome(home string) string {
	if !strings.HasPrefix(filepath.Base(home), codexLoginPrefix) {
		return home
	}
	base, err := os.UserConfigDir()
	if err != nil || !strings.EqualFold(filepath.Dir(home), filepath.Join(base, "Orvix", "agent-homes")) {
		return home
	}
	user, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(user) {
		return home
	}
	return filepath.Join(user, ".codex")
}

const codexResourceFile = "orvix-resource-home"

func validateCodexResourceDir(path string) error {
	if !filepath.IsAbs(path) || strings.HasPrefix(path, `\\`) {
		return fmt.Errorf("请选择本机 Codex 资源目录的绝对路径")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("无法访问 Codex 资源目录：%w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("Codex 资源来源必须是目录")
	}
	return nil
}

// 旧版托管账号没有选择记录，继续使用默认资源。指定目录失效时不能回退到其他账号。
func codexSharedHome(home string) (string, error) {
	base, err := os.UserConfigDir()
	if err != nil || !isManagedCodexHome(filepath.Join(base, "Orvix"), home) {
		return codexResourceHome(home), nil
	}
	data, err := os.ReadFile(filepath.Join(home, codexResourceFile))
	if os.IsNotExist(err) {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(user, ".codex"), nil
	}
	if err != nil {
		return "", fmt.Errorf("读取资源目录设置失败：%w", err)
	}
	if string(data) == "independent" {
		return home, nil
	}
	path := string(data)
	if err := validateCodexResourceDir(path); err != nil {
		return "", err
	}
	return path, nil
}

// prepareCodexLoginHome 登录、探测、会话启动统一走白名单，不链接凭据、缓存、沙箱或会话数据库。
func prepareCodexLoginHome(home, shared string) error {
	codexShareMu.Lock()
	defer codexShareMu.Unlock()
	info, err := os.Lstat(home)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("账号目录无效：%s", home)
	}
	api := strings.HasPrefix(strings.ToLower(filepath.Base(home)), "codex-")
	for _, name := range []string{"plugins", "skills"} {
		src, dst := filepath.Join(shared, name), filepath.Join(home, name)
		if err := os.MkdirAll(src, 0700); err != nil {
			return err
		}
		// 保留旧账号已有的技能和插件目录。
		if api {
			if fi, e := os.Lstat(dst); e == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
				if target, e := os.Stat(src); e == nil && !os.SameFile(fi, target) {
					backup := dst + ".orvix-backup"
					if err := os.Rename(dst, backup); err != nil {
						return err
					}
					if err := linkCodexDirectory(src, dst); err != nil {
						if restore := os.Rename(backup, dst); restore != nil {
							return fmt.Errorf("%w，恢复目录失败：%v", err, restore)
						}
						return err
					}
					continue
				}
			}
		}
		if err := linkCodexDirectory(src, dst); err != nil {
			return fmt.Errorf("共享 %s：%w", name, err)
		}
	}
	if api {
		// 首次同步前保留旧账号自行维护的全局指令。
		path := filepath.Join(home, "AGENTS.md")
		if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
			backup := path + ".orvix-backup"
			if _, err := os.Lstat(backup); os.IsNotExist(err) {
				old, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if err := atomicWrite(backup, old); err != nil {
					return err
				}
			}
		}
	}
	for _, name := range []string{"AGENTS.md", "config.toml"} {
		if api && name == "config.toml" {
			return syncCodexAPIResources(home, shared)
		}
		if err := syncCodexFile(filepath.Join(shared, name), filepath.Join(home, name)); err != nil {
			return fmt.Errorf("同步 %s：%w", name, err)
		}
	}
	return nil
}

// syncCodexFile 以默认目录为唯一来源，启动时按需更新副本，防止子进程写回默认账号。
func syncCodexFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	missing := os.IsNotExist(err)
	info, err := os.Lstat(dst)
	if os.IsNotExist(err) {
		if missing {
			return nil
		}
		return atomicWrite(dst, data)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("账号配置不是普通文件：%s", dst)
	}
	if missing {
		return os.Remove(dst)
	}
	old, err := os.ReadFile(dst)
	if err != nil {
		return err
	}
	if bytes.Equal(old, data) {
		return nil
	}
	return atomicWrite(dst, data)
}

// linkCodexDirectory 只接受指向公共目录的联接，遇到其他文件或目录时保留现场。
func linkCodexDirectory(src, dst string) error {
	target, err := os.Stat(src)
	if err != nil {
		return err
	}
	current, err := os.Stat(dst)
	if err == nil {
		if os.SameFile(target, current) {
			return nil
		}
		return fmt.Errorf("账号资源路径已被占用：%s", dst)
	}
	if !os.IsNotExist(err) {
		return err
	}
	if err := os.Symlink(src, dst); err == nil {
		return nil
	}
	return createCodexJunction(src, dst)
}

// createCodexJunction 未启用开发者模式时使用 Windows 目录联接，无需提权或外部命令。
func createCodexJunction(src, dst string) error {
	if !filepath.IsAbs(src) || strings.HasPrefix(src, "\\\\") {
		return fmt.Errorf("公共资源需要本机绝对路径")
	}
	target, err := windows.UTF16FromString("\\??\\" + src)
	if err != nil {
		return err
	}
	if len(target)*2+18 > 16384 {
		return fmt.Errorf("公共目录路径过长")
	}
	// REPARSE_DATA_BUFFER 的替代路径和空显示名均以 UTF-16 NUL 结尾。
	buf := make([]byte, 16+2*len(target)+2)
	binary.LittleEndian.PutUint32(buf, windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buf[4:], uint16(len(buf)-8))
	binary.LittleEndian.PutUint16(buf[10:], uint16(2*len(target)-2))
	binary.LittleEndian.PutUint16(buf[12:], uint16(2*len(target)))
	for i, ch := range target {
		binary.LittleEndian.PutUint16(buf[16+2*i:], ch)
	}
	path, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	if err = os.Mkdir(dst, 0700); err != nil {
		return err
	}
	h, err := windows.CreateFile(path, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err == nil {
		var n uint32
		err = windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil)
		windows.CloseHandle(h)
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// syncCodexAPIResources 仅替换托管片段，保留账号原有配置和 CLI 后续追加的表。
func syncCodexAPIResources(home, shared string) error {
	path := filepath.Join(home, "config.toml")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("账号配置不是普通文件")
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const start = "\n# Orvix shared resources begin\n"
	const end = "# Orvix shared resources end\n"
	before, tail, found := bytes.Cut(old, []byte(start))
	var after []byte
	if found {
		_, after, found = bytes.Cut(tail, []byte(end))
		if !found {
			return fmt.Errorf("账号共享配置片段不完整")
		}
	}
	data, err := os.ReadFile(filepath.Join(shared, "config.toml"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var source, local map[string]any
	if toml.Unmarshal(data, &source) != nil {
		return fmt.Errorf("无法解析主目录 config.toml")
	}
	if toml.Unmarshal(bytes.Join([][]byte{before, after}, nil), &local) != nil {
		return fmt.Errorf("无法解析账号 config.toml")
	}
	selected := map[string]any{}
	for _, key := range []string{"mcp_servers", "plugins"} {
		entries, _ := source[key].(map[string]any)
		own, _ := local[key].(map[string]any)
		for name := range own {
			delete(entries, name)
		}
		if len(entries) > 0 {
			selected[key] = entries
		}
	}
	var out bytes.Buffer
	out.Write(before)
	if len(selected) > 0 {
		out.WriteString(start)
		enc := toml.NewEncoder(&out)
		if err := enc.Encode(selected); err != nil {
			return fmt.Errorf("生成共享配置失败")
		}
		out.WriteString(end)
	}
	out.Write(after)
	if bytes.Equal(old, out.Bytes()) {
		return nil
	}
	var check map[string]any
	if toml.Unmarshal(out.Bytes(), &check) != nil {
		return fmt.Errorf("共享配置与账号配置冲突")
	}
	return atomicWrite(path, out.Bytes())
}
