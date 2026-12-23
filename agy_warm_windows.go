package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"sync"
	"time"
)

// agyLaunchArgs 预热和正式启动共用同一套权限策略，临时配置随进程释放。
func agyLaunchArgs(args []string, q agentRequest) ([]string, func(), error) {
	var root string
	if q.agyHome != "" {
		if !isAgyGoogleID(q.agyProfile) || filepath.Base(q.agyHome) != q.agyProfile {
			return nil, nil, fmt.Errorf("Antigravity 账号与目录不匹配")
		}
		if _, ok := profileWarmIdentity(q.agyHome); !ok {
			return nil, nil, errAgyLogin
		}
		root = filepath.Join(q.agyHome, ".gemini")
	} else if isAgyGoogleID(q.agyProfile) {
		return nil, nil, errAgyLogin
	}
	if q.Write && !q.Review && q.Permission != "accept-edits" {
		if root != "" {
			args = append(args, "--gemini-dir", root)
		}
		return args, nil, nil
	}
	if root == "" {
		var err error
		root, err = agyRoot()
		if err != nil {
			return nil, nil, err
		}
	}
	mode := "read"
	if q.Review {
		mode = "review"
	} else if q.Write {
		mode = q.Permission
	}
	return agyPolicyArgs(args, root, mode)
}

// agyWarmKey 认证阶段尚未创建会话，模型和浏览器权限在正式发送时绑定。
func agyWarmKey(dir string, q agentRequest, args []string) ([32]byte, error) {
	q.AgyModel, q.AgyEffort, q.browserMCP = "", "", nil
	return liveKey(dir, q, args)
}

// agyWarmIdentity 仅保留独立账号的凭据和策略摘要，不读取本机共享登录。
type agyWarmIdentity struct {
	file, policy [32]byte
}

// profileWarmIdentity 仅接受经过路径校验的账号文件，缺失或损坏时禁止复用。
func profileWarmIdentity(home string) (agyWarmIdentity, bool) {
	path, err := profileToken(home, false)
	if err != nil {
		return agyWarmIdentity{}, false
	}
	snap, err := readAgyToken(path)
	if err != nil || !snap.valid() {
		return agyWarmIdentity{}, false
	}
	policy, err := restrictedAgyPolicy(filepath.Dir(path), "read")
	if err != nil {
		return agyWarmIdentity{}, false
	}
	return agyWarmIdentity{file: sha256.Sum256(snap.Blob), policy: sha256.Sum256(policy)}, true
}

// verifiedAgyProfiles 按独立目录保存本次运行中经官方 CLI 核验的身份摘要。
var verifiedAgyProfiles sync.Map

// verifyAgyProfile 登录检查前后凭据稳定且账号匹配时才允许复用，失败立即失效。
func verifyAgyProfile(ctx context.Context, dir string, status func(context.Context, string) (string, error)) (string, error) {
	home := agyContextHome(ctx)
	before, ok := profileWarmIdentity(home)
	if !ok {
		verifiedAgyProfiles.Delete(home)
		return "", errAgyLogin
	}
	// CLI 可能在查询中刷新令牌，仅对新凭据再核验一次。
	for range 2 {
		id, err := status(ctx, dir)
		if err != nil || id != filepath.Base(home) {
			verifiedAgyProfiles.Delete(home)
			if err == nil {
				err = fmt.Errorf("Antigravity 登录账号与独立目录不符，请重新登录")
			}
			return "", err
		}
		after, valid := profileWarmIdentity(home)
		if valid && after == before {
			verifiedAgyProfiles.Store(home, before)
			return id, nil
		}
		verifiedAgyProfiles.Delete(home)
		if !valid {
			return "", errAgyLogin
		}
		before = after
	}
	return "", fmt.Errorf("Antigravity 登录正在变更，请稍后重试")
}

// verifiedAgyAccount 仅在账号文件和策略与上次核验完全一致时复用身份。
func verifiedAgyAccount(home string) (string, bool) {
	prior, ok := verifiedAgyProfiles.Load(home)
	if !ok {
		return "", false
	}
	if current, valid := profileWarmIdentity(home); !valid || current != prior {
		verifiedAgyProfiles.CompareAndDelete(home, prior)
		return "", false
	}
	return filepath.Base(home), true
}

// agyTurnAccount 同一账号文件未变化时省去重复启动登录查询，变更后重新验证。
func agyTurnAccount(ctx context.Context, dir string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if id, ok := verifiedAgyAccount(agyContextHome(ctx)); ok {
		return id, nil
	}
	return currentAgyAccount(ctx, dir)
}

