package main

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strings"

	"go4.org/netipx"
	"sslcon/session"
)

var (
	errSystemPlan     = errors.New("网关的地址、MTU 或分流格式不受支持，已停止接入。")
	errSystemDynamic  = errors.New("此网关要求按域名动态分流。系统 VPN 暂不支持，已停止接入。")
	errSystemConflict = errors.New("网关分配的地址与本机已有路由冲突。请检查本地网络或其他 VPN。")
	errSystemScope    = errors.New("排除本地和保留网段后，没有可用的私有 IPv4 路由。")
	errSystemDNS      = errors.New("可用内网范围内没有 VPN DNS。请核对网关下发的 DNS 和分流范围。")
)

type systemPlan struct {
	coverage systemCoverage
	local    netip.Addr
	dns      []netip.Addr
	allowed  *netipx.IPSet
	routes   []netip.Prefix
	mtu      int
	// v6 captures host IPv6 into the packet engine on a fixed ULA address.
	// The VPN bridge stays IPv4-only. Rules decide direct or explicit failure.
	v6 bool
	// proxy marks a plan without an AnyConnect session: the address and DNS
	// are the adapter's own, and servers lists the proxy addresses kept
	// outside the capture. Both are bound by the lease digest.
	proxy   bool
	servers []netip.Addr
}

// The explicit all-direct session uses the same fixed adapter addresses as a
// proxy session. A TEST-NET peer gives the packet engine a stable underlay
// interface without putting a real host outside the capture. No traffic is
// sent to this address and it is excluded by dialIPv4 itself.
var directPeer = netip.MustParseAddr("192.0.2.1")

func planDirect(existing []netip.Prefix) (systemPlan, error) {
	for _, a := range proxyAddresses {
		s := &session.ConnSession{VPNAddress: a.local.String(), MTU: proxyMTU, DNS: []string{a.dns.String()}}
		p, err := planPeers(s, []netip.Addr{directPeer}, existing, nil, true)
		if err != nil || p.local != a.local || len(p.dns) != 1 || p.dns[0] != a.dns {
			continue
		}
		p.proxy = true
		p.servers = nil
		return p, nil
	}
	return systemPlan{}, errProxyPlan
}

// IPv6 capture: one ULA host address and two halves of the address space,
// so link-local, multicast and on-link prefixes keep their own routes.
var (
	v6Local  = netip.MustParseAddr("fd58:6469:616c::1")
	v6Routes = []netip.Prefix{netip.MustParsePrefix("::/1"), netip.MustParsePrefix("8000::/1")}
)

// IPv6 capture needs the 1280-byte IPv6 minimum MTU.
func (p systemPlan) captureV6() bool { return p.v6 && p.mtu >= 1280 }

func splitNetwork(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is4() {
		return p.Masked(), nil
	}
	host, mask, ok := strings.Cut(s, "/")
	ip, e := netip.ParseAddr(host)
	m, me := netip.ParseAddr(mask)
	if !ok || e != nil || me != nil || !ip.Is4() || !m.Is4() {
		return netip.Prefix{}, errSystemPlan
	}
	bits, n := net.IPMask(m.AsSlice()).Size()
	if n != 32 {
		return netip.Prefix{}, errSystemPlan
	}
	return netip.PrefixFrom(ip, bits).Masked(), nil
}

// Keep the physical gateway, connected LANs, other VPNs and static routes
// outside the tunnel. Never treat a malformed include as a full tunnel.
func planSystem(s *session.ConnSession, gateway netip.Addr, existing []netip.Prefix) (systemPlan, error) {
	return planSystemScope(s, gateway, existing, nil)
}

func planSystemScope(s *session.ConnSession, gateway netip.Addr, existing, scope []netip.Prefix) (systemPlan, error) {
	return planDial(s, gateway, existing, scope, false)
}
func planDial(s *session.ConnSession, gateway netip.Addr, existing, scope []netip.Prefix, internet bool) (systemPlan, error) {
	return planPeers(s, []netip.Addr{gateway}, existing, scope, internet)
}

