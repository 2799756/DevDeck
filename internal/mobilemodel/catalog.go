// Package mobilemodel 定义手机与两种主机共享的模型目录协议。
package mobilemodel

import (
	"crypto/sha256"
	"fmt"
	"slices"
)

// 传输不透明选项编号，不接受客户端提供的 CLI 参数或账号路径。
type Selection struct {
	ID     string `json:"id"`
	Effort string `json:"effort"`
	Write  bool   `json:"write"`
}
type Model struct {
	ID       string   `json:"id"`
	Agent    string   `json:"agent"`
	Account  string   `json:"account"`
	Name     string   `json:"name"`
	Efforts  []string `json:"efforts"`
	Default  string   `json:"default"`
	ReadOnly bool     `json:"readOnly,omitempty"`
	Favorite bool     `json:"favorite,omitempty"`
	Profile  string   `json:"-"`
	Value    string   `json:"-"`
}
type Catalog struct {
	Models  []Model `json:"models"`
	Default string  `json:"default"`
}

func ID(agent, profile, model string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(agent+"\x00"+profile+"\x00"+model)))[:32]
}
func (c Catalog) Resolve(s Selection) (Model, bool) {
	for _, m := range c.Models {
		if m.ID == s.ID && (s.Effort == "" || slices.Contains(m.Efforts, s.Effort)) {
			return m, true
		}
	}
	return Model{}, false
}
