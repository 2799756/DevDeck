package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// validateLoopbackHealthURL 限制健康检查的主机、协议和端口。
func validateLoopbackHealthURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || (u.Hostname() != "127.0.0.1" && !strings.EqualFold(u.Hostname(), "localhost")) || u.Host != u.Hostname()+":"+u.Port() {
		return "", errors.New("健康检查仅支持带端口的本机 HTTP 地址")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", errors.New("健康检查端口必须在 1 到 65535 之间")
	}
	return u.String(), nil
}

// dialLoopback 仅向本机回环地址发起 TCP 连接，默认优先 IPv4，未显式指定 127.0.0.1 时回退 IPv6 [::1]。
func dialLoopback(ctx context.Context, host, port string) (net.Conn, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	v4Addr := net.JoinHostPort("127.0.0.1", port)
	if strings.EqualFold(strings.TrimSpace(host), "127.0.0.1") {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp4", v4Addr)
		return conn, v4Addr, err
	}
	// 为 IPv4 预留合理子预算，确保纯 IPv6 [::1] 服务在总超时内有充足时间完成回退连接。
	v4Ctx := ctx
	var v4Cancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > 100*time.Millisecond {
			v4Ctx, v4Cancel = context.WithTimeout(ctx, min(400*time.Millisecond, rem/2))
		}
	} else {
		v4Ctx, v4Cancel = context.WithTimeout(ctx, 400*time.Millisecond)
	}
	var d net.Dialer
	conn, err := d.DialContext(v4Ctx, "tcp4", v4Addr)
	if v4Cancel != nil {
		v4Cancel()
	}
	if err == nil {
		return conn, v4Addr, nil
	}
	if ctx.Err() != nil {
		return nil, v4Addr, err
	}
	v6Addr := net.JoinHostPort("::1", port)
	conn6, err6 := d.DialContext(ctx, "tcp6", v6Addr)
	if err6 == nil {
		return conn6, v6Addr, nil
	}
	return nil, v4Addr, err6
}

// probeTaskHealth 按任务健康地址或监听端口执行单次探测，超时上限 1.5 秒，兼容 IPv4 与纯 IPv6 回环。
func probeTaskHealth(ctx context.Context, t Task, ports []int) (string, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	healthURL := strings.TrimSpace(t.HealthURL)
	if healthURL != "" {
		target, err := validateLoopbackHealthURL(healthURL)
		if err != nil {
			return "unhealthy", err.Error()
		}
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target, nil)
		if err != nil {
			return "unhealthy", "无法创建健康检查请求"
		}
		// 固定连接本机回环地址，绕过代理与外部 DNS 解析，保留原 Host 并兼容 localhost 回退 [::1]。
		host, port := req.URL.Hostname(), req.URL.Port()
		client := http.Client{
			Timeout: 1500 * time.Millisecond,
			Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				conn, _, err := dialLoopback(ctx, host, port)
				return conn, err
			}},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		resp, err := client.Do(req)
		if err != nil {
			return "unhealthy", "HTTP 健康检查请求失败"
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return "healthy", fmt.Sprintf("HTTP %d 正常", resp.StatusCode)
		}
		return "unhealthy", fmt.Sprintf("HTTP %d 异常", resp.StatusCode)
	}
	if len(ports) == 0 {
		return "unknown", "进程运行中，尚未发现监听端口"
	}
	tcpCtx, tcpCancel := context.WithTimeout(probeCtx, 800*time.Millisecond)
	defer tcpCancel()
	conn, address, err := dialLoopback(tcpCtx, "", strconv.Itoa(ports[0]))
	if err != nil {
		return "unhealthy", address + " TCP 连接失败"
	}
	_ = conn.Close()
	return "healthy", address + " TCP 可连接"
}

