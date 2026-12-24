package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	errCancelled = errors.New("connection cancelled")
	errLost      = errors.New("session ended")
	errCleanup   = errors.New("cleanup not verified")
	errRoute     = errors.New("route unavailable")
	errPreflight = errors.New("uplink preflight failed")
	errRejected  = errors.New("credentials or certificate rejected")
)

func trayExit(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errInstallOwner):
		return installOwnerRefused
	case errors.Is(err, errCleanup):
		return exitCleanup
	case errors.Is(err, errCancelled):
		return exitCancelled
	case errors.Is(err, errLost):
		return exitLost
	case errors.Is(err, errRoute):
		return exitRoute
	case errors.Is(err, errOffline):
		return exitOffline
	case errors.Is(err, errMoved):
		return exitMoved
	case errors.Is(err, errPreflight):
		return exitPreflight
	case errors.Is(err, errRejected):
		return exitRejected
	default:
		return 1
	}
}

type trayOptions struct {
	dir    string
	target netip.Prefix
	uplink uint
	rules  bool
}

func (o trayOptions) args(id string) string {
	args := []string{"-tray-worker", id, "-configuration", o.dir, "-route", o.target.String(), "-uplink", strconv.Itoa(int(o.uplink))}
	if o.rules {
		args = append(args, "-tray-rules")
	}
	return windows.ComposeCommandLine(args)
}
func wide(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

// No stream crosses the UAC boundary. Each event carries one bit.
// The worker watches the tray process independently of the Stop event.
type traySession struct {
	resources                                                                                                    string
	probes                                                                                                       *probeChannel
	active                                                                                                       *activeConnection
	proc, ready, stop, verified, starting, cleaned, resume, checking, restored, gateway, focus, failed, stopping windows.Handle
}

func (s *traySession) close() {
	s.probes.close()
	s.releaseGateway()
	for _, h := range []windows.Handle{s.proc, s.ready, s.stop, s.verified, s.starting, s.cleaned, s.resume, s.checking, s.restored, s.focus, s.failed, s.stopping} {
		if h != 0 {
			windows.CloseHandle(h)
		}
	}
	*s = traySession{}
}
func eventKey(id, suffix string) *uint16 { return wide("Local\\XDial-Wintun-" + id + "-" + suffix) }
func (s *traySession) signals(id string, create bool) error {
	type signal struct {
		name   string
		handle *windows.Handle
	}
	items := []signal{
		{"ready", &s.ready}, {"stop", &s.stop}, {"verified", &s.verified}, {"starting", &s.starting},
		{"cleaned", &s.cleaned}, {"resume", &s.resume}, {"checking", &s.checking}, {"restored", &s.restored},
	}
	if strings.HasPrefix(id, "system-") {
		items = append(items, signal{"focus", &s.focus}, signal{"failed", &s.failed}, signal{"stopping", &s.stopping})
	}
	for _, item := range items {
		var err error
		if create {
			manual := uint32(1)
			if item.name == "resume" || item.name == "focus" {
				manual = 0
			}
			*item.handle, err = windows.CreateEvent(nil, manual, 0, eventKey(id, item.name))
		} else {
			access := uint32(windows.EVENT_MODIFY_STATE)
			if item.name == "stop" || item.name == "resume" || item.name == "focus" {
				access = windows.SYNCHRONIZE
			}
			*item.handle, err = windows.OpenEvent(access, false, eventKey(id, item.name))
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func (s *traySession) create(id string) error { return s.signals(id, true) }
func (s *traySession) attach(id string) error {
	pid, nonce, ok := strings.Cut(id, "-")
	n, e := strconv.ParseUint(pid, 10, 32)
	if !ok || e != nil || n == 0 || len(nonce) != 26 || strings.Trim(nonce, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return errCancelled
	}
	s.proc, e = windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(n))
	if e != nil {
		return errCancelled
	}
	var token windows.Token
	if windows.OpenProcessToken(s.proc, windows.TOKEN_QUERY, &token) != nil {
		return errCancelled
	}
	defer token.Close()
	parent, e := token.GetTokenUser()
	if e != nil {
		return errCancelled
	}
	self, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil || !self.User.Sid.Equals(parent.User.Sid) {
		return errCancelled
	}
	path := make([]uint16, 32768)
	size := uint32(len(path))
	exe, e := os.Executable()
	if e != nil || windows.QueryFullProcessImageName(s.proc, 0, &path[0], &size) != nil || !strings.EqualFold(exe, windows.UTF16ToString(path)) {
		return errCancelled
	}
	return nil
}
func (s *traySession) openSignals(id string) error {
	if s.signals(id, false) != nil || s.stopped() {
		return errCancelled
	}
	return nil
}
func (s *traySession) stopped() bool {
	r, e := windows.WaitForMultipleObjects([]windows.Handle{s.proc, s.stop}, false, 0)
	return e != nil || r != uint32(windows.WAIT_TIMEOUT)
}

// SHELLEXECUTEINFOW. Launch the running image directly, without a shell script.
type executeInfo struct {
	size, mask                  uint32
	owner                       uintptr
	verb, file, parameters, dir *uint16
	show                        int32
	instance, list              uintptr
	class                       *uint16
	key                         uintptr
	hotkey                      uint32
	icon                        uintptr
	process                     windows.Handle
}

func (s *traySession) launch(hwnd uintptr, o trayOptions) error {
	if !o.target.IsValid() || o.uplink == 0 || o.dir == "" {
		return errCancelled
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	id := fmt.Sprintf("%d-%s", os.Getpid(), rand.Text())
	key := tray.catalog.signalID(id)
	if o.rules {
		store, err := loadStore(o.dir)
		if err != nil {
			return errLibrary
		}
		lib, err := store.Text()
		if err != nil || tray.catalog.checkSnapshot(lib) != nil {
			return errChanged
		}
		key, err = tray.catalog.librarySignal(id, lib, o.target)
		if err != nil {
			return err
		}
	}
	return s.launchWorker(hwnd, exe, key, o.args(id))
}
func (s *traySession) launchWorker(hwnd uintptr, exe, key, args string) error {
	if e := s.create(key); e != nil {
		return e
	}
	info := executeInfo{mask: 0x40 | 0x100 | 0x400, owner: hwnd, verb: wide("runas"), file: wide(exe), parameters: wide(args), dir: wide(filepath.Dir(exe)), show: 1}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, e := shell32.NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(info)
	if ok == 0 || info.process == 0 {
		if errors.Is(e, windows.ERROR_CANCELLED) {
			return errCancelled
		}
		return errors.New("cannot start worker")
	}
	s.proc = info.process
	return nil
}

type trayClient interface {
	ForegroundSessionClosed() <-chan struct{}
	Stop() error
}

func cleanupTray(client trayClient, name string, target netip.Prefix) error {
	stopErr := client.Stop()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if withdrawn(name, target) {
			if stopErr != nil {
				return errCleanup
			}
			return nil
		}
	}
	return errCleanup
}
func (s *traySession) cleanup(client trayClient, name string, target netip.Prefix) error {
	if cleanupTray(client, name, target) != nil || windows.SetEvent(s.cleaned) != nil {
		return errCleanup
	}
	return nil
}
func (s *traySession) supervise(ctx context.Context, client trayClient, name string, target netip.Prefix, original networkPath, read pathReader) (result error) {
	defer func() {
		if e := s.cleanup(client, name, target); e != nil {
			result = e
		}
	}()
	done := client.ForegroundSessionClosed()
	if s.stopped() || ctx.Err() != nil {
		return errCancelled
	}
	if !ownsRoute(name, target) {
		return errRoute
	}
	select {
	case <-done:
		return errLost
	default:
	}
	if current := read(); !current.valid() {
		return errOffline
	} else if current != original {
		return errMoved
	}
	if windows.SetEvent(s.ready) != nil {
		return errLost
	}
	return watchConnection(ctx, done, name, target, original, read, s)
}
