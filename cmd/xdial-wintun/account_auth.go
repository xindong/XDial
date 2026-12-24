package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"

	"github.com/kafeifei/xdial/core/engine"
	"sslcon/auth"
	"sslcon/base"
	"sslcon/session"
	"sslcon/vpn"
)

const (
	loginRejected     = "认证未通过或服务器要求额外验证。没有重试。"
	loginCert         = "无法验证服务器证书，未提交账号密码。"
	loginUnavailable  = "无法连接服务器或不支持该登录方式。请核对地址和端口。"
	loginConnected    = "隧道已连接。点“打开 Edge”，在新窗口输入 HTTPS 网址。关闭本窗口即断开。"
	loginTunnelFailed = "账号验证通过，但隧道未建立。请检查网关的隧道权限。"
	loginNoDNS        = "网关未提供可用的 IPv4 DNS，已断开隧道。"
)

type webSession struct {
	prober        outboundProber
	systemPlan    *systemPlan
	systemDNS     *systemDNSStats
	cleanupFailed func() bool
	stopCause     func() error
	stats         func() engine.VPNBridgeStats
	route         webRoute
	done          <-chan struct{}
	close         func()
}
type loginResult struct {
	issue   *systemPlanIssue
	status  string
	session *webSession
}

var accountOwner sync.Mutex
var accountInit sync.Once

// Continue on the authenticated TLS stream, never replay the password.
// sslcon owns one transport per process. Keep ownership through teardown.
func connectAccount(ctx context.Context, server, user, password string) loginResult {
	return connectTunnel(ctx, server, user, password, nil)
}

type systemOpener func(context.Context, *session.ConnSession, netip.Addr) loginResult

func connectTunnel(ctx context.Context, server, user, password string, open systemOpener) loginResult {
	host, addr, ok := loginEndpoint(server)
	if !ok || strings.TrimSpace(user) == "" || password == "" || ctx.Err() != nil || !accountOwner.TryLock() {
		return loginResult{status: loginUnavailable}
	}
	connected := false
	defer func() {
		if !connected {
			accountOwner.Unlock()
		}
	}()
	if base.Cfg.InsecureSkipVerify || auth.Conn != nil || session.Sess.CSess != nil {
		return loginResult{status: loginUnavailable}
	}
	accountInit.Do(func() {
		engine.SetClientIdentity(wireClientVersion(), "Windows", "", engine.DeviceDesktop)
		base.Cfg = &base.ClientConfig{NoTUN: true, NoDTLS: true, LogLevel: "Fatal"}
		engine.ApplyAnyConnectCompatibility(base.Cfg)
		base.Cfg.SetXDialForceDPD(5)
		base.InitLog()
	})
	if err := engine.ApplyAnyConnectIdentity(base.Cfg, false); err != nil {
		return loginResult{status: loginUnavailable}
	}
	original := auth.Prof
	p := &auth.Profile{StrictLogin: true, Scheme: "https://", Host: server, HostWithPort: addr, DialHostWithPort: addr, TLSServerName: host, ComputerName: original.ComputerName, DeviceType: original.DeviceType, PlatformVersion: original.PlatformVersion, UniqueId: original.UniqueId}
	auth.Prof = p
	defer func() {
		if !connected {
			auth.AbortHandshake()
		}
		p.Username, p.Password = "", ""
		auth.Conn, auth.BufR = nil, nil
		auth.WebVpnCookie, session.Sess.SessionToken = "", ""
		auth.Prof = original
	}()
	if err := auth.DialContextForAuth(ctx); err != nil {
		var cert *tls.CertificateVerificationError
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &cert) || errors.As(err, &unknown) {
			return loginResult{status: loginCert}
		}
		return loginResult{status: loginUnavailable}
	}
	if ctx.Err() != nil {
		return loginResult{}
	}
	transport := auth.Conn
	// Use the actual TLS route, including on-link, PPP and WWAN paths.
	*base.LocalInterface = transportInterface(transport.LocalAddr())
	cancelIO := context.AfterFunc(ctx, func() { transport.NetConn().Close() })
	defer cancelIO()
	if err := auth.InitAuthOnConnection(); err != nil || ctx.Err() != nil {
		return loginResult{status: loginUnavailable}
	}
	p.Username, p.Password = user, password
	if auth.PasswordAuth() != nil || session.Sess.SessionToken == "" {
		return loginResult{status: loginRejected}
	}
	p.Username, p.Password = "", ""
	if ctx.Err() != nil || !base.Cfg.NoTUN || vpn.SetupTunnel() != nil {
		return loginResult{status: loginTunnelFailed}
	}
	sess := session.Sess.CSess
	if sess == nil {
		return loginResult{status: loginTunnelFailed}
	}
	if open != nil {
		peer, ok := transport.RemoteAddr().(*net.TCPAddr)
		if !ok || ctx.Err() != nil {
			sess.Close()
			return loginResult{status: loginTunnelFailed}
		}
		result := open(ctx, sess, peer.AddrPort().Addr().Unmap())
		if result.session == nil {
			sess.Close()
			return result
		}
		closeSystem := result.session.close
		result.session.close = sync.OnceFunc(func() { closeSystem(); sess.Close(); transport.NetConn().Close(); accountOwner.Unlock() })
		connected = true
		return result
	}
	var servers []netip.Addr
	for _, value := range sess.DNS {
		if ip, err := netip.ParseAddr(value); err == nil && ip.Is4() && ip.IsGlobalUnicast() {
			servers = append(servers, ip)
		}
	}
	if len(servers) == 0 {
		sess.Close()
		return loginResult{status: loginNoDNS}
	}
	bridge, err := engine.NewVPNBridge(sess.VPNAddress, sess.MTU)
	if err != nil || ctx.Err() != nil {
		if bridge != nil {
			bridge.Close()
		}
		sess.Close()
		return loginResult{status: loginTunnelFailed}
	}
	bridge.Start(sess)
	connected = true
	return loginResult{status: loginConnected, session: &webSession{stats: bridge.Stats, route: webRoute{bridge, servers}, done: sess.CloseChan, close: sync.OnceFunc(func() { bridge.Close(); sess.Close(); transport.NetConn().Close(); accountOwner.Unlock() })}}
}

// The source address is authoritative. Interface metadata is optional and
// must never come from another network or block a working connection.
func transportInterface(addr net.Addr) base.Interface {
	local, ok := addr.(*net.TCPAddr)
	if !ok || local.IP.To4() == nil {
		return base.Interface{}
	}
	info := base.Interface{Ip4: local.IP.String()}
	interfaces, _ := net.Interfaces()
	for _, nic := range interfaces {
		addrs, _ := nic.Addrs()
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.Equal(local.IP) {
				info.Name = nic.Name
				info.Mac = nic.HardwareAddr.String()
				return info
			}
		}
	}
	return info
}
