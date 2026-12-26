package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	remotePushMaxBody        = 4096
	remotePushMaxEndpointLen = 2048
	remotePushTimeout        = 15 * time.Second
	remotePushTTL            = 1800
	remotePushTopic          = "orvix-remote"
	remotePushSubscriber     = "noreply@orvix.invalid"
)

var (
	errRemotePushRedirect      = errors.New("推送请求禁止重定向")
	remotePushDefaultTransport = newRemotePushTransport(remotePushDialer{})
	remotePushBlockedPrefixes  = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}
)

// remotePush 管理单设备的进程内 Web Push 订阅与通用状态提醒，零值可用。
type remotePush struct {
	mu           sync.Mutex
	vapidPrivate string
	vapidPublic  string
	gen          uint64
	sub          *webpush.Subscription
	subCtx       context.Context
	subCancel    context.CancelFunc
	stopWatch    func() bool
	seen         map[string]string
	primed       bool
	sending      bool
	pending      string
	transport    http.RoundTripper
	timeout      time.Duration
}

type remotePushDialer struct {
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	dial   func(ctx context.Context, network, address string) (net.Conn, error)
}

func newRemotePushTransport(d remotePushDialer) *http.Transport {
	if d.lookup == nil {
		d.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if d.dial == nil {
		base := &net.Dialer{Timeout: 5 * time.Second}
		d.dial = base.DialContext
	}
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           d.dialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

func (d remotePushDialer) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, errors.New("不支持的推送传输协议")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("推送目标地址无效")
	}
	host = strings.ToLower(host)
	if port != "443" || !isAllowedPushHost(host) {
		return nil, errors.New("禁止连接未授权的推送地址")
	}
	addrs, err := d.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errors.New("推送域名未解析到可用地址")
	}
	validated := make([]netip.Addr, 0, len(addrs))
	for _, addr := range addrs {
		if !isPublicPushIP(addr) {
			return nil, errors.New("禁止连接非公网推送地址")
		}
		validated = append(validated, addr.Unmap())
	}
	var lastErr error
	for _, addr := range validated {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := d.dial(ctx, network, net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("无法连接推送服务")
	}
	return nil, lastErr
}

func rejectRemotePushRedirect(*http.Request, []*http.Request) error {
	return errRemotePushRedirect
}

func isPublicPushIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, prefix := range remotePushBlockedPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func isValidDNSName(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
			if !alnum && !(c == '-' && i > 0 && i < len(label)-1) {
				return false
			}
		}
	}
	return true
}

