package main

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"slices"
	"time"

	tun "github.com/sagernet/sing-tun"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
	"sslcon/session"
)

const systemCleanupWarning = "无法确认临时网卡和路由已移除。请先检查网络，暂勿再次连接。"

// Operate only on a fresh adapter's LUID. Never use sing-tun's default
// route expansion, global DNS interception or strict routing filters here.
type systemAdapter struct {
	checkDirect  func() error // worker only, never required for lease cleanup
	prober       outboundProber
	dev          tun.WinTun
	id           winipcfg.LUID
	plan         systemPlan
	added        int
	address, dns bool
	v6Added      int
	// The adapter service adds IPv6 capture routes in its own process. The
	// worker records that it observed them, so loss is still detected.
	v6Leased  bool
	v6Address bool
	v6Used    bool // the capture address was set during this lease
}

func (a *systemAdapter) configure(ctx context.Context) bool {
	row, err := a.id.IPInterface(windows.AF_INET)
	if err != nil {
		return false
	}
	row.DadTransmits = 0
	row.ForwardingEnabled = false
	row.UseAutomaticMetric = false
	row.Metric = 1
	row.NLMTU = uint32(a.plan.mtu)
	if row.Set() != nil || a.id.AddIPAddress(netip.PrefixFrom(a.plan.local, 32)) != nil {
		return false
	}
	a.address = true
	for _, p := range a.plan.routes {
		if ctx.Err() != nil || p.Bits() <= 0 || a.id.AddRoute(p, netip.IPv4Unspecified(), 0) != nil {
			return false
		}
		a.added++
	}
	if a.added == 0 || ctx.Err() != nil {
		return false
	}
	a.dns = true
	if a.id.SetDNS(windows.AF_INET, a.plan.dns, nil) != nil {
		return false
	}
	a.configureV6()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until) && ctx.Err() == nil; time.Sleep(80 * time.Millisecond) {
		if a.health() == nil {
			return true
		}
	}
	return false
}

// IPv6 capture is best effort. A host with IPv6 disabled keeps IPv4 rules
// and simply has no IPv6 to bypass them.
func (a *systemAdapter) configureV6() {
	if !a.plan.captureV6() {
		return
	}
	row, err := a.id.IPInterface(windows.AF_INET6)
	if err != nil {
		return
	}
	row.DadTransmits = 0
	row.ForwardingEnabled = false
	row.RouterDiscoveryBehavior = winipcfg.RouterDiscoveryDisabled
	row.UseAutomaticMetric = false
	row.Metric = 1
	row.NLMTU = uint32(a.plan.mtu)
	if row.Set() != nil || a.id.AddIPAddress(netip.PrefixFrom(v6Local, 128)) != nil {
		a.withdrawV6()
		return
	}
	a.v6Address, a.v6Used = true, true
	for _, p := range v6Routes {
		if a.id.AddRoute(p, netip.IPv6Unspecified(), 0) != nil {
			a.withdrawV6()
			return
		}
		a.v6Added++
	}
}

func (a *systemAdapter) withdrawV6() {
	for _, p := range v6Routes[:a.v6Added] {
		_ = a.id.DeleteRoute(p, netip.IPv6Unspecified())
	}
	if a.v6Address {
		_ = a.id.DeleteIPAddress(netip.PrefixFrom(v6Local, 128))
	}
	a.v6Added, a.v6Address = 0, false
}

// Both capture halves must stay on this adapter while IPv6 is active.
func (a *systemAdapter) healthV6() error {
	if a.v6Added == 0 && !a.v6Leased {
		return nil
	}
	if !v6Captured(a.id) {
		return errSystemRouteLost
	}
	return nil
}

// v6Captured reports whether both IPv6 capture halves route to this adapter.
func v6Captured(id winipcfg.LUID) bool {
	rows, err := winipcfg.GetIPForwardTable2(windows.AF_INET6)
	if err != nil {
		return false
	}
	for _, want := range v6Routes {
		if !slices.ContainsFunc(rows, func(r winipcfg.MibIPforwardRow2) bool {
			return r.InterfaceLUID == id && r.DestinationPrefix.Prefix() == want
		}) {
			return false
		}
	}
	return true
}

