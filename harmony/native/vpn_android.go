//go:build harmony && arm64

package main

/*
#cgo android LDFLAGS: -lnet_connection
#include <errno.h>
#ifdef __OHOS__
#include <network/netmanager/net_connection.h>
static int bindSocket(int fd, int netID) {
    // BindSocket may accept a stale ID. Never silently move a session to a
    // different network while its DNS and interface facts still refer to this one.
    NetConn_NetHandle network = {0};
    int rc = OH_NetConn_GetDefaultNet(&network);
    if (rc != 0) return rc;
    if (network.netId != netID) return ENETUNREACH;
    return OH_NetConn_BindSocket(fd, &network);
}
#else
static int bindSocket(int fd, int netID) { return ENOTSUP; }
#endif
*/
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/libbox"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"golang.org/x/sys/unix"
)

// protectProcessNet excludes the extension. Pin each dial to the OS network
// captured before VPN creation, including DNS sockets. Never retry unbound.
type underlay int32

func (n underlay) ProtectSocket(fd int) error {
	if rc := C.bindSocket(C.int(fd), C.int(n)); rc != 0 {
		return fmt.Errorf("%w: %w", errBind, syscall.Errno(rc))
	}
	return nil
}

// The VPN client retains its original socket callback across scenario commits.
// All generations of one run share this binding. Publish a new network only
// after the previous engine has stopped, never while a candidate is preparing.
type runProtector struct{ network atomic.Int32 }

func (p *runProtector) ProtectSocket(fd int) error {
	n := underlay(p.network.Load())
	if n <= 0 {
		return syscall.ENETUNREACH
	}
	return n.ProtectSocket(fd)
}

type preparation struct {
	protector *runProtector
	Selection int      `json:"selection"`
	Profile   string   `json:"profile"`
	DNS       []string `json:"dns"`
	NetID     underlay `json:"netId"`
	Base      string   `json:"base"`
}

type session struct {
	profile, compiled string
	network           underlay
}

// Guarded by registry. Only the handle that prepared a session can start it,
// and each handle runs at most one transaction at a time. inflight holds
// that call's done channel, closed once the call no longer touches the core
// or the borrowed TUN fd.
var (
	pending  = make(map[uint32]session)
	inflight = make(map[uint32]chan struct{})
)

// tunnel is what the host passes to VpnConnection.create. Every value comes
// from the compiled TUN inbound, so the system device always matches the engine
// and a later candidate compiled for the same profile keeps the same settings.
type tunnel struct {
	MTU       int      `json:"mtu"`
	Addresses []string `json:"addresses"`
	// One default route per address family present, so the tunnel captures
	// exactly the families the engine serves.
	Routes []string `json:"routes"`
	// The system resolver address: the address after the IPv4 TUN address,
	// the convention shared with the engine's DNS takeover and sing-box libbox
	// (GetDNSServerAddress). The engine answers it by protocol (hijack-dns).
	DNS []string `json:"dns"`
}

