package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"
)

const modelFreshness = 10 * time.Minute

type modelSnapshot struct {
	Saved  time.Time
	Codex  []codexModel `json:",omitempty"`
	Google *agyCatalog  `json:",omitempty"`
}

type modelCache struct {
	LastGoogle string
	Entries    map[string]modelSnapshot
	writes     chan []byte
}

// codexCacheKey 用实例目录及登录、配置文件版本隔离目录，不读取凭据内容。
func codexCacheKey(home string) string {
	if home == "" {
		return ""
	}
	h := sha256.New()
	fmt.Fprintln(h, filepath.Clean(home))
	for _, name := range []string{"auth.json", "config.toml"} {
		dir := home
		if name == "config.toml" {
			dir = codexResourceHome(home)
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err == nil {
			fmt.Fprintln(h, name, info.Size(), info.ModTime().UnixNano())
		} else if !os.IsNotExist(err) {
			return ""
		}
	}
	return fmt.Sprintf("codex-%x", h.Sum(nil))
}

// openModelCache 只恢复近期快照，单个写协程按顺序原子替换文件。
func openModelCache(dir string, writable bool) (*modelCache, func()) {
	path := filepath.Join(dir, "model-catalogs.json")
	c := &modelCache{}
	if raw, err := os.ReadFile(path); err != nil || json.Unmarshal(raw, c) != nil || c.Entries == nil {
		c = &modelCache{Entries: make(map[string]modelSnapshot)}
		// 兼容旧版单账号缓存。
		var old agyCatalogCache
		if raw, err := os.ReadFile(filepath.Join(dir, "agy-models.json")); err == nil && json.Unmarshal(raw, &old) == nil && isAgyGoogleID(old.Account) && old.Catalog != nil {
			c.LastGoogle = old.Account
			c.Entries[old.Account] = modelSnapshot{Saved: old.Saved, Google: old.Catalog}
		}
	}
	c.prune()
	if !writable {
		return c, func() {}
	}
	c.writes = make(chan []byte, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for data := range c.writes {
			if err := atomicWrite(path, data); err != nil {
				warn(fmt.Errorf("写入模型缓存失败：%w", err))
			}
		}
	}()
	return c, func() { close(c.writes); <-done }
}

// prune 剔除过期、空白或时间异常的目录。
func (c *modelCache) prune() {
	maps.DeleteFunc(c.Entries, func(key string, v modelSnapshot) bool {
		age := time.Since(v.Saved)
		if key == "" || age < 0 || age > 7*24*time.Hour {
			return true
		}
		if isAgyGoogleID(key) {
			return v.Google == nil || len(v.Google.Models) == 0
		}
		return len(v.Codex) == 0 || v.Google != nil
	})
	if !isAgyGoogleID(c.LastGoogle) || c.Entries[c.LastGoogle].Google == nil {
		c.LastGoogle = ""
	}
}

// save 合并连续更新，待写队列只保留最近的完整快照。
func (c *modelCache) save() {
	c.prune()
	if c.writes == nil {
		return
	}
	data, err := json.Marshal(c)
	if err != nil {
		warn(fmt.Errorf("序列化模型缓存失败：%w", err))
		return
	}
	select {
	case <-c.writes:
	default:
	}
	c.writes <- data
}