func isAllowedPushHost(host string) bool {
	if host == "" || strings.HasSuffix(host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	if !isValidDNSName(host) {
		return false
	}
	switch host {
	case "fcm.googleapis.com", "android.googleapis.com", "web.push.apple.com", "updates.push.services.mozilla.com":
		return true
	}
	for _, suffix := range []string{".push.apple.com", ".notify.windows.com", ".push.services.mozilla.com"} {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

func validateRemotePushEndpoint(raw string) (string, error) {
	if raw == "" || len(raw) > remotePushMaxEndpointLen {
		return "", errors.New("推送地址长度无效")
	}
	if !strings.HasPrefix(raw, "https://") || strings.Contains(raw, "#") {
		return "", errors.New("推送地址必须为有效的 HTTPS 地址")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f || raw[i] == '\\' {
			return "", errors.New("推送地址包含非法字符")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return "", errors.New("推送地址必须为有效的 HTTPS 地址")
	}
	if strings.Contains(u.Host, "%") {
		return "", errors.New("推送主机无效")
	}
	port := u.Port()
	if port != "" && port != "443" {
		return "", errors.New("推送地址仅允许默认 HTTPS 端口")
	}
	if port == "" && strings.Contains(u.Host, ":") {
		return "", errors.New("推送端口无效")
	}
	host := strings.ToLower(u.Hostname())
	if !isAllowedPushHost(host) {
		return "", errors.New("不支持的浏览器推送服务域名")
	}
	if u.Path == "" || u.Path == "/" {
		return "", errors.New("推送地址缺少订阅路径")
	}
	u.Host = host
	return u.String(), nil
}

func decodeRemotePushKey(raw string) ([]byte, error) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return nil, errors.New("推送密钥无效")
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(raw); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("推送密钥编码无效")
}

func remotePushPriority(status string) int {
	switch status {
	case "已完成":
		return 1
	case "失败":
		return 2
	case "待回复":
		return 3
	default:
		return 0
	}
}

func remotePushMessage(status string) ([]byte, error) {
	var body string
	switch status {
	case "待回复":
		body = "有任务待回复"
	case "已完成":
		body = "有任务已完成"
	case "失败":
		body = "有任务失败"
	default:
		return nil, errors.New("无需推送的状态")
	}
	return json.Marshal(struct {
		Title  string `json:"title"`
		Body   string `json:"body"`
		Status string `json:"status"`
	}{
		Title:  "Orvix",
		Body:   body,
		Status: status,
	})
}

func (p *remotePush) ensureKeysLocked() error {
	if p.vapidPublic != "" && p.vapidPrivate != "" {
		return nil
	}
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return err
	}
	p.vapidPrivate = priv
	p.vapidPublic = pub
	return nil
}

func (p *remotePush) publicKey() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureKeysLocked(); err != nil {
		return "", err
	}
	return p.vapidPublic, nil
}

func (p *remotePush) subscribe(ctx context.Context, r *http.Request) error {
	if ctx == nil {
		return errors.New("推送授权上下文无效")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil || r.Body == nil {
		return errors.New("推送订阅请求为空")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, remotePushMaxBody+1))
	if err != nil {
		return errors.New("读取推送订阅失败")
	}
	if len(raw) == 0 || len(raw) > remotePushMaxBody {
		return errors.New("推送订阅内容大小无效")
	}
	var payload struct {
		Endpoint       string   `json:"endpoint"`
		ExpirationTime *float64 `json:"expirationTime"`
		Keys           struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return errors.New("推送订阅格式无效")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("推送订阅包含多余内容")
	}
	endpoint, err := validateRemotePushEndpoint(payload.Endpoint)
	if err != nil {
		return err
	}
	dh, err := decodeRemotePushKey(payload.Keys.P256dh)
	if err != nil {
		return errors.New("推送公钥无效")
	}
	if _, err := ecdh.P256().NewPublicKey(dh); err != nil {
		return errors.New("推送公钥曲线无效")
	}
	auth, err := decodeRemotePushKey(payload.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return errors.New("推送认证密钥无效")
	}
	sub := &webpush.Subscription{
		Endpoint: endpoint,
		Keys: webpush.Keys{
			P256dh: base64.RawURLEncoding.EncodeToString(dh),
			Auth:   base64.RawURLEncoding.EncodeToString(auth),
		},
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.ensureKeysLocked(); err != nil {
		return err
	}
	if p.stopWatch != nil {
		p.stopWatch()
		p.stopWatch = nil
	}
	if p.subCancel != nil {
		p.subCancel()
		p.subCancel = nil
	}
	p.gen++
	gen := p.gen
	subCtx, subCancel := context.WithCancel(ctx)
	p.sub = sub
	p.subCtx = subCtx
	p.subCancel = subCancel
	p.pending = ""
	p.stopWatch = context.AfterFunc(ctx, func() {
		p.clearGen(gen)
	})
	return nil
}

func (p *remotePush) clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearLocked()
}

func (p *remotePush) clearGen(gen uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gen != gen {
		return
	}
	p.clearLocked()
}

func (p *remotePush) clearLocked() {
	p.gen++
	if p.stopWatch != nil {
		p.stopWatch()
		p.stopWatch = nil
	}
	if p.subCancel != nil {
		p.subCancel()
		p.subCancel = nil
	}
	p.subCtx = nil
	p.sub = nil
	p.pending = ""
	p.seen = nil
	p.primed = false
}

func (p *remotePush) update(rows []remoteSession) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := make(map[string]string, len(rows))
	var trigger string
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		next[row.ID] = row.Status
		if !p.primed {
			continue
		}
		if prev := p.seen[row.ID]; prev != row.Status && remotePushPriority(row.Status) > remotePushPriority(trigger) {
			trigger = row.Status
		}
	}
	p.seen = next
	if !p.primed {
		p.primed = true
		return
	}
	if trigger == "" || p.sub == nil || p.subCtx == nil || p.subCtx.Err() != nil {
		return
	}
	if remotePushPriority(trigger) > remotePushPriority(p.pending) {
		p.pending = trigger
	}
	if p.sending {
		return
	}
	p.sending = true
	go p.drain()
}

func (p *remotePush) httpClientLocked(timeout time.Duration) *http.Client {
	tr := p.transport
	if tr == nil {
		tr = remotePushDefaultTransport
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: rejectRemotePushRedirect,
	}
}

func (p *remotePush) drain() {
	for {
		p.mu.Lock()
		status := p.pending
		p.pending = ""
		if status == "" || p.sub == nil || p.subCtx == nil || p.subCtx.Err() != nil {
			p.sending = false
			p.mu.Unlock()
			return
		}
		gen := p.gen
		sub := *p.sub
		ctx := p.subCtx
		pub := p.vapidPublic
		priv := p.vapidPrivate
		timeout := p.timeout
		if timeout <= 0 {
			timeout = remotePushTimeout
		}
		client := p.httpClientLocked(timeout)
		p.mu.Unlock()

		if p.sendOne(ctx, client, timeout, &sub, pub, priv, status) {
			p.clearGen(gen)
		}
	}
}

func (p *remotePush) sendOne(ctx context.Context, client *http.Client, timeout time.Duration, sub *webpush.Subscription, pub, priv, status string) bool {
	if ctx.Err() != nil {
		return false
	}
	if _, err := validateRemotePushEndpoint(sub.Endpoint); err != nil {
		return true
	}
	payload, err := remotePushMessage(status)
	if err != nil {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := webpush.SendNotificationWithContext(reqCtx, payload, sub, &webpush.Options{
		HTTPClient:      client,
		Subscriber:      remotePushSubscriber,
		Topic:           remotePushTopic,
		TTL:             remotePushTTL,
		Urgency:         webpush.UrgencyNormal,
		VAPIDPublicKey:  pub,
		VAPIDPrivateKey: priv,
	})
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	if err != nil || resp == nil {
		return false
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}
