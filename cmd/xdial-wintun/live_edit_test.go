package main

import (
	"errors"
	"testing"

	"github.com/kafeifei/xdial/core/config"
	"github.com/kafeifei/xdial/core/windowsdesktop"
)

func TestLiveEditPolicy(t *testing.T) {
	for _, tc := range []struct {
		v    trayView
		edit bool
	}{
		{trayView{}, true},
		{trayView{phase: trayFailed}, true},
		{trayView{phase: trayOnline, live: true}, true},
		{trayView{phase: trayOnline}, false}, // legacy single-target session
		{trayView{phase: trayStarting, live: true}, false},
		{trayView{phase: trayStopping, live: true}, false},
		{trayView{phase: trayUnverified, live: true}, false},
	} {
		if tc.v.canEdit() != tc.edit {
			t.Fatalf("%+v: canEdit %v", tc.v, !tc.edit)
		}
		if tc.v.phase == trayOnline && tc.v.canStart() {
			t.Fatal("a live session must never allow a second dial")
		}
	}
	if q := liveQuick(settingsQuickAction{label: "选用场景", op: "select"}, trayView{phase: trayOnline, live: true}); q.op != "" {
		t.Fatal("scene switch offered while connected")
	}
	if q := liveQuick(settingsQuickAction{label: "停用线路", op: "endpointState"}, trayView{phase: trayOnline, live: true}); q.op == "" {
		t.Fatal("line shortcut hidden while connected")
	}
}

func TestLiveCommitKeepsActiveScene(t *testing.T) {
	store, err := windowsdesktop.LoadOrCreate(t.TempDir(), &windowsdesktop.MemoryKeys{})
	if err != nil {
		t.Fatal(err)
	}
	lib, err := sampleLibrary()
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
	for _, change := range []catalogEdit{{op: "select", id: "direct-scene"}, {op: "removeScene", id: c.active}, {op: "scene", name: "New", lineID: "direct"}} {
		if _, e := c.commit(store, change, online); e == nil {
			t.Fatalf("%s changed the live scene: %v", change.op, e)
		}
	}
	if _, e := c.commit(store, catalogEdit{op: "select", id: "direct-scene"}, trayView{phase: trayStarting, live: true}); !errors.Is(e, errLocked) {
		t.Fatal("edit while the worker may read the library", e)
	}
	// Ordinary edits save, and the stale-revision guard still applies.
	next, err := c.commit(store, catalogEdit{op: "scene", name: "Spare", lineID: "direct", keepSelection: true}, online)
	if err != nil || next.active != c.active || len(next.scenes) != 3 {
		t.Fatal("live edit not saved", err)
	}
	if _, err = c.commit(store, catalogEdit{op: "scene", name: "Again", lineID: "direct", keepSelection: true}, online); !errors.Is(err, errChanged) {
		t.Fatal("stale catalog wrote while connected", err)
	}
}

func TestLivePlanPending(t *testing.T) {
	build := func(p *config.Profile) string {
		t.Helper()
		lib, err := initialLibrary(string(editJSON(p)))
		if err != nil {
			t.Fatal(err)
		}
		return lib
	}
	base := build(scopedFixture())
	c, err := projectLibrary(base)
	if err != nil {
		t.Fatal(err)
	}
	sel := c.systemSelection(false)
	raw, err := packetProfile(base, sel)
	if err != nil {
		t.Fatal(err)
	}
	var l liveEdits
	l.start(raw, sel, c.automatic)
	if !l.running || l.observe(base) || l.pending {
		t.Fatal("unchanged library marked pending")
	}

	// Automatic mode is not part of the packet plan, but changing it still
	// needs to wait for the next connection.
	automatic := editTestApply(t, base, catalogEdit{op: "automatic", enabled: true})
	if !l.observe(automatic) || !l.pending {
		t.Fatal("automatic mode change not pending")
	}
	if l.observe(base) || l.pending {
		t.Fatal("automatic mode revert still pending")
	}

	// Names and resources the scene cannot reach do not change the plan.
	p := scopedFixture()
	p.Lines[0].Name = "renamed"
	p.Lines = append(p.Lines, config.Line{ID: "spare", Name: "spare", Type: config.LineTypeTrojan, Enabled: true, TrojanServer: "spare.invalid", TrojanPort: 443, TrojanPassword: "synthetic-only"})
	p.RuleSets = append(p.RuleSets, config.RuleSet{ID: "unused", Name: "unused", Enabled: true, Type: config.RuleSetTypeManual, CIDRs: []string{"192.0.2.0/24"}})
	if l.observe(build(p)) || l.pending {
		t.Fatal("cosmetic or unrelated edit marked pending")
	}

	// A routing change used by the running scene is pending, once.
	p.Scenarios[0].Bindings[0].LineID = "one"
	changed := build(p)
	if !l.observe(changed) || !l.pending {
		t.Fatal("routing change not pending")
	}
	if l.observe(changed) || !l.pending {
		t.Fatal("pending notice repeated")
	}
	// Reverting clears it, like the Mac dirty tracker.
	if l.observe(base) || l.pending {
		t.Fatal("reverted edit still pending")
	}
	// A library whose scene no longer needs the VPN is pending as well.
	p = scopedFixture()
	p.Scenarios[0].DefaultLineID = "direct"
	p.Scenarios[0].Bindings[1].LineID = "direct"
	if !l.observe(build(p)) {
		t.Fatal("unusable plan not pending")
	}
	l.end()
	if l.observe(changed) || l.pending {
		t.Fatal("ended session still tracked")
	}
}

func TestProxyLivePlanPending(t *testing.T) {
	p := proxyFixture()
	lib, c := proxyLibrary(t, p, "proxy")
	sel := c.proxySelection()
	raw, err := packetProfile(lib, sel)
	if err != nil {
		t.Fatal(err)
	}
	var state liveEdits
	state.start(raw, sel, c.automatic)
	p.Lines[1].Name = "renamed"
	p.Lines[3].VMessPort = 8443 // unreachable line
	unchanged, _ := proxyLibrary(t, p, "proxy")
	if !state.running || state.observe(unchanged) || state.pending {
		t.Fatal("cosmetic or unrelated change")
	}
	p.Lines[1].TrojanPort = 8443
	changed, _ := proxyLibrary(t, p, "proxy")
	if !state.observe(changed) || !state.pending {
		t.Fatal("missed active proxy change")
	}
	if state.observe(lib) || state.pending {
		t.Fatal("reverted proxy still pending")
	}
}
