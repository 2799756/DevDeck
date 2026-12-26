package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type testPushClientKeys struct {
	priv   *ecdh.PrivateKey
	p256dh string
	auth   []byte
	auth64 string
}

func newTestPushClientKeys(t *testing.T) testPushClientKeys {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, auth); err != nil {
		t.Fatal(err)
	}
	return testPushClientKeys{
		priv:   priv,
		p256dh: base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		auth:   auth,
		auth64: base64.RawURLEncoding.EncodeToString(auth),
	}
}

func testPushSubReq(endpoint string, keys testPushClientKeys, extra string) *http.Request {
	body := `{"endpoint":` + testPushJSONString(endpoint) + `,"expirationTime":null,"keys":{"p256dh":` + testPushJSONString(keys.p256dh) + `,"auth":` + testPushJSONString(keys.auth64) + `}` + extra + `}`
	return httptest.NewRequest(http.MethodPost, "https://demo.example/remote/v1/push", strings.NewReader(body))
}

func testPushJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// decryptWebPushPayload 解密 RFC 8291 (aes128gcm) 负载以验证推送明文内容。
func decryptWebPushPayload(t *testing.T, keys testPushClientKeys, body []byte) []byte {
	t.Helper()
	if len(body) < 16+4+1+65+16 {
		t.Fatalf("加密负载过短: %d", len(body))
	}
	salt := body[:16]
	keyLen := int(body[20])
	if keyLen != 65 || len(body) < 21+keyLen+16 {
		t.Fatalf("加密头格式无效: keyLen=%d total=%d", keyLen, len(body))
	}
	senderPubBytes := body[21 : 21+keyLen]
	ciphertext := body[21+keyLen:]

	senderPub, err := ecdh.P256().NewPublicKey(senderPubBytes)
	if err != nil {
		t.Fatalf("发送方公钥无效: %v", err)
	}
	sharedSecret, err := keys.priv.ECDH(senderPub)
	if err != nil {
		t.Fatalf("ECDH 计算失败: %v", err)
	}

	var prkInfo bytes.Buffer
	prkInfo.WriteString("WebPush: info\x00")
	prkInfo.Write(keys.priv.PublicKey().Bytes())
	prkInfo.Write(senderPubBytes)
	ikm, err := hkdf.Key(sha256.New, sharedSecret, keys.auth, prkInfo.String(), 32)
	if err != nil {
		t.Fatalf("HKDF IKM 失败: %v", err)
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		t.Fatalf("HKDF CEK 失败: %v", err)
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		t.Fatalf("HKDF Nonce 失败: %v", err)
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatalf("AES 失败: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("GCM 失败: %v", err)
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("解密失败: %v", err)
	}
	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatalf("缺少 RFC 8188 填充结束标记: %x", plain)
	}
	if binary.BigEndian.Uint32(body[16:20]) == 0 {
		t.Fatal("无效 record size")
	}
	return plain[:len(plain)-1]
}

