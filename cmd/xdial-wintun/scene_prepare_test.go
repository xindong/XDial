package main

import (
	"context"
	"testing"
)

func TestPrepareAutoScene(t *testing.T) {
	lib := editTestApply(t, autoFixture(t), catalogEdit{op: "automatic", enabled: true, autoConsent: true})
	calls := 0
	ready := func(string, bool) error { return nil }
	if err := prepareAutoScene(t.Context(), lib, "direct-scene", func(context.Context, systemSelection) error { return errChanged }, func(string, bool) error { return errPacketRules }); err != errPacketRules {
		t.Fatal("accepted unavailable rules", err)
	}
	check := func(ctx context.Context, s systemSelection) error { calls++; return errOffline }
	if err := prepareAutoScene(context.Background(), lib, "direct-scene", check, ready); err != nil || calls != 0 {
		t.Fatalf("direct: %v (%d)", err, calls)
	}
	next := editTestApply(t, lib, catalogEdit{op: "automatic", enabled: true, id: "direct-scene"})
	if err := prepareAutoScene(context.Background(), next, "office", check, ready); err != errOffline || calls != 1 {
		t.Fatalf("gateway: %v (%d)", err, calls)
	}
	if err := prepareAutoScene(context.Background(), next, "office", func(context.Context, systemSelection) error { return nil }, ready); err != nil {
		t.Fatal(err)
	}
	if err := prepareAutoScene(context.Background(), next, "missing", check, ready); err == nil {
		t.Fatal("accepted missing scene")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if prepareAutoScene(ctx, next, "office", check, ready) == nil || calls != 1 {
		t.Fatal("checked gateway after cancellation")
	}
	if c, err := projectLibrary(next); err != nil || c.active != "direct-scene" {
		t.Fatal("preparation changed selection")
	}
}

func TestDirectSceneAutomaticSnapshot(t *testing.T) {
	lib := editTestApply(t, autoFixture(t), catalogEdit{op: "automatic", enabled: true, autoConsent: true})
	lib = editTestApply(t, lib, catalogEdit{op: "automatic", enabled: true, id: "direct-scene"})
	c, err := projectLibrary(lib)
	if err != nil {
		t.Fatal(err)
	}
	sel := c.directSelection()
	raw, err := packetProfile(lib, sel)
	if err != nil {
		t.Fatal(err)
	}
	var session liveEdits
	session.start(raw, sel, c.automatic)
	if !session.appliedAutomatic || session.observe(lib) || session.pending {
		t.Fatal("active direct scene must keep automatic selection")
	}
	off := editTestApply(t, lib, catalogEdit{op: "automatic", enabled: false})
	if !session.observe(off) || !session.pending {
		t.Fatal("toggle was not deferred")
	}
}
