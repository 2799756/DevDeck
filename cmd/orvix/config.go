package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPort              = 17836
	defaultMaxStreams        = 3
	defaultMaxConcurrentRuns = 2
	defaultTurnTimeout       = 15 * time.Minute
	defaultShutdownTimeout   = 15 * time.Second
	defaultSandboxMode       = "read-only"
)

type projectBinding struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Dir       string    `json:"dir"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type verifiedProject struct {
	ID   string
	Name string
	Dir  string
	Info os.FileInfo
}

type serverConfig struct {
	Origin            string
	Host              string
	Port              int
	ProjectID         string
	ProjectName       string
	ProjectDir        string
	AssetsDir         string
	DataDir           string
	ConfigDir         string
	SocketPath        string
	CanWrite          bool
	CodexBin          string
	CodexSandbox      string
	CodexModel        string
	CodexModels       string
	cachedModels      []cachedModel
	CodexEffort       string
	TurnTimeout       time.Duration
	ShutdownTimeout   time.Duration
	MaxStreams        int
	MaxConcurrentRuns int
	KeepaliveInterval time.Duration
	DebounceInterval  time.Duration
}

func defaultConfigDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, "orvix"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("无法确定配置目录，请指定 --config-dir")
	}
	return filepath.Join(home, ".config", "orvix"), nil
}

func defaultDataDir() (string, error) {
	if v := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, "orvix"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("无法确定数据目录，请指定 --data-dir")
	}
	return filepath.Join(home, ".local", "share", "orvix"), nil
}

func defaultSocketPath(dataDir string) string {
	if v := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); v != "" && filepath.IsAbs(v) {
		if info, err := os.Stat(v); err == nil && info.IsDir() {
			return filepath.Join(v, "orvix", "admin.sock")
		}
	}
	return filepath.Join(dataDir, "admin.sock")
}

func ensurePrivateDir(dir string) error {
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("目录必须为绝对路径：%q", dir)
	}
	clean := filepath.Clean(dir)
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("目录不可为符号链接：%s", clean)
		}
		if !info.IsDir() {
			return fmt.Errorf("路径不是目录：%s", clean)
		}
		if err := checkPrivateDirPermissions(clean); err != nil {
			return err
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(clean, 0o700); err != nil {
		return fmt.Errorf("创建私有目录失败：%w", err)
	}
	_ = os.Chmod(clean, 0o700)
	return checkPrivateDirPermissions(clean)
}

func writePrivateFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("目标文件不可为符号链接：%s", path)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("目标路径不是普通文件：%s", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.%s.tmp", filepath.Base(path), hex.EncodeToString(rnd[:])))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpPath, 0o600)
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readPrivateJSON(path string, dst any) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := checkPrivateFilePermissions(path); err != nil {
		return false, err
	}
	limit := int64(16 << 20)
	if _, sessions := dst.(*persistedSessionsFile); sessions {
		limit = maxSessionFileBytes
	}
	if info.Size() > limit {
		return false, fmt.Errorf("状态文件超过大小上限：%s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if isWindowsEncryptedBlob(raw) {
		return false, errors.New("检测到 Windows 加密文件，Linux 服务端拒绝静默回退明文")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false, fmt.Errorf("解析 %s 失败：%w", filepath.Base(path), err)
	}
	return true, nil
}

// isWindowsEncryptedBlob detects DPAPI blobs (standard header 01 00 00 00 D0 8C 9D DF)
// so Linux never silently accepts or falls back to plaintext when given Windows encrypted files.
func isWindowsEncryptedBlob(raw []byte) bool {
	if len(raw) >= 8 && raw[0] == 0x01 && raw[1] == 0x00 && raw[2] == 0x00 && raw[3] == 0x00 &&
		raw[4] == 0xd0 && raw[5] == 0x8c && raw[6] == 0x9d && raw[7] == 0xdf {
		return true
	}
	return false
}

func checkNoWindowsEncryptedFiles(dirs ...string) error {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		for _, name := range []string{"drafts.dpapi", "credentials.dpapi", "vault.dpapi"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				return fmt.Errorf("在目录中发现 Windows 加密文件 %s，请使用独立 Linux 数据目录", name)
			}
		}
	}
	return nil
}

// normalizeOrigin aligns strictly with remote_server.go: HTTPS only, no userinfo, path, query, or fragment.
func normalizeOrigin(raw string) (origin, host string, err error) {
	s := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || s != "https://"+u.Host || strings.Contains(u.Host, "%") {
		return "", "", errors.New("请填写完整的 HTTPS 来源，不含路径或凭据")
	}
	if p := u.Port(); p != "" {
		n, convErr := strconv.Atoi(p)
		if convErr != nil || n < 1 || n > 65535 {
			return "", "", errors.New("HTTPS 端口无效")
		}
		if n == 443 {
			u.Host = strings.TrimSuffix(u.Host, ":"+p)
		}
	}
	host = strings.ToLower(u.Host)
	origin = "https://" + host
	return origin, host, nil
}

func validateSandboxMode(mode string) (string, error) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return defaultSandboxMode, nil
	}
	switch mode {
	case "read-only", "workspace-write":
		return mode, nil
	default:
		return "", fmt.Errorf("不允许的 Codex 沙箱模式 %q（仅允许 read-only 或 workspace-write）", mode)
	}
}

func validateModelName(model string) error {
	if model == "" {
		return nil
	}
	if len(model) > 128 {
		return errors.New("模型名称过长")
	}
	for i := 0; i < len(model); i++ {
		c := model[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':' || c == '/'
		if !ok {
			return fmt.Errorf("模型名称含非法字符：%q", model)
		}
	}
	return nil
}

func validateEffort(effort string) error {
	switch effort {
	case "", "low", "medium", "high", "xhigh":
		return nil
	default:
		return fmt.Errorf("无效的推理强度：%q", effort)
	}
}

func isFilesystemRoot(clean string) bool {
	return filepath.Dir(clean) == clean
}

// resolveProjectDir canonicalizes and validates the single authorized project directory.
func resolveProjectDir(rawDir, id, name string) (verifiedProject, error) {
	rawDir = strings.TrimSpace(rawDir)
	if rawDir == "" || !filepath.IsAbs(rawDir) {
		return verifiedProject{}, errors.New("授权项目目录必须为绝对路径")
	}
	resolved, err := filepath.EvalSymlinks(rawDir)
	if err != nil {
		return verifiedProject{}, fmt.Errorf("授权项目目录不可访问：%w", err)
	}
	clean := filepath.Clean(resolved)
	if !filepath.IsAbs(clean) || isFilesystemRoot(clean) {
		return verifiedProject{}, errors.New("禁止将文件系统根目录设为授权项目")
	}
	info, err := os.Stat(clean)
	if err != nil {
		return verifiedProject{}, fmt.Errorf("读取项目目录失败：%w", err)
	}
	if !info.IsDir() {
		return verifiedProject{}, errors.New("授权项目路径必须是目录")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(clean)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		id = "default"
	}
	return verifiedProject{
		ID:   id,
		Name: name,
		Dir:  clean,
		Info: info,
	}, nil
}

// verifyIntact checks that the authorized project directory still exists, resolves to the
// same canonical path, and refers to the exact same OS directory (device/inode).
func (p verifiedProject) verifyIntact() error {
	resolved, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		return errors.New("授权项目目录已失效")
	}
	if filepath.Clean(resolved) != p.Dir {
		return errors.New("授权项目目录路径已变更")
	}
	info, err := os.Stat(p.Dir)
	if err != nil || !info.IsDir() {
		return errors.New("授权项目目录不可用")
	}
	if p.Info != nil && !os.SameFile(p.Info, info) {
		return errors.New("授权项目目录已被替换")
	}
	return nil
}

func isWithinDir(target, baseDir string) bool {
	tResolved, err1 := filepath.EvalSymlinks(target)
	if err1 != nil {
		tResolved = filepath.Clean(target)
	}
	bResolved, err2 := filepath.EvalSymlinks(baseDir)
	if err2 != nil {
		bResolved = filepath.Clean(baseDir)
	}
	rel, err := filepath.Rel(bResolved, tResolved)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func projectConfigPath(configDir string) string {
	return filepath.Join(configDir, "project.json")
}

func saveProjectBinding(configDir string, b projectBinding) error {
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now().UTC()
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writePrivateFileAtomic(projectConfigPath(configDir), raw)
}

func loadProjectBinding(configDir string) (projectBinding, bool, error) {
	var b projectBinding
	ok, err := readPrivateJSON(projectConfigPath(configDir), &b)
	return b, ok, err
}

func (c *serverConfig) normalize() (verifiedProject, error) {
	origin, host, err := normalizeOrigin(c.Origin)
	if err != nil {
		return verifiedProject{}, err
	}
	c.Origin = origin
	c.Host = host
	if c.Port == 0 {
		c.Port = defaultPort
	}
	if c.Port < 1 || c.Port > 65535 {
		return verifiedProject{}, errors.New("监听端口无效（1-65535）")
	}
	if c.ConfigDir == "" {
		dir, err := defaultConfigDir()
		if err != nil {
			return verifiedProject{}, err
		}
		c.ConfigDir = dir
	}
	if c.DataDir == "" {
		dir, err := defaultDataDir()
		if err != nil {
			return verifiedProject{}, err
		}
		c.DataDir = dir
	}
	if c.SocketPath == "" {
		c.SocketPath = defaultSocketPath(c.DataDir)
	}
	if c.ProjectDir == "" {
		b, ok, err := loadProjectBinding(c.ConfigDir)
		if err != nil {
			return verifiedProject{}, fmt.Errorf("读取项目配置失败：%w", err)
		}
		if !ok || b.Dir == "" {
			return verifiedProject{}, errors.New("未配置授权项目，请先执行 orvix project set --dir <目录> 或传入 --project-dir")
		}
		c.ProjectDir = b.Dir
		if c.ProjectID == "" {
			c.ProjectID = b.ID
		}
		if c.ProjectName == "" {
			c.ProjectName = b.Name
		}
	}
	proj, err := resolveProjectDir(c.ProjectDir, c.ProjectID, c.ProjectName)
	if err != nil {
		return verifiedProject{}, err
	}
	c.ProjectID = proj.ID
	c.ProjectName = proj.Name
	c.ProjectDir = proj.Dir
	if c.AssetsDir == "" {
		return verifiedProject{}, errors.New("请指定手机静态资源目录 --assets-dir（指向 workbench/assets）")
	}
	assetsResolved, err := filepath.EvalSymlinks(c.AssetsDir)
	if err != nil {
		return verifiedProject{}, fmt.Errorf("静态资源目录不可访问：%w", err)
	}
	assetsInfo, err := os.Stat(assetsResolved)
	if err != nil || !assetsInfo.IsDir() {
		return verifiedProject{}, errors.New("静态资源路径必须是目录")
	}
	c.AssetsDir = filepath.Clean(assetsResolved)
	if c.CanWrite && (isWithinDir(c.AssetsDir, proj.Dir) || isWithinDir(c.DataDir, proj.Dir) || isWithinDir(c.ConfigDir, proj.Dir)) {
		return verifiedProject{}, errors.New("开启执行时，手机资源、授权与配置目录须位于项目之外")
	}

	sandbox, err := validateSandboxMode(c.CodexSandbox)
	if err != nil {
		return verifiedProject{}, err
	}
	if !c.CanWrite {
		sandbox = "read-only"
	}
	c.CodexSandbox = sandbox
	if c.CodexModels != "" {
		if c.CodexModel != "" || len(c.CodexModels) > 8192 {
			return verifiedProject{}, errors.New("请只配置固定模型或模型列表之一，列表最长 8192 字节")
		}
		for _, name := range strings.Split(c.CodexModels, ",") {
			name = strings.TrimSpace(name)
			if name == "" || validateModelName(name) != nil {
				return verifiedProject{}, errors.New("Codex 模型列表无效")
			}
		}
	}
	if err := validateModelName(c.CodexModel); err != nil {
		return verifiedProject{}, err
	}
	if err := validateEffort(c.CodexEffort); err != nil {
		return verifiedProject{}, err
	}
	if c.CodexBin == "" {
		c.CodexBin = "codex"
	}
	if c.TurnTimeout <= 0 {
		c.TurnTimeout = defaultTurnTimeout
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = defaultShutdownTimeout
	}
	if c.MaxStreams <= 0 {
		c.MaxStreams = defaultMaxStreams
	}
	if c.MaxConcurrentRuns <= 0 {
		c.MaxConcurrentRuns = defaultMaxConcurrentRuns
	}
	if c.KeepaliveInterval <= 0 {
		c.KeepaliveInterval = 20 * time.Second
	}
	if c.DebounceInterval <= 0 {
		c.DebounceInterval = 250 * time.Millisecond
	}
	return proj, nil
}
