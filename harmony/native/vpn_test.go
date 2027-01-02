//go:build harmony && arm64

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/engine"
	"github.com/kafeifei/xdial/core/libbox"
	"github.com/sagernet/sing-box/common/srs"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"golang.org/x/sys/unix"
	"sslcon/base"
	"sslcon/utils"
)

func TestHarmonyClientIdentity(t *testing.T) {
	old := engine.CurrentClientIdentity()
	defer engine.SetClientIdentity(old.AppVersion, old.Platform, old.PlatformVersion, old.DeviceType)
	previous := base.Cfg
	defer func() { base.Cfg = previous }()
	base.Cfg = &base.ClientConfig{}
	engine.ApplyAnyConnectCompatibility(base.Cfg)
	for _, tc := range []struct{ version, kind, ua, device string }{
		{"0.1.0", "phone", "AnyConnect XDial/0.1.0 (OpenHarmony)", "Phone"},
		{"", "tablet", "AnyConnect XDial (OpenHarmony)", "Tablet"},
	} {
		id := createCore(tc.version, "HarmonyOS 6", tc.kind)
		if err := releaseHandle(uint32(id)); err != nil {
			t.Fatal(err)
		}
		if err := engine.ApplyAnyConnectIdentity(base.Cfg, false); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{http.MethodPost, http.MethodConnect} {
			req, err := http.NewRequest(method, "https://vpn.example", nil)
			if err != nil {
				t.Fatal(err)
			}
			utils.SetCommonHeader(req)
			if req.UserAgent() != tc.ua || !slices.Equal(req.Header["X-AnyConnect-Identifier-DeviceType"], []string{tc.device}) || len(req.Header["X-AnyConnect-Identifier-Platform"]) != 0 {
				t.Fatalf("%s headers: %v", method, req.Header)
			}
		}
	}
}

func TestSwitchFailureBudget(t *testing.T) {
	for _, err := range []error{syscall.ECONNRESET, errExitNotReady} {
		if switchFailure(err).Error() != "scenario temporarily unavailable" {
			t.Fatal(err)
		}
	}
	if switchFailure(errors.New("private account error")).Error() != "scenario switch failed" || switchFailure(errReconnect) != errReconnect || switchFailure(nil) != nil {
		t.Fatal("unexpected switch classification")
	}
	for i, want := range []string{"2000", "5000", "10000", "0", "0"} {
		got, err := documentAction("", "switch_retry", strconv.Itoa(i), 0)
		if err != nil || got != want {
			t.Fatal(i, got, err)
		}
	}
}

func TestSystemDNS(t *testing.T) {
	got := systemDNS([]string{"*", " 10.0.0.53 ", "", "fe80::1%wlan0", "dns.example", "2001:db8::53"})
	want := []string{"10.0.0.53", "fe80::1%wlan0", "2001:db8::53"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("systemDNS = %q, want %q", got, want)
	}
	if got := systemDNS([]string{"*"}); len(got) != 0 {
		t.Fatalf("placeholder-only list = %q, want empty", got)
	}
}

