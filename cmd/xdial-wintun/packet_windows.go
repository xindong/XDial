package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync/atomic"

	"github.com/kafeifei/xdial/core/libbox"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
	"sslcon/session"
)

type packetProtector func(int) error

func (f packetProtector) ProtectSocket(fd int) error { return f(fd) }

// Direct traffic follows the pre-connection default route, not the VPN
// gateway's route. On a multihomed PC the gateway may be reachable through a
// specific route on another interface that has no Internet route. Only
// without a default route does direct traffic use the gateway's interface.
func underlayIndex(gateway netip.Addr) (uint32, error) {
	var index uint32
	// TEST-NET-1 has no specific route, so the lookup returns the default
	// route. No packet is sent.
	if windows.GetBestInterfaceEx(&windows.SockaddrInet4{Addr: [4]byte{192, 0, 2, 1}}, &index) == nil && index != 0 {
		return index, nil
	}
	if !gateway.Is4() || windows.GetBestInterfaceEx(&windows.SockaddrInet4{Addr: gateway.As4()}, &index) != nil || index == 0 {
		return 0, errPacketRules
	}
	return index, nil
}

// Snapshot the original interface before publishing any capture route. A
// direct socket must never follow the more specific temporary VPN routes.
func startPacket(ctx context.Context, raw string, s *session.ConnSession, gateway netip.Addr, name string, a *systemAdapter) (func() error, error) {
	var vpnDNS []string
	for _, ip := range a.plan.dns {
		vpnDNS = append(vpnDNS, ip.String())
	}
	return runPacket(ctx, raw, gateway, name, a, func(cfg string) (string, error) { return cfg, nil }, func(open libbox.TunOpener) *libbox.Libbox {
		return libbox.NewWintunPacketSession(s, vpnDNS, a.plan.accepts, open)
	}, func(client *libbox.Libbox, cfg string) error {
		return client.StartResolved(gateway.String(), gateway.String(), "", "", cfg)
	})
}

// startProxyPacket runs a scene without AnyConnect. Every proxy hostname is
// pinned to the addresses the capture excludes before the engine starts.
func startProxyPacket(ctx context.Context, raw string, pins proxyPins, name string, a *systemAdapter) (func() error, error) {
	if len(pins.servers) == 0 || !a.plan.proxy {
		return nil, errPacketRules
	}
	return runPacket(ctx, raw, pins.servers[0], name, a, func(cfg string) (string, error) { return pinProxyServers(cfg, pins) }, newProxyPacketEngine, func(client *libbox.Libbox, cfg string) error {
		return client.StartStandalone(cfg)
	})
}

// startDirectPacket runs a manually requested all-direct scene through the
// same reviewed sing-box data path as macOS. There is no AnyConnect session
// and no proxy endpoint to exclude from capture.
func startDirectPacket(ctx context.Context, raw, name string, a *systemAdapter) (func() error, error) {
	if !a.plan.proxy || len(a.plan.servers) != 0 {
		return nil, errPacketRules
	}
	return runPacket(ctx, raw, directPeer, name, a, func(cfg string) (string, error) { return cfg, nil }, newProxyPacketEngine, func(client *libbox.Libbox, cfg string) error {
		return client.StartStandalone(cfg)
	})
}

func configurePacketBinding(a *systemAdapter, binding uplinkBinding, id uint64, read func() networkPath) {
	if !a.plan.proxy {
		return
	}
	if len(a.plan.servers) == 0 {
		// TEST-NET stays outside capture, so this lookup still sees the
		// physical route for an all-direct session.
		a.checkDirect = func() error { return binding.checkDirect(uint64(id), read()) }
		return
	}
	// Proxy sessions have no tunnel disconnect signal. Keep checking the
	// physical binding even when a proxy endpoint stays in the same subnet.
	a.checkDirect = binding.check
}

func runPacket(ctx context.Context, raw string, peer netip.Addr, name string, a *systemAdapter, finish func(string) (string, error), engine func(libbox.TunOpener) *libbox.Libbox, start func(*libbox.Libbox, string) error) (func() error, error) {
	index, e := underlayIndex(peer)
	if e != nil {
		return nil, e
	}
	nic, e := net.InterfaceByIndex(int(index))
	if e != nil {
		return nil, e
	}
	src, e := uplinkSource(nic)
	if e != nil {
		return nil, e
	}
	id, e := winipcfg.LUIDFromIndex(index)
	if e != nil || id == a.id {
		return nil, errPacketRules
	}
	if a.plan.proxy {
		binding := physicalBinding(nic, src)
		configurePacketBinding(a, binding, uint64(id), gatewayPath(directPeer, 0))
	}
	servers, e := id.DNS()
	if e != nil {
		return nil, e
	}
	var dns []string
	for _, ip := range servers {
		ip = ip.Unmap()
		if ip.Is4() && ip.IsGlobalUnicast() {
			dns = append(dns, ip.String())
		}
	}
	if len(dns) == 0 {
		return nil, errPacketRules
	}
	dir, e := os.MkdirTemp("", "xdial-rules-")
	if e != nil {
		return nil, e
	}
	clean := func() error { return os.RemoveAll(dir) }
	cfg, e := compilePacket(raw, dir, name, dns, a.plan.mtu, employeeRules)
	if e == nil {
		cfg, e = finish(cfg)
	}
	if e != nil || ctx.Err() != nil {
		return clean, errPacketRules
	}
	var opened atomic.Bool
	client := engine(func(o *tun.Options, _ option.TunPlatformOptions) (tun.Tun, error) {
		if o == nil || o.Name != name || o.MTU != uint32(a.plan.mtu) || o.AutoRoute || o.StrictRoute || o.DNSMode != tun.DNSModeDisabled || len(o.Inet6Address) != 1 || o.Inet6Address[0] != netip.MustParsePrefix(libbox.WintunPacketIPv6) || o.Inet6Address[0].Addr() != v6Local || !opened.CompareAndSwap(false, true) {
			return nil, errPacketRules
		}
		return a.dev, nil
	})
	stop := func() error {
		return errors.Join(client.Stop(), clean())
	}
	client.SetDefaultInterface(nic.Name, nic.Index)
	if e = client.SetSocketProtector(packetProtector(bindUplink(nic, src))); e != nil {
		return stop, e
	}
	if e = start(client, cfg); e != nil || !opened.Load() || !client.IsRunning() {
		return stop, errPacketRules
	}
	a.prober = client
	return stop, nil
}

// sing-box owns both TUN directions. Only observe cancellation and cleanup here.
func watchPacket(ctx context.Context, cancel context.CancelCauseFunc, a *systemAdapter, stop func() error) *webSession {
	done := make(chan struct{})
	var failed atomic.Bool
	go func() { <-ctx.Done(); failed.Store(a.closeWithEngine(stop) != nil); close(done) }()
	return &webSession{prober: a.prober, systemPlan: &a.plan, done: done, cleanupFailed: failed.Load, stopCause: func() error { return context.Cause(ctx) }, close: func() { cancel(nil); <-done }}
}
