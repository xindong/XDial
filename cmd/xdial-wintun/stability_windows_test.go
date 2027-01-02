//go:build windows

package main

import (
	"net/netip"
	"testing"
)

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
