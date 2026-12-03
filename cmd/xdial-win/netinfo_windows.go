//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowsInterfaceSnapshot struct {
	Name  string `json:"name"`
	Index int    `json:"index"`
	Type  string `json:"type"`
}

type windowsNetworkSnapshot struct {
	DefaultName    string
	DefaultIndex   int
	InterfacesJSON string
	SystemDNS      []string
}

func captureWindowsNetworkSnapshot() (*windowsNetworkSnapshot, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("enumerate network interfaces: %w", err)
	}

	adapters, _ := getWindowsAdapterAddresses()

	var (
		defaultName  string
		defaultIndex int
		dnsServers   []string
		seenDNS      = map[string]bool{}
		adapterTypes = map[int]string{}
	)

	for _, aa := range adapters {
		idx := int(aa.IfIndex)
		switch aa.IfType {
		case windows.IF_TYPE_IEEE80211:
			adapterTypes[idx] = "wifi"
		case windows.IF_TYPE_ETHERNET_CSMACD:
			adapterTypes[idx] = "ethernet"
		default:
			adapterTypes[idx] = "other"
		}

		if aa.OperStatus != windows.IfOperStatusUp {
			continue
		}
		if aa.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK {
			continue
		}
		if aa.FirstGatewayAddress != nil {
			if defaultName == "" {
				defaultName = windows.UTF16PtrToString(aa.FriendlyName)
				defaultIndex = idx
			}
			for dnsAddr := aa.FirstDnsServerAddress; dnsAddr != nil; dnsAddr = dnsAddr.Next {
				raw, err := dnsAddr.Address.Sockaddr.Sockaddr()
				if err != nil {
					continue
				}
				switch sa := raw.(type) {
				case *syscall.SockaddrInet4:
					ip := netip.AddrFrom4(sa.Addr)
					if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
						continue
					}
					s := ip.String()
					if !seenDNS[s] {
						seenDNS[s] = true
						dnsServers = append(dnsServers, s)
					}
				}
			}
		}
	}

	snapshots := make([]windowsInterfaceSnapshot, 0, len(ifaces))
	var fallbackName string
	var fallbackIndex int
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		ifType := adapterTypes[iface.Index]
		if ifType == "" {
			ifType = "other"
		}
		snapshots = append(snapshots, windowsInterfaceSnapshot{
			Name:  iface.Name,
			Index: iface.Index,
			Type:  ifType,
		})
		if defaultName == "" && iface.Flags&net.FlagLoopback == 0 {
			defaultName = iface.Name
			defaultIndex = iface.Index
		}
		if fallbackName == "" {
			fallbackName = iface.Name
			fallbackIndex = iface.Index
		}
	}

	if defaultName == "" {
		defaultName = fallbackName
		defaultIndex = fallbackIndex
	}
	if defaultName == "" {
		return nil, fmt.Errorf("no active Windows network interface found")
	}
	if len(dnsServers) == 0 {
		// Fallback unicast IPv4 DNS only for GenerateTransparentProxySession validation;
		// Direct resolution uses sing-box's native Windows local resolver (resolv_windows.go).
		dnsServers = []string{"223.5.5.5"}
	}

	raw, err := json.Marshal(snapshots)
	if err != nil {
		return nil, err
	}
	return &windowsNetworkSnapshot{
		DefaultName:    defaultName,
		DefaultIndex:   defaultIndex,
		InterfacesJSON: string(raw),
		SystemDNS:      dnsServers,
	}, nil
}

func getWindowsAdapterAddresses() ([]*windows.IpAdapterAddresses, error) {
	size := uint32(15000)
	for {
		buf := make([]byte, size)
		const flags = windows.GAA_FLAG_INCLUDE_PREFIX | windows.GAA_FLAG_INCLUDE_GATEWAYS
		err := windows.GetAdaptersAddresses(
			syscall.AF_UNSPEC,
			flags,
			0,
			(*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])),
			&size,
		)
		if err == nil {
			if size == 0 {
				return nil, nil
			}
			var out []*windows.IpAdapterAddresses
			for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
				out = append(out, aa)
			}
			return out, nil
		}
		if errno, ok := err.(syscall.Errno); !ok || errno != windows.ERROR_BUFFER_OVERFLOW {
			return nil, os.NewSyscallError("GetAdaptersAddresses", err)
		}
		if size <= uint32(len(buf)) {
			return nil, os.NewSyscallError("GetAdaptersAddresses", err)
		}
	}
}
