package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"sslcon/session"
)

var errLease = errors.New("网卡服务不可用，请检查安装版本和服务状态。")

// The broker only accepts negotiated IPv4 facts. No library, account, device
// selector or network command can be supplied by a worker.
//
// Session names the variant and is always required. An AnyConnect lease
// carries the gateway's negotiated facts and no proxy servers. A proxy lease
// has no gateway or split lists; its address, MTU and DNS must be one of the
// fixed adapter choices, and Servers lists every proxy address the engine may
// dial. Each variant is re-planned by the broker and bound by the digest.
type leaseFacts struct {
	Session               string
	Local                 string
	Gateway               netip.Addr
	Servers               []netip.Addr
	MTU                   int
	DNS, Include, Exclude []string
	Scope                 []netip.Prefix
	Internet, IPv6        bool
	Digest                [32]byte
}

const (
	leaseAnyConnect = "anyconnect"
	leaseProxy      = "proxy"
	leaseDirect     = "direct"
)

func planDigest(p systemPlan) [32]byte {
	b, _ := json.Marshal([]any{p.local, p.mtu, p.dns, p.routes, p.v6, p.proxy, p.servers})
	return sha256.Sum256(b)
}
func newFacts(s *session.ConnSession, g netip.Addr, scope []netip.Prefix, internet bool, p systemPlan) leaseFacts {
	return leaseFacts{Session: leaseAnyConnect, Local: s.VPNAddress, Gateway: g, MTU: s.MTU, DNS: s.DNS, Include: s.SplitInclude, Exclude: s.SplitExclude, Scope: scope, Internet: internet, IPv6: p.v6, Digest: planDigest(p)}
}

// newProxyFacts describes a lease with no VPN session. The servers are the
// canonical exclusion list the plan was built from.
func newProxyFacts(p systemPlan) leaseFacts {
	dns := make([]string, len(p.dns))
	for i, a := range p.dns {
		dns[i] = a.String()
	}
	return leaseFacts{Session: leaseProxy, Local: p.local.String(), Servers: p.servers, MTU: p.mtu, DNS: dns, Internet: true, IPv6: p.v6, Digest: planDigest(p)}
}
func newDirectFacts(p systemPlan) leaseFacts {
	dns := make([]string, len(p.dns))
	for i, a := range p.dns {
		dns[i] = a.String()
	}
	return leaseFacts{Session: leaseDirect, Local: p.local.String(), MTU: p.mtu, DNS: dns, Internet: true, IPv6: p.v6, Digest: planDigest(p)}
}
func checkFacts(data []byte, existing []netip.Prefix) (systemPlan, error) {
	var f leaseFacts
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if len(data) > 65535 || d.Decode(&f) != nil || d.Decode(new(any)) != io.EOF || len(f.DNS) > 64 || len(f.Scope) > maxScenePrefixes || len(f.Servers) > maxProxyServers {
		return systemPlan{}, errLease
	}
	var p systemPlan
	var e error
	switch f.Session {
	case leaseAnyConnect:
		if !f.Gateway.Is4() || !f.Gateway.IsGlobalUnicast() || len(f.Servers) != 0 {
			return systemPlan{}, errLease
		}
		s := &session.ConnSession{VPNAddress: f.Local, MTU: f.MTU, DNS: f.DNS, SplitInclude: f.Include, SplitExclude: f.Exclude}
		p, e = planDial(s, f.Gateway, existing, f.Scope, f.Internet)
	case leaseProxy:
		// Full capture only: no gateway, scope or gateway split lists.
		if f.Gateway.IsValid() || !f.Internet || f.Scope != nil || f.Include != nil || f.Exclude != nil || len(f.DNS) != 1 || f.MTU != proxyMTU {
			return systemPlan{}, errLease
		}
		local, le := netip.ParseAddr(f.Local)
		dns, de := netip.ParseAddr(f.DNS[0])
		if le != nil || de != nil {
			return systemPlan{}, errLease
		}
		p, e = planProxyAt(proxyAddress{local, dns}, f.Servers, existing)
	case leaseDirect:
		// Direct sessions have no gateway, scope or proxy exclusions. The
		// service independently selects the first unclaimed pair.
		if f.Gateway.IsValid() || len(f.Servers) != 0 || f.Scope != nil || f.Include != nil || f.Exclude != nil || len(f.DNS) != 1 || f.MTU != proxyMTU || !f.Internet {
			return systemPlan{}, errLease
		}
		p, e = planDirect(existing)
		if e != nil || f.Local != p.local.String() || f.DNS[0] != p.dns[0].String() {
			return systemPlan{}, errLease
		}
	default:
		return systemPlan{}, errLease
	}
	p.v6 = f.IPv6 && f.Internet
	if e != nil || f.IPv6 != p.v6 || planDigest(p) != f.Digest {
		return systemPlan{}, errLease
	}
	return p, nil
}

