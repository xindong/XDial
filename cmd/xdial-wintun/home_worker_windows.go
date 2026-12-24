package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
	"net"
	"net/netip"
	"sslcon/session"
	"strings"
	"time"
)

// sing-tun derives the device GUID from its name. Keep that identity stable
// across dials without claiming an existing adapter or reusing worker signals.
func homeAlias(id string) string {
	if u, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && u.User.Sid != nil {
		return ownerAlias(u.User.Sid.String())
	}
	return fmt.Sprintf("XDial-%x", sha256.Sum256([]byte(id)))[:24]
}

func ownerAlias(sid string) string {
	return fmt.Sprintf("XDial-%x", sha256.Sum256([]byte(editionName()+"/"+sid)))[:24]
}

// The dial has no modal window. Parent exit and explicit stop both cancel
// the handshake and the running session, then wait for adapter cleanup.
func runHomeWorker(s *traySession, id, slot, payload string) error {
	host, scope, internet, err := dialGateway(slot, payload)
	if err != nil {
		return errCancelled
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watchDone := make(chan struct{})
	defer func() { cancel(); <-watchDone }()
	go func() {
		defer close(watchDone)
		for ctx.Err() == nil {
			r, e := windows.WaitForMultipleObjects([]windows.Handle{s.proc, s.stop}, false, 150)
			if e != nil || r != uint32(windows.WAIT_TIMEOUT) {
				cancel()
				return
			}
		}
	}()
	// Watch stop and parent exit before rule preparation, which may download.
	var prepared sceneResources
	lookup := net.DefaultResolver.LookupNetIP
	if len(s.resources) > 0 {
		if json.Unmarshal([]byte(s.resources), &prepared) != nil {
			windows.SetEvent(s.failed)
			return windows.SetEvent(s.cleaned)
		}
		lookup = prepared.lookup
		packetFetch = prepared.fetch
	} else if employeeProfile == "" {
		packetFetch = ruleDownloader(ctx, make(map[string][]byte))
	}
	raw, err := workerPacket(slot, payload)
	if len(s.resources) > 0 && !prepared.matches(raw) {
		err = errChanged
	}
	if err == nil {
		packetShare = workerShare(payload)
	}
	if err != nil || s.stopped() {
		windows.SetEvent(s.failed)
		return windows.SetEvent(s.cleaned)
	}
	lines, err := reviewedLines(raw)
	if err != nil {
		windows.SetEvent(s.failed)
		return windows.SetEvent(s.cleaned)
	}
	s.probes, err = openProbeChannel(s.dialKey(id, "@"+slot+"\n"+payload), false)
	if err != nil {
		windows.SetEvent(s.failed)
		return windows.SetEvent(s.cleaned)
	}
	s.resources = ""
	// A proxy-only scene has no gateway and reads no account. Its servers
	// are resolved once, over the original network, before any adapter.
	proxy := strings.HasPrefix(payload, proxyMarker)
	direct := strings.HasPrefix(payload, directMarker)
	var a savedAccount
	var pins proxyPins
	if proxy {
		eps, e := packetEndpoints(raw)
		if e == nil && host == "" {
			pins, e = resolveProxyServers(ctx, eps, lookup)
		}
		if e != nil || host != "" || s.stopped() {
			windows.SetEvent(s.failed)
			windows.SetEvent(s.cleaned)
			return loginCause(proxyStatus(e))
		}
	} else if !direct {
		if a, err = readAccount(slot); err != nil || a.Server != host || s.stopped() {
			windows.SetEvent(s.failed)
			return windows.SetEvent(s.cleaned)
		}
	} else if host != "" || s.stopped() {
		windows.SetEvent(s.failed)
		return windows.SetEvent(s.cleaned)
	}
	var pipe net.Conn
	var luid winipcfg.LUID
	if installedHome() {
		pipe, luid, err = acquireBroker(ctx)
		if err != nil || s.stopped() {
			if pipe != nil {
				pipe.Close()
			}
			windows.SetEvent(s.failed)
			return windows.SetEvent(s.cleaned)
		}
		defer pipe.Close()
	}
	windows.SetEvent(s.starting)
	var result loginResult
	if proxy {
		result = openProxy(ctx, raw, pins, homeAlias(id), (*systemAdapter).health, pipe, luid)
	} else if direct {
		result = openDirect(ctx, raw, homeAlias(id), (*systemAdapter).health, pipe, luid)
	} else {
		result = connectTunnel(ctx, host, a.User, a.Password, func(ctx context.Context, c *session.ConnSession, g netip.Addr) loginResult {
			if pipe != nil {
				return openWithBroker(ctx, c, g, scope, internet, homeAlias(id), (*systemAdapter).health, raw, pipe, luid)
			}
			return openAdapter(ctx, c, g, nil, true, homeAlias(id), (*systemAdapter).health, raw)
		})
	}
	a = savedAccount{}
	w := result.session
	var cause error
	if w == nil {
		if !s.stopped() {
			windows.SetEvent(s.failed)
			cause = loginCause(result.status)
		}
		if result.status == systemCleanupWarning {
			return errCleanup
		}
	} else {
		if internet && w.systemPlan != nil {
			for _, r := range w.systemPlan.routes {
				if dialPublic.OverlapsPrefix(r) {
					windows.SetEvent(s.checking)
					break
				}
			}
		}
		waitProbes := s.probes.serve(ctx, lines, w.prober)
		if ctx.Err() == nil && windows.SetEvent(s.ready) == nil {
			select {
			case <-ctx.Done():
			case <-w.done:
				if !s.stopped() {
					windows.SetEvent(s.failed)
					cause = errLost
				}
			}
		}
		windows.SetEvent(s.stopping)
		cancel()
		w.close()
		waitProbes()
		if w.cleanupFailed != nil && w.cleanupFailed() {
			return errCleanup
		}
	}
	if e := windows.SetEvent(s.cleaned); e != nil {
		return e
	}
	return cause
}

// The exit code tells the tray whether automatic recovery may try again.
// Only a transport that could not be reached is transient. Rejected
// credentials, certificates and plans never start a retry loop.
func loginCause(status string) error {
	switch status {
	case "":
		return errCancelled
	case loginUnavailable, errProxyResolve.Error():
		return errOffline
	case loginRejected, loginCert:
		return errRejected
	default:
		return errPreflight
	}
}

func workerPacket(slot, payload string) (string, error) {
	if !isPacketPayload(payload) {
		return "", errChanged
	}
	dir, e := editionDir()
	if e != nil {
		return "", errChanged
	}
	store, e := loadStore(dir)
	if e != nil {
		return "", errChanged
	}
	lib, e := store.Text()
	if e != nil {
		return "", errChanged
	}
	raw, e := reviewedPacket(lib, slot, payload)
	if e != nil || validatePacket(raw) != nil {
		return "", errPacketRules
	}
	return raw, nil
}

// workerShare returns the reviewed SOCKS5 port when it is free. The worker
// runs as the desktop user (elevated only in the portable build) and owns
// the listener; the service never opens a socket for it. A port that is
// already taken is skipped so the connection itself still starts, as a
// failed optional listener does on the Mac. The panel reports it.
func workerShare(payload string) int {
	_, port, err := splitPacketShare(payload)
	if err != nil || port == 0 {
		return 0
	}
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return 0
	}
	l.Close()
	return port
}

func sampleHome(now time.Time) {
	if now.Sub(home.lastSample) < time.Second {
		return
	}
	home.lastSample = now
	var sample trafficSample
	rows, err := winipcfg.GetIfTable2Ex(0)
	if err == nil {
		for _, n := range rows {
			if n.Alias() == home.alias && n.OperStatus == winipcfg.IfOperStatusUp && n.InterfaceGUID != (windows.GUID{}) {
				sample = trafficSample{id: n.InterfaceGUID.String(), down: n.InOctets, up: n.OutOctets}
				break
			}
		}
	}
	tray.traffic.observe(now, sample)
}