// v6Clear reports whether no capture route or address remains.
func (a *systemAdapter) v6Clear() bool {
	if !a.v6Used {
		return true
	}
	rows, err := winipcfg.GetIPForwardTable2(windows.AF_INET6)
	if err != nil {
		return false
	}
	for _, r := range rows {
		if r.InterfaceLUID == a.id && slices.Contains(v6Routes, r.DestinationPrefix.Prefix()) {
			return false
		}
	}
	_, e := a.id.IPAddress(v6Local)
	return e == windows.ERROR_NOT_FOUND
}

func (a *systemAdapter) health() error {
	if a.checkDirect != nil {
		if err := a.checkDirect(); err != nil {
			return err
		}
	}
	rows, err := winipcfg.GetIPForwardTable2(windows.AF_INET)
	if err != nil {
		return errSystemRouteLost
	}
	var own, other []netip.Prefix
	for _, row := range rows {
		p := row.DestinationPrefix.Prefix()
		if row.InterfaceLUID == a.id {
			own = append(own, p)
		} else {
			other = append(other, p)
		}
	}
	if err := a.plan.checkRoutes(own, other); err != nil {
		return err
	}
	if _, err = a.id.IPAddress(a.plan.local); err != nil {
		return errSystemDevice
	}
	if err := a.healthV6(); err != nil {
		return err
	}
	dns, err := a.id.DNS()
	if err != nil {
		return errSystemDNSChanged
	}
	return a.plan.checkDNS(dns)
}

func (a *systemAdapter) close() error {
	return a.closeWithEngine(nil)
}
func (a *systemAdapter) closeWithEngine(stop func() error) error {
	if dev, ok := a.dev.(*leaseDevice); ok {
		e := dev.Close()
		if stop != nil {
			e = errors.Join(e, stop())
		}
		return e
	}
	a.withdrawV6()
	if a.dns {
		_ = a.id.FlushDNS(windows.AF_INET)
	}
	for _, p := range a.plan.routes[:a.added] {
		_ = a.id.DeleteRoute(p, netip.IPv4Unspecified())
	}
	if a.address {
		_ = a.id.DeleteIPAddress(netip.PrefixFrom(a.plan.local, 32))
	}
	var err error
	if stop != nil {
		err = stop()
	}
	if e := a.dev.Close(); e != nil {
		err = e
	}
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(80 * time.Millisecond) {
		nics, e := winipcfg.GetIfTable2Ex(0)
		if e != nil || slices.ContainsFunc(nics, func(n winipcfg.MibIfRow2) bool { return n.InterfaceLUID == a.id }) {
			continue
		}
		rows, e := winipcfg.GetIPForwardTable2(windows.AF_INET)
		if e == nil && !slices.ContainsFunc(rows, func(r winipcfg.MibIPforwardRow2) bool { return r.InterfaceLUID == a.id }) {
			return err
		}
	}
	return errCleanup
}

func openSystem(ctx context.Context, s *session.ConnSession, gateway netip.Addr) loginResult {
	return openSystemObserved(ctx, s, gateway, nil, (*systemAdapter).health)
}

func systemWithScope(scope []netip.Prefix) systemOpener {
	return func(ctx context.Context, s *session.ConnSession, gateway netip.Addr) loginResult {
		return openSystemObserved(ctx, s, gateway, scope, (*systemAdapter).health)
	}
}

