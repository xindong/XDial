package main

import (
	"net/netip"
	"testing"
	"unsafe"

	"github.com/kafeifei/xdial/core/recovery"
	"golang.org/x/sys/windows"
)

func TestWifiConnectionHeader(t *testing.T) {
	h := wlanConnectionHead{state: 1}
	if unsafe.Sizeof(wlanInterface{}) != 532 || unsafe.Offsetof(h.ssid) != 524 {
		t.Fatal("unexpected ABI")
	}
	h.length = uint32(copy(h.ssid[:], "Lab 无线"))
	h.ssid[h.length] = 'x'
	if got := connectionName(&h); got.name != "Lab 无线" || got.unavailable {
		t.Fatal("counted SSID")
	}
	for _, invalid := range []*wlanConnectionHead{nil, {}, {state: 1, length: 33}, {state: 1, length: 1}, {state: 1, length: 1, ssid: [32]byte{255}}} {
		if !connectionName(invalid).unavailable {
			t.Fatal("invalid network accepted")
		}
	}
}
func TestWifiSyntheticSelection(t *testing.T) {
	old, session := tray, wifi
	defer func() { tray = old; wifi = session }()
	tray.sample = editTestApply(t, autoFixture(t), catalogEdit{op: "automatic", enabled: true})
	tray.catalog, _ = projectLibrary(tray.sample)
	wifi = wifiSession{armed: true}
	processWifi(wifiReading{name: "Home"})
	if tray.catalog.active != "direct-scene" || !tray.catalog.automatic || tray.session != (traySession{}) {
		t.Fatal("offline choice")
	}
	processWifi(wifiReading{name: "Unmapped"})
	if tray.catalog.active != "direct-scene" {
		t.Fatal("unmatched")
	}
	processWifi(wifiReading{unavailable: true})
	if wifi.armed || tray.catalog.active != "direct-scene" {
		t.Fatal("unavailable")
	}
	if err := applyChange(catalogEdit{op: "select", id: "direct-scene"}); err != nil || tray.catalog.automatic {
		t.Fatal("manual override")
	}
}

func TestWifiConnectedSelectionSchedulesReconnect(t *testing.T) {
	oldTray, oldWifi, oldRec := tray, wifi, rec
	defer func() { tray, wifi, rec = oldTray, oldWifi, oldRec }()
	rec = homeRecovery{ctl: recovery.NewConnectionController(), base: oldRec.base}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(stop)
	tray.session = traySession{stop: stop}
	tray.sample = editTestApply(t, autoFixture(t), catalogEdit{op: "automatic", enabled: true})
	tray.catalog, _ = projectLibrary(tray.sample)
	tray.homeSession = true
	tray.phase = trayOnline
	wifi = wifiSession{armed: true}
	oldPath := regionPath
	defer func() { regionPath = oldPath }()
	path := networkPath{luid: 1, source: netip.MustParseAddr("192.0.2.2"), hop: netip.MustParseAddr("192.0.2.1")}
	regionPath = func() networkPath { return path }
	processWifi(wifiReading{name: "Home"})
	if tray.phase != trayOnline || wifi.pendingScene != "" {
		t.Fatal("stopped before preparation")
	}
	processWifi(wifiReading{name: "Home", prepared: "direct-scene", path: path})
	if tray.phase != trayStopping || wifi.pendingScene != "direct-scene" || tray.catalog.active != "office" || !tray.catalog.automatic {
		t.Fatalf("connected Wi-Fi switch was not deferred: pending=%q active=%q automatic=%t", wifi.pendingScene, tray.catalog.active, tray.catalog.automatic)
	}
	stopTray()
	if wifi.pendingScene != "" || recState().desired {
		t.Fatal("explicit stop did not cancel pending switch")
	}
}