func tunnelConfig(data string) (tunnel, error) {
	var root struct {
		Inbounds []struct {
			Type    string   `json:"type"`
			MTU     int      `json:"mtu"`
			Address []string `json:"address"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal([]byte(data), &root); err != nil {
		return tunnel{}, err
	}
	var device tunnel
	count := 0
	for _, in := range root.Inbounds {
		if in.Type != "tun" {
			continue
		}
		count++
		device.MTU = in.MTU
		device.Addresses = in.Address
	}
	if count != 1 {
		return tunnel{}, errors.New("expected one TUN")
	}
	if device.MTU <= 0 {
		return tunnel{}, errors.New("missing TUN MTU")
	}
	if len(device.Addresses) == 0 {
		return tunnel{}, errors.New("missing TUN address")
	}
	families := map[bool]bool{}
	for i, address := range device.Addresses {
		prefix, err := netip.ParsePrefix(address)
		if err != nil {
			return tunnel{}, errors.New("invalid TUN address")
		}
		device.Addresses[i] = prefix.String()
		v4 := prefix.Addr().Is4()
		if !families[v4] {
			families[v4] = true
			unspecified := netip.IPv6Unspecified()
			if v4 {
				unspecified = netip.IPv4Unspecified()
				device.DNS = append(device.DNS, prefix.Addr().Next().String())
			}
			device.Routes = append(device.Routes, netip.PrefixFrom(unspecified, 0).String())
		}
	}
	if len(device.DNS) == 0 {
		return tunnel{}, errors.New("missing IPv4 TUN address for DNS")
	}
	return device, nil
}

//export XDialValidateProfile
func XDialValidateProfile(raw *C.char) *C.char {
	return result(validateDocument(C.GoString(raw)))
}

// Only the shared compiler decides which lines are active and how DNS and traffic are routed.
func validateDocument(raw string) error {
	profile, err := config.ParseProfile([]byte(raw))
	if err != nil || config.ValidateDocumentProfile(profile) != nil {
		return errors.New("invalid profile")
	}
	for _, line := range profile.Lines {
		switch line.Type {
		case config.LineTypeDirect:
		case config.LineTypeVPN:
			if line.VPNServer == "" {
				return errors.New("missing VPN server")
			}
		case config.LineTypeShadowsocks:
			if line.SSServer == "" || line.SSPort < 1 || line.SSPort > 65535 || line.SSMethod == "" || line.SSPass == "" {
				return errors.New("incomplete Shadowsocks line")
			}
		default:
			return errors.New("unsupported line")
		}
	}
	for _, rule := range profile.RuleSets {
		if rule.Type == config.RuleSetTypeURL {
			if err := libbox.ValidateProfileSourceURL(rule.URL); err != nil {
				return err
			}
		} else if rule.Type != config.RuleSetTypeManual {
			return errors.New("unsupported rule set")
		}
	}
	if _, err = config.BuildConnectionPlan(profile); err != nil {
		return errors.New("invalid connection plan")
	}
	return nil
}

// An incomplete account can be stored, but must fail before creating a TUN.
func validateProfile(raw string) error {
	if err := validateDocument(raw); err != nil {
		return err
	}
	p, err := config.ParseRuntimeProfile([]byte(raw))
	if err != nil {
		return errors.New("invalid runtime profile")
	}
	if missingAccount(p) {
		return errors.New("missing enterprise credentials")
	}
	return nil
}

func missingAccount(p *config.Profile) bool {
	line := p.ActiveVPNLine()
	return line != nil && (strings.TrimSpace(line.VPNUsername) == "" || line.VPNPassword == "")
}

// systemDNS keeps only the resolver addresses from the host's DNS list.
// HarmonyOS can report placeholder entries that are not addresses (the
// emulator reports "*"); the shared core rejects a whole snapshot containing
// one, so the platform layer reports address facts only.
func systemDNS(entries []string) []string {
	servers := make([]string, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if _, err := netip.ParseAddr(entry); err == nil {
			servers = append(servers, entry)
		}
	}
	return servers
}

func prepare(core *libbox.Libbox, p preparation) (session, tunnel, error) {
	p.DNS = systemDNS(p.DNS)
	if p.NetID <= 0 || p.Base == "" || len(p.DNS) == 0 {
		return session{}, tunnel{}, errors.New("invalid VPN parameters")
	}
	if err := validateProfile(p.Profile); err != nil {
		return session{}, tunnel{}, err
	}
	if err := core.SetSocketProtector(p.protector); err != nil {
		return session{}, tunnel{}, err
	}
	dns, _ := json.Marshal(p.DNS)
	compiled, err := core.PrepareAndroidConfig(p.Profile, string(dns), p.Base, p.NetID)
	if err != nil {
		return session{}, tunnel{}, errors.New("VPN configuration preparation failed")
	}
	device, err := tunnelConfig(compiled)
	if err != nil {
		return session{}, tunnel{}, err
	}
	// Detect a denied binding before redirecting system traffic.
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return session{}, tunnel{}, err
	}
	defer syscall.Close(fd)
	if err = p.NetID.ProtectSocket(fd); err != nil {
		return session{}, tunnel{}, err
	}
	return session{p.Profile, compiled, p.NetID}, device, nil
}

// claim registers a call so it can run outside the registry lock. The caller
// closes done after its last use of the core; releaseHandle waits for it.
func claim(id uint32) (*libbox.Libbox, chan struct{}, error) {
	core := registry.cores[id]
	if core == nil {
		return nil, nil, errors.New("invalid VPN handle")
	}
	if inflight[id] != nil {
		return nil, nil, errors.New("VPN handle busy")
	}
	done := make(chan struct{})
	inflight[id] = done
	return core, done, nil
}

// finish ends the registration and reports whether the handle survived until
// the call returned.
func finish(id uint32, core *libbox.Libbox) bool {
	delete(inflight, id)
	return registry.cores[id] == core
}

// alive reports whether the handle still owns core.
func alive(id uint32, core *libbox.Libbox) func() bool {
	return func() bool {
		registry.Lock()
		defer registry.Unlock()
		return registry.cores[id] == core
	}
}

// prepareHandle runs one preparation for a handle outside the registry lock.
// run is the preparation step; it receives the claimed core.
func prepareHandle(id uint32, raw string, run func(*libbox.Libbox, preparation) (session, tunnel, error)) (string, error) {
	registry.Lock()
	if _, ok := pending[id]; ok || runs[id] != nil {
		registry.Unlock()
		return "", errors.New("already prepared")
	}
	core, done, err := claim(id)
	registry.Unlock()
	if err != nil {
		return "", err
	}
	defer close(done)
	var p preparation
	var s session
	var device tunnel
	if err = json.Unmarshal([]byte(raw), &p); err != nil {
		err = errors.New("invalid VPN request")
	} else {
		p.protector = &runProtector{}
		p.protector.network.Store(int32(p.NetID))
		if p.Selection != 0 {
			p.Profile, err = scenarioProfile(p.Profile, p.Selection)
		}
		if err == nil {
			s, device, err = run(core, p)
		}
	}
	registry.Lock()
	defer registry.Unlock()
	if !finish(id, core) {
		return "", errors.New("VPN handle released")
	}
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(device)
	if err != nil {
		return "", err
	}
	pending[id] = s
	r := newRun(p, s, links[id])
	r.device = device
	runs[id] = r
	return string(data), nil
}

// XDialPrepare compiles and checks the session without touching system
// traffic. Called from a Node-API worker thread; spec receives the TUN
// parameters for VpnConnection.create and must be freed by the caller.
//
//export XDialPrepare
func XDialPrepare(handle C.uint, raw *C.char, spec **C.char) *C.char {
	if raw == nil || spec == nil {
		return result(errors.New("invalid VPN request"))
	}
	*spec = nil
	data, err := prepareHandle(uint32(handle), C.GoString(raw), prepare)
	if err != nil {
		return result(err)
	}
	*spec = C.CString(data)
	return nil
}

// Only VpnConnection.create hands us this packet device. The sandbox denies
// TUNGETIFF on a working system TUN. Never register a guessed interface name.
// live is checked first: once the handle is released the extension may
// destroy the TUN, so a late start must not touch the fd number again.
func systemTunnel(fd int, live func() bool) libbox.TunOpener {
	return func(options *tun.Options, _ option.TunPlatformOptions) (tun.Tun, error) {
		if !live() {
			return nil, errors.New("VPN handle released")
		}
		dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return nil, err
		}
		options.FileDescriptor = dup
		options.KnownPacketDevice = true
		options.Name = ""
		options.EXP_ExternalConfiguration = true
		device, err := tun.New(*options)
		if err != nil {
			unix.Close(dup)
			return nil, err
		}
		name, err := device.Name()
		if err != nil && !errors.Is(err, syscall.EACCES) {
			device.Close()
			return nil, err
		}
		if name != "" {
			options.Name = name
			if options.InterfaceMonitor != nil {
				options.InterfaceMonitor.RegisterMyInterface(name)
			}
		}
		return device, nil
	}
}

func startSession(core *libbox.Libbox, s session, fd int, live func() bool) error {
	// Libbox duplicates this borrowed fd. The VPN extension owns the original.
	if err := core.SetStablePacketIngress(true); err != nil {
		return err
	}
	core.SetTunFD(fd)
	core.SetTunOpener(systemTunnel(fd, live))
	return startAndVerify(s, func() error {
		return core.StartAndroidSession(s.profile, s.compiled, s.network)
	}, core.AndroidSessionReady)
}

var (
	errExitNotReady = errors.New("VPN exit not ready")
	errPrepare      = errors.New("VPN preparation failed")
	errBind         = errors.New("underlay bind failed")
	errReadiness    = errors.New("exit readiness failed")
	errEngine       = errors.New("VPN session start failed")
)

// Only fixed categories may cross the worker boundary. Preserve typed causes
// until the recovery controller has classified the failure.
func sessionFailure(err error) error {
	for _, category := range []error{errBind, errReadiness, errPrepare, errEngine} {
		if errors.Is(err, category) {
			return category
		}
	}
	return errEngine
}

// A running engine may still have an unreachable exit. Only a verified
// session may complete the connection lease, including on the first start.
func startAndVerify(s session, start func() error, ready func(string, int) (bool, error)) error {
	if err := start(); err != nil {
		return fmt.Errorf("%w: %w", errEngine, err)
	}
	ok, err := ready(s.profile, 10000)
	if err != nil {
		return fmt.Errorf("%w: %w", errReadiness, err)
	}
	if !ok {
		return errExitNotReady
	}
	return nil
}

// startHandle starts the prepared session of a handle outside the registry
// lock. run is the start step; it receives the claimed core and a check that
// the handle is still alive.
func startHandle(id uint32, fd int, run func(*libbox.Libbox, session, int, func() bool) error) error {
	registry.Lock()
	s, ok := pending[id]
	if !ok || fd <= 0 {
		registry.Unlock()
		return errors.New("invalid prepared session or TUN")
	}
	core, done, err := claim(id)
	if err == nil {
		delete(pending, id)
	}
	registry.Unlock()
	if err != nil {
		return err
	}
	defer close(done)
	err = run(core, s, fd, alive(id, core))
	registry.Lock()
	live := finish(id, core)
	registry.Unlock()
	if !live {
		// Released while starting: never leave an engine reading the TUN.
		core.Stop()
		return errors.New("VPN handle released")
	}
	if err != nil {
		return sessionFailure(err)
	}
	return nil
}

// XDialStart starts the prepared session on the system TUN. Called from a
// Node-API worker thread.
//
//export XDialStart
func XDialStart(handle C.uint, fd C.int) *C.char {
	id := uint32(handle)
	return result(startHandle(id, int(fd), func(core *libbox.Libbox, _ session, fd int, live func() bool) error {
		registry.Lock()
		r, link := runs[id], links[id]
		registry.Unlock()
		if r == nil {
			return errors.New("VPN handle released")
		}
		r.fd = fd
		return r.drive(core, link, live)
	}))
}

//export XDialTraffic
func XDialTraffic(handle C.uint) *C.char {
	registry.Lock()
	defer registry.Unlock()
	if core := registry.cores[uint32(handle)]; core != nil {
		return C.CString(core.TrafficTotals())
	}
	return nil
}