// planPeers keeps every tunnel or proxy endpoint outside the capture, so the
// engine's own connections can never be routed back into the adapter. The
// AnyConnect path passes exactly its gateway; a proxy-only scene passes the
// resolved address of every proxy server it can dial.
func planPeers(s *session.ConnSession, peers []netip.Addr, existing, scope []netip.Prefix, internet bool) (systemPlan, error) {
	var empty systemPlan
	if s.DynamicSplitTunneling {
		return empty, errSystemDynamic
	}
	local, err := netip.ParseAddr(s.VPNAddress)
	if err != nil || !local.Is4() || !local.IsPrivate() || len(peers) == 0 || s.MTU < 576 || s.MTU > 1500 || len(s.SplitInclude)+len(s.SplitExclude) > 512 {
		return empty, errSystemPlan
	}
	for _, peer := range peers {
		if !peer.IsValid() || local == peer || (internet && !peer.Is4()) {
			return empty, errSystemPlan
		}
	}
	gateway := peers[0]
	var b netipx.IPSetBuilder
	coverage := systemCoverage{scoped: scope != nil}
	if internet {
		b.AddSet(dialIPv4)
		for _, p := range scope {
			if !dialIPv4.ContainsPrefix(p) {
				return empty, errSystemPlan
			}
			b.RemovePrefix(p)
		}
		scope = nil
	} else if scope == nil {
		scope = privateRanges
	}
	for _, block := range scope {
		if checkRoute(block, netip.IPv4Unspecified(), nil) != nil {
			return empty, errSystemPlan
		}
		b.AddPrefix(block)
	}
	coverage.candidate, err = b.IPSet()
	if err != nil {
		return empty, errSystemPlan
	}
	if len(s.SplitInclude) > 0 {
		var inc netipx.IPSetBuilder
		for _, raw := range s.SplitInclude {
			p, e := splitNetwork(raw)
			if e != nil {
				return empty, e
			}
			inc.AddPrefix(p)
		}
		set, e := inc.IPSet()
		if e != nil {
			return empty, errSystemPlan
		}
		b.Intersect(set)
	}
	coverage.included, err = b.IPSet()
	if err != nil {
		return empty, errSystemPlan
	}
	for _, raw := range s.SplitExclude {
		p, e := splitNetwork(raw)
		if e != nil {
			return empty, e
		}
		b.RemovePrefix(p)
	}
	coverage.permitted, err = b.IPSet()
	if err != nil {
		return empty, errSystemPlan
	}
	for _, p := range existing {
		if !p.IsValid() || !p.Addr().Is4() {
			return empty, errSystemPlan
		}
		if p.Bits() == 0 {
			continue
		}
		if p.Contains(local) {
			return empty, errSystemConflict
		}
		b.RemovePrefix(p.Masked())
	}
	coverage.unclaimed, err = b.IPSet()
	if err != nil {
		return empty, errSystemPlan
	}
	b.Remove(local)
	for _, peer := range peers {
		if peer.Is4() {
			b.Remove(peer)
		}
	}
	set, e := b.IPSet()
	if e != nil {
		return empty, errSystemPlan
	}
	for _, peer := range peers {
		if set.Contains(peer) {
			return empty, errSystemPlan
		}
	}
	plan := systemPlan{coverage: coverage, local: local, mtu: s.MTU, allowed: set, routes: set.Prefixes()}
	if len(plan.routes) == 0 {
		return empty, plan.emptyRouteIssue(gateway)
	}
	if len(plan.routes) > 512 {
		return empty, errSystemPlan
	}
	var rejected scopeReason
	seen := map[netip.Addr]bool{}
	for _, v := range s.DNS {
		a, parseErr := netip.ParseAddr(v)
		if parseErr != nil {
			rejected |= outsidePrivate
			continue
		}
		if reason := plan.excludedBy(a); reason != 0 {
			rejected |= reason
			continue
		}
		if !seen[a] {
			plan.dns = append(plan.dns, a)
			seen[a] = true
		}
		if len(plan.dns) == maxSystemDNS {
			break
		}
	}
	if len(plan.dns) == 0 {
		return empty, plan.issue(errSystemDNS, rejected)
	}
	return plan, nil
}

// Apply the same policy at both packet boundaries, including after a route change.
func (p systemPlan) accepts(b []byte, inbound bool) bool {
	if len(b) >= 40 && b[0]>>4 == 6 {
		return p.acceptsV6(b, inbound)
	}
	if len(b) < 20 || len(b) > p.mtu || b[0]>>4 != 4 || b[0]&15 < 5 || int(b[0]&15)*4 > len(b) || int(binary.BigEndian.Uint16(b[2:])) != len(b) {
		return false
	}
	local, remote := netip.AddrFrom4([4]byte(b[12:16])), netip.AddrFrom4([4]byte(b[16:20]))
	if inbound {
		local, remote = remote, local
	}
	return local == p.local && p.allowed.Contains(remote)
}

// Only the capture address may talk, and only to routable unicast peers.
func (p systemPlan) acceptsV6(b []byte, inbound bool) bool {
	if !p.captureV6() || len(b) > p.mtu || int(binary.BigEndian.Uint16(b[4:]))+40 != len(b) {
		return false
	}
	local, remote := netip.AddrFrom16([16]byte(b[8:24])), netip.AddrFrom16([16]byte(b[24:40]))
	if inbound {
		local, remote = remote, local
	}
	return local == v6Local && remote.IsGlobalUnicast() && !remote.Is4In6() && !remote.IsLinkLocalUnicast()
}