func openSystemObserved(ctx context.Context, s *session.ConnSession, gateway netip.Addr, scope []netip.Prefix, check func(*systemAdapter) error) loginResult {
	return openDialAdapter(ctx, s, gateway, scope, false, "", check)
}
func openDialAdapter(ctx context.Context, s *session.ConnSession, gateway netip.Addr, scope []netip.Prefix, internet bool, alias string, check func(*systemAdapter) error) loginResult {
	return openAdapter(ctx, s, gateway, scope, internet, alias, check, "")
}
func openAdapter(ctx context.Context, s *session.ConnSession, gateway netip.Addr, scope []netip.Prefix, internet bool, alias string, check func(*systemAdapter) error, packet string) loginResult {
	return openWithBroker(ctx, s, gateway, scope, internet, alias, check, packet, nil, 0)
}
func openWithBroker(ctx context.Context, s *session.ConnSession, gateway netip.Addr, scope []netip.Prefix, internet bool, alias string, check func(*systemAdapter) error, packet string, pipe net.Conn, luid winipcfg.LUID) loginResult {
	existing, err := ipv4Routes()
	if err != nil {
		return loginResult{status: adapterUnknown}
	}
	p, err := planDial(s, gateway, existing, scope, internet)
	if err != nil {
		if issue, ok := err.(*systemPlanIssue); ok {
			return loginResult{status: issue.advice(), issue: issue}
		}
		return loginResult{status: err.Error()}
	}
	if ctx.Err() != nil {
		return loginResult{status: adapterUnknown}
	}
	p.v6 = packet != "" && internet
	return openPlanned(ctx, p, adapterLaunch{
		alias: alias, check: check, packet: packet, pipe: pipe, luid: luid,
		closed: s.CloseChan,
		facts:  newFacts(s, gateway, scope, internet, p),
		start: func(ctx context.Context, name string, a *systemAdapter) (func() error, error) {
			return startPacket(ctx, packet, s, gateway, name, a)
		},
		forward: func(ctx context.Context, cancel context.CancelCauseFunc, a *systemAdapter) *webSession {
			return forwardSystem(ctx, a.plan, s, a.dev, func() error { cancel(nil); return a.close() })
		},
	})
}

// openProxy opens the packet engine for a scene without AnyConnect. There is
// no session to watch and no credential; the servers were resolved before
// this call and are the plan's only exclusions besides the host's routes.
func openProxy(ctx context.Context, packet string, pins proxyPins, alias string, check func(*systemAdapter) error, pipe net.Conn, luid winipcfg.LUID) loginResult {
	if packet == "" {
		return loginResult{status: adapterUnknown}
	}
	existing, err := ipv4Routes()
	if err != nil {
		return loginResult{status: adapterUnknown}
	}
	p, err := planProxy(pins.servers, existing)
	if err != nil {
		return loginResult{status: err.Error()}
	}
	if ctx.Err() != nil {
		return loginResult{status: adapterUnknown}
	}
	p.v6 = true
	return openPlanned(ctx, p, adapterLaunch{
		alias: alias, check: check, packet: packet, pipe: pipe, luid: luid,
		facts: newProxyFacts(p),
		start: func(ctx context.Context, name string, a *systemAdapter) (func() error, error) {
			return startProxyPacket(ctx, packet, pins, name, a)
		},
	})
}

// openDirect starts the reviewed packet engine for a manually requested
// all-direct scene. It still uses the installed broker when available, so the
// service owns adapter creation and cleanup just like VPN and proxy sessions.
func openDirect(ctx context.Context, packet, alias string, check func(*systemAdapter) error, pipe net.Conn, luid winipcfg.LUID) loginResult {
	if packet == "" {
		return loginResult{status: adapterUnknown}
	}
	existing, err := ipv4Routes()
	if err != nil {
		return loginResult{status: adapterUnknown}
	}
	p, err := planDirect(existing)
	if err != nil {
		return loginResult{status: err.Error()}
	}
	if ctx.Err() != nil {
		return loginResult{status: adapterUnknown}
	}
	p.v6 = true
	return openPlanned(ctx, p, adapterLaunch{
		alias: alias, check: check, packet: packet, pipe: pipe, luid: luid,
		facts: newDirectFacts(p),
		start: func(ctx context.Context, name string, a *systemAdapter) (func() error, error) {
			return startDirectPacket(ctx, packet, name, a)
		},
	})
}

const adapterUnknown = "无法确认本机网络状态，已停止接入。"