func TestTunnelConfig(t *testing.T) {
	// Fixture only: the host must copy whatever the compiler emits.
	const source = `{"inbounds":[{"type":"tun","mtu":9000,"address":["10.9.0.1/24","fd12:0::1/64"],"stack":"gvisor"},{"type":"socks","listen_port":1234}]}`
	device, err := tunnelConfig(source)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(device)
	if string(got) != `{"mtu":9000,"addresses":["10.9.0.1/24","fd12::1/64"],"routes":["0.0.0.0/0","::/0"],"dns":["10.9.0.2"]}` {
		t.Fatalf("system TUN %s", got)
	}
	for _, invalid := range []string{
		`{}`, `{"inbounds":[{"type":"socks"}]}`,
		`{"inbounds":[{"type":"tun","mtu":9000,"address":["10.9.0.1/24"]},{"type":"tun","mtu":9000,"address":["10.9.0.1/24"]}]}`,
		`{"inbounds":[{"type":"tun","address":["10.9.0.1/24"]}]}`,
		`{"inbounds":[{"type":"tun","mtu":9000}]}`,
		`{"inbounds":[{"type":"tun","mtu":9000,"address":["10.9.0.1"]}]}`,
		`{"inbounds":[{"type":"tun","mtu":9000,"address":["fd12::1/64"]}]}`,
	} {
		if _, err := tunnelConfig(invalid); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
}

// register installs a fresh core under a test handle and clears it afterwards.
func register(t *testing.T, id uint32) {
	core := libbox.New(nil)
	registry.Lock()
	registry.cores[id] = core
	registry.Unlock()
	t.Cleanup(func() {
		registry.Lock()
		delete(registry.cores, id)
		delete(pending, id)
		delete(runs, id)
		delete(links, id)
		delete(inflight, id)
		registry.Unlock()
		core.Stop()
	})
}

// residue reports what a handle still holds in the registry.
func residue(id uint32) (live, prepared, claimed bool) {
	registry.Lock()
	defer registry.Unlock()
	_, live = registry.cores[id]
	_, prepared = pending[id]
	return live, prepared, inflight[id] != nil
}

// releaseWhileHeld releases id from another goroutine while a call is held at
// g, and checks that release waits for that call instead of returning early.
func releaseWhileHeld(t *testing.T, id uint32, g gate) {
	t.Helper()
	<-g.entered
	released := make(chan error, 1)
	go func() { released <- releaseHandle(id) }()
	// The handle disappears at once; the call is still held at the gate.
	for deadline := time.Now().Add(time.Second); ; time.Sleep(time.Millisecond) {
		if live, _, _ := residue(id); !live {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("release did not remove the handle")
		}
	}
	select {
	case err := <-released:
		t.Fatalf("release returned (%v) while the call still held the core", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(g.resume)
	if err := <-released; err != nil {
		t.Fatalf("release: %v", err)
	}
}

// gate blocks a step until the test has acted while the call is in progress.
type gate struct{ entered, resume chan struct{} }

func newGate() gate { return gate{make(chan struct{}), make(chan struct{})} }

func (g gate) hold() {
	close(g.entered)
	<-g.resume
}

func TestOneCallPerHandle(t *testing.T) {
	const id = 1<<31 + 1
	register(t, id)
	g := newGate()
	done := make(chan error, 1)
	go func() {
		_, err := prepareHandle(id, "{}", func(*libbox.Libbox, preparation) (session, tunnel, error) {
			g.hold()
			return session{}, tunnel{}, errors.New("step failed")
		})
		done <- err
	}()
	<-g.entered
	if _, err := prepareHandle(id, "{}", prepare); err == nil || err.Error() != "VPN handle busy" {
		t.Fatalf("concurrent prepare = %v, want busy", err)
	}
	close(g.resume)
	if err := <-done; err == nil || err.Error() != "step failed" {
		t.Fatalf("prepare = %v, want step error", err)
	}
	if live, prepared, claimed := residue(id); !live || prepared || claimed {
		t.Fatal("failed prepare must leave the handle free and unprepared")
	}
}

func TestReleaseDuringPrepare(t *testing.T) {
	const id = 1<<31 + 2
	register(t, id)
	g := newGate()
	done := make(chan error, 1)
	go func() {
		_, err := prepareHandle(id, "{}", func(*libbox.Libbox, preparation) (session, tunnel, error) {
			g.hold()
			return session{}, tunnel{MTU: 1}, nil
		})
		done <- err
	}()
	releaseWhileHeld(t, id, g)
	if err := <-done; err == nil || err.Error() != "VPN handle released" {
		t.Fatalf("prepare = %v, want released", err)
	}
	if live, prepared, claimed := residue(id); live || prepared || claimed {
		t.Fatal("released handle kept a core or session")
	}
}

func TestReleaseDuringStart(t *testing.T) {
	const id = 1<<31 + 3
	register(t, id)
	registry.Lock()
	pending[id] = session{}
	registry.Unlock()
	g := newGate()
	done := make(chan error, 1)
	opened := false
	go func() {
		done <- startHandle(id, 1, func(_ *libbox.Libbox, _ session, _ int, live func() bool) error {
			g.hold()
			// Where startSession would open the TUN: the handle is gone.
			opened = live()
			return nil
		})
	}()
	releaseWhileHeld(t, id, g)
	if err := <-done; err == nil || err.Error() != "VPN handle released" {
		t.Fatalf("start = %v, want released", err)
	}
	if opened {
		t.Fatal("start saw a released handle as alive")
	}
	if live, prepared, claimed := residue(id); live || prepared || claimed {
		t.Fatal("released handle kept a core or session")
	}
	if err := startHandle(id, 1, startSession); err == nil {
		t.Fatal("started a released handle")
	}
}

func TestFailedStartConsumesSession(t *testing.T) {
	const id = 1<<31 + 4
	register(t, id)
	registry.Lock()
	pending[id] = session{}
	registry.Unlock()
	err := startHandle(id, 1, func(*libbox.Libbox, session, int, func() bool) error { return errors.New("step failed") })
	if err == nil || err.Error() != "VPN session start failed" {
		t.Fatalf("start = %v, want start failure", err)
	}
	if live, prepared, claimed := residue(id); !live || prepared || claimed {
		t.Fatal("failed start must consume the session and free the handle")
	}
}

func TestSystemTunnelDoesNotConsumeBorrowedFD(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	live := func() bool { return true }
	for _, fd := range []int{-1, int(r.Fd())} {
		options := tun.Options{MTU: 1500}
		dev, err := systemTunnel(fd, live)(&options, option.TunPlatformOptions{})
		if err == nil || dev != nil {
			t.Fatal("unexpected TUN")
		}
		if options.FileDescriptor != 0 {
			if _, err = unix.FcntlInt(uintptr(options.FileDescriptor), unix.F_GETFD, 0); !errors.Is(err, syscall.EBADF) {
				t.Fatal("duplicate leaked")
			}
		}
	}
	if _, err = r.Stat(); err != nil {
		t.Fatal(err)
	}
	// After release the opener must not touch the fd number at all.
	options := tun.Options{MTU: 1500}
	dev, err := systemTunnel(int(r.Fd()), func() bool { return false })(&options, option.TunPlatformOptions{})
	if err == nil || err.Error() != "VPN handle released" || dev != nil || options.FileDescriptor != 0 {
		t.Fatalf("released opener = %v, fd %d", err, options.FileDescriptor)
	}
}

const dualProfile = `{
 "lines":[{"id":"direct","type":"direct","enabled":true},
 {"id":"ss","type":"shadowsocks","enabled":true,"ss_server":"192.0.2.7","ss_port":18085,"ss_password":"fixture","ss_method":"aes-128-gcm"}],
 "rule_sets":[{"id":"host","type":"manual","enabled":true,"domains":["example.net"]},{"id":"ip","type":"manual","enabled":true,"cidrs":["192.0.2.6/32"]}],
 "scenarios":[{"id":"split","default_line_id":"direct","bindings":[{"rule_set_id":"host","line_id":"ss"},{"rule_set_id":"ip","line_id":"ss"}]},
 {"id":"plain","default_line_id":"direct"}],"active_scenario_id":"split"}`

func TestEgressProbeActiveLines(t *testing.T) {
	for _, tc := range []struct {
		active string
		want   int
	}{{"split", 2}, {"plain", 1}} {
		raw := strings.Replace(dualProfile, `"active_scenario_id":"split"`, `"active_scenario_id":"`+tc.active+`"`, 1)
		got, err := probeEgress(raw, func(tag string, ms int) (string, error) {
			if ms != 6000 {
				t.Errorf("timeout = %d", ms)
			}
			switch tag {
			case "direct":
				return "203.0.113.72", nil
			case "proxy-ss":
				return "", errors.New("sensitive error")
			default:
				t.Errorf("unexpected outbound %s", tag)
				return "", errors.New("unexpected outbound")
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		var report struct {
			Readings []egressProbeReading
			Omitted  int
		}
		if err := json.Unmarshal(got, &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Readings) != tc.want || report.Omitted != 0 || !strings.Contains(string(got), "203.0.113.72") ||
			strings.Contains(string(got), "sensitive") || strings.Contains(string(got), "proxy-ss") {
			t.Fatalf("unexpected result %s", got)
		}
	}
}

func TestProfile(t *testing.T) {
	for _, raw := range []string{dualProfile, `{"lines":[{"id":"direct","type":"direct","enabled":true}],"scenarios":[{"id":"d","default_line_id":"direct"}],"active_scenario_id":"d"}`} {
		if err := validateProfile(raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range [][2]string{{"fixture", ""}, {"18085", "65536"}, {"shadowsocks", "vmess"}, {"manual", "url"}, {`"line_id":"ss"`, `"line_id":"missing"`}, {`"active_scenario_id":"split"`, `"active_scenario_id":"missing"`}} {
		err := validateProfile(strings.Replace(dualProfile, bad[0], bad[1], 1))
		if err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatalf("bad validation for %q", bad[0])
		}
	}
}

func TestDualEgressCompilation(t *testing.T) {
	for _, active := range []string{"split", "plain"} {
		raw := strings.Replace(dualProfile, `"active_scenario_id":"split"`, `"active_scenario_id":"`+active+`"`, 1)
		core := libbox.New(nil)
		defer core.Stop()
		data, err := core.PrepareAndroidConfig(raw, `["192.0.2.53"]`, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		device, err := tunnelConfig(data)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Inbounds []struct {
				Type    string
				MTU     int
				Address []string
			}
			Route struct {
				Final string
				Rules []struct {
					Outbound string
					Domain   []string `json:"domain_suffix"`
					CIDR     []string `json:"ip_cidr"`
				}
			}
			DNS struct {
				Final   string
				Servers []struct {
					Type, Tag, Detour, Server, Fallback string
					Captured                            bool `json:"use_captured_dns"`
				}
				Rules []struct {
					Server string
					Domain []string `json:"domain_suffix"`
				}
			}
		}
		if err = json.Unmarshal([]byte(data), &doc); err != nil {
			t.Fatal(err)
		}
		// The host creates the system TUN exactly as compiled.
		for _, in := range doc.Inbounds {
			if in.Type == "tun" && (in.MTU != device.MTU || strings.Join(in.Address, ",") != strings.Join(device.Addresses, ",")) {
				t.Fatalf("system TUN %+v, compiled %+v", device, in)
			}
		}
		direct, proxy, rule, domain, ip := false, false, false, false, false
		// Direct names use the underlay transport, which forwards to the protected
		// UDP server captured from the system network.
		system := map[string]bool{}
		for _, s := range doc.DNS.Servers {
			system[s.Tag] = s.Type == "udp" && s.Server == "192.0.2.53"
		}
		for _, s := range doc.DNS.Servers {
			if s.Tag == doc.DNS.Final && s.Type == "xdial-underlay" && s.Captured && system[s.Fallback] {
				direct = true
			}
			if s.Type == "https" && s.Detour == "proxy-ss" {
				proxy = true
				for _, r := range doc.DNS.Rules {
					if r.Server == s.Tag && len(r.Domain) == 1 && r.Domain[0] == "example.net" {
						rule = true
					}
				}
			}
		}
		for _, r := range doc.Route.Rules {
			if r.Outbound != "proxy-ss" {
				continue
			}
			domain = domain || len(r.Domain) == 1 && r.Domain[0] == "example.net"
			ip = ip || len(r.CIDR) == 1 && r.CIDR[0] == "192.0.2.6/32"
		}
		split := active == "split"
		if doc.Route.Final != "direct" || !direct || proxy != split || rule != split || domain != split || ip != split {
			t.Fatalf("%s final=%q DNS direct=%v proxy=%v bound=%v route domain=%v ip=%v", active, doc.Route.Final, direct, proxy, rule, domain, ip)
		}
	}
}

func testLink(id underlay) snapshot {
	s := snapshot{NetID: id, Name: "test", Index: 7, DNS: []string{"192.0.2.53"}}
	s.Facts.Addresses = []string{"192.0.2.1/24"}
	s.Facts.MTU = 1500
	return s
}

func TestLinkAddressOrderDoesNotRestart(t *testing.T) {
	a := testLink(1)
	a.Facts.Addresses = []string{"2001:db8::1/64", "192.0.2.1/24"}
	b := a
	b.Facts.Addresses = []string{"192.0.2.1/24", "2001:db8::1/64", "192.0.2.1/24"}
	if a.identity() != b.identity() || a.Facts.Addresses[0] != "2001:db8::1/64" {
		t.Fatal("address order changed the identity or mutated the runtime snapshot")
	}
	b.Facts.Addresses[1] = "2001:db8::2/64"
	if a.identity() == b.identity() {
		t.Fatal("real address change was ignored")
	}
}

func TestRecoverySwitchAndLoss(t *testing.T) {
	wifi, cell := testLink(1), testLink(2)
	r := newRun(preparation{}, session{compiled: "initial"}, wifi)
	var starts []underlay
	stops := 0
	apply := func(s snapshot) {
		t.Helper()
		err := r.reconcile(s, func() int64 { return 100 }, func() error { stops++; return nil }, func(p preparation, ready session) error {
			if (len(starts) == 0) != (ready.compiled == "initial") || p.NetID != s.NetID || p.DNS[0] != s.DNS[0] {
				t.Fatal("stale preparation")
			}
			starts = append(starts, p.NetID)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	apply(wifi)
	wifi.Validated = true
	apply(wifi)
	apply(cell)
	apply(snapshot{})
	apply(snapshot{})
	if r.protector.ProtectSocket(-1) != syscall.ENETUNREACH {
		t.Fatal("offline binding must fail closed")
	}
	if !strings.Contains(r.intent.Snapshot(), "waiting_network") {
		t.Fatal(r.intent.Snapshot())
	}
	apply(wifi)
	wifi.DNS = []string{"192.0.2.54"}
	apply(wifi)
	if !slices.Equal(starts, []underlay{1, 2, 1, 1}) || stops != 4 {
		t.Fatalf("starts=%v stops=%d", starts, stops)
	}
}

func TestRecoveryBackoffAndManualStop(t *testing.T) {
	for _, cancel := range []bool{true, false} {
		link := testLink(1)
		r := newRun(preparation{}, session{}, link)
		var now int64
		attempts := 0
		drive := func() {
			t.Helper()
			err := r.reconcile(link, func() int64 { return now }, func() error { return nil }, func(preparation, session) error {
				attempts++
				if attempts == 1 {
					return syscall.ENETUNREACH
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		drive()
		delay := r.intent.RetryAfter(now)
		if delay <= 0 {
			t.Fatal("missing retry")
		}
		now += delay - 1
		drive()
		if attempts != 1 {
			t.Fatal("early retry")
		}
		now++
		if cancel {
			r.intent.RequestConnection(false)
			drive()
			link = testLink(2)
			drive()
			if attempts != 1 || r.intent.RetryAfter(now) != -1 {
				t.Fatal("late callback restarted VPN")
			}
		} else {
			drive()
			if attempts != 2 || !strings.Contains(r.intent.Snapshot(), "connected") {
				t.Fatal(r.intent.Snapshot())
			}
		}
	}
}

func TestRecoveryRejectsStaleHandoffAndTerminalError(t *testing.T) {
	r := newRun(preparation{}, session{compiled: "obsolete"}, testLink(1))
	err := r.reconcile(testLink(2), monotonicMS, func() error { return nil }, func(_ preparation, s session) error {
		if s.compiled != "" {
			t.Fatal("reused configuration after TUN handoff race")
		}
		return syscall.EACCES
	})
	if err == nil || !strings.Contains(r.intent.Snapshot(), "failed") {
		t.Fatal(r.intent.Snapshot())
	}
}

type scenarioEngine struct {
	fail  string
	calls []string
}

func (e *scenarioEngine) step(name string) error {
	e.calls = append(e.calls, name)
	if e.fail == name {
		return errors.New("injected failure")
	}
	return nil
}
func (e *scenarioEngine) AndroidSwitchRequiresReconnect(string) (bool, error) {
	return e.fail == "exclusive", e.step("classify")
}

func TestExclusiveScenarioKeepsOldRunUntilConfirmed(t *testing.T) {
	link := testLink(1)
	r := newRun(preparation{Profile: dualProfile, NetID: link.NetID}, session{}, link)
	for _, reason := range []string{"classify", "exclusive"} {
		engine := &scenarioEngine{fail: reason}
		err := r.selectScenario(engine, link, 2, "")
		if err == nil || errors.Is(err, errReconnect) != (reason == "exclusive") ||
			!slices.Equal(engine.calls, []string{"classify"}) || r.request.Profile != dualProfile {
			t.Fatal(reason, engine.calls, err)
		}
	}
}

func (e *scenarioEngine) PrepareAndroidSwitch(raw, dns, base, interfaces, name string, index int, resolver libbox.AndroidServerResolver) error {
	if scenarioSummary(raw).Selected != 2 || resolver != underlay(1) || name != "test" || index != 7 || dns != `["192.0.2.53"]` {
		return errors.New("wrong candidate")
	}
	return e.step("prepare")
}
func (e *scenarioEngine) AndroidPreparedSwitchReady(string, int) (bool, error) {
	return e.fail != "ready", e.step("ready")
}
func (e *scenarioEngine) AbortPreparedSwitch() error   { return e.step("abort") }
func (e *scenarioEngine) CommitPreparedSwitch() error  { return e.step("commit") }
func (e *scenarioEngine) RetireCommittedSwitch() error { return e.step("retire") }

func TestScenarioTransactionAndNetworkRecovery(t *testing.T) {
	for _, fail := range []string{"prepare", "ready", "commit", "retire", ""} {
		t.Run("failure-"+fail, func(t *testing.T) {
			link := testLink(1)
			r := newRun(preparation{Profile: dualProfile, NetID: link.NetID}, session{}, link)
			original := r.protector
			engine := &scenarioEngine{fail: fail}
			if r.selectScenario(engine, testLink(2), 2, "") == nil || r.selectScenario(engine, link, 3, "") == nil || len(engine.calls) != 0 {
				t.Fatal("invalid command reached engine")
			}
			err := r.selectScenario(engine, link, 2, "")
			committed := fail == "" || fail == "retire"
			if committed != (err == nil) || slices.Contains(engine.calls, "abort") != (fail == "ready" || fail == "commit") {
				t.Fatal(engine.calls, err)
			}
			want := 1
			if committed {
				want = 2
			}
			before := len(engine.calls)
			if err = r.selectScenario(engine, link, want, ""); err != nil || len(engine.calls) != before {
				t.Fatal("duplicate commit")
			}
			var restored int
			err = r.reconcile(testLink(2), monotonicMS, func() error {
				if original.network.Load() != 1 {
					t.Fatal("changed socket binding before stop")
				}
				return nil
			}, func(p preparation, _ session) error {
				if original.network.Load() != 2 || p.NetID != 2 {
					t.Fatal("retained socket callback uses stale network")
				}
				restored = scenarioSummary(p.Profile).Selected
				return nil
			})
			if err != nil || restored != want {
				t.Fatalf("recovered %d want %d: %v", restored, want, err)
			}
		})
	}
}

func TestReleaseDuringActiveCall(t *testing.T) {
	const id = 1<<31 + 5
	register(t, id)
	link := testLink(7)
	r := newRun(preparation{}, session{}, link)
	r.fd = 42
	registry.Lock()
	runs[id], links[id] = r, link
	registry.Unlock()
	g := newGate()
	done := make(chan error, 1)
	go func() {
		done <- activeCall(id, func(run *vpnRun, _ *libbox.Libbox, s snapshot, live func() bool) error {
			if run != r || s.identity() != link.identity() {
				t.Error("wrong run")
			}
			g.hold()
			if live() || run.intent.NextAttempt(100) != 0 {
				t.Error("release left a runnable session")
			}
			return nil
		})
	}()
	<-g.entered
	if activeCall(id, nil) == nil {
		t.Fatal("overlapping transaction accepted")
	}
	releaseWhileHeld(t, id, g)
	if err := <-done; err == nil || err.Error() != "VPN handle released" {
		t.Fatal(err)
	}
	if runs[id] != nil || links[id].NetID != 0 {
		t.Fatal("released run retained")
	}
}

func TestRecoveryRequiresSameSystemTunnel(t *testing.T) {
	original := tunnel{MTU: 4064, Addresses: []string{"198.18.0.1/15"}, Routes: []string{"0.0.0.0/0"}, DNS: []string{"198.18.0.2"}}
	if !original.matches(original) {
		t.Fatal("identical settings rejected")
	}
	for _, change := range []func(*tunnel){
		func(v *tunnel) { v.MTU++ }, func(v *tunnel) { v.Addresses = nil },
		func(v *tunnel) { v.Routes = nil }, func(v *tunnel) { v.DNS = nil },
	} {
		other := original
		change(&other)
		if original.matches(other) {
			t.Fatal("different settings accepted")
		}
	}
}

func TestPrepareRestoresSelection(t *testing.T) {
	const id = 1<<31 + 6
	register(t, id)
	raw, _ := json.Marshal(preparation{Profile: dualProfile, Selection: 2})
	_, err := prepareHandle(id, string(raw), func(_ *libbox.Libbox, p preparation) (session, tunnel, error) {
		if scenarioSummary(p.Profile).Selected != 2 {
			t.Fatal("stale initial selection")
		}
		return session{profile: p.Profile}, tunnel{MTU: 4064}, nil
	})
	if err != nil || scenarioSummary(runs[id].request.Profile).Selected != 2 {
		t.Fatal("recovery lost restored selection", err)
	}
}

func TestExitReadinessGatesConnectionAndRecovery(t *testing.T) {
	link := testLink(1)
	r := newRun(preparation{Profile: dualProfile}, session{profile: dualProfile, compiled: "initial"}, link)
	var now int64
	starts, stops := 0, 0
	drive := func(ready bool) {
		t.Helper()
		err := r.reconcile(link, func() int64 { return now }, func() error { stops++; return nil }, func(p preparation, s session) error {
			if s.compiled == "" {
				s.profile = p.Profile
			}
			return startAndVerify(s, func() error { starts++; return nil }, func(profile string, timeout int) (bool, error) {
				if profile != dualProfile || timeout != 10000 {
					t.Fatal("wrong readiness request")
				}
				return ready, nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		link = testLink(underlay(i))
		drive(false)
		delay := r.intent.RetryAfter(now)
		if delay <= 0 || !strings.Contains(r.intent.Snapshot(), "backoff") || stops != 2*i-1 {
			t.Fatal(r.intent.Snapshot(), stops)
		}
		now += delay - 1
		drive(true)
		if starts != 2*i-1 {
			t.Fatal("early retry")
		}
		now++
		drive(true)
		if starts != 2*i || !strings.Contains(r.intent.Snapshot(), "connected") {
			t.Fatal(r.intent.Snapshot(), starts)
		}
	}
}

func TestExitReadinessErrors(t *testing.T) {
	err := startAndVerify(session{}, func() error { return syscall.EACCES }, func(string, int) (bool, error) {
		t.Fatal("probed failed start")
		return true, nil
	})
	if !errors.Is(err, syscall.EACCES) {
		t.Fatal(err)
	}
	err = startAndVerify(session{}, func() error { return nil }, func(string, int) (bool, error) { return false, syscall.EACCES })
	if !errors.Is(err, syscall.EACCES) {
		t.Fatal(err)
	}
}

func TestSessionFailureRedactsCauses(t *testing.T) {
	secret := errors.New("private profile: secret")
	for _, category := range []error{errBind, errPrepare, errReadiness, errEngine} {
		if got := sessionFailure(errors.Join(category, secret)); got != category {
			t.Fatal(got)
		}
	}
	if got := sessionFailure(errors.Join(errPrepare, errBind, secret)); got != errBind {
		t.Fatal(got)
	}
	if got := sessionFailure(secret); got != errEngine {
		t.Fatal(got)
	}
}

func TestHomeScenarioIcons(t *testing.T) {
	const raw = `{"lines":[{"id":"direct","type":"direct","enabled":true},{"id":"work","type":"vpn","vpn_server":"vpn.example.org","enabled":true}],
 "rule_sets":[{"id":"corp","type":"manual","domains":["example.org"],"enabled":true}],
 "scenarios":[{"id":"plain","default_line_id":"direct"},
 {"id":"remote","default_line_id":"work"},
 {"id":"split","default_line_id":"direct","bindings":[{"rule_set_id":"corp","line_id":"work"}]},
 {"id":"trip","icon":"travel","default_line_id":"work"},
 {"id":"house","icon":"home","default_line_id":"direct"},
 {"id":"port","icon":"hongkong","default_line_id":"direct"}],"active_scenario_id":"plain"}`
	view, err := documentAction(raw, "view", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Cards []homeScene `json:"cards"`
	}
	if err := json.Unmarshal([]byte(view), &result); err != nil {
		t.Fatal(err)
	}
	var icons []string
	for _, card := range result.Cards {
		icons = append(icons, card.Icon)
	}
	if !slices.Equal(icons, []string{"wifi", "regional", "office", "travel", "home", "hongkong"}) {
		t.Fatalf("unexpected home icons %v", icons)
	}
}

func TestSettingsCountsBindingsToDefaultLine(t *testing.T) {
	const raw = `{"lines":[{"id":"direct","type":"direct","enabled":true}],
 "rule_sets":[{"id":"local","type":"manual","domains":["example.org"],"enabled":true}],
 "scenarios":[{"id":"home","default_line_id":"direct","bindings":[{"rule_set_id":"local","line_id":"direct"}]}],"active_scenario_id":"home"}`
	view, err := documentAction(raw, "view", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Cards []homeScene `json:"cards"`
	}
	if err := json.Unmarshal([]byte(view), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Cards) != 1 || result.Cards[0].BindingCount != 1 || result.Cards[0].Rules != 0 {
		t.Fatalf("expected one settings binding and no home overrides, got %+v", result.Cards)
	}
}

func TestEnterpriseSelectionAndOfflineCompilation(t *testing.T) {
	const raw = `{"lines":[{"id":"direct","type":"direct","enabled":true},{"id":"work","type":"vpn","vpn_server":"vpn.example.org","enabled":true}],
 "rule_sets":[{"id":"corp","type":"url","url":"https://rules.example.invalid/list.json","format":"source","enabled":true}],
 "scenarios":[{"id":"home","default_line_id":"direct"},{"id":"office","default_line_id":"direct","bindings":[{"rule_set_id":"corp","line_id":"work"}]}],"active_scenario_id":"home"}`
	if err := validateProfile(raw); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"ready", "missing"} {
		if status, err := documentAction(raw, "account_status", "", i+1); err != nil || status != want {
			t.Fatal("wrong active account status")
		}
	}
	office, err := scenarioProfile(raw, 2)
	if err != nil {
		t.Fatal(err)
	}
	if validateDocument(office) != nil || validateProfile(office) == nil {
		t.Fatal("missing account must block only connection")
	}
	updated, err := documentAction(raw, "account", `{"id":"work","username":"test","password":"fixture-only"}`, 2)
	if err != nil || validateProfile(updated) != nil || scenarioSummary(updated).Selected != 2 {
		t.Fatal("account edit lost selected scenario")
	}
	base := t.TempDir()
	list, err := documentAction(updated, "offline_rules", base, 0)
	var entries []struct {
		Key string `json:"cache_key"`
	}
	if err != nil || json.Unmarshal([]byte(list), &entries) != nil || len(entries) != 1 {
		t.Fatal("missing rule metadata")
	}
	data := []byte(`{"version":1,"rules":[{"domain":["service.example.org"]}]}`)
	input, _ := json.Marshal(map[string]any{"base": base, "id": "corp", "key": entries[0].Key, "data": data})
	if _, err = documentAction(updated, "offline_import", string(input), 0); err != nil {
		t.Fatal(err)
	}
	compiled, err := libbox.GenerateAndroidConfig(updated, `["192.0.2.53"]`, base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(compiled, "xdial-anyconnect") || strings.Contains(compiled, "fixture-only") {
		t.Fatal("expected enterprise routing without credentials")
	}
}

// The enterprise package must let a first connection compile without a network.
func TestBundledRulesFillOnlyMissingCaches(t *testing.T) {
	const raw = `{"lines":[{"id":"direct","type":"direct","enabled":true}],
 "rule_sets":[{"id":"region","type":"url","url":"https://rules.example.invalid/region.srs","format":"srs","enabled":true}],
 "scenarios":[{"id":"home","default_line_id":"direct","bindings":[{"rule_set_id":"region","line_id":"direct"}]}],"active_scenario_id":"home"}`
	encode := func(domain string) []byte {
		var out bytes.Buffer
		if err := srs.Write(&out, option.PlainRuleSet{Rules: []option.HeadlessRule{{Type: "default",
			DefaultOptions: option.DefaultHeadlessRule{Domain: []string{domain}}}}}, 1); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	base := t.TempDir()
	seed := func(name string, data []byte) string {
		input, _ := json.Marshal(map[string]any{"base": base, "name": name, "data": data,
			"manifest": `{"https://rules.example.invalid/region.srs":"region.srs"}`})
		missing, err := documentAction(raw, "seed_rules", string(input), 0)
		if err != nil {
			t.Fatal(err)
		}
		return missing
	}
	if _, err := libbox.GenerateAndroidConfig(raw, `["192.0.2.53"]`, base); err == nil {
		t.Fatal("compiled without a rule copy")
	}
	if got := seed("", nil); got != `["region.srs"]` {
		t.Fatal("wrong missing rules", got)
	}
	seed("region.srs", []byte("broken"))
	if got := seed("", nil); got != `["region.srs"]` {
		t.Fatal("accepted a broken rule file")
	}
	seed("region.srs", encode("first.example.org"))
	if got := seed("", nil); got != "[]" {
		t.Fatal("rule still missing", got)
	}
	if _, err := libbox.GenerateAndroidConfig(raw, `["192.0.2.53"]`, base); err != nil {
		t.Fatal(err)
	}
	// A copy already on the device, refreshed or imported, is never replaced.
	files, _ := filepath.Glob(filepath.Join(base, "xdial-rule-sets", "*.srs"))
	if len(files) != 1 {
		t.Fatal("unexpected cache files", files)
	}
	before, _ := os.ReadFile(files[0])
	seed("region.srs", encode("second.example.org"))
	if after, _ := os.ReadFile(files[0]); !bytes.Equal(before, after) {
		t.Fatal("replaced an existing copy")
	}
	if _, err := documentAction(raw, "seed_rules", `{}`, 0); err == nil {
		t.Fatal("accepted a missing directory")
	}
}

type refreshCall chan [3]string

func (c refreshCall) RefreshAndroidRuleSets(profile, dns, base string) (string, error) {
	c <- [3]string{profile, dns, base}
	return "", errors.New("offline")
}

func TestRuleRefreshUsesCommittedSession(t *testing.T) {
	calls := make(refreshCall, 1)
	refreshRules(calls, preparation{Profile: "committed", Base: "/base", DNS: []string{"*", "192.0.2.53"}})
	select {
	case got := <-calls:
		if got != [3]string{"committed", `["192.0.2.53"]`, "/base"} {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh")
	}
}

func TestNetworkPreferenceRetiresIntent(t *testing.T) {
	wifi := testLink(1)
	r := newRun(preparation{}, session{}, wifi)
	wifi.Validated = true
	r.applyNetworkPreference(wifi, false)
	if r.intent.NextAttempt(0) == 0 {
		t.Fatal("validation refresh cancelled the same network")
	}
	r.applyNetworkPreference(testLink(2), false)
	r.intent.ObserveUnderlay(testLink(2).identity())
	if r.intent.NextAttempt(1) != 0 || !strings.Contains(r.intent.Snapshot(), "disconnected") {
		t.Fatal("started a new connection despite disabled recovery")
	}
}

func TestPortableProfileRedaction(t *testing.T) {
	raw := strings.Replace(dualProfile, `"id":"split"`, `"id":"split","match_ssids":["private-wifi"]`, 1)
	raw = strings.Replace(raw, `"type":"manual"`, `"type":"url","url":"https://example.org/private-token"`, 1)
	out, err := mobileExport(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"fixture", "private-token", "private-wifi", "ss_password"} {
		if strings.Contains(out, secret) {
			t.Fatal("sensitive export field", secret)
		}
	}
	if !strings.Contains(out, "192.0.2.7") {
		t.Fatal("missing server address")
	}
}

func TestHarmonyAutomaticConditions(t *testing.T) {
	call := func(raw, op, input string) string {
		t.Helper()
		got, err := documentAction(raw, op, input, 0)
		if err != nil {
			t.Fatal(op, err)
		}
		return got
	}
	raw := call(dualProfile, "set_conditions", `{"id":"plain","ssids":"Office","countries":"jp *","place":{"latitude":31.12,"longitude":121.22}}`)
	raw = call(raw, "set_conditions", `{"id":"split","countries":"CN"}`)
	for query, want := range map[string]string{
		`{}`: "needs_country", `{"ssid":"Office","country":"CN"}`: "plain", `{"country":"CN"}`: "split", `{"country":"AU"}`: "plain", `{"country":"?"}`: "{}",
	} {
		if got := call(raw, "auto_pick", query); !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
	if got := call(dualProfile, "auto_pick", "{}"); got != "{}" {
		t.Fatal(got)
	}
	if _, err := documentAction(raw, "set_conditions", `{"id":"split","ssids":"Office"}`, 0); err == nil {
		t.Fatal("stole condition")
	}
	if !strings.Contains(call(raw, "places", ""), "31.12") {
		t.Fatal("missing place")
	}
	if strings.Contains(call(raw, "runtime_profile", ""), "31.12") {
		t.Fatal("runtime received a location")
	}
	if strings.Contains(call(raw, "import", ""), "31.12") {
		t.Fatal("imported a location")
	}
	out := call(raw, "export", "")
	if strings.Contains(out, "31.12") || strings.Contains(out, "Office") {
		t.Fatal("private conditions exported")
	}
}

func TestLiveWifiScenario(t *testing.T) {
	const base = `{"lines":[{"id":"direct","type":"direct","enabled":true}],"scenarios":[{"id":"office","name":"Office","default_line_id":"direct","match_ssids":["Old"],"harmony_place":{"latitude":10,"longitude":20}}],"region_scenarios":{"CN":"office"},"active_scenario_id":"office"}`
	linked, err := documentAction(base, "link_wifi", `{"id":"office","ssid":"Work","line":"bogus","name":"hijack"}`, 1)
	if err != nil || !strings.Contains(linked, `"match_ssids":["Old","Work"]`) || !strings.Contains(linked, "harmony_place") || !strings.Contains(linked, `"CN":"office"`) || strings.Contains(linked, "hijack") {
		t.Fatal("changed existing scenario", err)
	}
	for _, input := range []string{`{"ssid":"Work","name":"Home","line":"direct"}`, `{"ssid":"Home","name":" Office ","line":"direct"}`, `{"ssid":"Home","name":"X","line":"vpn"}`, `{"ssid":"A\nB","id":"office"}`} {
		if _, err := linkWifi(linked, input); err == nil {
			t.Fatal("accepted invalid link", input)
		}
	}
	added, err := linkWifi(linked, `{"ssid":"New","name":"Home","line":"direct"}`)
	if err != nil || scenarioSummary(added).Selected != 1 {
		t.Fatal("unexpected activation", err)
	}
	active, err := documentAction(base, "runtime_profile", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []string{"prepare", "ready", "commit", ""} {
		link := testLink(1)
		r := newRun(preparation{Profile: active, NetID: link.NetID}, session{}, link)
		engine := &scenarioEngine{fail: failure}
		err = r.selectScenario(engine, link, 2, added)
		if failure != "" {
			if err == nil || r.request.Profile != active {
				t.Fatal("failed candidate changed session", failure)
			}
		} else if err != nil || scenarioSummary(r.request.Profile).Selected != 2 || strings.Contains(r.request.Profile, "harmony_place") || strings.Contains(r.request.Profile, "New") {
			t.Fatal("failed live addition", err)
		}
	}
	for _, bad := range []string{strings.Replace(added, `"id":"office"`, `"id":"moved"`, 1), strings.Replace(added, `"bindings":[]`, `"bindings":[{"line_id":"direct"}]`, 1), strings.Replace(added, `"bindings":[],"default_line_id":"direct"`, `"bindings":[],"default_line_id":"vpn"`, 1)} {
		if _, err := withWifiScenes(active, bad); err == nil {
			t.Fatal("unsafe addition")
		}
	}
}

func TestScenarioTemplates(t *testing.T) {
	raw := strings.Replace(dualProfile, `"lines":[`, `"extra":"preserve","lines":[{"id":"vpn","type":"vpn","enabled":true,"vpn_server":"vpn.example.org","vpn_username":"fixture","vpn_password":"fixture"},`, 1)
	raw = strings.Replace(raw, `"rule_sets":[`, `"rule_sets":[{"id":"foreign","type":"url","enabled":true,"url":"https://example.org/geolocation-%21cn.srs"},{"id":"cn","type":"url","enabled":true,"url":"https://example.org/geoip-CN.srs?v=1"},`, 1)
	for _, tc := range []struct{ kind, exit, bindings string }{
		{"overseas", "direct", "vpn host:vpn ip:vpn"},
		{"domestic", "vpn", "vpn host:vpn ip:vpn foreign:vpn cn:direct"},
		{"domesticSS", "ss", "ss host:vpn ip:vpn foreign:ss cn:direct"},
		{"blank", "direct", ""},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			next, err := documentAction(raw, "scenario_template", `{"kind":"`+tc.kind+`","name":"Test"}`, 2)
			if err != nil {
				t.Fatal(err)
			}
			p, err := config.ParseProfile([]byte(next))
			if err != nil || len(p.Scenarios) != 3 || p.ActiveScenarioID != "plain" || !strings.Contains(next, `"extra":"preserve"`) || len(p.RuleSets) != 6 {
				t.Fatal("lost selection or metadata", err)
			}
			s := p.Scenarios[2]
			var got []string
			for _, b := range s.Bindings {
				got = append(got, b.RuleSetID+":"+b.LineID)
			}
			want := directTestID + ":direct"
			if tc.bindings != "" {
				want += " " + outboundTestID + ":" + tc.bindings
			}
			if s.DefaultLineID != tc.exit || strings.Join(got, " ") != want {
				t.Fatal(s.DefaultLineID, got)
			}
			if err := validateDocument(next); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, item := range []string{"geolocation-%21cn.srs", "non-china.txt", "not-cn.srs", "incn.srs", "world.srs?cn"} {
		if chinaList(config.RuleSet{Type: config.RuleSetTypeURL, URL: "https://cn.example/" + item}) {
			t.Fatal(item)
		}
	}
	p, err := config.ParseProfile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	p.RuleSets[1].Invert = true
	exit, bindings := availableLines(p).routes("domesticSS", p.RuleSets)
	if exit != "direct" || len(bindings) != 5 || bindings[4].RuleSetID != "foreign" || bindings[4].LineID != "ss" {
		t.Fatal("fallback", exit, bindings)
	}
	p.FindLine("ss").Enabled = false
	if options := availableLines(p).options(); options["domesticSS"] || !options["domestic"] {
		t.Fatal(options)
	}
	p.FindLine("vpn").VPNPassword = ""
	if options := availableLines(p).options(); options["domestic"] || options["overseas"] || !options["blank"] {
		t.Fatal(options)
	}
	for _, kind := range []string{"overseas", "domestic", "domesticSS", "unknown"} {
		if _, err := scenarioTemplate(dualProfile, `{"kind":"`+kind+`","name":"Test"}`); err == nil {
			t.Fatal("unavailable template", kind)
		}
	}
}

func TestStoppedEngineRearmsRecovery(t *testing.T) {
	core := libbox.New(nil)
	defer core.Stop()
	link := testLink(99)
	r := newRun(preparation{}, session{}, link)
	first := r.intent.NextAttempt(monotonicMS())
	if first == 0 {
		t.Fatal("initial recovery attempt was not available")
	}
	r.intent.CompleteAttempt(first, true, false, monotonicMS())
	if r.intent.NextAttempt(monotonicMS()) != 0 {
		t.Fatal("connected engine unexpectedly scheduled another attempt")
	}
	rearmStoppedEngine(r, core, true)
	if next := r.intent.NextAttempt(monotonicMS()); next == 0 {
		t.Fatal("stopped engine did not rearm recovery")
	}
}

func TestHarmonyCoreCallbackMarksDisconnectedIntent(t *testing.T) {
	const id = 1<<31 + 7
	link := testLink(100)
	r := newRun(preparation{}, session{}, link)
	registry.Lock()
	runs[id] = r
	registry.Unlock()
	t.Cleanup(func() {
		registry.Lock()
		delete(runs, id)
		registry.Unlock()
	})
	first := r.intent.NextAttempt(monotonicMS())
	if first == 0 {
		t.Fatal("initial recovery attempt was not available")
	}
	r.intent.CompleteAttempt(first, true, false, monotonicMS())
	(&harmonyCoreCallback{handle: id}).OnStatusChanged(`{"status":"disconnected"}`)
	if strings.Contains(r.intent.Snapshot(), `"desired":true`) {
		t.Fatal("disconnect callback left recovery intent enabled")
	}
}

func TestPlannedStopCallbackPreservesRecoveryIntent(t *testing.T) {
	const id = 1<<31 + 8
	r := newRun(preparation{}, session{}, testLink(101))
	registry.Lock()
	runs[id] = r
	registry.Unlock()
	t.Cleanup(func() {
		registry.Lock()
		delete(runs, id)
		registry.Unlock()
	})
	first := r.intent.NextAttempt(monotonicMS())
	if first == 0 {
		t.Fatal("initial recovery attempt was not available")
	}
	r.intent.CompleteAttempt(first, true, false, monotonicMS())
	r.stopExpected.Store(true)
	(&harmonyCoreCallback{handle: id}).OnStatusChanged(`{"status":"disconnected"}`)
	r.stopExpected.Store(false)
	if !strings.Contains(r.intent.Snapshot(), `"desired":true`) {
		t.Fatal("planned stop callback canceled recovery intent")
	}
}

func TestStoppedEngineDoesNotResetRetryBackoff(t *testing.T) {
	core := libbox.New(nil)
	defer core.Stop()
	r := newRun(preparation{}, session{}, testLink(102))
	first := r.intent.NextAttempt(monotonicMS())
	if first == 0 {
		t.Fatal("initial recovery attempt was not available")
	}
	r.intent.CompleteAttempt(first, false, true, monotonicMS())
	before := r.intent.RetryAfter(monotonicMS())
	if before <= 0 {
		t.Fatal("transient failure did not create retry backoff")
	}
	rearmStoppedEngine(r, core, true)
	after := r.intent.RetryAfter(monotonicMS())
	if after <= 0 || after > before {
		t.Fatalf("rearm changed retry backoff: before=%d after=%d", before, after)
	}
}

func TestStoppedEngineHonorsDisabledRecovery(t *testing.T) {
	core := libbox.New(nil)
	defer core.Stop()
	r := newRun(preparation{}, session{}, testLink(103))
	r.intent.RequestConnection(false)
	rearmStoppedEngine(r, core, false)
	if strings.Contains(r.intent.Snapshot(), `"desired":true`) {
		t.Fatal("disabled recovery was re-enabled")
	}
}
