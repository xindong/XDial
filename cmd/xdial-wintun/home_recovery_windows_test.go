package main

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/kafeifei/xdial/core/recovery"
)

func TestLoginCauseIsTerminalUnlessUnreachable(t *testing.T) {
	for status, want := range map[string]error{
		"":                errCancelled,
		loginUnavailable:  errOffline,
		loginRejected:     errRejected,
		loginCert:         errRejected,
		loginTunnelFailed: errPreflight,
		loginNoDNS:        errPreflight,
		"其他计划错误":          errPreflight,
	} {
		if got := loginCause(status); !errors.Is(got, want) {
			t.Fatal(status, got)
		}
	}
	if trayExit(errRejected) != exitRejected || trayExit(errOffline) != exitOffline || trayExit(errLost) != exitLost {
		t.Fatal("exit codes")
	}
}

// Drive the tray hooks through a drop, retries, a rejected login and a
// manual stop without a window, a worker or a network.
func TestHomeRecoveryIntent(t *testing.T) {
	saved, savedRec := tray, rec
	defer func() { tray, rec = saved, savedRec }()
	rec = homeRecovery{ctl: recovery.NewConnectionController(), base: rec.base}
	start := func() {
		rec.ctl.RequestConnection(true)
		rec.ctl.ObserveUnderlay("net-a")
		rec.epoch = rec.ctl.NextAttempt(recNow())
		recoveryOnline()
	}
	start()
	if st := recState(); !st.desired || st.phase != "connected" {
		t.Fatal("online", st)
	}
	// An established session that drops is retried with backoff.
	tray.phase = trayFailed
	recoveryEnded(exitLost)
	if st := recState(); !st.desired || st.phase != "backoff" || st.wait <= 0 || tray.phase != trayIdle {
		t.Fatal("drop", st, tray.phase)
	}
	// An unreachable gateway during recovery keeps the intent.
	rec.epoch = rec.ctl.NextAttempt(recNow() + 60_000)
	if rec.epoch == 0 {
		t.Fatal("retry not leased after backoff")
	}
	recoveryEnded(exitOffline)
	if st := recState(); !st.desired {
		t.Fatal("offline ended intent")
	}
	// Rejected credentials end recovery and say why.
	rec.epoch = rec.ctl.NextAttempt(recNow() + 600_000)
	recoveryEnded(exitRejected)
	if st := recState(); st.desired || !strings.Contains(rec.stopped, "账号") {
		t.Fatal("rejected", st, rec.stopped)
	}
	// Unverified cleanup never schedules another dial.
	start()
	recoveryEnded(exitCleanup)
	if recState().desired {
		t.Fatal("dirty adapter retried")
	}
	// A manual stop wins over a pending retry; late completions are ignored.
	start()
	tray.phase = trayFailed
	recoveryEnded(exitLost)
	recoveryStop()
	recoveryEnded(exitLost)
	if st := recState(); st.desired || st.phase != "disconnected" {
		t.Fatal("manual stop", st)
	}
}

func TestRecoveryBudgetParks(t *testing.T) {
	saved, savedRec := tray, rec
	defer func() { tray, rec = saved, savedRec }()
	rec = homeRecovery{ctl: recovery.NewConnectionController(), base: rec.base}
	rec.ctl.RequestConnection(true)
	rec.ctl.ObserveUnderlay("net-a")
	now := recNow()
	for i := 0; i <= recovery.RetryLimit; i++ {
		now += 120_000
		rec.epoch = rec.ctl.NextAttempt(now)
		if rec.epoch == 0 {
			t.Fatal("attempt", i)
		}
		recoveryEnded(exitOffline)
	}
	if st := recState(); !st.desired || st.phase != "waiting_network" || rec.ctl.NextAttempt(now+3_600_000) != 0 {
		t.Fatal("budget not parked", st)
	}
	// A different network grants a new budget.
	rec.ctl.ObserveUnderlay("net-b")
	if rec.ctl.NextAttempt(now) == 0 {
		t.Fatal("new network did not wake recovery")
	}
}

func TestWifiLocationDenied(t *testing.T) {
	old, session := tray, wifi
	defer func() { tray = old; wifi = session }()
	tray.sample = editTestApply(t, autoFixture(t), catalogEdit{op: "automatic", enabled: true})
	tray.catalog, _ = projectLibrary(tray.sample)
	wifi = wifiSession{armed: true}
	processWifi(wifiReading{unavailable: true, denied: true})
	if !wifi.denied || !strings.Contains(wifi.status, "定位") || wifi.armed {
		t.Fatal("denied without region", wifi.status)
	}
	wifi = wifiSession{armed: true}
	processWifi(wifiReading{name: "Home"})
	if wifi.denied {
		t.Fatal("denied flag kept after a readable name")
	}
}

func TestDirectRenewalRecovery(t *testing.T) {
	saved, savedRec, savedPath := tray, rec, regionPath
	defer func() { tray, rec, regionPath = saved, savedRec, savedPath }()
	path := networkPath{7, "wifi", netip.MustParseAddr("192.168.1.2"), netip.MustParseAddr("192.168.1.1")}
	regionPath = func() networkPath { return path }
	read := func() (netip.Addr, error) { return path.source, nil }
	binding := uplinkBinding{path.source, read}
	a := systemAdapter{checkDirect: func() error { return binding.checkDirect(7, regionPath()) }}
	rec = homeRecovery{ctl: recovery.NewConnectionController(), base: rec.base}
	rec.ctl.RequestConnection(true)
	rec.ctl.ObserveUnderlay(underlayID())
	rec.epoch = rec.ctl.NextAttempt(recNow())
	recoveryOnline()
	path.source = netip.MustParseAddr("192.168.1.3")
	if a.health() != errOffline || rec.ctl.NextAttempt(recNow()) != 0 {
		t.Fatal("old worker must fail health before a new dial")
	}
	// The worker reports a lost session only after verified lease cleanup.
	recoveryEnded(exitLost)
	if recState().phase == "connected" {
		t.Fatal("old session still online")
	}
	rec.ctl.ObserveUnderlay(underlayID())
	rec.epoch = rec.ctl.NextAttempt(recNow())
	fresh := uplinkBinding{path.source, read}
	if rec.epoch == 0 || fresh.checkDirect(7, path) != nil || fresh.check() != nil {
		t.Fatal("new source cannot be used on the same scene")
	}
	recoveryOnline()
	recoveryStop()
	recoveryEnded(exitLost)
	rec.ctl.ObserveUnderlay("another address")
	if rec.ctl.NextAttempt(recNow()+60_000) != 0 {
		t.Fatal("manual stop must win over late loss")
	}
}
