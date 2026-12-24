package main

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tun "github.com/sagernet/sing-tun"
	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

// Separate from the production WFP control plane. One installation per edition.
func brokerName() string {
	if employeeProfile != "" {
		return "XDialWintunEmployee"
	}
	return "XDialWintunPublic"
}
func brokerPipe() string { return `\\.\pipe\` + brokerName() + "-" + runningRevision() }

const brokerDescription = "仅维护 XDial 实验网卡。连接由用户在托盘发起。"

func brokerDisplay() string {
	// Windows requires unique service display names for side-by-side installations.
	if employeeProfile == "" {
		return "XDial (Public)"
	}
	return "XDial"
}

// The fixed image path of this edition's service installation.
func installedImage() (string, bool) {
	root, e := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return filepath.Join(root, brokerName(), installedGUI), e == nil
}
func installedHome() bool {
	image, ok := installedImage()
	exe, err := os.Executable()
	return ok && err == nil && runningRevision() != "unknown" && strings.EqualFold(exe, image)
}

// The command line prefix the service was registered with. The bound
// desktop user's SID follows it.
func brokerCommand(image string) string { return windows.EscapeArg(image) + " -adapter-service " }

// processIdentity returns the SID of a process that is allowed to represent
// the interactive desktop user. UAC's "Never notify" policy makes the shell
// and its children elevated even for ordinary launches, so callers must state
// whether that token shape is valid for their operation. Adapter requests require the installed
// image. Updates stream bytes and require independent release verification.
func processIdentity(pid uint32, sameImage, allowElevated bool) (string, error) {
	if pid == 0 {
		return "", errLease
	}
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return "", e
	}
	defer windows.CloseHandle(h)
	var t windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t) != nil {
		return "", errLease
	}
	defer t.Close()
	u, e := t.GetTokenUser()
	if e != nil || u.User.Sid == nil || (!allowElevated && t.IsElevated()) {
		return "", errLease
	}
	if sameImage {
		exe, e := os.Executable()
		buf := make([]uint16, 32768)
		size := uint32(len(buf))
		if e != nil || windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil || !strings.EqualFold(exe, windows.UTF16ToString(buf)) {
			return "", errLease
		}
	}
	return u.User.Sid.String(), nil
}
func brokerInstall(remove bool) error {
	if !installedHome() || !windows.GetCurrentProcessToken().IsElevated() {
		return errLease
	}
	m, e := mgr.Connect()
	if e != nil {
		return e
	}
	defer m.Disconnect()
	exe, _ := os.Executable()
	if remove {
		_, e := removeBroker(m, exe)
		return e
	}
	// Use the interactive shell even when a different administrator elevates setup.
	shell, _, _ := user32.NewProc("GetShellWindow").Call()
	if shell == 0 {
		return errInstallOwner
	}
	var pid uint32
	windows.GetWindowThreadProcessId(windows.HWND(shell), &pid)
	sid, e := installDesktopUser(pid, processIdentity)
	if e != nil {
		return e
	}
	// An interrupted install can leave a service after file rollback. Never
	// start or rebind it unless both the image and desktop owner match.
	if existing, openErr := m.OpenService(brokerName()); openErr == nil {
		defer existing.Close()
		bound, ok := brokerUser(existing, exe)
		if !canRecoverBroker(sid, bound, ok) {
			return errInstallOwner
		}
		if !startBroker(existing) {
			return windows.ERROR_SERVICE_EXISTS
		}
		return nil
	} else if openErr != windows.ERROR_SERVICE_DOES_NOT_EXIST {
		return errInstallOwner
	}
	s, e := m.CreateService(brokerName(), exe, mgr.Config{StartType: mgr.StartAutomatic, DisplayName: brokerDisplay(), Description: brokerDescription}, "-adapter-service", sid)
	if e != nil {
		return e
	}
	defer s.Close()
	if s.Start() != nil || !waitBroker(s, svc.Running) {
		s.Control(svc.Stop)
		waitBroker(s, svc.Stopped)
		s.Delete()
		return errLease
	}
	return nil
}

// removeBroker stops and deletes this edition's service and returns the
// desktop user it was bound to, or "" when no service is registered.
func removeBroker(m *mgr.Mgr, exe string) (string, error) {
	s, e := m.OpenService(brokerName())
	if e == windows.ERROR_SERVICE_DOES_NOT_EXIST {
		return "", nil
	}
	if e != nil {
		return "", e
	}
	defer s.Close()
	sid, ok := brokerUser(s, exe)
	if !ok || !stopBroker(s) {
		return "", errLease
	}
	return sid, s.Delete()
}

// brokerRemoveWithData is the uninstaller's -remove-adapter -delete-data.
// A running tray refuses before anything changes. Data removal only starts
// after the service is gone, so a failed uninstall never loses data.
func brokerRemoveWithData() int {
	if !installedHome() || !windows.GetCurrentProcessToken().IsElevated() {
		return 1
	}
	if trayActive() {
		return dataInUse
	}
	m, e := mgr.Connect()
	if e != nil {
		return 1
	}
	exe, _ := os.Executable()
	sid, e := removeBroker(m, exe)
	m.Disconnect()
	if e != nil {
		return 1
	}
	return removeDesktopData(sid)
}

// ownBroker accepts only the service registered for this image and one
// well-formed desktop user.
func ownBroker(s *mgr.Service, image string) bool {
	_, ok := brokerUser(s, image)
	return ok
}
func brokerUser(s *mgr.Service, image string) (string, bool) {
	cfg, e := s.Config()
	if e != nil {
		return "", false
	}
	sid, ok := boundSID(cfg.BinaryPathName, brokerCommand(image))
	if !ok {
		return "", false
	}
	parsed, e := windows.StringToSid(sid)
	return sid, e == nil && parsed.String() == sid
}

// stopBroker is shared by uninstallation and in-place upgrade. Stopping
// withdraws any session and releases the adapter before the image is freed.
func stopBroker(s *mgr.Service) bool {
	if _, e := s.Control(svc.Stop); e != nil && e != windows.ERROR_SERVICE_NOT_ACTIVE {
		return false
	}
	return waitBroker(s, svc.Stopped)
}
func startBroker(s *mgr.Service) bool {
	if e := s.Start(); e != nil && e != windows.ERROR_SERVICE_ALREADY_RUNNING {
		return false
	}
	return waitBroker(s, svc.Running)
}
func waitBroker(s *mgr.Service, want svc.State) bool {
	for until := time.Now().Add(30 * time.Second); time.Now().Before(until); time.Sleep(150 * time.Millisecond) {
		st, e := s.Query()
		if e != nil {
			return false
		}
		if st.State == want {
			return true
		}
		if st.State == svc.Stopped {
			return false
		}
	}
	return false
}
func brokerPID() uint32 {
	m, e := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if e != nil {
		return 0
	}
	defer windows.CloseServiceHandle(m)
	h, e := windows.OpenService(m, wide(brokerName()), windows.SERVICE_QUERY_STATUS)
	if e != nil {
		return 0
	}
	defer windows.CloseServiceHandle(h)
	st, e := (&mgr.Service{Handle: h}).Query()
	if e != nil || st.State != svc.Running {
		return 0
	}
	return st.ProcessId
}
func pipePID(c net.Conn, server bool) uint32 {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0
	}
	var pid uint32
	get := windows.GetNamedPipeClientProcessId
	if server {
		get = windows.GetNamedPipeServerProcessId
	}
	if get(windows.Handle(f.Fd()), &pid) != nil {
		return 0
	}
	return pid
}
func acquireBroker(ctx context.Context) (net.Conn, winipcfg.LUID, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c, e := winio.DialPipeAccess(ctx, brokerPipe(), windows.GENERIC_READ|windows.FILE_WRITE_DATA)
	if e != nil {
		return nil, 0, errLease
	}
	pid := pipePID(c, true)
	if pid == 0 || pid != brokerPID() {
		c.Close()
		return nil, 0, errLease
	}
	c.SetReadDeadline(time.Now().Add(4 * time.Second))
	b, e := nextFrame(c, 8)
	if e != nil || len(b) != 8 || binary.BigEndian.Uint64(b) == 0 {
		c.Close()
		return nil, 0, errLease
	}
	c.SetReadDeadline(time.Time{})
	return c, winipcfg.LUID(binary.BigEndian.Uint64(b)), nil
}

type adapterService struct{ sid string }

func brokerConfig(sid string) *winio.PipeConfig {
	// Grant the owner read and data write but not FILE_CREATE_PIPE_INSTANCE.
	return &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;0x12008b;;;" + sid + ")", InputBufferSize: 262144, OutputBufferSize: 262144}
}
func (s adapterService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 30000}
	sid, e := windows.StringToSid(s.sid)
	if e != nil || sid.String() != s.sid {
		return false, 1
	}

	listener, e := winio.ListenPipe(brokerPipe(), brokerConfig(s.sid))
	if e != nil {
		return false, 2
	}
	defer listener.Close()
	o, e := tun.NewXDialAdapterOwner(ownerAlias(s.sid))
	if e != nil {
		return false, 3
	}
	defer o.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Keep one serialized adapter owner. Updates have their own listener,
	// so a long-lived lease never holds up the installer control channel.
	var updates net.Listener
	if employeeProfile != "" && updateBase != "" {
		cleanPreviousStage(ctx)
		updates, e = winio.ListenPipe(updatePipe(), brokerConfig(s.sid))
		if e != nil {
			return false, 5
		}
	}
	var wg sync.WaitGroup
	done := make(chan struct{}, 2)
	start := func(l net.Listener, serve func(net.Conn) bool) {
		wg.Add(1)
		go func() { defer wg.Done(); serveBrokerChannel(ctx, l, serve); done <- struct{}{} }()
	}
	start(listener, func(c net.Conn) bool { return s.serve(ctx, c, o) })
	if updates != nil {
		start(updates, func(c net.Conn) bool { s.serveUpdate(ctx, c); return true })
	}
	defer func() {
		cancel()
		listener.Close()
		if updates != nil {
			updates.Close()
		}
		wg.Wait()
	}()
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- running
	for {
		select {
		case <-done:
			return false, 4
		case r := <-requests:
			switch r.Cmd {
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 20000}
				return false, 0
			case svc.Interrogate:
				status <- running
			}
		}
	}
}
func (s adapterService) serve(ctx context.Context, c net.Conn, o *tun.XDialAdapterOwner) bool {
	pid := pipePID(c, false)
	sid, e := processIdentity(pid, true, true)
	if e != nil || sid != s.sid {
		return true
	}
	c.SetReadDeadline(time.Now().Add(90 * time.Second))
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if sendFrame(c, binary.BigEndian.AppendUint64(nil, o.LUID())) != nil {
		return true
	}
	body, e := nextFrame(c, 65535)
	if e != nil {
		return true
	}
	rows, e := winipcfg.GetIPForwardTable2(windows.AF_INET)
	if e != nil {
		return true
	}
	existing := make([]netip.Prefix, 0, len(rows))
	for _, row := range rows {
		existing = append(existing, row.DestinationPrefix.Prefix())
	}
	p, e := checkFacts(body, existing)
	if e != nil || ctx.Err() != nil {
		finishBroker(c)
		return true
	}
	dev, e := o.OpenSession(uint32(p.mtu))
	if e != nil {
		finishBroker(c)
		return true
	}
	a := &systemAdapter{id: winipcfg.LUID(o.LUID()), plan: p, dev: dev}
	if a.configure(ctx) && ctx.Err() == nil && sendFrame(c, []byte{1}) == nil {
		c.SetReadDeadline(time.Time{})
		bridgeLease(ctx, c, dev, p)
	}
	// Never acknowledge or reuse a dirty interface. A failed rollback stops
	// the service and releases the owning handle as the last resort.
	clean := a.withdrawLease()
	dev.Close()
	if clean {
		finishBroker(c)
	}
	return clean
}
func (a *systemAdapter) withdrawLease() bool {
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
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		rows, e := winipcfg.GetIPForwardTable2(windows.AF_INET)
		if e != nil {
			continue
		}
		clear := true
		for _, row := range rows {
			if row.InterfaceLUID == a.id && a.plan.allowed.ContainsPrefix(row.DestinationPrefix.Prefix()) {
				clear = false
				break
			}
		}
		_, ipErr := a.id.IPAddress(a.plan.local)
		dns, e := a.id.DNS()
		if clear && ipErr == windows.ERROR_NOT_FOUND && e == nil && (systemPlan{}).checkDNS(dns) == nil && a.v6Clear() {
			return true
		}
	}
	return false
}

// Do not destroy the final pipe instance before the worker has consumed
// the cleanup receipt. A healthy worker closes its end after reading it.
func finishBroker(c net.Conn) {
	if sendFrame(c, nil) == nil {
		c.SetReadDeadline(time.Now().Add(time.Second))
		var b [1]byte
		_, _ = c.Read(b[:])
	}
}

func serveBrokerChannel(ctx context.Context, l net.Listener, serve func(net.Conn) bool) {
	for ctx.Err() == nil {
		c, err := l.Accept()
		if err != nil {
			return
		}
		valid := serve(c)
		c.Close()
		if !valid {
			return
		}
	}
}
