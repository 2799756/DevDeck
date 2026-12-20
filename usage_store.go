package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type dailyBucket struct {
	Date, Project, Agent, Model                                 string
	Calls, Known, Costs, Failed                                 int
	Input, Output, Cache, Thinking, Total, Millis, CompactSaved int64
	USD                                                         float64
}

type usageStore struct {
	rows  []dailyBucket
	index map[[4]string]int
	dirty map[int]bool
	err   error
}

// usagePath 将长期统计与会话明细分开存储。
func (store *chatStore) usagePath() string {
	return filepath.Join(filepath.Dir(store.file), "usage-daily.json")
}

// initUsage 只在首次缺少汇总文件时回填现存明细，损坏文件保留原样。
func (store *chatStore) initUsage() {
	u := &store.usage
	if u.index != nil {
		return
	}
	u.index = make(map[[4]string]int)
	if store.file != "" && store.db == nil {
		data, err := os.ReadFile(store.usagePath())
		if err == nil {
			if u.err = json.Unmarshal(data, &u.rows); u.err != nil {
				u.rows = nil
				return
			}
			for i, r := range u.rows {
				u.index[[4]string{r.Date, r.Project, r.Agent, r.Model}] = i
			}
			return
		}
		if !os.IsNotExist(err) {
			u.err = err
			return
		}
	}
	for _, s := range store.items {
		for i, r := range s.Stats {
			store.recordUsage(r, s.Stats[:i])
			if r.Stage == "压缩上下文" {
				for _, c := range s.Compactions {
					if c.At == r.At {
						store.addCompactSaved(r, c.Saved-compactDelta(r, s.Stats[:i]))
						break
					}
				}
			}
		}
	}
}

// markDirty 每次只写入变动的日期和模型，提交失败时保留标记。
func (u *usageStore) markDirty(i int) {
	if u.dirty == nil {
		u.dirty = make(map[int]bool)
	}
	u.dirty[i] = true
}

// recordUsage 按本地自然日、原项目及模型累计，未知费用与零费用分开计数。
func (store *chatStore) recordUsage(v callStat, prior []callStat) {
	store.initUsage()
	u := &store.usage
	if u.err != nil {
		return
	}
	date := time.UnixMilli(v.At).Format(time.DateOnly)
	key := [4]string{date, v.OriginProject, v.Agent, v.Model}
	i, ok := u.index[key]
	if !ok {
		i = len(u.rows)
		u.index[key] = i
		u.rows = append(u.rows, dailyBucket{Date: date, Project: v.OriginProject, Agent: v.Agent, Model: v.Model})
	}
	b := &u.rows[i]
	b.Calls++
	b.Millis += v.Millis
	if v.Failed {
		b.Failed++
	}
	if t := v.Tokens; t != nil {
		b.Known++
		b.Input += t.Input
		b.Output += t.Output
		b.Cache += t.Cache
		b.Thinking += t.Thinking
		b.Total += t.Total
	}
	if v.USD != nil {
		b.Costs++
		b.USD += *v.USD
	}
	b.CompactSaved += int64(compactDelta(v, prior))
	u.markDirty(i)
}

// compactDelta 兼容历史记录中压缩调用直接返回用量的情形。
func compactDelta(v callStat, prior []callStat) int {
	if v.Failed || v.Stage != "压缩上下文" || v.ContextUsed <= 0 {
		return 0
	}
	for i := len(prior) - 1; i >= 0; i-- {
		prev := prior[i]
		if prev.Agent == v.Agent && prev.OriginProject == v.OriginProject && prev.ContextUsed > 0 {
			return int(max(0, prev.ContextUsed-v.ContextUsed))
		}
	}
	return 0
}

// trackCompact 记录成功的原生压缩，延迟到首次较小的有效读数结算。
func (store *chatStore) trackCompact(s *chatSession, v callStat) {
	if (v.Agent != "Codex" && v.Agent != "Antigravity") || v.Failed || s.Helper != "" {
		return
	}
	if v.Stage == "压缩上下文" {
		r := compactRecord{At: v.At}
		for i := len(s.Stats) - 1; i >= 0; i-- {
			prev := s.Stats[i]
			if prev.Agent == v.Agent && prev.OriginProject == v.OriginProject && prev.ContextUsed > 0 {
				r.Before = int(prev.ContextUsed)
				break
			}
		}
		s.Compactions = append(s.Compactions, r)
		if len(s.Compactions) > 16 {
			s.Compactions = slices.Clone(s.Compactions[len(s.Compactions)-16:])
		}
	}
	if len(s.Compactions) == 0 || v.ContextUsed <= 0 {
		return
	}
	r := &s.Compactions[len(s.Compactions)-1]
	if r.After != 0 || int(v.ContextUsed) >= r.Before {
		return
	}
	r.After = int(v.ContextUsed)
	r.Saved = r.Before - r.After
	if v.Stage != "压缩上下文" {
		for i := len(s.Stats) - 1; i >= 0; i-- {
			c := s.Stats[i]
			if c.Stage == "压缩上下文" && c.At == r.At {
				store.addCompactSaved(c, r.Saved)
				break
			}
		}
	}
}

// addCompactSaved 按原压缩调用所在的自然日和模型累计节省量。
func (store *chatStore) addCompactSaved(c callStat, saved int) {
	u := &store.usage
	key := [4]string{time.UnixMilli(c.At).Format(time.DateOnly), c.OriginProject, c.Agent, c.Model}
	if i, ok := u.index[key]; ok {
		u.rows[i].CompactSaved += int64(saved)
		u.markDirty(i)
	}
}

// weekTokens 按本地自然日汇总最近七天的 Token，最后一项为今天。
func (store *chatStore) weekTokens(now time.Time) [7]int64 {
	store.initUsage()
	var totals [7]int64
	days := make(map[string]int, len(totals))
	for i := range totals {
		days[now.AddDate(0, 0, i-6).Format(time.DateOnly)] = i
	}
	for _, row := range store.usage.rows {
		if i, ok := days[row.Date]; ok {
			totals[i] += row.Total
		}
	}
	return totals
}

// totalTokens 汇总全部历史记录中所有 Agent 与项目的累计 Token 总量。
func (store *chatStore) totalTokens() int64 {
	store.initUsage()
	var total int64
	for _, row := range store.usage.rows {
		total += row.Total
	}
	return total
}

// dailyBuckets 复制汇总，避免广播期间与下一轮计数共享内存。
func (store *chatStore) dailyBuckets() []dailyBucket {
	store.initUsage()
	return slices.Clone(store.usage.rows)
}