type agyWarmRequest struct{ id int }

// warmAgy 每个独立 Google 账号最多预热一个进程，不创建对话或传递草稿。
func warmAgy(ctx context.Context, q agentRequest, dir string) {
	args, err := sessionArgs("Antigravity", q)
	if err == nil {
		warmAgyProcess(ctx, q, dir, args)
	}
}

// warmAgyProcess 登记账号专属的启动请求，过期结果不能覆盖其他账号的进程。
func warmAgyProcess(ctx context.Context, q agentRequest, dir string, args []string) {
	if q.ID <= 0 || !isAgyGoogleID(q.agyProfile) || filepath.Base(q.agyHome) != q.agyProfile {
		return
	}
	idleAgents.Lock()
	old := idleAgents.items[q.ID]
	if idleAgents.stopped || old != nil && old.warm == nil {
		idleAgents.Unlock()
		return
	}
	request := &agyWarmRequest{id: q.ID}
	idleAgents.warming[q.agyHome] = request
	idleAgents.Unlock()
	go func() {
		defer func() {
			idleAgents.Lock()
			if idleAgents.warming[q.agyHome] == request {
				delete(idleAgents.warming, q.agyHome)
			}
			idleAgents.Unlock()
		}()
		identity, ok := profileWarmIdentity(q.agyHome)
		if !ok {
			return
		}
		if !validDir(dir) {
			return
		}
		var err error
		args[0], err = resolveAgentCLI(args[0])
		if err != nil {
			return
		}
		args, release, err := agyLaunchArgs(args, q)
		if err != nil {
			return
		}
		key, err := agyWarmKey(dir, q, args)
		idleAgents.Lock()
		skip := idleAgents.warming[q.agyHome] != request || old != nil && idleAgents.items[q.ID] == old && old.key == key && old.warmIdentity == identity && old.alive()
		idleAgents.Unlock()
		if err != nil || skip {
			if release != nil {
				release()
			}
			return
		}
		p, err := startLiveAgent(withAgyHome(ctx, q.agyHome), q.ID, args, dir, release)
		if err != nil {
			return
		}
		ready := make(chan *acpClient, 1)
		p.home = q.agyHome
		p.provider, p.key, p.warm, p.warmIdentity = q.Lead, key, ready, identity
		idleAgents.Lock()
		if idleAgents.warming[q.agyHome] != request || ctx.Err() != nil {
			idleAgents.Unlock()
			p.cancel()
			return
		}
		delete(idleAgents.warming, q.agyHome)
		for id, old := range idleAgents.items {
			if old.warm != nil && (old.home == q.agyHome || id == q.ID) {
				delete(idleAgents.items, id)
				old.timer.Stop()
				old.cancel()
			}
		}
		p.parkLocked(q.ID, 2*time.Minute)
		idleAgents.Unlock()
		timeout := time.AfterFunc(20*time.Second, p.cancel)
		c := p.authenticateAgy(q, dir)
		if !timeout.Stop() || c == nil {
			p.cancel()
			idleAgents.Lock()
			if idleAgents.items[q.ID] == p {
				delete(idleAgents.items, q.ID)
				p.timer.Stop()
			}
			idleAgents.Unlock()
			c = nil
		}
		ready <- c
	}()
}

// authenticateAgy 在官方 CLI 确认登录后才做非会话认证，旧协议或失败交回普通启动路径。
func (p *liveAgent) authenticateAgy(q agentRequest, dir string) *acpClient {
	c, err := connectACP(p.ctx, p.reader, p.writer)
	if err != nil || !c.personalOAuth {
		return nil
	}
	account, err := agyTurnAccount(p.ctx, dir)
	if err != nil || account != q.agyProfile || p.ctx.Err() != nil {
		return nil
	}
	if identity, ok := profileWarmIdentity(q.agyHome); !ok || identity != p.warmIdentity {
		return nil
	}
	start := time.Now()
	err = c.request("authenticate", rpcFields{"methodId": "oauth-personal"}, nil)
	logSlowAgentStep(q.ID, "ACP 提前认证", start)
	if err != nil {
		return nil
	}
	return c
}

// adoptWarmAgy 发送前核对已确认身份的凭据和配置，不一致时退回完整登录检查。
func (p *liveAgent) adoptWarmAgy(ctx context.Context, identity func() (agyWarmIdentity, bool)) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.ctx.Done():
		return nil
	case c := <-p.warm:
		if c != nil && p.ctx.Err() == nil {
			if current, ok := identity(); ok && current == p.warmIdentity {
				p.acp = c
			}
		}
		return nil
	}
}
