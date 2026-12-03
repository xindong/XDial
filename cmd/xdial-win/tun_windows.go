//go:build windows

package main

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unsafe"

	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"golang.org/x/sys/windows"
)

const (
	tunInterfaceName = "XDialTun"
	tunIPv4CIDR      = "172.19.0.1/30"
	tunMTU           = 1400
)

var (
	procShellExecuteW = modShell32.NewProc("ShellExecuteW")
)

func isProcessElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// relaunchElevated triggers a Windows UAC elevation prompt to start XDial.exe
// as Administrator with the given command-line arguments.
func relaunchElevated(args []string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exePath)
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, syscall.EscapeArg(a))
	}
	params, _ := syscall.UTF16PtrFromString(strings.Join(quoted, " "))
	dir, _ := syscall.UTF16PtrFromString(filepath.Dir(exePath))

	r, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(params)),
		uintptr(unsafe.Pointer(dir)),
		1, // SW_SHOWNORMAL
	)
	if r <= 32 {
		return fmt.Errorf("未取得系統管理員權限（使用者已取消 UAC 或系統拒絕，錯誤碼 %d）", r)
	}
	return nil
}

// relaunchElevatedWithTUN triggers a Windows UAC elevation prompt to restart
// XDial.exe as Administrator with TUN mode enabled and auto-connect.
func relaunchElevatedWithTUN(extraArgs ...string) error {
	args := append([]string{"--replace-instance", "--auto-connect", "--open-ui", "--no-auto-elevate"}, extraArgs...)
	return relaunchElevated(args)
}

// windowsTunOpener opens a real Wintun virtual adapter using sing-tun's built-in
// memory-loaded signed wintun.dll. Never wrap the returned tun.Tun because
// sing-tun type-asserts tun.WinTun internally.
func windowsTunOpener(options *tun.Options, _ option.TunPlatformOptions) (tun.Tun, error) {
	if !isProcessElevated() {
		return nil, fmt.Errorf("TUN 模式需要以系統管理員權限執行")
	}
	return tun.New(*options)
}

func resolveVPNExcludeCIDRs(servers []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(cidr string) {
		if cidr != "" && !seen[cidr] {
			seen[cidr] = true
			out = append(out, cidr)
		}
	}
	for _, raw := range servers {
		host := extractServerHost(raw)
		if host == "" {
			continue
		}
		if ip := net.ParseIP(host); ip != nil {
			if ip4 := ip.To4(); ip4 != nil {
				add(ip4.String() + "/32")
			}
			continue
		}
		ips, err := net.LookupIP(host)
		if err != nil {
			continue
		}
		for _, ip := range ips {
			if ip4 := ip.To4(); ip4 != nil {
				add(ip4.String() + "/32")
			}
		}
	}
	return out
}

func extractServerHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return u.Hostname()
		}
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(s, "[]")
}

// detectLocalLANExcludeCIDRs finds the physical default adapter's IPv4 subnet
// (e.g. 192.168.1.0/24) so local LAN devices (printer, router, SMB) stay reachable
// without interfering with corporate VPN CIDRs like 10.0.0.0/8.
func detectLocalLANExcludeCIDRs(defaultIfaceIndex int) []string {
	out := []string{
		"169.254.0.0/16",
		"224.0.0.0/4",
		"255.255.255.255/32",
	}
	if defaultIfaceIndex <= 0 {
		return out
	}
	iface, err := net.InterfaceByIndex(defaultIfaceIndex)
	if err != nil {
		return out
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return out
	}
	seen := map[string]bool{}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
			continue
		}
		ones, bits := ipNet.Mask.Size()
		if bits != 32 || ones < 16 {
			// Only exclude specific LAN subnets (/16 or smaller, like /24),
			// never broad /8 ranges that may overlap corporate VPN routes.
			continue
		}
		prefix, err := netip.ParsePrefix(fmt.Sprintf("%s/%d", ip4.Mask(ipNet.Mask).String(), ones))
		if err != nil {
			continue
		}
		s := prefix.Masked().String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func processNameToWindowsRegex(name string) string {
	clean := strings.TrimSpace(name)
	clean = strings.TrimPrefix(clean, `.\`)
	clean = strings.TrimPrefix(clean, `./`)
	if clean == "" {
		return ""
	}
	return `(?i)(?:^|[\\/])` + regexp.QuoteMeta(clean) + `$`
}