// Length zero is reserved for disconnect and the verified cleanup receipt.
func sendFrame(c net.Conn, b []byte) error {
	if len(b) > 65535 {
		return errLease
	}
	buf := make([]byte, 2+len(b))
	binary.BigEndian.PutUint16(buf, uint16(len(b)))
	copy(buf[2:], b)
	if e := c.SetWriteDeadline(time.Now().Add(5 * time.Second)); e != nil {
		return e
	}
	n, e := c.Write(buf)
	if e == nil && n != len(buf) {
		return io.ErrShortWrite
	}
	return e
}
func nextFrame(r io.Reader, limit int) ([]byte, error) {
	var h [2]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return nil, e
	}
	n := int(binary.BigEndian.Uint16(h[:]))
	if n > limit {
		return nil, errLease
	}
	b := make([]byte, n)
	_, e := io.ReadFull(r, b)
	return b, e
}

// An independent reader keeps a full application queue from blocking cleanup.
type leaseDevice struct {
	pipe                   net.Conn
	name                   string
	mtu                    int
	packets                chan []byte
	done                   chan struct{}
	mu                     sync.Mutex
	online, closing, clean bool
	once                   sync.Once
	closeErr               error
}

func newLeaseDevice(c net.Conn, name string, mtu int) *leaseDevice {
	return &leaseDevice{pipe: c, name: name, mtu: mtu, packets: make(chan []byte, 128), done: make(chan struct{})}
}
func (d *leaseDevice) activate(f leaseFacts) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing || d.online {
		return errLease
	}
	b, e := json.Marshal(f)
	if e != nil || sendFrame(d.pipe, b) != nil {
		return errLease
	}
	d.online = true
	d.pipe.SetReadDeadline(time.Now().Add(15 * time.Second))
	ack, err := nextFrame(d.pipe, 1)
	if err != nil || !bytes.Equal(ack, []byte{1}) {
		d.clean = err == nil && len(ack) == 0
		close(d.packets)
		close(d.done)
		return errLease
	}
	d.pipe.SetReadDeadline(time.Time{})
	go d.receive()
	return nil
}
func (d *leaseDevice) receive() {
	defer close(d.done)
	defer close(d.packets)
	for {
		b, e := nextFrame(d.pipe, d.mtu)
		if e != nil {
			return
		}
		if len(b) == 0 {
			d.clean = true
			return
		}
		if len(b) < 20 {
			return
		}
		select {
		case d.packets <- b:
		default:
		}
	}
}
func (d *leaseDevice) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing || !d.online || len(p) < 20 || len(p) > d.mtu {
		return 0, errLease
	}
	if err := sendFrame(d.pipe, p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (d *leaseDevice) ReadPacket() ([]byte, func(), error) {
	b, ok := <-d.packets
	if !ok {
		return nil, nil, io.EOF
	}
	return b, func() {}, nil
}
func (d *leaseDevice) Read(b []byte) (int, error) {
	p, _, err := d.ReadPacket()
	if len(p) > len(b) {
		return 0, io.ErrShortBuffer
	}
	return copy(b, p), err
}
func (d *leaseDevice) Name() (string, error) { return d.name, nil }
func (d *leaseDevice) Start() error          { return nil }
func (d *leaseDevice) Close() error {
	d.once.Do(func() {
		d.mu.Lock()
		d.closing = true
		online := d.online
		d.mu.Unlock()
		defer d.pipe.Close()
		if !online {
			close(d.packets)
			close(d.done)
			return
		}
		d.pipe.SetReadDeadline(time.Now().Add(12 * time.Second))
		_ = sendFrame(d.pipe, nil)
		<-d.done
		if !d.clean {
			d.closeErr = errLease
		}
	})
	return d.closeErr
}

// The server owns the ring until both packet directions have stopped. Only
// service-generated policy can authorize a source/destination pair.
func bridgeLease(ctx context.Context, c net.Conn, device io.ReadWriteCloser, plan systemPlan) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() {
		defer cancel()
		buf := make([]byte, 65535)
		for ctx.Err() == nil {
			n, e := device.Read(buf)
			if e != nil {
				return
			}
			if plan.accepts(buf[:n], false) && sendFrame(c, buf[:n]) != nil {
				return
			}
		}
	})
	wg.Go(func() {
		defer cancel()
		for ctx.Err() == nil {
			b, e := nextFrame(c, plan.mtu)
			if e != nil || len(b) == 0 {
				return
			}
			if !plan.accepts(b, true) {
				continue
			}
			if _, e = device.Write(b); e != nil {
				return
			}
		}
	})
	<-ctx.Done()
	c.SetReadDeadline(time.Now())
	device.Close()
	wg.Wait()
}