// verifyVAPIDHeader 校验 VAPID Authorization 头签名及声明。
func verifyVAPIDHeader(t *testing.T, authHeader, pubKey, wantAud string) {
	t.Helper()
	if !strings.HasPrefix(authHeader, "vapid t=") {
		t.Fatalf("缺少 vapid 头: %q", authHeader)
	}
	rest := strings.TrimPrefix(authHeader, "vapid t=")
	tokenStr, kPart, ok := strings.Cut(rest, ", k=")
	if !ok || kPart != pubKey {
		t.Fatalf("VAPID 公钥不匹配: got %q want %q", kPart, pubKey)
	}
	parts := strings.Split(tokenStr, ".")
	if len(parts) != 3 {
		t.Fatalf("VAPID JWT 格式无效: %q", tokenStr)
	}
	pubBytes, err := base64.RawURLEncoding.DecodeString(pubKey)
	if err != nil || len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		t.Fatalf("VAPID 公钥解码失败: %v", err)
	}
	ecPub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(pubBytes[1:33]),
		Y:     new(big.Int).SetBytes(pubBytes[33:65]),
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("VAPID JWT 签名格式无效: %v len=%d", err, len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(ecPub, digest[:], r, s) {
		t.Fatal("VAPID JWT 验签失败")
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("VAPID claims 解码失败: %v", err)
	}
	var claims struct {
		Aud string `json:"aud"`
		Sub string `json:"sub"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatalf("VAPID claims 解析失败: %v", err)
	}
	if claims.Aud != wantAud {
		t.Fatalf("VAPID aud=%q want %q", claims.Aud, wantAud)
	}
	if claims.Sub != "mailto:"+remotePushSubscriber {
		t.Fatalf("VAPID sub=%q", claims.Sub)
	}
	if claims.Exp <= time.Now().Unix() {
		t.Fatalf("VAPID exp 已过期: %d", claims.Exp)
	}
}

func TestRemotePushZeroValueAndPublicKey(t *testing.T) {
	var p remotePush
	p.clear()
	p.update([]remoteSession{{ID: "1", Status: "已完成"}})

	k1, err := p.publicKey()
	if err != nil || k1 == "" {
		t.Fatalf("生成 VAPID 公钥失败: %q %v", k1, err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(k1)
	if err != nil {
		t.Fatalf("VAPID 公钥非 base64url: %v", err)
	}
	if _, err := ecdh.P256().NewPublicKey(raw); err != nil {
		t.Fatalf("VAPID 公钥非有效 P-256 点: %v", err)
	}
	p.clear()
	k2, err := p.publicKey()
	if err != nil || k2 != k1 {
		t.Fatalf("进程内 VAPID 公钥不稳定: %q != %q (%v)", k2, k1, err)
	}

	var other remotePush
	k3, err := other.publicKey()
	if err != nil || k3 == k1 {
		t.Fatalf("不同实例应生成独立 VAPID 密钥: %v", err)
	}
}

func TestRemotePushSubscribeValidation(t *testing.T) {
	keys := newTestPushClientKeys(t)
	validEndpoints := []struct {
		raw  string
		want string
	}{
		{"https://fcm.googleapis.com/fcm/send/token-1", "https://fcm.googleapis.com/fcm/send/token-1"},
		{"https://android.googleapis.com/gcm/send/token-2", "https://android.googleapis.com/gcm/send/token-2"},
		{"https://web.push.apple.com/Qtoken3", "https://web.push.apple.com/Qtoken3"},
		{"https://us.web.push.apple.com/Qtoken4", "https://us.web.push.apple.com/Qtoken4"},
		{"https://updates.push.services.mozilla.com/wpush/v2/token-5", "https://updates.push.services.mozilla.com/wpush/v2/token-5"},
		{"https://wns2-bl2p.notify.windows.com/w/?token=abc%2Bdef", "https://wns2-bl2p.notify.windows.com/w/?token=abc%2Bdef"},
		{"https://FCM.GOOGLEAPIS.COM:443/fcm/send/token-6", "https://fcm.googleapis.com/fcm/send/token-6"},
	}
	for _, tc := range validEndpoints {
		var p remotePush
		ctx, cancel := context.WithCancel(context.Background())
		if err := p.subscribe(ctx, testPushSubReq(tc.raw, keys, "")); err != nil {
			cancel()
			t.Fatalf("有效地址被拒 %q: %v", tc.raw, err)
		}
		if p.sub == nil || p.sub.Endpoint != tc.want {
			cancel()
			t.Fatalf("规范化地址不符: got %v want %q", p.sub, tc.want)
		}
		cancel()
	}

	// 标准 base64 带填充及数值 expirationTime 也可解析。
	var pPad remotePush
	stdBody := `{"endpoint":"https://fcm.googleapis.com/fcm/send/pad","expirationTime":1893456000000,"keys":{"p256dh":` +
		testPushJSONString(base64.StdEncoding.EncodeToString(keys.priv.PublicKey().Bytes())) + `,"auth":` +
		testPushJSONString(base64.StdEncoding.EncodeToString(keys.auth)) + `}}`
	if err := pPad.subscribe(context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(stdBody))); err != nil {
		t.Fatalf("标准 base64 订阅被拒: %v", err)
	}
	defer pPad.clear()

	invalidEndpoints := []string{
		"",
		"http://fcm.googleapis.com/fcm/send/a",
		"HTTPS://fcm.googleapis.com/fcm/send/a",
		"https://user:pass@fcm.googleapis.com/fcm/send/a",
		"https://fcm.googleapis.com/fcm/send/a#frag",
		"https://fcm.googleapis.com/fcm/send/a#",
		"https://fcm.googleapis.com:8443/fcm/send/a",
		"https://fcm.googleapis.com:/fcm/send/a",
		"https://fcm.googleapis.com",
		"https://fcm.googleapis.com/",
		"https://fcm.googleapis.com/fcm/send/a b",
		"https://evil.example\\@fcm.googleapis.com/fcm/send/a",
		"https://evil.example/push",
		"https://localhost/push",
		"https://127.0.0.1/push",
		"https://[::1]/push",
		"https://169.254.169.254/latest/meta-data",
		"https://fcm.googleapis.com.evil.example/fcm/send/a",
		"https://evil-fcm.googleapis.com/fcm/send/a",
		"https://push.apple.com/a",
		"https://notify.windows.com/w/?token=a",
		"https://push.services.mozilla.com/wpush/v2/a",
		"https://a..notify.windows.com/w/?token=a",
		"https://-bad.notify.windows.com/w/?token=a",
		"https://fcm.googleapis.com./fcm/send/a",
		"https://fcm.googleapis.com/fcm/send/" + strings.Repeat("a", 2100),
	}
	for _, ep := range invalidEndpoints {
		var p remotePush
		if err := p.subscribe(context.Background(), testPushSubReq(ep, keys, "")); err == nil {
			t.Fatalf("非法推送地址未被拒绝: %q", ep)
		}
	}

	// 非法请求体、密钥、上下文均拒绝，且不破坏已有有效订阅。
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	badReqs := []struct {
		name string
		ctx  context.Context
		req  *http.Request
	}{
		{"nilCtx", nil, testPushSubReq("https://fcm.googleapis.com/fcm/send/ok", keys, "")},
		{"canceledCtx", canceled, testPushSubReq("https://fcm.googleapis.com/fcm/send/ok", keys, "")},
		{"nilReq", context.Background(), nil},
		{"emptyBody", context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(""))},
		{"oversized", context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(strings.Repeat("a", remotePushMaxBody+1)))},
		{"unknownField", context.Background(), testPushSubReq("https://fcm.googleapis.com/fcm/send/ok", keys, `,"extra":1`)},
		{"trailingJSON", context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(`{"endpoint":"https://fcm.googleapis.com/fcm/send/ok","keys":{"p256dh":`+testPushJSONString(keys.p256dh)+`,"auth":`+testPushJSONString(keys.auth64)+`}}{}`))},
		{"badAuthLen", context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(`{"endpoint":"https://fcm.googleapis.com/fcm/send/ok","keys":{"p256dh":`+testPushJSONString(keys.p256dh)+`,"auth":"AAAA"}}`))},
		{"badP256dh", context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(`{"endpoint":"https://fcm.googleapis.com/fcm/send/ok","keys":{"p256dh":"AAAA","auth":`+testPushJSONString(keys.auth64)+`}}`))},
		{"keyWithNewline", context.Background(), httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(`{"endpoint":"https://fcm.googleapis.com/fcm/send/ok","keys":{"p256dh":`+testPushJSONString(keys.p256dh)+`,"auth":`+testPushJSONString(keys.auth64[:4]+"\n"+keys.auth64[4:])+`}}`))},
	}
	for _, tc := range badReqs {
		if err := pPad.subscribe(tc.ctx, tc.req); err == nil {
			t.Fatalf("非法订阅用例 %s 未被拒绝", tc.name)
		}
		if pPad.sub == nil || pPad.sub.Endpoint != "https://fcm.googleapis.com/fcm/send/pad" {
			t.Fatalf("非法订阅用例 %s 破坏了原有效订阅", tc.name)
		}
	}
}

func TestRemotePushUpdateTransitionsAndGenericPayload(t *testing.T) {
	keys := newTestPushClientKeys(t)
	endpoint := "https://fcm.googleapis.com/fcm/send/test-device"

	type captured struct {
		req  *http.Request
		body []byte
	}
	sent := make(chan captured, 10)
	p := remotePush{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			sent <- captured{req: r.Clone(context.Background()), body: b}
			return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	pub, err := p.publicKey()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := p.subscribe(ctx, testPushSubReq(endpoint, keys, "")); err != nil {
		t.Fatal(err)
	}

	assertNoSend := func(step string) {
		t.Helper()
		select {
		case got := <-sent:
			t.Fatalf("%s 不应发送推送，实际发送至 %s", step, got.req.URL)
		case <-time.After(60 * time.Millisecond):
		}
	}
	waitSend := func(step string) captured {
		t.Helper()
		select {
		case got := <-sent:
			return got
		case <-time.After(2 * time.Second):
			t.Fatalf("%s 未收到预期推送", step)
			return captured{}
		}
	}

	secretRow := func(id, status string) remoteSession {
		return remoteSession{
			ID:       id,
			Title:    "绝密任务标题 secret-title",
			Project:  "内部项目 secret-proj",
			Status:   status,
			Summary:  "不要泄露摘要 secret-summary",
			Messages: []remoteMessage{{Role: "assistant", Text: "绝对不能出现在推送里的正文 token=topsecret"}},
		}
	}

	// 1. 首次快照不推送，即使已含待回复/已完成/失败。
	p.update([]remoteSession{
		secretRow("1", "已完成"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "运行中"),
	})
	assertNoSend("首次快照")

	// 2. 相同状态重复快照不推送。
	p.update([]remoteSession{
		secretRow("1", "已完成"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "运行中"),
	})
	assertNoSend("重复快照")

	// 3. 变为运行中不推送。
	p.update([]remoteSession{
		secretRow("1", "运行中"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "运行中"),
	})
	assertNoSend("转为运行中")

	// 4. 运行中 -> 已完成：推送一次，校验加密明文仅为通用提醒且无任何正文。
	p.update([]remoteSession{
		secretRow("1", "已完成"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "运行中"),
	})
	got := waitSend("转为已完成")
	if got.req.Method != http.MethodPost || got.req.URL.String() != endpoint {
		t.Fatalf("请求目标异常: %s %s", got.req.Method, got.req.URL)
	}
	if got.req.Header.Get("Content-Encoding") != "aes128gcm" || got.req.Header.Get("Topic") != remotePushTopic {
		t.Fatalf("推送请求头异常: %v", got.req.Header)
	}
	verifyVAPIDHeader(t, got.req.Header.Get("Authorization"), pub, "https://fcm.googleapis.com")
	plain := decryptWebPushPayload(t, keys, got.body)
	var msg struct {
		Title  string `json:"title"`
		Body   string `json:"body"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(plain, &msg); err != nil {
		t.Fatalf("解密负载非 JSON: %q %v", plain, err)
	}
	if msg.Title != "Orvix" || msg.Status != "已完成" || msg.Body == "" {
		t.Fatalf("推送内容异常: %+v", msg)
	}
	for _, leak := range []string{"secret", "绝密", "内部项目", "正文", "topsecret", "摘要"} {
		if strings.Contains(string(plain), leak) {
			t.Fatalf("推送明文泄露敏感信息 %q: %s", leak, plain)
		}
	}

	// 5. 再次推送同一状态不重复。
	p.update([]remoteSession{
		secretRow("1", "已完成"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "运行中"),
	})
	assertNoSend("完成后重复")

	// 6. 运行中 -> 失败。
	p.update([]remoteSession{
		secretRow("1", "已完成"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "失败"),
	})
	gotFail := waitSend("转为失败")
	plainFail := decryptWebPushPayload(t, keys, gotFail.body)
	if !strings.Contains(string(plainFail), `"status":"失败"`) {
		t.Fatalf("失败提醒内容异常: %s", plainFail)
	}

	// 7. 同一次更新内同时出现已完成和待回复，仅发送一次且优先待回复。
	p.update([]remoteSession{
		secretRow("1", "运行中"),
		secretRow("2", "运行中"),
		secretRow("3", "失败"),
		secretRow("4", "失败"),
	})
	assertNoSend("准备并发变更")
	p.update([]remoteSession{
		secretRow("1", "已完成"),
		secretRow("2", "待回复"),
		secretRow("3", "失败"),
		secretRow("4", "失败"),
	})
	gotReply := waitSend("同时变更为待回复与已完成")
	plainReply := decryptWebPushPayload(t, keys, gotReply.body)
	if !strings.Contains(string(plainReply), `"status":"待回复"`) {
		t.Fatalf("待回复优先级异常: %s", plainReply)
	}
	assertNoSend("同批变更仅一次")
}

func TestRemotePushNonBlockingAndCoalescing(t *testing.T) {
	keys := newTestPushClientKeys(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var payloads [][]byte
	var mu sync.Mutex
	done := make(chan struct{}, 4)

	p := remotePush{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			started <- struct{}{}
			<-release
			mu.Lock()
			payloads = append(payloads, b)
			mu.Unlock()
			done <- struct{}{}
			return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := p.subscribe(ctx, testPushSubReq("https://fcm.googleapis.com/fcm/send/nonblock", keys, "")); err != nil {
		t.Fatal(err)
	}
	p.update([]remoteSession{{ID: "1", Status: "运行中"}, {ID: "2", Status: "运行中"}, {ID: "3", Status: "运行中"}})

	t0 := time.Now()
	p.update([]remoteSession{{ID: "1", Status: "已完成"}, {ID: "2", Status: "运行中"}, {ID: "3", Status: "运行中"}})
	if time.Since(t0) > 100*time.Millisecond {
		t.Fatal("update 阻塞等待了网络传输")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("未启动异步推送")
	}

	// 首条在途时连续状态变更不阻塞，且合并为一次更高优先级的待回复提醒。
	p.update([]remoteSession{{ID: "1", Status: "已完成"}, {ID: "2", Status: "失败"}, {ID: "3", Status: "运行中"}})
	p.update([]remoteSession{{ID: "1", Status: "已完成"}, {ID: "2", Status: "失败"}, {ID: "3", Status: "待回复"}})
	close(release)

	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("仅收到 %d 条推送，期望 2 条", i)
		}
	}
	select {
	case <-done:
		t.Fatal("在途合并失效，发送了多余推送")
	case <-time.After(60 * time.Millisecond):
	}
	mu.Lock()
	defer mu.Unlock()
	first := string(decryptWebPushPayload(t, keys, payloads[0]))
	second := string(decryptWebPushPayload(t, keys, payloads[1]))
	if !strings.Contains(first, `"status":"已完成"`) || !strings.Contains(second, `"status":"待回复"`) {
		t.Fatalf("合并后推送顺序或优先级异常: first=%s second=%s", first, second)
	}
}

func TestRemotePushRedirectBlocked(t *testing.T) {
	keys := newTestPushClientKeys(t)
	var calls atomic.Int32
	done := make(chan struct{}, 2)

	p := remotePush{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			select {
			case done <- struct{}{}:
			default:
			}
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"http://127.0.0.1:17836/api/command"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := p.subscribe(ctx, testPushSubReq("https://fcm.googleapis.com/fcm/send/redir", keys, "")); err != nil {
		t.Fatal(err)
	}
	p.update([]remoteSession{{ID: "1", Status: "运行中"}})
	p.update([]remoteSession{{ID: "1", Status: "已完成"}})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("未触发推送请求")
	}
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("重定向被跟随，请求次数=%d", got)
	}
}