func ipv4Routes() ([]netip.Prefix, error) {
	rows, err := winipcfg.GetIPForwardTable2(windows.AF_INET)
	if err != nil {
		return nil, err
	}
	existing := make([]netip.Prefix, 0, len(rows))
	for _, row := range rows {
		existing = append(existing, row.DestinationPrefix.Prefix())
	}
	return existing, nil
}

// adapterLaunch is what differs between an AnyConnect and a proxy-only
// dial. closed is nil without a VPN session; forward is nil when the packet
// engine always runs.
type adapterLaunch struct {
	alias   string
	check   func(*systemAdapter) error
	packet  string
	pipe    net.Conn
	luid    winipcfg.LUID
	closed  <-chan struct{}
	facts   leaseFacts
	start   func(context.Context, string, *systemAdapter) (func() error, error)
	forward func(context.Context, context.CancelCauseFunc, *systemAdapter) *webSession
}

func openPlanned(ctx context.Context, p systemPlan, l adapterLaunch) loginResult {
	failed := loginResult{status: adapterUnknown}
	alias, check, packet, pipe, luid := l.alias, l.check, l.packet, l.pipe, l.luid
	if packet == "" && l.forward == nil {
		return failed
	}
	name := alias
	if name == "" {
		name = "XDial-" + rand.Text()[:18]
	}
	before, err := winipcfg.GetIfTable2Ex(0)
	if err != nil {
		return failed
	}
	found := false
	for _, nic := range before {
		if nic.Alias() == name {
			if pipe == nil || nic.InterfaceLUID != luid {
				return failed
			}
			found = true
		}
	}
	select {
	case <-l.closed:
		return failed
	default:
	}
	a := &systemAdapter{plan: p}
	var lease *leaseDevice
	if pipe != nil {
		if !found {
			return failed
		}
		lease = newLeaseDevice(pipe, name, p.mtu)
		a.dev = lease
		a.id = luid
	} else {
		dev, e := tun.New(tun.Options{Name: name, MTU: uint32(p.mtu), EXP_ExternalConfiguration: true})
		if e != nil {
			return loginResult{status: "无法创建临时 Wintun 网卡，请检查 Windows 驱动和授权。"}
		}
		a.id = winipcfg.LUID(dev.(*tun.NativeTun).LUID())
		a.dev = dev
		if a.id == 0 || slices.ContainsFunc(before, func(n winipcfg.MibIfRow2) bool { return n.InterfaceLUID == a.id }) {
			dev.Close()
			return failed
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-ctx.Done():
		case <-l.closed:
			cancel(errSystemPeer)
		}
	}()
	var stop func() error
	if packet != "" {
		stop, err = l.start(ctx, name, a)
	}
	configure := func() bool {
		if lease == nil {
			return a.configure(ctx)
		}
		if lease.activate(l.facts) != nil {
			return false
		}
		// IPv6 is best effort in the service. Watch it only once observed.
		a.v6Leased = p.v6 && v6Captured(a.id)
		go func() {
			select {
			case <-lease.done:
				cancel(errSystemDevice)
			case <-ctx.Done():
			}
		}()
		return true
	}
	ready := err == nil && ctx.Err() == nil && configure() && ctx.Err() == nil
	// DHCP can renew while the service is installing the capture routes.
	lostBinding := a.checkDirect != nil && a.checkDirect() != nil
	if !ready || lostBinding {
		cancel(nil)
		if a.closeWithEngine(stop) != nil {
			return loginResult{status: systemCleanupWarning}
		}
		if lostBinding {
			return loginResult{status: loginUnavailable}
		}
		return loginResult{status: "临时网卡、内网路由或 DNS 未就绪，已断开。"}
	}
	var w *webSession
	if packet != "" {
		w = watchPacket(ctx, cancel, a, stop)
	} else {
		w = l.forward(ctx, cancel, a)
	}
	go func() {
		timer := time.NewTicker(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if err := check(a); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	return loginResult{status: "请用常用浏览器打开内网完整域名。若打不开且无查询，请检查浏览器安全 DNS 和代理。", session: w}
}
