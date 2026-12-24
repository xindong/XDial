package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"sslcon/session"
	"testing"
	"time"
)

func leaseFixture(t *testing.T) (leaseFacts, systemPlan) {
	t.Helper()
	s := &session.ConnSession{VPNAddress: "10.11.0.4", MTU: 1400, DNS: []string{"10.11.0.8"}, SplitInclude: []string{"10.11.0.0/24"}}
	g := netip.MustParseAddr("192.0.2.10")
	p, e := planDial(s, g, nil, nil, true)
	if e != nil {
		t.Fatal(e)
	}
	return newFacts(s, g, nil, true, p), p
}
func TestLeaseScope(t *testing.T) {
	f, p := leaseFixture(t)
	b, _ := json.Marshal(f)
	if a, e := checkFacts(b, nil); e != nil || planDigest(a) != planDigest(p) {
		t.Fatal("plan disagreement", e)
	}
	if _, e := checkFacts(b, []netip.Prefix{netip.MustParsePrefix("10.11.0.128/25")}); e == nil {
		t.Fatal("accepted changed underlay")
	}
	for _, bad := range [][]byte{append(b, 'x'), append([]byte(`{"unknown":0,`), b[1:]...), bytes.Replace(b, []byte("1400"), []byte("3000"), 1), make([]byte, 65536)} {
		if _, e := checkFacts(bad, nil); e == nil {
			t.Fatal("bad payload accepted")
		}
	}
	if _, e := nextFrame(bytes.NewReader([]byte{0xff, 0xff}), 1500); e == nil {
		t.Fatal("oversize frame")
	}
}

func TestDirectLease(t *testing.T) {
	p, e := planDirect(nil)
	if e != nil {
		t.Fatal(e)
	}
	f := newDirectFacts(p)
	if f.Session != leaseDirect || len(f.Servers) != 0 || f.Gateway.IsValid() {
		t.Fatalf("direct facts: %+v", f)
	}
	b, e := json.Marshal(f)
	if e != nil {
		t.Fatal(e)
	}
	got, e := checkFacts(b, nil)
	if e != nil || planDigest(got) != planDigest(p) {
		t.Fatalf("direct lease disagreement: %v", e)
	}
	f.Gateway = netip.MustParseAddr("192.0.2.2")
	b, _ = json.Marshal(f)
	if _, e = checkFacts(b, nil); e == nil {
		t.Fatal("direct lease accepted a gateway")
	}
}
func TestLeaseReconnect(t *testing.T) {
	f, p := leaseFixture(t)
	for range 2 {
		c, server := net.Pipe()
		ring, peer := net.Pipe()
		peer.SetDeadline(time.Now().Add(3 * time.Second))
		d := newLeaseDevice(c, "test", p.mtu)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		finished := make(chan error, 1)
		go func() {
			defer server.Close()
			b, e := nextFrame(server, 65535)
			if e == nil {
				_, e = checkFacts(b, nil)
			}
			if e == nil {
				e = sendFrame(server, []byte{1})
			}
			if e == nil {
				bridgeLease(ctx, server, ring, p)
				e = sendFrame(server, nil)
			}
			finished <- e
		}()
		if e := d.activate(f); e != nil {
			t.Fatal(e)
		}
		packet := func(src, dst string) []byte {
			b := make([]byte, 28)
			b[0] = 0x45
			b[3] = 28
			copy(b[12:], netip.MustParseAddr(src).AsSlice())
			copy(b[16:], netip.MustParseAddr(dst).AsSlice())
			return b
		}
		out, in := packet(f.Local, f.DNS[0]), packet(f.DNS[0], f.Local)
		if _, e := peer.Write(in); e != nil {
			t.Fatal(e)
		}
		if _, e := peer.Write(out); e != nil {
			t.Fatal(e)
		}
		select {
		case b := <-d.packets:
			if !bytes.Equal(b, out) {
				t.Fatal("outbound filter")
			}
		case <-ctx.Done():
			t.Fatal("packet stall")
		}
		if _, e := d.Write(out); e != nil {
			t.Fatal(e)
		}
		if _, e := d.Write(in); e != nil {
			t.Fatal(e)
		}
		b := make([]byte, len(in))
		if _, e := io.ReadFull(peer, b); e != nil || !bytes.Equal(b, in) {
			t.Fatal("inbound filter", e)
		}
		if d.Close() != nil || d.Close() != nil {
			t.Fatal("unclean stop")
		}
		if e := <-finished; e != nil {
			t.Fatal(e)
		}
		peer.Close()
		cancel()
	}
}
func TestLeaseMissingCleanup(t *testing.T) {
	f, p := leaseFixture(t)
	c, s := net.Pipe()
	d := newLeaseDevice(c, "test", p.mtu)
	go func() { defer s.Close(); nextFrame(s, 65535); sendFrame(s, []byte{1}); nextFrame(s, 1500) }()
	if d.activate(f) != nil || d.Close() == nil {
		t.Fatal("missing receipt accepted")
	}
}

func TestDirectLeaseFallback(t *testing.T) {
	var existing []netip.Prefix
	for _, a := range proxyAddresses {
		p, err := planDirect(existing)
		if err != nil || p.local != a.local || p.dns[0] != a.dns {
			t.Fatal("wrong direct pair", err)
		}
		f := newDirectFacts(p)
		b, _ := json.Marshal(f)
		if _, err = checkFacts(b, existing); err != nil {
			t.Fatal(err)
		}
		existing = append(existing, netip.PrefixFrom(a.local, 16).Masked())
		if _, err = checkFacts(b, existing); err == nil {
			t.Fatal("accepted stale pair")
		}
	}
	if _, err := planDirect(existing); err == nil {
		t.Fatal("no free pair")
	}
}