func TestRemotePushSSRFDialer(t *testing.T) {
	blockedIPs := [][]string{
		{"127.0.0.1"},
		{"10.0.0.1"},
		{"172.16.0.1"},
		{"192.168.1.1"},
		{"100.64.0.1"},
		{"100.100.100.100"},
		{"169.254.169.254"},
		{"0.0.0.0"},
		{"224.0.0.1"},
		{"240.0.0.1"},
		{"198.18.0.1"},
		{"::1"},
		{"::"},
		{"fc00::1"},
		{"fd7a:115c:a1e0::1"},
		{"fe80::1"},
		{"ff02::1"},
		{"2001:db8::1"},
		{"64:ff9b::127.0.0.1"},
		{"::ffff:127.0.0.1"},
		{"::ffff:10.0.0.1"},
		{"::ffff:100.64.0.1"},
		{"::ffff:169.254.169.254"},
		{"142.250.190.46", "127.0.0.1"},
	}
	for _, list := range blockedIPs {
		var dialed bool
		d := remotePushDialer{
			lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
				out := make([]netip.Addr, len(list))
				for i, s := range list {
					out[i] = netip.MustParseAddr(s)
				}
				return out, nil
			},
			dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dialed = true
				return nil, errors.New("should not dial")
			},
		}
		if _, err := d.dialContext(context.Background(), "tcp", "fcm.googleapis.com:443"); err == nil || dialed {
			t.Fatalf("非公网地址 %v 未被拦截: err=%v dialed=%v", list, err, dialed)
		}
	}

	// 非法协议、端口与域名在 DNS 解析前即拒绝。
	for _, tc := range []struct{ network, addr string }{
		{"udp", "fcm.googleapis.com:443"},
		{"tcp", "fcm.googleapis.com:8443"},
		{"tcp", "evil.example:443"},
		{"tcp", "127.0.0.1:443"},
	} {
		var lookedUp, dialed bool
		d := remotePushDialer{
			lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
				lookedUp = true
				return []netip.Addr{netip.MustParseAddr("142.250.190.46")}, nil
			},
			dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dialed = true
				return nil, errors.New("should not dial")
			},
		}
		if _, err := d.dialContext(context.Background(), tc.network, tc.addr); err == nil || lookedUp || dialed {
			t.Fatalf("非法拨号 %s %s 未被拒绝: err=%v lookup=%v dial=%v", tc.network, tc.addr, err, lookedUp, dialed)
		}
	}

	// 公网解析结果应直接按校验后的 IP 拨号，杜绝 DNS 重绑定。
	for _, ipStr := range []string{"142.250.190.46", "2607:f8b0:4005:80b::200a", "2001:4860:4860::8888"} {
		var gotAddr string
		c1, c2 := net.Pipe()
		d := remotePushDialer{
			lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(ipStr)}, nil
			},
			dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				gotAddr = address
				return c1, nil
			},
		}
		conn, err := d.dialContext(context.Background(), "tcp", "web.push.apple.com:443")
		if err != nil {
			c1.Close()
			c2.Close()
			t.Fatalf("公网地址 %s 拨号失败: %v", ipStr, err)
		}
		conn.Close()
		c2.Close()
		want := net.JoinHostPort(ipStr, "443")
		if gotAddr != want {
			t.Fatalf("未按固定 IP 拨号: got %q want %q", gotAddr, want)
		}
	}
}

