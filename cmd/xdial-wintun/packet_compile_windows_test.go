package main

import (
	"context"
	"testing"
	"time"
)

// Stopping the worker must end a rule download at once, not after the
// fetcher's own timeout.
func TestPacketRuleDownloadStopsWithWorker(t *testing.T) {
	previous := packetFetch
	defer func() { packetFetch = previous }()
	ctx, cancel := context.WithCancel(context.Background())
	packetFetch = ruleDownloader(ctx, make(map[string][]byte))
	cancel()
	start := time.Now()
	if _, e := packetFetch("https://rules.invalid/stalled.srs", 1<<20); e == nil {
		t.Fatal("cancelled download succeeded")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatal("download ignored cancellation for", d)
	}
}
