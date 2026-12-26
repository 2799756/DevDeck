package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type remoteRoute struct {
	Mode   string `json:"mode"`
	Origin string `json:"origin"`
	Label  string `json:"label"`
}

func tailscaleOutput(args ...string) ([]byte, error) {
	// 仅调用受信安装目录中的程序，不从项目目录或 PATH 加载同名程序。
	path := filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale.exe")
	if !filepath.IsAbs(path) {
		return nil, errors.New("未找到 Tailscale")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	hideGit(cmd)
	return cmd.Output()
}

func remoteRoutes(port int) []remoteRoute {
	routes := []remoteRoute{}
	data, err := tailscaleOutput("status", "--json")
	var state struct {
		BackendState string
		Self         struct{ DNSName string }
	}
	if err == nil && json.Unmarshal(data, &state) == nil && state.BackendState == "Running" {
		host := strings.TrimSuffix(state.Self.DNSName, ".")
		if isValidDNSName(host) && strings.HasSuffix(host, ".ts.net") {
			routes = append(routes, remoteRoute{"tailscale", "https://" + net.JoinHostPort(host, strconv.Itoa(port)), "Tailscale · " + host})
		}
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.To4() != nil && ip.IsPrivate() {
				routes = append(routes, remoteRoute{"lan", "https://" + net.JoinHostPort(ip.String(), strconv.Itoa(port)), iface.Name + " · " + ip.String()})
			}
		}
	}
	return routes
}

type remoteTLS struct{ Cert, Key []byte }

func (pair *remoteTLS) config(ip net.IP) (*tls.Config, string, error) {
	if len(pair.Cert) == 0 {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, "", err
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if err != nil {
			return nil, "", err
		}
		now := time.Now()
		template := &x509.Certificate{SerialNumber: serial, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour), IPAddresses: []net.IP{ip}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		pair.Cert, err = x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			return nil, "", err
		}
		pair.Key, err = x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, "", err
		}
	}
	key, err := x509.ParseECPrivateKey(pair.Key)
	if err != nil {
		return nil, "", err
	}
	cert, err := x509.ParseCertificate(pair.Cert)
	if err != nil || cert.VerifyHostname(ip.String()) != nil || !time.Now().Before(cert.NotAfter) {
		return nil, "", errors.New("局域网证书已失效，请重新配对")
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{pair.Cert}, PrivateKey: key}}}, fmt.Sprintf("%X", sha256.Sum256(pair.Cert)), nil
}

// Tailscale 只管理独占端口，已有代理、其他路径和公网 Funnel 均不能覆盖。
func tailscaleProxyState(host string, port int) (bool, error) {
	data, err := tailscaleOutput("serve", "status", "--json")
	if err != nil {
		return false, errors.New("无法读取 Tailscale Serve 配置")
	}
	return checkTailscaleProxy(data, host, port)
}
func checkTailscaleProxy(data []byte, host string, port int) (bool, error) {
	var cfg struct {
		TCP map[string]json.RawMessage
		Web map[string]struct {
			Handlers map[string]struct{ Proxy string }
		}
		AllowFunnel map[string]bool
	}
	if json.Unmarshal(data, &cfg) != nil || !strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
		return false, errors.New("无法读取 Tailscale Serve 配置")
	}
	n := strconv.Itoa(port)
	if !cfg.AllowFunnel[host] {
		if web, ok := cfg.Web[host]; ok {
			if len(web.Handlers) == 1 && web.Handlers["/"].Proxy == "http://127.0.0.1:"+n {
				return true, nil
			}
		} else if cfg.TCP[n] == nil {
			return false, nil
		}
	}
	return false, errors.New("Tailscale 端口已被其他服务占用，请更换端口")
}

func (e *remoteEndpoint) setupProxy() error {
	exists, err := tailscaleProxyState(e.host, e.port)
	if err != nil || exists {
		return err
	}
	n := strconv.Itoa(e.port)
	if _, err = tailscaleOutput("serve", "--bg", "--yes", "--https="+n, "http://127.0.0.1:"+n); err != nil {
		return errors.New("无法开启 Tailscale Serve，请检查 Tailscale 登录及 HTTPS 授权")
	}
	e.ownsProxy = true
	if ok, err := tailscaleProxyState(e.host, e.port); err != nil || !ok {
		e.releaseProxy()
		return errors.New("无法确认 Tailscale 代理状态，请检查 Serve 设置")
	}
	return nil
}

func (e *remoteEndpoint) releaseProxy() {
	if !e.ownsProxy {
		return
	}
	if ok, err := tailscaleProxyState(e.host, e.port); err != nil {
		warn(err)
	} else if ok {
		if _, err = tailscaleOutput("serve", "--https="+strconv.Itoa(e.port), "--set-path=/", "off"); err != nil {
			warn(errors.New("清理 Orvix 的 Tailscale Serve 代理失败"))
		}
	}
}