func TestRemotePushRevocationAndInvalidation(t *testing.T) {
	keys := newTestPushClientKeys(t)

	// 1. 绑定 ctx 取消时立即中止在途请求并撤权清理。
	t.Run("ctxCancel", func(t *testing.T) {
		inFlight := make(chan struct{}, 1)
		aborted := make(chan struct{}, 1)
		var calls atomic.Int32
		p := remotePush{
			transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				inFlight <- struct{}{}
				<-r.Context().Done()
				aborted <- struct{}{}
				return nil, r.Context().Err()
			}),
		}
		ctx, cancel := context.WithCancel(context.Background())
		if err := p.subscribe(ctx, testPushSubReq("https://fcm.googleapis.com/fcm/send/revoke", keys, "")); err != nil {
			t.Fatal(err)
		}
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "已完成"}})
		select {
		case <-inFlight:
		case <-time.After(time.Second):
			t.Fatal("未进入在途推送")
		}
		cancel()
		select {
		case <-aborted:
		case <-time.After(time.Second):
			t.Fatal("撤权未中止在途推送")
		}
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			p.mu.Lock()
			cleared := p.sub == nil
			p.mu.Unlock()
			if cleared {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		p.mu.Lock()
		if p.sub != nil {
			p.mu.Unlock()
			t.Fatal("撤权后未清理订阅")
		}
		p.mu.Unlock()
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "失败"}})
		time.Sleep(60 * time.Millisecond)
		if calls.Load() != 1 {
			t.Fatalf("撤权后仍继续发送推送: calls=%d", calls.Load())
		}
	})

	// 2. 服务端返回 404/410/401/403 时自动撤销订阅；429/503 不撤销。
	for _, code := range []int{http.StatusNotFound, http.StatusGone, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run("invalidate_"+http.StatusText(code), func(t *testing.T) {
			var calls atomic.Int32
			done := make(chan struct{}, 2)
			p := remotePush{
				transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					done <- struct{}{}
					return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}, nil
				}),
			}
			if err := p.subscribe(context.Background(), testPushSubReq("https://updates.push.services.mozilla.com/wpush/v2/gone", keys, "")); err != nil {
				t.Fatal(err)
			}
			p.update([]remoteSession{{ID: "1", Status: "运行中"}})
			p.update([]remoteSession{{ID: "1", Status: "已完成"}})
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("未执行推送")
			}
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				p.mu.Lock()
				cleared := p.sub == nil
				p.mu.Unlock()
				if cleared {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			p.mu.Lock()
			if p.sub != nil {
				p.mu.Unlock()
				t.Fatalf("状态码 %d 未撤销订阅", code)
			}
			p.mu.Unlock()
			p.update([]remoteSession{{ID: "1", Status: "运行中"}})
			p.update([]remoteSession{{ID: "1", Status: "失败"}})
			time.Sleep(50 * time.Millisecond)
			if calls.Load() != 1 {
				t.Fatalf("订阅失效后仍继续推送: calls=%d", calls.Load())
			}
		})
	}

	t.Run("transientErrorKeepsSub", func(t *testing.T) {
		var calls atomic.Int32
		done := make(chan struct{}, 4)
		p := remotePush{
			transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				done <- struct{}{}
				code := http.StatusServiceUnavailable
				if n > 1 {
					code = http.StatusCreated
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}, nil
			}),
		}
		defer p.clear()
		if err := p.subscribe(context.Background(), testPushSubReq("https://web.push.apple.com/Qkeep", keys, "")); err != nil {
			t.Fatal(err)
		}
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "已完成"}})
		<-done
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "失败"}})
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("临时 503 错误误撤销了订阅")
		}
		if calls.Load() != 2 {
			t.Fatalf("预期 2 次请求，实际 %d", calls.Load())
		}
	})

	// 3. 旧订阅的迟到 410 不得误撤销新订阅。
	t.Run("staleInvalidationDoesNotClearNewSub", func(t *testing.T) {
		inFlight := make(chan struct{}, 1)
		release := make(chan struct{})
		secondDone := make(chan string, 1)
		p := remotePush{
			transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/old") {
					inFlight <- struct{}{}
					<-release
					return &http.Response{StatusCode: http.StatusGone, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				secondDone <- r.URL.String()
				return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(""))}, nil
			}),
		}
		defer p.clear()
		if err := p.subscribe(context.Background(), testPushSubReq("https://fcm.googleapis.com/fcm/send/old", keys, "")); err != nil {
			t.Fatal(err)
		}
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "已完成"}})
		<-inFlight
		if err := p.subscribe(context.Background(), testPushSubReq("https://fcm.googleapis.com/fcm/send/new", keys, "")); err != nil {
			t.Fatal(err)
		}
		close(release)
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "待回复"}})
		select {
		case got := <-secondDone:
			if got != "https://fcm.googleapis.com/fcm/send/new" {
				t.Fatalf("新订阅目标异常: %q", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("旧订阅 410 误撤销了新订阅")
		}
	})

	// 4. clear() 后重新订阅，首次快照再次作为基线不误报。
	t.Run("clearAndResubscribe", func(t *testing.T) {
		sent := make(chan struct{}, 4)
		p := remotePush{
			transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				sent <- struct{}{}
				return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(""))}, nil
			}),
		}
		defer p.clear()
		if err := p.subscribe(context.Background(), testPushSubReq("https://fcm.googleapis.com/fcm/send/first", keys, "")); err != nil {
			t.Fatal(err)
		}
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.clear()
		if err := p.subscribe(context.Background(), testPushSubReq("https://fcm.googleapis.com/fcm/send/second", keys, "")); err != nil {
			t.Fatal(err)
		}
		p.update([]remoteSession{{ID: "1", Status: "已完成"}})
		select {
		case <-sent:
			t.Fatal("clear 重订后的首次快照不应发送推送")
		case <-time.After(60 * time.Millisecond):
		}
		p.update([]remoteSession{{ID: "1", Status: "运行中"}})
		p.update([]remoteSession{{ID: "1", Status: "待回复"}})
		select {
		case <-sent:
		case <-time.After(2 * time.Second):
			t.Fatal("重订后的新状态变更未推送")
		}
	})
}

