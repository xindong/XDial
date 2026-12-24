//go:build windows

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"math/bits"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Winsock sets IP_UNICAST_IF in network byte order and reads it in host order.
const ipUnicastIF = 31

// IPV6_UNICAST_IF uses host byte order in both directions.
const ipv6UnicastIF = 31

// socketFamily reads the address family of a socket before it is bound.
func socketFamily(h syscall.Handle) int32 {
	var info windows.WSAProtocolInfo
	size := int32(unsafe.Sizeof(info))
	if syscall.Getsockopt(h, syscall.SOL_SOCKET, 0x2005 /* SO_PROTOCOL_INFOW */, (*byte)(unsafe.Pointer(&info)), &size) != nil {
		return syscall.AF_INET
	}
	return info.AddressFamily
}

func uplinkSource(nic *net.Interface) (netip.Addr, error) {
	var source netip.Addr
	current, err := net.InterfaceByIndex(nic.Index)
	if err != nil || current.Flags&net.FlagUp == 0 || current.Name != nic.Name || current.HardwareAddr.String() != nic.HardwareAddr.String() {
		return source, errors.New("uplink changed")
	}
	addresses, err := current.Addrs()
	if err != nil {
		return source, errors.New("uplink addresses unavailable")
	}
	for _, a := range addresses {
		p, e := netip.ParsePrefix(a.String())
		if e != nil || !p.Addr().Is4() || !p.Addr().IsGlobalUnicast() {
			continue
		}
		if source.IsValid() {
			return netip.Addr{}, errors.New("ambiguous uplink address")
		}
		source = p.Addr()
	}
	if !source.IsValid() {
		return source, errors.New("no uplink IPv4 address")
	}
	return source, nil
}

func physicalBinding(nic *net.Interface, source netip.Addr) uplinkBinding {
	return uplinkBinding{source: source, read: func() (netip.Addr, error) { return uplinkSource(nic) }}
}

func bindUplink(nic *net.Interface, source netip.Addr) func(int) error {
	binding := physicalBinding(nic, source)
	return func(fd int) error {
		if err := binding.check(); err != nil {
			return errors.New("uplink source changed")
		}
		h := syscall.Handle(fd)
		if socketFamily(h) == syscall.AF_INET6 {
			// IPV6_UNICAST_IF takes the index in host byte order.
			if err := syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, ipv6UnicastIF, nic.Index); err != nil {
				return errors.New("uplink selection failed")
			}
			got, err := syscall.GetsockoptInt(h, syscall.IPPROTO_IPV6, ipv6UnicastIF)
			if err != nil || got != nic.Index {
				return errors.New("uplink readback failed")
			}
			return nil
		}
		wireIndex := bits.ReverseBytes32(uint32(nic.Index))
		if err := syscall.SetsockoptInt(h, syscall.IPPROTO_IP, ipUnicastIF, int(wireIndex)); err != nil {
			return errors.New("uplink selection failed")
		}
		got, err := syscall.GetsockoptInt(h, syscall.IPPROTO_IP, ipUnicastIF)
		if err != nil || got != nic.Index {
			return errors.New("uplink readback failed")
		}
		return nil
	}
}

// No HTTP requests or credentials are sent. Use the same numeric target and
// per-socket policy for the verified probe and the separate tunnel connection.
func probeUplink(ctx context.Context, nic *net.Interface, host, server string, gateway netip.Addr) (func(int) error, error) {
	source, err := uplinkSource(nic)
	if err != nil {
		return nil, err
	}
	port := "443"
	if strings.Contains(server, ":") {
		_, port, err = net.SplitHostPort(server)
		if err != nil || port == "" {
			return nil, errors.New("invalid gateway port")
		}
	}
	control := bindUplink(nic, source)
	d := net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error {
		var result error
		if e := raw.Control(func(fd uintptr) { result = control(int(fd)) }); e != nil {
			return e
		}
		return result
	}}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(gateway.String(), port))
	if err != nil {
		return nil, errors.New("uplink TCP check failed")
	}
	defer conn.Close()
	if conn.LocalAddr().(*net.TCPAddr).AddrPort().Addr().Unmap() != source {
		return nil, errors.New("unexpected uplink source")
	}
	secure := tls.Client(conn, &tls.Config{ServerName: host})
	if secure.HandshakeContext(ctx) != nil || len(secure.ConnectionState().VerifiedChains) == 0 {
		return nil, errors.New("uplink TLS verification failed")
	}
	return control, nil
}
