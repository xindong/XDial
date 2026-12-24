package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kafeifei/xdial/core/recovery"
	"github.com/kafeifei/xdial/core/windowsdesktop"
)

func autoFixture(t *testing.T) string {
	t.Helper()
	lib, err := sampleLibrary()
	if err != nil {
		t.Fatal(err)
	}
	lib = editTestApply(t, lib, catalogEdit{op: "activation", id: "office", ssids: "Lab Office\r\nGuest, East", regions: "us, JP"})
	return editTestApply(t, lib, catalogEdit{op: "activation", id: "direct-scene", ssids: "Home", regions: "*"})
}
func TestAutomaticPolicy(t *testing.T) {
	lib := autoFixture(t)
	c, err := projectLibrary(lib)
	if err != nil || !c.hasWifi || c.automatic || strings.Contains(fmt.Sprint(c), "Lab Office") {
		t.Fatal("projection")
	}
	p, err := c.policy(lib)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ ssid, country, id, reason string }{
		{" Home ", "US", "direct-scene", "wifi"}, {"Guest, East", "GB", "office", "wifi"}, {"home", "jp", "office", "country"}, {"", "gb", "direct-scene", "country"}, {"", "", "", ""}, {"unknown", "???", "", ""}, {"Lab Office", "", "office", "wifi"},
	} {
		pick, err := p.pick(tc.ssid, tc.country)
		if err != nil || pick.ID != tc.id || pick.Reason != tc.reason {
			t.Fatal("unexpected policy choice", pick, err)
		}
	}
	if _, e := c.policy(lib + " "); !errors.Is(e, errChanged) {
		t.Fatal("stale policy")
	}
	p.regions["US"] = "missing"
	if pick, _ := p.pick("", "US"); pick.ID != "" {
		t.Fatal("missing explicit target fell back")
	}
	for _, e := range []catalogEdit{{op: "activation", id: "office", ssids: "Home "}, {op: "activation", id: "office", ssids: "a\na"}, {op: "activation", id: "office", ssids: strings.Repeat("界", 11)}, {op: "activation", id: "office", regions: "*"}, {op: "activation", id: "office", regions: "usa"}, {op: "activation", id: "office", regions: "jp,JP"}, {op: "activation", id: "absent"}} {
		editTestReject(t, lib, e)
	}
	lib = editTestApply(t, lib, catalogEdit{op: "removeScene", id: "direct-scene"})
	c, _ = projectLibrary(lib)
	p, _ = c.policy(lib)
	if _, ok := p.regions["*"]; ok || p.regions["JP"] != "office" {
		t.Fatal("region cleanup")
	}
	lib = editTestApply(t, lib, catalogEdit{op: "activation", id: "office"})
	c, _ = projectLibrary(lib)
	p, _ = c.policy(lib)
	if len(p.regions) != 0 || c.hasWifi {
		t.Fatal("clearing matching inputs")
	}
}
func TestAutomaticSelection(t *testing.T) {
	lib := autoFixture(t)
	dir := t.TempDir()
	keys := &windowsdesktop.MemoryKeys{}
	store, err := windowsdesktop.LoadOrCreate(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Save(lib); err != nil {
		t.Fatal(err)
	}
	choose := catalogEdit{op: "automatic", id: "direct-scene", enabled: true}
	editTestReject(t, lib, choose)
	c, _ := projectLibrary(lib)
	c, err = c.commit(store, catalogEdit{op: "automatic", enabled: true}, trayView{})
	if err != nil || !c.automatic || c.active != "office" {
		t.Fatal("enable", err)
	}
	before := c
	for _, phase := range []trayPhase{trayOnline, trayStarting, trayStopping, trayUnverified} {
		if _, e := c.commit(store, choose, trayView{phase: phase}); !errors.Is(e, errLocked) {
			t.Fatal("changed during session")
		}
	}
	c, err = c.commit(store, choose, trayView{})
	if err != nil || !c.automatic || c.active != "direct-scene" {
		t.Fatal("choice", err)
	}
	fresh, err := windowsdesktop.Load(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := fresh.Text()
	c, err = projectLibrary(raw)
	if err != nil || !c.automatic || c.active != "direct-scene" {
		t.Fatal("reopen")
	}
	c, err = c.commit(fresh, catalogEdit{op: "select", id: c.active}, trayView{})
	if err != nil || c.automatic {
		t.Fatal("manual reaffirmation")
	}
	if _, err = before.commit(fresh, choose, trayView{}); !errors.Is(err, errChanged) {
		t.Fatal("late result")
	}
	raw, _ = fresh.Text()
	editTestReject(t, raw, choose)
	changes := editTestApply(t, editFixture, catalogEdit{op: "activation", id: "a", ssids: "Lab", regions: "JP"})
	changes = editTestApply(t, changes, catalogEdit{op: "automatic", enabled: true, id: "b"})
	editTestPreserved(t, changes)
	editTestReject(t, strings.Replace(editFixture, `"name":"Local"`, `"name":"Local","source":{}`, 1), catalogEdit{op: "activation", id: "a", ssids: "Lab"})
}

func TestAutoSceneReconnectRoundTrip(t *testing.T) {
	lib := editTestApply(t, autoFixture(t), catalogEdit{op: "automatic", enabled: true, autoConsent: true})
	ctl := recovery.NewConnectionController()
	ctl.ObserveUnderlay("first")
	ctl.RequestConnection(true)
	old := ctl.NextAttempt(0)
	ctl.CompleteAttempt(old, true, false, 1)
	for _, tc := range []struct{ ssid, country, target, path string }{
		{"Home", "US", "direct-scene", "second"},
		{"Guest", "US", "office", "first"},
		{"Home", "", "direct-scene", "first"}, // same physical route
	} {
		c, err := projectLibrary(lib)
		if err != nil {
			t.Fatal(err)
		}
		policy, err := c.policy(lib)
		if err != nil {
			t.Fatal(err)
		}
		pick, err := policy.pick(tc.ssid, tc.country)
		if err != nil || pick.ID != tc.target || pick.ID == c.active {
			t.Fatal("unexpected switch", pick, err)
		}
		ctl.RequestConnection(false) // old worker stopped and cleaned up
		apply := func(change catalogEdit) error {
			lib = editTestApply(t, lib, change)
			return nil
		}
		if err := resumeAutoScene(pick.ID, apply, ctl); err != nil {
			t.Fatal(err)
		}
		c, err = projectLibrary(lib)
		if err != nil || c.active != tc.target || !c.automatic || !c.autoConsent {
			t.Fatal("lost automatic selection", err)
		}
		// The controller still knows the previous network. No worker has
		// started yet, so the first poll must get an attempt on this path.
		ctl.ObserveUnderlay(tc.path)
		ctl.CompleteAttempt(old, false, false, 2)
		epoch := ctl.NextAttempt(3)
		if epoch == 0 || epoch == old || ctl.NextAttempt(4) != 0 {
			t.Fatal("expected exactly one dial for", tc.target, ctl.Snapshot())
		}
		ctl.CompleteAttempt(epoch, true, false, 5)
		if !strings.Contains(ctl.Snapshot(), `"phase":"connected"`) {
			t.Fatal(ctl.Snapshot())
		}
		old = epoch
	}
}

func TestAutoSceneReconnectGuards(t *testing.T) {
	ctl := recovery.NewConnectionController()
	ctl.ObserveUnderlay("wifi")
	fail := func(catalogEdit) error { return errChanged }
	if resumeAutoScene("office", fail, ctl) != errChanged || ctl.NextAttempt(1) != 0 {
		t.Fatal("failed save scheduled a dial")
	}
	save := func(catalogEdit) error { return nil }
	if resumeAutoScene("", save, ctl) == nil || ctl.NextAttempt(2) != 0 {
		t.Fatal("cancelled switch scheduled a dial")
	}
	if err := resumeAutoScene("office", save, ctl); err != nil {
		t.Fatal(err)
	}
	ctl.ObserveUnderlay("")
	if ctl.NextAttempt(3) != 0 {
		t.Fatal("dialed while offline")
	}
	ctl.ObserveUnderlay("wifi")
	if ctl.NextAttempt(4) == 0 {
		t.Fatal("did not resume when the network returned")
	}
}

func TestAutomaticToggleWhileLive(t *testing.T) {
	lib := autoFixture(t)
	dir := t.TempDir()
	keys := &windowsdesktop.MemoryKeys{}
	store, err := windowsdesktop.LoadOrCreate(dir, keys)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Save(lib); err != nil {
		t.Fatal(err)
	}
	c, err := projectLibrary(lib)
	if err != nil {
		t.Fatal(err)
	}
	online := trayView{phase: trayOnline, live: true}
	c, err = c.commit(store, catalogEdit{op: "automatic", enabled: true}, online)
	if err != nil || !c.automatic || c.active != "office" {
		t.Fatal("live enable", err)
	}
	if _, err = c.commit(store, catalogEdit{op: "automatic", id: "direct-scene", enabled: true}, online); !errors.Is(err, errSceneLive) {
		t.Fatal("live automatic selection", err)
	}
	c, err = c.commit(store, catalogEdit{op: "automatic", enabled: false}, online)
	if err != nil {
		t.Fatal("live disable", err)
	}
	if _, err = c.commit(store, catalogEdit{op: "automatic", enabled: true}, trayView{phase: trayStarting, live: true}); !errors.Is(err, errLocked) {
		t.Fatal("live start phase", err)
	}
}

func TestAutomaticSummary(t *testing.T) {
	lib := autoFixture(t)
	c, err := projectLibrary(lib)
	if err != nil || c.scene("office").activation != (activationSummary{wifi: 2, regions: 2}) || c.scene("direct-scene").activation != (activationSummary{wifi: 1, regions: 1, regionFallback: true}) {
		t.Fatal("counts", err)
	}
	lib = strings.Replace(lib, "Guest, East", " Home ", 1)
	c, err = projectLibrary(lib)
	if err != nil || c.scene("office").activation.conflicts != 1 || c.scene("direct-scene").activation.conflicts != 1 || strings.Contains(fmt.Sprint(c), "Home") {
		t.Fatal("imported conflict", err)
	}
	p, err := c.policy(lib)
	if err != nil {
		t.Fatal(err)
	}
	if hit, err := p.pick("Home", ""); err != nil || hit.ID != "office" {
		t.Fatal("first match changed")
	}
	lib = editTestApply(t, lib, catalogEdit{op: "activation", id: "office", ssids: "home", regions: "US"})
	c, err = projectLibrary(lib)
	if err != nil || c.scene("office").activation != (activationSummary{wifi: 1, regions: 1}) || c.scene("direct-scene").activation.conflicts != 0 {
		t.Fatal("conflict not resolved", err)
	}
	dup := strings.Replace(editFixture, "[\"sample\"]", "[\"x\",\" x \",\"X\",\" \"]", 1)
	c, err = projectLibrary(dup)
	if err != nil || c.scene("b").activation != (activationSummary{wifi: 2, conflicts: 1}) {
		t.Fatal("same scene duplicates", err)
	}
}

func TestAutomaticConflictPositions(t *testing.T) {
	lib := autoFixture(t)
	for _, v := range []struct{ names, codes, position, owner string }{
		{"\nHome", "", "第 2 行", "场景 2"}, {"secret\nsecret", "", "第 2 行", "本场景"}, {"", "us,*", "第 2 项", "场景 2"}, {"", "us,US", "第 2 项", "本场景"},
	} {
		_, err := editLibrary(lib, catalogEdit{op: "activation", id: "office", ssids: v.names, regions: v.codes})
		if err == nil || !strings.Contains(err.Error(), v.position) || !strings.Contains(err.Error(), v.owner) || strings.Contains(err.Error(), "Home") || strings.Contains(err.Error(), "secret") {
			t.Fatal("unexpected error", err)
		}
	}
}