func TestRemotePushUpdateBeforeSubscribeAndConcurrency(t *testing.T) {
	keys := newTestPushClientKeys(t)
	var sent atomic.Int32
	gotSend := make(chan struct{}, 8)
	p := remotePush{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)
			select {
			case gotSend <- struct{}{}:
			default:
			}
			return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	defer p.clear()

	// 订阅前的变更不发送推送，但更新状态基线。
	p.update([]remoteSession{{ID: "1", Status: "运行中"}, {ID: "2", Status: "运行中"}})
	p.update([]remoteSession{{ID: "1", Status: "已完成"}, {ID: "2", Status: "运行中"}})
	time.Sleep(50 * time.Millisecond)
	if sent.Load() != 0 {
		t.Fatalf("未订阅时发送了推送: %d", sent.Load())
	}

	if err := p.subscribe(context.Background(), testPushSubReq("https://fcm.googleapis.com/fcm/send/pre", keys, "")); err != nil {
		t.Fatal(err)
	}
	// 订阅后重复同一状态不误报。
	p.update([]remoteSession{{ID: "1", Status: "已完成"}, {ID: "2", Status: "运行中"}})
	select {
	case <-gotSend:
		t.Fatal("订阅后未变化状态不应发送推送")
	case <-time.After(50 * time.Millisecond):
	}
	// 订阅后运行中 -> 已完成应发送一次。
	p.update([]remoteSession{{ID: "1", Status: "已完成"}, {ID: "2", Status: "已完成"}})
	select {
	case <-gotSend:
	case <-time.After(2 * time.Second):
		t.Fatal("订阅后状态变更未发送推送")
	}

	// 并发调用 publicKey / subscribe / update / clear 不得死锁或崩溃。
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := p.publicKey(); err != nil {
					t.Errorf("publicKey 失败: %v", err)
					return
				}
				switch (id + j) % 4 {
				case 0:
					ctx, cancel := context.WithCancel(context.Background())
					_ = p.subscribe(ctx, testPushSubReq("https://fcm.googleapis.com/fcm/send/conc", keys, ""))
					cancel()
				case 1:
					p.update([]remoteSession{{ID: "c", Status: "运行中"}})
				case 2:
					p.update([]remoteSession{{ID: "c", Status: "待回复"}})
				case 3:
					p.clear()
				}
			}
		}(i)
	}
	wg.Wait()
	p.clear()
}