// collectStartOrder 按声明顺序和依赖拓扑生成待启动任务序列，并检测循环依赖。
func collectStartOrder(p Project, roots []Task, includeAllDeps bool) ([]Task, error) {
	byID := make(map[string]Task, len(p.Tasks))
	for _, t := range p.Tasks {
		byID[t.ID] = t
	}
	selected := make(map[string]bool, len(roots))
	var visit func(id string)
	visit = func(id string) {
		t, ok := byID[id]
		if !ok || selected[id] {
			return
		}
		selected[id] = true
		if !includeAllDeps {
			return
		}
		for _, dep := range t.DependsOn {
			visit(dep)
		}
	}
	for _, r := range roots {
		visit(r.ID)
	}
	if len(selected) == 0 {
		return nil, nil
	}
	nodes := make([]depNode, 0, len(selected))
	for _, t := range p.Tasks {
		if !selected[t.ID] {
			continue
		}
		var deps []string
		for _, dep := range t.DependsOn {
			if selected[dep] {
				deps = append(deps, dep)
			}
		}
		nodes = append(nodes, depNode{ID: t.ID, DependsOn: deps})
	}
	order, err := topoOrderNodes(nodes)
	if err != nil {
		for _, n := range nodes {
			if strings.HasSuffix(err.Error(), " "+n.ID) && byID[n.ID].Name != "" {
				return nil, fmt.Errorf("检测到循环依赖，无法启动 %s", byID[n.ID].Name)
			}
		}
		return nil, err
	}
	result := make([]Task, 0, len(order))
	for _, id := range order {
		result = append(result, byID[id])
	}
	return result, nil
}

// checkServiceHealth 优先探测指定的 HTTP 地址，否则检查首个监听端口。
func checkServiceHealth(ctx context.Context, info Info, healthURL string) (bool, string) {
	if info.PID <= 0 {
		detail := checkLocalService(info)
		return strings.HasSuffix(detail, " TCP 可连接"), detail
	}
	status, detail := probeTaskHealth(ctx, Task{HealthURL: healthURL}, info.Ports)
	return status == "healthy", detail
}

// findListeningPortOwner 只读查询 IPv4 和 IPv6 监听表中的端口归属。
func findListeningPortOwner(port int) (bool, uint32) {
	if port < 1 || port > 65535 {
		return false, 0
	}
	for _, s := range []struct {
		family               uintptr
		row, portOff, pidOff int
	}{
		{windows.AF_INET, 24, 8, 20}, {windows.AF_INET6, 56, 20, 52},
	} {
		buf := make([]byte, 4096)
		for retry := 0; retry < 8; retry++ {
			size := uint32(len(buf))
			code, _, _ := procGetExtendedTCPTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, s.family, tcpTableOwnerPidListener, 0)
			if code == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
				buf = make([]byte, int(size)+4096)
				continue
			}
			if code != 0 || size < 4 {
				break
			}
			count := binary.LittleEndian.Uint32(buf)
			rows := buf[4:size]
			for count > 0 && len(rows) >= s.row {
				if int(binary.BigEndian.Uint16(rows[s.portOff:])) == port {
					return true, binary.LittleEndian.Uint32(rows[s.pidOff:])
				}
				rows = rows[s.row:]
				count--
			}
			break
		}
	}
	return false, 0
}

var portConflictError = regexp.MustCompile(`(?i)address already in use|\bEADDRINUSE\b|\bport\s+\d+\s+(?:was |is )?already in use|bind:\s*only one usage of each socket address`)
var conflictTime = regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}\b`)
var conflictEndpoint = regexp.MustCompile(`(?i)(?:\bport\s*[:=]?\s*|\bEADDRINUSE\s*:?\s*|:)([0-9]{1,5})\b`)

// extractPortConflictHint 仅从包含端口冲突提示的同一行提取端口。
func extractPortConflictHint(logText string) int {
	for line := range strings.SplitSeq(logText, "\n") {
		if !portConflictError.MatchString(line) {
			continue
		}
		matches := conflictEndpoint.FindAllStringSubmatch(conflictTime.ReplaceAllString(line, ""), -1)
		for i := len(matches) - 1; i >= 0; i-- {
			port, _ := strconv.Atoi(matches[i][1])
			if port > 0 && port <= 65535 {
				return port
			}
		}
	}
	return 0
}

type depNode struct {
	ID        string
	DependsOn []string
}

// topoOrderNodes 每轮按声明顺序选择首个依赖已满足的节点。
func topoOrderNodes(nodes []depNode) ([]string, error) {
	pending := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		pending[n.ID] = true
	}
	order := make([]string, 0, len(nodes))
	for len(pending) > 0 {
		before := len(pending)
		var blocked string
	next:
		for _, n := range nodes {
			if !pending[n.ID] {
				continue
			}
			for _, dep := range n.DependsOn {
				if pending[dep] {
					blocked = n.ID
					continue next
				}
			}
			order = append(order, n.ID)
			delete(pending, n.ID)
			break
		}
		if len(pending) == before {
			return nil, fmt.Errorf("检测到循环依赖，无法启动 %s", blocked)
		}
	}
	return order, nil
}
