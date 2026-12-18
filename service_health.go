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

// checkServiceHealth 优先探测指定的 HTTP 地址，否则检查首个监听端口。
func checkServiceHealth(ctx context.Context, info Info, healthURL string) (bool, string) {
	if info.PID <= 0 || healthURL == "" {
		detail := checkLocalService(info)
		return strings.HasSuffix(detail, " TCP 可连接"), detail
	}
	target, err := validateLoopbackHealthURL(healthURL)
	if err != nil {
		return false, err.Error()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, "无法创建健康检查请求"
	}
	// 固定连接回环地址，绕过代理和 localhost 名称解析，保留原 Host。
	address := net.JoinHostPort("127.0.0.1", req.URL.Port())
	client := http.Client{
		Timeout: 1500 * time.Millisecond,
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp4", address)
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "HTTP 健康检查请求失败"
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return true, fmt.Sprintf("HTTP %d 正常", resp.StatusCode)
	}
	return false, fmt.Sprintf("HTTP %d 异常", resp.StatusCode)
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
