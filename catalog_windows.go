package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

type allowance struct {
	Agent, Name string
	Remaining   float64
	Reset       int64
}
type reportRow struct {
	callStat
	Session int
	Project string
}

// usageRows 只返回本机调用的计数、阶段与模型，不包含项目路径或对话。
func (s *chatStore) usageRows(dirs map[string]string) []reportRow {
	rows := []reportRow{}
	for _, c := range s.items {
		for _, v := range c.Stats {
			// 旧记录没有可靠的历史归属，只计入所有项目和当前会话。
			key := v.OriginProject
			if dirs[key] == "" {
				key = ""
			}
			rows = append(rows, reportRow{v, c.ID, key})
		}
	}
	return rows
}

// toggleFavorite 收藏按提供方区分，独立保存，落盘失败保持原状态。
func (p *workspacePacket) toggleFavorite(file string, q agentRequest) error {
	if agentArgs(q.Lead) == nil || !validSlug(q.Model) {
		return fmt.Errorf("无效的模型收藏")
	}
	key := q.Lead + "|" + q.Model
	next := slices.Clone(p.Stars)
	if i := slices.Index(next, key); i >= 0 {
		next = slices.Delete(next, i, i+1)
	} else {
		if len(next) >= 256 {
			return fmt.Errorf("收藏已达上限")
		}
		next = append(next, key)
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = atomicWrite(file, data); err != nil {
		return err
	}
	p.Stars = next
	return nil
}

// agyModels 从官方命令的第一列读取可选模型，过滤说明与重复行。
func agyModels(ctx context.Context, dir string) ([]string, error) {
	body, err := runAgentCLI(ctx, []string{"agy.exe", "models"}, dir, "")
	if err != nil {
		return nil, err
	}
	var models []string
	for _, line := range strings.Split(body, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && validSlug(f[0]) && !strings.HasSuffix(f[0], ":") && strings.ToLower(f[0]) != "model" && !slices.Contains(models, f[0]) {
			models = append(models, f[0])
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("未获取到 Antigravity 模型")
	}
	return models, nil
}

type usageWindow struct {
	UsedPercent                  *float64
	WindowDurationMins, ResetsAt int64
}

// readLimits 仅在用户打开用量页或刷新时查询官方额度，不读取登录文件。
func readLimits(ctx context.Context, dir string) []allowance {
	rows := make(chan []allowance, 2)
	go func() {
		var out []allowance
		_, _ = agentTransport(ctx, agentArgs("Codex"), dir, true, func(r, w *os.File) (string, error) {
			c, err := connectCodex(r, w)
			if err != nil {
				return "", err
			}
			var res struct {
				RateLimits struct{ Primary, Secondary *usageWindow }
			}
			if err = c.request(2, "account/rateLimits/read", nil, &res); err != nil {
				return "", err
			}
			for _, v := range []*usageWindow{res.RateLimits.Primary, res.RateLimits.Secondary} {
				if v != nil && v.UsedPercent != nil && *v.UsedPercent >= 0 && *v.UsedPercent <= 100 {
					label := fmt.Sprintf("%d 分钟", v.WindowDurationMins)
					if v.WindowDurationMins == 10080 {
						label = "每周"
					} else if v.WindowDurationMins%60 == 0 {
						label = fmt.Sprintf("%d 小时", v.WindowDurationMins/60)
					}
					out = append(out, allowance{"Codex", label, 100 - *v.UsedPercent, v.ResetsAt * 1000})
				}
			}
			return "", nil
		})
		rows <- out
	}()
	go func() {
		var out []allowance
		raw, err := runAgentCLI(ctx, []string{"agy.exe", "usage", "--json"}, dir, "")
		var res struct {
			Status  string
			Command struct {
				Data struct {
					Groups []struct {
						Name    string
						Buckets []struct {
							Window   string
							Fraction *float64 `json:"remaining_fraction"`
							Reset    string   `json:"reset_time"`
						}
					}
				}
			}
		}
		if err == nil && json.Unmarshal([]byte(raw), &res) == nil && res.Status == "SUCCESS" {
			for _, g := range res.Command.Data.Groups {
				for _, b := range g.Buckets {
					if b.Fraction == nil || *b.Fraction < 0 || *b.Fraction > 1 {
						continue
					}
					t, _ := time.Parse(time.RFC3339, b.Reset)
					out = append(out, allowance{"Antigravity", g.Name + " " + b.Window, *b.Fraction * 100, max(0, t.UnixMilli())})
				}
			}
		}
		rows <- out
	}()
	return append(<-rows, (<-rows)...)
}
