package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var secretParam = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$")

// validateHTTPS 只接受可完整展示的公网请求，禁止 URL 内嵌账号、片段或隐藏控制字符。
func (r *secretRequest) validateHTTPS() error {
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Contains(r.URL, "#") || len(r.URL) > 4096 || strings.IndexFunc(r.URL, func(c rune) bool { return c < 33 || c > 126 }) >= 0 || (u.Port() != "" && u.Port() != "443") {
		return errors.New("仅支持不含凭据的标准 HTTPS 地址（443），请编码特殊字符")
	}
	host := strings.ToLower(u.Hostname())
	if ip, e := netip.ParseAddr(host); e == nil {
		if !publicSecretIP(ip) {
			return errors.New("仅允许公网地址")
		}
	} else if !strings.Contains(host, ".") || !regexp.MustCompile("^[a-z0-9.-]+[a-z]$").MatchString(host) || strings.HasSuffix(host, ".localhost") {
		return errors.New("请提供完整公网域名")
	}
	if _, err = url.ParseQuery(u.RawQuery); err != nil {
		return errors.New("查询参数无效")
	}
	if r.Method == "" {
		r.Method = "GET"
	}
	switch r.Method {
	case "GET", "HEAD":
		if r.Body != "" {
			return errors.New("GET / HEAD 不支持请求体")
		}
	case "POST", "PUT", "PATCH", "DELETE":
		if len(r.Body) > 32768 || r.Body != "" && !json.Valid([]byte(r.Body)) {
			return errors.New("请求体应为不超过 32 KiB 的 JSON")
		}
	default:
		return errors.New("不支持该 HTTP 方法")
	}
	if r.Auth == "" {
		r.Auth = "bearer"
	}
	switch r.Auth {
	case "bearer", "x-api-key", "api-key", "x-goog-api-key", "private-token", "token":
	default:
		name, ok := strings.CutPrefix(r.Auth, "query:")
		if !ok || !secretParam.MatchString(name) || u.Query().Has(name) {
			return errors.New("不支持的认证方式或参数重复")
		}
	}
	return nil
}

// publicSecretIP 排除本地、私网、运营商共享、隧道和特殊用途地址。
func publicSecretIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.Zone() != "" {
		return false
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, cidr := range []string{"0.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3", "2001::/23", "2001:db8::/32", "2002::/16", "168.63.129.16/32"} {
		if netip.MustParsePrefix(cidr).Contains(ip) {
			return false
		}
	}
	return true
}

// dialSecret 只连接实际校验过的 IP，TLS 仍校验原始主机名。
func dialSecret(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port != "443" {
		return nil, errors.New("端口无效")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !publicSecretIP(ip) {
			continue
		}
		conn, e := (&net.Dialer{Timeout: 6 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
	}
	return nil, errors.New("目标不可用")
}

// executeHTTPS 代调只允许一次直连，不使用系统代理、重定向或共享 Cookie。
func (r *secretRequest) executeHTTPS(ctx context.Context, g secretGrant) (string, error) {
	tr := &http.Transport{DialContext: dialSecret, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r.sendHTTPS(ctx, client, g)
}

// sendHTTPS 在最后一步注入凭据，不返回含 URL 的底层错误或响应头。
func (r *secretRequest) sendHTTPS(ctx context.Context, client *http.Client, g secretGrant) (string, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, strings.NewReader(r.Body))
	if err != nil {
		return "", errors.New("请求无效")
	}
	if r.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch r.Auth {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+g.value)
	case "token":
		req.Header.Set("Authorization", "token "+g.value)
	default:
		if name, ok := strings.CutPrefix(r.Auth, "query:"); ok {
			q := req.URL.Query()
			q.Set(name, g.value)
			req.URL.RawQuery = q.Encode()
		} else {
			req.Header.Set(r.Auth, g.value)
		}
	}
	res, err := client.Do(req)
	if err != nil {
		return "", errors.New("HTTPS 请求未完成，请检查公网地址、证书或网络")
	}
	defer res.Body.Close()
	status := fmt.Sprintf("HTTP %d", res.StatusCode)
	if !g.response || res.StatusCode >= 300 && res.StatusCode < 400 {
		return status, nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(data) > 65536 {
		return status + "（正文读取失败或超过 64 KiB，已省略）", nil
	}
	body := string(data)
	for _, v := range []string{g.value, url.QueryEscape(g.value), url.PathEscape(g.value)} {
		body = strings.ReplaceAll(body, v, "[密钥已隐藏]")
	}
	return status + "\n" + body, nil
}
