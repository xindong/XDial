package main

import (
	"net/netip"
	"testing"
	"time"
)

func TestStabilityMonitor(t *testing.T) {
	start := time.Unix(5000, 0)
	p := networkPath{1, "network", netip.MustParseAddr("192.0.2.2"), netip.MustParseAddr("192.0.2.1")}
	m := pathMonitor{original: p}
	for i := range 24 * 60 * 60 {
		if m.check(start.Add(time.Duration(i)*time.Second), p, false) != nil || m.pending() {
			t.Fatal("stable simulated day interrupted")
		}
	}
	now := start.Add(24 * time.Hour)
	for _, wake := range []bool{true, false} {
		if !wake {
			now = now.Add(time.Hour)
		}
		if m.check(now, p, wake) != nil || !m.pending() {
			t.Fatal("resume bypassed recheck")
		}
		now = now.Add(time.Second)
		if m.check(now, p, false) != nil || m.pending() {
			t.Fatal("stable path failed to recover")
		}
	}
	for i := range 4 {
		other := p
		switch i {
		case 0:
			other.luid++
		case 1:
			other.network = "other"
		case 2:
			other.source = p.hop
		case 3:
			other.hop = p.source
		}
		if m.check(now, other, false) != errMoved {
			t.Fatal("accepted network handoff", i)
		}
	}
	for i := range 8 {
		s := networkPath{}
		if i%2 == 1 {
			s = p
		}
		if m.check(now.Add(time.Duration(i)*time.Second), s, i == 4) != nil || !m.pending() {
			t.Fatal("flap ended grace early")
		}
	}
	if m.check(now.Add(recoveryWindow), p, true) != errOffline {
		t.Fatal("wake extended timeout")
	}
}

func TestStabilityOutcomes(t *testing.T) {
	for _, code := range []uint32{exitOffline, exitMoved} {
		now := time.Now()
		var d diagnostics
		d.record(workerStarted, now)
		d.record(routeReady, now)
		missing := d
		if missing.finish(code, now) != exitCleanup {
			t.Fatal("missing cleanup ignored")
		}
		d.record(cleanupVerified, now)
		var v trayView
		v.finish(d.finish(code, now))
		if !v.canStart() || v.phase != trayFailed || v.detail == "" || d.code != code {
			t.Fatal("manual reconnection unavailable")
		}
	}
}

func TestDirectBindingSameSubnet(t *testing.T) {
	path := networkPath{7, "wifi", netip.MustParseAddr("192.168.1.2"), netip.MustParseAddr("192.168.1.1")}
	current := path.source
	read := func() (netip.Addr, error) { return current, nil }
	old := uplinkBinding{path.source, read}
	if old.checkDirect(7, path) != nil {
		t.Fatal("original binding rejected")
	}
	current = netip.MustParseAddr("192.168.1.3")
	// Even when the route lookup still reports the previous address, the
	// session must fail as soon as socket protection would reject it.
	if old.check() == nil || old.checkDirect(7, path) == nil {
		t.Fatal("stale binding survived DHCP renewal")
	}
	path.source = current
	fresh := uplinkBinding{current, read}
	if old.checkDirect(7, path) == nil || fresh.checkDirect(7, path) != nil || fresh.check() != nil {
		t.Fatal("replacement must accept only the new source")
	}
	if fresh.checkDirect(8, path) == nil || fresh.checkDirect(7, networkPath{}) == nil {
		t.Fatal("replaced or missing physical route accepted")
	}
}

func TestProxyBindingSameSubnet(t *testing.T) {
	// A proxy session has no gateway path to compare. Its physical binding
	// still must reject a DHCP renewal on the same subnet so the owner can
	// enter the automatic reconnect flow.
	source := netip.MustParseAddr("192.168.1.20")
	current := source
	binding := uplinkBinding{source: source, read: func() (netip.Addr, error) { return current, nil }}
	a := &systemAdapter{plan: systemPlan{proxy: true, servers: []netip.Addr{netip.MustParseAddr("198.51.100.10")}}}
	configurePacketBinding(a, binding, 7, func() networkPath { return networkPath{} })
	if a.checkDirect == nil || a.checkDirect() != nil {
		t.Fatal("proxy binding rejected its original address")
	}
	current = netip.MustParseAddr("192.168.1.21")
	if a.checkDirect() != errOffline {
		t.Fatal("proxy binding accepted a same-subnet address change")
	}
}
