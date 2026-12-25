package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

type secretVault struct {
	file    string
	entries map[string]string
	hosts   map[string]string
}

// openSecretVault 仅在文件不存在时初始化空保险箱，读取失败时禁止覆盖。
func openSecretVault(file string) (*secretVault, error) {
	v := &secretVault{file, make(map[string]string), make(map[string]string)}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取密钥保险箱失败：%w", err)
	}
	plain, err := projectCipher(data, false)
	if err != nil {
		return nil, fmt.Errorf("解密密钥保险箱失败：%w", err)
	}
	// 旧保险箱只有名称和值，首次更新时才迁移到带域名限制的格式。
	var saved struct{ Entries, Hosts map[string]string }
	if json.Unmarshal(plain, &saved) == nil && saved.Entries != nil && saved.Hosts != nil {
		v.entries, v.hosts = saved.Entries, saved.Hosts
	} else if json.Unmarshal(plain, &v.entries) != nil || v.entries == nil {
		return nil, errors.New("密钥保险箱格式异常，已禁止覆盖")
	}
	return v, nil
}

// names 只向界面提供排序后的名称。
func (v *secretVault) names() []string {
	names := make([]string, 0, len(v.entries))
	for name := range v.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// update 先加密并原子写入，成功后再替换内存列表。
func (v *secretVault) update(name, value string, remove bool) error {
	return v.store(name, value, remove, "")
}

// store 将域名约束与密钥一起加密，已绑定的密钥不能转移给其他目标。
func (v *secretVault) store(name, value string, remove bool, host string) error {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 48 || strings.ContainsAny(name, "\r\n\x00") {
		return errors.New("请输入 1 至 48 字的密钥名称")
	}
	next, hosts := maps.Clone(v.entries), maps.Clone(v.hosts)
	if remove {
		if next[name] == "" {
			return errors.New("密钥已不存在")
		}
		delete(next, name)
		delete(hosts, name)
	} else if host != "" && value == "" && next[name] != "" && hosts[name] == "" {
		hosts[name] = host
	} else {
		if next[name] != "" {
			return errors.New("名称已存在，请换一个名称")
		}
		if strings.TrimSpace(value) == "" || len(value) > 16384 || strings.ContainsAny(value, "\r\n\x00") || strings.Contains(name, value) {
			return errors.New("请输入有效的单行密钥，名称中不能包含密钥")
		}
		next[name] = value
		if host != "" {
			hosts[name] = host
		}
	}
	plain, err := json.Marshal(struct{ Entries, Hosts map[string]string }{next, hosts})
	if err != nil {
		return err
	}
	data, err := projectCipher(plain, true)
	if err != nil {
		return err
	}
	if err = atomicWrite(v.file, data); err != nil {
		return fmt.Errorf("保存密钥保险箱失败：%w", err)
	}
	v.entries, v.hosts = next, hosts
	return nil
}
